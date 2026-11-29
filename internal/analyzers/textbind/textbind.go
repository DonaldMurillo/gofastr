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
	"go/constant"
	"go/token"
	"go/types"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/allow"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/astx"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/dominance"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/pathflow"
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
	info := c.pass.TypesInfo
	for _, f := range c.pass.Files {
		if pathflow.IsTestFile(c.pass, f) {
			continue
		}
		ast.Inspect(f, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.AssignStmt:
				if len(x.Lhs) != len(x.Rhs) {
					return true
				}
				for i, l := range x.Lhs {
					if fv, ok := c.fillField(l); ok {
						c.recordFill(fv, x.Rhs[i])
					}
				}
			case *ast.CompositeLit:
				for _, el := range x.Elts {
					kv, ok := el.(*ast.KeyValueExpr)
					if !ok {
						continue
					}
					id, ok := kv.Key.(*ast.Ident)
					if !ok {
						continue
					}
					if fv, ok := info.Uses[id].(*types.Var); ok && fv.IsField() && isFuncField(fv) {
						c.recordFill(fv.Origin(), kv.Value)
					}
				}
			}
			return true
		})
	}
}

func (c *checker) fillField(l ast.Expr) (*types.Var, bool) {
	sx, ok := ast.Unparen(l).(*ast.SelectorExpr)
	if !ok {
		return nil, false
	}
	sel, ok := c.pass.TypesInfo.Selections[sx]
	if !ok || sel.Kind() != types.FieldVal {
		return nil, false
	}
	fv, ok := sel.Obj().(*types.Var)
	if !ok || !isFuncField(fv) {
		return nil, false
	}
	return fv.Origin(), true
}

func isFuncField(fv *types.Var) bool {
	_, ok := fv.Type().Underlying().(*types.Signature)
	return ok
}

func (c *checker) recordFill(fv *types.Var, rhs ast.Expr) {
	switch v := ast.Unparen(rhs).(type) {
	case *ast.FuncLit:
		c.fills[fv] = append(c.fills[fv], fillSite{lit: v})
		if !slices.ContainsFunc(c.lits, func(l *ast.FuncLit) bool { return l == v }) {
			c.lits = append(c.lits, v)
		}
	case *ast.Ident:
		if fn, ok := c.pass.TypesInfo.Uses[v].(*types.Func); ok {
			c.fills[fv] = append(c.fills[fv], fillSite{fn: fn.Origin()})
		}
	case *ast.SelectorExpr:
		if fn, ok := c.pass.TypesInfo.Uses[v.Sel].(*types.Func); ok {
			c.fills[fv] = append(c.fills[fv], fillSite{fn: fn.Origin()})
		}
	}
}

func run(pass *analysis.Pass) (any, error) {
	c := &checker{
		pass:    pass,
		local:   map[*types.Func]*summary{},
		decls:   map[*types.Func]*ast.FuncDecl{},
		allowed: allow.Allowed(pass, "textbind"),
		ifaces:  map[*types.Func][]*types.Func{},

		fields:      map[*types.Var]bool{},
		paramFields: map[*types.Func][]paramField{},
		fills:       map[*types.Var][]fillSite{},
		litSums:     map[*ast.FuncLit]*summary{},
	}
	var order []*types.Func
	for _, f := range pass.Files {
		if pathflow.IsTestFile(pass, f) {
			continue
		}
		for _, d := range f.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			fn, ok := pass.TypesInfo.Defs[fd.Name].(*types.Func)
			if !ok {
				continue
			}
			c.decls[fn] = fd
			c.local[fn] = &summary{}
			order = append(order, fn)
		}
	}
	c.scanFills()

	merge := func(old *summary, s summary, flows bool) bool {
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
	for _, flows := range []bool{false, true} {
		c.flows = flows
		for round := 0; round < 32; round++ {
			c.grew = false
			changed := false
			for _, fn := range order {
				if merge(c.local[fn], c.summarize(fn, c.decls[fn], nil), flows) {
					changed = true
				}
			}
			for _, lit := range c.lits {
				if _, ok := c.litSums[lit]; !ok {
					c.litSums[lit] = &summary{}
				}
				if merge(c.litSums[lit], c.summarizeLit(lit, nil), flows) {
					changed = true
				}
			}
			if !changed && !c.grew {
				break
			}
		}
	}

	report := func(pos token.Pos, via string) { pass.Reportf(pos, msg, via) }
	for _, fn := range order {
		c.summarize(fn, c.decls[fn], report)
	}

	if !isStdlib(pass) {
		for _, fn := range order {
			if s := c.local[fn]; !s.empty() {
				cp := *s
				pass.ExportObjectFact(fn, &cp)
			}
		}
		for field := range c.fields {
			if field.Pkg() != pass.Pkg {
				continue
			}
			pass.ExportObjectFact(field, &fieldFact{})
		}
	}
	return nil, nil
}

func isStdlib(pass *analysis.Pass) bool {
	if strings.Contains(strings.SplitN(pass.Pkg.Path(), "/", 2)[0], ".") {
		return false
	}
	for _, f := range pass.Files {
		return !strings.Contains(filepath.ToSlash(pass.Fset.Position(f.Pos()).Filename), "/testdata/")
	}
	return false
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
		st.recv = objOf(c.pass.TypesInfo, fd.Recv.List[0].Names[0])
	}
	st.collectDefs()

	ast.Inspect(fd.Body, func(n ast.Node) bool {
		st.walk(n)
		return true
	})
	return st.finish()
}

func (c *checker) summarizeLit(lit *ast.FuncLit, report func(token.Pos, string)) summary {
	sig, _ := c.pass.TypesInfo.Types[lit].Type.Underlying().(*types.Signature)
	if sig == nil {
		return summary{}
	}
	st := c.newState(sig, lit.Body, report)
	st.fd = &ast.FuncDecl{Type: lit.Type, Body: lit.Body}
	i := 0
	for _, field := range lit.Type.Params.List {
		for _, name := range field.Names {
			if v, ok := objOf(c.pass.TypesInfo, name).(*types.Var); ok {
				st.params[v] = i
			}
			i++
		}
		if len(field.Names) == 0 {
			i++
		}
	}
	st.collectDefs()

	ast.Inspect(lit.Body, func(n ast.Node) bool {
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
		if st.enclosingLit(x) {
			return
		}
		st.returnTaint(x)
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
	for i := 0; i < sig.Params().Len(); i++ {
		st.params[sig.Params().At(i)] = i
	}
	for i := 0; i < sig.Results().Len(); i++ {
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
		tv, ok := st.c.pass.TypesInfo.Types[r]
		if !ok || !stringish(tv.Type) {
			continue
		}
		t = t.or(st.exprTaint(r))
		st.recordRetField(r)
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
	if id, ok := ast.Unparen(sel.X).(*ast.Ident); !ok || objOf(st.c.pass.TypesInfo, id) != st.recv {
		return
	}
	s, ok := st.c.pass.TypesInfo.Selections[sel]
	if !ok || s.Kind() != types.FieldVal {
		return
	}
	if fv, ok := s.Obj().(*types.Var); ok && fv.IsField() && stringish(fv.Type()) {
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

var execNames = map[string]bool{
	"Exec": true, "ExecContext": true, "Query": true, "QueryContext": true,
	"QueryRow": true, "QueryRowContext": true,
}

var whereNames = map[string]bool{"Where": true, "OrWhere": true, "Having": true}

func (st *fnState) callSinks(call *ast.CallExpr) {
	pass := st.c.pass
	sel, isSel := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	sig, _ := typeOf(pass, call.Fun).(*types.Signature)
	if sig == nil {
		return
	}
	if isSel {
		name := sel.Sel.Name
		switch {
		case execNames[name] && sig.Variadic() && queryThenArgs(sig):
			for _, a := range call.Args[sig.Params().Len()-1:] {
				st.sink(a, "")
			}
			return
		case whereNames[name] && sig.Variadic() && sig.Params().Len() == 2 && astx.IsString(sig.Params().At(0).Type()):
			for _, a := range call.Args[1:] {
				st.sink(a, "")
			}
			return
		case name == "Set" && inQueryPkg(pass, sel) && len(call.Args) == 2:
			st.sink(call.Args[1], "")
			return
		case name == "Values" && inQueryPkg(pass, sel):
			for _, a := range call.Args {
				st.sink(a, "")
			}
			return
		}
	}
	for _, callee := range st.c.callees(call) {
		s := st.c.summaryOf(callee)
		if s == nil || s.Sink == 0 {
			continue
		}
		csig := callee.Type().(*types.Signature)
		for i, a := range call.Args {
			pi := i
			if csig.Variadic() && pi >= csig.Params().Len()-1 {
				pi = csig.Params().Len() - 1
			}
			if has(s.Sink, pi) {
				st.sink(a, " through "+calleeLabel(callee, csig, pi))
			}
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
	return ok && isEmptyInterface(sl.Elem())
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
	t := typeOf(st.c.pass, lit)
	if t == nil {
		return
	}
	s, ok := t.Underlying().(*types.Struct)
	if !ok || !sqlArgsStruct(s) {
		return
	}
	for _, e := range lit.Elts {
		kv, ok := e.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		if k, ok := kv.Key.(*ast.Ident); ok && k.Name == "Args" {
			st.sink(kv.Value, "")
		}
	}
}

func sqlArgsStruct(s *types.Struct) bool {
	var sqlField, argsField bool
	for i := 0; i < s.NumFields(); i++ {
		f := s.Field(i)
		switch f.Name() {
		case "SQL":
			sqlField = astx.IsString(f.Type())
		case "Args":
			sl, ok := f.Type().(*types.Slice)
			argsField = ok && isEmptyInterface(sl.Elem())
		}
	}
	return sqlField && argsField
}

func (c *checker) callees(call *ast.CallExpr) []*types.Func {
	pass := c.pass
	var obj types.Object
	switch f := ast.Unparen(call.Fun).(type) {
	case *ast.Ident:
		obj = pass.TypesInfo.Uses[f]
	case *ast.SelectorExpr:
		obj = pass.TypesInfo.Uses[f.Sel]
	case *ast.IndexExpr:
		if id, ok := f.X.(*ast.Ident); ok {
			obj = pass.TypesInfo.Uses[id]
		} else if s, ok := f.X.(*ast.SelectorExpr); ok {
			obj = pass.TypesInfo.Uses[s.Sel]
		}
	}
	fn, ok := obj.(*types.Func)
	if !ok {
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
	scope := c.pass.Pkg.Scope()
	for _, name := range scope.Names() {
		tn, ok := scope.Lookup(name).(*types.TypeName)
		if !ok || tn.IsAlias() {
			continue
		}
		if _, isIface := tn.Type().Underlying().(*types.Interface); isIface {
			continue
		}
		for _, t := range []types.Type{tn.Type(), types.NewPointer(tn.Type())} {
			if !types.Implements(t, iface) {
				continue
			}
			obj, _, _ := types.LookupFieldOrMethod(t, true, c.pass.Pkg, m.Name())
			if fn, ok := obj.(*types.Func); ok {
				out = append(out, fn)
			}
			break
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
	info := st.c.pass.TypesInfo
	add := func(lhs ast.Expr, d def) {
		switch l := ast.Unparen(lhs).(type) {
		case *ast.Ident:
			if obj := objOf(info, l); obj != nil {
				st.defs[obj] = append(st.defs[obj], d)
			}
		case *ast.IndexExpr:
			if id, ok := ast.Unparen(l.X).(*ast.Ident); ok {
				if obj := objOf(info, id); obj != nil {
					st.defs[obj] = append(st.defs[obj], d)
				}
			}
		}
	}
	ast.Inspect(st.fd.Body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.AssignStmt:
			for i, l := range x.Lhs {
				var rhs ast.Expr
				if len(x.Rhs) == len(x.Lhs) {
					rhs = x.Rhs[i]
				} else if len(x.Rhs) == 1 {
					rhs = x.Rhs[0]
				}
				if rhs == nil {
					continue
				}
				if x.Tok != token.ASSIGN && x.Tok != token.DEFINE {
					rhs = &ast.BinaryExpr{X: l, Op: token.ADD, Y: rhs, OpPos: x.TokPos}
				}
				add(l, def{pos: x.Pos(), at: x, rhs: rhs})
			}
		case *ast.ValueSpec:
			for i, name := range x.Names {
				if i < len(x.Values) {
					add(name, def{pos: x.Pos(), at: x, rhs: x.Values[i]})
				} else if len(x.Values) == 1 {
					add(name, def{pos: x.Pos(), at: x, rhs: x.Values[0]})
				}
			}
		case *ast.RangeStmt:
			if x.Value != nil {
				add(x.Value, def{pos: x.Pos(), at: x, rangeOf: x.X})
			}
			if x.Key != nil {
				add(x.Key, def{pos: x.Pos(), at: x, rangeOf: x.X})
			}
		case *ast.CallExpr:
			if sel, ok := ast.Unparen(x.Fun).(*ast.SelectorExpr); ok && len(x.Args) >= 2 {
				if id, ok := sel.X.(*ast.Ident); ok {
					if pkg, ok := info.Uses[id].(*types.PkgName); ok {
						writes := pkg.Imported().Path() == "fmt" && (sel.Sel.Name == "Fprint" || sel.Sel.Name == "Fprintf" || sel.Sel.Name == "Fprintln") || pkg.Imported().Path() == "io" && sel.Sel.Name == "WriteString"
						target := ast.Unparen(x.Args[0])
						if addr, ok := target.(*ast.UnaryExpr); ok && addr.Op == token.AND {
							target = ast.Unparen(addr.X)
						}
						if id, ok := target.(*ast.Ident); ok && writes {
							if v, ok := objOf(info, id).(*types.Var); ok && isBuilder(v.Type()) {
								for _, arg := range x.Args[1:] {
									st.defs[v] = append(st.defs[v], def{pos: x.Pos(), at: x, rhs: arg})
								}
							}
						}
					}
				}
			}
			if sel, ok := ast.Unparen(x.Fun).(*ast.SelectorExpr); ok {
				if id, ok := ast.Unparen(sel.X).(*ast.Ident); ok {
					if v, ok := objOf(info, id).(*types.Var); ok && isBuilder(v.Type()) {
						switch sel.Sel.Name {
						case "WriteString", "Write", "WriteByte", "WriteRune":
							if len(x.Args) == 1 {
								st.defs[v] = append(st.defs[v], def{pos: x.Pos(), at: x, rhs: x.Args[0]})
							}
						case "Reset":
							st.resets[v] = append(st.resets[v], x)
						}
					}
				}
			}
		}
		return true
	})
}

func objOf(info *types.Info, id *ast.Ident) types.Object {
	if o := info.Defs[id]; o != nil {
		return o
	}
	return info.Uses[id]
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
	if tv, ok := pass.TypesInfo.Types[e]; ok {
		if tv.Value != nil || !stringish(tv.Type) {
			return taint{}
		}
	}
	switch x := e.(type) {
	case *ast.ParenExpr:
		return st.exprTaint(x.X)
	case *ast.Ident:
		v, ok := objOf(pass.TypesInfo, x).(*types.Var)
		if !ok || v.IsField() {
			return taint{}
		}
		return st.identTaint(v, x)
	case *ast.SelectorExpr:
		if sel, ok := pass.TypesInfo.Selections[x]; ok && sel.Kind() == types.FieldVal {
			if fv, ok := sel.Obj().(*types.Var); ok && st.c.fieldHolds(fv) {
				return taint{src: true}
			}
		}
		if isRequest(typeOf(pass, x.X)) {
			switch x.Sel.Name {
			case "Form", "PostForm", "Header":
				return taint{src: true}
			}
		}
		if x.Sel.Name == "Value" && isCookie(typeOf(pass, x.X)) && st.cookieFromRequest(x.X) {
			return taint{src: true}
		}
		return taint{}
	case *ast.IndexExpr:
		return st.exprTaint(x.X)
	case *ast.SliceExpr:
		return st.exprTaint(x.X)
	case *ast.StarExpr:
		return st.exprTaint(x.X)
	case *ast.UnaryExpr:
		if x.Op == token.AND {
			return st.exprTaint(x.X)
		}
		return taint{}
	case *ast.BinaryExpr:
		if x.Op == token.ADD {
			return st.exprTaint(x.X).or(st.exprTaint(x.Y))
		}
		return taint{}
	case *ast.CompositeLit:
		var t taint
		for _, el := range x.Elts {
			if kv, ok := el.(*ast.KeyValueExpr); ok {
				el = kv.Value
			}
			if _, isStruct := typeOf(pass, x).Underlying().(*types.Struct); isStruct {
				continue
			}
			t = t.or(st.exprTaint(el))
		}
		return t
	case *ast.TypeAssertExpr:
		return st.exprTaint(x.X)
	case *ast.CallExpr:
		return st.callTaint(x)
	}
	return taint{}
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
		if d.rangeOf != nil {
			t = t.or(st.rangeTaint(d.rangeOf))
		} else {
			t = t.or(st.defTaint(d))
		}
	}
	if t.clean() {
		return t
	}
	if st.vetted(v, use, latest) {
		return taint{}
	}
	return t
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
	if t := typeOf(st.c.pass, call); t == nil {
		return taint{}
	} else if _, isFunc := t.Underlying().(*types.Signature); !isFunc {
		return st.exprTaint(x)
	}
	var t taint
	for _, a := range call.Args {
		t = t.or(st.exprTaint(a))
	}
	if sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr); ok {
		if _, isPkg := st.c.pass.TypesInfo.Uses[identOf(sel.X)].(*types.PkgName); !isPkg {
			t = t.or(st.exprTaint(sel.X))
		}
	}
	return t
}

func (st *fnState) defTaint(d def) taint {
	if st.busy[d.at] {
		return taint{}
	}
	st.busy[d.at] = true
	defer delete(st.busy, d.at)
	return st.exprTaint(d.rhs)
}

var asciiProducers = map[string]bool{
	"encoding/hex": true, "encoding/base64": true, "encoding/base32": true,
	"crypto/sha256": true, "crypto/sha1": true, "crypto/sha512": true, "crypto/md5": true,
	"hash/fnv": true, "hash/crc32": true,
}

var asciiFuncs = map[string]bool{
	"strconv.Quote": true, "strconv.QuoteToASCII": true, "strconv.Itoa": true,
	"strconv.FormatInt": true, "strconv.FormatUint": true, "strconv.FormatFloat": true,
	"strconv.FormatBool": true, "net/url.QueryEscape": true, "net/url.PathEscape": true,
}

func (st *fnState) callTaint(call *ast.CallExpr) taint {
	pass := st.c.pass
	if tv, ok := pass.TypesInfo.Types[call.Fun]; ok && tv.IsType() {
		if len(call.Args) == 1 {
			return st.exprTaint(call.Args[0])
		}
		return taint{}
	}
	if id, ok := ast.Unparen(call.Fun).(*ast.Ident); ok {
		if b, ok := pass.TypesInfo.Uses[id].(*types.Builtin); ok {
			if b.Name() == "append" {
				var t taint
				for _, a := range call.Args {
					t = t.or(st.exprTaint(a))
				}
				return t
			}
			return taint{}
		}
	}
	if sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr); ok {
		if src, ok := st.sourceCall(sel); ok {
			return src
		}
		if t, ok := st.builderTaint(call, sel); ok {
			return t
		}
		if t, ok := st.hostCallbackTaint(call, sel); ok {
			return t
		}
	}

	callees := st.c.callees(call)
	if len(callees) == 0 {
		return taint{}
	}
	var t taint
	for _, fn := range callees {
		t = t.or(st.throughCall(call, fn))
	}
	return t
}

func (st *fnState) builderTaint(call *ast.CallExpr, sel *ast.SelectorExpr) (taint, bool) {
	if sel.Sel.Name != "String" {
		return taint{}, false
	}
	id, ok := ast.Unparen(sel.X).(*ast.Ident)
	if !ok {
		return taint{}, false
	}
	v, ok := objOf(st.c.pass.TypesInfo, id).(*types.Var)
	if !ok || v.IsField() || !isBuilder(v.Type()) {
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
	typ := typeOf(st.c.pass, e)
	if typ == nil {
		return taint{}
	}
	basic, scalar := typ.Underlying().(*types.Basic)
	if !scalar || basic.Info()&types.IsInteger == 0 {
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
		if tv, ok := st.c.pass.TypesInfo.Types[x.Fun]; ok && tv.IsType() && len(x.Args) == 1 {
			return st.builderWriteTaint(x.Args[0], use, seen)
		}
	case *ast.Ident:
		v, ok := objOf(st.c.pass.TypesInfo, x).(*types.Var)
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
			if d.rangeOf != nil {
				r, ok := d.at.(*ast.RangeStmt)
				if ok {
					if value, ok := r.Value.(*ast.Ident); ok && objOf(st.c.pass.TypesInfo, value) == v {
						out = out.or(st.rangeTaint(d.rangeOf))
					}
				}
			} else {
				out = out.or(st.builderWriteTaint(d.rhs, d.at, seen))
			}
		}
		return out
	}
	return taint{}
}

func (st *fnState) resetBetween(v *types.Var, d def, call *ast.CallExpr) bool {
	for _, r := range st.resets[v] {
		if r.Pos() <= d.pos || r.End() > call.Pos() {
			continue
		}
		if !st.unconditionalTo(r, call) {
			continue
		}
		return true
	}
	return false
}

func (st *fnState) unconditionalTo(r, use ast.Node) bool {
	for p := st.parents[r]; p != nil; p = st.parents[p] {
		switch b := p.(type) {
		case *ast.IfStmt:
			if !contains(b, use) || !sameArm(b, r, use) {
				return false
			}
		case *ast.CaseClause, *ast.CommClause:
			if !contains(p, use) {
				return false
			}
		case *ast.SwitchStmt, *ast.TypeSwitchStmt, *ast.SelectStmt:
			if !contains(p, use) {
				return false
			}
		case *ast.ForStmt, *ast.RangeStmt:
			if !contains(p, use) {
				return false
			}
		case *ast.FuncLit:
			return false
		}
	}
	return true
}

func sameArm(b *ast.IfStmt, r, use ast.Node) bool {
	inBody := contains(b.Body, r)
	if inBody {
		return contains(b.Body, use)
	}
	if b.Else == nil {
		return false
	}
	return contains(b.Else, r) && contains(b.Else, use)
}

func isBuilder(t types.Type) bool {
	if p, ok := t.Underlying().(*types.Pointer); ok {
		t = p.Elem()
	}
	return astx.IsNamed(types.Unalias(t), "strings", "Builder")
}

func (st *fnState) hostCallbackTaint(call *ast.CallExpr, sel *ast.SelectorExpr) (taint, bool) {
	fv, ok := st.c.pass.TypesInfo.Uses[sel.Sel].(*types.Var)
	if !ok || !fv.IsField() {
		return taint{}, false
	}
	if _, ok := fv.Type().Underlying().(*types.Signature); !ok {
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
	var t taint
	for i, a := range call.Args {
		pi := i
		if sig.Variadic() && pi >= sig.Params().Len()-1 {
			pi = sig.Params().Len() - 1
		}
		if has(s.Return&^s.Check, pi) {
			t = t.or(st.exprTaint(a))
		}
	}
	if s.Source {
		t.src = true
	}
	return t
}

func requestCallback(sig *types.Signature) bool {
	req := false
	for i := range sig.Params().Len() {
		if isRequest(sig.Params().At(i).Type()) {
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

func (st *fnState) throughCall(call *ast.CallExpr, fn *types.Func) taint {
	sig := fn.Type().(*types.Signature)
	argTaint := func(mask uint64, all bool) taint {
		var t taint
		for i, a := range call.Args {
			pi := i
			if sig.Variadic() && pi >= sig.Params().Len()-1 {
				pi = sig.Params().Len() - 1
			}
			if all || has(mask, pi) {
				t = t.or(st.exprTaint(a))
			}
		}
		return t
	}
	if s := st.c.summaryOf(fn); s != nil {
		t := argTaint(s.Return&^s.Check, false)
		if s.Source {
			t.src = true
		}
		t = t.or(st.retFieldTaint(call, s.RetFields))
		return t
	}
	if fn.Pkg() == nil {
		return taint{}
	}
	path := fn.Pkg().Path()
	if strings.Contains(strings.SplitN(path, "/", 2)[0], ".") || asciiProducers[path] || asciiFuncs[path+"."+fn.Name()] {
		return taint{}
	}
	t := argTaint(0, true)
	if sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr); ok && sig.Recv() != nil {
		if _, isPkg := st.c.pass.TypesInfo.Uses[identOf(sel.X)].(*types.PkgName); !isPkg {
			t = t.or(st.exprTaint(sel.X))
		}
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
	recvT := typeOf(st.c.pass, sel.X)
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

func identOf(e ast.Expr) *ast.Ident {
	id, _ := ast.Unparen(e).(*ast.Ident)
	if id == nil {
		return &ast.Ident{}
	}
	return id
}

func (st *fnState) sourceCall(sel *ast.SelectorExpr) (taint, bool) {
	pass := st.c.pass
	recv := typeOf(pass, sel.X)
	if recv == nil {
		return taint{}, false
	}
	switch {
	case isRequest(recv):
		switch sel.Sel.Name {
		case "FormValue", "PostFormValue", "PathValue", "Referer", "UserAgent", "Cookie", "Cookies":
			return taint{src: true}, true
		}
	case astx.IsNamed(types.Unalias(recv), "net/url", "URL") || isPtrNamed(recv, "net/url", "URL"):
		if sel.Sel.Name == "Query" {
			if inner, ok := ast.Unparen(sel.X).(*ast.SelectorExpr); ok && isRequest(typeOf(pass, inner.X)) {
				return taint{src: true}, true
			}
			if id, ok := ast.Unparen(sel.X).(*ast.Ident); ok {
				if v, ok := objOf(pass.TypesInfo, id).(*types.Var); ok {
					for _, d := range st.defs[v] {
						if inner, ok := ast.Unparen(d.rhs).(*ast.SelectorExpr); ok && inner.Sel.Name == "URL" && isRequest(typeOf(pass, inner.X)) {
							return taint{src: true}, true
						}
					}
				}
			}
			return taint{}, true
		}
	}
	return taint{}, false
}

func (st *fnState) cookieFromRequest(e ast.Expr) bool {
	x := ast.Unparen(e)
	for {
		ix, ok := x.(*ast.IndexExpr)
		if !ok {
			break
		}
		x = ast.Unparen(ix.X)
	}
	if call, ok := x.(*ast.CallExpr); ok {
		sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
		if !ok {
			return false
		}
		_, isSrc := st.sourceCall(sel)
		return isSrc
	}
	id, ok := x.(*ast.Ident)
	if !ok {
		return false
	}
	v, ok := objOf(st.c.pass.TypesInfo, id).(*types.Var)
	if !ok {
		return false
	}
	for _, d := range st.defs[v] {
		rhs := d.rhs
		if d.rangeOf != nil {
			rhs = d.rangeOf
		}
		call, ok := ast.Unparen(rhs).(*ast.CallExpr)
		if !ok {
			continue
		}
		sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
		if !ok {
			continue
		}
		if _, isSrc := st.sourceCall(sel); isSrc {
			return true
		}
	}
	return false
}

func isCookie(t types.Type) bool {
	return isPtrNamed(t, "net/http", "Cookie") || astx.IsNamed(types.Unalias(t), "net/http", "Cookie")
}

func (st *fnState) vetted(v *types.Var, use ast.Node, after token.Pos) bool {
	body := st.fd.Body
	for _, cond := range dominance.EnclosingIfConds(use, st.parents, body) {
		if cond.Pos() < after {
			continue
		}
		if st.checksIn(cond, v) || allowListed(st.c.pass, cond, v, true) {
			return true
		}

	}
	for c, p := ast.Node(use), st.parents[use]; p != nil && p != body; c, p = p, st.parents[p] {
		cc, ok := p.(*ast.CaseClause)
		if !ok || len(cc.List) == 0 || !containsNode(cc.Body, c) {
			continue
		}
		if sw, ok := st.parents[st.parents[cc]].(*ast.SwitchStmt); ok && sw.Pos() >= after && isIdentOf(st.c.pass, sw.Tag, v) && allConst(st.c.pass, cc.List) {
			return true
		}
	}
	prefix := dominance.Prefix(use, st.parents, body)
	if st.membershipVetted(v, use, after, prefix) {
		return true
	}
	for _, stmts := range prefix {
		for _, s := range stmts {
			if s.Pos() < after {
				continue
			}
			if iff := dominance.IfStmtOf(s); iff != nil && iff.Cond != nil && dominance.Diverges(iff.Body) {
				if st.checksIn(iff.Cond, v) || allowListed(st.c.pass, iff.Cond, v, false) {
					return true
				}

			}
			if verdicts := st.keptCheckIn(s, v); len(verdicts) > 0 && st.verdictGates(verdicts, s, prefix, use) {
				return true
			}
		}
	}
	return false
}

func (st *fnState) membershipVetted(v *types.Var, use ast.Node, after token.Pos, prefix [][]ast.Stmt) bool {
	proves := func(iff *ast.IfStmt, holds bool) bool {
		check := func(lookup ast.Stmt) bool {
			verdict := st.commaOKLookup(lookup, v)
			if verdict == nil || lookup.Pos() < after {
				return false
			}
			for _, d := range st.defs[verdict] {
				if lookup.Pos() < d.pos && d.pos < iff.Cond.Pos() {
					return false
				}
			}
			return provesMembership(st.c.pass, iff.Cond, verdict, holds)
		}
		if check(iff.Init) {
			return true
		}
		for _, stmts := range dominance.Prefix(iff, st.parents, st.fd.Body) {
			for _, s := range stmts {
				if check(s) {
					return true
				}
			}
		}
		return false
	}
	for child, parent := use, st.parents[use]; parent != nil; child, parent = parent, st.parents[parent] {
		if iff, ok := parent.(*ast.IfStmt); ok && (child == iff.Body || child == iff.Else) && proves(iff, child == iff.Body) {
			return true
		}
	}
	for _, stmts := range prefix {
		for _, stmt := range stmts {
			if iff := dominance.IfStmtOf(stmt); iff != nil && dominance.Diverges(iff.Body) && proves(iff, false) {
				return true
			}
		}
	}
	return false
}

func provesMembership(pass *analysis.Pass, cond ast.Expr, verdict types.Object, holds bool) bool {
	switch e := ast.Unparen(cond).(type) {
	case *ast.Ident:
		return holds && pass.TypesInfo.Uses[e] == verdict
	case *ast.UnaryExpr:
		return e.Op == token.NOT && provesMembership(pass, e.X, verdict, !holds)
	case *ast.BinaryExpr:
		switch e.Op {
		case token.LAND, token.LOR:
			x := provesMembership(pass, e.X, verdict, holds)
			y := provesMembership(pass, e.Y, verdict, holds)
			if holds == (e.Op == token.LAND) {
				return x || y
			}
			return x && y
		case token.EQL, token.NEQ:
			for _, operands := range [][2]ast.Expr{{e.X, e.Y}, {e.Y, e.X}} {
				if value := pass.TypesInfo.Types[operands[1]].Value; value != nil && value.Kind() == constant.Bool {
					want := holds == (e.Op == token.EQL)
					return provesMembership(pass, operands[0], verdict, want == constant.BoolVal(value))
				}
			}
		}
	}
	return false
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
	if t := typeOf(st.c.pass, ix.X); t == nil {
		return nil
	} else if _, isMap := t.Underlying().(*types.Map); !isMap {
		return nil
	}
	id, ok := as.Lhs[1].(*ast.Ident)
	if !ok || id.Name == "_" {
		return nil
	}
	return objOf(st.c.pass.TypesInfo, id)
}

func mentionsAny(pass *analysis.Pass, e ast.Expr, objs []types.Object) bool {
	if len(objs) == 0 {
		return false
	}
	found := false
	ast.Inspect(e, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok && slices.Contains(objs, pass.TypesInfo.Uses[id]) {
			found = true
		}
		return !found
	})
	return found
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
	if found {
		return true
	}
	return utf8Check(st.c.pass, e, v) && nulCheck(st.c.pass, e, v)
}

func (st *fnState) keptCheckIn(s ast.Stmt, v *types.Var) []types.Object {
	switch x := s.(type) {
	case *ast.AssignStmt:
		for _, l := range x.Lhs {
			if id, ok := l.(*ast.Ident); ok && id.Name != "_" {
				for _, r := range x.Rhs {
					if call, ok := ast.Unparen(r).(*ast.CallExpr); ok && st.checkCall(call, v) {
						return []types.Object{objOf(st.c.pass.TypesInfo, id)}
					}
				}
			}
		}
	case *ast.IfStmt:
		if as, ok := x.Init.(*ast.AssignStmt); ok {
			return st.keptCheckIn(as, v)
		}
	}
	return nil
}

func (st *fnState) verdictGates(verdicts []types.Object, s ast.Stmt, stmts [][]ast.Stmt, use ast.Node) bool {
	for _, cond := range dominance.EnclosingIfConds(use, st.parents, st.fd.Body) {
		if mentionsAny(st.c.pass, cond, verdicts) {
			return true
		}
	}
	for _, list := range stmts {
		for _, t := range list {
			if t.Pos() < s.Pos() {
				continue
			}
			iff := dominance.IfStmtOf(t)
			if iff == nil || iff.Cond == nil || !dominance.Diverges(iff.Body) {
				continue
			}
			if mentionsAny(st.c.pass, iff.Cond, verdicts) {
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
	if utf8Check(pass, body, v) && nulCheck(pass, body, v) {
		return true
	}
	if asciiWalk(pass, body, v) {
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
		if q := qualified(pass, call.Fun); (q == "unicode/utf8.ValidString" || q == "unicode/utf8.Valid") && len(call.Args) == 1 && isIdentOf(pass, call.Args[0], v) {
			found = true
		}
		return true
	})
	return found
}

func nulCheck(pass *analysis.Pass, n ast.Node, v *types.Var) bool {
	bytesOfV := map[types.Object]bool{}
	ast.Inspect(n, func(m ast.Node) bool {
		if as, ok := m.(*ast.AssignStmt); ok && len(as.Lhs) == len(as.Rhs) {
			for i, l := range as.Lhs {
				if id, ok := l.(*ast.Ident); ok && indexOf(pass, as.Rhs[i], v) {
					bytesOfV[objOf(pass.TypesInfo, id)] = true
				}
			}
		}
		return true
	})
	isByte := func(e ast.Expr) bool {
		if indexOf(pass, e, v) {
			return true
		}
		id, ok := ast.Unparen(e).(*ast.Ident)
		return ok && bytesOfV[pass.TypesInfo.Uses[id]]
	}
	found := false
	ast.Inspect(n, func(m ast.Node) bool {
		if found {
			return false
		}
		switch x := m.(type) {
		case *ast.CallExpr:
			q := qualified(pass, x.Fun)
			if !strings.HasPrefix(q, "strings.") && !strings.HasPrefix(q, "bytes.") || len(x.Args) != 2 || !isIdentOf(pass, x.Args[0], v) {
				return true
			}
			tv := pass.TypesInfo.Types[x.Args[1]]
			if tv.Value == nil {
				return true
			}
			switch tv.Value.Kind() {
			case constant.Int:
				if n, ok := constant.Int64Val(tv.Value); ok && n == 0 {
					found = true
				}
			case constant.String:
				if strings.Contains(constant.StringVal(tv.Value), "\x00") {
					found = true
				}
			}
		case *ast.BinaryExpr:
			if (x.Op == token.EQL || x.Op == token.NEQ) && (isByte(x.X) && isZero(pass, x.Y) || isByte(x.Y) && isZero(pass, x.X)) {
				found = true
			}
		}
		return true
	})
	return found
}

func asciiWalk(pass *analysis.Pass, n ast.Node, v *types.Var) bool {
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
	if !walks {
		return false
	}
	var upper, lower bool
	ast.Inspect(n, func(m ast.Node) bool {
		b, ok := m.(*ast.BinaryExpr)
		if !ok {
			return true
		}
		op, k, ok := constOperand(pass, b)
		if !ok {
			return true
		}
		switch op {
		case token.GTR:
			upper = upper || (k >= 0x7e && k <= 0x7f)
		case token.GEQ:
			upper = upper || (k >= 0x7f && k <= 0x80)
		case token.LSS:
			lower = lower || (k >= 1 && k <= 0x21)
		case token.LEQ:
			lower = lower || (k >= 0 && k <= 0x20)
		case token.EQL:
			lower = lower || k == 0
		}
		return true
	})
	return upper && lower
}

func constOperand(pass *analysis.Pass, b *ast.BinaryExpr) (token.Token, int64, bool) {
	if v := pass.TypesInfo.Types[b.Y].Value; v != nil && pass.TypesInfo.Types[b.X].Value == nil {
		if n, ok := constant.Int64Val(constant.ToInt(v)); ok {
			return b.Op, n, true
		}
	}
	if v := pass.TypesInfo.Types[b.X].Value; v != nil && pass.TypesInfo.Types[b.Y].Value == nil {
		if n, ok := constant.Int64Val(constant.ToInt(v)); ok {
			return flip(b.Op), n, true
		}
	}
	return 0, 0, false
}

func flip(op token.Token) token.Token {
	switch op {
	case token.LSS:
		return token.GTR
	case token.GTR:
		return token.LSS
	case token.LEQ:
		return token.GEQ
	case token.GEQ:
		return token.LEQ
	}
	return op
}

func indexOf(pass *analysis.Pass, e ast.Expr, v *types.Var) bool {
	ix, ok := ast.Unparen(e).(*ast.IndexExpr)
	return ok && isIdentOf(pass, ix.X, v)
}

func isZero(pass *analysis.Pass, e ast.Expr) bool {
	tv := pass.TypesInfo.Types[e]
	if tv.Value == nil {
		return false
	}
	n, ok := constant.Int64Val(constant.ToInt(tv.Value))
	return ok && n == 0
}

func allowListed(pass *analysis.Pass, cond ast.Expr, v *types.Var, enclosing bool) bool {
	negated := map[ast.Expr]bool{}
	ast.Inspect(cond, func(n ast.Node) bool {
		if u, ok := n.(*ast.UnaryExpr); ok && u.Op == token.NOT {
			negated[ast.Unparen(u.X)] = true
		}
		return true
	})
	member := func(e ast.Expr) bool { return negated[e] != enclosing }
	found := false
	ast.Inspect(cond, func(n ast.Node) bool {
		if found {
			return false
		}
		switch x := n.(type) {
		case *ast.BinaryExpr:
			want := token.EQL
			if !enclosing {
				want = token.NEQ
			}
			if x.Op == want {
				if isIdentOf(pass, x.X, v) && isConstString(pass, x.Y) || isIdentOf(pass, x.Y, v) && isConstString(pass, x.X) {
					found = true
				}
			}
		case *ast.IndexExpr:
			if t := typeOf(pass, x.X); t != nil {
				if _, isMap := t.Underlying().(*types.Map); isMap && isIdentOf(pass, x.Index, v) && member(x) {
					found = true
				}
			}
		case *ast.CallExpr:
			if q := qualified(pass, x.Fun); q == "slices.Contains" && len(x.Args) == 2 && isIdentOf(pass, x.Args[1], v) && member(x) {
				found = true
			}
		}
		return true
	})
	return found
}

func isConstString(pass *analysis.Pass, e ast.Expr) bool {
	tv := pass.TypesInfo.Types[e]
	return tv.Value != nil && tv.Value.Kind() == constant.String && constant.StringVal(tv.Value) != ""
}

func allConst(pass *analysis.Pass, list []ast.Expr) bool {
	return !slices.ContainsFunc(list, func(e ast.Expr) bool { return !isConstString(pass, e) })
}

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

func qualified(pass *analysis.Pass, fun ast.Expr) string {
	sel, ok := ast.Unparen(fun).(*ast.SelectorExpr)
	if !ok {
		return ""
	}
	fn, ok := pass.TypesInfo.Uses[sel.Sel].(*types.Func)
	if !ok || fn.Pkg() == nil {
		return ""
	}
	return fn.Pkg().Path() + "." + fn.Name()
}

func typeOf(pass *analysis.Pass, e ast.Expr) types.Type {
	if tv, ok := pass.TypesInfo.Types[e]; ok {
		return tv.Type
	}
	if id, ok := e.(*ast.Ident); ok {
		if o := objOf(pass.TypesInfo, id); o != nil {
			return o.Type()
		}
	}
	return nil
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
	case *types.Array:
		return false
	case *types.Map:
		return stringish(u.Elem())
	case *types.Interface:
		return u.Empty()
	case *types.Pointer:
		if b, ok := u.Elem().Underlying().(*types.Basic); ok {
			return b.Info()&types.IsString != 0
		}
	}
	return false
}

func isEmptyInterface(t types.Type) bool {
	i, ok := t.Underlying().(*types.Interface)
	return ok && i.Empty()
}

func isRequest(t types.Type) bool {
	return isPtrNamed(t, "net/http", "Request")
}

func isPtrNamed(t types.Type, pkg, name string) bool {
	if t == nil {
		return false
	}
	p, ok := t.(*types.Pointer)
	return ok && astx.IsNamed(types.Unalias(p.Elem()), pkg, name)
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
	info := st.c.pass.TypesInfo
	strct, ok := typeOf(st.c.pass, lit).Underlying().(*types.Struct)
	if !ok {
		return
	}
	for i, el := range lit.Elts {
		if kv, ok := el.(*ast.KeyValueExpr); ok {
			if id, ok := kv.Key.(*ast.Ident); ok {
				if fv, ok := info.Uses[id].(*types.Var); ok && fv.IsField() {
					st.fieldWrite(fv, kv.Value)
				}
			}
			continue
		}
		if i < strct.NumFields() {
			st.fieldWrite(strct.Field(i), el)
		}
	}
}

func (st *fnState) assignFields(as *ast.AssignStmt) {
	if len(as.Lhs) != len(as.Rhs) {
		return
	}
	info := st.c.pass.TypesInfo
	for i, l := range as.Lhs {
		sx, ok := ast.Unparen(l).(*ast.SelectorExpr)
		if !ok {
			continue
		}
		sel, ok := info.Selections[sx]
		if !ok || sel.Kind() != types.FieldVal {
			continue
		}
		fv, _ := sel.Obj().(*types.Var)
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
				pi := i
				if csig.Variadic() && pi >= csig.Params().Len()-1 {
					pi = csig.Params().Len() - 1
				}
				if has(pf.mask, pi) {
					st.fieldWrite(pf.field, a)
				}
			}
		}
	}
}
