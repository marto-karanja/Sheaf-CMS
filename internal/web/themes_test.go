package web

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/marto-karanja/sheaf-cms/internal/cache"
	"github.com/marto-karanja/sheaf-cms/internal/content"
	"github.com/marto-karanja/sheaf-cms/internal/seed"
	"github.com/marto-karanja/sheaf-cms/internal/site"
	"github.com/marto-karanja/sheaf-cms/internal/tenant"
	"github.com/marto-karanja/sheaf-cms/internal/theme"
)

var allThemes = []string{"article", "magazine", "tool"}

// sample section data for every core section.
func sampleSection(kind string) (string, map[string]any, []*content.Block) {
	switch kind {
	case "hero":
		return "centered", map[string]any{"title": "Hero title", "subtitle": "Hero sub", "cta_label": "Go", "cta_href": "/go/"}, nil
	case "feature-grid":
		return "three", map[string]any{"title": "Features", "items": []any{map[string]any{"title": "One", "text": "First"}, map[string]any{"title": "Two"}}}, nil
	case "cta":
		return "band", map[string]any{"title": "Call", "text": "to action", "label": "Click", "href": "/x/"}, nil
	case "faq":
		return "accordion", map[string]any{"title": "Questions"}, []*content.Block{content.H(3, "Why?"), content.Para("Because.")}
	case "pricing":
		return "cards", map[string]any{"title": "Plans", "cta_href": "/buy/", "items": []any{
			map[string]any{"name": "Free", "price": "$0", "features": []any{"One", "Two"}, "cta_label": "Start"},
			map[string]any{"name": "Pro", "price": "$9", "period": "month", "highlight": true}}}, nil
	case "testimonials":
		return "cards", map[string]any{"title": "Kind words", "items": []any{map[string]any{"quote": "Great.", "name": "Ann", "role": "CEO"}}}, nil
	case "comparison-table":
		return "table", map[string]any{"title": "Compare", "columns": []any{"A", "B"}, "rows": []any{map[string]any{"label": "Speed", "values": []any{"fast", "slow"}}}}, nil
	case "logo-strip":
		return "strip", map[string]any{"title": "Seen in", "items": []any{map[string]any{"name": "Daily News"}, map[string]any{"name": "Logo", "src": "/l.png", "href": "https://example.com/"}}}, nil
	case "stats":
		return "row", map[string]any{"title": "Numbers", "items": []any{map[string]any{"value": "430", "label": "Posts"}}}, nil
	case "content":
		return "narrow", map[string]any{"title": "Body"}, []*content.Block{content.Para("Some text.")}
	case "tool":
		return "full", map[string]any{"title": "Invoice generator", "privacy_note": "Nothing is uploaded."}, []*content.Block{content.HTML("<div id=\"tool\">tool</div>")}
	}
	return "", nil, nil
}

func TestThemesLoadAndRenderEverySection(t *testing.T) {
	for _, name := range allThemes {
		th, err := theme.Load(themesDir(t), name, "")
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		kinds := append([]string{}, content.CoreSections...)
		if _, ok := th.Manifest.Sections["tool"]; ok {
			kinds = append(kinds, "tool")
		}
		for _, kind := range kinds {
			if _, ok := th.Manifest.Sections[kind]; !ok {
				t.Errorf("%s: theme.json does not declare section %q", name, kind)
				continue
			}
			variant, data, kids := sampleSection(kind)
			if errs := th.ValidateSection(kind, variant, data); len(errs) > 0 {
				t.Errorf("%s/%s: sample data invalid: %v", name, kind, errs)
			}
			b := content.Section(kind, variant, data, kids...)
			if err := content.Validate(content.NewDoc(b), &content.ValidateOptions{Section: th.ValidateSection}); err != nil {
				t.Errorf("%s/%s: %v", name, kind, err)
			}
			r, err := content.Render(content.NewDoc(b), content.RenderOptions{Section: th.RenderSection})
			if err != nil {
				t.Errorf("%s/%s: render: %v", name, kind, err)
				continue
			}
			out := r.HTML
			if strings.Contains(out, "<no value>") || strings.Contains(out, "ZgotmplZ") {
				t.Errorf("%s/%s: template left a gap: %s", name, kind, out)
			}
			if data["title"] != nil && !strings.Contains(out, data["title"].(string)) {
				t.Errorf("%s/%s: title missing from output", name, kind)
			}
			if !strings.Contains(out, `id="`+b.ID+`"`) {
				t.Errorf("%s/%s: section id missing", name, kind)
			}
		}
	}
}

func TestEveryThemeServesEveryPageKind(t *testing.T) {
	for _, name := range allThemes {
		t.Run(name, func(t *testing.T) {
			reg, err := tenant.Open(t.TempDir(), themesDir(t))
			if err != nil {
				t.Fatal(err)
			}
			defer reg.Close()
			reg.GenTTL = 0
			ctx := context.Background()
			st, err := reg.AddSite(ctx, "demo", "Demo Site", name, []string{"demo.test"})
			if err != nil {
				t.Fatal(err)
			}
			if err := seed.Demo(ctx, st.Store); err != nil {
				t.Fatal(err)
			}
			h := (&Server{Reg: reg, Cache: cache.New(8 << 20)}).Handler()
			for path, want := range map[string][]string{
				"/":                 {"<h1", "Weekly Notes", `class="card`},
				"/page/2/":          {"How to Write an Invoice"},
				post:                {"<h1>How to Write an Invoice", "What every invoice needs", `id="what-every-invoice-needs"`},
				"/category/guides/": {"<h1>Guides</h1>"},
				"/no-such-page/":    {"Page not found"},
				"/about/":           {"<h1"},
			} {
				r := get(t, h, "demo.test", path)
				b := body(t, r)
				wantStatus := 200
				if path == "/no-such-page/" {
					wantStatus = 404
				}
				if r.StatusCode != wantStatus {
					t.Errorf("%s: status %d", path, r.StatusCode)
					continue
				}
				for _, w := range want {
					if !strings.Contains(b, w) {
						t.Errorf("%s: missing %q", path, w)
					}
				}
				if strings.Contains(b, "<no value>") || strings.Contains(b, "ZgotmplZ") {
					t.Errorf("%s: template left a gap", path)
				}
				if got := strings.Count(b, "<h1"); got != 1 && path != "/page/2/" && path != "/no-such-page/" {
					// the home page of the tool theme has its own hero h1; still exactly one
					t.Errorf("%s: %d h1 elements", path, got)
				}
			}
			home := body(t, get(t, h, "demo.test", "/"))
			switch name {
			case "magazine":
				for _, w := range []string{`class="masthead"`, `class="ticker"`, `class="lead"`, `class="sidebar"`, "Categories"} {
					if !strings.Contains(home, w) {
						t.Errorf("magazine home lacks %s", w)
					}
				}
				if single := body(t, get(t, h, "demo.test", post)); !strings.Contains(single, `class="sidebar"`) {
					t.Error("magazine article lacks a sidebar")
				}
			case "tool":
				if !strings.Contains(home, "header-cta") || !strings.Contains(home, "Get a Quote") {
					t.Error("tool header lacks the call-to-action button")
				}
				if !strings.Contains(home, "footer-cols") {
					t.Error("tool footer lacks columns")
				}
			}
			// CSS stays small: it is inlined on every page.
			if r := get(t, h, "demo.test", "/"); len(body(t, r)) > 120<<10 {
				t.Errorf("home page is %d bytes", len(body(t, get(t, h, "demo.test", "/"))))
			}
		})
	}
}

// TestSwitchingThemesKeepsContent switches a site between themes; sections
// the new theme declares differently must still render.
func TestSwitchingThemesKeepsContent(t *testing.T) {
	reg, err := tenant.Open(t.TempDir(), themesDir(t))
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	reg.GenTTL = 0
	ctx := context.Background()
	st, err := reg.AddSite(ctx, "demo", "Demo", "article", []string{"demo.test"})
	if err != nil {
		t.Fatal(err)
	}
	if err := seed.Demo(ctx, st.Store); err != nil {
		t.Fatal(err)
	}
	h := (&Server{Reg: reg, Cache: cache.New(8 << 20)}).Handler()
	before := body(t, get(t, h, "demo.test", post))
	for _, name := range []string{"magazine", "tool", "article"} {
		if err := reg.SetTheme(ctx, "demo", name); err != nil {
			t.Fatalf("switch to %s: %v", name, err)
		}
		after := body(t, get(t, h, "demo.test", post))
		if !strings.Contains(after, "Net 30 is common") || !strings.Contains(after, "<h1>How to Write an Invoice") {
			t.Errorf("%s: content lost after the switch", name)
		}
	}
	_ = before
}

// TestThemeRenderTime compares uncached render cost across themes. Absolute
// times vary a lot between machines (and between runs on a busy one), so the
// check is relative and loose: no theme may cost vastly more than the plain
// article theme. The M1 gate for absolute speed is BenchmarkArticleUncached.
func TestThemeRenderTime(t *testing.T) {
	best := map[string]time.Duration{}
	for _, name := range allThemes {
		reg, err := tenant.Open(t.TempDir(), themesDir(t))
		if err != nil {
			t.Fatal(err)
		}
		reg.GenTTL = 0
		ctx := context.Background()
		st, _ := reg.AddSite(ctx, "demo", "Demo", name, []string{"demo.test"})
		_ = seed.Demo(ctx, st.Store)
		h := (&Server{Reg: reg}).Handler() // no cache
		for _, p := range []string{"/", post, "/category/guides/"} {
			if r := get(t, h, "demo.test", p); r.StatusCode != http.StatusOK {
				t.Fatalf("%s %s: %d", name, p, r.StatusCode)
			}
		}
		for round := 0; round < 3; round++ {
			start := time.Now()
			const n = 15
			for i := 0; i < n; i++ {
				for _, p := range []string{"/", post, "/category/guides/"} {
					get(t, h, "demo.test", p)
				}
			}
			if per := time.Since(start) / (n * 3); best[name] == 0 || per < best[name] {
				best[name] = per
			}
		}
		reg.Close()
		t.Logf("%s: %v per uncached page (best of 3)", name, best[name])
	}
	for _, name := range allThemes[1:] {
		// Loose on purpose: timings on a busy machine swing several times
		// over. This only catches a template that is accidentally quadratic;
		// BenchmarkThemes gives the real numbers.
		if best[name] > 10*best["article"]+30*time.Millisecond {
			t.Errorf("%s costs %v per page, article %v", name, best[name], best["article"])
		}
	}
}

// manifest sanity: every declared section has a template (or the default).
func TestThemeManifestsMatchTemplates(t *testing.T) {
	for _, name := range allThemes {
		raw, err := os.ReadFile(filepath.Join(themesDir(t), name, "theme.json"))
		if err != nil {
			t.Fatal(err)
		}
		var m theme.Manifest
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatal(err)
		}
		for kind := range m.Sections {
			if _, err := os.Stat(filepath.Join(themesDir(t), name, "sections", kind+".html")); err != nil {
				t.Errorf("%s: section %q has no template", name, kind)
			}
		}
		_ = fmt.Sprint()
	}
}

const toolMarkup = `<div id="gen"><label for="n">Client</label><input id="n" type="text" placeholder="Name" onclick="evil()">` +
	`<select id="cur"><option value="usd">USD</option></select><textarea id="notes"></textarea>` +
	`<button id="go" type="button" onclick="evil()">Create</button><script>evil()</script>` +
	`<form action="https://evil.example/"><input name="x"></form><template id="row"><tr><td>x</td></tr></template></div>`

// TestToolSection checks a tool page keeps its form controls and loads only
// the files listed in the section, with no inline code getting through.
func TestToolSection(t *testing.T) {
	for _, name := range allThemes {
		reg, err := tenant.Open(t.TempDir(), themesDir(t))
		if err != nil {
			t.Fatal(err)
		}
		reg.GenTTL = 0
		ctx := context.Background()
		st, err := reg.AddSite(ctx, "demo", "Demo", name, []string{"demo.test"})
		if err != nil {
			t.Fatal(err)
		}
		h := (&Server{Reg: reg}).Handler()
		doc := content.NewDoc(content.Section("tool", "full", map[string]any{
			"title":   "Invoice Generator",
			"scripts": []any{"/wp-content/uploads/tools/inv/vendor.min.js", "/wp-content/uploads/tools/inv/app.js?v=4"},
			"styles":  []any{"/wp-content/uploads/tools/inv/app.css?v=4"},
		}, content.HTML(toolMarkup)))
		if _, err := st.Store.CreateEntry(ctx, newToolEntry(doc), "test", ""); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		b := body(t, get(t, h, "demo.test", "/invoice-generator/"))
		for _, want := range []string{
			`<input id="n"`, `<select id="cur">`, `<textarea id="notes">`, `<button id="go"`, `<template id="row">`,
			`<script src="/wp-content/uploads/tools/inv/app.js?v=4" defer>`, `<link rel="stylesheet" href="/wp-content/uploads/tools/inv/app.css?v=4">`,
		} {
			if !strings.Contains(b, want) {
				t.Errorf("%s: missing %s", name, want)
			}
		}
		for _, bad := range []string{"evil()", "onclick", "evil.example", "<form"} {
			if strings.Contains(b, bad) {
				t.Errorf("%s: %q got through the sanitizer", name, bad)
			}
		}
		if n := strings.Count(b, "<script src="); n != 2 {
			t.Errorf("%s: %d external scripts, want 2", name, n)
		}
		// Scripts outside uploads are refused by the section's schema.
		bad := content.NewDoc(content.Section("tool", "full", map[string]any{"scripts": []any{"https://evil.example/x.js"}}, content.HTML("<p>x</p>")))
		in := newToolEntry(bad)
		in.Slug, in.Title = "bad-tool", "Bad tool"
		if _, err := st.Store.CreateEntry(ctx, in, "test", ""); err == nil {
			t.Errorf("%s: a script from another host was accepted", name)
		}
		reg.Close()
	}
}

func newToolEntry(doc *content.Doc) site.NewEntry {
	return site.NewEntry{Type: "landing", Slug: "invoice-generator", Title: "Free Invoice Generator", Status: "published", Doc: doc}
}

func TestMetricsAndReadiness(t *testing.T) {
	_, _, h := setup(t)
	get(t, h, "demo.test", "/")
	get(t, h, "demo.test", "/")
	get(t, h, "demo.test", "/nope/")
	local := func(path string, hdr map[string]string) *http.Response {
		req := httptest.NewRequest("GET", path, nil)
		req.RemoteAddr = "127.0.0.1:5555"
		req.Host = "demo.test"
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Result()
	}
	b := body(t, local("/metrics", nil))
	for _, want := range []string{`sheaf_requests_total{site="demo",kind="page",status="2xx"} 2`, `status="4xx"`, "sheaf_render_seconds_count", `sheaf_cache_requests_total{result="hit"} 1`, "sheaf_sites 1"} {
		if !strings.Contains(b, want) {
			t.Errorf("metrics lack %q:\n%s", want, b)
		}
	}
	// Behind the proxy (forwarding headers) or from another address: not public.
	if r := local("/metrics", map[string]string{"X-Forwarded-For": "1.2.3.4"}); r.StatusCode != 404 {
		t.Errorf("proxied /metrics: %d", r.StatusCode)
	}
	req := httptest.NewRequest("GET", "/metrics", nil)
	req.RemoteAddr = "203.0.113.9:1234"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 404 {
		t.Errorf("remote /metrics: %d", rec.Code)
	}
	if r := local("/readyz", nil); r.StatusCode != 200 || !strings.Contains(body(t, r), "ok 1 sites") {
		t.Errorf("readyz: %d", r.StatusCode)
	}
}

func benchTheme(b *testing.B, name, path string) {
	reg, err := tenant.Open(b.TempDir(), themesDir(b))
	if err != nil {
		b.Fatal(err)
	}
	defer reg.Close()
	reg.GenTTL = 0
	ctx := context.Background()
	st, _ := reg.AddSite(ctx, "demo", "Demo", name, []string{"demo.test"})
	_ = seed.Demo(ctx, st.Store)
	h := (&Server{Reg: reg}).Handler()
	get(b, h, "demo.test", path)
	b.ResetTimer()
	for b.Loop() {
		get(b, h, "demo.test", path)
	}
}

func BenchmarkThemes(b *testing.B) {
	for _, name := range allThemes {
		for path, label := range map[string]string{"/": "home", post: "article", "/category/guides/": "category", "/no-such/": "404"} {
			b.Run(name+"/"+label, func(b *testing.B) { benchTheme(b, name, path) })
		}
	}
}

// A static front page on the magazine theme takes its h1 from the page's own
// heading and lists the latest posts under it.
func TestStaticFrontPage(t *testing.T) {
	reg, err := tenant.Open(t.TempDir(), themesDir(t))
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	reg.GenTTL = 0
	ctx := context.Background()
	st, err := reg.AddSite(ctx, "demo", "Demo Site", "magazine", []string{"demo.test"})
	if err != nil {
		t.Fatal(err)
	}
	if err := seed.Demo(ctx, st.Store); err != nil {
		t.Fatal(err)
	}
	home, err := st.Store.CreateEntry(ctx, site.NewEntry{Type: "page", Slug: "home", Title: "Home", Status: "published",
		Doc: content.NewDoc(content.H(2, "All the trivia"), content.Para("Welcome in."))}, "test", "")
	if err != nil {
		t.Fatal(err)
	}
	set := st.Store.Settings()
	set.FrontPage, set.TitleSeparator = home.Slug, "-"
	if err := st.Store.SaveSettings(ctx, set, "test"); err != nil {
		t.Fatal(err)
	}
	h := (&Server{Reg: reg}).Handler()
	b := body(t, get(t, h, "demo.test", "/"))
	for _, want := range []string{"<h1>All the trivia</h1>", "Welcome in.", "Latest articles", `class="card`} {
		if !strings.Contains(b, want) {
			t.Errorf("front page lacks %q", want)
		}
	}
	if n := strings.Count(b, "All the trivia</h"); n != 1 {
		t.Errorf("front heading appears %d times", n)
	}
	if n := strings.Count(b, "<h1"); n != 1 {
		t.Errorf("%d h1 elements", n)
	}
	if b := body(t, get(t, h, "demo.test", "/category/guides/")); !strings.Contains(b, "<title>Guides - "+set.Title+"</title>") {
		t.Error("title separator not used")
	}
	if _, err := st.Store.CreateEntry(ctx, site.NewEntry{Type: "page", Slug: "news", Title: "News", Status: "published",
		Doc: content.NewDoc(content.Para("x"))}, "test", ""); err != nil {
		t.Fatal(err)
	}
	set.PostsPage = "news"
	if err := st.Store.SaveSettings(ctx, set, "test"); err != nil {
		t.Fatal(err)
	}
	if b := body(t, get(t, h, "demo.test", "/news/")); !strings.Contains(b, "<title>News - "+set.Title+"</title>") {
		t.Error("posts page does not use its page's title")
	}
}

// Static pages and the posts page keep a BreadcrumbList (sites migrated from
// WordPress had one); the front page does not. A category marked noindex stays
// out of search results and the sitemap.
func TestBreadcrumbsAndTermRobots(t *testing.T) {
	reg, err := tenant.Open(t.TempDir(), themesDir(t))
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	reg.GenTTL = 0
	ctx := context.Background()
	st, err := reg.AddSite(ctx, "demo", "Demo Site", "article", []string{"demo.test"})
	if err != nil {
		t.Fatal(err)
	}
	if err := seed.Demo(ctx, st.Store); err != nil {
		t.Fatal(err)
	}
	mk := func(typ, slug, title string) *site.Entry {
		e, err := st.Store.CreateEntry(ctx, site.NewEntry{Type: typ, Slug: slug, Title: title, Status: "published",
			Doc: content.NewDoc(content.Para("Text for " + title + "."))}, "test", "")
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	home, about, blog := mk("page", "home", "Home"), mk("page", "about", "About"), mk("page", "blog", "Blog")
	tool := mk("landing", "invoice-generator", "Invoice Generator")
	_, _, _ = home, about, tool
	if _, err := st.Store.CreateEntry(ctx, site.NewEntry{Type: "post", Slug: "thin-post", Title: "Thin post", Status: "published", Categories: []string{"thin-stuff"},
		Doc: content.NewDoc(content.Para("Hello."))}, "test", ""); err != nil {
		t.Fatal(err)
	}
	set := st.Store.Settings()
	set.FrontPage, set.PostsPage = "home", blog.Slug
	if err := st.Store.SaveSettings(ctx, set, "test"); err != nil {
		t.Fatal(err)
	}
	if err := st.Store.UpsertTerm(ctx, site.ImportedTerm{Taxonomy: "category", Slug: "thin-stuff", Name: "Thin Stuff", Robots: "noindex"}); err != nil {
		t.Fatal(err)
	}
	h := (&Server{Reg: reg}).Handler()
	crumbs := func(path string) bool {
		return strings.Contains(body(t, get(t, h, "demo.test", path)), `"BreadcrumbList"`)
	}
	if !crumbs("/about/") {
		t.Error("a static page lacks breadcrumbs")
	}
	if !crumbs("/invoice-generator/") {
		t.Error("a landing page lacks breadcrumbs")
	}
	if b := body(t, get(t, h, "demo.test", "/invoice-generator/")); !strings.Contains(b, `"WebPage"`) {
		t.Error("a landing page has no page-level structured data")
	}
	if !crumbs("/blog/") {
		t.Error("the posts page lacks breadcrumbs")
	}
	if crumbs("/") {
		t.Error("the front page has breadcrumbs")
	}
	b := body(t, get(t, h, "demo.test", "/about/"))
	if !strings.Contains(b, `"name":"About"`) || !strings.Contains(b, `"position":2`) {
		t.Errorf("breadcrumb content: %.400s", b)
	}

	// A noindex category: the archive says so, and the sitemap leaves it out.
	b = body(t, get(t, h, "demo.test", "/category/thin-stuff/"))
	if !strings.Contains(b, `<meta name="robots" content="noindex">`) {
		t.Errorf("noindex category archive: %.600s", b)
	}
	if b := body(t, get(t, h, "demo.test", "/category/guides/")); strings.Contains(b, `name="robots"`) {
		t.Error("an ordinary category got a robots tag")
	}
	sm := body(t, get(t, h, "demo.test", "/sitemap.xml"))
	if strings.Contains(sm, "/category/thin-stuff/") || !strings.Contains(sm, "/category/guides/") {
		t.Errorf("sitemap categories: %.800s", sm)
	}
}

// The tool theme gives a static front page the page's own heading as its h1.
func TestToolThemeFrontPage(t *testing.T) {
	reg, err := tenant.Open(t.TempDir(), themesDir(t))
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	reg.GenTTL = 0
	ctx := context.Background()
	st, err := reg.AddSite(ctx, "demo", "Demo Site", "tool", []string{"demo.test"})
	if err != nil {
		t.Fatal(err)
	}
	home, err := st.Store.CreateEntry(ctx, site.NewEntry{Type: "page", Slug: "home", Title: "Home", Status: "published",
		Doc: content.NewDoc(content.H(2, "Financial ToolBox Info"), content.Para("Welcome in."))}, "test", "")
	if err != nil {
		t.Fatal(err)
	}
	set := st.Store.Settings()
	set.FrontPage = home.Slug
	if err := st.Store.SaveSettings(ctx, set, "test"); err != nil {
		t.Fatal(err)
	}
	h := (&Server{Reg: reg}).Handler()
	b := body(t, get(t, h, "demo.test", "/"))
	if !strings.Contains(b, "<h1>Financial ToolBox Info</h1>") || !strings.Contains(b, "Welcome in.") || strings.Contains(b, "<h1>Home</h1>") {
		t.Errorf("front page heading: %.800s", b)
	}
	if n := strings.Count(b, "Financial ToolBox Info</h"); n != 1 {
		t.Errorf("front heading appears %d times", n)
	}
	// Other pages keep their own title.
	if _, err := st.Store.CreateEntry(ctx, site.NewEntry{Type: "page", Slug: "about", Title: "About", Status: "published",
		Doc: content.NewDoc(content.H(2, "Who we are"), content.Para("x"))}, "test", ""); err != nil {
		t.Fatal(err)
	}
	if b := body(t, get(t, h, "demo.test", "/about/")); !strings.Contains(b, "<h1>About</h1>") {
		t.Error("an ordinary page lost its title")
	}
}
