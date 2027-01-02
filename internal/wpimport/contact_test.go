package wpimport

import (
	"strings"
	"testing"

	"github.com/marto-karanja/sheaf-cms/internal/content"
)

const brokenNote = `<!--
FORM HANDLING
The <!-- wp:html --> form currently has action="#" — replace it:
  Option A: a plugin
NOTES
- Static page
-->

<!-- wp:heading {"level":1} -->
<h1 class="wp-block-heading">Contact Us</h1>
<!-- /wp:heading -->

<!-- wp:columns -->
<div class="wp-block-columns">
<!-- wp:column -->
<div class="wp-block-column">
<!-- wp:heading {"level":2} -->
<h2 class="wp-block-heading">Send Us a Message</h2>
<!-- /wp:heading -->
<!-- wp:html -->
<form action="#" method="post">
  <input type="text" name="name" required>
  <input type="email" name="email" required>
  <select name="subject" required><option value="" disabled selected>Select…</option><option value="a">Report an error</option><option value="b">Advertising</option></select>
  <textarea name="message" required></textarea>
  <button type="submit">Send Message →</button>
</form>
<!-- /wp:html -->
</div>
<!-- /wp:column -->
<!-- wp:column -->
<div class="wp-block-column">
<!-- wp:paragraph -->
<p>Tips for writing to us.</p>
<!-- /wp:paragraph -->
</div>
<!-- /wp:column -->
</div>
<!-- /wp:columns -->
`

func TestEditorNoteAndContactForm(t *testing.T) {
	c := newConverter(nil, nil)
	out := c.convertPost(brokenNote)
	text := content.PlainText(out.Doc)
	for _, junk := range []string{"FORM HANDLING", "Option A", "Static page", "action="} {
		if strings.Contains(text, junk) {
			t.Errorf("editor note text %q leaked into the page:\n%s", junk, text)
		}
	}
	var sec *content.Block
	for _, b := range out.Doc.Blocks {
		if b.Type == "section" && b.Props["kind"] == "contact" {
			sec = b
		}
	}
	if sec == nil {
		t.Fatalf("no contact section in %d blocks", len(out.Doc.Blocks))
	}
	data, _ := sec.Props["data"].(map[string]any)
	subs, _ := data["subjects"].([]any)
	if len(subs) != 2 || subs[0] != "Report an error" || data["button"] != "Send Message" {
		t.Errorf("section data = %v", data)
	}
	if !strings.Contains(text, "Contact Us") || !strings.Contains(text, "Tips for writing to us") {
		t.Errorf("real content was lost:\n%s", text)
	}
	if err := content.Validate(out.Doc, nil); err != nil {
		t.Errorf("document invalid: %v", err)
	}
}

func TestLeadingCommentKept(t *testing.T) {
	c := newConverter(nil, nil)
	if got := c.stripLeadingNote("<!-- wp:paragraph --><p>Hi</p><!-- /wp:paragraph -->"); !strings.HasPrefix(got, "<!-- wp:paragraph") {
		t.Errorf("block marker was treated as a note: %q", got)
	}
	if got := c.stripLeadingNote("<!-- open forever text"); got != "<!-- open forever text" {
		t.Errorf("an unclosed comment was changed: %q", got)
	}
}

func TestLonePluginShortcodeDropped(t *testing.T) {
	c := newConverter(nil, []string{"prostandings"})
	out := c.convertPost("<!-- wp:paragraph -->\n<p><code>[prostandings]</code></p>\n<!-- /wp:paragraph -->\n\n<!-- wp:paragraph -->\n<p>Real text [prostandings] inline.</p>\n<!-- /wp:paragraph -->")
	text := content.PlainText(out.Doc)
	if strings.Count(text, "[prostandings]") != 1 || !strings.Contains(text, "Real text") {
		t.Errorf("text = %q", text)
	}
	found := false
	for _, n := range out.Notes {
		if strings.Contains(n, "prostandings") {
			found = true
		}
	}
	if !found {
		t.Errorf("no note about the dropped shortcode: %v", out.Notes)
	}
}
