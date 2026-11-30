package compositekey

import (
	"go/ast"
	"go/token"
	"go/types"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/astx"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/pathflow"
)

const msgPrintKey = "map key built from %%%s of %s (%s): fmt prints a pointer's address and a dynamic value's fields, so equal configurations print differently and the map grows per call; key by reflect.Type or a comparable struct"

var syncMapKeyMethods = map[string]bool{
	"Load": true, "Store": true, "LoadOrStore": true, "LoadAndDelete": true,
	"Delete": true, "Swap": true, "CompareAndSwap": true, "CompareAndDelete": true,
}

type printKey struct {
	verb    string
	operand ast.Expr
	why     string
}

func runPrintKey(pass *analysis.Pass) {
	helpers := printKeyHelpers(pass)
	for _, f := range pass.Files {
		if pathflow.IsTestFile(pass, f) {
			continue
		}
		bound := boundExprs(pass, f)
		reported := map[token.Pos]bool{}
		check := func(key ast.Expr) {
			pk, at := printKeyOrigin(pass, key, bound, helpers, 0)
			if pk == nil || reported[at] {
				return
			}
			reported[at] = true
			pass.Reportf(key.Pos(), msgPrintKey, pk.verb, types.ExprString(pk.operand), pk.why)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			switch e := n.(type) {
			case *ast.IndexExpr:
				if t := pass.TypesInfo.TypeOf(e.X); t != nil {
					if _, ok := t.Underlying().(*types.Map); ok {
						check(e.Index)
					}
				}
			case *ast.CallExpr:
				sel, ok := e.Fun.(*ast.SelectorExpr)
				if !ok || !syncMapKeyMethods[sel.Sel.Name] || len(e.Args) == 0 || !isSyncMap(pass.TypesInfo.TypeOf(sel.X)) {
					return true
				}
				check(e.Args[0])
			}
			return true
		})
	}
}

func isSyncMap(t types.Type) bool {
	if t == nil {
		return false
	}
	if p, ok := t.(*types.Pointer); ok {
		t = p.Elem()
	}
	n, ok := t.(*types.Named)
	return ok && n.Obj().Pkg() != nil && n.Obj().Pkg().Path() == "sync" && n.Obj().Name() == "Map"
}

func printKeyOrigin(pass *analysis.Pass, key ast.Expr, bound map[types.Object]ast.Expr, helpers map[*types.Func]*printKey, depth int) (*printKey, token.Pos) {
	if depth > maxDepth {
		return nil, 0
	}
	key = ast.Unparen(key)
	switch x := key.(type) {
	case *ast.Ident:
		obj := pass.TypesInfo.ObjectOf(x)
		if e, ok := bound[obj]; ok {
			pk, _ := printKeyOrigin(pass, e, bound, helpers, depth+1)
			if pk != nil {
				return pk, obj.Pos()
			}
		}
	case *ast.CallExpr:
		if pk := flaggedSprintf(pass, x); pk != nil {
			return pk, x.Pos()
		}
		var id *ast.Ident
		switch f := x.Fun.(type) {
		case *ast.Ident:
			id = f
		case *ast.SelectorExpr:
			id = f.Sel
		}
		if id != nil {
			if fn, ok := pass.TypesInfo.Uses[id].(*types.Func); ok {
				if pk := helpers[fn]; pk != nil {
					return pk, x.Pos()
				}
			}
		}
	}
	return nil, 0
}

func printKeyHelpers(pass *analysis.Pass) map[*types.Func]*printKey {
	out := map[*types.Func]*printKey{}
	for _, f := range pass.Files {
		for _, d := range f.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Body == nil || fd.Type.Results == nil || fd.Type.Results.NumFields() != 1 {
				continue
			}
			fn, ok := pass.TypesInfo.Defs[fd.Name].(*types.Func)
			if !ok {
				continue
			}
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				if _, ok := n.(*ast.FuncLit); ok {
					return false
				}
				r, ok := n.(*ast.ReturnStmt)
				if !ok || len(r.Results) != 1 || out[fn] != nil {
					return true
				}
				if call, ok := ast.Unparen(r.Results[0]).(*ast.CallExpr); ok {
					if pk := flaggedSprintf(pass, call); pk != nil && !pinnedByTypeSwitch(pass, fd.Body, r, pk.operand) {
						out[fn] = pk
					}
				}
				return true
			})
		}
	}
	return out
}

func pinnedByTypeSwitch(pass *analysis.Pass, body *ast.BlockStmt, node ast.Node, operand ast.Expr) bool {
	id, ok := ast.Unparen(operand).(*ast.Ident)
	if !ok {
		return false
	}
	obj := pass.TypesInfo.Uses[id]
	pinned := false
	ast.Inspect(body, func(n ast.Node) bool {
		ts, ok := n.(*ast.TypeSwitchStmt)
		if !ok || pinned {
			return !pinned
		}
		var x ast.Expr
		switch a := ts.Assign.(type) {
		case *ast.AssignStmt:
			x = a.Rhs[0]
		case *ast.ExprStmt:
			x = a.X
		}
		ta, ok := x.(*ast.TypeAssertExpr)
		if !ok {
			return true
		}
		sw, ok := ast.Unparen(ta.X).(*ast.Ident)
		if !ok {
			return true
		}
		for _, s := range ts.Body.List {
			cc := s.(*ast.CaseClause)
			if cc.List == nil || node.Pos() < cc.Pos() || node.End() > cc.End() {
				continue
			}
			if pass.TypesInfo.Uses[sw] == obj || pass.TypesInfo.Implicits[cc] == obj {
				concrete := true
				for _, t := range cc.List {
					if tt := pass.TypesInfo.TypeOf(t); tt == nil || types.IsInterface(tt) {
						concrete = false
					}
				}
				pinned = concrete
			}
		}
		return true
	})
	return pinned
}

func flaggedSprintf(pass *analysis.Pass, call *ast.CallExpr) *printKey {
	name := qualifiedCallee(pass, call.Fun)
	switch name {
	case "fmt.Sprint":
		for _, a := range call.Args {
			if why := unstablePrint(pass.TypesInfo.TypeOf(a)); why != "" {
				return &printKey{verb: "v", operand: a, why: why}
			}
		}
	case "fmt.Sprintf":
		if len(call.Args) == 0 {
			return nil
		}
		format, ok := astx.StringConstant(pass, call.Args[0])
		if !ok {
			return nil
		}
		args := call.Args[1:]
		var key *printKey
		for d := range astx.FormatDirectives(format, len(args)) {
			if d.Invalid || d.Indexed || d.Star {
				return nil
			}
			if key != nil || d.Verb != 'v' || d.Arg >= len(args) {
				continue
			}
			a := args[d.Arg]
			if why := unstablePrint(pass.TypesInfo.TypeOf(a)); why != "" {
				flags := strings.Map(func(flag rune) rune {
					if flag == '+' || flag == '#' {
						return flag
					}
					return -1
				}, d.Flags)
				key = &printKey{verb: flags + "v", operand: a, why: why}
			}
		}
		return key
	}
	return nil
}

func unstablePrint(t types.Type) string {
	if t == nil || printsByMethod(t) {
		return ""
	}
	switch u := t.Underlying().(type) {
	case *types.Interface:
		if u.NumMethods() == 0 {
			return ""
		}
		return "an interface value prints its dynamic value's fields"
	case *types.Pointer:
		if st, ok := u.Elem().Underlying().(*types.Struct); ok && plainStruct(st, 0) {
			return ""
		}
		return "a pointer prints an address"
	}
	return ""
}

func printsByMethod(t types.Type) bool {
	ms := types.NewMethodSet(t)
	for i := range ms.Len() {
		switch ms.At(i).Obj().Name() {
		case "String", "Error":
			return true
		}
	}
	return false
}

func plainStruct(st *types.Struct, depth int) bool {
	if depth > 4 {
		return false
	}
	for f := range st.Fields() {
		switch u := f.Type().Underlying().(type) {
		case *types.Basic:
			if u.Kind() == types.UnsafePointer {
				return false
			}
		case *types.Array:
			if _, ok := u.Elem().Underlying().(*types.Basic); !ok {
				return false
			}
		case *types.Struct:
			if !plainStruct(u, depth+1) {
				return false
			}
		default:
			return false
		}
	}
	return true
}
