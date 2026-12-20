// Package readscopebuilder keeps framework/crud building ReadScope predicates
// only through readScopeFilters and evaluating them through readScopeAllowsRecord.
package readscopebuilder

import (
	"go/ast"
	"go/token"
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
				inspectNode(pass, d.Body, roleOf(pass, d), funcResults(pass, d))
			}
		case *ast.GenDecl:
			inspectNode(pass, d, roleOther, nil)
		}
	}
}

func funcResults(pass *analysis.Pass, fn *ast.FuncDecl) *types.Tuple {
	obj, ok := pass.TypesInfo.Defs[fn.Name].(*types.Func)
	if !ok {
		return nil
	}
	sig, ok := obj.Type().(*types.Signature)
	if !ok {
		return nil
	}
	return sig.Results()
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

func inspectNode(pass *analysis.Pass, root ast.Node, role scopeRole, results *types.Tuple) {
	ast.Inspect(root, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.FuncLit:
			if x.Body != nil {
				litResults := funcLitResults(pass, x)
				inspectNode(pass, x.Body, role, litResults)
			}
			return false
		case *ast.SelectorExpr:
			checkSelector(pass, role, x)
		case *ast.CallExpr:
			checkConversion(pass, x)
			checkCallArgs(pass, x)
		case *ast.AssignStmt:
			checkAssign(pass, x)
		case *ast.ValueSpec:
			checkValueSpec(pass, x)
		case *ast.ReturnStmt:
			checkReturn(pass, x, results)
		case *ast.Ident:
			checkEntityReadScopeUse(pass, role, x)
			checkGenericInstantiation(pass, x)
		}
		return true
	})
}

func funcLitResults(pass *analysis.Pass, lit *ast.FuncLit) *types.Tuple {
	sig, ok := pass.TypesInfo.TypeOf(lit).(*types.Signature)
	if !ok {
		return nil
	}
	return sig.Results()
}

func checkConversion(pass *analysis.Pass, call *ast.CallExpr) {
	if len(call.Args) != 1 {
		return
	}
	tv, ok := pass.TypesInfo.Types[call.Fun]
	if !ok || !tv.IsType() {
		return
	}
	reportTypeLaunder(pass, call.Pos(), pass.TypesInfo.TypeOf(call.Args[0]), tv.Type)
}

func checkCallArgs(pass *analysis.Pass, call *ast.CallExpr) {
	if tv, ok := pass.TypesInfo.Types[call.Fun]; ok && tv.IsType() {
		return
	}
	ft := pass.TypesInfo.TypeOf(call.Fun)
	if ft == nil {
		return
	}
	sig, ok := ft.Underlying().(*types.Signature)
	if !ok || sig.Params().Len() == 0 {
		return
	}
	params := sig.Params()
	last := params.Len() - 1
	for i, arg := range call.Args {
		paramIdx := i
		if sig.Variadic() && i >= last {
			paramIdx = last
		} else if i >= params.Len() {
			break
		}
		dst := callParamType(sig, params.At(paramIdx).Type(), paramIdx == last, call.Ellipsis.IsValid())
		reportTypeLaunder(pass, call.Pos(), pass.TypesInfo.TypeOf(arg), dst)
	}
}

func callParamType(sig *types.Signature, dst types.Type, isLast, hasEllipsis bool) types.Type {
	if sig.Variadic() && isLast && !hasEllipsis {
		if sl, ok := dst.(*types.Slice); ok {
			return sl.Elem()
		}
	}
	return dst
}

func checkReturn(pass *analysis.Pass, ret *ast.ReturnStmt, results *types.Tuple) {
	if results == nil || len(ret.Results) == 0 {
		return
	}
	if len(ret.Results) == 1 && results.Len() > 1 {
		if tup, ok := pass.TypesInfo.TypeOf(ret.Results[0]).(*types.Tuple); ok && tup.Len() == results.Len() {
			for i := range tup.Len() {
				reportTypeLaunder(pass, ret.Pos(), tup.At(i).Type(), results.At(i).Type())
			}
		}
		return
	}
	if len(ret.Results) != results.Len() {
		return
	}
	for i, expr := range ret.Results {
		reportTypeLaunder(pass, ret.Pos(), pass.TypesInfo.TypeOf(expr), results.At(i).Type())
	}
}

func checkGenericInstantiation(pass *analysis.Pass, id *ast.Ident) {
	inst, ok := pass.TypesInfo.Instances[id]
	if !ok || inst.TypeArgs == nil {
		return
	}
	fn, ok := pass.TypesInfo.Uses[id].(*types.Func)
	if !ok {
		return
	}
	sig, ok := fn.Type().(*types.Signature)
	if !ok || sig.TypeParams() == nil {
		return
	}
	tparams := sig.TypeParams()
	for i := 0; i < inst.TypeArgs.Len() && i < tparams.Len(); i++ {
		if isUnconstrainedTypeParam(tparams.At(i)) {
			continue
		}
		reportTypeLaunder(pass, id.Pos(), inst.TypeArgs.At(i), tparams.At(i))
	}
}

func isUnconstrainedTypeParam(tp *types.TypeParam) bool {
	iface, ok := tp.Constraint().Underlying().(*types.Interface)
	return ok && iface.NumMethods() == 0 && iface.NumEmbeddeds() == 0
}

func checkAssign(pass *analysis.Pass, stmt *ast.AssignStmt) {
	if len(stmt.Rhs) == 1 && len(stmt.Lhs) > 1 {
		if tup, ok := pass.TypesInfo.TypeOf(stmt.Rhs[0]).(*types.Tuple); ok && tup.Len() == len(stmt.Lhs) {
			for i := range tup.Len() {
				reportTypeLaunder(pass, stmt.Pos(), tup.At(i).Type(), pass.TypesInfo.TypeOf(stmt.Lhs[i]))
			}
		}
		return
	}
	if len(stmt.Lhs) != len(stmt.Rhs) {
		return
	}
	for i, rhs := range stmt.Rhs {
		reportTypeLaunder(pass, stmt.Pos(), pass.TypesInfo.TypeOf(rhs), pass.TypesInfo.TypeOf(stmt.Lhs[i]))
	}
}

func checkValueSpec(pass *analysis.Pass, spec *ast.ValueSpec) {
	if spec.Type == nil {
		return
	}
	dst := pass.TypesInfo.TypeOf(spec.Type)
	for _, rhs := range spec.Values {
		reportTypeLaunder(pass, spec.Pos(), pass.TypesInfo.TypeOf(rhs), dst)
	}
}

func reportTypeLaunder(pass *analysis.Pass, pos token.Pos, src, dst types.Type) {
	if src == nil || dst == nil {
		return
	}
	if _, isTP := unwrapAliasAndPtr(dst).(*types.TypeParam); !isTP {
		if _, isIface := dst.Underlying().(*types.Interface); isIface {
			return
		}
	}
	for _, target := range []string{"ExposureConfig", "ReadScopeConfig"} {
		if isEntityType(src, target) && !isEntityType(dst, target) {
			pass.Reportf(pos, "converting %s to another type bypasses readscopebuilder", target)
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
