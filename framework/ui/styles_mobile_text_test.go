package ui

import (
	"regexp"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
)

func TestMobileControlsFollowThemeBreakpoint(t *testing.T) {
	theme := style.DefaultTheme()
	theme.Breakpoints.MD.Value = 840
	for _, entry := range registry.All() {
		coarse := "@media (pointer: coarse)"
		switch entry.Name {
		case "ui-search-input", "cui-section-menu":
		case "ui-tag", "ui-sortablelist":
			coarse = "@media (max-width: 839.98px), (pointer: coarse)"
		default:
			continue
		}
		css := entry.CSSFor(theme)
		if !strings.Contains(css, "@media (max-width: 839.98px)") || !strings.Contains(css, coarse) {
			t.Errorf("%s should switch to mobile sizing below the theme's md breakpoint and on coarse pointers", entry.Name)
		}
	}
}

// Text controls draw at text-sm on desktop, but iOS Safari zooms the
// page into any focused control whose text is under 16px. Each sheet
// that owns a text control restores text-base below the md breakpoint.
func TestTextControlsAreBaseSizeOnPhones(t *testing.T) {
	phoneBase := regexp.MustCompile(`@media \(max-width: 767\.98px\) \{\s*[^{}]+\{ font-size: var\(--text-base, 1rem\); \}`)
	want := []string{
		"ui-form-field", "ui-textarea", "ui-select", "ui-combobox",
		"ui-tag-input", "ui-input-group", "ui-password-input",
		"ui-number-input", "ui-time-picker", "ui-search-input",
		"cui-section-menu",
	}
	thm := style.DefaultTheme()
	sheets := map[string]string{}
	for _, e := range registry.All() {
		sheets[e.Name] = e.CSSFor(thm)
	}
	for _, name := range want {
		css, ok := sheets[name]
		if !ok {
			t.Errorf("sheet %s is not registered", name)
			continue
		}
		if !phoneBase.MatchString(css) {
			t.Errorf("%s has no phone rule restoring var(--text-base): iOS zooms into its focused control", name)
		}
	}
}
