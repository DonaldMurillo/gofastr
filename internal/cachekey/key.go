// Package cachekey identifies a cache instance for shared fills and page eviction.
package cachekey

import (
	"fmt"
	"reflect"
	"strconv"
	"sync/atomic"
)

var seq atomic.Uint64

// Scope groups callers of the same pointer-backed cache. A value cache
// has no instance identity and gets a fresh scope on each call.
func Scope(c any) string {
	v := reflect.ValueOf(c)
	if v.Kind() != reflect.Pointer || v.IsNil() {
		return "alone:" + strconv.FormatUint(seq.Add(1), 10) + ":"
	}
	return fmt.Sprintf("%T:%x:", c, v.Pointer())
}
