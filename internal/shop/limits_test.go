package shop

import (
	"context"
	"errors"
	"testing"
	"time"
)

func limitFixture(t *testing.T, l Limits) (*fixture, int64) {
	t.Helper()
	f := newFixture(t)
	f.config()
	cfg, _ := f.svc.Config(context.Background())
	cfg.Limits = l
	if err := f.svc.SaveConfig(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	id := f.entry("shirt", "published")
	if err := f.svc.SetProduct(context.Background(), Product{EntryID: id, Price: 1000, Available: true}); err != nil {
		t.Fatal(err)
	}
	return f, id
}

func place(f *fixture, id int64, client, email string) (*Order, error) {
	return f.svc.PlaceOrder(context.Background(), []CartLine{{Product: id, Qty: 1}},
		Checkout{Client: client, Email: email, Name: "Buyer", Address: Address{Line1: "1 Road", City: "Nairobi", Country: "KE"}})
}

func TestOrderLimits(t *testing.T) {
	f, id := limitFixture(t, Limits{OrdersPerHour: 4, OpenPerEmail: 2, OpenPerVisitor: 3, OpenTotal: 4})
	var le *ErrLimit

	// One email: two unpaid orders, then it must pay or wait. Another email is not affected.
	for i := 0; i < 2; i++ {
		if _, err := place(f, id, "visitor-a", "same@example.com"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := place(f, id, "visitor-a", "SAME@example.com"); !errors.As(err, &le) {
		t.Fatalf("third unpaid order for one email (any case) = %v", err)
	}
	if _, err := place(f, id, "visitor-a", "other@example.com"); err != nil {
		t.Fatalf("a different email from the same visitor: %v", err)
	}
	// The visitor now holds 3 unpaid orders: the fourth is refused whoever the email is.
	if _, err := place(f, id, "visitor-a", "third@example.com"); !errors.As(err, &le) || le.RetryAfter <= 0 {
		t.Fatalf("visitor over the open limit = %v", err)
	}
	// Paying frees a slot.
	orders, _, _ := f.svc.ListOrders(context.Background(), ListQuery{Status: StatusPending, Search: "same@example.com"})
	if err := f.svc.MarkPaid(context.Background(), orders[0].ID, "test", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := place(f, id, "visitor-a", "same@example.com"); err != nil {
		t.Fatalf("after paying one: %v", err)
	}
	// Per hour counts every order, paid or not: visitor-a has placed 4.
	if _, err := place(f, id, "visitor-a", "fresh@example.com"); !errors.As(err, &le) || le.Message == "" {
		t.Fatalf("hourly limit = %v", err)
	}
	// Another visitor works until the whole shop is full of unpaid orders (5).
	if _, err := place(f, id, "visitor-b", "b@example.com"); err != nil {
		t.Fatal(err)
	}
	if _, err := place(f, id, "visitor-c", "c@example.com"); !errors.As(err, &le) {
		t.Fatalf("shop-wide limit = %v (4 unpaid orders so far)", err)
	}
	// Orders made by people (no client, no limits) are never limited.
	if _, err := f.svc.CreateOrder(context.Background(), NewOrder{Currency: "KES", Email: "a@example.com",
		Items: []NewItem{{Name: "x", Qty: 1, UnitPrice: 100}}}); err != nil {
		t.Fatalf("admin order: %v", err)
	}
	if err := (&Limits{HoldMinutes: 5}).validate(); err == nil {
		t.Fatal("a hold of 5 minutes was accepted")
	}
	if err := (&Limits{OpenPerEmail: -1}).validate(); err == nil {
		t.Fatal("a negative limit was accepted")
	}
}

func TestSweepCancelsAbandonedOrders(t *testing.T) {
	f, id := limitFixture(t, Limits{HoldMinutes: 30, OfflineHoldHours: 48})
	ctx := context.Background()
	f.provider("bank", "manual", map[string]string{"instructions": "pay"})
	now := f.now

	online, err := place(f, id, "v1", "online@example.com")
	if err != nil {
		t.Fatal(err)
	}
	// A manual payment carries instructions: it is paid by hand.
	byHand, err := place(f, id, "v2", "hand@example.com")
	if err != nil {
		t.Fatal(err)
	}
	f.pay(byHand, "bank")
	// An online order has a payment with a redirect and no instructions.
	if _, err := f.svc.db.W.ExecContext(ctx, `INSERT INTO shop_payments (order_id, provider, amount, currency, state, redirect_url, created_at, updated_at)
		VALUES (?, 'card', 1000, 'KES', 'initiated', 'https://pay.example/x', ?, ?)`, online.ID, now.UTC().Format(time.RFC3339), now.UTC().Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}

	// Nothing is old enough yet.
	if r, err := f.svc.Sweep(ctx); err != nil || r.Abandoned != 0 || r.Expired != 0 {
		t.Fatalf("early sweep = %+v, %v", r, err)
	}
	// An hour later the online order is released, the pay-by-hand one is kept.
	f.advance(time.Hour)
	r, err := f.svc.Sweep(ctx)
	if err != nil || r.Abandoned != 1 || r.Expired != 0 {
		t.Fatalf("hour-later sweep = %+v, %v", r, err)
	}
	if o := f.get(online.ID); o.Status != StatusCancelled {
		t.Fatalf("online order = %s", o.Status)
	}
	if o := f.get(byHand.ID); o.Status != StatusPending {
		t.Fatalf("pay-by-hand order = %s", o.Status)
	}
	// Three days later the pay-by-hand order expires too.
	f.advance(71 * time.Hour)
	if r, err := f.svc.Sweep(ctx); err != nil || r.Expired != 1 {
		t.Fatalf("three-day sweep = %+v, %v", r, err)
	}
	if o := f.get(byHand.ID); o.Status != StatusCancelled {
		t.Fatalf("pay-by-hand order = %s", o.Status)
	}
	// A shop with no currency does nothing.
	empty := newFixture(t)
	if r, err := empty.svc.Sweep(ctx); err != nil || r != (ReconcileResult{}) {
		t.Fatalf("empty shop sweep = %+v, %v", r, err)
	}
}
