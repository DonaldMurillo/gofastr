package clientip

import (
	"crypto/tls"
	"net/http/httptest"
	"testing"
)

func TestSchemeTakesExactForwardedProtoFromTrustedPeer(t *testing.T) {
	trusted := ParseProxies([]string{"10.0.0.1"})
	for _, c := range []struct {
		peer, proto string
		tls         bool
		want        string
		ok          bool
	}{
		{"10.0.0.1:1", "", false, "http", true},
		{"10.0.0.1:1", "", true, "https", true},
		{"10.0.0.1:1", "https", false, "https", true},
		{"10.0.0.1:1", "http", true, "http", true},
		{"10.0.0.1:1", "HTTPS", false, "https", true},
		{"10.0.0.1:1", "http\u017f", false, "http", false},
		{"10.0.0.1:1", "https, http", true, "https", false},
		{"10.0.0.1:1", "javascript", false, "http", false},
		{"192.0.2.9:1", "https", false, "http", true},
		{"192.0.2.9:1", "bogus", true, "https", true},
	} {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = c.peer
		if c.proto != "" {
			r.Header.Set("X-Forwarded-Proto", c.proto)
		}
		if c.tls {
			r.TLS = &tls.ConnectionState{}
		}
		if got, ok := Scheme(r, trusted); got != c.want || ok != c.ok {
			t.Errorf("peer %s proto %q tls %v: Scheme = %q, %v; want %q, %v", c.peer, c.proto, c.tls, got, ok, c.want, c.ok)
		}
	}
}

func TestIsHTTPSRequiresTrustedPeer(t *testing.T) {
	trusted := ParseProxies([]string{"10.0.0.1"})
	for _, c := range []struct {
		peer, proto string
		tls         bool
		proxies     Proxies
		want        bool
	}{
		{"192.0.2.9:1", "", true, Proxies{}, true},
		{"192.0.2.9:1", "http", true, trusted, true},
		{"10.0.0.1:1", "https", false, trusted, true},
		{"10.0.0.1:1", "HTTPS", false, trusted, true},
		{"10.0.0.1:1", "http\u017f", false, trusted, false},
		{"10.0.0.1:1", "https, http", false, trusted, false},
		{"10.0.0.1:1", "http", false, trusted, false},
		{"192.0.2.9:1", "https", false, trusted, false},
		{"10.0.0.1:1", "https", false, Proxies{}, false},
	} {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = c.peer
		if c.proto != "" {
			r.Header.Set("X-Forwarded-Proto", c.proto)
		}
		if c.tls {
			r.TLS = &tls.ConnectionState{}
		}
		if got := IsHTTPS(r, c.proxies); got != c.want {
			t.Errorf("peer %s proto %q tls %v trusted=%v: IsHTTPS = %v, want %v", c.peer, c.proto, c.tls, !c.proxies.Empty(), got, c.want)
		}
	}
}
