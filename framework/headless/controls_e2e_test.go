package headless

// Browser coverage for headless-controls: the kernel loads it on a
// marker, the stepper steps inside the declared bounds, the slider's
// output mirrors the thumb, the range pair cross-clamps and re-formats
// its sentence through the server's words, and the counter animates
// toward the SSR value. Same harness as behavior_e2e_test.go.

import (
	"fmt"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

func controlsLoadedExpr(name string) string {
	return fmt.Sprintf(`!!(window.__gofastr && window.__gofastr.loadedModules && window.__gofastr.loadedModules[%q])`, name)
}

// The stepper steps by the input's own step attribute, clamps at the
// declared bounds, and reports the change as a real input event.
func TestE2E_ControlsStepperStepsAndClamps(t *testing.T) {
	t.Parallel()
	min, max := 1, 3
	body := NumberInput(NumberInputProps{Name: "replicas", Label: "Replicas",
		Value: "2", Min: &min, Max: &max}, nil)
	b := startBehaviorServer(t, string(body))
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, controlsLoadedExpr(ControlsBehaviorName)) {
		t.Fatal("the stepper marker never loaded headless-controls")
	}
	click := `document.querySelector('[data-hui-number-input-increment]').click()`
	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](click)); err != nil {
		t.Fatal(err)
	}
	if !pollTrue(ctx, `document.getElementById('replicas').value === '3'`) {
		t.Fatal("one increment did not step 2 to 3")
	}
	// At the ceiling the step clamps: the input said max=3.
	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](click)); err != nil {
		t.Fatal(err)
	}
	if !pollTrue(ctx, `document.getElementById('replicas').value === '3'`) {
		t.Fatal("a step past the declared max escaped the clamp")
	}
	// The change reached the page as a real input event, the thing
	// every form pipeline listens for.
	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](
		`window.__huiSaw = 0; document.getElementById('replicas').addEventListener('input', () => window.__huiSaw++)`)); err != nil {
		t.Fatal(err)
	}
	dec := `document.querySelector('[data-hui-number-input-decrement]').click()`
	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](dec)); err != nil {
		t.Fatal(err)
	}
	if !pollTrue(ctx, `window.__huiSaw === 1 && document.getElementById('replicas').value === '2'`) {
		t.Fatal("a step did not dispatch a real input event with the stepped value")
	}
}

// The slider's output mirrors the thumb from the SSR value onward; a
// bare slider (no output) never loads the module for its mirror.
func TestE2E_ControlsSliderMirrorsItsOutput(t *testing.T) {
	t.Parallel()
	body := Slider(SliderProps{Name: "cpu", Label: "CPU share", Value: 40, ShowValue: true}, nil)
	b := startBehaviorServer(t, string(body))
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, controlsLoadedExpr(ControlsBehaviorName)) {
		t.Fatal("the output marker never loaded headless-controls")
	}
	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](
		`const i = document.getElementById('cpu'); i.value = 70; i.dispatchEvent(new Event('input', {bubbles:true}))`)); err != nil {
		t.Fatal(err)
	}
	if !pollTrue(ctx, `document.querySelector('[data-hui-slider-output]').textContent === '70'`) {
		t.Fatal("the output did not mirror the thumb's live value")
	}
	if !pollTrue(ctx, `document.getElementById('cpu').getAttribute('aria-valuetext') === '70'`) {
		t.Fatal("the thumb's aria-valuetext did not follow its live value")
	}

	bare := startBehaviorServer(t, string(Slider(SliderProps{Name: "mem", Label: "Memory"}, nil)))
	bctx := behaviorPage(t, bare)
	if err := chromedp.Do(bctx, chromedp.Sleep(0)); err != nil {
		t.Fatal(err)
	}
	var loaded bool
	if err := chromedp.Do(bctx, chromedptest.EvalInto(controlsLoadedExpr(ControlsBehaviorName), &loaded)); err != nil {
		t.Fatal(err)
	}
	if loaded {
		t.Error("a bare slider loaded headless-controls: no output means no mirror, and the fetch is waste")
	}
}

// On an Egyptian Arabic page the slider outputs keep the page's digits:
// the arrival scan and every drag write ٧٠, never the input's raw 70.
func TestE2E_SliderOutputsUsePageDigits(t *testing.T) {
	t.Parallel()
	body := `<script>document.documentElement.lang = 'ar-EG'</script>` +
		string(Slider(SliderProps{Name: "cpu", Label: "CPU share", Value: 40, ShowValue: true}, nil)) +
		string(RangeSlider(RangeSliderProps{Name: "price", Label: "Price",
			Min: 0, Max: 100, ValueLow: new(20), ValueHigh: new(80), ShowValue: true}, nil))
	b := startBehaviorServer(t, body)
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, controlsLoadedExpr(ControlsBehaviorName)) {
		t.Fatal("the output markers never loaded headless-controls")
	}
	if !pollTrue(ctx, `document.querySelector('[data-hui-slider-output]').textContent === '٤٠'`) {
		t.Fatal("the arrival scan wrote the slider's raw value over the page's digits")
	}
	if !pollTrue(ctx, `document.querySelector('[data-hui-range-slider-output]').textContent === '٢٠ to ٨٠'`) {
		t.Fatal("the range pair's sentence carries raw digits")
	}
	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](
		`const i = document.getElementById('cpu'); i.value = 70; i.dispatchEvent(new Event('input', {bubbles:true}))`)); err != nil {
		t.Fatal(err)
	}
	if !pollTrue(ctx, `document.querySelector('[data-hui-slider-output]').textContent === '٧٠' && document.querySelector('[data-hui-slider] input').getAttribute('aria-valuetext') === '٧٠'`) {
		t.Fatal("a drag wrote the slider's raw value")
	}
}

// The range pair cross-clamps the moved thumb and re-formats the
// output through the sentence the component rendered into its hook —
// the {name}-free "%s to %s" the server's Strings resolved.
func TestE2E_ControlsRangePairClampsAndSpeaksInServerWords(t *testing.T) {
	t.Parallel()
	body := RangeSlider(RangeSliderProps{Name: "price", Label: "Price",
		Min: 0, Max: 100, ValueLow: new(20), ValueHigh: new(80), ShowValue: true}, nil)
	b := startBehaviorServer(t, string(body))
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, controlsLoadedExpr(ControlsBehaviorName)) {
		t.Fatal("the pair marker never loaded headless-controls")
	}
	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](
		`const lo = document.getElementById('price-min'); lo.value = 90; lo.dispatchEvent(new Event('input', {bubbles:true}))`)); err != nil {
		t.Fatal(err)
	}
	if !pollTrue(ctx, `document.getElementById('price-min').value === '80'`) {
		t.Fatal("a low thumb dragged past the high thumb was not clamped")
	}
	if !pollTrue(ctx, `(function () { const o = document.querySelector('[data-hui-range-slider-output]'); return o && o.textContent === '80 to 80'; })()`) {
		t.Fatal("the output was not re-formatted through the server's sentence")
	}
}

// When both thumbs stack in the upper half (especially at Max), the
// low thumb rises above the high thumb so a pointer/touch drag can pull
// low back down instead of hitting high and clamping at Max; once
// separated (or stacked at Min), the override clears.
func TestE2E_ControlsRangePairStackedAtMaxRaisesLowThumb(t *testing.T) {
	t.Parallel()
	body := RangeSlider(RangeSliderProps{Name: "lat", Label: "Latency",
		Min: 0, Max: 200, ValueLow: new(200), ValueHigh: new(200), ShowValue: true}, nil)
	b := startBehaviorServer(t, string(body))
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, controlsLoadedExpr(ControlsBehaviorName)) {
		t.Fatal("the pair marker never loaded headless-controls")
	}
	// Arrival pass marks low top when SSR starts stacked at Max.
	if !pollTrue(ctx, `document.getElementById('lat-min').hasAttribute('data-hui-range-slider-top')`) {
		t.Fatal("stacked thumbs at Max did not mark low thumb top")
	}
	// Pulling low down clears the marker once thumbs separate.
	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](
		`const lo = document.getElementById('lat-min'); lo.value = 120; lo.dispatchEvent(new Event('input', {bubbles:true}))`)); err != nil {
		t.Fatal(err)
	}
	if !pollTrue(ctx, `!document.getElementById('lat-min').hasAttribute('data-hui-range-slider-top')`) {
		t.Fatal("separating thumbs did not clear data-hui-range-slider-top")
	}
	// Stacking both at Min keeps high on top (no top marker on low) so high can drag right.
	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](`(() => {
		const lo = document.getElementById('lat-min'), hi = document.getElementById('lat-max');
		lo.value = 0; lo.dispatchEvent(new Event('input', {bubbles:true}));
		hi.value = 0; hi.dispatchEvent(new Event('input', {bubbles:true}));
	})()`)); err != nil {
		t.Fatal(err)
	}
	if !pollTrue(ctx, `!document.getElementById('lat-min').hasAttribute('data-hui-range-slider-top')`) {
		t.Fatal("stacked thumbs at Min should keep high thumb on top")
	}
}

// The animated counter walks from its recorded start to the SSR value
// and lands on it exactly; an unanimated counter never needs the
// module at all.
func TestE2E_ControlsCounterAnimatesToTheSSRValue(t *testing.T) {
	t.Parallel()
	from := 0
	body := Counter(CounterProps{Signal: "deployed", Label: "Deployed", Value: 4820,
		AnimateFrom: &from, DurationMS: 300}, nil)
	b := startBehaviorServer(t, string(body))
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, controlsLoadedExpr(ControlsBehaviorName)) {
		t.Fatal("the animate marker never loaded headless-controls")
	}
	if !pollTrue(ctx, `document.querySelector('[data-hui-counter-animate] [data-cui-signal]').textContent === '4,820'`) {
		t.Fatal("the animation did not land on the SSR value")
	}
}

// A counter's live value is written the page's way: the server wrote
// "4,820" for English, and a German page's increment reads "4.821", not
// the kernel's raw "4821".
func TestE2E_CounterNumbersFollowLang(t *testing.T) {
	t.Parallel()
	body := Counter(CounterProps{Signal: "seats", Label: "Seats", Value: 4820}, nil)
	b := startBehaviorServer(t, string(body))
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, controlsLoadedExpr(NumbersBehaviorName)) {
		t.Fatal("the number-mode marker never loaded headless-numbers")
	}
	value := `document.querySelector('[data-cui-signal="seats"]').textContent`
	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](
		`window.__gofastr.setSignal('seats', 4820); document.documentElement.lang = 'de';
		 document.querySelector('[data-cui-signal-inc="seats"]').click()`)); err != nil {
		t.Fatal(err)
	}
	if !pollTrue(ctx, value+` === '4.821'`) {
		var got string
		_ = chromedp.Do(ctx, chromedptest.EvalInto(value, &got))
		t.Fatalf("a German increment wrote %q, want 4.821", got)
	}
	// A word in a number binding stays a word.
	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](`window.__gofastr.setSignal('seats', 'soon')`)); err != nil {
		t.Fatal(err)
	}
	if !pollTrue(ctx, value+` === 'soon'`) {
		t.Fatal("a non-number in number mode did not render as text")
	}
}

// Two forms on one page each carry a "replicas" field, so both inputs
// default their id to the name. The second field's + steps the second
// input; it used to resolve the id page-wide and step the first
// (2026-10-27 bug bash U37).
func TestE2E_ControlsStepperStepsItsOwnInput(t *testing.T) {
	t.Parallel()
	field := func() string {
		return string(NumberInput(NumberInputProps{Name: "replicas", Label: "Replicas", Value: "2"}, nil))
	}
	b := startBehaviorServer(t, `<form id="f1">`+field()+`</form><form id="f2">`+field()+`</form>`)
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, controlsLoadedExpr(ControlsBehaviorName)) {
		t.Fatal("the stepper marker never loaded headless-controls")
	}
	click := `document.querySelector('#f2 [data-hui-number-input-increment]').click()`
	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](click)); err != nil {
		t.Fatal(err)
	}
	const stepped = `document.querySelector('#f2 input[name=replicas]').value === '3' &&
		document.querySelector('#f1 input[name=replicas]').value === '2'`
	if !pollTrue(ctx, stepped) {
		var got string
		_ = chromedp.Do(ctx, chromedptest.EvalInto(`document.querySelector('#f1 input[name=replicas]').value + '/' + document.querySelector('#f2 input[name=replicas]').value`, &got))
		t.Fatalf("the second form's + did not step its own input (f1/f2 = %s)", got)
	}
}
