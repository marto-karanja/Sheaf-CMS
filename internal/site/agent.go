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

type requestIDKey struct{}

// WithRequestID tags writes made with ctx, so audit rows can be matched to
// the API request that caused them.
func WithRequestID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, requestIDKey{}, id)
}

func requestID(ctx context.Context) string {
	id, _ := ctx.Value(requestIDKey{}).(string)
	return id
}

// RevMeta is an entry's fields at one revision (everything but the body).
type RevMeta struct {
	Slug          string     `json:"slug"`
	Status        string     `json:"status"`
	Excerpt       string     `json:"excerpt"`
	Author        string     `json:"author"`
	FeaturedImage string     `json:"featured_image"`
	PublishedAt   *time.Time `json:"published_at,omitempty"`
	Categories    []string   `json:"categories"`
	Tags          []string   `json:"tags"`
	SEO           SEO        `json:"seo"`
}

func metaOf(e *Entry) RevMeta {
	m := RevMeta{Slug: e.Slug, Status: e.Status, Excerpt: e.Excerpt, Author: e.Author, FeaturedImage: e.FeaturedImage,
		PublishedAt: e.PublishedAt, SEO: e.SEO, Categories: []string{}, Tags: []string{}}
	for _, t := range e.Categories {
		m.Categories = append(m.Categories, t.Slug)
	}
	for _, t := range e.Tags {
		m.Tags = append(m.Tags, t.Slug)
	}
	return m
}

// revisionMeta loads a revision's stored fields (nil for revisions made
// before fields were stored).
func (s *Store) revisionMeta(ctx context.Context, id int64, version int) (*RevMeta, error) {
	var raw string
	err := s.db.R.QueryRowContext(ctx, `SELECT meta_json FROM revisions WHERE entry_id = ? AND version = ?`, id, version).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil || raw == "" {
		return nil, err
	}
	var m RevMeta
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		return nil, err
	}
	return &m, nil
}

// restoreOps returns the ops that make an entry match a stored revision,
// fields included when withMeta is set and they were stored.
func (s *Store) restoreOps(ctx context.Context, cur *Entry, version int, withMeta bool) ([]content.Op, bool, error) {
	doc, title, err := s.RevisionDoc(ctx, cur.ID, version)
	if err != nil {
		return nil, false, err
	}
	ops, err := content.Diff(cur.Doc, doc)
	if err != nil {
		return nil, false, err
	}
	patch := &content.MetaPatch{}
	changed := false
	if title != "" && title != cur.Title {
		patch.Title, changed = &title, true
	}
	hadMeta := false
	if withMeta {
		m, err := s.revisionMeta(ctx, cur.ID, version)
		if err != nil && !errors.Is(err, ErrNotFound) {
			return nil, false, err
		}
		if m != nil {
			hadMeta = true
			now := metaOf(cur)
			str := func(dst **string, old, cur string) {
				if old != cur {
					v := old
					*dst, changed = &v, true
				}
			}
			str(&patch.Slug, m.Slug, now.Slug)
			str(&patch.Status, m.Status, now.Status)
			str(&patch.Excerpt, m.Excerpt, now.Excerpt)
			str(&patch.Author, m.Author, now.Author)
			str(&patch.FeaturedImage, m.FeaturedImage, now.FeaturedImage)
			if m.PublishedAt != nil && (now.PublishedAt == nil || !m.PublishedAt.Equal(*now.PublishedAt)) {
				patch.PublishedAt, changed = m.PublishedAt, true
			}
			if strings.Join(m.Categories, ",") != strings.Join(now.Categories, ",") {
				c := m.Categories
				patch.Categories, changed = &c, true
			}
			if strings.Join(m.Tags, ",") != strings.Join(now.Tags, ",") {
				t := m.Tags
				patch.Tags, changed = &t, true
			}
			if m.SEO != now.SEO {
				sp := &content.SEOPatch{}
				o := m.SEO
				sp.Title, sp.Description, sp.Canonical, sp.Robots, sp.OGImage = &o.Title, &o.Description, &o.Canonical, &o.Robots, &o.OGImage
				patch.SEO, changed = sp, true
			}
		}
	}
	if changed {
		ops = append(ops, content.Op{Op: "set_meta", Meta: patch})
	}
	return ops, hadMeta, nil
}

// AuditQuery filters the audit log.
type AuditQuery struct {
	Actor       string // exact actor
	ActorPrefix string // e.g. "agent:"
	Target      string
	RequestID   string
	Since       time.Time
	Limit       int
}

// AuditFiltered returns matching audit rows, newest first.
func (s *Store) AuditFiltered(ctx context.Context, q AuditQuery) ([]AuditEntry, error) {
	where := []string{"1 = 1"}
	var args []any
	if q.Actor != "" {
		where, args = append(where, "actor = ?"), append(args, q.Actor)
	}
	if q.ActorPrefix != "" {
		where, args = append(where, "actor >= ? AND actor < ?"), append(args, q.ActorPrefix, q.ActorPrefix+"￿")
	}
	if q.Target != "" {
		where, args = append(where, "target = ?"), append(args, q.Target)
	}
	if q.RequestID != "" {
		where, args = append(where, "request_id = ?"), append(args, q.RequestID)
	}
	if !q.Since.IsZero() {
		where, args = append(where, "at >= ?"), append(args, db.FormatTime(q.Since))
	}
	if q.Limit <= 0 || q.Limit > 1000 {
		q.Limit = 200
	}
	rows, err := s.db.R.QueryContext(ctx, `SELECT at, actor, action, target, detail_json, request_id FROM audit_log WHERE `+
		strings.Join(where, " AND ")+` ORDER BY id DESC LIMIT ?`, append(args, q.Limit)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AuditEntry
	for rows.Next() {
		var a AuditEntry
		var at, detail string
		if err := rows.Scan(&at, &a.Actor, &a.Action, &a.Target, &detail, &a.RequestID); err != nil {
			return nil, err
		}
		a.At, a.Detail = db.ParseTime(at), json.RawMessage(detail)
		out = append(out, a)
	}
	return out, rows.Err()
}

// RollbackItem is what a rollback does (or would do) to one entry.
type RollbackItem struct {
	EntryID   int64  `json:"entry_id"`
	Title     string `json:"title"`
	Action    string `json:"action"` // restore, trash, skip, none
	ToVersion int    `json:"to_version,omitempty"`
	Detail    string `json:"detail,omitempty"`
}

// RollbackReport describes a rollback of one actor's changes.
type RollbackReport struct {
	Actor       string         `json:"actor"`
	Since       time.Time      `json:"since"`
	Until       time.Time      `json:"until"`
	DryRun      bool           `json:"dry_run"`
	Entries     []RollbackItem `json:"entries"`
	Suggestions []int64        `json:"suggestions_rejected"`
	Redirects   []string       `json:"redirects_removed"`
	NotUndone   []string       `json:"not_undone"` // changes a person must review
}

// Rollback undoes every change one actor made between since and until:
// edited entries go back to the version before the actor's first change in
// the range (body and fields), entries the actor created are trashed,
// pending suggestions are rejected and added redirects removed. Entries that
// someone else changed afterwards are skipped and reported, so no one
// else's work is lost. With dryRun nothing is written.
func (s *Store) Rollback(ctx context.Context, actor string, since, until time.Time, by string, dryRun bool) (*RollbackReport, error) {
	if actor == "" {
		return nil, fmt.Errorf("actor is required")
	}
	if until.IsZero() {
		until = time.Now()
	}
	rep := &RollbackReport{Actor: actor, Since: since.UTC(), Until: until.UTC(), DryRun: dryRun,
		Entries: []RollbackItem{}, Suggestions: []int64{}, Redirects: []string{}, NotUndone: []string{}}
	from, to := db.FormatTime(since), db.FormatTime(until)
	reason := fmt.Sprintf("rollback of %s changes %s to %s", actor, rep.Since.Format(time.RFC3339), rep.Until.Format(time.RFC3339))

	type span struct {
		id     int64
		v0, v1 int
	}
	rows, err := s.db.R.QueryContext(ctx, `SELECT entry_id, MIN(version), MAX(version) FROM revisions
		WHERE actor = ? AND created_at >= ? AND created_at <= ? GROUP BY entry_id ORDER BY entry_id`, actor, from, to)
	if err != nil {
		return nil, err
	}
	var spans []span
	for rows.Next() {
		var sp span
		if err := rows.Scan(&sp.id, &sp.v0, &sp.v1); err != nil {
			rows.Close()
			return nil, err
		}
		spans = append(spans, sp)
	}
	rows.Close()

	for _, sp := range spans {
		cur, err := s.GetEntry(ctx, sp.id)
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		item := RollbackItem{EntryID: cur.ID, Title: cur.Title}
		var others []string
		orows, err := s.db.R.QueryContext(ctx, `SELECT DISTINCT actor FROM revisions WHERE entry_id = ? AND version >= ? AND actor != ?`, sp.id, sp.v0, actor)
		if err != nil {
			return nil, err
		}
		for orows.Next() {
			var a string
			if orows.Scan(&a) == nil {
				others = append(others, a)
			}
		}
		orows.Close()
		switch {
		case len(others) > 0:
			item.Action = "skip"
			item.Detail = "changed by " + strings.Join(others, ", ") + " after " + actor + "; review its history and restore by hand"
		case sp.v0 == 1:
			item.Action = "trash"
			if cur.Status == "trashed" {
				item.Action, item.Detail = "none", "already in the trash"
			} else if !dryRun {
				if _, err := s.SetStatus(ctx, cur.ID, "trashed", by, reason); err != nil {
					return nil, fmt.Errorf("entry %d: %w", cur.ID, err)
				}
			}
		default:
			item.Action, item.ToVersion = "restore", sp.v0-1
			ops, hadMeta, err := s.restoreOps(ctx, cur, sp.v0-1, true)
			if errors.Is(err, ErrNotFound) {
				item.Action, item.Detail = "skip", fmt.Sprintf("version %d is no longer stored", sp.v0-1)
				break
			}
			if err != nil {
				return nil, fmt.Errorf("entry %d: %w", cur.ID, err)
			}
			if !hadMeta {
				item.Detail = "fields other than the title were not stored for that version; only the body and title are restored"
			}
			if len(ops) == 0 {
				item.Action, item.Detail = "none", "already matches that version"
				break
			}
			if !dryRun {
				if _, err := s.ApplyOps(ctx, cur.ID, cur.Version, ops, by, reason); err != nil {
					return nil, fmt.Errorf("entry %d: %w", cur.ID, err)
				}
			}
		}
		rep.Entries = append(rep.Entries, item)
	}

	// Pending suggestions.
	srows, err := s.db.R.QueryContext(ctx, `SELECT id FROM suggestions WHERE actor = ? AND status = 'pending' AND created_at >= ? AND created_at <= ?`, actor, from, to)
	if err != nil {
		return nil, err
	}
	for srows.Next() {
		var id int64
		if srows.Scan(&id) == nil {
			rep.Suggestions = append(rep.Suggestions, id)
		}
	}
	srows.Close()
	if !dryRun {
		for _, id := range rep.Suggestions {
			if _, err := s.DecideSuggestion(ctx, id, false, nil, by); err != nil {
				return nil, err
			}
		}
	}

	// Other actions in the audit log.
	arows, err := s.db.R.QueryContext(ctx, `SELECT action, target, detail_json FROM audit_log WHERE actor = ? AND at >= ? AND at <= ? ORDER BY id`, actor, from, to)
	if err != nil {
		return nil, err
	}
	type act struct{ action, target, detail string }
	var acts []act
	for arows.Next() {
		var a act
		if arows.Scan(&a.action, &a.target, &a.detail) == nil {
			acts = append(acts, a)
		}
	}
	arows.Close()
	for _, a := range acts {
		switch {
		case strings.HasPrefix(a.action, "entry.") || strings.HasPrefix(a.action, "suggestion."):
			// handled above through revisions and suggestions
		case a.action == "redirect.add":
			var d struct {
				To string `json:"to"`
			}
			_ = json.Unmarshal([]byte(a.detail), &d)
			rd, err := s.LookupRedirect(ctx, a.target)
			if err != nil || rd.To != d.To {
				continue // already gone or changed since
			}
			rep.Redirects = append(rep.Redirects, a.target)
			if !dryRun {
				if err := s.DeleteRedirect(ctx, a.target, by); err != nil {
					return nil, err
				}
			}
		default:
			rep.NotUndone = append(rep.NotUndone, a.action+" "+a.target)
		}
	}
	if !dryRun {
		_ = s.write(ctx, func(tx *sql.Tx) error {
			return audit(ctx, tx, by, "rollback", actor, map[string]any{"since": from, "until": to,
				"entries": len(rep.Entries), "suggestions": len(rep.Suggestions), "redirects": len(rep.Redirects)})
		})
	}
	return rep, nil
}

// LogAction records an action outside the content tables (tokens, logins)
// in the site's audit log.
func (s *Store) LogAction(ctx context.Context, actor, action, target string, detail any) error {
	return s.writeQuiet(ctx, func(tx *sql.Tx) error { return audit(ctx, tx, actor, action, target, detail) })
}

// EntryIDFromTarget parses "entry:12".
func EntryIDFromTarget(target string) int64 {
	n, _ := strconv.ParseInt(strings.TrimPrefix(target, "entry:"), 10, 64)
	return n
}
