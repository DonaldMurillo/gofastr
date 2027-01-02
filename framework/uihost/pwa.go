package uihost

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	stdhtml "html"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/runtime"
	"github.com/DonaldMurillo/gofastr/core-ui/urlsafe"
	"github.com/DonaldMurillo/gofastr/core-ui/widget"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/lazyre"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/router"
)

type pwaOps struct {
	manifestLink    func(context.Context) string
	manifestJSON    func(context.Context, string) ([]byte, error)
	offlineHTML     func() string
	serviceWorkerJS func(context.Context, string) (string, error)
	staticSWJS      func(string, PWAStaticExport) (string, error)
	registerJS      func(string) string
}

// PWADisplay is the manifest display mode.
type PWADisplay string

// Typed constants for the common manifest display modes.
const (
	PWADisplayStandalone PWADisplay = "standalone"
	PWADisplayFullscreen PWADisplay = "fullscreen"
	PWADisplayMinimalUI  PWADisplay = "minimal-ui"
	PWADisplayBrowser    PWADisplay = "browser"
)

// PWAIconPurpose is the manifest icon purpose.
type PWAIconPurpose string

// Typed constants for the common manifest icon purposes.
const (
	PWAIconPurposeAny        PWAIconPurpose = "any"
	PWAIconPurposeMaskable   PWAIconPurpose = "maskable"
	PWAIconPurposeMonochrome PWAIconPurpose = "monochrome"
)

// PWAIcon declares one manifest icon; Src is a same-origin root-absolute path.
type PWAIcon struct {
	Src     string
	Sizes   string // e.g. "192x192"
	Type    string // e.g. "image/png"
	Purpose PWAIconPurpose
}

// PWAConfig configures WithPWA. Every field is optional: Name defaults to
// the app name, StartURL and Scope to "/", ID to StartURL and Display to
// standalone.
type PWAConfig struct {
	ID              string
	Name            string
	ShortName       string
	Description     string
	StartURL        string
	Scope           string
	Display         PWADisplay
	ThemeColor      string
	BackgroundColor string
	Icons           []PWAIcon
	Precache        []string            // extra same-origin paths kept offline; denied paths are dropped
	OfflineScreen   component.Component // the offline page body, precached, so never personalized; nil is the default
	DenyPaths       []string            // paths added to the built-in deny list; a bare "/" is ignored
}

// WithPWA serves /manifest.webmanifest, /service-worker.js,
// /__gofastr/pwa/register.js and /__gofastr/pwa/offline, and links the
// manifest and the registration script from every page.
func WithPWA(cfg PWAConfig) Option {
	return func(ds *UIHost) {
		ds.pwaConfig = &cfg
		ds.mountPWAFn = ds.mountPWA
		ds.pwaOps = &pwaOps{
			manifestLink:    pwaManifestLink,
			manifestJSON:    ds.buildPWAManifestJSON,
			offlineHTML:     ds.buildPWAOfflineHTML,
			serviceWorkerJS: ds.buildServiceWorkerJS,
			staticSWJS:      ds.buildPWAStaticServiceWorkerJS,
			registerJS:      ds.buildPWARegisterJS,
		}
		if cfg.ThemeColor != "" {
			ds.headTags = append(ds.headTags, fmt.Sprintf(`<meta name="theme-color" content="%s">`, stdhtml.EscapeString(cfg.ThemeColor)))
		}
		ds.extraScripts = append(ds.extraScripts, externalScript{src: "/__gofastr/pwa/register.js", standalone: true})
	}
}

func (ds *UIHost) mountPWA(r *router.Router) {
	r.Get("/manifest.webmanifest", http.HandlerFunc(ds.handlePWAManifest))
	r.Get("/service-worker.js", http.HandlerFunc(ds.handlePWAServiceWorker))
	r.Get("/__gofastr/pwa/register.js", http.HandlerFunc(ds.handlePWARegisterJS))
	r.Get("/__gofastr/pwa/offline", http.HandlerFunc(ds.handlePWAOffline))
}

// PWAEnabled reports whether WithPWA was configured.
func (ds *UIHost) PWAEnabled() bool { return ds.pwaConfig != nil }

func (ds *UIHost) resolvedPWA() PWAConfig {
	cfg := *ds.pwaConfig
	if cfg.Name == "" {
		if ds.App != nil && ds.App.Name != "" {
			cfg.Name = ds.App.Name
		} else {
			cfg.Name = "GoFastr App"
		}
	}
	cfg.StartURL = cmp.Or(cfg.StartURL, "/")
	cfg.Scope = cmp.Or(cfg.Scope, "/")
	cfg.Display = cmp.Or(cfg.Display, PWADisplayStandalone)
	cfg.ID = cmp.Or(cfg.ID, cfg.StartURL)
	return cfg
}

var pwaSensitivePaths = []string{
	"/__gofastr/sse",
	"/__gofastr/session",
	"/__gofastr/visitor",
	"/__gofastr/action",
	"/__gofastr/widgets",
	"/__gofastr/widget",
	"/core-ui/widget",
	"/api",
	"/auth",
}

func (ds *UIHost) pwaDenyPaths(cfg PWAConfig) []string {
	deny := append([]string(nil), pwaSensitivePaths...)
	for _, d := range cfg.DenyPaths {
		d = strings.TrimRight(strings.TrimSpace(d), "/")
		if d == "" || !strings.HasPrefix(d, "/") {
			continue
		}
		deny = append(deny, d)
	}
	if ds.pathLocales == nil {
		return deny
	}
	base := len(deny)
	for _, tag := range ds.pathLocales.All() {
		for _, d := range deny[:base] {
			deny = append(deny, "/"+tag+d)
		}
	}
	return deny
}

func pwaAllowedPrecache(p string, deny []string) bool {
	if !strings.HasPrefix(p, "/") || strings.HasPrefix(p, "//") {
		return false
	}
	clean := p
	if i := strings.IndexAny(clean, "?#"); i >= 0 {
		clean = clean[:i]
	}
	clean, err := url.PathUnescape(clean)
	if err != nil {
		return false
	}
	clean = path.Clean(clean)
	for _, d := range deny {
		if clean == d || strings.HasPrefix(clean, d+"/") {
			return false
		}
	}
	return true
}

var pwaAssetURL = lazyre.Pattern{Expr: `<([a-zA-Z][a-zA-Z0-9-]*)\b[^>]*?\s(?:src|href)="(/[^"]+)"`}

func isPWANavTag(tag string) bool {
	return tag == "a" || tag == "area" || tag == "base"
}

func (ds *UIHost) pwaPrecachePaths(ctx context.Context, cfg PWAConfig, offlineHTML string, live bool) []string {
	set := map[string]bool{
		"/__gofastr/runtime.js":      true,
		"/__gofastr/color-scheme.js": true,
		"/manifest.webmanifest":      true,
		pwaOfflinePath:               true,
	}
	ds.addPWACorePrecache(ctx, set, live)
	ds.addPWAExtraPrecache(set, cfg, offlineHTML)
	out := make([]string, 0, len(set))
	for p := range set {
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

func (ds *UIHost) addPWACorePrecache(ctx context.Context, set map[string]bool, live bool) {
	if ds.pathLocales != nil {
		for _, tag := range ds.pathLocales.Prefixed {
			set[ds.pathLocales.Path(tag, "/manifest.webmanifest")] = true
		}
	}
	if live {
		ds.addPWALivePrecache(ctx, set)
	}
	if ds.App != nil {
		set["/__gofastr/app.css"] = true
		if _, cssHash := ds.appCSSCached(); live && cssHash != "" {
			set["/__gofastr/app.css?v="+cssHash] = true
		}
	}
	if ds.HasActions() {
		set["/__gofastr/actions.js"] = true
	}
	for _, name := range runtime.ModuleNames() {
		u := "/__gofastr/runtime/" + name + ".js"
		if hash := widget.RuntimeModuleHash(name); hash != "" {
			u += "?v=" + hash
		}
		set[u] = true
	}
}

func (ds *UIHost) addPWALivePrecache(ctx context.Context, set map[string]bool) {
	set["/__gofastr/runtime.js?v="+widget.RuntimeHash()] = true
	set["/__gofastr/color-scheme.js?v="+colorSchemeHash()] = true
	for _, lr := range ds.renderLocales(ctx) {
		if mHash := ds.manifestFor(lr).hash; mHash != "" {
			set["/__gofastr/manifest.js?v="+mHash] = true
		}
	}
}

func (ds *UIHost) addPWAExtraPrecache(set map[string]bool, cfg PWAConfig, offlineHTML string) {
	deny := ds.pwaDenyPaths(cfg)
	for _, m := range pwaAssetURL.FindAllStringSubmatch(offlineHTML, -1) {
		if isPWANavTag(m[1]) {
			continue
		}
		if u := stdhtml.UnescapeString(m[2]); pwaAllowedPrecache(u, deny) {
			set[u] = true
		}
	}
	for _, icon := range cfg.Icons {
		if pwaAllowedPrecache(icon.Src, deny) {
			set[icon.Src] = true
		}
	}
	for _, p := range cfg.Precache {
		if pwaAllowedPrecache(p, deny) {
			set[p] = true
		}
	}
}

func pwaPrefix(basePath, p string) string {
	if basePath == "" || !strings.HasPrefix(p, "/") || strings.HasPrefix(p, "//") {
		return p
	}
	return basePath + p
}

type pwaManifestDoc struct {
	ID              string            `json:"id"`
	Name            string            `json:"name"`
	ShortName       string            `json:"short_name,omitempty"`
	Description     string            `json:"description,omitempty"`
	StartURL        string            `json:"start_url"`
	Scope           string            `json:"scope"`
	Display         string            `json:"display"`
	ThemeColor      string            `json:"theme_color,omitempty"`
	BackgroundColor string            `json:"background_color,omitempty"`
	Icons           []pwaManifestIcon `json:"icons,omitempty"`
}

type pwaManifestIcon struct {
	Src     string `json:"src"`
	Sizes   string `json:"sizes,omitempty"`
	Type    string `json:"type,omitempty"`
	Purpose string `json:"purpose,omitempty"`
}

func pwaManifestPath(ctx context.Context) string {
	return i18n.PathPrefix(ctx) + "/manifest.webmanifest"
}

func pwaManifestLink(ctx context.Context) string {
	return `<link rel="manifest" href="` + stdhtml.EscapeString(urlsafe.Clean(pwaManifestPath(ctx), urlsafe.Resource)) + `">`
}

// PWAManifestJSON renders the web app manifest for ctx's locale; only
// start_url carries the locale prefix. basePath prefixes the same-origin
// paths for a static export under a subpath; pass "" for the live server.
func (ds *UIHost) PWAManifestJSON(ctx context.Context, basePath string) ([]byte, error) {
	if ds.pwaOps == nil {
		return nil, fmt.Errorf("uihost: PWA not configured")
	}
	return ds.pwaOps.manifestJSON(ctx, basePath)
}

func (ds *UIHost) buildPWAManifestJSON(ctx context.Context, basePath string) ([]byte, error) {
	if ds.pwaConfig == nil {
		return nil, fmt.Errorf("uihost: PWA not configured")
	}
	cfg := ds.resolvedPWA()
	doc := pwaManifestDoc{
		ID:              pwaPrefix(basePath, cfg.ID),
		Name:            cfg.Name,
		ShortName:       cfg.ShortName,
		Description:     cfg.Description,
		StartURL:        pwaPrefix(basePath, ds.localizeURL(ctx, cfg.StartURL)),
		Scope:           pwaPrefix(basePath, cfg.Scope),
		Display:         string(cfg.Display),
		ThemeColor:      cfg.ThemeColor,
		BackgroundColor: cfg.BackgroundColor,
	}
	for _, icon := range cfg.Icons {
		doc.Icons = append(doc.Icons, pwaManifestIcon{
			Src:     pwaPrefix(basePath, icon.Src),
			Sizes:   icon.Sizes,
			Type:    icon.Type,
			Purpose: string(icon.Purpose),
		})
	}
	return json.MarshalIndent(doc, "", "  ")
}

const pwaOfflinePath = "/__gofastr/pwa/offline"

// PWAOfflineHTML renders the offline fallback page in the document shell,
// outside the app layout. It returns "" when WithPWA was not configured.
func (ds *UIHost) PWAOfflineHTML() string {
	if ds.pwaOps == nil {
		return ""
	}
	return ds.pwaOps.offlineHTML()
}

func (ds *UIHost) buildPWAOfflineHTML() string {
	if ds.pwaConfig == nil {
		return ""
	}
	cfg := ds.resolvedPWA()
	ctx := context.Background()
	lang := i18n.DocLang(ctx)
	var body render.HTML
	if cfg.OfflineScreen != nil {
		lang = ""
		var err error
		body, err = component.SafeRenderCtx(ctx, cfg.OfflineScreen)
		if err != nil {
			slog.Warn("uihost: PWA offline screen render panicked; serving default offline page", "err", err)
			body = defaultPWAOfflineBody(ctx)
			lang = i18n.DocLang(ctx)
		}
	} else {
		body = defaultPWAOfflineBody(ctx)
	}
	shell := ds.documentShellLang(ctx, "", lang, pageOfflineDocTitle.Text(ctx, map[string]any{"app": cfg.Name}), `<main role="main">`+string(body)+`</main>`)
	return ds.injectChromeMode(ctx, shell, pwaOfflinePath, "", "", false)
}

func defaultPWAOfflineBody(ctx context.Context) render.HTML {
	return html.Heading(html.HeadingConfig{Level: 1}, render.Text(pageOfflineTitle.Text(ctx))) +
		html.Paragraph(html.TextConfig{}, render.Text(pageOfflineBody.Text(ctx)))
}

func (ds *UIHost) pwaVersion(manifest []byte, precache []string, offlineHTML string) string {
	h := sha256.New()
	h.Write(manifest)
	for _, p := range precache {
		h.Write([]byte(p))
		h.Write([]byte{0})
		if !strings.HasPrefix(p, "/__gofastr/") && p != "/manifest.webmanifest" {
			if b := ds.pwaStaticBytes(p); b != nil {
				h.Write(b)
				h.Write([]byte{0})
			}
		}
	}
	h.Write([]byte(offlineHTML))
	h.Write([]byte(runtime.MustRuntimeJS()))
	h.Write([]byte(ds.AppCSS()))
	h.Write([]byte(ds.GetActionJS()))
	return hex.EncodeToString(h.Sum(nil))[:12]
}

func (ds *UIHost) pwaStaticBytes(p string) []byte {
	if i := strings.IndexAny(p, "?#"); i >= 0 {
		p = p[:i]
	}
	rel := strings.TrimPrefix(path.Clean("/"+p), "/")
	if rel == "" || rel == "." {
		return nil
	}
	if root := ds.staticRootOf(); root != nil {
		if b, err := root.ReadFile(filepath.FromSlash(rel)); err == nil {
			return b
		}
	}
	if ds.staticFS != nil {
		if b, err := fs.ReadFile(ds.staticFS, rel); err == nil {
			return b
		}
	}
	return nil
}

func pwaSlug(name string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(name) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
		case r == ' ' || r == '-' || r == '_':
			b.WriteByte('-')
		}
	}
	slug := strings.Trim(b.String(), "-")
	if slug == "" {
		slug = "app"
	}
	return slug
}

func pwaNameHash(name string) string {
	sum := sha256.Sum256([]byte(name))
	return hex.EncodeToString(sum[:])[:12]
}

func pwaStaticHash(name, basePath string) string { return pwaNameHash(name + "\x00" + basePath) }

func (ds *UIHost) pwaWorkerBase() (PWAConfig, string, []byte, error) {
	if ds.pwaConfig == nil {
		return PWAConfig{}, "", nil, fmt.Errorf("uihost: PWA not configured")
	}
	cfg := ds.resolvedPWA()
	offlineHTML := ds.PWAOfflineHTML()
	manifest, err := ds.PWAManifestJSON(context.Background(), "")
	if err != nil {
		return PWAConfig{}, "", nil, err
	}
	return cfg, offlineHTML, manifest, nil
}

// PWAServiceWorkerJS generates the live service worker, listing the
// manifests of i18n.Default's locales. Pages hear of a waiting update
// through the "gofastr:pwa-update" window event.
func (ds *UIHost) PWAServiceWorkerJS(basePath string) (string, error) {
	return ds.serviceWorkerJS(context.Background(), basePath)
}

func (ds *UIHost) serviceWorkerJS(ctx context.Context, basePath string) (string, error) {
	if ds.pwaOps == nil {
		return "", fmt.Errorf("uihost: PWA not configured")
	}
	return ds.pwaOps.serviceWorkerJS(ctx, basePath)
}

func (ds *UIHost) buildServiceWorkerJS(ctx context.Context, basePath string) (string, error) {
	cfg, offlineHTML, manifest, err := ds.pwaWorkerBase()
	if err != nil {
		return "", err
	}
	precache := ds.pwaPrecachePaths(ctx, cfg, offlineHTML, true)
	version := ds.pwaVersion(manifest, precache, offlineHTML)
	nameSlug := pwaSlug(cfg.Name)
	prefix := "gofastr-pwa-" + nameSlug + "." + pwaNameHash(cfg.Name) + "."
	oldPrefix := "gofastr-pwa-" + nameSlug + "-"

	precacheJSON, err := pwaMarshalPrefixed(basePath, precache)
	if err != nil {
		return "", err
	}
	shared, err := pwaSharedWorkerArgs(basePath, ds.pwaDenyPaths(cfg))
	if err != nil {
		return "", err
	}
	return fmt.Sprintf(pwaServiceWorkerTemplate,
		prefix+version, prefix, oldPrefix, shared.offlineURL, precacheJSON,
		shared.denyExactJSON, shared.denyPreJSON), nil
}

// PWAStaticExport describes a completed static export to
// PWAStaticServiceWorkerJS.
type PWAStaticExport struct {
	Pages          []string // page URLs as the export's links name them; precached atomically
	Assets         []string // framework-generated files; precached atomically
	OptionalAssets []string // user static-dir files; precached best-effort
	ContentHash    string   // fingerprint of the exported bytes; a change rotates the cache
}

type pwaWorkerArgs struct {
	offlineURL    string
	denyExactJSON []byte
	denyPreJSON   []byte
}

func pwaSharedWorkerArgs(basePath string, deny []string) (pwaWorkerArgs, error) {
	denyExact, denyPrefix := make([]string, len(deny)), make([]string, len(deny))
	for i, d := range deny {
		p := pwaPrefix(basePath, d)
		denyExact[i], denyPrefix[i] = p, p+"/"
	}
	denyExactJSON, err := json.Marshal(denyExact)
	if err != nil {
		return pwaWorkerArgs{}, err
	}
	denyPreJSON, err := json.Marshal(denyPrefix)
	if err != nil {
		return pwaWorkerArgs{}, err
	}
	return pwaWorkerArgs{offlineURL: pwaPrefix(basePath, pwaOfflinePath), denyExactJSON: denyExactJSON, denyPreJSON: denyPreJSON}, nil
}

func pwaMarshalPrefixed(basePath string, paths []string) ([]byte, error) {
	prefixed := make([]string, len(paths))
	for i, p := range paths {
		prefixed[i] = pwaPrefix(basePath, p)
	}
	return json.Marshal(prefixed)
}

// PWAStaticServiceWorkerJS generates the worker for a static export: it
// precaches the whole exported site and serves navigations cache-first.
func (ds *UIHost) PWAStaticServiceWorkerJS(basePath string, export PWAStaticExport) (string, error) {
	if ds.pwaOps == nil {
		return "", fmt.Errorf("uihost: PWA not configured")
	}
	return ds.pwaOps.staticSWJS(basePath, export)
}

func (ds *UIHost) buildPWAStaticServiceWorkerJS(basePath string, export PWAStaticExport) (string, error) {
	cfg, offlineHTML, manifest, err := ds.pwaWorkerBase()
	if err != nil {
		return "", err
	}
	deny := ds.pwaDenyPaths(cfg)
	seen := map[string]bool{}
	add := func(dst *[]string, paths ...string) {
		for _, p := range paths {
			if !seen[p] && pwaAllowedPrecache(p, deny) {
				seen[p] = true
				*dst = append(*dst, p)
			}
		}
	}
	var precache []string
	add(&precache, ds.pwaPrecachePaths(context.Background(), cfg, offlineHTML, false)...)
	add(&precache, export.Pages...)
	add(&precache, export.Assets...)
	theme := ds.activeTheme()
	for _, e := range registry.All() {
		add(&precache, "/__gofastr/comp/"+e.Name+".css?v="+e.VersionFor(theme))
	}
	sort.Strings(precache)
	var optional []string
	add(&optional, export.OptionalAssets...)
	sort.Strings(optional)

	versionInputs := append(append(append([]string(nil), precache...), optional...), "static-content:"+export.ContentHash)
	version := ds.pwaVersion(manifest, versionInputs, offlineHTML)
	nameSlug, pathSlug := pwaSlug(cfg.Name), "root"
	if basePath != "" {
		pathSlug = pwaSlug(basePath)
	}
	prefix := "gofastr-pwa-static-" + nameSlug + "-" + pathSlug + "." + pwaStaticHash(cfg.Name, basePath) + "."
	oldPrefix := "gofastr-pwa-static-" + nameSlug + "-" + pathSlug + "-"

	precacheJSON, err := pwaMarshalPrefixed(basePath, precache)
	if err != nil {
		return "", err
	}
	optionalJSON, err := pwaMarshalPrefixed(basePath, optional)
	if err != nil {
		return "", err
	}
	shared, err := pwaSharedWorkerArgs(basePath, deny)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf(pwaStaticServiceWorkerTemplate,
		prefix+version, prefix, oldPrefix, shared.offlineURL, precacheJSON,
		optionalJSON, shared.denyExactJSON, shared.denyPreJSON), nil
}

const pwaSWHeader = `var CACHE_NAME = %q;
var CACHE_PREFIX = %q;
var OLD_PREFIX = %q;
var OFFLINE_URL = %q;
var PRECACHE = %s;
`

const pwaSWActivateAndDeny = `self.addEventListener("activate", function (event) {
  event.waitUntil(caches.keys().then(function (names) {
    return Promise.all(names.filter(function (n) {
      if (n === CACHE_NAME) return false;
      if (n.indexOf(CACHE_PREFIX) === 0) return true;
      return n.indexOf(OLD_PREFIX) === 0 && /^[0-9a-f]+$/.test(n.slice(OLD_PREFIX.length));
    }).map(function (n) { return caches.delete(n); }));
  }).then(function () { return self.clients.claim(); }));
});

function denied(pathname) {
  if (DENY_EXACT.indexOf(pathname) !== -1) return true;
  for (var i = 0; i < DENY_PREFIX.length; i++) {
    if (pathname.indexOf(DENY_PREFIX[i]) === 0) return true;
  }
  return false;
}
`

const pwaSWPrecacheFetch = `  return fetch(u, { cache: "no-cache" }).then(function (r) {
    if (!r.ok) throw new Error("precache " + u + ": " + r.status);
    return r.blob().then(function (body) {
      return cache.put(u, new Response(body, { status: 200, headers: r.headers }));
    });
  });`

const pwaSWFetchGuard = `self.addEventListener("fetch", function (event) {
  var req = event.request;
  if (req.method !== "GET") return;
  var url = new URL(req.url);
  if (url.origin !== self.location.origin) return;
  if (denied(url.pathname)) return;
`

var pwaServiceWorkerTemplate = `/* goFastr service worker: generated by uihost.WithPWA. Do not edit. */
` + pwaSWHeader + `var DENY_EXACT = %s;
var DENY_PREFIX = %s;

self.addEventListener("install", function (event) {
  event.waitUntil(caches.open(CACHE_NAME).then(function (cache) {
    return Promise.all(PRECACHE.map(function (u) {
` + "    " + strings.ReplaceAll(pwaSWPrecacheFetch, "\n", "\n    ") + `
    }));
  }));
});

` + pwaSWActivateAndDeny + `
` + pwaSWFetchGuard + `  if (req.mode === "navigate") {
    event.respondWith(fetch(req).catch(function () {
      return caches.match(OFFLINE_URL, { cacheName: CACHE_NAME });
    }));
    return;
  }
  if (url.searchParams.has("v")) {
    event.respondWith(caches.match(req, { cacheName: CACHE_NAME }).then(function (hit) {
      return hit || fetch(req);
    }));
    return;
  }
  event.respondWith(fetch(req).catch(function (err) {
    return caches.match(req, { cacheName: CACHE_NAME }).then(function (hit) {
      if (hit) return hit;
      throw err;
    });
  }));
});
`

const pwaStaticServiceWorkerTemplate = `/* goFastr service worker (static full-site): generated by uihost.WithPWA + static export. Do not edit. */
` + pwaSWHeader + `var PRECACHE_OPT = %s;
var DENY_EXACT = %s;
var DENY_PREFIX = %s;

function precacheOne(cache, u) {
` + pwaSWPrecacheFetch + `
}

self.addEventListener("install", function (event) {
  event.waitUntil(caches.open(CACHE_NAME).then(function (cache) {
    return Promise.all(PRECACHE.map(function (u) {
      return precacheOne(cache, u);
    })).then(function () {
      return Promise.all(PRECACHE_OPT.map(function (u) {
        return precacheOne(cache, u).catch(function () {});
      }));
    });
  }));
});

` + pwaSWActivateAndDeny + `
function matchPage(pathname) {
  return caches.match(pathname, { cacheName: CACHE_NAME }).then(function (hit) {
    if (hit) return hit;
    var alt = pathname.length > 1 && pathname.charAt(pathname.length - 1) === "/"
      ? pathname.slice(0, -1)
      : pathname + "/";
    return caches.match(alt, { cacheName: CACHE_NAME });
  });
}

` + pwaSWFetchGuard + `  if (req.mode === "navigate") {
    event.respondWith(matchPage(url.pathname).then(function (hit) {
      if (hit) return hit;
      return fetch(req).catch(function () {
        return caches.match(OFFLINE_URL, { cacheName: CACHE_NAME });
      });
    }));
    return;
  }
  event.respondWith(caches.match(req, { cacheName: CACHE_NAME }).then(function (hit) {
    return hit || fetch(req);
  }));
});
`

// PWARegisterJS generates the registration script, which dispatches
// "gofastr:pwa-update" on window when a new worker is waiting. It returns
// "" when WithPWA was not configured.
func (ds *UIHost) PWARegisterJS(basePath string) string {
	if ds.pwaOps == nil {
		return ""
	}
	return ds.pwaOps.registerJS(basePath)
}

func (ds *UIHost) buildPWARegisterJS(basePath string) string {
	if ds.pwaConfig == nil {
		return ""
	}
	return fmt.Sprintf(pwaRegisterTemplate, pwaPrefix(basePath, "/service-worker.js"), pwaPrefix(basePath, ds.resolvedPWA().Scope))
}

const pwaRegisterTemplate = `/* goFastr PWA registration: generated by uihost.WithPWA. Do not edit. */
(function () {
  if (!("serviceWorker" in navigator)) return;
  window.addEventListener("load", function () {
    var url = %q, G = window.__gofastr, tp = window.__gofastr_tp;
    if ((!G || !G._scriptURL) && (!tp || !tp.createScriptURL) && typeof trustedTypes !== "undefined") {
      try { tp = window.__gofastr_tp = trustedTypes.createPolicy("gofastr", { createHTML: String, createScriptURL: String }); } catch (_) {}
    }
    var src = G && G._scriptURL ? G._scriptURL(url) : (tp && tp.createScriptURL ? tp.createScriptURL(url) : url);
    navigator.serviceWorker.register(src, { scope: %q }).then(function (reg) {
      reg.addEventListener("updatefound", function () {
        var next = reg.installing;
        if (!next) return;
        next.addEventListener("statechange", function () {
          if (next.state === "installed" && navigator.serviceWorker.controller) {
            window.dispatchEvent(new CustomEvent("gofastr:pwa-update", { detail: { registration: reg } }));
          }
        });
      });
    }).catch(function () {});
  });
})();
`

func (ds *UIHost) handlePWAManifest(w http.ResponseWriter, r *http.Request) {
	body, err := ds.PWAManifestJSON(r.Context(), "")
	if err != nil {
		i18n.HTTPError(w, r, http.StatusNotFound, reasonPWANotConfigured)
		return
	}
	writeBytes(w, "application/manifest+json", "no-cache", body)
}

func (ds *UIHost) handlePWAServiceWorker(w http.ResponseWriter, r *http.Request) {
	ds.pwaSWOnce.Do(func() { ds.pwaSW, ds.pwaSWErr = ds.serviceWorkerJS(r.Context(), "") })
	if ds.pwaSWErr != nil {
		i18n.HTTPError(w, r, http.StatusNotFound, reasonPWANotConfigured)
		return
	}
	setTextHeaders(w, "application/javascript; charset=utf-8", "no-cache")
	//gofastr:allow(nostore) the worker is built once under context.Background() (offline page included): deployment-constant, no caller to vary on
	fmt.Fprint(w, ds.pwaSW)
}

func (ds *UIHost) handlePWARegisterJS(w http.ResponseWriter, _ *http.Request) {
	writeText(w, "application/javascript; charset=utf-8", "no-cache", ds.PWARegisterJS(""))
}

func (ds *UIHost) handlePWAOffline(w http.ResponseWriter, _ *http.Request) {
	setTextHeaders(w, "text/html; charset=utf-8", "no-cache")
	//gofastr:allow(nostore) PWAOfflineHTML renders under context.Background() for the precache: deployment-constant, no caller to vary on
	fmt.Fprint(w, ds.PWAOfflineHTML())
}
