// Package fmtformat reports URL-encoder output (url.Values.Encode,
// url.QueryEscape, url.PathEscape) that reaches a fmt format string,
// where its %XX escapes are read as verbs. Pass the encoded value as a
// value argument, or double its percent signs before formatting with it.
package fmtformat

import (
	"go/ast"
	"go/token"
	"go/types"
	"maps"

	"golang.org/x/tools/go/analysis"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/pathflow"
)

const Doc = "report URL-encoded values used as fmt format strings"

var Analyzer = &analysis.Analyzer{
	Name: "fmtformat",
	Doc:  Doc,
	Run:  run,
}

var fmtFormatArg = map[string]int{
	"Sprintf": 0,
	"Printf":  0,
	"Errorf":  0,
	"Fprintf": 1,
}

func run(pass *analysis.Pass) (any, error) {
	funcs := pathflow.FuncsWithBodies(pass)
	returnsTainted := collectTaintedReturns(pass, funcs)
	for _, fd := range funcs {
		walkTaint(pass, fd, returnsTainted, func(call *ast.CallExpr, tainted *taintState) {
			checkFmtCall(pass, call, returnsTainted, tainted)
		})
	}
	return nil, nil
}

func collectTaintedReturns(pass *analysis.Pass, funcs []*ast.FuncDecl) map[*types.Func]uint64 {
	out := map[*types.Func]uint64{}
	for collectTaintedPass(pass, funcs, out) {
	}
	return out
}

func collectTaintedPass(pass *analysis.Pass, funcs []*ast.FuncDecl, out map[*types.Func]uint64) bool {
	changed := false
	for _, fd := range funcs {
		fn, ok := pass.TypesInfo.Defs[fd.Name].(*types.Func)
		if !ok {
			continue
		}
		mask := walkTaint(pass, fd, out, func(*ast.CallExpr, *taintState) {})
		if mask&^out[fn] != 0 {
			out[fn] |= mask
			changed = true
		}
	}
	return changed
}

type taintState struct {
	objs      map[types.Object]bool
	litMasks  map[*ast.FuncLit]uint64
	discarded map[*ast.FuncLit]bool
	frames    []*funcFrame
}

type funcFrame struct {
	lit     *ast.FuncLit
	results *ast.FieldList
	branch  int
	mask    uint64
	after   map[types.Object]bool
}

func (s *taintState) frame() *funcFrame { return s.frames[len(s.frames)-1] }

func (s *taintState) enter(n ast.Node) {
	if lit, ok := n.(*ast.FuncLit); ok {
		s.frames = append(s.frames, &funcFrame{lit: lit, results: lit.Type.Results, after: maps.Clone(s.objs)})
		return
	}
	s.frame().branch += branchDelta(n)
}

func (s *taintState) leave(n ast.Node) {
	if _, ok := n.(*ast.FuncLit); !ok {
		s.frame().branch -= branchDelta(n)
		return
	}
	s.keepTaintAfterLiteral()
	f := s.frame()
	s.frames = s.frames[:len(s.frames)-1]
	s.litMasks[f.lit] = f.mask
	s.objs = f.after
}

func (s *taintState) keepTaintAfterLiteral() {
	if f := s.frame(); f.lit != nil && !s.discarded[f.lit] {
		maps.Copy(f.after, s.objs)
	}
}

func branchDelta(n ast.Node) int {
	switch n.(type) {
	case *ast.IfStmt, *ast.ForStmt, *ast.RangeStmt, *ast.SwitchStmt, *ast.TypeSwitchStmt, *ast.SelectStmt:
		return 1
	}
	return 0
}

func discardedLits(pass *analysis.Pass, body *ast.BlockStmt) map[*ast.FuncLit]bool {
	out := map[*ast.FuncLit]bool{}
	held := map[types.Object]*ast.FuncLit{}
	discards := map[*ast.Ident]bool{}
	bind := func(name *ast.Ident, value ast.Expr) {
		value = ast.Unparen(value)
		lit, isLit := value.(*ast.FuncLit)
		id, isIdent := value.(*ast.Ident)
		switch {
		case name.Name == "_" && isLit:
			out[lit] = true
		case name.Name == "_" && isIdent:
			discards[id] = true
		case isLit:
			if obj := pass.TypesInfo.Defs[name]; obj != nil {
				held[obj] = lit
			}
		}
	}
	ast.Inspect(body, func(n ast.Node) bool {
		bindFuncLits(n, bind)
		return true
	})
	for _, lit := range held {
		out[lit] = true
	}
	ast.Inspect(body, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok && !discards[id] {
			if lit := held[pass.TypesInfo.Uses[id]]; lit != nil {
				delete(out, lit)
			}
		}
		return true
	})
	return out
}

func bindFuncLits(n ast.Node, bind func(name *ast.Ident, value ast.Expr)) {
	switch st := n.(type) {
	case *ast.AssignStmt:
		if len(st.Lhs) != len(st.Rhs) {
			return
		}
		for i, lhs := range st.Lhs {
			if name, ok := lhs.(*ast.Ident); ok {
				bind(name, st.Rhs[i])
			}
		}
	case *ast.ValueSpec:
		for i, value := range st.Values {
			if len(st.Names) == len(st.Values) {
				bind(st.Names[i], value)
			}
		}
	}
}

func walkTaint(pass *analysis.Pass, fd *ast.FuncDecl, returnsTainted map[*types.Func]uint64, onCall func(*ast.CallExpr, *taintState)) uint64 {
	outer := &funcFrame{results: fd.Type.Results}
	tainted := &taintState{
		objs:      map[types.Object]bool{},
		litMasks:  map[*ast.FuncLit]uint64{},
		discarded: discardedLits(pass, fd.Body),
		frames:    []*funcFrame{outer},
	}
	var stack []ast.Node
	ast.Inspect(fd.Body, func(n ast.Node) bool {
		if n != nil {
			stack = append(stack, n)
			tainted.enter(n)
			return true
		}
		top := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		tainted.leave(top)
		if call, ok := top.(*ast.CallExpr); ok {
			onCall(call, tainted)
		}
		recordTaint(pass, top, returnsTainted, tainted)
		return false
	})
	return outer.mask
}

func recordTaint(pass *analysis.Pass, n ast.Node, returnsTainted map[*types.Func]uint64, tainted *taintState) {
	switch st := n.(type) {
	case *ast.AssignStmt:
		recordTaintedAssigns(pass, st, returnsTainted, tainted, tainted.frame().branch == 0 && st.Tok == token.ASSIGN)
	case *ast.ValueSpec:
		recordTaintedValueSpec(pass, st, returnsTainted, tainted)
	case *ast.ExprStmt:
		markWriterReceiver(pass, st.X, returnsTainted, tainted)
	case *ast.ReturnStmt:
		f := tainted.frame()
		f.mask |= returnTaintMask(pass, st, f.results, returnsTainted, tainted)
		tainted.keepTaintAfterLiteral()
	}
}

func returnTaintMask(pass *analysis.Pass, st *ast.ReturnStmt, results *ast.FieldList, returnsTainted map[*types.Func]uint64, tainted *taintState) uint64 {
	if len(st.Results) == 0 {
		return namedReturnMask(pass, results, tainted)
	}
	if len(st.Results) == 1 {
		return exprTaintMask(pass, st.Results[0], returnsTainted, tainted)
	}
	var mask uint64
	for i, r := range st.Results {
		if i < 64 && taint(pass, r, returnsTainted, tainted) != nil {
			mask |= 1 << i
		}
	}
	return mask
}

func namedReturnMask(pass *analysis.Pass, results *ast.FieldList, tainted *taintState) uint64 {
	if results == nil {
		return 0
	}
	var mask uint64
	idx := 0
	for _, f := range results.List {
		for _, name := range f.Names {
			if idx < 64 {
				if obj := pass.TypesInfo.ObjectOf(name); obj != nil && tainted.objs[obj] {
					mask |= 1 << idx
				}
			}
			idx++
		}
	}
	return mask
}

func exprTaintMask(pass *analysis.Pass, e ast.Expr, returnsTainted map[*types.Func]uint64, tainted *taintState) uint64 {
	if call, ok := ast.Unparen(e).(*ast.CallExpr); ok {
		if m := calleeReturnMask(pass, call, returnsTainted, tainted); m != 0 {
			return m
		}
	}
	if taint(pass, e, returnsTainted, tainted) != nil {
		return 1
	}
	return 0
}

func calleeReturnMask(pass *analysis.Pass, call *ast.CallExpr, returnsTainted map[*types.Func]uint64, tainted *taintState) uint64 {
	if lit, ok := ast.Unparen(call.Fun).(*ast.FuncLit); ok {
		return tainted.litMasks[lit]
	}
	if fn := calledFunc(pass, call); fn != nil {
		return returnsTainted[fn]
	}
	return 0
}

func recordTaintedAssigns(pass *analysis.Pass, st *ast.AssignStmt, returnsTainted map[*types.Func]uint64, tainted *taintState, canClear bool) {
	for _, rhs := range st.Rhs {
		markWriterReceiver(pass, rhs, returnsTainted, tainted)
	}
	slots := rhsTaintSlots(pass, len(st.Lhs), st.Rhs, returnsTainted, tainted)
	for i, lhs := range st.Lhs {
		id, ok := lhs.(*ast.Ident)
		if !ok {
			continue
		}
		updateTaintObj(pass.TypesInfo.ObjectOf(id), i < len(slots) && slots[i], canClear, tainted)
	}
}

func recordTaintedValueSpec(pass *analysis.Pass, spec *ast.ValueSpec, returnsTainted map[*types.Func]uint64, tainted *taintState) {
	for _, rhs := range spec.Values {
		markWriterReceiver(pass, rhs, returnsTainted, tainted)
	}
	slots := rhsTaintSlots(pass, len(spec.Names), spec.Values, returnsTainted, tainted)
	for i, name := range spec.Names {
		updateTaintObj(pass.TypesInfo.ObjectOf(name), i < len(slots) && slots[i], false, tainted)
	}
}

func rhsTaintSlots(pass *analysis.Pass, lhsCount int, rhs []ast.Expr, returnsTainted map[*types.Func]uint64, tainted *taintState) []bool {
	slots := make([]bool, lhsCount)
	if len(rhs) == 1 && lhsCount > 1 {
		mask := exprTaintMask(pass, rhs[0], returnsTainted, tainted)
		for i := 0; i < lhsCount && i < 64; i++ {
			slots[i] = (mask & (1 << i)) != 0
		}
		return slots
	}
	for i, e := range rhs {
		if i < lhsCount {
			slots[i] = taint(pass, e, returnsTainted, tainted) != nil
		}
	}
	return slots
}

func updateTaintObj(obj types.Object, isTainted, canClear bool, tainted *taintState) {
	if obj == nil {
		return
	}
	if isTainted {
		tainted.objs[obj] = true
		return
	}
	if canClear {
		delete(tainted.objs, obj)
	}
}

func anyTainted(pass *analysis.Pass, exprs []ast.Expr, returnsTainted map[*types.Func]uint64, tainted *taintState) bool {
	for _, e := range exprs {
		if taint(pass, e, returnsTainted, tainted) != nil {
			return true
		}
	}
	return false
}

func checkFmtCall(pass *analysis.Pass, call *ast.CallExpr, returnsTainted map[*types.Func]uint64, tainted *taintState) {
	key, argIdx := fmtCall(pass, call)
	if key == "" || argIdx >= len(call.Args) {
		return
	}
	if taint(pass, call.Args[argIdx], returnsTainted, tainted) != nil {
		pass.Reportf(call.Pos(), "fmtformat: URL-encoded value in the %s format string; %%XX escapes act as verbs — pass it as a value argument or %%-double it", key)
	}
}

func markWriterReceiver(pass *analysis.Pass, e ast.Expr, rt map[*types.Func]uint64, tainted *taintState) {
	call, ok := ast.Unparen(e).(*ast.CallExpr)
	if !ok || len(call.Args) != 1 {
		return
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "WriteString" {
		return
	}
	if id, ok := sel.X.(*ast.Ident); ok && taint(pass, call.Args[0], rt, tainted) != nil {
		if obj := pass.TypesInfo.ObjectOf(id); obj != nil {
			tainted.objs[obj] = true
		}
	}
}

func taint(pass *analysis.Pass, e ast.Expr, returnsTainted map[*types.Func]uint64, tainted *taintState) ast.Expr {
	switch v := e.(type) {
	case *ast.ParenExpr:
		return taint(pass, v.X, returnsTainted, tainted)
	case *ast.CallExpr:
		return callTaint(pass, v, returnsTainted, tainted)
	case *ast.Ident:
		if obj := pass.TypesInfo.ObjectOf(v); obj != nil && tainted.objs[obj] {
			return v
		}
	case *ast.BinaryExpr:
		if v.Op != token.ADD {
			return nil
		}
		if s := taint(pass, v.X, returnsTainted, tainted); s != nil {
			return s
		}
		return taint(pass, v.Y, returnsTainted, tainted)
	}
	return nil
}

func callTaint(pass *analysis.Pass, v *ast.CallExpr, returnsTainted map[*types.Func]uint64, tainted *taintState) ast.Expr {
	if isEncoder(pass, v) {
		return v
	}
	if isTaintedBuilderString(pass, v, tainted) {
		return v
	}
	if calleeReturnMask(pass, v, returnsTainted, tainted)&1 != 0 {
		return v
	}
	if key, argIdx := fmtCall(pass, v); key != "" && anyTainted(pass, v.Args[min(1, argIdx):], returnsTainted, tainted) {
		return v
	}
	return nil
}

func calledFunc(pass *analysis.Pass, call *ast.CallExpr) *types.Func {
	fun := ast.Unparen(call.Fun)
	switch idx := fun.(type) {
	case *ast.IndexExpr:
		fun = ast.Unparen(idx.X)
	case *ast.IndexListExpr:
		fun = ast.Unparen(idx.X)
	}
	var fn *types.Func
	switch fun := fun.(type) {
	case *ast.Ident:
		fn, _ = pass.TypesInfo.Uses[fun].(*types.Func)
	case *ast.SelectorExpr:
		if sel := pass.TypesInfo.Selections[fun]; sel != nil {
			fn, _ = sel.Obj().(*types.Func)
		} else {
			fn, _ = pass.TypesInfo.Uses[fun.Sel].(*types.Func)
		}
	}
	if fn == nil {
		return nil
	}
	return fn.Origin()
}

func isTaintedBuilderString(pass *analysis.Pass, v *ast.CallExpr, tainted *taintState) bool {
	if len(v.Args) != 0 {
		return false
	}
	sel, ok := v.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "String" {
		return false
	}
	id, ok := sel.X.(*ast.Ident)
	if !ok {
		return false
	}
	obj := pass.TypesInfo.ObjectOf(id)
	return obj != nil && tainted.objs[obj]
}

func fmtCall(pass *analysis.Pass, call *ast.CallExpr) (string, int) {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return "", 0
	}
	id, ok := sel.X.(*ast.Ident)
	if !ok {
		return "", 0
	}
	pn, ok := pass.TypesInfo.Uses[id].(*types.PkgName)
	if !ok || pn.Imported().Path() != "fmt" {
		return "", 0
	}
	if i, ok := fmtFormatArg[sel.Sel.Name]; ok {
		return "fmt." + sel.Sel.Name, i
	}
	return "", 0
}

func isEncoder(pass *analysis.Pass, call *ast.CallExpr) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	switch sel.Sel.Name {
	case "QueryEscape", "PathEscape":
		return isNetURLPkg(pass, sel.X)
	case "Encode":
		return isURLValues(pass, sel.X)
	}
	return false
}

func isNetURLPkg(pass *analysis.Pass, x ast.Expr) bool {
	id, ok := x.(*ast.Ident)
	if !ok {
		return false
	}
	pn, ok := pass.TypesInfo.Uses[id].(*types.PkgName)
	return ok && pn.Imported().Path() == "net/url"
}

func isURLValues(pass *analysis.Pass, x ast.Expr) bool {
	tv, ok := pass.TypesInfo.Types[x]
	if !ok {
		return false
	}
	named, ok := tv.Type.(*types.Named)
	if !ok {
		return false
	}
	pkg := named.Obj().Pkg()
	return pkg != nil && pkg.Path() == "net/url" && named.Obj().Name() == "Values"
}
