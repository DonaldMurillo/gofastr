package world

import (
	"cmp"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/core/mountpath"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/hook"
)

// ValidatePageTree rejects class, style, and on* props anywhere in n.
func ValidatePageTree(n Node) error {
	for _, key := range slices.Sorted(maps.Keys(n.Props)) {
		normalized := strings.ToLower(strings.TrimSpace(key))
		if normalized == "class" || normalized == "style" || strings.HasPrefix(normalized, "on") {
			return fmt.Errorf("node kind %q uses forbidden styling or handler prop %q", n.Kind, key)
		}
	}
	for _, child := range n.Children {
		if err := ValidatePageTree(child); err != nil {
			return err
		}
	}
	return nil
}

// CleanAPIPrefix normalizes prefix as stored by the world (without leading slash).
func CleanAPIPrefix(prefix string) string {
	return strings.TrimPrefix(mountpath.NormalizePrefix(prefix), "/")
}

// NormalizeAPIPrefix cleans c.APIPrefix and defaults it to "api" in place.
func NormalizeAPIPrefix(c *AppConfig) {
	if c == nil {
		return
	}
	c.APIPrefix = apiPrefixOrDefault(c.APIPrefix)
}

// ValidateAppConfig requires a non-empty Name and normalizes APIPrefix.
func ValidateAppConfig(c *AppConfig) error {
	if c == nil {
		return fmt.Errorf("app config: nil")
	}
	if strings.TrimSpace(c.Name) == "" {
		return fmt.Errorf("app config: name is required")
	}
	NormalizeAPIPrefix(c)
	return nil
}

// ValidateScaffold validates nav items, endpoint stubs, and named stub groups.
func ValidateScaffold(nav []NavItem, endpoints []*EndpointStub, stubGroups map[string][]NamedStub) error {
	if err := validateNav(nav, ""); err != nil {
		return err
	}
	for i, ep := range endpoints {
		if ep == nil {
			return fmt.Errorf("endpoints[%d]: null entry", i)
		}
		if strings.TrimSpace(ep.Method) == "" {
			return fmt.Errorf("endpoints[%d] (%q): method is required", i, ep.Name)
		}
		if strings.TrimSpace(ep.Path) == "" {
			return fmt.Errorf("endpoints[%d] (%q): path is required", i, ep.Name)
		}
	}
	for _, label := range slices.Sorted(maps.Keys(stubGroups)) {
		for i, s := range stubGroups[label] {
			if strings.TrimSpace(s.Name) == "" {
				return fmt.Errorf("%s[%d]: name is required", label, i)
			}
		}
	}
	return nil
}

func validateNav(items []NavItem, prefix string) error {
	for i, it := range items {
		where := fmt.Sprintf("%snav[%d]", prefix, i)
		if strings.TrimSpace(it.Label) == "" {
			return fmt.Errorf("%s: label is required", where)
		}
		if strings.TrimSpace(it.Href) == "" && len(it.Items) == 0 {
			return fmt.Errorf("%s (%q): href is required", where, it.Label)
		}
		if err := validateNav(it.Items, where+"."); err != nil {
			return err
		}
	}
	return nil
}

var routeMethods = []string{"GET", "POST", "PUT", "DELETE", "PATCH", "HEAD", "OPTIONS"}

// ValidateRoute checks that r has an uppercase HTTP method and valid rooted path.
func ValidateRoute(r *Route) error {
	if r == nil {
		return fmt.Errorf("route: nil")
	}
	if !slices.Contains(routeMethods, r.Method) {
		return fmt.Errorf("route %q %q: method must be one of %s (uppercase; net/http matches case-sensitively)",
			r.Method, r.Path, strings.Join(routeMethods, ", "))
	}
	if !strings.HasPrefix(r.Path, "/") {
		return fmt.Errorf("route %q %q: path must start with /", r.Method, r.Path)
	}
	if err := router.ValidatePattern(r.Method, r.Path); err != nil {
		detail := strings.TrimPrefix(err.Error(), fmt.Sprintf("router: invalid route %q: ", r.Method+" "+r.Path))
		return fmt.Errorf("route %q %q: %s", r.Method, r.Path, detail)
	}
	return nil
}

// OverlappingPattern returns the first existing ServeMux pattern conflicting with pattern, or "".
func OverlappingPattern(existing []string, pattern string) string {
	for _, p := range existing {
		if patternsConflict(p, pattern) {
			return p
		}
	}
	return ""
}

func patternsConflict(a, b string) (conflict bool) {
	h := func(http.ResponseWriter, *http.Request) {}
	mux := http.NewServeMux()
	method, path := "", a
	if i := strings.IndexAny(a, " \t"); i >= 0 {
		method, path = a[:i], a[i+1:]
	}
	if router.ValidatePattern(method, path) != nil {
		return false
	}
	mux.HandleFunc(a, h)
	defer func() {
		if recover() != nil {
			conflict = true
		}
	}()
	mux.HandleFunc(b, h)
	return false
}

// HookTypes maps World hook event names to framework hook types.
var HookTypes = map[string]hook.HookType{
	"before_create": hook.BeforeCreate, "after_create": hook.AfterCreate,
	"before_update": hook.BeforeUpdate, "after_update": hook.AfterUpdate,
	"before_delete": hook.BeforeDelete, "after_delete": hook.AfterDelete,
	"before_list": hook.BeforeList, "after_list": hook.AfterList,
}

// HookEvents is HookTypes' names in lifecycle order.
var HookEvents = func() []string {
	names := slices.Collect(maps.Keys(HookTypes))
	slices.SortFunc(names, func(a, b string) int { return cmp.Compare(HookTypes[a], HookTypes[b]) })
	return names
}()

// ValidateHook checks h's ID, entity, lifecycle event, and action kind.
func ValidateHook(h *Hook) error {
	if h == nil || h.ID == "" {
		return fmt.Errorf("hook: missing id")
	}
	if h.Entity == "" {
		return fmt.Errorf("hook %q: missing entity", h.ID)
	}
	if _, ok := HookTypes[h.When]; !ok {
		return fmt.Errorf("hook %q: unknown hook event %q (want one of %s)", h.ID, h.When, strings.Join(HookEvents, ", "))
	}
	if err := ValidateHookAction(h.Action); err != nil {
		return fmt.Errorf("hook %q: %w", h.ID, err)
	}
	return nil
}

// ValidatePagePath requires a static rooted path without parameters.
func ValidatePagePath(path string) error {
	if path == "" {
		return fmt.Errorf("page: missing path")
	}
	if !strings.HasPrefix(path, "/") {
		return fmt.Errorf("page %q: path must start with /", path)
	}
	if strings.ContainsAny(path, ":{}") {
		return fmt.Errorf("page %q: path parameters are not supported; use a static path", path)
	}
	return nil
}

// TableName returns the framework table name for e.
func (e *Entity) TableName() string {
	if e == nil {
		return ""
	}
	if e.Name == "" {
		return e.Table
	}
	return entity.Define(e.Name, entity.EntityConfig{Table: e.Table}).GetTable()
}

// EntityMountPath returns the CRUD mount path for e under prefix.
func EntityMountPath(prefix string, e *Entity) string {
	if e == nil {
		return ""
	}
	table := e.TableName()
	if table == "" {
		return ""
	}
	prefix = CleanAPIPrefix(prefix)
	if prefix == "" {
		return "/" + table
	}
	return "/" + prefix + "/" + table
}

// PageCollidesWithEntity returns the entity whose CRUD mount matches path, or "".
func PageCollidesWithEntity(w *World, path string) string {
	if w == nil {
		return ""
	}
	prefix := apiPrefix(w)
	for _, name := range slices.Sorted(maps.Keys(w.Entities)) {
		if EntityMountPath(prefix, w.Entities[name]) == path {
			return name
		}
	}
	return ""
}

// EntityCollidesWithPage returns the page path colliding with e's CRUD mount, or "".
func EntityCollidesWithPage(w *World, e *Entity) string {
	if w == nil || e == nil {
		return ""
	}
	mount := EntityMountPath(apiPrefix(w), e)
	if _, ok := w.Pages[mount]; ok && mount != "" {
		return mount
	}
	return ""
}

func apiPrefix(w *World) string {
	return apiPrefixOrDefault(w.App.APIPrefix)
}

func apiPrefixOrDefault(prefix string) string {
	if p := CleanAPIPrefix(prefix); p != "" {
		return p
	}
	return "api"
}
