package shop

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// CartLine is one line of a visitor's cart. The cart holds only what the
// visitor chose; every price is looked up again each time it is shown.
type CartLine struct {
	Product int64 `json:"p"`
	Variant int64 `json:"v,omitempty"`
	Qty     int   `json:"q"`
}

const (
	maxCartLines = 40
	maxLineQty   = 99
)

// ParseCart reads a cart cookie value. Anything malformed gives an empty cart.
func ParseCart(raw string) []CartLine {
	if raw == "" || len(raw) > 4096 {
		return nil
	}
	b, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return nil
	}
	var lines []CartLine
	if json.Unmarshal(b, &lines) != nil {
		return nil
	}
	var out []CartLine
	for _, l := range lines {
		if l.Product > 0 && l.Variant >= 0 && l.Qty > 0 {
			out = AddLine(out, l)
		}
	}
	return out
}

// EncodeCart makes the cookie value for a cart.
func EncodeCart(lines []CartLine) string {
	if len(lines) == 0 {
		return ""
	}
	b, _ := json.Marshal(lines)
	return base64.RawURLEncoding.EncodeToString(b)
}

// AddLine adds to a cart, merging with a matching line and keeping within limits.
func AddLine(lines []CartLine, l CartLine) []CartLine {
	if l.Qty < 1 {
		return lines
	}
	for i := range lines {
		if lines[i].Product == l.Product && lines[i].Variant == l.Variant {
			lines[i].Qty = min(lines[i].Qty+l.Qty, maxLineQty)
			return lines
		}
	}
	if len(lines) >= maxCartLines {
		return lines
	}
	l.Qty = min(l.Qty, maxLineQty)
	return append(lines, l)
}

// SetQty changes a line's quantity; zero or less removes it.
func SetQty(lines []CartLine, product, variant int64, qty int) []CartLine {
	out := lines[:0:0]
	for _, l := range lines {
		if l.Product == product && l.Variant == variant {
			if qty < 1 {
				continue
			}
			l.Qty = min(qty, maxLineQty)
		}
		out = append(out, l)
	}
	return out
}

// CartItem is a cart line with its current price and name.
type CartItem struct {
	Line         CartLine
	Name         string // the product title
	VariantName  string
	SKU          string
	Slug         string
	Image        string
	Unit         int64
	Total        int64
	SupplierURL  string
	SupplierCost int64
	// Problem is set when the line cannot be bought as it stands; such lines
	// are left out of the totals.
	Problem string
}

// PricedCart is a cart priced from the catalogue.
type PricedCart struct {
	Currency      string
	Items         []CartItem
	Subtotal      int64
	Shipping      int64
	ShippingName  string
	ShippingKnown bool // a country was given and a rate covers it
	Deliverable   bool // false when a country was given that no rate covers
	Tax           int64
	TaxName       string
	Total         int64
	Count         int
}

// Problems lists what is wrong with the cart, one message per line.
func (c *PricedCart) Problems() []string {
	var out []string
	for _, it := range c.Items {
		if it.Problem != "" {
			out = append(out, it.Problem)
		}
	}
	return out
}

// PriceCart prices a cart. country may be empty (shipping then stays unknown).
func (s *Service) PriceCart(ctx context.Context, lines []CartLine, country string) (*PricedCart, error) {
	cfg, err := s.Config(ctx)
	if err != nil {
		return nil, err
	}
	pc := &PricedCart{Currency: cfg.Currency, Deliverable: true, TaxName: firstNonEmpty(cfg.TaxName, "Tax")}
	for _, l := range lines {
		it, err := s.priceLine(ctx, l)
		if err != nil {
			return nil, err
		}
		pc.Items = append(pc.Items, it)
		if it.Problem == "" {
			pc.Subtotal += it.Total
			pc.Count += it.Line.Qty
		}
	}
	if country != "" {
		if rate, price, ok := cfg.RateFor(country, pc.Subtotal); ok {
			pc.Shipping, pc.ShippingName, pc.ShippingKnown = price, rate.Name, true
		} else {
			pc.Deliverable = false
		}
	}
	if cfg.TaxBP > 0 {
		pc.Tax = (pc.Subtotal*int64(cfg.TaxBP) + 5000) / 10000
	}
	pc.Total = pc.Subtotal + pc.Shipping + pc.Tax
	return pc, nil
}

func (s *Service) priceLine(ctx context.Context, l CartLine) (CartItem, error) {
	it := CartItem{Line: l}
	var status, title string
	err := s.db.R.QueryRowContext(ctx, `SELECT e.status, e.title, e.slug, e.featured_image FROM entries e JOIN shop_products p ON p.entry_id = e.id WHERE e.id = ?`, l.Product).
		Scan(&status, &title, &it.Slug, &it.Image)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && status != "published") {
		it.Name, it.Problem = "An item", "An item in your cart is no longer for sale and was left out."
		return it, nil
	}
	if err != nil {
		return it, err
	}
	it.Name = title
	p, err := s.GetProduct(ctx, l.Product)
	if err != nil {
		return it, err
	}
	var v *Variant
	if len(p.Variants) > 0 {
		if v = p.Variant(l.Variant); v == nil {
			it.Problem = fmt.Sprintf("Please choose an option for %s.", title)
			return it, nil
		}
		it.VariantName = v.Name
	} else if l.Variant != 0 {
		it.Problem = fmt.Sprintf("%s has changed; please add it again.", title)
		return it, nil
	}
	label := title
	if v != nil {
		label += " (" + v.Name + ")"
	}
	avail, tracked, stock := p.Available, p.TrackStock, p.Stock
	it.SKU, it.SupplierURL, it.SupplierCost = p.SKU, p.SupplierURL, p.SupplierCost
	if v != nil {
		avail = avail && v.Available
		tracked, stock = v.TrackStock, v.Stock
		it.SKU = firstNonEmpty(v.SKU, p.SKU)
		it.SupplierURL = firstNonEmpty(v.SupplierURL, p.SupplierURL)
		if v.SupplierCost > 0 {
			it.SupplierCost = v.SupplierCost
		}
	}
	switch {
	case !avail:
		it.Problem = label + " is not available."
	case tracked && stock < 1:
		it.Problem = label + " is sold out."
	case tracked && l.Qty > stock:
		it.Problem = fmt.Sprintf("Only %d of %s left; lower the quantity.", stock, label)
	}
	it.Unit = p.UnitPrice(v)
	it.Total = it.Unit * int64(l.Qty)
	return it, nil
}

// Checkout is what the customer fills in.
type Checkout struct {
	// Client identifies the visitor for the order limits (a hash, not an address).
	Client  string
	Email   string
	Name    string
	Phone   string
	Address Address
	Note    string
}

// ErrCart means the cart cannot be turned into an order as it stands. The
// message is safe to show the customer.
type ErrCart struct{ Messages []string }

func (e *ErrCart) Error() string { return strings.Join(e.Messages, " ") }

// PlaceOrder turns a cart into a pending order, pricing every line from the
// catalogue and reserving stock in the same step.
func (s *Service) PlaceOrder(ctx context.Context, lines []CartLine, in Checkout) (*Order, error) {
	cfg, err := s.Config(ctx)
	if err != nil {
		return nil, err
	}
	if cfg.Currency == "" {
		return nil, &ErrCart{[]string{"The shop is not open yet."}}
	}
	country := strings.ToUpper(strings.TrimSpace(in.Address.Country))
	if country == "" {
		return nil, &ErrCart{[]string{"Please choose a delivery country."}}
	}
	pc, err := s.PriceCart(ctx, lines, country)
	if err != nil {
		return nil, err
	}
	if probs := pc.Problems(); len(probs) > 0 {
		return nil, &ErrCart{probs}
	}
	if len(pc.Items) == 0 {
		return nil, &ErrCart{[]string{"Your cart is empty."}}
	}
	if !pc.Deliverable {
		return nil, &ErrCart{[]string{"Sorry, we do not deliver to " + country + "."}}
	}
	lim := cfg.Limits.Effective()
	order := NewOrder{Currency: cfg.Currency, Email: in.Email, Name: in.Name, Phone: in.Phone, Address: in.Address,
		Note: in.Note, Shipping: pc.Shipping, Tax: pc.Tax}
	order.client, order.limits = strings.TrimSpace(in.Client), &lim
	for _, it := range pc.Items {
		order.Items = append(order.Items, NewItem{SKU: it.SKU, Name: it.Name, EntryID: it.Line.Product, VariantID: it.Line.Variant,
			Variant: it.VariantName, Qty: it.Line.Qty, UnitPrice: it.Unit, SupplierURL: it.SupplierURL, SupplierCost: it.SupplierCost})
	}
	o, err := s.CreateOrder(ctx, order)
	if errors.Is(err, ErrOutOfStock) {
		return nil, &ErrCart{[]string{"Someone just bought the last of an item in your cart. Please check your cart."}}
	}
	return o, err
}
