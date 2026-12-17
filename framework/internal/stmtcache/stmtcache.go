// Package stmtcache keeps an App's prepared statements: a bounded LRU of
// *sql.Stmt keyed by SQL text, owned by one App and handed to its CRUD
// handlers.
package stmtcache

import (
	"container/list"
	"context"
	"database/sql"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/DonaldMurillo/gofastr/framework/db"
	"github.com/DonaldMurillo/gofastr/framework/internal/txqueue"
)

// maxCachedSQL is the longest SQL text the cache keeps; longer text runs
// directly.
const maxCachedSQL = 64 << 10

// warmTimeout bounds a prepare queued to run after a commit.
var warmTimeout = 2 * time.Second

// Cache is a bounded LRU of prepared statements for one *sql.DB. A nil
// *Cache is off: every method is a no-op and On returns its argument.
type Cache struct {
	pool *sql.DB
	max  int

	mu      sync.Mutex
	byQuery map[string]*entry
	lru     list.List // front is most recently used
	closed  bool

	hits, misses, prepares, evictions atomic.Uint64

	// owner keys the cache's warm-ups and transaction statements on a
	// commit queue.
	owner txqueue.Owner
}

// Stats is a snapshot of a cache's counters. Prepares counts the prepares
// the cache asked for; database/sql also prepares a cached statement once
// on each pool connection that first runs it.
type Stats struct {
	Hits, Misses, Prepares, Evictions uint64
	Len                               int
}

type entry struct {
	query   string
	stmt    *sql.Stmt // nil when the driver refuses to prepare the text
	refs    int
	retired bool
	elem    *list.Element
}

var bindHandler func(handler any, c *Cache)

// RegisterHandlerBinder installs the function Bind calls; package crud
// registers one from init that sets a CrudHandler's cache.
func RegisterHandlerBinder(fn func(handler any, c *Cache)) { bindHandler = fn }

// Bind hands c to a CRUD handler, so the framework can wire a handler's
// cache without a public method that takes this package's type.
func Bind(handler any, c *Cache) {
	if bindHandler != nil {
		bindHandler(handler, c)
	}
}

// New returns a cache of up to size statements on pool, or nil for a size
// below one or a nil pool.
func New(pool *sql.DB, size int) *Cache {
	if pool == nil || size < 1 {
		return nil
	}
	return &Cache{pool: pool, max: size, byQuery: map[string]*entry{}}
}

// On returns an Executor that runs ex's statements through the cache when
// ex is the cache's pool or a transaction, and ex itself otherwise.
func (c *Cache) On(ex db.Executor) db.Executor {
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
func (c *Cache) Stats() Stats {
	if c == nil {
		return Stats{}
	}
	c.mu.Lock()
	n := c.lru.Len()
	c.mu.Unlock()
	return Stats{
		Hits: c.hits.Load(), Misses: c.misses.Load(),
		Prepares: c.prepares.Load(), Evictions: c.evictions.Load(), Len: n,
	}
}

// Reset drops every statement, for use after the schema changes.
// Statements in use close when their last caller finishes.
func (c *Cache) Reset() {
	if c == nil {
		return
	}
	c.mu.Lock()
	idle := c.dropAllLocked()
	c.mu.Unlock()
	closeEntries(idle)
}

// Close drops every statement; later calls through the cache run directly.
func (c *Cache) Close() error {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	c.closed = true
	idle := c.dropAllLocked()
	c.mu.Unlock()
	closeEntries(idle)
	return nil
}

func (c *Cache) dropAllLocked() []*entry {
	var idle []*entry
	for el := c.lru.Front(); el != nil; el = c.lru.Front() {
		e := el.Value.(*entry)
		c.detachLocked(e)
		if e.refs == 0 {
			idle = append(idle, e)
		}
	}
	return idle
}

func (c *Cache) detachLocked(e *entry) {
	c.lru.Remove(e.elem)
	delete(c.byQuery, e.query)
	e.retired = true
	c.evictions.Add(1)
}

func closeEntries(es []*entry) {
	for _, e := range es {
		if e.stmt != nil {
			_ = e.stmt.Close()
		}
	}
}

// outcome says how run handled a call.
type outcome int

const (
	served  outcome = iota // the cached statement ran
	direct                 // run the text directly
	refused                // the driver refused to prepare it; run it directly
)

// lease returns the entry for query with a reference held, preparing it on
// the pool when it is missing and the caller holds no transaction.
func (c *Cache) lease(ctx context.Context, query string, inTx bool) (*entry, outcome) {
	if len(query) > maxCachedSQL {
		return nil, direct
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil, direct
	}
	if e := c.byQuery[query]; e != nil {
		e.refs++
		c.lru.MoveToFront(e.elem)
		c.mu.Unlock()
		c.hits.Add(1)
		return e, served
	}
	c.mu.Unlock()
	c.misses.Add(1)
	if inTx {
		c.warmAfterCommit(ctx, query)
		return nil, direct
	}
	e, err := c.prepare(ctx, query)
	if err != nil && ctx.Err() == nil && !transient(err) {
		return nil, refused
	}
	if e == nil {
		return nil, direct
	}
	return e, served
}

// transient reports a prepare error that a later try can pass.
func transient(err error) bool {
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "busy") || strings.Contains(msg, "locked")
}

// warmAfterCommit queues a prepare for after the transaction commits.
// Preparing now could wait on a pool whose last free connection is the
// transaction's own. The transaction's queue holds the dedupe, so a
// rollback drops it with the queue.
func (c *Cache) warmAfterCommit(ctx context.Context, query string) {
	queue, ok := c.queueOf(ctx)
	if !ok {
		return
	}
	queue.AddOnce(txqueue.Key{Owner: &c.owner, Text: query}, c.max, func() {
		if c.cached(query) {
			return
		}
		if st := c.pool.Stats(); st.MaxOpenConnections > 0 && st.InUse >= st.MaxOpenConnections {
			return
		}
		wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), warmTimeout)
		defer cancel()
		e, err := c.prepare(wctx, query)
		if err != nil || e == nil {
			return // failed or closed; the next miss tries again
		}
		c.release(e)
	})
}

// queueOf is the commit queue ctx carries, through the seam.
func (c *Cache) queueOf(ctx context.Context) (txqueue.Queue, bool) {
	queue, ok := db.CommitQueueFromContext(ctx)
	if !ok || queue == nil {
		return nil, false
	}
	return txqueue.Of(queue)
}

// txStmts are the transaction-bound statements one transaction has made
// from the cache, kept on its outermost commit queue so they live and die
// with it. database/sql keeps every Tx.StmtContext result until the
// transaction ends, so the set reuses them, and made, which a dropped
// binding does not give back, stops the transaction at the cache's size.
type txStmts struct {
	mu   sync.Mutex
	m    map[txStmtKey]*sql.Stmt
	made int
}

type txStmtKey struct {
	tx *sql.Tx
	st *sql.Stmt
}

// txSet is the transaction's bound statements, on ctx's commit queue.
func (c *Cache) txSet(ctx context.Context) (*txStmts, bool) {
	queue, ok := c.queueOf(ctx)
	if !ok {
		return nil, false
	}
	return queue.TxSlot(&c.owner, func() any { return &txStmts{m: map[txStmtKey]*sql.Stmt{}} }).(*txStmts), true
}

// txStmt returns st bound to tx, made once per transaction, or nil when
// ctx carries no commit queue or the transaction has made the cache's size
// of them already; the caller then runs the text directly.
func (c *Cache) txStmt(ctx context.Context, tx *sql.Tx, st *sql.Stmt) *sql.Stmt {
	set, ok := c.txSet(ctx)
	if !ok {
		return nil
	}
	key := txStmtKey{tx, st}
	set.mu.Lock()
	defer set.mu.Unlock()
	if bound, ok := set.m[key]; ok {
		return bound
	}
	if set.made >= c.max {
		return nil
	}
	set.made++
	bound := tx.StmtContext(ctx, st)
	if ctx.Err() == nil {
		set.m[key] = bound
	}
	return bound
}

// unbind drops tx's binding of st after a call through it failed. A
// binding whose prepare failed returns that error on every call, and
// database/sql reports it the same way as a failed query, so any error
// drops the binding and the next call binds again.
func (c *Cache) unbind(ctx context.Context, tx *sql.Tx, st *sql.Stmt) {
	set, ok := c.txSet(ctx)
	if !ok {
		return
	}
	set.mu.Lock()
	defer set.mu.Unlock()
	delete(set.m, txStmtKey{tx, st})
}

func (c *Cache) cached(query string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.byQuery[query] != nil
}

// prepare compiles query on the pool and caches it with one reference held.
func (c *Cache) prepare(ctx context.Context, query string) (*entry, error) {
	st, err := c.pool.PrepareContext(ctx, query)
	c.prepares.Add(1)
	if err != nil {
		return nil, err
	}
	return c.insert(query, st), nil
}

// rememberRefusal caches a text the driver refuses to prepare and that ran
// directly without error, so later calls skip the prepare.
func (c *Cache) rememberRefusal(query string) {
	if e := c.insert(query, nil); e != nil {
		c.release(e)
	}
}

// insert caches st under query with one reference held, evicting past the
// bound. An entry already there wins and st closes.
func (c *Cache) insert(query string, st *sql.Stmt) *entry {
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
	e := &entry{query: query, stmt: st, refs: 1}
	e.elem = c.lru.PushFront(e)
	c.byQuery[query] = e
	var idle []*entry
	for c.lru.Len() > c.max {
		old := c.lru.Back().Value.(*entry)
		c.detachLocked(old)
		if old.refs == 0 {
			idle = append(idle, old)
		}
	}
	c.mu.Unlock()
	closeEntries(idle)
	return e
}

func (c *Cache) release(e *entry) {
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
func (c *Cache) evict(e *entry) {
	c.mu.Lock()
	if c.byQuery[e.query] != e {
		c.mu.Unlock()
		return
	}
	c.detachLocked(e)
	idle := e.refs == 0
	c.mu.Unlock()
	if idle {
		closeEntries([]*entry{e})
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

// foreignTx reports database/sql refusing a statement of one pool on
// another pool's transaction.
func foreignTx(err error) bool {
	return err != nil && strings.Contains(err.Error(), "statement from different database")
}

type cachedExec struct {
	c  *Cache
	tx *sql.Tx // nil runs on the pool
}

func (x cachedExec) direct() db.Executor {
	if x.tx != nil {
		return x.tx
	}
	return x.c.pool
}

// run calls fn with the cached statement for query, bound to the
// transaction when there is one. fn keeps its own results, error included;
// the error it returns is read only to drop a failed transaction binding
// and to spot a stale plan or a foreign transaction. Outside a transaction a stale plan is evicted and fn runs
// once more on a fresh prepare, replacing its results; inside one Postgres
// has already aborted the transaction, so the first results stand.
func (x cachedExec) run(ctx context.Context, query string, fn func(*sql.Stmt) error) outcome {
	e, how := x.c.lease(ctx, query, x.tx != nil)
	if e == nil {
		return how
	}
	pooled := e.stmt
	st := pooled
	if st != nil && x.tx != nil {
		st = x.c.txStmt(ctx, x.tx, st)
	}
	if st == nil {
		x.c.release(e)
		return direct
	}
	err := x.call(e, st, fn)
	if err != nil && x.tx != nil {
		x.c.unbind(ctx, x.tx, pooled)
	}
	if x.tx != nil && foreignTx(err) {
		return direct
	}
	if !stalePlan(err) {
		return served
	}
	x.c.evict(e)
	if x.tx != nil {
		return served
	}
	e, err = x.c.prepare(ctx, query)
	if err != nil || e == nil {
		return served // failed or closed; the stale call's results stand
	}
	_ = x.call(e, e.stmt, fn) // fn has stored the retry's results
	return served
}

// call runs fn on st, the entry's statement or its transaction-bound
// form, holding the entry until fn returns.
func (x cachedExec) call(e *entry, st *sql.Stmt, fn func(*sql.Stmt) error) error {
	defer x.c.release(e)
	return fn(st)
}

// do runs query through the cache, or directly when run says to. A text
// the driver refused to prepare is remembered only once a direct run of it
// succeeds, so an error that can clear, like a table not created yet, is
// not.
func (x cachedExec) do(ctx context.Context, query string, cached func(*sql.Stmt) error, run func(db.Executor) error) {
	switch x.run(ctx, query, cached) {
	case served:
	case refused:
		if run(x.direct()) == nil {
			x.c.rememberRefusal(query)
		}
	default:
		_ = run(x.direct()) // run has stored its results
	}
}

func (x cachedExec) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	var rows *sql.Rows
	var err error
	x.do(ctx, query, func(st *sql.Stmt) error {
		rows, err = st.QueryContext(ctx, args...)
		return err
	}, func(ex db.Executor) error {
		rows, err = ex.QueryContext(ctx, query, args...)
		return err
	})
	return rows, err
}

func (x cachedExec) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	var row *sql.Row
	x.do(ctx, query, func(st *sql.Stmt) error {
		row = st.QueryRowContext(ctx, args...)
		return row.Err()
	}, func(ex db.Executor) error {
		row = ex.QueryRowContext(ctx, query, args...)
		return row.Err()
	})
	return row
}

func (x cachedExec) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	var res sql.Result
	var err error
	x.do(ctx, query, func(st *sql.Stmt) error {
		res, err = st.ExecContext(ctx, args...)
		return err
	}, func(ex db.Executor) error {
		res, err = ex.ExecContext(ctx, query, args...)
		return err
	})
	return res, err
}
