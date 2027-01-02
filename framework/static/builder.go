package static

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	coreapp "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/compute"
	"github.com/DonaldMurillo/gofastr/core-ui/runtime"
	"github.com/DonaldMurillo/gofastr/core-ui/runtime/minify"
	"github.com/DonaldMurillo/gofastr/core-ui/urlprefix"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	corestatic "github.com/DonaldMurillo/gofastr/core/static"
	"github.com/DonaldMurillo/gofastr/core/textsafe"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
	"github.com/DonaldMurillo/gofastr/internal/rootfs"
)

// Builder writes a static snapshot of a UIHost's routes to a directory.
type Builder struct {
	// Host renders the pages. Its screens, actions and static assets must be configured.
	Host *uihost.UIHost
	// OutDir is the export directory. The files a build writes replace what is there.
	OutDir string
	// BasePath is the URL subpath the export is served under, such as
	// "/gofastr". Empty and "/" serve it at the root. Build removes a
	// trailing slash and refuses a base that is not a clean absolute URL path.
	BasePath string
	// Logger, when set, gets one line per file written, copied or skipped.
	Logger func(format string, args ...any)
	// ExtraDirs maps URL mount paths to filesystems copied into the export.
	// A file the build wrote or the static source provides wins over an
	// extra file at the same path.
	ExtraDirs map[string]fs.FS
	// ExcludeRoutes skips every route pattern equal to or under an entry,
	// by whole path segments. A page whose fill failed and was contained
	// fails the build unless its route is excluded.
	ExcludeRoutes []string
	// Handler, when set, serves the extra-script rail entries the host does
	// not own. Each is fetched and written, and one that does not answer
	// 200 fails the build. App.ExportStatic passes the app's router.
	Handler http.Handler
	// Contributors add files built from the exported pages, such as a search index.
	Contributors []Contributor
	// ContentSecurityPolicy is the policy every page carries as a meta and
	// _headers carries in full. Empty uses the built-in policy. Build
	// refuses one with a nonce source, a control byte, a quote or an angle
	// bracket.
	ContentSecurityPolicy string
	// TrustedTypesPolicies and NoTrustedTypes shape the built-in policy's
	// Trusted Types directives as middleware.SecurityHeadersConfig's
	// fields of the same names do; a ContentSecurityPolicy ignores both.
	TrustedTypesPolicies []string
	NoTrustedTypes       bool
	// MediaSources adds media-src 'self' and these sources to the built-in
	// policy, as middleware.SecurityHeadersConfig.MediaSources does. Build
	// refuses it beside a ContentSecurityPolicy, which it cannot change.
	MediaSources []string
	// ConnectSources adds connect-src 'self' and these sources to the built-in static CSP.
	ConnectSources []string

	extraDirs    map[string]fs.FS
	redirectDirs redirectDirs
}

// Contributor adds files to an export from its pages. ExportStart runs
// when a build begins, before any StaticPaths call, ExportPage gets each page's HTML before the static
// rewrites, and ExportFiles runs after the last page and returns files
// keyed by root-absolute URL path.
type Contributor interface {
	ExportStart(ctx context.Context) error
	ExportPage(path, html string) error
	ExportFiles(ctx context.Context) (map[string][]byte, error)
}

// HeaderRule is a single per-path header block appended to the generated
// _headers file after the root security header rules.
type HeaderRule struct {
	Path    string
	Headers [][2]string
}

// HeaderContributor is an optional interface a Contributor may implement to
// supply per-path HTTP headers (such as Content-Type and CORS for discovery
// documents) for the generated _headers file.
type HeaderContributor interface {
	ExportHeaders() []HeaderRule
}

// Result lists what a Build wrote.
type Result struct {
	Pages []string // route paths rendered, dynamic routes expanded
	// Assets holds the URL paths of the generated assets, docs,
	// contributor files and copied files written. Redirect pages,
	// _headers and _redirects are not listed.
	Assets []string
}

// Build renders every route of b.Host into b.OutDir with the assets its
// pages load, and returns what it wrote. A page with no static answer
// (gated, redirected, a 404 outlet or a status other than 200) is skipped
// with a warning; any other render failure fails the build.
// A non-portable route output path fails before the build writes any files.
func (b *Builder) Build(ctx context.Context) (Result, error) {
	base, err := exportBasePath(b.BasePath)
	if err != nil {
		return Result{}, err
	}
	build := *b
	build.BasePath = base
	return build.build(ctx)
}

const invalidBasePath = "static: invalid base path %q: use a clean absolute URL path such as /docs, or / for the root"

func exportBasePath(raw string) (string, error) {
	base := strings.TrimSuffix(raw, "/")
	if base == "" {
		return "", nil
	}
	subpath, ok := strings.CutPrefix(base, "/")
	if !ok {
		return "", fmt.Errorf(invalidBasePath, raw)
	}
	for _, segment := range strings.Split(subpath, "/") {
		decoded, err := url.PathUnescape(segment)
		if err != nil || !utf8.ValidString(decoded) {
			return "", fmt.Errorf(invalidBasePath, raw)
		}
		if segment == "" || decoded == "." || decoded == ".." || strings.ContainsAny(decoded, `/\`) ||
			strings.ContainsFunc(decoded, unicode.IsControl) {
			return "", fmt.Errorf(invalidBasePath, raw)
		}
		if strings.ContainsFunc(segment, unsafeBasePathRune) {
			return "", fmt.Errorf(invalidBasePath, raw)
		}
	}
	return base, nil
}

func unsafeBasePathRune(r rune) bool {
	if r > unicode.MaxASCII {
		return unicode.IsSpace(r)
	}
	return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' ||
		strings.ContainsRune("-._~!$()+;=@%", r))
}

func (b *Builder) build(ctx context.Context) (Result, error) {
	ctx = uihost.WithStaticBasePath(ctx, b.BasePath)
	if err := b.validateAndStart(ctx); err != nil {
		return Result{}, err
	}
	redirects := b.exportRedirects()
	locales, err := b.planLocales(ctx, redirects)
	if err != nil {
		return Result{}, err
	}
	b.redirectDirs = planRedirectDirs(locales, redirects)
	if err := os.MkdirAll(b.OutDir, 0o755); err != nil {
		return Result{}, fmt.Errorf("static: create out dir: %w", err)
	}
	b.initExtraDirs()

	res := Result{}
	rendered := newFileSet()
	pageOwner := map[string]string{}
	docs := map[string]bool{}

	renderedRoutes, err := b.renderLocales(locales, &res, rendered, pageOwner)
	if err != nil {
		return res, err
	}
	if err := b.writeContributorFiles(ctx, &res, pageOwner); err != nil {
		return res, err
	}
	redirectPlan, err := b.writeHeadersAndNotFound(ctx, locales, redirects, renderedRoutes, &res, rendered, pageOwner, docs)
	if err != nil {
		return res, err
	}
	frameworkAssetCount, err := b.writeSiteAssets(ctx, locales, &res, docs)
	if err != nil {
		return res, err
	}
	if err := b.copyAndFinish(ctx, redirectPlan, renderedRoutes, frameworkAssetCount, &res, rendered, docs); err != nil {
		return res, err
	}
	return res, nil
}

func (b *Builder) validateAndStart(ctx context.Context) error {
	if b.Host == nil {
		return fmt.Errorf("static: Host is required")
	}
	if strings.TrimSpace(b.OutDir) == "" {
		return fmt.Errorf("static: OutDir is required")
	}
	if strings.TrimSpace(b.ContentSecurityPolicy) != "" && len(b.MediaSources) > 0 {
		return fmt.Errorf("static: MediaSources has no effect beside ContentSecurityPolicy: add the media-src directive to ContentSecurityPolicy or drop it to use the built-in policy")
	}
	if strings.TrimSpace(b.ContentSecurityPolicy) != "" && len(b.ConnectSources) > 0 {
		return fmt.Errorf("static: ConnectSources has no effect beside ContentSecurityPolicy: add the connect-src directive to ContentSecurityPolicy or drop it to use the built-in policy")
	}
	if err := checkExportCSP(b.policy()); err != nil {
		return err
	}
	if _, _, err := b.pageManifest(); err != nil {
		return err
	}
	for _, c := range b.Contributors {
		if err := c.ExportStart(ctx); err != nil {
			return fmt.Errorf("static: contributor start: %w", err)
		}
	}
	return nil
}

func (b *Builder) initExtraDirs() {
	b.extraDirs = make(map[string]fs.FS, len(b.ExtraDirs))
	for mount, fsys := range b.ExtraDirs {
		b.extraDirs[mount] = rootfs.ConfineDirFS(fsys)
	}
}

func (b *Builder) renderLocales(locales []exportLocale, res *Result, rendered *fileSet, pageOwner map[string]string) ([]string, error) {
	var renderedRoutes []string
	for _, locale := range locales {
		expand := func(route string) ([]string, error) { return locale.paths[route], nil }
		err := walk(locale.ctx, b.Host, b.routeExcluded, nil, b.log, expand, nil, func(route, p, page string) error {
			return b.writeRenderedPage(locale, route, p, page, res, rendered, pageOwner, &renderedRoutes)
		})
		if err != nil {
			return nil, err
		}
	}
	return renderedRoutes, nil
}

func (b *Builder) writeRenderedPage(locale exportLocale, route, p, page string, res *Result, rendered *fileSet, pageOwner map[string]string, renderedRoutes *[]string) error {
	p = locale.path(p)
	if locale.rule.Prefix != "" {
		page = string(urlprefix.HTML([]byte(page), locale.rule))
	}
	for _, c := range b.Contributors {
		if err := c.ExportPage(p, page); err != nil {
			return fmt.Errorf("static: contributor on %q: %w", p, err)
		}
	}
	file := filepath.ToSlash(pathToFile(p))
	if prev, dup := pageOwner[foldPath(file)]; dup {
		return fmt.Errorf("static: pages %q and %q both export to %s; give one of them another path", prev, p, file)
	}
	pageOwner[foldPath(file)] = p
	html := b.applyStaticMode(locale.ctx, page)
	dst := filepath.Join(b.OutDir, pathToFile(p))
	if err := b.writeGenerated(dst, []byte(html)); err != nil {
		return err
	}
	b.log("rendered %s -> %s", p, dst)
	res.Pages = append(res.Pages, p)
	rendered.add(file)
	if !slices.Contains(*renderedRoutes, route) {
		*renderedRoutes = append(*renderedRoutes, route)
	}
	return nil
}

func (b *Builder) writeContributorFiles(ctx context.Context, res *Result, pageOwner map[string]string) error {
	for _, c := range b.Contributors {
		files, err := c.ExportFiles(ctx)
		if err != nil {
			return fmt.Errorf("static: contributor files: %w", err)
		}
		if err := b.writeOneContributorFiles(files, res, pageOwner); err != nil {
			return err
		}
	}
	return nil
}

func (b *Builder) writeOneContributorFiles(files map[string][]byte, res *Result, pageOwner map[string]string) error {
	for _, urlPath := range slices.Sorted(maps.Keys(files)) {
		if !strings.HasPrefix(urlPath, "/") {
			return fmt.Errorf("static: contributor file %q is not a root-absolute path", urlPath)
		}
		body := files[urlPath]
		urlPath = path.Clean(urlPath)
		rel := strings.TrimPrefix(urlPath, "/")
		if f := foldPath(rel); f == foldPath("_headers") || f == foldPath("_redirects") {
			return fmt.Errorf("static: contributor file %s: the export writes _headers and _redirects itself; ship extra rules in the static dir, which are appended", urlPath)
		}
		if prev, dup := pageOwner[foldPath(rel)]; dup {
			return fmt.Errorf("static: pages %q and %q both export to %s; give one of them another path", prev, urlPath, rel)
		}
		pageOwner[foldPath(rel)] = urlPath
		if err := b.writeRawAsset(urlPath, body); err != nil {
			return err
		}
		res.Assets = append(res.Assets, urlPath)
		b.log("wrote contributor file %s", urlPath)
	}
	return nil
}

func (b *Builder) writeHeadersAndNotFound(ctx context.Context, locales []exportLocale, redirects []exportRedirect, renderedRoutes []string, res *Result, rendered *fileSet, pageOwner map[string]string, docs map[string]bool) (*redirectPlan, error) {
	if err := b.writeHeadersFile(); err != nil {
		return nil, fmt.Errorf("static: write _headers: %w", err)
	}
	rendered.add("_headers")
	redirectPlan, err := b.planRedirects(locales, redirects, pageSet(res.Pages), rendered, pageOwner)
	if err != nil {
		return nil, err
	}
	if err := b.writeNotFoundPage(ctx, res, docs); err != nil {
		return nil, err
	}
	if err := b.slashLinks(*res, exportedRouteSet(renderedRoutes, redirects)); err != nil {
		return nil, err
	}
	return redirectPlan, nil
}

func (b *Builder) writeNotFoundPage(ctx context.Context, res *Result, docs map[string]bool) error {
	if b.staticSourceHas("404.html") {
		b.log("kept the static source 404.html")
		return nil
	}
	page, ok := b.Host.RenderStaticNotFoundPage(ctx, "/")
	if !ok {
		return nil
	}
	html := b.applyStaticMode(ctx, page)
	dst := filepath.Join(b.OutDir, "404.html")
	if err := b.writeGenerated(dst, []byte(html)); err != nil {
		return err
	}
	res.Assets = append(res.Assets, "/404.html")
	docs["404.html"] = true
	b.log("rendered not-found page -> %s", dst)
	return nil
}

func exportedRouteSet(renderedRoutes []string, redirects []exportRedirect) map[string]bool {
	out := make(map[string]bool, len(renderedRoutes)+len(redirects))
	for _, r := range renderedRoutes {
		out[r] = true
	}
	for _, red := range redirects {
		out[red.from] = true
	}
	return out
}

func (b *Builder) writeSiteAssets(ctx context.Context, locales []exportLocale, res *Result, docs map[string]bool) (int, error) {
	if !b.Host.App.NoLLMMD {
		for _, locale := range locales {
			if err := b.writeLLMMD(locale, res, docs); err != nil {
				return 0, err
			}
		}
	}
	if err := b.dumpSEOAssets(res); err != nil {
		return 0, err
	}
	if err := b.dumpAppIcons(res); err != nil {
		return 0, err
	}
	if err := b.writeRuntimeAssets(res); err != nil {
		return 0, err
	}
	if err := b.dumpWidgetAssets(ctx, res, docs); err != nil {
		return 0, err
	}
	return len(res.Assets), nil
}

type generatedAsset struct {
	urlPath string
	body    []byte
	binary  bool
}

func (b *Builder) writeRuntimeAssets(res *Result) error {
	assets, err := b.collectRuntimeAssets()
	if err != nil {
		return err
	}
	computeAssets, err := collectComputeAssets()
	if err != nil {
		return err
	}
	assets = append(assets, computeAssets...)
	for _, a := range assets {
		dst := filepath.Join(b.OutDir, filepath.FromSlash(strings.TrimPrefix(a.urlPath, "/")))
		body := a.body
		if !a.binary {
			body = b.rewriteJSAsset(body)
		}
		if err := b.writeGenerated(dst, body); err != nil {
			return err
		}
		res.Assets = append(res.Assets, a.urlPath)
		b.log("wrote %s", a.urlPath)
	}
	return nil
}

func (b *Builder) collectRuntimeAssets() ([]generatedAsset, error) {
	colorScheme, err := runtime.ColorSchemeJS()
	if err != nil {
		return nil, fmt.Errorf("static: color-scheme.js: %w", err)
	}
	assets := []generatedAsset{
		{urlPath: "/__gofastr/runtime.js", body: []byte(runtime.MustStaticJS())},
		{urlPath: "/__gofastr/color-scheme.js", body: []byte(colorScheme)},
	}
	if b.hasLazyScreen() {
		lazyJS, err := runtime.LazyLoaderJS()
		if err != nil {
			return nil, fmt.Errorf("static: lazy.js: %w", err)
		}
		assets = append(assets, generatedAsset{urlPath: "/__gofastr/lazy.js", body: []byte(lazyJS)})
	}
	if js := b.Host.GetActionJS(); js != "" {
		assets = append(assets, generatedAsset{urlPath: "/__gofastr/actions.js", body: []byte(js)})
	}
	if appBody := b.Host.AppCSS(); appBody != "" {
		assets = append(assets, generatedAsset{urlPath: "/__gofastr/app.css", body: []byte(minify.ServedCSS(appBody))})
	}
	for url, css := range b.Host.ComponentCSSFiles() {
		assets = append(assets, generatedAsset{urlPath: url, body: []byte(css)})
	}
	for _, name := range runtime.ModuleNames() {
		if body, ok := runtime.Module(name); ok {
			assets = append(assets, generatedAsset{urlPath: "/__gofastr/runtime/" + name + ".js", body: []byte(body)})
		}
	}
	return assets, nil
}

func (b *Builder) hasLazyScreen() bool {
	if b.Host == nil || b.Host.App == nil || b.Host.App.Router == nil {
		return false
	}
	for _, p := range b.Host.App.Router.Paths() {
		if scr, ok := b.Host.App.Router.ScreenByPattern(p); ok && scr != nil && scr.LazyJS != "" {
			return true
		}
	}
	return false
}

func collectComputeAssets() ([]generatedAsset, error) {
	var assets []generatedAsset
	computeAssets := compute.Manifest()
	for _, name := range slices.Sorted(maps.Keys(computeAssets)) {
		var buf bytes.Buffer
		if a, ok := compute.LookupWorker(name); ok {
			_, _ = a.WriteTo(&buf)
			assets = append(assets, generatedAsset{urlPath: "/__gofastr/compute/" + name + ".js", body: bytes.Clone(buf.Bytes())})
			buf.Reset()
		}
		if a, ok := compute.LookupWASM(name); ok {
			_, _ = a.WriteTo(&buf)
			assets = append(assets, generatedAsset{urlPath: "/__gofastr/compute/" + name + ".wasm", body: bytes.Clone(buf.Bytes()), binary: true})
		}
		if fsys, ok := compute.LookupFS(name); ok {
			fsAssets, err := collectComputeFSAssets(name, fsys)
			if err != nil {
				return nil, err
			}
			assets = append(assets, fsAssets...)
		}
	}
	return assets, nil
}

func collectComputeFSAssets(name string, fsys fs.FS) ([]generatedAsset, error) {
	var assets []generatedAsset
	err := fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return fmt.Errorf("static: compute fs %q (%s): %w", name, p, walkErr)
		}
		if p == "." {
			return nil
		}
		if err := validateComputeFSRelPath(name, p); err != nil {
			return err
		}
		if d.IsDir() {
			if corestatic.RefusesIn(fsys, p) {
				return fs.SkipDir
			}
			return nil
		}
		asset, ok, err := readComputeFSAsset(name, fsys, p, d)
		if err != nil || !ok {
			return err
		}
		assets = append(assets, asset)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return assets, nil
}

func validateComputeFSRelPath(name, p string) error {
	if err := refuseSeparatorName(p); err != nil {
		return err
	}
	if path.Clean("/"+p) != "/"+p {
		return fmt.Errorf("static: compute fs %q has non-canonical path %q", name, p)
	}
	return nil
}

func readComputeFSAsset(name string, fsys fs.FS, p string, d fs.DirEntry) (generatedAsset, bool, error) {
	if !d.Type().IsRegular() || corestatic.RefusesIn(fsys, p) {
		return generatedAsset{}, false, nil
	}
	data, err := fs.ReadFile(fsys, p)
	if err != nil {
		return generatedAsset{}, false, fmt.Errorf("static: compute fs %q read %s: %w", name, p, err)
	}
	ext := strings.ToLower(path.Ext(p))
	return generatedAsset{
		urlPath: "/__gofastr/compute/" + name + "/" + p,
		body:    data,
		binary:  ext != ".js" && ext != ".mjs",
	}, true, nil
}

func (b *Builder) copyAndFinish(ctx context.Context, redirectPlan *redirectPlan, renderedRoutes []string, frameworkAssetCount int, res *Result, rendered *fileSet, docs map[string]bool) error {
	if err := b.copyStaticSources(redirectPlan, res, rendered, docs); err != nil {
		return err
	}
	if err := b.dumpExtraDirs(res, rendered); err != nil {
		return err
	}
	if err := b.dumpRailScripts(ctx, res, renderedRoutes, rendered); err != nil {
		return err
	}
	pwa, err := b.planPWAAssets(redirectPlan)
	if err != nil {
		return err
	}
	if err := checkCaseTwins(collectExportPaths(res, rendered, docs, pwa)); err != nil {
		return err
	}
	if err := b.publishRedirects(redirectPlan); err != nil {
		return err
	}
	if err := b.pruneStalePages(*res, rendered, docs); err != nil {
		return err
	}
	if err := respell(b.OutDir, writtenPaths(res, rendered, docs)); err != nil {
		return err
	}
	if err := b.dumpPWAAssets(pwa, res, frameworkAssetCount, rendered); err != nil {
		return err
	}
	return respell(b.OutDir, writtenPaths(res, rendered, docs))
}

func (b *Builder) copyStaticSources(redirectPlan *redirectPlan, res *Result, rendered *fileSet, docs map[string]bool) error {
	built := newFileSet()
	for _, rel := range writtenPaths(res, rendered, docs) {
		built.add(rel)
	}
	if dir := b.Host.StaticDir(); dir != "" {
		return copyDir(dir, b.OutDir, built, b.redirectDirs, &redirectPlan.rules, res, b.log)
	}
	if fsys := b.Host.StaticFS(); fsys != nil {
		return copyFS(fsys, b.OutDir, built, b.redirectDirs, &redirectPlan.rules, res, b.log)
	}
	return nil
}

func collectExportPaths(res *Result, rendered *fileSet, docs map[string]bool, pwa *pwaPlan) []string {
	paths := writtenPaths(res, rendered, docs)
	if pwa == nil {
		return paths
	}
	for _, p := range pwa.paths {
		if pwa.generated[p] {
			paths = append(paths, p)
		}
	}
	if pwa.generated[pwaOfflineFile] {
		paths = append(paths, strings.TrimPrefix(pwaOfflinePath, "/"))
	}
	return paths
}

type exportLocale struct {
	ctx   context.Context
	set   i18n.PathLocales
	tag   string
	rule  urlprefix.Rule
	paths map[string][]string
}

func (l exportLocale) path(p string) string { return l.set.Path(l.tag, p) }

func (b *Builder) planLocales(ctx context.Context, redirects []exportRedirect) ([]exportLocale, error) {
	locales, byPrefix := b.Host.PathLocales()
	tags := []string{""}
	if byPrefix {
		tags = locales.All()
	}
	routes := b.Host.App.Routes()
	out := make([]exportLocale, 0, len(tags))
	for _, tag := range tags {
		locale := exportLocale{ctx: ctx, paths: make(map[string][]string)}
		if byPrefix {
			locale.ctx = localeContext(ctx, locales, tag)
			locale.set, locale.tag = locales, tag
			locale.rule = urlprefix.Rule{Prefix: i18n.PathPrefix(locale.ctx), Locales: tags, Keep: b.keepUnprefixed}
		}
		for _, route := range routes {
			if route.RedirectTo != "" || b.routeExcluded(route.Path) {
				continue
			}
			paths, err := expandRoute(locale.ctx, b.Host.App, route.Path)
			if err != nil {
				return nil, fmt.Errorf("static: expand %q: %w", route.Path, err)
			}
			for _, p := range paths {
				if _, redirected := b.Host.App.ResolveRedirect(p); redirected {
					continue
				}
				if err := checkRouteOutput(route.Path, locale.path(p)); err != nil {
					return nil, err
				}
			}
			locale.paths[route.Path] = paths
		}
		for _, redirect := range redirects {
			if err := checkRouteOutput(redirect.from, coreapp.RoutePath(locale.path(redirect.from))); err != nil {
				return nil, err
			}
		}
		out = append(out, locale)
	}
	return out, nil
}

// Walk renders every page an export of host would write, in route order,
// and passes each to fn with its live HTML. skip, when set, is asked about
// each route pattern and expanded path before it renders. A page that
// fails to render reaches fn with an empty html and the error; fn
// returning nil walks on, and an error stops the walk.
func Walk(ctx context.Context, host *uihost.UIHost, skip func(path string) bool, fn func(path, html string, err error) error) error {
	if host == nil {
		return fmt.Errorf("static: Walk needs a host")
	}
	if skip == nil {
		skip = func(string) bool { return false }
	}
	expand := func(route string) ([]string, error) { return expandRoute(ctx, host.App, route) }
	return walk(ctx, host, skip, skip, nil, expand,
		func(path string, err error) error { return fn(path, "", err) },
		func(_, p, page string) error { return fn(p, page, nil) })
}

func walk(ctx context.Context, host *uihost.UIHost, excluded, skipPath func(string) bool, logf func(string, ...any), expand func(string) ([]string, error), fail func(path string, err error) error, fn func(route, path, page string) error) error {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	if fail == nil {
		fail = func(_ string, err error) error { return err }
	}
	for _, route := range host.App.Routes() {
		if excluded(route.Path) {
			logf("skipped excluded route %s", route.Path)
			continue
		}
		if route.RedirectTo != "" {
			continue
		}
		paths, err := expand(route.Path)
		if err != nil {
			if err := fail(route.Path, fmt.Errorf("static: expand %q: %w", route.Path, err)); err != nil {
				return err
			}
			continue
		}
		for _, p := range paths {
			if skipPath != nil && skipPath(p) {
				continue
			}
			if _, redirected := host.App.ResolveRedirect(p); redirected {
				logf("skipped %s: a redirect takes its path", p)
				continue
			}
			page, fillFailures, err := host.RenderStaticPageResult(ctx, p)
			if err != nil {
				if blocked, ok := errors.AsType[*uihost.PolicyBlockedError](err); ok {
					slog.Warn("static: skipped gated screen: policy refused the static render; the route stays reachable via the live server. Use a policy that RenderAlts (e.g. a login prompt) to keep the page in the export.",
						"path", p, "decision", blocked.Decision)
					continue
				}
				if nf, ok := errors.AsType[*uihost.NotFoundOutletError](err); ok {
					slog.Warn("static: skipped 404-outlet route: a FallbackNotFound outlet had no fill at build time, the route's own answer is 404; it stays reachable via the live server",
						"path", nf.Path)
					continue
				}
				if st, ok := errors.AsType[*uihost.StatusPageError](err); ok {
					slog.Warn("static: skipped page that answers a status other than 200; a static host would serve it as 200, so it stays reachable via the live server",
						"path", st.Path, "status", st.Status)
					continue
				}
				if err := fail(p, fmt.Errorf("static: render %q: %w", p, err)); err != nil {
					return err
				}
				continue
			}
			if len(fillFailures) > 0 {
				parts := make([]string, 0, len(fillFailures))
				for _, f := range fillFailures {
					parts = append(parts, fmt.Sprintf("%s (%v)", f.Addr, textsafe.StripUnsafe(f.Err.Error())))
				}
				if err := fail(p, fmt.Errorf(
					"static: render %q refused: %d fill(s) failed and were contained (a live server degrades the outlet; the export will not bake it): %s",
					p, len(fillFailures), strings.Join(parts, "; "))); err != nil {
					return err
				}
				continue
			}
			if err := fn(route.Path, p, page); err != nil {
				return err
			}
		}
	}
	return nil
}

func (b *Builder) routeExcluded(pattern string) bool {
	for _, ex := range b.ExcludeRoutes {
		ex = strings.TrimSuffix(ex, "/")
		if ex == "" {
			continue
		}
		if pattern == ex || strings.HasPrefix(pattern, ex+"/") {
			return true
		}
	}
	return false
}

func (b *Builder) log(format string, args ...any) {
	if b.Logger != nil {
		b.Logger(format, args...)
	}
}

func expandRoute(ctx context.Context, app *coreapp.App, pattern string) ([]string, error) {
	if !coreapp.RouteHasParams(pattern) {
		return []string{pattern}, nil
	}
	screen, ok := app.Router.ScreenByPattern(pattern)
	if !ok {
		return nil, nil
	}
	provider, hasPaths := screen.Component.(coreapp.StaticPathsProvider)
	if !hasPaths {
		slog.Warn("static: dynamic route has no StaticPaths: skipping; implement StaticPaths on the screen to export its pages",
			"route", pattern)
		return nil, nil
	}
	paths := provider.StaticPaths(ctx)
	if len(paths) == 0 {
		slog.Warn("static: dynamic route's StaticPaths returned no paths: skipping; return at least one concrete path to export its pages",
			"route", pattern)
		return nil, nil
	}
	return expandParams(ctx, pattern, paths)
}

func expandParams(_ context.Context, pattern string, sets []map[string]string) ([]string, error) {
	var out []string
	for _, params := range sets {
		url, err := applyParams(pattern, params)
		if err != nil {
			return nil, err
		}
		out = append(out, url)
	}
	return out, nil
}

func applyParams(pattern string, params map[string]string) (string, error) {
	for _, part := range strings.Split(pattern, "/") {
		if !strings.HasPrefix(part, ":") || len(part) <= 1 {
			continue
		}
		key := coreapp.ParamName(part)
		v, ok := params[key]
		if !ok {
			continue
		}
		if err := validateDiskValue(key, v, part); err != nil {
			return "", err
		}
	}
	return coreapp.PatternPath(pattern, params), nil
}

func validateDiskValue(key, v, part string) error {
	if v == "" {
		return fmt.Errorf("static: empty StaticPaths value for %q", key)
	}
	if strings.ContainsAny(v, "\\\x00") {
		return fmt.Errorf("static: StaticPaths value for %q contains a NUL or a backslash: %q", key, v)
	}
	disk := hostPath(coreapp.PatternPath(part, map[string]string{key: v}))
	for comp := range strings.SplitSeq(disk, "/") {
		if comp == "" || comp == "." || comp == ".." {
			return fmt.Errorf("static: StaticPaths value for %q writes an empty or traversal path component: %q", key, v)
		}
	}
	return nil
}

func localeContext(ctx context.Context, locales i18n.PathLocales, tag string) context.Context {
	return i18n.WithPathLocale(i18n.WithContext(ctx, i18n.Locale{Tag: tag}), locales, tag)
}

func (b *Builder) writeRawAsset(urlPath string, body []byte) error {
	if err := refuseSeparatorName(urlPath); err != nil {
		return err
	}
	dst := filepath.Join(b.OutDir, filepath.FromSlash(strings.TrimPrefix(urlPath, "/")))
	return b.writeGenerated(dst, body)
}

func hostPath(p string) string {
	if d, err := url.PathUnescape(coreapp.EscapeRoutePath(p)); err == nil {
		return d
	}
	return p
}

func pathToFile(p string) string {
	clean := strings.Trim(hostPath(p), "/")
	if clean == "" {
		return "index.html"
	}
	return filepath.Join(clean, "index.html")
}
