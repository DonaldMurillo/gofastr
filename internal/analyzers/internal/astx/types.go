package astx

import (
	"go/ast"
	"go/types"

	"golang.org/x/tools/go/analysis"
)

var errorIface = types.Universe.Lookup("error").Type().Underlying().(*types.Interface)

func DerefAll(t types.Type) types.Type {
	for {
		p, ok := t.(*types.Pointer)
		if !ok {
			return t
		}
		t = p.Elem()
	}
}

func IsNamedDeref(t types.Type, pkg, name string) bool {
	for t != nil {
		t = types.Unalias(t)
		p, ok := t.(*types.Pointer)
		if !ok {
			return IsNamed(t, pkg, name)
		}
		t = p.Elem()
	}
	return false
}

func IsErrorType(t types.Type) bool {
	return t != nil && types.Implements(t, errorIface)
}

func IsEmptyInterface(t types.Type) bool {
	if t == nil {
		return false
	}
	iface, ok := t.Underlying().(*types.Interface)
	return ok && iface.Empty()
}

func IsIntType(t types.Type) bool {
	if t == nil {
		return false
	}
	b, ok := t.Underlying().(*types.Basic)
	return ok && b.Info()&types.IsInteger != 0
}

func IsBoolType(t types.Type) bool {
	if t == nil {
		return false
	}
	b, ok := t.Underlying().(*types.Basic)
	return ok && b.Info()&types.IsBoolean != 0
}

func ParamObjects(pass *analysis.Pass, ft *ast.FuncType) map[types.Object]bool {
	out := map[types.Object]bool{}
	if ft == nil || ft.Params == nil {
		return out
	}
	for _, field := range ft.Params.List {
		for _, name := range field.Names {
			if obj := pass.TypesInfo.ObjectOf(name); obj != nil {
				out[obj] = true
			}
		}
	}
	return out
}

func ParamIndexes(pass *analysis.Pass, ft *ast.FuncType) map[types.Object]int {
	out := map[types.Object]int{}
	if ft == nil || ft.Params == nil {
		return out
	}
	idx := 0
	for _, field := range ft.Params.List {
		if len(field.Names) == 0 {
			idx++
			continue
		}
		for _, name := range field.Names {
			if obj := pass.TypesInfo.ObjectOf(name); obj != nil {
				out[obj] = idx
			}
			idx++
		}
	}
	return out
}
