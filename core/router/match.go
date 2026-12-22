package router

import "net/http"

type RouteMatch struct {
	RegisteredRoute
	Handler  http.Handler
	Allowed  []string
	Redirect string
	// Request is the request as the PreRoute hook left it.
	Request *http.Request
}

// Match finds the route req reaches, or else its Redirect or its Allowed methods, without serving it.
func (r *Router) Match(req *http.Request) (m RouteMatch, ok bool) {
	req, target, completed := r.beforeRouting(req)
	m.Request, m.Redirect = req, target
	if !completed || target != "" {
		return m, false
	}
	h, pattern := r.mux.Handler(req)
	if route, matched := h.(*cachedRoute); matched {
		if !r.gateAllows(req.Context(), route.gateKey) {
			return m, false
		}
		m.RegisteredRoute, m.Handler = RegisteredRoute{route.method, route.pattern}, route.raw
		return m, true
	}
	if pattern != "" && r.redirectAllowed(req, pattern) {
		w := headerOnly{}
		h.ServeHTTP(w, req)
		m.Redirect = http.Header(w).Get("Location")
		return m, false
	}
	m.Allowed = r.allowedMethods(req)
	return m, false
}

type headerOnly http.Header

func (h headerOnly) Header() http.Header         { return http.Header(h) }
func (h headerOnly) Write(p []byte) (int, error) { return len(p), nil }
func (h headerOnly) WriteHeader(int)             {}
