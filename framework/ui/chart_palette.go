package ui

import (
	"slices"
	"strconv"
	"strings"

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

// write closes the class attribute with the palette modifier or a fill
// and leaves the element open.
func (t chartTone) write(sb *strings.Builder, base string) {
	if t.palette != "" {
		sb.WriteString(` ` + base + `--` + t.palette + `" data-cui-internal=""`)
		return
	}
	sb.WriteString(`" data-cui-internal="" fill="`)
	sb.WriteString(render.Escape(t.fill))
	sb.WriteString(`"`)
}

// class is base with the palette modifier, when the tone has one.
func (t chartTone) class(base string) string {
	if t.palette == "" {
		return base
	}
	return base + " " + base + "--" + t.palette
}

// writePaint writes the tone's raw color as attr, when it has one.
func (t chartTone) writePaint(sb *strings.Builder, attr string) {
	if t.fill == "" {
		return
	}
	sb.WriteString(" " + attr + `="`)
	sb.WriteString(render.Escape(t.fill))
	sb.WriteString(`"`)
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

// svgNum is one numeric SVG attribute.
type svgNum struct {
	name string
	v    float64
}

// openChartShape writes <tag and each numeric attribute, leaving the tag open.
func openChartShape(sb *strings.Builder, tag string, attrs ...svgNum) {
	sb.WriteString("<" + tag)
	for _, a := range attrs {
		sb.WriteString(" " + a.name + `="`)
		sb.WriteString(ftoa(a.v))
		sb.WriteString(`"`)
	}
}

// writeChartText writes an internal <text> label at (x, y) with body escaped.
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

// write opens the chart's root svg.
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
	sb.WriteString(` `)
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
		sb.WriteString(`"`)
	}
	if r.labelledBy != "" {
		if r.interactive {
			sb.WriteString(` role="group" aria-labelledby="`)
		} else {
			sb.WriteString(` role="img" aria-labelledby="`)
		}
		sb.WriteString(render.Escape(r.labelledBy))
		sb.WriteString(`"`)
	} else if r.interactive {
		sb.WriteString(` role="group"`)
	} else {
		sb.WriteString(` aria-hidden="true"`)
	}
	sb.WriteString(` data-cui-comp="` + r.comp + `"`)
	sb.WriteString(serializeExtraAttrs(r.extra))
	sb.WriteString(`>`)
}
