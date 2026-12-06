// Package headerlist reads a list-valued HTTP header across all its field lines.
package headerlist

import (
	"net/http"
	"strings"
)

// Combined returns h's field lines for name as one value: "" for none, the
// line as is for one, and the non-empty lines joined with ", " for more.
func Combined(h http.Header, name string) string {
	vals := h.Values(name)
	switch len(vals) {
	case 0:
		return ""
	case 1:
		return vals[0]
	}
	var b strings.Builder
	for _, v := range vals {
		if v == "" {
			continue
		}
		if b.Len() > 0 {
			b.WriteString(", ")
		}
		b.WriteString(v)
	}
	return b.String()
}
