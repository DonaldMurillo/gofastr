// Package keytrim reports strings.TrimSpace, or the same rewrite spelled
// strings.Trim, TrimLeft, TrimRight or TrimFunc with whitespace, or
// bytes.TrimSpace, applied to an identity value (an id, tenant or actor name, or
// a request read with such a literal key) whose result is used as a value. Use
// the value byte-exact and refuse an invalid id instead of rewriting it.
package keytrim

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"net/textproto"
	"regexp"
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/dominance"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/pathflow"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/readsrc"
	"golang.org/x/tools/go/analysis"
)

var Analyzer = &analysis.Analyzer{
	Name: "keytrim",
	Doc:  "report strings.TrimSpace rewriting an identity value (an id, tenant or actor) that is then used as a key",
	Run:  run,
}

var identityName = regexp.MustCompile(`^(?:[iI][dD][sS]?|.*[a-z0-9_](?:ID|IDs|Id|Ids)|(?i:tenant|actor)(?:[_]?(?i:key|id|ids))?)$`)

var identityKey = regexp.MustCompile(`^(?:(?i:id|ids)|.*(?:_id|_ids|ID|IDs|Id|Ids)|(?i:tenant|actor)(?:[_-]?(?i:key|id|ids))?)$`)

var requestReads = map[string]bool{"Get": true, "FormValue": true, "PostFormValue": true, "PathValue": true}

func run(pass *analysis.Pass) (any, error) {
	for _, f := range pass.Files {
		if pathflow.IsTestFile(pass, f) {
			continue
		}
		parents := dominance.Parents(f)
		bound := readsrc.BindingsPreferringAssignments(pass, f)
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			name := trimName(pass, call)
			if name == "" {
				return true
			}
			arg := ast.Unparen(call.Args[0])
			if c, ok := arg.(*ast.CallExpr); ok && len(c.Args) == 1 {
				if tv, ok := pass.TypesInfo.Types[c.Fun]; ok && tv.IsType() {
					arg = ast.Unparen(c.Args[0])
				}
			}
			ident := isIdentity(pass, arg)
			if id, ok := arg.(*ast.Ident); ok && !ident {
				if b, ok := bound[pass.TypesInfo.ObjectOf(id)]; ok {
					ident = isIdentity(pass, ast.Unparen(b))
				}
			}
			if !ident || presenceOnly(call, parents) {
				return true
			}
			pass.Reportf(call.Pos(),
				"keytrim: %s rewrites the identity value %s, so \" x \" becomes \"x\" and names a different record; use the value byte-exact and refuse an invalid id instead",
				name, types.ExprString(arg))
			return true
		})
	}
	return nil, nil
}

func trimName(pass *analysis.Pass, call *ast.CallExpr) string {
	sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !ok || len(call.Args) == 0 {
		return ""
	}
	fn, ok := pass.TypesInfo.Uses[sel.Sel].(*types.Func)
	if !ok || fn.Pkg() == nil {
		return ""
	}
	switch fn.Pkg().Path() + "." + sel.Sel.Name {
	case "strings.TrimSpace", "bytes.TrimSpace":
		if len(call.Args) == 1 && !rawJSON(pass, call.Args[0]) {
			return fn.Pkg().Name() + "." + sel.Sel.Name
		}
	case "strings.Trim", "strings.TrimLeft", "strings.TrimRight":
		if len(call.Args) == 2 && whitespaceCutset(pass, call.Args[1]) {
			return "strings." + sel.Sel.Name
		}
	case "strings.TrimFunc":
		if len(call.Args) == 2 && pathflow.QualifiedFunc(pass, call.Args[1]) == "unicode.IsSpace" {
			return "strings." + sel.Sel.Name
		}
	}
	return ""
}

func whitespaceCutset(pass *analysis.Pass, e ast.Expr) bool {
	tv, ok := pass.TypesInfo.Types[e]
	if !ok || tv.Value == nil || tv.Value.Kind() != constant.String {
		return false
	}
	s := constant.StringVal(tv.Value)
	return s != "" && strings.TrimSpace(s) == ""
}

func rawJSON(pass *analysis.Pass, e ast.Expr) bool {
	for t := pass.TypesInfo.TypeOf(e); t != nil; {
		var obj *types.TypeName
		switch x := t.(type) {
		case *types.Alias:
			obj = x.Obj()
		case *types.Named:
			obj = x.Obj()
		default:
			return false
		}
		if obj.Pkg() != nil {
			switch obj.Pkg().Path() + "." + obj.Name() {
			case "encoding/json.RawMessage", "encoding/json/jsontext.Value":
				return true
			}
		}
		a, ok := t.(*types.Alias)
		if !ok {
			return false
		}
		t = a.Rhs()
	}
	return false
}

func isIdentity(pass *analysis.Pass, e ast.Expr) bool {
	switch x := e.(type) {
	case *ast.Ident:
		return identityName.MatchString(x.Name)
	case *ast.SelectorExpr:
		return identityName.MatchString(x.Sel.Name)
	case *ast.CallExpr:
		sel, ok := ast.Unparen(x.Fun).(*ast.SelectorExpr)
		if !ok || !requestReads[sel.Sel.Name] || len(x.Args) != 1 {
			return false
		}
		lit, ok := ast.Unparen(x.Args[0]).(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			return false
		}
		key, err := strconv.Unquote(lit.Value)
		if err != nil {
			return false
		}
		if isHeader(pass, sel.X) {
			key = textproto.CanonicalMIMEHeaderKey(key)
		}
		if !identityKey.MatchString(key) {
			return false
		}
		return isRequestReceiver(pass, sel.X)
	}
	return false
}

func isRequestReceiver(pass *analysis.Pass, e ast.Expr) bool {
	t := pass.TypesInfo.TypeOf(e)
	if t == nil {
		return false
	}
	if p, ok := t.(*types.Pointer); ok {
		t = p.Elem()
	}
	n, ok := t.(*types.Named)
	if !ok || n.Obj().Pkg() == nil {
		return false
	}
	switch n.Obj().Pkg().Path() + "." + n.Obj().Name() {
	case "net/url.Values", "net/http.Request", "net/http.Header":
		return true
	}
	return false
}

func isHeader(pass *analysis.Pass, e ast.Expr) bool {
	n, ok := pass.TypesInfo.TypeOf(e).(*types.Named)
	return ok && n.Obj().Pkg() != nil && n.Obj().Pkg().Path() == "net/http" && n.Obj().Name() == "Header"
}

func presenceOnly(call *ast.CallExpr, parents map[ast.Node]ast.Node) bool {
	parent := parents[call]
	for {
		p, ok := parent.(*ast.ParenExpr)
		if !ok {
			break
		}
		parent = parents[p]
	}
	switch p := parent.(type) {
	case *ast.BinaryExpr:
		if p.Op != token.EQL && p.Op != token.NEQ {
			return false
		}
		other := p.Y
		if ast.Unparen(p.Y) == call {
			other = p.X
		}
		lit, ok := ast.Unparen(other).(*ast.BasicLit)
		return ok && lit.Kind == token.STRING && (lit.Value == `""` || lit.Value == "``")
	case *ast.CallExpr:
		id, ok := ast.Unparen(p.Fun).(*ast.Ident)
		return ok && id.Name == "len"
	}
	return false
}
