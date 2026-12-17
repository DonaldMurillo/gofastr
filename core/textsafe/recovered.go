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
	if !w.isSafeLayer(v, 0) {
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
	budget int
	skip   map[ref]bool
}

// ref names a value by address, type and, for a slice, length, so a struct
// and its first field, or a slice and its prefix, are different values.
type ref struct {
	ptr uintptr
	typ reflect.Type
	n   int
}

// isSafeLayer walks v's own fields maxRecoveredDepth levels deep and then
// each error v unwraps to as a layer of its own, so no walk reads a map more
// than 8 levels below an error; an Unwrap chain longer than
// maxRecoveredLayers, a cycle included, fails, and every layer and every
// error it unwraps to is charged to the node budget.
func (w *walk) isSafeLayer(v any, layer int) bool {
	if layer >= maxRecoveredLayers {
		return false
	}
	children := unwrapped(v)
	w.skip = map[ref]bool{}
	for _, c := range children {
		if c == nil {
			continue
		}
		if w.budget--; w.budget < 0 {
			return false
		}
		if r, ok := refOf(reflect.ValueOf(c)); ok {
			w.skip[r] = true
		}
	}
	if !w.isSafeToFormat(reflect.ValueOf(v), 0, nil) {
		return false
	}
	for _, c := range children {
		if c != nil && !w.isSafeLayer(c, layer+1) {
			return false
		}
	}
	return true
}

func unwrapped(v any) []error {
	switch u := v.(type) {
	case interface{ Unwrap() error }:
		return []error{u.Unwrap()}
	case interface{ Unwrap() []error }:
		return u.Unwrap()
	}
	return nil
}

func refOf(rv reflect.Value) (ref, bool) {
	switch rv.Kind() {
	case reflect.Pointer, reflect.Map:
		if !rv.IsNil() {
			return ref{ptr: rv.Pointer(), typ: rv.Type()}, true
		}
	case reflect.Slice:
		if !rv.IsNil() {
			return ref{ptr: rv.Pointer(), typ: rv.Type(), n: rv.Len()}, true
		}
	}
	return ref{}, false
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
	if r, _ := refOf(rv); w.skip[r] {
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
