package runtime

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/runtime/internal/treegate"
)

const (
	// Core runtime gzip level-6 ceiling: pre-layout baseline (12718) plus each
	// itemised, un-carvable core addition (verified by TestCoreBudgetAtPreLayout).
	// Plain-site served-bytes tests in framework/uihost pin this exact number.
	coreGoalGZ = 12718 + 60 + 30 + 113 + 79 + 55 + 33 + 65 + 71 + 73 + 79 + 67 + 33 + 26 + 174 + 3 + 8 + 519 + 97 + 49 + 11 + 3 + 421 + 46 + 211 + 13 + 19 + 8 + 28 + 28 + 114 + 40 + 118 + 37 + 16 + 30 + 84 + 100 + 18 + 52 + 10 + 127 + 4 + 20 + 8 + 35 + 7 + 21 + 42 + 22 + 1 + 6 + 8 + 3 + 2 + 84 + 22 + 139 - 8 + 15 + 51 + 3 + 11 - 2 + 62 + 94 + 50 - 16 + 16 + 27 + 160 + 19 + 57 + 7 + 88 + 101 + 50 - 30 + 24 + 605 + 546 + 126 + 79 + 42 + 25 + 111 + 1017

	// Core runtime gzip level-1 ceiling (matches nginx's default gzip_comp_level=1
	// against TCP's initial congestion window). Carve into demand modules before raising.
	coreCongestionWindowGZ = 21365 + 148 + 1221
)

// TestCoreBudgetAtPreLayout pins the opt-in budget derivation: coreGoalGZ must equal
// the measured pre-layout baseline plus clearance and the named itemised entries below.
func TestCoreBudgetAtPreLayout(t *testing.T) {
	const preLayoutCoreGZ = 12718
	const clearanceGZ = 8
	itemised := map[string]int{
		"supersede rule + shared epoch + transition take/pick seams":                                                                 60,  // (l1: 99)
		"commit seam (_swapCommit delegation + wrapped sites)":                                                                       30,  // (l1: 15)
		"opt-in hand-off + delegation split + public push alias":                                                                     113, // (l1: 110)
		"p14 error pages apply through the swap path":                                                                                79,  // (l1: 113)
		"f2 pointer-modality focus ring":                                                                                             55,  // (l1: 83)
		"data-cui-open anchor guard (+chain residue)":                                                                                33,  // (l1: 23)
		"p7-c atomic seed merge":                                                                                                     65,  // (l1: 91)
		"kernel navHooks/epoch + transition row + deferred line + sse selector":                                                      71,  // (l1: 57)
		"ablation residue (declaration relocations)":                                                                                 73,  // (l1: 78)
		"scroll settle stylesheet wait + its stall bound":                                                                            79,  // (l1: 69)
		"scroll settle cancels on user intent, not anchoring drift":                                                                  67,  // (l1: 49)
		"first-nav pointer modality rides the delegated opts":                                                                        33,  // (l1: 34)
		"owned styles load by marker (data-cui-scope scan)":                                                                          26,  // (l1: 15)
		"nav waits for the incoming page's own sheets (_sheetsFor in _swapCommit)":                                                   174, // (l1: 220)
		"in-flight dedup joins only the live navigation (epoch-owned)":                                                               3,   // (l1: -20)
		"stale cleanup keeps the live dedup + one-shot bounded module wait":                                                          8,   // (l1: 23)
		"page head/language carriers, safe metadata application and cache replay":                                                    519, // (l1: 649)
		"runtime strings: kernel say() and the core fragments' calls":                                                                97,  // (l1: 189)
		"runtime strings follow the destination on soft nav (data-cui-strings)":                                                      49,  // (l1: -9)
		"Back keeps the page's runtime strings (live carrier, full-fetch cache)":                                                     11,  // (l1: 35)
		"failed-RPC signal text through say()":                                                                                       3,   // (l1: 13)
		"locale prefixes: unprefixed route lookups, prefixed fetches":                                                                421, // (l1: 531)
		"a policy redirect off the app loads that page (X-Gofastr-Document)":                                                         46,  // (l1: 61)
		"submitter-aware form bridge and native module-failure replay":                                                               211,
		"inherited base target preserves the native form browsing context":                                                           13,
		"module-failure replay keeps forms the browser would send as GET":                                                            19,
		"nav cache: session drop, no error replay, prefetch chain check, pane seed":                                                  28,
		"popstate compares every value of a query key":                                                                               28,
		"whole-document page seed on boot entry and document swaps":                                                                  114,
		"kernel formatNumber for {{n}} fills (toLocaleString on <html lang>)":                                                        40,  // (l1: 34)
		"plain replay narrows to the deepest shared layer's cell":                                                                    118, // (l1: 128)
		"a failed navigation rolls back to the page still shown (_navBase)":                                                          37,
		"the envelope keys no boot capture once core's navigator ran (_navShown)":                                                    16, // (l1: 7)
		"page title decodes only the header, never document.title (_title)":                                                          30, // (l1: 56)
		"attr signals: false removes a boolean attribute, live property writes":                                                      84,
		"route lookup honours typed segment constraints (:int, :uuid, ...)":                                                          100,
		"hash scroll falls back to the decoded fragment":                                                                             18,
		"route lookup decodes each segment as the server does (app.RoutePath)":                                                       52,
		"interaction bridge skips a modified key (browser shortcut)":                                                                 10,
		"component sheets: cascade order, retry, failed bundle, inserted markup":                                                     127, // (l1: 164)
		"boot seed own() keys; RPC bridge yields only to a mounted widget":                                                           4,   // (l1: -1)
		"nav click edges, forced-fetch join, Back across a hash jump, seed own()":                                                    20,  // (l1: 50)
		"boot's mount pass marks the elements it fired (_cuiM)":                                                                      8,   // (l1: 9)
		"CSRF security state survives metadata cleanup and cached replay":                                                            35,
		"page direction travels with the page head":                                                                                  7,
		"prefetch replay preserves live CSRF without changing cached events":                                                         21,
		"full-document session changes invalidate cached identities":                                                                 42,
		"fallback toast and signal hydration use implicit live roles":                                                                3,
		"navigation deduplicates the resolved URL including query and fragment":                                                      22,
		"navigation identity resolves against the document base":                                                                     1,
		"router marks its click ownership independently of signal prevention":                                                        6,
		"session invalidation and click ownership compress together":                                                                 8,
		"signal prevention preserves an earlier page click cancellation":                                                             2,
		"all four demand traps share rendered and inert focus eligibility":                                                           84,
		"trap eligibility falls back to client rects without checkVisibility":                                                        22,
		"focus eligibility without checkVisibility, native summaries, shared initial focus":                                          139,
		"trap eligibility and layer-7 navigation compress together":                                                                  -8,
		"signal role tokens (TestSignalRolesAvoidDuplicateLive)":                                                                     15,
		"static-action guards (TestStaticActionsSkipRequests)":                                                                       51,
		"static-action guards and role-only live regions together":                                                                   3,
		"bare-primary loading handoff (TestBarePrimaryLoading)":                                                                      11,
		"layer 8 and layers 6-7 compress together":                                                                                   -2,
		"navigation guard seams (_navAsk, _navPop)":                                                                                  62,
		"history entry tags (_entryTag, _adopt)":                                                                                     94,
		"__gofastr.replaceURL":                                                                                                       50,
		"navigation guards and layers 6-8 compress together":                                                                         -16,
		"fallback toast reads a string message as its title":                                                                         16,  // (l1: 29)
		"say() fills placeholders by i18n.Fill's name grammar":                                                                       27,  // (l1: 21)
		"a swap renders kept globals into its fresh bindings":                                                                        160, // (l1: 208)
		"navigate() and loadPage key the router on path+search":                                                                      19,  // (l1: 7)
		"a fetched document is parsed without its head sheets":                                                                       57,  // (l1: 54)
		"a bare signal-set name sets the empty string":                                                                               7,   // (l1: -14)
		"a head script's text is not read as tags":                                                                                   88,  // (l1: 121)
		"every core HTML write and script URL goes through the Trusted Types policy":                                                 101,
		"the kernel's _raise is the one manual-popover step":                                                                         50,
		"text and attr paint share one value-to-string expression":                                                                   -30,
		"kernel fetchPage and _serverActionFor pass redirect:'error'":                                                                24,
		"boot reload restore for disclosures, scroll containers, active TOC and window scroll":                                       605,
		"cold-submit snapshot, prototype-safe form helpers and dirty-form fallback guard":                                            546,
		"prototype-safe closest and FormData payload fallback guard":                                                                 126,
		"prototype-safe confirm WeakSet, _E non-Element guard and closestAttr":                                                       79,
		"data-action-submit honors defaultPrevented and data-cui-confirm":                                                            42,
		"data-action click delegator skips non-click data-action-type":                                                               25,
		"a slot a live feed fills is text on every seed path (_fedScan)":                                                             111,
		"partial inline CSS adoption, single-bundle CSS fallback, parallel module preload, global widgets skip and envelope prewarm": 1017,
	}
	sum := preLayoutCoreGZ + clearanceGZ
	for _, v := range itemised {
		sum += v
	}
	if coreGoalGZ != sum {
		t.Fatalf("coreGoalGZ = %d, but the measured pre-layout number (%d) plus the itemised pieces (%v) plus clearance (%d) = %d — the line moved without a measured, named entry", coreGoalGZ, preLayoutCoreGZ, itemised, clearanceGZ, sum)
	}
	// Anti-vacuity: the real bundle must actually sit under the line.
	core, err := RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	if got := gzipSize(t, core); got > coreGoalGZ {
		t.Fatalf("core runtime.js gzip = %d > line %d", got, coreGoalGZ)
	}
}

// TestPlainSiteLineMatchesCoreBudget keeps framework/uihost's served-bytes
// copy of the line equal to coreGoalGZ.
//
//gofastr:test-reads framework/uihost/plain_site_e2e_test.go
func TestPlainSiteLineMatchesCoreBudget(t *testing.T) {
	src, err := os.ReadFile(filepath.Join("..", "..", "framework", "uihost", "plain_site_e2e_test.go"))
	if err != nil {
		t.Fatal(err)
	}
	want := []byte(fmt.Sprintf("const coreLineGZ = %d\n", coreGoalGZ))
	if !bytes.Contains(src, want) {
		t.Fatalf("framework/uihost/plain_site_e2e_test.go must declare %q to match coreGoalGZ", bytes.TrimSpace(want))
	}
}

func coreBudgetViolation(t *testing.T, src string, budget int) (level, got, limit int) {
	t.Helper()
	if got := gzipSize(t, src); got > budget {
		return gzip.DefaultCompression, got, budget
	}
	if got := gzipSizeAt(t, src, gzip.BestSpeed); got > coreCongestionWindowGZ {
		return gzip.BestSpeed, got, coreCongestionWindowGZ
	}
	return 0, 0, 0
}

func TestCoreBudgetRejectsCliffOverflow(t *testing.T) {
	core, err := RuntimeJS()
	if err != nil {
		t.Fatalf("RuntimeJS: %v", err)
	}
	filler, ok := Module("envelope")
	if !ok {
		t.Fatal("envelope module not embedded")
	}
	if rpcMod, ok := Module("rpc"); ok {
		filler += rpcMod
	}

	const replacedTailBytes = 12288
	grown := core[:len(core)-replacedTailBytes]
	// Replacing a tail gives the fixture enough level-6 headroom to
	// build a level-1 cliff even when the real core sits below its goal.
	// Both size assertions below remain mandatory.
	const step = 64
	chunk := step
	for i := 0; i+chunk <= len(filler); {
		candidate := grown + filler[i:i+chunk]
		if gzipSize(t, candidate) > coreGoalGZ {
			if chunk <= 1 {
				break
			}
			chunk /= 2
			continue
		}
		grown = candidate
		i += chunk
	}
	defaultSize := gzipSize(t, grown)
	bestSpeedSize := gzipSizeAt(t, grown, gzip.BestSpeed)
	if defaultSize > coreGoalGZ {
		t.Fatalf("fixture exceeds the level-6 budget: %d > %d", defaultSize, coreGoalGZ)
	}
	if bestSpeedSize <= coreCongestionWindowGZ {
		t.Fatalf("fixture does not cross the level-1 congestion window: %d <= %d", bestSpeedSize, coreCongestionWindowGZ)
	}

	level, _, _ := coreBudgetViolation(t, grown, coreGoalGZ)
	if level != gzip.BestSpeed {
		t.Fatalf("core budget accepted %d bytes at level 6 although level 1 is %d bytes, past the %d-byte congestion window",
			defaultSize, bestSpeedSize, coreCongestionWindowGZ)
	}
}

// Per-module gzip size budget: pins core <= coreGoalGZ at level 6,
// core <= coreCongestionWindowGZ at level 1, and every demand module <= 3 KB
// (or its explicit override). Registered behaviours are checked in internal/treegate.
func TestRuntimeModuleSizeBudgets(t *testing.T) {
	const moduleGoalGZ = treegate.ModuleGoalGZ
	moduleOverrides := map[string]int{
		"sse":        1568,
		"sse-tabs":   2152,
		"envelope":   8345,
		"widgets":    4291,
		"intercept":  4275,
		"loading":    1400,
		"parts":      2422,
		"transition": 1491,
		"rpc":        5598,
		"rtc":        3298,
	}
	const coreOverride = 0

	core, err := RuntimeJS()
	if err != nil {
		t.Fatalf("RuntimeJS: %v", err)
	}
	coreBudget := coreOverride
	if coreBudget == 0 {
		coreBudget = coreGoalGZ
	}
	level, got, limit := coreBudgetViolation(t, core, coreBudget)
	switch level {
	case gzip.DefaultCompression:
		t.Errorf("core runtime.js gzip = %d bytes — exceeds %d byte budget (goal %d)", got, limit, coreGoalGZ)
	case gzip.BestSpeed:
		t.Errorf("core runtime.js gzip at level 1 = %d bytes — exceeds the %d-byte initial congestion window; carve a feature into a demand module first, and if it cannot be carved, move the line by the smallest step that fits and say in the commit what bought it", got, limit)
	}

	for _, name := range ModuleNames() {
		if _, registered := registry.LookupBehavior(name); registered {
			continue
		}
		src, ok := Module(name)
		if !ok {
			t.Errorf("module %q not embedded", name)
			continue
		}
		budget := moduleGoalGZ
		if o, ok := moduleOverrides[name]; ok {
			budget = o
		}
		if got := gzipSize(t, src); got > budget {
			t.Errorf("module %s gzip = %d bytes — exceeds %d byte budget (goal %d)", name, got, budget, moduleGoalGZ)
		}
	}
}

func TestComputeModuleSizeBudget(t *testing.T) {
	const budgetGZ = 3 * 1024
	src, ok := Module("compute")
	if !ok {
		t.Fatal("compute module not embedded")
	}
	got := gzipSize(t, src)
	t.Logf("compute module gzip = %d bytes", got)
	if got > budgetGZ {
		t.Fatalf("compute module gzip = %d bytes — exceeds %d byte budget", got, budgetGZ)
	}
}

// Typical-page payload budget: core + widgets.js. Prevents features migrating out of
// core into widgets.js to keep core small while bloating realistic first-load cost.
func TestTypicalPagePayloadBudget(t *testing.T) {
	const typicalBudgetGZ = 20*1024 + 173 + 25 + 26 + 735 + 563 + 85 + 246 + 161 + 80 + 42 + 25 + 110 + 1018 + 168

	core, err := RuntimeJS()
	if err != nil {
		t.Fatalf("RuntimeJS: %v", err)
	}
	widgets, ok := Module("widgets")
	if !ok {
		t.Fatal("widgets module not embedded")
	}
	got := gzipSize(t, core) + gzipSize(t, widgets)
	if got > typicalBudgetGZ {
		t.Errorf("typical page payload (core+widgets) gzip = %d bytes — exceeds %d byte budget; carve a feature into a demand module first, and if it cannot be carved, move the line by the smallest step that fits and say in the commit what bought it", got, typicalBudgetGZ)
	}
}

// Embed budgets: loader (runs on host page, tightest budget) and frame runtime
// (must stay smaller than the full runtime because embed omits nav).
func TestEmbedSizeBudgets(t *testing.T) {
	const (
		loaderBudgetGZ = 1536
		frameBudgetGZ  = 12*1024 + 1002 + 118 + 285
	)

	loader, err := EmbedLoaderJS()
	if err != nil {
		t.Fatalf("EmbedLoaderJS: %v", err)
	}
	if got := gzipSize(t, loader); got > loaderBudgetGZ {
		t.Errorf("embed loader gzip = %d bytes — exceeds %d byte budget; move the behaviour into boot-embed rather than raising the line, the loader runs on someone else's page", got, loaderBudgetGZ)
	} else {
		t.Logf("embed loader gzip = %d bytes (budget %d)", got, loaderBudgetGZ)
	}

	frame, err := EmbedJS()
	if err != nil {
		t.Fatalf("EmbedJS: %v", err)
	}
	if got := gzipSize(t, frame); got > frameBudgetGZ {
		t.Errorf("embed runtime gzip = %d bytes — exceeds %d byte budget", got, frameBudgetGZ)
	} else {
		t.Logf("embed runtime gzip = %d bytes (budget %d)", got, frameBudgetGZ)
	}

	full, err := RuntimeJS()
	if err != nil {
		t.Fatalf("RuntimeJS: %v", err)
	}
	if gzipSize(t, frame) >= gzipSize(t, full) {
		t.Errorf("embed runtime (%d gz) is not smaller than the full runtime (%d gz) — embed omits nav, so it must be", gzipSize(t, frame), gzipSize(t, full))
	}
}

// gzipSize measures at gzip level 6 (DefaultCompression), matching standard proxies/CDNs.
func gzipSize(t *testing.T, s string) int {
	t.Helper()
	return gzipSizeAt(t, s, gzip.DefaultCompression)
}

func gzipSizeAt(t *testing.T, s string, level int) int {
	t.Helper()
	var buf bytes.Buffer
	w, err := gzip.NewWriterLevel(&buf, level)
	if err != nil {
		t.Fatalf("gzip writer at level %d: %v", level, err)
	}
	if _, err := w.Write([]byte(s)); err != nil {
		t.Fatalf("gzip write: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("gzip close: %v", err)
	}
	return buf.Len()
}
