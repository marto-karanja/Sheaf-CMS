package wpimport

import (
	"regexp"
	"strings"

	"golang.org/x/net/html"

	"github.com/marto-karanja/sheaf-cms/internal/content"
)

// converted is one post's body after conversion.
type converted struct {
	Doc     *content.Doc
	Notes   []string
	Unknown map[string]int
	Header  map[string]string // the publishing pipeline's comment header
	FAQ     []faqPair         // FAQPage JSON-LD that could not be matched to headings
	Dropped []string          // JSON-LD types removed because the renderer emits them
	Extra   []map[string]any  // other JSON-LD, kept as a field
}

type faqPair struct {
	Q string `json:"q"`
	A string `json:"a"`
}

// convertPost converts post_content to a document.
func (c *converter) convertPost(src string) *converted {
	src = c.preShortcodes(c.stripLeadingNote(src))
	var blocks []*content.Block
	if hasBlocks(src) {
		for _, b := range parseBlocks(src) {
			blocks = append(blocks, c.gutenberg(b, 0)...)
		}
	} else {
		blocks = c.convertHTML(src)
	}
	blocks = c.dropPluginShortcodes(blocks)
	out := &converted{Unknown: c.unknown, Header: c.header}
	blocks = c.applyJSONLD(blocks, out)
	out.Doc = content.NewDoc(blocks...)
	if err := content.Validate(out.Doc, nil); err != nil {
		// Should not happen: every block was validated on its own. Keep the
		// post importable by falling back to one html block.
		c.note("the converted document failed validation (%s); the post was kept as HTML", firstLine(err.Error()))
		out.Doc = content.NewDoc(c.htmlBlock(src, "wp-fallback"))
	}
	out.Notes = c.notes
	return out
}

var (
	captionRe = regexp.MustCompile(`(?s)\[caption[^\]]*\](.*?)\[/caption\]`)
	embedRe   = regexp.MustCompile(`\[embed\](\S+?)\[/embed\]`)
)

// preShortcodes rewrites the core shortcodes that have markup equivalents.
func (c *converter) preShortcodes(src string) string {
	src = captionRe.ReplaceAllStringFunc(src, func(m string) string {
		inner := captionRe.FindStringSubmatch(m)[1]
		// The caption text follows the image (or the link around it).
		cut := strings.LastIndex(inner, ">")
		if cut < 0 {
			return inner
		}
		return "<figure>" + inner[:cut+1] + "<figcaption>" + strings.TrimSpace(inner[cut+1:]) + "</figcaption></figure>"
	})
	return embedRe.ReplaceAllString(src, "\n\n$1\n\n")
}

// gutenberg converts one Gutenberg block.
func (c *converter) gutenberg(b *gbBlock, depth int) []*content.Block {
	switch b.Name {
	case "":
		return c.convertHTML(b.HTML())
	case "core/paragraph", "core/heading", "core/list", "core/quote", "core/pullquote", "core/table",
		"core/image", "core/code", "core/preformatted", "core/verse", "core/buttons", "core/button",
		"core/freeform", "core/media-text", "core/gallery", "core/audio", "core/video", "core/file":
		out := c.convertHTML(fullHTML(b))
		if b.Name == "core/image" {
			for _, x := range out {
				if x.Type == "image" {
					if w := attrInt(b.Attrs, "width", 0); w > 0 && x.Props["width"] == nil {
						x.Props["width"] = w
					}
					if h := attrInt(b.Attrs, "height", 0); h > 0 && x.Props["height"] == nil {
						x.Props["height"] = h
					}
				}
			}
		}
		if b.Name == "core/heading" {
			for _, x := range out {
				if x.Type == "heading" {
					lv := attrInt(b.Attrs, "level", 2)
					if lv < 2 {
						lv = 2
					}
					x.Props["level"] = lv
				}
			}
		}
		if b.Name == "core/gallery" || b.Name == "core/media-text" {
			c.note("%s was split into its images and text", strings.TrimPrefix(b.Name, "core/"))
		}
		return out
	case "core/list-item":
		return c.convertHTML("<ul>" + fullHTML(b) + "</ul>")
	case "core/separator":
		return []*content.Block{content.Divider()}
	case "core/spacer", "core/more", "core/nextpage", "core/comments", "core/latest-posts", "core/latest-comments",
		"core/post-title", "core/post-date", "core/search":
		if b.Name != "core/spacer" && b.Name != "core/more" {
			c.unknown[b.Name]++
		}
		return nil
	case "core/embed", "core-embed/youtube", "core-embed/vimeo":
		if u := attrString(b.Attrs, "url"); u != "" {
			if e := c.embedFromText(u); e != nil {
				return []*content.Block{e}
			}
			if strings.HasPrefix(u, "https://") {
				e := content.Embed(u, "")
				if content.Validate(content.NewDoc(e), nil) == nil {
					return []*content.Block{e}
				}
			}
		}
		return c.convertHTML(fullHTML(b))
	case "core/html":
		return c.coreHTML(fullHTML(b))
	case "core/shortcode":
		text := strings.TrimSpace(fullHTML(b))
		if e := c.embedFromText(text); e != nil {
			return []*content.Block{e}
		}
		c.shortcodeNote(text)
		return []*content.Block{content.Para(text)}
	case "core/group", "core/cover", "core/column", "core/details":
		var inner []*content.Block
		for _, ch := range b.Children() {
			inner = append(inner, c.gutenberg(ch, depth+1)...)
		}
		if b.Name == "core/details" {
			c.note("a details block was flattened")
		}
		if b.Name == "core/group" && styled(b.Attrs) && fitsCallout(inner) {
			return []*content.Block{content.Callout("info", "", inner...)}
		}
		return inner
	case "core/columns":
		cols := b.Children()
		var converted [][]*content.Block
		ok := len(cols) >= 2 && len(cols) <= 4
		for _, col := range cols {
			var inner []*content.Block
			for _, ch := range col.Children() {
				inner = append(inner, c.gutenberg(ch, depth+1)...)
			}
			for _, x := range inner {
				if x.Type == "columns" {
					ok = false
				}
			}
			converted = append(converted, inner)
		}
		if ok {
			layout := map[int]string{2: "1:1", 3: "1:1:1", 4: "1:1:1:1"}[len(cols)]
			blk := content.Columns(layout, converted...)
			if content.Validate(content.NewDoc(blk), nil) == nil {
				return []*content.Block{blk}
			}
		}
		var flat []*content.Block
		for _, x := range converted {
			flat = append(flat, x...)
		}
		return flat
	}
	// Plugin blocks: dynamic ones have no saved markup.
	c.unknown[b.Name]++
	src := strings.TrimSpace(fullHTML(b))
	if src == "" {
		c.note("dynamic block %s has no saved content and was dropped", b.Name)
		return nil
	}
	c.note("block %s was kept as HTML", b.Name)
	return []*content.Block{c.htmlBlock(src, b.Name)}
}

// coreHTML handles a Custom HTML block: JSON-LD is collected; if anything is
// left it stays an html block.
func (c *converter) coreHTML(src string) []*content.Block {
	var keep strings.Builder
	var sections []*content.Block
	for _, n := range parseFragment(src) {
		if n.Type == html.ElementNode && n.Data == "script" && strings.EqualFold(attrOf(n, "type"), "application/ld+json") {
			c.script(n)
			continue
		}
		if n.Type == html.ElementNode && n.Data == "form" {
			if sec := c.contactFormSection(n); sec != nil {
				sections = append(sections, sec)
				continue
			}
		}
		renderNode(&keep, n)
	}
	rest := strings.TrimSpace(keep.String())
	if rest == "" {
		return sections
	}
	return append(sections, c.htmlBlock(rest, "wp:html"))
}

// fullHTML is a block's markup with its children's markup in place.
func fullHTML(b *gbBlock) string {
	var sb strings.Builder
	for _, p := range b.Pieces {
		if p.Child != nil {
			sb.WriteString(fullHTML(p.Child))
		} else {
			sb.WriteString(p.HTML)
		}
	}
	return sb.String()
}

var calloutChildren = map[string]bool{"paragraph": true, "heading": true, "list": true, "image": true, "code": true, "button": true}

func fitsCallout(blocks []*content.Block) bool {
	if len(blocks) == 0 {
		return false
	}
	for _, b := range blocks {
		if !calloutChildren[b.Type] {
			return false
		}
	}
	return true
}

// applyJSONLD removes JSON-LD the renderer generates itself and turns
// FAQPage data into a faq section around the matching headings.
func (c *converter) applyJSONLD(blocks []*content.Block, out *converted) []*content.Block {
	for _, ld := range c.jsonld {
		typ := ldType(ld)
		switch typ {
		case "Article", "BlogPosting", "NewsArticle", "WebPage", "BreadcrumbList", "Organization", "WebSite", "Person":
			out.Dropped = append(out.Dropped, typ)
		case "FAQPage":
			pairs := faqPairs(ld)
			var ok bool
			var missing []faqPair
			blocks, missing, ok = wrapFAQ(blocks, pairs)
			if ok {
				out.Dropped = append(out.Dropped, typ)
				if len(missing) > 0 {
					out.FAQ = append(out.FAQ, missing...)
					c.note("%d FAQ schema questions are not on the page; kept as a field", len(missing))
				}
			} else if len(pairs) > 0 {
				out.FAQ = append(out.FAQ, pairs...)
				c.note("FAQ schema did not match the headings; kept as a field")
			}
		default:
			out.Extra = append(out.Extra, ld)
			c.note("%s JSON-LD kept as a field", typ)
		}
	}
	return blocks
}

func ldType(ld map[string]any) string {
	switch t := ld["@type"].(type) {
	case string:
		return t
	case []any:
		if len(t) > 0 {
			if s, ok := t[0].(string); ok {
				return s
			}
		}
	}
	return "Thing"
}

func faqPairs(ld map[string]any) []faqPair {
	var out []faqPair
	items, _ := ld["mainEntity"].([]any)
	for _, it := range items {
		q, _ := it.(map[string]any)
		if q == nil {
			continue
		}
		name, _ := q["name"].(string)
		var answer string
		if a, ok := q["acceptedAnswer"].(map[string]any); ok {
			answer, _ = a["text"].(string)
		}
		if name != "" {
			out = append(out, faqPair{Q: strings.TrimSpace(name), A: strings.TrimSpace(answer)})
		}
	}
	return out
}

// wrapFAQ wraps the run of question headings and their answers in a faq
// section. Questions may appear in any order; the run starts at the first
// question heading and ends at the next heading that is not a question and
// is at the same or a higher level. It succeeds when every question, or at
// least two, were found; schema questions left out are returned.
func wrapFAQ(blocks []*content.Block, pairs []faqPair) ([]*content.Block, []faqPair, bool) {
	if len(pairs) == 0 {
		return blocks, nil, false
	}
	want := map[string]int{}
	for i, p := range pairs {
		want[normQuestion(p.Q)] = i
	}
	found := map[int]bool{}
	start, end, level := -1, len(blocks), 0
	for i, b := range blocks {
		// The answers stop where the layout changes: columns or another
		// section, or a divider once every question has been seen.
		if start >= 0 && (b.Type == "columns" || b.Type == "section" || (b.Type == "divider" && len(found) == len(want))) {
			end = i
			break
		}
		if b.Type != "heading" {
			continue
		}
		lv := headingLevel(b)
		qi, isQ := want[normQuestion(content.InlineText(b.Content))]
		if start < 0 {
			if isQ {
				start, level = i, lv
				found[qi] = true
			}
			continue
		}
		if isQ && lv == level {
			found[qi] = true
			continue
		}
		// A reworded question among the answers ("?" at the same level,
		// below h2) is still part of the list.
		reworded := lv == level && lv >= 3 && strings.HasSuffix(strings.TrimSpace(content.InlineText(b.Content)), "?")
		if lv <= level && !reworded {
			end = i
			break
		}
	}
	if start < 0 || (len(found) < len(pairs) && len(found) < 2) {
		return blocks, nil, false
	}
	inner := blocks[start:end]
	for _, b := range inner {
		if b.Type == "columns" || b.Type == "section" {
			return blocks, nil, false
		}
	}
	var missing []faqPair
	for i, p := range pairs {
		if !found[i] {
			missing = append(missing, p)
		}
	}
	sec := content.Section("faq", "", nil, append([]*content.Block{}, inner...)...)
	out := append(append(append([]*content.Block{}, blocks[:start]...), sec), blocks[end:]...)
	return out, missing, true
}

var questionPrefix = regexp.MustCompile(`^(q\d*[.:)]|\d+[.)])\s*`)

func normQuestion(s string) string {
	s = strings.ToLower(strings.TrimSpace(collapseSpace(s)))
	s = questionPrefix.ReplaceAllString(s, "")
	// Schema text often drops the quotation marks the heading has.
	s = accents.Replace(quoteMarks.Replace(s))
	return strings.Trim(s, " ?:.")
}

// accents folds the Latin letters that schema text often writes plain.
var accents = strings.NewReplacer("á", "a", "à", "a", "â", "a", "ã", "a", "ä", "a", "å", "a", "ç", "c", "č", "c", "ć", "c",
	"é", "e", "è", "e", "ê", "e", "ë", "e", "í", "i", "ì", "i", "î", "i", "ï", "i", "ñ", "n", "ó", "o", "ò", "o", "ô", "o",
	"õ", "o", "ö", "o", "ø", "o", "ú", "u", "ù", "u", "û", "u", "ü", "u", "ý", "y", "š", "s", "ž", "z")

var quoteMarks = strings.NewReplacer(`"`, "", "'", "", "“", "", "”", "", "‘", "", "’", "")

func headingLevel(b *content.Block) int {
	switch v := b.Props["level"].(type) {
	case int:
		return v
	case float64:
		return int(v)
	}
	return 2
}
