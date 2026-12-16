package main

import (
	"net/http"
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

// ASSIST_TRUSTED_PROXIES reaches AppConfig.TrustedProxies, so the shipped
// binary behind the TLS proxy its README describes issues a Secure cookie.
func TestTrustedProxiesEnvReachesTheApp(t *testing.T) {
	for _, tc := range []struct {
		env  string
		want bool
	}{
		{"10.9.0.0/16, 192.0.2.1", true},
		{"", false},
	} {
		t.Setenv("ASSIST_TRUSTED_PROXIES", tc.env)
		app := buildApp()
		t.Cleanup(assist.stopJanitor)
		var secure bool
		app.Router().HandleFunc(http.MethodGet, "/__probe", func(w http.ResponseWriter, r *http.Request) { secure = secureRequest(r) })
		r := httptest.NewRequest(http.MethodGet, "/__probe", nil) // RemoteAddr 192.0.2.1
		r.Header.Set("X-Forwarded-Proto", "https")
		app.Router().ServeHTTP(httptest.NewRecorder(), r)
		if secure != tc.want {
			t.Fatalf("ASSIST_TRUSTED_PROXIES=%q: listed proxy's X-Forwarded-Proto counted = %v, want %v", tc.env, secure, tc.want)
		}
	}
}
