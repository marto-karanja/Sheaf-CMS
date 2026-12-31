package cutover

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func page(title, desc, canonical, robots, h1 string, ld string, words int) string {
	return fmt.Sprintf(`<!doctype html><html lang="en-US"><head><title>%s</title>
<meta name="description" content="%s"><link rel="canonical" href="%s"><meta name="robots" content="%s">
<script type="application/ld+json">%s</script></head><body><nav><a href="/about/">About</a></nav><h1>%s</h1><p>%s</p><img src="/a.jpg"></body></html>`,
		title, desc, canonical, robots, ld, h1, strings.Repeat("word ", words))
}

func TestCompare(t *testing.T) {
	article := `{"@graph":[{"@type":"Article"},{"@type":"BreadcrumbList"},{"@type":"WebSite"}]}`
	oldSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/same/":
			fmt.Fprint(w, page("Same – Site", "A description", "https://x.test/same/", "index, follow, max-image-preview:large", "Same", article, 500))
		case "/lost/":
			fmt.Fprint(w, page("Lost – Site", "Has a description", "https://x.test/lost/", "index", "Lost", article, 500))
		case "/moved/":
			http.Redirect(w, r, "/moved-here/", http.StatusMovedPermanently)
		case "/moved-here/":
			fmt.Fprint(w, page("Moved", "d", "https://x.test/moved-here/", "index", "Moved", article, 100))
		case "/gone-in-new/":
			fmt.Fprint(w, page("G", "d", "https://x.test/gone-in-new/", "index", "G", article, 100))
		}
	}))
	defer oldSrv.Close()
	newSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != "x.test" {
			http.Error(w, "wrong host "+r.Host, 421)
			return
		}
		switch r.URL.Path {
		case "/same/":
			// robots differ only in WordPress's extra directives; same words.
			fmt.Fprint(w, page("Same – Site", "A description", "https://x.test/same/", "index", "Same", article, 450))
		case "/lost/":
			fmt.Fprint(w, page("Lost – Site", "", "https://x.test/lost/", "noindex", "Lost", `{"@type":"WebSite"}`, 200))
		case "/moved/":
			http.Redirect(w, r, "/moved-here/", http.StatusMovedPermanently)
		case "/moved-here/":
			fmt.Fprint(w, page("Moved", "d", "https://x.test/moved-here/", "index", "Moved", article, 100))
		default:
			http.NotFound(w, r)
		}
	}))
	defer newSrv.Close()

	rs := Compare(context.Background(), Options{
		Old: Target{Base: oldSrv.URL}, New: Target{Base: newSrv.URL, Host: "x.test"},
		Paths: []string{"/same/", "/lost/", "/moved/", "/gone-in-new/"}, Concurrency: 2,
	})
	by := map[string]Result{}
	for _, r := range rs {
		by[r.Path] = r
	}
	if d := by["/same/"].Diffs; len(d) != 0 {
		t.Errorf("same: %+v", d)
	}
	if d := by["/moved/"].Diffs; len(d) != 0 || by["/moved/"].New.Redirects != 1 || by["/moved/"].New.FinalPath != "/moved-here/" {
		t.Errorf("moved: %+v %+v", d, by["/moved/"].New)
	}
	got := map[string]Severity{}
	for _, d := range by["/lost/"].Diffs {
		got[d.Field] = d.Severity
	}
	for field, sev := range map[string]Severity{"robots": Hard, "meta description": Hard, "structured data": Hard, "words": Warn} {
		if got[field] != sev {
			t.Errorf("lost: %s = %q, want %q (%v)", field, got[field], sev, by["/lost/"].Diffs)
		}
	}
	if d := by["/gone-in-new/"].Diffs; len(d) == 0 || d[0].Field != "status" || d[0].Severity != Hard {
		t.Errorf("gone: %+v", d)
	}
	sum := Summarize(rs)
	if sum.Pages != 4 || sum.Identical != 2 || sum.WithHard != 2 {
		t.Errorf("summary: %+v", sum)
	}
}

func TestNginxVhost(t *testing.T) {
	p, err := NginxVhost("futbol", []string{"futboltrivia.site"}, "127.0.0.1:8740")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"server_name futboltrivia.site www.futboltrivia.site;", "proxy_pass http://127.0.0.1:8740;", "CF-Connecting-IP $http_cf_connecting_ip",
		"futboltrivia_site.access.log"} {
		if !strings.Contains(p.Vhost, want) {
			t.Errorf("vhost lacks %q", want)
		}
	}
	if strings.Contains(p.Vhost, "8080") {
		t.Error("vhost still points at Apache")
	}
	for _, want := range []string{"Rollback", "nginx -t", "sheaf cutover check futbol", "wp db export"} {
		if !strings.Contains(p.Steps, want) {
			t.Errorf("steps lack %q", want)
		}
	}
	for _, bad := range []struct{ up string }{{"0.0.0.0:80"}, {"example.com:80"}, {"127.0.0.1"}} {
		if _, err := NginxVhost("x", []string{"a.test"}, bad.up); err == nil {
			t.Errorf("upstream %q accepted", bad.up)
		}
	}
	if _, err := NginxVhost("x", []string{"a.test; rm -rf /"}, "127.0.0.1:8740"); err == nil {
		t.Error("domain with shell characters accepted")
	}
}

func TestCompareEquivalences(t *testing.T) {
	snap := func(robots, canonical string, types ...string) Page {
		return Page{Status: 200, Robots: robots, Canonical: canonical, SchemaTypes: types}
	}
	for name, c := range map[string]struct {
		old, new Page
		field    string
		want     Severity // "" means no difference reported
	}{
		"article family":       {snap("", "", "BlogPosting"), snap("", "", "Article"), "structured data", ""},
		"static page":          {snap("", "", "Article"), snap("", "", "WebPage"), "structured data", Warn},
		"article lost":         {snap("", "", "Article"), snap("", ""), "structured data", Hard},
		"faq lost":             {snap("", "", "FAQPage"), snap("", "", "WebPage"), "structured data", Hard},
		"noindex no canonical": {snap("noindex", ""), snap("noindex", "/c/"), "canonical", Warn},
		"canonical changed":    {snap("", "/a/"), snap("", "/b/"), "canonical", Hard},
	} {
		var got Severity
		for _, d := range Diffs(c.old, c.new) {
			if d.Field == c.field {
				got = d.Severity
			}
		}
		if got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}
