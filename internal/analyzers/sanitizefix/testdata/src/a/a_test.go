package a

import "strings"

// A test's own scrub is not a boundary.
func stripInTest(s string) string {
	return strings.ReplaceAll(s, "../", "")
}
