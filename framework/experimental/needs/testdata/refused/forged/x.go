// Package forged builds a capability by hand.
package forged

import "github.com/DonaldMurillo/gofastr/framework/experimental/needs"

type totals struct{ Total string }

var _ = needs.Set[totals]{lent: nil}
