package clientip

import (
	"bytes"
	"crypto/tls"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Behind a TLS-terminating proxy nobody listed, HSTS, Secure cookies and
// https URLs all turn off without an error: the first X-Forwarded-Proto:
// https from an unlisted peer says which setting to fill in, once per
// process. A trusted peer, plain HTTP and direct TLS log nothing. Scheme and
// IsHTTPS each warn on their own, since a caller may use only one of them.
func TestIgnoredForwardedHTTPSIsLoggedOnce(t *testing.T) {
	t.Run("IsHTTPS", func(t *testing.T) {
		assertHintLoggedOnce(t, func(r *http.Request, p Proxies) { IsHTTPS(r, p) })
	})
	t.Run("Scheme", func(t *testing.T) {
		assertHintLoggedOnce(t, func(r *http.Request, p Proxies) { Scheme(r, p) })
	})
}

func assertHintLoggedOnce(t *testing.T, read func(*http.Request, Proxies)) {
	t.Helper()
	buf := captureHint(t)
	trusted := ParseProxies([]string{"10.0.0.1"})
	request := func(peer string, overTLS bool, protos ...string) {
		read(hintRequest(peer, overTLS, protos...), trusted)
	}
	request("10.0.0.1:1", false, "https")          // trusted peer
	request("192.0.2.9:1", false)                  // plain HTTP
	request("192.0.2.9:1", false, "http")          // plain HTTP, said so
	request("192.0.2.9:1", true, "https")          // direct TLS: nothing is lost
	request("192.0.2.9:1", false, "https, x")      // not one https value
	request("192.0.2.9:1", false, "https", "http") // lines that disagree
	if buf.Len() != 0 {
		t.Fatalf("logged for a trusted peer, plain HTTP, direct TLS or no single https: %s", buf.String())
	}
	request("192.0.2.9:1", false, "HTTPS")
	request("192.0.2.9:2", false, "https")
	request("198.51.100.4:1", false, "https")
	out := buf.String()
	if n := strings.Count(out, "X-Forwarded-Proto"); n != 1 {
		t.Fatalf("hint logged %d times, want once: %s", n, out)
	}
	for _, want := range []string{"if peer is your reverse proxy", "AppConfig.TrustedProxies", "uihost.WithTrustedProxies", "peer=192.0.2.9", "level=WARN"} {
		if !strings.Contains(out, want) {
			t.Errorf("hint lacks %q: %s", want, out)
		}
	}
}

// captureHint rearms the once-only hint and sends slog's default output to
// the returned buffer for the rest of the test.
func captureHint(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	ignoredHTTPSHint.logged.Store(false)
	t.Cleanup(func() { ignoredHTTPSHint.logged.Store(false) })
	return &buf
}

func hintRequest(peer string, overTLS bool, protos ...string) *http.Request {
	r := httptest.NewRequest("GET", "/", nil)
	r.RemoteAddr = peer
	for _, p := range protos {
		r.Header.Add("X-Forwarded-Proto", p)
	}
	if overTLS {
		r.TLS = &tls.ConnectionState{}
	}
	return r
}
