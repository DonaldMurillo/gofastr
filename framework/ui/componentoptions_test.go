package ui

import (
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/framework/ui/theme"
)

// The real compiler, driven through the emitters the way a host drives
// them: a theme's options reach CSS through CSSCustomProperties
// (:root) and ThemeOverrideCSS (every scope block). Package init
// registered the compiler, so these tests exercise the wiring a real
// app gets.

func rootOptionCSS(o theme.ComponentOptions) string {
	return theme.Default(theme.Overrides{Components: o}).CSSCustomProperties()
}

func TestCompilerEmitsDensityVariables(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		density  theme.Density
		controlH string
		gap      string
	}{
		{theme.Comfortable, "var(--spacing-touch-target)", "var(--spacing-md)"},
		{theme.Compact, "36px", "var(--spacing-sm)"},
	} {
		css := rootOptionCSS(theme.ComponentOptions{Density: tc.density})
		if !strings.Contains(css, "--fui-density-control-h: "+tc.controlH+";") {
			t.Errorf("density %v: control height missing (want %s)", tc.density, tc.controlH)
		}
		if !strings.Contains(css, "--fui-density-gap: "+tc.gap+";") {
			t.Errorf("density %v: gap missing (want %s)", tc.density, tc.gap)
		}
	}
}

func TestCompilerEmitsRadiusVariables(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		radius theme.ButtonRadius
		value  string
	}{
		{theme.Round, "var(--radii-md)"},
		{theme.Square, "0"},
		{theme.Pill, "var(--radii-full)"},
	} {
		css := rootOptionCSS(theme.ComponentOptions{Button: theme.ButtonOptions{Radius: tc.radius}})
		if !strings.Contains(css, "--fui-button-radius: "+tc.value+";") {
			t.Errorf("radius %v: variable missing (want %s)", tc.radius, tc.value)
		}
	}
}

func TestCompilerEmitsFieldVariables(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		layout  theme.FieldLayout
		columns string
		message string
		label   string
	}{
		{theme.Stacked, "minmax(0, 1fr)", "1 / -1", "auto"},
		{theme.Inline, "minmax(8rem, 1fr) minmax(0, 3fr)", "2", "2"},
	} {
		css := rootOptionCSS(theme.ComponentOptions{Field: theme.FieldOptions{Layout: tc.layout}})
		if !strings.Contains(css, "--fui-field-columns: "+tc.columns+";") {
			t.Errorf("layout %v: columns missing (want %s)", tc.layout, tc.columns)
		}
		if !strings.Contains(css, "--fui-field-message-column: "+tc.message+";") {
			t.Errorf("layout %v: message column missing (want %s)", tc.layout, tc.message)
		}
		if !strings.Contains(css, "--fui-field-label-row: "+tc.label+";") {
			t.Errorf("layout %v: hinted label row missing (want %s)", tc.layout, tc.label)
		}
	}
	// The inline control track's minimum is zero: an auto-min track
	// sizes to the control's intrinsic width, so a long value forces
	// overflow instead of scrolling inside the control.
	if css := rootOptionCSS(theme.ComponentOptions{Field: theme.FieldOptions{Layout: theme.Inline}}); !strings.Contains(css, "minmax(0, 3fr)") {
		t.Error("the inline control track must be minmax(0, …), never auto")
	}
}

func TestCompilerEmitsFieldRadiusVariables(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		radius theme.FieldRadius
		value  string
	}{
		{theme.FieldRound, "var(--radii-md)"},
		{theme.FieldSquare, "0"},
	} {
		css := rootOptionCSS(theme.ComponentOptions{Field: theme.FieldOptions{Radius: tc.radius}})
		if !strings.Contains(css, "--fui-field-radius: "+tc.value+";") {
			t.Errorf("field radius %v: variable missing (want %s)", tc.radius, tc.value)
		}
	}
}

func TestCompilerEmitsTreatmentVariables(t *testing.T) {
	for _, tc := range []struct {
		treatment theme.ButtonTreatment
		bg, fg    string
		border    string
	}{
		{theme.Filled, "var(--color-primary)", "var(--color-primary-fg)", buttonEdge},
		{theme.Outline, "transparent", "var(--color-primary)", "var(--color-primary)"},
		{theme.Soft, "color-mix(in oklab, var(--color-primary) 15%, transparent)", "var(--color-primary)", buttonEdge},
	} {
		css := rootOptionCSS(theme.ComponentOptions{Button: theme.ButtonOptions{Treatment: tc.treatment}})
		for _, variant := range []struct {
			name, colour, fgFill string
		}{
			// Each treated variant's ink is its OWN token: the danger
			// trio's filled foreground is --color-danger-fg, never the
			// primary's. Borrowing --color-primary-fg was the defect
			// that made every light-primary host (amber, pastel) paint
			// an unreadable filled danger button, so the expectation is
			// written per variant, not derived by substitution.
			{"primary", "var(--color-primary)", "var(--color-primary-fg)"},
			{"danger", "var(--color-danger)", "var(--color-danger-fg)"},
		} {
			bg := strings.ReplaceAll(tc.bg, "var(--color-primary)", variant.colour)
			fg := variant.fgFill
			if tc.treatment != theme.Filled {
				fg = variant.colour
			}
			border := strings.ReplaceAll(tc.border, "var(--color-primary)", variant.colour)
			for name, want := range map[string]string{
				"--fui-button-" + variant.name + "-bg":     bg,
				"--fui-button-" + variant.name + "-fg":     fg,
				"--fui-button-" + variant.name + "-border": border,
			} {
				if !strings.Contains(css, name+": "+want+";") {
					t.Errorf("treatment %v: %s missing (want %s)", tc.treatment, name, want)
				}
			}
		}
	}
	// The un-prefixed trio is gone: a rule reading --fui-button-bg
	// would fall back to nothing and draw an uncoloured button.
	def := rootOptionCSS(theme.DefaultOptions)
	for _, gone := range []string{"--fui-button-bg:", "--fui-button-fg:", "--fui-button-border:"} {
		if strings.Contains(def, gone) {
			t.Errorf("the un-prefixed trio %s still ships", gone)
		}
	}
}

// A complete option set declares every variable at :root: this is the
// vocabulary the component stylesheets will consume, all of it, in one
// block.
func TestCompilerEmitsTheCompleteSetAtRoot(t *testing.T) {
	t.Parallel()
	css := rootOptionCSS(theme.DefaultOptions)
	for _, name := range []string{
		"--fui-density-control-h", "--fui-density-gap",
		"--fui-button-radius",
		"--fui-button-primary-bg", "--fui-button-primary-fg", "--fui-button-primary-border",
		"--fui-button-danger-bg", "--fui-button-danger-fg", "--fui-button-danger-border",
		"--fui-field-columns", "--fui-field-message-column", "--fui-field-label-row", "--fui-field-radius",
	} {
		if !strings.Contains(css, name+":") {
			t.Errorf("complete option set missing %s", name)
		}
	}
}

// The :root floor: a theme with no Components of its own — a bare
// style.DefaultTheme (what a host with no App.Theme gets), or the
// `gofastr theme init` scaffold — still emits the framework's complete
// default option set at :root, because this package registered it with
// the compiler. Without the floor the ui-button rules reading
// var(--fui-button-primary-bg) and kin resolve to nothing and a primary
// CTA renders as an unstyled text label (review finding 1).
func TestOptionlessThemeCarriesTheRootFloor(t *testing.T) {
	t.Parallel()
	css := style.DefaultTheme().CSSCustomProperties()
	for _, want := range []string{
		"--fui-density-control-h: var(--spacing-touch-target);",
		"--fui-density-gap: var(--spacing-md);",
		"--fui-button-radius: var(--radii-md);",
		"--fui-button-primary-bg: var(--color-primary);",
		"--fui-button-primary-fg: var(--color-primary-fg);",
		"--fui-button-primary-border: var(--ui-button-edge, transparent);",
		"--fui-button-danger-bg: var(--color-danger);",
		"--fui-button-danger-fg: var(--color-danger-fg);",
		"--fui-button-danger-border: var(--ui-button-edge, transparent);",
	} {
		if !strings.Contains(css, want) {
			t.Errorf("optionless theme's :root floor missing %s\nroot options block:\n%s", want, css)
		}
	}
	// The floor is a default, not an override: a theme that carries
	// its own options emits those values, not the defaults'.
	compact := rootOptionCSS(theme.ComponentOptions{Density: theme.Compact})
	if !strings.Contains(compact, "--fui-density-control-h: 36px;") {
		t.Error("a compact theme did not emit its own control height")
	}
	if strings.Contains(compact, "--fui-density-control-h: var(--spacing-touch-target);") {
		t.Error("the default floor overrode a theme's own compact option")
	}
}

// A partial root map — Components{"density": "compact"}, the shape the
// `gofastr theme init` scaffold invites ("declare Components only to
// deviate") — must keep the rest of the default floor at :root. When
// the floor applied only to an EMPTY map, this theme emitted the
// density pair and nothing else: no --fui-button-primary-* trio and no
// --fui-field-*, so primary and danger buttons drew with no fill and
// Validate still returned nil.
func TestPartialRootThemeKeepsDefaultFloor(t *testing.T) {
	t.Parallel()
	th := style.DefaultTheme()
	th.Components = map[string]string{"density": "compact"}
	css := th.CSSCustomProperties()
	for _, want := range []string{
		"--fui-density-control-h: 36px;",
		"--fui-button-primary-bg: var(--color-primary);",
		"--fui-button-danger-bg: var(--color-danger);",
		"--fui-button-radius: var(--radii-md);",
		"--fui-field-radius: var(--radii-md);",
		"--fui-field-columns: minmax(0, 1fr);",
	} {
		if !strings.Contains(css, want) {
			t.Errorf("partial Components dropped %s from the :root floor:\n%s", want, css)
		}
	}
	if strings.Contains(css, "--fui-density-control-h: var(--spacing-touch-target);") {
		t.Error("the default floor overrode the theme's own compact density")
	}
}

// A scoped theme with no options declares the complete default set,
// the same floor :root gets. This replaced an earlier contract in which
// an optionless scope emitted nothing and inherited its parent's
// variables: those variables arrive already resolved against the
// parent's palette (var() computes where it is declared), so a scope
// with its own palette drew the parent's colours. Unset keys now reset
// to the framework defaults at every boundary instead of inheriting an
// enclosing scope's choice, which is what theme.Default themes already
// did.
func TestOptionlessScopeDeclaresDefaults(t *testing.T) {
	t.Parallel()
	css := style.ThemeOverrideCSS("probe", style.Theme{})
	for _, want := range []string{
		"--fui-density-control-h: var(--spacing-touch-target);",
		"--fui-button-radius: var(--radii-md);",
		"--fui-button-primary-bg: var(--color-primary);",
		"--fui-field-radius: var(--radii-md);",
	} {
		if !strings.Contains(css, want) {
			t.Errorf("optionless scope block missing default %s:\n%s", want, css)
		}
	}
}

// paletteOnlyTheme is examples/meridian's ink band in miniature: a
// scoped override built from style.DefaultTheme with its own primary
// pair and a dark palette, and no Components of its own.
func paletteOnlyTheme() style.Theme {
	th := style.DefaultTheme()
	th.Colors.Primary.Value = "#8B80F2"
	th.Colors.PrimaryFg.Value = "#15141B"
	th.DarkColors = map[string]string{"primary": "#8B80F2", "primary-fg": "#15141B"}
	return th
}

// A palette-only scope must still re-declare the palette-referencing
// option variables. --fui-button-primary-bg: var(--color-primary)
// resolves where it is declared, so with the declaration only at :root
// a primary button inside ui.Themed(inkBand, …) drew the ROOT's primary
// (indigo, white ink) instead of the scope's.
func TestPaletteOnlyScopeRebindsOptions(t *testing.T) {
	t.Parallel()
	css := style.ThemeOverrideCSS("h", paletteOnlyTheme())
	for _, probe := range []struct{ block, opener string }{
		{"light", ".cui-theme-h {\n"},
		{"explicit dark", "\n[data-color-scheme=\"dark\"] .cui-theme-h {\n"},
		{"media dark", "  :root:not([data-color-scheme=\"light\"]) .cui-theme-h {\n"},
		{"nearest light", "  :root :scope .cui-theme-h {\n"},
	} {
		i := strings.Index(css, probe.opener)
		if i < 0 {
			t.Fatalf("%s scope block missing its opener %q in:\n%s", probe.block, probe.opener, css)
		}
		end := strings.Index(css[i:], "\n}")
		if end < 0 {
			t.Fatalf("%s scope block missing its closer in:\n%s", probe.block, css)
		}
		body := css[i : i+end]
		for _, want := range []string{
			"--fui-button-primary-bg: var(--color-primary);",
			"--fui-button-primary-fg: var(--color-primary-fg);",
			"--fui-button-danger-bg: var(--color-danger);",
		} {
			if !strings.Contains(body, want) {
				t.Errorf("%s scope block missing %s:\n%s", probe.block, want, body)
			}
		}
	}
}

func TestCompilerEmitsOptionsInsideScopeBlocks(t *testing.T) {
	t.Parallel()
	th := theme.Default(theme.Overrides{Components: theme.ComponentOptions{
		Density: theme.Compact,
		Button:  theme.ButtonOptions{Treatment: theme.Outline, Radius: theme.Square},
	}})
	ref := style.RegisterThemeOverride(th)
	css := style.ThemeOverrideCSS(ref.Hash(), th)
	// Every light and dark scope block re-declares the options:
	// every boundary is where the var() references must compute.
	for _, probe := range []struct{ block, opener string }{
		{"light", ".cui-theme-" + ref.Hash() + " {\n"},
		{"explicit dark", "\n[data-color-scheme=\"dark\"] .cui-theme-" + ref.Hash() + " {\n"},
		{"media dark", "  :root:not([data-color-scheme=\"light\"]) .cui-theme-" + ref.Hash() + " {\n"},
		{"nearest light", "  :root :scope .cui-theme-" + ref.Hash() + " {\n"},
	} {
		i := strings.Index(css, probe.opener)
		if i < 0 {
			t.Fatalf("%s scope block missing its opener %q in:\n%s", probe.block, probe.opener, css)
		}
		end := strings.Index(css[i:], "\n}")
		if end < 0 {
			t.Fatalf("%s scope block missing its closer in:\n%s", probe.block, css)
		}
		body := css[i : i+end]
		for _, want := range []string{
			"--fui-density-control-h: 36px;",
			"--fui-button-radius: 0;",
			"--fui-button-primary-bg: transparent;",
			"--fui-button-primary-border: var(--color-primary);",
			"--fui-button-danger-bg: transparent;",
			"--fui-button-danger-border: var(--color-danger);",
		} {
			if !strings.Contains(body, want) {
				t.Errorf("%s scope block missing %s:\n%s", probe.block, want, body)
			}
		}
	}
}

// Unknown option keys and values panic at emit, not silently drop:
// the map is data that crossed a boundary.
func TestCompilerPanicsOnNonMemberValue(t *testing.T) {
	t.Parallel()
	defer func() {
		if recover() == nil {
			t.Error("a non-member option value emitted without a panic")
		}
	}()
	th := theme.Default()
	th.Components["density"] = "cozy"
	_ = th.CSSCustomProperties()
}

// Unknown option KEYS panic at emit too, not silently drop: the map
// is data that crossed a boundary.
func TestCompilerPanicsOnUnknownOption(t *testing.T) {
	t.Parallel()
	defer func() {
		if recover() == nil {
			t.Error("an unknown option key emitted without a panic")
		}
	}()
	th := theme.Default()
	th.Components["banana.split"] = "ripe"
	_ = th.CSSCustomProperties()
}

// With the real compiler registered (this package's init), Validate
// runs it, so an unknown vocabulary fails at boot instead of
// detonating as a panic inside the first request. The value here is
// grammar-clean — "cozy" is one lowercase word — so only the
// vocabulary check can catch it.
func TestValidateCatchesUnknownVocabularyAtBoot(t *testing.T) {
	t.Parallel()
	th := theme.Default()
	th.Components["density"] = "cozy"
	err := th.Validate()
	if err == nil || !strings.Contains(err.Error(), "density") {
		t.Fatalf("Validate must name the unknown option at boot; got %v", err)
	}
}

// The theme's own hash separates option sets under the REAL compiler,
// so a per-theme cache or URL keyed on ThemeHash never serves one
// option set's CSS under another's key.
func TestThemeHashSeparatesOptionsUnderRealCompiler(t *testing.T) {
	t.Parallel()
	filled := theme.Default()
	outline := theme.Default(theme.Overrides{Components: theme.ComponentOptions{
		Button: theme.ButtonOptions{Treatment: theme.Outline},
	}})
	if style.ThemeHash(filled) == style.ThemeHash(outline) {
		t.Error("equal tokens with different treatments hash identically")
	}
}

// The sheet consumes what the compiler emits: the base rule reads the
// density height, or comfortable and compact would draw the same
// button. Pinned here because the compiler tests never read the sheet.
func TestButtonSheetConsumesTheDensityHeight(t *testing.T) {
	t.Parallel()
	css := buttonCSS(theme.Default())
	if !strings.Contains(css, "min-height: var(--fui-density-control-h)") {
		t.Fatal("the button base rule does not read --fui-density-control-h: density cannot change the control height")
	}
}
