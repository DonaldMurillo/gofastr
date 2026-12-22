package canvaspng

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/framework/experimental/canvas"
	"github.com/DonaldMurillo/gofastr/internal/csscolor"
	"golang.org/x/image/colornames"
)

// tokens are a theme's values by custom property name, less the "--".
type tokens map[string]string

func tokensOf(t style.Theme, dark bool) tokens {
	out := tokens(style.ThemeToTokens(t))
	if dark {
		for name, value := range t.DarkColors {
			out["color-"+name] = value
		}
	}
	return out
}

// color is c as sRGB and an alpha, each from 0 to 1.
func (t tokens) color(c canvas.Color) ([4]float64, error) {
	out, _, err := t.lookup(c)
	return out, err
}

// lookup also reports whether the color names a color space other than the
// screen's sRGB.
func (t tokens) lookup(c canvas.Color) (out [4]float64, spaced bool, err error) {
	out, spaced, ok := t.read(string(c), 8)
	if !ok {
		return out, false, fmt.Errorf("canvaspng: cannot read the color %q: use a theme token, a name, hex, rgb(), hsl(), oklab() or oklch()", c)
	}
	return out, spaced, nil
}

// read follows var() and the color-mix() that Color.Alpha writes, up to depth
// levels.
func (t tokens) read(s string, depth int) (out [4]float64, spaced, ok bool) {
	s = strings.TrimSpace(s)
	if depth == 0 {
		return out, false, false
	}
	if inner, ok := call(s, "var"); ok {
		name, fallback, _ := strings.Cut(inner, ",")
		value, known := t[strings.TrimPrefix(strings.TrimSpace(name), "--")]
		if !known {
			value = fallback
		}
		return t.read(value, depth-1)
	}
	if inner, ok := call(s, "color-mix"); ok {
		out, ok = t.faded(inner, depth-1)
		return out, true, ok
	}
	switch s = strings.ToLower(s); s {
	case "transparent":
		return out, false, true
	case "currentcolor":
		return t.read(string(canvas.Text), depth-1)
	case "rebeccapurple":
		s = "#663399"
	}
	if named, ok := colornames.Map[s]; ok {
		return [4]float64{float64(named.R) / 255, float64(named.G) / 255, float64(named.B) / 255, 1}, false, true
	}
	out[0], out[1], out[2], out[3], ok = csscolor.Parse(s)
	return out, strings.HasPrefix(s, "okl"), ok
}

// fade is "in oklab, <color> 40%, transparent".
var fade = regexp.MustCompile(`(?is)^\s*in\s+(?:oklab|srgb)\s*,(.+?)(?:\s(\d+(?:\.\d+)?)%)?\s*,\s*transparent\s*$`)

func (t tokens) faded(mix string, depth int) (out [4]float64, ok bool) {
	part := fade.FindStringSubmatch(mix)
	if part == nil {
		return out, false
	}
	share := 50.0
	if part[2] != "" {
		share, _ = strconv.ParseFloat(part[2], 64)
	}
	out, _, ok = t.read(part[1], depth)
	if out[3] *= share / 100; out[3] == 0 {
		// What is mixed away has no color left.
		out = [4]float64{}
	}
	return out, ok && share <= 100
}

func call(s, name string) (inner string, ok bool) {
	if open := len(name) + 1; len(s) > open && strings.EqualFold(s[:open], name+"(") {
		return strings.CutSuffix(s[open:], ")")
	}
	return "", false
}
