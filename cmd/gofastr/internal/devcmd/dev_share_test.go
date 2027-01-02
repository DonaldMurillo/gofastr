//gofastr:test-reads /framework/mcp_contracts_analyzers.go
//gofastr:test-reads /scripts/dev-watch.sh

package devcmd

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/cli"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/framework/dev"
	"github.com/DonaldMurillo/gofastr/framework/localca"
	"github.com/DonaldMurillo/gofastr/framework/localrun"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
	"github.com/DonaldMurillo/gofastr/internal/devpreview"
	"github.com/DonaldMurillo/gofastr/internal/treetest"
	xhtml "golang.org/x/net/html"
)

const testPreviewHost = "example-preview.trycloudflare.com"

var errStopTunnel = errors.New("stop after recording")

func testPreview(t *testing.T, routes string, app http.Handler) *previewGateway {
	t.Helper()
	t.Setenv(devpreview.OriginKeyEnv, "test-origin")
	origin := httptest.NewServer(devpreview.Origin(app, nil))
	t.Cleanup(origin.Close)
	ready := &atomic.Bool{}
	ready.Store(true)
	g := newPreviewGateway(strings.TrimPrefix(origin.URL, "http://"), routes, ready, "test-origin", "test-pair", "test-session")
	g.public.Store(&previewPublic{host: testPreviewHost, expires: time.Now().Add(time.Hour)})
	t.Cleanup(g.transport.CloseIdleConnections)
	return g
}

func previewRequest(method, path string) *http.Request {
	r := httptest.NewRequest(method, path, nil)
	r.Host = testPreviewHost
	r.Header.Set("X-Forwarded-Proto", "https")
	return r
}

func previewResponse(g *previewGateway, r *http.Request) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	g.ServeHTTP(w, r)
	return w
}

func previewPairAttempt(g *previewGateway, target, body string) *httptest.ResponseRecorder {
	r := previewRequest(http.MethodPost, target)
	r.Body = io.NopCloser(strings.NewReader(body))
	r.Header.Set("Origin", "https://"+testPreviewHost)
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return previewResponse(g, r)
}

func pairPreview(t *testing.T, g *previewGateway) *http.Cookie {
	t.Helper()
	w := previewPairAttempt(g, previewPairPath, url.Values{"code": {"test-pair"}}.Encode())
	cookies := w.Result().Cookies()
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/" || len(cookies) != 1 {
		t.Fatalf("pair response: status %d, headers %v", w.Code, w.Header())
	}
	c := cookies[0]
	if c.Name != previewCookie || !c.Secure || !c.HttpOnly || c.Path != "/" || c.Domain != "" || c.SameSite != http.SameSiteStrictMode || !c.Expires.After(time.Now()) {
		t.Fatal("pairing cookie missing host, path, or expiry restrictions")
	}
	return c
}

func appSays(body string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = fmt.Fprint(w, body) })
}

func countingApp(called *atomic.Int32) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called.Add(1)
		_, _ = fmt.Fprint(w, r.URL.Path)
	})
}

func previewReaches(t *testing.T, g *previewGateway, c *http.Cookie, called *atomic.Int32, method, path string) (int, bool) {
	t.Helper()
	before := called.Load()
	r := previewRequest(method, path)
	r.AddCookie(c)
	return previewResponse(g, r).Code, called.Load() != before
}

func fakeCloudflared(t *testing.T, code string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("fake cloudflared uses POSIX executable script")
	}
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	bin := filepath.Join(dir, "cloudflared")
	noErr(t, os.WriteFile(bin, []byte("#!/bin/sh\n"+code), 0o700))
	return bin
}

func TestPreviewFlagsAndBinds(t *testing.T) {
	if s, err := newDevShare(t.Context(), devShareOptions{}, "localhost:8080"); err != nil || s != nil {
		t.Fatalf("ordinary dev started sharing: %v", err)
	}
	for _, tc := range []struct {
		name  string
		args  []string
		valid bool
	}{
		{"lan with explicit IPv4", []string{"--share", "lan", "--addr=0.0.0.0:8080", "--json"}, true},
		{"lan with explicit IPv6", []string{"--share=lan", "--addr=[fd00::1]:8080"}, true},
		{"lan without bind", []string{"--share=lan"}, false},
		{"lan with loopback", []string{"--share=lan", "--addr=127.0.0.1:8080"}, false},
		{"lan with public IP", []string{"--share=lan", "--addr=8.8.8.8:8080"}, false},
		{"cloudflare with default bind", []string{"--share=cloudflare", "--share-routes=/app,/assets/*"}, true},
		{"cloudflare wildcard bind", []string{"--share=cloudflare", "--addr=:8080"}, false},
		{"cloudflare zero port", []string{"--share=cloudflare", "-p", "0"}, false},
		{"cloudflare wildcard route", []string{"--share=cloudflare", "--share-routes=/*"}, false},
		{"cloudflare internal route", []string{"--share=cloudflare", "--share-routes=/__gofastr/*"}, false},
		{"cloudflare admin route", []string{"--share=cloudflare", "--share-routes=/app/admin"}, false},
		{"QR without a mode", []string{"--share-qr"}, false},
		{"JSON without a mode", []string{"--json"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var opts devShareOptions
			addr, _, _, _, err := parseDevFlags(tc.args, &opts)
			if err == nil {
				err = opts.validateBind(addr)
			}
			if (err == nil) != tc.valid {
				t.Fatalf("flags %v got err %v", tc.args, err)
			}
		})
	}
}

func TestPreviewLANAddresses(t *testing.T) {
	for _, ip := range []string{"192.168.1.2", "fd00::2", "100.64.0.3"} {
		if got := lanIPs(ip); !slices.Equal(got, []string{ip}) {
			t.Fatalf("specific bind %s produced %v", ip, got)
		}
	}
	for _, ip := range []string{"127.0.0.1", "169.254.6.1", "fe80::1", "8.8.8.8"} {
		if usableLANIP(net.ParseIP(ip)) {
			t.Errorf("%s is not a private LAN URL", ip)
		}
	}
	for _, ip := range lanIPs("0.0.0.0") {
		if net.ParseIP(ip).To4() == nil {
			t.Errorf("IPv4-only bind yielded %s", ip)
		}
	}
}

func TestPreviewLANUsesAppSchemeAndPort(t *testing.T) {
	for _, ip := range lanIPs("0.0.0.0") {
		ln, err := net.Listen("tcp4", net.JoinHostPort(ip, "0"))
		if err != nil {
			continue
		}
		defer ln.Close()
		addr := ln.Addr().String()
		origin := (&url.URL{Scheme: "https", Host: addr}).String()
		if got := urlsForLANRecord(context.Background(), addr, origin); !slices.Equal(got, []string{origin}) {
			t.Fatalf("got %v for %s", got, origin)
		}
		return
	}
	t.Skip("no available private IPv4 interface")
}

func TestPreviewDisablesHoldReload(t *testing.T) {
	for k, v := range map[string]string{"GOFASTR_DEV": "1", "GOFASTR_ENV": "", "GOFASTR_DEV_LIVERELOAD_EXPOSE": "1", "GOFASTR_DEV_LIVERELOAD": "1"} {
		t.Setenv(k, v)
	}
	hold := must(newDevHold("0.0.0.0:0", true))(t)
	defer hold.release()
	if hold.liveReload {
		t.Fatal("sharing hold kept live reload")
	}
}

func TestPreviewJSONReadiness(t *testing.T) {
	urls := []string{"https://example.trycloudflare.com"}
	expires := time.Now().UTC().Truncate(time.Second)
	share := &devShare{opts: devShareOptions{mode: "cloudflare", json: true}, gateway: &previewGateway{code: "test-pair", session: "test-session"}}
	stdout := clitest.CovT_capStdout(t, func() {
		stderr := clitest.CovT_capStderr(t, func() {
			end := cli.BeginJSON()
			defer end()
			share.report(urls, expires)
		})
		if !strings.Contains(stderr, urls[0]) {
			t.Error("human preview URL not sent to stderr")
		}
	})
	var status struct {
		Status  string    `json:"status"`
		Mode    string    `json:"mode"`
		URLs    []string  `json:"urls"`
		Expires time.Time `json:"expires_at"`
	}
	noErr(t, json.Unmarshal([]byte(stdout), &status))
	if status.Status != "ready" || status.Mode != "cloudflare" || !slices.Equal(status.URLs, urls) || !status.Expires.Equal(expires) ||
		strings.Contains(stdout, share.gateway.code) || strings.Contains(stdout, share.gateway.session) {
		t.Fatalf("unexpected preview status %s", stdout)
	}
}

func TestPreviewLANReportsRegistryErrors(t *testing.T) {
	path := filepath.Join(t.TempDir(), "not-a-registry-directory")
	noErr(t, os.WriteFile(path, nil, 0o600))
	t.Setenv(localrun.EnvDir, path)
	if _, err := lanURLs(t.Context(), "0.0.0.0:8080", os.Getpid()); err == nil || !strings.Contains(err.Error(), "local run registry") {
		t.Fatalf("unavailable registry gave %v", err)
	}
}

func TestPreviewStaleProbeCannotAnnounceReadiness(t *testing.T) {
	s := &devShare{ctx: t.Context(), firstReady: make(chan []string, 1)}
	stale, cancel := context.WithCancel(s.ctx)
	defer cancel()
	s.appCancel = cancel
	s.pause()
	if s.announceAppReady(stale, []string{"http://stale"}) || s.appReady.Load() || len(s.firstReady) != 0 {
		t.Fatal("cancelled probe announced readiness")
	}
	active, stop := context.WithCancel(s.ctx)
	defer stop()
	if !s.announceAppReady(active, []string{"http://current"}) || !s.appReady.Load() || !slices.Equal(<-s.firstReady, []string{"http://current"}) {
		t.Fatal("current probe could not announce readiness")
	}
}

func TestPreviewJSONFailureAfterReadinessAddsNoDocument(t *testing.T) {
	share := &devShare{opts: devShareOptions{mode: "lan", json: true}}
	stdout := clitest.CovT_capStdout(t, func() {
		_ = clitest.CovT_capStderr(t, func() {
			end := cli.BeginJSON()
			defer end()
			share.report([]string{"http://192.168.1.2:8080"}, time.Time{})
			failDev("the app stopped")
		})
	})
	dec := json.NewDecoder(strings.NewReader(stdout))
	var status map[string]any
	if err := dec.Decode(&status); err != nil || status["status"] != "ready" || dec.More() {
		t.Fatalf("unexpected stdout documents: %q", stdout)
	}
}

func TestPreviewReadinessErrorNamesTheSetupRestart(t *testing.T) {
	s := &devShare{addr: "127.0.0.1:8080", gateway: &previewGateway{}}
	if msg := s.appReadinessError().Error(); !strings.Contains(msg, "first-run setup") || !strings.Contains(msg, "restart") {
		t.Fatalf("readiness error = %s", msg)
	}
}

func TestPreviewPairingCodeMustMatchExactly(t *testing.T) {
	g := testPreview(t, "", appSays("app"))
	for _, tc := range []struct{ name, target, body string }{
		{"missing code", previewPairPath, ""}, {"empty code", previewPairPath, "code="},
		{"same length, one byte off", previewPairPath, "code=test-paiR"},
		{"prefix of the code", previewPairPath, "code=test-pai"},
		{"code with a suffix", previewPairPath, "code=test-pair2"},
		{"code with a leading space", previewPairPath, "code=+test-pair"},
		{"code only in the query", previewPairPath + "?code=test-pair", ""},
		{"wrong code first", previewPairPath, "code=wrong&code=test-pair"},
		{"oversized form", previewPairPath, "pad=" + strings.Repeat("x", 1100) + "&code=test-pair"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if w := previewPairAttempt(g, tc.target, tc.body); w.Code != http.StatusUnauthorized || len(w.Result().Cookies()) != 0 {
				t.Fatalf("status %d cookies %v", w.Code, w.Result().Cookies())
			}
		})
	}
	r := previewRequest(http.MethodGet, "/")
	r.AddCookie(pairPreview(t, g))
	if w := previewResponse(g, r); w.Code != http.StatusOK || w.Body.String() != "app" {
		t.Fatalf("correct code failed: %d %s", w.Code, w.Body.String())
	}
}

func TestPreviewRequiresOneHTTPSForwardedProto(t *testing.T) {
	g := testPreview(t, "", appSays("app"))
	c := pairPreview(t, g)
	for _, values := range [][]string{nil, {""}, {"http"}, {"HTTP"}, {"https, http"}, {"https", "https"}, {"http", "https"}} {
		r := previewRequest(http.MethodGet, "/")
		r.AddCookie(c)
		r.Header.Del("X-Forwarded-Proto")
		for _, v := range values {
			r.Header.Add("X-Forwarded-Proto", v)
		}
		if w := previewResponse(g, r); w.Code != http.StatusNotFound {
			t.Errorf("X-Forwarded-Proto %q accepted: %d", values, w.Code)
		}
	}
	pair := previewRequest(http.MethodPost, previewPairPath)
	pair.Body = io.NopCloser(strings.NewReader("code=test-pair"))
	pair.Header.Set("X-Forwarded-Proto", "http")
	pair.Header.Set("Origin", "https://"+testPreviewHost)
	pair.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if w := previewResponse(g, pair); w.Code != http.StatusNotFound || len(w.Result().Cookies()) != 0 {
		t.Errorf("plain HTTP pairing: %d", w.Code)
	}
	r := previewRequest(http.MethodGet, "/")
	r.AddCookie(c)
	if w := previewResponse(g, r); w.Code != http.StatusOK {
		t.Fatalf("single https refused: %d", w.Code)
	}
}

func TestPreviewForwardsOnlyTheWrappedOrigin(t *testing.T) {
	g := testPreview(t, "", http.NotFoundHandler())
	c := pairPreview(t, g)
	hold := must(newDevHold("127.0.0.1:0", true))(t)
	defer hold.release()
	foreign := httptest.NewServer(appSays("foreign process"))
	defer foreign.Close()
	for _, tc := range []struct{ name, addr string }{{"dev hold page", hold.addr}, {"foreign process", strings.TrimPrefix(foreign.URL, "http://")}} {
		g.target.Host = tc.addr
		r := previewRequest(http.MethodGet, "/")
		r.AddCookie(c)
		if w := previewResponse(g, r); w.Code != http.StatusServiceUnavailable || !strings.HasPrefix(w.Body.String(), "Preview app unavailable") {
			t.Errorf("%s forwarded: %d %q", tc.name, w.Code, w.Body.String())
		}
	}
}

func TestPreviewRefusesEventStreams(t *testing.T) {
	for _, contentType := range []string{"text/event-stream", "Text/Event-Stream; charset=utf-8"} {
		g := testPreview(t, "/events", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", contentType)
			_, _ = fmt.Fprint(w, "data: app-event\n\n")
		}))
		r := previewRequest(http.MethodGet, "/events")
		r.AddCookie(pairPreview(t, g))
		if w := previewResponse(g, r); w.Code != http.StatusServiceUnavailable || strings.Contains(w.Body.String(), "app-event") {
			t.Errorf("%s forwarded: %d %q", contentType, w.Code, w.Body.String())
		}
	}
}

func TestPreviewChildEnvDisablesDevSurfaces(t *testing.T) {
	parent := []string{"GOFASTR_ENV=", "GOFASTR_DEV_MCP=1", "GOFASTR_DEV_MCP_EXPOSE=1", "GOFASTR_DEV_LIVERELOAD=1", "GOFASTR_DEV_LIVERELOAD_EXPOSE=1", "GOFASTR_DEV_LAYOUT=1"}
	for _, tc := range []struct {
		name  string
		share *devShare
	}{
		{"ordinary dev", nil},
		{"lan", &devShare{opts: devShareOptions{mode: "lan"}}},
		{"cloudflare", &devShare{opts: devShareOptions{mode: "cloudflare"}, gateway: &previewGateway{originKey: "test-origin"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, kv := range (&exec.Cmd{Env: tc.share.childEnv(BuildDevChildEnv(parent, "0.0.0.0:8080"))}).Environ() {
				if k, v, _ := strings.Cut(kv, "="); strings.HasPrefix(k, "GOFASTR_") {
					t.Setenv(k, v)
				}
			}
			if !dev.Enabled() || dev.DevMCPEnabled() != (tc.share == nil) || dev.LiveReloadEnabled() != (tc.share == nil) || dev.LayoutLayerEnabled() != (tc.share == nil) {
				t.Errorf("surface states wrong for %s", tc.name)
			}
		})
	}
}

func TestQuickTunnelScrubsEnvironmentAndConfig(t *testing.T) {
	record := t.TempDir()
	bin := fakeCloudflared(t, fmt.Sprintf(`
if [ "$1" = --version ]; then export -p > '%[1]s/version-env'; printf 'cloudflared version 2026.9.2\n'; exit 0; fi
printf '%%s\n' "$@" > '%[1]s/args'
export -p > '%[1]s/env'
printf '%%s\n' 'INF | https://example-preview.trycloudflare.com |' >&2
exec /bin/sleep 60
`, record))
	home := t.TempDir()
	writeDevFile(t, filepath.Join(home, ".cloudflared", "config.yml"), "tunnel: leak-named\n")
	for k, v := range map[string]string{
		"HOME": home, "USERPROFILE": home, "XDG_CONFIG_HOME": home,
		"TUNNEL_TOKEN": "leak-token", "TUNNEL_ORIGIN_CERT": filepath.Join(home, "cert.pem"), "TUNNEL_HOSTNAME": "leak.example.com",
	} {
		t.Setenv(k, v)
	}
	must(findCloudflared(t.Context()))(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	s := &devShare{ctx: ctx, cloudflared: bin, gateway: newPreviewGateway("127.0.0.1:1", "", &atomic.Bool{}, "test-origin", "test-pair", "test-session")}
	var args []string
	var config []byte
	err := s.runQuickTunnel(func(context.Context, string, string, <-chan struct{}) error {
		raw, rErr := os.ReadFile(filepath.Join(record, "args"))
		args = strings.Split(strings.TrimSpace(string(raw)), "\n")
		if i := slices.Index(args, "--config"); rErr == nil && i >= 0 && i+1 < len(args) {
			config, _ = os.ReadFile(args[i+1])
		}
		return errStopTunnel
	})
	if !errors.Is(err, errStopTunnel) || len(args) == 0 || args[0] != "tunnel" || string(config) != "{}\n" {
		t.Fatalf("tunnel err=%v args=%q config=%q", err, args, config)
	}
	for _, name := range []string{"version-env", "env"} {
		env := string(must(os.ReadFile(filepath.Join(record, name)))(t))
		if !strings.Contains(env, filepath.Dir(bin)) {
			t.Fatalf("%s missing PATH", name)
		}
		for _, leak := range []string{"TUNNEL_", "leak-", home} {
			if strings.Contains(env, leak) {
				t.Errorf("%s leaked %q", name, leak)
			}
		}
	}
}

func TestPreviewLANAddressesAreLocalCAAddresses(t *testing.T) {
	for _, tc := range []struct {
		ip  string
		lan bool
	}{
		{"192.168.1.2", true}, {"10.1.2.3", true}, {"172.16.0.1", true}, {"100.64.0.3", true}, {"fd00::2", true}, {"::ffff:192.168.1.2", true},
		{"127.0.0.1", false}, {"::1", false}, {"169.254.6.1", false}, {"fe80::1", false}, {"8.8.8.8", false}, {"192.0.2.1", false}, {"2001:db8::1", false}, {"0.0.0.0", false},
	} {
		if usableLANIP(net.ParseIP(tc.ip)) != tc.lan || (tc.lan && localca.CheckHost(tc.ip) != nil) {
			t.Errorf("LAN check failed for %s", tc.ip)
		}
	}
	var want []string
	for _, addr := range localca.InterfaceAddrs() {
		want = append(want, addr.String())
	}
	got := lanIPs("")
	for _, ip := range got {
		if !usableLANIP(net.ParseIP(ip)) {
			t.Errorf("wildcard bind listed %s", ip)
		}
	}
	if !slices.Equal(slices.Sorted(slices.Values(got)), slices.Sorted(slices.Values(want))) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestPreviewLANAddressesFilterByBind(t *testing.T) {
	addrs := []netip.Addr{netip.MustParseAddr("192.168.1.2"), netip.MustParseAddr("fd00::2"), netip.MustParseAddr("10.0.0.5")}
	for _, tc := range []struct {
		bind string
		want []string
	}{
		{"0.0.0.0", []string{"192.168.1.2", "10.0.0.5"}}, {"::", []string{"192.168.1.2", "fd00::2", "10.0.0.5"}},
		{"", []string{"192.168.1.2", "fd00::2", "10.0.0.5"}}, {"10.9.8.7", []string{"10.9.8.7"}}, {"fd00::9", []string{"fd00::9"}},
	} {
		if got := lanIPsFrom(tc.bind, addrs); !slices.Equal(got, tc.want) {
			t.Errorf("bind %q got %v, want %v", tc.bind, got, tc.want)
		}
	}
}

func checkPreviewAppHeaders(t *testing.T, r *http.Request) {
	t.Helper()
	if r.Host != testPreviewHost || r.TLS == nil || r.RemoteAddr != "192.0.2.1:0" {
		t.Errorf("wrong authority/transport/addr: %s %s", r.Host, r.RemoteAddr)
	}
	if _, err := r.Cookie(previewCookie); err == nil || r.Header.Get(devpreview.OriginKeyHeader) != "" {
		t.Error("preview credential reached app")
	}
	for _, h := range []string{"X-Forwarded-For", "X-Forwarded-Proto", "X-Forwarded-Host", "Forwarded", "Cf-Connecting-Ip", "X-Original-Url", "X-Original-Proto", "X-Original-Host", "X-Client-Ip"} {
		if r.Header.Get(h) != "" {
			t.Errorf("untrusted header reached app: %s", h)
		}
	}
}

func previewAuthApp(t *testing.T) http.Handler {
	t.Helper()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		checkPreviewAppHeaders(t, r)
		if r.URL.Path == "/private" {
			if c, err := r.Cookie("app-auth"); err != nil || c.Value != "app-session" {
				http.Error(w, "app login required", http.StatusUnauthorized)
				return
			}
			http.SetCookie(w, &http.Cookie{Name: "app-auth", Value: "renewed", Secure: true, HttpOnly: true})
			http.Redirect(w, r, "/assets/logo.png", http.StatusSeeOther)
			return
		}
		_, _ = fmt.Fprint(w, r.URL.Path)
	})
}

func TestPreviewGatewayPairingAndAppAuth(t *testing.T) {
	g := testPreview(t, "/private,/assets/*", previewAuthApp(t))
	c := pairPreview(t, g)
	r := previewRequest(http.MethodGet, "/private")
	r.AddCookie(c)
	if w := previewResponse(g, r); w.Code != http.StatusUnauthorized || !strings.Contains(w.Body.String(), "app login") {
		t.Fatalf("pairing bypassed app auth: %d", w.Code)
	}
	r = previewRequest(http.MethodPost, "/private")
	r.AddCookie(c)
	r.AddCookie(&http.Cookie{Name: "app-auth", Value: "app-session"})
	for k, v := range map[string]string{
		"Origin": "https://" + testPreviewHost, "X-Forwarded-For": "127.0.0.1", "X-Forwarded-Host": "localhost",
		"Forwarded": "for=127.0.0.1;proto=http", "Cf-Connecting-Ip": "127.0.0.1", "X-Original-Url": "/mcp",
		"X-Original-Proto": "http", "X-Original-Host": "localhost", "X-Client-IP": "127.0.0.1",
	} {
		r.Header.Set(k, v)
	}
	w := previewResponse(g, r)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/assets/logo.png" || len(w.Result().Cookies()) != 1 ||
		w.Result().Cookies()[0].Name != "app-auth" || w.Header().Get(devpreview.OriginReadyHeader) != "" || w.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatalf("app response changed: %d %v", w.Code, w.Header())
	}
	g.ready.Store(false)
	r = previewRequest(http.MethodGet, "/assets/logo.png")
	r.AddCookie(c)
	if w := previewResponse(g, r); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("didn't pause for rebuild: %d", w.Code)
	}
	g.ready.Store(true)
	if w := previewResponse(g, r); w.Code != http.StatusOK || w.Body.String() != "/assets/logo.png" {
		t.Fatalf("didn't resume after rebuild: %d", w.Code)
	}
}

func TestPreviewGatewayRejectsProtectedRequests(t *testing.T) {
	g := testPreview(t, "/assets/*", http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		t.Errorf("protected request reached app: %s %s", r.Method, r.URL)
	}))
	c := pairPreview(t, g)
	for _, path := range []string{"/mcp", "/.debug/stats", "/debug/pprof", "/admin", "/credentials", "/__livereload",
		"/__gofastr/local-ca.crt", "/__gofastr/sse", "/.well-known/mcp.json", "/assets/../mcp",
		"/assets/%2e%2e/mcp", "/assets/%2Fadmin", "/assets/admin/panel", "/assets//admin", "/diagnostics"} {
		r := previewRequest(http.MethodGet, path)
		r.AddCookie(c)
		if w := previewResponse(g, r); w.Code != http.StatusNotFound {
			t.Errorf("%s: got %d, want 404", path, w.Code)
		}
	}
	r := previewRequest(http.MethodGet, "/")
	r.RemoteAddr = "127.0.0.1:10000"
	r.Header.Set(devpreview.OriginKeyHeader, "test-origin")
	r.Header.Set("Cf-Connecting-IP", "127.0.0.1")
	if w := previewResponse(g, r); w.Code != http.StatusUnauthorized {
		t.Fatalf("loopback bypassed pairing: %d", w.Code)
	}
	r.AddCookie(c)
	r.Host = "localhost"
	r.Header.Set("X-Forwarded-Host", testPreviewHost)
	if w := previewResponse(g, r); w.Code != http.StatusNotFound {
		t.Fatalf("spoofed Host accepted: %d", w.Code)
	}
	r = previewRequest(http.MethodPost, "/")
	r.AddCookie(c)
	r.Header.Set("Origin", "https://other.trycloudflare.com")
	if w := previewResponse(g, r); w.Code != http.StatusForbidden {
		t.Fatalf("cross-origin write accepted: %d", w.Code)
	}
	r = previewRequest(http.MethodGet, "/")
	r.AddCookie(c)
	r.Header.Set("Upgrade", "websocket")
	if w := previewResponse(g, r); w.Code != http.StatusForbidden {
		t.Fatalf("WebSocket accepted: %d", w.Code)
	}
}

func TestPreviewPairingRefusesCrossOrigin(t *testing.T) {
	g := testPreview(t, "", http.NotFoundHandler())
	for _, origin := range []string{"", "null", "http://" + testPreviewHost, "https://other.trycloudflare.com"} {
		r := previewRequest(http.MethodPost, previewPairPath)
		r.Body = io.NopCloser(strings.NewReader("code=test-pair"))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		if w := previewResponse(g, r); w.Code != http.StatusForbidden || w.Header().Get("Set-Cookie") != "" {
			t.Errorf("pairing accepted origin %q: %d", origin, w.Code)
		}
	}
}

func TestPreviewPairingRejectsInvalidCode(t *testing.T) {
	g := testPreview(t, "", http.NotFoundHandler())
	for _, code := range []string{"", "test-invalid"} {
		if w := previewPairAttempt(g, previewPairPath, url.Values{"code": {code}}.Encode()); w.Code != http.StatusUnauthorized || w.Header().Get("Set-Cookie") != "" {
			t.Errorf("invalid code %q not rejected: %d", code, w.Code)
		}
	}
}

func TestPreviewGatewayExpiresAndRevokes(t *testing.T) {
	failApp := http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("expired or revoked access reached app") })
	g := testPreview(t, "", failApp)
	r := previewRequest(http.MethodGet, "/")
	r.AddCookie(pairPreview(t, g))
	g.public.Store(&previewPublic{host: testPreviewHost, expires: time.Now().Add(-time.Second)})
	if w := previewResponse(g, r); w.Code != http.StatusGone {
		t.Fatalf("expired accepted: %d", w.Code)
	}
	g.public.Store(nil)
	if w := previewResponse(g, r); w.Code != http.StatusNotFound {
		t.Fatalf("revoked accepted: %d", w.Code)
	}
	restarted := testPreview(t, "", failApp)
	restarted.session = "new-session"
	if w := previewResponse(restarted, r); w.Code != http.StatusUnauthorized {
		t.Fatalf("previous session accepted: %d", w.Code)
	}
}

func TestPreviewGatewayAllowsOnlyNormalizedPaths(t *testing.T) {
	var called atomic.Int32
	g := testPreview(t, "/assets/*", countingApp(&called))
	c := pairPreview(t, g)
	if code, reached := previewReaches(t, g, c, &called, http.MethodGet, "/assets/logo.png"); code != http.StatusOK || !reached {
		t.Fatalf("/assets/logo.png: %d %v", code, reached)
	}
	for _, path := range []string{"/assets//logo.png", "/assets/./logo.png"} {
		if code, reached := previewReaches(t, g, c, &called, http.MethodGet, path); code != http.StatusNotFound || reached {
			t.Errorf("%s: %d %v", path, code, reached)
		}
	}
}

func TestPreviewGatewayServesRuntimeModules(t *testing.T) {
	var called atomic.Int32
	g := testPreview(t, "", countingApp(&called))
	c := pairPreview(t, g)
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		for _, path := range []string{"/__gofastr/runtime/headless-menu.js", "/__gofastr/runtime/rpc.js", "/__gofastr/runtime/site_ping.js"} {
			if code, reached := previewReaches(t, g, c, &called, method, path); code != http.StatusOK || !reached {
				t.Errorf("%s %s: %d %v", method, path, code, reached)
			}
		}
	}
	for _, path := range []string{"/__gofastr/runtime/", "/__gofastr/runtime/.js", "/__gofastr/runtime/menu.css",
		"/__gofastr/runtime/a.b.js", "/__gofastr/runtime/x/y.js", "/__gofastr/runtime/../admin.js",
		"/__gofastr/runtime/%2e%2e.js", "/__gofastr/runtime/menu.js/", "/__gofastr/runtimeX/menu.js",
		"/__gofastr/action", "/__gofastr/session", "/__gofastr/sse"} {
		if code, reached := previewReaches(t, g, c, &called, http.MethodGet, path); code != http.StatusNotFound || reached {
			t.Errorf("%s: %d %v", path, code, reached)
		}
	}
	r := previewRequest(http.MethodPost, "/__gofastr/runtime/headless-menu.js")
	r.AddCookie(c)
	r.Header.Set("Origin", "https://"+testPreviewHost)
	before := called.Load()
	if w := previewResponse(g, r); w.Code != http.StatusNotFound || called.Load() != before {
		t.Fatalf("POST to runtime module: %d", w.Code)
	}
}

type previewPageHTML string

func (p previewPageHTML) Render() render.HTML { return render.HTML(p) }

func frameworkScriptSrc(n *xhtml.Node) (string, bool) {
	if n.Type != xhtml.ElementNode || n.Data != "script" {
		return "", false
	}
	for _, attr := range n.Attr {
		if attr.Key == "src" && strings.HasPrefix(attr.Val, "/__gofastr/") {
			p, _, _ := strings.Cut(attr.Val, "?")
			return p, true
		}
	}
	return "", false
}

func renderedFrameworkScripts(t *testing.T, h http.Handler, paths ...string) []string {
	t.Helper()
	seen := map[string]bool{}
	var out []string
	for _, pagePath := range paths {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "http://localhost"+pagePath, nil))
		if w.Code != http.StatusOK {
			t.Fatalf("render %s: status %d", pagePath, w.Code)
		}
		doc, err := xhtml.Parse(strings.NewReader(w.Body.String()))
		if err != nil {
			t.Fatalf("parse %s: %v", pagePath, err)
		}
		for n := range doc.Descendants() {
			if p, ok := frameworkScriptSrc(n); ok && !seen[p] {
				seen[p] = true
				out = append(out, p)
			}
		}
	}
	return out
}

func TestPreviewGatewayServesRenderedPageScripts(t *testing.T) {
	a := app.NewApp("preview-scripts")
	a.Register("/", previewPageHTML("<p>home</p>"), nil)
	a.Register("/shared", previewPageHTML("<p>shared</p>"), nil, app.Shared(app.SharedPage{}))
	r := router.New()
	uihost.New(a).Mount(r)

	scripts := renderedFrameworkScripts(t, r, "/", "/shared")
	for _, want := range []string{"/__gofastr/runtime.js", "/__gofastr/visitor.js"} {
		if !slices.Contains(scripts, want) {
			t.Fatalf("rendered pages did not load %s (got %v)", want, scripts)
		}
	}

	var called atomic.Int32
	g := testPreview(t, "", countingApp(&called))
	c := pairPreview(t, g)
	for _, p := range scripts {
		for _, method := range []string{http.MethodGet, http.MethodHead} {
			if code, reached := previewReaches(t, g, c, &called, method, p); code != http.StatusOK || !reached {
				t.Errorf("%s %s: %d %v", method, p, code, reached)
			}
		}
	}
	if code, reached := previewReaches(t, g, c, &called, http.MethodGet, "/__gofastr/visitor"); code != http.StatusNotFound || reached {
		t.Errorf("GET /__gofastr/visitor: %d %v, want 404", code, reached)
	}
	req := previewRequest(http.MethodPost, "/__gofastr/visitor.js")
	req.AddCookie(c)
	req.Header.Set("Origin", "https://"+testPreviewHost)
	before := called.Load()
	if w := previewResponse(g, req); w.Code != http.StatusNotFound || called.Load() != before {
		t.Fatalf("POST /__gofastr/visitor.js: %d", w.Code)
	}
}

func TestPreviewLoginPolicyHashesItsStyle(t *testing.T) {
	for i, page := range previewLoginPages() {
		_, rest, _ := strings.Cut(page.markup, "<style>")
		css, _, closed := strings.Cut(rest, "</style>")
		if !closed || strings.Count(page.markup, "<style") != 1 || css == "" {
			t.Fatalf("page %d missing single <style> block", i)
		}
		sum := sha256.Sum256([]byte(css))
		want := "style-src 'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "';"
		if !strings.Contains(page.policy, want) {
			t.Errorf("page %d policy missing %s", i, want)
		}
	}
}

func TestQuickTunnelStrictURLParsing(t *testing.T) {
	out := &quickTunnelOutput{urls: make(chan string, 1)}
	for _, line := range []string{
		"https://other.example.com\n", "https://preview.trycloudflare.com.evil.example\n",
		"http://preview.trycloudflare.com\n", "https://preview.trycloudflare.com/with-path\n",
		"https://preview.trycloudflare.com?token=value\n", strings.Repeat("x", 4096) + " https://preview.trycloudflare.com\n",
	} {
		_, _ = out.Write([]byte(line))
		select {
		case u := <-out.urls:
			t.Errorf("malformed banner accepted: %q", u)
		default:
		}
	}
	_, _ = out.Write([]byte("2026-12-06T12:00:00Z INF | https://random-"))
	_, _ = out.Write([]byte("name.trycloudflare.com |\r\n"))
	select {
	case u := <-out.urls:
		if u != "https://random-name.trycloudflare.com" {
			t.Fatalf("got %q", u)
		}
	default:
		t.Fatal("split banner not parsed")
	}
}

func TestQuickTunnelDetectsExecutableAndVersion(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	if _, err := findCloudflared(t.Context()); err == nil || !strings.Contains(err.Error(), "install cloudflared") {
		t.Fatalf("missing executable gave %v", err)
	}
	bin := fakeCloudflared(t, "printf '%s\\n' 'cloudflared version 2026.9.2'\n")
	if got, err := findCloudflared(t.Context()); err != nil || got != bin {
		t.Fatalf("got %s, %v", got, err)
	}
	noErr(t, os.WriteFile(bin, []byte("#!/bin/sh\nprintf 'unexpected version\\n'\n"), 0o700))
	if _, err := findCloudflared(t.Context()); err == nil {
		t.Fatal("accepted unusable version output")
	}
}

func TestQuickTunnelProcessLifecycle(t *testing.T) {
	bin := fakeCloudflared(t, "printf '%s\\n' 'INF | https://example-preview.trycloudflare.com |' >&2\nexec /bin/sleep 60\n")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ctx, timeout := context.WithTimeout(ctx, 10*time.Second)
	defer timeout()
	s := &devShare{ctx: ctx, cloudflared: bin, gateway: newPreviewGateway("127.0.0.1:1", "", &atomic.Bool{}, "test-origin", "test-pair", "test-session")}
	checked, result := make(chan (<-chan struct{}), 1), make(chan error, 1)
	go func() {
		result <- s.runQuickTunnel(func(ctx context.Context, address, proof string, done <-chan struct{}) error {
			p := s.gateway.public.Load()
			if address != "https://"+p.host || proof != p.probe {
				return fmt.Errorf("bad readiness URL or proof")
			}
			checked <- done
			<-ctx.Done()
			return ctx.Err()
		})
	}()
	var done <-chan struct{}
	select {
	case done = <-checked:
	case err := <-result:
		t.Fatalf("tunnel exited early: %v", err)
	case <-ctx.Done():
		t.Fatal("fake tunnel never reached readiness")
	}
	cancel()
	select {
	case err := <-result:
		if err != context.Canceled || s.gateway.public.Load() != nil {
			t.Fatalf("cancellation failed: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("tunnel cleanup timed out")
	}
	select {
	case <-done:
	default:
		t.Fatal("tunnel child not reaped")
	}
}

func TestQuickTunnelReportsEarlyExit(t *testing.T) {
	bin := fakeCloudflared(t, "exit 7\n")
	s := &devShare{ctx: t.Context(), cloudflared: bin, gateway: newPreviewGateway("127.0.0.1:1", "", &atomic.Bool{}, "test-origin", "test-pair", "test-session")}
	err := s.runQuickTunnel(func(context.Context, string, string, <-chan struct{}) error {
		t.Fatal("readiness checked without URL")
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), "exited before publishing") {
		t.Fatalf("process failure did not surface: %v", err)
	}
}

func TestQuickTunnelReadinessChecksGatewayProof(t *testing.T) {
	g := testPreview(t, "", http.NotFoundHandler())
	g.public.Store(&previewPublic{host: testPreviewHost, probe: "gateway-proof", expires: time.Now().Add(time.Hour)})
	edge := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Host = testPreviewHost
		r.Header.Set("X-Forwarded-Proto", "https")
		g.ServeHTTP(w, r)
	}))
	defer edge.Close()
	if tunnelEdgeReady(t.Context(), edge.Client(), edge.URL, "wrong-proof") || !tunnelEdgeReady(t.Context(), edge.Client(), edge.URL, "gateway-proof") {
		t.Fatal("gateway proof readiness check mismatch")
	}
}

func TestQuickTunnelReadinessNeedsNoContent(t *testing.T) {
	for _, tc := range []struct {
		status int
		ready  bool
	}{{http.StatusNoContent, true}, {http.StatusOK, false}} {
		edge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("X-Gofastr-Preview-Ready", "gateway-proof")
			w.WriteHeader(tc.status)
		}))
		got := tunnelEdgeReady(t.Context(), edge.Client(), edge.URL, "gateway-proof")
		edge.Close()
		if got != tc.ready {
			t.Errorf("status %d ready=%v want %v", tc.status, got, tc.ready)
		}
	}
}

func TestQuickTunnelWaitsForTheGatewayProof(t *testing.T) {
	g := testPreview(t, "", http.NotFoundHandler())
	g.public.Store(&previewPublic{host: testPreviewHost, probe: "gateway-proof", expires: time.Now().Add(time.Hour)})
	edge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Host = testPreviewHost
		r.Header.Set("X-Forwarded-Proto", "https")
		g.ServeHTTP(w, r)
	}))
	defer edge.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 1500*time.Millisecond)
	defer cancel()
	if err := waitForTunnelEdge(ctx, edge.URL, "wrong-proof", make(chan struct{})); err == nil || !strings.Contains(err.Error(), "not ready") {
		t.Fatalf("wrong proof accepted: %v", err)
	}
	ctx2, cancel2 := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel2()
	noErr(t, waitForTunnelEdge(ctx2, edge.URL, "gateway-proof", make(chan struct{})))
}

func watched(root string, w *Watch) []string {
	if resolved, err := filepath.EvalSymlinks(root); err == nil {
		root = resolved
	}
	var got []string
	for p := range w.Scan() {
		rel, _ := filepath.Rel(root, p)
		got = append(got, filepath.ToSlash(rel))
	}
	slices.Sort(got)
	return got
}

func TestWatcherKeepsGenSourcePackages(t *testing.T) {
	root := t.TempDir()
	treetest.Write(t, root, map[string]string{
		"go.mod":     "module example.com/w\n\ngo 1.22\n",
		"main.go":    "package main\n\nimport (\n\t_ \"example.com/w/gen\"\n\t_ \"example.com/w/internal/gen\"\n)\n\nfunc main() {}\n",
		"gen/api.go": "package gen\n", "internal/gen/m.go": "package gen\n",
		"web/dist/app.js": "x", "dist/bundle.js": "x", "tmp/scratch.go": "package scratch\n",
		"node_modules/x/i.js": "x", ".gofastr/state.md": "x",
	})
	want := []string{"gen/api.go", "internal/gen/m.go", "main.go", "web/dist/app.js"}
	if got := watched(root, NewWatch(context.Background(), root, ".", nil)); !slices.Equal(got, want) {
		t.Fatalf("watched %v, want %v", got, want)
	}
}

func TestWatcherWalksPkgGen(t *testing.T) {
	root := t.TempDir()
	treetest.Write(t, root, map[string]string{"go.mod": "module example.com/w\n\ngo 1.22\n", "gen/main.go": "package main\n\nfunc main() {}\n"})
	want := []string{"gen/main.go"}
	if got := watched(root, NewWatch(context.Background(), root, "./gen", nil)); !slices.Equal(got, want) {
		t.Fatalf("watched %v, want %v", got, want)
	}
	noErr(t, os.Remove(filepath.Join(root, "go.mod")))
	if got := watched(root, NewWatch(context.Background(), root, "./gen", nil)); !slices.Equal(got, want) {
		t.Fatalf("watched %v with go list failing, want %v", got, want)
	}
}

func TestWatcherKeepsGraphOnBrokenSave(t *testing.T) {
	root := t.TempDir()
	treetest.Write(t, root, map[string]string{
		"go.mod": "module example.com/w\n\ngo 1.22\n", "main.go": "package main\n\nimport _ \"example.com/w/gen\"\n\nfunc main() {}\n", "gen/api.go": "package gen\n",
	})
	w := NewWatch(context.Background(), root, ".", nil)
	treetest.Write(t, root, map[string]string{"main.go": "package main\n\nimport _ \"example.com/w/gen\n\nfunc main() {}\n"})
	w.Refresh()
	if got := watched(root, w); !slices.Contains(got, "gen/api.go") {
		t.Fatalf("watched %v after half-typed import", got)
	}
	treetest.Write(t, root, map[string]string{"go.mod": "not a go.mod"})
	w.Refresh()
	if got := watched(root, w); !slices.Contains(got, "gen/api.go") {
		t.Fatalf("watched %v after broken save", got)
	}
}

func TestRebaseKeepsRealChanges(t *testing.T) {
	since, dir := time.Now(), t.TempDir()
	fresh, gone := filepath.Join(dir, "fresh.go"), filepath.Join(dir, "gone.go")
	curr := map[string]time.Time{fresh: since.Add(time.Minute)}
	if next := rebase(map[string]time.Time{}, curr, since); !Changed(next, curr) {
		t.Errorf("fresh file joined as baseline: %v", next)
	}
	prev := map[string]time.Time{gone: since.Add(-time.Hour)}
	if next := rebase(prev, map[string]time.Time{}, since); !Changed(next, map[string]time.Time{}) {
		t.Errorf("gone file dropped from snapshot: %v", next)
	}
}

func TestRefreshKeepsNewestGraph(t *testing.T) {
	root := t.TempDir()
	treetest.Write(t, root, map[string]string{"gen/a.go": "package gen\n", "main.go": "package main\n"})
	release := make(chan struct{})
	var calls int
	var mu sync.Mutex
	prev := listDeps
	listDeps = func(context.Context, string, string, []string) ([]string, error) {
		mu.Lock()
		calls++
		n := calls
		mu.Unlock()
		switch n {
		case 1:
			return []string{root}, nil
		case 2:
			<-release
			return []string{root}, nil
		default:
			return []string{root, filepath.Join(root, "gen")}, nil
		}
	}
	t.Cleanup(func() { listDeps = prev })
	w := NewWatch(context.Background(), root, ".", nil)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); w.Refresh() }()
	time.Sleep(50 * time.Millisecond)
	go func() { defer wg.Done(); w.Refresh() }()
	time.Sleep(50 * time.Millisecond)
	close(release)
	wg.Wait()
	if got := watched(root, w); !slices.Contains(got, "gen/a.go") {
		t.Fatalf("older graph overwrote newer: %v", got)
	}
}

func TestRefreshDropsRemovedImport(t *testing.T) {
	root := t.TempDir()
	treetest.Write(t, root, map[string]string{
		"go.mod": "module example.com/w\n\ngo 1.22\n", "main.go": "package main\n\nimport _ \"example.com/w/gen\"\n\nfunc main() {}\n", "gen/api.go": "package gen\n",
	})
	w := NewWatch(context.Background(), root, ".", nil)
	if !slices.Contains(watched(root, w), "gen/api.go") {
		t.Fatal("imported gen/ missing")
	}
	treetest.Write(t, root, map[string]string{"main.go": "package main\n\nfunc main() {}\n"})
	w.Refresh()
	if slices.Contains(watched(root, w), "gen/api.go") {
		t.Fatal("gen/ stayed watched after import dropped")
	}
}

func TestWatchQueryEndsOnCancel(t *testing.T) {
	ln := must(net.Listen("tcp", "127.0.0.1:0"))(t)
	defer ln.Close()
	var held []net.Conn
	var mu sync.Mutex
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			held = append(held, c)
			mu.Unlock()
		}
	}()
	t.Cleanup(func() {
		mu.Lock()
		defer mu.Unlock()
		for _, c := range held {
			c.Close()
		}
	})
	root := t.TempDir()
	treetest.Write(t, root, map[string]string{
		"go.mod":  "module example.com/w\n\ngo 1.22\n\nrequire example.invalid/stall v1.0.0\n",
		"main.go": "package main\n\nimport _ \"example.invalid/stall\"\n\nfunc main() {}\n",
	})
	for k, v := range map[string]string{"GOPROXY": "http://" + ln.Addr().String(), "GOFLAGS": "-mod=mod", "GOSUMDB": "off", "GONOSUMDB": "", "GOPRIVATE": "", "GONOPROXY": "", "GOWORK": "off"} {
		t.Setenv(k, v)
	}
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(300*time.Millisecond, cancel)
	start := time.Now()
	NewWatch(ctx, root, ".", nil)
	if took := time.Since(start); took > 8*time.Second {
		t.Fatalf("dependency query ran %v past cancel", took)
	}
}

func TestWatchUsesBuildEnv(t *testing.T) {
	root := t.TempDir()
	treetest.Write(t, root, map[string]string{
		"go.mod": "module example.com/w\n\ngo 1.22\n", "main.go": "package main\n\nfunc main() {}\n",
		"nocgo.go": "//go:build !cgo\n\npackage main\n\nimport _ \"example.com/w/gen\"\n", "gen/api.go": "package gen\n",
	})
	if !slices.Contains(watched(root, NewWatch(context.Background(), root, ".", append(os.Environ(), "CGO_ENABLED=0"))), "gen/api.go") {
		t.Fatal("CGO_ENABLED=0 missed gen/api.go")
	}
	if slices.Contains(watched(root, NewWatch(context.Background(), root, ".", append(os.Environ(), "CGO_ENABLED=1"))), "gen/api.go") {
		t.Fatal("CGO_ENABLED=1 unexpectedly watched gen/api.go")
	}
}

func TestRefreshIsNotAChange(t *testing.T) {
	root := t.TempDir()
	treetest.Write(t, root, map[string]string{"main.go": "package main\n", "gen/api.go": "package gen\n"})
	old := time.Now().Add(-time.Hour)
	touch := func(f string, at time.Time) { noErr(t, os.Chtimes(filepath.Join(root, f), at, at)) }
	touch("main.go", old)
	touch("gen/api.go", old)
	var graph []string
	var mu sync.Mutex
	prev := listDeps
	listDeps = func(context.Context, string, string, []string) ([]string, error) {
		mu.Lock()
		defer mu.Unlock()
		return graph, nil
	}
	t.Cleanup(func() { listDeps = prev })
	setGraph := func(dirs ...string) { mu.Lock(); graph = dirs; mu.Unlock() }

	setGraph(root)
	poll := NewWatch(context.Background(), root, ".", nil).Poller(ScanModTimes(root), time.Now())
	if poll.Changed() {
		t.Fatal("untouched tree changed")
	}
	touch("main.go", time.Now())
	if !poll.Changed() {
		t.Fatal("save did not change")
	}
	w := poll.w
	setGraph(root, filepath.Join(root, "gen"))
	w.Refresh()
	if poll.Changed() {
		t.Fatal("gen/ entering walk restarted app")
	}
	touch("gen/api.go", time.Now().Add(time.Second))
	if !poll.Changed() {
		t.Fatal("save in gen/ did not change")
	}
	setGraph(root)
	w.Refresh()
	if poll.Changed() {
		t.Fatal("gen/ leaving walk restarted app")
	}
}

func TestDevTagLinksTheContractAnalyzers(t *testing.T) {
	const analyzers = "github.com/DonaldMurillo/gofastr/framework/contracts/analyzers"
	links := func(args ...string) bool {
		t.Helper()
		out := must(exec.Command("go", append(append([]string{"list", "-buildvcs=false", "-deps"}, args...), "github.com/DonaldMurillo/gofastr/framework")...).Output())(t)
		return strings.Contains(string(out), analyzers+"\n")
	}
	t.Setenv("GOENV", "off")
	t.Setenv("GOFLAGS", "")
	if links() || !links(devTagsFlag()) {
		t.Errorf("contract analyzers tag mismatch for %s", devTagsFlag())
	}
}

var goflagsTags = map[string]string{
	"":                                       "-tags=gofastr_dev",
	"-mod=mod":                               "-tags=gofastr_dev",
	"-tags=":                                 "-tags=gofastr_dev",
	"-tags=fts5":                             "-tags=fts5,gofastr_dev",
	"-mod=mod --tags=fts5,json1":             "-tags=fts5,json1,gofastr_dev",
	"-tags=old -tags=new":                    "-tags=new,gofastr_dev",
	`'-tags=fts5' "-ldflags=-s -w"`:          "-tags=fts5,gofastr_dev",
	`"-ldflags=-X=main.v=1" -trimpath`:       "-tags=gofastr_dev",
	`-ldflags=-X=main.v=O'Reilly -tags=fts5`: "-tags=fts5,gofastr_dev",
	`-ldflags=-X=main.v=it's -tags=fts5 -gcflags=x's`: "-tags=fts5,gofastr_dev",
	`"-tags=fts5 json1"`:                              "-tags=fts5,json1,gofastr_dev",
	`"-tags='a' 'b'"`:                                 "-tags=a,b,gofastr_dev",
	`-tags='a'`:                                       "-tags=a,gofastr_dev",
	`-tags=a "-ldflags=-X main.v=x -tags=zz"`:         "-tags=a,gofastr_dev",
}

func TestDevBuildKeepsTheTagsInGoflags(t *testing.T) {
	t.Setenv("GOENV", "off")
	for goflags, want := range goflagsTags {
		t.Setenv("GOFLAGS", goflags)
		if got := devTagsFlag(); got != want {
			t.Errorf("GOFLAGS=%s: %s, want %s", goflags, got, want)
		}
	}
	root := t.TempDir()
	treetest.Write(t, root, map[string]string{
		"go.mod": "module example.com/tags\n\ngo 1.22\n", "main.go": "package main\n\nfunc main() { both() }\n",
		"both.go": "//go:build mine && gofastr_dev\n\npackage main\n\nfunc both() {}\n",
	})
	for _, goflags := range []string{"-tags=mine", `"-tags=other mine"`} {
		t.Setenv("GOFLAGS", goflags)
		build := BuildCommand(filepath.Join(t.TempDir(), "app"), ".")
		build.Dir = root
		if out, err := build.CombinedOutput(); err != nil {
			t.Errorf("GOFLAGS=%s lost tag: %v\n%s", goflags, err, out)
		}
	}
}

func TestDevBuildKeepsTheTagsGoEnvSaved(t *testing.T) {
	saved := filepath.Join(t.TempDir(), "env")
	noErr(t, os.WriteFile(saved, []byte("GOFLAGS=-tags=fts5\n"), 0o600))
	t.Setenv("GOENV", saved)
	t.Setenv("GOFLAGS", "")
	if got := devTagsFlag(); got != "-tags=fts5,gofastr_dev" {
		t.Errorf("%s, want -tags=fts5,gofastr_dev", got)
	}
}

func TestReadingGoflagsDownloadsNoToolchain(t *testing.T) {
	var asked atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		asked.Add(1)
		http.Error(w, "no such toolchain", http.StatusNotFound)
	}))
	defer proxy.Close()
	root := t.TempDir()
	treetest.Write(t, root, map[string]string{"go.mod": "module example.com/newer\n\ngo 1.22\n\ntoolchain go1.999.0\n"})
	t.Chdir(root)
	for k, v := range map[string]string{"GOENV": "off", "GOTOOLCHAIN": "auto", "GOPROXY": proxy.URL, "GOSUMDB": "off", "GOFLAGS": "-tags=fts5"} {
		t.Setenv(k, v)
	}
	if got := devTagsFlag(); got != "-tags=fts5,gofastr_dev" || asked.Load() != 0 {
		t.Errorf("got %s, proxy asked %d times", got, asked.Load())
	}
}

func TestWatchListsWhatTheDevTagAdds(t *testing.T) {
	t.Setenv("GOENV", "off")
	t.Setenv("GOFLAGS", "")
	root := must(filepath.EvalSymlinks(t.TempDir()))(t)
	treetest.Write(t, root, map[string]string{
		"go.mod": "module example.com/watched\n\ngo 1.22\n", "main.go": "package main\n\nfunc main() {}\n",
		"dev.go": "//go:build gofastr_dev\n\npackage main\n\nimport _ \"example.com/watched/devonly\"\n", "devonly/tools.go": "package devonly\n",
	})
	if dirs := must(listDeps(t.Context(), root, ".", os.Environ()))(t); !slices.Contains(dirs, filepath.Join(root, "devonly")) {
		t.Errorf("watch lists %v without devonly", dirs)
	}
}

const fakeGo = `#!/bin/sh
case $1 in
env) printf '%s\n' "$GOFLAGS" ;;
build)
	echo "$3" >> "$BUILDS"
	while [ "$1" != -o ]; do shift; done
	printf '#!/bin/sh\necho "$PORT" > "$BUILDS.port"\nexec sleep 60\n' > "$2"
	chmod +x "$2" ;;
esac
`

type devWatch struct {
	t           *testing.T
	root, build string
}

func startDevWatch(t *testing.T, goflags string, env ...string) devWatch {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("dev-watch.sh is a bash script for macOS and Linux")
	}
	script := must(os.ReadFile(filepath.Join("..", "..", "..", "..", "scripts", "dev-watch.sh")))(t)
	w := devWatch{t: t, root: t.TempDir(), build: filepath.Join(t.TempDir(), "builds")}
	name := "dev-watch-test-" + filepath.Base(filepath.Dir(w.root)) + filepath.Base(w.root)
	treetest.Write(t, w.root, map[string]string{"scripts/dev-watch.sh": string(script), "bin/go": fakeGo, name + "/main.go": "package main\n"})
	noErr(t, os.Chmod(filepath.Join(w.root, "bin", "go"), 0o755))
	t.Cleanup(func() { _ = os.Remove("/tmp/" + name + "-live"); _ = os.Remove("/tmp/" + name + "-live.log") })
	cmd := exec.Command("bash", filepath.Join(w.root, "scripts", "dev-watch.sh"))
	cmd.Env = append(append(os.Environ(), "PATH="+filepath.Join(w.root, "bin")+":"+os.Getenv("PATH"), "TARGET="+name, "GOFLAGS="+goflags, "BUILDS="+w.build), env...)
	noErr(t, cmd.Start())
	t.Cleanup(func() { _ = cmd.Process.Signal(syscall.SIGTERM); _ = cmd.Wait() })
	return w
}

func (w devWatch) builds(n int) []string { return w.lines(w.build, n) }

func (w devWatch) lines(file string, n int) []string {
	w.t.Helper()
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		log, _ := os.ReadFile(file)
		if lines := strings.Fields(string(log)); len(lines) >= n {
			return lines
		}
		if time.Now().After(deadline) {
			w.t.Fatalf("%s has fewer than %d lines: %s", filepath.Base(file), n, log)
		}
	}
}

func TestDevWatchScriptKeepsTheTagsInGoflags(t *testing.T) {
	for goflags, want := range goflagsTags {
		t.Run(goflags, func(t *testing.T) {
			t.Parallel()
			if got := "-tags=" + startDevWatch(t, goflags).builds(1)[0]; got != want {
				t.Errorf("GOFLAGS=%s: %s, want %s", goflags, got, want)
			}
		})
	}
}

func TestDevWatchScriptListensOnLocalhost(t *testing.T) {
	for port, want := range map[string]string{"8391": "localhost:8391", "0.0.0.0:8391": "0.0.0.0:8391"} {
		w := startDevWatch(t, "", "PORT="+port)
		if got := w.lines(w.build+".port", 1)[0]; got != want {
			t.Errorf("PORT=%s: got %s, want %s", port, got, want)
		}
	}
}

func TestDevWatchScriptRebuildsOnlyForAWatchedFile(t *testing.T) {
	w := startDevWatch(t, "")
	w.builds(1)
	noErr(t, os.WriteFile(filepath.Join(w.root, "unwatched"), make([]byte, 32<<20), 0o600))
	time.Sleep(2500 * time.Millisecond)
	if n := len(w.builds(1)); n != 1 {
		t.Fatalf("%d builds after unwatched write, want 1", n)
	}
	main := must(filepath.Glob(filepath.Join(w.root, "*", "main.go")))(t)
	saved := time.Now().Add(time.Minute)
	noErr(t, os.Chtimes(main[0], saved, saved))
	w.builds(2)
}

func makeDevSymlink(t *testing.T, target, path string) {
	t.Helper()
	if err := os.Symlink(target, path); err != nil {
		if symlinkPermissionDenied(runtime.GOOS, err) {
			t.Skipf("symlink creation is not permitted: %v", err)
		}
		t.Fatal(err)
	}
}

func symlinkPermissionDenied(goos string, err error) bool {
	return goos == "windows" && (errors.Is(err, os.ErrPermission) || errors.Is(err, syscall.Errno(1314)))
}

func TestSymlinkPermissionDenied(t *testing.T) {
	for _, tc := range []struct {
		name, goos string
		err        error
		want       bool
	}{
		{"windows privilege", "windows", &os.LinkError{Op: "symlink", Err: syscall.Errno(1314)}, true},
		{"windows permission", "windows", &os.LinkError{Op: "symlink", Err: os.ErrPermission}, true},
		{"windows permission wrapped", "windows", errors.Join(errors.New("fixture"), os.ErrPermission), true},
		{"windows missing path", "windows", &os.LinkError{Op: "symlink", Err: os.ErrNotExist}, false},
		{"windows unexpected failure", "windows", errors.New("unexpected failure"), false},
		{"windows successful creation", "windows", nil, false},
		{"unix permission", "linux", os.ErrPermission, false},
		{"mac permission", "darwin", os.ErrPermission, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := symlinkPermissionDenied(tc.goos, tc.err); got != tc.want {
				t.Errorf("got %v, want %v", got, tc.want)
			}
		})
	}
}

func TestWatchDetectsRootSymlinkRetarget(t *testing.T) {
	dir, stamp := t.TempDir(), time.Unix(1700000000, 0)
	first, second := filepath.Join(dir, "first"), filepath.Join(dir, "second")
	for _, root := range []string{first, second} {
		p := filepath.Join(root, "main.go")
		writeDevFile(t, p, "package main")
		noErr(t, os.Chtimes(p, stamp, stamp))
	}
	link := filepath.Join(dir, "project")
	makeDevSymlink(t, first, link)
	before := ScanModTimes(link)
	noErr(t, os.Remove(link))
	makeDevSymlink(t, second, link)
	after := ScanModTimes(link)
	if len(before) != 1 || len(after) != 1 || !Changed(before, after) || Changed(after, ScanModTimes(link)) {
		t.Fatalf("retarget mismatch: before=%v after=%v", before, after)
	}
}

func TestWatchFollowsRootSymlink(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "project")
	writeDevFile(t, filepath.Join(root, "main.go"), "package main")
	writeDevFile(t, filepath.Join(root, "dist", "output.go"), "package main")
	link := filepath.Join(dir, "link")
	makeDevSymlink(t, root, link)
	before := ScanModTimes(link)
	stamp := time.Now().Add(time.Hour)
	noErr(t, os.Chtimes(filepath.Join(root, "main.go"), stamp, stamp))
	if len(before) != 1 || !Changed(before, ScanModTimes(link)) {
		t.Fatalf("root symlink edit missed: before=%v", before)
	}
}

func TestWatchFollowsFileSymlink(t *testing.T) {
	dir := t.TempDir()
	root, target := filepath.Join(dir, "project"), filepath.Join(dir, "source.go")
	writeDevFile(t, target, "package main")
	noErr(t, os.MkdirAll(root, 0o700))
	makeDevSymlink(t, target, filepath.Join(root, "main.go"))
	before := ScanModTimes(root)
	stamp := time.Now().Add(time.Hour)
	noErr(t, os.Chtimes(target, stamp, stamp))
	if !Changed(before, ScanModTimes(root)) {
		t.Fatal("linked source edit missed")
	}
}

func TestWatchFollowsOnlySourceFiles(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "project")
	writeDevFile(t, filepath.Join(root, "main.go"), "package main")
	for name, target := range map[string]string{"missing.go": filepath.Join(dir, "missing"), "folder.go": dir} {
		makeDevSymlink(t, target, filepath.Join(root, name))
	}
	if got := ScanModTimes(root); len(got) != 1 {
		t.Fatalf("snapshot = %v; want regular source only", got)
	}
}
