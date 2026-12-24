// Package undeclared writes with a row that only reads.
package undeclared

import (
	"context"

	"github.com/DonaldMurillo/gofastr/framework/experimental/needs"
	"github.com/DonaldMurillo/gofastr/framework/experimental/needs/testdata/shop"
)

type row struct{ Order needs.Query[shop.Order] }

func Hook(ctx context.Context, n row, c needs.Change[shop.Order]) error {
	return n.Totals.Row(ctx, c.ID, struct{ Total string }{"0"})
}
