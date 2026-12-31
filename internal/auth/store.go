package auth

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/mail"
	"strings"
	"sync"
	"time"

	"github.com/marto-karanja/sheaf-cms/internal/db"
)

// Errors.
var (
	ErrNotFound     = errors.New("not found")
	ErrBadLogin     = errors.New("wrong email or password")
	ErrSuspended    = errors.New("this account is suspended")
	ErrRateLimited  = errors.New("too many attempts; wait a few minutes and try again")
	ErrInviteExpire = errors.New("this invitation has expired or was already used")
)

// SessionTTL is how long a login lasts without activity.
const SessionTTL = 14 * 24 * time.Hour

// User is an account.
type User struct {
	ID          int64
	Email       string
	Name        string
	Owner       bool
	TOTPEnabled bool
	Status      string
	Digest      string
	CreatedAt   time.Time
	LastLoginAt time.Time

	totpSecret   string
	passwordHash string
}

// TOTPSecret returns the stored secret (for 2FA checks).
func (u *User) TOTPSecret() string { return u.totpSecret }

// Store is the accounts database (control.db).
type Store struct {
	db *db.Pair

	mu       sync.Mutex
	failures map[string][]time.Time // login rate limiting, by email and by IP
}

// New wraps control.db.
func New(p *db.Pair) *Store { return &Store{db: p, failures: map[string][]time.Time{}} }

const userCols = `id, email, name, password_hash, totp_secret, totp_enabled, is_owner, status, digest, created_at, COALESCE(last_login_at, '')`

func scanUser(row interface{ Scan(...any) error }) (*User, error) {
	var u User
	var created, last string
	err := row.Scan(&u.ID, &u.Email, &u.Name, &u.passwordHash, &u.totpSecret, &u.TOTPEnabled, &u.Owner, &u.Status, &u.Digest, &created, &last)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	u.CreatedAt, u.LastLoginAt = db.ParseTime(created), db.ParseTime(last)
	return &u, nil
}

// NormalizeEmail validates and lowercases an email address.
func NormalizeEmail(email string) (string, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	a, err := mail.ParseAddress(email)
	if err != nil || a.Address != email || !strings.Contains(email, "@") {
		return "", fmt.Errorf("%q is not a valid email address", email)
	}
	return email, nil
}

// CreateUser adds an account. An empty password leaves login disabled until
// one is set.
func (s *Store) CreateUser(ctx context.Context, email, name, password string, owner bool) (*User, error) {
	email, err := NormalizeEmail(email)
	if err != nil {
		return nil, err
	}
	name = strings.TrimSpace(name)
	if name == "" {
		name = email[:strings.IndexByte(email, '@')]
	}
	hash := ""
	if password != "" {
		if hash, err = HashPassword(password); err != nil {
			return nil, err
		}
	}
	res, err := s.db.W.ExecContext(ctx, `INSERT INTO users (email, name, password_hash, is_owner, created_at) VALUES (?, ?, ?, ?, ?)`,
		email, name, hash, owner, db.Now())
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return nil, fmt.Errorf("an account for %s already exists", email)
		}
		return nil, err
	}
	id, _ := res.LastInsertId()
	return s.UserByID(ctx, id)
}

// UserByID loads an account.
func (s *Store) UserByID(ctx context.Context, id int64) (*User, error) {
	return scanUser(s.db.R.QueryRowContext(ctx, `SELECT `+userCols+` FROM users WHERE id = ?`, id))
}

// UserByEmail loads an account.
func (s *Store) UserByEmail(ctx context.Context, email string) (*User, error) {
	return scanUser(s.db.R.QueryRowContext(ctx, `SELECT `+userCols+` FROM users WHERE email = ?`, strings.TrimSpace(email)))
}

// Users lists every account.
func (s *Store) Users(ctx context.Context) ([]*User, error) {
	rows, err := s.db.R.QueryContext(ctx, `SELECT `+userCols+` FROM users ORDER BY name, email`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*User
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// Names maps user IDs to display names (for revision and audit lists).
func (s *Store) Names(ctx context.Context) (map[int64]string, error) {
	rows, err := s.db.R.QueryContext(ctx, `SELECT id, name FROM users`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]string{}
	for rows.Next() {
		var id int64
		var n string
		if err := rows.Scan(&id, &n); err != nil {
			return nil, err
		}
		out[id] = n
	}
	return out, rows.Err()
}

// SetPassword changes a password and ends the user's other sessions.
func (s *Store) SetPassword(ctx context.Context, userID int64, pw string) error {
	hash, err := HashPassword(pw)
	if err != nil {
		return err
	}
	if _, err := s.db.W.ExecContext(ctx, `UPDATE users SET password_hash = ? WHERE id = ?`, hash, userID); err != nil {
		return err
	}
	_, err = s.db.W.ExecContext(ctx, `DELETE FROM sessions WHERE user_id = ?`, userID)
	return err
}

// UpdateProfile changes the display name and notification digest.
func (s *Store) UpdateProfile(ctx context.Context, userID int64, name, digest string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return fmt.Errorf("name is required")
	}
	if digest != "instant" && digest != "daily" && digest != "off" {
		return fmt.Errorf("digest must be instant, daily or off")
	}
	_, err := s.db.W.ExecContext(ctx, `UPDATE users SET name = ?, digest = ? WHERE id = ?`, name, digest, userID)
	return err
}

// SetOwner grants or removes the owner flag.
func (s *Store) SetOwner(ctx context.Context, userID int64, owner bool) error {
	_, err := s.db.W.ExecContext(ctx, `UPDATE users SET is_owner = ? WHERE id = ?`, owner, userID)
	return err
}

// SetUserStatus suspends or reactivates an account everywhere.
func (s *Store) SetUserStatus(ctx context.Context, userID int64, status string) error {
	if status != "active" && status != "suspended" {
		return fmt.Errorf("status must be active or suspended")
	}
	if _, err := s.db.W.ExecContext(ctx, `UPDATE users SET status = ? WHERE id = ?`, status, userID); err != nil {
		return err
	}
	if status == "suspended" {
		_, err := s.db.W.ExecContext(ctx, `DELETE FROM sessions WHERE user_id = ?`, userID)
		return err
	}
	return nil
}

// SetTOTP stores a TOTP secret; enabled turns 2FA on. An empty secret
// turns it off (reset).
func (s *Store) SetTOTP(ctx context.Context, userID int64, secret string, enabled bool) error {
	_, err := s.db.W.ExecContext(ctx, `UPDATE users SET totp_secret = ?, totp_enabled = ? WHERE id = ?`, secret, enabled && secret != "", userID)
	return err
}

// rate limiting: 8 failures per key in 15 minutes.
const (
	maxFailures   = 8
	failureWindow = 15 * time.Minute
)

func (s *Store) limited(keys ...string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	cut := time.Now().Add(-failureWindow)
	for _, k := range keys {
		list := s.failures[k]
		n := 0
		for _, t := range list {
			if t.After(cut) {
				list[n] = t
				n++
			}
		}
		s.failures[k] = list[:n]
		if n >= maxFailures {
			return true
		}
	}
	return false
}

func (s *Store) fail(keys ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, k := range keys {
		s.failures[k] = append(s.failures[k], time.Now())
	}
	if len(s.failures) > 10000 { // bound memory under a spray attack
		s.failures = map[string][]time.Time{}
	}
}

// CheckLimit reports ErrRateLimited for a key (e.g. "totp:<user>").
func (s *Store) CheckLimit(key string) error {
	if s.limited(key) {
		return ErrRateLimited
	}
	return nil
}

// Fail records a failed attempt for a key.
func (s *Store) Fail(key string) { s.fail(key) }

// Authenticate checks an email and password, rate limited per email and IP.
func (s *Store) Authenticate(ctx context.Context, email, password, ip string) (*User, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	keys := []string{"email:" + email, "ip:" + ip}
	if s.limited(keys...) {
		return nil, ErrRateLimited
	}
	u, err := s.UserByEmail(ctx, email)
	if errors.Is(err, ErrNotFound) {
		CheckPassword(dummyHash, password)
		s.fail(keys...)
		return nil, ErrBadLogin
	}
	if err != nil {
		return nil, err
	}
	if u.passwordHash == "" || !CheckPassword(u.passwordHash, password) {
		s.fail(keys...)
		return nil, ErrBadLogin
	}
	if u.Status != "active" {
		return nil, ErrSuspended
	}
	_, _ = s.db.W.ExecContext(ctx, `UPDATE users SET last_login_at = ? WHERE id = ?`, db.Now(), u.ID)
	return u, nil
}

// Session is a login.
type Session struct {
	IDHash    string
	UserID    int64
	CSRF      string
	MFAOK     bool
	ExpiresAt time.Time
	SeenAt    time.Time
}

// NewSession starts a session and returns the cookie value.
func (s *Store) NewSession(ctx context.Context, userID int64, mfaOK bool, ip, ua string) (string, *Session, error) {
	tok := RandomToken(32)
	now := time.Now().UTC()
	sess := &Session{IDHash: HashToken(tok), UserID: userID, CSRF: RandomToken(24), MFAOK: mfaOK, ExpiresAt: now.Add(SessionTTL), SeenAt: now}
	if len(ua) > 300 {
		ua = ua[:300]
	}
	_, err := s.db.W.ExecContext(ctx, `INSERT INTO sessions (id_hash, user_id, csrf, mfa_ok, ip, user_agent, created_at, seen_at, expires_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`, sess.IDHash, userID, sess.CSRF, mfaOK, ip, ua, db.FormatTime(now), db.FormatTime(now), db.FormatTime(sess.ExpiresAt))
	if err != nil {
		return "", nil, err
	}
	// Opportunistic cleanup of expired sessions.
	_, _ = s.db.W.ExecContext(ctx, `DELETE FROM sessions WHERE expires_at < ?`, db.Now())
	return tok, sess, nil
}

// SessionByToken resolves a cookie value. Sessions slide: activity extends
// them (at most once an hour, to keep writes rare).
func (s *Store) SessionByToken(ctx context.Context, tok string) (*Session, *User, error) {
	if tok == "" {
		return nil, nil, ErrNotFound
	}
	var sess Session
	var exp, seen string
	err := s.db.R.QueryRowContext(ctx, `SELECT id_hash, user_id, csrf, mfa_ok, expires_at, seen_at FROM sessions WHERE id_hash = ?`, HashToken(tok)).
		Scan(&sess.IDHash, &sess.UserID, &sess.CSRF, &sess.MFAOK, &exp, &seen)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, ErrNotFound
	}
	if err != nil {
		return nil, nil, err
	}
	sess.ExpiresAt, sess.SeenAt = db.ParseTime(exp), db.ParseTime(seen)
	now := time.Now()
	if now.After(sess.ExpiresAt) {
		return nil, nil, ErrNotFound
	}
	u, err := s.UserByID(ctx, sess.UserID)
	if err != nil {
		return nil, nil, err
	}
	if u.Status != "active" {
		return nil, nil, ErrSuspended
	}
	if now.Sub(sess.SeenAt) > time.Hour {
		sess.ExpiresAt = now.Add(SessionTTL)
		_, _ = s.db.W.ExecContext(ctx, `UPDATE sessions SET seen_at = ?, expires_at = ? WHERE id_hash = ?`,
			db.FormatTime(now), db.FormatTime(sess.ExpiresAt), sess.IDHash)
	}
	return &sess, u, nil
}

// SetSessionMFA marks a session as having passed the TOTP check.
func (s *Store) SetSessionMFA(ctx context.Context, idHash string) error {
	_, err := s.db.W.ExecContext(ctx, `UPDATE sessions SET mfa_ok = 1 WHERE id_hash = ?`, idHash)
	return err
}

// EndSession logs out.
func (s *Store) EndSession(ctx context.Context, idHash string) error {
	_, err := s.db.W.ExecContext(ctx, `DELETE FROM sessions WHERE id_hash = ?`, idHash)
	return err
}

// Member is a person's role on one site.
type Member struct {
	User   *User
	Site   string
	Role   string
	Status string
}

// Grant gives a user a role on a site (replacing any earlier role).
func (s *Store) Grant(ctx context.Context, userID int64, site, role string) error {
	if !ValidRole(role) {
		return fmt.Errorf("unknown role %q (use %s)", role, strings.Join(Roles, ", "))
	}
	_, err := s.db.W.ExecContext(ctx, `INSERT INTO site_members (user_id, site, role, created_at) VALUES (?, ?, ?, ?)
		ON CONFLICT(user_id, site) DO UPDATE SET role = excluded.role`, userID, site, role, db.Now())
	if err != nil && strings.Contains(err.Error(), "FOREIGN KEY") {
		return fmt.Errorf("unknown site %q", site)
	}
	return err
}

// Revoke removes a user from a site. Their content stays.
func (s *Store) Revoke(ctx context.Context, userID int64, site string) error {
	_, err := s.db.W.ExecContext(ctx, `DELETE FROM site_members WHERE user_id = ? AND site = ?`, userID, site)
	return err
}

// SetMemberStatus suspends or reactivates a member on one site.
func (s *Store) SetMemberStatus(ctx context.Context, userID int64, site, status string) error {
	if status != "active" && status != "suspended" {
		return fmt.Errorf("status must be active or suspended")
	}
	_, err := s.db.W.ExecContext(ctx, `UPDATE site_members SET status = ? WHERE user_id = ? AND site = ?`, status, userID, site)
	return err
}

// Members lists a site's members, highest role first.
func (s *Store) Members(ctx context.Context, site string) ([]Member, error) {
	rows, err := s.db.R.QueryContext(ctx, `SELECT m.role, m.status, `+prefixedUserCols+` FROM site_members m JOIN users u ON u.id = m.user_id WHERE m.site = ?`, site)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Member
	for rows.Next() {
		m := Member{Site: site}
		var u User
		var created, last string
		if err := rows.Scan(&m.Role, &m.Status, &u.ID, &u.Email, &u.Name, &u.passwordHash, &u.totpSecret, &u.TOTPEnabled, &u.Owner, &u.Status, &u.Digest, &created, &last); err != nil {
			return nil, err
		}
		u.CreatedAt, u.LastLoginAt = db.ParseTime(created), db.ParseTime(last)
		m.User = &u
		out = append(out, m)
	}
	sortMembers(out)
	return out, rows.Err()
}

var prefixedUserCols = `u.id, u.email, u.name, u.password_hash, u.totp_secret, u.totp_enabled, u.is_owner, u.status, u.digest, u.created_at, COALESCE(u.last_login_at, '')`

func sortMembers(m []Member) {
	for i := 1; i < len(m); i++ {
		for j := i; j > 0; j-- {
			a, b := m[j-1], m[j]
			if RoleRank(a.Role) > RoleRank(b.Role) || (a.Role == b.Role && a.User.Name <= b.User.Name) {
				break
			}
			m[j-1], m[j] = b, a
		}
	}
}

// Memberships maps site name to role for a user. Suspended memberships are
// left out.
func (s *Store) Memberships(ctx context.Context, userID int64) (map[string]string, error) {
	rows, err := s.db.R.QueryContext(ctx, `SELECT site, role FROM site_members WHERE user_id = ? AND status = 'active'`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var site, role string
		if err := rows.Scan(&site, &role); err != nil {
			return nil, err
		}
		out[site] = role
	}
	return out, rows.Err()
}

// RoleOn returns a user's effective role on a site ("owner" for owners, ""
// for none).
func (s *Store) RoleOn(ctx context.Context, u *User, site string) (string, error) {
	if u.Owner {
		return "owner", nil
	}
	var role string
	err := s.db.R.QueryRowContext(ctx, `SELECT role FROM site_members WHERE user_id = ? AND site = ? AND status = 'active'`, u.ID, site).Scan(&role)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return role, err
}

// UsersWithCap lists active members of a site (and owners) whose role has a
// capability. Used to notify reviewers and moderators.
func (s *Store) UsersWithCap(ctx context.Context, site string, c Cap) ([]int64, error) {
	rows, err := s.db.R.QueryContext(ctx, `SELECT u.id, COALESCE(m.role, ''), u.is_owner FROM users u
		LEFT JOIN site_members m ON m.user_id = u.id AND m.site = ? AND m.status = 'active'
		WHERE u.status = 'active' AND (u.is_owner = 1 OR m.role IS NOT NULL)`, site)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		var role string
		var owner bool
		if err := rows.Scan(&id, &role, &owner); err != nil {
			return nil, err
		}
		if owner {
			role = "owner"
		}
		if RoleCan(role, c) {
			out = append(out, id)
		}
	}
	return out, rows.Err()
}

// Invitation is a pending invite.
type Invitation struct {
	Email     string
	Site      string
	Role      string
	InvitedBy int64
	CreatedAt time.Time
	ExpiresAt time.Time
	tokenHash string
}

// Invite creates an invitation valid for 7 days and returns its token. The
// caller builds the accept link (and emails it once mail is configured).
func (s *Store) Invite(ctx context.Context, email, site, role string, by int64) (string, error) {
	email, err := NormalizeEmail(email)
	if err != nil {
		return "", err
	}
	if !ValidRole(role) {
		return "", fmt.Errorf("unknown role %q", role)
	}
	tok := RandomToken(24)
	now := time.Now().UTC()
	_, err = s.db.W.ExecContext(ctx, `INSERT INTO invitations (token_hash, email, site, role, invited_by, created_at, expires_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		HashToken(tok), email, site, role, by, db.FormatTime(now), db.FormatTime(now.Add(7*24*time.Hour)))
	return tok, err
}

// Invitations lists a site's open invitations.
func (s *Store) Invitations(ctx context.Context, site string) ([]Invitation, error) {
	rows, err := s.db.R.QueryContext(ctx, `SELECT token_hash, email, site, role, invited_by, created_at, expires_at FROM invitations
		WHERE site = ? AND accepted_at IS NULL AND expires_at > ? ORDER BY created_at DESC`, site, db.Now())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Invitation
	for rows.Next() {
		var in Invitation
		var c, e string
		if err := rows.Scan(&in.tokenHash, &in.Email, &in.Site, &in.Role, &in.InvitedBy, &c, &e); err != nil {
			return nil, err
		}
		in.CreatedAt, in.ExpiresAt = db.ParseTime(c), db.ParseTime(e)
		out = append(out, in)
	}
	return out, rows.Err()
}

// CancelInvitation deletes open invitations for an email on a site.
func (s *Store) CancelInvitation(ctx context.Context, site, email string) error {
	_, err := s.db.W.ExecContext(ctx, `DELETE FROM invitations WHERE site = ? AND email = ? AND accepted_at IS NULL`, site, email)
	return err
}

// InvitationByToken loads an open invitation.
func (s *Store) InvitationByToken(ctx context.Context, tok string) (*Invitation, error) {
	var in Invitation
	var c, e string
	err := s.db.R.QueryRowContext(ctx, `SELECT token_hash, email, site, role, invited_by, created_at, expires_at FROM invitations
		WHERE token_hash = ? AND accepted_at IS NULL`, HashToken(tok)).Scan(&in.tokenHash, &in.Email, &in.Site, &in.Role, &in.InvitedBy, &c, &e)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrInviteExpire
	}
	if err != nil {
		return nil, err
	}
	in.CreatedAt, in.ExpiresAt = db.ParseTime(c), db.ParseTime(e)
	if time.Now().After(in.ExpiresAt) {
		return nil, ErrInviteExpire
	}
	return &in, nil
}

// AcceptInvitation grants the invited role, creating the account when the
// email has none (name and password are then required).
func (s *Store) AcceptInvitation(ctx context.Context, tok, name, password string) (*User, error) {
	in, err := s.InvitationByToken(ctx, tok)
	if err != nil {
		return nil, err
	}
	u, err := s.UserByEmail(ctx, in.Email)
	if errors.Is(err, ErrNotFound) {
		if password == "" {
			return nil, fmt.Errorf("choose a password")
		}
		u, err = s.CreateUser(ctx, in.Email, name, password, false)
	}
	if err != nil {
		return nil, err
	}
	if err := s.Grant(ctx, u.ID, in.Site, in.Role); err != nil {
		return nil, err
	}
	_, err = s.db.W.ExecContext(ctx, `UPDATE invitations SET accepted_at = ? WHERE token_hash = ?`, db.Now(), in.tokenHash)
	return u, err
}

// Notification is an in-admin inbox item.
type Notification struct {
	ID        int64
	Site      string
	Kind      string
	Title     string
	Link      string
	Read      bool
	CreatedAt time.Time
}

// Notify sends an inbox item to each user (skipping skip, the actor).
func (s *Store) Notify(ctx context.Context, users []int64, skip int64, site, kind, title, link string) error {
	seen := map[int64]bool{}
	for _, id := range users {
		if id == skip || id == 0 || seen[id] {
			continue
		}
		seen[id] = true
		if _, err := s.db.W.ExecContext(ctx, `INSERT INTO notifications (user_id, site, kind, title, link, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
			id, site, kind, title, link, db.Now()); err != nil {
			return err
		}
	}
	return nil
}

// Notifications lists a user's newest notifications.
func (s *Store) Notifications(ctx context.Context, userID int64, limit int) ([]Notification, error) {
	rows, err := s.db.R.QueryContext(ctx, `SELECT id, site, kind, title, link, read_at IS NOT NULL, created_at FROM notifications
		WHERE user_id = ? ORDER BY id DESC LIMIT ?`, userID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Notification
	for rows.Next() {
		var n Notification
		var at string
		if err := rows.Scan(&n.ID, &n.Site, &n.Kind, &n.Title, &n.Link, &n.Read, &at); err != nil {
			return nil, err
		}
		n.CreatedAt = db.ParseTime(at)
		out = append(out, n)
	}
	return out, rows.Err()
}

// UnreadCount counts unread notifications.
func (s *Store) UnreadCount(ctx context.Context, userID int64) int {
	var n int
	_ = s.db.R.QueryRowContext(ctx, `SELECT COUNT(*) FROM notifications WHERE user_id = ? AND read_at IS NULL`, userID).Scan(&n)
	return n
}

// MarkRead marks one (id > 0) or all notifications read.
func (s *Store) MarkRead(ctx context.Context, userID, id int64) error {
	q := `UPDATE notifications SET read_at = ? WHERE user_id = ? AND read_at IS NULL`
	args := []any{db.Now(), userID}
	if id > 0 {
		q += ` AND id = ?`
		args = append(args, id)
	}
	_, err := s.db.W.ExecContext(ctx, q, args...)
	return err
}
