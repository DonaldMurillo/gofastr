package astx

import (
	"go/ast"
	"go/types"

	"golang.org/x/tools/go/analysis"
)

var errorIface = types.Universe.Lookup("error").Type().Underlying().(*types.Interface)

// DerefAll strips any number of pointer levels from t without unwrapping
// type aliases.
func DerefAll(t types.Type) types.Type {
	for {
		p, ok := t.(*types.Pointer)
		if !ok {
			return t
		}
		t = p.Elem()
	}
}

// IsNamedDeref reports whether t, after stripping aliases and all pointer
// levels, is the named type pkg.name.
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

// IsErrorType reports whether t is or implements the predeclared error
// interface.
func IsErrorType(t types.Type) bool {
	return t != nil && types.Implements(t, errorIface)
}

// IsEmptyInterface reports whether t's underlying type is interface{}/any.
func IsEmptyInterface(t types.Type) bool {
	if t == nil {
		return false
	}
	iface, ok := t.Underlying().(*types.Interface)
	return ok && iface.Empty()
}

// IsIntType reports whether t's underlying type is an integer basic type.
func IsIntType(t types.Type) bool {
	if t == nil {
		return false
	}
	b, ok := t.Underlying().(*types.Basic)
	return ok && b.Info()&types.IsInteger != 0
}

// IsBoolType reports whether t's underlying type is a boolean basic type.
func IsBoolType(t types.Type) bool {
	if t == nil {
		return false
	}
	b, ok := t.Underlying().(*types.Basic)
	return ok && b.Info()&types.IsBoolean != 0
}

// ParamObjects collects every named parameter object of ft.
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

// ParamIndexes maps each named parameter object of ft to its zero-based
// positional index.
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
