//gofastr:test-reads framework/docs/content/runtime-contract.md

package urlprefix

import (
	"compress/gzip"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/i18n"
)

func esRequest(method, target string) *http.Request {
	r := httptest.NewRequest(method, target, nil)
	return r.WithContext(i18n.WithPathLocale(context.Background(), i18n.PathLocales{Default: "en", Prefixed: []string{"es"}}, "es"))
}

func serveES(method string, fn http.HandlerFunc) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	Middleware()(fn).ServeHTTP(rec, esRequest(method, "/x"))
	return rec
}

func assertRewrittenHeader(t *testing.T, header, value, want string) {
	t.Helper()
	rec := serveES("POST", func(w http.ResponseWriter, _ *http.Request) { w.Header().Set(header, value) })
	if got := rec.Header().Get(header); got != want {
		t.Fatalf("%s = %q, want %q", header, got, want)
	}
}

func TestMiddlewareRewritesHTML(t *testing.T) {
	rec := serveES("GET", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Length", "26")
		io.WriteString(w, `<a href="/pricing">p</a>`)
	})
	if rec.Body.String() != `<a href="/es/pricing">p</a>` || rec.Header().Get("Content-Length") != "" {
		t.Fatalf("body=%q cl=%q", rec.Body.String(), rec.Header().Get("Content-Length"))
	}
}

func TestMiddlewareRewritesMixedCaseHTML(t *testing.T) {
	for _, tt := range []struct{ name, ct string }{
		{"mixed_case", "tExT/HtMl"}, {"parameters", "Text/HTML; charset=utf-8"},
		{"missing_semicolon", "text/html charset=utf-8"}, {"whitespace", " text/html ; charset=utf-8"},
		{"trailing_whitespace", "text/html \t"}, {"malformed_parameter", "text/html; charset"},
		{"mixed_case_malformed_parameter", "Text/HTML; charset"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			rec := serveES("GET", func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", tt.ct)
				io.WriteString(w, `<a href="/pricing">p</a>`)
			})
			if rec.Body.String() != `<a href="/es/pricing">p</a>` {
				t.Fatalf("got %q", rec.Body.String())
			}
		})
	}
}

func TestMiddlewareRejectsInvalidHTMLMediaType(t *testing.T) {
	for _, ct := range []string{"", "text/htmlish", "application/json", "application/xhtml+xml"} {
		t.Run(ct, func(t *testing.T) {
			const body = `<a href="/pricing">p</a>`
			rec := serveES("GET", func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", ct)
				io.WriteString(w, body)
			})
			if rec.Body.String() != body {
				t.Fatalf("got %q", rec.Body.String())
			}
		})
	}
}

func TestMiddlewareSniffsUntypedHTML(t *testing.T) {
	rec := serveES("GET", func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, `<!doctype html><a href="/pricing">p</a>`)
	})
	if !strings.Contains(rec.Body.String(), `/es/pricing`) {
		t.Fatalf("got %q", rec.Body.String())
	}
}

func TestStatusFirstUntypedHTMLRewritten(t *testing.T) {
	rec := serveES("GET", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		io.WriteString(w, `<html><a href="/p`)
		io.WriteString(w, `ricing">p</a>`)
	})
	if rec.Code != http.StatusCreated || rec.Body.String() != `<html><a href="/es/pricing">p</a>` || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/html") {
		t.Fatalf("code=%d ct=%q body=%q", rec.Code, rec.Header().Get("Content-Type"), rec.Body.String())
	}
}

func TestStatusFirstOtherBodiesPass(t *testing.T) {
	body := `{"href":"/pricing"}`
	rec := serveES("GET", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusAccepted)
		io.WriteString(w, body)
	})
	if rec.Code != http.StatusAccepted || rec.Body.String() != body {
		t.Fatalf("got %d %q", rec.Code, rec.Body.String())
	}
	rec = serveES("GET", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusCreated) })
	if rec.Code != http.StatusCreated {
		t.Fatalf("bodyless status = %d, want 201", rec.Code)
	}
}

func TestNilContentTypeStaysUnsniffed(t *testing.T) {
	body := `<a href="/pricing">p</a>`
	for _, statusFirst := range []bool{true, false} {
		rec := serveES("GET", func(w http.ResponseWriter, _ *http.Request) {
			w.Header()["Content-Type"] = nil
			if statusFirst {
				w.WriteHeader(http.StatusOK)
			}
			io.WriteString(w, body)
		})
		if rec.Body.String() != body || rec.Header().Get("Content-Type") != "" {
			t.Fatalf("statusFirst=%v: ct=%q body=%q", statusFirst, rec.Header().Get("Content-Type"), rec.Body.String())
		}
	}
}

func TestMiddlewarePassesOtherTypes(t *testing.T) {
	body := `{"href":"/pricing"}`
	rec := serveES("GET", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, body)
	})
	if rec.Body.String() != body {
		t.Fatalf("got %q", rec.Body.String())
	}
}

func TestMiddlewareSkipsEncodedBodies(t *testing.T) {
	rec := serveES("GET", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Header().Set("Content-Encoding", "gzip")
		gz := gzip.NewWriter(w)
		io.WriteString(gz, `<a href="/pricing">p</a>`)
		gz.Close()
	})
	zr, err := gzip.NewReader(rec.Body)
	if err != nil {
		t.Fatalf("body not gzip: %v", err)
	}
	if b, _ := io.ReadAll(zr); string(b) != `<a href="/pricing">p</a>` {
		t.Fatalf("got %q", b)
	}
}

func TestLocationGainsPrefix(t *testing.T) {
	rec := serveES("POST", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Gofastr-Location", "/orders/7")
		http.Redirect(w, r, "/login?next=%2Fx", http.StatusSeeOther)
	})
	if rec.Header().Get("Location") != "/es/login?next=%2Fx" || rec.Header().Get("X-Gofastr-Location") != "/es/orders/7" {
		t.Fatalf("Location=%q X=%q", rec.Header().Get("Location"), rec.Header().Get("X-Gofastr-Location"))
	}
}

func TestPushStateGainsPrefix(t *testing.T) {
	assertRewrittenHeader(t, "X-Gofastr-Push-State", "/orders?page=2", "/es/orders?page=2")
}

func TestLocationWithoutBody(t *testing.T) {
	assertRewrittenHeader(t, "X-Gofastr-Location", "/orders/7", "/es/orders/7")
}

func TestDocumentHeaderGainsPrefix(t *testing.T) {
	for _, c := range [][2]string{
		{"http://example.com/login", "http://example.com/es/login"},
		{"https://idp.example/login", "https://idp.example/login"},
	} {
		rec := serveES("GET", func(w http.ResponseWriter, _ *http.Request) { w.Header().Set("X-Gofastr-Document", c[0]) })
		if got := rec.Header().Get("X-Gofastr-Document"); got != c[1] {
			t.Errorf("X-Gofastr-Document %q -> %q, want %q", c[0], got, c[1])
		}
	}
}

func TestRefreshHeaderGainsPrefix(t *testing.T) {
	for _, c := range refreshCases {
		rec := serveES("GET", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Refresh", c.in)
			w.WriteHeader(http.StatusOK)
		})
		if got := rec.Header().Get("Refresh"); got != c.want {
			t.Errorf("Refresh %q -> %q, want %q", c.in, got, c.want)
		}
	}
}

func TestContentLocationGainsPrefix(t *testing.T) {
	for _, c := range [][2]string{
		{"/orders/7", "/es/orders/7"}, {"/es/orders/7", "/es/orders/7"},
		{"http://example.com/orders/7", "http://example.com/es/orders/7"},
		{"https://cdn.example/orders/7", "https://cdn.example/orders/7"},
		{"//cdn.example/orders/7", "//cdn.example/orders/7"},
	} {
		rec := serveES("POST", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Location", c[0])
			w.WriteHeader(http.StatusCreated)
		})
		if got := rec.Header().Get("Content-Location"); got != c[1] {
			t.Errorf("Content-Location %q -> %q, want %q", c[0], got, c[1])
		}
	}
}

func TestLinkHeaderLeftAlone(t *testing.T) {
	const in = `</app.css>; rel=preload; as=style, </orders?page=2>; rel="next"`
	rec := serveES("GET", func(w http.ResponseWriter, _ *http.Request) { w.Header().Set("Link", in) })
	if got := rec.Header().Get("Link"); got != in {
		t.Fatalf("Link = %q, want unchanged", got)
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
		httptest.NewRequest("GET", "/x", nil).WithContext(i18n.WithPathLocale(context.Background(), i18n.PathLocales{Default: "en", Prefixed: []string{"es"}}, "en")),
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		if rec.Body.String() != in {
			t.Fatalf("got %q", rec.Body.String())
		}
	}
}

func TestMiddlewareFlushKeepsBuffer(t *testing.T) {
	rec := serveES("GET", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		io.WriteString(w, `<a href="/p`)
		http.NewResponseController(w).Flush()
		io.WriteString(w, `ricing">p</a>`)
	})
	if rec.Body.String() != `<a href="/es/pricing">p</a>` {
		t.Fatalf("got %q", rec.Body.String())
	}
}

func checkSplitSniff(t *testing.T, p1, p2, want string) {
	t.Helper()
	for _, statusFirst := range []bool{true, false} {
		rec := serveES("GET", func(w http.ResponseWriter, _ *http.Request) {
			if statusFirst {
				w.WriteHeader(http.StatusCreated)
			}
			io.WriteString(w, p1)
			io.WriteString(w, p2)
		})
		if rec.Body.String() != want || !strings.HasPrefix(rec.Result().Header.Get("Content-Type"), "text/html") {
			t.Fatalf("statusFirst=%v: ct=%q body=%q", statusFirst, rec.Result().Header.Get("Content-Type"), rec.Body.String())
		}
	}
}

func TestSniffSkipsLeadingWhitespace(t *testing.T) {
	checkSplitSniff(t, "\n  ", `<html><a href="/pricing">p</a>`, "\n  "+`<html><a href="/es/pricing">p</a>`)
}

func TestSniffSpansSplitWrites(t *testing.T) {
	checkSplitSniff(t, `<ht`, `ml><a href="/pricing">p</a>`, `<html><a href="/es/pricing">p</a>`)
}

func TestSniffHeldBytesForwarded(t *testing.T) {
	first, second := strings.Repeat("a", 300), strings.Repeat("b", 300)
	rec := serveES("GET", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusAccepted)
		io.WriteString(w, first)
		io.WriteString(w, second)
		io.WriteString(w, `<a href="/pricing">`)
	})
	if rec.Code != http.StatusAccepted || rec.Body.String() != first+second+`<a href="/pricing">` || !strings.HasPrefix(rec.Result().Header.Get("Content-Type"), "text/plain") {
		t.Fatalf("code=%d ct=%q", rec.Code, rec.Result().Header.Get("Content-Type"))
	}
}

func TestHeadersAfterWriteHeaderIgnored(t *testing.T) {
	for _, typed := range []bool{true, false} {
		rec := serveES("GET", func(w http.ResponseWriter, _ *http.Request) {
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
		})
		res := rec.Result()
		if rec.Body.String() != `<html><a href="/es/pricing">p</a>` || res.Header.Get("Content-Encoding") != "" || res.Header.Get("X-Late") != "" || !strings.HasPrefix(res.Header.Get("Content-Type"), "text/html") || res.Trailer.Get("X-Sum") != "abc" {
			t.Fatalf("typed=%v unexpected response: body=%q hdr=%v tr=%v", typed, rec.Body.String(), res.Header, res.Trailer)
		}
	}
}

func TestEveryRefreshLineGainsPrefix(t *testing.T) {
	rec := serveES("GET", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Add("Refresh", "0;url=/a")
		w.Header().Add("Refresh", "5;url=/b")
		w.WriteHeader(http.StatusOK)
	})
	if got := rec.Header().Values("Refresh"); len(got) != 2 || got[0] != "0;url=/es/a" || got[1] != "5;url=/es/b" {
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
		Middleware()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if _, err := io.WriteString(w, "plain"); err != nil {
				t.Fatal(err)
			}
			if err := http.NewResponseController(w).Flush(); !errors.Is(err, want) {
				t.Errorf("flush: got %v, want %v", err, want)
			}
			if want == io.ErrClosedPipe && rec.Body.String() != "plain" {
				t.Errorf("held body = %q", rec.Body.String())
			}
		})).ServeHTTP(dst, esRequest("GET", "/x"))
	}
}

func TestFlushHoldsBufferedHTML(t *testing.T) {
	rec := httptest.NewRecorder()
	Middleware()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		io.WriteString(w, `<a href="/pricing">p</a>`)
		if err := http.NewResponseController(w).Flush(); err != nil {
			t.Fatal(err)
		}
		if rec.Flushed || rec.Body.Len() != 0 {
			t.Fatalf("flush reached client early: %q", rec.Body.String())
		}
	})).ServeHTTP(rec, esRequest("GET", "/x"))
	if rec.Body.String() != `<a href="/es/pricing">p</a>` {
		t.Fatalf("got %q", rec.Body.String())
	}
}

func TestFlushWhileSniffingSettlesTheType(t *testing.T) {
	rec := serveES("GET", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		io.WriteString(w, `<html><a href="/pricing">`)
		http.NewResponseController(w).Flush()
		io.WriteString(w, `p</a>`)
	})
	if rec.Body.String() != `<html><a href="/es/pricing">p</a>` || !strings.HasPrefix(rec.Result().Header.Get("Content-Type"), "text/html") {
		t.Fatalf("ct=%q body=%q", rec.Result().Header.Get("Content-Type"), rec.Body.String())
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

func TestWriterRecognizesHTMLMediaType(t *testing.T) {
	for _, tt := range []struct{ mediaType, want string }{
		{"Text/HTML; Charset=UTF-8", "/es/menu"},
		{"text/html-fragment", "/menu"},
	} {
		t.Run(tt.mediaType, func(t *testing.T) {
			rec := httptest.NewRecorder()
			w := &writer{ResponseWriter: rec, rule: es}
			w.Header().Set("Content-Type", tt.mediaType)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`<a href="/menu">Menu</a>`))
			w.finish()
			if !strings.Contains(rec.Body.String(), `href="`+tt.want+`"`) {
				t.Errorf("body = %q, want href %q", rec.Body.String(), tt.want)
			}
		})
	}
}

func TestSniffedStreamKeepsNoBuffer(t *testing.T) {
	rec := httptest.NewRecorder()
	w := &writer{ResponseWriter: rec, rule: es}
	part := strings.Repeat("x", 2*sniffLen)
	_, _ = w.Write([]byte(part))
	if err := w.FlushError(); err != nil {
		t.Fatalf("flush: %v", err)
	}
	if w.buf.Cap() != 0 || rec.Body.String() != part {
		t.Errorf("bufCap=%d len=%d", w.buf.Cap(), rec.Body.Len())
	}
}

var es = Rule{Prefix: "/es", Locales: []string{"en", "es", "fr-ca"}}

var notRewritten = map[string]string{
	"data-cui-bundle-href": "asset",
}

func TestURLAttrsAllCovered(t *testing.T) {
	doc, err := os.ReadFile("../../framework/docs/content/runtime-contract.md")
	if err != nil {
		t.Fatal(err)
	}
	rows := regexp.MustCompile("(?m)^\\| `(data-cui-[a-z-]+)=\"<(?:path|url)>\"`").FindAllSubmatch(doc, -1)
	if len(rows) < 5 {
		t.Fatalf("found %d URL-valued rows: table format changed", len(rows))
	}
	for _, m := range rows {
		name := string(m[1])
		if _, skip := notRewritten[name]; !skip && !slices.Contains(URLAttrs, name) {
			t.Errorf("%s takes a URL but urlprefix.URLAttrs does not rewrite it", name)
		}
	}
}

func TestPathRule(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"/pricing", "/es/pricing"}, {"/", "/es"}, {"/?q=1", "/es?q=1"}, {"/#top", "/es#top"},
		{"/a?q=1#f", "/es/a?q=1#f"}, {"/es/pricing", "/es/pricing"}, {"/es", "/es"}, {"/es?q=1", "/es?q=1"},
		{"/en/pricing", "/en/pricing"}, {"/fr-ca", "/fr-ca"}, {"/espresso", "/es/espresso"},
		{"/__gofastr/action", "/__gofastr/action"}, {"/__gofastr", "/__gofastr"},
		{"//cdn.example/x", "//cdn.example/x"}, {"https://other.example/x", "https://other.example/x"},
		{"#top", "#top"}, {"?page=2", "?page=2"}, {"relative/x", "relative/x"}, {"", ""}, {"mailto:a@b.c", "mailto:a@b.c"},
	} {
		if got := Path(c.in, es); got != c.want {
			t.Errorf("Path(%q) = %q, want %q", c.in, got, c.want)
		}
	}
	if got := Path("/x", Rule{}); got != "/x" {
		t.Errorf("empty rule changed %q", got)
	}
	if got := Path("/base/x", Rule{Prefix: "/base"}); got != "/base/x" {
		t.Errorf("Path(/base/x) under /base = %q", got)
	}
}

func TestPathKeep(t *testing.T) {
	r := es
	r.Origins = []string{"https://shop.example"}
	var asked []string
	r.Keep = func(p string) bool {
		asked = append(asked, p)
		return strings.HasPrefix(p, "/files/")
	}
	for in, want := range map[string]string{
		"/files/report.pdf": "/files/report.pdf", "/files/report.pdf?v=2#p3": "/files/report.pdf?v=2#p3",
		"https://shop.example/files/a.pdf": "https://shop.example/files/a.pdf",
		"/pricing":                         "/es/pricing", "/es/files/report.pdf": "/es/files/report.pdf",
	} {
		if got := Path(in, r); got != want {
			t.Errorf("Path(%q) = %q, want %q", in, got, want)
		}
	}
	for _, p := range asked {
		if strings.ContainsAny(p, "?#") {
			t.Errorf("Keep asked about %q with query/fragment", p)
		}
	}
	if got, want := string(HTML([]byte(`<a href="/files/x.pdf">x</a><a href="/about">a</a>`), r)), `<a href="/files/x.pdf">x</a><a href="/es/about">a</a>`; got != want {
		t.Errorf("HTML = %s, want %s", got, want)
	}
}

func TestPathOnOrigin(t *testing.T) {
	r := es
	r.Origins = []string{"https://shop.example"}
	for in, want := range map[string]string{
		"https://shop.example/x": "https://shop.example/es/x", "https://shop.example": "https://shop.example/es",
		"https://shop.example?q=1": "https://shop.example/es?q=1", "https://shop.example#top": "https://shop.example/es#top",
		"https://shop.example/es/": "https://shop.example/es/", "https://shop.examplex/x": "https://shop.examplex/x",
		"https://other.example/x": "https://other.example/x",
	} {
		if got := Path(in, r); got != want {
			t.Errorf("Path(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestPathTriesAllOrigins(t *testing.T) {
	rule := Rule{Prefix: "/es", Origins: []string{"https://shop.example", "https://shop.example.test"}}
	if got := Path("https://shop.example.test/menu", rule); got != "https://shop.example.test/es/menu" {
		t.Errorf("Path = %q", got)
	}
}

func TestEncodedLocaleNotPrefixedTwice(t *testing.T) {
	rule := Rule{Prefix: "/es", Locales: []string{"en", "es"}}
	for _, u := range []string{"/%65s/about", "/%65n/about", "/%65s", "/__%67ofastr/runtime.js", "/es%2Fpricing", "/es%2Fpricing?q=1"} {
		if got := Path(u, rule); got != u {
			t.Errorf("Path(%q) = %q, want unchanged", u, got)
		}
	}
	if got := Path("/about%2Fx", rule); got != "/es/about%2Fx" {
		t.Errorf("Path(/about%%2Fx) = %q, want /es/about%%2Fx", got)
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
	if got := string(HTML([]byte(`<template data-cui-fill="main"><a href="/next">n</a></template>`), es)); !strings.Contains(got, `href="/es/next"`) {
		t.Fatalf("template content not rewritten: %s", got)
	}
}

func TestHTMLPrefixesRequestAttributeOnImage(t *testing.T) {
	got := string(HTML([]byte(`<img src="/photo.png" data-cui-poll-src="/status">`), es))
	if !strings.Contains(got, `src="/photo.png"`) || !strings.Contains(got, `data-cui-poll-src="/es/status"`) {
		t.Errorf("HTML = %q", got)
	}
}

func TestHTMLKeepsUnfinishedMarkup(t *testing.T) {
	in := []byte(`<a href="/menu">Menu</a><div class="`)
	if got := HTML(in, es); string(got) != string(in) {
		t.Errorf("HTML = %q, want unchanged", got)
	}
}

var refreshCases = []struct{ in, want string }{
	{"0;url=/orders/7", "0;url=/es/orders/7"}, {"0; url=/orders/7", "0; url=/es/orders/7"},
	{"0; URL=/orders/7", "0; URL=/es/orders/7"}, {"0;Url = /orders/7", "0;Url = /es/orders/7"},
	{"0,url=/orders/7", "0,url=/es/orders/7"}, {"0 url=/orders/7", "0 url=/es/orders/7"},
	{"3.5;url=/orders/7", "3.5;url=/es/orders/7"}, {" 0;url=/orders/7", " 0;url=/es/orders/7"},
	{"0;/orders/7", "0;/es/orders/7"}, {"0; /orders/7", "0; /es/orders/7"}, {"0 /orders/7", "0 /es/orders/7"},
	{"0;url='/orders/7'", "0;url='/es/orders/7'"}, {`0; url="/orders/7"`, `0; url="/es/orders/7"`},
	{"0;url='/a b' ignored", "0;url='/es/a b' ignored"}, {"0;url=/?next=%2Fx", "0;url=/es?next=%2Fx"},
	{"0;url=/", "0;url=/es"}, {"0;url=/a?x=1&y=2#f", "0;url=/es/a?x=1&y=2#f"},
	{"0;url=http://example.com/orders", "0;url=http://example.com/es/orders"},
	{"0;url=/es/orders/7", "0;url=/es/orders/7"}, {"0; url='/es/orders/7'", "0; url='/es/orders/7'"},
	{"0;url=/%65s/orders", "0;url=/%65s/orders"}, {"0;url=/en/orders", "0;url=/en/orders"},
	{"0;url=http://example.com/es/orders", "0;url=http://example.com/es/orders"},
	{"0;url=https://idp.example/login", "0;url=https://idp.example/login"},
	{"0;url=//evil.example/x", "0;url=//evil.example/x"}, {"0;url=orders", "0;url=orders"},
	{"0;url=?page=2", "0;url=?page=2"}, {"0;url=/__gofastr/sse", "0;url=/__gofastr/sse"},
	{"0;url=", "0;url="}, {"0;url", "0;url"}, {"5", "5"}, {"5;", "5;"}, {"", ""},
	{"0;url /orders", "0;url /orders"}, {"url=/orders", "url=/orders"},
	{"/orders", "/orders"}, {"0x;url=/orders", "0x;url=/orders"},
}

func TestRefreshRule(t *testing.T) {
	r := es
	r.Origins = []string{"http://example.com"}
	for _, c := range refreshCases {
		if got := Refresh(c.in, r); got != c.want {
			t.Errorf("Refresh(%q) = %q, want %q", c.in, got, c.want)
		}
		if got := Refresh(c.in, Rule{}); got != c.in {
			t.Errorf("empty rule changed %q to %q", c.in, got)
		}
	}
}

func TestRefreshRuleIdempotent(t *testing.T) {
	for _, c := range refreshCases {
		once := Refresh(c.in, es)
		if twice := Refresh(once, es); twice != once {
			t.Errorf("Refresh(Refresh(%q)) = %q, want %q", c.in, twice, once)
		}
	}
}

func TestMetaRefreshGainsPrefix(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{`<meta http-equiv="refresh" content="0;url=/orders?a=1&amp;b=2">`, `content="0;url=/es/orders?a=1&amp;b=2"`},
		{`<META HTTP-EQUIV="Refresh" CONTENT="0; URL='/orders'">`, `content="0; URL=&#39;/es/orders&#39;"`},
		{`<meta content="2;/orders" http-equiv=refresh>`, `content="2;/es/orders"`},
	} {
		if got := string(HTML([]byte(c.in), es)); !strings.Contains(got, c.want) {
			t.Errorf("HTML(%s) = %s, want %s", c.in, got, c.want)
		}
	}
	for _, in := range []string{
		`<meta http-equiv="refresh" content="0;url=/es/orders">`,
		`<meta http-equiv="refresh" content="0; url='/es/orders'">`,
		`<meta http-equiv="refresh" content="0;url=https://idp.example/x">`,
		`<meta http-equiv="refresh" content="0;url=//evil.example/x">`,
		`<meta http-equiv="refresh" content="30">`,
		`<meta name="description" content="0;url=/orders">`,
		`<meta http-equiv="content-security-policy" content="default-src /orders">`,
		`<meta property="og:url" content="/orders">`,
	} {
		if got := string(HTML([]byte(in), es)); got != in {
			t.Errorf("HTML(%s) = %s, want unchanged", in, got)
		}
	}
}

var benchRule = Rule{Prefix: "/es", Locales: []string{"en", "es", "pt-br"}}

func benchPage() []byte {
	var b strings.Builder
	b.WriteString(`<!doctype html><html><head><link rel="stylesheet" href="/__gofastr/app.css"><style>.x{color:red}</style></head><body><nav><a href="/">Home</a><a href="/orders">Orders</a><a href="/es/orders" hreflang="es">ES</a></nav><table>`)
	for i := range 200 {
		n := strings.Repeat("x", i%7+1)
		b.WriteString(`<tr><td><a href="/orders/` + n + `" data-cui-rpc="/orders/` + n + `/rpc">Order ` + n + `</a></td><td><img src="/static/` + n + `.png" alt=""></td><td><form action="/orders/` + n + `/delete" method="post"><button>Delete</button></form></td></tr>`)
	}
	b.WriteString(`</table><script>window.x = "/orders";</script></body></html>`)
	return []byte(b.String())
}

func BenchmarkHTML(b *testing.B) {
	page := benchPage()
	b.SetBytes(int64(len(page)))
	b.ReportAllocs()
	for b.Loop() {
		HTML(page, benchRule)
	}
}

func BenchmarkPath(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		Path("/orders/42?tab=items", benchRule)
	}
}

func TestHTMLScannerEdgeCases(t *testing.T) {
	cases := []struct{ in, want string }{
		{`<!-- <a href="/a"> -->`, `<!-- <a href="/a"> -->`},
		{`<!--><a href="/a">`, `<!--><a href="/es/a">`},
		{`<!---><a href="/a">`, `<!---><a href="/es/a">`},
		{`<!-- unterminated <a href="/a">`, `<!-- unterminated <a href="/a">`},
		{`<!DOCTYPE html><a href="/a">`, `<!DOCTYPE html><a href="/es/a">`},
		{`<!DOCTYPE unterminated`, `<!DOCTYPE unterminated`},
		{`<![CDATA[<a href="/a">]]><a href="/b">`, `<![CDATA[<a href="/a">]]><a href="/es/b">`},
		{`<![CDATA[unterminated`, `<![CDATA[unterminated`},
		{`<?xml href="/a"?><a href="/b">`, `<?xml href="/a"?><a href="/es/b">`},
		{`<!bogus href="/a"><a href="/b">`, `<!bogus href="/a"><a href="/es/b">`},
		{`<area href="/a" /><a href=/b><a href='/c"d'><a href="/"><a href="/__gofastr/app.css"><input disabled>`, `<area href="/es/a" /><a href="/es/b"><a href="/es/c&#34;d"><a href="/es"><a href="/__gofastr/app.css"><input disabled>`},
		{`<a href="/%65s/orders"><a href="/%61bc/x"><a href="/es?q=1"><a href="/en/x"><a href="//evil.example/x">`, `<a href="/%65s/orders"><a href="/es/%61bc/x"><a href="/es?q=1"><a href="/en/x"><a href="//evil.example/x">`},
		{`<a href="/a?x=1&amp;y=&lt;2&gt;&quot;3&quot;&#39;4&#39;">`, `<a href="/es/a?x=1&amp;y=&lt;2&gt;&#34;3&#34;&#39;4&#39;">`},
		{`<a / href="/a"><a =x href="/b"><meta http-equiv="refresh" content>`, `<a / href="/es/a"><a =x href="/es/b"><meta http-equiv="refresh" content>`},
		{`<script>var s="</scriptx></scrip><a href='/a'>";</script ><a href="/b">`, `<script>var s="</scriptx></scrip><a href='/a'>";</script ><a href="/es/b">`},
		{`<script></script `, `<script></script `},
		{`<textarea><a href="/a">`, `<textarea><a href="/a">`},
		{`<plaintext><a href="/a"></plaintext><a href="/b">`, `<plaintext><a href="/a"></plaintext><a href="/b">`},
		{`<a href="/a"`, `<a href="/a"`},
		{`<div data-cui-rpc="/a" data-cui-foo="/b" href="/c"></div>`, `<div data-cui-rpc="/es/a" data-cui-foo="/b" href="/c"></div>`},
		{`a < b && 1 <2`, `a < b && 1 <2`},
		{`text <`, `text <`},
		{`</a`, `</a`},
		{``, ``},
	}
	for _, c := range cases {
		if got := string(HTML([]byte(c.in), es)); got != c.want {
			t.Errorf("HTML(%q) = %q, want %q", c.in, got, c.want)
		}
	}
	rec := httptest.NewRecorder()
	rw := &writer{ResponseWriter: rec, rule: es}
	rw.Flush()
	if rw.Unwrap() != rec {
		t.Fatalf("Unwrap=%v want %v", rw.Unwrap(), rec)
	}
}

func TestHTMLPreservesAmbiguousAttrEntities(t *testing.T) {
	es := Rule{Prefix: "/es", Locales: []string{"en", "es"}}
	cases := []struct{ in, want string }{
		{`<a href="/search?a=1&notin=2">x</a>`, `<a href="/es/search?a=1&amp;notin=2">x</a>`},
		{`<a href="/search?a=1&copy=2">x</a>`, `<a href="/es/search?a=1&amp;copy=2">x</a>`},
		{`<a href="/search?a=1&amp;b=2">x</a>`, `<a href="/es/search?a=1&amp;b=2">x</a>`},
		{`<a href="/search?a=1&notvalid;">x</a>`, `<a href="/es/search?a=1&amp;notvalid;">x</a>`},
		{`<a href='/search?a=1&notin=2'>x</a>`, `<a href="/es/search?a=1&amp;notin=2">x</a>`},
		{`<a href=/search?a=1&notin=2>x</a>`, `<a href="/es/search?a=1&amp;notin=2">x</a>`},
		{`<a href="/search?a=1&copy">x</a>`, `<a href="/es/search?a=1©">x</a>`},
		{`<script/><a href="/inside">x</a></script><a href="/after">y</a>`, `<script/><a href="/inside">x</a></script><a href="/es/after">y</a>`},
		{`<!-- comment --!><a href="/after">y</a>`, `<!-- comment --!><a href="/es/after">y</a>`},
	}
	for _, c := range cases {
		if got := string(HTML([]byte(c.in), es)); got != c.want {
			t.Errorf("HTML(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}
