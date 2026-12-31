package wpimport

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/marto-karanja/sheaf-cms/internal/content"
	"github.com/marto-karanja/sheaf-cms/internal/site"
	"github.com/marto-karanja/sheaf-cms/internal/tenant"
	"github.com/marto-karanja/sheaf-cms/internal/web"
)

// gutenbergPost is shaped like a futboltrivia.site post: styled paragraph
// label, a styled group box, lists, a table, a separator and Article JSON-LD
// in a Custom HTML block.
const gutenbergPost = `<!-- wp:paragraph {"style":{"color":{"background":"#ED2C35","text":"#ffffff"}}} -->
<p class="has-text-color has-background" style="background-color:#ED2C35">🔴 Liverpool · 54 Trivia Questions</p>
<!-- /wp:paragraph -->

<!-- wp:group {"style":{"color":{"background":"#f6f7fa"},"border":{"color":"#ED2C35","style":"solid"}}} -->
<div class="wp-block-group has-background"><!-- wp:paragraph -->
<p><strong>Quick facts:</strong> founded 1892, <a href="https://futboltrivia.site/premier-league-trivia/">Premier League</a> champions 2020.</p>
<!-- /wp:paragraph --></div>
<!-- /wp:group -->

<!-- wp:heading -->
<h2 class="wp-block-heading">History questions</h2>
<!-- /wp:heading -->

<!-- wp:list {"ordered":true} -->
<ol class="wp-block-list"><!-- wp:list-item -->
<li>Who managed Liverpool in 1965?<br>Answer: <em>Bill Shankly</em></li>
<!-- /wp:list-item -->

<!-- wp:list-item -->
<li>Which year was Anfield first used?</li>
<!-- /wp:list-item --></ol>
<!-- /wp:list -->

<!-- wp:separator -->
<hr class="wp-block-separator has-alpha-channel-opacity"/>
<!-- /wp:separator -->

<!-- wp:table -->
<figure class="wp-block-table"><table><thead><tr><th>Season</th><th>Trophy</th></tr></thead><tbody><tr><td>2019-20</td><td>Premier League</td></tr></tbody></table><figcaption class="wp-element-caption">Recent titles</figcaption></figure>
<!-- /wp:table -->

<!-- wp:image {"id":12,"width":800,"height":450} -->
<figure class="wp-block-image"><img src="https://futboltrivia.site/wp-content/uploads/2026/01/anfield.jpg" alt="Anfield" class="wp-image-12"/><figcaption>Anfield in 2026</figcaption></figure>
<!-- /wp:image -->

<!-- wp:magazine-blocks/post-list {"category":"3"} /-->

<!-- wp:html -->
<script type="application/ld+json">{"@context":"https://schema.org","@graph":[{"@type":"Article","headline":"Liverpool Trivia"}]}</script>
<!-- /wp:html -->`

// classicPost is shaped like a billtoolbox.com post: a pipeline header
// comment, raw HTML, a table, FAQ headings and matching FAQPage JSON-LD.
const classicPost = `<h1>Mercury vs Relay</h1>
<!--
  TITLE: Mercury vs Relay
  RANK MATH TITLE: Mercury vs Relay: Which Wins?
  SLUG: /mercury-vs-relay/
  PRIMARY KEYWORD: mercury vs relay
-->
<p>Intro with a <a href="https://billtoolbox.com/invoice-generator/">free tool</a>.</p>
<h2>Fees compared</h2>
<table><tr><th>Bank</th><th>Monthly fee</th></tr><tr><td>Mercury</td><td>$0</td></tr></table>
<h2>FAQ</h2>
<h3>Are Mercury and Relay banks?</h3>
<p>No. They work with partner banks.</p>
<h3>Which is best for a freelancer?</h3>
<p>It depends on the features you need.</p>
<h2>Bottom line</h2>
<p>Pick by fees.</p>
<script type="application/ld+json">{"@context":"https://schema.org","@type":"FAQPage","mainEntity":[
{"@type":"Question","name":"Are Mercury and Relay banks?","acceptedAnswer":{"@type":"Answer","text":"No."}},
{"@type":"Question","name":"Which is best for a freelancer?","acceptedAnswer":{"@type":"Answer","text":"It depends."}}]}</script>`

func types(blocks []*content.Block) []string {
	var out []string
	for _, b := range blocks {
		out = append(out, b.Type)
	}
	return out
}

func TestParseBlocks(t *testing.T) {
	bs := parseBlocks(gutenbergPost)
	var names []string
	for _, b := range bs {
		names = append(names, b.Name)
	}
	want := "core/paragraph core/group core/heading core/list core/separator core/table core/image magazine-blocks/post-list core/html"
	if got := strings.Join(names, " "); got != want {
		t.Fatalf("blocks:\n got %s\nwant %s", got, want)
	}
	if n := len(bs[3].Children()); n != 2 {
		t.Fatalf("list has %d items, want 2", n)
	}
	if bs[3].Attrs["ordered"] != true {
		t.Fatalf("list attrs = %v", bs[3].Attrs)
	}
}

func TestConvertGutenberg(t *testing.T) {
	c := newConverter([]string{"futboltrivia.site"}, nil)
	out := c.convertPost(gutenbergPost)
	got := strings.Join(types(out.Doc.Blocks), " ")
	want := "paragraph callout heading list divider table image"
	if got != want {
		t.Fatalf("types:\n got %s\nwant %s\nnotes: %v", got, want, out.Notes)
	}
	// Links to the old site become paths; marks survive.
	box := out.Doc.Blocks[1].Children[0]
	var link, bold bool
	for _, r := range box.Content {
		if r.Href == "/premier-league-trivia/" {
			link = true
		}
		if r.Text == "Quick facts:" && len(r.Marks) == 1 && r.Marks[0] == "bold" {
			bold = true
		}
	}
	if !link || !bold {
		t.Fatalf("callout runs = %+v", box.Content)
	}
	list := out.Doc.Blocks[3]
	if list.Props["ordered"] != true || len(list.Children) != 2 {
		t.Fatalf("list = %+v", list)
	}
	if txt := content.InlineText(list.Children[0].Content); txt != "Who managed Liverpool in 1965?\nAnswer: Bill Shankly" {
		t.Fatalf("list item text = %q", txt)
	}
	tbl := out.Doc.Blocks[5].Props
	if tbl["header_row"] != true || tbl["caption"] != "Recent titles" {
		t.Fatalf("table props = %v", tbl)
	}
	img := out.Doc.Blocks[6].Props
	if img["src"] != "/wp-content/uploads/2026/01/anfield.jpg" || img["caption"] != "Anfield in 2026" {
		t.Fatalf("image props = %v", img)
	}
	if len(out.Dropped) != 1 || out.Dropped[0] != "Article" {
		t.Fatalf("dropped JSON-LD = %v", out.Dropped)
	}
	if out.Unknown["magazine-blocks/post-list"] != 1 {
		t.Fatalf("unknown = %v", out.Unknown)
	}
}

func TestConvertClassic(t *testing.T) {
	c := newConverter([]string{"billtoolbox.com"}, nil)
	out := c.convertPost(classicPost)
	got := strings.Join(types(out.Doc.Blocks), " ")
	want := "heading paragraph heading table heading section heading paragraph"
	if got != want {
		t.Fatalf("types:\n got %s\nwant %s\nnotes: %v", got, want, out.Notes)
	}
	faq := out.Doc.Blocks[5]
	if faq.Props["kind"] != "faq" || len(faq.Children) != 4 {
		t.Fatalf("faq section = %+v", faq)
	}
	if out.Header["primary_keyword"] != "mercury vs relay" || out.Header["slug"] != "/mercury-vs-relay/" {
		t.Fatalf("header = %v", out.Header)
	}
	if len(out.Dropped) != 1 || out.Dropped[0] != "FAQPage" || len(out.FAQ) != 0 {
		t.Fatalf("dropped = %v, faq field = %v", out.Dropped, out.FAQ)
	}
	if out.Doc.Blocks[1].Content[1].Href != "/invoice-generator/" {
		t.Fatalf("link = %+v", out.Doc.Blocks[1].Content)
	}
}

func TestConvertKeepsUnknownMarkup(t *testing.T) {
	c := newConverter([]string{"example.com"}, []string{"prostandings"})
	out := c.convertPost(`<p>[prostandings]</p><details><summary>More</summary><p>Hidden</p></details>
<p>Line one
still one

Paragraph two</p><iframe src="https://www.youtube.com/embed/abc123"></iframe>`)
	got := strings.Join(types(out.Doc.Blocks), " ")
	if got != "paragraph html paragraph embed" {
		t.Fatalf("types = %s", got)
	}
	notes := strings.Join(out.Notes, "|")
	if !strings.Contains(notes, "[prostandings]") || !strings.Contains(notes, "<details>") {
		t.Fatalf("notes = %v", out.Notes)
	}
	if u := out.Doc.Blocks[3].Props["url"]; u != "https://www.youtube.com/watch?v=abc123" {
		t.Fatalf("embed url = %v", u)
	}
}

func TestClassicAutop(t *testing.T) {
	c := newConverter(nil, nil)
	out := c.convertPost("First paragraph\nwith a break.\n\nSecond <strong>bold</strong> one.\n\n<h2>Heading</h2>\nTail text")
	got := strings.Join(types(out.Doc.Blocks), " ")
	if got != "paragraph paragraph heading paragraph" {
		t.Fatalf("types = %s", got)
	}
}

func bundleFixture() *Bundle {
	return &Bundle{
		Format: "sheaf-wp-bundle", Version: 1,
		Site: SiteInfo{Home: "https://example.com/", SiteURL: "https://example.com/", Name: "Example Trivia",
			Description: "Quizzes", PermalinkStructure: "/%postname%/", ShowOnFront: "page", PageOnFront: 10,
			PageForPosts: 11, PostsPerPage: 10, BlogPublic: 1, Language: "en-US"},
		Shortcodes: []string{"prostandings"},
		Comments: []Comment{
			{ID: 7, Post: 1, Author: "Sam &amp; Jo", DateGMT: "2026-01-05 10:00:00", Content: "<p>Great quiz!</p><p>Line two<br>next</p>", Approved: true},
			{ID: 9, Post: 1, Parent: 7, Author: "kush", DateGMT: "2026-01-05 11:00:00", Content: "Thanks!", Approved: true},
			{ID: 12, Post: 1, Author: "spammy", AuthorURL: "javascript:alert(1)", DateGMT: "2026-01-06 11:00:00", Content: "held", Approved: false},
		},
		Users: []User{{ID: 1, Login: "kush", Nicename: "kush", DisplayName: "kush"}},
		Terms: []Term{
			{ID: 3, Taxonomy: "category", Slug: "liverpool", Name: "Liverpool", Count: 1, Link: "https://example.com/category/liverpool/"},
			{ID: 4, Taxonomy: "category", Slug: "clubs", Name: "Clubs", Count: 1, Link: "https://example.com/category/clubs/"},
			{ID: 5, Taxonomy: "post_tag", Slug: "anfield", Name: "Anfield", Count: 1, Link: "https://example.com/tag/anfield/"},
		},
		Posts: []Post{
			{ID: 1, Type: "post", Status: "publish", Slug: "liverpool-trivia", Title: "Liverpool Trivia &#8211; 54 Questions",
				Content: gutenbergPost, DateGMT: "2026-11-01 10:00:00", ModifiedGMT: "2026-11-02 10:00:00", Author: "kush",
				Permalink: "https://example.com/liverpool-trivia/", Terms: TermIDMap{"category": {4, 3}, "post_tag": {5}},
				Meta: PHPMap{"_thumbnail_id": "12", "rank_math_title": "%title% %sep% %sitename%",
					"rank_math_description": "54 Liverpool questions.", "rank_math_focus_keyword": "liverpool trivia",
					"rank_math_primary_category": "3", "rank_math_robots": []any{"index"}}},
			{ID: 2, Type: "post", Status: "publish", Slug: "mercury-vs-relay", Title: "Mercury vs Relay",
				Content: classicPost, DateGMT: "2026-11-03 10:00:00", Author: "kush",
				Permalink: "https://example.com/mercury-vs-relay/", Terms: TermIDMap{"category": {4}},
				Meta: PHPMap{"rank_math_robots": []any{"noindex"}}},
			{ID: 10, Type: "page", Status: "publish", Slug: "home", Title: "Home", Content: "<!-- wp:paragraph --><p>Welcome to the quiz site.</p><!-- /wp:paragraph -->",
				DateGMT: "2026-10-01 10:00:00", Permalink: "https://example.com/", Terms: TermIDMap{}, Meta: PHPMap{}},
			{ID: 11, Type: "page", Status: "publish", Slug: "blog-2", Title: "Blog", Content: "",
				DateGMT: "2026-10-01 10:00:00", Permalink: "https://example.com/blog-2/", Terms: TermIDMap{}, Meta: PHPMap{}},
			{ID: 12, Type: "page", Status: "publish", Slug: "cart", Title: "Cart",
				Content:   "<!-- wp:woocommerce/cart -->\n<div class=\"wp-block-woocommerce-cart\"></div>\n<!-- /wp:woocommerce/cart -->",
				Permalink: "https://example.com/cart/", Terms: TermIDMap{}, Meta: PHPMap{}},
			{ID: 13, Type: "page", Status: "publish", Slug: "contact-2", Title: "Contact", Content: "<p>Mail us.</p>",
				Permalink: "https://example.com/contact-2/", Terms: TermIDMap{}, Meta: PHPMap{}},
			{ID: 14, Type: "page", Status: "publish", Slug: "contact", Title: "Contact", Content: "<p>Mail us.</p>",
				Permalink: "https://example.com/contact/", Terms: TermIDMap{}, Meta: PHPMap{}},
			{ID: 15, Type: "page", Status: "publish", Slug: "standings", Title: "Standings", Parent: 14,
				Content: "<p>[prostandings]</p>", Permalink: "https://example.com/contact/standings/", Terms: TermIDMap{}, Meta: PHPMap{}},
		},
		Attachments: []Attachment{{ID: 12, URL: "https://example.com/wp-content/uploads/2026/01/anfield.jpg",
			File: "2026/01/anfield.jpg", Mime: "image/jpeg", Width: 800, Height: 450, Alt: "Anfield"}},
		Menus: []Menu{{Name: "Primary", Slug: "primary", Locations: []string{"primary"}, Items: []MenuItem{
			{ID: 100, Title: "Home", URL: "https://example.com/", Order: 1},
			{ID: 101, Title: "Standings", URL: "https://example.com/contact/standings/", Order: 2},
			{ID: 102, Title: "Liverpool", URL: "https://example.com/category/liverpool/", Order: 3, Parent: 101},
		}}},
		Redirections: []Redirection{{Sources: []RedirectionSource{{Pattern: "category/covid", Comparison: "exact"}},
			URLTo: "https://example.com/", Code: 301, Status: "active"}},
		SEO: PHPMap{"separator": "-"},
	}
}

func TestImportEndToEnd(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	themes, _ := filepath.Abs("../../themes")
	reg, err := tenant.Open(filepath.Join(dir, "data"), themes)
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	st, err := reg.AddSite(ctx, "ex", "Example", "article", []string{"example.com"})
	if err != nil {
		t.Fatal(err)
	}
	// An uploads folder with one image and one planted PHP file.
	src := filepath.Join(dir, "uploads")
	os.MkdirAll(filepath.Join(src, "2026", "01"), 0o755)
	os.WriteFile(filepath.Join(src, "2026", "01", "anfield.jpg"), []byte("jpeg"), 0o644)
	os.WriteFile(filepath.Join(src, "2026", "01", "shell.php"), []byte("<?php"), 0o644)
	copied, skipped, err := CopyUploads(src, filepath.Join(st.Dir, "uploads"))
	if err != nil || copied != 1 || skipped != 1 {
		t.Fatalf("CopyUploads = %d, %d, %v", copied, skipped, err)
	}

	b := bundleFixture()
	opt := Options{UploadsDir: filepath.Join(st.Dir, "uploads"), PageRedirects: map[string]string{"contact-2": "/contact/"}}
	rep, err := Run(ctx, b, st.Store, opt)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Entries["created"] != 6 || rep.Entries["skipped"] != 2 || len(rep.Errors) != 0 {
		data, _ := json.MarshalIndent(rep, "", " ")
		t.Fatalf("report: %s", data)
	}
	if len(rep.MediaMissing) != 0 {
		t.Fatalf("missing media: %v", rep.MediaMissing)
	}

	e, err := st.Store.GetEntryBySlug(ctx, "liverpool-trivia")
	if err != nil {
		t.Fatal(err)
	}
	if e.Title != "Liverpool Trivia – 54 Questions" || e.SEO.Title != "Liverpool Trivia – 54 Questions - Example Trivia" {
		t.Fatalf("title %q, seo title %q", e.Title, e.SEO.Title)
	}
	if len(e.Categories) != 2 || e.Categories[0].Slug != "liverpool" {
		t.Fatalf("categories = %+v (primary must be first)", e.Categories)
	}
	if e.FeaturedImage != "/wp-content/uploads/2026/01/anfield.jpg" || e.SEO.Robots != "" {
		t.Fatalf("featured %q robots %q", e.FeaturedImage, e.SEO.Robots)
	}
	var kw string
	if err := st.Store.EntryField(ctx, e.ID, "focus_keyword", &kw); err != nil || kw != "liverpool trivia" {
		t.Fatalf("focus keyword = %q, %v", kw, err)
	}
	m, _ := st.Store.GetEntryBySlug(ctx, "mercury-vs-relay")
	if m.SEO.Robots != "noindex" {
		t.Fatalf("robots = %q", m.SEO.Robots)
	}
	if m.Doc.Blocks[0].Type != "paragraph" {
		t.Fatalf("title heading not removed: first block is %s", m.Doc.Blocks[0].Type)
	}

	// Re-running changes nothing.
	rep2, err := Run(ctx, b, st.Store, opt)
	if err != nil {
		t.Fatal(err)
	}
	if rep2.Entries["unchanged"] != 6 || rep2.Entries["created"] != 0 || rep2.Entries["updated"] != 0 {
		t.Fatalf("second run entries = %v", rep2.Entries)
	}
	// A changed post is updated in place.
	b.Posts[1].ModifiedGMT = "2026-12-01 10:00:00"
	b.Posts[1].Content += "<p>New paragraph.</p>"
	rep3, _ := Run(ctx, b, st.Store, opt)
	if rep3.Entries["updated"] != 1 {
		t.Fatalf("third run entries = %v", rep3.Entries)
	}

	// Every old URL answers 200 or 301 to a 200.
	srv := &web.Server{Reg: reg}
	results := CheckURLs(srv.Handler(), "example.com", append(rep.OldURLs, "/category/covid/", "/category/covid", "/author/kush/"))
	for _, r := range results {
		if !r.OK {
			t.Errorf("%s: %d -> %d via %v", r.Path, r.Status, r.Final, r.Chain)
		}
	}
	byPath := map[string]URLResult{}
	for _, r := range results {
		byPath[r.Path] = r
	}
	if r := byPath["/"]; r.Status != 200 {
		t.Errorf("front page = %+v", r)
	}
	if r := byPath["/contact/standings/"]; r.Status != 301 || r.Chain[0] != "/standings/" {
		t.Errorf("child page = %+v", r)
	}
	if r := byPath["/cart/"]; r.Status != 301 || r.Chain[0] != "/" {
		t.Errorf("cart = %+v", r)
	}
	if r := byPath["/wp-content/uploads/2026/01/anfield.jpg"]; r.Status != 200 {
		t.Errorf("upload = %+v", r)
	}
	// The planted PHP file was not copied, and is never served.
	bad := CheckURLs(srv.Handler(), "example.com", []string{"/wp-content/uploads/2026/01/shell.php", "/wp-content/uploads/../site.db"})
	for _, r := range bad {
		if r.Final != 404 {
			t.Errorf("%s answered %d", r.Path, r.Final)
		}
	}
	// The posts page lists posts; /home/ redirects to the front page.
	if r := CheckURLs(srv.Handler(), "example.com", []string{"/blog-2/", "/home/"}); r[0].Status != 200 || r[1].Status != 301 || r[1].Chain[0] != "/" {
		t.Errorf("blog/home = %+v", r)
	}
	// Comments arrive threaded; the held one stays pending.
	if rep.Comments != 3 {
		t.Errorf("comments imported = %d", rep.Comments)
	}
	threads, total, _, err := st.Store.CommentThreads(ctx, e.ID, 1, 0)
	if err != nil || total != 2 || len(threads) != 1 || threads[0].AuthorName != "Sam & Jo" || len(threads[0].Replies) != 1 ||
		threads[0].Body != "Great quiz!\n\nLine two\nnext" {
		t.Errorf("threads = %+v (total %d, err %v)", threads, total, err)
	}
	if _, n, _ := st.Store.ListComments(ctx, site.CommentQuery{Status: "pending"}); n != 1 {
		t.Errorf("pending = %d", n)
	}
	if _, err := Run(ctx, b, st.Store, opt); err != nil {
		t.Fatal(err)
	}
	if _, n, _ := st.Store.ListComments(ctx, site.CommentQuery{Status: "all"}); n != 3 {
		t.Errorf("after a re-run there are %d comments", n)
	}
	// The menu points at the new paths.
	menu, _ := st.Store.Menu(ctx, "primary")
	if len(menu) != 2 || menu[1].URL != "/standings/" || menu[1].Children[0].URL != "/category/liverpool/" {
		t.Errorf("menu = %+v", menu)
	}
}

func TestParseBundle(t *testing.T) {
	raw := "Deprecated: something\n@@SHEAF-BUNDLE-BEGIN@@\n" +
		`{"format":"sheaf-wp-bundle","version":1,"site":{"home":"https://x.com/"},"seo":[],"posts":[{"id":1,"meta":[],"terms":[]}],
		"redirections":[{"sources":{"0":{"pattern":"a","comparison":"exact"}},"url_to":"/","code":301,"status":"active"}]}` +
		"\n@@SHEAF-BUNDLE-END@@\nPHP Notice: trailing"
	b, err := Parse([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	if b.Site.Home != "https://x.com/" || len(b.Posts) != 1 || len(b.Redirections[0].Sources) != 1 {
		t.Fatalf("bundle = %+v", b)
	}
}

func TestWrapFAQTolerant(t *testing.T) {
	c := newConverter(nil, nil)
	src := `<h2 id="faq">Frequently Asked Questions</h2>
<h3>How old is Kylian Mbappé?</h3><p>27.</p>
<h3>Q1. Where was he born?</h3><p>Paris.</p>
<h2>Related</h2><p>More quizzes.</p>
<script type="application/ld+json">{"@type":"FAQPage","mainEntity":[
{"@type":"Question","name":"Where was he born?","acceptedAnswer":{"text":"Paris."}},
{"@type":"Question","name":"How old is Kylian Mbappé?","acceptedAnswer":{"text":"27."}},
{"@type":"Question","name":"Which club?","acceptedAnswer":{"text":"Real Madrid."}}]}</script>`
	out := c.convertPost(src)
	if got := strings.Join(types(out.Doc.Blocks), " "); got != "heading section heading paragraph" {
		t.Fatalf("types = %s", got)
	}
	if len(out.Doc.Blocks[1].Children) != 4 || len(out.FAQ) != 1 || out.FAQ[0].Q != "Which club?" {
		t.Fatalf("faq children %d, kept %v", len(out.Doc.Blocks[1].Children), out.FAQ)
	}
}

func TestWrapFAQIgnoresQuotes(t *testing.T) {
	blocks := []*content.Block{
		content.H(3, "Why?"), content.Para("Because."), content.H(3, `What is the "Group of Death"?`), content.Para("H."),
	}
	out, missing, ok := wrapFAQ(blocks, []faqPair{{Q: "Why?"}, {Q: "What is the Group of Death?"}})
	if !ok || len(missing) != 0 || len(out) != 1 || len(out[0].Children) != 4 {
		t.Fatalf("ok=%v missing=%v blocks=%d", ok, missing, len(out))
	}
}

func TestWrapFAQAccentsAndRewording(t *testing.T) {
	blocks := []*content.Block{
		content.H(3, "Who won the Copa América?"), content.Para("A."),
		content.H(3, "Worded another way?"), content.Para("B."),
		content.H(3, "Who is Atlético's manager?"), content.Para("C."),
		content.H(3, "How did you score"), content.Para("D."),
	}
	out, missing, ok := wrapFAQ(blocks, []faqPair{{Q: "Who won the Copa America?"}, {Q: "A second question?"}, {Q: "Who is Atletico's manager?"}})
	if !ok || len(missing) != 1 || len(out) != 3 || len(out[0].Children) != 6 {
		t.Fatalf("ok=%v missing=%v blocks=%d", ok, missing, len(out))
	}
}

// The last answer must not swallow the rest of the page.
func TestWrapFAQStopsAtLayoutChange(t *testing.T) {
	pairs := []faqPair{{Q: "Why?"}, {Q: "How?"}}
	for _, stop := range []string{"columns", "section", "divider"} {
		blocks := []*content.Block{
			content.H(3, "Why?"), content.Para("Because."), content.H(3, "How?"), content.Para("So."),
			{Type: stop}, content.Para("After."),
		}
		out, missing, ok := wrapFAQ(blocks, pairs)
		if !ok || len(missing) != 0 {
			t.Fatalf("%s: ok=%v missing=%v", stop, ok, missing)
		}
		if len(out) != 3 || out[0].Type != "section" || len(out[0].Children) != 4 {
			t.Errorf("%s: wrong shape: %d blocks, %d in the faq", stop, len(out), len(out[0].Children))
		}
	}
}
