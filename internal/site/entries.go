package site

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/marto-karanja/sheaf-cms/internal/content"
	"github.com/marto-karanja/sheaf-cms/internal/db"
)

// Entry types and statuses.
var (
	EntryTypes = []string{"post", "page", "landing"}
	Statuses   = []string{"draft", "in_review", "scheduled", "published", "trashed"}
)

// Entry is a post, page or landing page.
type Entry struct {
	ID            int64             `json:"id"`
	Type          string            `json:"type"`
	Slug          string            `json:"slug"`
	Status        string            `json:"status"`
	Title         string            `json:"title"`
	Excerpt       string            `json:"excerpt"`
	Doc           *content.Doc      `json:"doc,omitempty"` // nil in listings
	HTML          string            `json:"-"`
	TOC           []content.TOCItem `json:"toc,omitempty"`
	WordCount     int               `json:"word_count"`
	Version       int               `json:"version"`
	Author        string            `json:"author"`
	FeaturedImage string            `json:"featured_image,omitempty"`
	PublishedAt   *time.Time        `json:"published_at,omitempty"`
	CreatedAt     time.Time         `json:"created_at"`
	UpdatedAt     time.Time         `json:"updated_at"`
	Categories    []Term            `json:"categories,omitempty"`
	Tags          []Term            `json:"tags,omitempty"`
	SEO           SEO               `json:"seo"`
	CommentsOpen  bool              `json:"comments_open"`
	CreatedBy     int64             `json:"created_by,omitempty"`
}

// SEO holds per-entry SEO overrides; empty fields use the defaults.
type SEO struct {
	Title       string `json:"title,omitempty"`
	Description string `json:"description,omitempty"`
	Canonical   string `json:"canonical,omitempty"`
	Robots      string `json:"robots,omitempty"`
	OGImage     string `json:"og_image,omitempty"`
}

// Date is the date shown and used in permalinks: published, else created.
func (e *Entry) Date() time.Time {
	if e.PublishedAt != nil {
		return *e.PublishedAt
	}
	return e.CreatedAt
}

// NewEntry is the input to CreateEntry.
type NewEntry struct {
	Type          string
	Slug          string // empty = from title
	Title         string
	Status        string
	Excerpt       string // empty = from the first paragraph
	Author        string
	FeaturedImage string
	PublishedAt   *time.Time
	Doc           *content.Doc
	Categories    []string
	Tags          []string
	SEO           SEO
	CreatedBy     int64
}

const entryCols = `id, type, slug, status, title, excerpt, html_cache, toc_json, word_count, version,
	author, featured_image, published_at, created_at, updated_at, comments_open, created_by`

type scanner interface{ Scan(dest ...any) error }

// prefixed returns entryCols with a table alias on every column.
func prefixed(alias string) string {
	return alias + "." + strings.ReplaceAll(strings.Join(strings.Fields(entryCols), " "), ", ", ", "+alias+".")
}

var (
	listCols = prefixed("e")
	fullCols = prefixed("e") + `, e.doc_json, COALESCE(s.title, ''), COALESCE(s.description, ''),
		COALESCE(s.canonical, ''), COALESCE(s.robots, ''), COALESCE(s.og_image, '')`
)

func scanEntry(row scanner, withDoc bool) (*Entry, error) {
	var e Entry
	var toc, created, updated string
	var published sql.NullString
	var docJSON string
	dest := []any{&e.ID, &e.Type, &e.Slug, &e.Status, &e.Title, &e.Excerpt, &e.HTML, &toc, &e.WordCount, &e.Version,
		&e.Author, &e.FeaturedImage, &published, &created, &updated, &e.CommentsOpen, &e.CreatedBy}
	if withDoc {
		dest = append(dest, &docJSON, &e.SEO.Title, &e.SEO.Description, &e.SEO.Canonical, &e.SEO.Robots, &e.SEO.OGImage)
	}
	if err := row.Scan(dest...); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	_ = json.Unmarshal([]byte(toc), &e.TOC)
	e.CreatedAt, e.UpdatedAt = db.ParseTime(created), db.ParseTime(updated)
	if published.Valid {
		t := db.ParseTime(published.String)
		e.PublishedAt = &t
	}
	if withDoc {
		d, err := content.ParseDoc([]byte(docJSON))
		if err != nil {
			return nil, fmt.Errorf("entry %d: %w", e.ID, err)
		}
		e.Doc = d
	}
	return &e, nil
}

// GetEntry loads an entry with its document, terms and SEO.
func (s *Store) GetEntry(ctx context.Context, id int64) (*Entry, error) {
	return s.getEntry(ctx, readQuerier{s}, "id = ?", id)
}

// GetEntryBySlug loads an entry by slug.
func (s *Store) GetEntryBySlug(ctx context.Context, slug string) (*Entry, error) {
	return s.getEntry(ctx, readQuerier{s}, "slug = ?", slug)
}

type querier interface {
	QueryRowContext(ctx context.Context, q string, args ...any) *sql.Row
	QueryContext(ctx context.Context, q string, args ...any) (*sql.Rows, error)
}

func (s *Store) getEntry(ctx context.Context, q querier, where string, arg any) (*Entry, error) {
	e, err := scanEntry(q.QueryRowContext(ctx, `SELECT `+fullCols+` FROM entries e LEFT JOIN seo s ON s.entry_id = e.id WHERE e.`+where, arg), true)
	if err != nil {
		return nil, err
	}
	if err := s.loadTerms(ctx, q, []*Entry{e}); err != nil {
		return nil, err
	}
	return e, nil
}

// ListQuery selects entries for listings.
type ListQuery struct {
	Types  []string // default: post
	Status string   // default: published
	TermID int64
	Limit  int
	Offset int
}

// ListEntries returns entries (without documents) newest first, and the
// total count matching the query.
func (s *Store) ListEntries(ctx context.Context, q ListQuery) ([]*Entry, int, error) {
	if len(q.Types) == 0 {
		q.Types = []string{"post"}
	}
	if q.Status == "" {
		q.Status = "published"
	}
	if q.Limit <= 0 {
		q.Limit = 10
	}
	where := []string{"e.status = ?"}
	args := []any{q.Status}
	ph := make([]string, len(q.Types))
	for i, t := range q.Types {
		ph[i] = "?"
		args = append(args, t)
	}
	where = append(where, "e.type IN ("+strings.Join(ph, ",")+")")
	from := "entries e"
	if q.TermID != 0 {
		from += " JOIN entry_terms et ON et.entry_id = e.id AND et.term_id = ?"
		args = append([]any{q.TermID}, args...)
	}
	cond := strings.Join(where, " AND ")

	var total int
	if err := s.rqRow(ctx, "SELECT COUNT(*) FROM "+from+" WHERE "+cond, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := s.rq(ctx, "SELECT "+listCols+" FROM "+from+" WHERE "+cond+
		" ORDER BY COALESCE(e.published_at, e.created_at) DESC, e.id DESC LIMIT ? OFFSET ?",
		append(args, q.Limit, q.Offset)...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	var out []*Entry
	for rows.Next() {
		e, err := scanEntry(rows, false)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	if err := s.loadTerms(ctx, readQuerier{s}, out); err != nil {
		return nil, 0, err
	}
	return out, total, nil
}

// CreateEntry validates, renders and stores a new entry (version 1).
func (s *Store) CreateEntry(ctx context.Context, in NewEntry, actor, reason string) (*Entry, error) {
	if in.Type == "" {
		in.Type = "post"
	}
	if in.Status == "" {
		in.Status = "draft"
	}
	if !oneOf(in.Type, EntryTypes) {
		return nil, fmt.Errorf("type must be one of %s", strings.Join(EntryTypes, ", "))
	}
	if !oneOf(in.Status, Statuses) {
		return nil, fmt.Errorf("status must be one of %s", strings.Join(Statuses, ", "))
	}
	if strings.TrimSpace(in.Title) == "" {
		return nil, fmt.Errorf("title is required")
	}
	if in.Doc == nil {
		in.Doc = content.NewDoc()
	}
	if in.Doc.Schema == 0 {
		in.Doc.Schema = content.SchemaVersion
	}
	if err := content.Validate(in.Doc, &content.ValidateOptions{Section: s.ValidateSection}); err != nil {
		return nil, err
	}
	r, err := s.Render(in.Doc)
	if err != nil {
		return nil, err
	}
	docJSON, _ := in.Doc.JSON()
	tocJSON, _ := json.Marshal(r.TOC)
	if in.Excerpt == "" {
		in.Excerpt = content.Excerpt(in.Doc, 200)
	}
	if in.Status == "published" && in.PublishedAt == nil {
		now := time.Now().UTC()
		in.PublishedAt = &now
	}
	slug := content.Slugify(in.Slug)
	if slug == "" {
		slug = content.Slugify(in.Title)
	}
	if slug == "" {
		return nil, fmt.Errorf("slug is empty; give a slug")
	}

	var id int64
	err = s.write(ctx, func(tx *sql.Tx) error {
		slug, err = uniqueSlug(ctx, tx, slug, 0)
		if err != nil {
			return err
		}
		now := db.Now()
		res, err := tx.ExecContext(ctx, `INSERT INTO entries (type, slug, status, title, excerpt, doc_json, html_cache, toc_json,
			word_count, version, author, featured_image, published_at, created_at, updated_at, created_by)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 1, ?, ?, ?, ?, ?, ?)`,
			in.Type, slug, in.Status, in.Title, in.Excerpt, string(docJSON), r.HTML, string(tocJSON), r.WordCount,
			in.Author, in.FeaturedImage, timePtr(in.PublishedAt), now, now, in.CreatedBy)
		if err != nil {
			return err
		}
		id, _ = res.LastInsertId()
		if err := setTerms(ctx, tx, id, "category", in.Categories); err != nil {
			return err
		}
		if err := setTerms(ctx, tx, id, "tag", in.Tags); err != nil {
			return err
		}
		if in.SEO != (SEO{}) {
			if err := upsertSEO(ctx, tx, id, in.SEO); err != nil {
				return err
			}
		}
		if err := s.addRevision(ctx, tx, id, 1, in.Title, string(docJSON), actor, reason); err != nil {
			return err
		}
		return audit(ctx, tx, actor, "entry.create", "entry:"+strconv.FormatInt(id, 10), map[string]any{"slug": slug, "type": in.Type, "reason": reason})
	})
	if err != nil {
		return nil, err
	}
	return s.GetEntry(ctx, id)
}

// ApplyOps applies block operations to an entry at baseVersion. A stale
// base version returns *ConflictError naming the blocks changed since.
func (s *Store) ApplyOps(ctx context.Context, id int64, baseVersion int, ops []content.Op, actor, reason string) (*Entry, error) {
	if baseVersion < 1 {
		return nil, fmt.Errorf("base_version is required")
	}
	if len(ops) == 0 {
		return nil, fmt.Errorf("ops is empty")
	}
	var out *Entry
	err := s.write(ctx, func(tx *sql.Tx) error {
		cur, err := s.getEntry(ctx, tx, "id = ?", id)
		if err != nil {
			return err
		}
		if cur.Version != baseVersion {
			ce := &ConflictError{Current: cur.Version}
			if old, err := revisionDoc(ctx, tx, id, baseVersion); err == nil {
				ce.Changed = content.ChangedBlocks(old, cur.Doc)
			}
			return ce
		}
		doc, meta, err := content.Apply(cur.Doc, ops)
		if err != nil {
			return err
		}
		if err := content.Validate(doc, &content.ValidateOptions{Section: s.ValidateSection}); err != nil {
			return err
		}
		r, err := s.Render(doc)
		if err != nil {
			return err
		}
		next := *cur
		next.Doc = doc
		oldPermalink := s.Permalink(cur)
		if meta != nil {
			if err := s.applyMeta(ctx, tx, &next, meta); err != nil {
				return err
			}
		}
		docJSON, _ := doc.JSON()
		tocJSON, _ := json.Marshal(r.TOC)
		next.Version = cur.Version + 1
		_, err = tx.ExecContext(ctx, `UPDATE entries SET slug = ?, status = ?, title = ?, excerpt = ?, doc_json = ?, html_cache = ?,
			toc_json = ?, word_count = ?, version = ?, author = ?, featured_image = ?, published_at = ?, updated_at = ? WHERE id = ?`,
			next.Slug, next.Status, next.Title, next.Excerpt, string(docJSON), r.HTML, string(tocJSON), r.WordCount,
			next.Version, next.Author, next.FeaturedImage, timePtr(next.PublishedAt), db.Now(), id)
		if err != nil {
			return err
		}
		if meta != nil {
			if meta.Categories != nil {
				if err := setTerms(ctx, tx, id, "category", *meta.Categories); err != nil {
					return err
				}
			}
			if meta.Tags != nil {
				if err := setTerms(ctx, tx, id, "tag", *meta.Tags); err != nil {
					return err
				}
			}
			if meta.SEO != nil {
				if err := upsertSEO(ctx, tx, id, next.SEO); err != nil {
					return err
				}
			}
			// A published entry whose URL changed keeps its old URL as a 301.
			if cur.Status == "published" {
				reloaded, err := s.getEntry(ctx, tx, "id = ?", id)
				if err != nil {
					return err
				}
				if newPermalink := s.Permalink(reloaded); newPermalink != oldPermalink {
					if err := addRedirect(ctx, tx, oldPermalink, newPermalink, 301, "slug-change"); err != nil {
						return err
					}
				}
			}
		}
		if err := s.addRevision(ctx, tx, id, next.Version, next.Title, string(docJSON), actor, reason); err != nil {
			return err
		}
		detail := map[string]any{"ops": len(ops), "version": next.Version}
		if reason != "" {
			detail["reason"] = reason
		}
		if err := audit(ctx, tx, actor, "entry.apply_ops", "entry:"+strconv.FormatInt(id, 10), detail); err != nil {
			return err
		}
		out, err = s.getEntry(ctx, tx, "id = ?", id)
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (s *Store) applyMeta(ctx context.Context, tx *sql.Tx, e *Entry, m *content.MetaPatch) error {
	if m.Title != nil {
		if strings.TrimSpace(*m.Title) == "" {
			return fmt.Errorf("meta.title cannot be empty")
		}
		e.Title = *m.Title
	}
	if m.Slug != nil {
		slug := content.Slugify(*m.Slug)
		if slug == "" {
			return fmt.Errorf("meta.slug is empty after normalizing")
		}
		var taken int64
		err := tx.QueryRowContext(ctx, `SELECT id FROM entries WHERE slug = ? AND id != ?`, slug, e.ID).Scan(&taken)
		if err == nil {
			return fmt.Errorf("meta.slug %q is already used by entry %d", slug, taken)
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		e.Slug = slug
	}
	if m.Status != nil {
		if !oneOf(*m.Status, Statuses) {
			return fmt.Errorf("meta.status must be one of %s", strings.Join(Statuses, ", "))
		}
		e.Status = *m.Status
		if e.Status == "published" && e.PublishedAt == nil {
			now := time.Now().UTC()
			e.PublishedAt = &now
		}
	}
	if m.Excerpt != nil {
		e.Excerpt = *m.Excerpt
	}
	if m.Author != nil {
		e.Author = *m.Author
	}
	if m.FeaturedImage != nil {
		e.FeaturedImage = *m.FeaturedImage
	}
	if m.PublishedAt != nil {
		t := m.PublishedAt.UTC()
		e.PublishedAt = &t
	}
	if m.SEO != nil {
		apply := func(dst *string, src *string) {
			if src != nil {
				*dst = *src
			}
		}
		apply(&e.SEO.Title, m.SEO.Title)
		apply(&e.SEO.Description, m.SEO.Description)
		apply(&e.SEO.Canonical, m.SEO.Canonical)
		apply(&e.SEO.Robots, m.SEO.Robots)
		apply(&e.SEO.OGImage, m.SEO.OGImage)
	}
	return nil
}

// Revision is one stored version of an entry.
type Revision struct {
	Version   int       `json:"version"`
	Title     string    `json:"title"`
	Actor     string    `json:"actor"`
	Reason    string    `json:"reason,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

// Revisions lists an entry's revisions, newest first.
func (s *Store) Revisions(ctx context.Context, id int64) ([]Revision, error) {
	rows, err := s.db.R.QueryContext(ctx, `SELECT version, title, actor, reason, created_at FROM revisions WHERE entry_id = ? ORDER BY version DESC`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Revision
	for rows.Next() {
		var r Revision
		var at string
		if err := rows.Scan(&r.Version, &r.Title, &r.Actor, &r.Reason, &at); err != nil {
			return nil, err
		}
		r.CreatedAt = db.ParseTime(at)
		out = append(out, r)
	}
	return out, rows.Err()
}

// RegenerateHTML re-renders every entry (after a theme change).
func (s *Store) RegenerateHTML(ctx context.Context) (int, error) {
	n := 0
	err := s.write(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT id, doc_json FROM entries`)
		if err != nil {
			return err
		}
		type item struct {
			id  int64
			doc string
		}
		var items []item
		for rows.Next() {
			var it item
			if err := rows.Scan(&it.id, &it.doc); err != nil {
				rows.Close()
				return err
			}
			items = append(items, it)
		}
		rows.Close()
		for _, it := range items {
			d, err := content.ParseDoc([]byte(it.doc))
			if err != nil {
				return fmt.Errorf("entry %d: %w", it.id, err)
			}
			r, err := s.Render(d)
			if err != nil {
				return fmt.Errorf("entry %d: %w", it.id, err)
			}
			toc, _ := json.Marshal(r.TOC)
			if _, err := tx.ExecContext(ctx, `UPDATE entries SET html_cache = ?, toc_json = ?, word_count = ? WHERE id = ?`,
				r.HTML, string(toc), r.WordCount, it.id); err != nil {
				return err
			}
			n++
		}
		return nil
	})
	return n, err
}

// Permalink returns the public path of an entry, following the site's
// permalink pattern for posts. Pages and landings live at /<slug>/.
func (s *Store) Permalink(e *Entry) string {
	set := s.Settings()
	if e.Type != "post" {
		if set.FrontPage != "" && e.Slug == set.FrontPage {
			return "/"
		}
		return "/" + e.Slug + "/"
	}
	pattern := set.Permalink
	d := e.Date().UTC()
	cat := "uncategorized"
	if len(e.Categories) > 0 {
		cat = e.Categories[0].Slug
	}
	p := strings.NewReplacer(
		"%postname%", e.Slug,
		"%post_id%", strconv.FormatInt(e.ID, 10),
		"%category%", cat,
		"%year%", fmt.Sprintf("%04d", d.Year()),
		"%monthnum%", fmt.Sprintf("%02d", int(d.Month())),
		"%day%", fmt.Sprintf("%02d", d.Day()),
		"%author%", content.Slugify(e.Author),
	).Replace(pattern)
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	if !strings.HasSuffix(p, "/") {
		p += "/"
	}
	return p
}

func (s *Store) addRevision(ctx context.Context, tx *sql.Tx, id int64, version int, title, doc, actor, reason string) error {
	meta := ""
	if e, err := s.getEntry(ctx, tx, "id = ?", id); err == nil {
		b, _ := json.Marshal(metaOf(e))
		meta = string(b)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO revisions (entry_id, version, title, doc_json, actor, reason, created_at, meta_json)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, id, version, title, doc, actor, reason, db.Now(), meta); err != nil {
		return err
	}
	// Keep the newest 50 revisions.
	_, err := tx.ExecContext(ctx, `DELETE FROM revisions WHERE entry_id = ? AND version <= (
		SELECT version FROM revisions WHERE entry_id = ? ORDER BY version DESC LIMIT 1 OFFSET 50)`, id, id)
	return err
}

func revisionDoc(ctx context.Context, tx *sql.Tx, id int64, version int) (*content.Doc, error) {
	var raw string
	if err := tx.QueryRowContext(ctx, `SELECT doc_json FROM revisions WHERE entry_id = ? AND version = ?`, id, version).Scan(&raw); err != nil {
		return nil, err
	}
	return content.ParseDoc([]byte(raw))
}

func upsertSEO(ctx context.Context, tx *sql.Tx, id int64, s SEO) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO seo (entry_id, title, description, canonical, robots, og_image) VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(entry_id) DO UPDATE SET title = excluded.title, description = excluded.description,
		canonical = excluded.canonical, robots = excluded.robots, og_image = excluded.og_image`,
		id, s.Title, s.Description, s.Canonical, s.Robots, s.OGImage)
	return err
}

func uniqueSlug(ctx context.Context, tx *sql.Tx, slug string, exceptID int64) (string, error) {
	candidate := slug
	for n := 2; ; n++ {
		var id int64
		err := tx.QueryRowContext(ctx, `SELECT id FROM entries WHERE slug = ? AND id != ?`, candidate, exceptID).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			return candidate, nil
		}
		if err != nil {
			return "", err
		}
		candidate = slug + "-" + strconv.Itoa(n)
	}
}

func timePtr(t *time.Time) any {
	if t == nil {
		return nil
	}
	return db.FormatTime(*t)
}

func oneOf(s string, list []string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}
