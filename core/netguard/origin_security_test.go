package netguard

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// Property: OriginAllowed admits only a single Origin header line that is a
// valid http/https origin matching r.Host (or an exact allow-list entry);
// multi-line Origin headers and non-HTTP-origin URLs carrying r.Host are
// refused.
func TestOriginRefusesMultiAndNonHTTP(t *testing.T) {
	cases := []struct {
		name    string
		origins []string
		want    bool
	}{
		{"same-origin https", []string{"https://app.example"}, true},
		{"empty first line then cross-origin", []string{"", "https://evil.example"}, false},
		{"same-origin then cross-origin", []string{"https://app.example", "https://evil.example"}, false},
		{"scheme-relative carrying host", []string{"//app.example"}, false},
		{"javascript scheme carrying host", []string{"javascript://app.example"}, false},
		{"userinfo carrying host", []string{"https://evil@app.example"}, false},
		{"path on origin", []string{"https://app.example/evil"}, false},
		{"explicit empty origin header", []string{""}, false},
		{"trailing hash on origin", []string{"https://app.example#"}, false},
		{"trailing query on origin", []string{"https://app.example?"}, false},
	}
	for _, tc := range cases {
		r := httptest.NewRequest(http.MethodPost, "http://app.example/rpc", nil)
		r.Header["Origin"] = tc.origins
		if got := OriginAllowed(r, nil); got != tc.want {
			t.Errorf("OriginAllowed(%s=%q) = %v, want %v", tc.name, tc.origins, got, tc.want)
		}
	}
	absent := httptest.NewRequest(http.MethodPost, "http://app.example/rpc", nil)
	if !OriginAllowed(absent, nil) {
		t.Errorf("OriginAllowed(absent header) = false, want true")
	}
}
