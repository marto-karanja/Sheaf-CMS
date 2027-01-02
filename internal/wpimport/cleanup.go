package wpimport

import (
	"golang.org/x/net/html"

	"regexp"
	"strings"

	"github.com/marto-karanja/sheaf-cms/internal/content"
)

// stripLeadingNote removes an editor's note comment from the top of a post.
//
// Some pages start with a long "<!-- ... -->" comment of notes that itself
// mentions a block marker such as "<!-- wp:html -->". An HTML comment ends at
// the first "-->", so WordPress closes it there and shows the rest of the
// note as page text. The real end of the note is the first "-->" that is
// followed by a tag (or another comment), not by more words.
func (c *converter) stripLeadingNote(src string) string {
	trim := strings.TrimLeft(src, " \t\r\n\ufeff")
	if !strings.HasPrefix(trim, "<!--") || isBlockComment(trim) {
		return src
	}
	for from := 0; ; {
		i := strings.Index(trim[from:], "-->")
		if i < 0 {
			return src // never closed: leave the page alone
		}
		end := from + i + 3
		rest := strings.TrimLeft(trim[end:], " \t\r\n")
		if rest == "" || rest[0] == '<' {
			if hasBlocks(trim[:end]) && !isBlockComment(trim[:end]) {
				c.note("an editor's note at the top of the page was removed")
			} else {
				c.note("a comment at the top of the page was removed")
			}
			return rest
		}
		from = end
	}
}

// isBlockComment reports whether s starts with a Gutenberg block marker.
func isBlockComment(s string) bool {
	return strings.HasPrefix(s, "<!-- wp:") || strings.HasPrefix(s, "<!-- /wp:")
}

var loneShortcode = regexp.MustCompile(`^\[([a-zA-Z_][\w-]*)(\s[^\]]*)?\]$`)

// dropPluginShortcodes removes paragraphs that hold nothing but one plugin
// shortcode. The plugin's output is gone with the old site, and the literal
// "[name]" would show to readers. Each one is listed in the report.
func (c *converter) dropPluginShortcodes(blocks []*content.Block) []*content.Block {
	out := blocks[:0]
	for _, b := range blocks {
		if b.Type == "paragraph" {
			var sb strings.Builder
			for _, r := range b.Content {
				sb.WriteString(r.Text)
			}
			if m := loneShortcode.FindStringSubmatch(strings.TrimSpace(sb.String())); m != nil && c.shortcodes[m[1]] {
				c.note("shortcode [%s] has no equivalent; its paragraph was removed", m[1])
				continue
			}
		}
		out = append(out, b)
	}
	return out
}

// contactFormSection turns a hand-written contact form (name, email, message,
// an optional topic list) into a contact section. Such forms usually post to
// "#" or to a plugin that is gone; the section posts to this site instead.
func (c *converter) contactFormSection(form *html.Node) *content.Block {
	var hasEmail, hasMessage bool
	var subjects []string
	button := ""
	var visit func(n *html.Node)
	visit = func(n *html.Node) {
		if n.Type == html.ElementNode {
			switch n.Data {
			case "input":
				if strings.EqualFold(attrOf(n, "type"), "email") || strings.EqualFold(attrOf(n, "name"), "email") {
					hasEmail = true
				}
			case "textarea":
				hasMessage = true
			case "select":
				if strings.EqualFold(attrOf(n, "name"), "subject") {
					for _, o := range childNodes(n) {
						if o.Type != html.ElementNode || o.Data != "option" || attrOf(o, "value") == "" {
							continue
						}
						if t := strings.TrimSpace(textOf(o)); t != "" {
							subjects = append(subjects, t)
						}
					}
				}
			case "button":
				if button == "" {
					button = strings.TrimSpace(strings.TrimRight(strings.TrimSpace(textOf(n)), "→ "))
				}
			}
		}
		for _, ch := range childNodes(n) {
			visit(ch)
		}
	}
	visit(form)
	if !hasEmail || !hasMessage || len(subjects) > 12 {
		return nil
	}
	data := map[string]any{}
	if len(subjects) > 0 {
		data["subjects"] = anySlice(subjects)
	}
	if button != "" && len([]rune(button)) <= 40 {
		data["button"] = button
	}
	sec := content.Section("contact", "", data)
	if content.Validate(content.NewDoc(sec), nil) != nil {
		return nil
	}
	c.note("a contact form was replaced by the built-in contact form; messages arrive under Messages in the admin")
	return sec
}

func anySlice(in []string) []any {
	out := make([]any, len(in))
	for i, s := range in {
		out[i] = s
	}
	return out
}
