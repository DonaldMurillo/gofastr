package appgen

import (
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	stdpath "path"
	"path/filepath"
	"strings"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appspec"
	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core/render"
	corestatic "github.com/DonaldMurillo/gofastr/core/static"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/internal/chromehref"
)

type navHrefFinding struct{ Path, Href string }

func (f navHrefFinding) Message() string {
	return fmt.Sprintf("%s %q may point at a path nothing serves: the generated app's strict boot refuses an unserved chrome link; register a route or fix the link", f.Path, f.Href)
}

// LintNavHrefs warns on nav links the generated app may not serve; projectDir is where the static dir is read, or empty.
func LintNavHrefs(bp appspec.AppSpec, projectDir string) []navHrefFinding {
	if len(bp.Nav) == 0 || bp.IsFragment() {
		return nil
	}
	routeApp := bp.RouteApp()
	p := navHrefProbe{
		routeApp: routeApp,
		mux:      buildNavProbeMux(bp, routeApp),
		screens:  appSpecScreenProbeRouter(appspec.AppSpecSynthesizeCRUDScreens(bp)),
	}
	if projectDir != "" {
		if dir := appSpecEffectiveStaticDir(bp); dir != "" {
			if root, err := os.OpenRoot(filepath.Join(projectDir, dir)); err == nil {
				p.staticRoot = root
				defer root.Close()
			}
		}
	}
	var findings []navHrefFinding
	p.walk(bp.Nav, "nav", &findings)
	return findings
}

func buildNavProbeMux(bp appspec.AppSpec, routeApp appspec.AppSpecApp) *http.ServeMux {
	mux := http.NewServeMux()
	serve := func(pattern string) {
		defer func() { _ = recover() }()
		mux.Handle(pattern, http.NotFoundHandler())
	}
	registerNavEntityRoutes(bp, serve)
	if routeApp.Auth.Enabled {
		base := strings.TrimRight(routeApp.Auth.BasePath, "/")
		if base == "" {
			base = "/auth"
		}
		serve("GET " + base + "/me")
		for _, suffix := range []string{"/login", "/logout", "/register", "/password"} {
			serve("POST " + base + suffix)
		}
	}
	for _, pattern := range appspec.AppSpecFrameworkRoutePatterns(bp) {
		serve(pattern)
	}
	registerNavAdminRoutes(bp, routeApp, serve)
	if routeApp.PWA.Enabled {
		for _, p := range []string{"/icons/icon-192.png", "/icons/icon-512.png", "/icons/icon-maskable.png", "/__gofastr/pwa/register.js", "/__gofastr/pwa/offline"} {
			serve(p)
		}
	}
	return mux
}

func registerNavEntityRoutes(bp appspec.AppSpec, serve func(string)) {
	for _, decl := range bp.Entities {
		if !appspec.EntityDeclarationCRUDEnabled(decl) {
			continue
		}
		cfg, err := decl.Config()
		if err != nil {
			continue
		}
		mount := navEntityAPIMount(bp, decl)
		for _, pattern := range crud.CrudRoutePatterns(mount, crud.CrudRouteOptions{States: cfg.States, Key: cfg.PrimaryKey}) {
			serve(pattern)
		}
		serve("POST " + mount + "/_bulk")
		serve("GET " + mount + "/_export.csv")
		serve("POST " + mount + "/_pick")
	}
	for _, ep := range bp.Endpoints {
		for _, decl := range bp.Entities {
			if ep.Entity == decl.Name {
				serve(strings.ToUpper(ep.Method) + " " + navEntityAPIMount(bp, decl) + "/" + ep.Path)
			}
		}
	}
}

func registerNavAdminRoutes(bp appspec.AppSpec, routeApp appspec.AppSpecApp, serve func(string)) {
	if !routeApp.Admin.Enabled {
		return
	}
	base := strings.TrimRight(routeApp.Admin.Path, "/")
	if base == "" {
		base = "/admin"
	}
	for _, suffix := range []string{"", "/search", "/shortcuts", "/account", "/audit"} {
		serve(base + suffix)
	}
	for _, decl := range bp.Entities {
		mount := base + "/entities/" + decl.Name
		for _, suffix := range []string{"", "/create", "/{id}"} {
			serve(mount + suffix)
		}
	}
}

type navHrefProbe struct {
	routeApp   appspec.AppSpecApp
	mux        *http.ServeMux
	screens    *app.Router
	staticRoot *os.Root
}

func (p navHrefProbe) screenServes(path string) bool {
	_, _, ok := p.screens.Resolve(app.RoutePath(path))
	if !ok && path != "/" && !strings.HasSuffix(path, "/") {
		_, _, ok = p.screens.Resolve(app.RoutePath(path + "/"))
	}
	return ok
}

func (p navHrefProbe) pathServed(path string) bool {
	if p.routeApp.LocalePrefixes {
		seg, rest, _ := strings.Cut(strings.TrimPrefix(path, "/"), "/")
		if locale, _ := url.PathUnescape(seg); localeShaped(locale) {
			path = "/" + rest
		}
	}
	if _, pattern := p.mux.Handler(&http.Request{Method: http.MethodGet, URL: navPathURL(path)}); pattern != "" || p.screenServes(path) {
		return true
	}
	if p.routeApp.LLMMD && strings.HasSuffix(path, "/llm.md") {
		base := strings.TrimSuffix(path, "/llm.md")
		if base == "" {
			base = "/"
		}
		if p.screenServes(base) {
			return true
		}
	}
	return p.staticRoot != nil && path != "/" && navStaticServes(p.staticRoot, navPathURL(path).Path)
}

func (p navHrefProbe) walk(items []appspec.AppSpecNavItem, prefix string, findings *[]navHrefFinding) {
	for i, item := range items {
		if p.routeApp.Auth.Enabled && item.Role != "" {
			continue
		}
		at := fmt.Sprintf("%s[%d]", prefix, i)
		if path, _, internal := chromehref.Classify(item.Href); internal && !p.pathServed(path) {
			*findings = append(*findings, navHrefFinding{Path: at + ".href", Href: item.Href})
		}
		p.walk(item.Items, at+".items", findings)
	}
}

func appSpecScreenProbeRouter(bp appspec.AppSpec) *app.Router {
	router := app.NewRouter()
	for _, screen := range bp.Screens {
		func() {
			defer func() { _ = recover() }()
			router.Screen(&app.Screen{Path: appSpecScreenPattern(bp, screen), Component: screenRouteProbe{route: screen.Route}}, nil)
		}()
	}
	return router
}

type screenRouteProbe struct{ route string }

func (screenRouteProbe) Render() render.HTML         { return "" }
func (screenRouteProbe) SetParams(map[string]string) {}

func navStaticServes(root *os.Root, path string) bool {
	rel := strings.TrimPrefix(stdpath.Clean("/"+path), "/")
	fsys, check := root.FS(), rel
	if sub, ok := strings.CutPrefix(rel, ".well-known/"); ok {
		public, err := fs.Sub(fsys, ".well-known")
		if err != nil {
			return false
		}
		fsys, check = public, sub
	}
	if corestatic.RefusesIn(fsys, check) {
		return false
	}
	info, err := root.Stat(rel)
	return err == nil && !info.IsDir()
}

func navPathURL(path string) *url.URL {
	decoded, err := url.PathUnescape(path)
	if err != nil {
		return &url.URL{Path: path}
	}
	return &url.URL{Path: decoded, RawPath: path}
}
func navEntityAPIMount(bp appspec.AppSpec, decl entity.EntityDeclaration) string {
	return appSpecEntityAPIPath(bp.RouteApp().APIBase(), decl)
}
