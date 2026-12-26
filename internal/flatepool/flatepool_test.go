package flatepool

import (
	"bytes"
	"compress/flate"
	"io"
	"testing"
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
