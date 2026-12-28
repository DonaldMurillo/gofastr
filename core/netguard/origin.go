package netguard

import (
	"net/http"
	"net/url"
	"strings"
)

// OriginAllowed reports whether r's Origin header is absent, names r's own
// Host authority as a single HTTP(S) origin, or matches one of allowed
// exactly (case-insensitively).
func OriginAllowed(r *http.Request, allowed []string) bool {
	vals := r.Header.Values("Origin")
	if len(vals) == 0 {
		return true
	}
	if len(vals) > 1 {
		return false
	}
	origin := vals[0]
	if origin == "" {
		return false
	}
	if isSameHostOrigin(origin, r.Host) {
		return true
	}
	for _, o := range allowed {
		if strings.EqualFold(origin, o) {
			return true
		}
	}
	return false
}

func isSameHostOrigin(origin, host string) bool {
	if host == "" || strings.ContainsAny(origin, "?#") {
		return false
	}
	u, err := url.Parse(origin)
	if err != nil {
		return false
	}
	if !strings.EqualFold(u.Scheme, "http") && !strings.EqualFold(u.Scheme, "https") {
		return false
	}
	if u.User != nil || u.Path != "" {
		return false
	}
	return u.Host != "" && strings.EqualFold(u.Host, host)
}
