package uihost

import (
	"bytes"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/runtime/minify"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/internal/asciicase"
)

// shortenSheets joins served sheets for a page that also carries the app sheet
// giving tokens their values. Unless they are minified it only joins them.
func shortenSheets(sheets []string, tokens map[string]bool, minified bool) string {
	if !minified {
		return strings.Join(sheets, "\n")
	}
	return dropFallbacks(joinKitLayers(sheets), tokens)
}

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
	unsure, out := map[string]bool{}, map[string]bool{}
	clear := markUnsure(app, unsure)
	for _, e := range registry.All() {
		clear = markUnsure(e.StyleFn(theme), unsure) && clear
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

var cssEscapeRe = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`\\(?:[0-9a-fA-F]{1,6}(?:\r\n|\s)?|[^0-9a-fA-F])`)
})

func isWordByte(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_'
}

func isWordOrDashByte(c byte) bool {
	return isWordByte(c) || c == '-'
}

func hasUnsureKeywordPrefix(rest string) bool {
	for _, kw := range [...]string{"initial", "inherit", "unset", "revert"} {
		if len(rest) >= len(kw) && asciicase.EqualFold(rest[:len(kw)], kw) {
			return true
		}
	}
	return false
}

func isUnsureFuncBefore(s string, open int) bool {
	if open >= 2 && asciicase.EqualFold(s[open-2:open], "if") {
		return true
	}
	if open >= 3 && (asciicase.EqualFold(s[open-3:open], "var") || asciicase.EqualFold(s[open-3:open], "env")) {
		return true
	}
	if open >= 4 && asciicase.EqualFold(s[open-4:open], "attr") {
		return true
	}
	start := open
	for start > 0 && isWordOrDashByte(s[start-1]) {
		start--
	}
	dd := strings.Index(s[start:open], "--")
	return dd >= 0 && dd+2 < open-start
}

// isUnsureValue matches (?i)^\s*(?:$|initial|inherit|unset|revert)|(?:var|env|attr|if)\(|--[\w-]+\(.
func isUnsureValue(s string) bool {
	i := 0
	for i < len(s) && isASCIIWhite(s[i]) {
		i++
	}
	if i == len(s) || hasUnsureKeywordPrefix(s[i:]) {
		return true
	}
	for j := 0; j < len(s); j++ {
		if s[j] == '(' && isUnsureFuncBefore(s, j) {
			return true
		}
	}
	return false
}

// plainNames writes each escaped name character in css as itself.
func plainNames(css string) string {
	if strings.IndexByte(css, '\\') < 0 {
		return css
	}
	return cssEscapeRe().ReplaceAllStringFunc(css, func(escape string) string {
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

func cssTokenLen(css string, i int) int {
	switch css[i] {
	case '"', '\'':
		return scanQuotedCSSString(css, i)
	case '\\':
		if i+1 < len(css) && css[i+1] != ';' && css[i+1] != '\n' && css[i+1] != '\r' && css[i+1] != '\f' {
			return 2
		}
		return 0
	case '/':
		if i+1 < len(css) && css[i+1] == '*' {
			if end := strings.Index(css[i+2:], "*/"); end >= 0 {
				return end + 4
			}
		}
		return 0
	case 'u', 'U':
		return scanUnquotedCSSURL(css, i)
	}
	return 0
}

func scanQuotedCSSString(css string, i int) int {
	q := css[i]
	for j := i + 1; j < len(css); j++ {
		switch css[j] {
		case q:
			return j - i + 1
		case '\\':
			j++
			if j >= len(css) {
				return 0
			}
		case '\n', '\r', '\f':
			return 0
		}
	}
	return 0
}

func isUnquotedURLStop(c byte) bool {
	return isASCIIWhite(c) || c == '"' || c == '\'' || c == '(' || c == ')' || c <= 0x1f || c == 0x7f
}

func isCSSLineBreak(c byte) bool {
	return c == '\n' || c == '\r' || c == '\f'
}

func skipASCIIWhite(s string, i int) int {
	for i < len(s) && isASCIIWhite(s[i]) {
		i++
	}
	return i
}

func scanUnquotedCSSURL(css string, i int) int {
	if len(css)-i < 4 || !asciicase.EqualFold(css[i:i+4], "url(") {
		return 0
	}
	j := skipASCIIWhite(css, i+4)
	for j < len(css) {
		c := css[j]
		if c == '\\' {
			if j+1 >= len(css) || isCSSLineBreak(css[j+1]) {
				return 0
			}
			j += 2
			continue
		}
		if isUnquotedURLStop(c) {
			break
		}
		j++
	}
	j = skipASCIIWhite(css, j)
	if j < len(css) && css[j] == ')' {
		return j - i + 1
	}
	return 0
}

func isASCIIWhite(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f'
}

// wellFormed reports whether css closes all it opens, so no part hides another.
func wellFormed(css string) bool {
	var stack [32]byte
	closers := stack[:0]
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
			n := cssTokenLen(css, i)
			if n == 0 {
				return false
			}
			i += n - 1
		}
	}
	return len(closers) == 0
}

func containsFoldASCII(s, sub string) bool {
	if len(sub) == 0 || len(s) < len(sub) {
		return false
	}
	c0 := sub[0]
	u0 := c0 - ('a' - 'A')
	for i := 0; i <= len(s)-len(sub); i++ {
		if (s[i] == c0 || s[i] == u0) && asciicase.EqualFold(s[i:i+len(sub)], sub) {
			return true
		}
	}
	return false
}

func skipCSSVendorPrefix(css string, i int) int {
	if i >= len(css) || css[i] != '-' {
		return i
	}
	j := i + 1
	for j < len(css) && isWordByte(css[j]) {
		j++
	}
	if j > i+1 && j < len(css) && css[j] == '-' {
		return j + 1
	}
	return i
}

func skipCSSBlockComment(css string, i int) int {
	if i+1 < len(css) && css[i+1] == '*' {
		if end := strings.Index(css[i+2:], "*/"); end >= 0 {
			return i + end + 4
		}
	}
	return i + 1
}

// matchKeyframesPrelude matches (?is)@(?:-\w+-)?keyframes\b... up to the opening '{'.
func matchKeyframesPrelude(css string, at int) (int, bool) {
	i := skipCSSVendorPrefix(css, at+1)
	const kw = "keyframes"
	if len(css)-i < len(kw) || !asciicase.EqualFold(css[i:i+len(kw)], kw) {
		return 0, false
	}
	i += len(kw)
	if i < len(css) && isWordByte(css[i]) {
		return 0, false
	}
	for i < len(css) {
		switch css[i] {
		case '{':
			return i, true
		case '"', '\'':
			i = skipString(css, i)
		case '/':
			i = skipCSSBlockComment(css, i)
		default:
			i++
		}
	}
	return i, true
}

func markDeclaredInBlock(block string, unsure map[string]bool) {
	for i := 0; i < len(block); {
		k := strings.Index(block[i:], "--")
		if k < 0 {
			return
		}
		start := i + k + 2
		j := start
		for j < len(block) && isWordOrDashByte(block[j]) {
			j++
		}
		if j == start {
			i = start
			continue
		}
		next := skipSpaceAndComments(block, j)
		if next < len(block) && block[next] == ':' {
			unsure[block[start:j]] = true
		}
		i = j
	}
}

// markAnimated adds each custom property that an @keyframes in css declares.
func markAnimated(css string, unsure map[string]bool) {
	if !containsFoldASCII(css, "keyframes") {
		return
	}
	for i := 0; i < len(css); {
		k := strings.IndexByte(css[i:], '@')
		if k < 0 {
			return
		}
		at := i + k
		brace, ok := matchKeyframesPrelude(css, at)
		if !ok {
			i = at + 1
			continue
		}
		end, _ := matchPair(css, brace, '{', '}')
		markDeclaredInBlock(css[brace:max(end, brace)], unsure)
		i = max(brace, at+1)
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
			return !isUnsureValue(css[:i])
		case '!':
			return false
		case '"', '\'':
			i = skipString(css, i)
		case '\\':
			i += 2
		case '/':
			i = max(skipSpaceAndComments(css, i), i+1)
		case '(', '[', '{':
			end, ok := matchPair(css, i, css[i], closingPair(css[i]))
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

func closingPair(open byte) byte {
	if open == '(' {
		return ')'
	}
	return open + 2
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
	if ok && !strings.ContainsAny(css[end:closing], "!;") && !isUnsureValue(css[end+1:closing]) {
		return end, closing
	}
	return end, end
}
