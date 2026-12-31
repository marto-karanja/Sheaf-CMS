package web

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/marto-karanja/sheaf-cms/internal/cache"
	"github.com/marto-karanja/sheaf-cms/internal/content"
	"github.com/marto-karanja/sheaf-cms/internal/seed"
	"github.com/marto-karanja/sheaf-cms/internal/tenant"
)

func themesDir(t testing.TB) string {
	_, file, _, _ := runtime.Caller(0)
	return filepath.Join(filepath.Dir(file), "..", "..", "themes")
}

func setup(t testing.TB) (*tenant.Registry, *tenant.Site, http.Handler) {
	t.Helper()
	reg, err := tenant.Open(t.TempDir(), themesDir(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.Close() })
	reg.GenTTL = 0
	st, err := reg.AddSite(context.Background(), "demo", "Demo Site", "article", []string{"demo.test", "alias.test"})
	if err != nil {
		t.Fatal(err)
	}
	if err := seed.Demo(context.Background(), st.Store); err != nil {
		t.Fatal(err)
	}
	srv := &Server{Reg: reg, Cache: cache.New(8 << 20)}
	return reg, st, srv.Handler()
}

func get(t testing.TB, h http.Handler, host, path string) *http.Response {
	t.Helper()
	req := httptest.NewRequest("GET", path, nil)
	req.Host = host
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec.Result()
}

func body(t testing.TB, r *http.Response) string {
	b, _ := io.ReadAll(r.Body)
	return string(b)
}

const post = "/how-to-write-an-invoice-that-gets-paid-on-time/"

func TestPages(t *testing.T) {
	_, _, h := setup(t)
	cases := []struct {
		path   string
		status int
		want   []string
	}{
		{"/", 200, []string{"<title>Demo Site</title>", "Weekly Notes #9", `rel="next"`, `"@type":"WebSite"`}},
		{"/page/2/", 200, []string{"Page 2 of 2", `rel="prev"`, "How to Write an Invoice"}},
		{post, 200, []string{
			`<h1>How to Write an Invoice That Gets Paid on Time</h1>`,
			`<link rel="canonical" href="https://demo.test` + post + `">`,
			`"@type":"Article"`, `"@type":"BreadcrumbList"`, `"@type":"FAQPage"`,
			`class="toc`, `<details class="faq__item">`, `<th scope="col">Term</th>`,
		}},
		{"/category/guides/", 200, []string{"<h1>Guides</h1>", "Five Budget Tools"}},
		{"/tag/freelancing/", 200, []string{"Tag", "freelancing"}},
		{"/start-here/", 200, []string{`class="hero hero--centered"`, "Get paid faster", `class="features`}},
		{"/about/", 200, []string{"<h1>About</h1>"}},
		{"/sitemap.xml", 200, []string{"<loc>https://demo.test" + post + "</loc>", "/category/guides/"}},
		{"/robots.txt", 200, []string{"Sitemap: https://demo.test/sitemap.xml"}},
		{"/feed/", 200, []string{"<rss", "<title>Weekly Notes #9</title>"}},
		{"/llms.txt", 200, []string{"# Demo Site", ".md)"}},
		{strings.TrimSuffix(post, "/") + ".md", 200, []string{"# How to Write an Invoice", "## What every invoice needs", "| Term | Meaning | Best for |"}},
		{"/no-such-page/", 404, []string{"Page not found"}},
		{"/page/9/", 404, nil},
	}
	for _, c := range cases {
		res := get(t, h, "demo.test", c.path)
		b := body(t, res)
		if res.StatusCode != c.status {
			t.Errorf("%s: status %d, want %d\n%s", c.path, res.StatusCode, c.status, b)
			continue
		}
		for _, w := range c.want {
			if !strings.Contains(b, w) {
				t.Errorf("%s: missing %q", c.path, w)
			}
		}
	}
}

func TestRedirects(t *testing.T) {
	_, st, h := setup(t)
	cases := map[string]string{
		strings.TrimSuffix(post, "/"): post, // add trailing slash
		"/blog" + post:                post, // non-canonical path -> canonical
		"/page/1/":                    "/",  // page 1 is the home page
		"/category/guides/page/1/":    "/category/guides/",
	}
	for from, to := range cases {
		res := get(t, h, "demo.test", from)
		if res.StatusCode != 301 || res.Header.Get("Location") != to {
			t.Errorf("%s: got %d %q, want 301 %q", from, res.StatusCode, res.Header.Get("Location"), to)
		}
	}
	// Registered redirects (e.g. from an import) win over routing.
	if err := st.Store.AddRedirect(context.Background(), "/old-url/", post, 301, "import", "test"); err != nil {
		t.Fatal(err)
	}
	if res := get(t, h, "demo.test", "/old-url/"); res.StatusCode != 301 || res.Header.Get("Location") != post {
		t.Errorf("registered redirect: %d %s", res.StatusCode, res.Header.Get("Location"))
	}
	// Unknown host.
	if res := get(t, h, "other.test", "/"); res.StatusCode != 404 {
		t.Errorf("unknown host: %d", res.StatusCode)
	}
	// Alias domain is served (canonical stays on the primary domain).
	if res := get(t, h, "alias.test", post); res.StatusCode != 200 {
		t.Errorf("alias: %d", res.StatusCode)
	}
}

func TestCacheAndInvalidation(t *testing.T) {
	_, st, h := setup(t)
	if r := get(t, h, "demo.test", post); r.Header.Get("X-Cache") != "MISS" {
		t.Fatal("first request should miss")
	}
	r := get(t, h, "demo.test", post)
	if r.Header.Get("X-Cache") != "HIT" {
		t.Fatal("second request should hit")
	}
	etag := r.Header.Get("ETag")
	req := httptest.NewRequest("GET", post, nil)
	req.Host = "demo.test"
	req.Header.Set("If-None-Match", etag)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 304 {
		t.Errorf("If-None-Match: %d", rec.Code)
	}

	// An edit through block ops changes the page and the slug; the old URL redirects.
	e, err := st.Store.GetEntryBySlug(context.Background(), strings.Trim(post, "/"))
	if err != nil {
		t.Fatal(err)
	}
	first := e.Doc.Blocks[0].ID
	newSlug := "invoice-guide"
	_, err = st.Store.ApplyOps(context.Background(), e.ID, e.Version, []content.Op{
		{Op: "replace_text", ID: first, Find: "A clear invoice", Replace: "A well-made invoice"},
		{Op: "set_meta", Meta: &content.MetaPatch{Slug: &newSlug}},
	}, "agent:test", "test edit")
	if err != nil {
		t.Fatal(err)
	}
	if r := get(t, h, "demo.test", post); r.StatusCode != 301 || r.Header.Get("Location") != "/invoice-guide/" {
		t.Errorf("old URL: %d %s", r.StatusCode, r.Header.Get("Location"))
	}
	r = get(t, h, "demo.test", "/invoice-guide/")
	if b := body(t, r); !strings.Contains(b, "A well-made invoice") {
		t.Error("edit not visible")
	}

	// A stale base version is a conflict naming the changed block.
	_, err = st.Store.ApplyOps(context.Background(), e.ID, e.Version, []content.Op{{Op: "delete_block", ID: first}}, "agent:test", "")
	if err == nil || !strings.Contains(err.Error(), first) {
		t.Errorf("want conflict naming %s, got %v", first, err)
	}
}

// TestRenderBudget is the milestone 1 gate: an uncached article render
// stays under 5 ms.
func TestRenderBudget(t *testing.T) {
	reg, _, _ := setup(t)
	reg.GenTTL = time.Second           // production setting
	h := (&Server{Reg: reg}).Handler() // no page cache: every request renders
	for range 20 {                     // warm up statement caches
		get(t, h, "demo.test", post)
	}
	const n = 200
	times := make([]time.Duration, n)
	for i := range n {
		start := time.Now()
		if r := get(t, h, "demo.test", post); r.StatusCode != 200 {
			t.Fatal(r.StatusCode)
		}
		times[i] = time.Since(start)
	}
	slices.Sort(times)
	median, p95 := times[n/2], times[n*95/100]
	t.Logf("uncached article render over %d requests: median %v, p95 %v", n, median, p95)
	if median > 5*time.Millisecond && !testing.Short() {
		t.Errorf("median render %v; budget is 5ms", median)
	}
}

func BenchmarkArticleUncached(b *testing.B) {
	reg, _, _ := setup(b)
	h := (&Server{Reg: reg}).Handler()
	b.ResetTimer()
	for b.Loop() {
		get(b, h, "demo.test", post)
	}
}

func BenchmarkArticleCached(b *testing.B) {
	_, _, h := setup(b)
	get(b, h, "demo.test", post)
	b.ResetTimer()
	for b.Loop() {
		get(b, h, "demo.test", post)
	}
}
