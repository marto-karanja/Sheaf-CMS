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
