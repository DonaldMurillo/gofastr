package style

import (
	"errors"
	"strings"
	"testing"
)

func TestComponentSheetBuildCanBeRepeated(t *testing.T) {
	ss := NewComponentSheet("modal", DefaultTheme())
	ss.Rule(".body").Set("display", "block").Pseudo(":hover", "color", "red").
		Media("(min-width: 30rem)", func(inner *ComponentSheet) {
			inner.Rule(".body").Set("padding", "1rem")
		}).End()
	first := ss.MustBuild()
	if second := ss.MustBuild(); second != first {
		t.Fatalf("second Build changed CSS:\nfirst:\n%s\nsecond:\n%s", first, second)
	}
}

func TestStyleSheetNestedSelectorLists(t *testing.T) {
	ss := NewStyleSheet(DefaultTheme())
	ss.Rule(`.a:is(.x, .y), .b[data-name="x,y"], .c\,d/* comma, here */`).
		Pseudo(":hover", "color", "red").
		Child(".label", "color", "blue")
	want := `.a:is(.x, .y):hover, .b[data-name="x,y"]:hover, .c\,d/* comma, here */:hover {
  color: red;
}
.a:is(.x, .y) .label, .b[data-name="x,y"] .label, .c\,d/* comma, here */ .label {
  color: blue;
}
`
	if got := ss.CSS(); got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestStyleSheetKeyframesRejectsUnpairedProperty(t *testing.T) {
	defer func() {
		msg, ok := recover().(string)
		if !ok || !strings.Contains(msg, "Keyframes") || !strings.Contains(msg, "opacity") {
			t.Fatalf("expected Keyframes to identify the unpaired opacity property, got %q", msg)
		}
	}()
	NewStyleSheet(DefaultTheme()).Keyframes("fade", Step("from", "color", "red", "opacity"))
}

func TestComponentSheetScopesSimpleSelectors(t *testing.T) {
	ss := NewComponentSheet("modal", DefaultTheme())
	ss.Rule(".header").Set("font-weight", "700").End()
	ss.Rule(".body").Set("padding", "{spacing.lg}").End()
	got, err := ss.Build()
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if !strings.Contains(got, `[data-cui-comp="modal"] .header`) {
		t.Errorf("missing scoped .header: %s", got)
	}
	if !strings.Contains(got, `[data-cui-comp="modal"] .body`) {
		t.Errorf("missing scoped .body: %s", got)
	}
	if !strings.Contains(got, "padding: var(--spacing-lg)") {
		t.Errorf("theme token should resolve to var ref: %s", got)
	}
}

func TestComponentSheetCompoundSelector(t *testing.T) {
	ss := NewComponentSheet("modal", DefaultTheme())
	ss.Rule(".a, .b, .c").Set("color", "red").End()
	got, err := ss.Build()
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	for _, want := range []string{
		`[data-cui-comp="modal"] .a`,
		`[data-cui-comp="modal"] .b`,
		`[data-cui-comp="modal"] .c`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in %s", want, got)
		}
	}
}

func TestComponentSheetPseudoAndChild(t *testing.T) {
	ss := NewComponentSheet("modal", DefaultTheme())
	ss.Rule(".btn").
		Set("color", "blue").
		Pseudo(":hover", "color", "red").
		Child(".icon", "width", "16px").
		End()
	got, err := ss.Build()
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	want := []string{
		`[data-cui-comp="modal"] .btn`,
		`[data-cui-comp="modal"] .btn:hover`,
		`[data-cui-comp="modal"] .btn .icon`,
	}
	for _, w := range want {
		if !strings.Contains(got, w) {
			t.Errorf("missing %q: %s", w, got)
		}
	}
}

func TestComponentSheetMediaScopesInner(t *testing.T) {
	ss := NewComponentSheet("modal", DefaultTheme())
	ss.Rule(".body").Set("padding", "8px").
		Media("(min-width: 768px)", func(inner *ComponentSheet) {
			inner.Rule(".body").Set("padding", "16px").End()
		}).
		End()
	got, err := ss.Build()
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if !strings.Contains(got, "@media (min-width: 768px)") {
		t.Errorf("@media missing: %s", got)
	}
	// Inner rule should be scoped too.
	if !strings.Contains(got, `[data-cui-comp="modal"] .body`) {
		t.Errorf("inner .body not scoped: %s", got)
	}
}

func TestComponentSheetKeyframesUnprefixed(t *testing.T) {
	ss := NewComponentSheet("toast", DefaultTheme())
	ss.Keyframes("fade-in",
		Step("0%", "opacity", "0"),
		Step("100%", "opacity", "1"),
	)
	got, err := ss.Build()
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if !strings.Contains(got, "@keyframes fade-in") {
		t.Errorf("@keyframes missing: %s", got)
	}
	// Step selectors must not be prefixed.
	if strings.Contains(got, `[data-cui-comp="toast"] 0%`) {
		t.Errorf("keyframe step accidentally scoped: %s", got)
	}
}

func TestComponentSheetAmpersandRejectsUnscopableTail(t *testing.T) {
	cases := []string{"&::backdrop", "&::view-transition-old(*)"}
	for _, sel := range cases {
		t.Run(sel, func(t *testing.T) {
			ss := NewComponentSheet("modal", DefaultTheme())
			ss.Rule(sel).Set("background", "rgba(0,0,0,0.5)").End()
			if _, err := ss.Build(); err == nil {
				t.Errorf("expected error scoping %q (the pseudo lives outside the component subtree)", sel)
			}
		})
	}
}

func TestComponentSheetAmpersandRefersToMarkerElement(t *testing.T) {
	ss := NewComponentSheet("modal", DefaultTheme())
	ss.Rule("&").Set("display", "flex").End()
	ss.Rule("&.open").Set("opacity", "1").End()
	ss.Rule("& .header").Set("font-weight", "700").End()
	got, err := ss.Build()
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	wants := []string{
		`[data-cui-comp="modal"] {`,       // & alone
		`[data-cui-comp="modal"].open`,    // & combined
		`[data-cui-comp="modal"] .header`, // & descendant
	}
	for _, w := range wants {
		if !strings.Contains(got, w) {
			t.Errorf("missing %q:\n%s", w, got)
		}
	}
}

func TestWhereAmpersandScopesWithoutWeight(t *testing.T) {
	ss := NewComponentSheet("card", DefaultTheme())
	ss.Rule(":where(& .actions) > .item, :where(&).wide").Set("margin", "0").End()
	got, err := ss.Build()
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	want := `:where([data-cui-comp="card"] .actions) > .item, :where([data-cui-comp="card"]).wide`
	if !strings.Contains(got, want) {
		t.Errorf("missing %q:\n%s", want, got)
	}
}

// TestComponentSheetEmptySelectorPartWraps ensures the empty-part error
// (e.g. `, .b` or `.a, , .b`) also wraps ErrUnscopable so callers can
// detect "this selector list can't be scoped" via one errors.Is check.
func TestComponentSheetEmptySelectorPartWraps(t *testing.T) {
	ss := NewComponentSheet("modal", DefaultTheme())
	ss.Rule(".a, , .b").Set("color", "red").End()
	_, err := ss.Build()
	if err == nil {
		t.Fatal("expected error on doubled comma")
	}
	if !errors.Is(err, ErrUnscopable) {
		t.Errorf("empty-part error must wrap ErrUnscopable; got %v", err)
	}
}

func TestComponentSheetRejectsUnscopableSelectors(t *testing.T) {
	cases := []string{"body", "html", ":root", "*", "::backdrop", "::view-transition-old(*)"}
	for _, sel := range cases {
		t.Run(sel, func(t *testing.T) {
			ss := NewComponentSheet("modal", DefaultTheme())
			ss.Rule(sel).Set("color", "red").End()
			_, err := ss.Build()
			if err == nil {
				t.Fatalf("expected error scoping %q", sel)
			}
			// Callers must be able to detect this category of failure
			// via errors.Is, that's what the exported sentinel is for.
			if !errors.Is(err, ErrUnscopable) {
				t.Errorf("scope error for %q must wrap ErrUnscopable; got %v", sel, err)
			}
		})
	}
}

func TestComponentSheetMustBuildPanicMessage(t *testing.T) {
	defer func() {
		r := recover()
		if r == nil {
			t.Fatal("expected panic")
		}
		msg, ok := r.(error)
		if !ok {
			t.Fatalf("expected error panic, got %T", r)
		}
		if !strings.Contains(msg.Error(), "theme.css") {
			t.Errorf("panic message should point to theme.css: %v", msg)
		}
	}()
	ss := NewComponentSheet("modal", DefaultTheme())
	ss.Rule("body").Set("margin", "0").End()
	_ = ss.MustBuild()
}

func TestComponentSheetDeterministic(t *testing.T) {
	build := func() string {
		ss := NewComponentSheet("modal", DefaultTheme())
		ss.Rule(".header").Set("font-weight", "700").End()
		ss.Rule(".body").Set("padding", "{spacing.lg}").End()
		ss.Rule(".footer").Set("border-top", "1px solid {colors.border}").End()
		return ss.MustBuild()
	}
	first := build()
	for i := range 100 {
		got := build()
		if got != first {
			t.Fatalf("non-deterministic at iter %d:\n--- first ---\n%s\n--- got ---\n%s", i, first, got)
		}
	}
}

func TestCSSCustomPropertiesDeterministic(t *testing.T) {
	first := DefaultTheme().CSSCustomProperties()
	for i := range 100 {
		got := DefaultTheme().CSSCustomProperties()
		if got != first {
			t.Fatalf("non-deterministic at iter %d", i)
		}
	}
}

func TestSplitTopLevelCommas(t *testing.T) {
	cases := []struct {
		in   string
		want []string
	}{
		{".a, .b", []string{".a", " .b"}},
		{".a", []string{".a"}},
		{`:is(.x, .y), .z`, []string{`:is(.x, .y)`, ` .z`}},
		{`[data-x="a,b"], .c`, []string{`[data-x="a,b"]`, ` .c`}},
	}
	for _, tc := range cases {
		got := splitTopLevelCommas(tc.in)
		if len(got) != len(tc.want) {
			t.Errorf("%q: got %d parts, want %d (%v)", tc.in, len(got), len(tc.want), got)
			continue
		}
		for i := range got {
			if got[i] != tc.want[i] {
				t.Errorf("%q[%d]: got %q want %q", tc.in, i, got[i], tc.want[i])
			}
		}
	}
}

func TestTextControlCSSFloorsTouchAt16px(t *testing.T) {
	theme := DefaultTheme()
	theme.Typography.Base.Value = "0.8125rem"
	css := TextControlCSS(".x", theme)
	for _, want := range []string{
		".x { font: inherit; font-size: var(--text-sm, 0.875rem); }",
		"@media " + BelowMD(theme) + " { .x { font-size: max(16px, var(--text-base, 1rem)); } }",
		"@media (pointer: coarse) { .x { font-size: max(16px, var(--text-base, 1rem)); } }",
	} {
		if !strings.Contains(css, want) {
			t.Errorf("TextControlCSS lacks %q in:\n%s", want, css)
		}
	}
}
