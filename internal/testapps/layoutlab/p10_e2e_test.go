package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	uiapp "github.com/DonaldMurillo/gofastr/core-ui/app"
	framework "github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/static"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/fetch"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
)

// mixWatch installs observers that record when each /mix region's
// content appears, keyed by marker text. Returns a JS expression to
// read the timestamps.
func mixWatch(t *testing.T, ctx context.Context) {
	t.Helper()
	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](`(() => {
		window.__mix = { fast: 0, slow: 0 };
		const stamp = (sel, key) => {
			const el = document.querySelector(sel);
			const check = () => {
				if (el.textContent.indexOf(key === 'fast' ? 'TOOLBAR-MIX' : 'ASIDE-MIX') >= 0) {
					if (!window.__mix[key]) window.__mix[key] = performance.now();
					return;
				}
				setTimeout(check, 8);
			};
			check();
		};
		stamp('[data-cui-outlet="l:shell#toolbar"]', 'fast');
		stamp('[data-cui-outlet="l:shell#aside"]', 'slow');
		return true;
	})()`)); err != nil {
		t.Fatalf("watch: %v", err)
	}
}

func mixRead(t *testing.T, ctx context.Context) (fast, slow float64) {
	t.Helper()
	var out string
	if err := chromedp.Do(ctx, chromedptest.EvalInto(`JSON.stringify(window.__mix)`, &out)); err != nil {
		t.Fatal(err)
	}
	var v struct {
		Fast float64 `json:"fast"`
		Slow float64 `json:"slow"`
	}
	if err := json.Unmarshal([]byte(out), &v); err != nil {
		t.Fatal(err)
	}
	return v.Fast, v.Slow
}

// TestP10ANoStreamE2E pins variant A: fast and slow fills paint
// together (the response is atomic; the fast fill's paint time equals
// the slow one's within noise, both ≈ the 800ms fill).
func TestP10ANoStreamE2E(t *testing.T) {
	srv := labServe(t) // streaming off by default
	browser := labBrowserCtx(t)
	ctx, cancel := chromedp.NewContext(browser)
	t.Cleanup(cancel)
	tctx, tcancel := context.WithTimeout(ctx, 120*time.Second)
	t.Cleanup(tcancel)

	var t0 float64
	if err := chromedp.Do(tctx,
		chromedp.Navigate(srv.URL+"/inbox"),
		chromedp.WaitVisible(chromedp.CSS(`#lab-SCREEN-INBOX`)),
		chromedptest.EvalInto(`performance.now()`, &t0),
	); err != nil {
		t.Fatalf("navigate: %v", err)
	}
	mixWatch(t, tctx)
	if err := chromedp.Do(tctx,
		chromedptest.Send(page.BringToFront, cdp.Empty{}),
		chromedp.Evaluate[chromedp.Void](`window.__gofastr.navigate('/mix')`),
		chromedp.WaitVisible(chromedp.CSS(`#lab-ASIDE-MIX`)),
		chromedp.Sleep(200*time.Millisecond),
	); err != nil {
		t.Fatalf("nav: %v", err)
	}
	fast, slow := mixRead(t, tctx)
	if fast == 0 || slow == 0 {
		t.Fatalf("timestamps missing (fast=%v slow=%v)", fast, slow)
	}
	dFast, dSlow := fast-t0, slow-t0
	t.Logf("P10-A: fast fill painted at %.0fms, slow fill at %.0fms (both must wait for the 800ms fill)", dFast, dSlow)
	if dFast < 700 {
		t.Errorf("fast fill painted at %.0fms under no streaming; the atomic response must hold it until the 800ms fill lands", dFast)
	}
	if dSlow-dFast > 300 {
		t.Errorf("fast fill painted %.0fms before slow under no streaming; they must land together (got fast=%.0f slow=%.0f)", dSlow-dFast, dFast, dSlow)
	}
	labState(t, tctx, "SCREEN-MIX", "TOOLBAR-MIX", "ASIDE-MIX", "crumbs:/mix")
}

const (
	pAsideSel   = `[data-cui-outlet="l:pshell#aside"]`
	pRailSel    = `[data-cui-outlet="l:pshell#rail"]`
	pToolbarSel = `[data-cui-outlet="l:pshell#toolbar"]`
)

// partsWatch is mixWatch over the /parts* markers (TOOLBAR-PARTS2 is
// the fast region, ASIDE-PARTS2-SLOW the deferred one).
func partsWatch(t *testing.T, ctx context.Context) {
	t.Helper()
	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](`(() => {
		window.__mix = { fast: 0, slow: 0 };
		const stamp = (sel, key, marker) => {
			const el = document.querySelector(sel);
			const check = () => {
				if (el.textContent.indexOf(marker) >= 0) {
					if (!window.__mix[key]) window.__mix[key] = performance.now();
					return;
				}
				requestAnimationFrame(check);
			};
			check();
		};
		stamp('[data-cui-outlet="l:pshell#toolbar"]', 'fast', 'TOOLBAR-PARTS2');
		stamp('[data-cui-outlet="l:pshell#aside"]', 'slow', 'ASIDE-PARTS2-SLOW');
		return true;
	})()`)); err != nil {
		t.Fatalf("arm watchers: %v", err)
	}
}

// TestP10PartsE2E pins the parts twin: on /parts the fast regions
// (primary, toolbar) paint well before the deferred aside's part
// (~800ms) lands; the page still settles complete, and Back replays
// the entry with its landed parts, no request.
func TestP10PartsE2E(t *testing.T) {
	srv := labServe(t)
	browser := labBrowserCtx(t)
	ctx, cancel := chromedp.NewContext(browser)
	t.Cleanup(cancel)
	tctx, tcancel := context.WithTimeout(ctx, 120*time.Second)
	t.Cleanup(tcancel)

	var t0 float64
	if err := chromedp.Do(tctx,
		chromedp.Navigate(srv.URL+"/parts"),
		chromedp.WaitVisible(chromedp.CSS(`#lab-SCREEN-PARTS`)),
		chromedptest.EvalInto(`performance.now()`, &t0),
	); err != nil {
		t.Fatalf("navigate: %v", err)
	}
	partsWatch(t, tctx)
	if err := chromedp.Do(tctx,
		chromedptest.Send(page.BringToFront, cdp.Empty{}),
		chromedp.Evaluate[chromedp.Void](`window.__gofastr.navigate('/parts2')`),
		chromedp.WaitVisible(chromedp.CSS(`#lab-TOOLBAR-PARTS2`)),
		chromedp.Sleep(120*time.Millisecond),
	); err != nil {
		t.Fatalf("nav: %v", err)
	}
	// Mid-flight: the fast regions are in, the deferred aside still
	// shows the loading content, and the primary has landed.
	if got := labRead(t, tctx, `main[data-cui-layout-slot="l:pshell"]`); !contains(got, "SCREEN-PARTS2") {
		t.Errorf("primary mid-parts = %q, want SCREEN-PARTS2 applied with the page", got)
	}
	if got := labRead(t, tctx, pAsideSel); contains(got, "ASIDE-PARTS2-SLOW") {
		t.Errorf("slow aside applied early: %q", got)
	}
	if err := chromedp.Do(tctx,
		chromedp.WaitVisible(chromedp.CSS(`#lab-ASIDE-PARTS2-SLOW`)),
		chromedp.Sleep(200*time.Millisecond),
	); err != nil {
		t.Fatalf("settle: %v", err)
	}
	fast, slow := mixRead(t, tctx)
	dFast, dSlow := fast-t0, slow-t0
	t.Logf("P10-parts: fast region painted at %.0fms, slow part at %.0fms", dFast, dSlow)
	if dFast > 500 {
		t.Errorf("fast region painted at %.0fms; it must not wait for the 800ms part", dFast)
	}
	if dSlow-dFast < 250 {
		t.Errorf("slow part only %.0fms after fast; the part must land late (fast=%.0f slow=%.0f)", dSlow-dFast, dFast, dSlow)
	}
	if got := labRead(t, tctx, pRailSel); !contains(got, "RAIL-PARTS2") {
		t.Errorf("rail part missing after settle: %q", got)
	}

	// Back replays the entry with its landed parts, no request.
	navs := labNavigations(t, srv.URL)
	labBack(t, tctx)
	if err := chromedp.Do(tctx,
		chromedp.WaitVisible(chromedp.CSS(`#lab-SCREEN-PARTS`)),
		chromedp.Sleep(150*time.Millisecond),
	); err != nil {
		t.Fatalf("back settle: %v", err)
	}
	if got := labRead(t, tctx, pAsideSel); !contains(got, "ASIDE-PARTS-SLOW") {
		t.Errorf("aside after Back = %q, want the /parts aside (ASIDE-PARTS-SLOW)", got)
	}
	if got := labNavigations(t, srv.URL); got != navs {
		t.Errorf("Back after a parts nav re-fetched (%d -> %d); the entry recorded its landed parts", navs, got)
	}
}

// TestP10PartsFailureContainedE2E: a deferred fill that fails must
// degrade its outlet only — the PART answers 200 with the region's
// fallback, even under the PAGE error policy.
func TestP10PartsFailureContainedE2E(t *testing.T) {
	srv := labServe(t)
	browser := labBrowserCtx(t)
	ctx, cancel := chromedp.NewContext(browser)
	t.Cleanup(cancel)
	tctx, tcancel := context.WithTimeout(ctx, 120*time.Second)
	t.Cleanup(tcancel)

	if err := chromedp.Do(tctx,
		chromedp.Navigate(srv.URL+"/parts"),
		chromedp.WaitVisible(chromedp.CSS(`#lab-SCREEN-PARTS`)),
		chromedp.Evaluate[chromedp.Void](`window.__gofastr.navigate('/partsfail')`),
		chromedp.WaitVisible(chromedp.CSS(`#lab-SCREEN-PARTSFAIL`)),
		chromedp.Sleep(400*time.Millisecond),
	); err != nil {
		t.Fatalf("nav: %v", err)
	}
	if got := labRead(t, tctx, pToolbarSel); got != "TOOLBAR-PARTSFAIL" {
		t.Errorf("fast toolbar fill = %q, want TOOLBAR-PARTSFAIL", got)
	}
	if got := labRead(t, tctx, pAsideSel); got != "ASIDE-HELP" {
		t.Errorf("failed aside part = %q, want the contained default ASIDE-HELP (the part answers 200 with the region's fallback)", got)
	}
	var toastVisible bool
	if err := chromedp.Do(tctx, chromedptest.EvalInto(
		`!!document.querySelector('.cui-nav-toast.is-visible')`, &toastVisible)); err != nil {
		t.Fatal(err)
	}
	if toastVisible {
		t.Error("a contained part failure must not show the failure toast")
	}
}

// TestP10PartsSupersededE2E: a navigation superseded while its parts
// are in flight must leave no late part in the winner's page.
func TestP10PartsSupersededE2E(t *testing.T) {
	srv := labServe(t)
	browser := labBrowserCtx(t)
	ctx, cancel := chromedp.NewContext(browser)
	t.Cleanup(cancel)
	tctx, tcancel := context.WithTimeout(ctx, 120*time.Second)
	t.Cleanup(tcancel)

	if err := chromedp.Do(tctx,
		chromedp.Navigate(srv.URL+"/parts"),
		chromedp.WaitVisible(chromedp.CSS(`#lab-SCREEN-PARTS`)),
	); err != nil {
		t.Fatalf("navigate: %v", err)
	}
	if err := chromedp.Do(tctx,
		chromedptest.Send(page.BringToFront, cdp.Empty{}),
		chromedp.Evaluate[chromedp.Void](`window.__gofastr.navigate('/parts2')`),
		chromedp.Sleep(200*time.Millisecond), // page landed, slow part still pending
		chromedp.Evaluate[chromedp.Void](`window.__gofastr.navigate('/parts')`),
		chromedp.WaitVisible(chromedp.CSS(`#lab-SCREEN-PARTS`)),
		chromedp.Sleep(900*time.Millisecond), // let the late /parts2 part arrive
	); err != nil {
		t.Fatalf("supersede: %v", err)
	}
	// The late part must NOT have landed in the winner's page.
	if got := labRead(t, tctx, pAsideSel); contains(got, "ASIDE-PARTS2") {
		t.Errorf("aside after superseded parts nav = %q; the late /parts2 part leaked into the winner's page", got)
	}
	if got := labRead(t, tctx, pRailSel); contains(got, "RAIL-PARTS2") {
		t.Errorf("rail after superseded parts nav = %q; the late part leaked", got)
	}
	if got := labRead(t, tctx, pAsideSel); !contains(got, "ASIDE-PARTS-SLOW") {
		t.Errorf("aside after supersede = %q, want the winner's own part (ASIDE-PARTS-SLOW)", got)
	}
}

// TestP10CFirstLoadCarriesDeferredRegions settles the SSR-first
// question at the HTTP layer (streaming's replacement): a first load —
// no navigate headers — waits for every fill, DEFERRED ones included,
// so a client without JavaScript sees the aside's own content inline in
// the outlet cell. Nothing travels as an inert template anymore.
func TestP10CFirstLoadCarriesDeferredRegions(t *testing.T) {
	srv := labServe(t)
	res, err := http.Get(srv.URL + "/parts")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	page := string(body)
	if !strings.Contains(page, `data-cui-outlet="l:pshell#aside"`) {
		t.Fatal("no aside outlet in the document")
	}
	// The outlet cell carries the FILL's own content inline (the
	// JavaScript-off guarantee), not loading content.
	i := strings.Index(page, `data-cui-outlet="l:pshell#aside"`)
	cell := page[i:]
	if j := strings.Index(cell, ">"); j >= 0 {
		cell = cell[j+1:]
	}
	if k := strings.Index(cell, "</div>"); k >= 0 {
		cell = cell[:k]
	}
	if !strings.Contains(cell, "ASIDE-PARTS-SLOW") {
		t.Errorf("aside outlet cell = %q; a first load must carry the deferred fill's own content inline", cell)
	}
	if strings.Contains(page, `<template data-cui-fill=`) {
		t.Error("a first load must not ship fills as inert templates")
	}
}

// TestP10PartsBackKeepsGroupLayer: Back to a page reached by a parts
// navigation must replay at the layer the entry swapped, keeping every
// layer above it (the P8 rule holds under the parts transport).
func TestP10PartsBackKeepsGroupLayer(t *testing.T) {
	srv := labServe(t)
	browser := labBrowserCtx(t)
	ctx, cancel := chromedp.NewContext(browser)
	t.Cleanup(cancel)
	tctx, tcancel := context.WithTimeout(ctx, 120*time.Second)
	t.Cleanup(tcancel)

	var filter, detail string
	if err := chromedp.Do(tctx,
		chromedp.Navigate(srv.URL+"/items/1"),
		chromedp.WaitVisible(chromedp.CSS(`#lab-SCREEN-DETAIL-1`)),
		chromedptest.Send(page.BringToFront, cdp.Empty{}),
		chromedp.Evaluate[chromedp.Void](`window.__gofastr.navigate('/items/2')`),
		chromedp.WaitVisible(chromedp.CSS(`#lab-SCREEN-DETAIL-2`)),
		chromedp.SetValue(chromedp.CSS(`#lab-filter`), "still here"),
		chromedp.Evaluate[chromedp.Void](`window.__gofastr.navigate('/items/3')`),
		chromedp.WaitVisible(chromedp.CSS(`#lab-SCREEN-DETAIL-3`)),
		chromedp.Evaluate[chromedp.Void](`history.back()`),
		chromedp.WaitVisible(chromedp.CSS(`#lab-SCREEN-DETAIL-2`)),
		chromedp.Sleep(300*time.Millisecond),
		chromedptest.Into(&filter, chromedp.Value(chromedp.CSS(`#lab-filter`))),
		chromedptest.EvalInto(`document.querySelectorAll('#lab-filter').length + ''`, &detail),
	); err != nil {
		t.Fatalf("run: %v", err)
	}
	if filter != "still here" {
		t.Errorf("filter after Back = %q, want \"still here\" (the list layer was replaced)", filter)
	}
	if detail != "1" {
		t.Errorf("%s filter inputs after Back, want 1", detail)
	}
}

// labServer serves one app's router for a browser test.
func labServer(t *testing.T, h http.Handler) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv
}

// labVTArm makes every view transition long-observable (30s) by
// adopting a stylesheet that overrides the transition group's duration.
// Constructable stylesheets are CSSOM, so the strict CSP does not block
// them (an injected <style> element would be). Also records every
// gofastr:transition event into window.__labVT.
func labVTArm(t *testing.T, ctx context.Context) {
	t.Helper()
	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](`(() => {
		const sheet = new CSSStyleSheet();
		sheet.replaceSync('::view-transition-group(*), ::view-transition-image-pair(*) { animation-duration: 30s; }');
		document.adoptedStyleSheets = [...document.adoptedStyleSheets, sheet];
		window.__labVT = [];
		document.addEventListener('gofastr:transition', (e) => {
			window.__labVT.push({ from: e.detail.from, to: e.detail.to, types: [...e.detail.types] });
		});
		return true;
	})()`)); err != nil {
		t.Fatalf("arm: %v", err)
	}
}

// labVTActive reports document.activeViewTransition's types, or "" when
// no transition is active.
// labVTActive reports document.activeViewTransition's types, or "" when
// no transition is active. ViewTransition.types is a setlike
// (ViewTransitionTypeSet in Chrome), so spread it, don't array-method it.
func labVTActive(t *testing.T, ctx context.Context) string {
	t.Helper()
	var out string
	if err := chromedp.Do(ctx, chromedptest.EvalInto(
		`(() => { const vt = document.activeViewTransition; return vt ? [...(vt.types || [])].join(',') : ''; })()`, &out)); err != nil {
		t.Fatalf("active: %v", err)
	}
	return out
}

// labVTEvents returns the recorded gofastr:transition events.
func labVTEvents(t *testing.T, ctx context.Context) []map[string]any {
	t.Helper()
	var raw string
	if err := chromedp.Do(ctx, chromedptest.EvalInto(`JSON.stringify(window.__labVT || [])`, &raw)); err != nil {
		t.Fatalf("events: %v", err)
	}
	var out []map[string]any
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatalf("events json: %v", err)
	}
	return out
}

// navigation's swap rides document.startViewTransition with the
// direction as a type (forward on click, back on popstate going back,
// reload on refresh()), a second navigation skips the running one, and
// preventDefault on gofastr:transition commits the swap with NO
// transition.
func TestViewTransitionWrapperE2E(t *testing.T) {
	app := buildApp()
	if err := app.InitPlugins(); err != nil {
		t.Fatalf("init plugins: %v", err)
	}
	srv := labServer(t, app.Router())
	base := srv.URL
	browser := labBrowserCtx(t)
	ctx, cancel := chromedp.NewContext(browser)
	t.Cleanup(cancel)
	tctx, tcancel := context.WithTimeout(ctx, 120*time.Second)
	t.Cleanup(tcancel)

	chromedptest.MustDof(t, tctx, "navigate", chromedp.Navigate(base+"/settings"))
	labVTArm(t, tctx)

	wait := chromedp.Sleep(200 * time.Millisecond)

	// Forward: click nav to /inbox.
	labClickNav(t, tctx, "/inbox")
	chromedptest.MustDof(t, tctx, "inbox", chromedp.WaitVisible(chromedp.CSS(`#lab-SCREEN-INBOX`)), wait)
	if got := labVTActive(t, tctx); got != "forward" {
		t.Errorf("after click nav: activeViewTransition.types = %q, want %q", got, "forward")
	}
	evs := labVTEvents(t, tctx)
	if len(evs) != 1 || evs[0]["from"] != "/settings" || evs[0]["to"] != "/inbox" {
		t.Errorf("gofastr:transition events = %v, want one /settings -> /inbox", evs)
	} else if types, _ := evs[0]["types"].([]any); len(types) != 1 || types[0] != "forward" {
		t.Errorf("event types = %v, want [forward]", evs[0]["types"])
	}

	// Back: popstate to /settings carries the 'back' type (the running
	// forward transition is skipped, not awaited).
	labBack(t, tctx)
	chromedptest.MustDof(t, tctx, "settings", chromedp.WaitVisible(chromedp.CSS(`#lab-SCREEN-SETTINGS`)), wait)
	if got := labVTActive(t, tctx); got != "back" {
		t.Errorf("after Back: activeViewTransition.types = %q, want %q", got, "back")
	}
	evs = labVTEvents(t, tctx)
	if len(evs) != 2 || evs[1]["to"] != "/settings" {
		t.Errorf("gofastr:transition events = %v, want a second one to /settings", evs)
	}

	// reload: refresh() re-renders the current screen.
	chromedptest.MustDof(t, tctx, "refresh", chromedptest.Send(page.BringToFront, cdp.Empty{}), chromedp.Evaluate[chromedp.Void](`window.__gofastr.refresh()`), wait)
	chromedptest.MustDof(t, tctx, "refresh settings", chromedp.WaitVisible(chromedp.CSS(`#lab-SCREEN-SETTINGS`)))
	if got := labVTActive(t, tctx); got != "reload" {
		t.Errorf("after refresh(): activeViewTransition.types = %q, want %q", got, "reload")
	}

	// Cancelled: preventDefault on gofastr:transition commits the swap
	// synchronously with NO transition. The click is programmatic: the
	// 30s-armed transition from refresh() is still active, and while a
	// view transition animates the snapshot overlay owns hit-testing
	// (elementFromPoint at a link returns <html>), so a coordinate
	// click would be eaten by the platform. That platform behavior is
	// itself part of the P11 measurement (see the report).
	chromedptest.MustDof(t, tctx, "arm cancel",
		chromedp.Evaluate[chromedp.Void](`document.addEventListener('gofastr:transition', (e) => e.preventDefault(), { once: true }); true`),
	)
	chromedptest.MustDof(t, tctx, "click inbox", chromedp.Evaluate[chromedp.Void](`document.querySelector('a[data-nav="/inbox"]').click(); true`))
	chromedptest.MustDof(t, tctx, "inbox (cancelled)", chromedp.WaitVisible(chromedp.CSS(`#lab-SCREEN-INBOX`)), wait)
	// No NEW transition: the refresh() reload transition is still
	// active (30s-armed), so "no active transition" cannot be asserted
	// directly — assert the active one is still that SAME object and
	// not a transition this navigation started.
	var same string
	chromedptest.MustDof(t, tctx, "same check", chromedptest.EvalInto(
		`(() => { const vt = document.activeViewTransition; return vt && vt.types && vt.types.has ? (vt.types.has('reload') ? 'reload-still' : 'new:' + [...vt.types].join(',')) : 'none'; })()`, &same))
	if same != "reload-still" {
		t.Errorf("a cancelled transition must not start one; activeViewTransition reads %q", same)
	}
	evs = labVTEvents(t, tctx)
	if len(evs) != 4 {
		t.Errorf("gofastr:transition fired %d times, want 4 (forward, back, reload, cancelled)", len(evs))
	}
}

// TestViewTransitionMirrorE2E pins the CSP-safe name assignment: after
// a navigation into the /items group the detail primary's cell (marked
// data-cui-vt="vt-items-primary" by the server, P11-B generated name)
// carries the CSSOM view-transition-name, the marker itself is in the
// SSR bytes, and the generated rules ship in app.css.
func TestViewTransitionMirrorE2E(t *testing.T) {
	app := buildApp()
	if err := app.InitPlugins(); err != nil {
		t.Fatalf("init plugins: %v", err)
	}
	srv := labServer(t, app.Router())
	base := srv.URL

	// JS-off first: the marker is server-rendered, and the generated
	// CSS (name assignment + back variant) rides the items layer's own
	// transition sheet, which the layer root names.
	res, err := http.Get(base + "/items/1")
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if !strings.Contains(string(body), `data-cui-vt="vt-items-primary"`) {
		t.Errorf("SSR /items/1 missing data-cui-vt=\"vt-items-primary\"")
	}
	sheets := regexp.MustCompile(`data-cui-comp="(cui-vt-[0-9a-f]+)"`).FindAllStringSubmatch(string(body), -1)
	if sheets == nil {
		t.Fatal("SSR /items/1 names no transition sheet (data-cui-comp=\"cui-vt-…\")")
	}
	var css []byte
	for _, sheet := range sheets {
		cssRes, err := http.Get(base + "/__gofastr/comp/" + sheet[1] + ".css")
		if err != nil {
			t.Fatalf("get transition sheet: %v", err)
		}
		b, _ := io.ReadAll(cssRes.Body)
		cssRes.Body.Close()
		css = append(css, b...)
	}
	for _, want := range []string{
		`[data-cui-vt="vt-items-primary"]`,
		`:root:active-view-transition-type(back)::view-transition-new(vt-items-primary)`,
	} {
		if !strings.Contains(string(css), want) {
			t.Errorf("the page's transition sheets miss generated rule %q", want)
		}
	}

	browser := labBrowserCtx(t)
	ctx, cancel := chromedp.NewContext(browser)
	t.Cleanup(cancel)
	tctx, tcancel := context.WithTimeout(ctx, 120*time.Second)
	t.Cleanup(tcancel)
	if err := chromedp.Do(tctx, chromedp.Navigate(base+"/settings")); err != nil {
		t.Fatalf("navigate: %v", err)
	}
	labVTArm(t, tctx)
	labClickNav(t, tctx, "/items/1")
	if err := chromedp.Do(tctx,
		chromedp.WaitVisible(chromedp.CSS(`#lab-SCREEN-DETAIL-1`)),
		chromedp.Sleep(200*time.Millisecond),
	); err != nil {
		t.Fatalf("detail: %v", err)
	}
	var name string
	if err := chromedp.Do(tctx, chromedptest.EvalInto(
		`(() => { const el = document.querySelector('[data-cui-vt="vt-items-primary"]'); return el ? el.getAttribute('data-cui-vt') + '=' + el.style.viewTransitionName : '!missing'; })()`, &name)); err != nil {
		t.Fatalf("mirror read: %v", err)
	}
	if name != "vt-items-primary=vt-items-primary" {
		t.Errorf("CSSOM viewTransitionName = %q, want the marker mirrored (a style attribute would break the CSP)", name)
	}
}

// TestBackMirrorsTheSlideE2E reads the animations Chrome runs on the
// snapshots. A back rule whose selector matches nothing still looks right in
// the CSS text.
func TestBackMirrorsTheSlideE2E(t *testing.T) {
	app := buildApp()
	if err := app.InitPlugins(); err != nil {
		t.Fatalf("init plugins: %v", err)
	}
	base := labServer(t, app.Router()).URL
	preset, err := uiapp.ViewTransitionPresetCSS("slide")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := chromedp.NewContext(labBrowserCtx(t))
	t.Cleanup(cancel)
	tctx, tcancel := context.WithTimeout(ctx, 120*time.Second)
	t.Cleanup(tcancel)
	chromedptest.MustDof(t, tctx, "navigate", chromedp.Navigate(base+"/items/1"))
	labVTArm(t, tctx)
	chromedptest.MustDof(t, tctx, "add the root preset", chromedp.Evaluate[chromedp.Void](fmt.Sprintf(`(() => {
		const sheet = new CSSStyleSheet();
		sheet.replaceSync(%q);
		document.adoptedStyleSheets = [...document.adoptedStyleSheets, sheet];
	})()`, preset)))

	check := func(when, screen string, want ...string) {
		t.Helper()
		var got string
		chromedptest.MustDof(t, tctx, when, chromedp.WaitVisible(chromedp.CSS(screen)), chromedp.Sleep(200*time.Millisecond), chromedptest.EvalInto(
			`document.getAnimations().map(a => (a.effect.pseudoElement || '') + ' ' + a.animationName).filter(s => /^::view-transition-(old|new)/.test(s)).sort().join('\n')`, &got))
		for _, w := range want {
			if !slices.Contains(strings.Split(got, "\n"), w) {
				t.Errorf("%s: Chrome does not run %q; it runs\n%s", when, w, got)
			}
		}
	}
	labClickNav(t, tctx, "/items/2")
	check("forward", "#lab-SCREEN-DETAIL-2",
		"::view-transition-new(vt-items-primary) vt-items-primary-in",
		"::view-transition-new(root) cui-vt-slide-in", "::view-transition-old(root) cui-vt-slide-out")
	labBack(t, tctx)
	check("back", "#lab-SCREEN-DETAIL-1",
		"::view-transition-new(vt-items-primary) vt-items-primary-in-back",
		"::view-transition-new(root) cui-vt-slide-in-b", "::view-transition-old(root) cui-vt-slide-out-b")
}

// TestViewTransitionReducedMotionE2E pins the default-not-animate rule:
// under prefers-reduced-motion: reduce no transition starts (and the
// gofastr:transition event does not fire), navigation still works.
func TestViewTransitionReducedMotionE2E(t *testing.T) {
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	opts := append(chromedp.DefaultExecAllocatorOptions[:],
		chromedp.Flag("headless", true),
		chromedp.Flag("disable-gpu", true),
		chromedp.Flag("no-sandbox", true),
		chromedp.Flag("force-prefers-reduced-motion", true),
		chromedp.WSURLReadTimeout(90*time.Second), chromedp.StartTimeout(90*time.Second),
		chromedp.WindowSize(1280, 800),
	)
	allocCtx, allocCancel := chromedp.NewExecAllocator(context.Background(), opts...)
	t.Cleanup(allocCancel)
	root, cancel := chromedp.NewContext(allocCtx)
	t.Cleanup(cancel)
	if err := chromedp.Do(root); err != nil {
		t.Fatalf("browser failed to start: %v", err)
	}

	app := buildApp()
	if err := app.InitPlugins(); err != nil {
		t.Fatalf("init plugins: %v", err)
	}
	srv := labServer(t, app.Router())
	base := srv.URL
	ctx, cancel2 := chromedp.NewContext(root)
	t.Cleanup(cancel2)
	tctx, tcancel := context.WithTimeout(ctx, 120*time.Second)
	t.Cleanup(tcancel)

	if err := chromedp.Do(tctx, chromedp.Navigate(base+"/settings")); err != nil {
		t.Fatalf("navigate: %v", err)
	}
	labVTArm(t, tctx)
	labClickNav(t, tctx, "/inbox")
	if err := chromedp.Do(tctx,
		chromedp.WaitVisible(chromedp.CSS(`#lab-SCREEN-INBOX`)),
		chromedp.Sleep(200*time.Millisecond),
	); err != nil {
		t.Fatalf("inbox: %v", err)
	}
	if got := labVTActive(t, tctx); got != "" {
		t.Errorf("reduced motion: a transition started anyway (types=%q); the default must not animate", got)
	}
	if evs := labVTEvents(t, tctx); len(evs) != 0 {
		t.Errorf("reduced motion: gofastr:transition fired %v times; it must not fire when no transition can run", len(evs))
	}
}

// labPaneScroll reads the list pane's scrollTop.
func labPaneScroll(t *testing.T, ctx context.Context) float64 {
	t.Helper()
	var out float64
	if err := chromedp.Do(ctx, chromedptest.EvalInto(`(document.querySelector('nav:has(> #lab-list)') || {scrollTop: -1}).scrollTop`, &out)); err != nil {
		t.Fatalf("pane scroll: %v", err)
	}
	return out
}

// labWinScroll reads window.scrollY.
func labWinScroll(t *testing.T, ctx context.Context) float64 {
	t.Helper()
	var out float64
	if err := chromedp.Do(ctx, chromedptest.EvalInto(`window.scrollY`, &out)); err != nil {
		t.Fatalf("win scroll: %v", err)
	}
	return out
}

// labElTop reads an element's distance from the top of the viewport.
func labElTop(t *testing.T, ctx context.Context, id string) float64 {
	t.Helper()
	var out float64
	if err := chromedp.Do(ctx, chromedptest.EvalInto(
		`(document.getElementById('`+id+`') || {getBoundingClientRect: () => ({top: -9999})}).getBoundingClientRect().top`, &out)); err != nil {
		t.Fatalf("el top: %v", err)
	}
	return out
}

// labClickNavNoScroll clicks a header link PROGRAMMATICALLY: chromedp's
// coordinate click first scrolls the link into view, and for a header
// link that means scrolling the WINDOW back to 0 — the runtime then
// (correctly) records the last-seen position, 0, as the leave state.
// A programmatic click performs no reveal scroll, so what the user
// (test) left on screen is what gets recorded.
func labClickNavNoScroll(t *testing.T, ctx context.Context, href string) {
	t.Helper()
	labSkipVT(t, ctx)
	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](
		`document.querySelector('a[data-nav="`+href+`"]').click(); true`)); err != nil {
		t.Fatalf("click %s: %v", href, err)
	}
}

func labSample(t *testing.T, ctx context.Context) (win, pane float64) {
	t.Helper()
	var raw string
	if err := chromedp.Do(ctx, chromedptest.EvalInto(`JSON.stringify({
		w: window.scrollY,
		p: (document.querySelector('nav:has(> #lab-list)') || {scrollTop: 0}).scrollTop,
	})`, &raw)); err != nil {
		t.Fatalf("sample: %v", err)
	}
	var v struct {
		W float64 `json:"w"`
		P float64 `json:"p"`
	}
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		t.Fatalf("sample json: %v", err)
	}
	return v.W, v.P
}

const labSettle = 350 * time.Millisecond

// TestScrollRestoreBackE2E pins P12-A: Back restores the WINDOW and the
// scrolled LIST PANE (a kept layer's pane re-applied from the cached
// envelope lands at scrollTop 0 and needs its position back), a
// refetched (cache-evicted) Back restores the same pixels, the pane
// survives a KEPT-layer navigation untouched, forward navigations start
// at the top, and a hash link lands on its section.
func TestScrollRestoreBackE2E(t *testing.T) {
	app := buildApp()
	if err := app.InitPlugins(); err != nil {
		t.Fatalf("init plugins: %v", err)
	}
	srv := labServer(t, app.Router())
	base := srv.URL
	browser := labBrowserCtx(t)
	ctx, cancel := chromedp.NewContext(browser)
	t.Cleanup(cancel)
	tctx, tcancel := context.WithTimeout(ctx, 180*time.Second)
	t.Cleanup(tcancel)

	// scrollRestoration stays manual (the runtime's own contract).
	var sr string
	chromedptest.MustDof(t, tctx, "navigate",
		chromedp.Navigate(base+"/items"),
		chromedp.WaitVisible(chromedp.CSS(`#lab-SCREEN-ITEMS`)),
		chromedptest.EvalInto(`history.scrollRestoration`, &sr),
	)
	if sr != "manual" {
		t.Errorf("history.scrollRestoration = %q, want manual (the browser's own restore fires before the swapped content exists)", sr)
	}

	// Scroll the pane, leave, come Back (cached replay).
	chromedptest.MustDof(t, tctx, "scroll pane", chromedp.Evaluate[chromedp.Void](`document.querySelector('nav:has(> #lab-list)').scrollTop = 300; true`), chromedp.Sleep(100*time.Millisecond))
	labClickNavNoScroll(t, tctx, "/settings")
	chromedptest.MustDof(t, tctx, "settings", chromedp.WaitVisible(chromedp.CSS(`#lab-SCREEN-SETTINGS`)), chromedp.Sleep(labSettle))
	if got := labPaneScroll(t, tctx); got > 0 {
		t.Fatalf("pane scrollTop after leaving /items = %v, want none (the settings page has no pane)", got)
	}
	labBack(t, tctx)
	chromedptest.MustDof(t, tctx, "back to items", chromedp.WaitVisible(chromedp.CSS(`#lab-SCREEN-ITEMS`)), chromedp.Sleep(labSettle))
	if got := labPaneScroll(t, tctx); got < 290 || got > 310 {
		t.Errorf("after cached Back: pane scrollTop = %v, want ~300 (the re-applied fill lands at 0; the runtime must restore the recorded pane position)", got)
	}

	// A KEPT-layer navigation does not touch the pane at all. The row
	// click is programmatic: chromedp's coordinate click first scrolls
	// the row into view INSIDE the pane (that reveal scroll is a real
	// user action too — it just is not this assertion's subject).
	labSkipVT(t, tctx)
	chromedptest.MustDof(t, tctx, "click row 7", chromedptest.Send(page.BringToFront, cdp.Empty{}), chromedp.Evaluate[chromedp.Void](
		`document.querySelector('a[data-row="7"]').click(); true`))
	chromedptest.MustDof(t, tctx, "detail 7", chromedp.WaitVisible(chromedp.CSS(`#lab-SCREEN-DETAIL-7`)), chromedp.Sleep(labSettle))
	if got := labPaneScroll(t, tctx); got < 290 || got > 310 {
		t.Errorf("after kept-layer nav to /items/7: pane scrollTop = %v, want ~300 (the layer keeps its DOM)", got)
	}
	// Forward click navigation: the WINDOW starts at the top.
	if got := labWinScroll(t, tctx); got > 5 {
		t.Errorf("after a forward click nav the window must start at the top, scrollY = %v", got)
	}

	// Leave for /settings and Back with the cache EVICTED: the pane
	// re-renders from a fresh fetch and must still restore.
	chromedptest.MustDof(t, tctx, "scroll", chromedp.Evaluate[chromedp.Void](`window.scrollTo(0, 200); document.querySelector('nav:has(> #lab-list)').scrollTop = 260; true`), chromedp.Sleep(100*time.Millisecond))
	w0, _ := labSample(t, tctx)
	labClickNavNoScroll(t, tctx, "/settings")
	chromedptest.MustDof(t, tctx, "settings 2", chromedp.WaitVisible(chromedp.CSS(`#lab-SCREEN-SETTINGS`)), chromedp.Sleep(labSettle))
	chromedptest.MustDof(t, tctx, "invalidate", chromedp.Evaluate[chromedp.Void](`window.__gofastr.invalidate('*'); true`))
	labBack(t, tctx)
	chromedptest.MustDof(t, tctx, "back to detail 7 (refetched)", chromedp.WaitVisible(chromedp.CSS(`#lab-SCREEN-DETAIL-7`)), chromedp.Sleep(labSettle))
	w1, p1 := labSample(t, tctx)
	if w1 < w0-10 || w1 > w0+10 {
		t.Errorf("after refetched Back: window scrollY = %v, want ~%v", w1, w0)
	}
	if p1 < 250 || p1 > 270 {
		t.Errorf("after refetched Back: pane scrollTop = %v, want ~260", p1)
	}
}

// TestScrollRestoreWindowAnchorE2E pins the long-detail window case:
// scrolled deep into /items/30, Back returns to the same PIXEL offset
// (identical content, so pixel restore is exact). The height-changed
// case lives in TestScrollRestoreHeightChangeE2E.
func TestScrollRestoreWindowAnchorE2E(t *testing.T) {
	app := buildApp()
	if err := app.InitPlugins(); err != nil {
		t.Fatalf("init plugins: %v", err)
	}
	srv := labServer(t, app.Router())
	base := srv.URL
	browser := labBrowserCtx(t)
	ctx, cancel := chromedp.NewContext(browser)
	t.Cleanup(cancel)
	tctx, tcancel := context.WithTimeout(ctx, 120*time.Second)
	t.Cleanup(tcancel)

	if err := chromedp.Do(tctx,
		chromedp.Navigate(base+"/items/30"),
		chromedp.WaitVisible(chromedp.CSS(`#lab-SCREEN-DETAIL-30`)),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('lab-detail-p20').scrollIntoView(); true`),
		chromedp.Sleep(150*time.Millisecond),
	); err != nil {
		t.Fatalf("setup: %v", err)
	}
	top0 := labElTop(t, tctx, "lab-detail-p20")
	w0 := labWinScroll(t, tctx)
	if w0 < 300 {
		t.Fatalf("window did not scroll before leaving (scrollY=%v); the test is vacuous", w0)
	}
	labClickNavNoScroll(t, tctx, "/settings")
	if err := chromedp.Do(tctx, chromedp.WaitVisible(chromedp.CSS(`#lab-SCREEN-SETTINGS`)), chromedp.Sleep(labSettle)); err != nil {
		t.Fatalf("settings: %v", err)
	}
	labBack(t, tctx)
	if err := chromedp.Do(tctx, chromedp.WaitVisible(chromedp.CSS(`#lab-SCREEN-DETAIL-30`)), chromedp.Sleep(labSettle)); err != nil {
		t.Fatalf("back: %v", err)
	}
	if w1 := labWinScroll(t, tctx); w1 < w0-10 || w1 > w0+10 {
		t.Errorf("after Back: window scrollY = %v, want ~%v", w1, w0)
	}
	if top1 := labElTop(t, tctx, "lab-detail-p20"); top1 < top0-10 || top1 > top0+10 {
		t.Errorf("after Back: paragraph 20 sits at %v from the viewport top, want ~%v", top1, top0)
	}
}

// TestScrollRestoreHeightChangeE2E pins P12-A's recorded weakness on
// the height-changed case: Back into a REFETCHED /wobble whose toolbar
// fill (above the content) re-rendered with MORE lines shifts every
// offset below it, and pixel restore lands the user at the same
// absolute offset — which is a DIFFERENT part of the page. The
// paragraph that was at the top of the viewport is off by the toolbar's
// height delta. (Variant B's test asserts the fix.)
func TestScrollRestoreHeightChangeE2E(t *testing.T) {
	app := buildApp()
	if err := app.InitPlugins(); err != nil {
		t.Fatalf("init plugins: %v", err)
	}
	srv := labServer(t, app.Router())
	base := srv.URL
	browser := labBrowserCtx(t)
	ctx, cancel := chromedp.NewContext(browser)
	t.Cleanup(cancel)
	tctx, tcancel := context.WithTimeout(ctx, 120*time.Second)
	t.Cleanup(tcancel)

	wobbleOverride.Store(0)
	if err := chromedp.Do(tctx,
		chromedp.Navigate(base+"/wobble"),
		chromedp.WaitVisible(chromedp.CSS(`#lab-SCREEN-WOBBLE`)),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('lab-wobble-p10').scrollIntoView(); true`),
		chromedp.Sleep(150*time.Millisecond),
	); err != nil {
		t.Fatalf("setup: %v", err)
	}
	var height0 float64
	if err := chromedp.Do(tctx, chromedptest.EvalInto(`document.getElementById('lab-wobble-toolbar').getBoundingClientRect().height`, &height0)); err != nil {
		t.Fatalf("toolbar height: %v", err)
	}
	top0 := labElTop(t, tctx, "lab-wobble-p10")
	w0 := labWinScroll(t, tctx)
	if w0 < 300 {
		t.Fatalf("window did not scroll (scrollY=%v); vacuous", w0)
	}
	labClickNavNoScroll(t, tctx, "/settings")
	if err := chromedp.Do(tctx, chromedp.WaitVisible(chromedp.CSS(`#lab-SCREEN-SETTINGS`)), chromedp.Sleep(labSettle)); err != nil {
		t.Fatalf("settings: %v", err)
	}
	if err := chromedp.Do(tctx, chromedp.Evaluate[chromedp.Void](`window.__gofastr.invalidate('*'); true`)); err != nil {
		t.Fatalf("invalidate: %v", err)
	}
	// The Back visit must grow the toolbar by two token-spaced lines:
	// growth is the case where pixel restore misplaces the anchor (a
	// shrink clamps to the new max scroll, which lands the anchor at
	// the same viewport offset by accident — recorded in the report).
	wobbleOverride.Store(2)
	labBack(t, tctx)
	if err := chromedp.Do(tctx, chromedp.WaitVisible(chromedp.CSS(`#lab-SCREEN-WOBBLE`)), chromedp.Sleep(labSettle)); err != nil {
		t.Fatalf("back: %v", err)
	}
	var height1 float64
	if err := chromedp.Do(tctx, chromedptest.EvalInto(`document.getElementById('lab-wobble-toolbar').getBoundingClientRect().height`, &height1)); err != nil {
		t.Fatalf("toolbar height: %v", err)
	}
	if height1 <= height0 {
		t.Fatalf("toolbar did not grow across the refetch (%v -> %v); the height-change case is vacuous", height0, height1)
	}
	w1 := labWinScroll(t, tctx)
	top1 := labElTop(t, tctx, "lab-wobble-p10")
	t.Logf("toolbar height %v -> %v; window %v -> %v; paragraph 10 viewport-top %v -> %v", height0, height1, w0, w1, top0, top1)
	// The anchored paragraph sits where it sat.
	if top1 < top0-12 || top1 > top0+12 {
		t.Errorf("anchor restore: paragraph 10 viewport-top %v -> %v; the anchor must keep its offset", top0, top1)
	}
	// The window scrolled the toolbar delta further to keep it.
	if grown := height1 - height0; w1 < w0+grown-16 || w1 > w0+grown+16 {
		t.Errorf("anchor restore: window %v -> %v; want the toolbar growth (%vpx) absorbed", w0, w1, grown)
	}
}

// TestScrollAnchorGoneFallsBackToPixelsE2E pins P12-B's fallback: when
// the refetched page no longer CONTAINS the anchor (fewer paragraphs),
// the restore falls back to the recorded pixel offset, clamped to the
// shorter page.
func TestScrollAnchorGoneFallsBackToPixelsE2E(t *testing.T) {
	app := buildApp()
	if err := app.InitPlugins(); err != nil {
		t.Fatalf("init plugins: %v", err)
	}
	srv := labServer(t, app.Router())
	base := srv.URL
	browser := labBrowserCtx(t)
	ctx, cancel := chromedp.NewContext(browser)
	t.Cleanup(cancel)
	tctx, tcancel := context.WithTimeout(ctx, 120*time.Second)
	t.Cleanup(tcancel)

	wobbleOverride.Store(0)
	wobbleParas.Store(20)
	if err := chromedp.Do(tctx,
		chromedp.Navigate(base+"/wobble"),
		chromedp.WaitVisible(chromedp.CSS(`#lab-SCREEN-WOBBLE`)),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('lab-wobble-p10').scrollIntoView(); true`),
		chromedp.Sleep(150*time.Millisecond),
	); err != nil {
		t.Fatalf("setup: %v", err)
	}
	w0 := labWinScroll(t, tctx)
	if w0 < 300 {
		t.Fatalf("window did not scroll (scrollY=%v); vacuous", w0)
	}
	labClickNavNoScroll(t, tctx, "/settings")
	if err := chromedp.Do(tctx, chromedp.WaitVisible(chromedp.CSS(`#lab-SCREEN-SETTINGS`)), chromedp.Sleep(labSettle)); err != nil {
		t.Fatalf("settings: %v", err)
	}
	if err := chromedp.Do(tctx, chromedp.Evaluate[chromedp.Void](`window.__gofastr.invalidate('*'); true`)); err != nil {
		t.Fatalf("invalidate: %v", err)
	}
	// The Back visit drops the paragraphs the anchor pointed at.
	wobbleParas.Store(5)
	labBack(t, tctx)
	if err := chromedp.Do(tctx, chromedp.WaitVisible(chromedp.CSS(`#lab-SCREEN-WOBBLE`)), chromedp.Sleep(labSettle)); err != nil {
		t.Fatalf("back: %v", err)
	}
	var gone bool
	if err := chromedp.Do(tctx, chromedptest.EvalInto(`!document.getElementById('lab-wobble-p10')`, &gone)); err != nil || !gone {
		t.Fatalf("p10 must be gone on the refetched page (err %v, gone %v)", err, gone)
	}
	w1 := labWinScroll(t, tctx)
	var maxScroll float64
	if err := chromedp.Do(tctx, chromedptest.EvalInto(
		`document.documentElement.scrollHeight - innerHeight`, &maxScroll)); err != nil {
		t.Fatalf("max scroll: %v", err)
	}
	want := math.Min(w0, maxScroll)
	if w1 < want-12 || w1 > want+12 {
		t.Errorf("anchor gone: window %v, want the pixel fallback ~%v (recorded %v, max %v)", w1, want, w0, maxScroll)
	}
}

// TestScrollHashLinkE2E pins the hash case: a click navigation to
// /items/30#lab-detail-p2 lands ON the section (scrollToHash), not the
// top and not a recorded position.
func TestScrollHashLinkE2E(t *testing.T) {
	app := buildApp()
	if err := app.InitPlugins(); err != nil {
		t.Fatalf("init plugins: %v", err)
	}
	srv := labServer(t, app.Router())
	base := srv.URL
	browser := labBrowserCtx(t)
	ctx, cancel := chromedp.NewContext(browser)
	t.Cleanup(cancel)
	tctx, tcancel := context.WithTimeout(ctx, 120*time.Second)
	t.Cleanup(tcancel)

	if err := chromedp.Do(tctx, chromedp.Navigate(base+"/settings"),
		chromedp.WaitVisible(chromedp.CSS(`#lab-SCREEN-SETTINGS`))); err != nil {
		t.Fatalf("navigate: %v", err)
	}
	labClickNav(t, tctx, "/items/30#lab-detail-p2")
	if err := chromedp.Do(tctx,
		chromedp.WaitVisible(chromedp.CSS(`#lab-SCREEN-DETAIL-30`)),
		chromedp.Sleep(labSettle),
	); err != nil {
		t.Fatalf("detail 30: %v", err)
	}
	if top := labElTop(t, tctx, "lab-detail-p2"); top < -20 || top > 60 {
		t.Errorf("hash navigation: paragraph 2 sits at %v from the viewport top, want ~0 (the section, not the page top)", top)
	}
}

// labHost extracts the lab's mounted UIHost (the same lookup
// ExportStatic does) so tests and the --export flag can drive the
// static builder directly.
func labHost(t *testing.T, fwApp *framework.App) *uihost.UIHost {
	t.Helper()
	for _, m := range fwApp.Mountables() {
		if host, ok := m.(*uihost.UIHost); ok {
			return host
		}
	}
	t.Fatal("layoutlab: no uihost.UIHost mounted")
	return nil
}

// labExportStatic exports the lab under the current env into a fresh
// temp dir using the lab's own export set (labExportExcludes, plus any
// per-test extras) and serves it with a plain http.FileServer — no
// GoFastr server, exactly what a static host does: whole documents,
// every request header ignored.
func labExportStatic(t *testing.T, exclude ...string) *httptest.Server {
	t.Helper()
	fwApp := buildApp()
	if err := fwApp.InitPlugins(); err != nil {
		t.Fatalf("init plugins: %v", err)
	}
	dir := t.TempDir()
	ex := append([]string{}, labExportExcludes...)
	ex = append(ex, exclude...)
	if _, err := (&static.Builder{
		Host:          labHost(t, fwApp),
		OutDir:        dir,
		ExcludeRoutes: ex,
	}).Build(context.Background()); err != nil {
		t.Fatalf("export: %v", err)
	}
	if err := writeLabScripts(dir); err != nil {
		t.Fatalf("export scripts: %v", err)
	}
	// P14 (spike/layout-static): a miss serves the exported 404.html
	// with status 404 — the shape GitHub Pages, Netlify, Cloudflare
	// Pages and S3 website hosting all give. The file server runs
	// against a recorder so its own resolution (the trailing-slash 301s,
	// index.html for directories) is untouched and only its 404 answers
	// are replaced.
	files := http.FileServer(http.Dir(dir))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec := httptest.NewRecorder()
		files.ServeHTTP(rec, r)
		if rec.Code == http.StatusNotFound {
			if body, err := os.ReadFile(filepath.Join(dir, "404.html")); err == nil {
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write(body)
				return
			}
		}
		for k, v := range rec.Header() {
			w.Header()[k] = v
		}
		w.WriteHeader(rec.Code)
		_, _ = w.Write(rec.Body.Bytes())
	}))
	t.Cleanup(srv.Close)
	return srv
}

// labJSON evaluates expr (a JSON.stringify expression) and unmarshals
// it into out, the labListState pattern.
func labJSON(t *testing.T, ctx context.Context, expr string, out any) {
	t.Helper()
	var raw string
	if err := chromedp.Do(ctx, chromedptest.EvalInto(expr, &raw)); err != nil {
		t.Fatalf("eval: %v", err)
	}
	if err := json.Unmarshal([]byte(raw), out); err != nil {
		t.Fatalf("json %q: %v", raw, err)
	}
}

// TestP13LiveBackKeepsGroupLayer is bug 2: the boot capture was keyed
// at layer 0 (mainSlotKey), so Back to the FIRST page loaded replayed
// it at the shell slot and replaced the kept /items group layer — the
// typed filter died with it. The entry must instead be keyed at the
// layer a later Back actually swaps at.
func TestP13LiveBackKeepsGroupLayer(t *testing.T) {
	srv := labServe(t)
	browser := labBrowserCtx(t)
	ctx, cancel := chromedp.NewContext(browser)
	t.Cleanup(cancel)
	tctx, tcancel := context.WithTimeout(ctx, 120*time.Second)
	t.Cleanup(tcancel)

	var filter, inputs string
	if err := chromedp.Do(tctx,
		chromedp.Navigate(srv.URL+"/items/1"),
		chromedp.WaitVisible(chromedp.CSS(`#lab-SCREEN-DETAIL-1`)),
		chromedptest.Send(page.BringToFront, cdp.Empty{}),
		chromedp.SetValue(chromedp.CSS(`#lab-filter`), "typed on first page"),
		chromedp.Evaluate[chromedp.Void](`window.__gofastr.navigate('/items/2')`),
		chromedp.WaitVisible(chromedp.CSS(`#lab-SCREEN-DETAIL-2`)),
		chromedp.Sleep(200*time.Millisecond),
		chromedp.Evaluate[chromedp.Void](`history.back()`),
		chromedp.WaitVisible(chromedp.CSS(`#lab-SCREEN-DETAIL-1`)),
		chromedp.Sleep(300*time.Millisecond),
		chromedptest.Into(&filter, chromedp.Value(chromedp.CSS(`#lab-filter`))),
		chromedptest.EvalInto(`document.querySelectorAll('#lab-filter').length + ''`, &inputs),
	); err != nil {
		t.Fatalf("run: %v", err)
	}
	if filter != "typed on first page" {
		t.Errorf("filter after Back = %q, want \"typed on first page\" (the boot entry replayed at the shell slot and replaced the group layer)", filter)
	}
	if inputs != "1" {
		t.Errorf("%s filter inputs after Back, want 1", inputs)
	}
}

// TestP13StaticNavKeepsLayerAndFills is the static-host repro: on a
// plain file server every navigation answer is a whole document, so
// the runtime must read it as an envelope — the swap at the deepest
// shared layer keeps the /items list layer (the typed filter), and the
// outlets OUTSIDE the swapped slot (toolbar, aside, crumbs) show the
// destination's fills. Back replays the captured entry the same way.
func TestP13StaticNavKeepsLayerAndFills(t *testing.T) {
	srv := labExportStatic(t)
	browser := labBrowserCtx(t)
	ctx, cancel := chromedp.NewContext(browser)
	t.Cleanup(cancel)
	tctx, tcancel := context.WithTimeout(ctx, 120*time.Second)
	t.Cleanup(tcancel)

	var filter string
	if err := chromedp.Do(tctx,
		chromedp.Navigate(srv.URL+"/items/1"),
		chromedp.WaitVisible(chromedp.CSS(`#lab-SCREEN-DETAIL-1`)),
		chromedptest.Send(page.BringToFront, cdp.Empty{}),
		chromedp.SetValue(chromedp.CSS(`#lab-filter`), "static typed"),
		// Programmatic click: a coordinate click scrolls the pane first.
		chromedp.Evaluate[chromedp.Void](`document.querySelector('a[data-row="3"]').click(); true`),
		chromedp.WaitVisible(chromedp.CSS(`#lab-SCREEN-DETAIL-3`)),
		chromedp.Sleep(300*time.Millisecond),
	); err != nil {
		t.Fatalf("nav to /items/3: %v", err)
	}
	if got := labRead(t, tctx, toolbarSel); got != "TOOLBAR-ITEMS" {
		t.Errorf("toolbar after /items/3 = %q, want TOOLBAR-ITEMS (the fetched document's fill)", got)
	}
	if got := labRead(t, tctx, asideSel); got != "ASIDE-ITEM-3" {
		t.Errorf("aside after /items/3 = %q, want ASIDE-ITEM-3 (outlets outside the swap must take the destination's fills)", got)
	}
	if got := labRead(t, tctx, crumbsSel); got != "crumbs:/items/3" {
		t.Errorf("crumbs after /items/3 = %q, want crumbs:/items/3", got)
	}
	// The route-bound chip recomputes client-side from route.path; its
	// reducer script is a lab file the export must carry.
	if got := labRead(t, tctx, "#lab-crumbs-bind"); !strings.HasSuffix(strings.TrimRight(got, "/ "), "3") {
		t.Errorf("crumbs chip after /items/3 = %q, want it to end in 3 (the reducer must run on a static host)", got)
	}
	if err := chromedp.Do(tctx, chromedptest.Into(&filter, chromedp.Value(chromedp.CSS(`#lab-filter`)))); err != nil {
		t.Fatalf("read filter: %v", err)
	}
	if filter != "static typed" {
		t.Errorf("filter after /items/3 = %q, want \"static typed\" (the group layer is kept)", filter)
	}

	// Back: the captured entry replays at the same layer — item 1's
	// fills return, the list layer (and the filter) never moves.
	if err := chromedp.Do(tctx,
		chromedp.Evaluate[chromedp.Void](`history.back()`),
		chromedp.WaitVisible(chromedp.CSS(`#lab-SCREEN-DETAIL-1`)),
		chromedp.Sleep(300*time.Millisecond),
		chromedptest.Into(&filter, chromedp.Value(chromedp.CSS(`#lab-filter`))),
	); err != nil {
		t.Fatalf("back: %v", err)
	}
	if got := labRead(t, tctx, asideSel); got != "ASIDE-ITEM-1" {
		t.Errorf("aside after Back = %q, want ASIDE-ITEM-1 (item 1's fill must return)", got)
	}
	if got := labRead(t, tctx, crumbsSel); got != "crumbs:/items/1" {
		t.Errorf("crumbs after Back = %q, want crumbs:/items/1", got)
	}
	if filter != "static typed" {
		t.Errorf("filter after Back = %q, want \"static typed\"", filter)
	}
}

// TestP13StaticCrossGroupSwapsAtSharedLayer: two routes in DIFFERENT
// groups share only the shell, so the swap boundary is the shell's
// slot — but the outlets outside it (toolbar, aside, crumbs) still
// belong to the destination and must show ITS fills, not the origin's.
func TestP13StaticCrossGroupSwapsAtSharedLayer(t *testing.T) {
	srv := labExportStatic(t)
	browser := labBrowserCtx(t)
	ctx, cancel := chromedp.NewContext(browser)
	t.Cleanup(cancel)
	tctx, tcancel := context.WithTimeout(ctx, 120*time.Second)
	t.Cleanup(tcancel)

	if err := chromedp.Do(tctx,
		chromedp.Navigate(srv.URL+"/inbox/1"),
		chromedp.WaitVisible(chromedp.CSS(`#lab-SCREEN-MESSAGE-1`)),
		chromedptest.Send(page.BringToFront, cdp.Empty{}),
		chromedp.Evaluate[chromedp.Void](`window.__gofastr.navigate('/items/2')`),
		chromedp.WaitVisible(chromedp.CSS(`#lab-SCREEN-DETAIL-2`)),
		chromedp.Sleep(300*time.Millisecond),
	); err != nil {
		t.Fatalf("nav /inbox/1 → /items/2: %v", err)
	}
	if got := labRead(t, tctx, toolbarSel); got != "TOOLBAR-ITEMS" {
		t.Errorf("toolbar after cross-group nav = %q, want TOOLBAR-ITEMS (was TOOLBAR-MESSAGE)", got)
	}
	if got := labRead(t, tctx, asideSel); got != "ASIDE-ITEM-2" {
		t.Errorf("aside after cross-group nav = %q, want ASIDE-ITEM-2 (was ASIDE-SENDER-1)", got)
	}
	if got := labRead(t, tctx, crumbsSel); got != "crumbs:/items/2" {
		t.Errorf("crumbs after cross-group nav = %q, want crumbs:/items/2", got)
	}
}

// TestP13ExportRefusesContainedFill: a fill that fails at build time is
// contained to its outlet on a live server, but the export must refuse
// to bake the degraded outlet into the page — the error names the route
// and the outlet address. The route set excludes every failing route
// except /broken/load — route iteration order is the router map's, so
// the refusal is pinned to the one route that can fail.
func TestP13ExportRefusesContainedFill(t *testing.T) {
	fwApp := buildApp()
	if err := fwApp.InitPlugins(); err != nil {
		t.Fatalf("init plugins: %v", err)
	}
	_, err := (&static.Builder{
		Host:          labHost(t, fwApp),
		OutDir:        t.TempDir(),
		ExcludeRoutes: []string{"/mixfail", "/slowfail", "/partsfail", "/broken/panic", "/broken/boundary"},
	}).Build(context.Background())
	if err == nil {
		t.Fatal("export of a route set with /broken/load succeeded; a contained fill failure must refuse the export")
	}
	t.Logf("export error: %v", err)
	if !strings.Contains(err.Error(), "/broken/load") {
		t.Errorf("error does not name the route: %v", err)
	}
	if !strings.Contains(err.Error(), "l:shell#aside") {
		t.Errorf("error does not name the aside outlet address: %v", err)
	}
}

// TestP13LoadingShowsOutsideTransition: the loading content is NOT the
// swap — while it shows there is no active view transition, and the
// transition that wraps the swap starts only when the response lands.
func TestP13LoadingShowsOutsideTransition(t *testing.T) {
	srv := labServe(t)
	browser := labBrowserCtx(t)
	ctx, cancel := chromedp.NewContext(browser)
	t.Cleanup(cancel)
	tctx, tcancel := context.WithTimeout(ctx, 120*time.Second)
	t.Cleanup(tcancel)

	if err := chromedp.Do(tctx,
		chromedp.Navigate(srv.URL+"/settings"),
		chromedp.WaitVisible(chromedp.CSS(`#lab-SCREEN-SETTINGS`)),
		chromedptest.Send(page.BringToFront, cdp.Empty{}),
		chromedp.Evaluate[chromedp.Void](`(() => {
			window.__p13 = { events: 0, duringSwap: null };
			document.addEventListener('gofastr:transition', () => {
				window.__p13.events++;
				queueMicrotask(() => {
					window.__p13.duringSwap = !!document.activeViewTransition;
				});
			});
			return true;
		})()`),
		chromedp.Evaluate[chromedp.Void](`window.__gofastr.navigate('/slow/900')`),
		// The slot's loading content (After=150ms) is up while the
		// 900ms aside fill still holds the response.
		chromedp.Sleep(500*time.Millisecond),
	); err != nil {
		t.Fatalf("nav to /slow/900: %v", err)
	}
	var flight struct {
		Loading bool `json:"loading"`
		VT      bool `json:"vt"`
	}
	labJSON(t, tctx, `JSON.stringify({
		loading: !!document.querySelector('[data-cui-loadstate="shown"]'),
		vt: !!document.activeViewTransition,
	})`, &flight)
	if !flight.Loading {
		t.Error("loading content is not shown while the slow fill holds the response")
	}
	if flight.VT {
		t.Error("document.activeViewTransition is set while the loading content shows — the transition must wrap only the swap")
	}
	var settle struct {
		Events    int  `json:"events"`
		DuringSel bool `json:"duringSwap"`
	}
	if err := chromedp.Do(tctx,
		chromedp.WaitVisible(chromedp.CSS(`#lab-SCREEN-SLOW-900`)),
		chromedp.Sleep(200*time.Millisecond),
	); err != nil {
		t.Fatalf("settle: %v", err)
	}
	labJSON(t, tctx, `JSON.stringify(window.__p13)`, &settle)
	if settle.Events < 1 || !settle.DuringSel {
		t.Errorf("transition events = %d, activeViewTransition during swap = %v; want >=1 and true", settle.Events, settle.DuringSel)
	}
}

// TestP13PartLandingSkipsNoPageTransition (streaming's replacement,
// spike/layout-parts): the page's commit runs through _commitSwap (one
// gofastr:transition event) and every part that lands afterwards
// applies as a plain content update — a part never starts a view
// transition of its own.
func TestP13PartLandingSkipsNoPageTransition(t *testing.T) {
	srv := labServe(t)
	browser := labBrowserCtx(t)
	ctx, cancel := chromedp.NewContext(browser)
	t.Cleanup(cancel)
	tctx, tcancel := context.WithTimeout(ctx, 120*time.Second)
	t.Cleanup(tcancel)

	var out string
	if err := chromedp.Do(tctx,
		chromedp.Navigate(srv.URL+"/parts"),
		chromedp.WaitVisible(chromedp.CSS(`#lab-SCREEN-PARTS`)),
		chromedptest.Send(page.BringToFront, cdp.Empty{}),
		chromedp.Evaluate[chromedp.Void](`(() => {
			window.__p13ev = 0;
			document.addEventListener('gofastr:transition', () => { window.__p13ev++; });
			return true;
		})()`),
		chromedp.Evaluate[chromedp.Void](`window.__gofastr.navigate('/parts2')`),
		chromedp.WaitVisible(chromedp.CSS(`#lab-ASIDE-PARTS2-SLOW`)),
		chromedp.Sleep(300*time.Millisecond),
		chromedptest.EvalInto(`window.__p13ev + ''`, &out),
	); err != nil {
		t.Fatalf("nav to /parts2: %v", err)
	}
	if out != "1" {
		t.Errorf("gofastr:transition events for a parts /parts2 nav = %s, want exactly 1 (the page's commit; a part never starts one)", out)
	}
}

// TestP13SupersededNavDoesNotPoisonCache: the leave-time re-capture
// (P13-B) must only key the page the DOM actually shows. A navigation
// superseded mid-flight (its fetch never landed) leaves the DOM on the
// ORIGIN, and the newer navigation's prevPath names the dropped
// destination — capturing that key over the origin's DOM would poison
// the entry, so Back to it would replay the ORIGIN's bytes under the
// destination's URL. The _liveDomPath guard drops the mismatch.
func TestP13SupersededNavDoesNotPoisonCache(t *testing.T) {
	srv := labServe(t)
	browser := labBrowserCtx(t)
	ctx, cancel := chromedp.NewContext(browser)
	t.Cleanup(cancel)
	tctx, tcancel := context.WithTimeout(ctx, 120*time.Second)
	t.Cleanup(tcancel)

	if err := chromedp.Do(tctx,
		chromedp.Navigate(srv.URL+"/inbox"),
		chromedp.WaitVisible(chromedp.CSS(`#lab-SCREEN-INBOX`)),
		chromedptest.Send(page.BringToFront, cdp.Empty{}),
		// /mix's 800ms aside fill holds the first nav's response; the
		// second nav supersedes it before anything swaps.
		chromedp.Evaluate[chromedp.Void](`window.__gofastr.navigate('/mix')`),
		chromedp.Sleep(50*time.Millisecond),
		chromedp.Evaluate[chromedp.Void](`window.__gofastr.navigate('/settings')`),
		chromedp.WaitVisible(chromedp.CSS(`#lab-SCREEN-SETTINGS`)),
		// Back to the dropped destination: no poisoned entry may
		// replay — the page must be /mix's own content.
		chromedp.Evaluate[chromedp.Void](`history.back()`),
		chromedp.WaitVisible(chromedp.CSS(`#lab-SCREEN-MIX`)),
		chromedp.Sleep(300*time.Millisecond),
	); err != nil {
		t.Fatalf("run: %v", err)
	}
	if got := labRead(t, tctx, `main[data-cui-layout-slot="l:shell"]`); !strings.Contains(got, "SCREEN-MIX") || strings.Contains(got, "SCREEN-INBOX") {
		t.Errorf("main slot after Back to /mix = %q; want SCREEN-MIX and NOT the origin's SCREEN-INBOX (the superseded nav poisoned the cache entry)", got)
	}
}

// toastText reads the nav toast's text and whether it is showing.
func toastText(t *testing.T, ctx context.Context) (string, bool) {
	t.Helper()
	var out string
	if err := chromedp.Do(ctx, chromedptest.EvalInto(`(() => {
		const el = document.querySelector('.cui-nav-toast');
		if (!el) return '';
		return (el.classList.contains('is-visible') ? '1' : '0') + el.textContent;
	})()`, &out)); err != nil {
		t.Fatalf("read toast: %v", err)
	}
	if out == "" {
		return "", false
	}
	return out[1:], out[0] == '1'
}

// assertNoToast fails when the nav toast is showing.
func assertNoToast(t *testing.T, ctx context.Context, where string) {
	t.Helper()
	if txt, shown := toastText(t, ctx); shown {
		t.Errorf("toast showing after %s: %q", where, txt)
	}
}

// labBadgeAttr reads the aside's fallback badge attribute and its
// rendered ::before content (the badge text lives in CSS pseudo content
// so the region's textContent stays exact — the labelled-region trick).
func labBadgeAttr(t *testing.T, ctx context.Context) (attr, css string) {
	t.Helper()
	if err := chromedp.Do(ctx, chromedptest.EvalInto(`(() => {
		const el = document.querySelector('[data-cui-outlet="l:shell#aside"] [data-lab-badge]');
		if (!el) return '|';
		const cs = getComputedStyle(el, '::before');
		return el.getAttribute('data-lab-badge') + '|' + (cs ? cs.content : '');
	})()`, &attr)); err != nil {
		t.Fatalf("read badge: %v", err)
	}
	if i := strings.LastIndexByte(attr, '|'); i >= 0 {
		return attr[:i], attr[i+1:]
	}
	return "", ""
}

// assertNotFoundInShell asserts the not-found page's shape inside the
// shell: header present, <main> carrying the error body, outlets at
// their defaults, crumbs naming the requested path. Evaluate-based
// reads, not WaitVisible: on the click path the 404 arrives as a fresh
// cross-document load and chromedp's visibility polling does not cross
// that boundary (measured: marker present, readyState complete, poll
// still times out).
func assertNotFoundInShell(t *testing.T, ctx context.Context) {
	t.Helper()
	if got := labRead(t, ctx, `#shell-header nav`); !strings.Contains(got, "Missing page") {
		t.Errorf("shell header gone or missing the link; nav reads %q", got)
	}
	if got := labRead(t, ctx, `main[data-cui-layout-slot="l:shell"]`); !strings.Contains(got, "404: Page not found") {
		t.Errorf("main slot = %q, want the not-found body", got)
	}
	if got := labRead(t, ctx, asideSel); got != "ASIDE-HELP" {
		t.Errorf("aside = %q, want the default ASIDE-HELP", got)
	}
	if got := labRead(t, ctx, toolbarSel); got != "" {
		t.Errorf("toolbar = %q, want empty", got)
	}
	if got := labRead(t, ctx, crumbsSel); got != "crumbs:/nope" {
		t.Errorf("crumbs = %q, want crumbs:/nope", got)
	}
}

// TestP14LiveNotFoundShowsInShell: navigating to a missing route on a
// live server must show the not-found page rendered THROUGH the shell —
// header still present, <main> carrying the error body, outlets at
// their defaults — at the /nope URL (so Back works), with no toast.
// The SPA path (navigate(), the non-OK envelope apply) and the click
// path (an unknown route falls through to a full document load, which
// now also renders through the shell) are both covered.
func TestP14LiveNotFoundShowsInShell(t *testing.T) {
	srv := labServe(t)
	browser := labBrowserCtx(t)
	ctx, cancel := chromedp.NewContext(browser)
	t.Cleanup(cancel)
	tctx, tcancel := context.WithTimeout(ctx, 120*time.Second)
	t.Cleanup(tcancel)

	// --- SPA path: navigate() fetches a non-OK partial, the runtime
	// applies it inside the live shell. ---
	var url string
	if err := chromedp.Do(tctx,
		chromedp.Navigate(srv.URL+"/items/2"),
		chromedp.WaitVisible(chromedp.CSS(`#lab-SCREEN-DETAIL-2`)),
		chromedptest.Send(page.BringToFront, cdp.Empty{}),
		chromedp.Evaluate[chromedp.Void](`window.__gofastr.navigate('/nope')`),
		chromedp.Sleep(500*time.Millisecond),
		chromedptest.Into(&url, chromedp.Location()),
	); err != nil {
		t.Fatalf("navigate to /nope: %v", err)
	}
	if !strings.HasSuffix(url, "/nope") {
		t.Errorf("URL after navigate to missing page = %q, want it to STAY on /nope", url)
	}
	assertNotFoundInShell(t, tctx)
	assertNoToast(t, tctx, "the SPA 404 navigation")
	// Back returns to the item page with its content (same document,
	// the entry replays from the screen cache).
	labBack(t, tctx)
	if err := chromedp.Do(tctx,
		chromedp.WaitVisible(chromedp.CSS(`#lab-SCREEN-DETAIL-2`)),
		chromedp.Sleep(300*time.Millisecond),
	); err != nil {
		t.Fatalf("back to items/2: %v", err)
	}
	if got := labRead(t, tctx, `main[data-cui-layout-slot="l:shell"]`); !strings.Contains(got, "SCREEN-DETAIL-2") {
		t.Errorf("main slot after Back = %q, want the item page back", got)
	}

	// --- Click path: an anchor whose route the manifest does not know
	// falls through to a full document load; the 404 document itself
	// now renders through the shell. ---
	labClickNav(t, tctx, "/nope")
	if err := chromedp.Do(tctx,
		chromedp.Sleep(600*time.Millisecond),
		chromedptest.Into(&url, chromedp.Location()),
	); err != nil {
		t.Fatalf("settle after click: %v", err)
	}
	if !strings.HasSuffix(url, "/nope") {
		t.Errorf("URL after missing-page click = %q, want /nope", url)
	}
	assertNotFoundInShell(t, tctx)
	assertNoToast(t, tctx, "the full-load 404 navigation")
}

// TestP14StaticServes404Page: the export writes 404.html and a static
// host serves it (status 404) on a miss. Clicking a link the export
// left out (/broken/load — excluded on purpose, its fill fails) shows
// the not-found page inside the shell, no toast, URL kept.
func TestP14StaticServes404Page(t *testing.T) {
	srv := labExportStatic(t)

	// The miss answers 404.html with status 404, HTML content type.
	res, err := http.Get(srv.URL + "/broken/load")
	if err != nil {
		t.Fatalf("get miss: %v", err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	if res.StatusCode != http.StatusNotFound {
		t.Fatalf("miss status = %d, want 404", res.StatusCode)
	}
	if ct := res.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Fatalf("miss Content-Type = %q, want text/html", ct)
	}
	if !strings.Contains(string(body), "404: Page not found") {
		t.Errorf("404.html body lacks the not-found page; got:\n%.400s", body)
	}
	if !strings.Contains(string(body), `data-cui-layout="shell"`) {
		t.Errorf("404.html lacks the root layout shell (the runtime needs its chain to swap at layer 0)")
	}

	browser := labBrowserCtx(t)
	ctx, cancel := chromedp.NewContext(browser)
	t.Cleanup(cancel)
	tctx, tcancel := context.WithTimeout(ctx, 120*time.Second)
	t.Cleanup(tcancel)

	// /broken/load IS in the route manifest (the graph lists every
	// registered route), so the click is an SPA fetch; the host answers
	// 404.html with status 404 and the runtime applies the non-OK
	// document through the doc-envelope reader, inside the shell.
	var url string
	if err := chromedp.Do(tctx,
		chromedp.Navigate(srv.URL+"/items/1"),
		chromedp.WaitVisible(chromedp.CSS(`#lab-SCREEN-DETAIL-1`)),
	); err != nil {
		t.Fatalf("navigate items/1: %v", err)
	}
	labClickNav(t, tctx, "/broken/load")
	if err := chromedp.Do(tctx,
		chromedp.Sleep(600*time.Millisecond),
		chromedptest.Into(&url, chromedp.Location()),
	); err != nil {
		t.Fatalf("settle: %v", err)
	}
	if !strings.HasSuffix(url, "/broken/load") {
		t.Errorf("URL = %q, want it to stay on /broken/load", url)
	}
	if got := labRead(t, tctx, `#shell-header nav`); !strings.Contains(got, "Missing page") {
		t.Errorf("shell header gone; nav reads %q", got)
	}
	if got := labRead(t, tctx, `main[data-cui-layout-slot="l:shell"]`); !strings.Contains(got, "404: Page not found") {
		t.Errorf("main slot = %q, want the not-found body applied from the 404.html document", got)
	} else if strings.Contains(got, "No route matched") {
		// 404.html is rendered once at build time; any path it printed
		// would be the build-time one, not the URL the visitor asked for.
		t.Errorf("main slot = %q, want no build-time path in the static 404 body", got)
	}
	if got := labRead(t, tctx, asideSel); got != "ASIDE-HELP" {
		t.Errorf("aside = %q, want the 404 page's default ASIDE-HELP", got)
	}
	assertNoToast(t, tctx, "the static miss navigation")
}

// TestP14NonHTML404ToastsStatus: a 404 whose body is NOT HTML cannot be
// applied; the toast must name the status ("(HTTP 404)"), not claim a
// connection problem, and the URL reverts.
func TestP14NonHTML404ToastsStatus(t *testing.T) {
	srv := labServe(t)
	browser := labBrowserCtx(t)
	ctx, cancel := chromedp.NewContext(browser)
	t.Cleanup(cancel)
	tctx, tcancel := context.WithTimeout(ctx, 120*time.Second)
	t.Cleanup(tcancel)

	if err := chromedp.Do(tctx,
		chromedp.Navigate(srv.URL+"/settings"),
		chromedp.WaitVisible(chromedp.CSS(`#lab-SCREEN-SETTINGS`)),
		chromedptest.Send(page.BringToFront, cdp.Empty{}),
		chromedp.Evaluate[chromedp.Void](`window.__gofastr.navigate('/nope-plain')`),
		chromedp.Sleep(500*time.Millisecond),
	); err != nil {
		t.Fatalf("navigate to plain 404: %v", err)
	}
	txt, shown := toastText(t, tctx)
	if !shown {
		t.Fatal("no toast shown for the non-HTML 404 navigation")
	}
	if !strings.Contains(txt, "(HTTP 404)") {
		t.Errorf("toast = %q, want it to name (HTTP 404)", txt)
	}
	if strings.Contains(txt, "check your connection") {
		t.Errorf("toast = %q, must not claim a connection problem for an HTTP status error", txt)
	}
	var url string
	if err := chromedp.Do(tctx, chromedptest.Into(&url, chromedp.Location())); err != nil {
		t.Fatalf("location: %v", err)
	}
	if !strings.HasSuffix(url, "/settings") {
		t.Errorf("URL = %q, want reverted to /settings", url)
	}
}

// TestP14FallbacksLabelled: the aside degraded to its Default and a
// fill's own error fallback each carry a badge naming which fallback is
// showing (attribute text, drawn by CSS).
func TestP14FallbacksLabelled(t *testing.T) {
	srv := labServe(t)
	browser := labBrowserCtx(t)
	ctx, cancel := chromedp.NewContext(browser)
	t.Cleanup(cancel)
	tctx, tcancel := context.WithTimeout(ctx, 120*time.Second)
	t.Cleanup(tcancel)

	if err := chromedp.Do(tctx,
		chromedp.Navigate(srv.URL+"/broken/load"),
		chromedp.WaitVisible(chromedp.CSS(`#lab-SCREEN-BROKEN-LOAD`)),
		chromedp.Sleep(200*time.Millisecond),
	); err != nil {
		t.Fatalf("navigate broken/load: %v", err)
	}
	attr, css := labBadgeAttr(t, tctx)
	if attr == "" {
		t.Fatal("no fallback badge in the aside on /broken/load (the contained failure fell back to the Default)")
	}
	if !strings.Contains(attr, "default content") {
		t.Errorf("badge = %q, want the default-content label", attr)
	}
	if css == "" || css == "none" {
		t.Errorf("badge CSS content = %q, want the label to render", css)
	}

	if err := chromedp.Do(tctx,
		chromedp.Navigate(srv.URL+"/broken/boundary"),
		chromedp.WaitVisible(chromedp.CSS(`#lab-SCREEN-BROKEN-BOUNDARY`)),
		chromedp.Sleep(200*time.Millisecond),
	); err != nil {
		t.Fatalf("navigate broken/boundary: %v", err)
	}
	attr, css = labBadgeAttr(t, tctx)
	if attr == "" {
		t.Fatal("no fallback badge in the aside on /broken/boundary (the ErrorBoundary fallback)")
	}
	if !strings.Contains(attr, "error boundary fallback") {
		t.Errorf("badge = %q, want the error-boundary-fallback label", attr)
	}
	if css == "" || css == "none" {
		t.Errorf("badge CSS content = %q, want the label to render", css)
	}
}

func TestFillErrorContainedToOutlet(t *testing.T) {
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	srv := labServe(t)

	browser := labBrowserCtx(t)
	tab, cancel := chromedp.NewContext(browser)
	t.Cleanup(cancel)
	ctx, tcancel := context.WithTimeout(tab, 120*time.Second)
	t.Cleanup(tcancel)

	for _, tc := range p2Cases {
		t.Run(tc.route, func(t *testing.T) { fillErrorContained(t, ctx, srv.URL, tc.route, tc.screen, tc.aside) })
	}
}

// fillErrorContained navigates from home to a broken route and checks
// that the screen renders, only the aside degrades, and no toast or
// hostile text shows.
func fillErrorContained(t *testing.T, ctx context.Context, base, route, screen, aside string) {
	chromedptest.MustDof(t, ctx, "navigate home",
		chromedptest.Send(page.BringToFront, cdp.Empty{}),
		chromedp.Navigate(base+"/"),
		chromedp.WaitVisible(chromedp.CSS(`#lab-SCREEN-HOME`)),
	)

	if err := chromedp.Do(ctx,
		chromedptest.Send(page.BringToFront, cdp.Empty{}),
		chromedp.Evaluate[chromedp.Void](`if (document.activeViewTransition) document.activeViewTransition.skipTransition(); true`),
		chromedp.Click(chromedp.CSS(`a[data-nav="`+route+`"]`)),
	); err != nil {
		t.Fatalf("click %s: %v", route, err)
	}

	// The navigation applies; the screen renders and the
	// outlet degrades.
	if err := chromedp.Do(ctx,
		chromedp.WaitVisible(chromedp.CSS(`#lab-`+screen)),
		chromedp.Sleep(150*time.Millisecond),
	); err != nil {
		t.Fatalf("screen %s must render: %v", screen, err)
	}
	if got := labRead(t, ctx, asideSel); got != aside {
		t.Errorf("aside = %q, want %q", got, aside)
	}
	var toastVisible bool
	if err := chromedp.Do(ctx, chromedptest.EvalInto(
		`!!document.querySelector('.cui-nav-toast.is-visible')`, &toastVisible)); err != nil {
		t.Fatal(err)
	}
	if toastVisible {
		t.Error("a contained fill failure must not show the failure toast")
	}
	var pageHTML string
	if err := chromedp.Do(ctx, chromedptest.EvalInto(
		`document.documentElement.outerHTML`, &pageHTML)); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"<img src=x", "\u009b", "\u202e", "onerror=alert"} {
		if strings.Contains(pageHTML, bad) {
			t.Errorf("hostile error text echoed into the rendered page (%q)", bad)
		}
	}
}

// p9ToolbarProbe reads the toolbar outlet's loading state: its text, its
// loadstate attribute, and whether a parked copy of the old nodes
// exists (the hidden park div).
func p9ToolbarProbe(t *testing.T, ctx context.Context) (text, state string, parked int) {
	return p9Probe(t, ctx, `[data-cui-outlet="l:shell#toolbar"]`)
}

// p9CrumbsProbe reads the crumbs AREA's loading state: its text, its
// loadstate attribute, and whether a parked copy of the old nodes
// exists (the hidden park div).
func p9CrumbsProbe(t *testing.T, ctx context.Context) (text, state string, parked int) {
	return p9Probe(t, ctx, `[data-cui-area="l:shell~crumbs"]`)
}

// p9Probe reads sel's text, loadstate attribute, and parked-copy count.
func p9Probe(t *testing.T, ctx context.Context, sel string) (text, state string, parked int) {
	t.Helper()
	var out string
	if err := chromedp.Do(ctx, chromedptest.EvalInto(`JSON.stringify({
		t: document.querySelector('`+sel+`').textContent.trim(),
		s: document.querySelector('`+sel+`').getAttribute('data-cui-loadstate') || '',
		p: document.querySelectorAll('body > div[hidden]').length,
	})`, &out)); err != nil {
		t.Fatalf("probe: %v", err)
	}
	var v struct {
		T string `json:"t"`
		S string `json:"s"`
		P int    `json:"p"`
	}
	if err := json.Unmarshal([]byte(out), &v); err != nil {
		t.Fatal(err)
	}
	return v.T, v.S, v.P
}

// p9LoadingReady waits for the loading module. A navigation's After
// timer starts only once the module is in, so a first navigation that
// beats its download shows nothing at the probe on a slow runner. The
// poll runs on an interval: a background tab never runs rAF.
func p9LoadingReady() chromedp.Action[chromedp.Void] {
	return chromedp.Steps(
		chromedp.Evaluate[chromedp.Void](`window.__gofastr.loadModule('loading')`),
		chromedp.Poll[chromedp.Void](`!!window.__gofastr._navHooks.loading`, chromedp.WithPollingInterval(20*time.Millisecond)),
	)
}

// TestP9AreaLoadingShowAndParkE2E: an AREA takes loading content the
// way an outlet does (2026-09-26, "Areas take loading content"): a
// slow navigation that will re-render the crumbs area shows the
// area's configured loading content past After, the old trail is
// parked (not destroyed), the region carries data-cui-loadstate=
// "shown", and the apply replaces it with the destination's fresh
// area fill. A fast navigation that beats After paints nothing.
func TestP9AreaLoadingShowAndParkE2E(t *testing.T) {
	srv := labServe(t)
	browser := labBrowserCtx(t)
	ctx, cancel := chromedp.NewContext(browser)
	t.Cleanup(cancel)
	tctx, tcancel := context.WithTimeout(ctx, 120*time.Second)
	t.Cleanup(tcancel)

	if err := chromedp.Do(tctx,
		chromedp.Navigate(srv.URL+"/inbox"),
		chromedp.WaitVisible(chromedp.CSS(`#lab-SCREEN-INBOX`)),
		p9LoadingReady(),
	); err != nil {
		t.Fatalf("navigate: %v", err)
	}

	// During the slow flight (/slow/700 sleeps 700ms): past the
	// area's After (150ms) the skeleton line shows, the old trail is
	// parked away, the region is marked shown.
	if err := chromedp.Do(tctx,
		chromedptest.Send(page.BringToFront, cdp.Empty{}),
		chromedp.Evaluate[chromedp.Void](`window.__gofastr.navigate('/slow/700')`),
		chromedp.Sleep(400*time.Millisecond),
	); err != nil {
		t.Fatalf("navigate slow: %v", err)
	}
	text, state, parked := p9CrumbsProbe(t, tctx)
	if !strings.Contains(text, "CRUMBS-LOADING") {
		t.Errorf("crumbs during flight = %q, want the area's loading marker", text)
	}
	if strings.Contains(text, "crumbs:/inbox") {
		t.Logf("crumbs during flight = %q (old trail parked)", text)
	}
	if state != "shown" {
		t.Errorf("crumbs data-cui-loadstate during flight = %q, want \"shown\"", state)
	}
	if parked == 0 {
		t.Error("no hidden park div on body during flight; the old trail must be parked in-document")
	}

	// Settle: the fresh area fill replaces the clone, the mark and
	// park are gone.
	if err := chromedp.Do(tctx,
		chromedp.WaitVisible(chromedp.CSS(`#lab-SCREEN-SLOW-700`)),
		chromedp.Sleep(150*time.Millisecond),
	); err != nil {
		t.Fatalf("settle: %v", err)
	}
	text, state, parked = p9CrumbsProbe(t, tctx)
	if !strings.Contains(text, "crumbs:/slow/700") {
		t.Errorf("crumbs after settle = %q, want the destination's fresh trail", text)
	}
	if state != "" {
		t.Errorf("crumbs data-cui-loadstate after settle = %q, want cleared", state)
	}
	if parked != 0 {
		t.Errorf("%d park divs left after settle", parked)
	}
}

// TestP9LoadingShowAndParkE2E: a slow navigation shows the toolbar's
// configured loading content (the Spinner) after After (150ms), the
// old content is parked (not destroyed), the region carries
// data-cui-loadstate="shown" and is NOT dimmed, and the apply replaces
// it with the target fill.
func TestP9LoadingShowAndParkE2E(t *testing.T) {
	srv := labServe(t)
	browser := labBrowserCtx(t)
	ctx, cancel := chromedp.NewContext(browser)
	t.Cleanup(cancel)
	tctx, tcancel := context.WithTimeout(ctx, 120*time.Second)
	t.Cleanup(tcancel)

	if err := chromedp.Do(tctx,
		chromedp.Navigate(srv.URL+"/inbox"),
		chromedp.WaitVisible(chromedp.CSS(`#lab-SCREEN-INBOX`)),
		p9LoadingReady(),
	); err != nil {
		t.Fatalf("navigate: %v", err)
	}

	// During the slow flight (aside sleeps 700ms): the toolbar shows
	// the Spinner clone (fui-spinner markup), the old TOOLBAR-INBOX is
	// parked away, the region is marked shown.
	if err := chromedp.Do(tctx,
		chromedptest.Send(page.BringToFront, cdp.Empty{}),
		chromedp.Evaluate[chromedp.Void](`window.__gofastr.navigate('/slow/700')`),
		chromedp.Sleep(400*time.Millisecond),
	); err != nil {
		t.Fatalf("navigate slow: %v", err)
	}
	text, state, parked := p9ToolbarProbe(t, tctx)
	if !strings.Contains(text, "Loading") {
		t.Errorf("toolbar during flight = %q, want the spinner's Loading label", text)
	}
	if !strings.Contains(text, "TOOLBAR-INBOX") {
		// the old fill must be parked, not shown beside the clone
		t.Logf("toolbar during flight = %q (old fill parked)", text)
	}
	if state != "shown" {
		t.Errorf("toolbar data-cui-loadstate during flight = %q, want \"shown\"", state)
	}
	if parked == 0 {
		t.Error("no hidden park div on body during flight; old nodes must be parked in-document")
	}
	// The region holding loading content is not dimmed (P9-A CSS). It
	// fades in when marked shown (fui-load-in, .18s), so read the
	// opacity once the region's own animations finish: a fixed sleep
	// lands mid-fade on a slow runner (0.997).
	var op string
	if err := chromedp.Do(tctx, chromedptest.EvalInto(
		`(async () => {
			const el = document.querySelector('[data-cui-outlet="l:shell#toolbar"]');
			await Promise.all(el.getAnimations().map(a => a.finished.catch(() => {})));
			return getComputedStyle(el).opacity;
		})()`, &op, chromedp.EvalAwaitPromise)); err != nil {
		t.Fatal(err)
	}
	if op != "1" {
		t.Errorf("toolbar opacity while showing loading content = %q, want 1 (undimmed)", op)
	}

	// Settle: the fill replaces the clone, the mark and park are gone.
	if err := chromedp.Do(tctx,
		chromedp.WaitVisible(chromedp.CSS(`#lab-SCREEN-SLOW-700`)),
		chromedp.Sleep(150*time.Millisecond),
	); err != nil {
		t.Fatalf("settle: %v", err)
	}
	text, state, parked = p9ToolbarProbe(t, tctx)
	if text != "" {
		t.Errorf("toolbar after settle = %q, want empty (slow fills no toolbar)", text)
	}
	if state != "" {
		t.Errorf("toolbar data-cui-loadstate after settle = %q, want cleared", state)
	}
	if parked != 0 {
		t.Errorf("%d park divs left after settle", parked)
	}
	labState(t, tctx, "SCREEN-SLOW-700", "", "ASIDE-SLOW-700", "crumbs:/slow/700")
}

// TestP9LoadingFastPaintsNothingE2E: a response faster than After
// (150ms) must paint ZERO loading frames — the sampler counts frames
// in which any [data-cui-loadstate] region exists.
func TestP9LoadingFastPaintsNothingE2E(t *testing.T) {
	srv := labServe(t)
	browser := labBrowserCtx(t)
	ctx, cancel := chromedp.NewContext(browser)
	t.Cleanup(cancel)
	tctx, tcancel := context.WithTimeout(ctx, 120*time.Second)
	t.Cleanup(tcancel)

	if err := chromedp.Do(tctx,
		chromedp.Navigate(srv.URL+"/inbox"),
		chromedp.WaitVisible(chromedp.CSS(`#lab-SCREEN-INBOX`)),
		p9LoadingReady(),
		chromedp.Evaluate[chromedp.Void](`(() => {
			window.__s = { shown: 0, frames: 0, done: false };
			const tick = () => {
				if (document.querySelector('[data-cui-loadstate]')) window.__s.shown++;
				window.__s.frames++;
				if (!window.__s.done) requestAnimationFrame(tick);
			};
			requestAnimationFrame(tick);
			return true;
		})()`),
	); err != nil {
		t.Fatalf("navigate: %v", err)
	}
	if err := chromedp.Do(tctx,
		chromedptest.Send(page.BringToFront, cdp.Empty{}),
		chromedp.Evaluate[chromedp.Void](`window.__gofastr.navigate('/settings')`),
		chromedp.WaitVisible(chromedp.CSS(`#lab-SCREEN-SETTINGS`)),
		chromedp.Sleep(400*time.Millisecond),
		chromedp.Evaluate[chromedp.Void](`window.__s.done = true`),
	); err != nil {
		t.Fatalf("fast nav: %v", err)
	}
	var out string
	if err := chromedp.Do(tctx, chromedptest.EvalInto(`JSON.stringify(window.__s)`, &out)); err != nil {
		t.Fatal(err)
	}
	var s struct {
		Shown  int `json:"shown"`
		Frames int `json:"frames"`
	}
	if err := json.Unmarshal([]byte(out), &s); err != nil {
		t.Fatal(err)
	}
	if s.Shown != 0 {
		t.Errorf("fast navigation painted %d frames with loading content; After must keep fast responses flicker-free (frames=%d)", s.Shown, s.Frames)
	}
	if s.Frames == 0 {
		t.Fatal("sampler never ran")
	}
}

// TestP9LoadingMinHoldE2E: /slow/300 answers at ~300ms; the toolbar's
// loading content shows after 150ms and must remain shown for Min=300ms.
// Measure its lifetime in the browser so module startup and CDP round
// trips cannot move a wall-clock sample outside the hold interval.
func TestP9LoadingMinHoldE2E(t *testing.T) {
	srv := labServe(t)
	browser := labBrowserCtx(t)
	ctx, cancel := chromedp.NewContext(browser)
	t.Cleanup(cancel)
	tctx, tcancel := context.WithTimeout(ctx, 120*time.Second)
	t.Cleanup(tcancel)

	if err := chromedp.Do(tctx,
		chromedp.Navigate(srv.URL+"/inbox"),
		chromedp.WaitVisible(chromedp.CSS(`#lab-SCREEN-INBOX`)),
		p9LoadingReady(),
	); err != nil {
		t.Fatalf("navigate: %v", err)
	}
	var heldMS float64
	if err := chromedp.Do(tctx,
		chromedptest.Send(page.BringToFront, cdp.Empty{}),
		chromedp.Evaluate[chromedp.Void](`(() => {
			const el = document.querySelector('[data-cui-outlet="l:shell#toolbar"]');
			window.__minHold = { shown: 0, ended: 0, loading: false };
			el.setAttribute = (name, value) => {
				if (value === 'shown') window.__minHold.shown ||= performance.now();
				Element.prototype.setAttribute.call(el, name, value);
			};
			const observer = new MutationObserver(() => {
				const sample = window.__minHold;
				if (el.getAttribute('data-cui-loadstate') === 'shown') {
					sample.loading = el.textContent.includes('Loading');
				} else if (sample.shown && !sample.ended) {
					sample.ended = performance.now();
					observer.disconnect();
				}
			});
			observer.observe(el, { attributes: true, attributeFilter: ['data-cui-loadstate'] });
			window.__gofastr.navigate('/slow/300');
		})()`),
		chromedp.WaitVisible(chromedp.CSS(`#lab-SCREEN-SLOW-300`)),
		chromedp.Poll[chromedp.Void](`window.__minHold.ended > 0`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedptest.EvalInto(`window.__minHold.loading && window.__minHold.ended
			? window.__minHold.ended - window.__minHold.shown : -1`, &heldMS),
	); err != nil {
		t.Fatalf("settle: %v", err)
	}
	if heldMS < 0 {
		t.Fatal("the toolbar spinner never completed its shown state")
	}
	// Allow one millisecond for timer rounding.
	if heldMS < 299 {
		t.Errorf("toolbar spinner remained shown for %.1fms, want its 300ms minimum", heldMS)
	}
	labState(t, tctx, "SCREEN-SLOW-300", "", "ASIDE-SLOW-300", "crumbs:/slow/300")
}

// TestP9LoadingRestoreOnFailureE2E: with the page error policy a
// broken fill fails the response; the parked toolbar (an input the
// user typed into) comes back EXACTLY — same node, same value.
//
// P14 note: a fill failure under the page policy no longer fails the
// FETCH — the 404 arrives as an HTML partial and applies (an error page
// inside the shell). The restore-on-failure contract is still real for
// a failed fetch, so the failure is produced at the network level:
// CDP blocks the /slowfail request, the fetch throws, the toast shows,
// and the parked nodes come back.
func TestP9LoadingRestoreOnFailureE2E(t *testing.T) {
	srv := labServe(t)
	browser := labBrowserCtx(t)
	ctx, cancel := chromedp.NewContext(browser)
	t.Cleanup(cancel)
	tctx, tcancel := context.WithTimeout(ctx, 120*time.Second)
	t.Cleanup(tcancel)

	if err := chromedp.Do(tctx,
		chromedp.Navigate(srv.URL+"/items"),
		chromedp.WaitVisible(chromedp.CSS(`#lab-SCREEN-ITEMS`)),
		p9LoadingReady(),
		chromedp.Sleep(200*time.Millisecond),
	); err != nil {
		t.Fatalf("navigate: %v", err)
	}
	// Type into the toolbar outlet's input; then navigate to a route
	// whose fetch is HELD at the network level and failed late (page
	// policy's 404 no longer fails the fetch — see the comment above),
	chromedp.Listen(tctx, func(ev interface{}) {
		if fs, ok := ev.(*fetch.EventRequestPaused); ok && fs.Request.URL == srv.URL+"/slowfail" {
			go func() {
				time.Sleep(700 * time.Millisecond)
				_ = chromedp.Do(tctx, chromedptest.Send(fetch.FailRequest, fetch.FailRequestParams{RequestID: fs.RequestID, ErrorReason: network.ErrorReasonBlockedByClient}))
			}()
		}
	})
	if err := chromedp.Do(tctx,
		chromedp.WaitVisible(chromedp.CSS(`#lab-tool-input`)),
		chromedp.SendKeys(`#lab-tool-input`, "keepme"),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('lab-tool-input').__labIdentity = true`),
		chromedptest.Send(fetch.Enable, fetch.EnableParams{Patterns: []*fetch.RequestPattern{
			{RequestStage: fetch.RequestStageRequest, URLPattern: "*slowfail*"},
		}}),
		chromedptest.Send(page.BringToFront, cdp.Empty{}),
		chromedp.Evaluate[chromedp.Void](`window.__gofastr.navigate('/slowfail')`),
		chromedp.Sleep(400*time.Millisecond),
	); err != nil {
		t.Fatalf("type + navigate: %v", err)
	}
	// The toolbar fill sleeps 500ms, past the toolbar's After: the
	// loading content must be up and the old nodes parked before the
	// failure, or this test proves nothing about restore.
	if _, state, parked := p9ToolbarProbe(t, tctx); state == "" || parked == 0 {
		t.Fatalf("mid-flight: loadstate=%q parked=%d, want the toolbar's loading content up and its nodes parked", state, parked)
	}
	if err := chromedp.Do(tctx, chromedp.Sleep(600*time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	var val, identity string
	if err := chromedp.Do(tctx,
		chromedptest.EvalInto(`document.getElementById('lab-tool-input').value`, &val),
		// The restored node is the SAME node (its identity stamp from
		// before the navigation survives).
		chromedptest.EvalInto(`(() => {
			const i = document.getElementById('lab-tool-input');
			return i && i.__labIdentity ? 'kept' : (i ? 'new-node' : 'gone');
		})()`, &identity),
	); err != nil {
		t.Fatal(err)
	}
	if identity != "kept" {
		t.Errorf("toolbar input after failed nav is %q, want the same node kept", identity)
	}
	if val != "keepme" {
		t.Errorf("toolbar input value after failed nav = %q, want \"keepme\" (exact node restore)", val)
	}
	if got := labRead(t, tctx, toolbarSel); got != "TOOLBAR-ITEMS" {
		t.Errorf("toolbar after failed nav = %q, want TOOLBAR-ITEMS restored", got)
	}
	if err := chromedp.Do(tctx,
		chromedp.WaitVisible(chromedp.CSS(`.cui-nav-toast.is-visible`)),
	); err != nil {
		t.Fatalf("failure toast must appear: %v", err)
	}
	_, state, parked := p9ToolbarProbe(t, tctx)
	if state != "" || parked != 0 {
		t.Errorf("after restore: loadstate=%q parked=%d, want both cleared", state, parked)
	}
}

// TestP9LoadingSupersededSettlesE2E: a slow navigation superseded by a
// fast one must not leave its loading content anywhere; the winner's
// state lands.
func TestP9LoadingSupersededSettlesE2E(t *testing.T) {
	srv := labServe(t)
	browser := labBrowserCtx(t)
	ctx, cancel := chromedp.NewContext(browser)
	t.Cleanup(cancel)
	tctx, tcancel := context.WithTimeout(ctx, 120*time.Second)
	t.Cleanup(tcancel)

	if err := chromedp.Do(tctx,
		chromedp.Navigate(srv.URL+"/inbox"),
		chromedp.WaitVisible(chromedp.CSS(`#lab-SCREEN-INBOX`)),
		p9LoadingReady(),
	); err != nil {
		t.Fatalf("navigate: %v", err)
	}
	if err := chromedp.Do(tctx,
		chromedptest.Send(page.BringToFront, cdp.Empty{}),
		chromedp.Evaluate[chromedp.Void](`window.__gofastr.navigate('/slow/900')`),
		chromedp.Sleep(300*time.Millisecond), // the slow nav's spinner is up
		chromedp.Evaluate[chromedp.Void](`window.__gofastr.navigate('/settings')`),
		chromedp.WaitVisible(chromedp.CSS(`#lab-SCREEN-SETTINGS`)),
		chromedp.Sleep(200*time.Millisecond),
	); err != nil {
		t.Fatalf("supersede: %v", err)
	}
	var stale int
	if err := chromedp.Do(tctx, chromedptest.EvalInto(
		`document.querySelectorAll('[data-cui-loadstate]').length`, &stale)); err != nil {
		t.Fatal(err)
	}
	if stale != 0 {
		t.Errorf("%d regions still carry data-cui-loadstate after the superseded navigation settled", stale)
	}
	labState(t, tctx, "SCREEN-SETTINGS", "", "ASIDE-HELP", "crumbs:/settings")
}

// TestP9ItemsSkeletonE2E: the list-and-detail case — /items/1 →
// /items/2 swaps the inner primary, whose SkeletonRow shows while the
// detail "loads" (the screen render is instant here, so hold the
// navigation with a slow toolbar… the skeleton asserts on the wire:
// the template rides the /items pages and the runtime resolves it).
// With an instant response the skeleton never shows (After=150ms); pin
// that it does not flash, and that the swap works.
func TestP9ItemsSkeletonE2E(t *testing.T) {
	srv := labServe(t)
	browser := labBrowserCtx(t)
	ctx, cancel := chromedp.NewContext(browser)
	t.Cleanup(cancel)
	tctx, tcancel := context.WithTimeout(ctx, 120*time.Second)
	t.Cleanup(tcancel)

	if err := chromedp.Do(tctx,
		chromedp.Navigate(srv.URL+"/items/1"),
		chromedp.WaitVisible(chromedp.CSS(`#lab-SCREEN-DETAIL-1`)),
		p9LoadingReady(),
		chromedp.Sleep(200*time.Millisecond),
	); err != nil {
		t.Fatalf("navigate: %v", err)
	}
	if err := chromedp.Do(tctx,
		chromedptest.Send(page.BringToFront, cdp.Empty{}),
		chromedp.Click(chromedp.CSS(`a[data-row="2"]`)),
		chromedp.WaitVisible(chromedp.CSS(`#lab-SCREEN-DETAIL-2`)),
		chromedp.Sleep(150*time.Millisecond),
	); err != nil {
		t.Fatalf("row click: %v", err)
	}
	var stale int
	if err := chromedp.Do(tctx, chromedptest.EvalInto(
		`document.querySelectorAll('[data-cui-loadstate]').length`, &stale)); err != nil {
		t.Fatal(err)
	}
	if stale != 0 {
		t.Errorf("%d regions still carry data-cui-loadstate after an instant detail swap", stale)
	}
	// The filter input survived the navigation and still takes input
	// (P8's layer contract still holds with loading templates beside
	// the outlets).
	if err := chromedp.Do(tctx,
		chromedp.SendKeys(`#lab-filter`, "f"),
	); err != nil {
		t.Fatalf("filter input broken after loading-template navigation: %v", err)
	}
}

// TestP9PageLoadingComponentE2E: with LAYOUTLAB_PAGE_LOADING=1 the
// host's component replaces the strip: hidden at rest, visible during
// a slow flight, hidden after; the default strip's ::after is gone.
func TestP9PageLoadingComponentE2E(t *testing.T) {
	t.Setenv("LAYOUTLAB_PAGE_LOADING", "1")
	srv := labServe(t)
	browser := labBrowserCtx(t)
	ctx, cancel := chromedp.NewContext(browser)
	t.Cleanup(cancel)
	tctx, tcancel := context.WithTimeout(ctx, 120*time.Second)
	t.Cleanup(tcancel)

	if err := chromedp.Do(tctx,
		chromedp.Navigate(srv.URL+"/inbox"),
		chromedp.WaitVisible(chromedp.CSS(`#lab-SCREEN-INBOX`)),
		p9LoadingReady(),
	); err != nil {
		t.Fatalf("navigate: %v", err)
	}
	var probe struct {
		Exists bool   `json:"exists"`
		Vis    string `json:"vis"`
		Strip  string `json:"strip"`
	}
	read := func(target interface{}) {
		t.Helper()
		if err := chromedp.Do(tctx, chromedptest.EvalInto(`(() => {
			const el = document.querySelector('[data-fui-page-loading]');
			return {
				exists: !!el,
				vis: el ? getComputedStyle(el).visibility : '',
				strip: getComputedStyle(document.documentElement, '::after').content,
			};
		})()`, target)); err != nil {
			t.Fatal(err)
		}
	}
	read(&probe)
	if !probe.Exists {
		t.Fatal("no [data-fui-page-loading] element on the page")
	}
	if probe.Vis != "hidden" {
		t.Errorf("page-loading visibility at rest = %q, want hidden", probe.Vis)
	}
	if probe.Strip != "none" {
		t.Errorf("default strip ::after content = %q, want none (replaced by the component)", probe.Strip)
	}
	if got := labRead(t, tctx, `[data-fui-page-loading]`); !strings.Contains(got, "PAGE-BAR") {
		t.Errorf("page loading component content = %q, want PAGE-BAR", got)
	}

	if err := chromedp.Do(tctx,
		chromedptest.Send(page.BringToFront, cdp.Empty{}),
		chromedp.Evaluate[chromedp.Void](`window.__gofastr.navigate('/slow/700')`),
		chromedp.Sleep(400*time.Millisecond),
	); err != nil {
		t.Fatalf("navigate slow: %v", err)
	}
	read(&probe)
	if probe.Vis != "visible" {
		t.Errorf("page-loading visibility during flight = %q, want visible", probe.Vis)
	}
	if err := chromedp.Do(tctx,
		chromedp.WaitVisible(chromedp.CSS(`#lab-SCREEN-SLOW-700`)),
		chromedp.Sleep(250*time.Millisecond),
	); err != nil {
		t.Fatalf("settle: %v", err)
	}
	read(&probe)
	if probe.Vis != "hidden" {
		t.Errorf("page-loading visibility after apply = %q, want hidden", probe.Vis)
	}
}

// TestP9LoadingAnimStatesE2E: the loading content's lifecycle is
// shown → exit → gone: the enter fade runs on shown (the region's own
// animation, framework CSS), the apply first sets exit and waits for
// the region's animationend before the content goes in, and the state
// clears with the swap. A MutationObserver records the sequence.
func TestP9LoadingAnimStatesE2E(t *testing.T) {
	srv := labServe(t)
	browser := labBrowserCtx(t)
	ctx, cancel := chromedp.NewContext(browser)
	t.Cleanup(cancel)
	tctx, tcancel := context.WithTimeout(ctx, 120*time.Second)
	t.Cleanup(tcancel)

	var states string
	if err := chromedp.Do(tctx,
		chromedp.Navigate(srv.URL+"/inbox"),
		chromedp.WaitVisible(chromedp.CSS(`#lab-SCREEN-INBOX`)),
		p9LoadingReady(),
		chromedp.Evaluate[chromedp.Void](`(() => {
			window.__states = [];
			const el = document.querySelector('[data-cui-outlet="l:shell#toolbar"]');
			new MutationObserver((muts) => {
				for (const m of muts) window.__states.push(m.target.getAttribute('data-cui-loadstate') || 'gone');
			}).observe(el, { attributes: true, attributeFilter: ['data-cui-loadstate'] });
			return true;
		})()`),
	); err != nil {
		t.Fatalf("navigate: %v", err)
	}
	if err := chromedp.Do(tctx,
		chromedptest.Send(page.BringToFront, cdp.Empty{}),
		chromedp.Evaluate[chromedp.Void](`window.__gofastr.navigate('/slow/700')`),
		chromedp.WaitVisible(chromedp.CSS(`#lab-SCREEN-SLOW-700`)),
		chromedp.Sleep(300*time.Millisecond),
		chromedptest.EvalInto(`JSON.stringify(window.__states)`, &states),
	); err != nil {
		t.Fatalf("nav: %v", err)
	}
	var seq []string
	if err := json.Unmarshal([]byte(states), &seq); err != nil {
		t.Fatal(err)
	}
	if len(seq) < 2 || seq[0] != "shown" || seq[1] != "exit" || seq[len(seq)-1] != "gone" {
		t.Errorf("loadstate sequence = %v, want [shown exit ... gone]", seq)
	}
	_, state, _ := p9ToolbarProbe(t, tctx)
	if state != "" {
		t.Errorf("final loadstate = %q, want cleared", state)
	}
}

// TestP9BManifestLoadingE2E: P9-B — the /slow screen's WithLoading
// declaration rides the route manifest and shows in the swap slot
// (only; the toolbar outlet keeps its own per-outlet behaviour).
func TestP9BManifestLoadingE2E(t *testing.T) {
	srv := labServe(t)
	browser := labBrowserCtx(t)
	ctx, cancel := chromedp.NewContext(browser)
	t.Cleanup(cancel)
	tctx, tcancel := context.WithTimeout(ctx, 120*time.Second)
	t.Cleanup(tcancel)

	if err := chromedp.Do(tctx,
		chromedp.Navigate(srv.URL+"/inbox"),
		chromedp.WaitVisible(chromedp.CSS(`#lab-SCREEN-INBOX`)),
		p9LoadingReady(),
	); err != nil {
		t.Fatalf("navigate: %v", err)
	}
	if err := chromedp.Do(tctx,
		chromedptest.Send(page.BringToFront, cdp.Empty{}),
		chromedp.Evaluate[chromedp.Void](`window.__gofastr.navigate('/slow/700')`),
		chromedp.Sleep(400*time.Millisecond),
	); err != nil {
		t.Fatalf("navigate slow: %v", err)
	}
	var probe struct {
		SlotState string `json:"slotState"`
		SlotHas   bool   `json:"slotHas"`
		SlotOld   bool   `json:"slotOld"`
	}
	if err := chromedp.Do(tctx, chromedptest.EvalInto(`(() => {
		const s = document.querySelector('main[data-cui-layout-slot="l:shell"]');
		return {
			slotState: s.getAttribute('data-cui-loadstate') || '',
			slotHas: !!s.querySelector('.fui-skeleton-card'),
			slotOld: !!s.querySelector('#lab-SCREEN-INBOX'),
		};
	})()`, &probe)); err != nil {
		t.Fatal(err)
	}
	if probe.SlotState != "shown" || !probe.SlotHas {
		t.Errorf("swap slot during flight: state=%q skeleton=%v; want the manifest's SkeletonCard shown", probe.SlotState, probe.SlotHas)
	}
	if probe.SlotOld {
		t.Error("old screen content still in the slot during flight; it must be parked")
	}
	if err := chromedp.Do(tctx,
		chromedp.WaitVisible(chromedp.CSS(`#lab-SCREEN-SLOW-700`)),
		chromedp.Sleep(200*time.Millisecond),
	); err != nil {
		t.Fatalf("settle: %v", err)
	}
	labState(t, tctx, "SCREEN-SLOW-700", "", "ASIDE-SLOW-700", "crumbs:/slow/700")
	var stale int
	if err := chromedp.Do(tctx, chromedptest.EvalInto(
		`document.querySelectorAll('[data-cui-loadstate]').length`, &stale)); err != nil {
		t.Fatal(err)
	}
	if stale != 0 {
		t.Errorf("%d regions still carry data-cui-loadstate after settle", stale)
	}
}

// The JS reducers recompute what crumbsFor and mixFor paint on the
// server; one table runs through both.
func TestReducersMatchTheirFirstPaint(t *testing.T) {
	ctx := labBrowserCtx(t)
	cases := []struct {
		Path string `json:"path"`
		ID   string `json:"id"`
	}{
		{"/", ""}, {"/inbox", ""}, {"/inbox/42", "42"}, {"/items/3?view=list", "3"}, {"/slow3/x", ""}, {"/first/tag-1", ""},
	}
	in, _ := json.Marshal(cases)
	var got []struct{ Crumbs, Mix string }
	expr := labReducersJS + `; JSON.parse(` + "`" + string(in) + "`" + `).map(c => {
		const r = window.__gofastr._reducers, deps = {'route.path': c.path, 'route.params.id': c.id};
		return {Crumbs: r['lab.crumbs'](deps), Mix: r['lab.mix'](deps)};
	})`
	if err := chromedp.Do(ctx, chromedp.Navigate("about:blank"), chromedptest.EvalInto(expr, &got)); err != nil {
		t.Fatal(err)
	}
	for i, c := range cases {
		if want := crumbsFor(c.Path); got[i].Crumbs != want {
			t.Errorf("crumbs %q: reducer %q, first paint %q", c.Path, got[i].Crumbs, want)
		}
		if want := mixFor(c.Path, c.ID); got[i].Mix != want {
			t.Errorf("mix %q: reducer %q, first paint %q", c.Path, got[i].Mix, want)
		}
	}
}

// TestRouteSlicesMatchReducers runs one table of paths and ids through
// crumbsFor and mixFor and through the lab.crumbs and lab.mix reducers
// under Node, and requires the same strings from each.
func TestRouteSlicesMatchReducers(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("running the lab reducers requires Node.js")
	}
	cases := [][2]string{
		{"/", ""}, {"", ""}, {"/items", ""}, {"/items/42", "42"}, {"/a/b/c?x=1", "c"},
		{"//double//slash/", "x"}, {"/Upper/lower", ""}, {"/1st/_x/-y/%C3%A9", "%C3%A9"},
	}
	in, _ := json.Marshal(cases)
	script := "global.window = {};\n" + labReducersJS + "\n" +
		"const R = window.__gofastr._reducers;\n" +
		"const out = JSON.parse(process.argv[1]).map(([p, id]) => {\n" +
		"  const deps = {'route.path': p, 'route.params.id': id};\n" +
		"  return [R['lab.crumbs'](deps), R['lab.mix'](deps)];\n" +
		"});\n" +
		"process.stdout.write(JSON.stringify(out));\n"
	out, err := exec.Command(node, "-e", script, string(in)).Output()
	if err != nil {
		t.Fatalf("node: %v", err)
	}
	var js [][2]string
	if err := json.Unmarshal(out, &js); err != nil || len(js) != len(cases) {
		t.Fatalf("node answered %q: %v", out, err)
	}
	for i, c := range cases {
		if got := crumbsFor(c[0]); got != js[i][0] {
			t.Errorf("crumbs %q: Go %q, reducer %q", c[0], got, js[i][0])
		}
		if got := mixFor(c[0], c[1]); got != js[i][1] {
			t.Errorf("mix %q %q: Go %q, reducer %q", c[0], c[1], got, js[i][1])
		}
	}
}
