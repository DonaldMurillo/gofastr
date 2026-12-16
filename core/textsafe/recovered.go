package textsafe

import (
	"fmt"
	"reflect"
)

const (
	maxRecoveredLen         = 4 << 10
	maxRecoveredDepth       = 8
	maxRecoveredMethodDepth = 64
	maxRecoveredNodes       = 1 << 16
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
	limit := maxRecoveredDepth
	switch v.(type) {
	case error, fmt.Stringer:
		limit = maxRecoveredMethodDepth
	}
	if !(&walk{limit: limit, budget: maxRecoveredNodes}).isSafeToFormat(reflect.ValueOf(v), 0, nil) {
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

type walk struct{ limit, budget int }

func (w *walk) isSafeToFormat(rv reflect.Value, depth int, seen map[uintptr]bool) bool {
	if !rv.IsValid() {
		return true
	}
	if depth > w.limit {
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
	iter := rv.MapRange()
	for iter.Next() {
		if !w.isSafeToFormat(iter.Key(), depth+1, seen) || !w.isSafeToFormat(iter.Value(), depth+1, seen) {
			return false
		}
	}
	return true
}

func (w *walk) isSafeSequence(rv reflect.Value, depth int, seen map[uintptr]bool) bool {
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
