package handler

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestIsCrossSiteRequest(t *testing.T) {
	cases := []struct {
		name   string
		sfs    string
		origin string
		want   bool
	}{
		{"same-origin fetch metadata", "same-origin", "https://evil.example", false},
		{"none is a navigation", "none", "", false},
		{"cross-site refused", "cross-site", "https://app.example", true},
		{"same-site sibling subdomain falls through to Origin", "same-site", "https://evil.app.example", true},
		{"same-site sibling port falls through to Origin", "same-site", "http://localhost:3000", true},
		{"same-site with matching Origin", "same-site", "https://app.example", false},
		// SECURITY (2026-10-27 P37): a sibling page under
		// Referrer-Policy: no-referrer sends Origin: null; a same-origin
		// form says same-origin, so same-site + null is another origin.
		{"same-site with null Origin", "same-site", "null", true},
		{"same-site with no Origin", "same-site", "", true},
		{"same-site with unparseable Origin", "same-site", "://", true},
		{"unknown value falls through", "weird", "https://evil.example", true},
		{"no metadata, foreign Origin", "", "https://evil.example", true},
		{"no metadata, matching Origin case-folded", "", "https://APP.example", false},
		{"no metadata, null Origin", "", "null", false},
		{"no metadata, no Origin (curl)", "", "", false},
		{"no metadata, unparseable Origin", "", "://", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest("POST", "/", nil)
			r.Host = "app.example"
			if tc.sfs != "" {
				r.Header.Set("Sec-Fetch-Site", tc.sfs)
			}
			if tc.origin != "" {
				r.Header.Set("Origin", tc.origin)
			}
			if got := IsCrossSiteRequest(r); got != tc.want {
				t.Fatalf("IsCrossSiteRequest = %v, want %v", got, tc.want)
			}
		})
	}
}

// A browser sends one lowercase Sec-Fetch-Site. A request with several
// lines, a comma list or another case is read strictly: the strictest value
// decides, and IsCrossOriginFetchMetadata holds same-site to be another
// origin with no Origin comparison at all.
func TestIsCrossSiteRequestReadsEveryFetchSiteLine(t *testing.T) {
	req := func(lines ...string) *http.Request {
		r := httptest.NewRequest("POST", "/", nil)
		r.Host = "app.example"
		for _, line := range lines {
			r.Header.Add("Sec-Fetch-Site", line)
		}
		return r
	}
	for _, tc := range []struct {
		name   string
		lines  []string
		origin string
		want   bool
	}{
		{"same-origin on one line, cross-site on the next", []string{"same-origin", "Cross-Site"}, "https://app.example", true},
		{"cross-site in a comma list", []string{"same-origin, cross-site"}, "https://app.example", true},
		{"mixed-case cross-site", []string{"Cross-Site"}, "https://app.example", true},
		{"mixed-case same-site falls through to Origin", []string{"SAME-SITE"}, "https://evil.app.example", true},
		{"same-site beats same-origin on another line", []string{"Same-Origin", "same-site"}, "null", true},
		{"mixed-case same-origin", []string{"Same-Origin"}, "https://evil.example", false},
		{"none", []string{"none"}, "https://evil.example", false},
		{"an unknown value still falls through to Origin", []string{"same-origin, weird"}, "https://evil.example", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := req(tc.lines...)
			if tc.origin != "" {
				r.Header.Set("Origin", tc.origin)
			}
			if got := IsCrossSiteRequest(r); got != tc.want {
				t.Errorf("SECURITY: IsCrossSiteRequest(%v, Origin %q) = %v, want %v", tc.lines, tc.origin, got, tc.want)
			}
		})
	}
	for _, tc := range []struct {
		lines []string
		want  bool
	}{
		{[]string{"cross-site"}, true},
		{[]string{"same-origin", "Cross-Site"}, true},
		{[]string{"SAME-SITE"}, true},
		{[]string{"same-origin"}, false},
		{[]string{"none"}, false},
		{nil, false},
	} {
		if got := IsCrossOriginFetchMetadata(req(tc.lines...)); got != tc.want {
			t.Errorf("IsCrossOriginFetchMetadata(%v) = %v, want %v", tc.lines, got, tc.want)
		}
	}
}

func TestIsForgeableRequest(t *testing.T) {
	cases := map[string]bool{
		"":                                  true,
		"application/x-www-form-urlencoded": true,
		"multipart/form-data; boundary=x":   true,
		"Text/Plain; charset=utf-8":         true,
		"text/ping":                         true,
		"Application/CSP-Report":            true,
		"application/reports+json":          true,
		"application/json":                  false,
		"application/xml":                   false,
		"text/ping-other":                   false,
		"application/csp-report2":           false,
	}
	for ct, want := range cases {
		r := httptest.NewRequest("POST", "/", nil)
		if ct != "" {
			r.Header.Set("Content-Type", ct)
		}
		if got := IsForgeableRequest(r); got != want {
			t.Fatalf("IsForgeableRequest(%q) = %v, want %v", ct, got, want)
		}
	}
}

func TestIsCrossSiteRequestStrictRefusesBareNullOrigin(t *testing.T) {
	mk := func(sfs, origin string) *http.Request {
		r := httptest.NewRequest("POST", "/", nil)
		r.Host = "app.example"
		if sfs != "" {
			r.Header.Set("Sec-Fetch-Site", sfs)
		}
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		return r
	}
	if !IsCrossSiteRequestStrict(mk("", "null")) {
		t.Fatal("bare Origin: null with no Fetch Metadata must be cross-site on a fetch-only surface")
	}
	if IsCrossSiteRequestStrict(mk("same-origin", "null")) {
		t.Fatal("Sec-Fetch-Site: same-origin vouches for a null Origin")
	}
	if IsCrossSiteRequestStrict(mk("", "")) {
		t.Fatal("no Origin at all (curl) is not a browser request")
	}
	if !IsCrossSiteRequestStrict(mk("", "https://evil.example")) {
		t.Fatal("foreign Origin stays cross-site")
	}
}
