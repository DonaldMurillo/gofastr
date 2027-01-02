package uihost

import (
	"bytes"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/runtime/minify"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/lazyre"
)

var (
	kitLayerHeadOnce sync.Once
	kitLayerHeadStr  string
)

func kitLayerHead() string {
	kitLayerHeadOnce.Do(func() {
		kitLayerHeadStr = minify.CSS(registry.CSSLayerOrder + "@layer gofastr-kit{")
	})
	return kitLayerHeadStr
}

type shortSheet struct {
	version string
	css     string
	kitBody string // inner body without head/trailing '}' when isKit is true
	isKit   bool
}

func shortenSingleSheet(css string, tokens map[string]bool) shortSheet {
	short := dropFallbacks(css, tokens)
	head := kitLayerHead()
	if strings.HasPrefix(short, head) && strings.HasSuffix(short, "}}") {
		if end, ok := matchBrace(short, len(head)-1); ok && end == len(short)-1 {
			return shortSheet{css: short, kitBody: short[len(head):end], isKit: true}
		}
	}
	return shortSheet{css: short}
}

func joinShortSheets(sheets []shortSheet) string {
	head := kitLayerHead()
	b := borrowBuilder()
	defer returnBuilder(b)
	total := 0
	for i := range sheets {
		total += len(sheets[i].css) + 1
	}
	b.Grow(total)
	open := false
	for i := range sheets {
		s := &sheets[i]
		switch {
		case s.isKit && open:
			b.WriteString(s.kitBody)
		case s.isKit:
			b.WriteString(head)
			b.WriteString(s.kitBody)
		default:
			if open {
				b.WriteString("}\n")
			}
			b.WriteString(s.css)
			b.WriteByte('\n')
		}
		open = s.isKit
	}
	if open {
		b.WriteByte('}')
	}
	return b.String()
}

// shortenSheets joins served sheets for a page that also carries the app sheet
// giving tokens their values. Unless they are minified it only joins them.
func shortenSheets(sheets []string, tokens map[string]bool, minified bool) string {
	if !minified {
		return strings.Join(sheets, "\n")
	}
	return dropFallbacks(joinKitLayers(sheets), tokens)
}

func joinKitLayers(sheets []string) string {
	head := kitLayerHead()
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
	unsure, out := map[string]bool{}, map[string]bool{}
	clear := markUnsure(app, unsure)
	hash := style.ThemeHash(theme)
	for _, e := range registry.All() {
		clear = markUnsure(e.ServedCSSNoCache(theme, hash), unsure) && clear
	}
	if !clear {
		return out
	}
	for name := range style.ThemeToTokens(theme) {
		if !unsure[name] {
			out[name] = true
		}
	}
	return out
}

var (
	// unsureValue matches a value that can send var() to its fallback.
	unsureValue = lazyre.Pattern{Expr: `(?i)^\s*(?:$|initial|inherit|unset|revert)|(?:var|env|attr|if)\(|--[\w-]+\(`}
	cssEscape   = lazyre.Pattern{Expr: `\\(?:[0-9a-fA-F]{1,6}(?:\r\n|\s)?|[^0-9a-fA-F])`}
	// cssToken matches a whole string, escape, comment or unquoted URL.
	cssToken  = lazyre.Pattern{Expr: `(?s)^(?:"(?:[^"\\\n\r\f]|\\.)*"|'(?:[^'\\\n\r\f]|\\.)*'|\\[^;\n\r\f]|/\*.*?\*/|(?i:url)\(\s*(?:[^\s"'(\\)\x00-\x1f\x7f]|\\[^\n\r\f])*\s*\))`}
	keyframes = lazyre.Pattern{Expr: `(?is)@(?:-\w+-)?keyframes\b(?:"(?:[^"\\]|\\.)*"|'(?:[^'\\]|\\.)*'|/\*.*?\*/|[^{"'])*`}
	declared  = lazyre.Pattern{Expr: `(?s)--([\w-]+)(?:\s|/\*.*?\*/)*:`}
)

// plainNames writes each escaped name character in css as itself.
func plainNames(css string) string {
	if strings.IndexByte(css, '\\') < 0 {
		return css
	}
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

// wellFormed reports whether css closes all it opens, so no part hides another.
func wellFormed(css string) bool {
	var closers []byte
	for i := 0; i < len(css); i++ {
		switch c := css[i]; {
		case c == '(':
			closers = append(closers, ')')
		case c == '[' || c == '{':
			closers = append(closers, c+2)
		case c == ')' || c == ']' || c == '}':
			if !bytes.HasSuffix(closers, []byte{c}) {
				return false
			}
			closers = closers[:len(closers)-1]
		case c == '"' || c == '\'' || c == '\\' || strings.HasPrefix(css[i:], "/*") || urlEnd(css, i) > i:
			token := cssToken.FindString(css[i:])
			if token == "" {
				return false
			}
			i += len(token) - 1
		}
	}
	return len(closers) == 0
}

func containsASCIIFold(s, sub string) bool {
	if len(sub) > len(s) {
		return false
	}
	firstLo, firstHi := sub[0], sub[0]
	if firstLo >= 'a' && firstLo <= 'z' {
		firstHi = firstLo - 'a' + 'A'
	}
	for i := 0; i <= len(s)-len(sub); i++ {
		if (s[i] == firstLo || s[i] == firstHi) && strings.EqualFold(s[i:i+len(sub)], sub) {
			return true
		}
	}
	return false
}

// markAnimated adds each custom property that an @keyframes in css declares.
func markAnimated(css string, unsure map[string]bool) {
	if !containsASCIIFold(css, "keyframes") {
		return
	}
	for _, at := range keyframes.Get().FindAllStringIndex(css, -1) {
		end, _ := matchPair(css, at[1], '{', '}')
		for _, m := range declared.FindAllStringSubmatch(css[at[1]:max(end, at[1])], -1) {
			unsure[m[1]] = true
		}
	}
}

// markUnsure adds each custom property that css can leave without a value. It
// returns false when css is not wellFormed, so any could be.
func markUnsure(css string, unsure map[string]bool) bool {
	css = plainNames(css)
	if !wellFormed(css) {
		return false
	}
	markAnimated(css, unsure)
	for at := 0; ; {
		k := strings.Index(css[at:], "--")
		if k < 0 {
			return true
		}
		start := at + k + len("--")
		at = start
		for at < len(css) && isClassByte(css[at]) {
			at++
		}
		name := css[start:at]
		next := skipSpaceAndComments(css, at)
		if next == len(css) {
			return true
		}
		if css[next] == '{' || css[next] == ':' && !sureValue(css[skipSpaceAndComments(css, next+1):]) {
			unsure[name] = true
		}
	}
}

// sureValue reports whether the declaration value css starts with stands alone.
func sureValue(css string) bool {
	for i := 0; i < len(css); {
		switch css[i] {
		case ';', '}':
			return !unsureValue.MatchString(css[:i])
		case '!':
			return false
		case '"', '\'':
			i = skipString(css, i)
		case '\\':
			i += 2
		case '/':
			i = max(skipSpaceAndComments(css, i), i+1)
		case '(', '[', '{':
			end, ok := matchPair(css, i, css[i], map[byte]byte{'(': ')', '[': ']', '{': '}'}[css[i]])
			if !ok {
				return false
			}
			i = end + 1
		default:
			i++
		}
	}
	return false
}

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
	closing, ok := matchPair(css, i+len("var"), '(', ')')
	if ok && !strings.ContainsAny(css[end:closing], "!;") && !unsureValue.MatchString(css[end+1:closing]) {
		return end, closing
	}
	return end, end
}
