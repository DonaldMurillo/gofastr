package flatepool

import (
	"bytes"
	"compress/flate"
	"io"
	"testing"
	"testing/synctest"
	"time"
)

func TestCacheReuseAndEvict(t *testing.T) {
	c := &Cache{Level: flate.BestSpeed, IdleTTL: 20 * time.Millisecond, MaxIdle: 2}
	w1 := c.Get()
	var buf bytes.Buffer
	w1.Reset(&buf)
	_, _ = io.WriteString(w1, "hello flatepool")
	if err := w1.Close(); err != nil {
		t.Fatal(err)
	}
	c.Put(w1)
	w2 := c.Get()
	if w2 != w1 {
		t.Fatal("expected pooled writer reuse")
	}
	c.Put(w2)
	c.EvictNow()
	c.mu.Lock()
	n := len(c.writers)
	c.mu.Unlock()
	if n != 0 {
		t.Fatalf("expected 0 cached writers after EvictNow, got %d", n)
	}
}

func (c *Cache) held() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.writers)
}

func TestCacheDropsWritersOnceIdle(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := &Cache{Level: flate.BestSpeed, IdleTTL: time.Minute, MaxIdle: 2}
		wait := func(d time.Duration) { time.Sleep(d); synctest.Wait() }
		for round := range 2 {
			c.Put(c.Get())
			wait(40 * time.Second)
			c.Put(c.Get())
			wait(40 * time.Second)
			if got := c.held(); got != 1 {
				t.Fatalf("round %d: %d writers held 40s after the last use, want 1", round, got)
			}
			wait(2 * time.Minute)
			if got := c.held(); got != 0 {
				t.Fatalf("round %d: %d writers held after the idle TTL, want 0", round, got)
			}
		}
	})
}

func TestCacheHoldsAtMostMaxIdle(t *testing.T) {
	c := &Cache{Level: flate.BestSpeed, MaxIdle: 2}
	out := []*flate.Writer{c.Get(), c.Get(), c.Get()}
	for _, w := range out {
		c.Put(w)
	}
	if got := c.held(); got != 2 {
		t.Errorf("%d writers held, want MaxIdle 2", got)
	}
}
