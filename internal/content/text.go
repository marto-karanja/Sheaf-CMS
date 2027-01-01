package content

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

func jsonMarshal(v any) ([]byte, error) { return json.Marshal(v) }
func sortStrings(s []string)            { sort.Strings(s) }

// PlainText returns the document's readable text, one block per line.
func PlainText(d *Doc) string {
	var lines []string
	d.Walk(func(b *Block, _ int) bool {
		switch b.Type {
		case "code", "html":
			return false
		case "table":
			for _, row := range decodeRows(b.Props["rows"]) {
				var cells []string
				for _, c := range row {
					cells = append(cells, InlineText(c))
				}
				lines = append(lines, strings.Join(cells, " "))
			}
		case "image":
			if c := str(b.Props, "caption"); c != "" {
				lines = append(lines, c)
			}
		case "section":
			if data, ok := b.Props["data"].(map[string]any); ok {
				if t := dataText(data); t != "" {
					lines = append(lines, t)
				}
			}
		}
		if t := strings.TrimSpace(InlineText(b.Content)); t != "" {
			lines = append(lines, t)
		}
		return true
	})
	return strings.Join(lines, "\n")
}

// Excerpt returns about n characters of the document's opening text, cut at
// a word boundary. A paragraph that is only a short label ("Quick Answer:")
// is skipped, since the text it introduces is what describes the page.
func Excerpt(d *Doc, n int) string {
	var text string
	d.Walk(func(b *Block, _ int) bool {
		if text != "" {
			return false
		}
		if b.Type == "paragraph" {
			if t := strings.TrimSpace(InlineText(b.Content)); t != "" && !isLabel(t) {
				text = t
			}
		}
		return b.Type != "code" && b.Type != "html"
	})
	return Truncate(text, n)
}

// isLabel reports whether text is a short heading-like label ending in a colon.
func isLabel(s string) bool {
	return strings.HasSuffix(s, ":") && len([]rune(s)) <= 40
}

// Truncate shortens s to at most n runes at a word boundary, adding "…".
func Truncate(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	cut := string(r[:n])
	if i := strings.LastIndexByte(cut, ' '); i > n/2 {
		cut = cut[:i]
	}
	return strings.TrimRight(cut, " ,.;:") + "…"
}

// Markdown renders the document as Markdown, for the <url>.md copies served
// to AI crawlers. (The lossless agent text format with block IDs is a
// separate encoder, added with the agent interface.)
func Markdown(d *Doc) string {
	var sb strings.Builder
	mdBlocks(&sb, d.Blocks, "")
	return strings.TrimSpace(sb.String()) + "\n"
}

func mdBlocks(sb *strings.Builder, list []*Block, indent string) {
	for _, b := range list {
		if b != nil {
			mdBlock(sb, b, indent)
		}
	}
}

func mdBlock(sb *strings.Builder, b *Block, indent string) {
	p := b.Props
	line := func(s string) { sb.WriteString(indent + s + "\n") }
	switch b.Type {
	case "paragraph":
		if len(b.Content) > 0 {
			line(mdInline(b.Content))
			sb.WriteString("\n")
		}
	case "heading":
		line(strings.Repeat("#", clamp(num(p, "level", 2), 1, 6)) + " " + mdInline(b.Content))
		sb.WriteString("\n")
	case "list":
		ordered := boolean(p, "ordered")
		n := num(p, "start", 1)
		for _, item := range b.Children {
			if item == nil {
				continue
			}
			marker := "- "
			if ordered {
				marker = fmt.Sprintf("%d. ", n)
				n++
			}
			if boolean(item.Props, "checked") {
				marker += "[x] "
			}
			line(marker + mdInline(item.Content))
			for _, sub := range item.Children {
				if sub != nil {
					mdBlock(sb, sub, indent+"    ")
				}
			}
		}
		if indent == "" {
			sb.WriteString("\n")
		}
	case "quote", "callout":
		var inner strings.Builder
		if t := str(p, "title"); t != "" {
			inner.WriteString("**" + t + "**\n\n")
		}
		mdBlocks(&inner, b.Children, "")
		for _, l := range strings.Split(strings.TrimSpace(inner.String()), "\n") {
			line(strings.TrimRight("> "+l, " "))
		}
		sb.WriteString("\n")
	case "image":
		line(fmt.Sprintf("![%s](%s)", str(p, "alt"), str(p, "src")))
		if c := str(p, "caption"); c != "" {
			line("*" + c + "*")
		}
		sb.WriteString("\n")
	case "code":
		line("```" + str(p, "language"))
		for _, l := range strings.Split(InlineText(b.Content), "\n") {
			line(l)
		}
		line("```")
		sb.WriteString("\n")
	case "button":
		line(fmt.Sprintf("[%s](%s)", str(p, "label"), str(p, "href")))
		sb.WriteString("\n")
	case "divider":
		line("---")
		sb.WriteString("\n")
	case "table":
		rows := decodeRows(p["rows"])
		for i, row := range rows {
			cells := make([]string, len(row))
			for j, c := range row {
				cells[j] = strings.ReplaceAll(mdInline(c), "|", `\|`)
			}
			line("| " + strings.Join(cells, " | ") + " |")
			if i == 0 {
				seps := make([]string, len(row))
				for j := range seps {
					seps[j] = "---"
				}
				line("| " + strings.Join(seps, " | ") + " |")
			}
		}
		sb.WriteString("\n")
	case "embed":
		label := str(p, "title")
		if label == "" {
			label = str(p, "url")
		}
		line(fmt.Sprintf("[%s](%s)", label, str(p, "url")))
		sb.WriteString("\n")
	case "html":
		// Raw HTML is left out of the Markdown copy.
	case "section":
		if data, ok := p["data"].(map[string]any); ok {
			if t, ok := data["title"].(string); ok && t != "" {
				line("## " + t)
				sb.WriteString("\n")
			}
			if t, ok := data["subtitle"].(string); ok && t != "" {
				line(t)
				sb.WriteString("\n")
			}
		}
		mdBlocks(sb, b.Children, indent)
	default:
		mdBlocks(sb, b.Children, indent)
	}
}

func mdInline(runs []Inline) string {
	var sb strings.Builder
	for _, r := range runs {
		t := r.Text
		if contains(r.Marks, "code") {
			t = "`" + t + "`"
		} else {
			t = mdEscape(t)
		}
		if contains(r.Marks, "bold") {
			t = "**" + t + "**"
		}
		if contains(r.Marks, "italic") {
			t = "_" + t + "_"
		}
		if contains(r.Marks, "strike") {
			t = "~~" + t + "~~"
		}
		if r.Href != "" {
			t = "[" + t + "](" + r.Href + ")"
		}
		sb.WriteString(t)
	}
	return strings.ReplaceAll(sb.String(), "\n", "  \n")
}

var mdEscaper = strings.NewReplacer(`\`, `\\`, "*", `\*`, "_", `\_`, "`", "\\`", "[", `\[`, "]", `\]`)

func mdEscape(s string) string { return mdEscaper.Replace(s) }
