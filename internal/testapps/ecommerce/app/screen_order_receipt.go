package main

import (
	"context"
	"database/sql"
	"strconv"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/entityui"
	"github.com/DonaldMurillo/gofastr/framework/ui"

	"github.com/DonaldMurillo/gofastr/internal/testapps/ecommerce/app/entities"
	"github.com/DonaldMurillo/gofastr/internal/testapps/ecommerce/app/ordertotals"
)

var (
	receiptTitle    = i18n.Define("shopfront.receipt.title", "Receipt")
	receiptAbout    = i18n.Define("shopfront.receipt.about", "What this order costs, line by line")
	receiptView     = i18n.Define("shopfront.receipt.view", "View receipt")
	receiptBack     = i18n.Define("shopfront.receipt.back", "Back to the order")
	receiptOrder    = i18n.Define("shopfront.receipt.order", "Order")
	receiptCustomer = i18n.Define("shopfront.receipt.customer", "Customer")
	receiptLines    = i18n.Define("shopfront.receipt.lines", "Items in this order")
)

var (
	receiptItem     = i18n.Define("shopfront.receipt.item", "Item")
	receiptQuantity = i18n.Define("shopfront.receipt.quantity", "Quantity")
	receiptPrice    = i18n.Define("shopfront.receipt.price", "Price")
	receiptAmount   = i18n.Define("shopfront.receipt.amount", "Amount")
	receiptSubtotal = i18n.Define("shopfront.receipt.subtotal", "Subtotal")
	receiptTax      = i18n.Define("shopfront.receipt.tax", "Tax")
	receiptShipping = i18n.Define("shopfront.receipt.shipping", "Shipping")
	receiptTotal    = i18n.Define("shopfront.receipt.total", "Total")
	receiptEmpty    = i18n.Define("shopfront.receipt.empty", "This order has no items yet.")
)

type OrderReceiptScreen struct {
	component.ContextOnly
	load    func(ctx context.Context, orderID string) (ordertotals.Receipt, error)
	id      string
	receipt ordertotals.Receipt
}

func (s *OrderReceiptScreen) SetParams(p map[string]string)          { s.id = p["id"] }
func (s *OrderReceiptScreen) ScreenTitle(ctx context.Context) string { return receiptTitle.Text(ctx) }
func (s *OrderReceiptScreen) ScreenDescription(ctx context.Context) string {
	return receiptAbout.Text(ctx)
}
func (s *OrderReceiptScreen) ScreenType() app.ScreenType { return app.ScreenPage }

func (s *OrderReceiptScreen) Load(ctx context.Context) (err error) {
	s.receipt, err = s.load(ctx, s.id)
	if crud.IsNotFound(err) {
		return app.ErrNotFound
	}
	return err
}

func (s *OrderReceiptScreen) RenderCtx(ctx context.Context) render.HTML {
	r := s.receipt
	money := func(amount string) string {
		text, ok := i18n.Decimal(ctx, amount, i18n.MinFraction(2))
		if !ok {
			return amount
		}
		return text
	}
	fact := func(label i18n.Phrase, value string) ui.DetailItem {
		return ui.DetailItem{Label: label.Text(ctx), Value: render.Text(value)}
	}
	lines := ui.EmptyState(ui.EmptyStateConfig{Title: receiptEmpty.Text(ctx), Compact: true})
	if len(r.Items) > 0 {
		lines = ui.DataTable(ui.DataTableConfig{Caption: receiptLines.Text(ctx), Responsive: ui.ResponsiveCards}, r.Items,
			ui.TextColumn(ui.Column{Header: receiptItem.Text(ctx), RowHeader: true, Wrap: true}, func(l ordertotals.ReceiptLine) string { return l.ProductName }),
			ui.TextColumn(ui.Column{Header: receiptQuantity.Text(ctx), Align: "end"}, func(l ordertotals.ReceiptLine) string { return strconv.FormatInt(l.Quantity, 10) }),
			ui.TextColumn(ui.Column{Header: receiptPrice.Text(ctx), Align: "end"}, func(l ordertotals.ReceiptLine) string { return money(l.UnitPrice) }),
			ui.TextColumn(ui.Column{Header: receiptAmount.Text(ctx), Align: "end"}, func(l ordertotals.ReceiptLine) string { return money(l.TotalPrice) }),
		)
	}
	return ui.Stack(ui.StackConfig{Gap: ui.GapXL},
		html.Heading(html.HeadingConfig{Level: 1}, render.Text(receiptTitle.Text(ctx))),
		placedNotice(ctx),
		ui.DetailList(ui.DetailListConfig{Items: []ui.DetailItem{
			fact(receiptOrder, r.OrderNumber), fact(receiptCustomer, r.CustomerName)}}),
		lines,
		ui.DetailList(ui.DetailListConfig{Spread: true, Items: []ui.DetailItem{
			fact(receiptSubtotal, money(r.Subtotal)), fact(receiptTax, money(r.Tax)),
			fact(receiptShipping, money(r.ShippingCost)), fact(receiptTotal, money(r.Total))}}),
		s.actions(ctx),
		ui.Link(ui.LinkConfig{Href: "/orders/" + s.id, Text: receiptBack.Text(ctx)}),
	)
}

type receiptLink struct {
	component.ContextOnly
	orderID string
}

func (l receiptLink) RenderCtx(ctx context.Context) render.HTML {
	return ui.Link(ui.LinkConfig{Href: "/orders/" + l.orderID + "/receipt", Text: receiptView.Text(ctx)})
}

func init() {
	screenRegistrars = append(screenRegistrars, screenRegistrar{order: 99, fn: func(fwApp *framework.App, site *app.App, _ *sql.DB) {
		invalidateScreensOnWrite(fwApp, "/api/order_items", "*")
		site.Register("/orders/:id/receipt", &OrderReceiptScreen{load: ordertotals.ReceiptPage(entities.Needs)}, appLayout)
		mountOrderActions(fwApp.Router(), entities.Needs)
	}})
	appExtensions.Entities = map[string]entityui.Extension{"orders": {Side: []entityui.SidePanel{{
		Key:   "receipt",
		Title: receiptTitle,
		Build: func(rc entityui.RecordContext) (component.Component, error) {
			return receiptLink{orderID: rc.Record.ID}, nil
		},
	}}}}
}
