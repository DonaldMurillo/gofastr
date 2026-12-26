package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/framework/testkit/axetest"
	"github.com/DonaldMurillo/gofastr/framework/ui/icons"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
)

// The catalog must show every drawing, with readable controls in both schemes
// and without horizontal scrolling on phones. Exercise the actual site page.
func TestIconCatalogBrowser(t *testing.T) {
	t.Parallel()
	base := siteE2EServer(t)
	browser := axetest.NewBrowser(t)
	for _, width := range []int{1280, 390} {
		for _, scheme := range axetest.Schemes {
			t.Run(fmt.Sprintf("%d/%s", width, scheme), func(t *testing.T) {
				ctx, cancel := axetest.NewTab(t, browser)
				defer cancel()
				var state struct {
					Tiles    int  `json:"tiles"`
					Samples  int  `json:"samples"`
					Overflow bool `json:"overflow"`
				}
				if err := chromedp.Do(ctx,
					chromedptest.Send(page.BringToFront, cdp.Empty{}),
					chromedp.EmulateViewport(int64(width), 844),
					chromedp.Navigate(base+"/components/icon"),
					pageReady(),
					axetest.Prepare(scheme),
					chromedptest.EvalInto(`({
                        tiles: document.querySelectorAll('[data-icon-name]').length,
                        samples: document.querySelectorAll('[data-icon-name] svg').length,
                        overflow: document.documentElement.scrollWidth > window.innerWidth
                    })`, &state),
				); err != nil {
					t.Fatal(err)
				}
				if state.Tiles != len(icons.Names()) || state.Samples != len(icons.Names()) || state.Overflow {
					t.Fatalf("incomplete or overflowing icon preview: %+v", state)
				}
				violations, err := axetest.Scan(ctx, scheme, axeAllowlistFor("/components/icon"), axeScanOptsFor("/components/icon")...)
				if err != nil {
					t.Fatal(err)
				}
				for _, v := range violations {
					t.Errorf("%s: %s (%+v)", v.ID, v.Help, v.Nodes)
				}
				var sticky struct {
					Top, Expected, Bottom, Scroll, Height float64
					TwoColumns                            bool
				}
				if err := chromedp.Do(ctx,
					chromedp.Evaluate[chromedp.Void](`window.scrollTo(0, 1400)`),
					chromedptest.EvalInto(`(() => {
						const el = document.getElementById('icon-catalog-header');
						const r = el.getBoundingClientRect();
						const tiles = document.querySelectorAll('[data-icon-name]');
						return {Top:r.top, Expected:parseFloat(getComputedStyle(el).top), Bottom:r.bottom, Scroll:scrollY, Height:r.height,
							TwoColumns:Math.abs(tiles[0].getBoundingClientRect().top - tiles[1].getBoundingClientRect().top) < 2};
					})()`, &sticky),
				); err != nil {
					t.Fatal(err)
				}
				if sticky.Scroll < 500 || sticky.Top < sticky.Expected-2 || sticky.Top > sticky.Expected+2 || sticky.Bottom > 844 {
					t.Fatalf("filters did not stay visible below the site header: %+v", sticky)
				}
				if sticky.Height > 80 || !sticky.TwoColumns {
					t.Fatalf("catalog wastes browsing space: %+v", sticky)
				}
				if dir := os.Getenv("GOFASTR_VISUAL_DIR"); dir != "" {
					var png []byte
					if err := chromedp.Do(ctx, chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
						res, err := chromedp.Call(ctx, page.CaptureScreenshot, page.CaptureScreenshotParams{FromSurface: new(false), CaptureBeyondViewport: new(false)})
						png = res.Data
						return err
					})); err != nil {
						t.Fatal(err)
					}
					if err := os.MkdirAll(dir, 0755); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("icons-sticky-%d-%s.png", width, scheme)), png, 0644); err != nil {
						t.Fatal(err)
					}
				}
				if err := chromedp.Do(ctx,
					chromedp.Evaluate[chromedp.Void](`window.iconNavigationProbe = 'same-document'`),
					chromedp.SetValue(chromedp.CSS(`#icon-filters input[name="q"]`), "pencil"),
					chromedp.Click(chromedp.CSS(`#icon-filters summary`)),
					chromedp.SetValue(chromedp.CSS(`#icon-filters select[name="category"]`), "actions"),
					chromedp.Click(chromedp.CSS(`#icon-filters .fui-filter-toolbar__apply`)),
				); err != nil {
					t.Fatalf("submit search and category: %v", err)
				}
				if err := chromedp.Do(ctx,
					chromedp.Poll[chromedp.Void](`document.querySelectorAll('[data-icon-name]').length === 1 && !!document.querySelector('[data-icon-name="edit"]') && new URLSearchParams(location.search).get('category') === 'actions'`, iconWait),
					chromedp.Evaluate[chromedp.Void](`(() => { if (window.iconNavigationProbe !== 'same-document') throw new Error('icon search reloaded the page'); })()`),
				); err != nil {
					t.Fatalf("search/category result: %v (%s)", err, iconCatalogState(ctx))
				}
				if err := chromedp.Do(ctx,
					chromedp.Reload(), pageReady(),
					chromedp.Poll[chromedp.Void](`document.querySelectorAll('[data-icon-name]').length === 1 && document.querySelector('#icon-filters input[name="q"]').value === 'pencil' && document.querySelector('#icon-filters select').value === 'actions'`, iconWait),
				); err != nil {
					t.Fatalf("search/category after refresh: %v (%s)", err, iconCatalogState(ctx))
				}
				if err := chromedp.Do(ctx,
					// Capture the clipboard argument so the test does not depend on
					// browser permission prompts or the host's shared clipboard.
					chromedp.Evaluate[chromedp.Void](`Object.defineProperty(navigator, 'clipboard', {configurable:true, value:{writeText:async value => {window.iconCopiedValue = value}}})`),
					chromedp.Click(chromedp.CSS(`[data-icon-name="edit"] button`)),
					chromedp.Poll[chromedp.Void](`window.iconCopiedValue === 'edit' && document.querySelector('[data-icon-name="edit"] [data-hui-copy-state="done"]') !== null`, iconWait),
				); err != nil {
					t.Fatalf("copy icon name: %v (%s)", err, iconCatalogState(ctx))
				}
				if err := chromedp.Do(ctx,
					chromedp.Navigate(base+"/components/icon?q=folder&category=security"), pageReady(),
					chromedp.WaitVisible(chromedp.CSS(`.fui-empty-state`)),
					chromedp.Click(chromedp.CSS(`#icon-filters summary`)),
					pageReady(), // wait for the disclosure's viewport shift before clicking its small reset link
					chromedp.Click(chromedp.CSS(`#icon-filters a`)),
					chromedp.Poll[chromedp.Void](fmt.Sprintf(`document.querySelectorAll('[data-icon-name]').length === %d && !location.search`, len(icons.Names()))),
				); err != nil {
					t.Fatalf("empty results or clear: %v", err)
				}
			})
		}
	}
}

// iconWait bounds each catalog wait below the tab's 30s budget. chromedp
// closes the tab when that budget runs out, so a wait that used all of it
// would leave nothing to read the page with.
var iconWait = chromedp.WithPollingTimeout(10 * time.Second)

// iconCatalogState reports what the catalog page shows when a wait fails, so
// a CI timeout names the state it stopped in.
func iconCatalogState(ctx context.Context) string {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	var state string
	if err := chromedp.Do(ctx, chromedptest.EvalInto(`JSON.stringify({
		url: location.href,
		ready: document.readyState,
		tiles: document.querySelectorAll('[data-icon-name]').length,
		edit: !!document.querySelector('[data-icon-name="edit"]'),
		q: document.querySelector('#icon-filters input[name="q"]')?.value,
		category: document.querySelector('#icon-filters select')?.value,
		copied: window.iconCopiedValue ?? null,
		copyState: document.querySelector('[data-icon-name="edit"] [data-hui-copy-state]')?.getAttribute('data-hui-copy-state') ?? null,
		probe: window.iconNavigationProbe ?? null,
	})`, &state)); err != nil {
		return "page state unavailable: " + err.Error()
	}
	return state
}

// Progressive enhancement retains the native GET fallback when the runtime
// cannot load. The same query still renders the matching catalog server-side.
func TestIconCatalogNativeGETWithoutRuntime(t *testing.T) {
	t.Parallel()
	base := siteE2EServer(t)
	browser := axetest.NewBrowser(t)
	ctx, cancel := axetest.NewTab(t, browser)
	defer cancel()
	if err := chromedp.Do(ctx,
		chromedptest.Send(emulation.SetScriptExecutionDisabled, emulation.SetScriptExecutionDisabledParams{Value: true}),
		chromedp.Navigate(base+"/components/icon"),
		chromedp.WaitVisible(chromedp.ID(`icon-filters`)),
		chromedp.Click(chromedp.CSS(`#icon-filters summary`)),
		chromedp.SetValue(chromedp.CSS(`#icon-filters select[name="category"]`), "files"),
	); err != nil {
		t.Fatal(err)
	}
	if _, err := chromedp.RunResponse(ctx, chromedp.Click(chromedp.CSS(`#icon-filters .fui-filter-toolbar__apply`))); err != nil {
		t.Fatal(err)
	}
	var nativeFiles bool
	if err := chromedp.Do(ctx,
		chromedp.WaitVisible(chromedp.CSS(`[data-icon-name="folder"]`)),
		chromedptest.EvalInto(`new URLSearchParams(location.search).get('category') === 'files' && typeof window.__gofastr?.navigate === 'undefined' && [...document.querySelectorAll('[data-icon-name]')].every(el => el.dataset.iconCategory === 'files')`, &nativeFiles),
	); err != nil {
		t.Fatal(err)
	}
	if !nativeFiles {
		t.Fatal("native GET fallback did not show the files category")
	}
}

// At the end of its containing block a sticky toolbar moves above its normal
// offset. The page banner must paint over it rather than behind it.
func TestIconCatalogStickyHeaderBoundary(t *testing.T) {
	t.Parallel()
	base := siteE2EServer(t)
	browser := axetest.NewBrowser(t)
	for _, width := range []int{1280, 390} {
		for _, scheme := range axetest.Schemes {
			t.Run(fmt.Sprintf("%d/%s", width, scheme), func(t *testing.T) {
				ctx, cancel := axetest.NewTab(t, browser)
				defer cancel()
				var state struct {
					Overlaps, HeaderOnTop     bool
					Top, Bottom, HeaderBottom float64
				}
				if err := chromedp.Do(ctx,
					chromedptest.Send(page.BringToFront, cdp.Empty{}), chromedp.EmulateViewport(int64(width), 844),
					chromedp.Navigate(base+"/components/icon?category=files"), pageReady(), axetest.Prepare(scheme),
					chromedptest.EvalInto(`(() => {
						const bar = document.getElementById('icon-catalog-header');
						const header = document.querySelector('.fui-stack--sticky-header > header');
						const h = header.getBoundingClientRect();
						window.scrollTo(0, bar.parentElement.getBoundingClientRect().bottom + scrollY - h.bottom / 2);
						const r = bar.getBoundingClientRect();
						const y = (Math.max(0, r.top) + Math.min(h.bottom, r.bottom)) / 2;
						return {Overlaps:r.top < h.bottom && r.bottom > 0,
							HeaderOnTop:header.contains(document.elementFromPoint(r.left + r.width / 2, y)),
							Top:r.top, Bottom:r.bottom, HeaderBottom:h.bottom};
					})()`, &state),
				); err != nil {
					t.Fatal(err)
				}
				if !state.Overlaps || state.Bottom > state.HeaderBottom || !state.HeaderOnTop {
					t.Fatalf("toolbar escaped above the site header at its container boundary: %+v", state)
				}
				if dir := os.Getenv("GOFASTR_VISUAL_DIR"); dir != "" {
					var png []byte
					if err := chromedp.Do(ctx, chromedptest.Into(&png, chromedp.CaptureScreenshot())); err != nil {
						t.Fatal(err)
					}
					if err := os.MkdirAll(dir, 0755); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("icon-boundary-%d-%s.png", width, scheme)), png, 0644); err != nil {
						t.Fatal(err)
					}
				}
			})
		}
	}
}
