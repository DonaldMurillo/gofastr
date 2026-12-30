package ui

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui/icons"
)

func TestAuthCardRendersTitleAndFooter(t *testing.T) {
	t.Parallel()
	h := AuthCard(AuthCardConfig{Title: "Sign in", Footer: render.Text("No account?")})
	mustContain(t, h, `data-cui-comp="ui-auth-card"`, "fui-auth-card__title", "Sign in", "No account?")
}

func TestAuthCardExtraAttrsOnRoot(t *testing.T) {
	t.Parallel()
	h := AuthCard(AuthCardConfig{Title: "Sign in", ExtraAttrs: map[string]string{"data-test": "hook"}})
	wantRootHook(t, string(h), "root")
}

func TestAuthCardNoticeIsStatus(t *testing.T) {
	t.Parallel()
	h := string(AuthCard(AuthCardConfig{Title: "Sign in", Notice: render.Text("Account created.")}))
	mustContain(t, render.HTML(h), `class="fui-auth-card__notice" role="status"`, "Account created.")
	mustNotContainS(t, h, "fui-auth-card__alert", `role="alert"`)
	if !regexp.MustCompile(`<h1[^>]*data-cui-internal`).MatchString(h) {
		t.Errorf("a notice-only card must mark the title internal:\n%s", h)
	}
	if regexp.MustCompile(`<div[^>]*fui-auth-card__panel[^>]*data-cui-internal|<div[^>]*data-cui-internal[^>]*fui-auth-card__panel`).MatchString(h) {
		t.Errorf("a notice-only card must leave the panel unmarked:\n%s", h)
	}
}

func TestCardHeadingHrefStretchesTheHeadingLink(t *testing.T) {
	t.Parallel()
	h := string(Card(CardConfig{Heading: "Release", HeadingHref: "/blog/r", Article: true, Footer: render.HTML(`<button type="button">Share</button>`)}, render.Text("body")))
	mustContainS(t, h, `<article class="fui-card fui-card--interactive fui-card--stretched"`, `<a class="fui-card__heading-link" href="/blog/r">Release</a>`)
	css := flatCSS(cardCSS(style.DefaultTheme()))
	mustContainS(t, css, `:where([data-cui-comp="ui-card"].fui-card--stretched) { position: relative; }`, `.fui-card--stretched .fui-card__heading-link::after { content: ""; position: absolute; inset: 0;`, `.fui-card--stretched :is(.fui-card__action, .fui-card__footer),`, `z-index: 1;`, `.fui-card--stretched:has(.fui-card__heading-link:focus-visible) {`)
}

func TestCardHeadingHrefRefusesHeader(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() { Card(CardConfig{Heading: "x", HeadingHref: "/b", Header: render.HTML(`<p>own header</p>`)}) })
}

func TestCardRendersHeadingAndBody(t *testing.T) {
	t.Parallel()
	h := Card(CardConfig{Heading: "Recent activity"}, render.Text("BODY"))
	mustContain(t, h, `data-cui-comp="ui-card"`, "fui-card__heading", "Recent activity", "BODY")
}

func TestCardVariantsEmitClasses(t *testing.T) {
	t.Parallel()
	cases := map[CardVariant]string{CardOutlined: "fui-card--outlined", CardFlat: "fui-card--flat"}
	for v, want := range cases {
		h := Card(CardConfig{Variant: v, Heading: "x"})
		mustContain(t, h, want)
	}
}

func TestCardElevatedHasNoModifier(t *testing.T) {
	t.Parallel()
	h := Card(CardConfig{Heading: "x"})
	fatalIf(t, strings.Contains(string(h), "fui-card--outlined") || strings.Contains(string(h), "fui-card--flat"), "default elevated variant must emit no modifier:\n%s", h)
}

func TestCardInteractiveBecomesAnchor(t *testing.T) {
	t.Parallel()
	h := Card(CardConfig{Heading: "Click me", Href: "/x"})
	mustContain(t, h, `href="/x"`, "fui-card--interactive")
}

func TestCardCustomHeaderReplacesAutoBlock(t *testing.T) {
	t.Parallel()
	h := Card(CardConfig{Header: render.Text("CUSTOM_HEADER")}, render.Text("body"))
	mustContain(t, h, "CUSTOM_HEADER")
	mustNotContain(t, h, "fui-card__heading")
}

func TestCardFooterRendersWhenSet(t *testing.T) {
	t.Parallel()
	h := Card(CardConfig{Heading: "x", Footer: render.Text("FOOTER")}, render.Text("body"))
	mustContain(t, h, "fui-card__footer", "FOOTER")
}

func TestCardWithoutHeadingFallsBackToDiv(t *testing.T) {
	t.Parallel()
	h := Card(CardConfig{}, render.Text("body"))
	mustNotContain(t, h, "aria-labelledby")
	mustContain(t, h, `data-cui-comp="ui-card"`)
}

func TestCardExtraAttrsOnEveryRootShape(t *testing.T) {
	t.Parallel()
	extra := map[string]string{"data-test": "hook"}
	for _, h := range map[string]render.HTML{
		"div":     Card(CardConfig{ExtraAttrs: extra}),
		"section": Card(CardConfig{Heading: "x", ExtraAttrs: extra}),
		"anchor":  Card(CardConfig{Href: "/a", ExtraAttrs: extra}),
	} {
		root := string(h)[:strings.Index(string(h), ">")+1]
		mustContainS(t, root, `data-test="hook"`)
	}
}

func TestCardExtraAttrsCannotOverrideOwned(t *testing.T) {
	t.Parallel()
	h := Card(CardConfig{Href: "/real", Class: "mine", ExtraAttrs: map[string]string{"Class": "evil", "href": "javascript:alert(1)", "data-cui-comp": "spoof"}})
	root := string(h)[:strings.Index(string(h), ">")+1]
	mustNotContainS(t, root, "evil", "javascript:", "spoof")
	mustContain(t, h, `href="/real"`)
}

func TestCardHeadingContentRendersInTheHeadingElement(t *testing.T) {
	t.Parallel()
	h := string(Card(CardConfig{HeadingLevel: 2, HeadingContent: render.HTML(`<span data-slot="x"></span>`)}, render.Text("BODY")))
	want := `<h2 class="fui-card__heading"><span data-slot="x"></span></h2>`
	fatalIf(t, !strings.Contains(h, want), "card = %s\nwant it to contain %s", h, want)
	both := string(Card(CardConfig{Heading: "x", HeadingContent: render.HTML("<b>y</b>")}))
	if !strings.Contains(both, `<h3 class="fui-card__heading"><b>y</b></h3>`) || strings.Contains(both, ">x<") {
		t.Fatalf("HeadingContent must win over Heading: %s", both)
	}
}

func TestCardLinkWithHeadingContentIsNotInternal(t *testing.T) {
	t.Parallel()
	h := string(Card(CardConfig{Href: "/x", HeadingContent: render.HTML(`<span class="mine">x</span>`)}))
	mustNotContainS(t, h, "data-cui-internal")
	if plain := string(Card(CardConfig{Href: "/x", Heading: "x"})); !strings.Contains(plain, "data-cui-internal") {
		t.Fatalf("a link card with only its own markup lost its internal mark: %s", plain)
	}
}

func TestCardTextWrapsLongTokens(t *testing.T) {
	t.Parallel()
	css := cardCSS(style.Theme{})
	for _, sel := range []string{".fui-card__heading {", ".fui-card__description {"} {
		i := strings.Index(css, sel)
		fatalIf(t, i < 0, "card CSS missing %s", sel)
		block := css[i : i+strings.Index(css[i:], "}")]
		mustContainS(t, block, "overflow-wrap: anywhere")
	}
}

func TestCardHeadingIDFollowsID(t *testing.T) {
	t.Parallel()
	h := string(Card(CardConfig{ID: "pay", Heading: "Payments", HeadingLevel: 2}))
	mustContainS(t, h, `id="pay-title"`, ">Payments</h2>")
	mustNotContainS(t, string(Card(CardConfig{Heading: "Payments"})), "-title")
}

func TestCollapsibleRegistersCSS(t *testing.T) {
	t.Parallel()
	css := collapsibleStyle.Entry().CSSFor(style.Theme{})
	mustContainS(t, css, `[data-cui-comp="fui-collapsible"]`, ".fui-collapsible__summary", ".fui-collapsible__content")
}

func TestCollapsibleUsesCanonicalThemeTokens(t *testing.T) {
	t.Parallel()
	css := collapsibleStyle.Entry().CSSFor(style.DefaultTheme())
	mustContainS(t, css, "var(--color-border", "var(--color-text", "var(--color-text-muted", "var(--duration-fast", "var(--easing-ease-out")
	mustContainS(t, css, "var(--fui-border, var(--color-border", "var(--fui-foreground, var(--color-text", "var(--fui-muted, var(--color-text-muted")
	assertBridgeChainsToCanonical(t, "collapsible", css)
}

func TestCollapsibleIsAccordionRow(t *testing.T) {
	t.Parallel()
	css := collapsibleStyle.Entry().CSSFor(style.DefaultTheme())
	mustContainS(t, css, `[data-cui-comp="fui-collapsible"]{border-bottom:var(--stroke-thin, 1px) solid`)
	mustNotContainS(t, css, `fui-collapsible"]{border:1px`, `content:"\25B8"`, "--easing-standard")
}

func TestCollapsibleBasic(t *testing.T) {
	t.Parallel()
	h := Collapsible(CollapsibleConfig{Summary: "Details"}, render.Text("body content"))
	s := string(h)
	mustContain(t, h, "<details", "<summary", "Details", "body content", `class="fui-collapsible"`, `data-cui-comp="fui-collapsible"`, `fui-collapsible__summary`, `fui-collapsible__content`)
	mustContain(t, h, "</details>")

	mustNotContainS(t, s, " open")
}

func TestCollapsibleOpen(t *testing.T) {
	t.Parallel()
	h := Collapsible(CollapsibleConfig{Summary: "Expanded", Open: true}, render.Text("visible"))
	s := string(h)
	idx := strings.Index(s, "<details ")
	fatalIf(t, idx < 0, "expected <details element\ngot: %s", s)
	end := strings.Index(s[idx:], ">")
	fragment := s[idx : idx+end]
	mustContainS(t, fragment, " open")
}

func TestCollapsibleDisclosure(t *testing.T) {
	t.Parallel()
	h := Collapsible(CollapsibleConfig{Summary: "Section"}, render.Text("content"))

	mustContain(t, h, "data-hui-disclosure")
}

func TestCollapsibleMissingSummary(t *testing.T) {
	t.Parallel()
	defer func() {
		r := recover()
		fatalIf(t, r == nil, "expected panic when Summary is empty")
		msg, ok := r.(string)
		fatalIf(t, !ok, "expected string panic, got %T: %v", r, r)
		mustContainS(t, msg, "Summary")
	}()
	Collapsible(CollapsibleConfig{Summary: ""}, render.Text("body"))
}

func TestCollapsibleCustomClassAndID(t *testing.T) {
	t.Parallel()
	h := Collapsible(CollapsibleConfig{Summary: "Custom", Class: "extra-class", ID: "my-collapsible"}, render.Text("content"))
	s := string(h)
	mustContainS(t, s, "extra-class", `id="my-collapsible"`)
}

func TestCollapsibleExtraAttrsOnRoot(t *testing.T) {
	t.Parallel()
	h := Collapsible(CollapsibleConfig{Summary: "S", ExtraAttrs: map[string]string{"data-test": "hook"}})
	wantRootHook(t, string(h), "details root")
}

func TestCollapsibleNameGroupsSections(t *testing.T) {
	t.Parallel()
	h := Collapsible(CollapsibleConfig{Summary: "Billing", Name: "faq"})
	root := string(h)[:strings.Index(string(h), ">")+1]
	mustContainS(t, root, `name="faq"`)
}

func TestDenseRecordSemantics(t *testing.T) {
	t.Parallel()
	row := string(Card(CardConfig{Variant: CardRow, Href: "/issues/1", Heading: "ISS-1", Description: "Fix invoice"}, render.Text("Open")))
	mustContainS(t, row, `href="/issues/1"`, `<h3`, "ISS-1", "Fix invoice", "Open")
	fields := string(DetailList(DetailListConfig{Inline: true, Items: []DetailItem{{Label: "Assignee", Value: render.Text("Ada")}}}))
	fatalIf(t, !strings.Contains(fields, "<dt") || !strings.Contains(fields, "<dd"), "inline fields lost description semantics: %s", fields)
}

func TestCompactComponentsKeepAccessibleNames(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		body render.HTML
		want string
	}{
		{"title", PageHeader(PageHeaderConfig{Title: "Article", Compact: true}), "Article"},
		{"section", Section(SectionConfig{Heading: "Release", Compact: true}), `aria-labelledby="release-title"`},
		{"toolbar", Toolbar(ToolbarConfig{Label: "Record actions", Plain: true, Groups: []ToolbarGroup{{Children: []render.HTML{Button(ButtonConfig{Label: "Save"})}}}}), `aria-label="Record actions"`},
		{"banner", Banner(BannerConfig{Title: "Released", Strip: true}), `role="status"`},
		{"filter", FilterToolbar(FilterToolbarConfig{Action: "/records", Compact: true, Search: &FilterSearch{Name: "q", Value: "invoice"}}), `method="GET"`},
		{"paragraphs", Stack(StackConfig{TrimMargins: true}, render.Tag("p", nil, render.Text("Description"))), "<p>Description</p>"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) { mustContainS(t, string(c.body), c.want) })
	}
}

func TestContainerPadModifierClass(t *testing.T) {
	t.Parallel()
	cases := map[ContainerPad]string{ContainerPadPage: "fui-container--pad-page", ContainerPadEnd: "fui-container--pad-end"}
	for p, cls := range cases {
		h := string(Container(ContainerConfig{Pad: p, Class: "x"}))
		mustContainS(t, h, `class="fui-container `+cls+` x"`)
	}
	mustNotContainS(t, string(Container(ContainerConfig{})), "--pad-")
	css := sheetCSS(&containerStyle)
	mustContainS(t, css, ".fui-container--pad-page { padding-block: var(--ui-container-pad-start, clamp(40px, 6vw, 64px)) var(--ui-container-pad-end, clamp(48px, 7vw, 80px)); }", ".fui-container--pad-end { padding-block-end: var(--ui-container-pad-end, clamp(48px, 7vw, 80px)); }")
	defer func() { _ = recover() }()
	Container(ContainerConfig{Pad: "loose"})
	t.Error("an unknown Pad should panic")
}

func TestContainerDefaultsToDiv(t *testing.T) {
	t.Parallel()
	mustContain(t, Container(ContainerConfig{}, render.Text("body")), "<div ", "body")
}

func TestContainerAsTagOverride(t *testing.T) {
	t.Parallel()
	mustContain(t, Container(ContainerConfig{As: "main"}, render.Text("x")), "<main ")
}

func TestContainerWidthVariantClass(t *testing.T) {
	t.Parallel()
	cases := map[ContainerWidth]string{ContainerNarrow: "fui-container--narrow", ContainerWide: "fui-container--wide", ContainerFull: "fui-container--full"}
	for w, cls := range cases {
		h := string(Container(ContainerConfig{Width: w}))
		mustContainS(t, h, cls)
	}
}

func TestEveryContainerWidthHasARule(t *testing.T) {
	t.Parallel()
	css := sheetCSS(&containerStyle)
	want := map[ContainerWidth]string{
		ContainerNarrow: "max-inline-size: var(--size-narrow-width", ContainerWide: "max-inline-size: var(--size-wide-width",
		ContainerPage: "max-inline-size: calc(var(--size-page-width", ContainerFull: "max-inline-size: none",
	}
	for w, decl := range want {
		cls := ".fui-container--" + string(w)
		mustContainS(t, string(Container(ContainerConfig{Width: w})), cls[1:])
		i := strings.Index(css, cls+" {")
		if i < 0 {
			t.Errorf("Width=%q: no %s rule in the container CSS", w, cls)
			continue
		}
		mustContainS(t, css[i:i+strings.Index(css[i:], "}")], decl)
	}
}

func TestContainerDefaultWidthEmitsNoModifier(t *testing.T) {
	t.Parallel()
	mustNotContain(t, Container(ContainerConfig{}), "fui-container--")
}

func TestContainerRejectsUnknownWidth(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() { Container(ContainerConfig{Width: ContainerWidth("huge")}) })
}

func TestContainerExtraAttrsCannotOverrideOwned(t *testing.T) {
	t.Parallel()
	h := Container(ContainerConfig{ID: "real", ExtraAttrs: map[string]string{"data-test": "hook", "id": "evil", "Class": "evil"}}, render.Text("x"))
	root := string(h)[:strings.Index(string(h), ">")+1]
	mustContainS(t, root, `data-test="hook"`, `id="real"`, "fui-container")
	mustNotContainS(t, root, "evil")
}

func TestContainerQueryOptIn(t *testing.T) {
	t.Parallel()
	mustNotContainS(t, string(Container(ContainerConfig{})), "fui-container--query")
	h := string(Container(ContainerConfig{Width: ContainerNarrow, Query: true, Class: "card-slot"}, render.Text("x")))
	mustContainS(t, h, "fui-container--query card-slot")
	nodeHTML := string(render.Render(ContainerNode(ContainerConfig{Width: ContainerNarrow, Query: true, Class: "card-slot"}, render.Text("x"))))
	mustTrue(t, nodeHTML == h, "ContainerNode mismatch with Container:\nnode: %s\nhtml: %s", nodeHTML, h)
	css := sheetCSS(&containerStyle)
	mustContainS(t, css, `.fui-container--query { container-type: inline-size; }`)
}

func renderRow(t *testing.T, cfg ContentRowConfig, main render.HTML) string {
	t.Helper()
	nav, err := component.SafeRenderCtx(context.Background(), Sidebar(SidebarConfig{NavLabel: "Projects", Items: []SidebarItem{{Label: "Project", Href: "/p"}}}))
	fatalIf(t, err != nil, "sidebar render: %v", err)
	cfg.Sidebar = nav
	return string(ContentRow(cfg, main))
}

func TestContentRowNavColumnIsTheSidebarLandmark(t *testing.T) {
	t.Parallel()
	out := renderRow(t, ContentRowConfig{}, render.Text("main"))
	mustContainS(t, out, `aria-label="Sidebar" class="fui-content-row__nav"`)
	mustCount(t, out, `<nav aria-label=`, 2)
	out = renderRow(t, ContentRowConfig{NavLabel: "Projects nav"}, render.Text("main"))
	mustContainS(t, out, `aria-label="Projects nav" class="fui-content-row__nav"`)
}

func TestContentRowViewportAsideIsFocusable(t *testing.T) {
	t.Parallel()
	out := renderRow(t, ContentRowConfig{Viewport: true, Aside: render.Text("activity")}, render.Text("main"))
	if !regexp.MustCompile(`<aside [^>]*tabindex="0"`).MatchString(out) {
		t.Errorf("a Viewport aside should be focusable:\n%s", out)
	}
	out = renderRow(t, ContentRowConfig{Aside: render.Text("activity")}, render.Text("main"))
	if regexp.MustCompile(`<aside [^>]*tabindex=`).MatchString(out) {
		t.Errorf("a default aside should add no tab stop:\n%s", out)
	}
}

func TestContentRowAsideLandmark(t *testing.T) {
	t.Parallel()
	out := renderRow(t, ContentRowConfig{Aside: render.Text("activity")}, render.Text("main"))
	mustContainS(t, out, `<aside aria-label="Context" class="fui-content-row__aside"`)
	out = renderRow(t, ContentRowConfig{Aside: render.Text("x"), AsideLabel: "Activity"}, render.Text("main"))
	mustContainS(t, out, `<aside aria-label="Activity" class="fui-content-row__aside"`)
	out = renderRow(t, ContentRowConfig{}, render.Text("main"))
	mustNotContainS(t, out, "<aside")
}

func TestContentRowWorkspaceOnlyWithToolbar(t *testing.T) {
	t.Parallel()
	out := renderRow(t, ContentRowConfig{}, render.Text("main"))
	mustNotContainS(t, out, "fui-content-row__workspace")
	out = renderRow(t, ContentRowConfig{Toolbar: render.Text("crumbs")}, render.Text("main"))
	mustContainS(t, out, `<div class="fui-content-row__workspace">`, `class="fui-content-row__toolbar"`)
}

func TestContentRowToolbarIsARegion(t *testing.T) {
	t.Parallel()
	out := renderRow(t, ContentRowConfig{Toolbar: render.Text("crumbs")}, render.Text("main"))
	if !regexp.MustCompile(`<section [^>]*aria-label="Toolbar"[^>]*class="fui-content-row__toolbar"`).MatchString(out) {
		t.Errorf("toolbar should be a section labelled Toolbar:\n%s", out)
	}
	out = renderRow(t, ContentRowConfig{Toolbar: render.Text("crumbs"), ToolbarLabel: "Workspace tools"}, render.Text("main"))
	mustContainS(t, out, `aria-label="Workspace tools"`)
}

func TestContentRowClassAppendsToRoot(t *testing.T) {
	t.Parallel()
	mustContain(t, ContentRow(ContentRowConfig{Class: "lab-row"}, render.Text("main")), `class="fui-content-row lab-row"`)
}

func TestContentRowModifiersAndBreakpointValidation(t *testing.T) {
	t.Parallel()
	out := renderRow(t, ContentRowConfig{Viewport: true, PhoneNavFlush: true, PhoneAsideFlush: true}, render.Text("main"))
	mustContainS(t, out, "fui-content-row--has-nav", "fui-content-row--viewport", "fui-content-row--phone-nav-flush", "fui-content-row--phone-aside-flush")
	mustNotContainS(t, out, "fui-content-row--stack-below-lg")
	out = renderRow(t, ContentRowConfig{Breakpoint: StackBelowLG}, render.Text("main"))
	mustContainS(t, out, "fui-content-row--stack-below-lg")
	defer func() { _ = recover() }()
	renderRow(t, ContentRowConfig{Breakpoint: "xl"}, render.Text("main"))
	t.Error("an unknown StackBreakpoint should panic at render")
}

func TestContentRowStickyRefusesViewport(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() { ContentRow(ContentRowConfig{Sticky: true, Viewport: true}, render.Text("main")) })
}

func TestDividerPlainEmitsHR(t *testing.T) {
	t.Parallel()
	h := Divider(DividerConfig{})
	mustContain(t, h, "<hr", `data-cui-comp="ui-divider"`)
	mustNotContain(t, h, `role="separator"`)
}

func TestDividerLabelledRendersDivWithRole(t *testing.T) {
	t.Parallel()
	h := Divider(DividerConfig{Label: "OR"})
	mustContain(t, h, `role="separator"`, "OR", "fui-divider--labelled", "fui-divider__label")
}

func TestDividerVerticalIsAnOrientedHr(t *testing.T) {
	t.Parallel()
	h := Divider(DividerConfig{Orientation: DividerVertical})
	mustContain(t, h, "<hr", `aria-orientation="vertical"`, "fui-divider--vertical")
	mustNotContain(t, h, `role="separator"`)
}

func TestDividerExtraAttrsOnEveryRootShape(t *testing.T) {
	t.Parallel()
	extra := map[string]string{"data-test": "hook"}
	for _, h := range map[string]render.HTML{
		"hr":       Divider(DividerConfig{ExtraAttrs: extra}),
		"vertical": Divider(DividerConfig{Orientation: DividerVertical, ExtraAttrs: extra}),
		"labelled": Divider(DividerConfig{Label: "OR", ExtraAttrs: extra}),
	} {
		root := string(h)[:strings.Index(string(h), ">")+1]
		mustContainS(t, root, `data-test="hook"`)
	}
}

func TestHeroSplitRendersBothColumns(t *testing.T) {
	t.Parallel()
	h := string(HeroSplit(HeroSplitConfig{Copy: render.Raw(`<h1>Hello</h1>`), Media: render.Raw(`<pre>code</pre>`), AriaLabel: "Hero"}))
	mustContainS(t, h, `data-cui-comp="ui-hero-split"`, `aria-label="Hero"`, `class="fui-hero-split__copy"`, `<h1>Hello</h1>`, `class="fui-hero-split__media"`, `<pre>code</pre>`)
}

func TestHeroSplitEqualRatioOmitsModifier(t *testing.T) {
	t.Parallel()
	h := string(HeroSplit(HeroSplitConfig{Copy: render.Raw("a"), Media: render.Raw("b"), AriaLabel: "x"}))
	failIf(t, classTokenPrefixPresent(h, "fui-hero-split--"), "equal ratio should not emit a modifier class:\n%s", h)
}

func TestHeroSplitCopyWideEmitsModifier(t *testing.T) {
	t.Parallel()
	mustClass(t, string(HeroSplit(HeroSplitConfig{Copy: render.Raw("a"), Media: render.Raw("b"), Ratio: HeroSplitCopyWide, AriaLabel: "x"})), "fui-hero-split--copy")
}

func TestHeroSplitMediaWideEmitsModifier(t *testing.T) {
	t.Parallel()
	mustClass(t, string(HeroSplit(HeroSplitConfig{Copy: render.Raw("a"), Media: render.Raw("b"), Ratio: HeroSplitMediaWide, AriaLabel: "x"})), "fui-hero-split--media")
}

func TestHeroSplitCSSCollapsesInNarrowContainers(t *testing.T) {
	t.Parallel()
	css := sheetCSS(&heroSplitStyle)
	fatalIf(t, !strings.Contains(css, "@container fui-hero-split (inline-size <= 980px)"), "HeroSplit must collapse to a single column in narrow containers (≤980px):\n%s", css)
	mobile := css[strings.Index(css, "@container fui-hero-split (inline-size <= 980px)"):]
	mustContainS(t, mobile, "grid-template-columns: minmax(0, 1fr)")
	mustNotContainS(t, mobile, "grid-template-columns: 1fr")
}

func TestHeroSplitGridChildrenSetMinInlineSizeZero(t *testing.T) {
	t.Parallel()
	css := sheetCSS(&heroSplitStyle)
	mustContainS(t, css, "min-inline-size: 0")
}

func TestHeroSplitRejectsUnknownRatio(t *testing.T) {
	t.Parallel()
	defer func() {
		if r := recover(); r == nil {
			t.Fatal("expected panic for unknown Ratio")
		}
	}()
	HeroSplit(HeroSplitConfig{Copy: render.Raw("a"), Media: render.Raw("b"), Ratio: "huge"})
}

func TestHeroSplitExtraAttrsOnRoot(t *testing.T) {
	t.Parallel()
	h := HeroSplit(HeroSplitConfig{Copy: render.Raw("c"), Media: render.Raw("m"), ExtraAttrs: map[string]string{"data-test": "hook"}})
	root := string(h)[:strings.Index(string(h), ">")+1]
	mustContainS(t, root, `data-test="hook"`)
}

func TestHeroSplitMobileTrackCanShrink(t *testing.T) {
	t.Parallel()
	css := sheetCSS(&heroStyle)
	_, narrow, ok := strings.Cut(css, "@container fui-hero (inline-size <= 980px)")
	if !ok || !strings.Contains(narrow, "fui-hero__grid { grid-template-columns: minmax(0, 1fr);") {
		t.Errorf("hero split mobile track must be minmax(0, 1fr):\n%s", css)
	}
}

func TestHeroExtraAttrsOnRoot(t *testing.T) {
	t.Parallel()
	extra := map[string]string{"data-test": "hook"}
	for _, h := range map[string]render.HTML{
		"single":   Hero(HeroConfig{Title: "T", ExtraAttrs: extra}),
		"split":    Hero(HeroConfig{Title: "T", Media: render.Raw("<img src=x>"), ExtraAttrs: extra}),
		"centered": Hero(HeroConfig{Title: "T", Centered: true, Media: render.Raw("<img src=x>"), ExtraAttrs: extra}),
	} {
		root := string(h)[:strings.Index(string(h), ">")+1]
		mustContainS(t, root, `data-test="hook"`)
	}
}

func TestHeroLedeAndFooterSlots(t *testing.T) {
	t.Parallel()
	h := string(Hero(HeroConfig{
		Title: "T", Subtitle: "plain lede", Lede: render.HTML(`<strong>rich</strong> lede`),
		Actions: []render.HTML{render.HTML(`<a href="/go">Go</a>`)},
		Footer:  render.HTML(`<p>install line</p>`),
	}))
	mustNotContainS(t, h, "plain lede")
	mustContainS(t, h, `<p class="fui-hero__lede"><strong>rich</strong> lede</p>`)
	actions := strings.Index(h, "fui-hero__actions")
	footer := strings.Index(h, `<div class="fui-hero__footer"><p>install line</p></div>`)
	failIf(t, footer < 0 || actions < 0 || footer < actions, "footer must render, unmarked, after the actions:\n%s", h)
	bare := string(Hero(HeroConfig{Title: "T", Footer: render.HTML(`<p>x</p>`)}))
	i := strings.Index(bare, "fui-hero__copy")
	failIf(t, i < 0 || strings.Contains(bare[i:i+strings.Index(bare[i:], ">")], "data-cui-internal"), "a copy column holding a caller slot must not be marked internal:\n%s", bare)
}

func TestHeroHeadingLevel(t *testing.T) {
	t.Parallel()
	def := string(Hero(HeroConfig{Title: "Default"}))
	mustContainS(t, def, `<h1 class="fui-hero__title"`)
	nested := string(Hero(HeroConfig{Title: "Nested", HeadingLevel: 3}))
	if !strings.Contains(nested, `<h3 class="fui-hero__title"`) || strings.Contains(nested, "<h1") {
		t.Errorf("Hero with HeadingLevel 3 must render <h3>:\n%s", nested)
	}
	for _, bad := range []int{-1, 7} {
		func() {
			defer func() {
				mustTrue(t, recover() != nil, "Hero HeadingLevel %d must panic", bad)
			}()
			Hero(HeroConfig{Title: "Bad", HeadingLevel: bad})
		}()
	}
}

func layoutPanics(f func()) (did bool) {
	defer func() {
		if recover() != nil {
			did = true
		}
	}()
	f()
	return false
}

func TestLayoutEnumsAreValidated(t *testing.T) {
	t.Parallel()
	cases := map[string]func(){
		"AspectRatio Ratio empty (documented required)": func() {
			AspectRatioComponent(AspectRatioConfig{}, render.HTML("<img alt=x src=/a.png>"))
		},
		"AspectRatio Ratio 16:9": func() {
			AspectRatioComponent(AspectRatioConfig{Ratio: "16:9"}, render.HTML("<img alt=x src=/a.png>"))
		},
		"Sticky Edge left":  func() { Sticky(StickyConfig{Edge: "left"}) },
		"Sticky Offset 2xl": func() { Sticky(StickyConfig{Offset: "2xl"}) },
		"Box Pad xs":        func() { Box(BoxConfig{Pad: "xs"}) },
		"Center MinHeight full": func() {
			Center(CenterConfig{MinHeight: "full"})
		},
	}
	for name, f := range cases {
		mustTrue(t, layoutPanics(f), "%s: rendered an unstyled class silently instead of panicking", name)
	}
	if !layoutPanics(func() { Center(CenterConfig{MinHeight: "viewport fui-box--surface"}) }) {
		t.Errorf("Center MinHeight with a space smuggled a second class onto the root")
	}
}

func TestLayoutSidebarRootMatchPathNotEverywhere(t *testing.T) {
	t.Parallel()
	cfg := SidebarConfig{CurrentPath: "/customers", Items: []SidebarItem{{Label: "Home", Href: "/", MatchPath: "/"}, {Label: "Customers", Href: "/customers"}}}
	out := string(Sidebar(cfg).Render())
	n := strings.Count(out, `aria-current="page"`)
	mustTrue(t, n == 1, "on /customers %d links are current, want 1 (Customers); Home's MatchPath \"/\" matches every path:\n%s", n, out)
}

func TestLayoutSidebarTrailingSlashMatchPathLightsRoot(t *testing.T) {
	t.Parallel()
	cfg := SidebarConfig{CurrentPath: "/customers", Items: []SidebarItem{{Label: "Customers", Href: "/customers/", MatchPath: "/customers/"}, {Label: "Orders", Href: "/orders"}}}
	mustContain(t, Sidebar(cfg).Render(), `aria-current="page"`)
}

func TestLayoutSidebarRaisedCurrentOnBodyPaths(t *testing.T) {
	t.Parallel()
	cfg := SidebarConfig{RaisedCurrent: true, CurrentPath: "/a", Items: []SidebarItem{{Label: "A", Href: "/a"}}}
	mustContainS(t, string(SidebarBody(cfg)), "fui-sidebar--raised-current")
	cfg.DrawerName = "ui-sidebar-drawer"
	cfg.Variant = SidebarPersistent
	mustContainS(t, string(sidebarDrawerSlot{cfg: cfg}.Render()), "fui-sidebar--raised-current")
	cfg.NativeMobile = true
	out := string(Sidebar(cfg).Render())
	mustTrue(t, strings.Count(out, "fui-sidebar--raised-current") >= 2, "NativeMobile disclosure body dropped RaisedCurrent:\n%s", out)
}

var bbIDRe = regexp.MustCompile(` id="([^"]*)"`)

func TestLayoutSectionNonLatinHeadingIDs(t *testing.T) {
	t.Parallel()
	a := string(Section(SectionConfig{Heading: "概要"}, render.HTML("<p>a</p>")))
	b := string(Section(SectionConfig{Heading: "料金"}, render.HTML("<p>b</p>")))
	if !strings.Contains(a, `<section`) || bbIDRe.FindStringSubmatch(a) == nil {
		t.Fatalf("no ids at all: %s", a)
	}
	rootID := func(s string) string {
		i := strings.Index(s, "<section")
		j := strings.Index(s[i:], ">")
		m := bbIDRe.FindStringSubmatch(s[i : i+j])
		if m == nil {
			return ""
		}
		return m[1]
	}
	mustTrue(t, rootID(a) != "", "a non-Latin heading gets no anchor id on its section: %s", a)
	seen := map[string]bool{}
	for _, m := range bbIDRe.FindAllStringSubmatch(a, -1) {
		seen[m[1]] = true
	}
	for _, m := range bbIDRe.FindAllStringSubmatch(b, -1) {
		mustTrue(t, !seen[m[1]], "two different headings share id %q:\n%s\n%s", m[1], a, b)
	}
	ctx := render.WithIDScope(context.Background())
	if c := string(Section(SectionConfig{Heading: "概要", Ctx: ctx})); rootID(c) == "" {
		t.Errorf("with an id scope a non-Latin heading still gets no anchor id: %s", c)
	}
}

func TestLayoutHeroSplitNamedByItsHeading(t *testing.T) {
	t.Parallel()
	out := string(HeroSplit(HeroSplitConfig{Copy: render.HTML(`<h1 id="hero-title">Ship faster</h1>`), Media: render.HTML(`<p>media</p>`), HeadingID: "hero-title"}))
	i := strings.Index(out, "<section")
	root := out[i : i+strings.Index(out[i:], ">")]
	mustContainS(t, root, `aria-labelledby="hero-title"`)
}

func TestLayoutFormFrameSideOnlyIsOneColumn(t *testing.T) {
	t.Parallel()
	mustNotContain(t, FormFrame(FormFrameConfig{Side: []render.HTML{render.HTML("<p>status</p>")}}), "fui-form-frame--with-side")
}

func TestStackRendersDataFuiComp(t *testing.T) {
	t.Parallel()
	h := Stack(StackConfig{}, render.Text("A"), render.Text("B"))
	mustContain(t, h, `data-cui-comp="ui-layout"`, "fui-stack", "A", "B")
}

func TestStackGapVariantClass(t *testing.T) {
	t.Parallel()
	h := Stack(StackConfig{Gap: GapLG}, render.Text("x"))
	mustContain(t, h, "fui-layout--gap-lg")
	mustNotContain(t, h, "fui-layout--gap-md")
}

func TestStackAlignJustifyEmitClasses(t *testing.T) {
	t.Parallel()
	h := Stack(StackConfig{Align: AlignCenter, Justify: JustifyBetween}, render.Text("x"))
	mustContain(t, h, "fui-layout--align-center", "fui-layout--justify-between")
}

func TestClusterWrapDefaultsOnNoModifierEmitted(t *testing.T) {
	t.Parallel()
	h := Cluster(ClusterConfig{}, render.Text("x"))
	mustNotContain(t, h, "fui-cluster--nowrap")
}

func TestClusterNoWrapAddsModifier(t *testing.T) {
	t.Parallel()
	h := Cluster(ClusterConfig{NoWrap: true}, render.Text("x"))
	mustContain(t, h, "fui-cluster--nowrap")
}

func TestGridRendersMinAsDataAttribute(t *testing.T) {
	t.Parallel()
	h := Grid(GridConfig{Min: "20rem"}, render.Text("x"))
	mustContain(t, h, `data-min="20rem"`, "fui-grid")
}

func TestGridDefaultMinFallback(t *testing.T) {
	t.Parallel()
	h := Grid(GridConfig{}, render.Text("x"))
	mustContain(t, h, `data-min="16rem"`)
}

func TestCenterMinHeightVariantClass(t *testing.T) {
	t.Parallel()
	h := Center(CenterConfig{MinHeight: "viewport"}, render.Text("x"))
	mustContain(t, h, "fui-center--viewport")
}

func TestSpacerHasAriaHidden(t *testing.T) {
	t.Parallel()
	h := Spacer()
	mustContain(t, h, `aria-hidden="true"`, "fui-spacer")
}

func TestBoxVariantsCompose(t *testing.T) {
	t.Parallel()
	h := Box(BoxConfig{Pad: BoxPadLG, Surface: true, Outlined: true}, render.Text("x"))
	mustContain(t, h, "fui-box", "fui-box--pad-lg", "fui-box--surface", "fui-box--outlined")
}

func TestBoxBounded(t *testing.T) {
	t.Parallel()
	h := Box(BoxConfig{Bounded: true}, render.Text("x"))
	mustContain(t, h, "fui-box--bounded")
	if strings.Contains(string(Box(BoxConfig{}, render.Text("x"))), "fui-box--bounded") {
		t.Fatal("an unbounded Box carries the bounded class")
	}
	css := sheetCSS(&layoutStyle)
	i := strings.Index(css, ".fui-box--bounded {")
	fatalIf(t, i < 0, "layout sheet has no .fui-box--bounded rule:\n%s", css)
	rule := css[i : i+strings.Index(css[i:], "}")]
	mustContainS(t, rule, "max-block-size: var(--ui-box-bounded-size, 20rem)", "overflow: auto")
}

func TestBoxBoundedIsKeyboardFocusable(t *testing.T) {
	t.Parallel()
	bounded := string(Box(BoxConfig{Bounded: true}, render.Text("line")))
	if !strings.Contains(bounded, `tabindex="0"`) {
		t.Fatalf("Bounded Box must emit tabindex=\"0\" for keyboard scrolling:\n%s", bounded)
	}
	unbounded := string(Box(BoxConfig{}, render.Text("line")))
	if strings.Contains(unbounded, `tabindex=`) {
		t.Fatalf("unbounded Box should not emit tabindex:\n%s", unbounded)
	}
	css := sheetCSS(&layoutStyle)
	mustContainS(t, css, ".fui-box--bounded:focus-visible")
}

func TestBoxNoPadEmitsNoPadClass(t *testing.T) {
	t.Parallel()
	h := Box(BoxConfig{}, render.Text("x"))
	mustNotContain(t, h, "fui-box--pad-")
}

func TestLayoutCustomClassAppended(t *testing.T) {
	t.Parallel()
	h := Stack(StackConfig{Class: "my-extra"}, render.Text("x"))
	mustContain(t, h, "my-extra")
}

func TestStackExtraAttrsOnRoot(t *testing.T) {
	t.Parallel()
	h := Stack(StackConfig{ExtraAttrs: map[string]string{"data-test": "hook"}}, render.Text("x"))
	wantRootHook(t, string(h), "Stack root")
}

func TestClusterExtraAttrsOnRoot(t *testing.T) {
	t.Parallel()
	h := Cluster(ClusterConfig{ExtraAttrs: map[string]string{"data-test": "hook"}}, render.Text("x"))
	wantRootHook(t, string(h), "Cluster root")
}

func TestGridExtraAttrsOnRoot(t *testing.T) {
	t.Parallel()
	h := Grid(GridConfig{ExtraAttrs: map[string]string{"data-test": "hook", "data-min": "evil"}}, render.Text("x"))
	root := string(h)[:strings.Index(string(h), ">")+1]
	mustContainS(t, root, `data-test="hook"`)
	mustContain(t, h, `data-min="16rem"`)
}

func TestCenterExtraAttrsOnRoot(t *testing.T) {
	t.Parallel()
	h := Center(CenterConfig{ExtraAttrs: map[string]string{"data-test": "hook"}}, render.Text("x"))
	wantRootHook(t, string(h), "Center root")
}

func TestBoxExtraAttrsOnRoot(t *testing.T) {
	t.Parallel()
	h := Box(BoxConfig{ExtraAttrs: map[string]string{"data-test": "hook"}}, render.Text("x"))
	wantRootHook(t, string(h), "Box root")
}

func TestStickyExtraAttrsOnRoot(t *testing.T) {
	t.Parallel()
	h := Sticky(StickyConfig{ExtraAttrs: map[string]string{"data-test": "hook", "data-fui-z-tier": "modal"}}, render.Text("x"))
	root := string(h)[:strings.Index(string(h), ">")+1]
	mustContainS(t, root, `data-test="hook"`)
	mustContain(t, h, `data-fui-z-tier="sticky"`)
}

func TestAspectRatioExtraAttrsOnRoot(t *testing.T) {
	t.Parallel()
	h := AspectRatioComponent(AspectRatioConfig{Ratio: AspectRatio16_9, ExtraAttrs: map[string]string{"data-test": "hook"}}, render.Text("x"))
	root := string(h)[:strings.Index(string(h), ">")+1]
	mustContainS(t, root, `data-test="hook"`)
	mustContain(t, h, `data-cui-comp="ui-aspect-ratio"`)
}

func TestStyledLayoutAdaptersRefuseHostileExtraAttrs(t *testing.T) {
	t.Parallel()
	hostile := map[string]string{"style": "color:red", "STYLE": "color:red", "data-cui-comp": "spoof", "data-hui-x": "1"}
	kids := []render.HTML{render.Text("x")}
	for _, h := range map[string]render.HTML{
		"center": Center(CenterConfig{ExtraAttrs: hostile}, kids...),
		"box":    Box(BoxConfig{ExtraAttrs: hostile}, kids...),
		"sticky": Sticky(StickyConfig{ExtraAttrs: hostile}, kids...),
		"ar":     AspectRatioComponent(AspectRatioConfig{Ratio: AspectRatio1_1, ExtraAttrs: hostile}, kids[0]),
	} {
		s := string(h)
		root := s[:strings.Index(s, ">")+1]
		mustNotContainS(t, root, `style=`, `STYLE=`, `"spoof"`, `data-hui-x`)
	}
}

func TestGridAppliesClassOnTheRoot(t *testing.T) {
	t.Parallel()
	mustContain(t, Grid(GridConfig{Class: "catalog", Min: "20rem"}, render.Text("x")), `class="fui-layout fui-grid catalog"`, `data-min="20rem"`)
}

func TestListDetailViewportResetKeysContentRow(t *testing.T) {
	t.Parallel()
	css := sheetCSS(&listDetailStyle)
	mustContainS(t, css, ".fui-content-row--viewport .fui-list-detail__detail > .layout-content")
	fatalIf(t, !strings.Contains(css, "container-type: inline-size") || !strings.Contains(css, "@container (max-width: 37.99rem)"), "ListDetail must adapt via a container query so narrow containers beside a sidebar collapse cleanly:\n%s", css)
	mustContainS(t, css, "min(var(--ui-list-detail-list-width, 20rem), 42%)")
}

func TestListDetailBackLinkInDetailPane(t *testing.T) {
	t.Parallel()
	out := string(ListDetail(ListDetailConfig{
		ListLabel: "Issues", MobileSinglePane: true,
		BackHref: "/projects/core", BackLabel: "Back to issues",
		List: render.Text("rows"), Detail: render.Text("THE-DETAIL"),
	}))
	pane := out[strings.Index(out, `class="fui-list-detail__detail"`):]
	back := strings.Index(pane, `class="fui-list-detail__back"`)
	fatalIf(t, back < 0, "no back link in the detail pane:\n%s", out)
	mustTrue(t, back <= strings.Index(pane, "THE-DETAIL"), "back link must sit above the detail content:\n%s", pane)
	mustContainS(t, pane, `href="/projects/core"`, "Back to issues")
}

func TestListDetailBackLabelDefaultsToBack(t *testing.T) {
	t.Parallel()
	mustContain(t, ListDetail(ListDetailConfig{ListLabel: "Issues", MobileSinglePane: true, BackHref: "/issues"}), ">Back<")
}

func TestListDetailNoBackHrefNoLink(t *testing.T) {
	t.Parallel()
	mustNotContain(t, ListDetail(ListDetailConfig{ListLabel: "Issues", MobileSinglePane: true}), "fui-list-detail__back")
}

func TestListDetailBackHrefNeedsSinglePane(t *testing.T) {
	t.Parallel()
	defer func() {
		r := recover()
		fatalIf(t, r == nil, "BackHref without MobileSinglePane was accepted")
		if msg, _ := r.(string); !strings.Contains(msg, "MobileSinglePane") {
			t.Errorf("panic does not name MobileSinglePane: %v", r)
		}
	}()
	ListDetail(ListDetailConfig{ListLabel: "Issues", BackHref: "/issues"})
}

func TestPaneHostBreakpointParity(t *testing.T) {
	t.Parallel()
	js, err := os.ReadFile("../headless/panehost.js")
	mustNoErr(t, err)
	mq := regexp.MustCompile(`const MQ = '([^']+)';`).FindSubmatch(js)
	fatalIf(t, mq == nil, "panehost.js declares no MQ constant")
	media := regexp.MustCompile(`@media ([^{]+?) \{\n  \[data-cui-comp="ui-pane-host"\],`).FindAllStringSubmatch(sheetCSS(&paneHostStyle), -1)
	fatalIf(t, len(media) != 1, "want one @media rule collapsing the pane host grid, found %d", len(media))
	mustTrue(t, media[0][1] == string(mq[1]), "the sheet collapses the grid at %s but the module switches to overlay at %s", media[0][1], mq[1])
}

func TestPaneHostDeepLinkMarker(t *testing.T) {
	t.Parallel()
	h := PaneHost(PaneHostConfig{Primary: render.Text("P"), Secondary: render.Text("S"), DeepLinkParam: "pane"})
	mustContain(t, h, `data-hui-pane-deeplink="pane"`)
}

func TestPaneHostNoDeepLinkMarkerByDefault(t *testing.T) {
	t.Parallel()
	mustNotContain(t, PaneHost(PaneHostConfig{Primary: render.Text("P"), Secondary: render.Text("S")}), "data-hui-pane-deeplink")
}

func TestPaneDeepLinkParse(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		query     string
		param     string
		slot, key string
		ok        bool
	}{
		{name: "slot and key", query: "pane=secondary:4021", param: "pane", slot: "secondary", key: "4021", ok: true},
		{name: "tertiary", query: "pane=tertiary:north", param: "pane", slot: "tertiary", key: "north", ok: true},
		{name: "slot only", query: "pane=secondary", param: "pane", slot: "secondary", key: "", ok: true},
		{name: "absent", query: "", param: "pane", ok: false},
		{name: "empty param name", query: "pane=secondary:4021", param: "", ok: false},
		{name: "unknown slot rejected", query: "pane=sidebar:4021", param: "pane", ok: false},
		{name: "primary rejected", query: "pane=primary:4021", param: "pane", ok: false},
		{name: "empty value", query: "pane=", param: "pane", ok: false},
		{name: "colon in key", query: "pane=secondary:a:b", param: "pane", slot: "secondary", key: "a:b", ok: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			q, err := url.ParseQuery(tc.query)
			fatalIf(t, err != nil, "bad query fixture: %v", err)
			slot, key, ok := PaneDeepLink(q, tc.param)
			fatalIf(t, ok != tc.ok, "ok = %v, want %v (slot=%q key=%q)", ok, tc.ok, slot, key)
			if !ok {
				return
			}
			fatalIf(t, slot != tc.slot || key != tc.key, "got (%q, %q), want (%q, %q)", slot, key, tc.slot, tc.key)
		})
	}
}

func TestPaneDeepLinkDrivesSSROpen(t *testing.T) {
	t.Parallel()
	q, _ := url.ParseQuery("pane=tertiary:north")
	slot, _, ok := PaneDeepLink(q, "pane")
	fatalIf(t, !ok, "expected a parse")
	h := PaneHost(PaneHostConfig{
		Primary: render.Text("P"), Secondary: render.Text("S"), Tertiary: render.Text("T"), DeepLinkParam: "pane",
		SecondaryOpen: slot == "secondary", TertiaryOpen: slot == "tertiary",
	})
	paneHasClass(t, string(h), `data-hui-panehost`, `fui-pane-host--tertiary-open`)
	for _, tok := range paneClassTokens(t, string(h), `data-hui-panehost`) {
		fatalIf(t, tok == "fui-pane-host--secondary-open", "secondary should stay closed:\n%s", h)
	}
}

func paneClassTokens(t *testing.T, h, marker string) []string {
	t.Helper()
	i := strings.Index(h, marker)
	fatalIf(t, i < 0, "marker %q not found in:\n%s", marker, h)
	start := strings.LastIndex(h[:i], "<")
	end := strings.Index(h[i:], ">")
	fatalIf(t, start < 0 || end < 0, "could not bound the %q tag:\n%s", marker, h)
	tag := h[start : i+end]
	c := `class="`
	k := strings.Index(tag, c)
	fatalIf(t, k < 0, "no class attribute on the %q tag:\n%s", marker, tag)
	val := tag[k+len(c):]
	if j := strings.Index(val, `"`); j >= 0 {
		val = val[:j]
	}
	return strings.Fields(val)
}

func paneHasClass(t *testing.T, h, marker, token string) {
	t.Helper()
	for _, tok := range paneClassTokens(t, h, marker) {
		if tok == token {
			return
		}
	}
	t.Errorf("token %q missing (marker %q):\n%s", token, marker, h)
}

func TestPaneHostPanicsWithoutPrimary(t *testing.T) {
	t.Parallel()
	defer func() {
		if r := recover(); r == nil {
			t.Fatal("PaneHost with empty Primary should panic")
		}
	}()
	_ = PaneHost(PaneHostConfig{})
}

func TestPaneHostRootEmitsMarkerAttrs(t *testing.T) {
	t.Parallel()
	h := string(PaneHost(PaneHostConfig{Primary: render.Text("P")}))
	mustContain(t, render.HTML(h), `data-cui-comp="ui-pane-host"`, `data-hui-panehost=""`, `data-hui-pane="primary"`, ">P<")
	paneHasClass(t, h, `data-hui-panehost`, `fui-pane-host`)
	paneHasClass(t, h, `data-hui-pane="primary"`, `fui-pane-host__pane--primary`)
}

func TestPaneHostSSROpenPaneVisible(t *testing.T) {
	t.Parallel()
	h := string(PaneHost(PaneHostConfig{Primary: render.Text("P"), Secondary: render.Text("S"), SecondaryOpen: true, SecondaryLabel: "Details"}))
	paneHasClass(t, h, `data-hui-panehost`, `fui-pane-host--secondary-open`)
	mustContain(t, render.HTML(h), `data-hui-pane-open="secondary"`)
	secIdx := strings.Index(h, `data-hui-pane="secondary"`)
	fatalIf(t, secIdx < 0, "secondary pane missing:\n%s", h)
	gt := strings.Index(h[secIdx:], ">")
	openTag := h[secIdx:]
	if gt >= 0 {
		openTag = h[secIdx : secIdx+gt+1]
	}
	mustNotContainS(t, openTag, "hidden")
	paneHasClass(t, h, `data-hui-pane="secondary"`, `fui-pane-host__pane--secondary`)
	mustContain(t, render.HTML(h), `role="region"`, `aria-label="Details"`)
}

func TestPaneHostClosedOptionalPaneHidden(t *testing.T) {
	t.Parallel()
	h := string(PaneHost(PaneHostConfig{Primary: render.Text("P"), Secondary: render.Text("S")}))
	mustContainS(t, h, `data-hui-pane="secondary" hidden`)
	for _, tok := range paneClassTokens(t, h, `data-hui-panehost`) {
		mustTrue(t, tok != "fui-pane-host--secondary-open", "closed pane should not add the open modifier:\n%s", h)
	}
	mustNotContainS(t, h, `data-hui-pane-open`)
}

func TestPaneHostTertiaryLabelDefault(t *testing.T) {
	t.Parallel()
	h := string(PaneHost(PaneHostConfig{Primary: render.Text("P"), Tertiary: render.Text("T"), TertiaryOpen: true}))
	mustContain(t, render.HTML(h), `aria-label="Tertiary"`)
	paneHasClass(t, h, `data-hui-panehost`, `fui-pane-host--tertiary-open`)
	paneHasClass(t, h, `data-hui-pane="tertiary"`, `fui-pane-host__pane--tertiary`)
}

func TestPaneHostNoInlineStyle(t *testing.T) {
	t.Parallel()
	h := string(PaneHost(PaneHostConfig{
		Primary: render.Text("P"), Secondary: render.Text("S"), Tertiary: render.Text("T"), SecondaryOpen: true, TertiaryOpen: true,
		SecondaryLabel: "A", TertiaryLabel: "B",
	}))
	mustNotContainS(t, h, `style="`)
	paneHasClass(t, h, `data-hui-panehost`, `fui-pane-host--secondary-open`)
	paneHasClass(t, h, `data-hui-panehost`, `fui-pane-host--tertiary-open`)
	mustContain(t, render.HTML(h), `data-hui-pane-open="secondary tertiary"`)
}

func TestPaneHostCSSHasBreakpoint(t *testing.T) {
	t.Parallel()
	css := sheetCSS(&paneHostStyle)
	mustContainS(t, css, "@media (max-width: 768px) {")
	mustContainS(t, css, `[data-hui-pane-mode="overlay"] [data-hui-pane="secondary"]:not([hidden]),`, `[data-hui-pane-mode="overlay"] [data-hui-pane="tertiary"]:not([hidden]) {`)
	mustNotContainS(t, css, `data-fui-pane=`)
}

func TestPaneHostExtraAttrsOnRoot(t *testing.T) {
	t.Parallel()
	h := PaneHost(PaneHostConfig{Primary: render.Text("p"), ExtraAttrs: map[string]string{"data-test": "hook"}})
	root := string(h)[:strings.Index(string(h), ">")+1]
	mustContainS(t, root, `data-test="hook"`)
}

func TestPricingCardRendersPlan(t *testing.T) {
	t.Parallel()
	h := string(PricingCard(PricingCardConfig{Name: "Pro", Price: "$99", Period: "/mo", Features: []string{"Seats: 10"}}))
	mustContainS(t, h, `data-cui-comp="ui-pricing-card"`, "Pro", "$99", "/mo", "Seats: 10")
}

func TestPricingCardExtraAttrsOnRoot(t *testing.T) {
	t.Parallel()
	h := PricingCard(PricingCardConfig{Name: "Pro", Price: "$99", ExtraAttrs: map[string]string{"data-test": "hook"}})
	wantRootHook(t, string(h), "PricingCard root")
}

func TestResizableStructureAndPresets(t *testing.T) {
	t.Parallel()
	h := string(Resizable(ResizableConfig{
		ID: "stage-1", Min: 240, Max: 800, Initial: 480, ShowSize: true,
		Presets:    []ResizablePreset{{Label: "Phone", Width: 320}, {Label: "Compact", Width: 480}, {Width: 0}},
		Class:      "custom-stage",
		ExtraAttrs: html.Attrs{"data-test": "ok", "id": "spoof", "class": "spoof"},
	}, render.Text("Inside")))

	mustContainS(t, h, `data-cui-comp="ui-resizable"`, `class="fui-resizable custom-stage"`, `id="stage-1"`, `data-test="ok"`, `data-hui-resizable=""`, `data-hui-resizable-axis="horizontal"`, `data-hui-resizable-min="240"`, `data-hui-resizable-max="800"`, `data-hui-resizable-initial="480"`, `data-hui-resizable-pane=""`, `data-hui-resizable-handle=""`, `role="separator"`, `aria-orientation="vertical"`, `tabindex="0"`, `data-hui-resizable-preset="320"`, `data-hui-resizable-preset="480"`, `aria-pressed="true"`, `data-hui-resizable-preset="0"`, `>Full</button>`, `data-hui-resizable-size=""`, `>480px</span>`, `Inside`)
	mustNotContainS(t, h, "spoof")
	css := sheetCSS(&resizableStyle)
	mustContainS(t, css, `container-type: inline-size;`, `min(var(--hui-resizable-size, 100%), 100%)`, `touch-action: none;`, `.fui-resizable__handle:not(:empty)::before`, `@media (pointer: coarse)`, `@media (forced-colors: active)`)
}

func TestResizableVerticalSplitAndCustomHandle(t *testing.T) {
	t.Parallel()
	v := string(Resizable(ResizableConfig{Axis: ResizableVertical, Min: 120, Initial: 200, HandleIcon: icons.MoreHorizontal, ShowSize: true}, render.Text("Top")))
	mustContainS(t, v, `fui-resizable--vertical`, `data-hui-resizable-axis="vertical"`, `aria-orientation="horizontal"`, `aria-label="Resize height"`, `<svg`)

	split := string(Resizable(ResizableConfig{Min: 150, MinSecondary: 160, Secondary: render.Text("Right pane"), Handle: render.HTML(`<span>drag</span>`)}, render.Text("Left pane")))
	mustContainS(t, split, `fui-resizable--split`, `data-hui-resizable-split=""`, `data-hui-resizable-min-secondary="160"`, `data-hui-resizable-secondary=""`, `fui-resizable__secondary`, `<span>drag</span>`, `Left pane`, `Right pane`)
}

func TestResizableWithoutBar(t *testing.T) {
	t.Parallel()
	h := string(Resizable(ResizableConfig{}, render.Text("Bare")))
	mustNotContainS(t, h, "fui-resizable__bar", "data-hui-resizable-persist")
	mustContainS(t, h, `data-hui-resizable-handle=""`)
}

func TestResizablePersistKey(t *testing.T) {
	t.Parallel()
	h := string(Resizable(ResizableConfig{ID: "split", Min: 180, Max: 340, PersistKey: "nav.split", Secondary: render.Text("Body")}, render.Text("Nav")))
	mustContainS(t, h, `data-hui-resizable-persist="nav.split"`)
}

func TestResponsiveEmitsBothVariants(t *testing.T) {
	t.Parallel()
	mustContain(t, Responsive(ResponsiveConfig{}, render.Text("DESKTOP"), render.Text("MOBILE")), `data-cui-comp="ui-responsive"`, "DESKTOP", "fui-responsive__mobile", "MOBILE")
}

func TestResponsivePostureClass(t *testing.T) {
	t.Parallel()
	md := string(Responsive(ResponsiveConfig{}, render.Text("d"), render.Text("m")))
	mustNotContainS(t, md, "fui-responsive--stack-below-lg")
	lg := string(Responsive(ResponsiveConfig{Below: StackBelowLG}, render.Text("d"), render.Text("m")))
	mustContainS(t, lg, `class="fui-responsive fui-responsive--stack-below-lg"`)
}

func TestResponsiveUnknownBreakpointPanics(t *testing.T) {
	t.Parallel()
	defer func() {
		if r := recover(); r == nil {
			t.Fatal("an unknown Below value was accepted")
		}
	}()
	Responsive(ResponsiveConfig{Below: "xl"}, render.Text("d"), render.Text("m"))
}

func TestResponsiveExtraAttrsOnRoot(t *testing.T) {
	t.Parallel()
	h := Responsive(ResponsiveConfig{ExtraAttrs: map[string]string{"data-test": "hook"}}, render.Text("d"), render.Text("m"))
	root := string(h)[:strings.Index(string(h), ">")+1]
	mustContainS(t, root, `data-test="hook"`)
}

func TestSameHeadingSectionsGetUniqueIDs(t *testing.T) {
	t.Parallel()
	ctx := render.WithIDScope(context.Background())
	a := string(Section(SectionConfig{Heading: "Features", Ctx: ctx}))
	b := string(Section(SectionConfig{Heading: "Features", Ctx: ctx}))
	mustContainS(t, a, `id="features"`, `aria-labelledby="features-title"`, `id="features-title"`)
	mustContainS(t, b, `id="features-2"`, `aria-labelledby="features-2-title"`, `id="features-2-title"`)
	c := string(Section(SectionConfig{Heading: "Other", ID: "plans", Ctx: ctx}))
	d := string(Section(SectionConfig{Heading: "Plans", Ctx: ctx}))
	if !strings.Contains(c, `id="plans"`) || !strings.Contains(d, `id="plans-2"`) {
		t.Errorf("explicit then derived plans:\n%s\n%s", c, d)
	}
	mustContainS(t, string(Section(SectionConfig{Heading: "Features"})), `id="features"`)
}

func TestSameSignalTabsGetUniqueIDs(t *testing.T) {
	t.Parallel()
	ctx := render.WithIDScope(context.Background())
	cfg := TabsConfig{SignalName: "view", Tabs: []TabItem{{Label: "One"}, {Label: "Two"}}, Ctx: ctx}
	a, b := string(Tabs(cfg)), string(Tabs(cfg))
	mustContainS(t, a, `id="view-tab-0"`, `id="view-panel-0"`)
	if !strings.Contains(b, `id="view-2-tab-0"`) || !strings.Contains(b, `aria-labelledby="view-2-tab-0"`) || !strings.Contains(b, `id="view-2-panel-0"`) {
		t.Errorf("second strip:\n%s", b)
	}
}

var idAttrRe = regexp.MustCompile(` id="([^"]+)"`)

func noDuplicateIDs(t *testing.T, html string) {
	t.Helper()
	seen := map[string]bool{}
	for _, m := range idAttrRe.FindAllStringSubmatch(html, -1) {
		mustTrue(t, !seen[m[1]], "id %q appears twice:\n%s", m[1], html)
		seen[m[1]] = true
	}
}

func TestTitleSlugSkipsHeadingID(t *testing.T) {
	t.Parallel()
	ctx := render.WithIDScope(context.Background())
	out := string(Section(SectionConfig{Heading: "Features", Ctx: ctx})) +
		string(Section(SectionConfig{Heading: "Features title", Ctx: ctx}))
	noDuplicateIDs(t, out)
	mustContainS(t, out, `id="features-title-2"`)
	ctx = render.WithIDScope(context.Background())
	out = string(Section(SectionConfig{Heading: "Features title", Ctx: ctx})) +
		string(Section(SectionConfig{Heading: "Features", Ctx: ctx}))
	noDuplicateIDs(t, out)
	mustContainS(t, out, `id="features-2"`)
}

func TestExplicitSectionIDWins(t *testing.T) {
	t.Parallel()
	ids := render.NewRegionBatch(render.WithIDScope(context.Background()), 1)
	ctx := ids.Context(0)
	auto := Section(SectionConfig{Heading: "Features", Ctx: ctx})
	named := Section(SectionConfig{Heading: "Pricing", ID: "features", Ctx: ctx})
	settle := ids.Settle(0)
	a, b := string(settle(auto)), string(settle(named))
	noDuplicateIDs(t, a+b)
	if !strings.Contains(b, `id="features"`) || !strings.Contains(a, `id="features-2"`) {
		t.Errorf("explicit features must stay, derived must move:\n%s\n%s", a, b)
	}
}

func TestStackScreenOption(t *testing.T) {
	t.Parallel()
	out := string(Stack(StackConfig{Screen: true}, render.Text("a"), render.Text("b")))
	mustContainS(t, out, "fui-stack--screen")
	out = string(Stack(StackConfig{}, render.Text("a")))
	mustNotContainS(t, out, "fui-stack--screen")
	css := sheetCSS(&layoutStyle)
	mustContainS(t, css, `.fui-stack--screen { min-block-size: 100dvh; }`, `.fui-stack--screen > :last-child { margin-block-start: auto; }`)
}

func TestStickyEmitsZTierAttr(t *testing.T) {
	t.Parallel()
	mustContain(t, Sticky(StickyConfig{ZIndexTier: "modal"}), `data-fui-z-tier="modal"`)
}

func TestStickyZTierWiredToCSS(t *testing.T) {
	t.Parallel()
	css := sheetCSS(&stickyStyle)
	for _, tier := range []string{"dropdown", "modal", "popover", "toast"} {
		mustContainS(t, css, `[data-fui-z-tier="`+tier+`"]`, "var(--z-"+tier)
	}
	mustNotContainS(t, css, "--z-index-sticky")
	mustContainS(t, css, "var(--z-sticky")
}

func TestStickyUnknownTierPanics(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() { Sticky(StickyConfig{ZIndexTier: "overlay"}) })
}

func sweepLayoutRule(t *testing.T, css, selector string) string {
	t.Helper()
	i := strings.Index(css, selector)
	fatalIf(t, i < 0, "selector %q not found in:\n%s", selector, css)
	rest := css[i:]
	j := strings.Index(rest, "}")
	fatalIf(t, j < 0, "selector %q has no closing brace", selector)
	return rest[:j]
}

func TestSweepLayoutPaneHostBreakpointMatchesModule(t *testing.T) {
	t.Parallel()
	js, err := os.ReadFile(filepath.Join("..", "headless", "panehost.js"))
	mustNoErr(t, err)
	m := regexp.MustCompile(`const MQ = '([^']+)'`).FindSubmatch(js)
	fatalIf(t, m == nil, "framework/headless/panehost.js declares no const MQ")
	if css := sheetCSS(&paneHostStyle); !strings.Contains(css, "@media "+string(m[1])+" {") {
		t.Errorf("the ui-pane-host sheet collapses at a different width than the module's MQ %s", m[1])
	}
}

func TestSweepLayoutContentRowPosturesAreExclusive(t *testing.T) {
	t.Parallel()
	scopes := map[string]string{
		"48rem": ":not(.fui-content-row--stack-below-lg)", "47.99rem": ":not(.fui-content-row--stack-below-lg)",
		"64rem": ".fui-content-row--stack-below-lg", "63.99rem": ".fui-content-row--stack-below-lg",
	}
	width := regexp.MustCompile(`^@media \((?:min|max)-width: ([0-9.]+rem)\)`)
	scope, checked := "", 0
	for _, line := range strings.Split(contentRowCSS(style.Theme{}), "\n") {
		if m := width.FindStringSubmatch(line); m != nil {
			scope = scopes[m[1]]
			continue
		}
		if line == "}" {
			scope = ""
			continue
		}
		if scope == "" || !strings.Contains(line, ".fui-content-row") || strings.Contains(line, "/*") {
			continue
		}
		checked++
		mustContainS(t, line, scope)
	}
	fatalIf(t, checked == 0, "no breakpoint rules found")
}

func TestSweepLayoutContentRowClaimsNoViewportHeight(t *testing.T) {
	t.Parallel()
	vh := regexp.MustCompile(`\d+d?vh\b`)
	for _, line := range strings.Split(contentRowCSS(style.Theme{}), "\n") {
		failIf(t, vh.MatchString(line) && !strings.Contains(line, "fui-content-row--viewport") && !strings.Contains(line, "fui-content-row--sticky"), "a content row rule outside Viewport and Sticky sizes to the viewport: %s", line)
	}
}

func TestSweepLayoutSelfScrollingRegionsResetStickyTop(t *testing.T) {
	t.Parallel()
	md := rowBreakpointCSS{scope: ":not(.fui-content-row--stack-below-lg)", maxw: "47.99rem", minw: "48rem"}
	cases := []struct{ name, css, selector string }{
		{"ListDetail list", sheetCSS(&listDetailStyle), ".fui-list-detail__list {"},
		{"Workbench rail", sheetCSS(&workbenchStyle), `[data-cui-comp="ui-workbench"] .fui-workbench__rail {`},
		{"PaneHost drawer", sheetCSS(&paneHostStyle), `[data-hui-pane-mode="overlay"] [data-hui-pane="tertiary"]:not([hidden]) {`},
		{"Box bounded", sheetCSS(&layoutStyle), ".fui-box--bounded {"},
		{"ContentRow sticky nav", md.stickyCSS(), ".fui-content-row__nav {"},
		{"ContentRow viewport columns", md.viewportCSS(), ".fui-content-row__workspace > .layout-content { min-block-size: 0; overflow-y: auto;"},
	}
	for _, c := range cases {
		mustContainS(t, sweepLayoutRule(t, c.css, c.selector), "--ui-sticky-top: 0px")
	}
}

func TestSweepLayoutTopStickyPartsReadStickyTop(t *testing.T) {
	t.Parallel()
	cases := []struct{ name, css, selector string }{
		{"AnchoredRail", anchoredRailCSS(style.Theme{}), `[data-cui-comp="ui-anchored-rail"] {`},
		{"Sticky top", sheetCSS(&stickyStyle), ".fui-sticky--top {"},
		{"Sticky offset", sheetCSS(&stickyStyle), ".fui-sticky--offset-md {"},
		{"ContentRow sticky frame", contentRowCSS(style.Theme{}), ".fui-content-row--sticky {"},
	}
	for _, c := range cases {
		mustContainS(t, sweepLayoutRule(t, c.css, c.selector), "var(--ui-sticky-top, 0px)")
	}
}

func TestSweepLayoutAnchoredRailStylesBothActiveSpellings(t *testing.T) {
	t.Parallel()
	rules := 0
	for _, r := range regexp.MustCompile(`([^{}]+)\{[^}]*\}`).FindAllStringSubmatch(anchoredRailCSS(style.Theme{}), -1) {
		sel := r[1]
		if !strings.Contains(sel, "is-active") && !strings.Contains(sel, `aria-current="true"`) {
			continue
		}
		rules++
		mustContainS(t, sel, "a.is-active", `a[aria-current="true"]`)
	}
	mustTrue(t, rules >= 2, "want the link and eyebrow active rules, found %d", rules)
}

func TestSweepLayoutListDetailCarriesOnlyVTWiring(t *testing.T) {
	t.Parallel()
	out := string(ListDetail(ListDetailConfig{ListLabel: "Issues", ExtraAttrs: map[string]string{
		"data-cui-vt": "detail", "data-cui-vt-when": "nav", "data-cui-rpc": "forged",
		"DATA-CUI-POLL": "5s", "data-fui-pane": "forged", "data-test": "hook",
	}}))
	mustContainS(t, out, `data-cui-vt="detail"`, `data-cui-vt-when="nav"`, `data-test="hook"`)
	for _, bad := range []string{"data-cui-rpc", "forged", "5s"} {
		mustNotContainS(t, strings.ToLower(out), strings.ToLower(bad))
	}
}

func TestSweepLayoutListDetailRequiresListLabel(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() { ListDetail(ListDetailConfig{List: render.Text("rows")}) })
}

func TestSweepLayoutResponsiveRulesUseChildCombinator(t *testing.T) {
	t.Parallel()
	css := sheetCSS(&responsiveStyle)
	rules := regexp.MustCompile(`\.fui-responsive[^{]*\{ display: none`).FindAllString(css, -1)
	fatalIf(t, len(rules) != 4, "want four hiding rules, got %d:\n%s", len(rules), css)
	for _, r := range rules {
		if !regexp.MustCompile(`\) > \.fui-responsive__(desktop|mobile) \{|-lg > \.fui-responsive__(desktop|mobile) \{`).MatchString(r) {
			t.Errorf("a Responsive rule reaches past its own variants: %s", r)
		}
	}
}

func TestSweepLayoutSheetCompoundsMarkerAndClass(t *testing.T) {
	t.Parallel()
	css := sheetCSS(&layoutStyle)
	if regexp.MustCompile(`\[data-cui-comp="ui-layout"\]\)? \.fui-`).MatchString(css) {
		t.Errorf("the ui-layout sheet reaches a layout class as a descendant of the marker, not on the same element")
	}
	mustContainS(t, css, `[data-cui-comp="ui-layout"].fui-grid`)
}

func TestSweepLayoutGridMinLadderCoversWholeRems(t *testing.T) {
	t.Parallel()
	css := sheetCSS(&layoutStyle)
	for n := 1; n <= 64; n++ {
		want := fmt.Sprintf(`.fui-grid[data-min="%drem"] { --ui-grid-min: %drem; }`, n, n)
		mustContainS(t, css, want)
	}
	mustContainS(t, css, "attr(data-min type(<length>), 16rem)")
}

func TestSweepLayoutHeroNamedByTitle(t *testing.T) {
	t.Parallel()
	out := string(Hero(HeroConfig{Title: "Ship faster"}))
	mustContainS(t, out, `aria-label="Ship faster"`)
	out = string(Hero(HeroConfig{Title: "Ship faster", AriaLabel: "Intro"}))
	if !strings.Contains(out, `aria-label="Intro"`) || strings.Contains(out, `aria-label="Ship faster"`) {
		t.Errorf("AriaLabel does not replace the Title as the Hero's name:\n%s", out)
	}
}

func TestSweepLayoutHeroSplitAriaLabelWinsOverHeadingID(t *testing.T) {
	t.Parallel()
	out := string(HeroSplit(HeroSplitConfig{AriaLabel: "Intro", HeadingID: "intro-h"}))
	if !strings.Contains(out, `aria-label="Intro"`) || strings.Contains(out, "aria-labelledby") {
		t.Errorf("HeroSplit with AriaLabel and HeadingID must be named by AriaLabel alone:\n%s", out)
	}
}

func TestSweepLayoutPaneHostOpensOnlyAFilledPane(t *testing.T) {
	t.Parallel()
	mustNotContain(t, PaneHost(PaneHostConfig{Primary: render.Text("p"), SecondaryOpen: true, TertiaryOpen: true}), "-open")
}

func TestSweepLayoutPaneHostColumnsFollowTheHook(t *testing.T) {
	t.Parallel()
	css := sheetCSS(&paneHostStyle)
	media := strings.Index(css, "@media")
	rules := 0
	for _, r := range regexp.MustCompile(`([^{}]+)\{([^}]*)\}`).FindAllStringSubmatch(css[:media], -1) {
		if !strings.Contains(r[2], "-w, ") || !strings.Contains(r[2], "grid-template-columns") {
			continue
		}
		rules++
		failIf(t, !strings.Contains(r[1], "-open") || !strings.Contains(r[1], "[data-hui-pane-open~="), "a pane-host column rule does not key off both the open class and data-hui-pane-open: %s", r[1])
	}
	mustTrue(t, rules == 3, "want three column rules, found %d", rules)
}

func TestSweepLayoutContentRowEmptyAsideReleasesWidth(t *testing.T) {
	t.Parallel()
	mustContainS(t, contentRowCSS(style.Theme{}), ".fui-content-row__aside:has(> [data-cui-outlet]:empty) { display: none; }")
}

func TestSweepLayoutContentRowStickyNavDoesNotStretch(t *testing.T) {
	t.Parallel()
	md := rowBreakpointCSS{scope: ":not(.fui-content-row--stack-below-lg)", maxw: "47.99rem", minw: "48rem"}
	mustContainS(t, sweepLayoutRule(t, md.stickyCSS(), ".fui-content-row__nav {"), "align-self: flex-start")
}

func TestWorkbenchRailScrollsIndependently(t *testing.T) {
	t.Parallel()
	css := sheetCSS(&workbenchStyle)
	rail := sectionOf(t, css, `[data-cui-comp="ui-workbench"] .fui-workbench__rail`)
	fatalIf(t, !strings.Contains(rail, "overflow-y: auto"), "the rail does not scroll on its own:\n%s", rail)
	root := sectionOf(t, css, `[data-cui-comp="ui-workbench"] {`)
	mustContainS(t, root, "block-size: 100dvh")
	fatalIf(t, !strings.Contains(root, "overflow: clip"), "the shell scrolls as a page, which defeats the rail's own scroll:\n%s", root)
	bounded := sectionOf(t, css, `:where(.fui-box--bounded) > [data-cui-comp="ui-workbench"] {`)
	mustContainS(t, bounded, "var(--ui-box-bounded-size, 20rem)")
}

func TestWorkbenchPaneFillsAnIframe(t *testing.T) {
	t.Parallel()
	rule := sectionOf(t, sheetCSS(&workbenchStyle), `[data-cui-comp="ui-workbench"] .fui-workbench__pane > iframe`)
	mustContainS(t, rule, "inline-size: 100%", "block-size: 100%", "border: 0")
}

func TestWorkbenchRailWidthIsANamedModifier(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		width WorkbenchRailWidth
		class string
	}{
		{WorkbenchRailDefault, `class="fui-workbench"`},
		{WorkbenchRailNarrow, `class="fui-workbench fui-workbench--rail-narrow"`},
		{WorkbenchRailWide, `class="fui-workbench fui-workbench--rail-wide"`},
	} {
		out := string(Workbench(WorkbenchConfig{RailWidth: tc.width, Rail: render.Text("rail"), Pane: render.Text("pane")}))
		root := out[:strings.Index(out, ">")+1]
		mustContainS(t, root, tc.class)
		mustNotContainS(t, root, "style=")
	}
	css := sheetCSS(&workbenchStyle)
	mustContainS(t, css, "var(--ui-workbench-rail-narrow, 240px)", "var(--ui-workbench-rail-wide, 480px)")
}

func TestWorkbenchUnknownRailWidthPanics(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() { Workbench(WorkbenchConfig{RailWidth: "480px"}) })
}

func TestWorkbenchRendersBothRegions(t *testing.T) {
	t.Parallel()
	out := string(Workbench(WorkbenchConfig{Rail: render.Text("RAILCONTENT"), Pane: render.Text("PANECONTENT"), ExtraAttrs: html.Attrs{"aria-label": "Inspector"}}))
	mustContainS(t, out, `data-cui-comp="ui-workbench"`)
	if !strings.Contains(out, `aria-label="Inspector"`) {
		t.Fatalf("ExtraAttrs did not reach the root:\n%s", out)
	}
	ri, pi := strings.Index(out, "RAILCONTENT"), strings.Index(out, "PANECONTENT")
	fatalIf(t, ri < 0 || pi < 0, "a region did not render:\n%s", out)
	fatalIf(t, ri > pi, "pane rendered before rail — reading and tab order would start in the pane:\n%s", out)
}

func TestWorkbenchStacksOnNarrowViewports(t *testing.T) {
	t.Parallel()
	css := sheetCSS(&workbenchStyle)
	fatalIf(t, !strings.Contains(css, "@media (max-width: 720px)"), "no narrow-viewport rule — the 320px rail would sit beside the pane on a phone")
	tail := css[strings.Index(css, "@media (max-width: 720px)"):]
	mustContainS(t, tail, "display: block")
}

func sectionOf(t *testing.T, css, selector string) string {
	t.Helper()
	i := strings.Index(css, selector)
	fatalIf(t, i < 0, "selector %q not found in the component stylesheet", selector)
	rest := css[i:]
	end := strings.Index(rest, "}")
	fatalIf(t, end < 0, "selector %q has no closing brace", selector)
	return rest[:end]
}

func TestWorkbenchExtraAttrsCannotOverrideOwned(t *testing.T) {
	t.Parallel()
	h := string(Workbench(WorkbenchConfig{
		RailWidth: WorkbenchRailWide, Class: "mine",
		Rail: render.Text("rail"), Pane: render.Text("pane"),
		ExtraAttrs: map[string]string{"data-test": "hook", "style": "evil", "Class": "evil", "data-cui-comp": "spoof"},
	}))
	root := h[:strings.Index(h, ">")+1]
	mustNotContainS(t, root, "evil", "spoof", "style=")
	mustContainS(t, root, `data-test="hook"`, `class="fui-workbench fui-workbench--rail-wide mine"`)
}

func TestContentRowAsideLandmarkAfterMain(t *testing.T) {
	t.Parallel()
	h := string(ContentRow(ContentRowConfig{Aside: render.Text("Events"), AsideLabel: "Activity", Toolbar: Toolbar(ToolbarConfig{Label: "Actions", Groups: []ToolbarGroup{{Children: []render.HTML{render.Text("Create")}}}})}, render.Tag("main", nil, render.Text("Detail"))))
	if !strings.Contains(h, `aria-label="Activity"`) || strings.Index(h, "</main>") > strings.Index(h, "<aside") {
		t.Fatalf("aside must be labelled and follow main: %s", h)
	}
	fatalIf(t, strings.Index(h, "Create") > strings.Index(h, "<main"), "toolbar must precede main: %s", h)
}

func TestListDetailAccessibleScrollRegion(t *testing.T) {
	t.Parallel()
	h := string(ListDetail(ListDetailConfig{ListLabel: "Issues", List: render.Text("List"), Detail: render.Text("Detail")}))
	if !strings.Contains(h, `aria-label="Issues"`) || !strings.Contains(h, `tabindex="0"`) {
		t.Fatalf("list must be a labelled keyboard-reachable region: %s", h)
	}
	fatalIf(t, strings.Index(h, "List") > strings.Index(h, "Detail"), "list must precede detail: %s", h)
}

func TestListDetailOnlyCarriesLayoutTransitionWiring(t *testing.T) {
	t.Parallel()
	h := string(ListDetail(ListDetailConfig{ListLabel: "Issues", ExtraAttrs: map[string]string{
		"data-cui-vt": "detail-region", "data-cui-vt-when": "(max-width: 767px)",
		"data-cui-comp": "spoof", "data-cui-open": "spoof", "DATA-CUI-RUN": "spoof",
		"class": "spoof",
	}}))
	mustNotContainS(t, h, "spoof")
	if !strings.Contains(h, `data-cui-vt="detail-region"`) || !strings.Contains(h, `data-cui-vt-when="(max-width: 767px)"`) {
		t.Fatalf("layout transition wiring was lost: %s", h)
	}
}
