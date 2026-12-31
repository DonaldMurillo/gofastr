package style

import (
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"
)

var testOptionDefaults = map[string]string{"density": "compact", "button.treatment": "outline"}

func stageTestCompiler(t *testing.T, fn func(map[string]string) []Declaration) {
	t.Helper()
	resetComponentOptionsForTest()
	t.Cleanup(resetComponentOptionsForTest)
	RegisterComponentOptionsCompiler(fn, testOptionDefaults)
}

func echoCompiler(components map[string]string) []Declaration {
	decls := make([]Declaration, 0, len(components))
	for _, k := range sortedMapKeys(components) {
		decls = append(decls, Declaration{Name: "--fui-test-" + strings.ReplaceAll(k, ".", "-"), Value: components[k]})
	}
	return decls
}

func themeWithComponents(opts map[string]string) Theme {
	th := DefaultTheme()
	th.Components = opts
	return th
}

func assertStylePanics(t *testing.T, name string, fn func()) {
	t.Helper()
	defer func() {
		if recover() == nil {
			t.Errorf("%s: expected panic", name)
		}
	}()
	fn()
}

func TestComponentsGrammarInValidate(t *testing.T) {
	for _, k := range []string{"Density", "button.Treatment", ".density", "density.", "button..treatment", "button treatment", "button.treatment.two "} {
		if themeWithComponents(map[string]string{k: "compact"}).Validate() == nil {
			t.Errorf("bad key %q passed", k)
		}
	}
	for _, v := range []string{"Compact", "", "filled;}", "two words", "outline!"} {
		if themeWithComponents(map[string]string{"density": v}).Validate() == nil {
			t.Errorf("bad val %q passed", v)
		}
	}
	if err := themeWithComponents(map[string]string{"density": "compact", "button.treatment": "outline", "button.radius": "pill"}).Validate(); err != nil {
		t.Errorf("valid Components failed: %v", err)
	}
}

func TestComponentOptionsRootEmission(t *testing.T) {
	stageTestCompiler(t, echoCompiler)
	assertContainsStrings(t, "root floor", DefaultTheme().CSSCustomProperties(), "--fui-test-density: compact;")
	stageTestCompiler(t, echoCompiler)
	assertContainsStrings(t, "optionless scope", ThemeOverrideCSS("floor", Theme{}), "--fui-test-density: compact;", "--fui-test-button-treatment: outline;")
	stageTestCompiler(t, echoCompiler)
	scoped := ThemeOverrideCSS("partial", Theme{Components: map[string]string{"density": "comfy"}})
	assertContainsStrings(t, "partial scope", scoped, "--fui-test-density: comfy;", "--fui-test-button-treatment: outline;")
	if strings.Contains(scoped, "--fui-test-density: compact;") {
		t.Error("default overrode scope's own density")
	}
	stageTestCompiler(t, echoCompiler)
	css := themeWithComponents(map[string]string{"density": "comfy"}).CSSCustomProperties()
	assertContainsStrings(t, "root merged", css, ":root {\n  --fui-test-button-treatment: outline;\n  --fui-test-density: comfy;\n}")
	if strings.Contains(css, "--fui-test-density: compact;") {
		t.Error("default overrode theme's own density")
	}
}

func assertScopedBlock(t *testing.T, css, name, opener string) {
	t.Helper()
	_, rest, ok := strings.Cut(css, opener)
	if !ok {
		t.Fatalf("%s missing opener %q", name, opener)
	}
	body, _, ok := strings.Cut(rest, "\n}")
	if !ok || !strings.Contains(body, "--fui-test-button-treatment: outline;") {
		t.Errorf("%s block missing option:\n%s", name, body)
	}
	for _, alias := range []string{"--color-muted", "--color-surface-hover", "--color-border-subtle", "--color-border-hover", "--color-primary-hover", "--color-primary-foreground", "--color-ring", "--color-warn", "--color-warn-soft", "--color-warn-strong"} {
		if strings.Contains(css, alias+":") {
			t.Errorf("%s re-emits removed alias %s", name, alias)
		}
	}
}

func TestComponentOptionsScopedEmission(t *testing.T) {
	stageTestCompiler(t, echoCompiler)
	th := themeWithComponents(map[string]string{"button.treatment": "outline"})
	th.DarkColors = map[string]string{"background": "#0a0a0a"}
	ref := RegisterThemeOverride(th)
	css := ThemeOverrideCSS(ref.Hash(), th)
	assertScopedBlock(t, css, "light", ".cui-theme-"+ref.Hash()+" {\n")
	assertScopedBlock(t, css, "explicit dark", "\n[data-color-scheme=\"dark\"] .cui-theme-"+ref.Hash()+" {\n")
	assertScopedBlock(t, css, "media dark", "  :root:not([data-color-scheme=\"light\"]) .cui-theme-"+ref.Hash()+" {\n")
	assertScopedBlock(t, css, "nearest light", "  :root :scope .cui-theme-"+ref.Hash()+" {\n")
	assertContainsStrings(t, "dark token", css, "--color-background: #0a0a0a;")
}

func TestScopedThemeWithoutDarkPaletteStaysLight(t *testing.T) {
	stageTestCompiler(t, echoCompiler)
	th := themeWithComponents(nil)
	css := ThemeOverrideCSS(RegisterThemeOverride(th).Hash(), th)
	if strings.Contains(css, "data-color-scheme=\"dark\"") || strings.Contains(css, "prefers-color-scheme") {
		t.Errorf("light scope emitted dark blocks:\n%s", css)
	}
}

func TestComponentOptionsCompilerRegistrationRules(t *testing.T) {
	resetComponentOptionsForTest()
	t.Cleanup(resetComponentOptionsForTest)
	assertStylePanics(t, "nil compiler", func() { RegisterComponentOptionsCompiler(nil, testOptionDefaults) })
	assertStylePanics(t, "empty defaults", func() { RegisterComponentOptionsCompiler(echoCompiler, nil) })
	assertStylePanics(t, "bad defaults", func() { RegisterComponentOptionsCompiler(echoCompiler, map[string]string{"Density": "compact"}) })
	RegisterComponentOptionsCompiler(echoCompiler, testOptionDefaults)
	assertStylePanics(t, "second registration", func() { RegisterComponentOptionsCompiler(echoCompiler, testOptionDefaults) })
	_ = DefaultTheme().CSSCustomProperties()
	assertStylePanics(t, "late registration", func() { RegisterComponentOptionsCompiler(echoCompiler, testOptionDefaults) })
	resetComponentOptionsForTest()
	_ = DefaultTheme().CSSCustomProperties()
	assertStylePanics(t, "after emit with no compiler", func() { RegisterComponentOptionsCompiler(echoCompiler, testOptionDefaults) })
	resetComponentOptionsForTest()
	if strings.Contains(themeWithComponents(map[string]string{"density": "compact"}).CSSCustomProperties(), "--hui") {
		t.Error("options emitted with no compiler")
	}
}

func TestComponentCompilerInvalidDeclarationPanicsAtEmit(t *testing.T) {
	for _, tc := range []struct {
		name string
		decl Declaration
	}{
		{"no --", Declaration{Name: "fui-density", Value: "36px"}},
		{"space", Declaration{Name: "--hui density", Value: "36px"}},
		{"selector", Declaration{Name: "--x}body{", Value: "36px"}},
		{"empty", Declaration{Name: "--fui-density", Value: ""}},
		{"semicolon", Declaration{Name: "--fui-density", Value: "36px; color: red"}},
		{"brace", Declaration{Name: "--fui-density", Value: "36px}"}},
		{"markup", Declaration{Name: "--fui-density", Value: "36px<img>"}},
		{"url", Declaration{Name: "--fui-density", Value: "url(https://attacker/x)"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assertStylePanics(t, tc.name, func() {
				stageTestCompiler(t, func(map[string]string) []Declaration { return []Declaration{tc.decl} })
				_ = themeWithComponents(map[string]string{"density": "compact"}).CSSCustomProperties()
			})
		})
	}
	stageTestCompiler(t, func(map[string]string) []Declaration {
		return []Declaration{{Name: "--fui-ok", Value: "color-mix(in srgb, var(--color-primary) 85%, transparent)"}}
	})
	assertContainsStrings(t, "legit decl", themeWithComponents(map[string]string{"density": "compact"}).CSSCustomProperties(), "--fui-ok: color-mix(in srgb, var(--color-primary) 85%, transparent);")
}

func TestThemeHashSeparatesComponentOptions(t *testing.T) {
	stageTestCompiler(t, echoCompiler)
	base := themeWithComponents(map[string]string{"button.treatment": "filled"})
	outline := themeWithComponents(map[string]string{"button.treatment": "outline"})
	if ThemeHash(base) == ThemeHash(outline) || ThemeHash(base) != ThemeHash(themeWithComponents(map[string]string{"button.treatment": "filled"})) {
		t.Error("ThemeHash failed to separate/match component options")
	}
}

func TestThemeHashSeparatesOptionsWithoutCompiler(t *testing.T) {
	resetComponentOptionsForTest()
	t.Cleanup(resetComponentOptionsForTest)
	base := themeWithComponents(map[string]string{"button.treatment": "filled"})
	outline := themeWithComponents(map[string]string{"button.treatment": "outline"})
	if ThemeHash(base) == ThemeHash(outline) || ThemeHash(base) != ThemeHash(themeWithComponents(map[string]string{"button.treatment": "filled"})) {
		t.Error("ThemeHash without compiler failed")
	}
}

func TestComponentsTokenMapRoundTrip(t *testing.T) {
	stageTestCompiler(t, echoCompiler)
	th := themeWithComponents(map[string]string{"density": "compact", "button.treatment": "outline", "button.radius": "square"})
	th.DarkColors = map[string]string{"background": "#0a0a0a"}
	tokens := ThemeToTokens(th)
	reApplied, err := ApplyTokens(DefaultTheme(), tokens)
	if err != nil || tokens["component.button.treatment"] != "outline" || !maps.Equal(reApplied.Components, th.Components) || ThemeHash(reApplied) != ThemeHash(th) {
		t.Fatalf("round-trip failed: err=%v", err)
	}
	if _, err := ApplyTokens(DefaultTheme(), map[string]string{"component.density": "Compact"}); err == nil {
		t.Error("uppercase value accepted")
	}
	if _, err := ApplyTokens(DefaultTheme(), map[string]string{"component.Density": "compact"}); err == nil {
		t.Error("uppercase key accepted")
	}
}

func TestRegisterThemeOverrideClonesComponents(t *testing.T) {
	stageTestCompiler(t, echoCompiler)
	shared, sharedDark := map[string]string{"density": "compact"}, map[string]string{"background": "#0a0a0a"}
	th := themeWithComponents(shared)
	th.DarkColors = sharedDark
	ref := RegisterThemeOverride(th)
	before := ThemeOverrideCSS(ref.Hash(), AllThemeOverrides()[ref.Hash()])
	shared["density"] = "comfortable"
	if ThemeOverrideCSS(ref.Hash(), AllThemeOverrides()[ref.Hash()]) != before {
		t.Error("caller map mutation leaked")
	}
	ret := AllThemeOverrides()[ref.Hash()]
	ret.Components["density"], ret.DarkColors["background"] = "comfortable", "#ffffff"
	if ThemeOverrideCSS(ref.Hash(), AllThemeOverrides()[ref.Hash()]) != before {
		t.Error("snapshot map mutation leaked")
	}
}

func TestApplyTokensDoesNotShareComponentsMap(t *testing.T) {
	base := themeWithComponents(map[string]string{"density": "compact"})
	applied, err := ApplyTokens(base, map[string]string{"component.density": "comfortable"})
	if err != nil || applied.Components["density"] != "comfortable" || base.Components["density"] != "compact" {
		t.Fatalf("ApplyTokens shared Components map: err=%v", err)
	}
}

func TestRegisterThemeOverrideIdempotent(t *testing.T) {
	th := DefaultTheme()
	th.Colors.Primary = Color{Name: "primary", Value: "#FF0000"}
	a, b := RegisterThemeOverride(th), RegisterThemeOverride(th)
	if a.Hash() != b.Hash() || a.Class() != b.Class() || !strings.HasPrefix(a.Class(), "cui-theme-") {
		t.Errorf("idempotency failed: %q vs %q", a.Class(), b.Class())
	}
}

func TestThemeOverrideCSSWrapsInClass(t *testing.T) {
	th := DefaultTheme()
	th.Colors.Primary = Color{Name: "primary", Value: "#FF00FF"}
	ref := RegisterThemeOverride(th)
	assertContainsStrings(t, "override", ThemeOverrideCSS(ref.Hash(), th), ".cui-theme-"+ref.Hash()+" {", "--color-primary: #FF00FF;")
}

func TestThemeOverrideCSSMatchesRootElement(t *testing.T) {
	th := DefaultTheme()
	th.Colors.Primary = Color{Name: "primary", Value: "#00AA00"}
	th.DarkColors = map[string]string{"primary": "#AAFFAA"}
	ref := RegisterThemeOverride(th)
	c := ".cui-theme-" + ref.Hash()
	assertContainsStrings(t, "root selectors", ThemeOverrideCSS(ref.Hash(), th),
		":root"+c+",\n"+c+" {\n",
		"\n[data-color-scheme=\"dark\"]:root"+c+",\n[data-color-scheme=\"dark\"] "+c+" {\n",
		"  :root"+c+":not([data-color-scheme=\"light\"]),\n  :root:not([data-color-scheme=\"light\"]) "+c+" {\n")
}

func TestRegisterThemeOverrideDoesNotHash(t *testing.T) {
	resetComponentOptionsForTest()
	t.Cleanup(resetComponentOptionsForTest)
	th := themeWithComponents(map[string]string{"density": "compact"})
	th.DarkColors = map[string]string{"background": "#0a0a0a"}
	ref := RegisterThemeOverride(th)
	if componentOptionsFrozenForTest() {
		t.Fatal("RegisterThemeOverride froze compiler hook")
	}
	RegisterComponentOptionsCompiler(echoCompiler, testOptionDefaults)
	if !strings.HasPrefix(ref.Class(), "cui-theme-") || componentOptionsFrozenForTest() {
		t.Fatal("Class() froze compiler hook or bad prefix")
	}
	css := ThemeOverrideCSS(ref.Hash(), AllThemeOverrides()[ref.Hash()])
	if !strings.Contains(css, "--fui-test-density: compact;") || !componentOptionsFrozenForTest() {
		t.Fatal("override emission did not compile options or freeze hook")
	}
}

func TestAllThemeOverridesCSSDeterministic(t *testing.T) {
	for _, hex := range []string{"#AAAAAA", "#BBBBBB"} {
		th := DefaultTheme()
		th.Colors.Primary = Color{Name: "primary", Value: hex}
		_ = RegisterThemeOverride(th)
	}
	same := DefaultTheme()
	same.Colors.Primary = Color{Name: "primary", Value: "#BBBBBB"}
	same.Components = map[string]string{"density": "compact"}
	_ = RegisterThemeOverride(same)
	first := AllThemeOverridesCSS()
	for i := range 20 {
		if AllThemeOverridesCSS() != first {
			t.Fatalf("non-deterministic at %d", i)
		}
	}
}

func TestThemeOverridesLineUpForGzip(t *testing.T) {
	var pairs [][2]ThemeRef
	for i := range 8 {
		th := DefaultTheme()
		th.Colors.Accent.Value = fmt.Sprintf("#12%02d56", i)
		th.DarkColors = map[string]string{"border": "#111111", "border-strong": "#222222", "text": "#eeeeee"}
		twin := th.Clone()
		twin.DarkColors["text"] = "#dddddd"
		pairs = append(pairs, [2]ThemeRef{RegisterThemeOverride(th), RegisterThemeOverride(twin)})
	}
	css := AllThemeOverridesCSS()
	place := map[string]int{}
	for i, m := range regexp.MustCompile(`(?m)^:root\.(cui-theme-[0-9a-f]+),$`).FindAllStringSubmatch(css, -1) {
		place[m[1]] = i
	}
	for i, p := range pairs {
		if d := place[p[0].Class()] - place[p[1].Class()]; d != 1 && d != -1 {
			t.Errorf("pair %d not adjacent: %d vs %d", i, place[p[0].Class()], place[p[1].Class()])
		}
	}
	base, rest, _ := strings.Cut(ThemeOverrideCSS("x", AllThemeOverrides()[pairs[0][0].Hash()]), "}")
	_, light, _ := strings.Cut(rest, "@scope")
	re := regexp.MustCompile(`--color-(?:border|border-strong|text):`)
	if b, l := re.FindAllString(base, -1), re.FindAllString(light, -1); len(b) != 3 || !slices.Equal(b, l) {
		t.Errorf("token order mismatch: %v vs %v", l, b)
	}
}

func TestZeroThemeRefPanicsWithAReason(t *testing.T) {
	defer func() {
		if msg, _ := recover().(string); !strings.Contains(msg, "RegisterThemeOverride") {
			t.Fatalf("panic = %q, want RegisterThemeOverride", msg)
		}
	}()
	_ = ThemeRef{}.Class()
}

func TestFontSlug(t *testing.T) {
	for family, want := range map[string]string{
		"Bricolage Grotesque": "bricolage-grotesque", "IBM Plex Mono": "ibm-plex-mono", "Inter": "inter",
		"  Space  Grotesk  ": "space-grotesk", "Noto Sans JP": "noto-sans-jp", "Source Sans 3": "source-sans-3", "": "",
	} {
		if got := FontSlug(family); got != want {
			t.Errorf("FontSlug(%q) = %q, want %q", family, got, want)
		}
	}
}

func TestFontFaceCSSDefaults(t *testing.T) {
	assertContainsStrings(t, "font defaults", FontFaceCSS("", WebFont{Family: "Bricolage Grotesque"}),
		"font-family: 'Bricolage Grotesque'", "font-style: normal", "font-weight: 400 700",
		"font-display: swap", "url('/fonts/bricolage-grotesque.woff2') format('woff2')")
}

func TestFontFaceCSSOverrides(t *testing.T) {
	css := FontFaceCSS("/static/f/", WebFont{Family: "Inter", File: "inter-var", Weight: "300", Style: "italic", Display: "block"})
	assertContainsStrings(t, "font overrides", css, "font-style: italic", "font-weight: 300", "font-display: block", "url('/static/f/inter-var.woff2')")
	if strings.Contains(css, "//") {
		t.Errorf("doubled slash in %s", css)
	}
}

func TestFontFaceCSSDeduplicatesAndSkipsBlanks(t *testing.T) {
	css := FontFaceCSS("", WebFont{Family: "Inter"}, WebFont{Family: ""}, WebFont{Family: "Inter", Weight: "900"}, WebFont{Family: "Mono"})
	if strings.Count(css, "@font-face") != 2 || strings.Contains(css, "900") {
		t.Fatalf("dedup failed:\n%s", css)
	}
}

func TestFontFaceCSSEmptyInput(t *testing.T) {
	if got := FontFaceCSS(""); got != "" {
		t.Errorf("empty input = %q", got)
	}
}

func TestFontFamilies(t *testing.T) {
	fonts := []WebFont{{Family: "Zeta"}, {Family: ""}, {Family: "Alpha"}, {Family: "Zeta"}}
	if !slices.Equal(FontFamilies(fonts...), []string{"Zeta", "Alpha"}) || !slices.Equal(SortedFontFamilies(fonts...), []string{"Alpha", "Zeta"}) {
		t.Error("FontFamilies/SortedFontFamilies mismatch")
	}
}

func TestFontFaceCSSFallbackFace(t *testing.T) {
	f := WebFont{Family: "Hanken Grotesk", Fallback: FontFallback{Local: "Arial", SizeAdjust: "98.5%", AscentOverride: "102%", DescentOverride: "29%; color: red", LineGapOverride: "0%"}}
	css := FontFaceCSS("", f)
	assertContainsStrings(t, "fallback", css, "@font-face { font-family: 'Hanken Grotesk Fallback'; src: local('Arial'); size-adjust: 98.5%; ascent-override: 102%; line-gap-override: 0%; }")
	if strings.Contains(css, "descent-override") || strings.Contains(css, "red") || f.FallbackFamily() != "Hanken Grotesk Fallback" || strings.Contains(FontFaceCSS("", WebFont{Family: "Inter"}), "Fallback") {
		t.Errorf("fallback validation failed:\n%s", css)
	}
}

func TestFontURLMatchesTheFaceRule(t *testing.T) {
	f := WebFont{Family: "Bricolage Grotesque"}
	u := FontURL("/assets/fonts/", f)
	if u != "/assets/fonts/bricolage-grotesque.woff2" || !strings.Contains(FontFaceCSS("/assets/fonts/", f), "url('"+u+"')") {
		t.Fatalf("FontURL mismatch: %q", u)
	}
}

func TestFontFaceCSSRejectsDeclarationBreakers(t *testing.T) {
	for _, h := range []struct {
		name string
		font WebFont
		dir  string
	}{
		{"family quote", WebFont{Family: `Inter';} *{color:red}`}, ""},
		{"family close", WebFont{Family: "Inter}"}, ""},
		{"family decl", WebFont{Family: "Inter;x:y"}, ""},
		{"file url", WebFont{Family: "Inter", File: `inter') format('woff2');} *{background:red}`}, ""},
		{"style decl", WebFont{Family: "Inter", Style: "normal; } *{x:y"}, ""},
		{"weight close", WebFont{Family: "Inter", Weight: "400}"}, ""},
		{"display", WebFont{Family: "Inter", Display: "swap'} *{x:y"}, ""},
		{"dir prefix", WebFont{Family: "Inter"}, "/f';} *{x:y"},
	} {
		css := FontFaceCSS(h.dir, h.font)
		if strings.Count(css, "{") != 1 || strings.Count(css, "}") != 1 || strings.Count(css, ";") != 5 {
			t.Errorf("SECURITY: [fontface-css] %s broke out:\n%s", h.name, css)
		}
	}
	if ok := FontFaceCSS("", WebFont{Family: "Bricolage Grotesque"}); strings.Count(ok, "{") != 1 || strings.Count(ok, "}") != 1 || !strings.Contains(ok, "font-family: 'Bricolage Grotesque'") {
		t.Errorf("legitimate font broken: %s", ok)
	}
}

func TestOverlayPrimitivesMixInOklabAndExposeBackdropBlur(t *testing.T) {
	css := OverlayBackdropCSS("  ")
	assertContainsStrings(t, "backdrop", css, "color-mix(in oklab,", "-webkit-backdrop-filter: blur(", "backdrop-filter: blur(")
	if strings.Contains(css, "in srgb") {
		t.Error("OverlayBackdropCSS mixed in srgb")
	}
}

func TestOverlayEdgeDrawerDirectionsAndGuard(t *testing.T) {
	assertContainsStrings(t, "end drawer", OverlayEdgeDrawerCSS("  ", "end", ""),
		"border-inline-start:", "border-start-start-radius:", "border-end-start-radius:", "overscroll-behavior: contain;")
	assertContainsStrings(t, "start drawer", OverlayEdgeDrawerCSS("  ", "start", "min(85vw, 360px)"),
		"inline-size: min(85vw, 360px);", "border-inline-end:", "border-start-end-radius:", "border-end-end-radius:")
	assertStylePanics(t, "invalid edge", func() { _ = OverlayEdgeDrawerProps("top", "") })
}

func TestOverlayBottomSheetCSS(t *testing.T) {
	assertContainsStrings(t, "bottom sheet", OverlayBottomSheetCSS("  ", "75dvh"),
		"border-block-start:", "border-start-start-radius:", "border-start-end-radius:", "max-block-size: 75dvh;", "overscroll-behavior: contain;")
}

func assertNoForbiddenCSS(t *testing.T, surface, class, css string) {
	t.Helper()
	for _, bad := range []string{"url(//evil", "url(https://evil", ";}@", "} *{", "}*{"} {
		if strings.Contains(css, bad) {
			t.Errorf("SECURITY: [pat-css-classname] %s(%q) leaked %q:\n%s", surface, class, bad, css)
		}
	}
}

func TestClassNameRedSelectorBreakout(t *testing.T) {
	for _, class := range []string{
		`text-lg{position:fixed;top:0;left:0;right:0;bottom:0;background:url(//evil/x)}x`,
		`bg-red{color:red}div`,
		`w-4;}@media print{*{display:none}}`,
		`font-bold;}*{background:url(https://evil.example/x)}`,
	} {
		assertNoForbiddenCSS(t, "GenerateUtilityCSS", class, GenerateUtilityCSS([]string{class}, DefaultTheme()))
		assertNoForbiddenCSS(t, "GenerateChunk", class, NewCSSExtractor(DefaultTheme()).GenerateChunk(`<div class="`+class+`">x</div>`))
	}
	assertContainsStrings(t, "bg-red control", GenerateUtilityCSS([]string{"bg-red"}, DefaultTheme()), "background-color: var(--color-red)")
}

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
	for _, sel := range []string{"body", "html", ":root", "*", "::backdrop", "::view-transition-old(*)", "@media print"} {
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
	if n := ContributedCount(); n != 2 {
		t.Errorf("ContributedCount = %d, want 2", n)
	}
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
	if n := ContributedCount(); n != 0 {
		t.Errorf("a nil contribution was counted: %d", n)
	}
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

func TestComponentSheetNameTransitionAndNestedRefusal(t *testing.T) {
	ss := NewComponentSheet("modal", DefaultTheme())
	ss.Transition("opacity 1s")
	ss.Rule(".a /* x, .b").Transition("opacity {durations.fast}", "color 1s").End()
	got, err := ss.Build()
	if err != nil || ss.Name() != "modal" {
		t.Fatalf("Build err=%v name=%q", err, ss.Name())
	}
	if want := `[data-cui-comp="modal"] .a /* x, .b {`; !strings.Contains(got, want) || strings.Count(got, "transition:") != 1 ||
		!strings.Contains(got, "transition: opacity var(--duration-fast), color 1s;") {
		t.Errorf("want one rule %q with the joined transition, got:\n%s", want, got)
	}
	nested := NewComponentSheet("modal", DefaultTheme())
	nested.Rule(".x").Set("color", "red").Media("(min-width: 1px)", func(in *ComponentSheet) { in.Rule("body").Set("margin", "0").End() }).End()
	if _, err := nested.Build(); !errors.Is(err, ErrUnscopable) {
		t.Errorf("document selector inside a media block: got %v, want ErrUnscopable", err)
	}
}

func TestBelowMDFallsBackToDefaultBreakpoint(t *testing.T) {
	th := DefaultTheme()
	th.Breakpoints.MD.Value = 1000
	if got, zero := BelowMD(th), BelowMD(Theme{}); got != "(max-width: 999.98px)" || zero != BelowMD(DefaultTheme()) || zero == got {
		t.Errorf("BelowMD = %q, zero theme = %q", got, zero)
	}
}

func TestValidateRunsTheComponentCompiler(t *testing.T) {
	stageTestCompiler(t, func(m map[string]string) []Declaration {
		if m["density"] == "roomy" {
			panic("density takes compact or cozy")
		}
		return nil
	})
	if err := themeWithComponents(map[string]string{"density": "compact"}).Validate(); err != nil {
		t.Fatalf("a value the compiler accepts failed Validate: %v", err)
	}
	err := themeWithComponents(map[string]string{"density": "roomy"}).Validate()
	if err == nil || err.Error() != "theme: Components: density takes compact or cozy" {
		t.Errorf("a panicking compiler should fail Validate with its message, got %v", err)
	}
}

func TestWebFontDeclaredAndPercentGrammar(t *testing.T) {
	hostile := WebFont{Family: "Inter';} *{color:red}"}
	if (WebFont{}).Declared() || !hostile.Declared() || (WebFont{Family: "Inter"}).FaceFamily() != "Inter" ||
		!strings.Contains(FontFaceCSS("", hostile), "font-family: '"+hostile.FaceFamily()+"';") {
		t.Errorf("Declared/FaceFamily disagree with FontFaceCSS: %q", hostile.FaceFamily())
	}
	for v, want := range map[string]bool{"98.5%": true, "0%": true, "%": false, "5": false, ".5%": false, "5.%": false, "1.2.3%": false, "1a%": false} {
		if isPercent(v) != want {
			t.Errorf("isPercent(%q) = %v, want %v", v, !want, want)
		}
	}
}

func TestOverlayPropsDefaultsAndOverrides(t *testing.T) {
	if got := OverlayBackdropProps("red"); !slices.Equal(got[:2], []string{"background", "red"}) {
		t.Errorf("backdrop override = %v", got[:2])
	}
	if got := OverlayBackdropProps(""); got[1] != OverlayScrim {
		t.Errorf("empty backdrop override should keep the scrim, got %q", got[1])
	}
	if css := OverlayBottomSheetCSS("", ""); !strings.Contains(css, "max-block-size: 85dvh;") {
		t.Errorf("bottom sheet default height missing:\n%s", css)
	}
}
