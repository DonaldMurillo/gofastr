package style

import (
	"math"
	"strings"

	"github.com/DonaldMurillo/gofastr/internal/csscolor"
)

func contrastRatio(a, b string) (ratio float64, ok bool) {
	ar, ag, ab, okA := parseColor(a)
	br, bg, bb, okB := parseColor(b)
	if !okA || !okB {
		return 0, false
	}
	la := srgbLuminance(ar, ag, ab)
	lb := srgbLuminance(br, bg, bb)
	if la > lb {
		return (la + 0.05) / (lb + 0.05), true
	}
	return (lb + 0.05) / (la + 0.05), true
}

func parseColor(s string) (r, g, b float64, ok bool) {
	r, g, b, a, ok := csscolor.Parse(s)
	if !ok || a < 1 {
		return 0, 0, 0, false
	}
	return r, g, b, true
}

func isPlainHex(s string) bool {
	s = strings.TrimSpace(s)
	if !strings.HasPrefix(s, "#") {
		return false
	}
	_, _, _, a, ok := csscolor.Hex(s)
	return ok && a == 1
}

func srgbLuminance(r, g, b float64) float64 {
	conv := func(v float64) float64 {
		if v <= 0.03928 {
			return v / 12.92
		}
		return math.Pow((v+0.055)/1.055, 2.4)
	}
	return 0.2126*conv(r) + 0.7152*conv(g) + 0.0722*conv(b)
}
