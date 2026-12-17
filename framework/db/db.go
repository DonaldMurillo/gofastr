// Package db holds the shared database seams: Executor, the transaction on the context, CommitQueue and InSavepoint.
package db

import (
	"context"
	"database/sql"
	"sync"

	"github.com/DonaldMurillo/gofastr/framework/internal/txqueue"
)

// Executor is satisfied by *sql.DB, *sql.Tx and wrappers that delegate to one.
type Executor interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

type txKey struct{}

// TxFromContext returns the ambient transaction, so a hook's queries commit or roll back with the write.
func TxFromContext(ctx context.Context) (*sql.Tx, bool) {
	tx, ok := ctx.Value(txKey{}).(*sql.Tx)
	return tx, ok && tx != nil
}

// WithTx attaches tx, preserving an existing commit queue only when the
// transaction is unchanged. A nil tx makes the ambient transaction absent.
func WithTx(ctx context.Context, tx *sql.Tx) context.Context {
	if current, _ := TxFromContext(ctx); current != tx {
		ctx = context.WithValue(ctx, commitQueueKey{}, nil)
	}
	return context.WithValue(ctx, txKey{}, tx)
}

// WithoutTx hides the ambient transaction and its commit queue, for a goroutine that runs beside its owner.
func WithoutTx(ctx context.Context) context.Context {
	ctx = context.WithValue(ctx, txKey{}, nil)
	return context.WithValue(ctx, commitQueueKey{}, nil)
}

// Beginner is satisfied by *sql.DB and not by *sql.Tx.
type Beginner interface {
	BeginTx(ctx context.Context, opts *sql.TxOptions) (*sql.Tx, error)
}

// CommitQueue holds work to run only after its transaction commits.
type CommitQueue struct {
	mu      sync.Mutex
	work    []queued
	drained bool
	once    map[txqueue.Key]struct{}
	// into is the queue a released savepoint's queue merged into; later
	// work goes there.
	into *CommitQueue
	// root is the transaction's outermost queue, which holds its
	// transaction-wide slots; nil on the outermost queue itself.
	root      *CommitQueue
	slots     map[*txqueue.Owner]any
	onRelease []func(parent *CommitQueue)
}

// queued is one piece of after-commit work; keyed work carries its once
// key and the bound it was queued under, so a merge can dedupe it.
type queued struct {
	fn    func()
	keyed bool
	key   txqueue.Key
	max   int
}

func init() {
	txqueue.Register(func(queue any) (txqueue.Queue, bool) {
		q, ok := queue.(*CommitQueue)
		return seamQueue{q}, ok && q != nil
	})
}

// seamQueue offers a queue's keys and slots to framework packages through
// txqueue, keeping them off CommitQueue's public methods.
type seamQueue struct{ q *CommitQueue }

func (s seamQueue) AddOnce(key txqueue.Key, max int, fn func()) bool {
	return s.q.addOnce(key, max, fn)
}

func (s seamQueue) OnRelease(fn func(parent txqueue.Queue)) bool {
	return s.q.addOnRelease(func(parent *CommitQueue) { fn(seamQueue{parent}) })
}

func (s seamQueue) Slot(owner *txqueue.Owner, mk func() any) any { return s.q.slot(owner, mk) }

func (s seamQueue) TxSlot(owner *txqueue.Owner, mk func() any) any {
	r := s.q
	if r.root != nil {
		r = r.root
	}
	return r.slot(owner, mk)
}

// addOnRelease registers fn to run when this savepoint queue merges into
// its parent; false on an outermost queue, which is never released. A
// queue already released acts as its parent.
func (q *CommitQueue) addOnRelease(fn func(parent *CommitQueue)) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.into != nil {
		return q.into.addOnRelease(fn)
	}
	if q.root == nil {
		return false
	}
	q.onRelease = append(q.onRelease, fn)
	return true
}

// Add queues fn, or runs it at once when the queue has already drained; safe for concurrent use.
func (q *CommitQueue) Add(fn func()) {
	if q.enqueue(queued{fn: fn}) == runNow {
		fn()
	}
}

// addOnce queues fn under key unless this queue already holds key or max
// keys; it reports whether fn was queued or run. Keys live on the queue, so
// work a rollback discards frees its keys too.
func (q *CommitQueue) addOnce(key txqueue.Key, max int, fn func()) bool {
	switch q.enqueue(queued{fn: fn, keyed: true, key: key, max: max}) {
	case dropped:
		return false
	case runNow:
		fn()
	}
	return true
}

type enqueued int

const (
	queuedUp enqueued = iota
	dropped           // keyed work whose key is held or past its bound
	runNow            // the queue drained; the caller runs the work
)

// enqueue appends w, following a merge, unless the queue has drained or w
// is keyed work its key or bound refuses.
func (q *CommitQueue) enqueue(w queued) enqueued {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.into != nil {
		return q.into.enqueue(w)
	}
	if q.drained {
		return runNow
	}
	if w.keyed && !q.claimLocked(w.key, w.max) {
		return dropped
	}
	q.work = append(q.work, w)
	return queuedUp
}

func (q *CommitQueue) claimLocked(key txqueue.Key, max int) bool {
	if _, dup := q.once[key]; dup || len(q.once) >= max {
		return false
	}
	if q.once == nil {
		q.once = map[txqueue.Key]struct{}{}
	}
	q.once[key] = struct{}{}
	return true
}

// mergeInto moves a released savepoint's work into parent, in order,
// dropping keyed work whose key parent holds or that passes its bound.
func (q *CommitQueue) mergeInto(parent *CommitQueue) {
	q.mu.Lock()
	work := q.work
	hooks := q.onRelease
	q.work, q.onRelease = nil, nil
	q.into = parent
	q.mu.Unlock()
	for _, fn := range hooks {
		fn(parent)
	}
	for _, w := range work {
		if parent.enqueue(w) == runNow {
			w.fn()
		}
	}
}

// slot returns owner's value on this queue, made by mk the first time; a
// queue already released returns its parent's.
func (q *CommitQueue) slot(owner *txqueue.Owner, mk func() any) any {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.into != nil {
		return q.into.slot(owner, mk)
	}
	if v, ok := q.slots[owner]; ok {
		return v
	}
	if q.slots == nil {
		q.slots = map[*txqueue.Owner]any{}
	}
	v := mk()
	q.slots[owner] = v
	return v
}

// RunAfterCommit runs the queued work once, in Add order. Call it only after Commit succeeds.
// If callbacks panic, it finishes the queue and propagates the first panic.
func (q *CommitQueue) RunAfterCommit() {
	q.mu.Lock()
	work := q.work
	q.work = nil
	q.drained = true
	q.mu.Unlock()
	// Let the first panic unwind with its original stack.
	defer func() {
		for _, w := range work {
			runAfterPanic(w.fn)
		}
	}()
	for len(work) > 0 {
		fn := work[0].fn
		work = work[1:]
		fn()
	}
}

func runAfterPanic(fn func()) {
	defer func() { _ = recover() }()
	fn()
}

type commitQueueKey struct{}

// WithTxQueue returns ctx carrying tx and a fresh CommitQueue, and the queue for the owner to drain.
func WithTxQueue(ctx context.Context, tx *sql.Tx) (context.Context, *CommitQueue) {
	q := &CommitQueue{}
	return context.WithValue(WithTx(ctx, tx), commitQueueKey{}, q), q
}

// CommitQueueFromContext returns the ambient transaction's queue; bare WithTx on a ctx without one leaves none.
func CommitQueueFromContext(ctx context.Context) (*CommitQueue, bool) {
	q, ok := ctx.Value(commitQueueKey{}).(*CommitQueue)
	return q, ok
}
