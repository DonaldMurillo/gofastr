package urlprefix

import (
	"compress/gzip"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/i18n"
)

var es = Rule{Prefix: "/es", Locales: []string{"en", "es", "fr-ca"}}

func TestPathRule(t *testing.T) {
	cases := []struct{ in, want string }{
		{"/pricing", "/es/pricing"},
		{"/", "/es"},
		{"/?q=1", "/es?q=1"},
		{"/#top", "/es#top"},
		{"/a?q=1#f", "/es/a?q=1#f"},
		{"/es/pricing", "/es/pricing"},
		{"/es", "/es"},
		{"/es?q=1", "/es?q=1"},
		{"/en/pricing", "/en/pricing"},
		{"/fr-ca", "/fr-ca"},
		{"/espresso", "/es/espresso"},
		{"/__gofastr/action", "/__gofastr/action"},
		{"/__gofastr", "/__gofastr"},
		{"//cdn.example/x", "//cdn.example/x"},
		{"https://other.example/x", "https://other.example/x"},
		{"#top", "#top"},
		{"?page=2", "?page=2"},
		{"relative/x", "relative/x"},
		{"", ""},
		{"mailto:a@b.c", "mailto:a@b.c"},
	}
	for _, c := range cases {
		if got := Path(c.in, es); got != c.want {
			t.Errorf("Path(%q) = %q, want %q", c.in, got, c.want)
		}
	}
	if got := Path("/x", Rule{}); got != "/x" {
		t.Errorf("empty rule changed %q", got)
	}
	// A prefix that names no locale (a mount base) still holds its own
	// URLs: the Locales list must not be what spares them.
	if got := Path("/base/x", Rule{Prefix: "/base"}); got != "/base/x" {
		t.Errorf("Path(/base/x) under /base = %q", got)
	}
}

// TestPathKeep: a path Keep claims stays as written, its query and
// fragment ignored for the question, on an origin URL too; any other
// path takes the prefix.
func TestPathKeep(t *testing.T) {
	r := es
	r.Origins = []string{"https://shop.example"}
	var asked []string
	r.Keep = func(p string) bool {
		asked = append(asked, p)
		return strings.HasPrefix(p, "/files/")
	}
	for in, want := range map[string]string{
		"/files/report.pdf":                "/files/report.pdf",
		"/files/report.pdf?v=2#p3":         "/files/report.pdf?v=2#p3",
		"https://shop.example/files/a.pdf": "https://shop.example/files/a.pdf",
		"/pricing":                         "/es/pricing",
		"/es/files/report.pdf":             "/es/files/report.pdf",
	} {
		if got := Path(in, r); got != want {
			t.Errorf("Path(%q) = %q, want %q", in, got, want)
		}
	}
	for _, p := range asked {
		if strings.ContainsAny(p, "?#") {
			t.Errorf("Keep was asked about %q, query or fragment attached", p)
		}
	}
	got := string(HTML([]byte(`<a href="/files/x.pdf">x</a><a href="/about">a</a>`), r))
	if want := `<a href="/files/x.pdf">x</a><a href="/es/about">a</a>`; got != want {
		t.Errorf("HTML = %s, want %s", got, want)
	}
}

func TestPathOnOrigin(t *testing.T) {
	r := es
	r.Origins = []string{"https://shop.example"}
	for in, want := range map[string]string{
		"https://shop.example/x":   "https://shop.example/es/x",
		"https://shop.example":     "https://shop.example/es",
		"https://shop.example?q=1": "https://shop.example/es?q=1",
		"https://shop.example#top": "https://shop.example/es#top",
		"https://shop.example/es/": "https://shop.example/es/",
		"https://shop.examplex/x":  "https://shop.examplex/x",
		"https://other.example/x":  "https://other.example/x",
	} {
		if got := Path(in, r); got != want {
			t.Errorf("Path(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestPageLinksKeepPrefix(t *testing.T) {
	in := `<nav><a href="/pricing" class="x">P</a><a href='/about?x=1&amp;y=2'>A</a></nav>` +
		`<form action="/search"><button formaction="/save">S</button></form>` +
		`<div data-cui-rpc="/cart/add" data-cui-poll-src="/stats" data-cui-push-state="/list?page=2" data-cui-rpc-navigate="/done" data-cui-intercept-panel="/orders/7"></div>` +
		`<a href="/docs/start" data-cui-match-prefix="/docs">D</a><a href="/blog" data-cui-match-prefix="">B</a>`
	got := string(HTML([]byte(in), es))
	for _, want := range []string{
		`href="/es/pricing"`, `href="/es/about?x=1&amp;y=2"`, `action="/es/search"`, `formaction="/es/save"`,
		`data-cui-rpc="/es/cart/add"`, `data-cui-poll-src="/es/stats"`, `data-cui-push-state="/es/list?page=2"`,
		`data-cui-rpc-navigate="/es/done"`, `data-cui-intercept-panel="/es/orders/7"`,
		// The runtime compares the section prefix with the browser's
		// path, which carries the locale.
		`data-cui-match-prefix="/es/docs"`, `data-cui-match-prefix=""`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %s in\n%s", want, got)
		}
	}
}

func TestRewriteLeavesAssetsAndSwitchers(t *testing.T) {
	in := `<link rel="stylesheet" href="/__gofastr/app.css"><link rel="canonical" href="/x">` +
		`<script src="/__gofastr/runtime.js"></script><img src="/logo.png" srcset="/logo2.png 2x">` +
		`<a href="/" hreflang="en">English</a><a href="/report.pdf" download>R</a>` +
		`<a href="https://other.example/">o</a><a href="#main">skip</a>` +
		`<script type="application/json" id="gofastr-routes">[{"path":"/pricing"}]</script>` +
		`<style>a[href="/x"]{color:red}</style>`
	if got := string(HTML([]byte(in), es)); got != in {
		t.Fatalf("rewrote what it must leave:\n%s", got)
	}
}

func TestPrefixedURLNotDoubled(t *testing.T) {
	in := `<a href="/es/pricing">x</a>`
	if got := string(HTML([]byte(in), es)); got != in {
		t.Fatalf("got %s", got)
	}
}

func TestTemplateFillsKeepPrefix(t *testing.T) {
	in := `<template data-cui-fill="main"><a href="/next">n</a></template>`
	got := string(HTML([]byte(in), es))
	if !strings.Contains(got, `href="/es/next"`) {
		t.Fatalf("template content not rewritten: %s", got)
	}
}

// esRequest is a request whose URL named the es locale.
func esRequest(method, target string) *http.Request {
	r := httptest.NewRequest(method, target, nil)
	set := i18n.PathLocales{Default: "en", Prefixed: []string{"es"}}
	return r.WithContext(i18n.WithPathLocale(context.Background(), set, "es"))
}

func TestMiddlewareRewritesHTML(t *testing.T) {
	h := Middleware()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Length", "26")
		io.WriteString(w, `<a href="/pricing">p</a>`)
	}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, esRequest("GET", "/x"))
	if got := rec.Body.String(); got != `<a href="/es/pricing">p</a>` {
		t.Fatalf("got %q", got)
	}
	if cl := rec.Header().Get("Content-Length"); cl != "" {
		t.Fatalf("stale Content-Length %q kept", cl)
	}
}

func TestMiddlewareRewritesMixedCaseHTML(t *testing.T) {
	for _, tt := range []struct {
		name, contentType string
	}{
		{"mixed_case", "tExT/HtMl"},
		{"parameters", "Text/HTML; charset=utf-8"},
		{"missing_semicolon", "text/html charset=utf-8"},
		{"whitespace", " text/html ; charset=utf-8"},
		{"trailing_whitespace", "text/html \t"},
		{"malformed_parameter", "text/html; charset"},
		{"mixed_case_malformed_parameter", "Text/HTML; charset"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h := Middleware()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", tt.contentType)
				io.WriteString(w, `<a href="/pricing">p</a>`)
			}))
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, esRequest("GET", "/x"))
			if got := rec.Body.String(); got != `<a href="/es/pricing">p</a>` {
				t.Fatalf("got %q", got)
			}
		})
	}
}

func TestMiddlewareRejectsInvalidHTMLMediaType(t *testing.T) {
	for _, ct := range []string{"", "text/htmlish", "application/json", "application/xhtml+xml"} {
		t.Run(ct, func(t *testing.T) {
			const body = `<a href="/pricing">p</a>`
			h := Middleware()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", ct)
				io.WriteString(w, body)
			}))
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, esRequest("GET", "/x"))
			if got := rec.Body.String(); got != body {
				t.Fatalf("got %q", got)
			}
		})
	}
}

func TestMiddlewareSniffsUntypedHTML(t *testing.T) {
	h := Middleware()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, `<!doctype html><a href="/pricing">p</a>`)
	}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, esRequest("GET", "/x"))
	if !strings.Contains(rec.Body.String(), `/es/pricing`) {
		t.Fatalf("got %q", rec.Body.String())
	}
}

// R11 U1-01: a status written before an untyped HTML body was forwarded
// at once, so the body passed through raw while net/http still sniffed
// it as text/html. The status waits for the first write's sniff.
func TestStatusFirstUntypedHTMLRewritten(t *testing.T) {
	h := Middleware()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		io.WriteString(w, `<html><a href="/p`)
		io.WriteString(w, `ricing">p</a>`)
	}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, esRequest("GET", "/x"))
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201", rec.Code)
	}
	if got := rec.Body.String(); got != `<html><a href="/es/pricing">p</a>` {
		t.Fatalf("got %q", got)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Fatalf("Content-Type = %q, want the sniffed text/html", ct)
	}
}

// A status-first body that sniffs as something else streams as written,
// and a status with no body still reaches the client.
func TestStatusFirstOtherBodiesPass(t *testing.T) {
	body := `{"href":"/pricing"}`
	h := Middleware()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusAccepted)
		io.WriteString(w, body)
	}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, esRequest("GET", "/x"))
	if rec.Code != http.StatusAccepted || rec.Body.String() != body {
		t.Fatalf("got %d %q", rec.Code, rec.Body.String())
	}

	h = Middleware()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
	}))
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, esRequest("GET", "/x"))
	if rec.Code != http.StatusCreated {
		t.Fatalf("bodyless status = %d, want 201", rec.Code)
	}
}

// A Content-Type key set to nil opts out of net/http's sniff: the body
// goes out untyped and unrewritten, status first or not.
func TestNilContentTypeStaysUnsniffed(t *testing.T) {
	body := `<a href="/pricing">p</a>`
	for _, statusFirst := range []bool{true, false} {
		h := Middleware()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header()["Content-Type"] = nil
			if statusFirst {
				w.WriteHeader(http.StatusOK)
			}
			io.WriteString(w, body)
		}))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, esRequest("GET", "/x"))
		if rec.Body.String() != body {
			t.Fatalf("statusFirst=%v: body %q, want it unchanged", statusFirst, rec.Body.String())
		}
		if ct := rec.Header().Get("Content-Type"); ct != "" {
			t.Fatalf("statusFirst=%v: Content-Type = %q, want none", statusFirst, ct)
		}
	}
}

func TestMiddlewarePassesOtherTypes(t *testing.T) {
	body := `{"href":"/pricing"}`
	h := Middleware()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, body)
	}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, esRequest("GET", "/x"))
	if rec.Body.String() != body {
		t.Fatalf("got %q", rec.Body.String())
	}
}

func TestMiddlewareSkipsEncodedBodies(t *testing.T) {
	h := Middleware()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Header().Set("Content-Encoding", "gzip")
		gz := gzip.NewWriter(w)
		io.WriteString(gz, `<a href="/pricing">p</a>`)
		gz.Close()
	}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, esRequest("GET", "/x"))
	zr, err := gzip.NewReader(rec.Body)
	if err != nil {
		t.Fatalf("body is not gzip any more: %v", err)
	}
	b, _ := io.ReadAll(zr)
	if string(b) != `<a href="/pricing">p</a>` {
		t.Fatalf("got %q", b)
	}
}

func TestLocationGainsPrefix(t *testing.T) {
	h := Middleware()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Gofastr-Location", "/orders/7")
		http.Redirect(w, r, "/login?next=%2Fx", http.StatusSeeOther)
	}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, esRequest("POST", "/x"))
	if got := rec.Header().Get("Location"); got != "/es/login?next=%2Fx" {
		t.Fatalf("Location = %q", got)
	}
	if got := rec.Header().Get("X-Gofastr-Location"); got != "/es/orders/7" {
		t.Fatalf("X-Gofastr-Location = %q", got)
	}
}

// assertRewrittenHeader wraps a handler that sets header to value and
// asserts the middleware rewrites it to want for a Spanish request.
func assertRewrittenHeader(t *testing.T, header, value, want string) {
	t.Helper()
	h := Middleware()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set(header, value)
	}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, esRequest("POST", "/x"))
	if got := rec.Header().Get(header); got != want {
		t.Fatalf("%s = %q", header, got)
	}
}

// The runtime applies X-Gofastr-Push-State to the URL bar as given, so
// an unprefixed one moves a Spanish page to the English URL.
func TestPushStateGainsPrefix(t *testing.T) {
	assertRewrittenHeader(t, "X-Gofastr-Push-State", "/orders?page=2", "/es/orders?page=2")
}

func TestLocationWithoutBody(t *testing.T) {
	assertRewrittenHeader(t, "X-Gofastr-Location", "/orders/7", "/es/orders/7")
}

// X-Gofastr-Document carries an absolute URL; one on this app keeps the
// locale a document load's rewritten Location would, another site's is
// left alone.
func TestDocumentHeaderGainsPrefix(t *testing.T) {
	for _, c := range [][2]string{
		{"http://example.com/login", "http://example.com/es/login"},
		{"https://idp.example/login", "https://idp.example/login"},
	} {
		in, want := c[0], c[1]
		h := Middleware()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("X-Gofastr-Document", in)
		}))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, esRequest("GET", "/x"))
		if got := rec.Header().Get("X-Gofastr-Document"); got != want {
			t.Errorf("X-Gofastr-Document %q -> %q, want %q", in, got, want)
		}
	}
}

func TestMiddlewareIdleWithoutPrefix(t *testing.T) {
	in := `<a href="/pricing">p</a>`
	h := Middleware()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		io.WriteString(w, in)
	}))
	for _, r := range []*http.Request{
		httptest.NewRequest("GET", "/x", nil),
		httptest.NewRequest("GET", "/x", nil).WithContext(i18n.WithPathLocale(context.Background(),
			i18n.PathLocales{Default: "en", Prefixed: []string{"es"}}, "en")),
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		if rec.Body.String() != in {
			t.Fatalf("got %q", rec.Body.String())
		}
	}
}

func TestMiddlewareFlushKeepsBuffer(t *testing.T) {
	h := Middleware()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		io.WriteString(w, `<a href="/p`)
		http.NewResponseController(w).Flush()
		io.WriteString(w, `ricing">p</a>`)
	}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, esRequest("GET", "/x"))
	if got := rec.Body.String(); got != `<a href="/es/pricing">p</a>` {
		t.Fatalf("got %q", got)
	}
}

// net/http sniffs the first 512 bytes the handler writes, however many
// writes carry them: an HTML start split across writes is still HTML.
// A body that opens with white space sniffs as HTML once the markup
// arrives: net/http skips leading white space, so a status-first "\n"
// write must not fix the type as text/plain.
func TestSniffSkipsLeadingWhitespace(t *testing.T) {
	for _, statusFirst := range []bool{true, false} {
		h := Middleware()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if statusFirst {
				w.WriteHeader(http.StatusCreated)
			}
			io.WriteString(w, "\n  ")
			io.WriteString(w, `<html><a href="/pricing">p</a>`)
		}))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, esRequest("GET", "/x"))
		if got := rec.Body.String(); got != "\n  "+`<html><a href="/es/pricing">p</a>` {
			t.Fatalf("statusFirst=%v: got %q", statusFirst, got)
		}
		if ct := rec.Result().Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
			t.Fatalf("statusFirst=%v: Content-Type = %q, want text/html", statusFirst, ct)
		}
	}
}

func TestSniffSpansSplitWrites(t *testing.T) {
	for _, statusFirst := range []bool{true, false} {
		h := Middleware()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if statusFirst {
				w.WriteHeader(http.StatusCreated)
			}
			io.WriteString(w, `<ht`)
			io.WriteString(w, `ml><a href="/pricing">p</a>`)
		}))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, esRequest("GET", "/x"))
		if got := rec.Body.String(); got != `<html><a href="/es/pricing">p</a>` {
			t.Fatalf("statusFirst=%v: got %q", statusFirst, got)
		}
		if ct := rec.Result().Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
			t.Fatalf("statusFirst=%v: Content-Type = %q, want text/html", statusFirst, ct)
		}
	}
}

// A body that does not sniff as HTML within its first 512 bytes streams,
// and the held bytes reach the client in order.
func TestSniffHeldBytesForwarded(t *testing.T) {
	first := strings.Repeat("a", 300)
	second := strings.Repeat("b", 300)
	h := Middleware()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusAccepted)
		io.WriteString(w, first)
		io.WriteString(w, second)
		io.WriteString(w, `<a href="/pricing">`)
	}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, esRequest("GET", "/x"))
	if rec.Code != http.StatusAccepted || rec.Body.String() != first+second+`<a href="/pricing">` {
		t.Fatalf("got %d %q", rec.Code, rec.Body.String())
	}
	if ct := rec.Result().Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/plain") {
		t.Fatalf("Content-Type = %q, want text/plain", ct)
	}
}

// net/http fixes the header at WriteHeader: a header set after it is
// ignored, trailers aside. A deferred status must not let a late
// Content-Encoding or Content-Type reach the response.
func TestHeadersAfterWriteHeaderIgnored(t *testing.T) {
	for _, typed := range []bool{true, false} {
		h := Middleware()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if typed {
				w.Header().Set("Content-Type", "text/html")
			}
			w.Header().Set("Trailer", "X-Sum")
			w.WriteHeader(http.StatusOK)
			w.Header().Set("Content-Encoding", "gzip")
			w.Header().Set("X-Late", "1")
			if !typed {
				w.Header().Set("Content-Type", "application/json")
			}
			io.WriteString(w, `<html><a href="/pricing">p</a>`)
			w.Header().Set("X-Sum", "abc")
		}))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, esRequest("GET", "/x"))
		res := rec.Result()
		if got := rec.Body.String(); got != `<html><a href="/es/pricing">p</a>` {
			t.Fatalf("typed=%v: got %q", typed, got)
		}
		if v := res.Header.Get("Content-Encoding"); v != "" {
			t.Fatalf("typed=%v: late Content-Encoding %q reached the response", typed, v)
		}
		if v := res.Header.Get("X-Late"); v != "" {
			t.Fatalf("typed=%v: late X-Late %q reached the response", typed, v)
		}
		if ct := res.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
			t.Fatalf("typed=%v: Content-Type = %q, want text/html", typed, ct)
		}
		if v := res.Trailer.Get("X-Sum"); v != "abc" {
			t.Fatalf("typed=%v: trailer X-Sum = %q, want abc", typed, v)
		}
	}
}

func TestEveryRefreshLineGainsPrefix(t *testing.T) {
	h := Middleware()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Add("Refresh", "0;url=/a")
		w.Header().Add("Refresh", "5;url=/b")
		w.WriteHeader(http.StatusOK)
	}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, esRequest("GET", "/x"))
	got := rec.Header().Values("Refresh")
	if len(got) != 2 || got[0] != "0;url=/es/a" || got[1] != "5;url=/es/b" {
		t.Fatalf("Refresh lines = %q", got)
	}
}

type sniffRecorder struct{ *httptest.ResponseRecorder }

func (*sniffRecorder) FlushError() error { return io.ErrClosedPipe }

type failedSniffWrite struct{ *sniffRecorder }

func (*failedSniffWrite) Write([]byte) (int, error) { return 0, io.ErrShortWrite }

func TestFlushReportsSniffAndStreamErrors(t *testing.T) {
	for _, want := range []error{io.ErrShortWrite, io.ErrClosedPipe} {
		rec := &sniffRecorder{httptest.NewRecorder()}
		var dst http.ResponseWriter = rec
		if want == io.ErrShortWrite {
			dst = &failedSniffWrite{rec}
		}
		h := Middleware()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if _, err := io.WriteString(w, "plain"); err != nil {
				t.Fatal(err)
			}
			if err := http.NewResponseController(w).Flush(); !errors.Is(err, want) {
				t.Errorf("flush after sniffing: got %v, want %v", err, want)
			}
			if want == io.ErrClosedPipe && rec.Body.String() != "plain" {
				t.Errorf("held body at flush = %q", rec.Body.String())
			}
		}))
		h.ServeHTTP(dst, esRequest("GET", "/x"))
	}
}

func TestFlushHoldsBufferedHTML(t *testing.T) {
	rec := httptest.NewRecorder()
	h := Middleware()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		io.WriteString(w, `<a href="/pricing">p</a>`)
		if err := http.NewResponseController(w).Flush(); err != nil {
			t.Fatal(err)
		}
		if rec.Flushed || rec.Body.Len() != 0 {
			t.Fatalf("a flush reached the client before the HTML was rewritten: %q", rec.Body.String())
		}
	}))
	h.ServeHTTP(rec, esRequest("GET", "/x"))
	if got := rec.Body.String(); got != `<a href="/es/pricing">p</a>` {
		t.Fatalf("got %q", got)
	}
}

func TestFlushWhileSniffingSettlesTheType(t *testing.T) {
	h := Middleware()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		io.WriteString(w, `<html><a href="/pricing">`)
		http.NewResponseController(w).Flush()
		io.WriteString(w, `p</a>`)
	}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, esRequest("GET", "/x"))
	if got := rec.Body.String(); got != `<html><a href="/es/pricing">p</a>` {
		t.Fatalf("got %q", got)
	}
	if ct := rec.Result().Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Fatalf("Content-Type = %q, want text/html", ct)
	}
}

func TestInformationalStatusPassesThrough(t *testing.T) {
	h := Middleware()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusEarlyHints)
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(http.StatusCreated)
		io.WriteString(w, `<a href="/pricing">p</a>`)
	}))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.ServeHTTP(w, r.WithContext(esRequest("GET", "/x").Context()))
	}))
	defer srv.Close()
	res, err := http.Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	if res.StatusCode != http.StatusCreated || string(body) != `<a href="/es/pricing">p</a>` {
		t.Fatalf("got %d %q", res.StatusCode, body)
	}
}
