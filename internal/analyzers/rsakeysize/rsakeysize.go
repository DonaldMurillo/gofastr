// Package rsakeysize reports an RSA public key built from a decoded
// modulus (big.Int SetBytes, or SetString of a non-constant string), or
// parsed with x509, that nothing bounds from above. Verification cost
// grows with the square of the modulus, so a huge key is a CPU denial of
// service. Refuse the modulus before building the key:
//
//	if mod.BitLen() > maxRSABits { return errTooLarge }
package rsakeysize

import (
	"go/ast"
	"go/token"
	"go/types"

	"golang.org/x/tools/go/analysis"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/astx"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/dominance"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/pathflow"
)

var Analyzer = &analysis.Analyzer{
	Name: "rsakeysize",
	Doc:  "report an rsa.PublicKey built from a decoded modulus with no upper bound on its size",
	Run:  run,
}

func run(pass *analysis.Pass) (any, error) {
	bounders := boundingFuncs(pass)
	for _, f := range pass.Files {
		if pathflow.IsTestFile(pass, f) {
			continue
		}
		for _, fn := range astx.AllFuncs(f) {
			body := astx.BodyOf(fn)
			checkBody(pass, body, bounders)
		}
	}
	return nil, nil
}

func checkBody(pass *analysis.Pass, body *ast.BlockStmt, bounders map[*types.Func]bool) {
	parents := dominance.Parents(body)
	bound := pathflow.Bindings(pass, body)
	ast.Inspect(body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.CompositeLit:
			if !isRSAPublicKey(pass.TypesInfo.TypeOf(x)) {
				return true
			}
			if nExpr := modulusField(x); nExpr != nil {
				checkModulus(pass, body, parents, bound, bounders, x, nExpr)
			}
		case *ast.AssignStmt:
			for i, lhs := range x.Lhs {
				sel, ok := lhs.(*ast.SelectorExpr)
				if !ok || sel.Sel.Name != "N" || i >= len(x.Rhs) || len(x.Lhs) != len(x.Rhs) {
					continue
				}
				if isRSAPublicKey(pass.TypesInfo.TypeOf(sel.X)) {
					checkModulus(pass, body, parents, bound, bounders, x, x.Rhs[i])
				}
			}
		case *ast.TypeAssertExpr:
			checkX509(pass, body, bound, x)
		case *ast.CallExpr:
			if pathflow.QualifiedFunc(pass, x.Fun) == "crypto/x509.ParsePKCS1PublicKey" {
				checkX509Result(pass, body, parents, x)
			}
		}
		return true
	})
}

func isRSAPublicKey(t types.Type) bool {
	return t != nil && astx.IsNamed(astx.Deref(t), "crypto/rsa", "PublicKey")
}

func modulusField(lit *ast.CompositeLit) ast.Expr {
	for i, el := range lit.Elts {
		if kv, ok := el.(*ast.KeyValueExpr); ok {
			if id, ok := kv.Key.(*ast.Ident); ok && id.Name == "N" {
				return kv.Value
			}
			continue
		}
		if i == 0 {
			return el
		}
	}
	return nil
}

func checkModulus(pass *analysis.Pass, body *ast.BlockStmt, parents map[ast.Node]ast.Node, bound map[types.Object]ast.Expr, bounders map[*types.Func]bool, use ast.Node, nExpr ast.Expr) {
	nExpr = ast.Unparen(nExpr)
	var obj types.Object
	var src ast.Expr
	if id, ok := nExpr.(*ast.Ident); ok {
		obj = pass.TypesInfo.ObjectOf(id)
		if b, ok := bound[obj]; ok {
			src = decodeCall(pass, b)
		}
		if src == nil {
			src = statementDecode(pass, body, obj)
		}
	} else {
		src = decodeCall(pass, nExpr)
	}
	if src == nil {
		return
	}
	call := src.(*ast.CallExpr)
	var srcBytes types.Object
	if id, ok := ast.Unparen(call.Args[0]).(*ast.Ident); ok {
		srcBytes = pass.TypesInfo.ObjectOf(id)
	}
	if obj != nil && dominatedByBound(pass, use, parents, body, obj, srcBytes, bounders) {
		return
	}
	pass.Reportf(use.Pos(),
		"rsakeysize: the RSA modulus %s comes from %s with no upper bound on its size: verification cost grows with the square of the modulus, so a huge key is a CPU DoS; refuse BitLen() > 8192 (crypto/tls's cap) before building the key",
		types.ExprString(nExpr), types.ExprString(call.Fun))
}

func decodeCall(pass *analysis.Pass, e ast.Expr) ast.Expr {
	call, ok := ast.Unparen(e).(*ast.CallExpr)
	if !ok || len(call.Args) == 0 {
		return nil
	}
	fn, ok := astx.CalleeFunc(pass, ast.Unparen(call.Fun))
	if !ok {
		return nil
	}
	sig, _ := fn.Type().(*types.Signature)
	if sig == nil || sig.Recv() == nil || !astx.IsNamed(astx.Deref(sig.Recv().Type()), "math/big", "Int") {
		return nil
	}
	switch fn.Name() {
	case "SetBytes":
		return call
	case "SetString":
		if _, isConst := astx.StringConstant(pass, call.Args[0]); !isConst {
			return call
		}
	}
	return nil
}

func statementDecode(pass *analysis.Pass, body *ast.BlockStmt, obj types.Object) ast.Expr {
	var found ast.Expr
	ast.Inspect(body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || found != nil {
			return found == nil
		}
		sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
		if !ok {
			return true
		}
		if id, ok := ast.Unparen(sel.X).(*ast.Ident); ok && pass.TypesInfo.ObjectOf(id) == obj {
			if d := decodeCall(pass, call); d != nil {
				found = d
			}
		}
		return true
	})
	return found
}

func dominatedByBound(pass *analysis.Pass, use ast.Node, parents map[ast.Node]ast.Node, body ast.Node, obj, srcBytes types.Object, bounders map[*types.Func]bool) bool {
	for _, stmts := range dominance.Prefix(use, parents, body) {
		for _, st := range stmts {
			iff := dominance.IfStmtOf(st)
			if iff == nil || !dominance.Diverges(iff.Body) {
				continue
			}
			for _, d := range disjuncts(iff.Cond) {
				if upperBound(pass, d, obj, srcBytes, true) {
					return true
				}
			}
			if callsBounder(pass, iff, obj, bounders) {
				return true
			}
		}
	}
	for _, c := range dominance.EnclosingIfConds(use, parents, body) {
		for _, d := range conjuncts(c) {
			if upperBound(pass, d, obj, srcBytes, false) {
				return true
			}
		}
	}
	return false
}

func disjuncts(e ast.Expr) []ast.Expr { return split(e, token.LOR) }
func conjuncts(e ast.Expr) []ast.Expr { return split(e, token.LAND) }

func split(e ast.Expr, op token.Token) []ast.Expr {
	e = ast.Unparen(e)
	if b, ok := e.(*ast.BinaryExpr); ok && b.Op == op {
		return append(split(b.X, op), split(b.Y, op)...)
	}
	return []ast.Expr{e}
}

func upperBound(pass *analysis.Pass, e ast.Expr, obj, srcBytes types.Object, refusal bool) bool {
	b, ok := ast.Unparen(e).(*ast.BinaryExpr)
	if !ok {
		return false
	}
	op := b.Op
	if !isSize(pass, b.X, obj, srcBytes) {
		op = astx.FlipComparison(op)
		if !isSize(pass, b.Y, obj, srcBytes) {
			return false
		}
	}
	if refusal {
		return op == token.GTR || op == token.GEQ
	}
	return op == token.LSS || op == token.LEQ
}

func isSize(pass *analysis.Pass, e ast.Expr, obj, srcBytes types.Object) bool {
	call, ok := ast.Unparen(e).(*ast.CallExpr)
	if !ok {
		return false
	}
	switch f := ast.Unparen(call.Fun).(type) {
	case *ast.SelectorExpr:
		if f.Sel.Name != "BitLen" || len(call.Args) != 0 {
			return false
		}
		id, ok := ast.Unparen(f.X).(*ast.Ident)
		return ok && pass.TypesInfo.ObjectOf(id) == obj
	case *ast.Ident:
		if f.Name != "len" || len(call.Args) != 1 || srcBytes == nil {
			return false
		}
		if _, isBuiltin := pass.TypesInfo.Uses[f].(*types.Builtin); !isBuiltin {
			return false
		}
		id, ok := ast.Unparen(call.Args[0]).(*ast.Ident)
		return ok && pass.TypesInfo.ObjectOf(id) == srcBytes
	}
	return false
}

func callsBounder(pass *analysis.Pass, iff *ast.IfStmt, obj types.Object, bounders map[*types.Func]bool) bool {
	found := false
	check := func(n ast.Node) {
		if n == nil {
			return
		}
		ast.Inspect(n, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return !found
			}
			fn, ok := astx.CalleeFunc(pass, ast.Unparen(call.Fun))
			if !ok || !bounders[fn] {
				return true
			}
			for _, a := range call.Args {
				if id, ok := ast.Unparen(a).(*ast.Ident); ok && pass.TypesInfo.ObjectOf(id) == obj {
					found = true
				}
			}
			return !found
		})
	}
	check(iff.Init)
	check(iff.Cond)
	return found
}

func boundingFuncs(pass *analysis.Pass) map[*types.Func]bool {
	out := map[*types.Func]bool{}
	for _, decl := range pathflow.FuncsWithBodies(pass) {
		fn, _ := pass.TypesInfo.Defs[decl.Name].(*types.Func)
		if fn == nil {
			continue
		}
		params := pathflow.ParamObjects(pass, decl)
		ast.Inspect(decl.Body, func(n ast.Node) bool {
			iff, ok := n.(*ast.IfStmt)
			if !ok || !dominance.Diverges(iff.Body) {
				return true
			}
			for _, d := range disjuncts(iff.Cond) {
				for p := range params {
					if upperBound(pass, d, p, nil, true) {
						out[fn] = true
					}
				}
			}
			return true
		})
	}
	return out
}

func checkX509(pass *analysis.Pass, body *ast.BlockStmt, bound map[types.Object]ast.Expr, ta *ast.TypeAssertExpr) {
	if ta.Type == nil || !isRSAPublicKey(pass.TypesInfo.TypeOf(ta.Type)) {
		return
	}
	src := ast.Unparen(ta.X)
	if id, ok := src.(*ast.Ident); ok {
		if b, ok := bound[pass.TypesInfo.ObjectOf(id)]; ok {
			src = ast.Unparen(b)
		}
	}
	call, ok := src.(*ast.CallExpr)
	if !ok || pathflow.QualifiedFunc(pass, call.Fun) != "crypto/x509.ParsePKIXPublicKey" {
		return
	}
	parents := dominance.Parents(body)
	checkX509Result(pass, body, parents, ta)
}

func checkX509Result(pass *analysis.Pass, body *ast.BlockStmt, parents map[ast.Node]ast.Node, e ast.Expr) {
	as, ok := parents[e].(*ast.AssignStmt)
	if !ok || len(as.Lhs) == 0 {
		return
	}
	id, ok := as.Lhs[0].(*ast.Ident)
	if !ok || id.Name == "_" {
		return
	}
	key := pass.TypesInfo.ObjectOf(id)
	if key == nil || keyBounded(pass, body, key) {
		return
	}
	pass.Reportf(e.Pos(),
		"rsakeysize: the RSA key %s is parsed from input with no upper bound on its size: x509 caps nothing, and verification cost grows with the square of the modulus; refuse %s.N.BitLen() > 8192 before using it",
		id.Name, id.Name)
}

func keyBounded(pass *analysis.Pass, body *ast.BlockStmt, key types.Object) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		iff, ok := n.(*ast.IfStmt)
		if !ok || found || !dominance.Diverges(iff.Body) {
			return !found
		}
		for _, d := range disjuncts(iff.Cond) {
			b, ok := ast.Unparen(d).(*ast.BinaryExpr)
			if !ok {
				continue
			}
			switch {
			case keySize(pass, b.X, key) && (b.Op == token.GTR || b.Op == token.GEQ):
				found = true
			case keySize(pass, b.Y, key) && (b.Op == token.LSS || b.Op == token.LEQ):
				found = true
			}
		}
		return !found
	})
	return found
}

func keySize(pass *analysis.Pass, e ast.Expr, key types.Object) bool {
	call, ok := ast.Unparen(e).(*ast.CallExpr)
	if !ok || len(call.Args) != 0 {
		return false
	}
	sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !ok {
		return false
	}
	recv := ast.Unparen(sel.X)
	switch sel.Sel.Name {
	case "Size":
	case "BitLen":
		n, ok := recv.(*ast.SelectorExpr)
		if !ok || n.Sel.Name != "N" {
			return false
		}
		recv = ast.Unparen(n.X)
	default:
		return false
	}
	id, ok := recv.(*ast.Ident)
	return ok && pass.TypesInfo.ObjectOf(id) == key
}
