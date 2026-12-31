// Package theme loads theme folders: templates, sections, design tokens and
// assets. A site can override any single file in its own theme folder.
package theme

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html/template"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/marto-karanja/sheaf-cms/internal/content"
)

// SectionSpec declares a section a theme renders.
type SectionSpec struct {
	Description string          `json:"description,omitempty"`
	Variants    []string        `json:"variants,omitempty"`
	Props       *content.Schema `json:"props,omitempty"` // schema for props.data
	EmitsSchema string          `json:"emits_schema,omitempty"`
}

// Manifest is theme.json.
type Manifest struct {
	Name        string                 `json:"name"`
	Version     string                 `json:"version"`
	Description string                 `json:"description,omitempty"`
	Tokens      map[string]any         `json:"tokens"`
	Sections    map[string]SectionSpec `json:"sections"`
	Options     map[string]any         `json:"options,omitempty"`
}

// Theme is a loaded theme (with a site's overrides applied).
type Theme struct {
	Name     string
	Manifest Manifest
	Hash     string // changes when templates, CSS or manifest change

	common    *template.Template
	pages     map[string]*template.Template
	css       string
	assetDirs []string
}

// Required page templates.
var requiredPages = []string{"home", "single", "page", "archive", "404"}

var templateDirs = []string{"layouts", "partials", "sections", "blocks", "templates"}

// Load reads themes/<name>, then applies files from overrideDir (which may
// not exist).
func Load(themesDir, name, overrideDir string) (*Theme, error) {
	base := filepath.Join(themesDir, name)
	raw, err := os.ReadFile(filepath.Join(base, "theme.json"))
	if err != nil {
		return nil, fmt.Errorf("theme %s: %w", name, err)
	}
	var m Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("theme %s: theme.json: %w", name, err)
	}
	if m.Name == "" {
		m.Name = name
	}

	files := map[string]string{}
	hash := sha256.New()
	hash.Write(raw)
	for _, root := range []string{base, overrideDir} {
		if root == "" {
			continue
		}
		for _, dir := range templateDirs {
			err := filepath.WalkDir(filepath.Join(root, dir), func(p string, d fs.DirEntry, err error) error {
				if err != nil {
					if os.IsNotExist(err) {
						return fs.SkipDir
					}
					return err
				}
				if d.IsDir() || filepath.Ext(p) != ".html" {
					return nil
				}
				rel, _ := filepath.Rel(root, p)
				logical := strings.TrimSuffix(filepath.ToSlash(rel), ".html")
				b, err := os.ReadFile(p)
				if err != nil {
					return err
				}
				files[logical] = string(b)
				return nil
			})
			if err != nil && !os.IsNotExist(err) {
				return nil, err
			}
		}
	}

	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
	}
	sort.Strings(names)

	t := &Theme{Name: name, Manifest: m, pages: map[string]*template.Template{}}
	common := template.New("").Funcs(funcs)
	for _, n := range names {
		hash.Write([]byte(n))
		hash.Write([]byte(files[n]))
		if strings.HasPrefix(n, "templates/") {
			continue
		}
		if _, err := common.New(n).Parse(files[n]); err != nil {
			return nil, fmt.Errorf("theme %s: %s: %w", name, n, err)
		}
	}
	if common.Lookup("layouts/base") == nil {
		return nil, fmt.Errorf("theme %s: layouts/base.html is missing", name)
	}
	// Each page gets its own clone so every page can define "main".
	for _, n := range names {
		if !strings.HasPrefix(n, "templates/") {
			continue
		}
		pt, err := common.Clone()
		if err != nil {
			return nil, err
		}
		if _, err := pt.New(n).Parse(files[n]); err != nil {
			return nil, fmt.Errorf("theme %s: %s: %w", name, n, err)
		}
		t.pages[strings.TrimPrefix(n, "templates/")] = pt
	}
	for _, p := range requiredPages {
		if t.pages[p] == nil {
			return nil, fmt.Errorf("theme %s: templates/%s.html is missing", name, p)
		}
	}
	t.common = common

	for _, root := range []string{overrideDir, base} {
		if root == "" {
			continue
		}
		t.assetDirs = append(t.assetDirs, filepath.Join(root, "assets"))
	}
	for _, dir := range t.assetDirs {
		if b, err := os.ReadFile(filepath.Join(dir, "style.css")); err == nil {
			t.css = minifyCSS(string(b))
			break
		}
	}
	hash.Write([]byte(t.css))
	t.Hash = hex.EncodeToString(hash.Sum(nil))[:12]
	return t, nil
}

// HasPage reports whether the theme has templates/<name>.html.
func (t *Theme) HasPage(name string) bool { return t.pages[name] != nil }

// Execute renders a page template through layouts/base.
func (t *Theme) Execute(buf *bytes.Buffer, page string, data any) error {
	pt := t.pages[page]
	if pt == nil {
		if page == "landing" {
			pt = t.pages["page"]
		}
		if pt == nil {
			return fmt.Errorf("theme %s has no template %q", t.Name, page)
		}
	}
	return pt.ExecuteTemplate(buf, "layouts/base", data)
}

// CSS returns the theme's minified stylesheet.
func (t *Theme) CSS() string { return t.css }

// SectionData is what a section template receives.
type SectionData struct {
	ID      string
	Kind    string
	Variant string
	Data    map[string]any
	Inner   template.HTML // all children rendered
	Items   []SectionItem // children grouped by heading (FAQ questions, cards, ...)
}

// SectionItem is a heading and the blocks under it.
type SectionItem struct {
	Title string
	HTML  template.HTML
}

func sectionItems(children []*content.Block) []SectionItem {
	var items []SectionItem
	var cur *SectionItem
	var body []*content.Block
	flush := func() {
		if cur == nil {
			return
		}
		if r, err := content.Render(content.NewDoc(body...), content.RenderOptions{}); err == nil {
			cur.HTML = template.HTML(r.HTML)
		}
		items = append(items, *cur)
		cur, body = nil, nil
	}
	for _, c := range children {
		if c == nil {
			continue
		}
		if c.Type == "heading" {
			flush()
			cur = &SectionItem{Title: content.InlineText(c.Content)}
			continue
		}
		if cur != nil {
			body = append(body, c)
		}
	}
	flush()
	return items
}

// RenderSection renders a section block with sections/<kind>.html, falling
// back to sections/default.html, then to plain markup.
func (t *Theme) RenderSection(kind, variant string, data map[string]any, inner template.HTML, b *content.Block) (template.HTML, error) {
	name := "sections/" + kind
	if t.common.Lookup(name) == nil {
		name = "sections/default"
	}
	if variant == "" {
		if spec, ok := t.Manifest.Sections[kind]; ok && len(spec.Variants) > 0 {
			variant = spec.Variants[0]
		}
	}
	if data == nil {
		data = map[string]any{}
	}
	if t.common.Lookup(name) == nil {
		return template.HTML(`<section class="section section--` + template.HTMLEscapeString(kind) + `">` + string(inner) + `</section>`), nil
	}
	var buf bytes.Buffer
	err := t.common.ExecuteTemplate(&buf, name, SectionData{ID: b.ID, Kind: kind, Variant: variant, Data: data, Inner: inner, Items: sectionItems(b.Children)})
	return template.HTML(buf.String()), err
}

// ValidateSection checks a section's kind, variant and data against the
// theme and the core section library.
func (t *Theme) ValidateSection(kind, variant string, data map[string]any) []content.FieldError {
	var errs []content.FieldError
	spec, themed := t.Manifest.Sections[kind]
	if !themed && !contains(content.CoreSections, kind) {
		known := append([]string{}, content.CoreSections...)
		for k := range t.Manifest.Sections {
			if !contains(known, k) {
				known = append(known, k)
			}
		}
		sort.Strings(known)
		return []content.FieldError{{Path: "kind", Message: fmt.Sprintf("unknown section %q (available: %s)", kind, strings.Join(known, ", "))}}
	}
	if !themed {
		return nil
	}
	if variant != "" && len(spec.Variants) > 0 && !contains(spec.Variants, variant) {
		errs = append(errs, content.FieldError{Path: "variant", Message: "must be one of: " + strings.Join(spec.Variants, ", ")})
	}
	if spec.Props != nil {
		var v any = data
		if data == nil {
			v = map[string]any{}
		}
		spec.Props.Validate(v, "data", &errs)
	}
	return errs
}

// TokensCSS turns theme tokens (with site overrides applied) into CSS
// custom properties: {"color":{"primary":"#123"}} -> --color-primary:#123.
func (t *Theme) TokensCSS(overrides map[string]any) string {
	merged := deepMerge(t.Manifest.Tokens, overrides)
	var decls []string
	var walk func(prefix string, m map[string]any)
	walk = func(prefix string, m map[string]any) {
		for k, v := range m {
			name := prefix + "-" + safeIdent(k)
			switch x := v.(type) {
			case map[string]any:
				walk(name, x)
			case string:
				if safeValue(x) {
					decls = append(decls, "-"+name+":"+x)
				}
			case float64:
				decls = append(decls, "-"+name+":"+fmt.Sprint(x))
			}
		}
	}
	walk("", merged)
	sort.Strings(decls)
	return ":root{" + strings.Join(decls, ";") + "}"
}

// AssetPath resolves a theme asset (site override first). It returns "" for
// anything outside the asset folders.
func (t *Theme) AssetPath(rel string) string {
	clean := path.Clean("/" + rel)
	if strings.Contains(clean, "..") || clean == "/" {
		return ""
	}
	for _, dir := range t.assetDirs {
		p := filepath.Join(dir, filepath.FromSlash(strings.TrimPrefix(clean, "/")))
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p
		}
	}
	return ""
}

var funcs = template.FuncMap{
	"date": func(t time.Time, layout string) string {
		if t.IsZero() {
			return ""
		}
		return t.Format(layout)
	},
	"isodate": func(t time.Time) string {
		if t.IsZero() {
			return ""
		}
		return t.UTC().Format(time.RFC3339)
	},
	"add": func(a, b int) int { return a + b },
	"sub": func(a, b int) int { return a - b },
	"str": func(v any) string {
		if s, ok := v.(string); ok {
			return s
		}
		return ""
	},
	"list": func(v any) []any {
		l, _ := v.([]any)
		return l
	},
	"eqs": func(a any, b string) bool { s, _ := a.(string); return s == b },
}

var (
	cssComment = regexp.MustCompile(`(?s)/\*.*?\*/`)
	cssSpace   = regexp.MustCompile(`\s+`)
	cssPunct   = regexp.MustCompile(`\s*([{}:;,>])\s*`)
	identRe    = regexp.MustCompile(`[^a-z0-9-]`)
)

func minifyCSS(s string) string {
	s = cssComment.ReplaceAllString(s, "")
	s = cssSpace.ReplaceAllString(s, " ")
	s = cssPunct.ReplaceAllString(s, "$1")
	s = strings.ReplaceAll(s, ";}", "}")
	return strings.TrimSpace(s)
}

func safeIdent(s string) string { return identRe.ReplaceAllString(strings.ToLower(s), "-") }

func safeValue(s string) bool { return !strings.ContainsAny(s, ";{}<>\\") && len(s) < 300 }

func deepMerge(base, over map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range base {
		out[k] = v
	}
	for k, v := range over {
		if bm, ok := out[k].(map[string]any); ok {
			if om, ok := v.(map[string]any); ok {
				out[k] = deepMerge(bm, om)
				continue
			}
		}
		out[k] = v
	}
	return out
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}
