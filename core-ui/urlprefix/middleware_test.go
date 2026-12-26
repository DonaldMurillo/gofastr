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
