package site

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/marto-karanja/sheaf-cms/internal/db"
)

// Comment statuses.
var CommentStatuses = []string{"pending", "approved", "spam", "trash"}

// Comment is one public comment.
type Comment struct {
	ID         int64      `json:"id"`
	EntryID    int64      `json:"entry_id"`
	ParentID   int64      `json:"parent_id,omitempty"`
	UserID     int64      `json:"user_id,omitempty"`
	AuthorName string     `json:"author_name"`
	Email      string     `json:"email,omitempty"`
	URL        string     `json:"url,omitempty"`
	Body       string     `json:"body"`
	Status     string     `json:"status"`
	IPHash     string     `json:"-"`
	UserAgent  string     `json:"-"`
	CreatedAt  time.Time  `json:"created_at"`
	EntryTitle string     `json:"entry_title,omitempty"`
	EntrySlug  string     `json:"entry_slug,omitempty"`
	Replies    []*Comment `json:"replies,omitempty"`
	Depth      int        `json:"-"`
}

// NewComment is a comment to add.
type NewComment struct {
	EntryID    int64
	ParentID   int64
	UserID     int64 // set for logged-in members: published at once
	AuthorName string
	Email      string
	URL        string
	Body       string
	IPHash     string
	UserAgent  string
	Notify     bool
	Status     string // "" = decided by the moderation rules
}

// Comment limits.
const (
	MaxCommentLen   = 5000
	MaxCommentDepth = 5
	MaxCommentLinks = 2 // more links than this holds a comment for review
)

// CommentError is a problem with the commenter's input (shown to them).
type CommentError struct{ Msg string }

func (e *CommentError) Error() string { return e.Msg }

// CommentsOpen reports whether an entry accepts new comments now.
func (s *Store) CommentsOpen(e *Entry) bool {
	set := s.Settings().Comments
	if set.Disabled || !e.CommentsOpen || e.Status != "published" {
		return false
	}
	if set.CloseAfterDays > 0 && time.Since(e.Date()) > time.Duration(set.CloseAfterDays)*24*time.Hour {
		return false
	}
	return true
}

// AddComment validates and stores a comment. Approved comments clear the
// page cache; pending ones do not touch public pages.
func (s *Store) AddComment(ctx context.Context, in NewComment) (*Comment, error) {
	in.AuthorName = strings.TrimSpace(in.AuthorName)
	in.Email = strings.ToLower(strings.TrimSpace(in.Email))
	in.URL = strings.TrimSpace(in.URL)
	in.Body = strings.TrimSpace(strings.ReplaceAll(in.Body, "\r\n", "\n"))
	switch {
	case in.AuthorName == "" || utf8.RuneCountInString(in.AuthorName) > 80:
		return nil, &CommentError{"Please give a name (up to 80 characters)."}
	case in.UserID == 0 && (!strings.Contains(in.Email, "@") || len(in.Email) > 254 || strings.ContainsAny(in.Email, " <>\"")):
		return nil, &CommentError{"Please give a valid email address. It is not published."}
	case in.Body == "":
		return nil, &CommentError{"Please write a comment."}
	case utf8.RuneCountInString(in.Body) > MaxCommentLen:
		return nil, &CommentError{fmt.Sprintf("Comments can be up to %d characters.", MaxCommentLen)}
	}
	if in.URL != "" {
		u, err := url.Parse(in.URL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || len(in.URL) > 300 {
			return nil, &CommentError{"The website must be a full http(s) address."}
		}
	}
	e, err := s.GetEntry(ctx, in.EntryID)
	if err != nil {
		return nil, err
	}
	if !s.CommentsOpen(e) {
		return nil, &CommentError{"Comments are closed for this page."}
	}
	if in.ParentID != 0 {
		var pEntry int64
		var pStatus string
		err := s.db.R.QueryRowContext(ctx, `SELECT entry_id, status FROM comments WHERE id = ?`, in.ParentID).Scan(&pEntry, &pStatus)
		if err != nil || pEntry != in.EntryID || pStatus != "approved" {
			return nil, &CommentError{"The comment you replied to is not available."}
		}
		if s.commentDepth(ctx, in.ParentID) >= MaxCommentDepth {
			return nil, &CommentError{"This thread is too deep to reply to."}
		}
	}

	status := in.Status
	if status == "" {
		status = s.autoStatus(ctx, in)
	}
	if len(in.UserAgent) > 300 {
		in.UserAgent = in.UserAgent[:300]
	}
	var id int64
	fn := func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `INSERT INTO comments (entry_id, parent_id, user_id, author_name, email, url, body, status, ip_hash, user_agent, notify, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, in.EntryID, nullID(in.ParentID), nullID(in.UserID), in.AuthorName, in.Email, in.URL, in.Body,
			status, in.IPHash, in.UserAgent, in.Notify, db.Now())
		if err != nil {
			return err
		}
		id, _ = res.LastInsertId()
		return nil
	}
	if status == "approved" {
		err = s.write(ctx, fn)
	} else {
		err = s.writeQuiet(ctx, fn)
	}
	if err != nil {
		return nil, err
	}
	return s.GetComment(ctx, id)
}

// autoStatus: members publish at once; a first comment from a new email is
// held; later comments from approved commenters publish, unless they carry
// many links or the site holds every comment.
func (s *Store) autoStatus(ctx context.Context, in NewComment) string {
	if in.UserID != 0 {
		return "approved"
	}
	if s.Settings().Comments.HoldAll {
		return "pending"
	}
	if strings.Count(strings.ToLower(in.Body), "http") > MaxCommentLinks {
		return "pending"
	}
	var n int
	_ = s.db.R.QueryRowContext(ctx, `SELECT COUNT(*) FROM comments WHERE email = ? AND status = 'approved'`, in.Email).Scan(&n)
	if n > 0 {
		return "approved"
	}
	return "pending"
}

func (s *Store) commentDepth(ctx context.Context, id int64) int {
	d := 0
	for id != 0 && d < 50 {
		var parent sql.NullInt64
		if err := s.db.R.QueryRowContext(ctx, `SELECT parent_id FROM comments WHERE id = ?`, id).Scan(&parent); err != nil {
			break
		}
		d++
		id = parent.Int64
	}
	return d
}

func nullID(id int64) any {
	if id == 0 {
		return nil
	}
	return id
}

const commentCols = `c.id, c.entry_id, COALESCE(c.parent_id, 0), COALESCE(c.user_id, 0), c.author_name, c.email, c.url, c.body, c.status,
	c.ip_hash, c.user_agent, c.created_at, e.title, e.slug`

func scanComment(row interface{ Scan(...any) error }) (*Comment, error) {
	var c Comment
	var at string
	err := row.Scan(&c.ID, &c.EntryID, &c.ParentID, &c.UserID, &c.AuthorName, &c.Email, &c.URL, &c.Body, &c.Status,
		&c.IPHash, &c.UserAgent, &at, &c.EntryTitle, &c.EntrySlug)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	c.CreatedAt = db.ParseTime(at)
	return &c, nil
}

// GetComment loads one comment.
func (s *Store) GetComment(ctx context.Context, id int64) (*Comment, error) {
	return scanComment(s.db.R.QueryRowContext(ctx, `SELECT `+commentCols+` FROM comments c JOIN entries e ON e.id = c.entry_id WHERE c.id = ?`, id))
}

func (s *Store) queryComments(ctx context.Context, where string, args ...any) ([]*Comment, error) {
	rows, err := s.db.R.QueryContext(ctx, `SELECT `+commentCols+` FROM comments c JOIN entries e ON e.id = c.entry_id WHERE `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Comment
	for rows.Next() {
		c, err := scanComment(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// CommentThreads returns an entry's approved comments as threads, oldest
// first: page (1-based) holds perPage top-level comments with all their
// replies. It also returns the number of pages.
func (s *Store) CommentThreads(ctx context.Context, entryID int64, page, perPage int) ([]*Comment, int, int, error) {
	if s.approvedCount(ctx, entryID) == 0 {
		return nil, 0, 1, nil
	}
	all, err := s.queryComments(ctx, `c.entry_id = ? AND c.status = 'approved' ORDER BY c.created_at, c.id`, entryID)
	if err != nil {
		return nil, 0, 0, err
	}
	byID := map[int64]*Comment{}
	for _, c := range all {
		byID[c.ID] = c
	}
	var roots []*Comment
	for _, c := range all {
		if p := byID[c.ParentID]; p != nil {
			p.Replies = append(p.Replies, c)
		} else {
			roots = append(roots, c) // a reply whose parent is not approved shows at top level
		}
	}
	var depth func(list []*Comment, d int)
	depth = func(list []*Comment, d int) {
		for _, c := range list {
			c.Depth = d
			depth(c.Replies, d+1)
		}
	}
	depth(roots, 0)
	if perPage <= 0 {
		perPage = 50
	}
	pages := max(1, (len(roots)+perPage-1)/perPage)
	if page < 1 {
		page = 1
	}
	from := (page - 1) * perPage
	if from >= len(roots) {
		return nil, len(all), pages, nil
	}
	to := min(len(roots), from+perPage)
	return roots[from:to], len(all), pages, nil
}

// CommentQuery filters the moderation queue.
type CommentQuery struct {
	Status  string // "" = pending
	EntryID int64
	Email   string
	Search  string
	Limit   int
	Offset  int
}

// ListComments returns comments for the admin, newest first, and the total.
func (s *Store) ListComments(ctx context.Context, q CommentQuery) ([]*Comment, int, error) {
	if q.Status == "" {
		q.Status = "pending"
	}
	if q.Limit <= 0 {
		q.Limit = 50
	}
	where := []string{"c.status = ?"}
	args := []any{q.Status}
	if q.Status == "all" {
		where, args = []string{"1"}, nil
	}
	if q.EntryID != 0 {
		where = append(where, "c.entry_id = ?")
		args = append(args, q.EntryID)
	}
	if q.Email != "" {
		where = append(where, "c.email = ?")
		args = append(args, strings.ToLower(strings.TrimSpace(q.Email)))
	}
	if q.Search != "" {
		where = append(where, "(c.body LIKE ? OR c.author_name LIKE ?)")
		like := "%" + q.Search + "%"
		args = append(args, like, like)
	}
	cond := strings.Join(where, " AND ")
	var total int
	if err := s.db.R.QueryRowContext(ctx, `SELECT COUNT(*) FROM comments c WHERE `+cond, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	list, err := s.queryComments(ctx, cond+` ORDER BY c.id DESC LIMIT ? OFFSET ?`, append(args, q.Limit, q.Offset)...)
	return list, total, err
}

// CommentCounts counts comments by status.
func (s *Store) CommentCounts(ctx context.Context) map[string]int {
	out := map[string]int{}
	rows, err := s.db.R.QueryContext(ctx, `SELECT status, COUNT(*) FROM comments GROUP BY status`)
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

// SetCommentStatus moderates comments.
func (s *Store) SetCommentStatus(ctx context.Context, ids []int64, status, actor string) error {
	if !oneOf(status, CommentStatuses) {
		return fmt.Errorf("status must be one of %s", strings.Join(CommentStatuses, ", "))
	}
	if len(ids) == 0 {
		return nil
	}
	return s.write(ctx, func(tx *sql.Tx) error {
		for _, id := range ids {
			if _, err := tx.ExecContext(ctx, `UPDATE comments SET status = ? WHERE id = ?`, status, id); err != nil {
				return err
			}
		}
		return audit(ctx, tx, actor, "comment."+status, "comments", map[string]any{"ids": ids})
	})
}

// DeleteCommentsByEmail removes every comment from an email (a commenter's
// deletion request) and returns how many were removed.
func (s *Store) DeleteCommentsByEmail(ctx context.Context, email, actor string) (int, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	if email == "" {
		return 0, fmt.Errorf("email is required")
	}
	var n int64
	err := s.write(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `DELETE FROM comments WHERE email = ?`, email)
		if err != nil {
			return err
		}
		n, _ = res.RowsAffected()
		return audit(ctx, tx, actor, "comment.erase", "comments", map[string]any{"count": n})
	})
	return int(n), err
}

// SetCommentsOpen opens or closes comments on one entry.
func (s *Store) SetCommentsOpen(ctx context.Context, entryID int64, open bool, actor string) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE entries SET comments_open = ? WHERE id = ?`, open, entryID); err != nil {
			return err
		}
		return audit(ctx, tx, actor, "entry.comments", "entry:"+strconv.FormatInt(entryID, 10), map[string]any{"open": open})
	})
}

// RecentComments returns the newest approved comments (entryID 0 = site
// wide), for comment feeds.
func (s *Store) RecentComments(ctx context.Context, entryID int64, limit int) ([]*Comment, error) {
	if entryID != 0 {
		return s.queryComments(ctx, `c.entry_id = ? AND c.status = 'approved' AND e.status = 'published' ORDER BY c.id DESC LIMIT ?`, entryID, limit)
	}
	return s.queryComments(ctx, `c.status = 'approved' AND e.status = 'published' ORDER BY c.id DESC LIMIT ?`, limit)
}

// ImportComment stores a comment from another system, keeping its status
// and threading (parentSource is the source id of its parent).
func (s *Store) ImportComment(ctx context.Context, sourceID, parentSource string, in NewComment, created time.Time) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		var exists int64
		if err := tx.QueryRowContext(ctx, `SELECT id FROM comments WHERE source_id = ? AND entry_id = ?`, sourceID, in.EntryID).Scan(&exists); err == nil {
			return nil
		}
		var parent any
		if parentSource != "" && parentSource != "0" {
			var pid int64
			if err := tx.QueryRowContext(ctx, `SELECT id FROM comments WHERE source_id = ? AND entry_id = ?`, parentSource, in.EntryID).Scan(&pid); err == nil {
				parent = pid
			}
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO comments (entry_id, parent_id, author_name, email, url, body, status, source_id, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`, in.EntryID, parent, in.AuthorName, strings.ToLower(in.Email), in.URL, in.Body, in.Status, sourceID, db.FormatTime(created))
		return err
	})
}

// approvedCount returns the number of approved comments on an entry from
// the in-memory table, loading it once after each change.
func (s *Store) approvedCount(ctx context.Context, entryID int64) int {
	s.approvedMu.Lock()
	defer s.approvedMu.Unlock()
	if s.approved == nil {
		// Load without the lock; keep the result only if no write landed meanwhile.
		gen := s.approvedGen
		s.approvedMu.Unlock()
		m, ok := s.loadApproved(ctx)
		s.approvedMu.Lock()
		if !ok {
			return 1 // unknown: let the caller query
		}
		if gen == s.approvedGen {
			s.approved = m
		}
		return m[entryID]
	}
	return s.approved[entryID]
}

func (s *Store) loadApproved(ctx context.Context) (map[int64]int, bool) {
	m := map[int64]int{}
	rows, err := s.db.R.QueryContext(ctx, `SELECT entry_id, COUNT(*) FROM comments WHERE status = 'approved' GROUP BY entry_id`)
	if err != nil {
		return nil, false
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var n int
		if rows.Scan(&id, &n) == nil {
			m[id] = n
		}
	}
	return m, rows.Err() == nil
}

// commentsChanged drops the approved-comment counts.
func (s *Store) commentsChanged() {
	s.approvedMu.Lock()
	s.approved = nil
	s.approvedGen++
	s.approvedMu.Unlock()
}
