package p

import (
	"context"
	"errors"
	str "strings"
	"time"
)

type T struct {
	m map[string]int
	n int
}

type Named map[string]bool

func (t *T) Get() int { return t.n }
func (T) Val()        {}

func local(format string, args ...any) {}
func gen[K comparable](k K) K          { return k }
func pair[K, V any](k K, v V)          {}
func now() time.Time                   { return time.Time{} }
func plain(s string, v []any)          {}
func fixed(s string, v ...int)         {}

const (
	answer = 40 + 2
	yes    = true
	word   = "w" + "ord"
)

var (
	t    T
	pt   = &t
	ppt  = &pt
	nm   Named
	err  = errors.New("x")
	stop context.CancelFunc
	ok   bool
	arr  []T
	box  any
)

func use(s string, n int) {
	str.TrimSpace(s)
	local("x")
	(local)("y")
	gen[int](n)
	pair[int, string](n, s)
	t.Get()
	pt.Val()
	arr[n].Get()
	_ = err.Error()
	func() {}()
	_ = &arr[n].n
	_ = *ppt
	_ = arr[1:]
	_ = -n
	_ = t.m
	_ = nm
	_ = (answer)
	_ = yes
	_ = word
	_ = int64(n)
	_ = []int{1}
	_ = T{n: 1}
}
