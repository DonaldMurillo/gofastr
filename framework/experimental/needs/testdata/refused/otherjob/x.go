// Package otherjob queues a payload its row does not name.
package otherjob

import (
	"context"

	"github.com/DonaldMurillo/gofastr/framework/experimental/needs"
	"github.com/DonaldMurillo/gofastr/framework/experimental/needs/testdata/shop"
)

type row struct{ Bill needs.Enqueue[shop.Bill] }

func Queue(ctx context.Context, n row) error { return n.Bill.Put(ctx, shop.Order{}) }
