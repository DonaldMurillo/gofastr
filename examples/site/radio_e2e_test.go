package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/examples/site/siteradio"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

func TestSiteRadioCtoBAndPersistenceAcrossSPA(t *testing.T) {
	chromedptest.Parallel(t)
	if testing.Short() {
		t.Skip("chromium e2e: -short")
	}
	baseURL := siteE2EServer(t)
	ctx := chromedptest.Context(t, chromedptest.WindowSize(1280, 800), chromedptest.Timeout(60*time.Second), chromedptest.Reusable())

	var state struct {
		PressedBefore bool   `json:"pressedBefore"`
		CSSBefore     bool   `json:"cssBefore"`
		ModeAfterOpen string `json:"modeAfterOpen"`
		CSSAfterOpen  bool   `json:"cssAfterOpen"`
		PlayHasSVG    bool   `json:"playHasSVG"`
		QueueAfter    string `json:"queueAfter"`
		TitleAfterNav string `json:"titleAfterNav"`
		ModeAfterNav  string `json:"modeAfterNav"`
		PathAfterNav  string `json:"pathAfterNav"`
		ModeRestored  string `json:"modeRestored"`
		HiddenClosed  bool   `json:"hiddenClosed"`
	}

	must := func(step string, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", step, err)
		}
	}

	must("navigate", chromedp.Do(ctx,
		chromedp.EmulateViewport(1280, 800),
		chromedp.Navigate(baseURL+"/"),
		chromedp.WaitVisible(chromedp.CSS("[data-site-radio]")),
	))
	must("load behavior", chromedptest.Poll(ctx, `window.__gofastr && window.__gofastr.loadedModules && window.__gofastr.loadedModules["site-radio"] === true`, 10*time.Second))
	must("read initial state", chromedp.Do(ctx, chromedptest.EvalInto(`(() => ({
		pressedBefore: document.querySelector('[data-site-radio]')?.getAttribute('aria-pressed') === 'true',
		cssBefore: !!document.querySelector('link[data-cui-style="docsite-radio"]')
	}))()`, &state)))

	// Open radio -> Option C mini-bar + lazy CSS.
	must("open radio", chromedp.Do(ctx, chromedp.Click(chromedp.CSS("[data-site-radio]"))))
	must("wait bar", chromedptest.Poll(ctx, `(() => {
		const p = document.querySelector('[data-site-radio-player]');
		return !!(p && !p.hidden && p.getAttribute('data-mode') === 'bar');
	})()`, 10*time.Second))
	must("read open state", chromedp.Do(ctx, chromedptest.EvalInto(`(() => ({
		modeAfterOpen: document.querySelector('[data-site-radio-player]')?.getAttribute('data-mode') || '',
		cssAfterOpen: !!document.querySelector('link[data-cui-style="docsite-radio"]'),
		playHasSVG: !!document.querySelector('[data-radio-action="toggle"] svg')
	}))()`, &state)))

	// Open queue drawer and switch to track 2.
	must("open queue", chromedp.Do(ctx, chromedp.Click(chromedp.CSS(`[data-radio-action="queue"]`))))
	must("wait queue", chromedptest.Poll(ctx, `document.querySelector('[data-site-radio-player]')?.getAttribute('data-queue') === 'open'`, 5*time.Second))
	must("pick track 2", chromedp.Do(ctx,
		chromedp.Click(chromedp.CSS(`[data-radio-track="hydrate-in-place"]`)),
		chromedptest.EvalInto(`(() => ({
			queueAfter: document.querySelector('[data-site-radio-player]')?.getAttribute('data-queue') || ''
		}))()`, &state),
	))

	// Minimize Option C mini-bar into Option B corner pill.
	must("minimize to pill", chromedp.Do(ctx, chromedp.Click(chromedp.CSS(`[data-radio-action="minimize"]`))))
	must("wait pill", chromedptest.Poll(ctx, `document.querySelector('[data-site-radio-player]')?.getAttribute('data-mode') === 'pill'`, 5*time.Second))

	// Navigate via SPA link to /philosophy; radio stays mounted on track 2 in pill mode.
	must("spa nav", chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](`document.querySelector('[data-cui-scope="docsite-footer"] a[href="/philosophy"]').click()`)))
	must("wait /philosophy", chromedptest.Poll(ctx, `location.pathname === '/philosophy'`, 10*time.Second))
	must("read after nav", chromedp.Do(ctx, chromedptest.EvalInto(`(() => {
		const p = document.querySelector('[data-site-radio-player]');
		return {
			pathAfterNav: location.pathname,
			modeAfterNav: p?.getAttribute('data-mode') || '',
			titleAfterNav: p?.querySelector('.pill .title')?.textContent || ''
		};
	})()`, &state)))

	// Expand pill back to mini-bar, then close back to idle.
	must("expand pill", chromedp.Do(ctx, chromedp.Click(chromedp.CSS(`[data-radio-action="expand"]`))))
	must("wait bar restored", chromedptest.Poll(ctx, `document.querySelector('[data-site-radio-player]')?.getAttribute('data-mode') === 'bar'`, 5*time.Second))
	must("read restored", chromedp.Do(ctx, chromedptest.EvalInto(`(() => ({
		modeRestored: document.querySelector('[data-site-radio-player]')?.getAttribute('data-mode') || ''
	}))()`, &state)))

	must("close radio", chromedp.Do(ctx, chromedp.Click(chromedp.CSS(`[data-radio-action="close"]`))))
	must("wait hidden", chromedptest.Poll(ctx, `document.querySelector('[data-site-radio-player]')?.hidden === true`, 5*time.Second))
	must("read closed", chromedp.Do(ctx, chromedptest.EvalInto(`(() => ({
		hiddenClosed: !!document.querySelector('[data-site-radio-player]')?.hidden
	}))()`, &state)))

	if state.PressedBefore || state.CSSBefore {
		t.Errorf("initial state should be idle with deferred CSS: %+v", state)
	}
	if state.ModeAfterOpen != "bar" || !state.CSSAfterOpen || !state.PlayHasSVG {
		t.Errorf("open state want bar + lazy CSS + rendered SVG icon: %+v", state)
	}
	if state.QueueAfter != "open" {
		t.Errorf("queue did not open: %+v", state)
	}
	if state.PathAfterNav != "/philosophy" || state.ModeAfterNav != "pill" || state.TitleAfterNav != "Hydrate In Place" {
		t.Errorf("radio did not survive SPA nav with track/mode intact: %+v", state)
	}
	if state.ModeRestored != "bar" || !state.HiddenClosed {
		t.Errorf("expand/close cycle failed: %+v", state)
	}
}

func TestSiteRadioStaticExportIncludesTracksAndBasePath(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := newTestApp(t).ExportStatic(context.Background(), dir, "/gofastr"); err != nil {
		t.Fatalf("ExportStatic: %v", err)
	}
	for _, rel := range []string{
		"__gofastr/runtime/site-radio.js",
		"__gofastr/comp/docsite-radio.css",
		"radio/manifest.json",
		"radio/" + siteradio.Catalog()[0].File,
	} {
		info, err := os.Stat(filepath.Join(dir, filepath.FromSlash(rel)))
		if err != nil || info.Size() == 0 {
			t.Errorf("exported asset %s missing or empty: %v", rel, err)
		}
	}
	indexHTML, err := os.ReadFile(filepath.Join(dir, "index.html"))
	if err != nil {
		t.Fatalf("read exported index.html: %v", err)
	}
	wantManifestURL := "/gofastr/radio/manifest.json"
	if !strings.Contains(string(indexHTML), wantManifestURL) {
		t.Errorf("exported index.html missing base-prefixed manifest URL %q", wantManifestURL)
	}
}
