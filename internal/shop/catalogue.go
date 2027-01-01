package shop

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"

	"github.com/marto-karanja/sheaf-cms/internal/db"
)

// ErrOutOfStock means there is not enough of a product left.
var ErrOutOfStock = errors.New("shop: not enough stock")

// Variant is one option of a product, such as a size.
type Variant struct {
	ID           int64  `json:"id,omitempty"`
	Name         string `json:"name"`
	SKU          string `json:"sku,omitempty"`
	Price        int64  `json:"price,omitempty"` // 0: the product's price
	Available    bool   `json:"available"`
	TrackStock   bool   `json:"track_stock,omitempty"`
	Stock        int    `json:"stock,omitempty"`
	SupplierURL  string `json:"supplier_url,omitempty"`
	SupplierCost int64  `json:"supplier_cost,omitempty"`
}

// Product is what is sold for one page entry.
type Product struct {
	EntryID      int64     `json:"entry_id"`
	SKU          string    `json:"sku,omitempty"`
	Price        int64     `json:"price"`
	ComparePrice int64     `json:"compare_price,omitempty"`
	Available    bool      `json:"available"`
	TrackStock   bool      `json:"track_stock,omitempty"`
	Stock        int       `json:"stock,omitempty"`
	SupplierURL  string    `json:"supplier_url,omitempty"`
	SupplierCost int64     `json:"supplier_cost,omitempty"`
	Gallery      []string  `json:"gallery,omitempty"`
	Variants     []Variant `json:"variants,omitempty"`
}

// UnitPrice is what one unit of a variant (0: the product itself) costs.
func (p *Product) UnitPrice(v *Variant) int64 {
	if v != nil && v.Price > 0 {
		return v.Price
	}
	return p.Price
}

// FromPrice is the lowest price a customer can pay for the product.
func (p *Product) FromPrice() int64 {
	low := p.Price
	for i := range p.Variants {
		if v := &p.Variants[i]; v.Available {
			if price := p.UnitPrice(v); i == 0 || price < low {
				low = price
			}
		}
	}
	return low
}

// Variant finds a variant by id.
func (p *Product) Variant(id int64) *Variant {
	for i := range p.Variants {
		if p.Variants[i].ID == id {
			return &p.Variants[i]
		}
	}
	return nil
}

// InStock reports whether anything can be bought.
func (p *Product) InStock() bool {
	if !p.Available {
		return false
	}
	if len(p.Variants) == 0 {
		return !p.TrackStock || p.Stock > 0
	}
	for _, v := range p.Variants {
		if v.Available && (!v.TrackStock || v.Stock > 0) {
			return true
		}
	}
	return false
}

// Validate checks a product; EntryID may be left zero.
func (p *Product) Validate() error {
	cp := *p
	if cp.EntryID == 0 {
		cp.EntryID = 1
	}
	return cp.validate()
}

func validUnitURL(u string) bool {
	return u == "" || strings.HasPrefix(u, "https://") || strings.HasPrefix(u, "http://")
}

func validImage(u string) bool {
	return strings.HasPrefix(u, "/") && !strings.HasPrefix(u, "//") || strings.HasPrefix(u, "https://")
}

func (p *Product) validate() error {
	switch {
	case p.EntryID <= 0:
		return invalid("a product needs an entry")
	case p.Price < 0 || p.Price > maxAmount || p.ComparePrice < 0 || p.ComparePrice > maxAmount || p.SupplierCost < 0:
		return invalid("prices must be zero or more")
	case p.Stock < 0 || len(p.SKU) > 100 || !validUnitURL(p.SupplierURL):
		return invalid("bad stock, SKU or supplier link")
	case len(p.Gallery) > 20 || len(p.Variants) > 100:
		return invalid("too many pictures or variants")
	}
	for _, g := range p.Gallery {
		if !validImage(g) {
			return invalid("picture %q must be a path on this site or an https link", g)
		}
	}
	seen := map[string]bool{}
	for i := range p.Variants {
		v := &p.Variants[i]
		v.Name = strings.TrimSpace(v.Name)
		switch {
		case v.Name == "" || len(v.Name) > 80:
			return invalid("every variant needs a name of up to 80 characters")
		case seen[strings.ToLower(v.Name)]:
			return invalid("two variants are called %q", v.Name)
		case v.Price < 0 || v.Price > maxAmount || v.Stock < 0 || v.SupplierCost < 0 || !validUnitURL(v.SupplierURL):
			return invalid("variant %q has a bad price, stock or link", v.Name)
		}
		seen[strings.ToLower(v.Name)] = true
	}
	if p.Price == 0 {
		for _, v := range p.Variants {
			if v.Price == 0 {
				return invalid("set a price on the product or on every variant")
			}
		}
		if len(p.Variants) == 0 {
			return invalid("a product needs a price")
		}
	}
	return nil
}

// SetProduct makes an entry a product, or updates it. Variants are matched by
// name, so ids (and stock history on orders) survive an edit.
func (s *Service) SetProduct(ctx context.Context, p Product) error {
	if err := p.validate(); err != nil {
		return err
	}
	gallery, _ := json.Marshal(append([]string{}, p.Gallery...))
	now := db.FormatTime(s.now())
	return s.write(ctx, func(tx *sql.Tx) error {
		var one int
		if err := tx.QueryRowContext(ctx, `SELECT 1 FROM entries WHERE id = ? AND type IN ('page','landing')`, p.EntryID).Scan(&one); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return invalid("entry %d does not exist or is not a page", p.EntryID)
			}
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO shop_products (entry_id, sku, price, compare_price, available, track_stock, stock, supplier_url, supplier_cost, gallery_json, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(entry_id) DO UPDATE SET sku = excluded.sku, price = excluded.price, compare_price = excluded.compare_price,
			available = excluded.available, track_stock = excluded.track_stock, stock = excluded.stock, supplier_url = excluded.supplier_url,
			supplier_cost = excluded.supplier_cost, gallery_json = excluded.gallery_json, updated_at = excluded.updated_at`,
			p.EntryID, p.SKU, p.Price, p.ComparePrice, p.Available, p.TrackStock, p.Stock, p.SupplierURL, p.SupplierCost, string(gallery), now); err != nil {
			return err
		}
		keep := []any{p.EntryID}
		marks := ""
		for i, v := range p.Variants {
			if _, err := tx.ExecContext(ctx, `INSERT INTO shop_variants (entry_id, position, name, sku, price, available, track_stock, stock, supplier_url, supplier_cost)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
				ON CONFLICT(entry_id, name) DO UPDATE SET position = excluded.position, sku = excluded.sku, price = excluded.price,
				available = excluded.available, track_stock = excluded.track_stock, stock = excluded.stock,
				supplier_url = excluded.supplier_url, supplier_cost = excluded.supplier_cost`,
				p.EntryID, i, v.Name, v.SKU, v.Price, v.Available, v.TrackStock, v.Stock, v.SupplierURL, v.SupplierCost); err != nil {
				return err
			}
			keep = append(keep, v.Name)
			marks += ",?"
		}
		del := `DELETE FROM shop_variants WHERE entry_id = ?`
		if marks != "" {
			del += ` AND name NOT IN (` + marks[1:] + `)`
		}
		if _, err := tx.ExecContext(ctx, del, keep...); err != nil {
			return err
		}
		return bumpRev(ctx, tx)
	})
}

// RemoveProduct stops selling an entry. The page stays.
func (s *Service) RemoveProduct(ctx context.Context, entryID int64) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `DELETE FROM shop_products WHERE entry_id = ?`, entryID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrNotFound
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM shop_variants WHERE entry_id = ?`, entryID); err != nil {
			return err
		}
		return bumpRev(ctx, tx)
	})
}

const productCols = `entry_id, sku, price, compare_price, available, track_stock, stock, supplier_url, supplier_cost, gallery_json`

func scanProduct(r scanner) (*Product, error) {
	var p Product
	var gallery string
	if err := r.Scan(&p.EntryID, &p.SKU, &p.Price, &p.ComparePrice, &p.Available, &p.TrackStock, &p.Stock, &p.SupplierURL, &p.SupplierCost, &gallery); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	_ = json.Unmarshal([]byte(gallery), &p.Gallery)
	return &p, nil
}

func loadVariants(ctx context.Context, q queryer, entryID int64) ([]Variant, error) {
	rows, err := q.QueryContext(ctx, `SELECT id, name, sku, price, available, track_stock, stock, supplier_url, supplier_cost
		FROM shop_variants WHERE entry_id = ? ORDER BY position, id`, entryID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Variant
	for rows.Next() {
		var v Variant
		if err := rows.Scan(&v.ID, &v.Name, &v.SKU, &v.Price, &v.Available, &v.TrackStock, &v.Stock, &v.SupplierURL, &v.SupplierCost); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// GetProduct returns the product for an entry, or ErrNotFound when the entry
// is not for sale.
func (s *Service) GetProduct(ctx context.Context, entryID int64) (*Product, error) {
	p, err := scanProduct(s.db.R.QueryRowContext(ctx, `SELECT `+productCols+` FROM shop_products WHERE entry_id = ?`, entryID))
	if err != nil {
		return nil, err
	}
	p.Variants, err = loadVariants(ctx, s.db.R, entryID)
	return p, err
}

// CatalogueItem is a product with the entry fields a shop listing needs.
type CatalogueItem struct {
	Product
	Slug          string
	Title         string
	Excerpt       string
	FeaturedImage string
	Status        string // the page status; ListProducts only returns published pages
}

// ListProducts returns published products, newest first. Unavailable ones are
// included (the page still exists) and shown as sold out.
func (s *Service) ListProducts(ctx context.Context, limit, offset int) ([]CatalogueItem, int, error) {
	return s.FindProducts(ctx, ProductQuery{Limit: limit, Offset: offset})
}

// ListAllProducts is ListProducts for the admin: product pages in any status.
func (s *Service) ListAllProducts(ctx context.Context, limit, offset int) ([]CatalogueItem, int, error) {
	return s.FindProducts(ctx, ProductQuery{Limit: limit, Offset: offset, AnyStatus: true})
}

// Sort orders for ProductQuery.
const (
	SortNewest    = "newest"
	SortPriceAsc  = "price-asc"
	SortPriceDesc = "price-desc"
	SortName      = "name"
)

// ValidSort reports whether s names a sort order (blank means the default).
func ValidSort(s string) bool {
	switch s {
	case "", SortNewest, SortPriceAsc, SortPriceDesc, SortName:
		return true
	}
	return false
}

// ProductQuery filters the catalogue.
type ProductQuery struct {
	Category  int64  // a category id: its products and those of its subcategories
	Search    string // words that must all appear in the title, summary, SKU, variant or category names
	Sort      string // one of the Sort constants; blank is newest first
	AnyStatus bool   // include unpublished product pages (the admin)
	Limit     int
	Offset    int
}

// likeEscape makes text safe inside a LIKE pattern that uses ESCAPE '\'.
func likeEscape(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

// searchWords splits a search into at most six lower-case words.
func searchWords(q string) []string {
	var out []string
	for _, w := range strings.Fields(strings.ToLower(q)) {
		if r := []rune(w); len(r) > 40 {
			w = string(r[:40])
		}
		out = append(out, w)
		if len(out) == 6 {
			break
		}
	}
	return out
}

// FindProducts returns one page of products and the total that match.
func (s *Service) FindProducts(ctx context.Context, pq ProductQuery) ([]CatalogueItem, int, error) {
	var where []string
	var args []any
	if !pq.AnyStatus {
		where = append(where, "e.status = 'published'")
	}
	if pq.Category != 0 {
		all, err := s.Categories(ctx)
		if err != nil {
			return nil, 0, err
		}
		ids := descendants(all, pq.Category)
		ph := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
		where = append(where, "p.entry_id IN (SELECT entry_id FROM entry_terms WHERE term_id IN ("+ph+"))")
		for _, id := range ids {
			args = append(args, id)
		}
	}
	words := searchWords(pq.Search)
	for _, w := range words {
		pat := "%" + likeEscape(w) + "%"
		where = append(where, `(e.title LIKE ? ESCAPE '\' OR e.excerpt LIKE ? ESCAPE '\' OR p.sku LIKE ? ESCAPE '\'
			OR EXISTS (SELECT 1 FROM shop_variants v WHERE v.entry_id = p.entry_id AND (v.name LIKE ? ESCAPE '\' OR v.sku LIKE ? ESCAPE '\'))
			OR EXISTS (SELECT 1 FROM entry_terms et JOIN terms t ON t.id = et.term_id AND t.taxonomy = '`+CatTaxonomy+`'
				WHERE et.entry_id = p.entry_id AND t.name LIKE ? ESCAPE '\'))`)
		args = append(args, pat, pat, pat, pat, pat, pat)
	}
	clause := ""
	if len(where) > 0 {
		clause = " WHERE " + strings.Join(where, " AND ")
	}
	var total int
	if err := s.db.R.QueryRowContext(ctx, `SELECT COUNT(*) FROM shop_products p JOIN entries e ON e.id = p.entry_id`+clause, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	const lowest = `COALESCE((SELECT MIN(CASE WHEN v.price > 0 THEN v.price ELSE p.price END) FROM shop_variants v WHERE v.entry_id = p.entry_id AND v.available = 1), p.price)`
	order := "COALESCE(e.published_at, e.created_at) DESC, e.id DESC"
	switch pq.Sort {
	case SortPriceAsc:
		order = lowest + " ASC, e.id DESC"
	case SortPriceDesc:
		order = lowest + " DESC, e.id DESC"
	case SortName:
		order = "e.title COLLATE NOCASE ASC, e.id DESC"
	}
	orderArgs := []any{}
	if len(words) > 0 && pq.Sort == "" {
		// Best matches first: the whole phrase in the title, then the rest.
		order = "CASE WHEN e.title LIKE ? ESCAPE '\\' THEN 0 ELSE 1 END, " + order
		orderArgs = append(orderArgs, "%"+likeEscape(strings.ToLower(strings.Join(words, " ")))+"%")
	}
	limit := pq.Limit
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	offset := pq.Offset
	if offset < 0 {
		offset = 0
	}
	qargs := append(append(append([]any{}, args...), orderArgs...), limit, offset)
	rows, err := s.db.R.QueryContext(ctx, `SELECT p.entry_id, p.sku, p.price, p.compare_price, p.available, p.track_stock, p.stock, p.supplier_url, p.supplier_cost, p.gallery_json,
		e.slug, e.title, e.excerpt, e.featured_image, e.status
		FROM shop_products p JOIN entries e ON e.id = p.entry_id`+clause+`
		ORDER BY `+order+` LIMIT ? OFFSET ?`, qargs...)
	if err != nil {
		return nil, 0, err
	}
	var out []CatalogueItem
	for rows.Next() {
		var it CatalogueItem
		var gallery string
		if err := rows.Scan(&it.EntryID, &it.SKU, &it.Price, &it.ComparePrice, &it.Available, &it.TrackStock, &it.Stock, &it.SupplierURL, &it.SupplierCost, &gallery,
			&it.Slug, &it.Title, &it.Excerpt, &it.FeaturedImage, &it.Status); err != nil {
			rows.Close()
			return nil, 0, err
		}
		_ = json.Unmarshal([]byte(gallery), &it.Gallery)
		out = append(out, it)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	for i := range out {
		if out[i].Variants, err = loadVariants(ctx, s.db.R, out[i].EntryID); err != nil {
			return nil, 0, err
		}
	}
	return out, total, nil
}

// reserveStock takes stock for an order line inside the order's transaction.
func reserveStock(ctx context.Context, tx *sql.Tx, it Item) error {
	if it.EntryID == 0 {
		return nil
	}
	table, key, id := "shop_products", "entry_id", it.EntryID
	extra, args := "", []any{}
	if it.VariantID > 0 {
		table, key, id = "shop_variants", "id", it.VariantID
		extra, args = " AND entry_id = ?", []any{it.EntryID}
	}
	res, err := tx.ExecContext(ctx, `UPDATE `+table+` SET stock = stock - ? WHERE `+key+` = ?`+extra+` AND track_stock = 1 AND stock >= ?`,
		append(append([]any{it.Qty, id}, args...), it.Qty)...)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 1 {
		return nil
	}
	var tracked bool
	err = tx.QueryRowContext(ctx, `SELECT track_stock FROM `+table+` WHERE `+key+` = ?`+extra, append([]any{id}, args...)...).Scan(&tracked)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return invalid("%q is no longer sold", it.Name)
	case err != nil:
		return err
	case tracked:
		return ErrOutOfStock
	}
	return nil
}

// releaseStock puts an order's stock back (the order was cancelled unpaid).
func releaseStock(ctx context.Context, tx *sql.Tx, orderID int64) error {
	rows, err := tx.QueryContext(ctx, `SELECT entry_id, variant_id, qty FROM shop_order_items WHERE order_id = ? AND entry_id > 0`, orderID)
	if err != nil {
		return err
	}
	type line struct {
		entry, variant int64
		qty            int
	}
	var lines []line
	for rows.Next() {
		var l line
		if err := rows.Scan(&l.entry, &l.variant, &l.qty); err != nil {
			rows.Close()
			return err
		}
		lines = append(lines, l)
	}
	rows.Close()
	for _, l := range lines {
		var err error
		if l.variant > 0 {
			_, err = tx.ExecContext(ctx, `UPDATE shop_variants SET stock = stock + ? WHERE id = ? AND track_stock = 1`, l.qty, l.variant)
		} else {
			_, err = tx.ExecContext(ctx, `UPDATE shop_products SET stock = stock + ? WHERE entry_id = ? AND track_stock = 1`, l.qty, l.entry)
		}
		if err != nil {
			return err
		}
	}
	if len(lines) > 0 {
		return bumpRev(ctx, tx)
	}
	return nil
}

// SetStock changes stock in one step, so a sale at the same moment is not
// lost. Give stock to set an amount (this also starts counting stock) or delta
// to add or remove some of a counted amount. variant names one variant of a
// product that has variants. It returns the new amount.
func (s *Service) SetStock(ctx context.Context, entryID int64, variant string, stock, delta *int) (int, error) {
	if (stock == nil) == (delta == nil) {
		return 0, invalid("give either stock or delta")
	}
	if (stock != nil && (*stock < 0 || *stock > 1_000_000)) || (delta != nil && (*delta < -1_000_000 || *delta > 1_000_000)) {
		return 0, invalid("stock must be between 0 and 1000000")
	}
	var out int
	err := s.write(ctx, func(tx *sql.Tx) error {
		table, where, args := "shop_products", "entry_id = ?", []any{entryID}
		var variants int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM shop_variants WHERE entry_id = ?`, entryID).Scan(&variants); err != nil {
			return err
		}
		switch {
		case variant != "":
			table, where, args = "shop_variants", "entry_id = ? AND name = ? COLLATE NOCASE", []any{entryID, variant}
		case variants > 0:
			return invalid("this product has variants: say which one")
		}
		var res sql.Result
		var err error
		if stock != nil {
			res, err = tx.ExecContext(ctx, `UPDATE `+table+` SET stock = ?, track_stock = 1 WHERE `+where, append([]any{*stock}, args...)...)
		} else {
			res, err = tx.ExecContext(ctx, `UPDATE `+table+` SET stock = stock + ? WHERE `+where+` AND track_stock = 1 AND stock + ? >= 0`, append([]any{*delta}, append(args, *delta)...)...)
		}
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			var tracked bool
			err := tx.QueryRowContext(ctx, `SELECT track_stock FROM `+table+` WHERE `+where, args...).Scan(&tracked)
			switch {
			case errors.Is(err, sql.ErrNoRows):
				return ErrNotFound
			case err != nil:
				return err
			case !tracked:
				return invalid("stock is not counted for this item: set an amount first")
			}
			return invalid("that would take stock below zero")
		}
		if err := tx.QueryRowContext(ctx, `SELECT stock FROM `+table+` WHERE `+where, args...).Scan(&out); err != nil {
			return err
		}
		return bumpRev(ctx, tx)
	})
	return out, err
}
