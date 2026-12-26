package ui

import (
	"regexp"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/handler"
)

func TestLanguageMenuRefusesUnsafePaths(t *testing.T) {
	t.Parallel()
	hrefRe := regexp.MustCompile(`href="([^"]*)"`)

	// Happy path keeps current page path and query.
	happy := string(LanguageMenu(LanguageMenuConfig{Ctx: languageMenuCtx("es", "/es/pricing?plan=pro")}))
	if !strings.Contains(happy, `href="/pricing?plan=pro"`) || !strings.Contains(happy, `href="/fr/pricing?plan=pro"`) {
		t.Fatalf("happy LanguageMenu lost locale paths:\n%s", happy)
	}

	for _, tc := range []struct {
		name, target string
	}{
		{"double-slash", "/es//evil.example"},
		{"encoded-double-slash", "/es/%2F/evil.example"},
		{"encoded-backslash", "/es/%5Cevil.example"},
		{"dot-dot", "/es/.."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := string(LanguageMenu(LanguageMenuConfig{Ctx: languageMenuCtx("es", tc.target)}))
			matches := hrefRe.FindAllStringSubmatch(out, -1)
			if len(matches) == 0 {
				t.Fatalf("expected alternate links in output:\n%s", out)
			}
			for _, m := range matches {
				href := m[1]
				if !handler.IsSafeRelativePath(href) || strings.Contains(href, "evil.example") {
					t.Errorf("SECURITY: LanguageMenu(%q) emitted unsafe alternate href %q", tc.target, href)
				}
			}
		})
	}
}
