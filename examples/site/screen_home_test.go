package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework/gallery"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
)

func TestHomeMarkupUsesOnlyKitClasses(t *testing.T) {
	t.Parallel()
	out := string((&HomeScreen{}).Render()) + string(tourDemo((&TourScreen{}).Render())) + string(tourDemo((&TourScreen{showLayout: true}).Render()))
	classRe := regexp.MustCompile(`class="([^"]*)"`)
	for _, m := range classRe.FindAllStringSubmatch(out, -1) {
		for _, c := range strings.Fields(m[1]) {
			if strings.HasPrefix(c, "fui-") || strings.HasPrefix(c, "is-") || strings.HasPrefix(c, "tk-") {
				continue
			}
			t.Errorf("home markup carries non-kit class %q", c)
		}
	}
	if strings.Contains(out, `style="`) {
		t.Error("home markup carries an inline style attribute")
	}
}

func TestHomeKeepsCopyAndLinks(t *testing.T) {
	t.Parallel()
	out := body(t, "/")
	if got := strings.Count(between(out, "<body", "</body>"), "fui-code-block--scroll"); got != 3 {
		t.Errorf("want all three example bodies to scroll independently, got %d", got)
	}
	for _, want := range []string{
		">Full-stack web apps in Go</h1>", "one developer working with coding agents", "No separate frontend build",
		"Get started", `href="/get-started"`, "Why GoFastr?", `href="/philosophy"`,
		"A tour of GoFastr", fmt.Sprintf("Browse %d components", len(gallery.Catalog)),
		"Progressive hydration", "runtime tree shaking", "Shared layouts", "delta navigation", measuredRuntimeGz(),
		"A shared layout keeps surrounding controls mounted while navigation swaps only the screen inside tree.Primary().",
		"NewLayout", "layout.go", "watch the counter keep its value",
		"Working with agents", "gofastr dev", "gofastr verify", `href="/philosophy/llm.md"`,
		`href="/tour/counter/#tour-navigation"`, "Try the shared layout demo →", "Read layouts guide →", `src="/flight.svg"`,
		"core", "framework", "full-stack",
		"go install github.com/DonaldMurillo/gofastr/cmd/gofastr@",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("home page lost %q", want)
		}
	}
	for _, unwanted := range []string{"Meridian", "meridian.local", "Built with GoFastr.", "Numbers you can check.", `href="/docs/states"`, "fui-counter"} {
		if strings.Contains(out, unwanted) {
			t.Errorf("home page still shows %q", unwanted)
		}
	}
}

func TestHomeLinksToGuides(t *testing.T) {
	t.Parallel()
	home := body(t, "/")
	for _, link := range []struct{ path, label string }{
		{"/components/", fmt.Sprintf("Browse %d components →", len(gallery.Catalog))},
		{"/docs/browser-runtime", "runtime tree shaking"},
		{"/docs/layouts", "Read layouts guide →"},
		{"/tour/counter/#tour-navigation", "Try the shared layout demo →"},
		{"/docs/building-with-agents", "Working with coding agents →"},
		{"/get-started", "Build your first app →"},
	} {
		anchor := regexp.MustCompile(`<a\b[^>]*href="` + regexp.QuoteMeta(link.path) + `"[^>]*>` + regexp.QuoteMeta(link.label) + `</a>`)
		if !anchor.MatchString(home) {
			t.Errorf("home page missing %q link to %s", link.label, link.path)
		}
		body(t, strings.TrimSuffix(link.path, "#tour-navigation"))
	}
}

// TestHomeLLMMDCarriesHomepage pins that /llm.md converts the whole
// homepage, since the HomeScreen renders all of it rather than a layout.
func TestHomeLLMMDCarriesHomepage(t *testing.T) {
	t.Parallel()
	md := body(t, "/llm.md")
	for _, want := range []string{
		homeTitle, "one developer working with coding agents",
		"go install github.com/DonaldMurillo/gofastr/cmd/gofastr@",
		"/philosophy", "/get-started", "/components/",
		"Progressive hydration", "Shared layouts", "/tour/counter/", "Working with agents",
	} {
		if !strings.Contains(md, want) {
			t.Errorf("/llm.md lost %q", want)
		}
	}
}

func TestTourPagesShareTheCounter(t *testing.T) {
	t.Parallel()
	for path, sample := range map[string]string{tourCounterPath: "SignalName", tourLayoutPath: "NewLayout"} {
		page := body(t, path)
		for _, want := range []string{"fui-counter", sample, `href="/"`, `href="/tour/counter/#tour-navigation"`, `href="/tour/layout/#tour-navigation"`, `href="/docs/layouts"`} {
			if !strings.Contains(page, want) {
				t.Errorf("%s lost %q", path, want)
			}
		}
	}
}

func TestHomeTourDelta(t *testing.T) {
	t.Parallel()
	site := newTestApp(t).Router()
	for _, step := range []struct{ from, to, sample string }{
		{"/tour/counter/", "/tour/layout/", "NewLayout"},
		{"/tour/layout/", "/tour/counter/", "SignalName"},
	} {
		request := httptest.NewRequest(http.MethodGet, step.to, nil)
		request.Host = "localhost:8083"
		request.Header.Set("X-Gofastr-Navigate", "1")
		request.Header.Set("X-Gofastr-From", step.from)
		request.Header.Set("X-Gofastr-Fills", "2")
		response := httptest.NewRecorder()
		site.ServeHTTP(response, request)
		if response.Code != http.StatusOK || response.Header().Get("X-Gofastr-Partial") != "true" || response.Header().Get("X-Gofastr-Swap") != "g:/tour/:tour" {
			t.Fatalf("%s → %s: expected a partial response for the tour slot, got %d %q", step.from, step.to, response.Code, response.Header().Get("X-Gofastr-Swap"))
		}
		markup := response.Body.String()
		if !strings.Contains(markup, step.sample) || strings.Contains(markup, "fui-counter") || strings.Contains(markup, "Back to home") {
			t.Errorf("%s: expected the %s sample without the shared counter or back link", step.to, step.sample)
		}
	}
}

func TestHomeDeltaNavigationBetweenDocs(t *testing.T) {
	t.Parallel()
	request := httptest.NewRequest(http.MethodGet, "/components/datepicker", nil)
	request.Host = "localhost:8083"
	request.Header.Set("X-Gofastr-Navigate", "1")
	request.Header.Set("X-Gofastr-From", "/docs/overview")
	request.Header.Set("X-Gofastr-Fills", "2")
	response := httptest.NewRecorder()
	newTestApp(t).Router().ServeHTTP(response, request)
	if response.Code != http.StatusOK || response.Header().Get("X-Gofastr-Partial") != "true" || !strings.Contains(response.Body.String(), "data-hui-datepicker") {
		t.Fatal("expected a partial navigation containing the date picker")
	}
	if slot := response.Header().Get("X-Gofastr-Swap"); slot != "g:/:docs" {
		t.Errorf("expected shared docs layout, got swap slot %q", slot)
	}
}

func TestE2EHomeReadingOrder(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)
	for _, width := range []int64{1440, 390, 320} {
		var layout struct {
			Artwork, TitleFirst, ActionsFirst, ImportsFit bool
		}
		if err := chromedp.Do(ctx,
			chromedp.EmulateViewport(width, 900),
			chromedp.Navigate(base+"/"), pageReady(),
			chromedp.Click(chromedp.CSS(`#tour-dev summary`)),
			chromedptest.EvalInto(`(() => {
				const bounds = selector => document.querySelector(selector).getBoundingClientRect();
				const image = document.querySelector('[aria-label="Hero"] img');
				const art = image.getBoundingClientRect();
				const title = bounds('h1');
				const action = bounds('[aria-label="Hero"] a[href="/get-started"]');
				const tour = bounds('#tour-html');
				const tabs = bounds('.fui-code-tabs__nav');
				const code = document.querySelector('.fui-code-tabs__panel pre');
				const imports = [...code.querySelectorAll('.fui-code-block__line')].filter(line => line.textContent.includes('github.com/'));
				return {
					Artwork: image.naturalWidth > 0 && art.bottom <= title.top && (innerWidth > 390 || (art.left === 0 && art.right === innerWidth)),
					TitleFirst: title.bottom <= action.top && document.querySelectorAll('main h1').length === 1,
					ActionsFirst: action.bottom <= tour.top && tabs.top >= tour.bottom && tabs.width > 0,
					ImportsFit: imports.length > 0 && imports.every(line => line.scrollWidth <= line.clientWidth)
				};
			})()`, &layout),
		); err != nil {
			t.Fatal(err)
		}
		if !layout.Artwork || !layout.TitleFirst || !layout.ActionsFirst || (width == 1440 && !layout.ImportsFit) {
			t.Errorf("%dpx homepage: %+v", width, layout)
		}
	}
}

func TestE2EHomeTourPreservesCounter(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)
	const kept = `window.tourCounter === document.querySelector('#tour-navigation .fui-counter') && window.tourCounter.querySelector('.fui-counter__value').textContent === '1'`
	var forward, back bool
	if err := chromedp.Do(ctx,
		chromedp.EmulateViewport(390, 844),
		chromedp.Navigate(base+"/tour/counter/"), pageReady(),
		chromedp.Click(chromedp.CSS(`#tour-navigation .fui-counter__inc`)),
		waitFor(`document.querySelector('.fui-counter__value').textContent === '1'`),
		chromedp.Evaluate[chromedp.Void](`window.tourCounter = document.querySelector('#tour-navigation .fui-counter')`),
		chromedp.Click(chromedp.CSS(`a[href="/tour/layout/#tour-navigation"]`)),
		waitFor(`location.pathname === '/tour/layout/' && document.querySelector('#tour-navigation pre')?.textContent.includes('NewLayout')`),
		chromedptest.EvalInto(kept, &forward),
		chromedp.Evaluate[chromedp.Void](`history.back()`),
		waitFor(`location.pathname === '/tour/counter/' && document.querySelector('#tour-navigation pre')?.textContent.includes('SignalName')`),
		chromedptest.EvalInto(kept, &back),
	); err != nil {
		t.Fatal(err)
	}
	if !forward || !back {
		t.Errorf("counter node and value preserved: forward=%v back=%v", forward, back)
	}
}

func TestE2EHomeRuntimeDemo(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := startE2EServer(t)
	for _, width := range []int64{320, 390} {
		t.Run(fmt.Sprint(width), func(t *testing.T) {
			checkHomeRuntimeDemo(t, base, width)
		})
	}
}

func checkHomeRuntimeDemo(t *testing.T, base string, width int64) {
	t.Helper()
	ctx := newE2EBrowserCtx(t)
	const requests = `performance.getEntriesByType('resource').filter(entry => entry.name.includes('/runtime/headless-controls.js')).length`
	const triggerTop = `document.querySelector('[data-cui-open="home-slider"]').offsetTop`
	const watchOpen = `document.addEventListener('fui:widget-open', ({detail: {root}}) => {
		const panel = root.querySelector('.cui-panel');
		if (panel) panel.openHeight = panel.offsetHeight;
	})`
	const heights = `(() => {
		const panel = document.querySelector('dialog:modal .cui-panel');
		return [panel.openHeight, panel.offsetHeight];
	})()`
	var slider, stepper [2]int
	var before, after int
	var cold, first, second int
	if err := chromedp.Do(ctx,
		chromedp.EmulateViewport(width, 844),
		chromedp.Navigate(base+"/"), pageReady(),
		waitFor(`document.querySelector('[data-site-runtime-demo]')?.textContent === 'Not loaded'`),
		chromedptest.EvalInto(requests, &cold),
		chromedptest.EvalInto(triggerTop, &before),
		chromedp.Evaluate[chromedp.Void](watchOpen),
		chromedp.Click(chromedp.CSS(`[data-cui-open="home-slider"]`)),
		waitFor(`document.querySelector('[data-site-runtime-demo]').textContent === 'Loaded'`),
		chromedp.SendKeys(chromedp.ID("home-volume"), kb.ArrowRight),
		waitFor(`document.querySelector('[data-hui-slider-output]')?.textContent === '41'`),
		waitFor(`!!document.querySelector('link[data-cui-style="ui-slider"]')?.sheet && !!document.querySelector('link[data-cui-style="home-slider"]')?.sheet`),
		chromedptest.EvalInto(heights, &slider),
		chromedptest.EvalInto(requests, &first),
		chromedp.KeyEvent(kb.Escape),
		waitFor(`!document.querySelector('[data-cui-widget="home-slider"]')`),
		chromedptest.EvalInto(triggerTop, &after),
		chromedp.Click(chromedp.CSS(`[data-cui-open="home-stepper"]`)),
		chromedp.Click(chromedp.CSS(`[data-hui-number-input-increment]`)),
		waitFor(`document.getElementById('home-quantity')?.value === '2'`),
		waitFor(`document.querySelector('[data-site-runtime-demo]').textContent === 'Reused'`),
		waitFor(`!!document.querySelector('link[data-cui-style="ui-number-input"]')?.sheet && !!document.querySelector('link[data-cui-style="home-stepper"]')?.sheet`),
		chromedptest.EvalInto(heights, &stepper),
		chromedptest.EvalInto(requests, &second),
	); err != nil {
		t.Fatal(err)
	}
	if cold != 0 || first != 1 || second != 1 {
		t.Errorf("controls module requests: initial %d, slider %d, stepper %d; want 0, 1, 1", cold, first, second)
	}
	if before != after {
		t.Errorf("opening the slider moved its trigger from %dpx to %dpx", before, after)
	}
	for name, sizes := range map[string][2]int{"slider": slider, "stepper": stepper} {
		if sizes[0] == 0 || sizes[0] != sizes[1] {
			t.Errorf("%s panel opened at %dpx, settled at %dpx", name, sizes[0], sizes[1])
		}
	}
}
