package content

import (
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// TypeSpec describes one block type.
type TypeSpec struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Inline      bool            `json:"inline_content"`     // takes Content runs
	Children    []string        `json:"children,omitempty"` // allowed child types
	Props       json.RawMessage `json:"props"`              // JSON Schema

	props *Schema
}

// Marks allowed on inline runs.
var Marks = []string{"bold", "italic", "underline", "strike", "code", "highlight", "sub", "sup", "link"}

// CoreSections is the standard section library. Themes choose which of these
// they render specially; the rest fall back to the "content" rendering.
var CoreSections = []string{"hero", "feature-grid", "cta", "faq", "pricing", "testimonials", "comparison-table", "logo-strip", "stats", "content", "tool", "contact"}

const inlineSchema = `{"type":"object","additionalProperties":false,"properties":{
  "text":{"type":"string","maxLength":20000},
  "marks":{"type":"array","items":{"type":"string","enum":["bold","italic","underline","strike","code","highlight","sub","sup","link"]}},
  "href":{"type":"string","maxLength":2048,"pattern":"^(https?://|mailto:|tel:|/|#)\\S*$"}}}`

var (
	flowTypes   = []string{"paragraph", "heading", "list", "quote", "image", "code", "callout", "button", "divider", "table", "columns", "html", "embed"}
	rootTypes   = append(append([]string{}, flowTypes...), "section")
	columnTypes = without(flowTypes, "columns")
	richTypes   = []string{"paragraph", "heading", "list", "image", "code", "button"}
)

var specList = []TypeSpec{
	{Name: "paragraph", Description: "A paragraph of rich text.", Inline: true,
		Props: raw(`{"type":"object","additionalProperties":false,"properties":{"align":{"type":"string","enum":["left","center","right"]}}}`)},
	{Name: "heading", Description: "A section heading. Levels 2-3 appear in the table of contents; the entry title is the only h1.", Inline: true,
		Props: raw(`{"type":"object","additionalProperties":false,"required":["level"],"properties":{"level":{"type":"integer","minimum":1,"maximum":6},"anchor":{"type":"string","pattern":"^[a-z0-9][a-z0-9-]{0,63}$"}}}`)},
	{Name: "list", Description: "A bulleted or numbered list of list_item blocks.", Children: []string{"list_item"},
		Props: raw(`{"type":"object","additionalProperties":false,"properties":{"ordered":{"type":"boolean"},"start":{"type":"integer","minimum":1}}}`)},
	{Name: "list_item", Description: "One list item; may hold a nested list.", Inline: true, Children: []string{"list"},
		Props: raw(`{"type":"object","additionalProperties":false,"properties":{"checked":{"type":"boolean"}}}`)},
	{Name: "quote", Description: "A block quotation.", Children: []string{"paragraph", "list", "heading"},
		Props: raw(`{"type":"object","additionalProperties":false,"properties":{"cite":{"type":"string","maxLength":300}}}`)},
	{Name: "image", Description: "An image with optional caption and link.",
		Props: raw(`{"type":"object","additionalProperties":false,"required":["src","alt"],"properties":{
		  "src":{"type":"string","minLength":1,"maxLength":2048},
		  "alt":{"type":"string","maxLength":500,"description":"Describe the image; empty only for decorative images."},
		  "caption":{"type":"string","maxLength":1000},
		  "width":{"type":"integer","minimum":1},"height":{"type":"integer","minimum":1},
		  "media_id":{"type":"string"},
		  "href":{"type":"string","maxLength":2048,"pattern":"^(https?://|/)\\S*$"},
		  "priority":{"type":"boolean","description":"Load eagerly (above the fold)."}}}`)},
	{Name: "code", Description: "Preformatted code; content is plain text (marks ignored).", Inline: true,
		Props: raw(`{"type":"object","additionalProperties":false,"properties":{"language":{"type":"string","pattern":"^[a-z0-9+#-]{0,32}$"}}}`)},
	{Name: "callout", Description: "A highlighted note.", Children: richTypes,
		Props: raw(`{"type":"object","additionalProperties":false,"properties":{"tone":{"type":"string","enum":["info","tip","warning","danger"]},"title":{"type":"string","maxLength":200}}}`)},
	{Name: "button", Description: "A call-to-action link styled as a button.",
		Props: raw(`{"type":"object","additionalProperties":false,"required":["label","href"],"properties":{
		  "label":{"type":"string","minLength":1,"maxLength":120},
		  "href":{"type":"string","maxLength":2048,"pattern":"^(https?://|mailto:|tel:|/|#)\\S*$"},
		  "variant":{"type":"string","enum":["primary","secondary"]}}}`)},
	{Name: "divider", Description: "A thematic break.",
		Props: raw(`{"type":"object","additionalProperties":false,"properties":{}}`)},
	{Name: "table", Description: "A table; rows is an array of rows, each an array of cells, each an array of inline runs.",
		Props: raw(`{"type":"object","additionalProperties":false,"required":["rows"],"properties":{
		  "header_row":{"type":"boolean"},
		  "caption":{"type":"string","maxLength":300},
		  "rows":{"type":"array","maxItems":1000,"items":{"type":"array","maxItems":30,"items":{"type":"array","maxItems":50,"items":` + inlineSchema + `}}}}}`)},
	{Name: "columns", Description: "Side-by-side columns (column blocks).", Children: []string{"column"},
		Props: raw(`{"type":"object","additionalProperties":false,"properties":{"layout":{"type":"string","enum":["1:1","1:2","2:1","1:1:1","1:1:1:1"]}}}`)},
	{Name: "column", Description: "One column inside columns.", Children: columnTypes,
		Props: raw(`{"type":"object","additionalProperties":false,"properties":{}}`)},
	{Name: "html", Description: "Raw HTML, sanitized on output. Used for imported markup with no block equivalent.",
		Props: raw(`{"type":"object","additionalProperties":false,"required":["html"],"properties":{"html":{"type":"string","maxLength":200000},"source":{"type":"string","maxLength":200}}}`)},
	{Name: "embed", Description: "An embedded video or a link card.",
		Props: raw(`{"type":"object","additionalProperties":false,"required":["url"],"properties":{"url":{"type":"string","maxLength":2048,"pattern":"^https://\\S+$"},"title":{"type":"string","maxLength":300}}}`)},
	{Name: "section", Description: "A theme section (hero, faq, cta, ...). props.kind picks the section; props.data holds its fields; children are its body.", Children: columnTypes,
		Props: raw(`{"type":"object","additionalProperties":false,"required":["kind"],"properties":{
		  "kind":{"type":"string","pattern":"^[a-z][a-z0-9-]{0,31}$"},
		  "variant":{"type":"string","pattern":"^[a-z0-9-]{0,32}$"},
		  "data":{"type":"object"}}}`)},
}

var specs = map[string]*TypeSpec{}

func init() {
	for i := range specList {
		s := &specList[i]
		sch, err := ParseSchema(s.Props)
		if err != nil {
			panic(fmt.Sprintf("content: schema for %s: %v", s.Name, err))
		}
		s.props = sch
		specs[s.Name] = s
	}
}

// Types returns every block type spec, sorted by name.
func Types() []TypeSpec {
	out := make([]TypeSpec, len(specList))
	copy(out, specList)
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// SectionValidator validates a section's kind, variant and data against the
// active theme. Paths in returned errors are relative to the block's props.
type SectionValidator func(kind, variant string, data map[string]any) []FieldError

// ValidateOptions configures Validate.
type ValidateOptions struct {
	Section SectionValidator
}

var (
	idPattern   = regexp.MustCompile(`^[A-Za-z0-9_-]{1,32}$`)
	hrefPattern = regexp.MustCompile(`^(https?://|mailto:|tel:|/|#)\S*$`)
	allowedMark = func() map[string]bool {
		m := map[string]bool{}
		for _, k := range Marks {
			m[k] = true
		}
		return m
	}()
)

// Validate checks the whole document. Props are normalized in place
// (Go-built values become plain JSON values) so the stored form is canonical.
func Validate(d *Doc, opts *ValidateOptions) error {
	v := &validator{seen: map[string]bool{}, opts: opts}
	if d.Schema != SchemaVersion {
		v.add("schema", fmt.Sprintf("must be %d", SchemaVersion))
	}
	v.blocks(d.Blocks, "blocks", "", 0)
	if v.count > MaxBlocks {
		v.add("blocks", fmt.Sprintf("document has %d blocks; the limit is %d", v.count, MaxBlocks))
	}
	if len(v.errs) > 0 {
		return &ValidationError{Errors: v.errs}
	}
	return nil
}

type validator struct {
	seen  map[string]bool
	opts  *ValidateOptions
	errs  []FieldError
	count int
}

func (v *validator) add(path, msg string) {
	if len(v.errs) < 100 {
		v.errs = append(v.errs, FieldError{Path: path, Message: msg})
	}
}

func (v *validator) blocks(list []*Block, path, parentType string, depth int) {
	if depth > MaxDepth {
		v.add(path, fmt.Sprintf("nesting is deeper than %d levels", MaxDepth))
		return
	}
	allowed := rootTypes
	if parentType != "" {
		allowed = specs[parentType].Children
	}
	for i, b := range list {
		p := fmt.Sprintf("%s[%d]", path, i)
		if b == nil {
			v.add(p, "must be a block object")
			continue
		}
		v.count++
		switch {
		case !idPattern.MatchString(b.ID):
			v.add(p+".id", "must be 1-32 letters, digits, _ or -")
		case v.seen[b.ID]:
			v.add(p+".id", fmt.Sprintf("duplicate id %q", b.ID))
		}
		v.seen[b.ID] = true

		spec, ok := specs[b.Type]
		if !ok {
			v.add(p+".type", fmt.Sprintf("unknown block type %q", b.Type))
			continue
		}
		if !contains(allowed, b.Type) {
			where := "the top level"
			if parentType != "" {
				where = parentType
			}
			v.add(p+".type", fmt.Sprintf("%s is not allowed in %s (allowed: %s)", b.Type, where, strings.Join(allowed, ", ")))
		}

		props, err := normalizeJSON(b.Props)
		if err != nil {
			v.add(p+".props", "is not valid JSON: "+err.Error())
		}
		b.Props = props
		var pv any = props
		if props == nil {
			pv = map[string]any{}
		}
		spec.props.Validate(pv, p+".props", &v.errs)

		if spec.Inline {
			v.inline(b.Content, p+".content")
		} else if len(b.Content) > 0 {
			v.add(p+".content", b.Type+" takes no inline content; put text in child blocks")
		}
		if len(spec.Children) == 0 && len(b.Children) > 0 {
			v.add(p+".children", b.Type+" takes no children")
		}
		if b.Type == "section" && v.opts != nil && v.opts.Section != nil {
			kind, _ := props["kind"].(string)
			variant, _ := props["variant"].(string)
			data, _ := props["data"].(map[string]any)
			for _, fe := range v.opts.Section(kind, variant, data) {
				v.add(join(p+".props", fe.Path), fe.Message)
			}
		}
		v.blocks(b.Children, p+".children", b.Type, depth+1)
	}
}

func (v *validator) inline(runs []Inline, path string) {
	for j, r := range runs {
		p := fmt.Sprintf("%s[%d]", path, j)
		if len(r.Text) > 20000 {
			v.add(p+".text", "must be at most 20000 characters")
		}
		link := false
		for _, m := range r.Marks {
			if !allowedMark[m] {
				v.add(p+".marks", fmt.Sprintf("unknown mark %q (allowed: %s)", m, strings.Join(Marks, ", ")))
			}
			if m == "link" {
				link = true
			}
		}
		if link && r.Href == "" {
			v.add(p+".href", "is required when the link mark is set")
		}
		if r.Href != "" && !hrefPattern.MatchString(r.Href) {
			v.add(p+".href", "must start with http://, https://, mailto:, tel:, / or #")
		}
	}
}

func raw(s string) json.RawMessage { return json.RawMessage(s) }

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func without(list []string, drop ...string) []string {
	var out []string
	for _, x := range list {
		if !contains(drop, x) {
			out = append(out, x)
		}
	}
	return out
}
