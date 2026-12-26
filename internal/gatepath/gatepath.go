// Package gatepath decides whether a request path sits under one of the
// prefixes a loopback host's session gate lets through.
package gatepath

import (
	"fmt"
	"net/http"
	"path"

	"strings"

	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/internal/lazyre"
)

var rePrefix = lazyre.Pattern{Expr: `^(?:/[A-Za-z0-9._~-]+)+$`}

// Validate refuses a prefix the gate cannot match safely; field names the
// setting in the error.
func Validate(field, prefix string) error {
	if !rePrefix.MatchString(prefix) || path.Clean(prefix) != prefix {
		return fmt.Errorf("%s entry %q must be an absolute path such as /api: ASCII letters, digits, '.', '_', '~' and '-' in each segment, no trailing slash, no empty, '.' or '..' segment", field, prefix)
	}
	if prefix == "/__gofastr" || strings.HasPrefix(prefix, "/__gofastr/") {
		return fmt.Errorf("%s entry %q is under /__gofastr/, the framework's own routes, which always stay behind the gate", field, prefix)
	}
	return nil
}

// Open reports whether the path the router dispatches r to (RoutedPath) is
// one of prefixes or below it, refusing any path the router could resolve
// differently.
func Open(r *http.Request, prefixes []string) bool {
	if len(prefixes) == 0 || r.URL == nil || r.URL.RawPath != "" {
		return false
	}
	p := RoutedPath(r)
	if p == "" || p[0] != '/' {
		return false
	}
	c := path.Clean(p)
	if c != p && c+"/" != p {
		return false
	}
	for _, pre := range prefixes {
		if c == pre || strings.HasPrefix(c, pre+"/") {
			return true
		}
	}
	return false
}

// RoutedPath is the path the router dispatches r to. With path locales the
// router strips a /<tag>/ segment of a locale other than the default (that
// one it redirects instead) before it routes, so a gate outside the router
// judges that stripped path, read off the path itself; once the router
// stripped it the path stands.
func RoutedPath(r *http.Request) string {
	if r.URL == nil {
		return ""
	}
	set, _, ok := i18n.PathLocale(r.Context())
	if !ok || i18n.PathLocaleStripped(r.Context()) {
		return r.URL.Path
	}
	tag, rest := set.Split(r.URL.Path)
	if tag == "" || tag == set.Default {
		return r.URL.Path
	}
	return rest
}
