package temporal

import "math/rand"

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
	return Tree[A]{branches: branches}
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

// Pick selects one action from t proportionally to branch weights.
func (t Tree[A]) Pick(rng *rand.Rand) (A, bool) {
	if t.isLeaf {
		return t.leaf, true
	}
	total := 0
	for _, b := range t.branches {
		if b.Weight > 0 && !b.Tree.IsEmpty() {
			total += b.Weight
		}
	}
	if total == 0 {
		var zero A
		return zero, false
	}
	target := rng.Intn(total)
	for _, b := range t.branches {
		if b.Weight <= 0 || b.Tree.IsEmpty() {
			continue
		}
		if target < b.Weight {
			return b.Tree.Pick(rng)
		}
		target -= b.Weight
	}
	var zero A
	return zero, false
}

// Filter returns a tree keeping only leaves that satisfy pred, preserving weights.
func (t Tree[A]) Filter(pred func(A) bool) Tree[A] {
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
	return func(st S) Tree[A] {
		bs := make([]Branch[A], 0, len(entries))
		for _, e := range entries {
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
		if !cond(st) {
			return Empty[A]()
		}
		return gen(st)
	}
}

// FilterGenerator restricts actions produced by gen to those matching pred.
func FilterGenerator[S, A any](gen Generator[S, A], pred func(A) bool) Generator[S, A] {
	return func(st S) Tree[A] {
		return gen(st).Filter(pred)
	}
}
