package textsafe

import (
	"fmt"
	"reflect"
)

const (
	maxRecoveredLen    = 4 << 10
	maxRecoveredDepth  = 8
	maxRecoveredLayers = 64
	maxRecoveredNodes  = 1 << 16
)

// Recovered renders a recover() value for a log: an error or Stringer through
// its own method, any other value with fmt, falling back to the Go type name
// for a cyclic or too deeply nested value or a method that panics, then
// StripUnsafe and Truncate to 4 KiB.
func Recovered(v any) string {
	return Truncate(StripUnsafe(safeSprint(v)), maxRecoveredLen)
}

func safeSprint(v any) (out string) {
	if v == nil {
		return "<nil>"
	}
	if s, ok := v.(string); ok {
		return s
	}
	defer func() {
		if recover() != nil {
			out = fmt.Sprintf("<%T>", v)
		}
	}()
	w := &walk{budget: maxRecoveredNodes}
	if !w.isSafeLayer(v) {
		return fmt.Sprintf("<%T>", v)
	}
	switch m := v.(type) {
	case error:
		return m.Error()
	case fmt.Stringer:
		return m.String()
	}
	return fmt.Sprint(v)
}

type walk struct {
	budget, layers int
	skip           map[uintptr]bool
}

// isSafeLayer walks v's own fields maxRecoveredDepth levels deep and then
// each error v unwraps to as a layer of its own, so no walk reads a map more
// than 8 levels below an error; an Unwrap cycle runs out of layers.
func (w *walk) isSafeLayer(v any) bool {
	if w.layers++; w.layers > maxRecoveredLayers {
		return false
	}
	rv := reflect.ValueOf(v)
	children := unwrapped(v)
	w.skip = map[uintptr]bool{}
	for _, c := range children {
		if p, ok := identity(reflect.ValueOf(c)); ok {
			w.skip[p] = true
		}
	}
	if !w.isSafeToFormat(rv, 0, nil) {
		return false
	}
	for _, c := range children {
		if !w.isSafeLayer(c) {
			return false
		}
	}
	return true
}

func unwrapped(v any) []error {
	switch u := v.(type) {
	case interface{ Unwrap() error }:
		if e := u.Unwrap(); e != nil {
			return []error{e}
		}
	case interface{ Unwrap() []error }:
		var out []error
		for _, e := range u.Unwrap() {
			if e != nil {
				out = append(out, e)
			}
		}
		return out
	}
	return nil
}

func identity(rv reflect.Value) (uintptr, bool) {
	switch rv.Kind() {
	case reflect.Pointer, reflect.Map, reflect.Slice:
		if !rv.IsNil() {
			return rv.Pointer(), true
		}
	}
	return 0, false
}

// holdsRefs reports whether a value of type t can reach other values, so
// that walking it can find a cycle or go deeper.
func holdsRefs(t reflect.Type) bool {
	switch t.Kind() {
	case reflect.Pointer, reflect.Map, reflect.Slice, reflect.Interface:
		return true
	case reflect.Array:
		return t.Len() > 0 && holdsRefs(t.Elem())
	case reflect.Struct:
		for i := range t.NumField() {
			if holdsRefs(t.Field(i).Type) {
				return true
			}
		}
	}
	return false
}

func (w *walk) isSafeToFormat(rv reflect.Value, depth int, seen map[uintptr]bool) bool {
	if !rv.IsValid() {
		return true
	}
	if depth > maxRecoveredDepth {
		return false
	}
	switch rv.Kind() {
	case reflect.Pointer, reflect.Map, reflect.Slice, reflect.Interface, reflect.Array, reflect.Struct:
		if w.budget--; w.budget < 0 {
			return false
		}
	}
	switch rv.Kind() {
	case reflect.Pointer, reflect.Map, reflect.Slice:
		return w.isSafeContainer(rv, depth, seen)
	case reflect.Interface:
		return w.isSafeToFormat(rv.Elem(), depth+1, seen)
	case reflect.Array:
		return w.isSafeSequence(rv, depth, seen)
	case reflect.Struct:
		return w.isSafeStruct(rv, depth, seen)
	default:
		return true
	}
}

func (w *walk) isSafeContainer(rv reflect.Value, depth int, seen map[uintptr]bool) bool {
	if rv.IsNil() {
		return true
	}
	ptr := rv.Pointer()
	if seen[ptr] {
		return false
	}
	if depth > 0 && w.skip[ptr] {
		return true
	}
	if seen == nil {
		seen = map[uintptr]bool{}
	}
	seen[ptr] = true
	defer delete(seen, ptr)
	switch rv.Kind() {
	case reflect.Pointer:
		return w.isSafeToFormat(rv.Elem(), depth+1, seen)
	case reflect.Map:
		return w.isSafeMap(rv, depth, seen)
	default:
		return w.isSafeSequence(rv, depth, seen)
	}
}

func (w *walk) isSafeMap(rv reflect.Value, depth int, seen map[uintptr]bool) bool {
	t := rv.Type()
	if !holdsRefs(t.Key()) && !holdsRefs(t.Elem()) {
		return true
	}
	iter := rv.MapRange()
	for iter.Next() {
		if !w.isSafeToFormat(iter.Key(), depth+1, seen) || !w.isSafeToFormat(iter.Value(), depth+1, seen) {
			return false
		}
	}
	return true
}

func (w *walk) isSafeSequence(rv reflect.Value, depth int, seen map[uintptr]bool) bool {
	if !holdsRefs(rv.Type().Elem()) {
		return true
	}
	for i := range rv.Len() {
		if !w.isSafeToFormat(rv.Index(i), depth+1, seen) {
			return false
		}
	}
	return true
}

func (w *walk) isSafeStruct(rv reflect.Value, depth int, seen map[uintptr]bool) bool {
	for i := range rv.NumField() {
		if !w.isSafeToFormat(rv.Field(i), depth+1, seen) {
			return false
		}
	}
	return true
}
