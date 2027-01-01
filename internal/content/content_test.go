package content

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func sample() *Doc {
	return &Doc{Schema: 1, Blocks: []*Block{
		{ID: "h1", Type: "heading", Props: map[string]any{"level": 2}, Content: []Inline{{Text: "Intro"}}},
		{ID: "p1", Type: "paragraph", Content: []Inline{{Text: "Hello "}, {Text: "world", Marks: []string{"bold"}}}},
		{ID: "l1", Type: "list", Children: []*Block{
			{ID: "li1", Type: "list_item", Content: []Inline{{Text: "one"}}},
			{ID: "li2", Type: "list_item", Content: []Inline{{Text: "two"}}},
		}},
	}}
}

func paths(err error) []string {
	var ve *ValidationError
	if !errors.As(err, &ve) {
		return nil
	}
	var out []string
	for _, fe := range ve.Errors {
		out = append(out, fe.Path)
	}
	return out
}

func TestValidateAcceptsGoodDoc(t *testing.T) {
	if err := Validate(sample(), nil); err != nil {
		t.Fatal(err)
	}
}

func TestValidateReportsPaths(t *testing.T) {
	d := sample()
	d.Blocks[0].Props["level"] = 9
	d.Blocks[1].Content[0].Href = "javascript:alert(1)"
	d.Blocks = append(d.Blocks,
		&Block{ID: "p1", Type: "paragraph"}, // duplicate id
		&Block{ID: "x", Type: "list_item"},  // not allowed at top level
		&Block{ID: "y", Type: "nope"},       // unknown type
		&Block{ID: "z", Type: "image", Props: map[string]any{"src": "/a.png", "alt": "", "bogus": 1}},
	)
	got := strings.Join(paths(Validate(d, nil)), " ")
	for _, want := range []string{
		"blocks[0].props.level", "blocks[1].content[0].href", "blocks[3].id",
		"blocks[4].type", "blocks[5].type", "blocks[6].props.bogus",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing error at %s; got %s", want, got)
		}
	}
}

func TestValidateSectionHook(t *testing.T) {
	d := NewDoc(Section("hero", "", map[string]any{"title": 5}))
	err := Validate(d, &ValidateOptions{Section: func(kind, variant string, data map[string]any) []FieldError {
		if _, ok := data["title"].(string); !ok {
			return []FieldError{{Path: "data.title", Message: "must be a string"}}
		}
		return nil
	}})
	if got := paths(err); len(got) != 1 || got[0] != "blocks[0].props.data.title" {
		t.Fatalf("got %v", got)
	}
}

func TestApplyOps(t *testing.T) {
	d := sample()
	content := []Inline{{Text: "Hi there"}}
	ops := []Op{
		{Op: "insert_block", After: "h1", Block: &Block{Type: "paragraph", Content: []Inline{{Text: "new"}}}},
		{Op: "update_block", ID: "h1", Props: map[string]any{"level": 3}},
		{Op: "update_block", ID: "p1", Content: &content},
		{Op: "replace_text", ID: "li2", Find: "two", Replace: "deux"},
		{Op: "move_block", ID: "l1", Index: ptr(0)},
		{Op: "delete_block", ID: "li1"},
		{Op: "set_meta", Meta: &MetaPatch{Title: ptr("New title")}},
	}
	out, meta, err := Apply(d, ops)
	if err != nil {
		t.Fatal(err)
	}
	if err := Validate(out, nil); err != nil {
		t.Fatal(err)
	}
	if out.Blocks[0].ID != "l1" || len(out.Blocks[0].Children) != 1 || InlineText(out.Blocks[0].Children[0].Content) != "deux" {
		t.Errorf("move/delete/replace failed: %+v", out.Blocks[0])
	}
	if out.Blocks[1].ID != "h1" || out.Blocks[1].Props["level"] != float64(3) { // Validate normalizes to JSON numbers
		t.Errorf("update props failed: %+v", out.Blocks[1].Props)
	}
	if InlineText(out.Blocks[2].Content) != "new" || out.Blocks[2].ID == "" {
		t.Errorf("insert failed: %+v", out.Blocks[2])
	}
	if InlineText(out.Blocks[3].Content) != "Hi there" {
		t.Errorf("update content failed")
	}
	if meta == nil || *meta.Title != "New title" {
		t.Errorf("meta not returned")
	}
	if InlineText(d.Blocks[1].Content) != "Hello world" {
		t.Errorf("Apply modified its input")
	}
}

func TestApplyErrors(t *testing.T) {
	cases := map[string]Op{
		"not found":    {Op: "delete_block", ID: "missing"},
		"duplicate id": {Op: "insert_block", Block: &Block{ID: "p1", Type: "paragraph"}},
		"ambiguous":    {Op: "replace_text", ID: "p1", Find: "o"},
		"own subtree":  {Op: "move_block", ID: "l1", After: "li1"},
		"unknown op":   {Op: "explode"},
		"spans marks":  {Op: "replace_text", ID: "p1", Find: "Hello world"},
	}
	for name, op := range cases {
		_, _, err := Apply(sample(), []Op{op})
		var oe *OpError
		if !errors.As(err, &oe) || oe.Index != 0 {
			t.Errorf("%s: want OpError, got %v", name, err)
		}
	}
}

func TestRenderEscapesAndAnchors(t *testing.T) {
	d := NewDoc(
		H(2, "Same"), H(2, "Same"),
		P(T("<script>alert(1)</script>"), Link("x", "https://e.com/?a=1&b=2")),
		HTML(`<p onclick="x()">ok</p>`),
	)
	r, err := Render(d, RenderOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`id="same"`, `id="same-2"`, "&lt;script&gt;", `href="https://e.com/?a=1&amp;b=2"`, "<pre>&lt;p onclick"} {
		if !strings.Contains(r.HTML, want) {
			t.Errorf("missing %q in %s", want, r.HTML)
		}
	}
	if len(r.TOC) != 2 || r.TOC[1].Anchor != "same-2" {
		t.Errorf("toc = %+v", r.TOC)
	}
}

func TestDocJSONRoundTrip(t *testing.T) {
	d := NewDoc(Table(true, []string{"a", "b"}, []string{"1", "2"}), FAQ([2]string{"Q?", "A."}))
	if err := Validate(d, nil); err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(d)
	back, err := ParseDoc(data)
	if err != nil {
		t.Fatal(err)
	}
	if err := Validate(back, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := ParseDoc([]byte(`{"schema":1,"blocks":[],"extra":1}`)); err == nil {
		t.Error("unknown field accepted")
	}
}

func TestMarkdown(t *testing.T) {
	md := Markdown(NewDoc(H(2, "Title"), P(T("a "), Bold("b"), Link("c", "/c/")), List(true, "x", "y"),
		Table(true, []string{"h1", "h2"}, []string{"1", "2"})))
	for _, want := range []string{"## Title", "a **b**[c](/c/)", "1. x", "2. y", "| h1 | h2 |", "| --- | --- |"} {
		if !strings.Contains(md, want) {
			t.Errorf("missing %q in:\n%s", want, md)
		}
	}
}

func TestSlugify(t *testing.T) {
	for in, want := range map[string]string{
		"Hello, World!":          "hello-world",
		"  Don't stop  ":         "dont-stop",
		"Café au lait":           "café-au-lait",
		"---":                    "",
		"Premier League 2024/25": "premier-league-2024-25",
	} {
		if got := Slugify(in); got != want {
			t.Errorf("Slugify(%q) = %q, want %q", in, got, want)
		}
	}
}

func ptr[T any](v T) *T { return &v }

func TestExcerptSkipsLabelParagraphs(t *testing.T) {
	d := NewDoc(Para("Quick Answer:"), Para("To accept M-Pesa payments, register for a Paybill number."), Para("Later text."))
	if got := Excerpt(d, 200); got != "To accept M-Pesa payments, register for a Paybill number." {
		t.Fatalf("excerpt = %q", got)
	}
	// A real opening sentence that happens to end in a colon, or a long one, is kept.
	long := "Here is everything you need to know about the new rules and what they change for your business:"
	if got := Excerpt(NewDoc(Para(long), Para("x")), 300); got != long {
		t.Fatalf("long lead-in = %q", got)
	}
	// Only labels: no excerpt rather than a label.
	if got := Excerpt(NewDoc(Para("Summary:")), 200); got != "" {
		t.Fatalf("label only = %q", got)
	}
	if got := Excerpt(NewDoc(Para("Plain first paragraph."), Para("Second.")), 200); got != "Plain first paragraph." {
		t.Fatalf("plain = %q", got)
	}
}
