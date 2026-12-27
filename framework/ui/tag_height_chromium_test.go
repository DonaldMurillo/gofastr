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

func TestTagUniformHeightAndBaseline(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	th := theme.Default()
	var css strings.Builder
	for _, e := range registry.All() {
		css.WriteString(e.CSSFor(th))
		css.WriteString("\n")
	}
	head := `<meta name="viewport" content="width=device-width, initial-scale=1">` +
		"<style>" + th.CSSCustomProperties() + "\n" + css.String() + "</style>"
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
			pre = append(pre,
				chromedptest.Send(emulation.SetTouchEmulationEnabled, emulation.SetTouchEmulationEnabledParams{Enabled: true, MaxTouchPoints: 5}),
				chromedptest.Send(emulation.SetEmulatedMedia, emulation.SetEmulatedMediaParams{
					Features: []*emulation.MediaFeature{{Name: "pointer", Value: "coarse"}},
				}),
			)
		}
		ctx := moduleTestCtxURL(t, srv.URL, pre...)
		var got tagMetrics
		if err := chromedp.Do(ctx, chromedptest.EvalInto(geom, &got)); err != nil {
			t.Fatalf("%s: geometry: %v", tc.name, err)
		}
		assertTagMetrics(t, tc.name, tc.coarse, got)
	}
}
