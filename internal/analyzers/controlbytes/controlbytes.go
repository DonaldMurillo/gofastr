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
	"sync"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/astx"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/dominance"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/logsink"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/pathflow"
	"golang.org/x/tools/go/analysis"
)

var Analyzer = &analysis.Analyzer{
	Name: "controlbytes",
	Doc:  "report request-derived strings reaching log/span/header sinks without a control-byte scrub",
	Run:  run,
}

var scrubName = regexp.MustCompile(`(?i)scrub|sanitiz|clean|escape|quote|redact|encode`)

var (
	strongScrubName = regexp.MustCompile(`(?i)scrub|sanitiz|escape|quote|redact|encode`)
	cleanOnlyName   = regexp.MustCompile(`(?i)clean`)
)

func scrubTrusted(name string) bool {
	return scrubName.MatchString(name) && (strongScrubName.MatchString(name) || !cleanOnlyName.MatchString(name))
}

func isStdlibNormalizer(pass *analysis.Pass, sel *ast.SelectorExpr) bool {
	p := astx.PkgPathOf(pass, sel)
	return p == "path" || p == "path/filepath"
}

func run(pass *analysis.Pass) (any, error) {
	decls := map[types.Object]*ast.FuncDecl{}
	for _, f := range pass.Files {
		for _, d := range f.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			if obj := pass.TypesInfo.Defs[fn.Name]; obj != nil {
				decls[obj] = fn
			}
		}
	}

	carrying := carryingStructs(pass, decls)
	for _, f := range pass.Files {
		if pathflow.IsTestFile(pass, f) {
			continue
		}
		checkGuardThenScrub(pass, f)
		for _, d := range f.Decls {
			switch d := d.(type) {
			case *ast.FuncDecl:
				if d.Body != nil {
					checkBody(pass, decls, carrying, d.Body, nil)
				}
			case *ast.GenDecl:
				for _, spec := range d.Specs {
					vs, ok := spec.(*ast.ValueSpec)
					if !ok {
						continue
					}
					for _, val := range vs.Values {
						if lit, ok := val.(*ast.FuncLit); ok {
							checkBody(pass, decls, carrying, lit.Body, nil)
						}
					}
				}
			}
		}
	}
	return nil, nil
}

func checkBody(pass *analysis.Pass, decls map[types.Object]*ast.FuncDecl, carrying map[*types.Named]map[string]bool, body *ast.BlockStmt, parent *taint) {
	t := newTaint(pass, decls, carrying, body, parent)
	guards := testedValues(pass, body, t)
	for _, stmt := range body.List {
		walkStmt(pass, decls, carrying, t, guards, stmt)
	}
}

func walkStmt(pass *analysis.Pass, decls map[types.Object]*ast.FuncDecl, carrying map[*types.Named]map[string]bool, t *taint, guards map[types.Object][]guard, stmt ast.Stmt) {
	ast.Inspect(stmt, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.FuncLit:
			checkBody(pass, decls, carrying, n.Body, t)
			return false
		case *ast.KeyValueExpr:
			if id, ok := n.Key.(*ast.Ident); ok && id.Name == "Detail" {
				checkDetailValue(pass, t, guards, n.Value, n.Pos())
			}
			return true
		case *ast.AssignStmt:
			for _, lhs := range n.Lhs {
				if sel, ok := ast.Unparen(lhs).(*ast.SelectorExpr); ok && sel.Sel.Name == "Detail" {
					checkDetailValue(pass, t, guards, ast.Unparen(n.Rhs[0]), n.Pos())
				}
			}
			return true
		case *ast.CallExpr:
			for _, s := range sinks {
				if !s.matches(t, n) {
					continue
				}
				for _, arg := range s.args(n) {
					if id, ok := ast.Unparen(arg).(*ast.Ident); ok {
						if testedAt(guards[pass.TypesInfo.ObjectOf(id)], n.Pos()) {
							continue
						}
					}
					t.location = s.location || locationHeaderSet(pass, s, n)
					tainted := t.source(arg)
					if !tainted && s.seam {
						tainted = t.sourceSeam(arg)
					}
					t.location = false
					if tainted {
						pass.Reportf(n.Pos(),
							"controlbytes: request-derived value reaches %s unscrubbed; C0/DEL bytes forge log lines and header values (scrub or escape at the sink)",
							s.diagnosticName(pass, n))
						break
					}
				}
			}
		}
		return true
	})
}

var validatorName = regexp.MustCompile(`(?i)valid|allow|permit|accept|match|safe`)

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
		switch n := n.(type) {
		case *ast.CallExpr:
			var name string
			switch fun := ast.Unparen(n.Fun).(type) {
			case *ast.Ident:
				name = fun.Name
			case *ast.SelectorExpr:
				name = fun.Sel.Name
			}
			if !validatorName.MatchString(name) || dropped[n] {
				return true
			}
			for _, a := range n.Args {
				if id, ok := ast.Unparen(a).(*ast.Ident); ok {
					if obj := pass.TypesInfo.ObjectOf(id); obj != nil {
						out[obj] = append(out[obj], guard{pos: n.Pos()})
					}
				}
			}
		case *ast.IfStmt:
			markMembership(out, pass, n.Cond, n.Body.End())
			markNegatedDenial(out, pass, n)
		case *ast.SwitchStmt:
		case *ast.CaseClause:
			for _, e := range n.List {
				markMembership(out, pass, e, n.End())
			}
		}
		return true
	})
	endAt := func(id *ast.Ident) {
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
	topLevel := map[ast.Stmt]bool{}
	for _, st := range body.List {
		topLevel[st] = true
	}
	ast.Inspect(body, func(n ast.Node) bool {
		if _, ok := n.(*ast.FuncLit); ok {
			return false
		}
		a, ok := n.(*ast.AssignStmt)
		if !ok || topLevel[a] {
			return true
		}
		for _, lhs := range a.Lhs {
			if id, ok := lhs.(*ast.Ident); ok && id.Name != "_" && readsRequest(provenance, a.Rhs, pass.TypesInfo.ObjectOf(id)) {
				endAt(id)
			}
		}
		return true
	})
	for _, st := range body.List {
		var idents []*ast.Ident
		switch a := st.(type) {
		case *ast.AssignStmt:
			for _, lhs := range a.Lhs {
				if id, ok := lhs.(*ast.Ident); ok && id.Name != "_" {
					idents = append(idents, id)
				}
			}
		case *ast.DeclStmt:
			gd, ok := a.Decl.(*ast.GenDecl)
			if !ok || gd.Tok != token.VAR {
				continue
			}
			for _, spec := range gd.Specs {
				if vs, ok := spec.(*ast.ValueSpec); ok {
					idents = append(idents, vs.Names...)
				}
			}
		default:
			continue
		}
		for _, id := range idents {
			endAt(id)
		}
	}
	return out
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
	mark := func(e ast.Expr) {
		c, ok := ast.Unparen(e).(*ast.CallExpr)
		if !ok {
			return
		}
		if t, ok := pass.TypesInfo.TypeOf(c).(*types.Tuple); ok && t.Len() == 0 {
			return
		}
		out[c] = true
	}
	ast.Inspect(body, func(n ast.Node) bool {
		switch s := n.(type) {
		case *ast.ExprStmt:
			mark(s.X)
		case *ast.GoStmt:
			mark(s.Call)
		case *ast.DeferStmt:
			mark(s.Call)
		case *ast.AssignStmt:
			if len(s.Rhs) != 1 {
				return true
			}
			for _, l := range s.Lhs {
				if id, ok := l.(*ast.Ident); !ok || id.Name != "_" {
					return true
				}
			}
			mark(s.Rhs[0])
		}
		return true
	})
	return out
}

func markMembership(out map[types.Object][]guard, pass *analysis.Pass, cond ast.Expr, end token.Pos) {
	if cond == nil {
		return
	}
	ast.Inspect(cond, func(n ast.Node) bool {
		idx, ok := n.(*ast.IndexExpr)
		if !ok {
			return true
		}
		id, ok := idx.Index.(*ast.Ident)
		if !ok {
			return true
		}
		if t := pass.TypesInfo.TypeOf(idx.X); t != nil {
			if _, ok := t.Underlying().(*types.Map); ok {
				if obj := pass.TypesInfo.ObjectOf(id); obj != nil {
					out[obj] = append(out[obj], guard{pos: idx.Pos(), end: end})
				}
			}
		}
		return true
	})
}

func markNegatedDenial(out map[types.Object][]guard, pass *analysis.Pass, ifst *ast.IfStmt) {
	if ifst.Body == nil || !containsDenialExit(ifst.Body) {
		return
	}
	var idx *ast.IndexExpr
	cond := ast.Unparen(ifst.Cond)
	negated := false
	if u, ok := cond.(*ast.UnaryExpr); ok && u.Op == token.NOT {
		negated = true
		cond = ast.Unparen(u.X)
	}
	if as, ok := ifst.Init.(*ast.AssignStmt); ok && len(as.Lhs) == 2 && len(as.Rhs) == 1 {
		if i, ok := ast.Unparen(as.Rhs[0]).(*ast.IndexExpr); ok {
			if okID, ok := as.Lhs[1].(*ast.Ident); ok && negated {
				if id, ok := ast.Unparen(cond).(*ast.Ident); ok && pass.TypesInfo.ObjectOf(id) == pass.TypesInfo.ObjectOf(okID) {
					idx = i
				}
			}
		}
	}
	if idx == nil && negated {
		if i, ok := cond.(*ast.IndexExpr); ok {
			idx = i
		}
	}
	if idx == nil {
		return
	}
	id, ok := idx.Index.(*ast.Ident)
	if !ok {
		return
	}
	t := pass.TypesInfo.TypeOf(idx.X)
	if t == nil {
		return
	}
	if _, isMap := t.Underlying().(*types.Map); isMap {
		if obj := pass.TypesInfo.ObjectOf(id); obj != nil {
			out[obj] = append(out[obj], guard{pos: idx.Pos()})
		}
	}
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

func carryingStructs(pass *analysis.Pass, decls map[types.Object]*ast.FuncDecl) map[*types.Named]map[string]bool {
	carrying := map[*types.Named]map[string]bool{}
	empty := map[*types.Named]map[string]bool{}
	for _, f := range pass.Files {
		if pathflow.IsTestFile(pass, f) {
			continue
		}
		for _, fn := range astx.AllFuncs(f) {
			t := newTaint(pass, decls, empty, astx.BodyOf(fn), nil)
			t.carryingPass = true
			ast.Inspect(astx.BodyOf(fn), func(n ast.Node) bool {
				lit, ok := n.(*ast.CompositeLit)
				if !ok {
					return true
				}
				named, ok := pass.TypesInfo.TypeOf(lit).(*types.Named)
				if !ok {
					return true
				}
				if obj := named.Obj(); obj == nil || obj.Pkg() != pass.Pkg {
					return true
				}
				if _, isStruct := named.Underlying().(*types.Struct); !isStruct {
					return true
				}
				for _, elt := range lit.Elts {
					kv, ok := elt.(*ast.KeyValueExpr)
					if !ok {
						continue
					}
					key, ok := kv.Key.(*ast.Ident)
					if !ok {
						continue
					}
					if t.source(kv.Value) {
						if carrying[named] == nil {
							carrying[named] = map[string]bool{}
						}
						carrying[named][key.Name] = true
					}
				}
				return true
			})
		}
	}
	return carrying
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

var logSinks = func() []sink {
	out := make([]sink, 0, len(logsink.Shapes))
	for _, s := range logsink.Shapes {
		out = append(out, sink{
			name:    s.Name,
			matches: func(t *taint, call *ast.CallExpr) bool { return s.Matches(t.pass, call) },
			args:    s.Args,
		})
	}
	return out
}()

var messageSinks = []sink{
	{
		name: "attribute.String",
		matches: func(t *taint, call *ast.CallExpr) bool {
			sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
			if !ok {
				return false
			}
			return astx.PkgFuncName(t.pass, sel) == "attribute.String"
		},
		args: logsink.ValueArg1,
	},
	{
		name: "http.Header.Set/Add",
		matches: func(t *taint, call *ast.CallExpr) bool {
			sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
			if !ok {
				return false
			}
			if sel.Sel.Name != "Set" && sel.Sel.Name != "Add" {
				return false
			}
			s, ok := t.pass.TypesInfo.Selections[sel]
			if !ok {
				return false
			}
			if !astx.IsNamed(astx.Deref(s.Recv()), "net/http", "Header") {
				return false
			}
			return !t.outboundHeaderMap(sel.X)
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
			if !ok {
				return false
			}
			return astx.IsNamed(astx.Deref(s.Recv()), "net/smtp", "Client")
		},
		args: func(call *ast.CallExpr) []ast.Expr {
			if len(call.Args) >= 1 {
				return call.Args[:1]
			}
			return nil
		},
	},
	{
		name: "message header-line write",
		seam: true,
		matches: func(t *taint, call *ast.CallExpr) bool {
			sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
			if !ok || (sel.Sel.Name != "WriteString" && sel.Sel.Name != "Write") {
				return false
			}
			s, ok := t.pass.TypesInfo.Selections[sel]
			if !ok {
				return false
			}
			recv := astx.Deref(s.Recv())
			if !astx.IsNamed(recv, "strings", "Builder") && !astx.IsNamed(recv, "bytes", "Buffer") {
				return false
			}
			return len(call.Args) > 0 && headerShaped(call.Args[0])
		},
		args: func(call *ast.CallExpr) []ast.Expr { return call.Args[:1] },
	},
	{
		name:     "http.Redirect Location",
		location: true,
		matches: func(t *taint, call *ast.CallExpr) bool {
			sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "Redirect" {
				return false
			}
			return astx.PkgPathOf(t.pass, sel) == "net/http"
		},
		args: func(call *ast.CallExpr) []ast.Expr {
			if len(call.Args) >= 3 {
				return call.Args[2:3]
			}
			return nil
		},
	},
}

var sinks = append(logSinks, messageSinks...)

func checkDetailValue(pass *analysis.Pass, t *taint, guards map[types.Object][]guard, val ast.Expr, pos token.Pos) {
	if id, ok := ast.Unparen(val).(*ast.Ident); ok {
		if testedAt(guards[pass.TypesInfo.ObjectOf(id)], pos) {
			return
		}
	}
	if t.source(val) {
		pass.Reportf(val.Pos(),
			"controlbytes: request-derived value reaches the Detail diagnostic field unscrubbed; C0/DEL bytes forge log lines and header values (scrub or escape at the sink)")
	}
}

func headerShaped(e ast.Expr) bool {
	crlf, colon := false, false
	var walk func(e ast.Expr)
	walk = func(e ast.Expr) {
		be, ok := ast.Unparen(e).(*ast.BinaryExpr)
		if !ok || be.Op != token.ADD {
			if lit, ok := ast.Unparen(e).(*ast.BasicLit); ok && lit.Kind == token.STRING {
				if strings.Contains(lit.Value, "\\r\\n") || strings.Contains(lit.Value, "\r\n") {
					crlf = true
				}
				if strings.Contains(lit.Value, ":") {
					colon = true
				}
			}
			return
		}
		walk(be.X)
		walk(be.Y)
	}
	walk(e)
	return crlf && colon
}

type taint struct {
	pass         *analysis.Pass
	decls        map[types.Object]*ast.FuncDecl
	carrying     map[*types.Named]map[string]bool
	seamWide     bool
	carryingPass bool
	location     bool
	bind         map[types.Object][]ast.Expr
}

func bindable(t types.Type) bool {
	if carriesStrings(t) {
		return true
	}
	n, ok := astx.Deref(t).(*types.Named)
	if !ok {
		return false
	}
	return astx.IsNamed(n, "net/http", "Request") || astx.IsNamed(n, "net/http", "Cookie")
}

func newTaint(pass *analysis.Pass, decls map[types.Object]*ast.FuncDecl, carrying map[*types.Named]map[string]bool, body *ast.BlockStmt, parent *taint) *taint {
	t := &taint{pass: pass, decls: decls, carrying: carrying, bind: map[types.Object][]ast.Expr{}}
	if parent != nil {
		for obj, exprs := range parent.bind {
			t.bind[obj] = append([]ast.Expr(nil), exprs...)
		}
	}
	ast.Inspect(body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.AssignStmt:
			bindAssign(t, pass, n)
			return true
		case *ast.RangeStmt:
			for _, e := range []ast.Expr{n.Key, n.Value} {
				id := rangeIdent(e)
				if id == nil {
					continue
				}
				obj, ok := pass.TypesInfo.ObjectOf(id).(*types.Var)
				if !ok || !carriesStrings(obj.Type()) && !t.samePackageStruct(obj.Type()) && !isCookieType(obj.Type()) {
					continue
				}
				t.bind[obj] = append(t.bind[obj], n.X)
			}
			return true
		case *ast.FuncLit:
			return false
		}
		return true
	})
	return t
}

func bindAssign(t *taint, pass *analysis.Pass, assign *ast.AssignStmt) {
	if len(assign.Lhs) == len(assign.Rhs) {
		for i, lhs := range assign.Lhs {
			id, ok := lhs.(*ast.Ident)
			if !ok {
				continue
			}
			if i < len(assign.Rhs) && astx.IsRecover(pass, assign.Rhs[i]) {
				if obj, ok := pass.TypesInfo.ObjectOf(id).(*types.Var); ok {
					t.bind[obj] = append(t.bind[obj], assign.Rhs[i])
				}
				continue
			}
			obj, ok := pass.TypesInfo.ObjectOf(id).(*types.Var)
			if !ok || !bindable(obj.Type()) && !t.samePackageStruct(obj.Type()) {
				continue
			}
			t.bind[obj] = append(t.bind[obj], assign.Rhs[i])
		}
		return
	}
	if len(assign.Lhs) > 1 && len(assign.Rhs) == 1 {
		for _, lhs := range assign.Lhs {
			id, ok := lhs.(*ast.Ident)
			if !ok {
				continue
			}
			obj, ok := pass.TypesInfo.ObjectOf(id).(*types.Var)
			if !ok || !bindable(obj.Type()) {
				continue
			}
			t.bind[obj] = append(t.bind[obj], assign.Rhs[0])
		}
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

func (t *taint) source(e ast.Expr) bool {
	return t.orig(e, map[types.Object]bool{}, 0)
}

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
	switch e := ast.Unparen(e).(type) {
	case *ast.Ident:
		obj := t.pass.TypesInfo.ObjectOf(e)
		if obj == nil || seen[obj] {
			return false
		}
		if isChildOutputParam(obj) {
			return true
		}
		seen[obj] = true
		for _, b := range t.bind[obj] {
			if t.orig(b, seen, depth+1) {
				return true
			}
		}
		return false
	case *ast.CallExpr:
		if t.carryingPass && astx.IsRecover(t.pass, e) {
			return true
		}
		if isRequestSourceCall(t.pass, e) {
			return true
		}
		if t.callCleared(e, seen, depth) {
			return false
		}
		if sel, ok := ast.Unparen(e.Fun).(*ast.SelectorExpr); ok && astx.PkgPathOf(t.pass, sel) == "" {
			if !t.structPayload(sel.X) && t.orig(sel.X, seen, depth+1) {
				return true
			}
		}
		for _, arg := range e.Args {
			if t.structPayload(arg) {
				continue
			}
			if t.orig(arg, seen, depth+1) {
				return true
			}
		}
		return false
	case *ast.BinaryExpr:
		return t.orig(e.X, seen, depth+1) || t.orig(e.Y, seen, depth+1)
	case *ast.SelectorExpr:
		if isRequestSelector(t.pass, e) {
			return true
		}
		if e.Sel.Name == "Value" && t.cookieValue(e.X) {
			return true
		}
		if t.seamField(e) {
			return true
		}
		return t.orig(e.X, seen, depth+1)
	case *ast.CompositeLit:
		for _, elt := range e.Elts {
			if t.orig(elt, seen, depth+1) {
				return true
			}
		}
		return false
	case *ast.KeyValueExpr:
		return t.orig(e.Value, seen, depth+1)
	case *ast.IndexExpr:
		return t.orig(e.X, seen, depth+1)
	case *ast.TypeAssertExpr:
		return t.orig(e.X, seen, depth+1)
	case *ast.UnaryExpr:
		return t.orig(e.X, seen, depth+1)
	default:
		return false
	}
}

func (t *taint) callCleared(call *ast.CallExpr, seen map[types.Object]bool, depth int) bool {
	local := make(map[types.Object]bool, len(seen))
	for obj := range seen {
		local[obj] = true
	}
	seen = local
	var fn types.Object
	switch fun := ast.Unparen(call.Fun).(type) {
	case *ast.Ident:
		fn = t.pass.TypesInfo.ObjectOf(fun)
	case *ast.SelectorExpr:
		if sel, ok := t.pass.TypesInfo.Selections[fun]; ok {
			fn = sel.Obj()
		} else if scrubTrusted(fun.Sel.Name) && !isStdlibNormalizer(t.pass, fun) {
			return true
		}
	default:
		return false
	}
	trusted := fn != nil && scrubTrusted(fn.Name()) && t.decls[fn] == nil
	if fn == nil || trusted {
		return trusted
	}
	decl, ok := t.decls[fn]
	if !ok || decl.Body == nil {
		return false
	}
	sig, ok := fn.Type().(*types.Signature)
	if !ok || sig.Variadic() && call.Ellipsis.IsValid() {
		return false
	}
	params := sig.Params()
	cleared, any := true, false
	for i, arg := range call.Args {
		if !t.orig(arg, seen, depth+1) {
			continue
		}
		any = true
		if i >= params.Len() {
			cleared = false
			break
		}
		p := params.At(i)
		if !astx.IsString(p.Type()) || !(c0FilterBody(decl, t.pass, p) || returnsScrubOf(decl, t.pass, p)) {
			cleared = false
			break
		}
		if t.location && exemptsC0(decl.Body, t.pass, 0) {
			cleared = false
			break
		}
	}
	return any && cleared
}

func locationHeaderSet(pass *analysis.Pass, s sink, call *ast.CallExpr) bool {
	if s.name != "http.Header.Set/Add" || len(call.Args) < 1 {
		return false
	}
	k, ok := astx.StringConstant(pass, call.Args[0])
	return ok && strings.EqualFold(k, "Location")
}

func exemptsC0(body ast.Node, pass *analysis.Pass, depth int) bool {
	if c0ExemptionIn(body) {
		return true
	}
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		if found {
			return false
		}
		if call, ok := n.(*ast.CallExpr); ok && depth < 1 {
			if fd := sameDecl(pass, call.Fun); fd != nil && exemptsC0(fd.Body, pass, depth+1) {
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
		if found {
			return false
		}
		be, ok := n.(*ast.BinaryExpr)
		if !ok {
			return true
		}
		switch be.Op {
		case token.NEQ:
			for _, e := range []ast.Expr{be.X, be.Y} {
				if v, ok := litValue(e); ok && v >= 0x01 && v < 0x20 {
					found = true
				}
			}
		case token.LAND, token.LOR:
			var eqC0, boundary bool
			for _, o := range boolOperands(be, nil) {
				c, ok := o.(*ast.BinaryExpr)
				if !ok {
					continue
				}
				if c.Op == token.EQL && (c0Literal(c.X) || c0Literal(c.Y)) {
					eqC0 = true
				}
				if boundaryComparison(c) {
					boundary = true
				}
			}
			if eqC0 && boundary {
				found = true
			}
		}
		return !found
	})
	return found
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
	default:
		return false
	}
	for _, e := range []ast.Expr{c.X, c.Y} {
		if v, ok := litValue(e); ok && (v == 0x1f || v == 0x20) {
			return true
		}
	}
	return false
}

func sameDecl(pass *analysis.Pass, fun ast.Expr) *ast.FuncDecl {
	var callee types.Object
	switch f := ast.Unparen(fun).(type) {
	case *ast.Ident:
		callee = pass.TypesInfo.ObjectOf(f)
	case *ast.SelectorExpr:
		if sel, ok := pass.TypesInfo.Selections[f]; ok {
			callee = sel.Obj()
		} else {
			callee = pass.TypesInfo.ObjectOf(f.Sel)
		}
	}
	if callee == nil {
		return nil
	}
	if fd, ok := declsOf(pass)[callee]; ok && fd.Body != nil {
		return fd
	}
	return nil
}

func returnsScrubOf(fn *ast.FuncDecl, pass *analysis.Pass, p *types.Var) bool {
	found, returns := 0, 0
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		ret, ok := n.(*ast.ReturnStmt)
		if !ok {
			return true
		}
		returns++
		for _, res := range ret.Results {
			call, ok := ast.Unparen(res).(*ast.CallExpr)
			if !ok {
				continue
			}
			var name string
			switch fun := ast.Unparen(call.Fun).(type) {
			case *ast.Ident:
				name = fun.Name
			case *ast.SelectorExpr:
				if isStdlibNormalizer(pass, fun) {
					continue
				}
				name = fun.Sel.Name
			}
			if !scrubTrusted(name) {
				continue
			}
			if decl := sameDecl(pass, call.Fun); decl != nil {
				callee := pass.TypesInfo.Defs[decl.Name].(*types.Func)
				params := callee.Signature().Params()
				if params.Len() == 0 || !c0FilterBody(decl, pass, params.At(0)) {
					continue
				}
			}
			for _, a := range call.Args {
				if id, ok := ast.Unparen(a).(*ast.Ident); ok && pass.TypesInfo.ObjectOf(id) == p {
					found++
					return true
				}
			}
		}
		return true
	})
	return returns > 0 && found == returns
}

func indexesBytes(fn *ast.FuncDecl, pass *analysis.Pass, p *types.Var) bool {
	found := false
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.IndexExpr:
			if id, ok := n.X.(*ast.Ident); ok && pass.TypesInfo.ObjectOf(id) == p {
				found = true
			}
		case *ast.RangeStmt:
			if id, ok := n.X.(*ast.Ident); ok && pass.TypesInfo.ObjectOf(id) == p {
				found = true
			}
		}
		return !found
	})
	return found
}

func c0FilterBody(fn *ast.FuncDecl, pass *analysis.Pass, p *types.Var) bool {
	if !indexesBytes(fn, pass, p) {
		return false
	}
	return c0ComparisonIn(fn.Body, pass, 0)
}

func c0ComparisonIn(body ast.Node, pass *analysis.Pass, depth int) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		if found {
			return false
		}
		switch n := n.(type) {
		case *ast.BinaryExpr:
			if !comparisonOp(n.Op) {
				return true
			}
			if ctlLiteral(n.X) || ctlLiteral(n.Y) {
				found = true
			}
		case *ast.CallExpr:
			if depth >= 1 {
				return true
			}
			if decl := sameDecl(pass, n.Fun); decl != nil {
				found = c0ComparisonIn(decl.Body, pass, depth+1)
			}
		}
		return !found
	})
	return found
}

func comparisonOp(op token.Token) bool {
	switch op {
	case token.EQL, token.NEQ, token.LSS, token.LEQ, token.GTR, token.GEQ:
		return true
	}
	return false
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

var declsOfMemo = struct {
	byPass map[*analysis.Pass]map[types.Object]*ast.FuncDecl
	sync.Mutex
}{byPass: map[*analysis.Pass]map[types.Object]*ast.FuncDecl{}}

func declsOf(pass *analysis.Pass) map[types.Object]*ast.FuncDecl {
	declsOfMemo.Lock()
	defer declsOfMemo.Unlock()
	if m, ok := declsOfMemo.byPass[pass]; ok {
		return m
	}
	m := map[types.Object]*ast.FuncDecl{}
	for _, f := range pass.Files {
		for _, d := range f.Decls {
			if fn, ok := d.(*ast.FuncDecl); ok && fn.Body != nil {
				if obj := pass.TypesInfo.Defs[fn.Name]; obj != nil {
					m[obj] = fn
				}
			}
		}
	}
	declsOfMemo.byPass[pass] = m
	return m
}

func isRequestSelector(pass *analysis.Pass, e *ast.SelectorExpr) bool {
	switch e.Sel.Name {
	case "Method", "Host", "RemoteAddr", "RequestURI", "Header":
		return isRequestTyped(pass, e.X)
	case "Path", "RawQuery":
		inner, ok := e.X.(*ast.SelectorExpr)
		if !ok || inner.Sel.Name != "URL" {
			return false
		}
		tv, ok := pass.TypesInfo.Types[inner]
		if !ok || !astx.IsNamed(astx.Deref(tv.Type), "net/url", "URL") {
			return false
		}
		return isRequestTyped(pass, inner.X)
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
		return isRequestTyped(pass, sel.X)
	case "Get", "Values":
		tv, ok := pass.TypesInfo.Types[sel.X]
		if !ok {
			return false
		}
		t := astx.Deref(tv.Type)
		if astx.IsNamed(t, "net/url", "Values") {
			return true
		}
		if !astx.IsNamed(t, "net/http", "Header") {
			return false
		}
		hdr, ok := ast.Unparen(sel.X).(*ast.SelectorExpr)
		return ok && hdr.Sel.Name == "Header" && isRequestTyped(pass, hdr.X)
	}
	return false
}

func isRequestTyped(pass *analysis.Pass, e ast.Expr) bool {
	tv, ok := pass.TypesInfo.Types[e]
	if !ok {
		return false
	}
	return astx.IsNamed(astx.Deref(tv.Type), "net/http", "Request")
}

func isRequestCookieCall(pass *analysis.Pass, call *ast.CallExpr) bool {
	sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	return ok && sel.Sel.Name == "Cookie" && isRequestTyped(pass, sel.X)
}

func isChildOutputParam(obj types.Object) bool {
	v, ok := obj.(*types.Var)
	if !ok || v.Kind() != types.ParamVar {
		return false
	}
	switch v.Name() {
	case "stderr", "stdout":
	default:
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

func isRequestCookiesCall(pass *analysis.Pass, call *ast.CallExpr) bool {
	sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	return ok && sel.Sel.Name == "Cookies" && isRequestTyped(pass, sel.X)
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
		return isRequestCookiesCall(t.pass, call)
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
		call, ok := ast.Unparen(b).(*ast.CallExpr)
		if !ok {
			continue
		}
		if isRequestCookieCall(t.pass, call) || isRequestCookiesCall(t.pass, call) {
			return true
		}
	}
	return false
}

func isCookieType(t types.Type) bool {
	return astx.IsNamed(astx.Deref(t), "net/http", "Cookie")
}

func (t *taint) structPayload(e ast.Expr) bool {
	typ := t.pass.TypesInfo.TypeOf(e)
	if typ == nil {
		return false
	}
	return t.samePackageStruct(typ)
}

func (t *taint) seamField(e *ast.SelectorExpr) bool {
	sel, ok := t.pass.TypesInfo.Selections[e]
	if !ok || sel.Kind() != types.FieldVal {
		return false
	}
	if !carriesStrings(sel.Type()) {
		return false
	}
	if !t.seamRooted(e.X, 0) {
		return false
	}
	if t.seamWide {
		return true
	}
	if n, ok := astx.Deref(sel.Recv()).(*types.Named); ok {
		return t.carrying[n][e.Sel.Name]
	}
	return false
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
		return false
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
	if !ok {
		return false
	}
	obj := n.Obj()
	if obj == nil || obj.Pkg() != t.pass.Pkg {
		return false
	}
	_, isStruct := n.Underlying().(*types.Struct)
	return isStruct
}

func (t *taint) outboundHeaderMap(e ast.Expr) bool {
	var hdr *ast.SelectorExpr
	if s, ok := ast.Unparen(e).(*ast.SelectorExpr); ok && s.Sel.Name == "Header" {
		hdr = s
	} else if id, ok := ast.Unparen(e).(*ast.Ident); ok {
		if obj, ok := t.pass.TypesInfo.ObjectOf(id).(*types.Var); ok {
			for _, b := range t.bind[obj] {
				if s, ok := ast.Unparen(b).(*ast.SelectorExpr); ok && s.Sel.Name == "Header" {
					hdr = s
					break
				}
			}
		}
	}
	if hdr == nil {
		return false
	}
	return t.requestNotParam(hdr.X, map[types.Object]bool{})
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
	if !ok || obj.Kind() == types.ParamVar {
		return false
	}
	if seen[obj] {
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
	tv, ok := pass.TypesInfo.Types[e]
	if !ok {
		return false
	}
	t := tv.Type
	if tup, ok := t.(*types.Tuple); ok && tup.Len() > 0 {
		t = tup.At(0).Type()
	}
	return astx.IsNamed(astx.Deref(t), "net/http", "Request")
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

var (
	stripName   = regexp.MustCompile(`(?i)strip|scrub|sanitiz|remove|drop`)
	encoderName = regexp.MustCompile(`(?i)escape|quote|encode`)
)

func checkGuardThenScrub(pass *analysis.Pass, f *ast.File) {
	ast.Inspect(f, func(n ast.Node) bool {
		iff, ok := n.(*ast.IfStmt)
		if !ok || iff.Cond == nil {
			return true
		}
		subj := nonEmptyTest(pass, iff.Cond)
		if subj == nil {
			return true
		}
		key := types.ExprString(subj)
		parents := dominance.Parents(iff.Body)
		reassigned := token.NoPos
		ast.Inspect(iff.Body, func(m ast.Node) bool {
			if _, lit := m.(*ast.FuncLit); lit {
				return false
			}
			if as, ok := m.(*ast.AssignStmt); ok && reassigned == token.NoPos {
				for _, l := range as.Lhs {
					if types.ExprString(l) == key {
						reassigned = as.Pos()
					}
				}
			}
			call, ok := m.(*ast.CallExpr)
			if !ok || len(call.Args) != 1 || types.ExprString(ast.Unparen(call.Args[0])) != key {
				return true
			}
			if reassigned != token.NoPos && reassigned < call.Pos() {
				return true
			}
			name := astx.CalleeName(call.Fun)
			if !stripName.MatchString(name) || encoderName.MatchString(name) {
				return true
			}
			if !writtenAsField(pass, parents[call], call) {
				return true
			}
			pass.Reportf(call.Pos(),
				"controlbytes: %s is tested for emptiness before %s strips it: a value made only of stripped bytes passes the test and writes an empty field (an empty SSE \"id:\" line resets Last-Event-ID); strip first, then test the result",
				key, name)
			return true
		})
		return true
	})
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
	lenOf := func(e ast.Expr) ast.Expr {
		call, ok := ast.Unparen(e).(*ast.CallExpr)
		if !ok || len(call.Args) != 1 {
			return nil
		}
		if id, ok := ast.Unparen(call.Fun).(*ast.Ident); ok && id.Name == "len" {
			if _, builtin := pass.TypesInfo.Uses[id].(*types.Builtin); builtin {
				return ast.Unparen(call.Args[0])
			}
		}
		return nil
	}
	intConst := func(e ast.Expr) (int64, bool) {
		tv := pass.TypesInfo.Types[e]
		if tv.Value == nil || tv.Value.Kind() != constant.Int {
			return 0, false
		}
		return constant.Int64Val(tv.Value)
	}
	switch b.Op {
	case token.NEQ:
		for _, pair := range [][2]ast.Expr{{b.X, b.Y}, {b.Y, b.X}} {
			if k, ok := astx.StringConstant(pass, pair[1]); ok && k == "" && astx.IsString(pass.TypesInfo.TypeOf(pair[0])) {
				return ast.Unparen(pair[0])
			}
			if x := lenOf(pair[0]); x != nil {
				if n, ok := intConst(pair[1]); ok && n == 0 && astx.IsString(pass.TypesInfo.TypeOf(x)) {
					return x
				}
			}
		}
	case token.GTR, token.GEQ:
		if x := lenOf(b.X); x != nil && astx.IsString(pass.TypesInfo.TypeOf(x)) {
			if n, ok := intConst(b.Y); ok && (b.Op == token.GTR && n == 0 || b.Op == token.GEQ && n == 1) {
				return x
			}
		}
	}
	return nil
}

func writtenAsField(pass *analysis.Pass, parent ast.Node, call *ast.CallExpr) bool {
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
