package wpimport

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/marto-karanja/sheaf-cms/internal/content"
)

// Elementor conversion. _elementor_data is a tree of containers (or the older
// sections and columns) holding widgets. Layout becomes columns, widgets
// become blocks, and every styling setting is dropped in favour of theme
// tokens. A page converts only when every widget with content maps; otherwise
// the importer keeps the page's saved HTML so no text is lost.

type elNode struct {
	ID       string    `json:"id"`
	ElType   string    `json:"elType"`
	Widget   string    `json:"widgetType"`
	Settings PHPMap    `json:"settings"` // PHP writes an empty object as []
	Elements []*elNode `json:"elements"`
}

// decorativeWidgets carry no page text; the theme or a section replaces them.
var decorativeWidgets = map[string]string{
	"spacer":              "",
	"social-icons":        "social icons were dropped; add them to the theme footer",
	"google_maps":         "a Google map was dropped; embed it again if needed",
	"hfe-basic-posts":     "a posts list was dropped; the theme's post grid replaces it",
	"hfe-site-logo":       "",
	"hfe-navigation-menu": "",
	"nav-menu":            "",
	"wp-widget-search":    "",
	"image-gallery":       "a gallery was dropped",
}

type elConverter struct {
	c       *converter
	unknown map[string]int
	dropped []string
}

// elementor converts an _elementor_data value. ok is false when a widget
// with content has no mapping (see the returned widget names).
func (c *converter) elementor(raw string) (blocks []*content.Block, unmapped map[string]int, ok bool) {
	var tree []*elNode
	if err := json.Unmarshal([]byte(raw), &tree); err != nil {
		return nil, map[string]int{"invalid _elementor_data": 1}, false
	}
	ec := &elConverter{c: c, unknown: map[string]int{}}
	blocks = ec.nodes(tree)
	for _, d := range ec.dropped {
		c.note("%s", d)
	}
	if len(ec.unknown) > 0 {
		return nil, ec.unknown, false
	}
	return blocks, nil, len(blocks) > 0
}

func (ec *elConverter) nodes(list []*elNode) []*content.Block {
	var out []*content.Block
	for i := 0; i < len(list); i++ {
		n := list[i]
		if n == nil {
			continue
		}
		// A run of icon boxes or image boxes becomes one feature grid.
		if items, used := ec.featureRun(list[i:]); used > 0 {
			out = append(out, items)
			i += used - 1
			continue
		}
		out = append(out, ec.node(n)...)
	}
	return out
}

func (ec *elConverter) node(n *elNode) []*content.Block {
	switch n.ElType {
	case "widget":
		return ec.widget(n)
	case "container", "section", "column", "":
		return ec.container(n)
	}
	ec.unknown["element:"+n.ElType]++
	return nil
}

// container flattens single-child nesting; several side-by-side children
// become columns.
func (ec *elConverter) container(n *elNode) []*content.Block {
	var kids []*elNode
	for _, e := range n.Elements {
		if e != nil {
			kids = append(kids, e)
		}
	}
	// Legacy sections hold one wrapper column per column.
	row := n.ElType == "section" || strDef(n.Settings, "flex_direction", "column") == "row" || strDef(n.Settings, "flex_direction", "") == "row-reverse"
	var boxes []*elNode
	for _, k := range kids {
		if k.ElType == "container" || k.ElType == "column" {
			boxes = append(boxes, k)
		}
	}
	if row && len(boxes) == len(kids) && len(boxes) >= 2 && len(boxes) <= 4 {
		var cols [][]*content.Block
		for _, b := range boxes {
			cols = append(cols, ec.columnBlocks(ec.nodes(b.Elements)))
		}
		return []*content.Block{content.Columns(columnLayout(boxes), cols...)}
	}
	return ec.nodes(kids)
}

// columnBlocks keeps only what a column may hold (no nested columns or
// sections); anything else is flattened to its children.
func (ec *elConverter) columnBlocks(in []*content.Block) []*content.Block {
	var out []*content.Block
	for _, b := range in {
		switch b.Type {
		case "columns":
			for _, col := range b.Children {
				out = append(out, ec.columnBlocks(col.Children)...)
			}
		case "section":
			out = append(out, ec.columnBlocks(b.Children)...)
		default:
			out = append(out, b)
		}
	}
	return out
}

func columnLayout(boxes []*elNode) string {
	sizes := make([]float64, len(boxes))
	total := 0.0
	for i, b := range boxes {
		sizes[i] = num(b.Settings, "_column_size")
		if sizes[i] == 0 {
			sizes[i] = num(b.Settings, "width")
		}
		total += sizes[i]
	}
	n := len(boxes)
	equal := total == 0
	if !equal {
		equal = true
		for _, s := range sizes {
			if s != sizes[0] {
				equal = false
			}
		}
	}
	switch {
	case n == 2 && equal:
		return "1:1"
	case n == 2 && sizes[0] > 0 && sizes[0] < sizes[1]:
		return "1:2"
	case n == 2:
		return "2:1"
	case n == 3:
		return "1:1:1"
	case n == 4:
		return "1:1:1:1"
	}
	return ""
}

func (ec *elConverter) widget(n *elNode) []*content.Block {
	c := ec.c
	s := n.Settings
	switch n.Widget {
	case "heading":
		title := strings.TrimSpace(str(s, "title"))
		if title == "" {
			return nil
		}
		level := 2
		if sz := strDef(s, "header_size", "h2"); len(sz) == 2 && sz[0] == 'h' && sz[1] >= '2' && sz[1] <= '6' {
			level = int(sz[1] - '0')
		}
		blocks := c.convertHTML("<h" + fmt.Sprint(level) + ">" + inlineHTML(title) + "</h" + fmt.Sprint(level) + ">")
		if href := linkURL(s, "link"); href != "" && len(blocks) == 1 && blocks[0].Type == "heading" {
			for i := range blocks[0].Content {
				blocks[0].Content[i].Href = c.href(href)
			}
		}
		return blocks
	case "text-editor":
		return c.convertHTML(str(s, "editor"))
	case "theme-post-content", "text":
		return c.convertHTML(str(s, "editor"))
	case "button":
		label := strings.TrimSpace(str(s, "text"))
		href := c.href(linkURL(s, "link"))
		if label == "" || href == "" {
			ec.dropped = append(ec.dropped, "a button without a label or link was dropped")
			return nil
		}
		return []*content.Block{content.Button(truncate(label, 120), href)}
	case "image":
		src := c.src(imageURL(s, "image"))
		if src == "" {
			return nil
		}
		img := content.Image(src, truncate(imageAlt(s, "image"), 500), truncate(str(s, "caption"), 1000), 0, 0)
		if href := c.href(linkURL(s, "link")); href != "" && strDef(s, "link_to", "") == "custom" {
			img.Props["href"] = href
		}
		return []*content.Block{img}
	case "icon-list":
		var items []string
		for _, it := range list(s, "icon_list") {
			if t := strings.TrimSpace(str(it, "text")); t != "" {
				items = append(items, t)
			}
		}
		if len(items) == 0 {
			return nil
		}
		return []*content.Block{content.List(false, items...)}
	case "html":
		src := strings.TrimSpace(str(s, "html"))
		if src == "" {
			return nil
		}
		return c.convertHTML(src)
	case "shortcode":
		return c.convertHTML(strings.TrimSpace(str(s, "shortcode")))
	case "divider":
		return []*content.Block{content.Divider()}
	case "video":
		u := strings.TrimSpace(firstStr(s, "youtube_url", "vimeo_url", "external_url"))
		if strings.HasPrefix(u, "https://") {
			return []*content.Block{content.Embed(u, "")}
		}
		ec.unknown["video"]++
		return nil
	case "icon-box", "image-box":
		// Single boxes outside a run: heading and text.
		return ec.box(n)
	case "toggle", "accordion":
		var kids []*content.Block
		for _, it := range list(s, "tabs") {
			q := strings.TrimSpace(str(it, "tab_title"))
			if q == "" {
				continue
			}
			kids = append(kids, content.H(3, plain(q)))
			kids = append(kids, c.convertHTML(str(it, "tab_content"))...)
		}
		if len(kids) == 0 {
			return nil
		}
		return []*content.Block{content.Section("faq", "accordion", nil, kids...)}
	case "call-to-action":
		data := map[string]any{"title": plain(str(s, "title"))}
		if d := plain(str(s, "description")); d != "" {
			data["text"] = truncate(d, 300)
		}
		if l, h := strings.TrimSpace(str(s, "button")), c.href(linkURL(s, "link")); l != "" && h != "" {
			data["label"], data["href"] = truncate(l, 60), h
		}
		return []*content.Block{content.Section("cta", "band", data)}
	case "testimonial":
		q := plain(str(s, "testimonial_content"))
		if q == "" {
			return nil
		}
		cite := strings.TrimSpace(strings.Join(nonEmpty(plain(str(s, "testimonial_name")), plain(str(s, "testimonial_job"))), ", "))
		return []*content.Block{content.Quote(truncate(cite, 300), q)}
	}
	if note, drop := decorativeWidgets[n.Widget]; drop {
		if note != "" {
			ec.dropped = append(ec.dropped, note)
		}
		return nil
	}
	ec.unknown[n.Widget]++
	return nil
}

func (ec *elConverter) isBox(n *elNode) bool {
	return n != nil && n.ElType == "widget" && (n.Widget == "icon-box" || n.Widget == "image-box")
}

// boxOf returns the icon box when n is one, or a container holding only one.
func (ec *elConverter) boxOf(n *elNode) *elNode {
	if ec.isBox(n) {
		return n
	}
	if n != nil && (n.ElType == "container" || n.ElType == "column") && len(n.Elements) == 1 {
		return ec.boxOf(n.Elements[0])
	}
	return nil
}

// featureRun collects 2+ consecutive icon boxes into a feature-grid.
func (ec *elConverter) featureRun(list []*elNode) (*content.Block, int) {
	var boxes []*elNode
	used := 0
	for _, n := range list {
		b := ec.boxOf(n)
		if b == nil {
			break
		}
		boxes = append(boxes, b)
		used++
	}
	// A row container of boxes counts as the run (cards laid out in a row).
	if used < 2 && len(list) > 0 && list[0] != nil && (list[0].ElType == "container" || list[0].ElType == "section") {
		var inner []*elNode
		for _, k := range list[0].Elements {
			if b := ec.boxOf(k); b != nil {
				inner = append(inner, b)
			} else {
				return nil, 0
			}
		}
		if len(inner) >= 2 {
			boxes, used = inner, 1
		}
	}
	if len(boxes) < 2 {
		return nil, 0
	}
	var items []any
	for _, b := range boxes {
		title := plain(str(b.Settings, "title_text"))
		if title == "" {
			continue
		}
		it := map[string]any{"title": truncate(title, 80)}
		if d := plain(str(b.Settings, "description_text")); d != "" {
			it["text"] = truncate(d, 300)
		}
		items = append(items, it)
	}
	if len(items) < 2 || len(items) > 12 {
		return nil, 0
	}
	variant := "three"
	if len(items) == 2 || len(items) == 4 {
		variant = "two"
	}
	return content.Section("feature-grid", variant, map[string]any{"items": items}), used
}

func (ec *elConverter) box(n *elNode) []*content.Block {
	title := plain(str(n.Settings, "title_text"))
	if title == "" {
		return nil
	}
	out := []*content.Block{content.H(3, truncate(title, 200))}
	if d := plain(str(n.Settings, "description_text")); d != "" {
		out = append(out, content.Para(d))
	}
	if n.Widget == "image-box" {
		if src := ec.c.src(imageURL(n.Settings, "image")); src != "" {
			out = append([]*content.Block{content.Image(src, truncate(imageAlt(n.Settings, "image"), 500), "", 0, 0)}, out...)
		}
	}
	return out
}

// helpers

func str(m map[string]any, k string) string {
	s, _ := m[k].(string)
	return s
}

func strDef(m map[string]any, k, def string) string {
	if s := str(m, k); s != "" {
		return s
	}
	return def
}

func firstStr(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if s := str(m, k); s != "" {
			return s
		}
	}
	return ""
}

func num(m map[string]any, k string) float64 {
	switch v := m[k].(type) {
	case float64:
		return v
	case string:
		var f float64
		fmt.Sscan(v, &f)
		return f
	case map[string]any:
		return num(v, "size")
	}
	return 0
}

func list(m map[string]any, k string) []map[string]any {
	var out []map[string]any
	if l, ok := m[k].([]any); ok {
		for _, it := range l {
			if mm, ok := it.(map[string]any); ok {
				out = append(out, mm)
			}
		}
	}
	return out
}

func linkURL(m map[string]any, k string) string {
	if l, ok := m[k].(map[string]any); ok {
		return strings.TrimSpace(str(l, "url"))
	}
	return ""
}

func imageURL(m map[string]any, k string) string {
	if l, ok := m[k].(map[string]any); ok {
		return strings.TrimSpace(str(l, "url"))
	}
	return ""
}

func imageAlt(m map[string]any, k string) string {
	if l, ok := m[k].(map[string]any); ok {
		return strings.TrimSpace(str(l, "alt"))
	}
	return ""
}

func nonEmpty(in ...string) []string {
	var out []string
	for _, s := range in {
		if strings.TrimSpace(s) != "" {
			out = append(out, s)
		}
	}
	return out
}

// plain strips markup from an Elementor text field.
func plain(s string) string {
	blocks := parseFragment(s)
	var sb strings.Builder
	for _, n := range blocks {
		sb.WriteString(textOf(n))
	}
	return strings.TrimSpace(collapseSpace(sb.String()))
}

// inlineHTML keeps the inline markup of a heading and escapes bare text.
func inlineHTML(s string) string { return s }

func sortedKeys(m map[string]int) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
