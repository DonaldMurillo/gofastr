package analyzers

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/framework/contracts"
)

var (
	reBarePx       = regexp.MustCompile(`(?:^|[\s,(])(-?\d*\.?\d+)px\b`)
	reBareTime     = regexp.MustCompile(`(?:^|[\s,])(\d*\.?\d+)(ms|s)\b`)
	reBareRing     = regexp.MustCompile(`(?:^|[\s,])(?:inset\s+)?0\s+0\s+0\s+(\d*\.?\d+)px\b`)
	reBorderSide   = regexp.MustCompile(`^border(?:-(?:top|right|bottom|left|inline|block)(?:-(?:start|end))?)?$`)
	reBorderWidth  = regexp.MustCompile(`^border(?:-(?:top|right|bottom|left|inline|block)(?:-(?:start|end))?)?-width$`)
	reBareLen      = regexp.MustCompile(`(?:^|[\s,(/*+-])(-?\d*\.?\d+)(px|rem)\b`)
	reBareEm       = regexp.MustCompile(`(?:^|[\s,(])(-?\d*\.?\d+)(px|rem|em)\b`)
	reBareNumber   = regexp.MustCompile(`^\s*(\d*\.?\d+)\s*(?:!important)?\s*$`)
	reBareColor    = regexp.MustCompile(`#[0-9a-fA-F]{3,8}\b|\b(?:rgba?|hsla?|oklch|oklab|lab|lch|hwb)\(|\b(?:white|black)\b`)
	reSpacingProp  = regexp.MustCompile(`^(?:padding|margin|scroll-(?:margin|padding))(?:-(?:top|right|bottom|left|inline|block)(?:-(?:start|end))?)?$|^(?:grid-)?(?:row-|column-)?gap$`)
	reFontSize     = regexp.MustCompile(`(?:^|\s)(-?\d*\.?\d+)(px|rem)\b`)
	reFontLeading  = regexp.MustCompile(`/\s*(\d*\.?\d+)(px|rem|em|%)?(?:\s|$)`)
	reFontWeight   = regexp.MustCompile(`^(?:[1-9]\d{0,2}|1000|bold|normal)$`)
	rePositionProp = regexp.MustCompile(`^(?:top|right|bottom|left|inset(?:-(?:inline|block)(?:-(?:start|end))?)?)$`)
	reSizeProp     = regexp.MustCompile(`^(?:(?:min|max)-)?(?:width|height|inline-size|block-size)$|^flex-basis$`)
	reColorProp    = regexp.MustCompile(`^(?:color|background(?:-color|-image)?|(?:border(?:-(?:top|right|bottom|left|inline|block)(?:-(?:start|end))?)?-)?color|outline(?:-color)?|fill|stroke|caret-color|accent-color|text-decoration(?:-color)?|column-rule(?:-color)?|text-shadow|border(?:-(?:top|right|bottom|left|inline|block)(?:-(?:start|end))?)?)$`)
)

func matchCSSFuncPrefix(s string) string {
	if strings.HasPrefix(s, "var(") {
		return "var("
	}
	if strings.HasPrefix(s, "calc(") {
		return "calc("
	}
	return ""
}

func skipParenSpan(v string, start int) int {
	depth, j := 1, start
	for j < len(v) && depth > 0 {
		if v[j] == '(' {
			depth++
		} else if v[j] == ')' {
			depth--
		}
		j++
	}
	return j
}

func stripVarSpans(v string) string {
	var b strings.Builder
	for i := 0; i < len(v); {
		if fn := matchCSSFuncPrefix(v[i:]); fn != "" {
			j := skipParenSpan(v, i+len(fn))
			if fn == "calc(" && !strings.Contains(v[i:j], "var(") {
				b.WriteString(v[i:j])
			} else {
				b.WriteByte(' ')
			}
			i = j
			continue
		}
		b.WriteByte(v[i])
		i++
	}
	return b.String()
}

func nonZeroPx(v string) (string, bool) {
	for _, m := range reBarePx.FindAllStringSubmatch(v, -1) {
		if n, err := strconv.ParseFloat(m[1], 64); err == nil && n != 0 {
			return m[1] + "px", true
		}
	}
	return "", false
}

func lengthOver1(v string) (string, bool) {
	for _, m := range reBareLen.FindAllStringSubmatch(v, -1) {
		n, err := strconv.ParseFloat(m[1], 64)
		if err != nil {
			continue
		}
		if m[2] == "rem" {
			n *= 16
		}
		if n > 1 || n < -1 {
			return m[1] + m[2], true
		}
	}
	return "", false
}

func valueWords(v string) []string {
	v = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(v), "!important"))
	return strings.FieldsFunc(v, func(r rune) bool { return r == ' ' || r == '\t' || r == '\n' || r == ',' })
}

const (
	weightWant = "--font-weight-normal / --font-weight-medium / --font-weight-semibold / --font-weight-bold (an off-step weight is calc(var(--font-weight-semibold, 600) + 50))"
	easingWant = "--easing-ease-out / --easing-ease-in / --easing-ease-in-out / --easing-spring (linear and steps() pass)"
)

func fontShorthand(v string) (lit, want string, ok bool) {
	if m := reFontSize.FindStringSubmatch(v); m != nil {
		return m[1] + m[2], "--text-* (font: var(--text-sm, 0.875rem)/var(--leading-snug, 1.4) var(--font-body))", true
	}
	if m := reFontLeading.FindStringSubmatch(v); m != nil && (m[2] != "" || m[1] != "0" && m[1] != "1") {
		return "/" + m[1] + m[2], "--leading-* (font: var(--text-sm, 0.875rem)/var(--leading-snug, 1.4) var(--font-body))", true
	}
	for _, w := range valueWords(v) {
		if w != "normal" && reFontWeight.MatchString(w) {
			return w, weightWant, true
		}
	}
	return "", "", false
}

func scaleLiteral(prop, v string) (lit, want string, ok bool) {
	if lit, want, ok = scaleLengthLiteral(prop, v); ok {
		return lit, want, true
	}
	if lit, want, ok = scaleTypographyLiteral(prop, v); ok {
		return lit, want, true
	}
	if lit, want, ok = scaleEffectLiteral(prop, v); ok {
		return lit, want, true
	}
	if reColorProp.MatchString(prop) {
		if c := reBareColor.FindString(v); c != "" {
			return c, "--color-* or a --ui-* knob", true
		}
	}
	return "", "", false
}

func scaleLengthLiteral(prop, v string) (string, string, bool) {
	switch {
	case reSpacingProp.MatchString(prop):
		if l, hit := lengthOver1(v); hit {
			return l, "--spacing-* (an off-step gap is calc(var(--spacing-sm, 4px) * n))", true
		}
	case rePositionProp.MatchString(prop):
		if l, hit := lengthOver1(v); hit {
			return l, "--spacing-* or a --ui-<component>-<part> knob", true
		}
	case reSizeProp.MatchString(prop):
		if l, hit := lengthOver1(v); hit {
			return l, "a --ui-<component>-<part> knob or a --size-* token", true
		}
	}
	return "", "", false
}

func scaleTypographyLiteral(prop, v string) (string, string, bool) {
	switch prop {
	case "font-size":
		if m := reBareLen.FindStringSubmatch(v); m != nil {
			return m[1] + m[2], "--text-* (an off-step size is calc(var(--text-sm, 0.875rem) * n))", true
		}
	case "font":
		return fontShorthand(v)
	case "font-weight":
		if w := valueWords(v); len(w) == 1 && reFontWeight.MatchString(w[0]) {
			return w[0], weightWant, true
		}
	case "line-height":
		return scaleLineHeight(v)
	case "letter-spacing":
		return scaleLetterSpacing(v)
	}
	return "", "", false
}

func scaleLineHeight(v string) (string, string, bool) {
	if m := reBareNumber.FindStringSubmatch(v); m != nil && m[1] != "0" && m[1] != "1" {
		return m[1], "--leading-tight / --leading-snug / --leading-normal / --leading-relaxed", true
	}
	if l, hit := lengthOver1(v); hit {
		return l, "--leading-* or a --ui-* knob", true
	}
	return "", "", false
}

func scaleLetterSpacing(v string) (string, string, bool) {
	for _, m := range reBareEm.FindAllStringSubmatch(v, -1) {
		if n, err := strconv.ParseFloat(m[1], 64); err == nil && n != 0 {
			return m[1] + m[2], "--tracking-tighter / --tracking-tight / --tracking-snug / --tracking-wide / --tracking-wider", true
		}
	}
	return "", "", false
}

func scaleEffectLiteral(prop, v string) (string, string, bool) {
	switch prop {
	case "opacity":
		if m := reBareNumber.FindStringSubmatch(v); m != nil {
			if n, err := strconv.ParseFloat(m[1], 64); err == nil && n > 0 && n < 1 {
				return m[1], "--opacity-faint / --opacity-disabled / --opacity-muted", true
			}
		}
	case "box-shadow":
		if c := reBareColor.FindString(v); c != "" {
			return c, "--shadow-* (a hairline is var(--stroke-thin))", true
		}
		if l, hit := lengthOver1(v); hit {
			return l, "--shadow-* (a hairline is var(--stroke-thin))", true
		}
	}
	return "", "", false
}

func bareThemeLiteral(prop, value string, scale bool) (lit, want string, ok bool) {
	v := stripVarSpans(value)
	if scale {
		if lit, want, ok = scaleLiteral(prop, v); ok {
			return lit, want, true
		}
	}
	if lit, want, ok = bareStrokeLiteral(prop, v); ok {
		return lit, want, true
	}
	if strings.HasSuffix(prop, "radius") && strings.HasPrefix(prop, "border") {
		return bareRadiusLiteral(v)
	}
	return bareTimingOrZLiteral(prop, v)
}

func bareStrokeLiteral(prop, v string) (string, string, bool) {
	switch {
	case reBorderSide.MatchString(prop), reBorderWidth.MatchString(prop), prop == "outline-width", prop == "column-rule-width":
		if l, hit := nonZeroPx(v); hit {
			return l, "--stroke-thin / --stroke-thick", true
		}
	case prop == "outline":
		if l, hit := nonZeroPx(v); hit {
			return l, "--stroke-focus", true
		}
	case prop == "outline-offset":
		if l, hit := nonZeroPx(v); hit {
			return l, "--stroke-focus-offset", true
		}
	case prop == "box-shadow":
		for _, m := range reBareRing.FindAllStringSubmatch(v, -1) {
			if n, err := strconv.ParseFloat(m[1], 64); err == nil && n != 0 {
				return m[1] + "px ring", "--stroke-thin / --stroke-focus", true
			}
		}
	}
	return "", "", false
}

func bareRadiusLiteral(v string) (string, string, bool) {
	for _, m := range reBareLen.FindAllStringSubmatch(v, -1) {
		n, err := strconv.ParseFloat(m[1], 64)
		if m[2] == "rem" {
			n *= 16
		}
		if err != nil || n == 0 {
			continue
		}
		if n >= 999 {
			return m[1] + m[2], "--radii-full", true
		}
		return m[1] + m[2], "--radii-sm / --radii-md / --radii-lg / --radii-xl (an off-step radius is a calc() over one)", true
	}
	return "", "", false
}

func bareTimingOrZLiteral(prop, v string) (string, string, bool) {
	switch prop {
	case "transition", "transition-duration", "transition-delay", "animation", "animation-duration":
		if lit, ok := bareDuration(v); ok {
			return lit, "--duration-fast / --duration-normal / --duration-slow", true
		}
		if lit, ok := bareEasing(v); ok {
			return lit, easingWant, true
		}
	case "transition-timing-function", "animation-timing-function":
		if lit, ok := bareEasing(v); ok {
			return lit, easingWant, true
		}
	case "z-index":
		if n, err := strconv.Atoi(strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(v), "!important"))); err == nil && n > 10 {
			return strconv.Itoa(n), "--z-dropdown / --z-sticky / --z-modal / --z-popover / --z-toast", true
		}
	}
	return "", "", false
}

func bareDuration(v string) (string, bool) {
	for _, m := range reBareTime.FindAllStringSubmatch(v, -1) {
		n, err := strconv.ParseFloat(m[1], 64)
		if err != nil {
			continue
		}
		if m[2] == "s" {
			n *= 1000
		}
		if n > 0 && n <= 500 {
			return m[1] + m[2], true
		}
	}
	return "", false
}

func bareEasing(v string) (string, bool) {
	for _, w := range valueWords(v) {
		switch {
		case w == "ease", w == "ease-in", w == "ease-out", w == "ease-in-out":
			return w, true
		case strings.HasPrefix(w, "cubic-bezier("):
			return "cubic-bezier()", true
		}
	}
	return "", false
}

func checkBareThemeLiterals(rel string, lineNo int, decls []cssDeclaration, orig string, devSurface bool) []contracts.Diagnostic {
	var out []contracts.Diagnostic
	for _, decl := range decls {
		if strings.HasPrefix(decl.property, "--") {
			continue
		}
		if lit, want, ok := bareThemeLiteral(decl.property, decl.value, !devSurface); ok {
			out = append(out, contracts.Diagnostic{
				RuleID: contracts.RuleBareThemeLiteral, File: rel, Line: lineNo,
				Message: fmt.Sprintf("%s: %s is a bare literal a theme cannot reach; read %s with this value as the fallback (var(--stroke-thin, 1px), var(--ui-menu-width, 12rem), …)",
					decl.property, lit, want),
				Snippet: strings.TrimSpace(orig),
			})
		}
	}
	return out
}
