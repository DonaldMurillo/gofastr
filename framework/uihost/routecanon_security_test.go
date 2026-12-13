package uihost

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core/render"
)

// A request-borne path reaches a gate only in the spelling every URL parser
// resolves it to. ServeMux redirects a registered route's request away from
// an unclean path, but a screen is served through the NotFound handler, which
// receives the raw spelling; there "/wiki/public/../secret" satisfies a
// prefix policy and resolves the page "/wiki/secret" refuses. The same
// canonical form judges a server action's page, which the client names in
// its body.

// routeSink records what a test screen was asked to render and to do.
type routeSink struct {
	mu      sync.Mutex
	renders []string
	actions int
}

func (s *routeSink) render(p string) {
	s.mu.Lock()
	s.renders = append(s.renders, p)
	s.mu.Unlock()
}

// wikiComp is a catch-all screen whose component resolves the page from its
// one param, the way a wiki or a file browser does.
type wikiComp struct {
	actionTestComp
	sink *routeSink
	path string
}

func (c *wikiComp) SetParams(m map[string]string) {
	c.path = m["path"]
	c.sink.render(c.path)
}

func (c *wikiComp) Render() render.HTML { return render.Raw("<p>wiki:" + c.path + "</p>") }

func (c *wikiComp) ComponentID() string { return "routecanon-wiki" }

// publicOnly admits the /wiki/public subtree, reading the page from the
// match's path or from its param.
func publicOnly(byParam bool) app.Policy {
	return app.PolicyFunc(func(ctx context.Context) app.Decision {
		m, ok := app.MatchFromContext(ctx)
		if !ok {
			return app.Decision{Kind: app.DecisionBlock, Status: http.StatusForbidden}
		}
		where := m.Path()
		if byParam {
			where = "/wiki/" + m.Param("path")
		}
		if strings.HasPrefix(where, "/wiki/public/") {
			return app.Decision{Kind: app.DecisionAllow}
		}
		return app.Decision{Kind: app.DecisionBlock, Status: http.StatusForbidden}
	})
}

// naivePublicOnly is the prefix allow-list a host is likely to write, with
// no segment boundary at its end.
func naivePublicOnly() app.Policy {
	return app.PolicyFunc(func(ctx context.Context) app.Decision {
		m, ok := app.MatchFromContext(ctx)
		if !ok || !strings.HasPrefix(m.Path(), "/wiki/public") {
			return app.Decision{Kind: app.DecisionBlock, Status: http.StatusForbidden}
		}
		return app.Decision{Kind: app.DecisionAllow}
	})
}

func wikiHostWith(t *testing.T, policy app.Policy) (*UIHost, *routeSink) {
	t.Helper()
	sink := &routeSink{}
	comp := &wikiComp{sink: sink, actionTestComp: actionTestComp{actions: func() {
		component.On("read", func(*component.ComponentContext) {
			sink.mu.Lock()
			sink.actions++
			sink.mu.Unlock()
		})
	}}}
	a := app.NewApp("routecanon")
	a.RegisterScreen(app.NewScreen("/", &testHomeComp{}).WithTitle("Home"), nil)
	a.RegisterScreen(app.NewScreen("/wiki/{path...}", comp).WithTitle("Wiki").WithPolicy(policy), nil)
	return New(a, WithPublicLLMMD()), sink
}

var uncleanShapes = []struct{ name, path string }{
	{"literal dot segment", "/wiki/public/../secret"},
	{"encoded dot segment", "/wiki/public/%2e%2e/secret"},
	{"mixed dot segment", "/wiki/public/.%2E/secret"},
	{"empty segment", "/wiki/public//../secret"},
}

// requestShapes adds the backslash spelling: a browser sends "\" as "/", so
// it reaches the wire raw only from a client that is not one.
var requestShapes = append(slices.Clone(uncleanShapes), struct{ name, path string }{
	"backslash dot segment", `/wiki/public\..\..\secret`,
})

func TestUncleanPathNeverReachesGate(t *testing.T) {
	// The prefix allow-list a host is likely to write is the weakest gate an
	// unclean spelling can satisfy.
	ds, sink := wikiHostWith(t, naivePublicOnly())
	get := func(raw string, shape func(*http.Request)) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, raw, nil)
		shape(req)
		rec := httptest.NewRecorder()
		ds.ServeHTTP(rec, req)
		return rec
	}
	if rec := get("/wiki/public/intro", func(*http.Request) {}); rec.Code != http.StatusOK {
		t.Fatalf("control: public page = %d, want 200", rec.Code)
	}
	if rec := get("/wiki/secret", func(*http.Request) {}); rec.Code != http.StatusForbidden {
		t.Fatalf("control: the gated page = %d, want 403", rec.Code)
	}

	surfaces := []struct {
		name   string
		suffix string
		shape  func(*http.Request)
	}{
		{"page", "", func(*http.Request) {}},
		{"partial", "", func(r *http.Request) { r.Header.Set("X-Gofastr-Navigate", "1") }},
		{"llm.md", "/llm.md", func(*http.Request) {}},
	}
	for _, s := range surfaces {
		for _, sh := range requestShapes {
			if rec := get(sh.path+s.suffix, s.shape); rec.Code != http.StatusNotFound {
				t.Errorf("SECURITY: [uihost] %s %s: status %d, want 404 — an unclean spelling reaches the gate under a prefix it admits", s.name, sh.path+s.suffix, rec.Code)
			}
		}
	}
	sink.mu.Lock()
	defer sink.mu.Unlock()
	if renders := strings.Join(sink.renders, ","); renders != "public/intro" {
		t.Errorf("SECURITY: [uihost] the gated screen rendered for %q, want only %q", sink.renders, "public/intro")
	}
}

// RouteMatchMiddleware judges the wire spelling, as the page handler does.
// Read through EscapedPath, a raw backslash becomes %5C and the match a
// later middleware reads is the public page the uncleaned spelling starts
// with; a browser opens "/wiki/public\..\..\secret" as /secret.
func TestRouteMatchJudgesTheWireSpelling(t *testing.T) {
	ds, _ := wikiHostWith(t, naivePublicOnly())
	seen := func(raw string) (path string, ok bool) {
		h := ds.RouteMatchMiddleware()(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			if m, matched := app.MatchFromContext(r.Context()); matched {
				path, ok = m.Path(), true
			}
		}))
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, raw, nil))
		return path, ok
	}
	if path, ok := seen("/wiki/public/intro"); !ok || path != "/wiki/public/intro" {
		t.Fatalf("control: a clean page attaches its match: %q %v", path, ok)
	}
	if path, ok := seen(`/wiki/public\..\..\secret`); ok && strings.HasPrefix(path, "/wiki/public") {
		t.Fatalf("SECURITY: [uihost] a raw backslash path attached the match %q, a public page, where a browser opens /secret", path)
	}
}
