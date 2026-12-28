package recovercallback

import (
	"go/ast"
	"go/types"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/astx"
)

var registrationPrefixes = []string{"Set", "On", "Register", "With", "Use", "Add"}

func isRegistrationName(name string) bool {
	for _, prefix := range registrationPrefixes {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	return false
}

func hostAtomicSlots(pass *analysis.Pass) map[types.Object]bool {
	slots := map[types.Object]bool{}
	astx.EachTopFunc(pass, func(fn *ast.FuncDecl, obj *types.Func) {
		if !fn.Name.IsExported() || !isRegistrationName(fn.Name.Name) {
			return
		}
		scanAtomicStores(pass, fn.Body, paramObjects(obj.Type()), slots)
	})
	return slots
}

func scanAtomicStores(pass *analysis.Pass, body *ast.BlockStmt, params map[types.Object]bool, slots map[types.Object]bool) {
	ast.Inspect(body, func(node ast.Node) bool {
		if slot := atomicStoreSlot(pass, node, params); slot != nil {
			slots[slot] = true
		}
		return true
	})
}

func atomicStoreSlot(pass *analysis.Pass, node ast.Node, params map[types.Object]bool) types.Object {
	call, ok := node.(*ast.CallExpr)
	if !ok || len(call.Args) != 1 {
		return nil
	}
	selector, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !ok || (selector.Sel.Name != "Store" && selector.Sel.Name != "Swap") {
		return nil
	}
	value := ast.Unparen(call.Args[0])
	if address, ok := value.(*ast.UnaryExpr); ok {
		value = ast.Unparen(address.X)
	}
	id, ok := value.(*ast.Ident)
	if !ok || !params[pass.TypesInfo.ObjectOf(id)] {
		return nil
	}
	return atomicCallbackSlot(pass, selector.X)
}

func (g *graph) atomicSlotLoad(call *ast.CallExpr) bool {
	if len(call.Args) != 0 {
		return false
	}
	if id, ok := ast.Unparen(call.Fun).(*ast.Ident); ok {
		return g.slotLoaders[g.pass.TypesInfo.ObjectOf(id)]
	}
	selector, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	return ok && selector.Sel.Name == "Load" && g.hostSlots[atomicCallbackSlot(g.pass, selector.X)]
}

func hostSlotLoaders(pass *analysis.Pass, slots map[types.Object]bool) map[types.Object]bool {
	loaders := map[types.Object]bool{}
	if len(slots) == 0 {
		return loaders
	}
	for _, file := range astx.ProdFiles(pass) {
		ast.Inspect(file, func(node ast.Node) bool {
			scanLoaderBinding(pass, node, slots, loaders)
			return true
		})
	}
	return loaders
}

func isSlotLoadMethod(pass *analysis.Pass, e ast.Expr, slots map[types.Object]bool) bool {
	selector, ok := ast.Unparen(e).(*ast.SelectorExpr)
	if !ok || selector.Sel.Name != "Load" {
		return false
	}
	selection := pass.TypesInfo.Selections[selector]
	return selection != nil && selection.Kind() == types.MethodVal && slots[atomicCallbackSlot(pass, selector.X)]
}

func scanLoaderBinding(pass *analysis.Pass, node ast.Node, slots, loaders map[types.Object]bool) {
	switch x := node.(type) {
	case *ast.AssignStmt:
		if len(x.Lhs) != len(x.Rhs) {
			return
		}
		for i, val := range x.Rhs {
			if id, ok := x.Lhs[i].(*ast.Ident); ok && isSlotLoadMethod(pass, val, slots) {
				markObj(pass.TypesInfo.ObjectOf(id), loaders)
			}
		}
	case *ast.ValueSpec:
		for i, val := range x.Values {
			if i < len(x.Names) && isSlotLoadMethod(pass, val, slots) {
				markObj(pass.TypesInfo.Defs[x.Names[i]], loaders)
			}
		}
	}
}

func markObj(obj types.Object, set map[types.Object]bool) {
	if obj != nil {
		set[obj] = true
	}
}

func atomicCallbackSlot(pass *analysis.Pass, receiver ast.Expr) types.Object {
	if !isAtomicCallbackPointer(pass.TypesInfo.TypeOf(receiver)) {
		return nil
	}
	switch r := ast.Unparen(receiver).(type) {
	case *ast.Ident:
		obj := pass.TypesInfo.ObjectOf(r)
		if obj != nil && obj.Parent() == pass.Pkg.Scope() && !isCancelNamed(obj.Name()) {
			return obj
		}
	case *ast.SelectorExpr:
		if fv := astx.FieldOf(pass, r); fv != nil && !isCancelNamed(fv.Name()) {
			return fv
		}
	}
	return nil
}

func isAtomicCallbackPointer(t types.Type) bool {
	if t == nil {
		return false
	}
	t = types.Unalias(t)
	if ptr, ok := t.(*types.Pointer); ok {
		t = types.Unalias(ptr.Elem())
	}
	named, ok := t.(*types.Named)
	return ok && astx.IsNamed(named, "sync/atomic", "Pointer") &&
		named.TypeArgs().Len() == 1 && isCallbackType(named.TypeArgs().At(0))
}
