package ui_test

import (
	"math"
	"testing"

	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

// A copy that swapped "Copy link" for the shorter "Copied" narrowed the
// button, so in a row it only just missed it jumped up a line on a phone
// and back again 1.2 seconds later.
func TestCopyButtonKeepsItsWidthWhenCopied(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	body := string(ui.CopyButton(ui.CopyButtonConfig{ID: "shorter", Target: "ready", Label: "Copy link", Icon: "link", Ghost: true})) +
		string(ui.CopyButton(ui.CopyButtonConfig{ID: "longer", Target: "ready", Label: "Copy"})) +
		string(ui.CopyButton(ui.CopyButtonConfig{ID: "icon", Target: "ready", IconOnly: true, Inline: true}))
	srv := themeTestPageWithHead(t, kitHead(t, true), body)
	ctx := moduleTestCtxURL(t, srv.URL, chromedp.EmulateViewport(400, 300))
	var got map[string]map[string]float64
	var shown map[string]string
	var apart map[string]float64
	if err := chromedp.Do(ctx,
		chromedptest.EvalInto(`(() => {
			const out = {};
			for (const id of ['shorter', 'longer', 'icon']) {
				const b = document.getElementById(id), w = b.closest('[data-hui-copy]');
				const idle = b.getBoundingClientRect().width;
				w.setAttribute('data-hui-copy-state', 'done');
				out[id] = {idle, done: b.getBoundingClientRect().width};
				w.removeAttribute('data-hui-copy-state');
			}
			return out;
		})()`, &got),
		chromedptest.EvalInto(`(() => {
			const b = document.getElementById('longer'), w = b.closest('[data-hui-copy]');
			const seen = () => [...b.querySelectorAll('span')].filter(s => {
				const c = getComputedStyle(s);
				return c.display !== 'none' && c.visibility !== 'hidden' && c.opacity !== '0' && c.clipPath === 'none';
			}).map(s => s.textContent).join(',');
			const out = {idle: seen()};
			for (const s of ['done', 'failed']) { w.setAttribute('data-hui-copy-state', s); out[s] = seen(); }
			return out;
		})()`, &shown),
		// How far each word's middle is from the label's.
		chromedptest.EvalInto(`(() => {
			const out = {};
			for (const id of ['shorter', 'longer']) {
				const b = document.getElementById(id), w = b.closest('[data-hui-copy]');
				const mid = (part) => { const r = b.querySelector('.fui-copy-btn__' + part).getBoundingClientRect(); return [r.x + r.width / 2, r.y + r.height / 2]; };
				for (const [state, part] of [['done', 'copied'], ['failed', 'failed']]) {
					w.setAttribute('data-hui-copy-state', state);
					const [x, y] = mid('label'), [px, py] = mid(part);
					out[id + ' ' + part] = Math.hypot(px - x, py - y);
				}
			}
			return out;
		})()`, &apart),
	); err != nil {
		t.Fatalf("probe: %v", err)
	}
	for id, w := range got {
		if w["idle"] == 0 || math.Abs(w["idle"]-w["done"]) > 0.5 {
			t.Errorf("%s: %.1fpx idle, %.1fpx copied; the button must keep its width", id, w["idle"], w["done"])
		}
	}
	if len(apart) != 4 {
		t.Errorf("measured %v, want two words on two buttons", apart)
	}
	for word, d := range apart {
		if d > 1 {
			t.Errorf("%s: the word sits %.1fpx from the label it replaces, want the same place", word, d)
		}
	}
	if shown["idle"] != "Copy" || shown["done"] != "Copied" || shown["failed"] != "Not copied" {
		t.Errorf("words on screen by state: %v", shown)
	}
}

// A standalone choice's error sat under the box, 14px below the label,
// while its siblings' hints sat under their labels.
func TestChoiceMessageSitsUnderItsLabel(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	body := string(ui.Radio(ui.ToggleConfig{ID: "hinted", Name: "d", Value: "a", Label: "Rolling", Help: "One at a time."})) +
		string(ui.Radio(ui.ToggleConfig{ID: "errored", Name: "d", Value: "b", Label: "Canary", Error: "Needs a probe."})) +
		string(ui.Switch(ui.ToggleConfig{ID: "sw", Name: "s", Label: "Alerts", Help: "Email only."}))
	srv := themeTestPageWithHead(t, kitHead(t, true), `<div style="display:grid;width:340px">`+body+`</div>`)
	ctx := moduleTestCtxURL(t, srv.URL, chromedp.EmulateViewport(400, 400))
	var got map[string]float64
	if err := chromedp.Do(ctx, chromedptest.EvalInto(`(() => {
		const text = (el) => { const r = document.createRange(); r.selectNodeContents(el.firstChild); return r.getBoundingClientRect(); };
		const label = (id) => text(document.getElementById(id).nextElementSibling);
		const hint = text(document.querySelector('.fui-choice__hint'));
		const err = text(document.getElementById('errored-error')), sw = text(document.getElementById('sw-hint'));
		return {
			hintX: hint.x - label('hinted').x, errX: err.x - label('errored').x, swX: sw.x - label('sw').x,
			hintGap: hint.top - label('hinted').bottom, errGap: err.top - label('errored').bottom,
			target: document.getElementById('errored').closest('label').getBoundingClientRect().height,
		};
	})()`, &got)); err != nil {
		t.Fatalf("probe: %v", err)
	}
	for _, k := range []string{"hintX", "errX", "swX"} {
		if math.Abs(got[k]) > 1 {
			t.Errorf("%s: the message starts %.1fpx from its label's text, want 0", k, got[k])
		}
	}
	if got["errGap"]-got["hintGap"] > 6 {
		t.Errorf("the error sits %.1fpx under its label, a hint %.1fpx", got["errGap"], got["hintGap"])
	}
	if got["target"] < 44 {
		t.Errorf("the errored row is %.1fpx tall, under the 44px touch target", got["target"])
	}
}

// The form-errors module puts a group's refusal after its last option.
// The room a standalone errored choice makes above itself would push
// that one option out of line with the rest.
func TestGroupErrorKeepsItsLastOptionInLine(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	body := string(ui.CheckboxGroup(ui.CheckboxGroupConfig{Name: "ev", Legend: "Events", Options: []ui.CheckboxGroupOption{
		{Value: "a", Label: "Alpha"}, {Value: "b", Label: "Beta"},
	}}))
	srv := themeTestPageWithHead(t, kitHead(t, true), body)
	ctx := moduleTestCtxURL(t, srv.URL, chromedp.EmulateViewport(400, 400))
	var pads []string
	if err := chromedp.Do(ctx, chromedptest.EvalInto(`(() => {
		const rows = [...document.querySelectorAll('.fui-choice-group .fui-choice')];
		const p = document.createElement('p');
		p.setAttribute('data-hui-field-error', 'live');
		p.textContent = 'Pick one.';
		rows.at(-1).after(p);
		return rows.map((r) => getComputedStyle(r).paddingTop);
	})()`, &pads)); err != nil {
		t.Fatalf("probe: %v", err)
	}
	if len(pads) != 2 || pads[0] != pads[1] {
		t.Errorf("padding above the options = %v, want two equal values", pads)
	}
}
