// Package site is one site's data: entries, terms, SEO, redirects, menus,
// settings, revisions and the audit log, all in that site's site.db.
package site

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/marto-karanja/sheaf-cms/internal/content"
	"github.com/marto-karanja/sheaf-cms/internal/db"
)

// Errors returned by the store.
var (
	ErrNotFound = errors.New("not found")
)

// ConflictError means the caller's base version is stale.
type ConflictError struct {
	Current int      `json:"current_version"`
	Changed []string `json:"changed_blocks"`
}

func (e *ConflictError) Error() string {
	return fmt.Sprintf("version conflict: entry is at version %d; changed blocks: %s", e.Current, strings.Join(e.Changed, ", "))
}

// Settings are per-site options stored under the "site" settings key.
type Settings struct {
	Title        string         `json:"title"`
	Tagline      string         `json:"tagline,omitempty"`
	Description  string         `json:"description,omitempty"`
	Language     string         `json:"language"`
	Permalink    string         `json:"permalink"`
	PostsPerPage int            `json:"posts_per_page"`
	Tokens       map[string]any `json:"tokens,omitempty"`  // overrides theme tokens
	Options      map[string]any `json:"options,omitempty"` // theme options
	Robots       string         `json:"robots_txt,omitempty"`
	Organization string         `json:"organization,omitempty"`
	FrontPage    string         `json:"front_page,omitempty"` // page slug shown at /; empty = latest posts
	// TitleSeparator sits between a page title and the site name ("-").
	TitleSeparator string          `json:"title_separator,omitempty"`
	PostsPage      string          `json:"posts_page,omitempty"` // page slug that lists posts when FrontPage is set
	Comments       CommentSettings `json:"comments"`
	// ShopEnabled turns on /shop/, the cart, checkout and product pages.
	ShopEnabled bool `json:"shop_enabled,omitempty"`
}

func (s *Settings) fill() {
	if s.Language == "" {
		s.Language = "en"
	}
	if s.Permalink == "" {
		s.Permalink = "/%postname%/"
	}
	if s.PostsPerPage <= 0 {
		s.PostsPerPage = 10
	}
}

// Store is one site's database.
type Store struct {
	Name string
	db   *db.Pair

	// Render turns a block document into HTML (set by the tenant registry
	// with the site's theme).
	Render func(*content.Doc) (*content.Rendered, error)
	// ValidateSection checks section blocks against the theme.
	ValidateSection content.SectionValidator
	// OnChange is called after every committed content change.
	OnChange func()

	mu       sync.RWMutex
	settings Settings

	stmts sync.Map // query -> *sql.Stmt on the reader pool

	// approved holds approved-comment counts per entry (nil = not loaded),
	// so pages without comments skip the thread query.
	approvedMu  sync.Mutex
	approved    map[int64]int
	approvedGen int64

	menuMu    sync.Mutex
	menuRev   int64
	menuCache map[string][]MenuItem
}

// rq runs a read query through a cached prepared statement, so hot queries
// are parsed once rather than on every request.
func (s *Store) rq(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	st, err := s.prepared(ctx, query)
	if err != nil {
		return nil, err
	}
	return st.QueryContext(ctx, args...)
}

func (s *Store) rqRow(ctx context.Context, query string, args ...any) *sql.Row {
	st, err := s.prepared(ctx, query)
	if err != nil {
		return s.db.R.QueryRowContext(ctx, query, args...)
	}
	return st.QueryRowContext(ctx, args...)
}

func (s *Store) prepared(ctx context.Context, query string) (*sql.Stmt, error) {
	if v, ok := s.stmts.Load(query); ok {
		return v.(*sql.Stmt), nil
	}
	st, err := s.db.R.PrepareContext(ctx, query)
	if err != nil {
		return nil, err
	}
	if prev, loaded := s.stmts.LoadOrStore(query, st); loaded {
		st.Close()
		return prev.(*sql.Stmt), nil
	}
	return st, nil
}

// readQuerier adapts the prepared-statement cache to the querier interface.
type readQuerier struct{ s *Store }

func (q readQuerier) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	return q.s.rqRow(ctx, query, args...)
}

func (q readQuerier) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	return q.s.rq(ctx, query, args...)
}

// Open opens (creating if needed) the site database in dir.
func Open(name, dir string) (*Store, error) {
	p, err := db.Open(filepath.Join(dir, "site.db"), 4)
	if err != nil {
		return nil, err
	}
	if err := db.Migrate(p, "site"); err != nil {
		p.Close()
		return nil, err
	}
	s := &Store{Name: name, db: p}
	s.Render = func(d *content.Doc) (*content.Rendered, error) { return content.Render(d, content.RenderOptions{}) }
	if err := s.loadSettings(context.Background()); err != nil {
		p.Close()
		return nil, err
	}
	return s, nil
}

// DB returns the site database, for packages that keep their own tables in it
// (the shop).
func (s *Store) DB() *db.Pair { return s.db }

// Close closes the database.
func (s *Store) Close() error {
	s.stmts.Range(func(_, v any) bool { v.(*sql.Stmt).Close(); return true })
	return s.db.Close()
}

// Settings returns a copy of the site settings.
func (s *Store) Settings() Settings {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.settings
}

func (s *Store) loadSettings(ctx context.Context) error {
	var raw string
	err := s.db.R.QueryRowContext(ctx, `SELECT value_json FROM settings WHERE key = 'site'`).Scan(&raw)
	var st Settings
	switch {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return err
	default:
		if err := json.Unmarshal([]byte(raw), &st); err != nil {
			return fmt.Errorf("site settings: %w", err)
		}
	}
	st.fill()
	s.mu.Lock()
	s.settings = st
	s.mu.Unlock()
	return nil
}

// SaveSettings stores the site settings.
func (s *Store) SaveSettings(ctx context.Context, st Settings, actor string) error {
	st.fill()
	if !strings.Contains(st.Permalink, "%postname%") && !strings.Contains(st.Permalink, "%post_id%") {
		return fmt.Errorf("permalink must contain %%postname%% or %%post_id%%")
	}
	data, err := json.Marshal(st)
	if err != nil {
		return err
	}
	err = s.write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO settings (key, value_json) VALUES ('site', ?)
			ON CONFLICT(key) DO UPDATE SET value_json = excluded.value_json`, string(data)); err != nil {
			return err
		}
		return audit(ctx, tx, actor, "settings.update", "site", nil)
	})
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.settings = st
	s.mu.Unlock()
	return nil
}

// Rev returns the content revision counter (changes on every write).
func (s *Store) Rev(ctx context.Context) (int64, error) {
	var v int64
	err := s.rqRow(ctx, `SELECT value FROM meta WHERE key = 'rev'`).Scan(&v)
	return v, err
}

// write runs fn in an immediate transaction, bumps the revision counter and
// notifies OnChange.
func (s *Store) write(ctx context.Context, fn func(tx *sql.Tx) error) error {
	tx, err := s.db.W.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		tx.Rollback()
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE meta SET value = value + 1 WHERE key = 'rev'`); err != nil {
		tx.Rollback()
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.commentsChanged()
	if s.OnChange != nil {
		s.OnChange()
	}
	return nil
}

func audit(ctx context.Context, tx *sql.Tx, actor, action, target string, detail any) error {
	d := "{}"
	if detail != nil {
		b, err := json.Marshal(detail)
		if err != nil {
			return err
		}
		d = string(b)
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO audit_log (at, actor, action, target, detail_json, request_id) VALUES (?, ?, ?, ?, ?, ?)`,
		db.Now(), actor, action, target, d, requestID(ctx))
	return err
}

// AuditEntry is one audit log row.
type AuditEntry struct {
	At        time.Time       `json:"at"`
	Actor     string          `json:"actor"`
	Action    string          `json:"action"`
	Target    string          `json:"target"`
	Detail    json.RawMessage `json:"detail"`
	RequestID string          `json:"request_id,omitempty"`
}

// Audit returns the most recent audit entries, newest first.
func (s *Store) Audit(ctx context.Context, limit int) ([]AuditEntry, error) {
	rows, err := s.db.R.QueryContext(ctx, `SELECT at, actor, action, target, detail_json FROM audit_log ORDER BY id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AuditEntry
	for rows.Next() {
		var a AuditEntry
		var at, detail string
		if err := rows.Scan(&at, &a.Actor, &a.Action, &a.Target, &detail); err != nil {
			return nil, err
		}
		a.At, a.Detail = db.ParseTime(at), json.RawMessage(detail)
		out = append(out, a)
	}
	return out, rows.Err()
}

// CommentSettings control public comments. The zero value means comments
// are on, first comments from new emails are held, and nothing auto-closes.
type CommentSettings struct {
	Disabled       bool `json:"disabled,omitempty"`         // no comments anywhere
	CloseAfterDays int  `json:"close_after_days,omitempty"` // 0 = never
	HoldAll        bool `json:"hold_all,omitempty"`         // every comment needs approval
	PerPage        int  `json:"per_page,omitempty"`         // top-level comments per page (default 50)
}

// writeQuiet is write without bumping the revision counter, for changes
// that do not affect public pages (pending comments, notes, counters).
func (s *Store) writeQuiet(ctx context.Context, fn func(tx *sql.Tx) error) error {
	tx, err := s.db.W.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		tx.Rollback()
		return err
	}
	return tx.Commit()
}
