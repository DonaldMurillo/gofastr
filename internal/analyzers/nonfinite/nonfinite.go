// Package nonfinite reports a strconv.ParseFloat result that is stored (a field,
// element, composite-literal field or Set* call) or returned without an error or
// bool companion, with no NaN/Inf gate. ParseFloat accepts "NaN" and "Inf" with a
// nil error and every NaN comparison is false, so min/max guards pass it; check
// math.IsNaN and math.IsInf before keeping the value.
package nonfinite

import (
	"go/ast"
	"go/token"
	"go/types"
	"regexp"
	"strings"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/astx"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/dominance"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/pathflow"
	"golang.org/x/tools/go/analysis"
)

var Analyzer = &analysis.Analyzer{
	Name: "nonfinite",
	Doc:  "forbids storing or returning a strconv.ParseFloat result with no IsNaN/IsInf gate; RATE=NaN parses fine and slips every min/max bound",
	Run:  run,
}

func run(pass *analysis.Pass) (any, error) {
	pkgFuncs := map[string][]*ast.FuncDecl{}
	for _, f := range pass.Files {
		if pathflow.IsTestFile(pass, f) {
			continue
		}
		for _, d := range f.Decls {
			if fn, ok := d.(*ast.FuncDecl); ok && fn.Body != nil {
				pkgFuncs[fn.Name.Name] = append(pkgFuncs[fn.Name.Name], fn)
			}
		}
	}
	for _, f := range pass.Files {
		if pathflow.IsTestFile(pass, f) {
			continue
		}
		for _, d := range f.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			checkFunc(pass, fn, pkgFuncs)
		}
	}
	return nil, nil
}

func checkFunc(pass *analysis.Pass, fn *ast.FuncDecl, pkgFuncs map[string][]*ast.FuncDecl) {
	params := map[types.Object]bool{}
	if fn.Type.Params != nil {
		for _, field := range fn.Type.Params.List {
			for _, name := range field.Names {
				if obj := pass.TypesInfo.ObjectOf(name); obj != nil {
					params[obj] = true
				}
			}
		}
	}
	assigns := map[types.Object][]ast.Expr{}
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		if st, ok := n.(*ast.AssignStmt); ok {
			for i, lhs := range st.Lhs {
				if id, ok := lhs.(*ast.Ident); ok && i < len(st.Rhs) {
					if obj := pass.TypesInfo.ObjectOf(id); obj != nil {
						assigns[obj] = append(assigns[obj], st.Rhs[i])
					}
				}
			}
		}
		if rs, ok := n.(*ast.RangeStmt); ok {
			for _, id := range []*ast.Ident{rangeIdent(rs.Key), rangeIdent(rs.Value)} {
				if id == nil || id.Name == "_" {
					continue
				}
				if obj := pass.TypesInfo.ObjectOf(id); obj != nil {
					assigns[obj] = append(assigns[obj], rs.X)
				}
			}
		}
		return true
	})
	parents := dominance.Parents(fn.Body)

	ast.Inspect(fn.Body, func(n ast.Node) bool {
		st, ok := n.(*ast.AssignStmt)
		if !ok || len(st.Rhs) != 1 || len(st.Lhs) < 1 {
			return true
		}
		call, ok := st.Rhs[0].(*ast.CallExpr)
		if !ok || pathflow.QualifiedFunc(pass, call.Fun) != "strconv.ParseFloat" || len(call.Args) != 2 {
			return true
		}
		if !paramRooted(pass, call.Args[0], params, assigns, 0) {
			return true
		}
		if grammarGated(pass, call, parents) {
			return true
		}
		val, isIdent := st.Lhs[0].(*ast.Ident)
		if !isIdent || val.Name == "_" {
			if !storeTarget(st.Lhs[0]) {
				return true
			}
			if targetChecked(pass, st.Lhs[0], fn.Body) {
				return true
			}
			pass.Reportf(call.Pos(),
				"strconv.ParseFloat result stored with no math.IsNaN/math.IsInf gate: %q parses to NaN with a nil error and slips every < min || > max bound (RATE=NaN, probe TestLoadFloatRejectsNonFinite) — reject non-finite like core/schema validateFloat, or gate the string's grammar first",
				renderOperand(call.Args[0]))
			return true
		}
		obj := pass.TypesInfo.ObjectOf(val)
		if obj == nil {
			return true
		}
		if checkedInFunc(pass, obj, fn.Body) || validatorHop(pass, obj, fn.Body, pkgFuncs) {
			return true
		}
		if !reachesStoreOrBareReturn(pass, obj, fn) {
			return true
		}
		pass.Reportf(call.Pos(),
			"strconv.ParseFloat result stored with no math.IsNaN/math.IsInf gate: %q parses to NaN with a nil error and slips every < min || > max bound (RATE=NaN, probe TestLoadFloatRejectsNonFinite) — reject non-finite like core/schema validateFloat, or gate the string's grammar first",
			renderOperand(call.Args[0]))
		return true
	})
}

func storeTarget(e ast.Expr) bool {
	switch ast.Unparen(e).(type) {
	case *ast.IndexExpr, *ast.SelectorExpr:
		return true
	}
	return false
}

func targetChecked(pass *analysis.Pass, target ast.Expr, body *ast.BlockStmt) bool {
	text := types.ExprString(target)
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		if found {
			return false
		}
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		switch pathflow.QualifiedFunc(pass, call.Fun) {
		case "math.IsNaN", "math.IsInf":
		default:
			return true
		}
		for _, a := range call.Args {
			if types.ExprString(a) == text {
				found = true
				return false
			}
		}
		return true
	})
	return found
}

func paramRooted(pass *analysis.Pass, e ast.Expr, params map[types.Object]bool, assigns map[types.Object][]ast.Expr, depth int) bool {
	if depth > 6 {
		return false
	}
	switch x := e.(type) {
	case *ast.Ident:
		if params[pass.TypesInfo.ObjectOf(x)] {
			return true
		}
		obj := pass.TypesInfo.ObjectOf(x)
		if obj == nil {
			return false
		}
		for _, rhs := range assigns[obj] {
			if paramRooted(pass, rhs, params, assigns, depth+1) {
				return true
			}
		}
		return false
	case *ast.CallExpr:
		switch pathflow.QualifiedFunc(pass, x.Fun) {
		case "strings.TrimSpace", "strings.TrimSuffix", "strings.TrimPrefix", "strings.Trim", "strings.TrimLeft", "strings.TrimRight", "strings.Join", "strings.ToUpper", "strings.ToLower", "strings.ReplaceAll", "fmt.Sprint", "fmt.Sprintf":
			for _, a := range x.Args {
				if paramRooted(pass, a, params, assigns, depth+1) {
					return true
				}
			}
		}
		return false
	case *ast.IndexExpr:
		return paramRooted(pass, x.X, params, assigns, depth+1)
	case *ast.SelectorExpr:
		return paramRooted(pass, x.X, params, assigns, depth+1)
	case *ast.SliceExpr:
		return paramRooted(pass, x.X, params, assigns, depth+1)
	case *ast.BinaryExpr:
		return paramRooted(pass, x.X, params, assigns, depth+1) ||
			paramRooted(pass, x.Y, params, assigns, depth+1)
	case *ast.ParenExpr:
		return paramRooted(pass, x.X, params, assigns, depth+1)
	}
	return false
}

func checkedInFunc(pass *analysis.Pass, obj types.Object, body *ast.BlockStmt) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.CallExpr:
			qf := pathflow.QualifiedFunc(pass, x.Fun)
			if qf == "math.IsNaN" || qf == "math.IsInf" {
				for _, a := range x.Args {
					if isObj(pass, a, obj) {
						found = true
					}
				}
			}
		case *ast.BinaryExpr:
			if (x.Op == token.NEQ || x.Op == token.EQL) &&
				isObj(pass, x.X, obj) && isObj(pass, x.Y, obj) {
				found = true
			}
		}
		return !found
	})
	return found
}

func validatorHop(pass *analysis.Pass, obj types.Object, body *ast.BlockStmt, pkgFuncs map[string][]*ast.FuncDecl) bool {
	hop := false
	ast.Inspect(body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		id, ok := call.Fun.(*ast.Ident)
		if !ok || !validatorName.MatchString(id.Name) {
			return true
		}
		mentions := false
		for _, a := range call.Args {
			if isObj(pass, a, obj) {
				mentions = true
			}
		}
		if !mentions {
			return true
		}
		for _, decl := range pkgFuncs[id.Name] {
			if bodyChecksFinite(pass, decl.Body) {
				hop = true
			}
		}
		return !hop
	})
	return hop
}

var validatorName = regexp.MustCompile(`(?i)^(?:valid|check|sanit|verif|finite|represent|bound|reject|assert|guard|isfinite|parse)`)

func bodyChecksFinite(pass *analysis.Pass, body *ast.BlockStmt) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok {
			qf := pathflow.QualifiedFunc(pass, call.Fun)
			if qf == "math.IsNaN" || qf == "math.IsInf" {
				found = true
			}
		}
		return !found
	})
	return found
}

func grammarGated(pass *analysis.Pass, call *ast.CallExpr, parents map[ast.Node]ast.Node) bool {
	var conds []ast.Expr
	for node := ast.Node(call); node != nil && len(conds) < 4; node = parents[node] {
		if iff, ok := node.(*ast.IfStmt); ok {
			conds = append(conds, iff.Cond)
		}
	}
	for _, cond := range conds {
		for _, leaf := range flattenBool(cond) {
			switch v := leaf.(type) {
			case *ast.BinaryExpr:
				if charsetTest(pass, v.X, call) || charsetTest(pass, v.Y, call) {
					return true
				}
			case *ast.CallExpr:
				if charsetTest(pass, v, call) {
					return true
				}
			}
		}
	}
	return false
}

func charsetTest(pass *analysis.Pass, e ast.Expr, pf *ast.CallExpr) bool {
	call, ok := e.(*ast.CallExpr)
	if !ok {
		return false
	}
	switch pathflow.QualifiedFunc(pass, call.Fun) {
	case "regexp.MatchString", "strings.Contains", "strings.ContainsAny", "strings.ContainsRune":
	default:
		sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "MatchString" {
			return false
		}
		if t := pass.TypesInfo.TypeOf(sel.X); t == nil || !astx.IsNamed(astx.Deref(t), "regexp", "Regexp") {
			return false
		}
	}
	for _, a := range call.Args {
		if sameOperand(a, pf.Args[0]) {
			return true
		}
	}
	return false
}

func sameOperand(a, b ast.Expr) bool {
	return types.ExprString(a) == types.ExprString(b)
}

func flattenBool(e ast.Expr) []ast.Expr {
	var out []ast.Expr
	var walk func(ast.Expr)
	walk = func(x ast.Expr) {
		switch v := x.(type) {
		case *ast.ParenExpr:
			walk(v.X)
		case *ast.UnaryExpr:
			walk(v.X)
		case *ast.BinaryExpr:
			if v.Op == token.LAND || v.Op == token.LOR {
				walk(v.X)
				walk(v.Y)
				return
			}
			out = append(out, v)
		case *ast.CallExpr:
			out = append(out, v)
		}
	}
	walk(e)
	return out
}

func reachesStoreOrBareReturn(pass *analysis.Pass, obj types.Object, fn *ast.FuncDecl) bool {
	gatedResult := false
	if fn.Type.Results != nil {
		for _, field := range fn.Type.Results.List {
			t := pass.TypesInfo.TypeOf(field.Type)
			if t == nil {
				continue
			}
			if ifc, ok := t.Underlying().(*types.Interface); ok && ifc.NumMethods() == 1 && ifc.Method(0).Name() == "Error" {
				gatedResult = true
			}
			if b, ok := t.(*types.Basic); ok && b.Kind() == types.Bool {
				gatedResult = true
			}
		}
	}
	stored := false
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.AssignStmt:
			for i, lhs := range x.Lhs {
				if _, isIdent := lhs.(*ast.Ident); !isIdent && i < len(x.Rhs) && isObj(pass, x.Rhs[i], obj) {
					stored = true
					return false
				}
			}
		case *ast.CompositeLit:
			if literalNames(pass, x, obj) {
				stored = true
				return false
			}
		case *ast.ReturnStmt:
			for _, r := range x.Results {
				if isObj(pass, r, obj) && !gatedResult {
					stored = true
					return false
				}
			}
		case *ast.CallExpr:
			if sel, ok := x.Fun.(*ast.SelectorExpr); ok && strings.HasPrefix(sel.Sel.Name, "Set") {
				for _, a := range x.Args {
					if isObj(pass, a, obj) {
						stored = true
						return false
					}
				}
			}
		}
		return !stored
	})
	return stored
}

func literalNames(pass *analysis.Pass, lit *ast.CompositeLit, obj types.Object) bool {
	for _, elt := range lit.Elts {
		if kv, ok := elt.(*ast.KeyValueExpr); ok && isObj(pass, kv.Value, obj) {
			return true
		}
	}
	return false
}

func isObj(pass *analysis.Pass, e ast.Expr, obj types.Object) bool {
	id, ok := e.(*ast.Ident)
	return ok && pass.TypesInfo.ObjectOf(id) == obj
}

func renderOperand(e ast.Expr) string {
	s := types.ExprString(e)
	if len(s) > 24 {
		s = s[:21] + "..."
	}
	return s
}

func rangeIdent(e ast.Expr) *ast.Ident {
	if id, ok := e.(*ast.Ident); ok {
		return id
	}
	return nil
}
