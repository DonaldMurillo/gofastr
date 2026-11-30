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

var chartPalette = []string{"primary", "info", "success", "warning", "danger"}

var chartRootKeys = []string{"width", "height", "viewBox", "xmlns", "role", "aria-labelledby", "aria-hidden"}

type chartRoot struct {
	w, h                        int
	class, id, labelledBy, comp string
	extra                       html.Attrs
	fullWidth                   bool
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
		sb.WriteString(` role="img" aria-labelledby="`)
		sb.WriteString(render.Escape(r.labelledBy))
		sb.WriteString(`"`)
	} else {
		sb.WriteString(` aria-hidden="true"`)
	}
	sb.WriteString(` data-cui-comp="` + r.comp + `"`)
	sb.WriteString(serializeExtraAttrs(r.extra))
	sb.WriteString(`>`)
}
