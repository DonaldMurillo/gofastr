package style_test

import (
	"fmt"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/style"
	uitheme "github.com/DonaldMurillo/gofastr/framework/ui/theme"
)

type brandTokens struct {
	BrandGlow style.Color
	HeroGap   style.Size
	Display   style.FontWeight
}

func brand() brandTokens {
	return brandTokens{
		BrandGlow: style.Color{Value: "#FF7A00"},
		HeroGap:   style.Size{Value: "clamp(2rem, 6vw, 5rem)"},
		Display:   style.FontWeight{Value: 800},
	}
}

type glowTokens struct{ Glow style.Color }
type nestedBrandTokens struct{ Accent *glowTokens }
type darkBrand struct{ BrandGlow style.Color }

func (darkBrand) DarkTokens() map[string]string { return map[string]string{"brand-glow": "#FFB066"} }

type strayDark struct{ Ink style.Color }

func (strayDark) DarkTokens() map[string]string { return map[string]string{"nope": "#fff"} }

type badDark struct{ Ink style.Color }

func (badDark) DarkTokens() map[string]string { return map[string]string{"ink": "red;} body{"} }

type aliasA struct{ AliasOne style.Color }
type aliasB struct{ AliasTwo style.Color }
type aliasC struct{ AliasThree style.Color }
type aliasLeft struct{ AliasLeft style.Color }
type aliasRight struct{ AliasRight style.Color }

func panicText(t *testing.T, fn func()) (msg string) {
	t.Helper()
	defer func() {
		if r := recover(); r != nil {
			msg = strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(fmt.Sprint(r), "\n", " "), "  ", " "))
		}
	}()
	fn()
	return ""
}

func assertRoundTripHash(t *testing.T, base style.Theme) {
	t.Helper()
	want := style.ThemeHash(base)
	tokens := style.ThemeToTokens(base)
	if len(tokens) == 0 {
		t.Fatal("ThemeToTokens returned empty map")
	}
	reapplied, err := style.ApplyTokens(base, tokens)
	if err != nil {
		t.Fatalf("round-trip ApplyTokens: %v", err)
	}
	if got := style.ThemeHash(reapplied); got != want {
		t.Errorf("round-trip hash changed: %s vs %s", want, got)
	}
}

func TestApplyTokens_RoundTrip_DefaultTheme(t *testing.T) {
	assertRoundTripHash(t, style.DefaultTheme())
}

func TestApplyTokens_RoundTrip_FrameworkTheme(t *testing.T) {
	assertRoundTripHash(t, uitheme.Default())
}

func TestThemeToTokens_Deterministic(t *testing.T) {
	base := uitheme.Default()
	first := style.ThemeToTokens(base)
	for i := range 30 {
		if !maps.Equal(first, style.ThemeToTokens(base)) {
			t.Fatalf("ThemeToTokens non-deterministic at %d", i)
		}
	}
}

func TestThemeToTokens_KeysMatchCSSVarNames(t *testing.T) {
	base := style.DefaultTheme()
	tokens := style.ThemeToTokens(base)
	for _, key := range []string{
		"color-primary", "color-code-surface", "spacing-md", "radii-lg", "font-body",
		"breakpoint-md", "shadow-md", "z-modal", "duration-fast", "easing-spring",
		"text-base", "tk-kw", "spacing-touch-target",
	} {
		if _, ok := tokens[key]; !ok {
			t.Errorf("missing key %q", key)
		}
	}
	if tokens["color-primary"] != base.Colors.Primary.Value || tokens["spacing-md"] != "8px" || tokens["z-modal"] != "300" {
		t.Errorf("unexpected values: %q %q %q", tokens["color-primary"], tokens["spacing-md"], tokens["z-modal"])
	}
}

func TestThemeToTokens_DarkColorsKeyScheme(t *testing.T) {
	base := uitheme.Default()
	tokens := style.ThemeToTokens(base)
	if tokens["dark.color-primary"] != base.DarkColors["primary"] || tokens["color-primary"] == tokens["dark.color-primary"] {
		t.Errorf("dark.color-primary mismatch: light=%q dark=%q", tokens["color-primary"], tokens["dark.color-primary"])
	}
	for k := range tokens {
		if !strings.HasPrefix(k, "dark.") && !strings.HasPrefix(k, "component.") && strings.Contains(k, ".") {
			t.Errorf("unexpected dotted key %q", k)
		}
	}
	if tokens["component.density"] != "comfortable" {
		t.Errorf("component.density = %q, want comfortable", tokens["component.density"])
	}
}

func TestApplyTokens_TypeValidation(t *testing.T) {
	base := style.DefaultTheme()
	for _, c := range []struct{ key, valid, invalid string }{
		{"color-primary", "#00FF00", "not-a-color"},
		{"color-primary", "oklch(0.7 0.15 145)", "#12"},
		{"color-accent", "var(--color-primary)", "red green"},
		{"spacing-md", "10px", "abc"},
		{"spacing-md", "0px", "8"},
		{"radii-lg", "8px", "8px;"},
		{"breakpoint-md", "768px", "0px"},
		{"breakpoint-md", "768px", "768"},
		{"font-body", "'Inter', sans-serif", "font;--evil:1"},
		{"shadow-md", "0 4px 6px rgba(0,0,0,0.1)", "0;}"},
		{"z-modal", "100", "100px"},
		{"z-modal", "0", "abc"},
		{"duration-fast", "150ms", "fast"},
		{"duration-fast", "150ms", "0ms"},
		{"easing-spring", "cubic-bezier(0.34, 1.56, 0.64, 1)", "spring;}"},
		{"text-base", "1rem", "1rem;}"},
		{"tk-kw", "#C792EA", "#C792EA;}"},
		{"tk-pn", "var(--color-code-text)", "var(--x);--y:1"},
	} {
		if _, err := style.ApplyTokens(base, map[string]string{c.key: c.valid}); err != nil {
			t.Errorf("ApplyTokens(%q=%q) rejected: %v", c.key, c.valid, err)
		}
		if _, err := style.ApplyTokens(base, map[string]string{c.key: c.invalid}); err == nil {
			t.Errorf("ApplyTokens(%q=%q) accepted", c.key, c.invalid)
		}
	}
	if _, err := style.ApplyTokens(base, map[string]string{"spacing-md": "abcpx"}); err == nil {
		t.Error("a spacing value with a unit but no number was accepted")
	}
}

func TestApplyTokens_ColorGrammar(t *testing.T) {
	base := style.DefaultTheme()
	for _, v := range []string{
		"#FFF", "#FFFF", "#FF0000", "#FF0000FF", "rgb(0, 0, 0)", "rgba(0, 0, 0, 0.5)",
		"hsl(120, 100%, 50%)", "hsla(120, 100%, 50%, 0.25)", "oklch(0.7 0.15 145)", "oklab(0.5 -0.1 0.05)",
		"color-mix(in srgb, var(--color-primary) 85%, white)", "var(--color-primary)",
		"red", "transparent", "currentColor", "REBECCAPURPLE",
	} {
		if _, err := style.ApplyTokens(base, map[string]string{"color-primary": v}); err != nil {
			t.Errorf("color %q rejected: %v", v, err)
		}
	}
	for _, v := range []string{"", "not-a-color", "red more", "#GGG", "#12", "12345", "rgb()", "var()", "expression(alert(1))", "rgb(0,0,0", "red)", "rgb(0,0,0) rgb(1,1,1)"} {
		if _, err := style.ApplyTokens(base, map[string]string{"color-primary": v}); err == nil {
			t.Errorf("color %q accepted", v)
		}
	}
}

var cssDeclBreakerPayloads = []string{
	"red; --evil: green", "red } body { background: red", "red { display: none }",
	"red/* c */", "red*/", "red<x>", `red\27`, "red\nbody{display:none}", "red\r\nbody{}",
	"url(javascript:alert(1))", "url(data:text/html,<script>)", "#4F46E5;--evil:1}", "red; }</style><script>alert(1)</script>",
}

func TestApplyTokens_RejectsDeclarationBreakers(t *testing.T) {
	base := style.DefaultTheme()
	before := base.CSSCustomProperties()
	surfaces := []string{"color-primary", "font-body", "shadow-md", "easing-spring", "text-base", "tk-kw", "dark.color-primary", "dark.tk-kw"}
	for _, payload := range cssDeclBreakerPayloads {
		for _, key := range surfaces {
			if _, err := style.ApplyTokens(base, map[string]string{key: payload}); err == nil {
				t.Errorf("SECURITY: [injection] ApplyTokens accepted %q=%q", key, payload)
			}
			if base.CSSCustomProperties() != before || strings.Contains(before, payload) {
				t.Fatalf("SECURITY: [injection] base CSS mutated or contains %q", payload)
			}
		}
	}
}

func TestApplyTokens_UnknownKeyErrors(t *testing.T) {
	base := style.DefaultTheme()
	for _, key := range []string{"color-nonexistent", "spacing-huge", "random-key", "dark.color-imaginary", "dark.tk-imaginary", "dark.something", "primary", "--color-primary", "color-primary: red"} {
		if _, err := style.ApplyTokens(base, map[string]string{key: "#000000"}); err == nil {
			t.Errorf("ApplyTokens(%q) accepted unknown key", key)
		}
	}
}

func TestApplyTokens_SubsetLeavesOthersUntouched(t *testing.T) {
	base := style.DefaultTheme()
	pWas, sWas, mWas := base.Colors.Primary.Value, base.Colors.Secondary.Value, base.Spacing.MD.Value
	out, err := style.ApplyTokens(base, map[string]string{"color-primary": "#FF0000"})
	if err != nil {
		t.Fatal(err)
	}
	if out.Colors.Primary.Value != "#FF0000" || out.Colors.Secondary.Value != sWas || out.Spacing.MD.Value != mWas || base.Colors.Primary.Value != pWas {
		t.Fatal("subset apply mutated wrong fields")
	}
}

func TestApplyTokens_DoesNotMutateBaseDarkMaps(t *testing.T) {
	base := uitheme.Default()
	before := base.DarkColors["primary"]
	if _, err := style.ApplyTokens(base, map[string]string{"dark.color-primary": "#112233"}); err != nil {
		t.Fatal(err)
	}
	if base.DarkColors["primary"] != before {
		t.Error("ApplyTokens mutated base.DarkColors")
	}
}

func TestApplyTokens_DarkOverrideAcceptsValidRejectsInjection(t *testing.T) {
	base := uitheme.Default()
	out, err := style.ApplyTokens(base, map[string]string{"dark.color-primary": "#112233"})
	if err != nil || out.DarkColors["primary"] != "#112233" {
		t.Fatalf("valid dark override failed: err=%v val=%q", err, out.DarkColors["primary"])
	}
	for _, p := range []string{"red; }", "url(x)", "red{}"} {
		if _, err := style.ApplyTokens(base, map[string]string{"dark.color-primary": p}); err == nil {
			t.Errorf("dark.color-primary accepted %q", p)
		}
	}
	base.DarkColors = map[string]string{"ghost": "#000000"}
	if out, err = style.ApplyTokens(base, map[string]string{"dark.color-ghost": "#111111"}); err != nil || out.DarkColors["ghost"] != "#111111" {
		t.Errorf("a dark-only colour should stay overridable: err=%v val=%q", err, out.DarkColors["ghost"])
	}
}

func TestUnnamedTokensAreNotExposed(t *testing.T) {
	var th style.Theme
	th.Colors.Primary.Value, th.Spacing.MD.Value, th.Fonts.Body.Value = "#ffffff", 8, "Inter"
	tokens := style.ThemeToTokens(th)
	for k := range tokens {
		if strings.HasSuffix(k, "-") {
			t.Errorf("an unnamed token was emitted as %q", k)
		}
	}
	for key, val := range map[string]string{
		"color-primary": "#000000", "spacing-md": "8px", "radii-md": "4px", "font-body": "Inter", "breakpoint-md": "768px",
		"shadow-md": "none", "z-modal": "10", "duration-fast": "150ms", "easing-spring": "ease", "text-base": "1rem",
		"size-page-width": "60rem", "font-weight-bold": "700", "tk-kw": "#C792EA",
	} {
		if _, ok := tokens[key]; ok {
			t.Errorf("%s exposed by a theme whose tokens have no names", key)
		}
		if _, err := style.ApplyTokens(th, map[string]string{key: val}); err == nil || !strings.Contains(err.Error(), "unknown token") {
			t.Errorf("ApplyTokens(%s) on an unnamed theme = %v, want unknown token", key, err)
		}
	}
}

func TestDarkCodeTakesLightGrammar(t *testing.T) {
	base := style.DefaultTheme()
	if _, err := style.ApplyTokens(base, map[string]string{"tk-kw": "inherit"}); err != nil {
		t.Fatal(err)
	}
	got, err := style.ApplyTokens(base, map[string]string{"dark.tk-kw": "inherit"})
	if err != nil || got.DarkCode["kw"] != "inherit" {
		t.Fatalf("dark.tk-kw failed: err=%v val=%q", err, got.DarkCode["kw"])
	}
	tokens := style.ThemeToTokens(got)
	back, err := style.ApplyTokens(base, tokens)
	if err != nil || tokens["dark.tk-kw"] != "inherit" || back.DarkCode["kw"] != "inherit" {
		t.Fatalf("round-trip failed: err=%v", err)
	}
}

func TestDeclBreakerIsCaseInsensitive(t *testing.T) {
	base := style.DefaultTheme()
	for _, v := range []string{"0 0 0 Url(https://attacker/x)", "0 0 0 URL(https://attacker/x)", "0 0 0 uRl(https://attacker/x)", "0 0 0 url(https://attacker/x)"} {
		if _, err := style.ApplyTokens(base, map[string]string{"shadow-md": v}); err == nil {
			t.Errorf("ACCEPTED %q", v)
		}
	}
	for _, v := range []string{"0 1px 3px rgba(0,0,0,0.12)", "none", "0 0 0 1px var(--color-border)"} {
		if _, err := style.ApplyTokens(base, map[string]string{"shadow-md": v}); err != nil {
			t.Errorf("REJECTED %q: %v", v, err)
		}
	}
}

func TestColor_RejectsTrailingCallAndResourceFunctions(t *testing.T) {
	base := style.DefaultTheme()
	for _, v := range []string{
		"rgb(0 0 0) URL(https://attacker.example/pixel)",
		"rgb(0 0 0) url(https://attacker.example/pixel)",
		"oklch(62% 0.19 264) image-set('https://attacker.example/x' 1x)",
		`var(--missing, image-set("https://attacker.example/pixel" 1x))`,
		`var(--missing, -webkit-image-set("https://attacker.example/x" 1x))`,
		`var(--missing, cross-fade(url(https://attacker.example/x), red))`,
		`var(--missing, element(#attacker))`,
		`var(--missing, paint(evil))`,
		`var(--missing, src("https://attacker.example/x"))`,
		`color-mix(in srgb, var(--x, image-set("https://attacker.example/x" 1x)) 50%, red)`,
		"rgb(0 0 0) Url(https://attacker.example/x)",
		"RGB(0 0 0) IMAGE-SET('https://attacker.example/x' 1x)",
	} {
		out, err := style.ApplyTokens(base, map[string]string{"color-primary": v})
		if err == nil || strings.Contains(strings.ToLower(out.CSSCustomProperties()), "attacker.example") {
			t.Errorf("hostile color %q not rejected cleanly", v)
		}
	}
}

func TestColor_AcceptsLegitimateValues(t *testing.T) {
	base := style.DefaultTheme()
	for _, v := range []string{
		"#fff", "#ffff", "#4F46E5", "#4F46E5CC", "rgb(79 70 229)", "rgba(79, 70, 229, 0.5)",
		"hsl(243 75% 59%)", "hsla(243, 75%, 59%, 0.5)", "oklch(62% 0.19 264)", "oklab(0.62 -0.1 0.2)",
		"color-mix(in srgb, var(--color-primary) 15%, transparent)",
		"color-mix(in oklch, oklch(62% 0.19 264) 50%, white)",
		"var(--color-primary)", "var(--color-primary, #4F46E5)",
		"var(--color-primary, color-mix(in srgb, red 50%, blue))",
		"rgb(calc(10 * 2) 70 229)", "transparent", "currentColor", "rebeccapurple", "RED",
	} {
		if _, err := style.ApplyTokens(base, map[string]string{"color-primary": v}); err != nil {
			t.Errorf("REJECTED %q: %v", v, err)
		}
	}
}

func TestExtendEmitsAppTokens(t *testing.T) {
	css := style.DefaultTheme().Extend(brand()).CSSCustomProperties()
	for _, decl := range []string{"--color-brand-glow: #FF7A00;", "--size-hero-gap: clamp(2rem, 6vw, 5rem);", "--font-weight-display: 800;", "--color-primary: #18181B;"} {
		if !strings.Contains(css, decl) {
			t.Errorf(":root missing %q", decl)
		}
	}
}

func TestExtendAcceptsPointer(t *testing.T) {
	b := brand()
	if !strings.Contains(style.DefaultTheme().Extend(&b).CSSCustomProperties(), "--color-brand-glow: #FF7A00;") {
		t.Error("pointer extension failed")
	}
}

func TestExtendCopiesItsInputs(t *testing.T) {
	base, b := style.DefaultTheme(), brand()
	ext := base.Extend(&b)
	b.BrandGlow.Value = "#000000"
	if !strings.Contains(ext.CSSCustomProperties(), "--color-brand-glow: #FF7A00;") || strings.Contains(base.CSSCustomProperties(), "brand-glow") {
		t.Error("Extend aliased input or mutated receiver")
	}
}

func TestApplyTokensNestedPointerStaysIsolated(t *testing.T) {
	base := style.DefaultTheme().Extend(nestedBrandTokens{Accent: &glowTokens{Glow: style.Color{Value: "#111111"}}})
	if _, err := style.ApplyTokens(base, map[string]string{"color-glow": "#222222"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(base.CSSCustomProperties(), "--color-glow: #111111;") {
		t.Error("ApplyTokens mutated nested pointer")
	}
}

func TestExtendCopiesNestedPointers(t *testing.T) {
	in := nestedBrandTokens{Accent: &glowTokens{Glow: style.Color{Value: "#111111"}}}
	ext := style.DefaultTheme().Extend(in)
	in.Accent.Glow.Value = "#000000"
	if !strings.Contains(ext.CSSCustomProperties(), "--color-glow: #111111;") {
		t.Error("Extend aliased nested pointer")
	}
}

func TestExtendCollisionWithBuiltIn(t *testing.T) {
	msg := panicText(t, func() { style.DefaultTheme().Extend(struct{ Primary style.Color }{style.Color{Value: "#000"}}) })
	for _, want := range []string{"--color-primary", "Theme.Colors.Primary", "Primary"} {
		if !strings.Contains(msg, want) {
			t.Errorf("panic %q missing %q", msg, want)
		}
	}
}

func TestExtendCollisionAcrossExtensions(t *testing.T) {
	msg := panicText(t, func() {
		style.DefaultTheme().Extend(brand()).Extend(struct{ HeroGap style.Size }{style.Size{Value: "1rem"}})
	})
	if !strings.Contains(msg, "--size-hero-gap") || !strings.Contains(msg, "brandTokens") {
		t.Errorf("panic %q missing key/owner", msg)
	}
}

func TestOptionalTokenDefaultsCountAsCollisions(t *testing.T) {
	th := style.DefaultTheme()
	th.Strokes.Thin = style.Stroke{}
	extra := &struct{ Thin style.Stroke }{style.Stroke{Name: "thin", Value: "3px"}}
	if !strings.Contains(th.CSSCustomProperties(), "--stroke-thin:") {
		t.Fatal("default --stroke-thin not emitted")
	}
	if msg := panicText(t, func() { th.Extend(extra) }); !strings.Contains(msg, "--stroke-thin") || !strings.Contains(msg, "Theme.Strokes.Thin") {
		t.Fatalf("Extend collision = %q", msg)
	}
	th.Extensions = []any{extra}
	if err := th.Validate(); err == nil || !strings.Contains(err.Error(), "--stroke-thin") {
		t.Fatalf("Validate collision = %v", err)
	}
}

func TestExtendRefusesNonTokenInput(t *testing.T) {
	for name, in := range map[string]any{"string": "brand", "no tokens": struct{ N int }{1}, "nil": nil} {
		if panicText(t, func() { style.DefaultTheme().Extend(in) }) == "" {
			t.Errorf("%s accepted", name)
		}
	}
}

func TestExtendJoinsTheTokenMap(t *testing.T) {
	base := style.DefaultTheme().Extend(brand())
	if tokens := style.ThemeToTokens(base); tokens["size-hero-gap"] != "clamp(2rem, 6vw, 5rem)" || tokens["font-weight-display"] != "800" {
		t.Fatalf("app tokens missing: %v", tokens["size-hero-gap"])
	}
	got, err := style.ApplyTokens(base, map[string]string{"size-hero-gap": "4rem", "dark.color-brand-glow": "#FFB066"})
	if err != nil {
		t.Fatal(err)
	}
	css := got.CSSCustomProperties()
	if !strings.Contains(css, "--size-hero-gap: 4rem;") || !strings.Contains(css, "--color-brand-glow: #FFB066;") ||
		!strings.Contains(base.CSSCustomProperties(), "--size-hero-gap: clamp(2rem, 6vw, 5rem);") {
		t.Error("ApplyTokens on extended theme failed")
	}
	if _, err := style.ApplyTokens(base, map[string]string{"size-hero-gap": "huge"}); err == nil {
		t.Error("Size token accepted bare word")
	}
}

func TestExtendChangesThemeHash(t *testing.T) {
	plain, b2 := style.DefaultTheme(), brand()
	a := plain.Extend(brand())
	b2.HeroGap.Value = "3rem"
	b := plain.Extend(b2)
	if style.ThemeHash(plain) == style.ThemeHash(a) || style.ThemeHash(a) == style.ThemeHash(b) {
		t.Error("hash did not change")
	}
}

func TestExtendValidates(t *testing.T) {
	if err := style.DefaultTheme().Extend(brand()).Validate(); err != nil {
		t.Fatalf("extended default theme failed Validate: %v", err)
	}
	bad := brand()
	bad.HeroGap.Value = ""
	if err := style.DefaultTheme().Extend(bad).Validate(); err == nil || !strings.Contains(err.Error(), "HeroGap") {
		t.Errorf("empty app token not refused: %v", err)
	}
}

func TestValidateRefusesDuplicateKeys(t *testing.T) {
	th := style.DefaultTheme()
	th.Extensions = []any{&struct{ Primary style.Color }{style.Color{Name: "primary", Value: "#000"}}}
	if err := th.Validate(); err == nil || !strings.Contains(err.Error(), "--color-primary") {
		t.Errorf("duplicate key not refused: %v", err)
	}
}

func TestValidateRefusesUnusableExtensions(t *testing.T) {
	for name, ext := range map[string]any{"nil pointer": (*glowTokens)(nil), "nil": nil, "not a struct": 7} {
		th := style.DefaultTheme()
		th.Extensions = []any{&glowTokens{Glow: style.Color{Name: "glow", Value: "#123456"}}, ext}
		if err := th.Validate(); err == nil || !strings.Contains(err.Error(), "Theme.Extensions[1]") {
			t.Errorf("%s: Validate = %v, want an error naming Theme.Extensions[1]", name, err)
			if got := panicText(t, func() { _, _ = style.ApplyTokens(th, nil) }); got != "" {
				t.Errorf("%s: ApplyTokens panicked on a theme Validate accepted: %s", name, got)
			}
		}
	}
}

func TestExtendReachesScopedThemes(t *testing.T) {
	if !strings.Contains(style.ThemeOverrideCSS("x", style.DefaultTheme().Extend(brand())), "--color-brand-glow: #FF7A00;") {
		t.Error("scoped theme missing app token")
	}
}

func TestExtendNeverSharesTheBaseExtensions(t *testing.T) {
	c := style.Color{Value: "#123456"}
	base := style.DefaultTheme().Extend(aliasA{c}, aliasB{c}).Extend(aliasC{c})
	left := base.Extend(aliasLeft{c})
	_ = base.Extend(aliasRight{c})
	if css := left.CSSCustomProperties(); !strings.Contains(css, "--color-alias-left") || strings.Contains(css, "--color-alias-right") {
		t.Fatal("sibling Extend rewrote extensions")
	}
}

func TestParseTokenTypes(t *testing.T) {
	for _, tc := range []struct {
		key, value string
		want       any
	}{
		{"color-highlight", "#0F766E", style.Color{Name: "highlight", Value: "#0F766E"}},
		{"size-page-width", "67.5rem", style.Size{Name: "page-width", Value: "67.5rem"}},
		{"spacing-gutter", "24px", style.Spacing{Name: "gutter", Value: 24}},
		{"radii-card", "12px", style.Radius{Name: "card", Value: 12}},
		{"font-display", "\"Fraunces\", serif", style.Font{Name: "display", Value: "\"Fraunces\", serif"}},
		{"font-weight-display", "800", style.FontWeight{Name: "display", Value: 800}},
		{"shadow-lift", "0 8px 24px rgb(0 0 0 / 12%)", style.Shadow{Name: "lift", Value: "0 8px 24px rgb(0 0 0 / 12%)"}},
		{"z-banner", "40", style.ZIndexValue{Name: "banner", Value: 40}},
		{"duration-unroll", "260ms", style.Duration{Name: "unroll", Value: 260 * time.Millisecond}},
		{"easing-unroll", "cubic-bezier(0.2, 0, 0, 1)", style.Easing{Name: "unroll", Value: "cubic-bezier(0.2, 0, 0, 1)"}},
		{"text-hero", "clamp(2.5rem, 6vw, 4.5rem)", style.FontSize{Name: "hero", Value: "clamp(2.5rem, 6vw, 4.5rem)"}},
		{"tracking-wide", "0.02em", style.LetterSpacing{Name: "wide", Value: "0.02em"}},
		{"opacity-ghost", "0.4", style.Opacity{Name: "ghost", Value: "0.4"}},
	} {
		if got, err := style.ParseToken(tc.key, tc.value); err != nil || got != tc.want {
			t.Errorf("%s: got=%#v err=%v want=%#v", tc.key, got, err, tc.want)
		}
	}
}

func TestParseTokenRefusesBadValues(t *testing.T) {
	for key, val := range map[string]string{
		"color-x": "red; --y: 0", "size-x": "huge", "spacing-x": "1.5rem",
		"font-weight-x": "1001", "duration-x": "fast", "z-x": "top", "shadow-x": "0 0 1px red} body {",
	} {
		if _, err := style.ParseToken(key, val); err == nil {
			t.Errorf("%s accepted %q", key, val)
		}
	}
}

func TestParseTokenRefusesKeys(t *testing.T) {
	for _, key := range []string{"breakpoint-x", "tk-x", "brand-glow", "color-", "size-Page", "size-page_width", "size--x", "size-x-"} {
		if _, err := style.ParseToken(key, "1px"); err == nil {
			t.Errorf("accepted key %q", key)
		}
	}
}

func TestExtendTakesDarkValues(t *testing.T) {
	base := style.DefaultTheme()
	base.DarkColors = map[string]string{"primary": "#818CF8"}
	got := base.Extend(darkBrand{style.Color{Value: "#FF7A00"}})
	if got.DarkColors["brand-glow"] != "#FFB066" || base.DarkColors["brand-glow"] != "" {
		t.Fatalf("dark extend mismatch: got=%v base=%v", got.DarkColors, base.DarkColors)
	}
	if lightOnly := style.DefaultTheme().Extend(darkBrand{style.Color{Value: "#FF7A00"}}); len(lightOnly.DarkColors) != 0 {
		t.Errorf("light-only theme gained dark palette: %v", lightOnly.DarkColors)
	}
}

func TestExtendRefusesDarkValueForUnknownColor(t *testing.T) {
	base := style.DefaultTheme()
	base.DarkColors = map[string]string{"primary": "#818CF8"}
	if msg := panicText(t, func() { base.Extend(strayDark{style.Color{Value: "#000"}}) }); !strings.Contains(msg, "nope") {
		t.Errorf("panic %q should name stray dark key", msg)
	}
	if msg := panicText(t, func() { base.Extend(badDark{style.Color{Value: "#000"}}) }); !strings.Contains(msg, `badDark: dark value for "ink"`) {
		t.Errorf("panic %q should name the colour whose dark value is not a colour", msg)
	}
	if msg := panicText(t, func() { base.Extend((*strayDark)(nil)) }); msg != "style: Theme.Extend: nil token set" {
		t.Errorf("nil token set panic = %q", msg)
	}
	if style.ValidateColorValue("#0F766E") != nil || style.ValidateColorValue("red;} body{") == nil {
		t.Error("ValidateColorValue should accept a hex colour and refuse a declaration breaker")
	}
}

func TestPageTokensOnRoot(t *testing.T) {
	css := style.DefaultTheme().CSSCustomProperties()
	for _, decl := range []string{
		"--size-page-width: 66rem;", "--size-page-gutter: clamp(20px, 5vw, 32px);", "--size-header-height: 56px;",
		"--size-narrow-width: 640px;", "--size-content-width: 1080px;", "--size-wide-width: 1280px;",
		"--font-weight-normal: 400;", "--font-weight-medium: 500;", "--font-weight-semibold: 600;", "--font-weight-bold: 700;",
	} {
		if !strings.Contains(css, decl) {
			t.Errorf(":root missing %q", decl)
		}
	}
}

func TestSizeAndWeightRefs(t *testing.T) {
	if (style.Size{Name: "page-width"}).CSS() != "var(--size-page-width)" || (style.FontWeight{Name: "bold"}).CSS() != "var(--font-weight-bold)" {
		t.Error("Size/FontWeight CSS() wrong")
	}
}

func TestPageTokensAutoFillNames(t *testing.T) {
	th := style.DefaultTheme()
	th.Layout.PageWidth.Name, th.FontWeights.Semibold.Name = "", ""
	style.AutoFillNames(&th)
	if th.Layout.PageWidth.Name != "page-width" || th.FontWeights.Semibold.Name != "semibold" {
		t.Errorf("autofill = %q %q", th.Layout.PageWidth.Name, th.FontWeights.Semibold.Name)
	}
}

func TestValidateRejectsBadSizeAndWeight(t *testing.T) {
	for name, mutate := range map[string]func(*style.Theme){
		"empty size":   func(th *style.Theme) { th.Layout.PageWidth.Value = "" },
		"zero weight":  func(th *style.Theme) { th.FontWeights.Bold.Value = 0 },
		"weight 1001":  func(th *style.Theme) { th.FontWeights.Bold.Value = 1001 },
		"bare word":    func(th *style.Theme) { th.Layout.HeaderHeight.Value = "tall" },
		"decl breaker": func(th *style.Theme) { th.Layout.HeaderHeight.Value = "56px;}" },
		"foreign func": func(th *style.Theme) { th.Layout.HeaderHeight.Value = "calc(attr(x) + 1px)" },
		"open paren":   func(th *style.Theme) { th.Layout.HeaderHeight.Value = "calc(1px" },
	} {
		th := style.DefaultTheme()
		mutate(&th)
		if err := th.Validate(); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

func TestApplyTokensSizeAndWeight(t *testing.T) {
	base := style.DefaultTheme()
	for _, c := range []struct{ key, valid, invalid string }{
		{"size-page-width", "72rem", "72rem;}"}, {"size-page-width", "min(100%, 72rem)", "wide"},
		{"size-header-height", "4rem", "4"}, {"font-weight-bold", "700", "bold"},
		{"font-weight-bold", "800", "1001"}, {"font-weight-normal", "400", "0"},
	} {
		if _, err := style.ApplyTokens(base, map[string]string{c.key: c.valid}); err != nil {
			t.Errorf("valid %s=%q failed: %v", c.key, c.valid, err)
		}
		if _, err := style.ApplyTokens(base, map[string]string{c.key: c.invalid}); err == nil {
			t.Errorf("invalid %s=%q accepted", c.key, c.invalid)
		}
	}
	got, err := style.ApplyTokens(base, map[string]string{"size-page-width": "74rem", "font-weight-semibold": "650"})
	if err != nil || got.Layout.PageWidth.Value != "74rem" || got.FontWeights.Semibold.Value != 650 {
		t.Fatalf("apply failed: err=%v got=%q/%d", err, got.Layout.PageWidth.Value, got.FontWeights.Semibold.Value)
	}
}

func TestTokenCategoryLongestPrefix(t *testing.T) {
	for key, want := range map[string]string{
		"font-weight-bold": "font-weight", "font-body": "font", "size-page-width": "size",
		"color-primary-fg": "color", "z-modal": "z", "tk-kw": "tk", "nope-x": "nope", "nodash": "nodash",
	} {
		if got := style.TokenCategory(key); got != want {
			t.Errorf("TokenCategory(%q) = %q, want %q", key, got, want)
		}
	}
}

func TestResolveAllPageTokens(t *testing.T) {
	if got := style.DefaultTheme().ResolveAll("{size.page-width} {font-weight.bold}"); got != "var(--size-page-width) var(--font-weight-bold)" {
		t.Errorf("ResolveAll = %q", got)
	}
}
