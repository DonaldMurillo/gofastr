package devcmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/framework/dev"
	"github.com/DonaldMurillo/gofastr/framework/localca"
)

func previewPairAttempt(g *previewGateway, target, body string) *httptest.ResponseRecorder {
	r := previewRequest(http.MethodPost, target)
	r.Body = io.NopCloser(strings.NewReader(body))
	r.Header.Set("Origin", "https://"+testPreviewHost)
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return previewResponse(g, r)
}

func appSays(body string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = fmt.Fprint(w, body) })
}

func TestPreviewPairingCodeMustMatchExactly(t *testing.T) {
	g := testPreview(t, "", appSays("app"))
	for _, tc := range []struct{ name, target, body string }{
		{"missing code", previewPairPath, ""},
		{"empty code", previewPairPath, "code="},
		{"same length, one byte off", previewPairPath, "code=test-paiR"},
		{"prefix of the code", previewPairPath, "code=test-pai"},
		{"code with a suffix", previewPairPath, "code=test-pair2"},
		{"code with a leading space", previewPairPath, "code=+test-pair"},
		{"code only in the query", previewPairPath + "?code=test-pair", ""},
		{"wrong code first", previewPairPath, "code=wrong&code=test-pair"},
		{"oversized form", previewPairPath, "pad=" + strings.Repeat("x", 1100) + "&code=test-pair"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := previewPairAttempt(g, tc.target, tc.body)
			if w.Code != http.StatusUnauthorized || len(w.Result().Cookies()) != 0 {
				t.Fatalf("rejected pairing attempt: status %d, cookies %v", w.Code, w.Result().Cookies())
			}
		})
	}
	r := previewRequest(http.MethodGet, "/")
	r.AddCookie(pairPreview(t, g))
	if w := previewResponse(g, r); w.Code != http.StatusOK || w.Body.String() != "app" {
		t.Fatalf("the correct code did not open the preview: %d %s", w.Code, w.Body.String())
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
		t.Errorf("pairing over plain HTTP: %d, cookies %v", w.Code, w.Result().Cookies())
	}
	r := previewRequest(http.MethodGet, "/")
	r.AddCookie(c)
	if w := previewResponse(g, r); w.Code != http.StatusOK {
		t.Fatalf("one https value refused: %d", w.Code)
	}
}

func TestPreviewForwardsOnlyTheWrappedOrigin(t *testing.T) {
	g := testPreview(t, "", http.NotFoundHandler())
	c := pairPreview(t, g)
	hold, err := newDevHold("127.0.0.1:0", true)
	if err != nil {
		t.Fatal(err)
	}
	defer hold.release()
	foreign := httptest.NewServer(appSays("foreign process"))
	defer foreign.Close()
	for _, tc := range []struct{ name, addr string }{
		{"dev hold page", hold.addr},
		{"foreign process", strings.TrimPrefix(foreign.URL, "http://")},
	} {
		g.target.Host = tc.addr
		r := previewRequest(http.MethodGet, "/")
		r.AddCookie(c)
		w := previewResponse(g, r)
		if w.Code != http.StatusServiceUnavailable || !strings.HasPrefix(w.Body.String(), "Preview app unavailable") {
			t.Errorf("%s was forwarded: %d %q", tc.name, w.Code, w.Body.String())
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

// setChildGOFASTREnv resolves env as exec.Cmd does, which keeps the last
// value of a duplicate, and sets each GOFASTR_ entry for this test.
func setChildGOFASTREnv(t *testing.T, env []string) {
	t.Helper()
	for _, kv := range (&exec.Cmd{Env: env}).Environ() {
		if k, v, _ := strings.Cut(kv, "="); strings.HasPrefix(k, "GOFASTR_") {
			t.Setenv(k, v)
		}
	}
}

func TestPreviewChildEnvDisablesDevSurfaces(t *testing.T) {
	parent := []string{"GOFASTR_ENV=", "GOFASTR_DEV_MCP=1", "GOFASTR_DEV_MCP_EXPOSE=1",
		"GOFASTR_DEV_LIVERELOAD=1", "GOFASTR_DEV_LIVERELOAD_EXPOSE=1", "GOFASTR_DEV_LAYOUT=1"}
	for _, tc := range []struct {
		name  string
		share *devShare
	}{
		{"ordinary dev", nil},
		{"lan", &devShare{opts: devShareOptions{mode: "lan"}}},
		{"cloudflare", &devShare{opts: devShareOptions{mode: "cloudflare"}, gateway: &previewGateway{originKey: "test-origin"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setChildGOFASTREnv(t, tc.share.childEnv(BuildDevChildEnv(parent, "0.0.0.0:8080")))
			if !dev.Enabled() {
				t.Fatal("child is not in dev mode")
			}
			for _, surface := range []struct {
				name string
				on   bool
			}{{"dev MCP", dev.DevMCPEnabled()}, {"live reload", dev.LiveReloadEnabled()}, {"layout overlay", dev.LayoutLayerEnabled()}} {
				if surface.on != (tc.share == nil) {
					t.Errorf("%s on = %v", surface.name, surface.on)
				}
			}
		})
	}
}

var errStopTunnel = errors.New("stop after recording")

// leakyCloudflaredHome gives this test a HOME whose ~/.cloudflared/config.yml
// names a tunnel, and TUNNEL_ variables that would name one too.
func leakyCloudflaredHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".cloudflared"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".cloudflared", "config.yml"), []byte("tunnel: leak-named\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, kv := range []string{"HOME=" + home, "USERPROFILE=" + home, "XDG_CONFIG_HOME=" + home,
		"TUNNEL_TOKEN=leak-token", "TUNNEL_ORIGIN_CERT=" + filepath.Join(home, "cert.pem"), "TUNNEL_HOSTNAME=leak.example.com"} {
		k, v, _ := strings.Cut(kv, "=")
		t.Setenv(k, v)
	}
	return home
}

// recordedTunnelArgs reads the argv the fake cloudflared recorded and the
// contents of the file its --config names.
func recordedTunnelArgs(record string) (args []string, config []byte) {
	raw, err := os.ReadFile(filepath.Join(record, "args"))
	args = strings.Split(strings.TrimSpace(string(raw)), "\n")
	if i := slices.Index(args, "--config"); err == nil && i >= 0 && i+1 < len(args) {
		config, _ = os.ReadFile(args[i+1])
	}
	return args, config
}

// assertScrubbedCloudflaredEnv checks an environment the fake cloudflared
// recorded holds PATH and nothing from the leaky HOME or TUNNEL_ variables.
func assertScrubbedCloudflaredEnv(t *testing.T, file, path, home string) {
	t.Helper()
	env, err := os.ReadFile(file)
	if err != nil || !strings.Contains(string(env), path) {
		t.Fatalf("%s not recorded with PATH: %v", filepath.Base(file), err)
	}
	for _, leak := range []string{"TUNNEL_", "leak-", home} {
		if strings.Contains(string(env), leak) {
			t.Errorf("cloudflared %s holds %q", filepath.Base(file), leak)
		}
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
	home := leakyCloudflaredHome(t)
	if _, err := findCloudflared(t.Context()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	s := &devShare{ctx: ctx, cloudflared: bin}
	s.gateway = newPreviewGateway("127.0.0.1:1", "", &atomic.Bool{}, "test-origin", "test-pair", "test-session")
	var args []string
	var config []byte
	err := s.runQuickTunnel(func(context.Context, string, string, <-chan struct{}) error {
		args, config = recordedTunnelArgs(record)
		return errStopTunnel
	})
	if !errors.Is(err, errStopTunnel) {
		t.Fatalf("tunnel run: %v", err)
	}
	if len(args) == 0 || args[0] != "tunnel" || string(config) != "{}\n" {
		t.Errorf("cloudflared was not given an empty --config: args %q, config %q", args, config)
	}
	for _, name := range []string{"version-env", "env"} {
		assertScrubbedCloudflaredEnv(t, filepath.Join(record, name), filepath.Dir(bin), home)
	}
}

func TestPreviewLANAddressesAreLocalCAAddresses(t *testing.T) {
	for _, tc := range []struct {
		ip  string
		lan bool
	}{
		{"192.168.1.2", true}, {"10.1.2.3", true}, {"172.16.0.1", true}, {"100.64.0.3", true},
		{"fd00::2", true}, {"::ffff:192.168.1.2", true},
		{"127.0.0.1", false}, {"::1", false}, {"169.254.6.1", false}, {"fe80::1", false},
		{"8.8.8.8", false}, {"192.0.2.1", false}, {"2001:db8::1", false}, {"0.0.0.0", false},
	} {
		if got := usableLANIP(net.ParseIP(tc.ip)); got != tc.lan {
			t.Errorf("usableLANIP(%s) = %v, want %v", tc.ip, got, tc.lan)
		}
		if tc.lan && localca.CheckHost(tc.ip) != nil {
			t.Errorf("LAN address %s is one the local CA cannot certify", tc.ip)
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
		t.Errorf("wildcard bind listed %v, localca.InterfaceAddrs has %v", got, want)
	}
}

func TestPreviewLANAddressesFilterByBind(t *testing.T) {
	addrs := []netip.Addr{netip.MustParseAddr("192.168.1.2"), netip.MustParseAddr("fd00::2"), netip.MustParseAddr("10.0.0.5")}
	for _, tc := range []struct {
		bind string
		want []string
	}{
		{"0.0.0.0", []string{"192.168.1.2", "10.0.0.5"}},
		{"::", []string{"192.168.1.2", "fd00::2", "10.0.0.5"}},
		{"", []string{"192.168.1.2", "fd00::2", "10.0.0.5"}},
		{"10.9.8.7", []string{"10.9.8.7"}},
		{"fd00::9", []string{"fd00::9"}},
	} {
		if got := lanIPsFrom(tc.bind, addrs); !slices.Equal(got, tc.want) {
			t.Errorf("bind %q listed %v, want %v", tc.bind, got, tc.want)
		}
	}
}
