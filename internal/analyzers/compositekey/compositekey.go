// Package compositekey reports a map or store key joined from parts with
// a control-character separator (a + "\x00" + b), which two distinct
// pairs can share, and a key built from a %v print of a value whose
// print is not a stable name for it. Use a struct key or a
// length-prefixed encoding, and key a configuration by its type or by a
// comparable struct of its fields.
package compositekey

import (
	"go/ast"
	"go/token"
	"go/types"
	"strings"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/astx"
	"golang.org/x/tools/go/analysis"
)

var Analyzer = &analysis.Analyzer{
	Name: "compositekey",
	Doc:  "forbids delimiter-joined concatenations (a + \"\\x00\" + b, single-char SEP) used as map keys, prefix scans, or keyed-store arguments; use a struct key or length-prefix the first field",
	Run:  run,
}

const maxDepth = 8

func run(pass *analysis.Pass) (any, error) {
	helpers := joinHelpers(pass)
	for _, f := range pass.Files {
		checkFile(pass, f, helpers)
	}
	runPrintKey(pass)
	return nil, nil
}

func joinHelpers(pass *analysis.Pass) map[*types.Func]ast.Expr {
	out := map[*types.Func]ast.Expr{}
	for _, f := range pass.Files {
		for _, decl := range f.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Body == nil || fd.Type.Results == nil {
				continue
			}
			if len(fd.Type.Results.List) != 1 || len(fd.Body.List) == 0 {
				continue
			}
			ret, ok := fd.Body.List[len(fd.Body.List)-1].(*ast.ReturnStmt)
			if !ok || len(ret.Results) != 1 {
				continue
			}
			fn, ok := pass.TypesInfo.Defs[fd.Name].(*types.Func)
			if !ok {
				continue
			}
			if !rebindsOnly(pass, fd.Body.List[:len(fd.Body.List)-1], fn) {
				continue
			}
			if joinSeparator(pass, ret.Results[0], nil) != "" {
				out[fn] = ret.Results[0]
			}
		}
	}
	return out
}

func rebindsOnly(pass *analysis.Pass, stmts []ast.Stmt, fn *types.Func) bool {
	sig, ok := fn.Type().(*types.Signature)
	if !ok {
		return false
	}
	params := sig.Params()
	isParam := func(id *ast.Ident) bool {
		obj := pass.TypesInfo.ObjectOf(id)
		for i := range params.Len() {
			if params.At(i) == obj {
				return true
			}
		}
		return false
	}
	for _, st := range stmts {
		switch s := st.(type) {
		case *ast.AssignStmt:
			if s.Tok != token.ASSIGN {
				return false
			}
			for _, lhs := range s.Lhs {
				id, ok := lhs.(*ast.Ident)
				if !ok || !isParam(id) {
					return false
				}
			}
		case *ast.IfStmt:
			if s.Init != nil {
				return false
			}
			branch := append([]ast.Stmt{}, s.Body.List...)
			if s.Else != nil {
				eb, ok := s.Else.(*ast.BlockStmt)
				if !ok {
					return false
				}
				branch = append(branch, eb.List...)
			}
			if !rebindsOnly(pass, branch, fn) {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func checkFile(pass *analysis.Pass, f *ast.File, helpers map[*types.Func]ast.Expr) {
	bound := boundExprs(pass, f)
	type tag struct {
		obj types.Object
		pos token.Pos
	}
	reported := map[tag]bool{}

	report := func(x ast.Expr) {
		src := keyOrigin(pass, x, bound, helpers, 0)
		if src == nil {
			return
		}
		sep := joinSeparator(pass, src.join, bound)
		if src.obj != nil {
			t := tag{obj: src.obj}
			if reported[t] {
				return
			}
			reported[t] = true
			pass.Reportf(src.obj.Pos(), "%s joins parts with the %q separator into a key: a value containing it in one part makes two distinct pairs collide; use a struct key or a length-prefixed encoding", src.obj.Name(), sep)
			return
		}
		t := tag{pos: src.node.Pos()}
		if reported[t] {
			return
		}
		reported[t] = true
		pass.Reportf(src.node.Pos(), "this concatenation joins parts with the %q separator into a key: a value containing it in one part makes two distinct pairs collide; use a struct key or a length-prefixed encoding", sep)
	}

	isKey := func(x ast.Expr) bool {
		return keyOrigin(pass, x, bound, helpers, 0) != nil
	}

	ast.Inspect(f, func(n ast.Node) bool {
		switch e := n.(type) {
		case *ast.IndexExpr:
			if _, isMap := astx.MapUnderlying(pass, e.X); isMap && isKey(e.Index) {
				report(e.Index)
			}
		case *ast.CompositeLit:
			if _, isMap := astx.MapUnderlying(pass, e); isMap {
				for _, elt := range e.Elts {
					kv, ok := elt.(*ast.KeyValueExpr)
					if !ok {
						continue
					}
					if isKey(kv.Key) {
						report(kv.Key)
					}
				}
			}
		case *ast.CallExpr:
			if qualifiedCallee(pass, e.Fun) == "delete" && len(e.Args) == 2 && isKey(e.Args[1]) {
				report(e.Args[1])
				return true
			}
			if qualifiedCallee(pass, e.Fun) == "strings.HasPrefix" && len(e.Args) == 2 && isKey(e.Args[1]) {
				report(e.Args[1])
				return true
			}
			if fn, ok := astx.CalleeFunc(pass, e.Fun); ok {
				if sig, ok := fn.Type().(*types.Signature); ok {
					params := sig.Params()
					for i, arg := range e.Args {
						if i >= params.Len() {
							break
						}
						if strings.Contains(strings.ToLower(params.At(i).Name()), "key") && isKey(arg) {
							report(arg)
						}
					}
				}
			}
		}
		return true
	})
}

type keySource struct {
	obj  types.Object
	join ast.Expr
	node ast.Node
}

func keyOrigin(pass *analysis.Pass, x ast.Expr, bound map[types.Object]ast.Expr, helpers map[*types.Func]ast.Expr, depth int) *keySource {
	if depth > maxDepth {
		return nil
	}
	switch e := x.(type) {
	case *ast.ParenExpr:
		return keyOrigin(pass, e.X, bound, helpers, depth+1)
	case *ast.BinaryExpr:
		if joinSeparator(pass, e, bound) != "" {
			return &keySource{join: e, node: e}
		}
		return nil
	case *ast.Ident:
		obj := pass.TypesInfo.ObjectOf(e)
		if obj == nil {
			return nil
		}
		if src, ok := bound[obj]; ok {
			if o := keyOrigin(pass, src, bound, helpers, depth+1); o != nil {
				if o.obj != nil {
					return o
				}
				return &keySource{obj: obj, join: o.join, node: src}
			}
		}
		return nil
	case *ast.SelectorExpr:
		obj := pass.TypesInfo.ObjectOf(e.Sel)
		if obj == nil {
			return nil
		}
		if src, ok := bound[obj]; ok {
			if o := keyOrigin(pass, src, bound, helpers, depth+1); o != nil {
				if o.obj != nil {
					return o
				}
				return &keySource{obj: obj, join: o.join, node: src}
			}
		}
		return nil
	case *ast.CallExpr:
		if fn, ok := astx.CalleeFunc(pass, e.Fun); ok {
			if join, ok := helpers[fn]; ok {
				return &keySource{obj: fn, join: join, node: e}
			}
		}
		switch qualifiedCallee(pass, e.Fun) {
		case "strings.ToLower", "strings.ToUpper", "strings.TrimSpace":
			if len(e.Args) == 1 {
				return keyOrigin(pass, e.Args[0], bound, helpers, depth+1)
			}
		}
		return nil
	}
	return nil
}

func joinSeparator(pass *analysis.Pass, x ast.Expr, bound map[types.Object]ast.Expr) string {
	var ops []ast.Expr
	if !flattenJoin(x, &ops) {
		return ""
	}
	var sep string
	nonConst := 0
	for _, op := range ops {
		if cv, ok := stringConstantResolving(pass, op, bound, 0); ok {
			if len(cv) == 1 && (cv[0] < 0x20 || cv[0] == 0x7f) {
				sep = cv
			}
			continue
		}
		nonConst++
	}
	if sep == "" || nonConst == 0 {
		return ""
	}
	if tv, ok := pass.TypesInfo.Types[x]; ok && tv.Type != nil {
		if b, ok := tv.Type.Underlying().(*types.Basic); !ok || b.Info()&types.IsString == 0 {
			return ""
		}
	}
	if lengthPrefixed(pass, ops) {
		return ""
	}
	return sep
}

func flattenJoin(x ast.Expr, ops *[]ast.Expr) bool {
	switch e := x.(type) {
	case *ast.ParenExpr:
		return flattenJoin(e.X, ops)
	case *ast.BinaryExpr:
		if e.Op != token.ADD {
			return false
		}
		return flattenJoin(e.X, ops) && flattenJoin(e.Y, ops)
	default:
		*ops = append(*ops, x)
		return true
	}
}

func lengthPrefixed(pass *analysis.Pass, ops []ast.Expr) bool {
	for _, op := range ops {
		call, ok := op.(*ast.CallExpr)
		if !ok || len(call.Args) != 1 {
			continue
		}
		switch qualifiedCallee(pass, call.Fun) {
		case "strconv.Itoa", "fmt.Sprint":
			lenArg, ok := call.Args[0].(*ast.CallExpr)
			if !ok || qualifiedCallee(pass, lenArg.Fun) != "len" || len(lenArg.Args) != 1 {
				continue
			}
			for _, other := range ops {
				if exprPrintsSame(lenArg.Args[0], other) {
					return true
				}
			}
		}
	}
	return false
}

func exprPrintsSame(a, b ast.Expr) bool {
	if p, ok := a.(*ast.ParenExpr); ok {
		return exprPrintsSame(p.X, b)
	}
	if p, ok := b.(*ast.ParenExpr); ok {
		return exprPrintsSame(a, p.X)
	}
	switch av := a.(type) {
	case *ast.Ident:
		bv, ok := b.(*ast.Ident)
		return ok && av.Name == bv.Name
	case *ast.SelectorExpr:
		bv, ok := b.(*ast.SelectorExpr)
		return ok && exprPrintsSame(av.X, bv.X) && av.Sel.Name == bv.Sel.Name
	}
	return false
}

func stringConstantResolving(pass *analysis.Pass, e ast.Expr, bound map[types.Object]ast.Expr, depth int) (string, bool) {
	if depth > 4 {
		return "", false
	}
	if s, ok := astx.StringConstant(pass, e); ok {
		return s, true
	}
	if id, ok := ast.Unparen(e).(*ast.Ident); ok {
		if obj := pass.TypesInfo.ObjectOf(id); obj != nil {
			if src, ok := bound[obj]; ok {
				return stringConstantResolving(pass, src, bound, depth+1)
			}
		}
	}
	return "", false
}

func boundExprs(pass *analysis.Pass, f *ast.File) map[types.Object]ast.Expr {
	m := map[types.Object]ast.Expr{}
	ast.Inspect(f, func(n ast.Node) bool {
		switch st := n.(type) {
		case *ast.AssignStmt:
			if st.Tok != token.ASSIGN && st.Tok != token.DEFINE {
				return true
			}
			if len(st.Lhs) != 1 || len(st.Rhs) != 1 {
				return true
			}
			switch lhs := st.Lhs[0].(type) {
			case *ast.Ident:
				if lhs.Name != "_" {
					if obj := pass.TypesInfo.ObjectOf(lhs); obj != nil {
						m[obj] = st.Rhs[0]
					}
				}
			case *ast.SelectorExpr:
				if obj := pass.TypesInfo.ObjectOf(lhs.Sel); obj != nil {
					m[obj] = st.Rhs[0]
				}
			}
		case *ast.ValueSpec:
			if len(st.Names) != 1 || len(st.Values) != 1 || st.Names[0].Name == "_" {
				return true
			}
			if obj := pass.TypesInfo.ObjectOf(st.Names[0]); obj != nil {
				m[obj] = st.Values[0]
			}
		}
		return true
	})
	return m
}

func qualifiedCallee(pass *analysis.Pass, fun ast.Expr) string {
	if id, ok := fun.(*ast.Ident); ok {
		if b, ok := pass.TypesInfo.Uses[id].(*types.Builtin); ok {
			return b.Name()
		}
	}
	return astx.QualifiedCallee(pass, fun)
}
