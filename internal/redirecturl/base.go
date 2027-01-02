package redirecturl

import "strings"

// JoinBase adds a mount path to a site's base URL, once: a base whose own
// path already ends in it is returned as it is.
func JoinBase(baseURL, basePath string) string {
	base, sub := strings.TrimRight(baseURL, "/"), strings.TrimRight(basePath, "/")
	_, rest, hasScheme := strings.Cut(base, "://")
	if !hasScheme {
		rest = base
	}
	_, own, _ := strings.Cut(rest, "/")
	if sub != "" && strings.HasSuffix("/"+own, sub) {
		return base
	}
	return base + sub
}
