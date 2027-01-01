package shop

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/marto-karanja/sheaf-cms/internal/mailer"
)

func (f *fixture) emails(orderID int64) map[string]Email {
	f.t.Helper()
	list, err := f.svc.Emails(context.Background(), orderID)
	if err != nil {
		f.t.Fatal(err)
	}
	out := map[string]Email{}
	for _, e := range list {
		out[e.Kind] = e
	}
	return out
}

func TestEmailsQueuedAcrossAnOrder(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.svc.Identity = func() (string, string) { return "Futbol Shop", "https://shop.test" }
	if err := f.svc.SaveConfig(ctx, Config{Currency: "KES", NotifyEmail: "owner@example.com", ReplyTo: "help@example.com"}); err != nil {
		t.Fatal(err)
	}
	f.provider("bank", "manual", map[string]string{"instructions": "Send {amount} to account 0123 quoting {reference}."})
	o := f.order("KES", 150000)
	if got := f.emails(o.ID); len(got) != 0 {
		t.Fatalf("an order with no payment queued mail: %v", got)
	}
	f.pay(o, "bank")
	got := f.emails(o.ID)
	rec, ok := got[MailReceived]
	if !ok || rec.To != "buyer@example.com" || !strings.Contains(rec.Subject, "#1001") {
		t.Fatalf("received email: %+v", got)
	}
	if err := f.svc.MarkPaid(ctx, o.ID, "admin", ""); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.MarkOrdered(ctx, o.ID, "admin", ""); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.Ship(ctx, o.ID, "TRK-77", "admin"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Refund(ctx, o.ID, "admin", "returned"); err != nil {
		t.Fatal(err)
	}
	got = f.emails(o.ID)
	for _, k := range []string{MailReceived, MailPaid, MailOwnerPaid, MailShipped, MailRefunded} {
		if _, ok := got[k]; !ok {
			t.Errorf("no %s email; have %v", k, got)
		}
	}
	if len(got) != 5 {
		t.Errorf("%d emails queued, want 5 (ordered sends none): %v", len(got), got)
	}
	if got[MailOwnerPaid].To != "owner@example.com" {
		t.Errorf("owner mail to %q", got[MailOwnerPaid].To)
	}

	// Nothing leaves without a mailer; attach one and flush.
	mem := &mailer.Memory{}
	f.svc.Mailer = mem
	sent, failed, err := f.svc.FlushEmails(ctx, 50)
	if err != nil || sent != 5 || failed != 0 {
		t.Fatalf("flush: sent %d failed %d err %v", sent, failed, err)
	}
	byKind := map[string]mailer.Message{}
	for _, m := range mem.Sent() {
		byKind[strings.SplitN(m.Subject, " ", 2)[0]] = m
		if m.ReplyTo != "help@example.com" {
			t.Errorf("reply-to %q", m.ReplyTo)
		}
	}
	for _, m := range mem.Sent() {
		switch {
		case strings.HasPrefix(m.Subject, "We received"):
			for _, want := range []string{"Send KES 3,005.00 to account 0123", "https://shop.test/order/", "Away shirt", "Total:"} {
				if !strings.Contains(m.Text, want) {
					t.Errorf("received text lacks %q:\n%s", want, m.Text)
				}
			}
			if m.HTML == "" || !strings.Contains(m.HTML, "How to pay") {
				t.Error("received html lacks the payment instructions")
			}
		case strings.HasPrefix(m.Subject, "Your order #1001 is on its way"):
			if !strings.Contains(m.Text, "TRK-77") {
				t.Errorf("shipping email lacks tracking:\n%s", m.Text)
			}
		case strings.HasPrefix(m.Subject, "New paid order"):
			if m.To != "owner@example.com" || !strings.Contains(m.Text, "Customer: Buyer <buyer@example.com>") {
				t.Errorf("owner email: %+v", m)
			}
			if strings.Contains(m.Text, "Follow your order") {
				t.Error("the owner is sent the customer's tracking link")
			}
		}
	}
	// Flushing again sends nothing: each kind is sent once.
	if sent, _, _ := f.svc.FlushEmails(ctx, 50); sent != 0 || len(mem.Sent()) != 5 {
		t.Errorf("second flush sent %d, total %d", sent, len(mem.Sent()))
	}
}

func TestOnlyOneEmailPerKindAndNoOwnerMailWithoutAddress(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.provider("bank", "manual", map[string]string{"instructions": "pay"})
	o := f.order("KES", 1000)
	f.pay(o, "bank")
	f.pay(o, "bank") // the customer retried: still one "received"
	if err := f.svc.MarkPaid(ctx, o.ID, "admin", ""); err != nil {
		t.Fatal(err)
	}
	got := f.emails(o.ID)
	list, _ := f.svc.Emails(ctx, o.ID)
	if len(list) != 2 || got[MailReceived].ID == 0 || got[MailPaid].ID == 0 {
		t.Fatalf("emails: %+v", list)
	}
	if _, ok := got[MailOwnerPaid]; ok {
		t.Error("an owner email was queued with no owner address")
	}
}

func TestHostileCustomerTextIsEscaped(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.provider("bank", "manual", map[string]string{"instructions": "pay"})
	o, err := f.svc.CreateOrder(ctx, NewOrder{Currency: "KES", Email: "buyer@example.com", Name: `<script>alert(1)</script>`, Shipping: 0,
		Note:    `<img src=x onerror=alert(2)>`,
		Address: Address{Name: `"><b>x</b>`, Line1: "1 <i>Road</i>", Country: "KE"},
		Items:   []NewItem{{Name: `Shirt <u>bold</u>`, Qty: 1, UnitPrice: 1000}}})
	if err != nil {
		t.Fatal(err)
	}
	f.pay(o, "bank")
	if err := f.svc.MarkPaid(ctx, o.ID, "admin", ""); err != nil {
		t.Fatal(err)
	}
	f.svc.Mailer = &mailer.Memory{}
	if _, _, err := f.svc.FlushEmails(ctx, 50); err != nil {
		t.Fatal(err)
	}
	for _, m := range f.svc.Mailer.(*mailer.Memory).Sent() {
		for _, bad := range []string{"<script>", "<img src=x", "<b>x</b>", "<i>Road</i>", "<u>bold</u>"} {
			if strings.Contains(m.HTML, bad) {
				t.Errorf("unescaped %q in html of %q", bad, m.Subject)
			}
		}
		if !strings.Contains(m.HTML, "&lt;u&gt;bold&lt;/u&gt;") {
			t.Errorf("item name not escaped as text in %q", m.Subject)
		}
	}
}

func TestEmailRetryBackoffAndGivingUp(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.provider("bank", "manual", map[string]string{"instructions": "pay"})
	o := f.order("KES", 1000)
	f.pay(o, "bank")
	mem := &mailer.Memory{Fail: errors.New("connection refused")}
	f.svc.Mailer = mem

	sent, failed, _ := f.svc.FlushEmails(ctx, 10)
	e := f.emails(o.ID)[MailReceived]
	if sent != 0 || failed != 0 || e.State != "queued" || e.Attempts != 1 || !strings.Contains(e.LastError, "refused") {
		t.Fatalf("after a temporary failure: sent %d failed %d %+v", sent, failed, e)
	}
	// It waits for the backoff.
	if s, _, _ := f.svc.FlushEmails(ctx, 10); s != 0 || f.emails(o.ID)[MailReceived].Attempts != 1 {
		t.Fatal("retried before the backoff")
	}
	mem.Fail = nil
	f.advance(2 * time.Minute)
	if s, _, _ := f.svc.FlushEmails(ctx, 10); s != 1 {
		t.Fatalf("not delivered after the backoff: sent %d", s)
	}
	if e := f.emails(o.ID)[MailReceived]; e.State != "sent" || e.Attempts != 2 || e.SentAt.IsZero() {
		t.Fatalf("after success: %+v", e)
	}

	// A refused address is final at once.
	f.svc.Mailer = nil // placing and paying orders kick a background flush; only the test should flush
	o2 := f.order("KES", 1000)
	f.pay(o2, "bank")
	f.svc.Mailer = mem
	mem.Fail = &mailer.PermanentError{Err: errors.New("550 no such user")}
	if _, failed, _ := f.svc.FlushEmails(ctx, 10); failed != 1 {
		t.Fatalf("failed = %d", failed)
	}
	e2 := f.emails(o2.ID)[MailReceived]
	if e2.State != "failed" {
		t.Fatalf("%+v", e2)
	}
	// Retrying puts it back; a sent message cannot be retried.
	mem.Fail = nil
	f.svc.Mailer = nil // RetryEmail also kicks a background flush
	err2 := f.svc.RetryEmail(ctx, e2.ID)
	f.svc.Mailer = mem
	if err := err2; err != nil {
		t.Fatal(err)
	}
	if s, _, _ := f.svc.FlushEmails(ctx, 10); s != 1 {
		t.Fatalf("retry not sent: %d", s)
	}
	if err := f.svc.RetryEmail(ctx, e2.ID); !errors.Is(err, ErrConflict) {
		t.Errorf("retrying a sent email: %v", err)
	}

	// Many temporary failures end in failure.
	f.svc.Mailer = nil
	o3 := f.order("KES", 1000)
	f.pay(o3, "bank")
	f.svc.Mailer = mem
	mem.Fail = errors.New("timeout")
	for i := 0; i < mailMaxAttempts+1; i++ {
		f.advance(7 * time.Hour)
		f.svc.FlushEmails(ctx, 10)
	}
	if e := f.emails(o3.ID)[MailReceived]; e.State != "failed" && e.State != "expired" {
		t.Errorf("never gave up: %+v", e)
	}
}

func TestStaleEmailsExpireAndNoMailerKeepsQueue(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.provider("bank", "manual", map[string]string{"instructions": "pay"})
	o := f.order("KES", 1000)
	f.pay(o, "bank")
	// No mailer: flush is a no-op and the message waits.
	if s, fl, err := f.svc.FlushEmails(ctx, 10); s != 0 || fl != 0 || err != nil {
		t.Fatal(s, fl, err)
	}
	if e := f.emails(o.ID)[MailReceived]; e.State != "queued" || e.Attempts != 0 {
		t.Fatalf("%+v", e)
	}
	// Configure mail three days later: the old message is not sent late.
	f.advance(72 * time.Hour)
	mem := &mailer.Memory{}
	f.svc.Mailer = mem
	f.svc.FlushEmails(ctx, 10)
	if len(mem.Sent()) != 0 || f.emails(o.ID)[MailReceived].State != "expired" {
		t.Fatalf("a stale message was sent: %v %+v", mem.Sent(), f.emails(o.ID)[MailReceived])
	}
	if err := f.svc.RetryEmail(ctx, f.emails(o.ID)[MailReceived].ID); err != nil {
		t.Fatal(err)
	}
	f.svc.FlushEmails(ctx, 10)
	if len(mem.Sent()) != 1 {
		t.Fatal("retried expired message not sent")
	}
}

func TestEmailConfigValidationAndTest(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	for _, bad := range []Config{
		{Currency: "KES", NotifyEmail: "not an email"},
		{Currency: "KES", ReplyTo: "Name <a@b.com>"},
		{Currency: "KES", NotifyEmail: "a@b.com\r\nBcc: x@y.com"},
	} {
		if err := f.svc.SaveConfig(ctx, bad); !errors.Is(err, ErrInvalid) {
			t.Errorf("%+v accepted: %v", bad, err)
		}
	}
	if err := f.svc.SendTest(ctx, "me@example.com"); !errors.Is(err, ErrInvalid) {
		t.Errorf("test mail with no server: %v", err)
	}
	mem := &mailer.Memory{}
	f.svc.Mailer = mem
	if err := f.svc.SendTest(ctx, "me@example.com"); err != nil || len(mem.Sent()) != 1 {
		t.Fatalf("%v %v", err, mem.Sent())
	}
	if err := f.svc.SendTest(ctx, "bad address"); !errors.Is(err, ErrInvalid) {
		t.Errorf("bad test address: %v", err)
	}
}
