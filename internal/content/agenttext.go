package content

import (
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// AgentTextHelp describes the agent text format. It is returned by the
// get_schema tool so agents can read and write it.
const AgentTextHelp = `Agent text is Markdown with block ids. Blocks are separated by blank lines.
A block's attributes go in {#id key=value ...} at the end of its line, or on a line of their own
just before it (lists, quotes, tables). Ids are optional when writing: new blocks get one.
Values are bare words, numbers, true/false, or JSON ("quoted strings", {"objects"}, [arrays]).

  ## Heading {#b_x anchor=faq}       heading; the number of # is the level (the title is the h1)
  Paragraph text. {#b_y align=center}
  - item {#b_z}                       bulleted list; "1. " numbered; "- [x] " checked item
      - nested item                   nested lists are indented under their item
  > quoted text                       quote
  ![alt text](/wp-content/uploads/a.jpg) {#b_i caption="..." width=800 height=600}
  ` + "```go {#b_c}" + `                         code (fence with an optional language)
  ` + "```=html {#b_h}" + `                      raw HTML block
  --- {#b_d}                          divider
  ::button[Label](https://example.com) {#b_b variant=primary}
  ::embed[Title](https://www.youtube.com/watch?v=...) {#b_e}
  | a | b |                           table; a | --- | row after the first marks a header row
  :::callout {#b_k tone=tip title="Note"}  ... :::     callout (also :::columns, :::column)
  :::hero {#b_s variant=split data={"title":"..."}} ... :::   any other name is a theme section

Inline: **bold** _italic_ ~~strike~~ ` + "`code`" + ` [text](href) [text]{.underline .highlight .sub .sup}
<br> is a line break. Put a backslash before a character to use it literally (\* \_ \[ \{ \|).`

// AgentText encodes a document in the agent text format. ParseAgentText
// reverses it: the round trip keeps every block, id, prop and mark.
func AgentText(d *Doc) string {
	var sb strings.Builder
	encBlocks(&sb, d.Blocks)
	return strings.TrimRight(sb.String(), "\n") + "\n"
}

func encBlocks(sb *strings.Builder, list []*Block) {
	first := true
	for _, b := range list {
		if b == nil {
			continue
		}
		if !first {
			sb.WriteString("\n")
		}
		first = false
		encBlock(sb, b)
	}
}

// containerNames are block types written as ::: directives.
var containerNames = map[string]bool{"callout": true, "columns": true, "column": true, "section": true}

func encBlock(sb *strings.Builder, b *Block) {
	p := b.Props
	switch b.Type {
	case "paragraph":
		t := encInline(b.Content)
		if t == "" {
			t = emptyParagraph
		} else {
			t = escLineStart(t)
		}
		sb.WriteString(t + attrSuffix(b, nil) + "\n")
	case "heading":
		lvl := clamp(num(p, "level", 2), 1, 6)
		t := encInline(b.Content)
		sb.WriteString(strings.Repeat("#", lvl) + " " + t + attrSuffix(b, map[string]any{"level": lvl}) + "\n")
	case "list":
		if len(b.Children) == 0 {
			encContainer(sb, b, "list", nil)
			return
		}
		ordered := boolean(p, "ordered")
		implied := map[string]any{}
		start := 1
		if ordered {
			implied["ordered"] = true
			if _, ok := p["start"]; ok {
				start = num(p, "start", 1)
				if start != 1 {
					implied["start"] = start
				}
			}
		}
		sb.WriteString(attrLine(b, implied))
		for i, it := range b.Children {
			if it == nil {
				continue
			}
			marker := "- "
			if ordered {
				marker = strconv.Itoa(start+i) + ". "
			}
			itImplied := map[string]any{}
			if c, ok := it.Props["checked"].(bool); ok {
				itImplied["checked"] = c
				if c {
					marker += "[x] "
				} else {
					marker += "[ ] "
				}
			}
			sb.WriteString(marker + encInline(it.Content) + attrSuffix(it, itImplied) + "\n")
			if len(it.Children) > 0 {
				var sub strings.Builder
				encBlocks(&sub, it.Children)
				for _, l := range strings.Split(strings.TrimRight(sub.String(), "\n"), "\n") {
					if l == "" {
						sb.WriteString("\n")
					} else {
						sb.WriteString("    " + l + "\n")
					}
				}
			}
		}
	case "quote":
		if len(b.Children) == 0 {
			encContainer(sb, b, "quote", nil)
			return
		}
		sb.WriteString(attrLine(b, nil))
		var sub strings.Builder
		encBlocks(&sub, b.Children)
		for _, l := range strings.Split(strings.TrimRight(sub.String(), "\n"), "\n") {
			if l == "" {
				sb.WriteString(">\n")
			} else {
				sb.WriteString("> " + l + "\n")
			}
		}
	case "image":
		sb.WriteString("![" + escAgentText(str(p, "alt")) + "](" + escDest(str(p, "src")) + ")" +
			attrSuffix(b, map[string]any{"alt": str(p, "alt"), "src": str(p, "src")}) + "\n")
	case "code", "html":
		body := InlineText(b.Content)
		info := str(p, "language")
		implied := map[string]any{}
		if info != "" {
			implied["language"] = info
		}
		if b.Type == "html" {
			body, info = str(p, "html"), "=html"
			implied = map[string]any{"html": body}
		}
		fence := "```"
		for strings.Contains(body, fence) {
			fence += "`"
		}
		sb.WriteString(fence + info + attrSuffix(b, implied) + "\n" + body + "\n" + fence + "\n")
	case "divider":
		sb.WriteString("---" + attrSuffix(b, nil) + "\n")
	case "button":
		sb.WriteString("::button[" + escAgentText(str(p, "label")) + "](" + escDest(str(p, "href")) + ")" +
			attrSuffix(b, map[string]any{"label": str(p, "label"), "href": str(p, "href")}) + "\n")
	case "embed":
		implied := map[string]any{"url": str(p, "url")}
		if t := str(p, "title"); t != "" {
			implied["title"] = t
		}
		sb.WriteString("::embed[" + escAgentText(str(p, "title")) + "](" + escDest(str(p, "url")) + ")" + attrSuffix(b, implied) + "\n")
	case "table":
		rows := decodeRows(p["rows"])
		if len(rows) == 0 {
			encContainer(sb, b, "table", nil)
			return
		}
		header := boolean(p, "header_row")
		implied := map[string]any{"rows": p["rows"]}
		if header {
			implied["header_row"] = true
		}
		sb.WriteString(attrLine(b, implied))
		for i, row := range rows {
			var line strings.Builder
			line.WriteString("|")
			for _, c := range row {
				ec := encInline(c)
				if sepCell.MatchString(ec) {
					ec = `\` + ec // a cell that reads "---" is not a header rule
				}
				line.WriteString(" " + ec + " |")
			}
			sb.WriteString(line.String() + "\n")
			if i == 0 && header {
				seps := make([]string, max(1, len(row)))
				for j := range seps {
					seps[j] = " --- |"
				}
				sb.WriteString("|" + strings.Join(seps, "") + "\n")
			}
		}
	case "section":
		kind := str(p, "kind")
		if kindPattern.MatchString(kind) && specs[kind] == nil && !containerNames[kind] {
			encContainer(sb, b, kind, map[string]any{"kind": kind})
		} else {
			encContainer(sb, b, "section", nil)
		}
	default:
		encContainer(sb, b, b.Type, nil)
	}
}

var kindPattern = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)

func encContainer(sb *strings.Builder, b *Block, name string, implied map[string]any) {
	sb.WriteString(":::" + name + attrSuffix(b, implied) + "\n")
	if len(b.Children) > 0 {
		encBlocks(sb, b.Children)
	}
	sb.WriteString(":::\n")
}

// attrSuffix is " {#id k=v}" for the props the syntax does not already say.
func attrSuffix(b *Block, implied map[string]any) string {
	a := encAttrs(b, implied)
	if a == "" {
		return ""
	}
	return " " + a
}

func attrLine(b *Block, implied map[string]any) string {
	a := encAttrs(b, implied)
	if a == "" {
		return ""
	}
	return a + "\n"
}

func encAttrs(b *Block, implied map[string]any) string {
	var parts []string
	if b.ID != "" {
		parts = append(parts, "#"+b.ID)
	}
	keys := make([]string, 0, len(b.Props))
	for k := range b.Props {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		v := b.Props[k]
		if iv, ok := implied[k]; ok && jsonEqual(iv, v) {
			continue
		}
		if !attrKey.MatchString(k) {
			continue // cannot be written; validation rejects such keys anyway
		}
		parts = append(parts, k+"="+encValue(v))
	}
	if len(parts) == 0 {
		return ""
	}
	return "{" + strings.Join(parts, " ") + "}"
}

var (
	attrKey  = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_-]*$`)
	bareWord = regexp.MustCompile(`^[A-Za-z0-9_.:/%+@-]+$`)
)

func encValue(v any) string {
	if s, ok := v.(string); ok && bareWord.MatchString(s) {
		var probe any
		if json.Unmarshal([]byte(s), &probe) != nil { // "12" or "true" must stay quoted
			return s
		}
	}
	data, _ := json.Marshal(v)
	return string(data)
}

// ---------- inline encoding ----------

var textEscaper = strings.NewReplacer(`\`, `\\`, "*", `\*`, "_", `\_`, "~", `\~`, "`", "\\`", "[", `\[`, "]", `\]`,
	"{", `\{`, "}", `\}`, "<", `\<`, "|", `\|`, "\n", "<br>")

func escAgentText(s string) string { return textEscaper.Replace(s) }

var codeEscaper = strings.NewReplacer(`\`, `\\`, "`", "\\`", "<", `\<`, "\n", "<br>")

var destEscaper = strings.NewReplacer(`\`, `\\`, "(", `\(`, ")", `\)`, " ", `\ `)

// emptyParagraph stands for a paragraph with no text ("<" is always escaped
// in text, so it cannot be confused with content).
const emptyParagraph = "<p>"

func escDest(s string) string { return destEscaper.Replace(s) }

// escLineStart protects paragraph text that would otherwise start a block.
func escLineStart(t string) string {
	if t == "" {
		return t
	}
	switch t[0] {
	case '#', '-', '+', '>', '!', ':', '=', ' ':
		return `\` + t
	}
	i := 0
	for i < len(t) && t[i] >= '0' && t[i] <= '9' {
		i++
	}
	if i > 0 && i < len(t) && t[i] == '.' {
		return t[:i] + `\` + t[i:]
	}
	return t
}

var simpleMarks = map[string]bool{"bold": true, "italic": true, "strike": true, "code": true}

func encInline(runs []Inline) string {
	var sb strings.Builder
	for _, r := range mergeRuns(runs) {
		var t string
		if contains(r.Marks, "code") {
			t = "`" + codeEscaper.Replace(r.Text) + "`"
		} else {
			t = escAgentText(r.Text)
		}
		var generic []string
		for _, m := range Marks {
			if contains(r.Marks, m) && !simpleMarks[m] {
				generic = append(generic, m)
			}
		}
		bracket := r.Href != "" || len(generic) > 0
		italic := contains(r.Marks, "italic")
		bold := contains(r.Marks, "bold")
		// "_" cannot open emphasis before a space or right after a letter or
		// digit; use the bracket form there.
		if italic && (strings.HasPrefix(r.Text, " ") || (!bold && !bracket && sb.Len() > 0 && isAlnum(sb.String()[sb.Len()-1]))) {
			generic = append([]string{"italic"}, generic...)
			italic, bracket = false, true
		}
		if contains(r.Marks, "strike") {
			t = "~~" + t + "~~"
		}
		if italic {
			t = "_" + t + "_"
		}
		if bold {
			t = "**" + t + "**"
		}
		if bracket {
			t = "[" + t + "]"
			if r.Href != "" {
				t += "(" + escDest(r.Href) + ")"
			}
			if len(generic) > 0 {
				t += "{." + strings.Join(generic, " .") + "}"
			}
		}
		sb.WriteString(t)
	}
	out := sb.String()
	// Keep edge spaces, which a line would otherwise lose.
	if strings.HasPrefix(out, " ") {
		out = `\` + out
	}
	if strings.HasSuffix(out, " ") && trailingBackslashes(out[:len(out)-1])%2 == 0 {
		out = out[:len(out)-1] + `\ `
	}
	return out
}

// mergeRuns drops empty runs, orders marks canonically and joins neighbours
// with the same formatting.
func mergeRuns(runs []Inline) []Inline {
	var out []Inline
	for _, r := range runs {
		if r.Text == "" {
			continue
		}
		r.Marks = canonMarks(r.Marks)
		if n := len(out); n > 0 && out[n-1].Href == r.Href && strings.Join(out[n-1].Marks, ",") == strings.Join(r.Marks, ",") {
			out[n-1].Text += r.Text
			continue
		}
		out = append(out, r)
	}
	return out
}

func canonMarks(marks []string) []string {
	var out []string
	for _, m := range Marks {
		if contains(marks, m) {
			out = append(out, m)
		}
	}
	return out
}

// NormalizeInline is mergeRuns for callers outside the package.
func NormalizeInline(runs []Inline) []Inline { return mergeRuns(runs) }

// Canonical is the document in the form the agent text keeps (merged runs,
// canonical mark order, code as one run, plain JSON props), as JSON. Two
// documents with the same canonical form render the same.
func Canonical(d *Doc) string {
	c := d.Clone()
	c.Walk(func(b *Block, _ int) bool {
		b.Content = mergeRuns(b.Content)
		if b.Type == "code" && len(b.Content) > 0 {
			b.Content = []Inline{{Text: InlineText(b.Content)}}
		}
		if b.Type == "table" {
			if rows := decodeRows(b.Props["rows"]); rows != nil {
				for i := range rows {
					for j := range rows[i] {
						if rows[i][j] = mergeRuns(rows[i][j]); rows[i][j] == nil {
							rows[i][j] = []Inline{}
						}
					}
				}
				b.Props["rows"] = plainJSON(rows)
			}
		}
		if len(b.Props) == 0 {
			b.Props = nil
		} else if m, ok := plainJSON(b.Props).(map[string]any); ok {
			b.Props = m
		}
		return true
	})
	data, _ := json.Marshal(c)
	return string(data)
}

func isAlnum(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c >= 0x80
}

// ---------- parsing ----------

// TextError is a parse error with a line number.
type TextError struct {
	Line int
	Msg  string
}

func (e *TextError) Error() string { return fmt.Sprintf("line %d: %s", e.Line, e.Msg) }

type pline struct {
	n int
	s string
}

// ParseAgentText decodes the agent text format. Blocks written without an
// id get none; call FillIDs before storing.
func ParseAgentText(src string) (*Doc, error) {
	src = strings.ReplaceAll(src, "\r\n", "\n")
	raw := strings.Split(src, "\n")
	lines := make([]pline, len(raw))
	for i, s := range raw {
		lines[i] = pline{i + 1, s}
	}
	blocks, err := parseBlocks(lines)
	if err != nil {
		return nil, err
	}
	if blocks == nil {
		blocks = []*Block{}
	}
	return &Doc{Schema: SchemaVersion, Blocks: blocks}, nil
}

// FillIDs gives every block without an id a new unique one.
func FillIDs(d *Doc) {
	ids := d.IDs()
	d.Walk(func(b *Block, _ int) bool {
		if b.ID == "" {
			for {
				b.ID = NewID()
				if !ids[b.ID] {
					break
				}
			}
			ids[b.ID] = true
		}
		return true
	})
}

var (
	headingRe = regexp.MustCompile(`^(#{1,6})(?:[ \t]+(.*))?$`)
	orderedRe = regexp.MustCompile(`^(\d{1,9})\.(?:[ \t]+|$)`)
	sepCell   = regexp.MustCompile(`^:?-+:?$`)
)

type attrSet struct {
	id    string
	props map[string]any
	line  int
}

func blank(s string) bool { return strings.TrimSpace(s) == "" }

func parseBlocks(lines []pline) ([]*Block, error) {
	var out []*Block
	var pending *attrSet
	for i := 0; i < len(lines); {
		l := lines[i]
		t := strings.TrimRight(l.s, " \t")
		if blank(t) {
			i++
			continue
		}
		if strings.HasPrefix(strings.TrimSpace(t), "{") {
			if a, ok, err := attrOnly(strings.TrimSpace(t), l.n); err != nil {
				return nil, err
			} else if ok {
				if pending != nil {
					return nil, &TextError{l.n, "two attribute lines in a row"}
				}
				pending = a
				i++
				continue
			}
		}
		var b *Block
		next := i + 1
		var err error
		switch {
		case strings.HasPrefix(t, "```"):
			b, next, err = parseFence(lines, i)
		case t == ":::":
			return nil, &TextError{l.n, "::: closes nothing"}
		case strings.HasPrefix(t, ":::"):
			b, next, err = parseContainer(lines, i)
		case strings.HasPrefix(t, "::button[") || strings.HasPrefix(t, "::embed["):
			b, err = parseLeaf(t, l.n)
		case headingRe.MatchString(t):
			b, err = parseHeading(t, l.n)
		case isDivider(t):
			b = &Block{Type: "divider"}
			_, a, aerr := splitAttrs(strings.TrimLeft(t, "-"), l.n)
			if aerr != nil {
				return nil, aerr
			}
			applyAttrs(b, a)
		case strings.HasPrefix(t, ">"):
			b, next, err = parseQuote(lines, i)
		case listMarker(t) != nil:
			b, next, err = parseList(lines, i)
		case strings.HasPrefix(t, "|"):
			b, next, err = parseTable(lines, i)
		default:
			if strings.HasPrefix(t, "![") {
				if b, err = parseImage(t, l.n); err != nil {
					return nil, err
				}
			}
			if b == nil {
				b, next, err = parseParagraph(lines, i)
			}
		}
		if err != nil {
			return nil, err
		}
		if pending != nil {
			if pending.id != "" && b.ID != "" && pending.id != b.ID {
				return nil, &TextError{pending.line, fmt.Sprintf("block has two ids (%s and %s)", pending.id, b.ID)}
			}
			applyAttrs(b, pending)
			pending = nil
		}
		out = append(out, b)
		i = next
	}
	if pending != nil {
		return nil, &TextError{pending.line, "attribute line is not followed by a block"}
	}
	return out, nil
}

func isDivider(t string) bool {
	if !strings.HasPrefix(t, "---") {
		return false
	}
	rest := strings.TrimSpace(strings.TrimLeft(t, "-"))
	return rest == "" || strings.HasPrefix(rest, "{")
}

type marker struct {
	ordered bool
	start   int
	size    int
}

func listMarker(t string) *marker {
	if t == "-" || t == "*" || t == "+" {
		return &marker{size: len(t)}
	}
	if len(t) >= 2 && (t[0] == '-' || t[0] == '*' || t[0] == '+') && (t[1] == ' ' || t[1] == '\t') {
		if t[0] == '-' && isDivider(t) {
			return nil
		}
		return &marker{size: 2}
	}
	if m := orderedRe.FindStringSubmatch(t); m != nil {
		n, _ := strconv.Atoi(m[1])
		return &marker{ordered: true, start: n, size: len(m[0])}
	}
	return nil
}

func applyAttrs(b *Block, a *attrSet) {
	if a == nil {
		return
	}
	if a.id != "" {
		b.ID = a.id
	}
	for k, v := range a.props {
		if b.Props == nil {
			b.Props = map[string]any{}
		}
		if v == nil {
			delete(b.Props, k)
		} else {
			b.Props[k] = v
		}
	}
}

func setProp(b *Block, k string, v any) {
	if b.Props == nil {
		b.Props = map[string]any{}
	}
	b.Props[k] = v
}

func parseHeading(t string, n int) (*Block, error) {
	m := headingRe.FindStringSubmatch(t)
	text, a, err := splitAttrs(m[2], n)
	if err != nil {
		return nil, err
	}
	runs, err := parseInline(text, n)
	if err != nil {
		return nil, err
	}
	b := &Block{Type: "heading", Props: map[string]any{"level": float64(len(m[1]))}, Content: runs}
	applyAttrs(b, a)
	return b, nil
}

// startsBlock reports whether a line begins a block other than a paragraph
// (it ends a paragraph written without a blank line before it).
func startsBlock(t string) bool {
	switch {
	case strings.HasPrefix(t, "```"), strings.HasPrefix(t, ":::"), strings.HasPrefix(t, "::button["), strings.HasPrefix(t, "::embed["),
		strings.HasPrefix(t, ">"), strings.HasPrefix(t, "|"), headingRe.MatchString(t), isDivider(t), listMarker(t) != nil:
		return true
	}
	if strings.HasPrefix(t, "{") {
		_, ok, _ := attrOnly(t, 0)
		return ok
	}
	return false
}

func parseParagraph(lines []pline, i int) (*Block, int, error) {
	var sb strings.Builder
	j := i
	for j < len(lines) {
		t := trimKeepEscaped(lines[j].s)
		if blank(t) || (j > i && startsBlock(t)) {
			break
		}
		if j > i {
			prev := sb.String()
			if trailingBackslashes(prev)%2 == 1 {
				sb.Reset()
				sb.WriteString(prev[:len(prev)-1] + "<br>")
			} else {
				sb.WriteString(" ")
			}
			t = strings.TrimLeft(t, " \t")
		}
		sb.WriteString(t)
		j++
	}
	n := lines[i].n
	text, a, err := splitAttrs(sb.String(), n)
	if err != nil {
		return nil, 0, err
	}
	b := &Block{Type: "paragraph"}
	if text != emptyParagraph {
		if b.Content, err = parseInline(text, n); err != nil {
			return nil, 0, err
		}
	}
	applyAttrs(b, a)
	return b, j, nil
}

func trailingBackslashes(s string) int {
	n := 0
	for i := len(s) - 1; i >= 0 && s[i] == '\\'; i-- {
		n++
	}
	return n
}

func parseFence(lines []pline, i int) (*Block, int, error) {
	t := strings.TrimRight(lines[i].s, " \t")
	n := 0
	for n < len(t) && t[n] == '`' {
		n++
	}
	info, a, err := splitAttrs(t[n:], lines[i].n)
	if err != nil {
		return nil, 0, err
	}
	info = strings.TrimSpace(info)
	j := i + 1
	for ; j < len(lines); j++ {
		c := strings.TrimRight(lines[j].s, " \t")
		if len(c) >= n && strings.Trim(c, "`") == "" {
			break
		}
	}
	if j >= len(lines) {
		return nil, 0, &TextError{lines[i].n, "code fence is not closed"}
	}
	parts := make([]string, 0, j-i-1)
	for _, l := range lines[i+1 : j] {
		parts = append(parts, l.s)
	}
	body := strings.Join(parts, "\n")
	var b *Block
	if info == "=html" {
		b = &Block{Type: "html", Props: map[string]any{"html": body}}
	} else {
		b = &Block{Type: "code"}
		if info != "" {
			setProp(b, "language", info)
		}
		if body != "" {
			b.Content = []Inline{{Text: body}}
		}
	}
	applyAttrs(b, a)
	return b, j + 1, nil
}

func parseContainer(lines []pline, i int) (*Block, int, error) {
	n := lines[i].n
	t := strings.TrimRight(lines[i].s, " \t")[3:]
	end := strings.IndexAny(t, " \t{")
	if end < 0 {
		end = len(t)
	}
	name, rest := t[:end], t[end:]
	if !kindPattern.MatchString(name) && !specs[name].isName(name) {
		return nil, 0, &TextError{n, fmt.Sprintf("%q is not a block or section name", name)}
	}
	text, a, err := splitAttrs(rest, n)
	if err != nil {
		return nil, 0, err
	}
	if strings.TrimSpace(text) != "" {
		return nil, 0, &TextError{n, "only attributes may follow :::" + name}
	}
	// Find the matching close, skipping nested containers and code fences.
	depth, fence := 1, ""
	j := i + 1
	for ; j < len(lines); j++ {
		c := strings.TrimRight(lines[j].s, " \t")
		if fence != "" {
			if strings.HasPrefix(c, fence) && strings.Trim(c, "`") == "" {
				fence = ""
			}
			continue
		}
		switch {
		case strings.HasPrefix(c, "```"):
			k := 0
			for k < len(c) && c[k] == '`' {
				k++
			}
			fence = c[:k]
		case c == ":::":
			depth--
		case strings.HasPrefix(c, ":::"):
			depth++
		}
		if depth == 0 {
			break
		}
	}
	if j >= len(lines) {
		return nil, 0, &TextError{n, ":::" + name + " is not closed with :::"}
	}
	var b *Block
	if spec := specs[name]; spec != nil {
		if spec.Inline {
			return nil, 0, &TextError{n, name + " cannot be written as a ::: block"}
		}
		b = &Block{Type: name}
	} else {
		b = &Block{Type: "section", Props: map[string]any{"kind": name}}
	}
	children, err := parseBlocks(lines[i+1 : j])
	if err != nil {
		return nil, 0, err
	}
	b.Children = children
	applyAttrs(b, a)
	return b, j + 1, nil
}

// isName is a helper so a nil spec can be asked about (always false).
func (s *TypeSpec) isName(string) bool { return s != nil }

func parseLeaf(t string, n int) (*Block, error) {
	typ := "button"
	if strings.HasPrefix(t, "::embed[") {
		typ = "embed"
	}
	label, dest, end, ok := bracketDest(t, strings.IndexByte(t, '['))
	if !ok {
		return nil, &TextError{n, "write ::" + typ + "[text](url)"}
	}
	text, a, err := splitAttrs(t[end:], n)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(text) != "" {
		return nil, &TextError{n, "unexpected text after ::" + typ + "[...](...)"}
	}
	b := &Block{Type: typ, Props: map[string]any{}}
	label = unescape(label)
	if typ == "button" {
		b.Props["label"], b.Props["href"] = label, dest
	} else {
		b.Props["url"] = dest
		if label != "" {
			b.Props["title"] = label
		}
	}
	applyAttrs(b, a)
	return b, nil
}

func parseImage(t string, n int) (*Block, error) {
	alt, src, end, ok := bracketDest(t, 1)
	if !ok {
		return nil, nil
	}
	text, a, err := splitAttrs(t[end:], n)
	if err != nil || strings.TrimSpace(text) != "" {
		return nil, nil // not an image line: a paragraph that starts with "!["
	}
	b := &Block{Type: "image", Props: map[string]any{"alt": unescape(alt), "src": src}}
	applyAttrs(b, a)
	return b, nil
}

// bracketDest reads "[text](dest)" starting at s[open] == '['. It returns
// the raw text, the unescaped destination and the index after ")".
func bracketDest(s string, open int) (string, string, int, bool) {
	if open < 0 || open >= len(s) || s[open] != '[' {
		return "", "", 0, false
	}
	close := matchBracket(s, open)
	if close < 0 || close+1 >= len(s) || s[close+1] != '(' {
		return "", "", 0, false
	}
	end := findParen(s, close+2)
	if end < 0 {
		return "", "", 0, false
	}
	return s[open+1 : close], unescapeDest(s[close+2 : end]), end + 1, true
}

func parseQuote(lines []pline, i int) (*Block, int, error) {
	var inner []pline
	j := i
	for j < len(lines) {
		t := lines[j].s
		if !strings.HasPrefix(t, ">") {
			break
		}
		t = strings.TrimPrefix(t, ">")
		t = strings.TrimPrefix(t, " ")
		inner = append(inner, pline{lines[j].n, t})
		j++
	}
	children, err := parseBlocks(inner)
	if err != nil {
		return nil, 0, err
	}
	return &Block{Type: "quote", Children: children}, j, nil
}

func indentOf(s string) int {
	n := 0
	for n < len(s) && (s[n] == ' ' || s[n] == '\t') {
		if s[n] == '\t' {
			n += 4
		} else {
			n++
		}
		if n > 64 {
			break
		}
	}
	return n
}

func dedent(s string, by int) string {
	for by > 0 && len(s) > 0 && (s[0] == ' ' || s[0] == '\t') {
		if s[0] == '\t' {
			by -= 4
		} else {
			by--
		}
		s = s[1:]
	}
	return s
}

func parseList(lines []pline, i int) (*Block, int, error) {
	first := listMarker(strings.TrimRight(lines[i].s, " \t"))
	b := &Block{Type: "list"}
	if first.ordered {
		setProp(b, "ordered", true)
		if first.start != 1 {
			setProp(b, "start", float64(first.start))
		}
	}
	j := i
	for j < len(lines) {
		t := strings.TrimRight(lines[j].s, " \t")
		m := listMarker(t)
		if m == nil || m.ordered != first.ordered {
			break
		}
		n := lines[j].n
		rest := t[min(m.size, len(t)):]
		item := &Block{Type: "list_item"}
		switch {
		case strings.HasPrefix(rest, "[x] ") || strings.HasPrefix(rest, "[X] ") || rest == "[x]" || rest == "[X]":
			setProp(item, "checked", true)
			rest = strings.TrimPrefix(rest[3:], " ")
		case strings.HasPrefix(rest, "[ ] ") || rest == "[ ]":
			setProp(item, "checked", false)
			rest = strings.TrimPrefix(rest[3:], " ")
		}
		text, a, err := splitAttrs(rest, n)
		if err != nil {
			return nil, 0, err
		}
		if item.Content, err = parseInline(text, n); err != nil {
			return nil, 0, err
		}
		applyAttrs(item, a)
		j++
		// Lines indented under the item are its children (nested lists).
		var sub []pline
		by := 0
		for j < len(lines) {
			s := lines[j].s
			if blank(s) {
				k := j
				for k < len(lines) && blank(lines[k].s) {
					k++
				}
				if k < len(lines) && indentOf(lines[k].s) >= 2 && len(sub) > 0 {
					for ; j < k; j++ {
						sub = append(sub, pline{lines[j].n, ""})
					}
					continue
				}
				break
			}
			ind := indentOf(s)
			if ind < 2 {
				break
			}
			if by == 0 {
				by = ind
			}
			sub = append(sub, pline{lines[j].n, dedent(s, by)})
			j++
		}
		if len(sub) > 0 {
			if item.Children, err = parseBlocks(sub); err != nil {
				return nil, 0, err
			}
		}
		b.Children = append(b.Children, item)
		// A blank line followed by another item continues the list.
		if j < len(lines) && blank(lines[j].s) {
			k := j
			for k < len(lines) && blank(lines[k].s) {
				k++
			}
			if k < len(lines) {
				if m2 := listMarker(strings.TrimRight(lines[k].s, " \t")); m2 != nil && m2.ordered == first.ordered {
					j = k
					continue
				}
			}
			break
		}
	}
	return b, j, nil
}

func parseTable(lines []pline, i int) (*Block, int, error) {
	var rows [][][]Inline
	header := false
	j := i
	for ; j < len(lines); j++ {
		t := strings.TrimSpace(lines[j].s)
		if !strings.HasPrefix(t, "|") {
			break
		}
		cells := splitCells(t)
		if j == i+1 && len(cells) > 0 {
			all := true
			for _, c := range cells {
				if !sepCell.MatchString(strings.TrimSpace(c)) {
					all = false
					break
				}
			}
			if all {
				header = true
				continue
			}
		}
		row := make([][]Inline, 0, len(cells))
		for _, c := range cells {
			runs, err := parseInline(trimKeepEscaped(strings.TrimLeft(c, " \t")), lines[j].n)
			if err != nil {
				return nil, 0, err
			}
			if runs == nil {
				runs = []Inline{}
			}
			row = append(row, runs)
		}
		rows = append(rows, row)
	}
	b := &Block{Type: "table", Props: map[string]any{"rows": plainJSON(rows)}}
	if header {
		b.Props["header_row"] = true
	}
	return b, j, nil
}

func plainJSON(v any) any {
	data, _ := json.Marshal(v)
	var out any
	_ = json.Unmarshal(data, &out)
	return out
}

// splitCells splits "| a | b |" on unescaped pipes outside code spans.
func splitCells(t string) []string {
	t = t[1:] // leading |
	var cells []string
	start := 0
	for i := 0; i < len(t); i++ {
		switch t[i] {
		case '\\':
			i++
		case '`':
			if e := codeEnd(t, i+1); e > 0 {
				i = e
			}
		case '|':
			cells = append(cells, t[start:i])
			start = i + 1
		}
	}
	if tail := strings.TrimSpace(t[start:]); tail != "" {
		cells = append(cells, t[start:])
	}
	return cells
}

// ---------- attributes ----------

// attrOnly parses a line that is only "{...}".
func attrOnly(t string, n int) (*attrSet, bool, error) {
	text, a, err := splitAttrs(t, n)
	if err != nil || a == nil || strings.TrimSpace(text) != "" {
		if err != nil && strings.HasPrefix(t, "{#") {
			return nil, false, err
		}
		return nil, false, nil
	}
	return a, true, nil
}

// splitAttrs separates a trailing "{#id k=v}" from text. The brace must
// start the text or follow a space, and the block must run to the end.
func splitAttrs(s string, n int) (string, *attrSet, error) {
	var firstErr error
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\\':
			i++
			continue
		case '`':
			if e := codeEnd(s, i+1); e > 0 {
				i = e
			}
			continue
		case '{':
		default:
			continue
		}
		if i > 0 && s[i-1] != ' ' && s[i-1] != '\t' {
			continue
		}
		if i+1 >= len(s) || !(s[i+1] == '#' || s[i+1] == '_' || s[i+1] >= 'a' && s[i+1] <= 'z' || s[i+1] >= 'A' && s[i+1] <= 'Z') {
			continue
		}
		a, end, err := parseAttrs(s, i, n)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		if strings.TrimSpace(s[end:]) != "" {
			continue
		}
		return trimKeepEscaped(s[:i]), a, nil
	}
	if firstErr != nil && strings.HasSuffix(strings.TrimSpace(s), "}") && strings.Contains(s, "{#") {
		return "", nil, firstErr
	}
	return s, nil, nil
}

// trimKeepEscaped trims trailing spaces but keeps one written as "\ ".
func trimKeepEscaped(s string) string {
	t := strings.TrimRight(s, " \t")
	if len(t) < len(s) && trailingBackslashes(t)%2 == 1 {
		return t + " "
	}
	return t
}

func parseAttrs(s string, i, n int) (*attrSet, int, error) {
	a := &attrSet{line: n}
	i++ // {
	for {
		for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
			i++
		}
		if i >= len(s) {
			return nil, 0, &TextError{n, "attributes are missing their closing }"}
		}
		if s[i] == '}' {
			return a, i + 1, nil
		}
		if s[i] == '#' {
			j := i + 1
			for j < len(s) && s[j] != ' ' && s[j] != '}' && s[j] != '\t' {
				j++
			}
			if a.id != "" {
				return nil, 0, &TextError{n, "two ids in one attribute list"}
			}
			a.id = s[i+1 : j]
			if !idPattern.MatchString(a.id) {
				return nil, 0, &TextError{n, fmt.Sprintf("id %q must be 1-32 letters, digits, _ or -", a.id)}
			}
			i = j
			continue
		}
		j := i
		for j < len(s) && (s[j] == '_' || s[j] == '-' || s[j] >= 'a' && s[j] <= 'z' || s[j] >= 'A' && s[j] <= 'Z' || s[j] >= '0' && s[j] <= '9') {
			j++
		}
		key := s[i:j]
		if key == "" || j >= len(s) || s[j] != '=' {
			return nil, 0, &TextError{n, "attributes are written {#id key=value}"}
		}
		v, end, err := parseValue(s, j+1, n)
		if err != nil {
			return nil, 0, err
		}
		if a.props == nil {
			a.props = map[string]any{}
		}
		a.props[key] = v
		i = end
	}
}

func parseValue(s string, i, n int) (any, int, error) {
	if i >= len(s) {
		return nil, 0, &TextError{n, "attribute value is missing"}
	}
	start := i
	switch s[i] {
	case '"':
		i++
		for i < len(s) && s[i] != '"' {
			if s[i] == '\\' {
				i++
			}
			i++
		}
		if i >= len(s) {
			return nil, 0, &TextError{n, "unclosed quoted value"}
		}
		i++
	case '{', '[':
		depth, inStr := 0, false
		for ; i < len(s); i++ {
			c := s[i]
			if inStr {
				if c == '\\' {
					i++
				} else if c == '"' {
					inStr = false
				}
				continue
			}
			if c == '"' {
				inStr = true
			} else if c == '{' || c == '[' {
				depth++
			} else if c == '}' || c == ']' {
				depth--
				if depth == 0 {
					i++
					break
				}
			}
		}
		if depth != 0 {
			return nil, 0, &TextError{n, "unbalanced JSON value"}
		}
	default:
		for i < len(s) && s[i] != ' ' && s[i] != '\t' && s[i] != '}' {
			i++
		}
	}
	raw := s[start:i]
	var v any
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		if s[start] == '"' || s[start] == '{' || s[start] == '[' {
			return nil, 0, &TextError{n, fmt.Sprintf("bad JSON value %s: %v", raw, err)}
		}
		v = raw // a bare word
	}
	return v, i, nil
}

// ---------- inline parsing ----------

func isPunct(c byte) bool {
	return c >= '!' && c <= '/' || c >= ':' && c <= '@' || c >= '[' && c <= '`' || c >= '{' && c <= '~' || c == ' '
}

func unescape(s string) string {
	if !strings.ContainsAny(s, `\<`) {
		return s
	}
	var sb strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) && isPunct(s[i+1]) {
			i++
			sb.WriteByte(s[i])
			continue
		}
		if strings.HasPrefix(s[i:], "<br>") {
			sb.WriteByte('\n')
			i += 3
			continue
		}
		sb.WriteByte(s[i])
	}
	return sb.String()
}

func unescapeDest(s string) string {
	s = strings.TrimSpace(s)
	var sb strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			i++
		}
		sb.WriteByte(s[i])
	}
	return sb.String()
}

// codeEnd returns the index of the backtick closing a code span that
// starts at from, or -1.
func codeEnd(s string, from int) int {
	for i := from; i < len(s); i++ {
		if s[i] == '\\' {
			i++
			continue
		}
		if s[i] == '`' {
			return i
		}
	}
	return -1
}

func matchBracket(s string, open int) int {
	depth := 0
	for i := open; i < len(s); i++ {
		switch s[i] {
		case '\\':
			i++
		case '`':
			if e := codeEnd(s, i+1); e > 0 {
				i = e
			}
		case '[':
			depth++
		case ']':
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

func findParen(s string, from int) int {
	for i := from; i < len(s); i++ {
		switch s[i] {
		case '\\':
			i++
		case ')':
			return i
		}
	}
	return -1
}

// findDelim finds the closing delimiter d from position from, skipping
// escapes, code spans and bracketed spans.
func findDelim(s string, from int, d string) int {
	for i := from; i < len(s); i++ {
		switch {
		case s[i] == '\\':
			i++
		case s[i] == '`':
			if e := codeEnd(s, i+1); e > 0 {
				i = e
			}
		case s[i] == '[':
			if e := matchBracket(s, i); e > 0 {
				i = e
			}
		case strings.HasPrefix(s[i:], d):
			if d == "*" && strings.HasPrefix(s[i:], "**") {
				if e := findDelim(s, i+2, "**"); e > 0 {
					i = e + 1
					continue
				}
			}
			return i
		}
	}
	return -1
}

type inlineParser struct {
	out  []Inline
	line int
}

func parseInline(s string, line int) ([]Inline, error) {
	p := &inlineParser{line: line}
	if err := p.parse(s, nil, ""); err != nil {
		return nil, err
	}
	return mergeRuns(p.out), nil
}

func withMark(marks []string, m string) []string {
	if contains(marks, m) {
		return marks
	}
	return append(append([]string{}, marks...), m)
}

func (p *inlineParser) emit(text string, marks []string, href string) {
	if text != "" {
		p.out = append(p.out, Inline{Text: text, Marks: canonMarks(marks), Href: href})
	}
}

func (p *inlineParser) parse(s string, marks []string, href string) error {
	var buf strings.Builder
	flush := func() {
		p.emit(buf.String(), marks, href)
		buf.Reset()
	}
	for i := 0; i < len(s); {
		c := s[i]
		switch {
		case c == '\\' && i+1 < len(s) && isPunct(s[i+1]):
			buf.WriteByte(s[i+1])
			i += 2
		case strings.HasPrefix(s[i:], "<br>"):
			buf.WriteByte('\n')
			i += 4
		case c == '`':
			e := codeEnd(s, i+1)
			if e < 0 {
				buf.WriteByte(c)
				i++
				continue
			}
			flush()
			p.emit(unescape(s[i+1:e]), withMark(marks, "code"), href)
			i = e + 1
		case strings.HasPrefix(s[i:], "**") || strings.HasPrefix(s[i:], "~~"):
			d := s[i : i+2]
			e := findDelim(s, i+2, d)
			if e < 0 || e == i+2 {
				buf.WriteString(d)
				i += 2
				continue
			}
			flush()
			m := "bold"
			if d == "~~" {
				m = "strike"
			}
			if err := p.parse(s[i+2:e], withMark(marks, m), href); err != nil {
				return err
			}
			i = e + 2
		case (c == '_' && (i == 0 || !isAlnum(s[i-1]) || i+1 >= len(s) || !isAlnum(s[i+1]))) || (c == '*'):
			e := -1
			if i+1 < len(s) && s[i+1] != ' ' {
				e = findDelim(s, i+1, string(c))
			}
			if e < 0 || e == i+1 {
				buf.WriteByte(c)
				i++
				continue
			}
			flush()
			if err := p.parse(s[i+1:e], withMark(marks, "italic"), href); err != nil {
				return err
			}
			i = e + 1
		case c == '[':
			e := matchBracket(s, i)
			if e < 0 {
				buf.WriteByte(c)
				i++
				continue
			}
			inner, after := s[i+1:e], e+1
			h := href
			isSpan := false
			if after < len(s) && s[after] == '(' {
				if pe := findParen(s, after+1); pe > 0 {
					h, after, isSpan = unescapeDest(s[after+1:pe]), pe+1, true
				}
			}
			m := marks
			if strings.HasPrefix(s[after:], "{.") {
				ce := strings.IndexByte(s[after:], '}')
				if ce < 0 {
					return &TextError{p.line, "unclosed {.mark} list"}
				}
				for _, cls := range strings.Fields(s[after+1 : after+ce]) {
					name := strings.TrimPrefix(cls, ".")
					if !allowedMark[name] {
						return &TextError{p.line, fmt.Sprintf("unknown mark %q (allowed: %s)", name, strings.Join(Marks, ", "))}
					}
					m = withMark(m, name)
				}
				after += ce + 1
				isSpan = true
			}
			if !isSpan {
				buf.WriteByte(c)
				i++
				continue
			}
			flush()
			if err := p.parse(inner, m, h); err != nil {
				return err
			}
			i = after
		default:
			buf.WriteByte(c)
			i++
		}
	}
	flush()
	return nil
}
