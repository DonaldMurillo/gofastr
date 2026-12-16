package textsafe

import (
	"fmt"
	"reflect"
)

const (
	maxRecoveredLen   = 4 << 10
	maxRecoveredDepth = 8
)

// Recovered renders a recover() value for a log: an error or Stringer through
// its own method, any other value with fmt (falling back to the Go type name
// for a cyclic or deeply nested composite, or a method that panics),
// StripUnsafe, then Truncate to 4 KiB.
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
	switch m := v.(type) {
	case error:
		return m.Error()
	case fmt.Stringer:
		return m.String()
	}
	if !isSafeToFormat(reflect.ValueOf(v), 0, nil) {
		return fmt.Sprintf("<%T>", v)
	}
	return fmt.Sprint(v)
}

func isSafeToFormat(rv reflect.Value, depth int, seen map[uintptr]bool) bool {
	if !rv.IsValid() {
		return true
	}
	if depth > maxRecoveredDepth {
		return false
	}
	switch rv.Kind() {
	case reflect.Pointer, reflect.Map, reflect.Slice:
		return isSafeContainer(rv, depth, seen)
	case reflect.Interface:
		return isSafeToFormat(rv.Elem(), depth+1, seen)
	case reflect.Array:
		return isSafeSequence(rv, depth, seen)
	case reflect.Struct:
		return isSafeStruct(rv, depth, seen)
	default:
		return true
	}
}

func isSafeContainer(rv reflect.Value, depth int, seen map[uintptr]bool) bool {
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
		return isSafeToFormat(rv.Elem(), depth+1, seen)
	case reflect.Map:
		return isSafeMap(rv, depth, seen)
	default:
		return isSafeSequence(rv, depth, seen)
	}
}

func isSafeMap(rv reflect.Value, depth int, seen map[uintptr]bool) bool {
	iter := rv.MapRange()
	for iter.Next() {
		if !isSafeToFormat(iter.Key(), depth+1, seen) || !isSafeToFormat(iter.Value(), depth+1, seen) {
			return false
		}
	}
	return true
}

func isSafeSequence(rv reflect.Value, depth int, seen map[uintptr]bool) bool {
	for i := range rv.Len() {
		if !isSafeToFormat(rv.Index(i), depth+1, seen) {
			return false
		}
	}
	return true
}

func isSafeStruct(rv reflect.Value, depth int, seen map[uintptr]bool) bool {
	for i := range rv.NumField() {
		if !isSafeToFormat(rv.Field(i), depth+1, seen) {
			return false
		}
	}
	return true
}
