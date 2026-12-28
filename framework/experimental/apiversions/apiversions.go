// Package apiversions mounts each API version as a route group at a URL
// prefix (/v1, /v2) and marks old versions deprecated.
package apiversions

import (
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/urlsafe"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/routegroup"
)

var validVersionRe = regexp.MustCompile(`^v[0-9]+(\.[0-9]+)?$`)

// VersionPrefix is a version's URL prefix, such as "v1".
type VersionPrefix string

// APIVersion represents an API version mounted at a URL prefix.
type APIVersion struct {
	prefix  string
	group   *routegroup.RouteGroup
	sunset  *time.Time
	replace *string
}

// VersionOption configures a Version.
type VersionOption func(*APIVersion)

// Version mounts a route group at "/"+prefix, with that prefix as its MCP
// namespace and OpenAPI tag. "1", "/v1" and "v1" all name v1; any other
// shape than v<major> or v<major>.<minor> panics.
func Version(appRouter *router.Router, prefix string, opts ...VersionOption) *APIVersion {
	prefix = normalizeVersion(prefix)
	group := routegroup.New(appRouter, "/"+prefix,
		routegroup.WithMCPNamespace(prefix),
		routegroup.WithOpenAPITag(prefix),
	)
	v := &APIVersion{prefix: prefix, group: group}
	for _, opt := range opts {
		opt(v)
	}
	return v
}

// WithDeprecation marks the version deprecated, with its sunset date and successor URL.
func WithDeprecation(sunsetDate time.Time, replacementURL string) VersionOption {
	return func(v *APIVersion) { v.sunset, v.replace = &sunsetDate, &replacementURL }
}

// Router returns the version's route group router.
func (v *APIVersion) Router() *router.Router { return v.group.Router() }

// Group returns the underlying route group.
func (v *APIVersion) Group() *routegroup.RouteGroup { return v.group }

// Prefix returns the version prefix (e.g. "v1").
func (v *APIVersion) Prefix() string { return v.prefix }

// FullPrefix returns the full URL path (e.g. "/v1").
func (v *APIVersion) FullPrefix() string { return "/" + v.prefix }

// IsDeprecated returns true if this version has been marked deprecated.
func (v *APIVersion) IsDeprecated() bool { return v.sunset != nil }

// Use adds middleware to the version's route group.
func (v *APIVersion) Use(mw ...router.Middleware) { v.group.Use(mw...) }

// DeprecationMiddleware returns middleware that sets Deprecation: true,
// Sunset (an HTTP-date) and a successor-version Link on every response
// from this version. An unsafe replacement URL writes no Link header.
func (v *APIVersion) DeprecationMiddleware() router.Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			rep := ""
			if v.replace != nil {
				rep = *v.replace
			}
			writeDeprecation(w, v.sunset, rep)
			next.ServeHTTP(w, r)
		})
	}
}

// DeprecationHeaders writes the headers of [APIVersion.DeprecationMiddleware]
// onto one response, for a single deprecated endpoint.
func DeprecationHeaders(w http.ResponseWriter, sunset time.Time, replacement string) {
	var sp *time.Time
	if !sunset.IsZero() {
		sp = &sunset
	}
	writeDeprecation(w, sp, replacement)
}

func writeDeprecation(w http.ResponseWriter, sunset *time.Time, replacement string) {
	w.Header().Set("Deprecation", "true")
	if sunset != nil {
		w.Header().Set("Sunset", sunset.UTC().Format(http.TimeFormat))
	}
	if replacement != "" && urlsafe.OK(replacement, urlsafe.Resource) {
		w.Header().Set("Link", "<"+replacement+">; rel=\"successor-version\"")
	}
}

func normalizeVersion(prefix string) string {
	prefix = strings.TrimPrefix(prefix, "/")
	if !strings.HasPrefix(prefix, "v") {
		prefix = "v" + prefix
	}
	if !validVersionRe.MatchString(prefix) {
		panic(fmt.Sprintf("apiversions: invalid version prefix %q (want v<major> or v<major>.<minor>)", prefix))
	}
	return prefix
}

// Projection shapes one version's fields: Include allow-lists field names
// (empty keeps all), Exclude hides names after that, Rename sets wire keys.
type Projection struct {
	Version string
	Include []string
	Exclude []string
	Rename  map[string]string
}

// ProjectionSet groups multiple projections for an entity.
type ProjectionSet struct {
	Default  *Projection
	Versions map[string]*Projection
}

// NewProjectionSet keys each projection by its Version.
func NewProjectionSet(versions ...*Projection) *ProjectionSet {
	ps := &ProjectionSet{Versions: make(map[string]*Projection, len(versions))}
	for _, p := range versions {
		ps.Versions[p.Version] = p
	}
	return ps
}

// For returns the projection for the given version, or the default.
func (ps *ProjectionSet) For(version string) *Projection {
	if ps == nil {
		return nil
	}
	if p, ok := ps.Versions[version]; ok {
		return p
	}
	return ps.Default
}

// ApplyToEntityConfig returns base with Hidden and WireName set by the version's
// projection; the columns never change, and an unknown field name panics.
func ApplyToEntityConfig(base entity.EntityConfig, ps *ProjectionSet, version string) entity.EntityConfig {
	p := ps.For(version)
	if p == nil {
		return base
	}
	declared := fieldSet(base.Fields)
	full := base.WithSystemFields().Fields
	checkProjectionNames(full, p)
	adjusted := make([]schema.Field, 0, len(full))
	for _, f := range full {
		excluded := slices.Contains(p.Exclude, f.Name)
		rename, renamed := p.Rename[f.Name]
		if !declared[f.Name] && !renamed && !excluded {
			continue
		}
		if declared[f.Name] {
			f.Hidden = f.Hidden || excluded || (len(p.Include) > 0 && !slices.Contains(p.Include, f.Name))
		} else {
			f.Hidden = f.Hidden || excluded
		}
		if renamed {
			f.WireName = rename
		}
		adjusted = append(adjusted, f)
	}
	base.Fields = adjusted
	return base
}

func fieldSet(fields []schema.Field) map[string]bool {
	set := make(map[string]bool, len(fields))
	for _, f := range fields {
		set[f.Name] = true
	}
	return set
}

func checkProjectionNames(fields []schema.Field, p *Projection) {
	declared := fieldSet(fields)
	groups := []struct {
		kind  string
		names []string
	}{
		{"Include", p.Include},
		{"Exclude", p.Exclude},
		{"Rename", slices.Sorted(maps.Keys(p.Rename))},
	}
	for _, g := range groups {
		for _, n := range g.names {
			if !declared[n] {
				panic(fmt.Sprintf("apiversions: projection %q: %s names field %q, which the entity does not declare and Define does not inject (use the field name, not its wire key)", p.Version, g.kind, n))
			}
		}
	}
}
