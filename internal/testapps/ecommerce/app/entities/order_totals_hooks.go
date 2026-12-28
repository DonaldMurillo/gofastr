package entities

import (
	"context"

	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/experimental/needs"

	"github.com/DonaldMurillo/gofastr/internal/testapps/ecommerce/app/ordertotals"
)

var Needs *needs.App

func init() {
	registrars = append(registrars, registrar{order: 99, fn: func(app *framework.App) {
		Needs = needs.New(app, app.DB, app.Registry)
		ordertotals.Register(Needs)
		wireMail(app)
		app.WithSeed(Needs.Check)
		app.WithSeed(func(context.Context) error { return Needs.AddTool(app.MCP) })
	}})
}
