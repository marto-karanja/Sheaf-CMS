package wpimport

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/marto-karanja/sheaf-cms/internal/content"
)

const elementorPage = `[
 {"id":"a1","elType":"container","settings":{"flex_direction":"column"},"elements":[
  {"id":"a2","elType":"widget","widgetType":"heading","settings":{"title":"Accounting that <b>just works</b>","header_size":"h1"}},
  {"id":"a3","elType":"widget","widgetType":"text-editor","settings":{"editor":"<p>We keep your books tidy.</p><ul><li>Invoices</li><li>Tax</li></ul>"}},
  {"id":"a4","elType":"widget","widgetType":"button","settings":{"text":"Get a quote","link":{"url":"https://billtoolbox.com/contact/"}}},
  {"id":"a5","elType":"widget","widgetType":"spacer","settings":{}}
 ]},
 {"id":"b1","elType":"container","settings":{"flex_direction":"row"},"elements":[
  {"id":"b2","elType":"container","settings":{"_column_size":"33"},"elements":[{"id":"b3","elType":"widget","widgetType":"icon-box","settings":{"title_text":"Invoicing","description_text":"Send in minutes"}}]},
  {"id":"b4","elType":"container","settings":{"_column_size":"33"},"elements":[{"id":"b5","elType":"widget","widgetType":"icon-box","settings":{"title_text":"Reports","description_text":"Know where you stand"}}]},
  {"id":"b6","elType":"container","settings":{"_column_size":"33"},"elements":[{"id":"b7","elType":"widget","widgetType":"icon-box","settings":{"title_text":"Support","description_text":"A human answers"}}]}
 ]},
 {"id":"c1","elType":"container","settings":{"flex_direction":"row"},"elements":[
  {"id":"c2","elType":"container","settings":{"_column_size":"60"},"elements":[{"id":"c3","elType":"widget","widgetType":"heading","settings":{"title":"About us","header_size":"h2"}},{"id":"c4","elType":"widget","widgetType":"text-editor","settings":{"editor":"<p>Founded in 2019.</p>"}}]},
  {"id":"c5","elType":"container","settings":{"_column_size":"40"},"elements":[{"id":"c6","elType":"widget","widgetType":"image","settings":{"image":{"url":"https://billtoolbox.com/wp-content/uploads/2024/01/team.jpg","alt":"The team"}}}]}
 ]},
 {"id":"d1","elType":"widget","widgetType":"toggle","settings":{"tabs":[{"tab_title":"Is it free?","tab_content":"<p>Yes.</p>"},{"tab_title":"Can I export?","tab_content":"<p>As PDF.</p>"}]}},
 {"id":"e1","elType":"widget","widgetType":"google_maps","settings":{"address":"Berlin"}}
]`

func newTestConverter() *converter { return newConverter([]string{"billtoolbox.com"}, nil) }

func TestElementorConverts(t *testing.T) {
	c := newTestConverter()
	blocks, unmapped, ok := c.elementor(elementorPage)
	if !ok || len(unmapped) > 0 {
		t.Fatalf("ok=%v unmapped=%v", ok, unmapped)
	}
	d := content.NewDoc(blocks...)
	if err := content.Validate(d, nil); err != nil {
		t.Fatalf("invalid: %v", err)
	}
	var types []string
	for _, b := range d.Blocks {
		types = append(types, b.Type)
	}
	// heading, paragraph, list, button, then a feature grid, columns, faq.
	got := strings.Join(types, ",")
	if got != "heading,paragraph,list,button,section,columns,section" {
		t.Fatalf("blocks: %s", got)
	}
	if lvl := d.Blocks[0].Props["level"]; fmt.Sprint(lvl) != "2" {
		t.Errorf("h1 should become level 2, got %v", lvl)
	}
	grid := d.Blocks[4]
	if grid.Props["kind"] != "feature-grid" || len(grid.Props["data"].(map[string]any)["items"].([]any)) != 3 {
		t.Errorf("feature grid: %+v", grid.Props)
	}
	cols := d.Blocks[5]
	if cols.Props["layout"] != "2:1" || len(cols.Children) != 2 || cols.Children[1].Children[0].Type != "image" {
		t.Errorf("columns: %+v", cols)
	}
	if href, _ := d.Blocks[3].Props["href"].(string); href != "/contact/" {
		t.Errorf("own-site link should become a path, got %q", href)
	}
	faq := d.Blocks[6]
	if faq.Props["kind"] != "faq" || len(faq.Children) != 4 {
		t.Errorf("faq: %+v", faq)
	}
	text := content.PlainText(d)
	for _, want := range []string{"Accounting that just works", "We keep your books tidy.", "Founded in 2019.", "Is it free?"} {
		if !strings.Contains(text, want) {
			t.Errorf("text lost: %q", want)
		}
	}
	found := false
	for _, n := range c.notes {
		if strings.Contains(n, "map was dropped") {
			found = true
		}
	}
	if !found {
		t.Errorf("dropped map not reported: %v", c.notes)
	}
}

func TestElementorEmptySettingsAsArray(t *testing.T) {
	c := newTestConverter()
	blocks, unmapped, ok := c.elementor(`[{"id":"a","elType":"container","settings":[],"elements":[
	  {"id":"b","elType":"widget","widgetType":"heading","settings":{"title":"Hi"}},
	  {"id":"c","elType":"widget","widgetType":"spacer","settings":[]}]}]`)
	if !ok || len(unmapped) > 0 || len(blocks) != 1 {
		t.Fatalf("ok=%v unmapped=%v blocks=%d", ok, unmapped, len(blocks))
	}
}

func TestElementorUnmappedKeepsSavedHTML(t *testing.T) {
	c := newTestConverter()
	_, unmapped, ok := c.elementor(`[{"id":"a","elType":"container","elements":[
	  {"id":"b","elType":"widget","widgetType":"heading","settings":{"title":"Hi"}},
	  {"id":"c","elType":"widget","widgetType":"tabs","settings":{}}]}]`)
	if ok || unmapped["tabs"] != 1 {
		t.Fatalf("ok=%v unmapped=%v", ok, unmapped)
	}
	if _, _, ok := c.elementor(`not json`); ok {
		t.Fatal("bad JSON accepted")
	}
}

// TestElementorRealBundle converts every Elementor page of a real export.
// SHEAF_GATE_BUNDLE points at a bundle file.
func TestElementorRealBundle(t *testing.T) {
	path := os.Getenv("SHEAF_GATE_BUNDLE")
	if path == "" {
		t.Skip("SHEAF_GATE_BUNDLE is not set")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	s := string(raw)
	s = s[strings.Index(s, "{") : strings.LastIndex(s, "}")+1]
	var b Bundle
	if err := json.Unmarshal([]byte(s), &b); err != nil {
		t.Fatal(err)
	}
	for _, p := range b.Posts {
		data := p.Meta.String("_elementor_data")
		if data == "" {
			continue
		}
		c := newConverter([]string{"billtoolbox.com"}, b.Shortcodes)
		blocks, unmapped, ok := c.elementor(data)
		if !ok {
			t.Logf("%s: kept as saved HTML (unmapped %v)", p.Slug, unmapped)
			continue
		}
		d := content.NewDoc(blocks...)
		if err := content.Validate(d, nil); err != nil {
			t.Errorf("%s: invalid: %v", p.Slug, err)
		}
		t.Logf("%s: %d blocks, %d chars of text, notes %v", p.Slug, len(d.Blocks), len(content.PlainText(d)), c.notes)
	}
}
