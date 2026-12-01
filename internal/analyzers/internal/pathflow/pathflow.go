// Package pathflow holds the path-dataflow helpers rootwrite and
// rootread share (local bindings, root-joined paths, contained
// resolutions, symlink guards judged by their bodies), and the binding,
// callee and test-file helpers other analyzers use. It answers
// questions; the analyzers pick their sinks and silences.
package pathflow

import (
	"go/ast"
	"go/build"
	"go/constant"
	"go/token"
	"go/types"
	"path/filepath"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/astx"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/dominance"
)

// CollectFuncs indexes the package's function and method declarations
// with bodies by name.
func CollectFuncs(pass *analysis.Pass) map[string][]*ast.FuncDecl {
	pkgFuncs := map[string][]*ast.FuncDecl{}
	for _, f := range pass.Files {
		if IsTestFile(pass, f) {
			continue
		}
		for _, d := range f.Decls {
			if fn, ok := d.(*ast.FuncDecl); ok && fn.Body != nil {
				pkgFuncs[fn.Name.Name] = append(pkgFuncs[fn.Name.Name], fn)
			}
		}
	}
	return pkgFuncs
}

// IsTestFile reports whether f is a _test.go file.
func IsTestFile(pass *analysis.Pass, f *ast.File) bool {
	return InTestFile(pass, f)
}

// InTestFile reports whether n's position sits in a _test.go file, for
// callers that hold a node (an identifier, a declaration) rather than
// the file itself.
func InTestFile(pass *analysis.Pass, n ast.Node) bool {
	return strings.HasSuffix(pass.Fset.Position(n.Pos()).Filename, "_test.go")
}

// FuncsWithBodies returns every non-test FuncDecl with a body, for the
// per-function walk.
func FuncsWithBodies(pass *analysis.Pass) []*ast.FuncDecl {
	var out []*ast.FuncDecl
	for _, f := range pass.Files {
		if IsTestFile(pass, f) {
			continue
		}
		for _, d := range f.Decls {
			if fn, ok := d.(*ast.FuncDecl); ok && fn.Body != nil {
				out = append(out, fn)
			}
		}
	}
	return out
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
		call, ok := e.(*ast.CallExpr)
		if !ok {
			return e
		}
		switch QualifiedFunc(pass, call.Fun) {
		case "path/filepath.Dir", "path/filepath.EvalSymlinks":
			if len(call.Args) != 1 {
				return e
			}
			e = Resolve(pass, call.Args[0], bound, 0)
		case "path/filepath.Join":
			base := baseArg(pass, call, bound)
			if base == nil {
				return e
			}
			yd := Resolve(pass, base, bound, 0)
			*budget--
			xd := derived(pass, call.Args[0], bound, budget)
			if xd != yd && types.ExprString(xd) != types.ExprString(yd) {
				return e
			}
			e = yd
		default:
			return e
		}
	}
	return e
}

func unrollsSelf(fn string) bool {
	return fn == "path/filepath.Join" || fn == "path/filepath.EvalSymlinks"
}

func flattenJoin(pass *analysis.Pass, call *ast.CallExpr, bound map[types.Object]ast.Expr) []ast.Expr {
	args := call.Args
	for depth := 0; depth < 8 && len(args) > 0; depth++ {
		inner, ok := Resolve(pass, args[0], bound, 0).(*ast.CallExpr)
		if !ok || QualifiedFunc(pass, inner.Fun) != "path/filepath.Join" || len(inner.Args) == 0 {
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
	if !ok || QualifiedFunc(pass, b.Fun) != "path/filepath.Base" || len(b.Args) != 1 {
		return nil
	}
	return b.Args[0]
}

// JoinsUnderRooty reports whether e resolves to a path joined under a
// root-, base- or dir-named parameter or field with a caller component
// after the root.
func JoinsUnderRooty(pass *analysis.Pass, e ast.Expr, bound map[types.Object]ast.Expr, params map[types.Object]bool, pkgFuncs map[string][]*ast.FuncDecl, isGuard GuardFunc) bool {
	e = Derived(pass, e, bound)
	if be, ok := e.(*ast.BinaryExpr); ok && be.Op == token.ADD {
		return concatUnderRooty(pass, be, bound, params)
	}
	call, ok := e.(*ast.CallExpr)
	if !ok {
		return false
	}
	if QualifiedFunc(pass, call.Fun) == "path/filepath.Join" {
		args := flattenJoin(pass, call, bound)
		if len(args) < 2 {
			return false
		}
		root := RootyRoot(pass, args[0], bound, params)
		if root == nil {
			return false
		}
		if IsTempRoot(pass, root, bound) {
			return false
		}
		for _, a := range args[1:] {
			if MentionsParam(pass, a, bound, params, 0) {
				return true
			}
		}
		return false
	}
	decl := CalleeDecl(pass, call.Fun, pkgFuncs)
	if decl == nil {
		return false
	}
	rootIdx := -1
	if rootParam := RootyParam(decl); rootParam != "" && helperJoinsParam(pass, decl, rootParam) {
		rootIdx = RootyParamIndex(decl, rootParam)
	} else if decl.Recv != nil && helperJoinsRootyRoot(pass, decl) {
		rootIdx = -1
	} else {
		return false
	}
	if helperResolvesReturn(pass, decl, isGuard) {
		return false
	}
	for i, a := range call.Args {
		if i == rootIdx {
			continue
		}
		if MentionsParam(pass, a, bound, params, 0) {
			return true
		}
	}
	return false
}

func helperJoinsRootyRoot(pass *analysis.Pass, decl *ast.FuncDecl) bool {
	helperParams := ParamObjects(pass, decl)
	found := false
	ast.Inspect(decl.Body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || QualifiedFunc(pass, call.Fun) != "path/filepath.Join" || len(call.Args) < 2 {
			return true
		}
		if RootyParamOrField(pass, call.Args[0], nil, helperParams) != nil {
			found = true
		}
		return true
	})
	return found
}

func helperResolvesReturn(pass *analysis.Pass, decl *ast.FuncDecl, isGuard GuardFunc) bool {
	helperBound := PathBindings(pass, decl.Body)
	evals := EvalSymlinkCalls(pass, decl.Body)
	found := false
	ast.Inspect(decl.Body, func(n ast.Node) bool {
		ret, ok := n.(*ast.ReturnStmt)
		if !ok || found {
			return !found
		}
		if len(ret.Results) == 0 {
			return true
		}
		res := ret.Results[0]
		sr := SymlinkResolved(pass, res, helperBound, evals, decl.Body, ret)
		gp := GuardsPath(pass, decl.Body, res, helperBound, isGuard, ret)
		if sr || gp {
			found = true
			return false
		}
		return true
	})
	return found
}

// RootyRoot resolves a Join's first argument to the rooty parameter or
// field it is, directly or through a local or a root-returning helper.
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

func concatUnderRooty(pass *analysis.Pass, be *ast.BinaryExpr, bound map[types.Object]ast.Expr, params map[types.Object]bool) bool {
	ops := ConcatOperands(be, nil)
	if len(ops) < 2 {
		return false
	}
	root := RootyRoot(pass, ops[0], bound, params)
	if root == nil {
		return false
	}
	if IsTempRoot(pass, root, bound) {
		return false
	}
	for _, o := range ops[1:] {
		if MentionsParam(pass, o, bound, params, 0) {
			return true
		}
	}
	return false
}

// ConcatOperands flattens a left-associated ADD chain, leftmost first.
// Exported for worldreadable and fixedtmp, which carried identical
// private copies.
func ConcatOperands(be *ast.BinaryExpr, out []ast.Expr) []ast.Expr {
	if inner, ok := be.X.(*ast.BinaryExpr); ok && inner.Op == token.ADD {
		out = ConcatOperands(inner, out)
	} else {
		out = append(out, be.X)
	}
	return append(out, be.Y)
}

// RootyParamIndex returns the positional index of decl's parameter named
// rootParam, or -1.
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

// RootyParamOrField returns the root expression when e is a parameter or
// struct field whose name says root/base/dir.
func RootyParamOrField(pass *analysis.Pass, e ast.Expr, bound map[types.Object]ast.Expr, params map[types.Object]bool) ast.Expr {
	switch x := ast.Unparen(e).(type) {
	case *ast.Ident:
		obj := pass.TypesInfo.ObjectOf(x)
		v, ok := obj.(*types.Var)
		if !ok {
			return nil
		}
		if !RootyName(v.Name()) {
			return nil
		}
		if v.IsField() || params[obj] {
			return x
		}
		return nil
	case *ast.SelectorExpr:
		obj := pass.TypesInfo.ObjectOf(x.Sel)
		v, ok := obj.(*types.Var)
		if ok && v.IsField() && RootyName(v.Name()) {
			return x
		}
		return nil
	default:
		return nil
	}
}

// RootyName matches the root/base/dir family: compound names like
// rootDir, baseDir, and workdir all carry the token.
func RootyName(name string) bool {
	l := strings.ToLower(name)
	return strings.Contains(l, "root") || strings.Contains(l, "base") || strings.Contains(l, "dir")
}

// IsTempRoot reports whether the root expression is a local bound to a
// throwaway directory: os.MkdirTemp or t.TempDir.
func IsTempRoot(pass *analysis.Pass, root ast.Expr, bound map[types.Object]ast.Expr) bool {
	id, ok := root.(*ast.Ident)
	if !ok {
		return false
	}
	b, ok := bound[pass.TypesInfo.ObjectOf(id)]
	if !ok {
		return false
	}
	call, ok := b.(*ast.CallExpr)
	if !ok {
		return false
	}
	if QualifiedFunc(pass, call.Fun) == "os.MkdirTemp" {
		return true
	}
	if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "TempDir" {
		return true
	}
	return false
}

func helperJoinsParam(pass *analysis.Pass, decl *ast.FuncDecl, param string) bool {
	found := false
	ast.Inspect(decl.Body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || QualifiedFunc(pass, call.Fun) != "path/filepath.Join" {
			return true
		}
		if len(call.Args) >= 2 {
			if id, ok := call.Args[0].(*ast.Ident); ok && id.Name == param {
				found = true
			}
		}
		return true
	})
	return found
}

// RootyParam returns the name of decl's first parameter named in the
// root/base/dir family, or "".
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

// CalleeDecl resolves a call to this package's function, or to the one
// method of that name on the receiver's named type; an ambiguous call
// stays unresolved.
func CalleeDecl(pass *analysis.Pass, fun ast.Expr, pkgFuncs map[string][]*ast.FuncDecl) *ast.FuncDecl {
	switch f := fun.(type) {
	case *ast.Ident:
		for _, d := range pkgFuncs[f.Name] {
			if d.Recv == nil {
				return d
			}
		}
		return nil
	case *ast.SelectorExpr:
		xid, ok := f.X.(*ast.Ident)
		if !ok {
			return nil
		}
		if pn, ok := pass.TypesInfo.ObjectOf(xid).(*types.PkgName); ok {
			if pn.Imported() != pass.Pkg {
				return nil
			}
			for _, d := range pkgFuncs[f.Sel.Name] {
				if d.Recv == nil {
					return d
				}
			}
			return nil
		}
		recv := receiverTypeName(pass, xid)
		if recv == "" {
			return nil
		}
		var match *ast.FuncDecl
		for _, d := range pkgFuncs[f.Sel.Name] {
			if d.Recv == nil || astx.RecvBaseName(d) != recv {
				continue
			}
			if match != nil {
				return nil
			}
			match = d
		}
		return match
	default:
		return nil
	}
}

func receiverTypeName(pass *analysis.Pass, x ast.Expr) string {
	t := pass.TypesInfo.TypeOf(x)
	if t == nil {
		return ""
	}
	if p, ok := t.(*types.Pointer); ok {
		t = p.Elem()
	}
	named, ok := t.(*types.Named)
	if !ok {
		return ""
	}
	return named.Obj().Name()
}

// MentionsParam reports whether e's assembly involves one of the
// function's parameters (directly, or through locals bound in this
// function), which is what makes a path component caller-controlled.
func MentionsParam(pass *analysis.Pass, e ast.Expr, bound map[types.Object]ast.Expr, params map[types.Object]bool, depth int) bool {
	if depth > 6 {
		return false
	}
	switch x := e.(type) {
	case *ast.Ident:
		obj := pass.TypesInfo.ObjectOf(x)
		if obj == nil {
			return false
		}
		if params[obj] && carriesText(obj) {
			return true
		}
		if b, ok := bound[obj]; ok {
			return MentionsParam(pass, b, bound, params, depth+1)
		}
		return false
	case *ast.BasicLit:
		return false
	default:
		hit := false
		ast.Inspect(e, func(n ast.Node) bool {
			if id, ok := n.(*ast.Ident); ok {
				obj := pass.TypesInfo.ObjectOf(id)
				if obj != nil && params[obj] && carriesText(obj) {
					hit = true
					return false
				}
				if b, ok := bound[obj]; ok && MentionsParam(pass, b, bound, params, depth+1) {
					hit = true
					return false
				}
			}
			return !hit
		})
		return hit
	}
}

func carriesText(obj types.Object) bool {
	b, ok := obj.Type().Underlying().(*types.Basic)
	if !ok {
		return true
	}
	return b.Info()&(types.IsBoolean|types.IsNumeric) == 0
}

// MentionsCall reports whether e's assembly involves (directly, or
// through locals bound in this function) a call matching pred.
func MentionsCall(pass *analysis.Pass, e ast.Expr, bound map[types.Object]ast.Expr, pred func(*ast.CallExpr) bool, depth int) bool {
	if depth > 6 {
		return false
	}
	found := false
	ast.Inspect(e, func(n ast.Node) bool {
		if found {
			return false
		}
		if call, ok := n.(*ast.CallExpr); ok && pred(call) {
			found = true
			return false
		}
		if id, ok := n.(*ast.Ident); ok {
			if obj := pass.TypesInfo.ObjectOf(id); obj != nil {
				if b, ok := bound[obj]; ok && MentionsCall(pass, b, bound, pred, depth+1) {
					found = true
					return false
				}
			}
		}
		return !found
	})
	return found
}

// Resolve follows single-value local bindings (`x := expr`), keeping the
// last binding in source order like mapwriter does.
func Resolve(pass *analysis.Pass, e ast.Expr, bound map[types.Object]ast.Expr, depth int) ast.Expr {
	for depth < 8 {
		id, ok := e.(*ast.Ident)
		if !ok {
			return e
		}
		b, ok := bound[pass.TypesInfo.ObjectOf(id)]
		if !ok {
			return e
		}
		e = b
		depth++
	}
	return e
}

// Bindings maps each local defined by an assignment or a var initializer
// to its last binding; a multi-value assignment maps each left side to
// the call on the right.
func Bindings(pass *analysis.Pass, body *ast.BlockStmt) map[types.Object]ast.Expr {
	bound := map[types.Object]ast.Expr{}
	ast.Inspect(body, func(n ast.Node) bool {
		switch st := n.(type) {
		case *ast.AssignStmt:
			if len(st.Rhs) != 1 {
				return true
			}
			for _, lhs := range st.Lhs {
				if id, ok := lhs.(*ast.Ident); ok && id.Name != "_" {
					if obj := pass.TypesInfo.ObjectOf(id); obj != nil {
						bound[obj] = st.Rhs[0]
					}
				}
			}
		case *ast.ValueSpec:
			if len(st.Values) != 1 {
				return true
			}
			for _, name := range st.Names {
				if name.Name != "_" {
					if obj := pass.TypesInfo.ObjectOf(name); obj != nil {
						bound[obj] = st.Values[0]
					}
				}
			}
		}
		return true
	})
	return bound
}

// PathBindings is Bindings with self-rebinding Join and EvalSymlinks
// calls unrolled, so `p, err = EvalSymlinks(p)` after `p := Join(root,
// k)` resolves to EvalSymlinks(Join(root, k)).
func PathBindings(pass *analysis.Pass, body *ast.BlockStmt) map[types.Object]ast.Expr {
	bound := Bindings(pass, body)
	if body == nil {
		return bound
	}
	cur := map[types.Object]ast.Expr{}
	ast.Inspect(body, func(n ast.Node) bool {
		if vs, ok := n.(*ast.ValueSpec); ok && len(vs.Values) == 1 {
			for _, name := range vs.Names {
				if obj := pass.TypesInfo.ObjectOf(name); obj != nil && name.Name != "_" {
					cur[obj] = vs.Values[0]
				}
			}
			return true
		}
		st, ok := n.(*ast.AssignStmt)
		if !ok || len(st.Rhs) != 1 {
			return true
		}
		rhs := st.Rhs[0]
		for _, lhs := range st.Lhs {
			id, ok := lhs.(*ast.Ident)
			if !ok || id.Name == "_" {
				continue
			}
			obj := pass.TypesInfo.ObjectOf(id)
			if obj == nil {
				continue
			}
			next := rhs
			prior, seeded := cur[obj]
			if call, ok := rhs.(*ast.CallExpr); ok && seeded && unrollsSelf(QualifiedFunc(pass, call.Fun)) {
				args := make([]ast.Expr, len(call.Args))
				self := false
				for i, a := range call.Args {
					args[i] = a
					if id, ok := ast.Unparen(a).(*ast.Ident); ok && pass.TypesInfo.ObjectOf(id) == obj {
						args[i] = prior
						self = true
					}
				}
				if self {
					next = &ast.CallExpr{Fun: call.Fun, Lparen: call.Lparen, Args: args, Rparen: call.Rparen}
					if bound[obj] == rhs {
						bound[obj] = next
					}
				}
			}
			cur[obj] = next
		}
		return true
	})
	return bound
}

// ParamObjects collects the function's parameter variables.
func ParamObjects(pass *analysis.Pass, fn *ast.FuncDecl) map[types.Object]bool {
	params := map[types.Object]bool{}
	if fn.Type.Params != nil {
		for _, f := range fn.Type.Params.List {
			for _, name := range f.Names {
				if obj := pass.TypesInfo.ObjectOf(name); obj != nil {
					params[obj] = true
				}
			}
		}
	}
	return params
}

// CallerParams collects the caller data a sink in fn can name: fn's
// parameters, every function literal's parameters, and ranges over them.
func CallerParams(pass *analysis.Pass, fn *ast.FuncDecl, bound map[types.Object]ast.Expr) map[types.Object]bool {
	params := ParamObjects(pass, fn)
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		lit, ok := n.(*ast.FuncLit)
		if !ok || lit.Type.Params == nil {
			return true
		}
		for _, f := range lit.Type.Params.List {
			for _, name := range f.Names {
				if obj := pass.TypesInfo.ObjectOf(name); obj != nil {
					params[obj] = true
				}
			}
		}
		return true
	})
	AddRangeVars(pass, fn.Body, bound, params)
	return params
}

// SinkParam reports which of decl's parameters a helper's sink path is:
// the bare parameter, through locals, or its filepath.Dir.
func SinkParam(pass *analysis.Pass, p ast.Expr, bound map[types.Object]ast.Expr, idx map[types.Object]int) (int, bool) {
	r := Derived(pass, p, bound)
	id, ok := r.(*ast.Ident)
	if !ok {
		return 0, false
	}
	i, ok := idx[pass.TypesInfo.ObjectOf(id)]
	return i, ok
}

// ParamIndexes maps decl's parameter objects to their positions.
func ParamIndexes(pass *analysis.Pass, decl *ast.FuncDecl) map[types.Object]int {
	out := map[types.Object]int{}
	if decl.Type.Params == nil {
		return out
	}
	i := 0
	for _, f := range decl.Type.Params.List {
		if len(f.Names) == 0 {
			i++
			continue
		}
		for _, name := range f.Names {
			if obj := pass.TypesInfo.ObjectOf(name); obj != nil {
				out[obj] = i
			}
			i++
		}
	}
	return out
}

// SinkArg is one path argument a call touches: its expression, whether
// the leaf posture maps to it, and the helper the sink happens in (""
// for a direct os.* call).
type SinkArg struct {
	Path   ast.Expr
	Leaf   bool
	Helper string
}

// HelperSinkParams summarizes, to a fixpoint, which parameters of each
// same-package function reach an unresolved sink inside it, bare or
// through filepath.Dir; the bool says every sink the parameter reaches
// is a leaf sink.
func HelperSinkParams(
	pass *analysis.Pass,
	pkgFuncs map[string][]*ast.FuncDecl,
	sinkOf func(*analysis.Pass, *ast.CallExpr, map[types.Object]ast.Expr, map[string][]*ast.FuncDecl, map[*ast.FuncDecl]map[int]bool) []SinkArg,
	resolvedHere func(*analysis.Pass, *ast.BlockStmt, SinkArg, map[types.Object]ast.Expr, []*ast.CallExpr, GuardFunc, ast.Node) bool,
	isGuard GuardFunc,
) map[*ast.FuncDecl]map[int]bool {
	helpers := map[*ast.FuncDecl]map[int]bool{}
	decls := FuncsWithBodies(pass)
	for changed := true; changed; {
		changed = false
		for _, decl := range decls {
			idx := ParamIndexes(pass, decl)
			if len(idx) == 0 {
				continue
			}
			bound := PathBindings(pass, decl.Body)
			evals := EvalSymlinkCalls(pass, decl.Body)
			ast.Inspect(decl.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				//gofastr:allow(nilmapwrite) sinkOf only looks functions up in pkgFuncs; it never writes into it
				for _, s := range sinkOf(pass, call, bound, pkgFuncs, helpers) {
					i, ok := SinkParam(pass, s.Path, bound, idx)
					if !ok || resolvedHere(pass, decl.Body, s, bound, evals, isGuard, call) {
						continue
					}
					m := helpers[decl]
					if m == nil {
						m = map[int]bool{}
						helpers[decl] = m
					}
					prev, seen := m[i]
					next := s.Leaf && (!seen || prev)
					if !seen || prev != next {
						m[i] = next
						changed = true
					}
				}
				return true
			})
		}
	}
	return helpers
}

// HelperSinkArgs lists the sink parameters a call passes to a
// same-package helper: one SinkArg per argument position the helper's
// body sinks, carrying the call-site argument.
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

// EvalSymlinkCalls collects the filepath.EvalSymlinks calls in body.
func EvalSymlinkCalls(pass *analysis.Pass, body *ast.BlockStmt) []*ast.CallExpr {
	var out []*ast.CallExpr
	ast.Inspect(body, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok &&
			QualifiedFunc(pass, call.Fun) == "path/filepath.EvalSymlinks" {
			out = append(out, call)
		}
		return true
	})
	return out
}

// SymlinkResolved reports whether the sink's path is an EvalSymlinks
// result checked against its root before the sink. A nil sink keeps the
// unordered posture.
func SymlinkResolved(pass *analysis.Pass, pathArg ast.Expr, bound map[types.Object]ast.Expr, evals []*ast.CallExpr, body *ast.BlockStmt, sink ast.Node) bool {
	return resolvedContained(pass, pathArg, bound, body, sink)
}

// ContainedParent reports whether the sink's path is filepath.Join(dir,
// filepath.Base(x)) under a contained dir: a fix for os.Mkdir only,
// which refuses an existing leaf.
func ContainedParent(pass *analysis.Pass, pathArg ast.Expr, bound map[types.Object]ast.Expr, body *ast.BlockStmt, sink ast.Node) bool {
	call, ok := Resolve(pass, pathArg, bound, 0).(*ast.CallExpr)
	if !ok || QualifiedFunc(pass, call.Fun) != "path/filepath.Join" || baseArg(pass, call, bound) == nil {
		return false
	}
	return resolvedContained(pass, call.Args[0], bound, body, sink)
}

func resolvedContained(pass *analysis.Pass, pathArg ast.Expr, bound map[types.Object]ast.Expr, body *ast.BlockStmt, sink ast.Node) bool {
	id, ok := ast.Unparen(pathArg).(*ast.Ident)
	if !ok {
		return false
	}
	obj := pass.TypesInfo.ObjectOf(id)
	call, ok := Resolve(pass, id, bound, 0).(*ast.CallExpr)
	if obj == nil || !ok || QualifiedFunc(pass, call.Fun) != "path/filepath.EvalSymlinks" {
		return false
	}
	if !dominates(call, sink, body) {
		return false
	}
	w := writeSitesIn(pass, body)
	holdsCall := func(o types.Object) bool {
		cur := o
		for i := 0; i < 8; i++ {
			if w.addr[cur] {
				return false
			}
			b, ok := bound[cur]
			if !ok {
				return false
			}
			b = ast.Unparen(b)
			if b == call {
				return true
			}
			id, ok := b.(*ast.Ident)
			if !ok || len(w.local[cur]) != 1 || b.Pos() < call.End() {
				return false
			}
			cur = pass.TypesInfo.ObjectOf(id)
		}
		return false
	}
	if !holdsCall(obj) {
		return false
	}
	resolved := map[types.Object]bool{obj: true}
	for o := range bound {
		if holdsCall(o) {
			resolved[o] = true
		}
	}
	roots, joinObjs := joinRoots(pass, call, bound)
	return ContainmentChecked(pass, body, bound, resolved, roots, joinObjs, call.End(), sink)
}

func rootKey(pass *analysis.Pass, e ast.Expr, bound map[types.Object]ast.Expr) string {
	for i := 0; i < 8; i++ {
		e = ast.Unparen(Resolve(pass, e, bound, 0))
		c, ok := e.(*ast.CallExpr)
		if !ok || len(c.Args) != 1 {
			break
		}
		q := QualifiedFunc(pass, c.Fun)
		if q != "path/filepath.EvalSymlinks" && q != "path/filepath.Abs" && q != "path/filepath.Clean" {
			break
		}
		e = c.Args[0]
	}
	return types.ExprString(e)
}

func joinRoots(pass *analysis.Pass, call *ast.CallExpr, bound map[types.Object]ast.Expr) (map[string]bool, map[types.Object]bool) {
	roots := map[string]bool{}
	objs := map[types.Object]bool{}
	if len(call.Args) != 1 {
		return roots, objs
	}
	note := func(e ast.Expr) {
		roots[rootKey(pass, e, bound)] = true
		if id, ok := ast.Unparen(e).(*ast.Ident); ok {
			if obj := pass.TypesInfo.ObjectOf(id); obj != nil {
				objs[obj] = true
			}
		}
	}
	isConst := func(a ast.Expr) bool {
		tv, ok := pass.TypesInfo.Types[a]
		return ok && tv.Value != nil
	}
	e := call.Args[0]
	for i := 0; i < 8; i++ {
		e = ast.Unparen(Resolve(pass, e, bound, 0))
		if add, ok := e.(*ast.BinaryExpr); ok && add.Op == token.ADD {
			first := ast.Expr(add)
			for {
				b, ok := ast.Unparen(first).(*ast.BinaryExpr)
				if !ok || b.Op != token.ADD {
					break
				}
				first = b.X
			}
			e = first
			note(e)
			continue
		}
		c, ok := e.(*ast.CallExpr)
		if !ok {
			break
		}
		q := QualifiedFunc(pass, c.Fun)
		if len(c.Args) == 1 && (q == "path/filepath.Dir" || q == "path/filepath.EvalSymlinks" || q == "path/filepath.Abs" || q == "path/filepath.Clean") {
			e = c.Args[0]
			continue
		}
		if q != "path/filepath.Join" || len(c.Args) < 2 {
			break
		}
		appends := false
		for _, a := range c.Args[1:] {
			appends = appends || !isConst(a)
		}
		if !appends {
			break
		}
		e = c.Args[0]
		note(e)
	}
	return roots, objs
}

// ContainmentChecked reports whether body tests one of objs against its
// root, after the resolution at after and before sink, in an if that
// refuses an outside path.
func ContainmentChecked(pass *analysis.Pass, body *ast.BlockStmt, bound map[types.Object]ast.Expr, objs map[types.Object]bool, roots map[string]bool, joinObjs map[types.Object]bool, after token.Pos, sink ast.Node) bool {
	if body == nil {
		return false
	}
	sep := targetSeparator(pass)
	assigns := assignCounts(pass, body)
	w := writeSitesIn(pass, body)
	before := func(sites []token.Pos, at token.Pos) int {
		n := 0
		for _, p := range sites {
			if p < at || w.loopCarried(p, at, after-1) {
				n++
			}
		}
		return n
	}
	identStable := func(obj types.Object, at token.Pos) (outer, ok bool) {
		if obj == nil || w.addr[obj] {
			return false, false
		}
		outer = obj.Pos() < body.Pos() || obj.Pos() > body.End()
		values := before(w.local[obj], at)
		if outer {
			values++
		}
		return outer, values <= 1
	}
	stable := func(e ast.Expr, at token.Pos) bool {
		for i := 0; i < 8; i++ {
			e = ast.Unparen(e)
			switch x := e.(type) {
			case *ast.Ident:
				obj := pass.TypesInfo.ObjectOf(x)
				outer, ok := identStable(obj, at)
				if !ok {
					return false
				}
				if b, ok := bound[obj]; ok && b.Pos() < at {
					e, at = b, b.Pos()
					if after > at && !joinObjs[obj] {
						at = after
					}
					continue
				}
				return outer
			case *ast.SelectorExpr:
				key := types.ExprString(x)
				if w.addrSel[key] || before(w.sel[key], at) > 0 {
					return false
				}
				if base, ok := ast.Unparen(x.X).(*ast.Ident); ok {
					if _, ok := identStable(pass.TypesInfo.ObjectOf(base), at); !ok {
						return false
					}
				}
				return true
			case *ast.CallExpr:
				q := QualifiedFunc(pass, x.Fun)
				if len(x.Args) != 1 || (q != "path/filepath.EvalSymlinks" && q != "path/filepath.Abs" && q != "path/filepath.Clean") {
					return true
				}
				e = x.Args[0]
			default:
				return true
			}
		}
		return true
	}
	rootOperand := func(e ast.Expr, at token.Pos) bool {
		return stable(e, at) && roots[rootKey(pass, e, bound)]
	}
	target := func(e ast.Expr) bool {
		id, ok := ast.Unparen(e).(*ast.Ident)
		return ok && objs[pass.TypesInfo.ObjectOf(id)]
	}
	isContain := func(c *ast.CallExpr) bool {
		if c.Pos() < after || len(c.Args) != 2 {
			return false
		}
		switch QualifiedFunc(pass, c.Fun) {
		case "path/filepath.Rel":
			return rootOperand(c.Args[0], c.Pos()) && target(c.Args[1])
		case "strings.HasPrefix", "strings.CutPrefix":
			if !target(c.Args[0]) || !stable(c.Args[1], c.Pos()) {
				return false
			}
			add, ok := ast.Unparen(Resolve(pass, c.Args[1], bound, 0)).(*ast.BinaryExpr)
			if !ok || add.Op != token.ADD || !rootOperand(add.X, c.Pos()) {
				return false
			}
			tv, ok := pass.TypesInfo.Types[add.Y]
			return ok && tv.Value != nil && tv.Value.Kind() == constant.String && constant.StringVal(tv.Value) == sep
		}
		return false
	}
	isPrefix := func(c *ast.CallExpr) bool {
		fn := QualifiedFunc(pass, c.Fun)
		return fn == "strings.HasPrefix" || fn == "strings.CutPrefix"
	}
	relOf := func(e ast.Expr) *ast.CallExpr {
		for depth := 0; depth < 8; depth++ {
			id, ok := ast.Unparen(e).(*ast.Ident)
			if !ok {
				break
			}
			obj := pass.TypesInfo.ObjectOf(id)
			b, ok := bound[obj]
			if !ok || assigns[obj] > 1 {
				return nil
			}
			e = b
		}
		r, ok := ast.Unparen(e).(*ast.CallExpr)
		if ok && QualifiedFunc(pass, r.Fun) == "path/filepath.Rel" && isContain(r) {
			return r
		}
		return nil
	}
	parentPrefix := ".." + sep
	const (
		forceFalse = -1
		forceTrue  = 1
		dotdot     = 1
		parent     = 2
	)
	type cover struct {
		force int
		parts map[*ast.CallExpr]int
	}
	part := func(r *ast.CallExpr, bit int) cover {
		return cover{parts: map[*ast.CallExpr]int{r: bit}}
	}
	settle := func(c cover) int {
		if c.force != 0 {
			return c.force
		}
		for call, bits := range c.parts {
			if bits == dotdot|parent && relErrRefused(pass, body, call, sink) {
				return forceTrue
			}
		}
		return 0
	}
	var outsideForces func(e ast.Expr, depth int) cover
	outsideForces = func(e ast.Expr, depth int) cover {
		if depth > 6 {
			return cover{}
		}
		switch x := ast.Unparen(e).(type) {
		case *ast.UnaryExpr:
			if x.Op == token.NOT {
				return cover{force: -settle(outsideForces(x.X, depth+1))}
			}
		case *ast.BinaryExpr:
			if x.Op == token.EQL {
				for _, pair := range [][2]ast.Expr{{x.X, x.Y}, {x.Y, x.X}} {
					if c, ok := astx.StringConstant(pass, pair[1]); ok && c == ".." && dominates(x, sink, body) {
						if r := relOf(pair[0]); r != nil {
							return part(r, dotdot)
						}
					}
				}
				return cover{}
			}
			l, r := outsideForces(x.X, depth+1), outsideForces(x.Y, depth+1)
			switch x.Op {
			case token.LOR:
				if l.force == forceTrue || r.force == forceTrue {
					return cover{force: forceTrue}
				}
				parts := map[*ast.CallExpr]int{}
				for _, side := range []cover{l, r} {
					for call, bits := range side.parts {
						parts[call] |= bits
					}
				}
				if len(parts) > 0 {
					return cover{parts: parts}
				}
				if l.force == forceFalse && r.force == forceFalse {
					return cover{force: forceFalse}
				}
			case token.LAND:
				lf, rf := settle(l), settle(r)
				if lf == forceFalse || rf == forceFalse {
					return cover{force: forceFalse}
				}
				if lf == forceTrue && rf == forceTrue {
					return cover{force: forceTrue}
				}
			}
		case *ast.Ident:
			obj := pass.TypesInfo.ObjectOf(x)
			if obj == nil || !types.Identical(obj.Type(), types.Typ[types.Bool]) || !dominates(x, sink, body) {
				return cover{}
			}
			if r, ok := Resolve(pass, x, bound, 0).(*ast.CallExpr); ok && isPrefix(r) && isContain(r) &&
				dominates(r, sink, body) {
				return cover{force: forceFalse}
			}
		case *ast.CallExpr:
			if !dominates(x, sink, body) {
				return cover{}
			}
			if isPrefix(x) && isContain(x) {
				return cover{force: forceFalse}
			}
			if QualifiedFunc(pass, x.Fun) == "path/filepath.IsLocal" && len(x.Args) == 1 && relOf(x.Args[0]) != nil {
				return cover{force: forceFalse}
			}
			if isPrefix(x) && len(x.Args) == 2 {
				if r := relOf(x.Args[0]); r != nil {
					switch c, _ := astx.StringConstant(pass, x.Args[1]); c {
					case "..":
						return part(r, dotdot|parent)
					case parentPrefix:
						return part(r, parent)
					}
				}
			}
		}
		return cover{}
	}
	holds := func(b ast.Node) bool {
		return b != nil && sink != nil && b.Pos() <= sink.Pos() && sink.End() <= b.End()
	}
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		ifs, ok := n.(*ast.IfStmt)
		if !ok || found {
			return !found
		}
		f := settle(outsideForces(ifs.Cond, 0))
		switch {
		case f == forceTrue && refuses(ifs.Body) && !holds(ifs.Body):
			found = true
		case f == forceFalse && holds(ifs.Body):
			found = true
		case f == forceFalse && !holds(ifs.Body) && !holds(ifs.Else):
			if eb, ok := ifs.Else.(*ast.BlockStmt); ok && refuses(eb) {
				found = true
			}
		}
		return !found
	})
	return found
}

// ArgTouchesPath reports whether an EvalSymlinks argument mentions a
// local bound to the same expression as the sink path — the resolved
// leaf, its Dir, or the path itself.
func ArgTouchesPath(pass *analysis.Pass, arg ast.Expr, bound map[types.Object]ast.Expr, r ast.Expr) bool {
	ra := Resolve(pass, arg, bound, 0)
	if ra == r || types.ExprString(ra) == types.ExprString(r) {
		return true
	}
	if call, ok := ra.(*ast.CallExpr); ok && QualifiedFunc(pass, call.Fun) == "path/filepath.Dir" && len(call.Args) == 1 {
		inner := Resolve(pass, call.Args[0], bound, 0)
		if inner == r || types.ExprString(inner) == types.ExprString(r) {
			return true
		}
	}
	found := false
	ast.Inspect(arg, func(n ast.Node) bool {
		id, ok := n.(*ast.Ident)
		if !ok {
			return true
		}
		if b, ok := bound[pass.TypesInfo.ObjectOf(id)]; ok {
			if b == r || types.ExprString(b) == types.ExprString(r) {
				found = true
				return false
			}
		}
		return !found
	})
	return found
}

// GuardFunc reports whether a function is a verified symlink guard: its
// body resolves or refuses symlinks (see ResolvesSymlinks). Nil means no
// function is one.
type GuardFunc func(*types.Func) bool

// SymlinkGuards finds the package's symlink guards by their bodies,
// exports a fact from newFact on each, and returns the GuardFunc that
// answers for local and imported functions.
func SymlinkGuards(pass *analysis.Pass, newFact func() analysis.Fact) GuardFunc {
	local := map[*types.Func]bool{}
	var decls []*ast.FuncDecl
	for _, f := range pass.Files {
		if IsTestFile(pass, f) || inGOROOT(pass, f) {
			continue
		}
		for _, d := range f.Decls {
			if fd, ok := d.(*ast.FuncDecl); ok && fd.Body != nil {
				decls = append(decls, fd)
			}
		}
	}
	var isGuard GuardFunc
	isGuard = func(fn *types.Func) bool {
		if fn == nil {
			return false
		}
		if fn.Pkg() == pass.Pkg {
			return local[fn]
		}
		return pass.ImportObjectFact(fn.Origin(), newFact())
	}
	for changed := true; changed; {
		changed = false
		for _, fd := range decls {
			fn, ok := pass.TypesInfo.Defs[fd.Name].(*types.Func)
			if !ok || local[fn] {
				continue
			}
			if ResolvesSymlinks(pass, fd.Body, isGuard) {
				local[fn] = true
				changed = true
			}
		}
	}
	for fn := range local {
		if fn.Exported() {
			pass.ExportObjectFact(fn, newFact())
		}
	}
	return isGuard
}

// ResolvesSymlinks reports whether body uses O_NOFOLLOW, calls a guard,
// or reads the ModeSymlink bit of an os.Lstat result it holds.
func ResolvesSymlinks(pass *analysis.Pass, body *ast.BlockStmt, isGuard GuardFunc) bool {
	lstat, found := false, false
	ast.Inspect(body, func(n ast.Node) bool {
		switch v := n.(type) {
		case *ast.CallExpr:
			switch QualifiedFunc(pass, v.Fun) {
			case "os.Lstat":
				lstat = true
			}
			if isGuard != nil && isGuard(staticCallee(pass, v.Fun)) {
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
		var first ast.Expr
		var values []ast.Expr
		switch declaration := n.(type) {
		case *ast.AssignStmt:
			if len(declaration.Lhs) > 0 {
				first = declaration.Lhs[0]
			}
			values = declaration.Rhs
		case *ast.ValueSpec:
			if len(declaration.Names) > 0 {
				first = declaration.Names[0]
			}
			values = declaration.Values
		}
		if first == nil || len(values) != 1 {
			return true
		}
		call, ok := values[0].(*ast.CallExpr)
		if !ok || QualifiedFunc(pass, call.Fun) != "os.Lstat" {
			return true
		}
		if keep != nil && !keep(call) {
			return true
		}
		if id, ok := first.(*ast.Ident); ok && id.Name != "_" {
			if obj := pass.TypesInfo.ObjectOf(id); obj != nil {
				objs[obj] = true
			}
		}
		return true
	})
	return objs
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
		if consulted {
			return false
		}
		sel, ok := n.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "ModeSymlink" {
			return true
		}
		if st := innermostStmt(stmts, sel); st != nil && mentionsObj(pass, st, bound, infos, 0) {
			consulted = true
			return false
		}
		return true
	})
	return consulted
}

func innermostStmt(stmts []ast.Stmt, n ast.Node) ast.Stmt {
	var best ast.Stmt
	for _, s := range stmts {
		if n.Pos() >= s.Pos() && n.End() <= s.End() {
			if best == nil || s.End()-s.Pos() < best.End()-best.Pos() {
				best = s
			}
		}
	}
	return best
}

func mentionsObj(pass *analysis.Pass, e ast.Node, bound map[types.Object]ast.Expr, objs map[types.Object]bool, depth int) bool {
	if depth > 2 {
		return false
	}
	found := false
	ast.Inspect(e, func(n ast.Node) bool {
		if found {
			return false
		}
		id, ok := n.(*ast.Ident)
		if !ok {
			return true
		}
		obj := pass.TypesInfo.ObjectOf(id)
		if obj == nil {
			return true
		}
		if objs[obj] {
			found = true
			return false
		}
		if b, ok := bound[obj]; ok && mentionsObj(pass, b, bound, objs, depth+1) {
			found = true
			return false
		}
		return true
	})
	return found
}

func inGOROOT(pass *analysis.Pass, f *ast.File) bool {
	root := build.Default.GOROOT
	if root == "" {
		return false
	}
	name := pass.Fset.Position(f.Pos()).Filename
	return strings.HasPrefix(name, filepath.Join(root, "src")+string(filepath.Separator))
}

// GuardsPath reports whether body calls a guard with the sink's own
// path, its Dir or a local bound to either, before the sink. A nil sink
// keeps the unordered posture.
func GuardsPath(pass *analysis.Pass, body *ast.BlockStmt, pathArg ast.Expr, bound map[types.Object]ast.Expr, isGuard GuardFunc, sink ast.Node) bool {
	if isGuard == nil || pathArg == nil {
		return false
	}
	r := Resolve(pass, pathArg, bound, 0)
	rs := types.ExprString(r)
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || found {
			return !found
		}
		if !isGuard(staticCallee(pass, call.Fun)) {
			return true
		}
		if !dominates(call, sink, body) {
			return true
		}
		for _, a := range call.Args {
			ra := Resolve(pass, a, bound, 0)
			if ra == r || types.ExprString(ra) == rs || ArgTouchesPath(pass, a, bound, r) {
				found = true
				return false
			}
		}
		return true
	})
	return found
}

func staticCallee(pass *analysis.Pass, fun ast.Expr) *types.Func {
	switch f := ast.Unparen(fun).(type) {
	case *ast.Ident:
		fn, _ := pass.TypesInfo.Uses[f].(*types.Func)
		return fn
	case *ast.SelectorExpr:
		fn, _ := pass.TypesInfo.Uses[f.Sel].(*types.Func)
		return fn
	case *ast.IndexExpr:
		return staticCallee(pass, f.X)
	}
	return nil
}

// LstatLeafCheck reports whether body Lstats the sink's own target
// before it and reads the ModeSymlink bit of that FileInfo. A nil sink
// keeps the unordered posture.
func LstatLeafCheck(pass *analysis.Pass, body *ast.BlockStmt, pathArg ast.Expr, bound map[types.Object]ast.Expr, sink ast.Node) bool {
	r := Resolve(pass, pathArg, bound, 0)
	var touching *ast.CallExpr
	ast.Inspect(body, func(n ast.Node) bool {
		if touching != nil {
			return false
		}
		call, ok := n.(*ast.CallExpr)
		if !ok || QualifiedFunc(pass, call.Fun) != "os.Lstat" {
			return true
		}
		if !dominates(call, sink, body) {
			return true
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
	return consultsModeSymlink(pass, body, bound, lstatInfoObjs(pass, body, func(c *ast.CallExpr) bool {
		return c == touching
	}))
}

func dominates(check, sink ast.Node, body *ast.BlockStmt) bool {
	if sink == nil || body == nil {
		return true
	}
	if check == nil || check.Pos() > sink.Pos() {
		return false
	}
	parents := dominance.Parents(body)
	for _, list := range dominance.Prefix(sink, parents, body) {
		for _, st := range list {
			if spineHolds(st, check) {
				return true
			}
		}
	}
	cur := sink
	for {
		p, ok := parents[cur]
		if !ok || p == nil || p == body {
			return false
		}
		if st, ok := p.(ast.Stmt); ok && spineHolds(st, check) {
			return true
		}
		cur = p
	}
}

func spineHolds(n ast.Node, check ast.Node) bool {
	for _, part := range dominance.Spine(n) {
		if e, ok := part.(ast.Expr); ok && e.Pos() <= check.Pos() && check.End() <= e.End() {
			return true
		}
	}
	return false
}

// FlagMentions reports whether e's flag expression mentions any of the
// named os.OpenFile flag bits.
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

// HasWriteFlag reports whether the os.OpenFile flag expression contains
// any of the write/create bits.
func HasWriteFlag(e ast.Expr) bool {
	return FlagMentions(e, "O_CREATE", "O_WRONLY", "O_RDWR", "O_APPEND", "O_TRUNC")
}

// QualifiedFunc renders a selector callee as "importpath.Func",
// resolving the package through the type checker so an aliased import
// still matches (and path/filepath reports its full path, not
// "filepath").
func QualifiedFunc(pass *analysis.Pass, fun ast.Expr) string {
	sel, ok := fun.(*ast.SelectorExpr)
	if !ok {
		return ""
	}
	x, ok := sel.X.(*ast.Ident)
	if !ok {
		return ""
	}
	pn, ok := pass.TypesInfo.ObjectOf(x).(*types.PkgName)
	if !ok {
		return ""
	}
	return pn.Imported().Path() + "." + sel.Sel.Name
}

// ArgAt returns call's i-th argument, or nil.
func ArgAt(call *ast.CallExpr, i int) ast.Expr {
	if len(call.Args) > i {
		return call.Args[i]
	}
	return nil
}

// AddRangeVars marks the key and value of a range directly over a
// parameter, or a field of one, as caller data.
func AddRangeVars(pass *analysis.Pass, body *ast.BlockStmt, bound map[types.Object]ast.Expr, params map[types.Object]bool) {
	if body == nil {
		return
	}
	ast.Inspect(body, func(n ast.Node) bool {
		rs, ok := n.(*ast.RangeStmt)
		if !ok || !rangesParam(pass, rs.X, params) {
			return true
		}
		for _, e := range []ast.Expr{rs.Key, rs.Value} {
			if id, ok := e.(*ast.Ident); ok && id.Name != "_" {
				if obj := pass.TypesInfo.ObjectOf(id); obj != nil {
					params[obj] = true
				}
			}
		}
		return true
	})
}

func rangesParam(pass *analysis.Pass, e ast.Expr, params map[types.Object]bool) bool {
	for {
		switch x := ast.Unparen(e).(type) {
		case *ast.Ident:
			obj := pass.TypesInfo.ObjectOf(x)
			return obj != nil && params[obj]
		case *ast.SelectorExpr:
			e = x.X
		default:
			return false
		}
	}
}

func relErrRefused(pass *analysis.Pass, body *ast.BlockStmt, r *ast.CallExpr, sink ast.Node) bool {
	var errObj types.Object
	var at token.Pos
	ast.Inspect(body, func(n ast.Node) bool {
		st, ok := n.(*ast.AssignStmt)
		if !ok || len(st.Rhs) != 1 || len(st.Lhs) != 2 || ast.Unparen(st.Rhs[0]) != r {
			return errObj == nil
		}
		if id, ok := st.Lhs[1].(*ast.Ident); ok && id.Name != "_" {
			errObj, at = pass.TypesInfo.ObjectOf(id), st.End()
		}
		return false
	})
	if errObj == nil {
		return false
	}
	reassigned := func(before token.Pos) bool {
		found := false
		ast.Inspect(body, func(n ast.Node) bool {
			st, ok := n.(*ast.AssignStmt)
			if found || !ok {
				return !found
			}
			for _, lhs := range st.Lhs {
				if id, ok := lhs.(*ast.Ident); ok && pass.TypesInfo.ObjectOf(id) == errObj && st.Pos() >= at && st.Pos() < before {
					found = true
				}
			}
			return !found
		})
		return found
	}
	var hasErrNil func(e ast.Expr) bool
	hasErrNil = func(e ast.Expr) bool {
		x, ok := ast.Unparen(e).(*ast.BinaryExpr)
		if !ok {
			return false
		}
		if x.Op == token.LOR {
			return hasErrNil(x.X) || hasErrNil(x.Y)
		}
		if x.Op != token.NEQ {
			return false
		}
		isErr := func(e ast.Expr) bool {
			id, ok := ast.Unparen(e).(*ast.Ident)
			return ok && pass.TypesInfo.ObjectOf(id) == errObj
		}
		isNil := func(e ast.Expr) bool {
			id, ok := ast.Unparen(e).(*ast.Ident)
			return ok && id.Name == "nil"
		}
		return (isErr(x.X) && isNil(x.Y)) || (isNil(x.X) && isErr(x.Y))
	}
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		ifs, ok := n.(*ast.IfStmt)
		if found || !ok {
			return !found
		}
		if ifs.Cond.Pos() > at && hasErrNil(ifs.Cond) && refuses(ifs.Body) &&
			!(ifs.Body.Pos() <= sink.Pos() && sink.End() <= ifs.Body.End()) &&
			dominates(ifs.Cond, sink, body) && !reassigned(ifs.Cond.Pos()) {
			found = true
		}
		return !found
	})
	return found
}

type writeSites struct {
	local   map[types.Object][]token.Pos
	sel     map[string][]token.Pos
	addr    map[types.Object]bool
	addrSel map[string]bool
	loops   []ast.Node
}

func (w *writeSites) loopCarried(a, b, call token.Pos) bool {
	for _, l := range w.loops {
		in := func(p token.Pos) bool { return l.Pos() <= p && p < l.End() }
		if in(a) && in(b) && !in(call) {
			return true
		}
	}
	return false
}

func plainOperand(e ast.Expr) bool {
	switch x := ast.Unparen(e).(type) {
	case *ast.Ident:
		return true
	case *ast.SelectorExpr:
		return plainOperand(x.X)
	}
	return false
}

func writeSitesIn(pass *analysis.Pass, body *ast.BlockStmt) *writeSites {
	w := &writeSites{
		local:   map[types.Object][]token.Pos{},
		sel:     map[string][]token.Pos{},
		addr:    map[types.Object]bool{},
		addrSel: map[string]bool{},
	}
	lhs := func(e ast.Expr, at token.Pos) {
		switch x := ast.Unparen(e).(type) {
		case *ast.Ident:
			if obj := pass.TypesInfo.ObjectOf(x); obj != nil && x.Name != "_" {
				w.local[obj] = append(w.local[obj], at)
			}
		case *ast.SelectorExpr:
			key := types.ExprString(x)
			w.sel[key] = append(w.sel[key], at)
		}
	}
	ast.Inspect(body, func(n ast.Node) bool {
		switch st := n.(type) {
		case *ast.AssignStmt:
			for _, e := range st.Lhs {
				lhs(e, st.Pos())
			}
			if len(st.Lhs) == 1 && len(st.Rhs) == 1 {
				if id, ok := st.Lhs[0].(*ast.Ident); ok && id.Name == "_" {
					if u, ok := ast.Unparen(st.Rhs[0]).(*ast.UnaryExpr); ok && u.Op == token.AND && plainOperand(u.X) {
						return false
					}
				}
			}
		case *ast.ValueSpec:
			for _, name := range st.Names {
				lhs(name, st.Pos())
			}
		case *ast.ForStmt:
			w.loops = append(w.loops, st)
		case *ast.RangeStmt:
			w.loops = append(w.loops, st)
			if st.Key != nil {
				lhs(st.Key, st.Pos())
			}
			if st.Value != nil {
				lhs(st.Value, st.Pos())
			}
		case *ast.UnaryExpr:
			if st.Op != token.AND {
				return true
			}
			switch x := ast.Unparen(st.X).(type) {
			case *ast.Ident:
				if obj := pass.TypesInfo.ObjectOf(x); obj != nil {
					w.addr[obj] = true
				}
			case *ast.SelectorExpr:
				w.addrSel[types.ExprString(x)] = true
			}
		}
		return true
	})
	return w
}

func assignCounts(pass *analysis.Pass, body *ast.BlockStmt) map[types.Object]int {
	counts := map[types.Object]int{}
	ast.Inspect(body, func(n ast.Node) bool {
		switch st := n.(type) {
		case *ast.AssignStmt:
			for _, lhs := range st.Lhs {
				if id, ok := lhs.(*ast.Ident); ok && id.Name != "_" {
					if obj := pass.TypesInfo.ObjectOf(id); obj != nil {
						counts[obj]++
					}
				}
			}
		case *ast.ValueSpec:
			for _, name := range st.Names {
				if obj := pass.TypesInfo.ObjectOf(name); obj != nil && name.Name != "_" {
					counts[obj]++
				}
			}
		case *ast.IncDecStmt:
			if id, ok := st.X.(*ast.Ident); ok {
				if obj := pass.TypesInfo.ObjectOf(id); obj != nil {
					counts[obj]++
				}
			}
		}
		return true
	})
	return counts
}

func targetSeparator(pass *analysis.Pass) string {
	for _, imp := range pass.Pkg.Imports() {
		if imp.Path() != "path/filepath" {
			continue
		}
		if c, ok := imp.Scope().Lookup("Separator").(*types.Const); ok {
			if v, ok := constant.Int64Val(c.Val()); ok {
				return string(rune(v))
			}
		}
	}
	return "/"
}

func refuses(b *ast.BlockStmt) bool {
	if b == nil || len(b.List) == 0 {
		return false
	}
	switch st := b.List[len(b.List)-1].(type) {
	case *ast.ReturnStmt:
		return true
	case *ast.BranchStmt:
		return st.Label == nil && (st.Tok == token.BREAK || st.Tok == token.CONTINUE)
	case *ast.ExprStmt:
		if c, ok := st.X.(*ast.CallExpr); ok {
			if id, ok := c.Fun.(*ast.Ident); ok && id.Name == "panic" {
				return true
			}
		}
	}
	return false
}
