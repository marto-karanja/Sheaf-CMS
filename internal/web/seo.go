package web

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"html/template"
	"net/http"
	"strings"
	"time"

	"github.com/marto-karanja/sheaf-cms/internal/content"
	"github.com/marto-karanja/sheaf-cms/internal/shop"
	"github.com/marto-karanja/sheaf-cms/internal/site"
	"github.com/marto-karanja/sheaf-cms/internal/tenant"
)

type crumb struct{ Name, URL string }

func jsonLD(objs ...any) template.HTML {
	var b strings.Builder
	for _, o := range objs {
		if o == nil {
			continue
		}
		data, err := json.Marshal(o) // escapes <, > and & so it cannot close the script
		if err != nil {
			continue
		}
		b.WriteString(`<script type="application/ld+json">`)
		b.Write(data)
		b.WriteString("</script>\n")
	}
	return template.HTML(b.String())
}

func websiteLD(set site.Settings, base string) any {
	return map[string]any{
		"@context": "https://schema.org", "@type": "WebSite",
		"name": set.Title, "url": base + "/",
		"publisher": map[string]any{"@type": "Organization", "name": firstNonEmpty(set.Organization, set.Title)},
	}
}

func articleLD(set site.Settings, base string, e *EntryView) any {
	ld := map[string]any{
		"@context": "https://schema.org", "@type": "Article",
		"headline":         content.Truncate(e.Title, 110),
		"datePublished":    e.Published.UTC().Format(time.RFC3339),
		"dateModified":     e.Updated.UTC().Format(time.RFC3339),
		"mainEntityOfPage": e.URL,
		"wordCount":        e.WordCount,
		"publisher":        map[string]any{"@type": "Organization", "name": firstNonEmpty(set.Organization, set.Title), "url": base + "/"},
	}
	if e.Author != "" {
		ld["author"] = map[string]any{"@type": "Person", "name": e.Author}
	}
	if e.FeaturedImage != "" {
		ld["image"] = absURL(base, e.FeaturedImage)
	}
	if e.Excerpt != "" {
		ld["description"] = e.Excerpt
	}
	return ld
}

func breadcrumbLD(crumbs []crumb) any {
	items := make([]any, len(crumbs))
	for i, c := range crumbs {
		items[i] = map[string]any{"@type": "ListItem", "position": i + 1, "name": c.Name, "item": c.URL}
	}
	return map[string]any{"@context": "https://schema.org", "@type": "BreadcrumbList", "itemListElement": items}
}

// faqLD builds FAQPage data from faq sections: each heading is a question
// and the blocks up to the next heading are its answer.
func faqLD(d *content.Doc) any {
	if d == nil {
		return nil
	}
	var qs []any
	d.Walk(func(b *content.Block, _ int) bool {
		if b.Type != "section" || b.Props["kind"] != "faq" {
			return true
		}
		var q string
		var answer []string
		flush := func() {
			if q != "" && len(answer) > 0 {
				qs = append(qs, map[string]any{
					"@type": "Question", "name": q,
					"acceptedAnswer": map[string]any{"@type": "Answer", "text": strings.Join(answer, " ")},
				})
			}
			q, answer = "", nil
		}
		for _, c := range b.Children {
			if c == nil {
				continue
			}
			if c.Type == "heading" {
				flush()
				q = content.InlineText(c.Content)
				continue
			}
			if t := strings.TrimSpace(content.PlainText(content.NewDoc(c))); t != "" {
				answer = append(answer, t)
			}
		}
		flush()
		return false
	})
	if len(qs) == 0 {
		return nil
	}
	return map[string]any{"@context": "https://schema.org", "@type": "FAQPage", "mainEntity": qs}
}

func absURL(base, u string) string {
	if strings.HasPrefix(u, "http://") || strings.HasPrefix(u, "https://") {
		return u
	}
	return base + "/" + strings.TrimPrefix(u, "/")
}

func (s *Server) robots(st *tenant.Site, base string) *response {
	body := st.Store.Settings().Robots
	if body == "" {
		body = "User-agent: *\nAllow: /\n"
	}
	if !strings.Contains(strings.ToLower(body), "sitemap:") {
		body = strings.TrimRight(body, "\n") + "\n\nSitemap: " + base + "/sitemap.xml\n"
	}
	return &response{status: http.StatusOK, body: []byte(body), contentType: "text/plain; charset=utf-8", cacheable: true}
}

type urlset struct {
	XMLName xml.Name `xml:"urlset"`
	NS      string   `xml:"xmlns,attr"`
	URLs    []sitemapURL
}

type sitemapURL struct {
	XMLName xml.Name `xml:"url"`
	Loc     string   `xml:"loc"`
	LastMod string   `xml:"lastmod,omitempty"`
}

func (s *Server) sitemap(ctx context.Context, st *tenant.Site, base string) (*response, error) {
	set := urlset{NS: "http://www.sitemaps.org/schemas/sitemap/0.9"}
	set.URLs = append(set.URLs, sitemapURL{Loc: base + "/"})
	entries, _, err := st.Store.ListEntries(ctx, site.ListQuery{Types: []string{"post", "page", "landing"}, Limit: 50000})
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		if strings.Contains(e.SEO.Robots, "noindex") {
			continue
		}
		set.URLs = append(set.URLs, sitemapURL{Loc: base + st.Store.Permalink(e), LastMod: e.UpdatedAt.UTC().Format(time.RFC3339)})
	}
	if st.Store.Settings().ShopEnabled {
		if _, total, err := st.Shop.FindProducts(ctx, shop.ProductQuery{Limit: 1}); err != nil {
			return nil, err
		} else if total > 0 {
			set.URLs = append(set.URLs, sitemapURL{Loc: base + "/shop/"})
			cats, err := st.Shop.Categories(ctx)
			if err != nil {
				return nil, err
			}
			for _, c := range cats {
				if c.Count > 0 {
					set.URLs = append(set.URLs, sitemapURL{Loc: base + "/shop/category/" + c.Slug + "/"})
				}
			}
		}
	}
	for _, tax := range []string{"category", "tag"} {
		terms, err := st.Store.ListTerms(ctx, tax)
		if err != nil {
			return nil, err
		}
		for _, t := range terms {
			if t.Count > 0 && !strings.Contains(t.Robots, "noindex") {
				set.URLs = append(set.URLs, sitemapURL{Loc: base + "/" + tax + "/" + t.Slug + "/"})
			}
		}
	}
	// A WordPress-imported /shop/ page and the shop front are the same address.
	seen := map[string]bool{}
	urls := set.URLs[:0]
	for _, u := range set.URLs {
		if !seen[u.Loc] {
			seen[u.Loc] = true
			urls = append(urls, u)
		}
	}
	set.URLs = urls
	var buf bytes.Buffer
	buf.WriteString(xml.Header)
	if err := xml.NewEncoder(&buf).Encode(set); err != nil {
		return nil, err
	}
	return &response{status: http.StatusOK, body: buf.Bytes(), contentType: "application/xml; charset=utf-8", cacheable: true}, nil
}

type rss struct {
	XMLName xml.Name   `xml:"rss"`
	Version string     `xml:"version,attr"`
	Atom    string     `xml:"xmlns:atom,attr"`
	Channel rssChannel `xml:"channel"`
}

type rssChannel struct {
	Title       string    `xml:"title"`
	Link        string    `xml:"link"`
	Description string    `xml:"description"`
	Language    string    `xml:"language"`
	Self        atomLink  `xml:"atom:link"`
	Items       []rssItem `xml:"item"`
}

type atomLink struct {
	Href string `xml:"href,attr"`
	Rel  string `xml:"rel,attr"`
	Type string `xml:"type,attr"`
}

type rssItem struct {
	Title       string   `xml:"title"`
	Link        string   `xml:"link"`
	GUID        string   `xml:"guid"`
	PubDate     string   `xml:"pubDate"`
	Description string   `xml:"description"`
	Categories  []string `xml:"category"`
}

func (s *Server) feed(ctx context.Context, st *tenant.Site, base string) (*response, error) {
	set := st.Store.Settings()
	entries, _, err := st.Store.ListEntries(ctx, site.ListQuery{Limit: 20})
	if err != nil {
		return nil, err
	}
	ch := rssChannel{Title: set.Title, Link: base + "/", Description: firstNonEmpty(set.Description, set.Tagline, set.Title),
		Language: set.Language, Self: atomLink{Href: base + "/feed/", Rel: "self", Type: "application/rss+xml"}}
	for _, e := range entries {
		u := base + st.Store.Permalink(e)
		it := rssItem{Title: e.Title, Link: u, GUID: u, PubDate: e.Date().UTC().Format(time.RFC1123Z), Description: e.Excerpt}
		for _, c := range e.Categories {
			it.Categories = append(it.Categories, c.Name)
		}
		ch.Items = append(ch.Items, it)
	}
	var buf bytes.Buffer
	buf.WriteString(xml.Header)
	if err := xml.NewEncoder(&buf).Encode(rss{Version: "2.0", Atom: "http://www.w3.org/2005/Atom", Channel: ch}); err != nil {
		return nil, err
	}
	return &response{status: http.StatusOK, body: buf.Bytes(), contentType: "application/rss+xml; charset=utf-8", cacheable: true}, nil
}

// llms serves /llms.txt: a Markdown index of the site for AI crawlers, with
// links to each entry's Markdown copy.
func (s *Server) llms(ctx context.Context, st *tenant.Site, base string) (*response, error) {
	set := st.Store.Settings()
	var b strings.Builder
	b.WriteString("# " + set.Title + "\n\n")
	if d := firstNonEmpty(set.Description, set.Tagline); d != "" {
		b.WriteString("> " + d + "\n\n")
	}
	for _, group := range []struct {
		title string
		types []string
	}{{"Pages", []string{"page", "landing"}}, {"Posts", []string{"post"}}} {
		entries, _, err := st.Store.ListEntries(ctx, site.ListQuery{Types: group.types, Limit: 1000})
		if err != nil {
			return nil, err
		}
		if len(entries) == 0 {
			continue
		}
		b.WriteString("## " + group.title + "\n\n")
		for _, e := range entries {
			md := base + strings.TrimSuffix(st.Store.Permalink(e), "/") + ".md"
			line := "- [" + e.Title + "](" + md + ")"
			if e.Excerpt != "" {
				line += ": " + content.Truncate(e.Excerpt, 160)
			}
			b.WriteString(line + "\n")
		}
		b.WriteString("\n")
	}
	return &response{status: http.StatusOK, body: []byte(b.String()), contentType: "text/plain; charset=utf-8", cacheable: true}, nil
}
