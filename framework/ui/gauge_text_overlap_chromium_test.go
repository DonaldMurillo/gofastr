package ui_test

import (
	"strings"
	"testing"

	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/ui/theme"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

type gaugeOverlapResult struct {
	ID         string  `json:"id"`
	HasText    bool    `json:"hasText"`
	HasReading bool    `json:"hasReading"`
	MaxDist    float64 `json:"maxDist"`
	RInner     float64 `json:"rInner"`
	ReadingGap float64 `json:"readingGap"`
	Overflow   bool    `json:"overflow"`
	StrokeCap  string  `json:"strokeCap"`
}

func assertGaugeClear(t *testing.T, width int64, res gaugeOverlapResult) {
	t.Helper()
	if res.StrokeCap != "round" {
		t.Fatalf("width %d %s: stroke-linecap = %q, want round (sheet not applied)", width, res.ID, res.StrokeCap)
	}
	if !res.HasText && !res.HasReading {
		t.Errorf("width %d %s: neither SVG text nor below-arc reading rendered", width, res.ID)
	}
	if res.HasText && res.MaxDist >= res.RInner-2 {
		t.Errorf("width %d %s: SVG text overlaps or touches arc (max corner dist %.1f >= inner radius %.1f - 2)", width, res.ID, res.MaxDist, res.RInner)
	}
	if res.HasReading && res.ReadingGap < -1 {
		t.Errorf("width %d %s: below-arc reading overlaps SVG (gap %.1fpx)", width, res.ID, res.ReadingGap)
	}
	if res.Overflow {
		t.Errorf("width %d %s: gauge overflows its container", width, res.ID)
	}
}

func TestGaugeTextNeverOverlapsArc(t *testing.T) {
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
		"<style>" + th.CSSCustomProperties() + "\n" + css.String() + "body{font-family:var(--font-body,sans-serif)}</style>"
	bands := []ui.GaugeBand{
		{From: 0, Tone: ui.GaugeSuccess},
		{From: 70, Tone: ui.GaugeWarning},
		{From: 90, Tone: ui.GaugeDanger},
	}
	body := ui.Cluster(ui.ClusterConfig{Gap: ui.GapLG, Align: ui.AlignCenter},
		ui.Gauge(ui.GaugeConfig{ID: "g-short", Label: "CPU", Value: 42, ValueText: "42%", Bands: bands}),
		ui.Gauge(ui.GaugeConfig{ID: "g-healthy", Label: "Worker pool", Value: 38, ValueText: "38% · Healthy", Bands: bands, Size: 180}),
		ui.Gauge(ui.GaugeConfig{ID: "g-elevated", Label: "Queue depth", Value: 76, ValueText: "76% · Elevated", Bands: bands, Size: 180}),
		ui.Gauge(ui.GaugeConfig{ID: "g-critical", Label: "Disk quota", Value: 94, ValueText: "94% · Critical", Bands: bands, Size: 180}),
		ui.Gauge(ui.GaugeConfig{ID: "g-long", Label: "Cluster capacity", Value: 94, ValueText: "94% · Critical disk quota threshold exceeded", Bands: bands, Size: 180}),
		ui.Gauge(ui.GaugeConfig{ID: "g-small", Label: "Small", Value: 76, ValueText: "76% · Elevated", Bands: bands, Size: 110}),
	)

	const measure = `(() => {
		const wrap = document.getElementById('wrap');
		const wrapRight = wrap.getBoundingClientRect().right;
		return Array.from(document.querySelectorAll('[data-cui-comp="ui-gauge"]')).map(el => {
			const svg = el.querySelector('svg');
			const track = svg.querySelector('.fui-gauge__track');
			const vb = svg.viewBox.baseVal;
			const s = vb.width;
			const stroke = parseFloat(track.getAttribute('stroke-width'));
			const r = s / 2 - stroke / 2 - 1;
			const cx = s / 2;
			const cy = stroke / 2 + 1 + r;
			const rInner = r - stroke / 2;
			const txt = svg.querySelector('.fui-gauge__text');
			const reading = el.querySelector('.fui-gauge__reading');
			let maxDist = 0;
			if (txt) {
				const b = txt.getBBox();
				const pts = [
					[b.x, b.y],
					[b.x + b.width, b.y],
					[b.x, b.y + b.height],
					[b.x + b.width, b.y + b.height],
				];
				for (const [px, py] of pts) {
					const dy = Math.max(0, cy - py);
					const d = Math.hypot(px - cx, dy);
					if (d > maxDist) maxDist = d;
				}
			}
			const readingGap = reading ? reading.getBoundingClientRect().top - svg.getBoundingClientRect().bottom : 0;
			const rBox = el.getBoundingClientRect();
			const overflow = rBox.right > wrapRight + 1 || (reading ? reading.scrollWidth > reading.clientWidth + 1 : false);
			return {
				id: el.id,
				hasText: !!txt,
				hasReading: !!reading,
				maxDist,
				rInner,
				readingGap,
				overflow,
				strokeCap: getComputedStyle(track).strokeLinecap,
			};
		});
	})()`

	for _, width := range []int64{240, 360, 768, 1280} {
		srv := themeTestPageWithHead(t, head, `<div id="wrap" style="padding: 16px; box-sizing: border-box; inline-size: 100%">`+string(body)+`</div>`)
		ctx := moduleTestCtxURL(t, srv.URL, chromedp.EmulateViewport(width, 900), prefersScheme("light"))
		var got []gaugeOverlapResult
		if err := chromedp.Do(ctx, chromedptest.EvalInto(measure, &got)); err != nil {
			t.Fatalf("width %d: measure: %v", width, err)
		}
		for _, res := range got {
			assertGaugeClear(t, width, res)
		}
	}
}
