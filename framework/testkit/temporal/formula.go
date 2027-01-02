package temporal

import (
	"fmt"
	"strings"
	"sync/atomic"
	"time"
)

var nextFormulaID atomic.Uint64

type formulaKind uint8

const (
	kindTrue formulaKind = iota
	kindFalse
	kindNow
	kindNot
	kindAnd
	kindOr
	kindNext
	kindPendingNext
	kindAlways
	kindEventually
	kindUntil
	kindObserve
)

// Formula describes a temporal property evaluated step-by-step over a finite
// sequence of states of type S.
type Formula[S any] struct {
	id        uint64
	kind      formulaKind
	label     string
	pred      func(S) bool
	observe   func(S) Formula[S]
	children  []Formula[S]
	hasWithin bool
	within    time.Duration
	started   bool
	origin    time.Time
}

// Property pairs a human-readable name with a temporal [Formula].
type Property[S any] struct {
	Name    string
	Formula Formula[S]
}

// Violation reports a property failure along with the step and reason.
type Violation struct {
	Property string        `json:"property"`
	Step     int           `json:"step"`
	Elapsed  time.Duration `json:"elapsed"`
	Reason   string        `json:"reason"`
}

// True returns a formula that holds immediately.
func True[S any]() Formula[S] { return Formula[S]{kind: kindTrue} }

// False returns a formula that fails immediately with reason.
func False[S any](reason string) Formula[S] {
	return Formula[S]{kind: kindFalse, label: reason}
}

// Now lifts a state predicate into a formula evaluated on the current state.
func Now[S any](label string, pred func(S) bool) Formula[S] {
	return Formula[S]{id: nextFormulaID.Add(1), kind: kindNow, label: label, pred: pred}
}

// Observe captures the current state to construct a subformula evaluated from
// the current state onward, enabling contextful transitions with [Next] or [Eventually].
func Observe[S any](fn func(S) Formula[S]) Formula[S] {
	return Formula[S]{id: nextFormulaID.Add(1), kind: kindObserve, observe: fn}
}

// Not negates f, collapsing double negation.
func Not[S any](f Formula[S]) Formula[S] {
	if f.kind == kindNot && len(f.children) == 1 {
		return f.children[0]
	}
	return Formula[S]{id: nextFormulaID.Add(1), kind: kindNot, children: []Formula[S]{f}}
}

type dedupKey struct {
	kind       formulaKind
	id         uint64
	childKind  formulaKind
	childID    uint64
	hasWithin  bool
	within     time.Duration
	started    bool
	originSec  int64
	originNsec int32
}

func canDeduplicate[S any](f Formula[S]) (dedupKey, bool) {
	if f.kind == kindNot && len(f.children) == 1 {
		ck, ok := canDeduplicate(f.children[0])
		if !ok || ck.kind == kindNot {
			return dedupKey{}, false
		}
		return dedupKey{
			kind:       kindNot,
			childKind:  ck.kind,
			childID:    ck.id,
			hasWithin:  ck.hasWithin,
			within:     ck.within,
			started:    ck.started,
			originSec:  ck.originSec,
			originNsec: ck.originNsec,
		}, true
	}
	if f.id == 0 {
		return dedupKey{}, false
	}
	if f.kind != kindAlways && f.kind != kindEventually && f.kind != kindUntil && f.kind != kindNow && f.kind != kindPendingNext {
		return dedupKey{}, false
	}
	key := dedupKey{kind: f.kind, id: f.id, hasWithin: f.hasWithin, within: f.within}
	if f.hasWithin && f.started {
		key.started = true
		key.originSec = f.origin.Unix()
		key.originNsec = int32(f.origin.Nanosecond())
	}
	return key, true
}

func compositeSig[S any](f Formula[S], b *strings.Builder) bool {
	if key, ok := canDeduplicate(f); ok {
		fmt.Fprintf(b, "%d:%d:%d:%d:%t:%d:%t:%d:%d",
			key.kind, key.id, key.childKind, key.childID,
			key.hasWithin, key.within, key.started, key.originSec, key.originNsec)
		return true
	}
	if f.kind != kindAnd && f.kind != kindOr && f.kind != kindNot {
		return false
	}
	fmt.Fprintf(b, "%d(", f.kind)
	for i, c := range f.children {
		if i > 0 {
			b.WriteByte(',')
		}
		if !compositeSig(c, b) {
			return false
		}
	}
	b.WriteByte(')')
	return true
}

func markSeen[S any](f Formula[S], seen map[dedupKey]bool, seenComp *map[string]bool) bool {
	if key, ok := canDeduplicate(f); ok {
		if seen[key] {
			return true
		}
		seen[key] = true
		return false
	}
	if f.kind != kindAnd && f.kind != kindOr && f.kind != kindNot {
		return false
	}
	var b strings.Builder
	if !compositeSig(f, &b) {
		return false
	}
	sig := b.String()
	if *seenComp == nil {
		*seenComp = make(map[string]bool)
	}
	if (*seenComp)[sig] {
		return true
	}
	(*seenComp)[sig] = true
	return false
}

type withinGroupKey struct {
	negated bool
	kind    formulaKind
	id      uint64
	started bool
}

type withinEntry struct {
	idx      int
	deadline time.Time
	dur      time.Duration
}

func withinSubsumptionInfo[S any](f Formula[S]) (key withinGroupKey, strongerLater bool, deadline time.Time, dur time.Duration, ok bool) {
	neg := false
	inner := f
	if f.kind == kindNot && len(f.children) == 1 {
		neg = true
		inner = f.children[0]
	}
	if !inner.hasWithin || inner.id == 0 {
		return withinGroupKey{}, false, time.Time{}, 0, false
	}
	if inner.kind != kindAlways && inner.kind != kindEventually && inner.kind != kindUntil {
		return withinGroupKey{}, false, time.Time{}, 0, false
	}
	strongerLater = inner.kind == kindAlways
	if neg {
		strongerLater = !strongerLater
	}
	key = withinGroupKey{negated: neg, kind: inner.kind, id: inner.id, started: inner.started}
	if inner.started {
		deadline = inner.origin.Add(inner.within)
	} else {
		dur = inner.within
	}
	return key, strongerLater, deadline, dur, true
}

func isWithinBetter(started bool, candDead, curDead time.Time, candDur, curDur time.Duration, wantLater bool) bool {
	if started {
		if wantLater {
			return candDead.After(curDead)
		}
		return candDead.Before(curDead)
	}
	if wantLater {
		return candDur > curDur
	}
	return candDur < curDur
}

type flattenState[S any] struct {
	kind       formulaKind
	identity   formulaKind
	absorb     formulaKind
	flat       []Formula[S]
	seen       map[dedupKey]bool
	seenComp   map[string]bool
	withinBest map[withinGroupKey]withinEntry
}

func (st *flattenState[S]) add(f Formula[S]) *Formula[S] {
	if f.kind == st.absorb {
		return &f
	}
	if f.kind == st.identity {
		return nil
	}
	if f.kind == st.kind {
		for _, c := range f.children {
			if hit := st.add(c); hit != nil {
				return hit
			}
		}
		return nil
	}
	if st.subsumeWithin(f) {
		return nil
	}
	if markSeen(f, st.seen, &st.seenComp) {
		return nil
	}
	st.flat = append(st.flat, f)
	return nil
}

func (st *flattenState[S]) subsumeWithin(f Formula[S]) bool {
	key, strongerLater, dead, dur, ok := withinSubsumptionInfo(f)
	if !ok {
		return false
	}
	if st.withinBest == nil {
		st.withinBest = make(map[withinGroupKey]withinEntry)
	}
	if prev, exists := st.withinBest[key]; exists {
		wantLater := strongerLater
		if st.kind == kindOr {
			wantLater = !wantLater
		}
		if isWithinBetter(key.started, dead, prev.deadline, dur, prev.dur, wantLater) {
			st.flat[prev.idx] = f
			st.withinBest[key] = withinEntry{idx: prev.idx, deadline: dead, dur: dur}
		}
		return true
	}
	st.withinBest[key] = withinEntry{idx: len(st.flat), deadline: dead, dur: dur}
	st.flat = append(st.flat, f)
	return true
}

func flattenChildren[S any](kind formulaKind, fs []Formula[S], identity, absorb formulaKind) ([]Formula[S], *Formula[S]) {
	st := flattenState[S]{
		kind:     kind,
		identity: identity,
		absorb:   absorb,
		flat:     make([]Formula[S], 0, len(fs)),
		seen:     make(map[dedupKey]bool, len(fs)),
	}
	for _, f := range fs {
		if hit := st.add(f); hit != nil {
			return nil, hit
		}
	}
	return st.flat, nil
}

func isBoolComposite[S any](f Formula[S]) bool {
	if f.kind == kindAnd || f.kind == kindOr {
		return true
	}
	if f.kind == kindNot && len(f.children) == 1 {
		ck := f.children[0].kind
		return ck == kindAnd || ck == kindOr
	}
	return false
}

func hasBoolComposite[S any](flat []Formula[S]) bool {
	for _, f := range flat {
		if isBoolComposite(f) {
			return true
		}
	}
	return false
}

func substKnownBoolean[S any](f Formula[S], known map[dedupKey]bool, assumeTrue bool) (Formula[S], bool) {
	if k, ok := canDeduplicate(f); ok && known[k] {
		if assumeTrue {
			return True[S](), true
		}
		return False[S]("absorbed"), true
	}
	switch f.kind {
	case kindNot:
		if len(f.children) == 1 {
			if sub, changed := substKnownBoolean(f.children[0], known, assumeTrue); changed {
				return Not(sub), true
			}
		}
	case kindAnd, kindOr:
		return substChildrenBoolean(f, known, assumeTrue)
	}
	return f, false
}

func substChildrenBoolean[S any](f Formula[S], known map[dedupKey]bool, assumeTrue bool) (Formula[S], bool) {
	changed := false
	var out []Formula[S]
	for i, c := range f.children {
		sub, ch := substKnownBoolean(c, known, assumeTrue)
		if !ch {
			if changed {
				out[i] = c
			}
			continue
		}
		if !changed {
			changed = true
			out = make([]Formula[S], len(f.children))
			copy(out[:i], f.children[:i])
		}
		out[i] = sub
	}
	if !changed {
		return f, false
	}
	if f.kind == kindAnd {
		return And(out...), true
	}
	return Or(out...), true
}

func absorbBooleanContext[S any](kind formulaKind, flat []Formula[S], identity, absorb formulaKind) ([]Formula[S], *Formula[S]) {
	if len(flat) < 2 || !hasBoolComposite(flat) {
		return flat, nil
	}
	known := make(map[dedupKey]bool, len(flat))
	for _, f := range flat {
		if k, ok := canDeduplicate(f); ok {
			known[k] = true
		}
	}
	if len(known) == 0 {
		return flat, nil
	}
	assumeTrue := kind == kindAnd
	changed := false
	for i, f := range flat {
		if !isBoolComposite(f) {
			continue
		}
		if sub, ch := substKnownBoolean(f, known, assumeTrue); ch {
			flat[i] = sub
			changed = true
		}
	}
	if !changed {
		return flat, nil
	}
	return flattenChildren(kind, flat, identity, absorb)
}

// And holds when every formula in fs holds.
func And[S any](fs ...Formula[S]) Formula[S] {
	flat, absorbed := flattenChildren(kindAnd, fs, kindTrue, kindFalse)
	if absorbed != nil {
		return *absorbed
	}
	flat, absorbed = absorbBooleanContext(kindAnd, flat, kindTrue, kindFalse)
	if absorbed != nil {
		return *absorbed
	}
	if len(flat) == 0 {
		return True[S]()
	}
	if len(flat) == 1 {
		return flat[0]
	}
	return Formula[S]{kind: kindAnd, children: flat}
}

// Or holds when at least one formula in fs holds.
func Or[S any](fs ...Formula[S]) Formula[S] {
	flat, absorbed := flattenChildren(kindOr, fs, kindFalse, kindTrue)
	if absorbed != nil {
		return *absorbed
	}
	flat, absorbed = absorbBooleanContext(kindOr, flat, kindFalse, kindTrue)
	if absorbed != nil {
		return *absorbed
	}
	if len(flat) == 0 {
		return False[S]("empty Or")
	}
	if len(flat) == 1 {
		return flat[0]
	}
	return Formula[S]{kind: kindOr, children: flat}
}

// Implies holds when a is false or b holds.
func Implies[S any](a, b Formula[S]) Formula[S] {
	return Or(Not(a), b)
}

// Next requires f to hold on the immediately following state. At the end of a
// finite trace with no following state, Next holds vacuously (weak next).
func Next[S any](f Formula[S]) Formula[S] {
	return Formula[S]{id: nextFormulaID.Add(1), kind: kindNext, children: []Formula[S]{f}}
}

// Always requires f to hold on the current state and every subsequent state.
func Always[S any](f Formula[S]) Formula[S] {
	return Formula[S]{id: nextFormulaID.Add(1), kind: kindAlways, children: []Formula[S]{f}}
}

// AlwaysPred is shorthand for Always(Now(label, pred)).
func AlwaysPred[S any](label string, pred func(S) bool) Formula[S] {
	return Always(Now(label, pred))
}

// Eventually requires f to hold on the current state or some future state.
func Eventually[S any](f Formula[S]) Formula[S] {
	return Formula[S]{id: nextFormulaID.Add(1), kind: kindEventually, children: []Formula[S]{f}}
}

// Until requires a to hold on every state until b holds (b must eventually hold).
func Until[S any](a, b Formula[S]) Formula[S] {
	return Formula[S]{id: nextFormulaID.Add(1), kind: kindUntil, children: []Formula[S]{a, b}}
}

// Within attaches a non-negative inclusive time bound (<= d) to [Eventually],
// [Always], or [Until]. On [Eventually] and [Until], the goal must start within
// d of the formula's origin. On [Always], the formula is satisfied once
// elapsed time passes d without violation. Panics for other formula kinds or d < 0.
func Within[S any](f Formula[S], d time.Duration) Formula[S] {
	if f.kind != kindEventually && f.kind != kindAlways && f.kind != kindUntil {
		panic("temporal: Within only applies to Eventually, Always, or Until formulas")
	}
	if d < 0 {
		panic("temporal: Within duration must be non-negative")
	}
	f.hasWithin = true
	f.within = d
	return f
}

type verdict uint8

const (
	verdictPending verdict = iota
	verdictTrue
	verdictFalse
)

type evalResult[S any] struct {
	verdict verdict
	next    Formula[S]
	reason  string
}

func stepFormula[S any](f Formula[S], st S, at time.Time) evalResult[S] {
	switch f.kind {
	case kindTrue:
		return evalResult[S]{verdict: verdictTrue}
	case kindFalse:
		return evalResult[S]{verdict: verdictFalse, reason: nonEmpty(f.label, "false")}
	case kindNow:
		return stepNow(f, st)
	case kindObserve:
		return stepObserve(f, st, at)
	case kindNot:
		return stepNot(f.children[0], st, at)
	case kindAnd:
		return stepAnd(f.children, st, at)
	case kindOr:
		return stepOr(f.children, st, at)
	case kindNext:
		return evalResult[S]{verdict: verdictPending, next: Formula[S]{id: f.id, kind: kindPendingNext, children: f.children}}
	case kindPendingNext:
		return stepFormula(f.children[0], st, at)
	case kindAlways:
		return stepAlways(f, st, at)
	case kindEventually:
		return stepEventually(f, st, at)
	case kindUntil:
		return stepUntil(f, st, at)
	default:
		return evalResult[S]{verdict: verdictFalse, reason: "unknown formula kind"}
	}
}

func stepNow[S any](f Formula[S], st S) evalResult[S] {
	if f.pred != nil && f.pred(st) {
		return evalResult[S]{verdict: verdictTrue}
	}
	return evalResult[S]{verdict: verdictFalse, reason: nonEmpty(f.label, "predicate returned false")}
}

func stepObserve[S any](f Formula[S], st S, at time.Time) evalResult[S] {
	if f.observe == nil {
		return evalResult[S]{verdict: verdictTrue}
	}
	return stepFormula(f.observe(st), st, at)
}

func stepNot[S any](child Formula[S], st S, at time.Time) evalResult[S] {
	r := stepFormula(child, st, at)
	switch r.verdict {
	case verdictTrue:
		return evalResult[S]{verdict: verdictFalse, reason: "negated formula held"}
	case verdictFalse:
		return evalResult[S]{verdict: verdictTrue}
	default:
		return evalResult[S]{verdict: verdictPending, next: Not(r.next)}
	}
}

func stepAnd[S any](children []Formula[S], st S, at time.Time) evalResult[S] {
	var rem []Formula[S]
	for _, c := range children {
		r := stepFormula(c, st, at)
		if r.verdict == verdictFalse {
			return r
		}
		if r.verdict == verdictPending {
			rem = append(rem, r.next)
		}
	}
	if len(rem) == 0 {
		return evalResult[S]{verdict: verdictTrue}
	}
	return evalResult[S]{verdict: verdictPending, next: And(rem...)}
}

func stepOr[S any](children []Formula[S], st S, at time.Time) evalResult[S] {
	var rem []Formula[S]
	var reasons []string
	for _, c := range children {
		r := stepFormula(c, st, at)
		if r.verdict == verdictTrue {
			return r
		}
		if r.verdict == verdictPending {
			rem = append(rem, r.next)
		} else if r.reason != "" {
			reasons = append(reasons, r.reason)
		}
	}
	if len(rem) == 0 {
		return evalResult[S]{verdict: verdictFalse, reason: strings.Join(reasons, "; ")}
	}
	return evalResult[S]{verdict: verdictPending, next: Or(rem...)}
}

func stepAlways[S any](f Formula[S], st S, at time.Time) evalResult[S] {
	f = markOrigin(f, at)
	if f.hasWithin && at.Sub(f.origin) > f.within {
		return evalResult[S]{verdict: verdictTrue}
	}
	r := stepFormula(f.children[0], st, at)
	if r.verdict == verdictFalse {
		return r
	}
	if r.verdict == verdictPending {
		return evalResult[S]{verdict: verdictPending, next: And(r.next, f)}
	}
	return evalResult[S]{verdict: verdictPending, next: f}
}

func stepEventually[S any](f Formula[S], st S, at time.Time) evalResult[S] {
	f = markOrigin(f, at)
	if f.hasWithin && at.Sub(f.origin) > f.within {
		return evalResult[S]{verdict: verdictFalse, reason: fmt.Sprintf("not satisfied within %s", f.within)}
	}
	r := stepFormula(f.children[0], st, at)
	if r.verdict == verdictTrue {
		return r
	}
	if r.verdict == verdictPending {
		return evalResult[S]{verdict: verdictPending, next: Or(r.next, f)}
	}
	return evalResult[S]{verdict: verdictPending, next: f}
}

func stepUntil[S any](f Formula[S], st S, at time.Time) evalResult[S] {
	f = markOrigin(f, at)
	if f.hasWithin && at.Sub(f.origin) > f.within {
		return evalResult[S]{verdict: verdictFalse, reason: fmt.Sprintf("until goal not reached within %s", f.within)}
	}
	rb := stepFormula(f.children[1], st, at)
	if rb.verdict == verdictTrue {
		return rb
	}
	ra := stepFormula(f.children[0], st, at)
	if ra.verdict == verdictFalse {
		if rb.verdict == verdictPending {
			return rb
		}
		return ra
	}
	nextUntil := f
	if ra.verdict == verdictPending {
		nextUntil = And(ra.next, f)
	}
	if rb.verdict == verdictPending {
		return evalResult[S]{verdict: verdictPending, next: Or(rb.next, nextUntil)}
	}
	return evalResult[S]{verdict: verdictPending, next: nextUntil}
}

func markOrigin[S any](f Formula[S], at time.Time) Formula[S] {
	if !f.started {
		f.started = true
		f.origin = at
	}
	return f
}

func finishFormula[S any](f Formula[S]) evalResult[S] {
	switch f.kind {
	case kindTrue, kindNext, kindPendingNext, kindAlways:
		return evalResult[S]{verdict: verdictTrue}
	case kindFalse:
		return evalResult[S]{verdict: verdictFalse, reason: nonEmpty(f.label, "false")}
	case kindNow, kindObserve:
		return evalResult[S]{verdict: verdictFalse, reason: nonEmpty(f.label, "predicate never evaluated before trace ended")}
	case kindEventually:
		return evalResult[S]{verdict: verdictFalse, reason: "eventually condition never became true before trace ended"}
	case kindUntil:
		return evalResult[S]{verdict: verdictFalse, reason: "until goal never became true before trace ended"}
	case kindNot:
		return finishNot(f.children[0])
	case kindAnd:
		return finishAnd(f.children)
	case kindOr:
		return finishOr(f.children)
	default:
		return evalResult[S]{verdict: verdictTrue}
	}
}

func finishNot[S any](child Formula[S]) evalResult[S] {
	r := finishFormula(child)
	if r.verdict == verdictTrue {
		return evalResult[S]{verdict: verdictFalse, reason: "negated formula held to end of trace"}
	}
	return evalResult[S]{verdict: verdictTrue}
}

func finishAnd[S any](children []Formula[S]) evalResult[S] {
	for _, c := range children {
		if r := finishFormula(c); r.verdict == verdictFalse {
			return r
		}
	}
	return evalResult[S]{verdict: verdictTrue}
}

func finishOr[S any](children []Formula[S]) evalResult[S] {
	var reasons []string
	for _, c := range children {
		r := finishFormula(c)
		if r.verdict == verdictTrue {
			return r
		}
		if r.reason != "" {
			reasons = append(reasons, r.reason)
		}
	}
	return evalResult[S]{verdict: verdictFalse, reason: strings.Join(reasons, "; ")}
}

func nonEmpty(s, fallback string) string {
	if s != "" {
		return s
	}
	return fallback
}

type propState[S any] struct {
	name    string
	formula Formula[S]
	done    bool
}

// Monitor tracks a set of [Property] instances across a trace.
type Monitor[S any] struct {
	props   []propState[S]
	started bool
	startAt time.Time
}

// NewMonitor initializes a [Monitor] for props.
func NewMonitor[S any](props ...Property[S]) *Monitor[S] {
	ps := make([]propState[S], len(props))
	for i, p := range props {
		ps[i] = propState[S]{name: p.Name, formula: p.Formula}
	}
	return &Monitor[S]{props: ps}
}

// Step evaluates every pending property against state st at timestamp at and
// returns any violations triggered on this step.
func (m *Monitor[S]) Step(stepIdx int, at time.Time, st S) []Violation {
	if !m.started {
		m.started = true
		m.startAt = at
	}
	elapsed := at.Sub(m.startAt)
	var out []Violation
	for i := range m.props {
		if m.props[i].done {
			continue
		}
		r := stepFormula(m.props[i].formula, st, at)
		switch r.verdict {
		case verdictTrue:
			m.props[i].done = true
		case verdictFalse:
			m.props[i].done = true
			out = append(out, Violation{
				Property: m.props[i].name,
				Step:     stepIdx,
				Elapsed:  elapsed,
				Reason:   r.reason,
			})
		default:
			m.props[i].formula = r.next
		}
	}
	return out
}

// Finish closes the finite trace and reports any unresolved temporal
// obligations (such as [Eventually] or [Until]) that were never satisfied.
func (m *Monitor[S]) Finish(stepIdx int, at time.Time) []Violation {
	var elapsed time.Duration
	if m.started {
		elapsed = at.Sub(m.startAt)
	}
	var out []Violation
	for i := range m.props {
		if m.props[i].done {
			continue
		}
		m.props[i].done = true
		if r := finishFormula(m.props[i].formula); r.verdict == verdictFalse {
			out = append(out, Violation{
				Property: m.props[i].name,
				Step:     stepIdx,
				Elapsed:  elapsed,
				Reason:   r.reason,
			})
		}
	}
	return out
}

// AllDefinite reports whether at least one property is monitored and every
// monitored property has already resolved.
func (m *Monitor[S]) AllDefinite() bool {
	if len(m.props) == 0 {
		return false
	}
	for _, p := range m.props {
		if !p.done {
			return false
		}
	}
	return true
}
