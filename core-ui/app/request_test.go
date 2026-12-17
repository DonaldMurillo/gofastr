package app

import (
	"context"
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/internal/clientip"
)

func TestRequestFromContextReturnsNilWhenUnset(t *testing.T) {
	if r := RequestFromContext(context.Background()); r != nil {
		t.Errorf("expected nil request, got %v", r)
	}
}

func TestWithRequestStoresAndRetrieves(t *testing.T) {
	req := httptest.NewRequest("GET", "/x?sort=email&dir=desc", nil)
	ctx := WithRequest(context.Background(), req)

	got := RequestFromContext(ctx)
	if got == nil {
		t.Fatal("expected request, got nil")
	}
	if got.URL.Path != "/x" {
		t.Errorf("path = %q, want /x", got.URL.Path)
	}
	if got := render.RequestPath(ctx); got != "/x" {
		t.Errorf("render.RequestPath(ctx) = %q, want /x", got)
	}
	// The query rides along, so a navigation component resolving its
	// current link from the context tells /x?sort=email from /x.
	if got := render.RequestURI(ctx); got != "/x?sort=email&dir=desc" {
		t.Errorf("render.RequestURI(ctx) = %q, want /x?sort=email&dir=desc", got)
	}
}

// The render context keeps the path as the browser sent it: decoded,
// /orders%3Fstatus=open read as /orders?status=open and a menu marked
// the query tab the browser's URL never names.
func TestWithRequestKeepsEscapedPath(t *testing.T) {
	for _, tc := range []struct{ target, path, uri string }{
		{"/orders%3Fstatus=open", "/orders?status=open", "/orders%3Fstatus=open"},
		{"/docs/a%2Fb?x=1", "/docs/a/b", "/docs/a%2Fb?x=1"},
		{"/caf%C3%A9", "/café", "/caf%C3%A9"},
	} {
		ctx := WithRequest(context.Background(), httptest.NewRequest("GET", tc.target, nil))
		if got := render.RequestPath(ctx); got != tc.path {
			t.Errorf("%s: render.RequestPath = %q, want %q", tc.target, got, tc.path)
		}
		if got := render.RequestURI(ctx); got != tc.uri {
			t.Errorf("%s: render.RequestURI = %q, want %q", tc.target, got, tc.uri)
		}
	}
}

// The render context carries the request's origin, so a menu can tell
// a link that spells out this site's own origin from another site's.
func TestWithRequestCarriesOrigin(t *testing.T) {
	plain := httptest.NewRequest("GET", "/x", nil)
	secure := httptest.NewRequest("GET", "/x", nil)
	secure.TLS = &tls.ConnectionState{}
	absolute := httptest.NewRequest("GET", "HTTPS://Example.com:8443/x", nil)
	hostless := httptest.NewRequest("GET", "/x", nil)
	hostless.Host = ""
	for _, tc := range []struct {
		name string
		r    *http.Request
		want string
	}{
		{"plain", plain, "http://example.com"},
		{"tls", secure, "https://example.com"},
		{"absolute target", absolute, "https://Example.com:8443"},
		{"no host", hostless, ""},
	} {
		if got := render.RequestOrigin(WithRequest(context.Background(), tc.r)); got != tc.want {
			t.Errorf("%s: render.RequestOrigin = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// Behind a trusted proxy that ends TLS, the browser's origin is https:
// the proxy says so in X-Forwarded-Proto. The same header from a peer
// that is not a trusted proxy is ignored, and an absolute request
// target's own scheme wins. Before the fix the origin read only r.TLS,
// so the server rendered http:// where the page's URL said https://.
func TestOriginSchemeTrustsOnlyProxies(t *testing.T) {
	proxied := func(target, peer string) *http.Request {
		r := httptest.NewRequest("GET", target, nil)
		r.RemoteAddr = peer + ":4000"
		r.Header.Set("X-Forwarded-Proto", "https")
		return r.WithContext(clientip.WithTrusted(r.Context(), clientip.ParseProxies([]string{"10.0.0.1"})))
	}
	untrusted := httptest.NewRequest("GET", "/x", nil)
	untrusted.Header.Set("X-Forwarded-Proto", "https")
	for _, tc := range []struct {
		name string
		r    *http.Request
		want string
	}{
		{"trusted proxy", proxied("/x", "10.0.0.1"), "https://example.com"},
		{"peer not in the trusted list", proxied("/x", "10.0.0.2"), "http://example.com"},
		{"no trusted proxies", untrusted, "http://example.com"},
		{"absolute target", proxied("http://example.com/x", "10.0.0.1"), "http://example.com"},
	} {
		if got := render.RequestOrigin(WithRequest(context.Background(), tc.r)); got != tc.want {
			t.Errorf("%s: render.RequestOrigin = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// Callers that attach trusted proxies to the parent ctx passed into WithRequest
// (rather than mutating r.Context()) get the same trusted-proxy scheme
// resolution, and a non-empty list on ctx takes precedence over r.Context().
func TestOriginSchemeReadsTrustedProxiesFromCtx(t *testing.T) {
	req := httptest.NewRequest("GET", "/x", nil)
	req.RemoteAddr = "10.0.0.1:4000"
	req.Header.Set("X-Forwarded-Proto", "https")

	trustedCtx := clientip.WithTrusted(context.Background(), clientip.ParseProxies([]string{"10.0.0.1"}))
	if got := render.RequestOrigin(WithRequest(trustedCtx, req)); got != "https://example.com" {
		t.Errorf("ctx trusted proxy: render.RequestOrigin = %q, want https://example.com", got)
	}

	otherCtx := clientip.WithTrusted(context.Background(), clientip.ParseProxies([]string{"192.168.0.1"}))
	reqWithApp := req.WithContext(clientip.WithTrusted(req.Context(), clientip.ParseProxies([]string{"10.0.0.1"})))
	if got := render.RequestOrigin(WithRequest(otherCtx, reqWithApp)); got != "http://example.com" {
		t.Errorf("ctx proxy list override: render.RequestOrigin = %q, want http://example.com", got)
	}
}

func TestQueryFromContextReadsValues(t *testing.T) {
	req := httptest.NewRequest("GET", "/x?sort=email&dir=desc&p=3", nil)
	ctx := WithRequest(context.Background(), req)

	q := QueryFromContext(ctx)
	if got := q.Get("sort"); got != "email" {
		t.Errorf("sort = %q, want email", got)
	}
	if got := q.Get("dir"); got != "desc" {
		t.Errorf("dir = %q, want desc", got)
	}
	if got := q.Get("p"); got != "3" {
		t.Errorf("p = %q, want 3", got)
	}
}

func TestQueryFromContextEmptyWhenNoRequest(t *testing.T) {
	q := QueryFromContext(context.Background())
	if len(q) != 0 {
		t.Errorf("expected empty Values, got %v", q)
	}
}

func TestWithRequestNilIsNoop(t *testing.T) {
	ctx := WithRequest(context.Background(), nil)
	if r := RequestFromContext(ctx); r != nil {
		t.Errorf("expected nil from nil request, got %v", r)
	}
}

// Sanity: standard library's *http.Request roundtrips through context
// with all fields intact, including custom headers a screen might
// want to inspect.
func TestWithRequestPreservesHeaders(t *testing.T) {
	req := httptest.NewRequest("GET", "/x", nil)
	req.Header.Set("X-Something", "value")
	ctx := WithRequest(context.Background(), req)

	got := RequestFromContext(ctx)
	if got.Header.Get("X-Something") != "value" {
		t.Errorf("header lost; got %q", got.Header.Get("X-Something"))
	}
	if got.Method != http.MethodGet {
		t.Errorf("method = %q", got.Method)
	}
}
