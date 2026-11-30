package ui

import (
	"slices"
	"strings"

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
