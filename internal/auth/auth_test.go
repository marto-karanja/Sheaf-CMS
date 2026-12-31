package auth

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/marto-karanja/sheaf-cms/internal/db"
)

func newStore(t *testing.T) *Store {
	t.Helper()
	p, err := db.Open(filepath.Join(t.TempDir(), "control.db"), 2)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { p.Close() })
	if err := db.Migrate(p, "control"); err != nil {
		t.Fatal(err)
	}
	if _, err := p.W.Exec(`INSERT INTO sites (name, created_at) VALUES ('demo', '2026-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	return New(p)
}

func TestPasswordHash(t *testing.T) {
	h, err := HashPassword("correct horse battery")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(h, "$argon2id$") {
		t.Fatalf("hash %q is not argon2id PHC", h)
	}
	if !CheckPassword(h, "correct horse battery") || CheckPassword(h, "correct horse batterY") {
		t.Fatal("password check wrong")
	}
	if _, err := HashPassword("short"); err == nil {
		t.Fatal("short password accepted")
	}
}

func TestTOTP(t *testing.T) {
	secret := NewTOTPSecret()
	now := time.Unix(1_800_000_000, 0)
	code, err := TOTPCode(secret, now)
	if err != nil || len(code) != 6 {
		t.Fatalf("code %q, %v", code, err)
	}
	if !CheckTOTP(secret, code, now) || !CheckTOTP(secret, code, now.Add(30*time.Second)) {
		t.Fatal("current or adjacent step rejected")
	}
	if CheckTOTP(secret, code, now.Add(2*time.Minute)) {
		t.Fatal("old code accepted")
	}
	// RFC 6238 test vector (SHA-1, 8 digits truncated to the last 6).
	if c, _ := TOTPCode("GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ", time.Unix(59, 0)); c != "287082" {
		t.Fatalf("RFC vector: %s", c)
	}
}

func TestLoginSessionsAndLimits(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	u, err := s.CreateUser(ctx, "Ann@Example.com", "Ann", "correct horse battery", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateUser(ctx, "ann@example.com", "Ann 2", "correct horse battery", false); err == nil {
		t.Fatal("duplicate email (other case) accepted")
	}
	if _, err := s.Authenticate(ctx, "ann@example.com", "correct horse battery", "1.1.1.1"); err != nil {
		t.Fatal(err)
	}
	tok, _, err := s.NewSession(ctx, u.ID, true, "1.1.1.1", "test")
	if err != nil {
		t.Fatal(err)
	}
	sess, got, err := s.SessionByToken(ctx, tok)
	if err != nil || got.ID != u.ID || sess.CSRF == "" {
		t.Fatalf("session lookup: %v %+v", err, got)
	}
	// A password change ends every session.
	if err := s.SetPassword(ctx, u.ID, "another good password"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.SessionByToken(ctx, tok); err == nil {
		t.Fatal("session survived a password change")
	}
	// Repeated failures lock the account for a while, even with the right password.
	for i := 0; i < 8; i++ {
		_, _ = s.Authenticate(ctx, "ann@example.com", "wrong password", "2.2.2.2")
	}
	if _, err := s.Authenticate(ctx, "ann@example.com", "another good password", "3.3.3.3"); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("after 8 failures: %v", err)
	}
	// Suspended users cannot log in.
	b, _ := s.CreateUser(ctx, "bo@example.com", "Bo", "correct horse battery", false)
	_ = s.SetUserStatus(ctx, b.ID, "suspended")
	if _, err := s.Authenticate(ctx, "bo@example.com", "correct horse battery", "4.4.4.4"); !errors.Is(err, ErrSuspended) {
		t.Fatalf("suspended login: %v", err)
	}
}

func TestRolesMembershipInvites(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	o, _ := s.CreateUser(ctx, "o@example.com", "Owner", "correct horse battery", true)
	a, _ := s.CreateUser(ctx, "a@example.com", "Author", "correct horse battery", false)
	if r, _ := s.RoleOn(ctx, o, "demo"); r != "owner" {
		t.Fatalf("owner role = %q", r)
	}
	if r, _ := s.RoleOn(ctx, a, "demo"); r != "" {
		t.Fatalf("non-member role = %q", r)
	}
	if err := s.Grant(ctx, a.ID, "demo", "superhero"); err == nil {
		t.Fatal("unknown role granted")
	}
	if err := s.Grant(ctx, a.ID, "demo", "author"); err != nil {
		t.Fatal(err)
	}
	if !RoleCan("author", CapEditOwn) || RoleCan("author", CapPublish) || !RoleCan("editor", CapPublish) || RoleCan("contributor", CapUpload) {
		t.Fatal("capability table wrong")
	}
	if !RoleNeeds2FA("editor") || RoleNeeds2FA("author") {
		t.Fatal("2FA requirement wrong")
	}
	if err := s.SetMemberStatus(ctx, a.ID, "demo", "suspended"); err != nil {
		t.Fatal(err)
	}
	if r, _ := s.RoleOn(ctx, a, "demo"); r != "" {
		t.Fatalf("suspended member role = %q", r)
	}

	tok, err := s.Invite(ctx, "new@example.com", "demo", "editor", o.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.InvitationByToken(ctx, tok+"x"); err == nil {
		t.Fatal("wrong token accepted")
	}
	u, err := s.AcceptInvitation(ctx, tok, "New Person", "correct horse battery")
	if err != nil {
		t.Fatal(err)
	}
	if r, _ := s.RoleOn(ctx, u, "demo"); r != "editor" {
		t.Fatalf("invited role = %q", r)
	}
	if _, err := s.AcceptInvitation(ctx, tok, "Again", "correct horse battery"); err == nil {
		t.Fatal("invitation accepted twice")
	}
	ids, _ := s.UsersWithCap(ctx, "demo", CapPublish)
	if len(ids) != 2 { // the owner and the new editor
		t.Fatalf("publishers = %v", ids)
	}
	if err := s.Notify(ctx, ids, o.ID, "demo", "review", "Please review", "/admin/"); err != nil {
		t.Fatal(err)
	}
	if s.UnreadCount(ctx, u.ID) != 1 || s.UnreadCount(ctx, o.ID) != 0 {
		t.Fatal("notification counts wrong (the sender is skipped)")
	}
}
