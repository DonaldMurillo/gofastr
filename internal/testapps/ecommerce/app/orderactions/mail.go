package orderactions

import (
	"context"
	"fmt"
	"strings"

	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/framework/experimental/needs"
)

var (
	mailSubject = i18n.Define("shopfront.receipt_mail.subject", "Your receipt for order {{order}}")
	mailTotal   = i18n.Define("shopfront.receipt_mail.total", "Total: {{total}}")
)

// Mail is one message; the app registers what delivers it.
type Mail struct{ To, Subject, Text string }

type receiptMail struct{ OrderID string }

func (m receiptMail) Key() string { return m.OrderID }

type askNeeds struct {
	Order needs.Read[struct{}] `of:"orders"`
	Later needs.Enqueue[receiptMail]
}

// MailReceipt returns what queues an order's receipt for the account that placed it.
func MailReceipt(n *needs.App) func(ctx context.Context, orderID string) (string, error) {
	n.Job("mail receipt", mailReceipt)
	return n.Action("mail receipt", func(ctx context.Context, n askNeeds, id string) (string, error) {
		if _, err := n.Order.One(ctx, id); err != nil {
			return "", err
		}
		return id, n.Later.Put(ctx, receiptMail{id})
	})
}

type mailNeeds struct {
	Order needs.Query[mailedOrder]
	Lines needs.Query[mailedLine]
	Mail  needs.Send[Mail]
}

type mailedOrder struct{ Email, OrderNumber, Total string }

func (mailedOrder) SQL() string {
	return `SELECT auth_users.email, orders.order_number, CAST(orders.total AS TEXT) AS total
		FROM orders JOIN auth_users ON auth_users.id = orders.user_id WHERE orders.id = $1`
}

type mailedLine struct {
	ProductName, TotalPrice string
	Quantity                int64
}

func (mailedLine) SQL() string {
	return `SELECT COALESCE(product_name, '') AS product_name, CAST(total_price AS TEXT) AS total_price, quantity
		FROM order_items WHERE order_id = $1 ORDER BY created_at, id`
}

func mailReceipt(ctx context.Context, n mailNeeds, m receiptMail) error {
	order, found, err := n.Order.One(ctx, m.OrderID)
	if err != nil || !found {
		return err
	}
	lines, err := n.Lines.All(ctx, m.OrderID)
	if err != nil {
		return err
	}
	var text strings.Builder
	for _, l := range lines {
		fmt.Fprintf(&text, "%d x %s: %s\n", l.Quantity, l.ProductName, money(ctx, l.TotalPrice))
	}
	text.WriteString(mailTotal.Text(ctx, map[string]any{"total": money(ctx, order.Total)}))
	return n.Mail.Now(ctx, Mail{To: order.Email, Subject: mailSubject.Text(ctx, map[string]any{"order": order.OrderNumber}), Text: text.String()})
}

func money(ctx context.Context, amount string) string {
	if text, ok := i18n.Decimal(ctx, amount, i18n.MinFraction(2)); ok {
		return text
	}
	return amount
}
