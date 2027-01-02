package site

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/marto-karanja/sheaf-cms/internal/db"
)

// ContactStatuses are the states of a contact message.
var ContactStatuses = []string{"new", "read", "spam"}

// MaxContactLen is the longest message body accepted.
const MaxContactLen = 5000

// ContactMessage is one message sent through a contact form.
type ContactMessage struct {
	ID        int64
	Name      string
	Email     string
	Subject   string
	Body      string
	Status    string
	Page      string
	CreatedAt time.Time
}

// NewContact is a visitor's message before it is stored.
type NewContact struct {
	Name, Email, Subject, Body, Page, IPHash, UserAgent string
	Spam                                                bool
}

// ContactError is a problem the visitor can fix.
type ContactError struct{ Msg string }

func (e *ContactError) Error() string { return e.Msg }

// AddContactMessage validates and stores a message.
func (s *Store) AddContactMessage(ctx context.Context, in NewContact) (*ContactMessage, error) {
	in.Name = strings.TrimSpace(in.Name)
	in.Email = strings.ToLower(strings.TrimSpace(in.Email))
	in.Subject = strings.TrimSpace(in.Subject)
	in.Body = strings.TrimSpace(strings.ReplaceAll(in.Body, "\r\n", "\n"))
	switch {
	case in.Name == "" || utf8.RuneCountInString(in.Name) > 80:
		return nil, &ContactError{"Please give your name (up to 80 characters)."}
	case !strings.Contains(in.Email, "@") || len(in.Email) > 254 || strings.ContainsAny(in.Email, " <>\",;"):
		return nil, &ContactError{"Please give a valid email address so we can reply."}
	case utf8.RuneCountInString(in.Subject) > 120:
		return nil, &ContactError{"The subject can be up to 120 characters."}
	case in.Body == "":
		return nil, &ContactError{"Please write a message."}
	case utf8.RuneCountInString(in.Body) > MaxContactLen:
		return nil, &ContactError{fmt.Sprintf("Messages can be up to %d characters.", MaxContactLen)}
	}
	if len(in.UserAgent) > 300 {
		in.UserAgent = in.UserAgent[:300]
	}
	if len(in.Page) > 200 {
		in.Page = ""
	}
	status := "new"
	if in.Spam {
		status = "spam"
	}
	var id int64
	err := s.writeQuiet(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `INSERT INTO contact_messages (name, email, subject, body, status, page, ip_hash, user_agent, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`, in.Name, in.Email, in.Subject, in.Body, status, in.Page, in.IPHash, in.UserAgent, db.Now())
		if err != nil {
			return err
		}
		id, _ = res.LastInsertId()
		return nil
	})
	if err != nil {
		return nil, err
	}
	return s.GetContactMessage(ctx, id)
}

// GetContactMessage returns one message.
func (s *Store) GetContactMessage(ctx context.Context, id int64) (*ContactMessage, error) {
	row := s.db.R.QueryRowContext(ctx, `SELECT id, name, email, subject, body, status, page, created_at FROM contact_messages WHERE id = ?`, id)
	return scanContact(row)
}

type rowScanner interface{ Scan(...any) error }

func scanContact(r rowScanner) (*ContactMessage, error) {
	var m ContactMessage
	var created string
	if err := r.Scan(&m.ID, &m.Name, &m.Email, &m.Subject, &m.Body, &m.Status, &m.Page, &created); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	m.CreatedAt = db.ParseTime(created)
	return &m, nil
}

// ListContactMessages lists messages with the given status, newest first;
// an empty status lists everything except spam.
func (s *Store) ListContactMessages(ctx context.Context, status string, limit, offset int) ([]ContactMessage, int, error) {
	where, args := `status <> 'spam'`, []any{}
	if status != "" {
		where, args = `status = ?`, []any{status}
	}
	var total int
	if err := s.db.R.QueryRowContext(ctx, `SELECT COUNT(*) FROM contact_messages WHERE `+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := s.db.R.QueryContext(ctx, `SELECT id, name, email, subject, body, status, page, created_at FROM contact_messages
		WHERE `+where+` ORDER BY id DESC LIMIT ? OFFSET ?`, append(args, limit, offset)...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	var out []ContactMessage
	for rows.Next() {
		m, err := scanContact(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, *m)
	}
	return out, total, rows.Err()
}

// ContactCounts returns the number of messages per status.
func (s *Store) ContactCounts(ctx context.Context) map[string]int {
	out := map[string]int{}
	rows, err := s.db.R.QueryContext(ctx, `SELECT status, COUNT(*) FROM contact_messages GROUP BY status`)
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

// SetContactStatus moves messages between new, read and spam.
func (s *Store) SetContactStatus(ctx context.Context, ids []int64, status string) error {
	if !oneOf(status, ContactStatuses) {
		return fmt.Errorf("status must be one of %s", strings.Join(ContactStatuses, ", "))
	}
	return s.writeQuiet(ctx, func(tx *sql.Tx) error {
		for _, id := range ids {
			if _, err := tx.ExecContext(ctx, `UPDATE contact_messages SET status = ? WHERE id = ?`, status, id); err != nil {
				return err
			}
		}
		return nil
	})
}

// DeleteContactMessages removes messages for good.
func (s *Store) DeleteContactMessages(ctx context.Context, ids []int64) error {
	return s.writeQuiet(ctx, func(tx *sql.Tx) error {
		for _, id := range ids {
			if _, err := tx.ExecContext(ctx, `DELETE FROM contact_messages WHERE id = ?`, id); err != nil {
				return err
			}
		}
		return nil
	})
}
