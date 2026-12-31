package wpimport

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/marto-karanja/sheaf-cms/internal/content"
)

const toolHTML = `<link rel="stylesheet" href="https://billtoolbox.com/wp-content/uploads/tools/inv/app.css?v=4">
<h1>Free Invoice Generator</h1>
<div id="gen"><label for="n">Client</label><input id="n" type="text"><button id="go">Create</button></div>
<noscript>Enable JavaScript</noscript>
<script src="https://billtoolbox.com/wp-content/uploads/tools/inv/vendor/jspdf.min.js"></script>
<script src="/wp-content/uploads/tools/inv/app.js?v=4"></script>`

func TestExtractToolPage(t *testing.T) {
	c := newConverter([]string{"billtoolbox.com"}, nil)
	tp := c.extractToolPage(toolHTML, "Free Invoice Generator")
	if tp == nil {
		t.Fatal("not recognised")
	}
	if len(tp.Scripts) != 2 || tp.Scripts[0] != "/wp-content/uploads/tools/inv/vendor/jspdf.min.js" || tp.Scripts[1] != "/wp-content/uploads/tools/inv/app.js?v=4" {
		t.Errorf("scripts %v", tp.Scripts)
	}
	if len(tp.Styles) != 1 || !strings.HasSuffix(tp.Styles[0], "app.css?v=4") {
		t.Errorf("styles %v", tp.Styles)
	}
	for _, gone := range []string{"<script", "<h1", "noscript", "<link"} {
		if strings.Contains(tp.HTML, gone) {
			t.Errorf("%s left in the markup: %s", gone, tp.HTML)
		}
	}
	if !strings.Contains(tp.HTML, `<input id="n"`) {
		t.Errorf("markup lost: %s", tp.HTML)
	}
	d := tp.doc("Free Invoice Generator")
	if err := content.Validate(d, nil); err != nil {
		t.Fatalf("doc invalid: %v", err)
	}
	if k := d.Blocks[0].Props["kind"]; k != "tool" {
		t.Errorf("kind %v", k)
	}
}

func TestToolPageRefusesForeignCode(t *testing.T) {
	c := newConverter([]string{"billtoolbox.com"}, nil)
	for name, src := range map[string]string{
		"other host":      `<div>x</div><script src="https://cdn.example/lib.js"></script>`,
		"outside uploads": `<div>x</div><script src="/wp-content/plugins/x/a.js"></script>`,
		"not js":          `<div>x</div><script src="/wp-content/uploads/a.php"></script>`,
		"inline only":     `<div>x</div><script>alert(1)</script>`,
		"no script":       `<div>x</div>`,
	} {
		if tp := c.extractToolPage(src, "T"); tp != nil {
			t.Errorf("%s: converted: %+v", name, tp)
		}
	}
}

// TestToolPageRealBundle runs the real invoice generator page through the
// extractor. SHEAF_GATE_BUNDLE points at the billtoolbox bundle.
func TestToolPageRealBundle(t *testing.T) {
	path := os.Getenv("SHEAF_GATE_BUNDLE")
	if path == "" {
		t.Skip("SHEAF_GATE_BUNDLE is not set")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	s := string(raw)
	var b Bundle
	if err := json.Unmarshal([]byte(s[strings.Index(s, "{"):strings.LastIndex(s, "}")+1]), &b); err != nil {
		t.Fatal(err)
	}
	found := 0
	for _, p := range b.Posts {
		c := newConverter([]string{"billtoolbox.com"}, b.Shortcodes)
		if tp := c.extractToolPage(p.Content, p.Title); tp != nil {
			found++
			t.Logf("%s: %d scripts %v, %d styles, %d bytes of markup, notes %v", p.Slug, len(tp.Scripts), tp.Scripts, len(tp.Styles), len(tp.HTML), tp.Notes)
		}
	}
	if found != 1 {
		t.Errorf("want exactly the invoice generator page, found %d tool pages", found)
	}
}
