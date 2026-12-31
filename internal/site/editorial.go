package site

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/marto-karanja/sheaf-cms/internal/content"
	"github.com/marto-karanja/sheaf-cms/internal/db"
)

// AdminQuery filters the admin entry list. Unlike ListEntries it covers
// every status.
type AdminQuery struct {
	Types     []string // empty = all
	Status    string   // "" = all but trashed
	Search    string   // title or slug
	CreatedBy int64
	Assignee  int64
	TermID    int64
	Sort      string // "updated" (default), "published", "title"
	Limit     int
	Offset    int
}

// AdminEntries lists entries for the admin and the total matching.
func (s *Store) AdminEntries(ctx context.Context, q AdminQuery) ([]*Entry, int, error) {
	if q.Limit <= 0 {
		q.Limit = 50
	}
	var where []string
	var args []any
	switch q.Status {
	case "":
		where = append(where, "e.status != 'trashed'")
	default:
		where = append(where, "e.status = ?")
		args = append(args, q.Status)
	}
	if len(q.Types) > 0 {
		ph := strings.TrimSuffix(strings.Repeat("?,", len(q.Types)), ",")
		where = append(where, "e.type IN ("+ph+")")
		for _, t := range q.Types {
			args = append(args, t)
		}
	}
	if q.Search != "" {
		where = append(where, "(e.title LIKE ? OR e.slug LIKE ?)")
		like := "%" + q.Search + "%"
		args = append(args, like, like)
	}
	if q.CreatedBy != 0 {
		where = append(where, "e.created_by = ?")
		args = append(args, q.CreatedBy)
	}
	if q.Assignee != 0 {
		where = append(where, "e.id IN (SELECT entry_id FROM entry_assignments WHERE user_id = ?)")
		args = append(args, q.Assignee)
	}
	if q.TermID != 0 {
		where = append(where, "e.id IN (SELECT entry_id FROM entry_terms WHERE term_id = ?)")
		args = append(args, q.TermID)
	}
	cond := strings.Join(where, " AND ")
	order := "e.updated_at DESC, e.id DESC"
	switch q.Sort {
	case "published":
		order = "COALESCE(e.published_at, e.created_at) DESC, e.id DESC"
	case "title":
		order = "e.title COLLATE NOCASE, e.id"
	}
	var total int
	if err := s.db.R.QueryRowContext(ctx, "SELECT COUNT(*) FROM entries e WHERE "+cond, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := s.db.R.QueryContext(ctx, "SELECT "+listCols+" FROM entries e WHERE "+cond+" ORDER BY "+order+" LIMIT ? OFFSET ?",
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

// StatusCounts counts entries by status (trashed included).
func (s *Store) StatusCounts(ctx context.Context) map[string]int {
	out := map[string]int{}
	rows, err := s.db.R.QueryContext(ctx, `SELECT status, COUNT(*) FROM entries GROUP BY status`)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var st string
		var n int
		if rows.Scan(&st, &n) == nil {
			out[st] = n
		}
	}
	return out
}

// SetStatus changes an entry's status through a set_meta op (so it gets a
// revision and an audit row). Publishing keeps an existing published date.
func (s *Store) SetStatus(ctx context.Context, id int64, status, actor, reason string) (*Entry, error) {
	e, err := s.GetEntry(ctx, id)
	if err != nil {
		return nil, err
	}
	if e.Status == status {
		return e, nil
	}
	return s.ApplyOps(ctx, id, e.Version, []content.Op{{Op: "set_meta", Meta: &content.MetaPatch{Status: &status}}}, actor, reason)
}

// PublishDue publishes scheduled entries whose time has come. It replaces
// wp-cron and runs from the server's scheduler loop.
func (s *Store) PublishDue(ctx context.Context, now time.Time) (int, error) {
	rows, err := s.db.R.QueryContext(ctx, `SELECT id FROM entries WHERE status = 'scheduled' AND published_at IS NOT NULL AND published_at <= ?`, db.FormatTime(now))
	if err != nil {
		return 0, err
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if rows.Scan(&id) == nil {
			ids = append(ids, id)
		}
	}
	rows.Close()
	n := 0
	for _, id := range ids {
		if _, err := s.SetStatus(ctx, id, "published", "scheduler", "scheduled time reached"); err != nil {
			return n, fmt.Errorf("entry %d: %w", id, err)
		}
		n++
	}
	return n, nil
}

// Note is an internal note on an entry or one of its blocks.
type Note struct {
	ID        int64     `json:"id"`
	EntryID   int64     `json:"entry_id"`
	BlockID   string    `json:"block_id,omitempty"`
	Range     string    `json:"range,omitempty"`
	Author    string    `json:"author"`
	Body      string    `json:"body"`
	Resolved  bool      `json:"resolved"`
	CreatedAt time.Time `json:"created_at"`
}

// AddNote adds an internal note.
func (s *Store) AddNote(ctx context.Context, n Note) (*Note, error) {
	n.Body = strings.TrimSpace(n.Body)
	if n.Body == "" {
		return nil, fmt.Errorf("the note is empty")
	}
	if len(n.Body) > 4000 {
		return nil, fmt.Errorf("notes can be up to 4000 characters")
	}
	err := s.writeQuiet(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `INSERT INTO editor_notes (entry_id, block_id, range_json, author, body, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
			n.EntryID, n.BlockID, n.Range, n.Author, n.Body, db.Now())
		if err != nil {
			return err
		}
		n.ID, _ = res.LastInsertId()
		return audit(ctx, tx, n.Author, "note.add", "entry:"+strconv.FormatInt(n.EntryID, 10), map[string]any{"note": n.ID, "block": n.BlockID})
	})
	n.CreatedAt = time.Now().UTC()
	return &n, err
}

// Notes lists an entry's notes, open ones first.
func (s *Store) Notes(ctx context.Context, entryID int64) ([]Note, error) {
	rows, err := s.db.R.QueryContext(ctx, `SELECT id, entry_id, block_id, range_json, author, body, resolved, created_at FROM editor_notes
		WHERE entry_id = ? ORDER BY resolved, id`, entryID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Note
	for rows.Next() {
		var n Note
		var at string
		if err := rows.Scan(&n.ID, &n.EntryID, &n.BlockID, &n.Range, &n.Author, &n.Body, &n.Resolved, &at); err != nil {
			return nil, err
		}
		n.CreatedAt = db.ParseTime(at)
		out = append(out, n)
	}
	return out, rows.Err()
}

// ResolveNote marks a note resolved (or reopens it).
func (s *Store) ResolveNote(ctx context.Context, entryID, noteID int64, resolved bool, actor string) error {
	return s.writeQuiet(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE editor_notes SET resolved = ? WHERE id = ? AND entry_id = ?`, resolved, noteID, entryID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrNotFound
		}
		return audit(ctx, tx, actor, "note.resolve", "entry:"+strconv.FormatInt(entryID, 10), map[string]any{"note": noteID, "resolved": resolved})
	})
}

// OpenNoteCount counts unresolved notes on an entry.
func (s *Store) OpenNoteCount(ctx context.Context, entryID int64) int {
	var n int
	_ = s.db.R.QueryRowContext(ctx, `SELECT COUNT(*) FROM editor_notes WHERE entry_id = ? AND resolved = 0`, entryID).Scan(&n)
	return n
}

// Assignees returns the user IDs assigned to an entry.
func (s *Store) Assignees(ctx context.Context, entryID int64) ([]int64, error) {
	rows, err := s.db.R.QueryContext(ctx, `SELECT user_id FROM entry_assignments WHERE entry_id = ? ORDER BY created_at`, entryID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if rows.Scan(&id) == nil {
			out = append(out, id)
		}
	}
	return out, rows.Err()
}

// SetAssignees replaces an entry's assignees.
func (s *Store) SetAssignees(ctx context.Context, entryID int64, users []int64, actor string) error {
	return s.writeQuiet(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM entry_assignments WHERE entry_id = ?`, entryID); err != nil {
			return err
		}
		for _, u := range users {
			if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO entry_assignments (entry_id, user_id, assigned_by, created_at) VALUES (?, ?, ?, ?)`,
				entryID, u, actor, db.Now()); err != nil {
				return err
			}
		}
		return audit(ctx, tx, actor, "entry.assign", "entry:"+strconv.FormatInt(entryID, 10), map[string]any{"users": users})
	})
}

// SetCreatedBy records which account owns an entry (for "own" permissions).
func (s *Store) SetCreatedBy(ctx context.Context, entryID, userID int64) error {
	return s.writeQuiet(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE entries SET created_by = ? WHERE id = ?`, userID, entryID)
		return err
	})
}

// 404 tracking: hits are counted in memory and flushed in batches, so a
// crawler hammering missing URLs does not turn into a write per request.
var notFoundBuf = struct {
	sync.Mutex
	m map[*Store]map[string]int
}{m: map[*Store]map[string]int{}}

// NoteNotFound counts a 404 for path.
func (s *Store) NoteNotFound(path string) {
	if len(path) > 500 {
		return
	}
	notFoundBuf.Lock()
	defer notFoundBuf.Unlock()
	m := notFoundBuf.m[s]
	if m == nil {
		m = map[string]int{}
		notFoundBuf.m[s] = m
	}
	if len(m) < 5000 {
		m[path]++
	}
}

// FlushNotFound writes buffered 404 counts.
func (s *Store) FlushNotFound(ctx context.Context) error {
	notFoundBuf.Lock()
	m := notFoundBuf.m[s]
	delete(notFoundBuf.m, s)
	notFoundBuf.Unlock()
	if len(m) == 0 {
		return nil
	}
	return s.writeQuiet(ctx, func(tx *sql.Tx) error {
		now := db.Now()
		for p, n := range m {
			if _, err := tx.ExecContext(ctx, `INSERT INTO not_found (path, hits, last_seen) VALUES (?, ?, ?)
				ON CONFLICT(path) DO UPDATE SET hits = hits + excluded.hits, last_seen = excluded.last_seen`, p, n, now); err != nil {
				return err
			}
		}
		return nil
	})
}

// NotFoundHit is a missing path and its hit count.
type NotFoundHit struct {
	Path     string
	Hits     int
	LastSeen time.Time
}

// TopNotFound lists the most requested missing paths that have no redirect.
func (s *Store) TopNotFound(ctx context.Context, limit int) ([]NotFoundHit, error) {
	rows, err := s.db.R.QueryContext(ctx, `SELECT path, hits, last_seen FROM not_found WHERE path NOT IN (SELECT from_path FROM redirects)
		ORDER BY hits DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []NotFoundHit
	for rows.Next() {
		var h NotFoundHit
		var at string
		if err := rows.Scan(&h.Path, &h.Hits, &at); err != nil {
			return nil, err
		}
		h.LastSeen = db.ParseTime(at)
		out = append(out, h)
	}
	return out, rows.Err()
}

// ClearNotFound forgets a path's 404 count.
func (s *Store) ClearNotFound(ctx context.Context, path string) error {
	return s.writeQuiet(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM not_found WHERE path = ?`, path)
		return err
	})
}

// EntryBrief is an id, title and status (for pickers and usage lists).
type EntryBrief struct {
	ID     int64
	Title  string
	Slug   string
	Type   string
	Status string
}

// EntriesUsing lists entries whose body or featured image mention s.
func (s *Store) EntriesUsing(ctx context.Context, needle string) ([]EntryBrief, error) {
	like := "%" + strings.NewReplacer("%", "\\%", "_", "\\_").Replace(needle) + "%"
	rows, err := s.db.R.QueryContext(ctx, `SELECT id, title, slug, type, status FROM entries
		WHERE (doc_json LIKE ? ESCAPE '\' OR featured_image = ? OR id IN (SELECT entry_id FROM seo WHERE og_image = ?)) AND status != 'trashed'
		ORDER BY updated_at DESC LIMIT 100`, like, needle, needle)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []EntryBrief
	for rows.Next() {
		var b EntryBrief
		if err := rows.Scan(&b.ID, &b.Title, &b.Slug, &b.Type, &b.Status); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// DeleteEntry removes a trashed entry for good (published URLs get a 410
// unless a redirect exists).
func (s *Store) DeleteEntry(ctx context.Context, id int64, actor string) error {
	e, err := s.GetEntry(ctx, id)
	if err != nil {
		return err
	}
	if e.Status != "trashed" {
		return fmt.Errorf("move the entry to the trash first")
	}
	return s.write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM entries WHERE id = ?`, id); err != nil {
			return err
		}
		return audit(ctx, tx, actor, "entry.delete", "entry:"+strconv.FormatInt(id, 10), map[string]any{"slug": e.Slug, "title": e.Title})
	})
}

// EntryFields returns all custom fields of an entry as raw JSON strings.
func (s *Store) EntryFields(ctx context.Context, id int64) (map[string]string, error) {
	rows, err := s.db.R.QueryContext(ctx, `SELECT key, value_json FROM entry_fields WHERE entry_id = ? ORDER BY key`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return nil, err
		}
		out[k] = v
	}
	return out, rows.Err()
}

// SetEntryField stores (or with an empty value, removes) a custom field.
func (s *Store) SetEntryField(ctx context.Context, id int64, key, valueJSON, actor string) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		var err error
		if valueJSON == "" {
			_, err = tx.ExecContext(ctx, `DELETE FROM entry_fields WHERE entry_id = ? AND key = ?`, id, key)
		} else {
			_, err = tx.ExecContext(ctx, `INSERT INTO entry_fields (entry_id, key, value_json) VALUES (?, ?, ?)
				ON CONFLICT(entry_id, key) DO UPDATE SET value_json = excluded.value_json`, id, key, valueJSON)
		}
		if err != nil {
			return err
		}
		return audit(ctx, tx, actor, "entry.field", "entry:"+strconv.FormatInt(id, 10), map[string]any{"key": key})
	})
}

// ErrForbidden is returned when an actor may not make a change.
var ErrForbidden = errors.New("not allowed")
