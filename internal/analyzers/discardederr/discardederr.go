// Package discardederr reports a multi-value assignment from a method
// that drops its trailing error while the values kept beside it are
// used: `ch, cancel, _ := m.subscribe(id)`. The dropped error is usually
// the only sign the call refused, and the zero values march on. Handle
// the error or surface it.
package discardederr

import (
	"go/ast"
	"go/token"
	"go/types"

	"golang.org/x/tools/go/analysis"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/pathflow"
)

var Analyzer = &analysis.Analyzer{
	Name: "discardederr",
	Doc:  "forbids discarding an error in a multi-value assignment while keeping the other results; the refusal it signals is silently swallowed",
	Run:  run,
}

func run(pass *analysis.Pass) (any, error) {
	for _, f := range pass.Files {
		if pathflow.IsTestFile(pass, f) {
			continue
		}
		ast.Inspect(f, func(n ast.Node) bool {
			var body *ast.BlockStmt
			switch fn := n.(type) {
			case *ast.FuncDecl:
				body = fn.Body
			case *ast.FuncLit:
				body = fn.Body
			default:
				return true
			}
			if body == nil {
				return true
			}
			checkFunc(pass, body)
			return true
		})
	}
	return nil, nil
}

func checkFunc(pass *analysis.Pass, body *ast.BlockStmt) {
	ast.Inspect(body, func(n ast.Node) bool {
		if _, isLit := n.(*ast.FuncLit); isLit {
			return false
		}
		st, ok := n.(*ast.AssignStmt)
		if !ok || len(st.Lhs) < 2 || len(st.Rhs) != 1 {
			return true
		}
		call, ok := st.Rhs[0].(*ast.CallExpr)
		if !ok {
			return true
		}
		tuple, ok := pass.TypesInfo.TypeOf(call).(*types.Tuple)
		if !ok || tuple.Len() != len(st.Lhs) {
			return true
		}
		blankAt := -1
		for i, lhs := range st.Lhs {
			if id, ok := lhs.(*ast.Ident); ok && id.Name == "_" {
				if isError(tuple.At(i).Type()) {
					blankAt = i
				}
			}
		}
		if blankAt == -1 {
			return true
		}
		if blankAt != len(st.Lhs)-1 {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || isPkgName(pass, sel.X) {
			return true
		}
		if isSQLResultMethod(pass, call) || isWin32ProcCall(pass, call) {
			return true
		}
		if !keepsUsedValue(pass, body, st) {
			return true
		}
		pass.Reportf(st.Pos(),
			"assignment discards the error from %s while keeping its other results: the refusal it signals is silently swallowed; handle it or surface it",
			calleeName(call))
		return true
	})
}

func keepsUsedValue(pass *analysis.Pass, body *ast.BlockStmt, st *ast.AssignStmt) bool {
	var kept []types.Object
	var keptFields []*ast.SelectorExpr
	for _, lhs := range st.Lhs {
		if id, ok := lhs.(*ast.Ident); ok && id.Name != "_" {
			if obj := pass.TypesInfo.ObjectOf(id); obj != nil {
				kept = append(kept, obj)
			}
			continue
		}
		if sel, ok := lhs.(*ast.SelectorExpr); ok {
			if pass.TypesInfo.ObjectOf(sel.Sel) != nil {
				keptFields = append(keptFields, sel)
			}
		}
	}
	if len(kept) == 0 && len(keptFields) == 0 {
		return false
	}
	discarded := map[token.Pos]bool{}
	written := map[ast.Expr]bool{}
	ast.Inspect(body, func(n ast.Node) bool {
		switch a := n.(type) {
		case *ast.AssignStmt:
			if len(a.Lhs) == 1 && len(a.Rhs) == 1 {
				if id, ok := a.Lhs[0].(*ast.Ident); ok && id.Name == "_" {
					if v, ok := a.Rhs[0].(*ast.Ident); ok {
						discarded[v.Pos()] = true
					}
				}
			}
			if a.Tok == token.ASSIGN || a.Tok == token.DEFINE {
				for _, lhs := range a.Lhs {
					written[ast.Unparen(lhs)] = true
				}
			}
		}
		return true
	})
	used := false
	ast.Inspect(body, func(n ast.Node) bool {
		if used {
			return false
		}
		if n != nil && n.End() <= st.End() {
			return false
		}
		switch x := n.(type) {
		case *ast.Ident:
			if discarded[x.Pos()] || written[x] {
				return true
			}
			for _, obj := range kept {
				if pass.TypesInfo.ObjectOf(x) == obj && x.Pos() != obj.Pos() {
					used = true
					return false
				}
			}
		case *ast.SelectorExpr:
			if written[x] {
				return true
			}
			for _, kf := range keptFields {
				if sameStorage(pass, x, kf, body) {
					used = true
					return false
				}
			}
		}
		return true
	})
	return used
}

func sameStorage(pass *analysis.Pass, left, right ast.Expr, body *ast.BlockStmt) bool {
	left, right = ast.Unparen(left), ast.Unparen(right)
	switch target := left.(type) {
	case *ast.Ident:
		other, ok := right.(*ast.Ident)
		return ok && pass.TypesInfo.ObjectOf(target) != nil && pass.TypesInfo.ObjectOf(target) == pass.TypesInfo.ObjectOf(other)
	case *ast.SelectorExpr:
		other, ok := right.(*ast.SelectorExpr)
		if !ok {
			return false
		}
		leftRoot, leftPath := selectedStorage(pass, target)
		rightRoot, rightPath := selectedStorage(pass, other)
		if len(leftPath) == 0 || len(leftPath) != len(rightPath) {
			return false
		}
		for index, field := range leftPath {
			if field != rightPath[index] {
				return false
			}
		}
		return sameStorage(pass, leftRoot, rightRoot, body)
	case *ast.IndexExpr:
		other, ok := right.(*ast.IndexExpr)
		return ok && sameStorage(pass, target.X, other.X, body) && sameStorage(pass, target.Index, other.Index, body) && stableIndex(pass, target.Index, other.Index, body)
	case *ast.StarExpr:
		other, ok := right.(*ast.StarExpr)
		return ok && sameStorage(pass, target.X, other.X, body)
	case *ast.BasicLit:
		other, ok := right.(*ast.BasicLit)
		return ok && target.Kind == other.Kind && target.Value == other.Value
	}
	return false
}

func selectedStorage(pass *analysis.Pass, expression ast.Expr) (ast.Expr, []types.Object) {
	selector, ok := ast.Unparen(expression).(*ast.SelectorExpr)
	if !ok {
		return expression, nil
	}
	selection := pass.TypesInfo.Selections[selector]
	if selection == nil || selection.Kind() != types.FieldVal {
		return expression, nil
	}
	root, path := selectedStorage(pass, selector.X)
	receiver := selection.Recv()
	for _, index := range selection.Index() {
		if pointer, ok := receiver.(*types.Pointer); ok {
			receiver = pointer.Elem()
		}
		structure, ok := receiver.Underlying().(*types.Struct)
		if !ok || index >= structure.NumFields() {
			return expression, nil
		}
		field := structure.Field(index)
		path = append(path, field)
		receiver = field.Type()
	}
	return root, path
}

func stableIndex(pass *analysis.Pass, left, right ast.Expr, body *ast.BlockStmt) bool {
	from, through := left.Pos(), right.Pos()
	if through < from {
		from, through = through, from
	}
	dependencies := map[types.Object]bool{}
	ast.Inspect(left, func(node ast.Node) bool {
		if identifier, ok := node.(*ast.Ident); ok {
			if variable, ok := pass.TypesInfo.ObjectOf(identifier).(*types.Var); ok {
				dependencies[variable] = true
			}
		}
		return true
	})
	stable := true
	ast.Inspect(body, func(node ast.Node) bool {
		if node == nil || !stable || node.Pos() >= through || node.End() <= from {
			return false
		}
		var targets []ast.Expr
		switch statement := node.(type) {
		case *ast.AssignStmt:
			targets = statement.Lhs
		case *ast.IncDecStmt:
			targets = []ast.Expr{statement.X}
		case *ast.RangeStmt:
			if statement.Tok == token.ASSIGN {
				targets = []ast.Expr{statement.Key, statement.Value}
			}
		case *ast.UnaryExpr:
			if statement.Op == token.AND {
				targets = []ast.Expr{statement.X}
			}
		}
		for _, target := range targets {
			if identifier, ok := ast.Unparen(target).(*ast.Ident); ok && target.Pos() > from && dependencies[pass.TypesInfo.ObjectOf(identifier)] {
				stable = false
			}
		}
		return stable
	})
	return stable
}

func isError(t types.Type) bool {
	if t == nil {
		return false
	}
	return types.Identical(t, errorIface) || types.Implements(t, errorIface)
}

func calleeName(call *ast.CallExpr) string {
	switch fun := call.Fun.(type) {
	case *ast.Ident:
		return fun.Name
	case *ast.SelectorExpr:
		return fun.Sel.Name + "()"
	}
	return "call"
}

func isSQLResultMethod(pass *analysis.Pass, call *ast.CallExpr) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	switch sel.Sel.Name {
	case "RowsAffected", "LastInsertId":
	default:
		return false
	}
	t := pass.TypesInfo.TypeOf(sel.X)
	if t == nil {
		return false
	}
	if p, ok := t.(*types.Pointer); ok {
		t = p.Elem()
	}
	named, ok := t.(*types.Named)
	if !ok {
		return false
	}
	obj := named.Obj()
	return obj != nil && obj.Pkg() != nil && obj.Pkg().Path() == "database/sql"
}

func isWin32ProcCall(pass *analysis.Pass, call *ast.CallExpr) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Call" {
		return false
	}
	fn, ok := pass.TypesInfo.Uses[sel.Sel].(*types.Func)
	if !ok {
		return false
	}
	recv := fn.Signature().Recv()
	if recv == nil {
		return false
	}
	t := recv.Type()
	if p, ok := t.(*types.Pointer); ok {
		t = p.Elem()
	}
	named, ok := t.(*types.Named)
	if !ok || named.Obj().Pkg() == nil {
		return false
	}
	switch named.Obj().Pkg().Path() {
	case "syscall", "golang.org/x/sys/windows":
	default:
		return false
	}
	switch named.Obj().Name() {
	case "LazyProc", "Proc":
		return true
	}
	return false
}

var errorIface = types.Universe.Lookup("error").Type().Underlying().(*types.Interface)

func isPkgName(pass *analysis.Pass, e ast.Expr) bool {
	id, ok := e.(*ast.Ident)
	if !ok {
		return false
	}
	_, ok = pass.TypesInfo.ObjectOf(id).(*types.PkgName)
	return ok
}
