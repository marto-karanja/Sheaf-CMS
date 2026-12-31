package shop

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/marto-karanja/sheaf-cms/internal/db"
)

// queryer is what *sql.Tx and the reader pool both offer.
type queryer interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

const orderCols = `id, number, token, status, currency, subtotal, shipping, tax, total, email, name, phone,
	shipping_address, note, tracking, flag, created_at, updated_at, paid_at`

type scanner interface{ Scan(dest ...any) error }

func scanOrder(r scanner) (*Order, error) {
	var o Order
	var status, addr, created, updated, paid string
	if err := r.Scan(&o.ID, &o.Number, &o.Token, &status, &o.Currency, &o.Subtotal, &o.Shipping, &o.Tax, &o.Total,
		&o.Email, &o.Name, &o.Phone, &addr, &o.Note, &o.Tracking, &o.Flag, &created, &updated, &paid); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	o.Status = Status(status)
	_ = json.Unmarshal([]byte(addr), &o.Address)
	o.CreatedAt, o.UpdatedAt, o.PaidAt = db.ParseTime(created), db.ParseTime(updated), db.ParseTime(paid)
	return &o, nil
}

const paymentCols = `id, order_id, provider, provider_ref, amount, currency, state, instructions, redirect_url, created_at, updated_at`

func scanPayment(r scanner) (*Payment, error) {
	var p Payment
	var state, created, updated string
	if err := r.Scan(&p.ID, &p.OrderID, &p.Provider, &p.Ref, &p.Amount, &p.Currency, &state, &p.Instruction, &p.RedirectURL, &created, &updated); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	p.State = PaymentState(state)
	p.CreatedAt, p.UpdatedAt = db.ParseTime(created), db.ParseTime(updated)
	return &p, nil
}

func loadOrder(ctx context.Context, q queryer, where string, args ...any) (*Order, error) {
	o, err := scanOrder(q.QueryRowContext(ctx, `SELECT `+orderCols+` FROM shop_orders WHERE `+where, args...))
	if err != nil {
		return nil, err
	}
	return o, nil
}

func loadDetail(ctx context.Context, q queryer, o *Order) error {
	rows, err := q.QueryContext(ctx, `SELECT id, sku, name, entry_id, variant_id, variant, qty, unit_price, total, supplier_url, supplier_cost
		FROM shop_order_items WHERE order_id = ? ORDER BY position`, o.ID)
	if err != nil {
		return err
	}
	for rows.Next() {
		var it Item
		if err := rows.Scan(&it.ID, &it.SKU, &it.Name, &it.EntryID, &it.VariantID, &it.Variant, &it.Qty, &it.UnitPrice, &it.Total, &it.SupplierURL, &it.SupplierCost); err != nil {
			rows.Close()
			return err
		}
		o.Items = append(o.Items, it)
	}
	rows.Close()
	prows, err := q.QueryContext(ctx, `SELECT `+paymentCols+` FROM shop_payments WHERE order_id = ? ORDER BY id`, o.ID)
	if err != nil {
		return err
	}
	defer prows.Close()
	for prows.Next() {
		p, err := scanPayment(prows)
		if err != nil {
			return err
		}
		o.Payments = append(o.Payments, *p)
	}
	return prows.Err()
}

func insertLog(ctx context.Context, tx *sql.Tx, now time.Time, orderID int64, actor string, from, to Status, note string) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO shop_order_log (order_id, at, actor, from_status, to_status, note) VALUES (?, ?, ?, ?, ?, ?)`,
		orderID, db.FormatTime(now), actor, string(from), string(to), note)
	return err
}

// moveOrder changes an order's status inside a transaction, checking that the
// order is still where the caller thinks it is.
func moveOrder(ctx context.Context, tx *sql.Tx, now time.Time, o *Order, to Status, actor, note string) error {
	if !CanMove(o.Status, to) {
		return ErrConflict
	}
	paidAt := ""
	if to == StatusPaid {
		paidAt = db.FormatTime(now)
	}
	res, err := tx.ExecContext(ctx, `UPDATE shop_orders SET status = ?, updated_at = ?, paid_at = CASE WHEN ? <> '' THEN ? ELSE paid_at END
		WHERE id = ? AND status = ?`, string(to), db.FormatTime(now), paidAt, paidAt, o.ID, string(o.Status))
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return ErrConflict
	}
	if err := insertLog(ctx, tx, now, o.ID, actor, o.Status, to, note); err != nil {
		return err
	}
	o.Status = to
	return nil
}

func setFlag(ctx context.Context, tx *sql.Tx, now time.Time, orderID int64, flag string) error {
	_, err := tx.ExecContext(ctx, `UPDATE shop_orders SET flag = CASE WHEN flag = '' THEN ? ELSE flag || '; ' || ? END, updated_at = ? WHERE id = ?`,
		flag, flag, db.FormatTime(now), orderID)
	return err
}

func quoteLike(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return r.Replace(s)
}
