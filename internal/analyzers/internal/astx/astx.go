// Package astx holds the small go/analysis helpers the repo analyzers
// share: each answers one syntactic or type question and decides
// nothing.
package astx

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"iter"
	"maps"
	"strings"
	"unicode"

	"golang.org/x/tools/go/analysis"

	"github.com/DonaldMurillo/gofastr/internal/astbase"
)

// AllFuncs yields every function body in f: declarations plus literals
// (handlers are usually literals returned from factories).
func AllFuncs(f *ast.File) []ast.Node {
	var out []ast.Node
	for _, d := range f.Decls {
		if fn, ok := d.(*ast.FuncDecl); ok && fn.Body != nil {
			out = append(out, fn)
		}
	}
	ast.Inspect(f, func(n ast.Node) bool {
		if lit, ok := n.(*ast.FuncLit); ok && lit.Body != nil {
			out = append(out, lit)
		}
		return true
	})
	return out
}

// AllBodies yields every function body in the given files: declaration
// bodies plus function literals (handlers are usually literals returned
// from factories).
func AllBodies(files ...*ast.File) []*ast.BlockStmt {
	var bodies []*ast.BlockStmt
	for _, f := range files {
		ast.Inspect(f, func(n ast.Node) bool {
			switch fn := n.(type) {
			case *ast.FuncDecl:
				if fn.Body != nil {
					bodies = append(bodies, fn.Body)
				}
			case *ast.FuncLit:
				bodies = append(bodies, fn.Body)
			}
			return true
		})
	}
	return bodies
}

// BodyOf returns the function node's body, nil when it has none.
func BodyOf(fn ast.Node) *ast.BlockStmt {
	switch fn := fn.(type) {
	case *ast.FuncDecl:
		return fn.Body
	case *ast.FuncLit:
		return fn.Body
	}
	return nil
}

// CalleeFunc resolves a callee expression to its *types.Func through the
// type checker, for a plain identifier or a selector.
func CalleeFunc(pass *analysis.Pass, fun ast.Expr) (*types.Func, bool) {
	switch f := fun.(type) {
	case *ast.Ident:
		fn, ok := pass.TypesInfo.Uses[f].(*types.Func)
		return fn, ok
	case *ast.SelectorExpr:
		fn, ok := pass.TypesInfo.Uses[f.Sel].(*types.Func)
		return fn, ok
	}
	return nil, false
}

// FuncDecls indexes package functions and methods with bodies by their
// objects.
func FuncDecls(pass *analysis.Pass) map[*types.Func]*ast.FuncDecl {
	return maps.Collect(EachFuncDecl(pass))
}

// EachFuncDecl yields every function with a body in file order, for a walk whose answer depends on it.
func EachFuncDecl(pass *analysis.Pass) iter.Seq2[*types.Func, *ast.FuncDecl] {
	return func(yield func(*types.Func, *ast.FuncDecl) bool) {
		for _, f := range pass.Files {
			for _, d := range f.Decls {
				fd, ok := d.(*ast.FuncDecl)
				if !ok || fd.Body == nil {
					continue
				}
				if fn, ok := pass.TypesInfo.Defs[fd.Name].(*types.Func); ok && !yield(fn, fd) {
					return
				}
			}
		}
	}
}

// DeferredBodies yields bodies reached by defers in the selected files.
func DeferredBodies(pass *analysis.Pass, includeFile func(*ast.File) bool) iter.Seq[*ast.BlockStmt] {
	return func(yield func(*ast.BlockStmt) bool) {
		decls := FuncDecls(pass)
		for _, f := range pass.Files {
			if !includeFile(f) {
				continue
			}
			for n := range ast.Preorder(f) {
				ds, ok := n.(*ast.DeferStmt)
				if !ok {
					continue
				}
				var body *ast.BlockStmt
				switch fun := ast.Unparen(ds.Call.Fun).(type) {
				case *ast.FuncLit:
					body = fun.Body
				default:
					if fn, ok := CalleeFunc(pass, fun); ok {
						if fd := decls[fn.Origin()]; fd != nil {
							body = fd.Body
						}
					}
				}
				if body != nil && !yield(body) {
					return
				}
			}
		}
	}
}

// ReceiverIs reports whether fn has the named receiver type, after
// dereferencing.
func ReceiverIs(fn *types.Func, pkg, name string) bool {
	sig := fn.Signature()
	return sig.Recv() != nil && IsNamed(Deref(sig.Recv().Type()), pkg, name)
}

// FirstWord returns the leading camel-case word of name, lowercased.
func FirstWord(name string) string {
	rs := []rune(name)
	for i := 1; i < len(rs); i++ {
		if unicode.IsUpper(rs[i]) {
			return strings.ToLower(string(rs[:i]))
		}
	}
	return strings.ToLower(name)
}

// EqualFoldStringLiteral compares the text of a string literal with
// want.
func EqualFoldStringLiteral(e ast.Expr, want string) bool {
	lit, ok := e.(*ast.BasicLit)
	return ok && lit.Kind == token.STRING && strings.EqualFold(strings.Trim(lit.Value, "\"'`"), want)
}

// CalleeName renders a callee's base name (an identifier or a selector's
// Sel), "" for any other expression.
func CalleeName(fun ast.Expr) string {
	switch f := fun.(type) {
	case *ast.Ident:
		return f.Name
	case *ast.SelectorExpr:
		return f.Sel.Name
	}
	return ""
}

// Deref strips one pointer level from t.
func Deref(t types.Type) types.Type {
	if ptr, ok := t.(*types.Pointer); ok {
		return ptr.Elem()
	}
	return t
}

// FieldOf returns the struct field a selector expression e names, or nil
// when e is not a selector or names something other than a field.
func FieldOf(pass *analysis.Pass, e ast.Expr) *types.Var {
	sel, ok := ast.Unparen(e).(*ast.SelectorExpr)
	if !ok {
		return nil
	}
	v, ok := pass.TypesInfo.Uses[sel.Sel].(*types.Var)
	if !ok || !v.IsField() {
		return nil
	}
	return v
}

// CollectLiterals appends body and every function-literal body nested
// inside it (recursively) to out.
func CollectLiterals(body *ast.BlockStmt, out *[]*ast.BlockStmt) {
	ast.Inspect(body, func(n ast.Node) bool {
		if lit, ok := n.(*ast.FuncLit); ok {
			*out = append(*out, lit.Body)
			CollectLiterals(lit.Body, out)
			return false
		}
		return true
	})
}

// EvenOffsetArgs returns the message and value arguments of a slog-style
// key-value call — the even offsets, shifted one for the *Context forms.
func EvenOffsetArgs(call *ast.CallExpr) []ast.Expr {
	sel, _ := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	start := 0
	if sel != nil && strings.HasSuffix(sel.Sel.Name, "Context") {
		start = 1
	}
	var out []ast.Expr
	for i := start; i < len(call.Args); i += 2 {
		out = append(out, call.Args[i])
	}
	return out
}

// RecordLocalBindings records paired assignments, the first of two tuple
// results, and single-name value specs at n.
func RecordLocalBindings(pass *analysis.Pass, n ast.Node, bound map[types.Object]ast.Expr) {
	bind := func(lhs ast.Expr, rhs ast.Expr) {
		if id, ok := lhs.(*ast.Ident); ok && id.Name != "_" {
			if obj := pass.TypesInfo.ObjectOf(id); obj != nil {
				bound[obj] = rhs
			}
		}
	}
	switch st := n.(type) {
	case *ast.AssignStmt:
		if st.Tok != token.ASSIGN && st.Tok != token.DEFINE {
			return
		}
		switch {
		case len(st.Lhs) == len(st.Rhs):
			for i, lhs := range st.Lhs {
				bind(lhs, st.Rhs[i])
			}
		case len(st.Lhs) == 2 && len(st.Rhs) == 1:
			bind(st.Lhs[0], st.Rhs[0])
		}
	case *ast.ValueSpec:
		if len(st.Names) == 1 && len(st.Values) == 1 {
			bind(st.Names[0], st.Values[0])
		}
	}
}

// FlipComparison mirrors a comparison operator so the subject can be
// treated as the left operand.
func FlipComparison(op token.Token) token.Token {
	switch op {
	case token.LSS:
		return token.GTR
	case token.LEQ:
		return token.GEQ
	case token.GTR:
		return token.LSS
	case token.GEQ:
		return token.LEQ
	}
	return op
}

// IsNamed reports whether t is the named type pkgPath.name.
func IsNamed(t types.Type, pkgPath, name string) bool {
	n, ok := t.(*types.Named)
	if !ok {
		return false
	}
	obj := n.Obj()
	return obj.Pkg() != nil && obj.Pkg().Path() == pkgPath && obj.Name() == name
}

// IsRecover reports whether e is the builtin recover() call, parentheses
// stripped.
func IsRecover(pass *analysis.Pass, e ast.Expr) bool {
	call, ok := ast.Unparen(e).(*ast.CallExpr)
	if !ok {
		return false
	}
	id, ok := ast.Unparen(call.Fun).(*ast.Ident)
	if !ok || id.Name != "recover" {
		return false
	}
	_, ok = pass.TypesInfo.ObjectOf(id).(*types.Builtin)
	return ok
}

// IsString reports whether t's underlying type is a string, untyped
// strings included (the types.IsString bit, not Kind() == String).
func IsString(t types.Type) bool {
	if t == nil {
		return false
	}
	b, ok := t.Underlying().(*types.Basic)
	return ok && b.Info()&types.IsString != 0
}

// MapUnderlying returns x's underlying *types.Map.
func MapUnderlying(pass *analysis.Pass, x ast.Expr) (*types.Map, bool) {
	tv, ok := pass.TypesInfo.Types[x]
	if !ok || tv.Type == nil {
		return nil, false
	}
	m, ok := tv.Type.Underlying().(*types.Map)
	return m, ok
}

// NamedOf returns the named type behind t, or the named type behind one
// pointer level (*T), or nil.
func NamedOf(t types.Type) *types.Named {
	n, _ := Deref(t).(*types.Named)
	return n
}

// PkgFuncName renders a selector callee as "pkg.Func", resolving the
// package through the type checker so an aliased import still resolves
// to the real package name.
func PkgFuncName(pass *analysis.Pass, fun ast.Expr) string {
	sel, ok := fun.(*ast.SelectorExpr)
	if !ok {
		return ""
	}
	id, ok := sel.X.(*ast.Ident)
	if !ok {
		return ""
	}
	pkg, ok := pass.TypesInfo.Uses[id].(*types.PkgName)
	if !ok {
		return ""
	}
	return pkg.Imported().Name() + "." + sel.Sel.Name
}

// PkgPathOf renders the imported package path behind a selector's X, ""
// when X is not a package identifier.
func PkgPathOf(pass *analysis.Pass, sel *ast.SelectorExpr) string {
	id, ok := sel.X.(*ast.Ident)
	if !ok {
		return ""
	}
	pkg, ok := pass.TypesInfo.Uses[id].(*types.PkgName)
	if !ok {
		return ""
	}
	return pkg.Imported().Path()
}

// QualifiedCallee renders a call target as "pkg.Func" through the type
// checker: a selector through its import-resolved package (aliased
// imports included, PkgFuncName's walk), a plain identifier through its
// *types.Func's package — so a dot-imported or package-local function
// resolves the same way.
func QualifiedCallee(pass *analysis.Pass, fun ast.Expr) string {
	switch f := fun.(type) {
	case *ast.SelectorExpr:
		return PkgFuncName(pass, f)
	case *ast.Ident:
		if fn, ok := pass.TypesInfo.Uses[f].(*types.Func); ok && fn.Pkg() != nil {
			return fn.Pkg().Name() + "." + fn.Name()
		}
	}
	return ""
}

// ReceiverTypeName returns the name of the same-package named type
// behind x (one pointer level stripped), or "" for anything else —
// foreign-package types never match, so a method map keyed by this
// package's receiver names cannot collide with them.
func ReceiverTypeName(pass *analysis.Pass, x ast.Expr) string {
	tv, ok := pass.TypesInfo.Types[x]
	if !ok {
		return ""
	}
	t := tv.Type
	if p, ok := t.(*types.Pointer); ok {
		t = p.Elem()
	}
	if named, ok := t.(*types.Named); ok && named.Obj() != nil && named.Obj().Pkg() == pass.Pkg {
		return named.Obj().Name()
	}
	return ""
}

// RecvBaseName returns the identifier at the base of fd's receiver type
// (T or *T), or "" — including when fd has no receiver.
func RecvBaseName(fd *ast.FuncDecl) string {
	return astbase.RecvBaseName(fd)
}

// ResolveCall maps a callee expression to a package-local declaration: a
// plain function by name, a same-package qualified call by function
// name, a method by its receiver's named type.
func ResolveCall(pass *analysis.Pass, fun ast.Expr, funcs, methods map[string][]*ast.FuncDecl) *ast.FuncDecl {
	switch e := fun.(type) {
	case *ast.Ident:
		if decls := funcs[e.Name]; len(decls) == 1 {
			return decls[0]
		}
	case *ast.SelectorExpr:
		id, ok := e.X.(*ast.Ident)
		if !ok {
			return nil
		}
		use := pass.TypesInfo.Uses[id]
		if pn, isPkg := use.(*types.PkgName); isPkg {
			if pn.Imported() == pass.Pkg {
				if decls := funcs[e.Sel.Name]; len(decls) == 1 {
					return decls[0]
				}
			}
			return nil
		}
		if base := ReceiverTypeName(pass, e.X); base != "" {
			if decls := methods[base+"."+e.Sel.Name]; len(decls) == 1 {
				return decls[0]
			}
		}
	}
	return nil
}

// SplitWords splits an identifier into its camelCase / underscore words:
// confirmationCode -> [confirmation Code], api_key -> [api key], APIKey
// -> [API Key], zipcode -> [zipcode].
func SplitWords(name string) []string {
	runes := []rune(name)
	var words []string
	start := 0
	for i := 1; i < len(runes); i++ {
		prev, cur := runes[i-1], runes[i]
		switch {
		case cur == '_' || !unicode.IsLetter(cur) && !unicode.IsDigit(cur):
			if start < i {
				words = append(words, string(runes[start:i]))
			}
			start = i + 1
		case unicode.IsUpper(cur) && unicode.IsLower(prev),
			unicode.IsUpper(cur) && unicode.IsUpper(prev) && i+1 < len(runes) && unicode.IsLower(runes[i+1]):
			if start < i {
				words = append(words, string(runes[start:i]))
			}
			start = i
		}
	}
	if start < len(runes) {
		words = append(words, string(runes[start:]))
	}
	return words
}

// StringConstant returns the constant string value of e (a basic literal
// or a named string constant), reporting whether e has one.
func StringConstant(pass *analysis.Pass, e ast.Expr) (string, bool) {
	tv, ok := pass.TypesInfo.Types[e]
	if !ok || tv.Value == nil || tv.Value.Kind() != constant.String {
		return "", false
	}
	return constant.StringVal(tv.Value), true
}

// DirectRecover: the guard's body calls recover() on every path and
// never panics again.
func DirectRecover(pass *analysis.Pass, body *ast.BlockStmt) bool {
	isBuiltin := func(expression ast.Expr, name string) bool {
		call, ok := ast.Unparen(expression).(*ast.CallExpr)
		if !ok {
			return false
		}
		identifier, ok := ast.Unparen(call.Fun).(*ast.Ident)
		if !ok || identifier.Name != name {
			return false
		}
		_, builtin := pass.TypesInfo.ObjectOf(identifier).(*types.Builtin)
		return builtin
	}
	panics := false
	ast.Inspect(body, func(x ast.Node) bool {
		if expression, ok := x.(ast.Expr); ok && isBuiltin(expression, "panic") {
			panics = true
		}
		return !panics
	})
	if panics || len(body.List) == 0 {
		return false
	}
	var recovers func(node ast.Node) bool
	recovers = func(node ast.Node) bool {
		if node == nil {
			return false
		}
		found := false
		ast.Inspect(node, func(x ast.Node) bool {
			switch x := x.(type) {
			case *ast.FuncLit, *ast.DeferStmt:
				return false
			case *ast.BinaryExpr:
				if x.Op == token.LAND || x.Op == token.LOR {
					found = found || recovers(x.X)
					return false
				}
			case ast.Expr:
				if IsRecover(pass, x) {
					found = true
				}
			}
			return !found
		})
		return found
	}
	switch first := body.List[0].(type) {
	case *ast.AssignStmt, *ast.ExprStmt, *ast.DeclStmt, *ast.ReturnStmt:
		return recovers(first)
	case *ast.IfStmt:
		return recovers(first.Init) || recovers(first.Cond)
	case *ast.SwitchStmt:
		return recovers(first.Init) || recovers(first.Tag)
	case *ast.TypeSwitchStmt:
		return recovers(first.Init) || recovers(first.Assign)
	}
	return false
}
