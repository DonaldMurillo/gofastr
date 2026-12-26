package style

import (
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
