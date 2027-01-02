package site_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/marto-karanja/sheaf-cms/internal/site"
)

func TestContactMessages(t *testing.T) {
	s := newSite(t)
	ctx := context.Background()
	ok := site.NewContact{Name: " Ada ", Email: " ADA@Example.com ", Subject: "Other", Body: "Hello\r\nthere"}

	for name, bad := range map[string]site.NewContact{
		"no name":     {Email: "a@b.co", Body: "x"},
		"bad email":   {Name: "A", Email: "nope", Body: "x"},
		"two emails":  {Name: "A", Email: "a@b.co,c@d.co", Body: "x"},
		"no message":  {Name: "A", Email: "a@b.co"},
		"long text":   {Name: "A", Email: "a@b.co", Body: strings.Repeat("x", site.MaxContactLen+1)},
		"long header": {Name: "A", Email: "a@b.co", Body: "x", Subject: strings.Repeat("s", 121)},
	} {
		_, err := s.AddContactMessage(ctx, bad)
		var ce *site.ContactError
		if !errors.As(err, &ce) {
			t.Errorf("%s: err = %v, want a ContactError", name, err)
		}
	}

	m, err := s.AddContactMessage(ctx, ok)
	if err != nil {
		t.Fatal(err)
	}
	if m.Name != "Ada" || m.Email != "ada@example.com" || m.Body != "Hello\nthere" || m.Status != "new" {
		t.Fatalf("stored = %+v", m)
	}
	spam := ok
	spam.Spam = true
	sp, err := s.AddContactMessage(ctx, spam)
	if err != nil || sp.Status != "spam" {
		t.Fatalf("spam = %+v %v", sp, err)
	}

	list, total, err := s.ListContactMessages(ctx, "", 50, 0)
	if err != nil || total != 1 || len(list) != 1 || list[0].ID != m.ID {
		t.Fatalf("default list hides spam: %d %v %v", total, list, err)
	}
	if c := s.ContactCounts(ctx); c["new"] != 1 || c["spam"] != 1 {
		t.Errorf("counts = %v", c)
	}
	if err := s.SetContactStatus(ctx, []int64{m.ID}, "read"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetContactStatus(ctx, []int64{m.ID}, "bogus"); err == nil {
		t.Error("a bogus status was accepted")
	}
	if got, _ := s.GetContactMessage(ctx, m.ID); got.Status != "read" {
		t.Errorf("status = %s", got.Status)
	}
	if err := s.DeleteContactMessages(ctx, []int64{m.ID, sp.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetContactMessage(ctx, m.ID); !errors.Is(err, site.ErrNotFound) {
		t.Errorf("deleted message still found: %v", err)
	}
}
