package uihost

import (
	"regexp"
	"testing"
)

func TestMarkScreenHeadMatchesLegacyRegexp(t *testing.T) {
	legacyRe := regexp.MustCompile(`(?i)<(meta|link)\b`)
	cases := []string{
		"",
		`<title>Plain</title>`,
		`<meta name="description" content="hi">`,
		`<META name="robots" content="noindex"><Link rel="canonical" href="/x">`,
		`<metadata>keep</metadata><link_rel>keep</link_rel><link2>keep</link2>`,
		`<meta`,
		`<link/><meta>`,
	}
	for _, tc := range cases {
		want := legacyRe.ReplaceAllString(tc, `<$1 data-cui-page-meta=""`)
		if got := markScreenHead(tc); got != want {
			t.Errorf("markScreenHead(%q) = %q, want %q", tc, got, want)
		}
	}
}
