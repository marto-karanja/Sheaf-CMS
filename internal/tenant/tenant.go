// Package tenant maps hostnames to sites and keeps each site's database and
// theme open. One process serves every site on the server.
package tenant

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/microcosm-cc/bluemonday"

	"github.com/marto-karanja/sheaf-cms/internal/content"
	"github.com/marto-karanja/sheaf-cms/internal/db"
	"github.com/marto-karanja/sheaf-cms/internal/mailer"
	"github.com/marto-karanja/sheaf-cms/internal/shop"
	"github.com/marto-karanja/sheaf-cms/internal/site"
	"github.com/marto-karanja/sheaf-cms/internal/theme"
)

// Site is one open site.
type Site struct {
	Name          string
	PrimaryDomain string
	Domains       []string
	Store         *site.Store
	Shop          *shop.Service
	Dir           string // the site folder: site.db, theme overrides, uploads

	theme   atomic.Pointer[theme.Theme]
	reg     *Registry
	rev     atomic.Int64
	checked atomic.Int64 // unix nanos of the last rev check
}

// Theme returns the site's current theme.
func (s *Site) Theme() *theme.Theme { return s.theme.Load() }

// Generation returns the site's content revision. Cached pages tagged with
// an older generation are stale. The database is checked at most once per
// Registry.GenTTL, so writes from other processes (CLI, importer, worker)
// show up within that time; writes in this process show up at once.
func (s *Site) Generation(ctx context.Context) int64 {
	now := time.Now().UnixNano()
	if now-s.checked.Load() < int64(s.reg.GenTTL) {
		return s.rev.Load()
	}
	if v, err := s.Store.Rev(ctx); err == nil {
		s.rev.Store(v)
	}
	s.checked.Store(now)
	return s.rev.Load()
}

// Registry holds every site on the server.
type Registry struct {
	DataDir   string
	ThemesDir string
	// GenTTL is how often a site's revision counter is re-read.
	GenTTL time.Duration
	// Sealer encrypts payment credentials (SHEAF_SECRET_KEY); nil refuses to store any.
	Sealer *shop.Sealer
	// AllowTestPayments permits the development-only test provider.
	AllowTestPayments bool
	// Mailer sends shop emails (SHEAF_SMTP_*); nil when no mail server is set.
	Mailer mailer.Sender

	control *db.Pair
	mu      sync.RWMutex
	sites   map[string]*Site
	hosts   map[string]*Site
}

var namePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,40}$`)

// Open opens control.db and every registered site.
func Open(dataDir, themesDir string) (*Registry, error) {
	if err := os.MkdirAll(filepath.Join(dataDir, "sites"), 0o755); err != nil {
		return nil, err
	}
	p, err := db.Open(filepath.Join(dataDir, "control.db"), 2)
	if err != nil {
		return nil, err
	}
	if err := db.Migrate(p, "control"); err != nil {
		p.Close()
		return nil, err
	}
	sealer, err := shop.NewSealer(os.Getenv("SHEAF_SECRET_KEY"))
	if err != nil {
		p.Close()
		return nil, err
	}
	var mail mailer.Sender
	smtp, err := mailer.FromEnv()
	if err != nil {
		p.Close()
		return nil, err
	}
	if smtp != nil {
		mail = smtp
	}
	r := &Registry{DataDir: dataDir, ThemesDir: themesDir, GenTTL: time.Second, control: p,
		Sealer: sealer, AllowTestPayments: os.Getenv("SHEAF_ALLOW_TEST_PAYMENTS") == "1", Mailer: mail,
		sites: map[string]*Site{}, hosts: map[string]*Site{}}
	if err := r.load(context.Background()); err != nil {
		r.Close()
		return nil, err
	}
	return r, nil
}

// Close closes every database.
func (r *Registry) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, s := range r.sites {
		s.Store.Close()
	}
	return r.control.Close()
}

func (r *Registry) load(ctx context.Context) error {
	rows, err := r.control.R.QueryContext(ctx, `SELECT name, theme FROM sites ORDER BY name`)
	if err != nil {
		return err
	}
	type row struct{ name, theme string }
	var list []row
	for rows.Next() {
		var x row
		if err := rows.Scan(&x.name, &x.theme); err != nil {
			rows.Close()
			return err
		}
		list = append(list, x)
	}
	rows.Close()
	for _, x := range list {
		if _, err := r.openSite(ctx, x.name, x.theme); err != nil {
			return fmt.Errorf("site %s: %w", x.name, err)
		}
	}
	return nil
}

func (r *Registry) openSite(ctx context.Context, name, themeName string) (*Site, error) {
	dir := r.siteDir(name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	st, err := site.Open(name, dir)
	if err != nil {
		return nil, err
	}
	s := &Site{Name: name, Dir: dir, Store: st, reg: r}
	s.Shop = shop.New(name, st.DB(), r.Sealer)
	s.Shop.AllowTest = r.AllowTestPayments
	s.Shop.Mailer = r.Mailer
	s.Shop.Identity = func() (string, string) {
		base := ""
		if s.PrimaryDomain != "" {
			base = "https://" + s.PrimaryDomain
		}
		return s.Store.Settings().Title, base
	}
	if err := r.attachTheme(s, themeName); err != nil {
		st.Close()
		return nil, err
	}
	st.OnChange = func() { s.checked.Store(0) }

	rows, err := r.control.R.QueryContext(ctx, `SELECT host, is_primary FROM domains WHERE site = ? ORDER BY is_primary DESC, host`, name)
	if err != nil {
		st.Close()
		return nil, err
	}
	for rows.Next() {
		var host string
		var primary bool
		if err := rows.Scan(&host, &primary); err != nil {
			rows.Close()
			st.Close()
			return nil, err
		}
		s.Domains = append(s.Domains, host)
		if primary || s.PrimaryDomain == "" {
			s.PrimaryDomain = host
		}
	}
	rows.Close()

	r.mu.Lock()
	r.sites[name] = s
	for _, h := range s.Domains {
		r.hosts[h] = s
	}
	r.mu.Unlock()
	return s, nil
}

func (r *Registry) siteDir(name string) string { return filepath.Join(r.DataDir, "sites", name) }

var sanitizer = func() *bluemonday.Policy {
	p := bluemonday.UGCPolicy()
	p.AllowAttrs("class").Globally()
	p.AllowAttrs("id").Globally()
	p.AllowElements("figure", "figcaption", "details", "summary", "mark")
	// Form controls, for client-side tools (calculators, generators). There
	// is no <form> (nothing posts anywhere), no event attributes and no
	// scripts: a tool's scripts load through the theme's tool section.
	p.AllowElements("input", "button", "select", "option", "optgroup", "textarea", "label", "fieldset", "legend", "output", "template", "datalist", "progress", "meter")
	p.AllowAttrs("type", "name", "value", "placeholder", "for", "min", "max", "step", "rows", "cols", "checked", "selected",
		"disabled", "readonly", "required", "maxlength", "minlength", "autocomplete", "inputmode", "pattern", "multiple", "accept", "list", "label").
		OnElements("input", "button", "select", "option", "optgroup", "textarea", "label", "output", "datalist", "progress", "meter")
	p.AllowAttrs("role", "tabindex", "title", "hidden").Globally()
	p.AllowAttrs("aria-label", "aria-labelledby", "aria-describedby", "aria-live", "aria-hidden", "aria-expanded", "aria-controls", "aria-required", "aria-invalid", "aria-atomic").Globally()
	p.AllowDataAttributes()
	return p
}()

func (r *Registry) attachTheme(s *Site, themeName string) error {
	th, err := theme.Load(r.ThemesDir, themeName, filepath.Join(r.siteDir(s.Name), "theme"))
	if err != nil {
		return err
	}
	s.theme.Store(th)
	s.Store.Render = func(d *content.Doc) (*content.Rendered, error) {
		t := s.theme.Load()
		return content.Render(d, content.RenderOptions{Section: t.RenderSection, Sanitize: sanitizer.Sanitize})
	}
	s.Store.ValidateSection = func(kind, variant string, data map[string]any) []content.FieldError {
		return s.theme.Load().ValidateSection(kind, variant, data)
	}
	return nil
}

// AddSite registers a new site with its domains (the first is primary).
func (r *Registry) AddSite(ctx context.Context, name, title, themeName string, domains []string) (*Site, error) {
	if !namePattern.MatchString(name) {
		return nil, fmt.Errorf("site name must be 2-41 lowercase letters, digits or hyphens")
	}
	if len(domains) == 0 {
		return nil, fmt.Errorf("at least one domain is required")
	}
	if themeName == "" {
		themeName = "article"
	}
	if _, err := theme.Load(r.ThemesDir, themeName, ""); err != nil {
		return nil, err
	}
	tx, err := r.control.W.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `INSERT INTO sites (name, theme, created_at) VALUES (?, ?, ?)`, name, themeName, db.Now()); err != nil {
		return nil, fmt.Errorf("add site %s: %w", name, err)
	}
	for i, d := range domains {
		host := NormalizeHost(d)
		if host == "" {
			return nil, fmt.Errorf("invalid domain %q", d)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO domains (host, site, is_primary) VALUES (?, ?, ?)`, host, name, i == 0); err != nil {
			return nil, fmt.Errorf("domain %s: %w", host, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	s, err := r.openSite(ctx, name, themeName)
	if err != nil {
		return nil, err
	}
	st := s.Store.Settings()
	st.Title = title
	if st.Title == "" {
		st.Title = name
	}
	if err := s.Store.SaveSettings(ctx, st, "system"); err != nil {
		return nil, err
	}
	return s, nil
}

// SetTheme switches a site's theme and re-renders its entries.
func (r *Registry) SetTheme(ctx context.Context, name, themeName string) error {
	s := r.Site(name)
	if s == nil {
		return fmt.Errorf("unknown site %q", name)
	}
	if err := r.attachTheme(s, themeName); err != nil {
		return err
	}
	if _, err := r.control.W.ExecContext(ctx, `UPDATE sites SET theme = ? WHERE name = ?`, themeName, name); err != nil {
		return err
	}
	_, err := s.Store.RegenerateHTML(ctx)
	return err
}

// ReloadTheme re-reads a site's theme files (for theme development).
func (r *Registry) ReloadTheme(name string) error {
	s := r.Site(name)
	if s == nil {
		return fmt.Errorf("unknown site %q", name)
	}
	return r.attachTheme(s, s.Theme().Name)
}

// Site returns a site by name.
func (r *Registry) Site(name string) *Site {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.sites[name]
}

// Sites returns every site, sorted by name.
func (r *Registry) Sites() []*Site {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]*Site, 0, len(r.sites))
	for _, s := range r.sites {
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// ErrUnknownHost means no site serves the host.
var ErrUnknownHost = errors.New("unknown host")

// ForHost finds the site for a Host header. A "www." host that is not
// registered resolves to the bare domain (the caller redirects).
func (r *Registry) ForHost(host string) (*Site, error) {
	h := NormalizeHost(host)
	r.mu.RLock()
	defer r.mu.RUnlock()
	if s := r.hosts[h]; s != nil {
		return s, nil
	}
	if bare, ok := strings.CutPrefix(h, "www."); ok {
		if s := r.hosts[bare]; s != nil {
			return s, nil
		}
	}
	return nil, ErrUnknownHost
}

// NormalizeHost lowercases a host and strips any port and trailing dot.
func NormalizeHost(h string) string {
	h = strings.ToLower(strings.TrimSpace(h))
	if i := strings.LastIndexByte(h, ':'); i >= 0 && !strings.Contains(h[i:], "]") {
		h = h[:i]
	}
	h = strings.TrimSuffix(h, ".")
	for _, c := range h {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '.') {
			return ""
		}
	}
	return h
}

// Control exposes control.db for other packages (jobs).
func (r *Registry) Control() *sql.DB { return r.control.W }

// ControlDB exposes control.db as a reader/writer pair (accounts, sessions).
func (r *Registry) ControlDB() *db.Pair { return r.control }
