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
	return (&copier{}).copy(reflect.ValueOf(v)).Interface()
}

// Exported copies ordinary Go data, including through pointers and exported
// struct fields. Map keys retain their identity and private fields stay opaque.
func Exported(v any) any {
	if v == nil {
		return nil
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Map, reflect.Slice, reflect.Pointer, reflect.Array, reflect.Struct:
		return (&copier{exported: true}).copy(rv).Interface()
	default:
		return v
	}
}

type reference struct {
	typ reflect.Type
	ptr uintptr
	len int
}

type copier struct {
	exported bool
	seen     map[reference]reflect.Value
}

func (c *copier) copy(v reflect.Value) reflect.Value {
	switch v.Kind() {
	case reflect.Interface:
		if v.IsNil() {
			return v
		}
		return c.copy(v.Elem())
	case reflect.Pointer:
		if !c.exported {
			switch v.Type().Elem().Kind() {
			case reflect.Map, reflect.Slice, reflect.Array:
			default:
				return v
			}
		}
		fallthrough
	case reflect.Map, reflect.Slice:
		if v.IsNil() {
			return v
		}
		return c.copyReference(v)
	case reflect.Array:
		out := reflect.New(v.Type()).Elem()
		for i := 0; i < v.Len(); i++ {
			out.Index(i).Set(c.copy(v.Index(i)))
		}
		return out
	case reflect.Struct:
		if c.exported {
			return c.copyStruct(v)
		}
		return v
	default:
		return v
	}
}

func (c *copier) copyStruct(v reflect.Value) reflect.Value {
	out := reflect.New(v.Type()).Elem()
	out.Set(v)
	c.copyFields(out, v)
	return out
}

// copyFields copies the fields encoding/json sees, including those promoted
// through a value-embedded unexported struct.
func (c *copier) copyFields(out, v reflect.Value) {
	for i := 0; i < v.NumField(); i++ {
		field := out.Field(i)
		if field.CanSet() {
			field.Set(c.copy(v.Field(i)))
		} else if v.Type().Field(i).Anonymous && field.Kind() == reflect.Struct {
			c.copyFields(field, v.Field(i))
		}
	}
}

func (c *copier) copyReference(v reflect.Value) reflect.Value {
	if !c.exported {
		return c.buildReference(v, reference{})
	}
	key := reference{typ: v.Type(), ptr: v.Pointer()}
	if v.Kind() == reflect.Slice {
		key.len = v.Len()
	}
	if out, ok := c.seen[key]; ok {
		return out
	}
	if c.seen == nil {
		c.seen = make(map[reference]reflect.Value)
	}
	return c.buildReference(v, key)
}

func (c *copier) remember(key reference, v reflect.Value) reflect.Value {
	if c.seen != nil {
		c.seen[key] = v
	}
	return v
}

func (c *copier) buildReference(v reflect.Value, key reference) reflect.Value {
	switch v.Kind() {
	case reflect.Pointer:
		out := c.remember(key, reflect.New(v.Type().Elem()).Convert(v.Type()))
		out.Elem().Set(c.copy(v.Elem()))
		return out
	case reflect.Map:
		out := c.remember(key, reflect.MakeMapWithSize(v.Type(), v.Len()))
		iter := v.MapRange()
		for iter.Next() {
			out.SetMapIndex(iter.Key(), c.copy(iter.Value()))
		}
		return out
	default: // slice
		out := c.remember(key, reflect.MakeSlice(v.Type(), v.Len(), v.Len()))
		for i := 0; i < v.Len(); i++ {
			out.Index(i).Set(c.copy(v.Index(i)))
		}
		return out
	}
}
