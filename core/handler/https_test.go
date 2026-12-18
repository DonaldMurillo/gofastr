package handler

import (
	"crypto/tls"
	"net/http/httptest"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/clientip"
)

// IsHTTPS honours X-Forwarded-Proto only from a peer in the trusted list on
// the request context, for code (such as an unmountable battery) that cannot
// import internal/clientip.
func TestIsHTTPSReadsTrustedProxiesFromContext(t *testing.T) {
	for _, tc := range []struct {
		name    string
		tls     bool
		proto   string
		trusted []string
		want    bool
	}{
		{"plain", false, "", nil, false},
		{"direct TLS", true, "", nil, true},
		{"untrusted peer", false, "https", nil, false},
		{"unlisted peer", false, "https", []string{"10.0.0.1"}, false},
		{"listed peer", false, "https", []string{"192.0.2.0/24"}, true},
		{"listed peer says http", false, "http", []string{"192.0.2.0/24"}, false},
	} {
		r := httptest.NewRequest("GET", "/", nil) // RemoteAddr 192.0.2.1
		r = r.WithContext(clientip.WithTrusted(r.Context(), clientip.ParseProxies(tc.trusted)))
		if tc.tls {
			r.TLS = &tls.ConnectionState{}
		}
		if tc.proto != "" {
			r.Header.Set("X-Forwarded-Proto", tc.proto)
		}
		if got := IsHTTPS(r); got != tc.want {
			t.Errorf("%s: IsHTTPS = %v, want %v", tc.name, got, tc.want)
		}
	}
}
