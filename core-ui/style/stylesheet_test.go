package style

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

func TestStyleSheetBasic(t *testing.T) {
	ss := NewStyleSheet(DefaultTheme())
	ss.Rule(".test").Set("color", "{colors.primary}", "padding", "{spacing.md}").End()
	assertContainsStrings(t, "basic", ss.CSS(), ".test {", "color: var(--color-primary)", "padding: var(--spacing-md)")
}

func TestStyleSheetPseudo(t *testing.T) {
	ss := NewStyleSheet(DefaultTheme())
	ss.Rule(".btn").Set("background", "{colors.primary}").Pseudo(":hover", "background", "{colors.secondary}").End()
	assertContainsStrings(t, "pseudo", ss.CSS(), ".btn:hover {", ".btn {")
}

func TestStyleSheetChild(t *testing.T) {
	ss := NewStyleSheet(DefaultTheme())
	ss.Rule(".card").Child("h3", "font-size", "1.125rem").Child("img", "width", "100%").End()
	assertContainsStrings(t, "child", ss.CSS(), ".card h3 {", ".card img {")
}

func TestStyleSheetKeyframes(t *testing.T) {
	ss := NewStyleSheet(DefaultTheme())
	ss.Keyframes("fade", Step("0%", "opacity", "0"), Step("100%", "opacity", "1"))
	assertContainsStrings(t, "keyframes", ss.CSS(), "@keyframes fade {", "0% {")
}

func TestStyleSheetMedia(t *testing.T) {
	ss := NewStyleSheet(DefaultTheme())
	ss.Rule(".grid").Set("grid-template-columns", "1fr 1fr").Media("max-width: 640px", func(ss *StyleSheet) {
		ss.Rule(".grid").Set("grid-template-columns", "1fr").End()
	}).End()
	assertContainsStrings(t, "media", ss.CSS(), "@media max-width: 640px", "grid-template-columns: 1fr 1fr")
}

func TestStyleSheetMediaDoesNotLeak(t *testing.T) {
	ss := NewStyleSheet(DefaultTheme())
	ss.Rule(".btn").Set("color", "red").Media("(min-width: 640px)", func(ss *StyleSheet) {
		ss.Rule(".btn").Set("color", "blue").End()
	}).Pseudo(":hover", "color", "green").End()
	css := ss.CSS()
	mi, hi := strings.Index(css, "@media (min-width: 640px)"), strings.Index(css, ".btn:hover")
	if mi < 0 || hi < 0 || (hi > mi && strings.Count(css[mi:hi], "{") > strings.Count(css[mi:hi], "}")) {
		t.Fatalf(":hover leaked inside @media:\n%s", css)
	}
}

func TestStyleSheetNestedMediaPreservesInner(t *testing.T) {
	ss := NewStyleSheet(DefaultTheme())
	ss.Media("(min-width: 640px)", func(outer *StyleSheet) {
		outer.Rule(".x").Set("color", "red").End()
		outer.Media("(prefers-color-scheme: dark)", func(inner *StyleSheet) { inner.Rule(".x").Set("color", "blue").End() })
	})
	css := ss.CSS()
	oi, ii := strings.Index(css, "@media (min-width: 640px)"), strings.Index(css, "@media (prefers-color-scheme: dark)")
	if oi < 0 || ii < 0 || oi >= ii {
		t.Fatalf("nested media order wrong: oi=%d ii=%d\n%s", oi, ii, css)
	}
}

func TestStyleSheetMediaMixedOrder(t *testing.T) {
	ss := NewStyleSheet(DefaultTheme())
	ss.Media("(min-width: 640px)", func(outer *StyleSheet) {
		outer.Rule(".a").Set("color", "red").End()
		outer.Media("(prefers-color-scheme: dark)", func(inner *StyleSheet) {
			outer.Rule(".b").Set("color", "blue").End()
			_ = inner
		})
		outer.Rule(".c").Set("color", "green").End()
	})
	css := ss.CSS()
	ai, bi, ci := strings.Index(css, ".a {"), strings.Index(css, ".b {"), strings.Index(css, ".c {")
	if ai < 0 || bi < 0 || ci < 0 || !(ai < bi && bi < ci) {
		t.Fatalf("order wrong: a=%d b=%d c=%d\n%s", ai, bi, ci, css)
	}
}

func TestStyleSheetMediaTopLevel(t *testing.T) {
	ss := NewStyleSheet(DefaultTheme())
	ss.Rule(".x").Set("color", "red").End()
	ss.Media("(min-width: 640px)", func(ss *StyleSheet) { ss.Rule(".x").Set("color", "blue").End() })
	assertContainsStrings(t, "top-level media", ss.CSS(), "@media (min-width: 640px)", "color: blue")
}

func TestStyleSheetContainerTopLevel(t *testing.T) {
	ss := NewStyleSheet(DefaultTheme())
	ss.Container("layout", "(min-width: 400px)", func(ss *StyleSheet) { ss.Rule(".card").Set("padding", "16px").End() })
	assertContainsStrings(t, "top-level container", ss.CSS(), "@container layout (min-width: 400px)", "padding: 16px")
}

func TestStyleSheetSetBeforeRulePanics(t *testing.T) {
	assertStylePanics(t, "Set before Rule", func() { NewStyleSheet(DefaultTheme()).Set("color", "red") })
}

func TestStyleSheetPseudoBeforeRulePanics(t *testing.T) {
	assertStylePanics(t, "Pseudo before Rule", func() { NewStyleSheet(DefaultTheme()).Pseudo(":hover", "color", "red") })
}

func TestStyleSheetChildBeforeRulePanics(t *testing.T) {
	assertStylePanics(t, "Child before Rule", func() { NewStyleSheet(DefaultTheme()).Child(".x", "color", "red") })
}

func TestStyleSheetSetOddCountPanics(t *testing.T) {
	assertStylePanics(t, "odd Set", func() { NewStyleSheet(DefaultTheme()).Rule(".x").Set("color", "red", "padding").End() })
}

func TestStyleSheetPseudoOddCountPanics(t *testing.T) {
	assertStylePanics(t, "odd Pseudo", func() { NewStyleSheet(DefaultTheme()).Rule(".x").Pseudo(":hover", "color").End() })
}

func TestStyleSheetDeterministic(t *testing.T) {
	build := func() string {
		ss := NewStyleSheet(DefaultTheme())
		ss.Rule(".a").Set("color", "red").End()
		ss.Rule(".b").Set("color", "blue").End()
		ss.Media("(min-width: 640px)", func(ss *StyleSheet) { ss.Rule(".a").Set("color", "green").End() })
		return ss.CSS()
	}
	first := build()
	for i := range 20 {
		if build() != first {
			t.Fatalf("non-deterministic at %d", i)
		}
	}
}

func TestStyleSheetEmptyRule(t *testing.T) {
	ss := NewStyleSheet(DefaultTheme())
	ss.Rule(".empty").End()
	if strings.Contains(ss.CSS(), ".empty") {
		t.Error("empty rule generated output")
	}
}

func TestStyleSheetComplexSelector(t *testing.T) {
	ss := NewStyleSheet(DefaultTheme())
	ss.Rule(`[aria-label="Hero"]`).Set("text-align", "center").Child("h1", "font-size", "2.5rem").End()
	assertContainsStrings(t, "complex", ss.CSS(), `[aria-label="Hero"] {`, `[aria-label="Hero"] h1 {`)
}

func TestStyleSheetContainer(t *testing.T) {
	ss := NewStyleSheet(DefaultTheme())
	ss.Rule(".sidebar").Set("container-type", "inline-size", "container-name", "sidebar").
		Container("sidebar", "(min-width: 400px)", func(ss *StyleSheet) { ss.Rule(".sidebar .widget").Set("font-size", "1.125rem").End() }).End()
	assertContainsStrings(t, "container", ss.CSS(), "container-type: inline-size", "container-name: sidebar", "@container sidebar (min-width: 400px)", ".sidebar .widget {")
}

func TestStyleSheetContainerUnnamed(t *testing.T) {
	ss := NewStyleSheet(DefaultTheme())
	ss.Rule(".card-grid").Set("container-type", "inline-size").
		Container("", "(min-width: 300px)", func(ss *StyleSheet) { ss.Rule(".card").Set("flex-direction", "row").End() }).End()
	assertContainsStrings(t, "unnamed container", ss.CSS(), "@container (min-width: 300px)")
}

func TestStyleSheetRejectsNonIdentPropNames(t *testing.T) {
	for _, name := range []string{"", "color; } * { color:red", "color:url(evil)", "color:x;y", "1color", "-2color", "--", "--1x", "co lor", "color\n"} {
		assertStylePanics(t, "Set "+name, func() { NewStyleSheet(DefaultTheme()).Rule(".x").Set(name, "red").End() })
		assertStylePanics(t, "Pseudo "+name, func() { NewStyleSheet(DefaultTheme()).Rule(".x").Pseudo(":hover", name, "red").End() })
		assertStylePanics(t, "Child "+name, func() { NewStyleSheet(DefaultTheme()).Rule(".x").Child(".y", name, "red").End() })
		assertStylePanics(t, "Keyframes "+name, func() { NewStyleSheet(DefaultTheme()).Keyframes("k", Step("0%", name, "red")) })
	}
	for _, name := range []string{"color", "-webkit-line-clamp", "--ui-record-summary-accent", "grid-template-columns", "_private", "a9"} {
		ss := NewStyleSheet(DefaultTheme())
		ss.Rule(".x").Set(name, "red").Pseudo(":hover", name, "blue").Child(".y", name, "green").End()
		ss.Keyframes("k", Step("0%", name, "red"))
		assertContainsStrings(t, "good prop", ss.CSS(), name+":")
	}
}

func TestOpenRuleSurvivesKeyframes(t *testing.T) {
	ss := NewStyleSheet(DefaultTheme())
	ss.Rule(".card").
		Keyframes("first", Step("from", "opacity", "0")).
		Keyframes("second", Step("to", "opacity", "1")).
		Set("color", "red").Transition("opacity 1s").
		Pseudo(":hover", "opacity", "0.5").Child(".title", "color", "blue").
		Media("(min-width: 1px)", func(in *StyleSheet) { in.Rule(".wide").Set("display", "block").End() }).
		Container("card", "(min-width: 1px)", func(in *StyleSheet) { in.Rule(".inside").Set("display", "flex").End() }).End()
	assertContainsStrings(t, "open rule", ss.CSS(), ".card {", "color: red;", "transition: opacity 1s;", ".card:hover", ".card .title", ".wide", ".inside", "@keyframes first", "@keyframes second")
}

func TestComponentSheetBuildCanBeRepeated(t *testing.T) {
	ss := NewComponentSheet("modal", DefaultTheme())
	ss.Rule(".body").Set("display", "block").Pseudo(":hover", "color", "red").
		Media("(min-width: 30rem)", func(in *ComponentSheet) { in.Rule(".body").Set("padding", "1rem") }).End()
	if first := ss.MustBuild(); ss.MustBuild() != first {
		t.Fatal("second Build changed CSS")
	}
}

func TestStyleSheetNestedSelectorLists(t *testing.T) {
	ss := NewStyleSheet(DefaultTheme())
	ss.Rule(`.a:is(.x, .y), .b[data-name="x,y"], .c\,d/* comma, here */`).Pseudo(":hover", "color", "red").Child(".label", "color", "blue")
	want := ".a:is(.x, .y):hover, .b[data-name=\"x,y\"]:hover, .c\\,d/* comma, here */:hover {\n  color: red;\n}\n.a:is(.x, .y) .label, .b[data-name=\"x,y\"] .label, .c\\,d/* comma, here */ .label {\n  color: blue;\n}\n"
	if got := ss.CSS(); got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestStyleSheetKeyframesRejectsUnpairedProperty(t *testing.T) {
	defer func() {
		if msg, _ := recover().(string); !strings.Contains(msg, "Keyframes") || !strings.Contains(msg, "opacity") {
			t.Fatalf("unexpected panic %q", msg)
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
		t.Fatal(err)
	}
	assertContainsStrings(t, "scoped", got, `[data-cui-comp="modal"] .header`, `[data-cui-comp="modal"] .body`, "padding: var(--spacing-lg)")
}

func TestComponentSheetCompoundSelector(t *testing.T) {
	ss := NewComponentSheet("modal", DefaultTheme())
	ss.Rule(".a, .b, .c").Set("color", "red").End()
	got, err := ss.Build()
	if err != nil {
		t.Fatal(err)
	}
	assertContainsStrings(t, "compound", got, `[data-cui-comp="modal"] .a`, `[data-cui-comp="modal"] .b`, `[data-cui-comp="modal"] .c`)
}

func TestComponentSheetPseudoAndChild(t *testing.T) {
	ss := NewComponentSheet("modal", DefaultTheme())
	ss.Rule(".btn").Set("color", "blue").Pseudo(":hover", "color", "red").Child(".icon", "width", "16px").End()
	got, err := ss.Build()
	if err != nil {
		t.Fatal(err)
	}
	assertContainsStrings(t, "pseudo/child", got, `[data-cui-comp="modal"] .btn`, `[data-cui-comp="modal"] .btn:hover`, `[data-cui-comp="modal"] .btn .icon`)
}

func TestComponentSheetMediaScopesInner(t *testing.T) {
	ss := NewComponentSheet("modal", DefaultTheme())
	ss.Rule(".body").Set("padding", "8px").Media("(min-width: 768px)", func(in *ComponentSheet) { in.Rule(".body").Set("padding", "16px").End() }).End()
	got, err := ss.Build()
	if err != nil {
		t.Fatal(err)
	}
	assertContainsStrings(t, "media inner", got, "@media (min-width: 768px)", `[data-cui-comp="modal"] .body`)
}

func TestComponentSheetKeyframesUnprefixed(t *testing.T) {
	ss := NewComponentSheet("toast", DefaultTheme())
	ss.Keyframes("fade-in", Step("0%", "opacity", "0"), Step("100%", "opacity", "1"))
	got, err := ss.Build()
	if err != nil || !strings.Contains(got, "@keyframes fade-in") || strings.Contains(got, `[data-cui-comp="toast"] 0%`) {
		t.Fatalf("keyframes err=%v got=%s", err, got)
	}
}

func TestComponentSheetAmpersandRejectsUnscopableTail(t *testing.T) {
	for _, sel := range []string{"&::backdrop", "&::view-transition-old(*)"} {
		ss := NewComponentSheet("modal", DefaultTheme())
		ss.Rule(sel).Set("background", "rgba(0,0,0,0.5)").End()
		if _, err := ss.Build(); err == nil {
			t.Errorf("%q accepted", sel)
		}
	}
}

func TestComponentSheetAmpersandRefersToMarkerElement(t *testing.T) {
	ss := NewComponentSheet("modal", DefaultTheme())
	ss.Rule("&").Set("display", "flex").End()
	ss.Rule("&.open").Set("opacity", "1").End()
	ss.Rule("& .header").Set("font-weight", "700").End()
	got, err := ss.Build()
	if err != nil {
		t.Fatal(err)
	}
	assertContainsStrings(t, "ampersand", got, `[data-cui-comp="modal"] {`, `[data-cui-comp="modal"].open`, `[data-cui-comp="modal"] .header`)
}

func TestWhereAmpersandScopesWithoutWeight(t *testing.T) {
	ss := NewComponentSheet("card", DefaultTheme())
	ss.Rule(":where(& .actions) > .item, :where(&).wide").Set("margin", "0").End()
	got, err := ss.Build()
	if err != nil {
		t.Fatal(err)
	}
	assertContainsStrings(t, "where", got, `:where([data-cui-comp="card"] .actions) > .item, :where([data-cui-comp="card"]).wide`)
}

func TestComponentSheetEmptySelectorPartWraps(t *testing.T) {
	ss := NewComponentSheet("modal", DefaultTheme())
	ss.Rule(".a, , .b").Set("color", "red").End()
	if _, err := ss.Build(); !errors.Is(err, ErrUnscopable) {
		t.Fatalf("got %v, want ErrUnscopable", err)
	}
}

func TestComponentSheetRejectsUnscopableSelectors(t *testing.T) {
	for _, sel := range []string{"body", "html", ":root", "*", "::backdrop", "::view-transition-old(*)"} {
		ss := NewComponentSheet("modal", DefaultTheme())
		ss.Rule(sel).Set("color", "red").End()
		if _, err := ss.Build(); !errors.Is(err, ErrUnscopable) {
			t.Errorf("%q: got %v, want ErrUnscopable", sel, err)
		}
	}
}

func TestComponentSheetMustBuildPanicMessage(t *testing.T) {
	defer func() {
		if err, ok := recover().(error); !ok || !strings.Contains(err.Error(), "theme.css") {
			t.Fatalf("unexpected panic: %v", err)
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
		if build() != first {
			t.Fatalf("non-deterministic at %d", i)
		}
	}
}

func TestCSSCustomPropertiesDeterministic(t *testing.T) {
	first := DefaultTheme().CSSCustomProperties()
	for i := range 100 {
		if DefaultTheme().CSSCustomProperties() != first {
			t.Fatalf("non-deterministic at %d", i)
		}
	}
}

func TestSplitTopLevelCommas(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want []string
	}{
		{".a, .b", []string{".a", " .b"}}, {".a", []string{".a"}},
		{`:is(.x, .y), .z`, []string{`:is(.x, .y)`, ` .z`}}, {`[data-x="a,b"], .c`, []string{`[data-x="a,b"]`, ` .c`}},
	} {
		if got := splitTopLevelCommas(tc.in); !slices.Equal(got, tc.want) {
			t.Errorf("%q -> %v want %v", tc.in, got, tc.want)
		}
	}
}

func TestTextControlCSSFloorsTouchAt16px(t *testing.T) {
	th := DefaultTheme()
	th.Typography.Base.Value = "0.8125rem"
	assertContainsStrings(t, "TextControlCSS", TextControlCSS(".x", th),
		".x { font: inherit; font-size: var(--text-sm, 0.875rem); }",
		"@media "+BelowMD(th)+" { .x { font-size: max(16px, var(--text-base, 1rem)); } }",
		"@media (pointer: coarse) { .x { font-size: max(16px, var(--text-base, 1rem)); } }")
}

func TestNestedKeyframesStayUnscoped(t *testing.T) {
	for _, wrapper := range []string{"media", "container", "both"} {
		t.Run(wrapper, func(t *testing.T) {
			sheet := NewComponentSheet("card", DefaultTheme())
			anim := func(in *ComponentSheet) {
				in.Keyframes("spin", Step("from", "opacity", "0"), Step("to", "opacity", "1"))
				in.Rule(".card").Set("animation", "spin 1s").End()
			}
			switch wrapper {
			case "media":
				sheet.Media("(min-width: 1px)", anim)
			case "container":
				sheet.Container("card", "(min-width: 1px)", anim)
			case "both":
				sheet.Media("(min-width: 1px)", func(in *ComponentSheet) { in.Container("card", "(min-width: 1px)", anim) })
			}
			css, err := sheet.Build()
			if err != nil || strings.Contains(css, `[data-cui-comp="card"] from`) || strings.Contains(css, `[data-cui-comp="card"] to`) {
				t.Fatalf("err=%v css:\n%s", err, css)
			}
			assertContainsStrings(t, "nested keyframes", css, `[data-cui-comp="card"] .card`, "@keyframes spin")
		})
	}
}

func TestContributeAndApply(t *testing.T) {
	t.Cleanup(ResetRegistryForTest)
	ResetRegistryForTest()
	_ = Contribute(func(ss *StyleSheet) { ss.Rule(".alpha").Set("color", "red").End() })
	_ = Contribute(func(ss *StyleSheet) { ss.Rule(".beta").Set("color", "blue").End() })
	ss := NewStyleSheet(DefaultTheme())
	Apply(ss)
	assertContainsStrings(t, "Contribute", ss.CSS(), ".alpha", ".beta")
}

func TestContributeOrderApplied(t *testing.T) {
	t.Cleanup(ResetRegistryForTest)
	ResetRegistryForTest()
	_ = Contribute(func(ss *StyleSheet) { ss.Rule(".x").Set("color", "red").End() })
	_ = Contribute(func(ss *StyleSheet) { ss.Rule(".x").Set("color", "blue").End() })
	ss := NewStyleSheet(DefaultTheme())
	Apply(ss)
	css := ss.CSS()
	if i, j := strings.Index(css, "red"), strings.Index(css, "blue"); i < 0 || j < 0 || i >= j {
		t.Fatalf("order wrong:\n%s", css)
	}
}

func TestContributeNilNoOp(t *testing.T) {
	t.Cleanup(ResetRegistryForTest)
	ResetRegistryForTest()
	Contribute(nil)
	Apply(NewStyleSheet(DefaultTheme()))
}

func TestApplyNilSheetNoOp(t *testing.T) {
	t.Cleanup(ResetRegistryForTest)
	ResetRegistryForTest()
	_ = Contribute(func(ss *StyleSheet) { ss.Rule(".x").Set("color", "red").End() })
	Apply(nil)
}

func TestApplyTwiceDuplicatesRules(t *testing.T) {
	t.Cleanup(ResetRegistryForTest)
	ResetRegistryForTest()
	_ = Contribute(func(ss *StyleSheet) { ss.Rule(".only-once").Set("color", "red").End() })
	ss := NewStyleSheet(DefaultTheme())
	Apply(ss)
	Apply(ss)
	if strings.Count(ss.CSS(), ".only-once") != 2 {
		t.Fatal("Apply twice did not emit 2 rules")
	}
}
