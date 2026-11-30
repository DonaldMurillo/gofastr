// Package samepath decides whether a string is a same-origin absolute path.
package samepath

import (
	"net/url"
	"strings"
	"unicode"
)

// Valid reports whether p is an absolute path on the page's own origin, with
// an optional query and no fragment, backslash, control character or dot
// segment, before or after percent-decoding.
func Valid(p string) bool {
	if !rooted(p) || strings.ContainsAny(p, `\#`) || hasControl(p) {
		return false
	}
	raw, _, _ := strings.Cut(p, "?")
	decoded, err := url.PathUnescape(raw)
	if err != nil || !rooted(decoded) || strings.ContainsRune(decoded, '\\') || hasControl(decoded) {
		return false
	}
	for _, form := range []string{raw, decoded} {
		for seg := range strings.SplitSeq(form, "/") {
			if seg == "." || seg == ".." {
				return false
			}
		}
	}
	return true
}

func rooted(p string) bool { return strings.HasPrefix(p, "/") && !strings.HasPrefix(p, "//") }

func hasControl(s string) bool { return strings.IndexFunc(s, unicode.IsControl) >= 0 }
