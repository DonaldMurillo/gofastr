package ui

import (
	"regexp"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
)

func TestMobileControlsFollowThemeBreakpoint(t *testing.T) {
	t.Parallel()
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
// that owns a text control floors it at 16px below the theme's md
// breakpoint and on a coarse pointer, which covers a phone in landscape.
func TestTextControlsFloorAt16pxOnTouch(t *testing.T) {
	t.Parallel()
	floor := regexp.QuoteMeta("{ font-size: max(16px, var(--text-base, 1rem)); }")
	below := regexp.MustCompile(`@media \(max-width: 839\.98px\) \{\s*[^{}]+` + floor)
	coarse := regexp.MustCompile(`@media \(pointer: coarse\) \{\s*[^{}]+` + floor)
	want := []string{
		"ui-form-field", "ui-textarea", "ui-select", "ui-combobox",
		"ui-tag-input", "ui-input-group", "ui-password-input",
		"ui-number-input", "ui-time-picker", "ui-search-input",
		"ui-global-search", "ui-color-field", "cui-section-menu",
	}
	thm := style.DefaultTheme()
	thm.Breakpoints.MD.Value = 840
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
		if !below.MatchString(css) {
			t.Errorf("%s has no 16px floor below the theme's md breakpoint", name)
		}
		if !coarse.MatchString(css) {
			t.Errorf("%s has no 16px floor on a coarse pointer", name)
		}
		if strings.Contains(css, "767.98px") {
			t.Errorf("%s hard-codes the default md breakpoint instead of the theme's", name)
		}
	}
	// Controls drawn at text-base or larger everywhere floor their size
	// at 16px outright, so a compact theme cannot shrink them.
	for name, size := range map[string]string{
		"ui-cmd-palette": "max(16px, var(--text-base, 1rem))",
		"ui-onetimecode": "max(16px, var(--text-lg, 1.125rem))",
	} {
		if !strings.Contains(sheets[name], "font-size: "+size+";") {
			t.Errorf("%s does not floor its input at 16px", name)
		}
	}
}

func TestSmallButtonOwnsTouchTarget(t *testing.T) {
	t.Parallel()
	css := staticCSS("button.css")
	coarse := regexp.MustCompile(`@media \(pointer: coarse\)\s*\{\s*\.fui-button--small\s*\{([^}]*)\}`)
	body := coarse.FindStringSubmatch(css)
	for _, axis := range []string{"block", "inline"} {
		if body == nil || !strings.Contains(body[1], "min-"+axis+"-size: var(--spacing-touch-target, 44px)") {
			t.Errorf("small buttons need a minimum touch size on the %s axis, including icon buttons", axis)
		}
	}
	if strings.Contains(staticCSS("dataTable.css"), ".fui-button--small") {
		t.Error("DataTable must leave small button sizing to Button")
	}
}
