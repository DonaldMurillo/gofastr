package memtrim

import (
	"sync"
	"sync/atomic"
	"testing"
)

func TestIdleCacheDropAndReload(t *testing.T) {
	var loads atomic.Int32
	var c IdleCache[int]

	v1 := c.Get(func() *int {
		n := int(loads.Add(1))
		return &n
	})
	if *v1 != 1 {
		t.Fatalf("first Get = %d, want 1", *v1)
	}
	if got := c.Peek(); got != v1 {
		t.Fatalf("Peek = %v, want %v", got, v1)
	}
	v2 := c.Get(func() *int {
		n := int(loads.Add(1))
		return &n
	})
	if v2 != v1 || loads.Load() != 1 {
		t.Fatalf("cached Get reloaded: loads=%d", loads.Load())
	}

	DropColdCaches()
	if got := c.Peek(); got != nil {
		t.Fatalf("Peek after DropColdCaches = %v, want nil", got)
	}

	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			v := c.Get(func() *int {
				n := int(loads.Add(1))
				return &n
			})
			if *v != 2 {
				t.Errorf("concurrent reload = %d, want 2", *v)
			}
		})
	}
	wg.Wait()
	if loads.Load() != 2 {
		t.Fatalf("loads after concurrent reload = %d, want 2", loads.Load())
	}
	c.Drop()
}
