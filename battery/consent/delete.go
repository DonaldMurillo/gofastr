package consent

import (
	"net"
	"net/http"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/core/handler"
)

// deleteRefused expires the request's cookies that only refused categories name.
func (b *Battery) deleteRefused(w http.ResponseWriter, r *http.Request, granted []string) {
	done := map[string]bool{}
	for _, c := range r.Cookies() {
		if done[c.Name] || !b.refused(c.Name, granted) {
			continue
		}
		done[c.Name] = true
		for _, domain := range cookieDomains(r.Host) {
			gone := http.Cookie{Name: c.Name, Path: "/", Domain: domain, MaxAge: -1}
			if !handler.IsHTTPS(r) {
				http.SetCookie(w, &gone)
			}
			gone.Secure = true
			http.SetCookie(w, &gone)
			gone.Partitioned = true
			http.SetCookie(w, &gone)
		}
	}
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
	for strings.Contains(host, ".") {
		out = append(out, host)
		_, host, _ = strings.Cut(host, ".")
	}
	return out
}
