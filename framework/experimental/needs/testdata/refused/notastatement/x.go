// Package notastatement asks for a query with no statement.
package notastatement

import "github.com/DonaldMurillo/gofastr/framework/experimental/needs"

type row struct{ Order needs.Query[string] }

var _ row
