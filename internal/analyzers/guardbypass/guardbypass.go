// Package guardbypass reports a direct call to an interface method that a
// recover guard already wraps. A guard is a function that defers a recover on
// every path and then makes one call of a method on one of its own
// interface-typed parameters, as core-ui/app's SafeScreenTitle does. Call the
// guard, or recover in the calling function itself; a deliberate bare call
// carries //gofastr:allow(guardbypass) <why>.
package guardbypass

import (
	"go/ast"
	"go/token"
	"go/types"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/astx"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/pathflow"
	"golang.org/x/tools/go/analysis"
)

var Analyzer = &analysis.Analyzer{
	Name:      "guardbypass",
	Doc:       "report a direct call to an interface method that a recover guard (a function deferring recover around param.M()) already wraps: call the guard",
	Run:       run,
	FactTypes: []analysis.Fact{(*guardFact)(nil)},
}

type guardFact struct {
	Param  int
	Method string
}

func (*guardFact) AFact()           {}
func (f *guardFact) String() string { return "recover guard for " + f.Method }

type checker struct {
	pass   *analysis.Pass
	decls  map[*types.Func]*ast.FuncDecl
	guards map[*types.Func][]*types.Func
}

func run(pass *analysis.Pass) (any, error) {
	c := &checker{pass: pass, decls: astx.FuncDecls(pass), guards: map[*types.Func][]*types.Func{}}
	c.findLocalGuards()
	c.importGuards()
	for m, gs := range c.guards {
		slices.SortFunc(gs, func(a, b *types.Func) int { return guardRank(m, a, b) })
	}
	for _, f := range pass.Files {
		if pathflow.IsTestFile(pass, f) {
			continue
		}
		ast.PreorderStack(f, nil, func(n ast.Node, stack []ast.Node) bool {
			if call, ok := n.(*ast.CallExpr); ok {
				c.check(call, stack)
			}
			return true
		})
	}
	return nil, nil
}

func (c *checker) findLocalGuards() {
	fns := make([]*types.Func, 0, len(c.decls))
	for fn := range c.decls {
		fns = append(fns, fn)
	}
	slices.SortFunc(fns, func(a, b *types.Func) int { return int(a.Pos() - b.Pos()) })
	for _, fn := range fns {
		fd := c.decls[fn]
		if pathflow.InTestFile(c.pass, fd) {
			continue
		}
		gc, ok := c.guardedCall(fn, fd.Body)
		if !ok {
			continue
		}
		c.guards[gc.method] = append(c.guards[gc.method], fn)
		if fn.Exported() {
			c.pass.ExportObjectFact(fn, &guardFact{Param: gc.param, Method: gc.method.Name()})
		}
	}
}

func (c *checker) importGuards() {
	for _, of := range c.pass.AllObjectFacts() {
		fact, ok := of.Fact.(*guardFact)
		if !ok {
			continue
		}
		fn, ok := of.Object.(*types.Func)
		if !ok || fn.Pkg() == c.pass.Pkg {
			continue
		}
		params := fn.Signature().Params()
		if fact.Param >= params.Len() {
			continue
		}
		obj, _, _ := types.LookupFieldOrMethod(params.At(fact.Param).Type(), false, fn.Pkg(), fact.Method)
		if m, ok := obj.(*types.Func); ok {
			c.guards[m.Origin()] = append(c.guards[m.Origin()], fn)
		}
	}
}

type localCall struct {
	param  int
	method *types.Func
}

func (c *checker) guardedCall(fn *types.Func, body *ast.BlockStmt) (localCall, bool) {
	after := c.recoverFrom(body)
	if after == token.NoPos {
		return localCall{}, false
	}
	params := fn.Signature().Params()
	index := map[types.Object]int{}
	for i := range params.Len() {
		if types.IsInterface(params.At(i).Type()) {
			index[params.At(i)] = i
		}
	}
	var found localCall
	ok := false
	for _, st := range body.List {
		if st.Pos() < after {
			continue
		}
		if _, isDefer := st.(*ast.DeferStmt); isDefer {
			continue
		}
		if call := wrappedCall(st); call != nil && !ok {
			if lc, isParam := c.paramCall(call, index); isParam {
				found, ok = lc, true
				continue
			}
		}
		switch st.(type) {
		case *ast.ReturnStmt, *ast.IfStmt:
			if !callsAnything(st) {
				continue
			}
		}
		return localCall{}, false
	}
	return found, ok
}

func wrappedCall(st ast.Stmt) *ast.CallExpr {
	var e ast.Expr
	switch x := st.(type) {
	case *ast.ReturnStmt:
		if len(x.Results) == 1 {
			e = x.Results[0]
		}
	case *ast.ExprStmt:
		e = x.X
	case *ast.AssignStmt:
		if len(x.Rhs) == 1 {
			e = x.Rhs[0]
		}
	}
	call, _ := ast.Unparen(e).(*ast.CallExpr)
	return call
}

func (c *checker) paramCall(call *ast.CallExpr, index map[types.Object]int) (localCall, bool) {
	sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !ok {
		return localCall{}, false
	}
	id, ok := ast.Unparen(sel.X).(*ast.Ident)
	if !ok {
		return localCall{}, false
	}
	i, ok := index[c.pass.TypesInfo.Uses[id]]
	if !ok {
		return localCall{}, false
	}
	m := c.ifaceMethod(sel)
	if m == nil {
		return localCall{}, false
	}
	return localCall{param: i, method: m}, true
}

func callsAnything(n ast.Node) bool {
	found := false
	ast.Inspect(n, func(x ast.Node) bool {
		if _, ok := x.(*ast.CallExpr); ok {
			found = true
		}
		return !found
	})
	return found
}

func (c *checker) ifaceMethod(sel *ast.SelectorExpr) *types.Func {
	s := c.pass.TypesInfo.Selections[sel]
	if s == nil || s.Kind() != types.MethodVal || !types.IsInterface(s.Recv()) {
		return nil
	}
	m, ok := s.Obj().(*types.Func)
	if !ok {
		return nil
	}
	return m.Origin()
}

func guardRank(m, a, b *types.Func) int {
	rank := func(g *types.Func) int {
		r := 0
		if g.Pkg() != m.Pkg() {
			r += 2
		}
		if !g.Exported() {
			r++
		}
		return r
	}
	if d := rank(a) - rank(b); d != 0 {
		return d
	}
	return strings.Compare(a.FullName(), b.FullName())
}

func (c *checker) recoverFrom(body *ast.BlockStmt) token.Pos {
	if body == nil {
		return token.NoPos
	}
	for _, st := range body.List {
		d, ok := st.(*ast.DeferStmt)
		if !ok {
			continue
		}
		switch fun := ast.Unparen(d.Call.Fun).(type) {
		case *ast.FuncLit:
			if astx.DirectRecover(c.pass, fun.Body) {
				return d.End()
			}
		case *ast.Ident:
			if fn, ok := c.pass.TypesInfo.Uses[fun].(*types.Func); ok {
				if fd := c.decls[fn]; fd != nil && astx.DirectRecover(c.pass, fd.Body) {
					return d.End()
				}
			}
		}
	}
	return token.NoPos
}

func (c *checker) check(call *ast.CallExpr, stack []ast.Node) {
	sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !ok {
		return
	}
	m := c.ifaceMethod(sel)
	if m == nil {
		return
	}
	guards := c.guards[m]
	if len(guards) == 0 || c.covered(call, stack) {
		return
	}
	g := c.guardName(guards[0])
	c.pass.Reportf(call.Pos(), "%s is called directly, but %s exists to recover its panic: call %s (or recover here)", m.Name(), g, g)
}

func (c *checker) covered(call *ast.CallExpr, stack []ast.Node) bool {
	for i := len(stack) - 1; i >= 0; i-- {
		switch fn := stack[i].(type) {
		case *ast.FuncDecl:
			return c.recoverBefore(fn.Body, call)
		case *ast.FuncLit:
			if c.recoverBefore(fn.Body, call) {
				return true
			}
			if launched(stack, i) {
				return false
			}
		}
	}
	return false
}

func (c *checker) recoverBefore(body *ast.BlockStmt, call *ast.CallExpr) bool {
	at := c.recoverFrom(body)
	return at != token.NoPos && at <= call.Pos()
}

func launched(stack []ast.Node, i int) bool {
	if i < 2 {
		return false
	}
	call, ok := stack[i-1].(*ast.CallExpr)
	if !ok || ast.Unparen(call.Fun) != stack[i] {
		return false
	}
	_, ok = stack[i-2].(*ast.GoStmt)
	return ok
}

func (c *checker) guardName(fn *types.Func) string {
	name := fn.Name()
	if recv := fn.Signature().Recv(); recv != nil {
		if n := astx.NamedOf(recv.Type()); n != nil {
			name = n.Obj().Name() + "." + name
		}
	}
	if fn.Pkg() != nil && fn.Pkg() != c.pass.Pkg {
		name = fn.Pkg().Name() + "." + name
	}
	return name
}
