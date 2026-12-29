package uihost

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/url"
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/framework/dev"
)

// handleAuditPages lists concrete public screens even if WithSitemap is
// missing or deliberately excludes them. Never use the caller's session.
func (ds *UIHost) handleAuditPages(w http.ResponseWriter, r *http.Request) {
	host, _, _ := net.SplitHostPort(r.RemoteAddr)
	if !dev.Enabled() || !net.ParseIP(host).IsLoopback() || forwardedAuditRequest(r) {
		http.NotFound(w, r)
		return
	}
	pages := []string{}
	unexpanded := 0
	for _, route := range ds.App.Routes() {
		if route.RedirectTo != "" {
			continue
		}
		concrete, expanded := ds.auditPaths(route.Path)
		pages = append(pages, concrete...)
		if !expanded {
			unexpanded++
		}
	}
	// The public sitemap may live under a deployment prefix even when
	// the local preview serves every route from /.
	var basePath string
	if cfg := ds.sitemapConfig; cfg != nil {
		if u, err := url.Parse(cfg.BaseURL); err == nil {
			basePath = strings.TrimRight(u.EscapedPath(), "/")
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(struct {
		Pages      []string `json:"pages"`
		Unexpanded int      `json:"unexpanded"`
		BasePath   string   `json:"basePath,omitempty"`
	}{pages, unexpanded, basePath})
}

func forwardedAuditRequest(r *http.Request) bool {
	for _, key := range []string{"Forwarded", "X-Forwarded-For", "X-Real-IP", "X-Forwarded-Host", "X-Forwarded-Proto"} {
		if len(r.Header.Values(key)) > 0 {
			return true
		}
	}
	return false
}

func (ds *UIHost) auditPaths(pattern string) ([]string, bool) {
	var pages []string
	locales := []string{""}
	if ds.pathLocales != nil {
		locales = ds.pathLocales.All()
	}
	expanded := false
	for _, tag := range locales {
		ctx := context.Background()
		if ds.pathLocales != nil {
			ctx = sitemapLocaleContext(*ds.pathLocales, tag)
		}
		for _, path := range expandRouteForSitemap(ctx, ds.App, pattern) {
			expanded = true
			if !ds.sitemapPublic(ctx, path) {
				continue
			}
			if ds.pathLocales != nil {
				path = ds.pathLocales.Path(tag, path)
			}
			pages = append(pages, app.EscapeRoutePath(path))
		}
	}
	return pages, expanded
}
