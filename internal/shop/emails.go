package shop

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	htmltemplate "html/template"
	"net/mail"
	"strings"
	texttemplate "text/template"
	"time"

	"github.com/marto-karanja/sheaf-cms/internal/db"
	"github.com/marto-karanja/sheaf-cms/internal/mailer"
)

// Email kinds. One of each kind is ever queued per order.
const (
	MailReceived  = "received"   // order placed, with how to pay when payment is offline
	MailPaid      = "paid"       // payment confirmed
	MailShipped   = "shipped"    // on its way, with tracking
	MailCancelled = "cancelled"  // never paid
	MailRefunded  = "refunded"   // money returned
	MailOwnerPaid = "owner_paid" // to the shop owner: a paid order to fulfil
)

// Mail delivery limits.
const (
	mailMaxAttempts = 6
	mailExpireAfter = 48 * time.Hour // a message this old is stale; do not send it late
)

var mailBackoff = []time.Duration{time.Minute, 5 * time.Minute, 30 * time.Minute, 2 * time.Hour, 6 * time.Hour}

// Email is a queued or sent message.
type Email struct {
	ID        int64     `json:"id"`
	OrderID   int64     `json:"order_id"`
	Kind      string    `json:"kind"`
	To        string    `json:"to"`
	Subject   string    `json:"subject"`
	State     string    `json:"state"`
	Attempts  int       `json:"attempts"`
	LastError string    `json:"last_error,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	SentAt    time.Time `json:"sent_at,omitzero"`
}

// validEmail reports whether s is a bare, plausible address.
func validEmail(s string) bool {
	if s == "" || len(s) > 254 || strings.ContainsAny(s, " \r\n\t<>,;") {
		return false
	}
	a, err := mail.ParseAddress(s)
	return err == nil && a.Address == s
}

// kindsFor lists the emails an order event produces.
func kindsFor(event string) []string {
	switch event {
	case "payment_started":
		return []string{MailReceived}
	case "paid":
		return []string{MailPaid, MailOwnerPaid}
	case "shipped":
		return []string{MailShipped}
	case "cancelled":
		return []string{MailCancelled}
	case "refunded":
		return []string{MailRefunded}
	}
	return nil
}

type emailView struct {
	Store        string
	Headline     string
	Intro        string
	Outro        string
	Order        *Order
	Link         string // the customer's order page, if the site's address is known
	Instructions string // how to pay, for offline payments
	Owner        bool
}

func (v emailView) Money(minor int64) string { return FormatMoney(minor, v.Order.Currency) }

var (
	textTmpl = texttemplate.Must(texttemplate.New("text").Parse(`{{.Headline}}

{{.Intro}}
{{with .Instructions}}
How to pay:
{{.}}
{{end}}
Order #{{.Order.Number}}
{{range .Order.Items}}- {{.Name}}{{with .Variant}} ({{.}}){{end}} x {{.Qty}}  {{$.Money .Total}}
{{end}}
Goods:    {{.Money .Order.Subtotal}}
Shipping: {{.Money .Order.Shipping}}
{{- if .Order.Tax}}
Tax:      {{.Money .Order.Tax}}
{{- end}}
Total:    {{.Money .Order.Total}}

Ship to:
{{with .Order.Address.Name}}{{.}}
{{end}}{{.Order.Address.Line1}}
{{with .Order.Address.Line2}}{{.}}
{{end}}{{.Order.Address.City}}{{with .Order.Address.Region}}, {{.}}{{end}} {{.Order.Address.Postcode}}
{{.Order.Address.Country}}
{{- with .Order.Tracking}}

Tracking: {{.}}
{{- end}}
{{- if .Owner}}
{{range .Order.Items}}{{if .SupplierURL}}
Supplier link for {{.Name}}: {{.SupplierURL}}{{end}}{{end}}
Customer: {{.Order.Name}} <{{.Order.Email}}>{{with .Order.Phone}}, {{.}}{{end}}
{{- with .Order.Note}}
Customer note: {{.}}
{{- end}}
{{- end}}
{{with .Link}}
Follow your order: {{.}}
{{end}}
{{with .Outro}}{{.}}

{{end}}-- 
{{.Store}}
`))

	htmlTmpl = htmltemplate.Must(htmltemplate.New("html").Parse(`<!doctype html>
<html><body style="margin:0;padding:0;background:#f4f4f5;font-family:-apple-system,Segoe UI,Helvetica,Arial,sans-serif;color:#1a1a1a">
<table role="presentation" width="100%" cellpadding="0" cellspacing="0"><tr><td align="center" style="padding:24px 12px">
<table role="presentation" width="100%" cellpadding="0" cellspacing="0" style="max-width:560px;background:#ffffff;border-radius:8px;padding:24px">
<tr><td>
<h1 style="font-size:20px;margin:0 0 12px">{{.Headline}}</h1>
<p style="margin:0 0 16px;line-height:1.5">{{.Intro}}</p>
{{with .Instructions}}<div style="background:#f4f4f5;border-radius:6px;padding:12px 14px;margin:0 0 16px"><strong>How to pay</strong><br><span style="white-space:pre-line">{{.}}</span></div>{{end}}
<p style="margin:0 0 6px;color:#555">Order #{{.Order.Number}}</p>
<table role="presentation" width="100%" cellpadding="0" cellspacing="0" style="border-collapse:collapse">
{{range .Order.Items}}<tr><td style="padding:6px 0;border-bottom:1px solid #eee">{{.Name}}{{with .Variant}} <span style="color:#666">({{.}})</span>{{end}} &times; {{.Qty}}</td><td align="right" style="padding:6px 0;border-bottom:1px solid #eee">{{$.Money .Total}}</td></tr>
{{end}}
<tr><td style="padding:6px 0;color:#555">Shipping</td><td align="right" style="padding:6px 0">{{.Money .Order.Shipping}}</td></tr>
{{if .Order.Tax}}<tr><td style="padding:6px 0;color:#555">Tax</td><td align="right" style="padding:6px 0">{{.Money .Order.Tax}}</td></tr>{{end}}
<tr><td style="padding:8px 0;font-weight:600">Total</td><td align="right" style="padding:8px 0;font-weight:600">{{.Money .Order.Total}}</td></tr>
</table>
<p style="margin:16px 0 4px;color:#555">Ship to</p>
<p style="margin:0 0 16px;line-height:1.5">{{with .Order.Address.Name}}{{.}}<br>{{end}}{{.Order.Address.Line1}}<br>{{with .Order.Address.Line2}}{{.}}<br>{{end}}{{.Order.Address.City}}{{with .Order.Address.Region}}, {{.}}{{end}} {{.Order.Address.Postcode}}<br>{{.Order.Address.Country}}</p>
{{with .Order.Tracking}}<p style="margin:0 0 16px"><strong>Tracking:</strong> {{.}}</p>{{end}}
{{if .Owner}}<div style="background:#f4f4f5;border-radius:6px;padding:12px 14px;margin:0 0 16px">
<strong>Customer</strong><br>{{.Order.Name}} &lt;{{.Order.Email}}&gt;{{with .Order.Phone}}<br>{{.}}{{end}}{{with .Order.Note}}<br>Note: {{.}}{{end}}
{{range .Order.Items}}{{if .SupplierURL}}<br>Supplier: <a href="{{.SupplierURL}}">{{.Name}}</a>{{end}}{{end}}</div>{{end}}
{{with .Link}}<p style="margin:0 0 16px"><a href="{{.}}" style="color:#0b5fff">Follow your order</a></p>{{end}}
{{with .Outro}}<p style="margin:0 0 16px;line-height:1.5">{{.}}</p>{{end}}
<p style="margin:16px 0 0;color:#777;font-size:13px">{{.Store}}</p>
</td></tr></table></td></tr></table></body></html>`))
)

// renderEmail builds one message. The customer's own words (name, address,
// note) go through html/template, so they can never inject markup.
func renderEmail(kind, store, base string, o *Order) (to, subject, text, html string, err error) {
	v := emailView{Store: store, Order: o}
	if base != "" {
		v.Link = strings.TrimRight(base, "/") + "/order/" + o.Token + "/"
	}
	to = o.Email
	n := fmt.Sprintf("#%d", o.Number)
	switch kind {
	case MailReceived:
		subject = "We received your order " + n
		v.Headline = "Thanks, we have your order"
		v.Intro = "Your order is saved and will be prepared as soon as payment is confirmed."
		for _, p := range o.Payments {
			if p.State.open() && p.Instruction != "" {
				v.Instructions = p.Instruction
			}
		}
		if v.Instructions == "" {
			return "", "", "", "", errSkipEmail
		}
	case MailPaid:
		subject = "Payment received for order " + n
		v.Headline = "Payment received. Thank you!"
		v.Intro = "We are now preparing your order. You will get another email when it ships."
	case MailShipped:
		subject = "Your order " + n + " is on its way"
		v.Headline = "Your order has shipped"
		v.Intro = "Your parcel is on its way."
		v.Outro = "Delivery times depend on the destination and the carrier."
	case MailCancelled:
		subject = "Order " + n + " was cancelled"
		v.Headline = "Your order was cancelled"
		v.Intro = "We did not receive payment, so this order was cancelled and nothing was charged. You are welcome to order again."
	case MailRefunded:
		subject = "Refund for order " + n
		v.Headline = "Your order was refunded"
		v.Intro = "We have refunded order " + n + ". Depending on your bank or payment provider the money can take a few days to appear."
	case MailOwnerPaid:
		subject = fmt.Sprintf("New paid order %s (%s)", n, FormatMoney(o.Total, o.Currency))
		v.Owner = true
		v.Headline = "New paid order to fulfil"
		v.Intro = "Order " + n + " is paid. Order the items from your supplier and add the tracking number in the admin."
		v.Link = ""
	default:
		return "", "", "", "", fmt.Errorf("shop: unknown email kind %q", kind)
	}
	var tb, hb bytes.Buffer
	if err = textTmpl.Execute(&tb, v); err != nil {
		return
	}
	if err = htmlTmpl.Execute(&hb, v); err != nil {
		return
	}
	return to, subject, tb.String(), hb.String(), nil
}

var errSkipEmail = errors.New("shop: nothing to send")

// identity is the store name and public address used in emails.
func (s *Service) identity() (name, base string) {
	name = s.Site
	if s.Identity != nil {
		if n, b := s.Identity(); n != "" {
			name, base = n, b
		} else {
			base = b
		}
	}
	return name, base
}

// queueEmails writes the emails an order event calls for. It is best effort:
// a failure here must never undo or block the order change.
func (s *Service) queueEmails(ctx context.Context, o *Order, event string) {
	kinds := kindsFor(event)
	if len(kinds) == 0 {
		return
	}
	cfg, _ := s.Config(ctx)
	store, base := s.identity()
	now := s.now()
	for _, kind := range kinds {
		to, subject, text, html, err := renderEmail(kind, store, base, o)
		if err != nil {
			continue
		}
		if kind == MailOwnerPaid {
			if to = cfg.NotifyEmail; to == "" {
				continue
			}
		}
		if !validEmail(to) {
			continue
		}
		_ = s.write(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO shop_emails (order_id, kind, to_email, subject, body_text, body_html, next_attempt, created_at)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, o.ID, kind, to, subject, text, html, db.FormatTime(now), db.FormatTime(now))
			return err
		})
	}
}

// FlushEmails sends queued messages that are due. It returns how many were
// sent and how many failed for good. With no mailer configured it does
// nothing, and queued messages wait (and expire after two days).
func (s *Service) FlushEmails(ctx context.Context, limit int) (sent, failed int, err error) {
	if s.Mailer == nil {
		return 0, 0, nil
	}
	if !s.mailMu.TryLock() {
		return 0, 0, nil // another flush is running
	}
	defer s.mailMu.Unlock()
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	now := s.now()
	if err := s.write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE shop_emails SET state = 'expired', last_error = 'not sent within 48 hours' WHERE state = 'queued' AND created_at < ?`,
			db.FormatTime(now.Add(-mailExpireAfter)))
		return err
	}); err != nil {
		return 0, 0, err
	}
	type row struct {
		id, order      int64
		to, subj, text string
		html           string
		attempts       int
	}
	rows, err := s.db.R.QueryContext(ctx, `SELECT id, order_id, to_email, subject, body_text, body_html, attempts FROM shop_emails
		WHERE state = 'queued' AND next_attempt <= ? ORDER BY id LIMIT ?`, db.FormatTime(now), limit)
	if err != nil {
		return 0, 0, err
	}
	var due []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.id, &r.order, &r.to, &r.subj, &r.text, &r.html, &r.attempts); err != nil {
			rows.Close()
			return 0, 0, err
		}
		due = append(due, r)
	}
	rows.Close()
	cfg, _ := s.Config(ctx)
	for _, r := range due {
		if ctx.Err() != nil {
			break
		}
		sendErr := s.Mailer.Send(ctx, mailer.Message{To: r.to, ReplyTo: cfg.ReplyTo, Subject: r.subj, Text: r.text, HTML: r.html})
		attempts := r.attempts + 1
		var state, msg, next string
		switch {
		case sendErr == nil:
			state = "sent"
		case mailer.IsPermanent(sendErr) || attempts >= mailMaxAttempts:
			state, msg = "failed", sendErr.Error()
			failed++
		default:
			state, msg = "queued", sendErr.Error()
			next = db.FormatTime(now.Add(mailBackoff[min(attempts-1, len(mailBackoff)-1)]))
		}
		if len(msg) > 300 {
			msg = msg[:300]
		}
		if err := s.write(ctx, func(tx *sql.Tx) error {
			if next == "" {
				next = db.FormatTime(now)
			}
			sentAt := ""
			if state == "sent" {
				sentAt = db.FormatTime(s.now())
			}
			_, err := tx.ExecContext(ctx, `UPDATE shop_emails SET state = ?, attempts = ?, last_error = ?, next_attempt = ?, sent_at = ? WHERE id = ?`,
				state, attempts, msg, next, sentAt, r.id)
			return err
		}); err != nil {
			return sent, failed, err
		}
		if state == "sent" {
			sent++
		}
	}
	return sent, failed, nil
}

// kickEmails tries to send soon without holding up the caller.
func (s *Service) kickEmails() {
	if s.Mailer == nil {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		_, _, _ = s.FlushEmails(ctx, 20)
	}()
}

// Emails lists the messages of one order, oldest first.
func (s *Service) Emails(ctx context.Context, orderID int64) ([]Email, error) {
	return s.listEmails(ctx, `WHERE order_id = ?`, orderID)
}

// RecentEmails lists the newest messages of the shop.
func (s *Service) RecentEmails(ctx context.Context, limit int) ([]Email, error) {
	return s.listEmails(ctx, `ORDER BY id DESC LIMIT ?`, limit)
}

func (s *Service) listEmails(ctx context.Context, tail string, arg any) ([]Email, error) {
	rows, err := s.db.R.QueryContext(ctx, `SELECT id, order_id, kind, to_email, subject, state, attempts, last_error, created_at, sent_at FROM shop_emails `+tail, arg)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Email
	for rows.Next() {
		var e Email
		var created, sent string
		if err := rows.Scan(&e.ID, &e.OrderID, &e.Kind, &e.To, &e.Subject, &e.State, &e.Attempts, &e.LastError, &created, &sent); err != nil {
			return nil, err
		}
		e.CreatedAt, e.SentAt = db.ParseTime(created), db.ParseTime(sent)
		out = append(out, e)
	}
	return out, rows.Err()
}

// RetryEmail puts a failed or expired message back in the queue.
func (s *Service) RetryEmail(ctx context.Context, id int64) error {
	now := db.FormatTime(s.now())
	return s.write(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE shop_emails SET state = 'queued', attempts = 0, last_error = '', next_attempt = ?, created_at = ? WHERE id = ? AND state IN ('failed','expired')`, now, now, id)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrConflict
		}
		return nil
	})
}

// SendTest sends a short message straight away, so the owner can check the
// mail settings. The error is the mail server's own.
func (s *Service) SendTest(ctx context.Context, to string) error {
	if s.Mailer == nil {
		return invalid("no mail server is configured: set SHEAF_SMTP_HOST and SHEAF_SMTP_FROM")
	}
	if !validEmail(to) {
		return invalid("that is not an email address")
	}
	store, _ := s.identity()
	cfg, _ := s.Config(ctx)
	return s.Mailer.Send(ctx, mailer.Message{To: to, ReplyTo: cfg.ReplyTo, Subject: "Test email from " + store,
		Text: "This is a test email from your shop at " + store + ". If you can read it, order emails will reach customers.\n"})
}
