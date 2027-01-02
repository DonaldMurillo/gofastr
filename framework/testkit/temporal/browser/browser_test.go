package browser_test

import (
	"context"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/framework/testkit/temporal"
	"github.com/DonaldMurillo/gofastr/framework/testkit/temporal/browser"
)

func startDemoServer(t *testing.T, mode string) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	const spaBody = `<!doctype html><html><head><title>SPA</title><style>@media (max-width: 720px){body{margin:0}}</style></head><body><main><a id="to-other" href="/other" onclick="event.preventDefault(); history.pushState({}, '', '/other'); document.title='Other';">Other</a><a id="to-home" href="/" onclick="event.preventDefault(); history.pushState({}, '', '/'); document.title='Home';">Home</a></main></body></html>`
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		switch mode {
		case "exception":
			_, _ = w.Write([]byte(`<!doctype html><html><head><title>Boom</title></head><body><button id="boom" onclick="throw new Error('kaboom')">Boom</button></body></html>`))
		case "console-error":
			_, _ = w.Write([]byte(`<!doctype html><html><head><title>Err</title></head><body><button id="err" onclick="console.error('bad-log')">Log</button></body></html>`))
		case "double-alert":
			_, _ = w.Write([]byte(`<!doctype html><html><head><title>Alert</title></head><body><div role="alert" aria-live="assertive">Loud</div></body></html>`))
		case "overflow":
			_, _ = w.Write([]byte(`<!doctype html><html><head><title>Wide</title></head><body><div style="width:2400px">Wide</div></body></html>`))
		case "hard-nav":
			_, _ = w.Write([]byte(`<!doctype html><html><head><title>Home</title></head><body><a href="/other">Other</a></body></html>`))
		default:
			_, _ = w.Write([]byte(spaBody))
		}
	})
	mux.HandleFunc("/other", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if mode == "http-500" {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`<!doctype html><html><head><title>500</title></head><body>fail</body></html>`))
			return
		}
		if mode == "clean" {
			_, _ = w.Write([]byte(spaBody))
			return
		}
		_, _ = w.Write([]byte(`<!doctype html><html><head><title>Other</title></head><body><a href="/">Home</a></body></html>`))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func TestBrowserDefaultsHoldOnCleanSPA(t *testing.T) {
	srv := startDemoServer(t, "clean")
	drv := browser.NewTestDriver(t, browser.Config{
		Origin:      srv.URL + "/",
		SettleDelay: 15 * time.Millisecond,
		Cookies:     []*http.Cookie{{Name: "spike_cookie", Value: "ok", Path: "/", HttpOnly: true}},
		Extractors:  map[string]string{"links": `document.querySelectorAll('a').length`},
	})
	props := append(browser.GoFastrDefaults(), browser.NoHardNavigation("/", "/other"))
	res := temporal.Check(t, context.Background(), temporal.Config[browser.State, browser.Action]{
		Driver:     drv,
		Properties: props,
		Actions:    browser.DefaultActions(),
		Seed:       42,
		MaxSteps:   25,
	})
	if res.Steps < 25 {
		t.Fatalf("expected 25+ steps, got %d", res.Steps)
	}
	if len(res.Trace.Steps) == 0 || res.Trace.Steps[0].State.Custom["links"] == nil {
		t.Fatalf("expected custom extractor output on initial state, got %+v", res.Trace.Steps[0].State.Custom)
	}

	// Verify deterministic replay of the recorded browser actions.
	repDrv := browser.NewTestDriver(t, browser.Config{
		Origin:      srv.URL + "/",
		SettleDelay: 15 * time.Millisecond,
	})
	rep, err := temporal.Replay(context.Background(), repDrv, props, res.Trace.Actions())
	if err != nil {
		t.Fatalf("Replay: %v", err)
	}
	if len(rep.Violations) != 0 {
		t.Fatalf("Replay violations:\n%s", temporal.FormatViolations(rep.Violations))
	}
}

func TestBrowserPropertiesDetectViolations(t *testing.T) {
	cases := []struct {
		name     string
		mode     string
		origin   string
		prop     temporal.Property[browser.State]
		maxSteps int
	}{
		{"uncaught_exception", "exception", "/", browser.NoUncaughtExceptions(), 5},
		{"console_error", "console-error", "/", browser.NoConsoleErrors(), 5},
		{"http_500", "http-500", "/other", browser.NoHTTPErrors(), 2},
		{"double_assertive_alert", "double-alert", "/", browser.NoDoubleAssertiveAriaAlert(), 2},
		{"horizontal_overflow", "overflow", "/", browser.NoHorizontalOverflow(2), 2},
		{"hard_navigation", "hard-nav", "/", browser.NoHardNavigation("/", "/other"), 5},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := startDemoServer(t, tc.mode)
			drv := browser.NewTestDriver(t, browser.Config{
				Origin:      srv.URL + tc.origin,
				SettleDelay: 15 * time.Millisecond,
			})
			res, err := temporal.Run(context.Background(), temporal.Config[browser.State, browser.Action]{
				Driver:          drv,
				Properties:      []temporal.Property[browser.State]{tc.prop},
				Actions:         browser.Clicks(),
				Seed:            1,
				MaxSteps:        tc.maxSteps,
				ExitOnViolation: true,
			})
			if err != nil {
				t.Fatalf("Run: %v", err)
			}
			if len(res.Violations) == 0 {
				t.Fatalf("expected violation of %q, got none (steps=%d)", tc.prop.Name, res.Steps)
			}
			if res.Violations[0].Property != tc.prop.Name {
				t.Fatalf("got violation %q, want %q", res.Violations[0].Property, tc.prop.Name)
			}
		})
	}
	t.Run("remaining_default_guards", assertRemainingDefaultGuards)
}

func assertRemainingDefaultGuards(t *testing.T) {
	guards := []struct {
		name string
		prop temporal.Property[browser.State]
		bad  browser.State
		good browser.State
	}{
		{"empty_title", browser.HasDocumentTitle(), browser.State{ContentType: "text/html", Title: ""}, browser.State{ContentType: "text/html", Title: "OK"}},
		{"unhydrated_runtime", browser.RuntimeHydrated(), browser.State{HasRuntimeScript: true, RuntimeLoaded: false}, browser.State{HasRuntimeScript: true, RuntimeLoaded: true}},
		{"event_listeners_limit", browser.BoundedEventListeners(10), browser.State{JSEventListeners: 10}, browser.State{JSEventListeners: 9}},
		{"live_dom_limit", browser.BoundedLiveDOMNodes(10), browser.State{LiveDOMNodes: 10}, browser.State{LiveDOMNodes: 9}},
	}
	now := time.Now()
	for _, g := range guards {
		badV := temporal.NewMonitor(g.prop).Step(0, now, g.bad)
		goodV := temporal.NewMonitor(g.prop).Step(0, now, g.good)
		if len(badV) == 0 || len(goodV) != 0 {
			t.Fatalf("%s: bad viols=%v good viols=%v", g.name, badV, goodV)
		}
	}
}

func TestBrowserTraceShrinksMultiStepBug(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(`<!doctype html><html><head><title>Shrink</title></head><body>
			<button id="n1" onclick="window.__c=(window.__c||0)+1">Noise1</button>
			<button id="n2" onclick="window.__c=(window.__c||0)+1">Noise2</button>
			<button id="arm" onclick="window.__armed=true">Arm</button>
			<button id="boom" onclick="if(window.__armed){throw new Error('armed-boom')}">Boom</button>
		</body></html>`))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	props := []temporal.Property[browser.State]{browser.NoUncaughtExceptions()}
	drv := browser.NewTestDriver(t, browser.Config{Origin: srv.URL + "/", SettleDelay: 10 * time.Millisecond})
	failRes, err := temporal.Run(context.Background(), temporal.Config[browser.State, browser.Action]{
		Driver:          drv,
		Properties:      props,
		Actions:         browser.Clicks(),
		Seed:            7,
		MaxSteps:        60,
		ExitOnViolation: true,
	})
	if err != nil || len(failRes.Violations) == 0 {
		t.Fatalf("expected armed-boom violation, err=%v viols=%v", err, failRes.Violations)
	}

	shrunk, err := temporal.Shrink(context.Background(), temporal.ShrinkConfig[browser.State, browser.Action]{
		NewDriver: func() temporal.Driver[browser.State, browser.Action] {
			return browser.NewTestDriver(t, browser.Config{Origin: srv.URL + "/", SettleDelay: 10 * time.Millisecond})
		},
		Properties:     props,
		TargetProperty: "no-uncaught-exceptions",
		MaxAttempts:    32,
	}, failRes.Trace.Actions())
	if err != nil {
		t.Fatalf("Shrink: %v", err)
	}
	if !shrunk.Reproduced {
		t.Fatal("Shrink did not reproduce browser violation")
	}
	if shrunk.ShrunkLen != 2 || shrunk.Actions[0].Label != "Arm" || shrunk.Actions[1].Label != "Boom" {
		t.Fatalf("expected minimal 2-click witness [Arm, Boom], got len=%d actions=%+v", shrunk.ShrunkLen, shrunk.Actions)
	}
}

func TestBrowserContextCancellationClean(t *testing.T) {
	t.Run("control_complete", func(t *testing.T) {
		srv := startDemoServer(t, "clean")
		drv := browser.NewTestDriver(t, browser.Config{Origin: srv.URL + "/", SettleDelay: 10 * time.Millisecond})
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		res := temporal.Check(t, ctx, temporal.Config[browser.State, browser.Action]{
			Driver:     drv,
			Properties: browser.GoFastrDefaults(),
			Actions:    browser.DefaultActions(),
			Seed:       9,
			MaxSteps:   12,
		})
		if res.Steps != 13 {
			t.Fatalf("expected 13 steps, got %d", res.Steps)
		}
	})

	t.Run("cancel_during_blocked_init", func(t *testing.T) {
		release := make(chan struct{})
		t.Cleanup(func() { close(release) })
		mux := http.NewServeMux()
		mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-release:
			case <-r.Context().Done():
			}
		})
		srv := httptest.NewServer(mux)
		t.Cleanup(srv.Close)

		drv := browser.NewTestDriver(t, browser.Config{Origin: srv.URL + "/", SettleDelay: 10 * time.Millisecond})
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()
		start := time.Now()
		_, err := drv.Init(ctx)
		if err == nil {
			t.Fatal("expected Init to fail when canceled during blocked navigation")
		}
		if elapsed := time.Since(start); elapsed > 4*time.Second {
			t.Fatalf("Init did not honor cancellation promptly (took %s)", elapsed)
		}
	})
}

func TestBrowserSubmitFormsAndPrefixSPA(t *testing.T) {
	var submissions atomic.Int64
	var badSlug atomic.Value
	mux := http.NewServeMux()
	mux.HandleFunc("/favicon.ico", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("/app", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			_ = r.ParseForm()
			if r.PostForm.Has("slug") && r.PostForm.Get("slug") != "keep-slug" {
				badSlug.Store(r.PostForm.Get("slug") + "<mutated>")
			}
			if r.PostForm.Get("due") != "" {
				submissions.Add(1)
			}
			http.Redirect(w, r, "/app", http.StatusSeeOther)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(`<!doctype html><html><head><title>App</title><style>
			@layer gofastr-kit {
				@media (min-width: 48rem) { body { font-size: 16px; } }
				@media (width >= 920px) { body { margin: 0; } }
			}
		</style></head><body><main>
			<a href="/app/other" onclick="event.preventDefault(); history.pushState({}, '', '/app/other'); document.title='Other';">Other</a>
			<button style="visibility:hidden">GhostButton</button>
			<form method="POST" action="/app" style="visibility:hidden">
				<input name="ghost">
				<button type="submit">GhostForm</button>
			</form>
			<form method="POST" action="/app">
				<input name="slug" value="keep-slug" readonly>
				<input name="addEventListener" value="1">
				<input name="removeEventListener" value="2">
				<input name="title" required>
				<input name="email" type="email" required>
				<input name="due" type="date" required>
				<button type="submit">Create</button>
			</form>
			<form method="POST" action="/app">
				<input name="locked" required>
				<button type="submit" disabled>LockedSubmit</button>
			</form>
			<form method="POST" action="/app" style="margin-top:1600px">
				<input name="below">
				<button type="submit">BelowFold</button>
			</form>
		</main></body></html>`))
	})
	mux.HandleFunc("/app/other", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(`<!doctype html><html><head><title>Other</title></head><body><main>
			<a href="/app" onclick="event.preventDefault(); history.pushState({}, '', '/app'); document.title='App';">Back</a>
		</main></body></html>`))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	drv := browser.NewTestDriver(t, browser.Config{Origin: srv.URL + "/app", SettleDelay: 15 * time.Millisecond})
	initState, err := drv.Init(context.Background())
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	assertLayeredBreakpointsAndHitTest(t, initState)
	assertFormVisibilityAndReadonly(t, drv, initState)
	submissions.Store(0)

	props := append(browser.GoFastrDefaults(), browser.NoHardNavigationPrefix("/app/"))
	temporal.Check(t, context.Background(), temporal.Config[browser.State, browser.Action]{
		Driver:     drv,
		Properties: props,
		Actions:    browser.DefaultActionsWithForms(),
		Seed:       5,
		MaxSteps:   20,
	})
	if submissions.Load() == 0 {
		t.Fatal("expected DefaultActionsWithForms to submit the form with required date at least once")
	}
	if bad, _ := badSlug.Load().(string); bad != "" {
		t.Fatalf("readonly slug field was overwritten to %q", bad)
	}
}

func assertFormVisibilityAndReadonly(t *testing.T, drv *browser.Driver, st browser.State) {
	t.Helper()
	if len(st.FormTargets) != 2 || st.FormTargets[0].Label != "Create" || st.FormTargets[1].Label != "BelowFold" {
		t.Fatalf("expected [Create, BelowFold] forms (excluding GhostForm/LockedSubmit), got %+v", st.FormTargets)
	}
	for _, f := range st.FormTargets[0].Fields {
		if f.Name == "slug" {
			t.Fatalf("readonly slug should not be discovered as editable field: %+v", st.FormTargets[0].Fields)
		}
	}
	miss, err := drv.Apply(context.Background(), browser.Action{Kind: browser.ActionSubmitForm, FormIndex: 99})
	if err != nil || miss.FormDispatched {
		t.Fatalf("missing form index should succeed with FormDispatched=false, got err=%v dispatched=%v", err, miss.FormDispatched)
	}
	blocked, err := drv.Apply(context.Background(), browser.Action{
		Kind: browser.ActionSubmitForm, FormIndex: st.FormTargets[0].Index,
		FormValues: map[string]string{"title": "", "email": "not-an-email", "due": ""},
	})
	if err != nil || blocked.FormDispatched {
		t.Fatalf("validation-blocked form should succeed with FormDispatched=false, got err=%v dispatched=%v", err, blocked.FormDispatched)
	}
	tamper, err := drv.Apply(context.Background(), browser.Action{
		Kind: browser.ActionSubmitForm, FormIndex: st.FormTargets[0].Index,
		FormValues: map[string]string{"slug": "tampered", "title": "ok", "email": "a@example.com", "due": "2027-01-15"},
	})
	if err != nil || !tamper.FormDispatched {
		t.Fatalf("expected Create submit dispatched, got err=%v dispatched=%v", err, tamper.FormDispatched)
	}
}

func assertLayeredBreakpointsAndHitTest(t *testing.T, st browser.State) {
	t.Helper()
	has768, has920 := false, false
	for _, w := range st.MediaWidths {
		if w == 768 {
			has768 = true
		}
		if w == 920 {
			has920 = true
		}
	}
	if !has768 || !has920 {
		t.Fatalf("expected nested @layer rem/range breakpoints [768, 920], got %v", st.MediaWidths)
	}
	for _, target := range st.ClickTargets {
		if target.Label == "GhostButton" {
			t.Fatalf("visibility:hidden button should not be discovered as a click target: %+v", target)
		}
	}
}

func TestBrowserDelayedHardNavDetected(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/favicon.ico", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(`<!doctype html><html><head><title>Home</title></head><body><main>
			<button onclick="setTimeout(() => { window.location.href = '/other'; }, 80)">DelayedNav</button>
		</main></body></html>`))
	})
	mux.HandleFunc("/other", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(`<!doctype html><html><head><title>Other</title></head><body><main><p>Other</p></main></body></html>`))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	drv := browser.NewTestDriver(t, browser.Config{Origin: srv.URL + "/", SettleDelay: 15 * time.Millisecond})
	initState, err := drv.Init(context.Background())
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	if len(initState.ClickTargets) == 0 {
		t.Fatal("expected DelayedNav button target")
	}
	btn := initState.ClickTargets[0]
	actions := []browser.Action{
		{Kind: browser.ActionClick, X: btn.X, Y: btn.Y, Label: btn.Label},
		{Kind: browser.ActionWait},
		{Kind: browser.ActionWait},
	}
	res, err := temporal.Replay(context.Background(), drv, []temporal.Property[browser.State]{
		browser.NoHardNavigation("/", "/other"),
	}, actions)
	if err != nil {
		t.Fatalf("Replay: %v", err)
	}
	if len(res.Violations) == 0 {
		t.Fatalf("expected NoHardNavigation to catch delayed hard reload completing during Wait, steps=%d", res.Steps)
	}
}

func TestNoHardNavigationPrefixBoundaries(t *testing.T) {
	click := &browser.Action{Kind: browser.ActionClick}
	cases := []struct {
		name      string
		prefix    string
		from, to  string
		recovered bool
		wantFail  bool
	}{
		{"root_matches_descendant", "/", "/", "/other", false, true},
		{"trailing_slash_matches_descendant", "/app/", "/app", "/app/other", false, true},
		{"same_path_query_reload_caught", "/app/", "/app", "/app", false, true},
		{"recovered_off_origin_exempt", "/app/", "/app/settings", "/app", true, false},
		{"segment_boundary_ignores_apple", "/app/", "/app", "/apple", false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mon := temporal.NewMonitor(browser.NoHardNavigationPrefix(tc.prefix))
			now := time.Now()
			viols := mon.Step(0, now, browser.State{Path: tc.from, URL: "http://example.test" + tc.from, TimeOrigin: 100})
			viols = append(viols, mon.Step(1, now.Add(time.Second), browser.State{
				Path:               tc.to,
				URL:                "http://example.test" + tc.to + "?page=2",
				TimeOrigin:         200,
				LastAction:         click,
				RecoveredOffOrigin: tc.recovered,
			})...)
			viols = append(viols, mon.Finish(1, now.Add(2*time.Second))...)
			if got := len(viols) > 0; got != tc.wantFail {
				t.Fatalf("prefix=%q %s->%s: got violations=%v (wantFail=%v)", tc.prefix, tc.from, tc.to, viols, tc.wantFail)
			}
		})
	}
}

func TestBrowserFormEdgeCasesAndDoubleRangeMedia(t *testing.T) {
	var gotRadio, gotCheckbox atomic.Value
	mux := http.NewServeMux()
	mux.HandleFunc("/favicon.ico", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			_ = r.ParseForm()
			gotRadio.Store(r.FormValue("plan"))
			if slices.Contains(r.Form["email_opt_in"], "1") {
				gotCheckbox.Store("1")
			} else {
				gotCheckbox.Store(r.FormValue("email_opt_in"))
			}
			http.Redirect(w, r, "/", http.StatusSeeOther)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(`<!doctype html><html><head><title>Forms</title><style>
			@media (400px <= width <= 900px) { body { margin: 0; } }
		</style></head><body><main>
			<form method="POST" action="/">
				<input type="hidden" name="email_opt_in" value="0">
				<input type="checkbox" name="email_opt_in" value="1">
				<input type="radio" name="plan" value="pro" required>
				<input type="radio" name="plan" value="team" required>
				<button type="submit">Save</button>
			</form>
			<form method="POST" action="https://evil.example/steal">
				<input name="secret">
				<button type="submit">OffOrigin</button>
			</form>
			<form method="POST" action="/" target="_blank">
				<input name="popup">
				<button type="submit">Popup</button>
			</form>
		</main></body></html>`))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	drv := browser.NewTestDriver(t, browser.Config{Origin: srv.URL + "/", SettleDelay: 15 * time.Millisecond})
	st, err := drv.Init(context.Background())
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	if len(st.FormTargets) != 1 || st.FormTargets[0].Label != "Save" {
		t.Fatalf("expected only same-origin non-blank Save form, got %+v", st.FormTargets)
	}
	if !slices.Contains(st.MediaWidths, 400) || !slices.Contains(st.MediaWidths, 900) {
		t.Fatalf("expected double-bounded CSS range [400, 900], got %v", st.MediaWidths)
	}
	if _, err := drv.Apply(context.Background(), browser.Action{Kind: browser.ActionSubmitForm, FormIndex: 0, FormValues: nil}); err != nil {
		t.Fatalf("Apply with nil FormValues failed: %v", err)
	}
	if _, err := drv.Apply(context.Background(), browser.Action{
		Kind:       browser.ActionSubmitForm,
		FormIndex:  0,
		FormValues: map[string]string{"plan": "team", "email_opt_in": "true"},
	}); err != nil {
		t.Fatalf("Apply radio+checkbox form failed: %v", err)
	}
	if gotRadio.Load() != "team" || gotCheckbox.Load() != "1" {
		t.Fatalf("unexpected form submission values: plan=%v email_opt_in=%v", gotRadio.Load(), gotCheckbox.Load())
	}
}

func TestBrowserAdversarialRound2Regressions(t *testing.T) {
	vpTree := browser.Viewports()(browser.State{ViewportWidth: 1024, ViewportHeight: 768, MediaWidths: []int{767, 768}})
	var widths []int
	vpTree.Filter(func(a browser.Action) bool {
		widths = append(widths, a.Width)
		return true
	})
	if !slices.Equal(widths, []int{766, 767, 768, 769}) {
		t.Fatalf("expected deduplicated viewport widths [766 767 768 769], got %v", widths)
	}

	mon := temporal.NewMonitor(browser.NoHardNavigation("/", "/"))
	now := time.Now()
	viols := mon.Step(0, now, browser.State{Path: "/", URL: "http://example.test/", TimeOrigin: 100})
	viols = append(viols, mon.Step(1, now.Add(time.Second), browser.State{
		Path: "/", URL: "http://example.test/", TimeOrigin: 200,
		LastAction: &browser.Action{Kind: browser.ActionClick, IsFormSubmit: true},
	})...)
	viols = append(viols, mon.Finish(1, now.Add(2*time.Second))...)
	if len(viols) != 0 {
		t.Fatalf("expected IsFormSubmit click to be exempt from NoHardNavigation, got %v", viols)
	}

	var submitted atomic.Value
	mux := http.NewServeMux()
	mux.HandleFunc("/favicon.ico", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) })
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			_ = r.ParseForm()
			submitted.Store(r.FormValue("title") + "|" + r.FormValue("at") + "|" + r.FormValue("mo") + "|" + r.FormValue("wk") + "|" + r.FormValue("hue"))
			http.Redirect(w, r, "/", http.StatusSeeOther)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(`<!doctype html><html><head><title>R2</title></head><body><main>
			<form method="POST" action="/">
				<fieldset id="title"><input name="title" required></fieldset>
				<input name="at" type="time" required>
				<input name="mo" type="month" required>
				<input name="wk" type="week" required>
				<input name="hue" type="color" required>
				<input name="vol" type="range" required>
				<input name="phone" type="tel" required>
				<input name="upload" type="file">
				<button type="submit">NativeSubmit</button>
			</form>
			<form method="POST" action="/" data-cui-spa>
				<input name="q">
				<button type="submit">SpaSubmit</button>
			</form>
			<form method="POST" action="https://evil.example/steal"><button type="submit">OffOriginBtn</button></form>
			<form method="POST" action="/logout"><button type="submit">LogoutBtn</button></form>
			<form method="POST" action="/" target="_blank"><button type="submit">BlankBtn</button></form>
			<fieldset disabled><button type="button">DisabledGroupBtn</button></fieldset>
			<button id="keybox" onkeydown="window.__lastKey = event.key + ':' + event.code">KeyTarget</button>
			<button id="prim" onclick="throw 'raw-string-boom'">ThrowPrim</button>
		</main></body></html>`))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	drv := browser.NewTestDriver(t, browser.Config{
		Origin:      srv.URL + "/",
		SettleDelay: 15 * time.Millisecond,
		Extractors:  map[string]string{"lastKey": `window.__lastKey || ''`},
	})
	st, err := drv.Init(context.Background())
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	assertRound2Targets(t, st)

	var formActs []browser.Action
	browser.SubmitForms()(st).Filter(func(a browser.Action) bool {
		formActs = append(formActs, a)
		return true
	})
	if len(formActs) == 0 {
		t.Fatal("expected SubmitForms actions")
	}
	if _, err := drv.Apply(context.Background(), formActs[0]); err != nil {
		t.Fatalf("Apply SubmitForms: %v", err)
	}
	gotSub, _ := submitted.Load().(string)
	if gotSub == "" || gotSub == "||||" {
		t.Fatalf("expected fieldset-shadowed title + HTML5 fields submitted, got %q", gotSub)
	}
	assertRound2KeyAndThrow(t, drv, st)
}

func assertRound2KeyAndThrow(t *testing.T, drv *browser.Driver, st browser.State) {
	t.Helper()
	var keyBtn, primBtn browser.Target
	for _, tgt := range st.ClickTargets {
		if tgt.Label == "KeyTarget" {
			keyBtn = tgt
		}
		if tgt.Label == "ThrowPrim" {
			primBtn = tgt
		}
	}
	if _, err := drv.Apply(context.Background(), browser.Action{Kind: browser.ActionClick, X: keyBtn.X, Y: keyBtn.Y}); err != nil {
		t.Fatalf("click KeyTarget: %v", err)
	}
	stKey, err := drv.Apply(context.Background(), browser.Action{Kind: browser.ActionKey, Key: " "})
	if err != nil {
		t.Fatalf("ActionKey Space: %v", err)
	}
	if stKey.Custom["lastKey"] != " :Space" {
		t.Fatalf("expected Space key event ' :Space', got %v", stKey.Custom["lastKey"])
	}
	stPrim, err := drv.Apply(context.Background(), browser.Action{Kind: browser.ActionClick, X: primBtn.X, Y: primBtn.Y})
	if err != nil {
		t.Fatalf("click ThrowPrim: %v", err)
	}
	if len(stPrim.UncaughtExceptions) == 0 || stPrim.UncaughtExceptions[0] != `"raw-string-boom"` {
		t.Fatalf("expected primitive throw captured, got %v", stPrim.UncaughtExceptions)
	}
}

func assertRound2Targets(t *testing.T, st browser.State) {
	t.Helper()
	var sawNative, sawSpa bool
	for _, tgt := range st.ClickTargets {
		switch tgt.Label {
		case "OffOriginBtn", "LogoutBtn", "BlankBtn", "DisabledGroupBtn", "upload":
			t.Fatalf("forbidden click target should be excluded: %+v", tgt)
		case "NativeSubmit":
			sawNative = true
			if !tgt.IsFormSubmit {
				t.Fatalf("expected NativeSubmit to have IsFormSubmit=true: %+v", tgt)
			}
		case "SpaSubmit":
			sawSpa = true
			if tgt.IsFormSubmit {
				t.Fatalf("expected SpaSubmit (data-cui-spa) to have IsFormSubmit=false: %+v", tgt)
			}
		}
	}
	if !sawNative || !sawSpa {
		t.Fatalf("expected both NativeSubmit and SpaSubmit in ClickTargets, got %+v", st.ClickTargets)
	}
}

func TestBrowserAdversarialRound3Regressions(t *testing.T) {
	mon := temporal.NewMonitor(browser.NoHardNavigation("/", "/"))
	now := time.Now()
	viols := mon.Step(0, now, browser.State{Path: "/", URL: "http://example.test/", TimeOrigin: 100})
	viols = append(viols, mon.Step(1, now.Add(time.Second), browser.State{
		Path: "/", URL: "http://example.test/", TimeOrigin: 200,
		LastAction: &browser.Action{Kind: browser.ActionSubmitForm, IsSPAForm: true},
	})...)
	viols = append(viols, mon.Finish(1, now.Add(2*time.Second))...)
	if len(viols) == 0 {
		t.Fatal("expected IsSPAForm ActionSubmitForm hard reload to violate NoHardNavigation")
	}

	releaseIframe := make(chan struct{})
	var picked atomic.Value
	mux := http.NewServeMux()
	mux.HandleFunc("/favicon.ico", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) })
	mux.HandleFunc("/slow-frame", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if f, ok := w.(http.Flusher); ok {
			_, _ = w.Write([]byte("<html><body>streaming"))
			f.Flush()
		}
		select {
		case <-releaseIframe:
		case <-r.Context().Done():
		}
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			_ = r.ParseForm()
			picked.Store(r.FormValue("customer_id") + ":" + r.FormValue("changed"))
			http.Redirect(w, r, "/", http.StatusSeeOther)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(`<!doctype html><html aria-busy="false"><head><title>R3</title></head><body><main>
			<button id="loadframe" onclick="const f=document.createElement('iframe'); f.src='/slow-frame'; document.body.appendChild(f);">LoadFrame</button>
			<button id="dlg" onclick="window.confirm('proceed?'); window.__confirmed = true;">AskConfirm</button>
			<form method="POST" action="/">
				<input type="hidden" name="changed" id="changed" value="0">
				<div data-hui-combobox data-hui-combobox-pick>
					<input type="hidden" name="customer_id" value="" data-hui-combobox-value oninput="document.getElementById('changed').value='1'">
					<input type="text" data-hui-combobox-input aria-required="true">
					<ul role="listbox" hidden>
						<li role="option" data-value="">None</li>
						<li role="option" data-value="cus_42" data-label="Acme">Acme</li>
					</ul>
				</div>
				<button type="submit">PickerSubmit</button>
			</form>
			<script>window.addEventListener('beforeunload', e => { e.preventDefault(); e.returnValue = ''; });</script>
		</main></body></html>`))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(releaseIframe) })

	drv := browser.NewTestDriver(t, browser.Config{
		Origin:      srv.URL + "/",
		SettleDelay: 15 * time.Millisecond,
		Extractors:  map[string]string{"confirmed": `!!window.__confirmed`},
	})
	st, err := drv.Init(context.Background())
	if err != nil {
		t.Fatalf("Init with aria-busy=false failed: %v", err)
	}
	assertRound3DialogAndPicker(t, drv, st, &picked)
	if err := drv.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, err := drv.Apply(context.Background(), browser.Action{Kind: browser.ActionWait}); err == nil {
		t.Fatal("expected Apply after Close to return an error")
	}
}

func assertRound3DialogAndPicker(t *testing.T, drv *browser.Driver, st browser.State, picked *atomic.Value) {
	t.Helper()
	var dlgBtn, frameBtn browser.Target
	for _, tgt := range st.ClickTargets {
		if tgt.Label == "PickerSubmit" {
			t.Fatalf("submit button with empty required ui.Picker must be skipped from ClickTargets: %+v", tgt)
		}
		if tgt.Label == "AskConfirm" {
			dlgBtn = tgt
		}
		if tgt.Label == "LoadFrame" {
			frameBtn = tgt
		}
	}
	if _, err := drv.Apply(context.Background(), browser.Action{Kind: browser.ActionClick, X: frameBtn.X, Y: frameBtn.Y}); err != nil {
		t.Fatalf("slow child iframe should not stall waitSettled: %v", err)
	}
	stDlg, err := drv.Apply(context.Background(), browser.Action{Kind: browser.ActionClick, X: dlgBtn.X, Y: dlgBtn.Y})
	if err != nil || stDlg.Custom["confirmed"] != true {
		t.Fatalf("expected confirm dialog auto-accepted, err=%v confirmed=%v", err, stDlg.Custom["confirmed"])
	}
	if _, err := drv.Apply(context.Background(), browser.Action{Kind: browser.ActionReload}); err != nil {
		t.Fatalf("ActionReload with beforeunload listener failed: %v", err)
	}
	var formActs []browser.Action
	browser.SubmitForms()(st).Filter(func(a browser.Action) bool {
		formActs = append(formActs, a)
		return true
	})
	if len(formActs) == 0 {
		t.Fatal("expected picker-only form to be discovered by SubmitForms")
	}
	if _, err := drv.Apply(context.Background(), formActs[0]); err != nil {
		t.Fatalf("Apply SubmitForms on picker form: %v", err)
	}
	if got, _ := picked.Load().(string); got != "cus_42:1" {
		t.Fatalf("expected picker to skip empty option and fire input event (cus_42:1), got %q", got)
	}
}

func assertBrowserPureGeneratorsAndSummary(t *testing.T) {
	t.Helper()
	if s := browser.SummarizeTrace(temporal.Trace[browser.State, browser.Action]{}); s.Paths != 0 || s.Forms != 0 {
		t.Fatalf("empty SummarizeTrace = %+v", s)
	}
	sub := browser.Action{Kind: browser.ActionSubmitForm}
	sum := browser.SummarizeTrace(temporal.Trace[browser.State, browser.Action]{
		Steps: []temporal.Step[browser.State, browser.Action]{
			{State: browser.State{Path: "/a", JSEventListeners: 5, LiveDOMNodes: 20}},
			{Action: &sub, State: browser.State{Path: "/b", FormDispatched: true, JSEventListeners: 9, LiveDOMNodes: 42}},
			{Action: &sub, State: browser.State{Path: "/b", FormDispatched: false}},
		},
	})
	if sum.Paths != 2 || sum.Forms != 1 || sum.MaxListeners != 9 || sum.MaxLiveDOM != 42 {
		t.Fatalf("unexpected SummarizeTrace = %+v", sum)
	}
	var scrollActs []browser.Action
	browser.Scroll()(browser.State{ScrollHeight: 2000, ViewportHeight: 600, ViewportWidth: 800, ScrollY: 300}).Filter(func(a browser.Action) bool {
		scrollActs = append(scrollActs, a)
		return true
	})
	if len(scrollActs) != 2 {
		t.Fatalf("expected scroll down + up actions, got %+v", scrollActs)
	}
	allFields := []browser.FormField{
		{Name: "user_email", Type: "text"}, {Name: "total_amount", Type: "text"}, {Name: "hook_url", Type: "text"}, {Name: "note", Type: "text"},
		{Name: "em", Type: "email"}, {Name: "d", Type: "date"}, {Name: "dt", Type: "datetime-local"}, {Name: "tm", Type: "time"},
		{Name: "mo", Type: "month"}, {Name: "wk", Type: "week"}, {Name: "cl", Type: "color"}, {Name: "rg", Type: "range"},
		{Name: "ph", Type: "tel"}, {Name: "nm", Type: "number"}, {Name: "ur", Type: "url"}, {Name: "pw", Type: "password"},
		{Name: "cb", Type: "checkbox"}, {Name: "rd", Type: "radio"},
	}
	var formActs []browser.Action
	browser.SubmitForms()(browser.State{FormTargets: []browser.FormTarget{{Index: 0, Label: "All", Fields: allFields}}}).Filter(func(a browser.Action) bool {
		formActs = append(formActs, a)
		return true
	})
	if len(formActs) != 2 || len(formActs[0].FormValues) != len(allFields) || len(formActs[1].FormValues) != len(allFields) {
		t.Fatalf("expected valid + hostile payloads for all %d fields, got %d actions", len(allFields), len(formActs))
	}
	if _, err := browser.NewDriver(browser.Config{}); err == nil {
		t.Fatal("expected error for empty Origin")
	}
	if _, err := browser.NewDriver(browser.Config{Origin: "://bad"}); err == nil {
		t.Fatal("expected error for malformed Origin")
	}
}

func TestBrowserActionsCookiesAndRecovery(t *testing.T) {
	assertBrowserPureGeneratorsAndSummary(t)

	offSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(`<!doctype html><html><head><title>Off</title></head><body>external</body></html>`))
	}))
	t.Cleanup(offSrv.Close)

	mux := http.NewServeMux()
	mux.HandleFunc("/base", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(`<!doctype html><html><head><title>Base</title><base href="https://other.example/"></head><body>
			<form method="POST" action="/save"><input name="x"><button type="submit">BaseOff</button></form>
		</body></html>`))
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(`<!doctype html><html><head><title>Cov</title></head><body style="height:2400px">
			<input id="box" type="text">
			<button id="jump" onclick="window.location.href='` + offSrv.URL + `/'">JumpOff</button>
		</body></html>`))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	drv := browser.NewTestDriver(t, browser.Config{
		Origin:      srv.URL + "/",
		SettleDelay: 10 * time.Millisecond,
		Extractors:  map[string]string{"cookies": `document.cookie`},
		Cookies: []*http.Cookie{
			{Name: "c1", Value: "1", SameSite: http.SameSiteStrictMode, Expires: time.Now().Add(time.Hour)},
			{Name: "c2", Value: "2", SameSite: http.SameSiteLaxMode, MaxAge: math.MaxInt},
			{Name: "c3", Value: "3", SameSite: http.SameSiteNoneMode, MaxAge: 60},
		},
	})
	st, err := drv.Init(context.Background())
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	if ck, _ := st.Custom["cookies"].(string); !strings.Contains(ck, "c1=1") || !strings.Contains(ck, "c2=2") {
		t.Fatalf("expected non-overflowed c1 and c2 cookies active, got %q", ck)
	}
	assertOffOriginRecovery(t, drv, st)
	actions := []browser.Action{
		{Kind: browser.ActionHover, X: 20, Y: 20},
		{Kind: browser.ActionType, Text: "hi"},
		{Kind: browser.ActionScroll, X: 200, Y: 200, DeltaY: 320},
	}
	for _, k := range []string{"Enter", "Escape", "Tab", "Backspace", "ArrowLeft", "ArrowUp", "ArrowRight", "ArrowDown", "Delete", "Home", "End", "a"} {
		actions = append(actions, browser.Action{Kind: browser.ActionKey, Key: k})
	}
	for _, act := range actions {
		if _, err := drv.Apply(context.Background(), act); err != nil {
			t.Fatalf("Apply %+v: %v", act, err)
		}
	}
	owned, err := browser.NewDriver(browser.Config{Origin: srv.URL + "/base", SettleDelay: 10 * time.Millisecond})
	if err != nil {
		t.Fatalf("NewDriver (self-owned): %v", err)
	}
	defer func() { _ = owned.Close() }()
	baseSt, err := owned.Init(context.Background())
	if err != nil {
		t.Fatalf("owned Init: %v", err)
	}
	if len(baseSt.FormTargets) != 0 || slices.ContainsFunc(baseSt.ClickTargets, func(tgt browser.Target) bool { return tgt.Label == "BaseOff" }) {
		t.Fatalf("expected <base href=other.example> form excluded from both discovery paths, got forms=%+v clicks=%+v", baseSt.FormTargets, baseSt.ClickTargets)
	}
}

func assertOffOriginRecovery(t *testing.T, drv *browser.Driver, st browser.State) {
	t.Helper()
	var matches []browser.Target
	for _, tgt := range st.ClickTargets {
		if tgt.Label == "JumpOff" {
			matches = append(matches, tgt)
		}
	}
	if len(matches) != 1 {
		t.Fatalf("expected exactly 1 JumpOff button in ClickTargets, got %d (%+v)", len(matches), st.ClickTargets)
	}
	rec, err := drv.Apply(context.Background(), browser.Action{Kind: browser.ActionClick, X: matches[0].X, Y: matches[0].Y})
	if err != nil || !rec.RecoveredOffOrigin {
		t.Fatalf("expected off-origin recovery, err=%v recovered=%v", err, rec.RecoveredOffOrigin)
	}
}

func TestGoFastrDefaultsLimits(t *testing.T) {
	props := browser.GoFastrDefaults()
	now := time.Now()
	base := browser.State{
		Path:             "/",
		ContentType:      "text/html",
		Title:            "OK",
		ViewportWidth:    1024,
		OverflowPx:       2,
		JSEventListeners: 2999,
		LiveDOMNodes:     9999,
	}
	if viols := temporal.NewMonitor(props...).Step(0, now, base); len(viols) != 0 {
		t.Fatalf("expected GoFastrDefaults to pass at (overflow=2, listeners=2999, dom=9999), got %v", viols)
	}
	cases := []struct {
		want string
		edit func(*browser.State)
	}{
		{"no-horizontal-overflow", func(s *browser.State) { s.OverflowPx = 3 }},
		{"bounded-event-listeners", func(s *browser.State) { s.JSEventListeners = 3000 }},
		{"bounded-live-dom-nodes", func(s *browser.State) { s.LiveDOMNodes = 10000 }},
	}
	for _, tc := range cases {
		st := base
		tc.edit(&st)
		viols := temporal.NewMonitor(props...).Step(0, now, st)
		if len(viols) != 1 || viols[0].Property != tc.want {
			t.Fatalf("%s: expected single violation, got %v", tc.want, viols)
		}
	}
}
