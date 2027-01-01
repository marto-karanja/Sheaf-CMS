package wpimport

import (
	"context"
	"errors"
	"fmt"
	"html"
	"math"
	"regexp"
	"strings"

	"github.com/marto-karanja/sheaf-cms/internal/content"
	"github.com/marto-karanja/sheaf-cms/internal/shop"
	"github.com/marto-karanja/sheaf-cms/internal/site"
)

// WooCommerce import. A WooCommerce product is a post of type "product"; it
// becomes an ordinary page (so it keeps its text, pictures, SEO and URL
// redirect) plus a shop product row for the price, stock and variants. Orders,
// customers and reviews are never imported.

// prepareShop decides whether products can be sold: it needs a shop service
// and a shop currency that matches WooCommerce's.
func (im *importer) prepareShop(ctx context.Context) error {
	if len(im.b.Products) == 0 {
		return nil
	}
	for i := range im.b.Products {
		im.woo[im.b.Products[i].ID] = &im.b.Products[i]
	}
	im.rep.Products = map[string]int{}
	if im.opt.Shop == nil {
		im.note("WooCommerce products were imported as plain pages: no shop was available to hold prices and stock")
		return nil
	}
	cur := ""
	if im.b.Shop != nil {
		cur = strings.ToUpper(strings.TrimSpace(im.b.Shop.Currency))
	}
	if cur == "" {
		im.rep.Errors = append(im.rep.Errors, "WooCommerce currency unknown: products were imported as plain pages")
		return nil
	}
	cfg, err := im.opt.Shop.Config(ctx)
	if err != nil {
		return err
	}
	switch {
	case cfg.Currency == "":
		if !im.opt.DryRun {
			if err := im.opt.Shop.SaveConfig(ctx, shop.Config{Currency: cur}); err != nil {
				return err
			}
		}
		im.note("shop currency set to " + cur + " from WooCommerce; add shipping rates and tax in Shop settings, then run: sheaf shop enable SITE")
	case strings.EqualFold(cfg.Currency, cur):
		im.note("shop currency " + cur + " matches WooCommerce; products were not turned on until you run: sheaf shop enable SITE")
	default:
		im.rep.Errors = append(im.rep.Errors, fmt.Sprintf("shop currency is %s but WooCommerce uses %s: products were imported as plain pages", cfg.Currency, cur))
		return nil
	}
	im.shopCur = cur
	return nil
}

func (im *importer) note(s string) { im.rep.Notes = append(im.rep.Notes, s) }

// wooPageTarget says where an old WooCommerce page goes now. ok is false for
// pages that are not WooCommerce's own.
func (im *importer) wooPageTarget(p Post) (target string, ok bool) {
	if im.b.Shop == nil || p.Type != "page" {
		return "", false
	}
	pg := im.b.Shop.Pages
	switch p.ID {
	case pg.Shop:
		if pg.Shop != 0 {
			if isShopPage(p) || blankPage(p.Content) {
				return "/shop/", true
			}
			im.note("the WooCommerce shop page has its own text: it is imported as a page, but /shop/ shows the product list once the shop is enabled; move the text elsewhere if you need it")
		}
	case pg.Cart:
		if pg.Cart != 0 {
			return "/cart/", true
		}
	case pg.Checkout:
		if pg.Checkout != 0 {
			return "/checkout/", true
		}
	case pg.MyAccount:
		if pg.MyAccount != 0 {
			return "/", true // no customer accounts
		}
	}
	return "", false
}

// uncategorized is WooCommerce's built-in default category: not worth a menu entry.
const wooDefaultCategory = "uncategorized"

// importCategoryTree creates the shop categories that product categories map to,
// parents first. A category that already exists (same address) is left as it
// is, so changes made in sheaf survive a re-run.
func (im *importer) importCategoryTree(ctx context.Context) error {
	im.catSlug = map[int64]string{}
	if len(im.b.Products) == 0 || im.shopCur == "" || im.opt.Shop == nil || len(im.b.ProductTerms) == 0 {
		return nil
	}
	byID := map[int64]WooTerm{}
	for _, t := range im.b.ProductTerms {
		if content.Slugify(t.Slug) != wooDefaultCategory {
			byID[t.ID] = t
		}
	}
	existing := map[string]shop.Category{}
	if !im.opt.DryRun {
		all, err := im.opt.Shop.Categories(ctx)
		if err != nil {
			return err
		}
		for _, c := range all {
			existing[c.Slug] = c
		}
	}
	made := 0
	done := map[int64]bool{}
	for pass := 0; pass < 8 && len(done) < len(byID); pass++ {
		for _, t := range im.b.ProductTerms {
			if _, ok := byID[t.ID]; !ok || done[t.ID] {
				continue
			}
			if _, parentKnown := byID[t.Parent]; t.Parent != 0 && parentKnown && !done[t.Parent] {
				continue // its parent comes first
			}
			done[t.ID] = true
			slug := content.Slugify(t.Slug)
			if slug == "" {
				slug = content.Slugify(t.Name)
			}
			im.catSlug[t.ID] = slug
			if _, ok := existing[slug]; ok || im.opt.DryRun {
				continue
			}
			c := shop.Category{Slug: slug, Name: html.UnescapeString(t.Name)}
			if p, ok := existing[im.catSlug[t.Parent]]; ok && t.Parent != 0 {
				c.ParentID = p.ID
			}
			id, err := im.opt.Shop.SaveCategory(ctx, c)
			if err != nil && c.ParentID != 0 && errors.Is(err, shop.ErrInvalid) {
				// Nested deeper than the shop allows: keep it, one level up.
				c.ParentID = 0
				id, err = im.opt.Shop.SaveCategory(ctx, c)
				im.note(fmt.Sprintf("product category %q is nested deeper than three levels: made top-level", c.Name))
			}
			if err != nil {
				im.rep.Errors = append(im.rep.Errors, fmt.Sprintf("product category %q: %v", t.Name, err))
				delete(im.catSlug, t.ID)
				continue
			}
			c.ID = id
			existing[slug] = c
			made++
		}
	}
	if made > 0 {
		im.rep.Products["categories created"] += made
	}
	return nil
}

// productCategoryNames lists the categories a product goes in.
func (im *importer) productCategoryNames(wp *WooProduct) []string {
	var out []string
	for _, n := range wp.Categories {
		n = strings.TrimSpace(html.UnescapeString(n))
		if n != "" && content.Slugify(n) != wooDefaultCategory {
			out = append(out, n)
		}
	}
	return out
}

// importProductTerms sends old product category pages to the matching shop
// category, or to the shop when that category has no products.
func (im *importer) importProductTerms(ctx context.Context) error {
	if len(im.b.Products) == 0 {
		return nil
	}
	for _, t := range im.b.ProductTerms {
		old := im.path(t.Link)
		if old == "" || old == "/shop/" {
			continue
		}
		target := "/shop/"
		if slug := im.catSlug[t.ID]; slug != "" && !im.opt.DryRun && im.opt.Shop != nil {
			if c, err := im.opt.Shop.CategoryBySlug(ctx, slug); err == nil && c.Count > 0 {
				target = "/shop/category/" + slug + "/"
			}
		}
		if err := im.redirect(ctx, old, target); err != nil {
			return err
		}
	}
	return nil
}

// minor converts a WooCommerce price string to minor units.
func (im *importer) minor(s string) (int64, error) {
	s = strings.TrimSpace(s)
	if strings.Contains(s, ".") {
		s = strings.TrimRight(strings.TrimRight(s, "0"), ".")
	}
	return shop.ParseDecimal(s, im.shopCur)
}

// qty turns a WooCommerce stock level into a count (never negative).
func qty(q *float64) int {
	if q == nil || *q < 0 {
		return 0
	}
	return int(math.Floor(*q))
}

// buildProduct converts WooCommerce commerce data. A nil product means the
// post stays a plain page; why says so in the report.
func (im *importer) buildProduct(wp *WooProduct) (pr *shop.Product, notes []string, why string) {
	if im.shopCur == "" {
		return nil, nil, ""
	}
	switch wp.Type {
	case "simple", "variable":
	case "external":
		return nil, nil, "external product (sold elsewhere" + func() string {
			if wp.ProductURL != "" {
				return ": " + wp.ProductURL
			}
			return ""
		}() + "): kept as a page, not sold here"
	default:
		return nil, nil, wp.Type + " product type is not supported: kept as a page, not sold here"
	}
	pr = &shop.Product{SKU: wp.SKU, Available: wp.StockStatus != "outofstock"}
	if wp.Virtual || wp.Downloadable {
		notes = append(notes, "virtual or downloadable product: the shop ships physical goods only")
	}
	for _, id := range wp.GalleryIDs {
		if a, ok := im.media[id]; ok {
			if p := firstNonEmpty(im.path(a.URL), a.URL); p != "" {
				pr.Gallery = append(pr.Gallery, p)
			}
		}
	}
	if wp.ManageStock {
		if wp.Backorders == "yes" || wp.Backorders == "notify" {
			notes = append(notes, "backorders allowed: stock is not limited")
		} else {
			pr.TrackStock, pr.Stock = true, qty(wp.StockQuantity)
		}
	}
	var err error
	price, err1 := im.minor(firstNonEmpty(wp.Price, wp.RegularPrice))
	regular, err2 := im.minor(wp.RegularPrice)
	if err = errors.Join(err1, err2); err != nil {
		return nil, nil, "bad price: " + err.Error()
	}
	pr.Price = price
	if regular > price && price > 0 {
		pr.ComparePrice = regular
	}

	if wp.Type == "variable" {
		seen := map[string]bool{}
		for _, v := range wp.Variations {
			if v.Status != "publish" {
				continue // disabled in WooCommerce
			}
			var parts []string
			for _, a := range v.Attributes {
				if a.Value != "" {
					parts = append(parts, a.Value)
				}
			}
			name := strings.Join(parts, " / ")
			if name == "" {
				name = firstNonEmpty(v.SKU, fmt.Sprintf("Option %d", v.ID))
			}
			for seen[strings.ToLower(name)] {
				name += fmt.Sprintf(" (%d)", v.ID)
			}
			seen[strings.ToLower(name)] = true
			vp, e1 := im.minor(firstNonEmpty(v.Price, v.RegularPrice))
			if e1 != nil {
				return nil, nil, fmt.Sprintf("variation %q has a bad price: %v", name, e1)
			}
			variant := shop.Variant{Name: name, SKU: v.SKU, Price: vp, Available: v.StockStatus != "outofstock" && vp > 0}
			if vp == 0 {
				notes = append(notes, fmt.Sprintf("variation %q has no price and is not for sale", name))
			}
			managed, shared := false, false
			switch m := v.ManageStock.(type) {
			case bool:
				managed = m
			case string:
				shared = m == "parent" && wp.ManageStock
				managed = shared
			}
			if managed {
				bo := v.Backorders
				if shared {
					bo = wp.Backorders
				}
				if bo != "yes" && bo != "notify" {
					variant.TrackStock, variant.Stock = true, qty(v.StockQuantity)
					if shared {
						variant.Stock = qty(wp.StockQuantity)
					}
				}
			}
			pr.Variants = append(pr.Variants, variant)
		}
		if len(pr.Variants) == 0 {
			return nil, nil, "no enabled variations: kept as a page, not sold here"
		}
		pr.TrackStock, pr.Stock = false, 0 // stock lives on the variants
		low := int64(0)
		for _, v := range pr.Variants {
			if v.Price > 0 && v.Available && (low == 0 || v.Price < low) {
				low = v.Price
			}
		}
		if low == 0 {
			for _, v := range pr.Variants {
				if v.Price > 0 && (low == 0 || v.Price < low) {
					low = v.Price
				}
			}
		}
		pr.Price = low
		for _, v := range wp.Variations {
			if m, ok := v.ManageStock.(string); ok && m == "parent" && wp.ManageStock {
				notes = append(notes, "stock was shared across variations: each variation now counts the full amount separately; adjust it")
				break
			}
		}
	}
	if err := pr.Validate(); err != nil {
		return nil, nil, "not sellable: " + err.Error()
	}
	return pr, notes, ""
}

func ensureMap(m map[string]int) map[string]int {
	if m == nil {
		return map[string]int{}
	}
	return m
}

// countProduct records a product's outcome in a dry run.
func (im *importer) countProduct(pr *shop.Product, wp *WooProduct) {
	if wp == nil {
		return
	}
	im.rep.Products = ensureMap(im.rep.Products)
	if pr == nil {
		im.rep.Products["page only"]++
		return
	}
	im.rep.Products["for sale"]++
	im.rep.Variants += len(pr.Variants)
}

// applyProduct stores a product's price, stock and variants. A product whose
// WooCommerce data did not change is left alone, so edits made in sheaf after
// the import survive a re-run.
func (im *importer) applyProduct(ctx context.Context, res *site.ImportResult, pr *shop.Product, wp *WooProduct) error {
	if wp == nil {
		return nil
	}
	im.rep.Products = ensureMap(im.rep.Products)
	if pr == nil {
		im.rep.Products["page only"]++
		return nil
	}
	if res.Action == "unchanged" {
		im.rep.Products["unchanged"]++
		return nil
	}
	pr.EntryID = res.ID
	if err := im.opt.Shop.SetProduct(ctx, *pr); err != nil {
		im.rep.Errors = append(im.rep.Errors, fmt.Sprintf("product %d: %v", wp.ID, err))
		im.rep.Products["failed"]++
		return nil
	}
	im.rep.Products["for sale"]++
	im.rep.Variants += len(pr.Variants)
	if names := im.productCategoryNames(wp); len(names) > 0 {
		if err := im.opt.Shop.SetProductCategories(ctx, res.ID, names); err != nil {
			im.rep.Errors = append(im.rep.Errors, fmt.Sprintf("product %d categories: %v", wp.ID, err))
		}
	}
	return nil
}

var (
	blankComments = regexp.MustCompile(`(?s)<!--.*?-->`)
	blankTags     = regexp.MustCompile(`<[^>]*>`)
)

// blankPage reports whether page content has no visible text.
func blankPage(s string) bool {
	s = blankTags.ReplaceAllString(blankComments.ReplaceAllString(s, ""), "")
	return strings.TrimSpace(strings.ReplaceAll(s, "&nbsp;", " ")) == ""
}
