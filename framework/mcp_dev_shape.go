package framework

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"

	uiapp "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/mcp"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/internal/devstate"
)

// registerDevShapeTools serves what app_routes leaves out: the pages, the entities, and what answers a URL.
func (a *App) registerDevShapeTools() error {
	tools := []mcpToolSpec{
		{
			name: "app_pages",
			description: "List the app's pages: path, title, layouts, how many access policies guard each, and the Go type and source file that render it. " +
				"Use it to find the file behind a page. app_routes does not list pages.",
			schema:  toolSchema(nil, map[string]any{"contains": prop("string", "Keep only pages whose path, title or type holds this text, in any letter case.")}),
			handler: a.toolPages,
		},
		{
			name: "app_entities",
			description: "List the app's entities with their table, API path and relations, or pass `name` for one entity in full: fields and their rules, " +
				"key, owner and tenant scope, access permissions, search fields, indexes and custom endpoints.",
			schema:  toolSchema(nil, map[string]any{"name": prop("string", "Return this entity in full.")}),
			handler: a.toolEntities,
		},
		{
			name: "app_find_route",
			description: "Tell what answers a URL: the route or page that matches, its Go handler and source file, where a redirect leads, or, when nothing does, " +
				"the methods the path takes. Use it on a 404 or 405, or to find the code behind a URL.",
			schema: toolSchema([]string{"path"}, map[string]any{
				"path":   prop("string", "A concrete path, such as /api/posts/42."),
				"method": prop("string", "Default GET."),
			}),
			handler: a.toolFindRoute,
		},
	}
	for i := range tools {
		tools[i].handler = devstate.Explained(tools[i].handler)
	}
	return a.registerBuiltinTools("dev shape tool", tools, readOnlyToolHints(), mcp.WithDevImplied())
}

func (a *App) siteApps() []*uiapp.App {
	var out []*uiapp.App
	for _, m := range a.mountables {
		if host, ok := m.(interface{ UIApp() *uiapp.App }); ok {
			if app := host.UIApp(); app != nil {
				out = append(out, app)
			}
		}
	}
	return out
}

func (a *App) listDevPages(want string) []map[string]any {
	pages := []map[string]any{}
	for _, site := range a.siteApps() {
		for _, r := range site.Routes() {
			page := describePage(site, r)
			if strings.Contains(strings.ToLower(fmt.Sprint(r.Path, "\n", r.Title, "\n", page["type"])), want) {
				pages = append(pages, page)
			}
		}
	}
	return pages
}

func (a *App) toolPages(_ context.Context, params map[string]any) (any, error) {
	var contains string
	if err := devstate.Arg(params, "contains", &contains); err != nil {
		return nil, err
	}
	want := strings.ToLower(contains)
	pages := []map[string]any{}
	if a.devListPagesFn != nil {
		pages = a.devListPagesFn(want)
	}
	return map[string]any{"pages": pages, "count": len(pages)}, nil
}

func describePage(site *uiapp.App, r uiapp.RouteEntry) map[string]any {
	page := map[string]any{"path": r.Path}
	put(page, "title", r.Title)
	put(page, "description", r.Description)
	put(page, "redirect_to", r.RedirectTo)
	put(page, "preload", r.Preload)
	if len(r.Layouts) > 0 {
		page["layouts"] = r.Layouts
	}
	screen, ok := site.Router.ScreenByPattern(r.Path)
	if !ok || screen.Component == nil || r.RedirectTo != "" {
		return page
	}
	if n := len(uiapp.EffectivePolicies(screen)); n > 0 {
		page["policies"] = n
	}
	page["type"] = fmt.Sprintf("%T", screen.Component)
	put(page, "source", methodSource(screen.Component, "RenderCtx", "Render"))
	return page
}

func put(m map[string]any, key, value string) {
	if value != "" {
		m[key] = value
	}
}

// methodSource is where v's first of the named methods is written, or "".
func methodSource(v any, names ...string) string {
	t := reflect.TypeOf(v)
	types := []reflect.Type{t}
	if t.Kind() == reflect.Pointer {
		// The pointer's method is generated when the source has it on the value.
		types = append(types, t.Elem())
	}
	for _, name := range names {
		for _, t := range types {
			if m, ok := lookupKnownMethod(t, name); ok {
				if _, source := funcSource(m.Func.Pointer()); source != "" {
					return source
				}
			}
		}
	}
	return ""
}

func lookupKnownMethod(t reflect.Type, name string) (reflect.Method, bool) {
	switch name {
	case "RenderCtx":
		return t.MethodByName("RenderCtx")
	case "Render":
		return t.MethodByName("Render")
	case "ServeHTTP":
		return t.MethodByName("ServeHTTP")
	default:
		return reflect.Method{}, false
	}
}

// funcSource names the function at pc and where it is written, relative to the working directory when it is under it.
func funcSource(pc uintptr) (name, source string) {
	fn := runtime.FuncForPC(pc)
	if fn == nil {
		return "", ""
	}
	file, line := fn.FileLine(pc)
	if file == "" || file == "<autogenerated>" {
		return fn.Name(), ""
	}
	if wd, err := os.Getwd(); err == nil {
		if rel, err := filepath.Rel(wd, file); err == nil && filepath.IsLocal(rel) {
			file = filepath.ToSlash(rel)
		}
	}
	return fn.Name(), fmt.Sprintf("%s:%d", file, line)
}

func handlerSource(h http.Handler) (name, source string) {
	if v := reflect.ValueOf(h); v.Kind() == reflect.Func {
		return funcSource(v.Pointer())
	}
	return fmt.Sprintf("%T", h), methodSource(h, "ServeHTTP")
}

func (a *App) toolFindRoute(ctx context.Context, params map[string]any) (any, error) {
	in, err := readDevRequestArgs(params)
	if err != nil {
		return nil, err
	}
	r, err := in.request("localhost")
	if err != nil {
		return nil, err
	}
	return a.findRoute(r.WithContext(ctx)), nil
}

// findRoute says what answers r.
func (a *App) findRoute(r *http.Request) map[string]any {
	m, ok := a.router.Match(r)
	if ok {
		out := map[string]any{"matched": "route", "method": m.Method, "pattern": m.Pattern}
		name, source := handlerSource(m.Handler)
		put(out, "handler", name)
		put(out, "source", source)
		return out
	}
	if m.Redirect != "" {
		return redirectFound(m.Redirect)
	}
	allowed := m.Allowed
	if a.devFindPageFn != nil {
		if page := a.devFindPageFn(m.Request.URL.EscapedPath()); page != nil {
			if r.Method == http.MethodGet || r.Method == http.MethodHead || page["matched"] == "redirect" && len(allowed) == 0 {
				return page
			}
			if page["matched"] == "page" {
				allowed = append([]string{http.MethodGet, http.MethodHead}, allowed...)
				slices.Sort(allowed)
				allowed = slices.Compact(allowed)
			}
		}
	}
	if len(allowed) > 0 {
		return map[string]any{"matched": "nothing", "why": "the path takes other methods", "allowed": allowed}
	}
	return map[string]any{"matched": "nothing", "why": "no route or page has this path; a static file may still answer it"}
}

func redirectFound(target string) map[string]any {
	return map[string]any{"matched": "redirect", "redirect_to": target}
}

// findPage is the page or registered redirect at escapedPath, or nil.
func (a *App) findPage(escapedPath string) map[string]any {
	path := uiapp.RoutePath(escapedPath)
	for _, site := range a.siteApps() {
		if target, ok := site.ResolveRedirect(path); ok && handler.IsSafeRelativePath(target) {
			return redirectFound(target)
		}
		screen, _, ok := site.Router.Resolve(path)
		if !ok {
			continue
		}
		i := slices.IndexFunc(site.Routes(), func(e uiapp.RouteEntry) bool { return e.Path == screen.Path })
		if i >= 0 {
			out := describePage(site, site.Routes()[i])
			out["matched"] = "page"
			return out
		}
	}
	return nil
}

func (a *App) toolEntities(_ context.Context, params map[string]any) (any, error) {
	var name string
	if err := devstate.Arg(params, "name", &name); err != nil {
		return nil, err
	}
	list, names := []map[string]any{}, []string{}
	for _, e := range a.Registry.AllSorted() {
		if name != "" && strings.EqualFold(e.GetName(), name) {
			return a.describeEntity(e), nil
		}
		names = append(names, e.GetName())
		list = append(list, a.summarizeEntity(e))
	}
	if name != "" {
		return nil, fmt.Errorf("no entity named %q; the app has: %s", name, strings.Join(names, ", "))
	}
	return map[string]any{"entities": list, "count": len(list)}, nil
}

func (a *App) summarizeEntity(e *entity.Entity) map[string]any {
	out := map[string]any{"name": e.GetName(), "table": e.GetTable(), "fields": len(e.GetFields())}
	put(out, "version", e.Version)
	put(out, "api", a.entityCrudMount(e).Path)
	var related []string
	for _, rel := range e.Config.Relations {
		related = append(related, fmt.Sprintf("%s: %v %s", rel.Name, rel.Type, rel.Entity))
	}
	if len(related) > 0 {
		out["relations"] = related
	}
	return out
}

func (a *App) describeEntity(e *entity.Entity) map[string]any {
	c := e.Config
	out := a.summarizeEntity(e)
	fields := make([]map[string]any, 0, len(e.GetFields()))
	for _, f := range e.GetFields() {
		fields = append(fields, describeField(f))
	}
	out["fields"], out["key"] = fields, e.KeyColumns()
	if len(c.Relations) > 0 {
		out["relations"] = c.Relations
	}
	if len(c.Indices) > 0 {
		out["indexes"] = c.Indices
	}
	if len(c.SearchFields) > 0 {
		out["search_fields"] = c.SearchFields
	}
	if len(c.Endpoints) > 0 {
		out["endpoints"] = c.Endpoints
	}
	if c.Scope != nil {
		out["scope"] = *c.Scope
	}
	if x := c.Exposure; x != nil {
		out["exposure"] = map[string]any{
			"crud": x.CRUD == nil || *x.CRUD, "mcp": x.MCP, "public": x.Public, "access": x.Access, "filters_reads": x.ReadScope != nil,
		}
	}
	return out
}

func describeField(f schema.Field) map[string]any {
	out := map[string]any{"name": f.Name, "type": schema.FieldTypeLabel(f.Type, false)}
	for key, on := range map[string]bool{
		"required": f.Required, "unique": f.Unique, "read_only": f.ReadOnly, "hidden": f.Hidden, "no_query": f.NoQuery,
		"many": f.Many, "generated": f.AutoGenerate != schema.AutoNone, "masked": f.Mask != nil,
	} {
		if on {
			out[key] = true
		}
	}
	put(out, "to", f.To)
	put(out, "pattern", f.Pattern)
	put(out, "sql_type", f.RawType)
	put(out, "json_key", f.WireName)
	if len(f.Values) > 0 {
		out["values"] = f.Values
	}
	if f.Min != nil {
		out["min"] = *f.Min
	}
	if f.Max != nil {
		out["max"] = *f.Max
	}
	if f.Default != nil {
		out["default"] = fmt.Sprint(f.Default)
	}
	return out
}
