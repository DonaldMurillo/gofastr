//gofastr:test-reads importers:github.com/DonaldMurillo/gofastr/internal/upgrade
//gofastr:test-reads importers:github.com/DonaldMurillo/gofastr/internal/upgrade/scan
//gofastr:test-reads importers:github.com/DonaldMurillo/gofastr/internal/upgrade/scantest
//gofastr:test-reads importers:github.com/DonaldMurillo/gofastr/internal/upgrade/examplescan
//gofastr:test-reads importers:github.com/DonaldMurillo/gofastr/internal/upgrade/releasetest
//gofastr:test-reads importers:github.com/DonaldMurillo/gofastr/internal/upgrade/releasetest/mid
//gofastr:test-reads importers:github.com/DonaldMurillo/gofastr/internal/upgrade/releasetest/old
//gofastr:test-reads importers:golang.org/x/tools/go/packages

package retired

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/renderdiag"
	"github.com/DonaldMurillo/gofastr/internal/retired/names"
)

// A 103 Early Hints fixed the body kind from the header as it stood at
// the hint, so a page whose real Content-Type came after went unscanned.
func TestMiddlewareScansPageAfterHints(t *testing.T) {
	_, got := serveMW(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Link", "</app.css>; rel=preload; as=style")
		w.WriteHeader(http.StatusEarlyHints)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, page)
	})
	if !equalStrings(got, wantPageFindings) {
		t.Fatalf("reports = %q, want %q", got, wantPageFindings)
	}
}

// The runtime check must never link the scan engine: internal/upgrade/
// scan's go/packages dependency is for `gofastr upgrade`'s binary, not
// for a serving process. Nor may it link the migration registry itself:
// the registry embeds every release note, so a package that reaches it
// is selected by every release-note edit, and framework and uihost
// reaching it once re-ran nearly the whole suite per release PR. The
// retired set reads the generated table instead. Prove both on the real
// dependency graph.
//
// The importers: directives select this test whenever a changed package
// imports the registry, one of its subpackages, or go/packages (the
// x/tools entry point of the scan engine): the edits that would bring
// either back. cmd/affected matches the exact import path, so each
// registry package is listed on its own.
func TestServingPackagesSkipScanEngineAndRegistry(t *testing.T) {
	if testing.Short() {
		t.Skip("shells out to the go tool")
	}
	repo, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	pkgs := []string{
		"./framework/uihost", // hooks the scan
		"./framework",        // TestHarness installs the reporter
		"./internal/retired", // the scanner + set
	}
	args := append([]string{"list", "-deps"}, pkgs...)
	cmd := exec.Command("go", args...)
	cmd.Dir = repo
	// Hermetic: resolve from the local module graph only.
	cmd.Env = append(os.Environ(), "GOPROXY=off", "GOFLAGS=-mod=mod", "GOWORK=off")
	out, err := cmd.Output()
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			t.Fatalf("go list -deps %s: %v: %s", strings.Join(pkgs, " "), err, ee.Stderr)
		}
		t.Fatal(err)
	}
	const registry = "github.com/DonaldMurillo/gofastr/internal/upgrade"
	for line := range strings.SplitSeq(string(out), "\n") {
		if strings.HasPrefix(line, "golang.org/x/tools") {
			t.Fatalf("%s is linked into a serving package; the runtime check must not depend on the scan engine", line)
		}
		if line == registry || strings.HasPrefix(line, registry+"/") {
			t.Fatalf("%s is linked into a serving package; the retired set reads retired_table.gen.go "+
				"(go generate ./internal/retired), never the registry", line)
		}
	}
}

type failingTeeFlush struct{ *httptest.ResponseRecorder }

func (failingTeeFlush) FlushError() error { return io.ErrClosedPipe }

func TestTeePropagatesFlushError(t *testing.T) {
	w := reveal(&teeWriter{ResponseWriter: failingTeeFlush{httptest.NewRecorder()}})
	if err := http.NewResponseController(w).Flush(); err != io.ErrClosedPipe {
		t.Fatalf("flush = %v, want closed pipe", err)
	}
}

// serveMW runs one request through Middleware and returns what the
// reporter saw.
func serveMW(t *testing.T, handler http.HandlerFunc) (*httptest.ResponseRecorder, []string) {
	t.Helper()
	UseForTest(t, fixtureSet(t))
	var got []string
	ctx := renderdiagRetiredReporter(func(m string) { got = append(got, m) })
	rec := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/api/rpc", nil).WithContext(ctx)
	Middleware(func() bool { return false })(handler).ServeHTTP(rec, r)
	return rec, got
}

var wantPageFindings = []string{
	`retired markup: class "ui-button" (v9.0.0: the ui-button class is gone); run gofastr upgrade`,
	`retired markup: attr "data-fui-signal" (v9.0.0: the ui-button class is gone); run gofastr upgrade`,
}

// An island RPC answering with an HTML fragment is scanned like a page.
func TestMiddlewareScansHTMLFragment(t *testing.T) {
	_, got := serveMW(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, `<div class="ui-button"><span data-fui-signal>1</span></div>`)
	})
	if !equalStrings(got, wantPageFindings) {
		t.Fatalf("reports = %q, want %q", got, wantPageFindings)
	}
}

// A fragment with no Content-Type is sniffed, as net/http would.
func TestMiddlewareSniffsUntypedHTML(t *testing.T) {
	_, got := serveMW(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, page)
	})
	if !equalStrings(got, wantPageFindings) {
		t.Fatalf("reports = %q, want %q", got, wantPageFindings)
	}
}

// The runtime routes a text/plain RPC answer into an html-mode signal
// as markup, so text/plain is read as markup too.
func TestMiddlewareScansPlainText(t *testing.T) {
	_, got := serveMW(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		fmt.Fprint(w, `<div class="ui-button"><span data-fui-signal>1</span></div>`)
	})
	if !equalStrings(got, wantPageFindings) {
		t.Fatalf("reports = %q, want %q", got, wantPageFindings)
	}
}

// Widget /state snapshots and JSON RPC answers carry html-mode signal
// values as JSON strings: each string holding markup is scanned, and a
// name found in two strings is reported once.
func TestMiddlewareScansJSONStrings(t *testing.T) {
	_, got := serveMW(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"list":  `<ul class="ui-button"><li data-fui-signal>a</li></ul>`,
			"again": []any{`<p class="ui-button">b</p>`, 3, true, nil},
			"count": 2,
		})
	})
	if !equalStrings(got, wantPageFindings) {
		t.Fatalf("reports = %q, want %q", got, wantPageFindings)
	}
}

// A JSON string with no markup is data, not a fragment: a record whose
// text happens to read "ui-button" is not a finding.
func TestMiddlewareJSONDataSilent(t *testing.T) {
	_, got := serveMW(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"title":"ui-button data-fui-signal","n":1}`)
	})
	if len(got) != 0 {
		t.Fatalf("plain JSON data reported: %q", got)
	}
}

func TestMiddlewareJSONScansValuesOnly(t *testing.T) {
	for _, tc := range []struct {
		name, contentType, body string
		want                    []string
	}{
		{"object key", "application/json", `{"<i class=\"ui-button\">":0}`, nil},
		{"sniffed object key", "", `{"<i class=\"ui-button\">":0}`, nil},
		{"top-level string", "application/json", `"<i class=\"ui-button\" data-fui-signal>"`, wantPageFindings},
		{"nested values", "application/json", `[{"<i class=\"ui-hero\">":{"value":"<i class=\"ui-button\">"}},[true,null,"<i data-fui-signal>"],"<i class=\"ui-button\">"]`, wantPageFindings},
		{"repeated key", "application/json", `{"value":"<i class=\"ui-button\">","value":"<i data-fui-signal>"}`, wantPageFindings},
		{"large number", "application/json", `[1e400,"<i class=\"ui-button\" data-fui-signal>"]`, wantPageFindings},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, got := serveMW(t, func(w http.ResponseWriter, _ *http.Request) {
				if tc.contentType != "" {
					w.Header().Set("Content-Type", tc.contentType)
				}
				fmt.Fprint(w, tc.body)
			})
			if !equalStrings(got, tc.want) {
				t.Fatalf("reports = %q, want %q", got, tc.want)
			}
		})
	}
}

// Stylesheets, scripts and binary bodies are not markup.
func TestMiddlewareSkipsOtherTypes(t *testing.T) {
	for _, ct := range []string{"text/css; charset=utf-8", "application/javascript", "image/svg+xml", "application/octet-stream", "text/markdown; charset=utf-8"} {
		_, got := serveMW(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", ct)
			fmt.Fprint(w, `<div class="ui-button" data-fui-signal></div>`)
		})
		if len(got) != 0 {
			t.Errorf("%s body reported: %q", ct, got)
		}
	}
}

// An event stream is long-lived: the tee must not record it.
func TestMiddlewareSkipsEventStream(t *testing.T) {
	var recorded int
	serveMW(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: <div class=\"ui-button\"></div>\n\n")
		recorded = teeOf(w).buf.Len()
	})
	if recorded != 0 {
		t.Fatalf("event stream recorded %d bytes", recorded)
	}
}

// The tee exposes exactly the optional interfaces of the writer it
// wraps: a websocket upgrade asserting http.Hijacker must still find
// one, and a recorder (no Hijacker) must not grow one.
func TestMiddlewareKeepsWriterInterfaces(t *testing.T) {
	UseForTest(t, fixtureSet(t))
	mw := Middleware(func() bool { return false })
	check := func(name string, w http.ResponseWriter, wantFlush, wantHijack bool) {
		t.Helper()
		mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, fl := w.(http.Flusher)
			_, hj := w.(http.Hijacker)
			if fl != wantFlush || hj != wantHijack {
				t.Errorf("%s: Flusher=%v Hijacker=%v, want %v %v", name, fl, hj, wantFlush, wantHijack)
			}
		})).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/", nil))
	}
	check("recorder", httptest.NewRecorder(), true, false)
	check("hijackable", &hijackRecorder{ResponseRecorder: httptest.NewRecorder()}, true, true)
	check("bare", bareWriter{httptest.NewRecorder()}, false, false)
}

// After a hijack the connection belongs to the handler: nothing is
// scanned.
func TestMiddlewareStopsAtHijack(t *testing.T) {
	UseForTest(t, fixtureSet(t))
	var got []string
	ctx := renderdiagRetiredReporter(func(m string) { got = append(got, m) })
	hr := &hijackRecorder{ResponseRecorder: httptest.NewRecorder()}
	Middleware(func() bool { return false })(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<div class="ui-button">`)
		if _, _, err := w.(http.Hijacker).Hijack(); err != nil {
			t.Fatal(err)
		}
	})).ServeHTTP(hr, httptest.NewRequest(http.MethodGet, "/", nil).WithContext(ctx))
	if !hr.hijacked {
		t.Fatal("Hijack did not reach the underlying writer")
	}
	if len(got) != 0 {
		t.Fatalf("hijacked response scanned: %q", got)
	}
}

// A router nested under another armed router scans each body once,
// even when a wrapper between the two hides the outer tee.
func TestMiddlewareNestedScansOnce(t *testing.T) {
	inner := Middleware(func() bool { return false })(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, page)
	}))
	_, got := serveMW(t, func(w http.ResponseWriter, r *http.Request) {
		inner.ServeHTTP(bareWriter{w}, r)
	})
	if !equalStrings(got, wantPageFindings) {
		t.Fatalf("reports = %q, want each finding once: %q", got, wantPageFindings)
	}
}

// An RPC that writes JSON with no Content-Type is sniffed as text; its
// markup sits behind escaped quotes, so it is walked as JSON anyway.
func TestMiddlewareUntypedJSON(t *testing.T) {
	_, got := serveMW(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"list":"<ul class=\"ui-button\"><li data-fui-signal>a</li></ul>"}`)
	})
	if !equalStrings(got, wantPageFindings) {
		t.Fatalf("reports = %q, want %q", got, wantPageFindings)
	}
}

// Production: the middleware hands the handler the writer it was given.
func TestMiddlewareProductionPassthrough(t *testing.T) {
	ResetForTest(t)
	rec := httptest.NewRecorder()
	var seen http.ResponseWriter
	h := Middleware(func() bool { return false })(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = w
		fmt.Fprint(w, page)
	}))
	ProductionScan(t, h).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if seen != http.ResponseWriter(rec) {
		t.Fatalf("production wrapped the writer: %T", seen)
	}
	if Loads() != 0 {
		t.Fatalf("production loaded the table %d times", Loads())
	}
}

type hijackRecorder struct {
	*httptest.ResponseRecorder
	hijacked bool
}

func (h *hijackRecorder) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	h.hijacked = true
	c1, c2 := net.Pipe()
	_ = c2.Close()
	return c1, bufio.NewReadWriter(bufio.NewReader(c1), bufio.NewWriter(c1)), nil
}

// bareWriter hides every optional interface, and Unwrap, of the writer
// it wraps: a middleware that wraps the response without exposing what
// is underneath.
type bareWriter struct{ rec http.ResponseWriter }

func (b bareWriter) Header() http.Header         { return b.rec.Header() }
func (b bareWriter) Write(p []byte) (int, error) { return b.rec.Write(p) }
func (b bareWriter) WriteHeader(code int)        { b.rec.WriteHeader(code) }

// teeOf finds the tee under reveal's wrappers.
func teeOf(w http.ResponseWriter) *teeWriter {
	if t, ok := w.(interface{ tee() *teeWriter }); ok {
		return t.tee()
	}
	return nil
}

// A request built on ProductionContext gets the writer it was given, and
// the same request without it is teed: the exemption is what disarms.
func TestProductionContextDisarms(t *testing.T) {
	ResetForTest(t)
	var seen http.ResponseWriter
	h := Middleware(func() bool { return false })(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = w
	}))
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	h.ServeHTTP(rec, req.WithContext(ProductionContext(t, req.Context())))
	if seen != http.ResponseWriter(rec) {
		t.Fatalf("production context wrapped the writer: %T", seen)
	}
	h.ServeHTTP(rec, req)
	if seen == http.ResponseWriter(rec) {
		t.Fatal("a request without the exemption was not teed")
	}
}

// page is a fixture page carrying the fixture set's retired names.
const page = `<!DOCTYPE html><html><body><div class="ui-button">go</div><span data-fui-signal>x</span></body></html>`

// serve runs one request through Middleware, the way the app router
// does.
func serve(t *testing.T, r *http.Request, handler func(w http.ResponseWriter, r *http.Request), devMode bool) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	Middleware(func() bool { return devMode })(http.HandlerFunc(handler)).ServeHTTP(rec, r)
	return rec
}

func TestScanDeliversToReporter(t *testing.T) {
	UseForTest(t, fixtureSet(t))
	var got []string
	ctx := renderdiagRetiredReporter(func(m string) { got = append(got, m) })
	r := httptest.NewRequest(http.MethodGet, "/old", nil).WithContext(ctx)
	rec := serve(t, r, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, page)
	}, false)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, the check must never change the response", rec.Code)
	}
	if rec.Body.String() != page {
		t.Fatalf("body changed: %q", rec.Body.String())
	}
	want := []string{
		`retired markup: class "ui-button" (v9.0.0: the ui-button class is gone); run gofastr upgrade`,
		`retired markup: attr "data-fui-signal" (v9.0.0: the ui-button class is gone); run gofastr upgrade`,
	}
	if !equalStrings(got, want) {
		t.Fatalf("reports = %q, want %q", got, want)
	}
}

// A clean page reports nothing: migrated spellings and kept marker
// values are not findings.
func TestScanCleanPageReportsNothing(t *testing.T) {
	UseForTest(t, fixtureSet(t))
	var got []string
	ctx := renderdiagRetiredReporter(func(m string) { got = append(got, m) })
	r := httptest.NewRequest(http.MethodGet, "/", nil).WithContext(ctx)
	serve(t, r, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `<!DOCTYPE html><html><body><button class="fui-button" data-fui-comp="ui-sidebar">ok</button></body></html>`)
	}, false)
	if len(got) != 0 {
		t.Fatalf("clean page reported %q", got)
	}
}

// Without a reporter (an httptest server built by hand), the finding
// logs at warn level.
func TestScanWithoutReporterLogs(t *testing.T) {
	UseForTest(t, fixtureSet(t))
	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	defer slog.SetDefault(old)

	r := httptest.NewRequest(http.MethodGet, "/old", nil)
	serve(t, r, func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, page) }, false)
	if !strings.Contains(logs.String(), "ui-button") || !strings.Contains(logs.String(), "level=WARN") {
		t.Fatalf("missing warn log: %s", logs.String())
	}
}

// Outside dev mode a hand-built test server logs every finding of every
// response: the once-per-process dedupe is dev mode's, and a test that
// served the same path earlier must not silence a later test.
func TestScanNonDevLogsEveryResponse(t *testing.T) {
	UseForTest(t, fixtureSet(t))
	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	defer slog.SetDefault(old)

	resetDevWarned(t)
	for range 2 {
		serve(t, httptest.NewRequest(http.MethodGet, "/old", nil),
			func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, page) }, false)
	}
	// 2 requests x 2 findings, every one logged.
	if n := strings.Count(logs.String(), "level=WARN"); n != 4 {
		t.Fatalf("%d warnings for 2 non-dev requests, want 4: %s", n, logs.String())
	}
}

// Dev mode warns once per (path, name) per process: a livereload loop
// must not flood the console.
func TestScanDevDedupesPerPathAndName(t *testing.T) {
	UseForTest(t, fixtureSet(t))
	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	defer slog.SetDefault(old)

	resetDevWarned(t)
	for range 3 {
		serve(t, httptest.NewRequest(http.MethodGet, "/old", nil),
			func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, page) }, true)
	}
	// 3 requests x 2 findings, one warning each per (path, name).
	if n := strings.Count(logs.String(), "level=WARN"); n != 2 {
		t.Fatalf("%d warnings for 3 requests to one path, want 2: %s", n, logs.String())
	}
	// A different path warns again.
	logs.Reset()
	serve(t, httptest.NewRequest(http.MethodGet, "/other", nil),
		func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, page) }, true)
	if n := strings.Count(logs.String(), "level=WARN"); n != 2 {
		t.Fatalf("second path logged %d warnings, want 2: %s", n, logs.String())
	}
	// A test reporter beats the dedupe: every finding must reach it.
	var got []string
	ctx := renderdiagRetiredReporter(func(m string) { got = append(got, m) })
	for range 3 {
		serve(t, httptest.NewRequest(http.MethodGet, "/old", nil).WithContext(ctx),
			func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, page) }, true)
	}
	if len(got) != 6 {
		t.Fatalf("reporter saw %d findings across 3 requests, want 6 (no dedupe with a reporter)", len(got))
	}
}

// Production posture: outside dev mode, with the scan disarmed, the
// table is never loaded even when the page carries retired names.
// The armed twin proves the same harness would have loaded it.
func TestScanProductionNeverLoadsTable(t *testing.T) {
	ResetForTest(t)
	handler := Middleware(func() bool { return false })(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, page)
	}))
	ProductionScan(t, handler).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
	if Loads() != 0 {
		t.Fatalf("production posture loaded the table %d times", Loads())
	}
	// The guard is real: the same handler without the exemption loads.
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
	if Loads() != 1 {
		t.Fatalf("armed scan loaded the table %d times, want 1", Loads())
	}
}

// A disarmed (production-posture) request passes writes through
// untouched.
func TestScanProductionPassthrough(t *testing.T) {
	UseForTest(t, fixtureSet(t))
	var got []string
	ctx := renderdiagRetiredReporter(func(m string) { got = append(got, m) })
	prod := ProductionScan(t, Middleware(func() bool { return false })(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusTeapot)
		fmt.Fprint(w, page)
	})))
	rec := httptest.NewRecorder()
	prod.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/x", nil).WithContext(ctx))
	if rec.Code != http.StatusTeapot || rec.Body.String() != page {
		t.Fatalf("production write path changed: %d %q", rec.Code, rec.Body.String())
	}
	if len(got) != 0 {
		t.Fatalf("disarmed request reported %q", got)
	}
}

// A handler that streams with Flush keeps working under the tee, and
// http.NewResponseController reaches the real writer through Unwrap.
func TestScanFlushStreams(t *testing.T) {
	rec, _ := serveMW(t, func(w http.ResponseWriter, r *http.Request) {
		rc := http.NewResponseController(w)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, "<div class=\"ui-button\">")
		if err := rc.Flush(); err != nil {
			t.Fatalf("flush failed under the tee: %v", err)
		}
		fmt.Fprint(w, "</div>")
	})
	if !rec.Flushed || !strings.Contains(rec.Body.String(), "ui-button") {
		t.Fatalf("streamed body lost or not flushed: %q", rec.Body.String())
	}
}

func renderdiagRetiredReporter(report func(string)) context.Context {
	return renderdiag.WithRetiredReporter(context.Background(), report)
}

func resetDevWarned(t *testing.T) {
	t.Helper()
	devWarned.Range(func(k, _ any) bool {
		devWarned.Delete(k)
		return true
	})
}

// scanAll renders every visited tag as "tag[attr1 attr2][class tokens]"
// with attrs lowercased the way the matcher sees them.
func scanAll(html string) []string {
	var out []string
	Scan([]byte(html), func(tag []byte, attrs [][]byte, classes [][]byte) {
		names := make([]string, len(attrs))
		for i, a := range attrs {
			names[i] = strings.ToLower(string(a))
		}
		toks := make([]string, len(classes))
		for i, c := range classes {
			toks[i] = string(c)
		}
		out = append(out, fmt.Sprintf("%s%v%v", tag, names, toks))
	})
	return out
}

func TestScanStartTags(t *testing.T) {
	cases := []struct {
		name string
		html string
		want []string
	}{
		{"plain", `<div class="ui-button">x</div>`, []string{`div[class][ui-button]`}},
		{"unquoted value", `<div class=ui-button data-x=1>`, []string{`div[class data-x][ui-button]`}},
		{"single quoted", "<div class='ui-button' data-y='a b'>", []string{`div[class data-y][ui-button]`}},
		{"attr without value", `<input disabled class=chk>`, []string{`input[disabled class][chk]`}},
		{"uppercase names", `<DIV CLASS="Up">`, []string{`DIV[class][Up]`}},
		// A browser keeps the first of duplicate attributes (names fold
		// case) and drops the rest, value and all.
		{"class repeated", `<p class="a" class="b">`, []string{`p[class][a]`}},
		{"class repeated other case", `<p CLASS="a" class="ui-button">`, []string{`p[class][a]`}},
		{"attr repeated", `<p data-fui-x data-fui-x="1" DATA-FUI-X>`, []string{`p[data-fui-x][]`}},
		// Character references decode in attribute values: the class
		// list the browser builds holds the decoded name.
		{"entities in values", `<a title="&quot;q&quot;" class="a&amp;b">`, []string{`a[title class][a&b]`}},
		{"decimal reference", `<div class="ui&#45;button">`, []string{`div[class][ui-button]`}},
		{"hex reference", `<div class=ui&#x2D;button>`, []string{`div[class][ui-button]`}},
		{"reference makes whitespace", `<div class="a&#32;ui-button">`, []string{`div[class][a ui-button]`}},
		{"gt inside quoted value", `<div class="a>b" data-x="1">`, []string{`div[class data-x][a>b]`}},
		{"lt in text", `3 < 5 and a < b <div class=x>`, []string{`div[class][x]`}},
		{"comment skipped", `<!-- <div class="ui-button"> --><span>`, []string{`span[][]`}},
		{"comment with an early >", `<!-- a > b <div class="ui-button"> --><span>`, []string{`span[][]`}},
		{"abrupt empty comment", `<!--><div class="ui-button"><!-- x -->`, []string{`div[class][ui-button]`}},
		{"abrupt dash comment", `<!---><div class="ui-button"><!-- x -->`, []string{`div[class][ui-button]`}},
		{"doctype skipped", `<!DOCTYPE html><html>`, []string{`html[][]`}},
		{"end tag skipped", `<div class=x></div><b>`, []string{`div[class][x]`, `b[][]`}},
		{"self closing", `<br/><img src="a.png" />`, []string{`br[][]`, `img[src][]`}},
		{"slash in unquoted value", `<a href=/a/b>x</a>`, []string{`a[href][]`}},
		{"multiple class tokens", "<td class=\"a  b\tc\nd\">", []string{`td[class][a b c d]`}},
		{"script body skipped", `<script>var s = '<div class="ui-button">'; if (a<b) {}</script><p class=after>`,
			[]string{`script[][]`, `p[class][after]`}},
		{"style body skipped", `<style>.ui-button { color: red }</style><em>`, []string{`style[][]`, `em[][]`}},
		{"textarea body skipped", `<textarea><div class="ui-button"></textarea>`, []string{`textarea[][]`}},
		{"title body skipped", `<title>a < b "c"</title>`, []string{`title[][]`}},
		{"uppercase raw text tag", `<STYLE>.x{}</STYLE><i>`, []string{`STYLE[][]`, `i[][]`}},
		// Every element the HTML tokenizer reads as raw text (scripting
		// on, as in the browser the runtime runs in).
		{"iframe body skipped", `<iframe><div class="ui-button"></iframe><i>`, []string{`iframe[][]`, `i[][]`}},
		{"noembed body skipped", `<noembed><div class="ui-button"></noembed>`, []string{`noembed[][]`}},
		{"noframes body skipped", `<noframes><div class="ui-button"></noframes>`, []string{`noframes[][]`}},
		{"xmp body skipped", `<xmp><div class="ui-button"></xmp>`, []string{`xmp[][]`}},
		{"noscript body skipped", `<noscript><div class="ui-button"></noscript><i>`, []string{`noscript[][]`, `i[][]`}},
		{"plaintext runs to the end", `<plaintext><div class="ui-button"></plaintext><i>`, []string{`plaintext[][]`}},
		{"attr with quoted markup value", `<div data-a="<b class=x>">`, []string{`div[data-a][]`}},
		{"equals before name", `<div =x class=y>`, []string{`div[=x class][y]`}},
		{"empty class", `<div class="">`, []string{`div[class][]`}},
		{"longer close tag name", `<script></scripting><div class="ui-button"></script><i>`, []string{`script[][]`, `i[][]`}},
		{"unterminated quoted class", `<div class="ui-button x`, []string{`div[class][ui-button x]`}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := scanAll(tc.html)
			if !equalStrings(got, tc.want) {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}

// Unterminated input must not panic or hang: the scanner yields what it
// managed to parse and stops.
func TestScanUnterminated(t *testing.T) {
	for _, html := range []string{
		`<div class="x`,
		`<div class=`,
		`<div `,
		`<div`,
		`<`,
		`<!-- comment never ends`,
		`<!DOCTYPE html unparsed`,
		`</div`,
		`<script>never ends`,
		`<style>.a{`,
		`<div data-x='unterminated`,
		`<div =`,
		`<div /`,
	} {
		done := make(chan struct{})
		go func(src string) { _ = scanAll(src); close(done) }(html)
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Fatalf("scan of %q did not terminate", html)
		}
	}
}

func FuzzScan(f *testing.F) {
	for _, s := range []string{
		`<div class="ui-button--lg" data-fui-signal>`,
		`<script>a<b</script><p class=x>`,
		`<!-- c --><!DOCTYPE html><div class='a>b'>`,
		`<div =x / <span class=`,
		`<style>.a{}</style><textarea><b></textarea>`,
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, html string) {
		tags := 0
		lts := 0
		for i := range len(html) {
			if html[i] == '<' {
				lts++
			}
		}
		Scan([]byte(html), func(tag []byte, attrs [][]byte, classes [][]byte) {
			tags++
			for _, a := range attrs {
				if len(a) == 0 {
					t.Fatalf("empty attribute name reported for %q", html)
				}
			}
		})
		if tags > lts {
			t.Fatalf("%d tags from %d '<' bytes in %q", tags, lts, html)
		}
	})
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// fixtureEntries is what the table generator hands names.Keep for two
// breaking notes, plus the generic names a note can name that New must
// drop. names.Keep's own tests pin the keep rule; these pin that New
// reads only what it keeps.
func fixtureEntries() []names.Entry {
	button := &names.Note{Version: "v9.0.0", Change: "the ui-button class is gone"}
	form := &names.Note{Version: "v9.1.0", Change: "the ui-form family is renamed"}
	generic := &names.Note{Version: "v9.1.0", Change: "the kit stopped emitting two generic names"}
	return []names.Entry{
		{Kind: "class", Name: "ui-button", Note: button},
		{Kind: "attr", Name: "data-fui-signal", Note: button},
		{Kind: "attr", Name: "data-fui-toggle-", Note: button},
		{Kind: "class", Name: "ui-hero", Note: button},
		{Kind: "class", Name: "ui-form", Note: form},
		{Kind: "class", Name: "ui-button__icon", Note: form},
		{Kind: "class", Name: "ui-button--wide", Note: form},
		{Kind: "class", Name: "ui-button", Note: form}, // a later mention keeps the first note
		{Kind: "class", Name: "card", Note: generic},
		{Kind: "class", Name: "ui-form-old", Note: generic},
		{Kind: "attr", Name: "data-placeholder", Note: generic},
		{Kind: "attr", Name: "data-when-name", Note: generic},
		{Kind: "attr", Name: "data-hui-old", Note: generic},
		{Kind: "attr", Name: "DATA-FUI-SIGNAL", Note: generic}, // attribute names fold: a duplicate
	}
}

func fixtureSet(t *testing.T) *Set {
	t.Helper()
	return New(fixtureEntries())
}

// The first entry naming a name wins in the built set, for classes,
// exact attributes and attribute prefixes alike.
func TestNewKeepsFirstNote(t *testing.T) {
	set := fixtureSet(t)
	if note := set.matchClass("ui-button"); note == nil || note.Version != "v9.0.0" {
		t.Errorf("ui-button matched %+v, want the v9.0.0 note", note)
	}
	if note := set.matchAttr([]byte("data-fui-signal")); note == nil || note.Version != "v9.0.0" {
		t.Errorf("data-fui-signal matched %+v, want the v9.0.0 note", note)
	}
	if note := set.matchAttr([]byte("data-fui-toggle-open")); note == nil || note.Version != "v9.0.0" {
		t.Errorf("data-fui-toggle-open matched %+v, want the v9.0.0 note", note)
	}
}

// Only the kit's own namespaces reach the runtime set: an app may own a
// "card" class or a data-placeholder attribute, and the kit no longer
// emitting one says nothing about the app's markup. The source scan
// still reports them.
func TestSetKitNamespacesOnly(t *testing.T) {
	set := fixtureSet(t)
	for _, name := range []string{"card"} {
		if set.matchClass(name) != nil {
			t.Errorf("generic class %q reached the runtime set", name)
		}
	}
	if set.matchClass("ui-form-old") == nil {
		t.Error("kit class ui-form-old missing")
	}
	for _, name := range []string{"data-placeholder", "data-when-name"} {
		if set.matchAttr([]byte(name)) != nil {
			t.Errorf("generic attr %q reached the runtime set", name)
		}
	}
	if set.matchAttr([]byte("data-hui-old")) == nil {
		t.Error("kit attr data-hui-old missing")
	}
}

func TestSetClassMatching(t *testing.T) {
	set := fixtureSet(t)
	cases := []struct {
		token string
		want  string // note change line, "" for no match
	}{
		{"ui-button", "the ui-button class is gone"},
		{"ui-button--lg", "the ui-button class is gone"},
		{"ui-button__icon", "the ui-form family is renamed"},
		{"ui-button__icon--active", "the ui-form family is renamed"},
		{"ui-button__icon__dot", "the ui-form family is renamed"},
		{"ui-button--wide--active", "the ui-form family is renamed"},
		{"ui-button--wide__dot", "the ui-form family is renamed"},
		{"fui-button", ""},
		{"xui-button", ""},
		{"ui-buttonx", ""},
		{"ui-buttonxy", ""},
		{"button", ""},
		{"ui-form", "the ui-form family is renamed"},
	}
	for _, tc := range cases {
		note := set.matchClass(tc.token)
		if tc.want == "" {
			if note != nil {
				t.Errorf("class %q matched %q", tc.token, note.Change)
			}
			continue
		}
		if note == nil || note.Change != tc.want {
			t.Errorf("class %q matched %+v, want note %q", tc.token, note, tc.want)
		}
	}
}

func TestSetAttrMatching(t *testing.T) {
	set := fixtureSet(t)
	// Exact, case-insensitive (HTML attribute names fold).
	for _, a := range []string{"data-fui-signal", "DATA-FUI-SIGNAL", "Data-Fui-Signal"} {
		if set.matchAttr([]byte(a)) == nil {
			t.Errorf("attr %q did not match", a)
		}
	}
	// Prefix form: an entry ending in "-" matches extensions.
	for _, a := range []string{"data-fui-toggle-open", "data-fui-toggle-"} {
		if set.matchAttr([]byte(a)) == nil {
			t.Errorf("attr %q did not match the prefix entry", a)
		}
	}
	for _, a := range []string{"data-fui-signal-x", "data-fui-togglex", "data-fui-comp", "data-hui-signal"} {
		if set.matchAttr([]byte(a)) != nil {
			t.Errorf("attr %q matched but should not", a)
		}
	}
}

func TestSetCheck(t *testing.T) {
	set := fixtureSet(t)
	findings := set.Check([]byte(`<div class="fui-hero" data-fui-comp="ui-sidebar">
<span class='ui-button--lg x' DATA-FUI-SIGNAL>y</span>
<script>var a = '<b class="ui-button">'</script>`))
	want := []string{
		`retired markup: class "ui-button--lg" (v9.0.0: the ui-button class is gone); run gofastr upgrade`,
		`retired markup: attr "DATA-FUI-SIGNAL" (v9.0.0: the ui-button class is gone); run gofastr upgrade`,
	}
	if len(findings) != len(want) {
		t.Fatalf("findings %v, want %v", findings, want)
	}
	for i, f := range findings {
		if got := f.Message(); got != want[i] {
			t.Errorf("finding %d = %s, want %s", i, got, want[i])
		}
	}
}

func TestSetCheckFoldsOnlyASCIIAttributeCase(t *testing.T) {
	note := &names.Note{Version: "v9.0.0", Change: "the old stack marker is gone"}
	set := New([]names.Entry{{Kind: "attr", Name: "data-fui-toast-stack", Note: note}})
	for _, tc := range []struct {
		html string
		want string
	}{
		{`<i data-fui-toast-stacK>`, ""},
		{`<i data-fui-toast-stacK DATA-FUI-TOAST-STACK>`, "DATA-FUI-TOAST-STACK"},
	} {
		got := set.Check([]byte(tc.html))
		if tc.want == "" {
			if len(got) != 0 {
				t.Errorf("%s: got %v, want no findings", tc.html, got)
			}
		} else if len(got) != 1 || got[0].Name != tc.want {
			t.Errorf("%s: got %v, want only %s", tc.html, got, tc.want)
		}
	}
}

// The same retired spelling on many elements is one finding per
// response; a different BEM spelling is its own finding (it is its own
// rename).
func TestSetCheckDedupes(t *testing.T) {
	set := fixtureSet(t)
	findings := set.Check([]byte(`<i class="ui-button"></i><i class="ui-button"></i><i class="ui-button"></i><i class="ui-button--sm"></i>`))
	if len(findings) != 2 {
		t.Fatalf("want 2 deduped findings, got %v", findings)
	}
	if findings[0].Name != "ui-button" || findings[1].Name != "ui-button--sm" {
		t.Fatalf("findings = %v", findings)
	}
}

func TestSetCheckEmpty(t *testing.T) {
	var set Set
	if got := set.Check([]byte(`<div class="anything" data-fui-whatever>`)); got != nil {
		t.Fatalf("empty set found %v", got)
	}
}

func TestSetCheckNil(t *testing.T) {
	var set *Set
	if got := set.Check([]byte(`<div class="ui-button">`)); got != nil {
		t.Fatalf("nil set found %v", got)
	}
}

// Current builds the set from the generated table once and caches it:
// the load counter proves both the caching and the "only when scanned"
// contract.
func TestCurrentLoadsOnce(t *testing.T) {
	ResetForTest(t)
	if Loads() != 0 {
		t.Fatalf("loads = %d after reset", Loads())
	}
	first := Current()
	if first == nil {
		t.Fatal("Current() = nil")
	}
	if Loads() != 1 {
		t.Fatalf("loads = %d after first Current()", Loads())
	}
	Current()
	if Loads() != 1 {
		t.Fatalf("loads = %d after second Current()", Loads())
	}
}

// A reset taken while nothing is loaded must leave the next caller a
// real load, not an empty set: an empty set would turn every later
// harness check into a silent pass.
func TestResetRestoresColdLoad(t *testing.T) {
	ResetForTest(t)
	t.Run("inner", func(t *testing.T) { ResetForTest(t) })
	if !Current().nonEmpty {
		t.Fatal("Current() is empty after an inner reset ended")
	}
}

func TestNilSetMatchesNothing(t *testing.T) {
	var s *Set
	if got := s.Check([]byte("<div>")); len(got) != 0 {
		t.Fatalf("nil set matched %#v", got)
	}
}

func TestCheckResumesAfterBangCommentEnd(t *testing.T) {
	s := fixtureSet(t)
	got := s.Check([]byte(`<!-- comment --!><div class="ui-button">`))
	if len(got) != 1 || got[0].Name != "ui-button" {
		t.Fatalf("Findings = %#v, want ui-button", got)
	}
}

func TestCheckDeduplicatesAttributeNamesIgnoringCase(t *testing.T) {
	s := fixtureSet(t)
	got := s.Check([]byte(`<div DATA-FUI-SIGNAL><div data-fui-signal>`))
	if len(got) != 1 || got[0].Name != "DATA-FUI-SIGNAL" {
		t.Fatalf("Findings = %#v, want first spelling", got)
	}
}

// A WriteHeader with no Content-Type leaves the kind to the first Write,
// which net/http sniffs: a PNG is skipped, not read as text.
func TestMiddlewareSniffsAfterABareWriteHeader(t *testing.T) {
	_, got := serveMW(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		fmt.Fprint(w, "\x89PNG\r\n\x1a\n"+`<div class="ui-button">`)
	})
	if len(got) != 0 {
		t.Fatalf("a PNG body was scanned: %q", got)
	}
}

func TestMiddlewareScansStructuredJSONSuffix(t *testing.T) {
	_, got := serveMW(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/problem+json")
		fmt.Fprint(w, `{"detail":"<div class=\"ui-button\"><span data-fui-signal>1</span></div>"}`)
	})
	if !equalStrings(got, wantPageFindings) {
		t.Fatalf("reports = %q, want %q", got, wantPageFindings)
	}
}

func TestMiddlewareReportsEveryFindingToAReporterInDev(t *testing.T) {
	UseForTest(t, fixtureSet(t))
	var got []string
	ctx := renderdiagRetiredReporter(func(m string) { got = append(got, m) })
	h := Middleware(func() bool { return true })(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, page)
	}))
	for range 2 {
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/reporter-dev", nil).WithContext(ctx))
	}
	if len(got) != 2*len(wantPageFindings) {
		t.Fatalf("reporter saw %d findings over two responses, want %d", len(got), 2*len(wantPageFindings))
	}
}

// http.NewResponseController reaches the real writer through the tee.
func TestMiddlewareUnwrapsForTheResponseController(t *testing.T) {
	UseForTest(t, fixtureSet(t))
	errs := make(chan error, 1)
	srv := httptest.NewServer(Middleware(func() bool { return false })(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		errs <- http.NewResponseController(w).SetWriteDeadline(time.Now().Add(time.Minute))
	})))
	defer srv.Close()
	resp, err := http.Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if err := <-errs; err != nil {
		t.Fatalf("SetWriteDeadline through the tee: %v", err)
	}
}

// A body past scanCap is recorded up to the cap and passed on whole.
func TestMiddlewareRecordsUpToTheCap(t *testing.T) {
	filler := strings.Repeat("a", scanCap)
	rec, got := serveMW(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, filler)
		fmt.Fprint(w, `<div class="ui-button">`)
	})
	if len(got) != 0 {
		t.Fatalf("markup past the cap was scanned: %q", got)
	}
	if rec.Body.Len() != scanCap+len(`<div class="ui-button">`) {
		t.Fatalf("response body is %d bytes, want it passed on whole", rec.Body.Len())
	}
}
