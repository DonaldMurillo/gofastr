package main

// axe-core accessibility gate for every site page (desktop + mobile, light + dark).
// The reusable harness lives in framework/testkit/axetest.

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/cdproto/target"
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
	case "/headless/carousel", "/headless/datepicker", "/headless/multiselect", "/headless/numberinput", "/headless/pagination", "/headless/sidebar", "/headless/taginput":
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

const defaultMaxAxeWorkers = 4

var (
	axePageTimeout    = 30 * time.Second
	axeDocsTimeout    = 2 * time.Minute
	axeCleanupTimeout = 10 * time.Second
)

// axeTimeoutFor bounds one page's scan under both schemes. A docs page can hold
// over 200 KB of markdown, and axe's time grows with the page.
func axeTimeoutFor(path string) time.Duration {
	if strings.HasPrefix(path, "/docs/") {
		return axeDocsTimeout
	}
	return axePageTimeout
}

// parseAxeWorkers accepts "" (default min(4, max(1, procs))) or a positive
// integer. Any other value is an error so a mistyped CI env fails loudly.
func parseAxeWorkers(v string, procs int) (int, error) {
	if v == "" {
		if procs < 1 {
			return 1, nil
		}
		if procs > defaultMaxAxeWorkers {
			return defaultMaxAxeWorkers, nil
		}
		return procs, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 {
		return 0, fmt.Errorf("want positive integer, got %q", v)
	}
	return n, nil
}

func axeWorkers(t *testing.T) int {
	t.Helper()
	n, err := parseAxeWorkers(os.Getenv("GOFASTR_AXE_WORKERS"), runtime.GOMAXPROCS(0))
	if err != nil {
		t.Fatalf("GOFASTR_AXE_WORKERS: %v", err)
	}
	return n
}

// scanAxeItems audits selected pages across workers concurrent workers sharing
// one headless Chrome. Each worker owns an isolated BrowserContext so dark/light
// localStorage updates in colorscheme.js never cross-talk across tabs, and reuses
// one preloaded window per worker (recreating it if any page errors).
func scanAxeItems(t *testing.T, browser context.Context, base string, selected []pageResult, workers int) []pageResult {
	t.Helper()
	if workers > len(selected) {
		workers = len(selected)
	}
	results := make([]pageResult, len(selected))
	jobs := make(chan int, len(selected))
	for i := range selected {
		jobs <- i
	}
	close(jobs)

	covBatch := axetest.NewCoverageBatch("")
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			runAxeWorker(t, browser, base, selected, covBatch, jobs, results)
		}()
	}
	wg.Wait()
	if err := covBatch.Flush(); err != nil {
		t.Logf("axe: flush coverage batch: %v", err)
	}
	return results
}

func openSiteAxeWorkerTab(browser context.Context, session *chromedp.Browser, bcID cdp.BrowserContextID) (context.Context, func(), error) {
	createCtx, createCancel := context.WithTimeout(browser, axePageTimeout)
	created, err := cdp.Call(createCtx, session, target.CreateTarget, target.CreateTargetParams{
		URL:              "about:blank",
		BrowserContextID: bcID,
		NewWindow:        new(true),
		Focus:            new(false),
		Width:            1280,
		Height:           800,
	})
	createCancel()
	if err != nil {
		return nil, nil, fmt.Errorf("create window: %w", err)
	}
	tabCtx, tabCancel := chromedp.NewContext(browser, chromedp.WithTargetID(created.TargetID))
	chromedp.FromContext(tabCtx).BrowserContextID = bcID
	cleanup := func() {
		tabCancel()
		if chromedp.FromContext(tabCtx).Target == nil {
			closeCtx, closeCancel := context.WithTimeout(browser, axeCleanupTimeout)
			defer closeCancel()
			_, _ = cdp.Call(closeCtx, session, target.CloseTarget, target.CloseTargetParams{TargetID: created.TargetID})
		}
	}
	// Attach on the long-lived tabCtx so canceling a child timeout never stops
	// Target.run for subsequent pages on this worker tab.
	attached := make(chan error, 1)
	go func() { attached <- chromedp.Do(tabCtx) }()
	select {
	case err := <-attached:
		if err != nil {
			cleanup()
			return nil, nil, fmt.Errorf("attach window: %w", err)
		}
	case <-time.After(axePageTimeout):
		cleanup()
		return nil, nil, fmt.Errorf("attach window: %w", context.DeadlineExceeded)
	}
	initCtx, initCancel := context.WithTimeout(tabCtx, axePageTimeout)
	err = chromedp.Do(initCtx,
		chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
			_, err := chromedp.Call(ctx, page.AddScriptToEvaluateOnNewDocument, page.AddScriptToEvaluateOnNewDocumentParams{
				Source: axetest.PreloadScript(),
			})
			return err
		}),
	)
	initCancel()
	if err != nil {
		cleanup()
		return nil, nil, fmt.Errorf("preload axe: %w", err)
	}
	return tabCtx, cleanup, nil
}

func runAxeWorker(t *testing.T, browser context.Context, base string, selected []pageResult, covBatch *axetest.CoverageBatch, jobs <-chan int, results []pageResult) {
	session := chromedp.FromContext(browser).Browser
	bcCtx, bcCancel := context.WithTimeout(browser, axePageTimeout)
	bc, err := cdp.Call(bcCtx, session, target.CreateBrowserContext, target.CreateBrowserContextParams{})
	bcCancel()
	if err != nil {
		t.Errorf("axe worker: create browser context: %v", err)
		return
	}
	defer func() {
		disposeCtx, disposeCancel := context.WithTimeout(browser, axeCleanupTimeout)
		defer disposeCancel()
		_, _ = cdp.Call(disposeCtx, session, target.DisposeBrowserContext, target.DisposeBrowserContextParams{
			BrowserContextID: bc.BrowserContextID,
		})
	}()

	var tabCtx context.Context
	var tabCleanup func()
	defer func() {
		if tabCleanup != nil {
			tabCleanup()
		}
	}()

	for idx := range jobs {
		it := selected[idx]
		if tabCtx == nil {
			var openErr error
			tabCtx, tabCleanup, openErr = openSiteAxeWorkerTab(browser, session, bc.BrowserContextID)
			if openErr != nil {
				it.err = fmt.Sprintf("axe setup on %s (%s): %v", it.path, it.viewport, openErr)
				results[idx] = it
				continue
			}
		}
		vs, err := scanAxeItemOnTab(tabCtx, base, it, covBatch)
		if err != nil {
			it.err = err.Error()
			// Reset the worker tab on error so a timed-out or broken page
			// cannot affect subsequent items on this worker.
			tabCleanup()
			tabCtx, tabCleanup = nil, nil
		}
		it.violations = vs
		results[idx] = it
	}
}

func scanAxeItemOnTab(tabCtx context.Context, base string, it pageResult, covBatch *axetest.CoverageBatch) ([]axetest.Violation, error) {
	w, h := int64(1280), int64(800)
	if it.viewport != "desktop" {
		w, h = 390, 844
	}
	ctx, cancel := context.WithTimeout(tabCtx, axeTimeoutFor(it.path))
	defer cancel()
	if err := chromedp.Do(ctx,
		chromedp.EmulateViewport(w, h),
		chromedp.Navigate(base+it.path),
		axetest.WaitReady(),
	); err != nil {
		return nil, fmt.Errorf("axe setup on %s (%s): %w", it.path, it.viewport, err)
	}
	opts := append(axeScanOptsFor(it.path), axetest.WithCoverageBatch(covBatch))
	vs, err := axetest.ScanSchemes(ctx, axetest.Schemes, axeAllowlistFor(it.path), opts...)
	if err != nil {
		return vs, fmt.Errorf("axe on %s (%s): %w", it.path, it.viewport, err)
	}
	return vs, nil
}

func scanAxeItemInContext(browser context.Context, session *chromedp.Browser, bcID cdp.BrowserContextID, base string, it pageResult) ([]axetest.Violation, error) {
	tabCtx, cleanup, err := openSiteAxeWorkerTab(browser, session, bcID)
	if err != nil {
		return nil, fmt.Errorf("axe setup on %s (%s): %w", it.path, it.viewport, err)
	}
	defer cleanup()
	return scanAxeItemOnTab(tabCtx, base, it, nil)
}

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
	skipShort(t)
	base := siteE2EServer(t)
	pages := axePages(t)
	if len(pages) == 0 {
		t.Fatal("no pages discovered — axe gate is misconfigured")
	}
	browser := axetest.NewBrowser(t)
	// Start Chrome on the LONG-LIVED browser context (a short-lived timeout
	// child would kill the browser when it expires → later pages cancel).
	chromedptest.MustDof(t, browser, "chrome warm-up failed", chromedp.Navigate("about:blank"))
	items := axeWorkList(pages)
	shard, shards := axeShard(t)
	selected, err := shardItems(items, shard, shards)
	if err != nil {
		t.Fatalf("axe: %v", err)
	}
	workers := axeWorkers(t)
	results := scanAxeItems(t, browser, base, selected, workers)
	t.Logf("axe: shard %d/%d workers=%d scanned %d of %d items", shard, shards, workers, len(results), len(items))
	reportAxeViolations(t, results)
}

// axeWorkList builds the full deterministic scan list before sharding: every
// page at desktop (1280×800), plus the responsive mobile subset (390×844) most
// likely to collapse tap targets below the 24px WCAG 2.2 target-size floor.
// GOFASTR_AXE_SHARD=k/n then keeps every n-th item from k on, so the gate can
// split across runners and the union of the shards is exactly the unsharded
// run. Interleaving (i mod n) rather than slicing keeps the heavy docs pages
// spread across shards.
func axeWorkList(pages []string) []pageResult {
	var items []pageResult
	for _, p := range pages {
		items = append(items, pageResult{path: p, viewport: "desktop"})
	}
	mobileSubset := []string{
		"/", "/philosophy", "/get-started", "/components/", "/headless/",
		"/headless/button", "/headless/table", "/components/datatable",
		"/components/filtertoolbar", "/components/multiselect",
		"/components/recordsummary", "/components/metricband",
		"/components/toggleaction", "/components/pagination", "/examples/canvas", "/examples/workflow",
	}
	for _, r := range landingRoutes {
		mobileSubset = append(mobileSubset, landingRoutePath(r.Segment), dashboardRoutePath(r.Segment))
	}
	for _, p := range mobileSubset {
		items = append(items, pageResult{path: p, viewport: "mobile"})
	}
	return items
}

func reportAxeViolations(t *testing.T, results []pageResult) {
	t.Helper()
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
			reportAxeViolation(t, v)
		}
	}
	if any {
		t.Errorf("\nfix the violations OR (if a genuine demo construct) add the rule id " +
			"to axeRuleAllowlist with a justification in axe_test.go.")
	}
}

func reportAxeViolation(t *testing.T, v axetest.Violation) {
	t.Helper()
	t.Errorf("  • [%s · %s · %s scheme] %s", v.ID, v.Impact, v.Scheme, v.Help)
	for _, n := range v.Nodes {
		snippet := n.HTML
		if len(snippet) > 160 {
			snippet = snippet[:160] + "…"
		}
		t.Errorf("    target=%v  html=%s", n.Target, snippet)
	}
}
