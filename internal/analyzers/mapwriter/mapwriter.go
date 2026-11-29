// Package mapwriter reports output whose order follows a Go map's iteration: a
// write to a strings.Builder, bytes.Buffer, io.Writer or fmt.Fprint* sink inside
// a map range, a slice appended in map order that reaches strings.Join or a
// write loop unsorted, and an error built from the entry of a range over decoded
// wire input or a map literal. Range slices.Sorted(maps.Keys(m)) instead.
package mapwriter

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
	Name: "mapwriter",
	Doc:  "forbids ranging over a map while writing to a Builder/Buffer/Writer (nondeterministic SSR output); iterate slices.Sorted(maps.Keys(m)) instead",
	Run:  run,
}

var writeMethods = map[string]bool{
	"WriteString": true, "WriteByte": true, "WriteRune": true, "Write": true,
}

var writeFuncs = map[string]bool{
	"fmt.Fprintf": true, "fmt.Fprintln": true, "fmt.Fprint": true,
}

func run(pass *analysis.Pass) (any, error) {
	for _, f := range pass.Files {
		if pathflow.IsTestFile(pass, f) {
			continue
		}
		guarded := singleEntryGuards(pass, f)
		bound := boundExprs(pass, f)
		ast.Inspect(f, func(n ast.Node) bool {
			rng, ok := n.(*ast.RangeStmt)
			if !ok {
				return true
			}
			if !rangesInMapOrder(pass, rng.X, bound, 0) {
				return true
			}
			if singleEntryRange(pass, rng, guarded) {
				return true
			}
			ast.Inspect(rng.Body, func(inner ast.Node) bool {
				call, ok := inner.(*ast.CallExpr)
				if !ok {
					return true
				}
				if isOutputSink(pass, call.Fun, bound) {
					pass.Reportf(call.Pos(),
						"writing to output while ranging a map: iteration order is random per render; iterate slices.Sorted(maps.Keys(m)) instead")
				}
				return true
			})
			return true
		})
		for _, d := range f.Decls {
			if fn, ok := d.(*ast.FuncDecl); ok && fn.Body != nil {
				checkJoined(pass, fn.Body, bound, guarded)
			}
		}
		checkReturned(pass, f, bound, guarded)
	}
	return nil, nil
}

func checkJoined(pass *analysis.Pass, body *ast.BlockStmt, bound map[types.Object]ast.Expr, guarded []guardRange) {
	ast.Inspect(body, func(n ast.Node) bool {
		rng, ok := n.(*ast.RangeStmt)
		if !ok || !rangesInMapOrder(pass, rng.X, bound, 0) {
			return true
		}
		if singleEntryRange(pass, rng, guarded) {
			return true
		}
		reported := map[types.Object]bool{}
		ast.Inspect(rng.Body, func(inner ast.Node) bool {
			obj, at := appendedLocal(pass, inner)
			if obj == nil || reported[obj] || sortsSlice(pass, body, obj) || !reachesOutput(pass, body, obj, rng.End(), bound) {
				return true
			}
			reported[obj] = true
			pass.Reportf(at,
				"%s collects a map range in iteration order and is joined or written unsorted: the output order is random per render; sort it first (slices.Sort) or range slices.Sorted(maps.Keys(m))",
				obj.Name())
			return true
		})
		return true
	})
}

func appendedLocal(pass *analysis.Pass, n ast.Node) (types.Object, token.Pos) {
	as, ok := n.(*ast.AssignStmt)
	if !ok || len(as.Lhs) != 1 || len(as.Rhs) != 1 {
		return nil, token.NoPos
	}
	call, ok := as.Rhs[0].(*ast.CallExpr)
	if !ok {
		return nil, token.NoPos
	}
	if fn, ok := call.Fun.(*ast.Ident); !ok || fn.Name != "append" {
		return nil, token.NoPos
	}
	if _, isBuiltin := pass.TypesInfo.Uses[call.Fun.(*ast.Ident)].(*types.Builtin); !isBuiltin {
		return nil, token.NoPos
	}
	id, ok := as.Lhs[0].(*ast.Ident)
	if !ok {
		return nil, token.NoPos
	}
	obj, ok := pass.TypesInfo.ObjectOf(id).(*types.Var)
	if !ok || obj.Parent() == nil || obj.Parent() == pass.Pkg.Scope() {
		return nil, token.NoPos
	}
	return obj, as.Pos()
}

func mentions(pass *analysis.Pass, n ast.Node, obj types.Object) bool {
	hit := false
	ast.Inspect(n, func(x ast.Node) bool {
		if id, ok := x.(*ast.Ident); ok && pass.TypesInfo.ObjectOf(id) == obj {
			hit = true
		}
		return !hit
	})
	return hit
}

func sortsSlice(pass *analysis.Pass, body *ast.BlockStmt, obj types.Object) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || found {
			return !found
		}
		q := astx.QualifiedCallee(pass, call.Fun)
		if !strings.HasPrefix(q, "sort.") && !strings.HasPrefix(q, "slices.Sort") {
			return true
		}
		for _, a := range call.Args {
			if mentions(pass, a, obj) {
				found = true
			}
		}
		return !found
	})
	return found
}

func reachesOutput(pass *analysis.Pass, body *ast.BlockStmt, obj types.Object, pos token.Pos, bound map[types.Object]ast.Expr) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		if found || n == nil || n.End() <= pos {
			return !found
		}
		switch x := n.(type) {
		case *ast.CallExpr:
			if astx.QualifiedCallee(pass, x.Fun) == "strings.Join" && len(x.Args) > 0 && mentions(pass, x.Args[0], obj) {
				found = true
			}
		case *ast.RangeStmt:
			if x.Pos() > pos && mentions(pass, x.X, obj) {
				ast.Inspect(x.Body, func(y ast.Node) bool {
					if c, ok := y.(*ast.CallExpr); ok && isOutputSink(pass, c.Fun, bound) {
						found = true
					}
					return !found
				})
			}
		}
		return !found
	})
	return found
}

func rangesInMapOrder(pass *analysis.Pass, x ast.Expr, bound map[types.Object]ast.Expr, depth int) bool {
	if depth > 8 {
		return false
	}
	if tv, ok := pass.TypesInfo.Types[x]; ok {
		if _, isMap := tv.Type.Underlying().(*types.Map); isMap {
			return true
		}
	}
	switch e := x.(type) {
	case *ast.ParenExpr:
		return rangesInMapOrder(pass, e.X, bound, depth+1)
	case *ast.Ident:
		if src, ok := bound[pass.TypesInfo.ObjectOf(e)]; ok {
			return rangesInMapOrder(pass, src, bound, depth+1)
		}
		return false
	case *ast.CallExpr:
		switch astx.QualifiedCallee(pass, e.Fun) {
		case "maps.Keys", "maps.Values", "maps.All":
			return true
		case "slices.Collect", "slices.Values", "slices.All":
			if len(e.Args) == 1 {
				return rangesInMapOrder(pass, e.Args[0], bound, depth+1)
			}
		}
	}
	return false
}

func isOutputSink(pass *analysis.Pass, fun ast.Expr, bound map[types.Object]ast.Expr) bool {
	switch f := fun.(type) {
	case *ast.ParenExpr:
		return isOutputSink(pass, f.X, bound)
	case *ast.SelectorExpr:
		if writeMethods[f.Sel.Name] && isWriterish(pass, f.X) {
			return true
		}
		return writeFuncs[astx.PkgFuncName(pass, f)]
	case *ast.Ident:
		switch obj := pass.TypesInfo.Uses[f].(type) {
		case *types.Func:
			if obj.Pkg() != nil && writeFuncs[obj.Pkg().Name()+"."+obj.Name()] {
				return true
			}
		case *types.Var:
			if src, ok := bound[obj]; ok {
				return isOutputSink(pass, src, bound)
			}
		}
	}
	return false
}

func boundExprs(pass *analysis.Pass, f *ast.File) map[types.Object]ast.Expr {
	out := map[types.Object]ast.Expr{}
	bind := func(lhs ast.Expr, rhs ast.Expr) {
		id, ok := lhs.(*ast.Ident)
		if !ok {
			return
		}
		if obj := pass.TypesInfo.ObjectOf(id); obj != nil {
			out[obj] = rhs
		}
	}
	ast.Inspect(f, func(n ast.Node) bool {
		switch st := n.(type) {
		case *ast.AssignStmt:
			if len(st.Lhs) == len(st.Rhs) {
				for i := range st.Lhs {
					bind(st.Lhs[i], st.Rhs[i])
				}
			}
		case *ast.ValueSpec:
			if len(st.Names) == len(st.Values) {
				for i := range st.Names {
					bind(st.Names[i], st.Values[i])
				}
			}
		}
		return true
	})
	return out
}

type guardRange struct {
	from, to token.Pos
	obj      types.Object
	expr     string
}

func singleEntryRange(pass *analysis.Pass, rng *ast.RangeStmt, guarded []guardRange) bool {
	for _, g := range guarded {
		if rng.Pos() >= g.from && rng.Pos() <= g.to && g.matches(pass, rng.X) {
			return true
		}
	}
	return false
}

func (g guardRange) matches(pass *analysis.Pass, x ast.Expr) bool {
	if g.obj != nil {
		id, ok := x.(*ast.Ident)
		return ok && pass.TypesInfo.ObjectOf(id) == g.obj
	}
	return types.ExprString(x) == g.expr
}

func singleEntryGuards(pass *analysis.Pass, f *ast.File) []guardRange {
	var out []guardRange
	ast.Inspect(f, func(n ast.Node) bool {
		ifStmt, ok := n.(*ast.IfStmt)
		if !ok {
			return true
		}
		bin, ok := ifStmt.Cond.(*ast.BinaryExpr)
		if !ok || bin.Op != token.EQL {
			return true
		}
		lenCall, lit := bin.X, bin.Y
		if _, ok := lit.(*ast.BasicLit); !ok {
			lenCall, lit = bin.Y, bin.X
		}
		basic, ok := lit.(*ast.BasicLit)
		if !ok || basic.Value != "1" {
			return true
		}
		call, ok := lenCall.(*ast.CallExpr)
		if !ok || len(call.Args) != 1 {
			return true
		}
		if fn, ok := call.Fun.(*ast.Ident); !ok || fn.Name != "len" {
			return true
		}
		g := guardRange{
			from: ifStmt.Body.Pos(),
			to:   ifStmt.Body.End(),
			expr: types.ExprString(call.Args[0]),
		}
		if id, ok := call.Args[0].(*ast.Ident); ok {
			g.obj = pass.TypesInfo.ObjectOf(id)
		}
		out = append(out, g)
		return true
	})
	return out
}

func isWriterish(pass *analysis.Pass, recv ast.Expr) bool {
	tv, ok := pass.TypesInfo.Types[recv]
	if !ok {
		return false
	}
	t := tv.Type
	for {
		ptr, ok := t.(*types.Pointer)
		if !ok {
			break
		}
		t = ptr.Elem()
	}
	name := t.String()
	return strings.HasSuffix(name, "strings.Builder") ||
		strings.HasSuffix(name, "bytes.Buffer") ||
		implementsWriter(t) || implementsWriter(types.NewPointer(t)) ||
		hasStringWriter(t) || hasStringWriter(types.NewPointer(t))
}

func hasStringWriter(t types.Type) bool {
	obj, _, _ := types.LookupFieldOrMethod(t, true, nil, "WriteString")
	fn, ok := obj.(*types.Func)
	if !ok {
		return false
	}
	sig, ok := fn.Type().(*types.Signature)
	if !ok || sig.Params().Len() < 1 {
		return false
	}
	basic, ok := sig.Params().At(0).Type().Underlying().(*types.Basic)
	return ok && basic.Kind() == types.String
}

var writerIface = func() *types.Interface {
	sig := types.NewSignatureType(nil, nil, nil,
		types.NewTuple(types.NewVar(0, nil, "p", types.NewSlice(types.Typ[types.Byte]))),
		types.NewTuple(
			types.NewVar(0, nil, "n", types.Typ[types.Int]),
			types.NewVar(0, nil, "err", types.Universe.Lookup("error").Type()),
		), false)
	m := types.NewFunc(0, nil, "Write", sig)
	return types.NewInterfaceType([]*types.Func{m}, nil).Complete()
}()

func implementsWriter(t types.Type) bool {
	return types.Implements(t, writerIface)
}

func checkReturned(pass *analysis.Pass, f *ast.File, bound map[types.Object]ast.Expr, guarded []guardRange) {
	ast.Inspect(f, func(n ast.Node) bool {
		rng, ok := n.(*ast.RangeStmt)
		if !ok || !rangesInMapOrder(pass, rng.X, bound, 0) || !wireShaped(pass, rng.X, bound, 0) && !mapLiteral(rng.X, bound, pass, f, rng.Pos()) {
			return true
		}
		if singleEntryRange(pass, rng, guarded) {
			return true
		}
		tainted := entryLocals(pass, rng)
		if len(tainted) == 0 {
			return true
		}
		ast.Inspect(rng.Body, func(inner ast.Node) bool {
			switch x := inner.(type) {
			case *ast.FuncLit:
				return false
			case *ast.ReturnStmt:
				for _, res := range x.Results {
					if builtErrorFrom(pass, res, tainted) {
						pass.Reportf(res.Pos(),
							"returning an error built from a map range's entry: it names whichever entry the iteration reached first, so one input answers different text per call; range slices.Sorted(maps.Keys(m)) instead")
						break
					}
				}
			}
			return true
		})
		return true
	})
}

func entryLocals(pass *analysis.Pass, rng *ast.RangeStmt) map[types.Object]bool {
	out := map[types.Object]bool{}
	for _, e := range []ast.Expr{rng.Key, rng.Value} {
		if id, ok := e.(*ast.Ident); ok && id.Name != "_" {
			if obj := pass.TypesInfo.ObjectOf(id); obj != nil {
				out[obj] = true
			}
		}
	}
	if len(out) == 0 {
		return out
	}
	mentionsAny := func(e ast.Expr) bool {
		hit := false
		ast.Inspect(e, func(x ast.Node) bool {
			if id, ok := x.(*ast.Ident); ok && out[pass.TypesInfo.ObjectOf(id)] {
				hit = true
			}
			return !hit
		})
		return hit
	}
	for changed := true; changed; {
		changed = false
		ast.Inspect(rng.Body, func(n ast.Node) bool {
			as, ok := n.(*ast.AssignStmt)
			if !ok {
				return true
			}
			for i, lhs := range as.Lhs {
				id, ok := lhs.(*ast.Ident)
				if !ok || id.Name == "_" {
					continue
				}
				obj := pass.TypesInfo.ObjectOf(id)
				if obj == nil || out[obj] {
					continue
				}
				var rhs ast.Expr
				if len(as.Rhs) == len(as.Lhs) {
					rhs = as.Rhs[i]
				} else if len(as.Rhs) == 1 {
					rhs = as.Rhs[0]
				}
				if rhs != nil && !isErrorType(obj.Type()) && mentionsAny(rhs) {
					out[obj] = true
					changed = true
				}
			}
			return true
		})
	}
	return out
}

func builtErrorFrom(pass *analysis.Pass, e ast.Expr, tainted map[types.Object]bool) bool {
	e = ast.Unparen(e)
	if u, ok := e.(*ast.UnaryExpr); ok && u.Op == token.AND {
		e = ast.Unparen(u.X)
	}
	var operands []ast.Expr
	switch x := e.(type) {
	case *ast.CallExpr:
		operands = x.Args
	case *ast.CompositeLit:
		operands = x.Elts
	default:
		return false
	}
	if t := pass.TypesInfo.TypeOf(ast.Unparen(e)); t == nil || !isErrorType(t) && !isErrorType(types.NewPointer(t)) {
		return false
	}
	for _, op := range operands {
		hit := false
		ast.Inspect(op, func(x ast.Node) bool {
			if id, ok := x.(*ast.Ident); ok && tainted[pass.TypesInfo.ObjectOf(id)] {
				hit = true
			}
			return !hit
		})
		if hit {
			return true
		}
	}
	return false
}

var errorIface = types.Universe.Lookup("error").Type().Underlying().(*types.Interface)

func isErrorType(t types.Type) bool {
	return types.Implements(t, errorIface)
}

func wireShaped(pass *analysis.Pass, x ast.Expr, bound map[types.Object]ast.Expr, depth int) bool {
	if depth > 8 {
		return false
	}
	x = ast.Unparen(x)
	if tv, ok := pass.TypesInfo.Types[x]; ok {
		if m, isMap := tv.Type.Underlying().(*types.Map); isMap {
			return wireValue(m.Elem())
		}
	}
	switch e := x.(type) {
	case *ast.Ident:
		if src, ok := bound[pass.TypesInfo.ObjectOf(e)]; ok {
			return wireShaped(pass, src, bound, depth+1)
		}
	case *ast.CallExpr:
		if len(e.Args) == 1 {
			return wireShaped(pass, e.Args[0], bound, depth+1)
		}
	}
	return false
}

func mapLiteral(x ast.Expr, bound map[types.Object]ast.Expr, pass *analysis.Pass, file *ast.File, at token.Pos) bool {
	literal := resolveMapLiteral(x, bound, pass)
	if literal == nil || len(literal.Elts) == 0 {
		return false
	}
	if len(literal.Elts) > 1 {
		return true
	}
	entry, ok := literal.Elts[0].(*ast.KeyValueExpr)
	if !ok {
		return true
	}
	key := pass.TypesInfo.Types[entry.Key].Value
	changed := false
	ast.Inspect(file, func(node ast.Node) bool {
		if node == nil || changed || node.Pos() >= at {
			return false
		}
		if node.End() <= literal.Pos() {
			return false
		}
		switch operation := node.(type) {
		case *ast.AssignStmt:
			for _, left := range operation.Lhs {
				indexed, ok := ast.Unparen(left).(*ast.IndexExpr)
				if !ok || resolveMapLiteral(indexed.X, bound, pass) != literal {
					continue
				}
				assignedKey := pass.TypesInfo.Types[indexed.Index].Value
				if key == nil || assignedKey == nil || key.ExactString() != assignedKey.ExactString() {
					changed = true
				}
			}
		case *ast.CallExpr:
			if identifier, ok := ast.Unparen(operation.Fun).(*ast.Ident); ok {
				if _, builtin := pass.TypesInfo.ObjectOf(identifier).(*types.Builtin); builtin {
					switch identifier.Name {
					case "len", "delete", "clear":
						return true
					}
				}
			}
			for _, argument := range operation.Args {
				if resolveMapLiteral(argument, bound, pass) == literal {
					changed = true
				}
			}
		}
		return !changed
	})
	return changed
}

func resolveMapLiteral(x ast.Expr, bound map[types.Object]ast.Expr, pass *analysis.Pass) *ast.CompositeLit {
	x = ast.Unparen(x)
	seen := map[types.Object]bool{}
	for {
		identifier, ok := x.(*ast.Ident)
		if !ok {
			break
		}
		object := pass.TypesInfo.ObjectOf(identifier)
		if seen[object] {
			return nil
		}
		seen[object] = true
		src, found := bound[object]
		if !found {
			return nil
		}
		x = ast.Unparen(src)
	}
	lit, ok := x.(*ast.CompositeLit)
	if !ok {
		return nil
	}
	if _, isMap := pass.TypesInfo.TypeOf(lit).Underlying().(*types.Map); isMap {
		return lit
	}
	return nil
}

func wireValue(t types.Type) bool {
	if a, ok := t.(*types.Alias); ok && a.Obj().Pkg() != nil && a.Obj().Pkg().Path() == "encoding/json" && a.Obj().Name() == "RawMessage" {
		return true
	}
	t = types.Unalias(t)
	if astx.IsNamed(t, "encoding/json", "RawMessage") || astx.IsNamed(t, "encoding/json/jsontext", "Value") {
		return true
	}
	switch u := t.Underlying().(type) {
	case *types.Interface:
		return u.Empty()
	case *types.Slice:
		if b, ok := u.Elem().Underlying().(*types.Basic); ok && b.Kind() == types.String {
			return true
		}
		return astx.IsNamed(astx.Deref(u.Elem()), "mime/multipart", "FileHeader")
	}
	return false
}
