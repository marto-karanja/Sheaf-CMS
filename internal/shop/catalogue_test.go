package shop

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func (f *fixture) entry(slug, status string) int64 {
	f.t.Helper()
	res, err := f.svc.db.W.Exec(`INSERT INTO entries (type, slug, status, title, doc_json, created_at, updated_at, published_at)
		VALUES ('page', ?, ?, ?, '{}', '2026-12-01T00:00:00Z', '2026-12-01T00:00:00Z', '2026-12-01T00:00:00Z')`, slug, status, strings.ToUpper(slug[:1])+slug[1:])
	if err != nil {
		f.t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	return id
}

func (f *fixture) config() {
	f.t.Helper()
	err := f.svc.SaveConfig(context.Background(), Config{Currency: "kes", TaxBP: 1600, TaxName: "VAT", Shipping: []ShippingRate{
		{Name: "Nairobi courier", Countries: []string{"ke"}, Price: 30000, FreeOver: 500000},
		{Name: "International", Countries: []string{"*"}, Price: 250000},
	}})
	if err != nil {
		f.t.Fatal(err)
	}
}

func TestSetProductValidationAndVariants(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	id := f.entry("shirt", "published")
	for name, p := range map[string]Product{
		"no entry":       {Price: 100, Available: true},
		"no price":       {EntryID: id, Available: true},
		"negative":       {EntryID: id, Price: -1},
		"missing entry":  {EntryID: 999, Price: 100},
		"dup variants":   {EntryID: id, Price: 100, Variants: []Variant{{Name: "M"}, {Name: "m"}}},
		"unnamed":        {EntryID: id, Price: 100, Variants: []Variant{{Name: " "}}},
		"bad picture":    {EntryID: id, Price: 100, Gallery: []string{"javascript:alert(1)"}},
		"variants no px": {EntryID: id, Variants: []Variant{{Name: "M"}}},
		"bad link":       {EntryID: id, Price: 100, SupplierURL: "ftp://x"},
	} {
		if err := f.svc.SetProduct(ctx, p); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	err := f.svc.SetProduct(ctx, Product{EntryID: id, SKU: "SH", Price: 150000, ComparePrice: 200000, Available: true, Gallery: []string{"/wp-content/uploads/a.jpg"},
		Variants: []Variant{{Name: "M", Available: true, TrackStock: true, Stock: 3}, {Name: "L", Available: true, Price: 160000}}})
	if err != nil {
		t.Fatal(err)
	}
	p, err := f.svc.GetProduct(ctx, id)
	if err != nil || len(p.Variants) != 2 || p.Variants[0].Name != "M" || p.FromPrice() != 150000 || !p.InStock() {
		t.Fatalf("product: %+v %v", p, err)
	}
	mID := p.Variants[0].ID
	// Re-saving keeps variant ids and drops the ones left out.
	p.Variants = []Variant{{Name: "M", Available: true, TrackStock: true, Stock: 9}, {Name: "XL", Available: true}}
	if err := f.svc.SetProduct(ctx, *p); err != nil {
		t.Fatal(err)
	}
	p, _ = f.svc.GetProduct(ctx, id)
	if len(p.Variants) != 2 || p.Variants[0].ID != mID || p.Variants[0].Stock != 9 || p.Variants[1].Name != "XL" {
		t.Errorf("variants after edit: %+v", p.Variants)
	}
	if _, err := f.svc.GetProduct(ctx, 12345); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown product: %v", err)
	}
	items, total, err := f.svc.ListProducts(ctx, 10, 0)
	if err != nil || total != 1 || items[0].Slug != "shirt" || items[0].Title != "Shirt" || len(items[0].Variants) != 2 {
		t.Errorf("list: %+v %d %v", items, total, err)
	}
	f.entry("hidden", "draft")
	f.svc.SetProduct(ctx, Product{EntryID: f.entry("draftprod", "draft"), Price: 5, Available: true})
	if _, total, _ = f.svc.ListProducts(ctx, 10, 0); total != 1 {
		t.Errorf("drafts listed: %d", total)
	}
	if err := f.svc.RemoveProduct(ctx, id); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.RemoveProduct(ctx, id); !errors.Is(err, ErrNotFound) {
		t.Errorf("removing twice: %v", err)
	}
}

func TestShippingConfig(t *testing.T) {
	f := newFixture(t)
	f.config()
	cfg, _ := f.svc.Config(context.Background())
	if cfg.Currency != "KES" || cfg.Shipping[0].Countries[0] != "KE" {
		t.Fatalf("config: %+v", cfg)
	}
	if r, price, ok := cfg.RateFor("ke", 100000); !ok || r.Name != "Nairobi courier" || price != 30000 {
		t.Errorf("Kenya: %v %d %v", r, price, ok)
	}
	if _, price, _ := cfg.RateFor("KE", 500000); price != 0 {
		t.Errorf("free over: %d", price)
	}
	if r, price, ok := cfg.RateFor("UG", 100); !ok || r.Name != "International" || price != 250000 {
		t.Errorf("elsewhere: %v %d", r, price)
	}
	codes, any := cfg.Countries()
	if len(codes) != 1 || !any {
		t.Errorf("countries: %v %v", codes, any)
	}
	for name, bad := range map[string]Config{
		"currency":  {Currency: "K"},
		"no name":   {Currency: "KES", Shipping: []ShippingRate{{Countries: []string{"KE"}}}},
		"countries": {Currency: "KES", Shipping: []ShippingRate{{Name: "x"}}},
		"bad code":  {Currency: "KES", Shipping: []ShippingRate{{Name: "x", Countries: []string{"KEN"}}}},
		"tax":       {Currency: "KES", TaxBP: 20000},
	} {
		if err := f.svc.SaveConfig(context.Background(), bad); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	none := Config{Currency: "KES", Shipping: []ShippingRate{{Name: "KE only", Countries: []string{"KE"}, Price: 1}}}
	if _, _, ok := none.RateFor("UG", 1); ok {
		t.Error("delivered to a country with no rate")
	}
}

func TestCartCookie(t *testing.T) {
	lines := AddLine(nil, CartLine{Product: 1, Qty: 2})
	lines = AddLine(lines, CartLine{Product: 1, Qty: 3})
	lines = AddLine(lines, CartLine{Product: 1, Variant: 4, Qty: 1})
	lines = AddLine(lines, CartLine{Product: 2, Qty: 0})
	if len(lines) != 2 || lines[0].Qty != 5 {
		t.Fatalf("lines: %+v", lines)
	}
	got := ParseCart(EncodeCart(lines))
	if len(got) != 2 || got[0] != lines[0] || got[1] != lines[1] {
		t.Errorf("round trip: %+v", got)
	}
	for _, junk := range []string{"", "!!!", "e30", strings.Repeat("A", 5000), EncodeCart([]CartLine{{Product: -1, Qty: 1}})} {
		if got := ParseCart(junk); len(got) != 0 {
			t.Errorf("junk %.10q parsed: %+v", junk, got)
		}
	}
	var many []CartLine
	for i := 1; i <= 100; i++ {
		many = AddLine(many, CartLine{Product: int64(i), Qty: 1000})
	}
	if len(many) != maxCartLines || many[0].Qty != maxLineQty {
		t.Errorf("limits: %d lines, qty %d", len(many), many[0].Qty)
	}
	lines = SetQty(lines, 1, 0, 7)
	lines = SetQty(lines, 1, 4, 0)
	if len(lines) != 1 || lines[0].Qty != 7 {
		t.Errorf("set qty: %+v", lines)
	}
}

func TestPriceCart(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.config()
	shirt := f.entry("shirt", "published")
	f.svc.SetProduct(ctx, Product{EntryID: shirt, Price: 150000, Available: true,
		Variants: []Variant{{Name: "M", Available: true, TrackStock: true, Stock: 2}, {Name: "L", Available: true, Price: 170000}, {Name: "S", Available: false}}})
	scarf := f.entry("scarf", "published")
	f.svc.SetProduct(ctx, Product{EntryID: scarf, Price: 90000, Available: true, TrackStock: true, Stock: 0})
	cap := f.entry("cap", "published")
	f.svc.SetProduct(ctx, Product{EntryID: cap, Price: 40000, Available: true})
	draft := f.entry("sock", "draft")
	f.svc.SetProduct(ctx, Product{EntryID: draft, Price: 1000, Available: true})
	p, _ := f.svc.GetProduct(ctx, shirt)
	m, l, s := p.Variants[0].ID, p.Variants[1].ID, p.Variants[2].ID

	pc, err := f.svc.PriceCart(ctx, []CartLine{{Product: shirt, Variant: m, Qty: 2}, {Product: shirt, Variant: l, Qty: 1}, {Product: cap, Qty: 3}}, "")
	if err != nil {
		t.Fatal(err)
	}
	// 2*150000 + 170000 + 3*40000 = 590000; 16% VAT = 94400; shipping unknown.
	if pc.Subtotal != 590000 || pc.Tax != 94400 || pc.Shipping != 0 || pc.ShippingKnown || pc.Total != 684400 || pc.Count != 6 || len(pc.Problems()) != 0 {
		t.Errorf("cart: %+v", pc)
	}
	if pc, _ = f.svc.PriceCart(ctx, []CartLine{{Product: cap, Qty: 1}}, "KE"); pc.Shipping != 30000 || pc.ShippingName != "Nairobi courier" || !pc.ShippingKnown {
		t.Errorf("shipping KE: %+v", pc)
	}
	if pc, _ = f.svc.PriceCart(ctx, []CartLine{{Product: cap, Qty: 20}}, "KE"); pc.Shipping != 0 {
		t.Errorf("free shipping over: %+v", pc)
	}
	if pc, _ = f.svc.PriceCart(ctx, []CartLine{{Product: cap, Qty: 1}}, "TZ"); pc.Shipping != 250000 {
		t.Errorf("wildcard shipping: %+v", pc)
	}

	for name, line := range map[string]CartLine{
		"needs a variant":   {Product: shirt, Qty: 1},
		"unknown variant":   {Product: shirt, Variant: 99999, Qty: 1},
		"variant off":       {Product: shirt, Variant: s, Qty: 1},
		"more than stock":   {Product: shirt, Variant: m, Qty: 3},
		"sold out":          {Product: scarf, Qty: 1},
		"not a product":     {Product: 424242, Qty: 1},
		"draft":             {Product: draft, Qty: 1},
		"variant on simple": {Product: cap, Variant: 5, Qty: 1},
	} {
		pc, err := f.svc.PriceCart(ctx, []CartLine{line}, "KE")
		if err != nil || len(pc.Problems()) != 1 || pc.Subtotal != 0 {
			t.Errorf("%s: %+v %v", name, pc, err)
		}
	}
}

func TestPlaceOrderUsesCataloguePricesAndStock(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.config()
	f.provider("bank", "manual", map[string]string{"instructions": "pay"})
	shirt := f.entry("shirt", "published")
	f.svc.SetProduct(ctx, Product{EntryID: shirt, SKU: "SH", Price: 150000, Available: true, SupplierCost: 60000, SupplierURL: "https://supplier.example/x",
		Variants: []Variant{{Name: "M", Available: true, TrackStock: true, Stock: 3, SupplierCost: 70000}}})
	p, _ := f.svc.GetProduct(ctx, shirt)
	m := p.Variants[0].ID
	buyer := Checkout{Email: "b@example.com", Name: "B", Address: Address{Country: "ke", Line1: "1 Road"}}

	if _, err := f.svc.PlaceOrder(ctx, nil, buyer); err == nil {
		t.Error("an empty cart was accepted")
	}
	noCountry := buyer
	noCountry.Address.Country = ""
	var ce *ErrCart
	if _, err := f.svc.PlaceOrder(ctx, []CartLine{{Product: shirt, Variant: m, Qty: 1}}, noCountry); !errors.As(err, &ce) {
		t.Errorf("no country: %v", err)
	}
	o, err := f.svc.PlaceOrder(ctx, []CartLine{{Product: shirt, Variant: m, Qty: 2}}, buyer)
	if err != nil {
		t.Fatal(err)
	}
	// 2*150000 + 16% VAT (48000) + 30000 shipping
	if o.Subtotal != 300000 || o.Tax != 48000 || o.Shipping != 30000 || o.Total != 378000 || o.Address.Country != "KE" {
		t.Errorf("order totals: %+v", o)
	}
	it := o.Items[0]
	if it.Name != "Shirt" || it.Variant != "M" || it.SKU != "SH" || it.SupplierCost != 70000 || it.SupplierURL != "https://supplier.example/x" || it.VariantID != m || it.EntryID != shirt {
		t.Errorf("order item: %+v", it)
	}
	if p, _ = f.svc.GetProduct(ctx, shirt); p.Variants[0].Stock != 1 {
		t.Errorf("stock after order: %d", p.Variants[0].Stock)
	}
	if _, err := f.svc.PlaceOrder(ctx, []CartLine{{Product: shirt, Variant: m, Qty: 2}}, buyer); !errors.As(err, &ce) {
		t.Errorf("over-selling: %v", err)
	}
	if p, _ = f.svc.GetProduct(ctx, shirt); p.Variants[0].Stock != 1 {
		t.Errorf("failed order changed stock: %d", p.Variants[0].Stock)
	}
	if err := f.svc.Cancel(ctx, o.ID, "admin", ""); err != nil {
		t.Fatal(err)
	}
	if p, _ = f.svc.GetProduct(ctx, shirt); p.Variants[0].Stock != 3 {
		t.Errorf("cancel did not return stock: %d", p.Variants[0].Stock)
	}
	// Refunding a paid order does not put stock back: the goods may be gone.
	o2, _ := f.svc.PlaceOrder(ctx, []CartLine{{Product: shirt, Variant: m, Qty: 1}}, buyer)
	f.svc.MarkPaid(ctx, o2.ID, "admin", "")
	f.svc.Refund(ctx, o2.ID, "admin", "")
	if p, _ = f.svc.GetProduct(ctx, shirt); p.Variants[0].Stock != 2 {
		t.Errorf("refund changed stock: %d", p.Variants[0].Stock)
	}
	if _, err := f.svc.PlaceOrder(ctx, []CartLine{{Product: shirt, Variant: m, Qty: 1}}, Checkout{Email: "b@example.com", Address: Address{Country: "KE"}}); err != nil {
		t.Errorf("a plain order: %v", err)
	}
	// Money line up with a currency the shop does not set up.
	g := newFixture(t)
	if _, err := g.svc.PlaceOrder(ctx, []CartLine{{Product: 1, Qty: 1}}, buyer); !errors.As(err, &ce) {
		t.Errorf("unconfigured shop: %v", err)
	}
}

func TestLastItemGoesToOneBuyer(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.config()
	id := f.entry("rare", "published")
	f.svc.SetProduct(ctx, Product{EntryID: id, Price: 1000, Available: true, TrackStock: true, Stock: 1})
	var ok, soldOut atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := f.svc.PlaceOrder(ctx, []CartLine{{Product: id, Qty: 1}}, Checkout{Email: "x@example.com", Address: Address{Country: "KE"}})
			var ce *ErrCart
			switch {
			case err == nil:
				ok.Add(1)
			case errors.As(err, &ce):
				soldOut.Add(1)
			default:
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if ok.Load() != 1 || soldOut.Load() != 9 {
		t.Errorf("sold to %d buyers, refused %d", ok.Load(), soldOut.Load())
	}
	if p, _ := f.svc.GetProduct(ctx, id); p.Stock != 0 {
		t.Errorf("stock: %d", p.Stock)
	}
}

func TestCatalogueChangesBumpTheCacheRevision(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	rev := func() int64 {
		var v int64
		f.svc.db.R.QueryRow(`SELECT value FROM meta WHERE key = 'rev'`).Scan(&v)
		return v
	}
	f.config()
	id := f.entry("hat", "published")
	r0 := rev()
	f.svc.SetProduct(ctx, Product{EntryID: id, Price: 100, Available: true, TrackStock: true, Stock: 5})
	r1 := rev()
	f.svc.PlaceOrder(ctx, []CartLine{{Product: id, Qty: 1}}, Checkout{Email: "x@example.com", Address: Address{Country: "KE"}})
	r2 := rev()
	if !(r1 > r0 && r2 > r1) {
		t.Errorf("revisions %d %d %d: pages would show stale stock", r0, r1, r2)
	}
}
