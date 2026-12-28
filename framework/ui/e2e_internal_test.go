package ui

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/runtime"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui/theme"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

func TestCardRowHoverTintsOnlyInteractiveRows(t *testing.T) {
	linked := Card(CardConfig{Variant: CardRow, Href: "/x", Heading: "LINK"}, render.Text("badge"))
	plain := Card(CardConfig{Variant: CardRow, Heading: "PLAIN"}, render.Text("badge"))
	css := cardStyle.Entry().CSSFor(theme.Default())
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, `<!doctype html><meta charset=utf-8>
<style>*,*::before,*::after{box-sizing:border-box}body{margin:0;padding:24px;display:grid;gap:8px}
%s
%s</style>%s%s`,
			theme.Default().CSSCustomProperties(), css, string(linked), string(plain))
	}))
	t.Cleanup(srv.Close)
	allocCtx, cancelAlloc := chromedp.NewExecAllocator(context.Background(),
		append(chromedp.DefaultExecAllocatorOptions[:], chromedp.WSURLReadTimeout(90*time.Second), chromedp.StartTimeout(90*time.Second), chromedp.NoSandbox)...)
	t.Cleanup(cancelAlloc)
	ctx, cancel := chromedp.NewContext(allocCtx)
	ctx, cancelTimeout := context.WithTimeout(ctx, 60*time.Second)
	t.Cleanup(cancelTimeout)
	t.Cleanup(cancel)
	const measure = `		(() => { const rows = [...document.querySelectorAll('.fui-card--row')]; const pick = t => rows.find(e => e.textContent.includes(t)); const out = {}; for (const t of ['LINK', 'PLAIN']) {
		const e = pick(t), b = e.getBoundingClientRect(); out[t] = { hover: e.matches(':hover'), bg: getComputedStyle(e).backgroundColor, cx: b.x + b.width / 2, cy: b.y + b.height / 2 }; } return out; })()`
	var row map[string]any
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL), chromedp.EmulateViewport(1280, 800),
		chromedptest.EvalInto(`(() => { const b = [...document.querySelectorAll('.fui-card--row')].find(e => e.textContent.includes('PLAIN')).getBoundingClientRect(); return {x: b.x + b.width/2, y: b.y + b.height/2}; })()`, &row),
		chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
			return chromedp.Do(ctx, chromedptest.Send(input.DispatchMouseEvent, input.DispatchMouseEventParams{Type: input.DispatchMouseEventTypeMouseMoved, X: row["x"].(float64), Y: row["y"].(float64)}))
		}),
		chromedptest.EvalInto(measure, &row),
	); err != nil {
		t.Fatal(err)
	}
	plainRow := row["PLAIN"].(map[string]any)
	fatalIf(t, !plainRow["hover"].(bool), "pointer is not over the plain row; the check measured nothing")
	failIf(t, plainRow["bg"].(string) == "rgba(0, 0, 0, 0.04)" || plainRow["bg"].(string) == "rgb(39, 39, 42)", "plain row tints on hover (%v) — the tint must be gated on .fui-card--interactive", plainRow["bg"])
	if err := chromedp.Do(ctx,
		chromedptest.EvalInto(`(() => { const b = [...document.querySelectorAll('.fui-card--row')].find(e => e.textContent.includes('LINK')).getBoundingClientRect(); return {x: b.x + b.width/2, y: b.y + b.height/2}; })()`, &row),
		chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
			return chromedp.Do(ctx, chromedptest.Send(input.DispatchMouseEvent, input.DispatchMouseEventParams{Type: input.DispatchMouseEventTypeMouseMoved, X: row["x"].(float64), Y: row["y"].(float64)}))
		}),
		chromedptest.EvalInto(measure, &row),
	); err != nil {
		t.Fatal(err)
	}
	linkedRow := row["LINK"].(map[string]any)
	fatalIf(t, !linkedRow["hover"].(bool), "pointer is not over the linked row; the check measured nothing")
	mustTrue(t, linkedRow["bg"].(string) != "rgba(0, 0, 0, 0)", "linked row lost its hover tint (bg %v)", linkedRow["bg"])
}

func chartBoundsPage(t *testing.T, markup string) context.Context {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, "<!doctype html><html><head><title>Chart bounds</title></head><body>"+markup+"</body></html>")
	}))
	t.Cleanup(server.Close)
	ctx := chromedptest.Context(t, chromedptest.Timeout(45*time.Second))
	mustNoErr(t, chromedp.Do(ctx, chromedp.Navigate(server.URL)))
	return ctx
}

func TestBarChartExtremeScaleStaysFinite(t *testing.T) {
	chromedptest.Parallel(t)
	var markup strings.Builder
	for _, value := range []float64{1.4e308, 1.5e308, math.MaxFloat64, 1e-308, math.SmallestNonzeroFloat64} {
		for _, fit := range []bool{false, true} {
			markup.WriteString(string(BarChart(BarChartConfig{Bars: []BarChartBar{{Label: "Peak", Value: value}, {Label: "Half", Value: value / 2}}, ShowAxis: true, FitHeight: fit})))
		}
	}
	ctx := chartBoundsPage(t, markup.String())
	var failures []string
	if err := chromedp.Do(ctx, chromedptest.EvalInto(`		Array.from(document.querySelectorAll('svg')).flatMap((svg, index) => { if (/\b(?:NaN|Infinity|Inf)\b/.test(svg.outerHTML)) return ['chart '+index+' contains a nonfinite value']; const bars = svg.querySelectorAll('rect');
		const height = bars[0].height.baseVal.value; if (height <= 2) return ['chart '+index+' collapsed its largest bar to '+height];
		if (index % 2 && Math.abs(height - 96) > 0.1) return ['chart '+index+' fitted bar height = '+height]; if (svg.viewBox.baseVal.height <= 0) return ['chart '+index+' has a nonpositive viewBox']; return []; })`, &failures)); err != nil {
		t.Fatal(err)
	}
	if len(failures) > 0 {
		t.Fatal(strings.Join(failures, "; "))
	}
}

func TestLineChartTinyHeightKeepsPlot(t *testing.T) {
	chromedptest.Parallel(t)
	var markup strings.Builder
	for _, height := range []int{30, 1, -7} {
		markup.WriteString(string(LineChart(LineChartConfig{
			Height: height, Labels: []string{"First", "Last"}, ShowLegend: true,
			Series: []LineSeries{{Name: "Readings", Values: []float64{2, 9}, Area: true}},
		})))
	}
	ctx := chartBoundsPage(t, markup.String())
	var failures []string
	if err := chromedp.Do(ctx, chromedptest.EvalInto(`		Array.from(document.querySelectorAll('svg')).flatMap((svg, index) => { const height = svg.viewBox.baseVal.height; return Array.from(svg.querySelectorAll('line,path,circle,text')).flatMap(node => {
		const box = node.getBBox(); return box.y < 0 || box.y + box.height > height
		? ['chart '+index+' clips '+node.tagName+' at '+box.y+' within '+height] : []; }); })`, &failures)); err != nil {
		t.Fatal(err)
	}
	if len(failures) > 0 {
		t.Fatal(strings.Join(failures, "; "))
	}
}

func TestLineChartLegendWrapsByRunes(t *testing.T) {
	chromedptest.Parallel(t)
	var markup strings.Builder
	for index, names := range [][]string{
		{"Northern region", "Southern region", "Eastern markets", "Western markets"},
		{strings.Repeat("é", 12), strings.Repeat("à", 12), strings.Repeat("ü", 12)},
	} {
		cfg := LineChartConfig{ShowLegend: true, Height: 30, Width: 360}
		if index == 1 {
			cfg.Width = 220
		}
		for _, name := range names {
			cfg.Series = append(cfg.Series, LineSeries{Name: name, Values: []float64{2, 8}})
		}
		markup.WriteString(string(LineChart(cfg)))
	}
	ctx := chartBoundsPage(t, markup.String())
	var failures []string
	if err := chromedp.Do(ctx, chromedptest.EvalInto(`		Array.from(document.querySelectorAll('svg')).flatMap((svg, index) => { const labels = Array.from(svg.querySelectorAll('.fui-line-chart__legend')); const rows = new Set(labels.map(label => label.getAttribute('y')));
		const failures = rows.size < 2 ? ['chart '+index+' did not wrap'] : []; if (index === 1 && labels[0].getAttribute('y') !== labels[1].getAttribute('y')) failures.push('UTF-8 labels were measured in bytes');
		for (const label of labels) { const box = label.getBBox();
		if (box.x < 0 || box.x + box.width > svg.viewBox.baseVal.width || box.y < 0 || box.y + box.height > svg.viewBox.baseVal.height) failures.push('chart '+index+' clips '+label.textContent); } return failures; })`, &failures)); err != nil {
		t.Fatal(err)
	}
	if len(failures) > 0 {
		t.Fatal(strings.Join(failures, "; "))
	}
}

func TestCodeBlockCopyKeepsBlankLines(t *testing.T) {
	chromedptest.Parallel(t)
	page := string(CodeBlock(CodeBlockConfig{
		ExtraAttrs: html.Attrs{"data-cb": "lines"},
		Filename:   "main.go", ShowCopy: true, LineNumbers: true,
		Lines: []render.HTML{render.Text("a := 1"), "", render.Text("b := 2")},
	})) + string(CodeBlock(CodeBlockConfig{
		ExtraAttrs: html.Attrs{"data-cb": "code"},
		Filename:   "main.go", ShowCopy: true, LineNumbers: true,
		HighlightLines: []LineRange{{From: 3}},
		Code:           "a := 1\n\nb := 2\n",
	}))
	js, err := runtime.RuntimeJS()
	mustNoErr(t, err)
	css := codeBlockStyle.Entry().CSSFor(theme.Default())
	mux := http.NewServeMux()
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		w.Write([]byte(js))
	})
	mux.HandleFunc("/__gofastr/runtime/", func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/__gofastr/runtime/"), ".js")
		w.Header().Set("Content-Type", "application/javascript")
		if src, ok := runtime.Module(name); ok {
			w.Write([]byte(src))
			return
		}
		http.NotFound(w, r)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, `<!doctype html><html><head><meta charset=utf-8><style>%s</style>`+
			`<script type="application/json" id="gofastr-behaviors">%s</script></head><body>`+
			`%s<script src="/__gofastr/runtime.js"></script></body></html>`, css, runtime.BehaviorsJSON(), page)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	ctx := chromedptest.Context(t)
	const stub = `Object.defineProperty(navigator, 'clipboard', {configurable: true, value: {writeText: function (s) {window.__copied = s; return Promise.resolve();}}}); true`
	const want = "a := 1\n\nb := 2"
	for _, name := range []string{"lines", "code"} {
		var copied, selected string
		sel := `[data-cb="` + name + `"]`
		if err := chromedp.Do(ctx,
			chromedp.Navigate(srv.URL), chromedp.WaitVisible(chromedp.CSS(sel+` [data-hui-copy] button`)), chromedp.Evaluate[chromedp.Void](stub),
			chromedp.Poll[chromedp.Void](`!!(window.__gofastr && window.__gofastr.loadedModules && window.__gofastr.loadedModules['headless-copy'])`, chromedp.WithPollingTimeout(15*time.Second)),
			chromedp.Click(chromedp.CSS(sel+` [data-hui-copy] button`)),
			chromedp.Poll[chromedp.Void](`typeof window.__copied === 'string'`, chromedp.WithPollingTimeout(5*time.Second)),
			chromedptest.EvalInto(`window.__copied`, &copied),
			chromedptest.EvalInto(`(() => { const s = getSelection(); s.removeAllRanges(); s.selectAllChildren(document.querySelector('`+sel+` pre')); return s.toString().replace(/\n+$/, ''); })()`, &selected),
		); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		mustTrue(t, copied == want, "%s: copy button wrote %q, want %q", name, copied, want)
		mustTrue(t, selected == want, "%s: selecting the block reads %q, want %q", name, selected, want)
	}
	var shot []byte
	mustNoErr(t, chromedp.Do(ctx, chromedptest.Into(&shot, chromedp.FullScreenshot(90))))
	mustNoErr(t, os.WriteFile(filepath.Join(t.ArtifactDir(), "codeblocks.png"), shot, 0o600))
}

func TestColorSchemeSubtreeOverride(t *testing.T) {
	chromedptest.Parallel(t)
	if testing.Short() {
		t.Skip("browser test disabled in short mode")
	}
	th := theme.Default()
	css := th.CSSCustomProperties() + buttonStyle.Entry().CSSFor(th)
	button := string(Button(ButtonConfig{Label: "Go", Variant: ButtonPrimary}))
	body := string(ColorScheme(SchemeDark,
		render.HTML(`<span id="dark-btn">`+button+`</span><input id="dark-input">`),
		ColorScheme(SchemeLight, render.HTML(`<span id="nested-btn">`+button+`</span>`)),
	))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, `<!doctype html><html data-color-scheme="%s"><meta charset=utf-8>
<style>%s</style><style>*{transition:none!important}</style><body>%s</body>`,
			r.URL.Query().Get("page"), css, body)
	}))
	t.Cleanup(srv.Close)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
	rgb := func(v string) string {
		var out string
		if err := chromedp.Do(ctx, chromedptest.EvalInto(fmt.Sprintf(
			`(() => { const p = document.createElement('i'); p.style.color = %q; document.body.append(p); const c = getComputedStyle(p).color; p.remove(); return c; })()`, v), &out)); err != nil {
			t.Fatal(err)
		}
		return out
	}
	probe := func(sel, prop string) string {
		var out string
		mustNoErr(t, chromedp.Do(ctx, chromedptest.EvalInto(fmt.Sprintf(`getComputedStyle(document.querySelector(%q))[%q]`, sel, prop), &out)))
		return out
	}
	wrapper := `[data-color-scheme="dark"]:not(html)`
	nested := `[data-color-scheme="light"]:not(html)`

	mustNoErr(t, chromedp.Do(ctx, chromedp.Navigate(srv.URL+"/?page=light")))
	checks := []struct{ what, got, want string }{
		{"the light page's color-scheme", probe("html", "colorScheme"), "light"},
		{"the dark band's background", probe(wrapper, "backgroundColor"), rgb(th.DarkColors["background"])},
		{"the dark band's color-scheme", probe(wrapper, "colorScheme"), "dark"},
		{"an input's color-scheme inside the dark band", probe("#dark-input", "colorScheme"), "dark"},
		{"the dark band's primary button", probe("#dark-btn .fui-button", "backgroundColor"), rgb(th.DarkColors["primary"])},
		{"the light card's background inside the dark band", probe(nested, "backgroundColor"), rgb(th.Colors.Background.Value)},
		{"the light card's primary button", probe("#nested-btn .fui-button", "backgroundColor"), rgb(th.Colors.Primary.Value)},
	}
	mustNoErr(t, chromedp.Do(ctx, chromedp.Navigate(srv.URL+"/?page=dark")))
	checks = append(checks,
		struct{ what, got, want string }{"the dark page's color-scheme", probe("html", "colorScheme"), "dark"},
		struct{ what, got, want string }{"a light card on the dark page", probe(nested, "backgroundColor"), rgb(th.Colors.Background.Value)},
		struct{ what, got, want string }{"a light card's color-scheme on the dark page", probe(nested, "colorScheme"), "light"},
	)
	for _, c := range checks {
		mustTrue(t, c.got == c.want, "%s = %q, want %q", c.what, c.got, c.want)
	}
}

func TestLightboxChevronsFlipInRTL(t *testing.T) {
	chromedptest.Parallel(t)
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	th := theme.Default()
	css := th.CSSCustomProperties() + lightboxStyle.Entry().CSSFor(th)
	slot := string((&lightboxSlot{name: "lb", label: "Viewer", navArrows: true}).Render())
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, `<!doctype html><html><meta charset=utf-8><style>%s</style><body>
<div id="ltr" dir="ltr">%s</div><div id="rtl" dir="rtl">%s</div></body>`, css, slot, slot)
	}))
	t.Cleanup(srv.Close)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
	var got map[string]string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL),
		chromedptest.EvalInto(`(() => { const tf = sel => { const el = document.querySelector(sel); return el ? getComputedStyle(el).transform : "missing"; }; return { ltrPrev: tf('#ltr .fui-lightbox__nav--prev svg'), ltrNext: tf('#ltr .fui-lightbox__nav--next svg'), rtlPrev: tf('#rtl .fui-lightbox__nav--prev svg'), rtlNext: tf('#rtl .fui-lightbox__nav--next svg'), }; })()`, &got),
	); err != nil {
		t.Fatal(err)
	}
	const mirrored = "matrix(-1, 0, 0, 1, 0, 0)"
	for _, k := range []string{"ltrPrev", "ltrNext"} {
		mustTrue(t, got[k] == "none", "%s chevron transform = %q, want none", k, got[k])
	}
	for _, k := range []string{"rtlPrev", "rtlNext"} {
		mustTrue(t, got[k] == mirrored, "%s chevron transform = %q, want %s", k, got[k], mirrored)
	}
}

func paneHostTestPage(t *testing.T, body string) *httptest.Server {
	t.Helper()
	js, err := runtime.RuntimeJS()
	mustNoErr(t, err)
	block := runtime.BehaviorsJSON()
	fatalIf(t, block == nil, "runtime.BehaviorsJSON returned nil")
	css := paneHostStyle.Entry().CSSFor(theme.Default())
	mux := http.NewServeMux()
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		w.Write([]byte(js))
	})
	mux.HandleFunc("/__gofastr/runtime/", func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/__gofastr/runtime/"), ".js")
		w.Header().Set("Content-Type", "application/javascript")
		if src, ok := runtime.Module(name); ok {
			w.Write([]byte(src))
			return
		}
		http.NotFound(w, r)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, `<!doctype html><html><head><style>%s</style>`+
			`<script type="application/json" id="gofastr-behaviors">%s</script></head><body>`+
			`%s<script src="/__gofastr/runtime.js"></script></body></html>`, css, block, body)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

const paneHostDrawerLoaded = `!!(window.__gofastr && window.__gofastr.loadedModules && window.__gofastr.loadedModules['headless-panehost'])`

func paneHostDrawerBody() render.HTML {
	return PaneHost(PaneHostConfig{
		Primary: render.Join(
			render.Tag("button", map[string]string{"id": "open", "type": "button", "data-hui-pane-open-control": "secondary"}, render.Text("Open")),
			render.Text("The list"),
		),
		Secondary: render.Join(
			render.Tag("a", map[string]string{"id": "p-first", "href": "#a"}, render.Text("first")),
			render.Tag("a", map[string]string{"id": "p-last", "href": "#b"}, render.Text("last")),
		),
	})
}

func TestPaneHostOverlayDrawerChromium(t *testing.T) {
	chromedptest.Parallel(t)
	srv := paneHostTestPage(t, string(paneHostDrawerBody()))
	ctx := chromedptest.Context(t)
	var closedScrim, modeBefore, openAttr bool
	var overflowWhileOpen, overflowAfterClose string
	var scrimWhileOpen, activeAfterTab, paneHiddenAfterBackdrop, modeAfterClose bool
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL), chromedp.Poll[chromedp.Void](paneHostDrawerLoaded, chromedp.WithPollingTimeout(15*time.Second)),
		chromedp.EmulateViewport(390, 844), chromedp.Sleep(200*time.Millisecond),
		chromedptest.EvalInto(`!document.querySelector('[data-hui-panehost]').hasAttribute('data-hui-pane-mode')`, &modeBefore),
		chromedptest.EvalInto(`(function () { var c = getComputedStyle(document.querySelector('[data-hui-panehost]'), '::before').content; return c === 'none' || c === 'normal'; })()`, &closedScrim),
		chromedp.Click(chromedp.ID(`open`)), chromedp.Sleep(200*time.Millisecond),
		chromedptest.EvalInto(`document.querySelector('[data-hui-panehost]').getAttribute('data-hui-pane-mode') === 'overlay'`, &openAttr),
		chromedptest.EvalInto(`getComputedStyle(document.documentElement).overflow`, &overflowWhileOpen),
		chromedptest.EvalInto(`(function () { var c = getComputedStyle(document.querySelector('[data-hui-panehost]'), '::before').content; return c !== 'none' && c !== 'normal'; })()`, &scrimWhileOpen),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('p-last').focus()`),
		chromedp.Evaluate[chromedp.Void](`document.dispatchEvent(new KeyboardEvent('keydown', {key: 'Tab', bubbles: true, cancelable: true}))`),
		chromedptest.EvalInto(`document.activeElement === document.getElementById('p-first')`, &activeAfterTab),
		chromedp.Evaluate[chromedp.Void](`document.dispatchEvent(new KeyboardEvent('keydown', {key: 'Escape', bubbles: true, cancelable: true}))`),
		chromedp.Sleep(150*time.Millisecond), chromedp.Click(chromedp.ID(`open`)), chromedp.Sleep(150*time.Millisecond),
		chromedp.Evaluate[chromedp.Void](`document.querySelector('[data-hui-panehost]').click()`), chromedp.Sleep(150*time.Millisecond),
		chromedptest.EvalInto(`document.querySelector('[data-hui-pane="secondary"]').hasAttribute('hidden')`, &paneHiddenAfterBackdrop),
		chromedptest.EvalInto(`!document.querySelector('[data-hui-panehost]').hasAttribute('data-hui-pane-mode')`, &modeAfterClose),
		chromedptest.EvalInto(`getComputedStyle(document.documentElement).overflow`, &overflowAfterClose),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	mustTrue(t, modeBefore, "closed phone-width host carries data-hui-pane-mode: the sheet would paint a scrim over a closed page")
	mustTrue(t, closedScrim, "closed phone-width host paints a scrim (::before content is neither none nor normal)")
	mustTrue(t, openAttr, "opening a pane under the breakpoint did not enter overlay mode")
	mustTrue(t, overflowWhileOpen == "hidden", "overlay mode did not lock scroll: documentElement.overflow=%q", overflowWhileOpen)
	mustTrue(t, scrimWhileOpen, "open drawer paints no scrim (::before content is none/normal while in overlay mode)")
	mustTrue(t, activeAfterTab, "Tab from the pane's last focusable did not wrap to its first: the drawer has no focus trap")
	mustTrue(t, paneHiddenAfterBackdrop, "a click on the host itself did not close the topmost pane")
	mustTrue(t, modeAfterClose, "closing the drawer did not clear data-hui-pane-mode")
	mustTrue(t, overflowAfterClose == "visible", "closing the drawer did not release the scroll lock: documentElement.overflow=%q", overflowAfterClose)
}

func TestPaneHostClientOpenChangesGridColumns(t *testing.T) {
	chromedptest.Parallel(t)
	srv := paneHostTestPage(t, string(paneHostDrawerBody()))
	ctx := chromedptest.Context(t)
	var before, after string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL), chromedp.Poll[chromedp.Void](paneHostDrawerLoaded, chromedp.WithPollingTimeout(15*time.Second)),
		chromedp.EmulateViewport(1280, 800), chromedp.Sleep(200*time.Millisecond),
		chromedptest.EvalInto(`getComputedStyle(document.querySelector('[data-hui-panehost]')).gridTemplateColumns`, &before), chromedp.Click(chromedp.ID(`open`)),
		chromedp.Sleep(200*time.Millisecond), chromedptest.EvalInto(`getComputedStyle(document.querySelector('[data-hui-panehost]')).gridTemplateColumns`, &after),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	mustTrue(t, len(strings.Fields(before)) == 1, "closed host should compute one grid column, got %q", before)
	mustTrue(t, len(strings.Fields(after)) == 2, "a client-side open must add the secondary column, got %q (before %q)", after, before)
	mustTrue(t, before != after, "client-side open did not change the columns: %q", after)
}

func TestPaneHostEscapeDoesNotCloseAtWideViewport(t *testing.T) {
	chromedptest.Parallel(t)
	srv := paneHostTestPage(t, string(paneHostDrawerBody()))
	ctx := chromedptest.Context(t)
	var stillOpen, noMode bool
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL), chromedp.Poll[chromedp.Void](paneHostDrawerLoaded, chromedp.WithPollingTimeout(15*time.Second)),
		chromedp.EmulateViewport(1280, 800), chromedp.Sleep(200*time.Millisecond), chromedp.Click(chromedp.ID(`open`)), chromedp.Sleep(150*time.Millisecond),
		chromedp.Evaluate[chromedp.Void](`document.dispatchEvent(new KeyboardEvent('keydown', {key: 'Escape', bubbles: true, cancelable: true}))`),
		chromedp.Sleep(300*time.Millisecond), chromedptest.EvalInto(`!document.querySelector('[data-hui-pane="secondary"]').hasAttribute('hidden')`, &stillOpen),
		chromedptest.EvalInto(`!document.querySelector('[data-hui-panehost]').hasAttribute('data-hui-pane-mode')`, &noMode),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	mustTrue(t, stillOpen, "Escape closed an inline column at desktop width: Escape is light-dismiss for the overlay drawer only")
	mustTrue(t, noMode, "desktop-width host entered overlay mode: the breakpoint or the open-state gate is wrong")
}

func TestPaneHostKeysFollowFocusedHost(t *testing.T) {
	chromedptest.Parallel(t)
	drawer := func(p string) render.HTML {
		return PaneHost(PaneHostConfig{
			Primary: render.Text("list " + p),
			Secondary: render.Join(
				render.Tag("a", map[string]string{"id": p + "-first", "href": "#" + p + "1"}, render.Text("first")),
				render.Tag("a", map[string]string{"id": p + "-last", "href": "#" + p + "2"}, render.Text("last")),
			),
			SecondaryOpen: true,
		})
	}
	srv := paneHostTestPage(t, string(render.Join(drawer("a"), drawer("b"))))
	ctx := chromedptest.Context(t)
	const hosts = `document.querySelectorAll('[data-hui-panehost]')`
	var bothOverlay, tabWrapped, aOpen, bClosed bool
	if err := chromedp.Do(ctx,
		chromedp.EmulateViewport(390, 844), chromedp.Navigate(srv.URL),
		chromedp.Poll[chromedp.Void](paneHostDrawerLoaded, chromedp.WithPollingTimeout(15*time.Second)), chromedp.Sleep(200*time.Millisecond),
		chromedptest.EvalInto(`Array.prototype.every.call(`+hosts+`, function (h) { return h.getAttribute('data-hui-pane-mode') === 'overlay'; })`, &bothOverlay),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('b-last').focus()`),
		chromedp.Evaluate[chromedp.Void](`document.dispatchEvent(new KeyboardEvent('keydown', {key: 'Tab', bubbles: true, cancelable: true}))`),
		chromedptest.EvalInto(`document.activeElement === document.getElementById('b-first')`, &tabWrapped),
		chromedp.Evaluate[chromedp.Void](`document.dispatchEvent(new KeyboardEvent('keydown', {key: 'Escape', bubbles: true, cancelable: true}))`),
		chromedp.Sleep(150*time.Millisecond), chromedptest.EvalInto(`!`+hosts+`[0].querySelector('[data-hui-pane="secondary"]').hasAttribute('hidden')`, &aOpen),
		chromedptest.EvalInto(hosts+`[1].querySelector('[data-hui-pane="secondary"]').hasAttribute('hidden')`, &bClosed),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	fatalIf(t, !bothOverlay, "both hosts should be phone drawers at 390px with their pane open")
	mustTrue(t, tabWrapped, "Tab from the second drawer's last link did not wrap to its first: focus escapes behind its scrim")
	mustTrue(t, aOpen, "Escape in the second drawer closed the first host's pane")
	mustTrue(t, bClosed, "Escape in the second drawer did not close it")
}

func TestSSROpenDrawerTakesFocus(t *testing.T) {
	chromedptest.Parallel(t)
	body := PaneHost(PaneHostConfig{
		Primary: render.Join(render.Tag("a", map[string]string{"id": "bg-nav", "href": "#nav"}, render.Text("Background nav")), render.Text("The list")),
		Secondary: render.Join(
			render.Tag("a", map[string]string{"id": "p-first", "href": "#a"}, render.Text("first")),
			render.Tag("a", map[string]string{"id": "p-last", "href": "#b"}, render.Text("last")),
		),
		SecondaryOpen: true,
	})
	srv := paneHostTestPage(t, string(body))
	ctx := chromedptest.Context(t)
	var onLoad, afterTab, afterShiftTab string
	tab := func(shift string) chromedp.Action[chromedp.Void] {
		return chromedp.Evaluate[chromedp.Void](`document.dispatchEvent(new KeyboardEvent('keydown', {key: 'Tab', shiftKey: ` + shift + `, bubbles: true, cancelable: true}))`)
	}
	if err := chromedp.Do(ctx,
		chromedp.EmulateViewport(390, 844), chromedp.Navigate(srv.URL),
		chromedp.Poll[chromedp.Void](paneHostDrawerLoaded, chromedp.WithPollingTimeout(15*time.Second)), chromedp.Sleep(200*time.Millisecond),
		chromedptest.EvalInto(`document.activeElement.id`, &onLoad), chromedp.Evaluate[chromedp.Void](`document.getElementById('bg-nav').focus()`),
		tab("false"),
		chromedptest.EvalInto(`document.activeElement.id`, &afterTab), chromedp.Evaluate[chromedp.Void](`document.activeElement.blur()`),
		tab("true"),
		chromedptest.EvalInto(`document.activeElement.id`, &afterShiftTab),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	mustTrue(t, onLoad == "p-first", "first load focus on %q, want the open drawer's first tabbable p-first", onLoad)
	mustTrue(t, afterTab == "p-first", "Tab from background nav went to %q, want p-first", afterTab)
	mustTrue(t, afterShiftTab == "p-last", "Shift+Tab from the body went to %q, want p-last", afterShiftTab)
}

func TestResizeKeepsModalFocus(t *testing.T) {
	chromedptest.Parallel(t)
	body := render.Join(
		PaneHost(PaneHostConfig{
			Primary:       render.Text("The list"),
			Secondary:     render.Join(render.Tag("a", map[string]string{"id": "p-first", "href": "#a"}, render.Text("first"))),
			SecondaryOpen: true,
		}),
		render.Tag("button", map[string]string{"id": "modal-btn", "type": "button"}, render.Text("In the modal")),
	)
	srv := paneHostTestPage(t, string(body))
	ctx := chromedptest.Context(t)
	var before, after string
	if err := chromedp.Do(ctx,
		chromedp.EmulateViewport(1280, 900), chromedp.Navigate(srv.URL),
		chromedp.Poll[chromedp.Void](paneHostDrawerLoaded, chromedp.WithPollingTimeout(15*time.Second)),
		chromedptest.EvalInto(`window.__gofastr._modalStack.push('m'); document.getElementById('modal-btn').focus(); document.activeElement.id`, &before),
		chromedp.EmulateViewport(390, 844), chromedp.Sleep(300*time.Millisecond), chromedptest.EvalInto(`document.activeElement.id`, &after),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	failIf(t, before != "modal-btn" || after != "modal-btn", "focus before %q, after the resize %q; want modal-btn both times", before, after)
}

func TestDrawerBodyTitleAlignsWithRows(t *testing.T) {
	chromedptest.Parallel(t)
	for _, compact := range []bool{false, true} {
		cfg := SidebarConfig{
			Title: "Meridian", Compact: compact, Prepend: app.NewStaticComponent(`<span id="pre">Section</span>`),
			Items:  []SidebarItem{{Label: "Overview", Href: "/app"}},
			Footer: render.HTML(`<span id="foot">Sign out</span>`),
		}
		head := string(sidebarDrawerHeader{title: cfg.Title, compact: compact, labelID: "nav-label"}.Render())
		body := string(sidebarDrawerSlot{cfg: cfg}.Render())
		css := theme.Default().CSSCustomProperties() + sidebarStyle.Entry().CSSFor(theme.Default())
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprintf(w, `<!doctype html><meta charset=utf-8><style>body{margin:0}</style><style>%s</style>`+
				`<div id="drawer" style="width:320px">%s%s</div>`, css, head, body)
		}))
		ctx := chromedptest.Context(t)
		var got map[string]float64
		err := chromedp.Do(ctx,
			chromedp.Navigate(srv.URL),
			chromedptest.EvalInto(`		(() => { const left = (el) => { const s = getComputedStyle(el); return el.getBoundingClientRect().left + parseFloat(s.paddingLeft) + parseFloat(s.borderLeftWidth); };
		const q = (s) => document.querySelector('#drawer ' + s);
		return {drawer: q('.fui-sidebar__title').parentElement.getBoundingClientRect().left, title: left(q('.fui-sidebar__title')), prepend: left(q('.fui-sidebar__prepend')), row: left(q('.fui-sidebar__link')), footer: left(q('.fui-sidebar__footer')), brand: q('.fui-sidebar__drawer-brand').getBoundingClientRect().left};
		})()`, &got),
		)
		srv.Close()
		fatalIf(t, err != nil, "compact=%v: %v", compact, err)
		fatalIf(t, got["row"] <= got["drawer"], "compact=%v: the row text starts at %.1f, not inside the drawer (%.1f); the page did not lay out", compact, got["row"], got["drawer"])
		for _, part := range []string{"title", "prepend", "footer", "brand"} {
			if d := got[part] - got["row"]; d < -0.5 || d > 0.5 {
				t.Errorf("compact=%v: %s text starts at %.1fpx, the rows' text at %.1fpx", compact, part, got[part], got["row"])
			}
		}
	}
}

// A component that queries its own width cannot take that width from its
// content. In a parent that sizes children to their content (a start-aligned
// Stack, a Cluster) RecordSummary shrank to its padding and ListDetail to
// nothing, so both ask their parent for the full width.
func TestContainerQueryRootsKeepWidth(t *testing.T) {
	th := theme.Default()
	css := th.CSSCustomProperties()
	for _, e := range registry.All() {
		css += e.CSSFor(th)
	}
	summary := RecordSummary(RecordSummaryConfig{Title: "Order 1042", Description: "Ana, 3 items"})
	detail := ListDetail(ListDetailConfig{ListLabel: "Orders", List: render.Text("one order in the list"), Detail: render.Text("the order detail")})
	edit := Button(ButtonConfig{Label: "Edit"})
	body := string(Cluster(ClusterConfig{}, summary, edit)) + string(Stack(StackConfig{Align: AlignStart}, summary, edit)) + string(Stack(StackConfig{Align: AlignStart}, detail, edit))
	for _, root := range []render.HTML{
		CommentThread(CommentThreadConfig{Label: "Comments", Comments: []Comment{{Byline: render.Text("Ana"), Body: render.Text("a comment long enough to need a line")}}}),
		Waterfall(WaterfallConfig{Label: "Request", Total: time.Second, Steps: []WaterfallStep{{Label: "SELECT orders", Dur: time.Second}}}),
		FilterRows(FilterRowsConfig{ID: "rows", FieldName: "f", OpName: "o", ValueName: "v", Legend: "Filters", FieldLabel: "Field", OpLabel: "Operator", ValueLabel: "Value",
			Fields: []SelectOption{{Value: "name", Text: "Name"}}, Operators: []SelectOption{{Value: "eq", Text: "is"}}, Rows: []FilterRow{{}}}),
		FilterToolbar(FilterToolbarConfig{Action: "/orders", Search: &FilterSearch{Name: "q", Label: "Search"}}),
	} {
		body += string(Stack(StackConfig{Align: AlignStart}, root, edit))
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, `<!doctype html><meta charset=utf-8><style>%s</style><body>%s</body>`, css, body)
	}))
	t.Cleanup(srv.Close)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
	var widths []float64
	chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL), chromedptest.EvalInto(
		`[...document.querySelectorAll('[data-cui-comp="ui-record-summary"],[data-cui-comp="ui-list-detail"],[data-cui-comp="ui-comment-thread"],[data-cui-comp="ui-waterfall"],[data-cui-comp="ui-filter-rows"],[data-cui-comp="ui-filter-toolbar"]')].map((e) => e.getBoundingClientRect().width)`, &widths))
	if len(widths) != 7 {
		t.Fatalf("found %d components, want 7", len(widths))
	}
	for i, w := range widths {
		if w < 200 {
			t.Errorf("component %d is %.0fpx wide: it collapsed to its padding", i, w)
		}
	}
}
