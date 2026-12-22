package consent

import (
	"net"
	"net/http"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/core/handler"
)

// maxDeleteBytes bounds the Set-Cookie headers of one answer, whatever host and cookies its request names.
const maxDeleteBytes = 8 << 10

// deleteRefused expires the request's cookies that only refused categories name.
func (b *Battery) deleteRefused(w http.ResponseWriter, r *http.Request, granted []string) {
	left, jars, done := maxDeleteBytes, jarsOf(r), map[string]bool{}
	for _, c := range r.Cookies() {
		if done[c.Name] || !b.refused(c.Name, granted) {
			continue
		}
		done[c.Name] = true
		for _, gone := range jars {
			gone.Name = c.Name
			v := gone.String()
			if left -= len("Set-Cookie: \r\n") + len(v); left < 0 {
				return
			}
			w.Header().Add("Set-Cookie", v)
		}
	}
}

// jarsOf is one expired, unnamed cookie for each place a script on r's host can have set one.
func jarsOf(r *http.Request) []http.Cookie {
	var out []http.Cookie
	for _, domain := range cookieDomains(r.Host) {
		gone := http.Cookie{Path: "/", Domain: domain, MaxAge: -1}
		if !handler.IsHTTPS(r) {
			out = append(out, gone)
		}
		gone.Secure = true
		out = append(out, gone)
		gone.Partitioned = true
		out = append(out, gone)
	}
	return out
}

func (b *Battery) refused(cookie string, granted []string) bool {
	refused := false
	for _, cat := range b.cfg.Categories {
		if !slices.ContainsFunc(cat.Cookies, func(p string) bool { return namesCookie(p, cookie) }) {
			continue
		}
		if slices.Contains(granted, cat.Name) {
			return false
		}
		refused = true
	}
	return refused
}

func namesCookie(pattern, cookie string) bool {
	if prefix, wild := strings.CutSuffix(pattern, "*"); wild {
		return strings.HasPrefix(cookie, prefix)
	}
	return pattern == cookie
}

// cookieDomains is every Domain a script on host can have set a cookie with, "" for none.
func cookieDomains(host string) []string {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	out := []string{""}
	if net.ParseIP(strings.Trim(host, "[]")) != nil {
		return out
	}
	// A cookie with a Domain that is no domain name, or too long for one, is logged by net/http each time it is written.
	for strings.Contains(host, ".") {
		if (&http.Cookie{Name: "a", Domain: host}).Valid() == nil {
			out = append(out, host)
		}
		_, host, _ = strings.Cut(host, ".")
	}
	return out
}
