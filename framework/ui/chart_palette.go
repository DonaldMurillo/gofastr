package ui

import (
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/render"
)

type chartTone struct{ palette, fill string }

func seriesTone(color string, i int) chartTone {
	switch {
	case slices.Contains(chartPalette, color):
		return chartTone{palette: color}
	case color == "":
	default:
		if c, ok := registeredStatusColor(color); ok {
			return chartTone{fill: c}
		}
		if plausibleCSSColor(color) {
			return chartTone{fill: color}
		}
	}
	return chartTone{palette: chartPalette[i%len(chartPalette)]}
}

func (t chartTone) class(base string) string {
	if t.palette == "" {
		return base
	}
	return base + " " + base + "--" + t.palette
}

func (t chartTone) writePaint(sb *strings.Builder, attr string) {
	if t.fill == "" {
		return
	}
	sb.WriteString(" " + attr + `="`)
	sb.WriteString(render.Escape(t.fill))
	sb.WriteByte('"')
}

var chartPalette = []string{"primary", "info", "success", "warning", "danger"}

var chartRootKeys = []string{"width", "height", "viewBox", "xmlns", "role", "aria-labelledby", "aria-hidden"}

type chartRoot struct {
	w, h                        int
	class, id, labelledBy, comp string
	extra                       html.Attrs
	fullWidth                   bool
	interactive                 bool
}

type svgNum struct {
	name string
	v    float64
}

func defaultSize(v, fallback int) int {
	if v <= 0 {
		return fallback
	}
	return v
}

func openChartShape(sb *strings.Builder, tag string, attrs ...svgNum) {
	sb.WriteByte('<')
	sb.WriteString(tag)
	for _, a := range attrs {
		sb.WriteByte(' ')
		sb.WriteString(a.name)
		sb.WriteString(`="`)
		sb.WriteString(ftoa(a.v))
		sb.WriteByte('"')
	}
}

func writeChartTitle(sb *strings.Builder, closeTag, title string) {
	if title == "" {
		sb.WriteString(`/>`)
		return
	}
	sb.WriteString(`><title>`)
	sb.WriteString(render.Escape(title))
	sb.WriteString(`</title></`)
	sb.WriteString(closeTag)
	sb.WriteByte('>')
}

func writeChartLine(sb *strings.Builder, x1, y1, x2, y2 float64, class string) {
	openChartShape(sb, "line", svgNum{"x1", x1}, svgNum{"y1", y1}, svgNum{"x2", x2}, svgNum{"y2", y2})
	sb.WriteString(` class="`)
	sb.WriteString(class)
	sb.WriteString(`" data-cui-internal=""/>`)
}

func writeChartToneLine(sb *strings.Builder, x1, y1, x2, y2 float64, class string, tone chartTone) {
	openChartShape(sb, "line", svgNum{"x1", x1}, svgNum{"y1", y1}, svgNum{"x2", x2}, svgNum{"y2", y2})
	sb.WriteString(` class="`)
	sb.WriteString(class)
	sb.WriteString(`" data-cui-internal=""`)
	tone.writePaint(sb, "stroke")
	sb.WriteString(`/>`)
}

func writeChartRect(sb *strings.Builder, x, y, w, h, rx float64, class, fill, title string) {
	openChartShape(sb, "rect", svgNum{"x", x}, svgNum{"y", y}, svgNum{"width", w}, svgNum{"height", h}, svgNum{"rx", rx})
	sb.WriteString(` class="`)
	sb.WriteString(class)
	sb.WriteString(`" data-cui-internal=""`)
	if fill != "" {
		sb.WriteString(` fill="`)
		sb.WriteString(render.Escape(fill))
		sb.WriteByte('"')
	}
	writeChartTitle(sb, "rect", title)
}

func writeChartCircle(sb *strings.Builder, cx, cy, r float64, baseClass string, tone chartTone, title string) {
	openChartShape(sb, "circle", svgNum{"cx", cx}, svgNum{"cy", cy}, svgNum{"r", r})
	sb.WriteString(` class="`)
	sb.WriteString(tone.class(baseClass))
	sb.WriteString(`" data-cui-internal=""`)
	tone.writePaint(sb, "fill")
	writeChartTitle(sb, "circle", title)
}

func writeChartPath(sb *strings.Builder, d, class string, tone chartTone, paintAttr, title string) {
	sb.WriteString(`<path d="`)
	sb.WriteString(d)
	sb.WriteString(`" class="`)
	sb.WriteString(class)
	sb.WriteString(`" data-cui-internal=""`)
	tone.writePaint(sb, paintAttr)
	writeChartTitle(sb, "path", title)
}

func writeChartText(sb *strings.Builder, x, y float64, anchor, class, body string) {
	openChartShape(sb, "text", svgNum{"x", x}, svgNum{"y", y})
	sb.WriteString(` class="`)
	sb.WriteString(class)
	sb.WriteString(`" data-cui-internal="" text-anchor="`)
	sb.WriteString(anchor)
	sb.WriteString(`">`)
	sb.WriteString(render.Escape(body))
	sb.WriteString(`</text>`)
}

type chartLegendSlot struct {
	x    float64
	line int
}

func wrapLegendSlots(names []string, startX, maxX, charW, padW, gap float64) ([]chartLegendSlot, int) {
	slots := make([]chartLegendSlot, len(names))
	x, line := startX, 0
	for i, name := range names {
		ew := padW + float64(utf8.RuneCountInString(name))*charW
		if x > startX && x+ew > maxX {
			x, line = startX, line+1
		}
		slots[i] = chartLegendSlot{x: x, line: line}
		x += ew + gap
	}
	return slots, line + 1
}

func (r chartRoot) write(sb *strings.Builder) {
	sb.WriteString(`<svg width="`)
	if r.fullWidth {
		sb.WriteString(`100%`)
	} else {
		sb.WriteString(strconv.Itoa(r.w))
	}
	sb.WriteString(`" height="`)
	sb.WriteString(strconv.Itoa(r.h))
	sb.WriteString(`" viewBox="0 0 `)
	sb.WriteString(strconv.Itoa(r.w))
	sb.WriteByte(' ')
	sb.WriteString(strconv.Itoa(r.h))
	sb.WriteString(`" class="`)
	sb.WriteString(render.Escape(r.class))
	sb.WriteString(`" xmlns="http://www.w3.org/2000/svg"`)
	if r.fullWidth {
		sb.WriteString(` preserveAspectRatio="none"`)
	}
	if r.id != "" {
		sb.WriteString(` id="`)
		sb.WriteString(render.Escape(r.id))
		sb.WriteByte('"')
	}
	if r.labelledBy != "" {
		role := "img"
		if r.interactive {
			role = "group"
		}
		sb.WriteString(` role="` + role + `" aria-labelledby="`)
		sb.WriteString(render.Escape(r.labelledBy))
		sb.WriteByte('"')
	} else if r.interactive {
		sb.WriteString(` role="group"`)
	} else {
		sb.WriteString(` aria-hidden="true"`)
	}
	sb.WriteString(` data-cui-comp="` + r.comp + `"`)
	sb.WriteString(serializeExtraAttrs(r.extra))
	sb.WriteByte('>')
}
