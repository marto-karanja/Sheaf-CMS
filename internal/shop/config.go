package shop

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
)

// ShippingRate is a flat delivery charge for some countries.
type ShippingRate struct {
	Name      string   `json:"name"`
	Countries []string `json:"countries"`           // ISO alpha-2; "*" means any
	Price     int64    `json:"price"`               // minor units
	FreeOver  int64    `json:"free_over,omitempty"` // free when the goods cost at least this (0: never)
}

// Config is how a site's shop sells.
type Config struct {
	Currency string `json:"currency"`
	// TaxBP is a sales tax added to the goods, in basis points (1600 = 16%).
	TaxBP    int            `json:"tax_bp,omitempty"`
	TaxName  string         `json:"tax_name,omitempty"`
	Shipping []ShippingRate `json:"shipping"`
	// NotifyEmail gets a message for every paid order, with the supplier links.
	NotifyEmail string `json:"notify_email,omitempty"`
	// ReplyTo is where customers' replies to order emails go.
	ReplyTo string `json:"reply_to,omitempty"`
	// Limits cap unpaid orders per visitor and set how long they hold stock.
	Limits Limits `json:"limits"`
}

// Validate checks a configuration.
func (c *Config) Validate() error {
	c.Currency = strings.ToUpper(strings.TrimSpace(c.Currency))
	if !currencyRE.MatchString(c.Currency) {
		return invalid("the shop currency must be a 3-letter code")
	}
	if c.TaxBP < 0 || c.TaxBP > 10000 {
		return invalid("the tax rate must be between 0 and 10000 basis points")
	}
	c.NotifyEmail, c.ReplyTo = strings.TrimSpace(c.NotifyEmail), strings.TrimSpace(c.ReplyTo)
	if c.NotifyEmail != "" && !validEmail(c.NotifyEmail) {
		return invalid("the order notification address is not an email address")
	}
	if c.ReplyTo != "" && !validEmail(c.ReplyTo) {
		return invalid("the reply-to address is not an email address")
	}
	if err := c.Limits.validate(); err != nil {
		return err
	}
	if len(c.Shipping) > 50 {
		return invalid("too many shipping rates")
	}
	for i := range c.Shipping {
		r := &c.Shipping[i]
		r.Name = strings.TrimSpace(r.Name)
		if r.Name == "" || r.Price < 0 || r.Price > maxAmount || r.FreeOver < 0 {
			return invalid("shipping rate %d needs a name and a price of zero or more", i+1)
		}
		if len(r.Countries) == 0 {
			return invalid("shipping rate %q needs countries (or \"*\")", r.Name)
		}
		for j, cc := range r.Countries {
			cc = strings.ToUpper(strings.TrimSpace(cc))
			if cc != "*" && len(cc) != 2 {
				return invalid("shipping rate %q: %q is not a 2-letter country code", r.Name, cc)
			}
			r.Countries[j] = cc
		}
	}
	return nil
}

// RateFor picks the first rate that covers the country and returns its price
// for goods worth subtotal. ok is false when the shop does not deliver there.
func (c *Config) RateFor(country string, subtotal int64) (rate ShippingRate, price int64, ok bool) {
	country = strings.ToUpper(country)
	for _, r := range c.Shipping {
		for _, cc := range r.Countries {
			if cc == "*" || cc == country {
				price = r.Price
				if r.FreeOver > 0 && subtotal >= r.FreeOver {
					price = 0
				}
				return r, price, true
			}
		}
	}
	return ShippingRate{}, 0, false
}

// Countries lists the countries the shop names, and whether any rate covers
// every country.
func (c *Config) Countries() (codes []string, any bool) {
	seen := map[string]bool{}
	for _, r := range c.Shipping {
		for _, cc := range r.Countries {
			if cc == "*" {
				any = true
			} else if !seen[cc] {
				seen[cc] = true
				codes = append(codes, cc)
			}
		}
	}
	return codes, any
}

// Config returns the shop's configuration (empty until set).
func (s *Service) Config(ctx context.Context) (Config, error) {
	var raw string
	err := s.db.R.QueryRowContext(ctx, `SELECT value_json FROM shop_config WHERE key = 'main'`).Scan(&raw)
	var c Config
	if errors.Is(err, sql.ErrNoRows) {
		return c, nil
	}
	if err != nil {
		return c, err
	}
	return c, json.Unmarshal([]byte(raw), &c)
}

// SaveConfig stores the shop's configuration.
func (s *Service) SaveConfig(ctx context.Context, c Config) error {
	if err := c.Validate(); err != nil {
		return err
	}
	raw, _ := json.Marshal(c)
	return s.write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO shop_config (key, value_json) VALUES ('main', ?)
			ON CONFLICT(key) DO UPDATE SET value_json = excluded.value_json`, string(raw))
		if err != nil {
			return err
		}
		return bumpRev(ctx, tx)
	})
}

// bumpRev tells the page cache the site changed: product pages show prices
// and stock, so they must be rebuilt.
func bumpRev(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `UPDATE meta SET value = value + 1 WHERE key = 'rev'`)
	return err
}
