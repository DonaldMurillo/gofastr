package router

import (
	"context"
	"net/http"

	"github.com/DonaldMurillo/gofastr/core/textsafe"
)

// SetRegisterHook sets the tree-wide callback fired on every Handle; nil clears it.
func (r *Router) SetRegisterHook(fn func(method, pattern string)) {
	r.root.mu.Lock()
	r.root.registerHook = fn
	r.root.mu.Unlock()
}

// SetRouteGate sets the tree-wide gate for registered "METHOD /pattern" keys.
// A false result or a panic hides the route and drops its methods from Allow.
func (r *Router) SetRouteGate(fn func(pattern string) bool) {
	r.root.mu.Lock()
	r.root.routeGate = fn
	r.root.mu.Unlock()
}

// SetServeHook sets the tree-wide callback fired with each matched route's method and pattern, after the gate and before the chain.
func (r *Router) SetServeHook(fn func(method, pattern string)) {
	r.root.mu.Lock()
	r.root.serveHook = fn
	r.root.mu.Unlock()
}

func serveHookSafely(ctx context.Context, hook func(method, pattern string), method, pattern string) {
	defer textsafe.LogPanic(ctx, "router: serve hook panicked; ignored")
	hook(method, pattern)
}

func routeGateSafely(ctx context.Context, gate func(string) bool, key string) (allowed bool) {
	defer textsafe.LogPanic(ctx, "router: route gate panicked; refused")
	return gate(key)
}

func preRouteSafely(req *http.Request, hook func(*http.Request) (*http.Request, string)) (next *http.Request, target string, completed bool) {
	defer textsafe.LogPanic(req.Context(), "router: pre-route hook panicked; request failed")
	next, target = hook(req)
	return next, target, true
}

func (r *Router) beforeRouting(req *http.Request) (next *http.Request, target string, completed bool) {
	fn := r.root.preRoute.Load()
	if fn == nil {
		return req, "", true
	}
	next, target, completed = preRouteSafely(req, *fn)
	if next == nil || target != "" {
		next = req
	}
	return next, target, completed
}

// PreRoute sets the tree-wide hook that may rewrite a request before matching, or redirect it with a 308; nil removes it.
func (r *Router) PreRoute(fn func(*http.Request) (*http.Request, string)) {
	if fn == nil {
		r.root.preRoute.Store(nil)
		return
	}
	r.root.preRoute.Store(&fn)
}

func (r *Router) gateAllows(ctx context.Context, key string) bool {
	r.root.mu.RLock()
	gate := r.root.routeGate
	r.root.mu.RUnlock()
	return gate == nil || routeGateSafely(ctx, gate, key)
}

// SetRegistrationOwner captures the current owner of subsequent middleware and
// fallback registrations. An empty owner is always active. Both callbacks must
// be supplied together, or both nil to stop attributing new registrations.
func (r *Router) SetRegistrationOwner(current func() string, enabled func(string) bool) {
	if (current == nil) != (enabled == nil) {
		panic("router: registration ownership requires both callbacks")
	}
	r.root.mu.Lock()
	r.root.currentOwner, r.root.ownerEnabled = current, enabled
	r.root.mu.Unlock()
}

type registrationOwner struct {
	name    string
	enabled func(string) bool
}

func (r *Router) registrationOwner() registrationOwner {
	r.root.mu.RLock()
	current, enabled := r.root.currentOwner, r.root.ownerEnabled
	r.root.mu.RUnlock()
	if current == nil {
		return registrationOwner{}
	}
	return registrationOwner{current(), enabled}
}

func (o registrationOwner) middleware(mw Middleware) Middleware {
	if o.name == "" {
		return mw
	}
	return func(next http.Handler) http.Handler {
		return o.handler(mw(next), next)
	}
}

func (o registrationOwner) handler(active, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if !routeGateSafely(req.Context(), o.enabled, o.name) {
			next.ServeHTTP(w, req)
			return
		}
		active.ServeHTTP(w, req)
	})
}

func (r *Router) scopeMiddleware(mw []Middleware) []Middleware {
	owner := r.registrationOwner()
	out := make([]Middleware, len(mw))
	for i, m := range mw {
		out[i] = owner.middleware(m)
	}
	return out
}
