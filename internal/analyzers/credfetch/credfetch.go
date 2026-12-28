// Package credfetch reports an http.Client with no CheckRedirect that
// carries a credential-bearing request (a secret or code form, an
// Authorization or API-key header, a token-endpoint URL): Go's default
// policy re-sends the credential to whatever host a redirect names.
// Refuse redirects with a CheckRedirect that returns
// http.ErrUseLastResponse.
package credfetch

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/astx"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/httpshape"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/localflow"
)

var Analyzer = &analysis.Analyzer{
	Name: "credfetch",
	Doc:  "reports http.Clients that carry credential-bearing requests without a CheckRedirect policy",
	Run:  run,
}

const redirectMsg = "http.Client with no CheckRedirect on a credential-bearing fetch: a 3xx re-sends the credential (the body verbatim on 307/308, the headers always) to whatever host the redirect names — refuse redirects, CheckRedirect returning http.ErrUseLastResponse (battery/auth oidcNoRedirect)"

var formCred = map[string]bool{
	"clientsecret": true, "password": true, "passwd": true,
	"secret": true, "token": true, "code": true,
	"apikey": true, "refreshtoken": true, "accesstoken": true,
}

var headerCred = map[string]bool{
	"authorization": true, "proxy-authorization": true,
	"x-api-key": true, "api-key": true,
}

type state int

const (
	stateUnknown state = iota
	stateUnset
	stateGuarded
)

type verdict struct {
	state state
	node  ast.Node
}

type pkgCtx struct {
	pass       *analysis.Pass
	varLit     map[*types.Var]ast.Expr
	fnBindings map[*ast.FuncDecl]map[types.Object]ast.Expr
	fields     map[string]verdict
	funcRet    map[*types.Func]verdict
}

func run(pass *analysis.Pass) (any, error) {
	ctx := &pkgCtx{
		pass:       pass,
		varLit:     map[*types.Var]ast.Expr{},
		fnBindings: map[*ast.FuncDecl]map[types.Object]ast.Expr{},
		fields:     map[string]verdict{},
		funcRet:    map[*types.Func]verdict{},
	}
	ctx.collect()
	reported := map[token.Pos]bool{}
	for _, fd := range astx.FuncsWithBodies(pass) {
		ctx.checkFunc(fd, reported)
	}
	return nil, nil
}

func (c *pkgCtx) collect() {
	for _, file := range astx.ProdFiles(c.pass) {
		c.collectTopDecls(file)
		for _, decl := range file.Decls {
			if fd, ok := decl.(*ast.FuncDecl); ok && fd.Body != nil {
				c.collectBodyFields(fd)
			}
		}
	}
}

func (c *pkgCtx) collectTopDecls(file *ast.File) {
	for _, decl := range file.Decls {
		switch v := decl.(type) {
		case *ast.GenDecl:
			if v.Tok == token.VAR {
				c.collectVarSpecs(v)
			}
		case *ast.FuncDecl:
			c.collectFuncReturns(v)
		}
	}
}

func (c *pkgCtx) collectVarSpecs(gd *ast.GenDecl) {
	for _, spec := range gd.Specs {
		vs, ok := spec.(*ast.ValueSpec)
		if !ok {
			continue
		}
		for i, name := range vs.Names {
			if i < len(vs.Values) && c.isClientType(vs.Values[i]) {
				if obj, ok := c.pass.TypesInfo.ObjectOf(name).(*types.Var); ok {
					c.varLit[obj] = vs.Values[i]
				}
			}
		}
	}
}

func (c *pkgCtx) collectBodyFields(fd *ast.FuncDecl) {
	c.fnBindings[fd] = localflow.LastBindings(c.pass, fd.Body, true)
	ast.Inspect(fd.Body, func(n ast.Node) bool {
		switch v := n.(type) {
		case *ast.CompositeLit:
			c.collectLitClientFields(v, fd)
		case *ast.AssignStmt:
			c.collectAssignClientFields(v, fd)
		}
		return true
	})
}

func (c *pkgCtx) collectLitClientFields(lit *ast.CompositeLit, fd *ast.FuncDecl) {
	for field, val := range astx.StructLitFields(c.pass, lit) {
		if c.isClientType(val) {
			if k := c.fieldKeyOfLit(lit, field.Name()); k != "" {
				c.noteField(k, c.classify(val, fd, nil, 0))
			}
		}
	}
}

func (c *pkgCtx) collectAssignClientFields(as *ast.AssignStmt, fd *ast.FuncDecl) {
	for i, lhs := range as.Lhs {
		sel, ok := lhs.(*ast.SelectorExpr)
		if ok && i < len(as.Rhs) && c.isClientType(as.Rhs[i]) {
			if k := c.fieldKeyOfSel(sel); k != "" {
				c.noteField(k, c.classify(as.Rhs[i], fd, nil, 0))
			}
		}
	}
}

func (c *pkgCtx) collectFuncReturns(fd *ast.FuncDecl) {
	if fd.Type == nil || fd.Type.Results == nil || len(fd.Type.Results.List) != 1 ||
		!c.isClientType(fd.Type.Results.List[0].Type) || fd.Body == nil {
		return
	}
	if c.fnBindings[fd] == nil {
		c.fnBindings[fd] = localflow.LastBindings(c.pass, fd.Body, true)
	}
	checked := c.checkedRedirectLocals(fd.Body)
	if v := c.classifyReturns(fd, checked); v.state != stateUnknown {
		if fn, ok := c.pass.TypesInfo.ObjectOf(fd.Name).(*types.Func); ok {
			c.funcRet[fn] = v
		}
	}
}

func (c *pkgCtx) checkedRedirectLocals(body *ast.BlockStmt) map[string]bool {
	checked := map[string]bool{}
	ast.Inspect(body, func(n ast.Node) bool {
		a, ok := n.(*ast.AssignStmt)
		if !ok {
			return true
		}
		for i, lhs := range a.Lhs {
			if sel, ok := lhs.(*ast.SelectorExpr); ok && sel.Sel.Name == "CheckRedirect" && !c.nilRHS(a, i) {
				if id, ok := sel.X.(*ast.Ident); ok {
					checked[id.Name] = true
				}
			}
		}
		return true
	})
	return checked
}

func (c *pkgCtx) classifyReturns(fd *ast.FuncDecl, checked map[string]bool) verdict {
	overall := verdict{state: stateUnknown}
	ast.Inspect(fd.Body, func(n ast.Node) bool {
		ret, ok := n.(*ast.ReturnStmt)
		if !ok || overall.state == stateGuarded {
			return overall.state != stateGuarded
		}
		for _, e := range ret.Results {
			v := c.classify(e, fd, checked, 0)
			if v.state == stateGuarded {
				overall = v
				return false
			}
			if v.state == stateUnset && overall.state == stateUnknown {
				overall = v
			}
		}
		return true
	})
	return overall
}

func (c *pkgCtx) noteField(key string, v verdict) {
	prev, ok := c.fields[key]
	if !ok || prev.state == stateUnknown || (prev.state == stateUnset && v.state == stateGuarded) {
		c.fields[key] = v
	}
}

func (c *pkgCtx) classify(e ast.Expr, fn *ast.FuncDecl, checkedLocal map[string]bool, depth int) verdict {
	if depth > 4 || e == nil {
		return verdict{stateUnknown, nil}
	}
	switch v := ast.Unparen(e).(type) {
	case *ast.UnaryExpr:
		if v.Op == token.AND {
			return c.classify(v.X, fn, checkedLocal, depth+1)
		}
	case *ast.CompositeLit:
		return c.classifyClientLit(v)
	case *ast.Ident:
		return c.classifyIdent(v, fn, checkedLocal, depth)
	case *ast.SelectorExpr:
		if vr, ok := c.fields[c.fieldKeyOfSel(v)]; ok {
			return vr
		}
	case *ast.CallExpr:
		if callee := astx.Callee(c.pass, v.Fun); callee != nil {
			if vr, ok := c.funcRet[callee]; ok {
				return vr
			}
		}
	}
	return verdict{stateUnknown, nil}
}

func (c *pkgCtx) classifyClientLit(lit *ast.CompositeLit) verdict {
	if !c.isClientType(lit.Type) {
		return verdict{stateUnknown, nil}
	}
	for field, val := range astx.StructLitFields(c.pass, lit) {
		if field.Name() == "CheckRedirect" && !c.isNil(val) {
			return verdict{stateGuarded, lit}
		}
	}
	return verdict{stateUnset, lit}
}

func (c *pkgCtx) classifyIdent(id *ast.Ident, fn *ast.FuncDecl, checkedLocal map[string]bool, depth int) verdict {
	if checkedLocal[id.Name] {
		return verdict{stateGuarded, id}
	}
	obj, ok := c.pass.TypesInfo.ObjectOf(id).(*types.Var)
	if !ok {
		return verdict{stateUnknown, nil}
	}
	if lit, ok := c.varLit[obj]; ok {
		return c.classify(lit, nil, nil, depth)
	}
	if fn != nil {
		if b, ok := c.fnBindings[fn][obj]; ok {
			return c.classify(b, fn, checkedLocal, depth+1)
		}
	}
	return verdict{stateUnknown, nil}
}

func (c *pkgCtx) checkFunc(fd *ast.FuncDecl, reported map[token.Pos]bool) {
	bound := c.fnBindings[fd]
	if bound == nil {
		bound = map[types.Object]ast.Expr{}
	}
	f := &fnCtx{c: c, decl: fd, bound: bound, checked: c.checkedRedirectLocals(fd.Body)}
	ast.Inspect(fd.Body, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok {
			f.checkClientDo(call, reported)
		}
		return true
	})
}

type fnCtx struct {
	c       *pkgCtx
	decl    *ast.FuncDecl
	bound   map[types.Object]ast.Expr
	checked map[string]bool
}

func (f *fnCtx) checkClientDo(call *ast.CallExpr, reported map[token.Pos]bool) {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Do" || len(call.Args) != 1 || !f.c.isClientType(sel.X) {
		return
	}
	method := astx.Callee(f.c.pass, sel)
	if method == nil || !astx.ReceiverIs(method, "net/http", "Client") {
		return
	}
	cred := f.credential(call.Args[0])
	if cred == "" {
		return
	}
	if v := f.classifyRecv(sel.X); v.state == stateUnset && v.node != nil && !reported[v.node.Pos()] {
		reported[v.node.Pos()] = true
		f.c.pass.Reportf(v.node.Pos(), "%s (%s)", redirectMsg, cred)
	}
}

func (f *fnCtx) classifyRecv(e ast.Expr) verdict {
	return f.c.classify(e, f.decl, f.checked, 0)
}

func (f *fnCtx) credential(req ast.Expr) string {
	call := f.requestCall(req, 0)
	if call == nil {
		return ""
	}
	urlIdx := 1
	if calleeName(f.c.pass, call.Fun) == "net/http.NewRequestWithContext" {
		urlIdx = 2
	}
	if name := urlName(astx.ArgAt(call, urlIdx)); name != "" {
		return name
	}
	if reqObj, ok := astx.RootObj(f.c.pass, req).(*types.Var); ok {
		if key := f.headerCredential(reqObj); key != "" {
			return key
		}
	}
	if len(call.Args) >= 3 {
		return f.formCredential(call.Args[len(call.Args)-1])
	}
	return ""
}

func (f *fnCtx) headerCredential(req *types.Var) string {
	found := ""
	ast.Inspect(f.decl.Body, func(n ast.Node) bool {
		if found != "" {
			return false
		}
		switch v := n.(type) {
		case *ast.CallExpr:
			found = f.headerCredInCall(v, req)
		case *ast.AssignStmt:
			found = f.headerCredInAssign(v, req)
		}
		return found == ""
	})
	return found
}

func (f *fnCtx) onReqHeader(x ast.Expr, req *types.Var) bool {
	inner, ok := ast.Unparen(x).(*ast.SelectorExpr)
	if !ok || inner.Sel.Name != "Header" {
		return false
	}
	id, ok := inner.X.(*ast.Ident)
	return ok && f.c.pass.TypesInfo.ObjectOf(id) == req
}

func (f *fnCtx) judgeHeaderKey(k ast.Expr) string {
	if key, ok := astx.StringConstant(f.c.pass, k); ok {
		if headerCred[strings.ToLower(key)] {
			return fmt.Sprintf("%s header", key)
		}
		return ""
	}
	if m := f.configuredHeaderMap(k); m != "" {
		return "configured header map " + m
	}
	return ""
}

func (f *fnCtx) headerCredInCall(call *ast.CallExpr, req *types.Var) string {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || len(call.Args) != 2 {
		return ""
	}
	if sel.Sel.Name == "SetBasicAuth" {
		if id, ok := ast.Unparen(sel.X).(*ast.Ident); ok && f.c.pass.TypesInfo.ObjectOf(id) == req {
			return "Authorization header (SetBasicAuth)"
		}
		return ""
	}
	if (sel.Sel.Name == "Set" || sel.Sel.Name == "Add") && f.onReqHeader(sel.X, req) {
		return f.judgeHeaderKey(call.Args[0])
	}
	return ""
}

func (f *fnCtx) headerCredInAssign(as *ast.AssignStmt, req *types.Var) string {
	for _, lhs := range as.Lhs {
		if ix, ok := ast.Unparen(lhs).(*ast.IndexExpr); ok && f.onReqHeader(ix.X, req) {
			if hit := f.judgeHeaderKey(ix.Index); hit != "" {
				return hit
			}
		}
	}
	return ""
}

func (f *fnCtx) configuredHeaderMap(key ast.Expr) string {
	id, ok := ast.Unparen(key).(*ast.Ident)
	if !ok {
		return ""
	}
	obj := f.c.pass.TypesInfo.ObjectOf(id)
	if obj == nil {
		return ""
	}
	out := ""
	ast.Inspect(f.decl.Body, func(n ast.Node) bool {
		if rs, ok := n.(*ast.RangeStmt); out == "" && ok {
			out = f.headerMapRange(rs, obj)
		}
		return out == ""
	})
	return out
}

func (f *fnCtx) headerMapRange(rs *ast.RangeStmt, obj types.Object) string {
	kid, ok := rs.Key.(*ast.Ident)
	if !ok || f.c.pass.TypesInfo.ObjectOf(kid) != obj {
		return ""
	}
	if _, isMap := astx.MapUnderlying(f.c.pass, rs.X); !isMap {
		return ""
	}
	name := headerMapName(f.c.pass, rs.X)
	if strings.Contains(strings.ToLower(name), "header") {
		return exprPath(rs.X)
	}
	return ""
}

func headerMapName(pass *analysis.Pass, e ast.Expr) string {
	switch x := ast.Unparen(e).(type) {
	case *ast.Ident:
		return x.Name
	case *ast.SelectorExpr:
		t := pass.TypesInfo.TypeOf(x.X)
		if httpshape.IsRequest(t) || astx.IsNamedDeref(t, "net/http", "Response") {
			return ""
		}
		return x.Sel.Name
	}
	return ""
}

func urlName(e ast.Expr) string {
	if e == nil {
		return ""
	}
	lower := strings.ToLower(exprPath(e))
	if strings.Contains(lower, "tokenurl") || strings.Contains(lower, "tokenendpoint") {
		return "token-endpoint URL"
	}
	return ""
}

func (f *fnCtx) formCredential(body ast.Expr) string {
	obj := f.encodedFormReceiver(body)
	if obj == nil {
		return ""
	}
	if hit := f.formCredInCalls(obj); hit != "" {
		return hit
	}
	return f.formCredInLit(obj)
}

func (f *fnCtx) encodedFormReceiver(body ast.Expr) *types.Var {
	enc := f.c.unwrapEncode(body)
	if enc == nil {
		return nil
	}
	sel, ok := enc.Fun.(*ast.SelectorExpr)
	if !ok {
		return nil
	}
	recv, ok := sel.X.(*ast.Ident)
	if !ok {
		return nil
	}
	obj, _ := f.c.pass.TypesInfo.ObjectOf(recv).(*types.Var)
	return obj
}

func (f *fnCtx) formCredInCalls(obj *types.Var) string {
	found := ""
	ast.Inspect(f.decl.Body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if found != "" || !ok || len(call.Args) < 2 {
			return found == ""
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || (sel.Sel.Name != "Set" && sel.Sel.Name != "Add") {
			return true
		}
		if id, ok := sel.X.(*ast.Ident); ok && f.c.pass.TypesInfo.ObjectOf(id) == obj {
			if key, ok := astx.StringConstant(f.c.pass, call.Args[0]); ok && formCred[normalizeKey(key)] {
				found = fmt.Sprintf("form key %q", key)
			}
		}
		return found == ""
	})
	return found
}

func (f *fnCtx) formCredInLit(obj *types.Var) string {
	lit, ok := f.bound[obj].(*ast.CompositeLit)
	if !ok {
		return ""
	}
	for _, elt := range lit.Elts {
		if kv, ok := elt.(*ast.KeyValueExpr); ok {
			if key, ok := astx.StringConstant(f.c.pass, kv.Key); ok && formCred[normalizeKey(key)] {
				return fmt.Sprintf("form key %q", key)
			}
		}
	}
	return ""
}

func (f *fnCtx) requestCall(e ast.Expr, depth int) *ast.CallExpr {
	if depth > 3 {
		return nil
	}
	switch v := e.(type) {
	case *ast.Ident:
		if b, ok := f.bound[f.c.pass.TypesInfo.ObjectOf(v)]; ok {
			return f.requestCall(b, depth+1)
		}
	case *ast.CallExpr:
		switch calleeName(f.c.pass, v.Fun) {
		case "net/http.NewRequest", "net/http.NewRequestWithContext":
			return v
		}
	}
	return nil
}

func calleeName(pass *analysis.Pass, fun ast.Expr) string {
	if fn := astx.Callee(pass, fun); fn != nil {
		return fn.FullName()
	}
	return ""
}

func (c *pkgCtx) unwrapEncode(e ast.Expr) *ast.CallExpr {
	call, ok := e.(*ast.CallExpr)
	if !ok {
		return nil
	}
	switch calleeName(c.pass, call.Fun) {
	case "strings.NewReader", "bytes.NewReader":
		if len(call.Args) == 1 {
			return c.unwrapEncode(call.Args[0])
		}
		return nil
	}
	if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Encode" {
		return call
	}
	return nil
}

func (c *pkgCtx) isNil(e ast.Expr) bool {
	tv, ok := c.pass.TypesInfo.Types[ast.Unparen(e)]
	return ok && tv.IsNil()
}

func (c *pkgCtx) nilRHS(a *ast.AssignStmt, i int) bool {
	return len(a.Lhs) == len(a.Rhs) && i < len(a.Rhs) && c.isNil(a.Rhs[i])
}

func (c *pkgCtx) isClientType(e ast.Expr) bool {
	return astx.IsNamedDeref(c.pass.TypesInfo.TypeOf(e), "net/http", "Client")
}

func (c *pkgCtx) fieldKeyOfLit(lit *ast.CompositeLit, field string) string {
	t := astx.Deref(c.pass.TypesInfo.TypeOf(lit))
	if t == nil {
		return ""
	}
	return t.String() + "." + field
}

func (c *pkgCtx) fieldKeyOfSel(sel *ast.SelectorExpr) string {
	t := astx.Deref(c.pass.TypesInfo.TypeOf(sel.X))
	if t == nil {
		return ""
	}
	switch t.(type) {
	case *types.Struct, *types.Named:
		return t.String() + "." + sel.Sel.Name
	}
	return ""
}

func exprPath(e ast.Expr) string {
	switch v := e.(type) {
	case *ast.Ident:
		return v.Name
	case *ast.SelectorExpr:
		return exprPath(v.X) + "." + v.Sel.Name
	case *ast.ParenExpr:
		return exprPath(v.X)
	}
	return ""
}

func normalizeKey(k string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(k) {
		if r != '_' && r != '-' && r != '.' {
			b.WriteRune(r)
		}
	}
	return b.String()
}
