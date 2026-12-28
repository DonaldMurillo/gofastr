// Package fieldtypeswitch requires a switch on schema.FieldType or
// schema.AutoGenerate to name every constant or carry a default that
// decides what an unknown type means, so a new field type cannot fall
// through a switch unseen.
package fieldtypeswitch

import (
	"go/ast"
	"go/types"
	"sort"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/pathflow"
)

var Analyzer = &analysis.Analyzer{
	Name: "fieldtypeswitch",
	Doc:  "requires a switch on schema.FieldType to cover every constant or carry an explicit default",
	Run:  run,
}

var enumTypes = map[string]bool{
	"FieldType":    true,
	"AutoGenerate": true,
}

func run(pass *analysis.Pass) (any, error) {
	for _, f := range pass.Files {
		if pathflow.IsTestFile(pass, f) {
			continue
		}
		ast.Inspect(f, func(n ast.Node) bool {
			sw, ok := n.(*ast.SwitchStmt)
			if !ok || sw.Tag == nil {
				return true
			}
			named := enumNamed(pass, sw.Tag)
			if named == nil {
				return true
			}
			all := constantsOf(named)
			if len(all) == 0 {
				return true
			}
			covered, hasDefault := coverage(pass, sw)
			if hasDefault {
				return true
			}
			var missing []string
			for _, name := range all {
				if !covered[name] {
					missing = append(missing, name)
				}
			}
			if len(missing) == 0 {
				return true
			}
			pass.Reportf(sw.Pos(),
				"switch on %s handles %d of %d constants and has no default: %s would fall through silently. Name them, or add a default that decides what an unhandled type means",
				named.Obj().Name(), len(all)-len(missing), len(all), strings.Join(missing, ", "))
			return true
		})
	}
	return nil, nil
}

func enumNamed(pass *analysis.Pass, tag ast.Expr) *types.Named {
	tv, ok := pass.TypesInfo.Types[tag]
	if !ok {
		return nil
	}
	named, ok := tv.Type.(*types.Named)
	if !ok {
		return nil
	}
	obj := named.Obj()
	if obj == nil || obj.Pkg() == nil {
		return nil
	}
	if !enumTypes[obj.Name()] || obj.Pkg().Name() != "schema" {
		return nil
	}
	return named
}

func constantsOf(named *types.Named) []string {
	scope := named.Obj().Pkg().Scope()
	var out []string
	for _, name := range scope.Names() {
		c, ok := scope.Lookup(name).(*types.Const)
		if !ok || !c.Exported() {
			continue
		}
		if types.Identical(c.Type(), named) {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

func coverage(pass *analysis.Pass, sw *ast.SwitchStmt) (map[string]bool, bool) {
	covered := map[string]bool{}
	hasDefault := false
	for _, stmt := range sw.Body.List {
		cc, ok := stmt.(*ast.CaseClause)
		if !ok {
			continue
		}
		if cc.List == nil {
			hasDefault = true
			continue
		}
		for _, e := range cc.List {
			if obj, ok := pass.TypesInfo.Uses[identOf(e)]; ok {
				if c, isConst := obj.(*types.Const); isConst {
					covered[c.Name()] = true
				}
			}
		}
	}
	return covered, hasDefault
}

func identOf(e ast.Expr) *ast.Ident {
	switch v := e.(type) {
	case *ast.Ident:
		return v
	case *ast.SelectorExpr:
		return v.Sel
	}
	return &ast.Ident{}
}
