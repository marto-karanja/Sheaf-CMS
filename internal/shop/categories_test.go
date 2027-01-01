package shop

import (
	"context"
	"errors"
	"testing"
)

func titled(t *testing.T, f *fixture, slug, title, excerpt, status string, p Product) int64 {
	t.Helper()
	id := f.entry(slug, status)
	if _, err := f.svc.db.W.Exec(`UPDATE entries SET title = ?, excerpt = ? WHERE id = ?`, title, excerpt, id); err != nil {
		t.Fatal(err)
	}
	p.EntryID, p.Available = id, true
	if err := f.svc.SetProduct(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	return id
}

func slugs(items []CatalogueItem) []string {
	var out []string
	for _, it := range items {
		out = append(out, it.Slug)
	}
	return out
}

func equal(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestCategoriesTreeAndRules(t *testing.T) {
	f := newFixture(t)
	f.config()
	ctx := context.Background()
	s := f.svc

	kit, err := s.SaveCategory(ctx, Category{Name: "Kit"})
	if err != nil {
		t.Fatal(err)
	}
	shirts, err := s.SaveCategory(ctx, Category{Name: "Shirts", ParentID: kit})
	if err != nil {
		t.Fatal(err)
	}
	away, err := s.SaveCategory(ctx, Category{Name: "Away Shirts", ParentID: shirts})
	if err != nil {
		t.Fatal(err)
	}
	// Three levels is the limit; a fourth is refused.
	if _, err := s.SaveCategory(ctx, Category{Name: "Retro", ParentID: away}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("fourth level = %v", err)
	}
	// A category cannot move under itself or its own child, or push its subtree too deep.
	if _, err := s.SaveCategory(ctx, Category{ID: kit, Name: "Kit", ParentID: away}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("move under own descendant = %v", err)
	}
	if _, err := s.SaveCategory(ctx, Category{ID: kit, Name: "Kit", ParentID: kit}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("own parent = %v", err)
	}
	other, _ := s.SaveCategory(ctx, Category{Name: "Gifts"})
	if _, err := s.SaveCategory(ctx, Category{ID: kit, Name: "Kit", ParentID: other}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("moving a 3-level tree under another category = %v", err)
	}
	// Duplicate slugs, blank names, unknown parents.
	if _, err := s.SaveCategory(ctx, Category{Name: "Other", Slug: "kit"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("duplicate slug = %v", err)
	}
	if _, err := s.SaveCategory(ctx, Category{Name: "  "}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("blank name = %v", err)
	}
	if _, err := s.SaveCategory(ctx, Category{Name: "Ghost", ParentID: 9999}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("unknown parent = %v", err)
	}
	if _, err := s.SaveCategory(ctx, Category{ID: 9999, Name: "Nope"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown id = %v", err)
	}

	tree := CategoryTree(mustCats(t, s))
	var got []string
	for _, n := range tree {
		got = append(got, n.Slug)
	}
	if !equal(got, []string{"gifts", "kit", "shirts", "away-shirts"}) {
		t.Fatalf("tree order = %v", got)
	}
	if tree[3].Depth != 2 {
		t.Fatalf("depth = %d", tree[3].Depth)
	}

	// Deleting the middle category moves its child up one level.
	if err := s.DeleteCategory(ctx, shirts); err != nil {
		t.Fatal(err)
	}
	c, err := s.CategoryBySlug(ctx, "away-shirts")
	if err != nil || c.ParentID != kit {
		t.Fatalf("child after delete = %+v, %v", c, err)
	}
	if err := s.DeleteCategory(ctx, shirts); !errors.Is(err, ErrNotFound) {
		t.Fatalf("delete twice = %v", err)
	}
}

func mustCats(t *testing.T, s *Service) []Category {
	t.Helper()
	c, err := s.Categories(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestProductCategoriesAndFilter(t *testing.T) {
	f := newFixture(t)
	f.config()
	ctx := context.Background()
	s := f.svc
	kit, _ := s.SaveCategory(ctx, Category{Name: "Kit"})
	shirts, _ := s.SaveCategory(ctx, Category{Name: "Shirts", ParentID: kit})

	home := titled(t, f, "home-shirt", "Home Shirt", "Red and white", "published", Product{Price: 5000})
	away := titled(t, f, "away-shirt", "Away Shirt", "Blue", "published", Product{Price: 4000})
	scarf := titled(t, f, "scarf", "Club Scarf", "Warm wool", "published", Product{Price: 1500})
	draft := titled(t, f, "draft-shirt", "Draft Shirt", "", "draft", Product{Price: 100})

	for id, refs := range map[int64][]string{home: {"shirts"}, away: {"Shirts", "Limited Edition"}, scarf: {"Kit"}, draft: {"Shirts"}} {
		if err := s.SetProductCategories(ctx, id, refs); err != nil {
			t.Fatal(err)
		}
	}
	// "Limited Edition" was created on the fly at the top level; "shirts" matched by slug.
	if c, err := s.CategoryBySlug(ctx, "limited-edition"); err != nil || c.ParentID != 0 || c.Count != 1 {
		t.Fatalf("auto-created category = %+v, %v", c, err)
	}
	// Counts roll up and leave out drafts: Shirts holds 2 published, Kit holds those 2 plus the scarf.
	if c, _ := s.CategoryBySlug(ctx, "shirts"); c.Count != 2 {
		t.Fatalf("shirts count = %d", c.Count)
	}
	if c, _ := s.CategoryBySlug(ctx, "kit"); c.Count != 3 {
		t.Fatalf("kit count = %d", c.Count)
	}
	cats, _ := s.ProductCategories(ctx, away)
	if len(cats) != 2 || cats[0].Slug != "shirts" {
		t.Fatalf("primary category first: %+v", cats)
	}

	items, total, err := s.FindProducts(ctx, ProductQuery{Category: kit, Sort: SortName})
	if err != nil || total != 3 || !equal(slugs(items), []string{"away-shirt", "scarf", "home-shirt"}) {
		t.Fatalf("kit products = %v total %d err %v", slugs(items), total, err)
	}
	items, total, _ = s.FindProducts(ctx, ProductQuery{Category: shirts})
	if total != 2 || len(items) != 2 {
		t.Fatalf("shirts products = %v total %d", slugs(items), total)
	}
	// The admin sees the draft too.
	if _, total, _ = s.FindProducts(ctx, ProductQuery{Category: shirts, AnyStatus: true}); total != 3 {
		t.Fatalf("admin total = %d", total)
	}

	// Replacing, clearing, unknown and over-long input.
	if err := s.SetProductCategories(ctx, away, nil); err != nil {
		t.Fatal(err)
	}
	if cats, _ = s.ProductCategories(ctx, away); len(cats) != 0 {
		t.Fatalf("cleared = %+v", cats)
	}
	if err := s.SetProductCategories(ctx, 9999, []string{"x"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("not a product = %v", err)
	}
	many := []string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j", "k"}
	if err := s.SetProductCategories(ctx, away, many); !errors.Is(err, ErrInvalid) {
		t.Fatalf("eleven categories = %v", err)
	}
	// Deleting a category drops it from its products without touching them.
	lim, _ := s.CategoryBySlug(ctx, "limited-edition")
	s.DeleteCategory(ctx, lim.ID)
	if _, total, _ = s.FindProducts(ctx, ProductQuery{}); total != 3 {
		t.Fatalf("products after category delete = %d", total)
	}
}

func TestProductSearchAndSort(t *testing.T) {
	f := newFixture(t)
	f.config()
	ctx := context.Background()
	s := f.svc
	home := titled(t, f, "home-shirt", "Home Shirt", "Red and white stripes", "published", Product{Price: 5000, SKU: "HS-01"})
	away := titled(t, f, "away-shirt", "Away Shirt", "Blue", "published", Product{Price: 4000,
		Variants: []Variant{{Name: "Small", SKU: "AS-S", Available: true}, {Name: "Large", SKU: "AS-L", Price: 3000, Available: true}}})
	scarf := titled(t, f, "scarf", "Club Scarf", "Warm wool, shirt-free", "published", Product{Price: 1500})
	titled(t, f, "hidden", "Hidden Shirt", "", "draft", Product{Price: 1})
	s.SetProductCategories(ctx, scarf, []string{"Accessories"})
	_, _ = home, away

	find := func(q, sort string) []string {
		t.Helper()
		items, _, err := s.FindProducts(ctx, ProductQuery{Search: q, Sort: sort})
		if err != nil {
			t.Fatalf("search %q: %v", q, err)
		}
		return slugs(items)
	}
	// Title beats a match elsewhere: "shirt" is in the scarf's summary, but titles come first.
	if got := find("shirt", ""); len(got) != 3 || got[2] != "scarf" {
		t.Fatalf("search shirt = %v", got)
	}
	if got := find("SHIRT STRIPES", ""); !equal(got, []string{"home-shirt"}) {
		t.Fatalf("all words must match (any case): %v", got)
	}
	if got := find("as-l", ""); !equal(got, []string{"away-shirt"}) {
		t.Fatalf("variant SKU: %v", got)
	}
	if got := find("large", ""); !equal(got, []string{"away-shirt"}) {
		t.Fatalf("variant name: %v", got)
	}
	if got := find("hs-01", ""); !equal(got, []string{"home-shirt"}) {
		t.Fatalf("SKU: %v", got)
	}
	if got := find("accessories", ""); !equal(got, []string{"scarf"}) {
		t.Fatalf("category name: %v", got)
	}
	if got := find("nothing here", ""); len(got) != 0 {
		t.Fatalf("no match: %v", got)
	}
	// Wildcards in the search are plain characters.
	for _, q := range []string{"%", "_", `\`, "100%"} {
		if got := find(q, ""); len(got) != 0 {
			t.Fatalf("search %q matched %v", q, got)
		}
	}
	// A blank search lists everything published.
	if got := find("   ", ""); len(got) != 3 {
		t.Fatalf("blank search = %v", got)
	}

	// Price sorts use the lowest price a customer can pay: away-shirt's Large is 3000.
	if got := find("", SortPriceAsc); !equal(got, []string{"scarf", "away-shirt", "home-shirt"}) {
		t.Fatalf("price asc = %v", got)
	}
	if got := find("", SortPriceDesc); !equal(got, []string{"home-shirt", "away-shirt", "scarf"}) {
		t.Fatalf("price desc = %v", got)
	}
	if got := find("", SortName); !equal(got, []string{"away-shirt", "scarf", "home-shirt"}) {
		t.Fatalf("name = %v", got)
	}
	// Paging reports the full total.
	items, total, _ := s.FindProducts(ctx, ProductQuery{Sort: SortName, Limit: 2, Offset: 2})
	if total != 3 || len(items) != 1 {
		t.Fatalf("page 2 = %v of %d", slugs(items), total)
	}
	if ValidSort("random") || !ValidSort("") || !ValidSort(SortName) {
		t.Fatal("ValidSort")
	}
}
