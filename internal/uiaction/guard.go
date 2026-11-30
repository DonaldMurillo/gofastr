package uiaction

import "strings"

// SameOriginPath reports whether p is a path on the page's own origin.
func SameOriginPath(p string) bool {
	return strings.HasPrefix(p, "/") && !strings.HasPrefix(p, "//") && !strings.ContainsRune(p, '\\')
}

// ReservedSignalName reports whether the runtime refuses every write to name.
func ReservedSignalName(name string) bool {
	return name == "__proto__" || name == "constructor" || name == "prototype"
}
