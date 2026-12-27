package ui_test

import (
	"strings"
	"testing"

	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/framework/headless"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/ui/theme"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

type tagMetrics struct {
	Display   string    `json:"display"`
	Coarse    bool      `json:"coarse"`
	Heights   []float64 `json:"heights"`
	LabelTops []float64 `json:"labelTops"`
	LabelBtm  []float64 `json:"labelBtm"`
	FontSizes []string  `json:"fontSizes"`
	HitW      float64   `json:"hitW"`
	HitH      float64   `json:"hitH"`
	OverflowX bool      `json:"overflowX"`
}

func assertTagMetrics(t *testing.T, name string, coarse bool, got tagMetrics) {
	t.Helper()
	if got.Display != "flex" && got.Display != "inline-flex" {
		t.Fatalf("%s: display = %q, want flex/inline-flex (sheet not applied)", name, got.Display)
	}
	if coarse && !got.Coarse {
		t.Fatalf("%s: expected (pointer: coarse) media match", name)
	}
	assertFloatsClose(t, name+" heights", got.Heights)
	assertFloatsClose(t, name+" label baselines", got.LabelBtm)
	for i := 1; i < len(got.FontSizes); i++ {
		if got.FontSizes[i] != got.FontSizes[0] {
			t.Errorf("%s: tag font sizes differ: %v", name, got.FontSizes)
			break
		}
	}
	if coarse && (got.HitW < 44 || got.HitH < 44) {
		t.Errorf("%s: dismiss touch target = %.1fx%.1f, want >= 44x44", name, got.HitW, got.HitH)
	}
	if got.OverflowX {
		t.Errorf("%s: tags cause horizontal overflow", name)
	}
}

func assertFloatsClose(t *testing.T, label string, vals []float64) {
	t.Helper()
	for i := 1; i < len(vals); i++ {
		if diff := vals[i] - vals[0]; diff > 1 || diff < -1 {
			t.Errorf("%s differ: %v", label, vals)
			return
		}
	}
}

func tagPageHead() string {
	th := theme.Default()
	var css strings.Builder
	for _, e := range registry.All() {
		css.WriteString(e.CSSFor(th))
		css.WriteString("\n")
	}
	return `<meta name="viewport" content="width=device-width, initial-scale=1">` +
		"<style>" + th.CSSCustomProperties() + "\n" + css.String() + "</style>"
}

func touchPointer() []chromedp.Action[chromedp.Void] {
	return []chromedp.Action[chromedp.Void]{
		chromedptest.Send(emulation.SetTouchEmulationEnabled, emulation.SetTouchEmulationEnabledParams{Enabled: true, MaxTouchPoints: 5}),
		chromedptest.Send(emulation.SetEmulatedMedia, emulation.SetEmulatedMediaParams{
			Features: []*emulation.MediaFeature{{Name: "pointer", Value: "coarse"}},
		}),
	}
}

func TestTagUniformHeightAndBaseline(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	head := tagPageHead()
	island := headless.Island{Endpoint: "/tags", Signal: "tags"}
	body := ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM},
		ui.Tag(ui.TagConfig{ID: "t-icon", Label: "go", Icon: ui.Icon("tag", ui.IconConfig{Size: "14"})}),
		ui.Tag(ui.TagConfig{ID: "t-link", Label: "filter: ssr", Variant: ui.StatusInfo, Href: "/?filter=ssr"}),
		ui.Tag(ui.TagConfig{ID: "t-plain", Label: "deprecated", Variant: ui.StatusWarning}),
		ui.Tag(ui.TagConfig{ID: "t-dismiss", Label: "beta", Variant: ui.StatusInfo, Dismiss: "/?dismiss=beta", Island: island}),
	)

	const geom = `(() => {
		const ids = ['t-icon', 't-link', 't-plain', 't-dismiss'];
		const els = ids.map(id => document.getElementById(id));
		const heights = els.map(el => el.getBoundingClientRect().height);
		const labels = els.map(el => el.querySelector('.fui-tag__label').getBoundingClientRect());
		const fontSizes = els.map(el => getComputedStyle(el).fontSize);
		const dismiss = document.querySelector('#t-dismiss .fui-tag__dismiss');
		const after = getComputedStyle(dismiss, '::after');
		const parsePx = v => parseFloat(v) || 0;
		return {
			display: getComputedStyle(els[0]).display,
			coarse: matchMedia('(pointer: coarse)').matches,
			heights,
			labelTops: labels.map(r => r.top),
			labelBtm: labels.map(r => r.bottom),
			fontSizes,
			hitW: Math.max(dismiss.getBoundingClientRect().width, parsePx(after.width)),
			hitH: Math.max(dismiss.getBoundingClientRect().height, parsePx(after.height)),
			overflowX: document.documentElement.scrollWidth > document.documentElement.clientWidth + 1,
		};
	})()`

	cases := []struct {
		name   string
		width  int64
		coarse bool
	}{
		{name: "desktop-fine", width: 1280, coarse: false},
		{name: "phone-coarse", width: 360, coarse: true},
		{name: "tablet-coarse", width: 1280, coarse: true},
	}
	for _, tc := range cases {
		srv := themeTestPageWithHead(t, head, `<div style="padding: 16px">`+string(body)+`</div>`)
		pre := []chromedp.Action[chromedp.Void]{chromedp.EmulateViewport(tc.width, 800), prefersScheme("light")}
		if tc.coarse {
			pre = append(pre, touchPointer()...)
		}
		ctx := moduleTestCtxURL(t, srv.URL, pre...)
		var got tagMetrics
		if err := chromedp.Do(ctx, chromedptest.EvalInto(geom, &got)); err != nil {
			t.Fatalf("%s: geometry: %v", tc.name, err)
		}
		assertTagMetrics(t, tc.name, tc.coarse, got)
	}
}

// A dismiss's touch target reaches past its chip, so on a wrapped row it must
// not cover the chip above, below or beside it: a tap there would remove the
// wrong filter.
func TestTagTouchTargetsStayApart(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	const probe = `(() => {
		const bad = [];
		const owner = (x, y, sel) => document.elementFromPoint(x, y)?.closest(sel);
		const rows = new Set();
		for (const chip of document.querySelectorAll('[data-cui-comp="ui-tag"]')) {
			const r = chip.getBoundingClientRect(), name = chip.textContent.trim();
			rows.add(Math.round(r.top));
			for (const fx of [0.05, 0.5, 0.95]) for (const fy of [0.1, 0.5, 0.9]) {
				const hit = owner(r.left + r.width * fx, r.top + r.height * fy, '[data-cui-comp="ui-tag"]');
				if (hit !== chip) bad.push(name + ' at ' + fx + ',' + fy + ' hits ' + (hit?.textContent.trim() || 'nothing'));
			}
			const x = chip.querySelector('.fui-tag__dismiss');
			if (!x) continue;
			const rtl = getComputedStyle(chip).direction === 'rtl';
			const mid = r.top + r.height / 2;
			const into = d => rtl ? r.left + d : r.right - d;
			for (const [px, py] of [[into(1), mid - 21], [into(1), mid + 21], [into(43), mid - 21], [into(43), mid + 21]])
				if (owner(px, py, '.fui-tag__dismiss') !== x) bad.push(name + ' target misses ' + Math.round(px - r.left) + ',' + Math.round(py - mid));
		}
		if (!matchMedia('(pointer: coarse)').matches) bad.push('not a coarse pointer');
		if (rows.size < 2) bad.push('the chips did not wrap');
		return bad;
	})()`
	chips := []ui.FilterChip{}
	for _, l := range []string{"Status: open", "i", "Owner: mina", "Region: us-east-1", "Plan: team", "Tag: beta", "Year: 2026"} {
		chips = append(chips, ui.FilterChip{Label: l, DismissPath: "/filters"})
	}
	links := ui.Cluster(ui.ClusterConfig{Gap: ui.GapXS},
		ui.Tag(ui.TagConfig{Label: "beta", Dismiss: "/?d=1", Island: headless.Island{Endpoint: "/tags", Signal: "tags"}}),
		ui.Tag(ui.TagConfig{Label: "filter: ssr", Href: "/?filter=ssr"}),
		ui.Tag(ui.TagConfig{Label: "deprecated"}),
	)
	column := ui.Stack(ui.StackConfig{Gap: ui.GapXS, TrimMargins: true},
		ui.Tag(ui.TagConfig{Label: "first row", Dismiss: "/?d=1", Island: headless.Island{Endpoint: "/tags", Signal: "tags"}}),
		ui.Tag(ui.TagConfig{Label: "second row", Dismiss: "/?d=2", Island: headless.Island{Endpoint: "/tags", Signal: "tags"}}),
	)
	bar := ui.FilterChipBar(ui.FilterChipBarConfig{ID: "bar", Label: "Filters", Filters: chips})
	for _, dir := range []string{"ltr", "rtl"} {
		srv := themeTestPageWithHead(t, tagPageHead(), `<div dir="`+dir+`" style="padding: 24px">`+string(bar)+string(links)+string(column)+`</div>`)
		pre := append([]chromedp.Action[chromedp.Void]{chromedp.EmulateViewport(360, 800)}, touchPointer()...)
		ctx := moduleTestCtxURL(t, srv.URL, pre...)
		var bad []string
		if err := chromedp.Do(ctx, chromedptest.EvalInto(probe, &bad)); err != nil {
			t.Fatal(err)
		}
		for _, b := range bad {
			t.Errorf("%s: %s", dir, b)
		}
	}
}
