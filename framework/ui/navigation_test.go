package ui

import (
	"context"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	stdhtml "html"
	"math"
	"net/http/httptest"
	"net/url"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/interactive"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/runtime"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core-ui/widget"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
	"github.com/DonaldMurillo/gofastr/framework/i18nui"
)

func TestAnchoredRailRendersThroughHeadlessRail(t *testing.T) {
	t.Parallel()
	h := string(AnchoredRail(AnchoredRailConfig{
		Label:           "On this page",
		Items:           []RailItem{{Anchor: "overview", Text: "Overview", Eyebrow: "01", Count: 9}},
		ObserveSelector: "#docs-sections",
	}))
	mustContainS(t, h, `<aside aria-label="On this page" class="fui-anchored-rail" data-hui-rail="" data-hui-rail-observe="#docs-sections" data-hui-rail-target=".fui-section[id]" data-cui-comp="ui-anchored-rail">`, `<a class="fui-anchored-rail__link" href="#overview"><span class="fui-anchored-rail__eyebrow cui-sheet-chip">01</span>Overview<span class="fui-anchored-rail__count cui-sheet-chip">9</span></a>`)
	mustNotContainS(t, h, "data-cui-scrollspy", `class="scrollspy`)
}

func TestAnchoredRailStaticWithoutObserver(t *testing.T) {
	t.Parallel()
	h := string(AnchoredRail(AnchoredRailConfig{Label: "Sections", Items: []RailItem{{Text: "A", Anchor: "a"}}}))
	mustNotContainS(t, h, "data-hui-rail-observe")
	mustContainS(t, h, `href="#a"`)
}

func TestAnchoredRailExtraAttrsOnRoot(t *testing.T) {
	t.Parallel()
	h := string(AnchoredRail(AnchoredRailConfig{
		Label:      "Sections",
		Items:      []RailItem{{Text: "A", Anchor: "a"}},
		Class:      "site-rail",
		ExtraAttrs: map[string]string{"data-test": "hook", "data-hui-rail": "forged"},
	}))
	mustContainS(t, h, `data-test="hook"`, "site-rail")
	mustNotContainS(t, h, `data-hui-rail="forged"`)
}

func TestAnchoredRailPhoneSheet(t *testing.T) {
	t.Parallel()
	items := []RailItem{{Anchor: "a", Text: "A"}}
	plain := string(AnchoredRail(AnchoredRailConfig{Label: "By intent", Items: items}))
	mustNotContainS(t, plain, "cui-phone-sheet")
	for id, want := range map[string]string{"": "fui-anchored-rail-sheet", "intents": "intents-sheet"} {
		h := string(AnchoredRail(AnchoredRailConfig{Label: "By intent", Items: items, ID: id, PhoneSheet: true}))
		mustContainS(t, h, `data-cui-comp="cui-phone-sheet"`, `popovertarget="`+want+`"`, `id="`+want+`"`, `>By intent<`, `class="fui-anchored-rail"`)
	}
	top := string(AnchoredRail(AnchoredRailConfig{Label: "On this page", Items: items, PhoneSheet: true, PhoneSheetTop: true}))
	mustContainS(t, top, "cui-phone-sheet--top", "cui-sheet-pill--bar")
}

func TestAnchoredRailCSSFlexFocusCoarseTouchAndHoverGuard(t *testing.T) {
	t.Parallel()
	css := anchoredRailCSS(style.Theme{})
	mustContainS(t, css, "display: flex;", "align-items: baseline;", "margin-inline-start: auto;", "a:focus-visible", "@media (hover: hover)", "@media (pointer: coarse)", "min-block-size: var(--spacing-touch-target, 44px);")
}

func TestBackToTopTargetDocs(t *testing.T) {
	t.Parallel()
	source, err := parser.ParseFile(token.NewFileSet(), "backtotop.go", nil, parser.ParseComments)
	mustNoErr(t, err)
	var comment string
	ast.Inspect(source, func(node ast.Node) bool {
		field, ok := node.(*ast.Field)
		if ok && len(field.Names) == 1 && field.Names[0].Name == "ScrollTarget" {
			comment = field.Doc.Text()
		}
		return true
	})
	fatalIf(t, !strings.Contains(comment, "element id") || strings.Contains(comment, "Set to a CSS selector"), "ScrollTarget must document an element id, not a selector: %s", comment)
	for _, target := range []string{"main-content", "#main-content", "article:résumé"} {
		body := string(BackToTop(BackToTopConfig{ScrollTarget: target}))
		id := strings.TrimPrefix(target, "#")
		mustContainS(t, body, `data-hui-back-to-top-target="`+id+`"`, `href="#`+id+`"`)
	}
	mustContainS(t, string(BackToTop(BackToTopConfig{})), `href="#top"`)
}

func TestBackToTopEncodesUnsafeTargetInHref(t *testing.T) {
	t.Parallel()
	for target, href := range map[string]string{`a\b`: `#a%5Cb`, "x%0ay": `#x%250ay`, "q`<t>": "#q%60%3Ct%3E"} {
		body := string(BackToTop(BackToTopConfig{ScrollTarget: target}))
		mustContainS(t, body, `href="`+href+`"`, `data-hui-back-to-top-target="`+stdhtml.EscapeString(target)+`"`)
	}
}

func TestBackToTopExtraAttrsOnRoot(t *testing.T) {
	t.Parallel()
	h := BackToTop(BackToTopConfig{ExtraAttrs: map[string]string{"data-test": "hook"}})
	root := string(h)[:strings.Index(string(h), ">")+1]
	mustContainS(t, root, `data-test="hook"`)
}

func TestBackToTopDefaultsToBottomRight(t *testing.T) {
	t.Parallel()
	mustContain(t, BackToTop(BackToTopConfig{}), "fui-back-to-top--br")
}

func TestBackToTopCSSCoarseTouchAndHoverGuard(t *testing.T) {
	t.Parallel()
	css := sheetCSS(&backToTopStyle)
	mustContainS(t, css, "@media (hover: hover)", "@media (pointer: coarse)", "min-width: var(--spacing-touch-target, 44px);", "min-height: var(--spacing-touch-target, 44px);", "var(--ui-sticky-top, var(--fui-safe-block-start, 0px))", "@media (scripting: none)", "var(--ui-back-to-top-bg,", "var(--ui-back-to-top-fg,", "var(--ui-back-to-top-radius,", "var(--ui-back-to-top-offset,", ".fui-back-to-top--bc", ".fui-back-to-top--labelled")
}

func TestBackToTopBottomCenterShowLabelAndCustomIcon(t *testing.T) {
	t.Parallel()
	customSVG := render.Raw(`<svg viewBox="0 0 24 24" width="18" height="18" aria-hidden="true"><path d="M12 4l6 8h-4v8h-4v-8H6z"/></svg>`)
	out := string(BackToTop(BackToTopConfig{Position: BackToTopBottomCenter, ShowLabel: true, Label: "Top", Icon: customSVG}))
	mustContainS(t, out, "fui-back-to-top--bc", "fui-back-to-top--labelled", `class="fui-back-to-top__label"`, ">Top<", `d="M12 4l6 8h-4v8h-4v-8H6z"`)
	mustNotContainS(t, out, "fui-visually-hidden")
}

func TestBreadcrumbsSeparatorsAreGeneratedContent(t *testing.T) {
	t.Parallel()
	h := string(Breadcrumbs(BreadcrumbsConfig{}, Crumb{Text: "Home", Href: "/"}, Crumb{Text: "Docs", Href: "/docs/"}, Crumb{Text: "Here"}))
	mustNotContainS(t, h, ">/<", "fui-breadcrumbs__sep")
	css := sheetCSS(&breadcrumbsStyle)
	mustContainS(t, css, `.fui-breadcrumbs__item + .fui-breadcrumbs__item::before {`, `content: "/" / "";`, `.fui-breadcrumbs__item:nth-last-child(2)::before { content: none; }`, `a.fui-breadcrumbs__link:hover`, `a.fui-breadcrumbs__link:focus-visible`, `@media (pointer: coarse)`, `var(--spacing-touch-target`)
	mustNotContainS(t, css, "] .fui-breadcrumbs__link:hover")
}

func TestPaletteFieldTriggerDraws(t *testing.T) {
	t.Parallel()
	trigger, _ := CommandPalette(CommandPaletteConfig{
		Name: "admin-palette", RPCPath: "/admin/_palette", FallbackHref: "/admin/search",
		Trigger: PaletteTriggerField, TriggerText: "Search or jump to…",
	})
	h := string(trigger)
	mustContainS(t, h, `href="/admin/search"`, `data-cui-open="admin-palette"`, `data-hui-shortcut-click="Meta+K"`, `data-cui-comp="ui-cmd-palette-trigger"`, `class="fui-cmd-trigger"`, "Search or jump to…", "⌘K")
	mustNotContainS(t, h, "fui-visually-hidden")
}

func TestPaletteDefaultTriggerHidden(t *testing.T) {
	t.Parallel()
	trigger, _ := CommandPalette(CommandPaletteConfig{RPCPath: "/x", FallbackHref: "/docs"})
	mustContain(t, trigger, `class="fui-visually-hidden"`)
}

func TestPaletteUnknownTriggerPanics(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() { CommandPalette(CommandPaletteConfig{RPCPath: "/x", FallbackHref: "/docs", Trigger: "pill"}) })
}

func TestShortcutGlyphs(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{"Meta+K": "⌘K", "Shift+Meta+p": "⇧⌘P", "Ctrl+K": "Ctrl K"} {
		mustEq(t, shortcutGlyphs(in), want)
	}
}

func TestPaletteResultsRows(t *testing.T) {
	t.Parallel()
	h := string(PaletteResults(context.Background(), "admin-palette", []PaletteCommand{{Label: "<b>Ada</b>", Href: "/admin/entities/customers/1", Meta: "Customer"}, {Label: "Evil", Href: "javascript:alert(1)"}}, ""))
	mustContainS(t, h, `<li role="none"><a class="fui-cmd-palette__option"`, `href="/admin/entities/customers/1" id="admin-palette-input-listbox-res-0" role="option" tabindex="-1"`, `id="admin-palette-input-listbox-res-1"`, `data-cui-push-state="/admin/entities/customers/1"`, "&lt;b&gt;Ada&lt;/b&gt;", "Customer")
	mustNotContainS(t, h, "javascript:", "<b>")
}

func TestPaletteResultsEmptyRow(t *testing.T) {
	t.Parallel()
	h := string(PaletteResults(context.Background(), "", nil, "Nothing here"))
	if !strings.Contains(h, `aria-disabled="true"`) || !strings.Contains(h, "Nothing here") {
		t.Fatalf("empty results = %s", h)
	}
	if h := string(PaletteResults(context.Background(), "", nil, "")); !strings.Contains(h, "No matches") {
		t.Fatalf("empty results default = %s", h)
	}
	ctx := makeCtxWithLocale(i18nui.HuiComboboxNoResults, "Aucun résultat")
	h = string(PaletteResults(ctx, "", nil, ""))
	mustContainS(t, h, `aria-disabled="true"`, `id="command-palette-input-listbox-res-0"`, "Aucun résultat")
}

func TestPaletteSheetStylesOptions(t *testing.T) {
	t.Parallel()
	css := sheetCSS(&commandPaletteStyle)
	mustContainS(t, css, ".fui-cmd-palette__option {", ".fui-cmd-palette__option.is-active", ".fui-cmd-palette__option[hidden]")
}

func TestCommandPaletteTrigger(t *testing.T) {
	t.Parallel()
	trigger, _ := CommandPalette(CommandPaletteConfig{RPCPath: "/commands/search", FallbackHref: "/search"})
	out := string(trigger)
	wants := []string{`data-cui-open="command-palette"`, `data-hui-shortcut-click="Meta+K"`, `aria-label="Open command palette"`, `class="fui-visually-hidden"`}
	for _, w := range wants {
		mustContainS(t, out, w)
	}
}

func TestCommandPaletteCustomShortcut(t *testing.T) {
	t.Parallel()
	trigger, _ := CommandPalette(CommandPaletteConfig{RPCPath: "/cmds", Shortcut: "Ctrl+/", FallbackHref: "/search"})
	mustContain(t, trigger, `data-hui-shortcut-click="Ctrl+/"`)
}

func TestCommandPaletteSlotRendersCombobox(t *testing.T) {
	t.Parallel()
	_, b := CommandPalette(CommandPaletteConfig{Name: "cp", RPCPath: "/commands/search", Placeholder: "Search…", DebounceMs: 100, FallbackHref: "/search"})
	d := b.Definition()
	mustTrue(t, d.Role == "dialog", "expected Role=dialog, got %q", d.Role)
	mustTrue(t, d.LabelledBy == "cp-title", "expected LabelledBy=cp-title, got %q", d.LabelledBy)
	mustTrue(t, d.Hidden, "expected Hidden")
	mustTrue(t, d.Backdrop, "expected Backdrop (Modal preset)")
	body := string(d.Slots[0].Component.Render())
	wants := []string{
		`role="combobox"`, `role="listbox"`, `id="cp-input"`, `id="cp-input-listbox"`, `data-cui-rpc="/commands/search"`, `data-cui-rpc-debounce-ms="100"`,
		`data-cui-rpc-signal="cp-results"`, `placeholder="Search…"`, `>Command palette</h2>`, `>Navigate<`, `>Select<`, `>Close<`, `>↑↓<`, `>↵<`, `>Esc<`,
	}
	for _, w := range wants {
		mustContainS(t, body, w)
	}
}

func TestCommandPalettePanicsWithoutRPC(t *testing.T) {
	t.Parallel()
	defer func() {
		if r, _ := recover().(string); !strings.Contains(r, "requires RPCPath or Commands") {
			t.Errorf("panic %q, want the missing RPCPath or Commands named", r)
		}
	}()
	CommandPalette(CommandPaletteConfig{Name: "palette", FallbackHref: "/search"})
}

func TestCommandPaletteExtraAttrsOnRoot(t *testing.T) {
	t.Parallel()
	_, b := CommandPalette(CommandPaletteConfig{RPCPath: "/search", ExtraAttrs: map[string]string{"data-test": "hook"}, FallbackHref: "/search"})
	h := b.Definition().Slots[0].Component.Render()
	root := string(h)[:strings.Index(string(h), ">")+1]
	mustContainS(t, root, `data-test="hook"`)
}

func TestCommandPaletteSlotRootIsBare(t *testing.T) {
	t.Parallel()
	_, b := CommandPalette(CommandPaletteConfig{RPCPath: "/search", FallbackHref: "/search"})
	h := string(b.Definition().Slots[0].Component.Render())
	root := h[:strings.Index(h, ">")+1]
	mustClass(t, root, "cui-slot-bare", "fui-cmd-palette")
}

func TestCommandPaletteCloseControl(t *testing.T) {
	t.Parallel()
	_, b := CommandPalette(CommandPaletteConfig{Name: "cp", RPCPath: "/commands/search", FallbackHref: "/search"})
	h := string(b.Definition().Slots[0].Component.Render())
	mustContainS(t, h, `data-cui-action="close"`, `aria-label="Close"`, `class="fui-cmd-palette__close"`, `type="button"`, `class="fui-icon fui-cmd-palette__close-icon"`)
	mustCount(t, h, `data-cui-action="close"`, 1)
	openTag := func(marker string) string {
		i := strings.Index(h, marker)
		fatalIf(t, i == -1, "marker %q not found in body:\n%s", marker, h)
		start := strings.LastIndex(h[:i], "<")
		end := strings.Index(h[i:], ">")
		fatalIf(t, start == -1 || end == -1, "marker %q is not inside a tag:\n%s", marker, h)
		return h[start : i+end+1]
	}
	mustNotContainS(t, openTag(`fui-cmd-palette__footer`), "aria-hidden")
	mustContainS(t, openTag(`fui-cmd-palette__hints`), "aria-hidden")
}

func TestCommandPaletteFallbackHrefRefusals(t *testing.T) {
	t.Parallel()
	for name, href := range map[string]string{
		"#": "#", "backslash after the leading slash": `/\evil.example`, "backslash anywhere": `/x\evil.example`,
		"cross-origin": "//evil.example/x",
		"scheme":       "javascript:alert(1)",
	} {
		func() {
			defer func() {
				mustTrue(t, recover() != nil, "%s FallbackHref should have been refused", name)
			}()
			CommandPalette(CommandPaletteConfig{RPCPath: "/s", FallbackHref: href})
		}()
	}
}

func TestCommandPaletteCSSPadsTheInputRow(t *testing.T) {
	t.Parallel()
	css := sheetCSS(&commandPaletteStyle)
	mustContainS(t, css, "[data-cui-comp=\"ui-cmd-palette\"] .fui-cmd-palette__combobox:has(> .fui-cmd-palette__input) {", "padding: var(--spacing-md, 8px);", "[data-cui-comp=\"ui-cmd-palette\"] .fui-cmd-palette__input {", "min-block-size: var(--spacing-touch-target, 44px);")
	mustNotContainS(t, css, ".combobox__")
}

func TestCommandPaletteSearchMarksListbox(t *testing.T) {
	t.Parallel()
	cmds := []PaletteCommand{{Label: "Docs", Href: "/docs"}}
	_, b := CommandPalette(CommandPaletteConfig{Commands: cmds, Search: true, FallbackHref: "/docs"})
	h := string(b.Definition().Slots[0].Component.Render())
	i := strings.Index(h, `role="listbox"`)
	fatalIf(t, i < 0, "no listbox:\n%s", h)
	open := h[strings.LastIndex(h[:i], "<"):]
	open = open[:strings.Index(open, ">")]
	mustContainS(t, open, `data-search=""`, `data-search-loading="Loading…"`, `data-search-empty="No matches"`)
	_, b = CommandPalette(CommandPaletteConfig{Commands: cmds, FallbackHref: "/docs"})
	mustNotContainS(t, string(b.Definition().Slots[0].Component.Render()), "data-search")
}

func TestCommandPaletteSearchNeedsCommands(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() { CommandPalette(CommandPaletteConfig{RPCPath: "/s", Search: true, FallbackHref: "/s"}) })
}

func TestCommandPaletteSearchPageMarks(t *testing.T) {
	t.Parallel()
	cmds := []PaletteCommand{{Label: "Docs", Href: "/docs"}}
	_, b := CommandPalette(CommandPaletteConfig{Commands: cmds, Search: true, SearchPage: "/search", FallbackHref: "/search"})
	h := string(b.Definition().Slots[0].Component.Render())
	mustContainS(t, h, `data-search-all="/search"`, `data-search-all-label="See all results for “{{q}}”"`)
	_, b = CommandPalette(CommandPaletteConfig{Commands: cmds, Search: true, FallbackHref: "/docs"})
	mustNotContainS(t, string(b.Definition().Slots[0].Component.Render()), "data-search-all")
}

func TestCommandPaletteSearchPageRefused(t *testing.T) {
	t.Parallel()
	cmds := []PaletteCommand{{Label: "Docs", Href: "/docs"}}
	for _, c := range []struct {
		search bool
		page   string
	}{{false, "/search"}, {true, "search"}, {true, "//evil.example"}, {true, "/s?x=1"}, {true, `/\evil`}, {true, "https://x/y"}} {
		func() {
			defer func() {
				mustTrue(t, recover() != nil, "Search %v SearchPage %q did not panic", c.search, c.page)
			}()
			CommandPalette(CommandPaletteConfig{Commands: cmds, Search: c.search, SearchPage: c.page, FallbackHref: "/docs"})
		}()
	}
}

func TestCommandPaletteSearchRefusesRPCPath(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() {
		CommandPalette(CommandPaletteConfig{Commands: []PaletteCommand{{Label: "Docs", Href: "/docs"}}, Search: true, RPCPath: "/api/search", FallbackHref: "/docs"})
	})
}

func TestCommandPaletteEmptyHTMLFallback(t *testing.T) {
	t.Parallel()
	emptyRow := `<li role="option" aria-disabled="true" class="fui-cmd-palette__option">Type to search…</li>`
	_, b := CommandPalette(CommandPaletteConfig{RPCPath: "/api/search", FallbackHref: "/search", EmptyHTML: emptyRow})
	h := string(b.Definition().Slots[0].Component.Render())
	mustContainS(t, h, emptyRow, `data-cui-rpc="/api/search"`)
	_, withCmds := CommandPalette(CommandPaletteConfig{RPCPath: "/api/search", FallbackHref: "/search", Commands: []PaletteCommand{{Label: "Inbox", Href: "/inbox"}}, EmptyHTML: emptyRow})
	hc := string(withCmds.Definition().Slots[0].Component.Render())
	mustNotContainS(t, hc, "Type to search…")
	mustContainS(t, hc, `data-value="Inbox"`, `data-cui-rpc="/api/search"`)
}

func TestCommandPaletteFuncCommandsWithRPCPath(t *testing.T) {
	t.Parallel()
	type userKey struct{}
	b := CommandPaletteFunc(func(ctx context.Context) CommandPaletteConfig {
		who, _ := ctx.Value(userKey{}).(string)
		if who == "" {
			who = "Guest"
		}
		return CommandPaletteConfig{Name: "hub", RPCPath: "/hub/search", FallbackHref: "/hub", Commands: []PaletteCommand{{Label: who + " home", Href: "/home"}}}
	})
	h := renderBody(t, b, context.WithValue(context.Background(), userKey{}, "Ada"))
	mustContainS(t, h, `data-value="Ada home"`, `data-cui-rpc="/hub/search"`, `data-cui-signal="hub-results"`)
}

func TestCommandPaletteAutoHighlightAndFetchOnFocus(t *testing.T) {
	t.Parallel()
	_, b := CommandPalette(CommandPaletteConfig{RPCPath: "/api/commands", FallbackHref: "/search", AutoHighlight: true, FetchOnFocus: true})
	h := string(b.Definition().Slots[0].Component.Render())
	mustContainS(t, h, `data-hui-combobox-auto-highlight`, `data-hui-combobox-fetch-on-focus`)
	mustPanic(t, func() {
		CommandPalette(CommandPaletteConfig{Commands: []PaletteCommand{{Label: "Home", Href: "/"}}, FetchOnFocus: true, FallbackHref: "/search"})
	})
}

var stepTagRe = regexp.MustCompile(`<(?:a|button)[^>]*aria-label="(?:Previous|Next) record"[^>]*>`)

func TestDrawerBarSteps(t *testing.T) {
	t.Parallel()
	both := string(DrawerBar(DrawerBarConfig{Path: "/r/2", Prev: "/r/1", Next: "/r/3", CopyURL: "http://x/r/2"}))
	tags := stepTagRe.FindAllString(both, -1)
	fatalIf(t, len(tags) != 2, "want two step controls, got %d:\n%s", len(tags), both)
	for i, want := range []string{`href="/r/1"`, `href="/r/3"`} {
		failIf(t, !strings.Contains(tags[i], want) || !strings.Contains(tags[i], "data-cui-intercept-swap"), "step %d = %s, want a swap link with %s", i, tags[i], want)
	}
	path, prev, copyAt := strings.Index(both, "fui-drawer-bar__path"), strings.Index(both, tags[0]), strings.Index(both, `aria-label="Copy link"`)
	failIf(t, !(path < prev && prev < copyAt), "steps sit at %d, want after the path (%d) and before copy (%d)", prev, path, copyAt)
	last := string(DrawerBar(DrawerBarConfig{Path: "/r/3", Prev: "/r/2"}))
	tags = stepTagRe.FindAllString(last, -1)
	fatalIf(t, len(tags) != 2 || !strings.HasPrefix(tags[1], "<button") || !strings.Contains(tags[1], "disabled") || strings.Contains(tags[1], "href="), "the last record's Next must be a disabled button: %v", tags)
	if none := string(DrawerBar(DrawerBarConfig{Path: "/r/1"})); stepTagRe.MatchString(none) || strings.Contains(none, "data-cui-intercept-swap") {
		t.Errorf("a bar with no neighbours drew step controls:\n%s", none)
	}
}

func TestDrawerBarOpenPageUsesExternalLinkIcon(t *testing.T) {
	t.Parallel()
	mustContain(t, DrawerBar(DrawerBarConfig{Path: "/r/1", PageURL: "/r/1"}), `data-cui-intercept-page=""`, `M18 13v6a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V8a2 2 0 0 1 2-2h6`)
}

func TestDropdownIsADismissablePopup(t *testing.T) {
	t.Parallel()
	out := string(Dropdown(DropdownConfig{ID: "f", Label: "Filters", Icon: "filter", Count: 2, Align: DropdownEnd, Content: render.HTML(`<input name="q" aria-label="q">`)}))
	mustContainS(t, out, `data-cui-comp="ui-dropdown"`, `data-hui-disclosure-dismiss`, `fui-dropmenu fui-dropmenu--end`, `<span class="fui-dropmenu__label" data-cui-internal="">Filters</span>`, `<span class="fui-dropmenu__count" data-cui-internal="">2</span>`, `<input name="q" aria-label="q">`, `<svg`)
	mustNotContainS(t, out, " open")
}

func TestDropdownDefaults(t *testing.T) {
	t.Parallel()
	out := string(Dropdown(DropdownConfig{Label: "Save view", Content: render.Text("x")}))
	mustNotContainS(t, out, "fui-dropmenu__count")
	mustContainS(t, out, "fui-dropmenu--start")
}

func TestDropdownOwnsOpenAndClass(t *testing.T) {
	t.Parallel()
	out := string(Dropdown(DropdownConfig{Label: "x", Content: render.Text("y"), Class: "mine", ExtraAttrs: html.Attrs{"open": "", "class": "theirs", "data-test": "d"}}))
	mustNotContainS(t, out, "theirs", " open")
	mustContainS(t, out, "fui-dropmenu--start mine", `data-test="d"`)
}

func TestDropdownRefusals(t *testing.T) {
	t.Parallel()
	for name, cfg := range map[string]DropdownConfig{
		"no label":     {Content: render.Text("x")},
		"no content":   {Label: "x"},
		"bad align":    {Label: "x", Content: render.Text("y"), Align: "middle"},
		"unknown icon": {Label: "x", Content: render.Text("y"), Icon: "no-such-icon"},
	} {
		t.Run(name, func(t *testing.T) {
			mustPanic(t, func() { Dropdown(cfg) })
		})
	}
}

func TestDropdownCSSFloatsInsideTheViewport(t *testing.T) {
	t.Parallel()
	css := dropdownStyle.Entry().CSSFor(style.DefaultTheme())
	mustContainS(t, css, "position: absolute", "z-index: var(--z-dropdown, 100)", "calc(100vi - var(--spacing-2xl, 32px))", "prefers-reduced-motion", "@media (hover: hover)", "block-size: max-content", ".fui-dropmenu__panel[popover]::backdrop")
}

func TestListToolbarIconsRegistered(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"filter", "columns", "bookmark", "arrow-up", "arrow-down", "chevrons-up-down", "download"} {
		mustTrue(t, IconRegistered(name), "icon %q is not registered", name)
	}
}

func TestGlobalSearchRequiresAllCoreFields(t *testing.T) {
	t.Parallel()
	cases := []GlobalSearchConfig{
		{Name: "q", Label: "Search", RPCPath: "/s", SignalName: "search", NoScriptAction: "/search"}, // no ID
		{ID: "s", Label: "Search", RPCPath: "/s", SignalName: "search", NoScriptAction: "/search"},   // no Name
		{ID: "s", Name: "q", RPCPath: "/s", SignalName: "search", NoScriptAction: "/search"},         // no Label
		{ID: "s", Name: "q", Label: "Search", SignalName: "search", NoScriptAction: "/search"},       // no RPCPath
		{ID: "s", Name: "q", Label: "Search", RPCPath: "/s", NoScriptAction: "/search"},              // no SignalName
		{ID: "s", Name: "q", Label: "Search", RPCPath: "/s", SignalName: "x"},                        // no NoScriptAction
	}
	for _, c := range cases {
		func() {
			mustPanic(t, func() { GlobalSearch(c) })
		}()
	}
}

func TestGlobalSearchEmitsCombobox(t *testing.T) {
	t.Parallel()
	h := string(GlobalSearch(GlobalSearchConfig{
		ID: "global-search", Name: "q",
		Label: "Search the site", RPCPath: "/api/search",
		SignalName: "search-results", NoScriptAction: "/search",
	}))
	mustContainS(t, h, `<form action="/search" class="fui-global-search__field" method="GET" role="none" data-cui-internal="">`, `id="global-search"`, `data-cui-rpc="/api/search"`)
}

func TestGlobalSearchShortcutDefaultsToSlash(t *testing.T) {
	t.Parallel()
	h := string(GlobalSearch(GlobalSearchConfig{ID: "s", Name: "q", Label: "Search", RPCPath: "/s", SignalName: "x", NoScriptAction: "/s"}))
	mustContainS(t, h, `data-hui-shortcut-focus="/"`, `data-hui-shortcut-target="#s"`)
}

func TestGlobalSearchShortcutDisabled(t *testing.T) {
	t.Parallel()
	mustNotContain(t, GlobalSearch(GlobalSearchConfig{ID: "s", Name: "q", Label: "Search", RPCPath: "/s", SignalName: "x", NoScriptAction: "/s", Shortcut: " "}), "data-hui-shortcut-focus")
}

func TestGlobalSearchShortcutChordCustom(t *testing.T) {
	t.Parallel()
	h := string(GlobalSearch(GlobalSearchConfig{ID: "s", Name: "q", Label: "Search", RPCPath: "/s", SignalName: "x", NoScriptAction: "/s", Shortcut: "k"}))
	mustContainS(t, h, `data-hui-shortcut-focus="k"`)
}

func TestGlobalSearchStickyClass(t *testing.T) {
	t.Parallel()
	mustContain(t, GlobalSearch(GlobalSearchConfig{ID: "s", Name: "q", Label: "Search", RPCPath: "/s", SignalName: "x", NoScriptAction: "/s", Sticky: true}), "fui-global-search--sticky")
}

func TestGlobalSearchExtraAttrsOnRoot(t *testing.T) {
	t.Parallel()
	h := GlobalSearch(GlobalSearchConfig{
		ID: "s", Name: "q", Label: "Search", RPCPath: "/s", SignalName: "sig", NoScriptAction: "/s",
		ExtraAttrs: map[string]string{"data-test": "hook"},
	})
	root := string(h)[:strings.Index(string(h), ">")+1]
	mustContainS(t, root, `data-test="hook"`)
}

func TestGlobalSearchRowsFollowsIDAndClasses(t *testing.T) {
	t.Parallel()
	cfg := GlobalSearchConfig{ID: "catalog-lookup", Name: "q", Label: "Search", RPCPath: "/s", SignalName: "sig", NoScriptAction: "/search"}
	opts := []ComboboxOption{{Label: "DatePicker", Meta: "Dates", Href: "/components/datepicker"}, {Label: "No results", Disabled: true}}
	got := string(cfg.Rows(opts))
	mustTrue(t, got == string(GlobalSearchRows(cfg.ID, opts)), "cfg.Rows and GlobalSearchRows diverged:\n%s", got)
	mustContainS(t, got, `id="catalog-lookup-listbox-opt-0"`, `class="fui-global-search__option"`, `class="fui-global-search__option-label"`, `class="fui-global-search__option-meta"`, `href="/components/datepicker"`, `aria-disabled="true"`)
}

func TestGlobalSearchRowsRequiresID(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() { GlobalSearchRows("", nil) })
}

var testPathLocales = i18n.PathLocales{Default: "en", Prefixed: []string{"es", "fr"}}

func languageMenuCtx(tag, target string) context.Context {
	ctx := i18n.WithPathLocale(context.Background(), testPathLocales, tag)
	return app.WithRequest(ctx, httptest.NewRequest("GET", target, nil))
}

func TestLanguageMenuLinksThisPage(t *testing.T) {
	t.Parallel()
	out := string(LanguageMenu(LanguageMenuConfig{Ctx: languageMenuCtx("es", "/pricing?plan=pro")}))
	mustContainS(t, out, `href="/pricing?plan=pro"`, `href="/es/pricing?plan=pro"`, `href="/fr/pricing?plan=pro"`, `hreflang="en"`, `hreflang="es"`, `hreflang="fr"`, `rel="alternate"`, ">English<", ">Español<", ">Français<")
}

func TestLanguageMenuKeepsEscapedPath(t *testing.T) {
	t.Parallel()
	mustContain(t, LanguageMenu(LanguageMenuConfig{Ctx: languageMenuCtx("es", "/docs/a%3Fb?x=1")}), `href="/fr/docs/a%3Fb?x=1"`)
}

func TestLanguageMenuChecksCurrent(t *testing.T) {
	t.Parallel()
	out := string(LanguageMenu(LanguageMenuConfig{Ctx: languageMenuCtx("es", "/about")}))
	at := strings.Index(out, `href="/es/about"`)
	row := out[strings.LastIndex(out[:at], "<a "):]
	row = row[:strings.Index(row, ">")]
	mustContainS(t, row, `aria-checked="true"`)
	if strings.Count(out, `aria-checked="true"`) != 1 {
		t.Fatalf("want one checked row:\n%s", out)
	}
}

func TestLanguageMenuTriggerNamesBoth(t *testing.T) {
	t.Parallel()
	out := string(LanguageMenu(LanguageMenuConfig{Ctx: languageMenuCtx("fr", "/")}))
	summary := out[strings.Index(out, "<summary"):strings.Index(out, "</summary>")]
	mustContainS(t, summary, ">Language<", `lang="fr"`, ">Français<")
	mustContainS(t, out, `href="/fr"`)
}

func TestLanguageMenuStripsUnroutedPrefix(t *testing.T) {
	t.Parallel()
	out := string(LanguageMenu(LanguageMenuConfig{Ctx: languageMenuCtx("es", "/es/about")}))
	if !strings.Contains(out, `href="/fr/about"`) || strings.Contains(out, "/es/es/") {
		t.Fatalf("prefix kept:\n%s", out)
	}
}

func TestLanguageMenuNamesOverride(t *testing.T) {
	t.Parallel()
	out := string(LanguageMenu(LanguageMenuConfig{Ctx: languageMenuCtx("en", "/"), Names: map[string]string{"es": "Castellano"}}))
	fatalIf(t, !strings.Contains(out, ">Castellano<") || strings.Contains(out, ">Español<"), "Names not applied:\n%s", out)
}

func TestLanguageMenuEmptyWithoutPrefixes(t *testing.T) {
	t.Parallel()
	ctx := app.WithRequest(context.Background(), httptest.NewRequest("GET", "/", nil))
	if out := LanguageMenu(LanguageMenuConfig{Ctx: ctx}); out != "" {
		t.Fatalf("want nothing without path locales, got %s", out)
	}
	if out := LanguageMenu(LanguageMenuConfig{}); out != "" {
		t.Fatalf("want nothing with no ctx, got %s", out)
	}
}

func TestLinkRequiresHref(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() { Link(LinkConfig{Text: "Go"}) })
}

func TestLinkRequiresText(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() { Link(LinkConfig{Href: "/"}) })
}

func TestLinkInlineEmitsBaseClassOnly(t *testing.T) {
	t.Parallel()
	h := string(Link(LinkConfig{Href: "/x", Text: "Edit"}))
	mustContainS(t, h, `class="fui-link"`)
	mustNotContainS(t, h, `class="fui-link fui-link--action"`, `class="fui-link fui-link--muted"`)
}

func TestLinkActionEmitsActionModifier(t *testing.T) {
	t.Parallel()
	mustContain(t, Link(LinkConfig{Href: "/x", Text: "Edit", Variant: LinkAction}), `class="fui-link fui-link--action"`)
}

func TestLinkMutedEmitsMutedModifier(t *testing.T) {
	t.Parallel()
	mustContain(t, Link(LinkConfig{Href: "/x", Text: "Edit", Variant: LinkMuted}), `class="fui-link fui-link--muted"`)
}

func TestLinkTitleEmitsTitleModifier(t *testing.T) {
	t.Parallel()
	mustContain(t, Link(LinkConfig{Href: "/x", Text: "INV-1", Variant: LinkTitle}), `class="fui-link fui-link--title"`)
}

func TestLinkRejectsUnknownVariant(t *testing.T) {
	t.Parallel()
	defer func() {
		r := recover()
		fatalIf(t, r == nil, "Link with unknown Variant should panic")
		msg, _ := r.(string)
		mustContainS(t, msg, "bogus")
	}()
	Link(LinkConfig{Href: "/x", Text: "y", Variant: LinkVariant("bogus")})
}

func TestLinkEmitsAnchorAndHref(t *testing.T) {
	t.Parallel()
	mustContain(t, Link(LinkConfig{Href: "/customers/42", Text: "Edit"}), `<a `, `href="/customers/42"`, ">Edit<")
}

func TestLinkActionEmitsCompMarker(t *testing.T) {
	t.Parallel()
	mustContain(t, Link(LinkConfig{Href: "/x", Text: "y", Variant: LinkAction}), `data-cui-comp="ui-link"`)
}

func TestLinkExtraAttrsCarriesWiring(t *testing.T) {
	t.Parallel()
	h := Link(LinkConfig{Href: "/m/mod/act", Text: "Act", ExtraAttrs: map[string]string{"data-cui-rpc": "/m/mod/act"}})
	root := rootOpeningTag(t, string(h))
	mustContainS(t, root, `data-cui-rpc="/m/mod/act"`)
}

func TestLinkExtraAttrsCannotOverrideOwned(t *testing.T) {
	t.Parallel()
	h := Link(LinkConfig{Href: "/real", Text: "Edit", ExtraAttrs: map[string]string{"data-test": "hook", "href": "javascript:alert(1)", "Class": "evil", "onclick": "evil()"}})
	root := string(h)[:strings.Index(string(h), ">")+1]
	mustContainS(t, root, `data-test="hook"`, `href="/real"`)
	mustNotContainS(t, root, "evil", "javascript:")
}

func TestLinkExternalSetsBlankAndNoopenerAndOwnsTargetRel(t *testing.T) {
	t.Parallel()
	h := string(Link(LinkConfig{
		Href: "https://pkg.go.dev/github.com/DonaldMurillo/gofastr/framework/ui", Text: "Package docs", External: true,
		ExtraAttrs: map[string]string{"target": "_self", "rel": "opener"},
	}))
	root := rootOpeningTag(t, h)
	mustContainS(t, root, `target="_blank"`, `rel="noopener noreferrer"`)
	mustNotContainS(t, root, "_self", `"opener"`)
}

func TestMenuCSSHidesClosedPanel(t *testing.T) {
	t.Parallel()
	css := menuCSS(style.Theme{})
	mustContainS(t, css, `details[data-cui-comp="ui-menu"]:not([open]) .fui-menu__panel { display: none; }`)
}

func TestMenuCSSPopoverFlexColumnAndMaxContentBlockSize(t *testing.T) {
	t.Parallel()
	css := flatCSS(menuCSS(style.Theme{}))
	mustContainS(t, css, "display: flex; flex-direction: column;", "block-size: max-content;", "@media (hover: hover)")
	if !strings.Contains(css, "@media "+style.BelowMD(style.Theme{})) || !strings.Contains(css, "details.fui-menu__sub > .fui-menu__panel { position: static;") {
		t.Fatal("menuCSS must expand nested submenus inline below md so phones never clip side flyouts off-screen")
	}
	mustContainS(t, css, ".fui-menu__panel[popover]::backdrop { display: none;")
}

func TestMenuIconOnlyTrigger(t *testing.T) {
	t.Parallel()
	h := string(Menu(MenuConfig{Label: "Actions for INV-1", IconOnly: true, Items: []MenuItem{{Label: "Open", Href: "/i/1"}}}))
	mustContainS(t, h, `fui-menu__trigger fui-menu__trigger--icon`, `<span class="fui-visually-hidden" data-cui-internal="">Actions for INV-1</span>`, `<circle cx="5" cy="12" r="1"`)
	mustNotContainS(t, h, "▾")
}

func TestMenuDoAndCopyRows(t *testing.T) {
	t.Parallel()
	del := interactive.Delete("/api/notes/n1").
		WithConfirm("Delete this note?").
		OnSuccess(interactive.Navigate("/notes")).
		OnErrorToast("Could not delete")
	h := string(Menu(MenuConfig{Label: "Row", Items: []MenuItem{{Label: "Copy link", Copy: &MenuCopy{Target: "u-1", Toast: "Link copied"}}, {Label: "Delete", Danger: true, Do: &del}}}))
	mustContainS(t, h, `data-cui-rpc="/api/notes/n1"`, `data-cui-rpc-method="DELETE"`, `data-cui-confirm="Delete this note?"`, `data-cui-rpc-error-toast="Could not delete"`, `data-hui-copy-target="u-1"`, `fui-menu__item--danger`)
	mustContainS(t, h, `data-cui-rpc-navigate="/notes"`)
}

func TestMenuTriggerCSSHidesClosedPanel(t *testing.T) {
	t.Parallel()
	css := menuCSS(style.Theme{})
	mustContainS(t, css, `[data-cui-comp="ui-menu"] > details[data-hui-menu]:not([open]) .fui-menu__panel { display: none; }`)
}

func TestMenuTriggerCSSWrapperIsBoxless(t *testing.T) {
	t.Parallel()
	css := menuCSS(style.Theme{})
	mustContainS(t, css, `[data-cui-comp="ui-menu"] > [data-hui-menu-trigger] { display: contents; }`)
}

func TestPaginationClassMapKeepsTheSheetsNames(t *testing.T) {
	t.Parallel()
	h := string(Pagination(PaginationConfig{Page: 5, Pages: 12}))
	mustContainS(t, h, `<div class="pagination" data-cui-internal="">`, `class="pagination-gap"`)
	mustNotContainS(t, h, "<nav class=")
	mustCount(t, h, "<a class=", 0)
	mustContainS(t, h, `data-cui-comp="ui-pagination"`)
}

func TestPaginationLabelsResolveThroughI18n(t *testing.T) {
	swapDefault(t, i18nui.PaginationLabel, "PROBE-PAG")
	swapDefault(t, i18nui.PaginationPrevious, "PROBE-PREV")
	swapDefault(t, i18nui.PaginationNext, "PROBE-NEXT")
	h := string(Pagination(PaginationConfig{Page: 2, Pages: 3}))
	mustContainS(t, h, `aria-label="PROBE-PAG"`, ">PROBE-PREV</a>", ">PROBE-NEXT</a>")
	h2 := string(Pagination(PaginationConfig{Page: 2, Pages: 3, PrevLabel: "Earlier"}))
	failIf(t, !strings.Contains(h2, ">Earlier</a>") || strings.Contains(h2, ">PROBE-PREV</a>"), "PrevLabel did not win over the resolved word:\n%s", h2)
}

func TestPaginationExtrasAreSanitised(t *testing.T) {
	t.Parallel()
	h := string(Pagination(PaginationConfig{Page: 1, Pages: 2, ExtraAttrs: map[string]string{"data-cui-rpc": "/evil", "data-hui-page": "9", "id": "x", "data-testid": "pager"}}))
	mustNotContainS(t, h, "/evil", `data-hui-page="9"`, `id="x"`)
	mustContainS(t, h, `data-testid="pager"`)
}

func TestPaginationClassAppendsToTheList(t *testing.T) {
	t.Parallel()
	mustContain(t, Pagination(PaginationConfig{Page: 1, Pages: 2, Class: "tight"}), `class="pagination tight"`)
}

func TestPaginationTypedPropsAndIslandPosture(t *testing.T) {
	t.Parallel()
	h := string(Pagination(PaginationConfig{Page: 3, Pages: 9, Path: "/apps", Query: url.Values{"q": {"x"}, "p": {"7"}}}))
	mustNotContainS(t, h, "p=7")
	mustContainS(t, h, `href="/apps?p=2&amp;q=x"`)
	mustNotContainS(t, h, "data-cui-rpc", "data-hui-page")
	isled := string(Pagination(PaginationConfig{Page: 1, Pages: 2, Path: "/apps", Island: headless.Island{Endpoint: "/island/apps", Signal: "apps"}}))
	mustContainS(t, isled, `data-cui-rpc="/island/apps?p=2"`, `data-cui-push-state="/apps?p=2"`, `data-hui-page="2"`, `href="/apps?p=2"`)
}

func TestDataTableSharesItsIslandWithThePager(t *testing.T) {
	t.Parallel()
	h := string(DataTableRows(DataTableConfig{Island: headless.Island{Endpoint: "/island/rows", Signal: "rows"}, Pagination: &PaginationConfig{Pages: 2, Page: 1}}, []Column{{Key: "name", Header: "Name", Sortable: true}}, []Row{{Cells: map[string]render.HTML{"name": render.Text("a")}}}))
	mustContainS(t, h, `data-cui-rpc="/island/rows?p=2"`, `data-hui-table-signal="rows"`)
}

func TestPaletteTriggerRequestLocale(t *testing.T) {
	french := frenchWords(map[i18n.Phrase]string{
		i18nui.CommandPaletteOpen:        "Ouvrir les commandes",
		i18nui.CommandPalettePlaceholder: "Rechercher une commande",
		i18nui.CommandPaletteTitle:       "Commandes",
	})
	for _, variant := range []PaletteTrigger{PaletteTriggerHidden, PaletteTriggerField} {
		cfg := CommandPaletteConfig{Name: "commands", FallbackHref: "/search", RPCPath: "/commands", Trigger: variant, Ctx: french}
		mountedTrigger, body := CommandPalette(cfg)
		if got := CommandPaletteTrigger(french, cfg); got != mountedTrigger {
			t.Fatal("constructor and request renderer disagree for the same context")
		}
		for _, request := range []struct {
			ctx                       context.Context
			label, placeholder, title string
		}{
			{context.Background(), "Open command palette", "Type a command or search…", "Command palette"},
			{french, "Ouvrir les commandes", "Rechercher une commande", "Commandes"},
			{nil, "Open command palette", "Type a command or search…", "Command palette"},
		} {
			trigger := string(CommandPaletteTrigger(request.ctx, cfg))
			mustContainS(t, trigger, `aria-label="`+request.label+`"`, `data-cui-open="commands"`, `data-hui-shortcut-click="Meta+K"`)
			visible := request.label
			if variant == PaletteTriggerField {
				visible = request.placeholder
			}
			mustContainS(t, trigger, ">"+visible+"<")
			if rendered := renderBody(t, body, request.ctx); !strings.Contains(rendered, request.title) || !strings.Contains(rendered, request.placeholder) {
				t.Errorf("one mounted body lost its request locale: %s", rendered)
			}
		}
	}
}

func TestPaletteTriggerKeepsOverrides(t *testing.T) {
	t.Parallel()
	ctx := frenchWords(map[i18n.Phrase]string{i18nui.CommandPalettePlaceholder: "Rechercher"})
	cfg := CommandPaletteConfig{FallbackHref: "/search", RPCPath: "/commands", Trigger: PaletteTriggerField,
		TriggerLabel: "Find & open", TriggerText: "Search my workspace", Placeholder: "Find a page", Shortcut: "Alt+P"}
	trigger := string(CommandPaletteTrigger(ctx, cfg))
	mustContainS(t, trigger, `aria-label="Find &amp; open"`, ">Search my workspace<", `data-hui-shortcut-click="Alt+P"`)
	cfg.TriggerText = ""
	mustContainS(t, string(CommandPaletteTrigger(ctx, cfg)), ">Find a page<")
}

func TestProgressStepsRequiresAtLeastOneStep(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() { ProgressSteps(ProgressStepsConfig{}) })
}

func TestProgressStepsRendersOLWithNav(t *testing.T) {
	t.Parallel()
	mustContain(t, ProgressSteps(ProgressStepsConfig{Steps: []ProgressStep{{Label: "A"}, {Label: "B"}}}), "<nav", "<ol", `aria-label="Progress"`)
}

func TestProgressStepsCurrentEmitsAriaCurrent(t *testing.T) {
	t.Parallel()
	h := string(ProgressSteps(ProgressStepsConfig{Steps: []ProgressStep{{Label: "Done", Status: ProgressStepComplete}, {Label: "Now", Status: ProgressStepCurrent}, {Label: "Later"}}}))
	mustContainS(t, h, `aria-current="step"`, `data-state="current"`, `data-state="done"`)
}

func TestProgressStepsCompleteWithHrefIsLink(t *testing.T) {
	t.Parallel()
	h := string(ProgressSteps(ProgressStepsConfig{Steps: []ProgressStep{{Label: "Done", Status: ProgressStepComplete, Href: "/back"}, {Label: "Now", Status: ProgressStepCurrent}}}))
	mustContainS(t, h, `href="/back"`)
}

func TestProgressStepsLinksCompleteAndNextStepOnly(t *testing.T) {
	t.Parallel()
	h := string(ProgressSteps(ProgressStepsConfig{
		Steps: []ProgressStep{
			{Label: "Done", Status: ProgressStepComplete, Href: "/back"},
			{Label: "Now", Status: ProgressStepCurrent, Href: "/current"},
			{Label: "Next", Href: "/next"},
			{Label: "Later", Href: "/later"},
		},
	}))
	mustContainS(t, h, `href="/back"`, `href="/next"`)
	mustNotContainS(t, h, `href="/current"`, `href="/later"`)
	mustCount(t, h, "<a ", 2)
}

func TestProgressStepsVerticalOrientation(t *testing.T) {
	t.Parallel()
	mustContain(t, ProgressSteps(ProgressStepsConfig{Orientation: ProgressStepsVertical, Steps: []ProgressStep{{Label: "A"}}}), "fui-progress-steps--vertical")
}

func TestProgressStepsRejectsUnknownStatus(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() {
		ProgressSteps(ProgressStepsConfig{Steps: []ProgressStep{{Label: "x", Status: ProgressStepStatus("bogus")}}})
	})
}

func TestProgressStepsExtraAttrsCannotOverrideOwned(t *testing.T) {
	t.Parallel()
	h := string(ProgressSteps(ProgressStepsConfig{
		Label: "Checkout", Class: "mine",
		Steps:      []ProgressStep{{Label: "A"}},
		ExtraAttrs: map[string]string{"data-test": "hook", "aria-label": "evil", "Class": "evil", "data-cui-comp": "spoof"},
	}))
	root := h[:strings.Index(h, ">")+1]
	mustNotContainS(t, root, "evil", "spoof")
	mustContainS(t, root, `data-test="hook"`, `aria-label="Checkout"`, `class="fui-progress-steps mine"`)
}

func TestProgressStepsVerticalConnectorGeometry(t *testing.T) {
	t.Parallel()
	css := sheetCSS(&progressStepsStyle)
	i := strings.Index(css, ".fui-progress-steps--vertical .fui-progress-steps__item:not(:last-child)::after")
	fatalIf(t, i < 0, "the vertical connector rule is gone:\n%s", css)
	rule := css[i:]
	rule = rule[:strings.Index(rule, "}")]
	mustContainS(t, rule, "inset-inline-start: calc(var(--ui-progress-steps-marker-size, 28px) / 2 - var(--stroke-thick, 2px) / 2)", "top: calc(var(--ui-progress-steps-marker-size, 28px) / 2)", "bottom: calc(-1 * var(--spacing-md, 8px) - var(--ui-progress-steps-marker-size, 28px) / 2)", "width: var(--stroke-thick, 2px)")
}

func TestProgressStepsUpcomingBeforeCurrentIsTodo(t *testing.T) {
	t.Parallel()
	h := string(ProgressSteps(ProgressStepsConfig{Steps: []ProgressStep{{Label: "Skipped"}, {Label: "Now", Status: ProgressStepCurrent}}}))
	first := h[:strings.Index(h, "Now")]
	if !strings.Contains(first, `data-state="todo"`) || strings.Contains(first, `data-state="done"`) || strings.Contains(first, "✓") {
		t.Errorf("the upcoming step before the current one rendered as done:\n%s", first)
	}
}

func TestSearchCountFollowsLocale(t *testing.T) {
	t.Parallel()
	fr := i18n.WithContext(context.Background(), i18n.Locale{Tag: "fr"})
	cfg := searchFixture()
	cfg.Ctx, cfg.Total = fr, 1234
	out := string(SearchResults(cfg))
	if want := i18n.Number(fr, 1234); !strings.Contains(out, want+" ") {
		t.Errorf("want the count written %q in\n%s", want, out)
	}
	mustNotContainS(t, out, "1234 ")
}

func searchFixture() SearchResultsConfig {
	return SearchResultsConfig{
		Action: "/search", Query: "form", Total: 1, Page: 1, PerPage: 20,
		Results: []SearchResult{{
			URL: "/docs/forms", Title: "Forms <b>", Group: "Docs",
			Excerpt: []SearchSegment{{Text: "Build a "}, {Text: "form", Hit: true}},
			Sections: []SearchSection{{URL: "/docs/forms#validation", Heading: "Validation",
				Excerpt: []SearchSegment{{Text: "a "}, {Text: "form", Hit: true}, {Text: " field"}}}},
		}},
	}
}

func TestSearchResultsRendersLinks(t *testing.T) {
	t.Parallel()
	out := string(SearchResults(searchFixture()))
	mustContainS(t, out, `<search class="fui-search__landmark" data-cui-comp="ui-search-input" data-cui-internal=""><form action="/search" class="fui-search__form" data-cui-internal="" method="GET">`, `value="form"`, `href="/docs/forms"`, `Forms &lt;b&gt;`, `href="/docs/forms#validation"`, `Build a <mark>form</mark>`, `1 result for “form”`, `data-search-page="/search"`, `data-search-page-query="form"`, `data-search-page-list`, `data-search-page-status`, `autocapitalize="none"`, `autocorrect="off"`, `spellcheck="false"`)
	mustNotContainS(t, out, "data-search-page-pager")
}

func TestSearchResultsStatusWords(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		q     string
		total int
		want  string
	}{
		{"form", 0, "No pages match “form”"},
		{"form", 1, "1 result for “form”"},
		{"form", 12, "12 results for “form”"},
		{"  ", 3, ""},
	} {
		cfg := SearchResultsConfig{Action: "/search", Query: c.q, Total: c.total}
		out := string(SearchResults(cfg))
		i := strings.Index(out, "data-search-page-status")
		j := strings.Index(out[i:], ">")
		k := strings.Index(out[i+j:], "</p>")
		mustEq(t, out[i+j+1:i+j+k], c.want)
	}
}

func TestSearchResultsPaginates(t *testing.T) {
	t.Parallel()
	cfg := searchFixture()
	cfg.Total, cfg.PerPage, cfg.Page = 45, 20, 2
	mustContain(t, SearchResults(cfg), "data-search-page-pager", `href="/search?page=3&amp;q=form"`)
}

func TestSearchResultsHugeTotal(t *testing.T) {
	t.Parallel()
	cfg := searchFixture()
	cfg.Total, cfg.PerPage, cfg.Page = math.MaxInt, 20, 2
	if out := string(SearchResults(cfg)); !strings.Contains(out, "data-search-page-pager") {
		t.Fatal("no pagination for the largest total")
	}
}

func TestSearchResultsCleansHrefs(t *testing.T) {
	t.Parallel()
	cfg := searchFixture()
	cfg.Results[0].URL = "javascript:alert(1)"
	cfg.Results[0].Sections[0].URL = "data:text/html,x"
	mustNotContain(t, SearchResults(cfg), "javascript:", "data:text")
}

func TestSearchResultsKeepsHooks(t *testing.T) {
	t.Parallel()
	cfg := searchFixture()
	cfg.ExtraAttrs = map[string]string{"data-test": "x", "data-search-page-query": "evil", "DATA-SEARCH-PAGE": "/evil"}
	out := string(SearchResults(cfg))
	mustContainS(t, out, `data-test="x"`)
	mustNotContainS(t, out, "evil")
}

func TestSearchResultsRequiresAction(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() { SearchResults(SearchResultsConfig{}) })
}

func TestShortcutTriggerRequestLocale(t *testing.T) {
	t.Parallel()
	french := frenchWords(map[i18n.Phrase]string{i18nui.ShortcutSheetTitle: "Raccourcis clavier"})
	for _, visible := range []bool{false, true} {
		cfg := ShortcutSheetConfig{Name: "keys", Shortcut: "Alt+H", FallbackHref: "/keys",
			Items: []ShortcutItem{{Chord: "/", Label: "Search"}}, TriggerVisible: visible, Ctx: french}
		mountedTrigger, body := ShortcutSheet(cfg)
		if got := ShortcutSheetTrigger(french, cfg); got != mountedTrigger {
			t.Fatal("constructor and request renderer disagree for the same context")
		}
		for _, request := range []struct {
			ctx   context.Context
			label string
		}{
			{context.Background(), "Keyboard shortcuts"},
			{french, "Raccourcis clavier"},
			{nil, "Keyboard shortcuts"},
		} {
			trigger := string(ShortcutSheetTrigger(request.ctx, cfg))
			mustContainS(t, trigger, `aria-label="`+request.label+`"`, ">"+request.label+"<", `data-cui-open="keys"`, `data-hui-shortcut-click="Alt+H"`, `href="/keys"`)
			if rendered := renderBody(t, body, request.ctx); !strings.Contains(rendered, ">"+request.label+"<") {
				t.Errorf("one mounted body lost its request title: %s", rendered)
			}
		}
	}
}

func TestShortcutTriggerKeepsCallerLabel(t *testing.T) {
	t.Parallel()
	cfg := ShortcutSheetConfig{FallbackHref: "/keys", TriggerLabel: "Help & keys", TriggerVisible: true, Items: []ShortcutItem{{Chord: "/", Label: "Search"}}}
	ctx := frenchWords(map[i18n.Phrase]string{i18nui.ShortcutSheetTitle: "Raccourcis clavier"})
	trigger := string(ShortcutSheetTrigger(ctx, cfg))
	mustContainS(t, trigger, `aria-label="Help &amp; keys"`, ">Help &amp; keys<")
	_, body := ShortcutSheet(cfg)
	mustContainS(t, renderBody(t, body, ctx), ">Help &amp; keys<")
}

func TestShortcutHintModK(t *testing.T) {
	t.Parallel()
	out := string(ShortcutHint(ShortcutHintConfig{Chord: "Mod+K"}))
	wants := []string{
		`<kbd `, `fui-shortcut-hint__key--mod`, `fui-shortcut-hint__mod-mac`, `fui-shortcut-hint__mod-other`, `>⌘<`, `>Ctrl<`, `>K<`, `aria-hidden="true"`,
		`Shortcut: Mod-K`,
	}
	for _, w := range wants {
		mustContainS(t, out, w)
	}
}

func TestShortcutHintSlashAndEsc(t *testing.T) {
	t.Parallel()
	cases := map[string]string{"/": `>/<`, "Esc": `>Esc<`, "Enter": `>↵<`, "Tab": `>Tab<`, "Up": `>↑<`}
	for chord, want := range cases {
		out := string(ShortcutHint(ShortcutHintConfig{Chord: chord}))
		mustContainS(t, out, want)
	}
}

func TestShortcutHintShiftAlt(t *testing.T) {
	t.Parallel()
	mustContain(t, ShortcutHint(ShortcutHintConfig{Chord: "Mod+Shift+Alt+P"}), `>⇧<`, `fui-shortcut-hint__key--alt`, `>⌥<`, `>Alt<`, `>P<`, "Shortcut: Mod-Shift-Alt-P")
}

func TestShortcutHintCustomSRLabel(t *testing.T) {
	t.Parallel()
	mustContain(t, ShortcutHint(ShortcutHintConfig{Chord: "Mod+K", SROnlyLabel: "Open command palette"}), "Shortcut: Open command palette")
}

func TestShortcutHintPanicsOnEmptyChord(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() { ShortcutHint(ShortcutHintConfig{}) })
}

func TestShortcutHintExtraAttrsOnRoot(t *testing.T) {
	t.Parallel()
	h := ShortcutHint(ShortcutHintConfig{Chord: "Mod+K", ExtraAttrs: map[string]string{"data-test": "hook"}})
	wantRootHook(t, string(h), "ShortcutHint root")
}

func TestShortcutHintAlwaysShow(t *testing.T) {
	t.Parallel()
	out := string(ShortcutHint(ShortcutHintConfig{Chord: "Alt+R", AlwaysShow: true}))
	mustContainS(t, out, `fui-shortcut-hint--always`)
	mustContainS(t, sheetCSS(&shortcutHintStyle), `:not(.fui-shortcut-hint--always)`)
}

func TestShortcutSheet(t *testing.T) {
	t.Parallel()
	trigger, b := ShortcutSheet(ShortcutSheetConfig{
		FallbackHref: "/admin/shortcuts",
		Items:        []ShortcutItem{{Chord: "Mod+K", Label: "Open the command palette"}, {Chord: "/", Label: "Search the list"}},
	})
	tr := string(trigger)
	mustContainS(t, tr, `href="/admin/shortcuts"`, `data-cui-open="shortcut-sheet"`, `data-hui-shortcut-click="?"`)
	def := b.Build()
	failIf(t, def.Role != "dialog" || def.LabelledBy != "shortcut-sheet-title", "modal role %q labelled by %q", def.Role, def.LabelledBy)
	body := string(ShortcutList(context.Background(), []ShortcutItem{{Chord: "Mod+K", Label: "Open the command palette"}}))
	mustContainS(t, body, "Open the command palette", `data-cui-comp="ui-shortcut-hint"`)
	slot := string((&shortcutSheetSlot{name: "shortcut-sheet", title: "Keyboard shortcuts", close: "Close", items: []ShortcutItem{{Chord: "?", Label: "Show these"}}}).Render())
	mustContainS(t, slot, `id="shortcut-sheet-title"`, `data-cui-action="close"`, "Show these")
}

func TestCollapsedSidebarLabelsStayAccessible(t *testing.T) {
	css := sheetCSS(&sidebarStyle)
	start := strings.Index(css, `[data-collapsed="true"] .fui-sidebar__label`)
	fatalIf(t, start == -1, "no collapsed-state label rule found")
	block := css[start:]
	if end := strings.Index(block, "}"); end != -1 {
		block = block[:end]
	}
	mustNotContainS(t, block, "display: none")
	mustContainS(t, block, "clip-path: inset(50%)")
}

func TestGroupSublistHiddenAttributeWins(t *testing.T) {
	css := sheetCSS(&sidebarStyle)
	start := strings.Index(css, `.fui-sidebar__sublist[hidden]`)
	fatalIf(t, start == -1, "no .fui-sidebar__sublist[hidden] rule found — closed groups render their links")
	block := css[start:]
	if end := strings.Index(block, "}"); end != -1 {
		block = block[:end]
	}
	mustContainS(t, block, "display: none")
}

func TestAutoHideVariantShipsRevealCSS(t *testing.T) {
	css := sheetCSS(&sidebarStyle)
	mustContainS(t, css, `.fui-sidebar__hamburger--auto-hide`)
	if !strings.Contains(css, `.fui-sidebar--auto-hide:hover .fui-sidebar__inline`) {
		t.Fatal("auto-hide must ship a :hover reveal rule in the component stylesheet")
	}
	sel := `.fui-sidebar--auto-hide:focus-within .fui-sidebar__inline`
	start := strings.Index(css, sel)
	fatalIf(t, start == -1, "auto-hide must ship a :focus-within reveal rule — hover-only hides every link from keyboard users")
	block := css[start+len(sel):]
	if !strings.HasPrefix(block, " {") {
		t.Fatalf("reveal selector list must open its declaration block, got: %.40q", block)
	}
	if end := strings.Index(block, "}"); end != -1 {
		block = block[:end]
	}
	mustContainS(t, block, "width: var(--ui-sidebar-width, 220px)")
}

func TestCalloutHiddenAttributeWins(t *testing.T) {
	css := calloutCSS(style.Theme{})
	start := strings.Index(css, `[data-cui-comp="ui-callout"][hidden]`)
	fatalIf(t, start == -1, `no [data-cui-comp="ui-callout"][hidden] rule found: a hidden callout renders`)
	block := css[start:]
	if end := strings.Index(block, "}"); end != -1 {
		block = block[:end]
	}
	mustContainS(t, block, "display: none")
}

func TestSidebarPrependHidesWithTitleAndFooter(t *testing.T) {
	css := sheetCSS(&sidebarStyle)
	for _, state := range []string{
		`[data-collapsed="true"] .fui-sidebar__prepend:not(:has(> [data-cui-comp="ui-sidebar-brand"]:only-child)),`,
		`.fui-sidebar--auto-hide:not(:hover):not(:focus-within) .fui-sidebar__prepend,`,
	} {
		start := strings.Index(css, state)
		if start == -1 {
			t.Errorf("sidebar CSS must hide .fui-sidebar__prepend in state %q", state)
			continue
		}
		block := css[start:]
		if end := strings.Index(block, "}"); end != -1 {
			block = block[:end]
		}
		mustContainS(t, block, "display: none")
	}
}

func TestDrawerCloseAndToggleInheritFont(t *testing.T) {
	for name, tc := range map[string]struct{ css, selector string }{
		"drawer close": {sheetCSS(&sidebarStyle), ".fui-sidebar__drawer-close {"},
		"theme toggle": {sheetCSS(&themeToggleStyle), `:where(button)[data-cui-comp="ui-theme-toggle"] {`},
	} {
		start := strings.Index(tc.css, tc.selector)
		fatalIf(t, start == -1, "%s: no %s rule found", name, tc.selector)
		block := tc.css[start:]
		if end := strings.Index(block, "}"); end != -1 {
			block = block[:end]
		}
		mustContainS(t, block, "font: inherit;")
	}
}

func TestSidebarRaisedCurrent(t *testing.T) {
	items := []SidebarItem{{Label: "Home", Href: "/"}}
	mustContainS(t, string(sidebarComponent{cfg: SidebarConfig{RaisedCurrent: true, Variant: SidebarPersistent, Items: items}}.Render()), "fui-sidebar--raised-current")
	mustNotContainS(t, string(sidebarComponent{cfg: SidebarConfig{Variant: SidebarPersistent, Items: items}}.Render()), "fui-sidebar--raised-current")
	want := `[data-cui-comp="ui-sidebar"].fui-sidebar--raised-current .fui-sidebar__link[aria-current="page"] { background: var(--color-surface); box-shadow: var(--shadow-xs), 0 0 0 var(--stroke-thin, 1px) var(--color-border);`
	mustContainS(t, flatCSS(sheetCSS(&sidebarStyle)), want)
}

func TestSidebarLabelledTriggerSizesToContentOutsideCompactShell(t *testing.T) {
	css := sheetCSS(&sidebarStyle)
	mustContainS(t, css, `.fui-sidebar__hamburger--labelled { width: auto;`, `white-space: nowrap;`, `:where([data-cui-comp="ui-sidebar"].fui-sidebar--compact) .fui-sidebar__hamburger--labelled { width: 100%; }`)
}

func TestSidebarDrawerSlotGroupIdsUseDrawerPrefix(t *testing.T) {
	t.Parallel()
	cfg := SidebarConfig{
		DrawerName: "workspace-nav", GroupMarkup: SidebarGroupButton,
		Items: []SidebarItem{{Label: "G", Children: []SidebarItem{{Label: "C", Href: "/c"}}}},
	}
	out := string(sidebarDrawerSlot{cfg: cfg}.Render())
	mustContainS(t, out, `aria-controls="workspace-nav-drawer-g1"`, `<ul class="fui-sidebar__sublist" hidden="" id="workspace-nav-drawer-g1">`)
}

func TestSidebarDrawerHeaderRenders(t *testing.T) {
	t.Parallel()
	r := &mountRecorder{}
	def := MountSidebar(r, SidebarConfig{DrawerTitle: "Acme Tracker", Items: []SidebarItem{{Label: "Home", Href: "/"}}})
	chrome := string(widget.RenderChrome(&def))
	mustContainS(t, chrome, `class="fui-sidebar__drawer-head"`, `<span class="fui-sidebar__drawer-brand">Acme Tracker</span>`, `aria-label="Close navigation"`, `data-cui-action="close"`, `fui-sidebar__drawer-close`)
	if head, body := strings.Index(chrome, "fui-sidebar__drawer-head"),
		strings.Index(chrome, "cui-slot-body"); head < 0 || body < 0 || head > body {
	}
}

func TestSidebarDrawerCloseLabel(t *testing.T) {
	t.Parallel()
	r := &mountRecorder{}
	def := MountSidebar(r, SidebarConfig{DrawerTitle: "Ayuda", DrawerCloseLabel: `Cerrar "navegación"`})
	chrome := string(widget.RenderChrome(&def))
	if !strings.Contains(chrome, `aria-label="Cerrar &quot;navegación&quot;"`) || strings.Contains(chrome, `aria-label="Close navigation"`) {
		t.Fatalf("drawer close label was not localized and escaped: %s", chrome)
	}
	def = MountSidebarFunc(r, func(ctx context.Context) SidebarConfig {
		label, _ := ctx.Value(sectionKey{}).(string)
		return SidebarConfig{DrawerTitle: "Help", DrawerCloseLabel: label}
	})
	ctx := context.WithValue(context.Background(), sectionKey{}, "Cerrar navegación")
	if chrome = widget.RenderChromeCtx(ctx, &def); !strings.Contains(chrome, `aria-label="Cerrar navegación"`) {
		t.Fatalf("drawer close label did not follow the request: %s", chrome)
	}
}

func TestSidebarDrawerHeadFollowsCompact(t *testing.T) {
	t.Parallel()
	def := MountSidebarFunc(&mountRecorder{}, func(ctx context.Context) SidebarConfig {
		on, _ := ctx.Value(sectionKey{}).(string)
		return SidebarConfig{DrawerTitle: "Help", Compact: on == "compact"}
	})
	if chrome := widget.RenderChromeCtx(context.Background(), &def); strings.Contains(chrome, "fui-sidebar__drawer-head--compact") {
		t.Fatalf("a default drawer head was drawn compact: %s", chrome)
	}
	ctx := context.WithValue(context.Background(), sectionKey{}, "compact")
	if chrome := widget.RenderChromeCtx(ctx, &def); !strings.Contains(chrome, "fui-sidebar__drawer-head--compact") {
		t.Fatalf("the drawer head did not follow the request's Compact: %s", chrome)
	}
}

func TestSidebarDrawerCloseRendersWithoutTitle(t *testing.T) {
	t.Parallel()
	r := &mountRecorder{}
	def := MountSidebar(r, SidebarConfig{Items: []SidebarItem{{Label: "Home", Href: "/"}}})
	chrome := string(widget.RenderChrome(&def))
	mustContainS(t, chrome, `class="fui-sidebar__drawer-head"`, `aria-label="Close navigation"`, `data-cui-action="close"`, `fui-sidebar__drawer-close`)
	mustNotContainS(t, chrome, "fui-sidebar__drawer-brand")
}

func TestSidebarDrawerTitleBeatsTitle(t *testing.T) {
	t.Parallel()
	r := &mountRecorder{}
	def := MountSidebar(r, SidebarConfig{Title: "Sections", DrawerTitle: "Acme"})
	chrome := string(widget.RenderChrome(&def))
	mustContainS(t, chrome, `<span class="fui-sidebar__drawer-brand">Acme</span>`)
}

type mountRecorder struct{ mounted []*widget.Definition }

func (m *mountRecorder) MountWidget(def *widget.Definition) { m.mounted = append(m.mounted, def) }

type sectionKey struct{}

type ctxPrepend struct{ component.ContextOnly }

func (ctxPrepend) RenderCtx(ctx context.Context) render.HTML {
	section, _ := ctx.Value(sectionKey{}).(string)
	return render.HTML(`<select id="section"><option selected>` + render.Escape(section) + `</option></select>`)
}

func TestSidebarPrependRendersWithRequestCtx(t *testing.T) {
	t.Parallel()
	cfg := SidebarConfig{DrawerName: "docs-nav", Prepend: ctxPrepend{}, Items: []SidebarItem{{Label: "Home", Href: "/"}}}
	ctx := context.WithValue(context.Background(), sectionKey{}, "Batteries")
	for name, out := range map[string]string{"drawer": string(sidebarDrawerSlot{cfg: cfg}.RenderCtx(ctx)), "inline": string(sidebarComponent{cfg: cfg}.RenderCtx(ctx))} {
		pre := strings.Index(out, `<div class="fui-sidebar__prepend"><select id="section"><option selected>Batteries</option>`)
		nav := strings.Index(out, `class="fui-sidebar__nav"`)
		failIf(t, pre < 0 || nav < 0 || pre > nav, "%s: Prepend must render with the request ctx above the nav (prepend=%d nav=%d):\n%s", name, pre, nav, out)
	}
}

func TestSidebarNoItemsRendersEmpty(t *testing.T) {
	t.Parallel()
	cfg := SidebarConfig{Title: "Sections"}
	for name, fn := range map[string]func() render.HTML{
		"Sidebar.Render":    func() render.HTML { return Sidebar(cfg).Render() },
		"Sidebar.RenderCtx": func() render.HTML { return Sidebar(cfg).(component.ContextComponent).RenderCtx(context.Background()) },
		"SidebarBody":       func() render.HTML { return SidebarBody(cfg) },
		"drawer slot":       func() render.HTML { return sidebarDrawerSlot{cfg: cfg}.Render() },
	} {
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.Errorf("%s with no Items panicked: %v", name, r)
				}
			}()
			mustEq(t, fn(), "")
		}()
	}
}

type userKey struct{}

func footerFor(ctx context.Context) SidebarConfig {
	cfg := SidebarConfig{DrawerTitle: "Acme", Items: []SidebarItem{{Label: "Home", Href: "/"}}}
	if u, _ := ctx.Value(userKey{}).(string); u != "" {
		cfg.Footer = render.HTML(`<button>Sign out ` + render.Escape(u) + `</button>`)
	}
	return cfg
}

func TestDrawerFooterResolvesPerRequest(t *testing.T) {
	t.Parallel()
	r := &mountRecorder{}
	def := MountSidebarFunc(r, footerFor)
	ctx := context.WithValue(context.Background(), userKey{}, "ada")
	mustContainS(t, widget.RenderChromeCtx(ctx, &def), "Sign out ada")
	mustNotContainS(t, widget.RenderChrome(&def), "Sign out")
	mustContainS(t, widget.RenderChrome(&def), `<span class="fui-sidebar__drawer-brand">Acme</span>`)
	failIf(t, len(r.mounted) != 1 || r.mounted[0].Name != "ui-sidebar-drawer", "MountSidebarFunc must mount one default-named drawer, got %d", len(r.mounted))
}

func TestSidebarDrawerHasAccessibleName(t *testing.T) {
	t.Parallel()
	for _, cfg := range []SidebarConfig{{DrawerTitle: "Acme", Items: []SidebarItem{{Label: "Home", Href: "/"}}}, {Items: []SidebarItem{{Label: "Home", Href: "/"}}}} {
		def := MountSidebar(&mountRecorder{}, cfg)
		chrome := string(widget.RenderChrome(&def))
		if !strings.HasPrefix(chrome, `<dialog `) {
			t.Fatalf("drawer chrome is not a dialog:\n%s", chrome)
		}
		const ref = `aria-labelledby="ui-sidebar-drawer-label"`
		mustContainS(t, chrome, ref, `<span hidden="" id="ui-sidebar-drawer-label">Navigation</span>`)
	}
}

func TestSidebarNativeMobileWrapsMarkerOnce(t *testing.T) {
	t.Parallel()
	out := string(component.RenderComponent(Sidebar(SidebarConfig{NativeMobile: true, Items: []SidebarItem{{Label: "Home", Href: "/"}}})))
	const marker = `data-cui-comp="ui-sidebar"`
	if n := strings.Count(out, marker); n != 2 {
		t.Fatalf("NativeMobile sidebar carries %d %s markers, want exactly 2 (inline root + mobile region):\n%.400s", n, marker, out)
	}
	root := out[:strings.Index(out, ">")+1]
	mustNotContainS(t, root, marker)
	mustContainS(t, root, `class="fui-sidebar-native"`)
}

func TestSidebarPathMatchParity(t *testing.T) {
	t.Parallel()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("running the activelink module requires Node.js")
	}
	source, ok := runtime.Module("activelink")
	fatalIf(t, !ok, "missing activelink module")
	type matchCase struct{ Path, Prefix string }
	var cases []matchCase
	for _, prefix := range []string{"/docs", "/docs/", "/", "/a/b", "true"} {
		for _, path := range []string{"/", "/docs", "/docs/", "/docs/x", "/docs/x/", "/docs-old", "/doc", "/a", "/a/b", "/a/b/c", "/a/bc", "/x/docs", "/true"} {
			cases = append(cases, matchCase{path, prefix})
		}
	}
	in, _ := json.Marshal(cases)
	const setup = `
const noop = () => {};
global.location = {origin: 'http://app.test', pathname: '/', search: ''};
global.document = {querySelectorAll: () => [], addEventListener: noop};
global.window = {__gofastr: {}, addEventListener: noop};`
	harness := `
const answers = ` + string(in) + `.map(({Path, Prefix}) => {
  let active = false;
  const attrs = {href: '/__elsewhere__', 'data-cui-match-prefix': Prefix};
  const link = {
    getAttribute: (n) => attrs[n] ?? null, hasAttribute: (n) => n in attrs,
    setAttribute: (n) => { if (n === 'aria-current') active = true; },
    removeAttribute: noop, closest: () => null, parentElement: null,
    classList: {add: noop, remove: noop, contains: () => false},
  };
  window.__gofastr._updateActiveLink(Path, true, {querySelectorAll: () => [link]});
  return active;
});
process.stdout.write(JSON.stringify(answers));`
	cmd := exec.CommandContext(t.Context(), node)
	cmd.Stdin = strings.NewReader(setup + "\n" + source + "\n" + harness)
	out, err := cmd.CombinedOutput()
	fatalIf(t, err != nil, "activelink under node: %v\n%s", err, out)
	var js []bool
	if err := json.Unmarshal(out, &js); err != nil || len(js) != len(cases) {
		t.Fatalf("activelink answers %q: %v", out, err)
	}
	for i, c := range cases {
		mustEq(t, pathMatches(c.Path, c.Prefix), js[i])
	}
}

func withRoles(t *testing.T, roles ...string) {
	t.Helper()
	prev := rolesExtractor
	SetRolesExtractor(func(context.Context) []string { return roles })
	t.Cleanup(func() { rolesExtractor = prev })
}

func TestSidebarEveryItemGatedAwayRendersNothing(t *testing.T) {
	withRoles(t, "guest")
	cfg := SidebarConfig{Items: []SidebarItem{{Label: "Admin", Href: "/admin", Roles: []string{"admin"}}, {Label: "Billing", Href: "/billing", Roles: []string{"admin"}}}}
	mustEq(t, component.RenderComponentCtx(context.Background(), Sidebar(cfg)), "")
	mustEq(t, (sidebarDrawerSlot{cfg: cfg}).RenderCtx(context.Background()), "")
}

func TestSidebarGroupWithEveryChildGatedAwayIsDropped(t *testing.T) {
	withRoles(t, "guest")
	cfg := SidebarConfig{Items: []SidebarItem{
		{Label: "Home", Href: "/"},
		{Label: "Settings", Children: []SidebarItem{{Label: "Users", Href: "/settings/users", Roles: []string{"admin"}}}},
	}}
	got := string(component.RenderComponentCtx(context.Background(), Sidebar(cfg)))
	mustContainS(t, got, `href="/"`)
	mustNotContainS(t, got, "Settings")
}

func TestSidebarVisibleEntriesStillRenderForTheRightRole(t *testing.T) {
	withRoles(t, "admin")
	cfg := SidebarConfig{Items: []SidebarItem{{Label: "Admin", Href: "/admin", Roles: []string{"admin"}}}}
	got := string(component.RenderComponentCtx(context.Background(), Sidebar(cfg)))
	mustContainS(t, got, `href="/admin"`)
}

func TestStepRailRendersItemsAndMarksActive(t *testing.T) {
	t.Parallel()
	h := string(StepRail(StepRailConfig{
		Title: "The path",
		Items: []StepRailItem{
			{Number: "01", Anchor: "s1", Label: "Install"},
			{Number: "02", Anchor: "s2", Label: "Scaffold"},
			{Number: "03", Anchor: "s3", Label: "First entity"},
		},
		ActiveIndex: 1, Meta: "Stuck? Open the journal.",
	}))
	mustContainS(t, h, `data-cui-comp="ui-step-rail"`, `role="complementary"`, `aria-label="The path"`, `class="fui-step-rail__title"`, `>The path<`, `href="#s1"`, `href="#s2"`, `href="#s3"`, `>Install<`, `>Scaffold<`, `>First entity<`, `Stuck? Open the journal.`)

	mustCount(t, h, `data-state="current"`, 1)
	liAt := strings.Index(h, `data-state="current"`)
	liOpen := strings.LastIndex(h[:liAt], "<li")
	liChunk := h[liOpen:]
	mustContainS(t, liChunk, `aria-current="step"`)
	mustContainS(t, liChunk[:strings.Index(liChunk, "</li>")], "Scaffold")
}

func TestStepRailEscapesTheMarkerNumber(t *testing.T) {
	t.Parallel()
	h := string(StepRail(StepRailConfig{Items: []StepRailItem{{Number: "<b>1</b>", Anchor: "s1", Label: "Install"}}}))
	mustContainS(t, h, "&lt;b&gt;1&lt;/b&gt;")
	mustNotContainS(t, h, "<b>1</b>")
}

func TestStepRailMetaHrefRendersLink(t *testing.T) {
	t.Parallel()
	h := string(StepRail(StepRailConfig{
		Items:       []StepRailItem{{Number: "01", Anchor: "s1", Label: "Install"}},
		ActiveIndex: 0, Meta: "Ask in Discussions", MetaHref: "https://example.com/discuss",
	}))
	mustContainS(t, h, `href="https://example.com/discuss"`)
	fatalIf(t, !strings.Contains(h, "Ask in Discussions"), "Meta text missing; got %q", h)
	plain := string(StepRail(StepRailConfig{Items: []StepRailItem{{Number: "01", Anchor: "s1", Label: "Install"}}, ActiveIndex: 0, Meta: "Plain note"}))
	mustContainS(t, plain, `fui-step-rail__meta" data-cui-internal="">Plain note</div>`)
}

func TestStepRailDefaultsAriaLabelWhenTitleEmpty(t *testing.T) {
	t.Parallel()
	h := string(StepRail(StepRailConfig{Items: []StepRailItem{{Number: "01", Anchor: "a", Label: "x"}}}))
	mustContainS(t, h, `aria-label="Page steps"`)
	mustNotContainS(t, h, "fui-step-rail__title")
}

func TestStepRailPanicsOnOutOfRangeActiveIndex(t *testing.T) {
	t.Parallel()
	for _, idx := range []int{-2, 5, 999} {
		func() {
			defer func() {
				if r := recover(); r == nil {
					t.Errorf("ActiveIndex=%d should panic — silent no-active is a footgun", idx)
				}
			}()
			StepRail(StepRailConfig{Items: []StepRailItem{{Number: "01", Anchor: "a", Label: "x"}, {Number: "02", Anchor: "b", Label: "y"}}, ActiveIndex: idx})
		}()
	}
	defer func() {
		if r := recover(); r != nil {
			t.Errorf("ActiveIndex=-1 (sentinel for no-active) must not panic: %v", r)
		}
	}()
	_ = StepRail(StepRailConfig{Items: []StepRailItem{{Number: "01", Anchor: "a", Label: "x"}}, ActiveIndex: -1})
}

func TestStepRailRequiresAtLeastOneItem(t *testing.T) {
	t.Parallel()
	defer func() {
		if r := recover(); r == nil {
			t.Fatal("StepRail with no items should panic")
		}
	}()
	StepRail(StepRailConfig{Items: nil})
}

func TestStepRailExtraAttrsOnRoot(t *testing.T) {
	t.Parallel()
	h := StepRail(StepRailConfig{Items: []StepRailItem{{Number: "01", Anchor: "s1", Label: "One"}}, ExtraAttrs: map[string]string{"data-test": "hook", "role": "banner"}})
	root := string(h)[:strings.Index(string(h), ">")+1]
	mustContainS(t, root, `data-test="hook"`, `role="complementary"`)
}

func TestStepRailNumUsesMutedContrast(t *testing.T) {
	t.Parallel()
	css := sheetCSS(&stepRailStyle)
	i := strings.Index(css, ".fui-step-rail__num {")
	fatalIf(t, i < 0, "missing .fui-step-rail__num rule:\n%s", css)
	rule := css[i : i+strings.Index(css[i:], "}")]
	mustNotContainS(t, rule, "--color-text-subtle")
	mustContainS(t, rule, "--color-text-muted")
}

func TestStepRailObserveSelectorArmsHeadlessRailOnlyWhenSet(t *testing.T) {
	t.Parallel()
	static := string(StepRail(StepRailConfig{Items: []StepRailItem{{Number: "01", Anchor: "s1", Label: "One"}}}))
	mustNotContainS(t, static, "data-hui-rail")

	live := string(StepRail(StepRailConfig{Items: []StepRailItem{{Number: "01", Anchor: "s1", Label: "One"}}, ObserveSelector: "#steps"}))
	mustContainS(t, live, `data-hui-rail=""`, `data-hui-rail-observe="#steps"`, `data-hui-rail-target=".fui-section[id]"`)
}

func TestStepRailEncodesUnsafeAnchor(t *testing.T) {
	t.Parallel()
	mustContain(t, StepRail(StepRailConfig{Items: []StepRailItem{{Number: "1", Anchor: `a\b`, Label: "T"}}}), `href="#a%5Cb"`)
}

func TestSweepNavigationSidebarMatchPathSegmentBoundary(t *testing.T) {
	t.Parallel()
	draw := func(current string) string {
		return string(Sidebar(SidebarConfig{CurrentPath: current, Items: []SidebarItem{{Label: "Customers", Href: "/customers", MatchPath: "/customers"}}}).Render())
	}
	mustNotContainS(t, draw("/customers-archive"), `aria-current="page"`)
	mustContainS(t, draw("/customers/42"), `aria-current="page"`)
}

func TestSweepNavigationSidebarActivePrecedence(t *testing.T) {
	t.Parallel()
	lit := func(current string, it SidebarItem) bool {
		out := string(Sidebar(SidebarConfig{CurrentPath: current, Items: []SidebarItem{it}}).Render())
		return strings.Contains(out, `aria-current="page"`)
	}
	if !lit("/elsewhere", SidebarItem{Label: "A", Href: "/a", Active: true}) {
		t.Error("Active did not force the item current")
	}
	if lit("/a", SidebarItem{Label: "A", Href: "/a", MatchPath: "/b"}) {
		t.Error("an exact Href match lit an item whose MatchPath names another section")
	}
	if !lit("/a", SidebarItem{Label: "A", Href: "/a"}) {
		t.Error("an exact Href match left the item dark")
	}
	group := string(Sidebar(SidebarConfig{CurrentPath: "/s/deep/x", Items: []SidebarItem{{Label: "S", Children: []SidebarItem{{Label: "Deep", Children: []SidebarItem{{Label: "X", Href: "/s/deep/x"}}}}}}}).Render())
	mustCount(t, group, ` open=""`, 2)
}

func TestSweepNavigationSidebarBadBreakpointPanics(t *testing.T) {
	t.Parallel()
	items := []SidebarItem{{Label: "Home", Href: "/"}}
	wantPanic(t, "Sidebar unknown StackBreakpoint", func() {
		_ = Sidebar(SidebarConfig{Items: items, DrawerBreakpoint: "lge"}).Render()
	})
	wantPanic(t, "SidebarDrawerTrigger unknown StackBreakpoint", func() {
		_ = SidebarDrawerTrigger(SidebarConfig{DrawerBreakpoint: "lge"})
	})
}

func TestSweepNavigationSidebarCollapseOnlyOnCollapsible(t *testing.T) {
	t.Parallel()
	items := []SidebarItem{{Label: "Home", Href: "/"}}
	for _, v := range []SidebarVariant{SidebarPersistent, SidebarOffCanvas, SidebarAutoHide} {
		out := string(Sidebar(SidebarConfig{Variant: v, Items: items, Collapse: SidebarCollapseCollapsed}).Render())
		mustNotContainS(t, out, "data-collapsed", "data-hui-sidebar-collapse=")
	}
	out := string(Sidebar(SidebarConfig{Variant: SidebarCollapsible, Items: items, Collapse: SidebarCollapseCollapsed}).Render())
	if !strings.Contains(out, `data-collapsed="true"`) || strings.Contains(out, "gofastr.sidebar.") {
		t.Errorf("a server-collapsed sidebar must ship the rail state and no storage key:\n%s", out)
	}
}

func TestSweepNavigationMountSidebarFuncKeepsMountIdentity(t *testing.T) {
	t.Parallel()
	func() {
		defer func() {
			if r := recover(); !strings.Contains(fmt.Sprint(r), "build is nil") {
				t.Errorf("MountSidebarFunc(nil) panicked with %v, want the nil-build message", r)
			}
		}()
		MountSidebarFunc(&mountRecorder{}, nil)
	}()
	type reqKey struct{}
	build := func(ctx context.Context) SidebarConfig {
		cfg := SidebarConfig{DrawerName: "boot", GroupMarkup: SidebarGroupButton, Items: []SidebarItem{{Label: "G", Children: []SidebarItem{{Label: "X", Href: "/x"}}}}}
		if ctx.Value(reqKey{}) != nil {
			cfg.DrawerName = "request"
		}
		return cfg
	}
	def := MountSidebarFunc(&mountRecorder{}, build)
	chrome := widget.RenderChromeCtx(context.WithValue(context.Background(), reqKey{}, true), &def)
	if !strings.Contains(chrome, `id="boot-drawer-g1"`) || strings.Contains(chrome, "request-drawer") {
		t.Errorf("the per-request config replaced the drawer's mount-time DrawerName:\n%s", chrome)
	}
}

func TestSweepNavigationSignOutRefusesScriptAction(t *testing.T) {
	t.Parallel()
	out := string(SignOut(SignOutConfig{Action: "javascript:alert(1)"}))
	if strings.Contains(out, "javascript:") || !strings.Contains(out, `action="/auth/logout"`) {
		t.Errorf("a script action must fall back to the logout endpoint:\n%s", out)
	}
}

func TestSweepNavigationDrawerBarCopyTargetPerPath(t *testing.T) {
	t.Parallel()
	wantPanic(t, "DrawerBar without Path", func() { DrawerBar(DrawerBarConfig{}) })
	id := func(path string) string {
		out := string(DrawerBar(DrawerBarConfig{Path: path, CopyURL: "https://x" + path}))
		_, rest, _ := strings.Cut(out, `id="fui-drawer-url-`)
		v, _, _ := strings.Cut(rest, `"`)
		fatalIf(t, v == "", "no copy target id:\n%s", out)
		return v
	}
	failIf(t, id("/r/1") != id("/r/1") || id("/r/1") == id("/r/2"), "the copy target id must be a function of the layer's path")
}

func TestSweepNavigationSidebarDrawerHeaderCarriesMarker(t *testing.T) {
	t.Parallel()
	out := string(sidebarDrawerHeader{title: "Acme", labelID: "nav-label"}.Render())
	mustContainS(t, out, `data-cui-comp="ui-sidebar"`)
}

func TestSweepNavigationSidebarDrawerBreakpointReachesEverySite(t *testing.T) {
	t.Parallel()
	cfg := SidebarConfig{DrawerBreakpoint: StackBelowLG, NativeMobile: true, Items: []SidebarItem{{Label: "Home", Href: "/"}}}
	out := string(Sidebar(cfg).Render())
	mustContainS(t, out, "fui-sidebar--drawer-below-lg", "fui-sidebar__hamburger--drawer-below-lg", "fui-sidebar-native--drawer-below-lg")
	mustContainS(t, string(SidebarDrawerTrigger(cfg)), "fui-sidebar__hamburger--drawer-below-lg")
}

func TestSweepNavigationBackToTopDefaults(t *testing.T) {
	t.Parallel()
	out := string(BackToTop(BackToTopConfig{}))
	mustContainS(t, out, `data-hui-back-to-top-threshold="400"`, "data-hui-back-to-top-smooth")
	mustNotContainS(t, string(BackToTop(BackToTopConfig{Smooth: BackToTopInstant})), "data-hui-back-to-top-smooth")
}

func TestSweepNavigationDrawerBarHistoryHooks(t *testing.T) {
	t.Parallel()
	out := string(DrawerBar(DrawerBarConfig{Path: "/r/1", PageURL: "/r/1", Actions: []render.HTML{render.HTML(`<b id="act">x</b>`)}}))
	closeAt, pageAt := strings.Index(out, `data-cui-intercept-close`), strings.Index(out, `data-cui-intercept-page`)
	fatalIf(t, closeAt < 0 || pageAt < 0, "the close and open-as-page controls must carry the intercept hooks:\n%s", out)
	if actAt := strings.Index(out, `<b id="act">`); actAt < pageAt || strings.Contains(out[actAt:], "data-cui-internal") {
		t.Errorf("Actions trail the bar's own controls and stay the caller's:\n%s", out)
	}
}

func TestSweepNavigationLanguageMenuNilCtxRendersNothing(t *testing.T) {
	t.Parallel()
	mustEq(t, LanguageMenu(LanguageMenuConfig{}), "")
}

func TestSweepNavigationStepRailTitleIsNotAHeading(t *testing.T) {
	t.Parallel()
	out := string(StepRail(StepRailConfig{Title: "The path", ActiveIndex: -1, Items: []StepRailItem{{Number: "01", Anchor: "a", Label: "A"}}}))
	if strings.Contains(out, "<h") || !strings.Contains(out, `aria-label="The path"`) {
		t.Errorf("the rail is named by Title and adds no heading to the outline:\n%s", out)
	}
}

func TestSweepNavigationMenuAvatarRefusesOtherTriggers(t *testing.T) {
	t.Parallel()
	items := []MenuItem{{Label: "Profile", Href: "/me"}}
	av := &AvatarConfig{Name: "Ada"}
	for name, cfg := range map[string]MenuConfig{
		"html":     {Label: "Account", Avatar: av, TriggerHTML: "<b>x</b>", Items: items},
		"element":  {Label: "Account", Avatar: av, TriggerElement: `<button type="button">x</button>`, Items: items},
		"icononly": {Label: "Account", Avatar: av, IconOnly: true, Items: items},
	} {
		func() {
			defer func() {
				if r := recover(); !strings.Contains(fmt.Sprint(r), "Menu Avatar") {
					t.Errorf("%s: Avatar beside another trigger panicked with %v", name, r)
				}
			}()
			Menu(cfg)
		}()
	}
}

func TestSweepNavigationSidebarSheetIsPrewarmed(t *testing.T) {
	t.Parallel()
	e, ok := registry.Lookup("ui-sidebar")
	failIf(t, !ok || e.Load != registry.LoadPrewarm, "ui-sidebar must load on demand with an idle prewarm, got %+v", e)
}

func TestSweepNavigationSidebarNativeMobileGroupIDs(t *testing.T) {
	t.Parallel()
	out := string(Sidebar(SidebarConfig{NativeMobile: true, GroupMarkup: SidebarGroupButton, Items: []SidebarItem{{Label: "G", Children: []SidebarItem{{Label: "C", Href: "/c"}}}}}).Render())
	mustContainS(t, out, `id="ui-sidebar-drawer-inline-g1"`, `id="ui-sidebar-drawer-mobile-g1"`)
}

func TestSweepNavigationCompactTriggerShowsNavLabel(t *testing.T) {
	t.Parallel()
	cfg := SidebarConfig{Compact: true, NavLabel: "Docs", Items: []SidebarItem{{Label: "Home", Href: "/"}}}
	for _, out := range map[string]string{"shell": string(Sidebar(cfg).Render()), "standalone": string(SidebarDrawerTrigger(cfg))} {
		_, button, _ := strings.Cut(out, "<button")
		button, _, _ = strings.Cut(button, ">")
		mustContainS(t, button, `aria-label="Docs"`, "fui-sidebar__hamburger--labelled")
	}
}

func TestTabNavEndSitsBesideTheNav(t *testing.T) {
	t.Parallel()
	h := string(TabNav(TabNavConfig{Label: "Views", Items: []TabNavItem{{Text: "All", Href: "/orders", Current: true}}, End: render.HTML(`<form id="save"></form>`)}))
	if !strings.HasPrefix(h, `<div class="fui-tab-nav-row" data-cui-comp="ui-tab-nav"`) {
		t.Fatalf("the root is not the tab row:\n%s", h)
	}
	navEnd := strings.Index(h, "</nav>")
	form := strings.Index(h, `<form id="save">`)
	failIf(t, navEnd < 0 || form < navEnd, "the End control is inside the <nav>:\n%s", h)
	mustContainS(t, h, `<nav aria-label="Views" class="fui-tab-nav" role="navigation" data-cui-internal="">`, `<div class="fui-tab-nav__end"><form id="save">`)
}

func TestTabNavWithoutEndIsTheNav(t *testing.T) {
	t.Parallel()
	h := string(TabNav(TabNavConfig{Label: "Views", Items: []TabNavItem{{Text: "All", Href: "/"}}}))
	if !strings.HasPrefix(h, `<nav`) || strings.Contains(h, "fui-tab-nav-row") {
		t.Errorf("a strip with no End grew a row:\n%s", h)
	}
}

func TestTabNavRendersLabelledNavOfLinks(t *testing.T) {
	t.Parallel()
	h := string(TabNav(TabNavConfig{Label: "Views", Items: []TabNavItem{{Text: "All", Href: "/orders"}, {Text: "Open", Href: "/orders?view=open"}}}))
	mustContainS(t, h, `<nav`, `aria-label="Views"`, `role="navigation"`, `href="/orders"`, `href="/orders?view=open"`)
	mustNotContainS(t, h, `aria-current`)
}

func TestTabNavMarksExactlyTheCurrentLink(t *testing.T) {
	t.Parallel()
	h := string(TabNav(TabNavConfig{Label: "Views", Items: []TabNavItem{{Text: "All", Href: "/orders"}, {Text: "Open", Href: "/orders?view=open", Current: true}}}))
	if n := strings.Count(h, `aria-current="page"`); n != 1 {
		t.Fatalf("aria-current count = %d, want 1:\n%s", n, h)
	}
	mustContainS(t, h, `<a aria-current="page" class="fui-tab-nav__link" data-cui-internal="" href="/orders?view=open"`)
	mustNotContainS(t, h, `<a aria-current="page" class="fui-tab-nav__link" data-cui-internal="" href="/orders"`)
}

func TestTabNavBadgeIsInsideTheLinkAndHiddenFromAT(t *testing.T) {
	t.Parallel()
	h := string(TabNav(TabNavConfig{Label: "Views", Items: []TabNavItem{{Text: "Open", Href: "/x", Badge: "12"}}}))
	open := strings.Index(h, "<a ")
	closeA := strings.Index(h, "</a>")
	badge := strings.Index(h, "fui-tab-nav__badge")
	fatalIf(t, open < 0 || closeA < 0 || badge < open || badge > closeA, "badge must render inside the anchor:\n%s", h)
	mustContainS(t, h, `aria-hidden="true"`)
}

func TestTabNavRefusesBrokenConfiguration(t *testing.T) {
	t.Parallel()
	cases := map[string]func(){
		"no label": func() { TabNav(TabNavConfig{Items: []TabNavItem{{Text: "A", Href: "/a"}}}) },
		"no items": func() { TabNav(TabNavConfig{Label: "Views"}) },
		"no text":  func() { TabNav(TabNavConfig{Label: "V", Items: []TabNavItem{{Href: "/a"}}}) },
		"no href":  func() { TabNav(TabNavConfig{Label: "V", Items: []TabNavItem{{Text: "A"}}}) },
		"two current": func() {
			TabNav(TabNavConfig{Label: "V", Items: []TabNavItem{{Text: "A", Href: "/a", Current: true}, {Text: "B", Href: "/b", Current: true}}})
		},
	}
	for _, fn := range cases {
		func() {
			mustPanic(t, func() { fn() })
		}()
	}
}

func TestTabNavExtraAttrsOnRoot(t *testing.T) {
	t.Parallel()
	h := TabNav(TabNavConfig{
		Label:      "Views",
		Items:      []TabNavItem{{Text: "A", Href: "/a"}},
		ExtraAttrs: map[string]string{"data-test": "hook", "aria-label": "evil", "class": "evil"},
	})
	out := string(h)
	mustContainS(t, out, `data-test="hook"`)
	mustNotContainS(t, out, `aria-label="evil"`, `class="evil"`)
}

func TestTabNavCSSSingleRowScrollAndCoarseTouchTarget(t *testing.T) {
	t.Parallel()
	css := sheetCSS(&tabNavStyle)
	mustContainS(t, css, `flex-wrap: nowrap;`, `overflow: auto hidden;`, `white-space: nowrap;`, `@media (hover: hover)`, `@media (pointer: coarse)`, `min-block-size: var(--spacing-touch-target, 44px);`)
}

func TestTabsZeroValueOutputPinned(t *testing.T) {
	t.Parallel()
	got := string(Tabs(TabsConfig{SignalName: "t", Tabs: []TabItem{{Label: "A", Content: render.Text("alpha")}, {Label: "B", Content: render.Text("beta")}}}))
	want := `<div class="fui-tabs" data-active="0" data-cui-signal="t" data-cui-signal-attr="data-active" data-cui-signal-mode="attr" data-hui-tabs="" data-cui-comp="fui-tabs"><nav class="fui-tabs-nav" data-cui-internal="" role="tablist"><a aria-selected="true" class="fui-tab" data-cui-signal-set="t:0" data-cui-tab-index="0" href="#t-panel-0" id="t-tab-0" role="tab" tabindex="0">A</a><a aria-selected="false" class="fui-tab" data-cui-signal-set="t:1" data-cui-tab-index="1" href="#t-panel-1" id="t-tab-1" role="tab" tabindex="-1">B</a></nav><div class="fui-tabs-content"><div aria-labelledby="t-tab-0" class="fui-tab-panel" data-cui-tab-index="0" id="t-panel-0" role="tabpanel" tabindex="0">alpha</div><div aria-labelledby="t-tab-1" class="fui-tab-panel" data-cui-tab-index="1" hidden="until-found" id="t-panel-1" role="tabpanel" tabindex="-1">beta</div></div></div>`
	mustTrue(t, got == want, "zero-value Tabs output changed:\ngot:  %s\nwant: %s", got, want)
}

func TestTabsStateAttrsOnAndOff(t *testing.T) {
	t.Parallel()
	on := string(Tabs(TabsConfig{
		SignalName: "s", StateAttrs: true,
		Tabs: []TabItem{{Label: "A", Content: render.Text("a")}, {Label: "B", Content: render.Text("b")}, {Label: "C", Content: render.Text("c")}},
	}))
	mustContainS(t, on, `data-cui-tab-index="0" data-state="active" href="#s-panel-0" id="s-tab-0" role="tab"`)
	for _, i := range []string{"1", "2"} {
		mustContainS(t, on, `data-cui-tab-index="`+i+`" data-state="inactive" href="#s-panel-`+i+`" id="s-tab-`+i+`" role="tab"`)
	}
	mustContainS(t, on, `data-hui-tabs-state=""`, ``)

	mustNotContain(t, Tabs(TabsConfig{SignalName: "s", Tabs: []TabItem{{Label: "A"}, {Label: "B"}}}), "data-state", "data-hui-tabs-state", "data-cui-prefetch")
}

var (
	labelledByRe = regexp.MustCompile(`aria-labelledby="([^"]+)"`)
	idRe         = regexp.MustCompile(` id="([^"]+)"`)
)

func TestTabsPanelsNameTheirTabs(t *testing.T) {
	t.Parallel()
	const idBase = "settings"
	out := string(Tabs(TabsConfig{
		SignalName: "c", ID: idBase,
		Tabs: []TabItem{{Label: "A", Content: render.Text("a")}, {Label: "B", Content: render.Text("b")}, {Label: "C", Content: render.Text("c")}},
	}))
	mustNotContainS(t, out, "aria-controls")
	labels := labelledByRe.FindAllStringSubmatch(out, -1)
	fatalIf(t, len(labels) != 3, "expected 3 aria-labelledby (one per panel), got %d:\n%s", len(labels), out)
	ids := idRe.FindAllStringSubmatch(out, -1)
	if len(ids) != 6 { // 3 tabs + 3 panels
		t.Fatalf("expected 6 id attributes (3 tabs + 3 panels), got %d:\n%s", len(ids), out)
	}
	for i, m := range labels {
		if want := idBase + "-tab-" + strconv.Itoa(i); m[1] != want {
			t.Errorf("panel %d is labelled by %q, want %q:\n%s", i, m[1], want, out)
		}
	}
	for i := range 3 {
		tabID := idBase + "-tab-" + strconv.Itoa(i)
		panelID := idBase + "-panel-" + strconv.Itoa(i)
		mustContainS(t, out, `id="`+tabID+`"`, `id="`+panelID+`"`)
	}
}

var stashBodyRe = regexp.MustCompile(`(?s)data-hui-tabs-stash="true"[^>]*>(.*?)</script>`)

func TestTabsVacateHiddenShipsStashOnly(t *testing.T) {
	t.Parallel()
	out := string(Tabs(TabsConfig{
		SignalName: "v", VacateHidden: true,
		Tabs: []TabItem{
			{Label: "A", Content: render.Text("alpha-body")},
			{Label: "B", Content: render.Text("beta-body")},
			{Label: "C", Content: render.Text("gamma-body")},
		},
	}))
	mustContainS(t, out, `data-hui-tabs-vacate=""`, `data-cui-tab-index="0" id="v-panel-0" role="tabpanel" tabindex="0">alpha-body<`)
	if strings.Contains(out, "beta-body") && !strings.Contains(out, `data-hui-tabs-stash`) {
		t.Errorf("inactive content leaked into the DOM:\n%s", out)
	}
	for _, i := range []string{"1", "2"} {
		mustContainS(t, out, `data-cui-tab-index="`+i+`" hidden="until-found" id="v-panel-`+i+`" role="tabpanel" tabindex="-1"></div>`)
	}
	m := stashBodyRe.FindStringSubmatch(out)
	fatalIf(t, m == nil, "stash script missing:\n%s", out)
	var stash map[string]string
	if err := json.Unmarshal([]byte(m[1]), &stash); err != nil {
		t.Fatalf("stash is not valid JSON: %v\n%s", err, m[1])
	}
	want := map[string]string{"1": "beta-body", "2": "gamma-body"}
	mustTrue(t, len(stash) == len(want), "stash = %v, want %v", stash, want)
	for k, v := range want {
		mustTrue(t, stash[k] == v, "stash[%q] = %q, want %q", k, stash[k], v)
	}
	if _, ok := stash["0"]; ok {
		t.Errorf("active panel must not be stashed: %v", stash)
	}
}

func TestTabsVacateStashEscapesScriptTerminator(t *testing.T) {
	t.Parallel()
	raw := `<p>alpha</p><script>alert(1)</script>`
	out := string(Tabs(TabsConfig{SignalName: "e", VacateHidden: true, Tabs: []TabItem{{Label: "A", Content: render.HTML("safe")}, {Label: "B", Content: render.HTML(raw)}}}))
	m := stashBodyRe.FindStringSubmatch(out)
	fatalIf(t, m == nil, "stash script missing:\n%s", out)
	mustNotContainS(t, m[1], "</")
	var stash map[string]string
	if err := json.Unmarshal([]byte(m[1]), &stash); err != nil {
		t.Fatalf("stash is not valid JSON: %v\n%s", err, m[1])
	}
	mustTrue(t, stash["1"] == raw, "stash[1] = %q, want the original content %q", stash["1"], raw)
}

func TestTabsVacateSingleTabNoStash(t *testing.T) {
	t.Parallel()
	out := string(Tabs(TabsConfig{SignalName: "one", VacateHidden: true, Tabs: []TabItem{{Label: "Only", Content: render.Text("solo")}}}))
	mustNotContainS(t, out, "data-hui-tabs-stash")
	mustContainS(t, out, `id="one-panel-0" role="tabpanel" tabindex="0">solo<`)
}

func TestTabsContractKnobsCompose(t *testing.T) {
	t.Parallel()
	out := string(Tabs(TabsConfig{
		SignalName: "x", ID: "allthree", StateAttrs: true, VacateHidden: true,
		Tabs: []TabItem{{Label: "A", Content: render.Text("a")}, {Label: "B", Content: render.Text("b")}},
	}))
	mustContainS(t, out, `data-hui-tabs=""`, `aria-labelledby="allthree-tab-1"`, `data-cui-tab-index="1" data-state="inactive" href="#allthree-panel-1" id="allthree-tab-1"`)
}

func TestTabsCSSCoarseTouchTargetAndInsetFocus(t *testing.T) {
	t.Parallel()
	css := tabsCSS(style.Theme{})
	mustContainS(t, css, `@media (hover: hover){[data-cui-comp="fui-tabs"] .fui-tab:not([aria-disabled="true"]):hover`, `[data-cui-comp="fui-tabs"] .fui-tab[aria-disabled="true"]{opacity:var(--opacity-disabled, 0.5);cursor:not-allowed}`, `[data-cui-comp="fui-tabs"]>.fui-tabs-nav>.fui-tab[aria-disabled="true"]{color:GrayText;border-color:GrayText}`, `[data-cui-comp="fui-tabs"]>.fui-tabs-nav>.fui-tab[aria-selected="true"][aria-disabled="true"]{color:GrayText;border-color:Highlight}`, `outline-offset:calc(-1 * var(--stroke-focus-offset, 2px))`, `@media (pointer: coarse){[data-cui-comp="fui-tabs"] .fui-tab{min-block-size:var(--spacing-touch-target, 44px)}}`)
}

func TestTabsItemDisabledAndHref(t *testing.T) {
	t.Parallel()
	out := string(Tabs(TabsConfig{
		SignalName: "svc", ID: "svc",
		Tabs: []TabItem{
			{Label: "Overview", Content: render.Text("one")},
			{Label: "Limits", Href: "/services/api#limits", Content: render.Text("two")},
			{Label: "Audit", Disabled: true, Content: render.Text("three")},
		},
	}))
	mustContainS(t, out, `href="/services/api#limits" id="svc-tab-1"`, `aria-disabled="true" aria-selected="false" class="fui-tab" id="svc-tab-2" role="tab" tabindex="-1">Audit</a>`)
	mustContainS(t, out, `data-cui-tab-index="2" hidden="" id="svc-panel-2"`)
}

func TestTOCPhoneSheetCloseLabel(t *testing.T) {
	t.Parallel()
	out := string(TableOfContents(TOCConfig{Label: "Contenido", CloseLabel: "Cerrar contenido", PhoneSheet: true, Items: []TOCItem{{ID: "intro", Label: "Introducción"}}}))
	if !strings.Contains(out, `aria-label="Cerrar contenido"`) || strings.Contains(out, `aria-label="Close"`) {
		t.Fatalf("phone sheet did not use its localized dismiss label: %s", out)
	}
}

func TestTOCRequiresItems(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() { TableOfContents(TOCConfig{Target: "main"}) })
}

func TestTOCEmitsNavAndServerRenderedList(t *testing.T) {
	t.Parallel()
	h := string(TableOfContents(TOCConfig{Target: "main", Items: []TOCItem{{ID: "overview", Label: "Overview"}, {ID: "details", Label: "Details", Level: 3}}}))
	mustContainS(t, h, "<nav ", `data-cui-comp="ui-toc"`, `aria-label="On this page"`, `data-hui-toc="" data-hui-toc-target="main"`, `<a class="fui-toc__link" href="#overview">Overview</a>`, `class="fui-toc__item fui-toc__item--h3"`)
	mustNotContainS(t, h, "data-cui-toc")
}

func TestTOCDefaultLabel(t *testing.T) {
	t.Parallel()
	mustContain(t, TableOfContents(TOCConfig{Items: []TOCItem{{ID: "a", Label: "A"}}}), `aria-label="On this page"`)
}

func TestTOCStickyClass(t *testing.T) {
	t.Parallel()
	on := string(TableOfContents(TOCConfig{Sticky: true, Items: []TOCItem{{ID: "a", Label: "A"}}}))
	mustContainS(t, on, "fui-toc--sticky")
	mustNotContain(t, TableOfContents(TOCConfig{Items: []TOCItem{{ID: "a", Label: "A"}}}), "fui-toc--sticky")
}

func TestTOCExtraAttrsCannotOverrideOwned(t *testing.T) {
	t.Parallel()
	h := string(TableOfContents(TOCConfig{
		Items: []TOCItem{{ID: "a", Label: "A"}}, Label: "Contents", Sticky: true, Class: "mine",
		ExtraAttrs: map[string]string{"data-test": "hook", "aria-label": "evil", "Class": "evil", "data-hui-toc": "forged"},
	}))
	mustContainS(t, h, `data-test="hook"`, `aria-label="Contents"`, "fui-toc--sticky", "mine")
	mustNotContainS(t, h, `aria-label="evil"`, `class="evil"`, `data-hui-toc="forged"`)
}

func TestTOCPhoneSheetWrapsNav(t *testing.T) {
	t.Parallel()
	items := []TOCItem{{ID: "a", Label: "A"}}
	h := string(TableOfContents(TOCConfig{Items: items, Target: "main", PhoneSheet: true}))
	mustContainS(t, h, `class="cui-phone-sheet cui-phone-sheet--swap-md"`, `popovertarget="fui-toc-sheet"`, `<span class="cui-sheet-pill__label">On this page</span>`, `<div class="cui-phone-sheet__body"><nav aria-label="On this page"`)
	h = string(TableOfContents(TOCConfig{Items: items, ID: "doc-toc", Label: "Sections", Breakpoint: StackBelowLG, PhoneSheet: true}))
	mustContainS(t, h, `cui-phone-sheet--swap-lg`, `id="doc-toc-sheet"`, `<span class="cui-sheet-head__title" id="doc-toc-sheet-title">Sections</span>`)
	mustNotContainS(t, string(TableOfContents(TOCConfig{Items: items})), "cui-phone-sheet")
}

func TestTOCPhoneSheetRefusesUnknownBreakpoint(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() {
		TableOfContents(TOCConfig{Items: []TOCItem{{ID: "a", Label: "A"}}, PhoneSheet: true, Breakpoint: "xl"})
	})
}

func TestTOCCSSStraightRailCoarseTouchAndHoverGuard(t *testing.T) {
	t.Parallel()
	css := sheetCSS(&tocStyle)
	mustContainS(t, css, "border-start-end-radius: var(--radii-sm);", "border-end-end-radius: var(--radii-sm);", "@media (hover: hover)", "outline-offset: calc(-1 * var(--stroke-focus));", "@media (pointer: coarse)", "min-block-size: var(--spacing-touch-target);")
	mustNotContainS(t, css, "border-radius:")
}

func TestToolbarRequiresLabel(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() { Toolbar(ToolbarConfig{Groups: []ToolbarGroup{{Children: []render.HTML{}}}}) })
}

func TestToolbarRequiresAtLeastOneGroup(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() { Toolbar(ToolbarConfig{Label: "x"}) })
}

func TestToolbarEmitsLabelledGroup(t *testing.T) {
	t.Parallel()
	h := string(Toolbar(ToolbarConfig{Label: "Format", Groups: []ToolbarGroup{{Label: "Text", Children: []render.HTML{Button(ButtonConfig{Label: "Bold"})}}}}))
	root := h[:strings.Index(h, ">")+1]
	mustContainS(t, root, `role="group"`, `aria-label="Format"`)
}

func TestToolbarGroupRoleEmittedWhenLabeled(t *testing.T) {
	t.Parallel()
	h := string(Toolbar(ToolbarConfig{
		Label: "x",
		Groups: []ToolbarGroup{
			{Label: "Inline", Children: []render.HTML{Button(ButtonConfig{Label: "B"})}},
			{Children: []render.HTML{Button(ButtonConfig{Label: "X"})}}, // no Label
		},
	}))
	mustContainS(t, h, `role="group"`, `aria-label="Inline"`)
	children := h[strings.Index(h, ">")+1:]
	mustCount(t, children, `role="group"`, 1)
}

func TestToolbarAlignVariantClass(t *testing.T) {
	t.Parallel()
	for _, a := range []string{"center", "end", "between"} {
		h := string(Toolbar(ToolbarConfig{Label: "x", Align: a, Groups: []ToolbarGroup{{Children: []render.HTML{Button(ButtonConfig{Label: "Z"})}}}}))
		mustContainS(t, h, "fui-toolbar--"+a)
	}
}

func TestToolbarRejectsUnknownAlign(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() {
		Toolbar(ToolbarConfig{Label: "x", Align: "bogus", Groups: []ToolbarGroup{{Children: []render.HTML{Button(ButtonConfig{Label: "Z"})}}}})
	})
}

func TestToolbarExtraAttrsCannotOverrideOwned(t *testing.T) {
	t.Parallel()
	h := string(Toolbar(ToolbarConfig{
		Label: "Format", Class: "mine",
		Groups:     []ToolbarGroup{{Children: []render.HTML{Button(ButtonConfig{Label: "B"})}}},
		ExtraAttrs: map[string]string{"data-test": "hook", "role": "evil", "aria-label": "evil", "Class": "evil", "data-cui-comp": "spoof"},
	}))
	root := h[:strings.Index(h, ">")+1]
	mustNotContainS(t, root, "evil", "spoof")
	mustContainS(t, root, `data-test="hook"`, `role="group"`, `aria-label="Format"`, `class="fui-toolbar mine"`)
}

func TestToolbarCSSBetweenSuppressesSeparatorAndGroupsWrap(t *testing.T) {
	t.Parallel()
	css := sheetCSS(&toolbarStyle)
	mustContainS(t, css, "flex-wrap: wrap;", "gap: var(--spacing-md, 8px);", "border-inline-start: var(--stroke-thin, 1px) solid var(--color-border, #E4E4E7);", `[data-cui-comp="ui-toolbar"].fui-toolbar--between > .fui-toolbar__group:has(+ .fui-toolbar__group)::after`, "display: none;", `[data-cui-comp="ui-toolbar"][data-hui-toolbar-ready]`, "position-anchor: --hui-disclosure;")
	btnCSS := buttonStyle.Entry().CSSFor(style.DefaultTheme())
	mustContainS(t, btnCSS, `.fui-button--ghost:hover:not([aria-pressed="true"])`)
}

func TestToolbarCollapsibleEmitsOverflowDisclosureAndPin(t *testing.T) {
	t.Parallel()
	h := string(Toolbar(ToolbarConfig{
		Label: "Formatting", Collapsible: true, OverflowLabel: "More formatting",
		Groups: []ToolbarGroup{
			{Label: "Text", Pin: true, Children: []render.HTML{Button(ButtonConfig{Label: "Bold"})}},
			{Label: "Insert", Children: []render.HTML{Button(ButtonConfig{Label: "Link"})}},
		},
	}))
	mustContainS(t, h, `data-hui-toolbar-overflow=""`, `data-hui-toolbar-pin=""`, `data-hui-toolbar-overflow-menu=""`, `data-hui-toolbar-overflow-panel=""`, `data-hui-disclosure=""`, `data-hui-disclosure-dismiss=""`, `aria-label="More formatting"`, `class="fui-toolbar__overflow"`, `class="fui-toolbar__overflow-trigger"`, `class="fui-toolbar__overflow-panel"`)
}

func assertNodeMatchesHTML(t *testing.T, name string, got, want render.HTML) {
	t.Helper()
	if got != want {
		t.Errorf("%s byte-for-byte mismatch:\ngot:  %s\nwant: %s", name, got, want)
	}
}

func TestCollapsibleRendersATitleOfBlanks(t *testing.T) {
	for _, title := range []string{" ", "\u00a0"} {
		mustContain(t, Collapsible(CollapsibleConfig{Summary: title}, "body"), `<div class="fui-collapsible__content">body</div>`)
	}
	assertPanics(t, "no title", func() { Collapsible(CollapsibleConfig{}, "body") })
	assertPanics(t, "CollapsibleNode with a title of blanks", func() { CollapsibleNode(CollapsibleConfig{Summary: " "}) })
}

func assertPanics(t *testing.T, name string, fn func()) {
	t.Helper()
	defer func() {
		if recover() == nil {
			t.Errorf("%s: expected panic, got none", name)
		}
	}()
	fn()
}

func TestNodeBuildersMatchMarkupContracts(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	testLayoutNodesParity(t)
	testActionNodesParity(t, ctx)
	testDataTableNodesParity(t, ctx)
	testHeroAndStatStripNodesParity(t)
}

func testLayoutNodesParity(t *testing.T) {
	t.Helper()
	childHTML := html.Paragraph(html.TextConfig{}, render.Text("hello"))
	childNode := html.ParagraphNode(html.TextConfig{}, render.TextNode("hello"))

	for _, cfg := range []ContainerConfig{
		{Width: ContainerPage},
		{Width: ContainerNarrow, Class: "x"},
		{Class: " wide "},
		{Pad: ContainerPadPage, Class: " wide "},
		{Start: true, Class: "   "},
		{Width: ContainerWide, Pad: ContainerPadPage, Start: true, ID: "c1", ExtraAttrs: html.Attrs{"aria-label": "Main", "data-z": "1"}},
		{As: "section", Pad: ContainerPadEnd},
		{As: "div onclick=alert(1)"},
		{As: "br"},
	} {
		assertNodeMatchesHTML(t, "ContainerNode", render.Render(ContainerNode(cfg, childNode)), Container(cfg, childHTML))
	}

	for _, cfg := range []StackConfig{
		{Gap: GapSM, Align: AlignCenter, Justify: JustifyBetween, TrimMargins: true, Screen: true, StickyHeader: true, Class: "custom", ID: "st1", ExtraAttrs: html.Attrs{"aria-label": "Col", "data-s": "1"}},
		{Gap: Gap(`sm" data-probe="injected`), Align: Align(`center" onclick="alert(1)`), Justify: Justify(`end" onmouseover="x`)},
		{Gap: Gap("md")},
	} {
		got := render.Render(StackNode(cfg, childNode))
		assertNodeMatchesHTML(t, "StackNode", got, Stack(cfg, childHTML))
		if strings.Contains(string(got), "data-probe=") || strings.Contains(string(got), "onclick=") {
			t.Errorf("StackNode allowed attribute injection: %s", got)
		}
	}

	for _, cfg := range []ClusterConfig{
		{Gap: GapXS, Align: AlignCenter, Justify: JustifyEnd, NoWrap: true, Shrink: true, Class: "row", ID: "cl1", ExtraAttrs: html.Attrs{"aria-label": "Row", "data-c": "2"}},
		{Gap: Gap(`xs" data-probe="injected`)},
	} {
		got := render.Render(ClusterNode(cfg, childNode))
		assertNodeMatchesHTML(t, "ClusterNode", got, Cluster(cfg, childHTML))
		if strings.Contains(string(got), "data-probe=") {
			t.Errorf("ClusterNode allowed attribute injection: %s", got)
		}
	}

	for _, cfg := range []GridConfig{
		{Gap: GapSM, Min: "12rem", Fill: true, Class: "cards", ID: "g1", ExtraAttrs: html.Attrs{"aria-label": "Grid", "data-g": "3"}},
		{Gap: Gap(`sm" data-probe="injected`)},
	} {
		got := render.Render(GridNode(cfg, childNode))
		assertNodeMatchesHTML(t, "GridNode", got, Grid(cfg, childHTML))
		if strings.Contains(string(got), "data-probe=") {
			t.Errorf("GridNode allowed attribute injection: %s", got)
		}
	}

	for _, cfg := range []StatusBadgeConfig{
		{Label: "healthy", Variant: StatusSuccess, Dot: true, Class: "pill", ID: "b1", ExtraAttrs: html.Attrs{"aria-label": "Status", "data-b": "1"}},
		{Label: "pending"},
		{Label: "spaced", Class: " x "},
		{Label: "blank", Class: "   "},
	} {
		assertNodeMatchesHTML(t, "StatusBadgeNode", render.Render(StatusBadgeNode(cfg)), StatusBadge(cfg))
	}
}

func testActionNodesParity(t *testing.T, ctx context.Context) {
	t.Helper()
	for _, cfg := range []ToggleActionConfig{
		{Ctx: ctx, Endpoint: "/api/items/7/favorite", IdleLabel: "Star", CommittedLabel: "Starred", AllowUntoggle: true, Variant: ButtonSecondary, Size: ButtonSizeSmall, ExtraAttrs: html.Attrs{"data-bench-fav": "7", "data-action-mount": "blocked"}},
		{Ctx: ctx, Endpoint: "/api/items/7/favorite", UntoggleEndpoint: "/api/items/7/unfavorite", Method: "PUT", IdleLabel: "Pin", CommittedLabel: "Pinned", Committed: true, Group: "pins", Disabled: true, ID: "pin-7", Class: "extra", FailedText: "Failed!", ExtraAttrs: html.Attrs{"aria-label": "Pin item 7"}},
		{Ctx: ctx, Endpoint: "/api/items/7/star", IdleLabel: "Star", CommittedLabel: "Starred", IdleIcon: render.HTML("<svg></svg>"), CommittedIcon: render.HTML("<svg></svg>")},
	} {
		got := render.Render(ToggleActionNode(cfg))
		assertNodeMatchesHTML(t, "ToggleActionNode", got, ToggleAction(cfg))
		if !strings.Contains(string(got), `data-hui-action-status=""`) {
			t.Errorf("ToggleActionNode missing live status region: %s", got)
		}
	}

	act := interactive.Post("/api/items/7/archive").
		WithConfirmDialog(interactive.Confirm{
			Title:   "Archive svc?",
			Message: "Removes service.",
			Accept:  "Archive",
			Danger:  true,
		}).
		OnSuccessToast("Archived").
		OnSuccess(interactive.Navigate("/first"), interactive.Navigate("/catalog"))

	for _, cfg := range []ButtonConfig{
		{Label: "Archive", Variant: ButtonDanger, Size: ButtonSizeSmall, Action: act, ExtraAttrs: html.Attrs{"data-bench-archive": "7", "data-action-mount": "blocked", "onclick": "alert(1)", "type": "submit"}},
		{Label: "Save", Variant: ButtonPrimary, Type: "submit", QuietUntilDirty: true, Disabled: true, AriaLabel: "Save changes", ID: "save-btn", Class: " wide "},
		{Label: "Override", Variant: ButtonSecondary, Action: interactive.Post("/api/orig"), ExtraAttrs: html.Attrs{"data-cui-rpc": "/api/override", "data-test": "btn", "data-action-mount": "blocked"}},
		{Label: "DualAria", Variant: ButtonSecondary, ExtraAttrs: html.Attrs{"aria-label": "a", "Aria-Label": "b"}},
	} {
		got := render.Render(ButtonNode(cfg))
		assertNodeMatchesHTML(t, "ButtonNode", got, Button(cfg))
		if strings.Contains(string(got), "data-action-mount") || strings.Contains(string(got), "onclick=") {
			t.Errorf("ButtonNode leaked refused attribute: %s", got)
		}
	}
}

func testDataTableNodesParity(t *testing.T, ctx context.Context) {
	t.Helper()
	tableCols := []Column{
		{Key: "sel", Header: "Select", SelectAll: "svc-sel", Phone: PhoneLead},
		{Key: "name", Header: "Service", Sortable: true, RowHeader: true, Phone: PhoneTitle},
		{Key: "latency", Header: "Latency", Sortable: true, Align: "end", Phone: PhoneEnd},
	}
	q := map[string][]string{"q": {"alpha"}}
	for _, resp := range []ResponsiveMode{ResponsiveScroll, ResponsiveCards, ResponsiveRows} {
		htmlDT := DataTableRows(DataTableConfig{
			Ctx:        ctx,
			Caption:    "Services (Prod)",
			Summary:    "1–1 of 1",
			Path:       "/catalog",
			Query:      q,
			SortBy:     "name",
			SortDir:    SortAsc,
			Responsive: resp,
			Flush:      true,
			ID:         "tbl-1",
			Class:      "custom-tbl",
			ExtraAttrs: html.Attrs{"aria-label": "Tbl", "data-t": "1"},
		}, tableCols, []Row{{
			ID: "svc-7",
			Cells: map[string]render.HTML{
				"sel":     render.HTML(`<input type="checkbox">`),
				"name":    html.Link(html.LinkConfig{Href: "/items/7", Text: "Alpha"}),
				"latency": render.Text("12 ms"),
			},
		}})
		nodeDT := render.Render(DataTableNode(DataTableNodeConfig{
			Ctx:        ctx,
			Caption:    "Services (Prod)",
			Summary:    "1–1 of 1",
			Columns:    tableCols,
			Path:       "/catalog",
			Query:      q,
			SortBy:     "name",
			SortDir:    SortAsc,
			Responsive: resp,
			Flush:      true,
			ID:         "tbl-1",
			Class:      "custom-tbl",
			ExtraAttrs: html.Attrs{"aria-label": "Tbl", "data-t": "1"},
			Rows: []NodeRow{{
				ID: "svc-7",
				Cells: []render.Node{
					render.HTML(`<input type="checkbox">`),
					html.LinkNode(html.LinkConfig{Href: "/items/7", Text: "Alpha"}),
					render.Group(render.IntNode(12), render.TextNode(" ms")),
				},
			}},
		}))
		assertNodeMatchesHTML(t, "DataTableNode("+string(resp)+")", nodeDT, htmlDT)

		streamDT := render.Render(DataTableNode(DataTableNodeConfig{
			Ctx:        ctx,
			Caption:    "Services (Prod)",
			Summary:    "1–1 of 1",
			Columns:    tableCols,
			Path:       "/catalog",
			Query:      q,
			SortBy:     "name",
			SortDir:    SortAsc,
			Responsive: resp,
			Flush:      true,
			ID:         "tbl-1",
			Class:      "custom-tbl",
			ExtraAttrs: html.Attrs{"aria-label": "Tbl", "data-t": "1"},
			RowCount:   1,
			RenderRow: func(_ int, rw *DataTableRowWriter) {
				rw.Start("svc-7")
				rw.Cell(0, func(w *render.Buf) { w.WriteString(`<input type="checkbox">`) })
				rw.Cell(1, func(w *render.Buf) { html.LinkNode(html.LinkConfig{Href: "/items/7", Text: "Alpha"}).RenderTo(w) })
				rw.Cell(2, func(w *render.Buf) { w.WriteInt(12); w.WriteString(" ms") })
				rw.End()
			},
		}))
		assertNodeMatchesHTML(t, "DataTableNode.RenderRow("+string(resp)+")", streamDT, htmlDT)
	}
}

func testHeroAndStatStripNodesParity(t *testing.T) {
	t.Helper()
	assertNodeMatchesHTML(t, "HeroNode",
		render.Render(HeroNode(HeroNodeConfig{Eyebrow: "New", Title: "GoFastr &amp; Go", Subtitle: "Fast SSR", Lede: render.HTML(""), Media: render.HTML(""), Footer: render.HTML(""), ExtraAttrs: html.Attrs{"data-h": "1"}})),
		Hero(HeroConfig{Eyebrow: "New", Title: "GoFastr &amp; Go", Subtitle: "Fast SSR", Lede: "", Media: "", Footer: "", ExtraAttrs: html.Attrs{"data-h": "1"}}),
	)
	// ResponsiveCards with missing trailing cell must not emit empty value wrapper.
	missCols := []Column{{Key: "a", Header: "A"}, {Key: "b", Header: "B"}}
	assertNodeMatchesHTML(t, "DataTableNode ResponsiveCards missing cell",
		render.Render(DataTableNode(DataTableNodeConfig{
			Columns:    missCols,
			Responsive: ResponsiveCards,
			Rows:       []NodeRow{{ID: "r1", Cells: []render.Node{render.TextNode("only-a")}}},
		})),
		DataTableRows(DataTableConfig{
			Responsive: ResponsiveCards,
		}, missCols, []Row{{ID: "r1", Cells: map[string]render.HTML{"a": render.Text("only-a")}}}),
	)
	assertNodeMatchesHTML(t, "StatStripNode",
		render.Render(StatStripNode(StatStripNodeConfig{
			Label: "Metrics",
			ID:    "ss1",
			Cells: []render.Node{StatCardNode(StatCardConfig{Label: "RPS", Value: "1,591", Plain: true})},
		})),
		StatStrip(StatStripConfig{
			Label: "Metrics",
			ID:    "ss1",
			Cells: []render.HTML{StatCard(StatCardConfig{Label: "RPS", Value: "1,591", Plain: true})},
		}),
	)
}

func TestNodeBuildersValidationParity(t *testing.T) {
	t.Parallel()
	assertPanics(t, "ToggleActionNode identical labels", func() {
		ToggleActionNode(ToggleActionConfig{Endpoint: "/api/a", IdleLabel: "Star", CommittedLabel: "star"})
	})
	assertPanics(t, "ToggleActionNode bad method", func() {
		ToggleActionNode(ToggleActionConfig{Endpoint: "/api/a", Method: "GET", IdleLabel: "Star", CommittedLabel: "Starred"})
	})
	assertPanics(t, "ToggleActionNode cross-origin endpoint", func() {
		ToggleActionNode(ToggleActionConfig{Endpoint: "https://evil.example/x", IdleLabel: "Star", CommittedLabel: "Starred"})
	})
	assertPanics(t, "ToggleActionNode cross-origin untoggle", func() {
		ToggleActionNode(ToggleActionConfig{Endpoint: "/api/a", UntoggleEndpoint: "https://evil.example/x", IdleLabel: "Star", CommittedLabel: "Starred"})
	})
	assertPanics(t, "ButtonNode cross-origin RPC", func() {
		render.Render(ButtonNode(ButtonConfig{Label: "Go", Action: interactive.Post("https://evil.example/rpc")}))
	})
	assertPanics(t, "ButtonNode disabled in ExtraAttrs", func() {
		render.Render(ButtonNode(ButtonConfig{Label: "Go", ExtraAttrs: html.Attrs{"disabled": ""}}))
	})
	assertPanics(t, "ButtonNode invalid RPC method in Action", func() {
		render.Render(ButtonNode(ButtonConfig{Label: "Go", ExtraAttrs: html.Attrs{"data-cui-rpc": "/api/a", "data-cui-rpc-method": "TRACE"}}))
	})
	assertPanics(t, "DataTableNode missing column key", func() {
		DataTableNode(DataTableNodeConfig{Columns: []Column{{Header: "NoKey"}}})
	})
	assertPanics(t, "DataTableNode CaptionHidden without Caption", func() {
		DataTableNode(DataTableNodeConfig{Columns: []Column{{Key: "a", Header: "A"}}, CaptionHidden: true})
	})
	assertPanics(t, "DataTableNode ResponsiveRows without PhoneTitle", func() {
		DataTableNode(DataTableNodeConfig{Columns: []Column{{Key: "a", Header: "A"}}, Responsive: ResponsiveRows})
	})
	assertPanics(t, "DataTableNode external Path", func() {
		DataTableNode(DataTableNodeConfig{Columns: []Column{{Key: "a", Header: "A", Sortable: true}}, Path: "https://evil.example/x"})
	})
	assertPanics(t, "DataTableNode Path with query", func() {
		DataTableNode(DataTableNodeConfig{Columns: []Column{{Key: "a", Header: "A", Sortable: true}}, Path: "/catalog?x=1"})
	})
	assertPanics(t, "DataTableNode duplicate column keys", func() {
		DataTableNode(DataTableNodeConfig{Columns: []Column{{Key: "a", Header: "A"}, {Key: "a", Header: "B"}}})
	})
	assertPanics(t, "CardNode HeadingLevel 7", func() {
		CardNode(CardNodeConfig{Heading: "Hi", HeadingLevel: 7})
	})
	assertPanics(t, "CollapsibleNode newline Name", func() {
		CollapsibleNode(CollapsibleConfig{Summary: "Specs", Name: "bad\nname"})
	})
	assertPanics(t, "StatCardNode invalid Direction", func() {
		StatCardNode(StatCardConfig{Label: "L", Value: "1", Direction: "sideways"})
	})
}

func TestBlockNodesMatchHTMLBuilders(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cardHTML := Card(CardConfig{
		Heading:      "Alpha",
		HeadingLevel: 1,
		Description:  "Compute service",
		ID:           "svc-card",
		ExtraAttrs:   html.Attrs{"aria-label": "Service", "data-card": "1"},
		Action:       StatusBadge(StatusBadgeConfig{Label: "live", Variant: StatusSuccess}),
	}, html.Paragraph(html.TextConfig{}, render.Text("hello")))
	cardNodeHTML := render.Render(CardNode(CardNodeConfig{
		Heading:      "Alpha",
		HeadingLevel: 1,
		Description:  "Compute service",
		ID:           "svc-card",
		ExtraAttrs:   html.Attrs{"aria-label": "Service", "data-card": "1"},
		Action:       StatusBadgeNode(StatusBadgeConfig{Label: "live", Variant: StatusSuccess}),
	}, html.ParagraphNode(html.TextConfig{}, render.TextNode("hello"))))
	assertNodeMatchesHTML(t, "CardNode", cardNodeHTML, cardHTML)
	assertNodeMatchesHTML(t, "CardNode empty slots",
		render.Render(CardNode(CardNodeConfig{Heading: "Empty", Action: render.HTML(""), Footer: render.HTML("")}, render.HTML(""))),
		Card(CardConfig{Heading: "Empty"}, ""),
	)
	for _, cls := range []string{" x ", "   "} {
		assertNodeMatchesHTML(t, "CardNode trimmed class",
			render.Render(CardNode(CardNodeConfig{Heading: "Trim", Class: cls}, render.TextNode("body"))),
			Card(CardConfig{Heading: "Trim", Class: cls}, render.Text("body")),
		)
		assertNodeMatchesHTML(t, "StatCardNode trimmed class",
			render.Render(StatCardNode(StatCardConfig{Label: "Latency", Value: "12 ms", Class: cls})),
			StatCard(StatCardConfig{Label: "Latency", Value: "12 ms", Class: cls}),
		)
	}

	colHTML := Collapsible(CollapsibleConfig{Summary: "Specs", ID: "spec-1", Open: true, Name: "grp", ExtraAttrs: html.Attrs{"aria-label": "Specs", "data-c": "1"}}, html.Paragraph(html.TextConfig{}, render.Text("details")))
	colNodeHTML := render.Render(CollapsibleNode(CollapsibleConfig{Summary: "Specs", ID: "spec-1", Open: true, Name: "grp", ExtraAttrs: html.Attrs{"aria-label": "Specs", "data-c": "1"}}, html.ParagraphNode(html.TextConfig{}, render.TextNode("details"))))
	assertNodeMatchesHTML(t, "CollapsibleNode", colNodeHTML, colHTML)
	assertNodeMatchesHTML(t, "CollapsibleNode empty",
		render.Render(CollapsibleNode(CollapsibleConfig{Summary: "Empty"}, render.HTML(""))),
		Collapsible(CollapsibleConfig{Summary: "Empty"}, ""),
	)
	assertNodeMatchesHTML(t, "CollapsibleNode owned",
		render.Render(CollapsibleNode(CollapsibleConfig{Summary: "Owned"}, headless.Own(render.HTML("<p>owned</p>")))),
		Collapsible(CollapsibleConfig{Summary: "Owned"}, headless.Own(render.HTML("<p>owned</p>"))),
	)

	scHTML := StatCard(StatCardConfig{Label: "Latency", Value: "12 ms", Plain: true, ID: "sc-1", ExtraAttrs: html.Attrs{"aria-label": "Latency", "data-sc": "1"}})
	scNodeHTML := render.Render(StatCardNode(StatCardConfig{Label: "Latency", Value: "12 ms", Plain: true, ID: "sc-1", ExtraAttrs: html.Attrs{"aria-label": "Latency", "data-sc": "1"}}))
	assertNodeMatchesHTML(t, "StatCardNode", scNodeHTML, scHTML)

	mdHTML := Markdown(MarkdownConfig{Ctx: ctx, Source: "# Title\n\nHello **world**."})
	mdNodeHTML := render.Render(MarkdownNode(MarkdownConfig{Ctx: ctx, Source: "# Title\n\nHello **world**."}))
	assertNodeMatchesHTML(t, "MarkdownNode", mdNodeHTML, mdHTML)

	codeBlockIDRe := regexp.MustCompile(`ui-code-block-[0-9]+`)
	mdCodeHTML := render.HTML(codeBlockIDRe.ReplaceAllString(string(Markdown(MarkdownConfig{Ctx: ctx, Source: "```go\nfmt.Println(1)\n```"})), "ui-code-block-N"))
	mdCodeNode := render.HTML(codeBlockIDRe.ReplaceAllString(string(render.Render(MarkdownNode(MarkdownConfig{Ctx: ctx, Source: "```go\nfmt.Println(1)\n```"}))), "ui-code-block-N"))
	assertNodeMatchesHTML(t, "MarkdownNode fenced code", mdCodeNode, mdCodeHTML)
}

func TestContainerNodeTagSafetyAndWidths(t *testing.T) {
	t.Parallel()
	cases := []ContainerConfig{
		{Width: ContainerNarrow},
		{Width: ContainerWide, Pad: ContainerPadPage, Start: true, Class: "extra"},
		{Width: ContainerPage, As: "section", ID: "sec"},
		{As: "div onclick=alert(1)"},
	}
	for _, cfg := range cases {
		want := Container(cfg, render.HTML("<p>body</p>"))
		got := render.Render(ContainerNode(cfg, render.HTML("<p>body</p>")))
		assertNodeMatchesHTML(t, "ContainerNode", got, want)
		if strings.Contains(string(got), "onclick=") {
			t.Errorf("ContainerNode allowed unsafe tag injection: %s", got)
		}
	}
}

func TestButtonNodeActionExtraAttrsOverride(t *testing.T) {
	t.Parallel()
	cfg := ButtonConfig{
		Label:   "Save",
		Variant: ButtonPrimary,
		Action:  interactive.Post("/api/orig"),
		ExtraAttrs: html.Attrs{
			"data-cui-rpc": "/api/override",
			"data-test":    "btn",
		},
	}
	assertNodeMatchesHTML(t, "ButtonNode override", render.Render(ButtonNode(cfg)), Button(cfg))
}

func TestDataTableNodeSortableHeaders(t *testing.T) {
	t.Parallel()
	q := map[string][]string{"q": {"alpha"}}
	cols := []Column{
		{Key: "name", Header: "Name", Sortable: true, RowHeader: true},
		{Key: "latency", Header: "Latency", Sortable: true, Align: "right"},
	}
	want := DataTableRows(DataTableConfig{
		Caption: "Services",
		Path:    "/catalog",
		Query:   q,
		SortBy:  "name",
		SortDir: SortAsc,
	}, cols, []Row{
		{ID: "r1", Cells: map[string]render.HTML{"name": render.Text("Alpha"), "latency": render.Text("12ms")}},
	})
	got := render.Render(DataTableNode(DataTableNodeConfig{
		Caption: "Services",
		Columns: cols,
		Rows: []NodeRow{
			{ID: "r1", Cells: []render.Node{render.TextNode("Alpha"), render.TextNode("12ms")}},
		},
		Path:    "/catalog",
		Query:   q,
		SortBy:  "name",
		SortDir: SortAsc,
	}))
	assertNodeMatchesHTML(t, "DataTableNode sortable", got, want)

	assertPanics(t, "DataTableNode surplus cells", func() {
		_ = render.Render(DataTableNode(DataTableNodeConfig{
			Caption: "Services",
			Columns: cols,
			Rows: []NodeRow{
				{ID: "r1", Cells: []render.Node{render.TextNode("Alpha"), render.TextNode("12ms"), render.TextNode("extra")}},
			},
		}))
	})
}

func TestEmptyLazyNodesMatchHTMLBuildersAndRenderOnce(t *testing.T) {
	t.Parallel()
	noop := render.Func(func(*render.Buf) {})
	heroWant := Hero(HeroConfig{
		Eyebrow:  "Ops",
		Title:    "Fallback Hero",
		Subtitle: "Fallback subtitle",
	})
	heroGot := render.Render(HeroNode(HeroNodeConfig{
		Eyebrow:  "Ops",
		Title:    "Fallback Hero",
		Subtitle: "Fallback subtitle",
		Lede:     render.Group(),
		Media:    render.TextNode(""),
		Actions:  []render.Node{noop, render.Group()},
		Footer:   noop,
	}))
	assertNodeMatchesHTML(t, "HeroNode empty lazy slots", heroGot, heroWant)

	calls := 0
	ledeOnce := render.Func(func(w *render.Buf) {
		calls++
		w.WriteString("once")
	})
	_ = render.Render(HeroNode(HeroNodeConfig{Title: "Once", Lede: ledeOnce}))
	if calls != 1 {
		t.Errorf("HeroNode rendered lazy Lede %d times, want 1", calls)
	}

	cardWant := Card(CardConfig{Heading: "Empty Lazy", Description: "Desc"})
	cardGot := render.Render(CardNode(CardNodeConfig{
		Heading:        "Empty Lazy",
		Description:    "Desc",
		Header:         render.Group(),
		HeadingContent: render.TextNode(""),
		Action:         noop,
		Footer:         render.Group(),
	}))
	assertNodeMatchesHTML(t, "CardNode empty lazy slots", cardGot, cardWant)

	statCfg := StatCardConfig{Label: "Latency", Value: "4ms", Plain: true, Tile: false, Class: "metric"}
	assertNodeMatchesHTML(t, "StatCardNode plain+class", render.Render(StatCardNode(statCfg)), StatCard(statCfg))
}

func TestDataTableNodeOwnership(t *testing.T) {
	t.Parallel()
	cols := []Column{{Key: "a", Header: "A", Phone: PhoneTitle}, {Key: "b", Header: "B"}}
	for _, mode := range []ResponsiveMode{"", ResponsiveCards, ResponsiveRows} {
		for _, value := range []render.HTML{"", "filled"} {
			cfg := DataTableConfig{Caption: "Records", Responsive: mode}
			want := DataTableRows(cfg, cols, []Row{
				{ID: "blank"}, {ID: "explicit", Cells: map[string]render.HTML{"a": "", "b": ""}},
				{ID: "partial", Cells: map[string]render.HTML{"b": value}},
			})
			calls := 0
			empty := render.Func(func(*render.Buf) { calls++ })
			node := DataTableNodeConfig{Caption: cfg.Caption, Responsive: mode, Columns: cols, Rows: []NodeRow{
				{ID: "blank"}, {ID: "explicit", Cells: []render.Node{render.HTML(""), empty}},
				{ID: "partial", Cells: []render.Node{nil, value}},
			}}
			assertNodeMatchesHTML(t, "declarative "+string(mode), render.Render(DataTableNode(node)), want)
			node.RowCount = len(node.Rows)
			node.RenderRow = func(i int, rw *DataTableRowWriter) {
				rw.Start(node.Rows[i].ID)
				for j, cell := range node.Rows[i].Cells {
					if cell != nil {
						rw.Cell(j, cell.RenderTo)
					}
				}
				rw.End()
			}
			assertNodeMatchesHTML(t, "streamed "+string(mode), render.Render(DataTableNode(node)), want)
			if calls != 2 {
				t.Errorf("rendered empty lazy cells %d times, want once per table", calls)
			}
		}
	}
}

func TestDrawerBarCloseAtInlineEnd(t *testing.T) {
	t.Parallel()
	out := string(DrawerBar(DrawerBarConfig{
		Path:    "/r/2",
		Prev:    "/r/1",
		Next:    "/r/3",
		CopyURL: "http://x/r/2",
		PageURL: "/r/2",
	}))
	closeAt := strings.Index(out, "data-cui-intercept-close")
	for _, part := range []string{"fui-drawer-bar__path", `href="/r/1"`, `href="/r/3"`, `aria-label="Copy link"`, "data-cui-intercept-page"} {
		if at := strings.LastIndex(out, part); at < 0 || at > closeAt {
			t.Errorf("%s is at %d, want before the close button at %d:\n%s", part, at, closeAt, out)
		}
	}
}

func TestCardNodeStreamsPlainCardsAndFallsBackForLinkedOnes(t *testing.T) {
	t.Parallel()
	plain := string(render.Render(CardNode(CardNodeConfig{Heading: "Plan", Article: true, Variant: CardOutlined, Footer: render.Text("foot")}, render.Text("body"))))
	fatalIf(t, plain != `<article class="fui-card fui-card--outlined" data-cui-comp="ui-card"><div class="fui-card__header" data-cui-internal=""><h3 class="fui-card__heading">Plan</h3></div><div class="fui-card__body">body</div><div class="fui-card__footer">foot</div></article>`, "plain card = %s", plain)
	linked := render.Render(CardNode(CardNodeConfig{Heading: "Plan", Href: "/plan", Footer: render.Text("foot")}, render.Text("body")))
	fatalIf(t, linked != Card(CardConfig{Heading: "Plan", Href: "/plan", Footer: "foot"}, "body"), "a linked CardNode drew %s, not what Card draws", linked)
	mustContain(t, linked, `<a class="fui-card fui-card--interactive" href="/plan"`)
	bare := string(render.Render(CardNode(CardNodeConfig{}, render.Text("body"))))
	mustNotContainS(t, bare, "fui-card__header", "fui-card__footer")
}
