// Package textbind reports request text (form, path, query, header and
// cookie values, and what is derived from them, through calls, fields,
// callbacks and builders) bound into a SQL text parameter with no check
// that Postgres can store it. A NUL byte or invalid UTF-8 is Postgres's
// SQLSTATE 22021, a 500 where SQLite answers 200. Refuse the value before
// it binds with a 400 (textsafe.Storable), or narrow it to the bytes the
// field may hold.
package textbind

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/allow"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/astx"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/callgraph"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/condguard"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/dominance"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/facts"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/httpshape"
)

var Analyzer = &analysis.Analyzer{
	Name:      "textbind",
	Doc:       "report request text bound into a SQL parameter with no utf8/NUL check: Postgres refuses it with 22021 (a 500) where SQLite answers 200",
	Run:       run,
	FactTypes: []analysis.Fact{(*summary)(nil), (*fieldFact)(nil)},
}

type fieldFact struct{}

func (*fieldFact) AFact()         {}
func (*fieldFact) String() string { return "request text" }

type paramField struct {
	mask  uint64
	field *types.Var
}

type summary struct {
	Sink, Return, Check uint64
	Source              bool
	RetFields           []string
}

func (*summary) AFact() {}

func (s *summary) String() string {
	return fmt.Sprintf("textbind(sink=%b return=%b check=%b source=%v retfields=%v)", s.Sink, s.Return, s.Check, s.Source, s.RetFields)
}

func (s summary) empty() bool {
	return s.Sink == 0 && s.Return == 0 && s.Check == 0 && !s.Source && len(s.RetFields) == 0
}

func (s summary) same(o summary) bool {
	return s.Sink == o.Sink && s.Return == o.Return && s.Check == o.Check && s.Source == o.Source &&
		slices.Equal(s.RetFields, o.RetFields)
}

func (s *summary) merge(u summary) {
	s.Sink |= u.Sink
	s.Return |= u.Return
	s.Source = s.Source || u.Source
	for _, name := range u.RetFields {
		if !slices.Contains(s.RetFields, name) {
			s.RetFields = append(s.RetFields, name)
		}
	}
}

type taint struct {
	src    bool
	params uint64
}

func (t taint) or(u taint) taint  { return taint{t.src || u.src, t.params | u.params} }
func (t taint) clean() bool       { return !t.src && t.params == 0 }
func bit(i int) uint64            { return 1 << uint(i&63) }
func has(mask uint64, i int) bool { return mask&bit(i) != 0 }

func paramIdx(sig *types.Signature, i int) int {
	if sig.Variadic() && i >= sig.Params().Len()-1 {
		return sig.Params().Len() - 1
	}
	return i
}

const msg = "request text reaches a SQL bind%s with no storable-text check: invalid UTF-8 or a NUL byte is Postgres's 22021 (a 500 where SQLite answers 200); refuse it first with a 400 using textsafe.Storable"

type checker struct {
	pass    *analysis.Pass
	local   map[*types.Func]*summary
	decls   map[*types.Func]*ast.FuncDecl
	allowed func(token.Pos) bool
	ifaces  map[*types.Func][]*types.Func

	fields      map[*types.Var]bool
	paramFields map[*types.Func][]paramField
	grew        bool
	flows       bool

	fills   map[*types.Var][]fillSite
	lits    []*ast.FuncLit
	litSums map[*ast.FuncLit]*summary
}

type fillSite struct {
	fn  *types.Func
	lit *ast.FuncLit
}

func (c *checker) markField(field *types.Var) {
	field = field.Origin()
	if field.Pkg() == nil || c.fields[field] {
		return
	}
	c.fields[field] = true
	c.grew = true
}

func (c *checker) addParamField(fn *types.Func, mask uint64, field *types.Var) {
	field = field.Origin()
	for i, pf := range c.paramFields[fn] {
		if pf.field == field {
			if pf.mask|mask != pf.mask {
				c.paramFields[fn][i].mask |= mask
				c.grew = true
			}
			return
		}
	}
	c.paramFields[fn] = append(c.paramFields[fn], paramField{mask, field})
	c.grew = true
}

func (c *checker) fieldHolds(field *types.Var) bool {
	field = field.Origin()
	if c.fields[field] || field.Pkg() == c.pass.Pkg {
		return c.fields[field]
	}
	if field.Pkg() == nil {
		return false
	}
	return c.pass.ImportObjectFact(field, new(fieldFact))
}

func (c *checker) scanFills() {
	for _, f := range astx.ProdFiles(c.pass) {
		ast.Inspect(f, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.AssignStmt:
				c.scanAssignFills(x)
			case *ast.CompositeLit:
				c.scanLitFills(x)
			}
			return true
		})
	}
}

func (c *checker) scanAssignFills(x *ast.AssignStmt) {
	if len(x.Lhs) != len(x.Rhs) {
		return
	}
	for i, l := range x.Lhs {
		if fv := c.fillField(l); fv != nil {
			c.recordFill(fv, x.Rhs[i])
		}
	}
}

func (c *checker) scanLitFills(x *ast.CompositeLit) {
	for fv, val := range astx.StructLitFields(c.pass, x) {
		if isFuncField(fv) {
			c.recordFill(fv.Origin(), val)
		}
	}
}

func (c *checker) fillField(l ast.Expr) *types.Var {
	sx, ok := ast.Unparen(l).(*ast.SelectorExpr)
	if !ok {
		return nil
	}
	fv := astx.FieldOf(c.pass, sx)
	if fv == nil || !isFuncField(fv) {
		return nil
	}
	return fv.Origin()
}

func isFuncField(fv *types.Var) bool {
	_, ok := fv.Type().Underlying().(*types.Signature)
	return ok
}

func (c *checker) recordFill(fv *types.Var, rhs ast.Expr) {
	switch v := ast.Unparen(rhs).(type) {
	case *ast.FuncLit:
		c.fills[fv] = append(c.fills[fv], fillSite{lit: v})
		if !slices.Contains(c.lits, v) {
			c.lits = append(c.lits, v)
		}
	default:
		if fn := astx.Callee(c.pass, v); fn != nil {
			c.fills[fv] = append(c.fills[fv], fillSite{fn: fn.Origin()})
		}
	}
}

func run(pass *analysis.Pass) (any, error) {
	c := &checker{
		pass:        pass,
		local:       map[*types.Func]*summary{},
		decls:       map[*types.Func]*ast.FuncDecl{},
		allowed:     allow.Allowed(pass, "textbind"),
		ifaces:      map[*types.Func][]*types.Func{},
		fields:      map[*types.Var]bool{},
		paramFields: map[*types.Func][]paramField{},
		fills:       map[*types.Var][]fillSite{},
		litSums:     map[*ast.FuncLit]*summary{},
	}
	var order []*types.Func
	astx.EachTopFunc(pass, func(fd *ast.FuncDecl, fn *types.Func) {
		c.decls[fn] = fd
		c.local[fn] = &summary{}
		order = append(order, fn)
	})
	c.scanFills()
	c.runFixpoints(order)

	report := func(pos token.Pos, via string) { pass.Reportf(pos, msg, via) }
	for _, fn := range order {
		c.summarize(fn, c.decls[fn], report)
	}
	c.exportFacts(order)
	return nil, nil
}

func (c *checker) runFixpoints(order []*types.Func) {
	for _, flows := range []bool{false, true} {
		c.flows = flows
		facts.Fixpoint(32, func() bool {
			return c.fixpointRound(order, flows)
		})
	}
}

func (c *checker) fixpointRound(order []*types.Func, flows bool) bool {
	c.grew = false
	changed := false
	for _, fn := range order {
		if mergeSummary(c.local[fn], c.summarize(fn, c.decls[fn], nil), flows) {
			changed = true
		}
	}
	for _, lit := range c.lits {
		if _, ok := c.litSums[lit]; !ok {
			c.litSums[lit] = &summary{}
		}
		if mergeSummary(c.litSums[lit], c.summarizeLit(lit, nil), flows) {
			changed = true
		}
	}
	return changed || c.grew
}

func mergeSummary(old *summary, s summary, flows bool) bool {
	merged := *old
	if flows {
		merged.merge(s)
		merged.Check &^= merged.Sink
	} else {
		merged.Check |= s.Check
	}
	if merged.same(*old) {
		return false
	}
	*old = merged
	return true
}

func (c *checker) exportFacts(order []*types.Func) {
	if astx.IsStdlib(c.pass) {
		return
	}
	for _, fn := range order {
		if s := c.local[fn]; !s.empty() {
			cp := *s
			c.pass.ExportObjectFact(fn, &cp)
		}
	}
	fieldFacts := map[*types.Var]*fieldFact{}
	for field := range c.fields {
		if field.Pkg() == c.pass.Pkg {
			fieldFacts[field] = &fieldFact{}
		}
	}
	facts.ExportSorted(c.pass, fieldFacts)
}

type fnState struct {
	c       *checker
	fn      *types.Func
	fd      *ast.FuncDecl
	recv    types.Object
	params  map[*types.Var]int
	results map[*types.Var]bool
	parents map[ast.Node]ast.Node
	defs    map[types.Object][]def
	resets  map[*types.Var][]ast.Node
	memo    map[ast.Node]taint
	busy    map[ast.Node]bool
	report  func(token.Pos, string)
	out     summary
}

type def struct {
	pos     token.Pos
	at      ast.Node
	rhs     ast.Expr
	rangeOf ast.Expr
}

func (c *checker) summarize(fn *types.Func, fd *ast.FuncDecl, report func(token.Pos, string)) summary {
	sig := fn.Type().(*types.Signature)
	st := c.newState(sig, fd.Body, report)
	st.fn = fn
	st.fd = fd
	if fd.Recv != nil && len(fd.Recv.List) > 0 && len(fd.Recv.List[0].Names) > 0 {
		st.recv = c.pass.TypesInfo.ObjectOf(fd.Recv.List[0].Names[0])
	}
	return st.runBody(fd.Body)
}

func (c *checker) summarizeLit(lit *ast.FuncLit, report func(token.Pos, string)) summary {
	sig, _ := c.pass.TypesInfo.Types[lit].Type.Underlying().(*types.Signature)
	if sig == nil {
		return summary{}
	}
	st := c.newState(sig, lit.Body, report)
	st.fd = &ast.FuncDecl{Type: lit.Type, Body: lit.Body}
	for obj, idx := range astx.ParamIndexes(c.pass, lit.Type) {
		if v, ok := obj.(*types.Var); ok {
			st.params[v] = idx
		}
	}
	return st.runBody(lit.Body)
}

func (st *fnState) runBody(body *ast.BlockStmt) summary {
	st.collectDefs()
	ast.Inspect(body, func(n ast.Node) bool {
		st.walk(n)
		return true
	})
	return st.finish()
}

func (st *fnState) walk(n ast.Node) {
	switch x := n.(type) {
	case *ast.CallExpr:
		st.callSinks(x)
		st.callFields(x)
	case *ast.CompositeLit:
		st.literalSink(x)
		st.literalFields(x)
	case *ast.AssignStmt:
		st.assignFields(x)
	case *ast.ReturnStmt:
		if !st.enclosingLit(x) {
			st.returnTaint(x)
		}
	}
}

func (st *fnState) finish() summary {
	for v, i := range st.params {
		if stringish(v.Type()) && st.bodyChecks(v) && !has(st.out.Sink, i) {
			st.out.Check |= bit(i)
		}
	}
	return st.out
}

func (c *checker) newState(sig *types.Signature, body ast.Node, report func(token.Pos, string)) *fnState {
	st := &fnState{
		c:       c,
		params:  map[*types.Var]int{},
		results: map[*types.Var]bool{},
		parents: dominance.Parents(body),
		defs:    map[types.Object][]def{},
		resets:  map[*types.Var][]ast.Node{},
		memo:    map[ast.Node]taint{},
		busy:    map[ast.Node]bool{},
		report:  report,
	}
	for i := range sig.Params().Len() {
		st.params[sig.Params().At(i)] = i
	}
	for i := range sig.Results().Len() {
		st.results[sig.Results().At(i)] = true
	}
	return st
}

func (st *fnState) enclosingLit(n ast.Node) bool {
	for p := st.parents[n]; p != nil; p = st.parents[p] {
		if _, ok := p.(*ast.FuncLit); ok {
			return true
		}
	}
	return false
}

func (st *fnState) returnTaint(ret *ast.ReturnStmt) {
	var t taint
	if len(ret.Results) == 0 {
		for v := range st.results {
			if stringish(v.Type()) {
				t = t.or(st.identTaint(v, ret))
			}
		}
	}
	for _, r := range ret.Results {
		if tv, ok := st.c.pass.TypesInfo.Types[r]; ok && stringish(tv.Type) {
			t = t.or(st.exprTaint(r))
			st.recordRetField(r)
		}
	}
	st.out.Return |= t.params
	if t.src {
		st.out.Source = true
	}
}

func (st *fnState) recordRetField(r ast.Expr) {
	if st.recv == nil {
		return
	}
	sel, ok := ast.Unparen(r).(*ast.SelectorExpr)
	if !ok {
		return
	}
	id, ok := ast.Unparen(sel.X).(*ast.Ident)
	if !ok || st.c.pass.TypesInfo.ObjectOf(id) != st.recv {
		return
	}
	if fv := astx.FieldOf(st.c.pass, sel); fv != nil && stringish(fv.Type()) {
		if !slices.Contains(st.out.RetFields, fv.Name()) {
			st.out.RetFields = append(st.out.RetFields, fv.Name())
		}
	}
}

func (st *fnState) sink(e ast.Expr, via string) {
	t := st.exprTaint(e)
	if t.clean() || st.c.allowed(e.Pos()) {
		return
	}
	st.out.Sink |= t.params
	if t.src && st.report != nil {
		st.report(e.Pos(), via)
	}
}

var (
	execNames  = map[string]bool{"Exec": true, "ExecContext": true, "Query": true, "QueryContext": true, "QueryRow": true, "QueryRowContext": true}
	whereNames = map[string]bool{"Where": true, "OrWhere": true, "Having": true}
)

func (st *fnState) callSinks(call *ast.CallExpr) {
	sig, _ := st.c.pass.TypesInfo.TypeOf(call.Fun).(*types.Signature)
	if sig == nil {
		return
	}
	if sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr); ok && st.directSQLSink(call, sel, sig) {
		return
	}
	for _, callee := range st.c.callees(call) {
		st.calleeSinks(call, callee)
	}
}

func (st *fnState) directSQLSink(call *ast.CallExpr, sel *ast.SelectorExpr, sig *types.Signature) bool {
	name := sel.Sel.Name
	switch {
	case execNames[name] && sig.Variadic() && queryThenArgs(sig):
		st.sinkAll(call.Args[sig.Params().Len()-1:])
		return true
	case whereNames[name] && sig.Variadic() && sig.Params().Len() == 2 && astx.IsString(sig.Params().At(0).Type()):
		st.sinkAll(call.Args[1:])
		return true
	case name == "Set" && inQueryPkg(st.c.pass, sel) && len(call.Args) == 2:
		st.sink(call.Args[1], "")
		return true
	case name == "Values" && inQueryPkg(st.c.pass, sel):
		st.sinkAll(call.Args)
		return true
	}
	return false
}

func (st *fnState) sinkAll(args []ast.Expr) {
	for _, a := range args {
		st.sink(a, "")
	}
}

func (st *fnState) calleeSinks(call *ast.CallExpr, callee *types.Func) {
	s := st.c.summaryOf(callee)
	if s == nil || s.Sink == 0 {
		return
	}
	csig := callee.Type().(*types.Signature)
	for i, a := range call.Args {
		if pi := paramIdx(csig, i); has(s.Sink, pi) {
			st.sink(a, " through "+calleeLabel(callee, csig, pi))
		}
	}
}

func calleeLabel(fn *types.Func, sig *types.Signature, i int) string {
	name := fn.Name()
	if recv := sig.Recv(); recv != nil {
		if n, ok := types.Unalias(astx.Deref(recv.Type())).(*types.Named); ok {
			name = n.Obj().Name() + "." + name
		}
	} else if fn.Pkg() != nil {
		name = fn.Pkg().Name() + "." + name
	}
	if i < sig.Params().Len() {
		return name + " (param " + sig.Params().At(i).Name() + ")"
	}
	return name
}

func queryThenArgs(sig *types.Signature) bool {
	n := sig.Params().Len()
	if n < 2 || !astx.IsString(sig.Params().At(n-2).Type()) {
		return false
	}
	sl, ok := sig.Params().At(n - 1).Type().(*types.Slice)
	return ok && astx.IsEmptyInterface(sl.Elem())
}

func inQueryPkg(pass *analysis.Pass, sel *ast.SelectorExpr) bool {
	s := pass.TypesInfo.Selections[sel]
	if s == nil || s.Obj().Pkg() == nil {
		return false
	}
	p := s.Obj().Pkg().Path()
	return p == "github.com/DonaldMurillo/gofastr/core/query" || strings.HasSuffix(p, "/core/query")
}

func (st *fnState) literalSink(lit *ast.CompositeLit) {
	t := st.c.pass.TypesInfo.TypeOf(lit)
	if t == nil {
		return
	}
	s, ok := t.Underlying().(*types.Struct)
	if !ok || !sqlArgsStruct(s) {
		return
	}
	for fv, val := range astx.StructLitFields(st.c.pass, lit) {
		if fv.Name() == "Args" {
			st.sink(val, "")
		}
	}
}

func sqlArgsStruct(s *types.Struct) bool {
	var sqlField, argsField bool
	for i := range s.NumFields() {
		f := s.Field(i)
		switch f.Name() {
		case "SQL":
			sqlField = astx.IsString(f.Type())
		case "Args":
			sl, ok := f.Type().(*types.Slice)
			argsField = ok && astx.IsEmptyInterface(sl.Elem())
		}
	}
	return sqlField && argsField
}

func (c *checker) callees(call *ast.CallExpr) []*types.Func {
	fn := astx.Callee(c.pass, call.Fun)
	if fn == nil {
		return nil
	}
	fn = fn.Origin()
	sig := fn.Type().(*types.Signature)
	if recv := sig.Recv(); recv != nil {
		if iface, ok := recv.Type().Underlying().(*types.Interface); ok {
			return c.implementations(fn, iface)
		}
	}
	return []*types.Func{fn}
}

func (c *checker) implementations(m *types.Func, iface *types.Interface) []*types.Func {
	if impls, ok := c.ifaces[m]; ok {
		return impls
	}
	var out []*types.Func
	for _, t := range callgraph.InterfaceImpls(c.pass, iface) {
		obj, _, _ := types.LookupFieldOrMethod(t, true, c.pass.Pkg, m.Name())
		if fn, ok := obj.(*types.Func); ok {
			out = append(out, fn)
		}
	}
	c.ifaces[m] = out
	return out
}

func (c *checker) summaryOf(fn *types.Func) *summary {
	if s, ok := c.local[fn]; ok {
		return s
	}
	if fn.Pkg() == nil || fn.Pkg() == c.pass.Pkg {
		return nil
	}
	var s summary
	if c.pass.ImportObjectFact(fn, &s) {
		return &s
	}
	return nil
}

func (st *fnState) collectDefs() {
	ast.Inspect(st.fd.Body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.AssignStmt:
			st.recordAssignDefs(x)
		case *ast.ValueSpec:
			st.recordSpecDefs(x)
		case *ast.RangeStmt:
			st.recordRangeDefs(x)
		case *ast.CallExpr:
			st.recordBuilderCall(x)
		}
		return true
	})
}

func (st *fnState) addDef(lhs ast.Expr, d def) {
	info := st.c.pass.TypesInfo
	var id *ast.Ident
	switch l := ast.Unparen(lhs).(type) {
	case *ast.Ident:
		id = l
	case *ast.IndexExpr:
		id, _ = ast.Unparen(l.X).(*ast.Ident)
	}
	if id != nil {
		if obj := info.ObjectOf(id); obj != nil {
			st.defs[obj] = append(st.defs[obj], d)
		}
	}
}

func (st *fnState) recordAssignDefs(x *ast.AssignStmt) {
	for i, l := range x.Lhs {
		rhs := rhsAt(x.Rhs, i, len(x.Lhs))
		if rhs == nil {
			continue
		}
		if x.Tok != token.ASSIGN && x.Tok != token.DEFINE {
			rhs = &ast.BinaryExpr{X: l, Op: token.ADD, Y: rhs, OpPos: x.TokPos}
		}
		st.addDef(l, def{pos: x.Pos(), at: x, rhs: rhs})
	}
}

func (st *fnState) recordSpecDefs(x *ast.ValueSpec) {
	for i, name := range x.Names {
		if rhs := rhsAt(x.Values, i, len(x.Names)); rhs != nil {
			st.addDef(name, def{pos: x.Pos(), at: x, rhs: rhs})
		}
	}
}

func rhsAt(rhs []ast.Expr, i, lhsLen int) ast.Expr {
	if len(rhs) == lhsLen && i < len(rhs) {
		return rhs[i]
	}
	if len(rhs) == 1 {
		return rhs[0]
	}
	return nil
}

func (st *fnState) recordRangeDefs(x *ast.RangeStmt) {
	if x.Value != nil {
		st.addDef(x.Value, def{pos: x.Pos(), at: x, rangeOf: x.X})
	}
	if x.Key != nil {
		st.addDef(x.Key, def{pos: x.Pos(), at: x, rangeOf: x.X})
	}
}

func (st *fnState) recordBuilderCall(x *ast.CallExpr) {
	sel, ok := ast.Unparen(x.Fun).(*ast.SelectorExpr)
	if !ok {
		return
	}
	if st.recordFmtBuilderWrite(x) {
		return
	}
	v := builderVar(st.c.pass, sel.X)
	if v == nil {
		return
	}
	switch sel.Sel.Name {
	case "WriteString", "Write", "WriteByte", "WriteRune":
		if len(x.Args) == 1 {
			st.defs[v] = append(st.defs[v], def{pos: x.Pos(), at: x, rhs: x.Args[0]})
		}
	case "Reset":
		st.resets[v] = append(st.resets[v], x)
	}
}

func (st *fnState) recordFmtBuilderWrite(x *ast.CallExpr) bool {
	if len(x.Args) < 2 {
		return false
	}
	q := astx.QualifiedFunc(st.c.pass, x.Fun)
	if q != "fmt.Fprint" && q != "fmt.Fprintf" && q != "fmt.Fprintln" && q != "io.WriteString" {
		return false
	}
	target := ast.Unparen(x.Args[0])
	if addr, ok := target.(*ast.UnaryExpr); ok && addr.Op == token.AND {
		target = addr.X
	}
	if v := builderVar(st.c.pass, target); v != nil {
		for _, arg := range x.Args[1:] {
			st.defs[v] = append(st.defs[v], def{pos: x.Pos(), at: x, rhs: arg})
		}
	}
	return true
}

func builderVar(pass *analysis.Pass, e ast.Expr) *types.Var {
	id, ok := ast.Unparen(e).(*ast.Ident)
	if !ok {
		return nil
	}
	v, ok := pass.TypesInfo.ObjectOf(id).(*types.Var)
	if !ok || !astx.IsNamedDeref(v.Type(), "strings", "Builder") {
		return nil
	}
	return v
}

func (st *fnState) exprTaint(e ast.Expr) taint {
	if e == nil {
		return taint{}
	}
	if t, ok := st.memo[e]; ok {
		return t
	}
	if st.busy[e] {
		return taint{}
	}
	st.busy[e] = true
	t := st.exprTaint1(e)
	delete(st.busy, e)
	st.memo[e] = t
	return t
}

func (st *fnState) exprTaint1(e ast.Expr) taint {
	pass := st.c.pass
	if tv, ok := pass.TypesInfo.Types[e]; ok && (tv.Value != nil || !stringish(tv.Type)) {
		return taint{}
	}
	switch x := e.(type) {
	case *ast.ParenExpr:
		return st.exprTaint(x.X)
	case *ast.Ident:
		return st.varTaint(x)
	case *ast.SelectorExpr:
		return st.selectorTaint(x)
	case *ast.IndexExpr:
		return st.exprTaint(x.X)
	case *ast.SliceExpr:
		return st.exprTaint(x.X)
	case *ast.StarExpr:
		return st.exprTaint(x.X)
	case *ast.TypeAssertExpr:
		return st.exprTaint(x.X)
	case *ast.UnaryExpr:
		if x.Op == token.AND {
			return st.exprTaint(x.X)
		}
	case *ast.BinaryExpr:
		if x.Op == token.ADD {
			return st.exprTaint(x.X).or(st.exprTaint(x.Y))
		}
	case *ast.CompositeLit:
		return st.compositeTaint(x)
	case *ast.CallExpr:
		return st.callTaint(x)
	}
	return taint{}
}

func (st *fnState) varTaint(id *ast.Ident) taint {
	v, ok := st.c.pass.TypesInfo.ObjectOf(id).(*types.Var)
	if !ok || v.IsField() {
		return taint{}
	}
	return st.identTaint(v, id)
}

func (st *fnState) selectorTaint(x *ast.SelectorExpr) taint {
	pass := st.c.pass
	if fv := astx.FieldOf(pass, x); fv != nil && st.c.fieldHolds(fv) {
		return taint{src: true}
	}
	recv := pass.TypesInfo.TypeOf(x.X)
	if httpshape.IsRequest(recv) {
		switch x.Sel.Name {
		case "Form", "PostForm", "Header":
			return taint{src: true}
		}
	}
	if x.Sel.Name == "Value" && astx.IsNamedDeref(recv, "net/http", "Cookie") && st.cookieFromRequest(x.X) {
		return taint{src: true}
	}
	return taint{}
}

func (st *fnState) compositeTaint(x *ast.CompositeLit) taint {
	if _, isStruct := st.c.pass.TypesInfo.TypeOf(x).Underlying().(*types.Struct); isStruct {
		return taint{}
	}
	var t taint
	for _, el := range x.Elts {
		if kv, ok := el.(*ast.KeyValueExpr); ok {
			el = kv.Value
		}
		t = t.or(st.exprTaint(el))
	}
	return t
}

func (st *fnState) identTaint(v *types.Var, use ast.Node) taint {
	if !stringish(v.Type()) {
		return taint{}
	}
	var t taint
	latest := token.NoPos
	if i, ok := st.params[v]; ok {
		t.params |= bit(i)
	}
	for _, d := range st.defs[v] {
		if d.pos >= use.Pos() && !st.inLoopWith(d.at, use) {
			continue
		}
		if d.pos < use.Pos() && d.pos > latest {
			latest = d.pos
		}
		t = t.or(st.defOrRangeTaint(d))
	}
	if t.clean() || st.vetted(v, use, latest) {
		return taint{}
	}
	return t
}

func (st *fnState) defOrRangeTaint(d def) taint {
	if d.rangeOf != nil {
		return st.rangeTaint(d.rangeOf)
	}
	return st.defTaint(d)
}

func (st *fnState) inLoopWith(at, use ast.Node) bool {
	for p := st.parents[use]; p != nil; p = st.parents[p] {
		switch l := p.(type) {
		case *ast.ForStmt:
			return contains(l.Body, at)
		case *ast.RangeStmt:
			return contains(l.Body, at)
		case *ast.FuncLit:
			return false
		}
	}
	return false
}

func contains(outer, inner ast.Node) bool {
	return outer != nil && inner != nil && outer.Pos() <= inner.Pos() && inner.End() <= outer.End()
}

func (st *fnState) rangeTaint(x ast.Expr) taint {
	call, ok := ast.Unparen(x).(*ast.CallExpr)
	if !ok {
		return st.exprTaint(x)
	}
	t := st.c.pass.TypesInfo.TypeOf(call)
	if t == nil {
		return taint{}
	}
	if _, isFunc := t.Underlying().(*types.Signature); !isFunc {
		return st.exprTaint(x)
	}
	out := st.allArgTaint(call.Args)
	return out.or(st.receiverExprTaint(call))
}

func (st *fnState) defTaint(d def) taint {
	if st.busy[d.at] {
		return taint{}
	}
	st.busy[d.at] = true
	defer delete(st.busy, d.at)
	return st.exprTaint(d.rhs)
}

var (
	asciiProducers = map[string]bool{
		"encoding/hex": true, "encoding/base64": true, "encoding/base32": true,
		"crypto/sha256": true, "crypto/sha1": true, "crypto/sha512": true, "crypto/md5": true,
		"hash/fnv": true, "hash/crc32": true,
	}
	asciiFuncs = map[string]bool{
		"strconv.Quote": true, "strconv.QuoteToASCII": true, "strconv.Itoa": true,
		"strconv.FormatInt": true, "strconv.FormatUint": true, "strconv.FormatFloat": true,
		"strconv.FormatBool": true, "net/url.QueryEscape": true, "net/url.PathEscape": true,
	}
)

func (st *fnState) callTaint(call *ast.CallExpr) taint {
	pass := st.c.pass
	if tv, ok := pass.TypesInfo.Types[call.Fun]; ok && tv.IsType() {
		if len(call.Args) == 1 {
			return st.exprTaint(call.Args[0])
		}
		return taint{}
	}
	if astx.IsBuiltin(pass, call.Fun, "append") {
		return st.allArgTaint(call.Args)
	}
	if sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr); ok {
		if t, ok := st.specialSelectorCallTaint(call, sel); ok {
			return t
		}
	}
	var t taint
	for _, fn := range st.c.callees(call) {
		t = t.or(st.throughCall(call, fn))
	}
	return t
}

func (st *fnState) specialSelectorCallTaint(call *ast.CallExpr, sel *ast.SelectorExpr) (taint, bool) {
	if src, ok := st.sourceCall(sel); ok {
		return src, true
	}
	if t, ok := st.builderTaint(call, sel); ok {
		return t, true
	}
	return st.hostCallbackTaint(call, sel)
}

func (st *fnState) builderTaint(call *ast.CallExpr, sel *ast.SelectorExpr) (taint, bool) {
	if sel.Sel.Name != "String" {
		return taint{}, false
	}
	v := builderVar(st.c.pass, sel.X)
	if v == nil || v.IsField() {
		return taint{}, false
	}
	var t taint
	for _, d := range st.defs[v] {
		if d.pos >= call.Pos() && !st.inLoopWith(d.at, call) {
			continue
		}
		if st.resetBetween(v, d, call) {
			continue
		}
		t = t.or(st.builderWriteTaint(d.rhs, d.at, map[types.Object]bool{}))
	}
	return t, true
}

func (st *fnState) builderWriteTaint(e ast.Expr, use ast.Node, seen map[types.Object]bool) taint {
	if e == nil {
		return taint{}
	}
	typ := st.c.pass.TypesInfo.TypeOf(e)
	if typ == nil {
		return taint{}
	}
	if !astx.IsIntType(typ) {
		return st.exprTaint(e)
	}
	switch x := ast.Unparen(e).(type) {
	case *ast.BinaryExpr:
		return st.builderWriteTaint(x.X, use, seen).or(st.builderWriteTaint(x.Y, use, seen))
	case *ast.UnaryExpr:
		return st.builderWriteTaint(x.X, use, seen)
	case *ast.IndexExpr:
		return st.exprTaint(x.X)
	case *ast.CallExpr:
		if inner := astx.UnwrapConversion(st.c.pass, x); inner != x {
			return st.builderWriteTaint(inner, use, seen)
		}
	case *ast.Ident:
		return st.builderIdentTaint(x, use, seen)
	}
	return taint{}
}

func (st *fnState) builderIdentTaint(x *ast.Ident, use ast.Node, seen map[types.Object]bool) taint {
	v, ok := st.c.pass.TypesInfo.ObjectOf(x).(*types.Var)
	if !ok || seen[v] {
		return taint{}
	}
	seen[v] = true
	defer delete(seen, v)
	var out taint
	for _, d := range st.defs[v] {
		if d.pos >= use.Pos() && !st.inLoopWith(d.at, use) {
			continue
		}
		out = out.or(st.builderDefTaint(d, v, seen))
	}
	return out
}

func (st *fnState) builderDefTaint(d def, v *types.Var, seen map[types.Object]bool) taint {
	if d.rangeOf == nil {
		return st.builderWriteTaint(d.rhs, d.at, seen)
	}
	if r, ok := d.at.(*ast.RangeStmt); ok {
		if value, ok := r.Value.(*ast.Ident); ok && st.c.pass.TypesInfo.ObjectOf(value) == v {
			return st.rangeTaint(d.rangeOf)
		}
	}
	return taint{}
}

func (st *fnState) resetBetween(v *types.Var, d def, call *ast.CallExpr) bool {
	for _, r := range st.resets[v] {
		if r.Pos() > d.pos && r.End() <= call.Pos() && st.unconditionalTo(r, call) {
			return true
		}
	}
	return false
}

func (st *fnState) unconditionalTo(r, use ast.Node) bool {
	for p := st.parents[r]; p != nil; p = st.parents[p] {
		if !dominatesScope(p, r, use) {
			return false
		}
	}
	return true
}

func dominatesScope(p, r, use ast.Node) bool {
	switch b := p.(type) {
	case *ast.IfStmt:
		return contains(b, use) && sameArm(b, r, use)
	case *ast.CaseClause, *ast.CommClause, *ast.SwitchStmt, *ast.TypeSwitchStmt, *ast.SelectStmt, *ast.ForStmt, *ast.RangeStmt:
		return contains(p, use)
	case *ast.FuncLit:
		return false
	}
	return true
}

func sameArm(b *ast.IfStmt, r, use ast.Node) bool {
	if contains(b.Body, r) {
		return contains(b.Body, use)
	}
	return b.Else != nil && contains(b.Else, r) && contains(b.Else, use)
}

func (st *fnState) hostCallbackTaint(call *ast.CallExpr, sel *ast.SelectorExpr) (taint, bool) {
	fv := astx.FieldOf(st.c.pass, sel)
	if fv == nil || !isFuncField(fv) {
		return taint{}, false
	}
	fv = fv.Origin()
	fills := st.c.fills[fv]
	if len(fills) == 0 {
		if fv.Pkg() != st.c.pass.Pkg || !requestCallback(fv.Type().Underlying().(*types.Signature)) {
			return taint{}, false
		}
		return taint{src: true}, true
	}
	var t taint
	for _, f := range fills {
		if f.fn != nil {
			t = t.or(st.throughCall(call, f.fn))
		}
		if f.lit != nil {
			t = t.or(st.litTaint(call, f.lit))
		}
	}
	return t, true
}

func (st *fnState) litTaint(call *ast.CallExpr, lit *ast.FuncLit) taint {
	s, ok := st.c.litSums[lit]
	if !ok {
		return taint{}
	}
	sig, _ := st.c.pass.TypesInfo.Types[lit].Type.Underlying().(*types.Signature)
	if sig == nil {
		return taint{}
	}
	t := st.maskedArgTaint(sig, call.Args, s.Return&^s.Check)
	if s.Source {
		t.src = true
	}
	return t
}

func requestCallback(sig *types.Signature) bool {
	req := false
	for i := range sig.Params().Len() {
		if httpshape.IsRequest(sig.Params().At(i).Type()) {
			req = true
			break
		}
	}
	if !req {
		return false
	}
	for i := range sig.Results().Len() {
		if stringish(sig.Results().At(i).Type()) {
			return true
		}
	}
	return false
}

func (st *fnState) maskedArgTaint(sig *types.Signature, args []ast.Expr, mask uint64) taint {
	var t taint
	for i, a := range args {
		if has(mask, paramIdx(sig, i)) {
			t = t.or(st.exprTaint(a))
		}
	}
	return t
}

func (st *fnState) allArgTaint(args []ast.Expr) taint {
	var t taint
	for _, a := range args {
		t = t.or(st.exprTaint(a))
	}
	return t
}

func (st *fnState) receiverExprTaint(call *ast.CallExpr) taint {
	sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !ok {
		return taint{}
	}
	if id, ok := ast.Unparen(sel.X).(*ast.Ident); ok {
		if _, isPkg := st.c.pass.TypesInfo.Uses[id].(*types.PkgName); isPkg {
			return taint{}
		}
	}
	return st.exprTaint(sel.X)
}

func (st *fnState) throughCall(call *ast.CallExpr, fn *types.Func) taint {
	sig := fn.Type().(*types.Signature)
	if s := st.c.summaryOf(fn); s != nil {
		t := st.maskedArgTaint(sig, call.Args, s.Return&^s.Check)
		if s.Source {
			t.src = true
		}
		return t.or(st.retFieldTaint(call, s.RetFields))
	}
	if fn.Pkg() == nil {
		return taint{}
	}
	path := fn.Pkg().Path()
	if strings.Contains(strings.SplitN(path, "/", 2)[0], ".") || asciiProducers[path] || asciiFuncs[path+"."+fn.Name()] {
		return taint{}
	}
	t := st.allArgTaint(call.Args)
	if sig.Recv() != nil {
		t = t.or(st.receiverExprTaint(call))
	}
	return t
}

func (st *fnState) retFieldTaint(call *ast.CallExpr, names []string) taint {
	if len(names) == 0 {
		return taint{}
	}
	sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !ok {
		return taint{}
	}
	recvT := st.c.pass.TypesInfo.TypeOf(sel.X)
	if recvT == nil {
		return taint{}
	}
	for _, name := range names {
		obj, _, _ := types.LookupFieldOrMethod(recvT, true, st.c.pass.Pkg, name)
		if fv, ok := obj.(*types.Var); ok && st.c.fieldHolds(fv) {
			return taint{src: true}
		}
	}
	return taint{}
}

func (st *fnState) sourceCall(sel *ast.SelectorExpr) (taint, bool) {
	pass := st.c.pass
	recv := pass.TypesInfo.TypeOf(sel.X)
	if recv == nil {
		return taint{}, false
	}
	if httpshape.IsRequest(recv) {
		switch sel.Sel.Name {
		case "FormValue", "PostFormValue", "PathValue", "Referer", "UserAgent", "Cookie", "Cookies":
			return taint{src: true}, true
		}
	}
	if sel.Sel.Name == "Query" && astx.IsNamedDeref(recv, "net/url", "URL") {
		return st.urlQuerySource(sel.X), true
	}
	return taint{}, false
}

func (st *fnState) urlQuerySource(x ast.Expr) taint {
	pass := st.c.pass
	if inner, ok := ast.Unparen(x).(*ast.SelectorExpr); ok && httpshape.IsRequest(pass.TypesInfo.TypeOf(inner.X)) {
		return taint{src: true}
	}
	id, ok := ast.Unparen(x).(*ast.Ident)
	if !ok {
		return taint{}
	}
	v, ok := pass.TypesInfo.ObjectOf(id).(*types.Var)
	if !ok {
		return taint{}
	}
	for _, d := range st.defs[v] {
		if inner, ok := ast.Unparen(d.rhs).(*ast.SelectorExpr); ok && inner.Sel.Name == "URL" && httpshape.IsRequest(pass.TypesInfo.TypeOf(inner.X)) {
			return taint{src: true}
		}
	}
	return taint{}
}

func (st *fnState) cookieFromRequest(e ast.Expr) bool {
	x := stripIndexes(e)
	if st.isSourceCallExpr(x) {
		return true
	}
	id, ok := x.(*ast.Ident)
	if !ok {
		return false
	}
	v, ok := st.c.pass.TypesInfo.ObjectOf(id).(*types.Var)
	if !ok {
		return false
	}
	for _, d := range st.defs[v] {
		rhs := d.rhs
		if d.rangeOf != nil {
			rhs = d.rangeOf
		}
		if st.isSourceCallExpr(rhs) {
			return true
		}
	}
	return false
}

func stripIndexes(e ast.Expr) ast.Expr {
	x := ast.Unparen(e)
	for {
		ix, ok := x.(*ast.IndexExpr)
		if !ok {
			return x
		}
		x = ast.Unparen(ix.X)
	}
}

func (st *fnState) isSourceCallExpr(e ast.Expr) bool {
	call, ok := ast.Unparen(e).(*ast.CallExpr)
	if !ok {
		return false
	}
	sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !ok {
		return false
	}
	_, isSrc := st.sourceCall(sel)
	return isSrc
}

func (st *fnState) vetted(v *types.Var, use ast.Node, after token.Pos) bool {
	body := st.fd.Body
	if st.enclosingCondsVet(v, use, after, body) || st.switchCaseVets(v, use, after, body) {
		return true
	}
	prefix := dominance.Prefix(use, st.parents, body)
	if st.membershipVetted(v, use, after, prefix) {
		return true
	}
	return st.prefixVets(v, use, after, prefix)
}

func (st *fnState) enclosingCondsVet(v *types.Var, use ast.Node, after token.Pos, body *ast.BlockStmt) bool {
	for _, cond := range dominance.EnclosingIfConds(use, st.parents, body) {
		if cond.Pos() >= after && (st.checksIn(cond, v) || allowListed(st.c.pass, cond, v, true)) {
			return true
		}
	}
	return false
}

func (st *fnState) switchCaseVets(v *types.Var, use ast.Node, after token.Pos, body *ast.BlockStmt) bool {
	for c, p := ast.Node(use), st.parents[use]; p != nil && p != body; c, p = p, st.parents[p] {
		cc, ok := p.(*ast.CaseClause)
		if !ok || len(cc.List) == 0 || !containsNode(cc.Body, c) {
			continue
		}
		sw, ok := st.parents[st.parents[cc]].(*ast.SwitchStmt)
		if ok && sw.Pos() >= after && isIdentOf(st.c.pass, sw.Tag, v) && allConst(st.c.pass, cc.List) {
			return true
		}
	}
	return false
}

func (st *fnState) prefixVets(v *types.Var, use ast.Node, after token.Pos, prefix [][]ast.Stmt) bool {
	for _, stmts := range prefix {
		for _, s := range stmts {
			if s.Pos() < after {
				continue
			}
			if st.divergingIfVets(s, v) {
				return true
			}
			if verdict := st.keptCheckIn(s, v); verdict != nil && st.verdictGates(verdict, s, prefix, use) {
				return true
			}
		}
	}
	return false
}

func (st *fnState) divergingIfVets(s ast.Stmt, v *types.Var) bool {
	iff := dominance.IfStmtOf(s)
	if iff == nil || iff.Cond == nil || !dominance.Diverges(iff.Body) {
		return false
	}
	return st.checksIn(iff.Cond, v) || allowListed(st.c.pass, iff.Cond, v, false)
}

func (st *fnState) membershipVetted(v *types.Var, use ast.Node, after token.Pos, prefix [][]ast.Stmt) bool {
	for child, parent := use, st.parents[use]; parent != nil; child, parent = parent, st.parents[parent] {
		if iff, ok := parent.(*ast.IfStmt); ok && (child == iff.Body || child == iff.Else) {
			if st.ifProvesMembership(iff, v, after, child == iff.Body) {
				return true
			}
		}
	}
	for _, stmts := range prefix {
		for _, stmt := range stmts {
			if iff := dominance.IfStmtOf(stmt); iff != nil && dominance.Diverges(iff.Body) && st.ifProvesMembership(iff, v, after, false) {
				return true
			}
		}
	}
	return false
}

func (st *fnState) ifProvesMembership(iff *ast.IfStmt, v *types.Var, after token.Pos, holds bool) bool {
	if st.lookupProves(iff.Init, iff.Cond, v, after, holds) {
		return true
	}
	for _, stmts := range dominance.Prefix(iff, st.parents, st.fd.Body) {
		for _, s := range stmts {
			if st.lookupProves(s, iff.Cond, v, after, holds) {
				return true
			}
		}
	}
	return false
}

func (st *fnState) lookupProves(lookup ast.Stmt, cond ast.Expr, v *types.Var, after token.Pos, holds bool) bool {
	verdict := st.commaOKLookup(lookup, v)
	if verdict == nil || lookup.Pos() < after {
		return false
	}
	for _, d := range st.defs[verdict] {
		if lookup.Pos() < d.pos && d.pos < cond.Pos() {
			return false
		}
	}
	return provesMembership(st.c.pass, cond, verdict, holds)
}

func provesMembership(pass *analysis.Pass, cond ast.Expr, verdict types.Object, holds bool) bool {
	return condguard.Holds(cond, holds, func(e ast.Expr, want bool) bool {
		if id, ok := e.(*ast.Ident); ok {
			return want && pass.TypesInfo.Uses[id] == verdict
		}
		be, ok := e.(*ast.BinaryExpr)
		if !ok || (be.Op != token.EQL && be.Op != token.NEQ) {
			return false
		}
		for _, pair := range [][2]ast.Expr{{be.X, be.Y}, {be.Y, be.X}} {
			if b, ok := astx.BoolConst(pass, pair[1]); ok {
				eq := want == (be.Op == token.EQL)
				return provesMembership(pass, pair[0], verdict, eq == b)
			}
		}
		return false
	})
}

func (st *fnState) commaOKLookup(s ast.Stmt, v *types.Var) types.Object {
	as, ok := s.(*ast.AssignStmt)
	if !ok || len(as.Lhs) != 2 || len(as.Rhs) != 1 {
		return nil
	}
	ix, ok := ast.Unparen(as.Rhs[0]).(*ast.IndexExpr)
	if !ok || !isIdentOf(st.c.pass, ix.Index, v) {
		return nil
	}
	t := st.c.pass.TypesInfo.TypeOf(ix.X)
	if t == nil {
		return nil
	}
	if _, isMap := t.Underlying().(*types.Map); !isMap {
		return nil
	}
	id, ok := as.Lhs[1].(*ast.Ident)
	if !ok || id.Name == "_" {
		return nil
	}
	return st.c.pass.TypesInfo.ObjectOf(id)
}

func containsNode(list []ast.Stmt, n ast.Node) bool {
	for _, s := range list {
		if s == n {
			return true
		}
	}
	return false
}

func (st *fnState) checksIn(e ast.Node, v *types.Var) bool {
	found := false
	ast.Inspect(e, func(n ast.Node) bool {
		if found {
			return false
		}
		if _, ok := n.(*ast.FuncLit); ok {
			return false
		}
		if call, ok := n.(*ast.CallExpr); ok && st.checkCall(call, v) {
			found = true
		}
		return true
	})
	return found || (utf8Check(st.c.pass, e, v) && nulCheck(st.c.pass, e, v))
}

func (st *fnState) keptCheckIn(s ast.Stmt, v *types.Var) types.Object {
	switch x := s.(type) {
	case *ast.AssignStmt:
		return st.keptAssignCheck(x, v)
	case *ast.IfStmt:
		if as, ok := x.Init.(*ast.AssignStmt); ok {
			return st.keptAssignCheck(as, v)
		}
	}
	return nil
}

func (st *fnState) keptAssignCheck(x *ast.AssignStmt, v *types.Var) types.Object {
	for _, l := range x.Lhs {
		id, ok := l.(*ast.Ident)
		if !ok || id.Name == "_" {
			continue
		}
		if st.anyCheckCall(x.Rhs, v) {
			return st.c.pass.TypesInfo.ObjectOf(id)
		}
	}
	return nil
}

func (st *fnState) anyCheckCall(exprs []ast.Expr, v *types.Var) bool {
	for _, r := range exprs {
		if call, ok := ast.Unparen(r).(*ast.CallExpr); ok && st.checkCall(call, v) {
			return true
		}
	}
	return false
}

func (st *fnState) verdictGates(verdict types.Object, s ast.Stmt, stmts [][]ast.Stmt, use ast.Node) bool {
	for _, cond := range dominance.EnclosingIfConds(use, st.parents, st.fd.Body) {
		if astx.MentionsObj(st.c.pass, cond, verdict) {
			return true
		}
	}
	for _, list := range stmts {
		for _, t := range list {
			if t.Pos() < s.Pos() {
				continue
			}
			iff := dominance.IfStmtOf(t)
			if iff != nil && iff.Cond != nil && dominance.Diverges(iff.Body) && astx.MentionsObj(st.c.pass, iff.Cond, verdict) {
				return true
			}
		}
	}
	return false
}

func (st *fnState) checkCall(call *ast.CallExpr, v *types.Var) bool {
	for _, fn := range st.c.callees(call) {
		s := st.c.summaryOf(fn)
		if s == nil || s.Check == 0 {
			continue
		}
		for i, a := range call.Args {
			if has(s.Check, i) && isIdentOf(st.c.pass, a, v) {
				return true
			}
		}
	}
	return false
}

func (st *fnState) bodyChecks(v *types.Var) bool {
	pass := st.c.pass
	body := st.fd.Body
	if (utf8Check(pass, body, v) && nulCheck(pass, body, v)) || asciiWalk(pass, body, v) {
		return true
	}
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok && !found && st.checkCall(call, v) {
			found = true
		}
		return !found
	})
	return found
}

func utf8Check(pass *analysis.Pass, n ast.Node, v *types.Var) bool {
	found := false
	ast.Inspect(n, func(m ast.Node) bool {
		call, ok := m.(*ast.CallExpr)
		if !ok || found {
			return !found
		}
		q := astx.QualifiedFunc(pass, call.Fun)
		if (q == "unicode/utf8.ValidString" || q == "unicode/utf8.Valid") && len(call.Args) == 1 && isIdentOf(pass, call.Args[0], v) {
			found = true
		}
		return true
	})
	return found
}

func nulCheck(pass *analysis.Pass, n ast.Node, v *types.Var) bool {
	bytesOfV := collectIndexedBytes(pass, n, v)
	found := false
	ast.Inspect(n, func(m ast.Node) bool {
		if found {
			return false
		}
		switch x := m.(type) {
		case *ast.CallExpr:
			if nulSearchCall(pass, x, v) {
				found = true
			}
		case *ast.BinaryExpr:
			if nulByteCompare(pass, x, v, bytesOfV) {
				found = true
			}
		}
		return true
	})
	return found
}

func collectIndexedBytes(pass *analysis.Pass, n ast.Node, v *types.Var) map[types.Object]bool {
	out := map[types.Object]bool{}
	ast.Inspect(n, func(m ast.Node) bool {
		as, ok := m.(*ast.AssignStmt)
		if !ok || len(as.Lhs) != len(as.Rhs) {
			return true
		}
		for i, l := range as.Lhs {
			if id, ok := l.(*ast.Ident); ok && indexOf(pass, as.Rhs[i], v) {
				out[pass.TypesInfo.ObjectOf(id)] = true
			}
		}
		return true
	})
	return out
}

func nulSearchCall(pass *analysis.Pass, call *ast.CallExpr, v *types.Var) bool {
	q := astx.QualifiedFunc(pass, call.Fun)
	if (!strings.HasPrefix(q, "strings.") && !strings.HasPrefix(q, "bytes.")) || len(call.Args) != 2 || !isIdentOf(pass, call.Args[0], v) {
		return false
	}
	if k, ok := astx.IntConst(pass, call.Args[1]); ok && k == 0 {
		return true
	}
	s, ok := astx.StringConstant(pass, call.Args[1])
	return ok && strings.Contains(s, "\x00")
}

func nulByteCompare(pass *analysis.Pass, b *ast.BinaryExpr, v *types.Var, bytesOfV map[types.Object]bool) bool {
	if b.Op != token.EQL && b.Op != token.NEQ {
		return false
	}
	isByte := func(e ast.Expr) bool {
		if indexOf(pass, e, v) {
			return true
		}
		id, ok := ast.Unparen(e).(*ast.Ident)
		return ok && bytesOfV[pass.TypesInfo.Uses[id]]
	}
	return (isByte(b.X) && isZero(pass, b.Y)) || (isByte(b.Y) && isZero(pass, b.X))
}

func asciiWalk(pass *analysis.Pass, n ast.Node, v *types.Var) bool {
	if !walksVar(pass, n, v) {
		return false
	}
	var upper, lower bool
	ast.Inspect(n, func(m ast.Node) bool {
		if b, ok := m.(*ast.BinaryExpr); ok {
			u, l := asciiBound(pass, b)
			upper = upper || u
			lower = lower || l
		}
		return true
	})
	return upper && lower
}

func walksVar(pass *analysis.Pass, n ast.Node, v *types.Var) bool {
	walks := false
	ast.Inspect(n, func(m ast.Node) bool {
		switch x := m.(type) {
		case *ast.IndexExpr:
			if isIdentOf(pass, x.X, v) {
				walks = true
			}
		case *ast.RangeStmt:
			if isIdentOf(pass, x.X, v) {
				walks = true
			}
		}
		return !walks
	})
	return walks
}

func asciiBound(pass *analysis.Pass, b *ast.BinaryExpr) (upper, lower bool) {
	op, k, ok := constOperand(pass, b)
	if !ok {
		return false, false
	}
	switch op {
	case token.GTR:
		return k >= 0x7e && k <= 0x7f, false
	case token.GEQ:
		return k >= 0x7f && k <= 0x80, false
	case token.LSS:
		return false, k >= 1 && k <= 0x21
	case token.LEQ:
		return false, k >= 0 && k <= 0x20
	case token.EQL:
		return false, k == 0
	}
	return false, false
}

func constOperand(pass *analysis.Pass, b *ast.BinaryExpr) (token.Token, int64, bool) {
	if n, ok := astx.IntConst(pass, b.Y); ok && pass.TypesInfo.Types[b.X].Value == nil {
		return b.Op, n, true
	}
	if n, ok := astx.IntConst(pass, b.X); ok && pass.TypesInfo.Types[b.Y].Value == nil {
		return condguard.FlipOp(b.Op), n, true
	}
	return 0, 0, false
}

func indexOf(pass *analysis.Pass, e ast.Expr, v *types.Var) bool {
	ix, ok := ast.Unparen(e).(*ast.IndexExpr)
	return ok && isIdentOf(pass, ix.X, v)
}

func isZero(pass *analysis.Pass, e ast.Expr) bool {
	n, ok := astx.IntConst(pass, e)
	return ok && n == 0
}

func allowListed(pass *analysis.Pass, cond ast.Expr, v *types.Var, enclosing bool) bool {
	negated := collectNegated(cond)
	found := false
	ast.Inspect(cond, func(n ast.Node) bool {
		if found {
			return false
		}
		found = allowListNode(pass, n, v, enclosing, negated)
		return !found
	})
	return found
}

func collectNegated(cond ast.Expr) map[ast.Expr]bool {
	negated := map[ast.Expr]bool{}
	ast.Inspect(cond, func(n ast.Node) bool {
		if u, ok := n.(*ast.UnaryExpr); ok && u.Op == token.NOT {
			negated[ast.Unparen(u.X)] = true
		}
		return true
	})
	return negated
}

func allowListNode(pass *analysis.Pass, n ast.Node, v *types.Var, enclosing bool, negated map[ast.Expr]bool) bool {
	switch x := n.(type) {
	case *ast.BinaryExpr:
		want := token.EQL
		if !enclosing {
			want = token.NEQ
		}
		return x.Op == want && (isIdentOf(pass, x.X, v) && isConstString(pass, x.Y) || isIdentOf(pass, x.Y, v) && isConstString(pass, x.X))
	case *ast.IndexExpr:
		t := pass.TypesInfo.TypeOf(x.X)
		if t == nil {
			return false
		}
		_, isMap := t.Underlying().(*types.Map)
		return isMap && isIdentOf(pass, x.Index, v) && negated[x] != enclosing
	case *ast.CallExpr:
		return astx.QualifiedFunc(pass, x.Fun) == "slices.Contains" && len(x.Args) == 2 && isIdentOf(pass, x.Args[1], v) && negated[x] != enclosing
	}
	return false
}

func isConstString(pass *analysis.Pass, e ast.Expr) bool {
	s, ok := astx.StringConstant(pass, e)
	return ok && s != ""
}

func allConst(pass *analysis.Pass, list []ast.Expr) bool {
	return !slices.ContainsFunc(list, func(e ast.Expr) bool { return !isConstString(pass, e) })
}

// isIdentOf reports v itself or one conversion of it: two can rewrite the bytes, as string([]rune(v)) does.
func isIdentOf(pass *analysis.Pass, e ast.Expr, v *types.Var) bool {
	e = ast.Unparen(e)
	if call, ok := e.(*ast.CallExpr); ok && len(call.Args) == 1 {
		if tv, ok := pass.TypesInfo.Types[call.Fun]; ok && tv.IsType() {
			e = ast.Unparen(call.Args[0])
		}
	}
	id, ok := e.(*ast.Ident)
	return ok && pass.TypesInfo.Uses[id] == v
}

func stringish(t types.Type) bool {
	if t == nil {
		return false
	}
	switch u := t.Underlying().(type) {
	case *types.Basic:
		return u.Info()&types.IsString != 0
	case *types.Slice:
		if b, ok := u.Elem().Underlying().(*types.Basic); ok && b.Kind() == types.Byte {
			return true
		}
		return stringish(u.Elem())
	case *types.Map:
		return stringish(u.Elem())
	case *types.Interface:
		return u.Empty()
	case *types.Pointer:
		b, ok := u.Elem().Underlying().(*types.Basic)
		return ok && b.Info()&types.IsString != 0
	}
	return false
}

func (st *fnState) fieldWrite(field *types.Var, rhs ast.Expr) {
	if !st.c.flows || field == nil || !stringish(field.Type()) {
		return
	}
	t := st.exprTaint(rhs)
	if t.src {
		st.c.markField(field)
	}
	if t.params != 0 {
		st.c.addParamField(st.fn, t.params, field)
	}
}

func (st *fnState) literalFields(lit *ast.CompositeLit) {
	for fv, val := range astx.StructLitFields(st.c.pass, lit) {
		st.fieldWrite(fv, val)
	}
}

func (st *fnState) assignFields(as *ast.AssignStmt) {
	if len(as.Lhs) != len(as.Rhs) {
		return
	}
	for i, l := range as.Lhs {
		sx, ok := ast.Unparen(l).(*ast.SelectorExpr)
		if !ok {
			continue
		}
		fv := astx.FieldOf(st.c.pass, sx)
		if fv == nil {
			continue
		}
		rhs := as.Rhs[i]
		if as.Tok != token.ASSIGN {
			rhs = &ast.BinaryExpr{X: l, Op: token.ADD, Y: rhs, OpPos: as.TokPos}
		}
		st.fieldWrite(fv, rhs)
	}
}

func (st *fnState) callFields(call *ast.CallExpr) {
	for _, callee := range st.c.callees(call) {
		pfs := st.c.paramFields[callee]
		if len(pfs) == 0 {
			continue
		}
		csig := callee.Type().(*types.Signature)
		for _, pf := range pfs {
			for i, a := range call.Args {
				if has(pf.mask, paramIdx(csig, i)) {
					st.fieldWrite(pf.field, a)
				}
			}
		}
	}
}
