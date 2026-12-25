package ui_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/i18nui"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/ui/theme"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
)

func skipLinkHTMLServer(t *testing.T, doc string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(doc))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func buildSkipLinkTestPage(dir string) string {
	skip := ui.SkipLink(ui.SkipLinkConfig{
		ID:     "skip-main",
		Target: "main-content",
		Text:   "Skip to main content",
	})
	body := render.Join(
		skip,
		render.Raw(`<header style="position:fixed;top:0;left:0;right:0;height:56px;z-index:100;background:#fff;">`+
			`<a id="nav-1" href="#n1">Home</a> <a id="nav-2" href="#n2">Pricing</a> <a id="nav-3" href="#n3">Docs</a>`+
			`</header>`),
		render.Raw(`<main id="main-content" tabindex="-1" style="margin-top:80px;min-height:1200px;">`+
			`<h1>Article</h1><button id="first-in-main" type="button">Primary action</button>`+
			`</main>`),
	)
	th := theme.Default()
	css := th.CSSCustomProperties() + ui.ComponentCSS(body, th)
	return `<!doctype html><html lang="en" dir="` + dir + `"><head><meta charset="utf-8"><style>` + css + `</style></head><body>` + string(body) + `<span id="ready">ok</span></body></html>`
}

// TestSkipLinkKeyboardAndScreenReaderContract exercises WCAG 2.4.1, 2.4.7,
// and 2.4.11 for ui.SkipLink in a real browser with zero JavaScript loaded.
func TestSkipLinkKeyboardAndScreenReaderContract(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	t.Run("ltr-zero-js-bypass-flow", assertSkipLinkLTRBypassFlow)
	t.Run("rtl-reveals-at-top-right", assertSkipLinkRTLReveal)
	t.Run("locale-and-extra-attrs-safety", assertSkipLinkLocaleAndAttrs)
}

func assertSkipLinkLTRBypassFlow(t *testing.T) {
	srv := skipLinkHTMLServer(t, buildSkipLinkTestPage("ltr"))
	ctx := moduleTestCtxURL(t, srv.URL, chromedp.EmulateViewport(1280, 900),
		chromedptest.Send(emulation.SetFocusEmulationEnabled, emulation.SetFocusEmulationEnabledParams{Enabled: true}))
	assertSkipLinkAtRest(t, ctx)
	assertSkipLinkRevealedOnTab(t, ctx)
	assertSkipLinkEnterBypassesNav(t, ctx)
}

func assertSkipLinkAtRest(t *testing.T, ctx context.Context) {
	t.Helper()
	var rest struct {
		Tag, Href, Text, Display, Visibility, AriaHidden string
		OffScreen                                        bool
	}
	if err := chromedp.Do(ctx, chromedptest.EvalInto(`(() => {
		const el = document.getElementById('skip-main');
		const cs = getComputedStyle(el);
		const r = el.getBoundingClientRect();
		return {
			Tag: el.tagName.toLowerCase(),
			Href: el.getAttribute('href') || '',
			Text: (el.textContent || '').trim(),
			Display: cs.display,
			Visibility: cs.visibility,
			AriaHidden: el.getAttribute('aria-hidden') || '',
			OffScreen: r.left < -100 || (r.width <= 1 && r.height <= 1),
		};
	})()`, &rest)); err != nil {
		t.Fatal(err)
	}
	if rest.Tag != "a" || rest.Href != "#main-content" || rest.Text != "Skip to main content" {
		t.Fatalf("unexpected semantics at rest: %+v", rest)
	}
	if rest.Display == "none" || rest.Visibility == "hidden" || rest.AriaHidden == "true" {
		t.Fatalf("SkipLink must remain accessible to screen readers at rest, got %+v", rest)
	}
	if !rest.OffScreen {
		t.Fatalf("SkipLink must stay visually off-screen before focus: %+v", rest)
	}
}

func assertSkipLinkRevealedOnTab(t *testing.T, ctx context.Context) {
	t.Helper()
	var revealed struct {
		ActiveID                 string
		Top, Left, Width, Height float64
		OnTop, HasOutline        bool
	}
	if err := chromedp.Do(ctx,
		chromedp.KeyEvent(kb.Tab),
		chromedptest.EvalInto(`(() => {
			const el = document.getElementById('skip-main');
			const r = el.getBoundingClientRect();
			const cs = getComputedStyle(el);
			const hit = document.elementFromPoint(r.left + r.width/2, r.top + r.height/2);
			return {
				ActiveID: document.activeElement?.id || '',
				Top: r.top, Left: r.left, Width: r.width, Height: r.height,
				OnTop: hit === el || el.contains(hit),
				HasOutline: cs.outlineStyle !== 'none' && parseFloat(cs.outlineWidth) > 0,
			};
		})()`, &revealed),
	); err != nil {
		t.Fatal(err)
	}
	if revealed.ActiveID != "skip-main" {
		t.Fatalf("first Tab focused %q, want \"skip-main\"", revealed.ActiveID)
	}
	if revealed.Left < 0 || revealed.Top < 0 || revealed.Width < 80 || revealed.Height < 30 {
		t.Fatalf("focused SkipLink not visibly revealed inside viewport: %+v", revealed)
	}
	if !revealed.OnTop {
		t.Fatalf("focused SkipLink is obscured by header or another element: %+v", revealed)
	}
	if !revealed.HasOutline {
		t.Errorf("focused SkipLink missing :focus-visible outline: %+v", revealed)
	}
}

func assertSkipLinkEnterBypassesNav(t *testing.T, ctx context.Context) {
	t.Helper()
	var afterEnter struct {
		Hash, AfterEnterID, NextTabID string
		SkipOffScreen                 bool
	}
	if err := chromedp.Do(ctx,
		chromedptest.PressEnter(),
		chromedptest.EvalInto(`document.activeElement?.id || ''`, &afterEnter.AfterEnterID),
		chromedptest.EvalInto(`location.hash`, &afterEnter.Hash),
		chromedp.KeyEvent(kb.Tab),
		chromedptest.EvalInto(`document.activeElement?.id || ''`, &afterEnter.NextTabID),
		chromedptest.EvalInto(`(() => {
			const r = document.getElementById('skip-main').getBoundingClientRect();
			return r.left < -100 || (r.width <= 1 && r.height <= 1);
		})()`, &afterEnter.SkipOffScreen),
	); err != nil {
		t.Fatal(err)
	}
	if afterEnter.Hash != "#main-content" {
		t.Errorf("Enter hash = %q, want \"#main-content\"", afterEnter.Hash)
	}
	if afterEnter.AfterEnterID != "main-content" {
		t.Errorf("Enter did not move focus to target landmark: got %q, want \"main-content\"", afterEnter.AfterEnterID)
	}
	if afterEnter.NextTabID != "first-in-main" {
		t.Errorf("Tab after skip landed on %q (did not bypass nav links), want \"first-in-main\"", afterEnter.NextTabID)
	}
	if !afterEnter.SkipOffScreen {
		t.Error("SkipLink stayed visible after focus moved away")
	}
}

func assertSkipLinkRTLReveal(t *testing.T) {
	srv := skipLinkHTMLServer(t, buildSkipLinkTestPage("rtl"))
	ctx := moduleTestCtxURL(t, srv.URL, chromedp.EmulateViewport(1280, 900),
		chromedptest.Send(emulation.SetFocusEmulationEnabled, emulation.SetFocusEmulationEnabledParams{Enabled: true}))

	var rect struct{ Left, Right, Top float64 }
	if err := chromedp.Do(ctx,
		chromedp.KeyEvent(kb.Tab),
		chromedptest.EvalInto(`(() => {
			const r = document.getElementById('skip-main').getBoundingClientRect();
			return {Left: r.left, Right: r.right, Top: r.top};
		})()`, &rect),
	); err != nil {
		t.Fatal(err)
	}
	if rect.Left < 900 || rect.Right > 1280 || rect.Top < 0 {
		t.Errorf("in RTL, focused SkipLink should reveal at top-right (inline-start); got %+v", rect)
	}
}

func assertSkipLinkLocaleAndAttrs(t *testing.T) {
	cat := i18n.NewMapCatalog()
	cat.Set("es", i18nui.SkipToMain.Key(), i18n.Message{Text: "Saltar al contenido principal"})
	ctx := i18n.WithTranslator(i18n.WithContext(context.Background(), i18n.Locale{Tag: "es"}), i18n.NewTranslator(cat, "en"))
	out := string(ui.SkipLink(ui.SkipLinkConfig{
		Ctx:        ctx,
		Target:     "#main-content",
		ExtraAttrs: html.Attrs{"href": "javascript:alert(1)", "onclick": "evil()", "data-test": "ok"},
	}))
	if !strings.Contains(out, `href="#main-content"`) {
		t.Errorf("expected safe href=\"#main-content\", got %s", out)
	}
	if strings.Contains(out, "javascript:") || strings.Contains(out, "onclick") {
		t.Errorf("ExtraAttrs leaked unsafe attr: %s", out)
	}
	if !strings.Contains(out, `data-test="ok"`) {
		t.Errorf("expected safe data-test attr: %s", out)
	}
	if !strings.Contains(out, "Saltar al contenido principal") {
		t.Errorf("expected Spanish localized default text, got: %s", out)
	}
}
