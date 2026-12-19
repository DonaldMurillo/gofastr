// Package readscopebuilder keeps framework/crud building ReadScope predicates
// only through readScopeFilters and evaluating them through readScopeAllowsRecord.
package readscopebuilder

import (
	"go/ast"
	"go/types"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/pathflow"
)

var Analyzer = &analysis.Analyzer{
	Name: "readscopebuilder",
	Doc:  "report framework/crud code reading Exposure.ReadScope or ReadScope.Filter outside readScopeFilters and readScopeAllowsRecord",
	Run:  run,
}

const (
	crudSuffix   = "/framework/crud"
	entitySuffix = "/framework/entity"
)

func run(pass *analysis.Pass) (any, error) {
	if !strings.HasSuffix(pass.Pkg.Path(), crudSuffix) {
		return nil, nil
	}
	for _, file := range pass.Files {
		if pathflow.InTestFile(pass, file) {
			continue
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			checkFunc(pass, fn)
		}
	}
	return nil, nil
}

func checkFunc(pass *analysis.Pass, fn *ast.FuncDecl) {
	name := fn.Name.Name
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.SelectorExpr:
			checkSelector(pass, name, x)
		case *ast.CallExpr:
			checkCall(pass, name, x)
		}
		return true
	})
}

func checkSelector(pass *analysis.Pass, fnName string, sel *ast.SelectorExpr) {
	if sel.Sel.Name == "ReadScope" && isEntityType(pass.TypesInfo.TypeOf(sel.X), "ExposureConfig") {
		if fnName != "entityReadScope" {
			pass.Reportf(sel.Pos(), "ReadScope must be read through entityReadScope/readScopeFilters, not directly in %s", fnName)
		}
		return
	}
	if sel.Sel.Name == "Filter" && isEntityType(pass.TypesInfo.TypeOf(sel.X), "ReadScopeConfig") {
		if fnName != "readScopeFilters" && fnName != "readScopeAllowsRecord" {
			pass.Reportf(sel.Pos(), "ReadScope.Filter must be built only by readScopeFilters (or evaluated by readScopeAllowsRecord), not in %s", fnName)
		}
	}
}

func checkCall(pass *analysis.Pass, fnName string, call *ast.CallExpr) {
	id, ok := ast.Unparen(call.Fun).(*ast.Ident)
	if !ok || id.Name != "entityReadScope" {
		return
	}
	switch fnName {
	case "readScopeFilters", "readScopeUnrestricted", "readScopeAllowsRecord":
		return
	}
	pass.Reportf(call.Pos(), "entityReadScope may only be called by readScopeFilters, readScopeUnrestricted, or readScopeAllowsRecord, not in %s", fnName)
}

func isEntityType(t types.Type, typeName string) bool {
	if t == nil {
		return false
	}
	if p, ok := t.(*types.Pointer); ok {
		t = p.Elem()
	}
	named, ok := t.(*types.Named)
	if !ok || named.Obj() == nil || named.Obj().Pkg() == nil {
		return false
	}
	return named.Obj().Name() == typeName && strings.HasSuffix(named.Obj().Pkg().Path(), entitySuffix)
}
