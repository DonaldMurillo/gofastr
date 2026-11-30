// Package listheader reports Header.Get of a list-valued header (Connection,
// Upgrade, Sec-WebSocket-Protocol, Sec-WebSocket-Extensions, Accept-Encoding,
// TE, Cache-Control, Vary) whose result is split or token-compared, since Get
// reads only the first field line. Read h.Values(name) and split each line, or
// use httpguts.HeaderValuesContainsToken.
package listheader

import (
	"go/ast"
	"go/token"
	"go/types"
	"net/http"

	"golang.org/x/tools/go/analysis"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/astx"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/dominance"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/pathflow"
)

var Analyzer = &analysis.Analyzer{
	Name: "listheader",
	Doc:  "report Header.Get of a list-valued header whose result is split or token-compared (Get reads only the first field line)",
	Run:  run,
}

var listHeaders = map[string]bool{
	"Connection":               true,
	"Upgrade":                  true,
	"Sec-Websocket-Protocol":   true,
	"Sec-Websocket-Extensions": true,
	"Accept-Encoding":          true,
	"Te":                       true,
	"Cache-Control":            true,
	"Vary":                     true,
}

var tokenFuncs = map[string]bool{
	"strings.Split": true, "strings.SplitN": true, "strings.SplitSeq": true,
	"strings.SplitAfter": true, "strings.Fields": true, "strings.FieldsSeq": true,
	"strings.FieldsFunc": true, "strings.Cut": true, "strings.Contains": true,
	"strings.ContainsAny": true, "strings.EqualFold": true, "strings.HasPrefix": true,
	"strings.HasSuffix": true, "strings.Index": true,
}

func run(pass *analysis.Pass) (any, error) {
	splitters := computeSplitters(pass)
	for _, f := range pass.Files {
		if pathflow.IsTestFile(pass, f) {
			continue
		}
		for _, fn := range astx.AllFuncs(f) {
			checkBody(pass, astx.BodyOf(fn), splitters)
		}
	}
	return nil, nil
}

func computeSplitters(pass *analysis.Pass) map[*types.Func][]int {
	out := map[*types.Func][]int{}
	var decls []*ast.FuncDecl
	for _, f := range pass.Files {
		for _, d := range f.Decls {
			if fd, ok := d.(*ast.FuncDecl); ok && fd.Body != nil {
				decls = append(decls, fd)
			}
		}
	}
	for changed := true; changed; {
		changed = false
		for _, fd := range decls {
			fn, ok := pass.TypesInfo.Defs[fd.Name].(*types.Func)
			if !ok {
				continue
			}
			i := 0
			for _, field := range fd.Type.Params.List {
				for _, name := range field.Names {
					obj := pass.TypesInfo.Defs[name]
					if obj != nil && astx.IsString(obj.Type()) && !contains(out[fn], i) &&
						tokenUsed(pass, fd.Body, obj, out) {
						out[fn] = append(out[fn], i)
						changed = true
					}
					i++
				}
				if len(field.Names) == 0 {
					i++
				}
			}
		}
	}
	return out
}

func contains(xs []int, x int) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}

func tokenUsed(pass *analysis.Pass, body *ast.BlockStmt, obj types.Object, splitters map[*types.Func][]int) bool {
	parents := dominance.Parents(body)
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		if found {
			return false
		}
		if id, ok := n.(*ast.Ident); ok && pass.TypesInfo.Uses[id] == obj && tokenUse(pass, id, parents, splitters) {
			found = true
		}
		return true
	})
	return found
}

func tokenUse(pass *analysis.Pass, e ast.Expr, parents map[ast.Node]ast.Node, splitters map[*types.Func][]int) bool {
	var p ast.Node = parents[e]
	for {
		if pe, ok := p.(*ast.ParenExpr); ok {
			e = pe
			p = parents[pe]
			continue
		}
		break
	}
	switch p := p.(type) {
	case *ast.CallExpr:
		if len(p.Args) == 0 {
			return false
		}
		name := astx.PkgFuncName(pass, ast.Unparen(p.Fun))
		if tokenFuncs[name] && (p.Args[0] == e || name == "strings.EqualFold" && len(p.Args) == 2 && p.Args[1] == e) {
			return true
		}
		if fn, ok := astx.CalleeFunc(pass, ast.Unparen(p.Fun)); ok {
			for _, i := range splitters[fn] {
				if i < len(p.Args) && p.Args[i] == e {
					return true
				}
			}
		}
	case *ast.SwitchStmt:
		return p.Tag == e && constCase(pass, p)
	case *ast.BinaryExpr:
		if p.Op != token.EQL && p.Op != token.NEQ {
			return false
		}
		other := p.X
		if other == e {
			other = p.Y
		}
		if s, ok := astx.StringConstant(pass, other); ok && s != "" {
			return true
		}
	}
	return false
}

func constCase(pass *analysis.Pass, sw *ast.SwitchStmt) bool {
	if sw.Body == nil {
		return false
	}
	for _, cc := range sw.Body.List {
		cl, ok := cc.(*ast.CaseClause)
		if !ok {
			continue
		}
		for _, e := range cl.List {
			if s, ok := astx.StringConstant(pass, e); ok && s != "" {
				return true
			}
		}
	}
	return false
}

func checkBody(pass *analysis.Pass, body *ast.BlockStmt, splitters map[*types.Func][]int) {
	if body == nil {
		return
	}
	parents := dominance.Parents(body)
	ast.Inspect(body, func(n ast.Node) bool {
		if _, ok := n.(*ast.FuncLit); ok {
			return false
		}
		call, ok := n.(*ast.CallExpr)
		if !ok || !isListGet(pass, call) {
			return true
		}
		if tokenUse(pass, call, parents, splitters) {
			report(pass, call)
			return true
		}
		if obj := boundLocal(pass, call, parents); obj != nil && tokenUsed(pass, body, obj, splitters) {
			report(pass, call)
		}
		return true
	})
}

func report(pass *analysis.Pass, call *ast.CallExpr) {
	name, _ := astx.StringConstant(pass, call.Args[0])
	pass.Reportf(call.Pos(),
		"listheader: Header.Get(%q) reads only the first field line, and its tokens are read here; a sender may split this list across lines (RFC 9110 §5.3), so a token in a later line is missed (read h.Values(%q) and split each line, or httpguts.HeaderValuesContainsToken)",
		name, name)
}

func isListGet(pass *analysis.Pass, call *ast.CallExpr) bool {
	sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Get" || len(call.Args) != 1 {
		return false
	}
	if !astx.IsNamed(pass.TypesInfo.TypeOf(sel.X), "net/http", "Header") {
		return false
	}
	name, ok := astx.StringConstant(pass, call.Args[0])
	return ok && listHeaders[http.CanonicalHeaderKey(name)]
}

func boundLocal(pass *analysis.Pass, call *ast.CallExpr, parents map[ast.Node]ast.Node) types.Object {
	e := ast.Expr(call)
	for {
		switch p := parents[e].(type) {
		case *ast.ParenExpr:
			e = p
			continue
		case *ast.CallExpr:
			if len(p.Args) == 0 || p.Args[0] != e || !headerValueWrapper(pass, p) {
				return nil
			}
			e = p
			continue
		case *ast.AssignStmt:
			if len(p.Lhs) != len(p.Rhs) {
				return nil
			}
			for i, rhs := range p.Rhs {
				if rhs != e {
					continue
				}
				if id, ok := p.Lhs[i].(*ast.Ident); ok {
					return pass.TypesInfo.ObjectOf(id)
				}
				return nil
			}
			return nil
		case *ast.ValueSpec:
			for i, v := range p.Values {
				if v != e {
					continue
				}
				if i < len(p.Names) {
					return pass.TypesInfo.ObjectOf(p.Names[i])
				}
				return nil
			}
			return nil
		}
		return nil
	}
}

func headerValueWrapper(pass *analysis.Pass, call *ast.CallExpr) bool {
	switch astx.QualifiedCallee(pass, ast.Unparen(call.Fun)) {
	case "strings.TrimSpace", "strings.Trim", "strings.TrimLeft", "strings.TrimRight",
		"strings.TrimPrefix", "strings.TrimSuffix", "strings.ToLower", "strings.ToUpper", "strings.Clone":
		return true
	}
	return false
}
