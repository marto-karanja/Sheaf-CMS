package admin

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/marto-karanja/sheaf-cms/internal/shop"
)

// The shop screens hold customer names, addresses and supplier costs, so they
// need the settings capability (site admins and owners), not just editing.

const ordersPerPage = 50

// shopErr turns a shop service error into an HTTP error a person can read.
func shopErr(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, shop.ErrNotFound):
		return errNotFound
	case errors.Is(err, shop.ErrConflict):
		return errStatus(http.StatusConflict, "The order is not in a state that allows that.")
	case errors.Is(err, shop.ErrInvalid), errors.Is(err, shop.ErrNoSecretKey), errors.Is(err, shop.ErrNotSupported), errors.Is(err, shop.ErrOutOfStock):
		return errStatus(http.StatusBadRequest, "%s", strings.TrimPrefix(err.Error(), "shop: "))
	}
	return err
}

// ---------- orders ----------

func (a *Admin) shopOrders(q *req) error {
	v := q.r.URL.Query()
	page, _ := strconv.Atoi(v.Get("page"))
	if page < 1 {
		page = 1
	}
	status := shop.Status(v.Get("status"))
	list, total, err := q.site.Shop.ListOrders(q.ctx, shop.ListQuery{Status: status, Search: strings.TrimSpace(v.Get("q")), Limit: ordersPerPage, Offset: (page - 1) * ordersPerPage})
	if err != nil {
		return shopErr(err)
	}
	cfg, _ := q.site.Shop.Config(q.ctx)
	return a.render(q, "shop_orders", "Orders", "orders", map[string]any{
		"List": list, "Total": total, "Page": page, "Pages": max(1, (total+ordersPerPage-1)/ordersPerPage), "Query": v,
		"Statuses": orderStatuses, "Enabled": q.site.Store.Settings().ShopEnabled, "Currency": cfg.Currency,
	})
}

var orderStatuses = []shop.Status{shop.StatusPending, shop.StatusPaid, shop.StatusOrdered, shop.StatusShipped, shop.StatusDelivered, shop.StatusCancelled, shop.StatusRefunded}

func (a *Admin) shopOrder(q *req) error {
	o, err := q.site.Shop.GetOrder(q.ctx, q.pathInt("oid"))
	if err != nil {
		return shopErr(err)
	}
	hist, err := q.site.Shop.History(q.ctx, o.ID)
	if err != nil {
		return shopErr(err)
	}
	var cost int64
	for _, it := range o.Items {
		cost += it.SupplierCost * int64(it.Qty)
	}
	emails, _ := q.site.Shop.Emails(q.ctx, o.ID)
	moves := map[string]bool{}
	for _, to := range orderStatuses {
		moves[string(to)] = shop.CanMove(o.Status, to)
	}
	return a.render(q, "shop_order", "Order #"+strconv.FormatInt(o.Number, 10), "orders", map[string]any{
		"O": o, "History": hist, "Moves": moves, "Cost": cost, "Margin": o.Subtotal - cost,
		"CostKnown": cost > 0,
		"Emails":    emails,
	})
}

func (a *Admin) shopOrderAction(q *req) error {
	id := q.pathInt("oid")
	svc, actor := q.site.Shop, q.actor()
	note := strings.TrimSpace(q.r.FormValue("note"))
	back := q.base() + "/shop/orders/" + strconv.FormatInt(id, 10)
	var msg string
	var err error
	switch q.r.PathValue("action") {
	case "paid":
		err, msg = svc.MarkPaid(q.ctx, id, actor, note), "Marked as paid"
	case "ordered":
		err, msg = svc.MarkOrdered(q.ctx, id, actor, note), "Marked as ordered from the supplier"
	case "ship":
		tracking := strings.TrimSpace(q.r.FormValue("tracking"))
		err, msg = svc.Ship(q.ctx, id, tracking, actor), "Marked as shipped"
	case "deliver":
		err, msg = svc.Deliver(q.ctx, id, actor), "Marked as delivered"
	case "cancel":
		err, msg = svc.Cancel(q.ctx, id, actor, note), "Order cancelled"
	case "refund":
		var manual bool
		manual, err = svc.Refund(q.ctx, id, actor, note)
		msg = "Refunded through the payment provider"
		if manual {
			msg = "Marked as refunded. The provider could not pay it back: send the money back by hand."
		}
	default:
		return errNotFound
	}
	if err != nil {
		return shopErr(err)
	}
	return q.back(back, msg)
}

// ---------- products ----------

func (a *Admin) shopProducts(q *req) error {
	v := q.r.URL.Query()
	page, _ := strconv.Atoi(v.Get("page"))
	if page < 1 {
		page = 1
	}
	const per = 100
	list, total, err := q.site.Shop.ListAllProducts(q.ctx, per, (page-1)*per)
	if err != nil {
		return shopErr(err)
	}
	cfg, _ := q.site.Shop.Config(q.ctx)
	return a.render(q, "shop_products", "Products", "products", map[string]any{
		"List": list, "Total": total, "Page": page, "Pages": max(1, (total+per-1)/per), "Query": v,
		"Currency": cfg.Currency, "Enabled": q.site.Store.Settings().ShopEnabled,
	})
}

// shopProductNew picks a page by its address and goes to its product form.
func (a *Admin) shopProductNew(q *req) error {
	slug := strings.Trim(strings.TrimSpace(q.r.FormValue("slug")), "/")
	e, err := q.site.Store.GetEntryBySlug(q.ctx, slug)
	if err != nil || e.Type == "post" {
		return errStatus(http.StatusBadRequest, "No page has the address %q. A product is a page: create the page first, then add price details here.", slug)
	}
	return q.redirect(q.base() + "/shop/products/" + strconv.FormatInt(e.ID, 10))
}

func (a *Admin) shopProduct(q *req) error {
	e, err := q.site.Store.GetEntry(q.ctx, q.pathInt("eid"))
	if err != nil {
		return errNotFound
	}
	cfg, _ := q.site.Shop.Config(q.ctx)
	p, err := q.site.Shop.GetProduct(q.ctx, e.ID)
	exists := err == nil
	if !exists {
		if !errors.Is(err, shop.ErrNotFound) {
			return shopErr(err)
		}
		p = &shop.Product{EntryID: e.ID, Available: true}
	}
	var cats []shop.Category
	if exists {
		if cats, err = q.site.Shop.ProductCategories(q.ctx, e.ID); err != nil {
			return shopErr(err)
		}
	}
	allCats, err := q.site.Shop.Categories(q.ctx)
	if err != nil {
		return shopErr(err)
	}
	return a.render(q, "shop_product", "Product: "+e.Title, "products", map[string]any{
		"Cats": cats, "AllCats": allCats,
		"E": e, "P": p, "Exists": exists, "Currency": cfg.Currency, "Blank": make([]struct{}, 3),
	})
}

func (a *Admin) shopProductSave(q *req) error {
	e, err := q.site.Store.GetEntry(q.ctx, q.pathInt("eid"))
	if err != nil || e.Type == "post" {
		return errNotFound
	}
	cfg, err := q.site.Shop.Config(q.ctx)
	if err != nil {
		return shopErr(err)
	}
	f := q.r.FormValue
	money := func(name string) (int64, error) { return shop.ParseDecimal(f(name), cfg.Currency) }
	p := shop.Product{EntryID: e.ID, SKU: strings.TrimSpace(f("sku")), Available: f("available") == "1",
		SupplierURL: strings.TrimSpace(f("supplier_url"))}
	if p.Price, err = money("price"); err != nil {
		return shopErr(err)
	}
	if p.ComparePrice, err = money("compare_price"); err != nil {
		return shopErr(err)
	}
	if p.SupplierCost, err = money("supplier_cost"); err != nil {
		return shopErr(err)
	}
	if s := strings.TrimSpace(f("stock")); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 0 {
			return errStatus(http.StatusBadRequest, "Stock must be a whole number, or blank when you do not count it.")
		}
		p.TrackStock, p.Stock = true, n
	}
	for _, line := range strings.Split(f("gallery"), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			p.Gallery = append(p.Gallery, line)
		}
	}
	form := q.r.Form
	for i, name := range form["vname"] {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		at := func(key string) string {
			if i < len(form[key]) {
				return strings.TrimSpace(form[key][i])
			}
			return ""
		}
		v := shop.Variant{Name: name, SKU: at("vsku"), Available: at("vavail") != "0", SupplierURL: at("vurl")}
		if v.Price, err = shop.ParseDecimal(at("vprice"), cfg.Currency); err != nil {
			return shopErr(err)
		}
		if v.SupplierCost, err = shop.ParseDecimal(at("vcost"), cfg.Currency); err != nil {
			return shopErr(err)
		}
		if s := at("vstock"); s != "" {
			n, err := strconv.Atoi(s)
			if err != nil || n < 0 {
				return errStatus(http.StatusBadRequest, "Stock for %q must be a whole number, or blank.", name)
			}
			v.TrackStock, v.Stock = true, n
		}
		p.Variants = append(p.Variants, v)
	}
	if err := q.site.Shop.SetProduct(q.ctx, p); err != nil {
		return shopErr(err)
	}
	if q.r.Form.Has("categories") {
		var refs []string
		for _, c := range strings.Split(f("categories"), ",") {
			if c = strings.TrimSpace(c); c != "" {
				refs = append(refs, c)
			}
		}
		if err := q.site.Shop.SetProductCategories(q.ctx, e.ID, refs); err != nil {
			return shopErr(err)
		}
	}
	return q.back(q.base()+"/shop/products/"+strconv.FormatInt(e.ID, 10), "Product saved")
}

func (a *Admin) shopProductRemove(q *req) error {
	id := q.pathInt("eid")
	if err := q.site.Shop.RemoveProduct(q.ctx, id); err != nil {
		return shopErr(err)
	}
	return q.back(q.base()+"/shop/products", "Product details removed. The page itself is untouched.")
}

// ---------- shop settings ----------

func (a *Admin) shopSettings(q *req) error {
	cfg, err := q.site.Shop.Config(q.ctx)
	if err != nil {
		return shopErr(err)
	}
	provs, err := q.site.Shop.Providers(q.ctx)
	if err != nil {
		return shopErr(err)
	}
	type rate struct {
		Name, Countries, Price, FreeOver string
	}
	rates := make([]rate, 0, len(cfg.Shipping)+2)
	for _, r := range cfg.Shipping {
		fo := ""
		if r.FreeOver > 0 {
			fo = shop.Decimal(r.FreeOver, cfg.Currency)
		}
		rates = append(rates, rate{r.Name, strings.Join(r.Countries, ", "), shop.Decimal(r.Price, cfg.Currency), fo})
	}
	for i := 0; i < 2; i++ {
		rates = append(rates, rate{})
	}
	recent, _ := q.site.Shop.RecentEmails(q.ctx, 10)
	var kinds []*shop.Kind
	for _, k := range shop.Kinds() {
		if k.DevOnly && !q.site.Shop.AllowTest {
			continue
		}
		kinds = append(kinds, k)
	}
	return a.render(q, "shop_settings", "Shop settings", "shopsettings", map[string]any{
		"Cfg": cfg, "Limits": cfg.Limits.Effective(), "TaxPercent": strconv.FormatFloat(float64(cfg.TaxBP)/100, 'f', -1, 64), "Rates": rates,
		"MailOn": q.site.Shop.Mailer != nil, "Emails": recent, "UserEmail": q.user.Email,
		"Providers": provs, "Kinds": kinds, "Enabled": q.site.Store.Settings().ShopEnabled,
		"SecretKey": q.site.Shop.Sealer != nil,
	})
}

func (a *Admin) shopSettingsSave(q *req) error {
	f := q.r.FormValue
	cfg := shop.Config{Currency: f("currency"), TaxName: strings.TrimSpace(f("tax_name")),
		NotifyEmail: f("notify_email"), ReplyTo: f("reply_to")}
	if cfg.Currency == "" {
		cfg.Currency = "USD"
	}
	cfg.Currency = strings.ToUpper(strings.TrimSpace(cfg.Currency))
	if t := strings.TrimSpace(f("tax_percent")); t != "" {
		pc, err := strconv.ParseFloat(t, 64)
		if err != nil || pc < 0 || pc > 100 {
			return errStatus(http.StatusBadRequest, "The tax rate is a percentage between 0 and 100.")
		}
		cfg.TaxBP = int(pc*100 + 0.5)
	}
	if old, err := q.site.Shop.Config(q.ctx); err == nil {
		cfg.Limits = old.Limits // keep what this form does not show
	}
	if q.r.Form.Has("lim_orders_per_hour") {
		for k, dst := range map[string]*int{"lim_orders_per_hour": &cfg.Limits.OrdersPerHour, "lim_open_per_email": &cfg.Limits.OpenPerEmail,
			"lim_open_per_visitor": &cfg.Limits.OpenPerVisitor, "lim_open_total": &cfg.Limits.OpenTotal, "lim_hold_minutes": &cfg.Limits.HoldMinutes,
			"lim_offline_hold_hours": &cfg.Limits.OfflineHoldHours} {
			v := strings.TrimSpace(f(k))
			if v == "" {
				*dst = 0
				continue
			}
			n, err := strconv.Atoi(v)
			if err != nil || n < 0 {
				return errStatus(http.StatusBadRequest, "The order limits are whole numbers (leave blank for the default).")
			}
			*dst = n
		}
	}
	form := q.r.Form
	for i, name := range form["rname"] {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		at := func(key string) string {
			if i < len(form[key]) {
				return strings.TrimSpace(form[key][i])
			}
			return ""
		}
		r := shop.ShippingRate{Name: name}
		for _, c := range strings.FieldsFunc(at("rcountries"), func(r rune) bool { return r == ',' || r == ' ' || r == ';' }) {
			r.Countries = append(r.Countries, strings.ToUpper(c))
		}
		var err error
		if r.Price, err = shop.ParseDecimal(at("rprice"), cfg.Currency); err != nil {
			return shopErr(err)
		}
		if r.FreeOver, err = shop.ParseDecimal(at("rfree"), cfg.Currency); err != nil {
			return shopErr(err)
		}
		cfg.Shipping = append(cfg.Shipping, r)
	}
	if err := q.site.Shop.SaveConfig(q.ctx, cfg); err != nil {
		return shopErr(err)
	}
	st := q.site.Store.Settings()
	if want := f("enabled") == "1"; want != st.ShopEnabled {
		st.ShopEnabled = want
		if err := q.site.Store.SaveSettings(q.ctx, st, q.actor()); err != nil {
			return errStatus(http.StatusBadRequest, "%s", err.Error())
		}
	}
	return q.back(q.base()+"/shop/settings", "Shop settings saved")
}

func (a *Admin) shopProviderSave(q *req) error {
	kind, ok := shop.LookupKind(q.r.FormValue("kind"))
	if !ok {
		return errStatus(http.StatusBadRequest, "Unknown payment method type.")
	}
	pc := shop.ProviderConfig{ID: strings.ToLower(strings.TrimSpace(q.r.FormValue("id"))), Kind: kind.Name,
		Label: strings.TrimSpace(q.r.FormValue("label")), Enabled: q.r.FormValue("enabled") == "1", Config: map[string]string{}}
	for _, fld := range kind.Fields {
		pc.Config[fld.Key] = strings.TrimSpace(q.r.FormValue("cfg_" + fld.Key))
	}
	if pc.Label == "" {
		pc.Label = kind.Title
	}
	if err := q.site.Shop.SaveProvider(q.ctx, pc); err != nil {
		return shopErr(err)
	}
	return q.back(q.base()+"/shop/settings#providers", "Payment method saved: "+pc.ID)
}

func (a *Admin) shopProviderRemove(q *req) error {
	id := q.r.FormValue("id")
	if err := q.site.Shop.RemoveProvider(q.ctx, id); err != nil {
		return shopErr(err)
	}
	return q.back(q.base()+"/shop/settings#providers", "Payment method removed: "+id)
}

// ---------- order emails ----------

func (a *Admin) shopEmailRetry(q *req) error {
	if err := q.site.Shop.RetryEmail(q.ctx, q.pathInt("mid")); err != nil {
		return shopErr(err)
	}
	to := q.base() + "/shop/settings#mail"
	if oid := q.formInt("order"); oid > 0 {
		to = q.base() + "/shop/orders/" + strconv.FormatInt(oid, 10)
	}
	return q.back(to, "Queued again. It is sent within a minute.")
}

// shopTestMail sends a test message to the signed-in person, so the mail
// settings can be checked without placing an order.
func (a *Admin) shopTestMail(q *req) error {
	if err := q.site.Shop.SendTest(q.ctx, q.user.Email); err != nil {
		return q.back(q.base()+"/shop/settings#mail", "The test email failed: "+err.Error())
	}
	return q.back(q.base()+"/shop/settings#mail", "Test email sent to "+q.user.Email)
}

// ---------- product categories ----------

func (a *Admin) shopCategories(q *req) error {
	cats, err := q.site.Shop.Categories(q.ctx)
	if err != nil {
		return shopErr(err)
	}
	return a.render(q, "shop_categories", "Product categories", "categories", map[string]any{
		"Tree": shop.CategoryTree(cats), "All": cats, "Enabled": q.site.Store.Settings().ShopEnabled,
	})
}

func categoryForm(q *req) shop.Category {
	f := q.r.FormValue
	c := shop.Category{Name: f("name"), Slug: f("slug"), Description: f("description")}
	c.ParentID, _ = strconv.ParseInt(f("parent"), 10, 64)
	return c
}

func (a *Admin) shopCategoryNew(q *req) error {
	if _, err := q.site.Shop.SaveCategory(q.ctx, categoryForm(q)); err != nil {
		return shopErr(err)
	}
	return q.back(q.base()+"/shop/categories", "Category added")
}

func (a *Admin) shopCategorySave(q *req) error {
	c := categoryForm(q)
	c.ID = q.pathInt("cid")
	if _, err := q.site.Shop.SaveCategory(q.ctx, c); err != nil {
		return shopErr(err)
	}
	return q.back(q.base()+"/shop/categories", "Category saved")
}

func (a *Admin) shopCategoryDelete(q *req) error {
	if err := q.site.Shop.DeleteCategory(q.ctx, q.pathInt("cid")); err != nil {
		return shopErr(err)
	}
	return q.back(q.base()+"/shop/categories", "Category deleted. Its products stay in the shop.")
}
