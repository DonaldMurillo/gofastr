package main

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/framework/gallery"
	"github.com/DonaldMurillo/gofastr/framework/testkit/axetest"
	"github.com/DonaldMurillo/gofastr/framework/ui/icons"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

func TestDrawerTriggerDemoOpens(t *testing.T) {
	chromedptest.Parallel(t)
	ctx, _ := e2eVisitSize(t, 700, 900, "/components/sidebardrawertrigger",
		clickCSS(`main [data-cui-open="ui-sidebar-drawer"]`),
		waitFor(`!!document.querySelector('[data-cui-widget="ui-sidebar-drawer"]:not([hidden])')`))
	name := evalStr(t, ctx, `(() => {
		const d = document.querySelector('[data-cui-widget="ui-sidebar-drawer"]');
		if (!d) return '';
		const a = (d.getAttribute('aria-label') || '').trim();
		if (a) return a;
		return (d.getAttribute('aria-labelledby') || '').trim().split(/\s+/).filter(Boolean).map(id => document.getElementById(id)?.textContent?.trim() || '').filter(Boolean).join(' ');
	})()`)
	if strings.TrimSpace(name) == "" {
		t.Fatal("opened sidebar drawer dialog has no accessible name")
	}
}

func TestGalleryFormPostsSucceed(t *testing.T) {
	chromedptest.Parallel(t)
	base := siteE2EServer(t)
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for _, tc := range []struct{ slug, submit, check string }{
		{"form", `(()=>{const f=document.getElementById('guide-form-errors');f.querySelector('input[name="guide-slug"]').value='atlas';f.querySelector('input[name="guide-seat-limit"]').value='12';f.querySelector('button[type="submit"]').click()})()`, `new URLSearchParams(location.search).get('guide-slug') === 'atlas'`},
		{"formrepeater", `document.querySelector('#guide-fr-form .fui-form-repeater__add').click()`, `new URLSearchParams(location.search).get('guide-headers_add') === '1' && (document.querySelector('[data-guide-fr-payload]')?.textContent || '').includes('3 rows')`},
		{"repeater", `document.querySelector('#guide-rep-template-form .fui-repeater__add').click()`, `new URLSearchParams(location.search).get('guide-reviewers_add') === '1' && (document.querySelector('[data-guide-rep-payload]')?.textContent || '').includes('3 reviewer rows')`},
		{"conditionalfield", `(()=>{const f=document.getElementById('guide-cf-form');f.querySelector('input[name="guide-target"][value="self"]').click();f.querySelector('button[type="submit"]').click()})()`, `new URLSearchParams(location.search).get('guide-target') === 'self' && (document.querySelector('[data-guide-cf-payload]')?.textContent || '').includes('target=self')`},
	} {
		t.Run(tc.slug, func(t *testing.T) {
			resp, err := client.Post(base+gallery.DemoFormPath+"?demo="+tc.slug, "application/x-www-form-urlencoded", strings.NewReader("ok=1"))
			if err != nil {
				t.Fatalf("POST demo-form: %v", err)
			}
			resp.Body.Close()
			if resp.StatusCode != http.StatusSeeOther {
				t.Fatalf("demo form answered %d, want 303", resp.StatusCode)
			}
			mustDo(t, siteBrowserCtx(t), chromedp.Navigate(base+"/components/"+tc.slug), pageReady(), evalVoid(tc.submit), waitFor(tc.check))
		})
	}
}

func TestImageDemoLoadsRaster(t *testing.T) {
	chromedptest.Parallel(t)
	e2eVisit(t, "/components/image", chromedp.ScrollIntoView(`#guide-image-responsive img`),
		waitFor(`(()=>{const i=document.querySelector('#guide-image-responsive img');return i?.complete && i.naturalWidth>0 && i.naturalHeight>0 && i.naturalWidth===i.naturalHeight})()`))
}

func TestLanguageDemoHasNoDeadLinks(t *testing.T) {
	chromedptest.Parallel(t)
	ctx, _ := e2eVisit(t, "/components/languagemenu")
	if n := evalInt(t, ctx, `document.querySelectorAll('[data-hui-menu-radio="guide-locale"]').length`); n != 3 {
		t.Fatalf("language preview has %d choices, want 3", n)
	}
	if dead := evalInt(t, ctx, `Array.from(document.querySelectorAll('a[hreflang]')).filter(l=>/^\/(es|pt-BR)(\/|$)/.test(l.getAttribute('href'))).length`); dead != 0 {
		t.Fatalf("language preview has %d unserved locale links", dead)
	}
}

func TestFilterChipNoScriptNoopSupportsGETAndPOST(t *testing.T) {
	t.Parallel()
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		t.Run(method, func(t *testing.T) {
			rec := serve(t, method, "/__site/toggle/noop")
			if rec.Code != http.StatusNoContent || rec.Body.Len() != 0 || rec.Header().Get("Location") != "" {
				t.Fatalf("%s noop: %d body=%q loc=%q", method, rec.Code, rec.Body.String(), rec.Header().Get("Location"))
			}
		})
	}
}

func TestTagDemoDismisses(t *testing.T) {
	chromedptest.Parallel(t)
	ctx, base := e2eVisit(t, "/components/tag",
		clickCSS(`a[aria-label="Remove beta tag"]`),
		waitFor(`!document.querySelector('a[aria-label="Remove beta tag"]') && document.querySelectorAll('main').length===1 && document.querySelectorAll('[data-cui-signal="guide-tag-dismiss"]').length===1`))
	mustDo(t, ctx, chromedp.Navigate(base+"/components/tag?dismissed=beta"), pageReady(),
		waitFor(`!document.querySelector('a[aria-label="Remove beta tag"]')`))
}

func TestFilterChipDemoPostsSucceed(t *testing.T) {
	chromedptest.Parallel(t)
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)
	responses := make(chan int, 4)
	chromedp.Listen(ctx, func(ev any) {
		if r, ok := ev.(*network.EventResponseReceived); ok && r.Type == network.ResourceTypeFetch &&
			(strings.Contains(r.Response.URL, "/components/filterchipbar?") || strings.Contains(r.Response.URL, "/__site/toggle/noop")) {
			responses <- int(r.Response.Status)
		}
	})
	mustDo(t, ctx, chromedptest.Send(network.Enable, network.EnableParams{}), chromedp.Navigate(base+"/components/filterchipbar"), pageReady())
	for _, sel := range []string{`.fui-filter-bar a[aria-label]:not(.fui-filter-bar__clear)`, `.fui-filter-bar__clear`} {
		mustDo(t, ctx, evalVoid(`document.querySelector(`+fmt.Sprintf("%q", sel)+`).click()`))
		select {
		case status := <-responses:
			if status < 200 || status >= 300 {
				t.Fatalf("chip control answered %d", status)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("chip control sent no request")
		}
	}
}

func saveVisualShot(t *testing.T, ctx context.Context, name string, viewportOnly bool) {
	dir := os.Getenv("GOFASTR_VISUAL_DIR")
	if dir == "" {
		return
	}
	var png []byte
	if viewportOnly {
		mustDo(t, ctx, chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
			res, err := chromedp.Call(ctx, page.CaptureScreenshot, page.CaptureScreenshotParams{FromSurface: new(false), CaptureBeyondViewport: new(false)})
			png = res.Data
			return err
		}))
	} else {
		mustDo(t, ctx, chromedptest.Into(&png, chromedp.CaptureScreenshot()))
	}
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), png, 0644); err != nil {
		t.Fatal(err)
	}
}

func TestIconCatalogBrowser(t *testing.T) {
	chromedptest.Parallel(t)
	base := siteE2EServer(t)
	browser := axetest.NewBrowser(t)
	for _, width := range []int{1280, 390} {
		for _, scheme := range axetest.Schemes {
			t.Run(fmt.Sprintf("%d/%s", width, scheme), func(t *testing.T) {
				checkIconCatalogViewport(t, browser, base, width, scheme)
			})
		}
	}
}

func checkIconCatalogViewport(t *testing.T, browser context.Context, base string, width int, scheme string) {
	t.Helper()
	ctx, cancel := axetest.NewTab(t, browser)
	defer cancel()
	mustDo(t, ctx, chromedptest.Send(page.BringToFront, cdp.Empty{}), chromedp.EmulateViewport(int64(width), 844),
		chromedp.Navigate(base+"/components/icon"), pageReady(), axetest.Prepare(scheme))
	st := evalInto[struct {
		Tiles, Samples int
		Overflow       bool
	}](t, ctx, `({tiles: document.querySelectorAll('[data-icon-name]').length, samples: document.querySelectorAll('[data-icon-name] svg').length, overflow: document.documentElement.scrollWidth > window.innerWidth})`)
	if st.Tiles != len(icons.Names()) || st.Samples != len(icons.Names()) || st.Overflow {
		t.Fatalf("incomplete/overflowing icon preview: %+v", st)
	}
	vs, err := axetest.Scan(ctx, scheme, axeAllowlistFor("/components/icon"), axeScanOptsFor("/components/icon")...)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range vs {
		t.Errorf("%s: %s (%+v)", v.ID, v.Help, v.Nodes)
	}
	mustDo(t, ctx, evalVoid(`window.scrollTo(0, 1400)`))
	sticky := evalInto[struct {
		Top, Expected, Bottom, Scroll, Height float64
		TwoColumns                            bool
	}](t, ctx, `(() => { const el = document.getElementById('icon-catalog-header'), r = el.getBoundingClientRect(), tiles = document.querySelectorAll('[data-icon-name]'); return {Top:r.top, Expected:parseFloat(getComputedStyle(el).top), Bottom:r.bottom, Scroll:scrollY, Height:r.height, TwoColumns:Math.abs(tiles[0].getBoundingClientRect().top - tiles[1].getBoundingClientRect().top) < 2}; })()`)
	if sticky.Scroll < 500 || sticky.Top < sticky.Expected-2 || sticky.Top > sticky.Expected+2 || sticky.Bottom > 844 || sticky.Height > 80 || !sticky.TwoColumns {
		t.Fatalf("sticky filters invalid: %+v", sticky)
	}
	saveVisualShot(t, ctx, fmt.Sprintf("icons-sticky-%d-%s.png", width, scheme), true)
	mustDo(t, ctx,
		evalVoid(`window.iconNavigationProbe = 'same-document'`),
		setCSS(`#icon-filters input[name="q"]`, "pencil"), clickCSS(`#icon-filters summary`),
		setCSS(`#icon-filters select[name="category"]`, "actions"), clickCSS(`#icon-filters .fui-filter-toolbar__apply`),
		waitFor(`document.querySelectorAll('[data-icon-name]').length === 1 && !!document.querySelector('[data-icon-name="edit"]') && new URLSearchParams(location.search).get('category') === 'actions'`),
		evalVoid(`if (window.iconNavigationProbe !== 'same-document') throw new Error('icon search reloaded the page')`),
		chromedp.Reload(), pageReady(),
		waitFor(`document.querySelectorAll('[data-icon-name]').length === 1 && document.querySelector('#icon-filters input[name="q"]').value === 'pencil' && document.querySelector('#icon-filters select').value === 'actions'`),
		evalVoid(`Object.defineProperty(navigator, 'clipboard', {configurable:true, value:{writeText:async v => {window.iconCopiedValue = v}}})`),
		clickCSS(`[data-icon-name="edit"] button`),
		waitFor(`window.iconCopiedValue === 'edit' && document.querySelector('[data-icon-name="edit"] [data-hui-copy-state="done"]') !== null`),
		chromedp.Navigate(base+"/components/icon?q=folder&category=security"), pageReady(),
		chromedp.WaitVisible(chromedp.CSS(`.fui-empty-state`)), clickCSS(`#icon-filters summary`), pageReady(), clickCSS(`#icon-filters a`),
		waitFor(fmt.Sprintf(`document.querySelectorAll('[data-icon-name]').length === %d && !location.search`, len(icons.Names()))),
	)
}

func TestIconCatalogNativeGETWithoutRuntime(t *testing.T) {
	chromedptest.Parallel(t)
	base := siteE2EServer(t)
	ctx, cancel := axetest.NewTab(t, axetest.NewBrowser(t))
	defer cancel()
	mustDo(t, ctx,
		chromedptest.Send(emulation.SetScriptExecutionDisabled, emulation.SetScriptExecutionDisabledParams{Value: true}),
		chromedp.Navigate(base+"/components/icon"), chromedp.WaitVisible(chromedp.ID(`icon-filters`)),
		clickCSS(`#icon-filters summary`), setCSS(`#icon-filters select[name="category"]`, "files"))
	if _, err := chromedp.RunResponse(ctx, clickCSS(`#icon-filters .fui-filter-toolbar__apply`)); err != nil {
		t.Fatal(err)
	}
	mustDo(t, ctx, chromedp.WaitVisible(chromedp.CSS(`[data-icon-name="folder"]`)))
	if !evalBool(t, ctx, `new URLSearchParams(location.search).get('category') === 'files' && typeof window.__gofastr?.navigate === 'undefined' && [...document.querySelectorAll('[data-icon-name]')].every(el => el.dataset.iconCategory === 'files')`) {
		t.Fatal("native GET fallback did not show files category")
	}
}

func TestIconCatalogStickyHeaderBoundary(t *testing.T) {
	chromedptest.Parallel(t)
	base := siteE2EServer(t)
	browser := axetest.NewBrowser(t)
	for _, width := range []int{1280, 390} {
		for _, scheme := range axetest.Schemes {
			t.Run(fmt.Sprintf("%d/%s", width, scheme), func(t *testing.T) {
				ctx, cancel := axetest.NewTab(t, browser)
				defer cancel()
				mustDo(t, ctx, chromedptest.Send(page.BringToFront, cdp.Empty{}), chromedp.EmulateViewport(int64(width), 844),
					chromedp.Navigate(base+"/components/icon?category=files"), pageReady(), axetest.Prepare(scheme))
				st := evalInto[struct {
					Overlaps, HeaderOnTop     bool
					Top, Bottom, HeaderBottom float64
				}](t, ctx, `(() => {
					const bar = document.getElementById('icon-catalog-header'), header = document.querySelector('.fui-stack--sticky-header > header'), h = header.getBoundingClientRect();
					window.scrollTo(0, bar.parentElement.getBoundingClientRect().bottom + scrollY - h.bottom / 2);
					const r = bar.getBoundingClientRect(), y = (Math.max(0, r.top) + Math.min(h.bottom, r.bottom)) / 2;
					return {Overlaps:r.top < h.bottom && r.bottom > 0, HeaderOnTop:header.contains(document.elementFromPoint(r.left + r.width / 2, y)), Top:r.top, Bottom:r.bottom, HeaderBottom:h.bottom};
				})()`)
				if !st.Overlaps || st.Bottom > st.HeaderBottom || !st.HeaderOnTop {
					t.Fatalf("toolbar escaped above site header: %+v", st)
				}
				saveVisualShot(t, ctx, fmt.Sprintf("icon-boundary-%d-%s.png", width, scheme), false)
			})
		}
	}
}
