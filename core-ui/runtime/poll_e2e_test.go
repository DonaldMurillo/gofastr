package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

// handleRuntimeModules exposes the same split-module route production uses.
// Browser tests that render marker attributes must call it; serving only
// runtime.js would turn a demand-loaded interaction into a false no-op.
func handleRuntimeModules(t *testing.T, mux *http.ServeMux) {
	t.Helper()
	mux.HandleFunc("/__gofastr/runtime/", func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/__gofastr/runtime/"), ".js")
		src, ok := Module(name)
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/javascript")
		w.Write([]byte(src))
	})
}

// startPollServer wires a chromedp-facing test server with the runtime
// bundle at /__gofastr/runtime.js, every embedded split module at
// /__gofastr/runtime/<name>.js (so the module loader path actually
// fires), the page at "/", plus any test-specific endpoints passed in
// extra. Tests need the REAL module-loader script-inject path to run,
// which means modules must be reachable at exactly the loader-built URLs.
func startPollServer(t *testing.T, pageHTML string, extra map[string]http.HandlerFunc) string {
	t.Helper()
	js, err := RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		w.Write([]byte(js))
	})
	handleRuntimeModules(t, mux)
	for path, h := range extra {
		mux.HandleFunc(path, h)
	}
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		// Fallthrough only when no extra handler matched "/".
		if extra != nil {
			if _, ok := extra["/"]; ok {
				http.NotFound(w, r)
				return
			}
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, pageHTML)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL
}

// pollManifest serves the widget manifest for a polling widget: always
// mounted bottom-right with no backdrop or close handlers, its style,
// chrome and state routes under /core-ui/widget/<name>/, polling every
// pollMs.
func pollManifest(name string, pollMs int) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		enc := json.NewEncoder(w)
		enc.SetEscapeHTML(false)
		_ = enc.Encode([]map[string]any{{
			"hidden": false,
			"cfg": map[string]any{
				"name":          name,
				"position":      "bottom-right",
				"backdrop":      false,
				"closeOnEscape": false,
				"closeOnClick":  false,
				"stylePath":     "/core-ui/widget/" + name + "/style.css",
				"chromePath":    "/core-ui/widget/" + name + "/chrome",
				"statePath":     "/core-ui/widget/" + name + "/state",
				"pollMs":        pollMs,
			},
		}})
	}
}

// spaPartial answers a runtime navigation (X-Gofastr-Navigate) with the
// partial-document headers — swap, when non-empty, names the layout
// slot the client swaps — and any other request with the full page.
// fetches, when non-nil, counts the navigations served.
func spaPartial(fetches *atomic.Int32, title, swap, partial, full string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Gofastr-Navigate") == "1" {
			if fetches != nil {
				fetches.Add(1)
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("X-Gofastr-Partial", "true")
			w.Header().Set("X-Gofastr-Title", title)
			if swap != "" {
				w.Header().Set("X-Gofastr-Swap", swap)
			}
			fmt.Fprint(w, partial)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, full)
	}
}

// TestPoll_SwapsRegion proves the load-bearing behavior: a
// data-cui-poll element fetches data-cui-poll-src on the (clamped)
// cadence and the response HTML replaces the element's innerHTML.
// The clamp forces a ~5s minimum wait; the test tolerates that rather
// than weaken the production rule.
func TestPoll_SwapsRegion(t *testing.T) {
	chromedptest.Parallel(t)
	var mu sync.Mutex
	hits := 0
	page := `<!doctype html><html><head></head><body>
<div id="region" data-cui-poll="5s" data-cui-poll-src="/fresh">stale</div>
<script src="/__gofastr/runtime.js"></script></body></html>`
	base := startPollServer(t, page, map[string]http.HandlerFunc{
		"/fresh": func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			hits++
			n := hits
			mu.Unlock()
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprintf(w, `<span id="hit-%d">fresh-%d</span>`, n, n)
		},
	})

	ctx := chromedptest.Context(t, chromedptest.Reusable())
	var content string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/"),
		// First poll tick lands at ~4.5s earliest (5s clamp − 10% jitter).
		chromedp.Poll[chromedp.Void](`/fresh-/.test(document.getElementById('region').textContent)`,
			chromedp.WithPollingInterval(200*time.Millisecond)),
		chromedptest.Into(&content, chromedp.Text(chromedp.CSS(`#region`))),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	mu.Lock()
	got := hits
	mu.Unlock()
	if got < 1 {
		t.Errorf("poll src not fetched; hits=%d", got)
	}
	if !strings.Contains(content, "fresh-") {
		t.Errorf("region innerHTML not swapped; got %q", content)
	}
}

// TestPoll_ClampsIntervalToFiveSeconds locks the clamp + parser via the
// module's exposed _pollClampedMs test hook. Fast (no browser wait for
// the actual 5s timer) but exercises the real parse + clamp code paths.
func TestPoll_ClampsIntervalToFiveSeconds(t *testing.T) {
	chromedptest.Parallel(t)
	page := `<!doctype html><html><head></head><body>
<script src="/__gofastr/runtime.js"></script></body></html>`
	base := startPollServer(t, page, nil)
	ctx := chromedptest.Context(t, chromedptest.Reusable())

	var underFloor, atFloor, aboveFloor, raised float64
	var bad string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/"),
		chromedp.Poll[chromedp.Void](`window.__gofastr && window.__gofastr.loadModule`,
			chromedp.WithPollingInterval(100*time.Millisecond)),
		// Explicitly load the poll module, no [data-cui-poll] marker
		// on this page means the scanner wouldn't trigger it. Same
		// loadModule path _scanForModules takes internally.
		chromedp.Evaluate[chromedp.Void](`window.__gofastr.loadModule('poll')`),
		chromedp.Poll[chromedp.Void](`window.__gofastr._pollClampedMs`,
			chromedp.WithPollingInterval(100*time.Millisecond)),
		chromedptest.EvalInto(`window.__gofastr._pollClampedMs("1s")`, &underFloor),
		chromedptest.EvalInto(`window.__gofastr._pollClampedMs("5s")`, &atFloor),
		chromedptest.EvalInto(`window.__gofastr._pollClampedMs("30s")`, &aboveFloor),
		chromedptest.EvalInto(`window.__gofastr._pollClampedMs("500ms")`, &raised),
		// NaN serializes as JSON null, which chromedp can't decode
		// into a float64, wrap in String() so we capture "NaN".
		chromedptest.EvalInto(`String(window.__gofastr._pollClampedMs("garbage"))`, &bad),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if underFloor != 5000 {
		t.Errorf(`clamp("1s") = %v, want 5000`, underFloor)
	}
	if atFloor != 5000 {
		t.Errorf(`clamp("5s") = %v, want 5000 (at floor)`, atFloor)
	}
	if aboveFloor != 30000 {
		t.Errorf(`clamp("30s") = %v, want 30000 (above floor, unchanged)`, aboveFloor)
	}
	if raised != 5000 {
		t.Errorf(`clamp("500ms") = %v, want 5000 (raised to floor)`, raised)
	}
	if bad != "NaN" {
		t.Errorf(`clamp("garbage") = %q, want "NaN"`, bad)
	}
	for _, tt := range []struct {
		raw  string
		want string
	}{
		{".5m", "30000"},
		{"1.m", "60000"},
		{"0.5m", "30000"},
		{"1h30m", "5400000"},
		{"1.h.5m", "3630000"},
		{"1ns1us1µs1ms1s1m1h", "3661001.002001"},
		{".5s", "5000"},
		{"+5s", "5000"},
		{"+.5s", "5000"},
		{"+1m30s", "90000"},
		{"5\u00b5s", "5000"},
		{"5\u03bcs", "5000"},
		{"50000000\u03bcs", "50000"},
		{"-5s", "NaN"},
		{"++5s", "NaN"},
		{"5s+1s", "NaN"},
		{"+", "NaN"},
		{"+-5s", "NaN"},
		{"", "NaN"},
		{"0s", "NaN"},
		{"-1m", "NaN"},
		{".m", "NaN"},
		{"1..5m", "NaN"},
		{"1m.5", "NaN"},
		{"1m .5s", "NaN"},
		{".5mx", "NaN"},
	} {
		t.Run(tt.raw, func(t *testing.T) {
			raw, _ := json.Marshal(tt.raw)
			var got string
			if err := chromedp.Do(ctx, chromedptest.EvalInto(`String(window.__gofastr._pollClampedMs(`+string(raw)+`))`, &got)); err != nil {
				t.Fatal(err)
			}
			if got != tt.want {
				t.Errorf("clamp(%q) = %s, want %s", tt.raw, got, tt.want)
			}
		})
	}
}

// TestPoll_TeardownOnRemoval proves timers don't leak: after the polled
// element leaves the DOM, the source endpoint stops getting hit. Uses
// the 5s clamp floor so the assertion window is one tick.
func TestPoll_TeardownOnRemoval(t *testing.T) {
	chromedptest.Parallel(t)
	var mu sync.Mutex
	hits := 0
	page := `<!doctype html><html><head></head><body>
<div id="host"><div id="region" data-cui-poll="5s" data-cui-poll-src="/fresh">stale</div></div>
<script src="/__gofastr/runtime.js"></script></body></html>`
	base := startPollServer(t, page, map[string]http.HandlerFunc{
		"/fresh": func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			hits++
			n := hits
			mu.Unlock()
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprintf(w, `<span id="hit">fresh-%d</span>`, n)
		},
	})

	ctx := chromedptest.Context(t, chromedptest.Reusable())
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/"),
		// Wait for first tick (clamp ~5s), proves the poll armed.
		chromedp.Poll[chromedp.Void](`/fresh-/.test(document.getElementById('region').textContent)`,
			chromedp.WithPollingInterval(200*time.Millisecond)),
		// Remove the polled element. The next tick must self-teardown
		// via the isConnected check, no further /fresh hit.
		chromedp.Evaluate[chromedp.Void](`document.getElementById('host').innerHTML = ''`),
		// Sleep one full clamped interval. If the timer leaked,
		// /fresh would be hit again in this window.
		chromedp.Sleep(6*time.Second),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	mu.Lock()
	finalHits := hits
	mu.Unlock()
	// Allow exactly 1 hit (the initial tick before removal). Any more
	// means the timer survived the element leaving the DOM.
	if finalHits > 1 {
		t.Errorf("poll src hit after element removal: hits=%d (want ≤1) — timer leaked", finalHits)
	}
}

// TestWidgetPoll_OverwritesSignalsAndStopsOnDismiss drives the widget
// polling path end-to-end: a widget catalog entry with pollMs + a
// state endpoint whose value increments on each GET. mountWidget polls
// statePath, OVERWRITES the signal with the fresh value (unlike mount
// hydration, which skips already-set signals), and STOPS polling once
// dismiss() runs pollStop().
func TestWidgetPoll_OverwritesSignalsAndStopsOnDismiss(t *testing.T) {
	chromedptest.Parallel(t)
	var mu sync.Mutex
	stateHits := 0
	// 1s pollMs, the widget poll path doesn't apply the 5s clamp
	// (only data-cui-poll does), so the test observes multiple ticks
	// well within the chromedp timeout.
	const pollMs = 1000

	page := `<!doctype html><html><head></head><body>
<div class="cui-widget cui-pos-bottom-right" data-cui-widget="poller" role="status"><span data-cui-signal="count">0</span></div>
<script src="/__gofastr/runtime.js"></script>
</body></html>`
	widgetsJS, _ := Module("widgets")
	base := startPollServer(t, page, map[string]http.HandlerFunc{
		"/__gofastr/widgets": pollManifest("poller", pollMs),
		"/core-ui/widget/poller/state": func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			stateHits++
			n := stateHits
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"count":%d}`, n)
		},
		"/core-ui/widget/poller/chrome": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprint(w, `<div class="cui-widget cui-pos-bottom-right" data-cui-widget="poller" role="status"><span data-cui-signal="count">0</span></div>`)
		},
		"/core-ui/widget/poller/style.css": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/css")
		},
		// Override the default /__gofastr/runtime/widgets.js handler so
		// the page gets the REAL widgets module bytes (startPollServer
		// serves all modules generically; this just confirms it's the
		// same path the loader requests).
		"/__gofastr/runtime/widgets.js": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/javascript")
			w.Write([]byte(widgetsJS))
		},
	})

	ctx := chromedptest.Context(t, chromedptest.Reusable())

	// Phase 1: let the widget mount + poll for 3 seconds (3 poll ticks
	// at 1s cadence, plus the mount-hydration fetch). Then read the
	// signal value + hit count. We use Sleep + Evaluate instead of
	// chromedp.Poll because Poll's internal default timeout races
	// with the 1s poll cadence, a Sleep is deterministic.
	var snapshot string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/"),
		// Confirm the widgets module actually loaded + mounted.
		chromedp.Poll[chromedp.Void](`window.__gofastr?._widgets?.["poller"]`,
			chromedp.WithPollingInterval(100*time.Millisecond)),
		chromedp.Sleep(3*time.Second),
		chromedptest.EvalInto(`JSON.stringify({
			val: document.querySelector('[data-cui-signal="count"]')?.textContent,
			sig: window.__gofastr?._signals?.["count"]?.value,
			hasPollStop: typeof window.__gofastr?._widgets?.["poller"]?.pollStop === 'function',
		})`, &snapshot),
	); err != nil {
		t.Fatalf("chromedp phase 1: %v", err)
	}
	mu.Lock()
	hitsBeforeDismiss := stateHits
	mu.Unlock()

	// Phase 2: dismiss + wait for leaked ticks.
	var postDismiss string
	if err := chromedp.Do(ctx,
		chromedp.Evaluate[chromedp.Void](`window.__gofastr.closeWidget('poller')`),
		chromedp.Sleep(2500*time.Millisecond),
		chromedptest.EvalInto(`JSON.stringify({
			widgetGone: window.__gofastr?._widgets?.["poller"] === undefined,
		})`, &postDismiss),
	); err != nil {
		t.Fatalf("chromedp phase 2: %v", err)
	}
	mu.Lock()
	hitsAfterDismiss := stateHits
	mu.Unlock()

	// Assert: polling overwrote the signal (count advanced past 0).
	// The exact value depends on timing + jitter, but ≥2 after 3s
	// (1s cadence) proves the poll fired AND overwrote (mount
	// hydration alone would have left it at 1).
	t.Logf("snapshot=%s hitsBefore=%d hitsAfter=%d postDismiss=%s", snapshot, hitsBeforeDismiss, hitsAfterDismiss, postDismiss)

	var state struct {
		Val         string `json:"val"`
		Sig         int    `json:"sig"`
		HasPollStop bool   `json:"hasPollStop"`
	}
	if err := json.Unmarshal([]byte(snapshot), &state); err != nil {
		t.Fatalf("unmarshal snapshot: %v", err)
	}
	if !state.HasPollStop {
		t.Errorf("pollStop not set on widget entry — polling block did not arm")
	}
	if state.Sig < 2 {
		t.Errorf("count signal = %d after 3s, want ≥2 (poll did not overwrite beyond hydration)", state.Sig)
	}
	// After dismiss + 2.5s (enough for ≥2 ticks at 1s cadence if the
	// timer leaked), hits should not have grown significantly.
	delta := hitsAfterDismiss - hitsBeforeDismiss
	if delta > 2 {
		t.Errorf("state endpoint hit %d times after dismiss (want ≤2) — pollStop did not clear timer", delta)
	}
}

// TestWidgetPollNow_RefreshesAfterRPC pins the mutation→authoritative-
// refresh contract added in #112: after a successful data-cui-rpc, the
// widget re-fetches /state immediately (dispatchRPC → entry.pollNow)
// instead of waiting out the cadence. The 60s pollMs makes the test
// deterministic, no scheduled tick can fire within the test window, so
// a second /state hit after the click can ONLY be pollNow. Deleting the
// pollNow call (or breaking its wiring through the demand-loaded poll
// module) fails this test; the kiln integration suite's 5s windows are
// deliberately cadence-tolerant and cannot catch that regression.
func TestWidgetPollNow_RefreshesAfterRPC(t *testing.T) {
	chromedptest.Parallel(t)
	var mu sync.Mutex
	stateHits := 0

	page := `<!doctype html><html><head></head><body>
<script src="/__gofastr/runtime.js"></script>
</body></html>`
	base := startPollServer(t, page, map[string]http.HandlerFunc{
		"/__gofastr/widgets": pollManifest("bumper", 60000),
		"/core-ui/widget/bumper/state": func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			stateHits++
			n := stateHits
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"count":%d}`, n)
		},
		"/core-ui/widget/bumper/chrome": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprint(w, `<div class="cui-widget cui-pos-bottom-right" data-cui-widget="bumper" role="status"><span data-cui-signal="count">0</span><button data-cui-rpc="/rpc/bump">Bump</button></div>`)
		},
		"/core-ui/widget/bumper/style.css": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/css")
		},
		"/rpc/bump": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"ok":true}`)
		},
	})

	ctx := chromedptest.Context(t, chromedptest.Reusable())
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/"),
		// Widget mounted AND the demand-loaded poll module has armed
		// pollNow on its entry (loadModule('poll') is async).
		chromedp.Poll[chromedp.Void](`typeof window.__gofastr?._widgets?.["bumper"]?.pollNow === 'function'`,
			chromedp.WithPollingInterval(100*time.Millisecond)),
	); err != nil {
		t.Fatalf("mount: %v", err)
	}
	mu.Lock()
	hitsBefore := stateHits // mount hydration
	mu.Unlock()

	var sig int
	if err := chromedp.Do(ctx,
		chromedp.Click(chromedp.CSS(`[data-cui-rpc="/rpc/bump"]`)),
		chromedp.Sleep(1200*time.Millisecond),
		chromedptest.EvalInto(`Number(window.__gofastr?._signals?.["count"]?.value ?? 0)`, &sig),
	); err != nil {
		t.Fatalf("rpc click: %v", err)
	}
	mu.Lock()
	hitsAfter := stateHits
	mu.Unlock()

	if hitsAfter <= hitsBefore {
		t.Errorf("no /state re-fetch after RPC (hits %d → %d) — pollNow path broken", hitsBefore, hitsAfter)
	}
	if sig < hitsAfter {
		t.Errorf("count signal = %d, want %d — pollNow response not applied to signals", sig, hitsAfter)
	}
}

// TestWidgetPollLargeIntervalNoOverflow pins the round-2 fix for the
// `| 0` 32-bit overflow: a legitimate long interval (Poll(30 days) →
// pollMs ~2.59e9) must NOT wrap negative and collapse to the 100ms
// floor, which would turn a monthly poll into a ~10 req/s hammer.
// With Math.trunc the first re-fetch is scheduled ~a month out, so no
// /state hit lands within the test window beyond the mount hydration.
func TestWidgetPollLargeIntervalNoOverflow(t *testing.T) {
	chromedptest.Parallel(t)
	var mu sync.Mutex
	stateHits := 0
	const bigMs = 30 * 24 * 60 * 60 * 1000 // 30 days; > math.MaxInt32

	page := `<!doctype html><html><head></head><body><script src="/__gofastr/runtime.js"></script></body></html>`
	base := startPollServer(t, page, map[string]http.HandlerFunc{
		"/__gofastr/widgets": pollManifest("slow", bigMs),
		"/core-ui/widget/slow/state": func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			stateHits++
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"count":1}`)
		},
		"/core-ui/widget/slow/chrome": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprint(w, `<div class="cui-widget cui-pos-bottom-right" data-cui-widget="slow" role="status"><span data-cui-signal="count">0</span></div>`)
		},
		"/core-ui/widget/slow/style.css": func(w http.ResponseWriter, r *http.Request) { w.Header().Set("Content-Type", "text/css") },
	})

	ctx := chromedptest.Context(t, chromedptest.Reusable())
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/"),
		chromedp.Poll[chromedp.Void](`typeof window.__gofastr?._widgets?.["slow"]?.pollStop === 'function'`,
			chromedp.WithPollingInterval(100*time.Millisecond)),
		chromedp.Sleep(2500*time.Millisecond), // ~1250 ticks if it collapsed to 100ms
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	mu.Lock()
	hits := stateHits
	mu.Unlock()
	// Mount hydration fetches /state once; the scheduled poll is a month
	// out. If `| 0` overflowed to a 100ms cadence, we'd see dozens.
	if hits > 2 {
		t.Errorf("/state hit %d times in 2.5s for a 30-day interval — large pollMs collapsed to the 100ms floor (overflow)", hits)
	}
}

// TestPoll_StopsOnTerminalHeader pins issue #192 on the page-level path:
// a poll-src handler ends the poll by setting X-Gofastr-Poll-Stop on its
// response. The terminal body is applied (innerHTML swap) and the timer
// is torn down, the region reaches terminal state and /fresh is never
// hit again. Without honoring the header the poll runs forever (#192).
func TestPoll_StopsOnTerminalHeader(t *testing.T) {
	chromedptest.Parallel(t)
	var mu sync.Mutex
	hits := 0
	page := `<!doctype html><html><head></head><body>
<div id="region" data-cui-poll="5s" data-cui-poll-src="/fresh">stale</div>
<script src="/__gofastr/runtime.js"></script></body></html>`
	base := startPollServer(t, page, map[string]http.HandlerFunc{
		"/fresh": func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			hits++
			n := hits
			mu.Unlock()
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			// The 2nd tick is terminal: emit the stop header AND the
			// final body. The runtime must apply the body and clear
			// the timer so no 3rd tick fires.
			if n >= 2 {
				w.Header().Set("X-Gofastr-Poll-Stop", "1")
				fmt.Fprintf(w, `<span id="done">completed-%d</span>`, n)
				return
			}
			fmt.Fprintf(w, `<span id="hit">fresh-%d</span>`, n)
		},
	})

	ctx := chromedptest.Context(t, chromedptest.Reusable())
	var finalText string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/"),
		// Wait for the terminal body to land (tick 2, ~10s at the 5s
		// clamp), proves the poll armed, ticked at least once, and
		// applied the terminal response body.
		chromedp.Poll[chromedp.Void](`/completed-/.test(document.getElementById('region').textContent)`,
			chromedp.WithPollingInterval(200*time.Millisecond)),
		// Sleep one full clamped interval. A leaked timer would fire
		// /fresh a 3rd time in this window.
		chromedp.Sleep(6*time.Second),
		chromedptest.EvalInto(`document.getElementById('region').textContent`, &finalText),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	mu.Lock()
	finalHits := hits
	mu.Unlock()

	if !strings.Contains(finalText, "completed") {
		t.Errorf("terminal body not applied: region=%q", finalText)
	}
	// Exactly 2 hits: tick 1 (non-terminal) + tick 2 (terminal). A 3rd
	// means the timer survived the stop header.
	if finalHits != 2 {
		t.Errorf("/fresh hits = %d, want 2 — poll did not stop on terminal header", finalHits)
	}
}

// TestWidgetPoll_StopsOnTerminalHeader pins issue #192 on the widget
// path: a Builder.Poll widget whose /state response carries
// X-Gofastr-Poll-Stop applies the final signal values, then stops, no
// further /state fetches. The stop header is the only thing that ends
// the cadence; without it the widget polls forever after terminal state.
func TestWidgetPoll_StopsOnTerminalHeader(t *testing.T) {
	chromedptest.Parallel(t)
	var mu sync.Mutex
	stateHits := 0
	// 1s pollMs, the widget poll path doesn't apply the 5s clamp, so
	// the test observes multiple ticks within the chromedp timeout.
	const pollMs = 1000
	const terminalAt = 3

	page := `<!doctype html><html><head></head><body>
<div class="cui-widget cui-pos-bottom-right" data-cui-widget="jobpoll" role="status"><span data-cui-signal="status">0</span></div>
<script src="/__gofastr/runtime.js"></script>
</body></html>`
	widgetsJS, _ := Module("widgets")
	base := startPollServer(t, page, map[string]http.HandlerFunc{
		"/__gofastr/widgets": pollManifest("jobpoll", pollMs),
		"/core-ui/widget/jobpoll/state": func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			stateHits++
			n := stateHits
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			// Once terminal, the server signals stop on this response.
			if n >= terminalAt {
				w.Header().Set("X-Gofastr-Poll-Stop", "1")
				fmt.Fprint(w, `{"status":"completed"}`)
				return
			}
			fmt.Fprintf(w, `{"status":"running-%d"}`, n)
		},
		"/core-ui/widget/jobpoll/chrome": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprint(w, `<div class="cui-widget cui-pos-bottom-right" data-cui-widget="jobpoll" role="status"><span data-cui-signal="status">0</span></div>`)
		},
		"/core-ui/widget/jobpoll/style.css": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/css")
		},
		"/__gofastr/runtime/widgets.js": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/javascript")
			w.Write([]byte(widgetsJS))
		},
	})

	ctx := chromedptest.Context(t, chromedptest.Reusable())

	// Phase 1: wait for the terminal signal to land, proves ≥2 poll
	// ticks fired after mount hydration and the terminal body applied.
	var snapshot string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/"),
		chromedp.Poll[chromedp.Void](`window.__gofastr?._widgets?.["jobpoll"]`,
			chromedp.WithPollingInterval(100*time.Millisecond)),
		chromedp.Poll[chromedp.Void](`document.querySelector('[data-cui-signal="status"]')?.textContent === 'completed'`,
			chromedp.WithPollingInterval(100*time.Millisecond)),
		chromedptest.EvalInto(`JSON.stringify({
			val: document.querySelector('[data-cui-signal="status"]')?.textContent,
			hasPollStop: typeof window.__gofastr?._widgets?.["jobpoll"]?.pollStop === 'function',
		})`, &snapshot),
	); err != nil {
		t.Fatalf("chromedp phase 1: %v", err)
	}
	mu.Lock()
	hitsAtTerminal := stateHits
	mu.Unlock()

	// Phase 2: sleep well past 3 cadences, a leaked timer would have
	// fired /state several more times in this window.
	if err := chromedp.Do(ctx,
		chromedp.Sleep(3500*time.Millisecond),
	); err != nil {
		t.Fatalf("chromedp phase 2: %v", err)
	}
	mu.Lock()
	hitsAfter := stateHits
	mu.Unlock()

	t.Logf("snapshot=%s hitsAtTerminal=%d hitsAfter=%d", snapshot, hitsAtTerminal, hitsAfter)

	var state struct {
		Val         string `json:"val"`
		HasPollStop bool   `json:"hasPollStop"`
	}
	if err := json.Unmarshal([]byte(snapshot), &state); err != nil {
		t.Fatalf("unmarshal snapshot: %v", err)
	}
	if state.Val != "completed" {
		t.Errorf("status signal = %q, want \"completed\" (terminal body not applied)", state.Val)
	}
	if !state.HasPollStop {
		t.Errorf("pollStop missing on widget entry — poll loop did not arm")
	}
	// After the terminal tick, /state must not be hit again. The stop
	// is authoritative; growth means the timer survived the header.
	if hitsAfter > hitsAtTerminal {
		t.Errorf("/state hits grew %d → %d after terminal — poll did not stop on header", hitsAtTerminal, hitsAfter)
	}
}

// waitHits blocks until the poll source has been fetched at least n
// times.
func waitHits(t *testing.T, hits *atomic.Int64, n int64) {
	t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	for hits.Load() < n {
		if time.Now().After(deadline) {
			t.Fatalf("poll source fetched %d times, want %d", hits.Load(), n)
		}
		time.Sleep(100 * time.Millisecond)
	}
	// The fetch is counted before the browser has applied its body.
	time.Sleep(500 * time.Millisecond)
}

// TestPoll_LeavesAnUnchangedRegionAlone: a response identical to the
// last one applied must not replace the region's nodes. Replacing them
// drops focus, selection and scroll position for no change on screen.
func TestPoll_LeavesAnUnchangedRegionAlone(t *testing.T) {
	chromedptest.Parallel(t)
	var hits atomic.Int64
	page := `<!doctype html><html><head></head><body>
<div id="region" data-cui-poll="5s" data-cui-poll-src="/fresh">stale</div>
<script src="/__gofastr/runtime.js"></script></body></html>`
	base := startPollServer(t, page, map[string]http.HandlerFunc{
		"/fresh": func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprint(w, `<button id="b">same</button>`)
		},
	})

	ctx := chromedptest.Context(t, chromedptest.Reusable())
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/"),
		chromedp.Poll[chromedp.Void](`!!document.getElementById('b')`,
			chromedp.WithPollingInterval(200*time.Millisecond)),
		// A property, not an attribute: the node is the same one only if
		// the property is still there, and the markup is untouched.
		chromedp.Evaluate[chromedp.Void](`document.getElementById('b').__mark = 'kept'; true`),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	waitHits(t, &hits, 3)
	var mark string
	if err := chromedp.Do(ctx,
		chromedptest.EvalInto(`document.getElementById('b').__mark || ''`, &mark),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if mark != "kept" {
		t.Errorf("an identical response replaced the region's nodes (mark=%q)", mark)
	}
}

// TestPoll_WaitsWhileFocusIsInside: a region with keyboard focus inside
// it is not replaced under the person using it. The swap lands on a
// tick after focus leaves, and a terminal response applies regardless,
// since its body is the last one the region will get.
func TestPoll_WaitsWhileFocusIsInside(t *testing.T) {
	chromedptest.Parallel(t)
	var hits atomic.Int64
	var terminal atomic.Bool
	page := `<!doctype html><html><head></head><body>
<button id="outside">outside</button>
<div id="region" data-cui-poll="5s" data-cui-poll-src="/fresh">stale</div>
<script src="/__gofastr/runtime.js"></script></body></html>`
	base := startPollServer(t, page, map[string]http.HandlerFunc{
		"/fresh": func(w http.ResponseWriter, r *http.Request) {
			n := hits.Add(1)
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			if terminal.Load() {
				w.Header().Set("X-Gofastr-Poll-Stop", "1")
				fmt.Fprint(w, `<button id="b">done</button>`)
				return
			}
			fmt.Fprintf(w, `<button id="b">v%d</button>`, n)
		},
	})

	ctx := chromedptest.Context(t, chromedptest.Reusable())
	var first string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/"),
		chromedp.Poll[chromedp.Void](`!!document.getElementById('b')`,
			chromedp.WithPollingInterval(200*time.Millisecond)),
		// Tab, as a keyboard user arrives: focus set by a script or left
		// by a mouse click is not someone working in the region.
		chromedp.KeyEvent("\t"),
		chromedp.KeyEvent("\t"),
		chromedptest.EvalInto(`document.getElementById('b').textContent`, &first),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if on := tabStop(t, ctx); on != "b" {
		t.Fatalf("Tab did not reach the button in the region (focus on %q)", on)
	}
	var ticksBefore, ticksAfter int
	if err := chromedp.Do(ctx, chromedptest.EvalInto(`window.__gofastr.pollStatus.ticks`, &ticksBefore)); err != nil {
		t.Fatal(err)
	}
	seen := hits.Load()
	waitHits(t, &hits, seen+2)
	var held, active string
	if err := chromedp.Do(ctx,
		// A held tick is still a tick: the poll is alive, and whatever
		// reads its liveness must not see it as dead.
		chromedptest.EvalInto(`window.__gofastr.pollStatus.ticks`, &ticksAfter),
		chromedptest.EvalInto(`document.getElementById('b').textContent`, &held),
		chromedptest.EvalInto(`document.activeElement ? document.activeElement.id : ''`, &active),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if ticksAfter < ticksBefore+2 {
		t.Errorf("pollStatus.ticks went from %d to %d over two held ticks", ticksBefore, ticksAfter)
	}
	if held != first || active != "b" {
		t.Errorf("region replaced under focus: text %q (was %q), focus on %q", held, first, active)
	}

	// Focus leaves: the next tick applies what was held back.
	var after string
	if err := chromedp.Do(ctx,
		chromedp.Evaluate[chromedp.Void](`document.getElementById('outside').focus(); true`),
		chromedp.Poll[chromedp.Void](fmt.Sprintf(`document.getElementById('b').textContent !== %q`, first),
			chromedp.WithPollingInterval(200*time.Millisecond)),
		chromedptest.EvalInto(`document.getElementById('b').textContent`, &after),
		chromedp.KeyEvent("\t"),
	); err != nil {
		t.Fatalf("chromedp after blur: %v", err)
	}
	if on := tabStop(t, ctx); on != "b" {
		t.Fatalf("Tab did not return to the button (focus on %q)", on)
	}
	if after == first {
		t.Errorf("region never caught up after focus left")
	}

	// Focus is inside again; the terminal body still lands.
	terminal.Store(true)
	if err := chromedp.Do(ctx,
		chromedp.Poll[chromedp.Void](`document.getElementById('b').textContent === 'done'`,
			chromedp.WithPollingInterval(200*time.Millisecond),
			chromedp.WithPollingTimeout(30*time.Second)),
	); err != nil {
		t.Fatalf("terminal body did not apply while focus was inside: %v", err)
	}
}

// tabStop names the focused element and requires it to be keyboard
// focus, the kind the poll holds for.
func tabStop(t *testing.T, ctx context.Context) string {
	t.Helper()
	var id string
	if err := chromedp.Do(ctx, chromedptest.EvalInto(`(function(){var a=document.activeElement; return a && a.matches(':focus-visible') ? a.id : 'not keyboard focus: '+(a ? a.id : '');})()`, &id)); err != nil {
		t.Fatal(err)
	}
	return id
}

// A mouse click leaves focus on the button it clicked. That is not
// someone working in the region: it keeps updating, and focus is put
// back on the same button in the new markup.
func TestPoll_AMouseClickDoesNotFreezeTheRegion(t *testing.T) {
	chromedptest.Parallel(t)
	var hits atomic.Int64
	page := `<!doctype html><html><head></head><body>
<div id="region" data-cui-poll="5s" data-cui-poll-src="/fresh">stale</div>
<script src="/__gofastr/runtime.js"></script></body></html>`
	base := startPollServer(t, page, map[string]http.HandlerFunc{
		"/fresh": func(w http.ResponseWriter, r *http.Request) {
			n := hits.Add(1)
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprintf(w, `<button id="b">v%d</button> <a href="/x">row %d</a>`, n, n)
		},
	})
	ctx := chromedptest.Context(t, chromedptest.Reusable())
	var first string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/"),
		chromedp.Poll[chromedp.Void](`!!document.getElementById('b')`, chromedp.WithPollingInterval(200*time.Millisecond)),
		chromedp.Click(chromedp.CSS(`#b`)),
		chromedptest.EvalInto(`document.getElementById('b').textContent`, &first),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	seen := hits.Load()
	waitHits(t, &hits, seen+2)
	var now, active string
	var ticks int
	if err := chromedp.Do(ctx,
		chromedptest.EvalInto(`document.getElementById('b').textContent`, &now),
		chromedptest.EvalInto(`document.activeElement ? document.activeElement.id : ''`, &active),
		chromedptest.EvalInto(`window.__gofastr.pollStatus.ticks`, &ticks),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if now == first {
		t.Errorf("a click on a button froze the region at %q", now)
	}
	if active != "b" {
		t.Errorf("focus went to %q after the swap, want back on the button with the same id", active)
	}
	if ticks < 3 {
		t.Errorf("pollStatus.ticks = %d after three fetches", ticks)
	}
}

// A region something else redrew is written again even when the server
// answers what it answered before: "the same response" is only "nothing
// changed" while the region still holds what that response left there.
func TestPoll_ResyncsARegionSomethingElseChanged(t *testing.T) {
	chromedptest.Parallel(t)
	var hits atomic.Int64
	page := `<!doctype html><html><head></head><body>
<div id="region" data-cui-poll="5s" data-cui-poll-src="/fresh">stale</div>
<script src="/__gofastr/runtime.js"></script></body></html>`
	base := startPollServer(t, page, map[string]http.HandlerFunc{
		"/fresh": func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprint(w, `<span id="s">Paused: no</span>`)
		},
	})
	ctx := chromedptest.Context(t, chromedptest.Reusable())
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/"),
		chromedp.Poll[chromedp.Void](`!!document.getElementById('s')`, chromedp.WithPollingInterval(200*time.Millisecond)),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	// One unchanged tick first, so the redraw lands on a settled region.
	waitHits(t, &hits, hits.Load()+1)
	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](`document.getElementById('region').innerHTML = '<span id="s">Paused: yes</span>'; true`)); err != nil {
		t.Fatal(err)
	}
	waitHits(t, &hits, hits.Load()+2)
	var text string
	if err := chromedp.Do(ctx, chromedptest.EvalInto(`document.getElementById('s').textContent`, &text)); err != nil {
		t.Fatal(err)
	}
	if text != "Paused: no" {
		t.Errorf("the region still shows %q after two polls answering \"Paused: no\"", text)
	}
}

// A hold has an end: a caret left in a field does not stop the region
// for good. After MAX_HELD ticks it is brought up to date.
func TestPoll_AHoldEnds(t *testing.T) {
	chromedptest.Parallel(t)
	var hits atomic.Int64
	page := `<!doctype html><html><head></head><body>
<div id="region" data-cui-poll="5s" data-cui-poll-src="/fresh">stale</div>
<script src="/__gofastr/runtime.js"></script></body></html>`
	base := startPollServer(t, page, map[string]http.HandlerFunc{
		"/fresh": func(w http.ResponseWriter, r *http.Request) {
			n := hits.Add(1)
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprintf(w, `<input id="f" value=""><span id="v">v%d</span>`, n)
		},
	})
	ctx := chromedptest.Context(t, chromedptest.Reusable())
	var first string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/"),
		chromedp.Poll[chromedp.Void](`!!document.getElementById('f')`, chromedp.WithPollingInterval(200*time.Millisecond)),
		// A caret in a field holds the region however it got there.
		chromedptest.EvalInto(`document.getElementById('f').focus(); document.getElementById('v').textContent`, &first),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	seen := hits.Load()
	waitHits(t, &hits, seen+3)
	var held string
	if err := chromedp.Do(ctx, chromedptest.EvalInto(`document.getElementById('v').textContent`, &held)); err != nil {
		t.Fatal(err)
	}
	if held != first {
		t.Fatalf("a field with the caret in it was replaced after three ticks (%q, was %q)", held, first)
	}
	// Six held ticks, then the seventh applies.
	waitHits(t, &hits, seen+7)
	var after, active string
	if err := chromedp.Do(ctx,
		chromedptest.EvalInto(`document.getElementById('v').textContent`, &after),
		chromedptest.EvalInto(`document.activeElement ? document.activeElement.id : ''`, &active),
	); err != nil {
		t.Fatal(err)
	}
	if after == first {
		t.Errorf("the region is still held at %q after seven ticks", after)
	}
	if active != "f" {
		t.Errorf("focus went to %q when the hold ended, want back in the field", active)
	}
}

// TestPoll_PausesOffScreen: a region far below the viewport is not
// fetched while it stays there, and a tick that came due meanwhile
// fetches as soon as the region is scrolled into view.
func TestPoll_PausesOffScreen(t *testing.T) {
	chromedptest.Parallel(t)
	var hits atomic.Int64
	page := `<!doctype html><html><head></head><body>
<div style="height:20000px">spacer</div>
<div id="region" data-cui-poll="5s" data-cui-poll-src="/fresh">stale</div>
<script src="/__gofastr/runtime.js"></script></body></html>`
	base := startPollServer(t, page, map[string]http.HandlerFunc{
		"/fresh": func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprint(w, `fresh`)
		},
	})

	ctx := chromedptest.Context(t, chromedptest.Reusable())
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/"),
		chromedp.Poll[chromedp.Void](`!!(window.__gofastr && window.__gofastr.loadedModules && window.__gofastr.loadedModules.poll)`,
			chromedp.WithPollingInterval(100*time.Millisecond)),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	// Two full cadences: an on-screen region would have been fetched.
	time.Sleep(11 * time.Second)
	if n := hits.Load(); n != 0 {
		t.Fatalf("an off-screen region was fetched %d times", n)
	}
	start := time.Now()
	if err := chromedp.Do(ctx,
		chromedp.Evaluate[chromedp.Void](`document.getElementById('region').scrollIntoView(); true`),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	waitHits(t, &hits, 1)
	if took := time.Since(start); took > 3*time.Second {
		t.Errorf("the overdue tick waited %v after the region came into view", took)
	}
}
