// Package samepath decides whether a string is a same-origin absolute path.
package samepath

import (
	"net/url"
	"strings"
	"unicode"
)

// SameOrigin reports whether p, used as a link or fetch target, stays on the
// page's own origin: one leading slash and no backslash or control character,
// before or after percent-decoding its path. A query and fragment may follow.
func SameOrigin(p string) bool {
	if !rooted(p) || strings.ContainsRune(p, '\\') || hasControl(p) {
		return false
	}
	raw := p
	if i := strings.IndexAny(p, "?#"); i >= 0 {
		raw = p[:i]
	}
	decoded, err := url.PathUnescape(raw)
	return err == nil && rooted(decoded) && !strings.ContainsRune(decoded, '\\') && !hasControl(decoded)
}

// Valid reports whether p is SameOrigin and also a plain resource path: an
// optional query, and no fragment or dot segment, before or after
// percent-decoding.
func Valid(p string) bool {
	if strings.ContainsRune(p, '#') || !SameOrigin(p) {
		return false
	}
	raw, _, _ := strings.Cut(p, "?")
	decoded, _ := url.PathUnescape(raw)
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
