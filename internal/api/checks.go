package api

import (
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/marto-karanja/sheaf-cms/internal/content"
	"github.com/marto-karanja/sheaf-cms/internal/site"
)

// Check is one audit_page result. Fix, when present, is a list of ops that
// apply_ops accepts as they are.
type Check struct {
	ID       string       `json:"id"`
	OK       bool         `json:"ok"`
	Severity string       `json:"severity"` // error, warning, info
	Message  string       `json:"message"`
	Blocks   []string     `json:"blocks,omitempty"`
	Fix      []content.Op `json:"fix,omitempty"`
	Hint     string       `json:"hint,omitempty"`
}

func auditPage(c *call, args json.RawMessage) (map[string]any, error) {
	var a struct {
		siteArg
		ID   int64  `json:"id"`
		Slug string `json:"slug"`
		URL  string `json:"url"`
	}
	if err := decode(args, &a); err != nil {
		return nil, err
	}
	e, err := c.entryRef(a.ID, a.Slug, a.URL)
	if err != nil {
		return nil, err
	}
	fields, _ := c.st.Store.EntryFields(c.ctx, e.ID)
	var kw string
	if raw := fields["focus_keyword"]; raw != "" {
		_ = json.Unmarshal([]byte(raw), &kw)
	}
	checks := checkEntry(e, c.st.Store.Settings().Title, c.base(), strings.ToLower(strings.TrimSpace(kw)))
	failed := 0
	for _, ch := range checks {
		if !ch.OK {
			failed++
		}
	}
	return map[string]any{"id": e.ID, "version": e.Version, "url": c.base() + c.st.Store.Permalink(e),
		"passed": len(checks) - failed, "failed": failed, "checks": checks,
		"note": "Send a check's fix as ops to apply_ops with base_version " + fmt.Sprint(e.Version) + "."}, nil
}

// checkEntry runs the editor's SEO checks (editor/src/seo.js) on the server.
func checkEntry(e *site.Entry, siteTitle, origin, kw string) []Check {
	var out []Check
	add := func(ch Check) {
		if ch.Severity == "" {
			ch.Severity = "warning"
		}
		out = append(out, ch)
	}
	title := e.SEO.Title
	if title == "" {
		title = e.Title
		if siteTitle != "" {
			title += " – " + siteTitle
		}
	}
	tl := utf8.RuneCountInString(title)
	add(Check{ID: "title_length", OK: tl >= 30 && tl <= 60, Message: fmt.Sprintf("SEO title is %d characters (aim for 30-60): %q", tl, title),
		Hint: "Set seo.title with set_seo when the entry title does not fit."})

	var firstPara string
	var words int
	var allText strings.Builder
	type head struct {
		id    string
		level int
		text  string
	}
	var heads []head
	var noAlt, imgs, internal, external, h1 int
	var emptyParas []string
	var noAltIDs []string
	var h1IDs []string
	seenHead := map[string]string{}
	var dupHeads []string
	e.Doc.Walk(func(b *content.Block, _ int) bool {
		t := content.InlineText(b.Content)
		if strings.TrimSpace(t) != "" {
			words += len(strings.Fields(t))
			allText.WriteString(" " + strings.ToLower(t))
		}
		switch b.Type {
		case "paragraph":
			if strings.TrimSpace(t) == "" && b.Props["align"] == nil {
				emptyParas = append(emptyParas, b.ID)
			} else if firstPara == "" {
				firstPara = t
			}
		case "heading":
			lvl := 2
			if f, ok := b.Props["level"].(float64); ok {
				lvl = int(f)
			}
			heads = append(heads, head{b.ID, lvl, t})
			if lvl == 1 {
				h1++
				h1IDs = append(h1IDs, b.ID)
			}
			key := strings.ToLower(strings.TrimSpace(t))
			if prev, ok := seenHead[key]; ok && key != "" {
				dupHeads = append(dupHeads, prev, b.ID)
			}
			seenHead[key] = b.ID
		case "image":
			imgs++
			if alt, _ := b.Props["alt"].(string); strings.TrimSpace(alt) == "" {
				noAlt++
				noAltIDs = append(noAltIDs, b.ID)
			}
		}
		for _, r := range b.Content {
			switch {
			case r.Href == "":
			case strings.HasPrefix(r.Href, "/") || strings.HasPrefix(r.Href, "#") || (origin != "" && strings.HasPrefix(r.Href, origin)):
				internal++
			case strings.HasPrefix(r.Href, "http"):
				external++
			}
		}
		return true
	})

	desc := e.SEO.Description
	if desc == "" {
		desc = e.Excerpt
	}
	dl := utf8.RuneCountInString(desc)
	descCheck := Check{ID: "description_length", OK: dl >= 70 && dl <= 160, Message: fmt.Sprintf("Meta description is %d characters (aim for 70-160)", dl)}
	if e.SEO.Description == "" {
		descCheck.OK = false
		descCheck.Message = "No meta description; search engines will pick text from the page"
		if s := content.Truncate(firstNonEmpty(e.Excerpt, firstPara), 155); utf8.RuneCountInString(s) >= 70 {
			descCheck.Fix = []content.Op{{Op: "set_meta", Meta: &content.MetaPatch{SEO: &content.SEOPatch{Description: &s}}}}
			descCheck.Hint = "The fix uses the opening text; a written description usually does better."
		} else {
			descCheck.Hint = "Write a 70-160 character description and send it with set_seo."
		}
	}
	add(descCheck)

	if e.Type == "post" {
		add(Check{ID: "word_count", OK: words >= 300, Message: fmt.Sprintf("%d words (aim for at least 300)", words), Severity: "info"})
	}
	h1Check := Check{ID: "single_h1", OK: h1 == 0, Severity: "error", Message: "No extra H1 in the body", Blocks: h1IDs}
	if h1 > 0 {
		h1Check.Message = fmt.Sprintf("The body has %d H1 heading(s); the title is already the H1", h1)
		for _, id := range h1IDs {
			h1Check.Fix = append(h1Check.Fix, content.Op{Op: "update_block", ID: id, Props: map[string]any{"level": 2}})
		}
	}
	add(h1Check)

	order := Check{ID: "heading_order", OK: true, Message: "Heading levels are in order"}
	prev := 1
	for _, h := range heads {
		lvl := h.level
		if lvl == 1 {
			lvl = 2 // counted by single_h1
		}
		if lvl > prev+1 {
			order.OK = false
			order.Blocks = append(order.Blocks, h.id)
			order.Fix = append(order.Fix, content.Op{Op: "update_block", ID: h.id, Props: map[string]any{"level": prev + 1}})
			lvl = prev + 1
		}
		prev = lvl
	}
	if !order.OK {
		order.Message = fmt.Sprintf("%d heading(s) skip a level (e.g. H2 to H4)", len(order.Blocks))
	}
	add(order)

	altCheck := Check{ID: "image_alt", OK: noAlt == 0, Severity: "error", Message: fmt.Sprintf("All %d images have alt text", imgs), Blocks: noAltIDs}
	if noAlt > 0 {
		altCheck.Message = fmt.Sprintf("%d of %d images have no alt text", noAlt, imgs)
		altCheck.Hint = "Describe each image: update_block with props {\"alt\": \"...\"}."
	}
	add(altCheck)
	add(Check{ID: "internal_links", OK: internal > 0, Message: fmt.Sprintf("%d internal and %d external links", internal, external),
		Hint: "Link to related entries (search_entries) where it helps readers."})
	if len(dupHeads) > 0 {
		add(Check{ID: "duplicate_headings", OK: false, Severity: "info", Message: "Some headings repeat the same text", Blocks: dupHeads})
	}
	if len(emptyParas) > 0 {
		ch := Check{ID: "empty_paragraphs", OK: false, Severity: "info", Message: fmt.Sprintf("%d empty paragraph(s)", len(emptyParas)), Blocks: emptyParas}
		for _, id := range emptyParas {
			ch.Fix = append(ch.Fix, content.Op{Op: "delete_block", ID: id})
		}
		add(ch)
	}
	robots := strings.ToLower(e.SEO.Robots)
	add(Check{ID: "indexable", OK: !strings.Contains(robots, "noindex"), Severity: "error",
		Message: map[bool]string{true: "Page can be indexed", false: "Page is set to noindex"}[!strings.Contains(robots, "noindex")]})

	if kw == "" {
		add(Check{ID: "focus_keyword", OK: false, Severity: "info", Message: "No focus keyword set (entry field focus_keyword)"})
	} else {
		has := func(s string) bool { return strings.Contains(strings.ToLower(s), kw) }
		add(Check{ID: "keyword_title", OK: has(title), Message: "Focus keyword in the SEO title"})
		add(Check{ID: "keyword_description", OK: has(desc), Message: "Focus keyword in the meta description"})
		add(Check{ID: "keyword_slug", OK: has(strings.ReplaceAll(e.Slug, "-", " ")) || has(e.Slug), Message: "Focus keyword in the URL slug"})
		add(Check{ID: "keyword_intro", OK: has(firstPara), Message: "Focus keyword in the first paragraph"})
		inH2 := false
		for _, h := range heads {
			if h.level == 2 && has(h.text) {
				inH2 = true
			}
		}
		add(Check{ID: "keyword_h2", OK: inH2, Message: "Focus keyword in an H2 heading"})
		n := strings.Count(allText.String(), kw)
		density := 0.0
		if words > 0 {
			density = float64(n*len(strings.Fields(kw))*100) / float64(words)
		}
		add(Check{ID: "keyword_density", OK: density >= 0.3 && density <= 3, Severity: "info",
			Message: fmt.Sprintf("Keyword density %.1f%% (%d uses)", density, n)})
	}
	return out
}

func firstNonEmpty(v ...string) string {
	for _, s := range v {
		if strings.TrimSpace(s) != "" {
			return s
		}
	}
	return ""
}
