// Package converted turns a read into a write.
package converted

import (
	"context"

	"github.com/DonaldMurillo/gofastr/framework/experimental/needs"
	"github.com/DonaldMurillo/gofastr/framework/experimental/needs/testdata/shop"
)

type row struct {
	Order needs.Read[shop.Order] `of:"orders"`
}

func Page(ctx context.Context, n row, id string) error {
	return needs.Set[shop.Order](n.Order).Row(ctx, id, shop.Order{})
}
