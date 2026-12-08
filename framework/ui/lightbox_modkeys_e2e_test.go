package ui_test

import (
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
)

// Alt, Ctrl, Meta or Shift with an arrow is the browser's (history
// back and forward, word and line jumps, selection): an open lightbox
// neither steps on it nor cancels it. A bare arrow still steps.
func TestE2E_LightboxSkipsModifiedArrows(t *testing.T) {
	ctx := moduleTestCtx(t, `<div data-cui-widget="lb">
  <div data-cui-comp="ui-lightbox" data-fui-lightbox="lb" data-fui-lightbox-nav="true">
    <button data-fui-lightbox-prev>prev</button><button data-fui-lightbox-next>next</button>
  </div>
</div>
<a data-fui-lightbox-group="g" data-cui-deeplink="src=1.jpg&group=g">1</a>
<a data-fui-lightbox-group="g" data-cui-deeplink="src=2.jpg&group=g">2</a>`)
	if !pollJS(ctx, `!!(window.__gofastr && window.__gofastr.lightbox && window.__gofastr.lightbox.rescan)`) {
		t.Fatal("the lightbox marker never loaded the lightbox module")
	}
	if !pollJS(ctx, moduleLoaded("widgets")) {
		t.Fatal("the widgets module never loaded")
	}
	var prevented string
	var calls string
	if err := chromedp.Do(ctx,
		chromedptest.EvalInto(`(function(){
			var G = window.__gofastr;
			G._signals = G._signals || {};
			G._signals.group = {value: 'g'}; G._signals.src = {value: '1.jpg'};
			window.__lbCalls = [];
			G.openWidget = function(name, o){ window.__lbCalls.push(name + ':' + ((o && o.params) || {}).src); };
			G._modalStack.length = 0; G._modalStack.push('lb');
			var out = [];
			['altKey', 'ctrlKey', 'metaKey', 'shiftKey'].forEach(function (mod) {
				['ArrowLeft', 'ArrowRight'].forEach(function (key) {
					var init = {key: key, bubbles: true, cancelable: true};
					init[mod] = true;
					var e = new KeyboardEvent('keydown', init);
					document.body.dispatchEvent(e);
					if (e.defaultPrevented) out.push(mod + '+' + key);
				});
			});
			return out.join(',');
		})()`, &prevented),
		chromedp.Sleep(100*time.Millisecond),
		chromedptest.EvalInto(`window.__lbCalls.join(',')`, &calls),
	); err != nil {
		t.Fatal(err)
	}
	if calls != "" || prevented != "" {
		t.Fatalf("a modified arrow drove the lightbox: calls %q, prevented %q", calls, prevented)
	}
	if err := chromedp.Do(ctx,
		chromedp.Evaluate[chromedp.Void](`document.body.dispatchEvent(new KeyboardEvent('keydown', {key:'ArrowRight', bubbles:true, cancelable:true}))`),
		chromedp.Sleep(100*time.Millisecond),
		chromedptest.EvalInto(`window.__lbCalls.join(',')`, &calls),
	); err != nil {
		t.Fatal(err)
	}
	if calls != "lb:2.jpg" {
		t.Fatalf("a bare ArrowRight: calls %q, want lb:2.jpg", calls)
	}
}

func TestE2E_LightboxStepResetsZoom(t *testing.T) {
	def := ui.Lightbox(ui.LightboxConfig{Name: "lb", NavArrows: true}).Build()
	body := render.Join(render.HTML(`<div data-cui-widget="lb">`), def.Slots[0].Component.Render(), render.HTML(`</div>
<a data-fui-lightbox-group="g" data-cui-deeplink="src=1.jpg&group=g">1</a>
<a data-fui-lightbox-group="g" data-cui-deeplink="src=2.jpg&group=g">2</a>`))
	srv := themeTestPageWithHead(t, "<style>"+ui.ComponentCSS(body, style.DefaultTheme())+"</style>", string(body))
	ctx := moduleTestCtxURL(t, srv.URL)
	if !pollJS(ctx, moduleLoaded("lightbox")+" && "+moduleLoaded("widgets")) {
		t.Fatal("the lightbox and widgets modules did not load")
	}
	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](`(() => {
		const g = window.__gofastr;
		g._signals = g._signals || {};
		g._signals.group = {value: 'g'};
		g._signals.src = {value: '1.jpg'};
		g._modalStack.length = 0;
		g._modalStack.push('lb');
		g.openWidget = (_, opts) => { window.steppedTo = opts.params.src; };

		const viewport = document.querySelector('[data-fui-lightbox-viewport]');
		const img = viewport.firstElementChild;
		img.src = 'data:image/gif;base64,R0lGODlhAQABAAAAACw=';
		img.width = img.height = 200;
		viewport.focus();
		if (document.activeElement !== viewport) throw new Error('the viewport did not take focus');
		const enter = (repeat = false) => viewport.dispatchEvent(new KeyboardEvent('keydown', {
			key: 'Enter', repeat, bubbles: true, cancelable: true,
		}));
		enter();
		if (!img.hasAttribute('data-fui-zoomed')) throw new Error('Enter did not zoom');
		enter(true);
		if (!img.hasAttribute('data-fui-zoomed')) throw new Error('repeated Enter reset zoom');
		enter();
		if (img.hasAttribute('data-fui-zoomed')) throw new Error('second Enter did not reset zoom');

		const bounds = viewport.getBoundingClientRect();
		const touch = (id, x) => new Touch({identifier: id, target: img, clientX: bounds.left + x, clientY: bounds.top + 65});
		const send = (type, touches, changedTouches = touches) => img.dispatchEvent(new TouchEvent(type, {
			touches, changedTouches, bubbles: true, cancelable: true,
		}));
		const doubleTap = () => {
			const point = touch(1, 35);
			for (let count = 0; count < 2; count++) {
				send('touchstart', [point]);
				send('touchend', [], [point]);
			}
		};
		doubleTap();
		if (!img.hasAttribute('data-fui-zoomed')) throw new Error('double tap did not zoom');
		doubleTap();
		if (img.hasAttribute('data-fui-zoomed')) throw new Error('second double tap did not reset zoom');
		send('touchstart', [touch(1, 30)]);
		send('touchstart', [touch(1, 30), touch(2, 70)]);
		send('touchmove', [touch(1, 10), touch(2, 90)]);
		send('touchend', []);
		viewport.focus();
	})()`)); err != nil {
		t.Fatal(err)
	}

	if !pollJS(ctx, `(() => {
		const viewport = document.querySelector('[data-fui-lightbox-viewport]');
		return viewport.firstElementChild.hasAttribute('data-fui-zoomed')
			&& viewport.scrollWidth > viewport.clientWidth && viewport.scrollHeight > viewport.clientHeight
			&& Math.abs(viewport.scrollLeft - 50) <= 1 && Math.abs(viewport.scrollTop - 65) <= 1;
	})()`) {
		t.Fatal("pinching did not enlarge the image around the fingers inside the scroll viewport")
	}
	if err := chromedp.Do(ctx, chromedp.KeyEvent(kb.ArrowRight)); err != nil {
		t.Fatal(err)
	}
	if !pollJS(ctx, `window.steppedTo === undefined && document.querySelector('[data-fui-lightbox-viewport]').scrollLeft > 50`) {
		t.Fatal("right arrow did not pan the focused zoomed viewport")
	}
	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](`document.querySelector('[data-fui-lightbox-next]').click()`)); err != nil {
		t.Fatal(err)
	}
	if !pollJS(ctx, `(() => {
		const viewport = document.querySelector('[data-fui-lightbox-viewport]');
		return window.steppedTo === '2.jpg' && !viewport.firstElementChild.hasAttribute('data-fui-zoomed')
			&& viewport.scrollLeft === 0 && viewport.scrollTop === 0
			&& viewport.scrollWidth === viewport.clientWidth && viewport.scrollHeight === viewport.clientHeight;
	})()`) {
		t.Fatal("Next did not switch images and reset the zoom and scroll offsets")
	}
}
