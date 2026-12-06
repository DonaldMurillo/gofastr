// Package headerlist reads a list-valued HTTP header across all its field lines.
package headerlist

import (
	"net/http"
	"strings"
)

// Combined joins h's field lines for name with ", ", skipping lines made
// up only of HTTP optional whitespace (space and tab). Other lines are unchanged.
func Combined(h http.Header, name string) string {
	vals := h.Values(name)
	if len(vals) == 1 {
		if strings.Trim(vals[0], " \t") == "" {
			return ""
		}
		return vals[0]
	}
	var b strings.Builder
	for _, v := range vals {
		if strings.Trim(v, " \t") == "" {
			continue
		}
		if b.Len() > 0 {
			b.WriteString(", ")
		}
		b.WriteString(v)
	}
	return b.String()
}
