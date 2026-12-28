// Package registry is the process-global catalog of component styles,
// behaviours, templates and data blocks the runtime loads on demand.
package registry

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"reflect"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/DonaldMurillo/gofastr/core-ui/runtime/minify"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
)

// LoadMode controls when a component's CSS is fetched by the browser.
type LoadMode int

const (
	// LoadAuto loads the sheet when its marker first renders.
	LoadAuto LoadMode = iota

	// LoadPrewarm is LoadAuto plus an idle-time prefetch.
	LoadPrewarm

	// LoadAlways links the sheet on every page.
	LoadAlways
)

// Entry is one row in the catalog.
type Entry struct {
	Name      string
	StyleFn   func(style.Theme) string
	Load      LoadMode
	unlayered bool

	mu           sync.Mutex
	versionCache map[string]string
	cssCache     map[string]string
	servedCache  map[string]string
}

// CSSFor returns the entry's CSS under theme, cached per theme.
func (e *Entry) CSSFor(theme style.Theme) string {
	return e.CSSForHash(theme, themeHash(theme))
}

// CSSForHash is CSSFor for a caller holding h, which must be style.ThemeHash(theme).
func (e *Entry) CSSForHash(theme style.Theme, h string) string {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.cssCache == nil {
		e.cssCache = make(map[string]string, 1)
		e.versionCache = make(map[string]string, 1)
	}
	if css, ok := e.cssCache[h]; ok {
		return css
	}
	css := e.StyleFn(theme)
	e.cssCache[h] = css
	return css
}

const kitLayer = "gofastr-kit"

// CSSLayerOrder declares the cascade order used by the host and kit sheets.
const CSSLayerOrder = "@layer gofastr-reset, " + kitLayer + ", gofastr-app;"

func (e *Entry) layerCSS(css string) string {
	if e.unlayered || strings.TrimSpace(css) == "" {
		return css
	}
	return CSSLayerOrder + "\n@layer " + kitLayer + " {\n" + css + "\n}"
}

// IsUnlayered reports whether this entry was registered without the default
// gofastr-kit cascade layer (for example, an @scope-owned style sheet).
func (e *Entry) IsUnlayered() bool { return e.unlayered }

const minifiedLayerPrefix = "@layer gofastr-reset,gofastr-kit,gofastr-app;@layer " + kitLayer + "{"

func (e *Entry) servedMinifiedCSS(css string) string {
	if e.unlayered || strings.TrimSpace(css) == "" {
		return minify.CSS(css)
	}
	return minifiedLayerPrefix + minify.CSS(css) + "}"
}

// ServedCSSFor returns browser CSS, layered by default and minified when minify.Enabled.
func (e *Entry) ServedCSSFor(theme style.Theme) string {
	return e.ServedCSSForHash(theme, themeHash(theme))
}

// ServedCSSForHash is ServedCSSFor with the theme hash supplied.
func (e *Entry) ServedCSSForHash(theme style.Theme, h string) string {
	if !minify.Enabled() {
		return e.layerCSS(e.CSSForHash(theme, h))
	}
	e.mu.Lock()
	if out, ok := e.servedCache[h]; ok {
		e.mu.Unlock()
		return out
	}
	css, hasRaw := e.cssCache[h]
	e.mu.Unlock()
	if !hasRaw {
		css = e.StyleFn(theme)
	}
	out := e.servedMinifiedCSS(css)
	e.mu.Lock()
	if e.servedCache == nil {
		e.servedCache = make(map[string]string, 1)
	}
	e.servedCache[h] = out
	e.mu.Unlock()
	return out
}

// ServedCSSNoCache returns the same bytes as ServedCSSForHash, reusing any
// cached entry for h without populating cssCache or servedCache on a miss.
func (e *Entry) ServedCSSNoCache(theme style.Theme, h string) string {
	minOn := minify.Enabled()
	e.mu.Lock()
	if minOn {
		if out, ok := e.servedCache[h]; ok {
			e.mu.Unlock()
			return out
		}
	}
	css, hasRaw := e.cssCache[h]
	e.mu.Unlock()
	if !hasRaw {
		css = e.StyleFn(theme)
	}
	if !minOn {
		return e.layerCSS(css)
	}
	return e.servedMinifiedCSS(css)
}

// VersionFor returns the content hash of the served CSS under theme.
func (e *Entry) VersionFor(theme style.Theme) string {
	return e.VersionForHash(theme, themeHash(theme))
}

// VersionForHash is VersionFor with the theme hash supplied.
func (e *Entry) VersionForHash(theme style.Theme, h string) string {
	e.mu.Lock()
	if v, ok := e.versionCache[h]; ok {
		e.mu.Unlock()
		return v
	}
	e.mu.Unlock()
	served := e.ServedCSSNoCache(theme, h)
	sum := hashThemeAndCSS(h, served)
	v := hex.EncodeToString(sum[:6])
	e.mu.Lock()
	if e.versionCache == nil {
		e.versionCache = make(map[string]string, 1)
	}
	e.versionCache[h] = v
	e.mu.Unlock()
	return v
}

func hashThemeAndCSS(h, served string) [sha256.Size]byte {
	hasher := sha256.New()
	_, _ = hasher.Write([]byte(h))
	var sep [1]byte
	_, _ = hasher.Write(sep[:])
	_, _ = io.WriteString(hasher, served)
	var sum [sha256.Size]byte
	hasher.Sum(sum[:0])
	return sum
}

// EvictTheme drops this entry's caches for hash.
func (e *Entry) EvictTheme(hash string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	delete(e.cssCache, hash)
	delete(e.versionCache, hash)
	delete(e.servedCache, hash)
}

// HasCachedTheme reports whether this entry holds CSS cached for hash.
func (e *Entry) HasCachedTheme(hash string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if _, ok := e.cssCache[hash]; ok {
		return true
	}
	_, ok := e.servedCache[hash]
	return ok
}

// Option configures an Entry at registration time.
type Option func(*Entry)

// WithLoad sets the load mode. Default is LoadAuto.
func WithLoad(m LoadMode) Option { return func(e *Entry) { e.Load = m } }

// WithUnlayeredCSS keeps an app-owned sheet outside the kit layer.
func WithUnlayeredCSS() Option { return func(e *Entry) { e.unlayered = true } }

// Style is the handle RegisterStyle returns.
type Style struct{ e *Entry }

// Name returns the registered name.
func (s *Style) Name() string { return s.e.Name }

// Entry returns the underlying Entry (for the catalog endpoint).
func (s *Style) Entry() *Entry { return s.e }

var (
	mu               sync.RWMutex
	entries          = map[string]*Entry{}
	eagerCache       []string
	behaviorsCache   []*BehaviorEntry
	markerIndexCache map[string][]BehaviorMarkerMatch
	frozen           bool

	prepareRunMu        sync.Mutex
	prepareMu           sync.Mutex
	preparers           []func()
	hasPreparers        atomic.Bool
	behaviorResolvers   []func(string) bool
	hasBehaviorResolver atomic.Bool
	templateResolvers   []func(string) bool
	hasTemplateResolver atomic.Bool
)

// OnPrepare registers a lazy initializer invoked before the first read or
// Freeze of the catalog; concurrent readers wait until it returns, so fn may
// register but must not read the catalog. Call it from init: a catalog built
// before the call never lists what fn registers.
func OnPrepare(fn func()) {
	if fn == nil {
		return
	}
	prepareMu.Lock()
	preparers = append(preparers, fn)
	hasPreparers.Store(true)
	prepareMu.Unlock()
}

// OnResolveBehavior registers a lazy behavior resolver consulted when a
// behavior name is looked up or required before its owning component rendered.
func OnResolveBehavior(fn func(name string) bool) {
	appendResolver(&behaviorResolvers, &hasBehaviorResolver, fn)
}

// ResolveBehavior invokes registered lazy behavior resolvers for name and
// reports whether name is now registered.
func ResolveBehavior(name string) bool {
	return runResolvers(&behaviorResolvers, &hasBehaviorResolver, name, func() bool {
		_, ok := behaviors[name]
		return ok
	})
}

// OnResolveTemplate registers a lazy template resolver consulted when a
// template name is requested before its owning package registered it.
func OnResolveTemplate(fn func(name string) bool) {
	appendResolver(&templateResolvers, &hasTemplateResolver, fn)
}

// ResolveTemplate invokes registered lazy template resolvers for name and
// reports whether name is now registered.
func ResolveTemplate(name string) bool {
	return runResolvers(&templateResolvers, &hasTemplateResolver, name, func() bool {
		_, ok := templates[name]
		return ok
	})
}

func appendResolver(dst *[]func(string) bool, flag *atomic.Bool, fn func(string) bool) {
	if fn == nil {
		return
	}
	prepareMu.Lock()
	*dst = append(*dst, fn)
	flag.Store(true)
	prepareMu.Unlock()
}

func runResolvers(src *[]func(string) bool, flag *atomic.Bool, name string, exists func() bool) bool {
	if !flag.Load() {
		return false
	}
	prepareMu.Lock()
	resolvers := slices.Clone(*src)
	prepareMu.Unlock()
	for _, fn := range resolvers {
		if !fn(name) {
			continue
		}
		mu.RLock()
		ok := exists()
		mu.RUnlock()
		if ok {
			return true
		}
	}
	return false
}

// Prepare runs every function OnPrepare queued and returns once they are done.
// Reads of the catalog call it themselves; a reader of another list those
// functions fill calls it first.
func Prepare() {
	if !hasPreparers.Load() {
		return
	}
	prepareRunMu.Lock()
	defer prepareRunMu.Unlock()
	for {
		prepareMu.Lock()
		if len(preparers) == 0 {
			hasPreparers.Store(false)
			prepareMu.Unlock()
			return
		}
		fns := preparers
		preparers = nil
		prepareMu.Unlock()
		for _, fn := range fns {
			fn()
		}
	}
}

// Freeze marks the catalog built; RegisterStyle and RegisterBehavior then refuse new names.
func Freeze() {
	Prepare()
	prepareMu.Lock()
	defer prepareMu.Unlock()
	mu.Lock()
	frozen = true
	mu.Unlock()
}

// RegisterBuiltins executes fn while temporarily permitting built-in style and
// behavior registrations even if Freeze was already called on a route that had
// not yet rendered a framework/ui component.
func RegisterBuiltins(fn func()) {
	prepareMu.Lock()
	defer prepareMu.Unlock()
	mu.Lock()
	wasFrozen := frozen
	frozen = false
	mu.Unlock()
	defer func() {
		mu.Lock()
		frozen = wasFrozen
		eagerCache = nil
		behaviorsCache = nil
		markerIndexCache = nil
		mu.Unlock()
	}()
	fn()
}

// RegisterStyle registers a component's stylesheet builder under a unique name and returns its handle.
func RegisterStyle(name string, fn func(style.Theme) string, opts ...Option) *Style {
	return registerStyle(name, fn, false, opts)
}

func registerStyle(name string, fn func(style.Theme) string, late bool, opts []Option) *Style {
	if !isValidBehaviorName(name) {
		panic(fmt.Sprintf("registry.RegisterStyle: name %q must match ^[a-z][a-z0-9-]{0,63}$ — it is a URL segment and the data-cui-comp marker value", name))
	}
	if fn == nil {
		panic("registry.RegisterStyle(" + name + "): StyleFn must be non-nil")
	}
	e := &Entry{Name: name, StyleFn: fn, Load: LoadAuto}
	for _, o := range opts {
		o(e)
	}
	mu.Lock()
	defer mu.Unlock()
	if existing, ok := entries[name]; ok {
		if !sameEntry(existing, e) {
			panic(fmt.Sprintf(
				"registry.RegisterStyle: duplicate name %q with different definition. Pick a unique name in one of the two call sites\n"+
					"  existing: load=%d styleFn=%s\n"+
					"  new:      load=%d styleFn=%s",
				name, existing.Load, fnLocation(existing.StyleFn), e.Load, fnLocation(e.StyleFn),
			))
		}
		return &Style{e: existing}
	}
	if frozen && !late {
		panic(fmt.Sprintf("registry: style %q registered after the component catalog froze; register styles at package init", name))
	}
	entries[name] = e
	eagerCache = nil
	return &Style{e: e}
}

// RegisterRuntimeStyle is RegisterStyle for a sheet built at run time, allowed after Freeze.
func RegisterRuntimeStyle(name string, fn func(style.Theme) string, opts ...Option) *Style {
	return registerStyle(name, fn, true, opts)
}

// Lookup returns the entry registered under name.
func Lookup(name string) (*Entry, bool) {
	Prepare()
	mu.RLock()
	e, ok := entries[name]
	mu.RUnlock()
	return e, ok
}

// All returns a snapshot of every registered entry, sorted by name.
func All() []*Entry {
	Prepare()
	mu.RLock()
	out := make([]*Entry, 0, len(entries))
	for _, e := range entries {
		out = append(out, e)
	}
	mu.RUnlock()
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// EvictTheme drops every entry's caches for hash.
func EvictTheme(hash string) {
	if hash == "" {
		return
	}
	mu.Lock()
	for _, e := range entries {
		e.EvictTheme(hash)
	}
	mu.Unlock()
}

func reset() {
	mu.Lock()
	defer mu.Unlock()
	entries = map[string]*Entry{}
	behaviors = map[string]*BehaviorEntry{}
	behaviorMarkerAttrs = map[string]bool{}
	eagerCache = nil
	behaviorsCache = nil
	markerIndexCache = nil
	templates = newTemplates()
	frozen = false
}

type testCleanup interface{ Cleanup(func()) }

// IsolateForTest gives the test an empty registry and restores the original
// when it ends; tests that use it must not run in parallel.
func IsolateForTest(t testCleanup) {
	prepareMu.Lock()
	savedPreparers := preparers
	savedResolvers := behaviorResolvers
	savedTemplateResolvers := templateResolvers
	preparers = nil
	behaviorResolvers = nil
	templateResolvers = nil
	hasPreparers.Store(false)
	hasBehaviorResolver.Store(false)
	hasTemplateResolver.Store(false)
	prepareMu.Unlock()

	mu.Lock()
	saved := entries
	savedBehaviors := behaviors
	savedMarkerAttrs := behaviorMarkerAttrs
	savedReserved := reservedBehaviorNames
	savedFrozen := frozen
	savedTemplates := templates
	savedDataBlocks := dataBlocks
	dataBlocks = map[string]dataBlock{}
	entries = map[string]*Entry{}
	behaviors = map[string]*BehaviorEntry{}
	behaviorMarkerAttrs = map[string]bool{}
	eagerCache = nil
	behaviorsCache = nil
	markerIndexCache = nil
	templates = newTemplates()
	frozen = false
	reservedBehaviorNames = map[string]bool{}
	mu.Unlock()
	t.Cleanup(func() {
		mu.Lock()
		entries = saved
		behaviors = savedBehaviors
		behaviorMarkerAttrs = savedMarkerAttrs
		reservedBehaviorNames = savedReserved
		templates = savedTemplates
		dataBlocks = savedDataBlocks
		eagerCache = nil
		behaviorsCache = nil
		markerIndexCache = nil
		frozen = savedFrozen
		mu.Unlock()

		prepareMu.Lock()
		preparers = savedPreparers
		behaviorResolvers = savedResolvers
		templateResolvers = savedTemplateResolvers
		hasPreparers.Store(len(preparers) > 0)
		hasBehaviorResolver.Store(len(behaviorResolvers) > 0)
		hasTemplateResolver.Store(len(templateResolvers) > 0)
		prepareMu.Unlock()
	})
}

func sameEntry(a, b *Entry) bool {
	return a.Name == b.Name &&
		a.Load == b.Load &&
		a.unlayered == b.unlayered &&
		fnPtr(a.StyleFn) == fnPtr(b.StyleFn)
}

func fnPtr(fn func(style.Theme) string) uintptr {
	return reflect.ValueOf(fn).Pointer()
}

func fnLocation(fn func(style.Theme) string) string {
	pc := reflect.ValueOf(fn).Pointer()
	rf := runtime.FuncForPC(pc)
	if rf == nil {
		return fmt.Sprintf("0x%x", pc)
	}
	file, line := rf.FileLine(pc)
	return fmt.Sprintf("%s (%s:%d)", rf.Name(), file, line)
}

func themeHash(t style.Theme) string { return style.ThemeHash(t) }
