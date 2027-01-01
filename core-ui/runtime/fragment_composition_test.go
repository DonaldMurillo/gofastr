package runtime

import (
	"io/fs"
	"os"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// fragmentSymbolDecl matches function/const/let/var declarations at every
// indentation depth. boot-embed has a nested IIFE, and rpc-stub declares its
// event-local values inside callbacks, so a fixed two-space prefix would leave
// both fragments unrepresented in the manifest.
var fragmentSymbolDecl = regexp.MustCompile(
	`(?m)^( +)(?:async\s+)?(?:function|const|let|var)\s+([A-Za-z_$][A-Za-z0-9_$]*)`,
)

// declaredSymbols returns every declaration name found in src, regardless of
// nesting. Anti-vacuity checks compare names; the manifest also records each
// declaration's indentation so nesting changes remain visible.
func declaredSymbols(src string) map[string]struct{} {
	out := map[string]struct{}{}
	for _, m := range fragmentSymbolDecl.FindAllStringSubmatch(src, -1) {
		out[m[2]] = struct{}{}
	}
	return out
}

var iifeBodySymbolDecl = regexp.MustCompile(
	`(?m)^  (?:async\s+)?(?:function|const|let|var)\s+([A-Za-z_$][A-Za-z0-9_$]*)`,
)

func iifeBodySymbols(src string) map[string]struct{} {
	out := map[string]struct{}{}
	for _, m := range iifeBodySymbolDecl.FindAllStringSubmatch(src, -1) {
		out[m[1]] = struct{}{}
	}
	return out
}

// symbolManifestPath is the checked-in reference for the symbol-completeness
// gate below.
const symbolManifestPath = "frag/SYMBOLS.txt"

// fragmentSymbolIndex renders the manifest form of what frag/*.js declares
// right now: one "<fragment>\t<indent>\t<symbol>" line per declaration,
// sorted. Declarations at every indentation depth are included, so nested
// fragments such as boot-embed and callback-only fragments such as rpc-stub
// cannot disappear from the gate.
func fragmentSymbolIndex(t *testing.T) string {
	t.Helper()
	entries, err := fs.ReadDir(fragFS, "frag")
	if err != nil {
		t.Fatalf("read frag dir: %v", err)
	}
	var lines []string
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".js") {
			continue
		}
		frag := strings.TrimSuffix(e.Name(), ".js")
		src, err := readFragment(frag)
		if err != nil {
			t.Fatalf("read fragment %q: %v", e.Name(), err)
		}
		for _, m := range fragmentSymbolDecl.FindAllStringSubmatch(src, -1) {
			lines = append(lines, frag+"\t"+strconv.Itoa(len(m[1]))+"\t"+m[2])
		}
	}
	sort.Strings(lines)
	return symbolManifestHeader + strings.Join(lines, "\n") + "\n"
}

func TestEveryFragmentHasSymbols(t *testing.T) {
	entries, err := fs.ReadDir(fragFS, "frag")
	if err != nil {
		t.Fatalf("read frag dir: %v", err)
	}
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".js") {
			continue
		}
		src, err := readFragment(strings.TrimSuffix(e.Name(), ".js"))
		if err != nil {
			t.Fatalf("read fragment %q: %v", e.Name(), err)
		}
		if len(declaredSymbols(src)) == 0 {
			t.Errorf("%s contributes no symbols, so the manifest gate would pass vacuously", e.Name())
		}
	}
}

const symbolManifestHeader = `# Symbol manifest for core-ui/runtime/frag/*.js — the reference for
# TestComposedRuntimeIsSymbolComplete. One "<fragment>\t<indent>\t<symbol>"
# line per function/const/let/var declaration at any indentation depth, sorted.
#
# This file is the gate's whole point: it is checked in, so DELETING a
# declaration from a fragment shows up here as a removed line that a human
# had to write.
#
# Regenerate (only when the change to the fragments is intentional):
#   GOFASTR_UPDATE_RUNTIME_SYMBOLS=1 go test ./core-ui/runtime/ -run TestComposedRuntimeIsSymbolComplete
#
`

// TestComposedRuntimeIsSymbolComplete guards against silent code loss in the
// fragments: every function/const/let/var declaration is pinned by fragment,
// indentation depth, and name in a checked-in manifest.
//
// What it catches: deleting or typo-renaming a declaration in any frag/*.js,
// including declarations nested inside functions or callbacks. The manifest
// is a checked-in artifact with its own regeneration flag, so the loss stays
// visible as a removed line in the diff that a reviewer has to accept.
//
// What it does NOT catch, and never claimed to: deleting the BODY of a
// declaration while keeping its name; object-literal method shorthand on the
// namespace (the attr/doc parity gate covers those); or any semantic
// regression. It is a "nothing vanished" check, not a behaviour check, the
// chromedp e2e suite is what covers behaviour.
func TestComposedRuntimeIsSymbolComplete(t *testing.T) {
	have := fragmentSymbolIndex(t)
	wantRaw, err := os.ReadFile(symbolManifestPath)
	if err != nil && !os.IsNotExist(err) {
		t.Fatalf("read %s: %v", symbolManifestPath, err)
	}
	want := strings.ReplaceAll(string(wantRaw), "\r\n", "\n")
	if have == want {
		return
	}
	if os.Getenv("GOFASTR_UPDATE_RUNTIME_SYMBOLS") != "" {
		if err := os.WriteFile(symbolManifestPath, []byte(have), 0o644); err != nil {
			t.Fatalf("rewrite %s: %v", symbolManifestPath, err)
		}
		t.Logf("%s regenerated from frag/*.js — re-run without "+
			"GOFASTR_UPDATE_RUNTIME_SYMBOLS to verify.", symbolManifestPath)
		return
	}

	inHave := map[string]int{}
	for _, l := range manifestLines(have) {
		inHave[l]++
	}
	var gone, added []string
	for _, l := range manifestLines(want) {
		if inHave[l] == 0 {
			gone = append(gone, l)
			continue
		}
		inHave[l]--
	}
	inWant := map[string]int{}
	for _, l := range manifestLines(want) {
		inWant[l]++
	}
	for _, l := range manifestLines(have) {
		if inWant[l] == 0 {
			added = append(added, l)
			continue
		}
		inWant[l]--
	}
	if len(gone) > 0 {
		t.Errorf("%d symbol declaration(s) pinned in %s are GONE from frag/*.js — either "+
			"code was silently lost, or the removal is deliberate and the manifest has to say so:\n  %s",
			len(gone), symbolManifestPath, strings.Join(gone, "\n  "))
	}
	if len(added) > 0 {
		t.Errorf("%d symbol declaration(s) in frag/*.js are missing from %s:\n  %s",
			len(added), symbolManifestPath, strings.Join(added, "\n  "))
	}
	if len(gone) == 0 {
		t.Logf("Regenerate with:\n  GOFASTR_UPDATE_RUNTIME_SYMBOLS=1 go test ./core-ui/runtime/ -run TestComposedRuntimeIsSymbolComplete")
	}
}

// manifestLines strips comments and blanks so the diff below reports symbols,
// not header prose.
func manifestLines(s string) []string {
	var out []string
	for l := range strings.SplitSeq(s, "\n") {
		if l == "" || strings.HasPrefix(l, "#") {
			continue
		}
		out = append(out, l)
	}
	return out
}

// TestEmbedCompositionOmitsNav is the structural half of "SPA navigation is
// disabled inside frames". The design decision was to enforce it by ABSENCE,
// the nav fragment is not composed, rather than by a runtime flag, precisely
// so a later refactor cannot re-enable it by flipping a boolean. This asserts
// the absence is real: not one of nav.js's top-level symbols may appear in the
// embed bundle.
func TestEmbedCompositionOmitsNav(t *testing.T) {
	navSrc, err := readFragment("nav")
	if err != nil {
		t.Fatalf("read nav fragment: %v", err)
	}
	navSymbols := iifeBodySymbols(navSrc)
	if len(navSymbols) == 0 {
		t.Fatal("no symbols parsed out of nav.js — the guard below would pass vacuously")
	}

	embedded, err := composeEmbed()
	if err != nil {
		t.Fatalf("composeEmbed: %v", err)
	}
	composed := iifeBodySymbols(embedded)

	var leaked []string
	for name := range navSymbols {
		if _, ok := composed[name]; ok {
			leaked = append(leaked, name)
		}
	}
	if len(leaked) > 0 {
		sort.Strings(leaked)
		t.Fatalf("the embed composition declares %d nav symbol(s) — SPA navigation is supposed to be impossible inside a frame BY ABSENCE:\n  %s",
			len(leaked), strings.Join(leaked, "\n  "))
	}

	// And the fragment that replaces it must be there, or the frame has no way
	// to receive its credential at all.
	if !strings.Contains(embedded, "gofastr-embed/1") {
		t.Error("the embed composition does not contain boot-embed's protocol marker")
	}
}

// TestBootToleratesAMissingNav pins the one cross-fragment reference that
// makes a nav-less composition possible. boot gates the activelink
// idle-load on nav's presence by probing the loadPage symbol; without the
// typeof probe the embed bundle throws a ReferenceError at boot and takes
// hydration, module loading and the CSS scanner down with it, a failure
// that looks like "the embed renders nothing".
func TestBootToleratesAMissingNav(t *testing.T) {
	src, err := fs.ReadFile(fragFS, "frag/boot.js")
	if err != nil {
		t.Fatalf("read boot fragment: %v", err)
	}
	if !strings.Contains(string(src), "typeof loadPage === 'function'") {
		t.Fatal("boot.js references a nav symbol without a typeof probe — the embed composition omits nav and would throw at boot")
	}
	// The old cross-fragment call must stay gone: active-link highlighting
	// was carved into src/activelink.js and boot must not call it bare.
	if strings.Contains(string(src), "updateActiveLink") {
		t.Fatal("boot.js references updateActiveLink — that symbol was carved out of core (src/activelink.js)")
	}
}

// TestRPCIsDemandLoaded pins the size carve: live compositions keep the
// delegation bridge, while the network implementation ships only as src/rpc.js.
// Static exports retain rpc-stub and must skip the shared marker scanner so an
// inert RPC control never requests a server-only module.
func TestRPCIsDemandLoaded(t *testing.T) {
	for name, order := range map[string][]string{
		"full":      fullFragmentOrder,
		"hydration": hydrationFragmentOrder,
		"root":      rootFragmentOrder,
		"embed":     embedFragmentOrder,
		"static":    staticFragmentOrder,
	} {
		if slices.Contains(order, "rpc") {
			t.Errorf("%s composition still embeds rpc instead of demand-loading it", name)
		}
	}
	if _, ok := Module("rpc"); !ok {
		t.Fatal("src/rpc.js is not embedded as a demand module")
	}

	boot, err := fs.ReadFile(fragFS, "frag/boot.js")
	if err != nil {
		t.Fatalf("read boot fragment: %v", err)
	}
	body := string(boot)
	if !strings.Contains(body, `{ name: 'rpc', selector: '[data-cui-rpc],[data-kiln-tool]' }`) {
		t.Error("boot marker scanner does not eagerly prefetch rpc for RPC and kiln controls")
	}
	if !strings.Contains(body, "document.__fuiStaticDispatch") {
		t.Error("shared RPC bridge does not preserve rpc-stub as the static-only dispatcher")
	}

	rpc, _ := Module("rpc")
	if strings.Contains(rpc, "document.addEventListener(") {
		t.Error("rpc demand module installs a document listener; core must own the single delegation site")
	}
}

// TestCompositionsShareByteIdenticalFragments is the anti-drift guard for the
// composer as a whole. Every bundle is assembled from the SAME files by the
// same function, so a fix applied to one composition cannot fail to reach
// another. This asserts the assembly really is file concatenation, if a
// composition ever grew a per-bundle transform, the substring check below stops
// being true and the divergence surfaces here rather than in production.
func TestCompositionsShareByteIdenticalFragments(t *testing.T) {
	for name, bundle := range map[string]struct {
		order   []string
		compose func() (string, error)
	}{
		"full":      {fullFragmentOrder, composeFull},
		"hydration": {hydrationFragmentOrder, composeHydration},
		"root":      {rootFragmentOrder, composeRoot},
		"static":    {staticFragmentOrder, composeStatic},
		"embed":     {embedFragmentOrder, composeEmbed},
	} {
		js, err := bundle.compose()
		if err != nil {
			t.Fatalf("compose %s: %v", name, err)
		}
		for _, frag := range bundle.order {
			data, err := readFragment(frag)
			if err != nil {
				t.Fatalf("read fragment %q: %v", frag, err)
			}
			if !strings.Contains(js, strings.TrimRight(data, "\n")) {
				t.Errorf("composition %q does not contain fragment %q verbatim", name, frag)
			}
		}
		if slices.Contains(bundle.order, "widgets-boot") && slices.Contains(bundle.order, "widgets-boot-static") {
			t.Errorf("composition %q includes both live and static widget boot", name)
		}
	}
}

// TestBootEmbedMeasuresContentNotViewport pins the height-report source.
//
// An embedded surface lives in an iframe the host page resizes to the height
// the frame reports. documentElement.scrollHeight is at least the viewport
// height, and that viewport IS the frame being resized, so measuring it feeds
// each report into the next measurement, and any full-height rule inside makes
// the panel ratchet open with a band of empty space under the content.
//
// This is a source-level check on purpose. The browser-level version is not
// worth having: by the time a test can observe the frame the ratchet has
// already settled, so two equal measurements prove nothing. What actually
// caught this was a screenshot, and what keeps it fixed is the pair of this
// check and TestEmbedLayoutIsNotViewportTall in core-ui/app.
func TestBootEmbedMeasuresContentNotViewport(t *testing.T) {
	src, err := fs.ReadFile(fragFS, "frag/boot-embed.js")
	if err != nil {
		t.Fatalf("read boot-embed fragment: %v", err)
	}
	body := string(src)
	// A denylist of four spellings was the previous shape of this gate, and it
	// could not see document.body.scrollHeight, root.scrollHeight,
	// visualViewport.height, getComputedStyle(docEl).height, or
	// observe(document.body), any one of which reopens the ratchet. Assert what
	// the measurement IS instead: every height-shaped read in this fragment has
	// to come from the root's own bounding box.
	heightRead := regexp.MustCompile(`(?:scrollHeight|offsetHeight|clientHeight|innerHeight|visualViewport|getComputedStyle)`)
	if m := heightRead.FindAllString(body, -1); len(m) > 0 {
		t.Errorf("boot-embed reads %v — the height report must be a function of the CONTENT, "+
			"not of the frame it is resizing, so the only permitted source is "+
			"root.getBoundingClientRect()", m)
	}
	// And the observer must watch the root, never the document or the body:
	// observing either means observing the thing the report resizes.
	observe := regexp.MustCompile(`observe\(\s*([A-Za-z_.]+)`)
	for _, m := range observe.FindAllStringSubmatch(body, -1) {
		if m[1] != "root" {
			t.Errorf("boot-embed observes %q; observing anything but the root is a feedback loop", m[1])
		}
	}
	if !strings.Contains(body, "root.getBoundingClientRect()") {
		t.Error("boot-embed does not measure the embed root's own extent")
	}
}

// The catalog's stylePath may already carry a query, an embed frame appends
// ?t=<variant> so component CSS resolves under the same theme as app.css.
// Appending the version with a hard-coded '?' folded both into one unparseable
// parameter, so the server saw an unknown theme key and no version at all: the
// frame silently served the app palette with caching disabled. Nothing in Go
// can catch that; the defect is in this line of JavaScript.
func TestKernelAppendsVersionWithTheRightSeparator(t *testing.T) {
	src, err := fs.ReadFile(fragFS, "frag/kernel.js")
	if err != nil {
		t.Fatalf("read kernel fragment: %v", err)
	}
	body := string(src)

	naive := regexp.MustCompile(`stylePath\s*\+\s*\([^)]*'\?v='`)
	if naive.MatchString(body) {
		t.Error("kernel.js appends the version with a hard-coded '?', which breaks any " +
			"stylePath that already has a query — the embed frame's ?t=<variant> is one")
	}
	if !strings.Contains(body, `indexOf('?')`) {
		t.Error("kernel.js does not choose its query separator; a stylePath carrying a " +
			"query would get a second '?'")
	}
}

// A click on an element carrying BOTH a signal-mutation attribute and
// data-cui-rpc must do the signal mutation only. One delegator used to own
// both branches and returned after the signal, so RPC was never consulted.
// Splitting them across signals.js and boot.js made two listeners fire on
// the same click; the bridge has to reproduce the original precedence.
func TestSignalMutationTakesPrecedenceOverRPC(t *testing.T) {
	boot, err := fs.ReadFile(fragFS, "frag/boot.js")
	if err != nil {
		t.Fatalf("read boot fragment: %v", err)
	}
	body := string(boot)
	idx := strings.Index(body, "document.__fuiGlobalDispatch = true")
	if idx < 0 {
		t.Fatal("could not locate the live RPC bridge in boot.js")
	}
	// Scan the click listener that follows the guard flag.
	end := strings.Index(body[idx:], "addEventListener('submit'")
	if end < 0 {
		end = len(body) - idx
	}
	click := body[idx : idx+end]
	if !strings.Contains(click, "data-cui-signal-set") {
		t.Error("the RPC bridge does not skip signal-mutation elements — a node with both attributes would fire the signal AND dispatch an RPC")
	}
}

// Every site that prevents the default action and THEN awaits the rpc
// module has to recover when the module never arrives, or it eats the
// user's click in silence. The document bridge in boot.js does this, and
// deliberately skips anything inside [data-cui-widget], so the
// widget-scoped listeners in src/widgets.js cannot be covered by it and
// must handle their own failure. They shipped with a bare `catch (_) {}`,
// which is exactly the swallow the bridge was written to prevent.
func TestWidgetRPCListenersRecoverFromMissingModule(t *testing.T) {
	src, ok := Module("widgets")
	if !ok {
		t.Fatal("widgets module not embedded")
	}
	// Each await of the rpc module (through core's page-checked _rpc
	// bridge) must be followed by a catch that calls one of the recovery
	// helpers rather than discarding the error.
	const await = "await NS._rpc("
	if n := strings.Count(src, await); n == 0 {
		t.Fatalf("no %q in the widgets module — did the delegation change?", await)
	}
	for i, seg := range strings.Split(src, await)[1:] {
		// Scan to the end of the enclosing try/catch.
		end := strings.Index(seg, "}")
		window := seg
		if end >= 0 {
			window = seg[:min(len(seg), end+220)]
		}
		if !strings.Contains(window, "_rpcFormFallback") {
			t.Errorf("rpc await #%d in src/widgets.js swallows a module-load failure — "+
				"call NS._rpcFormFallback() so the action is not lost silently:\n%s",
				i+1, window)
		}
	}
	// The helpers must actually be exported from core for the module to reach.
	boot, err := fs.ReadFile(fragFS, "frag/boot.js")
	if err != nil {
		t.Fatalf("read boot fragment: %v", err)
	}
	for _, sym := range []string{"__gofastr._rpc =", "__gofastr._rpcClick =", "__gofastr._rpcFormFallback"} {
		if !strings.Contains(string(boot), sym) {
			t.Errorf("boot.js does not expose %s — the widgets module cannot recover without it", sym)
		}
	}
	// Clicks go through core's _rpcClick, whose own catch is the recovery.
	if !strings.Contains(src, "NS._rpcClick(") {
		t.Error("src/widgets.js does not dispatch clicks through NS._rpcClick, whose catch reports a missing module")
	}
	_, click, _ := strings.Cut(string(boot), "__gofastr._rpcClick =")
	click, _, _ = strings.Cut(click, "\n  };")
	if _, recovery, _ := strings.Cut(click, "_rpc(n, 0, { on: n.checked }).catch(async () => {"); !strings.Contains(recovery, "await _warnModuleUnavailable('RPC');") {
		t.Errorf("_rpcClick swallows a module-load failure:\n%s", click)
	}
}

// TestHydrationEngineBoundary pins the progressive hydration engine boundary
// (#1360, #1400): every composition includes hydrate.js unchanged, only
// hydrate.js constructs a MutationObserver, hydrate.js names no host feature,
// boot-root.js does not monkey-patch _G.loadModule, and every fragment in
// every composition order appears after all of its declared dependencies.
func TestHydrationEngineBoundary(t *testing.T) {
	for name, order := range map[string][]string{
		"full":      fullFragmentOrder,
		"hydration": hydrationFragmentOrder,
		"root":      rootFragmentOrder,
		"static":    staticFragmentOrder,
		"embed":     embedFragmentOrder,
	} {
		checkCompositionHydrateAndDeps(t, name, order)
	}
	checkSingleMutationObserverFragment(t)
	checkHydrateFragmentIsHostAgnostic(t)
}

func checkCompositionHydrateAndDeps(t *testing.T, name string, order []string) {
	t.Helper()
	if !slices.Contains(order, "hydrate") {
		t.Errorf("composition %q omits shared hydrate fragment", name)
	}
	seen := make(map[string]bool, len(order))
	for _, frag := range order {
		def, ok := fragments[frag]
		if !ok {
			t.Errorf("composition %q references undeclared fragment %q", name, frag)
			continue
		}
		for _, dep := range def.deps {
			if !seen[dep] {
				t.Errorf("composition %q places %q before its dependency %q", name, frag, dep)
			}
		}
		seen[frag] = true
	}
}

func checkSingleMutationObserverFragment(t *testing.T) {
	t.Helper()
	entries, err := fs.ReadDir(fragFS, "frag")
	if err != nil {
		t.Fatalf("read frag dir: %v", err)
	}
	var observers []string
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".js") {
			continue
		}
		raw, err := fs.ReadFile(fragFS, "frag/"+e.Name())
		if err != nil {
			t.Fatalf("read %s: %v", e.Name(), err)
		}
		if strings.Contains(string(raw), "new MutationObserver") {
			observers = append(observers, e.Name())
		}
	}
	if !slices.Equal(observers, []string{"hydrate.js"}) {
		t.Errorf("new MutationObserver found in %v, want only [hydrate.js]", observers)
	}
}

func checkHydrateFragmentIsHostAgnostic(t *testing.T) {
	t.Helper()
	hydrateSrc, err := readFragment("hydrate")
	if err != nil {
		t.Fatalf("read hydrate fragment: %v", err)
	}
	for _, hostToken := range []string{
		"loadPage",
		"data-cui-rpc",
		"__fuiStaticDispatch",
		"data-component",
		"data-widget",
		"data-action",
		"scanAndLoadCSS",
		"loadComponentCSS",
		"toast",
	} {
		if strings.Contains(hydrateSrc, hostToken) {
			t.Errorf("frag/hydrate.js references host runtime token %q", hostToken)
		}
	}
	bootRootSrc, err := readFragment("boot-root")
	if err != nil {
		t.Fatalf("read boot-root fragment: %v", err)
	}
	if strings.Contains(bootRootSrc, "_G.loadModule") {
		t.Error("frag/boot-root.js reassigns _G.loadModule; scope enforcement belongs in frag/loader.js")
	}
}
