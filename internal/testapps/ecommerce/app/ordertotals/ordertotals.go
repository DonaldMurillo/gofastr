// Package ordertotals derives every order's money; each function's second parameter lists what it may touch (needs.md).
package ordertotals

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"slices"

	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/experimental/needs"
)

var (
	reasonNotForSale  = i18n.Define("shopfront.orders.not_for_sale", "is not for sale")
	reasonOrderClosed = i18n.Define("shopfront.orders.closed", "cannot change: the order is {{status}}")
)

var closedStatuses = []string{"shipped", "delivered", "cancelled", "refunded"}

func Register(n *needs.App) {
	n.AfterCreate("orders", orderCreated)
	n.AfterUpdate("orders", orderUpdated)
	n.AfterCreate("order_items", lineWritten)
	n.AfterUpdate("order_items", lineWritten)
	n.AfterDelete("order_items", lineDeleted)
}

type orderNeeds struct {
	Order  needs.Query[storedOrder]
	Lines  needs.Query[storedLine]
	Totals needs.Set[orderTotals] `of:"orders"`
}

type lineNeeds struct {
	Catalog needs.Query[catalogPrice]
	Price   needs.Set[linePrice] `of:"order_items"`
	Parent  orderNeeds
}

type storedOrder struct {
	Status            *string
	Tax, ShippingCost string
}

func (storedOrder) SQL() string {
	return `SELECT status, COALESCE(CAST(tax AS TEXT), '0') AS tax, COALESCE(CAST(shipping_cost AS TEXT), '0') AS shipping_cost
		FROM orders WHERE id = $1`
}

type storedLine struct {
	UnitPrice *string
	Quantity  int64
}

func (storedLine) SQL() string {
	return `SELECT CAST(unit_price AS TEXT) AS unit_price, quantity FROM order_items WHERE order_id = $1`
}

type catalogPrice struct {
	Price, Name string
	Quantity    int64
	OnSale      bool
}

func (catalogPrice) SQL() string {
	return `SELECT CAST(products.price AS TEXT) AS price, products.name, order_items.quantity,
			products.status = 'active' AND products.deleted_at IS NULL AS on_sale
		FROM order_items JOIN products ON products.id = order_items.product_id
		WHERE order_items.id = $1`
}

type orderTotals struct{ Subtotal, Total string }

type linePrice struct{ UnitPrice, TotalPrice, ProductName string }

type order struct {
	Tax          *string `json:"tax"`
	ShippingCost *string `json:"shippingCost"`
}

type line struct {
	OrderID string `json:"orderId"`
}

func orderCreated(ctx context.Context, n orderNeeds, c needs.Change[order]) error {
	_, err := recompute(ctx, n, c.ID)
	return err
}

func orderUpdated(ctx context.Context, n orderNeeds, c needs.Change[order]) error {
	now, err := recompute(ctx, n, c.ID)
	if err != nil || c.Move != "" || !now.closed() {
		return err
	}
	if c.Was == nil || !sameDecimal(c.Was.Tax, now.Tax) {
		return now.refuse("tax")
	}
	if !sameDecimal(c.Was.ShippingCost, now.ShippingCost) {
		return now.refuse("shipping_cost")
	}
	return nil
}

func lineWritten(ctx context.Context, n lineNeeds, c needs.Change[line]) error {
	if err := priceLine(ctx, n, c.ID); err != nil {
		return err
	}
	if c.Was != nil && c.Was.OrderID != "" && c.Was.OrderID != c.Row.OrderID {
		if err := recomputeOpen(ctx, n.Parent, c.Was.OrderID); err != nil {
			return err
		}
	}
	return recomputeOpen(ctx, n.Parent, c.Row.OrderID)
}

func lineDeleted(ctx context.Context, n orderNeeds, c needs.Change[line]) error {
	if c.Was == nil {
		return errors.New("order totals: the deleted line's row is unknown")
	}
	return recomputeOpen(ctx, n, c.Was.OrderID)
}

func priceLine(ctx context.Context, n lineNeeds, id string) error {
	product, found, err := n.Catalog.One(ctx, id)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("order pricing: line %s names no product", id)
	}
	if !product.OnSale {
		return refusal("product_id", schema.Violation{Reason: reasonNotForSale})
	}
	unit, ok := new(big.Rat).SetString(product.Price)
	if !ok || unit.Sign() < 0 || product.Quantity < 1 {
		return errors.New("order pricing: invalid stored price or quantity")
	}
	total := new(big.Rat).Mul(unit, new(big.Rat).SetInt64(product.Quantity))
	return n.Price.Row(ctx, id, linePrice{UnitPrice: unit.FloatString(4), TotalPrice: total.FloatString(4), ProductName: product.Name})
}

func recomputeOpen(ctx context.Context, n orderNeeds, id string) error {
	if id == "" {
		return errors.New("order totals: the line carries no order id")
	}
	now, err := recompute(ctx, n, id)
	if err != nil || !now.closed() {
		return err
	}
	return now.refuse("order_id")
}

func recompute(ctx context.Context, n orderNeeds, id string) (now storedOrder, err error) {
	if found, err := n.Totals.Lock(ctx, id); err != nil || !found {
		return now, err
	}
	now, _, err = n.Order.One(ctx, id)
	if err != nil {
		return now, err
	}
	lines, err := n.Lines.All(ctx, id)
	if err != nil {
		return now, err
	}
	subtotal := new(big.Rat)
	for _, l := range lines {
		if l.UnitPrice == nil {
			continue
		}
		unit, ok := new(big.Rat).SetString(*l.UnitPrice)
		if !ok {
			return now, fmt.Errorf("order totals: order %s has a line whose price is not a decimal", id)
		}
		subtotal.Add(subtotal, unit.Mul(unit, new(big.Rat).SetInt64(l.Quantity)))
	}
	total := new(big.Rat).Set(subtotal)
	for _, charge := range []string{now.Tax, now.ShippingCost} {
		amount, ok := new(big.Rat).SetString(charge)
		if !ok {
			return now, fmt.Errorf("order totals: order %s stores a charge that is not a decimal", id)
		}
		total.Add(total, amount)
	}
	return now, n.Totals.Row(ctx, id, orderTotals{Subtotal: subtotal.FloatString(4), Total: total.FloatString(4)})
}

func (o storedOrder) closed() bool {
	return o.Status != nil && slices.Contains(closedStatuses, *o.Status)
}

func (o storedOrder) refuse(column string) error {
	return refusal(column, schema.Violation{Reason: reasonOrderClosed, Params: map[string]any{"status": *o.Status}})
}

func refusal(column string, why schema.Violation) error {
	return crud.NewValidationError(map[string][]schema.Violation{column: {why}})
}

func sameDecimal(before *string, now string) bool {
	text := "0"
	if before != nil {
		text = *before
	}
	a, okA := new(big.Rat).SetString(text)
	b, okB := new(big.Rat).SetString(now)
	return okA && okB && a.Cmp(b) == 0
}
