// Package floatnum reports JSON decoded into a value holding an empty
// interface without UseNumber: every number becomes a float64, so an
// integer past 2^53 comes back changed. Decode with jsonexact.Unmarshal,
// call UseNumber on the Decoder, or pass handler.UseNumber(); a decode
// whose numbers are never read carries //gofastr:allow(floatnum) with
// its reason.
package floatnum

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"maps"
	"slices"

	"golang.org/x/tools/go/analysis"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/allow"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/pathflow"
)

var Analyzer = &analysis.Analyzer{
	Name:      "floatnum",
	Doc:       "forbids decoding JSON into an interface-holding value without UseNumber; integers past 2^53 lose digits as float64",
	Run:       run,
	FactTypes: []analysis.Fact{(*lossyParams)(nil)},
}

const handlerPkg = "github.com/DonaldMurillo/gofastr/core/handler"

const advice = "decode with jsonexact.Unmarshal (or a json.Decoder that calls UseNumber, then jsonexact.Settle) or pass handler.UseNumber()"

type lossyParams struct{ Index []int }

func (*lossyParams) AFact() {}

func (f *lossyParams) String() string { return fmt.Sprintf("lossyParams%v", f.Index) }

func run(pass *analysis.Pass) (any, error) {
	var fns []*ast.FuncDecl
	for _, f := range pass.Files {
		if pathflow.IsTestFile(pass, f) {
			continue
		}
		for _, d := range f.Decls {
			if fn, ok := d.(*ast.FuncDecl); ok && fn.Body != nil {
				fns = append(fns, fn)
			}
		}
	}
	allowed := allow.Allowed(pass, "floatnum")
	local := passthroughs(pass, fns, allowed)
	for _, obj := range slices.SortedFunc(maps.Keys(local), func(a, b *types.Func) int { return int(a.Pos() - b.Pos()) }) {
		pass.ExportObjectFact(obj, &lossyParams{Index: local[obj]})
	}
	for _, fn := range fns {
		checkBody(pass, fn.Body, local)
	}
	return nil, nil
}

func passthroughs(pass *analysis.Pass, fns []*ast.FuncDecl, allowed func(token.Pos) bool) map[*types.Func][]int {
	local := map[*types.Func][]int{}
	add := func(fn *types.Func, i int) bool {
		if slices.Contains(local[fn], i) {
			return false
		}
		local[fn] = append(local[fn], i)
		slices.Sort(local[fn])
		return true
	}
	for changed := true; changed; {
		changed = false
		for _, fn := range fns {
			obj, ok := pass.TypesInfo.Defs[fn.Name].(*types.Func)
			if !ok {
				continue
			}
			params := interfaceParams(pass, obj)
			if len(params) == 0 {
				continue
			}
			useNumber := useNumberDecoders(pass, fn.Body)
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok || allowed(call.Pos()) {
					return true
				}
				if target, ok := decodeTarget(pass, call, useNumber); ok {
					if i, ok := paramIndex(pass, params, target); ok && add(obj, i) {
						changed = true
					}
					return true
				}
				for _, j := range lossyIndexes(pass, call, local) {
					if i, ok := paramIndex(pass, params, call.Args[j]); ok && add(obj, i) {
						changed = true
					}
				}
				return true
			})
		}
	}
	return local
}

func interfaceParams(pass *analysis.Pass, fn *types.Func) map[types.Object]int {
	sig := fn.Type().(*types.Signature)
	out := map[types.Object]int{}
	for i := range sig.Params().Len() {
		if v := sig.Params().At(i); types.IsInterface(v.Type()) {
			out[v] = i
		}
	}
	return out
}

func paramIndex(pass *analysis.Pass, params map[types.Object]int, e ast.Expr) (int, bool) {
	id, ok := ast.Unparen(e).(*ast.Ident)
	if !ok {
		return 0, false
	}
	i, ok := params[pass.TypesInfo.ObjectOf(id)]
	return i, ok
}

func lossyIndexes(pass *analysis.Pass, call *ast.CallExpr, local map[*types.Func][]int) []int {
	var id *ast.Ident
	switch f := ast.Unparen(call.Fun).(type) {
	case *ast.Ident:
		id = f
	case *ast.SelectorExpr:
		id = f.Sel
	case *ast.IndexExpr:
		id, _ = f.X.(*ast.Ident)
	}
	if id == nil {
		return nil
	}
	fn, ok := pass.TypesInfo.Uses[id].(*types.Func)
	if !ok {
		return nil
	}
	fn = fn.Origin()
	idx, ok := local[fn]
	if !ok {
		var fact lossyParams
		if fn.Pkg() == pass.Pkg || !pass.ImportObjectFact(fn, &fact) {
			return nil
		}
		idx = fact.Index
	}
	return slices.DeleteFunc(slices.Clone(idx), func(i int) bool { return i >= len(call.Args) })
}

func checkBody(pass *analysis.Pass, body *ast.BlockStmt, local map[*types.Func][]int) {
	useNumber := useNumberDecoders(pass, body)
	ast.Inspect(body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		if target, ok := decodeTarget(pass, call, useNumber); ok {
			if t, ok := interfaceHolding(pass, target); ok {
				pass.Reportf(call.Pos(), "JSON decoded into %s without UseNumber: an integer past 2^53 comes back as a rounded float64; %s",
					types.TypeString(t, types.RelativeTo(pass.Pkg)), advice)
			}
			return true
		}
		for _, j := range lossyIndexes(pass, call, local) {
			if t, ok := interfaceHolding(pass, call.Args[j]); ok {
				pass.Reportf(call.Pos(), "JSON decoded into %s through %s, which decodes without UseNumber: an integer past 2^53 comes back as a rounded float64; in that function, %s",
					types.TypeString(t, types.RelativeTo(pass.Pkg)), types.ExprString(call.Fun), advice)
			}
		}
		return true
	})
}

func interfaceHolding(pass *analysis.Pass, e ast.Expr) (types.Type, bool) {
	p, ok := pass.TypesInfo.TypeOf(e).(*types.Pointer)
	if !ok || !holdsInterface(p.Elem(), map[types.Type]bool{}) {
		return nil, false
	}
	return p.Elem(), true
}

func decodeTarget(pass *analysis.Pass, call *ast.CallExpr, useNumber map[types.Object]bool) (ast.Expr, bool) {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return nil, false
	}
	if fn, ok := pass.TypesInfo.Uses[sel.Sel].(*types.Func); ok && fn.Pkg() != nil {
		switch {
		case fn.Pkg().Path() == "encoding/json" && fn.Name() == "Unmarshal" && len(call.Args) == 2:
			return call.Args[1], true
		case fn.Pkg().Path() == handlerPkg && fn.Name() == "DecodeStrict" && len(call.Args) == 2:
			return call.Args[1], true
		case fn.Pkg().Path() == handlerPkg && fn.Name() == "UnmarshalStrict" && len(call.Args) >= 2:
			for _, opt := range call.Args[2:] {
				if carriesUseNumber(pass, opt, useNumber) {
					return nil, false
				}
			}
			return call.Args[1], true
		}
	}
	if sel.Sel.Name != "Decode" || len(call.Args) != 1 || !isJSONDecoder(pass.TypesInfo.TypeOf(sel.X)) {
		return nil, false
	}
	if id, ok := sel.X.(*ast.Ident); ok && useNumber[pass.TypesInfo.ObjectOf(id)] {
		return nil, false
	}
	return call.Args[0], true
}

func useNumberDecoders(pass *analysis.Pass, body *ast.BlockStmt) map[types.Object]bool {
	out := map[types.Object]bool{}
	for _, f := range pass.Files {
		for _, d := range f.Decls {
			if gd, ok := d.(*ast.GenDecl); ok && gd.Tok == token.VAR {
				recordUseNumberOptions(pass, gd, out)
			}
		}
	}
	ast.Inspect(body, func(n ast.Node) bool {
		recordUseNumberOptions(pass, n, out)
		call, ok := n.(*ast.CallExpr)
		if !ok || len(call.Args) != 0 {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "UseNumber" || !isJSONDecoder(pass.TypesInfo.TypeOf(sel.X)) {
			return true
		}
		if id, ok := sel.X.(*ast.Ident); ok {
			out[pass.TypesInfo.ObjectOf(id)] = true
		}
		return true
	})
	return out
}

func recordUseNumberOptions(pass *analysis.Pass, n ast.Node, out map[types.Object]bool) {
	mark := func(lhs []ast.Expr, rhs []ast.Expr) {
		if len(lhs) != len(rhs) {
			return
		}
		for i, l := range lhs {
			id, ok := ast.Unparen(l).(*ast.Ident)
			if !ok || id.Name == "_" {
				continue
			}
			if carriesUseNumber(pass, rhs[i], out) {
				out[pass.TypesInfo.ObjectOf(id)] = true
			}
		}
	}
	switch x := n.(type) {
	case *ast.AssignStmt:
		mark(x.Lhs, x.Rhs)
	case *ast.GenDecl:
		if x.Tok != token.VAR {
			return
		}
		for _, sp := range x.Specs {
			vs, ok := sp.(*ast.ValueSpec)
			if !ok {
				continue
			}
			lhs := make([]ast.Expr, len(vs.Names))
			for i, nm := range vs.Names {
				lhs[i] = nm
			}
			mark(lhs, vs.Values)
		}
	}
}

func carriesUseNumber(pass *analysis.Pass, e ast.Expr, vars map[types.Object]bool) bool {
	switch x := ast.Unparen(e).(type) {
	case *ast.Ident:
		return vars[pass.TypesInfo.ObjectOf(x)]
	case *ast.CompositeLit:
		for _, el := range x.Elts {
			if kv, ok := el.(*ast.KeyValueExpr); ok {
				el = kv.Value
			}
			if carriesUseNumber(pass, el, vars) {
				return true
			}
		}
		return false
	case *ast.CallExpr:
		if id, ok := ast.Unparen(x.Fun).(*ast.Ident); ok {
			if b, ok := pass.TypesInfo.Uses[id].(*types.Builtin); ok && b.Name() == "append" {
				for _, a := range x.Args {
					if carriesUseNumber(pass, a, vars) {
						return true
					}
				}
				return false
			}
		}
	}
	return isHandlerUseNumber(pass, e)
}

func isHandlerUseNumber(pass *analysis.Pass, e ast.Expr) bool {
	call, ok := e.(*ast.CallExpr)
	if !ok {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	fn, ok := pass.TypesInfo.Uses[sel.Sel].(*types.Func)
	return ok && fn.Pkg() != nil && fn.Pkg().Path() == handlerPkg && fn.Name() == "UseNumber"
}

func isJSONDecoder(t types.Type) bool {
	if p, ok := t.(*types.Pointer); ok {
		t = p.Elem()
	}
	named, ok := t.(*types.Named)
	if !ok {
		return false
	}
	obj := named.Obj()
	return obj.Pkg() != nil && obj.Pkg().Path() == "encoding/json" && obj.Name() == "Decoder"
}

func holdsInterface(t types.Type, seen map[types.Type]bool) bool {
	if seen[t] {
		return false
	}
	seen[t] = true
	if decodesItself(t) {
		return false
	}
	switch u := t.Underlying().(type) {
	case *types.Interface:
		return u.Empty()
	case *types.Pointer:
		return holdsInterface(u.Elem(), seen)
	case *types.Slice:
		return holdsInterface(u.Elem(), seen)
	case *types.Array:
		return holdsInterface(u.Elem(), seen)
	case *types.Map:
		return holdsInterface(u.Elem(), seen)
	case *types.Struct:
		for i := range u.NumFields() {
			f := u.Field(i)
			if (f.Exported() || f.Embedded()) && holdsInterface(f.Type(), seen) {
				return true
			}
		}
	}
	return false
}

func decodesItself(t types.Type) bool {
	for _, typ := range []types.Type{t, types.NewPointer(t)} {
		if obj, _, _ := types.LookupFieldOrMethod(typ, true, nil, "UnmarshalJSON"); obj != nil {
			if _, ok := obj.(*types.Func); ok {
				return true
			}
		}
	}
	return false
}
