//gofastr:test-reads framework/testkit/axetest/testdata/axe.min.js

package axetest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/framework/axecov"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

func TestAxeMinJSGzipParity(t *testing.T) {
	want, err := os.ReadFile("testdata/axe.min.js")
	if err != nil {
		t.Fatalf("read testdata/axe.min.js: %v", err)
	}
	got := axeMinJS()
	if got != string(want) {
		t.Fatalf("testdata/axe.min.js.gz differs from testdata/axe.min.js (got %d B, want %d B); run `go generate ./framework/testkit/axetest`", len(got), len(want))
	}
}

// schemeFixture serves one page whose .trap paragraph fails color
// contrast only under the scheme named by `only`, and counts how many
// times the page itself was requested. head is extra markup for <head>.
func schemeFixture(t *testing.T, only, head string) (url string, loads *atomic.Int32) {
	t.Helper()
	loads = new(atomic.Int32)
	page := fmt.Sprintf(`<!doctype html><html lang="en"><head><title>scheme fixture</title>
<meta name="color-scheme" content="light">
<style>
body { background: #fff; color: #000; }
[data-color-scheme="dark"] body { background: #000; color: #fff; }
[data-color-scheme=%q] .trap { color: %s; }
</style>%s</head><body><main><h1>Fixture</h1>
<p class="trap">Readable in one scheme only.</p><p>One.</p><p>Two.</p><p>Three.</p>
</main></body></html>`, only, map[string]string{"dark": "#111", "light": "#eee"}[only], head)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		loads.Add(1)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, page)
	}))
	t.Cleanup(srv.Close)
	return srv.URL + "/", loads
}

// ScanSchemes loads a page once and still audits every scheme: a
// contrast failure that exists only in dark, or only in light, must
// surface tagged with that scheme and no other.
func TestScanSchemesCatchesSchemeOnlyViolations(t *testing.T) {
	if testing.Short() {
		t.Skip("axe e2e: -short")
	}
	browser := NewBrowser(t)
	for _, only := range Schemes {
		t.Run(only+"-only", func(t *testing.T) { scanSchemesCatchesOnly(t, browser, only) })
	}
}

// scanSchemesCatchesOnly scans a fixture that fails contrast under the
// scheme only, and checks every scheme ran on one load and only that
// one failed.
func scanSchemesCatchesOnly(t *testing.T, browser context.Context, only string) {
	url, loads := schemeFixture(t, only, "")
	ctx, cancel := NewTab(t, browser)
	defer cancel()
	if err := chromedp.Do(ctx, chromedp.Navigate(url), WaitReady()); err != nil {
		t.Fatalf("load fixture: %v", err)
	}
	vs, err := ScanSchemes(ctx, Schemes, nil)
	if err != nil {
		t.Fatalf("ScanSchemes: %v", err)
	}
	var got []string
	for _, v := range vs {
		if v.ID == "color-contrast" {
			got = append(got, v.Scheme)
		}
	}
	if len(got) != 1 || got[0] != only {
		t.Errorf("color-contrast violations by scheme = %v, want exactly [%s]", got, only)
	}
	if n := loads.Load(); n != 1 {
		t.Errorf("fixture page requested %d times, want 1 (one load for every scheme)", n)
	}
}

// An empty scheme list scans nothing, so it is an error, never a pass.
func TestScanSchemesRefusesNoSchemes(t *testing.T) {
	vs, err := ScanSchemes(context.Background(), nil, nil)
	if err == nil {
		t.Fatalf("ScanSchemes with no schemes passed with %d violations; it scanned nothing", len(vs))
	}
}

// A window.axe the page defined itself is never the engine that audits
// it: a stub answering "no violations" must not turn a failing page into
// a pass.
func TestScanIgnoresAPageDefinedAxe(t *testing.T) {
	if testing.Short() {
		t.Skip("axe e2e: -short")
	}
	url, _ := schemeFixture(t, "dark",
		`<script>window.axe = {run: async () => ({violations: []})};</script>`)
	ctx, cancel := NewTab(t, NewBrowser(t))
	defer cancel()
	if err := chromedp.Do(ctx, chromedp.Navigate(url), WaitReady()); err != nil {
		t.Fatalf("load fixture: %v", err)
	}
	vs, err := ScanSchemes(ctx, Schemes, nil)
	if err != nil {
		t.Fatalf("ScanSchemes: %v", err)
	}
	var dark bool
	for _, v := range vs {
		dark = dark || v.ID == "color-contrast" && v.Scheme == "dark"
	}
	if !dark {
		t.Errorf("the page's own window.axe stub hid the dark color-contrast violation: got %v", vs)
	}
}

// A rule that throws checks nothing, so it is an error, never a pass.
// Mixing two achromatic colors in oklch leaves the hue powerless, and
// Chrome serialises the result as oklch(L C none), which axe-core cannot
// parse: color-contrast throws and lands in axe's incomplete list. The
// docs site's header carried exactly this background, which silenced
// color-contrast on every page it rendered on.
func TestScanFailsOnACrashedRule(t *testing.T) {
	if testing.Short() {
		t.Skip("axe e2e: -short")
	}
	url, _ := schemeFixture(t, "dark",
		`<style>main { background: color-mix(in oklch, #000 14%, #fff); }</style>`)
	ctx, cancel := NewTab(t, NewBrowser(t))
	defer cancel()
	if err := chromedp.Do(ctx, chromedp.Navigate(url), WaitReady()); err != nil {
		t.Fatalf("load fixture: %v", err)
	}
	vs, err := ScanSchemes(ctx, Schemes, nil)
	if err == nil {
		t.Fatalf("ScanSchemes passed with %d violations while color-contrast could not parse the page's colors", len(vs))
	}
	if !strings.Contains(err.Error(), "color-contrast crashed") {
		t.Errorf("error = %v, want it to name the crashed color-contrast rule", err)
	}

	// Allowlisting the rule is the caller saying it does not apply, so
	// its crash is not an error either.
	if _, err := ScanSchemes(ctx, Schemes, map[string]string{"color-contrast": "fixture"}); err != nil {
		t.Errorf("ScanSchemes with color-contrast allowlisted: %v", err)
	}
}

// WaitReady names the unmet condition instead of hanging: a runtime
// module script that never registers keeps the page unready until the
// bound, and the error says which module.
func TestWaitReadyNamesAnUnregisteredModule(t *testing.T) {
	if testing.Short() {
		t.Skip("axe e2e: -short")
	}
	defer func(d time.Duration) { readyTimeout = d }(readyTimeout)
	readyTimeout = 1500 * time.Millisecond
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprint(w, `<!doctype html><html lang="en"><head><title>ready</title>
<script>window.__gofastr = {loadedModules: {kept: true}};</script>
<script src="/__gofastr/runtime/kept.js"></script>
<script src="/__gofastr/runtime/ghost.js"></script>
</head><body><main><p>ready fixture</p></main></body></html>`)
		case "/__gofastr/runtime/kept.js", "/__gofastr/runtime/ghost.js":
			w.Header().Set("Content-Type", "text/javascript")
			fmt.Fprint(w, "/* loads, registers nothing itself */")
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	ctx, cancel := NewTab(t, NewBrowser(t))
	defer cancel()
	start := time.Now()
	err := chromedp.Do(ctx, chromedp.Navigate(srv.URL+"/"), WaitReady())
	if err == nil {
		t.Fatal("WaitReady passed on a page whose ghost module never registered")
	}
	if !strings.Contains(err.Error(), "runtime module ghost has not registered") {
		t.Errorf("WaitReady error does not name the module: %v", err)
	}
	if took := time.Since(start); took > 10*time.Second {
		t.Errorf("WaitReady took %s to give up; the bound is %s", took, readyTimeout)
	}
}

func TestSweepAxeRulesJSKeepsDefaultsAndForcesOverrides(t *testing.T) {
	if got := axeRulesJS(scanConfig{}); got != "{}" {
		t.Errorf("no options = %s, want {}", got)
	}
	var cfg scanConfig
	for _, opt := range []ScanOption{WithEnabledRules("target-size"), WithDisabledRules("region")} {
		opt(&cfg)
	}
	got := axeRulesJS(cfg)
	want := `{ "target-size": { enabled: true }, "region": { enabled: false } }`
	if got != want {
		t.Errorf("rules = %s, want %s", got, want)
	}
}

func TestSweepFilteredErrorfDropsNodeEventNoise(t *testing.T) {
	var buf bytes.Buffer
	prev, flags := log.Writer(), log.Flags()
	log.SetOutput(&buf)
	log.SetFlags(0)
	defer func() { log.SetOutput(prev); log.SetFlags(flags) }()
	filteredErrorf("unhandled node event %s", "*dom.EventAdoptedStyleSheetsModified")
	filteredErrorf("could not %s", "dial")
	if got := buf.String(); got != "ERROR: could not dial\n" {
		t.Errorf("logged %q, want only the real error", got)
	}
}

func TestSweepNewBrowserContextStartsTheBrowserEagerly(t *testing.T) {
	parent, cancel := context.WithCancel(context.Background())
	cancel()
	if _, done, err := NewBrowserContext(parent); err == nil {
		done()
		t.Fatal("NewBrowserContext on a cancelled context returned no error; the browser was not started")
	}
}

func TestNewBrowserContextUsesBrowserPathOverride(t *testing.T) {
	// An invalid executable makes the launch error identify the chosen path
	// without requiring an installed browser.
	path := filepath.Join(t.TempDir(), "custom-browser.exe")
	if err := os.WriteFile(path, []byte("invalid executable"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOFASTR_BROWSER_PATH", path)
	_, cancel, err := NewBrowserContext(t.Context())
	if err == nil {
		cancel()
		t.Fatal("started a different browser despite GOFASTR_BROWSER_PATH")
	}
	var startErr *os.PathError
	if !errors.As(err, &startErr) || startErr.Path != path {
		t.Fatalf("expected launch error for %q, got %v", path, err)
	}
}

func sweepServe(t *testing.T, csp string, pages map[string]string) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := pages[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		if strings.HasSuffix(r.URL.Path, ".css") {
			w.Header().Set("Content-Type", "text/css")
		} else {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
		}
		if csp != "" {
			w.Header().Set("Content-Security-Policy", csp)
		}
		fmt.Fprint(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func sweepLoad(t *testing.T, url string) (ctxDone func(), run func(...chromedp.Action[chromedp.Void]) error) {
	t.Helper()
	ctx, cancel := NewTab(t, NewBrowser(t))
	if err := chromedp.Do(ctx, chromedp.Navigate(url), WaitReady()); err != nil {
		cancel()
		t.Fatalf("load %s: %v", url, err)
	}
	return cancel, func(a ...chromedp.Action[chromedp.Void]) error { return chromedp.Do(ctx, a...) }
}

func TestSweepScanRefusesABlankPage(t *testing.T) {
	if testing.Short() {
		t.Skip("axe e2e: -short")
	}
	base := sweepServe(t, "", map[string]string{"/": `<!doctype html><html lang="en"><head><title>blank</title></head><body><p>x</p></body></html>`})
	ctx, cancel := NewTab(t, NewBrowser(t))
	defer cancel()
	if err := chromedp.Do(ctx, chromedp.Navigate(base+"/"), WaitReady()); err != nil {
		t.Fatal(err)
	}
	if vs, err := Scan(ctx, "light", nil); err == nil || !strings.Contains(err.Error(), "vacuous") {
		t.Fatalf("Scan of a one-element page = %v, %v; want the vacuous-pass refusal", vs, err)
	}
}

func TestSweepScanDropsAllowlistedViolations(t *testing.T) {
	if testing.Short() {
		t.Skip("axe e2e: -short")
	}
	url, _ := schemeFixture(t, "dark", "")
	ctx, cancel := NewTab(t, NewBrowser(t))
	defer cancel()
	if err := chromedp.Do(ctx, chromedp.Navigate(url), WaitReady()); err != nil {
		t.Fatal(err)
	}
	vs, err := ScanSchemes(ctx, Schemes, map[string]string{"color-contrast": "fixture"})
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range vs {
		if v.ID == "color-contrast" {
			t.Errorf("allowlisted color-contrast still reported under %s", v.Scheme)
		}
	}
}

func TestSweepScanRecordsCoverageUnlessDisabled(t *testing.T) {
	if testing.Short() {
		t.Skip("axe e2e: -short")
	}
	t.Setenv("GOFASTR_AXE_COVERAGE", "1")
	url, _ := schemeFixture(t, "dark", "")
	browser := NewBrowser(t)
	t.Run("recorded", func(t *testing.T) {
		m, err := axecov.Read(scanLightIntoTempDir(t, browser, url))
		if err != nil {
			t.Fatal(err)
		}
		if got := m.Pages["/"]; len(got) != 1 || got[0] != "light" {
			t.Errorf("manifest pages = %v, want / scanned under light", m.Pages)
		}
	})
	t.Run("unwritable", func(t *testing.T) { scanSurvivesUnwritableCoverage(t, browser, url) })
	t.Run("option names the directory", func(t *testing.T) {
		own := t.TempDir()
		shared := scanLightIntoTempDir(t, browser, url, WithCoverageDir(own))
		if _, err := axecov.Read(shared); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("WithCoverageDir still wrote to the shared directory (err %v)", err)
		}
		if m, err := axecov.Read(own); err != nil || len(m.Pages["/"]) != 1 {
			t.Errorf("manifest in the named directory = %+v, %v; want / scanned once", m, err)
		}
	})
	t.Run("disabled", func(t *testing.T) {
		t.Setenv("GOFASTR_AXE_COVERAGE", "0")
		if _, err := axecov.Read(scanLightIntoTempDir(t, browser, url)); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("GOFASTR_AXE_COVERAGE=0 still wrote a manifest (err %v)", err)
		}
	})
}

// scanLightIntoTempDir scans url under light with the coverage
// directory set to a fresh temp dir, and returns that dir.
func scanLightIntoTempDir(t *testing.T, browser context.Context, url string, opts ...ScanOption) string {
	dir := t.TempDir()
	t.Setenv("GOFASTR_AXE_COVERAGE_DIR", dir)
	ctx, cancel := NewTab(t, browser)
	defer cancel()
	if err := chromedp.Do(ctx, chromedp.Navigate(url), WaitReady(), Prepare("light")); err != nil {
		t.Fatal(err)
	}
	if _, err := Scan(ctx, "light", nil, opts...); err != nil {
		t.Fatal(err)
	}
	return dir
}

func scanSurvivesUnwritableCoverage(t *testing.T, browser context.Context, url string) {
	ctx, cancel := NewTab(t, browser)
	defer cancel()
	t.Setenv("GOFASTR_AXE_COVERAGE_DIR", "/dev/null/axe")
	if err := chromedp.Do(ctx, chromedp.Navigate(url), WaitReady(), Prepare("light")); err != nil {
		t.Fatal(err)
	}
	if _, err := Scan(ctx, "light", nil); err != nil {
		t.Errorf("a coverage directory that cannot be written failed the scan: %v", err)
	}
}

func TestSweepPrepareFreezesTransitionsUnderCSP(t *testing.T) {
	if testing.Short() {
		t.Skip("axe e2e: -short")
	}
	base := sweepServe(t, "default-src 'self'", map[string]string{
		"/":      `<!doctype html><html lang="en"><head><title>csp</title><link rel="stylesheet" href="/s.css"></head><body><main><p>CSP fixture</p></main></body></html>`,
		"/s.css": `body { transition: color 5s; }`,
	})
	done, run := sweepLoad(t, base+"/")
	defer done()
	var got struct {
		Duration string `json:"duration"`
		Meta     string `json:"meta"`
	}
	if err := run(Prepare("dark"), chromedptest.EvalInto(`({
		duration: getComputedStyle(document.body).transitionDuration,
		meta: (document.querySelector('meta[name="color-scheme"]') || {content: ''}).content
	})`, &got)); err != nil {
		t.Fatal(err)
	}
	if got.Duration != "0s" {
		t.Errorf("transition-duration under a default-src 'self' CSP = %q, want 0s", got.Duration)
	}
	if got.Meta != "dark" {
		t.Errorf("<meta name=color-scheme> = %q, want the fallback to create it with dark", got.Meta)
	}
}

func TestSweepPreparePrefersTheSchemeBootstrap(t *testing.T) {
	if testing.Short() {
		t.Skip("axe e2e: -short")
	}
	base := sweepServe(t, "", map[string]string{"/": `<!doctype html><html lang="en"><head><title>boot</title>
<meta name="color-scheme" content="light">
<script>window.__gofastr_colorScheme = {set(m) {
  window.__setCalls = (window.__setCalls || 0) + 1;
  document.documentElement.setAttribute('data-color-scheme', m);
  document.querySelector('meta[name="color-scheme"]').setAttribute('content', m);
}};</script></head><body><main><p>bootstrap fixture</p></main></body></html>`})
	done, run := sweepLoad(t, base+"/")
	defer done()
	var calls int
	if err := run(Prepare("dark"), chromedptest.EvalInto(`window.__setCalls || 0`, &calls)); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Errorf("__gofastr_colorScheme.set called %d times, want 1", calls)
	}
}

func TestCoverageBatchAndPreloadScript(t *testing.T) {
	t.Setenv("GOFASTR_AXE_COVERAGE", "1")
	if !strings.Contains(PreloadScript(), "__axetestEngine = window.axe") {
		t.Fatal("PreloadScript missing __axetestEngine marker")
	}
	dir := t.TempDir()
	batch := NewCoverageBatch(dir)
	batch.Record("http://127.0.0.1:8080/docs?x=1", "dark")
	batch.Record("http://127.0.0.1:8080/docs", "light")
	if _, err := axecov.Read(dir); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("manifest written before Flush: %v", err)
	}
	if err := batch.Flush(); err != nil {
		t.Fatalf("Flush: %v", err)
	}
	m, err := axecov.Read(dir)
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if got := m.Pages["/docs"]; len(got) != 2 || got[0] != "dark" || got[1] != "light" {
		t.Fatalf("flushed /docs schemes = %v, want [dark light]", got)
	}
	// If Flush fails (target path is a regular file), buffered entries remain for retry.
	blocker := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	retry := NewCoverageBatch(blocker)
	retry.Record("/retry", "dark")
	if err := retry.Flush(); err == nil {
		t.Fatal("expected Flush to fail when target dir is a regular file")
	}
	if err := os.Remove(blocker); err != nil {
		t.Fatal(err)
	}
	if err := retry.Flush(); err != nil {
		t.Fatalf("retry Flush: %v", err)
	}
	rm, err := axecov.Read(blocker)
	if err != nil {
		t.Fatalf("Read after retry: %v", err)
	}
	if got := rm.Pages["/retry"]; len(got) != 1 || got[0] != "dark" {
		t.Fatalf("retried /retry schemes = %v, want [dark]", got)
	}
	// Empty flush and GOFASTR_AXE_COVERAGE=0 flush are no-ops; WithCoverageBatch routes Scan into the batch.
	if err := retry.Flush(); err != nil {
		t.Fatalf("empty Flush: %v", err)
	}
	t.Setenv("GOFASTR_AXE_COVERAGE", "0")
	retry.Record("/ignored", "light")
	if err := retry.Flush(); err != nil {
		t.Fatalf("disabled Flush: %v", err)
	}
	t.Setenv("GOFASTR_AXE_COVERAGE", "1")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`<!doctype html><html lang="en"><head><title>t</title></head><body><main><h1>Hi</h1><p>a</p><p>b</p><p>c</p><p>d</p></main></body></html>`))
	}))
	defer srv.Close()
	scanDir := t.TempDir()
	scanBatch := NewCoverageBatch(scanDir)
	done, run := sweepLoad(t, srv.URL+"/batched")
	defer done()
	if err := run(chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
		_, err := Scan(ctx, "light", nil, WithCoverageBatch(scanBatch))
		return err
	})); err != nil {
		t.Fatalf("Scan with batch: %v", err)
	}
	if err := scanBatch.Flush(); err != nil {
		t.Fatalf("scanBatch.Flush: %v", err)
	}
	sm, err := axecov.Read(scanDir)
	if err != nil {
		t.Fatalf("Read scanDir: %v", err)
	}
	if got := sm.Pages["/batched"]; len(got) != 1 || got[0] != "light" {
		t.Fatalf("batched /batched schemes = %v, want [light]", got)
	}
}
