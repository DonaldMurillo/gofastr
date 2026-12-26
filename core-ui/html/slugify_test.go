package html

import (
	stdhtml "html"
	"regexp"
	"strings"
	"testing"
)

func TestSlugifyMatchesLegacyRegexp(t *testing.T) {
	legacyRe := regexp.MustCompile(`[^a-zA-Z0-9]+`)
	legacy := func(s string) string {
		s = stdhtml.UnescapeString(s)
		s = strings.ToLower(strings.TrimSpace(s))
		s = legacyRe.ReplaceAllString(s, "-")
		s = strings.Trim(s, "-")
		if len(s) > 64 {
			s = s[:64]
		}
		return s
	}

	cases := []string{
		"",
		"   ",
		"---",
		"Hello, World!",
		"A &amp; B &lt;C&gt;",
		"  leading and trailing!!!  ",
		"café résumé naïve",
		"Kelvin",
		strings.Repeat("a", 63) + " b",
		strings.Repeat("a", 63) + "   ",
		strings.Repeat("a", 80),
		"Section 1.2.3 — Overview (2026)",
	}
	for _, tc := range cases {
		if got, want := slugify(tc), legacy(tc); got != want {
			t.Errorf("slugify(%q) = %q, want %q", tc, got, want)
		}
	}
}
