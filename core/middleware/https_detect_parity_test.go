package middleware

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/clientip"
)

func TestSecurityHeadersAndCSRFAgreeOnHTTPS(t *testing.T) {
	cases := []struct {
		name       string
		tls        bool
		proto      string
		trusted    []string
		ctxProxies bool
		force      bool
		want       bool
	}{
		{"plain", false, "", nil, false, false, false},
		{"tls", true, "", nil, false, false, true},
		{"untrusted proto https", false, "https", nil, false, false, false},
		{"trusted proto https", false, "https", []string{"192.0.2.1"}, false, false, true},
		{"trusted proto HTTPS", false, "HTTPS", []string{"192.0.2.1"}, false, false, true},
		{"ctx trusted proto https", false, "https", nil, true, false, true},
		{"trusted proto homoglyph", false, "http\u017f", []string{"192.0.2.1"}, false, false, false},
		{"trusted proto http", false, "http", []string{"192.0.2.1"}, false, false, false},
		{"trusted proto list", false, "https, http", []string{"192.0.2.1"}, false, false, false},
		{"forced", false, "", nil, false, true, true},
	}
	ok := http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})
	ctxTrusted := clientip.ParseProxies([]string{"192.0.2.1"})
	for _, c := range cases {
		req := func() *http.Request {
			r := httptest.NewRequest(http.MethodGet, "/", nil)
			if c.tls {
				r.TLS = &tls.ConnectionState{}
			}
			if c.proto != "" {
				r.Header.Set("X-Forwarded-Proto", c.proto)
			}
			if c.ctxProxies {
				r = r.WithContext(clientip.WithTrusted(r.Context(), ctxTrusted))
			}
			return r
		}
		rec := httptest.NewRecorder()
		SecurityHeaders(SecurityHeadersConfig{Secure: c.force, TrustedProxies: c.trusted})(ok).ServeHTTP(rec, req())
		hsts := rec.Header().Get("Strict-Transport-Security") != ""
		rec = httptest.NewRecorder()
		CSRF(CSRFConfig{CookieSecure: c.force, TrustedProxies: c.trusted, SecretKey: []byte("0123456789abcdef0123456789abcdef")})(ok).ServeHTTP(rec, req())
		cookies := rec.Result().Cookies()
		if len(cookies) != 1 {
			t.Fatalf("%s: CSRF set %d cookies", c.name, len(cookies))
		}
		if hsts != c.want || cookies[0].Secure != c.want {
			t.Errorf("%s: HSTS %v, CSRF cookie Secure %v, want both %v", c.name, hsts, cookies[0].Secure, c.want)
		}
	}
}
