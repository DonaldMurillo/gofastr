package names

import "strings"

// MarkerAlone reports whether the comment src[start:end] is the only text on the lines it spans; a byte order mark
// opening the file is not text.
func MarkerAlone(src string, start, end int) bool {
	if start < 0 || start > end || end > len(src) {
		return false
	}
	lineStart := strings.LastIndexByte(src[:start], '\n') + 1
	before := src[lineStart:start]
	if lineStart == 0 {
		before = strings.TrimPrefix(before, "\ufeff")
	}
	lineEnd := len(src)
	if i := strings.IndexByte(src[end:], '\n'); i >= 0 {
		lineEnd = end + i
	}
	return strings.TrimSpace(before) == "" && strings.TrimSpace(src[end:lineEnd]) == ""
}

// NextTextLine returns the offset of the first line after the one holding end that has any text, a comment-only
// line included: the line a marker standing alone covers. ok is false when no such line follows.
func NextTextLine(src string, end int) (offset int, ok bool) {
	if end < 0 || end > len(src) {
		return 0, false
	}
	i := strings.IndexByte(src[end:], '\n')
	if i < 0 {
		return 0, false
	}
	for off := end + i + 1; off < len(src); {
		line, _, _ := strings.Cut(src[off:], "\n")
		if strings.TrimSpace(line) != "" {
			return off, true
		}
		off += len(line) + 1
	}
	return 0, false
}
