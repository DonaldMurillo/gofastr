package main

import (
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/chromedp"
)

func TestFullscreenHistory(t *testing.T) {
	if testing.Short() {
		t.Skip("browser test")
	}
	base := siteE2EServer(t)
	if err := chromedp.Do(siteBrowserCtx(t), chromedp.Navigate(base+"/components/sidebar"), pageReady(),
		waitModule(`!!window.__gofastr?.loadedModules?.['headless-fullscreen']`),
		chromedp.Click(chromedp.CSS("[data-hui-fullscreen-trigger]")),
		waitFor(`!!document.querySelector('dialog:modal')`),
		chromedp.Click(chromedp.CSS(`dialog:modal a[href="/components/tabs"]`)),
		waitFor(`location.pathname==='/components/tabs' && !document.documentElement.style.overflow`),
		chromedp.NavigateBack(),
		waitFor(`!!document.querySelector('[data-hui-fullscreen-trigger][aria-expanded="false"]') && !document.querySelector('dialog[open]')`),
		chromedp.Click(chromedp.CSS("[data-hui-fullscreen-trigger]")),
		waitFor(`!!document.querySelector('dialog:modal')`),
		chromedp.Evaluate[chromedp.Void](`document.querySelector('dialog:modal [data-hui-fullscreen-content]').replaceChildren('Updated')`),
		chromedp.Click(chromedp.CSS("dialog:modal [data-hui-fullscreen-close]")),
		waitFor(`!document.documentElement.style.overflow && document.querySelector('[data-hui-fullscreen-slot]').textContent === 'Updated'`),
		chromedp.NavigateForward(),
		waitFor(`location.pathname==='/components/tabs' && !document.documentElement.style.overflow`),
	); err != nil {
		t.Fatal(err)
	}
}

func TestBackToTopHistory(t *testing.T) {
	if testing.Short() {
		t.Skip("browser test")
	}
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)
	if err := chromedp.Do(ctx, chromedp.Navigate(base+"/components/backtotop"), pageReady(),
		waitModule(`!!window.__gofastr?.loadedModules?.['headless-navigation']`),
		chromedp.Click(chromedp.CSS(`a[href="/components/backtotop?guide-pos=bc"]`)),
		waitFor(`location.search==='?guide-pos=bc'`), chromedp.NavigateBack(), waitFor(`location.search==='' && !!document.querySelector('#guide-btt-secondary.fui-back-to-top--br')`)); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](`window.scrollTo(0,700)`),
			waitFor(`getComputedStyle(document.querySelector('#guide-btt-secondary')).opacity === '1'`),
			chromedp.Click(chromedp.ID("guide-btt-secondary")),
			waitFor(`scrollY===0 && !document.querySelector('[data-hui-back-to-top-visible]')`)); err != nil {
			t.Fatal(err)
		}
	}
}

func TestFullscreenTouchScroll(t *testing.T) {
	if testing.Short() {
		t.Skip("browser test")
	}
	base := siteE2EServer(t)
	for _, slug := range []string{"workbench", "panehost"} {
		t.Run(slug, func(t *testing.T) {
			ctx := siteBrowserCtx(t)
			if err := chromedp.Do(ctx,
				chromedptest.Send(emulation.SetDeviceMetricsOverride, emulation.SetDeviceMetricsOverrideParams{Width: 360, Height: 500, DeviceScaleFactor: 1, Mobile: true}),
				chromedptest.Send(emulation.SetTouchEmulationEnabled, emulation.SetTouchEmulationEnabledParams{Enabled: true}),
				chromedp.Navigate(base+"/components/"+slug), pageReady(),
				waitModule(`!!window.__gofastr?.loadedModules?.['headless-fullscreen']`),
				chromedp.Click(chromedp.CSS("[data-hui-fullscreen-trigger]")),
				waitFor(`document.querySelector('dialog:modal')?.getAnimations().length === 0`),
			); err != nil {
				t.Fatal(err)
			}
			if slug == "workbench" {
				// Rounding can leave the box a pixel shorter than the Workbench. A
				// box that scrolled would take the whole swipe for that pixel.
				if err := chromedp.Do(ctx,
					chromedp.Evaluate[chromedp.Void](`(() => {
						const box = document.querySelector('dialog:modal .fui-box--bounded');
						box.style.cssText = 'flex:none;height:' + (box.offsetHeight - 3) + 'px';
					})()`),
					chromedptest.Send(input.SynthesizeScrollGesture, input.SynthesizeScrollGestureParams{X: 170, Y: 420, YDistance: -220, GestureSourceType: input.GestureSourceTypeTouch}),
					waitFor(`document.querySelector('dialog:modal [data-hui-fullscreen-body]').scrollTop > 0`),
				); err != nil {
					t.Fatal(err)
				}
			} else if err := chromedp.Do(ctx,
				chromedp.Click(chromedp.CSS(`dialog:modal [data-hui-pane-open-control="secondary"]`)),
				waitFor(`!!document.querySelector('dialog:modal [data-hui-pane-mode="overlay"]')`),
				waitFor(`(() => {
					const exit = document.querySelector('dialog:modal [data-hui-fullscreen-close]');
					const r = exit.getBoundingClientRect();
					return exit.contains(document.elementFromPoint(r.x + r.width/2, r.y + r.height/2));
				})()`),
			); err != nil {
				t.Fatal(err)
			}
			if err := chromedp.Do(ctx,
				chromedp.Click(chromedp.CSS("dialog:modal [data-hui-fullscreen-close]")),
				waitFor(`!document.documentElement.style.overflow && !document.querySelector('dialog[open]')`),
			); err != nil {
				t.Fatal(err)
			}
		})
	}
}
