// Package jsonexact decodes JSON without rounding the numbers an interface
// value holds.
package jsonexact

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"math"
	"reflect"
	"strconv"
	"strings"
)

// Unmarshal is json.Unmarshal with every number an interface value holds
// kept exact (see Lossless).
func Unmarshal(b []byte, dest any) error {
	return Decode(b, dest, Lossless)
}

// UnmarshalFullRange is Unmarshal, except a number outside float64's range
// stays a json.Number.
func UnmarshalFullRange(b []byte, dest any) error {
	return Decode(b, dest, func(n json.Number) (any, error) {
		value, err := Lossless(n)
		if errors.Is(err, strconv.ErrRange) {
			return n, nil
		}
		if f, ok := value.(float64); ok && f == 0 {
			mantissa := n.String()
			if i := strings.IndexAny(mantissa, "eE"); i >= 0 {
				mantissa = mantissa[:i]
			}
			if strings.ContainsAny(mantissa, "123456789") {
				return n, nil
			}
		}
		return value, err
	})
}

// Decode decodes b into dest with UseNumber and replaces each json.Number
// an interface value under dest holds with leaf(n). Data after the first
// value is an error.
func Decode(b []byte, dest any, leaf func(json.Number) (any, error)) error {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	if err := dec.Decode(dest); err != nil {
		return err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errors.New("jsonexact: invalid data after top-level value")
	}
	return walk(reflect.ValueOf(dest), leaf, map[uintptr]bool{})
}

// Settle replaces each json.Number an interface value under dest holds
// with Lossless(n), after a UseNumber stream decode.
func Settle(dest any) error {
	return walk(reflect.ValueOf(dest), Lossless, map[uintptr]bool{})
}

// Lossless is n as a float64 when its magnitude is under 2^53 and n itself
// otherwise. A literal out of float64's range is an error.
func Lossless(n json.Number) (any, error) {
	f, err := n.Float64()
	if err != nil {
		return nil, err
	}
	if math.Abs(f) >= 1<<53 {
		return n, nil
	}
	return f, nil
}

func walk(v reflect.Value, leaf func(json.Number) (any, error), seen map[uintptr]bool) error {
	switch v.Kind() {
	case reflect.Pointer:
		if v.IsNil() || seen[v.Pointer()] {
			return nil
		}
		seen[v.Pointer()] = true
		return walk(v.Elem(), leaf, seen)
	case reflect.Interface:
		if v.IsNil() {
			return nil
		}
		if n, ok := v.Interface().(json.Number); ok {
			x, err := leaf(n)
			if err != nil {
				return err
			}
			if v.CanSet() {
				v.Set(reflect.ValueOf(x))
			}
			return nil
		}
		if e := v.Elem(); e.Kind() == reflect.Map || e.Kind() == reflect.Slice {
			return walk(e, leaf, seen)
		}
	case reflect.Struct:
		for i := range v.NumField() {
			f := v.Field(i)
			sf := v.Type().Field(i)
			ft := sf.Type
			if ft.Kind() == reflect.Pointer {
				ft = ft.Elem()
			}
			if f.CanSet() || (sf.Anonymous && ft.Kind() == reflect.Struct) {
				if err := walk(f, leaf, seen); err != nil {
					return err
				}
			}
		}
	case reflect.Slice, reflect.Array:
		for i := range v.Len() {
			if err := walk(v.Index(i), leaf, seen); err != nil {
				return err
			}
		}
	case reflect.Map:
		iter := v.MapRange()
		for iter.Next() {
			entry := reflect.New(v.Type().Elem()).Elem()
			entry.Set(iter.Value())
			if err := walk(entry, leaf, seen); err != nil {
				return err
			}
			v.SetMapIndex(iter.Key(), entry)
		}
	}
	return nil
}
