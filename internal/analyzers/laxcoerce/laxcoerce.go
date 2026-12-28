// Package laxcoerce reports a wrong type read as absence. Its main arm reports a
// comma-ok type assertion on a map[string]any entry whose failure path, in a
// function with an error result, returns, continues or breaks with a nil
// error, or zeroes the asserted value and falls through; it also reports
// x, _ := p.(T) on an any parameter whose x is then used. Its nil-fold arm
// reports a type switch on a scanned any that answers one zero for case nil and
// for an unknown type when the result feeds a revocation, expiry, disable,
// delete or lock field. Separate presence (v, present := m[k]), or return an
// error for the wrong type.
package laxcoerce

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"slices"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/cfg"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/dominance"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/pathflow"
)

var Analyzer = &analysis.Analyzer{
	Name: "laxcoerce",
	Doc:  "forbids treating a failed type assertion on a map[string]any entry as absence; check presence separately or return an error",
	Run:  run,
}

func run(pass *analysis.Pass) (any, error) {
	for _, f := range pass.Files {
		if pathflow.IsTestFile(pass, f) {
			continue
		}
		ast.Inspect(f, func(n ast.Node) bool {
			switch fn := n.(type) {
			case *ast.FuncDecl:
				checkFunc(pass, fn.Type, fn.Body)
			case *ast.FuncLit:
				checkFunc(pass, fn.Type, fn.Body)
			}
			return true
		})
	}
	runNilFold(pass)
	return nil, nil
}

func checkFunc(pass *analysis.Pass, fnType *ast.FuncType, body *ast.BlockStmt) {
	if body == nil {
		return
	}
	hasErrorResult := false
	if fnType.Results != nil {
		for _, res := range fnType.Results.List {
			if t := pass.TypesInfo.TypeOf(res.Type); t != nil &&
				(types.Identical(t, errorIface) || types.Implements(t, errorIface)) {
				hasErrorResult = true
			}
		}
	}
	bound := map[types.Object]ast.Expr{}
	presentByKey := map[presenceKey]bool{}
	presentByMap := map[string]bool{}

	var asserts []*ast.AssignStmt
	var assertOK []types.Object

	ast.Inspect(body, func(n ast.Node) bool {
		if _, isLit := n.(*ast.FuncLit); isLit {
			return false
		}
		st, ok := n.(*ast.AssignStmt)
		if !ok {
			return true
		}
		if len(st.Lhs) == 1 && len(st.Rhs) == 1 {
			if id, ok := st.Lhs[0].(*ast.Ident); ok {
				if obj := pass.TypesInfo.ObjectOf(id); obj != nil {
					bound[obj] = st.Rhs[0]
				}
			}
			return true
		}
		if len(st.Lhs) != 2 || len(st.Rhs) != 1 {
			return true
		}
		switch rhs := st.Rhs[0].(type) {
		case *ast.IndexExpr:
			if m := mapOperand(pass, rhs.X); m != "" {
				if key, ok := literalKey(pass, rhs.Index); ok {
					presentByKey[presenceKey{m: m, key: key}] = true
				} else {
					presentByMap[m] = true
				}
			}
		case *ast.TypeAssertExpr:
			asserts = append(asserts, st)
			assertOK = append(assertOK, okVar(pass, st.Lhs[1]))
		}
		return true
	})

	for i, st := range asserts {
		assert := st.Rhs[0].(*ast.TypeAssertExpr)
		operand := assert.X
		if id, ok := operand.(*ast.Ident); ok {
			if b, ok := bound[pass.TypesInfo.ObjectOf(id)]; ok {
				operand = b
			}
		}
		idx, ok := operand.(*ast.IndexExpr)
		if !ok {
			continue
		}
		m := mapOperand(pass, idx.X)
		if m == "" {
			continue
		}
		if key, isLit := literalKey(pass, idx.Index); isLit {
			if presentByKey[presenceKey{m: m, key: key}] {
				continue
			}
		} else if presentByMap[m] {
			continue
		}
		if assertOK[i] == nil {
			continue
		}
		var asserted types.Object
		if id, ok := st.Lhs[0].(*ast.Ident); ok && id.Name != "_" {
			asserted = pass.TypesInfo.ObjectOf(id)
		}
		for _, br := range notOKBranches(pass, body, assertOK[i]) {
			if branchIsLax(pass, br, hasErrorResult, asserted, body) {
				pass.Reportf(st.Pos(),
					"type assertion on %s treated as absence: a key present with the wrong type falls into the not-found branch and silently drops the caller's input; separate presence (v, present := m[k]) or return an error",
					m)
				break
			}
		}
	}

	params := map[types.Object]bool{}
	if fnType.Params != nil {
		for _, field := range fnType.Params.List {
			for _, id := range field.Names {
				if obj := pass.TypesInfo.Defs[id]; obj != nil {
					params[obj] = true
				}
			}
		}
	}
	ast.Inspect(body, func(n ast.Node) bool {
		if _, isLit := n.(*ast.FuncLit); isLit {
			return false
		}
		st, ok := n.(*ast.AssignStmt)
		if !ok || len(st.Lhs) != 2 || len(st.Rhs) != 1 {
			return true
		}
		blank, ok := st.Lhs[1].(*ast.Ident)
		if !ok || blank.Name != "_" {
			return true
		}
		assert, ok := st.Rhs[0].(*ast.TypeAssertExpr)
		if !ok || assert.Type == nil {
			return true
		}
		recv, ok := assert.X.(*ast.Ident)
		if !ok || !params[pass.TypesInfo.ObjectOf(recv)] {
			return true
		}
		if t := pass.TypesInfo.TypeOf(recv); t == nil {
			return true
		} else if iface, isIface := t.Underlying().(*types.Interface); !isIface || !iface.Empty() {
			return true
		}
		if at := pass.TypesInfo.TypeOf(assert.Type); at == nil {
			return true
		} else if _, isIface := at.Underlying().(*types.Interface); isIface {
			return true
		}
		x, ok := st.Lhs[0].(*ast.Ident)
		if !ok || x.Name == "_" {
			return true
		}
		if !usedInCallOrReturn(pass, body, st.End(), pass.TypesInfo.ObjectOf(x)) {
			return true
		}
		pass.Reportf(st.Pos(),
			"comma-ok assertion on %s (a caller-supplied any) discards the ok: a payload of the wrong type becomes %s's zero value and flows on unchecked; handle the failed assertion or surface an error",
			recv.Name, types.ExprString(assert.Type))
		return true
	})
}

func usedInCallOrReturn(pass *analysis.Pass, body *ast.BlockStmt, from token.Pos, obj types.Object) bool {
	copies := map[types.Object]bool{obj: true}
	ast.Inspect(body, func(n ast.Node) bool {
		st, ok := n.(*ast.AssignStmt)
		if !ok || len(st.Lhs) != 1 || len(st.Rhs) != 1 {
			return true
		}
		if dst, ok := st.Lhs[0].(*ast.Ident); ok && dst.Name != "_" {
			if src, ok := st.Rhs[0].(*ast.Ident); ok && copies[pass.TypesInfo.ObjectOf(src)] {
				if o := pass.TypesInfo.ObjectOf(dst); o != nil {
					copies[o] = true
				}
			}
		}
		return true
	})
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		if found {
			return false
		}
		var region ast.Node
		switch e := n.(type) {
		case *ast.CallExpr:
			if e.Pos() < from {
				return true
			}
			region = e
		case *ast.ReturnStmt:
			if e.Pos() < from {
				return true
			}
			region = e
		}
		if region == nil {
			return true
		}
		ast.Inspect(region, func(m ast.Node) bool {
			if id, ok := m.(*ast.Ident); ok && copies[pass.TypesInfo.ObjectOf(id)] {
				found = true
			}
			return !found
		})
		return !found
	})
	return found
}

func literalKey(pass *analysis.Pass, e ast.Expr) (string, bool) {
	lit, ok := e.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return "", false
	}
	if tv, ok := pass.TypesInfo.Types[lit]; ok && tv.Value != nil {
		return tv.Value.ExactString(), true
	}
	return lit.Value, true
}

type presenceKey struct{ m, key string }

func mapOperand(pass *analysis.Pass, e ast.Expr) string {
	t := pass.TypesInfo.TypeOf(e)
	if t == nil {
		return ""
	}
	mt, ok := t.Underlying().(*types.Map)
	if !ok {
		return ""
	}
	if !types.Identical(mt.Key(), types.Typ[types.String]) {
		return ""
	}
	iface, ok := mt.Elem().Underlying().(*types.Interface)
	if !ok || iface.NumMethods() != 0 {
		return ""
	}
	return types.ExprString(e)
}

func okVar(pass *analysis.Pass, e ast.Expr) types.Object {
	id, ok := e.(*ast.Ident)
	if !ok || id.Name == "_" {
		return nil
	}
	obj := pass.TypesInfo.ObjectOf(id)
	if obj == nil {
		return nil
	}
	if _, ok := obj.(*types.Var); !ok {
		return nil
	}
	return obj
}

func notOKBranches(pass *analysis.Pass, body *ast.BlockStmt, okObj types.Object) []*ast.BlockStmt {
	parents := dominance.Parents(body)
	var out []*ast.BlockStmt
	ast.Inspect(body, func(n ast.Node) bool {
		switch st := n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.IfStmt:
			if mentionsNotOK(pass, st.Cond, okObj) {
				out = append(out, st.Body)
			}
			if st.Else != nil && isIdentObj(pass, st.Cond, okObj) {
				if els, ok := st.Else.(*ast.BlockStmt); ok {
					out = append(out, els)
				}
			}
			if st.Else == nil && requiresOK(pass, st.Cond, okObj) && dominance.Diverges(st.Body) {
				if ft := fallThroughRegion(parents, st); ft != nil {
					out = append(out, ft)
				}
			}
		case *ast.SwitchStmt:
			for _, cc := range st.Body.List {
				clause, ok := cc.(*ast.CaseClause)
				if !ok {
					continue
				}
				for _, e := range clause.List {
					if mentionsNotOK(pass, e, okObj) ||
						(st.Tag != nil && isIdentObj(pass, st.Tag, okObj) && isFalse(e)) {
						out = append(out, &ast.BlockStmt{List: clause.Body})
						break
					}
				}
			}
		}
		return true
	})
	return out
}

func requiresOK(pass *analysis.Pass, cond ast.Expr, okObj types.Object) bool {
	cond = ast.Unparen(cond)
	if expr, ok := cond.(*ast.BinaryExpr); ok {
		switch expr.Op {
		case token.LAND:
			return requiresOK(pass, expr.X, okObj) || requiresOK(pass, expr.Y, okObj)
		case token.LOR:
			return requiresOK(pass, expr.X, okObj) && requiresOK(pass, expr.Y, okObj)
		}
	}
	return isIdentObj(pass, cond, okObj)
}

func fallThroughRegion(parents map[ast.Node]ast.Node, st *ast.IfStmt) *ast.BlockStmt {
	blk, ok := parents[st].(*ast.BlockStmt)
	if !ok {
		return nil
	}
	idx := -1
	for i, s := range blk.List {
		if s == st {
			idx = i
			break
		}
	}
	if idx < 0 {
		return nil
	}
	var list []ast.Stmt
	for _, s := range blk.List[idx+1:] {
		list = append(list, s)
		if diverges(s) {
			break
		}
	}
	return &ast.BlockStmt{List: list}
}

func diverges(s ast.Stmt) bool {
	switch x := s.(type) {
	case *ast.ReturnStmt, *ast.BranchStmt:
		return true
	case *ast.ExprStmt:
		if call, ok := x.X.(*ast.CallExpr); ok {
			if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "panic" {
				return true
			}
		}
	}
	return false
}

func mentionsNotOK(pass *analysis.Pass, cond ast.Expr, okObj types.Object) bool {
	switch c := cond.(type) {
	case *ast.UnaryExpr:
		return c.Op == token.NOT && isIdentObj(pass, c.X, okObj)
	case *ast.BinaryExpr:
		if mentionsNotOK(pass, c.X, okObj) || mentionsNotOK(pass, c.Y, okObj) {
			return true
		}
		if c.Op == token.EQL {
			if isIdentObj(pass, c.X, okObj) && isFalse(c.Y) {
				return true
			}
			if isIdentObj(pass, c.Y, okObj) && isFalse(c.X) {
				return true
			}
		}
		return false
	case *ast.ParenExpr:
		return mentionsNotOK(pass, c.X, okObj)
	default:
		return false
	}
}

func isIdentObj(pass *analysis.Pass, e ast.Expr, obj types.Object) bool {
	id, ok := e.(*ast.Ident)
	return ok && pass.TypesInfo.ObjectOf(id) == obj
}

func isFalse(e ast.Expr) bool {
	id, ok := e.(*ast.Ident)
	return ok && id.Name == "false"
}

func branchIsLax(pass *analysis.Pass, br *ast.BlockStmt, hasErrorResult bool, asserted types.Object, body *ast.BlockStmt) bool {
	labels := map[string]bool{}
	var jumps []*ast.BranchStmt
	ast.Inspect(br, func(n ast.Node) bool {
		switch st := n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.LabeledStmt:
			labels[st.Label.Name] = true
		case *ast.BranchStmt:
			if st.Tok == token.GOTO && st.Label != nil {
				jumps = append(jumps, st)
			}
		}
		return true
	})

	falloff := &ast.ReturnStmt{}
	region := &ast.BlockStmt{List: append(slices.Clone(br.List), falloff)}
	external := map[*ast.ReturnStmt]bool{}
	for _, jump := range jumps {
		if labels[jump.Label.Name] {
			continue
		}
		labels[jump.Label.Name] = true
		ret := &ast.ReturnStmt{}
		external[ret] = gotoSurfacesError(pass, body, jump)
		region.List = append(region.List, &ast.LabeledStmt{Label: jump.Label, Stmt: ret})
	}
	graph := cfg.New(region, func(call *ast.CallExpr) bool {
		id, ok := ast.Unparen(call.Fun).(*ast.Ident)
		return !ok || pass.TypesInfo.Uses[id] != types.Universe.Lookup("panic")
	})
	type pathState struct {
		block    *cfg.Block
		recorded bool
		zeroed   bool
	}
	pending := []pathState{{block: graph.Blocks[0]}}
	seen := map[pathState]bool{}
	for len(pending) > 0 {
		path := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		if seen[path] {
			continue
		}
		seen[path] = true
		if jump, ok := path.block.Stmt.(*ast.BranchStmt); ok && path.block.Kind == cfg.KindUnreachable {
			if !path.recorded && (jump.Tok == token.CONTINUE || hasErrorResult && jump.Tok == token.BREAK) {
				return true
			}
		}
		for _, node := range path.block.Nodes {
			switch st := node.(type) {
			case *ast.AssignStmt:
				for _, rhs := range st.Rhs {
					path.recorded = path.recorded || carriesError(pass, rhs)
				}
				path.zeroed = path.zeroed || zeroesAsserted(pass, st, asserted)
			case *ast.ReturnStmt:
				if !hasErrorResult {
					break
				}
				if st == falloff {
					if path.zeroed && !path.recorded {
						return true
					}
				} else if refuses, stub := external[st]; stub {
					if !refuses && !path.recorded {
						return true
					}
				} else if len(st.Results) == 0 {
					if !path.recorded {
						return true
					}
				} else if !slices.ContainsFunc(st.Results, func(e ast.Expr) bool { return carriesError(pass, e) }) {
					return true
				}
			}
		}
		for _, next := range path.block.Succs {
			pending = append(pending, pathState{block: next, recorded: path.recorded, zeroed: path.zeroed})
		}
	}
	return false
}

func gotoSurfacesError(pass *analysis.Pass, body *ast.BlockStmt, branch *ast.BranchStmt) bool {
	if branch.Label == nil {
		return false
	}
	graph := cfg.New(body, func(*ast.CallExpr) bool { return true })
	visiting := map[*cfg.Block]bool{}
	var refuses func(*cfg.Block) bool
	refuses = func(block *cfg.Block) bool {
		if visiting[block] {
			return false
		}
		visiting[block] = true
		defer delete(visiting, block)
		for _, node := range block.Nodes {
			if statement, ok := node.(*ast.ReturnStmt); ok {
				for _, result := range statement.Results {
					if carriesError(pass, result) {
						return true
					}
				}
				return false
			}
		}
		if len(block.Succs) == 0 {
			return false
		}
		for _, successor := range block.Succs {
			if !refuses(successor) {
				return false
			}
		}
		return true
	}
	for _, block := range graph.Blocks {
		label, ok := block.Stmt.(*ast.LabeledStmt)
		if ok && block.Kind == cfg.KindLabel && pass.TypesInfo.ObjectOf(label.Label) == pass.TypesInfo.ObjectOf(branch.Label) {
			return refuses(block)
		}
	}
	return false
}

func zeroesAsserted(pass *analysis.Pass, st *ast.AssignStmt, asserted types.Object) bool {
	if asserted == nil {
		return false
	}
	for i, lhs := range st.Lhs {
		id, ok := lhs.(*ast.Ident)
		if ok && pass.TypesInfo.ObjectOf(id) == asserted && i < len(st.Rhs) && isZeroLiteral(pass, st.Rhs[i]) {
			return true
		}
	}
	return false
}

func isZeroLiteral(pass *analysis.Pass, e ast.Expr) bool {
	tv, ok := pass.TypesInfo.Types[e]
	if !ok || tv.Value == nil {
		return false
	}
	switch tv.Value.Kind() {
	case constant.Int:
		return tv.Value.ExactString() == "0"
	case constant.String:
		return tv.Value.ExactString() == `""`
	case constant.Bool:
		return !constant.BoolVal(tv.Value)
	}
	return false
}

func carriesError(pass *analysis.Pass, e ast.Expr) bool {
	if nilErrorValue(pass, e) || zeroErrorVariable(pass, e) {
		return false
	}
	t := pass.TypesInfo.TypeOf(e)
	if t == nil {
		return false
	}
	if tup, ok := t.(*types.Tuple); ok {
		for i := range tup.Len() {
			et := tup.At(i).Type()
			if types.Implements(et, errorIface) || types.Identical(et, errorIface) {
				return true
			}
		}
		return false
	}
	return types.Implements(t, errorIface) || types.Identical(t, errorIface)
}

func nilErrorValue(pass *analysis.Pass, expression ast.Expr) bool {
	expression = ast.Unparen(expression)
	if identifier, ok := expression.(*ast.Ident); ok {
		_, isNil := pass.TypesInfo.ObjectOf(identifier).(*types.Nil)
		return isNil
	}
	if conversion, ok := expression.(*ast.CallExpr); ok && len(conversion.Args) == 1 && pass.TypesInfo.Types[conversion.Fun].IsType() {
		if !types.IsInterface(pass.TypesInfo.TypeOf(conversion.Fun)) {
			return false
		}
		return nilErrorValue(pass, conversion.Args[0])
	}
	return false
}

func zeroErrorVariable(pass *analysis.Pass, expression ast.Expr) bool {
	identifier, ok := ast.Unparen(expression).(*ast.Ident)
	if !ok {
		return false
	}
	object, ok := pass.TypesInfo.ObjectOf(identifier).(*types.Var)
	if !ok || object.Parent() == pass.Pkg.Scope() || !types.IsInterface(object.Type()) {
		return false
	}
	declared, assigned := false, false
	for _, file := range pass.Files {
		ast.Inspect(file, func(node ast.Node) bool {
			if node == nil || node.Pos() >= expression.Pos() {
				return false
			}
			switch statement := node.(type) {
			case *ast.ValueSpec:
				for index, name := range statement.Names {
					if pass.TypesInfo.ObjectOf(name) == object {
						declared = true
						if index < len(statement.Values) && !nilErrorValue(pass, statement.Values[index]) {
							assigned = true
						}
					}
				}
			case *ast.AssignStmt:
				for index, left := range statement.Lhs {
					if name, ok := ast.Unparen(left).(*ast.Ident); ok && pass.TypesInfo.ObjectOf(name) == object {
						declared = declared || pass.TypesInfo.Defs[name] == object
						if len(statement.Rhs) != len(statement.Lhs) || !nilErrorValue(pass, statement.Rhs[index]) {
							assigned = true
						}
					}
				}
			case *ast.UnaryExpr:
				if statement.Op == token.AND {
					if name, ok := ast.Unparen(statement.X).(*ast.Ident); ok && pass.TypesInfo.ObjectOf(name) == object {
						assigned = true
					}
				}
			}
			return true
		})
	}
	return declared && !assigned
}

var errorIface = types.Universe.Lookup("error").Type().Underlying().(*types.Interface)
