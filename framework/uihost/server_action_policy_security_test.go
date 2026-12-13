package uihost

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core/handler"
)

// actionPoster mints a uihost session and returns a func that POSTs body to
// /__gofastr/action with it, answering the status.
func actionPoster(t *testing.T, ds *UIHost) func(ctx context.Context, body string) int {
	t.Helper()
	mint := httptest.NewRecorder()
	ds.ServeHTTP(mint, httptest.NewRequest(http.MethodPost, "/__gofastr/session", nil))
	cookies := mint.Result().Cookies()
	if len(cookies) == 0 {
		t.Fatal("session mint set no cookie")
	}
	return func(ctx context.Context, body string) int {
		req := httptest.NewRequest(http.MethodPost, "/__gofastr/action", strings.NewReader(body)).WithContext(ctx)
		req.Header.Set("Content-Type", "application/json")
		for _, c := range cookies {
			req.AddCookie(c)
		}
		rec := httptest.NewRecorder()
		ds.ServeHTTP(rec, req)
		return rec.Code
	}
}

// A screen's Policy chain gates its page render, and the screen's server
// actions are compiled from the same component. POST /__gofastr/action
// needed only a self-minted session, so a visitor the policy blocks from
// the page could still run every action on it.
func TestServerActionRunsScreenPolicy(t *testing.T) {
	ran := 0
	comp := &actionTestComp{
		html: "<p>secret</p>",
		actions: func() {
			component.On("purge", func(*component.ComponentContext) { ran++ })
		},
	}
	signedIn := app.PolicyFunc(func(ctx context.Context) app.Decision {
		if u, ok := handler.GetUser(ctx); ok && u != nil {
			return app.Decision{Kind: app.DecisionAllow}
		}
		return app.Decision{Kind: app.DecisionBlock, Status: http.StatusForbidden}
	})

	a := app.NewApp("action-policy")
	a.RegisterScreen(app.NewScreen("/", &testHomeComp{}).WithTitle("Home"), nil)
	a.RegisterScreen(app.NewScreen("/secret", comp).WithTitle("Secret").WithPolicy(signedIn), nil)
	ds := New(a)
	ds.AutoCompileActions()
	post := actionPoster(t, ds)
	const body = `{"action":"purge","params":{},"componentId":"secret"}`

	if code := post(context.Background(), body); code != http.StatusForbidden || ran != 0 {
		t.Fatalf("anonymous action on a policy-blocked screen: status %d, handler ran %d times; want 403, 0", code, ran)
	}
	if code := post(handler.SetUser(context.Background(), &actionCallerUser{id: "u-1"}), body); code != http.StatusOK || ran != 1 {
		t.Fatalf("allowed caller: status %d, handler ran %d times; want 200, 1", code, ran)
	}
}

// paramActionComp is actionTestComp on a dynamic route.
type paramActionComp struct{ actionTestComp }

func (*paramActionComp) SetParams(map[string]string) {}

// A policy on a dynamic route reads its params. The runtime sends the page
// path with each action; the policy sees that page's params when the path
// resolves to the action's own screen, and none otherwise.
func TestServerActionPolicySeesRouteParams(t *testing.T) {
	ran := 0
	comp := &paramActionComp{actionTestComp{
		html: "<p>project</p>",
		actions: func() {
			component.On("archive", func(*component.ComponentContext) { ran++ })
		},
	}}
	memberOfP1 := app.PolicyFunc(func(ctx context.Context) app.Decision {
		if m, ok := app.MatchFromContext(ctx); ok && m.Param("id") == "p1" {
			return app.Decision{Kind: app.DecisionAllow}
		}
		return app.Decision{Kind: app.DecisionBlock, Status: http.StatusForbidden}
	})

	a := app.NewApp("action-params")
	a.RegisterScreen(app.NewScreen("/", &testHomeComp{}).WithTitle("Home"), nil)
	a.RegisterScreen(app.NewScreen("/other/:id", plainComp{}).WithTitle("Other"), nil)
	a.RegisterScreen(app.NewScreen("/projects/:id", comp).WithTitle("Project").WithPolicy(memberOfP1), nil)
	ds := New(a)
	ds.AutoCompileActions()
	post := actionPoster(t, ds)
	send := func(page string) int {
		return post(context.Background(), `{"action":"archive","params":{},"componentId":"projects-id","page":"`+page+`"}`)
	}

	if code := send("/projects/p1"); code != http.StatusOK || ran != 1 {
		t.Fatalf("action from an allowed page: status %d, ran %d; want 200, 1", code, ran)
	}
	for _, page := range []string{"/projects/p2", "", "/other/p1", "/nowhere/p1"} {
		if code := send(page); code != http.StatusForbidden {
			t.Errorf("action with page %q: status %d, want 403", page, code)
		}
	}
	if ran != 1 {
		t.Fatalf("handler ran %d times, want 1", ran)
	}
}

// The runtime names the page an action runs on in the request body, and the
// endpoint judged that spelling as written: "/wiki/public/../secret" is
// dispatched by a browser as /wiki/secret, where the page policy refuses,
// but the action judged the uncleaned spelling and a prefix policy admitted
// it. The action is judged on the canonical path.
func TestActionPageJudgedCanonical(t *testing.T) {
	for _, tc := range []struct {
		name   string
		policy func() app.Policy
	}{{"path", func() app.Policy { return publicOnly(false) }}, {"param", func() app.Policy { return publicOnly(true) }}, {"naive prefix", naivePublicOnly}} {
		t.Run(tc.name, func(t *testing.T) {
			ds, sink := wikiHostWith(t, tc.policy())
			send := wikiActionSender(t, ds, sink)
			if code, ran := send("/wiki/public/intro"); code != http.StatusOK || ran != 1 {
				t.Fatalf("control: action from an allowed page = %d (ran %d), want 200, 1", code, ran)
			}
			for _, sh := range uncleanShapes {
				assertActionRefused(t, send, sh.path, sh.name, "the action is judged on the uncleaned spelling a navigation never reaches the gate with")
			}
			// A browser reads "\" as "/" in a URL path, so this names /wiki/secret.
			assertActionRefused(t, send, `/wiki/public\..\..\secret`, "backslash dot segment", "the backslash spelling of a dot segment is judged uncleaned")
			// A query or a fragment is no part of the path a page names: the
			// action is still judged on that path.
			assertActionRefused(t, send, "/wiki/public/..?x=1", "dot segment before a query", "the page is judged on its path")
			assertActionRefused(t, send, "/wiki/public/../secret?x=1", "dot segment with a query", "the page is judged on its path")
			assertActionRefused(t, send, "/wiki/public/../secret#f", "dot segment with a fragment", "the page is judged on its path")
		})
	}
}

// wikiActionSender posts the wiki screen's read action for page and answers
// the status with the times the handler ran.
func wikiActionSender(t *testing.T, ds *UIHost, sink *routeSink) func(page string) (code, ran int) {
	t.Helper()
	post := actionPoster(t, ds)
	return func(page string) (int, int) {
		body, _ := json.Marshal(map[string]any{"action": "read", "params": map[string]string{}, "componentId": "routecanon-wiki", "page": page})
		code := post(t.Context(), string(body))
		sink.mu.Lock()
		defer sink.mu.Unlock()
		return code, sink.actions
	}
}

// assertActionRefused asserts the action for page answered 403 without
// running its handler, which the allowed-page control ran once.
func assertActionRefused(t *testing.T, send func(string) (int, int), page, shape, why string) {
	t.Helper()
	code, ran := send(page)
	if code != http.StatusForbidden || ran != 1 {
		t.Errorf("SECURITY: [uihost] action with page %s (%s): status %d, handler ran %d times; want 403 and 1 — %s", page, shape, code, ran, why)
	}
}
