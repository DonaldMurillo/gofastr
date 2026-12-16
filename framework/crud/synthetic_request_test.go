package crud

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestSyntheticRequestMatchesHTTPTest: the in-process placeholder request
// carries every field httptest.NewRequest set on it, so a hook or decider
// reading one sees the same request as before, and it costs a handful of
// allocations instead of a request-line parse through a 4 KiB reader.
func TestSyntheticRequestMatchesHTTPTest(t *testing.T) {
	ctx := context.WithValue(context.Background(), scopedReaderKey{}, true)
	got := syntheticRequest(ctx, http.MethodGet, "/")
	want := httptest.NewRequest(http.MethodGet, "/", nil)
	checks := []struct {
		field     string
		got, want any
	}{
		{"Method", got.Method, want.Method},
		{"URL", got.URL.String(), want.URL.String()},
		{"RequestURI", got.RequestURI, want.RequestURI},
		{"Proto", got.Proto, want.Proto},
		{"ProtoMajor", got.ProtoMajor, want.ProtoMajor},
		{"ProtoMinor", got.ProtoMinor, want.ProtoMinor},
		{"Host", got.Host, want.Host},
		{"RemoteAddr", got.RemoteAddr, want.RemoteAddr},
		{"Body", got.Body, want.Body},
		{"ContentLength", got.ContentLength, want.ContentLength},
		{"Close", got.Close, want.Close},
		{"TLS", got.TLS == nil, want.TLS == nil},
		{"Header", len(got.Header), len(want.Header)},
		{"Header nil", got.Header == nil, want.Header == nil},
	}
	for _, c := range checks {
		if c.got != c.want {
			t.Errorf("%s = %v, httptest has %v", c.field, c.got, c.want)
		}
	}
	if !inProcess(got) || !inScopedReader(got.Context()) {
		t.Error("syntheticRequest dropped the in-process mark or the caller's context")
	}
	if n := testing.AllocsPerRun(100, func() { syntheticRequest(ctx, http.MethodGet, "/") }); n > 6 {
		t.Errorf("syntheticRequest allocates %v times, want at most 6", n)
	}
}
