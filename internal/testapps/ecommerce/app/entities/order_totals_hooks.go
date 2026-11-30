package entities

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"math/big"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/crud"
)

var reasonNotForSale = i18n.Define("shopfront.orders.not_for_sale", "is not for sale")

var reasonOrderClosed = i18n.Define("shopfront.orders.closed", "cannot change: the order is {{status}}")

var closedOrderStatuses = []string{"shipped", "delivered", "cancelled", "refunded"}

func init() {
	registrars = append(registrars, registrar{order: 99, fn: registerOrderTotalsHooks})
}

func registerOrderTotalsHooks(app *framework.App) {
	rowOf := func(hook string, data any) (map[string]any, error) {
		row, ok := data.(map[string]any)
		if !ok || row == nil {
			return nil, fmt.Errorf("order totals: %s payload type = %T, want map[string]any (framework contract drift?)", hook, data)
		}
		return row, nil
	}
	order := func(ctx context.Context, data any) error {
		row, err := rowOf("orders", data)
		if err != nil {
			return err
		}
		id := idFromRow(row)
		if id == "" {
			return fmt.Errorf("order totals: orders payload carries no row id")
		}
		return recomputeOrderTotals(ctx, id)
	}
	app.HookRegistry("orders").RegisterHook(framework.AfterCreate, order)
	app.HookRegistry("orders").RegisterHook(framework.AfterUpdate, func(ctx context.Context, data any) error {
		if err := order(ctx, data); err != nil {
			return err
		}
		row, _ := rowOf("orders", data) // order checked the payload
		return refuseClosedCharges(ctx, idFromRow(row))
	})

	item := func(ctx context.Context, data any) error {
		row, err := rowOf("order_items", data)
		if err != nil {
			return err
		}
		if err := priceOrderItem(ctx, row); err != nil {
			return err
		}
		return recomputeFromItemRow(ctx, row)
	}
	app.HookRegistry("order_items").RegisterHook(framework.AfterCreate, item)
	app.HookRegistry("order_items").RegisterHook(framework.AfterUpdate, func(ctx context.Context, data any) error {
		row, err := rowOf("order_items", data)
		if err != nil {
			return err
		}
		if err := priceOrderItem(ctx, row); err != nil {
			return err
		}
		if pre := crud.AuditPreImageSnakeFromContext(ctx); pre != nil {
			if old, ok := idFromKey(pre, "order_id"); ok && old != "" && old != orderIDFromRow(row) {
				if err := recomputeOpenOrder(ctx, old); err != nil {
					return err
				}
			}
		}
		return recomputeFromItemRow(ctx, row)
	})
	app.HookRegistry("order_items").RegisterHook(framework.AfterDelete, func(ctx context.Context, data any) error {
		pre := crud.AuditPreImageSnakeFromContext(ctx)
		if pre == nil {
			return fmt.Errorf("order totals: AfterDelete payload carries no pre-image for %v", data)
		}
		orderID, ok := idFromKey(pre, "order_id")
		if !ok || orderID == "" {
			return fmt.Errorf("order totals: deleted order_items pre-image carries no order_id")
		}
		return recomputeOpenOrder(ctx, orderID)
	})
}

func priceOrderItem(ctx context.Context, row map[string]any) error {
	exec, ok := framework.TxFromContext(ctx)
	if !ok {
		return fmt.Errorf("order pricing: no transaction on context")
	}
	id := idFromRow(row)
	if id == "" {
		return fmt.Errorf("order pricing: missing line item id")
	}
	var price, name string
	var quantity int64
	var onSale bool
	err := exec.QueryRowContext(ctx, `SELECT CAST(products.price AS TEXT), products.name, order_items.quantity,
			products.status = 'active' AND products.deleted_at IS NULL
		FROM order_items JOIN products ON products.id = order_items.product_id
		WHERE order_items.id = $1`, id).Scan(&price, &name, &quantity, &onSale)
	if err != nil {
		return fmt.Errorf("order pricing: load product price: %w", err)
	}
	if !onSale {
		return crud.NewValidationError(map[string][]schema.Violation{
			"product_id": {{Reason: reasonNotForSale}},
		})
	}
	unit, ok := new(big.Rat).SetString(price)
	if !ok || unit.Sign() < 0 || quantity < 1 {
		return fmt.Errorf("order pricing: invalid stored price or quantity")
	}
	total := new(big.Rat).Mul(unit, new(big.Rat).SetInt64(quantity))
	unitPrice, totalPrice := unit.FloatString(4), total.FloatString(4)
	if err := refuseInexact(ctx, exec, map[string]string{"total_price": totalPrice}); err != nil {
		return err
	}
	if _, err := exec.ExecContext(ctx, `UPDATE order_items SET unit_price = $1, total_price = $2, product_name = $3 WHERE id = $4`, unitPrice, totalPrice, name, id); err != nil {
		return fmt.Errorf("order pricing: persist line prices: %w", err)
	}
	for key, value := range map[string]string{"unitPrice": unitPrice, "totalPrice": totalPrice, "productName": name} {
		if _, exists := row[key]; exists {
			row[key] = value
		} else {
			row[snakeTwin(key)] = value
		}
	}
	return nil
}

func recomputeFromItemRow(ctx context.Context, row map[string]any) error {
	orderID := orderIDFromRow(row)
	if orderID == "" {
		return fmt.Errorf("order totals: order_items payload carries no order id")
	}
	return recomputeOpenOrder(ctx, orderID)
}

func recomputeOpenOrder(ctx context.Context, orderID string) error {
	if err := recomputeOrderTotals(ctx, orderID); err != nil {
		return err
	}
	exec, ok := framework.TxFromContext(ctx)
	if !ok {
		return fmt.Errorf("order totals: no transaction on context for order %s", orderID)
	}
	status, err := orderStatus(ctx, exec, orderID)
	if err != nil || !slices.Contains(closedOrderStatuses, status) {
		return err
	}
	return crud.NewValidationError(map[string][]schema.Violation{
		"order_id": {{Reason: reasonOrderClosed, Params: map[string]any{"status": status}}},
	})
}

func refuseClosedCharges(ctx context.Context, orderID string) error {
	if crud.TransitionFromContext(ctx) != "" {
		return nil
	}
	exec, ok := framework.TxFromContext(ctx)
	if !ok {
		return fmt.Errorf("order totals: no transaction on context for order %s", orderID)
	}
	status, err := orderStatus(ctx, exec, orderID)
	if err != nil || !slices.Contains(closedOrderStatuses, status) {
		return err
	}
	var tax, shipping string
	if err := exec.QueryRowContext(ctx, `SELECT COALESCE(CAST(tax AS TEXT), '0'), COALESCE(CAST(shipping_cost AS TEXT), '0')
		FROM orders WHERE id = $1`, orderID).Scan(&tax, &shipping); err != nil {
		return fmt.Errorf("order totals: load charges of order %s: %w", orderID, err)
	}
	pre := crud.AuditPreImageSnakeFromContext(ctx)
	for _, charge := range [...]struct{ column, now string }{{"tax", tax}, {"shipping_cost", shipping}} {
		if pre == nil || !sameDecimal(pre[charge.column], charge.now) {
			return crud.NewValidationError(map[string][]schema.Violation{
				charge.column: {{Reason: reasonOrderClosed, Params: map[string]any{"status": status}}},
			})
		}
	}
	return nil
}

func orderStatus(ctx context.Context, exec *sql.Tx, orderID string) (string, error) {
	var status sql.NullString
	err := exec.QueryRowContext(ctx, `SELECT status FROM orders WHERE id = $1`, orderID).Scan(&status)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("order totals: load status of order %s: %w", orderID, err)
	}
	return status.String, nil
}

func sameDecimal(before any, now string) bool {
	text := "0"
	if before != nil {
		text = fmt.Sprint(before)
	}
	a, okA := new(big.Rat).SetString(text)
	b, okB := new(big.Rat).SetString(now)
	return okA && okB && a.Cmp(b) == 0
}

func recomputeOrderTotals(ctx context.Context, orderID string) error {
	exec, ok := framework.TxFromContext(ctx)
	if !ok {
		return fmt.Errorf("order totals: no transaction on context for order %s", orderID)
	}
	if _, err := exec.ExecContext(ctx, `UPDATE orders SET subtotal = subtotal WHERE id = $1`, orderID); err != nil {
		return fmt.Errorf("order totals: lock order %s: %w", orderID, err)
	}
	var taxText, shippingText string
	err := exec.QueryRowContext(ctx, `SELECT COALESCE(CAST(tax AS TEXT), '0'), COALESCE(CAST(shipping_cost AS TEXT), '0')
		FROM orders WHERE id = $1`, orderID).Scan(&taxText, &shippingText)
	if errors.Is(err, sql.ErrNoRows) {
		return nil // no such order: nothing to derive
	}
	if err != nil {
		return fmt.Errorf("order totals: load order %s: %w", orderID, err)
	}
	subtotal, err := sumOrderLines(ctx, exec, orderID)
	if err != nil {
		return err
	}
	total := new(big.Rat).Set(subtotal)
	for _, text := range []string{taxText, shippingText} {
		amount, ok := new(big.Rat).SetString(text)
		if !ok {
			return fmt.Errorf("order totals: order %s stores a charge that is not a decimal", orderID)
		}
		total.Add(total, amount)
	}
	subtotalText, totalText := subtotal.FloatString(4), total.FloatString(4)
	if err := refuseInexact(ctx, exec, map[string]string{"subtotal": subtotalText, "total": totalText}); err != nil {
		return err
	}
	if _, err := exec.ExecContext(ctx, `UPDATE orders SET subtotal = $1, total = $2 WHERE id = $3`, subtotalText, totalText, orderID); err != nil {
		return fmt.Errorf("order totals: recompute order %s: %w", orderID, err)
	}
	return nil
}

func sumOrderLines(ctx context.Context, exec *sql.Tx, orderID string) (*big.Rat, error) {
	rows, err := exec.QueryContext(ctx, `SELECT CAST(unit_price AS TEXT), quantity FROM order_items WHERE order_id = $1`, orderID)
	if err != nil {
		return nil, fmt.Errorf("order totals: load items of order %s: %w", orderID, err)
	}
	defer rows.Close()
	sum := new(big.Rat)
	for rows.Next() {
		var price sql.NullString
		var quantity int64
		if err := rows.Scan(&price, &quantity); err != nil {
			return nil, fmt.Errorf("order totals: read item of order %s: %w", orderID, err)
		}
		if !price.Valid {
			continue // an unpriced line counts as zero, as SUM skipped NULL
		}
		unit, ok := new(big.Rat).SetString(price.String)
		if !ok {
			return nil, fmt.Errorf("order totals: order %s has an item whose price is not a decimal", orderID)
		}
		sum.Add(sum, unit.Mul(unit, new(big.Rat).SetInt64(quantity)))
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("order totals: read items of order %s: %w", orderID, err)
	}
	return sum, nil
}

func refuseInexact(ctx context.Context, exec *sql.Tx, values map[string]string) error {
	for _, column := range slices.Sorted(maps.Keys(values)) {
		violation, refused := schema.SQLiteDecimalRefusal(schema.DecimalColumnType, values[column])
		if !refused {
			continue
		}
		var version string
		if err := exec.QueryRowContext(ctx, "SELECT version()").Scan(&version); err == nil && strings.Contains(strings.ToLower(version), "postgresql") {
			return nil
		}
		return crud.NewValidationError(map[string][]schema.Violation{column: {violation}})
	}
	return nil
}

func idFromRow(row map[string]any) string {
	if row == nil {
		return ""
	}
	id, _ := idFromKey(row, "id")
	return id
}

func orderIDFromRow(row map[string]any) string {
	if v, ok := idFromKey(row, "orderId"); ok {
		return v
	}
	v, _ := idFromKey(row, "order_id")
	return v
}

func idFromKey(row map[string]any, key string) (string, bool) {
	for _, k := range []string{key, snakeTwin(key)} {
		if v, present := row[k]; present {
			s, isString := v.(string)
			if !isString || s == "" {
				return "", false
			}
			return s, true
		}
	}
	return "", false
}

func snakeTwin(key string) string {
	out := make([]byte, 0, len(key)+4)
	for i := range len(key) {
		c := key[i]
		if c >= 'A' && c <= 'Z' {
			if i > 0 {
				out = append(out, '_')
			}
			c += 'a' - 'A'
		}
		out = append(out, c)
	}
	return string(out)
}
