// Package deepcopy rebuilds every map and slice reachable from a value,
// so a holder of the copy cannot write into the original's containers.
package deepcopy

import (
	"reflect"
	"time"
)

// Map copies row with Value at every key; a nil row copies to an empty map.
func Map(row map[string]any) map[string]any {
	out := make(map[string]any, len(row))
	for k, v := range row {
		out[k] = Value(v)
	}
	return out
}

// Value rebuilds every map, slice and array reachable from v, preserving
// nilness. Structs and pointers to them are returned as they are.
func Value(v any) any {
	switch t := v.(type) {
	case nil:
		return nil
	case string, bool, int, int8, int16, int32, int64,
		uint, uint8, uint16, uint32, uint64, float32, float64, time.Time:
		return v
	case map[string]any:
		if t == nil {
			return t
		}
		return Map(t)
	case []map[string]any:
		if t == nil {
			return t
		}
		cp := make([]map[string]any, len(t))
		for i, m := range t {
			if m != nil {
				cp[i] = Map(m)
			}
		}
		return cp
	case []any:
		if t == nil {
			return t
		}
		cp := make([]any, len(t))
		for i, e := range t {
			cp[i] = Value(e)
		}
		return cp
	case []byte:
		if t == nil {
			return t
		}
		cp := make([]byte, len(t))
		copy(cp, t)
		return cp
	}
	return reflectCopy(v)
}

func reflectCopy(v any) any {
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Pointer:
		if rv.IsNil() {
			return v
		}
		switch rv.Type().Elem().Kind() {
		case reflect.Map, reflect.Slice, reflect.Array:
		default:
			return v
		}
		cp := reflect.ValueOf(Value(rv.Elem().Interface()))
		if !cp.IsValid() || !cp.Type().AssignableTo(rv.Type().Elem()) {
			return v
		}
		out := reflect.New(rv.Type().Elem())
		out.Elem().Set(cp)
		return out.Convert(rv.Type()).Interface()
	case reflect.Map:
		if rv.IsNil() {
			return v
		}
		out := reflect.MakeMapWithSize(rv.Type(), rv.Len())
		iter := rv.MapRange()
		for iter.Next() {
			out.SetMapIndex(iter.Key(), reflectValue(iter.Value()))
		}
		return out.Interface()
	case reflect.Slice:
		if rv.IsNil() {
			return v
		}
		out := reflect.MakeSlice(rv.Type(), rv.Len(), rv.Len())
		for i := 0; i < rv.Len(); i++ {
			out.Index(i).Set(reflectValue(rv.Index(i)))
		}
		return out.Interface()
	case reflect.Array:
		out := reflect.New(rv.Type()).Elem()
		for i := 0; i < rv.Len(); i++ {
			out.Index(i).Set(reflectValue(rv.Index(i)))
		}
		return out.Interface()
	default:
		return v
	}
}

func reflectValue(elem reflect.Value) reflect.Value {
	switch elem.Kind() {
	case reflect.Interface:
		if elem.IsNil() {
			return elem
		}
		return reflect.ValueOf(Value(elem.Interface())).Convert(elem.Type())
	case reflect.Map, reflect.Slice, reflect.Array, reflect.Pointer:
		cp := reflectCopy(elem.Interface())
		return reflect.ValueOf(cp)
	default:
		return elem
	}
}
