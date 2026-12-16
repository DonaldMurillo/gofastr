package clientip

import (
	"bytes"
	"crypto/tls"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"
)

// Behind a TLS-terminating proxy nobody listed, HSTS, Secure cookies and
// https URLs all turn off without an error: the first X-Forwarded-Proto:
// https from an unlisted peer says which setting to fill in, once per
// process. A trusted peer, plain HTTP and direct TLS log nothing.
func TestIgnoredForwardedHTTPSIsLoggedOnce(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	ignoredHTTPSHint.logged.Store(false)
	t.Cleanup(func() { ignoredHTTPSHint.logged.Store(false) })

	trusted := ParseProxies([]string{"10.0.0.1"})
	request := func(peer, proto string, overTLS bool) {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = peer
		if proto != "" {
			r.Header.Set("X-Forwarded-Proto", proto)
		}
		if overTLS {
			r.TLS = &tls.ConnectionState{}
		}
		IsHTTPS(r, trusted)
		Scheme(r, trusted)
	}
	request("10.0.0.1:1", "https", false)     // trusted peer
	request("192.0.2.9:1", "", false)         // plain HTTP
	request("192.0.2.9:1", "http", false)     // plain HTTP, said so
	request("192.0.2.9:1", "https", true)     // direct TLS: nothing is lost
	request("192.0.2.9:1", "https, x", false) // not one https value
	if buf.Len() != 0 {
		t.Fatalf("logged for a trusted peer, plain HTTP or direct TLS: %s", buf.String())
	}
	request("192.0.2.9:1", "HTTPS", false)
	request("192.0.2.9:2", "https", false)
	request("198.51.100.4:1", "https", false)
	out := buf.String()
	if n := strings.Count(out, "X-Forwarded-Proto"); n != 1 {
		t.Fatalf("hint logged %d times, want once: %s", n, out)
	}
	for _, want := range []string{"AppConfig.TrustedProxies", "uihost.WithTrustedProxies", "peer=192.0.2.9", "level=WARN"} {
		if !strings.Contains(out, want) {
			t.Errorf("hint lacks %q: %s", want, out)
		}
	}
}
