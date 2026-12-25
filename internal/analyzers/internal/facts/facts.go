// Package facts provides deterministic fact export, generic fact import,
// and bounded fixpoint iteration for the repo analyzers.
package facts

import (
	"cmp"
	"go/types"
	"maps"
	"slices"

	"golang.org/x/tools/go/analysis"
)

// Fixpoint calls step repeatedly until it returns false. When maxRounds
// is positive, iteration stops after at most maxRounds calls.
func Fixpoint(maxRounds int, step func() bool) {
	for round := 0; maxRounds <= 0 || round < maxRounds; round++ {
		if !step() {
			return
		}
	}
}

// ExportSorted exports every object fact in items belonging to pass.Pkg
// in deterministic source-position order.
func ExportSorted[O interface {
	comparable
	types.Object
}, F analysis.Fact](pass *analysis.Pass, items map[O]F) {
	keys := slices.SortedFunc(maps.Keys(items), func(a, b O) int {
		if c := cmp.Compare(a.Pos(), b.Pos()); c != 0 {
			return c
		}
		return cmp.Compare(a.Name(), b.Name())
	})
	for _, obj := range keys {
		if obj.Pkg() == pass.Pkg {
			pass.ExportObjectFact(obj, items[obj])
		}
	}
}

// HasFact imports an object fact of type *T attached to obj, normalizing
// generic function instantiations to their origin.
func HasFact[T any, F interface {
	*T
	analysis.Fact
}](pass *analysis.Pass, obj types.Object) (*T, bool) {
	if obj == nil {
		return nil, false
	}
	if fn, ok := any(obj).(*types.Func); ok {
		obj = fn.Origin()
	}
	var v T
	if !pass.ImportObjectFact(obj, F(&v)) {
		return nil, false
	}
	return &v, true
}
