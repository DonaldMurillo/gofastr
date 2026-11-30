// Package quoteident reports every use of core/query.QuoteIdent outside
// core/query and _test.go files. Quote a declared SQL name with
// query.QuoteFolded, which names what AutoMigrate created; a name read
// back from the database catalog carries //gofastr:allow(quoteident) <why>.
package quoteident

import (
	"go/token"
	"go/types"
	"slices"

	"golang.org/x/tools/go/analysis"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/pathflow"
)

var Analyzer = &analysis.Analyzer{
	Name: "quoteident",
	Doc:  "forbids query.QuoteIdent outside core/query; quote declared SQL names with query.QuoteFolded, which names what AutoMigrate created",
	Run:  run,
}

const queryPkg = "github.com/DonaldMurillo/gofastr/core/query"

func run(pass *analysis.Pass) (any, error) {
	if pass.Pkg.Path() == queryPkg {
		return nil, nil
	}
	var uses []token.Pos
	for id, obj := range pass.TypesInfo.Uses {
		fn, ok := obj.(*types.Func)
		if !ok || fn.Name() != "QuoteIdent" || fn.Pkg() == nil || fn.Pkg().Path() != queryPkg {
			continue
		}
		if !pathflow.InTestFile(pass, id) {
			uses = append(uses, id.Pos())
		}
	}
	slices.Sort(uses)
	for _, pos := range uses {
		pass.Reportf(pos,
			"query.QuoteIdent keeps the name's case, but AutoMigrate creates names folded: quote a declared name with query.QuoteFolded; a name read back from the catalog carries //gofastr:allow(quoteident) <why>")
	}
	return nil, nil
}
