package router

import "net/http"

// RouteMatch is the registered route a request reaches, or the methods its path takes when none does.
type RouteMatch struct {
	RegisteredRoute
	Handler http.Handler // as registered, without the middleware chain
	Allowed []string     // set when the path is registered only for other methods
}

// Match looks req up without serving it. ok is false when the NotFound or MethodNotAllowed handler would answer.
func (r *Router) Match(req *http.Request) (m RouteMatch, ok bool) {
	h, _ := r.mux.Handler(req)
	if route, matched := h.(*cachedRoute); matched && r.gateAllows(req.Context(), route.gateKey) {
		return RouteMatch{RegisteredRoute: RegisteredRoute{route.method, route.pattern}, Handler: route.raw}, true
	}
	return RouteMatch{Allowed: r.allowedMethods(req)}, false
}
