package uihost

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/island"
	"github.com/DonaldMurillo/gofastr/internal/clientip"
)

// WithTrustedProxies reaches the island manager: behind a listed proxy,
// two anonymous visitors count as two clients for the stream cap; with
// no list they are the proxy's one address (2026-10-27 R26).
func TestTrustedProxiesReachTheStreamCap(t *testing.T) {
	req := func(xff string) *http.Request {
		r := httptest.NewRequest(http.MethodGet, "/__gofastr/sse?session=s", nil)
		r.RemoteAddr = "10.0.0.1:4711"
		r.Header.Set("X-Forwarded-For", xff)
		return r
	}
	anon := island.PresenceIdentity{}
	proxied := New(app.NewApp("p"), WithTrustedProxies("10.0.0.0/8")).Islands
	if proxied.ClientKey(req("198.51.100.1"), anon) == proxied.ClientKey(req("198.51.100.2"), anon) {
		t.Fatal("visitors behind a listed proxy share one stream budget")
	}
	plain := New(app.NewApp("p")).Islands
	if plain.ClientKey(req("198.51.100.1"), anon) != plain.ClientKey(req("198.51.100.2"), anon) {
		t.Fatal("X-Forwarded-For was read with no trusted proxy")
	}
}

// A WithTrustedProxies list that holds only blank entries lists nothing,
// so the host and its island manager read the App's list off the request,
// as the middleware does, instead of trusting no proxy at all.
func TestBlankTrustedProxiesFallBackToTheAppList(t *testing.T) {
	ds := New(app.NewApp("p"), WithTrustedProxies("", " "))
	r := httptest.NewRequest(http.MethodGet, "/__gofastr/sse?session=s", nil)
	r.RemoteAddr = "10.0.0.1:4711"
	r.Header.Set("X-Forwarded-Proto", "https")
	r = r.WithContext(clientip.WithTrusted(r.Context(), clientip.ParseProxies([]string{"10.0.0.0/8"})))
	if !ds.trustedFor(r).ContainsAddr(r.RemoteAddr) {
		t.Fatal("blank WithTrustedProxies entries hid the App's TrustedProxies from the host")
	}
	anon := island.PresenceIdentity{}
	a, b := r.Clone(r.Context()), r.Clone(r.Context())
	a.Header.Set("X-Forwarded-For", "198.51.100.1")
	b.Header.Set("X-Forwarded-For", "198.51.100.2")
	if ds.Islands.ClientKey(a, anon) == ds.Islands.ClientKey(b, anon) {
		t.Fatal("blank WithTrustedProxies entries hid the App's TrustedProxies from the island manager")
	}
}
