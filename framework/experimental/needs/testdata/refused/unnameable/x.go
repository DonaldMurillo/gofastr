// Package unnameable asks for another package's write set.
package unnameable

import (
	"github.com/DonaldMurillo/gofastr/framework/experimental/needs"
	"github.com/DonaldMurillo/gofastr/framework/experimental/needs/testdata/shop"
)

type row struct {
	Totals needs.Set[shop.totals] `of:"orders"`
}

var _ row
