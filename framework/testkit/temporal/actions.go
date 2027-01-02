package temporal

import (
	"math"
	"math/big"
	"math/rand"
	"slices"
)

// Generator produces a weighted tree of candidate actions valid in state S.
type Generator[S, A any] func(S) Tree[A]

// Branch pairs a relative weight with a subtree of candidate actions.
type Branch[A any] struct {
	Weight int
	Tree   Tree[A]
}

// Tree represents a weighted hierarchy of candidate actions.
type Tree[A any] struct {
	isLeaf   bool
	leaf     A
	branches []Branch[A]
}

// Empty returns an empty action tree that contributes zero weight.
func Empty[A any]() Tree[A] { return Tree[A]{} }

// Leaf returns a single-action tree.
func Leaf[A any](action A) Tree[A] {
	return Tree[A]{isLeaf: true, leaf: action}
}

// Leaves returns a uniformly weighted tree of actions.
func Leaves[A any](actions ...A) Tree[A] {
	if len(actions) == 0 {
		return Empty[A]()
	}
	bs := make([]Branch[A], len(actions))
	for i, a := range actions {
		bs[i] = Branch[A]{Weight: 1, Tree: Leaf(a)}
	}
	return Tree[A]{branches: bs}
}

// Branches combines subtrees with their relative weights. Subtrees with
// non-positive weight or no leaves are pruned automatically.
func Branches[A any](branches ...Branch[A]) Tree[A] {
	return Tree[A]{branches: slices.Clone(branches)}
}

// IsEmpty reports whether t contains no pickable leaf action.
func (t Tree[A]) IsEmpty() bool {
	if t.isLeaf {
		return false
	}
	for _, b := range t.branches {
		if b.Weight > 0 && !b.Tree.IsEmpty() {
			return false
		}
	}
	return true
}

// Pick selects one action from t proportionally to branch weights. Panics if
// rng is nil.
func (t Tree[A]) Pick(rng *rand.Rand) (A, bool) {
	if rng == nil {
		panic("temporal: Tree.Pick requires a non-nil *rand.Rand")
	}
	if t.isLeaf {
		return t.leaf, true
	}
	total, overflow := t.totalWeight()
	if overflow {
		return t.pickBig(rng)
	}
	if total == 0 {
		var zero A
		return zero, false
	}
	target := randUint64n(rng, total)
	for _, b := range t.branches {
		if b.Weight <= 0 || b.Tree.IsEmpty() {
			continue
		}
		w := uint64(b.Weight)
		if target < w {
			return b.Tree.Pick(rng)
		}
		target -= w
	}
	var zero A
	return zero, false
}

func (t Tree[A]) totalWeight() (uint64, bool) {
	var total uint64
	for _, b := range t.branches {
		if b.Weight <= 0 || b.Tree.IsEmpty() {
			continue
		}
		w := uint64(b.Weight)
		if w > math.MaxUint64-total {
			return 0, true
		}
		total += w
	}
	return total, false
}

func (t Tree[A]) pickBig(rng *rand.Rand) (A, bool) {
	total := new(big.Int)
	for _, b := range t.branches {
		if b.Weight > 0 && !b.Tree.IsEmpty() {
			total.Add(total, big.NewInt(int64(b.Weight)))
		}
	}
	if total.Sign() <= 0 {
		var zero A
		return zero, false
	}
	target := new(big.Int).Rand(rng, total)
	for _, b := range t.branches {
		if b.Weight <= 0 || b.Tree.IsEmpty() {
			continue
		}
		w := big.NewInt(int64(b.Weight))
		if target.Cmp(w) < 0 {
			return b.Tree.Pick(rng)
		}
		target.Sub(target, w)
	}
	var zero A
	return zero, false
}

func randUint64n(rng *rand.Rand, n uint64) uint64 {
	if n <= 1 {
		return 0
	}
	if n <= math.MaxInt64 {
		return uint64(rng.Int63n(int64(n)))
	}
	limit := math.MaxUint64 - (math.MaxUint64 % n)
	for {
		v := rng.Uint64()
		if v < limit {
			return v % n
		}
	}
}

// Filter returns a tree keeping only leaves that satisfy pred, preserving weights.
func (t Tree[A]) Filter(pred func(A) bool) Tree[A] {
	if pred == nil {
		return t
	}
	if t.isLeaf {
		if pred(t.leaf) {
			return t
		}
		return Empty[A]()
	}
	out := make([]Branch[A], 0, len(t.branches))
	for _, b := range t.branches {
		if b.Weight <= 0 {
			continue
		}
		sub := b.Tree.Filter(pred)
		if !sub.IsEmpty() {
			out = append(out, Branch[A]{Weight: b.Weight, Tree: sub})
		}
	}
	return Tree[A]{branches: out}
}

// Map transforms each leaf in t using fn, preserving weights.
func MapTree[A, B any](t Tree[A], fn func(A) B) Tree[B] {
	if fn == nil {
		return Empty[B]()
	}
	if t.isLeaf {
		return Leaf(fn(t.leaf))
	}
	out := make([]Branch[B], 0, len(t.branches))
	for _, b := range t.branches {
		if b.Weight <= 0 {
			continue
		}
		sub := MapTree(b.Tree, fn)
		if !sub.IsEmpty() {
			out = append(out, Branch[B]{Weight: b.Weight, Tree: sub})
		}
	}
	return Tree[B]{branches: out}
}

// WeightedEntry pairs a relative weight with a [Generator].
type WeightedEntry[S, A any] struct {
	Weight    int
	Generator Generator[S, A]
}

// Weighted combines multiple action generators with relative weights.
func Weighted[S, A any](entries ...WeightedEntry[S, A]) Generator[S, A] {
	cloned := slices.Clone(entries)
	return func(st S) Tree[A] {
		bs := make([]Branch[A], 0, len(cloned))
		for _, e := range cloned {
			if e.Weight <= 0 || e.Generator == nil {
				continue
			}
			sub := e.Generator(st)
			if !sub.IsEmpty() {
				bs = append(bs, Branch[A]{Weight: e.Weight, Tree: sub})
			}
		}
		return Branches(bs...)
	}
}

// When enables gen only while cond(state) returns true.
func When[S, A any](cond func(S) bool, gen Generator[S, A]) Generator[S, A] {
	return func(st S) Tree[A] {
		if cond == nil || gen == nil || !cond(st) {
			return Empty[A]()
		}
		return gen(st)
	}
}

// FilterGenerator restricts actions produced by gen to those matching pred.
func FilterGenerator[S, A any](gen Generator[S, A], pred func(A) bool) Generator[S, A] {
	return func(st S) Tree[A] {
		if gen == nil {
			return Empty[A]()
		}
		if pred == nil {
			return gen(st)
		}
		return gen(st).Filter(pred)
	}
}
