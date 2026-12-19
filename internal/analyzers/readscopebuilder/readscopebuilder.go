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
	Doc:  "report framework/crud code reading Exposure.ReadScope, ReadScope.Filter, ReadScope.Unrestricted, or using entityReadScope outside the read_scope helpers",
	Run:  run,
}

const (
	crudSuffix   = "/framework/crud"
	entitySuffix = "/framework/entity"
)

type scopeRole int

const (
	roleOther scopeRole = iota
	roleEntityReadScope
	roleReadScopeFilters
	roleReadScopeUnrestricted
	roleReadScopeAllowsRecord
)

func run(pass *analysis.Pass) (any, error) {
	if !strings.HasSuffix(pass.Pkg.Path(), crudSuffix) {
		return nil, nil
	}
	for _, file := range pass.Files {
		if pathflow.InTestFile(pass, file) {
			continue
		}
		checkFile(pass, file)
	}
	return nil, nil
}

func checkFile(pass *analysis.Pass, file *ast.File) {
	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			if d.Body != nil {
				inspectNode(pass, d.Body, roleOf(pass, d))
			}
		case *ast.GenDecl:
			inspectNode(pass, d, roleOther)
		}
	}
}

func roleOf(pass *analysis.Pass, fn *ast.FuncDecl) scopeRole {
	if fn.Recv == nil {
		switch fn.Name.Name {
		case "entityReadScope":
			return roleEntityReadScope
		case "readScopeFilters":
			return roleReadScopeFilters
		case "readScopeUnrestricted":
			return roleReadScopeUnrestricted
		}
		return roleOther
	}
	if fn.Name.Name == "readScopeAllowsRecord" && isCrudHandlerRecv(pass, fn) {
		return roleReadScopeAllowsRecord
	}
	return roleOther
}

func isCrudHandlerRecv(pass *analysis.Pass, fn *ast.FuncDecl) bool {
	if fn.Recv == nil || len(fn.Recv.List) == 0 {
		return false
	}
	t := unwrapAliasAndPtr(pass.TypesInfo.TypeOf(fn.Recv.List[0].Type))
	named, ok := t.(*types.Named)
	return ok && named.Obj() != nil && named.Obj().Name() == "CrudHandler" && named.Obj().Pkg() == pass.Pkg
}

func inspectNode(pass *analysis.Pass, root ast.Node, role scopeRole) {
	ast.Inspect(root, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.SelectorExpr:
			checkSelector(pass, role, x)
		case *ast.CallExpr:
			checkConversion(pass, x)
		case *ast.Ident:
			checkEntityReadScopeUse(pass, role, x)
		}
		return true
	})
}

func checkConversion(pass *analysis.Pass, call *ast.CallExpr) {
	if len(call.Args) != 1 {
		return
	}
	tv, ok := pass.TypesInfo.Types[call.Fun]
	if !ok || !tv.IsType() {
		return
	}
	argType := pass.TypesInfo.TypeOf(call.Args[0])
	for _, target := range []string{"ExposureConfig", "ReadScopeConfig"} {
		if isEntityType(argType, target) && !isEntityType(tv.Type, target) {
			pass.Reportf(call.Pos(), "converting %s to another type bypasses readscopebuilder", target)
		}
	}
}

func checkSelector(pass *analysis.Pass, role scopeRole, sel *ast.SelectorExpr) {
	owner := fieldOwnerType(pass, sel)
	switch sel.Sel.Name {
	case "ReadScope":
		if isEntityType(owner, "ExposureConfig") && role != roleEntityReadScope {
			pass.Reportf(sel.Pos(), "ReadScope must be read through entityReadScope/readScopeFilters")
		}
	case "Filter":
		if isEntityType(owner, "ReadScopeConfig") && role != roleReadScopeFilters && role != roleReadScopeAllowsRecord {
			pass.Reportf(sel.Pos(), "ReadScope.Filter must be built only by readScopeFilters (or evaluated by readScopeAllowsRecord)")
		}
	case "Unrestricted":
		if isEntityType(owner, "ReadScopeConfig") && role != roleReadScopeUnrestricted {
			pass.Reportf(sel.Pos(), "ReadScope.Unrestricted must be checked only by readScopeUnrestricted")
		}
	}
}

func fieldOwnerType(pass *analysis.Pass, sel *ast.SelectorExpr) types.Type {
	if s := pass.TypesInfo.Selections[sel]; s != nil && s.Kind() == types.FieldVal {
		return walkSelectionOwner(s.Recv(), s.Index())
	}
	return pass.TypesInfo.TypeOf(sel.X)
}

func walkSelectionOwner(recv types.Type, index []int) types.Type {
	cur := recv
	for i := 0; i < len(index)-1; i++ {
		st, ok := unwrapAliasAndPtr(cur).Underlying().(*types.Struct)
		if !ok || index[i] >= st.NumFields() {
			return cur
		}
		cur = st.Field(index[i]).Type()
	}
	return cur
}

func checkEntityReadScopeUse(pass *analysis.Pass, role scopeRole, id *ast.Ident) {
	if id.Name != "entityReadScope" {
		return
	}
	fn, ok := pass.TypesInfo.Uses[id].(*types.Func)
	if !ok || fn.Pkg() != pass.Pkg {
		return
	}
	sig, ok := fn.Type().(*types.Signature)
	if !ok || sig.Recv() != nil {
		return
	}
	switch role {
	case roleReadScopeFilters, roleReadScopeUnrestricted, roleReadScopeAllowsRecord:
		return
	}
	pass.Reportf(id.Pos(), "entityReadScope may only be used by readScopeFilters, readScopeUnrestricted, or readScopeAllowsRecord")
}

func unwrapAliasAndPtr(t types.Type) types.Type {
	for t != nil {
		u := types.Unalias(t)
		if p, ok := u.(*types.Pointer); ok {
			t = p.Elem()
			continue
		}
		return u
	}
	return nil
}

func isEntityType(t types.Type, typeName string) bool {
	named, ok := unwrapAliasAndPtr(t).(*types.Named)
	if !ok || named.Obj() == nil || named.Obj().Pkg() == nil {
		return false
	}
	return named.Obj().Name() == typeName && strings.HasSuffix(named.Obj().Pkg().Path(), entitySuffix)
}
