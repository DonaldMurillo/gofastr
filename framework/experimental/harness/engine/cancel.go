package engine

import "context"

// CancelTree is a tree of cancellable contexts: cancelling a node cancels its descendants.
type CancelTree struct {
	root   context.Context
	cancel context.CancelCauseFunc
}

// NewCancelTree returns a root CancelTree bound to parent.
func NewCancelTree(parent context.Context) *CancelTree {
	ctx, cancel := context.WithCancelCause(parent)
	return &CancelTree{root: ctx, cancel: cancel}
}

// Context returns the context tied to this node.
func (t *CancelTree) Context() context.Context { return t.root }

// Child returns a child node cancelled with this node whose own cancellation does not reach parent or siblings.
func (t *CancelTree) Child() *CancelTree { return NewCancelTree(t.root) }

// Cancel cancels this node and all descendants with cause.
func (t *CancelTree) Cancel(cause error) { t.cancel(cause) }

// Cause returns the reason this node was cancelled, or nil.
func (t *CancelTree) Cause() error { return context.Cause(t.root) }
