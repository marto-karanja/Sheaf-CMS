package shop

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/marto-karanja/sheaf-cms/internal/db"
)

// Links are the addresses a payment needs. Base is the site's public URL.
type Links struct {
	Base      string
	ReturnURL string // default: Base + "/order/<token>/"
	CancelURL string // default: Base + "/checkout/"
}

// NotifyPath is where providers report results.
const NotifyPath = "/_shop/notify/"

// StartPayment begins paying a pending order with one provider. An order can
// have several attempts; the first to succeed pays it and any later success is
// flagged for a refund.
func (s *Service) StartPayment(ctx context.Context, orderID int64, provider string, links Links) (*Payment, error) {
	o, err := s.GetOrder(ctx, orderID)
	if err != nil {
		return nil, err
	}
	if o.Status != StatusPending {
		return nil, ErrConflict
	}
	p, row, err := s.provider(ctx, provider)
	if err != nil {
		return nil, err
	}
	if !row.enabled {
		return nil, invalid("this payment method is not available")
	}
	if err := compatible(p.Capabilities(), o.Currency, o.Address.Country); err != nil {
		return nil, err
	}
	now := s.now()
	var payID int64
	err = s.write(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `INSERT INTO shop_payments (order_id, provider, amount, currency, state, created_at, updated_at)
			VALUES (?, ?, ?, ?, 'initiated', ?, ?)`, o.ID, provider, o.Total, o.Currency, db.FormatTime(now), db.FormatTime(now))
		if err != nil {
			return err
		}
		payID, err = res.LastInsertId()
		return err
	})
	if err != nil {
		return nil, err
	}
	base := strings.TrimRight(links.Base, "/")
	req := PaymentRequest{
		PaymentID: payID, Reference: fmt.Sprintf("SH-%d-%d", o.Number, payID), OrderNumber: o.Number,
		Amount: o.Total, Currency: o.Currency, Description: fmt.Sprintf("Order %d", o.Number), Email: o.Email, Phone: o.Phone,
		ReturnURL: firstNonEmpty(links.ReturnURL, base+"/order/"+o.Token+"/"),
		CancelURL: firstNonEmpty(links.CancelURL, base+"/checkout/"),
		NotifyURL: base + NotifyPath + provider,
	}
	res, err := p.Start(ctx, req)
	if err != nil {
		s.setPayment(ctx, payID, "", PayFailed, "", "")
		return nil, fmt.Errorf("starting payment with %s: %w", provider, err)
	}
	state := res.State
	if state == "" || state == PayInitiated {
		state = PayPending
	}
	if err := s.setPayment(ctx, payID, res.Ref, state, res.Instructions, res.RedirectURL); err != nil {
		return nil, err
	}
	s.fire(ctx, o.ID, "payment_started")
	return s.payment(ctx, payID)
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func (s *Service) setPayment(ctx context.Context, id int64, ref string, state PaymentState, instr, redirect string) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE shop_payments SET provider_ref = CASE WHEN ? <> '' THEN ? ELSE provider_ref END, state = ?,
			instructions = ?, redirect_url = ?, updated_at = ? WHERE id = ?`, ref, ref, string(state), instr, redirect, db.FormatTime(s.now()), id)
		return err
	})
}

func (s *Service) payment(ctx context.Context, id int64) (*Payment, error) {
	return scanPayment(s.db.R.QueryRowContext(ctx, `SELECT `+paymentCols+` FROM shop_payments WHERE id = ?`, id))
}

// ---- notifications ----

const maxNotificationBody = 1 << 20

// HandleNotification processes a provider's callback and returns the HTTP
// status to answer with. Anything the provider cannot authenticate is refused;
// errors that may pass on retry answer 5xx so the provider tries again.
func (s *Service) HandleNotification(ctx context.Context, providerID string, r *http.Request) int {
	p, _, err := s.provider(ctx, providerID)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return http.StatusNotFound
		}
		return http.StatusServiceUnavailable
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxNotificationBody+1))
	if err != nil || len(body) > maxNotificationBody {
		return http.StatusRequestEntityTooLarge
	}
	notes, err := p.ParseNotification(r, body)
	switch {
	case errors.Is(err, ErrNotSupported):
		return http.StatusNotFound
	case err != nil:
		return http.StatusBadRequest
	}
	for _, n := range notes {
		if err := s.process(ctx, providerID, p, n); err != nil {
			return http.StatusInternalServerError
		}
	}
	return http.StatusOK
}

func (s *Service) seen(ctx context.Context, provider, eventID string) (bool, error) {
	var n int
	err := s.db.R.QueryRowContext(ctx, `SELECT COUNT(*) FROM shop_events WHERE provider = ? AND event_id = ?`, provider, eventID).Scan(&n)
	return n > 0, err
}

func (s *Service) process(ctx context.Context, providerID string, p Provider, n Notification) error {
	if n.EventID == "" || n.Ref == "" {
		return nil
	}
	if done, err := s.seen(ctx, providerID, n.EventID); err != nil || done {
		return err
	}
	pay, err := scanPayment(s.db.R.QueryRowContext(ctx, `SELECT `+paymentCols+` FROM shop_payments WHERE provider = ? AND provider_ref = ?`, providerID, n.Ref))
	if errors.Is(err, ErrNotFound) {
		return s.recordEvent(ctx, providerID, n.EventID, 0, "unknown payment")
	}
	if err != nil {
		return err
	}
	st := n.Status
	if p.Capabilities().StatusAPI {
		// Never take the notification's word: ask the provider.
		if st, err = p.Status(ctx, n.Ref); err != nil {
			return err
		}
	}
	if st == nil {
		return s.recordEvent(ctx, providerID, n.EventID, pay.ID, "no status")
	}
	return s.apply(ctx, pay.ID, st, providerID, n.EventID, "provider:"+providerID)
}

func (s *Service) recordEvent(ctx context.Context, provider, eventID string, payID int64, outcome string) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO shop_events (provider, event_id, received_at, payment_id, outcome) VALUES (?, ?, ?, ?, ?)`,
			provider, eventID, db.FormatTime(s.now()), payID, outcome)
		return err
	})
}

// apply records a verified payment status. It is safe to call more than once
// with the same facts.
func (s *Service) apply(ctx context.Context, payID int64, st *PaymentStatus, provider, eventID, actor string) error {
	var fire []string
	var orderID int64
	now := s.now()
	err := s.write(ctx, func(tx *sql.Tx) error {
		fire = nil
		if eventID != "" {
			res, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO shop_events (provider, event_id, received_at, payment_id, outcome) VALUES (?, ?, ?, ?, 'received')`,
				provider, eventID, db.FormatTime(now), payID)
			if err != nil {
				return err
			}
			if n, _ := res.RowsAffected(); n == 0 {
				return nil // a repeat delivery
			}
		}
		pay, err := scanPayment(tx.QueryRowContext(ctx, `SELECT `+paymentCols+` FROM shop_payments WHERE id = ?`, payID))
		if err != nil {
			return err
		}
		orderID = pay.OrderID
		o, err := loadOrder(ctx, tx, "id = ?", pay.OrderID)
		if err != nil {
			return err
		}
		outcome := "ignored"
		setState := func(to PaymentState) error {
			pay.State = to
			_, err := tx.ExecContext(ctx, `UPDATE shop_payments SET state = ?, updated_at = ? WHERE id = ?`, string(to), db.FormatTime(now), pay.ID)
			return err
		}
		switch st.State {
		case PaySucceeded:
			switch {
			case pay.State == PaySucceeded || pay.State == PayRefunded:
				outcome = "duplicate"
			case st.Amount != pay.Amount || !strings.EqualFold(st.Currency, pay.Currency):
				outcome = "mismatch"
				if err := setState(PayMismatch); err != nil {
					return err
				}
				flag := fmt.Sprintf("payment %s reported %s but %s was due: check before shipping", pay.Provider,
					FormatMoney(st.Amount, firstNonEmpty(st.Currency, pay.Currency)), FormatMoney(pay.Amount, pay.Currency))
				if err := setFlag(ctx, tx, now, o.ID, flag); err != nil {
					return err
				}
			default:
				outcome = "paid"
				if err := setState(PaySucceeded); err != nil {
					return err
				}
				switch o.Status {
				case StatusPending:
					if err := moveOrder(ctx, tx, now, o, StatusPaid, actor, "payment "+pay.Provider+" "+pay.Ref); err != nil {
						return err
					}
					fire = append(fire, "paid")
				case StatusCancelled:
					if err := setFlag(ctx, tx, now, o.ID, "payment arrived after the order was cancelled: refund it or restore the order"); err != nil {
						return err
					}
				default:
					if err := setFlag(ctx, tx, now, o.ID, "extra payment "+pay.Provider+" "+pay.Ref+": refund it"); err != nil {
						return err
					}
				}
			}
		case PayFailed, PayCancelled:
			if pay.State.open() {
				outcome = string(st.State)
				if err := setState(st.State); err != nil {
					return err
				}
			}
		case PayPending:
			if pay.State == PayInitiated {
				outcome = "pending"
				if err := setState(PayPending); err != nil {
					return err
				}
			}
		case PayRefunded:
			if pay.State == PaySucceeded {
				outcome = "refunded"
				if err := setState(PayRefunded); err != nil {
					return err
				}
				if CanMove(o.Status, StatusRefunded) {
					if err := moveOrder(ctx, tx, now, o, StatusRefunded, actor, "refunded by the provider"); err != nil {
						return err
					}
					fire = append(fire, "refunded")
				}
			}
		}
		if eventID != "" {
			_, err = tx.ExecContext(ctx, `UPDATE shop_events SET outcome = ? WHERE provider = ? AND event_id = ?`, outcome, provider, eventID)
		}
		return err
	})
	if err != nil {
		return err
	}
	for _, ev := range fire {
		s.fire(ctx, orderID, ev)
	}
	return nil
}

// ConfirmPayment asks the provider about a payment and applies the answer.
func (s *Service) ConfirmPayment(ctx context.Context, payID int64) error {
	pay, err := s.payment(ctx, payID)
	if err != nil {
		return err
	}
	p, _, err := s.provider(ctx, pay.Provider)
	if err != nil {
		return err
	}
	if !p.Capabilities().StatusAPI || pay.Ref == "" {
		return ErrNotSupported
	}
	st, err := p.Status(ctx, pay.Ref)
	if err != nil {
		return err
	}
	return s.apply(ctx, pay.ID, st, pay.Provider, "", "reconcile")
}

// ReconcileResult counts what Reconcile did.
type ReconcileResult struct {
	Checked   int `json:"checked"`
	Expired   int `json:"expired"`
	Abandoned int `json:"abandoned"`
	Errors    int `json:"errors"`
}

// Reconcile covers notifications that never arrived: it asks providers about
// payments still open after a few minutes, and cancels orders nobody paid for
// within expireAfter.
func (s *Service) Reconcile(ctx context.Context, expireAfter time.Duration) (ReconcileResult, error) {
	return s.reconcile(ctx, expireAfter, 0)
}

// reconcile is Reconcile plus a shorter hold for orders paid for online: those
// with no payment instructions are cancelled after abandonAfter (0 = never).
func (s *Service) reconcile(ctx context.Context, expireAfter, abandonAfter time.Duration) (ReconcileResult, error) {
	var res ReconcileResult
	cutoff := db.FormatTime(s.now().Add(-2 * time.Minute))
	rows, err := s.db.R.QueryContext(ctx, `SELECT id FROM shop_payments WHERE state IN ('initiated','pending') AND provider_ref <> '' AND created_at < ?`, cutoff)
	if err != nil {
		return res, err
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return res, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	for _, id := range ids {
		switch err := s.ConfirmPayment(ctx, id); {
		case err == nil:
			res.Checked++
		case errors.Is(err, ErrNotSupported):
		default:
			res.Errors++
		}
	}
	if abandonAfter > 0 {
		ids, err := s.pendingIDs(ctx, abandonAfter, true)
		if err != nil {
			return res, err
		}
		for _, id := range ids {
			if err := s.Cancel(ctx, id, "system", "payment was not completed in time"); err == nil {
				res.Abandoned++
			}
		}
	}
	if expireAfter > 0 {
		orows, err := s.db.R.QueryContext(ctx, `SELECT id FROM shop_orders WHERE status = 'pending' AND created_at < ?`, db.FormatTime(s.now().Add(-expireAfter)))
		if err != nil {
			return res, err
		}
		var oids []int64
		for orows.Next() {
			var id int64
			if err := orows.Scan(&id); err != nil {
				orows.Close()
				return res, err
			}
			oids = append(oids, id)
		}
		orows.Close()
		for _, id := range oids {
			if err := s.Cancel(ctx, id, "system", "not paid in time"); err == nil {
				res.Expired++
			}
		}
	}
	return res, nil
}

// ---- admin actions ----

// MarkPaid records that money arrived outside the system (bank transfer, cash).
func (s *Service) MarkPaid(ctx context.Context, orderID int64, actor, note string) error {
	now := s.now()
	err := s.write(ctx, func(tx *sql.Tx) error {
		o, err := loadOrder(ctx, tx, "id = ?", orderID)
		if err != nil {
			return err
		}
		if o.Status != StatusPending {
			return ErrConflict
		}
		res, err := tx.ExecContext(ctx, `UPDATE shop_payments SET state = 'succeeded', updated_at = ? WHERE id =
			(SELECT id FROM shop_payments WHERE order_id = ? AND state IN ('initiated','pending') AND provider_ref = '' ORDER BY id DESC LIMIT 1)`,
			db.FormatTime(now), o.ID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			if _, err := tx.ExecContext(ctx, `INSERT INTO shop_payments (order_id, provider, amount, currency, state, created_at, updated_at)
				VALUES (?, 'manual', ?, ?, 'succeeded', ?, ?)`, o.ID, o.Total, o.Currency, db.FormatTime(now), db.FormatTime(now)); err != nil {
				return err
			}
		}
		return moveOrder(ctx, tx, now, o, StatusPaid, actor, firstNonEmpty(note, "marked paid"))
	})
	if err != nil {
		return err
	}
	s.fire(ctx, orderID, "paid")
	return nil
}

func (s *Service) move(ctx context.Context, orderID int64, to Status, actor, note, tracking string) error {
	now := s.now()
	err := s.write(ctx, func(tx *sql.Tx) error {
		o, err := loadOrder(ctx, tx, "id = ?", orderID)
		if err != nil {
			return err
		}
		if err := moveOrder(ctx, tx, now, o, to, actor, note); err != nil {
			return err
		}
		if tracking != "" {
			if _, err := tx.ExecContext(ctx, `UPDATE shop_orders SET tracking = ? WHERE id = ?`, tracking, o.ID); err != nil {
				return err
			}
		}
		if to == StatusCancelled {
			if _, err = tx.ExecContext(ctx, `UPDATE shop_payments SET state = 'cancelled', updated_at = ? WHERE order_id = ? AND state IN ('initiated','pending')`,
				db.FormatTime(now), o.ID); err != nil {
				return err
			}
			return releaseStock(ctx, tx, o.ID)
		}
		return nil
	})
	if err != nil {
		return err
	}
	s.fire(ctx, orderID, string(to))
	return nil
}

// MarkOrdered records that the goods were ordered from the supplier.
func (s *Service) MarkOrdered(ctx context.Context, orderID int64, actor, note string) error {
	return s.move(ctx, orderID, StatusOrdered, actor, note, "")
}

// Ship records dispatch and the tracking reference.
func (s *Service) Ship(ctx context.Context, orderID int64, tracking, actor string) error {
	if len(tracking) > 300 {
		return invalid("tracking is too long")
	}
	return s.move(ctx, orderID, StatusShipped, actor, "tracking: "+tracking, strings.TrimSpace(tracking))
}

// Deliver records that the goods arrived.
func (s *Service) Deliver(ctx context.Context, orderID int64, actor string) error {
	return s.move(ctx, orderID, StatusDelivered, actor, "", "")
}

// Cancel abandons an order that was never paid.
func (s *Service) Cancel(ctx context.Context, orderID int64, actor, reason string) error {
	return s.move(ctx, orderID, StatusCancelled, actor, reason, "")
}

// Refund returns the money for a paid order. The provider is asked first; if
// it cannot refund (bank transfer, or no refund API) the order is still marked
// refunded and manual is true: the money must be sent back by hand.
func (s *Service) Refund(ctx context.Context, orderID int64, actor, reason string) (manual bool, err error) {
	o, err := s.GetOrder(ctx, orderID)
	if err != nil {
		return false, err
	}
	if !CanMove(o.Status, StatusRefunded) {
		return false, ErrConflict
	}
	var paid *Payment
	for i := range o.Payments {
		if o.Payments[i].State == PaySucceeded {
			paid = &o.Payments[i]
		}
	}
	if paid == nil {
		return false, ErrConflict
	}
	manual = true
	if p, _, perr := s.provider(ctx, paid.Provider); perr == nil && p.Capabilities().Refunds && paid.Ref != "" {
		if err := p.Refund(ctx, paid.Ref, paid.Amount, paid.Currency, reason); err != nil {
			return false, fmt.Errorf("the provider refused the refund: %w", err)
		}
		manual = false
	}
	now := s.now()
	err = s.write(ctx, func(tx *sql.Tx) error {
		cur, err := loadOrder(ctx, tx, "id = ?", orderID)
		if err != nil {
			return err
		}
		note := firstNonEmpty(reason, "refunded")
		if manual {
			note += " (pay the money back by hand)"
		}
		if err := moveOrder(ctx, tx, now, cur, StatusRefunded, actor, note); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE shop_payments SET state = 'refunded', updated_at = ? WHERE id = ?`, db.FormatTime(now), paid.ID)
		return err
	})
	if err != nil {
		return manual, err
	}
	s.fire(ctx, orderID, "refunded")
	return manual, nil
}

// ---- public views ----

// PublicOrder is what a customer may see about their order.
type PublicOrder struct {
	Number   int64          `json:"number"`
	Status   Status         `json:"status"`
	Currency string         `json:"currency"`
	Total    string         `json:"total"`
	Tracking string         `json:"tracking,omitempty"`
	Items    []PublicItem   `json:"items"`
	Payment  *PublicPayment `json:"payment,omitempty"`
}

// PublicItem is one line as the customer sees it.
type PublicItem struct {
	Name  string `json:"name"`
	Qty   int    `json:"qty"`
	Total string `json:"total"`
}

// PublicPayment is the payment the customer still needs to act on or has made.
type PublicPayment struct {
	Provider     string       `json:"provider"`
	State        PaymentState `json:"state"`
	Instructions string       `json:"instructions,omitempty"`
	RedirectURL  string       `json:"redirect_url,omitempty"`
}

// Public builds the customer's view of an order. Admin notes, flags,
// supplier details and the email address are left out.
func (o *Order) Public() PublicOrder {
	v := PublicOrder{Number: o.Number, Status: o.Status, Currency: o.Currency, Total: FormatMoney(o.Total, o.Currency), Tracking: o.Tracking}
	for _, it := range o.Items {
		v.Items = append(v.Items, PublicItem{Name: it.Name, Qty: it.Qty, Total: FormatMoney(it.Total, o.Currency)})
	}
	for i := len(o.Payments) - 1; i >= 0; i-- {
		p := o.Payments[i]
		if p.State == PaySucceeded || (o.Status == StatusPending && p.State.open()) {
			v.Payment = &PublicPayment{Provider: p.Provider, State: p.State, Instructions: p.Instruction, RedirectURL: p.RedirectURL}
			break
		}
	}
	return v
}
