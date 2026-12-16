package db

import (
	"container/list"
	"context"
	"database/sql"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"weak"
)

// maxCachedSQL is the longest SQL text the cache keeps; longer text runs
// directly.
const maxCachedSQL = 64 << 10

// StmtCache is a bounded LRU of prepared statements for one *sql.DB, keyed
// by SQL text alone. A nil *StmtCache is a disabled cache: every method is
// a no-op and On returns its argument.
type StmtCache struct {
	pool *sql.DB
	max  int

	mu      sync.Mutex
	byQuery map[string]*stmtEntry
	lru     list.List // front is most recently used
	closed  bool

	hits, misses, prepares, evictions atomic.Uint64
	self                              weak.Pointer[StmtCache]
}

// StmtCacheStats is a snapshot of a cache's counters. Prepares counts the
// prepares the cache asked for; database/sql also prepares a cached
// statement once on each pool connection that first runs it.
type StmtCacheStats struct {
	Hits, Misses, Prepares, Evictions uint64
	Len                               int
}

type stmtEntry struct {
	query   string
	stmt    *sql.Stmt // nil when the driver refused to prepare the text
	refs    int
	retired bool
	elem    *list.Element
}

// caches maps a pool to its attached cache. Both sides are weak, so the
// registry keeps neither the pool nor the cache alive.
var caches sync.Map // weak.Pointer[sql.DB] -> weak.Pointer[StmtCache]

// NewStmtCache attaches a cache of up to size statements to pool, closing
// any cache attached before it, and returns it. The cache stays attached
// until Close or until the returned value is unreachable. A size below one
// or a nil pool returns nil.
func NewStmtCache(pool *sql.DB, size int) *StmtCache {
	if pool == nil || size < 1 {
		return nil
	}
	c := &StmtCache{pool: pool, max: size, byQuery: map[string]*stmtEntry{}}
	c.self = weak.Make(c)
	key := weak.Make(pool)
	if prev, loaded := caches.Swap(key, c.self); loaded {
		if old := prev.(weak.Pointer[StmtCache]).Value(); old != nil {
			_ = old.Close()
		}
	}
	runtime.AddCleanup(c, func(self weak.Pointer[StmtCache]) {
		caches.CompareAndDelete(key, self)
	}, c.self)
	return c
}

// StmtCacheFor returns the cache attached to pool, or nil.
func StmtCacheFor(pool *sql.DB) *StmtCache {
	if pool == nil {
		return nil
	}
	v, ok := caches.Load(weak.Make(pool))
	if !ok {
		return nil
	}
	return v.(weak.Pointer[StmtCache]).Value()
}

// On returns an Executor that runs ex's statements through the cache when
// ex is the cache's pool or a transaction, and ex itself otherwise.
func (c *StmtCache) On(ex Executor) Executor {
	if c == nil {
		return ex
	}
	switch v := ex.(type) {
	case *sql.DB:
		if v == c.pool {
			return cachedExec{c: c}
		}
	case *sql.Tx:
		if v != nil {
			return cachedExec{c: c, tx: v}
		}
	}
	return ex
}

// Stats returns the cache's counters.
func (c *StmtCache) Stats() StmtCacheStats {
	if c == nil {
		return StmtCacheStats{}
	}
	c.mu.Lock()
	n := c.lru.Len()
	c.mu.Unlock()
	return StmtCacheStats{
		Hits: c.hits.Load(), Misses: c.misses.Load(),
		Prepares: c.prepares.Load(), Evictions: c.evictions.Load(), Len: n,
	}
}

// Reset drops every statement, for use after the schema changes.
// Statements in use close when their last caller finishes.
func (c *StmtCache) Reset() {
	if c == nil {
		return
	}
	c.mu.Lock()
	idle := c.dropAllLocked()
	c.mu.Unlock()
	closeEntries(idle)
}

// Close drops every statement and detaches the cache from its pool; later
// calls through it run directly.
func (c *StmtCache) Close() error {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	c.closed = true
	idle := c.dropAllLocked()
	c.mu.Unlock()
	closeEntries(idle)
	caches.CompareAndDelete(weak.Make(c.pool), c.self)
	return nil
}

func (c *StmtCache) dropAllLocked() []*stmtEntry {
	var idle []*stmtEntry
	for el := c.lru.Front(); el != nil; el = c.lru.Front() {
		e := el.Value.(*stmtEntry)
		c.detachLocked(e)
		if e.refs == 0 {
			idle = append(idle, e)
		}
	}
	return idle
}

func (c *StmtCache) detachLocked(e *stmtEntry) {
	c.lru.Remove(e.elem)
	delete(c.byQuery, e.query)
	e.retired = true
	c.evictions.Add(1)
}

func closeEntries(es []*stmtEntry) {
	for _, e := range es {
		if e.stmt != nil {
			_ = e.stmt.Close()
		}
	}
}

// lease returns the entry for query with a reference held, preparing it on
// the pool when it is missing and the caller holds no transaction. A nil
// entry means run the statement directly.
func (c *StmtCache) lease(ctx context.Context, query string, inTx bool) *stmtEntry {
	if len(query) > maxCachedSQL {
		return nil
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil
	}
	if e := c.byQuery[query]; e != nil {
		e.refs++
		c.lru.MoveToFront(e.elem)
		c.mu.Unlock()
		c.hits.Add(1)
		return e
	}
	c.mu.Unlock()
	c.misses.Add(1)
	if inTx {
		c.warmAfterCommit(ctx, query)
		return nil
	}
	return c.prepare(ctx, query)
}

// warmAfterCommit queues a prepare for after the transaction commits.
// Preparing now could wait on a pool whose last free connection is the
// transaction's own. The transaction's queue holds the dedupe, so a
// rollback drops it with the queue.
func (c *StmtCache) warmAfterCommit(ctx context.Context, query string) {
	queue, ok := CommitQueueFromContext(ctx)
	if !ok || queue == nil {
		return
	}
	queue.addOnce(warmKey{c, query}, c.max, func() {
		if c.cached(query) {
			return
		}
		if st := c.pool.Stats(); st.MaxOpenConnections > 0 && st.InUse >= st.MaxOpenConnections {
			return
		}
		if e := c.prepare(context.WithoutCancel(ctx), query); e != nil {
			c.release(e)
		}
	})
}

type warmKey struct {
	c     *StmtCache
	query string
}

func (c *StmtCache) cached(query string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.byQuery[query] != nil
}

func (c *StmtCache) prepare(ctx context.Context, query string) *stmtEntry {
	st, err := c.pool.PrepareContext(ctx, query)
	c.prepares.Add(1)
	if err != nil {
		if ctx.Err() != nil {
			return nil
		}
		st = nil // remember the refusal and run this text directly from now on
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		if st != nil {
			_ = st.Close()
		}
		return nil
	}
	if e := c.byQuery[query]; e != nil {
		e.refs++
		c.lru.MoveToFront(e.elem)
		c.mu.Unlock()
		if st != nil {
			_ = st.Close()
		}
		return e
	}
	e := &stmtEntry{query: query, stmt: st, refs: 1}
	e.elem = c.lru.PushFront(e)
	c.byQuery[query] = e
	var idle []*stmtEntry
	for c.lru.Len() > c.max {
		old := c.lru.Back().Value.(*stmtEntry)
		c.detachLocked(old)
		if old.refs == 0 {
			idle = append(idle, old)
		}
	}
	c.mu.Unlock()
	closeEntries(idle)
	return e
}

func (c *StmtCache) release(e *stmtEntry) {
	c.mu.Lock()
	e.refs--
	done := e.retired && e.refs == 0
	c.mu.Unlock()
	if done && e.stmt != nil {
		_ = e.stmt.Close()
	}
}

// evict drops e after the database rejected its plan, closing it when no
// caller holds it; otherwise the last release closes it.
func (c *StmtCache) evict(e *stmtEntry) {
	c.mu.Lock()
	if c.byQuery[e.query] != e {
		c.mu.Unlock()
		return
	}
	c.detachLocked(e)
	idle := e.refs == 0
	c.mu.Unlock()
	if idle {
		closeEntries([]*stmtEntry{e})
	}
}

// stalePlan reports an error that means the prepared plan no longer fits
// the schema. Postgres raises it before running the statement.
func stalePlan(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "cached plan must not change result type") ||
		strings.Contains(msg, "database schema has changed")
}

type cachedExec struct {
	c  *StmtCache
	tx *sql.Tx // nil runs on the pool
}

func (x cachedExec) direct() Executor {
	if x.tx != nil {
		return x.tx
	}
	return x.c.pool
}

// run calls fn with the cached statement for query, bound to the
// transaction when there is one. fn keeps its own results, error included;
// the error it returns is read only to spot a stale plan. run reports false
// when query must run directly. Outside a transaction a stale plan is
// evicted and fn runs once more on a fresh prepare, replacing its results;
// inside one Postgres has already aborted the transaction, so the first
// results stand.
func (x cachedExec) run(ctx context.Context, query string, fn func(*sql.Stmt) error) bool {
	e := x.c.lease(ctx, query, x.tx != nil)
	if e == nil {
		return false
	}
	if e.stmt == nil {
		x.c.release(e)
		return false
	}
	if !stalePlan(x.call(ctx, e, fn)) {
		return true
	}
	x.c.evict(e)
	if x.tx != nil {
		return true
	}
	if e = x.c.prepare(ctx, query); e == nil {
		return true
	}
	if e.stmt == nil {
		x.c.release(e)
		return true
	}
	_ = x.call(ctx, e, fn) // fn has stored the retry's results
	return true
}

func (x cachedExec) call(ctx context.Context, e *stmtEntry, fn func(*sql.Stmt) error) error {
	defer x.c.release(e)
	if x.tx == nil {
		return fn(e.stmt)
	}
	st := x.tx.StmtContext(ctx, e.stmt)
	defer st.Close()
	return fn(st)
}

func (x cachedExec) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	var rows *sql.Rows
	var err error
	if !x.run(ctx, query, func(st *sql.Stmt) error {
		rows, err = st.QueryContext(ctx, args...)
		return err
	}) {
		return x.direct().QueryContext(ctx, query, args...)
	}
	return rows, err
}

func (x cachedExec) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	var row *sql.Row
	if !x.run(ctx, query, func(st *sql.Stmt) error {
		row = st.QueryRowContext(ctx, args...)
		return row.Err()
	}) {
		return x.direct().QueryRowContext(ctx, query, args...)
	}
	return row
}

func (x cachedExec) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	var res sql.Result
	var err error
	if !x.run(ctx, query, func(st *sql.Stmt) error {
		res, err = st.ExecContext(ctx, args...)
		return err
	}) {
		return x.direct().ExecContext(ctx, query, args...)
	}
	return res, err
}
