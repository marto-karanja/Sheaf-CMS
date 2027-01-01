package site

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/marto-karanja/sheaf-cms/internal/content"
	"github.com/marto-karanja/sheaf-cms/internal/db"
)

// Term is a category or tag.
type Term struct {
	ID          int64  `json:"id"`
	Taxonomy    string `json:"taxonomy"`
	Slug        string `json:"slug"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Robots      string `json:"robots,omitempty"` // e.g. "noindex, follow"; blank is the default
	Count       int    `json:"count,omitempty"`
}

// TermBySlug finds a term.
func (s *Store) TermBySlug(ctx context.Context, taxonomy, slug string) (*Term, error) {
	var t Term
	err := s.rqRow(ctx, `SELECT id, taxonomy, slug, name, description, robots FROM terms WHERE taxonomy = ? AND slug = ?`,
		taxonomy, slug).Scan(&t.ID, &t.Taxonomy, &t.Slug, &t.Name, &t.Description, &t.Robots)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return &t, err
}

// ListTerms lists a taxonomy with counts of published entries.
func (s *Store) ListTerms(ctx context.Context, taxonomy string) ([]Term, error) {
	rows, err := s.db.R.QueryContext(ctx, `SELECT t.id, t.taxonomy, t.slug, t.name, t.description, t.robots,
		(SELECT COUNT(*) FROM entry_terms et JOIN entries e ON e.id = et.entry_id WHERE et.term_id = t.id AND e.status = 'published')
		FROM terms t WHERE t.taxonomy = ? ORDER BY t.name`, taxonomy)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Term
	for rows.Next() {
		var t Term
		if err := rows.Scan(&t.ID, &t.Taxonomy, &t.Slug, &t.Name, &t.Description, &t.Robots, &t.Count); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func (s *Store) loadTerms(ctx context.Context, q querier, entries []*Entry) error {
	if len(entries) == 0 {
		return nil
	}
	byID := map[int64]*Entry{}
	ph := make([]string, len(entries))
	args := make([]any, len(entries))
	for i, e := range entries {
		byID[e.ID] = e
		e.Categories, e.Tags = nil, nil
		ph[i], args[i] = "?", e.ID
	}
	rows, err := q.QueryContext(ctx, `SELECT et.entry_id, t.id, t.taxonomy, t.slug, t.name, t.description
		FROM entry_terms et JOIN terms t ON t.id = et.term_id
		WHERE et.entry_id IN (`+strings.Join(ph, ",")+`) ORDER BY et.position, t.name`, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var eid int64
		var t Term
		if err := rows.Scan(&eid, &t.ID, &t.Taxonomy, &t.Slug, &t.Name, &t.Description); err != nil {
			return err
		}
		e := byID[eid]
		switch t.Taxonomy {
		case "category":
			e.Categories = append(e.Categories, t)
		case "tag":
			e.Tags = append(e.Tags, t)
		}
	}
	return rows.Err()
}

// setTerms replaces an entry's terms in one taxonomy. Each ref is a name or a
// slug; unknown terms are created. The first category is the primary one.
func setTerms(ctx context.Context, tx *sql.Tx, entryID int64, taxonomy string, refs []string) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM entry_terms WHERE entry_id = ? AND term_id IN (SELECT id FROM terms WHERE taxonomy = ?)`,
		entryID, taxonomy); err != nil {
		return err
	}
	seen := map[string]bool{}
	for pos, ref := range refs {
		ref = strings.TrimSpace(ref)
		slug := content.Slugify(ref)
		if slug == "" || seen[slug] {
			continue
		}
		seen[slug] = true
		name := ref
		if name == slug {
			name = humanize(slug)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO terms (taxonomy, slug, name) VALUES (?, ?, ?) ON CONFLICT(taxonomy, slug) DO NOTHING`,
			taxonomy, slug, name); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO entry_terms (entry_id, term_id, position)
			SELECT ?, id, ? FROM terms WHERE taxonomy = ? AND slug = ?`, entryID, pos, taxonomy, slug); err != nil {
			return err
		}
	}
	return nil
}

func humanize(slug string) string {
	words := strings.Split(slug, "-")
	for i, w := range words {
		if w != "" {
			words[i] = strings.ToUpper(w[:1]) + w[1:]
		}
	}
	return strings.Join(words, " ")
}

// Redirect is one redirect rule.
type Redirect struct {
	From   string `json:"from"`
	To     string `json:"to"`
	Code   int    `json:"code"`
	Hits   int    `json:"hits"`
	Source string `json:"source"`
}

// LookupRedirect finds a redirect for path and counts the hit.
func (s *Store) LookupRedirect(ctx context.Context, path string) (*Redirect, error) {
	var r Redirect
	err := s.rqRow(ctx, `SELECT from_path, to_path, code, hits, source FROM redirects WHERE from_path = ?`, path).
		Scan(&r.From, &r.To, &r.Code, &r.Hits, &r.Source)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	// Hit counting is best effort and must not slow the response.
	go func() {
		_, _ = s.db.W.ExecContext(context.Background(), `UPDATE redirects SET hits = hits + 1 WHERE from_path = ?`, path)
	}()
	return &r, nil
}

// AddRedirect stores a redirect (replacing one from the same path).
func (s *Store) AddRedirect(ctx context.Context, from, to string, code int, source, actor string) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		if err := addRedirect(ctx, tx, from, to, code, source); err != nil {
			return err
		}
		return audit(ctx, tx, actor, "redirect.add", from, map[string]any{"to": to, "code": code})
	})
}

func addRedirect(ctx context.Context, tx *sql.Tx, from, to string, code int, source string) error {
	if from == to {
		return nil
	}
	if !strings.HasPrefix(from, "/") {
		return fmt.Errorf("redirect source must be a path starting with /")
	}
	// The target is now a live URL, so nothing may redirect away from it, and
	// anything that pointed at the old URL now points at the new one.
	if _, err := tx.ExecContext(ctx, `DELETE FROM redirects WHERE from_path = ?`, to); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE redirects SET to_path = ? WHERE to_path = ?`, to, from); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO redirects (from_path, to_path, code, source, created_at) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(from_path) DO UPDATE SET to_path = excluded.to_path, code = excluded.code, source = excluded.source`,
		from, to, code, source, db.Now())
	return err
}

// MenuItem is one menu link.
type MenuItem struct {
	Label    string     `json:"label"`
	URL      string     `json:"url"`
	Children []MenuItem `json:"children,omitempty"`
}

// MenuAt returns a menu, cached until the site revision rev changes.
func (s *Store) MenuAt(ctx context.Context, location string, rev int64) ([]MenuItem, error) {
	s.menuMu.Lock()
	if s.menuRev == rev && s.menuCache != nil {
		if items, ok := s.menuCache[location]; ok {
			s.menuMu.Unlock()
			return items, nil
		}
	}
	s.menuMu.Unlock()
	items, err := s.Menu(ctx, location)
	if err != nil {
		return nil, err
	}
	s.menuMu.Lock()
	if s.menuRev != rev || s.menuCache == nil {
		s.menuRev, s.menuCache = rev, map[string][]MenuItem{}
	}
	s.menuCache[location] = items
	s.menuMu.Unlock()
	return items, nil
}

// Menu returns the menu at a location (for example "primary").
func (s *Store) Menu(ctx context.Context, location string) ([]MenuItem, error) {
	var raw string
	err := s.rqRow(ctx, `SELECT items_json FROM menus WHERE location = ?`, location).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var items []MenuItem
	err = json.Unmarshal([]byte(raw), &items)
	return items, err
}

// SetMenu replaces the menu at a location.
func (s *Store) SetMenu(ctx context.Context, location string, items []MenuItem, actor string) error {
	data, err := json.Marshal(items)
	if err != nil {
		return err
	}
	return s.write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO menus (location, items_json) VALUES (?, ?)
			ON CONFLICT(location) DO UPDATE SET items_json = excluded.items_json`, location, string(data)); err != nil {
			return err
		}
		return audit(ctx, tx, actor, "menu.update", location, nil)
	})
}
