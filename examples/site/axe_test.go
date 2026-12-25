package main

// axe-core accessibility gate for every site page (desktop + mobile, light + dark).
// The reusable harness lives in framework/testkit/axetest.

import (
	"context"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/framework/testkit/axetest"
)

// axeComponentsAllowlist names axe-core rule IDs skipped ONLY on
// /components/* gallery pages. These are demo CONSTRUCTS (isolated components
// stacked on one page), not real-app a11y debt, and they do NOT apply
// anywhere else. Content, docs, and static pages scan with an EMPTY allowlist
// so a real heading-order / landmark defect there actually surfaces instead of
// being silently dropped by a gallery-scoped rule.
var axeComponentsAllowlist = map[string]string{
	// landmark-unique: a /components/<slug> demo legitimately renders MULTIPLE
	// instances of one landmark component (two Paginations stacked, sidebar +
	// TOC, etc.). Real app pages render one per landmark name; the duplication
	// is a gallery construct. The components themselves do the right thing.
	"landmark-unique": "demos render multiple instances of one landmark component on purpose",
	// landmark-complementary-is-top-level: ui.Callout (info variant),
	// ui.AnchoredRail, and ui.StepRail deliberately render complementary
	// landmarks (the framework's own tests mandate <aside role="complementary">
	// for info callouts). On /components/<slug> demo pages they appear nested
	// inside <main> rather than as a top-level region, a demo construct, not
	// an app-structure barrier (the content stays reachable and labelled). A
	// real app places one complementary region at the top level.
	//
	// NOTE: ui.Sidebar is NOT part of this justification, it renders a plain
	// <div>, not an <aside>, so it contributes no complementary landmark.
	"landmark-complementary-is-top-level": "framework Callout/AnchoredRail/StepRail landmarks used inline in component demos, not as top-level regions",
	// heading-order: the /components gallery shows each component in ISOLATION,
	// so the component's own internal heading (Card heading <h3>, EmptyState
	// title <h3>, Dropzone label <h3>) and nav-rail labels (<h6>) sit directly
	// under the page <h1> with no intervening <h2>. In a real page the
	// component lives inside a section <h2>, so the level doesn't skip, the
	// skip is a gallery construct, not a content-authoring defect.
	"heading-order": "gallery shows components in isolation, so their internal headings sit directly under the page h1",
}

// axeIsComponentsPage reports whether path is a component-gallery demo page,
// the only place the gallery-construct allowlist + region disable apply.
func axeIsComponentsPage(path string) bool {
	return strings.HasPrefix(path, "/components/")
}

// axeAllowlistFor returns the rule allowlist for a page: the gallery-construct
// skips apply only to /components/* pages; every other page scans with an empty
// allowlist so a real heading-order / landmark defect on content or docs
// surfaces instead of being masked by a gallery rule.
func axeAllowlistFor(path string) map[string]string {
	if axeIsComponentsPage(path) {
		return axeComponentsAllowlist
	}
	if path == "/headless/rail" {
		return map[string]string{
			"landmark-complementary-is-top-level": "headless.Rail demo renders an inline <aside> preview inside <main>, same gallery construct as /components/steprail",
		}
	}
	switch path {
	case "/headless/carousel", "/headless/multiselect", "/headless/numberinput", "/headless/pagination", "/headless/sidebar", "/headless/taginput":
		return map[string]string{
			"target-size": "unstyled raw browser-default headless preview intentionally ships zero CSS (and framework/headless marks internal control wrappers data-cui-internal so app @scope cannot style them); the styled /components/* wrappers enforce 44px touch targets",
		}
	}
	return nil
}

// axeScanOptsFor returns the ScanOption set for a page. The structurally-
// inapplicable `region` rule (a component-isolation demo may mount a fragment
// with no <main>) is disabled only on /components/* pages; content + docs
// pages evaluate it. WCAG 2.2 `target-size` is enabled on every page.
func axeScanOptsFor(path string) []axetest.ScanOption {
	if axeIsComponentsPage(path) {
		return []axetest.ScanOption{
			axetest.WithDisabledRules("region"),
			axetest.WithEnabledRules("target-size"),
		}
	}
	return []axetest.ScanOption{axetest.WithEnabledRules("target-size")}
}

// axePageAllowlist names component slugs whose pages open a transient widget
// axe can't measure (focus traps move the active element). Empty by default.
var axePageAllowlist = map[string]string{}

// axePages returns every /components/<slug> route (from the catalog) plus the
// key static surfaces and EVERY registered /docs/<slug> page. Docs routes are
// generated from flatDocs() in docs_catalog.go, the same source registerScreens
// iterates to mount the routes, so a newly added doc is scanned automatically
// (no drift between "routes that exist" and "routes scanned"). /kiln is a
// standalone marketing page, not a docs entry, so it is listed explicitly.
//
// Scanning the full docs catalog (~30 pages × 2 schemes) adds roughly a minute
// to the suite versus the old single-page sample; that is the cost of not
// letting a docs page regress un-scanned, and it is acceptable.
func axePages(t *testing.T) []string {
	t.Helper()
	var out []string
	for _, c := range componentCatalog {
		if _, ok := axePageAllowlist[c.Slug]; ok {
			continue
		}
		out = append(out, "/components/"+c.Slug)
	}
	// Every registered docs page, derived from the same catalog the routes
	// come from (flatDocs), so the gate and the router cannot drift.
	for _, d := range flatDocs() {
		out = append(out, docPagePath(d.Slug))
	}
	for _, g := range headlessGroups {
		for _, spec := range g.Specs {
			out = append(out, headlessPath(spec.Name))
		}
	}
	out = append(out,
		"/", "/docs/", "/examples", "/examples/workspace", "/examples/canvas", "/examples/workflow", "/kiln",
		"/seo", "/seo-bundle", "/components/", "/headless/",
		wizardDemoPath,
	)
	// The headless showcase pages, derived from the routes the screens
	// themselves enumerate (landingRoutes): both pages under every
	// registered theme, so a new theme is scanned, not remembered.
	for _, r := range landingRoutes {
		out = append(out, landingRoutePath(r.Segment), dashboardRoutePath(r.Segment))
	}
	sort.Strings(out)
	return out
}

// axeShard reads GOFASTR_AXE_SHARD, the knob that splits the gate across
// runners. Empty means the whole gate (shard 0 of 1).
func axeShard(t *testing.T) (shard, shards int) {
	t.Helper()
	shard, shards, err := parseAxeShard(os.Getenv("GOFASTR_AXE_SHARD"))
	if err != nil {
		t.Fatalf("GOFASTR_AXE_SHARD: %v", err)
	}
	return shard, shards
}

// pageResult is one unit of the axe gate's work list: a page at a viewport,
// scanned under both schemes on one page load, plus the violations its
// scans reported.
type pageResult struct {
	path       string
	viewport   string // "desktop" (1280) or "mobile" (390)
	violations []axetest.Violation
	err        string
}

func scanAxeItems(t *testing.T, base string, selected []pageResult) []pageResult {
	t.Helper()
	results := make([]pageResult, len(selected))
	n := min(2, len(selected))
	// Give each worker its own headless Chrome process (separate profile and
	// localStorage) so concurrent ScanSchemes calls toggling gofastr.colorScheme
	// never cross-talk via the runtime's storage listener.
	browsers := make([]context.Context, n)
	for i := range browsers {
		b := axetest.NewBrowser(t)
		// Warm Chrome on the long-lived browser context (a short-lived timeout
		// child would kill the browser when it expires → later pages cancel).
		if err := chromedp.Do(b, chromedp.Navigate("about:blank")); err != nil {
			t.Fatalf("chrome warm-up failed: %v", err)
		}
		browsers[i] = b
	}
	jobs := make(chan int, len(selected))
	for i := range selected {
		jobs <- i
	}
	close(jobs)
	var wg sync.WaitGroup
	for _, b := range browsers {
		wg.Add(1)
		go func(browser context.Context) {
			defer wg.Done()
			for idx := range jobs {
				it := selected[idx]
				it.violations, it.err = runAxeItem(t, browser, base, it.path, it.viewport)
				results[idx] = it
			}
		}(b)
	}
	wg.Wait()
	return results
}

func runAxeItem(t *testing.T, browser context.Context, base, path, viewport string) ([]axetest.Violation, string) {
	t.Helper()
	ctx, cancel := axetest.NewTabContext(browser, 60*time.Second)
	defer cancel()
	var actions []chromedp.Action[chromedp.Void]
	if viewport != "desktop" {
		actions = append(actions, chromedp.EmulateViewport(390, 844))
	}
	actions = append(actions, chromedp.Navigate(base+path), axetest.WaitReady())
	if err := chromedp.Do(ctx, actions...); err != nil {
		return nil, fmt.Sprintf("axe setup on %s (%s): %v", path, viewport, err)
	}
	vs, err := axetest.ScanSchemes(ctx, axetest.Schemes, axeAllowlistFor(path), axeScanOptsFor(path)...)
	if err != nil {
		return vs, fmt.Sprintf("axe on %s (%s): %v", path, viewport, err)
	}
	return vs, ""
}

// shardItems returns the items shard k of n scans: every index with
// i%n == k. An empty selection is an error, never a green no-op: a matrix
// entry whose shard count outnumbers the items would otherwise scan
// nothing and pass.
func shardItems(items []pageResult, shard, shards int) ([]pageResult, error) {
	var out []pageResult
	for i, it := range items {
		if i%shards == shard {
			out = append(out, it)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("shard %d/%d selected none of %d items", shard, shards, len(items))
	}
	return out, nil
}

// parseAxeShard accepts "" (everything) or "k/n" with 0 <= k < n. Anything
// else is an error: a mistyped value must fail the gate, never select
// nothing and pass.
func parseAxeShard(v string) (shard, shards int, err error) {
	if v == "" {
		return 0, 1, nil
	}
	k, n, ok := strings.Cut(v, "/")
	if !ok {
		return 0, 0, fmt.Errorf("want k/n, got %q", v)
	}
	shard, err = strconv.Atoi(k)
	if err != nil {
		return 0, 0, fmt.Errorf("want k/n with integer k, got %q", v)
	}
	shards, err = strconv.Atoi(n)
	if err != nil {
		return 0, 0, fmt.Errorf("want k/n with integer n, got %q", v)
	}
	if shards < 1 || shard < 0 || shard >= shards {
		return 0, 0, fmt.Errorf("want 0 <= k < n, got %q", v)
	}
	return shard, shards, nil
}

// TestAxe_AllPagesAreClean is the gate. It prints every page's violations
// before failing so the full slate is visible, not just the first.
func TestAxe_AllPagesAreClean(t *testing.T) {
	if testing.Short() {
		t.Skip("axe e2e: -short")
	}
	base := startE2EServer(t)
	pages := axePages(t)
	if len(pages) == 0 {
		t.Fatal("no pages discovered — axe gate is misconfigured")
	}
	// The work list is built in full, in a deterministic order, before any
	// page is scanned. GOFASTR_AXE_SHARD=k/n then keeps every n-th item from
	// k on, so the gate can split across runners and the union of the
	// shards is exactly the unsharded run. Interleaving (i mod n) rather than
	// slicing keeps the heavy docs pages spread across shards.
	var items []pageResult
	// Desktop pass: every page × both schemes at the browser's 1280×800 viewport.
	for _, p := range pages {
		items = append(items, pageResult{path: p, viewport: "desktop"})
	}
	// Mobile pass: curated subset × both schemes at 390×844. The full matrix
	// would double the suite, so only the pages whose responsive layout is most
	// likely to collapse tap targets below the 24px WCAG 2.2 target-size floor.
	mobileSubset := []string{
		"/", "/philosophy", "/get-started", "/components/", "/headless/",
		"/headless/button", "/headless/table", "/components/datatable",
		"/components/filtertoolbar", "/components/multiselect",
		"/components/recordsummary", "/components/metricband",
		"/components/toggleaction", "/components/pagination", "/examples/canvas", "/examples/workflow",
	}
	// The headless showcase joins the mobile pass from the same route
	// table (both pages under every theme): it is exactly the family
	// whose per-theme density options move tap targets.
	for _, r := range landingRoutes {
		mobileSubset = append(mobileSubset, landingRoutePath(r.Segment), dashboardRoutePath(r.Segment))
	}
	for _, p := range mobileSubset {
		items = append(items, pageResult{path: p, viewport: "mobile"})
	}
	shard, shards := axeShard(t)
	selected, err := shardItems(items, shard, shards)
	if err != nil {
		t.Fatalf("axe: %v", err)
	}
	results := scanAxeItems(t, base, selected)
	t.Logf("axe: shard %d/%d scanned %d of %d items", shard, shards, len(results), len(items))
	any := false
	for _, r := range results {
		if r.err != "" {
			t.Errorf("%s", r.err)
		}
		if len(r.violations) == 0 {
			continue
		}
		any = true
		t.Errorf("axe violations on %s [%s]:", r.path, r.viewport)
		for _, v := range r.violations {
			t.Errorf("  • [%s · %s · %s scheme] %s", v.ID, v.Impact, v.Scheme, v.Help)
			for _, n := range v.Nodes {
				snippet := n.HTML
				if len(snippet) > 160 {
					snippet = snippet[:160] + "…"
				}
				t.Errorf("    target=%v  html=%s", n.Target, snippet)
			}
		}
	}
	if any {
		t.Errorf("\nfix the violations OR (if a genuine demo construct) add the rule id " +
			"to axeRuleAllowlist with a justification in axe_test.go.")
	}
}
