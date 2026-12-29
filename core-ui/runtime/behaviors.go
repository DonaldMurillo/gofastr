package runtime

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"sync"

	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/runtime/minify"
)

// reservedEmbeddedModuleNames mirrors src/ without linking modulesFS in non-UI binaries.
// TestReservedEmbeddedModuleNamesMatchesSrcFS checks the list.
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

func init() {
	registry.ReserveBehaviorNames(reservedEmbeddedModuleNames...)
}

var (
	embeddedModSetOnce sync.Once
	embeddedModSet     map[string]bool
	embeddedModCache   sync.Map
	embeddedHashCache  sync.Map
)

func isEmbeddedModule(name string) bool {
	embeddedModSetOnce.Do(func() {
		m := make(map[string]bool, len(reservedEmbeddedModuleNames))
		for _, n := range reservedEmbeddedModuleNames {
			m[n] = true
		}
		embeddedModSet = m
	})
	return embeddedModSet[name]
}

var (
	behaviorCache     sync.Map
	behaviorHashCache sync.Map
)

type servedBehavior struct {
	sourceHash string
	served     string
	hash       string
}

type behaviorHash struct {
	sourceHash string
	hash       string
}

func hashJS(src string) string {
	sum := sha256.Sum256([]byte(src))
	return hex.EncodeToString(sum[:8])
}

func behaviorModule(e *registry.BehaviorEntry) *servedBehavior {
	if v, ok := behaviorCache.Load(e.Name); ok {
		if sb := v.(*servedBehavior); sb.sourceHash == e.SourceHash() {
			return sb
		}
	}
	src := minify.ServedJS(e.Source)
	h := hashJS(src)
	sb := &servedBehavior{sourceHash: e.SourceHash(), served: src, hash: h}
	behaviorCache.Store(e.Name, sb)
	behaviorHashCache.Store(e.Name, &behaviorHash{sourceHash: sb.sourceHash, hash: h})
	return sb
}

func behaviorModuleHash(e *registry.BehaviorEntry) string {
	if v, ok := behaviorHashCache.Load(e.Name); ok {
		if bh := v.(*behaviorHash); bh.sourceHash == e.SourceHash() {
			return bh.hash
		}
	}
	if v, ok := behaviorCache.Load(e.Name); ok {
		if sb := v.(*servedBehavior); sb.sourceHash == e.SourceHash() {
			behaviorHashCache.Store(e.Name, &behaviorHash{sourceHash: sb.sourceHash, hash: sb.hash})
			return sb.hash
		}
	}
	h := hashJS(minify.ServedJS(e.Source))
	behaviorHashCache.Store(e.Name, &behaviorHash{sourceHash: e.SourceHash(), hash: h})
	return h
}

func embeddedModule(name string) (string, bool) {
	if !isEmbeddedModule(name) {
		return "", false
	}
	if v, ok := embeddedModCache.Load(name); ok {
		return v.(string), true
	}
	raw, ok := readEmbeddedModuleSource(name)
	if !ok {
		return "", false
	}
	served := minify.ServedJS(raw)
	embeddedModCache.Store(name, served)
	embeddedHashCache.Store(name, hashJS(served))
	return served, true
}

func registeredModule(name string) (string, bool) {
	e, ok := registry.LookupBehavior(name)
	if !ok {
		return "", false
	}
	return behaviorModule(e).served, true
}

// ModuleHash returns a module's version, eight hex bytes of SHA-256 over its served bytes, or "".
func ModuleHash(name string) string {
	if isEmbeddedModule(name) {
		if v, ok := embeddedHashCache.Load(name); ok {
			return v.(string)
		}
		if v, ok := embeddedModCache.Load(name); ok {
			h := hashJS(v.(string))
			embeddedHashCache.Store(name, h)
			return h
		}
		raw, ok := readEmbeddedModuleSource(name)
		if !ok {
			return ""
		}
		h := hashJS(minify.ServedJS(raw))
		embeddedHashCache.Store(name, h)
		return h
	}
	if e, ok := registry.LookupBehavior(name); ok {
		return behaviorModuleHash(e)
	}
	return ""
}

func embeddedModuleNames() []string {
	return append([]string(nil), reservedEmbeddedModuleNames...)
}

type behaviorManifest struct {
	Selectors    []string               `json:"s"`
	Idle         bool                   `json:"i,omitempty"`
	Requires     []string               `json:"r,omitempty"`
	Interactions []registry.Interaction `json:"x,omitempty"`
}

// BehaviorsJSON returns the behaviours block the kernel reads, or nil when none is registered.
func BehaviorsJSON() []byte {
	return behaviorsJSON(resolveRequiredBehaviors(registry.Behaviors()))
}

// RootManifests returns module hashes and behavior descriptors for a hydration root.
func RootManifests() ([]byte, []byte) {
	var scoped []*registry.BehaviorEntry
	hashes := make(map[string]string)
	for _, entry := range registry.Behaviors() {
		if entry.RootScoped {
			scoped = append(scoped, entry)
			hashes[entry.Name] = behaviorModuleHash(entry)
		}
	}
	data, err := json.Marshal(hashes)
	if err != nil {
		panic(err)
	}
	return data, behaviorsJSON(scoped)
}

func behaviorsJSON(all []*registry.BehaviorEntry) []byte {
	if len(all) == 0 {
		return nil
	}
	out := make(map[string]behaviorManifest, len(all))
	for _, e := range all {
		if isEmbeddedModule(e.Name) {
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

func resolveRequiredBehaviors(all []*registry.BehaviorEntry) []*registry.BehaviorEntry {
	for len(all) > 0 {
		if !resolveMissingRequirements(all) {
			return all
		}
		all = registry.Behaviors()
	}
	return all
}

func resolveMissingRequirements(all []*registry.BehaviorEntry) bool {
	present := make(map[string]bool, len(all))
	for _, e := range all {
		present[e.Name] = true
	}
	resolvedAny := false
	for _, e := range all {
		for _, r := range e.Requires {
			if present[r] || isEmbeddedModule(r) {
				continue
			}
			if registry.ResolveBehavior(r) {
				present[r] = true
				resolvedAny = true
			}
		}
	}
	return resolvedAny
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
				if _, embedded := embeddedModule(r); !embedded {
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
