package siteheader_test

import (
	"context"
	"regexp"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/packages/siteheader"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
)

func TestHeaderLinksUseThemeFocusRing(t *testing.T) {
	entry, ok := registry.Lookup(siteheader.Style.Name())
	if !ok {
		t.Fatal("header stylesheet is not registered")
	}
	css := entry.CSSFor(style.DefaultTheme())
	ring := regexp.MustCompile(`([^{}]+)\{\s*outline:\s*var\(--stroke-focus\) solid var\(--color-text-subtle\);\s*outline-offset:\s*var\(--stroke-focus-offset\)\s*;?\s*\}`)
	selectors := make(map[string]bool)
	for _, rule := range ring.FindAllStringSubmatch(css, -1) {
		for selector := range strings.SplitSeq(rule[1], ",") {
			selectors[strings.TrimSpace(selector)] = true
		}
	}
	for _, selector := range []string{".toggle", ".brand", ".links a", ".panel-links a"} {
		if !selectors[selector+":focus-visible"] {
			t.Errorf("%s lacks the theme focus ring", selector)
		}
	}
}

// testMark stands in for the app's logo: a monochrome currentColor SVG,
// the shape .mark colours with the theme's primary.
const testMark = `<svg width="24" height="24" viewBox="0 0 24 24" aria-hidden="true"><circle cx="12" cy="12" r="10" fill="currentColor"/></svg>`

// full is a representative Config: brand with a mark, a section link,
// a call to action and a bar action.
func full() siteheader.Config {
	return siteheader.Config{
		Name: "Example",
		Mark: render.Raw(testMark),
		Links: []siteheader.Link{
			{Label: "Overview", Href: "/"},
			{Label: "Help", Href: "/help", Section: true},
		},
		CTA:     siteheader.Link{Label: "Get started", Href: "/pricing"},
		Actions: render.Raw(`<button type="button" data-test-action>Toggle theme</button>`),
	}
}

func TestRenderBarLandmarks(t *testing.T) {
	html := string(siteheader.Render(full()))
	for _, want := range []string{
		// The banner landmark, owned by this package's style.
		"<header", `role="banner"`, `data-cui-scope="siteheader"`,
		// The bar and its regions.
		`class="bar"`, `class="brand"`, `class="links"`, `class="end"`,
		`aria-label="Primary"`,
		// The brand link carries the name and links home.
		`href="/"`, "Example",
		// The action stays in the bar.
		`data-test-action`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("rendered bar missing %q:\n%s", want, html)
		}
	}
}

func TestRenderMarkOptional(t *testing.T) {
	with := string(siteheader.Render(full()))
	if !strings.Contains(with, `class="mark"`) {
		t.Errorf("Mark should draw inside the brand link:\n%s", with)
	}
	// The mark precedes the wordmark inside the brand link.
	if strings.Index(with, `class="mark"`) > strings.Index(with, "Example") {
		t.Errorf("Mark should be drawn before Name:\n%s", with)
	}

	cfg := full()
	cfg.Mark = ""
	without := string(siteheader.Render(cfg))
	if strings.Contains(without, `class="mark"`) {
		t.Errorf("zero Mark should draw nothing:\n%s", without)
	}
	if !strings.Contains(without, "Example") {
		t.Errorf("the wordmark survives without a mark:\n%s", without)
	}
}

func TestRenderSectionLinkMarking(t *testing.T) {
	html := string(siteheader.Render(full()))
	// Only the Section link carries the prefix-match attribute the
	// runtime's active-link pass reads, in the bar's nav and again in
	// the phone menu's.
	i := strings.Index(html, `href="/help"`)
	if i < 0 || !strings.Contains(html[:i], "data-cui-match-prefix") {
		t.Errorf("the section link should carry data-cui-match-prefix before its href:\n%s", html)
	}
	if n := strings.Count(html, "data-cui-match-prefix"); n != 2 {
		t.Errorf("the section link should be marked in the bar and the phone menu, found %d markers", n)
	}
}

func TestRenderCTAOptional(t *testing.T) {
	with := string(siteheader.Render(full()))
	for _, want := range []string{`class="bar-cta"`, `class="panel-cta"`, "Get started"} {
		if !strings.Contains(with, want) {
			t.Errorf("the call to action should draw in the bar and the phone menu (%q missing):\n%s", want, with)
		}
	}

	cfg := full()
	cfg.CTA = siteheader.Link{}
	without := string(siteheader.Render(cfg))
	for _, banned := range []string{`class="bar-cta"`, `class="panel-cta"`, "Get started"} {
		if strings.Contains(without, banned) {
			t.Errorf("a zero CTA should draw neither button (%q present):\n%s", banned, without)
		}
	}
}

func TestRenderPhoneMenu(t *testing.T) {
	html := string(siteheader.Render(full()))
	for _, want := range []string{
		"<details", `class="menu"`, "<summary", `class="toggle"`, `class="panel"`, `class="panel-links"`,
		"data-hui-disclosure-trap", `aria-label="Toggle navigation"`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("the phone menu missing %q:\n%s", want, html)
		}
	}

	cfg := full()
	cfg.Links = nil
	// With no links the CTA still builds the menu; with neither, none.
	cfg.CTA = siteheader.Link{}
	none := string(siteheader.Render(cfg))
	if strings.Contains(none, "<details") {
		t.Errorf("no links and no CTA should draw no phone menu:\n%s", none)
	}
}

func TestHeaderSpeaksTheLocale(t *testing.T) {
	cat := i18n.NewMapCatalog()
	cat.Set("es", "ui.nav.primary", i18n.Message{Text: "Principal"})
	cat.Set("es", "ui.nav.mobilePrimary", i18n.Message{Text: "Principal móvil"})
	cat.Set("es", "ui.nav.toggle", i18n.Message{Text: "Abrir navegación"})
	cfg := full()
	cfg.Ctx = i18n.WithTranslator(i18n.WithContext(context.Background(), i18n.Locale{Tag: "es"}), i18n.NewTranslator(cat, "en"))
	got := string(siteheader.Render(cfg))
	for _, want := range []string{`aria-label="Principal"`, `aria-label="Principal móvil"`, `aria-label="Abrir navegación"`} {
		if !strings.Contains(got, want) {
			t.Errorf("an es header lacks %s:\n%s", want, got)
		}
	}
}

func TestHeaderWithoutCtxUsesTheDefaultTranslator(t *testing.T) {
	cat := i18n.NewMapCatalog()
	cat.Set("es", "ui.nav.primary", i18n.Message{Text: "Principal"})
	cat.Set("es", "ui.nav.toggle", i18n.Message{Text: "Abrir navegación"})
	prev := i18n.Default()
	i18n.SetDefault(i18n.NewTranslator(cat, "es"))
	t.Cleanup(func() { i18n.SetDefault(prev) })
	got := string(siteheader.Render(full()))
	for _, want := range []string{`aria-label="Principal"`, `aria-label="Abrir navegación"`} {
		if !strings.Contains(got, want) {
			t.Errorf("a header with no Ctx ignores the default translator, lacks %s:\n%s", want, got)
		}
	}
}

func TestHeaderBoundsOverflowingDesktopLinksAndCTA(t *testing.T) {
	entry, ok := registry.Lookup(siteheader.Style.Name())
	if !ok {
		t.Fatal("header stylesheet is not registered")
	}
	css := entry.CSSFor(style.DefaultTheme())
	for _, want := range []string{"min-inline-size:0", "overflow-x:auto", "max-inline-size:50%", "scroll-padding-inline:calc(var(--stroke-focus)+var(--stroke-focus-offset))"} {
		if !strings.Contains(strings.ReplaceAll(css, " ", ""), want) {
			t.Errorf("header CSS missing %q:\n%s", want, css)
		}
	}
}
