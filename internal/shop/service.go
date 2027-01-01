package shop

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/marto-karanja/sheaf-cms/internal/db"
	"github.com/marto-karanja/sheaf-cms/internal/mailer"
)

// Service runs one site's shop.
type Service struct {
	Site string
	// AllowTest permits the development-only test provider.
	AllowTest bool
	Sealer    *Sealer
	Env       Env
	// OnOrder is called after an order changes ("created", "paid", "ordered",
	// "payment_started", "shipped", "delivered", "cancelled", "refunded"). Order
	// emails are queued before it is called.
	OnOrder func(ctx context.Context, o *Order, event string)
	// Mailer sends order emails; nil keeps them queued until one is set.
	Mailer mailer.Sender
	// Identity names the store and gives its public address (https://example.com)
	// for the links in emails.
	Identity func() (name, base string)

	db     *db.Pair
	mu     sync.Mutex
	mailMu sync.Mutex
	cache  map[string]Provider
}

// New returns the shop of one site. p is the site's database.
func New(site string, p *db.Pair, sealer *Sealer) *Service {
	return &Service{Site: site, Sealer: sealer, db: p, cache: map[string]Provider{},
		Env: Env{HTTP: &http.Client{Timeout: 20 * time.Second}, Now: time.Now}}
}

func (s *Service) now() time.Time {
	if s.Env.Now != nil {
		return s.Env.Now()
	}
	return time.Now()
}

func (s *Service) write(ctx context.Context, fn func(tx *sql.Tx) error) error {
	tx, err := s.db.W.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		tx.Rollback()
		return err
	}
	return tx.Commit()
}

func (s *Service) fire(ctx context.Context, orderID int64, event string) {
	o, err := s.GetOrder(ctx, orderID)
	if err != nil {
		return
	}
	s.queueEmails(ctx, o, event)
	s.kickEmails()
	if s.OnOrder != nil {
		s.OnOrder(ctx, o, event)
	}
}

// ---- providers ----

// ProviderConfig is a provider as the owner sets it up.
type ProviderConfig struct {
	ID       string
	Kind     string
	Label    string
	Enabled  bool
	Position int
	Config   map[string]string
}

// ProviderInfo is a configured provider without its secrets.
type ProviderInfo struct {
	ID       string       `json:"id"`
	Kind     string       `json:"kind"`
	Label    string       `json:"label"`
	Enabled  bool         `json:"enabled"`
	Position int          `json:"position"`
	Flow     Flow         `json:"flow"`
	Caps     Capabilities `json:"-"`
	Error    string       `json:"error,omitempty"` // why it cannot be used right now
}

var providerID = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,30}$`)

// SaveProvider creates or updates a provider. A secret left empty keeps the
// stored value, so an owner can change a label without retyping credentials.
func (s *Service) SaveProvider(ctx context.Context, pc ProviderConfig) error {
	if !providerID.MatchString(pc.ID) {
		return invalid("provider id must be 1-31 lowercase letters, digits or hyphens")
	}
	k, ok := LookupKind(pc.Kind)
	if !ok {
		return invalid("unknown provider kind %q", pc.Kind)
	}
	if k.DevOnly && !s.AllowTest {
		return invalid("the %s provider is for development; set SHEAF_ALLOW_TEST_PAYMENTS=1 to allow it", k.Name)
	}
	if k.HasSecrets() && s.Sealer == nil {
		return ErrNoSecretKey
	}
	if strings.TrimSpace(pc.Label) == "" {
		return invalid("a label is required")
	}
	cfg := map[string]string{}
	if old, _, err := s.loadConfig(ctx, pc.ID); err == nil {
		for _, f := range k.Fields {
			cfg[f.Key] = old[f.Key]
		}
	}
	known := map[string]Field{}
	for _, f := range k.Fields {
		known[f.Key] = f
	}
	for key, v := range pc.Config {
		if _, ok := known[key]; !ok {
			return invalid("%s has no setting %q", k.Name, key)
		}
		if v != "" || !known[key].Secret {
			cfg[key] = v
		}
	}
	for _, f := range k.Fields {
		if f.Required && strings.TrimSpace(cfg[f.Key]) == "" {
			return invalid("%s is required", f.Label)
		}
	}
	if _, err := k.New(cfg, s.Env); err != nil { // reject settings the provider cannot use
		return err
	}
	raw, _ := json.Marshal(cfg)
	stored := string(raw)
	if k.HasSecrets() {
		sealed, err := s.Sealer.Seal(stored)
		if err != nil {
			return err
		}
		stored = sealed
	}
	err := s.write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO shop_providers (id, kind, label, enabled, position, config, created_at) VALUES (?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(id) DO UPDATE SET label = excluded.label, enabled = excluded.enabled, position = excluded.position, config = excluded.config`,
			pc.ID, pc.Kind, strings.TrimSpace(pc.Label), pc.Enabled, pc.Position, stored, db.FormatTime(s.now()))
		return err
	})
	s.mu.Lock()
	delete(s.cache, pc.ID)
	s.mu.Unlock()
	return err
}

// RemoveProvider deletes a provider. Payments already made with it stay on
// their orders.
func (s *Service) RemoveProvider(ctx context.Context, id string) error {
	err := s.write(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `DELETE FROM shop_providers WHERE id = ?`, id)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrNotFound
		}
		return nil
	})
	s.mu.Lock()
	delete(s.cache, id)
	s.mu.Unlock()
	return err
}

type providerRow struct {
	kind, label string
	enabled     bool
	position    int
}

func (s *Service) loadConfig(ctx context.Context, id string) (map[string]string, providerRow, error) {
	var r providerRow
	var raw string
	err := s.db.R.QueryRowContext(ctx, `SELECT kind, label, enabled, position, config FROM shop_providers WHERE id = ?`, id).
		Scan(&r.kind, &r.label, &r.enabled, &r.position, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, r, ErrNotFound
	}
	if err != nil {
		return nil, r, err
	}
	k, ok := LookupKind(r.kind)
	if !ok {
		return nil, r, fmt.Errorf("provider %s: unknown kind %q", id, r.kind)
	}
	if k.HasSecrets() {
		if s.Sealer == nil {
			return nil, r, ErrNoSecretKey
		}
		if raw, err = s.Sealer.Open(raw); err != nil {
			return nil, r, err
		}
	}
	cfg := map[string]string{}
	if raw != "" {
		if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
			return nil, r, fmt.Errorf("provider %s: stored settings are damaged", id)
		}
	}
	return cfg, r, nil
}

// provider returns the built provider for id (cached until its settings change).
func (s *Service) provider(ctx context.Context, id string) (Provider, providerRow, error) {
	cfg, row, err := s.loadConfig(ctx, id)
	if err != nil {
		return nil, row, err
	}
	s.mu.Lock()
	p, ok := s.cache[id]
	s.mu.Unlock()
	if ok {
		return p, row, nil
	}
	k, _ := LookupKind(row.kind)
	if k.DevOnly && !s.AllowTest {
		return nil, row, invalid("the %s provider is not allowed here", k.Name)
	}
	p, err = k.New(cfg, s.Env)
	if err != nil {
		return nil, row, err
	}
	s.mu.Lock()
	s.cache[id] = p
	s.mu.Unlock()
	return p, row, nil
}

// Providers lists every configured provider, in checkout order.
func (s *Service) Providers(ctx context.Context) ([]ProviderInfo, error) {
	rows, err := s.db.R.QueryContext(ctx, `SELECT id, kind, label, enabled, position FROM shop_providers ORDER BY position, id`)
	if err != nil {
		return nil, err
	}
	var out []ProviderInfo
	for rows.Next() {
		var pi ProviderInfo
		if err := rows.Scan(&pi.ID, &pi.Kind, &pi.Label, &pi.Enabled, &pi.Position); err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, pi)
	}
	rows.Close()
	for i := range out {
		p, _, err := s.provider(ctx, out[i].ID)
		if err != nil {
			out[i].Error = err.Error()
			continue
		}
		out[i].Caps = p.Capabilities()
		out[i].Flow = out[i].Caps.Flow
	}
	return out, nil
}

// ProvidersFor lists the enabled providers that can take this currency from
// a customer in this country (empty country: not checked).
func (s *Service) ProvidersFor(ctx context.Context, currency, country string) ([]ProviderInfo, error) {
	all, err := s.Providers(ctx)
	if err != nil {
		return nil, err
	}
	var out []ProviderInfo
	for _, p := range all {
		if p.Enabled && p.Error == "" && compatible(p.Caps, currency, country) == nil {
			out = append(out, p)
		}
	}
	return out, nil
}

func compatible(c Capabilities, currency, country string) error {
	if len(c.Currencies) > 0 && !containsFold(c.Currencies, currency) {
		return invalid("this payment method does not take %s", strings.ToUpper(currency))
	}
	if country != "" && len(c.Countries) > 0 && !containsFold(c.Countries, country) {
		return invalid("this payment method is not available in %s", strings.ToUpper(country))
	}
	return nil
}

func containsFold(list []string, v string) bool {
	for _, x := range list {
		if strings.EqualFold(x, v) {
			return true
		}
	}
	return false
}

// ---- orders ----

var (
	currencyRE = regexp.MustCompile(`^[A-Za-z]{3}$`)
	// maxAmount keeps sums far from overflow (a trillion major units).
	maxAmount = int64(1) << 50
)

func randomToken() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

// CreateOrder stores a new pending order. Totals are computed here, from the
// lines, so callers cannot disagree with the stored sum.
func (s *Service) CreateOrder(ctx context.Context, in NewOrder) (*Order, error) {
	in.Currency = strings.ToUpper(strings.TrimSpace(in.Currency))
	in.Email = strings.TrimSpace(in.Email)
	switch {
	case !currencyRE.MatchString(in.Currency):
		return nil, invalid("currency must be a 3-letter code")
	case len(in.Items) == 0 || len(in.Items) > 200:
		return nil, invalid("an order needs between 1 and 200 lines")
	case len(in.Email) > 254 || !strings.Contains(in.Email, "@") || strings.ContainsAny(in.Email, " \r\n"):
		return nil, invalid("a valid email address is required")
	case in.Shipping < 0 || in.Tax < 0 || in.Shipping > maxAmount || in.Tax > maxAmount:
		return nil, invalid("shipping and tax must not be negative")
	case len(in.Note) > 2000 || len(in.Name) > 200 || len(in.Phone) > 40:
		return nil, invalid("a field is too long")
	}
	in.Address.Country = strings.ToUpper(strings.TrimSpace(in.Address.Country))
	if in.Address.Country != "" && len(in.Address.Country) != 2 {
		return nil, invalid("country must be a 2-letter code")
	}
	var subtotal int64
	items := make([]Item, len(in.Items))
	for i, it := range in.Items {
		if strings.TrimSpace(it.Name) == "" || len(it.Name) > 300 {
			return nil, invalid("line %d needs a name", i+1)
		}
		if it.Qty < 1 || it.Qty > 1000 {
			return nil, invalid("line %d: quantity must be between 1 and 1000", i+1)
		}
		if it.UnitPrice < 0 || it.UnitPrice > maxAmount || it.SupplierCost < 0 {
			return nil, invalid("line %d: bad price", i+1)
		}
		total := it.UnitPrice * int64(it.Qty)
		subtotal += total
		if subtotal > maxAmount {
			return nil, invalid("the order is too large")
		}
		items[i] = Item{SKU: it.SKU, Name: strings.TrimSpace(it.Name), EntryID: it.EntryID, VariantID: it.VariantID, Variant: it.Variant, Qty: it.Qty,
			UnitPrice: it.UnitPrice, Total: total, SupplierURL: it.SupplierURL, SupplierCost: it.SupplierCost}
	}
	total := subtotal + in.Shipping + in.Tax
	if total <= 0 {
		return nil, invalid("the order total must be more than zero")
	}
	addr, _ := json.Marshal(in.Address)
	now := s.now()
	var id int64
	err := s.write(ctx, func(tx *sql.Tx) error {
		if in.limits != nil {
			if err := checkLimits(ctx, tx, *in.limits, in.client, in.Email, now); err != nil {
				return err
			}
		}
		var number int64
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(number), 1000) + 1 FROM shop_orders`).Scan(&number); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO shop_orders (number, token, status, currency, subtotal, shipping, tax, total, email, name, phone,
			shipping_address, note, client, created_at, updated_at) VALUES (?, ?, 'pending', ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			number, randomToken(), in.Currency, subtotal, in.Shipping, in.Tax, total, in.Email, in.Name, in.Phone, string(addr), in.Note, in.client,
			db.FormatTime(now), db.FormatTime(now))
		if err != nil {
			return err
		}
		if id, err = res.LastInsertId(); err != nil {
			return err
		}
		reserved := false
		for i, it := range items {
			if _, err := tx.ExecContext(ctx, `INSERT INTO shop_order_items (order_id, position, sku, name, entry_id, variant_id, variant, qty, unit_price, total, supplier_url, supplier_cost)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, id, i, it.SKU, it.Name, it.EntryID, it.VariantID, it.Variant, it.Qty, it.UnitPrice, it.Total, it.SupplierURL, it.SupplierCost); err != nil {
				return err
			}
			if err := reserveStock(ctx, tx, it); err != nil {
				return err
			}
			reserved = reserved || it.EntryID > 0
		}
		if reserved {
			if err := bumpRev(ctx, tx); err != nil {
				return err
			}
		}
		return insertLog(ctx, tx, now, id, "customer", "", StatusPending, "order created")
	})
	if err != nil {
		return nil, err
	}
	s.fire(ctx, id, "created")
	return s.GetOrder(ctx, id)
}

// GetOrder loads an order with its lines and payments.
func (s *Service) GetOrder(ctx context.Context, id int64) (*Order, error) {
	return s.load(ctx, "id = ?", id)
}

// OrderByToken finds an order from the unguessable token in its status link.
func (s *Service) OrderByToken(ctx context.Context, token string) (*Order, error) {
	if len(token) != 32 {
		return nil, ErrNotFound
	}
	return s.load(ctx, "token = ?", token)
}

// OrderByNumber finds an order by the number shown to the customer.
func (s *Service) OrderByNumber(ctx context.Context, number int64) (*Order, error) {
	return s.load(ctx, "number = ?", number)
}

func (s *Service) load(ctx context.Context, where string, args ...any) (*Order, error) {
	o, err := loadOrder(ctx, s.db.R, where, args...)
	if err != nil {
		return nil, err
	}
	return o, loadDetail(ctx, s.db.R, o)
}

// ListQuery filters ListOrders.
type ListQuery struct {
	Status Status // empty: all
	Search string // email contains, or order number
	Limit  int
	Offset int
}

// ListOrders returns orders newest first, without lines or payments.
func (s *Service) ListOrders(ctx context.Context, q ListQuery) ([]*Order, int, error) {
	if q.Limit <= 0 || q.Limit > 200 {
		q.Limit = 50
	}
	where, args := "1=1", []any{}
	if q.Status != "" {
		where += " AND status = ?"
		args = append(args, string(q.Status))
	}
	if q.Search != "" {
		where += ` AND (email LIKE ? ESCAPE '\' OR CAST(number AS TEXT) = ?)`
		args = append(args, "%"+quoteLike(q.Search)+"%", strings.TrimPrefix(q.Search, "#"))
	}
	var total int
	if err := s.db.R.QueryRowContext(ctx, `SELECT COUNT(*) FROM shop_orders WHERE `+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := s.db.R.QueryContext(ctx, `SELECT `+orderCols+` FROM shop_orders WHERE `+where+` ORDER BY id DESC LIMIT ? OFFSET ?`,
		append(args, q.Limit, q.Offset)...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	var out []*Order
	for rows.Next() {
		o, err := scanOrder(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, o)
	}
	return out, total, rows.Err()
}

// History lists an order's status changes, oldest first.
func (s *Service) History(ctx context.Context, orderID int64) ([]LogEntry, error) {
	rows, err := s.db.R.QueryContext(ctx, `SELECT at, actor, from_status, to_status, note FROM shop_order_log WHERE order_id = ? ORDER BY id`, orderID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []LogEntry
	for rows.Next() {
		var e LogEntry
		var at, from, to string
		if err := rows.Scan(&at, &e.Actor, &from, &to, &e.Note); err != nil {
			return nil, err
		}
		e.At, e.From, e.To = db.ParseTime(at), Status(from), Status(to)
		out = append(out, e)
	}
	return out, rows.Err()
}
