package expiryheap

import (
	"math/rand/v2"
	"testing"
	"time"
)

type item struct {
	at   time.Time
	slot int
}

func (i *item) Deadline() time.Time { return i.at }
func (i *item) Slot() *int          { return &i.slot }

func TestHeapKeepsOrderAndSlots(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	base := time.Unix(0, 0)
	newItem := func() *item { return &item{at: base.Add(time.Duration(r.IntN(1000)) * time.Second), slot: -1} }
	var h Heap[*item]
	var live []*item
	check := func(step int) {
		t.Helper()
		es := h.Entries()
		if len(es) != len(live) {
			t.Fatalf("step %d: heap holds %d, want %d", step, len(es), len(live))
		}
		for i, e := range es {
			if e.slot != i {
				t.Fatalf("step %d: entry at %d has slot %d", step, i, e.slot)
			}
			if i > 0 && e.at.Before(es[(i-1)/2].at) {
				t.Fatalf("step %d: entry %d is due before its parent", step, i)
			}
		}
	}
	for step := range 2000 {
		switch op := r.IntN(5); {
		case op < 2 || len(live) == 0:
			e := newItem()
			h.Push(e)
			live = append(live, e)
		case op == 2:
			k := r.IntN(len(live))
			gone := live[k]
			h.Remove(gone)
			live = append(live[:k], live[k+1:]...)
			if gone.slot != -1 {
				t.Fatalf("step %d: removed entry kept slot %d", step, gone.slot)
			}
			h.Remove(gone)
		case op == 3:
			e := live[r.IntN(len(live))]
			e.at = base.Add(time.Duration(r.IntN(1000)) * time.Second)
			h.Fix(e)
		default:
			k := r.IntN(len(live))
			old, e := live[k], newItem()
			h.Replace(old, e)
			live[k] = e
			if old.slot != -1 {
				t.Fatalf("step %d: replaced entry kept slot %d", step, old.slot)
			}
		}
		check(step)
		if m, ok := h.Min(); ok {
			for _, e := range live {
				if e.at.Before(m.at) {
					t.Fatalf("step %d: Min is due at %v, %v is earlier", step, m.at, e.at)
				}
			}
		}
	}
}

func TestHeapDrain(t *testing.T) {
	base := time.Unix(1000, 0)
	var h Heap[*item]
	a := &item{at: base.Add(1 * time.Second), slot: -1}
	b := &item{at: base.Add(2 * time.Second), slot: -1}
	c := &item{at: base.Add(5 * time.Second), slot: -1}
	h.Push(c)
	h.Push(a)
	h.Push(b)

	now := base.Add(2 * time.Second)
	var drained []*item
	checks := 0
	h.Drain(
		func(e *item) bool {
			checks++
			return !now.Before(e.at)
		},
		func(e *item) {
			drained = append(drained, e)
			h.Remove(e)
		},
	)
	if len(drained) != 2 || drained[0] != a || drained[1] != b {
		t.Fatalf("drained = %v, want [a, b]", drained)
	}
	if a.slot != -1 || b.slot != -1 || c.slot != 0 || h.Len() != 1 {
		t.Fatalf("unexpected post-drain state: slots=(%d,%d,%d) len=%d", a.slot, b.slot, c.slot, h.Len())
	}
	if checks != 3 {
		t.Fatalf("checks = %d, want 3 (2 expired + 1 live stop)", checks)
	}

	// Drain must pop entries itself even when onRemove does not call h.Remove (or is nil).
	var h2 Heap[*item]
	x := &item{at: base.Add(1 * time.Second), slot: -1}
	y := &item{at: base.Add(2 * time.Second), slot: -1}
	h2.Push(x)
	h2.Push(y)
	seen := 0
	h2.Drain(func(e *item) bool { return !e.at.After(now) }, func(*item) { seen++ })
	if seen != 2 || h2.Len() != 0 || x.slot != -1 || y.slot != -1 {
		t.Fatalf("Drain without Remove in callback: seen=%d len=%d slots=(%d,%d)", seen, h2.Len(), x.slot, y.slot)
	}
	h2.Push(x)
	h2.Drain(nil, nil)
	if h2.Len() != 1 || x.slot != 0 {
		t.Fatalf("Drain with nil predicate: len=%d slot=%d", h2.Len(), x.slot)
	}
	h2.Drain(func(*item) bool { return true }, nil)
	if h2.Len() != 0 || x.slot != -1 {
		t.Fatalf("Drain with nil callback: len=%d slot=%d", h2.Len(), x.slot)
	}
}
