package chromehref

import (
	"strings"
	"testing"
)

func TestClassify(t *testing.T) {
	for _, tc := range []struct {
		href string
		want string
		ok   bool
	}{
		{href: "/terms", want: "/terms", ok: true},
		{href: "/terms#frag", want: "/terms", ok: true},
		{href: "/terms?q=1", want: "/terms", ok: true},
		{href: "#frag", ok: false},
		{href: "?q=1", ok: false},
		{href: "", ok: false},
		{href: "https://example.com/x", ok: false},
		{href: "mailto:a@b.c", ok: false},
		{href: "tel:+1555", ok: false},
		{href: "//cdn.example/x", ok: false},
		{href: "terms", ok: false},
		{href: "./terms", ok: false},
		{href: "/docs/{slug}", ok: false},
		{href: "/users/:id", ok: false},
		{href: "/files/:path*", ok: false},
		{href: "/report/<year>", ok: false},
		{href: `/bad\path`, ok: false},
		{href: "/time/10:30", want: "/time/10:30", ok: true}, // colon mid-segment is not a placeholder
		// net/http routes on the decoded path; so must the check.
		{href: "/docs/caf%C3%A9", want: "/docs/café", ok: true},
		{href: "/a%2Fb", want: "/a/b", ok: true},       // decoded separator is a real path byte to the router
		{href: "%2Fdocs", ok: false},                   // decoding does not make a relative reference absolute
		{href: "/q%3Fmark", want: "/q?mark", ok: true}, // %3F is path data, not a query separator
		{href: "/bad%zz", want: "/bad%zz", ok: true},   // malformed escape stays raw, judged downstream
		{href: "/trailing%", want: "/trailing%", ok: true},
		{href: `/enc%5Cslash`, ok: false}, // decoded backslash is still a backslash
	} {
		escaped, decoded, ok := Classify(tc.href)
		if ok != tc.ok || decoded != tc.want {
			t.Errorf("Classify(%q) decoded = (%q, %v), want (%q, %v)", tc.href, decoded, ok, tc.want, tc.ok)
		}
		if ok && (strings.ContainsAny(escaped, "?#") || !strings.HasPrefix(tc.href, escaped)) {
			t.Errorf("Classify(%q) escaped = %q, want the path as written without query or fragment", tc.href, escaped)
		}
	}
}
