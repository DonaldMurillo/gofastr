// Package orderactions is what a customer can do with a stored order: place it again, or have its receipt mailed.
package orderactions

import (
	"context"
	"errors"

	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/experimental/needs"
)

var (
	reasonGone  = i18n.Define("shopfront.reorder.gone", "{{product}} is no longer for sale, so this order cannot be placed again.")
	reasonEmpty = i18n.Define("shopfront.reorder.empty", "This order has no items to order again.")
)

const conflict = 409

type pastOrder struct {
	CustomerName    string     `json:"customerName"`
	CustomerEmail   string     `json:"customerEmail"`
	CustomerPhone   *string    `json:"customerPhone"`
	ShippingAddress any        `json:"shippingAddress"`
	BillingAddress  any        `json:"billingAddress"`
	Items           []pastLine `json:"items"`
}

type pastLine struct {
	ProductID   string `json:"productId"`
	ProductName string `json:"productName"`
	Quantity    int64  `json:"quantity"`
}

type newOrder struct {
	CustomerName, CustomerEmail     string
	CustomerPhone                   *string
	ShippingAddress, BillingAddress any
}

type newLine struct {
	OrderID, ProductID string
	Quantity           int64
}

type againNeeds struct {
	Past  needs.Read[pastOrder]  `of:"orders" with:"items"`
	Order needs.Create[newOrder] `of:"orders"`
	Line  needs.Create[newLine]  `of:"order_items"`
}

// OrderAgain returns what places a copy of an order at today's prices and returns the new order's id.
func OrderAgain(n *needs.App) func(ctx context.Context, orderID string) (string, error) {
	return n.Action("order again", orderAgain)
}

func orderAgain(ctx context.Context, n againNeeds, id string) (string, error) {
	past, err := n.Past.One(ctx, id)
	if err != nil {
		return "", err
	}
	if len(past.Items) == 0 {
		return "", needs.Refuse(conflict, reasonEmpty)
	}
	made, err := n.Order.Row(ctx, newOrder{past.CustomerName, past.CustomerEmail, past.CustomerPhone, past.ShippingAddress, past.BillingAddress})
	if err != nil {
		return "", err
	}
	for _, l := range past.Items {
		_, err := n.Line.Row(ctx, newLine{OrderID: made, ProductID: l.ProductID, Quantity: l.Quantity})
		ve, refused := errors.AsType[*crud.ValidationError](err)
		if crud.IsNotFound(err) || refused && ve.Fields()["product_id"] != nil {
			return "", needs.Refuse(conflict, reasonGone, map[string]any{"product": l.ProductName})
		}
		if err != nil {
			return "", err
		}
	}
	return made, nil
}
