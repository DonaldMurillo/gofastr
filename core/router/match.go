package router

import "net/http"

type RouteMatch struct {
	RegisteredRoute
	Handler http.Handler
	Allowed []string
}

// Match finds the route req reaches without serving it; ok is false when a 404 or 405 would answer, which Allowed tells apart.
func (r *Router) Match(req *http.Request) (m RouteMatch, ok bool) {
	h, _ := r.mux.Handler(req)
	if route, matched := h.(*cachedRoute); matched && r.gateAllows(req.Context(), route.gateKey) {
		return RouteMatch{RegisteredRoute: RegisteredRoute{route.method, route.pattern}, Handler: route.raw}, true
	}
	return RouteMatch{Allowed: r.allowedMethods(req)}, false
}
