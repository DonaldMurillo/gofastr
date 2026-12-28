package appspec

import (
	"errors"
	"fmt"

	"github.com/DonaldMurillo/gofastr/core/settings"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/crud"
)

// ValidateAppSpecEndpoints checks each endpoint's shape and its fit with the rest of the spec.
func ValidateAppSpecEndpoints(bp AppSpec) error {
	entities, mounts := map[string]framework.EntityDeclaration{}, map[string]string{}
	apiBase := bp.RouteApp().APIBase()
	for _, decl := range bp.Entities {
		entities[decl.Name] = decl
		mounts[decl.Name] = apiBase + "/" + entityTable(decl)
	}
	groups, indices, errs := collectEndpointGroups(bp.Endpoints, entities, mounts)
	for _, decl := range bp.Entities {
		if err := validateEntityEndpoints(decl, mounts[decl.Name], groups[decl.Name], indices[decl.Name]); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func collectEndpointGroups(endpoints []settings.Endpoint, entities map[string]framework.EntityDeclaration, mounts map[string]string) (map[string][]framework.Endpoint, map[string][]int, []error) {
	groups, indices := map[string][]framework.Endpoint{}, map[string][]int{}
	names, handlers := map[string]bool{}, map[string]string{}
	var errs []error
	for i, e := range endpoints {
		if err := e.Validate(); err != nil {
			errs = append(errs, fmt.Errorf("app spec: endpoints[%d]: endpoint %q: %w", i, e.Name, err))
			continue
		}
		groups[e.Entity] = append(groups[e.Entity], framework.Endpoint{Method: e.Method, Path: mounts[e.Entity] + "/" + e.Path})
		indices[e.Entity] = append(indices[e.Entity], i)
		if names[e.Name] {
			errs = append(errs, fmt.Errorf("app spec: two endpoints are named %s", e.Name))
			continue
		}
		names[e.Name] = true
		if _, ok := entities[e.Entity]; !ok {
			errs = append(errs, fmt.Errorf("app spec: endpoint %s hangs under entity %q, which the app spec does not declare", e.Name, e.Entity))
		}
		if prev, ok := handlers[e.Handler]; ok {
			errs = append(errs, fmt.Errorf("app spec: endpoints %s and %s both link %s: give each its own handler", prev, e.Name, e.Handler))
			continue
		}
		handlers[e.Handler] = e.Name
	}
	return groups, indices, errs
}

func validateEntityEndpoints(decl framework.EntityDeclaration, mount string, routes []framework.Endpoint, indices []int) error {
	if len(routes) == 0 {
		return nil
	}
	cfg, err := decl.Config()
	if err != nil {
		return nil
	}
	ownMount := mount
	if !EntityDeclarationCRUDEnabled(decl) {
		ownMount = ""
	}
	err = framework.ValidateEntityEndpointRoutes(ownMount, crud.CrudRouteOptions{NoLLMMD: false, States: cfg.States, Key: cfg.PrimaryKey}, true, routes)
	if err == nil {
		return nil
	}
	var routeErr *framework.EndpointRouteError
	if errors.As(err, &routeErr) {
		return fmt.Errorf("app spec: endpoints[%d].path: %w", indices[routeErr.Index], err)
	}
	return fmt.Errorf("app spec: entity %q endpoint routes: %w", decl.Name, err)
}
