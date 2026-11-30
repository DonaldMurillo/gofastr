// Package resolvedial reports an SSRF guard that resolves a host name,
// checks the answer and then lets the transport resolve the name again to
// dial it: a RoundTrip after the lookup with no rewrite of the request
// target, or a dial-time guard installed only when the client's Transport
// is nil. A name whose owner controls its DNS answers public to the check
// and internal to the dial. Check the dialled address at dial time with
// netguard.GuardedTransport or GuardPlainTransport, or a DialContext that
// dials the IP it checked.
package resolvedial

import (
	"go/ast"
	"go/token"
	"go/types"
	"maps"
	"slices"

	"golang.org/x/tools/go/analysis"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/astx"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/pathflow"
)

var Analyzer = &analysis.Analyzer{
	Name:      "resolvedial",
	Doc:       "report SSRF guards that resolve and check a host, then let the transport resolve it again at dial time (DNS rebinding)",
	Run:       run,
	FactTypes: []analysis.Fact{(*resolvesHost)(nil)},
}

const advice = "check the dialled address in a dial-time hook (netguard.GuardedTransport / GuardPlainTransport, or a DialContext that dials the IP it checked)"

type resolvesHost struct{}

func (*resolvesHost) AFact() {}

func (*resolvesHost) String() string { return "resolvesHost" }

var lookups = map[string]bool{
	"net.LookupIP":                 true,
	"net.LookupHost":               true,
	"(*net.Resolver).LookupIPAddr": true,
	"(*net.Resolver).LookupIP":     true,
	"(*net.Resolver).LookupHost":   true,
	"(*net.Resolver).LookupNetIP":  true,
}

func run(pass *analysis.Pass) (any, error) {
	var fns []*ast.FuncDecl
	var files []*ast.File
	for _, f := range pass.Files {
		if pathflow.IsTestFile(pass, f) {
			continue
		}
		files = append(files, f)
		for _, d := range f.Decls {
			if fn, ok := d.(*ast.FuncDecl); ok && fn.Body != nil {
				fns = append(fns, fn)
			}
		}
	}
	local := resolvers(pass, fns)
	for _, obj := range slices.SortedFunc(maps.Keys(local), func(a, b *types.Func) int { return int(a.Pos() - b.Pos()) }) {
		if !obj.Exported() {
			continue
		}
		pass.ExportObjectFact(obj, &resolvesHost{})
	}
	for _, f := range files {
		for _, fn := range astx.AllFuncs(f) {
			checkBody(pass, astx.BodyOf(fn), local)
		}
	}
	return nil, nil
}

func resolvers(pass *analysis.Pass, fns []*ast.FuncDecl) map[*types.Func]bool {
	local := map[*types.Func]bool{}
	for changed := true; changed; {
		changed = false
		for _, fn := range fns {
			obj, ok := pass.TypesInfo.Defs[fn.Name].(*types.Func)
			if !ok || local[obj] {
				continue
			}
			found := false
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				if found {
					return false
				}
				if call, ok := n.(*ast.CallExpr); ok && isResolve(pass, call, local) {
					found = true
				}
				return true
			})
			if found {
				local[obj] = true
				changed = true
			}
		}
	}
	return local
}

func isResolve(pass *analysis.Pass, call *ast.CallExpr, local map[*types.Func]bool) bool {
	fn, ok := astx.CalleeFunc(pass, ast.Unparen(call.Fun))
	if !ok {
		return false
	}
	fn = fn.Origin()
	if lookups[fn.FullName()] {
		return true
	}
	if local[fn] {
		return true
	}
	if fn.Pkg() != nil && fn.Pkg() != pass.Pkg {
		var fact resolvesHost
		return pass.ImportObjectFact(fn, &fact)
	}
	return false
}

func checkBody(pass *analysis.Pass, body *ast.BlockStmt, local map[*types.Func]bool) {
	if body == nil {
		return
	}
	firstResolve := token.NoPos
	var rewrites []token.Pos
	var trips []*ast.CallExpr
	var nilInstalls []ast.Node
	ast.Inspect(body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.CallExpr:
			if isResolve(pass, n, local) && (firstResolve == token.NoPos || n.Pos() < firstResolve) {
				firstResolve = n.Pos()
			}
			if isRoundTrip(pass, n) {
				trips = append(trips, n)
			}
		case *ast.AssignStmt:
			for _, lhs := range n.Lhs {
				if rewritesTarget(pass, lhs) {
					rewrites = append(rewrites, n.Pos())
				}
			}
		case *ast.IfStmt:
			if n.Else == nil && nilTransportInstall(pass, n.Cond, n.Body.List) {
				nilInstalls = append(nilInstalls, n)
			}
		case *ast.SwitchStmt:
			nilInstalls = append(nilInstalls, nilOnlySwitchCases(pass, n)...)
		}
		return true
	})
	if firstResolve == token.NoPos {
		return
	}
	for _, call := range trips {
		if call.Pos() > firstResolve && !rewrittenBefore(rewrites, call.Pos()) {
			pass.Reportf(call.Pos(),
				"resolvedial: RoundTrip after a resolve-and-check lets the inner transport resolve the host again to dial; a DNS-rebinding name answers public to the check and internal to the dial (%s)", advice)
		}
	}
	for _, s := range nilInstalls {
		pass.Reportf(s.Pos(),
			"resolvedial: the dial-time guard is installed only when Transport is nil; a caller-supplied transport re-resolves at dial after the resolve-and-check passed, so DNS rebinding reaches internal addresses (%s)", advice)
	}
}

func isRoundTrip(pass *analysis.Pass, call *ast.CallExpr) bool {
	sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "RoundTrip" || len(call.Args) != 1 {
		return false
	}
	fn, ok := pass.TypesInfo.Uses[sel.Sel].(*types.Func)
	if !ok {
		return false
	}
	sig, ok := fn.Type().(*types.Signature)
	if !ok || sig.Recv() == nil || sig.Params().Len() != 1 || sig.Results().Len() != 2 {
		return false
	}
	return isHTTP(sig.Params().At(0).Type(), "Request", true) &&
		isHTTP(sig.Results().At(0).Type(), "Response", true)
}

func rewritesTarget(pass *analysis.Pass, lhs ast.Expr) bool {
	sel, ok := ast.Unparen(lhs).(*ast.SelectorExpr)
	if !ok {
		return false
	}
	t := pass.TypesInfo.TypeOf(sel.X)
	if t == nil {
		return false
	}
	switch sel.Sel.Name {
	case "Host":
		return astx.IsNamed(astx.Deref(t), "net/url", "URL")
	case "URL":
		return isHTTP(t, "Request", false)
	}
	return false
}

func rewrittenBefore(rewrites []token.Pos, pos token.Pos) bool {
	for _, p := range rewrites {
		if p < pos {
			return true
		}
	}
	return false
}

func nilOnlySwitchCases(pass *analysis.Pass, s *ast.SwitchStmt) []ast.Node {
	var hits []ast.Node
	for _, st := range s.Body.List {
		cc, ok := st.(*ast.CaseClause)
		if !ok {
			continue
		}
		if cc.List == nil {
			return nil
		}
		if s.Tag == nil {
			if len(cc.List) == 1 && nilTransportInstall(pass, cc.List[0], cc.Body) {
				hits = append(hits, cc)
			}
			continue
		}
		for _, e := range cc.List {
			if nilTransportInstall(pass, &ast.BinaryExpr{X: s.Tag, Op: token.EQL, Y: e}, cc.Body) {
				hits = append(hits, cc)
				break
			}
		}
	}
	return hits
}

func nilTransportInstall(pass *analysis.Pass, cond ast.Expr, body []ast.Stmt) bool {
	bin, ok := ast.Unparen(cond).(*ast.BinaryExpr)
	if !ok || bin.Op != token.EQL {
		return false
	}
	x, other := bin.X, bin.Y
	if isNil(pass, x) {
		x, other = other, x
	}
	if !isNil(pass, other) {
		return false
	}
	sel, ok := ast.Unparen(x).(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Transport" || !isClient(pass, sel.X) {
		return false
	}
	assigned := false
	ast.Inspect(&ast.BlockStmt{List: body}, func(n ast.Node) bool {
		as, ok := n.(*ast.AssignStmt)
		if !ok {
			if call, ok := n.(*ast.CallExpr); ok {
				if fn, ok := astx.CalleeFunc(pass, call.Fun); ok && fn.Pkg() == pass.Pkg && assignsTransport(pass, fn, call, sel.X) {
					assigned = true
				}
			}
			return !assigned
		}
		for i, lhs := range as.Lhs {
			if l, ok := ast.Unparen(lhs).(*ast.SelectorExpr); ok && l.Sel.Name == "Transport" && sameClient(pass, l.X, sel.X) {
				assigned = true
				break
			}
			if isClient(pass, lhs) && sameClient(pass, lhs, sel.X) &&
				i < len(as.Rhs) && clientLiteralWithTransport(pass, as.Rhs[i]) {
				assigned = true
				break
			}
		}
		return !assigned
	})
	return assigned
}

func clientLiteralWithTransport(pass *analysis.Pass, e ast.Expr) bool {
	if un, ok := e.(*ast.UnaryExpr); ok && un.Op == token.AND {
		e = un.X
	}
	lit, ok := ast.Unparen(e).(*ast.CompositeLit)
	if !ok || !isClient(pass, lit) {
		return false
	}
	for _, elt := range lit.Elts {
		kv, ok := elt.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		if id, ok := kv.Key.(*ast.Ident); ok && id.Name == "Transport" {
			return true
		}
	}
	return false
}

func assignsTransport(pass *analysis.Pass, fn *types.Func, call *ast.CallExpr, client ast.Expr) bool {
	decl := fnDeclOf(pass, fn)
	if decl == nil || decl.Body == nil {
		return false
	}
	found := false
	parameters := map[types.Object]bool{}
	argument := 0
	for _, field := range decl.Type.Params.List {
		for _, parameter := range field.Names {
			if argument < len(call.Args) && sameClient(pass, call.Args[argument], client) {
				parameters[pass.TypesInfo.ObjectOf(parameter)] = true
			}
			argument++
		}
	}
	ast.Inspect(decl.Body, func(n ast.Node) bool {
		if _, nested := n.(*ast.FuncLit); nested {
			return false
		}
		as, ok := n.(*ast.AssignStmt)
		if !ok {
			return true
		}
		for _, lhs := range as.Lhs {
			if l, ok := ast.Unparen(lhs).(*ast.SelectorExpr); ok && l.Sel.Name == "Transport" && isClient(pass, l.X) {
				if identifier, ok := ast.Unparen(l.X).(*ast.Ident); ok && parameters[pass.TypesInfo.ObjectOf(identifier)] {
					found = true
				}
			}
		}
		return !found
	})
	return found
}

func sameClient(pass *analysis.Pass, left, right ast.Expr) bool {
	left, right = ast.Unparen(left), ast.Unparen(right)
	if dereference, ok := left.(*ast.StarExpr); ok {
		left = ast.Unparen(dereference.X)
	}
	if dereference, ok := right.(*ast.StarExpr); ok {
		right = ast.Unparen(dereference.X)
	}
	if leftValue, rightValue := pass.TypesInfo.Types[left].Value, pass.TypesInfo.Types[right].Value; leftValue != nil && rightValue != nil {
		return leftValue.ExactString() == rightValue.ExactString()
	}
	switch target := left.(type) {
	case *ast.Ident:
		other, ok := right.(*ast.Ident)
		return ok && pass.TypesInfo.ObjectOf(target) != nil && pass.TypesInfo.ObjectOf(target) == pass.TypesInfo.ObjectOf(other)
	case *ast.SelectorExpr:
		other, ok := right.(*ast.SelectorExpr)
		return ok && pass.TypesInfo.ObjectOf(target.Sel) == pass.TypesInfo.ObjectOf(other.Sel) && sameClient(pass, target.X, other.X)
	case *ast.IndexExpr:
		other, ok := right.(*ast.IndexExpr)
		return ok && sameClient(pass, target.X, other.X) && sameClient(pass, target.Index, other.Index)
	}
	return false
}

func fnDeclOf(pass *analysis.Pass, fn *types.Func) *ast.FuncDecl {
	for _, f := range pass.Files {
		for _, d := range f.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok {
				continue
			}
			if obj, ok := pass.TypesInfo.Defs[fd.Name].(*types.Func); ok && obj == fn {
				return fd
			}
		}
	}
	return nil
}

func isNil(pass *analysis.Pass, e ast.Expr) bool {
	tv, ok := pass.TypesInfo.Types[e]
	return ok && tv.IsNil()
}

func isClient(pass *analysis.Pass, e ast.Expr) bool {
	t := pass.TypesInfo.TypeOf(e)
	return t != nil && isHTTP(t, "Client", false)
}

func isHTTP(t types.Type, name string, mustPtr bool) bool {
	if p, ok := t.(*types.Pointer); ok {
		t = p.Elem()
	} else if mustPtr {
		return false
	}
	return astx.IsNamed(t, "net/http", name)
}
