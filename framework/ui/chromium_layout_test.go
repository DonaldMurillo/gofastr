//go:build chromium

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

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui/theme"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

func TestCardFooterPinsToBottomInGrid(t *testing.T) {
	page := Grid(GridConfig{Min: "12rem"},
		Card(CardConfig{Heading: "Tall", Footer: render.Text("footer")},
			html.Paragraph(html.TextConfig{}, render.Text(
				"Long body copy that wraps onto several lines so this card sets "+
					"the grid row height and the sibling cards must stretch to match it, "+
					"padding padding padding padding padding padding padding."))),
		Card(CardConfig{Heading: "Short", Description: "Config-only card.", Footer: render.Text("footer")}),
		Card(CardConfig{Heading: "Linked", Description: "Config-only linked card.", Href: "/somewhere", Footer: render.Text("footer")}),
	)
	css := layoutStyle.Entry().CSSFor(theme.Default()) + cardStyle.Entry().CSSFor(theme.Default())
	srvURL := serveChromiumHTML(t, fmt.Sprintf(`<!doctype html><meta charset=utf-8>
<style>body{margin:0}
%s</style>%s`, css, string(page)))
	ctx := chromiumCtx(t, chromedp.WindowSize(800, 600))
	var cards []map[string]float64
	chromedptest.MustDo(t, ctx,
		chromedp.Navigate(srvURL),
		chromedptest.EvalInto(`Array.from(document.querySelectorAll('[data-cui-comp="ui-card"]')).map(c => { const f = c.querySelector('.fui-card__footer'); return {top: c.getBoundingClientRect().top, gap: c.getBoundingClientRect().bottom - f.getBoundingClientRect().bottom}; })`, &cards),
	)
	fatalIf(t, len(cards) != 3, "expected 3 cards, measured %d", len(cards))
	for i, c := range cards[1:] {
		fatalIf(t, math.Abs(c["top"]-cards[0]["top"]) > 1, "card %d wrapped to another row (top %.1f vs %.1f); widen the viewport so stretch is actually exercised", i+1, c["top"], cards[0]["top"])
	}
	for i, c := range cards {
		mustTrue(t, math.Abs(c["gap"]) <= 1, "card %d: footer bottom is %.1fpx above the card bottom; footers must pin to the card edge", i, c["gap"])
	}
}

func TestCarouselDropsSlidesWhenNarrow(t *testing.T) {
	carousel := func(id string) render.HTML {
		slides := make([]CarouselSlide, 6)
		for i := range slides {
			slides[i] = CarouselSlide{Content: html.Paragraph(html.TextConfig{}, render.Text("Quote"))}
		}
		return Carousel(CarouselConfig{ID: id, Label: "Quotes", Slides: slides, VisiblePerView: 3})
	}
	page := `<div style="width:343px">` + string(carousel("phone")) + `</div>` +
		`<div style="width:560px">` + string(carousel("tablet")) + `</div>` +
		`<div style="width:1000px">` + string(carousel("desktop")) + `</div>`
	css := carouselStyle.Entry().CSSFor(theme.Default())
	srvURL := serveChromiumHTML(t, fmt.Sprintf(`<!doctype html><meta charset=utf-8>
<style>body{margin:0}
%s</style>%s`, css, page))
	ctx := chromiumCtx(t, chromedp.WindowSize(1200, 800))
	var m map[string]float64
	chromedptest.MustDo(t, ctx,
		chromedp.Navigate(srvURL),
		chromedptest.EvalInto(`		(() => { const perView = id => { const track = document.querySelector('#' + id + ' .fui-carousel__track'); const [a, b] = track.querySelectorAll('.fui-carousel__slide');
		const pitch = b.getBoundingClientRect().left - a.getBoundingClientRect().left; const gap = pitch - a.getBoundingClientRect().width; return (track.clientWidth + gap) / pitch; };
		return {phone: perView('phone'), tablet: perView('tablet'), desktop: perView('desktop')}; })()`, &m),
	)
	for _, c := range []struct {
		name string
		want float64
	}{{"phone", 1}, {"tablet", 2}, {"desktop", 3}} {
		mustTrue(t, math.Abs(m[c.name]-c.want) <= 0.05, "%s column shows %.2f slides per view, want %v", c.name, m[c.name], c.want)
	}
}

func TestCodeBlockBlankLineKeepsItsRow(t *testing.T) {
	page := render.HTML(string(CodeBlock(CodeBlockConfig{
		ExtraAttrs: html.Attrs{"data-cb": "lines"},
		Filename:   "main.go", LineNumbers: true,
		Lines: []render.HTML{render.Text("a := 1"), "", render.Text("b := 2")},
	})) + string(CodeBlock(CodeBlockConfig{
		ExtraAttrs: html.Attrs{"data-cb": "code"},
		Filename:   "main.go", LineNumbers: true,
		HighlightLines: []LineRange{{From: 3}},
		Code:           "a := 1\n\nb := 2\n",
	})))
	css := codeBlockStyle.Entry().CSSFor(theme.Default())
	srvURL := serveChromiumHTML(t, fmt.Sprintf(`<!doctype html><meta charset=utf-8>
<style>body{margin:0}</style>
<style>%s</style>%s`, css, string(page)))
	ctx := chromiumCtx(t, chromedp.WindowSize(1024, 800))
	var got map[string][]float64
	chromedptest.MustDo(t, ctx,
		chromedp.Navigate(srvURL),
		chromedptest.EvalInto(`(() => { const out = {}; for (const name of ['lines', 'code']) { const rows = document.querySelectorAll('[data-cb="' + name + '"] .fui-code-block__line'); out[name] = [...rows].map(r => r.getBoundingClientRect().height); } return out; })()`, &got),
	)
	for _, name := range []string{"lines", "code"} {
		h := got[name]
		fatalIf(t, len(h) != 3, "%s: want 3 line rows, got %d", name, len(h))
		fatalIf(t, h[0] < 8, "%s: first row is %.1fpx tall; the page did not lay out", name, h[0])
		mustTrue(t, h[1]+0.5 >= h[0], "%s: blank row is %.1fpx tall, a text row %.1fpx; its number overlaps the next", name, h[1], h[0])
	}
}

func formFramePage(wide bool) render.HTML {
	box := `class="narrow-box"`
	if wide {
		box = `class="wide-box" style="--ui-form-max: none"`
	}
	return render.HTML(`<div `+box+`>`) + formFrameDemoForm() + render.HTML(`</div>`)
}

func formFrameDemoForm() render.HTML {
	return Form(FormConfig{Action: "#", ID: "ff-demo", HideSubmit: false, SubmitLabel: "Save"},
		FormFrame(FormFrameConfig{
			Main: []render.HTML{
				TextField(TextFieldConfig{Name: "number", Label: "Number", ID: "ff-number", Value: "INV-0042"}),
				TextField(TextFieldConfig{Name: "memo", Label: "Memo", ID: "ff-memo", Placeholder: "What this invoice is for"}),
			},
			Side: []render.HTML{
				Select(SelectConfig{Name: "status", Label: "Status", ID: "ff-status", Options: []SelectOption{{Value: "open", Text: "Open"}, {Value: "paid", Text: "Paid"}}}),
			},
		}))
}

func TestFormFrameSideDropsUnderOnItsOwnWidth(t *testing.T) {
	css := formFrameStyle.Entry().CSSFor(theme.Default()) +
		formStyle.Entry().CSSFor(theme.Default()) +
		formFieldStyle.Entry().CSSFor(theme.Default()) +
		selectStyle.Entry().CSSFor(theme.Default()) +
		buttonStyle.Entry().CSSFor(theme.Default()) +
		theme.Default().CSSCustomProperties() +
		`*,*::before,*::after{box-sizing:border-box}body{margin:0;padding:16px;display:grid;gap:24px;justify-items:start}
		 .wide-box{inline-size:64rem} .narrow-box{inline-size:30rem}`
	page := string(formFramePage(true)) + string(formFramePage(false))
	probe := `		(() => { const box = c => document.querySelector('.' + c + ' [data-cui-comp="ui-form-frame"]'); const cols = f => { const main = f.querySelector('.fui-form-frame__main').getBoundingClientRect();
		const side = f.querySelector('.fui-form-frame__side').getBoundingClientRect();
		return {mainL: main.left, mainR: main.right, mainT: main.top, sideL: side.left, sideT: side.top, sideW: side.width, frameW: f.getBoundingClientRect().width}; };
		return {wide: cols(box('wide-box')), narrow: cols(box('narrow-box'))}; })()`
	srvURL := serveChromiumHTML(t, fmt.Sprintf(`<!doctype html><html><head><meta charset=utf-8><style>%s</style></head><body>%s</body></html>`, css, page))
	ctx := chromiumCtx(t, chromedp.WindowSize(1400, 900))
	var got struct {
		Wide, Narrow struct{ MainL, MainR, MainT, SideL, SideT, SideW, FrameW float64 }
	}
	chromedptest.MustDo(t, ctx, chromedp.Navigate(srvURL), chromedptest.EvalInto(probe, &got))
	w := got.Wide
	mustTrue(t, w.SideT == w.MainT, "wide frame: side top %.0f != main top %.0f — the columns are not side by side", w.SideT, w.MainT)
	mustTrue(t, w.SideL >= w.MainR, "wide frame: side starts at %.0f, before the main column ends at %.0f", w.SideL, w.MainR)
	failIf(t, w.SideW < 200 || w.SideW > 280, "wide frame: side column is %.0fpx wide, want the ~16rem rail (256px)", w.SideW)
	n := got.Narrow
	mustTrue(t, n.SideT > n.MainT, "narrow frame: side top %.0f is not below main top %.0f — the rail never dropped under", n.SideT, n.MainT)
	mustTrue(t, n.SideL <= n.MainL+1, "narrow frame: side starts at %.0f, past the main column's left edge %.0f", n.SideL, n.MainL)
	failIf(t, n.FrameW < 470 || n.FrameW > 490, "narrow frame: the frame is %.0fpx wide, want the 30rem (480px) box", n.FrameW)
	formFrameShots(t, ctx, srvURL)
}

func formFrameShots(t *testing.T, ctx context.Context, url string) {
	t.Helper()
	dir := os.Getenv("FORMFRAME_SHOT_DIR")
	if dir == "" {
		return
	}
	mustNoErr(t, os.MkdirAll(dir, 0o700))
	for _, tc := range []struct{ scheme, name string }{
		{"light", "formframe-light.png"},
		{"dark", "formframe-dark.png"},
	} {
		var buf []byte
		chromedptest.MustDo(t, ctx,
			chromedp.Evaluate[chromedp.Void](`document.documentElement.setAttribute('data-color-scheme', '`+tc.scheme+`')`),
			chromedptest.Into(&buf, chromedp.FullScreenshot(90)),
		)
		mustNoErr(t, os.WriteFile(filepath.Join(dir, tc.name), buf, 0o600))
		t.Logf("screenshot: %s", filepath.Join(dir, tc.name))
	}
}

func splitGridMinSheets(t *testing.T, full string) (attrOnly, ladderOnly string) {
	t.Helper()
	i := strings.Index(full, "@supports (width: attr(data-min")
	fatalIf(t, i < 0, "layout sheet lost its typed attr() block")
	j := i + strings.Index(full[i:], "}\n}") + len("}\n}")
	var b strings.Builder
	for _, line := range strings.SplitAfter(full, "\n") {
		if !strings.Contains(line, `.fui-grid[data-min="`) {
			b.WriteString(line)
		}
	}
	return b.String(), full[:i] + full[j:]
}

func assertGridColumns(t *testing.T, cols map[string]float64) {
	t.Helper()
	for id, n := range map[string]float64{"min12": 6, "min30": 2, "default": 4, "phone30": 1} {
		mustTrue(t, cols[id] == n, "grid %s: %v columns, want %v", id, cols[id], n)
	}
	mustTrue(t, cols["phone30Overflow"] <= 0.5, "30rem grid overflows a 375px column by %.1fpx", cols["phone30Overflow"])
}

func TestGridMinSetsColumnCount(t *testing.T) {
	grid := func(id, min string) string {
		kids := make([]render.HTML, 8)
		for i := range kids {
			kids[i] = html.Div(html.DivConfig{}, render.Text("cell"))
		}
		return string(Grid(GridConfig{Min: min, ExtraAttrs: html.Attrs{"data-grid": id}}, kids...))
	}
	body := `<div style="width:1280px">` + grid("min12", "12rem") + grid("min30", "30rem") + grid("default", "") + `</div>` +
		`<div style="width:375px">` + grid("phone30", "30rem") + `</div>`
	full := layoutStyle.Entry().CSSFor(theme.Default())
	attrOnly, ladderOnly := splitGridMinSheets(t, full)
	for _, c := range []struct{ name, css string }{{"attr", attrOnly}, {"ladder", ladderOnly}, {"both", full}} {
		t.Run(c.name, func(t *testing.T) { assertGridColumns(t, renderGridColumns(t, c.css, body)) })
	}
}

func renderGridColumns(t *testing.T, css, body string) map[string]float64 {
	t.Helper()
	url := serveChromiumHTML(t, `<!doctype html><meta charset=utf-8><style>body{margin:0}</style><style>`+css+`</style>`+body)
	ctx := chromiumCtx(t, chromedp.WindowSize(1400, 900))
	var m map[string]float64
	chromedptest.MustDo(t, ctx,
		chromedp.Navigate(url),
		chromedptest.EvalInto(`		(() => { const out = {}; for (const g of document.querySelectorAll('[data-grid]')) { const top = g.children[0].getBoundingClientRect().top;
		out[g.dataset.grid] = [...g.children].filter(k => Math.abs(k.getBoundingClientRect().top - top) < 1).length; } const phone = document.querySelector('[data-grid="phone30"]');
		out.phone30Overflow = phone.scrollWidth - phone.clientWidth; return out; })()`, &m),
	)
	return m
}

func TestHeroActionsGapSeparatesActions(t *testing.T) {
	actions := func() []render.HTML {
		return []render.HTML{LinkButton(LinkButtonConfig{Label: "Start", Href: "/start"}), Link(LinkConfig{Text: "View documentation", Href: "/docs"})}
	}
	page := render.HTML(string(Hero(HeroConfig{ExtraAttrs: html.Attrs{"data-hero": "plain"}, Title: "Plain", Actions: actions()})) + string(Hero(HeroConfig{
		ExtraAttrs: html.Attrs{"data-hero": "split"},
		Title:      "Split", Subtitle: "Copy beside media.",
		Media:   html.Div(html.DivConfig{}, render.Text("media")),
		Actions: actions(),
	})))
	css := heroStyle.Entry().CSSFor(theme.Default()) +
		buttonStyle.Entry().CSSFor(theme.Default()) +
		linkStyle.Entry().CSSFor(theme.Default())
	srvURL := serveChromiumHTML(t, fmt.Sprintf(`<!doctype html><meta charset=utf-8>
<style>body{margin:0}</style>
<style>%s</style>%s`, css, string(page)))
	ctx := chromiumCtx(t, chromedp.WindowSize(1280, 800))
	var m map[string]float64
	chromedptest.MustDo(t, ctx,
		chromedp.Navigate(srvURL),
		chromedptest.EvalInto(`		(() => { const measure = hero => { const row = document.querySelector('[data-hero="' + hero + '"] .fui-hero__actions'); const kids = [...row.children]; const a = kids[0].getBoundingClientRect();
		const b = kids[1].getBoundingClientRect(); return {boxGap: b.left - a.right, rowGap: parseFloat(getComputedStyle(row).gap) || 0, sameRow: Math.abs(a.top - b.top)}; };
		return {...measure('plain'), splitBoxGap: measure('split').boxGap, splitRowGap: measure('split').rowGap, splitSameRow: measure('split').sameRow}; })()`, &m),
	)
	for _, c := range []struct {
		name            string
		sameRow, boxGap float64
	}{{"plain", m["sameRow"], m["boxGap"]}, {"split", m["splitSameRow"], m["splitBoxGap"]}} {
		fatalIf(t, c.sameRow > 1, "%s hero: actions wrapped onto separate rows (top delta %.1fpx); widen the viewport", c.name, c.sameRow)
		mustTrue(t, c.boxGap+0.5 >= 8, "%s hero: actions sit %.1fpx apart, want at least the --spacing-md token (8px)", c.name, c.boxGap)
	}
}

func TestPlaceholderPaintsWhileSourceIsPending(t *testing.T) {
	const red = "data:image/gif;base64,R0lGODdhAgACAIABAP8AAP///ywAAAAAAgACAAACA0QCBQA7"

	html := OptimizedImage(OptimizedImageConfig{Src: "/never-arrives.png", Alt: "placeholder probe", Width: 200, Height: 200, Placeholder: red})
	css := imageStyle.Entry().CSSFor(theme.Default())
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			select {
			case <-r.Context().Done():
			case <-release:
			case <-time.After(20 * time.Second):
			}
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, `<!doctype html><meta charset=utf-8>
<style>body{margin:0;background:#fff}
%s</style>%s`, css, string(html))
	}))
	defer srv.Close()
	defer close(release) // deferred last, so it runs before srv.Close
	ctx := chromedptest.Context(t)
	var shot []byte
	var pixel string
	chromedptest.MustDo(t, ctx,
		chromedp.EmulateViewport(320, 320), chromedp.Navigate(srv.URL), chromedp.Sleep(2500*time.Millisecond),
		chromedptest.EvalInto(`		(() => { const lqip = document.querySelector('.fui-image__lqip'); const real = document.querySelector('.fui-image__img'); if (!lqip) return "NO-LQIP"; if (!real) return "NO-IMG"; const lr = lqip.getBoundingClientRect();
		const rr = real.getBoundingClientRect(); const vis = getComputedStyle(lqip); if (vis.display === "none" || vis.visibility === "hidden" || Number(vis.opacity) === 0) {
		return "HIDDEN:display=" + vis.display + ",vis=" + vis.visibility + ",op=" + vis.opacity; } if (lr.width < 10 || lr.height < 10) { return "LQIP-COLLAPSED:" + Math.round(lr.width) + "x" + Math.round(lr.height); }
		return "LQIP:" + Math.round(lr.width) + "x" + Math.round(lr.height) +
		" REAL:" + Math.round(rr.width) + "x" + Math.round(rr.height); })()`, &pixel),
		chromedptest.Into(&shot, chromedp.CaptureScreenshot()),
	)
	t.Logf("boxes: %s", pixel)
	switch {
	case pixel == "NO-LQIP":
		t.Fatal("no .fui-image__lqip element rendered — the placeholder never reached the DOM")
	case pixel == "NO-IMG":
		t.Fatal("no .fui-image__img element rendered")
	case strings.HasPrefix(pixel, "HIDDEN"):
		t.Fatalf("the placeholder is in the DOM but not painted (%s) — "+"a user on a slow connection sees nothing", pixel)
	case strings.HasPrefix(pixel, "LQIP-COLLAPSED"):
		t.Fatalf("the placeholder collapsed to its intrinsic size (%s) instead of "+"filling the reserved box — it is not standing in for the real image", pixel)
	}
	out := os.Getenv("LQIP_SHOT")
	if out == "" {
		out = "/tmp/lqip.png"
	}
	mustNoErr(t, os.WriteFile(out, shot, 0o644))
	t.Logf("screenshot written to %s (%d bytes)", out, len(shot))
}

func layoutHuntCSS() string {
	th := theme.Default()
	var b strings.Builder
	for _, s := range []string{
		layoutStyle.Entry().CSSFor(th), stickyStyle.Entry().CSSFor(th),
		aspectRatioStyle.Entry().CSSFor(th), formFrameStyle.Entry().CSSFor(th),
		contentRowStyle.Entry().CSSFor(th), containerStyle.Entry().CSSFor(th),
		sidebarStyle.Entry().CSSFor(th),
	} {
		b.WriteString(s)
		b.WriteString("\n")
	}
	return b.String()
}

func TestLayoutStickyBottomOffset(t *testing.T) {
	page := render.HTML(`<div style="height:1500px"></div>`) +
		Sticky(StickyConfig{Edge: StickyBottom, Offset: StickyOffsetLg, ID: "bar"}, render.HTML("<p>toolbar</p>")) +
		render.HTML(`<div style="height:1500px"></div>`)
	m := geometryOf(t, layoutHuntCSS(), page, `(() => { const s = getComputedStyle(document.getElementById('bar')); return {top: s.top === 'auto' ? -1 : parseFloat(s.top), bottom: s.bottom === 'auto' ? -1 : parseFloat(s.bottom)}; })()`)
	failIf(t, m["top"] != -1 || m["bottom"] != 16, "bottom Sticky with Offset lg: top=%v bottom=%v, want top auto (-1) and bottom 16px", m["top"], m["bottom"])
}

func TestLayoutFormFrameSideOnlyFullWidth(t *testing.T) {
	page := FormFrame(FormFrameConfig{ID: "ff", Side: []render.HTML{render.HTML(`<p>status</p>`)}})
	m := geometryOf(t, layoutHuntCSS(), page, `(() => ({ frame: document.getElementById('ff').getBoundingClientRect().width, side: document.querySelector('.fui-form-frame__side').getBoundingClientRect().width}))()`)
	mustTrue(t, m["side"] == m["frame"], "side-only FormFrame: side column %vpx of a %vpx frame, want the full width", m["side"], m["frame"])
}

func TestLayoutContentRowNestedLayerNotPaddedTwice(t *testing.T) {
	page := ContentRow(ContentRowConfig{Sidebar: render.HTML(`<p>nav</p>`)},
		render.HTML(`<main id="outer"><div class="layout-content" id="inner"><p>x</p></div></main>`))
	m := geometryOf(t, layoutHuntCSS(), page, `(() => ({ outer: parseFloat(getComputedStyle(document.getElementById('outer')).paddingTop), inner: parseFloat(getComputedStyle(document.getElementById('inner')).paddingTop)}))()`)
	fatalIf(t, m["outer"] == 0, "probe: main got no frame padding: %v", m)
	mustTrue(t, m["inner"] == 0, "nested layer cell padded again: main %vpx, inner .layout-content %vpx (want 0)", m["outer"], m["inner"])
}

func TestLayoutSidebarRTLMirrors(t *testing.T) {
	compact := Sidebar(SidebarConfig{Compact: true, CurrentPath: "/a/1", Items: []SidebarItem{{Label: "Group", Children: []SidebarItem{{Label: "One", Href: "/a/1"}}}}}).Render()
	labels := Sidebar(SidebarConfig{SectionLabels: true, DrawerName: "sl", Items: []SidebarItem{{Label: "Billing", Children: []SidebarItem{{Label: "Invoices", Href: "/inv"}}}}}).Render()
	page := render.HTML(`<div dir="rtl">`) + compact + labels + render.HTML(`</div>`)
	m := geometryOf(t, ":root{--color-border:#ccc}\n"+layoutHuntCSS(), page, `		(() => { const sub = document.querySelector('.fui-sidebar--compact .fui-sidebar__sublist'); const r = sub.getBoundingClientRect(); const cs = getComputedStyle(sub);
		const guideRight = /-1px 0px/.test(cs.boxShadow) || parseFloat(cs.borderRightWidth) > 0; const sum = document.querySelector('.fui-sidebar--section-labels .fui-sidebar__group:not([open]) > summary');
		const rot = getComputedStyle(sum, '::after').rotate; return {guideRight: guideRight ? 1 : 0, chevronMinus90: rot === '-90deg' ? 1 : 0, w: r.width}; })()`)
	mustTrue(t, m["guideRight"] == 1, "RTL compact sub-list draws its guide line on the left (inline end)")
	mustTrue(t, m["chevronMinus90"] != 1, "RTL closed section-label chevron rotates -90deg, pointing to the inline start")
}

func TestLayoutStickyHairlineOnlyWhenStuck(t *testing.T) {
	page := render.HTML(`<div><p>intro</p>`) +
		Sticky(StickyConfig{ID: "st"}, render.HTML("<p>bar</p>")) +
		render.HTML(`<div style="height:3000px"></div></div>`)
	m := geometryOf(t, layoutHuntCSS(), page, `(() => ({ scrolled: window.scrollY, op: parseFloat(getComputedStyle(document.getElementById('st'), '::after').opacity)}))()`)
	failIf(t, m["scrolled"] == 0 && m["op"] != 0, "unstuck top Sticky draws its stuck hairline at rest (opacity %v)", m["op"])
}

func TestLayoutContainerStartPageKeepsMeasure(t *testing.T) {
	page := render.HTML(`<div style="width:1600px">`) +
		Container(ContainerConfig{Width: ContainerPage, Start: true, ID: "c"}, render.HTML("<p>x</p>")) +
		render.HTML(`</div>`)
	m := geometryOf(t, layoutHuntCSS(), page, `		(() => { const c = document.getElementById('c'), s = getComputedStyle(c); return {content: c.getBoundingClientRect().width - parseFloat(s.paddingLeft) - parseFloat(s.paddingRight),
		rem: parseFloat(getComputedStyle(document.documentElement).fontSize)}; })()`)
	if want := 66 * m["rem"]; m["content"] != want {
		t.Errorf("Start page container content box %vpx, want the %vpx page measure", m["content"], want)
	}
}

func TestPricingBadgeKeepsPricesAligned(t *testing.T) {
	card := func(id string, featured bool) render.HTML {
		return PricingCard(PricingCardConfig{
			Name: "Team", Description: "For teams shipping fast.", Price: "$99", Period: "/mo",
			Features: []string{"One", "Two"}, CTALabel: "Choose", CTAHref: "/x",
			Featured: featured, ExtraAttrs: html.Attrs{"data-card": id},
		})
	}
	page := Grid(GridConfig{Min: "16rem"}, card("plain", false), card("featured", true))
	css := layoutStyle.Entry().CSSFor(theme.Default()) +
		pricingCardStyle.Entry().CSSFor(theme.Default()) +
		buttonStyle.Entry().CSSFor(theme.Default())
	srvURL := serveChromiumHTML(t, fmt.Sprintf(`<!doctype html><meta charset=utf-8>
<style>body{margin:0;width:800px}</style>
<style>%s</style>%s`, css, string(page)))
	ctx := chromiumCtx(t, chromedp.WindowSize(1000, 800))
	var m map[string]float64
	chromedptest.MustDo(t, ctx,
		chromedp.Navigate(srvURL),
		chromedptest.EvalInto(`		(() => { const top = (card, sel) => document.querySelector('[data-card="' + card + '"] ' + sel).getBoundingClientRect().top;
		const badge = document.querySelector('[data-card="featured"] .fui-pricing-card__badge').getBoundingClientRect();
		const name = document.querySelector('[data-card="featured"] .fui-pricing-card__name').getBoundingClientRect();
		return {plainCard: top('plain', ''), featuredCard: top('featured', ''), plainPrice: top('plain', '.fui-pricing-card__amount'), featuredPrice: top('featured', '.fui-pricing-card__amount'), plainName: top('plain', '.fui-pricing-card__name'), featuredName: name.top, badgeLeft: badge.left, nameRight: name.right, badgeW: badge.width};
		})()`, &m),
	)
	fatalIf(t, math.Abs(m["plainCard"]-m["featuredCard"]) > 1 || m["badgeW"] == 0, "cards not side by side or badge not painted: %v", m)
	if d := m["featuredPrice"] - m["plainPrice"]; math.Abs(d) > 1 {
		t.Errorf("featured price paints %.1fpx below its neighbour's; the badge must not push the card's content down", d)
	}
	if d := m["featuredName"] - m["plainName"]; math.Abs(d) > 1 {
		t.Errorf("featured name paints %.1fpx off its neighbour's", d)
	}
	mustTrue(t, m["badgeLeft"] >= m["nameRight"], "badge (left %.1f) overlaps the plan name (right %.1f)", m["badgeLeft"], m["nameRight"])
}

func TestPricingRowsAlignAcrossCards(t *testing.T) {
	card := func(id, desc string, features ...string) render.HTML {
		return PricingCard(PricingCardConfig{
			Name: "Plan", Description: desc, Price: "$29", Period: "/mo",
			Features: features, CTALabel: "Choose", CTAHref: "/x",
			ExtraAttrs: html.Attrs{"data-card": id},
		})
	}
	page := Grid(GridConfig{Min: "16rem"},
		card("short", "Short.", "One"),
		card("long", "A description long enough to wrap onto a second and maybe a third line in its column.", "One", "Two", "Three"))
	css := layoutStyle.Entry().CSSFor(theme.Default()) +
		pricingCardStyle.Entry().CSSFor(theme.Default()) +
		buttonStyle.Entry().CSSFor(theme.Default())
	m := geometryOf(t, css, page, `		(() => { const r = (card, sel) => document.querySelector('[data-card="' + card + '"] ' + sel).getBoundingClientRect(); return {cardS: r('short', '').top, cardL: r('long', '').top,
		descS: r('short', '.fui-pricing-card__desc').height, descL: r('long', '.fui-pricing-card__desc').height, priceS: r('short', '.fui-pricing-card__amount').top, priceL: r('long', '.fui-pricing-card__amount').top,
		ctaS: r('short', '.fui-pricing-card__cta').top, ctaL: r('long', '.fui-pricing-card__cta').top, featS: r('short', '.fui-pricing-card__features').top, featL: r('long', '.fui-pricing-card__features').top}; })()`)
	fatalIf(t, math.Abs(m["cardS"]-m["cardL"]) > 1 || m["descL"] <= m["descS"], "cards not side by side or the long description did not wrap: %v", m)
	for _, part := range []string{"price", "feat", "cta"} {
		if d := m[part+"L"] - m[part+"S"]; math.Abs(d) > 1 {
			t.Errorf("%s paints %.0fpx off between the cards; a row of plans shares its lines", part, d)
		}
	}
}

func TestPricingOutsideAPlanGrid(t *testing.T) {
	card := func(id string, features ...string) render.HTML {
		return PricingCard(PricingCardConfig{Name: "Plan", Price: "$29", Features: features, CTALabel: "Choose", CTAHref: "/x", ExtraAttrs: html.Attrs{"data-card": id}})
	}
	page := Grid(GridConfig{Min: "12rem"},
		render.HTML(`<div>`)+card("wrapShort", "One")+`</div>`,
		render.HTML(`<div>`)+card("wrapLong", "One", "Two", "Three", "Four", "Five")+`</div>`) +
		Grid(GridConfig{Min: "12rem"},
			card("mixPlan", "One", "Two", "Three", "Four", "Five"),
			Card(CardConfig{ExtraAttrs: html.Attrs{"data-card": "mixPlain"}}, render.HTML("<p>Plain</p>")))
	css := layoutStyle.Entry().CSSFor(theme.Default()) +
		pricingCardStyle.Entry().CSSFor(theme.Default()) +
		buttonStyle.Entry().CSSFor(theme.Default()) +
		cardStyle.Entry().CSSFor(theme.Default())
	m := geometryOf(t, css, page, `		(() => { const r = (card, sel) => document.querySelector('[data-card="' + card + '"] ' + sel).getBoundingClientRect();
		return {wrapCardS: r('wrapShort', '').bottom, wrapCtaS: r('wrapShort', '.fui-pricing-card__cta').bottom, wrapCardL: r('wrapLong', '').bottom, plainH: r('mixPlain', '').height, planH: r('mixPlan', '').height}; })()`)
	fatalIf(t, m["wrapCardL"] == 0 || m["planH"] == 0, "cards not laid out: %v", m)
	if gap := m["wrapCardS"] - m["wrapCtaS"]; gap > 40 {
		t.Errorf("a wrapped card's button ends %.0fpx above its bottom edge; it belongs at the bottom", gap)
	}
	if d := m["planH"] - m["plainH"]; d > 1 {
		t.Errorf("a plain card beside a plan is %.0fpx shorter; a mixed grid stretches every card", d)
	}
}

func TestSectionHeadStaysOnBodyWhenStretched(t *testing.T) {
	tall := html.Paragraph(html.TextConfig{}, render.Text(strings.Repeat("Long body copy that wraps onto many lines so this section sets the row height. ", 12)))
	short := func(id string) render.HTML {
		return Section(SectionConfig{ID: id, Heading: "Short", Description: "Stretched."}, html.Paragraph(html.TextConfig{}, render.Text("One line.")))
	}
	page := render.HTML(string(Grid(GridConfig{Min: "12rem"}, Section(SectionConfig{ID: "tall", Heading: "Tall", Description: "Sets the row."}, tall), short("short"))) + string(short("solo")))
	css := layoutStyle.Entry().CSSFor(theme.Default()) + sectionStyle.Entry().CSSFor(theme.Default())
	srvURL := serveChromiumHTML(t, fmt.Sprintf(`<!doctype html><meta charset=utf-8>
<style>body{margin:0}
%s</style>%s`, css, string(page)))
	ctx := chromiumCtx(t, chromedp.WindowSize(800, 600))
	var m map[string]float64
	chromedptest.MustDo(t, ctx,
		chromedp.Navigate(srvURL),
		chromedptest.EvalInto(`		(() => { const box = id => document.getElementById(id).getBoundingClientRect(); const span = id => { const s = document.getElementById(id);
		const h = s.querySelector('.fui-section__head').firstElementChild.getBoundingClientRect(); const b = s.querySelector('.fui-section__body').firstElementChild.getBoundingClientRect(); return b.top - h.top; };
		return {tallTop: box('tall').top, shortTop: box('short').top, tallH: box('tall').height, shortH: box('short').height, stretched: span('short'), solo: span('solo')}; })()`, &m),
	)
	fatalIf(t, math.Abs(m["tallTop"]-m["shortTop"]) > 1 || math.Abs(m["tallH"]-m["shortH"]) > 1, "sections not stretched in one row (tops %.1f/%.1f, heights %.1f/%.1f); widen the viewport", m["tallTop"], m["shortTop"], m["tallH"], m["shortH"])
	mustTrue(t, math.Abs(m["stretched"]-m["solo"]) <= 1, "stretched section: heading to body is %.1fpx, want %.1fpx as in an unstretched one", m["stretched"], m["solo"])
}

func TestSectionHoldsWidthAroundScroller(t *testing.T) {
	strip := `<div><div style="overflow-x:auto"><div style="display:flex;gap:16px">` +
		strings.Repeat(`<div style="flex:0 0 500px;height:40px"></div>`, 4) + `</div></div></div>`
	page := `<div style="width:600px">` +
		string(Section(SectionConfig{ID: "s", Heading: "Stories"}, render.HTML(strip))) + `</div>`
	css := sectionStyle.Entry().CSSFor(theme.Default())
	srvURL := serveChromiumHTML(t, fmt.Sprintf(`<!doctype html><meta charset=utf-8>
<style>body{margin:0}
%s</style>%s`, css, page))
	ctx := chromiumCtx(t, chromedp.WindowSize(800, 600))
	var w float64
	chromedptest.MustDo(t, ctx,
		chromedp.Navigate(srvURL), chromedptest.EvalInto(`document.querySelector('#s .fui-section__body').getBoundingClientRect().width`, &w),
	)
	mustTrue(t, math.Abs(w-600) <= 1, "section body around a scroller is %.1fpx wide, want its 600px column", w)
}

func TestSrcsetDataURICommaInBrowser(t *testing.T) {
	const gif = "data:image/gif;base64,R0lGODlhAQABAIAAAP///wAAACH5BAEAAAAALAAAAAABAAEAAAICRAEAOw=="
	page := fmt.Sprintf(`<!doctype html><meta charset=utf-8>
<img id=a srcset="%s 1x" width=1>`, gif)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, page)
	}))
	defer srv.Close()
	ctx := chromedptest.Context(t)
	var currentSrc string
	var naturalWidth int
	chromedptest.MustDo(t, ctx,
		chromedp.Navigate(srv.URL), chromedp.WaitVisible(chromedp.ID("a")), chromedptest.EvalInto(`document.getElementById('a').currentSrc`, &currentSrc),
		chromedptest.EvalInto(`document.getElementById('a').naturalWidth`, &naturalWidth),
	)
	fatalIf(t, currentSrc != gif, "browser split the candidate at the data URI's comma:\n got  %q\n want %q", currentSrc, gif)
	fatalIf(t, naturalWidth != 1, "selected candidate did not decode as an image (naturalWidth=%d, currentSrc=%q)", naturalWidth, currentSrc)
}

func TestSrcsetDataURIPayloadIsNotASecondCandidate(t *testing.T) {
	const smuggle = "data:image/gif;base64,https://evil.example/tracker.png"
	page := fmt.Sprintf(`<!doctype html><meta charset=utf-8>
<img id=a srcset="%s 10w" sizes="10px" width=1>`, smuggle)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, page)
	}))
	defer srv.Close()
	ctx := chromedptest.Context(t)
	var currentSrc string
	chromedptest.MustDo(t, ctx,
		chromedp.Navigate(srv.URL), chromedp.WaitReady(chromedp.ID("a")), chromedptest.EvalInto(`document.getElementById('a').currentSrc`, &currentSrc),
	)
	fatalIf(t, currentSrc != smuggle, "comma split the candidate — the payload became its own source:\n got  %q\n want %q", currentSrc, smuggle)
}

func geometryOf(t *testing.T, css string, page render.HTML, probe string) map[string]float64 {
	t.Helper()
	srvURL := serveChromiumHTML(t, fmt.Sprintf(`<!doctype html><meta charset=utf-8>
<style>*,*::before,*::after{box-sizing:border-box}body{margin:0;width:900px}</style>
<style>%s</style>%s`, css, string(page)))
	ctx := chromiumCtx(t, chromedp.WindowSize(1000, 800))
	var m map[string]float64
	chromedptest.MustDo(t, ctx, chromedp.Navigate(srvURL), chromedptest.EvalInto(probe, &m))
	return m
}

func TestProgressStepsConnectorsMeetMarkers(t *testing.T) {
	page := ProgressSteps(ProgressStepsConfig{Label: "Onboarding", Steps: []ProgressStep{{Label: "One", Status: ProgressStepComplete}, {Label: "Two", Status: ProgressStepCurrent}, {Label: "Three"}}})
	m := geometryOf(t, progressStepsStyle.Entry().CSSFor(theme.Default()), page, `		(() => { const items = document.querySelectorAll('.fui-progress-steps__item'); const marker = i => items[i].querySelector('.fui-progress-steps__marker').getBoundingClientRect();
		const line = getComputedStyle(items[1], '::before'); const box = items[1].getBoundingClientRect(); const tint = i => getComputedStyle(items[i], '::before').backgroundColor;
		return {intoCurrentIsUpcoming: tint(1) === tint(2) ? 1 : 0, prevMarkerRight: marker(0).right, markerLeft: marker(1).left, lineLeft: box.left + parseFloat(line.left), lineRight: box.right - parseFloat(line.right),
		lineH: parseFloat(line.height)}; })()`)
	fatalIf(t, m["lineH"] == 0 || m["markerLeft"] <= m["prevMarkerRight"], "connector or markers not painted: %v", m)
	mustTrue(t, m["lineLeft"] <= m["prevMarkerRight"]+1, "connector starts %.0fpx past the previous marker; it must reach it", m["lineLeft"]-m["prevMarkerRight"])
	mustTrue(t, m["lineRight"] >= m["markerLeft"]-1, "connector stops %.0fpx short of its marker", m["markerLeft"]-m["lineRight"])
	mustTrue(t, m["intoCurrentIsUpcoming"] != 1, "the line into the upcoming step is tinted like the line into the current one")
}

func TestProgressStepsConnectorsInRTL(t *testing.T) {
	page := render.HTML(`<div dir="rtl">`) + ProgressSteps(ProgressStepsConfig{Label: "Onboarding", Steps: []ProgressStep{{Label: "One", Status: ProgressStepComplete}, {Label: "Two", Status: ProgressStepCurrent}, {Label: "Three"}}}) + `</div>`
	m := geometryOf(t, progressStepsStyle.Entry().CSSFor(theme.Default()), page, `		(() => { const items = document.querySelectorAll('.fui-progress-steps__item'); const marker = i => items[i].querySelector('.fui-progress-steps__marker').getBoundingClientRect();
		const line = getComputedStyle(items[1], '::before'); const box = items[1].getBoundingClientRect(); const list = items[0].parentElement.getBoundingClientRect();
		return {prevMarkerLeft: marker(0).left, ownMarkerRight: marker(1).right, listLeft: list.left, lineLeft: box.left + parseFloat(line.left), lineRight: box.right - parseFloat(line.right)}; })()`)
	fatalIf(t, m["ownMarkerRight"] >= m["prevMarkerLeft"], "steps not laid out right to left: %v", m)
	failIf(t, m["lineRight"] < m["prevMarkerLeft"]-1 || m["lineLeft"] > m["ownMarkerRight"]+1, "connector [%.0f, %.0f] does not join markers at %.0f and %.0f", m["lineLeft"], m["lineRight"], m["ownMarkerRight"], m["prevMarkerLeft"])
	mustTrue(t, m["lineLeft"] >= m["listLeft"]-1, "connector starts %.0fpx outside the list", m["listLeft"]-m["lineLeft"])
}

func TestAvatarGroupOverlapsAQuarter(t *testing.T) {
	people := []AvatarConfig{{Name: "Ada Lovelace"}, {Name: "Grace Hopper"}, {Name: "Alan Turing"}}
	var page render.HTML
	for _, sz := range []AvatarSize{AvatarSm, AvatarMd, AvatarLg, AvatarXl} {
		page += render.HTML(`<div data-size="`+string(sz)+`">`) +
			AvatarGroup(AvatarGroupConfig{Avatars: people, Size: sz}) + `</div>`
	}
	css := avatarStyle.Entry().CSSFor(theme.Default()) + avatarGroupStyle.Entry().CSSFor(theme.Default())
	m := geometryOf(t, css, page, `		(() => { const out = {}; for (const wrap of document.querySelectorAll('[data-size]')) { const kids = wrap.querySelectorAll('.fui-avatar'); const a = kids[0].getBoundingClientRect(), b = kids[1].getBoundingClientRect();
		out[wrap.dataset.size || 'md'] = a.width ? (a.right - b.left) / a.width : 0; } return out; })()`)
	fatalIf(t, len(m) != 4, "measured %d sizes, want 4: %v", len(m), m)
	for size, frac := range m {
		failIf(t, frac < 0.2 || frac > 0.35, "size %s: avatars overlap %.0f%% of their width, want about 25%%", size, frac*100)
	}
}

func TestCarouselCardsShareAHeight(t *testing.T) {
	quote := func(text string) CarouselSlide {
		return CarouselSlide{Label: text, Content: Card(CardConfig{}, render.HTML("<p>"+text+"</p>"))}
	}
	page := Carousel(CarouselConfig{Label: "Stories", VisiblePerView: 3, Slides: []CarouselSlide{
		quote("Short."),
		quote("A much longer quote that wraps onto several lines in a third of the page."),
		quote("Medium length, two lines maybe."),
	}})
	css := carouselStyle.Entry().CSSFor(theme.Default()) + cardStyle.Entry().CSSFor(theme.Default())
	m := geometryOf(t, css, page, `		(() => { const cards = [...document.querySelectorAll('.fui-carousel__slide > *')].map(c => c.getBoundingClientRect());
		return {n: cards.length, short: cards[0].height, long: cards[1].height, top0: cards[0].top, top1: cards[1].top}; })()`)
	fatalIf(t, m["n"] != 3 || m["top0"] != m["top1"], "cards not laid out in one row: %v", m)
	mustTrue(t, m["long"]-m["short"] <= 1, "short card is %.0fpx shorter than its neighbour; cards in a row share a height", m["long"]-m["short"])
}

func TestCarouselCaptionHugsImage(t *testing.T) {
	figure := CarouselSlide{Label: "Photo", Content: render.HTML(`<div data-img style="block-size:120px"></div><p data-cap style="margin:0">Caption</p>`)}
	tall := CarouselSlide{Label: "Tall", Content: render.HTML(`<div style="block-size:400px"></div>`)}
	page := Carousel(CarouselConfig{Label: "Photos", VisiblePerView: 2, NoArrows: true, Slides: []CarouselSlide{figure, tall}})
	m := geometryOf(t, carouselStyle.Entry().CSSFor(theme.Default()), page, `(() => ({ img: document.querySelector('[data-img]').getBoundingClientRect().bottom, cap: document.querySelector('[data-cap]').getBoundingClientRect().top}))()`)
	fatalIf(t, m["img"] == 0, "slide not laid out: %v", m)
	if gap := m["cap"] - m["img"]; gap > 1 {
		t.Errorf("caption starts %.0fpx below its image; a slide's children stack from the top", gap)
	}
}

func TestCarouselShowsInAFlexRow(t *testing.T) {
	page := Cluster(ClusterConfig{}, Carousel(CarouselConfig{Label: "Row", NoArrows: true, Slides: []CarouselSlide{{Label: "One", Content: render.HTML("<p>One</p>")}, {Label: "Two", Content: render.HTML("<p>Two</p>")}}}))
	css := layoutStyle.Entry().CSSFor(theme.Default()) + carouselStyle.Entry().CSSFor(theme.Default())
	m := geometryOf(t, css, page, `(() => ({ w: document.querySelector('.fui-carousel').getBoundingClientRect().width, row: document.querySelector('.fui-cluster').getBoundingClientRect().width}))()`)
	fatalIf(t, m["row"] < 800, "row not laid out: %v", m)
	mustTrue(t, m["w"] >= m["row"]/2, "carousel is %.0fpx wide in a %.0fpx row; it must fill the row", m["w"], m["row"])
}

func TestCarouselPhoneSlideIsFullWidth(t *testing.T) {
	page := render.HTML(`<div data-col style="inline-size:320px">`) + Carousel(CarouselConfig{Label: "Phone", Slides: []CarouselSlide{{Label: "One", Content: render.HTML("<p>One</p>")}, {Label: "Two", Content: render.HTML("<p>Two</p>")}}}) + `</div>`
	m := geometryOf(t, carouselStyle.Entry().CSSFor(theme.Default()), page, `		(() => ({ slide: document.querySelector('.fui-carousel__slide').getBoundingClientRect().width, col: document.querySelector('[data-col]').getBoundingClientRect().width,
		dots: document.querySelectorAll('.fui-carousel__dot').length, arrows: [...document.querySelectorAll('.fui-carousel__prev, .fui-carousel__next')].filter(a => a.getBoundingClientRect().width > 0).length}))()`)
	fatalIf(t, m["col"] != 320 || m["dots"] < 2, "column or dots not laid out: %v", m)
	mustTrue(t, m["slide"] >= m["col"]-1, "a slide is %.0fpx wide in a %.0fpx phone column; arrows must not take the width", m["slide"], m["col"])
	mustTrue(t, m["arrows"] == 0, "%.0f arrows still paint over a phone-width slide", m["arrows"])
}

func TestCarouselArrowsSitInAGutter(t *testing.T) {
	slides := []CarouselSlide{{Label: "One", Content: render.HTML("<p>One</p>")}, {Label: "Two", Content: render.HTML("<p>Two</p>")}}
	css := carouselStyle.Entry().CSSFor(theme.Default())
	m := geometryOf(t, css, Carousel(CarouselConfig{Label: "Wide", Slides: slides}), `		(() => { const r = s => document.querySelector(s).getBoundingClientRect(); return {prev: r('.fui-carousel__prev').right, next: r('.fui-carousel__next').left,
		start: r('.fui-carousel__track').left, end: r('.fui-carousel__track').right}; })()`)
	fatalIf(t, m["end"] == 0, "track not laid out: %v", m)
	failIf(t, m["prev"] > m["start"] || m["next"] < m["end"], "arrows overlap the track: prev ends %.0f, track %.0f to %.0f, next starts %.0f", m["prev"], m["start"], m["end"], m["next"])
	bare := geometryOf(t, css, Carousel(CarouselConfig{Label: "Bare", NoArrows: true, Slides: slides}), `(() => ({ track: document.querySelector('.fui-carousel__track').getBoundingClientRect().width, root: document.querySelector('.fui-carousel').getBoundingClientRect().width}))()`)
	mustTrue(t, bare["track"] >= bare["root"]-1, "without arrows the track is %.0fpx of %.0fpx; it keeps the width", bare["track"], bare["root"])
}

func TestRatingColorFromAncestor(t *testing.T) {
	css := ratingDisplayStyle.Entry().CSSFor(theme.Default())
	probe := `(() => { const [r, g, b] = getComputedStyle(document.querySelector('.fui-rating-display__glyph.is-on')).color.match(/\d+/g).map(Number); return {r, g, b}; })()`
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
		page := render.HTML(tc.wrap) + Rating(RatingDisplayConfig{Value: 4, Shape: tc.shape}) + "</div>"
		m := geometryOf(t, css, page, probe)
		failIf(t, m["r"] != tc.r || m["g"] != tc.g || m["b"] != tc.b, "%s %q: filled glyph is rgb(%v, %v, %v), want rgb(%v, %v, %v)", tc.wrap, tc.shape, m["r"], m["g"], m["b"], tc.r, tc.g, tc.b)
	}
}

func TestCarouselHiddenDotTakesNoSpace(t *testing.T) {
	page := Carousel(CarouselConfig{Label: "Dots", Slides: []CarouselSlide{{Label: "One", Content: render.HTML("<p>One</p>")}, {Label: "Two", Content: render.HTML("<p>Two</p>")}}})
	m := geometryOf(t, carouselStyle.Entry().CSSFor(theme.Default()), page, `(() => { const dots = document.querySelectorAll('.fui-carousel__dot'); dots[1].hidden = true; return {n: dots.length, shown: dots[0].getBoundingClientRect().width, hidden: dots[1].getBoundingClientRect().width}; })()`)
	fatalIf(t, m["n"] != 2 || m["shown"] == 0, "dots not laid out: %v", m)
	mustTrue(t, m["hidden"] == 0, "a hidden dot is %.0fpx wide; it must not show", m["hidden"])
}

func TestInlineLinkIsUnderlined(t *testing.T) {
	page := render.HTML("<p>Read ") + Link(LinkConfig{Text: "the guide", Href: "/guide"}) +
		" or " + Link(LinkConfig{Text: "edit", Href: "/edit", Variant: LinkAction}) +
		" or " + Link(LinkConfig{Text: "see all", Href: "/all", Variant: LinkMuted}) + ".</p>"
	m := geometryOf(t, linkStyle.Entry().CSSFor(theme.Default()), page, `		(() => { const line = a => getComputedStyle(a).textDecorationLine === 'underline' ? 1 : 0; const [inline, action, muted] = document.querySelectorAll('a');
		return {inline: line(inline), action: line(action), muted: line(muted)}; })()`)
	mustTrue(t, m["inline"] == 1, "an inline link in prose is not underlined; colour alone no longer tells it from the text")
	failIf(t, m["action"] != 0 || m["muted"] != 0, "action %v / muted %v link underlined at rest", m["action"], m["muted"])
}

func TestInputGroupAddonsPadInRTL(t *testing.T) {
	group := InputGroup(InputGroupConfig{Prepend: render.Text("$"), Input: render.HTML(`<input>`), Append: render.Text("USD")})
	probe := `		(() => { const g = document.querySelector('.fui-input-group').getBoundingClientRect(); const text = el => { const r = document.createRange(); r.selectNodeContents(el); return r.getBoundingClientRect(); };
		const pre = text(document.querySelector('.fui-input-group__prepend')); const app = text(document.querySelector('.fui-input-group__append')); const rtl = document.dir === 'rtl';
		return {pre: rtl ? g.right - pre.right : pre.left - g.left, app: rtl ? app.left - g.left : g.right - app.right}; })()`
	css := inputGroupStyle.Entry().CSSFor(theme.Default())
	for _, dir := range []string{"ltr", "rtl"} {
		page := render.HTML(`<script>document.dir="`+dir+`"</script><div style="inline-size:320px">`) + group + "</div>"
		m := geometryOf(t, css, page, probe)
		failIf(t, m["pre"] < 8 || m["app"] < 8, "%s: addon text sits %.0fpx and %.0fpx from the border, want at least 8px", dir, m["pre"], m["app"])
	}
}

func TestPricingHeadKeepsNameOnCopy(t *testing.T) {
	card := func(desc string, featured bool) render.HTML {
		return PricingCard(PricingCardConfig{Name: "Team", Description: desc, Price: "$9", Period: "/mo",
			Features: []string{"One"}, CTALabel: "Choose", CTAHref: "/x", Featured: featured})
	}
	page := Grid(GridConfig{Min: "14rem"}, card("For side projects.", false),
		card("For teams that ship every day and need every seat, every audit log and every support channel they can get.", true),
		card("For larger orgs.", false))
	css := layoutStyle.Entry().CSSFor(theme.Default()) + pricingCardStyle.Entry().CSSFor(theme.Default())
	m := geometryOf(t, css, page, `		(() => { const c = document.querySelector('[data-cui-comp="ui-pricing-card"]'); return {name: c.querySelector('.fui-pricing-card__name').getBoundingClientRect().bottom,
		desc: c.querySelector('.fui-pricing-card__desc').getBoundingClientRect().top}; })()`)
	fatalIf(t, m["name"] == 0, "plan not laid out: %v", m)
	if gap := m["desc"] - m["name"]; gap > 8 {
		t.Errorf("a plain plan's description starts %.0fpx below its name; the head keeps them together", gap)
	}
}

func TestPricingCardStretchesInARow(t *testing.T) {
	card := func(features ...string) render.HTML {
		return PricingCard(PricingCardConfig{Name: "Team", Price: "$9", Period: "/mo", Features: features, CTALabel: "Choose", CTAHref: "/x"})
	}
	page := Cluster(ClusterConfig{Align: AlignStretch, NoWrap: true}, card("One"), card("One", "Two", "Three", "Four", "Five", "Six"))
	css := layoutStyle.Entry().CSSFor(theme.Default()) + pricingCardStyle.Entry().CSSFor(theme.Default())
	m := geometryOf(t, css, page, `		(() => { const [a, b] = document.querySelectorAll('[data-cui-comp="ui-pricing-card"]'); const cta = c => c.querySelector('.fui-pricing-card__cta').getBoundingClientRect().bottom;
		return {ah: a.getBoundingClientRect().height, bh: b.getBoundingClientRect().height, actA: cta(a), actB: cta(b)}; })()`)
	fatalIf(t, m["bh"] == 0, "plans not laid out: %v", m)
	if d := m["bh"] - m["ah"]; d > 1 || d < -1 {
		t.Errorf("short plan is %.0fpx tall beside a %.0fpx one; a stretched row grows it", m["ah"], m["bh"])
	}
	if d := m["actB"] - m["actA"]; d > 1 || d < -1 {
		t.Errorf("buttons end %.0fpx apart; both sit on the card's bottom line", d)
	}
}

func TestSectionSpansStartAlignedStack(t *testing.T) {
	cell := `<div style="height:20px"></div>`
	page := Stack(StackConfig{Align: AlignStart},
		Section(SectionConfig{Heading: "Plans"}, Grid(GridConfig{Min: "12rem"}, render.HTML(cell), render.HTML(cell), render.HTML(cell))))
	css := layoutStyle.Entry().CSSFor(theme.Default()) + sectionStyle.Entry().CSSFor(theme.Default())
	m := geometryOf(t, css, page, `		(() => { const s = document.querySelector('[data-cui-comp="ui-section"]').getBoundingClientRect(); const tops = new Set([...document.querySelectorAll('.fui-grid > div')].map(c => c.getBoundingClientRect().top));
		return {w: s.width, rows: tops.size}; })()`)
	fatalIf(t, m["w"] == 0, "section not laid out: %v", m)
	mustTrue(t, m["rows"] == 1, "three 12rem cells in a 900px band take %.0f rows, want 1", m["rows"])
}

func TestSectionBodyHoldsCodeBlock(t *testing.T) {
	code := CodeBlock(CodeBlockConfig{Code: strings.Repeat("handler := framework.Handler(", 4) + "nil)"})
	page := render.HTML(`<div style="width:300px">`) +
		Section(SectionConfig{Heading: "Install"}, Grid(GridConfig{}, Stack(StackConfig{}, code))) + render.HTML(`</div>`)
	css := layoutStyle.Entry().CSSFor(theme.Default()) + sectionStyle.Entry().CSSFor(theme.Default()) +
		codeBlockStyle.Entry().CSSFor(theme.Default())
	m := geometryOf(t, css, page, `({w: document.querySelector('[data-cui-comp="ui-code-block"]').getBoundingClientRect().width, page: document.documentElement.scrollWidth})`)
	failIf(t, m["w"] == 0 || m["w"] > 300.5, "code block in a 300px section is %.0fpx wide; the section body's column must hold it", m["w"])
}

func TestCardHeaderClearsFooter(t *testing.T) {
	page := Card(CardConfig{Heading: "Plan", Description: "Billed monthly.", Footer: render.HTML("<p>Footer</p>")})
	m := geometryOf(t, cardStyle.Entry().CSSFor(theme.Default()), page, `(() => ({ desc: document.querySelector('.fui-card__description').getBoundingClientRect().bottom, foot: document.querySelector('.fui-card__footer').getBoundingClientRect().top}))()`)
	fatalIf(t, m["foot"] == 0, "footer not laid out: %v", m)
	if gap := m["foot"] - m["desc"]; gap < 16 {
		t.Errorf("footer starts %.0fpx under the description; the header keeps its bottom padding", gap)
	}
}

func TestSegmentedKeepsItsWidth(t *testing.T) {
	page := Stack(StackConfig{}, SegmentedControl(SegmentedControlConfig{Name: "billing", Label: "Billing", Selected: "m",
		Options: []SegmentedOption{{Label: "Monthly", Value: "m"}, {Label: "Annual", Value: "a"}}}))
	css := layoutStyle.Entry().CSSFor(theme.Default()) + segmentedStyle.Entry().CSSFor(theme.Default())
	m := geometryOf(t, css, page, `(() => ({ w: document.querySelector('[data-cui-comp~="ui-segmented"]').getBoundingClientRect().width, col: document.querySelector('.fui-stack').getBoundingClientRect().width}))()`)
	fatalIf(t, m["col"] < 800 || m["w"] == 0, "column or control not laid out: %v", m)
	mustTrue(t, m["w"] <= m["col"]/2, "a two-option control is %.0fpx wide in a %.0fpx column; it must keep its own width", m["w"], m["col"])
}

func TestSparklineStrokeHoldsWhenStretched(t *testing.T) {
	page := render.HTML(`<div style="width:470px">`) +
		Sparkline(SparklineConfig{Values: []float64{4, 2, 6, 3, 5}, FullWidth: true, Height: 96}) + `</div>`
	m := geometryOf(t, sparklineStyle.Entry().CSSFor(theme.Default()), page, `		(() => { const svg = document.querySelector('svg.fui-sparkline'); const line = svg.querySelector('.fui-sparkline__line'); const vb = svg.viewBox.baseVal; return {w: svg.getBoundingClientRect().width, vbw: vb.width,
		nonScaling: getComputedStyle(line).vectorEffect === 'non-scaling-stroke' ? 1 : 0}; })()`)
	fatalIf(t, m["w"] < 2*m["vbw"], "sparkline not stretched, nothing to prove: %v", m)
	mustTrue(t, m["nonScaling"] == 1, "a %.0fpx sparkline over a %.0f-wide viewBox scales its stroke with it", m["w"], m["vbw"])
}

func TestImageStaysInsideANarrowRow(t *testing.T) {
	page := render.HTML(`<div data-row style="inline-size:300px;display:flex">`) + OptimizedImage(OptimizedImageConfig{Src: "/wide.png", Alt: "Wide", Width: 1200, Height: 600}) + `</div>`
	css := imageStyle.Entry().CSSFor(theme.Default()) + `.fui-image{flex:none}`
	m := geometryOf(t, css, page, `(() => ({ row: document.querySelector('[data-row]').getBoundingClientRect().width, img: document.querySelector('.fui-image').getBoundingClientRect().width, page: document.querySelector('[data-row]').scrollWidth}))()`)
	fatalIf(t, m["row"] != 300 || m["img"] == 0, "row or image not laid out: %v", m)
	mustTrue(t, m["img"] <= 300 && m["page"] <= 300, "a 1200px image is %.0fpx wide in a 300px row that scrolls to %.0fpx", m["img"], m["page"])
}

// The alignment, checklist, caption and opening-heading rules lose to the
// element rules above them if their specificity drops, which only a browser
// shows.
func TestMarkdownProseRulesWin(t *testing.T) {
	page := Markdown(MarkdownConfig{Source: "| a | b | c |\n|---|:-:|--:|\n| 1 | 2 | 3 |\n"}) +
		MarkdownHTML(MarkdownConfig{Continues: true}, `<h2>After a card</h2><ul class="fui-markdown__checks"><li><label><input type="checkbox" disabled> bake</label></li></ul><figure><img alt=""><figcaption>A loaf</figcaption></figure>`)
	css := markdownStyle.Entry().CSSFor(theme.Default())
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, "<!doctype html><meta charset=utf-8><style>%s</style>%s", css, page)
	}))
	defer srv.Close()

	allocCtx, cancelAlloc := chromedp.NewExecAllocator(context.Background(), append(chromedp.DefaultExecAllocatorOptions[:],
		chromedp.WSURLReadTimeout(90*time.Second), chromedp.StartTimeout(90*time.Second), chromedp.NoSandbox)...)
	defer cancelAlloc()
	ctx, cancel := chromedp.NewContext(allocCtx)
	defer cancel()
	ctx, cancelTimeout := context.WithTimeout(ctx, 60*time.Second)
	defer cancelTimeout()

	var got map[string]string
	if err := chromedp.Do(ctx, chromedp.Navigate(srv.URL), chromedptest.EvalInto(`(() => {
		const s = (q, p) => getComputedStyle(document.querySelector(q))[p];
		return {
			middle: s('td:nth-child(2)', 'textAlign'), last: s('td:nth-child(3)', 'textAlign'),
			bullets: s('.fui-markdown__checks', 'listStyleType'), figure: s('figure', 'marginInlineStart'),
			heading: String(parseFloat(s('h2', 'marginBlockStart')) > 0),
		};
	})()`, &got)); err != nil {
		t.Fatal(err)
	}
	for k, want := range map[string]string{"middle": "center", "last": "right", "bullets": "none", "figure": "0px", "heading": "true"} {
		if got[k] != want {
			t.Errorf("%s = %q, want %q", k, got[k], want)
		}
	}
}
