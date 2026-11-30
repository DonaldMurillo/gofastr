// Package chromehref decides which chrome link is a concrete in-app route.
package chromehref

import (
	"net/url"
	"strings"
)

// Classify reports whether href is a concrete in-app route, with its path as written and decoded, query and fragment cut.
func Classify(href string) (escaped, decoded string, ok bool) {
	h := href
	if i := strings.IndexByte(h, '#'); i >= 0 {
		h = h[:i]
	}
	if i := strings.IndexByte(h, '?'); i >= 0 {
		h = h[:i]
	}
	if h == "" || !strings.HasPrefix(h, "/") {
		return "", "", false
	}
	d := h
	if u, err := url.PathUnescape(h); err == nil {
		d = u
	}
	if strings.HasPrefix(d, "//") || strings.Contains(d, `\`) {
		return "", "", false
	}
	for seg := range strings.SplitSeq(d, "/") {
		if strings.HasPrefix(seg, ":") || strings.ContainsAny(seg, "{<") {
			return "", "", false
		}
	}
	return h, d, true
}
