package relay

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/DonaldMurillo/gofastr/framework"
)

func noErr(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func must[T any](v T, err error) func(testing.TB) T {
	return func(t testing.TB) T {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
}

func assert(t testing.TB, ok bool, format string, args ...any) {
	t.Helper()
	if !ok {
		t.Fatalf(format, args...)
	}
}

func expect(t testing.TB, ok bool, format string, args ...any) {
	t.Helper()
	if !ok {
		t.Errorf(format, args...)
	}
}

type captured struct {
	mu                sync.Mutex
	hits              int
	method, uri, host string
	body              []byte
	header            http.Header
}

func (c *captured) record(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.hits++
	c.method, c.uri, c.host, c.body, c.header = r.Method, r.URL.RequestURI(), r.Host, b, r.Header.Clone()
	w.WriteHeader(http.StatusOK)
}

func (c *captured) count() int { c.mu.Lock(); defer c.mu.Unlock(); return c.hits }

func (c *captured) snapshot() (method, uri, host string, body []byte, header http.Header) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.method, c.uri, c.host, c.body, c.header
}

func newRelayApp(t *testing.T, cfg Config) *framework.App {
	t.Helper()
	app := framework.NewApp(framework.WithoutDefaultMiddleware())
	app.RegisterPlugin(New(cfg))
	noErr(t, app.InitPlugins())
	return app
}

func startRelay(t *testing.T, build func(upstreamBase string) Config, upstream http.HandlerFunc) string {
	t.Helper()
	up := httptest.NewServer(upstream)
	t.Cleanup(up.Close)
	srv := httptest.NewServer(newRelayApp(t, build(up.URL+"/cdn")).Router())
	t.Cleanup(srv.Close)
	return srv.URL
}

func startRelayWithHostWrap(t *testing.T, upstream http.HandlerFunc, wrap func(http.Handler) http.Handler) string {
	t.Helper()
	up := httptest.NewServer(upstream)
	t.Cleanup(up.Close)
	srv := httptest.NewServer(wrap(newRelayApp(t, defaultCfg(up.URL+"/cdn")).Router()))
	t.Cleanup(srv.Close)
	return srv.URL
}

func startRelayCap(t *testing.T, build func(upstreamBase string) Config) (string, *captured) {
	t.Helper()
	cap := &captured{}
	return startRelay(t, build, cap.record), cap
}

func defaultCfg(upstreamBase string) Config {
	return Config{Routes: []Route{{Prefix: "e/", Upstream: upstreamBase, Methods: []string{http.MethodGet, http.MethodPost}}}}
}

func doReq(t *testing.T, req *http.Request) (*http.Response, []byte) {
	t.Helper()
	res := must(http.DefaultClient.Do(req))(t)
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	return res, body
}

func getURL(t *testing.T, rawURL string) (*http.Response, []byte) {
	t.Helper()
	return doReq(t, must(http.NewRequest(http.MethodGet, rawURL, nil))(t))
}

func TestSubtreeForwardsPathAndQuery(t *testing.T) {
	base, cap := startRelayCap(t, defaultCfg)
	res, _ := getURL(t, base+"/__gofastr/t/e/lib/app.js?v=2")
	assert(t, res.StatusCode == http.StatusOK, "status = %d", res.StatusCode)
	method, uri, _, _, _ := cap.snapshot()
	assert(t, method == http.MethodGet && uri == "/cdn/lib/app.js?v=2", "method=%q uri=%q", method, uri)
}

func TestUpstreamKeepsEscapedProjectID(t *testing.T) {
	base, cap := startRelayCap(t, func(up string) Config { return defaultCfg(up + "/projects/team%2Fapp") })
	for _, tail := range []string{"build%201/file.js?v=2", "%2A?v=2"} {
		getURL(t, base+DefaultPath+"/e/"+tail)
		_, uri, _, _, _ := cap.snapshot()
		assert(t, uri == "/cdn/projects/team%2Fapp/"+tail, "upstream URI = %q", uri)
	}
}

func TestExactRouteMatchesOnlyItsPath(t *testing.T) {
	base, cap := startRelayCap(t, func(up string) Config {
		return Config{Routes: []Route{{Prefix: "ping", Upstream: up, Methods: []string{http.MethodGet}}}}
	})
	res, _ := getURL(t, base+"/__gofastr/t/ping")
	assert(t, res.StatusCode == http.StatusOK && cap.count() == 1, "exact: %d hits=%d", res.StatusCode, cap.count())
	res, _ = getURL(t, base+"/__gofastr/t/ping/extra")
	assert(t, res.StatusCode == http.StatusNotFound && cap.count() == 1, "subpath: %d hits=%d", res.StatusCode, cap.count())
}

func TestUnknownTailReturns404(t *testing.T) {
	base, cap := startRelayCap(t, defaultCfg)
	res, _ := getURL(t, base+"/__gofastr/t/nosuch/deep.js")
	assert(t, res.StatusCode == http.StatusNotFound && cap.count() == 0, "status=%d hits=%d", res.StatusCode, cap.count())
}

func TestUndeclaredMethodGives405Allow(t *testing.T) {
	base, cap := startRelayCap(t, defaultCfg)
	res, _ := doReq(t, must(http.NewRequest(http.MethodDelete, base+"/__gofastr/t/e/x", nil))(t))
	allow := res.Header.Get("Allow")
	assert(t, res.StatusCode == http.StatusMethodNotAllowed && strings.Contains(allow, "GET") && strings.Contains(allow, "POST") && cap.count() == 0, "status=%d allow=%q hits=%d", res.StatusCode, allow, cap.count())
}

func TestInboundCredentialsStripped(t *testing.T) {
	base, cap := startRelayCap(t, defaultCfg)
	req := must(http.NewRequest(http.MethodPost, base+"/__gofastr/t/e/ev", strings.NewReader(`{"a":1}`)))(t)
	for k, v := range map[string]string{
		"Cookie": "session=secret", "Authorization": "Bearer app-secret", "Proxy-Authorization": "Basic zzz",
		"X-CSRF-Token": "csrf-token", "X-API-Key": "app-api-key", "X-Forwarded-For": "1.2.3.4, 5.6.7.8",
		"X-Forwarded-Host": "evil.example", "X-Forwarded-Proto": "https", "X-Forwarded-Custom": "spoof",
	} {
		req.Header.Set(k, v)
	}
	doReq(t, req)
	_, _, _, _, h := cap.snapshot()
	for _, name := range []string{"Cookie", "Authorization", "Proxy-Authorization", "X-Csrf-Token", "X-Api-Key", "X-Forwarded-Host", "X-Forwarded-Custom"} {
		expect(t, h.Get(name) == "", "%s reached upstream: %q", name, h.Get(name))
	}
	assert(t, h.Get("X-Forwarded-For") != "" && h.Get("X-Forwarded-For") != "1.2.3.4, 5.6.7.8", "X-Forwarded-For = %q", h.Get("X-Forwarded-For"))
	assert(t, h.Get("X-Forwarded-Proto") == "http", "X-Forwarded-Proto = %q", h.Get("X-Forwarded-Proto"))
}

func TestForwardedProtoHTTPSOnTLSLeg(t *testing.T) {
	cap := &captured{}
	up := httptest.NewServer(http.HandlerFunc(cap.record))
	t.Cleanup(up.Close)
	srv := httptest.NewTLSServer(newRelayApp(t, defaultCfg(up.URL+"/cdn")).Router())
	t.Cleanup(srv.Close)
	res := must(srv.Client().Get(srv.URL + "/__gofastr/t/e/x"))(t)
	res.Body.Close()
	_, _, _, _, h := cap.snapshot()
	assert(t, h.Get("X-Forwarded-Proto") == "https", "X-Forwarded-Proto = %q", h.Get("X-Forwarded-Proto"))
}

func TestClientIPOverride(t *testing.T) {
	base, cap := startRelayCap(t, func(up string) Config {
		cfg := defaultCfg(up)
		cfg.ClientIP = func(*http.Request) string { return "203.0.113.9" }
		return cfg
	})
	getURL(t, base+"/__gofastr/t/e/x")
	_, _, _, _, h := cap.snapshot()
	assert(t, h.Get("X-Forwarded-For") == "203.0.113.9", "X-Forwarded-For = %q", h.Get("X-Forwarded-For"))
}

func TestPreservedHeadersReachUpstream(t *testing.T) {
	base, cap := startRelayCap(t, defaultCfg)
	req := must(http.NewRequest(http.MethodPost, base+"/__gofastr/t/e/ev", strings.NewReader(`{}`)))(t)
	want := map[string]string{
		"Content-Type": "application/json", "Content-Encoding": "gzip", "Accept": "application/json",
		"Accept-Encoding": "gzip", "User-Agent": "VendorSDK/1.2",
	}
	for k, v := range want {
		req.Header.Set(k, v)
	}
	doReq(t, req)
	_, _, _, _, h := cap.snapshot()
	for k, v := range want {
		expect(t, h.Get(k) == v, "%s = %q, want %q", k, h.Get(k), v)
	}
}

func TestOutboundAuthHeadersStripped(t *testing.T) {
	base := startRelay(t, defaultCfg, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Set-Cookie", "vendor=1; Path=/")
		w.Header().Set("WWW-Authenticate", `Basic realm="vendor"`)
		w.Header().Set("Proxy-Authenticate", `Basic realm="vendor"`)
		w.Header().Set("Access-Control-Allow-Origin", "https://app.example.com")
		w.Header().Set("Access-Control-Allow-Credentials", "true")
		w.Header().Set("X-Vendor-Extra", "keep-me")
		w.WriteHeader(http.StatusOK)
	})
	res, _ := getURL(t, base+"/__gofastr/t/e/x")
	for _, name := range []string{"Set-Cookie", "Www-Authenticate", "Proxy-Authenticate", "Access-Control-Allow-Origin", "Access-Control-Allow-Credentials"} {
		expect(t, res.Header.Get(name) == "", "%s leaked: %q", name, res.Header.Get(name))
	}
	expect(t, res.Header.Get("X-Content-Type-Options") == "nosniff", "nosniff missing")
	expect(t, res.Header.Get("X-Vendor-Extra") == "keep-me", "X-Vendor-Extra dropped")
}

func TestNoStoreForcedWhenCacheOKFalse(t *testing.T) {
	base := startRelay(t, defaultCfg, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=99999")
		w.WriteHeader(http.StatusOK)
	})
	res, _ := getURL(t, base+"/__gofastr/t/e/x")
	assert(t, res.Header.Get("Cache-Control") == "no-store", "Cache-Control = %q", res.Header.Get("Cache-Control"))
}

func TestCacheOKTruePassesCacheHeaders(t *testing.T) {
	base := startRelay(t, func(up string) Config {
		cfg := defaultCfg(up)
		cfg.Routes[0].CacheOK = true
		return cfg
	}, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		w.WriteHeader(http.StatusOK)
	})
	res, _ := getURL(t, base+"/__gofastr/t/e/x")
	assert(t, res.Header.Get("Cache-Control") == "public, max-age=31536000, immutable", "Cache-Control = %q", res.Header.Get("Cache-Control"))
}

type unknownLenReader struct{ r io.Reader }

func (u unknownLenReader) Read(p []byte) (int, error) { return u.r.Read(p) }

func TestBodyCapDeclaredLength413(t *testing.T) {
	base, cap := startRelayCap(t, func(up string) Config { cfg := defaultCfg(up); cfg.Routes[0].MaxBodyBytes = 32; return cfg })
	res := must(http.Post(base+"/__gofastr/t/e/ev", "application/json", bytes.NewReader(bytes.Repeat([]byte("x"), 64))))(t)
	res.Body.Close()
	assert(t, res.StatusCode == http.StatusRequestEntityTooLarge && cap.count() == 0, "status=%d hits=%d", res.StatusCode, cap.count())
}

func TestBodyCapChunked413(t *testing.T) {
	base, cap := startRelayCap(t, func(up string) Config { cfg := defaultCfg(up); cfg.Routes[0].MaxBodyBytes = 32; return cfg })
	req := must(http.NewRequest(http.MethodPost, base+"/__gofastr/t/e/ev", unknownLenReader{bytes.NewReader(bytes.Repeat([]byte("x"), 64))}))(t)
	res, _ := doReq(t, req)
	_, _, _, body, _ := cap.snapshot()
	assert(t, res.StatusCode == http.StatusRequestEntityTooLarge && len(body) < 64, "status=%d len=%d", res.StatusCode, len(body))
}

func TestUpstreamRedirectRefused502(t *testing.T) {
	base := startRelay(t, defaultCfg, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", "https://vendor.example/elsewhere")
		w.WriteHeader(http.StatusFound)
	})
	res, _ := getURL(t, base+"/__gofastr/t/e/x")
	assert(t, res.StatusCode == http.StatusBadGateway && res.Header.Get("Location") == "", "status=%d loc=%q", res.StatusCode, res.Header.Get("Location"))
}

func TestNotModifiedPassesThrough(t *testing.T) {
	base := startRelay(t, defaultCfg, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNotModified) })
	res, _ := getURL(t, base+"/__gofastr/t/e/x")
	assert(t, res.StatusCode == http.StatusNotModified, "status = %d", res.StatusCode)
}

func gzipBytes(data []byte) []byte {
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	_, _ = zw.Write(data)
	_ = zw.Close()
	return gz.Bytes()
}

func TestGzipPassthroughBytesIdentical(t *testing.T) {
	want := gzipBytes([]byte("compress me untouched"))
	base := startRelay(t, defaultCfg, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Encoding", "gzip")
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write(want)
	})
	req := must(http.NewRequest(http.MethodGet, base+"/__gofastr/t/e/blob", nil))(t)
	req.Header.Set("Accept-Encoding", "gzip")
	res := must(http.DefaultTransport.RoundTrip(req))(t)
	defer res.Body.Close()
	got, _ := io.ReadAll(res.Body)
	assert(t, res.Header.Get("Content-Encoding") == "gzip" && bytes.Equal(got, want), "gzip mismatch")
}

func TestGzipNotAskedForOrUnpacked(t *testing.T) {
	want := gzipBytes(bytes.Repeat([]byte("A"), 5000))
	var upstreamAE atomic.Value
	base := startRelay(t, defaultCfg, func(w http.ResponseWriter, r *http.Request) {
		upstreamAE.Store(r.Header.Get("Accept-Encoding"))
		w.Header().Set("Content-Encoding", "gzip")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(want)
	})
	req := must(http.NewRequest(http.MethodGet, base+"/__gofastr/t/e/blob", nil))(t)
	res := must((&http.Transport{DisableCompression: true}).RoundTrip(req))(t)
	defer res.Body.Close()
	got, _ := io.ReadAll(res.Body)
	ae, _ := upstreamAE.Load().(string)
	expect(t, ae == "", "upstream saw Accept-Encoding %q", ae)
	expect(t, res.Header.Get("Content-Encoding") == "gzip" && bytes.Equal(got, want), "gzip unpacked")
}

func TestDeadlineExceededGives504(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { <-release; w.WriteHeader(http.StatusOK) }))
	t.Cleanup(up.Close)
	app := newRelayApp(t, defaultCfg(up.URL+"/cdn"))
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	rec := httptest.NewRecorder()
	app.Router().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/__gofastr/t/e/x", nil).WithContext(ctx))
	assert(t, rec.Code == http.StatusGatewayTimeout, "status = %d, want 504", rec.Code)
}

func TestTransportFailureGives502(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	cfg := defaultCfg(up.URL + "/cdn")
	up.Close()
	srv := httptest.NewServer(newRelayApp(t, cfg).Router())
	t.Cleanup(srv.Close)
	res, _ := getURL(t, srv.URL+"/__gofastr/t/e/x")
	assert(t, res.StatusCode == http.StatusBadGateway, "status = %d, want 502", res.StatusCode)
}

func TestBaseReturnsMountPath(t *testing.T) {
	rt := []Route{{Prefix: "e/", Upstream: "https://example.com", Methods: []string{"GET"}}}
	assert(t, New(Config{Routes: rt}).Base() == "/__gofastr/t", "default Base")
	assert(t, New(Config{Path: "/firstparty", Routes: rt}).Base() == "/firstparty", "custom Base")
}

func TestRoutesRegisteredOnInit(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	t.Cleanup(up.Close)
	app := newRelayApp(t, Config{Routes: []Route{
		{Prefix: "e/", Upstream: up.URL, Methods: []string{http.MethodGet}},
		{Prefix: "ping", Upstream: up.URL, Methods: []string{http.MethodPost}},
	}})
	want := map[string]bool{"GET /__gofastr/t/e/{rest...}": false, "POST /__gofastr/t/ping": false}
	for _, rt := range app.Router().Routes() {
		if key := rt.Method + " " + rt.Pattern; want[key] == false {
			if _, ok := want[key]; ok {
				want[key] = true
			}
		}
	}
	for key, seen := range want {
		expect(t, seen, "route %q not registered", key)
	}
}

func waitConnCount(t *testing.T, openConns *atomic.Int64, want int64, msg string) {
	t.Helper()
	for deadline := time.Now().Add(2 * time.Second); openConns.Load() != want && time.Now().Before(deadline); {
		time.Sleep(10 * time.Millisecond)
	}
	assert(t, openConns.Load() == want, "%s: got %d want %d", msg, openConns.Load(), want)
}

func TestShutdownClosesIdleTransportConns(t *testing.T) {
	var openConns atomic.Int64
	up := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	up.Config.ConnState = func(_ net.Conn, cs http.ConnState) {
		if cs == http.StateNew {
			openConns.Add(1)
		} else if cs == http.StateClosed || cs == http.StateHijacked {
			openConns.Add(-1)
		}
	}
	up.Start()
	t.Cleanup(up.Close)
	app := newRelayApp(t, defaultCfg(up.URL+"/cdn"))
	srv := httptest.NewServer(app.Router())
	t.Cleanup(srv.Close)
	getURL(t, srv.URL+"/__gofastr/t/e/x")
	waitConnCount(t, &openConns, 1, "idle upstream conns before shutdown")
	noErr(t, app.Shutdown(context.Background()))
	waitConnCount(t, &openConns, 0, "open upstream conns after shutdown")
}

type closeRecorder struct {
	io.Reader
	closed bool
}

func (c *closeRecorder) Close() error { c.closed = true; return nil }

func TestRefusedRedirectClosesUpstreamBody(t *testing.T) {
	r := New(defaultCfg("http://127.0.0.1:1/base"))
	var logs bytes.Buffer
	r.logger = slog.New(slog.NewTextHandler(&logs, nil))
	body := &closeRecorder{Reader: strings.NewReader("moved")}
	resp := &http.Response{StatusCode: http.StatusFound, Header: http.Header{"Location": {"https://vendor.example/next?token=private-marker"}}, Body: body}
	r.modifyResponse(r.routes[0], resp)
	got := logs.String()
	expect(t, strings.Contains(got, "refused upstream redirect") && strings.Contains(got, "status=302") && !strings.Contains(got, "private-marker") && !strings.Contains(got, "vendor.example"), "log=%q", got)
	assert(t, body.closed && resp.StatusCode == http.StatusBadGateway, "closed=%v status=%d", body.closed, resp.StatusCode)
}

func TestTrailingSlashTailForwarded(t *testing.T) {
	base, cap := startRelayCap(t, func(up string) Config {
		return Config{Routes: []Route{{Prefix: "ph/", Upstream: up, Methods: []string{"POST"}}}}
	})
	res := must(http.Post(base+DefaultPath+"/ph/i/v0/e/", "application/json", strings.NewReader("{}")))(t)
	res.Body.Close()
	_, uri, _, _, _ := cap.snapshot()
	assert(t, res.StatusCode == http.StatusOK && uri == "/cdn/i/v0/e/", "status=%d uri=%q", res.StatusCode, uri)
}

func TestExactRouteKeepsBaseSlash(t *testing.T) {
	base, cap := startRelayCap(t, func(up string) Config {
		return Config{Routes: []Route{{Prefix: "ev", Upstream: up + "/api/events/", Methods: []string{"POST"}}}}
	})
	res := must(http.Post(base+DefaultPath+"/ev?v=1", "application/json", strings.NewReader("{}")))(t)
	res.Body.Close()
	_, uri, _, _, _ := cap.snapshot()
	assert(t, res.StatusCode == http.StatusOK && uri == "/cdn/api/events/?v=1", "status=%d uri=%q", res.StatusCode, uri)
}

func TestJoinUpstreamPathSlash(t *testing.T) {
	for _, c := range []struct{ base, tail, want string }{
		{"/api/events/", "", "/api/events/"}, {"/cdn", "", "/cdn"}, {"", "", "/"}, {"", "app.js", "/app.js"},
		{"/cdn/", "50%/", "/cdn/50%25/"}, {"/api/", "lib/app.js", "/api/lib/app.js"},
		{"/api/", "i/v0/e/", "/api/i/v0/e/"}, {"/cdn", "i/v0/e/", "/cdn/i/v0/e/"},
	} {
		got := joinUpstreamPath(url.URL{Path: c.base}, c.tail).EscapedPath()
		expect(t, got == c.want, "joinUpstreamPath(%q, %q) = %q, want %q", c.base, c.tail, got, c.want)
	}
}

func TestTransportFailureHidesUpstreamDetail(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	cfg, host := defaultCfg(up.URL+"/cdn"), strings.TrimPrefix(up.URL, "http://")
	up.Close()
	rec := httptest.NewRecorder()
	newRelayApp(t, cfg).Router().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/__gofastr/t/e/x", nil))
	body := rec.Body.String()
	assert(t, rec.Code == http.StatusBadGateway && !strings.Contains(body, host) && !strings.Contains(body, "dial"), "status=%d body=%q", rec.Code, body)
}

func TestInboundXForwardedHostNotRelayed(t *testing.T) {
	base, cap := startRelayCap(t, defaultCfg)
	req := must(http.NewRequest(http.MethodGet, base+"/__gofastr/t/e/x", nil))(t)
	req.Header.Set("X-Forwarded-Host", "trusted.internal")
	doReq(t, req)
	_, _, _, _, h := cap.snapshot()
	assert(t, h.Get("X-Forwarded-Host") == "", "X-Forwarded-Host leaked: %q", h.Get("X-Forwarded-Host"))
}

func TestTransportIgnoresEnvironmentProxy(t *testing.T) {
	assert(t, newTransport().Proxy == nil, "transport uses env proxy")
}

type attrRecorder struct{ attrs map[string]string }

func (h *attrRecorder) Enabled(context.Context, slog.Level) bool { return true }
func (h *attrRecorder) Handle(_ context.Context, rec slog.Record) error {
	rec.Attrs(func(a slog.Attr) bool { h.attrs[a.Key] = a.Value.String(); return true })
	return nil
}
func (h *attrRecorder) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *attrRecorder) WithGroup(string) slog.Handler      { return h }

func TestProxyErrorLogsMethodEscaped(t *testing.T) {
	r := New(defaultCfg("http://127.0.0.1:1/base"))
	for _, err := range []error{errors.New("dial refused"), context.DeadlineExceeded} {
		h := &attrRecorder{attrs: map[string]string{}}
		r.logger = slog.New(h)
		req := httptest.NewRequest(http.MethodGet, "/__gofastr/t/e/x", nil)
		req.Method = "GET\r\nlevel=ERROR"
		r.proxyError(httptest.NewRecorder(), req, err)
		expect(t, h.attrs["method"] == "GET%0D%0Alevel=ERROR", "%v: method=%q", err, h.attrs["method"])
	}
}

type failingBody struct{}

func (failingBody) Read([]byte) (int, error) { return 0, errors.New("reset") }
func (failingBody) Close() error             { return nil }

func TestBodilessReadErrorCountsAsBody(t *testing.T) {
	assert(t, !bodiless(&http.Response{StatusCode: http.StatusOK, ContentLength: -1, Body: failingBody{}}), "failed read counted as bodiless")
}

func TestRefusedContentTypeClosesUpstreamBody(t *testing.T) {
	r, body := New(defaultCfg("http://127.0.0.1:1/base")), &closeRecorder{Reader: strings.NewReader("<html>")}
	resp := &http.Response{StatusCode: http.StatusOK, ContentLength: 6, Header: http.Header{"Content-Type": {"text/html"}}, Body: body}
	r.restrictContentType(r.routes[0], resp)
	assert(t, resp.StatusCode == http.StatusBadGateway && body.closed, "status=%d closed=%v", resp.StatusCode, body.closed)
}

type deadlineTransport struct{ deadline time.Time }

func (d *deadlineTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	d.deadline, _ = req.Context().Deadline()
	return &http.Response{StatusCode: http.StatusNoContent, Header: http.Header{}, Body: http.NoBody, Request: req}, nil
}

func TestProxiedRequestGetsTheRequestDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, tr := New(defaultCfg("http://127.0.0.1:1/base")), &deadlineTransport{}
		rt := r.routes[0]
		rt.proxy.Transport = tr
		req := httptest.NewRequest(http.MethodGet, "/__gofastr/t/e/x", nil)
		req.SetPathValue("rest", "x")
		start := time.Now()
		r.handler(rt).ServeHTTP(httptest.NewRecorder(), req)
		assert(t, tr.deadline.Sub(start) == 30*time.Second, "deadline = %v", tr.deadline.Sub(start))
	})
}

func TestRelayStripsInboundUpgrade(t *testing.T) {
	base, cap := startRelayCap(t, defaultCfg)
	req := must(http.NewRequest(http.MethodGet, base+"/__gofastr/t/e/socket", nil))(t)
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", "websocket")
	doReq(t, req)
	_, _, _, _, h := cap.snapshot()
	assert(t, h != nil && h.Get("Upgrade") == "" && !strings.Contains(strings.ToLower(h.Get("Connection")), "upgrade"), "upgrade headers leaked: %v", h)
}

func TestRelayRefuses101AndClosesUpstream(t *testing.T) {
	closed := make(chan struct{})
	base := startRelay(t, defaultCfg, func(w http.ResponseWriter, _ *http.Request) {
		conn, brw, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Errorf("hijack: %v", err)
			return
		}
		defer conn.Close()
		_, _ = brw.WriteString("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n")
		_ = brw.Flush()
		_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
		_, err = io.Copy(io.Discard, conn)
		var ne net.Error
		if !errors.As(err, &ne) || !ne.Timeout() {
			close(closed)
		}
	})
	conn := must(net.Dial("tcp", strings.TrimPrefix(base, "http://")))(t)
	defer conn.Close()
	_, _ = io.WriteString(conn, "GET /__gofastr/t/e/socket HTTP/1.1\r\nHost: app\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n")
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	resp := must(http.ReadResponse(bufio.NewReader(conn), nil))(t)
	resp.Body.Close()
	assert(t, resp.StatusCode == http.StatusBadGateway, "status = %d", resp.StatusCode)
	select {
	case <-closed:
	case <-time.After(4 * time.Second):
		t.Fatal("upstream socket left open after refusing 101")
	}
}

func TestOversizedResponseAbortsStream(t *testing.T) {
	const budget = 4 << 10
	for _, tc := range []struct {
		name    string
		size    int
		wantErr bool
	}{{"at budget", budget, false}, {"past budget", budget + 1, true}} {
		t.Run(tc.name, func(t *testing.T) {
			base := startRelay(t, func(up string) Config { cfg := defaultCfg(up); cfg.Routes[0].MaxBodyBytes = budget; return cfg },
				func(w http.ResponseWriter, _ *http.Request) {
					_, _ = w.Write(bytes.Repeat([]byte("x"), tc.size/2))
					w.(http.Flusher).Flush()
					_, _ = w.Write(bytes.Repeat([]byte("x"), tc.size-tc.size/2))
					w.(http.Flusher).Flush()
					time.Sleep(30 * time.Millisecond)
				})
			res := must((&http.Client{Timeout: 10 * time.Second}).Get(base + "/__gofastr/t/e/body"))(t)
			defer res.Body.Close()
			body, readErr := io.ReadAll(res.Body)
			assert(t, tc.wantErr == (readErr != nil) && (tc.wantErr || len(body) == tc.size), "read %d/%d err=%v", len(body), tc.size, readErr)
		})
	}
}
