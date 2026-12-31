package wpimport

import (
	"encoding/json"
	"strings"
)

// gbBlock is a parsed Gutenberg block. Inner holds the block's own HTML with
// child blocks in their places: each piece is either HTML or a child.
type gbBlock struct {
	Name   string // "core/paragraph", "magazine-blocks/section"; "" = freeform HTML
	Attrs  map[string]any
	Pieces []gbPiece
}

type gbPiece struct {
	HTML  string
	Child *gbBlock
}

// Children returns the block's child blocks.
func (b *gbBlock) Children() []*gbBlock {
	var out []*gbBlock
	for _, p := range b.Pieces {
		if p.Child != nil {
			out = append(out, p.Child)
		}
	}
	return out
}

// HTML returns the block's own markup without its children.
func (b *gbBlock) HTML() string {
	var sb strings.Builder
	for _, p := range b.Pieces {
		sb.WriteString(p.HTML)
	}
	return sb.String()
}

// hasBlocks reports whether content uses the block editor.
func hasBlocks(s string) bool { return strings.Contains(s, "<!-- wp:") }

// delimiter is one <!-- wp:... --> comment.
type delimiter struct {
	start, end int
	closer     bool
	void       bool
	name       string
	attrs      map[string]any
}

// nextDelimiter finds the next block comment at or after pos.
func nextDelimiter(s string, pos int) (delimiter, bool) {
	for {
		i := strings.Index(s[pos:], "<!--")
		if i < 0 {
			return delimiter{}, false
		}
		start := pos + i
		j := strings.Index(s[start+4:], "-->")
		if j < 0 {
			return delimiter{}, false
		}
		end := start + 4 + j + 3
		body := strings.TrimSpace(s[start+4 : start+4+j])
		d := delimiter{start: start, end: end}
		if strings.HasPrefix(body, "/") {
			d.closer = true
			body = strings.TrimSpace(body[1:])
		}
		if !strings.HasPrefix(body, "wp:") {
			pos = end
			continue
		}
		body = body[3:]
		if strings.HasSuffix(body, "/") {
			d.void = true
			body = strings.TrimSpace(body[:len(body)-1])
		}
		name, rest, _ := strings.Cut(body, " ")
		if !validBlockName(name) {
			pos = end
			continue
		}
		if !strings.Contains(name, "/") {
			name = "core/" + name
		}
		d.name = name
		if rest = strings.TrimSpace(rest); strings.HasPrefix(rest, "{") {
			var attrs map[string]any
			if json.Unmarshal([]byte(rest), &attrs) == nil {
				d.attrs = attrs
			}
		}
		return d, true
	}
}

func validBlockName(n string) bool {
	if n == "" {
		return false
	}
	for _, r := range n {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' || r == '_' || r == '/') {
			return false
		}
	}
	return n[0] >= 'a' && n[0] <= 'z'
}

// parseBlocks parses post_content into top-level blocks. HTML outside any
// block becomes freeform blocks (Name ""). Unbalanced markup is tolerated:
// an unclosed block ends where its parent ends.
func parseBlocks(s string) []*gbBlock {
	root := &gbBlock{}
	stack := []*gbBlock{root}
	pos := 0
	addHTML := func(h string) {
		if h == "" {
			return
		}
		top := stack[len(stack)-1]
		if top == root {
			if strings.TrimSpace(h) == "" {
				return
			}
			root.Pieces = append(root.Pieces, gbPiece{Child: &gbBlock{Pieces: []gbPiece{{HTML: h}}}})
			return
		}
		top.Pieces = append(top.Pieces, gbPiece{HTML: h})
	}
	for {
		d, ok := nextDelimiter(s, pos)
		if !ok {
			addHTML(s[pos:])
			break
		}
		addHTML(s[pos:d.start])
		pos = d.end
		switch {
		case d.closer:
			// Pop to the matching opener; ignore a stray closer.
			for i := len(stack) - 1; i > 0; i-- {
				if stack[i].Name == d.name {
					stack = stack[:i]
					break
				}
			}
		case d.void:
			b := &gbBlock{Name: d.name, Attrs: d.attrs}
			top := stack[len(stack)-1]
			top.Pieces = append(top.Pieces, gbPiece{Child: b})
		default:
			b := &gbBlock{Name: d.name, Attrs: d.attrs}
			top := stack[len(stack)-1]
			top.Pieces = append(top.Pieces, gbPiece{Child: b})
			stack = append(stack, b)
		}
	}
	return root.Children()
}

// attrString reads a string attribute.
func attrString(a map[string]any, k string) string {
	if s, ok := a[k].(string); ok {
		return s
	}
	return ""
}

// attrInt reads a numeric attribute.
func attrInt(a map[string]any, k string, def int) int {
	if f, ok := a[k].(float64); ok {
		return int(f)
	}
	return def
}

// attrBool reads a boolean attribute.
func attrBool(a map[string]any, k string) bool {
	b, _ := a[k].(bool)
	return b
}

// styled reports whether a block carries visual styling (a coloured or
// bordered box), which the importer turns into a callout.
func styled(a map[string]any) bool {
	if attrString(a, "backgroundColor") != "" {
		return true
	}
	st, _ := a["style"].(map[string]any)
	if st == nil {
		return false
	}
	if c, _ := st["color"].(map[string]any); c != nil && c["background"] != nil {
		return true
	}
	if b, _ := st["border"].(map[string]any); b != nil && len(b) > 0 {
		return true
	}
	return false
}
