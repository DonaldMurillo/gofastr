package headerlist

import (
	"net/http"
	"strings"
	"testing"
)

func TestCombinedJoinsEveryFieldLine(t *testing.T) {
	cases := []struct {
		name  string
		lines []string
		want  string
	}{
		{"absent", nil, ""},
		{"one line as is", []string{` "a" , W/"b" `}, ` "a" , W/"b" `},
		{"one empty line", []string{""}, ""},
		{"two lines", []string{`"a"`, `"b"`}, `"a", "b"`},
		{"three lines", []string{`"a", "b"`, `W/"c"`, `*`}, `"a", "b", W/"c", *`},
		{"empty lines dropped", []string{"", `"a"`, "", `"b"`, ""}, `"a", "b"`},
		{"all empty", []string{"", ""}, ""},
		{"one OWS-only line", []string{" \t "}, ""},
		{"all OWS-only", []string{" \t", "", "\t"}, ""},
		{"OWS-only lines dropped", []string{"  ", ` "a" `, "\t", `"b"`, " "}, ` "a" , "b"`},
		{"non-OWS kept", []string{"\u00a0"}, "\u00a0"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := http.Header{}
			for _, l := range tc.lines {
				h.Add("If-None-Match", l)
			}
			if got := Combined(h, "if-none-match"); got != tc.want {
				t.Errorf("Combined(%q) = %q, want %q", tc.lines, got, tc.want)
			}
		})
	}
}

func TestETagsAndMatch(t *testing.T) {
	collect := func(list string) []string {
		var got []string
		for tag := range ETags(list) {
			got = append(got, tag)
		}
		return got
	}
	cases := []struct {
		list string
		want []string
	}{
		{``, nil},
		{` "a" , W/"b",,* `, []string{`"a"`, `W/"b"`, `*`}},
		{`"a", bad, "c"`, []string{`"a"`}},
		{`"a,b", "c"`, []string{`"a,b"`, `"c"`}},
		{`"unterminated`, nil},
	}
	for _, c := range cases {
		if got := collect(c.list); strings.Join(got, "|") != strings.Join(c.want, "|") {
			t.Errorf("ETags(%q) = %q, want %q", c.list, got, c.want)
		}
	}
	matches := []struct {
		list, etag string
		weak, want bool
	}{
		{`"a"`, `W/"a"`, true, true},
		{`W/"a"`, `"a"`, true, true},
		{`W/"a"`, `W/"a"`, false, false},
		{`"a"`, `"a"`, false, true},
		{`"b", "a"`, `"a"`, false, true},
		{`*`, `"a"`, false, true},
		{`"a"`, ``, true, false},
		{``, `"a"`, true, false},
	}
	for _, m := range matches {
		if got := ETagListMatch(m.list, m.etag, m.weak); got != m.want {
			t.Errorf("ETagListMatch(%q, %q, weak=%v) = %v, want %v", m.list, m.etag, m.weak, got, m.want)
		}
	}
}

func TestAcceptsGzip(t *testing.T) {
	for header, want := range map[string]bool{
		"": false, "br": false, "gzip": true, "br, GZIP;q=0.5": true, "x-gzip": true,
		"gzip;q=0": false, "gzip;q=bogus": false, "gzip;q=NaN": false,
		"*": true, "*;q=0": false, "gzip;q=0, *": false, "*;q=0, gzip": true,
	} {
		if got := AcceptsGzip(header); got != want {
			t.Errorf("AcceptsGzip(%q) = %v, want %v", header, got, want)
		}
	}
}
