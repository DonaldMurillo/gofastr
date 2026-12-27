//go:build chromium

package ui

import (
	"bytes"
	"context"
	"fmt"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/i18nui"
	"github.com/DonaldMurillo/gofastr/framework/ui/theme"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

func TestBackToTopDarkHoverBorder(t *testing.T) {
	th := theme.Default()
	css := th.CSSCustomProperties() + backToTopStyle.Entry().CSSFor(th)
	srvURL := serveChromiumHTML(t, fmt.Sprintf(`<!doctype html><html data-color-scheme="dark"><meta charset=utf-8>
<style>%s</style><style>*{transition:none!important}</style><body>%s</body>`,
		css, string(BackToTop(BackToTopConfig{Variant: BackToTopSecondary}))))
	ctx := chromedptest.Context(t,
		chromedptest.Timeout(60*time.Second),
		chromedptest.AllocatorOptions(chromedp.Flag("blink-settings", "primaryPointerType=4,availablePointerTypes=4,primaryHoverType=2,availableHoverTypes=2")),
	)
	var box map[string]float64
	var rest, hover string
	chromedptest.MustDo(t, ctx,
		chromedp.Navigate(srvURL),
		chromedp.Evaluate[chromedp.Void](`document.querySelector('[data-cui-comp="ui-back-to-top"]').setAttribute('data-hui-back-to-top-visible', '')`),
		chromedptest.EvalInto(`(() => { const b = document.querySelector('.fui-back-to-top').getBoundingClientRect(); return {x: b.x + b.width/2, y: b.y + b.height/2}; })()`, &box),
		chromedptest.EvalInto(`getComputedStyle(document.querySelector('.fui-back-to-top')).borderTopColor`, &rest),
		chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
			return chromedp.Do(ctx, chromedptest.Send(input.DispatchMouseEvent, input.DispatchMouseEventParams{Type: input.DispatchMouseEventTypeMouseMoved, X: box["x"], Y: box["y"]}))
		}),
		chromedptest.EvalInto(`getComputedStyle(document.querySelector('.fui-back-to-top')).borderTopColor`, &hover),
	)
	fatalIf(t, rest != "rgb(39, 39, 42)", "resting border = %s, want the dark --color-border rgb(39, 39, 42); the dark palette did not apply", rest)
	mustTrue(t, hover == "rgb(63, 63, 70)", "hovered border = %s, want the dark --color-border-strong rgb(63, 63, 70)", hover)
}

func TestHiddenButtonStaysHidden(t *testing.T) {
	th := theme.Default(theme.Overrides{})
	css := th.CSSCustomProperties() + buttonStyle.Entry().CSSFor(th)
	page := Button(ButtonConfig{Label: "Sign in with a passkey", ID: "b", ExtraAttrs: html.Attrs{"hidden": ""}})
	srvURL := serveChromiumHTML(t, fmt.Sprintf(`<!doctype html><html><meta charset=utf-8><style>%s</style>%s`, css, string(page)))
	allocCtx, cancelAlloc := chromedp.NewExecAllocator(context.Background(),
		append(chromedp.DefaultExecAllocatorOptions[:], chromedp.WSURLReadTimeout(90*time.Second), chromedp.StartTimeout(90*time.Second), chromedp.NoSandbox)...)
	defer cancelAlloc()
	ctx, cancel := chromedp.NewContext(allocCtx)
	defer cancel()
	ctx, cancelTimeout := context.WithTimeout(ctx, 60*time.Second)
	defer cancelTimeout()
	var hiddenAttr bool
	var width float64
	chromedptest.MustDo(t, ctx,
		chromedp.Navigate(srvURL), chromedptest.EvalInto(`document.getElementById('b').hasAttribute('hidden')`, &hiddenAttr),
		chromedptest.EvalInto(`document.getElementById('b').getBoundingClientRect().width`, &width),
	)
	fatalIf(t, !hiddenAttr, "setup: the hidden attribute did not reach the button")
	mustTrue(t, width == 0, "hidden button is %vpx wide; it must take no space", width)
}

func TestButtonHoverShowsUnderTreatments(t *testing.T) {
	for _, tr := range []theme.ButtonTreatment{theme.Filled, theme.Outline, theme.Soft} {
		for _, v := range []ButtonVariant{ButtonPrimary, ButtonDanger} {
			t.Run(fmt.Sprintf("%v/%v", tr, v), func(t *testing.T) {
				th := theme.Default(theme.Overrides{Components: theme.ComponentOptions{Button: theme.ButtonOptions{Treatment: tr}}})
				page := Button(ButtonConfig{Label: "Save changes", Variant: v})
				before, after := hoverPixels(t, th.CSSCustomProperties()+buttonStyle.Entry().CSSFor(th), page)
				mustTrue(t, before != after, "hover paints the same pixel %v; the button must answer the pointer", before)
			})
		}
	}
}

func hoverPixels(t *testing.T, css string, page render.HTML) (before, after [4]uint32) {
	t.Helper()
	srvURL := serveChromiumHTML(t, fmt.Sprintf(`<!doctype html><html data-color-scheme="light"><meta charset=utf-8>
<style>*,*::before,*::after{box-sizing:border-box}body{margin:40px;background:#fff}</style>
<style>%s</style>%s`, css, string(page)))
	ctx := chromiumCtx(t, chromedp.WindowSize(800, 400))
	sample := func(buf []byte) [4]uint32 {
		img, err := png.Decode(bytes.NewReader(buf))
		mustNoErr(t, err)
		b := img.Bounds()
		r, g, bl, a := img.At(b.Min.X+6, b.Min.Y+b.Dy()/2).RGBA()
		return [4]uint32{r >> 8, g >> 8, bl >> 8, a >> 8}
	}
	var rest, hover []byte
	var box map[string]float64
	chromedptest.MustDo(t, ctx,
		chromedp.Navigate(srvURL),
		chromedptest.EvalInto(`(() => { const b = document.querySelector('.fui-button').getBoundingClientRect(); return {x: b.x + b.width/2, y: b.y + b.height/2}; })()`, &box),
		chromedp.Evaluate[chromedp.Void](`document.head.insertAdjacentHTML('beforeend', '<style>*{transition:none!important}</style>')`),
		chromedptest.Into(&rest, chromedp.Screenshot(chromedp.CSS(`.fui-button`))),
		chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
			return chromedp.Do(ctx, chromedptest.Send(input.DispatchMouseEvent, input.DispatchMouseEventParams{Type: input.DispatchMouseEventTypeMouseMoved, X: box["x"], Y: box["y"]}))
		}),
		chromedptest.Into(&hover, chromedp.Screenshot(chromedp.CSS(`.fui-button`))),
	)
	return sample(rest), sample(hover)
}

func TestLongChoiceLabelStaysBesideItsBox(t *testing.T) {
	th := theme.Default(theme.Overrides{})
	css := th.CSSCustomProperties() + toggleStyle.Entry().CSSFor(th)
	page := CheckboxGroup(CheckboxGroupConfig{Name: "events", Legend: "Events", Options: []CheckboxGroupOption{{Value: "long", Label: strings.Repeat("A label far longer than the narrow column it sits in. ", 3)}}})
	srvURL := serveChromiumHTML(t, fmt.Sprintf(`<!doctype html><html><meta charset=utf-8><style>%s</style><main id=m>%s</main>`, css, string(page)))
	allocCtx, cancelAlloc := chromedp.NewExecAllocator(context.Background(),
		append(chromedp.DefaultExecAllocatorOptions[:], chromedp.WSURLReadTimeout(90*time.Second), chromedp.StartTimeout(90*time.Second), chromedp.NoSandbox, chromedp.WindowSize(320, 600))...)
	defer cancelAlloc()
	ctx, cancel := chromedp.NewContext(allocCtx)
	defer cancel()
	ctx, cancelTimeout := context.WithTimeout(ctx, 60*time.Second)
	defer cancelTimeout()
	var box, text map[string]float64
	rect := `(s => { const r = document.querySelector(s).getBoundingClientRect(); return {top: r.top, bottom: r.bottom, left: r.left, right: r.right}; })`
	chromedptest.MustDo(t, ctx,
		chromedp.Navigate(srvURL), chromedptest.EvalInto(rect+`('.fui-choice__input')`, &box), chromedptest.EvalInto(rect+`('.fui-choice__text')`, &text),
	)
	mustTrue(t, text["top"] < box["bottom"], "the label starts at y=%v, below its box (bottom y=%v): it wrapped under the box", text["top"], box["bottom"])
	mustTrue(t, text["left"] >= box["right"], "the label starts at x=%v, left of its box's right edge x=%v", text["left"], box["right"])
}

func TestPaletteOnlyScopePaintsPrimary(t *testing.T) {
	button := func(name string) string {
		return string(Button(ButtonConfig{Label: "Compare plans", Variant: ButtonPrimary, ExtraAttrs: html.Attrs{"data-probe": name}}))
	}
	page := render.HTML(button("root") + `<div class="cui-theme-h">` + button("scoped") + `</div>`)
	css := style.DefaultTheme().CSSCustomProperties() + "\n" +
		style.ThemeOverrideCSS("h", paletteOnlyTheme()) + "\n" +
		buttonStyle.Entry().CSSFor(theme.Default())
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, `<!doctype html><html data-color-scheme="%s"><meta charset=utf-8>
<style>%s</style>%s`, r.URL.Query().Get("scheme"), css, string(page))
	}))
	defer srv.Close()
	ctx := chromiumCtx(t, chromedp.WindowSize(800, 600))
	const ink, inkText = "rgb(139, 128, 242)", "rgb(21, 20, 27)"
	for _, scheme := range []string{"light", "dark"} {
		var got map[string]string
		chromedptest.MustDo(t, ctx,
			chromedp.Navigate(srv.URL+"/?scheme="+scheme),
			chromedptest.EvalInto(`(() => { const cs = name => getComputedStyle(document.querySelector('[data-probe="' + name + '"]')); return {rootBg: cs('root').backgroundColor, scopedBg: cs('scoped').backgroundColor, scopedFg: cs('scoped').color}; })()`, &got),
		)
		fatalIf(t, got["rootBg"] == ink || got["rootBg"] == "rgba(0, 0, 0, 0)", "%s: root button fill %s cannot discriminate the scope (want the root primary)", scheme, got["rootBg"])
		mustTrue(t, got["scopedBg"] == ink, "%s: scoped primary button fill = %s, want the scope's primary %s (root drew %s)", scheme, got["scopedBg"], ink, got["rootBg"])
		mustTrue(t, got["scopedFg"] == inkText, "%s: scoped primary button ink = %s, want the scope's primary-fg %s", scheme, got["scopedFg"], inkText)
	}
}

func TestToggleThumbShowsOnDarkTrack(t *testing.T) {
	dark := `*{transition:none!important}:root{--color-primary:#FAFAFA;--color-primary-fg:#18181B}`
	m := geometryOf(t, dark+signalToggleStyle.Entry().CSSFor(theme.Default()),
		SignalToggle(SignalToggleConfig{SignalName: "on", Label: "On"}), `		(() => { const el = document.querySelector('[data-cui-comp="fui-toggle"]'); el.setAttribute('aria-checked', 'true'); const lum = node => {
		const [r, g, b] = getComputedStyle(node).backgroundColor.match(/[0-9.]+/g).map(Number)
		.map(c => { c /= 255; return c <= 0.03928 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4; }); return 0.2126 * r + 0.7152 * g + 0.0722 * b; };
		const a = lum(el.querySelector('.fui-toggle__thumb')), b = lum(el.querySelector('.fui-toggle__track')); return {ratio: (Math.max(a, b) + 0.05) / (Math.min(a, b) + 0.05)}; })()`)
	mustTrue(t, m["ratio"] >= 3, "checked thumb on a dark-mode track is %.2f:1, want at least 3:1", m["ratio"])
}

func TestSegmentedFitsPhoneColumn(t *testing.T) {
	page := render.HTML(`<div style="width:300px">`) + SegmentedControl(SegmentedControlConfig{Name: "p", Options: []SegmentedOption{{Label: "Day", Value: "d"}, {Label: "Week", Value: "w"}, {Label: "Month", Value: "m"}}}) + render.HTML(`</div>`)
	m := geometryOf(t, segmentedStyle.Entry().CSSFor(theme.Default()), page,
		`({w: document.querySelector('[data-cui-comp="ui-segmented"]').getBoundingClientRect().width})`)
	failIf(t, m["w"] == 0 || m["w"] > 300.5, "three-option control is %.0fpx wide in a 300px column", m["w"])
}

func TestSegmentedWidthHoldsOnSelect(t *testing.T) {
	heavy := `*{transition:none!important}:root{--font-weight-semibold:800}body{font-weight:400;font-size:16px}`
	page := SegmentedControl(SegmentedControlConfig{Name: "billing", Selected: "m", Options: []SegmentedOption{{Label: "Monthly", Value: "m"}, {Label: "Annual billing (save 20 percent)", Value: "y"}}})
	m := geometryOf(t, heavy+segmentedStyle.Entry().CSSFor(theme.Default()), page, `		(() => { const c = document.querySelector('[data-cui-comp="ui-segmented"]'); const monthly = c.getBoundingClientRect().width; c.querySelectorAll('input')[1].checked = true;
		return {monthly, annual: c.getBoundingClientRect().width}; })()`)
	failIf(t, m["monthly"] == 0 || m["monthly"] != m["annual"], "control is %.1fpx with Monthly checked and %.1fpx with Annual checked; want one width", m["monthly"], m["annual"])
}

func TestThemePillKeepsLabelsInNarrowRow(t *testing.T) {
	th := theme.Default()
	page := render.HTML(`<div style="display:flex;width:90px">`) +
		ThemeToggle(ThemeToggleConfig{Variant: ThemeTogglePill}) + render.HTML(`</div>`)
	m := geometryOf(t, themeToggleStyle.Entry().CSSFor(th), page, `		(() => { const opts = [...document.querySelectorAll('.fui-theme-toggle__option')]; const pill = document.querySelector('.fui-theme-toggle--pill'); pill.scrollLeft = pill.scrollWidth;
		const r = pill.getBoundingClientRect(); const inner = r.left + pill.clientLeft + pill.clientWidth; const last = opts[opts.length - 1].getBoundingClientRect();
		return {squeezed: opts.filter(o => o.scrollWidth > o.clientWidth).length, lastHidden: last.right > inner + 0.5 ? 1 : 0, userScroll: ['auto', 'scroll'].includes(getComputedStyle(pill).overflowX) ? 1 : 0}; })()`)
	mustTrue(t, m["squeezed"] == 0, "%v pill option(s) squeezed below their label in a 90px flex row", m["squeezed"])
	mustTrue(t, m["lastHidden"] == 0, "the last pill option stays clipped with the track scrolled to its end")
	mustTrue(t, m["userScroll"] == 1, "the pill clips its overflow without letting a user scroll the track")
}

func TestRangeSliderDropsInputOutline(t *testing.T) {
	page := RangeSlider(RangeSliderConfig{Name: "price", Label: "Price"})
	css := rangeSliderStyle.Entry().CSSFor(theme.Default())
	srvURL := serveChromiumHTML(t, fmt.Sprintf(`<!doctype html><meta charset=utf-8><style>%s</style>%s`, css, string(page)))
	ctx := chromedptest.Context(t, chromedptest.WindowSize(1000, 600))
	var style string
	chromedptest.MustDo(t, ctx,
		chromedp.Navigate(srvURL), chromedp.KeyEvent("\t"),
		chromedptest.EvalInto(`(() => { const el = document.activeElement; return el && el.classList.contains('fui-range-slider__input') ? getComputedStyle(el).outlineStyle : 'not focused'; })()`, &style),
	)
	mustTrue(t, style == "none", "keyboard-focused range input outline is %q, want none (the thumb carries the ring)", style)
}

func TestCarouselCardFocusRingShows(t *testing.T) {
	slide := Card(CardConfig{Heading: "Plan", Href: "/plan"})
	page := Carousel(CarouselConfig{Label: "Plans", Slides: []CarouselSlide{{Content: slide}, {Content: slide}}, NoArrows: true, NoDots: true})
	css := carouselStyle.Entry().CSSFor(theme.Default()) + cardStyle.Entry().CSSFor(theme.Default())
	srvURL := serveChromiumHTML(t, fmt.Sprintf(`<!doctype html><meta charset=utf-8><style>*{box-sizing:border-box}body{margin:0;width:900px}%s</style>%s`, css, string(page)))
	ctx := chromedptest.Context(t, chromedptest.WindowSize(1000, 600))
	chromedptest.MustDo(t, ctx, chromedp.Navigate(srvURL))
	var ring map[string]float64
	for range 6 {
		chromedptest.MustDo(t, ctx, chromedp.KeyEvent("\t"), chromedptest.EvalInto(`(() => { const el = document.activeElement; if (!el || !el.classList.contains('fui-card')) return {focused: 0}; const s = getComputedStyle(el); return {focused: 1, outside: parseFloat(s.outlineOffset) + parseFloat(s.outlineWidth)}; })()`, &ring))
		if ring["focused"] == 1 {
			break
		}
	}
	fatalIf(t, ring["focused"] != 1, "no card took keyboard focus: %v", ring)
	mustTrue(t, ring["outside"] <= 0, "a slide's card draws its ring %.0fpx outside its edge, where the slide clips it", ring["outside"])
}

func TestNarrowNoDotsCarouselKeepsArrows(t *testing.T) {
	slides := []CarouselSlide{{Content: render.Text("One")}, {Content: render.Text("Two")}}
	page := render.HTML(`<div style="width:300px">`) + Carousel(CarouselConfig{Label: "Tips", Slides: slides, NoDots: true}) + render.HTML(`</div>`)
	m := geometryOf(t, carouselStyle.Entry().CSSFor(theme.Default()), page, `({next: document.querySelector('.fui-carousel__next').getBoundingClientRect().width})`)
	mustTrue(t, m["next"] != 0, "a narrow carousel with no dots hides its arrows, leaving no pointer control")
}

func TestRatingInputColorFromAncestor(t *testing.T) {
	css := ratingStyle.Entry().CSSFor(theme.Default())
	probe := `(() => { const [r, g, b] = getComputedStyle(document.querySelector('.fui-rating__input:checked + .fui-rating__choice')).color.match(/\d+/g).map(Number); return {r, g, b}; })()`
	knob := `<div style="--ui-rating-color: rgb(1, 2, 3)">`
	for _, tc := range []struct {
		wrap    string
		shape   RatingShape
		r, g, b float64
	}{
		{knob, RatingShapeStar, 1, 2, 3},
		{`<div>`, RatingShapeStar, 217, 119, 6},
		{knob, RatingShapeHeart, 1, 2, 3},
		{`<div>`, RatingShapeHeart, 185, 28, 28},
	} {
		page := render.HTML(tc.wrap) + RatingInput(RatingConfig{Name: "r", Label: "Rating", Value: 4, Shape: tc.shape}) + "</div>"
		m := geometryOf(t, css, page, probe)
		failIf(t, m["r"] != tc.r || m["g"] != tc.g || m["b"] != tc.b, "%s %q: lit choice is rgb(%v, %v, %v), want rgb(%v, %v, %v)", tc.wrap, tc.shape, m["r"], m["g"], m["b"], tc.r, tc.g, tc.b)
	}
}

func interceptStackPage(as ...string) string {
	var b strings.Builder
	b.WriteString(string(PageHeader(PageHeaderConfig{Title: "Invoices", Subtitle: "Every invoice, newest first"})))
	b.WriteString(`<div id="cui-intercept" data-cui-intercept-overlay>`)
	recs := []string{"INV-0042", "Acme Corp", "SUB-0007", "PAY-0193"}
	for i, a := range as {
		rec := recs[i]
		attrs := ""
		if i < len(as)-1 {
			attrs = ` inert aria-hidden="true"`
		}
		fmt.Fprintf(&b, `<div class="layer" data-cui-intercept-as="%s"%s>`, a, attrs)
		b.WriteString(string(PageHeader(PageHeaderConfig{Title: rec, Eyebrow: fmt.Sprintf("Layer %d", i+1), HeadingLevel: 2})))
		b.WriteString(string(DetailList(DetailListConfig{Items: []DetailItem{{Label: "Status", Value: "Open"}, {Label: "Amount", Value: "$1,200.00"}, {Label: "Issued", Value: "2026-10-01"}}})))
		b.WriteString(`</div>`)
	}
	b.WriteString(`</div>`)
	return b.String()
}

type interceptLayerBox struct{ L, R, T, B, W float64 }

const interceptStackProbe = `		(() => { const vw = document.documentElement.clientWidth, vh = document.documentElement.clientHeight; const ls = Array.from(document.querySelectorAll('#cui-intercept > .layer')).map(el => {
		const r = el.getBoundingClientRect(); return {L: r.left, R: r.right, T: r.top, B: r.bottom, W: r.width}; }); return {VW: vw, VH: vh, Layers: ls}; })()`

type interceptStackBoxes struct {
	VW, VH float64
	Layers []interceptLayerBox
}

func drawerDefaultW(vw float64) float64 { return min(max(vw/2, 480), 720) }

func interceptStackBrowser(t *testing.T, as ...string) context.Context {
	t.Helper()
	css := theme.Default().CSSCustomProperties() +
		pageHeaderStyle.Entry().CSSFor(theme.Default()) +
		detailListStyle.Entry().CSSFor(theme.Default()) +
		app.InterceptOverlayCSS() +
		`*,*::before,*::after{box-sizing:border-box}body{margin:0;padding:16px;background:var(--color-bg);color:var(--color-text)}`
	srvURL := serveChromiumHTML(t, fmt.Sprintf(`<!doctype html><html data-color-scheme="light"><head><meta charset=utf-8><meta name=viewport content="width=device-width"><style>%s</style></head><body>%s</body></html>`,
		css, interceptStackPage(as...)))
	allocCtx, cancelAlloc := chromedp.NewExecAllocator(context.Background(),
		append(chromedp.DefaultExecAllocatorOptions[:],
			chromedp.WSURLReadTimeout(90*time.Second), chromedp.StartTimeout(90*time.Second),
			chromedp.NoSandbox, chromedp.WindowSize(1280, 800))...)
	t.Cleanup(cancelAlloc)
	ctx, cancel := chromedp.NewContext(allocCtx)
	t.Cleanup(cancel)
	ctx, cancelTimeout := context.WithTimeout(ctx, 60*time.Second)
	t.Cleanup(cancelTimeout)
	chromedptest.MustDo(t, ctx,
		chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
			return chromedp.Do(ctx, chromedptest.Send(emulation.SetEmulatedMedia, emulation.SetEmulatedMediaParams{Features: []*emulation.MediaFeature{{Name: "prefers-reduced-motion", Value: "reduce"}}}))
		}),
		chromedp.Navigate(srvURL),
	)
	return ctx
}

func TestInterceptDrawersStackOverlapped(t *testing.T) {
	ctx := interceptStackBrowser(t, "drawer", "drawer", "drawer", "drawer")
	const probe = interceptStackProbe
	var got interceptStackBoxes
	var shot []byte
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(probe, &got), chromedptest.Into(&shot, chromedp.CaptureScreenshot()))
	fatalIf(t, len(got.Layers) != 4, "want 4 layers, got %d", len(got.Layers))
	for i, l := range got.Layers {
		failIf(t, l.R != got.VW || l.T != 0 || l.B != got.VH, "layer %d is not docked full-height at the inline end: %+v (viewport %.0fx%.0f)", i+1, l, got.VW, got.VH)
		if i > 0 {
			failIf(t, got.Layers[i-1].W-l.W != 32, "layer %d is %.0fpx wide, want one 32px step under layer %d's %.0fpx", i+1, l.W, i, got.Layers[i-1].W)
		}
	}
	if want := drawerDefaultW(got.VW); got.Layers[0].W != want {
		t.Errorf("the bottom drawer is %.0fpx wide, want the %.0fpx default", got.Layers[0].W, want)
	}
	checkStackDimming(t, shot, got)
	interceptStackShots(t, ctx, "")
	chromedptest.MustDo(t, ctx, chromedp.EmulateViewport(390, 844), chromedptest.EvalInto(probe, &got))
	for i, l := range got.Layers {
		failIf(t, l.L != 0 || l.W != got.VW || l.B != got.VH, "phone layer %d is not a full-width sheet at the bottom edge: %+v (viewport %.0fx%.0f)", i+1, l, got.VW, got.VH)
	}
	interceptStackShots(t, ctx, "-mobile")
}

func checkStackDimming(t *testing.T, shot []byte, got interceptStackBoxes) {
	t.Helper()
	img, err := png.Decode(bytes.NewReader(shot))
	mustNoErr(t, err)
	luma := func(x, y float64) int {
		r, g, b, _ := img.At(int(x), int(y)).RGBA()
		return int((299*(r>>8) + 587*(g>>8) + 114*(b>>8)) / 1000)
	}
	y := got.VH - 40
	var lum [4]int
	for i, l := range got.Layers {
		lum[i] = luma(l.L+8, y)
	}
	for i := 1; i < 4; i++ {
		mustTrue(t, lum[i-1] < lum[i], "layer %d's strip (luma %d) is not darker than layer %d's (luma %d): every layer must dim the layers under it", i, lum[i-1], i+1, lum[i])
	}
}

func interceptStackShots(t *testing.T, ctx context.Context, suffix string) {
	t.Helper()
	dir := os.Getenv("INTERCEPT_SHOT_DIR")
	if dir == "" {
		return
	}
	mustNoErr(t, os.MkdirAll(dir, 0o700))
	for _, scheme := range []string{"light", "dark"} {
		var buf []byte
		chromedptest.MustDo(t, ctx,
			chromedp.Evaluate[chromedp.Void](`document.documentElement.setAttribute('data-color-scheme', '`+scheme+`')`),
			chromedptest.Into(&buf, chromedp.CaptureScreenshot()),
		)
		name := filepath.Join(dir, "intercept-stack-"+scheme+suffix+".png")
		mustNoErr(t, os.WriteFile(name, buf, 0o600))
		t.Logf("screenshot: %s", name)
	}
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`document.documentElement.setAttribute('data-color-scheme', 'light')`))
}

func TestInterceptMixedStackDocksEachLayer(t *testing.T) {
	ctx := interceptStackBrowser(t, "drawer", "sheet", "sheet")
	var got interceptStackBoxes
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(interceptStackProbe, &got))
	fatalIf(t, len(got.Layers) != 3, "want 3 layers, got %d", len(got.Layers))
	d := got.Layers[0]
	failIf(t, d.R != got.VW || d.T != 0 || d.B != got.VH || d.W != drawerDefaultW(got.VW), "the drawer under the sheets is not docked full-height at the inline end at the default width: %+v", d)
	for i, l := range got.Layers[1:] {
		failIf(t, l.L != 0 || l.W != got.VW || l.B != got.VH || l.T <= 0, "sheet %d is not a full-width layer at the bottom edge: %+v (viewport %.0fx%.0f)", i+1, l, got.VW, got.VH)
	}
	interceptStackShots(t, ctx, "-mixed")
}

func TestBellBadgeCoversAtMostAQuarterOfTheGlyph(t *testing.T) {
	trigger3, _ := NotificationBell(NotificationBellConfig{Name: "bell", Href: "/inbox", Label: "Notifications", UnreadCount: 3})
	trigger12, _ := NotificationBell(NotificationBellConfig{Name: "bell2", Href: "/inbox", Label: "Notifications", UnreadCount: 12})
	css := notificationBellStyle.Entry().CSSFor(theme.Default())
	srvURL := serveChromiumHTML(t, fmt.Sprintf(`<!doctype html><meta charset=utf-8>
<style>*,*::before,*::after{box-sizing:border-box}body{margin:0;padding:24px;display:flex;gap:48px}
%s
%s</style>%s%s`,
		theme.Default().CSSCustomProperties(), css, string(trigger3), string(trigger12)))
	ctx := chromiumCtx(t)
	const measure = `		(() => { const out = []; for (const b of document.querySelectorAll('[data-cui-comp="ui-notification-bell"]')) { const svg = b.querySelector('svg').getBoundingClientRect();
		const badge = b.querySelector('.fui-notification-bell__badge').getBoundingClientRect(); const btn = b.getBoundingClientRect(); const ix = Math.max(0, Math.min(svg.right, badge.right) - Math.max(svg.left, badge.left));
		const iy = Math.max(0, Math.min(svg.bottom, badge.bottom) - Math.max(svg.top, badge.top)); out.push({ share: (ix * iy) / (svg.width * svg.height), inBtn: badge.left >= btn.left - 0.5 && badge.right <= btn.right + 0.5 &&
		badge.top >= btn.top - 0.5 && badge.bottom <= btn.bottom + 0.5, svgArea: svg.width * svg.height, }); } return out; })()`
	for _, scheme := range []string{"light", "dark"} {
		for _, vp := range [][2]int{{1280, 800}, {390, 844}} {
			var rows []map[string]any
			if err := chromedp.Do(ctx,
				chromedp.Navigate(srvURL), chromedp.EmulateViewport(int64(vp[0]), int64(vp[1])),
				chromedp.Evaluate[chromedp.Void](
					`document.documentElement.setAttribute('data-color-scheme', '`+scheme+`')`),
				chromedptest.EvalInto(measure, &rows),
			); err != nil {
				t.Fatalf("%s %dx%d: %v", scheme, vp[0], vp[1], err)
			}
			checkBellBadges(t, scheme, vp, rows)
		}
	}
}

func checkBellBadges(t *testing.T, scheme string, vp [2]int, rows []map[string]any) {
	t.Helper()
	fatalIf(t, len(rows) != 2, "%s %dx%d: measured %d bells, want 2", scheme, vp[0], vp[1], len(rows))
	for i, row := range rows {
		mustTrue(t, row["svgArea"].(float64) > 0, "%s %dx%d bell %d: the svg has no box — the glyph is hidden", scheme, vp[0], vp[1], i)
		if s := row["share"].(float64); s > 0.25 {
			t.Errorf("%s %dx%d bell %d: the badge covers %.0f%% of the glyph (want ≤ 25%%)", scheme, vp[0], vp[1], i, s*100)
		}
		mustTrue(t, row["inBtn"].(bool), "%s %dx%d bell %d: the badge extends past the button", scheme, vp[0], vp[1], i)
	}
}

func TestBellOpenUnderPointerKeepsGlyphContrast(t *testing.T) {
	trigger, _ := NotificationBell(NotificationBellConfig{Name: "bell", Href: "/inbox", Label: "Notifications", UnreadCount: 3})
	css := notificationBellStyle.Entry().CSSFor(theme.Default())
	const active = `.is-popover-trigger-active{background:var(--color-primary);color:var(--color-primary-fg);border-color:var(--color-primary)}`
	for _, order := range []string{"generic-last", "generic-first"} {
		sheet := css + "\n" + active
		if order == "generic-first" {
			sheet = active + "\n" + css
		}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprintf(w, `<!doctype html><meta charset=utf-8>
<style>*,*::before,*::after{box-sizing:border-box}body{margin:0;padding:24px}
%s
%s</style>%s`, theme.Default().CSSCustomProperties(), sheet, string(trigger))
		}))
		allocCtx, cancelAlloc := chromedp.NewExecAllocator(context.Background(),
			append(chromedp.DefaultExecAllocatorOptions[:], chromedp.WSURLReadTimeout(90*time.Second), chromedp.StartTimeout(90*time.Second), chromedp.NoSandbox)...)
		ctx, cancel := chromedp.NewContext(allocCtx)
		ctx, cancelTimeout := context.WithTimeout(ctx, 60*time.Second)
		const measure = `		(() => {
		const lum = s => { const [r, g, b] = s.match(/[\d.]+/g).slice(0, 3).map(Number).map(v => { v /= 255; return v <= 0.03928 ? v / 12.92 : Math.pow((v + 0.055) / 1.055, 2.4); }); return 0.2126 * r + 0.7152 * g + 0.0722 * b; };
		const b = document.querySelector('[data-cui-comp="ui-notification-bell"]'); const c = getComputedStyle(b); let bg = c.backgroundColor;
		if (/rgba\(.*, 0\)$/.test(bg) || bg === 'transparent') bg = getComputedStyle(document.body).backgroundColor; if (/rgba\(0, 0, 0, 0\)/.test(bg)) bg = 'rgb(255, 255, 255)'; const a = lum(c.color), z = lum(bg);
		return { ratio: (Math.max(a, z) + 0.05) / (Math.min(a, z) + 0.05), fg: c.color, bg: bg, hover: b.matches(':hover') }; })()`
		for _, scheme := range []string{"light", "dark"} {
			var row map[string]any
			if err := chromedp.Do(ctx,
				chromedp.Navigate(srv.URL), chromedp.EmulateViewport(1280, 800),
				chromedp.Evaluate[chromedp.Void](`document.documentElement.setAttribute('data-color-scheme', '`+scheme+`')`),
				chromedp.Evaluate[chromedp.Void](`document.querySelector('[data-cui-comp="ui-notification-bell"]').classList.add('is-popover-trigger-active')`),
				chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
					return chromedp.Do(ctx, chromedptest.Send(input.DispatchMouseEvent, input.DispatchMouseEventParams{Type: input.DispatchMouseEventTypeMouseMoved, X: 46, Y: 46}))
				}),
				chromedptest.EvalInto(measure, &row),
			); err != nil {
				t.Fatalf("%s %s: %v", order, scheme, err)
			}
			fatalIf(t, !row["hover"].(bool), "%s %s: the pointer is not over the bell; the check measured nothing", order, scheme)
			if r := row["ratio"].(float64); r < 3 {
				t.Errorf("%s %s: open bell under the pointer draws %v on %v (contrast %.2f, want >= 3)", order, scheme, row["fg"], row["bg"], r)
			}
		}
		cancelTimeout()
		cancel()
		cancelAlloc()
		srv.Close()
	}
}

func TestPasswordRevealRestTransparentAndStableWidth(t *testing.T) {
	th := theme.Default()
	for _, scheme := range []string{"light", "dark"} {
		css := th.CSSCustomProperties() + passwordInputStyle.Entry().CSSFor(th)
		page := PasswordInput(PasswordInputConfig{Name: "pw", ID: "pw"})
		m := geometryOf(t, css, page, `(() => { document.documentElement.setAttribute('data-color-scheme', '`+scheme+`		'); const btn = document.querySelector('[data-hui-reveal]'); const rest = getComputedStyle(btn).backgroundColor; const wShow = Math.round(btn.getBoundingClientRect().width);
		btn.textContent = btn.getAttribute('data-hui-reveal-hide') || 'Hide'; const wHide = Math.round(btn.getBoundingClientRect().width);
		return {restClear: rest === 'rgba(0, 0, 0, 0)' ? 1 : 0, sameWidth: Math.abs(wShow - wHide) <= 2 ? 1 : 0}; })()`)
		mustTrue(t, m["restClear"] == 1, "%s: the resting reveal button is not transparent", scheme)
		mustTrue(t, m["sameWidth"] == 1, "%s: reveal button width changed between Show and Hide", scheme)
	}
}

func TestPasswordInputTextFollowsTheScheme(t *testing.T) {
	th := theme.Default()
	css := th.CSSCustomProperties() + passwordInputStyle.Entry().CSSFor(th)
	for _, scheme := range []string{"light", "dark"} {
		m := geometryOf(t, css, PasswordInput(PasswordInputConfig{Name: "pw", ID: "pw"}), `(() => { document.documentElement.setAttribute('data-color-scheme', '`+scheme+`');
			const probe = document.createElement('span');
			probe.style.color = 'var(--color-text)';
			document.body.append(probe);
			return {same: getComputedStyle(document.getElementById('pw')).color === getComputedStyle(probe).color ? 1 : 0};
		})()`)
		mustTrue(t, m["same"] == 1, "%s: the password input's text is not --color-text", scheme)
	}
}

func TestPasswordInputReservesBothTranslatedWidths(t *testing.T) {
	th := theme.Default()
	css := th.CSSCustomProperties() + passwordInputStyle.Entry().CSSFor(th)
	for _, words := range [][2]string{{"Afficher le mot de passe", "Masquer"}, {"Afficher", "Masquer le mot de passe"}} {
		ctx := stringsCtx(map[i18n.Phrase]string{i18nui.PasswordRevealShow: words[0], i18nui.PasswordRevealHide: words[1]})
		page := PasswordInput(PasswordInputConfig{Name: "pw", ID: "pw", Ctx: ctx})
		widths := geometryOf(t, css, page, `(() => { const btn = document.querySelector('[data-hui-reveal]'); const show = btn.offsetWidth; btn.textContent = btn.dataset.huiRevealHide; return {show, hide: btn.offsetWidth}; })()`)
		failIf(t, widths["show"] != widths["hide"] || widths["show"] < 100, "widths for %q: %v", words, widths)
	}
}

func TestRatingInputFillAndOrderFollowReadingOrder(t *testing.T) {
	th := theme.Default()
	css := th.CSSCustomProperties() + ratingStyle.Entry().CSSFor(th)
	body := string(RatingInput(RatingConfig{Name: "ltr", Label: "LTR", Value: 2})) +
		`<div dir="rtl">` + string(RatingInput(RatingConfig{Name: "rtl", Label: "RTL", Value: 2})) + `</div>`
	srvURL := serveChromiumHTML(t, fmt.Sprintf(`<!doctype html><html><meta charset=utf-8>
<style>%s</style><style>*{transition:none!important}</style><body>%s</body>`, css, body))
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
	state := func(name string) (xs []float64, lit []bool) {
		t.Helper()
		var out struct {
			X   []float64
			Lit []bool
		}
		js := `(() => { const ls = [...document.querySelectorAll('input[name=` + name + `] + .fui-rating__choice')];
			const unlit = getComputedStyle(document.body).getPropertyValue('--color-border').trim();
			const probe = document.createElement('span'); probe.style.color = unlit; document.body.append(probe);
			const off = getComputedStyle(probe).color; probe.remove();
			return {X: ls.map(l => { const r = l.getBoundingClientRect(); return r.x + r.width / 2; }),
				Lit: ls.map(l => getComputedStyle(l).color !== off)};
		})()`
		chromedptest.MustDo(t, ctx, chromedptest.EvalInto(js, &out))
		return out.X, out.Lit
	}
	wantLit := func(label string, lit []bool, n int) {
		t.Helper()
		for i, l := range lit {
			if l != (i < n) {
				t.Errorf("%s: star %d lit=%v, want stars 1..%d lit and none after (got %v)", label, i+1, l, n, lit)
				return
			}
		}
	}
	chromedptest.MustDo(t, ctx, chromedp.Navigate(srvURL))
	xs, lit := state("ltr")
	fatalIf(t, len(xs) != 5, "found %d LTR choices, want 5", len(xs))
	for i := 1; i < len(xs); i++ {
		fatalIf(t, xs[i] <= xs[i-1], "LTR star %d is drawn at x=%.0f, not right of star %d at x=%.0f", i+1, xs[i], i, xs[i-1])
	}
	wantLit("LTR checked 2", lit, 2)

	rxs, rlit := state("rtl")
	for i := 1; i < len(rxs); i++ {
		fatalIf(t, rxs[i] >= rxs[i-1], "RTL star %d is drawn at x=%.0f, not left of star %d at x=%.0f", i+1, rxs[i], i, rxs[i-1])
	}
	wantLit("RTL checked 2", rlit, 2)
	chromedptest.MustDo(t, ctx, chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
		return chromedp.Do(ctx, chromedptest.Send(input.DispatchMouseEvent, input.DispatchMouseEventParams{Type: input.DispatchMouseEventTypeMouseMoved, X: xs[3], Y: ltrRowY(ctx, t)}))
	}))
	_, lit = state("ltr")
	wantLit("LTR hover 4 over checked 2", lit, 4)
	chromedptest.MustDo(t, ctx, chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
		return chromedp.Do(ctx, chromedptest.Send(input.DispatchMouseEvent, input.DispatchMouseEventParams{Type: input.DispatchMouseEventTypeMouseMoved, X: 1, Y: 1}))
	}))
	chromedptest.MustDo(t, ctx, chromedp.Focus(chromedp.CSS(`#ltr-2`)), chromedp.KeyEvent(kb.ArrowRight))
	var now string
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`document.querySelector('input[name=ltr]:checked').value`, &now))
	fatalIf(t, now != "3", "ArrowRight from star 2 checked %s, want 3, the star drawn to its right", now)
	_, lit = state("ltr")
	wantLit("LTR after ArrowRight", lit, 3)
}

func ltrRowY(ctx context.Context, t *testing.T) float64 {
	t.Helper()
	var y float64
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`(() => { const r = document.querySelector('label[for=ltr-1]').getBoundingClientRect(); return r.y + r.height / 2; })()`, &y))
	return y
}

func TestSearchFocusRingOnTheInput(t *testing.T) {
	page := SearchInput(SearchInputConfig{Name: "q", ID: "find", Placeholder: "Filter"})
	css := searchInputStyle.Entry().CSSFor(theme.Default())
	srvURL := serveChromiumHTML(t, fmt.Sprintf(`<!doctype html><meta charset=utf-8>
<style>*,*::before,*::after{box-sizing:border-box}body{margin:0;padding:24px}%s
%s</style>%s`,
		theme.Default().CSSCustomProperties(), css, string(page)))
	ctx := chromiumCtx(t)
	var m map[string]any
	chromedptest.MustDo(t, ctx,
		chromedp.Navigate(srvURL), chromedp.WaitVisible(chromedp.CSS("#find")), chromedp.Click(chromedp.CSS("#find")),
		chromedptest.EvalInto(`		(() => { const input = document.getElementById('find'); const frame = input.closest('.fui-search'); const i = getComputedStyle(input); const f = getComputedStyle(frame);
		return { focused: document.activeElement === input, inputOutline: i.outlineStyle + ' ' + i.outlineWidth, inputBorder: i.borderTopStyle + ' ' + i.borderTopWidth, frameOutline: f.outlineStyle + ' ' + f.outlineWidth + ' ' + f.outlineColor, frameShadow: f.boxShadow, };
		})()`, &m),
	)
	o := m["inputOutline"].(string)
	mustContainS(t, o, "solid")
	if b := m["inputBorder"].(string); !strings.HasPrefix(b, "none") {
		t.Errorf("focused input paints its own border (%s) — the inner field must draw nothing", b)
	}
	if f := m["frameOutline"].(string); !strings.HasPrefix(f, "none") {
		t.Errorf("focused frame paints a second outline (%s) — one ring, not two", f)
	}
}

func TestSelectSharesTheFieldSurface(t *testing.T) {
	page := Select(SelectConfig{Name: "theme", Label: "Theme", Options: []SelectOption{{Value: "system", Text: "Match this device", Selected: true}}}) + TextField(TextFieldConfig{Name: "name", Label: "Workspace name", Value: "Acme"})
	css := selectStyle.Entry().CSSFor(theme.Default()) + formFieldStyle.Entry().CSSFor(theme.Default())
	srvURL := serveChromiumHTML(t, fmt.Sprintf(`<!doctype html><meta charset=utf-8>
<style>*,*::before,*::after{box-sizing:border-box}body{margin:0;padding:24px}%s
%s</style>%s`,
		theme.Default().CSSCustomProperties(), css, string(page)))
	ctx := chromiumCtx(t)
	for _, scheme := range []string{"light", "dark"} {
		var m map[string]string
		if err := chromedp.Do(ctx,
			chromedp.Navigate(srvURL), chromedp.WaitVisible(chromedp.CSS(".fui-select")),
			chromedp.Evaluate[chromedp.Void](
				`document.documentElement.setAttribute('data-color-scheme', '`+scheme+`')`),
			chromedptest.EvalInto(`(() => { const sel = getComputedStyle(document.querySelector('.fui-select')); const input = getComputedStyle(document.querySelector('.fui-input')); return {selectBg: sel.backgroundColor, inputBg: input.backgroundColor, selectBorder: sel.borderTopColor, inputBorder: input.borderTopColor}; })()`, &m),
		); err != nil {
			t.Fatalf("%s: %v", scheme, err)
		}
		fatalIf(t, m["selectBg"] == "rgba(0, 0, 0, 0)", "%s: the select still paints no background of its own", scheme)
		mustTrue(t, m["selectBg"] == m["inputBg"], "%s: select background %s != text input %s — the fields must share the surface", scheme, m["selectBg"], m["inputBg"])
		mustTrue(t, m["selectBorder"] == m["inputBorder"], "%s: select border %s != text input %s", scheme, m["selectBorder"], m["inputBorder"])
	}
}
