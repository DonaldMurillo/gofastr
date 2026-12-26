package ui

import (
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/render"
)

func TestRecordSummaryRendersBoundedCompositionSlots(t *testing.T) {
	t.Parallel()
	h := string(RecordSummary(RecordSummaryConfig{
		Title:        "API latency regression",
		Eyebrow:      "INC-2841 · Payments",
		Description:  "Elevated latency is affecting card authorizations.",
		Status:       render.Raw(`<span>SEV-1 active</span>`),
		Highlight:    render.Raw(`<aside>Next decision at 14:30</aside>`),
		Metrics:      render.Raw(`<dl>signals</dl>`),
		Aside:        render.Raw(`<div>Bridge roster</div>`),
		Footer:       render.Raw(`<span>Commander: Mina</span>`),
		Actions:      render.Raw(`<a href="/incident">Open incident</a>`),
		Tone:         RecordSummaryToneDanger,
		HeadingLevel: 2,
		ID:           "incident-summary",
		Class:        "extra",
	}))

	for _, want := range []string{
		`data-cui-comp="ui-record-summary"`,
		`class="fui-record-summary fui-record-summary--danger extra"`,
		`id="incident-summary"`,
		`<h2 class="fui-record-summary__title"`,
		`>API latency regression</h2>`,
		`fui-record-summary__status`,
		`Next decision at 14:30`,
		`fui-record-summary__metrics`,
		`fui-record-summary__aside`,
		`Bridge roster`,
		`fui-record-summary__lead--with-support`,
		`Commander: Mina`,
		`fui-record-summary__actions`,
		`Open incident`,
	} {
		if !strings.Contains(h, want) {
			t.Errorf("RecordSummary missing %q\nhtml=%s", want, h)
		}
	}
}

func TestRecordSummaryDefaultsToH1AndNeutralTone(t *testing.T) {
	t.Parallel()
	h := string(RecordSummary(RecordSummaryConfig{Title: "Overview"}))
	if !strings.Contains(h, `<h1 class="fui-record-summary__title"`) || !strings.Contains(h, `>Overview</h1>`) {
		t.Fatalf("default heading must be h1:\n%s", h)
	}
	if classTokenPrefixPresent(h, "fui-record-summary--") {
		t.Fatalf("neutral summary must not add a tone variant:\n%s", h)
	}
}

func TestRecordSummaryCSSControlsMobileScaleAndActionWidth(t *testing.T) {
	t.Parallel()
	css := recordSummaryCSS(style.Theme{})
	for _, want := range []string{
		`[data-cui-comp="ui-record-summary"]`,
		`border: var(--stroke-thin, 1px) solid color-mix(in oklab, var(--ui-record-summary-accent,`,
		`inline-size: fit-content`,
		`grid-template-columns: minmax(0, 1fr) minmax(15rem, 0.55fr)`,
		`border-inline-start: var(--stroke-thin, 1px) solid var(--color-border, #e4e4e7)`,
		`@media (max-width: 720px)`,
		`container-type: inline-size`,
		`@container (max-width: 36rem)`,
		`overflow-wrap: anywhere`,
		`font-size: var(--ui-record-summary-title-size-mobile, var(--text-2xl, 1.5rem))`,
		`order: -1`,
	} {
		if !strings.Contains(css, want) {
			t.Errorf("RecordSummary CSS missing %q\ncss=%s", want, css)
		}
	}
	mbCSS := metricBandCSS(style.Theme{})
	if !strings.Contains(mbCSS, `@container (max-width: 32rem)`) {
		t.Errorf("MetricBand CSS missing @container (max-width: 32rem)\ncss=%s", mbCSS)
	}
	if strings.Contains(mbCSS, `container-type: inline-size`) {
		t.Errorf("MetricBand grid root must not self-contain; its grid and items must query the same container\ncss=%s", mbCSS)
	}
	// The tone tints the frame; a thick side stripe is the template tell
	// the callout and notification sheets also refuse.
	if strings.Contains(css, "4px solid") {
		t.Errorf("RecordSummary CSS must not paint a side stripe\ncss=%s", css)
	}
}

func TestRecordSummaryAsideFillsSupportColumn(t *testing.T) {
	t.Parallel()
	css := recordSummaryCSS(style.Theme{})
	want := `[data-cui-comp="ui-record-summary"] .fui-record-summary__aside {`
	idx := strings.Index(css, want)
	if idx < 0 {
		t.Fatalf("RecordSummary CSS missing aside rule:\n%s", css)
	}
	block := css[idx:]
	if end := strings.Index(block, "}"); end > 0 {
		block = block[:end]
	}
	// .fui-record-summary__support uses justify-items: start so Actions stays
	// fit-content; Aside must set inline-size: 100% so container-query children
	// like DetailList (contain: inline-size) do not collapse to 0px and overlap.
	body := block[len(want):]
	found := false
	for _, decl := range strings.Split(body, ";") {
		if strings.TrimSpace(decl) == "inline-size: 100%" {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("fui-record-summary__aside must set inline-size: 100%%:\n%s", block)
	}
}

func TestRecordSummaryRejectsInvalidConfig(t *testing.T) {
	t.Parallel()
	for name, fn := range map[string]func(){
		"missing title": func() { RecordSummary(RecordSummaryConfig{}) },
		"bad tone":      func() { RecordSummary(RecordSummaryConfig{Title: "x", Tone: "loud"}) },
		"bad heading":   func() { RecordSummary(RecordSummaryConfig{Title: "x", HeadingLevel: 7}) },
	} {
		t.Run(name, func(t *testing.T) { assertUIPanics(t, fn) })
	}
}

func TestMetricBandRendersSemanticSignals(t *testing.T) {
	t.Parallel()
	h := string(MetricBand(MetricBandConfig{
		Label: "Incident signals",
		Items: []MetricBandItem{
			{Label: "Impact", Value: "32%", Hint: "checkout requests"},
			{Label: "Started", Value: "13:42 UTC"},
			{Label: "Owner", Value: "Payments"},
		},
	}))
	for _, want := range []string{
		`data-cui-comp="ui-metric-band"`,
		`class="fui-metric-band fui-metric-band--3"`,
		`aria-label="Incident signals"`,
		`<dt class="fui-metric-band__label">Impact</dt>`,
		`<dd class="fui-metric-band__value">32%</dd>`,
		`<dd class="fui-metric-band__hint">checkout requests</dd>`,
	} {
		if !strings.Contains(h, want) {
			t.Errorf("MetricBand missing %q\nhtml=%s", want, h)
		}
	}
}

func TestMetricBandCSSIsFlatWideAndTwoColumnMobile(t *testing.T) {
	t.Parallel()
	css := metricBandCSS(style.Theme{})
	for _, want := range []string{
		`grid-template-columns: repeat(4, minmax(0, 1fr))`,
		`@media (max-width: 720px)`,
		`grid-template-columns: repeat(2, minmax(0, 1fr))`,
		`.fui-metric-band--3 .fui-metric-band__item:last-child`,
		`.fui-metric-band--5 .fui-metric-band__item:last-child`,
		`grid-column: 1 / -1`,
		`text-align: center`,
		`font-variant-numeric: tabular-nums`,
		// The phone divider between the two columns must not paint on a
		// single-item band, whose sole (odd) item spans the full width.
		`:not(.fui-metric-band--1) .fui-metric-band__item:nth-child(odd)`,
	} {
		if !strings.Contains(css, want) {
			t.Errorf("MetricBand CSS missing %q\ncss=%s", want, css)
		}
	}
}

func TestMetricBandRejectsInvalidItems(t *testing.T) {
	t.Parallel()
	tooMany := make([]MetricBandItem, 7)
	for i := range tooMany {
		tooMany[i] = MetricBandItem{Label: "x", Value: "y"}
	}
	for name, fn := range map[string]func(){
		"empty":         func() { MetricBand(MetricBandConfig{}) },
		"too many":      func() { MetricBand(MetricBandConfig{Items: tooMany}) },
		"missing label": func() { MetricBand(MetricBandConfig{Items: []MetricBandItem{{Value: "x"}}}) },
		"missing value": func() { MetricBand(MetricBandConfig{Items: []MetricBandItem{{Label: "x"}}}) },
	} {
		t.Run(name, func(t *testing.T) { assertUIPanics(t, fn) })
	}
}

func assertUIPanics(t *testing.T, fn func()) {
	t.Helper()
	defer func() {
		if recover() == nil {
			t.Fatal("expected panic")
		}
	}()
	fn()
}

func TestRecordSummaryExtraAttrsOnRoot(t *testing.T) {
	t.Parallel()
	h := RecordSummary(RecordSummaryConfig{
		Title:      "Deploy",
		ExtraAttrs: map[string]string{"data-test": "hook"},
	})
	wantRootHook(t, string(h), "article")
}

func TestMetricBandExtraAttrsOnRoot(t *testing.T) {
	t.Parallel()
	h := MetricBand(MetricBandConfig{
		Items:      []MetricBandItem{{Label: "L", Value: "V"}},
		ExtraAttrs: map[string]string{"data-test": "hook", "aria-label": "evil"},
	})
	root := string(h)[:strings.Index(string(h), ">")+1]
	if !strings.Contains(root, `data-test="hook"`) {
		t.Errorf("dl missing data-test:\n%s", root)
	}
	if strings.Contains(root, "evil") {
		t.Errorf("aria-label is owned by Label; ExtraAttrs copy must be dropped:\n%s", root)
	}
}
