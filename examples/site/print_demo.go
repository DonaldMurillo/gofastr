package main

import (
	"fmt"
	"net/http"

	"github.com/DonaldMurillo/gofastr/battery/print"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/framework"
)

func registerPrintDemos(fwApp *framework.App) {
	invoice := func(r *http.Request) (component.Component, error) {
		return printInvoiceDemo{id: router.Param(r, "id")}, nil
	}
	pb := print.New(print.Config{DefaultAccess: print.Public, AppCSSURL: "/__gofastr/app.css"}).
		Document(print.Document{Name: "demo-invoice", Path: "/invoice/{id}", Title: "Invoice", Build: invoice}).
		Document(print.Document{
			Name: "demo-receipt", Path: "/receipt", Title: "Receipt",
			Page:  (&print.PageConfig{Size: print.Custom, CustomWidth: "80mm", CustomHeight: "auto", Margin: print.MM(4)}).Ptr(),
			Build: func(*http.Request) (component.Component, error) { return printReceiptDemo{}, nil },
		}).
		Document(print.Document{Name: "demo-statement", Path: "/statement/{id}", Title: "Statement", Access: print.RequireAuth, Build: invoice})
	_ = pb.RegisterRoutes(fwApp.Router())
}

type printInvoiceDemo struct{ id string }

func (d printInvoiceDemo) Render() render.HTML {
	id := render.Escape(d.id)
	//gofastr:allow(GOFASTR1403) id is render.Escape output
	return render.HTML(fmt.Sprintf(`
<header>
  <h1>Invoice %s</h1>
  <p>GoFastr, Inc. · 123 Demo Street · billing@example.com</p>
</header>
<table>
  <thead><tr><th>Item</th><th>Qty</th><th>Price</th></tr></thead>
  <tbody>
    <tr><td>Widget Pro license</td><td>2</td><td>$49.00</td></tr>
    <tr><td>Priority support (1 yr)</td><td>1</td><td>$120.00</td></tr>
  </tbody>
  <tfoot><tr><th>Total</th><th></th><th>$218.00</th></tr></tfoot>
</table>
<p class="avoid-break">Thank you for your business.</p>`, id))
}

type printReceiptDemo struct{}

func (printReceiptDemo) Render() render.HTML {
	return render.HTML(`
<h1>Receipt</h1>
<p>GoFastr Cafe</p>
<table>
  <tbody>
    <tr><td>Espresso</td><td>$3.00</td></tr>
    <tr><td>Croissant</td><td>$4.50</td></tr>
  </tbody>
  <tfoot><tr><th>Total</th><th>$7.50</th></tr></tfoot>
</table>
<p>Thanks, and come again!</p>`)
}
