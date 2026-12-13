package uihost

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core/render"
)

// A matched param carries no byte or ".." segment the HTTP router's own
// param reader truncates: core/router cuts a value at the first CR, LF, NUL
// or ".." segment, and the screen router handed SetParams the raw decoded
// segment. An escaped slash inside a param stays (screen.routing's
// escaped-slashes-survive), so the dot segment arrives slash-bearing too.

type slugComp struct {
	sink *routeSink
	id   string
}

func (c *slugComp) SetParams(m map[string]string) {
	c.id = m["slug"]
	c.sink.render(c.id)
}

func (c *slugComp) Render() render.HTML { return render.Text(c.id) }

type restComp struct {
	sink *routeSink
	rest string
}

func (c *restComp) SetParams(m map[string]string) {
	c.rest = m["rest"]
	c.sink.render(c.rest)
}

func (c *restComp) Render() render.HTML { return render.Text(c.rest) }

func routeParamHost() (*UIHost, *routeSink) {
	sink := &routeSink{}
	a := app.NewApp("routeparam")
	a.RegisterScreen(app.NewScreen("/", &testHomeComp{}).WithTitle("Home"), nil)
	a.RegisterScreen(app.NewScreen("/docs/{slug}", &slugComp{sink: sink}).WithTitle("Doc"), nil)
	a.RegisterScreen(app.NewScreen("/files/{rest...}", &restComp{sink: sink}).WithTitle("File"), nil)
	return New(a), sink
}

func TestScreenRejectsTruncatingControlsBeforeDispatch(t *testing.T) {
	ds, sink := routeParamHost()
	h := ds.RouteMatchMiddleware()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := app.MatchFromContext(r.Context()); ok {
			t.Errorf("middleware attached a match for %s", r.URL.EscapedPath())
		}
		ds.ServeHTTP(w, r)
	}))
	for _, path := range []string{"/docs/%00", "/docs/%0a", "/docs/42%00junk", "/docs/x%0Dy", "/docs/x%0d%0ay", "/files/a/b%0A"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		if has, known := ds.HasScreen(path); !known || has || ds.resolvesStaticOrScreen(req) {
			t.Errorf("host reported a screen for %s", path)
		}
		for _, nav := range []string{"", "1"} {
			req.Header.Set("X-Gofastr-Navigate", nav)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusNotFound {
				t.Errorf("GET %s (navigate %q) = %d, want 404", path, nav, rec.Code)
			}
		}
	}
	sink.mu.Lock()
	defer sink.mu.Unlock()
	if len(sink.renders) != 0 {
		t.Errorf("SetParams received %q from refused requests", sink.renders)
	}
}

func TestRouteParamsDropUnroutableBytes(t *testing.T) {
	ds, sink := routeParamHost()
	last := func() string {
		sink.mu.Lock()
		defer sink.mu.Unlock()
		if len(sink.renders) == 0 {
			return "<none>"
		}
		return sink.renders[len(sink.renders)-1]
	}
	for _, tc := range []struct{ name, url, want string }{
		{"plain", "/docs/hello", "hello"},
		{"literal escape", "/docs/x%2500y", "x%00y"},
		{"escaped slash", "/docs/x%2Fy", "x/y"},
		{"query", "/docs/hello?q=%00", "hello"},
		{"dot segment", "/files/a%2F..%2Fb", "a/"},
	} {
		rec := httptest.NewRecorder()
		ds.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, tc.url, nil))
		if rec.Code != http.StatusOK {
			t.Errorf("%s: GET %s = %d, want 200", tc.name, tc.url, rec.Code)
			continue
		}
		if got := last(); got != tc.want {
			t.Errorf("SECURITY: [uihost] GET %s: SetParams received %q, want %q — a byte or dot segment the HTTP router truncates reaches the screen raw", tc.url, got, tc.want)
		}
	}

	// The routing form every reader of a match sees.
	for _, tc := range []struct{ path, param, want string }{
		{"/docs/..", "slug", ""},
		{"/docs/..%2Fx", "slug", ""},
		{"/docs/a\x00b", "slug", "a"},
		{"/docs/x\r\ny", "slug", "x"},
	} {
		m, ok := ds.App.Router.MatchFor(tc.path)
		if !ok {
			t.Errorf("MatchFor(%q) did not resolve %s", tc.path, tc.param)
			continue
		}
		if got := m.Param(tc.param); got != tc.want {
			t.Errorf("SECURITY: [uihost] MatchFor(%q).Param(%q) = %q, want %q", tc.path, tc.param, got, tc.want)
		}
	}
}
