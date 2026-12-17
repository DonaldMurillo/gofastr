// Package txqueue lets framework packages keep per-transaction work and
// state on a db.CommitQueue without growing package db's public API:
// package db registers its adapter here from init, and the statement cache
// and live data hub call it.
package txqueue

// Owner names one user of a queue's keys and slots. Embed it and pass its
// address; it has a byte so two owners never share an address.
type Owner struct{ _ byte }

// Key is a comparable once-key: an owner and a text.
type Key struct {
	Owner *Owner
	Text  string
}

// Queue is what a commit queue offers through the bridge. A savepoint's
// queue that has been released acts as its parent from then on: work and
// keys go to the parent and a release hook runs at once with it, so nothing
// staged late is dropped. Its Slot stays its own, so a value taken just
// before the release is still the one its hook merges. A rolled-back
// savepoint's queue keeps whatever is staged on it and never runs it.
type Queue interface {
	// AddOnce queues fn unless the queue holds key or max keys already,
	// and reports whether fn was queued, or run at once on a drained
	// queue. When a savepoint is released its keyed work merges into the
	// parent queue, deduped against the parent's keys and under the bound
	// each was queued with; a rolled-back savepoint's work never does.
	AddOnce(key Key, max int, fn func()) bool
	// OnRelease runs fn with the parent queue when this savepoint's queue
	// is released into it, or before returning when it already was, never
	// on rollback. It reports false, and never runs fn, on a transaction's
	// outermost queue.
	OnRelease(fn func(parent Queue)) bool
	// Slot returns owner's value on this queue, made by mk the first time.
	Slot(owner *Owner, mk func() any) any
	// TxSlot returns owner's value on the transaction's outermost queue,
	// made by mk the first time; every savepoint queue shares it.
	TxSlot(owner *Owner, mk func() any) any
}

var adapt func(queue any) (Queue, bool)

// Register installs the adapter; package db calls it from init.
func Register(fn func(queue any) (Queue, bool)) { adapt = fn }

// Of adapts queue, false when it is not a commit queue.
func Of(queue any) (Queue, bool) {
	if adapt == nil || queue == nil {
		return nil, false
	}
	return adapt(queue)
}
