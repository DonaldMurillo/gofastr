package main

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/clientip"
)

// The session cookie's Secure flag and the join link's scheme take
// X-Forwarded-Proto only from a proxy in AppConfig.TrustedProxies, the
// rule a reference app's authors copy.
func TestSecureRequestTrustsOnlyListedProxies(t *testing.T) {
	r := httptest.NewRequest("GET", "/support", nil) // RemoteAddr 192.0.2.1
	r.Header.Set("X-Forwarded-Proto", "https")
	s := &assistSession{joinToken: "tok"}
	if secureRequest(r) || !strings.HasPrefix(joinLink(r, s), "http://") {
		t.Fatalf("an unlisted peer's X-Forwarded-Proto counted: secure=%v link=%s", secureRequest(r), joinLink(r, s))
	}
	r = r.WithContext(clientip.WithTrusted(r.Context(), clientip.ParseProxies([]string{"192.0.2.0/24"})))
	if !secureRequest(r) || !strings.HasPrefix(joinLink(r, s), "https://") {
		t.Fatalf("a listed proxy's X-Forwarded-Proto did not count: secure=%v link=%s", secureRequest(r), joinLink(r, s))
	}
}
