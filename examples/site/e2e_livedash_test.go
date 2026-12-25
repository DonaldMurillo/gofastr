package main

// Browser-level e2e for the live-dashboard reference
// (/examples/live-dashboard). Verifies the
// canonical live-data composition actually behaves live in a real Chrome:
//
//   - The page renders with StatCards + an activity feed island (SSR).
//   - The SSE module loads and connects (waitModule + sseStatus check).
//   - After the demo ticker fires, an island region's innerHTML changes,
//     proving the SSE island push reached the browser and the runtime
//     swapped the slot.
//   - The console/CSP error sink stays empty (the bespoke-CSS canary,
//     any inline style="…" that strict CSP strips shows up here).
//
// Gated by -short, like every chromedp e2e in this package. Claude runs
// the suite serially at review; do NOT run it concurrently with other
// chromedp suites (the shared browser collides).

import (
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/cdproto/cdp"
	cdplog "github.com/chromedp/cdproto/log"
	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
)

// countIslandSwaps installs a MutationObserver on each island slot that
// counts runtime swaps into window.__ldSwaps[id]: sse.js assigns the
// slot's innerHTML on every push, one observer callback per swap.
func countIslandSwaps(ids ...string) chromedp.Action[chromedp.Void] {
	js := `window.__ldSwaps={};`
	for _, id := range ids {
		q := strconv.Quote(id)
		js += `window.__ldSwaps[` + q + `]=0;new MutationObserver(()=>window.__ldSwaps[` + q + `]++).observe(document.querySelector('[data-island=` + q + `]'),{childList:true});`
	}
	return chromedp.Evaluate[chromedp.Void](js + `true`)
}

// waitIslandSwaps waits until every island countIslandSwaps watches has
// been swapped at least n times.
func waitIslandSwaps(n int) chromedp.Action[chromedp.Void] {
	return waitFor(`!!window.__ldSwaps&&Object.values(window.__ldSwaps).every(c=>c>=` + strconv.Itoa(n) + `)`)
}

// liveDashConnected waits for the SSE module to register and its stream
// to open, so a push from the ticker can land.
func liveDashConnected() chromedp.Action[chromedp.Void] {
	return chromedp.Steps(
		waitModule("window.__gofastr && window.__gofastr.loadedModules && window.__gofastr.loadedModules.sse === true"),
		chromedp.Poll[chromedp.Void]("window.__gofastr && window.__gofastr.sseStatus && window.__gofastr.sseStatus.connected === true", chromedp.WithPollingInterval(100*1e6)),
	)
}

// TestE2E_LiveDashboard_NoConsoleErrors is the keystone CSP guard for
// the dashboard: an inline style="…" that strict CSP strips shows up as
// a console/CSP error. Catches the bespoke-CSS failure mode that DOM
// dumps and computed-style probes miss.
func TestE2E_LiveDashboard_NoConsoleErrors(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)
	sink := &consoleErrSink{}
	sink.listen(ctx)

	if err := chromedp.Do(ctx,
		chromedptest.Send(runtime.Enable, cdp.Empty{}),
		chromedptest.Send(cdplog.Enable, cdp.Empty{}),
		// The screen declares the SSE topic, so the demo ticker's pushes
		// reach this session.
		chromedp.Navigate(base+"/examples/live-dashboard"),
		pageReady(),
		// Let the SSE connection open and two ticker frames land
		// (their swapped-in markup is what the CSP guard must see).
		liveDashConnected(),
		countIslandSwaps(liveDashStatsID),
		waitIslandSwaps(2),
	); err != nil {
		t.Fatalf("navigate live-dashboard: %v", err)
	}

	if errs := sink.errors(); len(errs) > 0 {
		t.Errorf("live-dashboard produced %d console/CSP error(s):\n  %s",
			len(errs), strings.Join(errs, "\n  "))
	}
}

// TestE2E_LiveDashboard_IslandUpdatesViaSSE proves the end-to-end push
// path: the SSR-painted metric island actually changes after the demo
// ticker fires. Catches the failure mode where the page renders fine
// but the SSE lane is silently dead (the runtime would swap nothing).
func TestE2E_LiveDashboard_IslandUpdatesViaSSE(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)

	// The stats island's throughput random-walks ±200 per tick, so its
	// innerHTML changes between captures. Read it twice with a gap.
	var initialHTML, laterHTML string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/examples/live-dashboard"),
		chromedp.WaitReady(chromedp.CSS("body")),
		// Make sure the SSE module is up and the stream open before
		// capturing, otherwise the initial read could race a hydration
		// swap.
		liveDashConnected(),
		// Initial capture: prove SSR painted metric StatCards. The page
		// keeps it too, so the wait below can poll for the change.
		chromedptest.EvalInto(`window.__ldInitial=document.querySelector('[data-island="`+liveDashStatsID+`"]').innerHTML`, &initialHTML),
		// Wait for a ticker frame to change the slot.
		waitFor(`document.querySelector('[data-island="`+liveDashStatsID+`"]').innerHTML!==window.__ldInitial`),
		// Second capture.
		chromedptest.Into(&laterHTML, chromedp.InnerHTML(chromedp.CSS(`[data-island="`+liveDashStatsID+`"]`))),
	); err != nil {
		t.Fatalf("live-dashboard island update run: %v", err)
	}

	if initialHTML == "" {
		t.Fatal("initial stats island innerHTML is empty — SSR did not paint the metric StatCards")
	}
	if laterHTML == "" {
		t.Fatal("later stats island innerHTML is empty — the runtime swapped the slot to nothing")
	}
	if initialHTML == laterHTML {
		t.Fatal("stats island innerHTML did not change after ~2s — SSE island push did not reach the browser (check the ticker + presence topic join)")
	}
	// Sanity: both snapshots should mention the StatCard label so a
	// surprising swap (e.g. an error page replacing the region) is caught.
	const want = "Throughput"
	if !strings.Contains(initialHTML, want) || !strings.Contains(laterHTML, want) {
		t.Fatalf("stats island lost its %q StatCard label across the update — got initial=%q later=%q",
			want, initialHTML, laterHTML)
	}
}

// TestE2E_LiveDashboard_FeedIslandRenders proves the activity-feed island
// is present at SSR and carries the polite aria-live semantics. This is
// the a11y contract: high-frequency metrics are NOT aria-live; the feed
// IS. A regression that puts aria-live on the metrics would still pass
// the metrics-update test but should fail an a11y review, this test
// documents the lane separation.
func TestE2E_LiveDashboard_FeedIslandRenders(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)

	var feedHTML string
	var feedParentRole string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/examples/live-dashboard"),
		chromedp.WaitReady(chromedp.CSS("body")),
		chromedptest.Into(&feedHTML, chromedp.InnerHTML(chromedp.CSS(`[data-island="`+liveDashFeedID+`"]`))),
		// Read the role attribute off the data-island parent itself,
		// it must be "status" (implicit polite aria-live).
		chromedptest.AttrInto(&feedParentRole, chromedp.AttributeValue(chromedp.CSS(`[data-island="`+liveDashFeedID+`"]`), "role")),
	); err != nil {
		t.Fatalf("live-dashboard feed render: %v", err)
	}

	if feedHTML == "" {
		t.Fatal("feed island innerHTML is empty — Timeline did not SSR")
	}
	// Either the seeded events rendered ("completed", "Queue depth",
	// "Worker pool") or the empty-state placeholder did. Both are valid.
	const timelineMarker = "ui-timeline"
	if !strings.Contains(feedHTML, timelineMarker) {
		t.Fatalf("feed island did not render a Timeline (missing %q) — got %q",
			timelineMarker, feedHTML)
	}
	if feedParentRole != "status" {
		t.Fatalf("feed island role = %q, want \"status\" (polite aria-live is the a11y contract for the feed lane)",
			feedParentRole)
	}
}

// TestE2E_LiveDashboard_ComputedStatusPill proves the store.Computed
// pill is bound and that the reducer is loaded. The reducer ships via
// uihost.WithExtraScripts, so a missing/delayed load would silently
// leave the SSR-painted label in place, this test asserts the reducer
// is registered and runnable.
func TestE2E_LiveDashboard_ComputedStatusPill(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)

	var reducerIsFn string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/examples/live-dashboard"),
		chromedp.WaitReady(chromedp.CSS("body")),
		// Ensure runtime.js has assigned __gofastr and the reducer
		// script (loaded via WithExtraScripts AFTER runtime.js) has
		// registered the dash.status reducer.
		chromedp.Poll[chromedp.Void](
			`window.__gofastr && window.__gofastr._reducers && `+
				`typeof window.__gofastr._reducers['dash.status'] === 'function'`, chromedp.WithPollingInterval(100*1e6)),
		chromedptest.EvalInto(
			`typeof window.__gofastr._reducers['dash.status']`, &reducerIsFn),
	); err != nil {
		t.Fatalf("live-dashboard computed pill run: %v", err)
	}
	if reducerIsFn != "function" {
		t.Fatalf("dash.status reducer is %q, want \"function\" — WithExtraScripts did not register it",
			reducerIsFn)
	}
	// Every branch the reducer computes matches the label the server
	// painted for the same count, or the pill changes text on hydration.
	for open := 0; open <= 3; open++ {
		var got string
		js := `window.__gofastr._reducers['dash.status']({'dash.incidentsOpen': ` + strconv.Itoa(open) + `})`
		if err := chromedp.Do(ctx, chromedptest.EvalInto(js, &got)); err != nil {
			t.Fatalf("dash.status(%d): %v", open, err)
		}
		if want := dashStatusLabel(open, 0); got != want {
			t.Errorf("dash.status(%d) = %q, SSR paints %q", open, got, want)
		}
	}
}

// TestE2E_LiveDashboard_StatusPillFollowsTheSignal proves the pill is a
// ui.StatusPill whose label follows dash.status in the browser: the
// first paint is the reducer's label for the SSR counts, a click on
// "Open incident" re-texts the label, and the pill root keeps its
// marker and live-region attributes through the update.
func TestE2E_LiveDashboard_StatusPillFollowsTheSignal(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)

	const labelSel = `[data-cui-comp="ui-status-pill"] > [data-cui-signal="dash.status"]`
	const openBtnSel = `button[data-cui-signal-inc="dash.incidentsOpen:1"]`
	want := dashStatusLabel(1, 0)

	var before, after, live, atomic string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/examples/live-dashboard"),
		chromedp.WaitReady(chromedp.CSS("body")),
		chromedp.Poll[chromedp.Void](
			`window.__gofastr && window.__gofastr._reducers && `+
				`typeof window.__gofastr._reducers['dash.status'] === 'function'`, chromedp.WithPollingInterval(50*1e6)),
		chromedp.WaitVisible(chromedp.CSS(labelSel)),
		chromedptest.Into(&before, chromedp.Text(chromedp.CSS(labelSel))),
		chromedp.Click(chromedp.CSS(openBtnSel)),
		chromedp.Poll[chromedp.Void](`(() => {
			const el = document.querySelector('`+labelSel+`');
			return el && el.textContent === `+strconv.Quote(want)+`;
		})()`, chromedp.WithPollingInterval(50*1e6)),
		chromedptest.Into(&after, chromedp.Text(chromedp.CSS(labelSel))),
		chromedptest.AttrInto(&live, chromedp.AttributeValue(chromedp.CSS(`[data-cui-comp="ui-status-pill"]`), "aria-live")),
		chromedptest.AttrInto(&atomic, chromedp.AttributeValue(chromedp.CSS(`[data-cui-comp="ui-status-pill"]`), "aria-atomic")),
	); err != nil {
		t.Fatalf("live-dashboard status pill run: %v", err)
	}
	if first := dashStatusLabel(0, 0); before != first {
		t.Errorf("pill label before the click = %q, want %q", before, first)
	}
	if after != want {
		t.Errorf("pill label after Open incident = %q, want %q", after, want)
	}
	if live != "polite" || atomic != "true" {
		t.Errorf("pill root aria-live=%q aria-atomic=%q, want polite and true", live, atomic)
	}
}

// TestE2E_LiveDashboard_RegionHeadingsSurviveSSEPush catches the
// regression where the feed/jobs <h2> headings lived INSIDE the
// data-island wrapper. The runtime does island.innerHTML = payload on
// every SSE push, and the push payload contained only the Timeline /
// DataTable, so the first tick permanently deleted the "Activity feed"
// and "Jobs" titles. The fix moves each heading OUTSIDE the slot, as a
// sibling; this test asserts both headings are still in the DOM AFTER
// at least one ticker frame has landed.
func TestE2E_LiveDashboard_RegionHeadingsSurviveSSEPush(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)

	// After ≥2 ticker frames, each data-island slot has had its
	// innerHTML swapped at least once. The fix moves the region <h2>
	// OUT of the slot to a sibling position, so the heading must still
	// be present in the parent wrapper. Read the title via JS so we
	// explicitly assert "the h2 is in the region's card, not inside
	// the data-island": walking to the enclosing ui.Card and reading its
	// h2 fails if the h2 is missing OR if it ended up inside the slot
	// (the el.contains check).
	var feedTitle, jobsTitle string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/examples/live-dashboard"),
		chromedp.WaitReady(chromedp.CSS("body")),
		// Confirm SSE actually connected, otherwise no push lands
		// and the test would pass against a non-live page.
		liveDashConnected(),
		// Let every slot be swapped by at least one ticker frame.
		countIslandSwaps(liveDashFeedID, liveDashJobsID),
		waitIslandSwaps(1),
		chromedptest.EvalInto(`(() => {
			const el = document.querySelector('[data-island="`+liveDashFeedID+`"]');
			const wrap = el ? el.closest('[data-cui-comp="ui-card"]') : null;
			const h = wrap ? wrap.querySelector('h2') : null;
			return h && !el.contains(h) ? h.textContent.trim() : '';
		})()`, &feedTitle),
		chromedptest.EvalInto(`(() => {
			const el = document.querySelector('[data-island="`+liveDashJobsID+`"]');
			const wrap = el ? el.closest('[data-cui-comp="ui-card"]') : null;
			const h = wrap ? wrap.querySelector('h2') : null;
			return h && !el.contains(h) ? h.textContent.trim() : '';
		})()`, &jobsTitle),
	); err != nil {
		t.Fatalf("live-dashboard heading-survive run: %v", err)
	}

	const wantFeed = "Activity feed"
	const wantJobs = "Jobs"
	if feedTitle != wantFeed {
		t.Errorf("feed heading after SSE push = %q, want %q — the h2 was inside the data-island slot and the first tick wiped it",
			feedTitle, wantFeed)
	}
	if jobsTitle != wantJobs {
		t.Errorf("jobs heading after SSE push = %q, want %q — the h2 was inside the data-island slot and the first tick wiped it",
			jobsTitle, wantJobs)
	}
}

// TestE2E_LiveDashboard_AcknowledgeButtonBumpsCount catches the
// regression where the Acknowledge button incremented the
// dash.incidentsAckd signal but nothing visible was bound to it, the
// "Acknowledged 0" text was static SSR. The fix binds the count to a
// live signal span; this test clicks Acknowledge and asserts the DOM
// count actually changes.
func TestE2E_LiveDashboard_AcknowledgeButtonBumpsCount(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)

	// The Acknowledge button is uniquely identified by its
	// data-cui-signal-inc target. Its distinct accessible name now
	// rides ButtonConfig.AriaLabel (#281), so aria-label carries
	// "Acknowledge one incident" instead of being clobbered by the
	// visible Label; the ackAria assertion below proves that.
	const ackBtnSel = `button[data-cui-signal-inc="dash.incidentsAckd:1"]`
	const ackCountSel = `[data-cui-signal="dash.incidentsAckd"]`

	var before, after, ackAria string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/examples/live-dashboard"),
		chromedp.WaitReady(chromedp.CSS("body")),
		// #281: the distinct AriaLabel reaches the rendered button
		// instead of the visible "Acknowledge".
		chromedptest.AttrInto(&ackAria, chromedp.AttributeValue(chromedp.CSS(ackBtnSel), "aria-label")),
		// The data-cui-signal-inc click delegator lives in core
		// runtime.js (not a separate module). Wait for the runtime
		// to be reachable before relying on it.
		chromedp.Poll[chromedp.Void](`typeof (window.__gofastr || {}).setSignal === 'function'`, chromedp.WithPollingInterval(50*1e6)),
		// Confirm the bound count span is in the DOM with the SSR
		// initial value of "0", guards against the bind regressing
		// back to static text (no data-cui-signal attr).
		chromedp.WaitVisible(chromedp.CSS(ackCountSel)),
		chromedptest.Into(&before, chromedp.Text(chromedp.CSS(ackCountSel))),
		// Click (NOT Submit, see AGENTS.md). data-cui-signal-inc is
		// a click delegator; no form submission is involved.
		chromedp.Click(chromedp.CSS(ackBtnSel)),
		// Poll for the DOM to reflect the new signal value. The
		// runtime applies the inc synchronously and re-texts the
		// bound span on the same tick, but a brief poll keeps the
		// test tolerant of scheduling on slow CI runners.
		chromedp.Poll[chromedp.Void](`(() => {
			const el = document.querySelector('[data-cui-signal="dash.incidentsAckd"]');
			return el && el.textContent === '1';
		})()`, chromedp.WithPollingInterval(50*1e6)),
		chromedptest.Into(&after, chromedp.Text(chromedp.CSS(ackCountSel))),
	); err != nil {
		t.Fatalf("live-dashboard ack click run: %v", err)
	}

	if ackAria != "Acknowledge one incident" {
		t.Errorf("ack button aria-label = %q, want %q (#281 AriaLabel must reach the rendered button)", ackAria, "Acknowledge one incident")
	}
	if before != "0" {
		t.Fatalf("acknowledged count before click = %q, want \"0\" — the bind did not stamp the SSR default", before)
	}
	if after != "1" {
		t.Fatalf("acknowledged count after click = %q, want \"1\" — the Acknowledge button is inert (data-cui-signal-inc fired but no DOM node is bound to dash.incidentsAckd, or the runtime did not apply the mutation)", after)
	}
}

// TestE2E_LiveDashboard_ReconcileEndpointAnswersIslands pins the
// reconnect/refresh endpoint the docs tell an app to call after the
// SSE stream reconnects: one request per island id answers that
// island's CURRENT rendered HTML, and an unknown id is a 404 rather
// than a body for the wrong region. Plain HTTP — no browser needed.
func TestE2E_LiveDashboard_ReconcileEndpointAnswersIslands(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := siteE2EServer(t)
	for _, island := range []string{"stats", "feed", "jobs"} {
		resp, err := http.Get(base + "/__site/livedash/refresh?island=" + island)
		if err != nil {
			t.Fatalf("refresh %s: %v", island, err)
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Errorf("refresh %s answered %d, want 200", island, resp.StatusCode)
		}
		if len(body) == 0 {
			t.Errorf("refresh %s answered an empty body", island)
		}
	}
	resp, err := http.Get(base + "/__site/livedash/refresh?island=nope")
	if err != nil {
		t.Fatalf("refresh unknown: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("an unknown island answered %d, want 404", resp.StatusCode)
	}
}
