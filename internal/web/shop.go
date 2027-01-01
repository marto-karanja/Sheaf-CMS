package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/marto-karanja/sheaf-cms/internal/content"
	"github.com/marto-karanja/sheaf-cms/internal/shop"
	"github.com/marto-karanja/sheaf-cms/internal/site"
	"github.com/marto-karanja/sheaf-cms/internal/tenant"
)

// ShopView is the data of shop pages. Exactly one of the page fields is set.
type ShopView struct {
	Currency   string
	Products   []ProductCard  // the shop front
	Heading    string         // the page heading of a listing
	Intro      string         // text under the heading (a category's description)
	Categories []CategoryLink // the category menu
	Query      string         // the search text, when searching
	Sort       string
	Sorts      []SortOption
	Total      int
	SearchURL  string // where the search form goes
	Paging     *Pager // shop listing pages
	Product    *ProductPage
	Cart       *CartPage
	Checkout   *CheckoutPage
	Order      *OrderPage
	Notice     string
}

// CategoryLink is a category in the shop menu or on a product page.
type CategoryLink struct {
	Name, URL string
	Count     int
	Depth     int
	Active    bool
}

// SortOption is one choice in the sort menu.
type SortOption struct {
	Value, Label string
	Selected     bool
}

// ProductCard is one product in the shop front.
type ProductCard struct {
	Title, URL, Image, Excerpt string
	Price, Compare             string
	FromPrice                  bool // the price is the lowest of several
	OnSale, SoldOut            bool
}

// ProductPage is what a product page needs.
type ProductPage struct {
	ID          int64
	Price       string
	Compare     string
	OnSale      bool
	InStock     bool
	SKU         string
	Categories  []CategoryLink
	Gallery     []string
	HasVariants bool
	Variants    []VariantOption
	LowStock    string
	AddAction   string
}

// VariantOption is one choice in the option menu.
type VariantOption struct {
	ID       int64
	Label    string
	Disabled bool
}

// CartPage is the cart as the customer sees it.
type CartPage struct {
	Rows         []CartRow
	Subtotal     string
	Shipping     string
	ShippingName string
	Tax          string
	TaxName      string
	HasTax       bool
	Total        string
	Problems     []string
	Empty        bool
	UpdateAction string
}

// CartRow is one line of the cart.
type CartRow struct {
	Key, Name, Variant, URL, Image string
	Unit, Total                    string
	Qty                            int
	Problem                        string
}

// CheckoutForm holds what the customer typed, so a failed attempt keeps it.
type CheckoutForm struct {
	Email, Name, Phone                            string
	Line1, Line2, City, Region, Postcode, Country string
	Note, Provider                                string
}

// CheckoutPage is the checkout form with its totals.
type CheckoutPage struct {
	Cart        *CartPage
	Form        CheckoutForm
	Errors      []string
	Providers   []ProviderChoice
	Countries   []CountryOption
	CountryFree bool // any country is served: ask for the code
	Action      string
}

// ProviderChoice is a payment method on offer.
type ProviderChoice struct {
	ID, Label, Flow string
	Selected        bool
}

// CountryOption is a delivery country.
type CountryOption struct {
	Code, Name string
	Selected   bool
}

// OrderPage is the customer's order confirmation.
type OrderPage struct {
	shop.PublicOrder
	Token        string
	PayURL       string
	Instructions string
	Pending      bool
	Paid         bool
}

var countryNames = map[string]string{
	"KE": "Kenya", "UG": "Uganda", "TZ": "Tanzania", "RW": "Rwanda", "ET": "Ethiopia", "NG": "Nigeria", "GH": "Ghana",
	"ZA": "South Africa", "EG": "Egypt", "MA": "Morocco", "US": "United States", "CA": "Canada", "GB": "United Kingdom",
	"IE": "Ireland", "DE": "Germany", "FR": "France", "ES": "Spain", "IT": "Italy", "NL": "Netherlands", "PT": "Portugal",
	"BE": "Belgium", "CH": "Switzerland", "SE": "Sweden", "NO": "Norway", "DK": "Denmark", "AU": "Australia", "NZ": "New Zealand",
	"IN": "India", "AE": "United Arab Emirates", "SA": "Saudi Arabia", "BR": "Brazil", "MX": "Mexico", "AR": "Argentina",
}

const cartCookie = "sheaf_cart"

func (s *Server) shopSite(w http.ResponseWriter, r *http.Request) (*tenant.Site, string, bool) {
	st, err := s.Reg.ForHost(r.Host)
	if err != nil {
		http.Error(w, "Unknown site", http.StatusNotFound)
		return nil, "", false
	}
	if !st.Store.Settings().ShopEnabled {
		s.serveSite(w, r) // no shop here: these paths are ordinary pages
		return nil, "", false
	}
	return st, s.baseURL(r, st), true
}

func readCart(r *http.Request) []shop.CartLine {
	c, err := r.Cookie(cartCookie)
	if err != nil {
		return nil
	}
	return shop.ParseCart(c.Value)
}

func (s *Server) writeCart(w http.ResponseWriter, base string, lines []shop.CartLine) {
	c := &http.Cookie{Name: cartCookie, Value: shop.EncodeCart(lines), Path: "/", MaxAge: 30 * 24 * 3600,
		HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: strings.HasPrefix(base, "https://")}
	if len(lines) == 0 {
		c.MaxAge = -1
	}
	http.SetCookie(w, c)
}

// sameOrigin accepts a form post only from a page on this site. Browsers send
// Origin (or at least Referer) with every post; a post without either is not
// from a page of ours.
func sameOrigin(r *http.Request) bool {
	src := r.Header.Get("Origin")
	if src == "" || src == "null" {
		src = r.Header.Get("Referer")
	}
	u, err := url.Parse(src)
	if err != nil || u.Host == "" {
		return false
	}
	return tenant.NormalizeHost(u.Host) == tenant.NormalizeHost(r.Host)
}

func (s *Server) shopRender(w http.ResponseWriter, r *http.Request, st *tenant.Site, base, page, title string, sv *ShopView, status int) {
	if !st.Theme().HasPage(page) {
		http.Error(w, "This theme does not support the shop.", http.StatusNotImplemented)
		return
	}
	v, err := s.baseView(r.Context(), st, base, page)
	if err != nil {
		s.shopFail(w, st, err)
		return
	}
	set := st.Store.Settings()
	v.Page.Title = title + titleSep(set) + set.Title
	v.Page.Robots = "noindex, nofollow"
	v.Page.Canonical = ""
	v.Shop = sv
	res, err := s.render(st, page, v, status)
	if err != nil {
		s.shopFail(w, st, err)
		return
	}
	h := w.Header()
	h.Set("Content-Type", res.contentType)
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "SAMEORIGIN")
	h.Set("Referrer-Policy", "same-origin")
	w.WriteHeader(status)
	if r.Method != http.MethodHead {
		w.Write(res.body)
	}
}

func (s *Server) shopFail(w http.ResponseWriter, st *tenant.Site, err error) {
	s.log().Error("shop page failed", "site", st.Name, "err", err)
	http.Error(w, "Internal Server Error", http.StatusInternalServerError)
}

func moneyer(currency string) func(int64) string {
	return func(v int64) string { return shop.FormatMoney(v, currency) }
}

func (s *Server) cartPage(pc *shop.PricedCart) *CartPage {
	money := moneyer(pc.Currency)
	cp := &CartPage{Subtotal: money(pc.Subtotal), Total: money(pc.Total), Problems: pc.Problems(), Empty: len(pc.Items) == 0,
		UpdateAction: "/_shop/cart/update", TaxName: pc.TaxName, HasTax: pc.Tax > 0, Tax: money(pc.Tax), ShippingName: pc.ShippingName}
	if pc.ShippingKnown {
		cp.Shipping = money(pc.Shipping)
		if pc.Shipping == 0 {
			cp.Shipping = "Free"
		}
	}
	for _, it := range pc.Items {
		row := CartRow{Key: fmt.Sprintf("%d-%d", it.Line.Product, it.Line.Variant), Name: it.Name, Variant: it.VariantName,
			URL: "/" + it.Slug + "/", Image: it.Image, Qty: it.Line.Qty, Problem: it.Problem}
		if it.Problem == "" {
			row.Unit, row.Total = money(it.Unit), money(it.Total)
		}
		cp.Rows = append(cp.Rows, row)
	}
	return cp
}

// ---- shop front and product pages ----

const shopPageSize = 24

// parseShopPath reads a shop listing path: /shop/, /shop/page/N/,
// /shop/category/SLUG/ and /shop/category/SLUG/page/N/.
func parseShopPath(path string) (cat string, page int, ok bool) {
	segs := strings.Split(strings.Trim(strings.TrimPrefix(path, "/shop/"), "/"), "/")
	if len(segs) == 1 && segs[0] == "" {
		return "", 1, true
	}
	if len(segs) >= 2 && segs[0] == "category" {
		cat, segs = segs[1], segs[2:]
		if cat == "" || content.Slugify(cat) != cat {
			return "", 0, false
		}
	}
	switch len(segs) {
	case 0:
		return cat, 1, true
	case 2:
		if n, err := strconv.Atoi(segs[1]); segs[0] == "page" && err == nil && n >= 2 && n <= 1000 {
			return cat, n, true
		}
	}
	return "", 0, false
}

var sortLabels = []SortOption{
	{Value: "", Label: "Newest"}, {Value: shop.SortPriceAsc, Label: "Price: low to high"},
	{Value: shop.SortPriceDesc, Label: "Price: high to low"}, {Value: shop.SortName, Label: "Name"},
}

// shopListing serves the shop front and its category pages. query is nil for
// the cached pages; a search or sort comes through it and is never cached.
// It returns nil, nil when the path is not a listing.
func (s *Server) shopListing(ctx context.Context, st *tenant.Site, base, path string, query url.Values) (*response, error) {
	catSlug, page, ok := parseShopPath(path)
	if !ok {
		return nil, nil
	}
	cfg, err := st.Shop.Config(ctx)
	if err != nil {
		return nil, err
	}
	cats, err := st.Shop.Categories(ctx)
	if err != nil {
		return nil, err
	}
	var cat *shop.Category
	if catSlug != "" {
		for i := range cats {
			if cats[i].Slug == catSlug {
				cat = &cats[i]
			}
		}
		if cat == nil {
			return s.notFound(ctx, st, base, http.StatusNotFound)
		}
	}
	q := strings.TrimSpace(query.Get("q"))
	if r := []rune(q); len(r) > 100 {
		q = string(r[:100])
	}
	sortBy := query.Get("sort")
	if !shop.ValidSort(sortBy) {
		sortBy = ""
	}
	dynamic := q != "" || sortBy != ""
	if dynamic {
		if n, err := strconv.Atoi(query.Get("page")); err == nil && n >= 2 && n <= 1000 {
			page = n
		}
	}
	pq := shop.ProductQuery{Search: q, Sort: sortBy, Limit: shopPageSize, Offset: (page - 1) * shopPageSize}
	if cat != nil {
		pq.Category = cat.ID
	}
	items, total, err := st.Shop.FindProducts(ctx, pq)
	if err != nil {
		return nil, err
	}
	pages := (total + shopPageSize - 1) / shopPageSize
	if page > 1 && page > pages {
		return s.notFound(ctx, st, base, http.StatusNotFound)
	}

	money := moneyer(cfg.Currency)
	sv := &ShopView{Currency: cfg.Currency, Heading: "Shop", Query: q, Sort: sortBy, Total: total, Products: productCards(items, base, money)}
	firstURL := base + "/shop/"
	if cat != nil {
		firstURL = base + "/shop/category/" + cat.Slug + "/"
		sv.Heading, sv.Intro = cat.Name, cat.Description
	}
	sv.SearchURL = strings.TrimPrefix(firstURL, base)
	for _, n := range shop.CategoryTree(cats) {
		if n.Count > 0 {
			sv.Categories = append(sv.Categories, CategoryLink{Name: n.Name, URL: base + "/shop/category/" + n.Slug + "/", Count: n.Count,
				Depth: n.Depth, Active: cat != nil && cat.ID == n.ID})
		}
	}
	for _, o := range sortLabels {
		o.Selected = o.Value == sortBy
		sv.Sorts = append(sv.Sorts, o)
	}
	if dynamic {
		// Search and sort pages change with the query and are never indexed.
		sv.Paging = &Pager{Page: page, Pages: pages}
		link := func(p int) string {
			v := url.Values{}
			if q != "" {
				v.Set("q", q)
			}
			if sortBy != "" {
				v.Set("sort", sortBy)
			}
			if p > 1 {
				v.Set("page", strconv.Itoa(p))
			}
			return sv.SearchURL + "?" + v.Encode()
		}
		if page > 1 {
			sv.Paging.PrevURL = link(page - 1)
		}
		if page < pages {
			sv.Paging.NextURL = link(page + 1)
		}
		if q != "" {
			sv.Heading = "Search results"
			if cat != nil {
				sv.Heading = "Search results in " + cat.Name
			}
			sv.Intro = ""
		}
	} else {
		sv.Paging = pager(firstURL, page, pages)
	}

	v, err := s.baseView(ctx, st, base, "shop")
	if err != nil {
		return nil, err
	}
	set := st.Store.Settings()
	v.Shop = sv
	v.Pager = sv.Paging
	v.Page.Title = "Shop" + titleSep(set) + set.Title
	v.Page.Description = "Shop " + set.Title
	v.Page.Canonical = firstURL
	switch {
	case cat != nil:
		v.Page.Title = cat.Name + titleSep(set) + set.Title
		v.Page.Description = firstNonEmpty(cat.Description, "Shop "+cat.Name+" at "+set.Title)
	case !dynamic && page == 1:
		// A page called "shop" (from a WordPress import) keeps its own SEO text.
		if e, err := st.Store.GetEntryBySlug(ctx, "shop"); err == nil && e.Status == "published" {
			v.Page.Title = firstNonEmpty(e.SEO.Title, e.Title+titleSep(set)+set.Title)
			v.Page.Description = firstNonEmpty(e.SEO.Description, v.Page.Description)
			v.Page.Robots = e.SEO.Robots
		} else if err != nil && !errors.Is(err, site.ErrNotFound) {
			return nil, err
		}
	}
	if dynamic {
		v.Page.Robots = "noindex, follow"
		if q != "" {
			v.Page.Title = "Search: " + q + titleSep(set) + set.Title
		}
	} else if page > 1 {
		v.Page.Title += titleSep(set) + "Page " + strconv.Itoa(page)
		v.Page.Canonical = pageURL(firstURL, page)
		v.Page.PrevURL, v.Page.NextURL = sv.Paging.PrevURL, sv.Paging.NextURL
	} else {
		v.Page.PrevURL, v.Page.NextURL = sv.Paging.PrevURL, sv.Paging.NextURL
	}
	if !st.Theme().HasPage("shop") {
		return s.notFound(ctx, st, base, http.StatusNotFound)
	}
	res, err := s.render(st, "shop", v, http.StatusOK)
	if res != nil && dynamic {
		res.cacheable = false
	}
	return res, err
}

func productCards(items []shop.CatalogueItem, base string, money func(int64) string) []ProductCard {
	var out []ProductCard
	for _, it := range items {
		c := ProductCard{Title: it.Title, URL: base + "/" + it.Slug + "/", Image: it.FeaturedImage, Excerpt: it.Excerpt,
			Price: money(it.FromPrice()), SoldOut: !it.InStock()}
		c.FromPrice = len(it.Variants) > 0 && it.FromPrice() != it.Price
		if it.ComparePrice > it.Price && len(it.Variants) == 0 {
			c.OnSale, c.Compare = true, money(it.ComparePrice)
		}
		out = append(out, c)
	}
	return out
}

// serveShopQuery answers a shop search or sort. The page cache keys on the
// path alone, so these pages are rendered each time and marked uncacheable.
func (s *Server) serveShopQuery(w http.ResponseWriter, r *http.Request, st *tenant.Site, base string) {
	res, err := s.shopListing(r.Context(), st, base, r.URL.Path, r.URL.Query())
	if err == nil && res == nil {
		res, err = s.notFound(r.Context(), st, base, http.StatusNotFound)
	}
	if err != nil {
		s.log().Error("shop search failed", "site", st.Name, "err", err)
		http.Error(w, "Internal Server Error", http.StatusInternalServerError)
		return
	}
	h := w.Header()
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
	h.Set("X-Frame-Options", "SAMEORIGIN")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Robots-Tag", "noindex, follow")
	h.Set("X-Cache", "BYPASS")
	h.Set("Content-Type", res.contentType)
	h.Set("Content-Length", strconv.Itoa(len(res.body)))
	w.WriteHeader(res.status)
	if r.Method != http.MethodHead {
		w.Write(res.body)
	}
}

// productView builds the shop part of an entry page when the entry is for sale.
func (s *Server) productView(ctx context.Context, st *tenant.Site, base string, e *site.Entry, ev *EntryView) (*ShopView, any, error) {
	p, err := st.Shop.GetProduct(ctx, e.ID)
	if errors.Is(err, shop.ErrNotFound) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	cfg, err := st.Shop.Config(ctx)
	if err != nil {
		return nil, nil, err
	}
	money := moneyer(cfg.Currency)
	pp := &ProductPage{ID: p.EntryID, Price: money(p.FromPrice()), InStock: p.InStock(), SKU: p.SKU, Gallery: p.Gallery,
		HasVariants: len(p.Variants) > 0, AddAction: "/_shop/cart/add"}
	cats, err := st.Shop.ProductCategories(ctx, p.EntryID)
	if err != nil {
		return nil, nil, err
	}
	for _, c := range cats {
		pp.Categories = append(pp.Categories, CategoryLink{Name: c.Name, URL: base + "/shop/category/" + c.Slug + "/"})
	}
	if len(p.Variants) > 0 && p.FromPrice() != p.Price {
		pp.Price = "From " + pp.Price
	}
	if p.ComparePrice > p.Price && len(p.Variants) == 0 {
		pp.OnSale, pp.Compare = true, money(p.ComparePrice)
	}
	for _, v := range p.Variants {
		label := v.Name
		if price := p.UnitPrice(&v); price != p.Price {
			label += " (" + money(price) + ")"
		}
		sold := !v.Available || (v.TrackStock && v.Stock < 1)
		if sold {
			label += " – sold out"
		}
		pp.Variants = append(pp.Variants, VariantOption{ID: v.ID, Label: label, Disabled: sold})
	}
	if len(p.Variants) == 0 && p.TrackStock && p.Stock > 0 && p.Stock <= 5 {
		pp.LowStock = fmt.Sprintf("Only %d left", p.Stock)
	}
	avail := "https://schema.org/OutOfStock"
	if pp.InStock {
		avail = "https://schema.org/InStock"
	}
	offer := map[string]any{"@type": "Offer", "url": ev.URL, "priceCurrency": cfg.Currency,
		"price": shop.Decimal(p.FromPrice(), cfg.Currency), "availability": avail}
	ld := map[string]any{"@context": "https://schema.org", "@type": "Product", "name": e.Title, "url": ev.URL, "offers": offer}
	if e.Excerpt != "" {
		ld["description"] = e.Excerpt
	}
	if e.FeaturedImage != "" {
		ld["image"] = absURL(base, e.FeaturedImage)
	}
	if p.SKU != "" {
		ld["sku"] = p.SKU
	}
	if len(cats) > 0 {
		ld["category"] = cats[0].Name
	}
	return &ShopView{Currency: cfg.Currency, Product: pp}, ld, nil
}

// ---- cart ----

func (s *Server) shopCart(w http.ResponseWriter, r *http.Request) {
	st, base, ok := s.shopSite(w, r)
	if !ok {
		return
	}
	if r.URL.Path != "/cart/" || (r.Method != http.MethodGet && r.Method != http.MethodHead) {
		http.NotFound(w, r)
		return
	}
	s.renderCart(w, r, st, base, readCart(r), "", http.StatusOK)
}

func (s *Server) renderCart(w http.ResponseWriter, r *http.Request, st *tenant.Site, base string, lines []shop.CartLine, notice string, status int) {
	pc, err := st.Shop.PriceCart(r.Context(), lines, "")
	if err != nil {
		s.shopFail(w, st, err)
		return
	}
	s.shopRender(w, r, st, base, "cart", "Your cart", &ShopView{Currency: pc.Currency, Cart: s.cartPage(pc), Notice: notice}, status)
}

func (s *Server) cartAdd(w http.ResponseWriter, r *http.Request) {
	st, base, ok := s.shopSite(w, r)
	if !ok {
		return
	}
	if !sameOrigin(r) {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Bad request", http.StatusBadRequest)
		return
	}
	product, _ := strconv.ParseInt(r.PostFormValue("product"), 10, 64)
	variant, _ := strconv.ParseInt(r.PostFormValue("variant"), 10, 64)
	qty, err := strconv.Atoi(r.PostFormValue("qty"))
	if err != nil || qty < 1 {
		qty = 1
	}
	line := shop.CartLine{Product: product, Variant: variant, Qty: qty}
	cart := readCart(r)
	pc, err := st.Shop.PriceCart(r.Context(), shop.AddLine(append([]shop.CartLine{}, cart...), line), "")
	if err != nil {
		s.shopFail(w, st, err)
		return
	}
	// Refuse a line that cannot be bought (no option chosen, sold out).
	for _, it := range pc.Items {
		if it.Line.Product == product && it.Line.Variant == variant && it.Problem != "" {
			s.renderCart(w, r, st, base, cart, it.Problem, http.StatusUnprocessableEntity)
			return
		}
	}
	s.writeCart(w, base, shop.AddLine(cart, line))
	http.Redirect(w, r, "/cart/", http.StatusSeeOther)
}

func (s *Server) cartUpdate(w http.ResponseWriter, r *http.Request) {
	_, base, ok := s.shopSite(w, r)
	if !ok {
		return
	}
	if !sameOrigin(r) {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Bad request", http.StatusBadRequest)
		return
	}
	lines := readCart(r)
	remove := r.PostFormValue("remove")
	for _, l := range append([]shop.CartLine{}, lines...) {
		key := fmt.Sprintf("%d-%d", l.Product, l.Variant)
		if remove == key {
			lines = shop.SetQty(lines, l.Product, l.Variant, 0)
		} else if v := r.PostFormValue("q-" + key); v != "" {
			if q, err := strconv.Atoi(v); err == nil {
				lines = shop.SetQty(lines, l.Product, l.Variant, q)
			}
		}
	}
	s.writeCart(w, base, lines)
	http.Redirect(w, r, "/cart/", http.StatusSeeOther)
}

// ---- checkout ----

func (s *Server) shopCheckout(w http.ResponseWriter, r *http.Request) {
	st, base, ok := s.shopSite(w, r)
	if !ok {
		return
	}
	if r.URL.Path != "/checkout/" {
		http.NotFound(w, r)
		return
	}
	ctx := r.Context()
	lines := readCart(r)
	if len(lines) == 0 {
		http.Redirect(w, r, "/cart/", http.StatusSeeOther)
		return
	}
	var form CheckoutForm
	var errs []string
	var limited *shop.ErrLimit
	switch r.Method {
	case http.MethodGet, http.MethodHead:
	case http.MethodPost:
		if !sameOrigin(r) {
			http.Error(w, "Forbidden", http.StatusForbidden)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 32<<10)
		if err := r.ParseForm(); err != nil {
			http.Error(w, "Bad request", http.StatusBadRequest)
			return
		}
		f := func(k string, max int) string {
			v := strings.TrimSpace(r.PostFormValue(k))
			if len(v) > max {
				v = v[:max]
			}
			return v
		}
		form = CheckoutForm{Email: f("email", 254), Name: f("name", 200), Phone: f("phone", 40), Line1: f("line1", 200), Line2: f("line2", 200),
			City: f("city", 100), Region: f("region", 100), Postcode: f("postcode", 20), Country: strings.ToUpper(f("country", 2)),
			Note: f("note", 1000), Provider: f("provider", 40)}
		if r.PostFormValue("action") == "place" {
			if redirectTo, problems, limit := s.placeOrder(w, r, st, base, lines, form); redirectTo != "" {
				http.Redirect(w, r, redirectTo, http.StatusSeeOther)
				return
			} else if len(problems) > 0 {
				errs = problems
				if limit != nil {
					limited = limit
				}
			}
		}
	default:
		w.Header().Set("Allow", "GET, HEAD, POST")
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	cp, err := s.checkoutPage(ctx, st, lines, form, errs)
	if err != nil {
		s.shopFail(w, st, err)
		return
	}
	status := http.StatusOK
	if len(errs) > 0 {
		status = http.StatusUnprocessableEntity
	}
	if limited != nil {
		status = http.StatusTooManyRequests
		w.Header().Set("Retry-After", strconv.Itoa(int(limited.RetryAfter.Seconds())))
	}
	s.shopRender(w, r, st, base, "checkout", "Checkout", &ShopView{Currency: cp.Cart.Total[:3], Checkout: cp}, status)
}

func (s *Server) checkoutPage(ctx context.Context, st *tenant.Site, lines []shop.CartLine, form CheckoutForm, errs []string) (*CheckoutPage, error) {
	cfg, err := st.Shop.Config(ctx)
	if err != nil {
		return nil, err
	}
	codes, any := cfg.Countries()
	if form.Country == "" && len(codes) == 1 && !any {
		form.Country = codes[0]
	}
	pc, err := st.Shop.PriceCart(ctx, lines, form.Country)
	if err != nil {
		return nil, err
	}
	cp := &CheckoutPage{Cart: s.cartPage(pc), Form: form, Errors: errs, CountryFree: any, Action: "/checkout/"}
	if form.Country != "" && !pc.Deliverable {
		cp.Errors = append(cp.Errors, "Sorry, we do not deliver to "+form.Country+".")
	}
	for _, c := range codes {
		name := c
		if n, ok := countryNames[c]; ok {
			name = n
		}
		cp.Countries = append(cp.Countries, CountryOption{Code: c, Name: name, Selected: c == form.Country})
	}
	provs, err := st.Shop.ProvidersFor(ctx, cfg.Currency, form.Country)
	if err != nil {
		return nil, err
	}
	for i, p := range provs {
		cp.Providers = append(cp.Providers, ProviderChoice{ID: p.ID, Label: p.Label, Flow: string(p.Flow), Selected: p.ID == form.Provider || (form.Provider == "" && i == 0)})
	}
	return cp, nil
}

// placeOrder creates the order and starts its payment. It returns where to
// send the customer, or the problems to show.
func (s *Server) placeOrder(w http.ResponseWriter, r *http.Request, st *tenant.Site, base string, lines []shop.CartLine, f CheckoutForm) (string, []string, *shop.ErrLimit) {
	ctx := r.Context()
	var problems []string
	if !strings.Contains(f.Email, "@") || strings.ContainsAny(f.Email, " \r\n") {
		problems = append(problems, "Please enter a valid email address.")
	}
	if f.Name == "" || f.Line1 == "" || f.City == "" {
		problems = append(problems, "Please fill in your name, address and city.")
	}
	if f.Provider == "" {
		problems = append(problems, "Please choose how you want to pay.")
	}
	if len(problems) > 0 {
		return "", problems, nil
	}
	o, err := st.Shop.PlaceOrder(ctx, lines, shop.Checkout{Client: ipHash(st.Name, ClientIP(r)), Email: f.Email, Name: f.Name, Phone: f.Phone, Note: f.Note,
		Address: shop.Address{Name: f.Name, Line1: f.Line1, Line2: f.Line2, City: f.City, Region: f.Region, Postcode: f.Postcode, Country: f.Country, Phone: f.Phone}})
	var ce *shop.ErrCart
	var le *shop.ErrLimit
	switch {
	case errors.As(err, &le):
		return "", []string{le.Message}, le
	case errors.As(err, &ce):
		return "", ce.Messages, nil
	case errors.Is(err, shop.ErrInvalid):
		return "", []string{strings.TrimPrefix(err.Error(), "shop: invalid: ")}, nil
	case err != nil:
		s.log().Error("placing order", "site", st.Name, "err", err)
		return "", []string{"Something went wrong placing your order. Please try again."}, nil
	}
	pay, err := st.Shop.StartPayment(ctx, o.ID, f.Provider, shop.Links{Base: base})
	if err != nil {
		// Nothing was paid; put the stock back rather than leave a stuck order.
		st.Shop.Cancel(ctx, o.ID, "system", "payment could not be started")
		s.log().Warn("starting payment", "site", st.Name, "provider", f.Provider, "err", err)
		if errors.Is(err, shop.ErrInvalid) {
			return "", []string{strings.TrimPrefix(err.Error(), "shop: invalid: ")}, nil
		}
		return "", []string{"We could not start that payment method. Please try another."}, nil
	}
	s.writeCart(w, base, nil)
	if pay.RedirectURL != "" {
		return pay.RedirectURL, nil, nil
	}
	return "/order/" + o.Token + "/", nil, nil
}

// ---- order page ----

func (s *Server) shopOrder(w http.ResponseWriter, r *http.Request) {
	st, base, ok := s.shopSite(w, r)
	if !ok {
		return
	}
	o, err := st.Shop.OrderByToken(r.Context(), r.PathValue("token"))
	if errors.Is(err, shop.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		s.shopFail(w, st, err)
		return
	}
	pub := o.Public()
	op := &OrderPage{PublicOrder: pub, Token: o.Token, Pending: o.Status == shop.StatusPending, Paid: o.Status != shop.StatusPending && o.Status != shop.StatusCancelled}
	if pub.Payment != nil {
		op.Instructions = pub.Payment.Instructions
		if o.Status == shop.StatusPending {
			op.PayURL = pub.Payment.RedirectURL
		}
	}
	s.shopRender(w, r, st, base, "order", fmt.Sprintf("Order %d", o.Number), &ShopView{Currency: o.Currency, Order: op}, http.StatusOK)
}
