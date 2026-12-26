package runtime

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"hash"
	"io"
	"slices"
	"strings"
	"sync"

	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/runtime/minify"
	"github.com/DonaldMurillo/gofastr/internal/mediatype"
)

// reservedEmbeddedModuleNames mirrors the .js files in src/ so package init
// reserves every embedded module name without referencing modulesFS (letting
// non-UI binaries dead-code-eliminate the embedded JS bundle). Guarded against
// drift by TestReservedEmbeddedModuleNamesMatchesSrcFS.
var reservedEmbeddedModuleNames = []string{
	"action",
	"actionloader",
	"activelink",
	"animate",
	"compute",
	"computed",
	"confirm",
	"desktop",
	"dragdismiss",
	"dropdown",
	"envelope",
	"formerrors",
	"intercept",
	"loading",
	"navguard",
	"overlay",
	"parts",
	"poll",
	"popover",
	"preload",
	"reveal",
	"rpc",
	"rtc",
	"sse",
	"sse-tabs",
	"textarea",
	"transition",
	"widgetfocus",
	"widgethelpers",
	"widgetlinks",
	"widgets",
	"ws",
}

var embeddedNameSet = func() map[string]struct{} {
	m := make(map[string]struct{}, len(reservedEmbeddedModuleNames))
	for _, n := range reservedEmbeddedModuleNames {
		m[n] = struct{}{}
	}
	return m
}()

func init() {
	registry.ReserveBehaviorNames(reservedEmbeddedModuleNames...)
}

var (
	behaviorCache      sync.Map
	behaviorHashCache  sync.Map
	embeddedModCache   sync.Map
	embeddedHashesOnce sync.Once
	embeddedHashes     map[string]string
	sha256Pool         = sync.Pool{New: func() any { return sha256.New() }}
)

type servedBehavior struct {
	sourceHash string
	served     string
	hash       string
}

type behaviorHashEntry struct {
	sourceHash string
	hash       string
}

func sha256Hex8(s string) string {
	hw := sha256Pool.Get().(hash.Hash)
	hw.Reset()
	_, _ = io.WriteString(hw, s)
	var sum [sha256.Size]byte
	out := hex.EncodeToString(hw.Sum(sum[:0])[:8])
	sha256Pool.Put(hw)
	return out
}

func sha256ServedJSHex8(raw string) string {
	hw := sha256Pool.Get().(hash.Hash)
	hw.Reset()
	minify.WriteServedJS(hw, raw)
	var sum [sha256.Size]byte
	out := hex.EncodeToString(hw.Sum(sum[:0])[:8])
	sha256Pool.Put(hw)
	return out
}

func behaviorModule(e *registry.BehaviorEntry) *servedBehavior {
	sh := e.SourceHash()
	if v, ok := behaviorCache.Load(e.Name); ok {
		if sb := v.(*servedBehavior); sb.sourceHash == sh {
			return sb
		}
	}
	src := minify.ServedJS(e.Source)
	h := sha256Hex8(src)
	sb := &servedBehavior{sourceHash: sh, served: src, hash: h}
	behaviorCache.Store(e.Name, sb)
	behaviorHashCache.Store(e.Name, behaviorHashEntry{sourceHash: sh, hash: h})
	return sb
}

func behaviorModuleHash(e *registry.BehaviorEntry) string {
	sh := e.SourceHash()
	if v, ok := behaviorHashCache.Load(e.Name); ok {
		if he := v.(behaviorHashEntry); he.sourceHash == sh {
			return he.hash
		}
	}
	if v, ok := behaviorCache.Load(e.Name); ok {
		if sb := v.(*servedBehavior); sb.sourceHash == sh {
			return sb.hash
		}
	}
	h := sha256ServedJSHex8(e.Source)
	behaviorHashCache.Store(e.Name, behaviorHashEntry{sourceHash: sh, hash: h})
	return h
}

func hasEmbeddedModule(name string) bool {
	_, ok := embeddedNameSet[name]
	return ok
}

func embeddedModule(name string) (string, bool) {
	if !hasEmbeddedModule(name) {
		return "", false
	}
	if v, ok := embeddedModCache.Load(name); ok {
		return v.(string), true
	}
	src, ok := loadOneEmbeddedModule(name)
	if !ok {
		return "", false
	}
	embeddedModCache.Store(name, src)
	return src, true
}

func registeredModule(name string) (string, bool) {
	e, ok := registry.LookupBehavior(name)
	if !ok {
		return "", false
	}
	return behaviorModule(e).served, true
}

func loadEmbeddedHashes() {
	out := make(map[string]string, len(reservedEmbeddedModuleNames))
	runtimeAssetsFS.WalkPrefix("src/", func(path string, data []byte) {
		if !strings.HasSuffix(path, ".js") {
			return
		}
		name := strings.TrimSuffix(strings.TrimPrefix(path, "src/"), ".js")
		raw := string(data)
		switch name {
		case "rpc":
			raw = mediatype.WithJSONResponseCheck(raw)
		case "envelope":
			raw = mediatype.WithHTMLResponseCheck(raw)
		}
		out[name] = sha256ServedJSHex8(raw)
	})
	embeddedHashes = out
}

// ModuleHash returns a module's version, eight hex bytes of SHA-256 over its served bytes, or "".
func ModuleHash(name string) string {
	if hasEmbeddedModule(name) {
		embeddedHashesOnce.Do(loadEmbeddedHashes)
		return embeddedHashes[name]
	}
	if e, ok := registry.LookupBehavior(name); ok {
		return behaviorModuleHash(e)
	}
	return ""
}

func embeddedModuleNames() []string {
	return slices.Clone(reservedEmbeddedModuleNames)
}

type behaviorManifest struct {
	Selectors    []string               `json:"s"`
	Idle         bool                   `json:"i,omitempty"`
	Requires     []string               `json:"r,omitempty"`
	Interactions []registry.Interaction `json:"x,omitempty"`
}

// BehaviorsJSON returns the behaviours block the kernel reads, or nil when none is registered.
func BehaviorsJSON() []byte {
	all := registry.Behaviors()
	if len(all) == 0 {
		return nil
	}
	out := make(map[string]behaviorManifest, len(all))
	for _, e := range all {
		if hasEmbeddedModule(e.Name) {
			panic("runtime: behaviour " + e.Name + " shadows an embedded runtime module of the same name")
		}
		if e.OnRequest {
			continue
		}
		out[e.Name] = behaviorManifest{Selectors: append([]string(nil), e.Markers...), Idle: e.Idle, Requires: append([]string(nil), e.Requires...), Interactions: append([]registry.Interaction(nil), e.Interactions...)}
	}
	validateRequirements(all)
	buf, err := json.Marshal(out)
	if err != nil {
		panic("runtime: the behaviours block cannot be marshalled: " + err.Error())
	}
	return buf
}

func validateRequirements(all []*registry.BehaviorEntry) {
	byName := make(map[string]*registry.BehaviorEntry, len(all))
	for _, e := range all {
		byName[e.Name] = e
	}
	const (
		white = 0
		gray  = 1
		black = 2
	)
	color := make(map[string]int, len(all))
	var visit func(e *registry.BehaviorEntry, path []string)
	visit = func(e *registry.BehaviorEntry, path []string) {
		switch color[e.Name] {
		case gray:
			panic("runtime: requirement cycle: " + strings.Join(append(path, e.Name), " -> "))
		case black:
			return
		}
		color[e.Name] = gray
		for _, r := range e.Requires {
			req, ok := byName[r]
			if !ok {
				if !hasEmbeddedModule(r) {
					panic("runtime: behaviour " + e.Name + " requires " + r + ", which is neither an embedded runtime module nor a registered behaviour")
				}
				continue
			}
			visit(req, append(path, e.Name))
		}
		color[e.Name] = black
	}
	for _, e := range all {
		visit(e, nil)
	}
}
