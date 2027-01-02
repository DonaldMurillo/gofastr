package registry

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/DonaldMurillo/gofastr/core/render"
)

// BehaviorEntry is one registered behaviour.
type BehaviorEntry struct {
	// Name is the module name, served at /__gofastr/runtime/<Name>.js.
	Name string
	// Source is the JavaScript as registered.
	Source string
	// Markers are the attribute selectors whose presence loads the module.
	Markers []string
	// Idle defers the load to idle time after first paint.
	Idle bool
	// Requires are the modules loaded before this one, deduplicated in order.
	Requires []string
	// Interactions are what the kernel's bridge retains while the module fetches.
	Interactions []Interaction
	// OnRequest marks an API module that loads only through loadModule or Requires.
	OnRequest  bool
	RootScoped bool
	Lazy       map[string]LazyClass

	lazyAll    LazyClass
	sourceHash string
	markerSubs []string
}

// Interaction describes a click or keydown the kernel retains and replays.
type Interaction struct {
	Event    string   `json:"event"`
	Selector string   `json:"selector,omitempty"`
	Keys     []string `json:"keys,omitempty"`
	Scope    string   `json:"scope,omitempty"`
}

// SourceHash is the SHA-256 of the registered source, eight bytes as hex.
func (e *BehaviorEntry) SourceHash() string { return e.sourceHash }

// MarkerSubstrings returns the precomputed HTML substrings matching e.Markers.
func (e *BehaviorEntry) MarkerSubstrings() []string { return e.markerSubs }

// BehaviorOption configures a BehaviorEntry at registration time.
type BehaviorOption func(*BehaviorEntry)

// Markers declares the selectors, each [data-x] or [data-x="v"], that load the module.
func Markers(selectors ...string) BehaviorOption {
	return func(e *BehaviorEntry) { e.Markers = append(e.Markers, selectors...) }
}

// RootScoped opts a self-contained behavior into hydration within window.__gofastr.root.
func RootScoped() BehaviorOption { return func(e *BehaviorEntry) { e.RootScoped = true } }

// OnRequest registers an API module, loaded only by loadModule or another behaviour's Requires.
func OnRequest() BehaviorOption { return func(e *BehaviorEntry) { e.OnRequest = true } }

// LoadIdle defers the load to idle time after first paint.
func LoadIdle() BehaviorOption { return func(e *BehaviorEntry) { e.Idle = true } }

// LazyClass is how an app.LazyJS screen loads its runtime when it holds a control that cannot wait.
type LazyClass string

const (
	LazyIdle  LazyClass = "idle"
	LazyEager LazyClass = "eager"
)

// LazyLoad gives the selectors, by default every marker, a class: idle, or eager for no lazy loading.
func LazyLoad(class LazyClass, selectors ...string) BehaviorOption {
	return func(e *BehaviorEntry) {
		if class != LazyIdle && class != LazyEager {
			panic(fmt.Sprintf("registry.LazyLoad: class %q is not LazyIdle or LazyEager", class))
		}
		if e.Lazy == nil {
			e.Lazy = map[string]LazyClass{}
		}
		for _, s := range selectors {
			e.Lazy[s] = class
		}
		if len(selectors) == 0 {
			e.lazyAll = class
		}
	}
}

// Requires names the modules that must be loaded and registered before this one.
func Requires(names ...string) BehaviorOption {
	return func(e *BehaviorEntry) { e.Requires = append(e.Requires, names...) }
}

// Interactions declares the clicks and keydowns the kernel retains while the module fetches.
func Interactions(specs ...Interaction) BehaviorOption {
	return func(e *BehaviorEntry) {
		for _, spec := range specs {
			spec.Keys = slices.Clone(spec.Keys)
			e.Interactions = append(e.Interactions, spec)
		}
	}
}

type Behavior struct{ e *BehaviorEntry }

func (b *Behavior) Name() string { return b.e.Name }

func (b *Behavior) Entry() *BehaviorEntry { return b.e }

var (
	behaviors             = map[string]*BehaviorEntry{}
	behaviorMarkerAttrs   = map[string]bool{}
	reservedBehaviorNames = map[string]bool{}
)

var iaSelector = sync.OnceValue(func() *regexp.Regexp {
	const (
		iaAttr     = `\[(?:[A-Za-z][A-Za-z0-9_-]*)(?:="[^"\\\x00-\x1f\x7f]*")?\]`
		iaWS       = `[ \t\n\f\r]`
		iaCompound = `(?:` + iaAttr + `|:not\(` + iaAttr + `\))+`
		iaChain    = iaCompound + `(?:` + iaWS + `*(?:` + iaWS + `+|[>+~]` + iaWS + `*)` + iaCompound + `)*`
		iaItem     = iaWS + `*` + iaChain + `(?::focus)?` + iaWS + `*`
	)
	return regexp.MustCompile(`^` + iaItem + `(?:,` + iaItem + `)*$`)
})

func isValidBehaviorName(name string) bool {
	if len(name) == 0 || len(name) > 64 || name[0] < 'a' || name[0] > 'z' {
		return false
	}
	for i := 1; i < len(name); i++ {
		c := name[i]
		if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-') {
			return false
		}
	}
	return true
}

// parseBehaviorMarker matches ^\[(data-[a-z0-9-]+)(="[^"\]\\\x00-\x1f\x7f]*")?\]$.
func parseBehaviorMarker(s string) (attr, val string, hasVal, ok bool) {
	if len(s) < 8 || s[0] != '[' || s[len(s)-1] != ']' {
		return "", "", false, false
	}
	inner := s[1 : len(s)-1]
	if !strings.HasPrefix(inner, "data-") {
		return "", "", false, false
	}
	i := scanMarkerAttrEnd(inner, len("data-"))
	if i == len("data-") {
		return "", "", false, false
	}
	attr, rest := inner[:i], inner[i:]
	if rest == "" {
		return attr, "", false, true
	}
	if len(rest) < 3 || rest[0] != '=' || rest[1] != '"' || rest[len(rest)-1] != '"' {
		return "", "", false, false
	}
	val = rest[2 : len(rest)-1]
	if !validMarkerValue(val) {
		return "", "", false, false
	}
	return attr, val, true, true
}

func scanMarkerAttrEnd(s string, i int) int {
	for i < len(s) {
		c := s[i]
		if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-' {
			i++
			continue
		}
		break
	}
	return i
}

func validMarkerValue(val string) bool {
	for j := 0; j < len(val); j++ {
		c := val[j]
		if c == '"' || c == ']' || c == '\\' || c <= 0x1f || c == 0x7f {
			return false
		}
	}
	return true
}

// ReserveBehaviorNames records the embedded runtime modules' names, which no behaviour may take.
func ReserveBehaviorNames(names ...string) {
	mu.Lock()
	defer mu.Unlock()
	for _, n := range names {
		reservedBehaviorNames[n] = true
		if _, taken := behaviors[n]; taken {
			panic("registry.ReserveBehaviorNames: behaviour " + n + " is already registered under an embedded runtime module's name — the two share one URL and one manifest")
		}
	}
}

// RegisterBehavior registers a runtime module under a unique name; every mistake panics.
func RegisterBehavior(name, js string, opts ...BehaviorOption) *Behavior {
	if !isValidBehaviorName(name) {
		panic(fmt.Sprintf("registry.RegisterBehavior: name %q must match ^[a-z][a-z0-9-]{0,63}$ — it is a URL segment and a manifest key", name))
	}
	if strings.TrimSpace(js) == "" {
		panic("registry.RegisterBehavior(" + name + "): the source is empty — a module that binds nothing")
	}
	e := &BehaviorEntry{Name: name, Source: js}
	for _, o := range opts {
		o(e)
	}
	if e.RootScoped && (e.OnRequest || len(e.Interactions) != 0 || len(e.Requires) != 0) {
		panic("registry.RegisterBehavior(" + name + "): RootScoped requires a standalone marker behavior without OnRequest, Requires or Interactions")
	}
	validateBehaviorMarkers(name, e)
	validateBehaviorInteractions(name, e.Interactions)
	resolveLazy(name, e)
	e.Requires = dedupeBehaviorRequires(name, e.Requires)
	sum := sha256.Sum256([]byte(e.Source))
	e.sourceHash = hex.EncodeToString(sum[:8])
	e.markerSubs = precomputeMarkerSubs(e.Markers)
	return storeBehaviorEntry(name, e)
}

func validateBehaviorMarkers(name string, e *BehaviorEntry) {
	if e.OnRequest {
		if len(e.Markers) > 0 || e.Idle || len(e.Interactions) > 0 || len(e.Requires) > 0 {
			panic("registry.RegisterBehavior(" + name + "): OnRequest takes no Markers, LoadIdle, Interactions or Requires — an on-request module loads only when page code asks for it")
		}
		return
	}
	if len(e.Markers) == 0 {
		panic("registry.RegisterBehavior(" + name + "): no Markers — the kernel loads a behaviour when a marker appears, and this one would never load (an API module loaded by page code is OnRequest)")
	}
	for _, m := range e.Markers {
		if _, _, _, ok := parseBehaviorMarker(m); !ok {
			panic(fmt.Sprintf("registry.RegisterBehavior(%s): marker %q must be an attribute selector on a data- attribute, [data-x] or [data-x=\"v\"]", name, m))
		}
	}
}

func resolveLazy(name string, e *BehaviorEntry) {
	if e.OnRequest && e.Lazy != nil {
		panic("registry.RegisterBehavior(" + name + "): OnRequest takes no LazyLoad — no markup loads an on-request module")
	}
	for s := range e.Lazy {
		if _, _, _, ok := parseBehaviorMarker(s); !ok {
			panic(fmt.Sprintf("registry.RegisterBehavior(%s): LazyLoad selector %q must be an attribute selector on a data- attribute, [data-x] or [data-x=\"v\"]", name, s))
		}
	}
	all := e.lazyAll
	if all == "" && slices.ContainsFunc(e.Interactions, keydownOutsideWidget) {
		all = LazyIdle
	}
	if all == "" {
		return
	}
	lazy := map[string]LazyClass{}
	for _, m := range e.Markers {
		lazy[m] = all
	}
	maps.Copy(lazy, e.Lazy)
	e.Lazy = lazy
}

func keydownOutsideWidget(ia Interaction) bool {
	return ia.Event == "keydown" && (strings.Contains(ia.Scope, ",") || !strings.HasPrefix(ia.Scope, "[data-cui-widget]:not([hidden])"))
}

func validateBehaviorInteractions(name string, interactions []Interaction) {
	for i, ia := range interactions {
		where := fmt.Sprintf("registry.RegisterBehavior(%s): interaction %d", name, i)
		switch ia.Event {
		case "click":
			validateClickInteraction(where, ia)
		case "keydown":
			validateKeydownInteraction(where, ia)
		default:
			panic(fmt.Sprintf("%s: Event %q is not one the bridge retains — its node resolution branches on exactly click and keydown", where, ia.Event))
		}
	}
}

func validateClickInteraction(where string, ia Interaction) {
	if ia.Keys != nil {
		panic(where + " (click): Keys is set — the click resolution never reads keys; declare them on a keydown spec")
	}
	if ia.Scope != "" {
		panic(where + " (click): Scope is set — the click resolution matches the node by Selector, not by a scope")
	}
	if ia.Selector == "" {
		panic(where + " (click): Selector is empty — the bridge would resolve no node and retain nothing")
	}
	if !iaSelector().MatchString(ia.Selector) {
		panic(fmt.Sprintf("%s (click): Selector %q must be a selector list of attribute selectors ([attr], [attr=\"v\"]), :not([attr]) and combinators — the grammar querySelector accepts, wider than a marker's", where, ia.Selector))
	}
}

func validateKeydownInteraction(where string, ia Interaction) {
	if ia.Selector != "" {
		panic(where + " (keydown): Selector is set — the keydown resolution matches by Keys and Scope, not by a node selector")
	}
	if len(ia.Keys) == 0 {
		panic(where + " (keydown): Keys is empty — the bridge retains no key, so the spec would install a listener that ignores every keypress")
	}
	for _, k := range ia.Keys {
		if k == "" {
			panic(where + " (keydown): Keys contains an empty key — e.key is never the empty string, the entry matches nothing")
		}
	}
	if ia.Scope == "" {
		panic(where + " (keydown): Scope is empty — the kernel resolves querySelector(scope) on every keydown and querySelector('') throws, so the listener would die on its first event")
	}
	if !iaSelector().MatchString(ia.Scope) {
		panic(fmt.Sprintf("%s (keydown): Scope %q must be a selector list of attribute selectors ([attr], [attr=\"v\"]), :not([attr]) and combinators — the grammar querySelector accepts, wider than a marker's", where, ia.Scope))
	}
}

func dedupeBehaviorRequires(name string, requires []string) []string {
	deduped := requires[:0]
	for _, r := range requires {
		if r == name {
			panic("registry.RegisterBehavior(" + name + "): a behaviour cannot require itself — the loader would wait on its own registration")
		}
		if !isValidBehaviorName(r) {
			panic(fmt.Sprintf("registry.RegisterBehavior(%s): requirement %q must match ^[a-z][a-z0-9-]{0,63}$ — it names a runtime module", name, r))
		}
		if !slices.Contains(deduped, r) {
			deduped = append(deduped, r)
		}
	}
	return deduped
}

func precomputeMarkerSubs(markers []string) []string {
	if len(markers) == 0 {
		return nil
	}
	subs := make([]string, 0, len(markers))
	for _, m := range markers {
		if sub := MarkerSubstring(m); sub != "" {
			subs = append(subs, sub)
		}
	}
	return subs
}

func storeBehaviorEntry(name string, e *BehaviorEntry) *Behavior {
	mu.Lock()
	defer mu.Unlock()
	if reservedBehaviorNames[name] {
		panic("registry.RegisterBehavior(" + name + "): the name belongs to an embedded runtime module — the two share one URL and one manifest")
	}
	if existing, ok := behaviors[name]; ok {
		if !sameBehavior(existing, e) {
			panic(fmt.Sprintf("registry.RegisterBehavior: duplicate name %q with a different definition. Pick a unique name in one of the two call sites\n"+
				"  existing: source=%s markers=%v idle=%v lazy=%v requires=%v interactions=%v\n"+
				"  new:      source=%s markers=%v idle=%v lazy=%v requires=%v interactions=%v",
				name, existing.sourceHash, existing.Markers, existing.Idle, existing.Lazy, existing.Requires, existing.Interactions, e.sourceHash, e.Markers, e.Idle, e.Lazy, e.Requires, e.Interactions))
		}
		return &Behavior{e: existing}
	}
	if frozen {
		panic("registry.RegisterBehavior(" + name + "): registered after the host built its manifest; register behaviours at package init")
	}
	behaviors[name] = e
	behaviorsCache = nil
	markerIndexCache = nil
	for _, m := range e.Markers {
		if attr, _, _, ok := parseBehaviorMarker(m); ok {
			behaviorMarkerAttrs[attr] = true
		}
	}
	return &Behavior{e: e}
}

// IsMarkerAttr reports whether name is the attribute of a registered marker.
func IsMarkerAttr(name string) bool {
	Prepare()
	mu.RLock()
	ok := behaviorMarkerAttrs[name]
	mu.RUnlock()
	return ok
}

// LookupBehavior returns the behaviour registered under name.
func LookupBehavior(name string) (*BehaviorEntry, bool) {
	Prepare()
	mu.RLock()
	e, ok := behaviors[name]
	mu.RUnlock()
	if !ok && ResolveBehavior(name) {
		mu.RLock()
		e, ok = behaviors[name]
		mu.RUnlock()
	}
	return e, ok
}

// Behaviors returns every registered behaviour, sorted by name.
func Behaviors() []*BehaviorEntry {
	Prepare()
	mu.RLock()
	if behaviorsCache != nil {
		out := slices.Clone(behaviorsCache)
		mu.RUnlock()
		return out
	}
	mu.RUnlock()

	mu.Lock()
	if behaviorsCache == nil {
		list := make([]*BehaviorEntry, 0, len(behaviors))
		for _, b := range behaviors {
			list = append(list, b)
		}
		sort.Slice(list, func(i, j int) bool { return list[i].Name < list[j].Name })
		behaviorsCache = list
	}
	out := slices.Clone(behaviorsCache)
	mu.Unlock()
	return out
}

// BehaviorMarkerMatch maps one precomputed HTML marker substring to its behavior name.
type BehaviorMarkerMatch struct {
	Sub  string
	Name string
}

// BehaviorMarkerIndex maps each data-* attribute name to its behaviors. Callers must not change it.
func BehaviorMarkerIndex() map[string][]BehaviorMarkerMatch { return markerIndexes().load }

// LazyIndex is BehaviorMarkerIndex for the LazyLoad selectors, each named by its class.
func LazyIndex() map[string][]BehaviorMarkerMatch { return markerIndexes().lazy }

type markerIndex struct {
	load, lazy map[string][]BehaviorMarkerMatch
}

func markerIndexes() *markerIndex {
	Prepare()
	mu.RLock()
	idx := markerIndexCache
	mu.RUnlock()
	if idx != nil {
		return idx
	}

	mu.Lock()
	defer mu.Unlock()
	if markerIndexCache == nil {
		idx := &markerIndex{load: make(map[string][]BehaviorMarkerMatch, len(behaviors)), lazy: map[string][]BehaviorMarkerMatch{}}
		for _, e := range behaviors {
			indexMarkers(idx.load, e.Name, e.markerSubs)
			for s, class := range e.Lazy {
				indexMarkers(idx.lazy, string(class), precomputeMarkerSubs([]string{s}))
			}
		}
		markerIndexCache = idx
	}
	return markerIndexCache
}

func indexMarkers(idx map[string][]BehaviorMarkerMatch, name string, subs []string) {
	for _, sub := range subs {
		attr, _, _ := strings.Cut(sub, "=")
		idx[attr] = append(idx[attr], BehaviorMarkerMatch{Sub: sub, Name: name})
	}
}

// MarkerSubstring returns a marker selector as it appears in rendered HTML.
func MarkerSubstring(selector string) string {
	attr, val, hasVal, ok := parseBehaviorMarker(selector)
	if !ok {
		return ""
	}
	if !hasVal {
		return attr
	}
	return attr + `="` + render.Escape(val) + `"`
}

func sameBehavior(a, b *BehaviorEntry) bool {
	return a.Name == b.Name && a.sourceHash == b.sourceHash && a.Idle == b.Idle && a.OnRequest == b.OnRequest && a.RootScoped == b.RootScoped && slices.Equal(a.Markers, b.Markers) && maps.Equal(a.Lazy, b.Lazy) && slices.Equal(a.Requires, b.Requires) && sameInteractions(a.Interactions, b.Interactions)
}

func sameInteractions(a, b []Interaction) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Event != b[i].Event || a[i].Selector != b[i].Selector || a[i].Scope != b[i].Scope || !slices.Equal(a[i].Keys, b[i].Keys) {
			return false
		}
	}
	return true
}
