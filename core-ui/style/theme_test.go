package style

import (
	"math"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"
)

func assertContainsStrings(t *testing.T, label, s string, wants ...string) {
	t.Helper()
	for _, w := range wants {
		if !strings.Contains(s, w) {
			t.Errorf("%s missing %q", label, w)
		}
	}
}

func TestDefaultThemeHasAllTokens(t *testing.T) {
	th := DefaultTheme()
	for _, c := range []struct{ got, want string }{
		{th.Colors.Primary.Name, "primary"}, {th.Colors.Text.Name, "text"}, {th.Colors.Background.Name, "background"},
		{th.Spacing.MD.Name, "md"}, {th.Radii.MD.Name, "md"}, {th.Fonts.Body.Name, "body"},
		{th.Breakpoints.MD.Name, "md"}, {th.Shadows.MD.Name, "md"}, {th.ZIndex.Modal.Name, "modal"},
		{th.Durations.Normal.Name, "normal"}, {th.Typography.Base.Name, "base"},
	} {
		if c.got != c.want {
			t.Errorf("Name = %q, want %q", c.got, c.want)
		}
	}
}

func TestResolveAllEmitsVarRefs(t *testing.T) {
	th := DefaultTheme()
	for _, c := range []struct{ in, want string }{
		{"{colors.primary}", "var(--color-primary)"}, {"{spacing.md}", "var(--spacing-md)"},
		{"{radii.lg}", "var(--radii-lg)"}, {"{fonts.body}", "var(--font-body)"},
		{"padding: {spacing.sm} {spacing.lg}", "padding: var(--spacing-sm) var(--spacing-lg)"},
		{"{breakpoints.md} {shadow.lg} {zindex.modal}", "var(--breakpoint-md) var(--shadow-lg) var(--z-modal)"},
		{"{durations.fast} {easing.ease-out} {typography.base}", "var(--duration-fast) var(--easing-ease-out) var(--text-base)"},
		{"{unknown.token}", "{unknown.token}"}, {"{nodot}", "{nodot}"}, {"{.x}", "{.x}"},
		{"{colors.}", "{colors.}"}, {"{colors.primary", "{colors.primary"}, {"{colors", "{colors"},
	} {
		if got := th.ResolveAll(c.in); got != c.want {
			t.Errorf("ResolveAll(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestResolveAllPassesThroughUnknownCategory(t *testing.T) {
	got := DefaultTheme().ResolveAll("{unknown.token} + {colors.primary}")
	assertContainsStrings(t, "ResolveAll", got, "{unknown.token}", "var(--color-primary)")
}

func TestResolveColorReturnsVarRef(t *testing.T) {
	if got := DefaultTheme().ResolveColor("primary"); got != "var(--color-primary)" {
		t.Errorf("ResolveColor = %q", got)
	}
}

func TestResolveSpacingReturnsVarRef(t *testing.T) {
	if got := DefaultTheme().ResolveSpacing("md"); got != "var(--spacing-md)" {
		t.Errorf("ResolveSpacing = %q", got)
	}
}

func TestCSSCustomPropertiesEmitsAllCategories(t *testing.T) {
	assertContainsStrings(t, "CSSCustomProperties", DefaultTheme().CSSCustomProperties(),
		"--color-primary: #18181B;", "--color-text: #09090B;", "--spacing-md: 8px;", "--radii-md: 8px;",
		"--font-body:", "--breakpoint-md: 768px;", "--shadow-md:", "--z-modal: 300;", "--duration-fast: 150ms;", "--text-base: 1rem;")
}

func TestCSSCustomPropertiesOfEmbeddedTheme(t *testing.T) {
	type appTheme struct {
		Theme
		Brand struct{ Logo Color }
	}
	at := appTheme{Theme: DefaultTheme()}
	at.Brand.Logo = Color{Name: "brand-logo", Value: "#FF00FF"}
	assertContainsStrings(t, "embedded", CSSCustomPropertiesOf(at), "--color-primary:", "--color-brand-logo: #FF00FF;")
}

func TestClassesToAttr(t *testing.T) {
	if got := (Classes{"foo": true, "bar": false, "baz": true}).ToAttr()["class"]; got != "baz foo" {
		t.Errorf("ToAttr = %q, want baz foo", got)
	}
}

func TestClassesEmpty(t *testing.T) {
	if (Classes{"bar": false}).ToAttr()["class"] != "" {
		t.Error("expected empty class attr")
	}
}

func TestUtilityCSSEmitsVarRefs(t *testing.T) {
	th := DefaultTheme()
	for _, c := range []struct{ class, want string }{
		{"p-md", "padding: var(--spacing-md);"}, {"text-primary", "color: var(--color-primary);"},
		{"bg-success", "background-color: var(--color-success);"}, {"rounded-lg", "border-radius: var(--radii-lg);"},
		{"gap-md", "gap: var(--spacing-md);"}, {"text-base", "font-size: var(--text-base);"},
	} {
		if got := GenerateUtilityCSS([]string{c.class}, th); !strings.Contains(got, c.want) {
			t.Errorf("%q -> %q, want %q", c.class, got, c.want)
		}
	}
}

func TestUtilityCSSDisplay(t *testing.T) {
	th := DefaultTheme()
	for class, want := range map[string]string{"flex": "display: flex;", "grid": "display: grid;", "block": "display: block;", "hidden": "display: none;"} {
		if got := GenerateUtilityCSS([]string{class}, th); !strings.Contains(got, want) {
			t.Errorf("%q -> %q, want %q", class, got, want)
		}
	}
}

func TestExtractFromHTML(t *testing.T) {
	got := NewCSSExtractor(DefaultTheme()).ExtractFromHTML(`<div class="foo bar"><span class="bar baz">x</span></div>`)
	if !slices.Equal(got, []string{"bar", "baz", "foo"}) {
		t.Fatalf("Extract = %v, want [bar baz foo]", got)
	}
}

func TestThemeAutoFillsTokenNames(t *testing.T) {
	th := Theme{Colors: ColorSet{Primary: Color{Value: "#FF0000"}, Text: Color{Value: "#000000"}, PrimaryFg: Color{Value: "#FFFFFF"}}}
	AutoFillNames(&th)
	if th.Colors.Primary.Name != "primary" || th.Colors.PrimaryFg.Name != "primary-fg" {
		t.Errorf("names = %q %q", th.Colors.Primary.Name, th.Colors.PrimaryFg.Name)
	}
}

func TestThemeAutoFillPreservesExplicitNames(t *testing.T) {
	th := Theme{Colors: ColorSet{Primary: Color{Name: "brand-blue", Value: "#0000FF"}}}
	AutoFillNames(&th)
	if th.Colors.Primary.Name != "brand-blue" {
		t.Errorf("explicit Name overwritten: %q", th.Colors.Primary.Name)
	}
}

func TestDefaultTheme_WCAGContrast(t *testing.T) {
	c := DefaultTheme().Colors
	for _, tc := range []struct {
		name, fg, bg string
		min          float64
	}{
		{"text-on-surface", c.Text.Value, c.Surface.Value, 4.5},
		{"text-muted-on-surface", c.TextMuted.Value, c.Surface.Value, 4.5},
		{"text-subtle-on-surface", c.TextSubtle.Value, c.Surface.Value, 4.5},
		{"primary-fg-on-primary", c.PrimaryFg.Value, c.Primary.Value, 4.5},
		{"danger-fg-on-danger", c.DangerFg.Value, c.Danger.Value, 4.5},
		{"white-on-warning", "#FFFFFF", c.Warning.Value, 4.5},
		{"white-on-success", "#FFFFFF", c.Success.Value, 4.5},
		{"white-on-danger", "#FFFFFF", c.Danger.Value, 4.5},
	} {
		if got, ok := contrastRatio(tc.fg, tc.bg); !ok || got < tc.min {
			t.Errorf("%s (%s on %s) = %.2f (ok=%v), want >= %.1f", tc.name, tc.fg, tc.bg, got, ok, tc.min)
		}
	}
}

func TestThemeValidate_AcceptsDefault(t *testing.T) {
	if err := DefaultTheme().Validate(); err != nil {
		t.Errorf("DefaultTheme Validate: %v", err)
	}
}

func TestThemeValidate_RejectsZeroValue(t *testing.T) {
	if err := (Theme{}).Validate(); err == nil || !strings.Contains(err.Error(), "Primary") {
		t.Fatalf("zero Theme Validate = %v", err)
	}
}

func TestThemeValidate_RejectsMissingName(t *testing.T) {
	th := DefaultTheme()
	th.Colors.Primary = Color{Value: "#FF0000"}
	if th.Validate() == nil {
		t.Fatal("missing Name should fail")
	}
}

func TestThemeValidate_RefusesLowContrastInkPairs(t *testing.T) {
	for _, c := range []struct {
		name    string
		setup   func(*Theme)
		wantErr string
	}{
		{"danger 4.0:1", func(th *Theme) {
			th.Colors.Danger, th.Colors.DangerFg = Color{Name: "danger", Value: "#FF0000"}, Color{Name: "danger-fg", Value: "#FFFFFF"}
		}, "danger × danger-fg"},
		{"primary 4.0:1", func(th *Theme) {
			th.Colors.Primary, th.Colors.PrimaryFg = Color{Name: "primary", Value: "#FF0000"}, Color{Name: "primary-fg", Value: "#FFFFFF"}
		}, "primary × primary-fg"},
		{"danger short hex", func(th *Theme) {
			th.Colors.Danger, th.Colors.DangerFg = Color{Name: "danger", Value: "#F00"}, Color{Name: "danger-fg", Value: "#FFF"}
		}, "danger × danger-fg"},
	} {
		th := DefaultTheme()
		c.setup(&th)
		if err := th.Validate(); err == nil || !strings.Contains(err.Error(), c.wantErr) || !strings.Contains(err.Error(), "4.5:1") {
			t.Errorf("%s: got %v", c.name, err)
		}
	}
}

func TestThemeValidate_SkipsUnparseableInkPairs(t *testing.T) {
	for _, setup := range []func(*Theme){
		func(th *Theme) { th.Colors.Danger = Color{Name: "danger", Value: "oklch(0.72 0.16 25)"} },
		func(th *Theme) { th.Colors.PrimaryFg = Color{Name: "primary-fg", Value: "var(--color-text)"} },
		func(th *Theme) { th.Colors.DangerFg = Color{Name: "danger-fg", Value: "white"} },
	} {
		th := DefaultTheme()
		setup(&th)
		if err := th.Validate(); err != nil {
			t.Errorf("unparseable pair refused: %v", err)
		}
	}
}

func TestPrimaryOnlyOverrideKeepsAA(t *testing.T) {
	th := DefaultTheme()
	th.Colors.Primary.Value = "#3366ff"
	if err := th.Validate(); err != nil {
		t.Errorf("AA primary refused: %v", err)
	}
}

func TestContrastRatio_ShortFormHex(t *testing.T) {
	if r, ok := contrastRatio("#FFF", "#000"); !ok || math.Abs(r-21.0) > 0.01 {
		t.Errorf("#FFF on #000 = %.2f (ok=%v)", r, ok)
	}
	s, okS := contrastRatio("#F00", "#FFF")
	l, okL := contrastRatio("#FF0000", "#FFFFFF")
	if !okS || !okL || math.Abs(s-l) > 1e-9 {
		t.Errorf("short vs long mismatch: %.4f vs %.4f", s, l)
	}
}

func TestThemeValidate_ShortHexPairPassingAAClears(t *testing.T) {
	th := DefaultTheme()
	th.Colors.Primary, th.Colors.PrimaryFg = Color{Name: "primary", Value: "#888"}, Color{Name: "primary-fg", Value: "#000"}
	if err := th.Validate(); err != nil {
		t.Fatalf("short-hex AA pair failed: %v", err)
	}
}

func TestThemeValidate_RefusesLowContrastDarkPairs(t *testing.T) {
	for _, c := range []struct {
		dark    map[string]string
		wantErr string
	}{
		{map[string]string{"danger": "#F87171", "danger-fg": "#FFFFFF"}, "Theme.DarkColors: danger × danger-fg"},
		{map[string]string{"danger": "#F87171"}, "Theme.DarkColors: danger × danger-fg"},
		{map[string]string{"primary": "#5EEAD4", "primary-fg": "#FFFFFF"}, "Theme.DarkColors: primary × primary-fg"},
	} {
		th := DefaultTheme()
		th.DarkColors = c.dark
		if err := th.Validate(); err == nil || !strings.Contains(err.Error(), c.wantErr) || !strings.Contains(err.Error(), "4.5:1") {
			t.Errorf("%v: got %v", c.dark, err)
		}
	}
}

func TestThemeValidate_DarkPairsSkippedAndPassing(t *testing.T) {
	th := DefaultTheme()
	th.DarkColors = map[string]string{"primary": "oklch(0.82 0.155 78)"}
	if err := th.Validate(); err != nil {
		t.Errorf("oklch dark refused: %v", err)
	}
	th.DarkColors = map[string]string{"primary": "#A5B4FC", "primary-fg": "#111827", "danger": "#F87171", "danger-fg": "#111827"}
	if err := th.Validate(); err != nil {
		t.Errorf("valid dark refused: %v", err)
	}
	th.DarkColors = nil
	if err := th.Validate(); err != nil {
		t.Errorf("light-only refused: %v", err)
	}
}

func TestThemeValidate_RejectsMissingValue(t *testing.T) {
	th := DefaultTheme()
	th.Colors.Primary = Color{Name: "primary"}
	if th.Validate() == nil {
		t.Fatal("missing Value should fail")
	}
}

func TestThemeValidate_RejectsZeroNumericValues(t *testing.T) {
	for _, setup := range []func(*Theme){
		func(th *Theme) { th.Spacing.MD = Spacing{Name: "md", Value: 0} },
		func(th *Theme) { th.Breakpoints.MD = Breakpoint{Name: "md", Value: 0} },
		func(th *Theme) { th.ZIndex.Modal = ZIndexValue{Name: "modal", Value: 0} },
		func(th *Theme) { th.Durations.Normal = Duration{Name: "normal", Value: 0} },
	} {
		th := DefaultTheme()
		setup(&th)
		if th.Validate() == nil {
			t.Error("zero numeric value accepted")
		}
	}
}

func TestZeroRadiusStepsValidate(t *testing.T) {
	th := DefaultTheme()
	th.Radii.SM, th.Radii.MD, th.Radii.LG, th.Radii.XL = Radius{Name: "sm"}, Radius{Name: "md"}, Radius{Name: "lg"}, Radius{Name: "xl"}
	if err := th.Validate(); err != nil {
		t.Fatalf("square theme failed: %v", err)
	}
	assertContainsStrings(t, "radii", th.CSSCustomProperties(), "--radii-sm: 0px;", "--radii-md: 0px;", "--radii-lg: 0px;", "--radii-xl: 0px;")
}

func TestNegativeRadiusIsRefused(t *testing.T) {
	th := DefaultTheme()
	th.Radii.MD = Radius{Name: "md", Value: -2}
	if th.Validate() == nil {
		t.Fatal("negative radius accepted")
	}
}

func TestParseColorReadsCSSColourFunctions(t *testing.T) {
	for _, c := range []struct {
		in      string
		r, g, b float64
	}{
		{"#FFFFFF", 1, 1, 1}, {"#ffffffff", 1, 1, 1}, {"#000f", 0, 0, 0},
		{"rgb(255, 0, 0)", 1, 0, 0}, {"rgb(255 0 0 / 100%)", 1, 0, 0}, {"rgba(0, 0, 255, 1)", 0, 0, 1},
		{"rgb(100% 50% 0%)", 1, 0.5, 0}, {"hsl(120 100% 50%)", 0, 1, 0}, {"hsl(0deg, 0%, 100%)", 1, 1, 1},
		{"hsla(0.5turn 100% 50%)", 0, 1, 1}, {"oklab(1 0 0)", 1, 1, 1}, {"oklab(0% 0 0)", 0, 0, 0},
		{"oklch(0.6279 0.2577 29.23)", 1, 0, 0}, {"OKLCH(100% 0 none)", 1, 1, 1},
	} {
		r, g, b, ok := parseColor(c.in)
		if !ok || math.Abs(r-c.r) > 0.005 || math.Abs(g-c.g) > 0.005 || math.Abs(b-c.b) > 0.005 {
			t.Errorf("parseColor(%q) = %.3f %.3f %.3f (ok=%v)", c.in, r, g, b, ok)
		}
	}
}

func TestParseColorSkipsWhatItCannotResolve(t *testing.T) {
	for _, in := range []string{"var(--color-text)", "white", "color-mix(in oklab, red 50%, white)", "rgb(0 0 0 / 50%)", "rgba(0,0,0,0.2)", "#00000080", "oklch(var(--l) 0 0)", "rgb(1 2)", "lab(50 0 0)", "", "#12345"} {
		if _, _, _, ok := parseColor(in); ok {
			t.Errorf("parseColor(%q) ok, want skipped", in)
		}
	}
}

func TestThemeValidatesOpaqueHexAlpha(t *testing.T) {
	th := DefaultTheme()
	th.Colors.Primary.Value, th.Colors.PrimaryFg.Value = "#FFFFFF", "#777F"
	if err := th.Validate(); err == nil || !strings.Contains(err.Error(), "Theme.Colors: primary") {
		t.Errorf("opaque short hex = %v", err)
	}
	th.Colors.PrimaryFg.Value = "#000F"
	th.DarkColors = map[string]string{"danger": "#777777fF", "danger-fg": "#FFFFFF"}
	if err := th.Validate(); err == nil || !strings.Contains(err.Error(), "Theme.DarkColors: danger") {
		t.Errorf("opaque long hex = %v", err)
	}
	if len(ContrastWarnings(th)) != 0 {
		t.Error("opaque hex contrast repeated as warnings")
	}
	th.DarkColors["danger"] = "#777777FE"
	if err := th.Validate(); err != nil {
		t.Errorf("translucent fill failed: %v", err)
	}
}

func TestContrastWarnings(t *testing.T) {
	th := DefaultTheme()
	th.DarkColors = DefaultDarkColors()
	if len(ContrastWarnings(th)) != 0 {
		t.Fatal("default theme had warnings")
	}
	th.Colors.Primary = Color{Name: "primary", Value: "oklch(0.9 0.05 90)"}
	th.Colors.TextSubtle.Value = "#D4D4D8"
	th.DarkColors["text-subtle"] = "oklch(0.3 0 0)"
	if err := th.Validate(); err != nil {
		t.Fatalf("oklch pair must warn, not fail: %v", err)
	}
	assertContainsStrings(t, "warnings", strings.Join(ContrastWarnings(th), "\n"),
		"light: primary-fg #FFFFFF on primary oklch", "light: text-subtle #D4D4D8", "dark: text-subtle oklch(0.3 0 0)")
	th = DefaultTheme()
	th.Colors.PrimaryFg.Value, th.Colors.Primary.Value = "#EEEEEE", "#FFFFFF"
	if len(ContrastWarnings(th)) != 0 {
		t.Error("hex pair repeated as warning")
	}
	th = DefaultTheme()
	th.Colors.TextSubtle.Value = "var(--x)"
	if len(ContrastWarnings(th)) != 0 {
		t.Error("unresolvable pair warned")
	}
}

func TestContrastWarningsJudgeTheControlBorderKnob(t *testing.T) {
	th := DefaultTheme()
	th.DarkColors = DefaultDarkColors()
	th.Knobs = map[string]string{"ui-control-border": "#FFFFFF"}
	if got := strings.Join(ContrastWarnings(th), "\n"); !strings.Contains(got, "light: ui-control-border #FFFFFF on surface") || strings.Contains(got, "dark:") {
		t.Errorf("control border warnings = %s", got)
	}
	th.Knobs["ui-control-border"] = "var(--color-text)"
	if len(ContrastWarnings(th)) != 0 {
		t.Error("passing palette edge warned")
	}
	th.Knobs["ui-control-border"] = "var(--color-border, #ccc)"
	if !strings.Contains(strings.Join(ContrastWarnings(th), "\n"), "light: border #E4E4E7") {
		t.Error("hairline palette edge not reported")
	}
}

func TestParseColorClampsNegativeChroma(t *testing.T) {
	nr, ng, nb, _ := parseColor("oklch(0.6 -0.4 90)")
	zr, zg, zb, _ := parseColor("oklch(0.6 0 90)")
	if nr != zr || ng != zg || nb != zb {
		t.Error("negative chroma not clamped to 0")
	}
	if pr, pg, pb, _ := parseColor("oklch(0.6 0.1 90)"); pr == zr && pg == zg && pb == zb {
		t.Error("positive chroma became neutral")
	}
	th := DefaultTheme()
	th.Colors.Primary.Value = "oklch(0.6 -0.4 90)"
	if !strings.Contains(strings.Join(ContrastWarnings(th), "\n"), "primary-fg #FFFFFF on primary oklch(0.6 -0.4 90)") {
		t.Error("neutral primary not warned")
	}
}

func completeDarkMap() map[string]string {
	m := map[string]string{}
	for key := range ThemeToTokens(DefaultTheme()) {
		if after, ok := strings.CutPrefix(key, "color-"); ok {
			m[after] = "#0A0A0A"
		}
	}
	return m
}

func TestDarkPaletteGapsLightOnlyNil(t *testing.T) {
	if DarkPaletteGaps(DefaultTheme()) != nil {
		t.Error("light-only theme must return nil")
	}
}

func TestDarkPaletteGapsCompleteNil(t *testing.T) {
	th := DefaultTheme()
	th.DarkColors = completeDarkMap()
	if DarkPaletteGaps(th) != nil {
		t.Error("complete dark map had gaps")
	}
}

func TestDarkPaletteGapsSortedMissing(t *testing.T) {
	th := DefaultTheme()
	th.DarkColors = completeDarkMap()
	delete(th.DarkColors, "surface-soft")
	delete(th.DarkColors, "code-border")
	if !slices.Equal(DarkPaletteGaps(th), []string{"code-border", "surface-soft"}) {
		t.Errorf("gaps = %v", DarkPaletteGaps(th))
	}
}

func TestEmptyDarkValueIsAGap(t *testing.T) {
	th := DefaultTheme()
	th.DarkColors = completeDarkMap()
	th.DarkColors["surface"], th.DarkColors["text"] = "", "   "
	if !slices.Equal(DarkPaletteGaps(th), []string{"surface", "text"}) {
		t.Errorf("gaps = %v", DarkPaletteGaps(th))
	}
}

func TestDefaultDarkColorsIsComplete(t *testing.T) {
	th := DefaultTheme()
	th.DarkColors = DefaultDarkColors()
	if DarkPaletteGaps(th) != nil {
		t.Errorf("DefaultDarkColors gaps: %v", DarkPaletteGaps(th))
	}
}

func TestDefaultDarkColorsIsAFreshCopy(t *testing.T) {
	a := DefaultDarkColors()
	a["text"] = "#123456"
	if DefaultDarkColors()["text"] == "#123456" {
		t.Error("DefaultDarkColors shared map")
	}
}

func blockOf(css, sel string) string {
	if i := strings.Index(css, "\n"+sel+" {\n"); i >= 0 {
		css = css[i+1:]
	} else if !strings.HasPrefix(css, sel+" {\n") {
		return ""
	}
	css = css[len(sel)+3:]
	body, _, _ := strings.Cut(css, "}")
	return body
}

func TestSchemeIsDeclaredInCSS(t *testing.T) {
	th := DefaultTheme()
	th.DarkColors = map[string]string{"background": "#000000", "text": "#FFFFFF"}
	css := th.CSSCustomProperties()
	for sel, want := range map[string]string{
		":root": "color-scheme: light dark;", `:root[data-color-scheme="light"]`: "color-scheme: light;",
		`:root[data-color-scheme="dark"]`: "color-scheme: dark;", `:root [data-color-scheme="dark"]`: "color-scheme: dark;",
		`:root [data-color-scheme="light"]`: "color-scheme: light;",
	} {
		if !strings.Contains(blockOf(css, sel), want) {
			t.Errorf("%s missing %q", sel, want)
		}
	}
	if light := DefaultTheme().CSSCustomProperties(); !strings.Contains(light, ":root {\n  color-scheme: light;\n}") || strings.Contains(light, "light dark") {
		t.Error("light-only theme scheme wrong")
	}
}

func TestSubtreeSchemeBlocksRebind(t *testing.T) {
	th := DefaultTheme()
	th.Colors.Background = Color{Name: "background", Value: "#FAFAFA"}
	th.DarkColors = map[string]string{"background": "#111111"}
	th.Knobs = map[string]string{"ui-edge": "var(--color-background)"}
	th.DarkCode = map[string]string{"pn": "#112233"}
	css := th.CSSCustomProperties()
	if dark := blockOf(css, `:root [data-color-scheme="dark"]`); !strings.Contains(dark, "--tk-pn: #112233;") || strings.Contains(dark, "--tk-pn: var(") {
		t.Errorf("dark subtree should carry the dark code value and not rebind the light one:\n%s", dark)
	}
	assertContainsStrings(t, "dark subtree", blockOf(css, `:root [data-color-scheme="dark"]`),
		"--color-background: #111111;", "--ui-edge: var(--color-background);", "background-color: var(--color-background);")
	assertContainsStrings(t, "light subtree", blockOf(css, `:root [data-color-scheme="light"]`),
		"--color-background: #FAFAFA;", "--ui-edge: var(--color-background);")
}

func TestThemeOverrideDeclaresScheme(t *testing.T) {
	th := DefaultTheme()
	th.DarkColors = map[string]string{"background": "#000000"}
	th.DarkCode = map[string]string{"extra": "#445566"}
	css := ThemeOverrideCSS("abc", th)
	if !strings.Contains(css, "--tk-extra: inherit;") || !strings.Contains(css, "--tk-extra: #445566;") {
		t.Errorf("a dark-only code token should reset to inherit in the light scope:\n%s", css)
	}
	if !strings.Contains(css, "  color-scheme: light;\n}") || strings.Count(css, "color-scheme: dark;") != 2 {
		t.Errorf("override scheme wrong:\n%s", css)
	}
}

func TestCodeTokensEmit(t *testing.T) {
	assertContainsStrings(t, "code tokens", DefaultTheme().CSSCustomProperties(),
		"--tk-kw: #C792EA;", "--tk-fn: #82AAFF;", "--tk-str: #C3E88D;", "--tk-num: #F78C6C;",
		"--tk-com: #8C93B0;", "--tk-type: #FFCB6B;", "--tk-pn: var(--color-code-text);")
}

func TestDarkCodeEmitsTkVars(t *testing.T) {
	th := DefaultTheme()
	th.DarkCode = map[string]string{"kw": "#112233"}
	css := th.CSSCustomProperties()
	assertContainsStrings(t, "dark code", css, ":root[data-color-scheme=\"dark\"] {\n  --tk-kw: #112233;\n", "@media (prefers-color-scheme: dark)")
	if strings.Contains(css, "background-color: var(--color-background)") {
		t.Error("code-only DarkCode emitted page background lines")
	}
}

func TestCodeGroupIsOptional(t *testing.T) {
	th := DefaultTheme()
	th.Code = CodeSet{}
	AutoFillNames(&th)
	if err := th.Validate(); err != nil || strings.Contains(th.CSSCustomProperties(), "--tk-") {
		t.Fatalf("unset Code group err=%v", err)
	}
}

func TestCodeTokenRefResolves(t *testing.T) {
	if got := DefaultTheme().ResolveAll("color: {code.kw}; border-color: {tk.str}"); got != "color: var(--tk-kw); border-color: var(--tk-str)" {
		t.Errorf("ResolveAll = %s", got)
	}
}

func TestStrokesAreEmitted(t *testing.T) {
	assertContainsStrings(t, "strokes", DefaultTheme().CSSCustomProperties(),
		"--stroke-thin: 1px;", "--stroke-thick: 2px;", "--stroke-focus: 2px;", "--stroke-focus-offset: 2px;")
	if DefaultTheme().Strokes.Thin.CSS() != "var(--stroke-thin)" {
		t.Error("Thin.CSS() wrong")
	}
}

func TestZeroStrokeValidates(t *testing.T) {
	th := DefaultTheme()
	th.Strokes.Thin = Stroke{Name: "thin", Value: "0"}
	if err := th.Validate(); err != nil || !strings.Contains(th.CSSCustomProperties(), "--stroke-thin: 0;") {
		t.Fatalf("zero stroke err=%v", err)
	}
}

func TestBadStrokeIsRefused(t *testing.T) {
	for _, v := range []string{"-1px", "calc(1px - 2px)", "thick", "1"} {
		th := DefaultTheme()
		th.Strokes.Thick = Stroke{Name: "thick", Value: v}
		if th.Validate() == nil {
			t.Errorf("stroke %q accepted", v)
		}
	}
}

func TestUnsetStrokesEmitDefaults(t *testing.T) {
	th := DefaultTheme()
	th.Strokes = StrokeSet{}
	AutoFillNames(&th)
	if th.Strokes.Thin.Name != "" || th.Validate() != nil {
		t.Fatal("unset strokes autofill/validate failed")
	}
	assertContainsStrings(t, "unset strokes", th.CSSCustomProperties(), "--stroke-thin: 1px;", "--stroke-thick: 2px;", "--stroke-focus: 2px;", "--stroke-focus-offset: 2px;")
	if ThemeToTokens(th)["stroke-thin"] != "1px" {
		t.Error("ThemeToTokens missing default stroke-thin")
	}
	edited, err := ApplyTokens(th, map[string]string{"stroke-thin": "3px"})
	if err != nil || edited.Strokes.Thin.Value != "3px" || edited.Strokes.Thick.Value != "2px" || th.Strokes != (StrokeSet{}) {
		t.Fatalf("ApplyTokens unset strokes: err=%v edited=%+v", err, edited.Strokes)
	}
	th.Strokes.Thick = Stroke{Name: "thick", Value: "4px"}
	assertContainsStrings(t, "mixed strokes", th.CSSCustomProperties(), "--stroke-thick: 4px;", "--stroke-thin: 1px;")
	th.Strokes = StrokeSet{Thin: Stroke{Value: "3px"}}
	AutoFillNames(&th)
	if th.Strokes.Thin.Name != "thin" {
		t.Errorf("set stroke not named: %q", th.Strokes.Thin.Name)
	}
}

func TestStrokeTokensApplyAndParse(t *testing.T) {
	th, err := ApplyTokens(DefaultTheme(), map[string]string{"stroke-thin": "3px"})
	if err != nil || th.Strokes.Thin.Value != "3px" || ThemeToTokens(th)["stroke-thin"] != "3px" {
		t.Fatalf("ApplyTokens stroke failed: err=%v", err)
	}
	if _, err := ApplyTokens(DefaultTheme(), map[string]string{"stroke-thin": "-3px"}); err == nil {
		t.Error("negative stroke accepted")
	}
	if TokenCategory("stroke-focus-offset") != "stroke" || th.ResolveAll("{strokes.thick}") != "var(--stroke-thick)" {
		t.Error("stroke category/resolve failed")
	}
	if tok, err := ParseToken("stroke-heavy", "4px"); err != nil || tok != (Stroke{Name: "heavy", Value: "4px"}) {
		t.Fatalf("ParseToken = %#v err=%v", tok, err)
	}
}

func TestLeadingTrackingOpacityEmitted(t *testing.T) {
	assertContainsStrings(t, "typescale", DefaultTheme().CSSCustomProperties(),
		"--leading-tight: 1.2;", "--leading-snug: 1.4;", "--leading-normal: 1.5;", "--leading-relaxed: 1.6;",
		"--tracking-tighter: -0.03em;", "--tracking-tight: -0.02em;", "--tracking-snug: -0.01em;",
		"--tracking-wide: 0.04em;", "--tracking-wider: 0.08em;",
		"--opacity-faint: 0.2;", "--opacity-disabled: 0.5;", "--opacity-muted: 0.6;")
	if got := DefaultTheme().ResolveAll("{leading.normal} {tracking.wide} {opacity.disabled}"); got != "var(--leading-normal) var(--tracking-wide) var(--opacity-disabled)" {
		t.Errorf("ResolveAll = %q", got)
	}
}

func TestBadTypeScaleValuesRefused(t *testing.T) {
	for name, set := range map[string]func(*Theme){
		"leading %":        func(th *Theme) { th.Leading.Normal.Value = "150%" },
		"leading negative": func(th *Theme) { th.Leading.Normal.Value = "-1" },
		"leading word":     func(th *Theme) { th.Leading.Normal.Value = "loose" },
		"tracking unit":    func(th *Theme) { th.Tracking.Wide.Value = "0.04" },
		"tracking calc":    func(th *Theme) { th.Tracking.Wide.Value = "calc(1px)" },
		"opacity > 1":      func(th *Theme) { th.Opacities.Muted.Value = "1.5" },
		"opacity negative": func(th *Theme) { th.Opacities.Muted.Value = "-0.5" },
		"opacity dot":      func(th *Theme) { th.Opacities.Muted.Value = "0." },
	} {
		th := DefaultTheme()
		set(&th)
		if th.Validate() == nil {
			t.Errorf("%s accepted", name)
		}
	}
	good := DefaultTheme()
	good.Leading.Normal.Value, good.Tracking.Tight.Value, good.Opacities.Disabled.Value, good.Opacities.Faint.Value = "24px", "0", "1", ".25"
	if err := good.Validate(); err != nil {
		t.Errorf("valid typescale refused: %v", err)
	}
}

func TestUnsetTypeScaleEmitsDefaults(t *testing.T) {
	th := DefaultTheme()
	th.Leading, th.Tracking, th.Opacities = LeadingSet{}, TrackingSet{}, OpacitySet{}
	AutoFillNames(&th)
	if th.Leading.Tight.Name != "" || th.Validate() != nil {
		t.Fatal("unset typescale failed")
	}
	assertContainsStrings(t, "unset typescale", th.CSSCustomProperties(), "--leading-tight: 1.2;", "--tracking-snug: -0.01em;", "--opacity-muted: 0.6;")
	if ThemeToTokens(th)["opacity-faint"] != "0.2" {
		t.Error("ThemeToTokens missing opacity-faint")
	}
	edited, err := ApplyTokens(th, map[string]string{"leading-snug": "1.3"})
	if err != nil || edited.Leading.Snug.Value != "1.3" || edited.Leading.Relaxed.Value != "1.6" || th.Leading != (LeadingSet{}) {
		t.Fatalf("ApplyTokens unset typescale: err=%v", err)
	}
	th.Leading.Snug, th.Tracking.Wide, th.Opacities.Muted = LineHeight{Value: "1.3"}, LetterSpacing{Value: "0.1em"}, Opacity{Value: "0.4"}
	AutoFillNames(&th)
	if th.Leading.Snug.Name != "snug" || th.Leading.Tight.Name != "" || th.Tracking.Wide.Name != "wide" || th.Opacities.Muted.Name != "muted" || th.Validate() != nil {
		t.Fatal("partial typescale autofill/validate failed")
	}
}

func TestTypeScaleApplyAndParse(t *testing.T) {
	th, err := ApplyTokens(DefaultTheme(), map[string]string{"leading-normal": "1.7", "tracking-wide": "0.1em", "opacity-disabled": "0.4"})
	if err != nil || th.Leading.Normal.Value != "1.7" || th.Tracking.Wide.Value != "0.1em" || th.Opacities.Disabled.Value != "0.4" {
		t.Fatalf("ApplyTokens typescale failed: err=%v", err)
	}
	if _, err := ApplyTokens(DefaultTheme(), map[string]string{"opacity-disabled": "2"}); err == nil {
		t.Error("opacity 2 accepted")
	}
	for k, w := range map[string]string{"leading-x": "leading", "tracking-x": "tracking", "opacity-x": "opacity"} {
		if TokenCategory(k) != w {
			t.Errorf("TokenCategory(%q) != %q", k, w)
		}
	}
	if tok, err := ParseToken("leading-display", "1.05"); err != nil || tok != (LineHeight{Name: "display", Value: "1.05"}) {
		t.Fatalf("ParseToken = %#v err=%v", tok, err)
	}
}

func TestKnobsEmittedAtRootAndScope(t *testing.T) {
	th := DefaultTheme()
	th.Knobs = map[string]string{"ui-sidebar-width": "16rem", "ui-button-edge": "var(--color-border-strong)"}
	if err := th.Validate(); err != nil {
		t.Fatal(err)
	}
	assertContainsStrings(t, "root knobs", th.CSSCustomProperties(), ":root {\n  --ui-button-edge: var(--color-border-strong);\n  --ui-sidebar-width: 16rem;\n}")
	assertContainsStrings(t, "scoped knobs", ThemeOverrideCSS("abc", th), "--ui-sidebar-width: 16rem;")
	if ThemeHash(th) == ThemeHash(DefaultTheme()) {
		t.Error("knob did not change hash")
	}
}

func TestBadKnobsRefused(t *testing.T) {
	for k, v := range map[string]string{
		"sidebar-width": "16rem", "ui-Sidebar": "16rem", "ui--x": "1px",
		"ui-x": "1px; } body { color: red", "ui-y": "url(https://evil.example/x)", "ui-z": "", "--ui-dashes-kept": "1px",
	} {
		th := DefaultTheme()
		th.Knobs = map[string]string{k: v}
		if th.Validate() == nil {
			t.Errorf("knob %q=%q accepted", k, v)
		}
	}
}

func TestKnobsRoundTripTokens(t *testing.T) {
	th, err := ApplyTokens(DefaultTheme(), map[string]string{"knob.ui-menu-width": "18rem"})
	if err != nil || th.Knobs["ui-menu-width"] != "18rem" || ThemeToTokens(th)["knob.ui-menu-width"] != "18rem" {
		t.Fatalf("knob round-trip failed: err=%v", err)
	}
	if _, err := ApplyTokens(DefaultTheme(), map[string]string{"knob.menu-width": "18rem"}); err == nil {
		t.Error("knob without ui- accepted")
	}
	base := DefaultTheme()
	base.Knobs = map[string]string{"ui-a": "1px"}
	if _, err := ApplyTokens(base, map[string]string{"knob.ui-a": "2px"}); err != nil || base.Knobs["ui-a"] != "1px" {
		t.Fatalf("base knobs mutated or err=%v", err)
	}
}

func TestTypedTokensCSSShape(t *testing.T) {
	for _, c := range []struct{ got, want string }{
		{Color{Name: "primary", Value: "#4F46E5"}.CSS(), "var(--color-primary)"},
		{Spacing{Name: "md", Value: 8}.CSS(), "var(--spacing-md)"},
		{Radius{Name: "lg", Value: 12}.CSS(), "var(--radii-lg)"},
		{Font{Name: "body", Value: "Inter"}.CSS(), "var(--font-body)"},
		{Breakpoint{Name: "md", Value: 768}.CSS(), "var(--breakpoint-md)"},
		{Shadow{Name: "md", Value: "0 4px 6px rgba(0,0,0,0.1)"}.CSS(), "var(--shadow-md)"},
		{ZIndexValue{Name: "modal", Value: 100}.CSS(), "var(--z-modal)"},
		{Duration{Name: "fast", Value: 150 * time.Millisecond}.CSS(), "var(--duration-fast)"},
		{FontSize{Name: "base", Value: "1rem"}.CSS(), "var(--text-base)"},
		{Stroke{Name: "thin", Value: "1px"}.String(), "var(--stroke-thin)"},
		{LineHeight{Name: "tight", Value: "1.2"}.String(), "var(--leading-tight)"},
		{LetterSpacing{Name: "wide", Value: "0.02em"}.String(), "var(--tracking-wide)"},
		{Opacity{Name: "muted", Value: "0.6"}.String(), "var(--opacity-muted)"},
		{Easing{Name: "spring", Value: "ease"}.String(), "var(--easing-spring)"},
		{Size{Name: "page-width", Value: "60rem"}.String(), "var(--size-page-width)"},
		{FontWeight{Name: "bold", Value: 700}.String(), "var(--font-weight-bold)"},
		{CodeColor{Name: "kw", Value: "#fff"}.String(), "var(--tk-kw)"},
		{DefaultTheme().ResolveRadius("lg"), "var(--radii-lg)"},
	} {
		if c.got != c.want {
			t.Errorf("got %q want %q", c.got, c.want)
		}
	}
}

func TestDurationFormattedValue(t *testing.T) {
	for _, c := range []struct {
		d    time.Duration
		want string
	}{
		{150 * time.Millisecond, "150ms"}, {time.Second, "1000ms"}, {500 * time.Microsecond, "0.5ms"},
		{2500 * time.Microsecond, "2.5ms"}, {time.Nanosecond, "0.000001ms"}, {1500*time.Millisecond + 250*time.Microsecond, "1500.25ms"},
		{-2500 * time.Microsecond, "-2.5ms"},
	} {
		if got := (Duration{Name: "x", Value: c.d}).FormattedValue(); got != c.want {
			t.Errorf("%v -> %q, want %q", c.d, got, c.want)
		}
	}
}

func TestTokensAreStringers(t *testing.T) {
	for _, c := range []interface{ String() string }{
		Color{Name: "x"}, Spacing{Name: "x"}, Radius{Name: "x"}, Font{Name: "x"}, Breakpoint{Name: "x"},
		Shadow{Name: "x"}, ZIndexValue{Name: "x"}, Duration{Name: "x"}, FontSize{Name: "x"},
	} {
		if c.String() == "" {
			t.Errorf("%T.String() empty", c)
		}
	}
}

func TestTokenNamesSortedAndComplete(t *testing.T) {
	names := TokenNames()
	if len(names) == 0 || !sort.StringsAreSorted(names) {
		t.Fatal("TokenNames empty or unsorted")
	}
	seen := map[string]bool{}
	for _, n := range names {
		if seen[n] || strings.HasPrefix(n, "dark.") {
			t.Errorf("invalid/duplicate token %q", n)
		}
		seen[n] = true
	}
	if !seen["radii-lg"] || !seen["color-danger-fg"] || seen["radius-lg"] {
		t.Error("expected token set mismatch")
	}
}

func TestTokenNamesMatchThemeToTokens(t *testing.T) {
	want := map[string]bool{}
	for k := range ThemeToTokens(DefaultTheme()) {
		if !strings.HasPrefix(k, "dark.") {
			want[k] = true
		}
	}
	got := TokenNames()
	if len(got) != len(want) {
		t.Fatalf("len %d vs %d", len(got), len(want))
	}
	for _, n := range got {
		if !want[n] {
			t.Errorf("unexpected token %q", n)
		}
	}
}

func walkTokenLeaves(v reflect.Value, path []string, visit func(path string, nameField reflect.Value)) {
	if v.Kind() != reflect.Struct {
		return
	}
	nf, vf := v.FieldByName("Name"), v.FieldByName("Value")
	if nf.IsValid() && nf.Kind() == reflect.String && vf.IsValid() && len(path) > 0 {
		visit(strings.Join(path, "."), nf)
		return
	}
	for i := range v.NumField() {
		f := v.Field(i)
		fn := v.Type().Field(i).Name
		if !f.CanInterface() || (fn == "Name" && f.Kind() == reflect.String) {
			continue
		}
		walkTokenLeaves(f, append(path, fn), visit)
	}
}

func TestAutoFillNamesDeriveCanonicalNames(t *testing.T) {
	want := map[string]string{}
	walkTokenLeaves(reflect.ValueOf(DefaultTheme()), nil, func(p string, nf reflect.Value) { want[p] = nf.String() })
	if len(want) == 0 {
		t.Fatal("no token leaves found")
	}
	filled := DefaultTheme()
	walkTokenLeaves(reflect.ValueOf(&filled).Elem(), nil, func(_ string, nf reflect.Value) {
		if nf.CanSet() {
			nf.SetString("")
		}
	})
	AutoFillNames(&filled)
	got := map[string]string{}
	walkTokenLeaves(reflect.ValueOf(filled), nil, func(p string, nf reflect.Value) { got[p] = nf.String() })
	if !reflect.DeepEqual(got, want) {
		t.Errorf("AutoFillNames mismatch: got %d vs want %d", len(got), len(want))
	}
}

type cloneGlowTokens struct{ Glow Color }

func TestOverrideCopiesExtensions(t *testing.T) {
	glow := &cloneGlowTokens{Glow: Color{Name: "clone-glow", Value: "#123456"}}
	th := DefaultTheme()
	th.Extensions = []any{glow}
	ref := RegisterThemeOverride(th)
	glow.Glow.Value = "#ABCDEF"
	css := ThemeOverrideCSS(ref.Hash(), AllThemeOverrides()[ref.Hash()])
	if !strings.Contains(css, "--color-clone-glow") || !strings.Contains(css, "#123456") || strings.Contains(css, "#ABCDEF") {
		t.Errorf("extension aliased: %s", css)
	}
}

func TestOverrideSnapshotCopiesExtensions(t *testing.T) {
	th := DefaultTheme()
	th.Extensions = []any{&cloneGlowTokens{Glow: Color{Name: "snap-glow", Value: "#224466"}}}
	ref := RegisterThemeOverride(th)
	AllThemeOverrides()[ref.Hash()].Extensions[0].(*cloneGlowTokens).Glow.Value = "#FEDCBA"
	css := ThemeOverrideCSS(ref.Hash(), AllThemeOverrides()[ref.Hash()])
	if !strings.Contains(css, "#224466") || strings.Contains(css, "#FEDCBA") {
		t.Errorf("snapshot write leaked: %s", css)
	}
}

func TestThemeCloneIsDeep(t *testing.T) {
	glow := &cloneGlowTokens{Glow: Color{Name: "g", Value: "#111111"}}
	th := DefaultTheme()
	th.DarkColors = map[string]string{"primary": "#222222"}
	th.Knobs = map[string]string{"radius": "4px"}
	th.Extensions = []any{glow, nil, 7}
	c := th.Clone()
	c.DarkColors["primary"], c.Knobs["radius"] = "#333333", "8px"
	c.Extensions[0].(*cloneGlowTokens).Glow.Value = "#444444"
	c.Extensions[1] = "x"
	if th.DarkColors["primary"] != "#222222" || th.Knobs["radius"] != "4px" || glow.Glow.Value != "#111111" || th.Extensions[1] != nil || c.Extensions[2] != 7 {
		t.Fatal("Clone was not deep")
	}
}

func TestUtilityCSSExactRules(t *testing.T) {
	th := DefaultTheme()
	for _, c := range []struct{ class, want string }{
		{"inline", "display: inline;"}, {"flex-row", "flex-direction: row;"},
		{"flex-col", "flex-direction: column;"}, {"flex-wrap", "flex-wrap: wrap;"},
		{"overflow-scroll", "overflow: scroll;"}, {"overflow-clip", ""},
		{"items-start", "align-items: flex-start;"}, {"items-stretch", "align-items: stretch;"}, {"items-bogus", ""},
		{"justify-between", "justify-content: space-between;"}, {"justify-end", "justify-content: flex-end;"}, {"justify-bogus", ""},
		{"w-full", "width: 100%;"}, {"h-full", "height: 100%;"},
		{"w-md", "width: var(--spacing-md);"}, {"h-lg", "height: var(--spacing-lg);"},
		{"px-md", "padding-left: var(--spacing-md); padding-right: var(--spacing-md);"},
		{"py-4", "padding-top: 4px; padding-bottom: 4px;"},
		{"mx-sm", "margin-left: var(--spacing-sm); margin-right: var(--spacing-sm);"},
		{"my-2", "margin-top: 2px; margin-bottom: 2px;"}, {"mt-2", "margin-top: 2px;"},
		{"gap-x-sm", "column-gap: var(--spacing-sm);"}, {"gap-y-sm", "row-gap: var(--spacing-sm);"},
		{"border-2", "border-width: 2px;"}, {"border-md", "border-width: var(--spacing-md);"},
		{"border-primary", "border-color: var(--color-primary);"}, {"border", "border-width: var(--stroke-thin);"},
		{"font-bold", "font-weight: 700;"}, {"font-body", "font-family: var(--font-body);"},
		{"nothing", ""}, {"p-md;x", ""},
	} {
		want := ""
		if c.want != "" {
			want = "." + c.class + " { " + c.want + " }\n"
		}
		if got := GenerateUtilityCSS([]string{c.class}, th); got != want {
			t.Errorf("%q -> %q, want %q", c.class, got, want)
		}
	}
}

func TestThemeValidate_NamesTheBrokenToken(t *testing.T) {
	for _, c := range []struct {
		want  string
		setup func(*Theme)
	}{
		{"Theme.Spacing.MD: Spacing.Name is empty", func(th *Theme) { th.Spacing.MD = Spacing{Value: 8} }},
		{"Theme.Radii.MD: Radius.Name is empty", func(th *Theme) { th.Radii.MD = Radius{Value: 4} }},
		{"Theme.Fonts.Body: Font.Name is empty", func(th *Theme) { th.Fonts.Body = Font{Value: "Inter"} }},
		{`Theme.Fonts.Body: Font.Value is empty (Name="body")`, func(th *Theme) { th.Fonts.Body = Font{Name: "body"} }},
		{"Theme.Breakpoints.MD: Breakpoint.Name is empty", func(th *Theme) { th.Breakpoints.MD = Breakpoint{Value: 768} }},
		{"Theme.Shadows.MD: Shadow.Name is empty", func(th *Theme) { th.Shadows.MD = Shadow{Value: "0 0 1px #000"} }},
		{`Theme.Shadows.MD: Shadow.Value is empty (Name="md")`, func(th *Theme) { th.Shadows.MD = Shadow{Name: "md"} }},
		{"Theme.ZIndex.Modal: ZIndex.Name is empty", func(th *Theme) { th.ZIndex.Modal = ZIndexValue{Value: 10} }},
		{"Theme.Durations.Fast: Duration.Name is empty", func(th *Theme) { th.Durations.Fast = Duration{Value: time.Second} }},
		{"Theme.Easings.EaseOut: Easing.Name is empty", func(th *Theme) { th.Easings.EaseOut = Easing{Value: "ease"} }},
		{`Theme.Easings.EaseOut: Easing.Value is empty (Name="ease-out")`, func(th *Theme) { th.Easings.EaseOut = Easing{Name: "ease-out"} }},
		{"Theme.Typography.Base: FontSize.Name is empty", func(th *Theme) { th.Typography.Base = FontSize{Value: "1rem"} }},
		{`Theme.Typography.Base: FontSize.Value is empty (Name="base")`, func(th *Theme) { th.Typography.Base = FontSize{Name: "base"} }},
		{"Theme.Layout.PageWidth: Size.Name is empty", func(th *Theme) { th.Layout.PageWidth = Size{Value: "60rem"} }},
		{"Theme.FontWeights.Bold: FontWeight.Name is empty", func(th *Theme) { th.FontWeights.Bold = FontWeight{Value: 700} }},
		{`Theme.Strokes.Thin: Stroke.Name is empty (Value="1px"). Run AutoFillNames or set the Name`, func(th *Theme) { th.Strokes.Thin = Stroke{Value: "1px"} }},
		{`Theme.Code.KW: CodeColor.Value is empty (Name="kw"). Leave the token fully zero to fall back, or give it a value`, func(th *Theme) { th.Code.KW = CodeColor{Name: "kw"} }},
		{`Theme.Code.KW: CodeColor.Name is empty (Value="#fff"). Run AutoFillNames or set the Name`, func(th *Theme) { th.Code.KW = CodeColor{Value: "#fff"} }},
	} {
		th := DefaultTheme()
		c.setup(&th)
		if err := th.Validate(); err == nil || err.Error() != c.want {
			t.Errorf("Validate = %v, want %q", err, c.want)
		}
		if msg := stylePanicText(th.MustValidate); msg != "style.Theme: invalid: "+c.want {
			t.Errorf("MustValidate panic = %q, want the Validate error %q", msg, c.want)
		}
	}
}

func stylePanicText(fn func()) (msg string) {
	defer func() {
		if r := recover(); r != nil {
			msg, _ = r.(string)
		}
	}()
	fn()
	return ""
}

type hiddenSlotTokens struct {
	Glow   Color
	secret Color
}

type nilSlotTokens struct {
	Glow *cloneGlowTokens
	More []*cloneGlowTokens
}

func TestExtensionsSkipNilBareAndUnexportedTokens(t *testing.T) {
	hidden := &hiddenSlotTokens{Glow: Color{Value: "#123456"}, secret: Color{Value: "#654321"}}
	th := DefaultTheme()
	th.Extensions = []any{hidden, (*cloneGlowTokens)(nil), Color{Value: "#ABCDEF"}}
	AutoFillNames(&th)
	if hidden.Glow.Name != "glow" || hidden.secret.Name != "" {
		t.Errorf("AutoFillNames named Glow=%q secret=%q, want glow and empty", hidden.Glow.Name, hidden.secret.Name)
	}
	if bare := th.Extensions[2].(Color); bare.Name != "" {
		t.Errorf("an unaddressable bare token was named %q", bare.Name)
	}
	th.Extensions = th.Extensions[:2]
	if err := th.Validate(); err == nil || !strings.Contains(err.Error(), "Theme.Extensions[1]: nil token set") {
		t.Fatalf("Validate with a nil extension = %v, want an error naming Theme.Extensions[1]", err)
	}
	tokens := ThemeToTokens(th)
	if tokens["color-glow"] != "#123456" || len(tokens) != len(ThemeToTokens(DefaultTheme()))+1 {
		t.Errorf("extensions emitted %d tokens with color-glow=%q, want one extra token", len(tokens), tokens["color-glow"])
	}
	th.Extensions[1] = &nilSlotTokens{More: []*cloneGlowTokens{nil}}
	if err := th.Validate(); err != nil {
		t.Fatalf("Validate with an unexported slot and nil pointers inside a token set: %v", err)
	}
}

func TestBareKeyword(t *testing.T) {
	for v, want := range map[string]bool{
		"": true, "inherit": true, "ease-in-out": true,
		"12px": false, "#fff": false, "a,b": false, "calc(": false, "'x'": false, `"x"`: false,
	} {
		if got := BareKeyword(v); got != want {
			t.Errorf("BareKeyword(%q) = %v, want %v", v, got, want)
		}
	}
}
