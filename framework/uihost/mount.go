package uihost

import (
	"context"
	"errors"
	"fmt"
	stdhtml "html"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/core/i18n"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/runtime"
	"github.com/DonaldMurillo/gofastr/core-ui/store"
	"github.com/DonaldMurillo/gofastr/core-ui/widget"
	"github.com/DonaldMurillo/gofastr/core-ui/widget/preset"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/router"
	corestatic "github.com/DonaldMurillo/gofastr/core/static"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/dev"
	"github.com/DonaldMurillo/gofastr/internal/credheader"
	"github.com/DonaldMurillo/gofastr/internal/searchrender"
)

func (ds *UIHost) handleRuntimeJS(w http.ResponseWriter, r *http.Request) {
	serveVersionedText(w, r, "application/javascript; charset=utf-8", runtime.MustRuntimeJS(), widget.RuntimeHash(), false)
}

// Mount registers the host's routes on r and claims its NotFound and
// MethodNotAllowed handlers, so call it after every other route is registered.
func (ds *UIHost) Mount(r *router.Router) {
	ds.coreRouter = r
	dev.MaybeRegisterLiveReload(r)
	dev.MaybeRegisterLayoutLayer(r)
	ds.enforceStrict()
	ds.AutoCompileActions()
	ds.App.Router.ValidateFills()
	ds.App.Router.ValidateRequires()
	ds.App.Router.ValidateIntercepts()
	ds.enforceNoServerActionsOnEmbeds()

	r.Get("/__gofastr/runtime.js", http.HandlerFunc(ds.handleRuntimeJS))
	ds.mountEmbed(r)
	r.Get("/__gofastr/color-scheme.js", http.HandlerFunc(ds.handleColorSchemeJS))
	r.Get("/__gofastr/actions.js", http.HandlerFunc(ds.handleActionsJS))
	r.Get("/__gofastr/manifest.js", http.HandlerFunc(ds.handleManifestJS))
	r.Get("/__gofastr/app.css", http.HandlerFunc(ds.handleAppCSS))
	r.Get("/__gofastr/sse", http.HandlerFunc(ds.handleSSE))
	r.Post("/__gofastr/session", http.HandlerFunc(ds.handleCreateSession))
	r.Get("/__gofastr/session", http.HandlerFunc(methodNotAllowed))
	r.Post("/__gofastr/action", http.HandlerFunc(ds.handleServerAction))
	r.Get("/__gofastr/action", http.HandlerFunc(methodNotAllowed))
	r.Get("/__gofastr/widget/{id}", http.HandlerFunc(ds.handleWidgetJS))
	r.Get("/__gofastr/comp/{path...}", http.HandlerFunc(ds.handleComponentCSS))
	r.Get("/__gofastr/comp-bundle.css", http.HandlerFunc(ds.handleCompBundleCSS))
	r.Get("/__gofastr/widgets", http.HandlerFunc(ds.handleWidgetList))

	widget.SetSessionCheck(ds.widgetSessionAllowed)
	widget.SetAuthenticatedCheck(ds.widgetAuthenticated)

	r.Get("/__gofastr/runtime/{name}", http.HandlerFunc(widget.ServeRuntimeModule))
	r.Get("/__gofastr/compute/{path...}", http.HandlerFunc(widget.ServeComputeAsset))

	ds.mountDiscoveryAndPWA(r)

	r.NotFound(http.HandlerFunc(ds.serveOrRender))
	r.MethodNotAllowed(http.HandlerFunc(ds.serveMethodNotAllowed))
}

func (ds *UIHost) handleWidgetList(w http.ResponseWriter, req *http.Request) {
	if token := req.Header.Get(embedGrantHeader); token != "" {
		g, ok := ds.embedGrant(req)
		if !ok {
			i18n.HTTPError(w, req, http.StatusUnauthorized, i18n.StatusPhrase(http.StatusUnauthorized))
			return
		}
		credheader.StripAmbient(req.Header)
		path := ds.embedSurfacePath(g)
		if path == "" {
			path = "\x00none"
		}
		q := req.URL.Query()
		q.Set("page", (&url.URL{Path: path}).EscapedPath())
		scoped := req.Clone(req.Context())
		scoped.URL.RawQuery = q.Encode()
		widget.ServeWidgetList(w, scoped)
		return
	}
	if _, ok := ds.requireValidSession(w, req); !ok {
		return
	}
	widget.ServeWidgetList(w, req)
}

func (ds *UIHost) widgetSessionAllowed(req *http.Request) bool {
	if token := req.Header.Get(embedGrantHeader); token != "" {
		g, ok := ds.embedGrant(req)
		if !ok {
			return false
		}
		def, found := widget.GatedWidget(req)
		if !found {
			return false
		}
		path := ds.embedSurfacePath(g)
		return path != "" && def.IsAvailableOn(path)
	}
	_, ok := ds.verifySessionToken(readSessionCookieWith(req, ds.trustedFor(req)))
	return ok
}

func (ds *UIHost) widgetAuthenticated(req *http.Request) bool {
	if req.Header.Get(embedGrantHeader) != "" {
		return false
	}
	if _, scoped := access.HeldScopes(req.Context()); scoped {
		return false
	}
	u, ok := handler.GetUser(req.Context())
	return ok && u != nil
}

func (ds *UIHost) mountDiscoveryAndPWA(r *router.Router) {
	if ds.App != nil && ds.llmMDPublic {
		ds.mountPageLLMMD(r)
	}
	if ds.sitemapConfig != nil {
		r.Get("/sitemap.xml", http.HandlerFunc(ds.handleSitemap))
		r.Get("/sitemap/{part}", http.HandlerFunc(ds.handleSitemapPart))
	}
	if ds.robotsConfig != nil {
		r.Get("/robots.txt", http.HandlerFunc(ds.handleRobots))
	}
	ds.mountAppIcons(func(path string, h http.HandlerFunc) {
		r.Get(path, h)
	})
	if ds.pwaConfig != nil {
		r.Get("/manifest.webmanifest", http.HandlerFunc(ds.handlePWAManifest))
		r.Get("/service-worker.js", http.HandlerFunc(ds.handlePWAServiceWorker))
		r.Get("/__gofastr/pwa/register.js", http.HandlerFunc(ds.handlePWARegisterJS))
		r.Get("/__gofastr/pwa/offline", http.HandlerFunc(ds.handlePWAOffline))
	}
	ds.mountAgentReady(r)
}

// RoutePatterns returns the screen patterns the host serves, redirects excluded.
func (ds *UIHost) RoutePatterns() []string {
	routes := ds.App.Routes()
	patterns := make([]string, 0, len(routes))
	for _, route := range routes {
		if route.RedirectTo != "" {
			continue
		}
		patterns = append(patterns, route.Path)
	}
	return patterns
}

func writeBlock(w http.ResponseWriter, r *http.Request, res app.RenderResult) {
	reason := res.Reason
	if reason.IsZero() {
		reason = i18n.StatusPhrase(res.Status)
	}
	i18n.HTTPError(w, r, res.Status, reason, res.Params)
}

func servesAPIIndex(rt router.RegisteredRoute) bool {
	return rt.Method == http.MethodGet && rt.Pattern == "/api/llm.md"
}

func (ds *UIHost) mountPageLLMMD(r *router.Router) {
	coreApp := ds.App

	if coreApp.NoLLMMD {
		return
	}

	r.Get("/llm-pages.md", http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		setPageMarkdownHeaders(w)
		ctx := ds.requestCtx(req.Context(), req)
		if !slices.ContainsFunc(r.Routes(), servesAPIIndex) {
			ctx = app.WithoutAPIIndex(ctx)
		}
		w.Write([]byte(app.AppLLMMDCtx(ctx, coreApp)))
	}))

	seen := make(map[string]bool)
	for _, routePath := range coreApp.Router.Paths() {
		screen, ok := coreApp.Router.ScreenByPattern(routePath)
		if !ok {
			continue
		}
		if screen.NoLLMMD {
			continue
		}
		sc := screen
		base := routePath
		_, exact := coreApp.Router.Screens()[routePath]
		clean := strings.TrimRight(routePath, "/")
		route := clean + "/llm.md"
		if clean == "" {
			route = "/llm.md"
		}
		if seen[route] {
			continue
		}
		seen[route] = true
		r.Get(route, ds.pageLLMMDHandler(base, sc, exact))
	}
}

func (ds *UIHost) pageLLMMDHandler(base string, sc *app.Screen, exact bool) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		if exact {
			if !ds.servePageLLMMD(w, req, base, sc) {
				ds.handlePage(w, req)
			}
			return
		}
		ctx := ds.requestCtx(req.Context(), req)
		d := ds.App.PatternPolicy(ctx, sc)
		if d.Kind == app.DecisionBlock && d.NotFound {
			ds.ServeNotFound(w, req)
			return
		}
		setPageMarkdownHeaders(w)
		var md string
		if d.Kind != app.DecisionAllow {
			md = app.ScreenLLMMDWithheld(sc)
		} else {
			prefix := ds.llmMDSEOPrefix(ctx, base, sc, sc.Title, nil)
			md = app.ScreenLLMMDWithMeta(ctx, sc, prefix)
		}
		w.Write([]byte(md))
	}
}

func (ds *UIHost) isScreenPath(r *http.Request) bool {
	if ds.App == nil || ds.App.Router == nil {
		return false
	}
	path := routePath(r)
	if target, ok := ds.App.ResolveRedirect(path); ok && handler.IsSafeRelativePath(target) {
		return false
	}
	_, _, ok := ds.App.Router.Resolve(path)
	return ok
}

func screenAllow(routed string) string {
	methods := []string{http.MethodGet, http.MethodHead}
	for m := range strings.SplitSeq(routed, ",") {
		if m = strings.TrimSpace(m); m != "" && !slices.Contains(methods, m) {
			methods = append(methods, m)
		}
	}
	return strings.Join(methods, ", ")
}

func (ds *UIHost) serveOrRender(w http.ResponseWriter, r *http.Request) {
	if ds.refuseUncleanPath(w, r) {
		return
	}
	path := r.URL.Path
	if ds.redirectTrailingSlash(w, r) {
		return
	}
	if ds.serveStaticRoot(w, r, path) || ds.serveStaticFS(w, r, path) {
		return
	}
	if path == "/favicon.ico" || (ds.faviconURL != "" && path == ds.faviconURL) {
		w.Header().Set("Cache-Control", "private, max-age=3600")
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if ds.serveDynamicPageLLMMD(w, r, routePath(r)) {
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead && ds.isScreenPath(r) {
		ds.serveScreenMethodNotAllowed(w, r)
		return
	}
	ds.dispatchPage(w, r)
}

func (ds *UIHost) redirectTrailingSlash(w http.ResponseWriter, r *http.Request) bool {
	rp := routePath(r)
	if rp == "/" || strings.HasSuffix(rp, "/") {
		return false
	}
	if _, _, ok := ds.App.Router.Resolve(rp); ok {
		return false
	}
	if _, _, ok := ds.App.Router.Resolve(rp + "/"); !ok {
		return false
	}
	target := app.EscapeRoutePath(rp) + "/"
	if r.URL.RawQuery != "" {
		target += "?" + r.URL.RawQuery
	}
	http.Redirect(w, r, scrubCtl(target), http.StatusMovedPermanently)
	return true
}

func (ds *UIHost) serveStaticRoot(w http.ResponseWriter, r *http.Request, path string) bool {
	rel, info, ok := ds.staticRootFile(path)
	if !ok {
		return false
	}
	f, err := ds.staticRootOf().Open(filepath.FromSlash(rel))
	if err != nil {
		return false
	}
	defer f.Close()
	devStaticNoStore(w)
	ds.markVersionedStatic(w, r, assetKey{rel: rel}, f)
	http.ServeContent(w, corestatic.NormalizeETagPreconditions(r), path, info.ModTime(), f)
	return true
}

func (ds *UIHost) serveStaticFS(w http.ResponseWriter, r *http.Request, path string) bool {
	f, cleanPath, ok := ds.staticFSFile(path)
	if !ok {
		return false
	}
	devStaticNoStore(w)
	rs, seekable := f.(io.ReadSeeker)
	if seekable && wantsVersion(r) {
		if info, err := f.Stat(); err == nil && !info.IsDir() {
			ds.markVersionedStatic(w, r, assetKey{fromFS: true, rel: cleanPath}, f)
			http.ServeContent(w, corestatic.NormalizeETagPreconditions(r), path, info.ModTime(), rs)
			_ = f.Close()
			return true
		}
	} else if !seekable && !strings.HasSuffix(path, "/index.html") {
		if info, err := f.Stat(); err == nil && info.Mode().IsRegular() {
			serveStaticStream(w, r, cleanPath, f, info.Size(), info.ModTime())
			_ = f.Close()
			return true
		}
	}
	_ = f.Close()
	http.ServeFileFS(w, corestatic.NormalizeETagPreconditions(r), ds.staticFS, cleanPath)
	return true
}

func (ds *UIHost) serveDynamicPageLLMMD(w http.ResponseWriter, r *http.Request, path string) bool {
	base, scr, ok := ds.dynamicLLMMD(path)
	if !ok {
		return false
	}
	return ds.servePageLLMMD(w, r, base, scr)
}

func (ds *UIHost) servePageLLMMD(w http.ResponseWriter, r *http.Request, base string, scr *app.Screen) bool {
	pr := r.Clone(r.Context())
	esc := app.EscapeRoutePath(base)
	decoded, err := url.PathUnescape(esc)
	if err != nil {
		decoded = base
	}
	pr.URL.Path, pr.URL.RawPath = decoded, esc
	ctx, recorded := app.TrackStatus(ds.requestCtx(r.Context(), pr))
	res, ok := app.ScreenLLMMDForPath(ctx, ds.App, base)
	if res.Err != nil {
		setPageMarkdownHeaders(w)
		ds.servePageFailure(w, r, base, res.Err)
		return true
	}
	if !ok {
		return false
	}
	if status := pageStatus(app.RenderResult{Component: res.Component}, recorded()); status != 0 && status != http.StatusOK {
		return false
	}
	md := ds.LLMMDWithSEO(ctx, base, scr, res)
	setPageMarkdownHeaders(w)
	w.Write([]byte(md))
	return true
}

// LLMMDWithSEO returns res's markdown behind the screen's SEO front matter, the
// llm.md the host serves and the static export writes for base.
func (ds *UIHost) LLMMDWithSEO(ctx context.Context, base string, scr *app.Screen, res app.ScreenLLMMDResult) string {
	if !res.Allowed {
		return res.MD
	}
	if prefix := ds.llmMDSEOPrefix(res.WithResolvers(ctx), base, scr, res.Title, res.Component); prefix != "" {
		return prefix + "\n" + res.MD
	}
	return res.MD
}

func (ds *UIHost) llmMDSEOPrefix(ctx context.Context, base string, scr *app.Screen, title string, comp component.Component) string {
	if title == "" {
		title = scr.Title
	}
	seo := ds.localizeSEO(ctx, base, resolveScreenSEOFor(ctx, scr, comp))
	return screenSEOFrontMatter(title, seo)
}

// PageHandler renders the screen at path with full chrome, for a framework
// route that must own the path explicitly.
func (ds *UIHost) PageHandler(path string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if p := r.URL.Path; p != path && path != "" && !isDynamicScreenPath(path) {
			u := *r.URL
			u.Path = path
			u.RawPath = ""
			r2 := r.Clone(r.Context())
			r2.URL = &u
			ds.handlePage(w, r2)
			return
		}
		ds.handlePage(w, r)
	}
}

func isDynamicSegment(seg string) bool {
	return strings.HasPrefix(seg, ":") || (len(seg) >= 3 && seg[0] == '{' && seg[len(seg)-1] == '}')
}

func isDynamicScreenPath(path string) bool {
	for _, seg := range strings.Split(path, "/") {
		if isDynamicSegment(seg) {
			return true
		}
	}
	return false
}

// RenderStaticPage renders path as a full page for a static export, with no
// live channel.
func (ds *UIHost) RenderStaticPage(ctx context.Context, path string) (string, error) {
	page, _, err := ds.RenderStaticPageResult(ctx, path)
	return page, err
}

// RenderStaticPageResult is RenderStaticPage with the render's contained fill
// failures, which a static export refuses to bake in.
func (ds *UIHost) RenderStaticPageResult(ctx context.Context, path string) (string, []app.FillFailure, error) {
	ctx = context.WithValue(ctx, staticExportKey{}, true)
	if app.RequestFromContext(ctx) == nil {
		if req, err := pageRequest(ctx, path); err == nil {
			ctx = app.WithRequest(ctx, req)
		}
	}
	ctx = withRouteMatch(ctx, ds.App.Router, path)
	ctx = store.WithValues(ctx)
	ctx, recorded := app.TrackStatus(ctx)
	res, err := ds.App.RenderPageResult(ctx, path)
	if pe, ok := errors.AsType[*app.PageError](err); ok && pe.Policy {
		return "", nil, &PolicyBlockedError{Path: path, Decision: "not found"}
	}
	if err != nil {
		return "", nil, err
	}
	switch res.Kind {
	case app.DecisionAllow, app.DecisionRenderAlt:
	case app.DecisionRedirect:
		return "", nil, &PolicyBlockedError{Path: path, Decision: fmt.Sprintf("redirect to %q", res.URL)}
	default:
		return "", nil, &PolicyBlockedError{Path: path, Decision: fmt.Sprintf("block status %d", res.Status)}
	}
	if res.NotFoundOutlet {
		return "", nil, &NotFoundOutletError{Path: path}
	}
	if status := pageStatus(res, recorded()); status != 0 && status != http.StatusOK {
		return "", nil, &StatusPageError{Path: path, Status: status}
	}
	if searchrender.ContentOnly(ctx) {
		page := ds.injectSearchHead(ds.withOutcome(ctx, res), string(res.HTML), path, res.Component)
		return injectHeadData(ctx, page), res.FillFailures, nil
	}
	page := ds.injectChromeModeFor(ds.withOutcome(ctx, res), string(res.HTML), path, "", "", false, res.Component)
	page = injectDictateTemplate(render.WithIDScopeFrom(ctx, context.Background()), page)
	return injectHeadData(ctx, page), res.FillFailures, nil
}

func (ds *UIHost) injectSearchHead(ctx context.Context, page, pagePath string, comp component.Component) string {
	if _, title, _, ok := cutTitle(page); ok {
		ctx = withPageTitle(ctx, stdhtml.UnescapeString(title))
	}
	screenHead := ds.screenHeadHTML(ctx, pagePath, comp)
	if screenHead == "" {
		return page
	}
	return replaceChromeMarker(page, "</head>", markScreenHead(screenHead)+"\n</head>", "search head")
}

// RenderStaticNotFoundPage renders the not-found page for a static export's
// 404.html; ok is false without a root layout or when the render fails.
func (ds *UIHost) RenderStaticNotFoundPage(ctx context.Context, path string) (string, bool) {
	if ds.App == nil || ds.App.Router.GetDefaultLayout() == nil {
		return "", false
	}
	ctx = context.WithValue(ctx, staticExportKey{}, true)
	if app.RequestFromContext(ctx) == nil {
		if req, err := pageRequest(ctx, path); err == nil {
			ctx = app.WithRequest(ctx, req)
		}
	}
	ctx = withoutRouteMeta(store.WithValues(ctx))
	res, err := ds.App.RenderNotFoundPageResult(ctx, path, ds.notFoundBodyComponent(""))
	if err != nil {
		slog.Warn("uihost: static not-found render failed; exporting no 404.html", "err", err)
		return "", false
	}
	page := ds.injectChromeModeFor(ctx, string(res.HTML), path, "", "", false, res.Component)
	page = injectDictateTemplate(render.WithIDScopeFrom(ctx, context.Background()), page)
	return injectHeadData(ctx, page), true
}

func injectDictateTemplate(ctx context.Context, page string) string {
	if !strings.Contains(page, "data-cui-dictate") {
		return page
	}
	tpl := string(preset.DictateButtonTemplateHTML(ctx))
	if tpl == "" {
		return page
	}
	if strings.Contains(page, "</main>") {
		return replaceChromeMarker(page, "</main>", tpl+"</main>", "dictate button template")
	}
	return replaceChromeMarker(page, "</body>", tpl+"</body>", "dictate button template")
}
