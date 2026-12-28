package headerlist

import (
	"iter"
	"net/textproto"
	"strings"
)

// ETags yields each element of an If-Match or If-None-Match list: an
// entity tag with its W/ prefix if any, or "*". It stops at the first
// malformed element.
func ETags(list string) iter.Seq[string] {
	return func(yield func(string) bool) {
		for {
			list = textproto.TrimString(list)
			switch {
			case list == "":
				return
			case list[0] == ',':
				list = list[1:]
			case list[0] == '*':
				if !yield("*") {
					return
				}
				list = list[1:]
			default:
				tag, rest, ok := scanETag(list)
				if !ok || !yield(tag) {
					return
				}
				list = rest
			}
		}
	}
}

// ETagListMatch reports whether list names "*" or a tag matching etag,
// by weak comparison when weak is set and strong comparison otherwise
// (RFC 9110 section 8.8.3.2).
func ETagListMatch(list, etag string, weak bool) bool {
	for tag := range ETags(list) {
		if tag == "*" || ETagMatch(tag, etag, weak) {
			return true
		}
	}
	return false
}

// ETagMatch compares two entity tags. Weak comparison ignores W/; strong
// comparison needs both tags strong and equal. An empty current matches
// nothing.
func ETagMatch(tag, current string, weak bool) bool {
	if current == "" || tag == "" {
		return false
	}
	if weak {
		return strings.TrimPrefix(tag, "W/") == strings.TrimPrefix(current, "W/")
	}
	return tag == current && tag[0] == '"'
}

func scanETag(s string) (tag, rest string, ok bool) {
	start := len(s) - len(strings.TrimPrefix(s, "W/"))
	if len(s) < start+2 || s[start] != '"' {
		return "", "", false
	}
	for i := start + 1; i < len(s); i++ {
		switch c := s[i]; {
		case c == '"':
			return s[:i+1], s[i+1:], true
		case c == 0x21 || c >= 0x23 && c <= 0x7E || c >= 0x80:
		default:
			return "", "", false
		}
	}
	return "", "", false
}
