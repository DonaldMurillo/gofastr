package a

import (
	"regexp"
	"strings"
)

var quotedRe = regexp.MustCompile(`'[^']*'`)

// A two-character literal can be rebuilt by its neighbours.
func stripArrows(s string) string {
	return strings.ReplaceAll(s, "<>", "") // want `sanitizefix: stripArrows removes a multi-character match in one pass`
}

// An empty byte slice is an empty replacement.
func scrubTags(b []byte) []byte {
	return anyTagRe.ReplaceAll(b, []byte{}) // quiet: <[^>]+> is delimited
}

func scrubScripts(b []byte) []byte {
	return scriptTagRe.ReplaceAll(b, []byte{}) // want `sanitizefix: scrubScripts removes a multi-character match in one pass`
}

// A delimited pattern whose two ends are the same character is not
// provably idempotent.
func stripQuoted(s string) string {
	return quotedRe.ReplaceAllString(s, "") // want `sanitizefix: stripQuoted removes a multi-character match in one pass`
}
