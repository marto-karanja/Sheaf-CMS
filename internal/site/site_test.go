package site_test

import (
	"context"
	"errors"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/marto-karanja/sheaf-cms/internal/content"
	"github.com/marto-karanja/sheaf-cms/internal/seed"
	"github.com/marto-karanja/sheaf-cms/internal/site"
	"github.com/marto-karanja/sheaf-cms/internal/tenant"
)

func newSite(t *testing.T) *site.Store {
	t.Helper()
	_, file, _, _ := runtime.Caller(0)
	reg, err := tenant.Open(t.TempDir(), filepath.Join(filepath.Dir(file), "..", "..", "themes"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.Close() })
	st, err := reg.AddSite(context.Background(), "demo", "Demo", "article", []string{"demo.test"})
	if err != nil {
		t.Fatal(err)
	}
	if err := seed.Demo(context.Background(), st.Store); err != nil {
		t.Fatal(err)
	}
	return st.Store
}

func post(t *testing.T, s *site.Store) *site.Entry {
	t.Helper()
	e, err := s.GetEntryBySlug(context.Background(), "how-to-write-an-invoice-that-gets-paid-on-time")
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func para(id, text string) *content.Block {
	return &content.Block{ID: id, Type: "paragraph", Content: []content.Inline{{Text: text}}}
}

// firstPara returns the index of the first top-level paragraph.
func firstPara(t *testing.T, d *content.Doc) int {
	for i, b := range d.Blocks {
		if b.Type == "paragraph" {
			return i
		}
	}
	t.Fatal("no paragraph")
	return -1
}

func TestSaveDocRebaseAndClash(t *testing.T) {
	s := newSite(t)
	ctx := context.Background()
	e := post(t, s)

	// Alice and Bob both open version v.
	alice, bob := e.Doc.Clone(), e.Doc.Clone()
	alice.Blocks = append(alice.Blocks, para("b-alice", "Alice's ending."))
	i := firstPara(t, bob)
	bob.Blocks[i].Content = []content.Inline{{Text: "Bob rewrote the intro."}}

	r1, err := s.SaveDoc(ctx, e.ID, site.SaveInput{BaseVersion: e.Version, Doc: alice, Actor: "user:1"})
	if err != nil || r1.Rebased {
		t.Fatalf("alice: %v %+v", err, r1)
	}
	// Bob saves against the old version: different blocks, so it merges.
	r2, err := s.SaveDoc(ctx, e.ID, site.SaveInput{BaseVersion: e.Version, Doc: bob, Actor: "user:2"})
	if err != nil {
		t.Fatalf("bob: %v", err)
	}
	if !r2.Rebased {
		t.Fatal("bob's save was not marked as rebased")
	}
	got := r2.Entry.Doc
	if got.Blocks[len(got.Blocks)-1].ID != "b-alice" || content.InlineText(got.Blocks[firstPara(t, got)].Content) != "Bob rewrote the intro." {
		t.Fatal("merged document lost one of the edits")
	}

	// Carol also edits the intro from the original version: that clashes.
	carol := e.Doc.Clone()
	carol.Blocks[firstPara(t, carol)].Content = []content.Inline{{Text: "Carol's intro."}}
	_, err = s.SaveDoc(ctx, e.ID, site.SaveInput{BaseVersion: e.Version, Doc: carol, Actor: "user:3"})
	var ce *site.ClashError
	if !errors.As(err, &ce) || len(ce.Blocks) == 0 || ce.Current != r2.Entry.Version {
		t.Fatalf("expected a clash, got %v", err)
	}

	// Unchanged saves do not make a revision.
	r3, err := s.SaveDoc(ctx, e.ID, site.SaveInput{BaseVersion: r2.Entry.Version, Doc: r2.Entry.Doc, Actor: "user:2"})
	if err != nil || !r3.Unchanged || r3.Entry.Version != r2.Entry.Version {
		t.Fatalf("no-op save: %v %+v", err, r3)
	}

	// Restoring the original version brings the old intro back.
	if _, err := s.RestoreRevision(ctx, e.ID, e.Version, "user:1"); err != nil {
		t.Fatal(err)
	}
	back, _ := s.GetEntry(ctx, e.ID)
	if !content.SameBlocks(back.Doc, e.Doc) {
		t.Fatal("restore did not bring back the original body")
	}
}

func TestSuggestionPartialAccept(t *testing.T) {
	s := newSite(t)
	ctx := context.Background()
	e := post(t, s)
	d := e.Doc.Clone()
	d.Blocks = append(d.Blocks, para("b-one", "First suggested line."), para("b-two", "Second suggested line."))
	ops, _, err := s.SaveOps(ctx, e.ID, site.SaveInput{BaseVersion: e.Version, Doc: d})
	if err != nil {
		t.Fatal(err)
	}
	sg, err := s.Suggest(ctx, e.ID, e.Version, ops, "agent:writer", "two lines")
	if err != nil {
		t.Fatal(err)
	}
	if n := s.CountSuggestions(ctx); n != 1 {
		t.Fatalf("pending = %d", n)
	}
	cur, _ := s.GetEntry(ctx, e.ID)
	if cur.Version != e.Version {
		t.Fatal("a suggestion changed the entry")
	}
	got, err := s.DecideSuggestion(ctx, sg.ID, true, []string{"b-one"}, "user:1")
	if err != nil {
		t.Fatal(err)
	}
	var one, two bool
	got.Doc.Walk(func(b *content.Block, _ int) bool {
		one = one || b.ID == "b-one"
		two = two || b.ID == "b-two"
		return true
	})
	if !one || two {
		t.Fatalf("partial accept: b-one %v, b-two %v", one, two)
	}
	after, _ := s.GetSuggestion(ctx, sg.ID)
	if after.Status != "partial" {
		t.Fatalf("status = %s", after.Status)
	}
}

func TestCommentModeration(t *testing.T) {
	s := newSite(t)
	ctx := context.Background()
	e := post(t, s)
	add := func(name, email, body string) *site.Comment {
		t.Helper()
		c, err := s.AddComment(ctx, site.NewComment{EntryID: e.ID, AuthorName: name, Email: email, Body: body})
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	first := add("Visitor", "v@example.org", "Nice post.")
	if first.Status != "pending" {
		t.Fatalf("first comment from a new email: %s", first.Status)
	}
	threads, _, _, _ := s.CommentThreads(ctx, e.ID, 1, 0)
	if len(threads) != 0 {
		t.Fatal("pending comment listed")
	}
	if err := s.SetCommentStatus(ctx, []int64{first.ID}, "approved", "user:1"); err != nil {
		t.Fatal(err)
	}
	threads, _, _, _ = s.CommentThreads(ctx, e.ID, 1, 0)
	if len(threads) != 1 {
		t.Fatal("approved comment not listed (count cache not cleared?)")
	}
	// Once approved, the same email is trusted ...
	if c := add("Visitor", "V@example.org", "Me again."); c.Status != "approved" {
		t.Fatalf("returning commenter: %s", c.Status)
	}
	// ... unless the comment is link-heavy.
	if c := add("Visitor", "v@example.org", "http://a.example http://b.example http://c.example"); c.Status != "pending" {
		t.Fatalf("link-heavy comment: %s", c.Status)
	}
	// Replies thread under their parent.
	r, err := s.AddComment(ctx, site.NewComment{EntryID: e.ID, ParentID: first.ID, UserID: 1, AuthorName: "Editor", Body: "Thanks!"})
	if err != nil || r.Status != "approved" {
		t.Fatalf("member reply: %v %+v", err, r)
	}
	threads, total, _, _ := s.CommentThreads(ctx, e.ID, 1, 0)
	if total != 3 || len(threads[0].Replies) != 1 {
		t.Fatalf("threads: total %d, replies %d", total, len(threads[0].Replies))
	}
	// Bad input is refused.
	if _, err := s.AddComment(ctx, site.NewComment{EntryID: e.ID, AuthorName: "", Body: "x"}); err == nil {
		t.Fatal("comment without a name accepted")
	}
	// Erasure removes everything from the email.
	if n, err := s.DeleteCommentsByEmail(ctx, "v@example.org", "user:1"); err != nil || n != 3 {
		t.Fatalf("erase: %d %v", n, err)
	}
}

func TestPublishDue(t *testing.T) {
	s := newSite(t)
	ctx := context.Background()
	e := post(t, s)
	status, when := "scheduled", time.Now().Add(time.Hour).UTC()
	if _, err := s.ApplyOps(ctx, e.ID, e.Version, []content.Op{{Op: "set_meta", Meta: &content.MetaPatch{Status: &status, PublishedAt: &when}}}, "user:1", "schedule"); err != nil {
		t.Fatal(err)
	}
	if n, _ := s.PublishDue(ctx, time.Now()); n != 0 {
		t.Fatal("published early")
	}
	if n, err := s.PublishDue(ctx, time.Now().Add(2*time.Hour)); err != nil || n != 1 {
		t.Fatalf("publish due: %d %v", n, err)
	}
	if got, _ := s.GetEntry(ctx, e.ID); got.Status != "published" {
		t.Fatalf("status = %s", got.Status)
	}
}
