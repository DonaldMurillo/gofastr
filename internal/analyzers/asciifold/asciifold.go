// Package asciifold reports a registry lookup keyed on strings.ToLower
// or ToUpper, an == between two such folds, and a strings.EqualFold
// against an ASCII constant that guards a lookup: Unicode folding maps
// look-alikes onto ASCII (ſ to S), so a homoglyph resolves a real entry.
// Fold with internal/asciicase.Lower, or refuse non-ASCII keys before
// folding.
package asciifold

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"strings"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/astx"
	"golang.org/x/tools/go/analysis"
)

var Analyzer = &analysis.Analyzer{
	Name: "asciifold",
	Doc:  "forbids registry lookups keyed by strings.ToLower/ToUpper, comparisons of two folds, or guards by EqualFold with an ASCII constant: Unicode case folding maps homoglyphs onto ASCII (ſ → S), so fold ASCII only or refuse non-ASCII keys first",
	Run:  run,
}

const maxDepth = 6

func run(pass *analysis.Pass) (any, error) {
	helpers := foldHelpers(pass)
	foldVars := foldVariables(pass)
	for _, f := range pass.Files {
		bound := boundExprs(pass, f)
		pinned := asciiPinned(pass, f)
		foldPopulated := foldWrittenMaps(pass, f, bound, helpers, foldVars)
		discards := discardLookups(pass, f)
		var ifStack []*ast.IfStmt
		var nodeStack []ast.Node
		ast.Inspect(f, func(n ast.Node) bool {
			if n == nil {
				if len(nodeStack) > 0 {
					done := nodeStack[len(nodeStack)-1]
					nodeStack = nodeStack[:len(nodeStack)-1]
					if _, ok := done.(*ast.IfStmt); ok && len(ifStack) > 0 {
						ifStack = ifStack[:len(ifStack)-1]
					}
				}
				return true
			}
			nodeStack = append(nodeStack, n)
			pop := func() { nodeStack = nodeStack[:len(nodeStack)-1] }
			switch e := n.(type) {
			case *ast.IfStmt:
				ifStack = append(ifStack, e)
			case *ast.AssignStmt:
				if e.Tok.String() == "=" && isFoldWrite(pass, e, bound, helpers, foldVars) {
					pop()
					return false
				}
			case *ast.IndexExpr:
				if !isRegistry(pass, e.X) || discards[e.Pos()] {
					return true
				}
				if foldPopulated[mapObj(pass, e.X)] {
					return true
				}
				if inner := foldArg(pass, e.Index, bound, helpers, foldVars, 0); inner != nil {
					if !pinnedIdent(pass, inner, pinned) {
						pass.Reportf(e.Pos(), "registry lookup folds Unicode case: ToLower/ToUpper map look-alikes onto ASCII (ſ → S), so a homoglyph resolves a real entry; fold ASCII only or refuse non-ASCII keys first")
					}
				}
			case *ast.BinaryExpr:
				if e.Op != token.EQL && e.Op != token.NEQ {
					return true
				}
				l := foldArg(pass, e.X, bound, helpers, foldVars, 0)
				r := foldArg(pass, e.Y, bound, helpers, foldVars, 0)
				if l == nil || r == nil || pinnedIdent(pass, l, pinned) || pinnedIdent(pass, r, pinned) {
					return true
				}
				pass.Reportf(e.Pos(), "folded comparison: both sides go through ToLower/ToUpper, which map look-alikes onto ASCII (ſ → S, K → k), so a homoglyph equals a real name; fold with internal/asciicase.Lower or refuse non-ASCII first")
			case *ast.CallExpr:
				if qualifiedCallee(pass, e.Fun) != "strings.EqualFold" || len(e.Args) != 2 {
					return true
				}
				if !hasASCIIConstantArg(pass, e.Args) {
					return true
				}
				if len(ifStack) == 0 {
					return true
				}
				if obj := foldedOperand(pass, e.Args, bound); obj != nil && branchKeysOn(pass, ifStack[len(ifStack)-1], obj, bound, helpers, foldVars) {
					pass.Reportf(e.Pos(), "EqualFold against an ASCII constant guards a lookup: Unicode case folding maps look-alikes onto ASCII (ſ → S), so a homoglyph passes the guard; compare ASCII only or refuse non-ASCII keys first")
				}
			}
			return true
		})
	}
	return nil, nil
}

func pinnedIdent(pass *analysis.Pass, x ast.Expr, pinned map[types.Object][]pinFact) bool {
	id, ok := x.(*ast.Ident)
	if !ok {
		return false
	}
	for _, fact := range pinned[pass.TypesInfo.ObjectOf(id)] {
		if fact.end != 0 && fact.end < id.Pos() {
			return true
		}
		if fact.thenPos != 0 && fact.thenPos <= id.Pos() && id.End() <= fact.thenEnd {
			return true
		}
	}
	return false
}

func mapObj(pass *analysis.Pass, x ast.Expr) types.Object {
	switch e := x.(type) {
	case *ast.Ident:
		return pass.TypesInfo.ObjectOf(e)
	case *ast.SelectorExpr:
		if id, ok := e.X.(*ast.Ident); ok {
			if _, isPkg := pass.TypesInfo.Uses[id].(*types.PkgName); isPkg {
				return nil
			}
		}
		if obj := pass.TypesInfo.ObjectOf(e.Sel); obj != nil {
			return obj
		}
	}
	return nil
}

func foldWrittenMaps(pass *analysis.Pass, f *ast.File, bound map[types.Object]ast.Expr, helpers map[*types.Func]int, foldVars map[types.Object]bool) map[types.Object]bool {
	out := map[types.Object]bool{}
	ast.Inspect(f, func(n ast.Node) bool {
		st, ok := n.(*ast.AssignStmt)
		if !ok {
			return true
		}
		for _, lhs := range st.Lhs {
			if idx, ok := lhs.(*ast.IndexExpr); ok {
				if foldArg(pass, idx.Index, bound, helpers, foldVars, 0) != nil {
					if obj := mapObj(pass, idx.X); obj != nil {
						out[obj] = true
					}
				}
			}
		}
		return true
	})
	return out
}

func discardLookups(pass *analysis.Pass, f *ast.File) map[token.Pos]bool {
	out := map[token.Pos]bool{}
	var funcs []*ast.FuncDecl
	for _, d := range f.Decls {
		if fd, ok := d.(*ast.FuncDecl); ok && fd.Body != nil {
			funcs = append(funcs, fd)
		}
	}
	ast.Inspect(f, func(n ast.Node) bool {
		st, ok := n.(*ast.AssignStmt)
		if !ok {
			return true
		}
		if len(st.Lhs) == 1 && len(st.Rhs) == 1 {
			if id, ok := st.Lhs[0].(*ast.Ident); ok && id.Name == "_" {
				if idx, ok := st.Rhs[0].(*ast.IndexExpr); ok {
					out[idx.Pos()] = true
				}
			}
			return true
		}
		if len(st.Lhs) != 2 || len(st.Rhs) != 1 {
			return true
		}
		if id, ok := st.Lhs[0].(*ast.Ident); !ok || id.Name != "_" {
			return true
		}
		idx, ok := st.Rhs[0].(*ast.IndexExpr)
		if !ok {
			return true
		}
		name := ""
		if obj := mapObj(pass, idx.X); obj != nil {
			name = obj.Name()
		}
		for _, fd := range funcs {
			if fd.Pos() <= idx.Pos() && idx.Pos() <= fd.End() {
				name += " " + fd.Name.Name
			}
		}
		denial := false
		for _, kw := range []string{"deny", "block", "sensitive", "reserved", "forbidden", "reject", "strip"} {
			if strings.Contains(strings.ToLower(name), kw) {
				denial = true
				break
			}
		}
		if !denial {
			if okID, ok := st.Lhs[1].(*ast.Ident); ok && okID.Name != "_" {
				if obj := pass.TypesInfo.ObjectOf(okID); obj != nil && usedNegated(pass, f, obj) {
					denial = true
				}
			}
		}
		if denial {
			out[idx.Pos()] = true
		}
		return true
	})
	return out
}

func usedNegated(pass *analysis.Pass, f *ast.File, obj types.Object) bool {
	found := false
	ast.Inspect(f, func(n ast.Node) bool {
		if u, ok := n.(*ast.UnaryExpr); ok && u.Op == token.NOT {
			if id, ok := u.X.(*ast.Ident); ok && pass.TypesInfo.ObjectOf(id) == obj {
				found = true
				return false
			}
		}
		return true
	})
	return found
}

func isFoldWrite(pass *analysis.Pass, st *ast.AssignStmt, bound map[types.Object]ast.Expr, helpers map[*types.Func]int, foldVars map[types.Object]bool) bool {
	for _, lhs := range st.Lhs {
		if idx, ok := lhs.(*ast.IndexExpr); ok {
			if foldArg(pass, idx.Index, bound, helpers, foldVars, 0) != nil {
				return true
			}
		}
	}
	return false
}

func foldedOperand(pass *analysis.Pass, args []ast.Expr, bound map[types.Object]ast.Expr) types.Object {
	for _, a := range args {
		tv, ok := pass.TypesInfo.Types[a]
		if ok && tv.Value != nil {
			continue
		}
		x := a
		for i := 0; i < 4; i++ {
			switch e := x.(type) {
			case *ast.ParenExpr:
				x = e.X
			case *ast.CallExpr:
				if qualifiedCallee(pass, e.Fun) == "strings.TrimSpace" && len(e.Args) == 1 {
					x = e.Args[0]
				} else {
					return nil
				}
			case *ast.Ident:
				return pass.TypesInfo.ObjectOf(e)
			default:
				return nil
			}
		}
	}
	return nil
}

func branchKeysOn(pass *analysis.Pass, st *ast.IfStmt, obj types.Object, bound map[types.Object]ast.Expr, helpers map[*types.Func]int, foldVars map[types.Object]bool) bool {
	found := false
	ast.Inspect(st.Body, func(n ast.Node) bool {
		idx, ok := n.(*ast.IndexExpr)
		if !ok {
			return true
		}
		key := idx.Index
		if foldArg(pass, key, bound, helpers, foldVars, 0) != nil {
			key = foldArg(pass, key, bound, helpers, foldVars, 0)
		}
		if id, ok := key.(*ast.Ident); ok && pass.TypesInfo.ObjectOf(id) == obj {
			if isRegistry(pass, idx.X) {
				found = true
				return false
			}
		}
		return true
	})
	return found
}

func isRegistry(pass *analysis.Pass, x ast.Expr) bool {
	tv, ok := pass.TypesInfo.Types[x]
	if !ok || tv.Type == nil {
		return false
	}
	m, ok := tv.Type.Underlying().(*types.Map)
	if !ok {
		return false
	}
	switch v := m.Elem().Underlying().(type) {
	case *types.Struct:
		return true
	case *types.Pointer:
		_, isStruct := v.Elem().Underlying().(*types.Struct)
		return isStruct
	case *types.Signature:
		return true
	}
	return false
}

func foldArg(pass *analysis.Pass, x ast.Expr, bound map[types.Object]ast.Expr, helpers map[*types.Func]int, foldVars map[types.Object]bool, depth int) ast.Expr {
	if depth > maxDepth {
		return nil
	}
	switch e := x.(type) {
	case *ast.ParenExpr:
		return foldArg(pass, e.X, bound, helpers, foldVars, depth+1)
	case *ast.CallExpr:
		switch qualifiedCallee(pass, e.Fun) {
		case "strings.ToLower", "strings.ToUpper":
			if len(e.Args) == 1 {
				return e.Args[0]
			}
		case "strings.TrimSpace":
			if len(e.Args) == 1 {
				if inner := foldArg(pass, e.Args[0], bound, helpers, foldVars, depth+1); inner != nil {
					return inner
				}
			}
		}
		if fn, ok := astx.CalleeFunc(pass, e.Fun); ok {
			if pi, ok := helpers[fn]; ok && pi < len(e.Args) {
				return e.Args[pi]
			}
		}
		if id, ok := e.Fun.(*ast.Ident); ok && len(e.Args) == 1 {
			if obj := pass.TypesInfo.ObjectOf(id); obj != nil && foldVars[obj] {
				return e.Args[0]
			}
		}
		return nil
	case *ast.Ident:
		if obj := pass.TypesInfo.ObjectOf(e); obj != nil {
			if src, ok := bound[obj]; ok {
				return foldArg(pass, src, bound, helpers, foldVars, depth+1)
			}
		}
		return nil
	}
	return nil
}

func foldHelpers(pass *analysis.Pass) map[*types.Func]int {
	out := map[*types.Func]int{}
	for _, f := range pass.Files {
		for _, decl := range f.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Body == nil || fd.Type.Results == nil {
				continue
			}
			if len(fd.Type.Results.List) != 1 || len(fd.Body.List) != 1 {
				continue
			}
			ret, ok := fd.Body.List[0].(*ast.ReturnStmt)
			if !ok || len(ret.Results) != 1 {
				continue
			}
			fn, ok := pass.TypesInfo.Defs[fd.Name].(*types.Func)
			if !ok {
				continue
			}
			if pi, ok := foldParamIndex(pass, ret.Results[0], fn); ok {
				out[fn] = pi
			}
		}
	}
	return out
}

func foldParamIndex(pass *analysis.Pass, e ast.Expr, fn *types.Func) (int, bool) {
	sig, ok := fn.Type().(*types.Signature)
	if !ok {
		return 0, false
	}
	params := sig.Params()
	for range maxDepth {
		switch x := e.(type) {
		case *ast.ParenExpr:
			e = x.X
		case *ast.CallExpr:
			switch qualifiedCallee(pass, x.Fun) {
			case "strings.ToLower", "strings.ToUpper", "strings.TrimSpace":
				if len(x.Args) != 1 {
					return 0, false
				}
				e = x.Args[0]
			default:
				return 0, false
			}
		case *ast.Ident:
			if obj := pass.TypesInfo.ObjectOf(x); obj != nil {
				for i := range params.Len() {
					if params.At(i) == obj {
						return i, true
					}
				}
			}
			return 0, false
		default:
			return 0, false
		}
	}
	return 0, false
}

func foldVariables(pass *analysis.Pass) map[types.Object]bool {
	out := map[types.Object]bool{}
	for _, f := range pass.Files {
		for _, decl := range f.Decls {
			gd, ok := decl.(*ast.GenDecl)
			if !ok || gd.Tok != token.VAR {
				continue
			}
			for _, spec := range gd.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok || len(vs.Names) != 1 || len(vs.Values) != 1 {
					continue
				}
				switch qualifiedCallee(pass, vs.Values[0]) {
				case "strings.ToLower", "strings.ToUpper":
					if obj := pass.TypesInfo.ObjectOf(vs.Names[0]); obj != nil {
						out[obj] = true
					}
				}
			}
		}
	}
	return out
}

func hasASCIIConstantArg(pass *analysis.Pass, args []ast.Expr) bool {
	for _, a := range args {
		tv, ok := pass.TypesInfo.Types[a]
		if !ok || tv.Value == nil || tv.Value.Kind() != constant.String {
			continue
		}
		s := constant.StringVal(tv.Value)
		if s == "" {
			continue
		}
		ascii := true
		for i := 0; i < len(s); i++ {
			if s[i] >= 0x80 {
				ascii = false
				break
			}
		}
		if ascii {
			return true
		}
	}
	return false
}

func asciiPinned(pass *analysis.Pass, f *ast.File) map[types.Object][]pinFact {
	pinned := map[types.Object][]pinFact{}
	ast.Inspect(f, func(n ast.Node) bool {
		st, ok := n.(*ast.IfStmt)
		if !ok || st.Cond == nil {
			return true
		}
		leaves := ifLeaves(st)
		cb := map[types.Object]types.Object{}
		ast.Inspect(st.Cond, func(c ast.Node) bool {
			call, ok := c.(*ast.CallExpr)
			if !ok || len(call.Args) != 2 {
				return true
			}
			switch astx.CalleeName(call.Fun) {
			case "ContainsFunc", "IndexFunc":
			default:
				return true
			}
			src, ok := call.Args[0].(*ast.Ident)
			if !ok {
				return true
			}
			lit, ok := call.Args[1].(*ast.FuncLit)
			if !ok || len(lit.Type.Params.List) != 1 {
				return true
			}
			srcObj := pass.TypesInfo.ObjectOf(src)
			for _, name := range lit.Type.Params.List[0].Names {
				if obj := pass.TypesInfo.ObjectOf(name); obj != nil {
					cb[obj] = srcObj
				}
			}
			return true
		})
		matched := map[types.Object]bool{}
		ast.Inspect(st.Cond, func(c ast.Node) bool {
			switch e := c.(type) {
			case *ast.BinaryExpr:
				switch e.Op {
				case token.LSS, token.LEQ, token.GTR, token.GEQ, token.EQL, token.NEQ:
				default:
					return true
				}
				for _, side := range [2]struct{ view, lit ast.Expr }{{e.X, e.Y}, {e.Y, e.X}} {
					lit, ok := side.lit.(*ast.BasicLit)
					if !ok || !isASCIIBound(lit) {
						continue
					}
					if obj := byteRuneView(pass, side.view, cb); obj != nil {
						matched[obj] = true
					}
				}
			case *ast.CallExpr:
				if containsFoldASCII(astx.CalleeName(e.Fun)) {
					for _, a := range e.Args {
						if id, ok := a.(*ast.Ident); ok {
							if obj := pass.TypesInfo.ObjectOf(id); obj != nil {
								matched[obj] = true
							}
						}
					}
				}
			}
			return true
		})
		for obj := range matched {
			var fact pinFact
			if leaves {
				fact.end = st.End()
			}
			if asciiPolarity(pass, st.Cond, obj, cb) == 1 {
				fact.thenPos, fact.thenEnd = st.Body.Pos(), st.Body.End()
			}
			if fact.end == 0 && fact.thenPos == 0 {
				continue
			}
			pinned[obj] = append(pinned[obj], fact)
		}
		return true
	})
	return pinned
}

type pinFact struct {
	end              token.Pos
	thenPos, thenEnd token.Pos
}

func asciiPolarity(pass *analysis.Pass, cond ast.Expr, obj types.Object, cb map[types.Object]types.Object) int {
	switch e := ast.Unparen(cond).(type) {
	case *ast.UnaryExpr:
		if e.Op != token.NOT {
			return 0
		}
		switch asciiPolarity(pass, e.X, obj, cb) {
		case 1:
			return -1
		case -1:
			return 1
		}
		return 0
	case *ast.BinaryExpr:
		switch e.Op {
		case token.LAND:
			return max(asciiPolarity(pass, e.X, obj, cb), asciiPolarity(pass, e.Y, obj, cb))
		case token.LOR:
			return min(asciiPolarity(pass, e.X, obj, cb), asciiPolarity(pass, e.Y, obj, cb))
		case token.EQL, token.NEQ:
			for _, side := range [2]struct{ call, bound ast.Expr }{{e.X, e.Y}, {e.Y, e.X}} {
				call, ok := ast.Unparen(side.call).(*ast.CallExpr)
				if !ok || astx.CalleeName(call.Fun) != "IndexFunc" || callPolarity(pass, call, obj, cb) != -1 {
					continue
				}
				value := pass.TypesInfo.Types[side.bound].Value
				if value == nil || value.Kind() != constant.Int || constant.Sign(value) != -1 || value.ExactString() != "-1" {
					continue
				}
				if e.Op == token.EQL {
					return 1
				}
				return -1
			}
		}
		return 0
	case *ast.CallExpr:
		return callPolarity(pass, e, obj, cb)
	}
	return 0
}

func callPolarity(pass *analysis.Pass, call *ast.CallExpr, obj types.Object, cb map[types.Object]types.Object) int {
	if len(call.Args) == 2 {
		switch astx.CalleeName(call.Fun) {
		case "ContainsFunc", "IndexFunc":
			if src, ok := call.Args[0].(*ast.Ident); ok && pass.TypesInfo.ObjectOf(src) == obj {
				if lit, ok := call.Args[1].(*ast.FuncLit); ok && badTrueCallback(pass, lit, obj, cb) {
					return -1
				}
			}
		}
		return 0
	}
	name := strings.ToLower(astx.CalleeName(call.Fun))
	if containsFoldASCII(name) {
		for _, a := range call.Args {
			if id, ok := a.(*ast.Ident); ok && pass.TypesInfo.ObjectOf(id) == obj {
				if strings.Contains(name, "nonascii") || strings.Contains(name, "notascii") {
					return -1
				}
				return 1
			}
		}
	}
	return 0
}

func badTrueCallback(pass *analysis.Pass, lit *ast.FuncLit, obj types.Object, cb map[types.Object]types.Object) bool {
	found := false
	ast.Inspect(lit.Body, func(n ast.Node) bool {
		ret, ok := n.(*ast.ReturnStmt)
		if !ok {
			return true
		}
		for _, r := range ret.Results {
			b, ok := ast.Unparen(r).(*ast.BinaryExpr)
			if !ok || (b.Op != token.GTR && b.Op != token.GEQ) {
				continue
			}
			if viewAtBound(pass, b, obj, cb) {
				found = true
			}
		}
		return !found
	})
	return found
}

func viewAtBound(pass *analysis.Pass, e *ast.BinaryExpr, obj types.Object, cb map[types.Object]types.Object) bool {
	for _, side := range [2]struct{ view, lit ast.Expr }{{e.X, e.Y}, {e.Y, e.X}} {
		lit, ok := side.lit.(*ast.BasicLit)
		if !ok || !isASCIIBound(lit) {
			continue
		}
		if byteRuneView(pass, side.view, cb) == obj {
			return true
		}
	}
	return false
}

func ifLeaves(st *ast.IfStmt) bool {
	for _, body := range []*ast.BlockStmt{st.Body, elseBlock(st.Else)} {
		if body == nil {
			continue
		}
		found := false
		ast.Inspect(body, func(n ast.Node) bool {
			switch v := n.(type) {
			case *ast.ReturnStmt, *ast.BranchStmt:
				found = true
			case *ast.CallExpr:
				if id, ok := v.Fun.(*ast.Ident); ok && id.Name == "panic" {
					found = true
				}
			}
			return !found
		})
		if found {
			return true
		}
	}
	return false
}

func elseBlock(els ast.Stmt) *ast.BlockStmt {
	if b, ok := els.(*ast.BlockStmt); ok {
		return b
	}
	return nil
}

func byteRuneView(pass *analysis.Pass, x ast.Expr, cb map[types.Object]types.Object) types.Object {
	switch e := x.(type) {
	case *ast.ParenExpr:
		return byteRuneView(pass, e.X, cb)
	case *ast.Ident:
		if obj := pass.TypesInfo.ObjectOf(e); obj != nil {
			if src, ok := cb[obj]; ok && src != nil {
				return src
			}
		}
		return nil
	case *ast.IndexExpr:
		if id, ok := e.X.(*ast.Ident); ok {
			return pass.TypesInfo.ObjectOf(id)
		}
	case *ast.CallExpr:
		if id, ok := e.Fun.(*ast.Ident); ok && (id.Name == "rune" || id.Name == "byte") && len(e.Args) == 1 {
			return byteRuneView(pass, e.Args[0], cb)
		}
	}
	return nil
}

func isASCIIBound(lit *ast.BasicLit) bool {
	if lit.Kind == token.INT {
		switch lit.Value {
		case "128", "127", "0x80", "0x7f", "0x7F", "0X80", "0X7f", "0X7F":
			return true
		}
		return false
	}
	if lit.Kind == token.STRING && len(lit.Value) >= 2 {
		v := lit.Value[1 : len(lit.Value)-1]
		return v == "\\x80" || v == "\\u017f" || v == "ſ"
	}
	return false
}

func containsFoldASCII(name string) bool {
	return strings.Contains(strings.ToLower(name), "ascii")
}

func boundExprs(pass *analysis.Pass, f *ast.File) map[types.Object]ast.Expr {
	bound := map[types.Object]ast.Expr{}
	for n := range ast.Preorder(f) {
		astx.RecordLocalBindings(pass, n, bound)
	}
	return bound
}

func qualifiedCallee(pass *analysis.Pass, fun ast.Expr) string {
	switch f := fun.(type) {
	case *ast.SelectorExpr:
		if id, ok := f.X.(*ast.Ident); ok {
			if pkg, ok := pass.TypesInfo.Uses[id].(*types.PkgName); ok {
				return pkg.Imported().Name() + "." + f.Sel.Name
			}
		}
	}
	return ""
}
