// Package txqueue gives framework packages once-keys, release hooks and
// slots on a db.CommitQueue; package db registers its adapter from init.
package txqueue

// Owner names one user of keys and slots; its byte keeps addresses distinct.
type Owner struct{ _ byte }

// Key is a comparable once-key: an owner and a text.
type Key struct {
	Owner *Owner
	Text  string
}

// Queue is what a commit queue offers through the bridge.
type Queue interface {
	// AddOnce queues fn unless the queue holds key or max keys already.
	AddOnce(key Key, max int, fn func()) bool
	// OnRelease runs fn with the parent queue once this savepoint is released.
	OnRelease(fn func(parent Queue)) bool
	// Slot returns owner's value on this queue, made by mk the first time.
	Slot(owner *Owner, mk func() any) any
	// TxSlot returns owner's value on the transaction's outermost queue.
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
