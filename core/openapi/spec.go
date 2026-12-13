package openapi

import (
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/internal/routepattern"
)

// Spec is a builder for an OpenAPI 3.1 specification.
type Spec struct {
	info       map[string]any
	servers    []map[string]any
	paths      map[string]map[string]any
	schemas    map[string]map[string]any
	tags       []map[string]any
	security   []map[string][]string
	schemes    map[string]map[string]any
	pathGroups map[string]*pathGroup

	// RequestView, when set, returns the spec the gated handlers serve to
	// one request; PublicHandler ignores it.
	RequestView func(*http.Request) *Spec
}

// NewSpec creates a new Spec with the given title and version.
func NewSpec(title, version string) *Spec {
	return &Spec{
		info: map[string]any{
			"title":   title,
			"version": version,
		},
		paths:      make(map[string]map[string]any),
		pathGroups: make(map[string]*pathGroup),
		schemas:    make(map[string]map[string]any),
		schemes:    make(map[string]map[string]any),
	}
}

// SetDescription sets info.description; an empty string removes it.
func (s *Spec) SetDescription(description string) {
	if description == "" {
		delete(s.info, "description")
		return
	}
	s.info["description"] = description
}

func (s *Spec) viewFor(r *http.Request) *Spec {
	if s.RequestView == nil {
		return s
	}
	if v := s.RequestView(r); v != nil {
		return v.withInheritedInfo(s)
	}
	return s.emptyView()
}

func (s *Spec) emptyView() *Spec {
	return &Spec{
		info:       maps.Clone(s.info),
		paths:      make(map[string]map[string]any),
		pathGroups: make(map[string]*pathGroup),
		schemas:    make(map[string]map[string]any),
		schemes:    make(map[string]map[string]any),
	}
}

func (s *Spec) withInheritedInfo(base *Spec) *Spec {
	if s == base || s.info == nil {
		return s
	}
	c := *s
	c.info = make(map[string]any, len(s.info)+len(base.info))
	for k, v := range base.info {
		c.info[k] = v
	}
	for k, v := range s.info {
		c.info[k] = v
	}
	return &c
}

// AddServer registers a server URL, dropping one that is neither relative
// nor http, https, ws or wss.
func (s *Spec) AddServer(url, description string) {
	if !isSafeServerURL(url) {
		return
	}
	entry := map[string]any{"url": url}
	if description != "" {
		entry["description"] = description
	}
	s.servers = append(s.servers, entry)
}

func isSafeServerURL(u string) bool {
	if u == "" {
		return false
	}
	if strings.HasPrefix(u, "/") || strings.HasPrefix(u, "./") || strings.HasPrefix(u, "../") {
		return true
	}
	for i := 0; i < len(u); i++ {
		c := u[i]
		if c == ':' {
			scheme := strings.ToLower(u[:i])
			switch scheme {
			case "http", "https", "ws", "wss":
				return true
			default:
				return false
			}
		}
		if c == '/' || c == '?' || c == '#' {
			return true
		}
	}
	return true
}

// AddPath registers op at method and path, writing :id and {id...} as {id}
// and declaring each path parameter op lacks. When a catch-all would repeat
// a method or create an equivalent path template, it goes in the path item's
// x-gofastr-catch-all-operations extension.
// AddPath panics on duplicate registrations.
func (s *Spec) AddPath(method, path string, op Operation) {
	template, shape, params := openAPIPath(path)
	op.Parameters = declarePathParameters(op.Parameters, params)
	catchAll := slices.ContainsFunc(params, func(p pathParameter) bool { return p.catchAll })
	s.registerPathOperation(strings.ToLower(method), template, shape, catchAll, op.ToMap())
}

const catchAllOperationsKey = "x-gofastr-catch-all-operations"

type pathGroup struct {
	primary     string
	singlePaths map[string]string
	catchAlls   map[string]catchAllOperation
}

type catchAllOperation struct {
	template string
	op       map[string]any
}

func (s *Spec) registerPathOperation(method, template, shape string, catchAll bool, op map[string]any) {
	if shape != "" {
		group := s.pathGroups[shape]
		if group == nil {
			group = &pathGroup{primary: template, singlePaths: make(map[string]string), catchAlls: make(map[string]catchAllOperation)}
			s.pathGroups[shape] = group
		}
		if catchAll {
			if _, exists := group.catchAlls[method]; exists {
				duplicateOperation(method, template)
			}
			group.catchAlls[method] = catchAllOperation{template, op}
			return
		}
		if len(group.singlePaths) == 0 {
			group.primary = template
		}
		if group.singlePaths[method] == "" {
			group.singlePaths[method] = template
		}
	}
	item := pathItem(s.paths, template)
	if _, exists := item[method]; exists {
		duplicateOperation(method, template)
	}
	item[method] = op
}

func (s *Spec) buildPaths() map[string]map[string]any {
	paths := maps.Clone(s.paths)
	for _, group := range s.pathGroups {
		for method, catchAll := range group.catchAlls {
			target := group.primary
			single := group.singlePaths[method]
			if single != "" {
				target = single
			} else if s.paths[catchAll.template] != nil {
				target = catchAll.template
			}
			item := maps.Clone(pathItem(paths, target))
			paths[target] = item
			if target == catchAll.template && single == "" {
				item[method] = catchAll.op
			} else {
				addCatchAllOperation(item, method, catchAll)
			}
		}
	}
	return paths
}

func pathItem(paths map[string]map[string]any, template string) map[string]any {
	item := paths[template]
	if item == nil {
		item = make(map[string]any)
		paths[template] = item
	}
	return item
}

func addCatchAllOperation(item map[string]any, method string, catchAll catchAllOperation) {
	fallbacks, _ := item[catchAllOperationsKey].(map[string]map[string]any)
	if fallbacks == nil {
		fallbacks = make(map[string]map[string]any)
		item[catchAllOperationsKey] = fallbacks
	}
	fallbacks[method] = map[string]any{"path": catchAll.template, "operation": catchAll.op}
}

func duplicateOperation(method, template string) {
	panic(fmt.Sprintf("openapi: AddPath: %s %s is already registered — two entities or endpoints resolve to the same operation; use distinct paths or versions",
		strings.ToUpper(method), template))
}

// AddSchema registers a reusable schema component and panics on a name
// already registered.
func (s *Spec) AddSchema(name string, schema map[string]any) {
	if _, exists := s.schemas[name]; exists {
		panic(fmt.Sprintf("openapi: AddSchema: component %q is already registered — schema component names must be unique across entities and versions", name))
	}
	s.schemas[name] = schema
}

// AddTag registers a tag once, keeping the first declaration for each name.
func (s *Spec) AddTag(name, description string) {
	for _, existing := range s.tags {
		if existing["name"] == name {
			return
		}
	}
	tag := map[string]any{"name": name}
	if description != "" {
		tag["description"] = description
	}
	s.tags = append(s.tags, tag)
}

// SetSecurityScheme registers a security scheme (e.g. bearerAuth).
func (s *Spec) SetSecurityScheme(name string, scheme map[string]any) {
	s.schemes[name] = scheme
}

// AddSecurityRequirement adds a global security requirement.
func (s *Spec) AddSecurityRequirement(name string, scopes []string) {
	s.security = append(s.security, securityRequirement(name, scopes))
}

// Build produces the full OpenAPI 3.1 specification as a map.
func (s *Spec) Build() map[string]any {
	doc := map[string]any{
		"openapi": "3.1.0",
		"info":    s.info,
	}

	if len(s.servers) > 0 {
		doc["servers"] = s.servers
	}

	doc["paths"] = s.buildPaths()

	components := map[string]any{}
	if len(s.schemas) > 0 {
		components["schemas"] = s.schemas
	}
	if len(s.schemes) > 0 {
		components["securitySchemes"] = s.schemes
	}
	if len(components) > 0 {
		doc["components"] = components
	}

	if len(s.tags) > 0 {
		doc["tags"] = s.tags
	}

	if len(s.security) > 0 {
		doc["security"] = s.security
	}

	return doc
}

type pathParameter struct {
	name     string
	catchAll bool
}

func openAPIPath(path string) (template, shape string, params []pathParameter) {
	parts := strings.Split(path, "/")
	for i, part := range parts {
		name, catchAll, ok := routepattern.Wildcard(part)
		if !ok {
			name, ok = strings.CutPrefix(part, ":")
		}
		if ok {
			parts[i] = "{" + name + "}"
			params = append(params, pathParameter{name, catchAll})
		}
	}
	template = strings.Join(parts, "/")
	if len(params) > 0 {
		for i, part := range parts {
			if name, _, ok := routepattern.Wildcard(part); ok && name != "$" {
				parts[i] = "{}"
			}
		}
		shape = strings.Join(parts, "/")
	}
	return template, shape, params
}

const catchAllDescription = "This catch-all path parameter may contain slashes."

func declarePathParameters(parameters []map[string]any, route []pathParameter) []map[string]any {
	if len(route) == 0 {
		return parameters
	}
	parameters = slices.Clone(parameters)
	existing := make(map[string]int, len(parameters))
	for i, param := range parameters {
		if name, ok := param["name"].(string); ok && param["in"] == "path" {
			existing[name] = i
		}
	}
	for _, p := range route {
		i, found := existing[p.name]
		if !found {
			i = len(parameters)
			parameters = append(parameters, map[string]any{
				"name": p.name, "in": "path", "required": true,
				"schema": map[string]any{"type": "string"},
			})
			existing[p.name] = i
		} else if p.catchAll {
			parameters[i] = maps.Clone(parameters[i])
		}
		if !p.catchAll {
			continue
		}
		desc, _ := parameters[i]["description"].(string)
		if desc != "" {
			desc += " "
		}
		parameters[i]["description"] = desc + catchAllDescription
	}
	return parameters
}
