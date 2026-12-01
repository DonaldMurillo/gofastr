package stream

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/netguard"
)

func TestDefaultOriginCheckIsNetguards(t *testing.T) {
	for _, tc := range []struct {
		origin, host string
		want         bool
	}{
		{"", "app.example", true},
		{"https://app.example", "app.example", true},
		{"https://APP.example", "app.example", true},
		{"http://app.example:8080", "app.example:8080", true},
		{"https://evil.example", "app.example", false},
		{"https://app.example:9", "app.example", false},
		{"null", "app.example", false},
		{"null", "", false},
		{"%zz", "", false},
		{"app.example", "app.example", false},
	} {
		r := httptest.NewRequest(http.MethodGet, "/ws", nil)
		r.Host = tc.host
		if tc.origin != "" {
			r.Header.Set("Origin", tc.origin)
		}
		got, shared := checkOrigin(r, nil), netguard.OriginAllowed(r, nil)
		if got != shared || got != tc.want {
			t.Errorf("Origin %q Host %q: websocket %v, netguard %v, want %v", tc.origin, tc.host, got, shared, tc.want)
		}
	}
	r := httptest.NewRequest(http.MethodGet, "/ws", nil)
	r.Header.Set("Origin", "https://evil.example")
	if !checkOrigin(r, func(*http.Request) bool { return true }) {
		t.Error("a CheckOrigin did not replace the default check")
	}
}
