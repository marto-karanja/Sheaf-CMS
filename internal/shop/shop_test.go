package shop

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/marto-karanja/sheaf-cms/internal/db"
)

const testKey = "000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f"

type fixture struct {
	t      *testing.T
	svc    *Service
	events []string
	mu     sync.Mutex
	now    time.Time
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	p, err := db.Open(filepath.Join(t.TempDir(), "site.db"), 2)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(p, "site"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { p.Close() })
	sealer, err := NewSealer(testKey)
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{t: t, now: time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)}
	f.svc = New("demo", p, sealer)
	f.svc.AllowTest = true
	f.svc.Env.Now = func() time.Time { f.mu.Lock(); defer f.mu.Unlock(); return f.now }
	f.svc.OnOrder = func(_ context.Context, o *Order, ev string) {
		f.mu.Lock()
		f.events = append(f.events, ev)
		f.mu.Unlock()
	}
	return f
}

func (f *fixture) advance(d time.Duration) { f.mu.Lock(); f.now = f.now.Add(d); f.mu.Unlock() }

func (f *fixture) count(ev string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, e := range f.events {
		if e == ev {
			n++
		}
	}
	return n
}

func (f *fixture) provider(id, kind string, cfg map[string]string) {
	f.t.Helper()
	if err := f.svc.SaveProvider(context.Background(), ProviderConfig{ID: id, Kind: kind, Label: id, Enabled: true, Config: cfg}); err != nil {
		f.t.Fatalf("save provider %s: %v", id, err)
	}
}

func (f *fixture) order(currency string, price int64) *Order {
	f.t.Helper()
	o, err := f.svc.CreateOrder(context.Background(), NewOrder{
		Currency: currency, Email: "buyer@example.com", Name: "Buyer", Shipping: 500,
		Address: Address{Country: "ke"},
		Items:   []NewItem{{Name: "Away shirt", SKU: "SH-1", Qty: 2, UnitPrice: price, SupplierCost: price / 2}},
	})
	if err != nil {
		f.t.Fatal(err)
	}
	return o
}

func (f *fixture) pay(o *Order, provider string) *Payment {
	f.t.Helper()
	p, err := f.svc.StartPayment(context.Background(), o.ID, provider, Links{Base: "https://shop.test"})
	if err != nil {
		f.t.Fatalf("start payment: %v", err)
	}
	return p
}

func (f *fixture) get(id int64) *Order {
	f.t.Helper()
	o, err := f.svc.GetOrder(context.Background(), id)
	if err != nil {
		f.t.Fatal(err)
	}
	return o
}

// notify posts a signed test-provider notification and returns the HTTP status.
func (f *fixture) notify(provider, secret, eventID, ref, state string, amount int64, currency string) int {
	body, _ := json.Marshal(map[string]any{"id": eventID, "ref": ref, "state": state, "amount": amount, "currency": currency})
	r := httptest.NewRequest("POST", "/_shop/notify/"+provider, bytes.NewReader(body))
	r.Header.Set("X-Test-Signature", TestSignature(secret, body))
	return f.svc.HandleNotification(context.Background(), provider, r)
}

func TestMoneyFormatting(t *testing.T) {
	for _, c := range []struct {
		minor int64
		cur   string
		want  string
	}{{123456, "kes", "KES 1,234.56"}, {5, "USD", "USD 0.05"}, {1500, "JPY", "JPY 1,500"}, {1234567, "KWD", "KWD 1,234.567"}, {-250, "USD", "USD -2.50"}, {100000000, "USD", "USD 1,000,000.00"}} {
		if got := FormatMoney(c.minor, c.cur); got != c.want {
			t.Errorf("FormatMoney(%d,%s) = %q, want %q", c.minor, c.cur, got, c.want)
		}
	}
}

func TestSealer(t *testing.T) {
	s, err := NewSealer(testKey)
	if err != nil {
		t.Fatal(err)
	}
	a, _ := s.Seal("secret-value")
	b, _ := s.Seal("secret-value")
	if a == b || strings.Contains(a, "secret-value") {
		t.Fatal("sealed text must be randomised and hide the plaintext")
	}
	if got, err := s.Open(a); err != nil || got != "secret-value" {
		t.Fatalf("open: %q %v", got, err)
	}
	other, _ := NewSealer(strings.Repeat("ab", 32))
	if _, err := other.Open(a); err == nil {
		t.Error("another key opened the text")
	}
	if _, err := s.Open("plain"); err == nil {
		t.Error("unsealed text accepted")
	}
	if s, err := NewSealer(""); s != nil || err != nil {
		t.Error("an empty key should give no sealer and no error")
	}
	if _, err := NewSealer("short"); err == nil {
		t.Error("a short key was accepted")
	}
}

func TestCreateOrderTotalsAndValidation(t *testing.T) {
	f := newFixture(t)
	o := f.order("kes", 150000)
	if o.Status != StatusPending || o.Currency != "KES" || o.Subtotal != 300000 || o.Total != 300500 || o.Number != 1001 || len(o.Token) != 32 {
		t.Fatalf("order: %+v", o)
	}
	if o.Address.Country != "KE" || len(o.Items) != 1 || o.Items[0].Total != 300000 {
		t.Fatalf("details: %+v", o)
	}
	if o2 := f.order("KES", 100); o2.Number != 1002 || o2.Token == o.Token {
		t.Errorf("second order: %+v", o2)
	}
	ctx := context.Background()
	for name, in := range map[string]NewOrder{
		"no lines":      {Currency: "KES", Email: "a@b.co"},
		"bad currency":  {Currency: "KENYA", Email: "a@b.co", Items: []NewItem{{Name: "x", Qty: 1, UnitPrice: 1}}},
		"bad email":     {Currency: "KES", Email: "nobody", Items: []NewItem{{Name: "x", Qty: 1, UnitPrice: 1}}},
		"zero qty":      {Currency: "KES", Email: "a@b.co", Items: []NewItem{{Name: "x", Qty: 0, UnitPrice: 1}}},
		"negative":      {Currency: "KES", Email: "a@b.co", Items: []NewItem{{Name: "x", Qty: 1, UnitPrice: -5}}},
		"free":          {Currency: "KES", Email: "a@b.co", Items: []NewItem{{Name: "x", Qty: 1, UnitPrice: 0}}},
		"overflow":      {Currency: "KES", Email: "a@b.co", Items: []NewItem{{Name: "x", Qty: 1000, UnitPrice: 1 << 49}}},
		"negative ship": {Currency: "KES", Email: "a@b.co", Shipping: -1, Items: []NewItem{{Name: "x", Qty: 1, UnitPrice: 5}}},
		"bad country":   {Currency: "KES", Email: "a@b.co", Address: Address{Country: "KEN"}, Items: []NewItem{{Name: "x", Qty: 1, UnitPrice: 5}}},
	} {
		if _, err := f.svc.CreateOrder(ctx, in); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if got, err := f.svc.OrderByToken(ctx, o.Token); err != nil || got.ID != o.ID {
		t.Errorf("by token: %v", err)
	}
	if _, err := f.svc.OrderByToken(ctx, "short"); !errors.Is(err, ErrNotFound) {
		t.Errorf("short token: %v", err)
	}
	list, total, err := f.svc.ListOrders(ctx, ListQuery{Search: "buyer@"})
	if err != nil || total != 2 || len(list) != 2 || list[0].Number != 1002 {
		t.Errorf("list: %v %d %d", err, total, len(list))
	}
}

func TestManualPaymentFlow(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.provider("bank", "manual", map[string]string{"instructions": "Send {amount} to account 0123 quoting {reference}."})
	o := f.order("KES", 150000)
	p := f.pay(o, "bank")
	if p.State != PayPending || !strings.Contains(p.Instruction, "KES 3,005.00") || !strings.Contains(p.Instruction, "SH-1001-") {
		t.Fatalf("payment: %+v", p)
	}
	pub := f.get(o.ID).Public()
	if pub.Payment == nil || pub.Payment.Instructions == "" || pub.Status != StatusPending || pub.Items[0].Qty != 2 {
		t.Errorf("public view: %+v", pub)
	}
	if err := f.svc.Ship(ctx, o.ID, "TRK1", "admin"); !errors.Is(err, ErrConflict) {
		t.Errorf("shipping an unpaid order: %v", err)
	}
	if err := f.svc.MarkPaid(ctx, o.ID, "admin:ann", "bank slip"); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.MarkPaid(ctx, o.ID, "admin:ann", ""); !errors.Is(err, ErrConflict) {
		t.Errorf("paying twice: %v", err)
	}
	got := f.get(o.ID)
	if got.Status != StatusPaid || got.PaidAt.IsZero() || got.Payments[0].State != PaySucceeded || len(got.Payments) != 1 {
		t.Fatalf("after paying: %+v", got)
	}
	for _, step := range []func() error{
		func() error { return f.svc.MarkOrdered(ctx, o.ID, "admin:ann", "ordered from supplier") },
		func() error { return f.svc.Ship(ctx, o.ID, "TRK-99", "admin:ann") },
		func() error { return f.svc.Deliver(ctx, o.ID, "admin:ann") },
	} {
		if err := step(); err != nil {
			t.Fatal(err)
		}
	}
	got = f.get(o.ID)
	if got.Status != StatusDelivered || got.Tracking != "TRK-99" {
		t.Errorf("end state: %+v", got)
	}
	if err := f.svc.Cancel(ctx, o.ID, "admin", ""); !errors.Is(err, ErrConflict) {
		t.Errorf("cancelling a delivered order: %v", err)
	}
	h, _ := f.svc.History(ctx, o.ID)
	var path []string
	for _, e := range h {
		path = append(path, string(e.To))
	}
	if strings.Join(path, ",") != "pending,paid,ordered,shipped,delivered" || h[1].Actor != "admin:ann" {
		t.Errorf("history: %v %+v", path, h)
	}
	for _, ev := range []string{"created", "paid", "ordered", "shipped", "delivered"} {
		if f.count(ev) != 1 {
			t.Errorf("event %s fired %d times", ev, f.count(ev))
		}
	}
}

func TestSignedNotificationPaysOnce(t *testing.T) {
	f := newFixture(t)
	f.provider("t", "test", map[string]string{"secret": "s3cret-value"})
	o := f.order("USD", 2500)
	p := f.pay(o, "t")
	if p.Ref == "" || p.RedirectURL == "" {
		t.Fatalf("payment: %+v", p)
	}
	if code := f.notify("t", "wrong-secret", "e1", p.Ref, "succeeded", o.Total, "USD"); code != http.StatusBadRequest {
		t.Errorf("forged notification: %d", code)
	}
	if f.get(o.ID).Status != StatusPending {
		t.Fatal("a forged notification paid the order")
	}
	if code := f.notify("t", "s3cret-value", "e1", p.Ref, "succeeded", o.Total, "usd"); code != 200 {
		t.Fatalf("notification: %d", code)
	}
	for i := 0; i < 3; i++ {
		if code := f.notify("t", "s3cret-value", "e1", p.Ref, "succeeded", o.Total, "USD"); code != 200 {
			t.Errorf("repeat delivery: %d", code)
		}
	}
	// A different event for the same success changes nothing either.
	f.notify("t", "s3cret-value", "e2", p.Ref, "succeeded", o.Total, "USD")
	got := f.get(o.ID)
	if got.Status != StatusPaid || got.Flag != "" || got.Payments[0].State != PaySucceeded {
		t.Fatalf("order: %+v", got)
	}
	if f.count("paid") != 1 {
		t.Errorf("paid event fired %d times", f.count("paid"))
	}
	// A late "pending" or "failed" cannot undo a success.
	f.notify("t", "s3cret-value", "e3", p.Ref, "failed", o.Total, "USD")
	if got := f.get(o.ID); got.Status != StatusPaid || got.Payments[0].State != PaySucceeded {
		t.Errorf("late failure undid the payment: %+v", got)
	}
}

func TestNotificationEdgeCases(t *testing.T) {
	f := newFixture(t)
	f.provider("t", "test", map[string]string{"secret": "s3cret-value"})

	// Wrong amount: not paid, flagged.
	o := f.order("USD", 2500)
	p := f.pay(o, "t")
	f.notify("t", "s3cret-value", "m1", p.Ref, "succeeded", 1, "USD")
	got := f.get(o.ID)
	if got.Status != StatusPending || got.Payments[0].State != PayMismatch || !strings.Contains(got.Flag, "check before shipping") {
		t.Errorf("amount mismatch: %+v", got)
	}
	// Wrong currency likewise.
	o2 := f.order("USD", 2500)
	p2 := f.pay(o2, "t")
	f.notify("t", "s3cret-value", "m2", p2.Ref, "succeeded", o2.Total, "EUR")
	if got := f.get(o2.ID); got.Status != StatusPending || got.Payments[0].State != PayMismatch {
		t.Errorf("currency mismatch: %+v", got)
	}

	// A failed attempt leaves the order open for another try, which can pay.
	o3 := f.order("USD", 2500)
	p3 := f.pay(o3, "t")
	f.notify("t", "s3cret-value", "f1", p3.Ref, "failed", o3.Total, "USD")
	if got := f.get(o3.ID); got.Status != StatusPending || got.Payments[0].State != PayFailed {
		t.Fatalf("failed attempt: %+v", got)
	}
	p3b := f.pay(o3, "t")
	f.notify("t", "s3cret-value", "f2", p3b.Ref, "succeeded", o3.Total, "USD")
	if got := f.get(o3.ID); got.Status != StatusPaid || len(got.Payments) != 2 {
		t.Fatalf("second attempt: %+v", got)
	}
	// Both attempts succeeding: the second money is flagged for refund.
	f.notify("t", "s3cret-value", "f3", p3.Ref, "succeeded", o3.Total, "USD")
	if got := f.get(o3.ID); !strings.Contains(got.Flag, "refund") {
		t.Errorf("extra payment not flagged: %+v", got)
	}

	// Money arriving for a cancelled order is flagged.
	o4 := f.order("USD", 2500)
	p4 := f.pay(o4, "t")
	if err := f.svc.Cancel(context.Background(), o4.ID, "admin", "changed mind"); err != nil {
		t.Fatal(err)
	}
	if got := f.get(o4.ID); got.Payments[0].State != PayCancelled {
		t.Errorf("open payment not cancelled: %+v", got.Payments)
	}
	f.notify("t", "s3cret-value", "c1", p4.Ref, "succeeded", o4.Total, "USD")
	if got := f.get(o4.ID); got.Status != StatusCancelled || !strings.Contains(got.Flag, "cancelled") {
		t.Errorf("late payment on a cancelled order: %+v", got)
	}

	if code := f.notify("t", "s3cret-value", "u1", "tst_unknown", "succeeded", 1, "USD"); code != 200 {
		t.Errorf("unknown payment: %d", code)
	}
	if code := f.notify("nope", "x", "u2", "r", "succeeded", 1, "USD"); code != http.StatusNotFound {
		t.Errorf("unknown provider: %d", code)
	}
	f.provider("bank", "manual", map[string]string{"instructions": "pay"})
	if code := f.notify("bank", "x", "u3", "r", "succeeded", 1, "USD"); code != http.StatusNotFound {
		t.Errorf("offline provider notifications: %d", code)
	}
}

func TestConcurrentDuplicateNotifications(t *testing.T) {
	f := newFixture(t)
	f.provider("t", "test", map[string]string{"secret": "s3cret-value"})
	o := f.order("USD", 2500)
	p := f.pay(o, "t")
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			f.notify("t", "s3cret-value", "same", p.Ref, "succeeded", o.Total, "USD")
		}(i)
	}
	wg.Wait()
	if got := f.get(o.ID); got.Status != StatusPaid || got.Flag != "" {
		t.Errorf("order: %+v", got)
	}
	if f.count("paid") != 1 {
		t.Errorf("paid event fired %d times", f.count("paid"))
	}
}

// stub is a gateway with a status API whose answers the test controls. Its
// notifications are unsigned and carry no status, so the core must ask.
type stub struct {
	mu     sync.Mutex
	status map[string]*PaymentStatus
	asked  atomic.Int32
}

var theStub = &stub{status: map[string]*PaymentStatus{}}

func (s *stub) set(ref string, st *PaymentStatus) { s.mu.Lock(); s.status[ref] = st; s.mu.Unlock() }

func (s *stub) Capabilities() Capabilities {
	return Capabilities{Flow: FlowPush, Currencies: []string{"KES"}, Countries: []string{"KE"}, StatusAPI: true}
}
func (s *stub) Start(_ context.Context, req PaymentRequest) (*StartResult, error) {
	ref := "stub_" + req.Reference
	s.set(ref, &PaymentStatus{Ref: ref, State: PayPending, Amount: req.Amount, Currency: req.Currency})
	return &StartResult{Ref: ref, Instructions: "Approve the prompt on your phone", State: PayPending}, nil
}
func (s *stub) ParseNotification(_ *http.Request, body []byte) ([]Notification, error) {
	var m struct{ ID, Ref string }
	if err := json.Unmarshal(body, &m); err != nil {
		return nil, err
	}
	return []Notification{{EventID: m.ID, Ref: m.Ref}}, nil
}
func (s *stub) Status(_ context.Context, ref string) (*PaymentStatus, error) {
	s.asked.Add(1)
	s.mu.Lock()
	defer s.mu.Unlock()
	if st, ok := s.status[ref]; ok {
		c := *st
		return &c, nil
	}
	return nil, errors.New("unknown")
}
func (s *stub) Refund(context.Context, string, int64, string, string) error { return ErrNotSupported }

func init() {
	RegisterKind(&Kind{Name: "stub", Title: "stub", New: func(map[string]string, Env) (Provider, error) { return theStub, nil }})
}

func TestStatusAPIIsAskedNotTrusted(t *testing.T) {
	f := newFixture(t)
	f.provider("mm", "stub", nil)
	o := f.order("KES", 150000)
	p := f.pay(o, "mm")
	post := func(id string) {
		body, _ := json.Marshal(map[string]string{"ID": id, "Ref": p.Ref})
		f.svc.HandleNotification(context.Background(), "mm", httptest.NewRequest("POST", "/", bytes.NewReader(body)))
	}
	// The provider says "pending": a notification cannot make it paid.
	post("n1")
	if got := f.get(o.ID); got.Status != StatusPending {
		t.Fatalf("paid without the provider's say-so: %+v", got)
	}
	if theStub.asked.Load() == 0 {
		t.Fatal("the provider's status API was never asked")
	}
	theStub.set(p.Ref, &PaymentStatus{Ref: p.Ref, State: PaySucceeded, Amount: o.Total, Currency: "KES"})
	post("n2")
	if got := f.get(o.ID); got.Status != StatusPaid {
		t.Fatalf("not paid after the provider confirmed: %+v", got)
	}
}

func TestProviderCompatibility(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.provider("mm", "stub", nil) // KES, Kenya only
	f.provider("bank", "manual", map[string]string{"instructions": "pay", "currencies": "usd, eur"})
	usd := f.order("USD", 1000)
	if _, err := f.svc.StartPayment(ctx, usd.ID, "mm", Links{Base: "https://x.test"}); !errors.Is(err, ErrInvalid) {
		t.Errorf("stub with USD: %v", err)
	}
	kes := f.order("KES", 1000)
	if _, err := f.svc.StartPayment(ctx, kes.ID, "bank", Links{Base: "https://x.test"}); !errors.Is(err, ErrInvalid) {
		t.Errorf("bank with KES: %v", err)
	}
	list, _ := f.svc.ProvidersFor(ctx, "KES", "KE")
	if len(list) != 1 || list[0].ID != "mm" {
		t.Errorf("providers for KES in Kenya: %+v", list)
	}
	if list, _ = f.svc.ProvidersFor(ctx, "KES", "UG"); len(list) != 0 {
		t.Errorf("providers for KES in Uganda: %+v", list)
	}
	if list, _ = f.svc.ProvidersFor(ctx, "usd", ""); len(list) != 1 || list[0].ID != "bank" {
		t.Errorf("providers for USD: %+v", list)
	}
	// A disabled provider is not offered or startable.
	if err := f.svc.SaveProvider(ctx, ProviderConfig{ID: "bank", Kind: "manual", Label: "Bank", Enabled: false, Config: map[string]string{"instructions": "pay"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.StartPayment(ctx, usd.ID, "bank", Links{Base: "https://x.test"}); !errors.Is(err, ErrInvalid) {
		t.Errorf("disabled provider: %v", err)
	}
}

func TestReconcileCatchesMissedNotifications(t *testing.T) {
	f := newFixture(t)
	f.provider("mm", "stub", nil)
	o := f.order("KES", 150000)
	p := f.pay(o, "mm")
	stale := f.order("KES", 100) // never paid
	theStub.set(p.Ref, &PaymentStatus{Ref: p.Ref, State: PaySucceeded, Amount: o.Total, Currency: "KES"})

	r, err := f.svc.Reconcile(context.Background(), 24*time.Hour)
	if err != nil || r.Checked != 0 {
		t.Fatalf("too early to check: %+v %v", r, err)
	}
	f.advance(5 * time.Minute)
	if r, err = f.svc.Reconcile(context.Background(), 24*time.Hour); err != nil || r.Checked != 1 {
		t.Fatalf("reconcile: %+v %v", r, err)
	}
	if got := f.get(o.ID); got.Status != StatusPaid {
		t.Errorf("missed payment not found: %+v", got)
	}
	f.advance(48 * time.Hour)
	if r, _ = f.svc.Reconcile(context.Background(), 24*time.Hour); r.Expired != 1 {
		t.Errorf("expiry: %+v", r)
	}
	if got := f.get(stale.ID); got.Status != StatusCancelled {
		t.Errorf("stale order: %+v", got)
	}
	if got := f.get(o.ID); got.Status != StatusPaid {
		t.Errorf("paid order was touched: %+v", got)
	}
}

func TestRefunds(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.provider("t", "test", map[string]string{"secret": "s3cret-value"})
	f.provider("bank", "manual", map[string]string{"instructions": "pay"})

	pending := f.order("USD", 1000)
	if _, err := f.svc.Refund(ctx, pending.ID, "admin", ""); !errors.Is(err, ErrConflict) {
		t.Errorf("refunding an unpaid order: %v", err)
	}
	o := f.order("USD", 1000)
	p := f.pay(o, "t")
	f.notify("t", "s3cret-value", "r1", p.Ref, "succeeded", o.Total, "USD")
	manual, err := f.svc.Refund(ctx, o.ID, "admin", "customer changed mind")
	if err != nil || manual {
		t.Fatalf("gateway refund: manual=%v err=%v", manual, err)
	}
	if got := f.get(o.ID); got.Status != StatusRefunded || got.Payments[0].State != PayRefunded {
		t.Errorf("after refund: %+v", got)
	}
	if _, err := f.svc.Refund(ctx, o.ID, "admin", ""); !errors.Is(err, ErrConflict) {
		t.Errorf("refunding twice: %v", err)
	}

	o2 := f.order("USD", 1000)
	f.pay(o2, "bank")
	f.svc.MarkPaid(ctx, o2.ID, "admin", "")
	manual, err = f.svc.Refund(ctx, o2.ID, "admin", "")
	if err != nil || !manual {
		t.Errorf("offline refund: manual=%v err=%v", manual, err)
	}
	if f.count("refunded") != 2 {
		t.Errorf("refunded events: %d", f.count("refunded"))
	}
}

func TestProviderConfigAndSecrets(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.provider("t", "test", map[string]string{"secret": "plain-text-secret"})

	var stored string
	f.svc.db.R.QueryRow(`SELECT config FROM shop_providers WHERE id = 't'`).Scan(&stored)
	if !strings.HasPrefix(stored, "v1:") || strings.Contains(stored, "plain-text-secret") {
		t.Errorf("secret stored in the clear: %q", stored)
	}
	// Updating the label without resending the secret keeps it.
	if err := f.svc.SaveProvider(ctx, ProviderConfig{ID: "t", Kind: "test", Label: "Renamed", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	o := f.order("USD", 1000)
	p := f.pay(o, "t")
	if code := f.notify("t", "plain-text-secret", "k1", p.Ref, "succeeded", o.Total, "USD"); code != 200 || f.get(o.ID).Status != StatusPaid {
		t.Errorf("secret lost on update: %d", code)
	}
	list, _ := f.svc.Providers(ctx)
	if len(list) != 1 || list[0].Label != "Renamed" || list[0].Flow != FlowRedirect {
		t.Errorf("providers: %+v", list)
	}

	for name, pc := range map[string]ProviderConfig{
		"bad id":        {ID: "X", Kind: "manual", Label: "x", Config: map[string]string{"instructions": "a"}},
		"unknown kind":  {ID: "zz", Kind: "nope", Label: "x"},
		"missing field": {ID: "zz", Kind: "manual", Label: "x"},
		"unknown field": {ID: "zz", Kind: "manual", Label: "x", Config: map[string]string{"instructions": "a", "token": "b"}},
		"no label":      {ID: "zz", Kind: "manual", Config: map[string]string{"instructions": "a"}},
		"short secret":  {ID: "zz", Kind: "test", Label: "x", Config: map[string]string{"secret": "abc"}},
	} {
		if err := f.svc.SaveProvider(ctx, pc); err == nil {
			t.Errorf("%s accepted", name)
		}
	}

	f.svc.AllowTest = false
	if err := f.svc.SaveProvider(ctx, ProviderConfig{ID: "t2", Kind: "test", Label: "x", Config: map[string]string{"secret": "long-enough-secret"}}); err == nil {
		t.Error("test provider allowed outside development")
	}
	f.svc.mu.Lock()
	f.svc.cache = map[string]Provider{}
	f.svc.mu.Unlock()
	if _, err := f.svc.StartPayment(ctx, f.order("USD", 1000).ID, "t", Links{Base: "https://x.test"}); err == nil {
		t.Error("an existing test provider still ran outside development")
	}

	f.svc.AllowTest = true
	f.svc.Sealer = nil
	if err := f.svc.SaveProvider(ctx, ProviderConfig{ID: "t3", Kind: "test", Label: "x", Config: map[string]string{"secret": "long-enough-secret"}}); !errors.Is(err, ErrNoSecretKey) {
		t.Errorf("secrets without a key: %v", err)
	}
	if err := f.svc.RemoveProvider(ctx, "t"); err != nil {
		t.Error(err)
	}
	if err := f.svc.RemoveProvider(ctx, "t"); !errors.Is(err, ErrNotFound) {
		t.Errorf("removing twice: %v", err)
	}
}

func TestPublicStatusEndpoint(t *testing.T) {
	f := newFixture(t)
	f.provider("bank", "manual", map[string]string{"instructions": "pay {reference}"})
	o := f.order("KES", 150000)
	f.pay(o, "bank")
	srv := httptest.NewServer(http.HandlerFunc(f.svc.ServeOrderStatus))
	defer srv.Close()
	res, err := http.Get(srv.URL + StatusPath + o.Token + "/")
	if err != nil {
		t.Fatal(err)
	}
	var body map[string]any
	json.NewDecoder(res.Body).Decode(&body)
	res.Body.Close()
	if res.StatusCode != 200 || body["status"] != "pending" || res.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("status page: %d %v %v", res.StatusCode, body, res.Header)
	}
	raw, _ := json.Marshal(body)
	for _, secret := range []string{"buyer@example.com", "supplier", "flag", o.Token} {
		if strings.Contains(string(raw), secret) {
			t.Errorf("customer view leaks %q: %s", secret, raw)
		}
	}
	if res, _ = http.Get(srv.URL + StatusPath + strings.Repeat("a", 32) + "/"); res.StatusCode != 404 {
		t.Errorf("unknown token: %d", res.StatusCode)
	}
	req := httptest.NewRequest("GET", "/_shop/notify/bank", nil)
	rec := httptest.NewRecorder()
	f.svc.ServeNotify(rec, req, "bank")
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET notify: %d", rec.Code)
	}
}
