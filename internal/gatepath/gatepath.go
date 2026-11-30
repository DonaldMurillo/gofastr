// Package gatepath decides whether a request path sits under one of the
// prefixes a loopback host's session gate lets through.
package gatepath

import (
	"fmt"
	"net/http"
	"path"
	"regexp"
	"strings"
)

var rePrefix = regexp.MustCompile(`^(?:/[A-Za-z0-9._~-]+)+$`)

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

// Open reports whether r's path is one of prefixes or below it, refusing
// any path the router could resolve differently.
func Open(r *http.Request, prefixes []string) bool {
	if len(prefixes) == 0 || r.URL == nil || r.URL.RawPath != "" {
		return false
	}
	p := r.URL.Path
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
