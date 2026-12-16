package gate_test

import (
	"net/http"
	"testing"
)

// TestMultiOriginRefusedAcrossTransports pins that CheckHostOrigin inspects
// every Origin header value: an empty or allowed Origin paired with a foreign
// Origin, or an explicit empty Origin, is refused 403 on every transport.
func TestMultiOriginRefusedAcrossTransports(t *testing.T) {
	f := newFixture(t)
	tok, _ := f.token(t)

	for _, tc := range []struct {
		name    string
		origins []string
		want    int
	}{
		{"single allowed origin", []string{goodOrigin}, 0},
		{"empty then foreign origin", []string{"", "https://evil.example"}, http.StatusForbidden},
		{"allowed then foreign origin", []string{goodOrigin, "https://evil.example"}, http.StatusForbidden},
		{"explicit empty origin", []string{""}, http.StatusForbidden},
	} {
		for _, tr := range f.byName {
			r := tr.gated()
			r.Host = goodHost
			r.Header.Set("X-Harness-Token", tok)
			r.Header["Origin"] = append([]string(nil), tc.origins...)
			want := tc.want
			if want == 0 {
				want = tr.admitted
			}
			code, _, _ := tr.do(t, r)
			if code != want {
				t.Errorf("%s via %s: status %d, want %d", tc.name, tr.name, code, want)
			}
		}
	}
}
