package ordertotals

import (
	"context"

	"github.com/DonaldMurillo/gofastr/framework/experimental/needs"
)

type Receipt struct {
	OrderNumber  string        `json:"orderNumber"`
	CustomerName string        `json:"customerName"`
	Subtotal     string        `json:"subtotal"`
	Tax          string        `json:"tax"`
	ShippingCost string        `json:"shippingCost"`
	Total        string        `json:"total"`
	Items        []ReceiptLine `json:"items"`
}

type ReceiptLine struct {
	ProductName string `json:"productName"`
	Quantity    int64  `json:"quantity"`
	UnitPrice   string `json:"unitPrice"`
	TotalPrice  string `json:"totalPrice"`
}

type receiptNeeds struct {
	Order needs.Read[Receipt] `of:"orders" with:"items"`
}

func ReceiptPage(n *needs.App) func(ctx context.Context, orderID string) (Receipt, error) {
	return n.Page("/orders/:id/receipt", func(ctx context.Context, n receiptNeeds, id string) (Receipt, error) {
		return n.Order.One(ctx, id)
	})
}
