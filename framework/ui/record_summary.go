package ui

import (
	"strconv"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/render"
)

// RecordSummaryTone selects the semantic accent rail for RecordSummary.
type RecordSummaryTone string

const (
	RecordSummaryToneNeutral RecordSummaryTone = ""
	RecordSummaryToneInfo    RecordSummaryTone = "info"
	RecordSummaryToneSuccess RecordSummaryTone = "success"
	RecordSummaryToneWarning RecordSummaryTone = "warning"
	RecordSummaryToneDanger  RecordSummaryTone = "danger"
)

// RecordSummaryConfig configures the summary of one record: Highlight
// for the next decision, Metrics for a MetricBand, Aside for supporting
// facts, Footer for context and Actions for the primary controls.
type RecordSummaryConfig struct {
	Title        string
	Eyebrow      string
	Description  string
	Status       render.HTML
	Highlight    render.HTML
	Metrics      render.HTML
	Aside        render.HTML
	Footer       render.HTML
	Actions      render.HTML
	Tone         RecordSummaryTone
	HeadingLevel int
	ID           string
	Class        string

	// ExtraAttrs land on the <article>; class, id and data-cui-* are
	// the component's.
	ExtraAttrs html.Attrs
}

// RecordSummary renders a page's one record summary as an <article>. It
// panics without a Title, on an unknown Tone or a HeadingLevel past 1-6.
func RecordSummary(cfg RecordSummaryConfig) render.HTML {
	if cfg.Title == "" {
		panic("ui: RecordSummary requires Title")
	}
	switch cfg.Tone {
	case RecordSummaryToneNeutral, RecordSummaryToneInfo, RecordSummaryToneSuccess, RecordSummaryToneWarning, RecordSummaryToneDanger:
	default:
		panic("ui: RecordSummary unknown Tone " + string(cfg.Tone))
	}
	level := cfg.HeadingLevel
	if level == 0 {
		level = 1
	}
	if level < 1 || level > 6 {
		panic("ui: RecordSummary HeadingLevel must be 1-6")
	}

	copy := make([]render.HTML, 0, 3)
	if cfg.Eyebrow != "" {
		copy = append(copy, html.Paragraph(html.TextConfig{Class: "fui-record-summary__eyebrow"}, render.Text(cfg.Eyebrow)))
	}
	copy = append(copy, html.Heading(html.HeadingConfig{Level: level, Class: "fui-record-summary__title"}, render.Text(cfg.Title)))
	if cfg.Description != "" {
		copy = append(copy, html.Paragraph(html.TextConfig{Class: "fui-record-summary__description"}, render.Text(cfg.Description)))
	}

	children := make([]render.HTML, 0, 6)
	if cfg.Status != "" {
		children = append(children, html.Div(html.DivConfig{Class: "fui-record-summary__status"}, cfg.Status))
	}

	hasSupport := cfg.Aside != "" || cfg.Actions != ""
	var leadOwn, copyOwn html.Attrs
	if hasSupport {
		copyOwn = html.Attrs{"data-cui-internal": ""}
	} else {
		leadOwn = html.Attrs{"data-cui-internal": ""}
	}
	lead := []render.HTML{html.Div(html.DivConfig{Class: "fui-record-summary__copy", ExtraAttrs: copyOwn}, copy...)}
	leadClass := "fui-record-summary__lead"
	if hasSupport {
		leadClass += " fui-record-summary__lead--with-support"
		support := make([]render.HTML, 0, 2)
		if cfg.Aside != "" {
			support = append(support, html.Div(html.DivConfig{Class: "fui-record-summary__aside"}, cfg.Aside))
		}
		if cfg.Actions != "" {
			support = append(support, html.Div(html.DivConfig{Class: "fui-record-summary__actions"}, cfg.Actions))
		}
		lead = append(lead, html.Div(html.DivConfig{Class: "fui-record-summary__support"}, support...))
	}
	children = append(children, html.Div(html.DivConfig{Class: leadClass, ExtraAttrs: leadOwn}, lead...))
	if cfg.Highlight != "" {
		children = append(children, html.Div(html.DivConfig{Class: "fui-record-summary__highlight"}, cfg.Highlight))
	}
	if cfg.Metrics != "" {
		children = append(children, html.Div(html.DivConfig{Class: "fui-record-summary__metrics"}, cfg.Metrics))
	}
	if cfg.Footer != "" {
		children = append(children, render.Tag("footer", map[string]string{"class": "fui-record-summary__footer"},
			html.Div(html.DivConfig{Class: "fui-record-summary__footer-copy"}, cfg.Footer)))
	}

	cls := "fui-record-summary"
	if cfg.Tone != RecordSummaryToneNeutral {
		cls += " fui-record-summary--" + string(cfg.Tone)
	}
	if cfg.Class != "" {
		cls += " " + cfg.Class
	}
	attrs := html.SafeExtraAttrs(cfg.ExtraAttrs)
	if attrs == nil {
		attrs = map[string]string{}
	}
	attrs["class"] = cls
	if cfg.ID != "" {
		attrs["id"] = cfg.ID
	}
	return recordSummaryStyle.WrapHTML(render.Tag("article", attrs, children...))
}

// MetricBandItem is one compact label/value signal.
type MetricBandItem struct {
	Label string
	Value string
	Hint  string
}

// MetricBandConfig configures a flat band of one to six related signals.
type MetricBandConfig struct {
	Items []MetricBandItem
	Label string
	ID    string
	Class string

	// ExtraAttrs land on the <dl>; class, id, data-cui-* and aria-label
	// are the component's.
	ExtraAttrs html.Attrs
}

// MetricBand renders one to six signals as a <dl>: one row when wide, two
// columns on a phone, an odd last item spanning the row.
func MetricBand(cfg MetricBandConfig) render.HTML {
	if len(cfg.Items) < 1 || len(cfg.Items) > 6 {
		panic("ui: MetricBand requires 1-6 Items")
	}
	items := make([]render.HTML, 0, len(cfg.Items))
	for _, item := range cfg.Items {
		if item.Label == "" || item.Value == "" {
			panic("ui: MetricBand items require Label and Value")
		}
		parts := []render.HTML{
			render.Tag("dt", map[string]string{"class": "fui-metric-band__label"}, render.Text(item.Label)),
			render.Tag("dd", map[string]string{"class": "fui-metric-band__value"}, render.Text(item.Value)),
		}
		if item.Hint != "" {
			parts = append(parts, render.Tag("dd", map[string]string{"class": "fui-metric-band__hint"}, render.Text(item.Hint)))
		}
		items = append(items, html.Div(html.DivConfig{Class: "fui-metric-band__item", ExtraAttrs: html.Attrs{"data-cui-internal": ""}}, parts...))
	}
	cls := "fui-metric-band fui-metric-band--" + strconv.Itoa(len(cfg.Items))
	if cfg.Class != "" {
		cls += " " + cfg.Class
	}
	attrs := html.SafeExtraAttrs(cfg.ExtraAttrs, "aria-label")
	if attrs == nil {
		attrs = map[string]string{}
	}
	attrs["class"] = cls
	if cfg.ID != "" {
		attrs["id"] = cfg.ID
	}
	if cfg.Label != "" {
		attrs["aria-label"] = cfg.Label
	}
	return metricBandStyle.WrapHTML(render.Tag("dl", attrs, items...))
}

var recordSummaryStyle = registry.RegisterStyle("ui-record-summary", recordSummaryCSS)
var metricBandStyle = registry.RegisterStyle("ui-metric-band", metricBandCSS)

func recordSummaryCSS(t style.Theme) string {
	return style.NewComponentSheet("ui-record-summary", t).
		Rule("&").Set(
		"display", "grid",
		"container-type", "inline-size",
		"min-inline-size", "0",
		"gap", "var(--spacing-lg, 16px)",
		"padding", "clamp(var(--spacing-lg, 16px), 4vw, var(--spacing-2xl, 32px))",
		"background", "var(--color-surface, #fff)",
		"border", "var(--stroke-thin, 1px) solid color-mix(in oklab, var(--ui-record-summary-accent, var(--color-border, #e4e4e7)) 35%, var(--color-border, #e4e4e7))",
		"border-radius", "var(--radii-xl, 14px)",
		"box-shadow", "var(--shadow-xs)",
	).End().
		Rule("&.fui-record-summary--info").Set("--ui-record-summary-accent", "var(--color-info, var(--color-primary, currentColor))").End().
		Rule("&.fui-record-summary--success").Set("--ui-record-summary-accent", "var(--color-success, var(--color-primary, currentColor))").End().
		Rule("&.fui-record-summary--warning").Set("--ui-record-summary-accent", "var(--color-warning, var(--color-primary, currentColor))").End().
		Rule("&.fui-record-summary--danger").Set("--ui-record-summary-accent", "var(--color-danger, var(--color-primary, currentColor))").End().
		Rule(".fui-record-summary__status").Set("display", "flex", "flex-wrap", "wrap", "align-items", "center", "min-inline-size", "0").End().
		Rule(".fui-record-summary__lead").Set("display", "grid", "gap", "var(--spacing-lg, 16px)", "min-inline-size", "0").End().
		Rule(".fui-record-summary__lead--with-support").Set("grid-template-columns", "minmax(0, 1fr) minmax(15rem, 0.55fr)", "align-items", "start").End().
		Rule(".fui-record-summary__lead--with-support:not(:has(.fui-record-summary__aside))").Set("grid-template-columns", "minmax(0, 1fr) auto").End().
		Rule(".fui-record-summary__lead--with-support:not(:has(.fui-record-summary__aside)) .fui-record-summary__support").Set("padding-inline-start", "0", "border-inline-start", "0").End().
		Rule(".fui-record-summary__copy").Set("display", "grid", "gap", "var(--spacing-sm, 4px)", "min-inline-size", "0", "max-inline-size", "var(--ui-record-summary-copy-max-width, 54rem)").End().
		Rule(".fui-record-summary__support").Set("display", "grid", "gap", "var(--spacing-md, 8px)", "min-inline-size", "0", "padding-inline-start", "var(--spacing-lg, 16px)", "border-inline-start", "var(--stroke-thin, 1px) solid var(--color-border, #e4e4e7)", "justify-items", "start").End().
		Rule(".fui-record-summary__aside").Set("inline-size", "100%", "min-inline-size", "0", "max-inline-size", "100%", "color", "var(--color-text-muted, currentColor)").End().
		Rule(".fui-record-summary__eyebrow").Set("margin", "0", "min-inline-size", "0", "overflow-wrap", "anywhere", "font-size", "var(--text-sm, 0.875rem)", "font-weight", "{font-weight.medium}", "color", "var(--color-text-muted, currentColor)", "text-transform", "var(--ui-record-summary-eyebrow-case, none)").End().
		Rule(".fui-record-summary__title").Set("margin", "0", "min-inline-size", "0", "max-inline-size", "24ch", "overflow-wrap", "anywhere", "font-size", "var(--ui-record-summary-title-size, var(--text-3xl, 1.875rem))", "font-weight", "{font-weight.semibold}", "line-height", "var(--leading-tight, 1.2)", "letter-spacing", "var(--tracking-tighter, -0.03em)", "color", "var(--color-text, currentColor)").End().
		Rule(".fui-record-summary__description").Set("margin", "0", "min-inline-size", "0", "max-inline-size", "64ch", "overflow-wrap", "anywhere", "color", "var(--color-text-muted, currentColor)", "line-height", "var(--leading-relaxed, 1.6)").End().
		Rule(".fui-record-summary__highlight").Set("min-inline-size", "0").End().
		Rule(".fui-record-summary__metrics").Set("min-inline-size", "0").End().
		Rule(".fui-record-summary__footer").Set("display", "flex", "flex-wrap", "wrap", "align-items", "center", "justify-content", "space-between", "gap", "var(--spacing-md, 8px)", "padding-block-start", "var(--spacing-md, 8px)", "border-block-start", "var(--stroke-thin, 1px) solid var(--color-border, #e4e4e7)").End().
		Rule(".fui-record-summary__footer-copy").Set("min-inline-size", "0", "color", "var(--color-text-muted, currentColor)").End().
		Rule(".fui-record-summary__actions").Set("display", "flex", "flex-wrap", "wrap", "align-items", "center", "gap", "var(--spacing-md, 8px)", "inline-size", "fit-content", "max-inline-size", "100%").End().
		Rule(":where(& .fui-record-summary__actions) > [data-cui-comp=\"ui-layout\"]").Set("max-inline-size", "100%").End().
		Container("", "(max-width: 44rem)", func(s *style.ComponentSheet) {
			stackRecordSummary(s, "100%")
		}).
		Container("", "(max-width: 36rem)", func(s *style.ComponentSheet) {
			stackRecordSummary(s, "100%")
		}).
		Media("(max-width: 720px)", func(s *style.ComponentSheet) {
			s.Rule("&").Set("gap", "var(--spacing-md, 8px)", "padding", "var(--spacing-lg, 16px)").End()
			stackRecordSummary(s, "18ch")
		}).
		MustBuild()
}

func stackRecordSummary(s *style.ComponentSheet, titleMax string) {
	s.Rule(".fui-record-summary__lead--with-support").Set("grid-template-columns", "minmax(0, 1fr)", "gap", "var(--spacing-md, 8px)").End()
	s.Rule(".fui-record-summary__lead--with-support:not(:has(.fui-record-summary__aside))").Set("grid-template-columns", "minmax(0, 1fr)").End()
	s.Rule(".fui-record-summary__support").Set("padding-inline-start", "0", "padding-block-start", "var(--spacing-md, 8px)", "border-inline-start", "0", "border-block-start", "var(--stroke-thin, 1px) solid var(--color-border, #e4e4e7)").End()
	s.Rule(".fui-record-summary__lead--with-support:not(:has(.fui-record-summary__aside)) .fui-record-summary__support").Set("padding-block-start", "0", "border-block-start", "0").End()
	s.Rule(".fui-record-summary__actions").Set("order", "-1", "inline-size", "100%").End()
	s.Rule(".fui-record-summary__title").Set("font-size", "var(--ui-record-summary-title-size-mobile, var(--text-2xl, 1.5rem))", "max-inline-size", titleMax).End()
	s.Rule(".fui-record-summary__footer").Set("align-items", "flex-start", "flex-direction", "column").End()
}

func stackMetricBand(s *style.ComponentSheet) {
	s.Rule("&.fui-metric-band--2, &.fui-metric-band--3, &.fui-metric-band--4, &.fui-metric-band--5, &.fui-metric-band--6").Set("grid-template-columns", "repeat(2, minmax(0, 1fr))").End()
	s.Rule(".fui-metric-band__item").Set("border-inline-start", "0", "border-inline-end", "0", "border-block-start", "var(--stroke-thin, 1px) solid var(--color-border, #e4e4e7)").End()
	s.Rule("&.fui-metric-band--5 .fui-metric-band__item:nth-child(n+3), &.fui-metric-band--6 .fui-metric-band__item:nth-child(n+3)").Set("border-block-start", "var(--stroke-thin, 1px) solid var(--color-border, #e4e4e7)").End()
	s.Rule("&:not(.fui-metric-band--1) .fui-metric-band__item:nth-child(odd)").Set("border-inline-end", "var(--stroke-thin, 1px) solid var(--color-border, #e4e4e7)").End()
	s.Rule(".fui-metric-band__item:first-child, .fui-metric-band__item:nth-child(2)").Set("border-block-start", "0").End()
	s.Rule("&.fui-metric-band--3 .fui-metric-band__item:last-child, &.fui-metric-band--5 .fui-metric-band__item:last-child").Set("grid-column", "1 / -1", "align-items", "center", "text-align", "center", "border-inline-end", "0").End()
}

func stackMetricBandTablet(s *style.ComponentSheet) {
	s.Rule("&.fui-metric-band--5, &.fui-metric-band--6").Set("grid-template-columns", "repeat(3, minmax(0, 1fr))").End()
	s.Rule("&.fui-metric-band--5 .fui-metric-band__item, &.fui-metric-band--6 .fui-metric-band__item").Set("border-inline-start", "0", "border-block-start", "var(--stroke-thin, 1px) solid var(--color-border, #e4e4e7)", "border-inline-end", "var(--stroke-thin, 1px) solid var(--color-border, #e4e4e7)").End()
	s.Rule("&.fui-metric-band--5 .fui-metric-band__item:nth-child(-n+3), &.fui-metric-band--6 .fui-metric-band__item:nth-child(-n+3)").Set("border-block-start", "0").End()
	s.Rule("&.fui-metric-band--5 .fui-metric-band__item:nth-child(3n), &.fui-metric-band--6 .fui-metric-band__item:nth-child(3n), &.fui-metric-band--5 .fui-metric-band__item:last-child").Set("border-inline-end", "0").End()
}

func metricBandCSS(t style.Theme) string {
	return style.NewComponentSheet("ui-metric-band", t).
		Rule("&").Set("display", "grid", "container-type", "inline-size", "min-inline-size", "0", "margin", "0", "padding", "0", "border-block", "var(--stroke-thin, 1px) solid var(--color-border, #e4e4e7)").End().
		Rule("&.fui-metric-band--1").Set("grid-template-columns", "1fr").End().
		Rule("&.fui-metric-band--2").Set("grid-template-columns", "repeat(2, minmax(0, 1fr))").End().
		Rule("&.fui-metric-band--3").Set("grid-template-columns", "repeat(3, minmax(0, 1fr))").End().
		Rule("&.fui-metric-band--4").Set("grid-template-columns", "repeat(4, minmax(0, 1fr))").End().
		Rule("&.fui-metric-band--5").Set("grid-template-columns", "repeat(5, minmax(0, 1fr))").End().
		Rule("&.fui-metric-band--6").Set("grid-template-columns", "repeat(6, minmax(0, 1fr))").End().
		Rule(".fui-metric-band__item").Set("display", "flex", "flex-direction", "column", "gap", "var(--spacing-xs, 2px)", "min-inline-size", "0", "padding", "var(--spacing-md, 8px)", "border-inline-start", "var(--stroke-thin, 1px) solid var(--color-border, #e4e4e7)").End().
		Rule(".fui-metric-band__item:first-child").Set("border-inline-start", "0").End().
		Rule(".fui-metric-band__label").Set("order", "2", "min-inline-size", "0", "overflow-wrap", "anywhere", "font-size", "var(--text-xs, 0.75rem)", "font-weight", "{font-weight.medium}", "color", "var(--color-text-muted, currentColor)").End().
		Rule(".fui-metric-band__value").Set("order", "1", "margin", "0", "min-inline-size", "0", "overflow-wrap", "anywhere", "font-size", "var(--text-lg, 1.125rem)", "font-weight", "{font-weight.semibold}", "font-variant-numeric", "tabular-nums", "color", "var(--color-text, currentColor)").End().
		Rule(".fui-metric-band__hint").Set("order", "3", "margin", "0", "min-inline-size", "0", "overflow-wrap", "anywhere", "font-size", "var(--text-xs, 0.75rem)", "color", "var(--color-text-muted, currentColor)").End().
		Container("", "(min-width: 32.01rem) and (max-width: 46rem)", stackMetricBandTablet).
		Container("", "(min-width: 32.01rem) and (max-width: 38rem)", func(s *style.ComponentSheet) {
			s.Rule("&.fui-metric-band--4").Set("grid-template-columns", "repeat(2, minmax(0, 1fr))").End()
			s.Rule("&.fui-metric-band--4 .fui-metric-band__item").Set("border-inline-start", "0", "border-block-start", "var(--stroke-thin, 1px) solid var(--color-border, #e4e4e7)").End()
			s.Rule("&.fui-metric-band--4 .fui-metric-band__item:nth-child(odd)").Set("border-inline-end", "var(--stroke-thin, 1px) solid var(--color-border, #e4e4e7)").End()
			s.Rule("&.fui-metric-band--4 .fui-metric-band__item:first-child, &.fui-metric-band--4 .fui-metric-band__item:nth-child(2)").Set("border-block-start", "0").End()
		}).
		Container("", "(max-width: 32rem)", stackMetricBand).
		Media("(max-width: 720px)", stackMetricBand).
		MustBuild()
}
