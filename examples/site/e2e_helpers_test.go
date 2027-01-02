package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	cdplog "github.com/chromedp/cdproto/log"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/testkit/axetest"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

var (
	sharedSiteAppOnce sync.Once
	sharedSiteAppInst *framework.App
	sharedSiteAppErr  error

	sharedSiteSrvOnce sync.Once
	sharedSiteSrvInst *httptest.Server
)

func TestMain(m *testing.M) {
	code := m.Run()
	if sharedSiteSrvInst != nil {
		sharedSiteSrvInst.Close()
	}
	if sharedSiteAppInst != nil {
		_ = sharedSiteAppInst.Shutdown(context.Background())
	}
	os.Exit(code)
}

func hasSiteServerOverride() bool {
	return os.Getenv("SITE_ANALYTICS_FAKE") != "" ||
		os.Getenv("GOFASTR_RADIO_BASE_URL") != "" ||
		siteOrigin != ""
}

func sharedSiteApp(t *testing.T) *framework.App {
	t.Helper()
	if hasSiteServerOverride() {
		return newTestApp(t)
	}
	sharedSiteAppOnce.Do(func() {
		app := setupServer()
		if err := app.InitPlugins(); err != nil {
			_ = app.Shutdown(context.Background())
			sharedSiteAppErr = err
			return
		}
		sharedSiteAppInst = app
	})
	if sharedSiteAppErr != nil {
		t.Fatal(sharedSiteAppErr)
	}
	return sharedSiteAppInst
}

func skipShort(t *testing.T) {
	t.Helper()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
}

func newTestApp(t *testing.T) *framework.App {
	t.Helper()
	app := setupServer()
	t.Cleanup(func() { _ = app.Shutdown(context.Background()) })
	if err := app.InitPlugins(); err != nil {
		t.Fatal(err)
	}
	return app
}

func appServe(app *framework.App, method, target string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(method, target, nil)
	req.Host = "localhost:8083"
	app.Router().ServeHTTP(rec, req)
	return rec
}

func appBody(t *testing.T, app *framework.App, target string) string {
	t.Helper()
	rec := appServe(app, http.MethodGet, target)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s: got %d, want 200", target, rec.Code)
	}
	return rec.Body.String()
}

func serve(t *testing.T, method, target string) *httptest.ResponseRecorder {
	t.Helper()
	return appServe(sharedSiteApp(t), method, target)
}

func body(t *testing.T, target string) string {
	t.Helper()
	return appBody(t, sharedSiteApp(t), target)
}

func mustContain(t *testing.T, label, hay string, needles ...string) {
	t.Helper()
	for _, n := range needles {
		if !strings.Contains(hay, n) {
			t.Errorf("%s: missing %q", label, n)
		}
	}
}

func mustNotContain(t *testing.T, label, hay string, needles ...string) {
	t.Helper()
	for _, n := range needles {
		if strings.Contains(hay, n) {
			t.Errorf("%s: unexpected %q", label, n)
		}
	}
}

func siteE2EServer(t *testing.T) string {
	t.Helper()
	if hasSiteServerOverride() {
		srv := httptest.NewServer(newTestApp(t).Router())
		t.Cleanup(srv.Close)
		return srv.URL
	}
	app := sharedSiteApp(t)
	sharedSiteSrvOnce.Do(func() {
		sharedSiteSrvInst = httptest.NewServer(app.Router())
	})
	return sharedSiteSrvInst.URL
}

func siteBrowserCtx(t *testing.T) context.Context {
	t.Helper()
	return siteBrowserCtxSize(t, 1280, 800)
}

func siteBrowserCtxSize(t *testing.T, w, h int) context.Context {
	t.Helper()
	return chromedptest.Context(t, chromedptest.WindowSize(w, h), chromedptest.Timeout(45*time.Second), chromedptest.Reusable())
}

func freshSiteBrowserCtx(t *testing.T) context.Context {
	t.Helper()
	return chromedptest.Context(t, chromedptest.WindowSize(1280, 800), chromedptest.Timeout(45*time.Second))
}

func e2eVisit(t *testing.T, path string, actions ...chromedp.Action[chromedp.Void]) (context.Context, string) {
	t.Helper()
	return e2eVisitSize(t, 1280, 800, path, actions...)
}

func e2eVisitSize(t *testing.T, w, h int, path string, actions ...chromedp.Action[chromedp.Void]) (context.Context, string) {
	t.Helper()
	base := siteE2EServer(t)
	ctx := siteBrowserCtxSize(t, w, h)
	all := make([]chromedp.Action[chromedp.Void], 0, len(actions)+3)
	all = append(all, chromedp.Navigate(base+path), chromedp.WaitReady(chromedp.CSS("body")), pageReady())
	all = append(all, actions...)
	mustDo(t, ctx, all...)
	return ctx, base
}

func e2eRunVP(t *testing.T, base string, w, h int64, path string, actions ...chromedp.Action[chromedp.Void]) {
	t.Helper()
	ctx := siteBrowserCtx(t)
	all := make([]chromedp.Action[chromedp.Void], 0, len(actions)+3)
	all = append(all, chromedp.EmulateViewport(w, h), chromedp.Navigate(base+path), pageReady())
	all = append(all, actions...)
	mustDo(t, ctx, all...)
}

func mustDo(t *testing.T, ctx context.Context, actions ...chromedp.Action[chromedp.Void]) {
	t.Helper()
	chromedptest.MustDo(t, ctx, actions...)
}

func evalInto[T any](t *testing.T, ctx context.Context, js string) T {
	t.Helper()
	var out T
	chromedptest.MustDof(t, ctx, fmt.Sprintf("eval %s", js), chromedptest.EvalInto(js, &out))
	return out
}

func evalStr(t *testing.T, ctx context.Context, js string) string {
	t.Helper()
	return evalInto[string](t, ctx, js)
}
func evalInt(t *testing.T, ctx context.Context, js string) int {
	t.Helper()
	return evalInto[int](t, ctx, js)
}
func evalBool(t *testing.T, ctx context.Context, js string) bool {
	t.Helper()
	return evalInto[bool](t, ctx, js)
}
func evalFloat(t *testing.T, ctx context.Context, js string) float64 {
	t.Helper()
	return evalInto[float64](t, ctx, js)
}
func evalVoid(js string) chromedp.Action[chromedp.Void]  { return chromedp.Evaluate[chromedp.Void](js) }
func clickCSS(sel string) chromedp.Action[chromedp.Void] { return chromedp.Click(chromedp.CSS(sel)) }
func clickID(id string) chromedp.Action[chromedp.Void]   { return chromedp.Click(chromedp.ID(id)) }
func focusCSS(sel string) chromedp.Action[chromedp.Void] { return chromedp.Focus(chromedp.CSS(sel)) }
func focusID(id string) chromedp.Action[chromedp.Void]   { return chromedp.Focus(chromedp.ID(id)) }
func sendCSS(sel, v string) chromedp.Action[chromedp.Void] {
	return chromedp.SendKeys(chromedp.CSS(sel), v)
}
func sendID(id, v string) chromedp.Action[chromedp.Void] {
	return chromedp.SendKeys(chromedp.ID(id), v)
}
func setID(id, v string) chromedp.Action[chromedp.Void] { return chromedp.SetValue(chromedp.ID(id), v) }
func setCSS(sel, v string) chromedp.Action[chromedp.Void] {
	return chromedp.SetValue(chromedp.CSS(sel), v)
}

func setVal(id, val string) chromedp.Action[chromedp.Void] {
	raw, _ := json.Marshal(val)
	return evalVoid(fmt.Sprintf(`(() => { const el = document.getElementById(%q); el.value = %s; el.dispatchEvent(new Event('input', { bubbles: true })); })()`, id, raw))
}

func waitMod(mods ...string) chromedp.Action[chromedp.Void] {
	parts := make([]string, len(mods))
	for i, m := range mods {
		parts[i] = fmt.Sprintf(`!!window.__gofastr?.loadedModules?.[%q]`, m)
	}
	return waitFor(strings.Join(parts, " && "))
}

func pageReady() chromedp.Action[chromedp.Void] { return axetest.WaitReady() }

const waitForTimeout = 10 * time.Second

func waitForTimeoutErr(js string, lastErr error) error {
	if lastErr != nil {
		return fmt.Errorf("waitFor: still false after %s: %s (last error: %v)", waitForTimeout, js, lastErr)
	}
	return fmt.Errorf("waitFor: still false after %s: %s", waitForTimeout, js)
}

func waitFor(js string) chromedp.Action[chromedp.Void] {
	return chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
		deadline := time.Now().Add(waitForTimeout)
		var lastErr error
		for {
			var ok bool
			err := chromedp.Do(ctx, chromedptest.EvalInto(js, &ok))
			if err == nil && ok {
				return nil
			}
			if ctx.Err() != nil {
				return fmt.Errorf("waitFor %s: %w", js, ctx.Err())
			}
			if err != nil {
				lastErr = err
			}
			if time.Now().After(deadline) {
				return waitForTimeoutErr(js, lastErr)
			}
			time.Sleep(25 * time.Millisecond)
		}
	})
}

type consoleSink struct {
	mu   sync.Mutex
	errs []string
}

func (c *consoleSink) hasErrors() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.errs...)
}

func listenConsoleErrors(browserCtx context.Context, sink *consoleSink) {
	chromedp.Listen(browserCtx, func(ev any) {
		if e, ok := ev.(*runtime.EventConsoleAPICalled); ok && e.Type == "error" {
			parts := make([]string, 0, len(e.Args))
			for _, a := range e.Args {
				parts = append(parts, string(a.Value))
			}
			sink.mu.Lock()
			sink.errs = append(sink.errs, fmt.Sprint(parts))
			sink.mu.Unlock()
		}
	})
}

type consoleErr struct{ msg, source, text, url string }

func (e consoleErr) matchesReject(paths []string) bool {
	if e.source != string(cdplog.EntrySourceNetwork) {
		return false
	}
	for _, p := range paths {
		if p != "" && (strings.Contains(e.url, p) || strings.Contains(e.text, p)) {
			return true
		}
	}
	return false
}

type consoleErrSink struct {
	mu   sync.Mutex
	errs []consoleErr
}

func (s *consoleErrSink) listen(ctx context.Context) { chromedp.Listen(ctx, s.record) }

func (s *consoleErrSink) add(e consoleErr) {
	s.mu.Lock()
	s.errs = append(s.errs, e)
	s.mu.Unlock()
}

func (s *consoleErrSink) recordConsoleAPI(d *runtime.EventConsoleAPICalled) {
	if d.Type == "error" {
		s.add(consoleErr{msg: "console.error"})
		return
	}
	if d.Type != runtime.ConsoleAPICalledTypeWarning {
		return
	}
	var words []string
	for _, arg := range d.Args {
		var text string
		if arg != nil && json.Unmarshal(arg.Value, &text) == nil {
			words = append(words, text)
		}
	}
	if msg := strings.Join(words, " "); strings.HasPrefix(msg, "[gofastr]") {
		s.add(consoleErr{msg: "console.warn: " + msg})
	}
}

func (s *consoleErrSink) recordLogEntry(e *cdplog.Entry) {
	if e == nil {
		return
	}
	isWarn := e.Level == cdplog.EntryLevelWarning && strings.HasPrefix(e.Text, "[gofastr]")
	if e.Level != cdplog.EntryLevelError && !isWarn {
		return
	}
	src := string(e.Source)
	s.add(consoleErr{msg: "log[" + src + "]: " + e.Text, source: src, text: e.Text, url: e.URL})
}

func (s *consoleErrSink) record(event any) {
	switch d := event.(type) {
	case *runtime.EventConsoleAPICalled:
		s.recordConsoleAPI(d)
	case *runtime.EventExceptionThrown:
		if d.ExceptionDetails != nil {
			s.add(consoleErr{msg: "exception: " + d.ExceptionDetails.Text})
		}
	case *cdplog.EventEntryAdded:
		s.recordLogEntry(d.Entry)
	}
}

func (s *consoleErrSink) errors() []string { return s.errorsExcludingExpectedReject() }

func (s *consoleErrSink) errorsExcludingExpectedReject(paths ...string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, 0, len(s.errs))
	for _, e := range s.errs {
		if len(paths) == 0 || !e.matchesReject(paths) {
			out = append(out, e.msg)
		}
	}
	return out
}

func (s *consoleErrSink) rejectSeen(paths ...string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, e := range s.errs {
		if e.matchesReject(paths) {
			return true
		}
	}
	return false
}

type runtime401Sink struct {
	mu  sync.Mutex
	hit []string
}

func (s *runtime401Sink) listen(ctx context.Context) {
	chromedp.Listen(ctx, func(ev any) {
		if e, ok := ev.(*network.EventResponseReceived); ok && e.Response.Status == 401 && strings.Contains(e.Response.URL, "/__gofastr/") {
			s.mu.Lock()
			s.hit = append(s.hit, e.Response.URL)
			s.mu.Unlock()
		}
	})
}

func (s *runtime401Sink) errors() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.hit...)
}

func collectRuntimeModuleURLs(ctx context.Context) *sync.Map {
	urls := &sync.Map{}
	chromedp.Listen(ctx, func(ev any) {
		if e, ok := ev.(*network.EventRequestWillBeSent); ok && strings.Contains(e.Request.URL, "/__gofastr/runtime/") {
			urls.Store(e.Request.URL, true)
		}
	})
	return urls
}

func findRuntimeURL(urls *sync.Map, substr string) (string, []string) {
	var found string
	var all []string
	urls.Range(func(k, _ any) bool {
		u := k.(string)
		all = append(all, u)
		if found == "" && strings.Contains(u, substr) {
			found = u
		}
		return true
	})
	return found, all
}
