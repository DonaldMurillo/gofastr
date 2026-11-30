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
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/astx"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/pathflow"
	"golang.org/x/tools/go/analysis"
)

var Analyzer = &analysis.Analyzer{
	Name: "credfetch",
	Doc:  "reports http.Clients that carry credential-bearing requests without a CheckRedirect policy",
	Run:  run,
}

const redirectMsg = "http.Client with no CheckRedirect on a credential-bearing fetch: a 3xx re-sends the credential (the body verbatim on 307/308, the headers always) to whatever host the redirect names — refuse redirects, CheckRedirect returning http.ErrUseLastResponse (battery/auth oidcNoRedirect)"

var formCred = map[string]bool{
	"clientsecret": true,
	"password":     true,
	"passwd":       true,
	"secret":       true,
	"token":        true,
	"code":         true,
	"apikey":       true,
	"refreshtoken": true,
	"accesstoken":  true,
}

var headerCred = map[string]bool{
	"authorization":       true,
	"proxy-authorization": true,
	"x-api-key":           true,
	"api-key":             true,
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
	for _, file := range pass.Files {
		if pathflow.IsTestFile(pass, file) {
			continue
		}
		for _, decl := range file.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			ctx.checkFunc(fd, reported)
		}
	}
	return nil, nil
}

func (c *pkgCtx) collect() {
	for _, file := range c.pass.Files {
		if pathflow.IsTestFile(c.pass, file) {
			continue
		}
		for _, decl := range file.Decls {
			switch v := decl.(type) {
			case *ast.GenDecl:
				if v.Tok != token.VAR {
					continue
				}
				for _, spec := range v.Specs {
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
			case *ast.FuncDecl:
				c.collectFuncReturns(v)
			}
		}
		for _, decl := range file.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			c.fnBindings[fd] = lastBindings(c.pass, fd.Body)
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				switch v := n.(type) {
				case *ast.CompositeLit:
					for _, elt := range v.Elts {
						kv, ok := elt.(*ast.KeyValueExpr)
						if !ok {
							continue
						}
						key, ok := kv.Key.(*ast.Ident)
						if !ok || !c.isClientType(kv.Value) {
							continue
						}
						if k := c.fieldKeyOfLit(v, key.Name); k != "" {
							c.noteField(k, c.classify(kv.Value, fd, nil, 0))
						}
					}
				case *ast.AssignStmt:
					for i, lhs := range v.Lhs {
						sel, ok := lhs.(*ast.SelectorExpr)
						if !ok || i >= len(v.Rhs) || !c.isClientType(v.Rhs[i]) {
							continue
						}
						if k := c.fieldKeyOfSel(sel); k != "" {
							c.noteField(k, c.classify(v.Rhs[i], fd, nil, 0))
						}
					}
				}
				return true
			})
		}
	}
}

func (c *pkgCtx) collectFuncReturns(fd *ast.FuncDecl) {
	if fd.Type == nil || fd.Type.Results == nil || len(fd.Type.Results.List) != 1 ||
		!c.isClientType(fd.Type.Results.List[0].Type) || fd.Body == nil {
		return
	}
	if c.fnBindings[fd] == nil {
		c.fnBindings[fd] = lastBindings(c.pass, fd.Body)
	}
	checked := map[string]bool{}
	ast.Inspect(fd.Body, func(n ast.Node) bool {
		if a, ok := n.(*ast.AssignStmt); ok {
			for i, lhs := range a.Lhs {
				if sel, ok := lhs.(*ast.SelectorExpr); ok && sel.Sel.Name == "CheckRedirect" && !c.nilRHS(a, i) {
					if id, ok := sel.X.(*ast.Ident); ok {
						checked[id.Name] = true
					}
				}
			}
		}
		return true
	})
	overall := stateUnknown
	var node ast.Node
	ast.Inspect(fd.Body, func(n ast.Node) bool {
		ret, ok := n.(*ast.ReturnStmt)
		if !ok {
			return true
		}
		for _, e := range ret.Results {
			v := c.classify(e, fd, checked, 0)
			if v.state == stateGuarded {
				overall, node = stateGuarded, v.node
				return false
			}
			if v.state == stateUnset && overall == stateUnknown {
				overall, node = stateUnset, v.node
			}
		}
		return true
	})
	if overall != stateUnknown {
		if fn, ok := c.pass.TypesInfo.ObjectOf(fd.Name).(*types.Func); ok {
			c.funcRet[fn] = verdict{overall, node}
		}
	}
}

func (c *pkgCtx) noteField(key string, v verdict) {
	prev, ok := c.fields[key]
	if !ok || prev.state == stateUnknown {
		c.fields[key] = v
		return
	}
	if prev.state == stateUnset && v.state == stateGuarded {
		c.fields[key] = v
	}
}

func (c *pkgCtx) classify(e ast.Expr, fn *ast.FuncDecl, checkedLocal map[string]bool, depth int) verdict {
	if depth > 4 || e == nil {
		return verdict{stateUnknown, nil}
	}
	switch v := e.(type) {
	case *ast.ParenExpr:
		return c.classify(v.X, fn, checkedLocal, depth+1)
	case *ast.UnaryExpr:
		if v.Op == token.AND {
			return c.classify(v.X, fn, checkedLocal, depth+1)
		}
	case *ast.CompositeLit:
		if !c.isClientType(v.Type) {
			return verdict{stateUnknown, nil}
		}
		for _, elt := range v.Elts {
			if kv, ok := elt.(*ast.KeyValueExpr); ok {
				if key, ok := kv.Key.(*ast.Ident); ok && key.Name == "CheckRedirect" && !c.isNil(kv.Value) {
					return verdict{stateGuarded, v}
				}
			}
		}
		return verdict{stateUnset, v}
	case *ast.Ident:
		if checkedLocal != nil && checkedLocal[v.Name] {
			return verdict{stateGuarded, v}
		}
		if obj, ok := c.pass.TypesInfo.ObjectOf(v).(*types.Var); ok {
			if lit, ok := c.varLit[obj]; ok {
				return c.classify(lit, nil, nil, depth+1)
			}
			if fn != nil {
				if b, ok := c.fnBindings[fn][obj]; ok {
					return c.classify(b, fn, checkedLocal, depth+1)
				}
			}
		}
	case *ast.SelectorExpr:
		if k := c.fieldKeyOfSel(v); k != "" {
			if vr, ok := c.fields[k]; ok {
				return vr
			}
		}
	case *ast.CallExpr:
		if fun, ok := v.Fun.(*ast.Ident); ok {
			if obj, ok := c.pass.TypesInfo.ObjectOf(fun).(*types.Func); ok {
				if vr, ok := c.funcRet[obj]; ok {
					return vr
				}
			}
		}
	}
	return verdict{stateUnknown, nil}
}

func (c *pkgCtx) checkFunc(fd *ast.FuncDecl, reported map[token.Pos]bool) {
	f := &fnCtx{c: c, decl: fd, bound: c.fnBindings[fd], checked: map[string]bool{}}
	if f.bound == nil {
		f.bound = map[types.Object]ast.Expr{}
	}
	ast.Inspect(fd.Body, func(n ast.Node) bool {
		if a, ok := n.(*ast.AssignStmt); ok {
			for i, lhs := range a.Lhs {
				if sel, ok := lhs.(*ast.SelectorExpr); ok && sel.Sel.Name == "CheckRedirect" && !c.nilRHS(a, i) {
					if id, ok := sel.X.(*ast.Ident); ok {
						f.checked[id.Name] = true
					}
				}
			}
		}
		return true
	})

	ast.Inspect(fd.Body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "Do" || len(call.Args) != 1 || !c.isClientType(sel.X) {
			return true
		}
		method, ok := astx.CalleeFunc(c.pass, sel)
		if !ok || !astx.ReceiverIs(method, "net/http", "Client") {
			return true
		}
		cred := f.credential(call.Args[0])
		if cred == "" {
			return true
		}
		if v := f.classifyRecv(sel.X); v.state == stateUnset && v.node != nil && !reported[v.node.Pos()] {
			reported[v.node.Pos()] = true
			c.pass.Reportf(v.node.Pos(), "%s (%s)", redirectMsg, cred)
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

func (f *fnCtx) classifyRecv(e ast.Expr) verdict {
	if id, ok := e.(*ast.Ident); ok {
		if f.checked[id.Name] {
			return verdict{stateGuarded, id}
		}
		obj, ok := f.c.pass.TypesInfo.ObjectOf(id).(*types.Var)
		if ok {
			if lit, ok := f.c.varLit[obj]; ok {
				return f.c.classify(lit, nil, nil, 0)
			}
			if b, ok := f.bound[obj]; ok {
				return f.c.classify(b, f.decl, f.checked, 1)
			}
		}
		return verdict{stateUnknown, nil}
	}
	return f.c.classify(e, f.decl, f.checked, 0)
}

func (f *fnCtx) credential(req ast.Expr) string {
	call := f.requestCall(req, 0)
	if call == nil {
		return ""
	}
	urlIdx := 1
	if f.c.qualifiedFunc(call.Fun) == "net/http.NewRequestWithContext" {
		urlIdx = 2
	}
	if len(call.Args) > urlIdx {
		if name := urlName(call.Args[urlIdx]); name != "" {
			return name
		}
	}
	if reqObj, ok := f.c.pass.TypesInfo.ObjectOf(identOf(req)).(*types.Var); ok {
		if key := f.headerCredential(reqObj); key != "" {
			return key
		}
	}
	if len(call.Args) >= 3 {
		if key := f.formCredential(call.Args[len(call.Args)-1]); key != "" {
			return key
		}
	}
	return ""
}

func (f *fnCtx) headerCredential(req *types.Var) string {
	found := ""
	onReqHeader := func(x ast.Expr) bool {
		inner, ok := ast.Unparen(x).(*ast.SelectorExpr)
		if !ok || inner.Sel.Name != "Header" {
			return false
		}
		id, ok := inner.X.(*ast.Ident)
		if !ok {
			return false
		}
		o, ok := f.c.pass.TypesInfo.ObjectOf(id).(*types.Var)
		return ok && o == req
	}
	judgeKey := func(k ast.Expr) {
		if key, ok := stringArg(f.c.pass, k); ok {
			if headerCred[strings.ToLower(key)] {
				found = fmt.Sprintf("%s header", key)
			}
			return
		}
		if m := f.configuredHeaderMap(k); m != "" {
			found = "configured header map " + m
		}
	}
	ast.Inspect(f.decl.Body, func(n ast.Node) bool {
		if found != "" {
			return false
		}
		switch v := n.(type) {
		case *ast.CallExpr:
			if len(v.Args) != 2 {
				return true
			}
			sel, ok := v.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			if sel.Sel.Name == "SetBasicAuth" {
				if id, ok := ast.Unparen(sel.X).(*ast.Ident); ok {
					if o, ok := f.c.pass.TypesInfo.ObjectOf(id).(*types.Var); ok && o == req {
						found = "Authorization header (SetBasicAuth)"
						return false
					}
				}
				return true
			}
			if (sel.Sel.Name != "Set" && sel.Sel.Name != "Add") || !onReqHeader(sel.X) {
				return true
			}
			judgeKey(v.Args[0])
		case *ast.AssignStmt:
			for _, lhs := range v.Lhs {
				if ix, ok := ast.Unparen(lhs).(*ast.IndexExpr); ok && onReqHeader(ix.X) {
					judgeKey(ix.Index)
				}
			}
		}
		return true
	})
	return found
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
		if out != "" {
			return false
		}
		rs, ok := n.(*ast.RangeStmt)
		if !ok || rs.Key == nil {
			return true
		}
		kid, ok := rs.Key.(*ast.Ident)
		if !ok || f.c.pass.TypesInfo.ObjectOf(kid) != obj {
			return true
		}
		t := f.c.pass.TypesInfo.TypeOf(rs.X)
		if t == nil {
			return true
		}
		if _, ok := t.Underlying().(*types.Map); !ok {
			return true
		}
		var name string
		switch x := ast.Unparen(rs.X).(type) {
		case *ast.Ident:
			name = x.Name
		case *ast.SelectorExpr:
			if isHTTPMessage(f.c.pass.TypesInfo.TypeOf(x.X)) {
				return true
			}
			name = x.Sel.Name
		default:
			return true
		}
		if strings.Contains(strings.ToLower(name), "header") {
			out = exprPath(rs.X)
		}
		return true
	})
	return out
}

func isHTTPMessage(t types.Type) bool {
	if t == nil {
		return false
	}
	if p, ok := t.(*types.Pointer); ok {
		t = p.Elem()
	}
	named, ok := t.(*types.Named)
	if !ok || named.Obj().Pkg() == nil || named.Obj().Pkg().Path() != "net/http" {
		return false
	}
	return named.Obj().Name() == "Request" || named.Obj().Name() == "Response"
}

func urlName(e ast.Expr) string {
	lower := strings.ToLower(exprPath(e))
	if strings.Contains(lower, "tokenurl") || strings.Contains(lower, "tokenendpoint") {
		return "token-endpoint URL"
	}
	return ""
}

func (f *fnCtx) formCredential(body ast.Expr) string {
	enc := f.c.unwrapEncode(body)
	if enc == nil {
		return ""
	}
	sel, ok := enc.Fun.(*ast.SelectorExpr)
	if !ok {
		return ""
	}
	recv, ok := sel.X.(*ast.Ident)
	if !ok {
		return ""
	}
	obj, ok := f.c.pass.TypesInfo.ObjectOf(recv).(*types.Var)
	if !ok {
		return ""
	}
	found := ""
	ast.Inspect(f.decl.Body, func(n ast.Node) bool {
		if found != "" {
			return false
		}
		call, ok := n.(*ast.CallExpr)
		if !ok || len(call.Args) < 2 {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || (sel.Sel.Name != "Set" && sel.Sel.Name != "Add") {
			return true
		}
		if id, ok := sel.X.(*ast.Ident); ok {
			if o, ok := f.c.pass.TypesInfo.ObjectOf(id).(*types.Var); ok && o == obj {
				if key, ok := stringArg(f.c.pass, call.Args[0]); ok && formCred[normalizeKey(key)] {
					found = fmt.Sprintf("form key %q", key)
				}
			}
		}
		return true
	})
	if found != "" {
		return found
	}
	if lit, ok := f.bound[obj].(*ast.CompositeLit); ok {
		for _, elt := range lit.Elts {
			if kv, ok := elt.(*ast.KeyValueExpr); ok {
				if key, ok := stringArg(f.c.pass, kv.Key); ok && formCred[normalizeKey(key)] {
					return fmt.Sprintf("form key %q", key)
				}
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
		if obj, ok := f.c.pass.TypesInfo.ObjectOf(v).(*types.Var); ok {
			if b, ok := f.bound[obj]; ok {
				return f.requestCall(b, depth+1)
			}
		}
	case *ast.CallExpr:
		switch f.c.qualifiedFunc(v.Fun) {
		case "net/http.NewRequest", "net/http.NewRequestWithContext":
			return v
		}
	}
	return nil
}

func (c *pkgCtx) unwrapEncode(e ast.Expr) *ast.CallExpr {
	call, ok := e.(*ast.CallExpr)
	if !ok {
		return nil
	}
	switch c.qualifiedFunc(call.Fun) {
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
	if len(a.Lhs) != len(a.Rhs) || i >= len(a.Rhs) {
		return false
	}
	return c.isNil(a.Rhs[i])
}

func (c *pkgCtx) isClientType(e ast.Expr) bool {
	t := types.Unalias(c.pass.TypesInfo.TypeOf(e))
	return astx.IsNamed(types.Unalias(astx.Deref(t)), "net/http", "Client")
}

func (c *pkgCtx) fieldKeyOfLit(lit *ast.CompositeLit, field string) string {
	t := c.pass.TypesInfo.TypeOf(lit)
	if t == nil {
		return ""
	}
	if p, ok := t.(*types.Pointer); ok {
		t = p.Elem()
	}
	return t.String() + "." + field
}

func (c *pkgCtx) fieldKeyOfSel(sel *ast.SelectorExpr) string {
	t := c.pass.TypesInfo.TypeOf(sel.X)
	if t == nil {
		return ""
	}
	if p, ok := t.(*types.Pointer); ok {
		t = p.Elem()
	}
	if _, ok := t.(*types.Struct); !ok {
		if _, ok := t.(*types.Named); !ok {
			return ""
		}
	}
	return t.String() + "." + sel.Sel.Name
}

func (c *pkgCtx) qualifiedFunc(fun ast.Expr) string {
	if sel, ok := fun.(*ast.SelectorExpr); ok {
		if pkg, ok := c.pass.TypesInfo.ObjectOf(identOf(sel.X)).(*types.PkgName); ok {
			return pkg.Imported().Path() + "." + sel.Sel.Name
		}
	}
	if id, ok := fun.(*ast.Ident); ok {
		if fn, ok := c.pass.TypesInfo.ObjectOf(id).(*types.Func); ok && fn.Pkg() != nil {
			return fn.Pkg().Path() + "." + id.Name
		}
	}
	return ""
}

func identOf(e ast.Expr) *ast.Ident {
	switch v := e.(type) {
	case *ast.Ident:
		return v
	case *ast.SelectorExpr:
		return identOf(v.X)
	case *ast.ParenExpr:
		return identOf(v.X)
	case *ast.StarExpr:
		return identOf(v.X)
	}
	return nil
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

func stringArg(pass *analysis.Pass, e ast.Expr) (string, bool) {
	if pass.TypesInfo != nil {
		if s, ok := astx.StringConstant(pass, e); ok {
			return s, true
		}
	}
	lit, ok := e.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return "", false
	}
	s, err := strconv.Unquote(lit.Value)
	if err != nil {
		return "", false
	}
	return s, true
}

func normalizeKey(k string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(k) {
		if r == '_' || r == '-' || r == '.' {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func lastBindings(pass *analysis.Pass, body *ast.BlockStmt) map[types.Object]ast.Expr {
	out := map[types.Object]ast.Expr{}
	ast.Inspect(body, func(n ast.Node) bool {
		switch v := n.(type) {
		case *ast.AssignStmt:
			switch {
			case len(v.Lhs) == len(v.Rhs):
				for i, lhs := range v.Lhs {
					if id, ok := lhs.(*ast.Ident); ok {
						if obj, ok := pass.TypesInfo.ObjectOf(id).(*types.Var); ok {
							out[obj] = v.Rhs[i]
						}
					}
				}
			case len(v.Rhs) == 1:
				for _, lhs := range v.Lhs {
					if id, ok := lhs.(*ast.Ident); ok {
						if obj, ok := pass.TypesInfo.ObjectOf(id).(*types.Var); ok {
							out[obj] = v.Rhs[0]
						}
					}
				}
			}
		case *ast.ValueSpec:
			for i, name := range v.Names {
				if i < len(v.Values) {
					if obj, ok := pass.TypesInfo.ObjectOf(name).(*types.Var); ok {
						out[obj] = v.Values[i]
					}
				}
			}
		}
		return true
	})
	return out
}
