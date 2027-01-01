package shop

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/marto-karanja/sheaf-cms/internal/db"
)

// Limits protect the shop from visitors who place orders they never pay: an
// unpaid order holds stock, so a few of them can empty a shelf. Zero means the
// default. They apply to the public checkout only (not to orders made in the
// admin, by the command line or by agents).
type Limits struct {
	// OrdersPerHour is how many orders one visitor may place in an hour (10).
	OrdersPerHour int `json:"orders_per_hour,omitempty"`
	// OpenPerEmail is how many unpaid orders one email address may have (3).
	OpenPerEmail int `json:"open_per_email,omitempty"`
	// OpenPerVisitor is how many unpaid orders one visitor may have (5).
	OpenPerVisitor int `json:"open_per_visitor,omitempty"`
	// OpenTotal is how many unpaid orders the whole shop holds stock for (300).
	OpenTotal int `json:"open_total,omitempty"`
	// HoldMinutes is how long an order paid for online (card, mobile money)
	// keeps its stock without being paid (120).
	HoldMinutes int `json:"hold_minutes,omitempty"`
	// OfflineHoldHours is how long an order that must be paid by hand (bank
	// transfer, cash) keeps its stock (168, one week).
	OfflineHoldHours int `json:"offline_hold_hours,omitempty"`
}

// Effective returns the limits with the defaults filled in.
func (l Limits) Effective() Limits {
	def := func(v *int, d int) {
		if *v <= 0 {
			*v = d
		}
	}
	def(&l.OrdersPerHour, 10)
	def(&l.OpenPerEmail, 3)
	def(&l.OpenPerVisitor, 5)
	def(&l.OpenTotal, 300)
	def(&l.HoldMinutes, 120)
	def(&l.OfflineHoldHours, 168)
	return l
}

func (l *Limits) validate() error {
	for name, v := range map[string]int{"orders per hour": l.OrdersPerHour, "unpaid orders per email": l.OpenPerEmail,
		"unpaid orders per visitor": l.OpenPerVisitor, "unpaid orders in total": l.OpenTotal, "hold minutes": l.HoldMinutes,
		"offline hold hours": l.OfflineHoldHours} {
		if v < 0 || v > 1_000_000 {
			return invalid("the limit for %s must be between 0 (default) and 1000000", name)
		}
	}
	if l.HoldMinutes != 0 && l.HoldMinutes < 10 {
		return invalid("an unpaid online order must be held for at least 10 minutes: the customer needs time to pay")
	}
	return nil
}

// ErrLimit means a visitor hit one of the order limits. The message is safe
// to show them.
type ErrLimit struct {
	Message    string
	RetryAfter time.Duration
}

func (e *ErrLimit) Error() string { return e.Message }

// checkLimits runs inside the order's transaction, so two orders placed at the
// same moment cannot both slip under a limit.
func checkLimits(ctx context.Context, tx *sql.Tx, l Limits, client, email string, now time.Time) error {
	count := func(where string, args ...any) (int, error) {
		var n int
		err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM shop_orders WHERE `+where, args...).Scan(&n)
		return n, err
	}
	if client != "" {
		n, err := count(`client = ? AND created_at > ?`, client, db.FormatTime(now.Add(-time.Hour)))
		if err != nil {
			return err
		}
		if n >= l.OrdersPerHour {
			return &ErrLimit{Message: "Too many orders from your connection just now. Please try again later.", RetryAfter: 10 * time.Minute}
		}
		if n, err = count(`status = 'pending' AND client = ?`, client); err != nil {
			return err
		} else if n >= l.OpenPerVisitor {
			return &ErrLimit{Message: unpaidMessage(n), RetryAfter: 5 * time.Minute}
		}
	}
	n, err := count(`status = 'pending' AND lower(email) = ?`, strings.ToLower(email))
	if err != nil {
		return err
	}
	if n >= l.OpenPerEmail {
		return &ErrLimit{Message: unpaidMessage(n), RetryAfter: 5 * time.Minute}
	}
	if n, err = count(`status = 'pending'`); err != nil {
		return err
	}
	if n >= l.OpenTotal {
		return &ErrLimit{Message: "The shop is very busy right now. Please try again in a few minutes.", RetryAfter: 5 * time.Minute}
	}
	return nil
}

func unpaidMessage(n int) string {
	return fmt.Sprintf("You already have %d unpaid order(s). Please pay for them, or wait for them to expire, before placing another.", n)
}

// Sweep is the shop's housekeeping, for a schedule: it asks providers about
// payments whose notice never came, and cancels unpaid orders once their hold
// is over (releasing the stock). It does nothing until the shop has a currency.
func (s *Service) Sweep(ctx context.Context) (ReconcileResult, error) {
	cfg, err := s.Config(ctx)
	if err != nil || cfg.Currency == "" {
		return ReconcileResult{}, err
	}
	l := cfg.Limits.Effective()
	return s.reconcile(ctx, time.Duration(l.OfflineHoldHours)*time.Hour, time.Duration(l.HoldMinutes)*time.Minute)
}

// pendingIDs lists unpaid orders older than age. With onlineOnly, orders that
// are to be paid by hand (they have payment instructions) are left out.
func (s *Service) pendingIDs(ctx context.Context, age time.Duration, onlineOnly bool) ([]int64, error) {
	q := `SELECT id FROM shop_orders WHERE status = 'pending' AND created_at < ?`
	if onlineOnly {
		q += ` AND NOT EXISTS (SELECT 1 FROM shop_payments p WHERE p.order_id = shop_orders.id AND p.instructions <> '')`
	}
	rows, err := s.db.R.QueryContext(ctx, q, db.FormatTime(s.now().Add(-age)))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}
