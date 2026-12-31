// Package admin is the server-rendered admin: htmx pages for people, plus
// the TipTap editor host page. Every change goes through the site store, so
// the admin, agents and the importer share one validated write path.
package admin

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"path"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/marto-karanja/sheaf-cms/internal/auth"
	"github.com/marto-karanja/sheaf-cms/internal/content"
	"github.com/marto-karanja/sheaf-cms/internal/shop"
	"github.com/marto-karanja/sheaf-cms/internal/site"
	"github.com/marto-karanja/sheaf-cms/internal/tenant"
	"github.com/marto-karanja/sheaf-cms/internal/web"
)

//go:embed templates/*.html
var templateFS embed.FS

//go:embed static
var staticFS embed.FS

// CookieName is the admin session cookie (scoped to /admin).
const CookieName = "sheaf_admin"

// Admin serves /admin/ for every site on the server.
type Admin struct {
	Reg  *tenant.Registry
	Auth *auth.Store
	Web  *web.Server // renders previews with the site's theme
	// Dev allows the session cookie over plain http (local testing).
	Dev bool
	Log *slog.Logger

	mux      *http.ServeMux
	pages    map[string]*template.Template
	assetVer map[string]string
	presence presence
}

// New builds the admin.
func New(reg *tenant.Registry, w *web.Server, dev bool, log *slog.Logger) (*Admin, error) {
	if log == nil {
		log = slog.Default()
	}
	a := &Admin{Reg: reg, Auth: auth.New(reg.ControlDB()), Web: w, Dev: dev, Log: log, assetVer: map[string]string{}}
	a.presence.m = map[string]map[int64]*presenceInfo{}
	if err := a.loadAssets(); err != nil {
		return nil, err
	}
	if err := a.parseTemplates(); err != nil {
		return nil, err
	}
	a.routes()
	return a, nil
}

func (a *Admin) loadAssets() error {
	return fs.WalkDir(staticFS, "static", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := staticFS.ReadFile(p)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(data)
		a.assetVer[strings.TrimPrefix(p, "static/")] = hex.EncodeToString(sum[:5])
		return nil
	})
}

// ServeHTTP implements http.Handler.
func (a *Admin) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "same-origin")
	h.Set("X-Frame-Options", "SAMEORIGIN")
	h.Set("X-Robots-Tag", "noindex, nofollow")
	if !strings.Contains(r.URL.Path, "/preview") {
		h.Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data: https: http:; style-src 'self' 'unsafe-inline'; "+
			"script-src 'self'; connect-src 'self'; frame-src 'self'; object-src 'none'; base-uri 'none'; form-action 'self'; frame-ancestors 'self'")
	}
	if r.Method == http.MethodPost {
		r.Body = http.MaxBytesReader(w, r.Body, 80<<20)
	}
	a.mux.ServeHTTP(w, r)
}

// ---------- request context ----------

type req struct {
	a    *Admin
	w    http.ResponseWriter
	r    *http.Request
	ctx  context.Context
	user *auth.User
	sess *auth.Session
	site *tenant.Site
	role string // effective role on site ("owner" for owners)

	names map[int64]string
}

type httpError struct {
	code int
	msg  string
}

func (e *httpError) Error() string { return e.msg }

func errStatus(code int, format string, args ...any) error {
	return &httpError{code: code, msg: fmt.Sprintf(format, args...)}
}

var (
	errForbidden = errStatus(http.StatusForbidden, "You do not have permission to do that.")
	errNotFound  = errStatus(http.StatusNotFound, "Not found.")
)

func (q *req) can(c auth.Cap) bool { return q.site != nil && auth.RoleCan(q.role, c) }

func (q *req) actor() string {
	if q.user == nil {
		return "anonymous"
	}
	return "user:" + strconv.FormatInt(q.user.ID, 10)
}

func (q *req) base() string { return "/admin/s/" + q.site.Name }

func (q *req) wantsJSON() bool {
	return strings.Contains(q.r.Header.Get("Accept"), "application/json") || strings.Contains(q.r.Header.Get("Content-Type"), "application/json")
}

func (q *req) isHTMX() bool { return q.r.Header.Get("HX-Request") == "true" }

// actorName turns "user:12" into a display name.
func (q *req) actorName(actor string) string {
	id, ok := strings.CutPrefix(actor, "user:")
	if !ok {
		return actor
	}
	if q.names == nil {
		q.names, _ = q.a.Auth.Names(q.ctx)
	}
	n, _ := strconv.ParseInt(id, 10, 64)
	if name := q.names[n]; name != "" {
		return name
	}
	return actor
}

func (q *req) redirect(to string) error {
	if q.isHTMX() {
		q.w.Header().Set("HX-Redirect", to)
		q.w.WriteHeader(http.StatusOK)
		return nil
	}
	http.Redirect(q.w, q.r, to, http.StatusSeeOther)
	return nil
}

// back redirects with a flash message in the query string.
func (q *req) back(to, msg string) error {
	if msg != "" {
		sep := "?"
		if strings.Contains(to, "?") {
			sep = "&"
		}
		to += sep + "msg=" + url.QueryEscape(msg)
	}
	return q.redirect(to)
}

func (q *req) json(code int, v any) error {
	q.w.Header().Set("Content-Type", "application/json; charset=utf-8")
	q.w.WriteHeader(code)
	return json.NewEncoder(q.w).Encode(v)
}

func (q *req) formInt(name string) int64 {
	n, _ := strconv.ParseInt(strings.TrimSpace(q.r.FormValue(name)), 10, 64)
	return n
}

func (q *req) pathInt(name string) int64 {
	n, _ := strconv.ParseInt(q.r.PathValue(name), 10, 64)
	return n
}

type handler func(q *req) error

func (a *Admin) serve(q *req, h handler) {
	defer func() {
		if v := recover(); v != nil {
			a.Log.Error("admin panic", "path", q.r.URL.Path, "err", v)
			http.Error(q.w, "Internal Server Error", http.StatusInternalServerError)
		}
	}()
	if err := h(q); err != nil {
		a.fail(q, err)
	}
}

func (a *Admin) fail(q *req, err error) {
	code, msg := http.StatusInternalServerError, "Something went wrong. The error was logged."
	var he *httpError
	switch {
	case errors.As(err, &he):
		code, msg = he.code, he.msg
	case errors.Is(err, site.ErrNotFound), errors.Is(err, auth.ErrNotFound):
		code, msg = http.StatusNotFound, "Not found."
	default:
		a.Log.Error("admin error", "path", q.r.URL.Path, "err", err)
	}
	if q.wantsJSON() {
		_ = q.json(code, map[string]any{"error": msg})
		return
	}
	if q.isHTMX() {
		q.w.Header().Set("HX-Retarget", "#flash")
		q.w.Header().Set("HX-Reswap", "innerHTML")
		q.w.WriteHeader(http.StatusOK)
		fmt.Fprintf(q.w, `<div class="flash flash--error" role="alert">%s</div>`, template.HTMLEscapeString(msg))
		return
	}
	q.w.WriteHeader(code)
	_ = a.render(q, "error", "Error", "", map[string]any{"Code": code, "Message": msg})
}

// ---------- middleware ----------

func (a *Admin) loadSession(q *req) {
	c, err := q.r.Cookie(CookieName)
	if err != nil {
		return
	}
	sess, u, err := a.Auth.SessionByToken(q.ctx, c.Value)
	if err != nil {
		return
	}
	q.sess, q.user = sess, u
}

func (a *Admin) newReq(w http.ResponseWriter, r *http.Request) *req {
	return &req{a: a, w: w, r: r, ctx: r.Context()}
}

// public handlers work without a login (login, invitations, assets).
func (a *Admin) public(h handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		q := a.newReq(w, r)
		a.loadSession(q)
		if r.Method == http.MethodPost && !a.sameOrigin(r) {
			a.fail(q, errStatus(http.StatusForbidden, "Cross-site request refused."))
			return
		}
		a.serve(q, h)
	}
}

// needs2FA reports whether the user's roles require TOTP.
func (a *Admin) needs2FA(ctx context.Context, u *auth.User) bool {
	if u.Owner {
		return true
	}
	ms, _ := a.Auth.Memberships(ctx, u.ID)
	for _, role := range ms {
		if auth.RoleNeeds2FA(role) {
			return true
		}
	}
	return false
}

// user handlers need a logged-in, verified account.
func (a *Admin) user(h handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		q := a.newReq(w, r)
		a.loadSession(q)
		if q.user == nil {
			if q.wantsJSON() {
				_ = q.json(http.StatusUnauthorized, map[string]any{"error": "Your session ended. Log in again in another tab, then retry."})
				return
			}
			next := r.URL.RequestURI()
			if r.Method != http.MethodGet {
				next = "/admin/"
			}
			http.Redirect(w, r, "/admin/login?next="+url.QueryEscape(next), http.StatusSeeOther)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			if !a.sameOrigin(r) || !a.csrfOK(q) {
				a.fail(q, errStatus(http.StatusForbidden, "The form expired or came from another site. Reload the page and try again."))
				return
			}
		}
		// 2FA: verify this session, or set it up when a role requires it.
		if q.user.TOTPEnabled && !q.sess.MFAOK && r.URL.Path != "/admin/logout" {
			http.Redirect(w, r, "/admin/login/2fa", http.StatusSeeOther)
			return
		}
		if !q.user.TOTPEnabled && a.needs2FA(q.ctx, q.user) && !strings.HasPrefix(r.URL.Path, "/admin/account") {
			if q.wantsJSON() {
				_ = q.json(http.StatusForbidden, map[string]any{"error": "Set up two-factor authentication first."})
				return
			}
			http.Redirect(w, r, "/admin/account/2fa?required=1", http.StatusSeeOther)
			return
		}
		a.serve(q, h)
	}
}

// site handlers act on /admin/s/{site}/ and need a capability there.
func (a *Admin) site(c auth.Cap, h handler) http.HandlerFunc {
	return a.user(func(q *req) error {
		q.site = a.Reg.Site(q.r.PathValue("site"))
		if q.site == nil {
			return errNotFound
		}
		role, err := a.Auth.RoleOn(q.ctx, q.user, q.site.Name)
		if err != nil {
			return err
		}
		if role == "" {
			return errStatus(http.StatusForbidden, "You are not a member of %s.", q.site.Name)
		}
		q.role = role
		if !q.can(c) {
			return errForbidden
		}
		return h(q)
	})
}

func (a *Admin) csrfOK(q *req) bool {
	tok := q.r.Header.Get("X-CSRF-Token")
	if tok == "" {
		tok = q.r.FormValue("_csrf")
	}
	return tok != "" && subtle.ConstantTimeCompare([]byte(tok), []byte(q.sess.CSRF)) == 1
}

// sameOrigin rejects POSTs whose Origin (or Referer) names another host.
func (a *Admin) sameOrigin(r *http.Request) bool {
	src := r.Header.Get("Origin")
	if src == "" || src == "null" {
		src = r.Header.Get("Referer")
	}
	if src == "" {
		return true // non-browser clients; CSRF tokens still apply
	}
	u, err := url.Parse(src)
	if err != nil {
		return false
	}
	return strings.EqualFold(u.Host, r.Host)
}

func (a *Admin) setSessionCookie(q *req, tok string) {
	http.SetCookie(q.w, &http.Cookie{
		Name: CookieName, Value: tok, Path: "/admin", HttpOnly: true, SameSite: http.SameSiteLaxMode,
		Secure:  !a.Dev || q.r.TLS != nil || q.r.Header.Get("X-Forwarded-Proto") == "https",
		Expires: time.Now().Add(auth.SessionTTL),
	})
}

func (a *Admin) clearSessionCookie(q *req) {
	http.SetCookie(q.w, &http.Cookie{Name: CookieName, Value: "", Path: "/admin", HttpOnly: true, MaxAge: -1})
}

// ---------- rendering ----------

// SiteLink is a site in the switcher.
type SiteLink struct {
	Name, Title, Role string
	Current           bool
}

type pageData struct {
	Title     string
	Nav       string
	User      *auth.User
	Site      *tenant.Site
	SiteTitle string
	Role      string
	Sites     []SiteLink
	Unread    int
	CSRF      string
	Msg       string
	Base      string
	Wide      bool
	D         any

	q *req
}

// Can reports a capability on the current site (for templates).
func (p *pageData) Can(c string) bool { return p.q != nil && p.q.can(auth.Cap(c)) }

// Actor is a display name for an actor string.
func (p *pageData) Actor(a string) string { return p.q.actorName(a) }

// Asset returns a cache-busting URL for a static file.
func (p *pageData) Asset(name string) string {
	return "/admin/static/" + name + "?v=" + p.q.a.assetVer[name]
}

func (a *Admin) sites(q *req) []SiteLink {
	if q.user == nil {
		return nil
	}
	ms, _ := a.Auth.Memberships(q.ctx, q.user.ID)
	var out []SiteLink
	for _, s := range a.Reg.Sites() {
		role := ms[s.Name]
		if q.user.Owner {
			role = "owner"
		}
		if role == "" {
			continue
		}
		out = append(out, SiteLink{Name: s.Name, Title: s.Store.Settings().Title, Role: role, Current: q.site != nil && q.site.Name == s.Name})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Title < out[j].Title })
	return out
}

func (a *Admin) render(q *req, page, title, nav string, d any) error {
	t := a.pages[page]
	if t == nil {
		return fmt.Errorf("admin: no template %q", page)
	}
	p := &pageData{Title: title, Nav: nav, User: q.user, D: d, q: q, Msg: q.r.URL.Query().Get("msg")}
	if q.sess != nil {
		p.CSRF = q.sess.CSRF
	}
	if q.site != nil {
		p.Site, p.Role, p.Base = q.site, q.role, q.base()
		p.SiteTitle = q.site.Store.Settings().Title
	}
	if q.user != nil {
		p.Sites = a.sites(q)
		p.Unread = a.Auth.UnreadCount(q.ctx, q.user.ID)
	}
	if page == "editor" {
		p.Wide = true
	}
	q.w.Header().Set("Content-Type", "text/html; charset=utf-8")
	return t.ExecuteTemplate(q.w, "layout", p)
}

// fragment renders a named template block alone (htmx swaps).
func (a *Admin) fragment(q *req, page, name string, d any) error {
	t := a.pages[page]
	if t == nil {
		return fmt.Errorf("admin: no template %q", page)
	}
	p := &pageData{D: d, q: q, User: q.user}
	if q.sess != nil {
		p.CSRF = q.sess.CSRF
	}
	if q.site != nil {
		p.Site, p.Role, p.Base = q.site, q.role, q.base()
	}
	q.w.Header().Set("Content-Type", "text/html; charset=utf-8")
	return t.ExecuteTemplate(q.w, name, p)
}

var funcs = template.FuncMap{
	"ago": func(t time.Time) string {
		if t.IsZero() {
			return "never"
		}
		d := time.Since(t)
		switch {
		case d < 0:
			return "in " + humanDur(-d)
		case d < time.Minute:
			return "just now"
		}
		return humanDur(d) + " ago"
	},
	"date": func(t time.Time) string {
		if t.IsZero() {
			return ""
		}
		return t.Local().Format("Jan 2, 2006 15:04")
	},
	"dateinput": func(t any) string {
		switch v := t.(type) {
		case time.Time:
			if v.IsZero() {
				return ""
			}
			return v.Local().Format("2006-01-02T15:04")
		case *time.Time:
			if v == nil || v.IsZero() {
				return ""
			}
			return v.Local().Format("2006-01-02T15:04")
		}
		return ""
	},
	"json": func(v any) (template.JS, error) {
		b, err := json.Marshal(v)
		return template.JS(b), err
	},
	"jsonText": func(v any) string {
		b, _ := json.MarshalIndent(v, "", "  ")
		return string(b)
	},
	"roleLabel": func(r string) string {
		if l := auth.RoleLabels[r]; l != "" {
			return l
		}
		return r
	},
	"roleHelp":    func(r string) string { return auth.RoleHelp[r] },
	"roles":       func() []string { return auth.Roles },
	"statusLabel": statusLabel,
	"money":       shop.FormatMoney,
	"decimal":     shop.Decimal,
	"add":         func(a, b int) int { return a + b },
	"sub":         func(a, b int) int { return a - b },
	"join":        strings.Join,
	"hasPrefix":   strings.HasPrefix,
	"trimPrefix":  strings.TrimPrefix,
	"lower":       strings.ToLower,
	"trunc": func(n int, s string) string {
		r := []rune(s)
		if len(r) <= n {
			return s
		}
		return string(r[:n]) + "…"
	},
	"contains": func(list []string, s string) bool {
		for _, x := range list {
			if x == s {
				return true
			}
		}
		return false
	},
	"dict": func(kv ...any) map[string]any {
		m := map[string]any{}
		for i := 0; i+1 < len(kv); i += 2 {
			m[fmt.Sprint(kv[i])] = kv[i+1]
		}
		return m
	},
	"basename": path.Base,
	"bytes": func(n int64) string {
		switch {
		case n >= 1<<20:
			return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
		case n >= 1<<10:
			return fmt.Sprintf("%.0f KB", float64(n)/(1<<10))
		}
		return fmt.Sprintf("%d B", n)
	},
	"safeHTML": func(s string) template.HTML { return template.HTML(s) }, // only for server-escaped diff HTML
	"list":     func(v ...string) []string { return v },
	// qs re-encodes a query without the named key, for pagers and return links.
	"qs": func(v url.Values, drop string) template.URL {
		c := url.Values{}
		for k, vals := range v {
			if k != drop && k != "msg" {
				c[k] = vals
			}
		}
		return template.URL(c.Encode())
	},
	// jsonHTML is JSON for a <script type="application/json"> body: < > & are
	// escaped by json.Marshal, so it cannot close the script element.
	"jsonHTML": func(v any) (template.JS, error) {
		b, err := json.Marshal(v)
		return template.JS(b), err
	},
	// safeCSS is for theme token CSS built by the server from validated tokens.
	"safeCSS": func(s string) template.CSS { return template.CSS(s) },
	"has": func(list []int64, id int64) bool {
		for _, x := range list {
			if x == id {
				return true
			}
		}
		return false
	},
	"wordDiff": func(a, b string) template.HTML { return template.HTML(content.WordDiff(a, b)) },
	"pages": func(total, per int) int {
		if per <= 0 {
			return 1
		}
		return max(1, (total+per-1)/per)
	},
}

func humanDur(d time.Duration) string {
	switch {
	case d < time.Hour:
		return fmt.Sprintf("%d min", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%d h", int(d.Hours()))
	case d < 60*24*time.Hour:
		return fmt.Sprintf("%d days", int(d.Hours()/24))
	}
	return fmt.Sprintf("%d months", int(d.Hours()/24/30))
}

func statusLabel(s string) string {
	switch s {
	case "in_review":
		return "In review"
	case "draft":
		return "Draft"
	case "scheduled":
		return "Scheduled"
	case "published":
		return "Published"
	case "trashed":
		return "Trash"
	}
	return s
}

func (a *Admin) parseTemplates() error {
	base, err := template.New("").Funcs(funcs).ParseFS(templateFS, "templates/layout.html", "templates/partials.html")
	if err != nil {
		return err
	}
	entries, err := fs.ReadDir(templateFS, "templates")
	if err != nil {
		return err
	}
	a.pages = map[string]*template.Template{}
	for _, e := range entries {
		name := strings.TrimSuffix(e.Name(), ".html")
		if name == "layout" || name == "partials" {
			continue
		}
		t, err := template.Must(base.Clone()).ParseFS(templateFS, "templates/"+e.Name())
		if err != nil {
			return fmt.Errorf("admin template %s: %w", name, err)
		}
		a.pages[name] = t
	}
	return nil
}

func (a *Admin) serveStatic(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("file")
	data, err := staticFS.ReadFile("static/" + name)
	if err != nil || strings.Contains(name, "..") {
		http.NotFound(w, r)
		return
	}
	switch path.Ext(name) {
	case ".js":
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
	case ".css":
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
	case ".svg":
		w.Header().Set("Content-Type", "image/svg+xml")
	}
	if r.URL.Query().Get("v") != "" {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		w.Header().Set("Cache-Control", "public, max-age=300")
	}
	w.Write(data)
}

// ---------- presence ----------

type presenceInfo struct {
	UserID      int64
	Name        string
	Mode        string // edit, suggest, read
	Seen        time.Time
	TakenOverBy string
}

type presence struct {
	mu sync.Mutex
	m  map[string]map[int64]*presenceInfo // "site|entry" -> user -> info
}

const presenceTTL = 50 * time.Second

// ping records a user on an entry and returns the others there. takeOver
// marks other editors as taken over (their next ping turns read-only).
func (p *presence) ping(key string, u *auth.User, mode string, takeOver bool) (others []presenceInfo, takenBy string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now()
	m := p.m[key]
	if m == nil {
		m = map[int64]*presenceInfo{}
		p.m[key] = m
	}
	me := m[u.ID]
	if me == nil {
		me = &presenceInfo{UserID: u.ID}
		m[u.ID] = me
	}
	me.Name, me.Mode, me.Seen = u.Name, mode, now
	takenBy, me.TakenOverBy = me.TakenOverBy, ""
	for id, o := range m {
		if now.Sub(o.Seen) > presenceTTL {
			delete(m, id)
			continue
		}
		if id == u.ID {
			continue
		}
		if takeOver && o.Mode == "edit" {
			o.TakenOverBy, o.Mode = u.Name, "read"
		}
		others = append(others, *o)
	}
	if len(p.m) > 5000 { // bound memory
		for k, mm := range p.m {
			if len(mm) == 0 {
				delete(p.m, k)
			}
		}
	}
	return others, takenBy
}

// editing returns another user currently editing the entry, if any.
func (p *presence) editing(key string, self int64) *presenceInfo {
	p.mu.Lock()
	defer p.mu.Unlock()
	for id, o := range p.m[key] {
		if id != self && o.Mode == "edit" && time.Since(o.Seen) < presenceTTL {
			c := *o
			return &c
		}
	}
	return nil
}
