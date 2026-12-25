// Package pathflow holds the path-dataflow helpers rootwrite and
// rootread share (local bindings, root-joined paths, contained
// resolutions, symlink guards judged by their bodies), and thin
// forwarding wrappers for general AST/flow helpers.
package pathflow

import (
	"go/ast"
	"go/token"
	"go/types"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/astx"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/dominance"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/facts"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/localflow"
)

// Thin forwarding wrappers for analyzers not yet migrated directly to astx/localflow.
func CollectFuncs(pass *analysis.Pass) map[string][]*ast.FuncDecl { return astx.CollectFuncs(pass) }
func IsTestFile(pass *analysis.Pass, f *ast.File) bool            { return astx.IsTestFile(pass, f) }
func InTestFile(pass *analysis.Pass, n ast.Node) bool             { return astx.InTestFile(pass, n) }
func FuncsWithBodies(pass *analysis.Pass) []*ast.FuncDecl         { return astx.FuncsWithBodies(pass) }
func QualifiedFunc(pass *analysis.Pass, fun ast.Expr) string      { return astx.QualifiedFunc(pass, fun) }
func ArgAt(call *ast.CallExpr, i int) ast.Expr                    { return astx.ArgAt(call, i) }
func ConcatOperands(be *ast.BinaryExpr, out []ast.Expr) []ast.Expr {
	return astx.ConcatOperands(be, out)
}
func ParamObjects(pass *analysis.Pass, fn *ast.FuncDecl) map[types.Object]bool {
	return astx.ParamObjects(pass, fn.Type)
}
func ParamIndexes(pass *analysis.Pass, decl *ast.FuncDecl) map[types.Object]int {
	return astx.ParamIndexes(pass, decl.Type)
}

// Resolve follows local bindings starting at depth up to depth 8.
func Resolve(pass *analysis.Pass, e ast.Expr, bound map[types.Object]ast.Expr, depth int) ast.Expr {
	if depth >= 8 {
		return e
	}
	return localflow.Resolve(pass, e, bound, 8-depth)
}

// Bindings maps each local defined by a single-RHS assignment or var
// initializer to its last binding.
func Bindings(pass *analysis.Pass, body *ast.BlockStmt) map[types.Object]ast.Expr {
	bound := map[types.Object]ast.Expr{}
	if body == nil {
		return bound
	}
	ast.Inspect(body, func(n ast.Node) bool {
		switch st := n.(type) {
		case *ast.AssignStmt:
			if len(st.Rhs) == 1 {
				bindSingleRHS(pass, st.Lhs, st.Rhs[0], bound)
			}
		case *ast.ValueSpec:
			if len(st.Values) == 1 {
				bindSingleRHS(pass, st.Names, st.Values[0], bound)
			}
		}
		return true
	})
	return bound
}

func bindSingleRHS[E ast.Expr](pass *analysis.Pass, lhs []E, rhs ast.Expr, bound map[types.Object]ast.Expr) {
	for _, l := range lhs {
		if obj := nonBlankIdentObj(pass, l); obj != nil {
			bound[obj] = rhs
		}
	}
}

func nonBlankIdentObj(pass *analysis.Pass, e ast.Expr) types.Object {
	id, ok := e.(*ast.Ident)
	if !ok || id.Name == "_" {
		return nil
	}
	return pass.TypesInfo.ObjectOf(id)
}

// PathBindings is Bindings with self-rebinding Join and EvalSymlinks unrolled.
func PathBindings(pass *analysis.Pass, body *ast.BlockStmt) map[types.Object]ast.Expr {
	bound := Bindings(pass, body)
	if body == nil {
		return bound
	}
	cur := map[types.Object]ast.Expr{}
	ast.Inspect(body, func(n ast.Node) bool {
		switch st := n.(type) {
		case *ast.ValueSpec:
			if len(st.Values) == 1 {
				bindSingleRHS(pass, st.Names, st.Values[0], cur)
			}
		case *ast.AssignStmt:
			if len(st.Rhs) == 1 {
				unrollAssign(pass, st, cur, bound)
			}
		}
		return true
	})
	return bound
}

func unrollAssign(pass *analysis.Pass, st *ast.AssignStmt, cur, bound map[types.Object]ast.Expr) {
	rhs := st.Rhs[0]
	for _, lhs := range st.Lhs {
		obj := nonBlankIdentObj(pass, lhs)
		if obj == nil {
			continue
		}
		next := unrollSelfCall(pass, rhs, obj, cur[obj])
		if next != rhs && bound[obj] == rhs {
			bound[obj] = next
		}
		cur[obj] = next
	}
}

func unrollSelfCall(pass *analysis.Pass, rhs ast.Expr, obj types.Object, prior ast.Expr) ast.Expr {
	call, ok := rhs.(*ast.CallExpr)
	if !ok || prior == nil {
		return rhs
	}
	q := astx.QualifiedFunc(pass, call.Fun)
	if q != "path/filepath.Join" && q != "path/filepath.EvalSymlinks" {
		return rhs
	}
	args := make([]ast.Expr, len(call.Args))
	replaced := false
	for i, a := range call.Args {
		args[i] = a
		if id, ok := ast.Unparen(a).(*ast.Ident); ok && pass.TypesInfo.ObjectOf(id) == obj {
			args[i] = prior
			replaced = true
		}
	}
	if !replaced {
		return rhs
	}
	return &ast.CallExpr{Fun: call.Fun, Lparen: call.Lparen, Args: args, Rparen: call.Rparen}
}

// Derived follows a path back through local bindings, filepath.Dir,
// filepath.EvalSymlinks and Join(x, filepath.Base(y)).
func Derived(pass *analysis.Pass, e ast.Expr, bound map[types.Object]ast.Expr) ast.Expr {
	budget := 6
	return derived(pass, e, bound, &budget)
}

func derived(pass *analysis.Pass, e ast.Expr, bound map[types.Object]ast.Expr, budget *int) ast.Expr {
	e = Resolve(pass, e, bound, 0)
	for ; *budget > 0; *budget-- {
		next, ok := stepDerived(pass, e, bound, budget)
		if !ok {
			return e
		}
		e = next
	}
	return e
}

func stepDerived(pass *analysis.Pass, e ast.Expr, bound map[types.Object]ast.Expr, budget *int) (ast.Expr, bool) {
	call, ok := e.(*ast.CallExpr)
	if !ok {
		return nil, false
	}
	switch astx.QualifiedFunc(pass, call.Fun) {
	case "path/filepath.Dir", "path/filepath.EvalSymlinks":
		if len(call.Args) == 1 {
			return Resolve(pass, call.Args[0], bound, 0), true
		}
	case "path/filepath.Join":
		base := baseArg(pass, call, bound)
		if base == nil {
			return nil, false
		}
		yd := Resolve(pass, base, bound, 0)
		*budget--
		xd := derived(pass, call.Args[0], bound, budget)
		if xd == yd || types.ExprString(xd) == types.ExprString(yd) {
			return yd, true
		}
	}
	return nil, false
}

func flattenJoin(pass *analysis.Pass, call *ast.CallExpr, bound map[types.Object]ast.Expr) []ast.Expr {
	args := call.Args
	for depth := 0; depth < 8 && len(args) > 0; depth++ {
		inner, ok := Resolve(pass, args[0], bound, 0).(*ast.CallExpr)
		if !ok || astx.QualifiedFunc(pass, inner.Fun) != "path/filepath.Join" || len(inner.Args) == 0 {
			break
		}
		args = append(append([]ast.Expr{}, inner.Args...), args[1:]...)
	}
	return args
}

func baseArg(pass *analysis.Pass, call *ast.CallExpr, bound map[types.Object]ast.Expr) ast.Expr {
	if len(call.Args) != 2 {
		return nil
	}
	b, ok := Resolve(pass, call.Args[1], bound, 0).(*ast.CallExpr)
	if !ok || astx.QualifiedFunc(pass, b.Fun) != "path/filepath.Base" || len(b.Args) != 1 {
		return nil
	}
	return b.Args[0]
}

// JoinsUnderRooty reports whether e resolves to a path joined under a
// root-, base- or dir-named parameter or field with a caller component.
func JoinsUnderRooty(pass *analysis.Pass, e ast.Expr, bound map[types.Object]ast.Expr, params map[types.Object]bool, pkgFuncs map[string][]*ast.FuncDecl, isGuard GuardFunc) bool {
	e = Derived(pass, e, bound)
	if be, ok := e.(*ast.BinaryExpr); ok && be.Op == token.ADD {
		return partsUnderRooty(pass, astx.ConcatOperands(be, nil), bound, params)
	}
	call, ok := e.(*ast.CallExpr)
	if !ok {
		return false
	}
	if astx.QualifiedFunc(pass, call.Fun) == "path/filepath.Join" {
		return partsUnderRooty(pass, flattenJoin(pass, call, bound), bound, params)
	}
	return helperCallJoinsUnderRooty(pass, call, bound, params, pkgFuncs, isGuard)
}

func partsUnderRooty(pass *analysis.Pass, parts []ast.Expr, bound map[types.Object]ast.Expr, params map[types.Object]bool) bool {
	if len(parts) < 2 {
		return false
	}
	root := RootyRoot(pass, parts[0], bound, params)
	if root == nil || IsTempRoot(pass, root, bound) {
		return false
	}
	for _, a := range parts[1:] {
		if MentionsParam(pass, a, bound, params, 0) {
			return true
		}
	}
	return false
}

func helperCallJoinsUnderRooty(pass *analysis.Pass, call *ast.CallExpr, bound map[types.Object]ast.Expr, params map[types.Object]bool, pkgFuncs map[string][]*ast.FuncDecl, isGuard GuardFunc) bool {
	decl := CalleeDecl(pass, call.Fun, pkgFuncs)
	if decl == nil {
		return false
	}
	rootIdx, ok := helperRootIdx(pass, decl)
	if !ok || helperResolvesReturn(pass, decl, isGuard) {
		return false
	}
	for i, a := range call.Args {
		if i != rootIdx && MentionsParam(pass, a, bound, params, 0) {
			return true
		}
	}
	return false
}

func helperRootIdx(pass *analysis.Pass, decl *ast.FuncDecl) (int, bool) {
	if p := RootyParam(decl); p != "" && helperJoins(pass, decl, func(arg0 ast.Expr) bool {
		id, ok := arg0.(*ast.Ident)
		return ok && id.Name == p
	}) {
		return RootyParamIndex(decl, p), true
	}
	helperParams := astx.ParamObjects(pass, decl.Type)
	if decl.Recv != nil && helperJoins(pass, decl, func(arg0 ast.Expr) bool {
		return RootyParamOrField(pass, arg0, nil, helperParams) != nil
	}) {
		return -1, true
	}
	return -1, false
}

func helperJoins(pass *analysis.Pass, decl *ast.FuncDecl, match func(ast.Expr) bool) bool {
	found := false
	ast.Inspect(decl.Body, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok && astx.QualifiedFunc(pass, call.Fun) == "path/filepath.Join" && len(call.Args) >= 2 && match(call.Args[0]) {
			found = true
		}
		return !found
	})
	return found
}

func helperResolvesReturn(pass *analysis.Pass, decl *ast.FuncDecl, isGuard GuardFunc) bool {
	helperBound := PathBindings(pass, decl.Body)
	found := false
	ast.Inspect(decl.Body, func(n ast.Node) bool {
		ret, ok := n.(*ast.ReturnStmt)
		if !ok || found || len(ret.Results) == 0 {
			return !found
		}
		res := ret.Results[0]
		if SymlinkResolved(pass, res, helperBound, decl.Body, ret) || GuardsPath(pass, decl.Body, res, helperBound, isGuard, ret) {
			found = true
			return false
		}
		return true
	})
	return found
}

// RootyRoot resolves a Join's first argument to its rooty parameter or field.
func RootyRoot(pass *analysis.Pass, e ast.Expr, bound map[types.Object]ast.Expr, params map[types.Object]bool) ast.Expr {
	if r := RootyParamOrField(pass, e, bound, params); r != nil {
		return r
	}
	id, ok := e.(*ast.Ident)
	if !ok {
		return nil
	}
	b, ok := bound[pass.TypesInfo.ObjectOf(id)]
	if !ok {
		return nil
	}
	if r := RootyParamOrField(pass, b, bound, params); r != nil {
		return r
	}
	if c, ok := b.(*ast.CallExpr); ok {
		for _, a := range c.Args {
			if r := RootyParamOrField(pass, a, bound, params); r != nil {
				return r
			}
		}
	}
	return nil
}

// RootyParamIndex returns the positional index of decl's parameter named rootParam, or -1.
func RootyParamIndex(decl *ast.FuncDecl, rootParam string) int {
	if decl.Type.Params == nil {
		return -1
	}
	idx := 0
	for _, f := range decl.Type.Params.List {
		if len(f.Names) == 0 {
			idx++
			continue
		}
		for _, name := range f.Names {
			if name.Name == rootParam {
				return idx
			}
			idx++
		}
	}
	return -1
}

// RootyParam returns the name of decl's first root/base/dir parameter, or "".
func RootyParam(decl *ast.FuncDecl) string {
	if decl.Type.Params == nil {
		return ""
	}
	for _, f := range decl.Type.Params.List {
		for _, name := range f.Names {
			if RootyName(name.Name) {
				return name.Name
			}
		}
	}
	return ""
}

// RootyParamOrField returns the root expression when e is a root/base/dir parameter or struct field.
func RootyParamOrField(pass *analysis.Pass, e ast.Expr, bound map[types.Object]ast.Expr, params map[types.Object]bool) ast.Expr {
	switch x := ast.Unparen(e).(type) {
	case *ast.Ident:
		obj := pass.TypesInfo.ObjectOf(x)
		if v, ok := obj.(*types.Var); ok && RootyName(v.Name()) && (v.IsField() || params[obj]) {
			return x
		}
	case *ast.SelectorExpr:
		if v := astx.FieldOf(pass, x); v != nil && RootyName(v.Name()) {
			return x
		}
	}
	return nil
}

// RootyName matches the root/base/dir family.
func RootyName(name string) bool {
	l := strings.ToLower(name)
	return strings.Contains(l, "root") || strings.Contains(l, "base") || strings.Contains(l, "dir")
}

// IsTempRoot reports whether root is bound to os.MkdirTemp or t.TempDir.
func IsTempRoot(pass *analysis.Pass, root ast.Expr, bound map[types.Object]ast.Expr) bool {
	id, ok := root.(*ast.Ident)
	if !ok {
		return false
	}
	call, ok := bound[pass.TypesInfo.ObjectOf(id)].(*ast.CallExpr)
	if !ok {
		return false
	}
	if astx.QualifiedFunc(pass, call.Fun) == "os.MkdirTemp" {
		return true
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	return ok && sel.Sel.Name == "TempDir"
}

// CalleeDecl resolves a call to this package's function or method declaration.
func CalleeDecl(pass *analysis.Pass, fun ast.Expr, pkgFuncs map[string][]*ast.FuncDecl) *ast.FuncDecl {
	fn := astx.Callee(pass, fun)
	if fn == nil || fn.Pkg() != pass.Pkg {
		return nil
	}
	orig := fn.Origin()
	for _, d := range pkgFuncs[orig.Name()] {
		if d.Name.Pos() == orig.Pos() {
			return d
		}
	}
	return nil
}

func walkBound(pass *analysis.Pass, root ast.Node, bound map[types.Object]ast.Expr, maxDepth int, match func(ast.Node, types.Object) bool) bool {
	if maxDepth < 0 || root == nil {
		return false
	}
	found := false
	ast.Inspect(root, func(n ast.Node) bool {
		if found || n == nil {
			return false
		}
		var obj types.Object
		if id, ok := n.(*ast.Ident); ok {
			obj = pass.TypesInfo.ObjectOf(id)
		}
		if match(n, obj) || (obj != nil && walkBound(pass, bound[obj], bound, maxDepth-1, match)) {
			found = true
			return false
		}
		return true
	})
	return found
}

// MentionsParam reports whether e involves a text-carrying parameter through bound locals.
func MentionsParam(pass *analysis.Pass, e ast.Expr, bound map[types.Object]ast.Expr, params map[types.Object]bool, depth int) bool {
	if _, ok := e.(*ast.BasicLit); ok {
		return false
	}
	return walkBound(pass, e, bound, 6-depth, func(_ ast.Node, obj types.Object) bool {
		if obj == nil || !params[obj] {
			return false
		}
		b, ok := obj.Type().Underlying().(*types.Basic)
		return !ok || b.Info()&(types.IsBoolean|types.IsNumeric) == 0
	})
}

// MentionsCall reports whether e involves a call matching pred through bound locals.
func MentionsCall(pass *analysis.Pass, e ast.Expr, bound map[types.Object]ast.Expr, pred func(*ast.CallExpr) bool, depth int) bool {
	return walkBound(pass, e, bound, 6-depth, func(n ast.Node, _ types.Object) bool {
		call, ok := n.(*ast.CallExpr)
		return ok && pred(call)
	})
}

// CallerParams collects fn's parameters, nested FuncLit parameters, and range vars over them.
func CallerParams(pass *analysis.Pass, fn *ast.FuncDecl, bound map[types.Object]ast.Expr) map[types.Object]bool {
	params := astx.ParamObjects(pass, fn.Type)
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		if lit, ok := n.(*ast.FuncLit); ok {
			for obj := range astx.ParamObjects(pass, lit.Type) {
				params[obj] = true
			}
		}
		return true
	})
	AddRangeVars(pass, fn.Body, bound, params)
	return params
}

// SinkParam reports which of decl's parameters a helper's sink path is.
func SinkParam(pass *analysis.Pass, p ast.Expr, bound map[types.Object]ast.Expr, idx map[types.Object]int) (int, bool) {
	id, ok := Derived(pass, p, bound).(*ast.Ident)
	if !ok {
		return 0, false
	}
	i, ok := idx[pass.TypesInfo.ObjectOf(id)]
	return i, ok
}

// SinkArg is one path argument a call touches.
type SinkArg struct {
	Path   ast.Expr
	Leaf   bool
	Helper string
}

// SinkCollector returns the SinkArgs touched by call.
type SinkCollector func(*analysis.Pass, *ast.CallExpr, map[types.Object]ast.Expr, map[string][]*ast.FuncDecl, map[*ast.FuncDecl]map[int]bool) []SinkArg

// SinkResolver reports whether s is confined at sink inside body.
type SinkResolver func(*analysis.Pass, *ast.BlockStmt, SinkArg, map[types.Object]ast.Expr, GuardFunc, ast.Node) bool

// ReportSink reports the first unresolved root-joined sink on call.
func ReportSink(pass *analysis.Pass, body *ast.BlockStmt, call *ast.CallExpr, bound map[types.Object]ast.Expr, params map[types.Object]bool, pkgFuncs map[string][]*ast.FuncDecl, isGuard GuardFunc, helpers map[*ast.FuncDecl]map[int]bool, sinksOf SinkCollector, resolved SinkResolver, verb, msg string) {
	if bound == nil {
		bound = map[types.Object]ast.Expr{}
	}
	if pkgFuncs == nil {
		pkgFuncs = map[string][]*ast.FuncDecl{}
	}
	if helpers == nil {
		helpers = map[*ast.FuncDecl]map[int]bool{}
	}
	for _, s := range sinksOf(pass, call, bound, pkgFuncs, helpers) {
		if s.Path == nil || resolved(pass, body, s, bound, isGuard, call) ||
			!JoinsUnderRooty(pass, s.Path, bound, params, pkgFuncs, isGuard) {
			continue
		}
		if s.Helper != "" {
			pass.Reportf(call.Pos(), "%s (the %s happens in %s)", msg, verb, s.Helper)
		} else {
			pass.Reportf(call.Pos(), "%s", msg)
		}
		return
	}
}

// HelperSinkParams summarizes, to a fixpoint, which parameters of each
// same-package function reach an unresolved sink inside it.
func HelperSinkParams(pass *analysis.Pass, pkgFuncs map[string][]*ast.FuncDecl, sinkOf SinkCollector, resolvedHere SinkResolver, isGuard GuardFunc) map[*ast.FuncDecl]map[int]bool {
	if pkgFuncs == nil {
		pkgFuncs = map[string][]*ast.FuncDecl{}
	}
	helpers := map[*ast.FuncDecl]map[int]bool{}
	decls := astx.FuncsWithBodies(pass)
	facts.Fixpoint(0, func() bool {
		changed := false
		for _, decl := range decls {
			if scanHelperSinks(pass, decl, pkgFuncs, helpers, sinkOf, resolvedHere, isGuard) {
				changed = true
			}
		}
		return changed
	})
	return helpers
}

func scanHelperSinks(pass *analysis.Pass, decl *ast.FuncDecl, pkgFuncs map[string][]*ast.FuncDecl, helpers map[*ast.FuncDecl]map[int]bool, sinkOf SinkCollector, resolvedHere SinkResolver, isGuard GuardFunc) bool {
	idx := astx.ParamIndexes(pass, decl.Type)
	if len(idx) == 0 {
		return false
	}
	bound := PathBindings(pass, decl.Body)
	changed := false
	ast.Inspect(decl.Body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		//gofastr:allow(nilmapwrite) sinkOf only looks functions up in pkgFuncs; it never writes into it
		for _, s := range sinkOf(pass, call, bound, pkgFuncs, helpers) {
			if i, ok := SinkParam(pass, s.Path, bound, idx); ok && !resolvedHere(pass, decl.Body, s, bound, isGuard, call) && recordHelperSink(helpers, decl, i, s.Leaf) {
				changed = true
			}
		}
		return true
	})
	return changed
}

func recordHelperSink(helpers map[*ast.FuncDecl]map[int]bool, decl *ast.FuncDecl, i int, leaf bool) bool {
	m := helpers[decl]
	if m == nil {
		m = map[int]bool{}
		helpers[decl] = m
	}
	prev, seen := m[i]
	next := leaf && (!seen || prev)
	if seen && prev == next {
		return false
	}
	m[i] = next
	return true
}

// HelperSinkArgs lists the sink parameters a call passes to a same-package helper.
func HelperSinkArgs(pass *analysis.Pass, call *ast.CallExpr, pkgFuncs map[string][]*ast.FuncDecl, helpers map[*ast.FuncDecl]map[int]bool) []SinkArg {
	decl := CalleeDecl(pass, call.Fun, pkgFuncs)
	if decl == nil || len(helpers[decl]) == 0 {
		return nil
	}
	var out []SinkArg
	for i := range call.Args {
		if leaf, ok := helpers[decl][i]; ok {
			out = append(out, SinkArg{Path: call.Args[i], Leaf: leaf, Helper: decl.Name.Name})
		}
	}
	return out
}

// ArgTouchesPath reports whether arg mentions a local bound to r, its Dir, or r itself.
func ArgTouchesPath(pass *analysis.Pass, arg ast.Expr, bound map[types.Object]ast.Expr, r ast.Expr) bool {
	rs := types.ExprString(r)
	ra := Resolve(pass, arg, bound, 0)
	if sameExpr(ra, r, rs) {
		return true
	}
	if call, ok := ra.(*ast.CallExpr); ok && astx.QualifiedFunc(pass, call.Fun) == "path/filepath.Dir" && len(call.Args) == 1 {
		if sameExpr(Resolve(pass, call.Args[0], bound, 0), r, rs) {
			return true
		}
	}
	found := false
	ast.Inspect(arg, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok {
			if b, ok := bound[pass.TypesInfo.ObjectOf(id)]; ok && sameExpr(b, r, rs) {
				found = true
			}
		}
		return !found
	})
	return found
}

func sameExpr(a, b ast.Expr, bStr string) bool { return a == b || types.ExprString(a) == bStr }

// GuardFunc reports whether a function is a verified symlink guard.
type GuardFunc func(*types.Func) bool

// SymlinkGuards finds symlink guards by their bodies, exports facts, and returns a GuardFunc.
func SymlinkGuards(pass *analysis.Pass, newFact func() analysis.Fact) GuardFunc {
	local := map[*types.Func]bool{}
	decls := nonGOROOTFuncs(pass)
	isGuard := func(fn *types.Func) bool {
		if fn == nil {
			return false
		}
		if fn.Pkg() == pass.Pkg {
			return local[fn]
		}
		return pass.ImportObjectFact(fn.Origin(), newFact())
	}
	facts.Fixpoint(0, func() bool { return markLocalGuards(pass, decls, local, isGuard) })
	exported := map[*types.Func]analysis.Fact{}
	for fn := range local {
		if fn.Exported() {
			exported[fn] = newFact()
		}
	}
	facts.ExportSorted(pass, exported)
	return isGuard
}

func nonGOROOTFuncs(pass *analysis.Pass) []*ast.FuncDecl {
	var decls []*ast.FuncDecl
	for _, f := range astx.ProdFiles(pass) {
		if astx.InGOROOT(pass, f) {
			continue
		}
		for _, d := range f.Decls {
			if fd, ok := d.(*ast.FuncDecl); ok && fd.Body != nil {
				decls = append(decls, fd)
			}
		}
	}
	return decls
}

func markLocalGuards(pass *analysis.Pass, decls []*ast.FuncDecl, local map[*types.Func]bool, isGuard GuardFunc) bool {
	changed := false
	for _, fd := range decls {
		if fn, ok := pass.TypesInfo.Defs[fd.Name].(*types.Func); ok && !local[fn] && ResolvesSymlinks(pass, fd.Body, isGuard) {
			local[fn] = true
			changed = true
		}
	}
	return changed
}

// ResolvesSymlinks reports whether body uses O_NOFOLLOW, calls a guard,
// or reads the ModeSymlink bit of an os.Lstat result it holds.
func ResolvesSymlinks(pass *analysis.Pass, body *ast.BlockStmt, isGuard GuardFunc) bool {
	lstat, found := false, false
	ast.Inspect(body, func(n ast.Node) bool {
		switch v := n.(type) {
		case *ast.CallExpr:
			if astx.QualifiedFunc(pass, v.Fun) == "os.Lstat" {
				lstat = true
			}
			if isGuard != nil && isGuard(astx.Callee(pass, v.Fun)) {
				found = true
			}
		case *ast.SelectorExpr:
			if v.Sel.Name == "O_NOFOLLOW" {
				found = true
			}
		}
		return !found
	})
	if found || !lstat {
		return found
	}
	return consultsModeSymlink(pass, body, Bindings(pass, body), lstatInfoObjs(pass, body, nil))
}

func lstatInfoObjs(pass *analysis.Pass, body *ast.BlockStmt, keep func(*ast.CallExpr) bool) map[types.Object]bool {
	objs := map[types.Object]bool{}
	ast.Inspect(body, func(n ast.Node) bool {
		first, values := firstBinding(n)
		if first == nil || len(values) != 1 {
			return true
		}
		call, ok := values[0].(*ast.CallExpr)
		if !ok || astx.QualifiedFunc(pass, call.Fun) != "os.Lstat" || (keep != nil && !keep(call)) {
			return true
		}
		if obj := nonBlankIdentObj(pass, first); obj != nil {
			objs[obj] = true
		}
		return true
	})
	return objs
}

func firstBinding(n ast.Node) (ast.Expr, []ast.Expr) {
	switch d := n.(type) {
	case *ast.AssignStmt:
		if len(d.Lhs) > 0 {
			return d.Lhs[0], d.Rhs
		}
	case *ast.ValueSpec:
		if len(d.Names) > 0 {
			return d.Names[0], d.Values
		}
	}
	return nil, nil
}

func consultsModeSymlink(pass *analysis.Pass, body *ast.BlockStmt, bound map[types.Object]ast.Expr, infos map[types.Object]bool) bool {
	if len(infos) == 0 {
		return false
	}
	var stmts []ast.Stmt
	ast.Inspect(body, func(n ast.Node) bool {
		if s, ok := n.(ast.Stmt); ok {
			stmts = append(stmts, s)
		}
		return true
	})
	consulted := false
	ast.Inspect(body, func(n ast.Node) bool {
		sel, ok := n.(*ast.SelectorExpr)
		if consulted || !ok || sel.Sel.Name != "ModeSymlink" {
			return !consulted
		}
		if st := innermostStmt(stmts, sel); st != nil && walkBound(pass, st, bound, 2, func(_ ast.Node, obj types.Object) bool {
			return obj != nil && infos[obj]
		}) {
			consulted = true
		}
		return !consulted
	})
	return consulted
}

func innermostStmt(stmts []ast.Stmt, n ast.Node) ast.Stmt {
	var best ast.Stmt
	for _, s := range stmts {
		if n.Pos() >= s.Pos() && n.End() <= s.End() && (best == nil || s.End()-s.Pos() < best.End()-best.Pos()) {
			best = s
		}
	}
	return best
}

// GuardsPath reports whether body calls a guard with the sink's path or its Dir before sink.
func GuardsPath(pass *analysis.Pass, body *ast.BlockStmt, pathArg ast.Expr, bound map[types.Object]ast.Expr, isGuard GuardFunc, sink ast.Node) bool {
	if isGuard == nil || pathArg == nil {
		return false
	}
	r := Resolve(pass, pathArg, bound, 0)
	rs := types.ExprString(r)
	parents := dominance.Parents(body)
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || found || !isGuard(astx.Callee(pass, call.Fun)) || !dominance.Dominates(call, sink, parents, body) {
			return !found
		}
		for _, a := range call.Args {
			if sameExpr(Resolve(pass, a, bound, 0), r, rs) || ArgTouchesPath(pass, a, bound, r) {
				found = true
				return false
			}
		}
		return true
	})
	return found
}

// LstatLeafCheck reports whether body Lstats the sink's target before sink and reads ModeSymlink.
func LstatLeafCheck(pass *analysis.Pass, body *ast.BlockStmt, pathArg ast.Expr, bound map[types.Object]ast.Expr, sink ast.Node) bool {
	r := Resolve(pass, pathArg, bound, 0)
	parents := dominance.Parents(body)
	var touching *ast.CallExpr
	ast.Inspect(body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if touching != nil || !ok || astx.QualifiedFunc(pass, call.Fun) != "os.Lstat" || !dominance.Dominates(call, sink, parents, body) {
			return touching == nil
		}
		for _, a := range call.Args {
			if ArgTouchesPath(pass, a, bound, r) {
				touching = call
				return false
			}
		}
		return true
	})
	if touching == nil {
		return false
	}
	return consultsModeSymlink(pass, body, bound, lstatInfoObjs(pass, body, func(c *ast.CallExpr) bool { return c == touching }))
}

// FlagMentions reports whether e's flag expression mentions any named os.OpenFile flag bit.
func FlagMentions(e ast.Expr, names ...string) bool {
	want := map[string]bool{}
	for _, n := range names {
		want[n] = true
	}
	found := false
	ast.Inspect(e, func(n ast.Node) bool {
		if sel, ok := n.(*ast.SelectorExpr); ok && want[sel.Sel.Name] {
			found = true
		}
		return !found
	})
	return found
}

// HasWriteFlag reports whether e contains any os.OpenFile write/create bit.
func HasWriteFlag(e ast.Expr) bool {
	return FlagMentions(e, "O_CREATE", "O_WRONLY", "O_RDWR", "O_APPEND", "O_TRUNC")
}

// AddRangeVars marks range variables over a parameter or its field as caller data.
func AddRangeVars(pass *analysis.Pass, body *ast.BlockStmt, bound map[types.Object]ast.Expr, params map[types.Object]bool) {
	if body == nil {
		return
	}
	ast.Inspect(body, func(n ast.Node) bool {
		rs, ok := n.(*ast.RangeStmt)
		if !ok || !params[astx.RootObj(pass, rs.X)] {
			return true
		}
		for _, e := range []ast.Expr{rs.Key, rs.Value} {
			if obj := nonBlankIdentObj(pass, e); obj != nil {
				params[obj] = true
			}
		}
		return true
	})
}
