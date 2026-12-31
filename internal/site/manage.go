package site

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/marto-karanja/sheaf-cms/internal/content"
	"github.com/marto-karanja/sheaf-cms/internal/db"
)

// Media is a file in the media library.
type Media struct {
	ID        int64     `json:"id"`
	Path      string    `json:"path"`
	Mime      string    `json:"mime"`
	Width     int       `json:"width,omitempty"`
	Height    int       `json:"height,omitempty"`
	Alt       string    `json:"alt"`
	Caption   string    `json:"caption,omitempty"`
	SHA256    string    `json:"sha256"`
	CreatedAt time.Time `json:"created_at"`
}

// IsImage reports whether the file is an image.
func (m *Media) IsImage() bool { return strings.HasPrefix(m.Mime, "image/") }

// Name is the file name.
func (m *Media) Name() string { return m.Path[strings.LastIndexByte(m.Path, '/')+1:] }

const mediaCols = `id, path, mime, width, height, alt, caption, sha256, created_at`

func scanMedia(row interface{ Scan(...any) error }) (*Media, error) {
	var m Media
	var at string
	err := row.Scan(&m.ID, &m.Path, &m.Mime, &m.Width, &m.Height, &m.Alt, &m.Caption, &m.SHA256, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	m.CreatedAt = db.ParseTime(at)
	return &m, err
}

// MediaQuery filters the media library.
type MediaQuery struct {
	Search     string
	ImageOnly  bool
	MissingAlt bool
	Limit      int
	Offset     int
}

// ListMedia returns media newest first and the total.
func (s *Store) ListMedia(ctx context.Context, q MediaQuery) ([]*Media, int, error) {
	if q.Limit <= 0 {
		q.Limit = 60
	}
	where := []string{"1"}
	var args []any
	if q.Search != "" {
		where = append(where, "(path LIKE ? OR alt LIKE ? OR caption LIKE ?)")
		like := "%" + q.Search + "%"
		args = append(args, like, like, like)
	}
	if q.ImageOnly {
		where = append(where, "mime LIKE 'image/%'")
	}
	if q.MissingAlt {
		where = append(where, "alt = '' AND mime LIKE 'image/%'")
	}
	cond := strings.Join(where, " AND ")
	var total int
	if err := s.db.R.QueryRowContext(ctx, `SELECT COUNT(*) FROM media WHERE `+cond, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := s.db.R.QueryContext(ctx, `SELECT `+mediaCols+` FROM media WHERE `+cond+` ORDER BY created_at DESC, id DESC LIMIT ? OFFSET ?`,
		append(args, q.Limit, q.Offset)...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	var out []*Media
	for rows.Next() {
		m, err := scanMedia(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, m)
	}
	return out, total, rows.Err()
}

// GetMedia loads one media item.
func (s *Store) GetMedia(ctx context.Context, id int64) (*Media, error) {
	return scanMedia(s.db.R.QueryRowContext(ctx, `SELECT `+mediaCols+` FROM media WHERE id = ?`, id))
}

// MediaByPath loads a media item by URL path.
func (s *Store) MediaByPath(ctx context.Context, path string) (*Media, error) {
	return scanMedia(s.db.R.QueryRowContext(ctx, `SELECT `+mediaCols+` FROM media WHERE path = ?`, path))
}

// MediaBySHA finds an existing upload with the same bytes.
func (s *Store) MediaBySHA(ctx context.Context, sum string) (*Media, error) {
	return scanMedia(s.db.R.QueryRowContext(ctx, `SELECT `+mediaCols+` FROM media WHERE sha256 = ? LIMIT 1`, sum))
}

// AddMedia records an uploaded file and returns it.
func (s *Store) AddMedia(ctx context.Context, m MediaItem, actor string) (*Media, error) {
	err := s.writeQuiet(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO media (path, mime, width, height, alt, caption, sha256, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			m.Path, m.Mime, m.Width, m.Height, m.Alt, m.Caption, m.SHA256, db.Now()); err != nil {
			return err
		}
		return audit(ctx, tx, actor, "media.add", m.Path, nil)
	})
	if err != nil {
		return nil, err
	}
	return s.MediaByPath(ctx, m.Path)
}

// UpdateMedia changes alt text and caption.
func (s *Store) UpdateMedia(ctx context.Context, id int64, alt, caption, actor string) error {
	alt, caption = strings.TrimSpace(alt), strings.TrimSpace(caption)
	if len(alt) > 500 || len(caption) > 1000 {
		return fmt.Errorf("alt text is limited to 500 characters and captions to 1000")
	}
	return s.writeQuiet(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE media SET alt = ?, caption = ? WHERE id = ?`, alt, caption, id); err != nil {
			return err
		}
		return audit(ctx, tx, actor, "media.update", "media:"+strconv.FormatInt(id, 10), nil)
	})
}

// DeleteMedia removes a media row; the caller deletes the file.
func (s *Store) DeleteMedia(ctx context.Context, id int64, actor string) (*Media, error) {
	m, err := s.GetMedia(ctx, id)
	if err != nil {
		return nil, err
	}
	err = s.writeQuiet(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM media WHERE id = ?`, id); err != nil {
			return err
		}
		return audit(ctx, tx, actor, "media.delete", m.Path, nil)
	})
	return m, err
}

// UnusedMedia lists media no entry refers to (body, featured or OG image).
// Resized copies (name-300x200.jpg) count as uses of the original.
func (s *Store) UnusedMedia(ctx context.Context, limit int) ([]*Media, error) {
	used := map[string]bool{}
	rows, err := s.db.R.QueryContext(ctx, `SELECT doc_json || ' ' || featured_image FROM entries WHERE status != 'trashed'
		UNION ALL SELECT og_image FROM seo`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var text string
		if rows.Scan(&text) != nil {
			continue
		}
		for _, p := range uploadRefs(text) {
			used[p] = true
		}
	}
	rows.Close()
	all, _, err := s.ListMedia(ctx, MediaQuery{Limit: 1 << 30})
	if err != nil {
		return nil, err
	}
	var out []*Media
	for _, m := range all {
		if !used[m.Path] {
			out = append(out, m)
			if len(out) >= limit {
				break
			}
		}
	}
	return out, nil
}

// uploadRefs finds /wp-content/uploads/... paths in text, normalizing
// WordPress size suffixes (-300x200) back to the original file.
func uploadRefs(text string) []string {
	const marker = "/wp-content/uploads/"
	var out []string
	for {
		i := strings.Index(text, marker)
		if i < 0 {
			return out
		}
		text = text[i:]
		end := strings.IndexAny(text, "\"' )\\,<>?#")
		if end < 0 {
			end = len(text)
		}
		p := text[:end]
		out = append(out, p, stripSizeSuffix(p))
		text = text[end:]
	}
}

func stripSizeSuffix(p string) string {
	dot := strings.LastIndexByte(p, '.')
	dash := strings.LastIndexByte(p, '-')
	if dot < 0 || dash < 0 || dash > dot {
		return p
	}
	size := p[dash+1 : dot]
	w, h, ok := strings.Cut(size, "x")
	if !ok {
		return p
	}
	if _, err := strconv.Atoi(w); err != nil {
		return p
	}
	if _, err := strconv.Atoi(h); err != nil {
		return p
	}
	return p[:dash] + p[dot:]
}

// SaveTerm creates (id 0) or updates a term. A slug change on a term with
// entries keeps the old archive URL as a 301.
func (s *Store) SaveTerm(ctx context.Context, id int64, taxonomy, name, slug, description string, parentID int64, actor string) (*Term, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, fmt.Errorf("name is required")
	}
	if taxonomy != "category" && taxonomy != "tag" {
		return nil, fmt.Errorf("taxonomy must be category or tag")
	}
	slug = content.Slugify(slug)
	if slug == "" {
		slug = content.Slugify(name)
	}
	if slug == "" {
		return nil, fmt.Errorf("slug is empty")
	}
	var parent any
	if parentID != 0 && parentID != id && taxonomy == "category" {
		parent = parentID
	}
	err := s.write(ctx, func(tx *sql.Tx) error {
		if id == 0 {
			res, err := tx.ExecContext(ctx, `INSERT INTO terms (taxonomy, slug, name, description, parent_id) VALUES (?, ?, ?, ?, ?)`, taxonomy, slug, name, description, parent)
			if err != nil {
				if strings.Contains(err.Error(), "UNIQUE") {
					return fmt.Errorf("a %s with slug %q already exists", taxonomy, slug)
				}
				return err
			}
			id, _ = res.LastInsertId()
			return audit(ctx, tx, actor, "term.create", taxonomy+":"+slug, nil)
		}
		var oldSlug string
		if err := tx.QueryRowContext(ctx, `SELECT slug FROM terms WHERE id = ? AND taxonomy = ?`, id, taxonomy).Scan(&oldSlug); err != nil {
			return ErrNotFound
		}
		if _, err := tx.ExecContext(ctx, `UPDATE terms SET slug = ?, name = ?, description = ?, parent_id = ? WHERE id = ?`, slug, name, description, parent, id); err != nil {
			if strings.Contains(err.Error(), "UNIQUE") {
				return fmt.Errorf("a %s with slug %q already exists", taxonomy, slug)
			}
			return err
		}
		if oldSlug != slug {
			if err := addRedirect(ctx, tx, "/"+taxonomy+"/"+oldSlug+"/", "/"+taxonomy+"/"+slug+"/", 301, "slug-change"); err != nil {
				return err
			}
		}
		return audit(ctx, tx, actor, "term.update", taxonomy+":"+slug, map[string]any{"old_slug": oldSlug})
	})
	if err != nil {
		return nil, err
	}
	return s.TermBySlug(ctx, taxonomy, slug)
}

// TermByID loads a term.
func (s *Store) TermByID(ctx context.Context, id int64) (*Term, error) {
	var t Term
	err := s.db.R.QueryRowContext(ctx, `SELECT id, taxonomy, slug, name, description FROM terms WHERE id = ?`, id).
		Scan(&t.ID, &t.Taxonomy, &t.Slug, &t.Name, &t.Description)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return &t, err
}

// TermParent returns a category's parent id (0 for none).
func (s *Store) TermParent(ctx context.Context, id int64) int64 {
	var p sql.NullInt64
	_ = s.db.R.QueryRowContext(ctx, `SELECT parent_id FROM terms WHERE id = ?`, id).Scan(&p)
	return p.Int64
}

// MergeTerms moves every entry from one term into another, deletes the
// source term and redirects its archive URL with a 301.
func (s *Store) MergeTerms(ctx context.Context, fromID, intoID int64, actor string) error {
	if fromID == intoID {
		return fmt.Errorf("pick two different terms")
	}
	from, err := s.TermByID(ctx, fromID)
	if err != nil {
		return err
	}
	into, err := s.TermByID(ctx, intoID)
	if err != nil {
		return err
	}
	if from.Taxonomy != into.Taxonomy {
		return fmt.Errorf("both terms must be in the same taxonomy")
	}
	return s.write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO entry_terms (entry_id, term_id, position)
			SELECT entry_id, ?, position FROM entry_terms WHERE term_id = ?`, intoID, fromID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE terms SET parent_id = ? WHERE parent_id = ?`, intoID, fromID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM terms WHERE id = ?`, fromID); err != nil {
			return err
		}
		if err := addRedirect(ctx, tx, "/"+from.Taxonomy+"/"+from.Slug+"/", "/"+into.Taxonomy+"/"+into.Slug+"/", 301, "merge"); err != nil {
			return err
		}
		return audit(ctx, tx, actor, "term.merge", from.Taxonomy+":"+from.Slug, map[string]any{"into": into.Slug})
	})
}

// DeleteTerm removes a term (entries keep their other terms). Its archive
// URL redirects to the home page.
func (s *Store) DeleteTerm(ctx context.Context, id int64, actor string) error {
	t, err := s.TermByID(ctx, id)
	if err != nil {
		return err
	}
	return s.write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM terms WHERE id = ?`, id); err != nil {
			return err
		}
		if err := addRedirect(ctx, tx, "/"+t.Taxonomy+"/"+t.Slug+"/", "/", 301, "term-delete"); err != nil {
			return err
		}
		return audit(ctx, tx, actor, "term.delete", t.Taxonomy+":"+t.Slug, nil)
	})
}

// RedirectQuery filters the redirect list.
type RedirectQuery struct {
	Search string
	Source string
	Limit  int
	Offset int
}

// ListRedirects returns redirects, most hit first, and the total.
func (s *Store) ListRedirects(ctx context.Context, q RedirectQuery) ([]Redirect, int, error) {
	if q.Limit <= 0 {
		q.Limit = 100
	}
	where := []string{"1"}
	var args []any
	if q.Search != "" {
		where = append(where, "(from_path LIKE ? OR to_path LIKE ?)")
		like := "%" + q.Search + "%"
		args = append(args, like, like)
	}
	if q.Source != "" {
		where = append(where, "source = ?")
		args = append(args, q.Source)
	}
	cond := strings.Join(where, " AND ")
	var total int
	if err := s.db.R.QueryRowContext(ctx, `SELECT COUNT(*) FROM redirects WHERE `+cond, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := s.db.R.QueryContext(ctx, `SELECT from_path, to_path, code, hits, source FROM redirects WHERE `+cond+` ORDER BY hits DESC, from_path LIMIT ? OFFSET ?`,
		append(args, q.Limit, q.Offset)...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	var out []Redirect
	for rows.Next() {
		var r Redirect
		if err := rows.Scan(&r.From, &r.To, &r.Code, &r.Hits, &r.Source); err != nil {
			return nil, 0, err
		}
		out = append(out, r)
	}
	return out, total, rows.Err()
}

// DeleteRedirect removes a redirect.
func (s *Store) DeleteRedirect(ctx context.Context, from, actor string) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM redirects WHERE from_path = ?`, from); err != nil {
			return err
		}
		return audit(ctx, tx, actor, "redirect.delete", from, nil)
	})
}

// MenuLocations lists stored menu locations.
func (s *Store) MenuLocations(ctx context.Context) ([]string, error) {
	rows, err := s.db.R.QueryContext(ctx, `SELECT location FROM menus ORDER BY location`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var l string
		if rows.Scan(&l) == nil {
			out = append(out, l)
		}
	}
	return out, rows.Err()
}

// AuditFor returns audit rows for one target (e.g. "entry:12").
func (s *Store) AuditFor(ctx context.Context, target string, limit int) ([]AuditEntry, error) {
	rows, err := s.db.R.QueryContext(ctx, `SELECT at, actor, action, target, detail_json FROM audit_log WHERE target = ? ORDER BY id DESC LIMIT ?`, target, limit)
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
		a.At, a.Detail = db.ParseTime(at), []byte(detail)
		out = append(out, a)
	}
	return out, rows.Err()
}
