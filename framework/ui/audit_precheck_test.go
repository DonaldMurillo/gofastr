package ui

import (
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/style"
)

// TestTouchInputsKeepBaseFontOnCoarsePointers guards against iOS Safari
// auto-zooming text controls on iPads and landscape phones whose viewport is
// wider than 767.98px but whose primary pointer is coarse.
func TestTouchInputsKeepBaseFontOnCoarsePointers(t *testing.T) {
	t.Parallel()
	sheets := map[string]string{
		"combobox":      comboboxCSS(style.Theme{}),
		"inputgroup":    inputGroupCSS(style.Theme{}),
		"numberinput":   numberInputCSS(style.Theme{}),
		"passwordinput": passwordInputCSS(style.Theme{}),
		"select":        selectCSS(style.Theme{}),
		"input":         formFieldCSS(style.Theme{}),
		"taginput":      tagInputCSS(style.Theme{}),
		"textarea":      textAreaCSS(style.Theme{}),
		"timepicker":    timePickerCSS(style.Theme{}),
	}
	for name, css := range sheets {
		if !strings.Contains(css, "@media (pointer: coarse)") {
			t.Errorf("%s CSS should guard 16px base font-size with @media (pointer: coarse) as well as max-width:\n%s", name, css)
		}
	}
}

// TestStepRailMetaLinkActiveAndMobileStretch guards the StepRail fixes from
// the live component audit: readable meta links in dark mode, clear active
// step styling, and full-width stretching when stacked on phones.
func TestStepRailMetaLinkActiveAndMobileStretch(t *testing.T) {
	t.Parallel()
	html := string(StepRail(StepRailConfig{
		Title:       "Deploy",
		ActiveIndex: 1,
		Meta:        "Docs",
		MetaHref:    "/docs/",
		Items: []StepRailItem{
			{Number: "01", Anchor: "one", Label: "One"},
			{Number: "02", Anchor: "two", Label: "Two"},
		},
	}))
	if !strings.Contains(html, `class="fui-step-rail__item" data-state="current"`) {
		t.Errorf("StepRail active item should place data-state=current on .fui-step-rail__item:\n%s", html)
	}
	css := stepRailCSS(style.Theme{})
	for _, want := range []string{
		`[data-cui-comp="ui-step-rail"] .fui-step-rail__meta a`,
		`[data-cui-comp="ui-step-rail"] .fui-step-rail__item[data-state="current"] .fui-step-rail__link`,
		`[data-cui-comp="ui-step-rail"] .fui-step-rail__item[data-state="current"] .fui-step-rail__num`,
		`color: var(--color-text, currentColor);`,
		`font-weight: var(--font-weight-semibold);`,
		`align-self: stretch;`,
		`inline-size: 100%;`,
	} {
		if !strings.Contains(css, want) {
			t.Errorf("stepRailCSS missing %q:\n%s", want, css)
		}
	}
}

// TestTouchTargetsFloorOnCoarsePointers guards the 44px coarse-pointer/mobile
// touch-target floors added across Tree, DrawerBar, Counter, ThemeToggle, and
// Carousel during the component gallery audit.
func TestTouchTargetsFloorOnCoarsePointers(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"tree":        treeCSS(style.Theme{}),
		"drawerbar":   drawerBarCSS(style.Theme{}),
		"copybutton":  copyButtonCSS(style.Theme{}),
		"counter":     counterCSS(style.Theme{}),
		"themetoggle": themeToggleCSS(style.Theme{}),
		"carousel":    carouselCSS(style.Theme{}),
	}
	for name, css := range cases {
		if !strings.Contains(css, "var(--spacing-touch-target, 44px)") {
			t.Errorf("%s CSS missing 44px touch-target floor:\n%s", name, css)
		}
		if !strings.Contains(css, "(pointer: coarse)") {
			t.Errorf("%s CSS missing (pointer: coarse) media query:\n%s", name, css)
		}
	}
}
