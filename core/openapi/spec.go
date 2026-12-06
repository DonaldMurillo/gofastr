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
	info           map[string]any
	servers        []map[string]any
	paths          map[string]map[string]any
	schemas        map[string]map[string]any
	tags           []map[string]any
	security       []map[string][]string
	schemes        map[string]map[string]any
	pathOperations map[operationShape]primaryPath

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
		paths:          make(map[string]map[string]any),
		pathOperations: make(map[operationShape]primaryPath),
		schemas:        make(map[string]map[string]any),
		schemes:        make(map[string]map[string]any),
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
	return s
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
// and declaring each path parameter op lacks. When a single-segment
// operation shares the method and template shape, the catch-all operation
// goes in the path item's x-gofastr-catch-all-operations extension.
// AddPath panics on duplicate registrations.
func (s *Spec) AddPath(method, path string, op Operation) {
	template, shape, params := openAPIPath(path)
	op.Parameters = declarePathParameters(op.Parameters, params)
	catchAll := slices.ContainsFunc(params, func(p pathParameter) bool { return p.catchAll })
	s.registerPathOperation(strings.ToLower(method), template, shape, catchAll, op.ToMap())
}

const catchAllOperationsKey = "x-gofastr-catch-all-operations"

type operationShape struct{ method, shape string }
type primaryPath struct {
	template string
	catchAll bool
}

func (s *Spec) registerPathOperation(method, template, shape string, catchAll bool, op map[string]any) {
	if shape != "" && s.placeOverlappingOperation(operationShape{method, shape}, template, catchAll, op) {
		return
	}
	item := s.pathItem(template)
	if _, exists := item[method]; exists {
		duplicateOperation(method, template)
	}
	item[method] = op
}

func (s *Spec) placeOverlappingOperation(key operationShape, template string, catchAll bool, op map[string]any) bool {
	primary, found := s.pathOperations[key]
	switch {
	case !found:
		s.pathOperations[key] = primaryPath{template, catchAll}
	case catchAll && primary.catchAll:
		duplicateOperation(key.method, template)
	case catchAll:
		s.addCatchAllOperation(primary.template, key.method, template, op)
		return true
	case primary.catchAll:
		old := s.paths[primary.template]
		greedy := old[key.method]
		delete(old, key.method)
		if len(old) == 0 {
			delete(s.paths, primary.template)
		}
		s.addCatchAllOperation(template, key.method, primary.template, greedy)
		s.pathOperations[key] = primaryPath{template, false}
	}
	return false
}

func (s *Spec) pathItem(template string) map[string]any {
	item := s.paths[template]
	if item == nil {
		item = make(map[string]any)
		s.paths[template] = item
	}
	return item
}

func (s *Spec) addCatchAllOperation(primary, method, template string, op any) {
	item := s.pathItem(primary)
	fallbacks, _ := item[catchAllOperationsKey].(map[string]map[string]any)
	if fallbacks == nil {
		fallbacks = make(map[string]map[string]any)
		item[catchAllOperationsKey] = fallbacks
	}
	if _, exists := fallbacks[method]; exists {
		duplicateOperation(method, template)
	}
	fallbacks[method] = map[string]any{"path": template, "operation": op}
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

// AddTag registers a tag with a description.
func (s *Spec) AddTag(name, description string) {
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

	doc["paths"] = s.paths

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
