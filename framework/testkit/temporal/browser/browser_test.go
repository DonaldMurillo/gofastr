package browser_test

import (
	"context"
	"net/http"
	"net/http/httptest"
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
}

