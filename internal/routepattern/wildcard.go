package routepattern

import "strings"

// Wildcard reads a brace-wrapped route segment and separates its name and catch-all suffix.
func Wildcard(segment string) (name string, catchAll, ok bool) {
	if len(segment) < 2 || segment[0] != '{' || segment[len(segment)-1] != '}' {
		return "", false, false
	}
	name, catchAll = strings.CutSuffix(segment[1:len(segment)-1], "...")
	return name, catchAll, true
}
