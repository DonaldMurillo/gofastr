package uihost

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/router"
	fembed "github.com/DonaldMurillo/gofastr/framework/embed"
)

type actionCallerUser struct{ id string }

type paramActionComp struct{ actionTestComp }

func (*paramActionComp) SetParams(map[string]string) {}

type explicitIDComp struct{ id string }

func (c *explicitIDComp) Render() render.HTML                      { return render.Raw("<p>explicit</p>") }
func (c *explicitIDComp) Actions()                                 { component.On("save", func(*component.ComponentContext) {}) }
func (c *explicitIDComp) ScreenTitle(context.Context) string       { return "Explicit" }
func (c *explicitIDComp) ScreenDescription(context.Context) string { return "" }
func (c *explicitIDComp) ScreenType() app.ScreenType               { return app.ScreenPage }
func (c *explicitIDComp) ComponentID() string                      { return c.id }

// undescribedIDComp declares ComponentID without ScreenDescription.
type undescribedIDComp struct{}

func (*undescribedIDComp) Render() render.HTML {
	return render.Raw(`<div data-component="screen-home"><form data-action-mount="load"></form></div>`)
}
func (*undescribedIDComp) Actions()                           { component.On("load", nil) }
func (*undescribedIDComp) ScreenTitle(context.Context) string { return "Home" }
func (*undescribedIDComp) ScreenType() app.ScreenType         { return app.ScreenPage }
func (*undescribedIDComp) ComponentID() string                { return "screen-home" }

func actionApp(name string) *app.App {
	a := app.NewApp(name)
	a.RegisterScreen(app.NewScreen("/", htmlComp("<p>home</p>")).WithTitle("Home"), nil)
	return a
}

func actionComp(html, event string, fn func(*component.ComponentContext)) *actionTestComp {
	return &actionTestComp{html: html, actions: func() { component.On(event, fn) }}
}

func compileActionPoster(t *testing.T, a *app.App) func(context.Context, string) int {
	t.Helper()
	ds := New(a)
	ds.AutoCompileActions()
	return actionPoster(t, ds)
}

// actionPoster mints a uihost session and returns a func that POSTs body to /__gofastr/action.
func actionPoster(t *testing.T, ds *UIHost) func(ctx context.Context, body string) int {
	t.Helper()
	mint := serve(ds, http.MethodPost, "/__gofastr/session")
	wantStatus(t, mint, http.StatusOK)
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
		return serveReq(ds, req).Code
	}
}

func postActionWithToken(h http.Handler, tok, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/__gofastr/action", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(&http.Cookie{Name: sessionCookieSecureName, Value: tok})
	return serveReq(h, req)
}

func outletShell(policy app.Policy) *app.Layout {
	aside := app.NewOutlet("aside", app.OutletOptions{Policy: policy})
	return app.NewLayout("shell", app.LayoutSpec{Outlets: []*app.Outlet{aside}},
		func(ctx context.Context, l *app.LayoutTree) render.HTML {
			return render.Join(l.Primary(), l.Place(aside))
		})
}

func readProdGoSources(t *testing.T) string {
	t.Helper()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		b.Write(data)
	}
	return b.String()
}

func checkVersionedActionCache(t *testing.T, version, ifNoneMatch string, wantCode int) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/__gofastr/widget/card.js"+version, nil)
	if ifNoneMatch != "" {
		req.Header.Set("If-None-Match", ifNoneMatch)
	}
	rec := httptest.NewRecorder()
	serveVersionedText(rec, req, "application/javascript", "compiled", "current", true)
	wantHeader(t, rec, "Cache-Control", "private, no-cache")
	wantStatus(t, rec, wantCode)
}

func TestActionCacheCommentsMatchPolicy(t *testing.T) {
	wantAbsent(t, readProdGoSources(t), "addressed and served immutable", "served private+immutable")
	for _, version := range []string{"", "?v=current", "?v=previous"} {
		checkVersionedActionCache(t, version, "", http.StatusOK)
		checkVersionedActionCache(t, version, `"current"`, http.StatusNotModified)
	}
}

func tryCompileActions(ds *UIHost) (panicked bool) {
	defer func() { panicked = recover() != nil }()
	ds.AutoCompileActions()
	return false
}

func TestScreenActionIDCollisionNotSilent(t *testing.T) {
	var ranA, ranB bool
	a := app.NewApp("action-collide")
	a.RegisterScreen(app.NewScreen("/admin/users", actionComp("<p>a</p>", "save", func(*component.ComponentContext) { ranA = true })).WithTitle("Users A"), nil)
	a.RegisterScreen(app.NewScreen("/admin-users", actionComp("<p>b</p>", "save", func(*component.ComponentContext) { ranB = true })).WithTitle("Users B"), nil)
	ds := New(a)

	if tryCompileActions(ds) {
		return
	}
	ds.mu.RLock()
	ids := make([]string, 0, len(ds.actionHandlers))
	for id := range ds.actionHandlers {
		ids = append(ids, id)
	}
	ds.mu.RUnlock()

	sess := ds.CreateSession()
	for _, id := range ids {
		postActionWithToken(ds, sess.Token, `{"action":"save","params":{},"componentId":"`+id+`"}`)
	}
	if !ranA || !ranB {
		t.Errorf("SECURITY: [action-id-collision] /admin/users and /admin-users both derive %q: ids=%v ranA=%v ranB=%v",
			pathToActionID("/admin/users"), ids, ranA, ranB)
	}
}

func TestExplicitIDCollisionAlsoRefused(t *testing.T) {
	a := app.NewApp("action-collide-explicit")
	a.RegisterScreen(app.NewScreen("/admin/users", actionComp("<p>a</p>", "save", func(*component.ComponentContext) {})).WithTitle("Users A"), nil)
	a.RegisterScreen(app.NewScreen("/billing", &explicitIDComp{id: pathToActionID("/admin/users")}).WithTitle("Billing"), nil)
	wantContains(t, mustPanic(t, New(a).AutoCompileActions), "/admin/users", "/billing")
}

func TestLateScreenActionsCompileAtBoot(t *testing.T) {
	ran := false
	a := actionApp("late-actions")
	ds := New(a)
	rtr := router.New()
	ds.Mount(rtr)
	a.RegisterScreen(app.NewScreen("/late", actionComp("<p>late</p>", "save", func(*component.ComponentContext) { ran = true })).WithTitle("Late"), nil)
	ds.ValidateBoot()

	w := postActionWithToken(rtr, ds.CreateSession().Token, `{"action":"save","params":{},"componentId":"late"}`)
	if !ran {
		t.Fatalf("late screen action did not run: %d %s", w.Code, w.Body.String())
	}
}

func TestLateScreenRefusalsAtBoot(t *testing.T) {
	cases := map[string]struct {
		want  string
		build func(*app.App) *UIHost
	}{
		"embed server action": {"G.serverAction", func(a *app.App) *UIHost {
			eh := newKeyedEmbedHost(t, fembed.Config{
				Surfaces: []fembed.Surface{{Name: "reports", Screen: routeOnlyEmbedScreen("/reports"), Origins: []string{embedTestOrigin}}},
			})
			ds := New(a, WithEmbed(eh))
			ds.Mount(router.New())
			a.RegisterScreen(app.NewScreen("/reports", &serverActionScreenComp{}), nil)
			return ds
		}},
		"action id collision": {"both derive server-action id", func(a *app.App) *UIHost {
			a.RegisterScreen(app.NewScreen("/admin/users", &plainActionScreenComp{}), nil)
			ds := New(a)
			ds.Mount(router.New())
			a.RegisterScreen(app.NewScreen("/admin-users", &serverActionScreenComp{}), nil)
			return ds
		}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			ds := c.build(actionApp("late-refusals"))
			wantContains(t, mustPanic(t, ds.ValidateBoot), c.want)
		})
	}
}

func TestDeclaredComponentIDNeedsNoDescription(t *testing.T) {
	a := app.NewApp("component-id")
	a.RegisterScreen(app.NewScreen("/", &undescribedIDComp{}), nil)
	wantContains(t, get(New(a), "/").Body.String(), `src="/__gofastr/widget/screen-home.js?v=`)
}

func TestServerActionRefusesFailedPage(t *testing.T) {
	ran := 0
	row := app.NewKey[string]("row")
	a := actionApp("action-failed")
	a.SetDefaultLayout(outletShell(app.PolicyFunc(func(ctx context.Context) app.Decision {
		_, _ = row.Get(ctx)
		return app.Decision{Kind: app.DecisionAllow}
	})))
	a.RegisterScreen(app.NewScreen("/gone", actionComp("<p>gone</p>", "purge", func(*component.ComponentContext) { ran++ })).WithTitle("Gone").
		Resolve(row.From(func(context.Context) (string, error) { return "", app.ErrNotFound })), nil)
	post := compileActionPoster(t, a)

	wantEqual(t, post(context.Background(), `{"action":"purge","params":{},"componentId":"gone","page":"/gone"}`), http.StatusNotFound, "named page")
	wantEqual(t, post(context.Background(), `{"action":"purge","params":{},"componentId":"gone"}`), http.StatusNotFound, "no page")
	wantEqual(t, ran, 0, "handler runs")
}

func TestServerActionRunsRegionGuards(t *testing.T) {
	ran := 0
	a := actionApp("action-guard")
	a.SetDefaultLayout(outletShell(app.PolicyFunc(func(ctx context.Context) app.Decision {
		if u, ok := handler.GetUser(ctx); ok && u != nil {
			return app.Decision{Kind: app.DecisionAllow}
		}
		return app.Decision{Kind: app.DecisionRedirect, URL: "/login"}
	})))
	a.RegisterScreen(app.NewScreen("/secret", actionComp("<p>secret</p>", "purge", func(*component.ComponentContext) { ran++ })).WithTitle("Secret"), nil)
	a.RegisterScreen(app.NewScreen("/projects/:id", &paramActionComp{*actionComp("<p>project</p>", "archive", func(*component.ComponentContext) { ran++ })}).WithTitle("Project"), nil)
	post := compileActionPoster(t, a)
	user := handler.SetUser(context.Background(), &actionCallerUser{id: "u-1"})

	for _, c := range []struct {
		ctx  context.Context
		body string
		want int
	}{
		{context.Background(), `{"action":"purge","params":{},"componentId":"secret","page":"/secret"}`, http.StatusForbidden},
		{context.Background(), `{"action":"purge","params":{},"componentId":"secret"}`, http.StatusForbidden},
		{context.Background(), `{"action":"archive","params":{},"componentId":"projects-id","page":"/projects/p1"}`, http.StatusForbidden},
		{user, `{"action":"purge","params":{},"componentId":"secret","page":"/secret"}`, http.StatusOK},
		{user, `{"action":"archive","params":{},"componentId":"projects-id","page":"/projects/p1"}`, http.StatusOK},
	} {
		wantEqual(t, post(c.ctx, c.body), c.want, c.body)
	}
	wantEqual(t, ran, 2, "signed-in handler runs")
}

func callerUserIDFromCC(cc *component.ComponentContext) (isCtx, userOK bool, userID string) {
	cctx, ok := any(cc).(context.Context)
	if !ok {
		return false, false, ""
	}
	u, found := handler.GetUser(cctx)
	if !found {
		return true, false, ""
	}
	if cu, ok := u.(*actionCallerUser); ok {
		return true, true, cu.id
	}
	return true, true, ""
}

func TestActionHandlerObservesCaller(t *testing.T) {
	var handlerRan, isCtx, userOK bool
	var eventName, targetID, userID string
	var params map[string]string
	ic := actionComp("<p>identity</p>", "mutate", func(cc *component.ComponentContext) {
		handlerRan = true
		eventName, targetID, params = cc.EventName, cc.TargetID, cc.Params
		isCtx, userOK, userID = callerUserIDFromCC(cc)
	})
	ds := New(actionApp("action-identity"))
	ds.CompileActions("test-comp", ic)

	ctx := handler.SetUser(context.Background(), &actionCallerUser{id: "user-77"})
	wantEqual(t, actionPoster(t, ds)(ctx, `{"action":"mutate","params":{"id":"42"},"componentId":"test-comp"}`), http.StatusOK, "action POST status")
	if !handlerRan {
		t.Fatal("registered action handler did not run")
	}
	if !isCtx || !userOK || userID != "user-77" {
		t.Errorf("SECURITY: [action-identity] handler cannot see caller user-77: EventName=%q TargetID=%q Params=%v isCtx=%v userOK=%v userID=%q",
			eventName, targetID, params, isCtx, userOK, userID)
	}
}

func TestServerActionRunsScreenPolicy(t *testing.T) {
	ran := 0
	signedIn := app.PolicyFunc(func(ctx context.Context) app.Decision {
		if u, ok := handler.GetUser(ctx); ok && u != nil {
			return app.Decision{Kind: app.DecisionAllow}
		}
		return app.Decision{Kind: app.DecisionBlock, Status: http.StatusForbidden}
	})
	a := actionApp("action-policy")
	a.RegisterScreen(app.NewScreen("/secret", actionComp("<p>secret</p>", "purge", func(*component.ComponentContext) { ran++ })).WithTitle("Secret").WithPolicy(signedIn), nil)
	post := compileActionPoster(t, a)
	const body = `{"action":"purge","params":{},"componentId":"secret"}`

	wantEqual(t, post(context.Background(), body), http.StatusForbidden, "anon status")
	wantEqual(t, ran, 0, "anon runs")
	wantEqual(t, post(handler.SetUser(context.Background(), &actionCallerUser{id: "u-1"}), body), http.StatusOK, "authed status")
	wantEqual(t, ran, 1, "authed runs")
}

func TestServerActionPolicySeesRouteParams(t *testing.T) {
	ran := 0
	memberOfP1 := app.PolicyFunc(func(ctx context.Context) app.Decision {
		if m, ok := app.MatchFromContext(ctx); ok && m.Param("id") == "p1" {
			return app.Decision{Kind: app.DecisionAllow}
		}
		return app.Decision{Kind: app.DecisionBlock, Status: http.StatusForbidden}
	})
	a := actionApp("action-params")
	a.RegisterScreen(app.NewScreen("/other/:id", &describedScreen{}).WithTitle("Other"), nil)
	a.RegisterScreen(app.NewScreen("/projects/:id", &paramActionComp{*actionComp("<p>project</p>", "archive", func(*component.ComponentContext) { ran++ })}).WithTitle("Project").WithPolicy(memberOfP1), nil)
	post := compileActionPoster(t, a)
	send := func(page string) int {
		return post(context.Background(), `{"action":"archive","params":{},"componentId":"projects-id","page":"`+page+`"}`)
	}

	wantEqual(t, send("/projects/p1"), http.StatusOK, "allowed page")
	wantEqual(t, ran, 1, "allowed runs")
	for _, page := range []string{"/projects/p2", "", "/other/p1", "/nowhere/p1"} {
		wantEqual(t, send(page), http.StatusForbidden, "page "+page)
	}
	wantEqual(t, ran, 1, "total runs")
}

func TestActionPageJudgedCanonical(t *testing.T) {
	for _, tc := range []struct {
		name   string
		policy func() app.Policy
	}{{"path", func() app.Policy { return publicOnly(false) }}, {"param", func() app.Policy { return publicOnly(true) }}, {"naive prefix", naivePublicOnly}} {
		t.Run(tc.name, func(t *testing.T) {
			ds, sink := wikiHostWith(t, tc.policy())
			send := wikiActionSender(t, ds, sink)
			if code, ran := send("/wiki/public/intro"); code != http.StatusOK || ran != 1 {
				t.Fatalf("control: action from allowed page = %d (ran %d), want 200, 1", code, ran)
			}
			for _, sh := range uncleanShapes {
				assertActionRefused(t, send, sh.path, sh.name)
			}
			for _, extra := range []struct{ path, shape string }{
				{`/wiki/public\..\..\secret`, "backslash dot segment"},
				{"/wiki/public/..?x=1", "dot segment before query"},
				{"/wiki/public/../secret?x=1", "dot segment with query"},
				{"/wiki/public/../secret#f", "dot segment with fragment"},
			} {
				assertActionRefused(t, send, extra.path, extra.shape)
			}
		})
	}
}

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

func assertActionRefused(t *testing.T, send func(string) (int, int), page, shape string) {
	t.Helper()
	if code, ran := send(page); code != http.StatusForbidden || ran != 1 {
		t.Errorf("SECURITY: [uihost] action with page %s (%s): status %d, ran %d; want 403 and 1", page, shape, code, ran)
	}
}

func TestServerActionRunsRequiresResolvers(t *testing.T) {
	ran := 0
	project := app.NewKey[string]("project")
	g := app.NewScreenGroup("/projects", nil)
	g.Resolve(project.From(func(ctx context.Context) (string, error) {
		if m, ok := app.MatchFromContext(ctx); ok && m.Param("id") == "p1" {
			return "p1", nil
		}
		return "", app.ErrNotFound
	}))
	g.Requires(project)
	g.Screen(app.NewScreen("/projects/:id", &paramActionComp{*actionComp("<p>project</p>", "archive", func(*component.ComponentContext) { ran++ })}).WithTitle("Project"), nil)

	a := actionApp("action-requires")
	a.Router.ScreenGroup(g)
	post := compileActionPoster(t, a)

	for _, c := range []struct {
		body string
		want int
	}{
		{`{"action":"archive","params":{},"componentId":"projects-id","page":"/projects/p1"}`, http.StatusOK},
		{`{"action":"archive","params":{},"componentId":"projects-id","page":"/projects/p2"}`, http.StatusNotFound},
		{`{"action":"archive","params":{},"componentId":"projects-id"}`, http.StatusForbidden},
		{`{"action":"archive","params":{},"componentId":"projects-id","page":"/"}`, http.StatusForbidden},
	} {
		wantEqual(t, post(context.Background(), c.body), c.want, c.body)
	}
	wantEqual(t, ran, 1, "handler runs")
}
