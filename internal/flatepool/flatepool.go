package flatepool

import (
	"compress/flate"
	"io"
	"runtime"
	"sync"
	"time"
)

type Cache struct {
	Level   int
	IdleTTL time.Duration
	MaxIdle int

	mu       sync.Mutex
	writers  []*flate.Writer
	gen      uint64
	sweeping bool
}

func (c *Cache) limit() int {
	if c.MaxIdle > 0 {
		return c.MaxIdle
	}
	return max(1, min(runtime.GOMAXPROCS(0), 8))
}

func (c *Cache) Get() *flate.Writer {
	c.mu.Lock()
	c.gen++
	if n := len(c.writers); n > 0 {
		w := c.writers[n-1]
		c.writers[n-1] = nil
		c.writers = c.writers[:n-1]
		c.mu.Unlock()
		return w
	}
	c.mu.Unlock()
	w, _ := flate.NewWriter(io.Discard, c.Level)
	return w
}

func (c *Cache) Put(w *flate.Writer) {
	w.Reset(io.Discard)
	c.mu.Lock()
	c.gen++
	if len(c.writers) >= c.limit() {
		c.mu.Unlock()
		return
	}
	c.writers = append(c.writers, w)
	if !c.sweeping && c.IdleTTL > 0 {
		c.sweeping = true
		gen := c.gen
		time.AfterFunc(c.IdleTTL, func() { c.sweep(gen) })
	}
	c.mu.Unlock()
}

func (c *Cache) sweep(seen uint64) {
	c.mu.Lock()
	if len(c.writers) == 0 {
		c.sweeping = false
		c.mu.Unlock()
		return
	}
	if c.gen != seen {
		gen := c.gen
		time.AfterFunc(c.IdleTTL, func() { c.sweep(gen) })
		c.mu.Unlock()
		return
	}
	clear(c.writers)
	c.writers = nil
	c.sweeping = false
	c.mu.Unlock()
}

func (c *Cache) EvictNow() {
	c.mu.Lock()
	clear(c.writers)
	c.writers = nil
	c.mu.Unlock()
}
