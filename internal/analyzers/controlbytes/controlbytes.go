// Package controlbytes reports a request-derived string that reaches a
// log, span-attribute, header, SMTP, Detail or redirect sink with no
// control-byte scrub, and a value tested for emptiness before it is
// stripped. Request paths and headers arrive percent-decoded, so CR, LF,
// ESC and NUL in them forge log lines and header values. Scrub or escape
// at the sink, encode every C0 byte and DEL in a Location, and strip
// before testing for emptiness.
package controlbytes

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"regexp"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/astx"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/dominance"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/httpshape"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/logsink"
)

var Analyzer = &analysis.Analyzer{
	Name: "controlbytes",
	Doc:  "report request-derived strings reaching log/span/header sinks without a control-byte scrub",
	Run:  run,
}

var (
	scrubName     = regexp.MustCompile(`(?i)scrub|sanitiz|escape|quote|redact|encode`)
	validatorName = regexp.MustCompile(`(?i)valid|allow|permit|accept|match|safe`)
	stripName     = regexp.MustCompile(`(?i)strip|scrub|sanitiz|remove|drop`)
	encoderName   = regexp.MustCompile(`(?i)escape|quote|encode`)
)

func scrubTrusted(name string) bool { return scrubName.MatchString(name) }

func isStdlibNormalizer(pass *analysis.Pass, sel *ast.SelectorExpr) bool {
	p := astx.PkgPathOf(pass, sel)
	return p == "path" || p == "path/filepath"
}

type passEnv struct {
	pass     *analysis.Pass
	decls    map[*types.Func]*ast.FuncDecl
	carrying map[*types.Named]map[string]bool
	sinks    []sink
}

func run(pass *analysis.Pass) (any, error) {
	env := &passEnv{
		pass:  pass,
		decls: astx.FuncDecls(pass),
		sinks: buildSinks(pass),
	}
	env.carrying = env.carryingStructs()
	for _, f := range astx.ProdFiles(pass) {
		checkGuardThenScrub(pass, f)
		env.checkFileDecls(f)
	}
	return nil, nil
}

func (e *passEnv) checkFileDecls(f *ast.File) {
	for _, d := range f.Decls {
		switch d := d.(type) {
		case *ast.FuncDecl:
			if d.Body != nil {
				e.checkBody(d.Body, nil)
			}
		case *ast.GenDecl:
			e.checkGenDeclLits(d)
		}
	}
}

func (e *passEnv) checkGenDeclLits(d *ast.GenDecl) {
	for _, spec := range d.Specs {
		vs, ok := spec.(*ast.ValueSpec)
		if !ok {
			continue
		}
		for _, val := range vs.Values {
			if lit, ok := val.(*ast.FuncLit); ok {
				e.checkBody(lit.Body, nil)
			}
		}
	}
}

func (e *passEnv) checkBody(body *ast.BlockStmt, parent *taint) {
	t := e.newTaint(body, parent)
	guards := testedValues(e.pass, body, t)
	for _, stmt := range body.List {
		e.walkStmt(t, guards, stmt)
	}
}

func (e *passEnv) walkStmt(t *taint, guards map[types.Object][]guard, stmt ast.Stmt) {
	ast.Inspect(stmt, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.FuncLit:
			e.checkBody(x.Body, t)
			return false
		case *ast.KeyValueExpr:
			if id, ok := x.Key.(*ast.Ident); ok && id.Name == "Detail" {
				checkDetailValue(e.pass, t, guards, x.Value, x.Pos())
			}
		case *ast.AssignStmt:
			e.checkDetailAssign(t, guards, x)
		case *ast.CallExpr:
			e.checkSinkCall(t, guards, x)
		}
		return true
	})
}

func (e *passEnv) checkDetailAssign(t *taint, guards map[types.Object][]guard, as *ast.AssignStmt) {
	for _, lhs := range as.Lhs {
		if sel, ok := ast.Unparen(lhs).(*ast.SelectorExpr); ok && sel.Sel.Name == "Detail" {
			checkDetailValue(e.pass, t, guards, ast.Unparen(as.Rhs[0]), as.Pos())
		}
	}
}

func (e *passEnv) checkSinkCall(t *taint, guards map[types.Object][]guard, call *ast.CallExpr) {
	for _, s := range e.sinks {
		if !s.matches(t, call) {
			continue
		}
		if e.sinkArgTainted(t, guards, s, call) {
			e.pass.Reportf(call.Pos(),
				"controlbytes: request-derived value reaches %s unscrubbed; C0/DEL bytes forge log lines and header values (scrub or escape at the sink)",
				s.diagnosticName(e.pass, call))
		}
	}
}

func (e *passEnv) sinkArgTainted(t *taint, guards map[types.Object][]guard, s sink, call *ast.CallExpr) bool {
	for _, arg := range s.args(call) {
		if id, ok := ast.Unparen(arg).(*ast.Ident); ok && testedAt(guards[e.pass.TypesInfo.ObjectOf(id)], call.Pos()) {
			continue
		}
		t.location = s.location || locationHeaderSet(e.pass, s, call)
		tainted := t.source(arg) || (s.seam && t.sourceSeam(arg))
		t.location = false
		if tainted {
			return true
		}
	}
	return false
}

type guard struct {
	pos, end token.Pos
}

func testedAt(gs []guard, pos token.Pos) bool {
	for _, g := range gs {
		if g.pos < pos && (g.end == 0 || pos < g.end) {
			return true
		}
	}
	return false
}

func testedValues(pass *analysis.Pass, body *ast.BlockStmt, provenance *taint) map[types.Object][]guard {
	out := map[types.Object][]guard{}
	dropped := droppedVerdicts(pass, body)
	ast.Inspect(body, func(n ast.Node) bool {
		collectGuards(out, pass, dropped, n)
		return true
	})
	closeGuardsAtRebinds(pass, body, provenance, out)
	return out
}

func collectGuards(out map[types.Object][]guard, pass *analysis.Pass, dropped map[*ast.CallExpr]bool, n ast.Node) {
	switch x := n.(type) {
	case *ast.CallExpr:
		markValidatorArgs(out, pass, dropped, x)
	case *ast.IfStmt:
		markMembership(out, pass, x.Cond, x.Body.End())
		markNegatedDenial(out, pass, x)
	case *ast.CaseClause:
		for _, e := range x.List {
			markMembership(out, pass, e, x.End())
		}
	}
}

func markValidatorArgs(out map[types.Object][]guard, pass *analysis.Pass, dropped map[*ast.CallExpr]bool, call *ast.CallExpr) {
	name := astx.CalleeName(ast.Unparen(call.Fun))
	if !validatorName.MatchString(name) || dropped[call] {
		return
	}
	for _, a := range call.Args {
		if id, ok := ast.Unparen(a).(*ast.Ident); ok {
			if obj := pass.TypesInfo.ObjectOf(id); obj != nil {
				out[obj] = append(out[obj], guard{pos: call.Pos()})
			}
		}
	}
}

func closeGuardsAtRebinds(pass *analysis.Pass, body *ast.BlockStmt, provenance *taint, out map[types.Object][]guard) {
	topLevel := map[ast.Stmt]bool{}
	for _, st := range body.List {
		topLevel[st] = true
	}
	ast.Inspect(body, func(n ast.Node) bool {
		if _, ok := n.(*ast.FuncLit); ok {
			return false
		}
		if a, ok := n.(*ast.AssignStmt); ok && !topLevel[a] {
			closeNestedAssignGuards(pass, provenance, out, a)
		}
		return true
	})
	for _, st := range body.List {
		for _, id := range topLevelBoundIdents(st) {
			endGuardsAt(pass, out, id)
		}
	}
}

func closeNestedAssignGuards(pass *analysis.Pass, provenance *taint, out map[types.Object][]guard, a *ast.AssignStmt) {
	for _, lhs := range a.Lhs {
		if id, ok := lhs.(*ast.Ident); ok && id.Name != "_" && readsRequest(provenance, a.Rhs, pass.TypesInfo.ObjectOf(id)) {
			endGuardsAt(pass, out, id)
		}
	}
}

func topLevelBoundIdents(st ast.Stmt) []*ast.Ident {
	switch a := st.(type) {
	case *ast.AssignStmt:
		return assignLHSIdents(a)
	case *ast.DeclStmt:
		return varDeclNames(a)
	}
	return nil
}

func assignLHSIdents(a *ast.AssignStmt) []*ast.Ident {
	var idents []*ast.Ident
	for _, lhs := range a.Lhs {
		if id, ok := lhs.(*ast.Ident); ok && id.Name != "_" {
			idents = append(idents, id)
		}
	}
	return idents
}

func varDeclNames(d *ast.DeclStmt) []*ast.Ident {
	gd, ok := d.Decl.(*ast.GenDecl)
	if !ok || gd.Tok != token.VAR {
		return nil
	}
	var idents []*ast.Ident
	for _, spec := range gd.Specs {
		if vs, ok := spec.(*ast.ValueSpec); ok {
			idents = append(idents, vs.Names...)
		}
	}
	return idents
}

func endGuardsAt(pass *analysis.Pass, out map[types.Object][]guard, id *ast.Ident) {
	obj := pass.TypesInfo.ObjectOf(id)
	if obj == nil {
		return
	}
	gs := out[obj]
	for i, g := range gs {
		if id.Pos() > g.pos && (g.end == 0 || id.Pos() < g.end) {
			gs[i].end = id.Pos()
		}
	}
}

func readsRequest(provenance *taint, exprs []ast.Expr, self types.Object) bool {
	for _, e := range exprs {
		if provenance.orig(e, map[types.Object]bool{self: true}, 0) {
			return true
		}
	}
	return false
}

func droppedVerdicts(pass *analysis.Pass, body *ast.BlockStmt) map[*ast.CallExpr]bool {
	out := map[*ast.CallExpr]bool{}
	for c := range astx.DiscardedCalls(body) {
		if t, ok := pass.TypesInfo.TypeOf(c).(*types.Tuple); ok && t.Len() == 0 {
			continue
		}
		out[c] = true
	}
	return out
}

func markMembership(out map[types.Object][]guard, pass *analysis.Pass, cond ast.Expr, end token.Pos) {
	if cond == nil {
		return
	}
	ast.Inspect(cond, func(n ast.Node) bool {
		if idx, ok := n.(*ast.IndexExpr); ok {
			recordMapIndexGuard(out, pass, idx, end)
		}
		return true
	})
}

func recordMapIndexGuard(out map[types.Object][]guard, pass *analysis.Pass, idx *ast.IndexExpr, end token.Pos) {
	id, ok := idx.Index.(*ast.Ident)
	if !ok {
		return
	}
	if _, isMap := astx.MapUnderlying(pass, idx.X); isMap {
		if obj := pass.TypesInfo.ObjectOf(id); obj != nil {
			out[obj] = append(out[obj], guard{pos: idx.Pos(), end: end})
		}
	}
}

func markNegatedDenial(out map[types.Object][]guard, pass *analysis.Pass, ifst *ast.IfStmt) {
	if ifst.Body == nil || !containsDenialExit(ifst.Body) {
		return
	}
	u, ok := ast.Unparen(ifst.Cond).(*ast.UnaryExpr)
	if !ok || u.Op != token.NOT {
		return
	}
	cond := ast.Unparen(u.X)
	idx := initMapLookup(pass, ifst.Init, cond)
	if idx == nil {
		idx, _ = cond.(*ast.IndexExpr)
	}
	if idx != nil {
		recordMapIndexGuard(out, pass, idx, 0)
	}
}

func initMapLookup(pass *analysis.Pass, init ast.Stmt, cond ast.Expr) *ast.IndexExpr {
	as, ok := init.(*ast.AssignStmt)
	if !ok || len(as.Lhs) != 2 || len(as.Rhs) != 1 {
		return nil
	}
	idx, ok := ast.Unparen(as.Rhs[0]).(*ast.IndexExpr)
	if !ok {
		return nil
	}
	okID, ok1 := as.Lhs[1].(*ast.Ident)
	id, ok2 := cond.(*ast.Ident)
	if ok1 && ok2 && pass.TypesInfo.ObjectOf(id) == pass.TypesInfo.ObjectOf(okID) {
		return idx
	}
	return nil
}

func containsDenialExit(body *ast.BlockStmt) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.ReturnStmt:
			found = true
		case *ast.CallExpr:
			if id, ok := ast.Unparen(x.Fun).(*ast.Ident); ok && id.Name == "panic" {
				found = true
			}
		}
		return !found
	})
	return found
}

func (e *passEnv) carryingStructs() map[*types.Named]map[string]bool {
	carrying := map[*types.Named]map[string]bool{}
	for _, f := range astx.ProdFiles(e.pass) {
		for _, fn := range astx.AllFuncs(f) {
			e.scanCarryingBody(astx.BodyOf(fn), carrying)
		}
	}
	return carrying
}

func (e *passEnv) scanCarryingBody(body *ast.BlockStmt, carrying map[*types.Named]map[string]bool) {
	t := e.newTaint(body, nil)
	t.carryingPass = true
	ast.Inspect(body, func(n ast.Node) bool {
		if lit, ok := n.(*ast.CompositeLit); ok {
			e.recordCarryingLit(t, lit, carrying)
		}
		return true
	})
}

func (e *passEnv) recordCarryingLit(t *taint, lit *ast.CompositeLit, carrying map[*types.Named]map[string]bool) {
	named, ok := e.pass.TypesInfo.TypeOf(lit).(*types.Named)
	if !ok || named.Obj() == nil || named.Obj().Pkg() != e.pass.Pkg {
		return
	}
	if _, isStruct := named.Underlying().(*types.Struct); !isStruct {
		return
	}
	for _, elt := range lit.Elts {
		kv, ok := elt.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		key, ok := kv.Key.(*ast.Ident)
		if !ok || !t.source(kv.Value) {
			continue
		}
		if carrying[named] == nil {
			carrying[named] = map[string]bool{}
		}
		carrying[named][key.Name] = true
	}
}

type sink struct {
	name     string
	matches  func(t *taint, call *ast.CallExpr) bool
	args     func(call *ast.CallExpr) []ast.Expr
	seam     bool
	location bool
}

func (s sink) diagnosticName(pass *analysis.Pass, call *ast.CallExpr) string {
	if s.name == logsink.SlogLevels {
		if sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr); ok && pass.TypesInfo.Selections[sel] != nil {
			return "logger.Debug/Info/Warn/Error key-value"
		}
	}
	return s.name
}

func buildSinks(pass *analysis.Pass) []sink {
	shapes := logsink.ForPass(pass)
	out := make([]sink, 0, len(shapes)+len(messageSinks))
	for _, s := range shapes {
		out = append(out, sink{
			name:    s.Name,
			matches: func(t *taint, call *ast.CallExpr) bool { return s.Matches(t.pass, call) },
			args:    s.Args,
		})
	}
	return append(out, messageSinks...)
}

var messageSinks = []sink{
	{
		name: "attribute.String",
		matches: func(t *taint, call *ast.CallExpr) bool {
			return astx.PkgFuncName(t.pass, ast.Unparen(call.Fun)) == "attribute.String"
		},
		args: logsink.ValueArg1,
	},
	{
		name: "http.Header.Set/Add",
		matches: func(t *taint, call *ast.CallExpr) bool {
			sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
			if !ok || (sel.Sel.Name != "Set" && sel.Sel.Name != "Add") {
				return false
			}
			s, ok := t.pass.TypesInfo.Selections[sel]
			return ok && astx.IsNamed(astx.Deref(s.Recv()), "net/http", "Header") && !t.outboundHeaderMap(sel.X)
		},
		args: logsink.ValueArg1,
	},
	{
		name: "smtp.Client.Mail/Rcpt",
		seam: true,
		matches: func(t *taint, call *ast.CallExpr) bool {
			sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
			if !ok || (sel.Sel.Name != "Mail" && sel.Sel.Name != "Rcpt") {
				return false
			}
			s, ok := t.pass.TypesInfo.Selections[sel]
			return ok && astx.IsNamed(astx.Deref(s.Recv()), "net/smtp", "Client")
		},
		args: firstArgSlice,
	},
	{
		name: "message header-line write",
		seam: true,
		matches: func(t *taint, call *ast.CallExpr) bool {
			sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
			if !ok || (sel.Sel.Name != "WriteString" && sel.Sel.Name != "Write") || len(call.Args) == 0 {
				return false
			}
			s, ok := t.pass.TypesInfo.Selections[sel]
			if !ok {
				return false
			}
			recv := astx.Deref(s.Recv())
			return (astx.IsNamed(recv, "strings", "Builder") || astx.IsNamed(recv, "bytes", "Buffer")) && headerShaped(call.Args[0])
		},
		args: firstArgSlice,
	},
	{
		name:     "http.Redirect Location",
		location: true,
		matches: func(t *taint, call *ast.CallExpr) bool {
			return astx.QualifiedFunc(t.pass, call.Fun) == "net/http.Redirect"
		},
		args: func(call *ast.CallExpr) []ast.Expr {
			if len(call.Args) >= 3 {
				return call.Args[2:3]
			}
			return nil
		},
	},
}

func firstArgSlice(call *ast.CallExpr) []ast.Expr {
	if len(call.Args) >= 1 {
		return call.Args[:1]
	}
	return nil
}

func checkDetailValue(pass *analysis.Pass, t *taint, guards map[types.Object][]guard, val ast.Expr, pos token.Pos) {
	if id, ok := ast.Unparen(val).(*ast.Ident); ok && testedAt(guards[pass.TypesInfo.ObjectOf(id)], pos) {
		return
	}
	if t.source(val) {
		pass.Reportf(val.Pos(),
			"controlbytes: request-derived value reaches the Detail diagnostic field unscrubbed; C0/DEL bytes forge log lines and header values (scrub or escape at the sink)")
	}
}

func headerShaped(e ast.Expr) bool {
	crlf, colon := false, false
	var walk func(ast.Expr)
	walk = func(e ast.Expr) {
		if be, ok := ast.Unparen(e).(*ast.BinaryExpr); ok && be.Op == token.ADD {
			walk(be.X)
			walk(be.Y)
			return
		}
		if lit, ok := ast.Unparen(e).(*ast.BasicLit); ok && lit.Kind == token.STRING {
			crlf = crlf || strings.Contains(lit.Value, "\\r\\n") || strings.Contains(lit.Value, "\r\n")
			colon = colon || strings.Contains(lit.Value, ":")
		}
	}
	walk(e)
	return crlf && colon
}

type taint struct {
	*passEnv
	seamWide     bool
	carryingPass bool
	location     bool
	bind         map[types.Object][]ast.Expr
}

func bindable(t types.Type) bool {
	return carriesStrings(t) || httpshape.IsRequest(t) || astx.IsNamed(astx.Deref(t), "net/http", "Cookie")
}

func (e *passEnv) newTaint(body *ast.BlockStmt, parent *taint) *taint {
	t := &taint{passEnv: e, bind: map[types.Object][]ast.Expr{}}
	if parent != nil {
		for obj, exprs := range parent.bind {
			t.bind[obj] = append([]ast.Expr(nil), exprs...)
		}
	}
	ast.Inspect(body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.AssignStmt:
			t.bindAssign(x)
		case *ast.RangeStmt:
			t.bindRange(x)
		case *ast.FuncLit:
			return false
		}
		return true
	})
	return t
}

func (t *taint) bindRange(rs *ast.RangeStmt) {
	for _, e := range []ast.Expr{rs.Key, rs.Value} {
		id := rangeIdent(e)
		if id == nil {
			continue
		}
		obj, ok := t.pass.TypesInfo.ObjectOf(id).(*types.Var)
		if ok && (carriesStrings(obj.Type()) || t.samePackageStruct(obj.Type()) || isCookieType(obj.Type())) {
			t.bind[obj] = append(t.bind[obj], rs.X)
		}
	}
}

func (t *taint) bindAssign(assign *ast.AssignStmt) {
	if len(assign.Lhs) == len(assign.Rhs) {
		for i, lhs := range assign.Lhs {
			t.bindPair(lhs, assign.Rhs[i], true)
		}
		return
	}
	if len(assign.Lhs) > 1 && len(assign.Rhs) == 1 {
		for _, lhs := range assign.Lhs {
			t.bindPair(lhs, assign.Rhs[0], false)
		}
	}
}

func (t *taint) bindPair(lhs, rhs ast.Expr, allowStructOrRecover bool) {
	id, ok := lhs.(*ast.Ident)
	if !ok {
		return
	}
	obj, ok := t.pass.TypesInfo.ObjectOf(id).(*types.Var)
	if !ok {
		return
	}
	if bindable(obj.Type()) || (allowStructOrRecover && (astx.IsRecover(t.pass, rhs) || t.samePackageStruct(obj.Type()))) {
		t.bind[obj] = append(t.bind[obj], rhs)
	}
}

func rangeIdent(e ast.Expr) *ast.Ident {
	if e == nil {
		return nil
	}
	id, ok := ast.Unparen(e).(*ast.Ident)
	if !ok || id.Name == "_" {
		return nil
	}
	return id
}

func (t *taint) source(e ast.Expr) bool { return t.orig(e, map[types.Object]bool{}, 0) }

func (t *taint) sourceSeam(e ast.Expr) bool {
	saved := t.seamWide
	t.seamWide = true
	defer func() { t.seamWide = saved }()
	return t.orig(e, map[types.Object]bool{}, 0)
}

func (t *taint) orig(e ast.Expr, seen map[types.Object]bool, depth int) bool {
	if depth > 24 {
		return false
	}
	switch x := ast.Unparen(e).(type) {
	case *ast.Ident:
		return t.origIdent(x, seen, depth)
	case *ast.CallExpr:
		return t.origCall(x, seen, depth)
	case *ast.BinaryExpr:
		return t.orig(x.X, seen, depth+1) || t.orig(x.Y, seen, depth+1)
	case *ast.SelectorExpr:
		return t.origSelector(x, seen, depth)
	case *ast.CompositeLit:
		return t.origAny(x.Elts, seen, depth)
	case *ast.KeyValueExpr:
		return t.orig(x.Value, seen, depth+1)
	case *ast.IndexExpr:
		return t.orig(x.X, seen, depth+1)
	case *ast.TypeAssertExpr:
		return t.orig(x.X, seen, depth+1)
	case *ast.UnaryExpr:
		return t.orig(x.X, seen, depth+1)
	}
	return false
}

func (t *taint) origIdent(id *ast.Ident, seen map[types.Object]bool, depth int) bool {
	obj := t.pass.TypesInfo.ObjectOf(id)
	if obj == nil || seen[obj] {
		return false
	}
	if isChildOutputParam(obj) {
		return true
	}
	seen[obj] = true
	return t.origAny(t.bind[obj], seen, depth)
}

func (t *taint) origAny(exprs []ast.Expr, seen map[types.Object]bool, depth int) bool {
	for _, expr := range exprs {
		if t.orig(expr, seen, depth+1) {
			return true
		}
	}
	return false
}

func (t *taint) origCall(call *ast.CallExpr, seen map[types.Object]bool, depth int) bool {
	if (t.carryingPass && astx.IsRecover(t.pass, call)) || isRequestSourceCall(t.pass, call) {
		return true
	}
	if t.callCleared(call, seen, depth) {
		return false
	}
	if sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr); ok && astx.PkgPathOf(t.pass, sel) == "" {
		if !t.structPayload(sel.X) && t.orig(sel.X, seen, depth+1) {
			return true
		}
	}
	for _, arg := range call.Args {
		if !t.structPayload(arg) && t.orig(arg, seen, depth+1) {
			return true
		}
	}
	return false
}

func (t *taint) origSelector(sel *ast.SelectorExpr, seen map[types.Object]bool, depth int) bool {
	if isRequestSelector(t.pass, sel) || (sel.Sel.Name == "Value" && t.cookieValue(sel.X)) || t.seamField(sel) {
		return true
	}
	return t.orig(sel.X, seen, depth+1)
}

func (t *taint) callCleared(call *ast.CallExpr, seen map[types.Object]bool, depth int) bool {
	local := make(map[types.Object]bool, len(seen))
	for obj := range seen {
		local[obj] = true
	}
	fn, trustPkg := t.resolveCallScrub(call)
	if trustPkg {
		return true
	}
	if fn == nil {
		return false
	}
	decl := t.decls[fn.Origin()]
	if decl == nil {
		return scrubTrusted(fn.Name())
	}
	sig := fn.Signature()
	if decl.Body == nil || (sig.Variadic() && call.Ellipsis.IsValid()) {
		return false
	}
	return t.allTaintedArgsCleared(call.Args, decl, sig.Params(), local, depth)
}

// funcOrScrubValue returns obj as a function; a func value, which has no body to read, is trusted by its name.
func funcOrScrubValue(obj types.Object) (*types.Func, bool) {
	if fn, ok := obj.(*types.Func); ok {
		return fn, false
	}
	return nil, obj != nil && scrubTrusted(obj.Name())
}

func (t *taint) resolveCallScrub(call *ast.CallExpr) (*types.Func, bool) {
	switch fun := ast.Unparen(call.Fun).(type) {
	case *ast.Ident:
		return funcOrScrubValue(t.pass.TypesInfo.ObjectOf(fun))
	case *ast.SelectorExpr:
		if sel, ok := t.pass.TypesInfo.Selections[fun]; ok {
			return funcOrScrubValue(sel.Obj())
		}
		if scrubTrusted(fun.Sel.Name) && !isStdlibNormalizer(t.pass, fun) {
			return nil, true
		}
	}
	return nil, false
}

func (t *taint) allTaintedArgsCleared(args []ast.Expr, decl *ast.FuncDecl, params *types.Tuple, seen map[types.Object]bool, depth int) bool {
	any := false
	for i, arg := range args {
		if !t.orig(arg, seen, depth+1) {
			continue
		}
		any = true
		if i >= params.Len() || !t.paramClears(decl, params.At(i)) {
			return false
		}
	}
	return any
}

func (t *taint) paramClears(decl *ast.FuncDecl, p *types.Var) bool {
	if !astx.IsString(p.Type()) {
		return false
	}
	if !(t.c0FilterBody(decl, p) || t.returnsScrubOf(decl, p)) {
		return false
	}
	return !t.location || !t.exemptsC0(decl.Body, 0)
}

func locationHeaderSet(pass *analysis.Pass, s sink, call *ast.CallExpr) bool {
	if s.name != "http.Header.Set/Add" || len(call.Args) < 1 {
		return false
	}
	k, ok := astx.StringConstant(pass, call.Args[0])
	return ok && strings.EqualFold(k, "Location")
}

func (e *passEnv) exemptsC0(body ast.Node, depth int) bool {
	if c0ExemptionIn(body) {
		return true
	}
	if depth >= 1 {
		return false
	}
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); !found && ok {
			if fd := e.sameDecl(call.Fun); fd != nil && e.exemptsC0(fd.Body, depth+1) {
				found = true
			}
		}
		return !found
	})
	return found
}

func c0ExemptionIn(body ast.Node) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		if be, ok := n.(*ast.BinaryExpr); !found && ok && binaryExemptsC0(be) {
			found = true
		}
		return !found
	})
	return found
}

func binaryExemptsC0(be *ast.BinaryExpr) bool {
	switch be.Op {
	case token.NEQ:
		return c0Literal(be.X) || c0Literal(be.Y)
	case token.LAND, token.LOR:
		var eqC0, boundary bool
		for _, o := range boolOperands(be, nil) {
			c, ok := o.(*ast.BinaryExpr)
			if !ok {
				continue
			}
			eqC0 = eqC0 || (c.Op == token.EQL && (c0Literal(c.X) || c0Literal(c.Y)))
			boundary = boundary || boundaryComparison(c)
		}
		return eqC0 && boundary
	}
	return false
}

func boolOperands(be *ast.BinaryExpr, out []ast.Expr) []ast.Expr {
	for _, e := range []ast.Expr{be.X, be.Y} {
		if b, ok := e.(*ast.BinaryExpr); ok && (b.Op == token.LAND || b.Op == token.LOR) {
			out = boolOperands(b, out)
			continue
		}
		out = append(out, e)
	}
	return out
}

func c0Literal(e ast.Expr) bool {
	v, ok := litValue(e)
	return ok && v >= 0x01 && v < 0x20
}

func boundaryComparison(c *ast.BinaryExpr) bool {
	switch c.Op {
	case token.LSS, token.LEQ, token.GTR, token.GEQ:
		v1, ok1 := litValue(c.X)
		v2, ok2 := litValue(c.Y)
		return (ok1 && (v1 == 0x1f || v1 == 0x20)) || (ok2 && (v2 == 0x1f || v2 == 0x20))
	}
	return false
}

func (e *passEnv) sameDecl(fun ast.Expr) *ast.FuncDecl {
	fn := astx.Callee(e.pass, fun)
	if fn == nil {
		return nil
	}
	fd := e.decls[fn.Origin()]
	if fd == nil || fd.Body == nil {
		return nil
	}
	return fd
}

func (e *passEnv) returnsScrubOf(fn *ast.FuncDecl, p *types.Var) bool {
	found, returns := 0, 0
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		ret, ok := n.(*ast.ReturnStmt)
		if !ok {
			return true
		}
		returns++
		if e.returnScrubsParam(ret, p) {
			found++
		}
		return true
	})
	return returns > 0 && found == returns
}

func (e *passEnv) returnScrubsParam(ret *ast.ReturnStmt, p *types.Var) bool {
	for _, res := range ret.Results {
		if call, ok := ast.Unparen(res).(*ast.CallExpr); ok && e.callScrubsParam(call, p) {
			return true
		}
	}
	return false
}

func (e *passEnv) callScrubsParam(call *ast.CallExpr, p *types.Var) bool {
	if sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr); ok && isStdlibNormalizer(e.pass, sel) {
		return false
	}
	if !scrubTrusted(astx.CalleeName(ast.Unparen(call.Fun))) {
		return false
	}
	if decl := e.sameDecl(call.Fun); decl != nil {
		params := e.pass.TypesInfo.Defs[decl.Name].(*types.Func).Signature().Params()
		if params.Len() == 0 || !e.c0FilterBody(decl, params.At(0)) {
			return false
		}
	}
	for _, a := range call.Args {
		if id, ok := ast.Unparen(a).(*ast.Ident); ok && e.pass.TypesInfo.ObjectOf(id) == p {
			return true
		}
	}
	return false
}

func indexesBytes(fn *ast.FuncDecl, pass *analysis.Pass, p *types.Var) bool {
	found := false
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		var x ast.Expr
		switch n := n.(type) {
		case *ast.IndexExpr:
			x = n.X
		case *ast.RangeStmt:
			x = n.X
		}
		if id, ok := x.(*ast.Ident); ok && pass.TypesInfo.ObjectOf(id) == p {
			found = true
		}
		return !found
	})
	return found
}

func (e *passEnv) c0FilterBody(fn *ast.FuncDecl, p *types.Var) bool {
	return indexesBytes(fn, e.pass, p) && e.c0ComparisonIn(fn.Body, 0)
}

func (e *passEnv) c0ComparisonIn(body ast.Node, depth int) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		if found {
			return false
		}
		switch x := n.(type) {
		case *ast.BinaryExpr:
			found = astx.IsComparison(x.Op) && (ctlLiteral(x.X) || ctlLiteral(x.Y))
		case *ast.CallExpr:
			if depth < 1 {
				if decl := e.sameDecl(x.Fun); decl != nil {
					found = e.c0ComparisonIn(decl.Body, depth+1)
				}
			}
		}
		return !found
	})
	return found
}

func ctlLiteral(e ast.Expr) bool {
	v, ok := litValue(e)
	return ok && ((v >= 0x09 && v <= 0x20) || v == 0x7f)
}

func litValue(e ast.Expr) (uint64, bool) {
	lit, ok := ast.Unparen(e).(*ast.BasicLit)
	if !ok || (lit.Kind != token.INT && lit.Kind != token.CHAR) {
		return 0, false
	}
	return constant.Uint64Val(constant.MakeFromLiteral(lit.Value, lit.Kind, 0))
}

func isRequestSelector(pass *analysis.Pass, e *ast.SelectorExpr) bool {
	switch e.Sel.Name {
	case "Method", "Host", "RemoteAddr", "RequestURI", "Header":
		return httpshape.IsRequest(pass.TypesInfo.TypeOf(e.X))
	case "Path", "RawQuery":
		inner, ok := e.X.(*ast.SelectorExpr)
		return ok && inner.Sel.Name == "URL" &&
			astx.IsNamedDeref(pass.TypesInfo.TypeOf(inner), "net/url", "URL") &&
			httpshape.IsRequest(pass.TypesInfo.TypeOf(inner.X))
	}
	return false
}

func isRequestSourceCall(pass *analysis.Pass, call *ast.CallExpr) bool {
	sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !ok {
		return false
	}
	switch sel.Sel.Name {
	case "FormValue", "PathValue", "PostFormValue", "Referer", "UserAgent", "BasicAuth":
		return httpshape.IsRequest(pass.TypesInfo.TypeOf(sel.X))
	case "Get", "Values":
		t := pass.TypesInfo.TypeOf(sel.X)
		if astx.IsNamedDeref(t, "net/url", "Values") {
			return true
		}
		if !astx.IsNamedDeref(t, "net/http", "Header") {
			return false
		}
		hdr, ok := ast.Unparen(sel.X).(*ast.SelectorExpr)
		return ok && hdr.Sel.Name == "Header" && httpshape.IsRequest(pass.TypesInfo.TypeOf(hdr.X))
	}
	return false
}

func isRequestCookieCall(pass *analysis.Pass, call *ast.CallExpr) bool {
	sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	return ok && (sel.Sel.Name == "Cookie" || sel.Sel.Name == "Cookies") && httpshape.IsRequest(pass.TypesInfo.TypeOf(sel.X))
}

func isChildOutputParam(obj types.Object) bool {
	v, ok := obj.(*types.Var)
	if !ok || v.Kind() != types.ParamVar || (v.Name() != "stderr" && v.Name() != "stdout") {
		return false
	}
	if astx.IsString(v.Type()) {
		return true
	}
	if sl, ok := astx.Deref(v.Type()).(*types.Slice); ok {
		b, ok := sl.Elem().Underlying().(*types.Basic)
		return ok && b.Kind() == types.Byte
	}
	return false
}

func (t *taint) cookieValue(e ast.Expr) bool {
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
		return ok && sel.Sel.Name == "Cookies" && httpshape.IsRequest(t.pass.TypesInfo.TypeOf(sel.X))
	}
	id, ok := x.(*ast.Ident)
	if !ok {
		return false
	}
	obj, ok := t.pass.TypesInfo.ObjectOf(id).(*types.Var)
	if !ok {
		return false
	}
	for _, b := range t.bind[obj] {
		if call, ok := ast.Unparen(b).(*ast.CallExpr); ok && isRequestCookieCall(t.pass, call) {
			return true
		}
	}
	return false
}

func isCookieType(t types.Type) bool { return astx.IsNamed(astx.Deref(t), "net/http", "Cookie") }

func (t *taint) structPayload(e ast.Expr) bool {
	typ := t.pass.TypesInfo.TypeOf(e)
	return typ != nil && t.samePackageStruct(typ)
}

func (t *taint) seamField(e *ast.SelectorExpr) bool {
	sel, ok := t.pass.TypesInfo.Selections[e]
	if !ok || sel.Kind() != types.FieldVal || !carriesStrings(sel.Type()) || !t.seamRooted(e.X, 0) {
		return false
	}
	if t.seamWide {
		return true
	}
	n, ok := astx.Deref(sel.Recv()).(*types.Named)
	return ok && t.carrying[n][e.Sel.Name]
}

func (t *taint) seamRooted(e ast.Expr, depth int) bool {
	if depth > 8 {
		return false
	}
	switch x := ast.Unparen(e).(type) {
	case *ast.Ident:
		obj, ok := t.pass.TypesInfo.ObjectOf(x).(*types.Var)
		if !ok {
			return false
		}
		if obj.Kind() == types.ParamVar && t.samePackageStruct(obj.Type()) {
			return true
		}
		for _, b := range t.bind[obj] {
			if t.seamRooted(b, depth+1) {
				return true
			}
		}
	case *ast.SelectorExpr:
		return t.seamRooted(x.X, depth+1)
	case *ast.IndexExpr:
		return t.seamRooted(x.X, depth+1)
	case *ast.StarExpr:
		return t.seamRooted(x.X, depth+1)
	}
	return false
}

func (t *taint) samePackageStruct(typ types.Type) bool {
	typ = astx.Deref(typ)
	if sl, ok := typ.(*types.Slice); ok {
		typ = sl.Elem()
	} else if m, ok := typ.(*types.Map); ok {
		typ = m.Elem()
	}
	n, ok := astx.Deref(typ).(*types.Named)
	if !ok || n.Obj() == nil || n.Obj().Pkg() != t.pass.Pkg {
		return false
	}
	_, isStruct := n.Underlying().(*types.Struct)
	return isStruct
}

func (t *taint) outboundHeaderMap(e ast.Expr) bool {
	hdr := t.findHeaderSelector(e)
	return hdr != nil && t.requestNotParam(hdr.X, map[types.Object]bool{})
}

func (t *taint) findHeaderSelector(e ast.Expr) *ast.SelectorExpr {
	if s, ok := ast.Unparen(e).(*ast.SelectorExpr); ok && s.Sel.Name == "Header" {
		return s
	}
	id, ok := ast.Unparen(e).(*ast.Ident)
	if !ok {
		return nil
	}
	obj, ok := t.pass.TypesInfo.ObjectOf(id).(*types.Var)
	if !ok {
		return nil
	}
	for _, b := range t.bind[obj] {
		if s, ok := ast.Unparen(b).(*ast.SelectorExpr); ok && s.Sel.Name == "Header" {
			return s
		}
	}
	return nil
}

func (t *taint) requestNotParam(e ast.Expr, seen map[types.Object]bool) bool {
	if !requestTypedExpr(t.pass, e) {
		return false
	}
	id, ok := ast.Unparen(e).(*ast.Ident)
	if !ok {
		return true
	}
	obj, ok := t.pass.TypesInfo.ObjectOf(id).(*types.Var)
	if !ok || obj.Kind() == types.ParamVar || seen[obj] {
		return false
	}
	seen[obj] = true
	for _, b := range t.bind[obj] {
		if t.requestNotParam(b, seen) {
			return true
		}
	}
	return false
}

func requestTypedExpr(pass *analysis.Pass, e ast.Expr) bool {
	t := pass.TypesInfo.TypeOf(e)
	if tup, ok := t.(*types.Tuple); ok && tup.Len() > 0 {
		t = tup.At(0).Type()
	}
	return httpshape.IsRequest(t)
}

func carriesStrings(t types.Type) bool {
	switch u := t.Underlying().(type) {
	case *types.Basic:
		return u.Info()&types.IsString != 0
	case *types.Slice:
		return carriesStrings(u.Elem())
	case *types.Map:
		return carriesStrings(u.Elem())
	}
	return false
}

func checkGuardThenScrub(pass *analysis.Pass, f *ast.File) {
	ast.Inspect(f, func(n ast.Node) bool {
		iff, ok := n.(*ast.IfStmt)
		if !ok || iff.Cond == nil {
			return true
		}
		if subj := nonEmptyTest(pass, iff.Cond); subj != nil {
			checkScrubInBody(pass, iff.Body, types.ExprString(subj))
		}
		return true
	})
}

func checkScrubInBody(pass *analysis.Pass, body *ast.BlockStmt, key string) {
	parents := dominance.Parents(body)
	reassigned := token.NoPos
	ast.Inspect(body, func(m ast.Node) bool {
		if _, lit := m.(*ast.FuncLit); lit {
			return false
		}
		if as, ok := m.(*ast.AssignStmt); ok && reassigned == token.NoPos && assignsKey(as, key) {
			reassigned = as.Pos()
		}
		if call, ok := m.(*ast.CallExpr); ok {
			reportGuardThenScrub(pass, call, key, reassigned, parents[call])
		}
		return true
	})
}

func assignsKey(as *ast.AssignStmt, key string) bool {
	for _, l := range as.Lhs {
		if types.ExprString(l) == key {
			return true
		}
	}
	return false
}

func reportGuardThenScrub(pass *analysis.Pass, call *ast.CallExpr, key string, reassigned token.Pos, parent ast.Node) {
	if len(call.Args) != 1 || types.ExprString(ast.Unparen(call.Args[0])) != key {
		return
	}
	if reassigned != token.NoPos && reassigned < call.Pos() {
		return
	}
	name := astx.CalleeName(call.Fun)
	if !stripName.MatchString(name) || encoderName.MatchString(name) || !writtenAsField(parent, call) {
		return
	}
	pass.Reportf(call.Pos(),
		"controlbytes: %s is tested for emptiness before %s strips it: a value made only of stripped bytes passes the test and writes an empty field (an empty SSE \"id:\" line resets Last-Event-ID); strip first, then test the result",
		key, name)
}

func nonEmptyTest(pass *analysis.Pass, cond ast.Expr) ast.Expr {
	b, ok := ast.Unparen(cond).(*ast.BinaryExpr)
	if !ok {
		return nil
	}
	if b.Op == token.LAND {
		if x := nonEmptyTest(pass, b.X); x != nil {
			return x
		}
		return nonEmptyTest(pass, b.Y)
	}
	switch b.Op {
	case token.NEQ:
		return nonEmptyNeq(pass, b.X, b.Y)
	case token.GTR, token.GEQ:
		return nonEmptyLenGt(pass, b.Op, b.X, b.Y)
	}
	return nil
}

func nonEmptyNeq(pass *analysis.Pass, x, y ast.Expr) ast.Expr {
	for _, pair := range [][2]ast.Expr{{x, y}, {y, x}} {
		if k, ok := astx.StringConstant(pass, pair[1]); ok && k == "" && astx.IsString(pass.TypesInfo.TypeOf(pair[0])) {
			return ast.Unparen(pair[0])
		}
		if s := stringLenArg(pass, pair[0]); s != nil {
			if n, ok := astx.IntConst(pass, pair[1]); ok && n == 0 {
				return s
			}
		}
	}
	return nil
}

func nonEmptyLenGt(pass *analysis.Pass, op token.Token, x, y ast.Expr) ast.Expr {
	s := stringLenArg(pass, x)
	if s == nil {
		return nil
	}
	n, ok := astx.IntConst(pass, y)
	if ok && ((op == token.GTR && n == 0) || (op == token.GEQ && n == 1)) {
		return s
	}
	return nil
}

func stringLenArg(pass *analysis.Pass, e ast.Expr) ast.Expr {
	call, ok := ast.Unparen(e).(*ast.CallExpr)
	if !ok || len(call.Args) != 1 || !astx.IsBuiltin(pass, call, "len") {
		return nil
	}
	arg := ast.Unparen(call.Args[0])
	if !astx.IsString(pass.TypesInfo.TypeOf(arg)) {
		return nil
	}
	return arg
}

func writtenAsField(parent ast.Node, call *ast.CallExpr) bool {
	switch p := parent.(type) {
	case *ast.KeyValueExpr:
		return p.Value == call
	case *ast.CallExpr:
		if p.Fun == call {
			return false
		}
		name := astx.CalleeName(p.Fun)
		return strings.HasPrefix(name, "Write") || name == "Set" || name == "Add"
	}
	return false
}
