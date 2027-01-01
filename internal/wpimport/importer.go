package wpimport

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/marto-karanja/sheaf-cms/internal/content"
	"github.com/marto-karanja/sheaf-cms/internal/shop"
	"github.com/marto-karanja/sheaf-cms/internal/site"
)

// Options control an import.
type Options struct {
	Actor string // recorded in revisions and the audit log; default "import"
	// UploadsDir is the local copy of wp-content/uploads. When set, media
	// rows get checksums and missing files are reported.
	UploadsDir string
	// PageRedirects skips pages by slug and redirects their old URL instead
	// (e.g. "contact-2" -> "/contact/"). WooCommerce pages are skipped
	// automatically when they hold nothing but shop blocks.
	PageRedirects map[string]string
	// DryRun converts everything and writes the report, but stores nothing.
	// Shop receives WooCommerce prices, stock and variants. Without it,
	// products become plain pages.
	Shop   *shop.Service
	DryRun bool
	Log    func(format string, args ...any)
}

// Report summarizes an import.
type Report struct {
	Source        string         `json:"source"`
	StartedAt     time.Time      `json:"started_at"`
	Duration      string         `json:"duration"`
	DryRun        bool           `json:"dry_run"`
	Entries       map[string]int `json:"entries"` // created/updated/unchanged/skipped
	Terms         int            `json:"terms"`
	Media         int            `json:"media"`
	MediaMissing  []string       `json:"media_missing,omitempty"`
	Redirects     int            `json:"redirects"`
	Menus         []string       `json:"menus"`
	Comments      int            `json:"comments"` // imported (or would be, in a dry run)
	JSONLDDropped map[string]int `json:"jsonld_dropped"`
	Unsupported   map[string]int `json:"unsupported_blocks"`
	Skipped       []string       `json:"skipped,omitempty"`
	Posts         []PostReport   `json:"posts_with_notes"`
	Errors        []string       `json:"errors,omitempty"`
	// Products counts WooCommerce products by outcome (sold, page only, ...).
	Products map[string]int `json:"products,omitempty"`
	Notes    []string       `json:"notes,omitempty"`
	// OldURLs lists every public URL path the old site had, for the URL check.
	OldURLs []string `json:"old_urls"`
	// Variants counts product variants created or updated.
	Variants int `json:"variants,omitempty"`
}

// PostReport lists conversion notes for one post.
type PostReport struct {
	ID    int64    `json:"wp_id"`
	Slug  string   `json:"slug"`
	Notes []string `json:"notes"`
}

type importer struct {
	b      *Bundle
	st     *site.Store
	opt    Options
	rep    *Report
	source string
	hosts  []string

	terms      map[int64]Term
	media      map[int64]Attachment
	users      map[string]User
	newPaths   map[string]string // old path -> new path, for menus
	frontPage  string
	postsPage  string
	seoSep     string
	siteName   string
	homePrefix string          // path prefix of the WordPress home URL ("" or "/blog")
	entryIDs   map[int64]int64 // WordPress post ID -> entry ID
	woo        map[int64]*WooProduct
	shopCur    string           // currency products are sold in ("" when they are not)
	catSlug    map[int64]string // WooCommerce product category ID -> shop category slug
}

// Run imports a bundle into a site.
func Run(ctx context.Context, b *Bundle, st *site.Store, opt Options) (*Report, error) {
	if opt.Actor == "" {
		opt.Actor = "import"
	}
	if opt.Log == nil {
		opt.Log = func(string, ...any) {}
	}
	home, err := url.Parse(b.Site.Home)
	if err != nil || home.Host == "" {
		return nil, fmt.Errorf("bundle: home URL %q is not usable", b.Site.Home)
	}
	im := &importer{
		b: b, st: st, opt: opt, source: "wp:" + strings.TrimPrefix(strings.ToLower(home.Host), "www."),
		hosts: []string{home.Host}, terms: map[int64]Term{}, media: map[int64]Attachment{},
		users: map[string]User{}, newPaths: map[string]string{}, entryIDs: map[int64]int64{}, woo: map[int64]*WooProduct{},
		seoSep: b.SEO.String("separator"), siteName: b.Site.Name,
		homePrefix: strings.TrimSuffix(home.Path, "/"),
	}
	if su, err := url.Parse(b.Site.SiteURL); err == nil && su.Host != "" && su.Host != home.Host {
		im.hosts = append(im.hosts, su.Host)
	}
	if im.seoSep == "" {
		im.seoSep = "-"
	}
	im.rep = &Report{Source: im.source, StartedAt: time.Now().UTC(), DryRun: opt.DryRun, Entries: map[string]int{},
		JSONLDDropped: map[string]int{}, Unsupported: map[string]int{}}
	for _, t := range b.Terms {
		im.terms[t.ID] = t
	}
	for _, a := range b.Attachments {
		im.media[a.ID] = a
	}
	for _, u := range b.Users {
		im.users[u.DisplayName] = u
	}
	for _, p := range b.Posts {
		if p.ID == b.Site.PageOnFront && b.Site.ShowOnFront == "page" {
			im.frontPage = p.Slug
		}
		if p.ID == b.Site.PageForPosts && b.Site.ShowOnFront == "page" {
			im.postsPage = p.Slug
		}
	}

	steps := []struct {
		name string
		fn   func(context.Context) error
	}{
		{"settings", im.settings},
		{"terms", im.importTerms},
		{"media", im.importMedia},
		{"shop", im.prepareShop},
		{"product category tree", im.importCategoryTree},
		{"entries", im.importEntries},
		{"redirects", im.importRedirects},
		{"product categories", im.importProductTerms},
		{"menus", im.importMenus},
		{"comments", im.importComments},
	}
	for _, s := range steps {
		opt.Log("import: %s", s.name)
		if err := s.fn(ctx); err != nil {
			return im.rep, fmt.Errorf("%s: %w", s.name, err)
		}
	}
	im.collectOldURLs()
	im.rep.Duration = time.Since(im.rep.StartedAt).Round(time.Millisecond).String()
	return im.rep, nil
}

// path converts a URL on the old site to a local path ("" if external).
func (im *importer) path(u string) string {
	p, err := url.Parse(u)
	if err != nil {
		return ""
	}
	if p.Host != "" {
		own := false
		for _, h := range im.hosts {
			if strings.EqualFold(strings.TrimPrefix(p.Host, "www."), strings.TrimPrefix(h, "www.")) {
				own = true
			}
		}
		if !own {
			return ""
		}
	}
	out := p.EscapedPath()
	if out == "" {
		out = "/"
	}
	return out
}

func (im *importer) settings(ctx context.Context) error {
	set := im.st.Settings()
	set.Title = firstNonEmpty(decodeEntities(im.b.Site.Name), set.Title)
	set.Tagline = decodeEntities(im.b.Site.Description)
	set.TitleSeparator = decodeEntities(im.seoSep)
	if lang := im.b.Site.Language; lang != "" {
		set.Language = lang
	}
	if ps := im.b.Site.PermalinkStructure; strings.Contains(ps, "%postname%") || strings.Contains(ps, "%post_id%") {
		set.Permalink = ps
	} else if ps != "" {
		im.rep.Errors = append(im.rep.Errors, fmt.Sprintf("permalink structure %q is not supported; using %s", ps, set.Permalink))
	}
	if im.b.Site.PostsPerPage > 0 {
		set.PostsPerPage = im.b.Site.PostsPerPage
	}
	if d := im.b.SEO.String("homepage_description"); d != "" && !strings.Contains(d, "%") {
		set.Description = d
	}
	if n := im.b.SEO.String("knowledgegraph_name"); n != "" {
		set.Organization = n
	}
	set.FrontPage, set.PostsPage = im.frontPage, im.postsPage
	if im.b.Site.BlogPublic == 0 {
		im.rep.Errors = append(im.rep.Errors, "the old site discourages search engines (blog_public = 0)")
	}
	if im.opt.DryRun {
		return nil
	}
	return im.st.SaveSettings(ctx, set, im.opt.Actor)
}

func (im *importer) importTerms(ctx context.Context) error {
	// Parents before children.
	depth := func(t Term) int {
		d := 0
		for p := t.Parent; p != 0 && d < 20; d++ {
			p = im.terms[p].Parent
		}
		return d
	}
	list := append([]Term{}, im.b.Terms...)
	sort.SliceStable(list, func(i, j int) bool { return depth(list[i]) < depth(list[j]) })
	for _, t := range list {
		tax := map[string]string{"category": "category", "post_tag": "tag"}[t.Taxonomy]
		if tax == "" {
			continue
		}
		slug := content.Slugify(t.Slug)
		parent := ""
		if t.Parent != 0 {
			parent = im.terms[t.Parent].Slug
		}
		if !im.opt.DryRun {
			if err := im.st.UpsertTerm(ctx, site.ImportedTerm{Taxonomy: tax, Slug: slug, Name: decodeEntities(t.Name),
				Description: decodeEntities(t.Description), ParentSlug: parent, Robots: termRobots(t)}); err != nil {
				return fmt.Errorf("term %s: %w", t.Slug, err)
			}
		}
		im.rep.Terms++
		newPath := "/" + tax + "/" + slug + "/"
		if old := im.path(t.Link); old != "" && old != newPath && t.Count > 0 {
			if err := im.redirect(ctx, old, newPath); err != nil {
				return err
			}
		}
	}
	return nil
}

func (im *importer) importMedia(ctx context.Context) error {
	for _, a := range im.b.Attachments {
		p := im.path(a.URL)
		if p == "" || !strings.HasPrefix(p, "/wp-content/uploads/") {
			continue
		}
		sum := ""
		if im.opt.UploadsDir != "" {
			local := filepath.Join(im.opt.UploadsDir, filepath.FromSlash(strings.TrimPrefix(p, "/wp-content/uploads/")))
			if s, err := fileSHA256(local); err == nil {
				sum = s
			} else {
				im.rep.MediaMissing = append(im.rep.MediaMissing, p)
			}
		}
		if !im.opt.DryRun {
			if err := im.st.UpsertMedia(ctx, site.MediaItem{Path: p, Mime: a.Mime, Width: a.Width, Height: a.Height,
				Alt: a.Alt, Caption: a.Caption, SHA256: sum}); err != nil {
				return fmt.Errorf("media %s: %w", p, err)
			}
		}
		im.rep.Media++
	}
	return nil
}

func fileSHA256(p string) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

var wooOnly = regexp.MustCompile(`^(?:\s|<!--\s*/?wp:woocommerce/[^>]*-->|<!--\s*/?wp:(?:shortcode|paragraph)[^>]*-->|<p>\s*</p>|\[woocommerce_[a-z_]+[^\]]*\]|<div[^>]*>|</div>|<p>\[woocommerce_[a-z_]+\]</p>)*$`)

// isShopPage reports whether a page only holds WooCommerce blocks.
func isShopPage(p Post) bool {
	if p.Type != "page" {
		return false
	}
	s := p.Content
	if !strings.Contains(s, "woocommerce") {
		return false
	}
	// Strip the woo block markup and see whether any text is left.
	stripped := regexp.MustCompile(`(?s)<!--\s*wp:woocommerce/.*?/wp:woocommerce/[a-z-]+\s*-->`).ReplaceAllString(s, "")
	stripped = regexp.MustCompile(`<!--[^>]*-->`).ReplaceAllString(stripped, "")
	stripped = regexp.MustCompile(`\[woocommerce_[a-z_]+[^\]]*\]`).ReplaceAllString(stripped, "")
	stripped = regexp.MustCompile(`<[^>]+>`).ReplaceAllString(stripped, "")
	return strings.TrimSpace(stripped) == "" || wooOnly.MatchString(s)
}

func (im *importer) importEntries(ctx context.Context) error {
	posts := append([]Post{}, im.b.Posts...)
	sort.SliceStable(posts, func(i, j int) bool { return posts[i].ID < posts[j].ID })
	for _, p := range posts {
		if target, ok := im.opt.PageRedirects[p.Slug]; ok {
			im.skip(ctx, p, target, "redirected by option")
			continue
		}
		if target, ok := im.wooPageTarget(p); ok {
			im.skip(ctx, p, target, "WooCommerce page")
			continue
		}
		if isShopPage(p) {
			im.skip(ctx, p, "/", "WooCommerce page")
			continue
		}
		if err := im.importPost(ctx, p); err != nil {
			im.rep.Errors = append(im.rep.Errors, fmt.Sprintf("post %d (%s): %v", p.ID, p.Slug, err))
			im.rep.Entries["failed"]++
		}
	}
	return nil
}

func (im *importer) skip(ctx context.Context, p Post, target, why string) {
	im.rep.Entries["skipped"]++
	im.rep.Skipped = append(im.rep.Skipped, fmt.Sprintf("%s %s (%s) -> %s", p.Type, p.Slug, why, target))
	if p.Status == "publish" {
		if old := im.path(p.Permalink); old != "" && old != "/" {
			im.newPaths[old] = target
			if err := im.redirect(ctx, old, target); err != nil {
				im.rep.Errors = append(im.rep.Errors, err.Error())
			}
		}
	}
}

var statusMap = map[string]string{"publish": "published", "draft": "draft", "pending": "in_review", "future": "scheduled", "private": "draft"}

func (im *importer) importPost(ctx context.Context, p Post) error {
	c := newConverter(im.hosts, im.b.Shortcodes)
	conv := c.convertPost(p.Content)
	// Tool pages (own scripts, form controls) become a tool section.
	var toolNotes []string
	isTool := false
	if p.Type == "page" || p.Type == "post" {
		if tp := c.extractToolPage(p.Content, decodeEntities(p.Title)); tp != nil {
			conv.Doc, isTool = tp.doc(decodeEntities(p.Title)), true
			toolNotes = append(tp.Notes, "interactive tool: scripts "+strings.Join(tp.Scripts, ", ")+" load from uploads through the tool section")
		}
	}
	// Elementor pages convert from their widget tree when every widget maps.
	var converted bool
	var unmapped map[string]int
	var elNotes []string
	if !isTool && p.Meta.String("_elementor_edit_mode") == "builder" {
		if raw := p.Meta.String("_elementor_data"); raw != "" {
			ec := newConverter(im.hosts, im.b.Shortcodes)
			var blocks []*content.Block
			var ok bool
			blocks, unmapped, ok = ec.elementor(raw)
			if ok {
				d := content.NewDoc(blocks...)
				if err := content.Validate(d, nil); err == nil {
					conv.Doc, converted, elNotes = d, true, ec.notes
				} else {
					unmapped = map[string]int{"invalid converted document": 1}
				}
			}
		}
	}
	// Classic posts often repeat the title as an <h1>; the theme prints the
	// title already.
	if bs := conv.Doc.Blocks; len(bs) > 1 && bs[0].Type == "heading" &&
		normQuestion(content.InlineText(bs[0].Content)) == normQuestion(decodeEntities(p.Title)) {
		conv.Doc.Blocks = bs[1:]
	}
	for k, v := range conv.Unknown {
		im.rep.Unsupported[k] += v
	}
	for _, t := range conv.Dropped {
		im.rep.JSONLDDropped[t]++
	}
	if len(conv.Notes) > 0 {
		im.rep.Posts = append(im.rep.Posts, PostReport{ID: p.ID, Slug: p.Slug, Notes: conv.Notes})
	}

	typ := p.Type
	if typ != "post" {
		typ = "page"
	}
	if isTool {
		typ = "landing" // full width; the section prints the page heading
		im.rep.Posts = append(im.rep.Posts, PostReport{ID: p.ID, Slug: p.Slug, Notes: toolNotes})
	}
	in := site.ImportedEntry{
		NewEntry: site.NewEntry{
			Type: typ, Slug: p.Slug, Title: decodeEntities(p.Title), Status: statusMap[p.Status],
			Excerpt: strings.TrimSpace(decodeEntities(p.Excerpt)), Author: p.Author, Doc: conv.Doc,
		},
		Source: im.source, SourceID: strconv.FormatInt(p.ID, 10),
		CreatedAt: parseGMT(p.DateGMT), UpdatedAt: parseGMT(p.ModifiedGMT),
		Fields: map[string]any{"wp_id": p.ID},
	}
	if in.Status == "" {
		in.Status = "draft"
	}
	if in.Status == "published" || in.Status == "scheduled" {
		t := in.CreatedAt
		if t.IsZero() {
			t = time.Now().UTC()
		}
		in.PublishedAt = &t
	}
	if id, err := strconv.ParseInt(p.Meta.String("_thumbnail_id"), 10, 64); err == nil {
		if a, ok := im.media[id]; ok {
			in.FeaturedImage = firstNonEmpty(im.path(a.URL), a.URL)
		}
	}

	// Categories: primary first.
	primary, _ := strconv.ParseInt(p.Meta.String("rank_math_primary_category"), 10, 64)
	cats := p.Terms["category"]
	sort.SliceStable(cats, func(i, j int) bool { return cats[i] == primary && cats[j] != primary })
	for _, id := range cats {
		if t, ok := im.terms[id]; ok {
			in.Categories = append(in.Categories, content.Slugify(t.Slug))
		}
	}
	for _, id := range p.Terms["post_tag"] {
		if t, ok := im.terms[id]; ok {
			in.Tags = append(in.Tags, content.Slugify(t.Slug))
		}
	}

	// SEO.
	in.SEO = site.SEO{
		Title:       im.expandSEO(p.Meta.String("rank_math_title"), p),
		Description: im.expandSEO(p.Meta.String("rank_math_description"), p),
		Canonical:   p.Meta.String("rank_math_canonical_url"),
		OGImage:     p.Meta.String("rank_math_facebook_image"),
	}
	if in.SEO.Title == "" {
		in.SEO.Title = im.expandSEO(p.Meta.String("_yoast_wpseo_title"), p)
	}
	if in.SEO.Description == "" {
		in.SEO.Description = im.expandSEO(p.Meta.String("_yoast_wpseo_metadesc"), p)
	}
	if robots := p.Meta.Strings("rank_math_robots"); len(robots) > 0 && !(len(robots) == 1 && robots[0] == "index") {
		in.SEO.Robots = strings.Join(robots, ", ")
	}
	if p.Meta.String("_yoast_wpseo_meta-robots-noindex") == "1" {
		in.SEO.Robots = "noindex"
	}
	if in.SEO.Canonical != "" {
		if cp := im.path(in.SEO.Canonical); cp != "" && cp == im.path(p.Permalink) {
			in.SEO.Canonical = "" // self-canonical: the renderer emits it
		}
	}
	if kw := p.Meta.String("rank_math_focus_keyword"); kw != "" {
		in.Fields["focus_keyword"] = kw
	}
	if conv.Header != nil {
		in.Fields["source_header"] = conv.Header
	}
	if len(conv.FAQ) > 0 {
		in.Fields["faq_jsonld"] = conv.FAQ
	}
	if len(conv.Extra) > 0 {
		in.Fields["jsonld_extra"] = conv.Extra
	}
	// WooCommerce products: commerce data is built now so the hash covers it.
	wp := im.woo[p.ID]
	var prod *shop.Product
	if p.Type == "product" {
		im.rep.Products = ensureMap(im.rep.Products)
		if wp == nil {
			im.rep.Products["page only"]++
		} else {
			var pn []string
			var why string
			prod, pn, why = im.buildProduct(wp)
			if why != "" {
				pn = append(pn, why)
				in.Fields["woo_not_sold"] = why
			}
			if len(wp.Categories) > 0 {
				in.Fields["woo_categories"] = wp.Categories
			}
			if len(wp.Tags) > 0 {
				in.Fields["woo_tags"] = wp.Tags
			}
			if len(pn) > 0 {
				im.rep.Posts = append(im.rep.Posts, PostReport{ID: p.ID, Slug: p.Slug, Notes: pn})
			}
		}
	}
	if p.Meta.String("_elementor_edit_mode") == "builder" {
		in.Fields["elementor"] = true
		note := "built with Elementor: imported from its saved HTML; rebuild as a landing page"
		if converted {
			note = "built with Elementor: converted to blocks and sections; check the layout"
		} else if len(unmapped) > 0 {
			note += " (no mapping for: " + strings.Join(sortedKeys(unmapped), ", ") + ")"
		}
		im.rep.Posts = append(im.rep.Posts, PostReport{ID: p.ID, Slug: p.Slug, Notes: append([]string{note}, elNotes...)})
		for k, v := range unmapped {
			im.rep.Unsupported["elementor:"+k] += v
		}
	}

	// The hash covers everything that feeds the entry, so a re-run skips
	// posts that did not change on the old site.
	h := sha256.New()
	enc := json.NewEncoder(h)
	if wp != nil {
		_ = enc.Encode([]any{p, wp, im.shopCur, convVersion})
	} else {
		_ = enc.Encode([]any{p, convVersion})
	}
	in.Hash = hex.EncodeToString(h.Sum(nil))

	if im.opt.DryRun {
		im.rep.Entries["converted"]++
		im.countProduct(prod, wp)
		return nil
	}
	res, err := im.st.ImportEntry(ctx, in, im.opt.Actor)
	if err != nil {
		return err
	}
	im.rep.Entries[res.Action]++
	im.entryIDs[p.ID] = res.ID
	if err := im.applyProduct(ctx, res, prod, wp); err != nil {
		return err
	}
	if p.CommentStatus == "closed" && res.Action != "unchanged" {
		if err := im.st.SetCommentsOpen(ctx, res.ID, false, im.opt.Actor); err != nil {
			return err
		}
	}

	if p.Status == "publish" {
		e, err := im.st.GetEntry(ctx, res.ID)
		if err != nil {
			return err
		}
		newPath := im.st.Permalink(e)
		if old := im.path(p.Permalink); old != "" {
			im.newPaths[old] = newPath
			if old != newPath {
				return im.redirect(ctx, old, newPath)
			}
		}
	}
	return nil
}

// convVersion changes when the converter changes, so re-runs re-convert.
const convVersion = 8

var seoVar = regexp.MustCompile(`%[a-z_]+%`)

// expandSEO fills Rank Math / Yoast title variables.
func (im *importer) expandSEO(s string, p Post) string {
	s = strings.TrimSpace(s)
	if s == "" || !strings.Contains(s, "%") {
		return strings.Join(strings.Fields(decodeEntities(s)), " ")
	}
	year := time.Now().Format("2006")
	vars := map[string]string{
		"%title%": decodeEntities(p.Title), "%sep%": im.seoSep, "%sitename%": im.siteName, "%sitedesc%": im.b.Site.Description,
		"%excerpt%": decodeEntities(p.Excerpt), "%currentyear%": year, "%page%": "", "%focuskw%": p.Meta.String("rank_math_focus_keyword"),
	}
	s = seoVar.ReplaceAllStringFunc(s, func(v string) string {
		if r, ok := vars[v]; ok {
			return r
		}
		return ""
	})
	return strings.Join(strings.Fields(decodeEntities(s)), " ")
}

func (im *importer) redirect(ctx context.Context, from, to string) error {
	if from == to || from == "" {
		return nil
	}
	im.rep.Redirects++
	if im.opt.DryRun {
		return nil
	}
	return im.st.ImportRedirect(ctx, from, to, 301)
}

func (im *importer) importRedirects(ctx context.Context) error {
	for _, r := range im.b.Redirections {
		if r.Status != "active" {
			continue
		}
		to := firstNonEmpty(im.path(r.URLTo), r.URLTo)
		code := r.Code
		if code != 301 && code != 302 && code != 307 && code != 308 && code != 410 {
			code = 301
		}
		for _, s := range r.Sources {
			if s.Comparison != "exact" {
				im.rep.Errors = append(im.rep.Errors, fmt.Sprintf("redirect %q (%s match) was not imported", s.Pattern, s.Comparison))
				continue
			}
			from := "/" + strings.Trim(s.Pattern, "/")
			for _, f := range []string{from, from + "/"} {
				if f == "/" || f == "//" {
					continue
				}
				im.rep.Redirects++
				if !im.opt.DryRun {
					if err := im.st.ImportRedirect(ctx, f, to, code); err != nil {
						return err
					}
				}
			}
		}
	}
	// Author archives have no equivalent; send them home.
	for _, u := range im.b.Users {
		if u.Nicename != "" {
			if err := im.redirect(ctx, "/author/"+u.Nicename+"/", "/"); err != nil {
				return err
			}
		}
	}
	return nil
}

func (im *importer) importMenus(ctx context.Context) error {
	for _, m := range im.b.Menus {
		locs := m.Locations
		if len(locs) == 0 {
			locs = []string{"menu:" + content.Slugify(m.Slug)}
		}
		items := im.menuTree(m.Items, 0)
		for _, loc := range locs {
			loc = mapLocation(loc)
			im.rep.Menus = append(im.rep.Menus, fmt.Sprintf("%s -> %s (%d items)", m.Name, loc, len(m.Items)))
			if !im.opt.DryRun {
				if err := im.st.SetMenu(ctx, loc, items, im.opt.Actor); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// mapLocation maps WordPress theme locations to the sheaf theme's.
func mapLocation(loc string) string {
	l := strings.ToLower(loc)
	switch {
	case strings.HasPrefix(l, "menu:"):
		return l
	case strings.Contains(l, "footer"):
		return "footer"
	case strings.Contains(l, "primary") || strings.Contains(l, "main") || l == "menu-1" || l == "header":
		return "primary"
	case strings.Contains(l, "mobile"):
		return "mobile"
	}
	return l
}

func (im *importer) menuTree(items []MenuItem, parent int64) []site.MenuItem {
	sorted := append([]MenuItem{}, items...)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].Order < sorted[j].Order })
	var out []site.MenuItem
	for _, it := range sorted {
		if it.Parent != parent {
			continue
		}
		u := it.URL
		if p := im.path(u); p != "" {
			u = p
			if np, ok := im.newPaths[p]; ok {
				u = np
			}
		}
		out = append(out, site.MenuItem{Label: decodeEntities(it.Title), URL: u, Children: im.menuTree(items, it.ID)})
	}
	return out
}

// collectOldURLs lists the old site's public URLs for the URL check.
func (im *importer) collectOldURLs() {
	seen := map[string]bool{}
	add := func(p string) {
		if p != "" && !seen[p] {
			seen[p] = true
			im.rep.OldURLs = append(im.rep.OldURLs, p)
		}
	}
	add("/")
	add("/feed/")
	for _, p := range im.b.Posts {
		if p.Status == "publish" {
			add(im.path(p.Permalink))
		}
	}
	for _, t := range im.b.Terms {
		if t.Count > 0 {
			add(im.path(t.Link))
		}
	}
	// WooCommerce makes an archive for every product category, even with no products
	// in the shop at all; those empty pages are not worth keeping.
	if len(im.b.Products) > 0 {
		for _, t := range im.b.ProductTerms {
			add(im.path(t.Link))
		}
	}
	for _, a := range im.b.Attachments {
		if p := im.path(a.URL); strings.HasPrefix(p, "/wp-content/uploads/") {
			add(p)
		}
	}
	sort.Strings(im.rep.OldURLs)
}

// decodeEntities turns HTML entities in WordPress titles, names and descriptions
// (&amp;, &rsquo;, &#8217;, ...) into plain text.
func decodeEntities(s string) string {
	return strings.ReplaceAll(html.UnescapeString(s), "\u00a0", " ")
}

// termRobots reads a Rank Math robots setting on a category or tag. The plain
// "index" default is not kept.
func termRobots(t Term) string {
	robots := t.Meta.Strings("rank_math_robots")
	if len(robots) == 0 || (len(robots) == 1 && robots[0] == "index") {
		return ""
	}
	return strings.Join(robots, ", ")
}

func firstNonEmpty(v ...string) string {
	for _, s := range v {
		if s != "" {
			return s
		}
	}
	return ""
}
