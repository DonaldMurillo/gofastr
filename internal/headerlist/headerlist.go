// Package headerlist reads a list-valued HTTP header across all its field lines.
package headerlist

import (
	"math"
	"net/http"
	"strconv"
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

// AcceptsGzip reports whether an Accept-Encoding value allows gzip, by name
// or by "*". A q that is no number refuses the coding.
func AcceptsGzip(header string) bool {
	switch header {
	case "":
		return false
	case "gzip", "gzip, deflate, br", "gzip, deflate, br, zstd":
		return true
	}
	gzipQ, starQ := -1.0, -1.0
	for part := range strings.SplitSeq(header, ",") {
		coding, params, _ := strings.Cut(strings.TrimSpace(part), ";")
		switch strings.ToLower(strings.TrimSpace(coding)) {
		case "gzip", "x-gzip":
			gzipQ = max(gzipQ, parseQValue(params))
		case "*":
			starQ = max(starQ, parseQValue(params))
		}
	}
	if gzipQ >= 0 {
		return gzipQ > 0
	}
	return starQ > 0
}

func parseQValue(params string) float64 {
	q := 1.0
	for p := range strings.SplitSeq(params, ";") {
		if k, v, ok := strings.Cut(strings.TrimSpace(p), "="); ok && strings.EqualFold(strings.TrimSpace(k), "q") {
			f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
			if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
				f = 0
			}
			q = f
		}
	}
	return q
}
