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

// ImportedEntry is an entry coming from another system. It is matched to an
// existing entry by (Source, SourceID), so imports can be re-run.
type ImportedEntry struct {
	NewEntry
	Source    string // e.g. "wp:futboltrivia.site"
	SourceID  string // the ID on the old system
	Hash      string // changes when the source changes
	CreatedAt time.Time
	UpdatedAt time.Time
	Fields    map[string]any // stored in entry_fields
}

// ImportResult says what ImportEntry did.
type ImportResult struct {
	ID     int64
	Slug   string
	Action string // created, updated, unchanged
}

// ImportEntry creates or updates the entry imported from (Source, SourceID).
// An entry whose source hash is unchanged is left alone.
func (s *Store) ImportEntry(ctx context.Context, in ImportedEntry, actor string) (*ImportResult, error) {
	if in.Source == "" || in.SourceID == "" {
		return nil, fmt.Errorf("import: source and source id are required")
	}
	if in.Type == "" {
		in.Type = "post"
	}
	if in.Status == "" {
		in.Status = "draft"
	}
	if !oneOf(in.Type, EntryTypes) || !oneOf(in.Status, Statuses) {
		return nil, fmt.Errorf("import: bad type %q or status %q", in.Type, in.Status)
	}
	if strings.TrimSpace(in.Title) == "" {
		in.Title = "(untitled)"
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
	slug := content.Slugify(in.Slug)
	if slug == "" {
		slug = content.Slugify(in.Title)
	}
	if slug == "" {
		slug = "entry-" + in.SourceID
	}
	created, updated := in.CreatedAt, in.UpdatedAt
	if created.IsZero() {
		created = time.Now()
	}
	if updated.IsZero() {
		updated = created
	}

	res := &ImportResult{}
	err = s.write(ctx, func(tx *sql.Tx) error {
		var id int64
		var oldHash string
		err := tx.QueryRowContext(ctx, `SELECT target_id, hash FROM import_map WHERE source = ? AND kind = 'entry' AND source_id = ?`,
			in.Source, in.SourceID).Scan(&id, &oldHash)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			id = 0
		case err != nil:
			return err
		}
		if id != 0 {
			var exists int
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM entries WHERE id = ?`, id).Scan(&exists); err != nil {
				return err
			}
			if exists == 0 {
				id = 0 // deleted locally: import it again
			} else if oldHash == in.Hash && in.Hash != "" {
				res.ID, res.Action = id, "unchanged"
				return tx.QueryRowContext(ctx, `SELECT slug FROM entries WHERE id = ?`, id).Scan(&res.Slug)
			}
		}

		slug, err := uniqueSlug(ctx, tx, slug, id)
		if err != nil {
			return err
		}
		version := 1
		if id == 0 {
			r2, err := tx.ExecContext(ctx, `INSERT INTO entries (type, slug, status, title, excerpt, doc_json, html_cache, toc_json,
				word_count, version, author, featured_image, published_at, created_at, updated_at)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 1, ?, ?, ?, ?, ?)`,
				in.Type, slug, in.Status, in.Title, in.Excerpt, string(docJSON), r.HTML, string(tocJSON), r.WordCount,
				in.Author, in.FeaturedImage, timePtr(in.PublishedAt), db.FormatTime(created), db.FormatTime(updated))
			if err != nil {
				return err
			}
			id, _ = r2.LastInsertId()
			res.Action = "created"
		} else {
			if err := tx.QueryRowContext(ctx, `SELECT version + 1 FROM entries WHERE id = ?`, id).Scan(&version); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE entries SET type = ?, slug = ?, status = ?, title = ?, excerpt = ?, doc_json = ?,
				html_cache = ?, toc_json = ?, word_count = ?, version = ?, author = ?, featured_image = ?, published_at = ?,
				created_at = ?, updated_at = ? WHERE id = ?`,
				in.Type, slug, in.Status, in.Title, in.Excerpt, string(docJSON), r.HTML, string(tocJSON), r.WordCount, version,
				in.Author, in.FeaturedImage, timePtr(in.PublishedAt), db.FormatTime(created), db.FormatTime(updated), id); err != nil {
				return err
			}
			res.Action = "updated"
		}
		res.ID, res.Slug = id, slug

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
		} else if _, err := tx.ExecContext(ctx, `DELETE FROM seo WHERE entry_id = ?`, id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM entry_fields WHERE entry_id = ?`, id); err != nil {
			return err
		}
		for k, v := range in.Fields {
			raw, err := json.Marshal(v)
			if err != nil {
				return fmt.Errorf("field %s: %w", k, err)
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO entry_fields (entry_id, key, value_json) VALUES (?, ?, ?)`, id, k, string(raw)); err != nil {
				return err
			}
		}
		if err := s.addRevision(ctx, tx, id, version, in.Title, string(docJSON), actor, "import from "+in.Source); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO import_map (source, kind, source_id, target_id, hash, updated_at)
			VALUES (?, 'entry', ?, ?, ?, ?) ON CONFLICT(source, kind, source_id) DO UPDATE SET
			target_id = excluded.target_id, hash = excluded.hash, updated_at = excluded.updated_at`,
			in.Source, in.SourceID, id, in.Hash, db.Now()); err != nil {
			return err
		}
		return audit(ctx, tx, actor, "entry.import", "entry:"+strconv.FormatInt(id, 10),
			map[string]any{"source": in.Source, "source_id": in.SourceID, "action": res.Action})
	})
	if err != nil {
		return nil, err
	}
	return res, nil
}

// ImportedTerm is a category or tag from another system.
type ImportedTerm struct {
	Taxonomy    string // category or tag
	Slug        string
	Name        string
	Description string
	ParentSlug  string // must be imported first
	Robots      string // "noindex, follow" and the like; blank is the default
}

// UpsertTerm creates or updates a term by (taxonomy, slug).
func (s *Store) UpsertTerm(ctx context.Context, t ImportedTerm) error {
	slug := content.Slugify(t.Slug)
	if slug == "" {
		slug = content.Slugify(t.Name)
	}
	if slug == "" {
		return fmt.Errorf("term %q has no usable slug", t.Name)
	}
	return s.write(ctx, func(tx *sql.Tx) error {
		var parent any
		if t.ParentSlug != "" {
			var pid int64
			err := tx.QueryRowContext(ctx, `SELECT id FROM terms WHERE taxonomy = ? AND slug = ?`, t.Taxonomy, content.Slugify(t.ParentSlug)).Scan(&pid)
			if err == nil {
				parent = pid
			} else if !errors.Is(err, sql.ErrNoRows) {
				return err
			}
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO terms (taxonomy, slug, name, description, parent_id, robots) VALUES (?, ?, ?, ?, ?, ?)
			ON CONFLICT(taxonomy, slug) DO UPDATE SET name = excluded.name, description = excluded.description, parent_id = excluded.parent_id, robots = excluded.robots`,
			t.Taxonomy, slug, t.Name, t.Description, parent, t.Robots)
		return err
	})
}

// MediaItem is a file in the site's uploads folder.
type MediaItem struct {
	Path    string // URL path, e.g. /wp-content/uploads/2026/01/a.jpg
	Mime    string
	Width   int
	Height  int
	Alt     string
	Caption string
	SHA256  string
}

// UpsertMedia records a media file by path.
func (s *Store) UpsertMedia(ctx context.Context, m MediaItem) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO media (path, mime, width, height, alt, caption, sha256, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT(path) DO UPDATE SET mime = excluded.mime, width = excluded.width,
			height = excluded.height, alt = excluded.alt, caption = excluded.caption, sha256 = excluded.sha256`,
			m.Path, m.Mime, m.Width, m.Height, m.Alt, m.Caption, m.SHA256, db.Now())
		return err
	})
}

// ImportRedirect stores a redirect created by an import.
func (s *Store) ImportRedirect(ctx context.Context, from, to string, code int) error {
	return s.write(ctx, func(tx *sql.Tx) error { return addRedirect(ctx, tx, from, to, code, "import") })
}

// EntryField returns one custom field of an entry, decoded into v.
func (s *Store) EntryField(ctx context.Context, id int64, key string, v any) error {
	var raw string
	err := s.rqRow(ctx, `SELECT value_json FROM entry_fields WHERE entry_id = ? AND key = ?`, id, key).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	return json.Unmarshal([]byte(raw), v)
}
