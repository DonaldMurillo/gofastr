package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// startPollServer wires a chromedp-facing test server with the runtime bundle at /__gofastr/runtime.js, every.
func startPollServer(t *testing.T, pageHTML string, extra map[string]http.HandlerFunc) string {
	t.Helper()

	mux := http.NewServeMux()
	mountRuntimeJS(t, mux)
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

// pollManifest serves the widget manifest for a polling widget: always mounted bottom-right with no backdrop or.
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

// spaPartial answers a runtime navigation (X-Gofastr-Navigate) with the partial-document headers — swap, when.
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

// TestPoll_SwapsRegion proves the load-bearing behavior: a data-cui-poll element fetches data-cui-poll-src on the.
func TestPoll_SwapsRegion(t *testing.T) {
	t.Parallel()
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

	ctx := chromedptest.Context(t)
	var content string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(base+"/"), chromedp.Poll[chromedp.Void](`/fresh-/.test(document.getElementById('region').textContent)`,
		chromedp.WithPollingInterval(200*time.Millisecond)), chromedptest.Into(&content, chromedp.Text(chromedp.CSS(`#region`))))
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

// TestPoll_ClampsIntervalToFiveSeconds locks the clamp + parser via the module's exposed _pollClampedMs test hook.
func TestPoll_ClampsIntervalToFiveSeconds(t *testing.T) {
	t.Parallel()
	page := `<!doctype html><html><head></head><body>
<script src="/__gofastr/runtime.js"></script></body></html>`
	base := startPollServer(t, page, nil)
	ctx := chromedptest.Context(t)

	var underFloor, atFloor, aboveFloor, raised float64
	var bad string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(base+"/"), chromedp.Poll[chromedp.Void](`window.__gofastr && window.__gofastr.loadModule`,
		chromedp.WithPollingInterval(100*time.Millisecond)), chromedp.Evaluate[chromedp.Void](`window.__gofastr.loadModule('poll')`), chromedp.Poll[chromedp.Void](`window.__gofastr._pollClampedMs`,
		chromedp.WithPollingInterval(100*time.Millisecond)), chromedptest.EvalInto(`window.__gofastr._pollClampedMs("1s")`, &underFloor), chromedptest.EvalInto(`window.__gofastr._pollClampedMs("5s")`, &atFloor), chromedptest.EvalInto(`window.__gofastr._pollClampedMs("30s")`, &aboveFloor), chromedptest.EvalInto(`window.__gofastr._pollClampedMs("500ms")`, &raised), chromedptest.EvalInto(`String(window.__gofastr._pollClampedMs("garbage"))`, &bad))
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
			chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`String(window.__gofastr._pollClampedMs(`+string(raw)+`))`, &got))
			if got != tt.want {
				t.Errorf("clamp(%q) = %s, want %s", tt.raw, got, tt.want)
			}
		})
	}
}

// TestPoll_TeardownOnRemoval proves timers don't leak: after the polled element leaves the DOM, the source endpoint.
func TestPoll_TeardownOnRemoval(t *testing.T) {
	t.Parallel()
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

	ctx := chromedptest.Context(t)
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(base+"/"), chromedp.Poll[chromedp.Void](`/fresh-/.test(document.getElementById('region').textContent)`,
		chromedp.WithPollingInterval(200*time.Millisecond)), chromedp.Evaluate[chromedp.Void](`document.getElementById('host').innerHTML = ''`), chromedp.Sleep(6*time.Second))
	mu.Lock()
	finalHits := hits
	mu.Unlock()
	// Allow exactly 1 hit (the initial tick before removal). Any more
	// means the timer survived the element leaving the DOM.
	if finalHits > 1 {
		t.Errorf("poll src hit after element removal: hits=%d (want ≤1) — timer leaked", finalHits)
	}
}

// TestWidgetPoll_OverwritesSignalsAndStopsOnDismiss drives the widget polling path end-to-end: a widget catalog.
func TestWidgetPoll_OverwritesSignalsAndStopsOnDismiss(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	stateHits := 0
	// 1s pollMs, the widget poll path doesn't apply the 5s clamp (only data-cui-poll does), so the test observes.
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
			writeHTML(w, `<div class="cui-widget cui-pos-bottom-right" data-cui-widget="poller" role="status"><span data-cui-signal="count">0</span></div>`)
		},
		"/core-ui/widget/poller/style.css": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/css")
		},
		// Override the default /__gofastr/runtime/widgets.js handler so the page gets the REAL widgets module bytes.
		"/__gofastr/runtime/widgets.js": func(w http.ResponseWriter, r *http.Request) {
			writeJS(w, widgetsJS)
		},
	})

	ctx := chromedptest.Context(t)

	// Phase 1: let the widget mount + poll for 3 seconds (3 poll ticks at 1s cadence, plus the mount-hydration fetch).
	var snapshot string
	chromedptest.MustDof(t, ctx, "chromedp phase 1", chromedp.Navigate(base+"/"), chromedp.Poll[chromedp.Void](`window.__gofastr?._widgets?.["poller"]`,
		chromedp.WithPollingInterval(100*time.Millisecond)), chromedp.Sleep(3*time.Second), chromedptest.EvalInto(`JSON.stringify({
			val: document.querySelector('[data-cui-signal="count"]')?.textContent,
			sig: window.__gofastr?._signals?.["count"]?.value,
			hasPollStop: typeof window.__gofastr?._widgets?.["poller"]?.pollStop === 'function',
		})`, &snapshot))
	mu.Lock()
	hitsBeforeDismiss := stateHits
	mu.Unlock()

	// Phase 2: dismiss + wait for leaked ticks.
	var postDismiss string
	chromedptest.MustDof(t, ctx, "chromedp phase 2", chromedp.Evaluate[chromedp.Void](`window.__gofastr.closeWidget('poller')`), chromedp.Sleep(2500*time.Millisecond), chromedptest.EvalInto(`JSON.stringify({
			widgetGone: window.__gofastr?._widgets?.["poller"] === undefined,
		})`, &postDismiss))
	mu.Lock()
	hitsAfterDismiss := stateHits
	mu.Unlock()

	// Assert: polling overwrote the signal (count advanced past 0).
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

// TestWidgetPollNow_RefreshesAfterRPC pins the mutation→authoritative- refresh contract added in #112: after a.
func TestWidgetPollNow_RefreshesAfterRPC(t *testing.T) {
	t.Parallel()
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
			writeHTML(w, `<div class="cui-widget cui-pos-bottom-right" data-cui-widget="bumper" role="status"><span data-cui-signal="count">0</span><button data-cui-rpc="/rpc/bump">Bump</button></div>`)
		},
		"/core-ui/widget/bumper/style.css": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/css")
		},
		"/rpc/bump": func(w http.ResponseWriter, r *http.Request) {
			writeJSON(w, `{"ok":true}`)
		},
	})

	ctx := chromedptest.Context(t)
	chromedptest.MustDof(t, ctx, "mount", chromedp.Navigate(base+"/"), chromedp.Poll[chromedp.Void](`typeof window.__gofastr?._widgets?.["bumper"]?.pollNow === 'function'`,
		chromedp.WithPollingInterval(100*time.Millisecond)))
	mu.Lock()
	hitsBefore := stateHits // mount hydration
	mu.Unlock()

	var sig int
	chromedptest.MustDof(t, ctx, "rpc click", chromedp.Click(chromedp.CSS(`[data-cui-rpc="/rpc/bump"]`)), chromedp.Sleep(1200*time.Millisecond), chromedptest.EvalInto(`Number(window.__gofastr?._signals?.["count"]?.value ?? 0)`, &sig))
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

// TestWidgetPollLargeIntervalNoOverflow pins the round-2 fix for the `| 0` 32-bit overflow: a legitimate long.
func TestWidgetPollLargeIntervalNoOverflow(t *testing.T) {
	t.Parallel()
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
			writeJSON(w, `{"count":1}`)
		},
		"/core-ui/widget/slow/chrome": func(w http.ResponseWriter, r *http.Request) {
			writeHTML(w, `<div class="cui-widget cui-pos-bottom-right" data-cui-widget="slow" role="status"><span data-cui-signal="count">0</span></div>`)
		},
		"/core-ui/widget/slow/style.css": func(w http.ResponseWriter, r *http.Request) { w.Header().Set("Content-Type", "text/css") },
	})

	ctx := chromedptest.Context(t)
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(base+"/"), chromedp.Poll[chromedp.Void](`typeof window.__gofastr?._widgets?.["slow"]?.pollStop === 'function'`,
		chromedp.WithPollingInterval(100*time.Millisecond)), chromedp.Sleep(2500*time.Millisecond))
	mu.Lock()
	hits := stateHits
	mu.Unlock()
	// Mount hydration fetches /state once; the scheduled poll is a month
	// out. If `| 0` overflowed to a 100ms cadence, we'd see dozens.
	if hits > 2 {
		t.Errorf("/state hit %d times in 2.5s for a 30-day interval — large pollMs collapsed to the 100ms floor (overflow)", hits)
	}
}

// TestPoll_StopsOnTerminalHeader pins issue #192 on the page-level path: a poll-src handler ends the poll by setting.
func TestPoll_StopsOnTerminalHeader(t *testing.T) {
	t.Parallel()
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
			// The 2nd tick is terminal: emit the stop header AND the final body.
			if n >= 2 {
				w.Header().Set("X-Gofastr-Poll-Stop", "1")
				fmt.Fprintf(w, `<span id="done">completed-%d</span>`, n)
				return
			}
			fmt.Fprintf(w, `<span id="hit">fresh-%d</span>`, n)
		},
	})

	ctx := chromedptest.Context(t)
	var finalText string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(base+"/"), chromedp.Poll[chromedp.Void](`/completed-/.test(document.getElementById('region').textContent)`,
		chromedp.WithPollingInterval(200*time.Millisecond)), chromedp.Sleep(6*time.Second), chromedptest.EvalInto(`document.getElementById('region').textContent`, &finalText))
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

// TestWidgetPoll_StopsOnTerminalHeader pins issue #192 on the widget path: a Builder.Poll widget whose /state.
func TestWidgetPoll_StopsOnTerminalHeader(t *testing.T) {
	t.Parallel()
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
			writeHTML(w, `<div class="cui-widget cui-pos-bottom-right" data-cui-widget="jobpoll" role="status"><span data-cui-signal="status">0</span></div>`)
		},
		"/core-ui/widget/jobpoll/style.css": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/css")
		},
		"/__gofastr/runtime/widgets.js": func(w http.ResponseWriter, r *http.Request) {
			writeJS(w, widgetsJS)
		},
	})

	ctx := chromedptest.Context(t)

	// Phase 1: wait for the terminal signal to land, proves ≥2 poll
	// ticks fired after mount hydration and the terminal body applied.
	var snapshot string
	chromedptest.MustDof(t, ctx, "chromedp phase 1", chromedp.Navigate(base+"/"), chromedp.Poll[chromedp.Void](`window.__gofastr?._widgets?.["jobpoll"]`,
		chromedp.WithPollingInterval(100*time.Millisecond)), chromedp.Poll[chromedp.Void](`document.querySelector('[data-cui-signal="status"]')?.textContent === 'completed'`,
		chromedp.WithPollingInterval(100*time.Millisecond)), chromedptest.EvalInto(`JSON.stringify({
			val: document.querySelector('[data-cui-signal="status"]')?.textContent,
			hasPollStop: typeof window.__gofastr?._widgets?.["jobpoll"]?.pollStop === 'function',
		})`, &snapshot))
	mu.Lock()
	hitsAtTerminal := stateHits
	mu.Unlock()

	// Phase 2: sleep well past 3 cadences, a leaked timer would have
	// fired /state several more times in this window.
	chromedptest.MustDof(t, ctx, "chromedp phase 2", chromedp.Sleep(3500*time.Millisecond))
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

// TestPoll_LeavesAnUnchangedRegionAlone: a response identical to the last one applied must not replace the region's nodes.
func TestPoll_LeavesAnUnchangedRegionAlone(t *testing.T) {
	t.Parallel()
	var hits atomic.Int64
	page := `<!doctype html><html><head></head><body>
<div id="region" data-cui-poll="5s" data-cui-poll-src="/fresh">stale</div>
<script src="/__gofastr/runtime.js"></script></body></html>`
	base := startPollServer(t, page, map[string]http.HandlerFunc{
		"/fresh": func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			writeHTML(w, `<button id="b">same</button>`)
		},
	})

	ctx := chromedptest.Context(t)
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(base+"/"), chromedp.Poll[chromedp.Void](`!!document.getElementById('b')`,
		chromedp.WithPollingInterval(200*time.Millisecond)), chromedp.Evaluate[chromedp.Void](`document.getElementById('b').__mark = 'kept'; true`))
	waitHits(t, &hits, 3)
	var mark string
	chromedptest.MustDof(t, ctx, "chromedp", chromedptest.EvalInto(`document.getElementById('b').__mark || ''`, &mark))
	if mark != "kept" {
		t.Errorf("an identical response replaced the region's nodes (mark=%q)", mark)
	}
}

// TestPoll_WaitsWhileFocusIsInside: a region with keyboard focus inside it is not replaced under the person using it.
func TestPoll_WaitsWhileFocusIsInside(t *testing.T) {
	t.Parallel()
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

	ctx := chromedptest.Context(t)
	var first string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(base+"/"), chromedp.Poll[chromedp.Void](`!!document.getElementById('b')`,
		chromedp.WithPollingInterval(200*time.Millisecond)), chromedp.KeyEvent("\t"), chromedp.KeyEvent("\t"), chromedptest.EvalInto(`document.getElementById('b').textContent`, &first))
	if on := tabStop(t, ctx); on != "b" {
		t.Fatalf("Tab did not reach the button in the region (focus on %q)", on)
	}
	var ticksBefore, ticksAfter int
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`window.__gofastr.pollStatus.ticks`, &ticksBefore))
	seen := hits.Load()
	waitHits(t, &hits, seen+2)
	var held, active string
	chromedptest.MustDof(t, ctx, "chromedp", chromedptest.EvalInto(`window.__gofastr.pollStatus.ticks`, &ticksAfter), chromedptest.EvalInto(`document.getElementById('b').textContent`, &held), chromedptest.EvalInto(`document.activeElement ? document.activeElement.id : ''`, &active))
	if ticksAfter < ticksBefore+2 {
		t.Errorf("pollStatus.ticks went from %d to %d over two held ticks", ticksBefore, ticksAfter)
	}
	if held != first || active != "b" {
		t.Errorf("region replaced under focus: text %q (was %q), focus on %q", held, first, active)
	}

	// Focus leaves: the next tick applies what was held back.
	var after string
	chromedptest.MustDof(t, ctx, "chromedp after blur", chromedp.Evaluate[chromedp.Void](`document.getElementById('outside').focus(); true`), chromedp.Poll[chromedp.Void](fmt.Sprintf(`document.getElementById('b').textContent !== %q`, first),
		chromedp.WithPollingInterval(200*time.Millisecond)), chromedptest.EvalInto(`document.getElementById('b').textContent`, &after), chromedp.KeyEvent("\t"))
	if on := tabStop(t, ctx); on != "b" {
		t.Fatalf("Tab did not return to the button (focus on %q)", on)
	}
	if after == first {
		t.Errorf("region never caught up after focus left")
	}

	// Focus is inside again; the terminal body still lands.
	terminal.Store(true)
	chromedptest.MustDof(t, ctx, "terminal body did not apply while focus was inside", chromedp.Poll[chromedp.Void](`document.getElementById('b').textContent === 'done'`,
		chromedp.WithPollingInterval(200*time.Millisecond),
		chromedp.WithPollingTimeout(30*time.Second)))
}

// tabStop names the focused element and requires it to be keyboard
// focus, the kind the poll holds for.
func tabStop(t *testing.T, ctx context.Context) string {
	t.Helper()
	var id string
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`(function(){var a=document.activeElement; return a && a.matches(':focus-visible') ? a.id : 'not keyboard focus: '+(a ? a.id : '');})()`, &id))
	return id
}

// A mouse click leaves focus on the button it clicked.
func TestPoll_AMouseClickDoesNotFreezeTheRegion(t *testing.T) {
	t.Parallel()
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
	ctx := chromedptest.Context(t)
	var first string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(base+"/"), chromedp.Poll[chromedp.Void](`!!document.getElementById('b')`, chromedp.WithPollingInterval(200*time.Millisecond)), chromedp.Click(chromedp.CSS(`#b`)), chromedptest.EvalInto(`document.getElementById('b').textContent`, &first))
	seen := hits.Load()
	waitHits(t, &hits, seen+2)
	var now, active string
	var ticks int
	chromedptest.MustDof(t, ctx, "chromedp", chromedptest.EvalInto(`document.getElementById('b').textContent`, &now), chromedptest.EvalInto(`document.activeElement ? document.activeElement.id : ''`, &active), chromedptest.EvalInto(`window.__gofastr.pollStatus.ticks`, &ticks))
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

// A region something else redrew is written again even when the server answers what it answered before: "the same.
func TestPoll_ResyncsARegionSomethingElseChanged(t *testing.T) {
	t.Parallel()
	var hits atomic.Int64
	page := `<!doctype html><html><head></head><body>
<div id="region" data-cui-poll="5s" data-cui-poll-src="/fresh">stale</div>
<script src="/__gofastr/runtime.js"></script></body></html>`
	base := startPollServer(t, page, map[string]http.HandlerFunc{
		"/fresh": func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			writeHTML(w, `<span id="s">Paused: no</span>`)
		},
	})
	ctx := chromedptest.Context(t)
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(base+"/"), chromedp.Poll[chromedp.Void](`!!document.getElementById('s')`, chromedp.WithPollingInterval(200*time.Millisecond)))
	// One unchanged tick first, so the redraw lands on a settled region.
	waitHits(t, &hits, hits.Load()+1)
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`document.getElementById('region').innerHTML = '<span id="s">Paused: yes</span>'; true`))
	waitHits(t, &hits, hits.Load()+2)
	var text string
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`document.getElementById('s').textContent`, &text))
	if text != "Paused: no" {
		t.Errorf("the region still shows %q after two polls answering \"Paused: no\"", text)
	}
}

// A hold has an end: a caret left in a field does not stop the region
// for good. After MAX_HELD ticks it is brought up to date.
func TestPoll_AHoldEnds(t *testing.T) {
	t.Parallel()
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
	ctx := chromedptest.Context(t)
	var first string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(base+"/"), chromedp.Poll[chromedp.Void](`!!document.getElementById('f')`, chromedp.WithPollingInterval(200*time.Millisecond)), chromedptest.EvalInto(`document.getElementById('f').focus(); document.getElementById('v').textContent`, &first))
	seen := hits.Load()
	waitHits(t, &hits, seen+3)
	var held string
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`document.getElementById('v').textContent`, &held))
	if held != first {
		t.Fatalf("a field with the caret in it was replaced after three ticks (%q, was %q)", held, first)
	}
	// Six held ticks, then the seventh applies.
	waitHits(t, &hits, seen+7)
	var after, active string
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`document.getElementById('v').textContent`, &after), chromedptest.EvalInto(`document.activeElement ? document.activeElement.id : ''`, &active))
	if after == first {
		t.Errorf("the region is still held at %q after seven ticks", after)
	}
	if active != "f" {
		t.Errorf("focus went to %q when the hold ended, want back in the field", active)
	}
}

// TestPoll_PausesOffScreen: a region far below the viewport is not fetched while it stays there, and a tick that.
func TestPoll_PausesOffScreen(t *testing.T) {
	t.Parallel()
	var hits atomic.Int64
	page := `<!doctype html><html><head></head><body>
<div style="height:20000px">spacer</div>
<div id="region" data-cui-poll="5s" data-cui-poll-src="/fresh">stale</div>
<script src="/__gofastr/runtime.js"></script></body></html>`
	base := startPollServer(t, page, map[string]http.HandlerFunc{
		"/fresh": func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			writeHTML(w, `fresh`)
		},
	})

	ctx := chromedptest.Context(t)
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(base+"/"), chromedp.Poll[chromedp.Void](`!!(window.__gofastr && window.__gofastr.loadedModules && window.__gofastr.loadedModules.poll)`,
		chromedp.WithPollingInterval(100*time.Millisecond)))
	// Two full cadences: an on-screen region would have been fetched.
	time.Sleep(11 * time.Second)
	if n := hits.Load(); n != 0 {
		t.Fatalf("an off-screen region was fetched %d times", n)
	}
	start := time.Now()
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Evaluate[chromedp.Void](`document.getElementById('region').scrollIntoView(); true`))
	waitHits(t, &hits, 1)
	if took := time.Since(start); took > 3*time.Second {
		t.Errorf("the overdue tick waited %v after the region came into view", took)
	}
}

// A poll region that leaves the page and comes back polls again.
func TestPollRegionReinsertedPollsAgain(t *testing.T) {
	t.Parallel()
	var hits atomic.Int32
	base := startPollServer(t, `<!doctype html><html><head></head><body>
<div id="host"><div id="region" data-cui-poll="5s" data-cui-poll-src="/fresh">stale</div></div>
<span id="ready">ready</span>
<script src="/__gofastr/runtime.js"></script></body></html>`, map[string]http.HandlerFunc{
		"/fresh": func(w http.ResponseWriter, _ *http.Request) {
			n := hits.Add(1)
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprintf(w, "fresh %d", n)
		},
	})
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/"),
		chromedp.WaitVisible(chromedp.ID(`ready`)),
		chromedp.Poll[chromedp.Void](`!!(window.__gofastr.loadedModules || {}).poll`, chromedp.WithPollingTimeout(10*time.Second)),
		// Detach, then let an unrelated insertion run the scanner's
		// reclaim pass, which tears the detached region down.
		chromedp.Evaluate[chromedp.Void](`window.__region = document.getElementById('region'); window.__region.remove(); true`),
		chromedp.Sleep(50*time.Millisecond),
		chromedp.Evaluate[chromedp.Void](`document.body.appendChild(document.createElement('div')); true`),
		chromedp.Sleep(50*time.Millisecond),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('host').appendChild(window.__region); true`),
		chromedp.Poll[chromedp.Void](`document.getElementById('region').textContent.indexOf('fresh') === 0`, chromedp.WithPollingTimeout(9*time.Second)),
	); err != nil {
		t.Fatalf("the re-inserted region never polled again (%d fetches): %v", hits.Load(), err)
	}
}

// A region the server stopped (#192, X-Gofastr-Poll-Stop) stays stopped through a later rescan: only a region that.
func TestPollStoppedRegionStaysStoppedOnRescan(t *testing.T) {
	t.Parallel()
	var hits atomic.Int32
	base := startPollServer(t, `<!doctype html><html><head></head><body>
<div id="region" data-cui-poll="5s" data-cui-poll-src="/fresh">stale</div>
<span id="ready">ready</span>
<script src="/__gofastr/runtime.js"></script></body></html>`, map[string]http.HandlerFunc{
		"/fresh": func(w http.ResponseWriter, _ *http.Request) {
			n := hits.Add(1)
			w.Header().Set("X-Gofastr-Poll-Stop", "1")
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprintf(w, "done %d", n)
		},
	})
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(base+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)), chromedp.Poll[chromedp.Void](`document.getElementById('region').textContent === 'done 1'`, chromedp.WithPollingTimeout(9*time.Second)), chromedp.Evaluate[chromedp.Void](`window.__gofastr._moduleScanners.poll(document); true`), chromedp.Sleep(6500*time.Millisecond))
	if n := hits.Load(); n != 1 {
		t.Fatalf("a stopped region fetched %d times after a rescan, want 1", n)
	}
}

// A widget poll skips a key whose value did not change, so an unchanged count does not re-render or flash its badge.
func TestPollSkipsUnchangedObject(t *testing.T) {
	t.Parallel()
	js, err := RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	var changed atomic.Bool
	mux := http.NewServeMux()
	handleRuntimeModules(t, mux)
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, _ *http.Request) {
		writeJS(w, js)
	})
	mux.HandleFunc("/state", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if changed.Load() {
			fmt.Fprint(w, `{"order":{"id":7,"lines":[1,2,3]},"count":2}`)
			return
		}
		fmt.Fprint(w, `{"order":{"id":7,"lines":[1,2]},"count":2}`)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		writeHTML(w, `<!doctype html><html><head>
  <script type="application/json" id="gofastr-signals">{"order":{"id":7,"lines":[1,2]},"count":2}</script>
</head><body>
  <main role="main" tabindex="-1">
    <span id="order" data-cui-signal="order" data-cui-flash-on-update>{"id":7,"lines":[1,2]}</span>
    <span id="count" data-cui-signal="count" data-cui-flash-on-update>2</span>
  </main>
  <span id="ready">ready</span>
  <script src="/__gofastr/runtime.js"></script>
  <script>
    window.__writes = { order: 0, count: 0 };
    for (const key of ['order', 'count']) {
      new MutationObserver((records) => { window.__writes[key] += records.length; })
        .observe(document.getElementById(key), { childList: true, characterData: true, subtree: true, attributes: true });
    }
    __gofastr.loadModule('poll').then(() => {
      window.__writes = { order: 0, count: 0 };
      __gofastr._widgetPoll({ name: 'orders', statePath: '/state', pollMs: 100 }, {});
      window.__ready = true;
    });
  </script>
</body></html>`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
	var unchanged, after string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)), chromedp.Poll[chromedp.Void](`window.__ready === true && (__gofastr.pollStatus || {}).ticks >= 4`, chromedp.WithPollingTimeout(10*time.Second)), chromedptest.EvalInto(`JSON.stringify(window.__writes)`, &unchanged))
	if unchanged != `{"order":0,"count":0}` {
		t.Fatalf("bound nodes written on unchanged polls = %s, want none", unchanged)
	}
	changed.Store(true)
	chromedptest.MustDof(t, ctx, "a changed object did not render", chromedp.Poll[chromedp.Void](`document.getElementById('order').textContent.includes('[1,2,3]')`, chromedp.WithPollingTimeout(10*time.Second)), chromedptest.EvalInto(`(() => { const ticks = __gofastr.pollStatus.ticks; return new Promise((done) => { const wait = () => (__gofastr.pollStatus.ticks >= ticks + 3 ? done(JSON.stringify(window.__writes)) : setTimeout(wait, 50)); wait(); }); })()`, &after, chromedp.EvalAwaitPromise))
	var writes struct{ Order, Count int }
	if err := json.Unmarshal([]byte(after), &writes); err != nil {
		t.Fatal(err)
	}
	if writes.Order == 0 || writes.Count != 0 {
		t.Fatalf("writes after one change = %s, want order written and count untouched", after)
	}
}
