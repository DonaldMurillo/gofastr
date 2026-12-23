package uihost

import (
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/runtime/minify"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
)

// shortenSheets joins served sheets for a page that also carries the app sheet
// giving tokens their values. Without minify.Enabled it only joins them.
func shortenSheets(sheets []string, tokens map[string]bool) string {
	if !minify.Enabled() {
		return strings.Join(sheets, "\n")
	}
	return dropFallbacks(joinKitLayers(sheets), tokens)
}

// joinKitLayers puts each run of kit sheets in one layer block.
func joinKitLayers(sheets []string) string {
	head := minify.CSS(registry.CSSLayerOrder + "@layer gofastr-kit{")
	b := borrowBuilder()
	defer returnBuilder(b)
	open := false
	for _, css := range sheets {
		end, kit := 0, strings.HasPrefix(css, head) && strings.HasSuffix(css, "}}")
		if kit {
			end, kit = matchBrace(css, len(head)-1)
			kit = kit && end == len(css)-1
		}
		switch {
		case kit && open:
			b.WriteString(css[len(head):end])
		case kit:
			b.WriteString(css[:end])
		default:
			if open {
				b.WriteString("}\n")
			}
			b.WriteString(css)
			b.WriteByte('\n')
		}
		open = kit
	}
	if open {
		b.WriteByte('}')
	}
	return b.String()
}

// plainTokens returns the names of the theme's tokens that app, the app sheet
// declaring them, and every registered sheet leave with a value of their own.
func plainTokens(theme style.Theme, app string) map[string]bool {
	unsure := map[string]bool{}
	markUnsure(app, unsure)
	hash := style.ThemeHash(theme)
	for _, e := range registry.All() {
		markUnsure(e.ServedCSSForHash(theme, hash), unsure)
	}
	out := map[string]bool{}
	for name := range style.ThemeToTokens(theme) {
		if !unsure[name] {
			out[name] = true
		}
	}
	return out
}

// unsureValue matches a custom property's value that can send var() to its
// fallback: none, a CSS-wide keyword, or one read from somewhere else.
var unsureValue = regexp.MustCompile(`(?i)^\s*(?:$|initial|inherit|unset|revert)|(?:var|env|attr|if)\(|--[\w-]+\(`)

var cssEscape = regexp.MustCompile(`\\(?:[0-9a-fA-F]{1,6}\s?|[^0-9a-fA-F])`)

// plainNames writes each escaped name character in css as itself.
func plainNames(css string) string {
	return cssEscape.ReplaceAllStringFunc(css, func(escape string) string {
		code, err := strconv.ParseUint(strings.TrimSpace(escape[1:]), 16, 32)
		if err != nil {
			code = uint64(escape[1])
		}
		if code < utf8.RuneSelf && isClassByte(byte(code)) {
			return string(rune(code))
		}
		return escape
	})
}

// markUnsure adds each custom property that css gives such a value.
func markUnsure(css string, unsure map[string]bool) {
	css = plainNames(css)
	for at := 0; ; {
		k := strings.Index(css[at:], "--")
		if k < 0 {
			return
		}
		start := at + k + len("--")
		at = start
		for at < len(css) && isClassByte(css[at]) {
			at++
		}
		value, ok := strings.CutPrefix(strings.TrimLeft(css[at:], " \t\r\n"), ":")
		if ok && unsureValue.MatchString(value[:valueEnd(value)]) {
			unsure[css[start:at]] = true
		}
	}
}

// valueEnd returns where the declaration value css starts with ends.
func valueEnd(css string) int {
	for i := 0; i < len(css); {
		switch css[i] {
		case ';', '}':
			return i
		case '"', '\'':
			i = skipString(css, i)
		case '(', '[', '{':
			closer := map[byte]byte{'(': ')', '[': ']', '{': '}'}[css[i]]
			end, ok := matchPair(css, i, css[i], closer)
			if !ok {
				return len(css)
			}
			i = end + 1
		default:
			i++
		}
	}
	return len(css)
}

// dropFallbacks cuts the fallback from each var() whose token has a value.
func dropFallbacks(css string, hasValue map[string]bool) string {
	b := borrowBuilder()
	defer returnBuilder(b)
	last := 0
	for i := 0; i < len(css); {
		switch css[i] {
		case '"', '\'':
			i = skipString(css, i)
		case '\\':
			i += 2
		case 'u', 'U':
			i = max(urlEnd(css, i), i+1)
		case 'v':
			from, to := unusedFallback(css, i, hasValue)
			b.WriteString(css[last:from])
			last, i = to, to
		default:
			i++
		}
	}
	b.WriteString(css[last:])
	return b.String()
}

// unusedFallback returns the bounds of the fallback of a var() at i, its comma
// included. With nothing to cut, both are where the next read starts.
func unusedFallback(css string, i int, hasValue map[string]bool) (from, to int) {
	const open = "var(--"
	if !strings.HasPrefix(css[i:], open) || i > 0 && isClassByte(css[i-1]) {
		return i + 1, i + 1
	}
	end := i + len(open)
	for end < len(css) && isClassByte(css[end]) {
		end++
	}
	if end == len(css) || css[end] != ',' || !hasValue[css[i+len(open):end]] {
		return end, end
	}
	if closing, ok := matchPair(css, i+len("var"), '(', ')'); ok {
		return end, closing
	}
	return end, end
}
