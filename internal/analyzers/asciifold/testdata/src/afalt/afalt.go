// Package afalt holds asciifold positives in names and a layout that
// never existed in this repo: the shape, not the site.
package afalt

import "strings"

type gadget struct {
	Name string
}

var gadgets = map[string]*gadget{
	"slider": {Name: "slider"},
}

// direct is the inline spelling: ToLower straight into the index of a
// pointer-valued registry.
func direct(name string) *gadget {
	return gadgets[strings.ToLower(name)] // want `registry lookup folds Unicode case`
}

// throughLocal binds the fold first.
func throughLocal(name string) bool {
	folded := strings.ToUpper(name) // the fold itself is not the finding
	g, ok := gadgets[folded]        // want `registry lookup folds Unicode case`
	return ok && g != nil
}

// constructors is a func-valued registry.
var constructors = map[string]func() *gadget{
	"slider": func() *gadget { return &gadget{Name: "slider"} },
}

func build(kind string) *gadget {
	ctor, ok := constructors[strings.ToLower(kind)] // want `registry lookup folds Unicode case`
	if !ok {
		return nil
	}
	return ctor()
}

// equalFoldGrant is the EqualFold arm: an ASCII constant guards a
// registry lookup, so a homoglyph passes the guard. The folded map
// write inside the arm and the trailing human-text comparison pin the
// visitor's ifStack exit tracking: the write cuts the walk, and a
// stale enclosing if must not leak onto the EqualFold after it.
func equalFoldGrant(action string, seen map[string]bool) *gadget {
	if strings.EqualFold(action, "slider") { // want `EqualFold against an ASCII constant`
		if g, ok := gadgets[action]; ok {
			return g
		}
		seen[strings.ToLower(action)] = true // population, not a lookup
	}
	grid := strings.EqualFold(action, "grid") // human text: never keyed on a registry
	if grid {
		return nil
	}
	return nil
}

// pinnedFirst refuses non-ASCII before folding: the fixed posture.
func pinnedFirst(name string) *gadget {
	if strings.ContainsFunc(name, func(r rune) bool { return r >= 0x80 }) {
		return nil
	}
	return gadgets[strings.ToLower(name)]
}

// pinAfter checks the bytes only after the fold already ran: the
// lookup resolved through the fold before anything was pinned.
func pinAfter(name string) *gadget {
	r := gadgets[strings.ToUpper(name)] // want `registry lookup folds Unicode case`
	if name[0] >= 0x80 {
		discard(name)
	}
	return r
}

// pinNotRejecting compares a byte view but its branch only logs: no
// branch leaves, so the lookup still resolves look-alikes.
func pinNotRejecting(name string, i int) *gadget {
	if name[i] >= 0x80 {
		discard(name)
	}
	return gadgets[strings.ToLower(name)] // want `registry lookup folds Unicode case`
}

// inBranchPin: the lookup sits INSIDE the then-branch of the pinning
// check — the branch where the value is ASCII — and is covered, not
// only the statements after a diverging branch.
func inBranchPin(name string) *gadget {
	if isASCII(name) {
		return gadgets[strings.ToLower(name)]
	}
	return nil
}

func isASCII(s string) bool {
	for i := range len(s) {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

// inBranchNegated: the negated ContainsFunc spelling — inside the
// branch the value carries no non-ASCII rune.
func inBranchNegated(name string) *gadget {
	if !strings.ContainsFunc(name, func(r rune) bool { return r >= 0x80 }) {
		return gadgets[strings.ToLower(name)]
	}
	return nil
}

// inBranchBelow: checking one byte does not certify the whole key.
func inBranchBelow(name string, i int) *gadget {
	if name[i] < 0x80 {
		return gadgets[strings.ToLower(name)] // want `registry lookup folds Unicode case`
	}
	return nil
}

func inBranchFirstByte(name string) *gadget {
	if len(name) > 0 && name[0] < 128 {
		return gadgets[strings.ToUpper(name)] // want `registry lookup folds Unicode case`
	}
	return nil
}

func inBranchNegatedByte(name string) *gadget {
	if len(name) > 0 && !(name[0] >= 128) {
		return gadgets[strings.ToUpper(name)] // want `registry lookup folds Unicode case`
	}
	return nil
}

func inBranchNegatedIndexFunc(name string) *gadget {
	if strings.IndexFunc(name, func(value rune) bool { return value >= 0x80 }) == -1 {
		return gadgets[strings.ToUpper(name)]
	}
	return nil
}

func wholeStringByteLoop(name string) *gadget {
	for index := range len(name) {
		if name[index] >= 0x80 {
			return nil
		}
	}
	return gadgets[strings.ToUpper(name)]
}

// inBranchBadSide: the then-branch of an at-or-above comparison is the
// NON-ASCII side: the lookup there still reports.
func inBranchBadSide(name string, i int) *gadget {
	if name[i] >= 0x80 {
		return gadgets[strings.ToLower(name)] // want `registry lookup folds Unicode case`
	}
	return nil
}

func discard(s string) {}

// ---- deliberate silences ------------------------------------------------

// plainValues: string-valued map, an alias table — no entry to
// impersonate.
func plainValues(alias string, m map[string]string) string {
	return m[strings.ToLower(alias)]
}

// displayFold never indexes: casing text for humans.
func displayFold(name string) string {
	return strings.ToUpper(name)
}

// ---- one indirection deeper -------------------------------------------

// norm is the one-line fold helper any package that normalizes more
// than once factors; upper is the func-variable spelling.
func norm(s string) string { return strings.ToLower(s) }

var upper = strings.ToUpper

func viaHelper(name string) *gadget {
	return gadgets[norm(name)] // want `registry lookup folds Unicode case`
}

func viaVar(name string) *gadget {
	return gadgets[upper(name)] // want `registry lookup folds Unicode case`
}

// ---- struct-held registries -------------------------------------------

type gadgetRegistry struct {
	byName map[string]*gadget
}

// put/get fold on both sides: the symmetric comparison the both-sides
// silence covers — field-held like local.
func (r *gadgetRegistry) put(n string, g *gadget) {
	r.byName[strings.ToLower(n)] = g
}

func (r *gadgetRegistry) get(n string) *gadget {
	return r.byName[strings.ToLower(n)]
}

// widgetIndex is populated with plain keys and read with a fold.
var widgetIndex = struct{ m map[string]*gadget }{m: map[string]*gadget{"slider": {}}}

func lookupWidget(name string) *gadget {
	return widgetIndex.m[strings.ToLower(name)] // want `registry lookup folds Unicode case`
}

// ---- EqualFold on human text -------------------------------------------

var wordcount = map[string]int{}

// humanText: the EqualFold compares what the user typed against a
// word; the earlier if merely counts words and must not leak onto it.
func humanText(name string) bool {
	if name != "" {
		wordcount[name]++
	}
	return strings.EqualFold(name, "slider")
}

// ---- membership tests --------------------------------------------------

type perm struct{ Level int }

var allowlist = map[string]perm{"deploy": {3}}
var denylist = map[string]perm{"drop": {0}}
var grants = map[string]perm{"rollback": {1}}

// allowedAllowlist: folding an allow-list lookup makes the grant
// weaker — a homoglyph inherits the entry's permission.
func allowedAllowlist(action string) bool {
	_, ok := allowlist[strings.ToLower(action)] // want `registry lookup folds Unicode case`
	return ok
}

// blockedDenylist: folding onto a deny list only makes it stricter —
// declared silence, the map name says denial.
func blockedDenylist(action string) bool {
	_, ok := denylist[strings.ToLower(action)]
	return ok
}

// allowedNegated: the ok result is used negated, the deny posture —
// declared silence.
func allowedNegated(action string) bool {
	_, ok := grants[strings.ToLower(action)]
	return !ok
}

// ---- length guards are not ASCII pins ----------------------------------

// longGuard: a length bound shares nothing with the value's bytes —
// "ſ" is two bytes long and passes — so it pins nothing.
func longGuard(name string) *gadget {
	if len(name) >= 128 {
		return nil
	}
	return gadgets[strings.ToLower(name)] // want `registry lookup folds Unicode case`
}

// bytePin: an index view against the boundary pins — the fixed
// posture, byte spelling.
func bytePin(name string, i int) *gadget {
	if name[i] >= 0x80 {
		return nil
	}
	return gadgets[strings.ToLower(name)]
}

// ---- quiet shapes the arms above leave out ----------------------------

// equalFoldVariable: EqualFold with no ASCII constant is not the guard
// shape.
func equalFoldVariable(action, other string) *gadget {
	if strings.EqualFold(action, other) {
		return gadgets[action]
	}
	return nil
}

// equalFoldConstantLookup: the branch keys the registry on a constant,
// not on the folded value.
func equalFoldConstantLookup(action string) *gadget {
	if strings.EqualFold(action, "slider") {
		return gadgets["slider"]
	}
	return nil
}

var denyNames = map[string]perm{"drop": {0}}

// checkName: only the map's name says denial.
func checkName(action string) bool {
	_, ok := denyNames[strings.ToLower(action)]
	return ok
}

// discardAll: a blank assignment drops value and presence alike.
func discardAll(action string) {
	_ = allowlist[strings.ToLower(action)]
}

// trimmedFold: a trim around the fold is still a folded key.
func trimmedFold(name string) *gadget {
	return gadgets[strings.TrimSpace(strings.ToLower(name))] // want `registry lookup folds Unicode case`
}

// nonASCIIBranch: the branch runs when a non-ASCII rune was found, so it
// proves nothing ASCII inside it.
func nonASCIIBranch(name string) *gadget {
	if strings.ContainsFunc(name, func(r rune) bool { return r >= 0x80 }) {
		return gadgets[strings.ToLower(name)] // want `registry lookup folds Unicode case`
	}
	return nil
}

// lowBound: a byte compared against a bound below the ASCII boundary
// pins nothing.
func lowBound(name string) *gadget {
	if name[0] >= 'a' {
		return nil
	}
	return gadgets[strings.ToLower(name)] // want `registry lookup folds Unicode case`
}
