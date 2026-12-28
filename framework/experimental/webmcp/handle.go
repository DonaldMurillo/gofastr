package webmcp

import (
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/core/router"
)

// HandleOption customizes one Handle registration.
type HandleOption func(*handleConfig)

type handleConfig struct{ middleware []router.Middleware }

// WithHTTPMiddleware wraps the tool's route handler with mw, outermost first.
func WithHTTPMiddleware(mw ...router.Middleware) HandleOption {
	return func(c *handleConfig) { c.middleware = append(c.middleware, mw...) }
}

// Handle declares t as Register does and binds handler on rt at t's method
// and path. An error registers neither, except a panic from the router's
// register hook, which runs after the route is installed.
func (h *Host) Handle(rt *router.Router, t Tool, handler http.Handler, opts ...HandleOption) error {
	var cfg handleConfig
	for _, opt := range opts {
		opt(&cfg)
	}
	declared := t
	t, class, err := validateTool(t)
	if err != nil {
		h.emitRegister(declared, class)
		return err
	}
	h.mu.Lock()
	class, err = h.handleLocked(rt, t, handler, cfg.middleware)
	h.mu.Unlock()
	if err != nil {
		h.emitRegister(t, class)
	}
	return err
}

func (h *Host) handleLocked(rt *router.Router, t Tool, handler http.Handler, mw []router.Middleware) (string, error) {
	if class, err := h.admitLocked("Handle", t); err != nil {
		return class, err
	}
	pattern, _, _ := strings.Cut(t.Path, "?")
	fullPattern := rt.Prefix() + pattern
	if _, taken := routeTaken(rt, t.Method, fullPattern); taken {
		return "route_conflict", fmt.Errorf("webmcp: Handle(%q): %s %s is already registered on this router; one endpoint cannot serve two tool declarations (and the manifest must not advertise a path the router would panic on)", t.Name, t.Method, fullPattern)
	}
	final := handler
	for i := len(mw) - 1; i >= 0; i-- {
		final = mw[i](final)
	}
	if h.observer != nil {
		final = h.observeHandler(t, final)
	}
	if perr := registerRoute(rt, t.Method, pattern, final); perr != nil {
		return "route_conflict", fmt.Errorf("webmcp: Handle(%q): %s %s conflicts with a route already on this router: %v", t.Name, t.Method, fullPattern, perr)
	}
	t.Path = rt.Prefix() + t.Path
	h.names[t.Name] = true
	h.tools = append(h.tools, t)
	return "", nil
}

func routeTaken(rt *router.Router, method string, patterns ...string) (string, bool) {
	for _, route := range rt.Routes() {
		if route.Method == method && slices.Contains(patterns, route.Pattern) {
			return route.Pattern, true
		}
	}
	return "", false
}

func registerRoute(rt *router.Router, method, pattern string, h http.Handler) (err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("%v", p)
		}
	}()
	rt.Handle(method, pattern, h)
	return nil
}
