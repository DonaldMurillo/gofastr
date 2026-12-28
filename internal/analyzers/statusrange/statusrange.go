// Package statusrange reports a response status that reaches WriteHeader,
// http.Error or a status sink (a function whose int parameter reaches one)
// with nothing proving it lies in 100-999: net/http panics outside that
// range, and an error sent with a 2xx reads as success. Clamp it first:
//
//	if code < 400 || code > 599 { code = http.StatusInternalServerError }
package statusrange

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"maps"
	"slices"

	"golang.org/x/tools/go/analysis"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/astx"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/condguard"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/dominance"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/facts"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/localflow"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/rwcall"
)

var Analyzer = &analysis.Analyzer{
	Name:      "statusrange",
	Doc:       "report a non-constant status reaching WriteHeader or http.Error with no range check",
	Run:       run,
	FactTypes: []analysis.Fact{(*statusFacts)(nil)},
}

type statusFacts struct {
	Safe    []int
	Sinks   []int
	Checker []int
}

func (*statusFacts) AFact() {}

func (f *statusFacts) String() string {
	return fmt.Sprintf("status(safe=%v sinks=%v checks=%v)", f.Safe, f.Sinks, f.Checker)
}

type checker struct {
	pass        *analysis.Pass
	decls       map[*types.Func]*ast.FuncDecl
	safe        map[*types.Func][]int
	sinks       map[*types.Func][]int
	checks      map[*types.Func][]int
	stores      []store
	statusField map[*types.Var]bool
	owners      map[*types.Var]*types.TypeName
	litSinks    map[types.Object][]int
	litOf       map[*ast.FuncLit][]int
}

func run(pass *analysis.Pass) (any, error) {
	c := &checker{
		pass:        pass,
		decls:       astx.FuncDecls(pass),
		safe:        map[*types.Func][]int{},
		sinks:       map[*types.Func][]int{},
		checks:      map[*types.Func][]int{},
		statusField: map[*types.Var]bool{},
		litSinks:    map[types.Object][]int{},
		litOf:       map[*ast.FuncLit][]int{},
	}
	c.computeCheckers()
	c.collectStores()
	facts.Fixpoint(0, func() bool {
		a := c.computeStatusFields()
		b := c.computeSafe()
		d := c.computeSinks()
		return a || b || d
	})
	c.exportFacts()
	for _, f := range astx.ProdFiles(pass) {
		c.bindLiterals(f)
		c.scanTree(f)
	}
	c.reportStores()
	return nil, nil
}

func (c *checker) exportFacts() {
	out := map[*types.Func]*statusFacts{}
	for _, m := range []map[*types.Func][]int{c.safe, c.sinks, c.checks} {
		for fn := range m {
			out[fn] = &statusFacts{Safe: c.safe[fn], Sinks: c.sinks[fn], Checker: c.checks[fn]}
		}
	}
	facts.ExportSorted(c.pass, out)
}

func (c *checker) reportStores() {
	for _, s := range c.stores {
		if !c.statusField[s.field] || c.storeOK(s) {
			continue
		}
		if s.zero {
			if !c.recordedByWriteHeader(s.field) {
				c.pass.Reportf(s.at.Pos(),
					"statusrange: this literal leaves %s zero, and %s reaches WriteHeader; net/http panics on code 0 (set it)",
					s.field.Name(), s.field.Name())
			}
			continue
		}
		c.pass.Reportf(s.at.Pos(),
			"statusrange: a status that is neither constant nor range-checked is stored in %s, which reaches WriteHeader; net/http panics on a code outside 100-999 and a 2xx sends an error as success (clamp it before it is stored)",
			s.field.Name())
	}
}

func (c *checker) facts(fn *types.Func) statusFacts {
	if fn == nil {
		return statusFacts{}
	}
	fn = fn.Origin()
	if fn.Pkg() == c.pass.Pkg {
		return statusFacts{Safe: c.safe[fn], Sinks: c.sinks[fn], Checker: c.checks[fn]}
	}
	if f, ok := facts.HasFact[statusFacts](c.pass, fn); ok {
		return *f
	}
	return statusFacts{}
}

func intParams(pass *analysis.Pass, ft *ast.FuncType) map[types.Object]int {
	out := map[types.Object]int{}
	for obj, idx := range astx.ParamIndexes(pass, ft) {
		if astx.IsIntType(obj.Type()) {
			out[obj] = idx
		}
	}
	return out
}

func (c *checker) computeCheckers() {
	for fn, fd := range c.decls {
		sig := fn.Signature()
		if sig.Results().Len() != 1 || !astx.IsBoolType(sig.Results().At(0).Type()) {
			continue
		}
		for obj, i := range intParams(c.pass, fd.Type) {
			if c.provesWindow(fd.Body, keyOfObj(obj)) {
				c.checks[fn] = append(c.checks[fn], i)
			}
		}
		slices.Sort(c.checks[fn])
	}
}

func (c *checker) provesWindow(body *ast.BlockStmt, key string) bool {
	parents := dominance.Parents(body)
	ok := true
	ast.Inspect(body, func(n ast.Node) bool {
		ret, isRet := n.(*ast.ReturnStmt)
		if !isRet || !ok || len(ret.Results) != 1 {
			return !isRet
		}
		if !c.returnProvesWindow(ret, body, parents, key) {
			ok = false
		}
		return false
	})
	return ok
}

func (c *checker) returnProvesWindow(ret *ast.ReturnStmt, body *ast.BlockStmt, parents map[ast.Node]ast.Node, key string) bool {
	v := ast.Unparen(ret.Results[0])
	if id, ok := v.(*ast.Ident); ok && c.pass.TypesInfo.ObjectOf(id) != nil {
		if b, isConst := astx.BoolConst(c.pass, v); isConst && !b {
			return true
		}
		return c.rangeCheckedAt(ret, body, parents, key)
	}
	return c.condSides(v, key, true).both()
}

type store struct {
	field *types.Var
	rhs   ast.Expr
	at    ast.Node
	fd    *ast.FuncDecl
	zero  bool
}

func (c *checker) collectStores() {
	for _, f := range astx.ProdFiles(c.pass) {
		for _, d := range f.Decls {
			c.collectDeclStores(d)
		}
	}
}

func (c *checker) collectDeclStores(d ast.Decl) {
	switch decl := d.(type) {
	case *ast.FuncDecl:
		if decl.Body != nil {
			c.collectNodeStores(decl.Body, decl)
		}
	case *ast.GenDecl:
		for _, spec := range decl.Specs {
			if vs, ok := spec.(*ast.ValueSpec); ok {
				for _, v := range vs.Values {
					c.collectNodeStores(v, nil)
				}
			}
		}
	}
}

func (c *checker) collectNodeStores(root ast.Node, fd *ast.FuncDecl) {
	ast.Inspect(root, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.AssignStmt:
			c.collectAssignStores(x, fd)
		case *ast.CompositeLit:
			c.collectLitStores(x, fd)
		}
		return true
	})
}

func (c *checker) collectAssignStores(n *ast.AssignStmt, fd *ast.FuncDecl) {
	plain := len(n.Lhs) == len(n.Rhs) && (n.Tok == token.ASSIGN || n.Tok == token.DEFINE)
	for i, lhs := range n.Lhs {
		if v := astx.FieldOf(c.pass, lhs); v != nil && astx.IsIntType(v.Type()) {
			var rhs ast.Expr
			if plain {
				rhs = n.Rhs[i]
			}
			c.stores = append(c.stores, store{field: v, rhs: rhs, at: lhs, fd: fd})
		}
	}
}

func (c *checker) collectLitStores(lit *ast.CompositeLit, fd *ast.FuncDecl) {
	t := astx.DerefAll(c.pass.TypesInfo.TypeOf(lit))
	if t == nil {
		return
	}
	st, ok := t.Underlying().(*types.Struct)
	if !ok {
		return
	}
	fields := maps.Collect(astx.StructLitFields(c.pass, lit))
	positional := len(lit.Elts) > 0 && isPositional(lit)
	for i := range st.NumFields() {
		v := st.Field(i)
		if !astx.IsIntType(v.Type()) {
			continue
		}
		if val, ok := fields[v]; ok {
			c.stores = append(c.stores, store{field: v, rhs: val, at: val, fd: fd})
		} else if !positional {
			c.stores = append(c.stores, store{field: v, at: lit, fd: fd, zero: true})
		}
	}
}

func isPositional(lit *ast.CompositeLit) bool {
	for _, elt := range lit.Elts {
		if _, ok := elt.(*ast.KeyValueExpr); !ok {
			return true
		}
	}
	return false
}

func (c *checker) computeStatusFields() bool {
	changed := false
	for _, f := range astx.ProdFiles(c.pass) {
		for _, fn := range astx.AllFuncs(f) {
			if c.scanStatusFieldsInBody(astx.BodyOf(fn)) {
				changed = true
			}
		}
	}
	return changed
}

func (c *checker) scanStatusFieldsInBody(body *ast.BlockStmt) bool {
	changed := false
	parents := dominance.Parents(body)
	c.eachStatusCall(body, func(call *ast.CallExpr, arg ast.Expr) {
		v := astx.FieldOf(c.pass, arg)
		if v == nil || v.Pkg() != c.pass.Pkg || c.statusField[v] || c.storableOutside(v) {
			return
		}
		if !c.rangeCheckedNode(arg, body, parents, call) {
			c.statusField[v] = true
			changed = true
		}
	})
	return changed
}

func (c *checker) recordedByWriteHeader(v *types.Var) bool {
	for _, s := range c.stores {
		if s.field == v && s.rhs != nil && c.passThrough(s.fd, s.rhs) {
			return true
		}
	}
	return false
}

func (c *checker) storableOutside(v *types.Var) bool {
	if !v.Exported() {
		return false
	}
	if c.owners == nil {
		c.owners = buildFieldOwners(c.pass.Pkg)
	}
	owner := c.owners[v]
	return owner == nil || owner.Exported()
}

func buildFieldOwners(pkg *types.Package) map[*types.Var]*types.TypeName {
	owners := map[*types.Var]*types.TypeName{}
	scope := pkg.Scope()
	for _, name := range scope.Names() {
		tn, ok := scope.Lookup(name).(*types.TypeName)
		if !ok {
			continue
		}
		if st, ok := tn.Type().Underlying().(*types.Struct); ok {
			for i := range st.NumFields() {
				owners[st.Field(i)] = tn
			}
		}
	}
	return owners
}

func (c *checker) storeOK(s store) bool {
	if s.rhs == nil {
		return false
	}
	if s.fd == nil {
		return c.knownGood(s.rhs, nil, nil, s.at)
	}
	return c.passThrough(s.fd, s.rhs) || c.knownGood(s.rhs, s.fd.Body, s.fd, s.at) || c.sinkParam(s.fd, s.rhs)
}

func (c *checker) sinkParam(fd *ast.FuncDecl, e ast.Expr) bool {
	id, ok := ast.Unparen(e).(*ast.Ident)
	if !ok {
		return false
	}
	fn, ok := c.pass.TypesInfo.Defs[fd.Name].(*types.Func)
	if !ok {
		return false
	}
	idx, ok := intParams(c.pass, fd.Type)[c.pass.TypesInfo.Uses[id]]
	return ok && slices.Contains(c.sinks[fn], idx)
}

func (c *checker) computeSafe() bool {
	changed := false
	for fn, fd := range c.decls {
		if c.computeFuncSafe(fn, fd) {
			changed = true
		}
	}
	return changed
}

func (c *checker) computeFuncSafe(fn *types.Func, fd *ast.FuncDecl) bool {
	sig := fn.Signature()
	changed := false
	for i := range sig.Results().Len() {
		if slices.Contains(c.safe[fn], i) || !astx.IsIntType(sig.Results().At(i).Type()) {
			continue
		}
		if c.allReturnsGood(fd, sig.Results().Len(), i) {
			c.safe[fn] = append(c.safe[fn], i)
			slices.Sort(c.safe[fn])
			changed = true
		}
	}
	return changed
}

func (c *checker) allReturnsGood(fd *ast.FuncDecl, nRes, idx int) bool {
	all, any := true, false
	ast.Inspect(fd.Body, func(n ast.Node) bool {
		if _, ok := n.(*ast.FuncLit); ok {
			return false
		}
		ret, ok := n.(*ast.ReturnStmt)
		if !ok {
			return true
		}
		any = true
		if len(ret.Results) != nRes || !c.knownGood(ret.Results[idx], fd.Body, fd, ret) {
			all = false
		}
		return all
	})
	return any && all
}

func (c *checker) computeSinks() bool {
	changed := false
	for fn, fd := range c.decls {
		if c.computeDeclSinks(fn, fd) {
			changed = true
		}
	}
	for _, s := range c.stores {
		if c.recordStoreSink(s) {
			changed = true
		}
	}
	return changed
}

func (c *checker) computeDeclSinks(fn *types.Func, fd *ast.FuncDecl) bool {
	params := intParams(c.pass, fd.Type)
	if len(params) == 0 {
		return false
	}
	changed := false
	c.eachStatusCallDeep(fd.Body, func(call *ast.CallExpr, arg ast.Expr) {
		if c.recordSinkIfParam(fn, fd, params, arg, call) {
			changed = true
		}
	})
	return changed
}

func (c *checker) recordStoreSink(s store) bool {
	if !c.statusField[s.field] || s.rhs == nil || s.fd == nil {
		return false
	}
	fn, ok := c.pass.TypesInfo.Defs[s.fd.Name].(*types.Func)
	if !ok {
		return false
	}
	return c.recordSinkIfParam(fn, s.fd, intParams(c.pass, s.fd.Type), s.rhs, s.at)
}

func (c *checker) recordSinkIfParam(fn *types.Func, fd *ast.FuncDecl, params map[types.Object]int, expr ast.Expr, at ast.Node) bool {
	id, ok := ast.Unparen(expr).(*ast.Ident)
	if !ok {
		return false
	}
	idx, ok := params[c.pass.TypesInfo.Uses[id]]
	if !ok || slices.Contains(c.sinks[fn], idx) || c.passThrough(fd, expr) || c.knownGood(expr, fd.Body, fd, at) {
		return false
	}
	c.sinks[fn] = append(c.sinks[fn], idx)
	slices.Sort(c.sinks[fn])
	return true
}

func (c *checker) eachStatusCall(body *ast.BlockStmt, fn func(*ast.CallExpr, ast.Expr)) {
	ast.Inspect(body, func(n ast.Node) bool {
		if _, ok := n.(*ast.FuncLit); ok {
			return false
		}
		if call, ok := n.(*ast.CallExpr); ok {
			for _, arg := range c.statusArgs(call) {
				fn(call, arg)
			}
		}
		return true
	})
}

func (c *checker) eachStatusCallDeep(body *ast.BlockStmt, fn func(*ast.CallExpr, ast.Expr)) {
	ast.Inspect(body, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok {
			for _, arg := range c.statusArgs(call) {
				fn(call, arg)
			}
		}
		return true
	})
}

func (c *checker) statusArgs(call *ast.CallExpr) []ast.Expr {
	fun := ast.Unparen(call.Fun)
	if direct := c.directStatusArgs(call, fun); direct != nil {
		return direct
	}
	idx := c.sinkIndexes(fun)
	var out []ast.Expr
	for _, i := range idx {
		if i < len(call.Args) {
			out = append(out, call.Args[i])
		}
	}
	return out
}

func (c *checker) directStatusArgs(call *ast.CallExpr, fun ast.Expr) []ast.Expr {
	sel, ok := fun.(*ast.SelectorExpr)
	if !ok {
		return nil
	}
	if sel.Sel.Name == "WriteHeader" && len(call.Args) == 1 {
		if _, isMethod := c.pass.TypesInfo.Selections[sel]; isMethod && rwcall.IsWriter(c.pass.TypesInfo.TypeOf(sel.X)) {
			return call.Args
		}
	}
	if astx.QualifiedFunc(c.pass, sel) == "net/http.Error" && len(call.Args) == 3 {
		return call.Args[2:]
	}
	return nil
}

func (c *checker) sinkIndexes(fun ast.Expr) []int {
	if id, ok := fun.(*ast.Ident); ok {
		if idx := c.litSinks[c.pass.TypesInfo.Uses[id]]; idx != nil {
			return idx
		}
	}
	if f := astx.Callee(c.pass, fun); f != nil {
		return c.facts(f).Sinks
	}
	return nil
}

func (c *checker) passThrough(fn ast.Node, arg ast.Expr) bool {
	fd, ok := fn.(*ast.FuncDecl)
	if !ok || fd == nil || fd.Recv == nil || fd.Name.Name != "WriteHeader" {
		return false
	}
	id, ok := ast.Unparen(arg).(*ast.Ident)
	if !ok {
		return false
	}
	_, isParam := intParams(c.pass, fd.Type)[c.pass.TypesInfo.Uses[id]]
	return isParam
}

func (c *checker) scanTree(f *ast.File) {
	for _, d := range f.Decls {
		switch decl := d.(type) {
		case *ast.FuncDecl:
			c.walkFunc(decl, map[types.Object]bool{})
		case *ast.GenDecl:
			c.walkGenDeclLits(decl)
		}
	}
}

func (c *checker) walkGenDeclLits(decl *ast.GenDecl) {
	for _, spec := range decl.Specs {
		vs, ok := spec.(*ast.ValueSpec)
		if !ok {
			continue
		}
		for _, v := range vs.Values {
			if lit, ok := ast.Unparen(v).(*ast.FuncLit); ok {
				c.walkFunc(lit, map[types.Object]bool{})
			}
		}
	}
}

func (c *checker) walkFunc(fn ast.Node, outer map[types.Object]bool) {
	body := astx.BodyOf(fn)
	if body == nil {
		return
	}
	inner := c.sinkParamSet(fn, outer)
	c.eachStatusCall(body, func(call *ast.CallExpr, arg ast.Expr) {
		if c.passThrough(fn, arg) || c.knownGood(arg, body, fn, call) {
			return
		}
		if id, ok := ast.Unparen(arg).(*ast.Ident); ok && inner[c.pass.TypesInfo.Uses[id]] {
			return
		}
		c.pass.Reportf(arg.Pos(),
			"statusrange: a status that is neither constant nor range-checked reaches %s; net/http panics on a code outside 100-999 and a 2xx sends an error as success (clamp it first: if c < 400 || c > 599 { c = http.StatusInternalServerError })",
			c.label(call))
	})
	ast.Inspect(body, func(n ast.Node) bool {
		if lit, ok := n.(*ast.FuncLit); ok {
			c.walkFunc(lit, inner)
			return false
		}
		return true
	})
}

func (c *checker) sinkParamSet(fn ast.Node, outer map[types.Object]bool) map[types.Object]bool {
	inner := make(map[types.Object]bool, len(outer))
	for o := range outer {
		inner[o] = true
	}
	ft, sinkIdx := c.funcTypeAndSinks(fn)
	for obj, i := range intParams(c.pass, ft) {
		if slices.Contains(sinkIdx, i) {
			inner[obj] = true
		}
	}
	return inner
}

func (c *checker) funcTypeAndSinks(fn ast.Node) (*ast.FuncType, []int) {
	switch f := fn.(type) {
	case *ast.FuncDecl:
		if fnObj, ok := c.pass.TypesInfo.Defs[f.Name].(*types.Func); ok {
			return f.Type, c.sinks[fnObj]
		}
		return f.Type, nil
	case *ast.FuncLit:
		return f.Type, c.litOf[f]
	}
	return nil, nil
}

func (c *checker) bindLiterals(f *ast.File) {
	ast.Inspect(f, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.AssignStmt:
			if len(x.Lhs) == 1 && len(x.Rhs) == 1 {
				if id, ok := x.Lhs[0].(*ast.Ident); ok {
					c.bindOneLiteral(id, x.Rhs[0])
				}
			}
		case *ast.ValueSpec:
			if len(x.Names) == 1 && len(x.Values) == 1 {
				c.bindOneLiteral(x.Names[0], x.Values[0])
			}
		}
		return true
	})
}

func (c *checker) bindOneLiteral(id *ast.Ident, rhs ast.Expr) {
	lit, ok := ast.Unparen(rhs).(*ast.FuncLit)
	if !ok {
		return
	}
	obj := c.pass.TypesInfo.ObjectOf(id)
	if obj == nil {
		return
	}
	params := intParams(c.pass, lit.Type)
	var idx []int
	c.eachStatusCall(lit.Body, func(call *ast.CallExpr, arg ast.Expr) {
		if pid, ok := ast.Unparen(arg).(*ast.Ident); ok {
			if i, ok := params[c.pass.TypesInfo.Uses[pid]]; ok && !slices.Contains(idx, i) && !c.knownGood(arg, lit.Body, lit, call) {
				idx = append(idx, i)
			}
		}
	})
	if len(idx) > 0 {
		c.litSinks[obj] = idx
		c.litOf[lit] = idx
	}
}

func (c *checker) label(call *ast.CallExpr) string {
	fun := ast.Unparen(call.Fun)
	if sel, ok := fun.(*ast.SelectorExpr); ok {
		if sel.Sel.Name == "WriteHeader" {
			return "WriteHeader"
		}
		if astx.QualifiedFunc(c.pass, sel) == "net/http.Error" {
			return "http.Error"
		}
	}
	return "a status sink (" + astx.CalleeName(fun) + ")"
}

func (c *checker) knownGood(e ast.Expr, body *ast.BlockStmt, fn ast.Node, at ast.Node) bool {
	return c.knownGoodDepth(e, body, fn, at, 0)
}

func (c *checker) knownGoodDepth(e ast.Expr, body *ast.BlockStmt, fn ast.Node, at ast.Node, depth int) bool {
	e = astx.UnwrapConversion(c.pass, e)
	if tv, ok := c.pass.TypesInfo.Types[e]; ok && tv.Value != nil {
		return true
	}
	if depth > 4 || c.directKnownGood(e) {
		return depth <= 4
	}
	if body != nil && c.rangeCheckedNode(e, body, dominance.Parents(body), at) {
		return true
	}
	return c.localKnownGood(e, body, fn, at, depth)
}

func (c *checker) directKnownGood(e ast.Expr) bool {
	switch x := e.(type) {
	case *ast.CallExpr:
		f := astx.Callee(c.pass, x.Fun)
		return f != nil && slices.Contains(c.facts(f).Safe, 0)
	case *ast.SelectorExpr:
		if receivedStatus(c.pass, x) {
			return true
		}
		v := astx.FieldOf(c.pass, x)
		return v != nil && c.statusField[v]
	}
	return false
}

func (c *checker) localKnownGood(e ast.Expr, body *ast.BlockStmt, fn ast.Node, at ast.Node, depth int) bool {
	id, ok := e.(*ast.Ident)
	if !ok || body == nil {
		return false
	}
	v, ok := c.pass.TypesInfo.Uses[id].(*types.Var)
	if !ok || v.Parent() == nil || v.Parent() == c.pass.Pkg.Scope() || isParam(c.pass, fn, v) {
		return false
	}
	defs := localflow.Defs(c.pass, body)
	if defs.AddrTaken(v) || defs.Count(v) != len(defs.All(v)) {
		return false
	}
	ds := defs.All(v)
	if len(ds) == 0 {
		return false
	}
	parents := dominance.Parents(body)
	for _, d := range ds {
		if !c.defKnownGood(d, id, body, parents, fn, at, depth) {
			return false
		}
	}
	return true
}

func (c *checker) defKnownGood(d localflow.Def, id *ast.Ident, body *ast.BlockStmt, parents map[ast.Node]ast.Node, fn ast.Node, at ast.Node, depth int) bool {
	if d.Tok != token.ASSIGN && d.Tok != token.DEFINE && d.Tok != token.VAR {
		return false
	}
	if d.Tuple {
		call, ok := ast.Unparen(d.Expr).(*ast.CallExpr)
		if !ok {
			return false
		}
		f := astx.Callee(c.pass, call.Fun)
		return f != nil && slices.Contains(c.facts(f).Safe, d.Index)
	}
	if d.Expr == nil {
		return false
	}
	if c.knownGoodDepth(d.Expr, body, fn, d.Expr, depth+1) {
		return true
	}
	encl := enclosingBlock(d.Stmt, parents)
	return encl != nil && c.blockClampsBefore(encl, at.Pos(), pathKey(c.pass, id))
}

func (c *checker) blockClampsBefore(encl ast.Node, pos token.Pos, key string) bool {
	var stmts []ast.Stmt
	switch b := encl.(type) {
	case *ast.BlockStmt:
		stmts = b.List
	case *ast.CaseClause:
		stmts = b.Body
	}
	for _, st := range stmts {
		if st.End() > pos {
			break
		}
		if iff := dominance.IfStmtOf(st); iff != nil && c.condSides(iff.Cond, key, false).both() &&
			(dominance.Diverges(iff.Body) || c.clampAssigns(iff.Body, key)) {
			return true
		}
	}
	return false
}

func enclosingBlock(n ast.Node, parents map[ast.Node]ast.Node) ast.Node {
	for cur := n; cur != nil; cur = parents[cur] {
		switch cur.(type) {
		case *ast.BlockStmt, *ast.CaseClause:
			return cur
		}
	}
	return nil
}

func receivedStatus(pass *analysis.Pass, x *ast.SelectorExpr) bool {
	t := pass.TypesInfo.TypeOf(x.X)
	return (x.Sel.Name == "StatusCode" && astx.IsNamedDeref(t, "net/http", "Response")) ||
		(x.Sel.Name == "Code" && astx.IsNamedDeref(t, "net/http/httptest", "ResponseRecorder"))
}

func isParam(pass *analysis.Pass, fn ast.Node, v *types.Var) bool {
	switch f := fn.(type) {
	case *ast.FuncDecl:
		return astx.ParamObjects(pass, f.Type)[v]
	case *ast.FuncLit:
		return astx.ParamObjects(pass, f.Type)[v]
	}
	return false
}

func (c *checker) rangeCheckedNode(e ast.Expr, body *ast.BlockStmt, parents map[ast.Node]ast.Node, at ast.Node) bool {
	if body == nil || at == nil {
		return false
	}
	key := pathKey(c.pass, e)
	if key == "" {
		return false
	}
	return c.rangeCheckedAt(at, body, parents, key)
}

func (c *checker) rangeCheckedAt(at ast.Node, body ast.Node, parents map[ast.Node]ast.Node, key string) bool {
	if at == nil || body == nil || at.Pos() < body.Pos() || at.End() > body.End() {
		return false
	}
	for _, cond := range dominance.DominatingConds(at, parents, body) {
		if c.condSides(cond.Expr, key, cond.WantTrue).both() {
			return true
		}
	}
	return c.prefixClampChecks(at, body, parents, key) || c.enclosingExtraChecks(at, body, parents, key)
}

func (c *checker) prefixClampChecks(at ast.Node, body ast.Node, parents map[ast.Node]ast.Node, key string) bool {
	for _, list := range dominance.Prefix(at, parents, body) {
		for _, st := range list {
			iff := dominance.IfStmtOf(st)
			if iff != nil && c.condSides(iff.Cond, key, false).both() && c.clampAssigns(iff.Body, key) {
				return true
			}
		}
	}
	return false
}

func (c *checker) enclosingExtraChecks(at ast.Node, body ast.Node, parents map[ast.Node]ast.Node, key string) bool {
	for cur := at; cur != nil; cur = parents[cur] {
		p := parents[cur]
		if p == nil || p == body {
			return false
		}
		if fs, ok := p.(*ast.ForStmt); ok && fs.Cond != nil && c.condSides(fs.Cond, key, true).both() {
			return true
		}
		if cc, ok := p.(*ast.CaseClause); ok && len(cc.List) > 0 && c.allCaseListInRange(cc.List, key) {
			return true
		}
	}
	return false
}

func (c *checker) allCaseListInRange(list []ast.Expr, key string) bool {
	for _, x := range list {
		if !c.condSides(x, key, true).both() {
			return false
		}
	}
	return true
}

func (c *checker) clampAssigns(body *ast.BlockStmt, key string) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		as, ok := n.(*ast.AssignStmt)
		if found || !ok {
			return !found
		}
		for i, l := range as.Lhs {
			if i < len(as.Rhs) && pathKey(c.pass, l) == key {
				if cv, ok := astx.IntConst(c.pass, as.Rhs[i]); ok && cv >= 100 && cv <= 999 {
					found = true
				}
			}
		}
		return !found
	})
	return found
}

type sides struct{ lower, upper bool }

func (s sides) both() bool { return s.lower && s.upper }

func (c *checker) condSides(cond ast.Expr, key string, holds bool) sides {
	switch x := ast.Unparen(cond).(type) {
	case *ast.UnaryExpr:
		if x.Op == token.NOT {
			return c.condSides(x.X, key, !holds)
		}
	case *ast.BinaryExpr:
		if x.Op == token.LAND || x.Op == token.LOR {
			return c.logicalSides(x, key, holds)
		}
		return c.comparisonSides(x, key, holds)
	case *ast.CallExpr:
		if holds && c.isCheckerCall(x, key) {
			return sides{true, true}
		}
	}
	return sides{}
}

func (c *checker) logicalSides(be *ast.BinaryExpr, key string, holds bool) sides {
	a, b := c.condSides(be.X, key, holds), c.condSides(be.Y, key, holds)
	if (be.Op == token.LAND && holds) || (be.Op == token.LOR && !holds) {
		return sides{a.lower || b.lower, a.upper || b.upper}
	}
	if a.both() {
		return a
	}
	if b.both() {
		return b
	}
	return sides{}
}

func (c *checker) isCheckerCall(call *ast.CallExpr, key string) bool {
	f := astx.Callee(c.pass, call.Fun)
	if f == nil {
		return false
	}
	for _, i := range c.facts(f).Checker {
		if i < len(call.Args) && pathKey(c.pass, call.Args[i]) == key {
			return true
		}
	}
	return false
}

func (c *checker) comparisonSides(be *ast.BinaryExpr, key string, holds bool) sides {
	left, right, op, ok := condguard.Compare(be, holds)
	if !ok {
		return sides{}
	}
	var other ast.Expr
	switch {
	case pathKey(c.pass, left) == key:
		other = right
	case pathKey(c.pass, right) == key:
		other = left
		op = astx.FlipComparison(op)
	default:
		return sides{}
	}
	cv, ok := astx.IntConst(c.pass, other)
	if !ok {
		return sides{}
	}
	return boundSides(op, cv)
}

func boundSides(op token.Token, cv int64) sides {
	switch op {
	case token.GTR:
		return sides{lower: cv >= 99}
	case token.GEQ:
		return sides{lower: cv >= 100}
	case token.LSS:
		return sides{upper: cv <= 1000}
	case token.LEQ:
		return sides{upper: cv <= 999}
	case token.EQL:
		in := cv >= 100 && cv <= 999
		return sides{in, in}
	}
	return sides{}
}

func keyOfObj(obj types.Object) string { return fmt.Sprintf("%d", obj.Pos()) }

func pathKey(pass *analysis.Pass, e ast.Expr) string {
	switch x := astx.UnwrapConversion(pass, e).(type) {
	case *ast.Ident:
		if obj := pass.TypesInfo.ObjectOf(x); obj != nil {
			return keyOfObj(obj)
		}
	case *ast.SelectorExpr:
		if base := pathKey(pass, x.X); base != "" {
			if obj := pass.TypesInfo.ObjectOf(x.Sel); obj != nil {
				return base + "." + keyOfObj(obj)
			}
		}
	}
	return ""
}
