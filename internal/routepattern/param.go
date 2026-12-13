package routepattern

import "strings"

// CutUnroutable truncates s at the first CR, LF, NUL, backslash, "." or
// ".." segment, the bytes a routed path cannot carry. The HTTP router and
// the screen router cut their params with it.
func CutUnroutable(s string) string {
	for i := range len(s) {
		switch c := s[i]; {
		case c == '\n' || c == '\r' || c == 0 || c == '\\':
			return s[:i]
		case c == '.' && isDotSegment(s, i):
			return s[:i]
		}
	}
	return s
}

// isDotSegment reports whether s[i:] opens a "." or ".." segment: bounded
// by "/" or the start before it and by "/", "\" or the end after it.
func isDotSegment(s string, i int) bool {
	if i > 0 && s[i-1] != '/' {
		return false
	}
	rest := s[i:]
	switch {
	case rest == ".", strings.HasPrefix(rest, "./"), strings.HasPrefix(rest, `.\`):
		return true
	case rest == "..", strings.HasPrefix(rest, "../"), strings.HasPrefix(rest, `..\`):
		return true
	}
	return false
}
