package ui

import (
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/store"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core-ui/widget"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
	"github.com/DonaldMurillo/gofastr/framework/i18nui"
	"github.com/DonaldMurillo/gofastr/framework/ui/theme"
)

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
	for _, css := range sheets {
		mustContainS(t, css, "@media (pointer: coarse)")
	}
}

func TestStepRailMetaLinkActiveAndMobileStretch(t *testing.T) {
	t.Parallel()
	html := string(StepRail(StepRailConfig{
		Title: "Deploy", ActiveIndex: 1, Meta: "Docs", MetaHref: "/docs/",
		Items: []StepRailItem{{Number: "01", Anchor: "one", Label: "One"}, {Number: "02", Anchor: "two", Label: "Two"}},
	}))
	mustContainS(t, html, `class="fui-step-rail__item" data-state="current"`)
	css := sheetCSS(&stepRailStyle)
	mustContainS(t, css, `[data-cui-comp="ui-step-rail"] .fui-step-rail__meta a`, `[data-cui-comp="ui-step-rail"] .fui-step-rail__item[data-state="current"] .fui-step-rail__link`, `[data-cui-comp="ui-step-rail"] .fui-step-rail__item[data-state="current"] .fui-step-rail__num`, `color: var(--color-text, currentColor);`, `font-weight: var(--font-weight-semibold);`, `align-self: stretch;`, `inline-size: 100%;`)
}

func TestTouchTargetsFloorOnCoarsePointers(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"tree": sheetCSS(&treeStyle), "drawerbar": sheetCSS(&drawerBarStyle), "copybutton": sheetCSS(&copyButtonStyle), "counter": sheetCSS(&counterStyle),
		"themetoggle": sheetCSS(&themeToggleStyle), "carousel": sheetCSS(&carouselStyle),
	}
	for _, css := range cases {
		mustContainS(t, css, "var(--spacing-touch-target, 44px)", "(pointer: coarse)")
	}
}

var firstID = regexp.MustCompile(`\sid="([^"]*)"`)

func TestAutoIDsMatchInAnIsland(t *testing.T) {
	t.Parallel()
	slides := []CarouselSlide{{Content: render.Text("a")}}
	comps := map[string]func(context.Context) render.HTML{
		"carousel": func(ctx context.Context) render.HTML {
			return Carousel(CarouselConfig{Label: "Tour", Slides: slides, Ctx: ctx})
		},
		"repeater": func(ctx context.Context) render.HTML {
			return Repeater(RepeaterConfig{Name: "rows", Label: "Rows", Ctx: ctx,
				Template: func(int) render.HTML { return render.Text("row") }})
		},
		"counter": func(ctx context.Context) render.HTML { return Counter(CounterConfig{SignalName: "n", Ctx: ctx}) },
	}
	for name, comp := range comps {
		page := render.WithIDScope(context.Background())
		comp(page) // the same component above the island takes an id first
		ssr := firstID.FindStringSubmatch(string(comp(render.WithIDNamespace(page, "cart"))))
		rpc := firstID.FindStringSubmatch(string(comp(render.WithIDNamespace(context.Background(), "cart"))))
		failIf(t, ssr == nil || rpc == nil || ssr[1] != rpc[1], "%s: page id %v, RPC id %v", name, ssr, rpc)
	}
}

func TestRepeaterReservesExplicitID(t *testing.T) {
	t.Parallel()
	page := render.WithIDScope(context.Background())
	row := func(int) render.HTML { return render.Text("row") }
	first := string(Repeater(RepeaterConfig{ID: "rep", Name: "a", Label: "A", Ctx: page, Template: row}))
	second := string(Repeater(RepeaterConfig{Name: "b", Label: "B", Ctx: page, Template: row}))
	a, b := firstID.FindStringSubmatch(first), firstID.FindStringSubmatch(second)
	fatalIf(t, a == nil || b == nil || a[1] == b[1], "explicit repeater id %v, auto repeater id %v; want them to differ", a, b)
}

func TestWrittenIDsWinOnAPage(t *testing.T) {
	t.Parallel()
	row := func(int) render.HTML { return render.Text("row") }
	cases := map[string]func(context.Context) (render.HTML, render.HTML){
		"form repeater": func(ctx context.Context) (render.HTML, render.HTML) {
			return FormRepeater(FormRepeaterConfig{Name: "rep", Ctx: ctx}),
				Repeater(RepeaterConfig{Name: "other", Label: "Other", Ctx: ctx, Template: row})
		},
		"animated counter": func(ctx context.Context) (render.HTML, render.HTML) {
			return AnimatedCounter(AnimatedCounterConfig{ID: "counter", To: 1, Ctx: ctx}),
				Counter(CounterConfig{SignalName: "n", Ctx: ctx})
		},
	}
	for name, render2 := range cases {
		ids := render.NewRegionBatch(render.WithIDScope(context.Background()), 1)
		explicit, auto := render2(ids.Context(0))
		page := explicit + auto
		ids.ReserveRendered(0, page)
		page = ids.Settle(0)(page)
		got := firstID.FindAllStringSubmatch(string(page), -1)
		seen := map[string]bool{}
		for _, m := range got {
			mustTrue(t, !seen[m[1]], "%s: id %q repeats on the page", name, m[1])
			seen[m[1]] = true
		}
	}
}

var systemID = regexp.MustCompile(`data-hui-system-id="([^"]*)"`)

func TestBannerIdentityIsStable(t *testing.T) {
	t.Parallel()
	id := func(title string) string {
		m := systemID.FindStringSubmatch(string(Banner(BannerConfig{Title: title, Dismissible: true, Ctx: context.Background()})))
		fatalIf(t, m == nil, "banner has no system id")
		return m[1]
	}
	if a, b := id("Notice"), id("Notice"); a != b {
		t.Errorf("two renders of one banner: %q then %q", a, b)
	}
	mustTrue(t, id("Notice") != id("Other"), "two messages share an identity")
}

var loadedFlagAssign = regexp.MustCompile(`loadedModules[^;]*?(\[[^\]]*\]|\.[A-Za-z_$][\w$]*)\s*=\s*(true|!0)`)

func flagBeforeInstall(src string) string {
	am := loadedFlagAssign.FindStringIndex(src)
	if am == nil {
		return "never sets its loaded flag"
	}
	if inst := strings.Index(src, "addEventListener"); inst != -1 && inst < am[0] {
		return "installs a listener before setting its loaded flag"
	}
	return ""
}

func TestFlagBeforeInstallReadsTheWriteNotTheInit(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, src string
		ok        bool
	}{
		{"init at top, flag at end", `NS.loadedModules = NS.loadedModules || {}; document.addEventListener('click', f); NS.loadedModules[NAME] = true;`, false},
		{"flag first", `NS.loadedModules = NS.loadedModules || {}; NS.loadedModules[NAME] = true; document.addEventListener('click', f);`, true},
		{"one-liner adapter form", `(NS.loadedModules = NS.loadedModules || {})[NAME] = true; document.addEventListener('click', f);`, true},
		{"kernel dotted form, minified", `(window.__gofastr.loadedModules||={}).reveal=!0;document.addEventListener("click",f)`, true},
		{"no flag at all", `document.addEventListener('click', f);`, false},
	}
	for _, c := range cases {
		mustEq(t, flagBeforeInstall(c.src) == "", c.ok)
	}
}

func TestActionAdaptersRequireThePrimitive(t *testing.T) {
	t.Parallel()
	for name := range map[string]struct{}{"optimisticaction": {}, "toggleaction": {}} {
		if _, ok := registry.LookupBehavior(name); ok {
			t.Fatalf("%s is still registered: the headless action module owns the button; delete the adapter with its source", name)
		}
	}
}

func TestActionAdaptersSetLoadedFlagBeforeInstalling(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"optimisticaction", "toggleaction"} {
		if _, ok := registry.LookupBehavior(name); ok {
			t.Fatalf("%s is still registered: the headless action module owns the button", name)
		}
	}
}

func TestOwnModulesAreRegistered(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"filedropzone", "searchinput", "lightbox"} {
		if _, ok := registry.LookupBehavior(name); !ok {
			t.Errorf("%s is not registered: framework/ui owns this behaviour (its .js sits beside the component)", name)
		}
	}
}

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
		mustContainS(t, css, "--fui-density-control-h: "+tc.controlH+";", "--fui-density-gap: "+tc.gap+";")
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
		mustContainS(t, css, "--fui-button-radius: "+tc.value+";")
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
		mustContainS(t, css, "--fui-field-columns: "+tc.columns+";", "--fui-field-message-column: "+tc.message+";", "--fui-field-label-row: "+tc.label+";")
	}
	mustContainS(t, rootOptionCSS(theme.ComponentOptions{Field: theme.FieldOptions{Layout: theme.Inline}}), "minmax(0, 3fr)")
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
		mustContainS(t, css, "--fui-field-radius: "+tc.value+";")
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
		for _, variant := range []struct{ name, colour, fgFill string }{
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
				mustContainS(t, css, name+": "+want+";")
			}
		}
	}
	def := rootOptionCSS(theme.DefaultOptions)
	mustNotContainS(t, def, "--fui-button-bg:", "--fui-button-fg:", "--fui-button-border:")
}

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
		mustContainS(t, css, name+":")
	}
}

func TestOptionlessThemeCarriesTheRootFloor(t *testing.T) {
	t.Parallel()
	css := style.DefaultTheme().CSSCustomProperties()
	mustContainS(t, css, "--fui-density-control-h: var(--spacing-touch-target);", "--fui-density-gap: var(--spacing-md);", "--fui-button-radius: var(--radii-md);", "--fui-button-primary-bg: var(--color-primary);", "--fui-button-primary-fg: var(--color-primary-fg);", "--fui-button-primary-border: var(--ui-button-edge, transparent);", "--fui-button-danger-bg: var(--color-danger);", "--fui-button-danger-fg: var(--color-danger-fg);", "--fui-button-danger-border: var(--ui-button-edge, transparent);")
	compact := rootOptionCSS(theme.ComponentOptions{Density: theme.Compact})
	mustContainS(t, compact, "--fui-density-control-h: 36px;")
	mustNotContainS(t, compact, "--fui-density-control-h: var(--spacing-touch-target);")
}

func TestPartialRootThemeKeepsDefaultFloor(t *testing.T) {
	t.Parallel()
	th := style.DefaultTheme()
	th.Components = map[string]string{"density": "compact"}
	css := th.CSSCustomProperties()
	mustContainS(t, css, "--fui-density-control-h: 36px;", "--fui-button-primary-bg: var(--color-primary);", "--fui-button-danger-bg: var(--color-danger);", "--fui-button-radius: var(--radii-md);", "--fui-field-radius: var(--radii-md);", "--fui-field-columns: minmax(0, 1fr);")
	mustNotContainS(t, css, "--fui-density-control-h: var(--spacing-touch-target);")
}

func TestOptionlessScopeDeclaresDefaults(t *testing.T) {
	t.Parallel()
	css := style.ThemeOverrideCSS("probe", style.Theme{})
	mustContainS(t, css, "--fui-density-control-h: var(--spacing-touch-target);", "--fui-button-radius: var(--radii-md);", "--fui-button-primary-bg: var(--color-primary);", "--fui-field-radius: var(--radii-md);")
}

func paletteOnlyTheme() style.Theme {
	th := style.DefaultTheme()
	th.Colors.Primary.Value = "#8B80F2"
	th.Colors.PrimaryFg.Value = "#15141B"
	th.DarkColors = map[string]string{"primary": "#8B80F2", "primary-fg": "#15141B"}
	return th
}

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
		fatalIf(t, i < 0, "%s scope block missing its opener %q in:\n%s", probe.block, probe.opener, css)
		end := strings.Index(css[i:], "\n}")
		fatalIf(t, end < 0, "%s scope block missing its closer in:\n%s", probe.block, css)
		body := css[i : i+end]
		mustContainS(t, body, "--fui-button-primary-bg: var(--color-primary);", "--fui-button-primary-fg: var(--color-primary-fg);", "--fui-button-danger-bg: var(--color-danger);")
	}
}

func TestCompilerEmitsOptionsInsideScopeBlocks(t *testing.T) {
	t.Parallel()
	th := theme.Default(theme.Overrides{Components: theme.ComponentOptions{Density: theme.Compact, Button: theme.ButtonOptions{Treatment: theme.Outline, Radius: theme.Square}}})
	ref := style.RegisterThemeOverride(th)
	css := style.ThemeOverrideCSS(ref.Hash(), th)
	for _, probe := range []struct{ block, opener string }{
		{"light", ".cui-theme-" + ref.Hash() + " {\n"},
		{"explicit dark", "\n[data-color-scheme=\"dark\"] .cui-theme-" + ref.Hash() + " {\n"},
		{"media dark", "  :root:not([data-color-scheme=\"light\"]) .cui-theme-" + ref.Hash() + " {\n"},
		{"nearest light", "  :root :scope .cui-theme-" + ref.Hash() + " {\n"},
	} {
		i := strings.Index(css, probe.opener)
		fatalIf(t, i < 0, "%s scope block missing its opener %q in:\n%s", probe.block, probe.opener, css)
		end := strings.Index(css[i:], "\n}")
		fatalIf(t, end < 0, "%s scope block missing its closer in:\n%s", probe.block, css)
		body := css[i : i+end]
		mustContainS(t, body, "--fui-density-control-h: 36px;", "--fui-button-radius: 0;", "--fui-button-primary-bg: transparent;", "--fui-button-primary-border: var(--color-primary);", "--fui-button-danger-bg: transparent;", "--fui-button-danger-border: var(--color-danger);")
	}
}

func TestCompilerPanicsOnNonMemberValue(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() {
		th := theme.Default()
		th.Components["density"] = "cozy"
		_ = th.CSSCustomProperties()
	})
}

func TestCompilerPanicsOnUnknownOption(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() {
		th := theme.Default()
		th.Components["banana.split"] = "ripe"
		_ = th.CSSCustomProperties()
	})
}

func TestValidateCatchesUnknownVocabularyAtBoot(t *testing.T) {
	t.Parallel()
	th := theme.Default()
	th.Components["density"] = "cozy"
	err := th.Validate()
	fatalIf(t, err == nil || !strings.Contains(err.Error(), "density"), "Validate must name the unknown option at boot; got %v", err)
}

func TestThemeHashSeparatesOptionsUnderRealCompiler(t *testing.T) {
	t.Parallel()
	filled := theme.Default()
	outline := theme.Default(theme.Overrides{Components: theme.ComponentOptions{Button: theme.ButtonOptions{Treatment: theme.Outline}}})
	mustTrue(t, style.ThemeHash(filled) != style.ThemeHash(outline), "equal tokens with different treatments hash identically")
}

func TestButtonSheetConsumesTheDensityHeight(t *testing.T) {
	t.Parallel()
	css := buttonCSS(theme.Default())
	mustContainS(t, css, "min-height: var(--fui-density-control-h)")
}

func frenchWords(words map[i18n.Phrase]string) context.Context {
	cat := i18n.NewMapCatalog()
	for p, text := range words {
		cat.Set("fr", p.Key(), i18n.Message{Text: text})
	}
	ctx := i18n.WithContext(context.Background(), i18n.Locale{Tag: "fr"})
	return i18n.WithTranslator(ctx, i18n.NewTranslator(cat, "en"))
}

func TestDefaultLabelsSpeakCtx(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		phrase  i18n.Phrase
		french  string
		english string
		render  func(ctx context.Context) render.HTML
	}{
		{"markdown code block", i18nui.CodeBlockCopy, "copier", "copy", func(ctx context.Context) render.HTML {
			return Markdown(MarkdownConfig{Ctx: ctx, Source: "```go\nx := 1\n```\n"})
		}},
		{"code tabs", i18nui.CodeBlockCopy, "copier", "copy", func(ctx context.Context) render.HTML {
			return CodeTabs(CodeTabsConfig{Ctx: ctx, Name: "t"}, CodeSample{Label: "Go", Language: "go", Code: "x := 1"})
		}},
		{"avatar group", i18nui.AvatarGroupLabel, "Avatars du groupe", "Avatars", func(ctx context.Context) render.HTML {
			return AvatarGroup(AvatarGroupConfig{Ctx: ctx, Avatars: []AvatarConfig{{Name: "Ada"}}})
		}},
		{"avatar overflow", i18nui.AvatarGroupMore, "{{count}} de plus", "1 more", func(ctx context.Context) render.HTML {
			return AvatarGroup(AvatarGroupConfig{Ctx: ctx, Max: 1, Avatars: []AvatarConfig{{Name: "Ada"}, {Name: "Grace"}}})
		}},
		{"content row sidebar", i18nui.ContentRowSidebar, "Barre latérale", "Sidebar", func(ctx context.Context) render.HTML {
			return ContentRow(ContentRowConfig{Ctx: ctx, Sidebar: render.Text("nav")}, render.Text("main"))
		}},
		{"content row aside", i18nui.ContentRowAside, "Contexte", "Context", func(ctx context.Context) render.HTML {
			return ContentRow(ContentRowConfig{Ctx: ctx, Aside: render.Text("aside")}, render.Text("main"))
		}},
		{"gallery", i18nui.GalleryLabel, "Galerie d'images", "Image gallery", func(ctx context.Context) render.HTML {
			return Gallery(GalleryConfig{Ctx: ctx, Items: []GalleryItem{{Src: "/a.png", Alt: "A"}}})
		}},
		{"list detail back", i18nui.ListDetailBack, "Retour", "Back", func(ctx context.Context) render.HTML {
			return ListDetail(ListDetailConfig{Ctx: ctx, ListLabel: "Inbox", MobileSinglePane: true, BackHref: "/inbox"})
		}},
		{"network retry", i18nui.NetworkRetryTitle, "Connexion perdue", "Connection lost", func(ctx context.Context) render.HTML {
			return NetworkRetryBanner(NetworkRetryBannerConfig{Ctx: ctx, HealthEndpoint: "/healthz"})
		}},
		{"step rail", i18nui.StepRailLabel, "Étapes de la page", "Page steps", func(ctx context.Context) render.HTML {
			return StepRail(StepRailConfig{Ctx: ctx, Items: []StepRailItem{{Number: "1", Anchor: "a", Label: "One"}}})
		}},
		{"toc sheet", i18nui.HuiTableOfContentsLabel, "Sur cette page", "On this page", func(ctx context.Context) render.HTML {
			return TableOfContents(TOCConfig{Ctx: ctx, PhoneSheet: true, Items: []TOCItem{{ID: "a", Label: "A", Level: 2}}})
		}},
		{"sidebar trigger", i18nui.SidebarOpenDrawer, "Ouvrir la navigation", "Open navigation", func(ctx context.Context) render.HTML {
			return SidebarDrawerTrigger(SidebarConfig{Ctx: ctx, DrawerName: "nav-drawer"})
		}},
		{"network retry tone", i18nui.ToneWarning, "Attention", "Warning", func(ctx context.Context) render.HTML {
			return NetworkRetryBanner(NetworkRetryBannerConfig{Ctx: ctx, HealthEndpoint: "/healthz"})
		}},
		{"rating choice", i18nui.HuiRatingChoice, "{{n}} sur {{max}}", "3 out of 5", func(ctx context.Context) render.HTML {
			return RatingInput(RatingConfig{Ctx: ctx, Name: "r", Label: "Note", Max: 5})
		}},
		{"tag input remove", i18nui.TagRemoveLabelled, "Retirer {{label}}", "Remove go", func(ctx context.Context) render.HTML {
			return TagInput(TagInputConfig{Ctx: ctx, Name: "tags", Label: "Tags", Values: []string{"go"}})
		}},
		{"range slider thumb", i18nui.HuiRangeLow, "{{label}} minimum", "Minimum Prix", func(ctx context.Context) render.HTML {
			return RangeSlider(RangeSliderConfig{Ctx: ctx, Name: "p", Label: "Prix"})
		}},
		{"back to top", i18nui.HuiBackToTop, "Retour en haut", "Back to top", func(ctx context.Context) render.HTML { return BackToTop(BackToTopConfig{Ctx: ctx}) }},
		{"avatar status", i18nui.AvatarStatusOnline, "En ligne", `aria-label="Online"`, func(ctx context.Context) render.HTML {
			return Avatar(AvatarConfig{Ctx: ctx, Name: "Ada", Status: AvatarOnline})
		}},
		{"avatar group status", i18nui.AvatarStatusBusy, "Occupé", `aria-label="Busy"`, func(ctx context.Context) render.HTML {
			return AvatarGroup(AvatarGroupConfig{Ctx: ctx, Avatars: []AvatarConfig{{Name: "Ada", Status: AvatarBusy}}})
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fr := string(c.render(frenchWords(map[i18n.Phrase]string{c.phrase: c.french})))
			want := strings.NewReplacer("{{count}}", "1", "{{n}}", "3", "{{max}}", "5", "{{label}}", "Prix").Replace(c.french)
			if c.phrase == i18nui.TagRemoveLabelled {
				want = strings.ReplaceAll(c.french, "{{label}}", "go")
			}
			mustContainS(t, fr, render.Escape(want))
			en := string(c.render(nil))
			mustContainS(t, en, c.english)
		})
	}
}

func TestNumbersSpeakCtx(t *testing.T) {
	t.Parallel()
	ar := i18n.WithContext(context.Background(), i18n.Locale{Tag: "ar-EG"})
	slider := string(Slider(SliderConfig{Ctx: ar, Name: "v", Label: "Volume", Min: 0, Max: 40, Value: 10, ShowEdgeLabels: true}))
	mustContainS(t, slider, "٤٠")
	tree := string(JSONViewer(JSONViewerConfig{Ctx: ar, Value: []any{1, 2, 3}}))
	mustContainS(t, tree, "٣")
	cat := i18n.NewMapCatalog()
	cat.Set("ar-EG", i18nui.DropzoneMaxSize.Key(), i18n.Message{Text: "الحد {{n}} ميغابايت."})
	arCat := i18n.WithTranslator(ar, i18n.NewTranslator(cat, "en"))
	drop := string(FileDropzone(FileDropzoneConfig{Ctx: arCat, Name: "f", Label: "Files", MaxSizeMB: 25}))
	mustContainS(t, drop, "٢٥")
	rail := string(AnchoredRail(AnchoredRailConfig{Ctx: ar, Label: "Sections", Items: []RailItem{{Anchor: "a", Text: "A", Count: 7}}}))
	mustContainS(t, rail, "٧")
	rows := string(FilterRows(FilterRowsConfig{Ctx: ar, ID: "fr", FieldName: "f", OpName: "o", ValueName: "v",
		Legend: "Filters", FieldLabel: "Field", OpLabel: "Op", ValueLabel: "Value"}))
	mustContainS(t, rows, "Value ١", `id="fr-1-v"`)
}

func TestStandaloneDocumentIncludesOnlyRenderedComponentCSS(t *testing.T) {
	t.Parallel()
	doc := render.Join(render.Raw("<!doctype html><html><head></head><body>"), Button(ButtonConfig{Label: "Save"}), render.Raw("</body></html>"))
	out := string(WithComponentCSS(doc, style.DefaultTheme()))
	fatalIf(t, !strings.Contains(out, "@layer gofastr-kit") || !strings.Contains(out, ".fui-button") || strings.Contains(out, ".fui-carousel"), "incorrect standalone component styles")
	css, head, end := strings.Index(out, ".fui-button"), strings.Index(out, "<head>"), strings.Index(out, "</head>")
	fatalIf(t, !strings.HasPrefix(out, "<!doctype html>") || css < head || css > end, "component CSS is not inside head: %.120q", out)
}

func TestForcedColorsFallbacks(t *testing.T) {
	t.Parallel()
	th := theme.Default()
	for _, c := range []struct {
		name  string
		style *registry.LazyStyle
		want  []string // each must appear inside the forced-colors block
	}{
		{"checkbox tick", &toggleStyle, []string{".fui-choice--checkbox .fui-choice__input:checked", "HighlightText calc(50% - 1px)", "forced-color-adjust: none"}},
		{"radio dot", &toggleStyle, []string{".fui-choice--radio .fui-choice__input:checked", "radial-gradient(circle at center, Highlight"}},
		{"switch thumb", &toggleStyle, []string{".fui-switch__input:checked", "radial-gradient(circle, HighlightText"}},
		{"spinner", &spinnerStyle, []string{".fui-spinner__ring", "border-top-color: Highlight", ".fui-spinner__dot"}},
		{"divider", &dividerStyle, []string{".fui-divider__line", "background: CanvasText"}},
		{"selected tab", &tabsStyle, []string{`.fui-tab[aria-selected="true"]`, "border-color:Highlight"}},
		{"tab nav current", &tabNavStyle, []string{".fui-tab-nav__link { border-block-end-color: Canvas; }", `[aria-current="page"] { border-block-end-color: Highlight; }`}},
		{"segmented links current", &segmentedLinksStyle, []string{`.fui-seglinks__item[aria-current="true"]`, "solid Highlight", `[aria-current="true"]:focus-visible`}},
		{"segmented pill", &segmentedStyle, []string{".fui-segmented__input:checked", "solid Highlight", ":has(.fui-segmented__input:focus-visible) { outline-offset: var(--stroke-focus-offset"}},
		{"menu caret", &menuStyle, []string{".fui-menu__caret", "forced-color-adjust: none; background: CanvasText"}},
		{"multiselect chevron", &multiselectStyle, []string{".fui-multiselect__summary::after", "forced-color-adjust: none; background: CanvasText"}},
		{"sidebar chevron", &sidebarStyle, []string{".fui-sidebar__group-toggle::after", "forced-color-adjust: none; background: CanvasText"}},
		{"sort icon", &dataTableStyle, []string{".fui-data-table__sort::after", "forced-color-adjust: none; background: CanvasText"}},
		{"carousel dot and play glyph", &carouselStyle, []string{".fui-carousel__dot[aria-current=\"true\"]::after { background: Highlight; }", ".fui-carousel__pause[aria-pressed=\"true\"]::before { forced-color-adjust: none; background: ButtonText; }"}},
		{"indeterminate progress band", &progressStyle, []string{".fui-progress__bar:indeterminate", "forced-color-adjust: none", "linear-gradient(90deg, transparent, Highlight, transparent)"}},
		{"collapsible chevron", &collapsibleStyle, []string{".fui-collapsible__summary::after", "forced-color-adjust:none;background:CanvasText"}},
	} {
		css := c.style.Entry().CSSFor(th)
		i := strings.Index(css, "@media (forced-colors: active)")
		if i < 0 {
			t.Errorf("%s: no forced-colors block", c.name)
			continue
		}
		block := flatCSS(css[i:])
		for _, w := range c.want {
			mustContainS(t, block, w)
		}
	}
}

func htmlString(t *testing.T, h render.HTML) string {
	t.Helper()
	return string(h)
}

var swapCatalog *i18n.MapCatalog

func swapDefault(t *testing.T, key i18n.Phrase, val string) {
	t.Helper()
	if swapCatalog == nil {
		prev := i18n.Default()
		swapCatalog = i18n.NewMapCatalog()
		i18n.SetDefault(i18n.NewTranslator(swapCatalog, "en"))
		t.Cleanup(func() {
			i18n.SetDefault(prev)
			swapCatalog = nil
		})
	}
	swapCatalog.Set("en", key.Key(), i18n.Message{Text: val})
}

func TestRepeaterUsesI18nDefaults(t *testing.T) {
	swapDefault(t, i18nui.RepeaterAdd, "PROBE-ADD")
	out := htmlString(t, Repeater(RepeaterConfig{Name: "x"}))
	mustContainS(t, out, "PROBE-ADD")
}

func TestRepeaterCustomAddLabelWins(t *testing.T) {
	out := htmlString(t, Repeater(RepeaterConfig{Name: "x", AddLabel: "Custom add"}))
	mustContainS(t, out, "Custom add")
	mustNotContainS(t, out, "Add item")
}

func TestPasswordInputShowUsesI18n(t *testing.T) {
	swapDefault(t, i18nui.PasswordInputShow, "PROBE-SHOW")
	out := htmlString(t, PasswordInput(PasswordInputConfig{Name: "p", ID: "p"}))
	mustContainS(t, out, "PROBE-SHOW")
}

func TestStepWizardLabelsUseI18n(t *testing.T) {
	swapDefault(t, i18nui.StepWizardBack, "PROBE-BACK")
	swapDefault(t, i18nui.StepWizardSubmit, "PROBE-SUBMIT")
	out := htmlString(t, StepWizard(StepWizardConfig{Steps: []StepWizardStep{{Heading: "A"}, {Heading: "B"}}, CurrentStep: 1, Action: "/x"}))
	mustContainS(t, out, "PROBE-BACK", "PROBE-SUBMIT")
}

func TestLightboxLabelsUseI18n(t *testing.T) {
	swapDefault(t, i18nui.LightboxPrev, "PROBE-PREV")
	swapDefault(t, i18nui.LightboxNext, "PROBE-NEXT")
	swapDefault(t, i18nui.LightboxDownload, "PROBE-DL")
	slot := &lightboxSlot{name: "lb", label: "x", navArrows: true, allowDownload: true}
	out := string(slot.Render())
	fatalIf(t, !strings.Contains(out, "PROBE-PREV") || !strings.Contains(out, "PROBE-NEXT"), "missing nav probes, got:\n%s", out)
	mustContainS(t, out, "PROBE-DL")
}

func TestDataTableEmptyStateI18n(t *testing.T) {
	swapDefault(t, i18nui.TableNoResults, "PROBE-NOPE")
	swapDefault(t, i18nui.TableEmptyDesc, "PROBE-DESC")
	out := htmlString(t, DataTableRows(DataTableConfig{}, []Column{{Key: "x", Header: "X"}}, nil))
	mustContainS(t, out, "PROBE-NOPE", "PROBE-DESC")
}

func TestDataTableEmptyTitleOverrideWins(t *testing.T) {
	swapDefault(t, i18nui.TableNoResults, "PROBE-NOPE")
	out := htmlString(t, DataTableRows(DataTableConfig{Empty: EmptyStateConfig{Title: "Custom title"}}, []Column{{Key: "x", Header: "X"}}, nil))
	mustContainS(t, out, "Custom title")
	mustNotContainS(t, out, "PROBE-NOPE")
}

func TestDataTableSortAriaLabelTVars(t *testing.T) {
	swapDefault(t, i18nui.TableSortBy, "Sortby {{column}}")
	out := htmlString(t, DataTableRows(DataTableConfig{}, []Column{{Key: "name", Sortable: true}}, []Row{{Cells: map[string]render.HTML{"name": render.Text("v")}}}))
	mustContainS(t, out, `aria-label="Sortby name"`)
}

func TestDataTableAnnouncementI18n(t *testing.T) {
	swapDefault(t, i18nui.TableSortedBy, "PROBE-SORTED {{column}} {{direction}}")
	swapDefault(t, i18nui.TableDirAscending, "PROBE-ASC")
	swapDefault(t, i18nui.TableDirDescending, "PROBE-DESC")
	out := htmlString(t, DataTableRows(DataTableConfig{SortBy: "name"}, []Column{{Key: "name", Header: "Name", Sortable: true}}, []Row{{Cells: map[string]render.HTML{"name": render.Text("v")}}}))
	if !strings.Contains(out, `data-hui-table-announcement="PROBE-SORTED Name PROBE-ASC"`) {
		t.Fatalf("missing announcement probes:\n%s", out)
	}
	desc := htmlString(t, DataTableRows(DataTableConfig{SortBy: "name", SortDir: SortDesc}, []Column{{Key: "name", Header: "Name", Sortable: true}}, []Row{{Cells: map[string]render.HTML{"name": render.Text("v")}}}))
	mustContainS(t, desc, `data-hui-table-announcement="PROBE-SORTED Name PROBE-DESC"`)
}

func TestDataTableThreadsI18nPagination(t *testing.T) {
	swapDefault(t, i18nui.PaginationLabel, "PROBE-PAG")
	swapDefault(t, i18nui.PaginationPrevious, "PROBE-PREV")
	swapDefault(t, i18nui.PaginationNext, "PROBE-NEXT")
	out := htmlString(t, DataTableRows(DataTableConfig{Pagination: &PaginationConfig{Pages: 2, Page: 1}}, []Column{{Key: "x", Header: "X"}}, []Row{{Cells: map[string]render.HTML{"x": render.Text("v")}}}))
	mustContainS(t, out, "PROBE-PAG", "PROBE-PREV", "PROBE-NEXT")
}

func TestFilterToolbarUsesI18n(t *testing.T) {
	swapDefault(t, i18nui.FilterToolbarLabel, "PROBE-LBL")
	swapDefault(t, i18nui.FilterApply, "PROBE-APPLY")
	out := htmlString(t, FilterToolbar(FilterToolbarConfig{Action: "/list", Facets: []Facet{{Name: "f", Label: "F", Options: []FacetOption{{Value: "a", Label: "A"}}}}}))
	mustContainS(t, out, "PROBE-LBL", "PROBE-APPLY")
}

func TestFilterToolbarAllLabelTVars(t *testing.T) {
	swapDefault(t, i18nui.FilterAll, "All {{label}}")
	out := htmlString(t, FilterToolbar(FilterToolbarConfig{Action: "/list", Facets: []Facet{{Name: "status", Label: "Statuses", Options: []FacetOption{{Value: "a", Label: "A"}}}}}))
	mustContainS(t, out, "All Statuses")
}

func TestCarouselGoToSlideTVars(t *testing.T) {
	swapDefault(t, i18nui.HuiCarouselGoToSlide, "Goto {{n}}")
	out := htmlString(t, Carousel(CarouselConfig{Label: "gallery", Slides: []CarouselSlide{{Content: render.Text("a")}, {Content: render.Text("b")}}}))
	mustContainS(t, out, `aria-label="Goto 1"`, `aria-label="Goto 2"`)
}

func TestSidebarDefaultNavLabelLocalized(t *testing.T) {
	t.Parallel()
	ctx := makeCtxWithLocale(i18nui.NavPrimary, "Principal")
	out, err := component.SafeRenderCtx(ctx, Sidebar(SidebarConfig{Items: []SidebarItem{{Label: "Home", Href: "/"}}}))
	fatalIf(t, err != nil, "sidebar render: %v", err)
	if !strings.Contains(string(out), `aria-label="Principal"`) || strings.Contains(string(out), `aria-label="Primary"`) {
		t.Errorf("the default nav name stayed English:\n%s", out)
	}
}

func makeCtxWithLocale(key i18n.Phrase, translated string) context.Context {
	cat := i18n.NewMapCatalog()
	cat.Set("fr", key.Key(), i18n.Message{Text: translated})
	tr := i18n.NewTranslator(cat, "en")
	ctx := i18n.WithContext(context.Background(), i18n.Locale{Tag: "fr"})
	return i18n.WithTranslator(ctx, tr)
}

func TestRepeaterCtxLocaleAdd(t *testing.T) {
	t.Parallel()
	ctx := makeCtxWithLocale(i18nui.RepeaterAdd, "Ajouter")
	mustContain(t, Repeater(RepeaterConfig{Name: "x", Ctx: ctx}), "Ajouter")
}

func TestRepeaterCtxLocaleRemove(t *testing.T) {
	t.Parallel()
	ctx := makeCtxWithLocale(i18nui.RepeaterRemove, "Supprimer")
	out := string(Repeater(RepeaterConfig{
		Name: "x", Ctx: ctx,
		Template: func(i int) render.HTML { return render.Text("item") },
	}))
	mustContainS(t, out, "Supprimer")
}

func TestRepeaterNilCtxPreservesToday(t *testing.T) {
	t.Parallel()
	mustContain(t, Repeater(RepeaterConfig{Name: "x"}), "Add item")
}

func TestPasswordInputCtxLocale(t *testing.T) {
	t.Parallel()
	ctx := makeCtxWithLocale(i18nui.PasswordInputShow, "Afficher le mot de passe")
	mustContain(t, PasswordInput(PasswordInputConfig{Name: "pw", ID: "pw", Ctx: ctx}), "Afficher le mot de passe")
}

func TestPasswordInputNilCtxPreservesToday(t *testing.T) {
	t.Parallel()
	mustContain(t, PasswordInput(PasswordInputConfig{Name: "pw", ID: "pw"}), "Show password")
}

func TestStepWizardCtxLocaleBack(t *testing.T) {
	t.Parallel()
	ctx := makeCtxWithLocale(i18nui.StepWizardBack, "Retour")
	mustContain(t, StepWizard(StepWizardConfig{Steps: []StepWizardStep{{Heading: "A"}, {Heading: "B"}}, CurrentStep: 1, Action: "/wiz", Ctx: ctx}), "Retour")
}

func TestStepWizardCtxLocaleSubmit(t *testing.T) {
	t.Parallel()
	ctx := makeCtxWithLocale(i18nui.StepWizardSubmit, "Envoyer")
	mustContain(t, StepWizard(StepWizardConfig{Steps: []StepWizardStep{{Heading: "A"}, {Heading: "B"}}, CurrentStep: 1, Action: "/wiz", Ctx: ctx}), "Envoyer")
}

func TestStepWizardCtxLocaleNext(t *testing.T) {
	t.Parallel()
	ctx := makeCtxWithLocale(i18nui.StepWizardNext, "Continuer")
	mustContain(t, StepWizard(StepWizardConfig{Steps: []StepWizardStep{{Heading: "A"}, {Heading: "B"}, {Heading: "C"}}, CurrentStep: 0, Action: "/wiz", Ctx: ctx}), "Continuer")
}

func TestStepWizardNilCtxPreservesToday(t *testing.T) {
	t.Parallel()
	mustContain(t, StepWizard(StepWizardConfig{Steps: []StepWizardStep{{Heading: "A"}}, Action: "/wiz"}), "Submit")
}

func TestLightboxCtxLocalePrev(t *testing.T) {
	t.Parallel()
	ctx := makeCtxWithLocale(i18nui.LightboxPrev, "Image précédente")
	slot := &lightboxSlot{name: "lb", label: "x", navArrows: true}
	out := string(slot.RenderCtx(ctx))
	mustContainS(t, out, "Image précédente")
}

func TestLightboxCtxLocaleNext(t *testing.T) {
	t.Parallel()
	ctx := makeCtxWithLocale(i18nui.LightboxNext, "Image suivante")
	slot := &lightboxSlot{name: "lb", label: "x", navArrows: true}
	out := string(slot.RenderCtx(ctx))
	mustContainS(t, out, "Image suivante")
}

func TestLightboxCtxLocaleDownload(t *testing.T) {
	t.Parallel()
	ctx := makeCtxWithLocale(i18nui.LightboxDownload, "Télécharger")
	slot := &lightboxSlot{name: "lb", label: "x", allowDownload: true}
	out := string(slot.RenderCtx(ctx))
	mustContainS(t, out, "Télécharger")
}

func TestLightboxNilCtxPreservesToday(t *testing.T) {
	t.Parallel()
	slot := &lightboxSlot{name: "lb", label: "x", navArrows: true, allowDownload: true}
	out := string(slot.Render())
	mustContainS(t, out, "Previous image")
}

func TestLightboxSlotUsesRequestCtx(t *testing.T) {
	t.Parallel()
	ctx := makeCtxWithLocale(i18nui.LightboxPrev, "Précédent")
	b := Lightbox(LightboxConfig{Name: "test", NavArrows: true})
	def := b.Definition()
	var html string
	for _, s := range def.Slots {
		if s.Name == "body" {
			out, err := component.SafeRenderCtx(ctx, s.Component)
			mustNoErr(t, err)
			html = string(out)
			break
		}
	}
	fatalIf(t, html == "", "Lightbox widget must have a 'body' slot that renders non-empty HTML")
	mustContainS(t, html, "Précédent")
}

func TestKitMixesColoursInOklab(t *testing.T) {
	t.Parallel()
	th := theme.Default()
	for _, e := range registry.All() {
		mustNotContainS(t, e.CSSFor(th), "in srgb")
	}
}

func TestKitTypography(t *testing.T) {
	t.Parallel()
	th := theme.Default()
	for _, c := range []struct {
		name  string
		style *registry.LazyStyle
		want  []string
	}{
		{"hero", &heroStyle, []string{"text-wrap: balance", "calc(var(--text-2xl, 1.5rem) + 3vw)", "calc(var(--text-sm, 0.875rem) + 0.6vw)"}},
		{"page header", &pageHeaderStyle, []string{"text-wrap:balance"}},
		{"card heading", &cardStyle, []string{"text-wrap: balance"}},
		{"inline code", &inlineCodeStyle, []string{"@supports (font-size-adjust: 0.5)", "font-size-adjust: 0.5"}},
	} {
		css := c.style.Entry().CSSFor(th)
		for _, w := range c.want {
			mustContainS(t, strings.ReplaceAll(css, ": ", ":"), strings.ReplaceAll(w, ": ", ":"))
		}
	}
	if css := heroStyle.Entry().CSSFor(th); strings.Contains(css, ", 6vw,") || strings.Contains(css, ", 2.2vw,") {
		t.Error("hero clamp still prefers a bare vw size")
	}
}

func TestKitInvalidStateFollowsUserInvalid(t *testing.T) {
	t.Parallel()
	th := theme.Default()
	invalidRe := regexp.MustCompile(`\[aria-invalid=["']?true["']?\]`)
	pairedRe := regexp.MustCompile(`:is\(:user-invalid,\[aria-invalid=["']?true["']?\]\)`)
	found := 0
	for _, e := range registry.All() {
		css := strings.Join(strings.Fields(e.CSSFor(th)), "")
		all := len(invalidRe.FindAllString(css, -1))
		paired := len(pairedRe.FindAllString(css, -1))
		found += paired
		mustTrue(t, all == paired, "style %q styles [aria-invalid=\"true\"] %d times without :user-invalid", e.Name, all-paired)
	}
	fatalIf(t, found == 0, "no kit sheet styles :user-invalid")
}

var deprecatedClip = regexp.MustCompile(`(^|[^-])clip\s*:`)

func TestKitHidesWithClipPath(t *testing.T) {
	t.Parallel()
	th := theme.Default()
	for _, e := range registry.All() {
		if css := e.CSSFor(th); deprecatedClip.MatchString(css) {
			t.Errorf("style %q uses the deprecated clip property; clip with clip-path: inset(50%%)", e.Name)
		}
	}
}

func TestRequiredMarkKeepsAFallback(t *testing.T) {
	t.Parallel()
	th := theme.Default()
	seen := 0
	for _, e := range registry.All() {
		css := strings.ReplaceAll(e.CSSFor(th), "\n", " ")
		for i := strings.Index(css, `content: " *" / "";`); i >= 0; {
			seen++
			if !strings.HasSuffix(strings.TrimRight(css[:i], " "), `content: " *";`) {
				t.Errorf("style %q: the required mark's alt-text content has no single-value line before it", e.Name)
			}
			next := strings.Index(css[i+1:], `content: " *" / "";`)
			if next < 0 {
				break
			}
			i += 1 + next
		}
	}
	mustTrue(t, seen != 0, "VACUITY: no sheet draws the required mark")
}

func testPhrase(s string) i18n.Phrase {
	key := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' {
			return r
		}
		return '_'
	}, s)
	return i18n.Define("ui_test."+key, s)
}

var (
	slotSearch = i18n.Define("test.requestslot.search", "Search")
	slotHome   = i18n.Define("test.requestslot.home", "Home")
)

func renderBody(t *testing.T, b *widget.Builder, ctx context.Context) string {
	t.Helper()
	def := b.Definition()
	for _, s := range def.Slots {
		if s.Name == "body" {
			out, err := component.SafeRenderCtx(ctx, s.Component)
			mustNoErr(t, err)
			return string(out)
		}
	}
	t.Fatal("widget has no body slot")
	return ""
}

func TestConfirmDialogWordsPerRequest(t *testing.T) {
	t.Parallel()
	_, b := ConfirmAction(ConfirmActionConfig{Name: "del", TriggerLabel: "Delete", Title: "Delete?", Body: "Gone for good.", RPCPath: "/del"})
	fr := renderBody(t, b, frenchWords(map[i18n.Phrase]string{i18nui.DialogConfirm: "Confirmer", i18nui.DialogCancel: "Annuler"}))
	fatalIf(t, !strings.Contains(fr, "Confirmer") || !strings.Contains(fr, "Annuler"), "French request must get French buttons:\n%s", fr)
	if en := renderBody(t, b, context.Background()); !strings.Contains(en, ">Confirm<") {
		t.Fatalf("the same mount must say English to an English reader:\n%s", en)
	}
}

func TestBellEmptyTextPerRequest(t *testing.T) {
	t.Parallel()
	_, b := NotificationBell(NotificationBellConfig{Name: "bell", Label: "Notifications", Href: "/notifications"})
	fr := renderBody(t, b, frenchWords(map[i18n.Phrase]string{i18nui.NotificationEmpty: "Aucune notification"}))
	mustContainS(t, fr, "Aucune notification")
}

func TestShortcutSheetTitlePerRequest(t *testing.T) {
	t.Parallel()
	_, b := ShortcutSheet(ShortcutSheetConfig{FallbackHref: "/keys", Items: []ShortcutItem{{Chord: "/", Label: "Search"}}})
	fr := renderBody(t, b, frenchWords(map[i18n.Phrase]string{i18nui.ShortcutSheetTitle: "Raccourcis clavier", i18nui.CommandPaletteClose: "Fermer"}))
	if !strings.Contains(fr, "Raccourcis clavier") || !strings.Contains(fr, `aria-label="Fermer"`) {
		t.Fatalf("French request must get the French sheet words:\n%s", fr)
	}
}

func TestShortcutSheetFuncBuildsPerRequest(t *testing.T) {
	t.Parallel()
	b := ShortcutSheetFunc(func(ctx context.Context) ShortcutSheetConfig {
		return ShortcutSheetConfig{FallbackHref: "/keys", Items: []ShortcutItem{{Chord: "/", Label: slotSearch.Text(ctx)}}}
	})
	fr := renderBody(t, b, frenchWords(map[i18n.Phrase]string{slotSearch: "Rechercher"}))
	mustContainS(t, fr, "Rechercher")
}

func TestCommandPalettePlaceholderPerRequest(t *testing.T) {
	t.Parallel()
	_, b := CommandPalette(CommandPaletteConfig{RPCPath: "/palette", FallbackHref: "/search"})
	fr := renderBody(t, b, frenchWords(map[i18n.Phrase]string{i18nui.CommandPalettePlaceholder: "Tapez une commande"}))
	mustContainS(t, fr, "Tapez une commande")
}

func TestCommandPaletteFuncBuildsPerRequest(t *testing.T) {
	t.Parallel()
	b := CommandPaletteFunc(func(ctx context.Context) CommandPaletteConfig {
		return CommandPaletteConfig{FallbackHref: "/search", Commands: []PaletteCommand{{Label: slotHome.Text(ctx), Href: "/"}}}
	})
	fr := renderBody(t, b, frenchWords(map[i18n.Phrase]string{slotHome: "Accueil"}))
	mustContainS(t, fr, "Accueil")
}

func TestInvalidateScreensHeader(t *testing.T) {
	t.Parallel()
	w := httptest.NewRecorder()
	InvalidateScreens(w, "/orders")
	if got := w.Header().Get("X-Gofastr-Invalidate"); got != `["/orders"]` {
		t.Fatalf("header = %q, want %q", got, `["/orders"]`)
	}
}

func TestInvalidateScreensAccumulates(t *testing.T) {
	t.Parallel()
	w := httptest.NewRecorder()
	InvalidateScreens(w, "/orders")
	InvalidateScreens(w, "/dashboard?range=7d", "/reports")
	want := `["/orders","/dashboard?range=7d","/reports"]`
	if got := w.Header().Get("X-Gofastr-Invalidate"); got != want {
		t.Fatalf("header = %q, want %q", got, want)
	}
}

func TestInvalidateScreensCommaInQuery(t *testing.T) {
	t.Parallel()
	w := httptest.NewRecorder()
	InvalidateScreens(w, "/search?q=red,blue")
	if got := w.Header().Get("X-Gofastr-Invalidate"); got != `["/search?q=red,blue"]` {
		t.Fatalf("header = %q", got)
	}
}

func TestInvalidateScreensWildcard(t *testing.T) {
	t.Parallel()
	w := httptest.NewRecorder()
	InvalidateScreens(w, "*")
	if got := w.Header().Get("X-Gofastr-Invalidate"); got != `["*"]` {
		t.Fatalf("header = %q, want %q", got, `["*"]`)
	}
}

func TestInvalidateScreensDropsInvalid(t *testing.T) {
	t.Parallel()
	w := httptest.NewRecorder()
	InvalidateScreens(w, "", "https://evil.example/x", "//proto-relative", "orders", "/del\x7f", "/nl\n", "/tab\tx", "*", "/ok")
	want := `["*","/ok"]`
	if got := w.Header().Get("X-Gofastr-Invalidate"); got != want {
		t.Fatalf("header = %q, want %q", got, want)
	}
}

func TestInvalidateScreensNoValidPathsNoHeader(t *testing.T) {
	t.Parallel()
	w := httptest.NewRecorder()
	InvalidateScreens(w)
	InvalidateScreens(w, "", "relative", "https://x")
	if got := w.Header().Get("X-Gofastr-Invalidate"); got != "" {
		t.Fatalf("header should be unset, got %q", got)
	}
}

func TestInvalidateScreensReplacesMalformedExisting(t *testing.T) {
	t.Parallel()
	w := httptest.NewRecorder()
	w.Header().Set("X-Gofastr-Invalidate", "not-json")
	InvalidateScreens(w, "/orders")
	if got := w.Header().Get("X-Gofastr-Invalidate"); got != `["/orders"]` {
		t.Fatalf("header = %q, want %q", got, `["/orders"]`)
	}
}

func TestSheetsSelectTheClassesTheirMarkupEmits(t *testing.T) {
	t.Parallel()
	src := packageSourceWithoutComments(t)
	th := style.DefaultTheme()
	for _, e := range registry.All() {
		if e.StyleFn == nil {
			continue
		}
		name := strings.TrimPrefix(strings.TrimPrefix(e.Name, "fui-"), "ui-")
		css := e.StyleFn(th)
		oldSel := regexp.MustCompile(`\.ui-` + regexp.QuoteMeta(name) + `(__|--|[^A-Za-z0-9_-])`)
		newSel := regexp.MustCompile(`\.fui-` + regexp.QuoteMeta(name) + `(__|--|[^A-Za-z0-9_-])`)
		oldCls := regexp.MustCompile(`["' ]ui-` + regexp.QuoteMeta(name) + `(__|--)`)
		newCls := regexp.MustCompile(`["' ]fui-` + regexp.QuoteMeta(name) + `(__|--|["' ])`)
		markupNew := newCls.MatchString(src)
		markupOld := oldCls.MatchString(src)
		failIf(t, markupNew && !markupOld && oldSel.MatchString(css), "sheet %q still selects %s while the markup says fui-%s: an orphaned rule", e.Name, oldSel.FindString(css), name)
		failIf(t, markupOld && !markupNew && newSel.MatchString(css), "sheet %q selects %s while the markup still says ui-%s: an orphaned rule", e.Name, newSel.FindString(css), name)
	}
}

func TestRegisteredSheetNamesKeepTheirPrefix(t *testing.T) {
	t.Parallel()
	before := map[string]bool{"fui-collapsible": true, "fui-counter": true, "cui-dropdown": true,
		"cui-reveal": true, "cui-section-menu": true, "fui-tabs": true, "fui-toggle": true}
	for _, e := range registry.All() {
		failIf(t, e.StyleFn != nil && strings.HasPrefix(e.Name, "fui-") && !before[e.Name], "sheet %q is registered under the class prefix; registered names and markers stay ui-*", e.Name)
	}
}

func packageSourceWithoutComments(t *testing.T) string {
	t.Helper()
	files, err := filepath.Glob("*.go")
	mustNoErr(t, err)
	var b strings.Builder
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		data, err := os.ReadFile(f)
		mustNoErr(t, err)
		for _, line := range strings.Split(string(data), "\n") {
			if strings.HasPrefix(strings.TrimSpace(line), "//") {
				continue
			}
			b.WriteString(line)
			b.WriteByte('\n')
		}
	}
	return b.String()
}

const longID = "c86a70b90b096dfa646910e48fd975dc"

func TestShortIDCopiesTheFullValue(t *testing.T) {
	t.Parallel()
	out := string(ShortID(ShortIDConfig{Value: longID}))
	code := regexp.MustCompile(`<code[^>]*>([^<]*)</code>`).FindStringSubmatch(out)
	fatalIf(t, code == nil || code[1] != "c86a70b9…", "visible id = %v, want c86a70b9…:\n%s", code, out)
	target := regexp.MustCompile(`data-hui-copy-target="([^"]+)"`).FindStringSubmatch(out)
	fatalIf(t, target == nil, "no copy button:\n%s", out)
	full := regexp.MustCompile(`id="` + regexp.QuoteMeta(target[1]) + `"[^>]*>([^<]*)<`).FindStringSubmatch(out)
	fatalIf(t, full == nil || full[1] != longID, "copy target holds %v, want the full id:\n%s", full, out)
	mustContainS(t, out, `title="`+longID+`"`)
}

func TestShortIDReadsFullValueOnce(t *testing.T) {
	t.Parallel()
	out := string(ShortID(ShortIDConfig{Value: longID}))
	if !regexp.MustCompile(`<code[^>]*aria-hidden="true"`).MatchString(out) {
		t.Fatalf("the shortened text is not hidden from screen readers:\n%s", out)
	}
}

func TestShortIDKeepsAShortValue(t *testing.T) {
	t.Parallel()
	out := string(ShortID(ShortIDConfig{Value: "job-42"}))
	fatalIf(t, strings.Contains(out, "…") || strings.Count(out, ">job-42<") != 1, "a short id is cut or doubled:\n%s", out)
	mustNotContainS(t, out, `aria-hidden="true">job-42`)
}

func TestShortIDCutsWholeRunes(t *testing.T) {
	t.Parallel()
	mustContain(t, ShortID(ShortIDConfig{Value: "ééééé", Length: 3}), ">ééé…<")
}

func TestShortIDRequiresValue(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() { ShortID(ShortIDConfig{}) })
}

func TestCounterSliceOverload(t *testing.T) {
	t.Parallel()
	s := store.New("retro").Int("count", 5)
	mustContain(t, Counter(CounterConfig{Slice: s}), `data-cui-signal="retro.count"`, `>5<`, `data-cui-signal-inc="retro.count"`)
}

func TestCounterStringOverloadUnchanged(t *testing.T) {
	t.Parallel()
	mustContain(t, Counter(CounterConfig{SignalName: "qty"}), `data-cui-signal="qty"`, `>0<`)
}

func TestTabsSliceOverloadActiveIndex(t *testing.T) {
	t.Parallel()
	s := store.New("retro").Int("activeTab", 1)
	html := string(Tabs(TabsConfig{Slice: s, Tabs: []TabItem{{Label: "A"}, {Label: "B"}}}))
	mustContainS(t, html, `data-cui-signal="retro.activeTab"`, `data-active="1"`)
	mustCount(t, html, `aria-selected="true"`, 1)
}

func TestSignalToggleSliceOverloadDefaultTrue(t *testing.T) {
	t.Parallel()
	s := store.New("retro").Bool("dark", true)
	mustContain(t, SignalToggle(SignalToggleConfig{Slice: s}), `data-cui-signal-toggle="retro.dark"`, `aria-checked="true"`, `>true</span>`)
}

func stringsCtx(entries map[i18n.Phrase]string) context.Context {
	cat := i18n.NewMapCatalog()
	for k, v := range entries {
		cat.Set("fr", k.Key(), i18n.Message{Text: v})
	}
	tr := i18n.NewTranslator(cat, "en")
	ctx := i18n.WithContext(context.Background(), i18n.Locale{Tag: "fr"})
	return i18n.WithTranslator(ctx, tr)
}

func everyHeadlessStringField(t *testing.T, w *headless.Strings, fn func(name, val string)) {
	t.Helper()
	v := reflect.ValueOf(w).Elem()
	typ := v.Type()
	for i := range typ.NumField() {
		f := typ.Field(i)
		if !f.IsExported() {
			continue
		}
		fatalIf(t, f.Type.Kind() != reflect.String, "headless.Strings.%s is not a string field — the bridge's walk and this test both assume the words are flat", f.Name)
		fn(f.Name, v.Field(i).String())
	}
}

func TestStringsForMapsEveryField(t *testing.T) {
	t.Parallel()
	stringsKeys := stringsKeysMap()
	typ := reflect.TypeFor[headless.Strings]()
	fields := map[string]bool{}
	for i := range typ.NumField() {
		f := typ.Field(i)
		if !f.IsExported() {
			continue
		}
		fatalIf(t, f.Type.Kind() != reflect.String, "headless.Strings.%s is not a string field", f.Name)
		fields[f.Name] = true
	}
	for name := range stringsKeys {
		mustTrue(t, fields[name], "stringsKeys maps %q, which headless.Strings does not carry (a typo silently translates nothing)", name)
	}
	for name := range fields {
		if _, ok := stringsKeys[name]; !ok {
			t.Errorf("headless.Strings.%s is not mapped by the bridge — add it to stringsKeys or the field stays English on every translated page", name)
		}
	}
	mustTrue(t, len(stringsKeys) == len(fields), "stringsKeys has %d entries for %d fields; with no name mismatch above this means a duplicate slipped in", len(stringsKeys), len(fields))
}

func TestStringsForNoTranslatorIsHeadlessEnglish(t *testing.T) {
	t.Parallel()
	want := headless.DefaultStrings()
	for name, ctx := range map[string]context.Context{"background": context.Background(), "nil": nil} {
		t.Run(name, func(t *testing.T) {
			got := StringsFor(ctx)
			fatalIf(t, got == StringsFor(ctx), "two StringsFor calls returned one pointer — each call must build its own value")
			everyHeadlessStringField(t, got, func(name, val string) {
				w := reflect.ValueOf(want).Elem().FieldByName(name).String()
				mustTrue(t, val == w, "%s = %q, want headless default %q (i18nui default drifted from headless English)", name, val, w)
			})
		})
	}
}

func TestStringsForTranslatesEveryField(t *testing.T) {
	t.Parallel()
	stringsKeys := stringsKeysMap()
	entries := map[i18n.Phrase]string{}
	for _, key := range stringsKeys {
		entries[key] = "fr·" + key.English()
	}
	got := StringsFor(stringsCtx(entries))
	everyHeadlessStringField(t, got, func(name, val string) {
		key := stringsKeys[name]
		want := entries[key]
		mustTrue(t, val == want, "%s = %q, want %q", name, val, want)
	})
}

func TestStringsForPartialCatalogKeepsEnglishForMisses(t *testing.T) {
	t.Parallel()
	got := StringsFor(stringsCtx(map[i18n.Phrase]string{i18nui.PaginationNext: "Suivant", i18nui.ToneInfo: "Renseignements"}))
	for name, want := range map[string]string{
		"Next":            "Suivant",            // hit
		"Previous":        "Previous",           // miss: English
		"ToneInfo":        "Renseignements",     // hit
		"ToneDanger":      "Error",              // miss: English
		"ShowPassword":    "Show password",      // miss: English
		"ThereIsAProblem": "There is a problem", // miss: English
	} {
		mustEq(t, reflect.ValueOf(got).Elem().FieldByName(name).String(), want)
	}
}

func TestStringsForDefaultsArePairwiseDistinct(t *testing.T) {
	t.Parallel()
	seen := map[string]string{}
	everyHeadlessStringField(t, headless.DefaultStrings(), func(name, val string) {
		if other, dup := seen[val]; dup {
			t.Errorf("headless.Strings.%s and .%s share the default %q; the bridge's identity oracle needs distinct English, give one of them its own words or pin their keys by name", name, other, val)
		}
		seen[val] = name
	})
}

func TestStringsForRefusesPlaceholderDrift(t *testing.T) {
	t.Parallel()
	got := StringsFor(stringsCtx(map[i18n.Phrase]string{
		i18nui.DismissTitled:     "Fermer",                         // dropped {{title}}
		i18nui.TagRemoveLabelled: "Retirer {label}",                // single braces
		i18nui.ColorPick:         "Choisir {{name}} parmi {{set}}", // one added
		i18nui.FilesSelected:     "{{n}} fichiers.",                // {{names}} dropped
		i18nui.FileSelected:      "{{name}} choisi.",               // kept: accepted
		i18nui.SelectionCopied:   "Copié : {{n}} lignes",           // moved: accepted
		i18nui.ActionFailed:      "Échec à 100 %. Réessayez.",      // prose percent: accepted
	}))
	want := map[string]string{
		"DismissTitled":   "Dismiss: {{title}}",
		"RemoveLabelled":  "Remove {{label}}",
		"PickColor":       "Pick {{name}}",
		"FilesSelected":   "{{n}} files selected: {{names}}.",
		"FileSelected":    "{{name}} choisi.",
		"SelectionCopied": "Copié : {{n}} lignes",
		"ActionFailed":    "Échec à 100 %. Réessayez.",
	}
	for name, w := range want {
		mustEq(t, reflect.ValueOf(got).Elem().FieldByName(name).String(), w)
	}
}

func ruleBody(t *testing.T, css, sel string) string {
	t.Helper()
	i := -1
	if strings.HasPrefix(css, sel+" {") {
		i = 0
	} else if j := strings.Index(css, "\n"+sel+" {"); j >= 0 {
		i = j + 1
	}
	if i < 0 {
		i = strings.Index(css, sel+" {")
	}
	if i < 0 {
		i = strings.Index(css, sel+"{")
	}
	fatalIf(t, i < 0, "rule %q missing from:\n%s", sel, css)
	rule := css[i:]
	return rule[:strings.Index(rule, "}")]
}

func pressChain(comp, rest string) (hoverT, activeT, hoverS, activeS string) {
	hoverT = "var(--ui-" + comp + "-hover-translate, var(--ui-press-hover-translate, none))"
	activeT = "var(--ui-" + comp + "-active-translate, var(--ui-press-active-translate, " + hoverT + "))"
	hoverS = "var(--ui-" + comp + "-hover-shadow, var(--ui-press-hover-shadow, " + rest + "))"
	activeS = "var(--ui-" + comp + "-active-shadow, var(--ui-press-active-shadow, " + hoverS + "))"
	return
}

func TestPressKnobsReachClickables(t *testing.T) {
	t.Parallel()
	th := style.DefaultTheme()
	for _, c := range []struct{ name, css, hover, active, comp, rest, shadowProp string }{
		{"button", buttonCSS(th), `.fui-button:hover:not(:disabled, [aria-disabled="true"])`, `.fui-button:active:not(:disabled, [aria-disabled="true"])`, "button", "var(--ui-button-shadow, var(--shadow-xs))", "--fui-button-state-shadow"},
		{"card", cardCSS(th), `[data-cui-comp="ui-card"].fui-card--interactive:hover`, `[data-cui-comp="ui-card"].fui-card--interactive:active`, "card", "var(--shadow-sm)", "box-shadow"},
		{"tag", tagCSS(th), `[data-cui-comp="ui-tag"].fui-tag--interactive:hover`, `[data-cui-comp="ui-tag"].fui-tag--interactive:active`, "tag", "none", "box-shadow"},
		{"gallery", sheetCSS(&galleryStyle), `[data-cui-comp="ui-gallery"] .fui-gallery__item:hover`, `[data-cui-comp="ui-gallery"] .fui-gallery__item:active`, "gallery-item", "none", "box-shadow"},
		{"back-to-top", sheetCSS(&backToTopStyle), `[data-cui-comp="ui-back-to-top"]:hover`, `[data-cui-comp="ui-back-to-top"]:active`, "back-to-top", "var(--shadow-lg, 0 10px 15px -3px rgba(0,0,0,.1))", "box-shadow"},
		{"theme-toggle", sheetCSS(&themeToggleStyle), `:where(button)[data-cui-comp="ui-theme-toggle"]:hover`, `:where(button)[data-cui-comp="ui-theme-toggle"]:active`, "theme-toggle", "none", "box-shadow"},
		{"copy-btn", sheetCSS(&copyButtonStyle), `[data-cui-comp="ui-copy-btn"] .fui-copy-btn:hover`, `[data-cui-comp="ui-copy-btn"] .fui-copy-btn:active`, "copy-btn", "var(--ui-copy-btn-shadow, var(--shadow-xs))", "box-shadow"},
		{"carousel-arrow", sheetCSS(&carouselStyle), `[data-cui-comp="ui-carousel"] .fui-carousel__next:hover`, `[data-cui-comp="ui-carousel"] .fui-carousel__next:active`, "carousel-arrow", "var(--shadow-xs)", "box-shadow"},
		{"menu-trigger", menuCSS(th), `[data-cui-comp="ui-menu"] > summary.fui-menu__trigger:hover`, `[data-cui-comp="ui-menu"] > summary.fui-menu__trigger:active`, "menu-trigger", "var(--shadow-xs)", "box-shadow"},
	} {
		hoverT, activeT, hoverS, activeS := pressChain(c.comp, c.rest)
		if c.comp == "button" {
			hoverT = strings.Replace(hoverT, "none", "0", 1)
			activeT = strings.Replace(activeT, "none", "0", 1)
		}
		hover := ruleBody(t, c.css, c.hover)
		active := ruleBody(t, c.css, c.active)
		for _, w := range []struct{ rule, want string }{
			{hover, "translate: " + hoverT + ";"},
			{hover, c.shadowProp + ": " + hoverS + ";"},
			{active, "translate: " + activeT + ";"},
			{active, c.shadowProp + ": " + activeS + ";"},
		} {
			mustContainS(t, w.rule, w.want)
		}
		for _, rule := range []string{hover, active} {
			mustNotContainS(t, rule, "transform:")
		}
	}
}

func TestButtonStatesKeepOwnShadow(t *testing.T) {
	t.Parallel()
	css := buttonCSS(style.DefaultTheme())
	for _, sel := range []string{`.fui-button:hover:not(:disabled, [aria-disabled="true"])`, `.fui-button:active:not(:disabled, [aria-disabled="true"])`} {
		mustNotContainS(t, ruleBody(t, css, sel), "box-shadow:")
	}
	for _, v := range []string{"primary", "danger", "secondary"} {
		body := ruleBody(t, css, ".fui-button--"+v)
		want := "box-shadow: var(--fui-button-state-shadow, var(--ui-button-shadow, var(--shadow-xs)));"
		mustContainS(t, body, want)
	}
	base := ruleBody(t, css, ".fui-button")
	mustContainS(t, base, "translate var(--duration-fast, 150ms) var(--easing-ease-in-out, ease)", "box-shadow var(--duration-fast, 150ms) var(--easing-ease-in-out, ease)")
}

func TestPressSkipsRowsAndChrome(t *testing.T) {
	t.Parallel()
	th := style.DefaultTheme()
	card := cardCSS(th)
	for _, sel := range []string{`[data-cui-comp="ui-card"].fui-card--row.fui-card--interactive:hover`, `[data-cui-comp="ui-card"].fui-card--row.fui-card--interactive:active`} {
		body := ruleBody(t, card, sel)
		mustContainS(t, body, "translate: none", "box-shadow: none")
	}
	code := sheetCSS(&codeBlockStyle)
	for _, knob := range []string{"hover-shadow", "active-shadow", "hover-translate", "active-translate"} {
		mustContainS(t, code, "--ui-copy-btn-"+knob+": none;")
	}
}

func TestTextCaseKnobs(t *testing.T) {
	t.Parallel()
	th := style.DefaultTheme()
	for _, c := range []struct{ css, sel, want string }{
		{buttonCSS(th), ".fui-button", "var(--ui-button-case, none)"},
		{statusBadgeCSS(th), `[data-cui-comp="ui-badge"]`, "var(--ui-badge-case, none)"},
		{tagCSS(th), `[data-cui-comp="ui-tag"]`, "var(--ui-tag-case, none)"},
		{sheetCSS(&sectionStyle), `[data-cui-comp="ui-section"] .fui-section__eyebrow`, "var(--ui-section-eyebrow-case, none)"},
		{pageHeaderCSS(th), ".fui-page-header__eyebrow", "var(--ui-page-header-eyebrow-case, none)"},
		{recordSummaryCSS(th), ".fui-record-summary__eyebrow", "var(--ui-record-summary-eyebrow-case, none)"},
		{anchoredRailCSS(th), ".fui-anchored-rail__eyebrow", "var(--ui-anchored-rail-eyebrow-case, none)"},
		{sheetCSS(&statusPillStyle), `[data-cui-comp="ui-status-pill"]`, "var(--ui-status-pill-case, none)"},
		{sheetCSS(&pricingCardStyle), ".fui-pricing-card__badge", "var(--ui-pricing-card-badge-case, none)"},
	} {
		body := ruleBody(t, c.css, c.sel)
		failIf(t, !strings.Contains(body, "text-transform: "+c.want) && !strings.Contains(body, "text-transform:"+c.want), "%s must set text-transform from %s, got:\n%s", c.sel, c.want, body)
	}
}

func TestLayoutGapKnobs(t *testing.T) {
	t.Parallel()
	css := sheetCSS(&layoutStyle)
	md := "gap: var(--ui-layout-gap-md, var(--spacing-md, 8px));"
	for _, sel := range []string{"fui-stack", "fui-cluster", "fui-grid"} {
		mustContainS(t, ruleBody(t, css, `:where([data-cui-comp="ui-layout"]).`+sel), md)
	}
	body := ruleBody(t, sheetCSS(&sectionStyle), `[data-cui-comp="ui-section"] .fui-section__body`)
	if want := "gap: var(--ui-section-body-gap, var(--ui-layout-gap-lg, var(--spacing-lg, 16px)));"; !strings.Contains(body, want) {
		t.Errorf("section body must read %s, got:\n%s", want, body)
	}
	car := sheetCSS(&carouselStyle)
	cg := "var(--ui-carousel-gap, var(--ui-layout-gap-md, var(--spacing-md, 8px)))"
	if body := ruleBody(t, car, `[data-cui-comp="ui-carousel"] .fui-carousel__track`); !strings.Contains(body, "gap: "+cg+";") {
		t.Errorf("carousel track must read gap: %s, got:\n%s", cg, body)
	}
	if body := ruleBody(t, car, `[data-cui-comp="ui-carousel"] .fui-carousel__slide`); !strings.Contains(body, "* "+cg+")") {
		t.Errorf("carousel slide width must subtract %s, got:\n%s", cg, body)
	}
	gal := sheetCSS(&galleryStyle)
	if root := ruleBody(t, gal, `[data-cui-comp="ui-gallery"]`); strings.Contains(root, "--ui-gallery-gap:") ||
		!strings.Contains(root, "--_gallery-gap: var(--ui-gallery-gap, var(--ui-layout-gap-md, var(--spacing-md, 8px)));") {
		t.Errorf("gallery root must resolve --_gallery-gap from the knob without setting it, got:\n%s", root)
	}
	for _, c := range []struct{ step, px string }{{"xs", "2px"}, {"sm", "4px"}, {"lg", "16px"}, {"xl", "24px"}} {
		want := "{ --_gallery-gap: var(--ui-layout-gap-" + c.step + ", var(--spacing-" + c.step + ", " + c.px + ")); }"
		mustContainS(t, gal, ".fui-gallery--gap-"+c.step+" "+want)
	}
	mustNotContainS(t, gal, "var(--ui-gallery-gap)")
	for _, c := range []struct{ step, px string }{{"xs", "2px"}, {"sm", "4px"}, {"lg", "16px"}, {"xl", "24px"}, {"2xl", "32px"}} {
		want := "gap: var(--ui-layout-gap-" + c.step + ", var(--spacing-" + c.step + ", " + c.px + "));"
		line := css[strings.Index(css, ".fui-layout--gap-"+c.step+" "):]
		if line = line[:strings.Index(line, "}")]; !strings.Contains(line, want) {
			t.Errorf("gap-%s must read %s, got %q", c.step, want, line)
		}
	}
}

func TestPageHeaderSectionTitleKnob(t *testing.T) {
	t.Parallel()
	body := ruleBody(t, pageHeaderCSS(style.DefaultTheme()), "h2.fui-page-header__title")
	mustContainS(t, body, "var(--ui-page-header-section-title-size, var(--text-xl, 1.25rem))")
	mustNotContainS(t, body, "--ui-page-header-title-size")
}

func TestPageHeaderSubsectionTitleSteps(t *testing.T) {
	t.Parallel()
	body := ruleBody(t, pageHeaderCSS(style.DefaultTheme()), ":is(h3, h4, h5, h6).fui-page-header__title")
	mustContainS(t, body, "var(--ui-page-header-subsection-title-size, var(--text-base, 1rem))")
}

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
		failIf(t, !strings.Contains(css, "@media (max-width: 839.98px)") || !strings.Contains(css, coarse), "%s should switch to mobile sizing below the theme's md breakpoint and on coarse pointers", entry.Name)
	}
}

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
		mustTrue(t, below.MatchString(css), "%s has no 16px floor below the theme's md breakpoint", name)
		mustTrue(t, coarse.MatchString(css), "%s has no 16px floor on a coarse pointer", name)
		mustNotContainS(t, css, "767.98px")
	}
	for name, size := range map[string]string{"ui-cmd-palette": "max(16px, var(--text-base, 1rem))", "ui-onetimecode": "max(16px, var(--text-lg, 1.125rem))"} {
		mustContainS(t, sheets[name], "font-size: "+size+";")
	}
}

func TestDangerButtonColorTokens(t *testing.T) {
	t.Parallel()
	css := buttonCSS(style.DefaultTheme())
	i := strings.Index(css, ".fui-button--danger {")
	fatalIf(t, i < 0, "fui-button--danger rule missing")
	rule := css[i:]
	rule = rule[:strings.Index(rule, "}")]
	mustContainS(t, rule, "background: var(--fui-button-danger-bg)", "color: var(--fui-button-danger-fg)", "border-color: var(--fui-button-danger-border)")
	root := theme.Default(theme.Overrides{}).CSSCustomProperties()
	mustContainS(t, root, "--fui-button-danger-bg: var(--color-danger);")
}

func TestBellBadgeColorTokens(t *testing.T) {
	t.Parallel()
	css := sheetCSS(&notificationBellStyle)
	i := strings.Index(css, ".fui-notification-bell__badge {")
	fatalIf(t, i < 0, "badge rule missing")
	rule := css[i:]
	rule = rule[:strings.Index(rule, "}")]
	mustContainS(t, rule, "background: var(--color-danger, #B91C1C)", "color: var(--color-primary-fg, #FFFFFF)")
}

func TestButtonLargeUsesLargerTextToken(t *testing.T) {
	t.Parallel()
	css := buttonCSS(style.DefaultTheme())
	fontSize := func(selector string) string {
		t.Helper()
		i := strings.Index(css, selector+" {")
		fatalIf(t, i < 0, "%s rule missing", selector)
		rule := css[i:]
		rule = rule[:strings.Index(rule, "}")]
		j := strings.Index(rule, "font-size: ")
		fatalIf(t, j < 0, "%s sets no font-size:\n%s", selector, rule)
		v := rule[j+len("font-size: "):]
		return v[:strings.Index(v, ";")]
	}
	base, large := fontSize(".fui-button"), fontSize(".fui-button--large")
	mustTrue(t, base == "var(--text-sm)", "default button font-size = %s, want var(--text-sm)", base)
	mustTrue(t, large == "var(--text-base)", "large button font-size = %s, want var(--text-base), one step above the default", large)
}

func TestButtonWrapIsContainerDriven(t *testing.T) {
	t.Parallel()
	css := buttonCSS(style.DefaultTheme())
	mustContainS(t, css, "flex: 0 0 auto", "max-inline-size: 100%", "overflow-wrap: break-word")
	mustNotContainS(t, css, "overflow-wrap: anywhere", "white-space: nowrap", "@media (max-width: 40rem)")
}

var fontSizeDeclRe = regexp.MustCompile(`(?i)font-size\s*:\s*([^;}]*)`)

var fontShorthandRe = regexp.MustCompile(`(?i)font\s*:\s*([^;}]*)`)

var sizeLiteralRe = regexp.MustCompile(`\.?[0-9][0-9.]*(rem|px)`)

func countFontSizeLiterals(css string) (int, []string) {
	var hits []string
	for _, m := range fontSizeDeclRe.FindAllStringSubmatch(css, -1) {
		val := strings.TrimSpace(m[1])
		if strings.HasPrefix(val, "var(") {
			continue // token-with-fallback: the sweep's intended pattern
		}
		if strings.HasPrefix(val, strings.TrimSuffix(style.TouchFloor(""), ")")+"var(") {
			continue // a token floored at iOS Safari's 16px focus-zoom line
		}
		if sizeLiteralRe.MatchString(val) {
			hits = append(hits, "font-size: "+val)
		}
	}
	for _, m := range fontShorthandRe.FindAllStringSubmatch(css, -1) {
		val := strings.TrimSpace(m[1])
		if sizeLiteralRe.MatchString(val) {
			hits = append(hits, "font: "+val)
		}
	}
	return len(hits), hits
}

func TestFontSizeLiteralBudget(t *testing.T) {
	t.Parallel()
	const budget = 7
	theme := style.DefaultTheme()
	total := 0
	for _, e := range registry.All() {
		css := e.CSSFor(theme)
		n, hits := countFontSizeLiterals(css)
		if n > 0 {
			total += n
			t.Logf("%s: %d literal font-size decl(s): %v", e.Name, n, hits)
		}
	}
	mustTrue(t, total <= budget, "literal font-size declarations across registered sheets = %d, budget = %d — use var(--text-*) tokens (see log for offenders)", total, budget)
	t.Logf("TOTAL literal font-size declarations: %d", total)
}

var fuiBridgeRe = regexp.MustCompile(`var\(--fui-(?:border|foreground|muted-bg|muted|primary|surface)\s*,\s*([^)\s,]+)`)

func assertBridgeChainsToCanonical(t *testing.T, name, css string) {
	t.Helper()
	for _, m := range fuiBridgeRe.FindAllStringSubmatch(css, -1) {
		failIf(t, !strings.HasPrefix(m[1], "var(--color-"), "%s: %q must chain to a canonical --color-* token before its literal fallback", name, m[0])
	}
}

func TestFuiBridgeChainsToColorTokens(t *testing.T) {
	t.Parallel()
	for name, css := range map[string]string{"counter": sheetCSS(&counterStyle), "tabs": tabsCSS(style.DefaultTheme()), "toggle": signalToggleCSS(style.DefaultTheme())} {
		mustContainS(t, css, "var(--fui-")
		assertBridgeChainsToCanonical(t, name, css)
	}
}

func TestSweepCoreScrubAttrsDropsHandlersAndControlBytes(t *testing.T) {
	t.Parallel()
	in := html.Attrs{"onclick": "x()", "OnLoad": "x()", "title": "a\x01b", "data-\x7fx": "v", "data-x": "ok", "aria-label": "fine"}
	out := scrubAttrs(in)
	fatalIf(t, len(out) != 2 || out["data-x"] != "ok" || out["aria-label"] != "fine", "scrubAttrs kept %v, want only data-x and aria-label", out)
	fatalIf(t, len(in) != 6, "scrubAttrs mutated its input: %v", in)
	fatalIf(t, scrubAttrs(nil) != nil, "scrubAttrs(nil) is not nil")
}

func TestSweepCoreShortIDTargetIsTheSameOnEveryRender(t *testing.T) {
	t.Parallel()
	target := regexp.MustCompile(`data-hui-copy-target="([^"]+)"`)
	first := target.FindStringSubmatch(string(ShortID(ShortIDConfig{Value: longID})))
	second := target.FindStringSubmatch(string(ShortID(ShortIDConfig{Value: longID})))
	other := target.FindStringSubmatch(string(ShortID(ShortIDConfig{Value: longID + "0"})))
	fatalIf(t, first == nil || second == nil || other == nil, "ShortID rendered no copy target")
	mustTrue(t, first[1] == second[1], "one value got two copy targets: %q and %q", first[1], second[1])
	mustTrue(t, first[1] != other[1], "two values share the copy target %q", first[1])
}

func TestSweepCoreInvalidateScreensDropsAHalfDecodedHeader(t *testing.T) {
	t.Parallel()
	w := httptest.NewRecorder()
	w.Header().Set("X-Gofastr-Invalidate", `["/kept-by-mistake", 5]`)
	InvalidateScreens(w, "/orders")
	if got := w.Header().Get("X-Gofastr-Invalidate"); got != `["/orders"]` {
		t.Fatalf("header = %s, want only the new path", got)
	}
}

func TestSweepCoreThemedWrapsInTheOverrideClass(t *testing.T) {
	t.Parallel()
	ref := style.RegisterThemeOverride(theme.Default(theme.Overrides{Primary: "#123456", Dark: &theme.Overrides{}}))
	got := string(Themed(ref, render.Text("x")))
	if want := `<div class="` + ref.Class() + `">x</div>`; got != want {
		t.Fatalf("Themed = %s, want %s", got, want)
	}
}

func TestSweepCoreStatusIconRefusesCSSBreakers(t *testing.T) {
	t.Parallel()
	for i, icon := range []string{`"`, `\`, "a\nb", "a\rb"} {
		wantPanic(t, "status icon "+icon, func() {
			RegisterStatusVariant("sweep-icon-"+string(rune('a'+i)), StatusVariantCSS{Color: "#000", Icon: icon})
		})
	}
}

func TestSweepCoreButtonClassTokensDefaultToPrimary(t *testing.T) {
	t.Parallel()
	if got := buttonClassTokens("", ButtonSizeDefault); got != "fui-button fui-button--primary" {
		t.Fatalf("buttonClassTokens(\"\") = %q, want the primary variant", got)
	}
}

func TestSweepCoreComponentCSSGoesInsideHead(t *testing.T) {
	t.Parallel()
	button := Button(ButtonConfig{Label: "Save"})
	doc := render.Join(render.Raw("<html><head></head><body>"), button, render.Raw("</body></html>"))
	if out := string(WithComponentCSS(doc, style.DefaultTheme())); !strings.HasPrefix(out, "<html><head><style>") {
		t.Fatalf("styles are not the head's first child:\n%.80s", out)
	}
	if out := string(WithComponentCSS(button, style.DefaultTheme())); !strings.HasPrefix(out, "<style>") {
		t.Fatalf("a headless document does not start with its styles:\n%.80s", out)
	}
}

func TestSweepCoreButtonVariantRuleIsAPlainClassRule(t *testing.T) {
	t.Parallel()
	css := buttonCSS(style.DefaultTheme())
	if !regexp.MustCompile(`(?m)^\.fui-button--brand \{`).MatchString(css) {
		t.Fatalf("the registered variant is not a plain .fui-button--brand rule:\n%s", css)
	}
}

func TestSweepCoreExtraAttrsSerializeSorted(t *testing.T) {
	t.Parallel()
	for range 20 {
		if got := serializeExtraAttrs(html.Attrs{"c": "3", "a": "1", "b": "2", "d": "4"}); got != ` a="1" b="2" c="3" d="4"` {
			t.Fatalf("serializeExtraAttrs = %q, want keys in order", got)
		}
	}
}

func TestSweepCoreVariantRegistrationNamesItsFault(t *testing.T) {
	t.Parallel()
	ok := VariantCSS{Props: []string{"color", "red"}}
	for _, tc := range []struct {
		name string
		css  VariantCSS
		seal bool
		want string
	}{
		{"odd", VariantCSS{Props: []string{"color"}}, false, "odd count"},
		{"hover-odd", VariantCSS{Props: []string{"color", "red"}, Hover: []string{"x"}}, false, "odd count"},
		{"empty", VariantCSS{}, false, "Props must be non-empty"},
		{"Bad Name", ok, false, "name must be"},
		{"-lead", ok, false, "name must be"},
		{"taken", ok, false, "collides"},
		{"late", ok, true, "called after"},
	} {
		set := &variantSet{sheet: "ui-sweep", reserved: []string{"taken"}}
		if tc.seal {
			set.sealAndSnapshot()
		}
		func() {
			defer func() {
				if r, _ := recover().(string); !strings.Contains(r, tc.want) {
					t.Errorf("%s: panic %q, want one naming %q", tc.name, r, tc.want)
				}
			}()
			set.register("RegisterButtonVariant", tc.name, kindVariant, tc.css)
		}()
	}
}

func TestSweepCoreStatusVariantRefusesConsumerModifierNames(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"interactive", "floating", "at-top-right", "at-bottom-left"} {
		wantPanic(t, "status variant "+name, func() {
			RegisterStatusVariant(name, StatusVariantCSS{Color: "#000"})
		})
	}
}

func TestSweepCoreVariantSnapshotIsSorted(t *testing.T) {
	t.Parallel()
	set := &variantSet{sheet: "ui-sweep"}
	for _, n := range []string{"delta", "alpha", "charlie", "bravo", "echo"} {
		set.register("RegisterButtonVariant", n, kindVariant, VariantCSS{Props: []string{"color", "red"}})
	}
	for range 10 {
		if got := strings.Join(set.sealAndSnapshot(), ","); got != "alpha,bravo,charlie,delta,echo" {
			t.Fatalf("snapshot order %s, want sorted", got)
		}
	}
}

func uiClassTokens(h string) []string {
	var bad []string
	for _, m := range tokClassAttrRe.FindAllStringSubmatch(h, -1) {
		for _, tok := range strings.Fields(m[1]) {
			if strings.HasPrefix(tok, "ui-") {
				bad = append(bad, tok)
			}
		}
	}
	return bad
}

func slotsHTML(b *widget.Builder) string {
	var sb strings.Builder
	for _, s := range b.Definition().Slots {
		sb.WriteString(string(s.Component.Render()))
	}
	return sb.String()
}

func TestNoteOnlyComponentsRenderNoUIClassTokens(t *testing.T) {
	t.Parallel()
	items := []GalleryItem{{Src: "/a.png", Alt: "a", Caption: "cap"}, {Src: "/b.png", Alt: "b"}}
	palette, paletteW := CommandPalette(CommandPaletteConfig{Name: "cp", RPCPath: "/commands/search", FallbackHref: "/search"})
	confirm, confirmW := ConfirmAction(ConfirmActionConfig{Name: "del", TriggerLabel: "Delete", Title: "Delete?", Body: "Permanent.", RPCPath: "/del"})
	bell, bellW := NotificationBell(NotificationBellConfig{Name: "bell", Label: "Notifications", Href: "/notifications", UnreadCount: 3})
	cases := map[string]render.HTML{
		"gallery grid":     Gallery(GalleryConfig{Items: items}),
		"gallery strip":    Gallery(GalleryConfig{Items: items, Variant: GalleryStrip, CaptionMode: GalleryCaptionOverlay}),
		"gallery masonry":  Gallery(GalleryConfig{Items: items, Variant: GalleryMasonry, CaptionMode: GalleryCaptionOff}),
		"gallery lightbox": Gallery(GalleryConfig{Items: items, ID: "g", Lightbox: "lb"}),
		"gallery hreffn":   Gallery(GalleryConfig{Items: items, HrefFn: func(i int, _ GalleryItem) string { return "/p" }}),
		"datatable":        DataTableRows(DataTableConfig{}, []Column{{Key: "price", Header: "Price", Sortable: true}}, []Row{{Cells: map[string]render.HTML{"price": render.Text("9")}}}),
		"datatable empty":  DataTableRows(DataTableConfig{}, []Column{{Key: "x", Header: "X"}}, nil),
		"palette":          palette + render.HTML(slotsHTML(paletteW)), "confirm": confirm + render.HTML(slotsHTML(confirmW)),
		"bell":          bell + render.HTML(slotsHTML(bellW)),
		"global search": GlobalSearch(GlobalSearchConfig{ID: "s", Name: "q", Label: "Search", RPCPath: "/s", SignalName: "x", NoScriptAction: "/s"}),
		"pipeline image": PipelineImage(PipelineImageConfig{
			Fallback: "/hero.jpg", Alt: "Hero", Width: 800, Height: 600,
			Sources:     []PipelineSource{{URL: "/hero.webp", Width: 800, Type: "image/webp"}},
			Placeholder: testPlaceholder, Fit: ImageFitContain, Aspect: ImageAspect16x9, Rounded: true,
		}),
	}
	for name, h := range cases {
		if !strings.Contains(string(h), `class="`) {
			t.Errorf("%s: rendered no class attribute, the sweep cannot see it:\n%s", name, h)
			continue
		}
		if bad := uiClassTokens(string(h)); len(bad) > 0 {
			t.Errorf("%s renders ui- class tokens %v; framework/ui classes are fui-:\n%s", name, bad, h)
		}
	}
}

var (
	testBrandVariant = RegisterButtonVariant("brand", VariantCSS{
		Props: []string{"background", "{colors.primary}", "color", "#fff", "border-color", "transparent"},
		Hover: []string{"filter", "none", "opacity", "0.9"},
		Focus: []string{"outline", "2px solid {colors.text-subtle}", "outline-offset", "2px"},
	})
	testHeroSize   = RegisterButtonSize("hero", VariantCSS{Props: []string{"padding", "18px 32px", "font-size", "1.15rem"}})
	testPromoCard  = RegisterCardVariant("promo", VariantCSS{Props: []string{"border", "2px solid {colors.primary}"}, Hover: []string{"box-shadow", "{shadows.md}"}})
	testBetaStatus = RegisterStatusVariant("beta", StatusVariantCSS{Color: "{colors.primary}", Icon: "β"})
	_              = RegisterButtonVariant("duptest", VariantCSS{Props: []string{"background", "#000"}})
)

func wantPanic(t *testing.T, msg string, fn func()) {
	t.Helper()
	mustPanic(t, func() { fn() })
}

func TestRegisteredButtonVariantRenders(t *testing.T) {
	t.Parallel()
	h := Button(ButtonConfig{Label: "Buy", Variant: testBrandVariant})
	mustContain(t, h, "fui-button--brand")
}

func TestLinkButtonHonorsButtonVariant(t *testing.T) {
	t.Parallel()
	h := LinkButton(LinkButtonConfig{Label: "Docs", Href: "/docs", Variant: testBrandVariant})
	mustContain(t, h, "fui-button--brand", `href="/docs"`)
}

func TestRegisteredButtonSizeRenders(t *testing.T) {
	t.Parallel()
	h := Button(ButtonConfig{Label: "Go", Size: testHeroSize})
	mustContain(t, h, "fui-button--hero")
}

func TestButtonVariantCSSInSheet(t *testing.T) {
	t.Parallel()
	css := buttonCSS(style.DefaultTheme())
	mustContainS(t, css, `.fui-button--brand`, "var(--color-primary)", ".fui-button--brand:hover", ".fui-button--brand:focus-visible", `.fui-button--hero`)
}

func TestCustomVariantStylesToggleAction(t *testing.T) {
	t.Parallel()
	css := buttonCSS(style.DefaultTheme())
	h := string(ToggleAction(ToggleActionConfig{Endpoint: "/x", IdleLabel: "A", CommittedLabel: "B", Variant: testBrandVariant, Size: testHeroSize}))
	if !strings.Contains(h, `data-cui-comp="ui-toggle-action"`) ||
		!strings.Contains(h, "fui-button--brand") {
		t.Fatalf("ToggleAction markup missing marker/variant class:\n%s", h)
	}
	mustContainS(t, css, `.fui-button--brand {`, `.fui-button--hero {`)
	mustNotContainS(t, css, `[data-cui-comp="ui-toggle-action"].fui-button--brand`)
}

func TestButtonSheetServesVariantCSS(t *testing.T) {
	t.Parallel()
	e, ok := registry.Lookup("ui-button")
	fatalIf(t, !ok, "ui-button style not registered")
	css := e.CSSFor(style.DefaultTheme())
	mustContainS(t, css, ".fui-button--brand")
}

func TestRegisteredVariantLandsInTheClassMap(t *testing.T) {
	t.Parallel()
	mustEq(t, buttonClasses.get().Variant(headless.PartRoot, "brand"), "fui-button--brand")
	mustEq(t, buttonClasses.get().Variant(headless.PartRoot, "hero"), "fui-button--hero")
	mustEq(t, buttonClasses.get().Class(headless.PartRoot), "fui-button")
	mustEq(t, buttonClasses.get().Class(headless.PartIcon), "fui-button__icon")
}

func TestUnregisteredVariantStillPanics(t *testing.T) {
	t.Parallel()
	wantPanic(t, "Button unknown Variant", func() {
		Button(ButtonConfig{Label: "x", Variant: ButtonVariant("nope")})
	})
	wantPanic(t, "Button unknown Size", func() {
		Button(ButtonConfig{Label: "x", Size: ButtonSize("nope")})
	})
	wantPanic(t, "LinkButton unknown Variant", func() {
		LinkButton(LinkButtonConfig{Label: "x", Href: "/x", Variant: ButtonVariant("nope")})
	})
	wantPanic(t, "StatusBadge unknown Variant", func() {
		StatusBadge(StatusBadgeConfig{Label: "x", Variant: StatusVariant("nope")})
	})
	wantPanic(t, "Callout unknown Variant", func() {
		Callout(CalloutConfig{Title: "x", Variant: StatusVariant("nope")})
	})
	wantPanic(t, "Tag unknown Variant", func() {
		Tag(TagConfig{Label: "x", Variant: StatusVariant("nope")})
	})
	wantPanic(t, "Notification unknown Variant", func() {
		Notification(NotificationConfig{Title: "x", Variant: StatusVariant("nope")})
	})
}

func TestDuplicateVariantPanics(t *testing.T) {
	t.Parallel()
	wantPanic(t, "duplicate variant registration", func() {
		RegisterButtonVariant("duptest", VariantCSS{Props: []string{"background", "#111"}})
	})
}

func TestReservedVariantNamePanics(t *testing.T) {
	t.Parallel()
	wantPanic(t, "built-in button variant name", func() {
		RegisterButtonVariant("primary", VariantCSS{Props: []string{"background", "#111"}})
	})
	wantPanic(t, "built-in button size name", func() {
		RegisterButtonSize("small", VariantCSS{Props: []string{"padding", "2px"}})
	})
	wantPanic(t, "reserved card class name", func() {
		RegisterCardVariant("interactive", VariantCSS{Props: []string{"border", "0"}})
	})
	wantPanic(t, "built-in status variant name", func() {
		RegisterStatusVariant("success", StatusVariantCSS{Color: "#0f0"})
	})
}

func TestBadVariantShapePanics(t *testing.T) {
	t.Parallel()
	wantPanicNaming(t, "odd count", func() {
		RegisterButtonVariant("odd-props", VariantCSS{Props: []string{"background"}})
	})
	wantPanicNaming(t, "Props must be non-empty", func() {
		RegisterButtonVariant("no-props", VariantCSS{})
	})
	wantPanicNaming(t, "name must be", func() {
		RegisterButtonVariant("Bad Name", VariantCSS{Props: []string{"background", "#111"}})
	})
	wantPanicNaming(t, "Color is required", func() {
		RegisterStatusVariant("no-color", StatusVariantCSS{})
	})
}

func wantPanicNaming(t *testing.T, want string, fn func()) {
	t.Helper()
	defer func() {
		if r, _ := recover().(string); !strings.Contains(r, want) {
			t.Errorf("panic %q, want one naming %q", r, want)
		}
	}()
	fn()
}

func TestRegisterAfterBuildPanics(t *testing.T) {
	t.Parallel()
	_ = buttonCSS(style.DefaultTheme()) // materializes the sheet → seals
	wantPanic(t, "registration after the sheet was built", func() {
		RegisterButtonVariant("too-late", VariantCSS{Props: []string{"background", "#111"}})
	})
}

func TestCardUnknownVariantPanics(t *testing.T) {
	t.Parallel()
	wantPanic(t, "Card unknown Variant", func() {
		Card(CardConfig{Variant: CardVariant("nope"), Heading: "x"})
	})
}

func TestSidebarBadVariantPanics(t *testing.T) {
	t.Parallel()
	wantPanic(t, "Sidebar unknown Variant", func() {
		_ = Sidebar(SidebarConfig{Variant: SidebarVariant("nope")}).Render()
	})
}

func TestCardRegisteredVariantRenders(t *testing.T) {
	t.Parallel()
	h := Card(CardConfig{Variant: testPromoCard, Heading: "Deal"}, render.Text("body"))
	mustContain(t, h, "fui-card--promo")
	css := cardCSS(style.DefaultTheme())
	mustContainS(t, css, `[data-cui-comp="ui-card"].fui-card--promo`, ".fui-card--promo:hover")
}

func TestStatusVariantSpansComponents(t *testing.T) {
	t.Parallel()
	mustContain(t, StatusBadge(StatusBadgeConfig{Label: "Beta", Variant: testBetaStatus}), "fui-badge--beta")
	mustContain(t, Callout(CalloutConfig{Title: "Beta", Variant: testBetaStatus}, render.Text("b")), "fui-callout--beta")
	mustContain(t, Tag(TagConfig{Label: "Beta", Variant: testBetaStatus}), "fui-tag--beta")
	mustContain(t, Notification(NotificationConfig{Title: "Beta", Variant: testBetaStatus}), "fui-notification--beta")
}

func TestStatusVariantCSSInAllSheets(t *testing.T) {
	t.Parallel()
	th := style.DefaultTheme()
	cases := []struct {
		sheet string
		css   string
		want  string
	}{
		{"ui-badge", statusBadgeCSS(th), `[data-cui-comp="ui-badge"].fui-badge--beta`},
		{"ui-badge", statusBadgeCSS(th), "color-mix(in oklab, var(--color-primary) 15%"},
		{"ui-tag", tagCSS(th), `[data-cui-comp="ui-tag"].fui-tag--beta`},
		{"ui-callout", calloutCSS(th), "--ui-callout-accent: var(--color-primary)"},
		{"ui-notification", notificationCSS(th), `[data-cui-comp="ui-notification"].fui-notification--beta`},
	}
	for _, c := range cases {
		mustContainS(t, c.css, c.want)
	}
}

func TestStatusVariantIconFlowsThrough(t *testing.T) {
	t.Parallel()
	mustEq(t, notificationGlyph(testBetaStatus), "β")
	mustContainS(t, calloutCSS(style.DefaultTheme()), `"β"`)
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
