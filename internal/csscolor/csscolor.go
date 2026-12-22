// Package csscolor reads CSS colors in Go.
package csscolor

import (
	"encoding/hex"
	"math"
	"regexp"
	"strconv"
	"strings"
)

// Parse reads a hex, rgb(), hsl(), oklab() or oklch() color as sRGB channels
// and an alpha, each from 0 to 1. It reads no color name, var() or
// color-mix().
func Parse(s string) (r, g, b, a float64, ok bool) {
	s = strings.ToLower(strings.Trim(s, space))
	if strings.HasPrefix(s, "#") {
		return Hex(s)
	}
	open := strings.IndexByte(s, '(')
	if open < 0 || !strings.HasSuffix(s, ")") {
		return 0, 0, 0, 0, false
	}
	name := s[:open]
	comps, alpha, commas, ok := colorArgs(s[open+1 : len(s)-1])
	if !ok || len(comps) != 3 || commas && !takesCommas(name, comps) {
		return 0, 0, 0, 0, false
	}
	switch name {
	case "rgb", "rgba":
		r, g, b, ok = rgb(comps)
	case "hsl", "hsla":
		r, g, b, ok = hsl(comps)
	case "oklab":
		r, g, b, ok = oklab(comps)
	case "oklch":
		r, g, b, ok = oklch(comps)
	default:
		return 0, 0, 0, 0, false
	}
	// A number too large for the conversion ends as none at all.
	if !ok || math.IsNaN(r+g+b) {
		return 0, 0, 0, 0, false
	}
	return r, g, b, clamp01(alpha), true
}

func rgb(comps []string) (r, g, b float64, ok bool) {
	r, okR := cssNumber(comps[0], 255)
	g, okG := cssNumber(comps[1], 255)
	b, okB := cssNumber(comps[2], 255)
	return clamp01(r / 255), clamp01(g / 255), clamp01(b / 255), okR && okG && okB
}

func hsl(comps []string) (r, g, b float64, ok bool) {
	h, okH := cssHue(comps[0])
	sat, okS := cssNumber(comps[1], 100)
	lig, okL := cssNumber(comps[2], 100)
	r, g, b = hslToRGB(h, clamp01(sat/100), clamp01(lig/100))
	return r, g, b, okH && okS && okL
}

func oklab(comps []string) (r, g, b float64, ok bool) {
	l, okL := cssNumber(comps[0], 1)
	aa, okA := cssNumber(comps[1], 0.4)
	bb, okB := cssNumber(comps[2], 0.4)
	r, g, b = FromOKLab(clamp01(l), aa, bb)
	return r, g, b, okL && okA && okB
}

func oklch(comps []string) (r, g, b float64, ok bool) {
	l, okL := cssNumber(comps[0], 1)
	c, okC := cssNumber(comps[1], 0.4)
	h, okH := cssHue(comps[2])
	sin, cos := math.Sincos(h * math.Pi / 180)
	c = math.Max(c, 0)
	r, g, b = FromOKLab(clamp01(l), c*cos, c*sin)
	return r, g, b, okL && okC && okH
}

// takesCommas reports whether the function has the older way of writing its
// parts, with commas, and these parts keep that way's rules.
func takesCommas(name string, comps []string) bool {
	percents := 0
	for _, c := range comps {
		if c == "none" {
			return false
		}
		if strings.HasSuffix(c, "%") {
			percents++
		}
	}
	switch name {
	case "rgb", "rgba":
		return percents == 0 || percents == 3
	case "hsl", "hsla":
		return percents == 2
	}
	return false
}

// space is what CSS reads as one. Go's strings functions read more.
const space = " \t\n\r\f"

// colorArgs splits "1, 2, 3, 0.5" or "1 2 3 / 0.5". The two ways do not mix.
func colorArgs(args string) (comps []string, alpha float64, commas, ok bool) {
	var alphaPart string
	var hasAlpha bool
	if commas = strings.Contains(args, ","); commas {
		comps = strings.Split(args, ",")
		if hasAlpha = len(comps) == 4; hasAlpha {
			alphaPart, comps = comps[3], comps[:3]
		}
		for i, c := range comps {
			comps[i] = strings.Trim(c, space)
		}
	} else {
		args, alphaPart, hasAlpha = strings.Cut(args, "/")
		comps = strings.FieldsFunc(args, func(r rune) bool { return strings.ContainsRune(space, r) })
	}
	if !hasAlpha {
		return comps, 1, commas, true
	}
	alphaPart = strings.Trim(alphaPart, space)
	alpha, ok = cssNumber(alphaPart, 1)
	return comps, alpha, commas, ok && !(commas && alphaPart == "none")
}

// number is how CSS writes one: Go also reads "nan", "1_000" and "1.".
var number = regexp.MustCompile(`^[+-]?(\d*\.)?\d+(e[+-]?\d+)?$`)

func cssNumber(s string, full float64) (float64, bool) {
	if s == "none" {
		return 0, true
	}
	scale := 1.0
	if p, isPct := strings.CutSuffix(s, "%"); isPct {
		s, scale = p, full/100
	}
	if !number.MatchString(s) {
		return 0, false
	}
	v, err := strconv.ParseFloat(s, 64)
	return v * scale, err == nil
}

func cssHue(s string) (float64, bool) {
	if s == "none" {
		return 0, true
	}
	scale := 1.0
	switch {
	case strings.Contains(s, "%"):
		return 0, false
	case strings.HasSuffix(s, "deg"):
		s = strings.TrimSuffix(s, "deg")
	case strings.HasSuffix(s, "grad"):
		s, scale = strings.TrimSuffix(s, "grad"), 0.9
	case strings.HasSuffix(s, "turn"):
		s, scale = strings.TrimSuffix(s, "turn"), 360
	case strings.HasSuffix(s, "rad"):
		s, scale = strings.TrimSuffix(s, "rad"), 180/math.Pi
	}
	v, ok := cssNumber(s, 360)
	return v * scale, ok && s != "none"
}

func clamp01(v float64) float64 { return math.Max(0, math.Min(1, v)) }

func hslToRGB(h, s, l float64) (r, g, b float64) {
	h = math.Mod(math.Mod(h, 360)+360, 360)
	f := func(n float64) float64 {
		k := math.Mod(n+h/30, 12)
		a := s * math.Min(l, 1-l)
		return l - a*math.Max(-1, math.Min(k-3, math.Min(9-k, 1)))
	}
	return f(0), f(8), f(4)
}

// FromOKLab is an OKLab color as sRGB, held to 0 to 1.
func FromOKLab(l, a, b float64) (float64, float64, float64) {
	l_ := l + 0.3963377774*a + 0.2158037573*b
	m_ := l - 0.1055613458*a - 0.0638541728*b
	s_ := l - 0.0894841775*a - 1.2914855480*b
	L, M, S := l_*l_*l_, m_*m_*m_, s_*s_*s_
	lr := 4.0767416621*L - 3.3077115913*M + 0.2309699292*S
	lg := -1.2684380046*L + 2.6097574011*M - 0.3413193965*S
	lb := -0.0041960863*L - 0.7034186147*M + 1.7076147010*S
	enc := func(v float64) float64 {
		v = clamp01(v)
		if v <= 0.0031308 {
			return 12.92 * v
		}
		return 1.055*math.Pow(v, 1/2.4) - 0.055
	}
	return enc(lr), enc(lg), enc(lb)
}

// Hex reads #rgb, #rgba, #rrggbb and #rrggbbaa.
func Hex(s string) (r, g, b, a float64, ok bool) {
	s = strings.TrimPrefix(strings.Trim(s, " \t"), "#")
	if len(s) == 3 || len(s) == 4 {
		long := make([]byte, 0, 8)
		for i := range len(s) {
			long = append(long, s[i], s[i])
		}
		s = string(long)
	}
	if len(s) == 6 {
		s += "ff"
	}
	v, err := hex.DecodeString(s)
	if err != nil || len(v) != 4 {
		return 0, 0, 0, 0, false
	}
	return float64(v[0]) / 255, float64(v[1]) / 255, float64(v[2]) / 255, float64(v[3]) / 255, true
}

// OKLab is an sRGB color in OKLab, the inverse of FromOKLab.
func OKLab(r, g, b float64) (l, a, bb float64) {
	dec := func(v float64) float64 {
		if v <= 0.04045 {
			return v / 12.92
		}
		return math.Pow((v+0.055)/1.055, 2.4)
	}
	r, g, b = dec(r), dec(g), dec(b)
	l_ := math.Cbrt(0.4122214708*r + 0.5363325363*g + 0.0514459929*b)
	m_ := math.Cbrt(0.2119034982*r + 0.6806995451*g + 0.1073969566*b)
	s_ := math.Cbrt(0.0883024619*r + 0.2817188376*g + 0.6299787005*b)
	return 0.2104542553*l_ + 0.7936177850*m_ - 0.0040720468*s_,
		1.9779984951*l_ - 2.4285922050*m_ + 0.4505937099*s_,
		0.0259040371*l_ + 0.7827717662*m_ - 0.8086757660*s_
}
