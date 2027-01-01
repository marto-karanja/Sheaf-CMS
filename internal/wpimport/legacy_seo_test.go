package wpimport

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/marto-karanja/sheaf-cms/internal/site"
	"github.com/marto-karanja/sheaf-cms/internal/tenant"
)

func TestDecodeEntities(t *testing.T) {
	for in, want := range map[string]string{
		"Who It&rsquo;s Best For": "Who It’s Best For", "A &amp; B": "A & B", "Q&#038;A": "Q&A", "Don&#8217;t": "Don’t",
		"Tom&nbsp;Jerry": "Tom Jerry", "&ldquo;Hi&rdquo; &ndash; ok": "“Hi” – ok", "plain": "plain", "&lt;b&gt;": "<b>",
	} {
		if got := decodeEntities(in); got != want {
			t.Errorf("decodeEntities(%q) = %q, want %q", in, got, want)
		}
	}
}

// Things found comparing a real site: named entities in titles, a noindex set on
// a category, a description that started with a label, and WooCommerce's empty
// category archives.
func TestImportKeepsTermRobotsAndCleansTitles(t *testing.T) {
	ctx := context.Background()
	themes, _ := filepath.Abs("../../themes")
	reg, err := tenant.Open(filepath.Join(t.TempDir(), "data"), themes)
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	st, err := reg.AddSite(ctx, "ex", "Example", "article", []string{"example.com"})
	if err != nil {
		t.Fatal(err)
	}
	b := &Bundle{
		Format: "sheaf-wp-bundle", Version: 1,
		Site: SiteInfo{Home: "https://example.com/", SiteURL: "https://example.com/", Name: "Example",
			PermalinkStructure: "/%postname%/", PostsPerPage: 10, BlogPublic: 1, Language: "en-US"},
		Terms: []Term{
			{ID: 3, Taxonomy: "category", Slug: "thin", Name: "Thin &amp; Small", Count: 1, Link: "https://example.com/category/thin/",
				Meta: PHPMap{"rank_math_robots": []any{"noindex"}}},
			{ID: 4, Taxonomy: "category", Slug: "normal", Name: "Normal", Count: 1, Link: "https://example.com/category/normal/",
				Meta: PHPMap{"rank_math_robots": []any{"index"}}},
			{ID: 5, Taxonomy: "category", Slug: "plain", Name: "Plain", Count: 1, Link: "https://example.com/category/plain/"},
		},
		ProductTerms: []WooTerm{{ID: 9, Slug: "uncategorized", Name: "Uncategorized", Link: "https://example.com/product-category/uncategorized/"}},
		Posts: []Post{
			{ID: 1, Type: "post", Status: "publish", Slug: "payoneer", Title: "Payoneer Review: Who It&rsquo;s Best For",
				Content:   `<div style="x"><strong style="y">Quick Answer:</strong><p>To get paid, open a receiving account.</p></div><p>More.</p>`,
				DateGMT:   "2026-11-01 10:00:00",
				Permalink: "https://example.com/payoneer/", Terms: TermIDMap{"category": {3}},
				Meta: PHPMap{"rank_math_title": "Payoneer Review: Who It&rsquo;s Best For", "rank_math_description": "Safaricom&#039;s portal &amp; more"}},
		},
	}
	rep, err := Run(ctx, b, st.Store, Options{})
	if err != nil || len(rep.Errors) != 0 {
		t.Fatalf("import: %v %v", err, rep.Errors)
	}
	for slug, want := range map[string]string{"thin": "noindex", "normal": "", "plain": ""} {
		term, err := st.Store.TermBySlug(ctx, "category", slug)
		if err != nil || term.Robots != want {
			t.Errorf("term %s robots = %q (%v), want %q", slug, robotsOrNil(term), err, want)
		}
	}
	if term, _ := st.Store.TermBySlug(ctx, "category", "thin"); term == nil || term.Name != "Thin & Small" {
		t.Errorf("term name = %+v", term)
	}
	e, err := st.Store.GetEntryBySlug(ctx, "payoneer")
	if err != nil {
		t.Fatal(err)
	}
	if e.Title != "Payoneer Review: Who It’s Best For" {
		t.Errorf("title = %q", e.Title)
	}
	if e.Excerpt != "To get paid, open a receiving account." {
		t.Errorf("excerpt = %q", e.Excerpt)
	}
	if e.SEO.Title != "Payoneer Review: Who It’s Best For" || e.SEO.Description != "Safaricom's portal & more" {
		t.Errorf("SEO title %q description %q", e.SEO.Title, e.SEO.Description)
	}
	// With no products in the shop, WooCommerce's empty category archive is not an address to keep.
	for _, u := range rep.OldURLs {
		if strings.Contains(u, "product-category") {
			t.Errorf("old URL list has %s", u)
		}
	}
}

func robotsOrNil(t *site.Term) string {
	if t == nil {
		return "(none)"
	}
	return t.Robots
}
