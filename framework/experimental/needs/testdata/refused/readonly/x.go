// Package readonly writes through a read.
package readonly

import (
	"context"

	"github.com/DonaldMurillo/gofastr/framework/experimental/needs"
	"github.com/DonaldMurillo/gofastr/framework/experimental/needs/testdata/shop"
)

type row struct {
	Order needs.Read[shop.Order] `of:"orders"`
}

func Page(ctx context.Context, n row, id string) (shop.Order, error) {
	return shop.Order{}, n.Order.Row(ctx, id, shop.Order{Total: "0"})
}
