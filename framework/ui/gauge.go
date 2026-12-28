package ui

import (
	"context"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"

	"github.com/DonaldMurillo/gofastr/core-ui/style"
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
	lo, hi := gaugeValidate(cfg)
	if !finite(cfg.Value) {
		return chartEmpty(cfg.Ctx, cfg.ID, "", cfg.Class, i18nui.GaugeNoData.Text(cfg.Ctx, map[string]any{"label": cfg.Label}), cfg.ExtraAttrs)
	}
	v := min(max(cfg.Value, lo), hi)
	text := cfg.ValueText
	if text == "" {
		text = chartNumber(cfg.Ctx, cfg.Value)
	}
	tone := gaugeTone(cfg.Value, cfg.Bands)
	size := cfg.Size
	if size <= 0 {
		size = 160
	}
	svg, fitsInDial := gaugeSVG(size, (v-lo)/(hi-lo), tone, text)
	attrs := gaugeAttrs(cfg, lo, hi, v, text)
	label := render.Tag("span", map[string]string{"class": "fui-gauge__label", "data-cui-internal": ""}, render.Text(cfg.Label))
	kids := []render.HTML{svg}
	if !fitsInDial {
		kids = append(kids, render.Tag("span", map[string]string{
			"class":             "fui-gauge__reading",
			"aria-hidden":       "true",
			"data-cui-internal": "",
		}, render.Text(text)))
	}
	kids = append(kids, label)
	return gaugeStyle.WrapHTML(render.Tag("div", attrs, kids...))
}

func gaugeValidate(cfg GaugeConfig) (float64, float64) {
	if cfg.Label == "" {
		panic("ui: Gauge needs a Label")
	}
	lo, hi := cfg.Min, cfg.Max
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

func gaugeTone(value float64, bands []GaugeBand) GaugeTone {
	tone := GaugePrimary
	reached := math.Inf(-1)
	for _, b := range bands {
		if b.From <= value && b.From >= reached {
			tone, reached = b.Tone, b.From
		}
	}
	return tone
}

func gaugeSVG(size int, frac float64, tone GaugeTone, text string) (render.HTML, bool) {
	s := float64(size)
	stroke := s / 10
	r := s/2 - stroke/2 - 1
	cx, cy := s/2, stroke/2+1+r
	h := cy + stroke/2 + 1

	var sb strings.Builder
	sb.WriteString(`<svg data-cui-internal="" aria-hidden="true" class="fui-gauge__dial" xmlns="http://www.w3.org/2000/svg" width="`)
	sb.WriteString(strconv.Itoa(size))
	sb.WriteString(`" height="`)
	sb.WriteString(ftoa(math.Ceil(h)))
	sb.WriteString(`" viewBox="0 0 `)
	sb.WriteString(strconv.Itoa(size))
	sb.WriteString(` `)
	sb.WriteString(ftoa(math.Ceil(h)))
	sb.WriteString(`">`)
	arc := func(class string, f float64) {
		a := math.Pi * (1 + f)
		sb.WriteString(`<path class="`)
		sb.WriteString(class)
		sb.WriteString(`" d="M`)
		sb.WriteString(ftoa(cx - r))
		sb.WriteString(`,`)
		sb.WriteString(ftoa(cy))
		sb.WriteString(` A`)
		sb.WriteString(ftoa(r))
		sb.WriteString(`,`)
		sb.WriteString(ftoa(r))
		sb.WriteString(` 0 0 1 `)
		sb.WriteString(ftoa(cx + r*math.Cos(a)))
		sb.WriteString(`,`)
		sb.WriteString(ftoa(cy + r*math.Sin(a)))
		sb.WriteString(`" stroke-width="`)
		sb.WriteString(ftoa(stroke))
		sb.WriteString(`"/>`)
	}
	arc("fui-gauge__track", 1)
	if frac > 0 {
		arc("fui-gauge__value fui-gauge__value--"+string(tone), frac)
	}
	fs, fitsInDial := gaugeFitText(text, s, stroke, r)
	if fitsInDial {
		sb.WriteString(`<text class="fui-gauge__text" x="`)
		sb.WriteString(ftoa(cx))
		sb.WriteString(`" y="`)
		sb.WriteString(ftoa(cy - stroke/4))
		sb.WriteString(`" font-size="`)
		sb.WriteString(ftoa(fs))
		sb.WriteString(`" text-anchor="middle">`)
		sb.WriteString(render.Escape(text))
		sb.WriteString(`</text>`)
	}
	sb.WriteString(`</svg>`)
	return render.HTML(sb.String()), fitsInDial
}

func gaugeAttrs(cfg GaugeConfig, lo, hi, v float64, text string) html.Attrs {
	attrs := html.SafeExtraAttrs(cfg.ExtraAttrs,
		"role", "aria-label", "aria-valuemin", "aria-valuemax", "aria-valuenow", "aria-valuetext")
	if attrs == nil {
		attrs = html.Attrs{}
	}
	cls := "fui-gauge"
	if cfg.Class != "" {
		cls += " " + cfg.Class
	}
	attrs["class"] = cls
	if cfg.ID != "" {
		attrs["id"] = cfg.ID
	}
	attrs["role"] = "meter"
	attrs["aria-label"] = cfg.Label
	attrs["aria-valuemin"] = strconv.FormatFloat(lo, 'f', -1, 64)
	attrs["aria-valuemax"] = strconv.FormatFloat(hi, 'f', -1, 64)
	attrs["aria-valuenow"] = strconv.FormatFloat(v, 'f', -1, 64)
	attrs["aria-valuetext"] = text
	return attrs
}

func gaugeTextWidthEm(text string) float64 {
	var w float64
	for _, r := range text {
		switch {
		case r > 0x2E7F:
			w += 1.05
		case strings.ContainsRune("WM%@&#", r):
			w += 0.95
		case strings.ContainsRune("ijltfrI1.,:;·|!' ", r):
			w += 0.38
		case r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			w += 0.72
		default:
			w += 0.62
		}
	}
	return w * 1.15
}

func gaugeFitText(text string, s, stroke, r float64) (float64, bool) {
	baseFS := s / 8
	em := gaugeTextWidthEm(text)
	if em <= 0 {
		return baseFS, true
	}
	rSafe := r - stroke/2 - max(4.0, s*0.045)
	if rSafe <= 0 {
		return 0, false
	}
	fits := func(f float64) bool {
		dy := stroke/4 + 0.8*f
		if dy >= rSafe {
			return false
		}
		return em*f <= 2*math.Sqrt(rSafe*rSafe-dy*dy)
	}
	if fits(baseFS) {
		return baseFS, true
	}
	minFS := min(baseFS, max(10.0, s/16))
	if !fits(minFS) {
		return 0, false
	}
	lo, hi := minFS, baseFS
	for range 12 {
		mid := (lo + hi) / 2
		if fits(mid) {
			lo = mid
		} else {
			hi = mid
		}
	}
	return math.Floor(lo*2) / 2, true
}

func finite(f float64) bool { return !math.IsNaN(f) && !math.IsInf(f, 0) }

var gaugeStyle = registry.LazyStyle{Name: "ui-gauge", CSS: gaugeCSS}

func gaugeCSS(_ style.Theme) string {
	return staticCSS("gauge.css")
}
