package devcmd

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"path"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/devpreview"
)

const (
	previewPairPath  = "/__gofastr/preview-pair"
	previewReadyPath = "/__gofastr/preview-ready"
	previewCookie    = "__Host-gofastr-preview"
)

type previewGateway struct {
	originKey, code, session string
	ready                    *atomic.Bool
	target                   *url.URL
	transport                *http.Transport
	proxy                    *httputil.ReverseProxy
	routes                   []string
	public                   atomic.Pointer[previewPublic]
}

type previewPublic struct {
	host, probe string
	expires     time.Time
}

func newPreviewGateway(addr, rawRoutes string, ready *atomic.Bool, originKey, code, session string) *previewGateway {
	routes, _ := parsePreviewRoutes(rawRoutes) // validated before starting dev
	target := &url.URL{Scheme: "http", Host: addr}
	dialer := &net.Dialer{Timeout: 2 * time.Second}
	transport := &http.Transport{DialContext: dialer.DialContext, ResponseHeaderTimeout: 10 * time.Second}
	g := &previewGateway{
		originKey: originKey, code: code, session: session,
		ready: ready, target: target, transport: transport, routes: routes,
	}
	g.proxy = &httputil.ReverseProxy{
		Transport:      transport,
		Rewrite:        g.rewrite,
		ModifyResponse: g.modifyResponse,
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) {
			http.Error(w, "Preview app unavailable. Refresh after the build.", http.StatusServiceUnavailable)
		},
	}
	return g
}

func cleanPreviewPath(p string) bool {
	return p == "/" || strings.HasPrefix(p, "/") && path.Clean(p) == strings.TrimSuffix(p, "/")
}

func reservedPreviewPath(p string) bool {
	for segment := range strings.SplitSeq(strings.ToLower(p), "/") {
		switch segment {
		case "__gofastr", "__livereload", ".well-known", "mcp", "introspect", "debug", ".debug",
			"admin", "credentials", "metrics", "pprof", "setup":
			return true
		}
		if strings.HasPrefix(segment, ".") {
			return true
		}
	}
	return false
}

func parsePreviewRoutes(raw string) ([]string, error) {
	if raw == "" {
		return nil, nil
	}
	var routes []string
	for entry := range strings.SplitSeq(raw, ",") {
		p, prefix := strings.CutSuffix(entry, "/*")
		if !cleanPreviewPath(p) || reservedPreviewPath(p) || strings.ContainsAny(p, `\%?#;* `) || prefix && strings.HasSuffix(p, "/") {
			return nil, fmt.Errorf("invalid or reserved --share-routes entry %q (use /path or /directory/*)", entry)
		}
		routes = append(routes, entry)
	}
	return routes, nil
}

func (g *previewGateway) allows(r *http.Request) bool {
	p := r.URL.Path
	if r.URL.RawPath != "" || !cleanPreviewPath(p) || strings.ContainsAny(p, `\%;`) {
		return false
	}
	if p == "/" || slices.Contains(previewAssets, p) && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
		return true
	}
	if reservedPreviewPath(p) {
		return false
	}
	for _, entry := range g.routes {
		prefix, directory := strings.CutSuffix(entry, "*")
		if p == entry || directory && strings.HasPrefix(p, prefix) {
			return true
		}
	}
	return false
}

var previewAssets = []string{
	"/__gofastr/runtime.js", "/__gofastr/color-scheme.js", "/__gofastr/actions.js",
	"/__gofastr/manifest.js", "/__gofastr/app.css", "/__gofastr/comp-bundle.css",
}

func (g *previewGateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	noPreviewCache(w.Header())
	p := g.public.Load()
	if p == nil || !strings.EqualFold(r.Host, p.host) || r.URL.IsAbs() || !previewHTTPS(r) {
		http.NotFound(w, r)
		return
	}
	if !time.Now().Before(p.expires) {
		http.Error(w, "Preview access expired", http.StatusGone)
		return
	}
	if r.Method == http.MethodGet && r.URL.Path == previewReadyPath && r.URL.RawPath == "" {
		if !g.ready.Load() {
			http.Error(w, "Preview app unavailable", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("X-Gofastr-Preview-Ready", p.probe)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if !previewMethodAllowed(r, p.host) {
		http.Error(w, "Unsupported preview request or origin", http.StatusForbidden)
		return
	}
	switch {
	case r.URL.Path == previewPairPath && r.URL.RawPath == "" && r.Method == http.MethodPost:
		g.pair(w, r, p.expires)
	case !g.authorized(r):
		previewLogin(w, r)
	case !g.allows(r):
		http.NotFound(w, r)
	case !g.ready.Load():
		http.Error(w, "Preview app unavailable. Refresh after the build.", http.StatusServiceUnavailable)
	default:
		ctx, cancel := context.WithDeadline(r.Context(), p.expires)
		defer cancel()
		g.proxy.ServeHTTP(w, r.WithContext(ctx))
	}
}

func previewHTTPS(r *http.Request) bool {
	// Cloudflare overwrites X-Forwarded-Proto at the edge. This is a
	// scheme check only. Pairing is required even on direct loopback.
	values := r.Header.Values("X-Forwarded-Proto")
	return len(values) == 1 && values[0] == "https"
}

func previewMethodAllowed(r *http.Request, host string) bool {
	if r.Header.Get("Upgrade") != "" || r.Header.Get("X-HTTP-Method-Override") != "" ||
		r.Header.Get("X-Method-Override") != "" || r.Header.Get("X-HTTP-Method") != "" {
		return false
	}
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		return true
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		origins := r.Header.Values("Origin")
		return len(origins) == 1 && origins[0] == "https://"+host
	default:
		return false
	}
}

func (g *previewGateway) authorized(r *http.Request) bool {
	c, err := r.Cookie(previewCookie)
	return err == nil && subtle.ConstantTimeCompare([]byte(c.Value), []byte(g.session)) == 1
}

func (g *previewGateway) pair(w http.ResponseWriter, r *http.Request, expires time.Time) {
	r.Body = http.MaxBytesReader(w, r.Body, 1024)
	if err := r.ParseForm(); err != nil ||
		subtle.ConstantTimeCompare([]byte(r.PostForm.Get("code")), []byte(g.code)) != 1 {
		previewLogin(w, r)
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name: previewCookie, Value: g.session, Expires: expires, Path: "/",
		Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode,
	})
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func previewLogin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.URL.Path != previewPairPath {
		http.Error(w, "Preview access required", http.StatusUnauthorized)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'")
	// no-referrer makes Chromium send Origin: null on the native form POST.
	// Keep referrers off other origins without disabling the same-origin check.
	w.Header().Set("Referrer-Policy", "same-origin")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusUnauthorized)
	//gofastr:allow(GOFASTR1402) the gateway requires the exact HTTPS Origin on pairing POSTs
	const form = `<h1>GoFastr preview</h1><form method="post" action="` + previewPairPath + `">`
	_, _ = fmt.Fprint(w, `<!doctype html><html lang="en"><meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1"><title>GoFastr preview</title>
`+form+`
<label>Pairing code <input name="code" type="password" autocomplete="off" required></label>
<button>Open preview</button></form></html>`)
}

func (g *previewGateway) rewrite(req *httputil.ProxyRequest) {
	req.SetURL(g.target)
	req.Out.Host = req.In.Host
	for name := range req.Out.Header {
		if previewForwardedHeader(name) {
			req.Out.Header.Del(name)
		}
	}
	req.Out.Header.Set(devpreview.OriginKeyHeader, g.originKey)
	req.Out.Header.Del("Cookie")
	for _, c := range req.In.Cookies() {
		if c.Name != previewCookie {
			req.Out.AddCookie(c)
		}
	}
}

func (g *previewGateway) modifyResponse(res *http.Response) error {
	if res.Header.Get(devpreview.OriginReadyHeader) != "1" {
		return errors.New("preview origin unavailable")
	}
	res.Header.Del(devpreview.OriginReadyHeader)
	mediaType, _, _ := strings.Cut(res.Header.Get("Content-Type"), ";")
	mediaType = strings.TrimSpace(mediaType)
	if strings.EqualFold(mediaType, "text/event-stream") {
		return errors.New("event streams are unavailable in Quick Tunnels")
	}
	// Stock apps send no-referrer. Chromium then omits the real Origin on
	// native form submits, which this preview must reject. Keep cross-origin
	// referrers off while preserving Origin on same-origin preview forms.
	if values := res.Header.Values("Referrer-Policy"); strings.EqualFold(mediaType, "text/html") &&
		len(values) == 1 && strings.EqualFold(strings.TrimSpace(values[0]), "no-referrer") {
		res.Header.Set("Referrer-Policy", "same-origin")
	}
	noPreviewCache(res.Header)
	res.Header.Add("Content-Security-Policy", "worker-src 'none'; frame-ancestors 'none'")
	if loc, err := url.Parse(res.Header.Get("Location")); err == nil && loc.Host == g.target.Host {
		loc.Scheme, loc.Host = "https", res.Request.Host
		res.Header.Set("Location", loc.String())
	}
	return nil
}

func noPreviewCache(h http.Header) {
	h.Set("Cache-Control", "private, no-store")
	h.Set("Cloudflare-CDN-Cache-Control", "no-store")
	h.Del("CDN-Cache-Control")
	h.Del("Surrogate-Control")
}

func (g *previewGateway) originReady(ctx context.Context) bool {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, g.target.String()+devpreview.ProbePath, nil)
	if err != nil {
		return false
	}
	req.Header.Set(devpreview.OriginKeyHeader, g.originKey)
	res, err := g.transport.RoundTrip(req)
	if err != nil {
		return false
	}
	defer res.Body.Close()
	return res.StatusCode == http.StatusNoContent && res.Header.Get(devpreview.OriginReadyHeader) == "1"
}
