package main

import (
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

func TestGuideLayouts(t *testing.T) {
	if testing.Short() {
		t.Skip("browser test")
	}
	base := siteE2EServer(t)
	const contrast = `
		document.querySelector('.fui-selection__body input[type=checkbox]:not([data-hui-table-select-all])').click();
		const bar = document.querySelector('.fui-selection__bar');
		const button = bar.querySelector('button.fui-button--primary');
		const canvas = document.createElement('canvas').getContext('2d', {willReadFrequently: true});
		const luminance = (color) => {
			canvas.fillStyle = color;
			canvas.fillRect(0, 0, 1, 1);
			const [r, g, b] = [...canvas.getImageData(0, 0, 1, 1).data].map(v => (v /= 255) <= 0.04045 ? v / 12.92 : ((v + 0.055) / 1.055) ** 2.4);
			return 0.2126 * r + 0.7152 * g + 0.0722 * b;
		};
		const ratio = (a, b) => {
			const [x, y] = [luminance(a), luminance(b)];
			return (Math.max(x, y) + 0.05) / (Math.min(x, y) + 0.05);
		};
		for (const scheme of ['dark', 'light']) {
			document.documentElement.setAttribute('data-color-scheme', scheme);
			for (const transition of button.getAnimations()) transition.finish();
			const style = getComputedStyle(button);
			if (!button.offsetWidth || ratio(style.backgroundColor, getComputedStyle(bar).backgroundColor) < 3 ||
				ratio(style.backgroundColor, style.color) < 4.5) return false;
		}
		return true;`
	for _, tc := range []struct{ slug, check string }{
		{"selection", contrast},
		{"datatable", contrast},
		{"container", `
			const root = document.querySelector('[data-hui-resizable]');
			root.style.width = '140px';
			root.dir = 'rtl';
			for (const preset of root.querySelectorAll('[data-hui-resizable-preset]')) {
				preset.scrollIntoView({block: 'center'});
				const r = preset.getBoundingClientRect();
				if (!preset.contains(document.elementFromPoint(r.x + r.width/2, r.y + r.height/2))) return false;
				preset.click();
				const active = root.querySelectorAll('[data-hui-resizable-preset][aria-pressed=true]');
				if (active.length !== 1 || active[0] !== preset) return false;
			}
			return true;`},
		{"formframe", `
			const root = document.querySelector('#guide-formframe-resizable');
			root.closest('[data-hui-fullscreen]')?.querySelector('[data-hui-fullscreen-trigger]').click();
			const columns = () => getComputedStyle(root.querySelector('.fui-form-frame__columns')).gridTemplateColumns.split(' ').length;
			root.querySelector('[data-hui-resizable-preset="820"]').click();
			if (columns() !== 2) return false;
			root.querySelector('[data-hui-resizable-preset="640"]').click();
			return columns() === 1;`},
		{"grid", `
			const example = document.querySelector('#auto-fill');
			const grid = example.querySelector('.fui-grid');
			if (!example.innerText.includes('14rem minimum')) return false;
			for (const [width, count] of [[688,3], [687,2], [456,2], [455,1]]) {
				grid.style.width = width + 'px';
				if (getComputedStyle(grid).gridTemplateColumns.split(' ').length !== count) return false;
			}
			return true;`},
		{"tabnav", `
			const nav = document.querySelector('.fui-tab-nav-row .fui-tab-nav');
			return nav.scrollHeight === nav.clientHeight;`},
	} {
		t.Run(tc.slug, func(t *testing.T) {
			var ok bool
			if err := chromedp.Do(siteBrowserCtx(t), chromedp.EmulateViewport(1280, 900),
				chromedp.Navigate(base+"/components/"+tc.slug), pageReady(),
				chromedptest.EvalInto("(()=>{"+tc.check+"})()", &ok)); err != nil {
				t.Fatal(err)
			}
			if !ok {
				t.Errorf("%s guide layout check failed", tc.slug)
			}
		})
	}
}
