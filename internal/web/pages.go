package web

import (
	"bytes"
	"context"
	"errors"
	"html/template"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/marto-karanja/sheaf-cms/internal/content"
	"github.com/marto-karanja/sheaf-cms/internal/site"
	"github.com/marto-karanja/sheaf-cms/internal/tenant"
)

// View is the data every page template receives.
type View struct {
	Kind    string // home, single, page, landing, archive, 404
	Site    SiteView
	Page    PageMeta
	CSS     template.CSS
	Entry   *EntryView
	Entries []*EntryView
	Term    *TermView
	Pager   *Pager
	Year    int
	// Discussion is set on single posts and pages: comments and the form.
	Discussion *Discussion
	// FrontHeading is the h1 of a static front page (templates/front.html).
	FrontHeading string
	// Shop is set on shop pages: the catalogue, a product, the cart, checkout and orders.
	Shop *ShopView
	// Preview is true when an editor previews an unpublished version.
	Preview bool
	// Widgets feeds sidebars, tickers and footers; set when the theme's
	// "widgets" option is on.
	Widgets *Widgets
}

// Widgets is site-wide data for theme chrome.
type Widgets struct {
	Recent     []*EntryView // newest posts
	Categories []TermView   // busiest categories first
}

// SiteView describes the site.
type SiteView struct {
	Name      string
	Title     string
	Tagline   string
	URL       string
	Language  string
	AssetBase string
	Menu      []site.MenuItem
	Footer    []site.MenuItem
	Options   map[string]any
}

// PageMeta is head metadata.
type PageMeta struct {
	Title       string
	Description string
	Canonical   string
	Robots      string
	OGType      string
	OGImage     string
	MarkdownURL string
	FeedURL     string
	JSONLD      template.HTML
	PrevURL     string
	NextURL     string
}

// EntryView is an entry prepared for templates.
type EntryView struct {
	ID             int64
	Type           string
	Title          string
	URL            string
	Excerpt        string
	Author         string
	FeaturedImage  string
	HTML           template.HTML
	TOC            []content.TOCItem
	ShowTOC        bool
	Published      time.Time
	Updated        time.Time
	Categories     []TermView
	Tags           []TermView
	WordCount      int
	ReadingMinutes int
}

// TermView is a category or tag.
type TermView struct {
	Taxonomy    string
	Name        string
	Slug        string
	URL         string
	Description string
	Count       int
}

// Pager links between listing pages.
type Pager struct {
	Page    int
	Pages   int
	PrevURL string
	NextURL string
}

func (s *Server) baseView(ctx context.Context, st *tenant.Site, base, kind string) (*View, error) {
	set := st.Store.Settings()
	gen := st.Generation(ctx)
	menu, err := st.Store.MenuAt(ctx, "primary", gen)
	if err != nil {
		return nil, err
	}
	footer, err := st.Store.MenuAt(ctx, "footer", gen)
	if err != nil {
		return nil, err
	}
	th := st.Theme()
	options := map[string]any{}
	for k, v := range th.Manifest.Options {
		options[k] = v
	}
	for k, v := range set.Options {
		options[k] = v
	}
	var widgets *Widgets
	if on, _ := options["widgets"].(bool); on {
		if widgets, err = s.widgets(ctx, st, base); err != nil {
			return nil, err
		}
	}
	return &View{
		Kind: kind, Widgets: widgets,
		Site: SiteView{
			Name: st.Name, Title: set.Title, Tagline: set.Tagline, URL: base, Language: set.Language,
			AssetBase: "/_assets/" + th.Hash + "/", Menu: menu, Footer: footer, Options: options,
		},
		CSS:  template.CSS(th.TokensCSS(set.Tokens) + th.CSS()),
		Page: PageMeta{OGType: "website", FeedURL: base + "/feed/"},
		Year: time.Now().Year(),
	}, nil
}

func (s *Server) widgets(ctx context.Context, st *tenant.Site, base string) (*Widgets, error) {
	w := &Widgets{}
	recent, _, err := st.Store.ListEntries(ctx, site.ListQuery{Limit: 8})
	if err != nil {
		return nil, err
	}
	for _, e := range recent {
		w.Recent = append(w.Recent, entryView(st, base, e))
	}
	terms, err := st.Store.ListTerms(ctx, "category")
	if err != nil {
		return nil, err
	}
	sort.SliceStable(terms, func(i, j int) bool { return terms[i].Count > terms[j].Count })
	for _, t := range terms {
		if t.Count > 0 && len(w.Categories) < 12 {
			w.Categories = append(w.Categories, termView(base, t))
		}
	}
	return w, nil
}

func (s *Server) render(st *tenant.Site, page string, v *View, status int) (*response, error) {
	var buf bytes.Buffer
	buf.Grow(32 << 10)
	if err := st.Theme().Execute(&buf, page, v); err != nil {
		return nil, err
	}
	return &response{status: status, body: buf.Bytes(), contentType: "text/html; charset=utf-8", cacheable: status == http.StatusOK}, nil
}

func entryView(st *tenant.Site, base string, e *site.Entry) *EntryView {
	ev := &EntryView{
		ID: e.ID, Type: e.Type, Title: e.Title, URL: base + st.Store.Permalink(e), Excerpt: e.Excerpt,
		Author: e.Author, FeaturedImage: e.FeaturedImage, HTML: template.HTML(e.HTML), TOC: e.TOC,
		Published: e.Date(), Updated: e.UpdatedAt, WordCount: e.WordCount,
		ReadingMinutes: max(1, (e.WordCount+199)/200),
	}
	ev.ShowTOC = e.Type == "post" && len(e.TOC) >= 3
	for _, t := range e.Categories {
		ev.Categories = append(ev.Categories, termView(base, t))
	}
	for _, t := range e.Tags {
		ev.Tags = append(ev.Tags, termView(base, t))
	}
	return ev
}

func termView(base string, t site.Term) TermView {
	return TermView{Taxonomy: t.Taxonomy, Name: t.Name, Slug: t.Slug, URL: base + "/" + t.Taxonomy + "/" + t.Slug + "/", Description: t.Description, Count: t.Count}
}

func (s *Server) home(ctx context.Context, st *tenant.Site, base, listPath string, page int) (*response, error) {
	set := st.Store.Settings()
	per := set.PostsPerPage
	entries, total, err := st.Store.ListEntries(ctx, site.ListQuery{Limit: per, Offset: (page - 1) * per})
	if err != nil {
		return nil, err
	}
	pages := max(1, (total+per-1)/per)
	if page > pages {
		return s.notFound(ctx, st, base, http.StatusNotFound)
	}
	v, err := s.baseView(ctx, st, base, "home")
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		v.Entries = append(v.Entries, entryView(st, base, e))
	}
	v.Pager = pager(base+listPath, page, pages)
	v.Page.Title = set.Title
	if set.Tagline != "" && page == 1 {
		v.Page.Title = set.Title + titleSep(set) + set.Tagline
	}
	if page > 1 {
		v.Page.Title = set.Title + titleSep(set) + "Page " + strconv.Itoa(page)
	}
	v.Page.Description = firstNonEmpty(set.Description, set.Tagline)
	lds := []any{websiteLD(set, base)}
	if set.PostsPage != "" && listPath == "/"+set.PostsPage+"/" {
		// The posts page keeps the title and description of its WordPress page.
		e, err := st.Store.GetEntryBySlug(ctx, set.PostsPage)
		if err != nil && !errors.Is(err, site.ErrNotFound) {
			return nil, err
		}
		if err == nil {
			v.Page.Title = firstNonEmpty(e.SEO.Title, e.Title+titleSep(set)+set.Title)
			v.Page.Description = firstNonEmpty(e.SEO.Description, v.Page.Description)
			if page > 1 {
				v.Page.Title += titleSep(set) + "Page " + strconv.Itoa(page)
			}
			lds = append(lds, breadcrumbLD([]crumb{{set.Title, base + "/"}, {e.Title, base + listPath}}))
		}
	}
	v.Page.Canonical = pageURL(base+listPath, page)
	v.Page.PrevURL, v.Page.NextURL = v.Pager.PrevURL, v.Pager.NextURL
	v.Page.JSONLD = jsonLD(lds...)
	return s.render(st, "home", v, http.StatusOK)
}

func (s *Server) archive(ctx context.Context, st *tenant.Site, base, taxonomy, slug string, page int) (*response, error) {
	term, err := st.Store.TermBySlug(ctx, taxonomy, slug)
	if errors.Is(err, site.ErrNotFound) {
		return s.notFound(ctx, st, base, http.StatusNotFound)
	}
	if err != nil {
		return nil, err
	}
	set := st.Store.Settings()
	per := set.PostsPerPage
	entries, total, err := st.Store.ListEntries(ctx, site.ListQuery{TermID: term.ID, Limit: per, Offset: (page - 1) * per})
	if err != nil {
		return nil, err
	}
	pages := max(1, (total+per-1)/per)
	if page > pages {
		return s.notFound(ctx, st, base, http.StatusNotFound)
	}
	v, err := s.baseView(ctx, st, base, "archive")
	if err != nil {
		return nil, err
	}
	tv := termView(base, *term)
	tv.Count = total
	v.Term = &tv
	for _, e := range entries {
		v.Entries = append(v.Entries, entryView(st, base, e))
	}
	v.Pager = pager(tv.URL, page, pages)
	v.Page.Title = term.Name + titleSep(set) + set.Title
	if page > 1 {
		v.Page.Title = term.Name + titleSep(set) + "Page " + strconv.Itoa(page) + titleSep(set) + set.Title
	}
	v.Page.Description = firstNonEmpty(term.Description, term.Name+" articles from "+set.Title+".")
	v.Page.Canonical = pageURL(tv.URL, page)
	v.Page.PrevURL, v.Page.NextURL = v.Pager.PrevURL, v.Pager.NextURL
	v.Page.Robots = term.Robots
	if total == 0 {
		v.Page.Robots = "noindex, follow"
	}
	v.Page.JSONLD = jsonLD(breadcrumbLD([]crumb{{set.Title, base + "/"}, {term.Name, tv.URL}}))
	return s.render(st, "archive", v, http.StatusOK)
}

func (s *Server) single(ctx context.Context, st *tenant.Site, base, path, slug string, cpage int) (*response, error) {
	e, err := st.Store.GetEntryBySlug(ctx, slug)
	if errors.Is(err, site.ErrNotFound) || (err == nil && e.Status != "published") {
		return s.notFound(ctx, st, base, http.StatusNotFound)
	}
	if err != nil {
		return nil, err
	}
	if canonical := st.Store.Permalink(e); canonical != path {
		return redirect(canonical, http.StatusMovedPermanently), nil
	}
	v, page, err := s.entryPage(ctx, st, base, e, cpage)
	if err != nil {
		return nil, err
	}
	if v == nil {
		return s.notFound(ctx, st, base, http.StatusNotFound)
	}
	if path == "/" && st.Theme().HasPage("front") {
		if err := s.frontPage(st, v, e); err != nil {
			return nil, err
		}
		page = "front"
	}
	return s.render(st, page, v, http.StatusOK)
}

// RenderPreview renders any entry (draft, scheduled, ...) with the site's
// theme, marked noindex, for the admin preview.
func (s *Server) RenderPreview(ctx context.Context, st *tenant.Site, base string, e *site.Entry) ([]byte, error) {
	v, page, err := s.entryPage(ctx, st, base, e, 1)
	if err != nil {
		return nil, err
	}
	v.Preview = true
	v.Page.Robots = "noindex, nofollow"
	res, err := s.render(st, page, v, http.StatusOK)
	if err != nil {
		return nil, err
	}
	return res.body, nil
}

// entryPage builds the view for a single entry. A nil view means the
// comment page is out of range.
func (s *Server) entryPage(ctx context.Context, st *tenant.Site, base string, e *site.Entry, cpage int) (*View, string, error) {
	set := st.Store.Settings()
	v, err := s.baseView(ctx, st, base, e.Type)
	if err != nil {
		return nil, "", err
	}
	ev := entryView(st, base, e)
	v.Entry = ev
	v.Page.Title = firstNonEmpty(e.SEO.Title, e.Title+titleSep(set)+set.Title)
	v.Page.Description = firstNonEmpty(e.SEO.Description, e.Excerpt)
	v.Page.Canonical = firstNonEmpty(e.SEO.Canonical, ev.URL)
	v.Page.Robots = e.SEO.Robots
	v.Page.OGImage = firstNonEmpty(e.SEO.OGImage, e.FeaturedImage)
	v.Page.MarkdownURL = strings.TrimSuffix(ev.URL, "/") + ".md"

	var lds []any
	if e.Type == "post" {
		v.Page.OGType = "article"
		lds = append(lds, articleLD(set, base, ev))
		crumbs := []crumb{{set.Title, base + "/"}}
		if len(ev.Categories) > 0 {
			crumbs = append(crumbs, crumb{ev.Categories[0].Name, ev.Categories[0].URL})
		}
		crumbs = append(crumbs, crumb{e.Title, ev.URL})
		lds = append(lds, breadcrumbLD(crumbs))
	} else if e.Type == "page" || e.Type == "landing" {
		lds = append(lds, map[string]any{"@context": "https://schema.org", "@type": "WebPage", "name": e.Title, "url": ev.URL})
	}
	if (e.Type == "page" || e.Type == "landing") && e.Slug != set.FrontPage {
		lds = append(lds, breadcrumbLD([]crumb{{set.Title, base + "/"}, {e.Title, ev.URL}}))
	}
	if faq := faqLD(e.Doc); faq != nil {
		lds = append(lds, faq)
	}
	v.Page.JSONLD = jsonLD(lds...)

	page := e.Type
	if page == "post" {
		page = "single"
	}
	if set.ShopEnabled && (e.Type == "page" || e.Type == "landing") && st.Theme().HasPage("product") {
		if sv, ld, err := s.productView(ctx, st, base, e, ev); err != nil {
			return nil, "", err
		} else if sv != nil {
			v.Shop, page = sv, "product"
			v.Page.OGType = "product"
			v.Page.JSONLD = jsonLD(append(lds, ld)...)
		}
	}
	if e.Type == "post" || e.Type == "page" {
		d, err := s.discussion(ctx, st, base, e, ev.URL, cpage)
		if err != nil {
			return nil, "", err
		}
		if d == nil {
			return nil, "", nil
		}
		v.Discussion = d
	}
	return v, page, nil
}

func (s *Server) markdown(ctx context.Context, st *tenant.Site, base, path string) (*response, error) {
	trimmed := strings.TrimSuffix(path, ".md")
	slug := trimmed[strings.LastIndexByte(trimmed, '/')+1:]
	e, err := st.Store.GetEntryBySlug(ctx, slug)
	if errors.Is(err, site.ErrNotFound) || (err == nil && e.Status != "published") {
		return &response{status: http.StatusNotFound, body: []byte("Not found\n"), contentType: "text/plain; charset=utf-8"}, nil
	}
	if err != nil {
		return nil, err
	}
	canonical := strings.TrimSuffix(st.Store.Permalink(e), "/") + ".md"
	if canonical != path {
		return redirect(canonical, http.StatusMovedPermanently), nil
	}
	var b strings.Builder
	b.WriteString("# " + e.Title + "\n\n")
	b.WriteString("Source: " + base + st.Store.Permalink(e) + "  \n")
	b.WriteString("Published: " + e.Date().Format("2006-01-02") + "\n\n")
	b.WriteString(content.Markdown(e.Doc))
	return &response{status: http.StatusOK, body: []byte(b.String()), contentType: "text/markdown; charset=utf-8", cacheable: true}, nil
}

func (s *Server) notFound(ctx context.Context, st *tenant.Site, base string, status int) (*response, error) {
	v, err := s.baseView(ctx, st, base, "404")
	if err != nil {
		return nil, err
	}
	v.Page.Title = "Page not found – " + st.Store.Settings().Title
	v.Page.Robots = "noindex"
	recent, _, err := st.Store.ListEntries(ctx, site.ListQuery{Limit: 5})
	if err != nil {
		return nil, err
	}
	for _, e := range recent {
		v.Entries = append(v.Entries, entryView(st, base, e))
	}
	return s.render(st, "404", v, status)
}

func pager(firstURL string, page, pages int) *Pager {
	p := &Pager{Page: page, Pages: pages}
	if page > 1 {
		p.PrevURL = pageURL(firstURL, page-1)
	}
	if page < pages {
		p.NextURL = pageURL(firstURL, page+1)
	}
	return p
}

func pageURL(firstURL string, page int) string {
	if page <= 1 {
		return firstURL
	}
	return firstURL + "page/" + strconv.Itoa(page) + "/"
}

func titleSep(set site.Settings) string {
	return " " + firstNonEmpty(set.TitleSeparator, "–") + " "
}

// frontPage turns a static page into the site's front page for themes with a
// templates/front.html: the content's opening heading becomes the page's h1
// (the entry is usually just called "Home"), and the theme adds what follows.
func (s *Server) frontPage(st *tenant.Site, v *View, e *site.Entry) error {
	v.FrontHeading = st.Store.Settings().Title
	if e.Doc == nil || len(e.Doc.Blocks) == 0 || e.Doc.Blocks[0].Type != "heading" {
		return nil
	}
	v.FrontHeading = content.InlineText(e.Doc.Blocks[0].Content)
	rest, err := st.Store.Render(content.NewDoc(e.Doc.Blocks[1:]...))
	if err != nil {
		return err
	}
	v.Entry.HTML = template.HTML(rest.HTML)
	return nil
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}
