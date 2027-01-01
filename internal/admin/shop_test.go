package admin_test

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/marto-karanja/sheaf-cms/internal/mailer"
	"github.com/marto-karanja/sheaf-cms/internal/shop"
)

func TestShopAdmin(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	e.user("o@example.com", "Olive", true)
	e.user("ed@example.com", "Edie", false)
	if err := e.adm.Auth.Grant(ctx, mustUser(t, e, "ed@example.com"), "demo", "editor"); err != nil {
		t.Fatal(err)
	}
	o := e.login("o@example.com")
	b := "/admin/s/demo/shop/"

	// Every shop screen renders, with the shop still off.
	for _, p := range []string{"orders", "products", "settings"} {
		expect(t, o.get(b+p), http.StatusOK, p)
	}
	// Editors do not see customer data or supplier costs.
	ed := e.login("ed@example.com")
	for _, p := range []string{"orders", "products", "settings"} {
		expect(t, ed.get(b+p), http.StatusForbidden, "editor "+p)
	}

	// Settings: open the shop, set currency, tax and shipping, add a payment method.
	expect(t, o.post(b+"settings", url.Values{"enabled": {"1"}, "currency": {"usd"}, "tax_percent": {"7.5"}, "tax_name": {"VAT"},
		"rname": {"Courier", "", ""}, "rcountries": {"ke, ug", "", ""}, "rprice": {"5.50", "", ""}, "rfree": {"100", "", ""}}), http.StatusSeeOther, "save settings")
	cfg, err := e.st.Shop.Config(ctx)
	if err != nil || cfg.Currency != "USD" || cfg.TaxBP != 750 || len(cfg.Shipping) != 1 || cfg.Shipping[0].Price != 550 || cfg.Shipping[0].FreeOver != 10000 ||
		strings.Join(cfg.Shipping[0].Countries, ",") != "KE,UG" {
		t.Fatalf("config not saved: %+v %v", cfg, err)
	}
	if !e.st.Store.Settings().ShopEnabled {
		t.Fatal("shop not enabled")
	}
	expect(t, o.post(b+"providers", url.Values{"kind": {"manual"}, "id": {"bank"}, "label": {"Bank transfer"}, "enabled": {"1"}, "cfg_instructions": {"Pay to account 123"}}),
		http.StatusSeeOther, "add provider")
	if provs, _ := e.st.Shop.Providers(ctx); len(provs) != 1 || provs[0].ID != "bank" || !provs[0].Enabled {
		t.Fatalf("provider not saved: %+v", provs)
	}
	if page := o.get(b + "settings").Body.String(); !strings.Contains(page, "Bank transfer") || !strings.Contains(page, `value="7.5"`) {
		t.Fatal("settings page does not show the saved values")
	}
	// A bad rate is refused, not saved.
	expect(t, o.post(b+"settings", url.Values{"currency": {"USD"}, "rname": {"X"}, "rprice": {"1.999"}}), http.StatusBadRequest, "too many decimals")

	// Products: a page becomes a product with an option.
	about, err := e.st.Store.GetEntryBySlug(ctx, "about")
	if err != nil {
		t.Fatal(err)
	}
	id := strconv.FormatInt(about.ID, 10)
	w := o.post(b+"products/new", url.Values{"slug": {"/about/"}})
	expect(t, w, http.StatusSeeOther, "pick page")
	if loc := w.Header().Get("Location"); !strings.HasSuffix(loc, "/shop/products/"+id) {
		t.Fatalf("redirected to %q", loc)
	}
	expect(t, o.post(b+"products/new", url.Values{"slug": {"no-such-page"}}), http.StatusBadRequest, "unknown page")
	expect(t, o.get(b+"products/"+id), http.StatusOK, "product form")
	expect(t, o.post(b+"products/"+id, url.Values{"price": {"1,200.00"}, "available": {"1"}, "stock": {"4"}, "supplier_url": {"https://supplier.example/x"}, "supplier_cost": {"700"},
		"gallery": {"/media/a.jpg\n\n/media/b.jpg"},
		"vname":   {"Small", "Large", "", ""}, "vsku": {"S", "L", "", ""}, "vprice": {"", "1300", "", ""}, "vavail": {"1", "1", "1", "1"}, "vstock": {"2", "", "", ""},
		"vurl": {"", "", "", ""}, "vcost": {"", "", "", ""}}), http.StatusSeeOther, "save product")
	p, err := e.st.Shop.GetProduct(ctx, about.ID)
	if err != nil || p.Price != 120000 || p.SupplierCost != 70000 || !p.TrackStock || p.Stock != 4 || len(p.Gallery) != 2 || len(p.Variants) != 2 ||
		p.Variants[1].Price != 130000 || !p.Variants[0].TrackStock || p.Variants[0].Stock != 2 {
		t.Fatalf("product not saved: %+v %v", p, err)
	}
	if page := o.get(b + "products").Body.String(); !strings.Contains(page, "About") || !strings.Contains(page, "from USD 1,200.00") {
		t.Fatal("product list does not show the product")
	}
	if page := o.get(b + "products/" + id).Body.String(); !strings.Contains(page, `value="1200.00"`) || !strings.Contains(page, `value="Large"`) {
		t.Fatal("product form does not show saved values")
	}
	expect(t, o.post(b+"products/"+id, url.Values{"price": {"abc"}}), http.StatusBadRequest, "bad price")

	// Orders: place one through the service, then work it from the admin.
	ord, err := e.st.Shop.CreateOrder(ctx, shop.NewOrder{Currency: "USD", Email: "buyer@example.com", Name: "Buyer", Shipping: 550,
		Address: shop.Address{Line1: "1 Road", City: "Nairobi", Country: "KE"},
		Items:   []shop.NewItem{{Name: "About", EntryID: about.ID, Qty: 2, UnitPrice: 120000, SupplierURL: "https://supplier.example/x", SupplierCost: 70000}}})
	if err != nil {
		t.Fatal(err)
	}
	oid := strconv.FormatInt(ord.ID, 10)
	if page := o.get(b + "orders").Body.String(); !strings.Contains(page, "buyer@example.com") || !strings.Contains(page, "#"+strconv.FormatInt(ord.Number, 10)) {
		t.Fatal("order list does not show the order")
	}
	if page := o.get(b + "orders?status=shipped").Body.String(); strings.Contains(page, "buyer@example.com") {
		t.Fatal("status filter ignored")
	}
	if page := o.get(b + "orders?q=buyer%40example.com").Body.String(); !strings.Contains(page, "buyer@example.com") {
		t.Fatal("search found nothing")
	}
	page := o.get(b + "orders/" + oid).Body.String()
	for _, want := range []string{"1 Road", "Order from supplier", "Mark as paid", "Cancel order"} {
		if !strings.Contains(page, want) {
			t.Errorf("order page lacks %q", want)
		}
	}
	if strings.Contains(page, "Mark as shipped") {
		t.Error("an unpaid order offers shipping")
	}
	// Out-of-order moves are refused.
	expect(t, o.post(b+"orders/"+oid+"/ship", url.Values{"tracking": {"X"}}), http.StatusConflict, "ship unpaid")
	expect(t, o.post(b+"orders/"+oid+"/nonsense", url.Values{}), http.StatusNotFound, "unknown action")
	expect(t, o.get(b+"orders/99999"), http.StatusNotFound, "missing order")
	for _, step := range []struct {
		action string
		form   url.Values
		status shop.Status
	}{
		{"paid", url.Values{"note": {"transfer seen"}}, shop.StatusPaid},
		{"ordered", url.Values{"note": {"supplier #55"}}, shop.StatusOrdered},
		{"ship", url.Values{"tracking": {"TRK123"}}, shop.StatusShipped},
		{"deliver", url.Values{}, shop.StatusDelivered},
		{"refund", url.Values{"note": {"changed mind"}}, shop.StatusRefunded},
	} {
		expect(t, o.post(b+"orders/"+oid+"/"+step.action, step.form), http.StatusSeeOther, step.action)
		got, _ := e.st.Shop.GetOrder(ctx, ord.ID)
		if got.Status != step.status {
			t.Fatalf("after %s the status is %s, want %s", step.action, got.Status, step.status)
		}
	}
	got, _ := e.st.Shop.GetOrder(ctx, ord.ID)
	if got.Tracking != "TRK123" {
		t.Errorf("tracking = %q", got.Tracking)
	}
	if page := o.get(b + "orders/" + oid).Body.String(); !strings.Contains(page, "TRK123") || !strings.Contains(page, "changed mind") || !strings.Contains(page, "Nothing more to do") {
		t.Error("order page does not show tracking, history and the finished state")
	}

	// Another order cancelled while unpaid gives its stock back.
	o2, err := e.st.Shop.CreateOrder(ctx, shop.NewOrder{Currency: "USD", Email: "b2@example.com", Items: []shop.NewItem{{Name: "About", EntryID: about.ID, Qty: 1, UnitPrice: 120000}}})
	if err != nil {
		t.Fatal(err)
	}
	before, _ := e.st.Shop.GetProduct(ctx, about.ID)
	expect(t, o.post(b+"orders/"+strconv.FormatInt(o2.ID, 10)+"/cancel", url.Values{}), http.StatusSeeOther, "cancel")
	after, _ := e.st.Shop.GetProduct(ctx, about.ID)
	if after.Stock != before.Stock+1 {
		t.Errorf("stock %d -> %d after cancel", before.Stock, after.Stock)
	}

	// Remove the provider and the product details; the page survives.
	expect(t, o.post(b+"providers/remove", url.Values{"id": {"bank"}}), http.StatusSeeOther, "remove provider")
	expect(t, o.post(b+"products/"+id+"/remove", url.Values{}), http.StatusSeeOther, "remove product")
	if _, err := e.st.Store.GetEntry(ctx, about.ID); err != nil {
		t.Fatal("removing product details deleted the page")
	}
	// CSRF is enforced on the new forms.
	bad := &client{e: e, cookie: o.cookie}
	expect(t, bad.post(b+"settings", url.Values{"currency": {"EUR"}}), http.StatusForbidden, "post without a CSRF token")
}

func TestShopAdminEmails(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	e.user("o@example.com", "Olive", true)
	o := e.login("o@example.com")
	b := "/admin/s/demo/shop/"
	expect(t, o.post(b+"settings", url.Values{"enabled": {"1"}, "currency": {"USD"}, "notify_email": {"boss@example.com"}, "reply_to": {"help@example.com"}}), http.StatusSeeOther, "save")
	cfg, _ := e.st.Shop.Config(ctx)
	if cfg.NotifyEmail != "boss@example.com" || cfg.ReplyTo != "help@example.com" {
		t.Fatalf("%+v", cfg)
	}
	expect(t, o.post(b+"settings", url.Values{"currency": {"USD"}, "notify_email": {"nope"}}), http.StatusBadRequest, "bad address")
	if page := o.get(b + "settings").Body.String(); !strings.Contains(page, "No mail server is set up") {
		t.Error("settings page does not say mail is off")
	}
	if page := o.get(b + "settings/testmail").Code; page != http.StatusMethodNotAllowed {
		t.Errorf("GET test mail = %d", page)
	}
	// With no mail server the test reports why, as a message on the page.
	w := o.post(b+"settings/testmail", url.Values{})
	expect(t, w, http.StatusSeeOther, "test mail without server")
	if loc := w.Header().Get("Location"); !strings.Contains(loc, "msg=") || !strings.Contains(loc, "failed") {
		t.Errorf("no failure message: %s", loc)
	}

	// With a mailer, orders queue and send; the order page lists the emails and failed ones can be retried.
	if err := e.st.Shop.SaveProvider(ctx, shop.ProviderConfig{ID: "bank", Kind: "manual", Label: "Bank", Enabled: true, Config: map[string]string{"instructions": "pay"}}); err != nil {
		t.Fatal(err)
	}
	ord, err := e.st.Shop.CreateOrder(ctx, shop.NewOrder{Currency: "USD", Email: "buyer@example.com", Name: "Buyer", Address: shop.Address{Country: "KE"},
		Items: []shop.NewItem{{Name: "Shirt", Qty: 1, UnitPrice: 1000}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.st.Shop.StartPayment(ctx, ord.ID, "bank", shop.Links{Base: "https://demo.test"}); err != nil {
		t.Fatal(err)
	}
	page := o.get(b + "orders/" + strconv.FormatInt(ord.ID, 10)).Body.String()
	if !strings.Contains(page, "We received your order") || !strings.Contains(page, "queued") {
		t.Fatal("order page does not list the queued email")
	}
	mem := &mailer.Memory{Fail: &mailer.PermanentError{Err: errors.New("550 refused")}}
	e.st.Shop.Mailer = mem
	e.st.Shop.FlushEmails(ctx, 10)
	list, _ := e.st.Shop.Emails(ctx, ord.ID)
	if len(list) != 1 || list[0].State != "failed" {
		t.Fatalf("%+v", list)
	}
	page = o.get(b + "orders/" + strconv.FormatInt(ord.ID, 10)).Body.String()
	if !strings.Contains(page, "/retry") || !strings.Contains(page, "550 refused") {
		t.Error("failed email has no retry button or error")
	}
	mem.Fail = nil
	expect(t, o.post(b+"emails/"+strconv.FormatInt(list[0].ID, 10)+"/retry", url.Values{"order": {strconv.FormatInt(ord.ID, 10)}}), http.StatusSeeOther, "retry")
	e.st.Shop.FlushEmails(ctx, 10)
	if len(mem.Sent()) != 1 {
		t.Fatalf("retried email not sent: %v", mem.Sent())
	}
	expect(t, o.post(b+"settings/testmail", url.Values{}), http.StatusSeeOther, "test mail")
	if len(mem.Sent()) != 2 || mem.Sent()[1].To != "o@example.com" {
		t.Fatalf("test mail not sent to the signed-in user: %v", mem.Sent())
	}
	if page := o.get(b + "settings").Body.String(); !strings.Contains(page, "Send a test email to o@example.com") {
		t.Error("settings page lacks the test button")
	}
}

func TestShopAdminLimits(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	e.user("o@example.com", "Olive", true)
	o := e.login("o@example.com")
	b := "/admin/s/demo/shop/"
	expect(t, o.post(b+"settings", url.Values{"currency": {"USD"}, "lim_orders_per_hour": {"4"}, "lim_open_per_email": {"2"},
		"lim_open_per_visitor": {""}, "lim_open_total": {"50"}, "lim_hold_minutes": {"45"}, "lim_offline_hold_hours": {"72"}}), http.StatusSeeOther, "save limits")
	cfg, _ := e.st.Shop.Config(ctx)
	if l := cfg.Limits; l.OrdersPerHour != 4 || l.OpenPerEmail != 2 || l.OpenPerVisitor != 0 || l.OpenTotal != 50 || l.HoldMinutes != 45 || l.OfflineHoldHours != 72 {
		t.Fatalf("limits = %+v", l)
	}
	if page := o.get(b + "settings").Body.String(); !strings.Contains(page, `name="lim_hold_minutes" type="number" min="0" value="45"`) || !strings.Contains(page, `placeholder="5"`) {
		t.Error("settings page does not show the limits and the default")
	}
	// A form that does not carry the limit fields leaves them alone.
	expect(t, o.post(b+"settings", url.Values{"currency": {"USD"}}), http.StatusSeeOther, "save without limit fields")
	if cfg, _ = e.st.Shop.Config(ctx); cfg.Limits.OrdersPerHour != 4 {
		t.Fatalf("limits lost: %+v", cfg.Limits)
	}
	expect(t, o.post(b+"settings", url.Values{"currency": {"USD"}, "lim_orders_per_hour": {"-1"}}), http.StatusBadRequest, "negative")
	expect(t, o.post(b+"settings", url.Values{"currency": {"USD"}, "lim_orders_per_hour": {"2"}, "lim_hold_minutes": {"5"}}), http.StatusBadRequest, "hold too short")
}

func TestShopAdminCategories(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	e.user("o@example.com", "Olive", true)
	e.user("ed@example.com", "Edie", false)
	if err := e.adm.Auth.Grant(ctx, mustUser(t, e, "ed@example.com"), "demo", "editor"); err != nil {
		t.Fatal(err)
	}
	o := e.login("o@example.com")
	b := "/admin/s/demo/shop/"
	expect(t, o.post(b+"settings", url.Values{"enabled": {"1"}, "currency": {"USD"}}), http.StatusSeeOther, "open shop")

	expect(t, o.get(b+"categories"), http.StatusOK, "empty list")
	expect(t, e.login("ed@example.com").get(b+"categories"), http.StatusForbidden, "editor")

	expect(t, o.post(b+"categories", url.Values{"name": {"Kit"}, "description": {"Shirts and scarves"}}), http.StatusSeeOther, "add")
	kit, err := e.st.Shop.CategoryBySlug(ctx, "kit")
	if err != nil || kit.Description != "Shirts and scarves" {
		t.Fatalf("category not saved: %+v %v", kit, err)
	}
	kid := strconv.FormatInt(kit.ID, 10)
	expect(t, o.post(b+"categories", url.Values{"name": {"Shirts"}, "parent": {kid}}), http.StatusSeeOther, "add child")
	shirts, _ := e.st.Shop.CategoryBySlug(ctx, "shirts")
	if shirts.ParentID != kit.ID {
		t.Fatalf("parent = %d", shirts.ParentID)
	}
	expect(t, o.post(b+"categories", url.Values{"name": {"Kit again"}, "slug": {"kit"}}), http.StatusBadRequest, "duplicate address")
	expect(t, o.post(b+"categories", url.Values{"name": {""}}), http.StatusBadRequest, "no name")
	sid := strconv.FormatInt(shirts.ID, 10)
	expect(t, o.post(b+"categories/"+kid, url.Values{"name": {"Kit"}, "parent": {sid}}), http.StatusBadRequest, "under its own child")
	expect(t, o.post(b+"categories/"+sid, url.Values{"name": {"T-shirts"}, "slug": {"shirts"}, "parent": {kid}}), http.StatusSeeOther, "rename")
	if c, _ := e.st.Shop.CategoryBySlug(ctx, "shirts"); c.Name != "T-shirts" {
		t.Fatalf("rename: %+v", c)
	}
	page := o.get(b + "categories").Body.String()
	if !strings.Contains(page, "T-shirts") || !strings.Contains(page, "Shirts and scarves") {
		t.Fatal("list does not show the categories")
	}

	// A product form takes category names, and shows them again.
	about, _ := e.st.Store.GetEntryBySlug(ctx, "about")
	id := strconv.FormatInt(about.ID, 10)
	expect(t, o.post(b+"products/"+id, url.Values{"price": {"10"}, "available": {"1"}, "categories": {"T-shirts, Brand new , ,Kit"}}), http.StatusSeeOther, "save product with categories")
	cats, _ := e.st.Shop.ProductCategories(ctx, about.ID)
	if len(cats) != 3 || cats[0].Slug != "shirts" || cats[2].Slug != "kit" {
		t.Fatalf("product categories = %+v", cats)
	}
	if page := o.get(b + "products/" + id).Body.String(); !strings.Contains(page, `value="T-shirts, Brand new, Kit"`) {
		t.Error("product form does not show its categories")
	}
	// A form without the field leaves them alone; an empty field clears them.
	expect(t, o.post(b+"products/"+id, url.Values{"price": {"10"}, "available": {"1"}}), http.StatusSeeOther, "save without field")
	if cats, _ = e.st.Shop.ProductCategories(ctx, about.ID); len(cats) != 3 {
		t.Fatalf("categories lost: %+v", cats)
	}
	expect(t, o.post(b+"products/"+id, url.Values{"price": {"10"}, "available": {"1"}, "categories": {""}}), http.StatusSeeOther, "clear")
	if cats, _ = e.st.Shop.ProductCategories(ctx, about.ID); len(cats) != 0 {
		t.Fatalf("not cleared: %+v", cats)
	}

	expect(t, o.post(b+"categories/"+kid+"/delete", url.Values{}), http.StatusSeeOther, "delete")
	if _, err := e.st.Shop.CategoryBySlug(ctx, "kit"); !errors.Is(err, shop.ErrNotFound) {
		t.Fatalf("not deleted: %v", err)
	}
	if c, _ := e.st.Shop.CategoryBySlug(ctx, "shirts"); c == nil || c.ParentID != 0 {
		t.Fatalf("child after delete: %+v", c)
	}
	expect(t, o.post(b+"categories/"+kid+"/delete", url.Values{}), http.StatusNotFound, "delete twice")
}
