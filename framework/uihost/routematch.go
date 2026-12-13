package uihost

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
)

// RouteMatchMiddleware stores the request's [app.Match], when its path names a
// screen, on the context for the middleware registered after it. It authorizes
// nothing; register it before the guards that read route parameters.
func (ds *UIHost) RouteMatchMiddleware() func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if ds.App != nil && ds.App.Router != nil && r.URL != nil && !hasTruncatingControl(r.URL.Path) {
				if m, ok := ds.App.Router.MatchFor(routePath(r)); ok {
					r = r.WithContext(app.WithMatch(r.Context(), m))
				}
			}
			next.ServeHTTP(w, r)
		})
	}
}

// routePath is the routing form of r's path, read off the wire spelling as
// refuseUncleanPath reads it: URL.EscapedPath re-spells a raw backslash.
func routePath(r *http.Request) string { return routingPath(wirePath(r)) }

func fromPath(r *http.Request) string {
	from := r.Header.Get("X-Gofastr-From")
	if i := strings.IndexAny(from, "?#"); i >= 0 {
		return routingPath(from[:i]) + from[i:]
	}
	return routingPath(from)
}

// routingPath is the routing form a request for escaped is dispatched under:
// the canonical spelling, then app.RoutePath.
func routingPath(escaped string) string {
	return app.RoutePath(canonicalPath(escaped))
}

// canonicalPath is escaped with its dot segments removed, in every spelling
// RFC 3986 section 2.3 reads as "." or "..", its empty segments folded and its
// trailing slash kept. A browser resolves a URL to this path before sending
// it and ServeMux redirects a registered route's request to it; the NotFound
// handler a screen is served through receives the raw spelling.
func canonicalPath(escaped string) string {
	// A browser reads "\" as "/" in the path of an http(s) URL.
	escaped = strings.ReplaceAll(escaped, "\\", "/")
	if !strings.ContainsAny(escaped, ".%") && !strings.Contains(escaped, "//") {
		return escaped
	}
	rooted := strings.HasPrefix(escaped, "/")
	var out []string
	for _, s := range strings.Split(escaped, "/") {
		switch {
		case s == "":
			continue
		case dotSegment(s) == 1:
			continue
		case dotSegment(s) == 2:
			if len(out) > 0 && out[len(out)-1] != ".." {
				out = out[:len(out)-1]
			} else if !rooted {
				out = append(out, s)
			}
		default:
			out = append(out, s)
		}
	}
	joined := strings.Join(out, "/")
	switch {
	case rooted:
		joined = "/" + joined
	case joined == "":
		return "."
	}
	if strings.HasSuffix(escaped, "/") && joined != "/" {
		joined += "/"
	}
	return joined
}

// dotSegment reports whether s is a "." (1) or ".." (2) segment, each dot
// spelled "." or "%2e"; any other segment is 0.
func dotSegment(s string) int {
	dots := 0
	for i := 0; i < len(s); {
		switch {
		case s[i] == '.':
			dots++
			i++
		case s[i] == '%' && i+2 < len(s) && s[i+1] == '2' && (s[i+2] == 'e' || s[i+2] == 'E'):
			dots++
			i += 3
		default:
			return 0
		}
	}
	if dots == 1 || dots == 2 {
		return dots
	}
	return 0
}

func hasTruncatingControl(path string) bool {
	return strings.ContainsAny(path, "\x00\r\n")
}

// refuseUncleanPath answers r as a URL no route matches when its path carries
// a dot segment, a backslash or an empty segment: ServeMux redirects such a
// spelling away from a registered route, but a screen is served through the
// NotFound handler, which receives it raw. The wire spelling is read, because
// URL.EscapedPath re-spells a raw backslash as %5C.
func (ds *UIHost) refuseUncleanPath(w http.ResponseWriter, r *http.Request) bool {
	raw := wirePath(r)
	if hasTruncatingControl(r.URL.Path) || canonicalPath(raw) != raw {
		ds.ServeNotFound(w, r)
		return true
	}
	return false
}

// wirePath is the spelling r's path arrived in: RawPath while it decodes to
// the path, else the escaped path.
func wirePath(r *http.Request) string {
	if raw := r.URL.RawPath; raw != "" {
		if p, err := url.PathUnescape(raw); err == nil && p == r.URL.Path {
			return raw
		}
	}
	return r.URL.EscapedPath()
}

// HasScreen reports whether a screen route serves the escaped path; known is
// false when the host has no app router.
func (ds *UIHost) HasScreen(path string) (has, known bool) {
	if ds.App == nil || ds.App.Router == nil {
		return false, false
	}
	route := app.RoutePath(path)
	if hasTruncatingControl(route) {
		return false, true
	}
	_, ok := ds.App.Router.MatchFor(route)
	return ok, true
}
