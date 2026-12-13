package clientip

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// X-Forwarded-Proto is one value. A header that arrives as several lines is
// a list, and a list is not "exactly https": Scheme and IsHTTPS read only
// its first line, so behind a proxy that appends its own line instead of
// replacing the client's, the client chose the verdict for its own request
// (a plaintext request read as TLS; a TLS request read as plaintext).
func TestForwardedProtoListIsNotHTTPS(t *testing.T) {
	trusted := ParseProxies([]string{"10.0.0.1"})
	request := func(lines ...string) *http.Request {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = "10.0.0.1:1"
		for _, l := range lines {
			r.Header.Add("X-Forwarded-Proto", l)
		}
		return r
	}
	for _, lines := range [][]string{
		{"https", "http"}, // the client's line first, the proxy's appended
		{"http", "https"}, // the reverse: a downgrade claimed on a TLS request
		{"https", "https", "http"},
		{"https", "https, http"},
	} {
		r := request(lines...)
		if IsHTTPS(r, trusted) {
			t.Fatalf("SECURITY: [xff-proto-list] IsHTTPS accepted X-Forwarded-Proto lines %q from a trusted peer", lines)
		}
		if scheme, ok := Scheme(r, trusted); ok || scheme != "http" {
			t.Fatalf("SECURITY: [xff-proto-list] Scheme accepted X-Forwarded-Proto lines %q as %q, %v; want \"http\", false", lines, scheme, ok)
		}
	}
	// Lines that repeat one value stay that value, whatever their count.
	for _, h := range []struct {
		lines []string
		want  string
	}{{[]string{"https"}, "https"}, {[]string{"https", "https"}, "https"}, {[]string{"http", "http"}, "http"}} {
		r := request(h.lines...)
		if scheme, ok := Scheme(r, trusted); !ok || scheme != h.want {
			t.Errorf("lines %q: Scheme = %q, %v; want %q, true", h.lines, scheme, ok, h.want)
		}
		if got := IsHTTPS(r, trusted); got != (h.want == "https") {
			t.Errorf("lines %q: IsHTTPS = %v", h.lines, got)
		}
	}
	// IsHTTPS folds case, as it does for a single line.
	if !IsHTTPS(request("https", "HTTPS"), trusted) {
		t.Error("lines https and HTTPS agree under ASCII case folding: IsHTTPS refused them")
	}
}
