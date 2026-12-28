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
	Lines needs.Query[mailedLine]
	Mail  needs.Send[Mail]
}

// mailedLine is a line with its order. A sending job has no transaction, so
// two queries could read the lines and the total on two sides of an edit.
type mailedLine struct {
	Email, OrderNumber, Total string
	ProductName, TotalPrice   string
	Quantity                  int64
}

func (mailedLine) SQL() string {
	return `SELECT auth_users.email, orders.order_number, CAST(orders.total AS TEXT) AS total,
			COALESCE(order_items.product_name, '') AS product_name, CAST(order_items.total_price AS TEXT) AS total_price, order_items.quantity
		FROM orders JOIN auth_users ON auth_users.id = orders.user_id JOIN order_items ON order_items.order_id = orders.id
		WHERE orders.id = $1 ORDER BY order_items.created_at, order_items.id`
}

// mailReceipt mails nothing for an order that is gone or has no items, whose page has no button either.
func mailReceipt(ctx context.Context, n mailNeeds, m receiptMail) error {
	lines, err := n.Lines.All(ctx, m.OrderID)
	if err != nil || len(lines) == 0 {
		return err
	}
	order := lines[0]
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
