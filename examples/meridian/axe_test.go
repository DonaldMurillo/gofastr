package main

// =============================================================================
// axe-core accessibility gate for the Meridian flagship app.
//
// Meridian is the design-system completeness canary (AGENTS.md hard rule 9):
// every surface, marketing, auth, app, admin, is scanned under BOTH color
// schemes, plus the first OPEN-WIDGET scan in the repo (the Quick-add modal
// scanned in its open state). The reusable harness lives in internal/axetest;
// this file owns only the page list, the allowlist, and the gate.
//
// Run ISOLATED, never parallel with other chromedp suites:
//
//	go test ./examples/meridian/ -run TestAxeMeridian
//
// Unlike the site's component gallery, Meridian is a real app: gallery-style
// allowlist justifications (heading skips from isolated components, duplicate
// landmarks from stacked demos) do NOT apply, fix violations at the right
// layer (framework/ui or core-ui upstream; or the screen if the app composed
// wrong) and keep the allowlist for genuine false positives only.
// =============================================================================

import (
	"context"
	"encoding/json"
	"fmt"
	"runtime"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/framework/testkit/axetest"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

// axeAllowlist names axe-core rule IDs deliberately skipped, with a
// justification. Starts EMPTY. Meridian is a real app, so every violation is
// fixed at its source, not tolerated. Add an entry ONLY for a genuine false
// positive or a documented framework-level design decision, and report it
// prominently in the gate output + final report rather than burying it.
var axeAllowlist = map[string]string{}

// axeFirstDetailID navigates to listPath, finds the first table "View" link
// pointing under basePath, and returns the record id (the last path segment).
// Used to pick a real seeded customer / invoice for the detail-page scans.
func axeFirstDetailID(t *testing.T, browser context.Context, base, listPath, basePath string) string {
	t.Helper()
	ctx, cancel := axetest.NewTab(t, browser)
	defer cancel()
	// Login once set the session cookie for the whole browser, so this fresh
	// tab is already authenticated.
	var href string
	chromedptest.MustDof(t, ctx, fmt.Sprintf("discover detail id on %s", listPath),
		chromedp.Navigate(base+listPath),
		chromedp.WaitVisible(chromedp.CSS(`.fui-data-table`)),
		axetest.WaitReady(),
		chromedptest.EvalInto(`(() => {
			const sel = '.fui-data-table a[href^="`+basePath+`/"]';
			const links = [...document.querySelectorAll(sel)];
			// Skip /create (and the retired /new, /edit) paths — the link
			// column and row menu render record links, but guard against
			// the toolbar's New button slipping inside the selector.
			const view = links.find(a => {
				const h = a.getAttribute('href') || '';
				return !h.endsWith('/create') && !h.endsWith('/new') && !h.endsWith('/edit') && !h.includes('/edit/');
			});
			return view ? view.getAttribute('href') : '';
		})()`, &href),
	)
	if href == "" {
		t.Fatalf("no detail link on %s under %s: is the entity seeded?", listPath, basePath)
	}
	return strings.TrimPrefix(href, basePath+"/")
}

// axeAdminEntityTables discovers every entity exposed in the admin back-office
// by scraping the admin sidebar, which lists one link per entity it mounts
// at /admin/entities/<table>. The scan set comes from the running app's
// actual exposure rather than a hand-maintained list: add an entity and its
// list and create screens are scanned with no test edit. Must run AFTER
// e2eLogin (admin pages are auth-gated).
func axeAdminEntityTables(t *testing.T, browser context.Context, base string) []string {
	t.Helper()
	ctx, cancel := axetest.NewTab(t, browser)
	defer cancel()
	var raw string
	chromedptest.MustDof(t, ctx, "discover admin entities",
		chromedp.Navigate(base+"/admin/entities/customers"),
		axetest.WaitReady(),
		// Collect entity-base hrefs (exactly /admin/entities/<table>, no /create
		// or /<id> suffix) from the page, dedupe, sort.
		chromedptest.EvalInto(`(() => {
			const re = /^\/admin\/entities\/[^/?]+$/;
			const seen = new Set();
			for (const a of document.querySelectorAll('a[href^="/admin/entities/"]')) {
				const h = a.getAttribute('href') || '';
				if (re.test(h)) seen.add(h.split('/')[3]);
			}
			return JSON.stringify([...seen].sort());
		})()`, &raw),
	)
	var tables []string
	if err := json.Unmarshal([]byte(raw), &tables); err != nil {
		t.Fatalf("parse admin entities %q: %v", raw, err)
	}
	if len(tables) == 0 {
		t.Fatal("no admin entities discovered from the /admin/entities/customers sidebar: is AllEntities wired?")
	}
	return tables
}

// axeAdminRowID navigates to an admin entity list and returns the first
// row's id (the row element's id attribute), so a real seeded record's
// screen is scanned too.
func axeAdminRowID(t *testing.T, browser context.Context, base, table string) string {
	t.Helper()
	listPath := "/admin/entities/" + table
	ctx, cancel := axetest.NewTab(t, browser)
	defer cancel()
	var id string
	chromedptest.MustDof(t, ctx, fmt.Sprintf("discover admin row id on %s", listPath),
		chromedp.Navigate(base+listPath),
		chromedp.WaitVisible(chromedp.CSS(`tbody tr[id]`)),
		chromedptest.EvalInto(`document.querySelector('tbody tr[id]')?.id || ''`, &id),
	)
	if id == "" {
		t.Fatalf("no admin row on %s: is %s seeded?", listPath, table)
	}
	return id
}

// axeReport emits one t.Errorf line per violation node so the full slate is
// visible, not just the first failure. Returns true if any violations fired.
func axeReport(t *testing.T, label, path string, vs []axetest.Violation) bool {
	t.Helper()
	if len(vs) == 0 {
		return false
	}
	t.Errorf("axe violations on %s [%s]:", path, label)
	for _, v := range vs {
		t.Errorf("  • [%s · %s · %s scheme] %s", v.ID, v.Impact, v.Scheme, v.Help)
		for _, n := range v.Nodes {
			snippet := n.HTML
			if len(snippet) > 160 {
				snippet = snippet[:160] + "…"
			}
			t.Errorf("    target=%v  html=%s\n%s", n.Target, snippet, n.FailureSummary)
		}
	}
	return true
}

// meridianAnonPages are the pages a visitor reaches signed out: marketing,
// the guest-only auth pages, and the public SDK docs (sdkdocs.Mount). The
// axe and no-JS gates both check them before signing in, since guestPolicy
// bounces a signed-in visitor from /login and /signup to /app.
var meridianAnonPages = []string{
	"/", "/pricing", "/about", "/terms", "/privacy",
	"/login", "/signup",
	"/docs/api", "/docs/api/auth", "/docs/api/errors",
	"/docs/api/entities/customers",
}

// meridianAppPages are the signed-in app screens, with a real seeded
// customer and invoice for the detail screens.
func meridianAppPages(customerID, invoiceID string) []string {
	return []string{
		"/app", "/app/customers", "/app/customers/" + customerID,
		"/app/invoices", "/app/invoices/" + invoiceID, "/app/subscriptions",
		"/app/webhooks", "/app/webhooks/new",
	}
}

// meridianAdminPages are the admin back-office screens: the dashboard,
// queue, audit and revenue pages, a list and a create screen per entity
// the admin sidebar lists, and a seeded customer's record (the other
// entities' records need a row the test would have to create). Must run
// signed in.
func meridianAdminPages(t *testing.T, browser context.Context, base string) []string {
	t.Helper()
	pages := []string{"/admin", "/admin/queue", "/admin/audit", "/admin/revenue"}
	for _, table := range axeAdminEntityTables(t, browser, base) {
		pages = append(pages, "/admin/entities/"+table, "/admin/entities/"+table+"/create")
	}
	pages = append(pages, "/admin/entities/customers/"+axeAdminRowID(t, browser, base, "customers"))
	sort.Strings(pages)
	return pages
}

// meridianAxeWorkers caps concurrent isolated BrowserContext workers for Meridian axe scans.
func meridianAxeWorkers(n int) int {
	w := min(4, max(1, runtime.GOMAXPROCS(0)))
	if w > n {
		w = n
	}
	return w
}

type meridianAxeResult struct {
	path string
	vs   []axetest.Violation
	err  string
}

func scanMeridianPagesParallel(t *testing.T, browser context.Context, base string, pages []string, auth bool, covBatch *axetest.CoverageBatch) []meridianAxeResult {
	t.Helper()
	if len(pages) == 0 {
		return nil
	}
	workers := meridianAxeWorkers(len(pages))
	results := make([]meridianAxeResult, len(pages))
	jobs := make(chan int, len(pages))
	for i := range pages {
		jobs <- i
	}
	close(jobs)

	session := chromedp.FromContext(browser).Browser
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			runMeridianAxeWorker(browser, session, base, pages, auth, covBatch, jobs, results)
		}()
	}
	wg.Wait()
	return results
}

func runMeridianAxeWorker(browser context.Context, session *chromedp.Browser, base string, pages []string, auth bool, covBatch *axetest.CoverageBatch, jobs <-chan int, results []meridianAxeResult) {
	tabCtx, cleanup, err := openMeridianWorkerTab(browser, session, base, auth, 1280, 800)
	if err != nil {
		for idx := range jobs {
			results[idx] = meridianAxeResult{path: pages[idx], err: err.Error()}
		}
		return
	}
	defer cleanup()

	initCtx, initCancel := context.WithTimeout(tabCtx, 30*time.Second)
	preloadErr := chromedp.Do(initCtx, chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
		_, err := chromedp.Call(ctx, page.AddScriptToEvaluateOnNewDocument, page.AddScriptToEvaluateOnNewDocumentParams{
			Source: axetest.PreloadScript(),
		})
		return err
	}))
	initCancel()
	if preloadErr != nil {
		for idx := range jobs {
			results[idx] = meridianAxeResult{path: pages[idx], err: fmt.Sprintf("preload axe: %v", preloadErr)}
		}
		return
	}

	for idx := range jobs {
		p := pages[idx]
		ctx, cancel := context.WithTimeout(tabCtx, 30*time.Second)
		err := chromedp.Do(ctx,
			chromedp.EmulateViewport(1280, 800),
			chromedp.Navigate(base+p),
			axetest.WaitReady(),
		)
		if err != nil {
			cancel()
			results[idx] = meridianAxeResult{path: p, err: fmt.Sprintf("axe setup %s: %v", p, err)}
			continue
		}
		vs, scanErr := axetest.ScanSchemes(ctx, axetest.Schemes, axeAllowlist,
			axetest.WithEnabledRules("target-size"),
			axetest.WithCoverageBatch(covBatch),
		)
		cancel()
		res := meridianAxeResult{path: p, vs: vs}
		if scanErr != nil {
			res.err = fmt.Sprintf("axe scan %s: %v", p, scanErr)
		}
		results[idx] = res
	}
}

// TestAxeMeridianClean is the gate. It scans marketing, auth, app, and admin
// pages under both color schemes, plus the open Quick-add modal, the first
// open-widget axe coverage in the repo. Prints every violation before failing.
func TestAxeMeridianClean(t *testing.T) {
	skipShort(t)
	base := e2eBootApp(t)
	browser := axetest.NewBrowser(t)
	chromedptest.MustDof(t, browser, "chrome warm-up failed", chromedp.Navigate("about:blank"))

	covBatch := axetest.NewCoverageBatch("")
	var failed bool

	reportBatch := func(results []meridianAxeResult) {
		for _, r := range results {
			if r.err != "" {
				t.Error(r.err)
				failed = true
			}
			if axeReport(t, "page", r.path, r.vs) {
				failed = true
			}
		}
	}

	// Anonymous pages, scanned BEFORE login so guest-only routes (/login,
	// /signup) aren't redirected to /app by guestPolicy.
	reportBatch(scanMeridianPagesParallel(t, browser, base, meridianAnonPages, false, covBatch))

	// Log in once on the default browser context to discover seeded IDs & admin tables.
	loginCtx, loginCancel := axetest.NewTab(t, browser)
	e2eLogin(t, loginCtx, base)
	loginCancel()

	customerID := axeFirstDetailID(t, browser, base, "/app/customers", "/app/customers")
	invoiceID := axeFirstDetailID(t, browser, base, "/app/invoices", "/app/invoices")

	authPages := append(meridianAppPages(customerID, invoiceID), meridianAdminPages(t, browser, base)...)
	reportBatch(scanMeridianPagesParallel(t, browser, base, authPages, true, covBatch))

	// OPEN-WIDGET case, the first open-state axe scan in the repo. Opens the
	// Quick-add customer modal (preset.Modal) and scans the open DOM in both
	// schemes, so the modal's focus trap, backdrop, labels, and contrast are
	// audited, not just the closed-page shell. The first Prepare freezes
	// transitions before the click, so the modal opens straight into its
	// final state; ScanSchemes then flips the scheme with the modal open.
	ctx, cancel := axetest.NewTab(t, browser)
	defer cancel()
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/app/customers"),
		axetest.WaitReady(),
		axetest.Prepare(axetest.Schemes[0]),
		chromedp.Click(chromedp.CSS(`button[data-cui-open="customer-quick-add"]`)),
		chromedp.WaitVisible(chromedp.CSS(`#qa-name`)),
		axetest.WaitReady(),
	); err != nil {
		t.Errorf("open-widget setup: %v", err)
		failed = true
	} else {
		vs, err := axetest.ScanSchemes(ctx, axetest.Schemes, axeAllowlist,
			axetest.WithEnabledRules("target-size"),
			axetest.WithCoverageBatch(covBatch),
		)
		if err != nil {
			t.Errorf("open-widget scan: %v", err)
			failed = true
		}
		if axeReport(t, "open-widget:quick-add", "/app/customers (modal open)", vs) {
			failed = true
		}
	}
	if err := covBatch.Flush(); err != nil {
		t.Logf("axe: flush coverage batch: %v", err)
	}

	if failed {
		t.Errorf("\nfix the violations at the right layer (framework/ui or core-ui " +
			"upstream for component defects; the meridian screen for composition " +
			"defects) OR add the rule id to axeAllowlist with a justification, " +
			"only for a genuine false positive.")
	}
}
