package web

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/marto-karanja/sheaf-cms/internal/cache"
	"github.com/marto-karanja/sheaf-cms/internal/content"
	"github.com/marto-karanja/sheaf-cms/internal/shop"
	"github.com/marto-karanja/sheaf-cms/internal/site"
	"github.com/marto-karanja/sheaf-cms/internal/tenant"
)

// TestShopNotificationOverHTTP follows a payment from order to paid status
// through the public routes a provider and a customer would use.
func TestShopNotificationOverHTTP(t *testing.T) {
	reg, st, h := setup(t)
	ctx := context.Background()
	st.Shop.AllowTest = true
	sealer, _ := shop.NewSealer(strings.Repeat("ab", 32))
	st.Shop.Sealer = sealer
	if err := st.Shop.SaveProvider(ctx, shop.ProviderConfig{ID: "t", Kind: "test", Label: "Test card", Enabled: true,
		Config: map[string]string{"secret": "route-test-secret"}}); err != nil {
		t.Fatal(err)
	}
	o, err := st.Shop.CreateOrder(ctx, shop.NewOrder{Currency: "KES", Email: "a@b.co",
		Items: []shop.NewItem{{Name: "Scarf", Qty: 1, UnitPrice: 250000}}})
	if err != nil {
		t.Fatal(err)
	}
	p, err := st.Shop.StartPayment(ctx, o.ID, "t", shop.Links{Base: "https://demo.test"})
	if err != nil {
		t.Fatal(err)
	}

	post := func(host, sig, evt string) int {
		b, _ := json.Marshal(map[string]any{"id": evt, "ref": p.Ref, "state": "succeeded", "amount": o.Total, "currency": "KES"})
		req := httptest.NewRequest("POST", "/_shop/notify/t", bytes.NewReader(b))
		req.Host = host
		if sig == "" {
			sig = shop.TestSignature("route-test-secret", b)
		}
		req.Header.Set("X-Test-Signature", sig)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code
	}
	if code := post("demo.test", "00", "e0"); code != 400 {
		t.Errorf("bad signature: %d", code)
	}
	if code := post("unknown.test", "", "e1"); code != 404 {
		t.Errorf("unknown site: %d", code)
	}
	status := func() map[string]any {
		r := get(t, h, "demo.test", shop.StatusPath+o.Token+"/")
		if r.StatusCode != 200 || r.Header.Get("Cache-Control") != "no-store" {
			t.Fatalf("status route: %d %v", r.StatusCode, r.Header)
		}
		var m map[string]any
		json.Unmarshal([]byte(body(t, r)), &m)
		return m
	}
	if m := status(); m["status"] != "pending" {
		t.Errorf("before: %v", m)
	}
	if code := post("demo.test", "", "e2"); code != 200 {
		t.Fatalf("signed notification: %d", code)
	}
	if m := status(); m["status"] != "paid" {
		t.Errorf("after: %v", m)
	}
	if r := get(t, h, "demo.test", shop.StatusPath+strings.Repeat("0", 32)+"/"); r.StatusCode != 404 {
		t.Errorf("unknown order: %d", r.StatusCode)
	}
	if r := get(t, h, "demo.test", shop.NotifyPath+"t"); r.StatusCode != 405 {
		t.Errorf("GET on the notify route: %d", r.StatusCode)
	}
	_ = reg
}

type shopSiteFixture struct {
	t     *testing.T
	st    *tenant.Site
	h     http.Handler
	shirt int64
	cap   int64
}

func newShopSite(t *testing.T, themeName string) *shopSiteFixture {
	t.Helper()
	reg, err := tenant.Open(t.TempDir(), themesDir(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.Close() })
	reg.GenTTL = 0
	ctx := context.Background()
	st, err := reg.AddSite(ctx, "demo", "Demo Shop", themeName, []string{"demo.test"})
	if err != nil {
		t.Fatal(err)
	}
	st.Shop.AllowTest = true
	sealer, _ := shop.NewSealer(strings.Repeat("cd", 32))
	st.Shop.Sealer = sealer
	set := st.Store.Settings()
	set.ShopEnabled = true
	if err := st.Store.SaveSettings(ctx, set, "test"); err != nil {
		t.Fatal(err)
	}
	if err := st.Shop.SaveConfig(ctx, shop.Config{Currency: "KES", Shipping: []shop.ShippingRate{
		{Name: "Courier", Countries: []string{"KE"}, Price: 30000}, {Name: "Post", Countries: []string{"UG", "TZ"}, Price: 90000}}}); err != nil {
		t.Fatal(err)
	}
	for id, kind := range map[string]string{"bank": "manual", "card": "test"} {
		cfg := map[string]string{"instructions": "Send {amount} quoting {reference}."}
		if kind == "test" {
			cfg = map[string]string{"secret": "storefront-secret"}
		}
		if err := st.Shop.SaveProvider(ctx, shop.ProviderConfig{ID: id, Kind: kind, Label: strings.ToUpper(id[:1]) + id[1:], Enabled: true, Position: len(id), Config: cfg}); err != nil {
			t.Fatal(err)
		}
	}
	mk := func(slug, title string, p shop.Product) int64 {
		e, err := st.Store.CreateEntry(ctx, site.NewEntry{Type: "page", Slug: slug, Title: title, Status: "published", Excerpt: title + " for fans.",
			Doc: content.NewDoc(content.Para("Soft cotton, ships in a week."))}, "test", "")
		if err != nil {
			t.Fatal(err)
		}
		p.EntryID = e.ID
		if err := st.Shop.SetProduct(ctx, p); err != nil {
			t.Fatal(err)
		}
		return e.ID
	}
	f := &shopSiteFixture{t: t, st: st}
	f.shirt = mk("away-shirt", "Away Shirt", shop.Product{Price: 150000, ComparePrice: 180000, Available: true, SKU: "AS-1", Variants: []shop.Variant{
		{Name: "M", Available: true, TrackStock: true, Stock: 2}, {Name: "L", Available: true, Price: 160000}}})
	f.cap = mk("club-cap", "Club Cap", shop.Product{Price: 40000, ComparePrice: 50000, Available: true, TrackStock: true, Stock: 1})
	f.h = (&Server{Reg: reg, Cache: cache.New(8 << 20)}).Handler()
	return f
}

func (f *shopSiteFixture) do(method, path string, form url.Values, cookies []*http.Cookie, origin string) (*http.Response, string) {
	f.t.Helper()
	var rd io.Reader
	if form != nil {
		rd = strings.NewReader(form.Encode())
	}
	req := httptest.NewRequest(method, path, rd)
	req.Host = "demo.test"
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	for _, c := range cookies {
		req.AddCookie(c)
	}
	rec := httptest.NewRecorder()
	f.h.ServeHTTP(rec, req)
	res := rec.Result()
	b, _ := io.ReadAll(res.Body)
	return res, string(b)
}

func cartCookieFrom(res *http.Response) []*http.Cookie {
	for _, c := range res.Cookies() {
		if c.Name == "sheaf_cart" && c.MaxAge >= 0 && c.Value != "" {
			return []*http.Cookie{{Name: c.Name, Value: c.Value}}
		}
	}
	return nil
}

func TestStorefrontEveryTheme(t *testing.T) {
	for _, themeName := range allThemes {
		t.Run(themeName, func(t *testing.T) { runStorefront(t, themeName) })
	}
}

func runStorefront(t *testing.T, themeName string) {
	f := newShopSite(t, themeName)
	ctx := context.Background()
	const own = "http://demo.test"

	// Shop front and product page.
	res, b := f.do("GET", "/shop/", nil, nil, "")
	if res.StatusCode != 200 || !strings.Contains(b, "Away Shirt") || !strings.Contains(b, "Club Cap") || !strings.Contains(b, "KES 1,500.00") || strings.Contains(b, "<no value>") {
		t.Fatalf("/shop/: %d %.300s", res.StatusCode, b)
	}
	res, b = f.do("GET", "/away-shirt/", nil, nil, "")
	for _, want := range []string{`<h1>Away Shirt</h1>`, `name="product" value="`, `name="variant"`, "Add to cart", `"@type":"Product"`, `"price":"1500.00"`,
		`"priceCurrency":"KES"`, "InStock", `og:type" content="product"`, "Soft cotton"} {
		if !strings.Contains(b, want) {
			t.Errorf("product page lacks %q", want)
		}
	}
	if strings.Contains(b, "ZgotmplZ") || strings.Contains(b, "<no value>") {
		t.Error("template left a gap on the product page")
	}

	if _, b = f.do("GET", "/club-cap/", nil, nil, ""); !strings.Contains(b, "<s>KES 500.00</s>") {
		t.Error("the compare price is not struck through")
	}

	// Adding: origin required, variant required, then a cookie.
	add := func(form url.Values, origin string, cookies []*http.Cookie) (*http.Response, string) {
		return f.do("POST", "/_shop/cart/add", form, cookies, origin)
	}
	shirtID, capID := strconv.FormatInt(f.shirt, 10), strconv.FormatInt(f.cap, 10)
	if res, _ = add(url.Values{"product": {capID}, "qty": {"1"}}, "", nil); res.StatusCode != 403 {
		t.Errorf("add without origin: %d", res.StatusCode)
	}
	if res, _ = add(url.Values{"product": {capID}, "qty": {"1"}}, "https://evil.example", nil); res.StatusCode != 403 {
		t.Errorf("add from another site: %d", res.StatusCode)
	}
	if res, b = add(url.Values{"product": {shirtID}, "qty": {"1"}}, own, nil); res.StatusCode != 422 || !strings.Contains(b, "choose an option") || cartCookieFrom(res) != nil {
		t.Errorf("add without a variant: %d cookie=%v", res.StatusCode, cartCookieFrom(res))
	}
	p, _ := f.st.Shop.GetProduct(ctx, f.shirt)
	res, _ = add(url.Values{"product": {shirtID}, "variant": {strconv.FormatInt(p.Variants[1].ID, 10)}, "qty": {"2"}}, own, nil)
	if res.StatusCode != 303 || res.Header.Get("Location") != "/cart/" {
		t.Fatalf("add: %d %v", res.StatusCode, res.Header)
	}
	cookies := cartCookieFrom(res)
	if cookies == nil {
		t.Fatal("no cart cookie")
	}
	for _, c := range res.Cookies() {
		if c.Name == "sheaf_cart" && (!c.HttpOnly || c.SameSite != http.SameSiteLaxMode) {
			t.Errorf("cart cookie flags: %+v", c)
		}
	}
	res, _ = add(url.Values{"product": {capID}, "qty": {"1"}}, own, cookies)
	cookies = cartCookieFrom(res)

	// The cart is priced from the catalogue, never cached.
	res, b = f.do("GET", "/cart/", nil, cookies, "")
	if res.StatusCode != 200 || res.Header.Get("Cache-Control") != "no-store" || !strings.Contains(b, "Away Shirt") || !strings.Contains(b, "(L)") ||
		!strings.Contains(b, "KES 3,200.00") || !strings.Contains(b, "KES 3,600.00") || !strings.Contains(b, `noindex`) {
		t.Fatalf("cart: %d cc=%q\n%.1500s", res.StatusCode, res.Header.Get("Cache-Control"), b)
	}
	if res, b = f.do("GET", "/cart/", nil, nil, ""); !strings.Contains(b, "Your cart is empty") {
		t.Error("an empty cart did not say so")
	}
	// Update quantity, remove.
	shirtL := shirtID + "-" + strconv.FormatInt(p.Variants[1].ID, 10)
	res, _ = f.do("POST", "/_shop/cart/update", url.Values{"q-" + shirtL: {"3"}, "q-" + capID + "-0": {"5"}}, cookies, own)
	cookies = cartCookieFrom(res)
	if _, b = f.do("GET", "/cart/", nil, cookies, ""); !strings.Contains(b, "KES 4,800.00") || !strings.Contains(b, "Only 1 of Club Cap left") {
		t.Errorf("quantity update or stock warning not shown: %.800s", b)
	}
	res, _ = f.do("POST", "/_shop/cart/update", url.Values{"q-" + capID + "-0": {"1"}, "remove": {shirtL}}, cookies, own)
	cookies = cartCookieFrom(res)
	if _, b = f.do("GET", "/cart/", nil, cookies, ""); strings.Contains(b, "Away Shirt") || !strings.Contains(b, "Club Cap") {
		t.Errorf("remove not applied: %.800s", b)
	}

	// Checkout.
	if res, _ = f.do("GET", "/checkout/", nil, nil, ""); res.StatusCode != 303 || res.Header.Get("Location") != "/cart/" {
		t.Errorf("empty checkout: %d", res.StatusCode)
	}
	res, b = f.do("GET", "/checkout/", nil, cookies, "")
	for _, want := range []string{`name="email"`, `name="country"`, `value="KE"`, `value="bank"`, `value="card"`, "Place order"} {
		if res.StatusCode != 200 || !strings.Contains(b, want) {
			t.Errorf("checkout lacks %q (%d)", want, res.StatusCode)
		}
	}
	good := url.Values{"action": {"place"}, "email": {"buyer@example.com"}, "name": {"Buyer One"}, "line1": {"1 Moi Avenue"}, "city": {"Nairobi"}, "country": {"KE"}, "provider": {"bank"}}
	if res, _ = f.do("POST", "/checkout/", good, cookies, ""); res.StatusCode != 403 {
		t.Errorf("checkout post without origin: %d", res.StatusCode)
	}
	recalc := url.Values{"action": {"recalc"}, "country": {"UG"}}
	if res, b = f.do("POST", "/checkout/", recalc, cookies, own); res.StatusCode != 200 || !strings.Contains(b, "KES 400.00") || !strings.Contains(b, "KES 1,300.00") {
		t.Errorf("recalculated shipping: %d %.600s", res.StatusCode, b)
	}
	bad := url.Values{"action": {"place"}, "email": {"nope"}, "name": {"x"}, "line1": {"y"}, "city": {"z"}, "country": {"KE"}, "provider": {"bank"}}
	if res, b = f.do("POST", "/checkout/", bad, cookies, own); res.StatusCode != 422 || !strings.Contains(b, "valid email") || !strings.Contains(b, `value="nope"`) {
		t.Errorf("bad email: %d", res.StatusCode)
	}
	far := url.Values{"action": {"place"}, "email": {"b@example.com"}, "name": {"x"}, "line1": {"y"}, "city": {"z"}, "country": {"FR"}, "provider": {"bank"}}
	if res, b = f.do("POST", "/checkout/", far, cookies, own); res.StatusCode != 422 || !strings.Contains(b, "do not deliver") {
		t.Errorf("undeliverable country: %d %.300s", res.StatusCode, b)
	}
	if o, _, _ := f.st.Shop.ListOrders(ctx, shop.ListQuery{}); len(o) != 0 {
		t.Fatalf("failed checkouts left %d orders", len(o))
	}

	res, _ = f.do("POST", "/checkout/", good, cookies, own)
	loc := res.Header.Get("Location")
	if res.StatusCode != 303 || !strings.HasPrefix(loc, "/order/") {
		t.Fatalf("place order: %d %q", res.StatusCode, loc)
	}
	for _, c := range res.Cookies() {
		if c.Name == "sheaf_cart" && c.MaxAge >= 0 {
			t.Error("the cart was not cleared after the order")
		}
	}
	orders, _, _ := f.st.Shop.ListOrders(ctx, shop.ListQuery{})
	if len(orders) != 1 || orders[0].Total != 70000 || orders[0].Status != shop.StatusPending {
		t.Fatalf("orders: %+v", orders)
	}
	// 1 cap at 40000 + courier 30000. The page asks the customer to pay.
	res, b = f.do("GET", loc, nil, nil, "")
	if res.StatusCode != 200 || res.Header.Get("Cache-Control") != "no-store" || !strings.Contains(b, "Order 1001") || !strings.Contains(b, "KES 700.00 quoting SH-1001-") || !strings.Contains(b, "pending") {
		t.Fatalf("order page: %d %.1200s", res.StatusCode, b)
	}
	if res, _ = f.do("GET", "/order/"+strings.Repeat("0", 32)+"/", nil, nil, ""); res.StatusCode != 404 {
		t.Errorf("unknown order page: %d", res.StatusCode)
	}

	// The last cap is reserved: its page now says sold out, even though pages are cached.
	if _, b = f.do("GET", "/club-cap/", nil, nil, ""); !strings.Contains(b, "Sold out") || strings.Contains(b, "Add to cart") {
		t.Errorf("sold-out product still on sale")
	}
	res, b = add(url.Values{"product": {capID}, "qty": {"1"}}, own, nil)
	if res.StatusCode != 422 || !strings.Contains(b, "sold out") {
		t.Errorf("adding a sold-out product: %d", res.StatusCode)
	}
	// Cancelling the order puts it back on sale.
	f.st.Shop.Cancel(ctx, orders[0].ID, "test", "")
	if _, b = f.do("GET", "/club-cap/", nil, nil, ""); !strings.Contains(b, "Add to cart") {
		t.Errorf("cancelled order did not return the stock to the page")
	}

	// Paying by card redirects to the provider.
	res, _ = add(url.Values{"product": {capID}}, own, nil)
	card := url.Values{"action": {"place"}, "email": {"c@example.com"}, "name": {"C"}, "line1": {"1 Rd"}, "city": {"Kampala"}, "country": {"UG"}, "provider": {"card"}}
	res, _ = f.do("POST", "/checkout/", card, cartCookieFrom(res), own)
	if res.StatusCode != 303 || !strings.HasPrefix(res.Header.Get("Location"), "https://demo.test/order/") || !strings.Contains(res.Header.Get("Location"), "test_ref=tst_") {
		t.Errorf("card redirect: %d %q", res.StatusCode, res.Header.Get("Location"))
	}
}

func TestShopOffLeavesPagesAlone(t *testing.T) {
	f := newShopSite(t, "article")
	ctx := context.Background()
	set := f.st.Store.Settings()
	set.ShopEnabled = false
	f.st.Store.SaveSettings(ctx, set, "test")
	// A WordPress-imported "shop" page is just a page again.
	f.st.Store.CreateEntry(ctx, site.NewEntry{Type: "page", Slug: "shop", Title: "Shop", Status: "published", SEO: site.SEO{Description: "Products Archive"},
		Doc: content.NewDoc(content.Para("Nothing here yet."))}, "test", "")
	res, b := f.do("GET", "/shop/", nil, nil, "")
	if res.StatusCode != 200 || !strings.Contains(b, "Nothing here yet.") || strings.Contains(b, `class="shop-grid"`) {
		t.Errorf("/shop/ with the shop off: %d", res.StatusCode)
	}
	if res, _ = f.do("GET", "/cart/", nil, nil, ""); res.StatusCode != 404 {
		t.Errorf("/cart/ with the shop off: %d", res.StatusCode)
	}
	if _, b = f.do("GET", "/away-shirt/", nil, nil, ""); strings.Contains(b, "Add to cart") || strings.Contains(b, `"@type":"Product"`) {
		t.Error("a product page sells while the shop is off")
	}
	// Switched on, the shop front keeps the imported page's description.
	set.ShopEnabled = true
	f.st.Store.SaveSettings(ctx, set, "test")
	if _, b = f.do("GET", "/shop/", nil, nil, ""); !strings.Contains(b, `content="Products Archive"`) || !strings.Contains(b, `class="shop-grid"`) {
		t.Errorf("/shop/ lost the imported description or the product list")
	}
}

func TestShopCatalogueEveryTheme(t *testing.T) {
	for _, themeName := range allThemes {
		t.Run(themeName, func(t *testing.T) { runShopCatalogue(t, themeName) })
	}
}

func runShopCatalogue(t *testing.T, themeName string) {
	f := newShopSite(t, themeName)
	ctx := context.Background()
	sh := f.st.Shop
	kit, _ := sh.SaveCategory(ctx, shop.Category{Name: "Kit", Description: "Everything to wear."})
	if _, err := sh.SaveCategory(ctx, shop.Category{Name: "Shirts", ParentID: kit}); err != nil {
		t.Fatal(err)
	}
	if _, err := sh.SaveCategory(ctx, shop.Category{Name: "Accessories"}); err != nil {
		t.Fatal(err)
	}
	if err := sh.SetProductCategories(ctx, f.shirt, []string{"Shirts"}); err != nil {
		t.Fatal(err)
	}
	if err := sh.SetProductCategories(ctx, f.cap, []string{"Accessories"}); err != nil {
		t.Fatal(err)
	}
	get := func(path string) (*http.Response, string) {
		t.Helper()
		res, b := f.do("GET", path, nil, nil, "")
		if strings.Contains(b, "<no value>") || strings.Contains(b, "ZgotmplZ") {
			t.Errorf("%s: template left a gap", path)
		}
		return res, b
	}
	order := func(b string, first, second string) bool {
		i, j := strings.Index(b, first), strings.Index(b, second)
		return i >= 0 && j >= 0 && i < j
	}

	// The shop front has the menu, with counts that include subcategories.
	res, b := get("/shop/")
	for _, want := range []string{`aria-label="Categories"`, `/shop/category/shirts/"`, `/shop/category/accessories/"`, `/shop/category/kit/"`, "Kit <span", `name="q"`, `name="sort"`, "All products"} {
		if res.StatusCode != 200 || !strings.Contains(b, want) {
			t.Errorf("/shop/ lacks %q (%d)", want, res.StatusCode)
		}
	}
	if strings.Contains(b, "noindex") {
		t.Error("the shop front must be indexable")
	}

	// A category page lists its products, and those of its subcategories.
	res, b = get("/shop/category/shirts/")
	if res.StatusCode != 200 || !strings.Contains(b, "<h1>Shirts</h1>") || !strings.Contains(b, "Away Shirt") || strings.Contains(b, "Club Cap") || strings.Contains(b, "noindex") {
		t.Fatalf("category page: %d %.800s", res.StatusCode, b)
	}
	if !strings.Contains(b, `rel="canonical" href="https://demo.test/shop/category/shirts/"`) || !strings.Contains(b, "<title>Shirts") {
		t.Errorf("category canonical or title: %.600s", b)
	}
	if _, b = get("/shop/category/kit/"); !strings.Contains(b, "Away Shirt") || !strings.Contains(b, "Everything to wear.") {
		t.Errorf("parent category lacks its child's product or description")
	}
	if res, _ = get("/shop/page/1/"); res.StatusCode != 301 && res.StatusCode != 404 {
		t.Errorf("/shop/page/1/ = %d", res.StatusCode)
	}
	for _, p := range []string{"/shop/category/nope/", "/shop/category/Bad_Slug/", "/shop/page/2/", "/shop/category/shirts/page/2/", "/shop/nothing/"} {
		if res, _ = get(p); res.StatusCode != 404 {
			t.Errorf("%s = %d, want 404", p, res.StatusCode)
		}
	}

	// A product page links to its categories and names the primary one for Google.
	if _, b = get("/away-shirt/"); !strings.Contains(b, `/shop/category/shirts/"`) || !strings.Contains(b, `"category":"Shirts"`) {
		t.Errorf("product page lacks its category")
	}

	// Search: never cached, never indexed, and it does not poison the cached page.
	res, b = get("/shop/?q=cap")
	if res.StatusCode != 200 || res.Header.Get("Cache-Control") != "no-store" || res.Header.Get("X-Cache") != "BYPASS" || !strings.Contains(res.Header.Get("X-Robots-Tag"), "noindex") ||
		!strings.Contains(b, "Club Cap") || strings.Contains(b, "Away Shirt") || !strings.Contains(b, "1 result for") || !strings.Contains(b, `content="noindex, follow"`) {
		t.Fatalf("search: %d cc=%q x=%q\n%.1200s", res.StatusCode, res.Header.Get("Cache-Control"), res.Header.Get("X-Cache"), b)
	}
	if !strings.Contains(b, `rel="canonical" href="https://demo.test/shop/"`) {
		t.Error("a search page must point its canonical at the plain shop page")
	}
	if _, b = get("/shop/"); !strings.Contains(b, "Away Shirt") || !strings.Contains(b, "Club Cap") {
		t.Error("the cached shop page was replaced by a search result")
	}
	if _, b = get("/shop/?q=zzz"); !strings.Contains(b, "No products matched your search") {
		t.Error("an empty search did not say so")
	}
	if _, b = get("/shop/category/shirts/?q=cap"); !strings.Contains(b, "No products matched") {
		t.Error("search inside a category found a product outside it")
	}
	if _, b = get("/shop/?q=" + url.QueryEscape(`<script>alert(1)</script>`)); strings.Contains(b, "<script>alert(1)") {
		t.Error("the search text was not escaped")
	}
	if _, b = get("/shop/?q=" + url.QueryEscape(`"><b>x`)); strings.Contains(b, `"><b>x`) {
		t.Error("the search text broke out of its attribute")
	}

	// Sorting by price, and an unknown sort is ignored (and stays the cached page).
	_, b = get("/shop/?sort=price-asc")
	if !order(b, "Club Cap", "Away Shirt") || !strings.Contains(b, `<option value="price-asc" selected`) {
		t.Error("price ascending order")
	}
	if _, b = get("/shop/?sort=price-desc"); !order(b, "Away Shirt", "Club Cap") {
		t.Error("price descending order")
	}
	if res, b = get("/shop/?sort=bogus"); res.StatusCode != 200 || res.Header.Get("X-Cache") == "BYPASS" || strings.Contains(b, "noindex") {
		t.Errorf("unknown sort: %d x=%q", res.StatusCode, res.Header.Get("X-Cache"))
	}
	// Tracking parameters leave the cached page alone.
	if res, _ = get("/shop/?utm_source=x"); res.StatusCode != 200 || res.Header.Get("X-Cache") == "BYPASS" {
		t.Errorf("utm: %d x=%q", res.StatusCode, res.Header.Get("X-Cache"))
	}

	// Editing a category shows at once, even on cached pages.
	shirts, _ := sh.CategoryBySlug(ctx, "shirts")
	if _, err := sh.SaveCategory(ctx, shop.Category{ID: shirts.ID, Name: "Tops", Slug: "shirts", ParentID: kit}); err != nil {
		t.Fatal(err)
	}
	if _, b = get("/shop/category/shirts/"); !strings.Contains(b, "<h1>Tops</h1>") {
		t.Error("a renamed category still shows its old name")
	}

	// Sitemap lists the shop and the categories that have products, not empty ones.
	sh.SaveCategory(ctx, shop.Category{Name: "Empty"})
	res, b = get("/sitemap.xml")
	if !strings.Contains(b, "/shop/category/shirts/") || !strings.Contains(b, "/shop/</loc>") || strings.Contains(b, "/shop/category/empty/") || strings.Count(b, "/shop/</loc>") != 1 {
		t.Errorf("sitemap: %d %.1500s", res.StatusCode, b)
	}
	if _, b = get("/shop/"); strings.Contains(b, "/shop/category/empty/") {
		t.Error("an empty category is in the menu")
	}
}

func TestShopPaging(t *testing.T) {
	f := newShopSite(t, "article")
	ctx := context.Background()
	for i := 1; i <= 28; i++ {
		slug := "item-" + strconv.Itoa(100+i)
		e, err := f.st.Store.CreateEntry(ctx, site.NewEntry{Type: "page", Slug: slug, Title: "Item " + strconv.Itoa(100+i), Status: "published",
			Doc: content.NewDoc(content.Para("x"))}, "test", "")
		if err != nil {
			t.Fatal(err)
		}
		if err := f.st.Shop.SetProduct(ctx, shop.Product{EntryID: e.ID, Price: int64(1000 + i), Available: true}); err != nil {
			t.Fatal(err)
		}
	}
	// 30 products, 24 to a page.
	res, b := f.do("GET", "/shop/", nil, nil, "")
	if res.StatusCode != 200 || !strings.Contains(b, "Page 1 of 2") || !strings.Contains(b, `rel="next"`) || !strings.Contains(b, `/shop/page/2/"`) || strings.Contains(b, `rel="prev"`) {
		t.Fatalf("page 1: %d %.600s", res.StatusCode, b)
	}
	if strings.Count(b, `<li class="shop-card`) != 24 {
		t.Errorf("page 1 shows %d products", strings.Count(b, `<li class="shop-card`))
	}
	res, b = f.do("GET", "/shop/page/2/", nil, nil, "")
	if res.StatusCode != 200 || !strings.Contains(b, "Page 2 of 2") || !strings.Contains(b, `rel="prev"`) || !strings.Contains(b, "Page 2</title>") ||
		!strings.Contains(b, `rel="canonical" href="https://demo.test/shop/page/2/"`) || strings.Count(b, `<li class="shop-card`) != 6 {
		t.Fatalf("page 2: %d %.800s", res.StatusCode, b)
	}
	if res, _ = f.do("GET", "/shop/page/3/", nil, nil, ""); res.StatusCode != 404 {
		t.Errorf("page 3 = %d", res.StatusCode)
	}
	// Search pages keep the query in their paging links.
	res, b = f.do("GET", "/shop/?q=item", nil, nil, "")
	if !strings.Contains(b, "28 results for") || !strings.Contains(b, `href="/shop/?page=2&amp;q=item"`) {
		t.Errorf("search paging: %d %.1500s", res.StatusCode, b)
	}
	if res, b = f.do("GET", "/shop/?q=item&page=2", nil, nil, ""); res.StatusCode != 200 || strings.Count(b, `<li class="shop-card`) != 4 || !strings.Contains(b, `rel="prev"`) {
		t.Errorf("search page 2: %d", res.StatusCode)
	}
	if res, _ = f.do("GET", "/shop/?q=item&page=9", nil, nil, ""); res.StatusCode != 404 {
		t.Errorf("search page 9 = %d", res.StatusCode)
	}
	// A very long query is cut, and nothing breaks.
	if res, _ = f.do("GET", "/shop/?q="+strings.Repeat("x", 5000), nil, nil, ""); res.StatusCode != 200 {
		t.Errorf("long query = %d", res.StatusCode)
	}
}

func TestCheckoutLimitOverHTTP(t *testing.T) {
	f := newShopSite(t, "article")
	ctx := context.Background()
	cfg, _ := f.st.Shop.Config(ctx)
	cfg.Limits = shop.Limits{OrdersPerHour: 2}
	if err := f.st.Shop.SaveConfig(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	const own = "http://demo.test"
	p, _ := f.st.Shop.GetProduct(ctx, f.shirt)
	shirtID, variant := strconv.FormatInt(f.shirt, 10), strconv.FormatInt(p.Variants[1].ID, 10)
	place := func() (*http.Response, string) {
		res, _ := f.do("POST", "/_shop/cart/add", url.Values{"product": {shirtID}, "variant": {variant}, "qty": {"1"}}, nil, own)
		cookies := cartCookieFrom(res)
		if cookies == nil {
			t.Fatalf("no cart: %d", res.StatusCode)
		}
		return f.do("POST", "/checkout/", url.Values{"action": {"place"}, "email": {"buyer@example.com"}, "name": {"Buyer"}, "line1": {"1 Moi Avenue"},
			"city": {"Nairobi"}, "country": {"KE"}, "provider": {"bank"}}, cookies, own)
	}
	for i := 0; i < 2; i++ {
		if res, _ := place(); res.StatusCode != 303 {
			t.Fatalf("order %d: %d", i+1, res.StatusCode)
		}
	}
	res, b := place()
	if res.StatusCode != 429 || res.Header.Get("Retry-After") == "" || !strings.Contains(b, "Too many orders") {
		t.Fatalf("third order: %d retry=%q %.400s", res.StatusCode, res.Header.Get("Retry-After"), b)
	}
	if orders, _, _ := f.st.Shop.ListOrders(ctx, shop.ListQuery{}); len(orders) != 2 {
		t.Errorf("a refused checkout left %d orders", len(orders))
	}
}
