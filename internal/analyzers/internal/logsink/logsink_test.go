package logsink_test

import (
	"go/ast"
	"go/types"
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/logsink"
)

func describe(pass *analysis.Pass, call *ast.CallExpr, shapes []logsink.Shape) string {
	for _, shape := range shapes {
		if !shape.Matches(pass, call) {
			continue
		}
		var args []string
		for _, a := range shape.Args(call) {
			args = append(args, types.ExprString(a))
		}
		return shape.Name + " <" + strings.Join(args, ", ") + ">"
	}
	return ""
}

func probe(name string, shapesFor func(*analysis.Pass) []logsink.Shape) *analysis.Analyzer {
	return &analysis.Analyzer{
		Name: name,
		Doc:  "reports the log sink shape each call matches and the arguments that shape names",
		Run: func(pass *analysis.Pass) (any, error) {
			shapes := shapesFor(pass)
			for _, f := range pass.Files {
				ast.Inspect(f, func(n ast.Node) bool {
					if call, ok := n.(*ast.CallExpr); ok {
						if got := describe(pass, call, shapes); got != "" {
							pass.Reportf(call.Pos(), "%s", got)
						}
					}
					return true
				})
			}
			return nil, nil
		},
	}
}

func TestShapesMatchLogSinksAndNameTheirValues(t *testing.T) {
	for name, shapesFor := range map[string]func(*analysis.Pass) []logsink.Shape{
		"perpass": logsink.ForPass,
		"shared":  func(*analysis.Pass) []logsink.Shape { return logsink.Shapes },
	} {
		t.Run(name, func(t *testing.T) {
			analysistest.Run(t, analysistest.TestData(), probe("logsink"+name, shapesFor), "sinks")
		})
	}
}
