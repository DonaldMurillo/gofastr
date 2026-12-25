package ui

import (
	"context"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/i18nui"
)

// GaugeTone names the theme color the value arc takes.
type GaugeTone string

const (
	GaugePrimary GaugeTone = "primary"
	GaugeInfo    GaugeTone = "info"
	GaugeSuccess GaugeTone = "success"
	GaugeWarning GaugeTone = "warning"
	GaugeDanger  GaugeTone = "danger"
)

// GaugeBand colors the arc from From upward, until the next band's From.
type GaugeBand struct {
	From float64
	Tone GaugeTone
}

// GaugeConfig configures a Gauge.
type GaugeConfig struct {
	// Label names the meter, visibly under the dial. Required.
	Label string
	// Value is the reading; the arc stops at the nearer end of the range,
	// and NaN or Inf renders the empty state.
	Value float64
	// Min and Max bound the range. Both zero takes 0 to 100.
	Min, Max float64
	// ValueText is the reading as read ("73%"), the dial's text and
	// aria-valuetext. Empty writes Value to two decimals.
	ValueText string
	// Bands pick the arc's tone: the highest From at or below Value wins,
	// else GaugePrimary.
	Bands []GaugeBand
	// Size is the dial's width in CSS pixels. Default 160.
	Size int

	ID    string
	Class string
	// ExtraAttrs go on the root, less class, id, data-cui-*, role,
	// aria-label and aria-value*.
	ExtraAttrs html.Attrs
	// Ctx sets the locale of numbers and words; nil is English.
	Ctx context.Context
}

var gaugeTones = []GaugeTone{GaugePrimary, GaugeInfo, GaugeSuccess, GaugeWarning, GaugeDanger}

// Gauge renders one reading against a range as a semicircle dial with
// the ARIA meter role.
func Gauge(cfg GaugeConfig) render.HTML {
	lo, hi := validateGauge(cfg)
	if !finite(cfg.Value) {
		return chartEmpty(cfg.Ctx, cfg.ID, "", cfg.Class, i18nui.GaugeNoData.Text(cfg.Ctx, map[string]any{"label": cfg.Label}), cfg.ExtraAttrs)
	}
	v := min(max(cfg.Value, lo), hi)
	text := cfg.ValueText
	if text == "" {
		text = chartNumber(cfg.Ctx, cfg.Value)
	}
	dial := renderGaugeDial(defaultSize(cfg.Size, 160), (v-lo)/(hi-lo), gaugeToneFor(cfg), text)
	label := render.Tag("span", map[string]string{"class": "fui-gauge__label", "data-cui-internal": ""}, render.Text(cfg.Label))
	return gaugeStyle.WrapHTML(render.Tag("div", gaugeRootAttrs(cfg, lo, hi, v, text), dial, label))
}

func validateGauge(cfg GaugeConfig) (lo, hi float64) {
	if cfg.Label == "" {
		panic("ui: Gauge needs a Label")
	}
	lo, hi = cfg.Min, cfg.Max
	if lo == 0 && hi == 0 {
		hi = 100
	}
	if !finite(lo) || !finite(hi) || hi <= lo || !finite(hi-lo) {
		panic("ui: Gauge needs finite Min < Max")
	}
	for _, b := range cfg.Bands {
		if !finite(b.From) || !slices.Contains(gaugeTones, b.Tone) {
			panic("ui: Gauge band needs a finite From and one of the GaugeTone constants, got " + strconv.Quote(string(b.Tone)))
		}
	}
	return lo, hi
}

func gaugeToneFor(cfg GaugeConfig) GaugeTone {
	tone, reached := GaugePrimary, math.Inf(-1)
	for _, b := range cfg.Bands {
		if b.From <= cfg.Value && b.From >= reached {
			tone, reached = b.Tone, b.From
		}
	}
	return tone
}

func renderGaugeDial(size int, frac float64, tone GaugeTone, text string) render.HTML {
	s := float64(size)
	stroke := s / 10
	r := s/2 - stroke/2 - 1
	cx, cy := s/2, stroke/2+1+r
	ch := ftoa(math.Ceil(cy + stroke/2 + 1))
	sz := strconv.Itoa(size)

	var sb strings.Builder
	sb.WriteString(`<svg data-cui-internal="" aria-hidden="true" class="fui-gauge__dial" xmlns="http://www.w3.org/2000/svg" width="` + sz + `" height="` + ch + `" viewBox="0 0 ` + sz + ` ` + ch + `">`)
	writeGaugeArc(&sb, cx, cy, r, stroke, "fui-gauge__track", 1)
	if frac > 0 {
		writeGaugeArc(&sb, cx, cy, r, stroke, "fui-gauge__value fui-gauge__value--"+string(tone), frac)
	}
	sb.WriteString(`<text class="fui-gauge__text" x="` + ftoa(cx) + `" y="` + ftoa(cy-stroke/2) + `" font-size="` + ftoa(s/8) + `" text-anchor="middle">` + render.Escape(text) + `</text></svg>`)
	return render.HTML(sb.String())
}

func writeGaugeArc(sb *strings.Builder, cx, cy, r, stroke float64, class string, frac float64) {
	a := math.Pi * (1 + frac)
	rs := ftoa(r)
	sb.WriteString(`<path class="` + class + `" d="M` + ftoa(cx-r) + `,` + ftoa(cy) + ` A` + rs + `,` + rs + ` 0 0 1 ` + ftoa(cx+r*math.Cos(a)) + `,` + ftoa(cy+r*math.Sin(a)) + `" stroke-width="` + ftoa(stroke) + `"/>`)
}

func gaugeRootAttrs(cfg GaugeConfig, lo, hi, v float64, text string) html.Attrs {
	attrs := rootAttrs(html.SafeExtraAttrs(cfg.ExtraAttrs,
		"role", "aria-label", "aria-valuemin", "aria-valuemax", "aria-valuenow", "aria-valuetext"), cfg.ID, cls("fui-gauge", cfg.Class))
	attrs["role"] = "meter"
	attrs["aria-label"] = cfg.Label
	attrs["aria-valuemin"] = strconv.FormatFloat(lo, 'f', -1, 64)
	attrs["aria-valuemax"] = strconv.FormatFloat(hi, 'f', -1, 64)
	attrs["aria-valuenow"] = strconv.FormatFloat(v, 'f', -1, 64)
	attrs["aria-valuetext"] = text
	return attrs
}

func finite(f float64) bool { return !math.IsNaN(f) && !math.IsInf(f, 0) }

var gaugeStyle = registerStaticStyle("ui-gauge", `[data-cui-comp="ui-gauge"] { display: inline-grid; justify-items: center; gap: var(--spacing-xs, 2px); vertical-align: middle; }
[data-cui-comp="ui-gauge"] .fui-gauge__track { fill: none; stroke: var(--color-border, #E4E4E7); stroke-linecap: round; }
[data-cui-comp="ui-gauge"] .fui-gauge__value { fill: none; stroke-linecap: round; }
`+cssChartPalette(`[data-cui-comp="ui-gauge"] .fui-gauge__value--%s`, "stroke")+`[data-cui-comp="ui-gauge"] .fui-gauge__text { font-weight: var(--font-weight-bold); font-variant-numeric: tabular-nums; fill: var(--color-text, #09090B); }
[data-cui-comp="ui-gauge"] .fui-gauge__label { font-size: var(--text-sm, 0.875rem); color: var(--color-text-muted, #52525B); }`)
