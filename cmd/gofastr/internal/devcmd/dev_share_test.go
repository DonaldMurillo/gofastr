package devcmd

import (
	"context"
	"encoding/json"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/cli"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/framework/localrun"
)

func TestPreviewFlagsAndBinds(t *testing.T) {
	s, err := newDevShare(t.Context(), devShareOptions{}, "localhost:8080")
	if err != nil || s != nil {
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
				t.Fatalf("flags %v, got error %v", tc.args, err)
			}
		})
	}
}

func TestPreviewLANAddresses(t *testing.T) {
	for _, ip := range []string{"192.168.1.2", "fd00::2", "100.64.0.3"} {
		got := lanIPs(ip)
		if len(got) != 1 || got[0] != ip {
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
		addr := net.JoinHostPort(ip, "0")
		ln, err := net.Listen("tcp4", addr)
		if err != nil {
			continue
		}
		defer ln.Close()
		addr = ln.Addr().String()
		origin := (&url.URL{Scheme: "https", Host: addr}).String()
		got := urlsForLANRecord(context.Background(), addr, origin)
		if len(got) != 1 || got[0] != origin {
			t.Fatalf("got %v for %s", got, origin)
		}
		return
	}
	t.Skip("no available private IPv4 interface")
}

func TestPreviewDisablesHoldReload(t *testing.T) {
	t.Setenv("GOFASTR_DEV", "1")
	t.Setenv("GOFASTR_ENV", "")
	t.Setenv("GOFASTR_DEV_LIVERELOAD_EXPOSE", "1")
	t.Setenv("GOFASTR_DEV_LIVERELOAD", "1")
	hold, err := newDevHold("0.0.0.0:0", true)
	if err != nil {
		t.Fatal(err)
	}
	defer hold.release()
	if hold.liveReload {
		t.Fatal("a sharing hold kept live reload")
	}
}

func TestPreviewJSONReadiness(t *testing.T) {
	urls := []string{"https://example.trycloudflare.com"}
	expires := time.Now().UTC().Truncate(time.Second)
	share := &devShare{
		opts:    devShareOptions{mode: "cloudflare", json: true},
		gateway: &previewGateway{code: "test-pair", session: "test-session"},
	}
	stdout := clitest.CovT_capStdout(t, func() {
		stderr := clitest.CovT_capStderr(t, func() {
			end := cli.BeginJSON()
			defer end()
			share.report(urls, expires)
		})
		if !strings.Contains(stderr, urls[0]) {
			t.Error("human preview URL was not sent to stderr")
		}
	})
	var status struct {
		Status  string    `json:"status"`
		Mode    string    `json:"mode"`
		URLs    []string  `json:"urls"`
		Expires time.Time `json:"expires_at"`
	}
	if err := json.Unmarshal([]byte(stdout), &status); err != nil {
		t.Fatalf("stdout was not a single JSON readiness document: %v", err)
	}
	if status.Status != "ready" || status.Mode != "cloudflare" || !slices.Equal(status.URLs, urls) || !status.Expires.Equal(expires) {
		t.Fatalf("unexpected preview status %s", stdout)
	}
	if strings.Contains(stdout, share.gateway.code) || strings.Contains(stdout, share.gateway.session) {
		t.Fatal("preview credentials reached JSON output")
	}
}

func TestPreviewLANReportsRegistryErrors(t *testing.T) {
	path := filepath.Join(t.TempDir(), "not-a-registry-directory")
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(localrun.EnvDir, path)
	if _, err := lanURLs(t.Context(), "0.0.0.0:8080", os.Getpid()); err == nil ||
		!strings.Contains(err.Error(), "local run registry") {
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
		t.Fatal("a probe that pause cancelled announced readiness")
	}
	active, stop := context.WithCancel(s.ctx)
	defer stop()
	if !s.announceAppReady(active, []string{"http://current"}) || !s.appReady.Load() {
		t.Fatal("the current probe could not announce readiness")
	}
	if urls := <-s.firstReady; !slices.Equal(urls, []string{"http://current"}) {
		t.Fatalf("queued %v, want the current probe's URLs", urls)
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
	decoder := json.NewDecoder(strings.NewReader(stdout))
	var status map[string]any
	if err := decoder.Decode(&status); err != nil || status["status"] != "ready" {
		t.Fatalf("stdout does not start with the readiness document: %q", stdout)
	}
	if decoder.More() {
		t.Fatalf("a failure after readiness wrote a second document: %q", stdout)
	}
}

func TestPreviewReadinessErrorNamesTheSetupRestart(t *testing.T) {
	s := &devShare{addr: "127.0.0.1:8080", gateway: &previewGateway{}}
	if msg := s.appReadinessError().Error(); !strings.Contains(msg, "first-run setup") || !strings.Contains(msg, "restart") {
		t.Fatalf("readiness error leaves the setup restart implicit: %s", msg)
	}
}
