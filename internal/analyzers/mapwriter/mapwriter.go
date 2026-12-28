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

	"golang.org/x/tools/go/analysis"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/astx"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/localflow"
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
	for _, f := range astx.ProdFiles(pass) {
		guarded := singleEntryGuards(pass, f)
		bound := localflow.LastBindings(pass, f, false)
		checkDirectWrites(pass, f, bound, guarded)
		for _, d := range f.Decls {
			if fn, ok := d.(*ast.FuncDecl); ok && fn.Body != nil {
				checkJoined(pass, fn.Body, bound, guarded)
			}
		}
		checkReturned(pass, f, bound, guarded)
	}
	return nil, nil
}

func checkDirectWrites(pass *analysis.Pass, f *ast.File, bound map[types.Object]ast.Expr, guarded []guardRange) {
	ast.Inspect(f, func(n ast.Node) bool {
		rng, ok := n.(*ast.RangeStmt)
		if !ok || !rangesInMapOrder(pass, rng.X, bound, 0) || singleEntryRange(pass, rng, guarded) {
			return true
		}
		reportSinkWrites(pass, rng.Body, bound)
		return true
	})
}

func reportSinkWrites(pass *analysis.Pass, body *ast.BlockStmt, bound map[types.Object]ast.Expr) {
	ast.Inspect(body, func(inner ast.Node) bool {
		if call, ok := inner.(*ast.CallExpr); ok && isOutputSink(pass, call.Fun, bound) {
			pass.Reportf(call.Pos(),
				"writing to output while ranging a map: iteration order is random per render; iterate slices.Sorted(maps.Keys(m)) instead")
		}
		return true
	})
}

func checkJoined(pass *analysis.Pass, body *ast.BlockStmt, bound map[types.Object]ast.Expr, guarded []guardRange) {
	ast.Inspect(body, func(n ast.Node) bool {
		rng, ok := n.(*ast.RangeStmt)
		if !ok || !rangesInMapOrder(pass, rng.X, bound, 0) || singleEntryRange(pass, rng, guarded) {
			return true
		}
		checkRangeAppends(pass, body, rng, bound)
		return true
	})
}

func checkRangeAppends(pass *analysis.Pass, body *ast.BlockStmt, rng *ast.RangeStmt, bound map[types.Object]ast.Expr) {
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
}

func appendedLocal(pass *analysis.Pass, n ast.Node) (types.Object, token.Pos) {
	as, ok := n.(*ast.AssignStmt)
	if !ok || len(as.Lhs) != 1 || len(as.Rhs) != 1 || !astx.IsBuiltin(pass, as.Rhs[0], "append") {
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
			if astx.MentionsObj(pass, a, obj) {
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
		found = nodeOutputsSlice(pass, n, obj, pos, bound)
		return !found
	})
	return found
}

func nodeOutputsSlice(pass *analysis.Pass, n ast.Node, obj types.Object, pos token.Pos, bound map[types.Object]ast.Expr) bool {
	switch x := n.(type) {
	case *ast.CallExpr:
		return astx.QualifiedCallee(pass, x.Fun) == "strings.Join" && len(x.Args) > 0 && astx.MentionsObj(pass, x.Args[0], obj)
	case *ast.RangeStmt:
		return x.Pos() > pos && astx.MentionsObj(pass, x.X, obj) && bodyHasOutputSink(pass, x.Body, bound)
	}
	return false
}

func bodyHasOutputSink(pass *analysis.Pass, body *ast.BlockStmt, bound map[types.Object]ast.Expr) bool {
	found := false
	ast.Inspect(body, func(y ast.Node) bool {
		if c, ok := y.(*ast.CallExpr); ok && isOutputSink(pass, c.Fun, bound) {
			found = true
		}
		return !found
	})
	return found
}

func rangesInMapOrder(pass *analysis.Pass, x ast.Expr, bound map[types.Object]ast.Expr, depth int) bool {
	if depth > 8 {
		return false
	}
	if _, isMap := astx.MapUnderlying(pass, x); isMap {
		return true
	}
	switch e := ast.Unparen(x).(type) {
	case *ast.Ident:
		src, ok := bound[pass.TypesInfo.ObjectOf(e)]
		return ok && rangesInMapOrder(pass, src, bound, depth+1)
	case *ast.CallExpr:
		return mapIterCall(pass, e, bound, depth)
	}
	return false
}

func mapIterCall(pass *analysis.Pass, call *ast.CallExpr, bound map[types.Object]ast.Expr, depth int) bool {
	switch astx.QualifiedCallee(pass, call.Fun) {
	case "maps.Keys", "maps.Values", "maps.All":
		return true
	case "slices.Collect", "slices.Values", "slices.All":
		return len(call.Args) == 1 && rangesInMapOrder(pass, call.Args[0], bound, depth+1)
	}
	return false
}

func isOutputSink(pass *analysis.Pass, fun ast.Expr, bound map[types.Object]ast.Expr) bool {
	switch f := ast.Unparen(fun).(type) {
	case *ast.SelectorExpr:
		return (writeMethods[f.Sel.Name] && isWriterish(pass, f.X)) || writeFuncs[astx.PkgFuncName(pass, f)]
	case *ast.Ident:
		return identOutputSink(pass, f, bound)
	}
	return false
}

func identOutputSink(pass *analysis.Pass, f *ast.Ident, bound map[types.Object]ast.Expr) bool {
	switch obj := pass.TypesInfo.Uses[f].(type) {
	case *types.Func:
		return obj.Pkg() != nil && writeFuncs[obj.Pkg().Name()+"."+obj.Name()]
	case *types.Var:
		src, ok := bound[obj]
		return ok && isOutputSink(pass, src, bound)
	}
	return false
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
		if iff, ok := n.(*ast.IfStmt); ok {
			if g, ok := lenOneGuard(pass, iff); ok {
				out = append(out, g)
			}
		}
		return true
	})
	return out
}

func lenOneGuard(pass *analysis.Pass, iff *ast.IfStmt) (guardRange, bool) {
	bin, ok := iff.Cond.(*ast.BinaryExpr)
	if !ok || bin.Op != token.EQL {
		return guardRange{}, false
	}
	lenCall, lit := bin.X, bin.Y
	if _, ok := lit.(*ast.BasicLit); !ok {
		lenCall, lit = bin.Y, bin.X
	}
	basic, ok := lit.(*ast.BasicLit)
	if !ok || basic.Value != "1" {
		return guardRange{}, false
	}
	call, ok := lenCall.(*ast.CallExpr)
	if !ok || len(call.Args) != 1 || !astx.IsBuiltin(pass, call, "len") {
		return guardRange{}, false
	}
	g := guardRange{from: iff.Body.Pos(), to: iff.Body.End(), expr: types.ExprString(call.Args[0])}
	if id, ok := call.Args[0].(*ast.Ident); ok {
		g.obj = pass.TypesInfo.ObjectOf(id)
	}
	return g, true
}

func isWriterish(pass *analysis.Pass, recv ast.Expr) bool {
	tv, ok := pass.TypesInfo.Types[recv]
	if !ok {
		return false // a package name: pkg.Write is no method
	}
	t := astx.DerefAll(tv.Type)
	name := t.String()
	return strings.HasSuffix(name, "strings.Builder") ||
		strings.HasSuffix(name, "bytes.Buffer") ||
		types.Implements(t, writerIface) || types.Implements(types.NewPointer(t), writerIface) ||
		hasStringWriter(t) || hasStringWriter(types.NewPointer(t))
}

func hasStringWriter(t types.Type) bool {
	obj, _, _ := types.LookupFieldOrMethod(t, true, nil, "WriteString")
	fn, ok := obj.(*types.Func)
	if !ok {
		return false
	}
	sig := fn.Signature()
	return sig.Params().Len() >= 1 && astx.IsString(sig.Params().At(0).Type())
}

var writerIface = func() *types.Interface {
	sig := types.NewSignatureType(nil, nil, nil,
		types.NewTuple(types.NewVar(0, nil, "p", types.NewSlice(types.Typ[types.Byte]))),
		types.NewTuple(
			types.NewVar(0, nil, "n", types.Typ[types.Int]),
			types.NewVar(0, nil, "err", types.Universe.Lookup("error").Type()),
		), false)
	return types.NewInterfaceType([]*types.Func{types.NewFunc(0, nil, "Write", sig)}, nil).Complete()
}()

func checkReturned(pass *analysis.Pass, f *ast.File, bound map[types.Object]ast.Expr, guarded []guardRange) {
	ast.Inspect(f, func(n ast.Node) bool {
		rng, ok := n.(*ast.RangeStmt)
		if !ok || !rangesInMapOrder(pass, rng.X, bound, 0) || singleEntryRange(pass, rng, guarded) {
			return true
		}
		if !wireShaped(pass, rng.X, bound, 0) && !mapLiteral(rng.X, bound, pass, f, rng.Pos()) {
			return true
		}
		reportReturnedEntries(pass, rng)
		return true
	})
}

func reportReturnedEntries(pass *analysis.Pass, rng *ast.RangeStmt) {
	tainted := entryLocals(pass, rng)
	if len(tainted) == 0 {
		return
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
}

func entryLocals(pass *analysis.Pass, rng *ast.RangeStmt) map[types.Object]bool {
	seeds := map[types.Object]bool{}
	for _, e := range []ast.Expr{rng.Key, rng.Value} {
		if id, ok := e.(*ast.Ident); ok && id.Name != "_" {
			if obj := pass.TypesInfo.ObjectOf(id); obj != nil {
				seeds[obj] = true
			}
		}
	}
	if len(seeds) == 0 {
		return seeds
	}
	return localflow.TaintFixpoint(pass, rng.Body, seeds, func(obj types.Object, rhs ast.Expr, tainted map[types.Object]bool) bool {
		return !astx.IsErrorType(obj.Type()) && astx.MentionsAny(pass, rhs, tainted)
	})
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
	t := pass.TypesInfo.TypeOf(e)
	if t == nil || (!astx.IsErrorType(t) && !astx.IsErrorType(types.NewPointer(t))) {
		return false
	}
	for _, op := range operands {
		if astx.MentionsAny(pass, op, tainted) {
			return true
		}
	}
	return false
}

func wireShaped(pass *analysis.Pass, x ast.Expr, bound map[types.Object]ast.Expr, depth int) bool {
	if depth > 8 {
		return false
	}
	x = ast.Unparen(x)
	if m, isMap := astx.MapUnderlying(pass, x); isMap {
		return wireValue(m.Elem())
	}
	switch e := x.(type) {
	case *ast.Ident:
		src, ok := bound[pass.TypesInfo.ObjectOf(e)]
		return ok && wireShaped(pass, src, bound, depth+1)
	case *ast.CallExpr:
		return len(e.Args) == 1 && wireShaped(pass, e.Args[0], bound, depth+1)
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
	return mapLiteralMutated(pass, file, literal, pass.TypesInfo.Types[entry.Key].Value, bound, at)
}

func mapLiteralMutated(pass *analysis.Pass, file *ast.File, literal *ast.CompositeLit, key any, bound map[types.Object]ast.Expr, at token.Pos) bool {
	changed := false
	ast.Inspect(file, func(node ast.Node) bool {
		if node == nil || changed || node.Pos() >= at || node.End() <= literal.Pos() {
			return false
		}
		switch op := node.(type) {
		case *ast.AssignStmt:
			changed = assignMutatesMapLit(pass, op, literal, key, bound)
		case *ast.CallExpr:
			changed = callMutatesMapLit(pass, op, literal, bound)
		}
		return !changed
	})
	return changed
}

func assignMutatesMapLit(pass *analysis.Pass, op *ast.AssignStmt, literal *ast.CompositeLit, key any, bound map[types.Object]ast.Expr) bool {
	keyVal, _ := key.(interface{ ExactString() string })
	for _, left := range op.Lhs {
		indexed, ok := ast.Unparen(left).(*ast.IndexExpr)
		if !ok || resolveMapLiteral(indexed.X, bound, pass) != literal {
			continue
		}
		assignedKey := pass.TypesInfo.Types[indexed.Index].Value
		if keyVal == nil || assignedKey == nil || keyVal.ExactString() != assignedKey.ExactString() {
			return true
		}
	}
	return false
}

func callMutatesMapLit(pass *analysis.Pass, op *ast.CallExpr, literal *ast.CompositeLit, bound map[types.Object]ast.Expr) bool {
	if astx.IsBuiltin(pass, op, "len") || astx.IsBuiltin(pass, op, "delete") || astx.IsBuiltin(pass, op, "clear") {
		return false
	}
	for _, arg := range op.Args {
		if resolveMapLiteral(arg, bound, pass) == literal {
			return true
		}
	}
	return false
}

func resolveMapLiteral(x ast.Expr, bound map[types.Object]ast.Expr, pass *analysis.Pass) *ast.CompositeLit {
	x = ast.Unparen(x)
	seen := map[types.Object]bool{}
	for {
		id, ok := x.(*ast.Ident)
		if !ok {
			break
		}
		obj := pass.TypesInfo.ObjectOf(id)
		if seen[obj] {
			return nil
		}
		seen[obj] = true
		src, found := bound[obj]
		if !found {
			return nil
		}
		x = ast.Unparen(src)
	}
	lit, ok := x.(*ast.CompositeLit)
	if !ok {
		return nil
	}
	if _, isMap := astx.MapUnderlying(pass, lit); isMap {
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
	if astx.IsEmptyInterface(t) {
		return true
	}
	if sl, ok := t.Underlying().(*types.Slice); ok {
		return astx.IsString(sl.Elem()) || astx.IsNamed(astx.Deref(sl.Elem()), "mime/multipart", "FileHeader")
	}
	return false
}
