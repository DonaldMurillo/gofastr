// Package divlimit reports integer division or remainder by a
// caller-supplied pagination-sized value (a parameter, field or parsed
// local named limit, perPage, pageSize, size, count or n) with no guard
// proving it nonzero on the path: it panics with integer divide by zero
// when a caller passes 0. Compare it with 0 (or 1) and leave first.
package divlimit

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"maps"
	"regexp"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/astx"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/dominance"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/pathflow"
	"golang.org/x/tools/go/analysis"
)

var Analyzer = &analysis.Analyzer{
	Name: "divlimit",
	Doc:  "forbids integer division by a caller-supplied limit/pageSize without a zero-or-one guard; it panics on 0",
	Run:  run,
}

var limitName = regexp.MustCompile(`^(?i:limit|perPage|pageSize|size|count|n)$`)

func run(pass *analysis.Pass) (any, error) {
	for _, f := range pass.Files {
		if pathflow.IsTestFile(pass, f) {
			continue
		}
		for _, d := range f.Decls {
			switch decl := d.(type) {
			case *ast.FuncDecl:
				if decl.Body != nil {
					checkTree(pass, decl.Type, decl.Body, nil, decl.Body, dominance.Parents(decl.Body), nil)
				}
			case *ast.GenDecl:
				for _, spec := range decl.Specs {
					vs, ok := spec.(*ast.ValueSpec)
					if !ok {
						continue
					}
					for _, value := range vs.Values {
						ast.Inspect(value, func(node ast.Node) bool {
							if literal, ok := node.(*ast.FuncLit); ok && literal.Body != nil {
								checkTree(pass, literal.Type, literal.Body, nil, literal.Body, dominance.Parents(literal.Body), nil)
								return false
							}
							return true
						})
					}
				}
			}
		}
	}
	return nil, nil
}

func checkTree(pass *analysis.Pass, fnType *ast.FuncType, body *ast.BlockStmt, outer map[types.Object]bool, root *ast.BlockStmt, rootParents map[ast.Node]ast.Node, captured map[types.Object]bool) {
	params := map[types.Object]bool{}
	if outer != nil {
		maps.Copy(params, outer)
	}
	if fnType.Params != nil {
		for _, f := range fnType.Params.List {
			for _, name := range f.Names {
				if obj := pass.TypesInfo.ObjectOf(name); obj != nil {
					params[obj] = true
				}
			}
		}
	}
	checkFunc(pass, body, params, root, rootParents, captured)
	ast.Inspect(body, func(n ast.Node) bool {
		if lit, ok := n.(*ast.FuncLit); ok && lit.Body != nil {
			guards := closureGuards(pass, lit, body, rootParents, params)
			checkTree(pass, lit.Type, lit.Body, params, lit.Body, dominance.Parents(lit.Body), guards)
			return false
		}
		return true
	})
}

func checkFunc(pass *analysis.Pass, body *ast.BlockStmt, params map[types.Object]bool, root *ast.BlockStmt, rootParents map[ast.Node]ast.Node, captured map[types.Object]bool) {
	bound := pathflow.Bindings(pass, body)
	ast.Inspect(body, func(n ast.Node) bool {
		if _, isLit := n.(*ast.FuncLit); isLit {
			return false
		}
		var dividend, by ast.Expr
		switch x := n.(type) {
		case *ast.BinaryExpr:
			if x.Op != token.QUO && x.Op != token.REM {
				return true
			}
			dividend, by = x.X, x.Y
		case *ast.AssignStmt:
			if (x.Tok != token.QUO_ASSIGN && x.Tok != token.REM_ASSIGN) || len(x.Lhs) != 1 || len(x.Rhs) != 1 {
				return true
			}
			dividend, by = x.Lhs[0], x.Rhs[0]
		default:
			return true
		}
		divisor := divisorCandidate(pass, by, bound, params)
		if divisor == nil || !isInteger(pass, dividend) || !isInteger(pass, by) {
			return true
		}
		if guardedBefore(pass, root, rootParents, divisor, n) {
			return true
		}
		if identifier, ok := divisor.(*ast.Ident); ok && captured[pass.TypesInfo.ObjectOf(identifier)] {
			return true
		}
		pass.Reportf(n.Pos(),
			"integer division by %s, a caller-supplied value, with no zero-or-one guard: it panics when 0; compare it against 0 (or 1) before dividing",
			types.ExprString(divisor))
		return true
	})
}

func guardedBefore(pass *analysis.Pass, body *ast.BlockStmt, parents map[ast.Node]ast.Node, divisor ast.Expr, div ast.Node) bool {
	for _, stmts := range dominance.Prefix(div, parents, body) {
		for _, st := range stmts {
			iff := dominance.IfStmtOf(st)
			if iff == nil || !dominance.Diverges(iff.Body) {
				continue
			}
			if condProvesNonzero(pass, iff.Cond, divisor, false) {
				return true
			}
		}
	}
	for _, cond := range dominance.EnclosingIfConds(div, parents, body) {
		if condProvesNonzero(pass, cond, divisor, true) {
			return true
		}
	}
	return false
}

func closureGuards(pass *analysis.Pass, literal *ast.FuncLit, body *ast.BlockStmt, parents map[ast.Node]ast.Node, params map[types.Object]bool) map[types.Object]bool {
	var calls []*ast.CallExpr
	var expression ast.Expr = literal
	for {
		parent, ok := parents[expression].(*ast.ParenExpr)
		if !ok {
			break
		}
		expression = parent
	}
	var binding types.Object
	switch parent := parents[expression].(type) {
	case *ast.CallExpr:
		if parent.Fun == expression {
			calls = append(calls, parent)
		}
	case *ast.AssignStmt:
		if len(parent.Lhs) == 1 && len(parent.Rhs) == 1 {
			if identifier, ok := parent.Lhs[0].(*ast.Ident); ok {
				binding = pass.TypesInfo.ObjectOf(identifier)
			}
		}
	case *ast.ValueSpec:
		if len(parent.Names) == 1 && len(parent.Values) == 1 {
			binding = pass.TypesInfo.ObjectOf(parent.Names[0])
		}
	}
	escaped := false
	if binding != nil {
		ast.Inspect(body, func(node ast.Node) bool {
			identifier, ok := node.(*ast.Ident)
			if !ok || pass.TypesInfo.Uses[identifier] != binding {
				return true
			}
			var reference ast.Expr = identifier
			for {
				parent, ok := parents[reference].(*ast.ParenExpr)
				if !ok {
					break
				}
				reference = parent
			}
			if call, ok := parents[reference].(*ast.CallExpr); ok && call.Fun == reference {
				calls = append(calls, call)
			} else {
				escaped = true
			}
			return true
		})
	}
	if escaped || len(calls) == 0 {
		return nil
	}
	for _, call := range calls {
		for parent := parents[call]; parent != nil && parent != body; parent = parents[parent] {
			switch parent.(type) {
			case *ast.GoStmt, *ast.DeferStmt, *ast.FuncLit:
				return nil
			}
		}
	}
	guards := map[types.Object]bool{}
	ast.Inspect(literal.Body, func(node ast.Node) bool {
		identifier, ok := node.(*ast.Ident)
		if !ok {
			return true
		}
		object := pass.TypesInfo.ObjectOf(identifier)
		if !params[object] || !limitName.MatchString(object.Name()) || !isInteger(pass, identifier) {
			return true
		}
		safe := true
		for _, call := range calls {
			safe = safe && guardedBefore(pass, body, parents, identifier, call)
		}
		ast.Inspect(body, func(node ast.Node) bool {
			var targets []ast.Expr
			switch statement := node.(type) {
			case *ast.AssignStmt:
				targets = statement.Lhs
			case *ast.IncDecStmt:
				targets = []ast.Expr{statement.X}
			case *ast.RangeStmt:
				targets = []ast.Expr{statement.Key, statement.Value}
			case *ast.UnaryExpr:
				if statement.Op == token.AND {
					targets = []ast.Expr{statement.X}
				}
			}
			for _, target := range targets {
				if isDivisorExpr(pass, ast.Unparen(target), identifier) {
					safe = false
				}
			}
			return safe
		})
		guards[object] = safe
		return true
	})
	return guards
}

func condProvesNonzero(pass *analysis.Pass, cond ast.Expr, divisor ast.Expr, holds bool) bool {
	switch x := cond.(type) {
	case *ast.ParenExpr:
		return condProvesNonzero(pass, x.X, divisor, holds)
	case *ast.UnaryExpr:
		if x.Op == token.NOT {
			return condProvesNonzero(pass, x.X, divisor, !holds)
		}
	case *ast.BinaryExpr:
		switch x.Op {
		case token.LAND:
			if holds {
				return condProvesNonzero(pass, x.X, divisor, true) || condProvesNonzero(pass, x.Y, divisor, true)
			}
			return condProvesNonzero(pass, x.X, divisor, false) && condProvesNonzero(pass, x.Y, divisor, false)
		case token.LOR:
			if holds {
				return condProvesNonzero(pass, x.X, divisor, true) && condProvesNonzero(pass, x.Y, divisor, true)
			}
			return condProvesNonzero(pass, x.X, divisor, false) || condProvesNonzero(pass, x.Y, divisor, false)
		}
		return comparisonProvesNonzero(pass, x, divisor, holds)
	}
	return false
}

func comparisonProvesNonzero(pass *analysis.Pass, bin *ast.BinaryExpr, divisor ast.Expr, holds bool) bool {
	if !isComparison(bin.Op) {
		return false
	}
	var other ast.Expr
	divisorOnLeft := isDivisorExpr(pass, bin.X, divisor)
	switch {
	case divisorOnLeft:
		other = bin.Y
	case isDivisorExpr(pass, bin.Y, divisor):
		other = bin.X
	default:
		return false
	}
	if !isZeroOrOne(pass, other) {
		return false
	}
	c := constValue(pass, other)
	op := bin.Op
	if !divisorOnLeft {
		op = astx.FlipComparison(op)
	}
	whenTrue, whenFalse := nonzeroSide(op, c)
	if holds {
		return whenTrue
	}
	return whenFalse
}

func nonzeroSide(op token.Token, c int64) (whenTrue, whenFalse bool) {
	switch op {
	case token.EQL:
		return c != 0, c == 0
	case token.NEQ:
		return c == 0, c != 0
	case token.LSS:
		return c == 0, c == 1
	case token.LEQ:
		return false, true
	case token.GTR:
		return true, false
	case token.GEQ:
		return c == 1, c == 0
	}
	return false, false
}

func constValue(pass *analysis.Pass, e ast.Expr) int64 {
	tv, ok := pass.TypesInfo.Types[e]
	if !ok || tv.Value == nil || tv.Value.Kind() != constant.Int {
		return -1
	}
	i, ok := constant.Int64Val(tv.Value)
	if !ok {
		return -1
	}
	return i
}

func isDivisorExpr(pass *analysis.Pass, e ast.Expr, divisor ast.Expr) bool {
	switch d := divisor.(type) {
	case *ast.Ident:
		return isIdentObj(pass, e, pass.TypesInfo.ObjectOf(d))
	case *ast.SelectorExpr:
		ds, ok := e.(*ast.SelectorExpr)
		if !ok {
			return false
		}
		dObj, dOk := selectorFieldObj(pass, d)
		eObj, eOk := selectorFieldObj(pass, ds)
		if !dOk || !eOk || dObj != eObj {
			return false
		}
		dRoot, dHasRoot := selectorRootObj(pass, d)
		eRoot, eHasRoot := selectorRootObj(pass, ds)
		if dHasRoot != eHasRoot {
			return false
		}
		if !dHasRoot {
			return types.ExprString(ds.X) == types.ExprString(d.X)
		}
		return dRoot == eRoot
	}
	return false
}

func isComparison(op token.Token) bool {
	switch op {
	case token.EQL, token.NEQ, token.LSS, token.LEQ, token.GTR, token.GEQ:
		return true
	}
	return false
}

func selectorFieldObj(pass *analysis.Pass, sel *ast.SelectorExpr) (types.Object, bool) {
	obj := pass.TypesInfo.ObjectOf(sel.Sel)
	if obj == nil {
		return nil, false
	}
	return obj, true
}

func selectorRootObj(pass *analysis.Pass, sel *ast.SelectorExpr) (types.Object, bool) {
	x := sel.X
	for {
		switch v := x.(type) {
		case *ast.Ident:
			obj := pass.TypesInfo.ObjectOf(v)
			return obj, obj != nil
		case *ast.SelectorExpr:
			x = v.X
		case *ast.IndexExpr:
			x = v.X
		default:
			return nil, false
		}
	}
}

func divisorCandidate(pass *analysis.Pass, e ast.Expr, bound map[types.Object]ast.Expr, params map[types.Object]bool) ast.Expr {
	switch x := e.(type) {
	case *ast.BasicLit:
		return nil
	case *ast.Ident:
		obj := pass.TypesInfo.ObjectOf(x)
		if obj == nil {
			return nil
		}
		if v, ok := obj.(*types.Var); !ok || v.IsField() {
			return nil
		}
		if params[obj] {
			if limitName.MatchString(x.Name) {
				return x
			}
			return nil
		}
		b, ok := bound[obj]
		if !ok || !limitName.MatchString(x.Name) {
			return nil
		}
		call, ok := b.(*ast.CallExpr)
		if !ok {
			return nil
		}
		switch pathflow.QualifiedFunc(pass, call.Fun) {
		case "strconv.Atoi", "strconv.ParseInt", "strconv.ParseUint":
			return x
		}
		return nil
	case *ast.SelectorExpr:
		obj, ok := pass.TypesInfo.ObjectOf(x.Sel).(*types.Var)
		if ok && obj.IsField() && limitName.MatchString(x.Sel.Name) {
			return x
		}
		return nil
	case *ast.CallExpr:
		return nil
	default:
		return nil
	}
}

func isInteger(pass *analysis.Pass, e ast.Expr) bool {
	t := pass.TypesInfo.TypeOf(e)
	if t == nil {
		return false
	}
	b, ok := t.Underlying().(*types.Basic)
	return ok && b.Info()&types.IsInteger != 0
}

func isZeroOrOne(pass *analysis.Pass, e ast.Expr) bool {
	tv, ok := pass.TypesInfo.Types[e]
	if !ok || tv.Value == nil {
		return false
	}
	i, ok := constant.Int64Val(tv.Value)
	return ok && (i == 0 || i == 1)
}

func isIdentObj(pass *analysis.Pass, e ast.Expr, obj types.Object) bool {
	id, ok := e.(*ast.Ident)
	return ok && pass.TypesInfo.ObjectOf(id) == obj
}
