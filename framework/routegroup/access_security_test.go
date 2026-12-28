package routegroup_test

import (
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"regexp"
	"slices"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/framework/routegroup"
)

// gateChain is the group middleware that runs once the gate lets a request
// through, in order.
var gateChain = []string{"access", "mw", "use"}

type gatedSurface struct {
	name, method, path string
	runs               string // the tag of what runs behind the group middleware
}

func gatedSurfaces() []gatedSurface {
	return []gatedSurface{
		{"route", http.MethodGet, "/api/x", "h"},
		{"HandleAbsolute", http.MethodGet, "/abs/y", "h-abs"},
		{"nested group", http.MethodPost, "/api/admin/z", "h-child"},
		{"not found", http.MethodGet, "/api/missing", "nf"},
		{"method not allowed", http.MethodPost, "/api/x", "mna"},
	}
}

// accessRig records the order a /api group's middleware and handlers run in.
type accessRig struct {
	order []string
}

func (a *accessRig) record(tag string) router.Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			a.order = append(a.order, tag)
			next.ServeHTTP(w, r)
		})
	}
}

func (a *accessRig) page(tag string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a.order = append(a.order, tag)
		w.WriteHeader(http.StatusNoContent)
	})
}

// gate lets a request through, or answers 403 and stops it when deny is set.
func (a *accessRig) gate(deny bool) router.Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			a.order = append(a.order, "access")
			if deny {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// newRouter returns an app router whose /api group covers every surface a
// group registers.
func (a *accessRig) newRouter(deny bool) *router.Router {
	r := router.New()
	g := routegroup.New(r, "/api", routegroup.WithAccess(a.gate(deny)), routegroup.WithMiddleware(a.record("mw")))
	g.Get("/x", a.page("h"))
	// Added after a route exists: still behind the gate.
	g.Use(a.record("use"))
	g.Router().HandleAbsolute(http.MethodGet, "/abs/y", a.page("h-abs"))
	g.Group("/admin", routegroup.WithMiddleware(a.record("child"))).Post("/z", a.page("h-child"))
	g.Router().NotFound(a.page("nf"))
	g.Router().MethodNotAllowed(a.page("mna"))
	return r
}

// serve answers one request and reports its status and the order that ran.
func (a *accessRig) serve(r *router.Router, method, path string) (int, []string) {
	a.order = nil
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(method, path, nil))
	return rec.Code, a.order
}

// WithAccess is the first middleware of every surface a group registers: a
// route, one added through Router(), a nested group's route, a middleware
// added later with Use, and the 404 and 405 the group's router answers.
func TestAccessGateCoversEveryGroupSurface(t *testing.T) {
	t.Run("allowed", gateRunsBeforeTheChain)
	t.Run("denied", gateStopsEverySurface)
}

// gateRunsBeforeTheChain: a request the gate admits then runs the group's
// middleware in registration order and the surface's own handler.
func gateRunsBeforeTheChain(t *testing.T) {
	rig := &accessRig{}
	r := rig.newRouter(false)
	for _, s := range gatedSurfaces() {
		_, order := rig.serve(r, s.method, s.path)
		if len(order) < 4 || !slices.Equal(order[:3], gateChain) || order[len(order)-1] != s.runs {
			t.Errorf("%s %s %s: ran %v; want %v first and %q last", s.name, s.method, s.path, order, gateChain, s.runs)
		}
	}
}

// gateStopsEverySurface: a request the gate refuses reaches none of the
// group's middleware and none of its handlers, whichever surface it names.
func gateStopsEverySurface(t *testing.T) {
	rig := &accessRig{}
	r := rig.newRouter(true)
	for _, s := range gatedSurfaces() {
		if code, order := rig.serve(r, s.method, s.path); code != http.StatusForbidden || !slices.Equal(order, []string{"access"}) {
			t.Errorf("denied %s %s %s: status %d, ran %v; want 403 and only the gate", s.name, s.method, s.path, code, order)
		}
	}
}

func TestDocumentedGroupMethodsExist(t *testing.T) {
	source, err := os.ReadFile("group.go")
	if err != nil {
		t.Fatal(err)
	}
	methodSet := reflect.TypeFor[*routegroup.RouteGroup]()
	for _, call := range regexp.MustCompile(`(?m)^//\s+(?:api|v1|v2|admin)\.(\w+)\(`).FindAllSubmatch(source, -1) {
		if _, ok := methodSet.MethodByName(string(call[1])); !ok {
			t.Errorf("package example calls missing RouteGroup.%s", call[1])
		}
	}
}

func TestNestedPrefixComposesEveryEnclosingGroup(t *testing.T) {
	inner := routegroup.New(router.New(), "/api").Group("/v2")
	if got := inner.Prefix(); got != "/api/v2" {
		t.Fatalf("nested Prefix() = %q, want /api/v2", got)
	}
}

// TestVerbsRegisterUnderPrefix drives every verb registrar, Use, Handle,
// Router, and the MCP namespace accessors: each registration must answer
// on the prefixed path with the group middleware applied.
func TestVerbsRegisterUnderPrefix(t *testing.T) {
	r := router.New()
	g := routegroup.New(r, "/api", routegroup.WithMCPNamespace("admin"))
	g.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			w.Header().Set("X-Group", "yes")
			next.ServeHTTP(w, req)
		})
	})
	echo := func(tag string) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(tag)) })
	}
	g.Post("/items", echo("post"))
	g.Put("/items/{id}", echo("put"))
	g.Delete("/items/{id}", echo("delete"))
	g.Patch("/items/{id}", echo("patch"))
	g.Handle(http.MethodOptions, "/items", echo("options"))
	if g.Router() == nil {
		t.Fatal("Router() returned nil")
	}
	if got := g.MCPNamespace(); got != "admin" {
		t.Fatalf("MCPNamespace = %q, want admin", got)
	}
	if got := g.MCPToolName("users", "list"); got != "admin.users.list" {
		t.Fatalf("MCPToolName = %q", got)
	}
	for _, c := range []struct{ method, path, want string }{
		{http.MethodPost, "/api/items", "post"},
		{http.MethodPut, "/api/items/1", "put"},
		{http.MethodDelete, "/api/items/1", "delete"},
		{http.MethodPatch, "/api/items/1", "patch"},
		{http.MethodOptions, "/api/items", "options"},
	} {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(c.method, c.path, nil))
		if rec.Code != http.StatusOK || rec.Body.String() != c.want {
			t.Fatalf("%s %s: code=%d body=%q, want 200 %q", c.method, c.path, rec.Code, rec.Body.String(), c.want)
		}
		if rec.Header().Get("X-Group") != "yes" {
			t.Fatalf("%s %s: group middleware did not run", c.method, c.path)
		}
	}
}
