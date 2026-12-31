package wpimport

import (
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"

	"github.com/marto-karanja/sheaf-cms/internal/content"
)

// converter turns one post's markup into blocks and records what it could
// not convert cleanly.
type converter struct {
	hosts      map[string]bool // the old site's hosts; links to them become paths
	shortcodes map[string]bool // shortcodes registered on the old site

	notes   []string
	unknown map[string]int   // unsupported Gutenberg blocks
	jsonld  []map[string]any // JSON-LD found in the content
	header  map[string]string
}

func newConverter(hosts []string, shortcodes []string) *converter {
	c := &converter{hosts: map[string]bool{}, shortcodes: map[string]bool{}, unknown: map[string]int{}}
	for _, h := range hosts {
		h = strings.ToLower(strings.TrimPrefix(h, "www."))
		if h != "" {
			c.hosts[h] = true
			c.hosts["www."+h] = true
		}
	}
	for _, s := range shortcodes {
		c.shortcodes[s] = true
	}
	return c
}

func (c *converter) note(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	for _, n := range c.notes {
		if n == msg {
			return
		}
	}
	c.notes = append(c.notes, msg)
}

// parseFragment parses HTML as the content of a <body>.
func parseFragment(src string) []*html.Node {
	ctx := &html.Node{Type: html.ElementNode, Data: "body", DataAtom: atom.Body}
	nodes, err := html.ParseFragment(strings.NewReader(src), ctx)
	if err != nil {
		return nil
	}
	return nodes
}

// convertHTML converts a fragment of HTML into flow blocks.
func (c *converter) convertHTML(src string) []*content.Block {
	return c.flow(parseFragment(src))
}

// blockLevel lists elements that end a paragraph.
var blockLevel = map[string]bool{
	"p": true, "h1": true, "h2": true, "h3": true, "h4": true, "h5": true, "h6": true, "ul": true, "ol": true,
	"table": true, "blockquote": true, "pre": true, "hr": true, "figure": true, "div": true, "section": true,
	"article": true, "main": true, "header": true, "footer": true, "aside": true, "nav": true, "details": true,
	"form": true, "iframe": true, "script": true, "style": true, "dl": true, "video": true, "audio": true,
	"svg": true, "object": true, "canvas": true, "center": true, "noscript": true, "link": true, "meta": true,
	"fieldset": true, "address": true, "picture": true,
}

// flow converts sibling nodes at block level.
func (c *converter) flow(nodes []*html.Node) []*content.Block {
	var out []*content.Block
	var inline []*html.Node
	flushInline := func() {
		if len(inline) == 0 {
			return
		}
		out = append(out, c.looseInline(inline)...)
		inline = nil
	}
	for _, n := range nodes {
		switch n.Type {
		case html.CommentNode:
			c.comment(n.Data)
			continue
		case html.TextNode:
			inline = append(inline, n)
			continue
		case html.ElementNode:
		default:
			continue
		}
		if !blockLevel[n.Data] {
			if n.Data == "img" {
				flushInline()
				if b := c.image(n, "", ""); b != nil {
					out = append(out, b)
				}
				continue
			}
			if n.Data == "br" && len(inline) == 0 {
				continue
			}
			inline = append(inline, n)
			continue
		}
		flushInline()
		out = append(out, c.element(n)...)
	}
	flushInline()
	return out
}

// looseInline turns inline content found at block level into paragraphs,
// splitting on blank lines the way WordPress's wpautop does.
func (c *converter) looseInline(nodes []*html.Node) []*content.Block {
	var out []*content.Block
	var cur []*html.Node
	emit := func() {
		if len(cur) > 0 {
			out = append(out, c.paragraph(cur, nil)...)
			cur = nil
		}
	}
	for _, n := range nodes {
		if n.Type == html.TextNode && strings.Contains(n.Data, "\n\n") {
			parts := regexp.MustCompile(`\n\s*\n`).Split(n.Data, -1)
			for i, part := range parts {
				if i > 0 {
					emit()
				}
				if part != "" {
					cur = append(cur, &html.Node{Type: html.TextNode, Data: part})
				}
			}
			continue
		}
		cur = append(cur, n)
	}
	emit()
	return out
}

// comment records the publishing pipeline's metadata header
// ("TITLE: ...", "SLUG: ...") and drops every other comment.
func (c *converter) comment(data string) {
	if !strings.Contains(data, "SLUG:") && !strings.Contains(data, "TITLE:") {
		return
	}
	if c.header == nil {
		c.header = map[string]string{}
	}
	for _, line := range strings.Split(data, "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), ":")
		if !ok || k == "" || strings.ContainsAny(k, "<>{}") || len(k) > 40 {
			continue
		}
		key := strings.ReplaceAll(strings.ToLower(strings.TrimSpace(k)), " ", "_")
		if v = strings.TrimSpace(v); v != "" {
			c.header[key] = v
		}
	}
}

func (c *converter) element(n *html.Node) []*content.Block {
	switch n.Data {
	case "p":
		return c.paragraph(childNodes(n), n)
	case "h1", "h2", "h3", "h4", "h5", "h6":
		return c.heading(n)
	case "ul", "ol":
		if b := c.list(n); b != nil {
			return []*content.Block{b}
		}
		return nil
	case "table":
		return c.checked(c.table(n, ""), n)
	case "blockquote":
		return c.checked(c.quote(n), n)
	case "pre":
		return c.checked(c.code(n), n)
	case "hr":
		return []*content.Block{content.Divider()}
	case "figure", "picture":
		return c.figure(n)
	case "iframe":
		if b := c.iframe(n); b != nil {
			return []*content.Block{b}
		}
		return c.rawHTML(n, "iframe")
	case "script":
		return c.script(n)
	case "style", "link", "meta", "noscript":
		c.note("dropped a <%s> element", n.Data)
		return nil
	case "div", "section", "article", "main", "header", "footer", "aside", "nav", "center", "address":
		if hasClass(n, "wp-block-buttons") || hasClass(n, "wp-block-button") {
			return c.buttons(n)
		}
		return c.flow(childNodes(n))
	default: // details, form, dl, video, audio, svg, object, canvas, fieldset
		return c.rawHTML(n, n.Data)
	}
}

// checked keeps a converted block only if it validates; otherwise the
// element is kept as raw HTML so no content is lost.
func (c *converter) checked(b *content.Block, n *html.Node) []*content.Block {
	if b == nil {
		return nil
	}
	if err := content.Validate(content.NewDoc(b), nil); err != nil {
		c.note("kept a <%s> as HTML: %v", n.Data, firstLine(err.Error()))
		return c.rawHTML(n, n.Data)
	}
	return []*content.Block{b}
}

func (c *converter) rawHTML(n *html.Node, what string) []*content.Block {
	var sb strings.Builder
	if err := html.Render(&sb, n); err != nil {
		return nil
	}
	src := strings.TrimSpace(sb.String())
	if src == "" {
		return nil
	}
	c.note("kept <%s> as an html block", what)
	return []*content.Block{c.htmlBlock(src, "wp")}
}

func (c *converter) htmlBlock(src, source string) *content.Block {
	b := content.HTML(src)
	b.Props["source"] = source
	return b
}

// script collects JSON-LD; other scripts are kept as HTML (and stripped by
// the sanitizer on output) so the report can flag them.
func (c *converter) script(n *html.Node) []*content.Block {
	typ := strings.ToLower(attrOf(n, "type"))
	if typ == "application/ld+json" {
		var v any
		if err := json.Unmarshal([]byte(textOf(n)), &v); err != nil {
			c.note("JSON-LD that does not parse was dropped")
			return nil
		}
		c.addJSONLD(v)
		return nil
	}
	c.note("a <script> was kept as HTML; scripts do not run on imported content")
	return c.rawHTML(n, "script")
}

func (c *converter) addJSONLD(v any) {
	switch t := v.(type) {
	case []any:
		for _, x := range t {
			c.addJSONLD(x)
		}
	case map[string]any:
		if g, ok := t["@graph"].([]any); ok {
			for _, x := range g {
				c.addJSONLD(x)
			}
			return
		}
		c.jsonld = append(c.jsonld, t)
	}
}

// paragraph converts inline nodes to a paragraph. Images inside the
// paragraph become image blocks after it; a lone link to a video becomes an
// embed.
func (c *converter) paragraph(nodes []*html.Node, p *html.Node) []*content.Block {
	var images []*content.Block
	runs := c.inline(nodes, nil, "", &images)
	runs = trimRuns(runs)
	var out []*content.Block
	if len(runs) > 0 {
		text := strings.TrimSpace(content.InlineText(runs))
		if e := c.embedFromText(text); e != nil {
			return append([]*content.Block{e}, images...)
		}
		if strings.HasPrefix(text, "[") && strings.HasSuffix(text, "]") {
			c.shortcodeNote(text)
		}
		b := content.P(runs...)
		if p != nil {
			if a := alignOf(p); a != "" {
				b.Props = map[string]any{"align": a}
			}
		}
		out = append(out, b)
	}
	return append(out, images...)
}

var videoURL = regexp.MustCompile(`^https://(www\.)?(youtube\.com/watch\?v=|youtu\.be/|vimeo\.com/)\S+$`)

func (c *converter) embedFromText(text string) *content.Block {
	text = strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(text, "[embed]"), "[/embed]"))
	if videoURL.MatchString(text) {
		return content.Embed(text, "")
	}
	return nil
}

var shortcodeName = regexp.MustCompile(`\[([a-zA-Z_][\w-]*)`)

func (c *converter) shortcodeNote(text string) {
	for _, m := range shortcodeName.FindAllStringSubmatch(text, -1) {
		if c.shortcodes[m[1]] {
			c.note("shortcode [%s] has no equivalent and was kept as text", m[1])
		}
	}
}

func (c *converter) heading(n *html.Node) []*content.Block {
	level, _ := strconv.Atoi(n.Data[1:])
	if level == 1 {
		level = 2 // the entry title is the page's only h1
	}
	var images []*content.Block
	runs := trimRuns(c.inline(childNodes(n), nil, "", &images))
	if len(runs) == 0 {
		return images
	}
	for i := range runs { // headings carry no links or bold in the outline
		runs[i].Marks = without(runs[i].Marks, "bold")
	}
	b := &content.Block{ID: content.NewID(), Type: "heading", Props: map[string]any{"level": level}, Content: runs}
	if id := attrOf(n, "id"); anchorPattern.MatchString(id) {
		b.Props["anchor"] = id
	}
	return append([]*content.Block{b}, images...)
}

var anchorPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)

func (c *converter) list(n *html.Node) *content.Block {
	b := &content.Block{ID: content.NewID(), Type: "list", Props: map[string]any{}}
	if n.Data == "ol" {
		b.Props["ordered"] = true
		if s, err := strconv.Atoi(attrOf(n, "start")); err == nil && s > 1 {
			b.Props["start"] = s
		}
	}
	for _, li := range childNodes(n) {
		if li.Type != html.ElementNode || li.Data != "li" {
			continue
		}
		item := &content.Block{ID: content.NewID(), Type: "list_item"}
		var inl []*html.Node
		var images []*content.Block
		for _, ch := range childNodes(li) {
			if ch.Type == html.ElementNode && (ch.Data == "ul" || ch.Data == "ol") {
				if sub := c.list(ch); sub != nil {
					item.Children = append(item.Children, sub)
				}
				continue
			}
			if ch.Type == html.ElementNode && ch.Data == "p" {
				if len(inl) > 0 {
					inl = append(inl, &html.Node{Type: html.ElementNode, Data: "br", DataAtom: atom.Br})
				}
				inl = append(inl, childNodes(ch)...)
				continue
			}
			inl = append(inl, ch)
		}
		item.Content = trimRuns(c.inline(inl, nil, "", &images))
		if len(images) > 0 {
			c.note("images inside list items were dropped")
		}
		if len(item.Content) == 0 && len(item.Children) == 0 {
			continue
		}
		b.Children = append(b.Children, item)
	}
	if len(b.Children) == 0 {
		return nil
	}
	return b
}

func (c *converter) table(n *html.Node, caption string) *content.Block {
	var rows [][][]content.Inline
	header := false
	var walk func(*html.Node, bool)
	walk = func(x *html.Node, inHead bool) {
		for _, ch := range childNodes(x) {
			if ch.Type != html.ElementNode {
				continue
			}
			switch ch.Data {
			case "caption":
				if caption == "" {
					caption = strings.TrimSpace(textOf(ch))
				}
			case "thead":
				walk(ch, true)
			case "tbody", "tfoot":
				walk(ch, false)
			case "tr":
				var row [][]content.Inline
				allTH := true
				for _, cell := range childNodes(ch) {
					if cell.Type != html.ElementNode || (cell.Data != "td" && cell.Data != "th") {
						continue
					}
					if cell.Data != "th" {
						allTH = false
					}
					var images []*content.Block
					runs := trimRuns(c.inline(cellNodes(cell), nil, "", &images))
					if runs == nil {
						runs = []content.Inline{}
					}
					row = append(row, runs)
				}
				if len(rows) == 0 && (inHead || allTH) && len(row) > 0 {
					header = true
				}
				if len(row) > 0 {
					rows = append(rows, row)
				}
			}
		}
	}
	walk(n, false)
	if len(rows) == 0 {
		return nil
	}
	props := map[string]any{"rows": rows}
	if header {
		props["header_row"] = true
	}
	if caption != "" {
		props["caption"] = truncate(caption, 300)
	}
	return &content.Block{ID: content.NewID(), Type: "table", Props: props}
}

// cellNodes flattens block children of a table cell into inline nodes,
// with line breaks between blocks.
func cellNodes(cell *html.Node) []*html.Node {
	var out []*html.Node
	for _, ch := range childNodes(cell) {
		if ch.Type == html.ElementNode && (ch.Data == "p" || ch.Data == "div") {
			if len(out) > 0 {
				out = append(out, &html.Node{Type: html.ElementNode, Data: "br", DataAtom: atom.Br})
			}
			out = append(out, childNodes(ch)...)
			continue
		}
		out = append(out, ch)
	}
	return out
}

func (c *converter) quote(n *html.Node) *content.Block {
	b := &content.Block{ID: content.NewID(), Type: "quote", Props: map[string]any{}}
	for _, ch := range c.flow(childNodes(n)) {
		switch ch.Type {
		case "paragraph", "list", "heading":
			b.Children = append(b.Children, ch)
		default:
			if t := strings.TrimSpace(content.PlainText(content.NewDoc(ch))); t != "" {
				b.Children = append(b.Children, content.Para(t))
			}
		}
	}
	// A trailing <cite> becomes the citation.
	if cite := findFirst(n, "cite"); cite != nil {
		b.Props["cite"] = truncate(strings.TrimSpace(textOf(cite)), 300)
		if k := len(b.Children); k > 0 {
			last := b.Children[k-1]
			if strings.TrimSpace(content.InlineText(last.Content)) == b.Props["cite"] {
				b.Children = b.Children[:k-1]
			}
		}
	}
	if len(b.Children) == 0 {
		return nil
	}
	return b
}

var langClass = regexp.MustCompile(`(?:^|\s)(?:language|lang)-([a-z0-9+#-]{1,32})`)

func (c *converter) code(n *html.Node) *content.Block {
	text := textOf(n)
	text = strings.TrimRight(strings.TrimPrefix(text, "\n"), "\n ")
	if strings.TrimSpace(text) == "" {
		return nil
	}
	b := &content.Block{ID: content.NewID(), Type: "code", Props: map[string]any{}, Content: []content.Inline{{Text: text}}}
	cls := attrOf(n, "class")
	if code := findFirst(n, "code"); code != nil {
		cls += " " + attrOf(code, "class")
	}
	if m := langClass.FindStringSubmatch(strings.ToLower(cls)); m != nil {
		b.Props["language"] = m[1]
	}
	return b
}

// figure handles <figure> with an image, a table, an embed or a video.
func (c *converter) figure(n *html.Node) []*content.Block {
	caption := ""
	if fc := findFirst(n, "figcaption"); fc != nil {
		caption = strings.TrimSpace(textOf(fc))
	}
	if t := findFirst(n, "table"); t != nil {
		return c.checked(c.table(t, caption), t)
	}
	if img := findFirst(n, "img"); img != nil {
		href := ""
		if a := findFirst(n, "a"); a != nil {
			href = c.href(attrOf(a, "href"))
		}
		if b := c.image(img, caption, href); b != nil {
			return []*content.Block{b}
		}
		return nil
	}
	if f := findFirst(n, "iframe"); f != nil {
		if b := c.iframe(f); b != nil {
			return []*content.Block{b}
		}
	}
	// wp-block-embed: the URL is the figure's text.
	if e := c.embedFromText(strings.TrimSpace(textOf(n))); e != nil {
		return []*content.Block{e}
	}
	return c.flow(childNodes(n))
}

func (c *converter) image(n *html.Node, caption, href string) *content.Block {
	src := c.src(attrOf(n, "src"))
	if src == "" {
		src = c.src(attrOf(n, "data-src"))
	}
	if src == "" {
		c.note("an image without a usable src was dropped")
		return nil
	}
	alt := attrOf(n, "alt")
	w, _ := strconv.Atoi(attrOf(n, "width"))
	h, _ := strconv.Atoi(attrOf(n, "height"))
	b := content.Image(src, truncate(alt, 500), truncate(caption, 1000), w, h)
	if href != "" {
		b.Props["href"] = href
	}
	if err := content.Validate(content.NewDoc(b), nil); err != nil {
		c.note("an image was dropped: %v", firstLine(err.Error()))
		return nil
	}
	return b
}

func (c *converter) iframe(n *html.Node) *content.Block {
	src := attrOf(n, "src")
	if strings.HasPrefix(src, "//") {
		src = "https:" + src
	}
	u, err := url.Parse(src)
	if err != nil || u.Scheme != "https" {
		return nil
	}
	host := strings.TrimPrefix(u.Host, "www.")
	switch {
	case strings.HasSuffix(host, "youtube.com") || host == "youtube-nocookie.com":
		if i := strings.Index(u.Path, "/embed/"); i >= 0 {
			id := strings.Trim(u.Path[i+7:], "/")
			if id != "" {
				return content.Embed("https://www.youtube.com/watch?v="+id, attrOf(n, "title"))
			}
		}
	case host == "player.vimeo.com":
		if id := strings.TrimPrefix(u.Path, "/video/"); id != u.Path && id != "" {
			return content.Embed("https://vimeo.com/"+id, attrOf(n, "title"))
		}
	}
	return nil
}

func (c *converter) buttons(n *html.Node) []*content.Block {
	var out []*content.Block
	var walk func(*html.Node)
	walk = func(x *html.Node) {
		for _, ch := range childNodes(x) {
			if ch.Type != html.ElementNode {
				continue
			}
			if ch.Data == "a" {
				label := strings.TrimSpace(textOf(ch))
				href := c.href(attrOf(ch, "href"))
				if label != "" && href != "" {
					out = append(out, content.Button(truncate(label, 120), href))
				}
				continue
			}
			walk(ch)
		}
	}
	walk(n)
	return out
}

// markTags maps inline elements to marks.
var markTags = map[string]string{
	"strong": "bold", "b": "bold", "em": "italic", "i": "italic", "u": "underline", "ins": "underline",
	"s": "strike", "del": "strike", "strike": "strike", "code": "code", "kbd": "code", "tt": "code",
	"mark": "highlight", "sub": "sub", "sup": "sup",
}

// inline converts inline nodes to runs. Images found inline are appended to
// images.
func (c *converter) inline(nodes []*html.Node, marks []string, href string, images *[]*content.Block) []content.Inline {
	var out []content.Inline
	for _, n := range nodes {
		switch n.Type {
		case html.TextNode:
			t := collapseSpace(n.Data)
			if t != "" {
				out = appendRun(out, content.Inline{Text: t, Marks: marks, Href: href})
			}
		case html.ElementNode:
			switch n.Data {
			case "br":
				out = appendRun(out, content.Inline{Text: "\n", Marks: marks, Href: href})
			case "img":
				if b := c.image(n, "", href); b != nil {
					*images = append(*images, b)
				}
			case "a":
				h := c.href(attrOf(n, "href"))
				if h == "" {
					h = href
				}
				out = append(out, c.inline(childNodes(n), marks, h, images)...)
			case "script", "style":
				if n.Data == "script" {
					c.script(n)
				}
			default:
				m := marks
				if mark, ok := markTags[n.Data]; ok && !contains(marks, mark) {
					m = append(append([]string{}, marks...), mark)
				} else if n.Data == "span" && boldStyle(attrOf(n, "style")) && !contains(marks, "bold") {
					m = append(append([]string{}, marks...), "bold")
				}
				out = append(out, c.inline(childNodes(n), m, href, images)...)
			}
		}
	}
	return mergeRuns(out)
}

func boldStyle(style string) bool {
	s := strings.ReplaceAll(strings.ToLower(style), " ", "")
	return strings.Contains(s, "font-weight:bold") || strings.Contains(s, "font-weight:700") || strings.Contains(s, "font-weight:800")
}

var hrefPattern = regexp.MustCompile(`^(https?://|mailto:|tel:|/|#)\S*$`)

// href normalizes a link: links to the old site become paths.
func (c *converter) href(h string) string {
	h = strings.TrimSpace(h)
	if h == "" {
		return ""
	}
	h = strings.ReplaceAll(h, " ", "%20")
	if u, err := url.Parse(h); err == nil && (u.Scheme == "http" || u.Scheme == "https") && c.hosts[strings.ToLower(u.Host)] {
		p := u.EscapedPath()
		if p == "" {
			p = "/"
		}
		if u.RawQuery != "" {
			p += "?" + u.RawQuery
		}
		if u.Fragment != "" {
			p += "#" + u.EscapedFragment()
		}
		h = p
	}
	if len(h) > 2048 || !hrefPattern.MatchString(h) {
		if !strings.HasPrefix(h, "javascript:") {
			c.note("a link with an unusable address was dropped (%s)", truncate(h, 60))
		}
		return ""
	}
	return h
}

// src normalizes an image source like href.
func (c *converter) src(s string) string {
	s = c.href(s)
	if strings.HasPrefix(s, "#") || strings.HasPrefix(s, "mailto:") || strings.HasPrefix(s, "tel:") {
		return ""
	}
	return s
}

// helpers

func childNodes(n *html.Node) []*html.Node {
	var out []*html.Node
	for ch := n.FirstChild; ch != nil; ch = ch.NextSibling {
		out = append(out, ch)
	}
	return out
}

func attrOf(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if a.Key == key {
			return a.Val
		}
	}
	return ""
}

func hasClass(n *html.Node, class string) bool {
	for _, c := range strings.Fields(attrOf(n, "class")) {
		if c == class {
			return true
		}
	}
	return false
}

func textOf(n *html.Node) string {
	var sb strings.Builder
	var walk func(*html.Node)
	walk = func(x *html.Node) {
		if x.Type == html.TextNode {
			sb.WriteString(x.Data)
		}
		for ch := x.FirstChild; ch != nil; ch = ch.NextSibling {
			walk(ch)
		}
	}
	walk(n)
	return sb.String()
}

func findFirst(n *html.Node, tag string) *html.Node {
	for ch := n.FirstChild; ch != nil; ch = ch.NextSibling {
		if ch.Type == html.ElementNode && ch.Data == tag {
			return ch
		}
		if f := findFirst(ch, tag); f != nil {
			return f
		}
	}
	return nil
}

func alignOf(n *html.Node) string {
	cls := attrOf(n, "class")
	style := strings.ReplaceAll(strings.ToLower(attrOf(n, "style")), " ", "")
	for _, a := range []string{"center", "right"} {
		if strings.Contains(cls, "has-text-align-"+a) || strings.Contains(style, "text-align:"+a) {
			return a
		}
	}
	return ""
}

var spaceRun = regexp.MustCompile(`[ \t\r\n\f]+`)

func collapseSpace(s string) string {
	return spaceRun.ReplaceAllString(strings.ReplaceAll(s, " ", " "), " ")
}

func appendRun(runs []content.Inline, r content.Inline) []content.Inline {
	return append(runs, r)
}

// mergeRuns joins neighbouring runs with the same marks and link.
func mergeRuns(runs []content.Inline) []content.Inline {
	var out []content.Inline
	for _, r := range runs {
		if r.Text == "" {
			continue
		}
		if k := len(out); k > 0 && out[k-1].Href == r.Href && sameMarks(out[k-1].Marks, r.Marks) {
			out[k-1].Text += r.Text
			continue
		}
		out = append(out, r)
	}
	return out
}

// trimRuns removes leading and trailing whitespace and line breaks and
// collapses spaces around line breaks.
func trimRuns(runs []content.Inline) []content.Inline {
	runs = mergeRuns(runs)
	for i := range runs {
		runs[i].Text = strings.ReplaceAll(strings.ReplaceAll(runs[i].Text, " \n", "\n"), "\n ", "\n")
	}
	for len(runs) > 0 {
		runs[0].Text = strings.TrimLeft(runs[0].Text, " \n")
		if runs[0].Text != "" {
			break
		}
		runs = runs[1:]
	}
	for len(runs) > 0 {
		k := len(runs) - 1
		runs[k].Text = strings.TrimRight(runs[k].Text, " \n")
		if runs[k].Text != "" {
			break
		}
		runs = runs[:k]
	}
	if len(runs) == 0 {
		return nil
	}
	return runs
}

func sameMarks(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for _, x := range a {
		if !contains(b, x) {
			return false
		}
	}
	return true
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func without(list []string, drop string) []string {
	var out []string
	for _, x := range list {
		if x != drop {
			out = append(out, x)
		}
	}
	return out
}

func truncate(s string, n int) string {
	if len([]rune(s)) <= n {
		return s
	}
	return string([]rune(s)[:n])
}

func firstLine(s string) string {
	s, _, _ = strings.Cut(s, "\n")
	return truncate(s, 160)
}

func renderNode(sb *strings.Builder, n *html.Node) {
	_ = html.Render(sb, n)
}
