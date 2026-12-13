package router

import (
	"net/http"
	"slices"
	"time"
)

// NoTimeout exempts a route or group from the request timeout, as zero does.
const NoTimeout time.Duration = -1

// SetTimeout sets the request-timeout budget middleware.Timeout applies to every route under r.
func (r *Router) SetTimeout(d time.Duration) {
	r.mu.Lock()
	r.timeout = &d
	r.mu.Unlock()
	r.root.timeoutOverrides.Store(true)
}

// SetRouteTimeout sets the budget for one route, keyed by its full "METHOD /pattern"; a key no route has is inert.
func (r *Router) SetRouteTimeout(method, pattern string, d time.Duration) {
	key := method + " " + r.prefix + pattern
	root := r.root
	root.mu.Lock()
	if root.routeTimeouts == nil {
		root.routeTimeouts = make(map[string]time.Duration)
	}
	root.routeTimeouts[key] = d
	root.mu.Unlock()
	root.timeoutOverrides.Store(true)
}

func (r *Router) effectiveRouteTimeout(method, pattern string) (time.Duration, bool) {
	root := r.root
	root.mu.RLock()
	d, ok := root.routeTimeouts[method+" "+pattern]
	root.mu.RUnlock()
	if ok {
		return d, true
	}
	for cur := r; cur != nil; cur = cur.parent {
		cur.mu.RLock()
		t := cur.timeout
		cur.mu.RUnlock()
		if t != nil {
			return *t, true
		}
	}
	return 0, false
}

// LongestBudget reports the longest finite request budget a route of the
// tree is enforced under, a group's own 404 and 405 handlers included, and
// whether one is exempt from the timeout, so a claim that must outlive any
// handler can be sized and checked against it.
func (r *Router) LongestBudget() (longest time.Duration, exempt bool) {
	root := r.root
	if !root.timeoutOverrides.Load() {
		return 0, false
	}
	root.mu.RLock()
	routes := slices.Clone(root.owned)
	groups := slices.Clone(root.fallbackGroups)
	root.mu.RUnlock()
	routes = append(routes, root.fallbackRoutes()...)
	for _, g := range groups {
		routes = append(routes, g.fallbackRoutes()...)
	}
	for _, rt := range routes {
		d, ok := rt.router.effectiveRouteTimeout(rt.method, rt.pattern)
		if !ok {
			continue
		}
		if d <= 0 {
			exempt = true
		} else if d > longest {
			longest = d
		}
	}
	return longest, exempt
}

// fallbackRoutes are r's own 404 and 405 handlers, served under r's budget
// as a registered route is.
func (r *Router) fallbackRoutes() []*cachedRoute {
	var out []*cachedRoute
	r.mu.RLock()
	for _, slot := range []http.Handler{r.notFound, r.methodNotAllowed} {
		if rt, ok := slot.(*cachedRoute); ok {
			out = append(out, rt)
		}
	}
	r.mu.RUnlock()
	return out
}
