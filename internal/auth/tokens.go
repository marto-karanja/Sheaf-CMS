package auth

import (
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/marto-karanja/sheaf-cms/internal/db"
)

// Token scopes. publish, comments:moderate and the shop scopes are never granted by default.
const (
	ScopeRead        = "read"
	ScopeDrafts      = "drafts:write"
	ScopeSEO         = "seo:write"
	ScopeMedia       = "media:write"
	ScopeStructure   = "structure:write"
	ScopePublish     = "publish"
	ScopeModeration  = "comments:moderate"
	ScopeShopRead    = "shop:read"
	ScopeShopWrite   = "shop:write"
	ScopeOrdersRead  = "orders:read"
	ScopeOrdersWrite = "orders:write"
)

// Scopes lists every scope with a description, for the admin and CLI.
var Scopes = []struct{ Name, Help string }{
	{ScopeRead, "Read entries, schemas, media, suggestions and history"},
	{ScopeDrafts, "Create drafts and edit entries (live entries get suggestions, not edits)"},
	{ScopeSEO, "Change SEO titles, descriptions and other SEO fields"},
	{ScopeMedia, "Upload media and edit alt text"},
	{ScopeStructure, "Change redirects, categories, tags and menus"},
	{ScopePublish, "Publish, schedule and edit live entries directly (off by default)"},
	{ScopeModeration, "Sort the comment queue and draft replies for approval (off by default)"},
	{ScopeShopRead, "Read the shop: products with supplier links and costs, stock and settings (off by default)"},
	{ScopeShopWrite, "Change products, prices and stock (off by default)"},
	{ScopeOrdersRead, "Read orders, which hold customers' names, emails and addresses (off by default)"},
	{ScopeOrdersWrite, "Mark orders ordered, shipped, delivered or cancelled; this emails customers (off by default)"},
}

// DefaultScopes are given when none are chosen.
var DefaultScopes = []string{ScopeRead, ScopeDrafts, ScopeSEO}

// ValidScope reports whether s is a known scope.
func ValidScope(s string) bool {
	for _, x := range Scopes {
		if x.Name == s {
			return true
		}
	}
	return false
}

// Token is an agent's API token.
type Token struct {
	ID         int64
	Name       string
	Prefix     string
	Sites      []string // "*" = every site
	Scopes     []string
	RateLimit  int // writes per minute
	ExpiresAt  time.Time
	CreatedBy  int64
	CreatedAt  time.Time
	LastUsedAt time.Time
	RevokedAt  time.Time
}

// Actor is the audit-log name for the token.
func (t *Token) Actor() string { return "agent:" + t.Name }

// Has reports whether the token carries a scope.
func (t *Token) Has(scope string) bool {
	for _, s := range t.Scopes {
		if s == scope {
			return true
		}
	}
	return false
}

// AllowsSite reports whether the token may touch a site.
func (t *Token) AllowsSite(site string) bool {
	for _, s := range t.Sites {
		if s == "*" || s == site {
			return true
		}
	}
	return false
}

// Active reports whether the token can be used now.
func (t *Token) Active() bool {
	return t.RevokedAt.IsZero() && (t.ExpiresAt.IsZero() || time.Now().Before(t.ExpiresAt))
}

// NewToken is the input to CreateToken.
type NewToken struct {
	Name      string
	Sites     []string
	Scopes    []string
	RateLimit int
	TTL       time.Duration // 0 = never expires
	CreatedBy int64
}

var tokenName = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{1,40}$`)

// TokenPrefix starts every token, so leaked tokens are easy to recognise.
const TokenPrefix = "sheaf_"

// ErrBadToken means a token is unknown, revoked or expired.
var ErrBadToken = errors.New("the API token is not valid (unknown, revoked or expired)")

// CreateToken stores a new token and returns it in plain text. The plain
// text is not kept: it is shown once.
func (s *Store) CreateToken(ctx context.Context, in NewToken) (string, *Token, error) {
	in.Name = strings.ToLower(strings.TrimSpace(in.Name))
	if !tokenName.MatchString(in.Name) {
		return "", nil, fmt.Errorf("token name must be 2-41 lowercase letters, digits, dots, dashes or underscores")
	}
	if len(in.Sites) == 0 {
		return "", nil, fmt.Errorf("choose at least one site")
	}
	if len(in.Scopes) == 0 {
		in.Scopes = DefaultScopes
	}
	seen := map[string]bool{}
	var scopes []string
	for _, sc := range in.Scopes {
		sc = strings.TrimSpace(sc)
		if !ValidScope(sc) {
			return "", nil, fmt.Errorf("unknown scope %q", sc)
		}
		if !seen[sc] {
			seen[sc] = true
			scopes = append(scopes, sc)
		}
	}
	sort.Strings(scopes)
	if in.RateLimit <= 0 {
		in.RateLimit = 60
	}
	plain := TokenPrefix + RandomToken(32)
	sites, _ := json.Marshal(in.Sites)
	sc, _ := json.Marshal(scopes)
	var exp any
	if in.TTL > 0 {
		exp = db.FormatTime(time.Now().Add(in.TTL))
	}
	res, err := s.db.W.ExecContext(ctx, `INSERT INTO api_tokens (name, token_hash, prefix, sites_json, scopes_json, rate_limit, expires_at, created_by, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`, in.Name, HashToken(plain), plain[:len(TokenPrefix)+6], string(sites), string(sc), in.RateLimit, exp, in.CreatedBy, db.Now())
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return "", nil, fmt.Errorf("a token named %q already exists (names stay unique so the audit log is clear)", in.Name)
		}
		return "", nil, err
	}
	id, _ := res.LastInsertId()
	t, err := s.TokenByID(ctx, id)
	return plain, t, err
}

const tokenCols = `id, name, prefix, sites_json, scopes_json, rate_limit, COALESCE(expires_at, ''), created_by, created_at, COALESCE(last_used_at, ''), COALESCE(revoked_at, '')`

func scanToken(row interface{ Scan(...any) error }) (*Token, error) {
	var t Token
	var sites, scopes, exp, created, used, revoked string
	err := row.Scan(&t.ID, &t.Name, &t.Prefix, &sites, &scopes, &t.RateLimit, &exp, &t.CreatedBy, &created, &used, &revoked)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	_ = json.Unmarshal([]byte(sites), &t.Sites)
	_ = json.Unmarshal([]byte(scopes), &t.Scopes)
	t.ExpiresAt, t.CreatedAt, t.LastUsedAt, t.RevokedAt = db.ParseTime(exp), db.ParseTime(created), db.ParseTime(used), db.ParseTime(revoked)
	return &t, nil
}

// TokenByID loads a token.
func (s *Store) TokenByID(ctx context.Context, id int64) (*Token, error) {
	return scanToken(s.db.R.QueryRowContext(ctx, `SELECT `+tokenCols+` FROM api_tokens WHERE id = ?`, id))
}

// TokenByName loads a token by name.
func (s *Store) TokenByName(ctx context.Context, name string) (*Token, error) {
	return scanToken(s.db.R.QueryRowContext(ctx, `SELECT `+tokenCols+` FROM api_tokens WHERE name = ?`, strings.ToLower(strings.TrimSpace(name))))
}

// Tokens lists tokens that may touch a site ("" = all tokens), newest first.
func (s *Store) Tokens(ctx context.Context, site string) ([]*Token, error) {
	rows, err := s.db.R.QueryContext(ctx, `SELECT `+tokenCols+` FROM api_tokens ORDER BY id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Token
	for rows.Next() {
		t, err := scanToken(rows)
		if err != nil {
			return nil, err
		}
		if site == "" || t.AllowsSite(site) {
			out = append(out, t)
		}
	}
	return out, rows.Err()
}

// TokenAuth resolves a plain token. Use is recorded at most once a minute.
func (s *Store) TokenAuth(ctx context.Context, plain string) (*Token, error) {
	if !strings.HasPrefix(plain, TokenPrefix) || len(plain) < 20 {
		return nil, ErrBadToken
	}
	t, err := scanToken(s.db.R.QueryRowContext(ctx, `SELECT `+tokenCols+` FROM api_tokens WHERE token_hash = ?`, HashToken(plain)))
	if errors.Is(err, ErrNotFound) {
		return nil, ErrBadToken
	}
	if err != nil {
		return nil, err
	}
	if !t.Active() {
		return nil, ErrBadToken
	}
	if time.Since(t.LastUsedAt) > time.Minute {
		_, _ = s.db.W.ExecContext(ctx, `UPDATE api_tokens SET last_used_at = ? WHERE id = ?`, db.Now(), t.ID)
	}
	return t, nil
}

// RevokeToken disables a token at once.
func (s *Store) RevokeToken(ctx context.Context, id int64) error {
	res, err := s.db.W.ExecContext(ctx, `UPDATE api_tokens SET revoked_at = ? WHERE id = ? AND revoked_at IS NULL`, db.Now(), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// ServerKey returns a named random key, creating it on first use.
func (s *Store) ServerKey(ctx context.Context, name string) ([]byte, error) {
	var v string
	err := s.db.R.QueryRowContext(ctx, `SELECT value FROM server_keys WHERE name = ?`, name).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		if _, err := s.db.W.ExecContext(ctx, `INSERT OR IGNORE INTO server_keys (name, value) VALUES (?, ?)`, name, hex.EncodeToString([]byte(RandomToken(32)))); err != nil {
			return nil, err
		}
		err = s.db.W.QueryRowContext(ctx, `SELECT value FROM server_keys WHERE name = ?`, name).Scan(&v)
	}
	if err != nil {
		return nil, err
	}
	return hex.DecodeString(v)
}

// RateLimiter counts writes per token in a sliding minute.
type RateLimiter struct {
	mu   sync.Mutex
	hits map[int64][]time.Time
}

// Allow records a write and reports whether it is within limit per minute.
func (r *RateLimiter) Allow(id int64, limit int) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.hits == nil {
		r.hits = map[int64][]time.Time{}
	}
	now := time.Now()
	cut := now.Add(-time.Minute)
	list := r.hits[id]
	n := 0
	for _, t := range list {
		if t.After(cut) {
			list[n] = t
			n++
		}
	}
	list = list[:n]
	if len(list) >= limit {
		r.hits[id] = list
		return false
	}
	r.hits[id] = append(list, now)
	return true
}
