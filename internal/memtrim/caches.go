package memtrim

import (
	"sync"
	"sync/atomic"
	"time"
	"weak"
)

const defaultIdleTTL = 2 * time.Second

var (
	coldCachesMu sync.Mutex
	coldCaches   []func() bool
)

func RegisterColdCache(drop func() bool) {
	coldCachesMu.Lock()
	coldCaches = append(coldCaches, drop)
	coldCachesMu.Unlock()
}

func DropColdCaches() {
	coldCachesMu.Lock()
	list := coldCaches
	coldCaches = nil
	coldCachesMu.Unlock()

	alive := list[:0]
	for _, fn := range list {
		if fn() {
			alive = append(alive, fn)
		}
	}
	if len(alive) == 0 {
		return
	}
	coldCachesMu.Lock()
	coldCaches = append(alive, coldCaches...)
	coldCachesMu.Unlock()
}

type IdleCache[T any] struct {
	mu         sync.RWMutex
	val        *T
	timer      *time.Timer
	gen        uint64
	registered bool
	touched    atomic.Bool
}

func (c *IdleCache[T]) Get(load func() *T) *T {
	c.mu.RLock()
	v := c.val
	c.mu.RUnlock()
	if v != nil {
		if !c.touched.Load() {
			c.touched.Store(true)
		}
		return v
	}
	v, needReg := c.loadLocked(load)
	if needReg {
		wp := weak.Make(c)
		RegisterColdCache(func() bool {
			if cur := wp.Value(); cur != nil {
				cur.Drop()
				return true
			}
			return false
		})
	}
	return v
}

func (c *IdleCache[T]) loadLocked(load func() *T) (v *T, needReg bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.val != nil {
		return c.val, false
	}
	v = load()
	if v == nil {
		return nil, false
	}
	c.val = v
	c.gen++
	gen := c.gen
	c.touched.Store(false)
	c.timer = time.AfterFunc(defaultIdleTTL, func() { c.evictIfIdle(gen) })
	needReg = !c.registered
	c.registered = true
	return v, needReg
}

func (c *IdleCache[T]) Peek() *T {
	c.mu.RLock()
	v := c.val
	c.mu.RUnlock()
	if v != nil && !c.touched.Load() {
		c.touched.Store(true)
	}
	return v
}

func (c *IdleCache[T]) Drop() {
	c.mu.Lock()
	c.gen++
	if c.timer != nil {
		c.timer.Stop()
		c.timer = nil
	}
	c.val = nil
	c.mu.Unlock()
}

func (c *IdleCache[T]) evictIfIdle(gen uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.gen != gen || c.val == nil {
		return
	}
	if c.touched.Swap(false) {
		c.timer = time.AfterFunc(defaultIdleTTL, func() { c.evictIfIdle(gen) })
		return
	}
	c.val = nil
	c.timer = nil
}
