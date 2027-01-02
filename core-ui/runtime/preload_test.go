package runtime

import (
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/registry"
)

func TestNeededModules_EmptyPage(t *testing.T) {
	if got := NeededModules(""); len(got) != 0 {
		t.Errorf("empty HTML should yield no modules, got %v", got)
	}
	if got := NeededModules("<html><body><h1>hi</h1></body></html>"); len(got) != 0 {
		t.Errorf("marker-free HTML should yield no modules, got %v", got)
	}
}

func TestNeededModules_SingleMarker(t *testing.T) {
	html := `<button data-cui-popover-anchor="bottom">Help</button>`
	got := NeededModules(html)
	want := []string{"popover"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("NeededModules(%q) = %v, want %v", html, got, want)
	}
}

func TestNeededModules_RPCMarkers(t *testing.T) {
	for _, html := range []string{
		`<button data-cui-rpc="/save">Save</button>`,
		`<form data-kiln-tool="build"></form>`,
	} {
		if got, want := NeededModules(html), []string{"rpc"}; !reflect.DeepEqual(got, want) {
			t.Errorf("NeededModules(%q) = %v, want %v", html, got, want)
		}
	}
}

func TestNeededModules_MultipleMarkersDedupSorted(t *testing.T) {
	// popover, widgets (twice), rpc (the retired toasts marker no
	// longer exists; rpc carries the toast-button dialect instead)
	html := `
		<button data-cui-open="m1">open</button>
		<div data-cui-widget="m1"></div>
		<button data-cui-rpc="/x" data-cui-rpc-signal="t">toast</button>
		<button data-cui-popover-anchor="auto">pop</button>
	`
	got := NeededModules(html)
	want := []string{"popover", "rpc", "widgets"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

// TestNeededModules_SSEOpensOnPushTargets pins the on-demand preload
// rule: a push target (an explicitly subscribed island, the offline banner that reads
// the stream's mirrored state) preloads the sse module, while the
// bare RPC island or availability meta — which every session-bearing page carries — must
// preload nothing.
func TestNeededModules_SSEOpensOnPushTargets(t *testing.T) {
	if got := NeededModules(`<div data-island="rpc-only"></div>`); len(got) != 0 {
		t.Errorf("RPC-only island must not preload SSE: %v", got)
	}
	if got, want := NeededModules(`<div data-island="live" data-cui-push></div>`), []string{"sse"}; !reflect.DeepEqual(got, want) {
		t.Errorf("island page: NeededModules = %v, want %v", got, want)
	}
	if got, want := NeededModules(`<div data-hui-system-offline="" hidden=""></div>`), []string{"sse"}; !reflect.DeepEqual(got, want) {
		t.Errorf("offline banner: NeededModules = %v, want %v", got, want)
	}
	if got := NeededModules(`<meta name="gofastr-sse" content="/__gofastr/sse?session=x">`); len(got) != 0 {
		t.Errorf("the availability meta must not preload the sse module: %v", got)
	}
}

// TestDemandLoadModuleNamesMatchEmbeddedModules enforces that every
// module declared in the Go-side demand-load table has a corresponding
// src/<name>.js file embedded. Catches typos and rename drift.
func TestDemandLoadModuleNamesMatchEmbeddedModules(t *testing.T) {
	embedded := map[string]bool{}
	for _, n := range ModuleNames() {
		embedded[n] = true
	}
	for _, name := range DemandLoadModuleNames() {
		if !embedded[name] {
			t.Errorf("demand-load table references module %q but core-ui/runtime/src/%s.js doesn't exist", name, name)
		}
	}
}

func runtimeJSMarkers(t *testing.T) (jsPairs map[demandLoadMarker]bool, jsModules map[string]bool) {
	t.Helper()
	src := composedRuntime(t)
	// Extract module names from the `{ name: 'foo', selector: '...' }`
	// entries inside the DEMAND-LOAD SCANNERS block.
	idx := strings.Index(string(src), "DEMAND-LOAD SCANNERS")
	if idx < 0 {
		t.Fatal("could not locate DEMAND-LOAD SCANNERS section in runtime.js")
	}
	block := string(src)[idx:]
	endIdx := strings.Index(block, "for (const m of")
	if endIdx > 0 {
		block = block[:endIdx]
	}
	re := regexp.MustCompile(`\{\s*name:\s*'([a-z0-9_-]+)',\s*selector:\s*'([^']*)'`)
	attr := regexp.MustCompile(`\[([a-z0-9-]+)`)
	matches := re.FindAllStringSubmatch(block, -1)
	jsModules = map[string]bool{}
	jsPairs = map[demandLoadMarker]bool{}
	for _, m := range matches {
		jsModules[m[1]] = true
		for _, a := range attr.FindAllStringSubmatch(m[2], -1) {
			jsPairs[demandLoadMarker{Marker: a[1], Module: m[1]}] = true
		}
	}
	return jsPairs, jsModules
}

// TestDemandLoadMarkersMatchRuntimeJS enforces the Go-side and
// JS-side demand-load tables stay aligned. The runtime.js file is the
// source of truth for the runtime behaviour; the Go table mirrors it
// for server-side preload emission. Drift here would mean some
// modules get preloaded but never executed (or vice-versa).
func TestDemandLoadMarkersMatchRuntimeJS(t *testing.T) {
	jsPairs, jsModules := runtimeJSMarkers(t)
	goPairs := map[demandLoadMarker]bool{}
	for _, p := range demandLoadMarkers {
		p.Lazy = ""
		goPairs[p] = true
		if !jsPairs[p] {
			t.Errorf("Go maps %s to %q but runtime.js does not", p.Marker, p.Module)
		}
	}
	for p := range jsPairs {
		if !goPairs[p] {
			t.Errorf("runtime.js maps %s to %q but the Go table does not", p.Marker, p.Module)
		}
	}
	if len(jsModules) == 0 {
		t.Fatal("no module names extracted from runtime.js demand-load block")
	}
	goModules := map[string]bool{}
	for _, n := range DemandLoadModuleNames() {
		goModules[n] = true
	}
	for n := range jsModules {
		if !goModules[n] {
			t.Errorf("runtime.js demand-loads %q but the Go table doesn't — preload won't fire for pages that use it", n)
		}
	}
	for n := range goModules {
		if !jsModules[n] {
			t.Errorf("Go demand-load table lists %q but runtime.js doesn't load it on demand — preload may waste bandwidth", n)
		}
	}
}

func TestNeededModules_StableSort(t *testing.T) {
	// Same input → same output ordering, regardless of map iteration.
	// (The retired data-cui-carousel marker loaded nothing; live
	// markers from three different modules keep the sort observable.)
	html := `<div data-cui-widget="x"></div><button data-cui-popover-anchor="auto">p</button><button data-cui-rpc="/x">r</button>`
	for range 50 {
		got := NeededModules(html)
		if !sort.StringsAreSorted(got) {
			t.Fatalf("NeededModules returned unsorted slice: %v", got)
		}
	}
}

func TestComputedDoesNotPreloadCompute(t *testing.T) {
	got := NeededModules(`<div data-cui-computed="a+b"></div>`)
	for _, m := range got {
		if m == "compute" {
			t.Fatalf("computed-only page preloaded compute: %v", got)
		}
	}
}

// A needed behaviour's requirements are preloaded with it,
// transitively: the primitive arrives with the adapters that bind
// through it, and a requirement of a requirement arrives too.
func TestNeededModulesIncludesRequirements(t *testing.T) {
	registry.IsolateForTest(t)
	registry.RegisterBehavior("grandparent", probeJS, registry.Markers("[data-gp]"))
	registry.RegisterBehavior("parent", probeJS, registry.Markers("[data-parent]"), registry.Requires("grandparent"))
	registry.RegisterBehavior("child", probeJS, registry.Markers("[data-child]"), registry.Requires("parent"))

	got := NeededModules(`<button data-child></button>`)
	if strings.Join(got, ",") != "child,grandparent,parent" {
		t.Fatalf("NeededModules = %v, want child,grandparent,parent", got)
	}
	// A page with only the parent's marker pulls the parent and its
	// requirement, not the dependent that needs the parent.
	got = NeededModules(`<div data-parent></div>`)
	if strings.Join(got, ",") != "grandparent,parent" {
		t.Fatalf("NeededModules = %v, want grandparent,parent", got)
	}
	// A page with neither marker preloads neither.
	if got = NeededModules(`<p>nothing</p>`); len(got) != 0 {
		t.Fatalf("NeededModules = %v, want none", got)
	}
}
