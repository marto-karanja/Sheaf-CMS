package content

import (
	"encoding/json"
	"fmt"
	"html"
	"html/template"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"
)

// TOCItem is one table-of-contents entry (headings level 2 and 3).
type TOCItem struct {
	Level  int    `json:"level"`
	Text   string `json:"text"`
	Anchor string `json:"anchor"`
}

// Rendered is the output of Render.
type Rendered struct {
	HTML      string
	TOC       []TOCItem
	WordCount int
}

// SectionFunc renders a section block. inner is the already-rendered HTML of
// its children.
type SectionFunc func(kind, variant string, data map[string]any, inner template.HTML, b *Block) (template.HTML, error)

// RenderOptions configures Render.
type RenderOptions struct {
	Section  SectionFunc         // theme section templates; nil = generic markup
	Sanitize func(string) string // for html blocks; nil = escape the HTML instead
}

// Render turns a document into HTML. Text is always escaped; only html
// blocks pass through Sanitize.
func Render(d *Doc, opts RenderOptions) (*Rendered, error) {
	r := &renderer{opts: opts, anchors: map[string]int{}}
	if err := r.blocks(d.Blocks); err != nil {
		return nil, err
	}
	return &Rendered{HTML: r.sb.String(), TOC: r.toc, WordCount: r.words}, nil
}

type renderer struct {
	opts    RenderOptions
	sb      strings.Builder
	toc     []TOCItem
	anchors map[string]int
	words   int
}

func (r *renderer) w(s ...string) {
	for _, x := range s {
		r.sb.WriteString(x)
	}
}

func (r *renderer) blocks(list []*Block) error {
	for _, b := range list {
		if b == nil {
			continue
		}
		if err := r.block(b); err != nil {
			return err
		}
	}
	return nil
}

func (r *renderer) block(b *Block) error {
	p := b.Props
	switch b.Type {
	case "paragraph":
		if len(b.Content) == 0 {
			return nil
		}
		if a := str(p, "align"); a == "center" || a == "right" {
			r.w(`<p class="align-`, a, `">`)
		} else {
			r.w("<p>")
		}
		r.inline(b.Content)
		r.w("</p>\n")

	case "heading":
		level := clamp(num(p, "level", 2), 1, 6)
		text := InlineText(b.Content)
		anchor := str(p, "anchor")
		if anchor == "" {
			anchor = Slugify(text)
		}
		if anchor == "" {
			anchor = "section"
		}
		if n := r.anchors[anchor]; n > 0 {
			r.anchors[anchor] = n + 1
			anchor = anchor + "-" + strconv.Itoa(n+1)
		} else {
			r.anchors[anchor] = 1
		}
		if level == 2 || level == 3 {
			r.toc = append(r.toc, TOCItem{Level: level, Text: text, Anchor: anchor})
		}
		lv := strconv.Itoa(level)
		r.w("<h", lv, ` id="`, attr(anchor), `">`)
		r.inline(b.Content)
		r.w("</h", lv, ">\n")

	case "list":
		tag := "ul"
		if boolean(p, "ordered") {
			tag = "ol"
		}
		r.w("<", tag)
		if tag == "ol" {
			if s := num(p, "start", 1); s > 1 {
				r.w(` start="`, strconv.Itoa(s), `"`)
			}
		}
		r.w(">\n")
		if err := r.blocks(b.Children); err != nil {
			return err
		}
		r.w("</", tag, ">\n")

	case "list_item":
		r.w("<li>")
		r.inline(b.Content)
		if err := r.blocks(b.Children); err != nil {
			return err
		}
		r.w("</li>\n")

	case "quote":
		r.w("<blockquote>\n")
		if err := r.blocks(b.Children); err != nil {
			return err
		}
		if c := str(p, "cite"); c != "" {
			r.w("<cite>", esc(c), "</cite>\n")
		}
		r.w("</blockquote>\n")

	case "image":
		r.image(p)

	case "code":
		lang := str(p, "language")
		r.w("<pre><code")
		if lang != "" {
			r.w(` class="language-`, attr(lang), `"`)
		}
		r.w(">", esc(InlineText(b.Content)), "</code></pre>\n")

	case "callout":
		tone := str(p, "tone")
		if tone == "" {
			tone = "info"
		}
		r.w(`<aside class="callout callout--`, attr(tone), `">`, "\n")
		if t := str(p, "title"); t != "" {
			r.w(`<p class="callout__title">`, esc(t), "</p>\n")
			r.words += countWords(t)
		}
		if err := r.blocks(b.Children); err != nil {
			return err
		}
		r.w("</aside>\n")

	case "button":
		variant := str(p, "variant")
		if variant == "" {
			variant = "primary"
		}
		label := str(p, "label")
		r.words += countWords(label)
		r.w(`<p class="btn-row"><a class="btn btn--`, attr(variant), `" href="`, attr(str(p, "href")), `">`, esc(label), "</a></p>\n")

	case "divider":
		r.w("<hr>\n")

	case "table":
		r.table(p)

	case "columns":
		layout := strings.ReplaceAll(str(p, "layout"), ":", "-")
		if layout == "" {
			layout = "equal"
		}
		r.w(`<div class="cols cols--`, attr(layout), `">`, "\n")
		if err := r.blocks(b.Children); err != nil {
			return err
		}
		r.w("</div>\n")

	case "column":
		r.w(`<div class="col">`, "\n")
		if err := r.blocks(b.Children); err != nil {
			return err
		}
		r.w("</div>\n")

	case "html":
		h := str(p, "html")
		if r.opts.Sanitize != nil {
			r.w(r.opts.Sanitize(h), "\n")
		} else {
			r.w("<pre>", esc(h), "</pre>\n")
		}

	case "embed":
		r.embed(p)

	case "section":
		inner := &renderer{opts: r.opts, anchors: r.anchors}
		if err := inner.blocks(b.Children); err != nil {
			return err
		}
		r.toc = append(r.toc, inner.toc...)
		r.words += inner.words
		kind := str(p, "kind")
		variant := str(p, "variant")
		data, _ := p["data"].(map[string]any)
		r.words += countWords(dataText(data))
		if r.opts.Section != nil {
			out, err := r.opts.Section(kind, variant, data, template.HTML(inner.sb.String()), b)
			if err != nil {
				return fmt.Errorf("section %s (%s): %w", b.ID, kind, err)
			}
			r.w(string(out), "\n")
		} else {
			r.w(`<section class="section section--`, attr(kind), `">`, "\n", inner.sb.String(), "</section>\n")
		}

	default:
		return fmt.Errorf("block %s: cannot render type %q", b.ID, b.Type)
	}
	return nil
}

func (r *renderer) image(p map[string]any) {
	src, alt := str(p, "src"), str(p, "alt")
	caption, href := str(p, "caption"), str(p, "href")
	r.w("<figure>")
	if href != "" {
		r.w(`<a href="`, attr(href), `">`)
	}
	r.w(`<img src="`, attr(src), `" alt="`, attr(alt), `"`)
	if wd, ht := num(p, "width", 0), num(p, "height", 0); wd > 0 && ht > 0 {
		r.w(` width="`, strconv.Itoa(wd), `" height="`, strconv.Itoa(ht), `"`)
	}
	if boolean(p, "priority") {
		r.w(` fetchpriority="high"`)
	} else {
		r.w(` loading="lazy"`)
	}
	r.w(` decoding="async">`)
	if href != "" {
		r.w("</a>")
	}
	if caption != "" {
		r.w("<figcaption>", esc(caption), "</figcaption>")
		r.words += countWords(caption)
	}
	r.w("</figure>\n")
}

func (r *renderer) table(p map[string]any) {
	rows := decodeRows(p["rows"])
	header := boolean(p, "header_row")
	r.w(`<div class="table-wrap"><table>`)
	if c := str(p, "caption"); c != "" {
		r.w("<caption>", esc(c), "</caption>")
	}
	for i, row := range rows {
		if i == 0 && header {
			r.w("<thead><tr>")
			for _, cell := range row {
				r.w(`<th scope="col">`)
				r.inline(cell)
				r.w("</th>")
			}
			r.w("</tr></thead><tbody>")
			continue
		}
		if i == 0 {
			r.w("<tbody>")
		}
		r.w("<tr>")
		for _, cell := range row {
			r.w("<td>")
			r.inline(cell)
			r.w("</td>")
		}
		r.w("</tr>")
	}
	if len(rows) > 0 {
		r.w("</tbody>")
	}
	r.w("</table></div>\n")
}

var (
	youtubeRe = regexp.MustCompile(`^https://(?:www\.|m\.)?(?:youtube\.com/(?:watch\?(?:.*&)?v=|shorts/|embed/)|youtu\.be/)([A-Za-z0-9_-]{6,20})`)
	vimeoRe   = regexp.MustCompile(`^https://(?:www\.)?vimeo\.com/(\d{4,12})`)
)

func (r *renderer) embed(p map[string]any) {
	u, title := str(p, "url"), str(p, "title")
	if title == "" {
		title = "Embedded video"
	}
	var src string
	if m := youtubeRe.FindStringSubmatch(u); m != nil {
		src = "https://www.youtube-nocookie.com/embed/" + m[1]
	} else if m := vimeoRe.FindStringSubmatch(u); m != nil {
		src = "https://player.vimeo.com/video/" + m[1] + "?dnt=1"
	}
	if src == "" {
		label := str(p, "title")
		if label == "" {
			if pu, err := url.Parse(u); err == nil {
				label = pu.Host + pu.Path
			} else {
				label = u
			}
		}
		r.w(`<p class="embed-link"><a href="`, attr(u), `">`, esc(label), "</a></p>\n")
		return
	}
	r.w(`<div class="embed embed--video"><iframe src="`, attr(src), `" title="`, attr(title),
		`" loading="lazy" allow="accelerometer; encrypted-media; picture-in-picture; fullscreen" allowfullscreen></iframe></div>`, "\n")
}

var markTags = []struct{ mark, tag string }{
	{"code", "code"}, {"bold", "strong"}, {"italic", "em"}, {"underline", "u"},
	{"strike", "s"}, {"highlight", "mark"}, {"sub", "sub"}, {"sup", "sup"},
}

func (r *renderer) inline(runs []Inline) {
	for _, run := range runs {
		r.words += countWords(run.Text)
		if run.Href != "" {
			r.w(`<a href="`, attr(run.Href), `">`)
		}
		var open []string
		for _, mt := range markTags {
			if contains(run.Marks, mt.mark) {
				r.w("<", mt.tag, ">")
				open = append(open, mt.tag)
			}
		}
		r.w(strings.ReplaceAll(esc(run.Text), "\n", "<br>"))
		for i := len(open) - 1; i >= 0; i-- {
			r.w("</", open[i], ">")
		}
		if run.Href != "" {
			r.w("</a>")
		}
	}
}

func decodeRows(v any) [][][]Inline {
	data, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	var rows [][][]Inline
	if err := json.Unmarshal(data, &rows); err != nil {
		return nil
	}
	return rows
}

func dataText(m map[string]any) string {
	var parts []string
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		switch v := m[k].(type) {
		case string:
			if !strings.Contains(k, "href") && !strings.Contains(k, "url") && !strings.Contains(k, "src") {
				parts = append(parts, v)
			}
		case map[string]any:
			parts = append(parts, dataText(v))
		case []any:
			for _, item := range v {
				if im, ok := item.(map[string]any); ok {
					parts = append(parts, dataText(im))
				} else if s, ok := item.(string); ok {
					parts = append(parts, s)
				}
			}
		}
	}
	return strings.Join(parts, " ")
}

func esc(s string) string  { return html.EscapeString(s) }
func attr(s string) string { return html.EscapeString(s) }

func str(p map[string]any, k string) string {
	s, _ := p[k].(string)
	return s
}

func boolean(p map[string]any, k string) bool {
	b, _ := p[k].(bool)
	return b
}

func num(p map[string]any, k string, def int) int {
	if f, ok := toFloat(p[k]); ok {
		return int(f)
	}
	return def
}

func clamp(v, lo, hi int) int { return max(lo, min(hi, v)) }

func countWords(s string) int { return len(strings.Fields(s)) }

// Slugify makes a URL slug or anchor from text: lowercase letters and digits
// (any script) joined by single hyphens, at most 80 bytes.
func Slugify(s string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(s) {
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			if dash && b.Len() > 0 {
				b.WriteByte('-')
			}
			dash = false
			b.WriteRune(r)
		case r == '\'' || r == '’':
			// drop apostrophes: "don't" -> "dont"
		default:
			dash = true
		}
		if b.Len() >= 80 {
			break
		}
	}
	return strings.Trim(b.String(), "-")
}
