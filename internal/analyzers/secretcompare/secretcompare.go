// Package secretcompare reports a credential-named string or []byte
// (code, token, secret, otp, nonce, pin, password, apiKey, signature,
// mac, bearer, csrf and the like, as whole words) compared with ==, !=,
// bytes.Equal, slices.Equal, a Compare tested against zero or a switch,
// against another credential or a value read from the request or the
// environment. A short-circuit compare leaks how much of the guess
// matched through timing. Use subtle.ConstantTimeCompare or hmac.Equal.
package secretcompare

import (
	"go/ast"
	"go/token"
	"go/types"
	"strings"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/astx"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/pathflow"
	"golang.org/x/tools/go/analysis"
)

var Analyzer = &analysis.Analyzer{
	Name: "secretcompare",
	Doc:  "forbids comparing a credential-named string with == or != (short-circuit compare leaks match timing); use subtle.ConstantTimeCompare or hmac.Equal",
	Run:  run,
}

func run(pass *analysis.Pass) (any, error) {
	for _, f := range pass.Files {
		if pathflow.IsTestFile(pass, f) {
			continue
		}
		ast.Inspect(f, func(n ast.Node) bool {
			switch v := n.(type) {
			case *ast.BinaryExpr:
				if v.Op == token.EQL || v.Op == token.NEQ {
					if call, name := compareAgainstZero(pass, v.X, v.Y); call != nil {
						check(pass, call.Args[0], call.Args[1], v.Pos(), name+"(...) == 0")
						return true
					}
					check(pass, v.X, v.Y, v.Pos(), "==/!=")
				}
			case *ast.CallExpr:
				if name := pathflow.QualifiedFunc(pass, v.Fun); (name == "bytes.Equal" || name == "slices.Equal") && len(v.Args) == 2 {
					check(pass, v.Args[0], v.Args[1], v.Pos(), name)
				}
			case *ast.SwitchStmt:
				if v.Tag == nil {
					return true
				}
				var cmpCall *ast.CallExpr
				var cmpName string
				if call, ok := ast.Unparen(v.Tag).(*ast.CallExpr); ok && len(call.Args) == 2 {
					if name := pathflow.QualifiedFunc(pass, call.Fun); name == "bytes.Compare" || name == "strings.Compare" {
						cmpCall, cmpName = call, name
					}
				}
				for _, st := range v.Body.List {
					cc, ok := st.(*ast.CaseClause)
					if !ok {
						continue
					}
					for _, e := range cc.List {
						if cmpCall != nil {
							if isZeroLiteral(pass, e) {
								check(pass, cmpCall.Args[0], cmpCall.Args[1], e.Pos(), cmpName+"(...) == 0")
							}
							continue
						}
						check(pass, v.Tag, e, e.Pos(), "a switch case")
					}
				}
			}
			return true
		})
	}
	return nil, nil
}

func compareAgainstZero(pass *analysis.Pass, x, y ast.Expr) (*ast.CallExpr, string) {
	for _, pair := range [2][2]ast.Expr{{x, y}, {y, x}} {
		call, ok := ast.Unparen(pair[0]).(*ast.CallExpr)
		if !ok || len(call.Args) != 2 {
			continue
		}
		name := pathflow.QualifiedFunc(pass, call.Fun)
		if name != "bytes.Compare" && name != "strings.Compare" {
			continue
		}
		if !isZeroLiteral(pass, pair[1]) {
			continue
		}
		return call, name
	}
	return nil, ""
}

func isZeroLiteral(pass *analysis.Pass, e ast.Expr) bool {
	tv, ok := pass.TypesInfo.Types[ast.Unparen(e)]
	return ok && tv.Value != nil && tv.Value.String() == "0"
}

func check(pass *analysis.Pass, x, y ast.Expr, pos token.Pos, how string) {
	x, y = unwrap(pass, x), unwrap(pass, y)
	if !stringish(pass, x) || !stringish(pass, y) {
		return
	}
	xName, xCred := operandCredential(x)
	yName, yCred := operandCredential(y)
	if !xCred && !yCred {
		return
	}
	if isConstOperand(pass, x) || isConstOperand(pass, y) {
		return
	}
	other := y
	if yCred {
		other = x
	}
	if !xCred || !yCred {
		if _, ok := operandName(other); ok || !inputFetch(pass, other) {
			return
		}
	}
	named := xName
	if named == "" {
		named = yName
	}
	pass.Reportf(pos,
		"%s compared with %s: a short-circuit compare on a credential leaks match status through timing; use subtle.ConstantTimeCompare or hmac.Equal",
		named, how)
}

func unwrap(pass *analysis.Pass, e ast.Expr) ast.Expr {
	for {
		switch v := e.(type) {
		case *ast.ParenExpr:
			e = v.X
			continue
		case *ast.CallExpr:
			if len(v.Args) == 1 {
				if tv, ok := pass.TypesInfo.Types[v.Fun]; ok && tv.IsType() && stringish(pass, v.Args[0]) {
					e = v.Args[0]
					continue
				}
			}
		}
		return e
	}
}

func operandName(e ast.Expr) (string, bool) {
	switch v := e.(type) {
	case *ast.Ident:
		if v.Name == "_" || v.Name == "nil" {
			return "", false
		}
		return v.Name, true
	case *ast.SelectorExpr:
		return v.Sel.Name, true
	}
	return "", false
}

func isConstOperand(pass *analysis.Pass, e ast.Expr) bool {
	switch v := e.(type) {
	case *ast.Ident:
		if v.Name == "nil" {
			return true
		}
		if tv, ok := pass.TypesInfo.Types[v]; ok && tv.Value != nil {
			return true
		}
		if obj := pass.TypesInfo.ObjectOf(v); obj != nil {
			if _, ok := obj.(*types.Const); ok {
				return true
			}
		}
		return false
	case *ast.SelectorExpr:
		if obj := pass.TypesInfo.ObjectOf(v.Sel); obj != nil {
			if _, ok := obj.(*types.Const); ok {
				return true
			}
		}
		if tv, ok := pass.TypesInfo.Types[v]; ok && tv.Value != nil {
			return true
		}
		return false
	case *ast.BasicLit:
		return true
	}
	if tv, ok := pass.TypesInfo.Types[e]; ok && tv.Value != nil {
		return true
	}
	return false
}

func stringish(pass *analysis.Pass, e ast.Expr) bool {
	t := pass.TypesInfo.TypeOf(e)
	if t == nil {
		return false
	}
	return stringType(t)
}

func stringType(t types.Type) bool {
	if tp, ok := t.(*types.TypeParam); ok {
		iface, ok := tp.Constraint().Underlying().(*types.Interface)
		if !ok || iface.NumEmbeddeds() == 0 {
			return false
		}
		for i := range iface.NumEmbeddeds() {
			switch et := iface.EmbeddedType(i).(type) {
			case *types.Union:
				for j := range et.Len() {
					if !stringType(et.Term(j).Type()) {
						return false
					}
				}
			default:
				if !stringType(et) {
					return false
				}
			}
		}
		return true
	}
	u := t.Underlying()
	switch v := u.(type) {
	case *types.Basic:
		return v.Info()&types.IsString != 0
	case *types.Slice:
		b, ok := u.(*types.Slice).Elem().Underlying().(*types.Basic)
		return ok && b.Kind() == types.Byte
	}
	return false
}

var credentialWords = map[string]bool{
	"code": true, "token": true, "secret": true, "otp": true,
	"nonce": true, "pin": true, "password": true, "passwd": true,
	"apikey": true, "signature": true, "sig": true, "mac": true,
	"bearer": true, "csrf": true,
}

func operandCredential(e ast.Expr) (string, bool) {
	name, ok := operandName(e)
	if !ok {
		return "", false
	}
	return name, credentialWord(name)
}

func inputFetch(pass *analysis.Pass, e ast.Expr) bool {
	call, ok := e.(*ast.CallExpr)
	if !ok {
		return false
	}
	if pathflow.QualifiedFunc(pass, call.Fun) == "os.Getenv" {
		return true
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	switch sel.Sel.Name {
	case "Get", "FormValue", "PostFormValue", "Cookie", "Cookies":
	default:
		return false
	}
	if requestInputType(pass, sel.X, sel.Sel.Name) {
		return true
	}
	mentionsInput := false
	ast.Inspect(sel.X, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok {
			l := strings.ToLower(id.Name)
			if strings.Contains(l, "header") || strings.Contains(l, "query") ||
				strings.Contains(l, "form") || strings.Contains(l, "cookie") {
				mentionsInput = true
				return false
			}
		}
		return !mentionsInput
	})
	return mentionsInput
}

func requestInputType(pass *analysis.Pass, x ast.Expr, method string) bool {
	t := pass.TypesInfo.TypeOf(x)
	if t == nil {
		return false
	}
	if p, ok := t.(*types.Pointer); ok {
		t = p.Elem()
	}
	named, ok := t.(*types.Named)
	if !ok || named.Obj() == nil || named.Obj().Pkg() == nil {
		return false
	}
	full := named.Obj().Pkg().Path() + "." + named.Obj().Name()
	switch full {
	case "net/url.Values", "net/http.Header":
		return method == "Get"
	case "net/http.Request":
		return method == "FormValue" || method == "PostFormValue" || method == "Cookie" || method == "Cookies"
	}
	return false
}

func credentialWord(name string) bool {
	words := astx.SplitWords(name)
	for i, w := range words {
		if credentialWords[strings.ToLower(w)] {
			return true
		}
		if strings.EqualFold(w, "api") && i+1 < len(words) && strings.EqualFold(words[i+1], "key") {
			return true
		}
	}
	return false
}
