package ui

import (
	"context"
	"encoding/json"
	"fmt"
	stdhtml "html"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/interactive"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/middleware"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
	"github.com/DonaldMurillo/gofastr/framework/i18nui"
	"github.com/DonaldMurillo/gofastr/framework/ui/theme"
)

func guardRefuses(f func()) (refused bool) {
	defer func() { refused = recover() != nil }()
	f()
	return false
}

func TestSameOriginPathGuardsAgree(t *testing.T) {
	t.Parallel()
	sites := map[string]func(p string){
		"CommandPalette FallbackHref": func(p string) {
			CommandPaletteTrigger(context.Background(), CommandPaletteConfig{RPCPath: "/s", FallbackHref: p})
		},
		"ShortcutSheet FallbackHref": func(p string) {
			ShortcutSheetTrigger(context.Background(), ShortcutSheetConfig{FallbackHref: p, Items: []ShortcutItem{{Chord: "?", Label: "Help"}}})
		},
		"InlineEdit Action": func(p string) {
			InlineEdit(InlineEditConfig{Display: "d", Label: "l", Control: "<input>", Action: p, Return: "/ok"})
		},
		"headless Island Endpoint": func(p string) {
			headless.Pagination(headless.PaginationProps{AriaLabel: "Pages", Page: 1, Pages: 1, Island: headless.Island{Endpoint: p, Signal: "s"}}, nil)
		},
	}
	for _, c := range []struct {
		path string
		ok   bool
	}{
		{"/ok", true}, {"/a/b?c=1", true}, {"/", true},
		{"", false}, {"#", false}, {"ok", false}, {"//evil.example", false},
		{`/\evil`, false}, {`/x\evil`, false}, {`/x?y=\z`, false},
		{"javascript:alert(1)", false}, {"https://x/y", false},
		{"/\t/x", false}, {"/\n/x", false}, {"/\r/x", false}, {"/%2F/x", false},
	} {
		for name, site := range sites {
			if refused := guardRefuses(func() { site(c.path) }); refused == c.ok {
				t.Errorf("%s %q: refused=%v, want refused=%v", name, c.path, refused, !c.ok)
			}
		}
	}
}

func TestSignalNameGuardsAgree(t *testing.T) {
	t.Parallel()
	sites := map[string]func(name string){
		"ConfirmAction SuccessSignal": func(n string) {
			ConfirmAction(ConfirmActionConfig{Name: "d", TriggerLabel: "Delete", Title: "T", Body: "B", RPCPath: "/d", SuccessSignal: n})
		},
		"interactive.SetSignal": func(n string) { interactive.SetSignal(n) },
		"interactive.SetLocal":  func(n string) { interactive.SetLocal("<button>x</button>", n, "1") },
		"headless Counter":      func(n string) { headless.Counter(headless.CounterProps{Signal: n}, nil) },
	}
	for _, c := range []struct {
		name string
		ok   bool
	}{
		{"count", true}, {"row-2_total", true}, {"Constructor", true}, {"proto", true},
		{"__proto__", false}, {"constructor", false}, {"prototype", false},
	} {
		for site, emit := range sites {
			if refused := guardRefuses(func() { emit(c.name) }); refused == c.ok {
				t.Errorf("%s %q: refused=%v, want refused=%v", site, c.name, refused, !c.ok)
			}
		}
	}
}

func TestShortcutSheetFallbackHrefStaysOnOrigin(t *testing.T) {
	t.Parallel()
	base, _ := url.Parse("https://app.example/page")
	hrefRe := regexp.MustCompile(`href="([^"]*)"`)
	browserStrip := strings.NewReplacer("\t", "", "\n", "", "\r", "")
	for _, p := range []string{"/help", "/help?x=1", "/\t/evil.example", "/\n/evil.example", "/\r\n/evil.example", "/%09/evil.example"} {
		var out string
		if guardRefuses(func() {
			out = string(ShortcutSheetTrigger(context.Background(), ShortcutSheetConfig{FallbackHref: p, Items: []ShortcutItem{{Chord: "?", Label: "Help"}}}))
		}) {
			continue
		}
		m := hrefRe.FindStringSubmatch(out)
		fatalIf(t, m == nil, "FallbackHref %q: no href in %s", p, out)
		ref, err := url.Parse(browserStrip.Replace(unescapeAttr(m[1])))
		if err != nil {
			t.Errorf("FallbackHref %q rendered an unparseable href %q", p, m[1])
			continue
		}
		if got := base.ResolveReference(ref); got.Host != base.Host {
			t.Errorf("FallbackHref %q rendered href %q, which a browser follows to %s", p, m[1], got.Host)
		}
	}
}

func unescapeAttr(s string) string {
	return strings.NewReplacer("&#9;", "\t", "&#10;", "\n", "&#13;", "\r", "&amp;", "&", "&#34;", `"`, "&#39;", "'").Replace(s)
}

func TestActionList(t *testing.T) {
	t.Parallel()
	out := string(ActionList(ActionListConfig{Label: "Account", Items: []ActionListItem{{Label: "Account settings", Href: "/admin/account", Icon: "user"}, {Label: "Sign out", Action: new(interactive.Post("/auth/logout"))}}}))
	mustContainS(t, out, `<ul aria-label="Account" class="fui-action-list"`, `<a class="fui-action-list__item" href="/admin/account"`, `<button class="fui-action-list__item" data-cui-rpc="/auth/logout" data-cui-rpc-method="POST" type="button"`, `data-cui-rpc="/auth/logout"`, `>Sign out<`)
	mustNotContainS(t, out, `role="menu`)
	css := sheetCSS(&actionListStyle)
	mustContainS(t, css, `min-height: var(--spacing-touch-target, 44px)`)
	for _, bad := range []ActionListItem{{Label: "x"}, {Label: "x", Href: "/a", Action: new(interactive.Post("/b"))}, {Href: "/a"}, {Label: "x", Href: "/a", Icon: "nope"}} {
		func() {
			defer func() {
				mustTrue(t, recover() != nil, "ActionList took %+v", bad)
			}()
			ActionList(ActionListConfig{Items: []ActionListItem{bad}})
		}()
	}
}

func TestActionListSeparatorDisabledExternalDescriptionAndDangerCSS(t *testing.T) {
	t.Parallel()
	act := interactive.Post("/api/delete")
	out := string(ActionList(ActionListConfig{
		Label: "Workspace",
		Items: []ActionListItem{
			{Label: "API keys", Description: "Rotate tokens and webhooks", Href: "/settings/keys", Icon: "key"},
			{Label: "Package docs", Href: "https://pkg.go.dev", External: true, Icon: "external-link"},
			{Separator: true},
			{Label: "Export CSV", Href: "/export", Disabled: true},
			{Label: "Purge cache", Action: &act, Disabled: true},
			{Label: "Delete", Action: &act, Danger: true, Icon: "trash"},
		},
	}))
	mustContainS(t, out, `class="fui-action-list__desc">Rotate tokens and webhooks<`, `href="https://pkg.go.dev" rel="noopener noreferrer" target="_blank"`, `<li aria-hidden="true" data-cui-internal=""><hr class="fui-action-list__sep"></li>`, `<span aria-disabled="true" class="fui-action-list__item fui-action-list__item--disabled"`, `<button class="fui-action-list__item fui-action-list__item--disabled" disabled="" type="button"`, `fui-action-list__item--danger`)
	mustNotContainS(t, out, `href="/export"`)
	css := sheetCSS(&actionListStyle)
	mustContainS(t, css, ".fui-action-list__item--danger svg { color: currentColor; }", "color-mix(in oklab, var(--color-danger, #B91C1C) 10%, transparent)", ".fui-action-list__item--disabled", ".fui-action-list__sep")
}

func TestDropdownAvatarTrigger(t *testing.T) {
	t.Parallel()
	out := string(Dropdown(DropdownConfig{Label: "Account", Avatar: &AvatarConfig{Name: "Ada Lovelace"}, Content: "<p>x</p>", Align: DropdownEnd}))
	mustContainS(t, out, "fui-dropmenu__trigger--avatar", ">AL<", `<span class="fui-visually-hidden" data-cui-internal="">Account</span></summary>`)
	mustNotContainS(t, out, "fui-dropmenu__label")
	ddCSS := sheetCSS(&dropdownStyle)
	mustNotContainS(t, ddCSS, "[open] > summary.fui-dropmenu__trigger--avatar {\n  justify-content")
	cdCSS := sheetCSS(&confirmDialogStyle)
	mustContainS(t, cdCSS, "gap: var(--ui-confirm-dialog-actions-gap, var(--spacing-md, 8px));")
	defer func() {
		mustTrue(t, recover() != nil, "Avatar beside Icon did not panic")
	}()
	Dropdown(DropdownConfig{Label: "Account", Avatar: &AvatarConfig{Name: "A"}, Icon: "user", Content: "<p>x</p>"})
}

func TestThemePillFill(t *testing.T) {
	t.Parallel()
	mustContainS(t, string(ThemeToggle(ThemeToggleConfig{Variant: ThemeTogglePill, Fill: true})), "fui-theme-toggle--fill")
	mustNotContainS(t, string(ThemeToggle(ThemeToggleConfig{Variant: ThemeTogglePill})), "fui-theme-toggle--fill")
	th := style.DefaultTheme()
	th.Colors.Primary = style.Color{Name: "primary", Value: "#654321"}
	mustContainS(t, string(ThemePicker(ThemePickerConfig{Themes: []ThemeChoice{{Label: testPhrase("Brutal"), Theme: style.RegisterThemeOverride(th)}}, Fill: true})), "fui-theme-toggle--fill")
	mustContainS(t, sheetCSS(&themeToggleStyle), `.fui-theme-toggle--fill .fui-theme-toggle__option { flex: 1 1 0; }`)
}

func TestParseButtonVariant(t *testing.T) {
	t.Parallel()
	cases := []struct {
		in   string
		want ButtonVariant
		ok   bool
	}{
		{"primary", ButtonPrimary, true},
		{"secondary", ButtonSecondary, true},
		{"danger", ButtonDanger, true},
		{"ghost", ButtonGhost, true},
		{"brand", testBrandVariant, true},
		{"Brand", ButtonVariant(""), false},
		{"", ButtonVariant(""), false},
		{"Primary", ButtonVariant(""), false},
		{"SECONDARY", ButtonVariant(""), false},
		{"link", ButtonVariant(""), false},
		{"outline", ButtonVariant(""), false},
		{"bogus", ButtonVariant(""), false},
	}
	for _, c := range cases {
		got, ok := ParseButtonVariant(c.in)
		failIf(t, ok != c.ok || got != c.want, "ParseButtonVariant(%q) = (%q, %v), want (%q, %v)", c.in, got, ok, c.want, c.ok)
	}
}

const controlBorder = "var(--ui-control-border, var(--color-text-subtle))"

func TestControlBordersMeetNonTextContrast(t *testing.T) {
	t.Parallel()
	th := theme.Default()
	for _, c := range []struct {
		style    *registry.LazyStyle
		selector string
	}{
		{&toggleStyle, ".fui-choice__input {"},
		{&toggleStyle, ".fui-switch__input {"},
		{&formFieldStyle, ".fui-input {"},
		{&textAreaStyle, ".fui-textarea {"},
		{&selectStyle, ".fui-select {"},
		{&comboboxStyle, ".fui-combobox__input {"},
		{&inputGroupStyle, ".fui-input-group {"},
		{&multiselectStyle, `[data-cui-comp="ui-multiselect"] details {`},
		{&numberInputStyle, ".fui-number-input__row {"},
		{&passwordInputStyle, ".fui-password {"},
		{&searchInputStyle, ".fui-search {"},
		{&tagInputStyle, ".fui-tag-input__zone {"},
		{&colorFieldStyle, ".fui-color__text {"},
		{&colorPickerStyle, ".fui-color-picker__input {"},
		{&timePickerStyle, ".fui-time-picker__input {"},
		{&globalSearchStyle, ".fui-global-search__input {"},
	} {
		matched, hasBorder := hasBorderRule(c.style.Entry().CSSFor(th), c.selector, "solid "+controlBorder)
		if !matched {
			t.Errorf("no %q rule", c.selector)
		} else if !hasBorder {
			t.Errorf("%s border does not read %s", c.selector, controlBorder)
		}
	}
	for _, w := range style.ContrastWarnings(th) {
		mustNotContainS(t, w, "text-subtle")
	}
}

func hasBorderRule(css, selector, want string) (matched, ok bool) {
	for rem := css; ; {
		i := strings.Index(rem, selector)
		if i < 0 {
			return matched, false
		}
		matched = true
		rest := rem[i:]
		end := strings.Index(rest, "}")
		if end < 0 {
			return matched, false
		}
		if strings.Contains(rest[:end], want) {
			return true, true
		}
		rem = rest[end+1:]
	}
}

func TestLinkButtonIcon(t *testing.T) {
	t.Parallel()
	RegisterIcon("test-glyph", `<circle cx="12" cy="12" r="10"/>`)
	h := string(LinkButton(LinkButtonConfig{Label: "Repo", Href: "https://example.com", Icon: "test-glyph", External: true}))
	svg := strings.Index(h, "<svg")
	label := strings.Index(h, "Repo")
	fatalIf(t, svg == -1, "Icon should render an inline SVG:\n%s", h)
	mustTrue(t, svg <= label, "icon must precede the label:\n%s", h)
	mustContainS(t, h, `target="_blank"`)

	mustNotContain(t, LinkButton(LinkButtonConfig{Label: "Repo", Href: "/x", Icon: "no-such-icon"}), "<svg")
}

func TestConditionalFieldRequiresWhenName(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() {
		ConditionalField(ConditionalFieldConfig{WhenValue: "pro", Children: []render.HTML{render.Text("x")}})
	})
}

func TestConditionalFieldRequiresWhenValue(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() {
		ConditionalField(ConditionalFieldConfig{WhenName: "plan", Children: []render.HTML{render.Text("x")}})
	})
}

func TestConditionalFieldRendersVisible(t *testing.T) {
	t.Parallel()
	h := string(ConditionalField(ConditionalFieldConfig{WhenName: "plan", WhenValue: "pro", Children: []render.HTML{render.Text("Pro content")}}))
	mustContainS(t, h, `data-cui-comp="ui-conditional-field"`, `data-hui-when="plan"`, `data-hui-when-value="pro"`, "Pro content", "fui-when")
	mustNotContainS(t, h, "hidden", "aria-hidden")
}

func TestConditionalFieldCustomClass(t *testing.T) {
	t.Parallel()
	mustContain(t, ConditionalField(ConditionalFieldConfig{WhenName: "plan", WhenValue: "pro", Class: "extra", Children: []render.HTML{render.Text("x")}}), `"fui-when extra"`)
}

func TestConditionalFieldExtraAttrsCannotOverrideOwned(t *testing.T) {
	t.Parallel()
	h := string(ConditionalField(ConditionalFieldConfig{
		WhenName: "plan", WhenValue: "pro",
		ExtraAttrs: map[string]string{"data-test": "hook", "hidden": "", "aria-hidden": "true", "data-hui-when": "evil", "data-hui-when-value": "evil"},
		Children:   []render.HTML{render.Text("x")},
	}))
	mustContainS(t, h, `data-test="hook"`, `data-hui-when="plan"`, `data-hui-when-value="pro"`)
	mustNotContainS(t, h, "evil", "hidden")
}

func TestConditionalFieldInRendersJSONList(t *testing.T) {
	t.Parallel()
	h := string(ConditionalField(ConditionalFieldConfig{WhenName: "notify", WhenValues: []string{"email", `webhook, "both"]`}, Children: []render.HTML{render.Text("x")}}))
	mustContainS(t, h, `data-cui-comp="ui-conditional-field"`, `data-hui-when="notify"`, `data-hui-when-in="`)
	mustNotContainS(t, h, "data-hui-when-value")
	raw, _ := json.Marshal([]string{"email", `webhook, "both"]`})
	if want := `data-hui-when-in="` + render.Escape(string(raw)) + `"`; !strings.Contains(h, want) {
		t.Errorf("missing %q in: %s", want, h)
	}
	mustNotContainS(t, h, "hidden")
}

func TestConditionalFieldInRefusesAmbiguous(t *testing.T) {
	t.Parallel()
	defer func() { recover() }()
	ConditionalField(ConditionalFieldConfig{WhenName: "plan", WhenValue: "pro", WhenValues: []string{"pro"}, Children: []render.HTML{render.Text("x")}})
	t.Fatal("expected panic with both WhenValue and WhenValues")
}

func TestConditionalFieldInRequiresValues(t *testing.T) {
	t.Parallel()
	defer func() { recover() }()
	ConditionalField(ConditionalFieldConfig{WhenName: "plan", Children: []render.HTML{render.Text("x")}})
	t.Fatal("expected panic without WhenValue or WhenValues")
}

func TestConditionalFieldInExtraAttrsCannotOverrideOwned(t *testing.T) {
	t.Parallel()
	h := string(ConditionalField(ConditionalFieldConfig{
		WhenName:   "plan",
		WhenValues: []string{"pro"},
		ExtraAttrs: map[string]string{"data-hui-when-in": `["evil"]`},
		Children:   []render.HTML{render.Text("x")},
	}))
	mustContainS(t, h, `data-hui-when-in="[&quot;pro&quot;]"`)
	mustNotContainS(t, h, "evil")
}

func TestControlCarriesWiringAndTypedAttributes(t *testing.T) {
	t.Parallel()
	fc := headless.FieldControl{ID: "ctl-email", DescribedBy: "ctl-email-hint", Invalid: true, Required: true}
	h := string(Control(ControlConfig{Field: fc, Type: "email", Name: "email", Value: "a@b.c", AutoComplete: "email", MinLength: 3, MaxLength: 120}))
	mustContainS(t, h, `type="email"`, `name="email"`, `id="ctl-email"`, `value="a@b.c"`, `autocomplete="email"`, `minlength="3"`, `maxlength="120"`, `aria-describedby="ctl-email-hint"`, `aria-invalid="true"`, `required=""`, `class="fui-input"`)
}

func TestControlCarriesOwnedBounds(t *testing.T) {
	t.Parallel()
	h := string(Control(ControlConfig{Field: headless.FieldControl{ID: "n"}, Type: "number", Name: "n", Min: "0", Max: "10", Step: "0.5"}))
	mustContainS(t, h, `min="0"`, `max="10"`, `step="0.5"`)
	mustNotContain(t, Control(ControlConfig{Field: headless.FieldControl{ID: "n2"}, Type: "number", Name: "n2", ExtraAttrs: map[string]string{"max": "999"}}), `max="999"`)
}

func TestControlTakesTheIDAndRequiredFromTheField(t *testing.T) {
	t.Parallel()
	mustContain(t, Control(ControlConfig{Field: headless.FieldControl{ID: "from-field", Required: true}, Type: "text", Name: "t"}), `id="from-field"`, `required=""`)
}

func TestControlRequiresTheFieldAndName(t *testing.T) {
	t.Parallel()
	mustPanic := func(why string, fn func()) {
		t.Helper()
		mustPanic(t, func() { fn() })
	}
	mustPanic("no Field", func() {
		Control(ControlConfig{Type: "text", Name: "t"})
	})
	mustPanic("Required but no ID", func() {
		Control(ControlConfig{Field: headless.FieldControl{Required: true}, Type: "text", Name: "t"})
	})
	mustPanic("Invalid but no ID", func() {
		Control(ControlConfig{Field: headless.FieldControl{Invalid: true}, Type: "text", Name: "t"})
	})
	mustPanic("DescribedBy but no ID", func() {
		Control(ControlConfig{Field: headless.FieldControl{DescribedBy: "d"}, Type: "text", Name: "t"})
	})
	mustPanic("no Name", func() {
		Control(ControlConfig{Field: headless.FieldControl{ID: "x"}, Type: "text"})
	})
}

func TestCopyButtonBasic(t *testing.T) {
	t.Parallel()
	out := string(CopyButton(CopyButtonConfig{Target: "#code-1"}))
	wants := []string{
		`data-hui-copy-target="code-1"`, `data-hui-copy-sentence="Copied"`, `type="button"`, `class="fui-copy-btn__label"`, `>Copy<`,
		`class="fui-copy-btn__copied"`, `aria-hidden="true"`, `role="status"`, `aria-live="polite"`, `data-hui-copy-status=""`,
	}
	for _, w := range wants {
		mustContainS(t, out, w)
	}
}

func TestCopyButtonTile(t *testing.T) {
	t.Parallel()
	out := string(CopyButton(CopyButtonConfig{Target: "icon-name-search", Label: "search", Icon: "search", Tile: true, AriaLabel: "Copy search icon name"}))
	mustContainS(t, out, `fui-copy-btn-wrap--tile`, `fui-copy-btn--tile`, `width="24"`, `title="search"`, `aria-label="Copy search icon name"`, `data-hui-copy-target="icon-name-search"`, `role="status"`)
	for _, cfg := range []CopyButtonConfig{{Target: "x", Tile: true, IconOnly: true}, {Target: "x", Tile: true, Inline: true}, {Target: "x", Tile: true, Ghost: true}} {
		func() {
			mustPanic(t, func() { CopyButton(cfg) })
		}()
	}
}

func TestCopyButtonPanicsWithoutTarget(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() { CopyButton(CopyButtonConfig{}) })
}

func TestCopyButtonCustomLabels(t *testing.T) {
	t.Parallel()
	out := string(CopyButton(CopyButtonConfig{Target: "#tok", Label: "Copy token", CopiedLabel: "Token copied", AnnounceText: "Token copied to clipboard"}))
	mustContainS(t, out, ">Copy token<", ">Token copied<", `data-hui-copy-sentence="Token copied to clipboard"`)
}

func TestCopyButtonIconOnly(t *testing.T) {
	t.Parallel()
	out := string(CopyButton(CopyButtonConfig{Target: "#code", IconOnly: true}))
	mustContainS(t, out, `aria-label="Copy to clipboard"`)
	failIf(t, classTokenPresent(out, "fui-copy-btn__label") || classTokenPresent(out, "ui-copy-btn__label"), "icon-only must not render visible label span, got: %s", out)
	mustContainS(t, out, "fui-copy-btn--icon")
}

func wantCopyModifier(t *testing.T, cfg CopyButtonConfig, class, rule string) {
	t.Helper()
	mustClass(t, string(CopyButton(cfg)), class)
	mustNotClass(t, string(CopyButton(CopyButtonConfig{Target: "x", IconOnly: true})), class)
	mustContainS(t, flatCSS(sheetCSS(&copyButtonStyle)), "."+class+" { "+rule)
}

func TestCopyButtonInline(t *testing.T) {
	t.Parallel()
	wantCopyModifier(t, CopyButtonConfig{Target: "x", IconOnly: true, Inline: true}, "fui-copy-btn--inline", "--ui-copy-btn-size: 1.5rem;")
}

func TestCopyButtonGhost(t *testing.T) {
	t.Parallel()
	wantCopyModifier(t, CopyButtonConfig{Target: "x", IconOnly: true, Ghost: true}, "fui-copy-btn--ghost",
		"--ui-copy-btn-size: auto; --ui-copy-btn-border: transparent;")
}

func TestCopyButtonAriaLabelOverride(t *testing.T) {
	t.Parallel()
	mustContain(t, CopyButton(CopyButtonConfig{Target: "#x", IconOnly: true, AriaLabel: "Copy API key"}), `aria-label="Copy API key"`)
}

func TestCopyButtonExtraAttrsOnRoot(t *testing.T) {
	t.Parallel()
	h := CopyButton(CopyButtonConfig{Target: "#code", ExtraAttrs: map[string]string{"data-test": "hook"}})
	wantRootHook(t, string(h), "wrapper root")
}

func TestCopyButtonTargetRefusesSelector(t *testing.T) {
	t.Parallel()
	for _, target := range []string{"#code .line", ".code", "pre > code", "[data-x]", "code:first-child", "div#code"} {
		func() {
			defer func() {
				mustTrue(t, recover() != nil, "Target %q: expected a panic, got a render", target)
			}()
			CopyButton(CopyButtonConfig{Target: target})
		}()
	}
}

func TestCopyButtonIDOnButtonOnly(t *testing.T) {
	t.Parallel()
	out := string(CopyButton(CopyButtonConfig{Target: "code", ID: "x"}))
	if n := strings.Count(out, `id="x"`); n != 1 {
		t.Fatalf("id=\"x\" appears %d times, want once on the button:\n%s", n, out)
	}
	btn := out[strings.Index(out, "<button"):]
	btn = btn[:strings.Index(btn, ">")+1]
	mustContainS(t, btn, `id="x"`)
	mustNotContainS(t, string(CopyButton(CopyButtonConfig{Target: "code"})), ` id=`)
}

func TestCopyButtonTargetAcceptsID(t *testing.T) {
	t.Parallel()
	for _, target := range []string{"code-1", "#code-1"} {
		out := string(CopyButton(CopyButtonConfig{Target: target}))
		mustContainS(t, out, `data-hui-copy-target="code-1"`)
	}
}

func TestCopyButtonShowsAFailure(t *testing.T) {
	t.Parallel()
	h := string(CopyButton(CopyButtonConfig{Target: "code"}))
	mustContainS(t, h, `class="fui-copy-btn__failed"`, ">Not copied<")
	css := sheetCSS(&copyButtonStyle)
	mustContainS(t, css, `[data-hui-copy-state="failed"] .fui-copy-btn { background: color-mix(in oklab, var(--color-danger`, `[data-hui-copy-state] .fui-copy-btn .fui-copy-btn__label { opacity: 0; }`, `[data-hui-copy-state="failed"] .fui-copy-btn .fui-copy-btn__failed { display: inline;`, `.fui-copy-btn--tile :is(.fui-copy-btn__label, .fui-copy-btn__copied, .fui-copy-btn__failed)`)
}

func TestCopyButtonKeepsItsNameWhileAStateShows(t *testing.T) {
	t.Parallel()
	css := sheetCSS(&copyButtonStyle)
	mustNotContainS(t, css, `[data-hui-copy-state="done"] .fui-copy-btn .fui-copy-btn__label {display: none;}`, `[data-hui-copy-state="failed"] .fui-copy-btn .fui-copy-btn__label {display: none;}`)
	mustNotContain(t, CopyButton(CopyButtonConfig{Target: "code"}), `class="fui-copy-btn__label" aria-hidden`, `aria-hidden="true" class="fui-copy-btn__label"`)
}

func TestDropzoneAndUploadMarkupGolden(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		html render.HTML
	}{
		{"dropzone minimal", FileDropzone(FileDropzoneConfig{Name: "doc", Label: "Upload a document"})},
		{"dropzone full", FileDropzone(FileDropzoneConfig{
			Name: "photos", Label: "Drop photos", Prompt: "Pick some", Accept: "image/*",
			Multiple: true, Required: true, ShowPreview: true, MaxSizeMB: 5, Help: "JPEG or PNG",
			Error: "Too large", ID: "ph", Class: "wide",
			ExtraAttrs: html.Attrs{"data-test": "x", "data-hui-drop-input": "spoof", "title": "t"},
		})},
		{"dropzone disabled single", FileDropzone(FileDropzoneConfig{Name: "one", Label: "One file", Disabled: true, MaxSizeMB: 2})},
		{"upload minimal", FileUpload(FileUploadConfig{Name: "avatar", Label: "Upload avatar"})},
		{"upload full", FileUpload(FileUploadConfig{
			Name: "files", Label: "Attach files", ID: "att", Accept: ".pdf", Multiple: true,
			Required: true, MaxSizeMB: 10, Help: "PDF only", Error: "Required", Class: "c",
			ExtraAttrs: html.Attrs{"data-hui-drop": "spoof", "data-x": "y"},
		})},
		{"upload disabled", FileUpload(FileUploadConfig{Name: "d", Label: "Disabled", Disabled: true})},
	}
	var b strings.Builder
	for _, c := range cases {
		b.WriteString("== " + c.name + "\n" + string(c.html) + "\n")
	}
	const path = "testdata/dropzone_golden.txt"
	if os.Getenv("GOFASTR_UPDATE_DROPZONE_GOLDEN") == "1" {
		mustNoErr(t, os.MkdirAll("testdata", 0o755))
		mustNoErr(t, os.WriteFile(path, []byte(b.String()), 0o644))
	}
	want, err := os.ReadFile(path)
	fatalIf(t, err != nil, "%v (GOFASTR_UPDATE_DROPZONE_GOLDEN=1 writes it)", err)
	mustEq(t, b.String(), string(want))
}

func TestFileDropzoneRequiresName(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() { FileDropzone(FileDropzoneConfig{Label: "x"}) })
}

func TestFileDropzoneRequiresLabel(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() { FileDropzone(FileDropzoneConfig{Name: "x"}) })
}

func TestFileDropzoneEmitsFileInput(t *testing.T) {
	t.Parallel()
	mustContain(t, FileDropzone(FileDropzoneConfig{Name: "f", Label: "Files", Accept: "image/*", Multiple: true}), `type="file"`, `accept="image/*"`, "multiple")
}

func TestFileDropzoneAriaLabelOnRegion(t *testing.T) {
	t.Parallel()
	mustContain(t, FileDropzone(FileDropzoneConfig{Name: "f", Label: "Upload"}), `role="region"`, `aria-label="Upload"`)
}

func TestFileDropzoneUsesTheHeadlessDropHooks(t *testing.T) {
	t.Parallel()
	h := string(FileDropzone(FileDropzoneConfig{Name: "f", Label: "Upload"}))
	mustContainS(t, h, `data-hui-drop`, `data-hui-drop-input="f"`, `data-hui-drop-list`, `data-hui-drop-status`, `data-hui-drop-one="`, `data-hui-drop-many="`)
}

func TestFileDropzoneShowPreviewEmitsMarkers(t *testing.T) {
	t.Parallel()
	mustContain(t, FileDropzone(FileDropzoneConfig{Name: "photos", Label: "Photos", ShowPreview: true}), "data-fui-dropzone-preview", `data-fui-dropzone-preview-for="photos"`)
}

func TestFileDropzoneShowPreviewDefaultOff(t *testing.T) {
	t.Parallel()
	mustNotContain(t, FileDropzone(FileDropzoneConfig{Name: "f", Label: "x"}), "data-fui-dropzone-preview")
}

func TestFileDropzoneErrorState(t *testing.T) {
	t.Parallel()
	h := string(FileDropzone(FileDropzoneConfig{Name: "f", Label: "x", Error: "Too big"}))
	mustContainS(t, h, "is-error")
	if !strings.Contains(h, `id="`) || strings.Contains(h, `role="alert"`) {
		t.Errorf("Error message should be a plain described paragraph, no alert of its own:\n%s", h)
	}
}

func TestFileDropzoneMaxSizeMBInHelp(t *testing.T) {
	t.Parallel()
	mustContain(t, FileDropzone(FileDropzoneConfig{Name: "f", Label: "x", MaxSizeMB: 8}), "Max 8 MB")
}

func TestFileDropzoneExtraAttrsOnRoot(t *testing.T) {
	t.Parallel()
	h := FileDropzone(FileDropzoneConfig{Name: "f", Label: "x", ExtraAttrs: map[string]string{"data-test": "hook"}})
	wantRootHook(t, string(h), "dropzone root")
}

func TestFileDropzoneRefusesForgedRuntimeHooks(t *testing.T) {
	t.Parallel()
	h := string(FileDropzone(FileDropzoneConfig{
		Name: "docs", ID: "docs", Label: "Drop files",
		ExtraAttrs: html.Attrs{
			"data-hui-drop-input": "someone-elses-input",
			"data-hui-drop-one":   "pwned {name}",
			"data-hui-drop-list":  "someone-elses-list", "data-testid": "zone",
		},
	}))
	mustNotContainS(t, h, "someone-elses-input", "someone-elses-list", "pwned")
	mustContainS(t, h, `data-hui-drop-input="docs"`, `data-testid="zone"`)
}

func TestFileUploadWrapperRefusesForgedDropHook(t *testing.T) {
	t.Parallel()
	h := string(FileUpload(FileUploadConfig{Name: "avatar", ID: "avatar", Label: "Avatar", ExtraAttrs: html.Attrs{"data-hui-drop": "", "data-testid": "field"}}))
	mustCount(t, h, "data-hui-drop=", 1)
	mustContainS(t, h, `data-testid="field"`)
}

func TestFileDropzonePreviewDoesNotStealDropOwnership(t *testing.T) {
	t.Parallel()
	h := string(FileDropzone(FileDropzoneConfig{Name: "files", Label: "Files", ShowPreview: true}))
	mustCount(t, h, `data-hui-drop-list`, 1)
	mustCount(t, h, `data-hui-drop-status`, 1)
	mustCount(t, h, `data-fui-dropzone-preview=""`, 1)
	region := h[:strings.Index(h, "<input")]
	mustNotContainS(t, region, "data-fui-dropzone-preview")
}

func TestDropzoneErrorKeepsHelpDescribed(t *testing.T) {
	t.Parallel()
	mustContain(t, FileDropzone(FileDropzoneConfig{Name: "f", Label: "Files", Help: "PDF only", Error: "Too big"}), `aria-describedby="f-error f-help"`)
}

func TestUploadAndDropzoneDisabledCSS(t *testing.T) {
	t.Parallel()
	upload := sheetCSS(&fileUploadStyle)
	if !strings.Contains(upload, ".fui-upload-field:has(.fui-upload__input:disabled) .fui-upload__zone") ||
		!strings.Contains(upload, "cursor: not-allowed") {
		t.Fatalf("fileUploadCSS missing disabled not-allowed cursor rule:\n%s", upload)
	}
	drop := sheetCSS(&dropzoneStyle)
	mustContainS(t, drop, ".fui-drop.is-disabled .fui-drop__label-wrap", ".fui-drop:not(.is-disabled) .fui-drop__label-wrap:hover .fui-drop__zone")
}

func TestFileUploadRequiresName(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() { FileUpload(FileUploadConfig{Label: "Pick"}) })
}

func TestFileUploadRequiresLabel(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() { FileUpload(FileUploadConfig{Name: "f"}) })
}

func TestFileUploadRendersInputAndZone(t *testing.T) {
	t.Parallel()
	h := FileUpload(FileUploadConfig{Name: "doc", Label: "Document"})
	mustContain(t, h, `data-cui-comp="ui-fileupload"`, `type="file"`, `name="doc"`, `id="doc"`, `for="doc"`, "Document", `data-hui-drop`, `data-hui-drop-input="doc"`, `data-hui-drop-list`, `data-hui-drop-status`, "fui-upload__zone")
}

func TestFileUploadCarriesTheAnnouncementSentences(t *testing.T) {
	t.Parallel()
	h := FileUpload(FileUploadConfig{Name: "doc", Label: "Document"})
	mustContain(t, h, `data-hui-drop-one="`, `data-hui-drop-many="`)
}

func TestFileUploadMultipleEnablesMultipleAttr(t *testing.T) {
	t.Parallel()
	h := FileUpload(FileUploadConfig{Name: "f", Label: "x", Multiple: true})
	mustContain(t, h, "multiple", "Choose files, or drop them here")
}

func TestFileUploadAcceptIsPassthrough(t *testing.T) {
	t.Parallel()
	h := FileUpload(FileUploadConfig{Name: "f", Label: "x", Accept: "image/*"})
	mustContain(t, h, `accept="image/*"`)
}

func TestFileUploadErrorWiresAria(t *testing.T) {
	t.Parallel()
	h := FileUpload(FileUploadConfig{Name: "f", Label: "x", Error: "Too large"})
	mustContain(t, h, `aria-invalid="true"`, `aria-describedby="f-error"`, `id="f-error"`)
	mustNotContain(t, h, `role="alert"`)
	mustContain(t, h, "Too large")
}

func TestFileUploadHelpAndMaxSizeCompose(t *testing.T) {
	t.Parallel()
	h := FileUpload(FileUploadConfig{Name: "f", Label: "x", Help: "PDF only", MaxSizeMB: 5})
	mustContain(t, h, "PDF only", "Max 5 MB", `id="f-accept"`, `aria-describedby="f-accept"`)
}

func TestFileUploadDisabledDisablesTheInput(t *testing.T) {
	t.Parallel()
	h := FileUpload(FileUploadConfig{Name: "f", Label: "x", Disabled: true})
	mustContain(t, h, "disabled")
}

func TestFileUploadNoErrorRendersNoErrorNode(t *testing.T) {
	t.Parallel()
	h := FileUpload(FileUploadConfig{Name: "f", Label: "x", Help: "Hi"})
	mustNotContain(t, h, "fui-upload__error")
}

func TestFileUploadExtraAttrsOnRoot(t *testing.T) {
	t.Parallel()
	h := FileUpload(FileUploadConfig{Name: "f", Label: "x", ExtraAttrs: map[string]string{"data-test": "hook"}})
	root := string(h)[:strings.Index(string(h), ">")+1]
	mustContainS(t, root, `data-test="hook"`, "fui-upload-field")
}

func TestTextFieldWiresLabelHelpAndTypedAttributes(t *testing.T) {
	t.Parallel()
	h := string(TextField(TextFieldConfig{
		Name: "email", Label: "Email", Value: "a@example.com",
		Placeholder: "you@example.com", AutoComplete: "email",
		Required: true, MinLength: 3, MaxLength: 120, Help: "Work address",
	}))
	mustContainS(t, h, `for="email"`, `type="text"`, `name="email"`, `id="email"`, `value="a@example.com"`, `placeholder="you@example.com"`, `autocomplete="email"`, `minlength="3"`, `maxlength="120"`, `required`, `aria-describedby="email-hint"`)
}

func TestTextFieldDictateAddsMarker(t *testing.T) {
	t.Parallel()
	on := string(TextField(TextFieldConfig{Name: "note", Label: "Note", Dictate: true}))
	mustContainS(t, on, "data-cui-dictate")
	off := string(TextField(TextFieldConfig{Name: "note", Label: "Note"}))
	mustNotContainS(t, off, "data-cui-dictate")
	btn := string(Button(ButtonConfig{Label: "Dictate", Icon: "mic", IconOnly: true, Variant: ButtonGhost, ExtraAttrs: html.Attrs{"data-cui-dictate-trigger": "note"}}))
	mustContainS(t, btn, `data-cui-dictate-trigger="note"`)
}

func TestNumberFieldWiresBoundsAndError(t *testing.T) {
	t.Parallel()
	min, max, step := -10.5, 25.0, 0.5
	h := string(NumberField(NumberFieldConfig{Name: "temperature", Label: "Temperature", Value: "3.5", Min: &min, Max: &max, Step: &step, Error: "Outside supported range"}))
	mustContainS(t, h, `type="number"`, `min="-10.5"`, `max="25"`, `step="0.5"`, `aria-invalid="true"`, `aria-describedby="temperature-error"`)
	mustNotContainS(t, h, `inputmode=`)
}

func TestNumberFieldInputMode(t *testing.T) {
	t.Parallel()
	zero, max, dec, whole := 0.0, 100.0, 0.5, 1.0
	mustContainS(t, string(NumberField(NumberFieldConfig{Name: "pct", Label: "Discount", Min: &zero, Max: &max, Step: &dec})), `inputmode="decimal"`)
	mustContainS(t, string(NumberField(NumberFieldConfig{Name: "qty", Label: "Quantity", Min: &zero, Step: &whole})), `inputmode="numeric"`)
	mustContainS(t, string(NumberField(NumberFieldConfig{Name: "seats", Label: "Seats", ExtraAttrs: html.Attrs{"inputmode": "numeric"}})), `inputmode="numeric"`)
}

func TestDateFieldWiresDateBounds(t *testing.T) {
	t.Parallel()
	h := string(DateField(DateFieldConfig{Name: "starts_on", Label: "Starts on", Value: "2026-07-22", Min: "2026-01-01", Max: "2026-12-31", Disabled: true}))
	mustContainS(t, h, `type="date"`, `value="2026-07-22"`, `min="2026-01-01"`, `max="2026-12-31"`, `disabled`)
}

func TestDateTimeFieldWiresBoundsAndStep(t *testing.T) {
	t.Parallel()
	h := string(DateTimeField(DateTimeFieldConfig{Name: "paid_at", Label: "Paid at", Value: "2026-07-22T09:30", Min: "2026-01-01T00:00", Max: "2026-12-31T23:59", Step: 1}))
	mustContainS(t, h, `type="datetime-local"`, `value="2026-07-22T09:30"`, `min="2026-01-01T00:00"`, `max="2026-12-31T23:59"`, `step="1"`)
	mustNotContainS(t, string(DateTimeField(DateTimeFieldConfig{Name: "at", Label: "At"})), "step=")
	for _, step := range []float64{-1, math.Inf(1), math.NaN()} {
		mustNotContainS(t, string(DateTimeField(DateTimeFieldConfig{Name: "at", Label: "At", Step: step})), "step=")
	}
}

func TestDateTimeFieldFractionalStep(t *testing.T) {
	t.Parallel()
	mustContain(t, DateTimeField(DateTimeFieldConfig{Name: "at", Label: "At", Value: "2026-10-27T10:00:00.531", Step: 0.001}), `step="0.001"`)
}

func TestTypedFieldsRequireNameAndLabel(t *testing.T) {
	t.Parallel()
	for name, render := range map[string]func(){
		"text":   func() { TextField(TextFieldConfig{Label: "Label"}) },
		"number": func() { NumberField(NumberFieldConfig{Name: "n"}) },
		"date":   func() { DateField(DateFieldConfig{}) },
		"time":   func() { DateTimeField(DateTimeFieldConfig{Name: "at"}) },
	} {
		t.Run(name, func(t *testing.T) {
			mustPanic(t, func() { render() })
		})
	}
}

func inputOpenTag(t *testing.T, h string) string {
	t.Helper()
	start := strings.Index(h, "<input")
	fatalIf(t, start < 0, "no input element:\n%s", h)
	return h[start : start+strings.Index(h[start:], ">")+1]
}

func TestTypedFieldExtraAttrsOnInput(t *testing.T) {
	t.Parallel()
	hook := map[string]string{"data-test": "hook"}
	for _, c := range []struct {
		name string
		h    render.HTML
		owns []string
	}{
		{"text", TextField(TextFieldConfig{Name: "email", Label: "Email", ExtraAttrs: hook}), []string{`type="text"`}},
		{"number", NumberField(NumberFieldConfig{Name: "qty", Label: "Qty", ExtraAttrs: hook}), []string{`type="number"`, `name="qty"`}},
		{"date", DateField(DateFieldConfig{Name: "when", Label: "When", ExtraAttrs: hook}), []string{`type="date"`}},
	} {
		open := inputOpenTag(t, string(c.h))
		mustContainS(t, open, `data-test="hook"`)
		for _, w := range c.owns {
			mustContainS(t, open, w)
		}
	}
}

func TestTextAreaJSONCheck(t *testing.T) {
	t.Parallel()
	h := string(TextArea(TextAreaConfig{Name: "meta", Label: "Meta", JSON: true}))
	mustContainS(t, h, `data-hui-json="Enter valid JSON"`)
	mustNotContainS(t, string(TextArea(TextAreaConfig{Name: "notes", Label: "Notes"})), "data-hui-json")
}

func TestTypedFieldsLabelHidden(t *testing.T) {
	t.Parallel()
	for name, h := range map[string]render.HTML{
		"text":     TextField(TextFieldConfig{Name: "a", Label: "A", LabelHidden: true}),
		"number":   NumberField(NumberFieldConfig{Name: "a", Label: "A", LabelHidden: true}),
		"date":     DateField(DateFieldConfig{Name: "a", Label: "A", LabelHidden: true}),
		"datetime": DateTimeField(DateTimeFieldConfig{Name: "a", Label: "A", LabelHidden: true}),
	} {
		if s := string(h); !strings.Contains(s, "fui-field--label-hidden") || !strings.Contains(s, ">A</label>") {
			t.Errorf("%s: no hidden-label modifier, or the label is gone:\n%s", name, s)
		}
	}
	mustNotContainS(t, string(TextField(TextFieldConfig{Name: "a", Label: "A"})), "label-hidden")
}

func TestFormFieldCSSStylesDisabledInput(t *testing.T) {
	t.Parallel()
	css := formFieldCSS(style.DefaultTheme())
	mustContainS(t, css, ".fui-input:disabled", "cursor: not-allowed;", "var(--opacity-muted, 0.6)")
}

func TestTemporalInputsResetAppearanceAndBoundWidth(t *testing.T) {
	t.Parallel()
	fieldCSS := formFieldCSS(style.DefaultTheme())
	mustContainS(t, fieldCSS, "max-width: 100%;", "min-width: 0;", "-webkit-appearance: none;", "appearance: none;", "::-webkit-date-and-time-value")
	tpCSS := timePickerCSS(style.DefaultTheme())
	mustContainS(t, tpCSS, "grid-template-columns: minmax(0, 1fr);", "width: 100%;", "max-width: 100%;", "min-width: 0;", "box-sizing: border-box;", "-webkit-appearance: none;", "appearance: none;", "::-webkit-date-and-time-value")
}

func TestNumberFieldFractionalMinimum(t *testing.T) {
	t.Parallel()
	minimum, step := 0.25, 1.0
	cfg := NumberFieldConfig{Name: "qty", Label: "Quantity", Min: &minimum, Step: &step}
	mustContainS(t, string(NumberField(cfg)), `inputmode="decimal"`)
	cfg.ExtraAttrs = html.Attrs{"inputmode": "text"}
	mustContainS(t, string(NumberField(cfg)), `inputmode="text"`)
}

func TestFormRequiresAction(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() { Form(FormConfig{}) })
}

func TestFormRefusesAnUnsafeAction(t *testing.T) {
	t.Parallel()
	defer func() {
		if r := recover(); r == nil {
			t.Fatal("expected a panic for a javascript: action")
		}
	}()
	Form(FormConfig{Action: "javascript:alert(1)"})
}

func testControl(name string) func(headless.FieldControl) render.HTML {
	return func(c headless.FieldControl) render.HTML {
		return Control(ControlConfig{Field: c, Type: "text", Name: name})
	}
}

func TestFormRendersDefaultsAndSubmitButton(t *testing.T) {
	t.Parallel()
	h := string(Form(FormConfig{Action: "/x"}, FormField(FormFieldConfig{Label: "n", For: "n", Input: testControl("n")})))
	mustContainS(t, h, `<form`, `action="/x"`, `method="POST"`, `fui-form__body`, `fui-form__actions`, `>Save<`)
}

func TestFormMultipartSetsEnctype(t *testing.T) {
	t.Parallel()
	const enc = `enctype="multipart/form-data"`
	mustContainS(t, string(Form(FormConfig{Action: "/x", Multipart: true})), enc)
	mustNotContainS(t, string(Form(FormConfig{Action: "/x"})), "enctype")
}

func TestFormErrorsRenderTheSummary(t *testing.T) {
	t.Parallel()
	h := string(Form(FormConfig{Action: "/x", ID: "f", Errors: FieldErrors{"e": "Invalid email"}},
		FormFieldFor(FieldErrors{"e": "Invalid email"}, "e", FormFieldConfig{Label: "Email", For: "e", Input: testControl("e")}),
	))
	mustContainS(t, h, `data-hui-form-errors`, `id="f-errors"`, `tabindex="-1"`, `role="alert"`, "Invalid email", `aria-invalid="true"`)
}

func TestFormErrorsRequireAnID(t *testing.T) {
	t.Parallel()
	defer func() {
		r := recover()
		fatalIf(t, r == nil, "expected a panic for Errors without ID")
		mustContainS(t, string(r.(string)), "FormConfig.ID")
	}()
	Form(FormConfig{Action: "/x", Errors: FieldErrors{"e": "bad"}})
}

func TestTwoErroredFormsKeepDistinctSummaryIDs(t *testing.T) {
	t.Parallel()
	a := string(Form(FormConfig{Action: "/x", ID: "form-a", Errors: FieldErrors{"e": "a"}}))
	b := string(Form(FormConfig{Action: "/x", ID: "form-b", Errors: FieldErrors{"e": "b"}}))
	if !strings.Contains(a, `id="form-a-errors"`) || !strings.Contains(b, `id="form-b-errors"`) {
		t.Errorf("summary ids should be derived from each form's id:\n%s\n%s", a, b)
	}
	failIf(t, strings.Contains(a, "form-b-errors") || strings.Contains(b, "form-a-errors"), "each form should carry only its own summary id")
}

func TestFormSummaryGeneralRowRendersAsText(t *testing.T) {
	t.Parallel()
	h := string(Form(FormConfig{Action: "/x", ID: "f", Errors: FieldErrors{"e": "Invalid"}, Summary: "Those credentials do not match."}))
	mustContainS(t, h, "Those credentials do not match.")
	mustNotContainS(t, h, `href="#">Those credentials`)
}

func TestFormFieldForPullsErrorByName(t *testing.T) {
	t.Parallel()
	errs := FieldErrors{"n": "Required"}
	mustContain(t, FormFieldFor(errs, "n", FormFieldConfig{Label: "Name", For: "n", Input: testControl("n")}), `aria-invalid="true"`, "Required")
}

func TestFormFieldForNoErrorWhenNotInMap(t *testing.T) {
	t.Parallel()
	errs := FieldErrors{"other": "X"}
	mustNotContain(t, FormFieldFor(errs, "n", FormFieldConfig{Label: "Name", For: "n", Input: testControl("n")}), `aria-invalid="true"`)
}

func TestValidationSummaryRendersErrors(t *testing.T) {
	t.Parallel()
	h := string(ValidationSummary(ValidationSummaryConfig{ID: "sum", Errors: FieldErrors{"email": "Invalid email", "name": "Required"}}))
	mustContainS(t, h, "fui-validation-summary", `role="alert"`, "Please fix the following errors:", "email: Invalid email", "name: Required", `href="#email"`, `href="#name"`, "<ul", "<li")
}

func TestValidationSummaryLinksMeetTouchTargetFloor(t *testing.T) {
	t.Parallel()
	css := sheetCSS(&validationSummaryStyle)
	mustContainS(t, css, "display: inline-flex", "min-block-size: var(--ui-validation-summary-link-min-height, 24px)")
}

func TestValidationSummaryWithFieldLabels(t *testing.T) {
	t.Parallel()
	h := string(ValidationSummary(ValidationSummaryConfig{ID: "sum", Errors: FieldErrors{"email": "Invalid"}, FieldLabels: map[string]string{"email": "Email Address"}}))
	mustContainS(t, h, "Email Address: Invalid")
}

func TestValidationSummaryEmptyErrors(t *testing.T) {
	t.Parallel()
	h := string(ValidationSummary(ValidationSummaryConfig{ID: "sum", Errors: FieldErrors{}}))
	mustTrue(t, h == "", "empty errors should render nothing, got: %s", h)
}

func TestValidationSummaryURLEncodesFieldName(t *testing.T) {
	t.Parallel()
	h := string(ValidationSummary(ValidationSummaryConfig{ID: "sum", Errors: FieldErrors{"user[email]": "Invalid"}}))
	mustContainS(t, h, `href="#user[email]"`)
	mustNotContainS(t, h, "user%5Bemail%5D")
}

func TestValidationSummaryUsesFieldIDs(t *testing.T) {
	t.Parallel()
	h := string(ValidationSummary(ValidationSummaryConfig{ID: "sum", Errors: FieldErrors{"val-name": "Name is required"}, FieldIDs: map[string]string{"val-name": "f-name"}}))
	mustContainS(t, h, `href="#f-name"`)
}

func TestValidationSummaryFallsBackToKeyWithoutFieldIDs(t *testing.T) {
	t.Parallel()
	mustContain(t, ValidationSummary(ValidationSummaryConfig{ID: "sum", Errors: FieldErrors{"email": "Invalid"}}), `href="#email"`)
}

func TestValidationSummaryUnknownFieldRendersAsText(t *testing.T) {
	t.Parallel()
	h := string(ValidationSummary(ValidationSummaryConfig{ID: "sum", Errors: FieldErrors{"mystery": "No control has this name"}, FieldIDs: map[string]string{"email": "f-email"}}))
	mustContainS(t, h, "No control has this name")
	mustNotContainS(t, h, "<a")
}

func TestValidationSummarySafeWithSpecialChars(t *testing.T) {
	t.Parallel()
	h := string(ValidationSummary(ValidationSummaryConfig{ID: "sum", Errors: FieldErrors{"x": "<script>alert(1)</script> & \"quotes\""}}))
	mustNotContainS(t, h, "<script>")
	mustContainS(t, h, "&lt;script&gt;")
}

func TestFormPanicOnInvalidMethod(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() { Form(FormConfig{Action: "/x", Method: "DELETE"}) })
}

func TestFormCustomMethodAndSubmitLabel(t *testing.T) {
	t.Parallel()
	h := string(Form(FormConfig{Action: "/x", Method: "GET", SubmitLabel: "Go"}, FormField(FormFieldConfig{Label: "n", For: "n", Input: testControl("n")})))
	mustContainS(t, h, `method="GET"`, ">Go<", `data-cui-spa=""`)
}

func TestFormSPADefaultsAndOptOut(t *testing.T) {
	t.Parallel()
	nativeGet := string(Form(FormConfig{Action: "/x", Method: "GET", NativeSubmit: true}))
	mustNotContainS(t, nativeGet, `data-cui-spa`)
	plainPost := string(Form(FormConfig{Action: "/login", Method: "POST"}))
	mustNotContainS(t, plainPost, `data-cui-spa`)
	spaPost := string(Form(FormConfig{Action: "/save", Method: "POST", SPA: true}))
	mustContainS(t, spaPost, `data-cui-spa=""`)
	func() {
		defer func() {
			mustTrue(t, recover() != nil, "expected panic when both SPA and NativeSubmit are set")
		}()
		Form(FormConfig{Action: "/x", SPA: true, NativeSubmit: true})
	}()
}

func TestFormAutoStampsCSRFInput(t *testing.T) {
	t.Parallel()
	ctx, token := ctxWithCSRFToken(t)
	h := string(Form(FormConfig{Action: "/x", Ctx: ctx}, FormField(FormFieldConfig{Label: "n", For: "n", Input: testControl("n")})))
	want := `<input type="hidden" name="_csrf" value="m1.`
	mustContainS(t, h, want)
	mustNotContainS(t, h, token)
	body := strings.Index(h, `fui-form__body`)
	csrf := strings.Index(h, want)
	failIf(t, body == -1 || csrf < body, "CSRF input should be inside the body before the fields: %s", h)
}

func TestFormCSRFOmittedWithoutCtx(t *testing.T) {
	t.Parallel()
	mustNotContain(t, Form(FormConfig{Action: "/x"}, FormField(FormFieldConfig{Label: "n", For: "n", Input: testControl("n")})), "_csrf")
}

func TestFormCSRFOmittedOnGET(t *testing.T) {
	t.Parallel()
	ctx, _ := ctxWithCSRFToken(t)
	mustNotContain(t, Form(FormConfig{Action: "/x", Method: "GET", Ctx: ctx}, FormField(FormFieldConfig{Label: "n", For: "n", Input: testControl("n")})), "_csrf")
}

func TestFormCSRFOmittedWhenNoTokenOnCtx(t *testing.T) {
	t.Parallel()
	mustNotContain(t, Form(FormConfig{Action: "/x", Ctx: context.Background()}, FormField(FormFieldConfig{Label: "n", For: "n", Input: testControl("n")})), "_csrf")
}

func ctxWithCSRFToken(t *testing.T) (ctx context.Context, token string) {
	t.Helper()
	var got = struct {
		ctx context.Context
		tok string
	}{}
	mw := middleware.CSRF(middleware.CSRFConfig{})
	mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got.ctx = r.Context()
		got.tok = middleware.TokenFromContext(r.Context())
	})).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
	fatalIf(t, got.tok == "", "middleware did not produce a token")
	return got.ctx, got.tok
}

func TestFormHideSubmitOmitsButton(t *testing.T) {
	t.Parallel()
	mustNotContain(t, Form(FormConfig{Action: "/x", HideSubmit: true}, FormField(FormFieldConfig{Label: "n", For: "n", Input: testControl("n")})), "fui-form__actions", "<button")
}

func TestFormRequestNewsletterShape(t *testing.T) {
	t.Parallel()
	h := string(Form(FormConfig{
		Action: "/__site/headless/subscribe", Method: "POST", ID: "hl-subscribe",
		ExtraAttrs: html.MergeAttrs(html.Attrs{"novalidate": ""}, interactive.Post("/__site/headless/subscribe").OnSuccess(interactive.SetSignal("hl-subscribe")).Attrs()),
	}, FormField(FormFieldConfig{Label: "Email", For: "e", Input: testControl("e")})))
	mustContainS(t, h, `data-cui-rpc="/__site/headless/subscribe"`, `data-cui-rpc-method="POST"`, `data-cui-rpc-signal="hl-subscribe"`, `method="POST"`, `action="/__site/headless/subscribe"`, `novalidate`)
}

func TestFormRequestResourcePUTShape(t *testing.T) {
	t.Parallel()
	h := string(Form(FormConfig{
		Action: "/api/customers/42", Method: "POST",
		ExtraAttrs: interactive.Put("/api/customers/42").
			OnSuccess(interactive.Navigate("/app/customers/42")).Attrs(),
	}, FormField(FormFieldConfig{Label: "Name", For: "n", Input: testControl("n")})))
	mustContainS(t, h, `data-cui-rpc-method="PUT"`, `data-cui-rpc-navigate="/app/customers/42"`, `method="POST"`)
}

func TestFormRequestGeneratorShape(t *testing.T) {
	t.Parallel()
	h := string(Form(FormConfig{
		Action: "/api/products", Method: "POST",
		ExtraAttrs: html.MergeAttrs(
			html.Attrs{"data-entity-form": "products", "data-entity-mode": "create", "data-action-mount": "productFormMount"},
			interactive.Post("/api/products").
				OnSuccess(interactive.ResetForm()).Attrs()),
	}, FormField(FormFieldConfig{Label: "Name", For: "n", Input: testControl("n")})))
	mustContainS(t, h, `data-cui-rpc-reset`, `data-action-mount="productFormMount"`, `data-entity-form="products"`, `data-entity-mode="create"`)
}

func TestFormRequestRefusesUnknownKeys(t *testing.T) {
	t.Parallel()
	defer func() {
		r := recover()
		fatalIf(t, r == nil, "expected a panic for an unknown wiring key")
		msg := r.(string)
		fatalIf(t, !strings.Contains(msg, "data-cui-rpc-body") || !strings.Contains(msg, "Request"), "the panic should name the key and the seam, got: %v", r)
	}()
	Form(FormConfig{Action: "/x", ExtraAttrs: html.Attrs{"data-cui-rpc-body": `{"a":1}`}}, FormField(FormFieldConfig{Label: "n", For: "n", Input: testControl("n")}))
}

func TestFormRequestAdmitsCloseOpenRefreshTrigger(t *testing.T) {
	t.Parallel()
	h := string(Form(FormConfig{
		Action: "/x",
		ExtraAttrs: html.MergeAttrs(
			interactive.Post("/x").
				OnSuccess(interactive.CloseWidget(), interactive.ResetForm(), interactive.OpenWidget("results")).Attrs(),
			html.Attrs{"data-cui-rpc-refresh": "panel", "data-cui-rpc-trigger": "input", "data-cui-rpc-debounce-ms": "150"}),
	}, FormField(FormFieldConfig{Label: "n", For: "n", Input: testControl("n")})))
	mustContainS(t, h, "data-cui-rpc-close", "data-cui-rpc-reset", `data-cui-rpc-open="results"`, `data-cui-rpc-refresh="panel"`, `data-cui-rpc-trigger="input"`, `data-cui-rpc-debounce-ms="150"`)
}

func TestFormRendersASummaryForAGeneralOnlyFailure(t *testing.T) {
	t.Parallel()
	h := string(Form(FormConfig{Action: "/save", ID: "settings", Summary: "That name is taken by another workspace."}))
	for _, want := range []string{
		`id="settings-errors"`, "That name is taken by another workspace.",
		"data-hui-form-errors", // so focus moves to it, as with field errors
	} {
		mustContainS(t, h, want)
	}
}

func TestFormWithNoErrorsAndNoSummaryRendersNoSummary(t *testing.T) {
	t.Parallel()
	mustNotContain(t, Form(FormConfig{Action: "/save", ID: "settings"}), "settings-errors", "data-hui-form-errors")
}

func TestControlsShareControlPaddingKnob(t *testing.T) {
	t.Parallel()
	for _, css := range map[string]string{
		"button":         buttonCSS(style.Theme{}),
		"form-field":     formFieldCSS(style.Theme{}),
		"input-group":    inputGroupCSS(style.Theme{}),
		"password-input": passwordInputCSS(style.Theme{}),
		"search-input":   searchInputCSS(style.Theme{}),
		"select":         selectCSS(style.Theme{}),
		"textarea":       textAreaCSS(style.Theme{}),
		"color-field":    colorFieldCSS(style.Theme{}),
	} {
		mustContainS(t, css, "padding: var(--ui-control-padding-y, 10px)")
	}
}

func TestTextareaFloorsAtDensityHeight(t *testing.T) {
	t.Parallel()
	for _, css := range map[string]string{"select": selectCSS(style.Theme{}), "textarea": textAreaCSS(style.Theme{})} {
		mustContainS(t, css, "min-block-size: var(--fui-density-control-h);")
	}
}

func TestFormSubmitVariant(t *testing.T) {
	t.Parallel()
	if got := string(Form(FormConfig{Action: "/x", SubmitVariant: ButtonSecondary})); !strings.Contains(got, "fui-button--secondary") || strings.Contains(got, "fui-button--primary") {
		t.Errorf("a secondary submit is not one:\n%s", got)
	}
	mustContainS(t, string(Form(FormConfig{Action: "/x"})), "fui-button--primary")
}

func TestFormLeaveGuard(t *testing.T) {
	t.Parallel()
	guarded := string(Form(FormConfig{Action: "/x", LeaveGuard: "You have unsaved changes.",
		LeaveGuardTitle: "Discard changes?", LeaveGuardAccept: "Discard", LeaveGuardCancel: "Keep writing", LeaveGuardAnyQuery: true}))
	mustContainS(t, guarded, `data-hui-leave-guard=""`, `data-hui-leave-guard-message="You have unsaved changes."`, `data-hui-leave-guard-title="Discard changes?"`, `data-hui-leave-guard-accept="Discard"`, `data-hui-leave-guard-cancel="Keep writing"`, `data-hui-carry=""`)
	plain := string(Form(FormConfig{Action: "/x", LeaveGuardTitle: "Discard changes?", LeaveGuardAccept: "Discard", LeaveGuardAnyQuery: true}))
	mustNotContainS(t, plain, "data-hui-leave-guard", "data-hui-carry")
	bare := string(Form(FormConfig{Action: "/x", LeaveGuard: "You have unsaved changes."}))
	failIf(t, strings.Contains(bare, "data-hui-leave-guard-title") || strings.Contains(bare, "data-hui-leave-guard-accept") || strings.Contains(bare, "data-hui-carry"), "an empty title or accept must be left to the dialog's own, and the query counts unless told otherwise:\n%s", bare)
}

func TestFormCarriesRPCSuccessToast(t *testing.T) {
	t.Parallel()
	h := string(Form(FormConfig{
		Action: "/api/things",
		ExtraAttrs: interactive.Post("/api/things").
			OnSuccessToast("Saved.").
			OnSuccess(interactive.Navigate("/things")).
			Attrs(),
	}, FormField(FormFieldConfig{Label: "n", For: "n", Input: testControl("n")})))
	mustContainS(t, h, `data-cui-rpc="/api/things"`, `data-cui-rpc-success-toast="Saved."`, `data-cui-rpc-navigate="/things"`)
}

func TestFormNativeSubmitRejectsSPAAttribute(t *testing.T) {
	t.Parallel()
	for _, attr := range []string{"data-cui-spa", "Data-CuI-SpA"} {
		assertPanics(t, attr, func() {
			Form(FormConfig{Action: "/x", Method: "GET", NativeSubmit: true, ExtraAttrs: html.Attrs{attr: ""}})
		})
	}
}

func TestFormFrameRendersMainAndSide(t *testing.T) {
	t.Parallel()
	h := string(FormFrame(FormFrameConfig{Main: []render.HTML{render.Text("main body")}, Side: []render.HTML{render.Text("side body")}}))
	mustContainS(t, h, `data-cui-comp="ui-form-frame"`, `class="fui-form-frame"`, `fui-form-frame__columns`, `fui-form-frame__main`, `fui-form-frame__side`, "main body", "side body")
	mustNotContainS(t, h, "role=", "aria-label", "<form", "<aside", "<section")
}

func TestFormFrameEmptySideDropsTheColumn(t *testing.T) {
	t.Parallel()
	h := string(FormFrame(FormFrameConfig{Main: []render.HTML{render.Text("solo")}}))
	mustContainS(t, h, `fui-form-frame__main`)
	mustNotContainS(t, h, "fui-form-frame__side", "fui-form-frame--with-side")
}

func TestFormFrameEmptyMainDropsTheColumn(t *testing.T) {
	t.Parallel()
	h := string(FormFrame(FormFrameConfig{Side: []render.HTML{render.Text("solo")}}))
	mustContainS(t, h, `fui-form-frame__side`)
	mustNotContainS(t, h, "fui-form-frame__main")
}

func TestFormFrameSwitchesOnItsOwnWidth(t *testing.T) {
	t.Parallel()
	css := formFrameStyle.Entry().CSSFor(theme.Default())
	mustContainS(t, css, "@container (min-width:")
	mustNotContainS(t, css, "@media")
	mustContainS(t, css, "var(--ui-form-frame-side")
}

func TestFormFrameSideWidthIsANamedModifier(t *testing.T) {
	t.Parallel()
	narrow := string(FormFrame(FormFrameConfig{Side: []render.HTML{render.Text("s")}, SideWidth: FormFrameSideNarrow}))
	mustContainS(t, narrow, `fui-form-frame--side-narrow`)
	wide := string(FormFrame(FormFrameConfig{Side: []render.HTML{render.Text("s")}, SideWidth: FormFrameSideWide}))
	mustContainS(t, wide, `fui-form-frame--side-wide`)
	def := string(FormFrame(FormFrameConfig{Side: []render.HTML{render.Text("s")}, SideWidth: FormFrameSideDefault}))
	mustNotContainS(t, def, "fui-form-frame--side-")
	css := formFrameStyle.Entry().CSSFor(theme.Default())
	mustContainS(t, css, "--ui-form-frame-side: var(--ui-form-frame-side-narrow, 12rem)", "--ui-form-frame-side: var(--ui-form-frame-side-wide, 22rem)")
	defer func() { recover() }()
	FormFrame(FormFrameConfig{Side: []render.HTML{render.Text("s")}, SideWidth: "18rem"})
	t.Error("an unknown SideWidth must panic at render")
}

func TestFormFrameSeams(t *testing.T) {
	t.Parallel()
	h := string(FormFrame(FormFrameConfig{
		Main: []render.HTML{render.Text("m")},
		Side: []render.HTML{render.Text("s")},
		ID:   "ff", Class: "extra", SideWidth: FormFrameSideNarrow,
		ExtraAttrs: map[string]string{"data-test": "hook", "style": "display:none"},
	}))
	mustContainS(t, h, `id="ff"`, `fui-form-frame extra`, `data-test="hook"`, `fui-form-frame--side-narrow`)
	mustNotContainS(t, h, "display:none")
	for _, cfg := range []FormFrameConfig{
		{Main: []render.HTML{render.Text("m")}, Side: []render.HTML{render.Text("s")}},
		{Side: []render.HTML{render.Text("s")}, SideWidth: FormFrameSideNarrow},
		{Side: []render.HTML{render.Text("s")}, SideWidth: FormFrameSideWide},
	} {
		mustNotContainS(t, string(FormFrame(cfg)), "style=")
	}
}

func TestFormFrameSidePanelSticksBesideFields(t *testing.T) {
	t.Parallel()
	h := string(FormFrame(FormFrameConfig{Main: []render.HTML{render.Text("m")}, Side: []render.HTML{render.Text("s")}, SidePanel: true}))
	mustContainS(t, h, `fui-form-frame--side-panel`)
	mustNotContainS(t, string(FormFrame(FormFrameConfig{Side: []render.HTML{render.Text("s")}})), "side-panel")
	css := formFrameStyle.Entry().CSSFor(theme.Default())
	at := strings.Index(css, "@container")
	fatalIf(t, at < 0, "no container query:\n%s", css)
	before, inside := css[:at], css[at:]
	if !strings.Contains(before, `.fui-form-frame--side-panel .fui-form-frame__side {`) ||
		!strings.Contains(before, "var(--color-surface)") || !strings.Contains(before, "var(--color-border)") {
		t.Errorf("the panel rule does not draw a tokened surface:\n%s", css)
	}
	failIf(t, !strings.Contains(inside, "position: sticky") || strings.Contains(before, "position: sticky"), "the panel sticks outside the side-by-side posture:\n%s", css)
	if !strings.Contains(inside, "max-inline-size: var(--ui-form-frame-main-max, 45rem)") ||
		strings.Contains(before, "max-inline-size: var(--ui-form-frame-main-max, 45rem)") {
		t.Errorf("the main column measure cap must live inside @container so stacked Main and Side match widths between 45rem and 48rem:\n%s", css)
	}
}

func TestFormRepeaterControlsWearKitButtonClasses(t *testing.T) {
	t.Parallel()
	h := string(FormRepeater(FormRepeaterConfig{Name: "links", Items: [][]render.HTML{{render.Text("a")}, {render.Text("b")}}}))
	assertControlsWearKitButtonClasses(t, h, []kitButtonCase{
		{`data-hui-repeater-action="remove"`, []string{"fui-button", "fui-button--danger", "fui-form-repeater__remove"}},
		{`data-hui-repeater-action="add"`, []string{"fui-button", "fui-button--secondary", "fui-form-repeater__add"}},
	})
}

func TestFormRepeaterSheetCarriesNoButtonRules(t *testing.T) {
	t.Parallel()
	css := formRepeaterCSS(style.DefaultTheme())
	rule := regexp.MustCompile(`(?s)([^{}]+)\{([^{}]*)\}`)
	drawing := regexp.MustCompile(`(?m)^\s*(border|background|color|padding|font|cursor|min-block-size|min-height|outline|opacity|display)\b`)
	for _, m := range rule.FindAllStringSubmatch(css, -1) {
		sel, body := m[1], m[2]
		if !strings.Contains(sel, "fui-form-repeater__remove") && !strings.Contains(sel, "fui-form-repeater__add") {
			continue
		}
		mustEq(t, drawing.FindString(body), "")
	}
	mustNotContainS(t, css, "--ui-form-repeater-action-min-height")
	items := regexp.MustCompile(`(?s)\.fui-form-repeater__items\s*\{([^}]*)\}`).FindStringSubmatch(css)
	fatalIf(t, items == nil, "no .fui-form-repeater__items rule")
	mustContainS(t, items[1], "list-style: none", "margin: 0", "padding: 0")
}

func TestFormRepeaterRequiresName(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() { FormRepeater(FormRepeaterConfig{}) })
}

func TestFormRepeaterRendersEmpty(t *testing.T) {
	t.Parallel()
	mustContain(t, FormRepeater(FormRepeaterConfig{Name: "items"}), `data-cui-comp="ui-form-repeater"`, "fui-form-repeater", ">Add item<", `name="items_add"`, `value="1"`)
}

func TestFormRepeaterRendersItems(t *testing.T) {
	t.Parallel()
	in := html.Input(html.InputConfig{Type: "text", Name: "items[0].name", ID: "i0"})
	h := string(FormRepeater(FormRepeaterConfig{Name: "items", Items: [][]render.HTML{{in}}}))
	mustContainS(t, h, "fui-form-repeater__item", `data-hui-repeater-index="0"`, `aria-label="Remove item 1"`, `name="items_remove"`, `value="0"`, ">Add item<")
}

func TestFormRepeaterMinItemsDisablesRemove(t *testing.T) {
	t.Parallel()
	in := html.Input(html.InputConfig{Type: "text", Name: "n", ID: "n"})
	mustContain(t, FormRepeater(FormRepeaterConfig{Name: "items", Items: [][]render.HTML{{in}}, MinItems: 1}), `disabled`)
}

func TestFormRepeaterPanicOnMinExceedsMax(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() {
		FormRepeater(FormRepeaterConfig{Name: "items", Items: [][]render.HTML{{render.Text("x")}}, MinItems: 5, MaxItems: 3})
	})
}

func TestFormRepeaterMaxItemsDisablesAdd(t *testing.T) {
	t.Parallel()
	in := html.Input(html.InputConfig{Type: "text", Name: "n", ID: "n"})
	mustContain(t, FormRepeater(FormRepeaterConfig{Name: "items", Items: [][]render.HTML{{in}}, MaxItems: 1}), `disabled`)
}

func TestFormRepeaterCustomLabels(t *testing.T) {
	t.Parallel()
	mustContain(t, FormRepeater(FormRepeaterConfig{Name: "links", AddLabel: "Add link", RemoveLabel: "Delete", Items: [][]render.HTML{{render.Text("x")}}}), ">Add link<", ">Delete<")
}

func TestFormRepeaterMultipleItems(t *testing.T) {
	t.Parallel()
	in1 := html.Input(html.InputConfig{Type: "text", Name: "n1", ID: "n1"})
	in2 := html.Input(html.InputConfig{Type: "text", Name: "n2", ID: "n2"})
	h := string(FormRepeater(FormRepeaterConfig{Name: "items", Items: [][]render.HTML{{in1}, {in2}}}))
	mustContainS(t, h, `data-hui-repeater-index="0"`, `data-hui-repeater-index="1"`)
	mustNotContainS(t, h, `disabled`)
}

func TestFormRepeaterCustomClass(t *testing.T) {
	t.Parallel()
	mustContain(t, FormRepeater(FormRepeaterConfig{Name: "items", Class: "extra"}), "fui-form-repeater extra")
}

func TestFormRepeaterHasAriaLive(t *testing.T) {
	t.Parallel()
	mustContain(t, FormRepeater(FormRepeaterConfig{Name: "items"}), `data-hui-repeater-status="" role="status"`)
}

func TestFormRepeaterExtraAttrsOnRoot(t *testing.T) {
	t.Parallel()
	h := FormRepeater(FormRepeaterConfig{Name: "items", ExtraAttrs: map[string]string{"data-test": "hook"}})
	wantRootHook(t, string(h), "form repeater root")
}

func TestFormRepeaterIconsAndCustomPlacement(t *testing.T) {
	t.Parallel()
	in := html.Input(html.InputConfig{Type: "text", Name: "urls[0]", ID: "u0"})
	withIcons := string(FormRepeater(FormRepeaterConfig{Name: "urls", AddLabel: "Add URL", AddIcon: "plus", RemoveIcon: "trash-2", RemoveIconOnly: true, Items: [][]render.HTML{{in}}}))
	mustContainS(t, withIcons, `aria-label="Add URL"`, `>Add URL<`, `fui-button--icon-only`, `aria-label="Remove item 1"`, `<svg`)
	custom := string(FormRepeater(FormRepeaterConfig{
		Name: "urls", HideAdd: true, HideRemove: true,
		Header: RepeaterAddButton(RepeaterAddButtonConfig{Name: "urls", Label: "Add endpoint", Icon: "plus"}),
		Items:  [][]render.HTML{{in, RepeaterRemoveButton(RepeaterRemoveButtonConfig{Name: "urls", Index: 0, Label: "Delete endpoint", Icon: "trash-2", IconOnly: true})}},
	}))
	mustContainS(t, custom, `data-hui-repeater-action="add"`, `name="urls_add"`, `data-hui-repeater-action="remove"`, `name="urls_remove"`, `value="0"`, `aria-label="Delete endpoint"`)
	mustNotContainS(t, custom, "fui-form-repeater__item-actions")
}

func TestInlineEdit(t *testing.T) {
	t.Parallel()
	h := string(InlineEdit(InlineEditConfig{
		Display: render.Text("Open"), Label: "Edit Status of INV-1", Control: render.HTML(`<select name="status"></select>`), Action: "/api/invoices/inv-1",
		Return: "/invoices?sort=number",
	}))
	mustContainS(t, h, `<details`, `data-hui-disclosure-dismiss`, ">Open<", ">Edit Status of INV-1<", `data-cui-rpc="/api/invoices/inv-1"`, `data-cui-rpc-method="PUT"`, `data-cui-rpc-navigate="/invoices?sort=number"`, `<select name="status">`, ">Save<")
	defer func() {
		fatalIf(t, recover() == nil, "a cross-origin Return did not panic")
	}()
	InlineEdit(InlineEditConfig{Display: "x", Label: "l", Control: "c", Action: "/a", Return: "//evil.example"})
}

func TestInputGroupRequiresInput(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() { InputGroup(InputGroupConfig{}) })
}

func TestInputGroupRendersInputOnly(t *testing.T) {
	t.Parallel()
	in := html.Input(html.InputConfig{Type: "text", Name: "price", ID: "price"})
	h := string(InputGroup(InputGroupConfig{Input: in}))
	mustContainS(t, h, `name="price"`)
	mustNotClass(t, h, "fui-input-group__prepend", "fui-input-group__append")
}

func TestInputGroupWithPrepend(t *testing.T) {
	t.Parallel()
	in := html.Input(html.InputConfig{Type: "text", Name: "price", ID: "price"})
	h := string(InputGroup(InputGroupConfig{Prepend: render.Text("$"), Input: in}))
	mustClass(t, h, "fui-input-group__prepend")
	mustContainS(t, h, ">$<")
}

func TestInputGroupWithAppend(t *testing.T) {
	t.Parallel()
	in := html.Input(html.InputConfig{Type: "text", Name: "weight", ID: "weight"})
	h := string(InputGroup(InputGroupConfig{Input: in, Append: render.Text("kg")}))
	mustClass(t, h, "fui-input-group__append")
	mustContainS(t, h, ">kg<")
}

func TestInputGroupWithPrependAndAppend(t *testing.T) {
	t.Parallel()
	in := html.Input(html.InputConfig{Type: "text", Name: "url", ID: "url"})
	h := string(InputGroup(InputGroupConfig{Prepend: render.Text("https://"), Input: in, Append: render.Text(".com")}))
	mustClass(t, h, "fui-input-group__prepend", "fui-input-group__append")
	mustContainS(t, h, ">https://<", ">.com<")
}

func TestInputGroupPrependHasAriaHidden(t *testing.T) {
	t.Parallel()
	in := html.Input(html.InputConfig{Type: "text", Name: "price", ID: "price"})
	mustContain(t, InputGroup(InputGroupConfig{Prepend: render.Text("$"), Input: in}), `aria-hidden="true"`)
}

func TestInputGroupAppendHasAriaHidden(t *testing.T) {
	t.Parallel()
	in := html.Input(html.InputConfig{Type: "text", Name: "weight", ID: "weight"})
	mustContain(t, InputGroup(InputGroupConfig{Input: in, Append: render.Text("kg")}), `aria-hidden="true"`)
}

func TestInputGroupCustomClass(t *testing.T) {
	t.Parallel()
	in := html.Input(html.InputConfig{Type: "text", Name: "x", ID: "x"})
	mustContain(t, InputGroup(InputGroupConfig{Input: in, Class: "my-extra"}), "my-extra")
}

func TestInputGroupComposesPrependInputAppend(t *testing.T) {
	t.Parallel()
	in := html.Input(html.InputConfig{Type: "text", Name: "price", ID: "price"})
	h := string(InputGroup(InputGroupConfig{Prepend: render.Text("$"), Input: in, Append: render.Text("USD")}))

	mustContainS(t, h, `data-cui-comp="ui-input-group"`)

	prependIdx := classTokenIndex(h, "fui-input-group__prepend")
	inputIdx := strings.Index(h, `name="price"`)
	appendIdx := classTokenIndex(h, "fui-input-group__append")
	fatalIf(t, prependIdx < 0 || inputIdx < 0 || appendIdx < 0, "expected prepend, input, and append in output:\n%s", h)
	failIf(t, !(prependIdx < inputIdx && inputIdx < appendIdx), "expected source order prepend → input → append (got %d / %d / %d):\n%s", prependIdx, inputIdx, appendIdx, h)
	mustClass(t, h, "fui-input-group")
}

func TestInputGroupExtraAttrsOnRoot(t *testing.T) {
	t.Parallel()
	h := InputGroup(InputGroupConfig{Input: html.Input(html.InputConfig{Type: "text", Name: "price"}), ExtraAttrs: map[string]string{"data-test": "hook"}})
	root := string(h)[:strings.Index(string(h), ">")+1]
	mustContainS(t, root, `data-test="hook"`)
}

func TestInputGroupCSSDisabled(t *testing.T) {
	t.Parallel()
	css := inputGroupCSS(style.Theme{})
	mustContainS(t, css, `.fui-input-group:has(> :is(input, select):disabled)`, `background: var(--color-surface-soft, #F4F4F5);`, `.fui-input-group > :is(input, select):disabled`, `color: var(--color-text-muted, #52525B);`)
}

func TestNumberInputRequiresName(t *testing.T) {
	mustPanic(t, func() { NumberInput(NumberInputConfig{Label: "x"}) })
}

func TestNumberInputRequiresLabel(t *testing.T) {
	mustPanic(t, func() { NumberInput(NumberInputConfig{Name: "x"}) })
}

func TestNumberInputEmitsTypeNumber(t *testing.T) {
	mustContain(t, NumberInput(NumberInputConfig{Name: "qty", Label: "Quantity", Value: 3}), `type="number"`, `value="3"`)
}

func TestNumberInputEmitsStepperButtons(t *testing.T) {
	h := string(NumberInput(NumberInputConfig{Name: "qty", Label: "Quantity", Step: 5}))
	mustContainS(t, h, `data-hui-number-input-decrement=""`, `data-hui-number-input-increment=""`, `data-hui-number-input-for="qty"`, `step="5"`)
}

func TestNumberInputEmitsMinMaxWhenSet(t *testing.T) {
	mustContain(t, NumberInput(NumberInputConfig{Name: "qty", Label: "Quantity", Min: 1, Max: 99, Value: 5}), `min="1"`, `max="99"`)
}

func TestNumberInputErrorState(t *testing.T) {
	mustContain(t, NumberInput(NumberInputConfig{Name: "qty", Label: "Quantity", Error: "Out of range"}), "is-error", `aria-invalid="true"`, "Out of range")
}

func TestNumberInputAccessibleLabelOnButtons(t *testing.T) {
	mustContain(t, NumberInput(NumberInputConfig{Name: "qty", Label: "Quantity"}), `aria-label="Decrement Quantity"`, `aria-label="Increment Quantity"`)
}

func extraAttrsOpeningTag(t *testing.T, h string, tag string) string {
	t.Helper()
	i := strings.Index(h, "<"+tag)
	fatalIf(t, i < 0, "no <%s> element in output:\n%s", tag, h)
	end := strings.Index(h[i:], ">")
	fatalIf(t, end < 0, "unterminated <%s> element:\n%s", tag, h)
	return h[i : i+end+1]
}

func rootOpeningTag(t *testing.T, h string) string {
	t.Helper()
	end := strings.Index(h, ">")
	fatalIf(t, end < 0, "unterminated root element:\n%s", h)
	return h[:end+1]
}

func wantRootHook(t *testing.T, h string, label string) {
	t.Helper()
	root := rootOpeningTag(t, h)
	mustContainS(t, root, `data-test="hook"`)
}

func TestNumberInputExtraAttrsCannotOverrideOwned(t *testing.T) {
	h := string(NumberInput(NumberInputConfig{
		Name: "qty", Label: "Quantity", Min: 1, Max: 9, Step: 2, Value: 4, Class: "mine",
		ExtraAttrs: map[string]string{"data-test": "hook", "step": "evil", "Class": "evil", "data-cui-comp": "spoof"},
	}))
	root := h[:strings.Index(h, ">")+1]
	mustNotContainS(t, h, "evil", "spoof")
	mustContainS(t, h, `data-test="hook"`, `type="number"`, `name="qty"`, `step="2"`, `value="4"`, `min="1"`, `max="9"`, `class="fui-number-input__input`)
	mustContainS(t, root, `class="fui-number-input mine"`)
}

func TestNumberInputIDIsOnTheInputOnly(t *testing.T) {
	h := string(NumberInput(NumberInputConfig{ID: "size", Name: "size", Label: "Size (px)", Value: 300}))
	mustCount(t, h, `id="size"`, 1)
	input := h[strings.Index(h, "<input "):]
	input = input[:strings.Index(input, ">")+1]
	mustContainS(t, input, `id="size"`)
}

func TestNumberInputCSSInvalidAndDisabled(t *testing.T) {
	css := numberInputCSS(style.Theme{})
	mustContainS(t, css, `.fui-number-input__row:has(> .fui-number-input__input:is(:user-invalid, [aria-invalid="true"]))`, `.fui-number-input__row:has(> .fui-number-input__input:disabled)`, `background: var(--color-surface-soft, #F4F4F5);`, `.fui-number-input__input:disabled`, `color: var(--color-text-muted, #52525B);`)
}

func TestOneTimeCodeIsAFillableCodeField(t *testing.T) {
	t.Parallel()
	out := string(FormField(FormFieldConfig{Label: "Authentication code", For: "otp", Required: true,
		Input: func(c headless.FieldControl) render.HTML { return OneTimeCode(OneTimeCodeConfig{Field: c}) }}))
	mustContainS(t, out, `type="text"`, `name="code"`, `autocomplete="one-time-code"`, `inputmode="numeric"`, `pattern="[0-9]{6}"`, `minlength="6"`, `maxlength="6"`, `spellcheck="false"`, `autocapitalize="off"`, `enterkeyhint="done"`, `id="otp"`, `for="otp"`, `required`)
	if eight := string(OneTimeCode(OneTimeCodeConfig{Field: headless.FieldControl{ID: "x"}, Digits: 8})); !strings.Contains(eight, `pattern="[0-9]{8}"`) || !strings.Contains(eight, `maxlength="8"`) {
		t.Errorf("Digits does not set the pattern and length:\n%s", eight)
	}
}

func TestOneTimeCodePlaceholderAndDisabled(t *testing.T) {
	t.Parallel()
	mustContain(t, OneTimeCode(OneTimeCodeConfig{Field: headless.FieldControl{ID: "otp-d"}, Placeholder: "000000", Disabled: true}), `placeholder="000000"`, "disabled")
}

func TestOneTimeCodeSegmentedCellsAndGrouping(t *testing.T) {
	t.Parallel()
	out := string(OneTimeCode(OneTimeCodeConfig{Field: headless.FieldControl{ID: "otp-seg", Required: true}, Digits: 6, GroupSize: 3, Value: "042819"}))
	mustContainS(t, out, `data-cui-comp="ui-onetimecode"`, `data-hui-otp=""`, `class="fui-otp"`, `class="fui-otp__cells"`, `class="fui-otp__cell"`, `class="fui-otp__sep"`, `class="fui-otp__input"`, `value="042819"`)
	mustCount(t, out, `data-hui-otp-cell=`, 6)
	mustCount(t, out, `class="fui-otp__sep"`, 1)
}

func TestPasswordInputSignInHints(t *testing.T) {
	t.Parallel()
	out := string(PasswordInput(PasswordInputConfig{Name: "password", ID: "pw", Autocomplete: "new-password", MinLength: 8, EnterKeyHint: "go"}))
	input := out[strings.Index(out, "<input"):]
	input = input[:strings.Index(input, ">")]
	mustContainS(t, input, `spellcheck="false"`, `autocapitalize="off"`, `minlength="8"`, `enterkeyhint="go"`, `autocomplete="new-password"`)
}

func TestControlSignInHints(t *testing.T) {
	t.Parallel()
	out := string(Control(ControlConfig{Field: headless.FieldControl{ID: "e"}, Type: "email", Name: "email", AutoComplete: "username", EnterKeyHint: "next", InputMode: "email", NoSpellCheck: true}))
	mustContainS(t, out, `autocomplete="username"`, `enterkeyhint="next"`, `inputmode="email"`, `spellcheck="false"`, `autocapitalize="off"`)
}

func TestControlAutoCapitalize(t *testing.T) {
	t.Parallel()
	out := string(Control(ControlConfig{Field: headless.FieldControl{ID: "n"}, Name: "name", AutoCapitalize: AutoCapitalizeWords, NoSpellCheck: true}))
	if !strings.Contains(out, `autocapitalize="words"`) || strings.Contains(out, `autocapitalize="off"`) {
		t.Errorf("the control should carry autocapitalize=words only: %s", out)
	}
	mustNotContainS(t, string(Control(ControlConfig{Field: headless.FieldControl{ID: "n"}, Name: "name"})), "autocapitalize")
	defer func() {
		mustTrue(t, recover() != nil, "an AutoCapitalize outside off, sentences, words and characters was not refused")
	}()
	Control(ControlConfig{Field: headless.FieldControl{ID: "n"}, Name: "name", AutoCapitalize: "shout"})
}

func TestOneTimeCodeRequiresFieldAndWaitsForBinding(t *testing.T) {
	t.Parallel()
	assertPanics(t, "missing Field.ID", func() { OneTimeCode(OneTimeCodeConfig{}) })
	css := flatCSS(sheetCSS(&oneTimeCodeStyle))
	failIf(t, strings.Contains(css, "scripting: enabled") || !strings.Contains(css, "[data-hui-otp-ready] .fui-otp__input"), "the submitted input must remain usable until the cells have been bound")
	mustContainS(t, css, ".fui-otp__cells { direction: ltr;", ".fui-otp__input { direction: ltr;")
}

func TestOptimisticRequiresFields(t *testing.T) {
	cases := []OptimisticActionConfig{
		{IdleLabel: "x", SuccessLabel: "y"}, // no endpoint
		{Endpoint: "/x", SuccessLabel: "y"}, // no idle
		{Endpoint: "/x", IdleLabel: "y"},    // no success
	}
	for i, c := range cases {
		func() {
			defer func() {
				if r := recover(); r == nil {
					t.Errorf("case %d: expected panic for incomplete cfg", i)
				}
			}()
			OptimisticAction(c)
		}()
	}
}

func TestOptimisticInitialMarkup(t *testing.T) {
	got := string(OptimisticAction(OptimisticActionConfig{Endpoint: "/follow", IdleLabel: "Follow", SuccessLabel: "Following"}))
	mustContainS(t, got, `data-cui-comp="ui-optimistic-action"`, `data-state="idle"`, `data-hui-action-endpoint="/follow"`, `data-hui-action=""`)
}

func TestSuccessHiddenByDefault(t *testing.T) {
	got := string(OptimisticAction(OptimisticActionConfig{Endpoint: "/x", IdleLabel: "Follow", SuccessLabel: "Following"}))
	mustContainS(t, got, "Follow</span>", "Following</span>", `data-hui-action-done=""`, `hidden=""`)
}

func TestOptimisticCustomMethod(t *testing.T) {
	mustContain(t, OptimisticAction(OptimisticActionConfig{Endpoint: "/x", Method: "DELETE", IdleLabel: "Remove", SuccessLabel: "Removed"}), `data-hui-action-method="DELETE"`)
}

func TestOptimisticVariantClass(t *testing.T) {
	mustContain(t, OptimisticAction(OptimisticActionConfig{Endpoint: "/x", IdleLabel: "x", SuccessLabel: "y", Variant: ButtonSecondary}), "fui-button--secondary")
}

func TestOptimisticExplicitPrimary(t *testing.T) {
	mustContain(t, OptimisticAction(OptimisticActionConfig{Endpoint: "/x", IdleLabel: "x", SuccessLabel: "y", Variant: ButtonPrimary}), "fui-button--primary")
}

func TestOptimisticActionExtraAttrsOnRoot(t *testing.T) {
	h := OptimisticAction(OptimisticActionConfig{Endpoint: "/x", IdleLabel: "Follow", SuccessLabel: "Following", ExtraAttrs: map[string]string{"data-test": "hook"}})
	root := string(h)[:strings.Index(string(h), ">")+1]
	mustContainS(t, root, `data-test="hook"`)
}

func TestOptimisticActionDisabledStatusVisuallyHiddenAndIcons(t *testing.T) {
	got := string(OptimisticAction(OptimisticActionConfig{
		Endpoint: "/approve", IdleLabel: "Approve", SuccessLabel: "Approved",
		IdleIcon:    Icon("check", IconConfig{Size: "16"}),
		SuccessIcon: Icon("check-circle", IconConfig{Size: "16"}),
		Disabled:    true,
	}))
	mustContainS(t, got, `disabled=""`, `class="fui-optimistic-action__label"`, `class="fui-optimistic-action__icon"`, `class="fui-visually-hidden" data-cui-internal="" data-hui-action-status="" role="status"`)
}

func TestPasswordInputRequiresName(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() { PasswordInput(PasswordInputConfig{ID: "pw"}) })
}

func TestPasswordInputRequiresID(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() { PasswordInput(PasswordInputConfig{Name: "pw"}) })
}

func TestPasswordInputEmitsTypePassword(t *testing.T) {
	t.Parallel()
	mustContain(t, PasswordInput(PasswordInputConfig{Name: "secret", ID: "secret"}), `type="password"`, `name="secret"`, `id="secret"`)
}

func TestPasswordInputEmitsTheHeadlessRevealHooks(t *testing.T) {
	t.Parallel()
	h := string(PasswordInput(PasswordInputConfig{Name: "pw", ID: "pw"}))
	mustContainS(t, h, `type="button"`, `data-hui-reveal`, `data-hui-reveal-hide="Hide"`, `data-hui-reveal-hide-label="Hide password"`, `data-hui-affix`, `data-hui-affix-input`, `aria-label="Show password"`, `>Show<`)
	mustNotContainS(t, h, "aria-pressed")
}

func TestPasswordInputPlaceholder(t *testing.T) {
	t.Parallel()
	mustContain(t, PasswordInput(PasswordInputConfig{Name: "pw", ID: "pw", Placeholder: "Enter password"}), `placeholder="Enter password"`)
}

func TestPasswordInputAutocomplete(t *testing.T) {
	t.Parallel()
	mustContain(t, PasswordInput(PasswordInputConfig{Name: "pw", ID: "pw", Autocomplete: "new-password"}), `autocomplete="new-password"`)
}

func TestPasswordInputInvalidMarksTheShell(t *testing.T) {
	t.Parallel()
	mustContain(t, PasswordInput(PasswordInputConfig{Name: "pw", ID: "pw", Field: headless.FieldControl{ID: "pw", Invalid: true}}), `data-invalid`, `aria-invalid="true"`)
}

func TestPasswordInputAttrsCannotOverrideType(t *testing.T) {
	t.Parallel()
	h := string(PasswordInput(PasswordInputConfig{Name: "pw", ID: "pw", ExtraAttrs: map[string]string{"type": "text"}}))
	mustContainS(t, h, `type="password"`)
	mustNotContainS(t, h, `type="text"`)
}

func TestPasswordInputAttrsCannotOverrideName(t *testing.T) {
	t.Parallel()
	mustNotContain(t, PasswordInput(PasswordInputConfig{Name: "pw", ID: "pw", ExtraAttrs: map[string]string{"name": "evil"}}), `name="evil"`)
}

func TestPasswordInputAttrsCannotOverrideID(t *testing.T) {
	t.Parallel()
	mustNotContain(t, PasswordInput(PasswordInputConfig{Name: "pw", ID: "pw", ExtraAttrs: map[string]string{"id": "evil"}}), `id="evil"`)
}

func TestPasswordInputExtraAttrsCannotOverrideOwned(t *testing.T) {
	t.Parallel()
	h := string(PasswordInput(PasswordInputConfig{Name: "pw", ID: "pw", ExtraAttrs: map[string]string{"data-testid": "pw-field", "data-hui-reveal": "forged", "data-cui-rpc": "/evil"}}))
	root := h[:strings.Index(h, ">")+1]
	mustContainS(t, root, `data-testid="pw-field"`)
	i := strings.Index(h, "<input")
	input := h[i : i+strings.Index(h[i:], ">")+1]
	mustNotContainS(t, input, `data-testid`)
	mustNotContainS(t, h, `data-hui-reveal="forged"`, `data-cui-rpc`)
}

func TestPasswordInputCarriesTheFieldsWiring(t *testing.T) {
	t.Parallel()
	h := string(PasswordInput(PasswordInputConfig{Name: "pw", ID: "ignored", Field: headless.FieldControl{ID: "f1", DescribedBy: "f1-error f1-hint", Invalid: true, Required: true}}))
	s := string(h)
	i := strings.Index(s, "<input")
	input := s[i : i+strings.Index(s[i:], ">")+1]
	mustContainS(t, input, `id="f1"`, `aria-describedby="f1-error f1-hint"`, `aria-invalid="true"`, "required")
	mustNotContainS(t, h, `id="ignored"`)
}

func TestPasswordInputDisabled(t *testing.T) {
	t.Parallel()
	h := string(PasswordInput(PasswordInputConfig{Name: "pw", ID: "pw", Disabled: true}))
	input := extraAttrsOpeningTag(t, h, "input")
	mustContainS(t, input, "disabled")
	btn := extraAttrsOpeningTag(t, h, "button")
	mustContainS(t, btn, "disabled")
	css := passwordInputCSS(style.Theme{})
	mustContainS(t, css, ".fui-password:has(> .fui-password__input:disabled)", "background: var(--color-surface-soft, #F4F4F5);", ".fui-password__input:disabled", "color: var(--color-text-muted, #52525B);")
}

func buttonTag(t *testing.T, h, marker string) string {
	t.Helper()
	for _, tag := range regexp.MustCompile(`<button[^>]*>`).FindAllString(h, -1) {
		if strings.Contains(tag, marker) {
			return tag
		}
	}
	t.Fatalf("no <button> carrying %s in:\n%s", marker, h)
	return ""
}

func classTokens(tag string) []string {
	m := regexp.MustCompile(`\sclass="([^"]*)"`).FindStringSubmatch(tag)
	if m == nil {
		return nil
	}
	return strings.Fields(m[1])
}

func TestRepeaterControlsWearKitButtonClasses(t *testing.T) {
	t.Parallel()
	h := string(Repeater(RepeaterConfig{Name: "guests", Label: "Guests", Items: []render.HTML{render.Text("a"), render.Text("b")}}))
	assertControlsWearKitButtonClasses(t, h, []kitButtonCase{
		{`data-hui-repeater-action="remove"`, []string{"fui-button", "fui-button--ghost", "fui-repeater__remove"}},
		{`data-hui-repeater-action="add"`, []string{"fui-button", "fui-button--secondary", "fui-repeater__add"}},
	})
}

type kitButtonCase struct {
	marker string
	want   []string
}

func assertControlsWearKitButtonClasses(t *testing.T, h string, cases []kitButtonCase) {
	t.Helper()
	sheet := buttonCSS(style.DefaultTheme())
	for _, c := range cases {
		got := classTokens(buttonTag(t, h, c.marker))
		for _, w := range c.want {
			mustTrue(t, containsToken(got, w), "%s: class %q missing from %v", c.marker, w, got)
			if strings.HasPrefix(w, "fui-button") && !strings.Contains(sheet, "."+w+" {") {
				t.Errorf("%s: class %q has no rule in the ui-button sheet", c.marker, w)
			}
		}
	}
}

func TestDefaultActionTakesNoClass(t *testing.T) {
	t.Parallel()
	for _, m := range map[string]headless.Classes{"repeaterClasses": repeaterClasses.get(), "formRepeaterClasses": formRepeaterClasses.get(), "stepWizardClasses": stepWizardClasses.get()} {
		mustEq(t, m.Class(headless.PartDefaultAction), "")
	}
	rendered := map[string]string{
		"Repeater":     string(Repeater(RepeaterConfig{Name: "guests", Items: []render.HTML{render.Text("a")}})),
		"FormRepeater": string(FormRepeater(FormRepeaterConfig{Name: "links", Items: [][]render.HTML{{render.Text("a")}}})),
		"StepWizard":   string(StepWizard(StepWizardConfig{Action: "/w", Steps: []StepWizardStep{{Heading: "One"}, {Heading: "Two"}}})),
	}
	for name, h := range rendered {
		marker := "data-hui-repeater-default"
		if name == "StepWizard" {
			marker = `hidden=""`
		}
		tag := buttonTag(t, h, marker)
		mustContainS(t, tag, `hidden=""`)
		if toks := classTokens(tag); len(toks) > 0 {
			t.Errorf("%s: default button carries classes %v: %s", name, toks, tag)
		}
	}
}

func containsToken(toks []string, want string) bool {
	for _, t := range toks {
		if t == want {
			return true
		}
	}
	return false
}

func TestRepeaterRendersItems(t *testing.T) {
	t.Parallel()
	h := Repeater(RepeaterConfig{Name: "tags", Label: "Tags", Items: []render.HTML{render.Text("ITEM_A"), render.Text("ITEM_B")}})
	mustContain(t, h, "fui-repeater", "Tags", "ITEM_A", "ITEM_B", "fui-repeater__item", "fui-repeater__add", "Add item", "Remove")
}

func TestRepeaterUsesTemplateWhenNoItems(t *testing.T) {
	t.Parallel()
	h := Repeater(RepeaterConfig{
		Name: "links", MinItems: 2,
		Template: func(i int) render.HTML { return render.HTML(fmt.Sprintf("TPL_%d", i)) },
	})
	mustContain(t, h, "TPL_0", "TPL_1")
}

func TestRepeaterMinMaxAttrs(t *testing.T) {
	t.Parallel()
	h := Repeater(RepeaterConfig{Name: "items", MinItems: 1, MaxItems: 5, Items: []render.HTML{render.Text("x")}})
	mustContain(t, h, `data-hui-repeater-action="remove" disabled=""`)
}

func TestRepeaterRPCAttrs(t *testing.T) {
	t.Parallel()
	h := Repeater(RepeaterConfig{Name: "items", ID: "items", RPCPath: "/api/items/repeater", Items: []render.HTML{render.Text("x")}})
	mustContain(t, h, `data-cui-rpc="/api/items/repeater?op=add"`, `data-cui-rpc="/api/items/repeater?index=0&amp;op=remove`, `data-cui-rpc-signal="items-items"`)
}

func TestRepeaterHidesRemoveOnMinItems(t *testing.T) {
	t.Parallel()
	h := Repeater(RepeaterConfig{
		Name: "items", MinItems: 1,
		Template: func(i int) render.HTML { return render.Text("t") },
	})
	mustContain(t, h, `data-hui-repeater-action="remove" disabled=""`)
}

func TestRepeaterRPCPathWithExistingQuery(t *testing.T) {
	t.Parallel()
	h := Repeater(RepeaterConfig{Name: "items", RPCPath: "/api/items?tenant=42", Items: []render.HTML{render.Text("x")}})
	s := string(h)
	mustNotContainS(t, s, `/api/items?tenant=42?action=add`)
	mustContain(t, h, `data-cui-rpc="/api/items?op=add&amp;tenant=42"`, `data-cui-rpc="/api/items?index=0&amp;op=remove&amp;tenant=42`)
}

func TestRepeaterItemsAriaLive(t *testing.T) {
	t.Parallel()
	h := Repeater(RepeaterConfig{Name: "items", Items: []render.HTML{render.Text("x")}})
	mustContain(t, h, `data-hui-repeater-status="" role="status"`)
}

func TestRepeaterCustomLabels(t *testing.T) {
	t.Parallel()
	h := Repeater(RepeaterConfig{Name: "items", AddLabel: "Add row", RemoveLabel: "Delete", Items: []render.HTML{render.Text("x")}})
	mustContain(t, h, "Add row", "Delete")
}

func TestRepeaterExtraAttrsOnRoot(t *testing.T) {
	t.Parallel()
	h := Repeater(RepeaterConfig{Name: "items", ExtraAttrs: map[string]string{"data-test": "hook"}})
	wantRootHook(t, string(h), "Repeater root")
}

func TestRepeaterClassAndRowAlignment(t *testing.T) {
	t.Parallel()
	h := string(Repeater(RepeaterConfig{Name: "items", Class: "custom-rep"}))
	mustContainS(t, h, "fui-repeater custom-rep")
	css := sheetCSS(&repeaterStyle)
	mustContainS(t, css, "align-items: flex-end;", "min-inline-size: 0;")
}

func TestSearchInputActionVariantKeepsBoxStyle(t *testing.T) {
	t.Parallel()
	h := SearchInput(SearchInputConfig{Name: "q", ID: "q", Action: "/search"})
	root := string(h)[:strings.Index(string(h), ">")+1]
	if !strings.Contains(root, "<search") || !strings.Contains(root, `data-cui-comp="ui-search-input"`) {
		t.Fatalf("action variant root should be the marked <search> landmark:\n%s", root)
	}
	css := searchInputCSS(style.Theme{})
	mustContainS(t, css, ".fui-search {")
	mustNotContainS(t, css, `[data-cui-comp="ui-search-input"] `)
	mustContainS(t, css, ".fui-search__form {")
}

func TestSearchInputSubmitButton(t *testing.T) {
	t.Parallel()
	h := string(SearchInput(SearchInputConfig{Name: "q", ID: "q", Action: "/search", SubmitLabel: "Find <it>"}))
	if !strings.Contains(h, `type="submit"`) || !strings.Contains(h, "Find &lt;it&gt;") || strings.Index(h, "</label>") > strings.Index(h, `type="submit"`) {
		t.Errorf("the submit button should follow the field's label, inside the form:\n%s", h)
	}
	mustNotContainS(t, string(SearchInput(SearchInputConfig{Name: "q", ID: "q", Action: "/search"})), `type="submit"`)
	defer func() {
		fatalIf(t, recover() == nil, "SubmitLabel without Action should panic")
	}()
	SearchInput(SearchInputConfig{Name: "q", ID: "q", SubmitLabel: "Search"})
}

func TestSearchInputRequiresName(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() { SearchInput(SearchInputConfig{ID: "q"}) })
}

func TestSearchInputRequiresID(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() { SearchInput(SearchInputConfig{Name: "q"}) })
}

func TestSearchInputEmitsTypeSearch(t *testing.T) {
	t.Parallel()
	mustContain(t, SearchInput(SearchInputConfig{Name: "q", ID: "q"}), `type="search"`, `name="q"`, `id="q"`)
}

func TestSearchInputDefaultPlaceholder(t *testing.T) {
	t.Parallel()
	mustContain(t, SearchInput(SearchInputConfig{Name: "q", ID: "q"}), `placeholder="Search..."`)
}

func TestSearchInputCustomPlaceholder(t *testing.T) {
	t.Parallel()
	mustContain(t, SearchInput(SearchInputConfig{Name: "q", ID: "q", Placeholder: "Find users..."}), `placeholder="Find users..."`)
}

func TestSearchInputHasAriaLabel(t *testing.T) {
	t.Parallel()
	mustContain(t, SearchInput(SearchInputConfig{Name: "q", ID: "q"}), `aria-label="Search"`)
}

func TestSearchInputEmitsSearchIcon(t *testing.T) {
	t.Parallel()
	mustContain(t, SearchInput(SearchInputConfig{Name: "q", ID: "q"}), "fui-search__icon")
}

func TestSearchInputEmitsClearButton(t *testing.T) {
	t.Parallel()
	mustContain(t, SearchInput(SearchInputConfig{Name: "q", ID: "q"}), "fui-search__clear", `aria-label="Clear search"`)
}

func TestSearchInputWithoutActionNoForm(t *testing.T) {
	t.Parallel()
	mustNotContain(t, SearchInput(SearchInputConfig{Name: "q", ID: "q"}), `<form`)
}

func TestSearchInputWithActionWrapsForm(t *testing.T) {
	t.Parallel()
	h := string(SearchInput(SearchInputConfig{Name: "q", ID: "q", Action: "/search"}))
	mustContainS(t, h, `<form`, `<search class="fui-search__landmark" data-cui-comp="ui-search-input"><form action="/search" class="fui-search__form" data-cui-internal=""`)
	mustNotContainS(t, h, `role="search"`)
	mustContainS(t, h, `action="/search"`, `method="GET"`)
}

func TestSearchInputClearButtonKeyboardReachable(t *testing.T) {
	t.Parallel()
	mustNotContain(t, SearchInput(SearchInputConfig{Name: "q", ID: "q"}), `tabindex="-1"`)
}

func TestSearchInputCustomMethod(t *testing.T) {
	t.Parallel()
	mustContain(t, SearchInput(SearchInputConfig{Name: "q", ID: "q", Action: "/search", Method: "POST"}), `method="POST"`)
}

func TestSearchInputPanicOnInvalidMethod(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() { SearchInput(SearchInputConfig{Name: "q", ID: "q", Action: "/s", Method: "DELETE"}) })
}

func TestSearchInputExtraAttrsSanitizedValuePasses(t *testing.T) {
	t.Parallel()
	h := SearchInput(SearchInputConfig{
		Name: "q", ID: "q", Class: "mine",
		ExtraAttrs: map[string]string{"data-test": "hook", "value": "needle", "type": "hidden", "Name": "evil"},
	})
	input := extraAttrsOpeningTag(t, string(h), "input")
	mustNotContainS(t, input, "hidden", "evil")
	mustContainS(t, input, `data-test="hook"`, `value="needle"`, `type="search"`, `name="q"`, `id="q"`)
}

func TestSearchInputTypedValueAndLabel(t *testing.T) {
	t.Parallel()
	h := SearchInput(SearchInputConfig{
		Name: "q", ID: "q", Value: "invoice", Label: "Filter invoices",
		ExtraAttrs: map[string]string{"value": "ignored", "aria-label": "ignored-label"},
	})
	input := extraAttrsOpeningTag(t, string(h), "input")
	mustContainS(t, input, `value="invoice"`, `aria-label="Filter invoices"`)
	mustNotContainS(t, input, "ignored")
}

func TestSearchInputKeepsThePagesWords(t *testing.T) {
	t.Parallel()
	for _, tc := range map[string]struct {
		cfg  SearchInputConfig
		want string
	}{
		"get":   {SearchInputConfig{Name: "q", ID: "q", Action: "/find", Value: "cache"}, `autocomplete="off"`},
		"empty": {SearchInputConfig{Name: "q", ID: "q", Action: "/find"}, `autocomplete="off"`},
		"own":   {SearchInputConfig{Name: "q", ID: "q", Action: "/find", ExtraAttrs: map[string]string{"autocomplete": "on"}}, `autocomplete="on"`},
	} {
		mustContainS(t, string(SearchInput(tc.cfg)), tc.want)
	}
	mustNotContainS(t, string(SearchInput(SearchInputConfig{Name: "q", ID: "q"})), "autocomplete")
}

func TestSegmentedControlBasic(t *testing.T) {
	t.Parallel()
	out := string(SegmentedControl(SegmentedControlConfig{
		Name: "view", Label: "View mode",
		Options: []SegmentedOption{{Label: "Day", Value: "day"}, {Label: "Week", Value: "week"}, {Label: "Month", Value: "month"}},
	}))
	wants := []string{
		`role="radiogroup"`, `aria-label="View mode"`, `type="radio"`, `name="view"`, `value="day"`, `value="week"`, `value="month"`, `checked`,
		`fui-segmented__indicator`,
		`data-count="3"`, // on the wrapper, picks the per-count minimum width
		`for="view--0"`,
	}
	for _, w := range wants {
		mustContainS(t, out, w)
	}
}

func inputTagFor(html, val string) string {
	for seg := range strings.SplitSeq(html, "<input") {
		if !strings.Contains(seg, `value="`+val+`"`) {
			continue
		}
		before, _, ok := strings.Cut(seg, ">")
		if !ok {
			continue
		}
		return before
	}
	return ""
}

func TestSegmentedControlSelected(t *testing.T) {
	t.Parallel()
	out := string(SegmentedControl(SegmentedControlConfig{
		Name: "view", Label: "View mode", Selected: "week",
		Options: []SegmentedOption{{Label: "Day", Value: "day"}, {Label: "Week", Value: "week"}},
	}))
	weekTag := inputTagFor(out, "week")
	dayTag := inputTagFor(out, "day")
	fatalIf(t, weekTag == "" || dayTag == "", "missing options, got: %s", out)
	mustContainS(t, weekTag, "checked")
	mustNotContainS(t, dayTag, "checked")
}

func TestSegmentedUnlistedChecksNothing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ sel, want string }{{"garbage", ""}, {"", "day"}} {
		out := string(SegmentedControl(SegmentedControlConfig{
			Name: "view", Label: "View mode", Selected: tc.sel,
			Options: []SegmentedOption{{Label: "Day", Value: "day"}, {Label: "Week", Value: "week"}},
		}))
		for _, v := range []string{"day", "week"} {
			mustEq(t, strings.Contains(inputTagFor(out, v), "checked"), (v == tc.want))
		}
	}
}

func TestSegmentedControlRPC(t *testing.T) {
	t.Parallel()
	out := string(SegmentedControl(SegmentedControlConfig{
		Name: "view", Label: "View mode", RPCPath: "/views/set", RPCSignal: "current-view",
		Options: []SegmentedOption{{Label: "Day", Value: "day"}, {Label: "Week", Value: "week"}},
	}))
	mustContainS(t, out, `data-cui-rpc="/views/set"`, `data-cui-rpc-method="POST"`, `data-cui-rpc-signal="current-view"`)
}

func TestSegmentedDisabledOptionDoesNotHoverHighlight(t *testing.T) {
	t.Parallel()
	css := sheetCSS(&segmentedStyle)
	want := `.fui-segmented__option:not(:has(.fui-segmented__input:disabled)):hover`
	mustContainS(t, css, want)
}

func TestSegmentedControlRPCCarriesSelectionContract(t *testing.T) {
	t.Parallel()
	out := string(SegmentedControl(SegmentedControlConfig{
		Name: "view", Label: "View mode", RPCPath: "/views/set", RPCSignal: "current-view",
		Options: []SegmentedOption{{Label: "Day", Value: "day"}, {Label: "Week", Value: "week"}, {Label: "Month", Value: "month"}},
	}))
	for _, val := range []string{"day", "week", "month"} {
		tag := inputTagFor(out, val)
		if tag == "" {
			t.Errorf("option value=%q missing its <input> tag", val)
			continue
		}
		for _, want := range []string{
			`name="view"`,               // the form-submit name the handler reads
			`value="` + val + `"`,       // the segment's submit value
			`data-cui-rpc="/views/set"`, // the dispatch trigger
			`data-cui-rpc-signal="current-view"`, `data-cui-rpc-method="POST"`,
		} {
			mustContainS(t, tag, want)
		}
	}
}

func TestSegmentedControlDisabled(t *testing.T) {
	t.Parallel()
	out := string(SegmentedControl(SegmentedControlConfig{Name: "x", Label: "x", Options: []SegmentedOption{{Label: "A", Value: "a"}, {Label: "B", Value: "b", Disabled: true}}}))
	bTag := inputTagFor(out, "b")
	mustContainS(t, bTag, "disabled")
}

func TestSegmentedControlPanics(t *testing.T) {
	t.Parallel()
	cases := []func(){
		func() {
			SegmentedControl(SegmentedControlConfig{Name: "x", Options: []SegmentedOption{{Label: "A", Value: "a"}}})
		}, // < 2 options
		func() {
			SegmentedControl(SegmentedControlConfig{Options: []SegmentedOption{{Label: "A", Value: "a"}, {Label: "B", Value: "b"}}})
		}, // no Name
		func() {
			SegmentedControl(SegmentedControlConfig{Name: "x", Options: []SegmentedOption{{Label: "", Value: "a"}, {Label: "B", Value: "b"}}})
		}, // empty Label
	}
	for i, fn := range cases {
		t.Run("case-"+strconv.Itoa(i), func(t *testing.T) {
			mustPanic(t, func() { fn() })
		})
	}
}

func TestSegmentedExtraAttrsOnRoot(t *testing.T) {
	t.Parallel()
	h := SegmentedControl(SegmentedControlConfig{
		Name:       "view",
		Options:    []SegmentedOption{{Label: "A", Value: "a"}, {Label: "B", Value: "b"}},
		ExtraAttrs: map[string]string{"data-test": "hook"},
	})
	root := string(h)[:strings.Index(string(h), ">")+1]
	mustContainS(t, root, `data-test="hook"`)
}

func TestSegmentedLinks(t *testing.T) {
	t.Parallel()
	h := string(SegmentedLinks(SegmentedLinksConfig{Label: "Layout", IconOnly: true, Items: []SegmentLink{{Text: "Table", Icon: "list", Href: "/x?as=table", Current: true}, {Text: "Cards", Icon: "grid", Href: "/x?as=cards"}}}))
	mustContainS(t, h, `role="group"`, `aria-label="Layout"`, `aria-current="true"`, `aria-label="Cards"`, `href="/x?as=cards"`)
	mustCount(t, h, "aria-current", 1)
}

func TestSegmentedLinksCSSFocusHoverDisabledAndTouchTargets(t *testing.T) {
	t.Parallel()
	css := sheetCSS(&segmentedLinksStyle)
	mustContainS(t, css, `@media (hover: hover)`, `a.fui-seglinks__item:not([aria-disabled="true"]):hover`, `.fui-seglinks__item:focus-visible`, `.fui-seglinks__item[aria-disabled="true"]`, `@media (pointer: coarse)`, `min-block-size: var(--spacing-touch-target, 44px);`, `min-inline-size: var(--spacing-touch-target, 44px);`)
}

func TestSelectOptionMetadata(t *testing.T) {
	t.Parallel()
	out := string(Select(SelectConfig{Name: "locale", Label: "Language", Options: []SelectOption{
		{Value: "/es", Text: "Español", Selected: true, ExtraAttrs: html.Attrs{"lang": "es", "data-short-label": "ES", "VALUE": "/forged", "selected": "false", "data-cui-open": "forged"}},
	}}))
	mustContainS(t, out, `lang="es"`, `data-short-label="ES"`, `value="/es"`, `selected=""`)
	if strings.Contains(out, "forged") || strings.Contains(out, `selected="false"`) {
		t.Fatalf("option metadata overrode framework-owned state: %s", out)
	}
}

func requiredSelect() string {
	return string(Select(SelectConfig{Name: "policy", Label: "Policy", Required: true, Options: []SelectOption{{Value: "a", Text: "A"}}}))
}

func TestSelectRequiredMarksLabelAndControl(t *testing.T) {
	t.Parallel()
	h := requiredSelect()
	marker := strings.Index(h, `data-required`)
	fatalIf(t, marker == -1, "Required: true marked no label:\n%s", h)
	fatalIf(t, marker > strings.Index(h, "</label>"), "the required state is not on the label:\n%s", h)
	i := strings.Index(h, "<select")
	fatalIf(t, i < 0, "no <select> in the field:\n%s", h)
	open := h[i:]
	if j := strings.IndexByte(open, '>'); j >= 0 {
		open = open[:j+1]
	}
	mustContainS(t, open, `required=""`)
}

func TestSelectCarriesItsOwnMarkerBesideTheFields(t *testing.T) {
	t.Parallel()
	h := requiredSelect()
	root := h[:strings.Index(h, ">")+1]
	mustContainS(t, root, `data-cui-comp="ui-form-field"`)
	if !strings.Contains(h, `<select class="fui-select"`) {
		t.Fatalf("the control does not carry its classes:\n%s", h)
	}
	sel := h[strings.Index(h, "<select"):strings.Index(h, "</select>")]
	mustContainS(t, sel, `data-cui-comp="ui-select"`)
}

func TestSelectCSSStylesItsOwnClasses(t *testing.T) {
	t.Parallel()
	css := selectCSS(style.Theme{})
	mustContainS(t, css, ".fui-select", "var(--fui-field-radius)")
}

func TestSelectExtraAttrsCannotOverrideOwned(t *testing.T) {
	t.Parallel()
	h := string(Select(SelectConfig{
		Name: "country", Label: "Country", Class: "mine", Required: true,
		Options:    []SelectOption{{Value: "fr", Text: "France"}},
		ExtraAttrs: map[string]string{"data-test": "hook", "name": "evil", "Class": "evil", "data-cui-comp": "spoof"},
	}))
	sel := h[strings.Index(h, "<select"):strings.Index(h, "</select>")]
	mustNotContainS(t, sel, "evil", "spoof")
	mustContainS(t, sel, `data-test="hook"`, `name="country"`, `class="fui-select"`, `required=""`)
	rel := string(Select(SelectConfig{Name: "owner", Label: "Owner", Options: []SelectOption{{Value: "1", Text: "One"}}, ExtraAttrs: map[string]string{"data-rel-entity": "users"}}))
	mustContainS(t, rel, `data-rel-entity="users"`)
}

func TestSelectActionSitsOnTheRow(t *testing.T) {
	t.Parallel()
	h := string(Select(SelectConfig{Name: "owner", Label: "Owner", Options: []SelectOption{{Value: "1", Text: "One"}}, Action: `<a href="/users/1" id="open">Open</a>`}))
	row := strings.Index(h, `<div class="fui-select__row">`)
	sel := strings.Index(h, "<select")
	act := strings.Index(h, `<a href="/users/1" id="open">`)
	fatalIf(t, row < 0 || sel < row || act < sel, "the action is not after the select on its row:\n%s", h)
	mustContainS(t, selectCSS(style.Theme{}), ".fui-select__row")
	if plain := requiredSelect(); strings.Contains(plain, "fui-select__row") {
		t.Fatalf("a select with no action drew the row:\n%s", plain)
	}
}

func TestSelectHelpAndErrorBothVisible(t *testing.T) {
	t.Parallel()
	h := string(Select(SelectConfig{Name: "policy", Label: "Policy", Options: []SelectOption{{Value: "a", Text: "A"}}, Help: "Pick the strictest that fits.", Error: "Pick one."}))
	mustContainS(t, h, `aria-describedby="policy-error policy-hint"`)
	errAt := strings.Index(h, `id="policy-error"`)
	hintAt := strings.Index(h, `id="policy-hint"`)
	fatalIf(t, errAt == -1 || hintAt == -1, "the error node or the hint node is missing (error at %d, hint at %d):\n%s", errAt, hintAt, h)
	if ctlAt := strings.Index(h, "<select"); !(hintAt < ctlAt && ctlAt < errAt) {
		t.Errorf("the hint must sit above the control and the error below it:\n%s", h)
	}
}

func TestSelectLabelHidden(t *testing.T) {
	t.Parallel()
	h := string(Select(SelectConfig{Name: "scope", Label: "Apply to", LabelHidden: true, Options: []SelectOption{{Value: "a", Text: "A"}}}))
	mustContainS(t, h, "fui-field--label-hidden", ">Apply to</label>")
	mustNotContainS(t, string(Select(SelectConfig{Name: "s", Label: "S", Options: []SelectOption{{Value: "a", Text: "A"}}})), "label-hidden")
	mustContainS(t, formFieldCSS(style.DefaultTheme()), ".fui-field--label-hidden > .fui-field__label")
}

func optionTag(t *testing.T, h, text string) string {
	t.Helper()
	end := strings.Index(h, ">"+text+"</option>")
	fatalIf(t, end < 0, "no option %q in:\n%s", text, h)
	return h[strings.LastIndex(h[:end], "<option"):end]
}

func TestSelectSelectsEmptyValue(t *testing.T) {
	t.Parallel()
	h := string(Select(SelectConfig{Name: "status", Label: "Status", Options: []SelectOption{{Value: "open", Text: "Open"}, {Value: "", Text: "All", Selected: true}}}))
	mustContainS(t, optionTag(t, h, "All"), "selected")
	mustNotContainS(t, optionTag(t, h, "Open"), "selected")
}

func TestSelectPlaceholderOverridesEmptyFlag(t *testing.T) {
	t.Parallel()
	markup := string(Select(SelectConfig{Name: "status", Label: "Status", Placeholder: "Choose status", Options: []SelectOption{{Value: "open", Text: "Open"}, {Value: "", Text: "All", Selected: true}}}))
	failIf(t, !strings.Contains(optionTag(t, markup, "Choose status"), "selected") || strings.Contains(optionTag(t, markup, "All"), "selected"), "placeholder did not win over the flagged empty option:\n%s", markup)
}

func TestSelectUnflaggedKeepsFirstOption(t *testing.T) {
	t.Parallel()
	h := string(Select(SelectConfig{Name: "status", Label: "Status", Options: []SelectOption{{Value: "open", Text: "Open"}, {Value: "", Text: "All"}}}))
	mustNotContainS(t, optionTag(t, h, "All"), "selected")
}

func TestSignOutRendersFormAndButton(t *testing.T) {
	t.Parallel()
	mustContain(t, SignOut(SignOutConfig{}), `data-cui-comp="ui-sign-out"`, `method="post"`, `action="/auth/logout"`, `type="submit"`)
}

func TestSignOutExtraAttrsOnRoot(t *testing.T) {
	t.Parallel()
	h := SignOut(SignOutConfig{ExtraAttrs: map[string]string{"data-test": "hook"}})
	root := string(h)[:strings.Index(string(h), ">")+1]
	mustContainS(t, root, `data-test="hook"`)
}

func TestSignalToggleBasic(t *testing.T) {
	t.Parallel()
	s := string(SignalToggle(SignalToggleConfig{SignalName: "dark"}))
	mustContainS(t, s, `data-cui-signal-toggle="dark"`, `data-cui-signal="dark"`, `data-cui-signal-mode="attr"`, `data-cui-signal-attr="aria-checked"`, `role="switch"`, `aria-checked="false"`, `type="button"`)
}

func TestSignalToggleLabelFallsBackToSignal(t *testing.T) {
	t.Parallel()
	mustContain(t, SignalToggle(SignalToggleConfig{SignalName: "wifi"}), `aria-label="wifi"`)
}

func TestSignalToggleCustomLabel(t *testing.T) {
	t.Parallel()
	mustContain(t, SignalToggle(SignalToggleConfig{SignalName: "wifi", Label: "Wi-Fi"}), `aria-label="Wi-Fi"`)
}

func TestSignalToggleLabelEscaped(t *testing.T) {
	t.Parallel()
	s := string(SignalToggle(SignalToggleConfig{SignalName: "dark", Label: `"><img src=x onerror=alert(1)>`}))
	mustNotContainS(t, s, `<img src=x onerror=alert(1)>`)
	mustContainS(t, s, `aria-label="&quot;&gt;&lt;img src=x onerror=alert(1)&gt;"`)
}

func TestSignalToggleNameEscaped(t *testing.T) {
	t.Parallel()
	mustNotContain(t, SignalToggle(SignalToggleConfig{SignalName: `x" onmouseover="alert(1)`}), `onmouseover="alert(1)"`)
}

func TestSignalTogglePanicsMissingSignal(t *testing.T) {
	t.Parallel()
	defer func() {
		if r := recover(); r == nil {
			t.Fatal("expected panic for empty SignalName")
		}
	}()
	SignalToggle(SignalToggleConfig{})
}

func TestSignalToggleRegistersCSS(t *testing.T) {
	t.Parallel()
	css := signalToggleStyle.Entry().CSSFor(style.Theme{})
	mustContainS(t, css, `[data-cui-comp="fui-toggle"]`, ".fui-toggle__track", ".fui-toggle__thumb")
}

func TestSignalToggleCarriesCompMarker(t *testing.T) {
	t.Parallel()
	mustContain(t, SignalToggle(SignalToggleConfig{SignalName: "x"}), `data-cui-comp="fui-toggle"`)
}

func TestSignalToggleExtraAttrsOnRoot(t *testing.T) {
	t.Parallel()
	s := string(SignalToggle(SignalToggleConfig{SignalName: "dark", ExtraAttrs: map[string]string{"data-test": "hook", "type": "submit", "TYPE": "reset"}}))
	root := s[:strings.Index(s, ">")+1]
	mustContainS(t, root, `data-test="hook"`)
	if !strings.Contains(root, `type="button"`) || strings.Count(strings.ToLower(root), " type=") != 1 {
		t.Errorf("SignalToggle root must own its button type:\n%s", root)
	}
}

func TestStepWizardRequiresAtLeastOneStep(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() { StepWizard(StepWizardConfig{Action: "/wiz"}) })
}

func TestStepWizardRequiresAction(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() { StepWizard(StepWizardConfig{Steps: []StepWizardStep{{Heading: "A"}}}) })
}

func TestStepWizardRejectsOutOfRangeCurrentStep(t *testing.T) {
	t.Parallel()
	defer func() { recover() }()
	StepWizard(StepWizardConfig{Steps: []StepWizardStep{{Heading: "A"}}, Action: "/wiz", CurrentStep: 5})
	t.Fatal("expected panic for out-of-range CurrentStep")
}

func TestStepWizardRendersSingleStep(t *testing.T) {
	t.Parallel()
	in := html.Input(html.InputConfig{Type: "text", Name: "name", ID: "name"})
	h := string(StepWizard(StepWizardConfig{Steps: []StepWizardStep{{Heading: "Personal Info", Description: "Enter your details", Fields: []render.HTML{in}}}, Action: "/wiz"}))
	mustContainS(t, h, `data-cui-comp="ui-step-wizard"`, `action="/wiz"`, `method="POST"`, "fui-step-wizard__indicator", `data-state="current"`, "Personal Info", "Enter your details", "fui-step-wizard__actions", `name="wizard_action"`, `value="next"`, ">Submit<")
	mustNotContainS(t, h, ">Back<")
}

func TestStepWizardRendersMultiStepWithNavigation(t *testing.T) {
	t.Parallel()
	in1 := html.Input(html.InputConfig{Type: "text", Name: "n1", ID: "n1"})
	in2 := html.Input(html.InputConfig{Type: "text", Name: "n2", ID: "n2"})
	in3 := html.Input(html.InputConfig{Type: "text", Name: "n3", ID: "n3"})
	h := string(StepWizard(StepWizardConfig{
		Steps: []StepWizardStep{
			{Heading: "Step 1", Fields: []render.HTML{in1}},
			{Heading: "Step 2", Fields: []render.HTML{in2}},
			{Heading: "Step 3", Fields: []render.HTML{in3}},
		},
		CurrentStep: 1, Action: "/wiz",
	}))
	mustContainS(t, h, `data-state="current"`, `data-state="done"`, ">Continue<", ">Back<", `name="wizard_action"`, "Step 2")
	backAt := strings.Index(h, `value="back"`)
	fatalIf(t, backAt < 0, "no back button in:\n%s", h)
	tagStart := strings.LastIndex(h[:backAt], "<button")
	mustContainS(t, h[tagStart:backAt], "fui-step-wizard__back")
	mustCount(t, h, "fui-step-wizard__back", 1)
}

func TestStepWizardSecondStepShowsBackAndSubmit(t *testing.T) {
	t.Parallel()
	in := html.Input(html.InputConfig{Type: "text", Name: "n", ID: "n"})
	h := string(StepWizard(StepWizardConfig{
		Steps:       []StepWizardStep{{Heading: "A", Fields: []render.HTML{in}}, {Heading: "B", Fields: []render.HTML{in}}},
		CurrentStep: 1, Action: "/wiz",
	}))
	mustContainS(t, h, ">Submit<", ">Back<")
}

func TestStepWizardCustomMethod(t *testing.T) {
	t.Parallel()
	mustContain(t, StepWizard(StepWizardConfig{Steps: []StepWizardStep{{Heading: "A"}}, Action: "/wiz", Method: "GET"}), `method="GET"`)
}

func TestStepWizardHiddenFields(t *testing.T) {
	t.Parallel()
	h := string(StepWizard(StepWizardConfig{
		Steps:        []StepWizardStep{{Heading: "A"}},
		Action:       "/wiz",
		HiddenFields: []render.HTML{render.Tag("input", map[string]string{"type": "hidden", "name": "token", "value": "abc"})},
	}))
	mustContainS(t, h, `name="token"`)
}

func TestStepWizardCustomClass(t *testing.T) {
	t.Parallel()
	mustContain(t, StepWizard(StepWizardConfig{Steps: []StepWizardStep{{Heading: "A"}}, Action: "/wiz", Class: "extra"}), "fui-step-wizard extra")
}

func TestStepWizardCurrentStepHasAriaCurrent(t *testing.T) {
	t.Parallel()
	in1 := html.Input(html.InputConfig{Type: "text", Name: "n1", ID: "n1"})
	in2 := html.Input(html.InputConfig{Type: "text", Name: "n2", ID: "n2"})
	h := string(StepWizard(StepWizardConfig{
		Steps:       []StepWizardStep{{Heading: "Step 1", Fields: []render.HTML{in1}}, {Heading: "Step 2", Fields: []render.HTML{in2}}},
		CurrentStep: 1, Action: "/wiz",
	}))
	mustContainS(t, h, `aria-current="step"`)
	count := strings.Count(h, `aria-current="step"`)
	mustTrue(t, count == 1, "expected exactly 1 aria-current=step, got %d", count)
}

func TestStepWizardPanicOnInvalidMethod(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() {
		StepWizard(StepWizardConfig{Steps: []StepWizardStep{{Heading: "A"}, {Heading: "B"}}, CurrentStep: 0, Action: "/wizard", Method: "DELETE"})
	})
}

func TestStepWizardExtraAttrsOnRoot(t *testing.T) {
	t.Parallel()
	h := StepWizard(StepWizardConfig{
		Steps:      []StepWizardStep{{Heading: "A"}},
		Action:     "/wizard",
		ExtraAttrs: map[string]string{"data-test": "hook", "action": "javascript:alert(1)"},
	})
	root := string(h)[:strings.Index(string(h), ">")+1]
	mustContainS(t, root, `data-test="hook"`, `action="/wizard"`, `data-cui-comp="ui-step-wizard"`)
}

func TestStepWizardRendersValidationSummaryForErrors(t *testing.T) {
	t.Parallel()
	h := StepWizard(StepWizardConfig{
		Action: "/wiz", CurrentStep: 0, ID: "wiz-form",
		Errors:      FieldErrors{"name": "Your full name is required."},
		FieldLabels: map[string]string{"name": "Full name"},
		Steps:       []StepWizardStep{{Heading: "A"}},
	})
	s := string(h)
	mustContainS(t, s, `data-hui-form-errors`, `id="wiz-form-errors"`, `href="#name"`, "Full name: Your full name is required.", `id="wiz-form"`)
	indAt := classTokenIndex(s, "fui-step-wizard__indicator")
	sumAt := strings.Index(s, `id="wiz-form-errors"`)
	headingAt := classTokenIndex(s, "fui-step-wizard__heading")
	fatalIf(t, indAt == -1 || sumAt == -1 || headingAt == -1, "indicator, summary or heading missing (%d/%d/%d):\n%s", indAt, sumAt, headingAt, s)
	failIf(t, !(indAt < sumAt && sumAt < headingAt), "the summary is not between the indicator and the step content:\n%s", s)
	clean := string(StepWizard(StepWizardConfig{Action: "/wiz", ID: "wiz-form", Steps: []StepWizardStep{{Heading: "A"}}}))
	failIf(t, strings.Contains(clean, "data-hui-form-errors") || classTokenPresent(clean, "fui-validation-summary"), "a clean wizard carries the error surface anyway:\n%s", clean)
}

func TestStepWizardErrorsRequireID(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		cfg  StepWizardConfig
	}{
		{"errors without an id", StepWizardConfig{Action: "/wiz", CurrentStep: 0, Errors: FieldErrors{"name": "required"}, Steps: []StepWizardStep{{Heading: "A"}}}},
		{"a general summary without an id", StepWizardConfig{Action: "/wiz", CurrentStep: 0, Summary: "That plan is no longer available.", Steps: []StepWizardStep{{Heading: "A"}}}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			defer func() {
				r := recover()
				fatalIf(t, r == nil, "expected a panic naming StepWizardConfig.ID")
				if msg, _ := r.(string); !strings.Contains(msg, "ID") {
					t.Errorf("panic %q does not name the field to set", msg)
				}
			}()
			StepWizard(c.cfg)
		})
	}
}

func TestStepWizardSPADefaultsAndCSRF(t *testing.T) {
	t.Parallel()
	steps := []StepWizardStep{{Heading: "Step 1"}}
	getHTML := string(StepWizard(StepWizardConfig{Steps: steps, Action: "/wiz", Method: "GET"}))
	mustContainS(t, getHTML, "data-cui-spa")
	nativeHTML := string(StepWizard(StepWizardConfig{Steps: steps, Action: "/wiz", Method: "GET", NativeSubmit: true}))
	mustNotContainS(t, nativeHTML, "data-cui-spa")
	postHTML := string(StepWizard(StepWizardConfig{Steps: steps, Action: "/wiz"}))
	mustNotContainS(t, postHTML, "data-cui-spa")
	postSPA := string(StepWizard(StepWizardConfig{Steps: steps, Action: "/wiz", SPA: true}))
	mustContainS(t, postSPA, "data-cui-spa")
	islandHTML := string(StepWizard(StepWizardConfig{Steps: steps, Action: "/wiz", Method: "GET", Island: headless.Island{Endpoint: "/island/wiz", Signal: "wiz"}}))
	mustNotContainS(t, islandHTML, "data-cui-spa")
	ctx, rawToken := ctxWithCSRFToken(t)
	csrfHTML := string(StepWizard(StepWizardConfig{Steps: steps, Action: "/wiz", Ctx: ctx}))
	mustContainS(t, csrfHTML, `name="_csrf"`)
	mustNotContainS(t, csrfHTML, rawToken)
	css := stepWizardCSS(style.Theme{})
	mustContainS(t, css, "min-block-size: var(--spacing-touch-target, 44px)")
	func() {
		defer func() {
			fatalIf(t, recover() == nil, "StepWizard with both SPA and NativeSubmit must panic")
		}()
		StepWizard(StepWizardConfig{Steps: steps, Action: "/wiz", SPA: true, NativeSubmit: true})
	}()
}

func sweepActionsPanics(t *testing.T, what string, f func()) {
	t.Helper()
	mustPanic(t, func() { f() })
}

func sweepActionsBefore(t *testing.T, h, first, second string) {
	t.Helper()
	i, j := strings.Index(h, first), strings.Index(h, second)
	fatalIf(t, i < 0 || j < 0, "missing %q or %q:\n%s", first, second, h)
	mustTrue(t, i <= j, "%q renders after %q:\n%s", first, second, h)
}

func TestSweepActionsPaletteTriggerLinksToFallback(t *testing.T) {
	t.Parallel()
	for _, kind := range []PaletteTrigger{PaletteTriggerHidden, PaletteTriggerField} {
		h := string(CommandPaletteTrigger(context.Background(), CommandPaletteConfig{RPCPath: "/s", FallbackHref: "/find", Trigger: kind}))
		if !strings.HasPrefix(strings.TrimSpace(h), "<a ") || !strings.Contains(h, `href="/find"`) || !strings.Contains(h, `data-cui-open="command-palette"`) {
			t.Errorf("trigger %q is not a link to the fallback that opens the palette:\n%s", kind, h)
		}
	}
}

func TestSweepActionsPaletteNeedsASource(t *testing.T) {
	t.Parallel()
	sweepActionsPanics(t, "a palette with no RPCPath or Commands", func() { CommandPalette(CommandPaletteConfig{FallbackHref: "/s"}) })
}

func TestSweepActionsPaletteCommandsSeedRPC(t *testing.T) {
	t.Parallel()
	_, b := CommandPalette(CommandPaletteConfig{RPCPath: "/s", FallbackHref: "/s", Commands: []PaletteCommand{{Label: "Docs", Href: "/docs"}}})
	h := renderBody(t, b, context.Background())
	mustContainS(t, h, `data-cui-rpc="/s"`, `data-cui-signal="command-palette-results"`, `data-value="Docs"`, `href="/docs"`)
	mustNotContainS(t, h, `data-hui-combobox-static`)
}

func TestSweepActionsPaletteComboboxIsInline(t *testing.T) {
	t.Parallel()
	_, b := CommandPalette(CommandPaletteConfig{RPCPath: "/s", FallbackHref: "/s"})
	mustContainS(t, renderBody(t, b, context.Background()), "data-hui-combobox-inline")
}

func TestSweepActionsConfirmActionCancelFirst(t *testing.T) {
	t.Parallel()
	_, b := ConfirmAction(ConfirmActionConfig{Name: "d", TriggerLabel: "Delete", Title: "T", Body: "B", RPCPath: "/d"})
	sweepActionsBefore(t, renderBody(t, b, context.Background()), "fui-button--ghost", "fui-button--danger")
}

func TestSweepActionsConfirmTemplateCancelFirst(t *testing.T) {
	t.Parallel()
	h := string(confirmDialogTemplate(context.Background()))
	sweepActionsBefore(t, h, `data-cui-confirm-part="cancel"`, `data-cui-confirm-part="accept"`)
	sweepActionsBefore(t, h, `data-cui-confirm-part="cancel"`, `data-cui-confirm-part="accept-danger"`)
	mustContainS(t, h, `role="alertdialog"`, `aria-modal="true"`)
}

func TestSweepActionsConfirmTemplateWordsPerRequest(t *testing.T) {
	t.Parallel()
	h := string(confirmDialogTemplate(frenchWords(map[i18n.Phrase]string{i18nui.DialogConfirmTitle: "Êtes-vous sûr ?", i18nui.DialogCancel: "Annuler", i18nui.DialogConfirm: "Confirmer"})))
	mustContainS(t, h, "Êtes-vous sûr ?", ">Annuler<", ">Confirmer<")
}

func TestSweepActionsConfirmUnknownVariantIsDanger(t *testing.T) {
	t.Parallel()
	trigger, _ := ConfirmAction(ConfirmActionConfig{Name: "d", TriggerLabel: "Delete", TriggerVariant: "loud", Title: "T", Body: "B", RPCPath: "/d"})
	mustContain(t, trigger, "fui-button--danger")
}

func TestSweepActionsSignalNamesRefuseReservedKeys(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"__proto__", "constructor", "prototype"} {
		sweepActionsPanics(t, "ConfirmAction SuccessSignal "+name, func() {
			ConfirmAction(ConfirmActionConfig{Name: "d", TriggerLabel: "Delete", Title: "T", Body: "B", RPCPath: "/d", SuccessSignal: name})
		})
		sweepActionsPanics(t, "interactive.SetSignal "+name, func() { interactive.SetSignal(name) })
	}
}

func TestSweepActionsConfirmWithoutEndpointIsPlain(t *testing.T) {
	t.Parallel()
	h := string((&confirmDialogSlot{titleID: "t", bodyID: "b", title: "T", body: "B", confirmLabel: "OK", cancelLabel: "Cancel"}).Render())
	mustNotContainS(t, h, "data-cui-rpc=", "data-cui-rpc-method")
}

func TestSweepActionsCopyIconFallback(t *testing.T) {
	t.Parallel()
	icon := string(CopyButton(CopyButtonConfig{Target: "c", IconOnly: true, Icon: "no-such-icon"}))
	mustContainS(t, icon, "⧉")
	mustNotContain(t, CopyButton(CopyButtonConfig{Target: "c", Icon: "no-such-icon"}), "fui-copy-btn__icon")
}

func TestSweepActionsShortcutHintRefusesBadTarget(t *testing.T) {
	t.Parallel()
	for _, sel := range []string{"#a\nb", "#a\x7f", "<b>"} {
		sweepActionsPanics(t, "BindTarget "+sel, func() { ShortcutHint(ShortcutHintConfig{Chord: "Mod+K", BindTarget: sel}) })
	}
	mustContain(t, ShortcutHint(ShortcutHintConfig{Chord: "Mod+K", BindTarget: "#go"}), `data-hui-shortcut-click="Mod+K"`, `data-hui-shortcut-target="#go"`)
}

func TestSweepActionsAriaKeyShortcuts(t *testing.T) {
	t.Parallel()
	for chord, want := range map[string]string{"Mod+S": "Meta+S Control+S", "Shift+Mod+p": "Meta+Shift+P Control+Shift+P", "Alt+/": "Alt+/", "Esc": "Esc"} {
		mustEq(t, ariaKeyShortcuts(chord), want)
	}
}

func TestSweepActionsToolbarSkipsEmptyGroups(t *testing.T) {
	t.Parallel()
	h := string(Toolbar(ToolbarConfig{Label: "Edit", Groups: []ToolbarGroup{{Label: "Empty"}, {Children: []render.HTML{render.Text("B")}}}}))
	mustCount(t, h, "fui-toolbar__group", 1)
	mustNotContainS(t, h, "Empty")
}

func TestSweepActionsSignalToggleEscapesClass(t *testing.T) {
	t.Parallel()
	mustNotContain(t, SignalToggle(SignalToggleConfig{SignalName: "on", Class: `x" onclick="alert(1)`}), `" onclick="`)
}

func TestSweepActionsSearchInputLabelTargetsInput(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"", "/search"} {
		h := string(SearchInput(SearchInputConfig{Name: "q", ID: "find", Action: action}))
		mustContainS(t, h, `<label class="fui-search" `, `for="find"`)
	}
}

func TestSweepActionsSearchInputRefusesUnsafeAction(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"javascript:alert(1)", "//evil.example/q"} {
		sweepActionsPanics(t, "SearchInput unsafe Action "+action, func() {
			SearchInput(SearchInputConfig{Name: "q", ID: "find", Action: action})
		})
	}
}

func TestSweepActionsShortcutSheetTriggerOwnsItsWiring(t *testing.T) {
	t.Parallel()
	h := string(ShortcutSheetTrigger(context.Background(), ShortcutSheetConfig{
		FallbackHref: "/keys", Items: []ShortcutItem{{Chord: "?", Label: "Help"}},
		ExtraAttrs: map[string]string{"href": "/evil", "aria-label": "evil", "data-hui-shortcut-click": "evil", "data-test": "hook"},
	}))
	if strings.Contains(h, "evil") || !strings.Contains(h, `href="/keys"`) || !strings.Contains(h, `data-test="hook"`) {
		t.Errorf("ExtraAttrs overrode the trigger's wiring:\n%s", h)
	}
	for _, href := range []string{"", "keys", "//evil.example", `/\evil`} {
		sweepActionsPanics(t, "FallbackHref "+href, func() {
			ShortcutSheetTrigger(context.Background(), ShortcutSheetConfig{FallbackHref: href, Items: []ShortcutItem{{Chord: "?", Label: "Help"}}})
		})
	}
	sweepActionsPanics(t, "no Items", func() { ShortcutSheetTrigger(context.Background(), ShortcutSheetConfig{FallbackHref: "/keys"}) })
}

func TestSweepActionsShortcutHintStaysExposed(t *testing.T) {
	t.Parallel()
	h := string(ShortcutHint(ShortcutHintConfig{Chord: "Mod+K", ExtraAttrs: map[string]string{"aria-hidden": "true"}}))
	root := h[:strings.Index(h, ">")+1]
	if strings.Contains(root, `aria-hidden="true"`) || !strings.Contains(root, `aria-hidden="false"`) {
		t.Errorf("a caller hid the hint's screen-reader sentence:\n%s", root)
	}
}

func TestSweepActionsActionButtonsOwnTheirLifecycle(t *testing.T) {
	t.Parallel()
	spoof := map[string]string{"type": "submit", "data-state": "spoofed", "aria-pressed": "mixed", "data-test": "hook"}
	for name, h := range map[string]render.HTML{
		"OptimisticAction": OptimisticAction(OptimisticActionConfig{Endpoint: "/x", IdleLabel: "Follow", SuccessLabel: "Following", ExtraAttrs: spoof}),
		"ToggleAction":     ToggleAction(ToggleActionConfig{Endpoint: "/x", IdleLabel: "Follow", CommittedLabel: "Following", ExtraAttrs: spoof}),
	} {
		root := string(h)[:strings.Index(string(h), ">")+1]
		if strings.Contains(root, "submit") || strings.Contains(root, "spoofed") || strings.Contains(root, "mixed") || !strings.Contains(root, `data-test="hook"`) {
			t.Errorf("%s ExtraAttrs reached the lifecycle attributes:\n%s", name, root)
		}
	}
}

func TestSweepActionsSignalToggleOwnsTheSwitch(t *testing.T) {
	t.Parallel()
	h := string(SignalToggle(SignalToggleConfig{SignalName: "dark", Label: "Dark", ExtraAttrs: map[string]string{"role": "evil", "aria-checked": "evil", "aria-label": "evil"}}))
	root := h[:strings.Index(h, ">")+1]
	if strings.Contains(root, "evil") || !strings.Contains(root, `role="switch"`) {
		t.Errorf("ExtraAttrs overrode the switch contract:\n%s", root)
	}
}

func TestSweepActionsActionButtonsCheckVariantAndSize(t *testing.T) {
	t.Parallel()
	sweepActionsPanics(t, "OptimisticAction variant", func() {
		OptimisticAction(OptimisticActionConfig{Endpoint: "/x", IdleLabel: "A", SuccessLabel: "B", Variant: "bogus"})
	})
	sweepActionsPanics(t, "OptimisticAction size", func() {
		OptimisticAction(OptimisticActionConfig{Endpoint: "/x", IdleLabel: "A", SuccessLabel: "B", Size: "huge"})
	})
	sweepActionsPanics(t, "ToggleAction size", func() {
		ToggleAction(ToggleActionConfig{Endpoint: "/x", IdleLabel: "A", CommittedLabel: "B", Size: "huge"})
	})
}

func TestSweepActionsFallbackHrefParity(t *testing.T) {
	t.Parallel()
	refused := func(f func()) (r bool) {
		defer func() { r = recover() != nil }()
		f()
		return false
	}
	for _, href := range []string{"/ok", "/a/b?c=1", "", "#", "ok", "//evil.example", `/\evil`, `/x\evil`, "javascript:alert(1)", "https://x/y"} {
		palette := refused(func() {
			CommandPaletteTrigger(context.Background(), CommandPaletteConfig{RPCPath: "/s", FallbackHref: href})
		})
		sheet := refused(func() {
			ShortcutSheetTrigger(context.Background(), ShortcutSheetConfig{FallbackHref: href, Items: []ShortcutItem{{Chord: "?", Label: "Help"}}})
		})
		mustTrue(t, palette == sheet, "FallbackHref %q: palette refuses %v, sheet refuses %v", href, palette, sheet)
	}
}

func sweepFormsPanics(t *testing.T, what string, fn func()) {
	t.Helper()
	mustPanic(t, func() { fn() })
}

func sweepFormsField() render.HTML {
	return FormField(FormFieldConfig{Label: "n", For: "n", Input: testControl("n")})
}

func TestSweepFormsDefaultSummarySentence(t *testing.T) {
	t.Parallel()
	h := string(Form(FormConfig{Action: "/x", ID: "f", Errors: FieldErrors{"n": "Required"}}, sweepFormsField()))
	want := i18nui.FormErrorsSummary.Text(context.Background())
	fatalIf(t, want == "" || !strings.Contains(h, want), "summary should carry the default sentence %q: %s", want, h)
}

func TestSweepFormsWiringKeysTakeTheRequestSeam(t *testing.T) {
	t.Parallel()
	h := string(Form(FormConfig{Action: "/x", ExtraAttrs: html.Attrs{"Data-Cui-Rpc": "/save"}}, sweepFormsField()))
	if !strings.Contains(h, `data-cui-rpc="/save"`) {
		t.Fatalf("a mixed-case wiring key should reach the request seam: %s", h)
	}
	sweepFormsPanics(t, "data-fui-* outside the request vocabulary", func() {
		Form(FormConfig{Action: "/x", ExtraAttrs: html.Attrs{"data-fui-x": "1"}}, sweepFormsField())
	})
}

func TestSweepFormsOneKeyTwoSpellingsPanics(t *testing.T) {
	t.Parallel()
	sweepFormsPanics(t, "wiring key twice", func() {
		Form(FormConfig{Action: "/x", ExtraAttrs: html.Attrs{"data-cui-rpc": "/a", "DATA-CUI-RPC": "/b"}}, sweepFormsField())
	})
	sweepFormsPanics(t, "plain key twice", func() {
		Form(FormConfig{Action: "/x", ExtraAttrs: html.Attrs{"title": "a", "TITLE": "b"}}, sweepFormsField())
	})
}

func TestSweepFormsCSRFStampPassesTheDefaultMiddleware(t *testing.T) {
	t.Parallel()
	mw := middleware.CSRF(middleware.CSRFConfig{})
	var page string
	get := httptest.NewRecorder()
	mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		page = string(Form(FormConfig{Action: "/x", Ctx: r.Context()}, sweepFormsField()))
	})).ServeHTTP(get, httptest.NewRequest(http.MethodGet, "/", nil))
	m := regexp.MustCompile(`<input type="hidden" name="([^"]+)" value="([^"]+)">`).FindStringSubmatch(page)
	fatalIf(t, m == nil, "no hidden CSRF input in: %s", page)
	body := url.Values{m[1]: {stdhtml.UnescapeString(m[2])}}.Encode()
	req := httptest.NewRequest(http.MethodPost, "/x", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for _, c := range get.Result().Cookies() {
		req.AddCookie(c)
	}
	reached := false
	post := httptest.NewRecorder()
	mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { reached = true })).ServeHTTP(post, req)
	fatalIf(t, !reached, "the default CSRF middleware refused the token Form stamped (%d): %s", post.Code, post.Body)
}

func TestSweepFormsTextAreaJSONSentenceIsTranslated(t *testing.T) {
	t.Parallel()
	ctx := makeCtxWithLocale(i18nui.TextAreaInvalidJSON, "JSON invalide")
	mustContain(t, TextArea(TextAreaConfig{Name: "doc", Label: "Doc", JSON: true, Ctx: ctx}), "JSON invalide")
}

func TestSweepFormsSelectLastFlaggedOptionWins(t *testing.T) {
	t.Parallel()
	h := string(Select(SelectConfig{Name: "s", Label: "S", Options: []SelectOption{{Value: "a", Text: "A", Selected: true}, {Value: "b", Text: "B", Selected: true}}}))
	selected := regexp.MustCompile(`<option[^>]*\bselected\b[^>]*>`).FindAllString(h, -1)
	if len(selected) != 1 || !strings.Contains(selected[0], `value="b"`) {
		t.Fatalf("the last flagged option should be the one selected, got %q in: %s", selected, h)
	}
}

func TestSweepFormsSelectedOverridesTheFlags(t *testing.T) {
	t.Parallel()
	h := string(Select(SelectConfig{Name: "s", Label: "S", Selected: "a", Options: []SelectOption{{Value: "a", Text: "A"}, {Value: "b", Text: "B", Selected: true}}}))
	selected := regexp.MustCompile(`<option[^>]*\bselected\b[^>]*>`).FindAllString(h, -1)
	if len(selected) != 1 || !strings.Contains(selected[0], `value="a"`) {
		t.Fatalf("a non-empty Selected should beat the options' flags, got %q in: %s", selected, h)
	}
}

func TestSweepFormsNumberInputStateClasses(t *testing.T) {
	t.Parallel()
	h := string(NumberInput(NumberInputConfig{Name: "q", Label: "Q", Disabled: true, Error: "Too many"}))
	root := regexp.MustCompile(`class="fui-number-input[^"]*"`).FindString(h)
	fatalIf(t, !strings.Contains(root, "is-disabled") || !strings.Contains(root, "is-error"), "the root should carry is-disabled and is-error, got %q in: %s", root, h)
}

func TestSweepFormsAuthCardAlertInterrupts(t *testing.T) {
	t.Parallel()
	h := string(AuthCard(AuthCardConfig{Title: "Sign in", Alert: render.Text("Wrong password")}))
	if !regexp.MustCompile(`<div class="fui-auth-card__alert" role="alert">`).MatchString(h) {
		t.Fatalf("the alert slot should be role=alert: %s", h)
	}
}

func TestSweepFormsRepeaterRPCSwapsItsItems(t *testing.T) {
	t.Parallel()
	h := string(Repeater(RepeaterConfig{Name: "g", ID: "guests", RPCPath: "/r", Items: []render.HTML{render.Text("x")}}))
	if got := strings.Count(h, `data-cui-rpc-signal="guests-items"`); got != 2 {
		t.Fatalf("add and remove should both swap the guests-items region, found %d in: %s", got, h)
	}
}

func TestSweepFormsSwitchShipsRequiredAndNoFor(t *testing.T) {
	t.Parallel()
	h := string(Switch(ToggleConfig{Name: "on", Label: "On", Required: true, ExtraAttrs: html.Attrs{"for": "elsewhere"}}))
	input := regexp.MustCompile(`<input[^>]*>`).FindString(h)
	mustContainS(t, input, "required")
	mustNotContainS(t, h, `for="elsewhere"`)
}

func TestSweepFormsRadioIDSlugsTheValue(t *testing.T) {
	t.Parallel()
	mustContain(t, Radio(ToggleConfig{Name: "size", Value: "Extra Large", Label: "XL"}), `id="size-extra-large"`)
}

func TestSweepFormsChoiceErrorReplacesHelp(t *testing.T) {
	t.Parallel()
	mustNotContain(t, Checkbox(ToggleConfig{Name: "tos", Label: "Agree", Help: "HELPTEXT", Error: "You must agree"}), "HELPTEXT")
}

func TestSweepFormsGroupErrorReplacesHelp(t *testing.T) {
	t.Parallel()
	h := string(RadioGroup(RadioGroupConfig{Name: "plan", Legend: "Plan", Help: "HELPTEXT", Error: "Pick one", Options: []RadioGroupOption{{Value: "a", Label: "A"}}}))
	fatalIf(t, strings.Contains(h, "HELPTEXT") || !strings.Contains(h, "Pick one"), "a group's Error should replace its Help: %s", h)
}

func TestSweepFormsFieldsOwnTheirAttributes(t *testing.T) {
	t.Parallel()
	forged := html.Attrs{"name": "forged", "aria-describedby": "forged", "placeholder": "forged", "maxlength": "forged"}
	for _, h := range map[string]render.HTML{
		"TextField": TextField(TextFieldConfig{Name: "n", Label: "N", ExtraAttrs: forged}),
		"TextArea":  TextArea(TextAreaConfig{Name: "n", Label: "N", ExtraAttrs: forged}),
	} {
		mustNotContain(t, h, "forged")
	}
}

func TestSweepFormsNumberFieldKeepsAZeroBound(t *testing.T) {
	t.Parallel()
	zero := 0.0
	mustContain(t, NumberField(NumberFieldConfig{Name: "n", Label: "N", Min: &zero}), `min="0"`)
}

func TestSweepFormsChoiceErrorCarriesTheFormErrorsHook(t *testing.T) {
	t.Parallel()
	h := string(Checkbox(ToggleConfig{Name: "tos", Label: "Agree", Error: "You must agree"}))
	p := regexp.MustCompile(`<p[^>]*fui-choice-field__error[^>]*>`).FindString(h)
	mustContainS(t, p, "data-hui-field-error")
}

func TestTagInputRequiresName(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() { TagInput(TagInputConfig{Label: "x"}) })
}

func TestTagInputRequiresLabel(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() { TagInput(TagInputConfig{Name: "x"}) })
}

func TestTagInputEmitsTextInputWithMarker(t *testing.T) {
	t.Parallel()
	mustContain(t, TagInput(TagInputConfig{Name: "tags", Label: "Tags"}), `type="text"`, `data-hui-tag-input="tags"`, `autocomplete="off"`)
}

func TestTagInputInitialValuesRenderAsHiddenInputs(t *testing.T) {
	t.Parallel()
	h := string(TagInput(TagInputConfig{Name: "tags", Label: "Tags", Values: []string{"go", "rust", "ts"}}))
	mustCount(t, h, `type="hidden"`, 3)
	if c := strings.Count(h, ` name="tags"`); c < 3 {
		t.Errorf("each hidden input should use the shared Name, got %d:\n%s", c, h)
	}
	mustContainS(t, h, `value="go"`)
}

func TestTagInputAriaLabel(t *testing.T) {
	t.Parallel()
	mustContain(t, TagInput(TagInputConfig{Name: "tags", Label: "Tags"}), `aria-label="Tags"`)
}

func TestTagInputMaxLength(t *testing.T) {
	t.Parallel()
	mustContain(t, TagInput(TagInputConfig{Name: "tags", Label: "Tags", MaxLength: 32}), `maxlength="32"`)
}

func TestTagInputExtraAttrsOnRoot(t *testing.T) {
	t.Parallel()
	h := TagInput(TagInputConfig{Name: "tags", Label: "Tags", ExtraAttrs: map[string]string{"data-test": "hook"}})
	wantRootHook(t, string(h), "wrapper div")
}

func TestTagInputDisabledCSS(t *testing.T) {
	t.Parallel()
	css := tagInputCSS(style.Theme{})
	mustContainS(t, css, `[data-cui-comp="ui-tag-input"].is-disabled .fui-tag-input__zone`, `background: var(--color-surface-soft`, `[data-hui-tag-input-remove] > button:disabled`)
}

func TestTagInputAnchorsAddButtonAndShrinksField(t *testing.T) {
	t.Parallel()
	css := tagInputCSS(style.Theme{})
	mustContainS(t, css, `position: relative;`, `min-inline-size: 0;`, `position: absolute;`, `inset-inline-end: var(--spacing-sm, 4px);`)
}

func TestTextAreaRequiresName(t *testing.T) {
	mustPanic(t, func() { TextArea(TextAreaConfig{Label: "x"}) })
}

func TestTextAreaRequiresLabel(t *testing.T) {
	mustPanic(t, func() { TextArea(TextAreaConfig{Name: "x"}) })
}

func TestTextAreaEmitsTextareaWithName(t *testing.T) {
	mustContain(t, TextArea(TextAreaConfig{Name: "bio", Label: "Bio", Value: "hello"}), `<textarea`, `name="bio"`, ">hello<")
}

func TestTextAreaControlCarriesItsOwnMarker(t *testing.T) {
	h := string(TextArea(TextAreaConfig{Name: "bio", Label: "Bio"}))
	ta := extraAttrsOpeningTag(t, h, "textarea")
	mustContainS(t, ta, `data-cui-comp="ui-textarea"`, `class="fui-textarea"`)
}

func TestTextAreaAutogrowAddsMarker(t *testing.T) {
	on := string(TextArea(TextAreaConfig{Name: "x", Label: "x", Autogrow: true}))
	mustContainS(t, on, "data-cui-autogrow")
	mustNotContain(t, TextArea(TextAreaConfig{Name: "x", Label: "x"}), "data-cui-autogrow")
}

func TestTextAreaDictateAddsMarker(t *testing.T) {
	on := string(TextArea(TextAreaConfig{Name: "x", Label: "x", Dictate: true}))
	mustContainS(t, on, "data-cui-dictate")
	mustNotContain(t, TextArea(TextAreaConfig{Name: "x", Label: "x"}), "data-cui-dictate")
}

func TestTextAreaErrorState(t *testing.T) {
	h := string(TextArea(TextAreaConfig{Name: "x", Label: "x", Error: "Too short"}))
	mustContainS(t, h, `aria-invalid="true"`)
	if !strings.Contains(h, `id="x-error">Too short</p>`) || strings.Contains(h, `role="alert"`) {
		t.Errorf("Error should render a plain paragraph, not an alert:\n%s", h)
	}
	mustContainS(t, h, `aria-describedby="x-error"`)
}

func TestTextAreaHelpWiresDescribedBy(t *testing.T) {
	mustContain(t, TextArea(TextAreaConfig{Name: "x", Label: "x", Help: "Plain text"}), `aria-describedby="x-hint"`, "Plain text")
}

func TestTextAreaLabelForMatchesID(t *testing.T) {
	mustContain(t, TextArea(TextAreaConfig{Name: "feedback", Label: "Feedback"}), `for="feedback"`, `id="feedback"`)
}

func TestTextAreaExtraAttrsCannotOverrideOwned(t *testing.T) {
	h := string(TextArea(TextAreaConfig{
		Name: "bio", Label: "Bio", Class: "mine", Placeholder: "Tell us",
		ExtraAttrs: map[string]string{"data-test": "hook", "rows": "evil", "Class": "evil", "data-cui-autogrow": "spoof"},
	}))
	ta := extraAttrsOpeningTag(t, h, "textarea")
	mustNotContainS(t, ta, "evil", "spoof")
	mustContainS(t, ta, `data-test="hook"`, `name="bio"`, `rows="3"`, `placeholder="Tell us"`)
}

func TestTextAreaMonoVariant(t *testing.T) {
	ta := TextArea(TextAreaConfig{Name: "cfg", Label: "Config", Rows: 6, Monospace: true, Class: "app-cfg"})
	mustContain(t, ta, `class="fui-field fui-textarea--mono app-cfg"`)
	if plain := TextArea(TextAreaConfig{Name: "cfg", Label: "Config"}); strings.Contains(string(plain), "--mono") {
		t.Fatalf("a plain TextArea drew the mono variant:\n%s", plain)
	}
	mustContainS(t, textAreaCSS(style.Theme{}), `.fui-textarea--mono .fui-textarea {`)
}

func TestTextAreaScopedIDsWithCtx(t *testing.T) {
	ctx := render.WithIDScope(context.Background())
	first := string(TextArea(TextAreaConfig{Ctx: ctx, Name: "notes", Label: "First notes", Help: "First"}))
	second := string(TextArea(TextAreaConfig{Ctx: ctx, Name: "notes", Label: "Second notes", Help: "Second"}))
	mustContainS(t, first, `for="notes"`, `id="notes"`, `aria-describedby="notes-hint"`)
	mustContainS(t, second, `for="notes-2"`, `id="notes-2"`, `aria-describedby="notes-2-hint"`)
}

func TestTextAreaLabelHidden(t *testing.T) {
	mustContain(t, TextArea(TextAreaConfig{Name: "reply", Label: "Reply", LabelHidden: true}), `fui-field--label-hidden`, `>Reply</label>`)
}

func TestTextAreaCSSSizingAndDisabled(t *testing.T) {
	css := textAreaCSS(style.Theme{})
	mustContainS(t, css, "width: 100%;", "box-sizing: border-box;")
	_, disabledBlock, found := strings.Cut(css, ".fui-textarea:disabled {")
	fatalIf(t, !found, "textAreaCSS missing .fui-textarea:disabled rule:\n%s", css)
	disabledRule, _, _ := strings.Cut(disabledBlock, "}")
	mustContainS(t, disabledRule, "background: var(--color-surface-soft, #F4F4F5);", "color: var(--color-text-muted, #52525B);", "opacity: var(--opacity-muted, 0.6);", "cursor: not-allowed;", "resize: none;")
}

func TestRadioAndCheckboxGroupsMapEveryField(t *testing.T) {
	t.Parallel()
	extra := html.Attrs{"data-x": "1", "role": "dropped"}
	radio := string(RadioGroup(RadioGroupConfig{
		Name: "n", Legend: "L", Help: "h", Error: "e", Required: true, ID: "g", Class: "c", ExtraAttrs: extra,
		Options: []RadioGroupOption{{Value: "a", Label: "A", Checked: true}, {Value: "b", Label: "B", Disabled: true}},
	}))
	check := string(CheckboxGroup(CheckboxGroupConfig{
		Name: "n", Legend: "L", Help: "h", Error: "e", Required: true, ID: "g", Class: "c", ExtraAttrs: extra,
		Options: []CheckboxGroupOption{{Value: "a", Label: "A", Checked: true}, {Value: "b", Label: "B", Disabled: true}},
	}))
	if got := strings.ReplaceAll(check, "checkbox", "radio"); got != radio {
		t.Fatalf("the groups differ beyond the input type:\nradio    %s\ncheckbox %s", radio, check)
	}
	mustClass(t, radio, "c")
	mustContainS(t, radio, `id="g"`, `data-x="1"`, `>L<`, `>e<`, `value="b"`, `disabled`, `checked`, `required`)
	radioHelp := string(RadioGroup(RadioGroupConfig{Name: "n", Legend: "L", Help: "h", ID: "g", Options: []RadioGroupOption{{Value: "a", Label: "A"}}}))
	checkHelp := string(CheckboxGroup(CheckboxGroupConfig{Name: "n", Legend: "L", Help: "h", ID: "g", Options: []CheckboxGroupOption{{Value: "a", Label: "A"}}}))
	failIf(t, !strings.Contains(radioHelp, ">h<") || strings.ReplaceAll(checkHelp, "checkbox", "radio") != radioHelp, "Help is not mapped alike, or not drawn:\nradio    %s\ncheckbox %s", radioHelp, checkHelp)
	mustNotContainS(t, radio, "dropped")
}

func TestCheckboxRequiresName(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() { Checkbox(ToggleConfig{Label: "x"}) })
}

func TestCheckboxRequiresLabel(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() { Checkbox(ToggleConfig{Name: "n"}) })
}

func TestCheckboxRendersWrappedLabel(t *testing.T) {
	t.Parallel()
	h := Checkbox(ToggleConfig{Name: "notify", Label: "Email me"})
	mustContain(t, h, `data-cui-comp="ui-toggle"`, `type="checkbox"`, `name="notify"`, `id="notify"`, "Email me", "fui-choice--checkbox")
	mustNotContain(t, h, " for=")
}

func TestCheckboxLabelHidden(t *testing.T) {
	t.Parallel()
	h := string(Checkbox(ToggleConfig{Name: "ids", Value: "r1", ID: "sel-r1", Label: "Select INV-1", LabelHidden: true, ExtraAttrs: map[string]string{"form": "bulk"}}))
	mustContainS(t, h, `class="fui-choice__text fui-visually-hidden"`)
	mustContain(t, render.HTML(h), "Select INV-1", `form="bulk"`)
	mustNotContain(t, Checkbox(ToggleConfig{Name: "n", Label: "Shown"}), "fui-visually-hidden")
}

func TestCheckboxCheckedAndDisabled(t *testing.T) {
	t.Parallel()
	h := Checkbox(ToggleConfig{Name: "n", Label: "x", Checked: true, Disabled: true})
	mustContain(t, h, "checked", "disabled")
}

func TestCheckboxErrorWiresAriaAndAlertOutsideTheRun(t *testing.T) {
	t.Parallel()
	h := Checkbox(ToggleConfig{Name: "n", Label: "x", Error: "Must agree"})
	mustContain(t, h, `aria-invalid="true"`, `aria-describedby="n-error"`, `id="n-error"`)
	mustNotContain(t, h, `role="alert"`)
	mustContain(t, h, "Must agree", `class="fui-choice-field"`)
}

func TestCheckboxHelpRidesTheRunAsTheHintPart(t *testing.T) {
	t.Parallel()
	h := Checkbox(ToggleConfig{Name: "n", Label: "x", Help: "Optional"})
	mustContain(t, h, "Optional", "fui-choice__hint")
	mustNotContain(t, h, "aria-describedby")
}

func TestChoiceHintAlignsFlushWithLabelText(t *testing.T) {
	t.Parallel()
	css := toggleCSS(style.Theme{})
	hintRule := css[strings.Index(css, ".fui-choice__hint {"):]
	hintRule = hintRule[:strings.Index(hintRule, "}")+1]
	mustNotContainS(t, hintRule, "margin-inline-start")
	mustContainS(t, css, ".fui-choice:has(.fui-choice__hint)")
}

func TestCheckedChoiceInvalidBeatsCheckedSpecificity(t *testing.T) {
	t.Parallel()
	css := toggleCSS(style.Theme{})
	mustContainS(t, css, `.fui-choice--checkbox .fui-choice__input:is(:user-invalid, [aria-invalid="true"])`, `.fui-choice--radio .fui-choice__input:is(:user-invalid, [aria-invalid="true"])`)
}

func TestSwitchScalesUpOnTouchAndNarrowViewports(t *testing.T) {
	t.Parallel()
	css := toggleCSS(style.Theme{})
	fatalIf(t, !strings.Contains(css, "--ui-switch-track-width-touch") || !strings.Contains(css, "circle closest-side"), "toggleCSS must scale switch track and thumb proportionally on touch/narrow screens:\n%s", css)
	stCSS := signalToggleCSS(style.Theme{})
	mustContainS(t, stCSS, "--ui-toggle-track-width-touch")
}

func TestRadioRequiresValue(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() { Radio(ToggleConfig{Name: "n", Label: "x"}) })
}

func TestRadioEmitsCorrectTypeAndDerivedID(t *testing.T) {
	t.Parallel()
	h := Radio(ToggleConfig{Name: "color", Value: "red", Label: "Red"})
	mustContain(t, h, `type="radio"`, `value="red"`, "fui-choice--radio", `id="color-red"`)
}

func TestSwitchRendersSwitchSemantics(t *testing.T) {
	t.Parallel()
	h := Switch(ToggleConfig{Name: "wifi", Label: "Wi-Fi"})
	mustContain(t, h, `type="checkbox"`, `role="switch"`, "fui-switch")
	mustNotContain(t, h, "fui-choice--")
}

func TestSwitchMessageWiresDescribedBy(t *testing.T) {
	t.Parallel()
	h := Switch(ToggleConfig{Name: "wifi", Label: "Wi-Fi", Help: "Turns off at 2am"})
	mustContain(t, h, `aria-describedby="wifi-hint"`, `id="wifi-hint"`, "Turns off at 2am")

	e := Switch(ToggleConfig{Name: "wifi", Label: "Wi-Fi", Error: "No radio"})
	mustContain(t, e, `aria-invalid="true"`, `aria-describedby="wifi-error"`)
	mustNotContain(t, e, `role="alert"`)
}

func TestToggleCustomIDOverridesName(t *testing.T) {
	t.Parallel()
	h := Checkbox(ToggleConfig{Name: "n", Label: "x", ID: "custom"})
	mustContain(t, h, `id="custom"`)
	mustNotContain(t, h, `id="n"`)
}

func TestToggleRequiredAttribute(t *testing.T) {
	t.Parallel()
	h := Checkbox(ToggleConfig{Name: "n", Label: "x", Required: true})
	mustContain(t, h, "required")
}

func TestToggleCustomClassReachesTheRootOfAllThree(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		html string
	}{
		{"Checkbox", string(Checkbox(ToggleConfig{Name: "n", Label: "x", Class: "track-hook"}))},
		{"Radio", string(Radio(ToggleConfig{Name: "n", Value: "v", Label: "x", Class: "track-hook"}))},
		{"Switch", string(Switch(ToggleConfig{Name: "n", Label: "x", Class: "track-hook"}))},
		{"Switch with help", string(Switch(ToggleConfig{Name: "n", Label: "x", Help: "h", Class: "track-hook"}))},
	}
	for _, c := range cases {
		i := strings.Index(c.html, "<label")
		fatalIf(t, i < 0, "%s: no label root rendered:\n%s", c.name, c.html)
		root := c.html[i : i+strings.Index(c.html[i:], ">")+1]
		mustContainS(t, root, "track-hook")
	}
}

func TestRequiredGroupMarksTheLegendAndTheLeaves(t *testing.T) {
	t.Parallel()
	h := string(RadioGroup(RadioGroupConfig{Name: "plan", Legend: "Plan", Required: true, Options: []RadioGroupOption{{Value: "a", Label: "A"}, {Value: "b", Label: "B"}}}))
	if got := strings.Count(h, ` required=""`); got != 2 {
		t.Fatalf("required group marked %d leaves, want 2:\n%s", got, h)
	}
	mustContainS(t, h, `data-required`)
	fatalIf(t, strings.Contains(h, "*"), "the required mark is written into the markup; it belongs to the sheet:\n%s", h)
	mustNotContain(t, RadioGroup(RadioGroupConfig{Name: "plan", Legend: "Plan", Options: []RadioGroupOption{{Value: "a", Label: "A"}}}), "required")
}

func TestRadioGroupStructure(t *testing.T) {
	t.Parallel()
	h := string(RadioGroup(RadioGroupConfig{
		Name: "freq", Legend: "Notification frequency",
		Options: []RadioGroupOption{{Value: "all", Label: "Always"}, {Value: "none", Label: "Never"}},
	}))
	mustContainS(t, h, "<fieldset", "</fieldset>", "<legend", "Notification frequency", `class="fui-choice-group"`, `id="freq-group"`, `type="radio"`, `name="freq"`, `id="freq-group-0"`, `id="freq-group-1"`)
	mustNotContainS(t, h, `role="radiogroup"`, `role="group"`)
}

func TestGroupErrorBelongsOnTheGroup(t *testing.T) {
	t.Parallel()
	h := string(RadioGroup(RadioGroupConfig{Name: "plan", Legend: "Plan", Error: "Pick one", Options: []RadioGroupOption{{Value: "a", Label: "A"}}}))
	mustContainS(t, h, `aria-describedby="plan-group-error"`)
	if !strings.Contains(h, `id="plan-group-error"`) || !strings.Contains(h, "Pick one") {
		t.Fatalf("group error message missing:\n%s", h)
	}
	mustNotContainS(t, h, "aria-invalid", "plan-group-hint")
}

func TestGroupHelpWiresDescribedBy(t *testing.T) {
	t.Parallel()
	h := RadioGroup(RadioGroupConfig{Name: "plan", Legend: "Plan", Help: "You can change this later", Options: []RadioGroupOption{{Value: "a", Label: "A"}}})
	mustContain(t, h, `aria-describedby="plan-group-hint"`, `id="plan-group-hint"`, "You can change this later")
}

func TestToggleCSSStylesTheFamily(t *testing.T) {
	t.Parallel()
	css := toggleCSS(style.Theme{})
	mustContainS(t, css, ".fui-choice", ".fui-choice--checkbox", ".fui-choice--radio", ".fui-switch", ".fui-choice-group", ".fui-choice-field")
}

func TestToggleExtraAttrsLandOnTheInput(t *testing.T) {
	t.Parallel()
	h := Checkbox(ToggleConfig{Name: "n", Label: "x", ExtraAttrs: map[string]string{"data-test": "hook", "for": "evil"}})
	s := string(h)
	i := strings.Index(s, "<input")
	input := s[i : i+strings.Index(s[i:], ">")+1]
	mustContainS(t, input, `data-test="hook"`)
	mustNotContainS(t, input, "for=")
	mustContainS(t, input, `type="checkbox"`)
}

func TestRadioGroupExtraAttrsOnRoot(t *testing.T) {
	t.Parallel()
	h := RadioGroup(RadioGroupConfig{
		Name: "plan", Legend: "Plan",
		Options:    []RadioGroupOption{{Value: "pro", Label: "Pro"}},
		ExtraAttrs: map[string]string{"data-test": "hook"},
	})
	wantRootHook(t, string(h), "fieldset")
}

func TestCheckboxGroupExtraAttrsOnRoot(t *testing.T) {
	t.Parallel()
	h := CheckboxGroup(CheckboxGroupConfig{
		Name: "feats", Legend: "Features",
		Options:    []CheckboxGroupOption{{Value: "a", Label: "A"}},
		ExtraAttrs: map[string]string{"data-test": "hook"},
	})
	wantRootHook(t, string(h), "fieldset")
}

func TestCheckboxCheckUsesCornerGradients(t *testing.T) {
	t.Parallel()
	css := toggleCSS(style.Theme{})
	i := strings.Index(css, ".fui-choice--checkbox .fui-choice__input:checked {")
	fatalIf(t, i < 0, "no checked-checkbox rule")
	rule := css[i : i+strings.Index(css[i:], "}")]
	mustContainS(t, rule, "linear-gradient(to top right,", "linear-gradient(to bottom right,")
	mustNotContainS(t, rule, "deg,")
}

func TestSwitchStylesLiveFieldError(t *testing.T) {
	t.Parallel()
	css := toggleCSS(style.Theme{})
	mustContainS(t, css, ".fui-switch + [data-hui-field-error]")
}

func TestToggleActionIdleMarkup(t *testing.T) {
	got := string(ToggleAction(ToggleActionConfig{Endpoint: "/api/follow", IdleLabel: "Follow", CommittedLabel: "Following ✓"}))
	mustContainS(t, got, `data-cui-comp="ui-toggle-action"`, `data-hui-action-endpoint="/api/follow"`, `data-hui-action=""`, `data-state="idle"`, `aria-pressed="false"`, `type="button"`, `ui-toggle-action`, `data-hui-action-idle`, `data-hui-action-done`, `>Follow<`)
	if !strings.Contains(got, `data-hui-action-done"`) &&
		!strings.Contains(got, `data-hui-action-done=`) {
		t.Fatalf("committed span marker missing:\n%s", got)
	}
	committedSpan := got[strings.Index(got, "data-hui-action-done"):]
	committedSpan = committedSpan[:strings.Index(committedSpan, ">")]
	mustContainS(t, committedSpan, "hidden")
	idleSpan := got[strings.Index(got, "data-hui-action-idle"):]
	idleSpan = idleSpan[:strings.Index(idleSpan, ">")]
	mustNotContainS(t, idleSpan, "hidden")
}

func TestToggleActionCommittedSSR(t *testing.T) {
	got := string(ToggleAction(ToggleActionConfig{Endpoint: "/api/follow", IdleLabel: "Follow", CommittedLabel: "Following", Committed: true}))
	mustContainS(t, got, `data-state="committed"`, `aria-pressed="true"`)
	idleSpan := got[strings.Index(got, "data-hui-action-idle"):]
	idleSpan = idleSpan[:strings.Index(idleSpan, ">")]
	mustContainS(t, idleSpan, "hidden")
	committedSpan := got[strings.Index(got, "data-hui-action-done"):]
	committedSpan = committedSpan[:strings.Index(committedSpan, ">")]
	mustNotContainS(t, committedSpan, "hidden")
}

func TestToggleActionGroupUntoggle(t *testing.T) {
	got := string(ToggleAction(ToggleActionConfig{
		Endpoint: "/api/plan/pro", Method: "PUT", IdleLabel: "Choose Pro", CommittedLabel: "Current plan", Group: "plan",
		AllowUntoggle: true, UntoggleEndpoint: "/api/plan/clear",
	}))
	mustContainS(t, got, `data-hui-action-group="plan"`, `data-hui-action-untoggle="/api/plan/clear"`, `data-hui-action-untoggle="/api/plan/clear"`, `data-hui-action-method="PUT"`)
}

func TestToggleActionUntoggleEndpointImplies(t *testing.T) {
	got := string(ToggleAction(ToggleActionConfig{Endpoint: "/api/follow", IdleLabel: "Follow", CommittedLabel: "Following", UntoggleEndpoint: "/api/unfollow"}))
	mustContainS(t, got, `data-hui-action-untoggle="/api/unfollow"`)
}

func TestToggleActionVariantClass(t *testing.T) {
	got := string(ToggleAction(ToggleActionConfig{Endpoint: "/x", IdleLabel: "A", CommittedLabel: "B", Variant: ButtonSecondary, Class: "extra", ID: "t1"}))
	mustContainS(t, got, "fui-button--secondary", "extra", `id="t1"`)
}

func TestToggleActionBadVariantPanics(t *testing.T) {
	wantPanic(t, "ToggleAction unknown Variant", func() {
		ToggleAction(ToggleActionConfig{Endpoint: "/x", IdleLabel: "A", CommittedLabel: "B", Variant: ButtonVariant("nope")})
	})
	wantPanic(t, "ToggleAction unknown Size", func() {
		ToggleAction(ToggleActionConfig{Endpoint: "/x", IdleLabel: "A", CommittedLabel: "B", Size: ButtonSize("nope")})
	})
}

func TestToggleActionPanics(t *testing.T) {
	cases := []struct {
		name string
		cfg  ToggleActionConfig
	}{
		{"no endpoint", ToggleActionConfig{IdleLabel: "A", CommittedLabel: "B"}},
		{"no idle label", ToggleActionConfig{Endpoint: "/x", CommittedLabel: "B"}},
		{"no committed label", ToggleActionConfig{Endpoint: "/x", IdleLabel: "A"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mustPanic(t, func() { ToggleAction(tc.cfg) })
		})
	}
}

func TestToggleActionExtraAttrsOnRoot(t *testing.T) {
	h := ToggleAction(ToggleActionConfig{
		Endpoint: "/api/follow", IdleLabel: "Follow", CommittedLabel: "Following",
		ExtraAttrs: map[string]string{"data-test": "hook", "type": "submit", "data-state": "spoofed"},
	})
	root := string(h)[:strings.Index(string(h), ">")+1]
	mustContainS(t, root, `data-test="hook"`, `type="button"`, `data-state="idle"`)
}

func TestToggleActionVisuallyHiddenStatusIconsAndDisabled(t *testing.T) {
	got := string(ToggleAction(ToggleActionConfig{
		Endpoint: "/api/bookmark", IdleLabel: "Bookmark", CommittedLabel: "Bookmarked",
		IdleIcon:      Icon("bookmark", IconConfig{Size: "16"}),
		CommittedIcon: Icon("check", IconConfig{Size: "16"}),
		Disabled:      true,
	}))
	mustContainS(t, got, `disabled=""`, `class="fui-toggle-action__label"`, `class="fui-toggle-action__icon"`, `class="fui-visually-hidden" data-cui-internal="" data-hui-action-status="" role="status"`)
}

func TestSummaryEmpty(t *testing.T) {
	t.Parallel()
	got := string(ValidationSummary(ValidationSummaryConfig{}))
	mustTrue(t, got == "", "expected empty render for no errors, got: %s", got)
}

func TestListsEachError(t *testing.T) {
	t.Parallel()
	got := string(ValidationSummary(ValidationSummaryConfig{ID: "tsum", Errors: FieldErrors{"email": "must be a valid email", "name": "is required"}}))
	mustContainS(t, got, "must be a valid email", "is required")
}

func TestAnchorLinksFieldName(t *testing.T) {
	t.Parallel()
	mustContain(t, ValidationSummary(ValidationSummaryConfig{ID: "tsum", Errors: FieldErrors{"email": "bad"}}), `href="#email"`)
}

func TestFieldIDsOverrideAnchor(t *testing.T) {
	t.Parallel()
	got := string(ValidationSummary(ValidationSummaryConfig{ID: "tsum", Errors: FieldErrors{"email": "bad"}, FieldIDs: map[string]string{"email": "form-email-input"}}))
	mustContainS(t, got, `href="#form-email-input"`)
}

func TestUsesFieldLabel(t *testing.T) {
	t.Parallel()
	mustContain(t, ValidationSummary(ValidationSummaryConfig{ID: "tsum", Errors: FieldErrors{"email": "bad"}, FieldLabels: map[string]string{"email": "Email address"}}), "Email address")
}

func TestRoleAlertAndFocusableByScript(t *testing.T) {
	t.Parallel()
	mustContain(t, ValidationSummary(ValidationSummaryConfig{ID: "tsum", Errors: FieldErrors{"x": "y"}}), `role="alert"`, `tabindex="-1"`)
}

func TestFieldOrderControlsRowOrder(t *testing.T) {
	t.Parallel()
	got := string(ValidationSummary(ValidationSummaryConfig{
		ID:         "tsum",
		Errors:     FieldErrors{"email": "bad", "name": "required", "age": "must be a number"},
		FieldOrder: []string{"name", "email", "age"},
	}))
	nameIdx := strings.Index(got, "required")
	emailIdx := strings.Index(got, "bad")
	ageIdx := strings.Index(got, "must be a number")
	failIf(t, !(nameIdx < emailIdx && emailIdx < ageIdx), "expected order name→email→age, got name=%d email=%d age=%d\n%s", nameIdx, emailIdx, ageIdx, got)
}

func TestFieldOrderSkipsMissing(t *testing.T) {
	t.Parallel()
	got := string(ValidationSummary(ValidationSummaryConfig{
		ID:         "tsum",
		Errors:     FieldErrors{"email": "bad"},
		FieldOrder: []string{"name", "email", "age"}, // only email has an error
	}))
	mustCount(t, got, `href="#`, 1)
}

func TestAlphabeticalFallback(t *testing.T) {
	t.Parallel()
	got := string(ValidationSummary(ValidationSummaryConfig{ID: "tsum", Errors: FieldErrors{"zip": "bad zip", "alpha": "bad alpha", "name": "bad name"}}))
	a := strings.Index(got, "bad alpha")
	n := strings.Index(got, "bad name")
	z := strings.Index(got, "bad zip")
	failIf(t, !(a < n && n < z), "expected alphabetical order alpha→name→zip, got positions a=%d n=%d z=%d\n%s", a, n, z, got)
}

func TestCustomTitle(t *testing.T) {
	t.Parallel()
	mustContain(t, ValidationSummary(ValidationSummaryConfig{ID: "tsum", Errors: FieldErrors{"x": "y"}, Title: "Fix these problems"}), "Fix these problems")
}

func TestValidationSummaryExtraAttrsOnRoot(t *testing.T) {
	t.Parallel()
	h := ValidationSummary(ValidationSummaryConfig{ID: "tsum", Errors: FieldErrors{"email": "required"}, ExtraAttrs: map[string]string{"data-test": "hook"}})
	root := string(h)[:strings.Index(string(h), ">")+1]
	mustContainS(t, root, `data-test="hook"`)
}

func TestValidationSummaryLiveRendersHiddenShell(t *testing.T) {
	t.Parallel()
	got := string(ValidationSummary(ValidationSummaryConfig{ID: "tsum-live", Live: true}))
	mustContainS(t, got, `id="tsum-live"`, `data-hui-validation-live=""`, ` hidden`, `role="alert"`)
	css := flatCSS(sheetCSS(&validationSummaryStyle))
	mustContainS(t, css, ".fui-validation-summary[hidden] { display: none; }")
}

func TestFileTriggerRendersNativeLabelAndDropsForgedHuiAttrs(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() { FileTrigger(FileTriggerConfig{Label: "Add CV"}) })
	mustPanic(t, func() { FileTrigger(FileTriggerConfig{For: "cv"}) })
	got := string(FileTrigger(FileTriggerConfig{
		For: "cv", Label: "Add CV", Icon: "file-plus", Variant: ButtonPrimary,
		ExtraAttrs: html.Attrs{"data-hui-drop": "forged", "data-testid": "cv-btn"},
	}))
	mustContainS(t, got, `<label `, `for="cv"`, `data-hui-drop-trigger=""`, `fui-button--primary`, `fui-file-trigger`, `Add CV`, `data-testid="cv-btn"`)
	mustNotContainS(t, got, `data-hui-drop="forged"`)
}

func TestFileUploadVariantsAndComplexOptions(t *testing.T) {
	t.Parallel()
	btn := string(FileUpload(FileUploadConfig{
		Name: "cv", Label: "Resume", Variant: FileUploadButton, ButtonLabel: "Add CV", Icon: "file-plus", Removable: true,
	}))
	mustContainS(t, btn, `fui-upload--button`, `data-hui-drop-trigger=""`, `Add CV`, `Resume`, `aria-labelledby="cv-label"`, `data-hui-drop-removable=""`, `data-hui-drop-item-template=""`)
	assertHasSheets := func(label, markup string, want ...string) {
		t.Helper()
		got := map[string]bool{}
		for _, n := range registry.Scan(markup) {
			got[n] = true
		}
		for _, w := range want {
			if !got[w] {
				t.Errorf("%s: registry.Scan missed %q (got %v)", label, w, registry.Scan(markup))
			}
		}
	}
	assertHasSheets("FileUploadButton", btn, "ui-fileupload", "ui-button")
	trig := string(FileTrigger(FileTriggerConfig{For: "f1", Label: "Pick"}))
	assertHasSheets("FileTrigger", trig, "ui-button", "ui-fileupload")

	avatar := string(FileUpload(FileUploadConfig{
		Name: "photo", Label: "Profile photo", Variant: FileUploadAvatar, Square: true,
		CurrentPreviewURL: "/img/me.png", ButtonLabel: "Change photo",
	}))
	mustContainS(t, avatar, `fui-upload--avatar`, `fui-upload--square`, `data-hui-drop-preview-mode="avatar"`,
		`data-hui-drop-preview-current="/img/me.png"`, `src="/img/me.png"`, `Change photo`, `<span class="fui-upload__preview fui-upload__preview--avatar"`)
	mustNotContainS(t, avatar, `<div class="fui-upload__preview`, `class="fui-upload__placeholder" aria-hidden="true"`)

	// Unsafe CurrentPreviewURL must be stripped.
	unsafeCover := string(FileUpload(FileUploadConfig{
		Name: "banner", Label: "Banner", Variant: FileUploadCover,
		CurrentPreviewURL: "javascript:alert(1)",
	}))
	mustContainS(t, unsafeCover, `fui-upload--cover`, `data-hui-drop-preview-mode="cover"`, `data-hui-drop-preview-state="empty"`)
	mustNotContainS(t, unsafeCover, `javascript:`)

	complex := string(FileUpload(FileUploadConfig{
		Name: "media", Label: "Media", Multiple: true, Append: true, MaxFiles: 5, MaxTotalMB: 20, Paste: true,
		Removable: true, Preview: FilePreviewStrip, CurrentPreviewURL: "/img/saved-strip.png",
		Upload: &FileUploadTransfer{Mode: "chunked", URL: "/api/chunked", AutoUpload: true, ValueName: "media_keys", ChunkSizeKB: 128},
	}))
	mustContainS(t, complex, `data-hui-drop-append=""`, `data-hui-drop-max-files="5"`, `data-hui-drop-max-total="20"`,
		`data-hui-drop-paste=""`, `data-hui-upload-mode="chunked"`, `data-hui-upload-url="/api/chunked"`,
		`data-hui-upload-auto=""`, `data-hui-upload-value-name="media_keys"`, `data-hui-upload-chunk-kb="128"`,
		`data-hui-upload-progress=""`, `aria-label="Media"`, `data-hui-upload-pause=""`, `data-hui-upload-cancel=""`, `data-hui-upload-retry=""`,
		`data-hui-drop-preview-mode="strip"`, `data-hui-drop-preview-current="/img/saved-strip.png"`, `src="/img/saved-strip.png"`)
	assertHasSheets("FileUpload(Upload)", complex, "ui-fileupload", "ui-button", "ui-progress")

	dz := string(FileDropzone(FileDropzoneConfig{
		Name: "hero", Label: "Hero", PreviewMode: FilePreviewCover, CurrentPreviewURL: "/img/hero.png",
		Append: true, Paste: true, Removable: true,
		Upload: &FileUploadTransfer{Mode: "presigned", URL: "/api/presign", ValueName: "hero_key"},
	}))
	mustContainS(t, dz, `data-fui-dropzone-preview=""`, `data-fui-dropzone-preview-mode="cover"`,
		`data-fui-dropzone-preview-current="/img/hero.png"`, `data-hui-drop-append=""`,
		`data-hui-upload-mode="presigned"`, `data-hui-upload-url="/api/presign"`)
	assertHasSheets("FileDropzone(Removable+Upload)", dz, "ui-dropzone", "ui-fileupload", "ui-button", "ui-progress")
}
