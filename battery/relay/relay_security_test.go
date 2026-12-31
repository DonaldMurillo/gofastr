package relay

import (
	"bufio"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"net/textproto"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/framework/embed"
)

func catchPanic(fn func()) (msg string) {
	defer func() { msg, _ = recover().(string) }()
	fn()
	return ""
}

func TestValidateTailRejectsHostileForms(t *testing.T) {
	for _, tail := range []string{"../x", "a/../../x", "e/..", "a\\b", "a\x00b", "a\x01b", "a\x1fb", "a\x7fb", "a#b", "a//b", "/abs", "a/b/../../../c"} {
		expect(t, validateTail(tail, false) != nil, "accepted %q", tail)
	}
	for _, tail := range []string{"a/b.js", "lib/app.js", "x"} {
		expect(t, validateTail(tail, true) != nil, "rawEncoded accepted %q", tail)
	}
	for _, tail := range []string{"", "a.js", "lib/app.js", "v1/x.y-z_1.js"} {
		expect(t, validateTail(tail, false) == nil, "rejected %q", tail)
	}
}

func TestHostileTailsRejectedOrStayOnHost(t *testing.T) {
	base, cap := startRelayCap(t, defaultCfg)
	res, _ := getURL(t, base+"/__gofastr/t/e/x")
	_, _, upstreamHost, _, _ := cap.snapshot()
	assert(t, res.StatusCode == http.StatusOK && upstreamHost != "", "setup failed")
	for _, tail := range []string{"..%2F..%2Fkeys", "%2e%2e/admin", "a%2Fb", "%2f%2fevil.example", "a%5Cb", "a%00b", "a%01b", "a%1fb", "a%23b", "../../../etc/passwd"} {
		res, _ := getURL(t, base+"/__gofastr/t/e/"+tail)
		assert(t, res.StatusCode != http.StatusOK, "smuggled tail %q returned 200", tail)
	}
	for _, tail := range []string{"https://evil.example", "http://evil.example", "//evil.example", "https:////evil.example", "@evil.example/x", "evil.example:8443/x"} {
		if res, _ := getURL(t, base+"/__gofastr/t/e/"+tail); res.StatusCode == http.StatusOK {
			_, uri, host, _, _ := cap.snapshot()
			assert(t, host == upstreamHost && strings.HasPrefix(uri, "/cdn/"), "tail %q escaped: host=%q uri=%q", tail, host, uri)
		}
	}
}

func TestRawFragmentTailRefused(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	t.Cleanup(up.Close)
	rec := httptest.NewRecorder()
	newRelayApp(t, defaultCfg(up.URL+"/cdn")).Router().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/__gofastr/t/e/lib.js#frag", nil))
	assert(t, rec.Code == http.StatusBadRequest, "status = %d, want 400", rec.Code)
}

func TestNewPanicsOnBadUpstream(t *testing.T) {
	for _, up := range []string{
		"", "notaurl", "ftp://example.com/x", "https://user:pw@example.com", "https://example.com?q=1", "https://example.com#frag",
		"http://example.com", "http://192.168.1.4", "https://10.0.0.5", "https://192.168.1.4", "https://172.16.3.3",
		"https://169.254.169.254", "https://100.64.0.1", "https://host.internal", "https://metadata.google.internal", "https://[fd00::1]",
	} {
		got := catchPanic(func() { New(Config{Routes: []Route{{Prefix: "e/", Upstream: up, Methods: []string{"GET"}}}}) })
		expect(t, strings.Contains(got, "relay:"), "New(%q) panic = %q", up, got)
	}
}

func TestNewAcceptsLoopbackAndHTTPS(t *testing.T) {
	for _, up := range []string{"http://127.0.0.1:9999", "http://localhost:9999", "http://[::1]:9999", "https://example.com", "https://example.com/cdn", "https://203.0.113.7"} {
		r := New(Config{Routes: []Route{{Prefix: "e/", Upstream: up, Methods: []string{"GET"}}}})
		expect(t, r != nil && r.Name() == "relay", "New(%q) = %v", up, r)
	}
}

func TestResolvedPrivateUpstreamRefused(t *testing.T) {
	assert(t, validateUpstreamURL("https://acme.dev", func(string) ([]net.IP, error) {
		return []net.IP{net.ParseIP("203.0.113.7"), net.ParseIP("10.0.0.7")}, nil
	}) != nil, "private IP accepted")
	noErr(t, validateUpstreamURL("https://acme.dev", func(string) ([]net.IP, error) { return []net.IP{net.ParseIP("203.0.113.7")}, nil }))
	noErr(t, validateUpstreamURL("https://acme.dev", func(string) ([]net.IP, error) { return nil, net.UnknownNetworkError("dns") }))
}

func TestNewPanicsOnBadRouteConfig(t *testing.T) {
	for name, r := range map[string]Route{
		"empty prefix":      {Upstream: "https://example.com", Methods: []string{"GET"}},
		"traversal prefix":  {Prefix: "../x", Upstream: "https://example.com", Methods: []string{"GET"}},
		"dot-dot segment":   {Prefix: "e/..", Upstream: "https://example.com", Methods: []string{"GET"}},
		"empty segment":     {Prefix: "a//b", Upstream: "https://example.com", Methods: []string{"GET"}},
		"absolute prefix":   {Prefix: "/abs", Upstream: "https://example.com", Methods: []string{"GET"}},
		"encoded prefix":    {Prefix: "a%2fb", Upstream: "https://example.com", Methods: []string{"GET"}},
		"control prefix":    {Prefix: "a\x01b", Upstream: "https://example.com", Methods: []string{"GET"}},
		"backslash prefix":  {Prefix: `a\b`, Upstream: "https://example.com", Methods: []string{"GET"}},
		"empty methods":     {Prefix: "e/", Upstream: "https://example.com"},
		"lowercase method":  {Prefix: "e/", Upstream: "https://example.com", Methods: []string{"get"}},
		"method with space": {Prefix: "e/", Upstream: "https://example.com", Methods: []string{"POS T"}},
		"negative body cap": {Prefix: "e/", Upstream: "https://example.com", Methods: []string{"GET"}, MaxBodyBytes: -1},
	} {
		got := catchPanic(func() { New(Config{Routes: []Route{r}}) })
		expect(t, strings.Contains(got, "relay:"), "New(%s) panic = %q", name, got)
	}
	expect(t, catchPanic(func() {
		New(Config{Routes: []Route{
			{Prefix: "e/", Upstream: "https://example.com", Methods: []string{"GET"}},
			{Prefix: "e/", Upstream: "https://other.example.com", Methods: []string{"POST"}},
		}})
	}) != "", "duplicate prefix did not panic")
}

func TestNewPanicsOnBadPath(t *testing.T) {
	for _, p := range []string{"/__gofastr", "/__gofastr/", "/__gofastr/sse", "/__gofastr/runtime.js/x", "t/e", "/t/", "/a//b", "/a/../b", "/a%2Fb", "/a b"} {
		got := catchPanic(func() {
			New(Config{Path: p, Routes: []Route{{Prefix: "e/", Upstream: "https://example.com", Methods: []string{"GET"}}}})
		})
		expect(t, strings.Contains(got, "relay:"), "New(path=%q) panic = %q", p, got)
	}
}

func TestNoRoutesPanics(t *testing.T) {
	assert(t, catchPanic(func() { New(Config{Path: "/t"}) }) != "", "zero routes did not panic")
}

func TestRouteConfigRequiresLiteralPaths(t *testing.T) {
	for _, value := range []string{"{id}", "a{b", "a}b", "{$}", "cost$", "v/{rest...}/"} {
		for _, mount := range []bool{false, true} {
			cfg := Config{Routes: []Route{{Prefix: "event", Upstream: "https://example.com", Methods: []string{"GET"}}}}
			if mount {
				cfg.Path = "/api/" + strings.TrimSuffix(value, "/")
			} else {
				cfg.Routes[0].Prefix = value
			}
			expect(t, strings.Contains(catchPanic(func() { New(cfg) }), "literal"), "mount=%v value=%q", mount, value)
		}
	}
}

func TestSemicolonQuerySanitized(t *testing.T) {
	base, cap := startRelayCap(t, defaultCfg)
	for _, rawQuery := range []string{"a=1;admin=true", "a=%zz&b=2"} {
		getURL(t, base+"/__gofastr/t/e/x?"+rawQuery)
		_, uri, _, _, _ := cap.snapshot()
		expect(t, !strings.Contains(uri, ";") && !strings.Contains(uri, "%zz"), "query %q -> %q", rawQuery, uri)
	}
	getURL(t, base+"/__gofastr/t/e/x?a=1&b=2")
	_, uri, _, _, _ := cap.snapshot()
	expect(t, uri == "/cdn/x?a=1&b=2", "normal query = %q", uri)
}

func TestGuardedDialRejectsDNSRebindingToLoopback(t *testing.T) {
	dialCalls := 0
	dial := guardedDialContext(
		func(context.Context, string) ([]net.IPAddr, error) {
			return []net.IPAddr{{IP: net.ParseIP("127.0.0.1")}}, nil
		},
		func(context.Context, string, string) (net.Conn, error) {
			dialCalls++
			return nil, errors.New("unreachable")
		},
	)
	_, err := dial(context.Background(), "tcp", "vendor.example:443")
	assert(t, err != nil && dialCalls == 0, "err=%v calls=%d", err, dialCalls)
}

func TestGuardedDialUsesValidatedIPForPublicHost(t *testing.T) {
	var gotAddr string
	stop := errors.New("stop")
	dial := guardedDialContext(
		func(context.Context, string) ([]net.IPAddr, error) {
			return []net.IPAddr{{IP: net.ParseIP("8.8.8.8")}}, nil
		},
		func(_ context.Context, _, addr string) (net.Conn, error) { gotAddr = addr; return nil, stop },
	)
	_, err := dial(context.Background(), "tcp", "vendor.example:443")
	assert(t, errors.Is(err, stop) && gotAddr == "8.8.8.8:443", "err=%v addr=%q", err, gotAddr)
}

func TestGuardedDialRejectsUnsafeResolutions(t *testing.T) {
	for _, tc := range []struct {
		name, addr string
		ips        []net.IPAddr
	}{
		{"localhost off loopback", "api.localhost:80", []net.IPAddr{{IP: net.ParseIP("8.8.8.8")}}},
		{"bare localhost private", "localhost:80", []net.IPAddr{{IP: net.ParseIP("10.0.0.1")}}},
		{"nil address", "vendor.example:443", []net.IPAddr{{IP: nil}}},
		{"mixed public and internal", "vendor.example:443", []net.IPAddr{{IP: net.ParseIP("8.8.8.8")}, {IP: net.ParseIP("10.0.0.1")}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dialCalls := 0
			dial := guardedDialContext(
				func(context.Context, string) ([]net.IPAddr, error) { return tc.ips, nil },
				func(context.Context, string, string) (net.Conn, error) {
					dialCalls++
					return nil, errors.New("unreachable")
				},
			)
			_, err := dial(context.Background(), "tcp", tc.addr)
			assert(t, err != nil && dialCalls == 0, "err=%v calls=%d", err, dialCalls)
		})
	}
}

func TestRelayedContentTypeAllowList(t *testing.T) {
	for _, tc := range []struct {
		ct   string
		want int
	}{
		{"text/javascript; charset=utf-8", http.StatusOK}, {"application/javascript", http.StatusOK},
		{"text/css", http.StatusOK}, {"image/png", http.StatusOK}, {"font/woff2", http.StatusOK},
		{"application/json", http.StatusOK}, {"application/problem+json", http.StatusOK},
		{"text/plain; charset=utf-8", http.StatusOK}, {"image/svg+xml", http.StatusOK},
		{"text/html; charset=utf-8", http.StatusBadGateway}, {"TEXT/HTML", http.StatusBadGateway},
		{"application/xhtml+xml", http.StatusBadGateway}, {"text/xml", http.StatusBadGateway},
		{"multipart/x-mixed-replace; boundary=x", http.StatusBadGateway}, {"not a media type", http.StatusBadGateway},
	} {
		t.Run(tc.ct, func(t *testing.T) {
			base := startRelay(t, defaultCfg, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", tc.ct)
				_, _ = io.WriteString(w, "<script>alert(1)</script>"+r.URL.RawQuery)
			})
			res, body := getURL(t, base+"/__gofastr/t/e/x?q=1")
			assert(t, res.StatusCode == tc.want, "status = %d, want %d", res.StatusCode, tc.want)
			expect(t, tc.want != http.StatusBadGateway || !strings.Contains(string(body), "<script>"), "refused body leaked")
			expect(t, res.Header.Get("X-Content-Type-Options") == "nosniff", "nosniff missing")
		})
	}
}

func TestRelayedSVGSandboxed(t *testing.T) {
	base := startRelay(t, defaultCfg, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/svg+xml")
		_, _ = io.WriteString(w, `<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`)
	})
	res, _ := getURL(t, base+"/__gofastr/t/e/logo.svg")
	assert(t, res.StatusCode == http.StatusOK, "status = %d", res.StatusCode)
	expect(t, slices.Contains(res.Header.Values("Content-Security-Policy"), "sandbox"), "CSP = %q", res.Header.Values("Content-Security-Policy"))
}

func TestRouteContentTypesOptIn(t *testing.T) {
	base := startRelay(t, func(up string) Config {
		return Config{Routes: []Route{
			{Prefix: "frame/", Upstream: up, Methods: []string{http.MethodGet}, ContentTypes: []string{"text/html"}},
			{Prefix: "e/", Upstream: up, Methods: []string{http.MethodGet}},
		}}
	}, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, "<p>hi</p>")
	})
	for path, want := range map[string]int{"/__gofastr/t/frame/x": http.StatusOK, "/__gofastr/t/e/x": http.StatusBadGateway} {
		res, _ := getURL(t, base+path)
		expect(t, res.StatusCode == want, "%s: status = %d, want %d", path, res.StatusCode, want)
	}
}

func TestMissingContentTypeNotSniffed(t *testing.T) {
	base := startRelay(t, defaultCfg, func(w http.ResponseWriter, _ *http.Request) {
		w.Header()["Content-Type"] = nil
		_, _ = io.WriteString(w, "<html><script>alert(1)</script></html>")
	})
	res, _ := getURL(t, base+"/__gofastr/t/e/x")
	ct := res.Header.Get("Content-Type")
	expect(t, ct != "" && !strings.HasPrefix(ct, "text/html"), "Content-Type = %q", ct)
}

func TestNewPanicsOnBadContentType(t *testing.T) {
	for _, ct := range []string{"", "html", "text/html; charset=utf-8", "text/*", "Text/HTML"} {
		expect(t, catchPanic(func() {
			New(Config{Routes: []Route{{Prefix: "e/", Upstream: "https://vendor.example", Methods: []string{"GET"}, ContentTypes: []string{ct}}}})
		}) != "", "ContentTypes %q accepted", ct)
	}
}

func TestBodilessResponsePassesAnyType(t *testing.T) {
	for _, tc := range []struct {
		name    string
		handler http.HandlerFunc
		want    int
	}{
		{"204 text/html", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusNoContent)
		}, http.StatusNoContent},
		{"empty 200 text/html", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			w.Header().Set("Content-Length", "0")
			w.WriteHeader(http.StatusOK)
		}, http.StatusOK},
		{"empty chunked 200 text/html", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			w.WriteHeader(http.StatusOK)
			w.(http.Flusher).Flush()
		}, http.StatusOK},
		{"chunked 200 html body", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			w.WriteHeader(http.StatusOK)
			w.(http.Flusher).Flush()
			_, _ = io.WriteString(w, "<script>alert(1)</script>")
		}, http.StatusBadGateway},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := startRelay(t, defaultCfg, tc.handler)
			res, body := getURL(t, base+"/__gofastr/t/e/collect")
			assert(t, res.StatusCode == tc.want, "status=%d want=%d", res.StatusCode, tc.want)
			expect(t, !strings.Contains(string(body), "<script>"), "relayed script")
		})
	}
}

func TestDuplicateContentTypeRefused(t *testing.T) {
	for name, cts := range map[string][]string{
		"plain_then_html": {"text/plain", "text/html"}, "png_then_svg": {"image/png", "image/svg+xml"}, "empty_then_html": {"", "text/html"},
	} {
		t.Run(name, func(t *testing.T) {
			base := startRelay(t, func(up string) Config {
				return Config{Routes: []Route{
					{Prefix: "e/", Upstream: up, Methods: []string{http.MethodGet}},
					{Prefix: "ping", Upstream: up, Methods: []string{http.MethodGet}},
				}}
			}, func(w http.ResponseWriter, _ *http.Request) {
				for _, ct := range cts {
					w.Header().Add("Content-Type", ct)
				}
				_, _ = io.WriteString(w, "<svg><script>alert(1)</script></svg>")
			})
			for _, p := range []string{"/__gofastr/t/e/x", "/__gofastr/t/ping"} {
				res, _ := getURL(t, base+p)
				expect(t, res.StatusCode == http.StatusBadGateway, "%s %v: status=%d", p, cts, res.StatusCode)
			}
		})
	}
}

func TestForwardedNotRelayedUpstream(t *testing.T) {
	base, cap := startRelayCap(t, defaultCfg)
	req := must(http.NewRequest(http.MethodGet, base+"/__gofastr/t/e/x", nil))(t)
	req.Header.Set("Forwarded", "for=203.0.113.7;host=trusted.internal;proto=https")
	req.Header.Add("Forwarded", "for=198.51.100.9")
	res, _ := doReq(t, req)
	_, _, _, _, h := cap.snapshot()
	assert(t, res.StatusCode == http.StatusOK, "status=%d", res.StatusCode)
	expect(t, len(h.Values("Forwarded")) == 0, "Forwarded leaked: %q", h.Values("Forwarded"))
}

func TestClientIPHeadersNotRelayedUpstream(t *testing.T) {
	base, cap := startRelayCap(t, defaultCfg)
	req := must(http.NewRequest(http.MethodGet, base+"/__gofastr/t/e/x", nil))(t)
	for _, k := range []string{"X-Real-IP", "X-Client-IP", "True-Client-IP", "X-Forwarded-For"} {
		req.Header.Set(k, "203.0.113.7")
	}
	res, _ := doReq(t, req)
	assert(t, res.StatusCode == http.StatusOK, "status=%d", res.StatusCode)
	_, _, _, _, h := cap.snapshot()
	for _, name := range []string{"X-Real-Ip", "X-Client-Ip", "True-Client-Ip"} {
		expect(t, len(h.Values(name)) == 0, "%s leaked: %q", name, h.Values(name))
	}
	expect(t, h.Get("X-Forwarded-For") != "" && h.Get("X-Forwarded-For") != "203.0.113.7", "XFF = %q", h.Get("X-Forwarded-For"))
}

func TestUpstreamResponseBodyCapped(t *testing.T) {
	base := startRelay(t, defaultCfg, func(w http.ResponseWriter, r *http.Request) {
		buf, fl := make([]byte, 64<<10), w.(http.Flusher)
		for r.Context().Err() == nil {
			if _, err := w.Write(buf); err != nil {
				return
			}
			fl.Flush()
		}
	})
	res := must((&http.Client{Timeout: 20 * time.Second}).Get(base + "/__gofastr/t/e/stream"))(t)
	n, _ := io.Copy(io.Discard, io.LimitReader(res.Body, defaultMaxBodyBytes+1))
	res.Body.Close()
	expect(t, n <= defaultMaxBodyBytes, "read %d > %d", n, defaultMaxBodyBytes)
}

func TestVendorBrowserStateHeadersStripped(t *testing.T) {
	base := startRelay(t, func(up string) Config {
		return Config{Routes: []Route{
			{Prefix: "e/", Upstream: up, Methods: []string{http.MethodGet}},
			{Prefix: "ping", Upstream: up, Methods: []string{http.MethodGet}},
		}}
	}, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Refresh", "0; url=https://vendor.example/next")
		w.Header().Set("Clear-Site-Data", `"*"`)
		w.Header().Set("Link", `<https://vendor.example/sdk.js>; rel=preload; as=script`)
		w.Header().Set("Set-Cookie", "vendor_id=x; Path=/")
		w.WriteHeader(http.StatusOK)
	})
	for _, path := range []string{"/__gofastr/t/e/x", "/__gofastr/t/ping"} {
		res, _ := getURL(t, base+path)
		assert(t, res.StatusCode == http.StatusOK, "%s: %d", path, res.StatusCode)
		expect(t, res.Header.Get("Refresh") == "" && len(res.Header.Values("Clear-Site-Data")) == 0 && len(res.Header.Values("Set-Cookie")) == 0 &&
			res.Header.Get("X-Content-Type-Options") == "nosniff" && !strings.Contains(res.Header.Get("Link"), "vendor.example"), "%s headers: %v", path, res.Header)
	}
}

func TestRedirectMultiLocationAndLogScrub(t *testing.T) {
	base := startRelay(t, defaultCfg, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Add("Location", "")
		w.Header().Add("Location", "https://vendor.example/phish")
		w.WriteHeader(http.StatusFound)
	})
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res := must(client.Get(base + "/__gofastr/t/e/x"))(t)
	res.Body.Close()
	expect(t, res.StatusCode == http.StatusBadGateway, "multi-location status=%d", res.StatusCode)
	r, h := New(defaultCfg("http://127.0.0.1:1/base")), &attrRecorder{attrs: map[string]string{}}
	r.logger = slog.New(h)
	r.modifyResponse(r.routes[0], &http.Response{
		StatusCode: http.StatusFound, Header: http.Header{"Location": {"https://vendor.example/\x1b]0;pwned\x07\u202eadmin"}},
		Body: io.NopCloser(strings.NewReader("")),
	})
	logged := h.attrs["location"]
	expect(t, !strings.ContainsAny(logged, "\x1b\x07") && !strings.ContainsRune(logged, '\u202e'), "log=%q", logged)
}

func TestHeadIgnoresRepresentationType(t *testing.T) {
	base := startRelay(t, func(up string) Config {
		return Config{Routes: []Route{{Prefix: "e/", Upstream: up, Methods: []string{http.MethodGet, http.MethodHead}}}}
	}, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Header().Set("Content-Length", "12")
		if r.Method != http.MethodHead {
			_, _ = w.Write([]byte("<p>hello</p>"))
		}
	})
	for method, want := range map[string]int{http.MethodHead: http.StatusOK, http.MethodGet: http.StatusBadGateway} {
		res, _ := doReq(t, must(http.NewRequest(method, base+"/__gofastr/t/e/x", nil))(t))
		expect(t, res.StatusCode == want, "%s: %d want %d", method, res.StatusCode, want)
	}
}

func TestEmbedGrantNotForwarded(t *testing.T) {
	assert(t, strings.HasPrefix(embed.GrantHeader, appHeaderPrefix), "GrantHeader %q outside %q", embed.GrantHeader, appHeaderPrefix)
	base, cap := startRelayCap(t, defaultCfg)
	req := must(http.NewRequest(http.MethodGet, base+"/__gofastr/t/e/x", nil))(t)
	req.Header.Set(embed.GrantHeader, "grant-token")
	req.Header.Set("X-Gofastr-Nav", "1")
	doReq(t, req)
	_, _, _, _, h := cap.snapshot()
	for _, name := range []string{embed.GrantHeader, "X-Gofastr-Nav"} {
		expect(t, h.Get(name) == "", "%s reached upstream", name)
	}
}

func TestServiceWorkerAllowedStripped(t *testing.T) {
	base := startRelay(t, defaultCfg, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Service-Worker-Allowed", "/")
		w.WriteHeader(http.StatusOK)
	})
	res, _ := getURL(t, base+"/__gofastr/t/e/sw.js")
	assert(t, len(res.Header.Values("Service-Worker-Allowed")) == 0, "Service-Worker-Allowed leaked")
}

func TestEarlyHintsKeepHostHeaders(t *testing.T) {
	base := startRelayWithHostWrap(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Link", `<https://vendor.example/sdk.js>; rel=preload; as=script`)
		w.WriteHeader(http.StatusEarlyHints)
		w.Header().Del("Link")
		w.Header().Set("Content-Security-Policy", "script-src *")
		w.WriteHeader(http.StatusOK)
	}, func(router http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Security-Policy", "default-src 'self'")
			w.Header().Set("X-Frame-Options", "DENY")
			router.ServeHTTP(w, r)
		})
	})
	var hints int
	ctx := httptrace.WithClientTrace(context.Background(), &httptrace.ClientTrace{Got1xxResponse: func(int, textproto.MIMEHeader) error { hints++; return nil }})
	res, _ := doReq(t, must(http.NewRequestWithContext(ctx, http.MethodGet, base+"/__gofastr/t/e/x", nil))(t))
	assert(t, res.StatusCode == http.StatusOK, "status=%d", res.StatusCode)
	expect(t, hints == 0, "hints=%d", hints)
	expect(t, slices.Equal(res.Header.Values("Content-Security-Policy"), []string{"default-src 'self'", "script-src *"}), "CSP=%q", res.Header.Values("Content-Security-Policy"))
	expect(t, slices.Equal(res.Header.Values("X-Frame-Options"), []string{"DENY"}) && len(res.Header.Values("Link")) == 0, "headers=%v", res.Header)
}

func TestTrailersStrippedBothWays(t *testing.T) {
	for _, mode := range []string{"announced", "unannounced"} {
		t.Run("outbound_"+mode, func(t *testing.T) {
			base := startRelay(t, defaultCfg, func(w http.ResponseWriter, _ *http.Request) {
				if mode == "announced" {
					w.Header().Set("Trailer", "Set-Cookie, Clear-Site-Data, Link, Strict-Transport-Security")
				}
				w.Header().Set("Content-Type", "text/plain")
				_, _ = io.WriteString(w, "ok")
				w.(http.Flusher).Flush()
				prefix := ""
				if mode == "unannounced" {
					prefix = http.TrailerPrefix
				}
				w.Header().Set(prefix+"Set-Cookie", "vendor=1; Path=/")
				w.Header().Set(prefix+"Clear-Site-Data", `"*"`)
				w.Header().Set(prefix+"Link", `<https://vendor.example/sdk.js>; rel=preload`)
				w.Header().Set(prefix+"Strict-Transport-Security", "max-age=63072000")
			})
			res, _ := getURL(t, base+"/__gofastr/t/e/x")
			expect(t, len(res.Trailer) == 0 && len(res.Header.Values("Trailer")) == 0, "%s trailers leaked", mode)
		})
	}
	t.Run("inbound_credentials", func(t *testing.T) {
		var gotTrailer http.Header
		base := startRelay(t, defaultCfg, func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.ReadAll(r.Body)
			gotTrailer = r.Trailer.Clone()
			w.WriteHeader(http.StatusOK)
		})
		conn := must(net.Dial("tcp", strings.TrimPrefix(base, "http://")))(t)
		defer conn.Close()
		raw := "POST /__gofastr/t/e/ev HTTP/1.1\r\nHost: app\r\nTransfer-Encoding: chunked\r\n" +
			"Trailer: Cookie, Authorization, " + embed.GrantHeader + ", X-Forwarded-For\r\n\r\n2\r\n{}\r\n0\r\n" +
			"Cookie: session=secret\r\nAuthorization: Bearer app-secret\r\n" + embed.GrantHeader + ": grant-secret\r\nX-Forwarded-For: 203.0.113.7\r\n\r\n"
		_, err := io.WriteString(conn, raw)
		noErr(t, err)
		res := must(http.ReadResponse(bufio.NewReader(conn), nil))(t)
		res.Body.Close()
		expect(t, len(gotTrailer) == 0, "inbound trailers leaked: %v", gotTrailer)
	})
}

func TestVendorOriginPolicyHeadersStripped(t *testing.T) {
	vendorSet := map[string]string{
		"NEL": `{"report_to":"v","max_age":31536000,"success_fraction":1.0}`, "Report-To": `{"group":"v","max_age":31536000,"endpoints":[{"url":"https://vendor.example/nel"}]}`,
		"Reporting-Endpoints": `v="https://vendor.example/r"`, "Alt-Svc": `h2="vendor.example:443"; ma=2592000`,
		"Accept-CH": "Sec-CH-UA-Full-Version-List, Sec-CH-UA-Model, Device-Memory", "Critical-CH": "Sec-CH-UA-Model",
		"Strict-Transport-Security": "max-age=63072000; includeSubDomains; preload", "Set-Login": "logged-in",
	}
	base := startRelay(t, defaultCfg, func(w http.ResponseWriter, _ *http.Request) {
		for k, v := range vendorSet {
			w.Header().Set(k, v)
		}
		w.WriteHeader(http.StatusOK)
	})
	res, _ := getURL(t, base+"/__gofastr/t/e/x")
	assert(t, res.StatusCode == http.StatusOK, "status=%d", res.StatusCode)
	for name := range vendorSet {
		expect(t, len(res.Header.Values(name)) == 0, "%s leaked: %q", name, res.Header.Values(name))
	}
}

func TestHostOriginPolicyHeadersKept(t *testing.T) {
	base := startRelayWithHostWrap(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Strict-Transport-Security", "max-age=1; includeSubDomains")
		w.WriteHeader(http.StatusOK)
	}, func(router http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Strict-Transport-Security", "max-age=63072000")
			router.ServeHTTP(w, r)
		})
	})
	res, _ := getURL(t, base+"/__gofastr/t/e/x")
	expect(t, slices.Equal(res.Header.Values("Strict-Transport-Security"), []string{"max-age=63072000"}), "HSTS = %q", res.Header.Values("Strict-Transport-Security"))
}

func TestRefererReducedToOrigin(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"https://app.example/reset-password?token=s3cret#x", "https://app.example/"},
		{"http://app.example:8080/a/b", "http://app.example:8080/"},
		{"https://user:pw@app.example/p", "https://app.example/"},
		{"not a url", ""}, {"/relative/only?token=s3cret", ""}, {"android-app://com.example/path", ""},
	} {
		base, cap := startRelayCap(t, defaultCfg)
		req := must(http.NewRequest(http.MethodGet, base+"/__gofastr/t/e/sdk.js", nil))(t)
		req.Header.Set("Referer", tc.in)
		doReq(t, req)
		_, _, _, _, h := cap.snapshot()
		expect(t, h.Get("Referer") == tc.want && !strings.Contains(strings.Join(h.Values("Referer"), ","), "s3cret"), "Referer %q -> %q", tc.in, h.Get("Referer"))
	}
}

func assertLinksStripped(t *testing.T, why string, hostile []string) {
	t.Helper()
	for _, v := range hostile {
		base := startRelay(t, defaultCfg, func(w http.ResponseWriter, _ *http.Request) { w.Header().Set("Link", v); w.WriteHeader(http.StatusOK) })
		res, _ := getURL(t, base+"/__gofastr/t/e/x")
		expect(t, len(res.Header.Values("Link")) == 0, "%s Link %q leaked: %q", why, v, res.Header.Values("Link"))
	}
}

func TestLinkOtherOriginSpellingsStripped(t *testing.T) {
	assertLinksStripped(t, "upstream", []string{
		`<\\vendor.example/sdk.js>; rel=preload; as=script`, `</\vendor.example/sdk.js>; rel=preconnect`,
		`<\/vendor.example/sdk.js>; rel=preconnect`, "</\t/vendor.example/sdk.js>; rel=dns-prefetch",
		`< //vendor.example/sdk.js>; rel=preconnect`, `<https:vendor.example>; rel=preconnect`,
		`<HTTPS://vendor.example>; rel=preconnect`, `</ok>; rel=next, <\\vendor.example>; rel=preconnect`,
	})
	for _, v := range []string{`</page/2>; rel="next"`, `<page/2>; rel="next"`, `<?page=2>; rel="next"`} {
		base := startRelay(t, defaultCfg, func(w http.ResponseWriter, _ *http.Request) { w.Header().Set("Link", v); w.WriteHeader(http.StatusOK) })
		res, _ := getURL(t, base+"/__gofastr/t/e/x")
		expect(t, res.Header.Get("Link") == v, "relative Link %q dropped", v)
	}
}

func TestQuotedLinkCrossOriginStripped(t *testing.T) {
	assertLinksStripped(t, "quoted-param", []string{
		`</ok>; title="<x/", <https://vendor.example/sdk.js>; rel=preload; as=script`,
		`</ok>; title="<", <//vendor.example/sdk.js>; rel=preconnect`,
		`</ok>; title="\"<x/", <https://vendor.example/sdk.js>; rel=preconnect`,
		`</ok>; title="\\", <https://vendor.example/sdk.js>; rel=dns-prefetch`,
	})
	good := `</page/2>; title="<next>", </page/3>; rel="next"`
	base := startRelay(t, defaultCfg, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Link", good)
		w.WriteHeader(http.StatusOK)
	})
	res, _ := getURL(t, base+"/__gofastr/t/e/x")
	expect(t, res.Header.Get("Link") == good, "valid quoted Link dropped: %q", res.Header.Get("Link"))
}

func TestLinkValuesAndDialGuardEdges(t *testing.T) {
	for v, want := range map[string]bool{
		`</a>; rel="next", </b>; rel="prev"`:       true,
		`,, </a>; rel=next`:                        true,
		`</a>; title="one, \"two\" <three>"`:       true,
		`rel=next`:                                 false,
		`</a; rel=next`:                            false,
		`</a>; title="unterminated, <b`:            false,
		`</a>; rel=next <https://evil.example/x>`:  false,
		`</a>, <https://evil.example/x>; rel=next`: false,
	} {
		expect(t, linkValueSameOrigin(v) == want, "linkValueSameOrigin(%q) != %v", v, want)
	}
	dialed := ""
	resolve := map[string][]net.IPAddr{"localhost": {{IP: net.ParseIP("::1"), Zone: "lo0"}}, "empty.example": {}}
	dial := guardedDialContext(
		func(_ context.Context, host string) ([]net.IPAddr, error) {
			if ips, ok := resolve[host]; ok {
				return ips, nil
			}
			return nil, errors.New("no such host")
		},
		func(_ context.Context, _, addr string) (net.Conn, error) {
			dialed = addr
			return nil, errors.New("dialed")
		},
	)
	for addr, want := range map[string][2]string{
		"no-port.example": {"missing port in address", ""}, "missing.example:443": {"no such host", ""},
		"empty.example:443": {"relay: upstream host resolved to no addresses", ""}, "localhost:80": {"dialed", "[::1%lo0]:80"},
	} {
		dialed = ""
		_, err := dial(context.Background(), "tcp", addr)
		expect(t, err != nil && strings.Contains(err.Error(), want[0]) && dialed == want[1], "dial(%q) = %v after dialing %q, want %q", addr, err, dialed, want)
	}
	for raw, want := range map[string]string{"http://[::1": "parse URL", "https:///cdn": "URL missing host"} {
		err := validateUpstreamURL(raw, nil)
		expect(t, err != nil && strings.Contains(err.Error(), want), "validateUpstreamURL(%q) = %v, want %q", raw, err, want)
	}
	expect(t, remoteAddrHost(&http.Request{RemoteAddr: "203.0.113.9:5123"}) == "203.0.113.9" && remoteAddrHost(&http.Request{RemoteAddr: "@unix"}) == "@unix", "remoteAddrHost does not fall back to the raw address")
}
