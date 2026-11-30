package middleware

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestSecurityHeadersAndCSRFAgreeOnHTTPS(t *testing.T) {
	cases := []struct {
		name  string
		tls   bool
		proto string
		force bool
		want  bool
	}{
		{"plain", false, "", false, false},
		{"tls", true, "", false, true},
		{"proto https", false, "https", false, true},
		{"proto HTTPS", false, "HTTPS", false, true},
		{"proto http", false, "http", false, false},
		{"proto list", false, "https, http", false, false},
		{"forced", false, "", true, true},
	}
	ok := http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})
	for _, c := range cases {
		req := func() *http.Request {
			r := httptest.NewRequest(http.MethodGet, "/", nil)
			if c.tls {
				r.TLS = &tls.ConnectionState{}
			}
			if c.proto != "" {
				r.Header.Set("X-Forwarded-Proto", c.proto)
			}
			return r
		}
		rec := httptest.NewRecorder()
		SecurityHeaders(SecurityHeadersConfig{Secure: c.force})(ok).ServeHTTP(rec, req())
		hsts := rec.Header().Get("Strict-Transport-Security") != ""
		rec = httptest.NewRecorder()
		CSRF(CSRFConfig{CookieSecure: c.force, SecretKey: []byte("0123456789abcdef0123456789abcdef")})(ok).ServeHTTP(rec, req())
		cookies := rec.Result().Cookies()
		if len(cookies) != 1 {
			t.Fatalf("%s: CSRF set %d cookies", c.name, len(cookies))
		}
		if hsts != c.want || cookies[0].Secure != c.want {
			t.Errorf("%s: HSTS %v, CSRF cookie Secure %v, want both %v", c.name, hsts, cookies[0].Secure, c.want)
		}
	}
}
