// Package expiryheap is a min-heap of entries by deadline that keeps each entry's position, -1 once it leaves.
package expiryheap

import (
	"container/heap"
	"time"
)

// Entry is a heap element: its deadline and the slot that holds its position.
type Entry interface {
	comparable
	Deadline() time.Time
	Slot() *int
}

// Heap orders entries by deadline, earliest first. The zero Heap is empty.
type Heap[E Entry] struct{ items []E }

// Len is the number of entries in the heap.
func (h *Heap[E]) Len() int { return len(h.items) }

// Min is the entry with the earliest deadline; ok is false when the heap is empty.
func (h *Heap[E]) Min() (e E, ok bool) {
	if len(h.items) == 0 {
		return e, false
	}
	return h.items[0], true
}

// Push adds e.
func (h *Heap[E]) Push(e E) { heap.Push((*order[E])(h), e) }

// Remove takes e out of the heap; an entry not in it is left alone.
func (h *Heap[E]) Remove(e E) {
	if i := *e.Slot(); i >= 0 && i < len(h.items) && h.items[i] == e {
		heap.Remove((*order[E])(h), i)
	}
}

// Fix restores the order after e's deadline changed.
func (h *Heap[E]) Fix(e E) {
	if i := *e.Slot(); i >= 0 && i < len(h.items) && h.items[i] == e {
		heap.Fix((*order[E])(h), i)
	}
}

// Replace puts e in old's place and reorders it; old leaves the heap.
func (h *Heap[E]) Replace(old, e E) {
	i := *old.Slot()
	if i < 0 || i >= len(h.items) || h.items[i] != old {
		h.Push(e)
		return
	}
	*old.Slot() = -1
	*e.Slot() = i
	h.items[i] = e
	heap.Fix((*order[E])(h), i)
}

// Entries is the heap's backing slice in heap order, for inspection only.
func (h *Heap[E]) Entries() []E { return h.items }

// Drain removes leading entries from h while expired returns true and invokes
// onRemove (when non-nil) for each removed entry.
func (h *Heap[E]) Drain(expired func(E) bool, onRemove func(E)) {
	if expired == nil {
		return
	}
	for e, ok := h.Min(); ok && expired(e); e, ok = h.Min() {
		h.Remove(e)
		if onRemove != nil {
			onRemove(e)
		}
	}
}

// Reset empties the heap without touching the entries' slots.
func (h *Heap[E]) Reset() { h.items = nil }

type order[E Entry] Heap[E]

func (o *order[E]) Len() int           { return len(o.items) }
func (o *order[E]) Less(i, j int) bool { return o.items[i].Deadline().Before(o.items[j].Deadline()) }

func (o *order[E]) Swap(i, j int) {
	o.items[i], o.items[j] = o.items[j], o.items[i]
	*o.items[i].Slot(), *o.items[j].Slot() = i, j
}

func (o *order[E]) Push(x any) {
	e := x.(E)
	*e.Slot() = len(o.items)
	o.items = append(o.items, e)
}

func (o *order[E]) Pop() any {
	last := len(o.items) - 1
	e := o.items[last]
	*e.Slot() = -1
	var zero E
	o.items[last] = zero
	o.items = o.items[:last]
	return e
}
