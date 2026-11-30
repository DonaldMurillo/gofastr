package textsafe

import "unicode/utf8"

// truncateMarker ends a string Truncate cut.
const truncateMarker = " … (truncated)"

// Truncate caps s at max bytes, cut on a rune boundary and ending in
// " … (truncated)" only when max exceeds the marker's byte length.
func Truncate(s string, max int) string {
	if max <= 0 {
		return ""
	}
	if len(s) <= max {
		return s
	}
	if max <= len(truncateMarker) {
		return s[:runeCut(s, max)]
	}
	return s[:runeCut(s, max-len(truncateMarker))] + truncateMarker
}

func runeCut(s string, n int) int {
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return n
}
