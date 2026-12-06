package store

import "reflect"

// sameDefault is reflect.DeepEqual except that two funcs are equal when they
// run the same code, so a copied default holding a callback matches its snapshot.
func sameDefault(a, b any) bool {
	return defaultComparer{}.equal(reflect.ValueOf(a), reflect.ValueOf(b))
}

type comparedPair struct {
	typ  reflect.Type
	a, b uintptr
	len  int
}

type defaultComparer map[comparedPair]bool

func (seen defaultComparer) equal(a, b reflect.Value) bool {
	if !a.IsValid() || !b.IsValid() {
		return a.IsValid() == b.IsValid()
	}
	if a.Type() != b.Type() {
		return false
	}
	switch a.Kind() {
	case reflect.Func:
		return a.Pointer() == b.Pointer()
	case reflect.Interface:
		if a.IsNil() || b.IsNil() {
			return a.IsNil() == b.IsNil()
		}
		return seen.equal(a.Elem(), b.Elem())
	case reflect.Pointer, reflect.Map, reflect.Slice:
		return seen.equalReference(a, b)
	case reflect.Array:
		return seen.equalElems(a, b)
	case reflect.Struct:
		for i := range a.NumField() {
			if !seen.equal(a.Field(i), b.Field(i)) {
				return false
			}
		}
		return true
	default:
		return a.Equal(b)
	}
}

func (seen defaultComparer) equalReference(a, b reflect.Value) bool {
	if a.IsNil() || b.IsNil() {
		return a.IsNil() == b.IsNil()
	}
	pair := comparedPair{typ: a.Type(), a: a.Pointer(), b: b.Pointer()}
	if a.Kind() != reflect.Pointer {
		if a.Len() != b.Len() {
			return false
		}
		pair.len = a.Len()
	}
	if seen[pair] {
		return true
	}
	seen[pair] = true
	switch a.Kind() {
	case reflect.Pointer:
		return seen.equal(a.Elem(), b.Elem())
	case reflect.Map:
		return seen.equalMaps(a, b)
	default:
		return seen.equalElems(a, b)
	}
}

func (seen defaultComparer) equalMaps(a, b reflect.Value) bool {
	iter := a.MapRange()
	for iter.Next() {
		other := b.MapIndex(iter.Key())
		if !other.IsValid() || !seen.equal(iter.Value(), other) {
			return false
		}
	}
	return true
}

func (seen defaultComparer) equalElems(a, b reflect.Value) bool {
	for i := range a.Len() {
		if !seen.equal(a.Index(i), b.Index(i)) {
			return false
		}
	}
	return true
}
