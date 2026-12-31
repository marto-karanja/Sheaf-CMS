package site

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/marto-karanja/sheaf-cms/internal/content"
	"github.com/marto-karanja/sheaf-cms/internal/db"
)

// SaveInput is a whole-document save from the editor. The store turns it
// into block operations against BaseVersion, the same ops an agent sends.
type SaveInput struct {
	BaseVersion int
	Doc         *content.Doc       // nil = body unchanged
	Meta        *content.MetaPatch // changed fields only; nil = none
	Actor       string
	Reason      string
}

// SaveResult reports what a save did.
type SaveResult struct {
	Entry     *Entry
	Ops       []content.Op
	Rebased   bool // applied on top of someone else's newer version
	Unchanged bool
}

// ClashError means a save could not be rebased: the same blocks were
// changed by someone else since the base version.
type ClashError struct {
	Current int      `json:"current_version"`
	Blocks  []string `json:"clashing_blocks"`
}

func (e *ClashError) Error() string {
	return fmt.Sprintf("someone else changed the same blocks (now at version %d): %s", e.Current, strings.Join(e.Blocks, ", "))
}

// RevisionDoc returns a stored revision's document and title.
func (s *Store) RevisionDoc(ctx context.Context, id int64, version int) (*content.Doc, string, error) {
	var raw, title string
	err := s.db.R.QueryRowContext(ctx, `SELECT doc_json, title FROM revisions WHERE entry_id = ? AND version = ?`, id, version).Scan(&raw, &title)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, "", ErrNotFound
	}
	if err != nil {
		return nil, "", err
	}
	d, err := content.ParseDoc([]byte(raw))
	return d, title, err
}

// SaveOps computes the ops for a save against its base version.
func (s *Store) SaveOps(ctx context.Context, id int64, in SaveInput) ([]content.Op, *content.Doc, error) {
	cur, err := s.GetEntry(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	base := cur.Doc
	if in.BaseVersion != cur.Version {
		if base, _, err = s.RevisionDoc(ctx, id, in.BaseVersion); err != nil {
			return nil, nil, fmt.Errorf("base version %d is no longer stored; reload the entry", in.BaseVersion)
		}
	}
	var ops []content.Op
	if in.Doc != nil {
		if ops, err = content.Diff(base, in.Doc); err != nil {
			return nil, nil, err
		}
	}
	if in.Meta != nil && !metaEmpty(in.Meta) {
		ops = append(ops, content.Op{Op: "set_meta", Meta: in.Meta})
	}
	return ops, base, nil
}

func metaEmpty(m *content.MetaPatch) bool {
	b, _ := json.Marshal(m)
	return string(b) == "{}"
}

// SaveDoc saves an editor document. When the entry moved on since the base
// version, the save is rebased onto the newer version if it touches none of
// the blocks that changed; otherwise it returns *ClashError.
func (s *Store) SaveDoc(ctx context.Context, id int64, in SaveInput) (*SaveResult, error) {
	for attempt := 0; attempt < 3; attempt++ {
		ops, base, err := s.SaveOps(ctx, id, in)
		if err != nil {
			return nil, err
		}
		cur, err := s.GetEntry(ctx, id)
		if err != nil {
			return nil, err
		}
		if len(ops) == 0 {
			return &SaveResult{Entry: cur, Unchanged: true}, nil
		}
		at := in.BaseVersion
		rebased := false
		if cur.Version != in.BaseVersion {
			changed := map[string]bool{}
			for _, b := range content.ChangedBlocks(base, cur.Doc) {
				changed[b] = true
			}
			var clash []string
			for _, op := range ops {
				for _, t := range content.OpTargets(op) {
					if changed[t] {
						clash = append(clash, t)
					}
				}
			}
			if len(clash) > 0 {
				sort.Strings(clash)
				return nil, &ClashError{Current: cur.Version, Blocks: dedupe(clash)}
			}
			at, rebased = cur.Version, true
		}
		e, err := s.ApplyOps(ctx, id, at, ops, in.Actor, in.Reason)
		var ce *ConflictError
		if errors.As(err, &ce) {
			continue // someone saved in between; recompute
		}
		if err != nil {
			return nil, err
		}
		return &SaveResult{Entry: e, Ops: ops, Rebased: rebased}, nil
	}
	return nil, fmt.Errorf("the entry is changing too fast; reload and try again")
}

func dedupe(list []string) []string {
	var out []string
	for i, x := range list {
		if i == 0 || x != list[i-1] {
			out = append(out, x)
		}
	}
	return out
}

// RestoreRevision makes an old revision current again (as a new version).
func (s *Store) RestoreRevision(ctx context.Context, id int64, version int, actor string) (*Entry, error) {
	cur, err := s.GetEntry(ctx, id)
	if err != nil {
		return nil, err
	}
	doc, title, err := s.RevisionDoc(ctx, id, version)
	if err != nil {
		return nil, err
	}
	ops, err := content.Diff(cur.Doc, doc)
	if err != nil {
		return nil, err
	}
	if title != "" && title != cur.Title {
		ops = append(ops, content.Op{Op: "set_meta", Meta: &content.MetaPatch{Title: &title}})
	}
	if len(ops) == 0 {
		return cur, nil
	}
	return s.ApplyOps(ctx, id, cur.Version, ops, actor, "restore version "+strconv.Itoa(version))
}

// Suggestion is a set of ops waiting for review.
type Suggestion struct {
	ID          int64        `json:"id"`
	EntryID     int64        `json:"entry_id"`
	EntryTitle  string       `json:"entry_title,omitempty"`
	BaseVersion int          `json:"base_version"`
	Ops         []content.Op `json:"ops"`
	Actor       string       `json:"actor"`
	Reason      string       `json:"reason,omitempty"`
	Status      string       `json:"status"`
	DecidedBy   string       `json:"decided_by,omitempty"`
	DecidedAt   *time.Time   `json:"decided_at,omitempty"`
	CreatedAt   time.Time    `json:"created_at"`
}

// Suggest stores ops as a suggestion. They must apply cleanly to the base
// version and give a valid document.
func (s *Store) Suggest(ctx context.Context, id int64, baseVersion int, ops []content.Op, actor, reason string) (*Suggestion, error) {
	if len(ops) == 0 {
		return nil, fmt.Errorf("nothing to suggest")
	}
	cur, err := s.GetEntry(ctx, id)
	if err != nil {
		return nil, err
	}
	base := cur.Doc
	if baseVersion != cur.Version {
		if base, _, err = s.RevisionDoc(ctx, id, baseVersion); err != nil {
			return nil, fmt.Errorf("base version %d is no longer stored", baseVersion)
		}
	}
	doc, _, err := content.Apply(base, ops)
	if err != nil {
		return nil, err
	}
	if err := content.Validate(doc, &content.ValidateOptions{Section: s.ValidateSection}); err != nil {
		return nil, err
	}
	raw, _ := json.Marshal(ops)
	var sid int64
	err = s.write(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `INSERT INTO suggestions (entry_id, base_version, ops_json, actor, reason, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
			id, baseVersion, string(raw), actor, reason, db.Now())
		if err != nil {
			return err
		}
		sid, _ = res.LastInsertId()
		return audit(ctx, tx, actor, "suggestion.create", "entry:"+strconv.FormatInt(id, 10), map[string]any{"suggestion": sid, "ops": len(ops), "reason": reason})
	})
	if err != nil {
		return nil, err
	}
	return s.GetSuggestion(ctx, sid)
}

const suggestionCols = `s.id, s.entry_id, e.title, s.base_version, s.ops_json, s.actor, s.reason, s.status, s.decided_by, s.decided_at, s.created_at`

func scanSuggestion(row interface{ Scan(...any) error }) (*Suggestion, error) {
	var sg Suggestion
	var raw, created string
	var decided sql.NullString
	if err := row.Scan(&sg.ID, &sg.EntryID, &sg.EntryTitle, &sg.BaseVersion, &raw, &sg.Actor, &sg.Reason, &sg.Status, &sg.DecidedBy, &decided, &created); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	if err := json.Unmarshal([]byte(raw), &sg.Ops); err != nil {
		return nil, err
	}
	sg.CreatedAt = db.ParseTime(created)
	if decided.Valid {
		t := db.ParseTime(decided.String)
		sg.DecidedAt = &t
	}
	return &sg, nil
}

// GetSuggestion loads one suggestion.
func (s *Store) GetSuggestion(ctx context.Context, sid int64) (*Suggestion, error) {
	return scanSuggestion(s.db.R.QueryRowContext(ctx, `SELECT `+suggestionCols+` FROM suggestions s JOIN entries e ON e.id = s.entry_id WHERE s.id = ?`, sid))
}

// Suggestions lists suggestions for an entry (0 = all entries) with a
// status ("" = pending).
func (s *Store) Suggestions(ctx context.Context, entryID int64, status string) ([]*Suggestion, error) {
	if status == "" {
		status = "pending"
	}
	q := `SELECT ` + suggestionCols + ` FROM suggestions s JOIN entries e ON e.id = s.entry_id WHERE s.status = ?`
	args := []any{status}
	if entryID != 0 {
		q += ` AND s.entry_id = ?`
		args = append(args, entryID)
	}
	rows, err := s.db.R.QueryContext(ctx, q+` ORDER BY s.id DESC LIMIT 200`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Suggestion
	for rows.Next() {
		sg, err := scanSuggestion(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, sg)
	}
	return out, rows.Err()
}

// CountSuggestions counts pending suggestions.
func (s *Store) CountSuggestions(ctx context.Context) int {
	var n int
	_ = s.db.R.QueryRowContext(ctx, `SELECT COUNT(*) FROM suggestions WHERE status = 'pending'`).Scan(&n)
	return n
}

// OpSubject is the block an op is about ("meta" for set_meta).
func OpSubject(op content.Op) string {
	switch {
	case op.Op == "set_meta":
		return "meta"
	case op.Block != nil:
		return op.Block.ID
	}
	return op.ID
}

// DecideSuggestion accepts or rejects a suggestion. With accept and a
// non-empty only, just the ops about those blocks are applied ("meta" for
// entry fields) and the suggestion is marked partial.
func (s *Store) DecideSuggestion(ctx context.Context, sid int64, accept bool, only []string, actor string) (*Entry, error) {
	sg, err := s.GetSuggestion(ctx, sid)
	if err != nil {
		return nil, err
	}
	if sg.Status != "pending" {
		return nil, fmt.Errorf("suggestion %d is already %s", sid, sg.Status)
	}
	status := "rejected"
	var e *Entry
	if accept {
		ops := sg.Ops
		status = "accepted"
		if len(only) > 0 {
			keep := map[string]bool{}
			for _, b := range only {
				keep[b] = true
			}
			ops = nil
			for _, op := range sg.Ops {
				if keep[OpSubject(op)] {
					ops = append(ops, op)
				}
			}
			if len(ops) == 0 {
				return nil, fmt.Errorf("none of the selected changes are in suggestion %d", sid)
			}
			if len(ops) < len(sg.Ops) {
				status = "partial"
			}
		}
		cur, err := s.GetEntry(ctx, sg.EntryID)
		if err != nil {
			return nil, err
		}
		reason := fmt.Sprintf("suggestion %d by %s, accepted by %s", sid, sg.Actor, actor)
		if sg.Reason != "" {
			reason += ": " + sg.Reason
		}
		if e, err = s.ApplyOps(ctx, sg.EntryID, cur.Version, ops, sg.Actor, reason); err != nil {
			return nil, fmt.Errorf("the suggestion no longer applies (%v); reject it or ask for a new one", err)
		}
	}
	err = s.write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE suggestions SET status = ?, decided_by = ?, decided_at = ? WHERE id = ?`, status, actor, db.Now(), sid); err != nil {
			return err
		}
		return audit(ctx, tx, actor, "suggestion."+status, "entry:"+strconv.FormatInt(sg.EntryID, 10), map[string]any{"suggestion": sid})
	})
	return e, err
}
