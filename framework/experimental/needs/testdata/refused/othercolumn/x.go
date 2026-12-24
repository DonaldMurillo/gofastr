// Package othercolumn writes a column its set does not name.
package othercolumn

import (
	"context"

	"github.com/DonaldMurillo/gofastr/framework/experimental/needs"
)

type totals struct{ Total string }

type row struct {
	Totals needs.Set[totals] `of:"orders"`
}

func Hook(ctx context.Context, n row, c needs.Change[totals]) error {
	return n.Totals.Row(ctx, c.ID, totals{Status: "paid"})
}
