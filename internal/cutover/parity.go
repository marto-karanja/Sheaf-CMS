// Package cutover holds the tools used to switch a site from WordPress to the
// CMS: a page-by-page SEO comparison of the old and new site, and the nginx
// vhost with its rollback steps. Nothing here changes a server.
package cutover

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/html"
)

// Page is what search engines read from one URL.
type Page struct {
	URL         string   `json:"url"`
	Status      int      `json:"status"`
	FinalPath   string   `json:"final_path"` // after redirects
	Redirects   int      `json:"redirects"`
	Title       string   `json:"title"`
	Description string   `json:"description"`
	Canonical   string   `json:"canonical"` // path only
	Robots      string   `json:"robots"`
	H1          string   `json:"h1"`
	H1Count     int      `json:"h1_count"`
	SchemaTypes []string `json:"schema_types"`
	Words       int      `json:"words"`
	Links       int      `json:"internal_links"`
	Images      int      `json:"images"`
	Lang        string   `json:"lang"`
	Err         string   `json:"error,omitempty"`
}

// Severity of a difference.
type Severity string

const (
	Hard Severity = "hard" // would change rankings or break the page
	Warn Severity = "warn" // worth a look
)

// Diff is one difference between the old and new page.
type Diff struct {
	Field    string   `json:"field"`
	Old      string   `json:"old"`
	New      string   `json:"new"`
	Severity Severity `json:"severity"`
}

// Result compares one path.
type Result struct {
	Path  string `json:"path"`
	Old   Page   `json:"old"`
	New   Page   `json:"new"`
	Diffs []Diff `json:"diffs,omitempty"`
}

// Target is a site to fetch from. Host, when set, is sent as the Host header
// (to test Sheaf on a local port before DNS points at it).
type Target struct {
	Base string
	Host string
}

// Options for Compare.
type Options struct {
	Old, New    Target
	Paths       []string
	Concurrency int
	Delay       time.Duration // between requests per worker; be gentle with the live site
	Client      *http.Client
	UserAgent   string
}

// Compare fetches every path from both sites and reports the differences.
func Compare(ctx context.Context, o Options) []Result {
	if o.Concurrency <= 0 {
		o.Concurrency = 3
	}
	if o.UserAgent == "" {
		o.UserAgent = "sheaf-cutover-check"
	}
	client := o.Client
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	// Redirects are followed by hand so they can be counted.
	c := *client
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

	results := make([]Result, len(o.Paths))
	var wg sync.WaitGroup
	jobs := make(chan int)
	for w := 0; w < o.Concurrency; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range jobs {
				p := o.Paths[i]
				r := Result{Path: p}
				r.Old = fetch(ctx, &c, o.Old, p, o.UserAgent)
				if o.Delay > 0 {
					time.Sleep(o.Delay)
				}
				r.New = fetch(ctx, &c, o.New, p, o.UserAgent)
				if o.Delay > 0 {
					time.Sleep(o.Delay)
				}
				r.Diffs = Diffs(r.Old, r.New)
				results[i] = r
			}
		}()
	}
	for i := range o.Paths {
		select {
		case jobs <- i:
		case <-ctx.Done():
		}
	}
	close(jobs)
	wg.Wait()
	return results
}

func fetch(ctx context.Context, c *http.Client, t Target, path, ua string) Page {
	pg := Page{URL: strings.TrimRight(t.Base, "/") + path}
	cur := pg.URL
	for hop := 0; hop < 6; hop++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, cur, nil)
		if err != nil {
			pg.Err = err.Error()
			return pg
		}
		req.Header.Set("User-Agent", ua)
		req.Header.Set("Accept", "text/html")
		if t.Host != "" {
			req.Host = t.Host
		}
		resp, err := c.Do(req)
		if err != nil {
			pg.Err = err.Error()
			return pg
		}
		if resp.StatusCode >= 300 && resp.StatusCode < 400 {
			loc := resp.Header.Get("Location")
			resp.Body.Close()
			if loc == "" {
				pg.Status = resp.StatusCode
				return pg
			}
			next, err := req.URL.Parse(loc)
			if err != nil {
				pg.Err = err.Error()
				return pg
			}
			pg.Redirects++
			cur = next.String()
			continue
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		resp.Body.Close()
		pg.Status = resp.StatusCode
		if u, err := url.Parse(cur); err == nil {
			pg.FinalPath = u.EscapedPath()
			if u.RawQuery != "" {
				pg.FinalPath += "?" + u.RawQuery
			}
		}
		if strings.Contains(resp.Header.Get("Content-Type"), "html") {
			parsePage(&pg, body, t)
		}
		return pg
	}
	pg.Err = "too many redirects"
	return pg
}

var space = regexp.MustCompile(`\s+`)

func clean(s string) string { return strings.TrimSpace(space.ReplaceAllString(s, " ")) }

func parsePage(pg *Page, body []byte, t Target) {
	root, err := html.Parse(strings.NewReader(string(body)))
	if err != nil {
		pg.Err = err.Error()
		return
	}
	hosts := map[string]bool{}
	if u, err := url.Parse(t.Base); err == nil {
		hosts[u.Host] = true
	}
	if t.Host != "" {
		hosts[t.Host] = true
	}
	types := map[string]bool{}
	var walk func(n *html.Node, inBody, skip bool)
	walk = func(n *html.Node, inBody, skip bool) {
		if n.Type == html.TextNode && inBody && !skip {
			pg.Words += len(strings.Fields(n.Data))
		}
		if n.Type == html.ElementNode {
			attr := func(k string) string {
				for _, a := range n.Attr {
					if a.Key == k {
						return a.Val
					}
				}
				return ""
			}
			switch n.Data {
			case "html":
				pg.Lang = strings.ToLower(attr("lang"))
			case "title":
				if pg.Title == "" && n.FirstChild != nil {
					pg.Title = clean(n.FirstChild.Data)
				}
			case "meta":
				switch strings.ToLower(attr("name")) {
				case "description":
					pg.Description = clean(attr("content"))
				case "robots":
					pg.Robots = normalizeRobots(attr("content"))
				}
			case "link":
				if strings.EqualFold(attr("rel"), "canonical") {
					pg.Canonical = pathOf(attr("href"))
				}
			case "body":
				inBody = true
			case "script":
				if strings.EqualFold(attr("type"), "application/ld+json") && n.FirstChild != nil {
					collectTypes(n.FirstChild.Data, types)
				}
				skip = true
			case "style", "noscript", "template":
				skip = true
			case "h1":
				pg.H1Count++
				if pg.H1 == "" {
					pg.H1 = clean(textOf(n))
				}
			case "a":
				if h := attr("href"); h != "" && internal(h, hosts) {
					pg.Links++
				}
			case "img":
				pg.Images++
			}
		}
		for ch := n.FirstChild; ch != nil; ch = ch.NextSibling {
			walk(ch, inBody, skip)
		}
	}
	walk(root, false, false)
	for k := range types {
		pg.SchemaTypes = append(pg.SchemaTypes, k)
	}
	sort.Strings(pg.SchemaTypes)
}

func textOf(n *html.Node) string {
	var sb strings.Builder
	var rec func(*html.Node)
	rec = func(x *html.Node) {
		if x.Type == html.TextNode {
			sb.WriteString(x.Data)
		}
		for ch := x.FirstChild; ch != nil; ch = ch.NextSibling {
			rec(ch)
		}
	}
	rec(n)
	return sb.String()
}

func internal(href string, hosts map[string]bool) bool {
	if strings.HasPrefix(href, "#") || strings.HasPrefix(href, "mailto:") || strings.HasPrefix(href, "tel:") || strings.HasPrefix(href, "javascript:") {
		return false
	}
	if strings.HasPrefix(href, "/") && !strings.HasPrefix(href, "//") {
		return true
	}
	u, err := url.Parse(href)
	if err != nil || u.Host == "" {
		return err == nil
	}
	return hosts[u.Host] || hosts[strings.TrimPrefix(u.Host, "www.")]
}

func pathOf(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return raw
	}
	p := u.EscapedPath()
	if p == "" {
		p = "/"
	}
	if u.RawQuery != "" {
		p += "?" + u.RawQuery
	}
	return p
}

func normalizeRobots(s string) string {
	parts := strings.Split(strings.ToLower(s), ",")
	var keep []string
	for _, p := range parts {
		p = strings.TrimSpace(p)
		// WordPress adds large-image directives to every page; they do not
		// change indexing.
		if p == "" || strings.HasPrefix(p, "max-") || p == "follow" || p == "index" {
			continue
		}
		keep = append(keep, p)
	}
	sort.Strings(keep)
	return strings.Join(keep, ",")
}

func collectTypes(raw string, out map[string]bool) {
	var v any
	if json.Unmarshal([]byte(raw), &v) != nil {
		return
	}
	var rec func(any)
	rec = func(x any) {
		switch t := x.(type) {
		case []any:
			for _, e := range t {
				rec(e)
			}
		case map[string]any:
			switch ty := t["@type"].(type) {
			case string:
				out[ty] = true
			case []any:
				for _, e := range ty {
					if s, ok := e.(string); ok {
						out[s] = true
					}
				}
			}
			if g, ok := t["@graph"]; ok {
				rec(g)
			}
		}
	}
	rec(v)
}

// schemaTypesThatMatter are the structured data types whose loss costs rich
// results. Others (WebSite, Person, ImageObject, ...) are noise.
var schemaTypesThatMatter = map[string]bool{"Article": true, "BlogPosting": true, "NewsArticle": true, "FAQPage": true,
	"HowTo": true, "Product": true, "Recipe": true, "BreadcrumbList": true, "QAPage": true, "Review": true, "VideoObject": true}

var articleTypes = map[string]bool{"Article": true, "BlogPosting": true, "NewsArticle": true}

func hasArticle(types []string) bool {
	for _, t := range types {
		if articleTypes[t] {
			return true
		}
	}
	return false
}

// Diffs lists what changed between the old and new page.
func Diffs(o, n Page) []Diff {
	var out []Diff
	add := func(field, ov, nv string, sev Severity) { out = append(out, Diff{field, ov, nv, sev}) }
	if n.Err != "" {
		add("fetch", o.URL, n.Err, Hard)
		return out
	}
	if o.Err != "" {
		add("old fetch", o.Err, "", Warn)
		return out
	}
	if o.Status != n.Status {
		add("status", fmt.Sprint(o.Status), fmt.Sprint(n.Status), Hard)
	}
	if o.Status != 200 || n.Status != 200 {
		if o.FinalPath != n.FinalPath {
			add("final URL", o.FinalPath, n.FinalPath, Hard)
		}
		return out
	}
	if o.FinalPath != n.FinalPath {
		add("final URL", o.FinalPath, n.FinalPath, Hard)
	}
	if o.Canonical != n.Canonical {
		// A noindex page without a canonical gaining one changes nothing.
		sev := Hard
		if o.Canonical == "" && strings.Contains(o.Robots, "noindex") {
			sev = Warn
		}
		add("canonical", o.Canonical, n.Canonical, sev)
	}
	if o.Robots != n.Robots {
		sev := Warn
		if strings.Contains(o.Robots, "noindex") != strings.Contains(n.Robots, "noindex") {
			sev = Hard
		}
		add("robots", o.Robots, n.Robots, sev)
	}
	if o.Title != n.Title {
		sev := Warn
		if n.Title == "" {
			sev = Hard
		}
		add("title", o.Title, n.Title, sev)
	}
	if o.Description != n.Description {
		sev := Warn
		if n.Description == "" && o.Description != "" {
			sev = Hard
		}
		add("meta description", o.Description, n.Description, sev)
	}
	if o.H1 != n.H1 {
		add("h1", o.H1, n.H1, Warn)
	}
	if n.H1Count != 1 {
		add("h1 count", fmt.Sprint(o.H1Count), fmt.Sprint(n.H1Count), Warn)
	}
	for _, t := range o.SchemaTypes {
		if !schemaTypesThatMatter[t] || contains(n.SchemaTypes, t) {
			continue
		}
		sev := Hard
		if articleTypes[t] {
			// Article, BlogPosting and NewsArticle earn the same results.
			if hasArticle(n.SchemaTypes) {
				continue
			}
			// WordPress SEO plugins mark static pages (terms, contact) as
			// articles; Sheaf says WebPage.
			if contains(n.SchemaTypes, "WebPage") {
				sev = Warn
			}
		}
		add("structured data", t, "missing", sev)
	}
	if o.Words > 0 {
		ratio := float64(n.Words) / float64(o.Words)
		// WordPress themes add sidebars and widgets, so the old page often
		// has more words; losing a fifth of the text means content is gone.
		if ratio < 0.8 {
			add("words", fmt.Sprint(o.Words), fmt.Sprint(n.Words), Warn)
		}
	}
	if o.Lang != "" && n.Lang != "" && o.Lang[:min(2, len(o.Lang))] != n.Lang[:min(2, len(n.Lang))] {
		add("lang", o.Lang, n.Lang, Warn)
	}
	return out
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

// Summary counts results by outcome.
type Summary struct {
	Pages, Identical, WithWarnings, WithHard int
	ByField                                  map[string]int
}

// Summarize totals a comparison.
func Summarize(rs []Result) Summary {
	s := Summary{Pages: len(rs), ByField: map[string]int{}}
	for _, r := range rs {
		hard, warn := false, false
		for _, d := range r.Diffs {
			s.ByField[string(d.Severity)+": "+d.Field]++
			if d.Severity == Hard {
				hard = true
			} else {
				warn = true
			}
		}
		switch {
		case hard:
			s.WithHard++
		case warn:
			s.WithWarnings++
		default:
			s.Identical++
		}
	}
	return s
}
