package content

import (
	"math/rand"
	"strings"
	"testing"
)

func normDoc(t *testing.T, d *Doc) string { t.Helper(); return Canonical(d) }

func roundTrip(t *testing.T, d *Doc) string {
	t.Helper()
	text := AgentText(d)
	back, err := ParseAgentText(text)
	if err != nil {
		t.Fatalf("parse failed: %v\n--- text ---\n%s", err, text)
	}
	if a, b := normDoc(t, d), normDoc(t, back); a != b {
		t.Fatalf("round trip changed the document\n--- text ---\n%s\n--- want ---\n%s\n--- got ---\n%s", text, a, b)
	}
	return text
}

func TestAgentTextRoundTrip(t *testing.T) {
	nested := List(false, "one", "two")
	nested.Children[1].Children = []*Block{List(true, "a", "b")}
	nested.Children[0].Props = map[string]any{"checked": true}
	ordered := List(true, "x", "y")
	ordered.Props["start"] = 3
	tricky := P(T("Starts plain, "), Bold("bold "), Italic("it"), T("alic_snake_case * [x] {#not} | pipe <br> \\ end "),
		Inline{Text: "both", Marks: []string{"italic", "bold"}}, Link("a link", "https://example.com/a_(b)?q=1"),
		Inline{Text: "under", Marks: []string{"underline", "sup"}}, Inline{Text: "code `x` <y>", Marks: []string{"code"}},
		Inline{Text: "linked bold", Marks: []string{"bold", "link"}, Href: "/x/"}, T("\nnext line"))
	d := NewDoc(
		H(2, "Intro: #1 pick"),
		tricky,
		Para("# not a heading"),
		Para("- not a list"),
		Para("12. not numbered"),
		Para(" leading and trailing "),
		P(),
		nested,
		ordered,
		Quote("Someone", "quoted text", "second para"),
		Callout("tip", "Note {x}", Para("inside"), List(false, "i")),
		Button("Go now [!]", "https://example.com/go"),
		Divider(),
		Image("/wp-content/uploads/2024/01/a b.jpg", "Alt [text]", "Caption", 800, 600),
		Code("go", "func main() {\n\t```\n}\n"),
		Code("", ""),
		Table(true, []string{"Head", "Er | pipe"}, []string{"---", ""}, []string{"x", "y"}),
		Table(false, []string{"a"}),
		Columns("1:2", []*Block{Para("left")}, []*Block{H(3, "right"), Para("more")}),
		Section("hero", "split", map[string]any{"title": "Hello", "items": []any{map[string]any{"q": "a"}}}, Para("body")),
		Section("list", "", nil),
		FAQ([2]string{"Q?", "A."}),
		Embed("https://www.youtube.com/watch?v=abc", "Video"),
		Embed("https://example.com/", ""),
		HTML("<div class=\"x\">raw\n```\n</div>"),
	)
	d.Blocks[1].Props = map[string]any{"align": "center"}
	text := roundTrip(t, d)
	if !strings.Contains(text, "## Intro: #1 pick {#") {
		t.Errorf("heading not in Markdown form:\n%s", text)
	}
	if err := Validate(d, nil); err != nil {
		t.Fatalf("sample is invalid: %v", err)
	}
}

func TestAgentTextRandomInline(t *testing.T) {
	rng := rand.New(rand.NewSource(7))
	pieces := []string{"a", "word", " ", "_", "*", "**", "~", "`", "[", "]", "(", ")", "{", "}", "|", "<br>", "\\", "#", "-", "1.", "\n", "é", "{#x}", "  ", "!"}
	marks := []string{"bold", "italic", "strike", "code", "underline", "highlight", "sub", "sup"}
	for iter := 0; iter < 3000; iter++ {
		var runs []Inline
		for n := 1 + rng.Intn(5); n > 0; n-- {
			var sb strings.Builder
			for k := 1 + rng.Intn(4); k > 0; k-- {
				sb.WriteString(pieces[rng.Intn(len(pieces))])
			}
			r := Inline{Text: sb.String()}
			for _, m := range marks {
				if rng.Intn(5) == 0 {
					r.Marks = append(r.Marks, m)
				}
			}
			if rng.Intn(6) == 0 {
				r.Href = "https://example.com/" + []string{"a", "b(c)", "d e", "f\\g"}[rng.Intn(4)]
			}
			runs = append(runs, r)
		}
		typ := []string{"paragraph", "heading", "list"}[rng.Intn(3)]
		var b *Block
		switch typ {
		case "paragraph":
			b = P(runs...)
		case "heading":
			b = H(2, "")
			b.Content = runs
		default:
			b = List(false, "x")
			b.Children[0].Content = runs
		}
		roundTrip(t, NewDoc(b, Table(true, []string{"h"}), &Block{ID: "t1", Type: "table", Props: map[string]any{"rows": plainJSON([][][]Inline{{runs}})}}))
	}
}

func TestAgentTextAuthoring(t *testing.T) {
	src := "# Big title\n\nIntro with **bold** and a [link](https://example.com).\nSame paragraph.\n" +
		"- first\n- second\n  1. nested\n  2. nested two\n\n" +
		"| A | B |\n|---|---|\n| 1 | 2 |\n\n" +
		":::callout {tone=warning}\nCareful.\n:::\n\n" +
		":::faq\n### Question?\n\nAnswer.\n:::\n\n" +
		"```js\nconsole.log(1)\n```\n\n" +
		"{#keep_me}\n> A quote\n"
	d, err := ParseAgentText(src)
	if err != nil {
		t.Fatal(err)
	}
	FillIDs(d)
	if err := Validate(d, nil); err != nil {
		t.Fatalf("invalid: %v", err)
	}
	var types []string
	for _, b := range d.Blocks {
		types = append(types, b.Type)
	}
	want := "heading paragraph list table callout section code quote"
	if got := strings.Join(types, " "); got != want {
		t.Fatalf("types = %s, want %s", got, want)
	}
	if got := InlineText(d.Blocks[1].Content); got != "Intro with bold and a link. Same paragraph." {
		t.Errorf("paragraph = %q", got)
	}
	if l := d.Blocks[2]; len(l.Children) != 2 || len(l.Children[1].Children) != 1 || !boolean(l.Children[1].Children[0].Props, "ordered") {
		t.Errorf("nested list not parsed: %+v", l.Children)
	}
	if d.Blocks[5].Props["kind"] != "faq" || d.Blocks[7].ID != "keep_me" {
		t.Errorf("section kind or quote id wrong: %v %s", d.Blocks[5].Props, d.Blocks[7].ID)
	}
	if !boolean(d.Blocks[3].Props, "header_row") {
		t.Error("table header row not detected")
	}
}

func TestAgentTextErrors(t *testing.T) {
	for src, want := range map[string]string{
		"para\n\n```go\nnever closed":   "line 3",
		":::callout\ntext":              "line 1",
		"text\n:::":                     "::: closes nothing",
		"{#a}\n{#b}\npara":              "two attribute lines",
		"ok {#bad id!}":                 "attributes are written",
		"ok {not attrs}":                "",
		"[x]{.blink}":                   "unknown mark",
		"para {#good}\n\n{#dangling}\n": "not followed",
	} {
		_, err := ParseAgentText(src)
		switch {
		case want == "" && err != nil:
			t.Errorf("%q: unexpected error %v", src, err)
		case want != "" && (err == nil || !strings.Contains(err.Error(), want)):
			t.Errorf("%q: error %v, want %q", src, err, want)
		}
	}
}
