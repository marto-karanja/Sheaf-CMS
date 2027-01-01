// Package shop holds orders and payments. The core owns the order, the
// amount and the paid/unpaid state; a payment provider only starts a payment
// and reports what happened, and the core checks that report before it
// believes it.
package shop

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

// Status is where an order is in its life.
type Status string

const (
	StatusPending   Status = "pending"   // created, waiting for payment
	StatusPaid      Status = "paid"      // money received
	StatusOrdered   Status = "ordered"   // ordered from the supplier
	StatusShipped   Status = "shipped"   // on its way, tracking known
	StatusDelivered Status = "delivered" // arrived
	StatusCancelled Status = "cancelled" // never paid
	StatusRefunded  Status = "refunded"  // money returned
)

// transitions lists what an order may move to from each status.
var transitions = map[Status][]Status{
	StatusPending:   {StatusPaid, StatusCancelled},
	StatusPaid:      {StatusOrdered, StatusShipped, StatusRefunded},
	StatusOrdered:   {StatusShipped, StatusRefunded},
	StatusShipped:   {StatusDelivered, StatusRefunded},
	StatusDelivered: {StatusRefunded},
}

// CanMove reports whether an order may go from one status to another.
func CanMove(from, to Status) bool {
	for _, s := range transitions[from] {
		if s == to {
			return true
		}
	}
	return false
}

// PaymentState is what a provider says about one payment.
type PaymentState string

const (
	PayInitiated PaymentState = "initiated"
	PayPending   PaymentState = "pending"
	PaySucceeded PaymentState = "succeeded"
	PayFailed    PaymentState = "failed"
	PayCancelled PaymentState = "cancelled"
	PayRefunded  PaymentState = "refunded"
	PayMismatch  PaymentState = "mismatch" // paid, but not the amount we asked for
)

// open reports whether a payment can still succeed.
func (p PaymentState) open() bool { return p == PayInitiated || p == PayPending }

var (
	ErrNotFound     = errors.New("shop: not found")
	ErrConflict     = errors.New("shop: the order is not in a state that allows this")
	ErrInvalid      = errors.New("shop: invalid")
	ErrNoSecretKey  = errors.New("shop: this provider keeps secrets; set SHEAF_SECRET_KEY first")
	ErrNotSupported = errors.New("shop: the provider does not support this")
)

func invalid(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, a...))
}

// Address is a delivery address.
type Address struct {
	Name     string `json:"name,omitempty"`
	Line1    string `json:"line1,omitempty"`
	Line2    string `json:"line2,omitempty"`
	City     string `json:"city,omitempty"`
	Region   string `json:"region,omitempty"`
	Postcode string `json:"postcode,omitempty"`
	Country  string `json:"country,omitempty"` // ISO 3166 alpha-2
	Phone    string `json:"phone,omitempty"`
}

// Item is one line of an order.
type Item struct {
	ID           int64  `json:"id"`
	SKU          string `json:"sku,omitempty"`
	Name         string `json:"name"`
	EntryID      int64  `json:"entry_id,omitempty"`
	VariantID    int64  `json:"variant_id,omitempty"`
	Variant      string `json:"variant,omitempty"`
	Qty          int    `json:"qty"`
	UnitPrice    int64  `json:"unit_price"`
	Total        int64  `json:"total"`
	SupplierURL  string `json:"supplier_url,omitempty"`
	SupplierCost int64  `json:"supplier_cost,omitempty"`
}

// Payment is one attempt to pay an order.
type Payment struct {
	ID          int64        `json:"id"`
	OrderID     int64        `json:"order_id"`
	Provider    string       `json:"provider"`
	Ref         string       `json:"ref,omitempty"`
	Amount      int64        `json:"amount"`
	Currency    string       `json:"currency"`
	State       PaymentState `json:"state"`
	Instruction string       `json:"instructions,omitempty"`
	RedirectURL string       `json:"redirect_url,omitempty"`
	CreatedAt   time.Time    `json:"created_at"`
	UpdatedAt   time.Time    `json:"updated_at"`
}

// Order is a customer's purchase.
type Order struct {
	ID        int64     `json:"id"`
	Number    int64     `json:"number"`
	Token     string    `json:"token"`
	Status    Status    `json:"status"`
	Currency  string    `json:"currency"`
	Subtotal  int64     `json:"subtotal"`
	Shipping  int64     `json:"shipping"`
	Tax       int64     `json:"tax"`
	Total     int64     `json:"total"`
	Email     string    `json:"email"`
	Name      string    `json:"name,omitempty"`
	Phone     string    `json:"phone,omitempty"`
	Address   Address   `json:"shipping_address"`
	Note      string    `json:"note,omitempty"`
	Tracking  string    `json:"tracking,omitempty"`
	Flag      string    `json:"flag,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
	PaidAt    time.Time `json:"paid_at,omitzero"`
	Items     []Item    `json:"items,omitempty"`
	Payments  []Payment `json:"payments,omitempty"`
}

// LogEntry is one step in an order's history.
type LogEntry struct {
	At    time.Time `json:"at"`
	Actor string    `json:"actor"`
	From  Status    `json:"from"`
	To    Status    `json:"to"`
	Note  string    `json:"note,omitempty"`
}

// NewItem is a line to put on a new order. The caller (the catalogue or an
// agent) decides the price; the order stores it.
type NewItem struct {
	SKU          string
	Name         string
	EntryID      int64 // a catalogue product: its stock is reserved
	VariantID    int64
	Variant      string
	Qty          int
	UnitPrice    int64
	SupplierURL  string
	SupplierCost int64
}

// NewOrder is what is needed to create an order.
type NewOrder struct {
	// client and limits are set by PlaceOrder for the public checkout.
	client   string
	limits   *Limits
	Currency string
	Items    []NewItem
	Shipping int64
	Tax      int64
	Email    string
	Name     string
	Phone    string
	Address  Address
	Note     string
}

// zeroDecimal and threeDecimal list currencies whose smallest unit is not
// one hundredth.
var zeroDecimal = map[string]bool{"JPY": true, "KRW": true, "UGX": true, "RWF": true, "VND": true, "XAF": true, "XOF": true, "CLP": true, "PYG": true, "GNF": true, "DJF": true, "KMF": true, "VUV": true}
var threeDecimal = map[string]bool{"KWD": true, "BHD": true, "OMR": true, "JOD": true, "TND": true, "LYD": true, "IQD": true}

// Exponent is the number of decimal places in the currency's major unit.
func Exponent(currency string) int {
	switch c := strings.ToUpper(currency); {
	case zeroDecimal[c]:
		return 0
	case threeDecimal[c]:
		return 3
	}
	return 2
}

// FormatMoney renders an amount in minor units, e.g. 123456 KES as "KES 1,234.56".
func FormatMoney(minor int64, currency string) string {
	exp := Exponent(currency)
	neg := minor < 0
	if neg {
		minor = -minor
	}
	div := int64(1)
	for i := 0; i < exp; i++ {
		div *= 10
	}
	whole := fmt.Sprintf("%d", minor/div)
	for i := len(whole) - 3; i > 0; i -= 3 {
		whole = whole[:i] + "," + whole[i:]
	}
	s := whole
	if exp > 0 {
		s += fmt.Sprintf(".%0*d", exp, minor%div)
	}
	if neg {
		s = "-" + s
	}
	return strings.ToUpper(currency) + " " + s
}

// Decimal renders an amount in major units without grouping, for structured
// data and payment APIs: 123456 KES becomes "1234.56".
func Decimal(minor int64, currency string) string {
	exp := Exponent(currency)
	if exp == 0 {
		return fmt.Sprintf("%d", minor)
	}
	div := int64(1)
	for i := 0; i < exp; i++ {
		div *= 10
	}
	return fmt.Sprintf("%d.%0*d", minor/div, exp, minor%div)
}

// ParseDecimal reads an amount typed in major units ("1,234.50", "19.9",
// "500") into minor units for the currency. Blank is zero. More decimals than
// the currency has, negative amounts and anything else that is not a number
// are refused.
func ParseDecimal(in, currency string) (int64, error) {
	s := strings.ReplaceAll(strings.TrimSpace(in), ",", "")
	if s == "" {
		return 0, nil
	}
	whole, frac, _ := strings.Cut(s, ".")
	exp := Exponent(currency)
	if len(frac) > exp {
		return 0, invalid("%q has too many decimals for %s", in, strings.ToUpper(currency))
	}
	if whole == "" {
		whole = "0"
	}
	if len(whole) > 12 {
		return 0, invalid("%q is too large", in)
	}
	frac += strings.Repeat("0", exp-len(frac))
	var n int64
	for _, r := range whole + frac {
		if r < '0' || r > '9' {
			return 0, invalid("%q is not an amount", in)
		}
		n = n*10 + int64(r-'0')
	}
	return n, nil
}
