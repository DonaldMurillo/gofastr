package access

import (
	"context"
	"strconv"
	"testing"
	"testing/synctest"
	"time"
)

// The numbers are access-control.md's, written out.

func TestDefaultResolverCachesFor30Seconds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		loads := 0
		r := NewCachedResolver(func(context.Context) []string { loads++; return []string{"member"} })
		r.Resolve(secResolverCtx("u1"))
		time.Sleep(30*time.Second - time.Nanosecond)
		if r.Resolve(secResolverCtx("u1")); loads != 1 {
			t.Errorf("roles loaded %d times within 30s, want once", loads)
		}
		time.Sleep(time.Nanosecond)
		if r.Resolve(secResolverCtx("u1")); loads != 2 {
			t.Errorf("roles loaded %d times after 30s, want twice", loads)
		}
	})
}

func TestDefaultResolverHolds100000Keys(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := NewCachedResolver(func(context.Context) []string { return nil })
		for i := range 100_000 {
			r.Resolve(secResolverCtx("u" + strconv.Itoa(i)))
		}
		if n := len(r.entries); n != 100_000 {
			t.Errorf("%d keys cached after 100,000 users, want all of them", n)
		}
		r.Resolve(secResolverCtx("one-more"))
		if n := len(r.entries); n > 100_000 {
			t.Errorf("%d keys cached, want at most 100,000", n)
		}
	})
}
