package wpimport

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/marto-karanja/sheaf-cms/internal/shop"
	"github.com/marto-karanja/sheaf-cms/internal/tenant"
	"github.com/marto-karanja/sheaf-cms/internal/web"
)

func f64(v float64) *float64 { return &v }

func wooShop() *WooShop {
	s := &WooShop{Currency: "KES", Decimals: 2}
	s.Pages.Shop, s.Pages.Cart, s.Pages.Checkout, s.Pages.MyAccount = 100, 101, 102, 103
	return s
}

func wooBundle() *Bundle {
	b := &Bundle{
		Format: "sheaf-wp-bundle", Version: 1,
		Site: SiteInfo{Home: "https://example.com/", SiteURL: "https://example.com/", Name: "Example Shop",
			PermalinkStructure: "/%postname%/", PostsPerPage: 10, BlogPublic: 1, Language: "en-US"},
		Attachments: []Attachment{
			{ID: 50, URL: "https://example.com/wp-content/uploads/2026/01/shirt.jpg", File: "2026/01/shirt.jpg", Mime: "image/jpeg"},
			{ID: 51, URL: "https://example.com/wp-content/uploads/2026/01/shirt-back.jpg", File: "2026/01/shirt-back.jpg", Mime: "image/jpeg"},
		},
		Shop: wooShop(),
		Posts: []Post{
			{ID: 100, Type: "page", Status: "publish", Slug: "shop", Title: "Shop", Permalink: "https://example.com/shop/"},
			{ID: 101, Type: "page", Status: "publish", Slug: "cart", Title: "Cart", Content: "[woocommerce_cart]", Permalink: "https://example.com/cart/"},
			{ID: 102, Type: "page", Status: "publish", Slug: "checkout", Title: "Checkout", Content: "[woocommerce_checkout]", Permalink: "https://example.com/checkout/"},
			{ID: 103, Type: "page", Status: "publish", Slug: "my-account", Title: "My account", Content: "[woocommerce_my_account]", Permalink: "https://example.com/my-account/"},
			{ID: 200, Type: "product", Status: "publish", Slug: "away-shirt", Title: "Away Shirt", Content: "<p>A fine shirt.</p>", Excerpt: "Fine.",
				DateGMT: "2026-01-02 10:00:00", ModifiedGMT: "2026-01-03 10:00:00", Permalink: "https://example.com/product/away-shirt/",
				Meta: PHPMap{"_thumbnail_id": "50"}},
			{ID: 201, Type: "product", Status: "publish", Slug: "scarf", Title: "Scarf", Content: "<p>Warm.</p>", Permalink: "https://example.com/product/scarf/"},
			{ID: 202, Type: "product", Status: "publish", Slug: "affiliate-boots", Title: "Boots", Permalink: "https://example.com/product/affiliate-boots/"},
			{ID: 203, Type: "product", Status: "draft", Slug: "free-thing", Title: "Free thing"},
		},
		ProductTerms: []WooTerm{
			{ID: 9, Parent: 8, Slug: "kits", Name: "Kits", Link: "https://example.com/product-category/kits/"},
			{ID: 8, Slug: "clothing", Name: "Clothing &amp; Co", Link: "https://example.com/product-category/clothing/"},
			{ID: 1, Slug: "uncategorized", Name: "Uncategorized", Link: "https://example.com/product-category/uncategorized/"},
		},
		Products: []WooProduct{
			{ID: 200, Type: "simple", SKU: "AWAY-1", Price: "1500.00", RegularPrice: "2000.00", SalePrice: "1500.00", ManageStock: true,
				StockQuantity: f64(4), StockStatus: "instock", Backorders: "no", GalleryIDs: []int64{51}, Categories: []string{"Kits"}},
			{ID: 201, Type: "variable", Price: "800", StockStatus: "instock", Categories: []string{"Uncategorized"}, Variations: []WooVariation{
				{ID: 301, SKU: "S-S", Status: "publish", Price: "800", ManageStock: true, StockQuantity: f64(3), StockStatus: "instock", Backorders: "no",
					Attributes: []WooVariantA{{Name: "Size", Value: "Small"}}},
				{ID: 302, Status: "publish", Price: "900.50", ManageStock: false, StockStatus: "outofstock",
					Attributes: []WooVariantA{{Name: "Size", Value: "Large"}}},
				{ID: 303, Status: "private", Price: "800", StockStatus: "instock", Attributes: []WooVariantA{{Name: "Size", Value: "Medium"}}},
			}},
			{ID: 202, Type: "external", ProductURL: "https://shop.example.net/boots", Price: "5000"},
			{ID: 203, Type: "simple", Price: "", StockStatus: "instock"},
		},
	}
	return b
}

func TestWooImport(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	themes, _ := filepath.Abs("../../themes")
	reg, err := tenant.Open(filepath.Join(dir, "data"), themes)
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	st, err := reg.AddSite(ctx, "ex", "Example", "article", []string{"example.com"})
	if err != nil {
		t.Fatal(err)
	}
	b := wooBundle()
	opt := Options{Shop: st.Shop}
	rep, err := Run(ctx, b, st.Store, opt)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Errors) != 0 || rep.Products["for sale"] != 2 || rep.Products["page only"] != 2 || rep.Variants != 2 {
		t.Fatalf("report: products %v variants %d errors %v", rep.Products, rep.Variants, rep.Errors)
	}
	cfg, _ := st.Shop.Config(ctx)
	if cfg.Currency != "KES" {
		t.Fatalf("currency = %q", cfg.Currency)
	}

	e, err := st.Store.GetEntryBySlug(ctx, "away-shirt")
	if err != nil || e.Type != "page" || e.Excerpt != "Fine." || e.FeaturedImage != "/wp-content/uploads/2026/01/shirt.jpg" {
		t.Fatalf("entry = %+v, %v", e, err)
	}
	p, err := st.Shop.GetProduct(ctx, e.ID)
	if err != nil {
		t.Fatal(err)
	}
	if p.Price != 150000 || p.ComparePrice != 200000 || !p.TrackStock || p.Stock != 4 || p.SKU != "AWAY-1" || !p.Available ||
		len(p.Gallery) != 1 || p.Gallery[0] != "/wp-content/uploads/2026/01/shirt-back.jpg" {
		t.Fatalf("product = %+v", p)
	}
	sc, _ := st.Store.GetEntryBySlug(ctx, "scarf")
	sp, err := st.Shop.GetProduct(ctx, sc.ID)
	if err != nil || len(sp.Variants) != 2 || sp.Price != 80000 {
		t.Fatalf("scarf = %+v, %v", sp, err)
	}
	small, large := sp.Variants[0], sp.Variants[1]
	if small.Name != "Small" || !small.Available || !small.TrackStock || small.Stock != 3 || small.SKU != "S-S" {
		t.Fatalf("small = %+v", small)
	}
	if large.Name != "Large" || large.Available || large.Price != 90050 {
		t.Fatalf("large = %+v", large)
	}
	boots, err := st.Store.GetEntryBySlug(ctx, "affiliate-boots")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Shop.GetProduct(ctx, boots.ID); err == nil {
		t.Fatal("an external product must not be sold here")
	}
	if free, err := st.Store.GetEntryBySlug(ctx, "free-thing"); err != nil || free.Status != "draft" {
		t.Fatalf("free thing = %+v, %v", free, err)
	} else if _, err := st.Shop.GetProduct(ctx, free.ID); err == nil {
		t.Fatal("a product without a price must not be sold")
	}

	// A re-run changes nothing; an edit made in sheaf survives it.
	p.Price = 140000
	if err := st.Shop.SetProduct(ctx, *p); err != nil {
		t.Fatal(err)
	}
	rep2, err := Run(ctx, b, st.Store, opt)
	if err != nil || rep2.Entries["created"] != 0 || rep2.Entries["updated"] != 0 || rep2.Products["unchanged"] != 2 {
		t.Fatalf("re-run: %v %v %v", rep2.Entries, rep2.Products, err)
	}
	if again, _ := st.Shop.GetProduct(ctx, e.ID); again.Price != 140000 {
		t.Fatalf("an edit in sheaf was overwritten: %d", again.Price)
	}
	// A price change in WooCommerce does reach the shop.
	b.Products[0].Price, b.Products[0].SalePrice = "1200", "1200"
	rep3, err := Run(ctx, b, st.Store, opt)
	if err != nil || rep3.Entries["updated"] != 1 {
		t.Fatalf("third run: %v %v", rep3.Entries, err)
	}
	if again, _ := st.Shop.GetProduct(ctx, e.ID); again.Price != 120000 {
		t.Fatalf("price = %d", again.Price)
	}

	set := st.Store.Settings()
	set.ShopEnabled = true
	if err := st.Store.SaveSettings(ctx, set, "test"); err != nil {
		t.Fatal(err)
	}
	// Old addresses: the product, its category and the WooCommerce pages.
	srv := &web.Server{Reg: reg}
	for path, to := range map[string]string{
		"/product/away-shirt/":    "/away-shirt/",
		"/product-category/kits/": "/shop/category/kits/",
		"/my-account/":            "/",
	} {
		r := CheckURLs(srv.Handler(), "example.com", []string{path})[0]
		if r.Status != 301 || !r.OK {
			t.Errorf("%s = %+v, want a redirect towards %s", path, r, to)
		}
	}
	if _, err := st.Store.GetEntryBySlug(ctx, "shop"); err == nil {
		t.Error("the empty WooCommerce shop page was imported as a page")
	}
	if !strings.Contains(strings.Join(rep.Notes, " "), "sheaf shop enable") {
		t.Errorf("notes = %v", rep.Notes)
	}
}

func TestWooCurrencyMismatchAndNoShop(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	themes, _ := filepath.Abs("../../themes")
	reg, err := tenant.Open(filepath.Join(dir, "data"), themes)
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	st, _ := reg.AddSite(ctx, "ex", "Example", "article", []string{"example.com"})
	if err := st.Shop.SaveConfig(ctx, shop.Config{Currency: "USD"}); err != nil {
		t.Fatal(err)
	}
	rep, err := Run(ctx, wooBundle(), st.Store, Options{Shop: st.Shop})
	if err != nil || len(rep.Errors) != 1 || !strings.Contains(rep.Errors[0], "USD") {
		t.Fatalf("errors = %v, %v", rep.Errors, err)
	}
	e, err := st.Store.GetEntryBySlug(ctx, "away-shirt")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Shop.GetProduct(ctx, e.ID); err == nil {
		t.Fatal("a product was sold in the wrong currency")
	}

	// Without a shop service products are plain pages and say so.
	st2, _ := reg.AddSite(ctx, "ex2", "Example Two", "article", []string{"two.example.com"})
	rep2, err := Run(ctx, wooBundle(), st2.Store, Options{})
	if err != nil || len(rep2.Notes) == 0 {
		t.Fatalf("notes = %v, %v", rep2.Notes, err)
	}
}

func TestWooDryRunWritesNothing(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	themes, _ := filepath.Abs("../../themes")
	reg, err := tenant.Open(filepath.Join(dir, "data"), themes)
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	st, _ := reg.AddSite(ctx, "ex", "Example", "article", []string{"example.com"})
	rep, err := Run(ctx, wooBundle(), st.Store, Options{Shop: st.Shop, DryRun: true})
	if err != nil || rep.Products["for sale"] != 2 {
		t.Fatalf("%v %v", rep.Products, err)
	}
	if cfg, _ := st.Shop.Config(ctx); cfg.Currency != "" {
		t.Fatalf("a dry run set the currency: %q", cfg.Currency)
	}
	if _, err := st.Store.GetEntryBySlug(ctx, "away-shirt"); err == nil {
		t.Fatal("a dry run stored an entry")
	}
}

func TestWooCategories(t *testing.T) {
	ctx := context.Background()
	themes, _ := filepath.Abs("../../themes")
	reg, err := tenant.Open(filepath.Join(t.TempDir(), "data"), themes)
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	st, err := reg.AddSite(ctx, "ex", "Example", "article", []string{"example.com"})
	if err != nil {
		t.Fatal(err)
	}
	b := wooBundle()
	opt := Options{Shop: st.Shop}

	// A dry run creates nothing.
	dry, err := Run(ctx, b, st.Store, Options{Shop: st.Shop, DryRun: true})
	if err != nil || len(dry.Errors) != 0 {
		t.Fatalf("dry run: %v %v", err, dry.Errors)
	}
	if cats, _ := st.Shop.Categories(ctx); len(cats) != 0 {
		t.Fatalf("dry run created categories: %+v", cats)
	}

	rep, err := Run(ctx, b, st.Store, opt)
	if err != nil || len(rep.Errors) != 0 {
		t.Fatalf("import: %v %v", err, rep.Errors)
	}
	if rep.Products["categories created"] != 2 {
		t.Fatalf("report = %v", rep.Products)
	}
	kits, err := st.Shop.CategoryBySlug(ctx, "kits")
	if err != nil {
		t.Fatal(err)
	}
	clothing, err := st.Shop.CategoryBySlug(ctx, "clothing")
	if err != nil || clothing.Name != "Clothing & Co" || kits.ParentID != clothing.ID {
		t.Fatalf("tree: kits %+v clothing %+v %v", kits, clothing, err)
	}
	if kits.Count != 1 || clothing.Count != 1 {
		t.Fatalf("counts: kits %d clothing %d", kits.Count, clothing.Count)
	}
	if _, err := st.Shop.CategoryBySlug(ctx, "uncategorized"); err == nil {
		t.Error("WooCommerce's default category was imported")
	}
	shirt, _ := st.Store.GetEntryBySlug(ctx, "away-shirt")
	if cats, _ := st.Shop.ProductCategories(ctx, shirt.ID); len(cats) != 1 || cats[0].Slug != "kits" {
		t.Fatalf("shirt categories = %+v", cats)
	}
	scarf, _ := st.Store.GetEntryBySlug(ctx, "scarf")
	if cats, _ := st.Shop.ProductCategories(ctx, scarf.ID); len(cats) != 0 {
		t.Fatalf("scarf was put in the default category: %+v", cats)
	}

	// Old category pages go to the new ones, or to the shop when nothing is in them.
	for old, want := range map[string]string{
		"/product-category/kits/":          "/shop/category/kits/",
		"/product-category/clothing/":      "/shop/category/clothing/",
		"/product-category/uncategorized/": "/shop/",
	} {
		rd, err := st.Store.LookupRedirect(ctx, old)
		if err != nil || rd.To != want {
			t.Errorf("%s -> %+v %v, want %s", old, rd, err, want)
		}
	}

	// A second run changes nothing, and what you edited stays.
	if _, err := st.Shop.SaveCategory(ctx, shop.Category{ID: kits.ID, Slug: "kits", Name: "Team kits", ParentID: clothing.ID}); err != nil {
		t.Fatal(err)
	}
	rep2, err := Run(ctx, b, st.Store, opt)
	if err != nil || len(rep2.Errors) != 0 || rep2.Products["categories created"] != 0 {
		t.Fatalf("second run: %v %v %v", err, rep2.Errors, rep2.Products)
	}
	if c, _ := st.Shop.CategoryBySlug(ctx, "kits"); c.Name != "Team kits" {
		t.Errorf("an edited category was overwritten: %+v", c)
	}
	if all, _ := st.Shop.Categories(ctx); len(all) != 2 {
		t.Errorf("categories after a re-run = %d", len(all))
	}
}
