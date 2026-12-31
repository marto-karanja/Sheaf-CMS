package wpimport

import (
	"net/url"
	"regexp"
	"strings"

	"golang.org/x/net/html"

	"github.com/marto-karanja/sheaf-cms/internal/content"
)

// Tool pages are pages whose markup is an interactive tool: form controls
// plus scripts and styles loaded from the site's own uploads folder (the
// billtoolbox.com invoice generator). They import as a "tool" section: the
// markup stays in one html block, the files move into the section's data, and
// the theme loads them. Scripts from anywhere else stop the conversion, so
// code the site's owner did not host never gets a way onto the page.

var toolAssetPath = regexp.MustCompile(`^/(wp-content/)?uploads/[A-Za-z0-9._/-]+\.(js|css)(\?v=[A-Za-z0-9._-]{1,20})?$`)

type toolPage struct {
	Scripts, Styles []string
	HTML            string
	Notes           []string
}

// extractToolPage returns nil unless src is a tool page.
func (c *converter) extractToolPage(src, title string) *toolPage {
	if !strings.Contains(src, "<script") {
		return nil
	}
	nodes := parseFragment(src)
	tp := &toolPage{}
	foreign := false
	var walk func(n *html.Node) bool // reports whether n should be removed
	walk = func(n *html.Node) bool {
		switch n.Type {
		case html.CommentNode:
			return true
		case html.ElementNode:
			switch n.Data {
			case "script":
				if attrOf(n, "src") == "" {
					tp.Notes = append(tp.Notes, "an inline script was dropped; scripts must be files in uploads")
					return true
				}
				p, ok := c.ownUpload(attrOf(n, "src"))
				if !ok || !strings.HasSuffix(strings.SplitN(p, "?", 2)[0], ".js") {
					foreign = true
					return false
				}
				tp.Scripts = append(tp.Scripts, p)
				return true
			case "link":
				if strings.EqualFold(attrOf(n, "rel"), "stylesheet") {
					if p, ok := c.ownUpload(attrOf(n, "href")); ok && strings.HasSuffix(strings.SplitN(p, "?", 2)[0], ".css") {
						tp.Styles = append(tp.Styles, p)
						return true
					}
					foreign = true
				}
				return false
			case "noscript":
				return true
			case "h1":
				return normQuestion(textOf(n)) == normQuestion(title)
			}
		}
		for ch := n.FirstChild; ch != nil; {
			next := ch.NextSibling
			if walk(ch) {
				n.RemoveChild(ch)
			}
			ch = next
		}
		return false
	}
	root := &html.Node{Type: html.ElementNode, Data: "div"}
	for _, n := range nodes {
		if n.Parent != nil {
			n.Parent.RemoveChild(n)
		}
		root.AppendChild(n)
	}
	walk(root)
	if foreign || len(tp.Scripts) == 0 {
		return nil
	}
	var sb strings.Builder
	for ch := root.FirstChild; ch != nil; ch = ch.NextSibling {
		_ = html.Render(&sb, ch)
	}
	tp.HTML = strings.TrimSpace(sb.String())
	if tp.HTML == "" {
		return nil
	}
	return tp
}

// ownUpload returns the uploads path of a URL on the old site.
func (c *converter) ownUpload(raw string) (string, bool) {
	raw = strings.TrimSpace(raw)
	u, err := url.Parse(raw)
	if err != nil {
		return "", false
	}
	if u.Host != "" && !c.hosts[strings.ToLower(u.Host)] {
		return "", false
	}
	p := u.EscapedPath()
	if u.RawQuery != "" {
		p += "?" + u.RawQuery
	}
	if !toolAssetPath.MatchString(p) {
		return "", false
	}
	return p, true
}

// doc builds the entry body.
func (tp *toolPage) doc(title string) *content.Doc {
	data := map[string]any{"title": truncate(title, 140)}
	if len(tp.Scripts) > 0 {
		data["scripts"] = toAny(tp.Scripts)
	}
	if len(tp.Styles) > 0 {
		data["styles"] = toAny(tp.Styles)
	}
	h := content.HTML(tp.HTML)
	h.Props["source"] = "wp-tool"
	return content.NewDoc(content.Section("tool", "full", data, h))
}

func toAny(in []string) []any {
	out := make([]any, len(in))
	for i, s := range in {
		out[i] = s
	}
	return out
}
