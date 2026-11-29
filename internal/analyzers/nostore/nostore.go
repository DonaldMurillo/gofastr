// Package nostore reports a 2xx response body written on a path that resolves
// the caller's identity (a session or current-user reader, an identity field or
// parameter) with no Cache-Control: no-store or private on that path. A shared
// or back/forward cache keys a cookie-authenticated response by URL alone, so
// set Cache-Control: no-store before writing a per-caller body.
package nostore

import (
	"go/ast"
	"go/token"
	"go/types"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/astx"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/dominance"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/pathflow"
	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/types/typeutil"
)

var Analyzer = &analysis.Analyzer{
	Name: "nostore",
	Doc:  "reports a per-caller (principal-resolving) 2xx response written without a Cache-Control directive that suppresses shared storage",
	Run:  run,
}

const nostoreMsg = "2xx response for a resolved principal written without a Cache-Control directive that suppresses shared storage: a shared cache can replay one caller's body at another's URL — set Cache-Control: no-store before the write (the writeCredentialHeaders / admin-gate / mcp-transport spellings), or pin it once in the wrapper this handler is mounted behind"

var resolverName = regexp.MustCompile(`(?i)(currentuser|getuser|sessionfrom|tokenscopes|requireowner|requireauth|verifytoken|readsession|getsession|loadsession|resolvesession|currentsession|allowsession)`)

var resolverName2 = regexp.MustCompile(`(?i)session`)

var verifyish = regexp.MustCompile(`(?i)(verify|require|auth|read|get|load|resolve|current|allow)`)

var identityField = map[string]bool{
	"owner": true, "ownerid": true, "userid": true, "user": true,
	"principal": true, "principalid": true, "caller": true,
	"callerid": true, "sessionid": true,
}

var identityParam = map[string]bool{
	"sess": true, "session": true, "sessid": true, "sessionid": true,
	"userid": true, "user": true, "owner": true, "ownerid": true,
	"principal": true, "caller": true,
}

var identityType = regexp.MustCompile(`(?i)(session|token)`)

type sinkSite struct {
	node        ast.Node
	paramIdx    int
	afterStatus int
	body        *ast.BlockStmt
}

type family struct {
	decl         *ast.FuncDecl
	bodies       []*ast.BlockStmt
	callees      map[*family]bool
	resolves     bool
	cc           map[*ast.BlockStmt]ast.Stmt
	ccCallees    map[*family]bool
	sinks        []sinkSite
	callSites    []*ast.CallExpr
	passthrough  bool
	hasBodyWrite bool
	bindings     map[types.Object]ast.Expr
	decoded      map[types.Object]bool
	requests     map[types.Object]bool
	writers      map[types.Object]bool
}

type forwardPair struct {
	from types.Object
	to   types.Object
}

func run(pass *analysis.Pass) (any, error) {
	funcs := map[string][]*ast.FuncDecl{}
	methods := map[string][]*ast.FuncDecl{}
	var families []*family

	for _, f := range pass.Files {
		if pathflow.IsTestFile(pass, f) {
			continue
		}
		for _, decl := range f.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			fam := &family{decl: fd, callees: map[*family]bool{}, cc: map[*ast.BlockStmt]ast.Stmt{}, ccCallees: map[*family]bool{}, writers: map[types.Object]bool{}}
			fam.bodies = append(fam.bodies, fd.Body)
			astx.CollectLiterals(fd.Body, &fam.bodies)
			families = append(families, fam)
			if fd.Recv == nil {
				funcs[fd.Name.Name] = append(funcs[fd.Name.Name], fd)
			} else if base := astx.RecvBaseName(fd); base != "" {
				methods[base+"."+fd.Name.Name] = append(methods[base+"."+fd.Name.Name], fd)
			}
		}
	}

	byDecl := map[*ast.FuncDecl]*family{}
	for _, fam := range families {
		byDecl[fam.decl] = fam
	}

	var forwards []forwardPair
	wiredInto := map[types.Object]map[*family]bool{}
	addWired := func(param types.Object, f *family) {
		if wiredInto[param] == nil {
			wiredInto[param] = map[*family]bool{}
		}
		wiredInto[param][f] = true
	}

	for _, fam := range families {
		scanFamily(pass, fam)
		for _, body := range fam.bodies {
			ast.Inspect(body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				fam.callSites = append(fam.callSites, call)
				target := astx.ResolveCall(pass, call.Fun, funcs, methods)
				if target != nil {
					if t := byDecl[target]; t != nil && t != fam {
						fam.callees[t] = true
					}
				}
				collectWiring(pass, call, fam, byDecl, funcs, methods, wiredInto, addWired, &forwards)
				return true
			})
		}
	}

	for changed := true; changed; {
		changed = false
		for _, fam := range families {
			for _, body := range fam.bodies {
				for _, stmt := range body.List {
					if existing := fam.cc[body]; existing != nil && existing.Pos() <= stmt.Pos() {
						break
					}
					expr, ok := stmt.(*ast.ExprStmt)
					if !ok {
						continue
					}
					call, ok := ast.Unparen(expr.X).(*ast.CallExpr)
					if !ok {
						continue
					}
					if t := byDecl[astx.ResolveCall(pass, call.Fun, funcs, methods)]; t != nil && t.cc[t.decl.Body] != nil {
						fam.cc[body] = stmt
						changed = true
						break
					}
				}
			}
		}
	}

	for changed := true; changed; {
		changed = false
		for _, fp := range forwards {
			for f := range wiredInto[fp.from] {
				if wiredInto[fp.to] == nil || !wiredInto[fp.to][f] {
					addWired(fp.to, f)
					changed = true
				}
			}
		}
	}
	for param, fs := range wiredInto {
		owner := familyOwningParam(families, param)
		if owner == nil {
			continue
		}
		for f := range fs {
			owner.callees[f] = true
		}
	}

	for _, fam := range families {
		for _, body := range fam.bodies {
			fam.sinks = append(fam.sinks, bodySinks(pass, fam, body, func(call *ast.CallExpr) bool {
				target := byDecl[astx.ResolveCall(pass, call.Fun, funcs, methods)]
				return target != nil && target.cc[target.decl.Body] != nil
			})...)
		}
		for _, call := range fam.callSites {
			if !fam.ccBefore(call) {
				continue
			}
			if t := byDecl[astx.ResolveCall(pass, call.Fun, funcs, methods)]; t != nil && t != fam {
				fam.ccCallees[t] = true
			}
			callee := ast.Unparen(call.Fun)
			if sel, ok := callee.(*ast.SelectorExpr); ok && sel.Sel.Name == "ServeHTTP" {
				callee = ast.Unparen(sel.X)
			}
			if id, ok := callee.(*ast.Ident); ok {
				for target := range wiredInto[pass.TypesInfo.Uses[id]] {
					fam.ccCallees[target] = true
				}
			}
		}
	}

	floods := map[*family]map[*family]bool{}
	floodOf := func(f *family) map[*family]bool {
		if floods[f] == nil {
			seen := map[*family]bool{f: true}
			queue := []*family{f}
			for len(queue) > 0 {
				cur := queue[0]
				queue = queue[1:]
				for next := range cur.callees {
					if !seen[next] {
						seen[next] = true
						queue = append(queue, next)
					}
				}
			}
			floods[f] = seen
		}
		return floods[f]
	}

	uncreditedWalk := func(root *family, visit func(*family, uint64)) {
		type state struct {
			fam   *family
			quiet uint64
		}
		seen := map[state]bool{}
		var queue []state
		push := func(f *family, quiet uint64) {
			if st := (state{f, quiet}); !f.passthrough && !seen[st] {
				seen[st] = true
				queue = append(queue, st)
			}
		}
		push(root, 0)
		for len(queue) > 0 {
			cur := queue[0]
			queue = queue[1:]
			visit(cur.fam, cur.quiet)
			named := map[*family]bool{}
			for _, call := range cur.fam.callSites {
				target := byDecl[astx.ResolveCall(pass, call.Fun, funcs, methods)]
				if target != nil {
					named[target] = true
				}
				if cur.fam.ccBefore(call) {
					continue
				}
				plain := passesWriter(pass, call)
				if target != nil && target != cur.fam && (plain || !ccOK(target, families)) {
					push(target, quietArgs(pass, cur.fam, call, cur.quiet))
				}
				callee := ast.Unparen(call.Fun)
				if sel, ok := callee.(*ast.SelectorExpr); ok && sel.Sel.Name == "ServeHTTP" {
					callee = ast.Unparen(sel.X)
				}
				if id, ok := callee.(*ast.Ident); ok {
					for wired := range wiredInto[pass.TypesInfo.Uses[id]] {
						if plain || !ccOK(wired, families) {
							push(wired, 0)
						}
					}
				}
			}
			for next := range cur.fam.callees {
				if !named[next] && !ccOK(next, families) {
					push(next, 0)
				}
			}
		}
	}

	resolverOK := func(h *family) bool {
		for r := range floodOf(h) {
			if r.resolves {
				return true
			}
		}
		for _, f := range families {
			if f.resolves {
				if _, ok := floodOf(f)[h]; ok {
					return true
				}
			}
		}
		return false
	}

	keepSink := func(r *family, sink sinkSite) bool {
		if sink.paramIdx < 0 {
			sink.paramIdx = sink.afterStatus
		}
		if sink.paramIdx < 0 {
			return true
		}
		anyConst, any2xx := false, false
		for _, w := range families {
			for _, site := range w.callSites {
				if len(site.Args) <= sink.paramIdx {
					continue
				}
				target := astx.ResolveCall(pass, site.Fun, funcs, methods)
				if target != r.decl {
					continue
				}
				switch status2xx(pass, site.Args[sink.paramIdx]) {
				case statusYes:
					anyConst, any2xx = true, true
				case statusNo:
					anyConst = true
				}
			}
		}
		if anyConst {
			return any2xx
		}
		return true
	}

	mounted := map[*ast.BlockStmt]bool{}
	mountedResolves := map[*ast.BlockStmt]bool{}
	for _, fam := range families {
		parents := dominance.Parents(fam.decl.Body)
		for n, parent := range parents {
			lit, ok := n.(*ast.FuncLit)
			if !ok || !mountedHandler(pass, lit, parent, parents) {
				continue
			}
			mounted[lit.Body] = true
			mountedResolves[lit.Body] = bodyResolves(pass, lit.Body)
			for callNode := range ast.Preorder(lit.Body) {
				call, ok := callNode.(*ast.CallExpr)
				if !ok {
					continue
				}
				if target := byDecl[astx.ResolveCall(pass, call.Fun, funcs, methods)]; target != nil {
					for family := range floodOf(target) {
						mountedResolves[lit.Body] = mountedResolves[lit.Body] || family.resolves
					}
				}
			}
		}
	}

	reported := map[ast.Node]bool{}
	for _, fam := range families {
		if !resolverOK(fam) || ccOK(fam, families) {
			continue
		}
		uncreditedWalk(fam, func(r *family, quiet uint64) {
			for _, sink := range r.sinks {
				if (mounted[sink.body] && !mountedResolves[sink.body]) || !keepSink(r, sink) || reported[sink.node] {
					continue
				}
				if quietBit(quiet, sink.paramIdx) || quietBit(quiet, sink.afterStatus) {
					continue
				}
				reported[sink.node] = true
				pass.Reportf(sink.node.Pos(), "%s", nostoreMsg)
			}
		})
	}
	return nil, nil
}

func mountedHandler(pass *analysis.Pass, lit *ast.FuncLit, parent ast.Node, parents map[ast.Node]ast.Node) bool {
	node := ast.Node(lit)
	for ; parent != nil; node, parent = parent, parents[parent] {
		switch expr := parent.(type) {
		case *ast.ParenExpr:
			continue
		case *ast.CallExpr:
			if pass.TypesInfo.Types[expr.Fun].IsType() {
				continue
			}
			fn := typeutil.StaticCallee(pass.TypesInfo, expr)
			if fn == nil {
				return false
			}
			isMux := astx.ReceiverIs(fn, "net/http", "ServeMux") && (fn.Name() == "HandleFunc" || fn.Name() == "Handle")
			isRouter := astx.ReceiverIs(fn, "github.com/DonaldMurillo/gofastr/core/router", "Router")
			return (isMux || isRouter) && slices.ContainsFunc(expr.Args, func(arg ast.Expr) bool { return arg == node })
		default:
			return false
		}
	}
	return false
}

func scanFamily(pass *analysis.Pass, fam *family) {
	for _, body := range fam.bodies {
		_ = body
	}
	for _, obj := range paramObjects(pass, fam) {
		if isResponseWriter(obj.Type()) {
			fam.writers[obj] = true
		}
	}

	scanContext(pass, fam)

	if !fam.resolves {
		fam.resolves = identityParams(pass, fam)
	}
	for _, body := range fam.bodies {
		if !fam.resolves {
			fam.resolves = bodyResolves(pass, body)
		}
		if set := bodySetsCC(pass, body); set != nil {
			fam.cc[body] = set
		}
	}
}

func identityParams(pass *analysis.Pass, fam *family) bool {
	if fam.decl.Type.Params == nil {
		return false
	}
	hasRequest := false
	for _, field := range fam.decl.Type.Params.List {
		if isRequestType(exprType(pass, field.Type)) {
			hasRequest = true
			break
		}
	}
	if !hasRequest {
		return false
	}
	for _, field := range fam.decl.Type.Params.List {
		for _, id := range field.Names {
			if !identityParam[strings.ToLower(id.Name)] {
				continue
			}
			if obj := pass.TypesInfo.ObjectOf(id); obj != nil && identityType.MatchString(obj.Type().String()) {
				return true
			}
		}
	}
	return false
}

func isRequestType(t types.Type) bool {
	named := astx.NamedOf(t)
	return named != nil && named.Obj() != nil && named.Obj().Name() == "Request" &&
		named.Obj().Pkg() != nil && named.Obj().Pkg().Path() == "net/http"
}

func bodyResolves(pass *analysis.Pass, body *ast.BlockStmt) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		if found {
			return false
		}
		switch e := n.(type) {
		case *ast.CallExpr:
			found = resolverCall(pass, e)
		case *ast.SelectorExpr:
			name := strings.ToLower(e.Sel.Name)
			if _, ok := identityField[name]; ok {
				found = true
			}
		}
		return !found
	})
	return found
}

func resolverCall(pass *analysis.Pass, call *ast.CallExpr) bool {
	var name string
	switch fun := call.Fun.(type) {
	case *ast.Ident:
		name = fun.Name
	case *ast.SelectorExpr:
		name = fun.Sel.Name
		if id, ok := fun.X.(*ast.Ident); ok {
			if pn, isPkg := pass.TypesInfo.Uses[id].(*types.PkgName); isPkg {
				if pn.Name() == "auth" && fun.Sel.Name == "Verify" {
					return true
				}
			}
		}
	default:
		return false
	}
	low := strings.ToLower(name)
	if resolverName.MatchString(low) {
		return true
	}
	return resolverName2.MatchString(low) && verifyish.MatchString(low)
}

func bodySetsCC(pass *analysis.Pass, body *ast.BlockStmt) ast.Stmt {
	for _, stmt := range body.List {
		if statementSetsCC(pass, stmt, nil) {
			return stmt
		}
	}
	return nil
}

func statementSetsCC(pass *analysis.Pass, stmt ast.Stmt, helperSetsCC func(*ast.CallExpr) bool) bool {
	switch st := stmt.(type) {
	case *ast.ExprStmt:
		call, ok := ast.Unparen(st.X).(*ast.CallExpr)
		return ok && (isCacheControlSet(pass, call) || helperSetsCC != nil && helperSetsCC(call))
	case *ast.IfStmt:
		return everyArmSetsCC(pass, st)
	}
	return false
}

func everyArmSetsCC(pass *analysis.Pass, st *ast.IfStmt) bool {
	any, suppress := everyArmSetsAnyCC(pass, st)
	return any && suppress
}

func everyArmSetsAnyCC(pass *analysis.Pass, st *ast.IfStmt) (every, suppress bool) {
	armSets := func(b *ast.BlockStmt) (bool, bool) {
		set, sup := false, false
		for _, stmt := range b.List {
			switch s := stmt.(type) {
			case *ast.ExprStmt:
				if call, ok := s.X.(*ast.CallExpr); ok && isCacheControlHeader(call) {
					set = true
					if isCacheControlSet(pass, call) {
						sup = true
					}
				}
			case *ast.IfStmt:
				if e, su := everyArmSetsAnyCC(pass, s); e {
					set = true
					sup = sup || su
				}
			}
		}
		return set, sup
	}
	every, suppress = armSets(st.Body)
	if !every {
		return false, false
	}
	switch e := st.Else.(type) {
	case *ast.BlockStmt:
		ok, sup := armSets(e)
		return ok, suppress || sup
	case *ast.IfStmt:
		ok, sup := everyArmSetsAnyCC(pass, e)
		return ok, suppress || sup
	}
	return false, false
}

func isCacheControlHeader(call *ast.CallExpr) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || (sel.Sel.Name != "Set" && sel.Sel.Name != "Add") || len(call.Args) < 2 {
		return false
	}
	return astx.EqualFoldStringLiteral(call.Args[0], "cache-control")
}

func isCacheControlSet(pass *analysis.Pass, call *ast.CallExpr) bool {
	if !isCacheControlHeader(call) {
		return false
	}
	v, ok := astx.StringConstant(pass, call.Args[1])
	if !ok {
		return true
	}
	return suppressesStorage(v)
}

func suppressesStorage(v string) bool {
	for _, d := range strings.Split(v, ",") {
		d = strings.ToLower(strings.TrimSpace(d))
		if d == "no-store" || d == "private" {
			return true
		}
	}
	return false
}

func scanContext(pass *analysis.Pass, fam *family) {
	fam.bindings = map[types.Object]ast.Expr{}
	fam.decoded = map[types.Object]bool{}
	fam.requests = map[types.Object]bool{}

	for _, obj := range paramObjects(pass, fam) {
		if v, ok := obj.(*types.Var); ok && isRequestType(v.Type()) {
			fam.requests[obj] = true
		}
	}

	for _, body := range fam.bodies {
		ast.Inspect(body, func(n ast.Node) bool {
			switch e := n.(type) {
			case *ast.CallExpr:
				if headerPassthrough(pass, fam, e) {
					fam.passthrough = true
				}
				for _, arg := range e.Args {
					un, ok := arg.(*ast.UnaryExpr)
					if !ok || un.Op != token.AND {
						continue
					}
					id, ok := un.X.(*ast.Ident)
					if !ok {
						continue
					}
					obj := pass.TypesInfo.ObjectOf(id)
					if obj == nil {
						continue
					}
					if exprMentionsRequest(pass, e, fam) {
						fam.decoded[obj] = true
					}
				}
			case *ast.AssignStmt:
				for i, lhs := range e.Lhs {
					if len(e.Rhs) != len(e.Lhs) || i >= len(e.Rhs) {
						continue
					}
					id, ok := lhs.(*ast.Ident)
					if !ok {
						continue
					}
					obj := pass.TypesInfo.ObjectOf(id)
					if obj != nil {
						fam.bindings[obj] = e.Rhs[i]
					}
				}
			case *ast.RangeStmt:
				if rangeSetsWriterHeaders(pass, fam, e) {
					fam.passthrough = true
				}
			}
			return true
		})
	}

	for _, body := range fam.bodies {
		if fam.hasBodyWrite {
			break
		}
		ast.Inspect(body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			if sinkWrite(pass, fam, call) || sinkPrint(pass, fam, call) ||
				sinkRespond(pass, fam, call) {
				fam.hasBodyWrite = true
				return false
			}
			if sinkEncode(pass, fam, call) {
				if len(call.Args) == 1 {
					if lit, ok := ast.Unparen(call.Args[0]).(*ast.CompositeLit); ok && fam.ackLiteral(pass, lit) {
						return true
					}
				}
				fam.hasBodyWrite = true
				return false
			}
			return true
		})
	}
}

func headerPassthrough(pass *analysis.Pass, fam *family, call *ast.CallExpr) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Copy" || len(call.Args) < 2 {
		return false
	}
	return isWriterHeader(pass, fam, call.Args[0])
}

func rangeSetsWriterHeaders(pass *analysis.Pass, fam *family, rng *ast.RangeStmt) bool {
	found := false
	ast.Inspect(rng.Body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || (sel.Sel.Name != "Set" && sel.Sel.Name != "Add") {
			return true
		}
		if isWriterHeader(pass, fam, sel.X) {
			found = true
			return false
		}
		return true
	})
	return found
}

func isWriterHeader(pass *analysis.Pass, fam *family, e ast.Expr) bool {
	call, ok := e.(*ast.CallExpr)
	if !ok || len(call.Args) != 0 {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	return ok && sel.Sel.Name == "Header" && isWriterValue(pass, fam, sel.X)
}

func exprMentionsRequest(pass *analysis.Pass, e ast.Expr, fam *family) bool {
	mentions := false
	ast.Inspect(e, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok {
			if obj := pass.TypesInfo.Uses[id]; obj != nil && fam.requests[obj] {
				mentions = true
				return false
			}
		}
		return true
	})
	return mentions
}

func (fam *family) ackLiteral(pass *analysis.Pass, lit *ast.CompositeLit) bool {
	for _, elt := range lit.Elts {
		e := elt
		if kv, ok := elt.(*ast.KeyValueExpr); ok {
			e = kv.Value
		}
		if !fam.ackValue(pass, e, 0) {
			return false
		}
	}
	return true
}

func (fam *family) ackValue(pass *analysis.Pass, e ast.Expr, depth int) bool {
	if depth > 4 {
		return false
	}
	switch v := ast.Unparen(e).(type) {
	case *ast.BasicLit:
		return true
	case *ast.Ident:
		switch v.Name {
		case "true", "false", "nil":
			return true
		}
		obj := pass.TypesInfo.Uses[v]
		if obj == nil {
			return false
		}
		bound, ok := fam.bindings[obj]
		if !ok {
			return false
		}
		return fam.ackValue(pass, bound, depth+1)
	case *ast.SelectorExpr:
		if id, ok := v.X.(*ast.Ident); ok {
			if obj := pass.TypesInfo.Uses[id]; obj != nil && fam.decoded[obj] {
				return true
			}
		}
		return false
	case *ast.CallExpr:
		return requestAccessor(pass, v, fam)
	case *ast.CompositeLit:
		return fam.ackLiteral(pass, v)
	}
	return false
}

func requestAccessor(pass *analysis.Pass, call *ast.CallExpr, fam *family) bool {
	var name string
	switch fun := call.Fun.(type) {
	case *ast.Ident:
		name = fun.Name
	case *ast.SelectorExpr:
		name = fun.Sel.Name
	default:
		return false
	}
	switch name {
	case "Param", "PathValue", "FormValue", "PostFormValue", "Cookie":
	default:
		return false
	}
	return exprMentionsRequest(pass, call, fam)
}

func bodySinks(pass *analysis.Pass, fam *family, body *ast.BlockStmt, helperSetsCC func(*ast.CallExpr) bool) []sinkSite {
	var consts []int64
	ast.Inspect(body, func(n ast.Node) bool {
		if _, nested := n.(*ast.FuncLit); nested {
			return false
		}
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "WriteHeader" || len(call.Args) != 1 {
			return true
		}
		if tv, ok := pass.TypesInfo.Types[call.Args[0]]; ok && tv.Value != nil {
			if i, err := strconv.ParseInt(tv.Value.String(), 10, 64); err == nil {
				consts = append(consts, i)
			}
		}
		return true
	})
	allNon2xx := len(consts) > 0
	for _, c := range consts {
		if litStatusInt(c) == statusYes {
			allNon2xx = false
			break
		}
	}
	errorBefore := func(ast.Node) bool { return false }
	if allNon2xx {
		errorBefore = func(n ast.Node) bool { return errorStatusBefore(pass, fam, body, n) }
	}

	var sinks []sinkSite
	parent := dominance.Parents(body)
	ast.Inspect(body, func(n ast.Node) bool {
		if _, nested := n.(*ast.FuncLit); nested {
			return false
		}
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		idx := -1
		if errorBefore(call) {
			return true
		}
		if sinkHeader(pass, fam, call) {
			if !fam.hasBodyWrite {
				return true
			}
			idx = statusParamIdx(pass, fam, call)
			sinks = append(sinks, sinkSite{node: call, paramIdx: idx, afterStatus: -1, body: body})
		} else if sinkEncode(pass, fam, call) {
			if len(call.Args) == 1 {
				if lit, ok := ast.Unparen(call.Args[0]).(*ast.CompositeLit); ok && fam.ackLiteral(pass, lit) {
					return true
				}
			}
			sinks = append(sinks, sinkSite{node: call, paramIdx: -1, afterStatus: statusParamBefore(pass, fam, body, call), body: body})
		} else if sinkWrite(pass, fam, call) ||
			sinkPrint(pass, fam, call) || sinkRespond(pass, fam, call) {
			sinks = append(sinks, sinkSite{node: call, paramIdx: -1, afterStatus: statusParamBefore(pass, fam, body, call), body: body})
		} else {
			return true
		}
		for _, list := range dominance.Prefix(call, parent, body) {
			for _, stmt := range list {
				if statementSetsCC(pass, stmt, helperSetsCC) {
					sinks = sinks[:len(sinks)-1]
					return true
				}
			}
		}
		return true
	})
	return sinks
}

func errorStatusBefore(pass *analysis.Pass, fam *family, body *ast.BlockStmt, n ast.Node) bool {
	return stmtBefore(body, n, func(st ast.Stmt) bool { return isErrorStatusStmt(pass, fam, st) })
}

func statusParamBefore(pass *analysis.Pass, fam *family, body *ast.BlockStmt, n ast.Node) int {
	idx := -1
	stmtBefore(body, n, func(st ast.Stmt) bool {
		es, ok := st.(*ast.ExprStmt)
		if !ok {
			return false
		}
		call, ok := ast.Unparen(es.X).(*ast.CallExpr)
		if !ok {
			return false
		}
		if sel, ok := call.Fun.(*ast.SelectorExpr); !ok || sel.Sel.Name != "WriteHeader" || !isWriterValue(pass, fam, sel.X) {
			return false
		}
		idx = statusParamIdx(pass, fam, call)
		return idx >= 0
	})
	return idx
}

func stmtBefore(body *ast.BlockStmt, n ast.Node, match func(ast.Stmt) bool) bool {
	var path []ast.Node
	var stack []ast.Node
	ast.Inspect(body, func(x ast.Node) bool {
		if path != nil {
			return false
		}
		if x == nil {
			stack = stack[:len(stack)-1]
			return true
		}
		stack = append(stack, x)
		if x == n {
			path = append([]ast.Node(nil), stack...)
			return false
		}
		return true
	})
	for i := len(path) - 2; i >= 0; i-- {
		var list []ast.Stmt
		switch c := path[i].(type) {
		case *ast.BlockStmt:
			list = c.List
		case *ast.CaseClause:
			list = c.Body
		case *ast.CommClause:
			list = c.Body
		default:
			continue
		}
		for _, st := range list {
			if st == path[i+1] {
				break
			}
			if match(st) {
				return true
			}
		}
	}
	return false
}

func isErrorStatusStmt(pass *analysis.Pass, fam *family, st ast.Stmt) bool {
	es, ok := st.(*ast.ExprStmt)
	if !ok {
		return false
	}
	call, ok := ast.Unparen(es.X).(*ast.CallExpr)
	if !ok || len(call.Args) != 1 {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "WriteHeader" || !isWriterValue(pass, fam, sel.X) {
		return false
	}
	return status2xx(pass, call.Args[0]) == statusNo
}

func (fam *family) ccBefore(node ast.Node) bool {
	for body, set := range fam.cc {
		if set.End() <= node.Pos() && node.End() <= body.End() {
			return true
		}
	}
	return false
}

func statusParamIdx(pass *analysis.Pass, fam *family, call *ast.CallExpr) int {
	if len(call.Args) != 1 {
		return -1
	}
	id, ok := ast.Unparen(call.Args[0]).(*ast.Ident)
	if !ok {
		return -1
	}
	return paramIndex(pass, fam, pass.TypesInfo.Uses[id])
}

func paramIndex(pass *analysis.Pass, fam *family, obj types.Object) int {
	if obj == nil || fam.decl.Type.Params == nil {
		return -1
	}
	idx := 0
	for _, field := range fam.decl.Type.Params.List {
		for _, pid := range field.Names {
			if pass.TypesInfo.ObjectOf(pid) == obj {
				return idx
			}
			idx++
		}
	}
	return -1
}

func sinkWrite(pass *analysis.Pass, fam *family, call *ast.CallExpr) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Write" {
		return false
	}
	return isWriterValue(pass, fam, sel.X)
}

func sinkEncode(pass *analysis.Pass, fam *family, call *ast.CallExpr) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Encode" {
		return false
	}
	newEnc, ok := sel.X.(*ast.CallExpr)
	if !ok {
		return false
	}
	if id, ok := newEnc.Fun.(*ast.SelectorExpr); !ok || id.Sel.Name != "NewEncoder" {
		return false
	}
	if len(newEnc.Args) != 1 {
		return false
	}
	return isWriterValue(pass, fam, newEnc.Args[0])
}

func sinkHeader(pass *analysis.Pass, fam *family, call *ast.CallExpr) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "WriteHeader" {
		return false
	}
	if !isWriterValue(pass, fam, sel.X) || len(call.Args) != 1 {
		return false
	}
	switch status2xx(pass, call.Args[0]) {
	case statusYes:
		return true
	case statusNo:
		return false
	}
	return true
}

func sinkPrint(pass *analysis.Pass, fam *family, call *ast.CallExpr) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	switch sel.Sel.Name {
	case "Fprint", "Fprintf", "Fprintln", "WriteString":
	default:
		return false
	}
	if len(call.Args) == 0 {
		return false
	}
	return isWriterValue(pass, fam, call.Args[0])
}

func sinkRespond(pass *analysis.Pass, fam *family, call *ast.CallExpr) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	if !strings.HasPrefix(sel.Sel.Name, "Respond") {
		return false
	}
	if len(call.Args) == 0 {
		return false
	}
	return isWriterValue(pass, fam, call.Args[0])
}

const (
	statusYes = iota
	statusNo
	statusVar
)

func status2xx(pass *analysis.Pass, e ast.Expr) int {
	switch v := e.(type) {
	case *ast.BasicLit:
		if v.Kind != token.INT {
			return statusVar
		}
		return litStatus(v.Value)
	case *ast.Ident, *ast.SelectorExpr:
		if tv, ok := pass.TypesInfo.Types[e]; ok {
			if val := tv.Value; val != nil {
				if i, err := strconv.ParseInt(val.String(), 10, 64); err == nil {
					return litStatusInt(i)
				}
			}
		}
		return statusVar
	}
	return statusVar
}

func litStatus(s string) int {
	if i, err := strconv.ParseInt(s, 10, 64); err != nil {
		return statusVar
	} else {
		return litStatusInt(i)
	}
}

func litStatusInt(n int64) int {
	if n >= 200 && n <= 299 && n != 204 && n != 205 {
		return statusYes
	}
	return statusNo
}

func isWriterValue(pass *analysis.Pass, fam *family, e ast.Expr) bool {
	id, ok := e.(*ast.Ident)
	if !ok {
		return false
	}
	obj := pass.TypesInfo.Uses[id]
	if obj == nil {
		return false
	}
	if fam.writers[obj] {
		return true
	}
	if bound, ok := fam.bindings[obj]; ok {
		if bid, ok := bound.(*ast.Ident); ok {
			if bobj := pass.TypesInfo.Uses[bid]; bobj != nil {
				return fam.writers[bobj]
			}
		}
	}
	return false
}

func ccOK(fam *family, families []*family) bool {
	if fam.passthrough {
		return true
	}
	for _, other := range families {
		if other.ccCallees[fam] {
			return true
		}
	}
	return false
}

func collectWiring(pass *analysis.Pass, call *ast.CallExpr, fam *family, byDecl map[*ast.FuncDecl]*family,
	funcs, methods map[string][]*ast.FuncDecl, wiredInto map[types.Object]map[*family]bool,
	addWired func(types.Object, *family), forwards *[]forwardPair) {

	var calleeParams []types.Object
	var calleeFamily *family
	if target := astx.ResolveCall(pass, call.Fun, funcs, methods); target != nil {
		calleeFamily = byDecl[target]
		calleeParams = funcTypeParams(pass, target.Type)
	} else if id, ok := call.Fun.(*ast.Ident); ok {
		if lit := boundLiteral(pass, fam, id); lit != nil {
			calleeParams = funcTypeParams(pass, lit.Type)
		}
	}
	if len(calleeParams) == 0 || len(call.Args) == 0 {
		return
	}

	for i, arg := range call.Args {
		if i >= len(calleeParams) {
			break
		}
		switch a := arg.(type) {
		case *ast.SelectorExpr, *ast.Ident:
			if target := astx.ResolveCall(pass, a, funcs, methods); false {
				_ = target
			}
			if hf := handlerFamilyOf(pass, arg, funcs, methods, byDecl); hf != nil {
				if calleeFamily != nil {
					calleeFamily.callees[hf] = true
				}
				addWired(calleeParams[i], hf)
			} else if obj := funcTypedParam(pass, fam, arg); obj != nil {
				*forwards = append(*forwards, forwardPair{from: obj, to: calleeParams[i]})
			}
		case *ast.CallExpr:
			if hf := handlerFamilyOf(pass, arg, funcs, methods, byDecl); hf != nil {
				if calleeFamily != nil {
					calleeFamily.callees[hf] = true
				}
				addWired(calleeParams[i], hf)
			}
		}
	}
}

func handlerFamilyOf(pass *analysis.Pass, e ast.Expr, funcs, methods map[string][]*ast.FuncDecl, byDecl map[*ast.FuncDecl]*family) *family {
	if !exprHandlerShaped(pass, e) {
		return nil
	}
	var target *ast.FuncDecl
	switch v := ast.Unparen(e).(type) {
	case *ast.CallExpr:
		switch fun := v.Fun.(type) {
		case *ast.Ident:
			if decls := funcs[fun.Name]; len(decls) == 1 {
				target = decls[0]
			}
		case *ast.SelectorExpr:
			if base := astx.ReceiverTypeName(pass, fun.X); base != "" {
				if decls := methods[base+"."+fun.Sel.Name]; len(decls) == 1 {
					target = decls[0]
				}
			}
		}
	case *ast.SelectorExpr:
		if id, ok := v.X.(*ast.Ident); ok {
			if _, isPkg := pass.TypesInfo.Uses[id].(*types.PkgName); isPkg {
				return nil
			}
		}
		if base := astx.ReceiverTypeName(pass, v.X); base != "" {
			if decls := methods[base+"."+v.Sel.Name]; len(decls) == 1 {
				target = decls[0]
			}
		}
	case *ast.Ident:
		if decls := funcs[v.Name]; len(decls) == 1 {
			target = decls[0]
		}
	}
	if target == nil {
		return nil
	}
	return byDecl[target]
}

func exprHandlerShaped(pass *analysis.Pass, e ast.Expr) bool {
	t := exprType(pass, e)
	if t == nil {
		return false
	}
	return handlerTypeShaped(t)
}

func exprType(pass *analysis.Pass, e ast.Expr) types.Type {
	if id, ok := e.(*ast.Ident); ok {
		if obj := pass.TypesInfo.Uses[id]; obj != nil {
			return obj.Type()
		}
	}
	if tv, ok := pass.TypesInfo.Types[e]; ok {
		return tv.Type
	}
	return nil
}

func handlerTypeShaped(t types.Type) bool {
	if sig, ok := t.Underlying().(*types.Signature); ok {
		return handlerShaped(sig)
	}
	return false
}

func handlerShaped(sig *types.Signature) bool {
	params := sig.Params()
	if params == nil || params.Len() < 2 {
		return false
	}
	if !isResponseWriter(params.At(0).Type()) {
		return false
	}
	second := params.At(1).Type()
	named, ok := second.(*types.Named)
	if !ok {
		ptr, isPtr := second.(*types.Pointer)
		if !isPtr {
			return false
		}
		named, ok = ptr.Elem().(*types.Named)
	}
	if !ok || named == nil || named.Obj() == nil {
		return false
	}
	return named.Obj().Name() == "Request" && named.Obj().Pkg().Path() == "net/http"
}

func quietBit(quiet uint64, idx int) bool {
	return idx >= 0 && idx < 64 && quiet&(1<<idx) != 0
}

func quietArgs(pass *analysis.Pass, fam *family, call *ast.CallExpr, quiet uint64) uint64 {
	var out uint64
	for i, arg := range call.Args {
		if i >= 64 {
			break
		}
		if status2xx(pass, arg) == statusNo {
			out |= 1 << i
			continue
		}
		id, ok := ast.Unparen(arg).(*ast.Ident)
		if !ok {
			continue
		}
		obj := pass.TypesInfo.Uses[id]
		if j := paramIndex(pass, fam, obj); quietBit(quiet, j) && staysNon2xx(pass, fam, obj) {
			out |= 1 << i
		}
	}
	return out
}

func staysNon2xx(pass *analysis.Pass, fam *family, obj types.Object) bool {
	ok := true
	for _, body := range fam.bodies {
		ast.Inspect(body, func(n ast.Node) bool {
			switch st := n.(type) {
			case *ast.AssignStmt:
				for i, lhs := range st.Lhs {
					id, isIdent := ast.Unparen(lhs).(*ast.Ident)
					if !isIdent || pass.TypesInfo.ObjectOf(id) != obj {
						continue
					}
					if len(st.Lhs) != len(st.Rhs) || st.Tok != token.ASSIGN || status2xx(pass, st.Rhs[i]) != statusNo {
						ok = false
					}
				}
			case *ast.IncDecStmt:
				if id, isIdent := ast.Unparen(st.X).(*ast.Ident); isIdent && pass.TypesInfo.ObjectOf(id) == obj {
					ok = false
				}
			case *ast.UnaryExpr:
				if id, isIdent := ast.Unparen(st.X).(*ast.Ident); isIdent && st.Op == token.AND && pass.TypesInfo.ObjectOf(id) == obj {
					ok = false
				}
			}
			return ok
		})
	}
	return ok
}

func passesWriter(pass *analysis.Pass, call *ast.CallExpr) bool {
	return slices.ContainsFunc(call.Args, func(arg ast.Expr) bool {
		t := pass.TypesInfo.TypeOf(arg)
		return t != nil && isResponseWriter(t)
	})
}

func isResponseWriter(t types.Type) bool {
	if named, ok := t.(*types.Named); ok && named.Obj() != nil &&
		named.Obj().Name() == "ResponseWriter" && named.Obj().Pkg() != nil &&
		named.Obj().Pkg().Path() == "net/http" {
		return true
	}
	iface, ok := t.Underlying().(*types.Interface)
	if !ok {
		return false
	}
	var header, write, writeHeader bool
	for i := 0; i < iface.NumMethods(); i++ {
		switch iface.Method(i).Name() {
		case "Header":
			header = true
		case "Write":
			write = true
		case "WriteHeader":
			writeHeader = true
		}
	}
	return header && write && writeHeader
}

func funcTypedParam(pass *analysis.Pass, fam *family, e ast.Expr) types.Object {
	id, ok := e.(*ast.Ident)
	if !ok {
		return nil
	}
	obj := pass.TypesInfo.Uses[id]
	if obj == nil {
		return nil
	}
	if _, ok := obj.Type().Underlying().(*types.Signature); !ok {
		return nil
	}
	return obj
}

func boundLiteral(pass *analysis.Pass, fam *family, id *ast.Ident) *ast.FuncLit {
	obj := pass.TypesInfo.Uses[id]
	if obj == nil {
		return nil
	}
	for _, body := range fam.bodies {
		var found *ast.FuncLit
		ast.Inspect(body, func(n ast.Node) bool {
			assign, ok := n.(*ast.AssignStmt)
			if !ok || len(assign.Lhs) != len(assign.Rhs) {
				return true
			}
			for i, lhs := range assign.Lhs {
				lid, ok := lhs.(*ast.Ident)
				if !ok {
					continue
				}
				if pass.TypesInfo.Defs[lid] != obj {
					continue
				}
				if lit, ok := assign.Rhs[i].(*ast.FuncLit); ok {
					found = lit
					return false
				}
			}
			return true
		})
		if found != nil {
			return found
		}
	}
	return nil
}

func familyOwningParam(families []*family, param types.Object) *family {
	for _, fam := range families {
		if fam.decl.Pos() <= param.Pos() && param.Pos() < fam.decl.End() {
			return fam
		}
	}
	return nil
}

func paramObjects(pass *analysis.Pass, fam *family) []types.Object {
	out := funcTypeParams(pass, fam.decl.Type)
	for _, body := range fam.bodies {
		ast.Inspect(body, func(n ast.Node) bool {
			if lit, ok := n.(*ast.FuncLit); ok {
				out = append(out, funcTypeParams(pass, lit.Type)...)
			}
			return true
		})
	}
	return out
}

func funcTypeParams(pass *analysis.Pass, ft *ast.FuncType) []types.Object {
	var out []types.Object
	if ft.Params == nil {
		return nil
	}
	for _, field := range ft.Params.List {
		for _, id := range field.Names {
			if obj := pass.TypesInfo.ObjectOf(id); obj != nil {
				out = append(out, obj)
			}
		}
	}
	return out
}
