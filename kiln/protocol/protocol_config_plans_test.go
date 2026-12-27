package protocol_test

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/DonaldMurillo/gofastr/kiln/journal"
	"github.com/DonaldMurillo/gofastr/kiln/protocol"
	"github.com/DonaldMurillo/gofastr/kiln/world"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

func TestSetAppConfigRejectsMissingNestedConfig(t *testing.T) {
	tools := newTools(t)
	res := tools.SetAppConfig(context.Background(), protocol.SetAppConfigArgs{})
	if res.OK || res.Kind != "validation" || !strings.Contains(res.Hint, `{"config":`) {
		t.Fatalf("empty app config = %+v, want validation with wrapper hint", res)
	}
	if got := tools.Live().Session().World.App.Name; got != "" {
		t.Fatalf("invalid config mutated world name to %q", got)
	}
}

func TestSetAppConfigAcceptsCurrentShapeAndDefaultsAPI(t *testing.T) {
	tools := newTools(t)
	if res := tools.SetAppConfig(context.Background(), protocol.SetAppConfigArgs{Config: world.AppConfig{Name: "forge", Module: "example.com/forge"}}); !res.OK {
		t.Fatalf("SetAppConfig: %+v", res)
	}
	app := tools.Live().Session().World.App
	if app.Name != "forge" || app.Module != "example.com/forge" || app.APIPrefix != "api" {
		t.Fatalf("app config not preserved/defaulted: %+v", app)
	}
}

func TestLiveEditGapsAnswerValidation(t *testing.T) {
	hook := func(id, entity, when, kind string) protocol.AddHookArgs {
		return protocol.AddHookArgs{Hook: &world.Hook{ID: id, Entity: entity, When: when, Action: world.Action{Kind: kind}}}
	}
	page := func(path, actionKind string) protocol.AddPageArgs {
		tree := world.Node{Kind: "div"}
		if actionKind != "" {
			tree.Children = []world.Node{{Kind: "button", Actions: map[string]world.Action{"click": {Kind: actionKind}}}}
		}
		return protocol.AddPageArgs{Page: &world.Page{Path: path, Tree: tree}}
	}
	for _, tc := range []struct {
		name string
		call func(context.Context, *protocol.Tools) protocol.Result
		want string
	}{
		{"route lowercase method", func(ctx context.Context, tl *protocol.Tools) protocol.Result {
			return tl.AddRoute(ctx, protocol.AddRouteArgs{Route: &world.Route{Method: "get", Path: "/x"}})
		}, "method must be one of"},
		{"route relative path", func(ctx context.Context, tl *protocol.Tools) protocol.Result {
			return tl.AddRoute(ctx, protocol.AddRouteArgs{Route: &world.Route{Method: "GET", Path: "x"}})
		}, "must start with /"},
		{"route malformed pattern", func(ctx context.Context, tl *protocol.Tools) protocol.Result {
			return tl.AddRoute(ctx, protocol.AddRouteArgs{Route: &world.Route{Method: "GET", Path: "/x/{oops"}})
		}, "/x/{oops"},
		{"page brace param", func(ctx context.Context, tl *protocol.Tools) protocol.Result {
			return tl.AddPage(ctx, page("/users/{id}", ""))
		}, "/users/{id}"},
		{"hook bogus action", func(ctx context.Context, tl *protocol.Tools) protocol.Result {
			return tl.AddHook(ctx, hook("h1", "posts", "before_create", "bogus"))
		}, `"bogus" is not supported`},
		{"hook unknown when", func(ctx context.Context, tl *protocol.Tools) protocol.Result {
			return tl.AddHook(ctx, hook("h1", "posts", "whenever", "noop"))
		}, `unknown hook event "whenever"`},
		{"hook empty entity", func(ctx context.Context, tl *protocol.Tools) protocol.Result {
			return tl.AddHook(ctx, hook("h1", "", "before_create", "noop"))
		}, "missing entity"},
		{"page bogus node action", func(ctx context.Context, tl *protocol.Tools) protocol.Result {
			return tl.AddPage(ctx, page("/about", "bogus"))
		}, `"bogus" is not supported`},
		{"page relative path", func(ctx context.Context, tl *protocol.Tools) protocol.Result {
			return tl.AddPage(ctx, page("about", ""))
		}, "must start with /"},
		{"element patch bogus action", func(ctx context.Context, tl *protocol.Tools) protocol.Result {
			if res := tl.AddPage(ctx, page("/about", "")); !res.OK {
				return res
			}
			var root string
			tl.Live().ReadSession(func(s *journal.Session) { root = s.World.Pages["/about"].Tree.ID })
			return tl.UpdatePageElement(ctx, protocol.UpdatePageElementArgs{
				Path: "/about", ElementID: root,
				Patch: protocol.PageElementOp{Op: "append_child", Element: &world.Node{Kind: "button", Actions: map[string]world.Action{"click": {Kind: "bogus"}}}},
			})
		}, `"bogus" is not supported`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := tc.call(t.Context(), newTools(t))
			if res.OK || res.Kind != "validation" || !strings.Contains(res.Error, tc.want) {
				t.Errorf("got %+v, want kind validation naming %q", res, tc.want)
			}
		})
	}
}

func TestActionKindCheckedPerSurface(t *testing.T) {
	tools := newTools(t)
	if r := tools.AddHook(t.Context(), protocol.AddHookArgs{Hook: &world.Hook{ID: "h1", Entity: "posts", When: "before_create", Action: world.Action{Kind: world.ActionRespondJSON}}}); r.OK || r.Kind != "validation" {
		t.Errorf("add_hook respond_json = %+v, want validation", r)
	}
	if r := tools.AddRoute(t.Context(), protocol.AddRouteArgs{Route: &world.Route{Method: "GET", Path: "/x", Action: world.Action{Kind: world.ActionValidate}}}); r.OK || r.Kind != "validation" {
		t.Errorf("add_route validate = %+v, want validation", r)
	}
	if r := tools.AddHook(t.Context(), protocol.AddHookArgs{Hook: &world.Hook{ID: "h2", Entity: "posts", When: "before_create", Action: world.Action{Kind: world.ActionAudit}}}); !r.OK {
		t.Errorf("add_hook audit refused: %+v", r)
	}
	if r := tools.AddRoute(t.Context(), protocol.AddRouteArgs{Route: &world.Route{Method: "GET", Path: "/y", Action: world.Action{Kind: world.ActionRespondJSON}}}); !r.OK {
		t.Errorf("add_route respond_json refused: %+v", r)
	}
}

func TestAddPageMintsGeneration(t *testing.T) {
	tools := newTools(t)
	for _, path := range []string{"/a", "/b"} {
		if res := tools.AddPage(context.Background(), protocol.AddPageArgs{Page: &world.Page{Path: path, Gen: "copied", Tree: world.Node{Kind: "div"}}}); !res.OK {
			t.Fatalf("AddPage %s: %+v", path, res)
		}
	}
	var a, b string
	tools.Live().ReadSession(func(s *journal.Session) { a, b = s.World.Pages["/a"].Gen, s.World.Pages["/b"].Gen })
	if a == "" || a == "copied" || b == "copied" || a == b {
		t.Fatalf("generations = %q, %q, want two fresh distinct ones", a, b)
	}
}

func runConcurrentPatchRound(t *testing.T, tools *protocol.Tools, round, n int) {
	t.Helper()
	want := fmt.Sprintf("r%d", round)
	start := make(chan struct{})
	results := make([]protocol.Result, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			<-start
			results[i] = tools.UpdatePageElement(context.Background(), protocol.UpdatePageElementArgs{
				Path: "/race", ElementID: fmt.Sprintf("p%d", i),
				Patch: protocol.PageElementOp{Op: "set_props", SetProps: map[string]any{"text": want}},
			})
		})
	}
	close(start)
	wg.Wait()
	var got *world.Page
	tools.Live().ReadSession(func(s *journal.Session) { got = world.ClonePage(s.World.Pages["/race"]) })
	oks := 0
	for i, r := range results {
		if !r.OK {
			if r.Kind != "conflict" {
				t.Fatalf("round %d patch %d: kind %q (%s), want conflict", round, i, r.Kind, r.Error)
			}
			continue
		}
		oks++
		if txt := got.Tree.Children[i].Props["text"]; txt != want {
			t.Fatalf("round %d: patch %d OK but edit gone (text=%v)", round, i, txt)
		}
	}
	if oks == 0 {
		t.Fatalf("round %d: no patch applied", round)
	}
}

func TestConcurrentPatchesKeepEdits(t *testing.T) {
	tools := newTools(t)
	const n = 12
	kids := make([]world.Node, n)
	for i := range kids {
		kids[i] = world.Node{ID: fmt.Sprintf("p%d", i), Kind: "paragraph", Props: map[string]any{"text": "orig"}}
	}
	if res := tools.AddPage(context.Background(), protocol.AddPageArgs{Page: &world.Page{Path: "/race", Tree: world.Node{Kind: "div", Children: kids}}}); !res.OK {
		t.Fatalf("AddPage: %+v", res)
	}
	for round := range 15 {
		runConcurrentPatchRound(t, tools, round, n)
	}
}

func TestPlanApprovalIsUXNudgeNotAuth(t *testing.T) {
	tools := newTools(t)
	ctx := context.Background()
	if res := tools.AddEntity(ctx, protocol.AddEntityArgs{Entity: &world.Entity{Name: "posts", Fields: []world.Field{{Name: "title", Type: "string"}}}}); !res.OK {
		t.Fatalf("add_entity: %+v", res)
	}
	if res := tools.DeleteEntity(ctx, protocol.DeleteEntityArgs{Name: "posts"}); res.OK || res.Kind != "needs_plan" {
		t.Fatalf("delete without plan = %+v, want needs_plan", res)
	}
	if res := tools.ProposePlan(ctx, protocol.ProposePlanArgs{PlanID: "p1", Steps: []string{"drop posts"}, Targets: []journal.PlanTarget{{Op: "delete_entity", Name: "posts"}}}); !res.OK {
		t.Fatalf("propose_plan: %+v", res)
	}
	if res := tools.ApprovePlan(ctx, protocol.ApprovePlanArgs{PlanID: "p1"}); !res.OK {
		t.Fatalf("approve_plan: %+v", res)
	}
	if res := tools.DeleteEntity(ctx, protocol.DeleteEntityArgs{Name: "posts", PlanID: "p1"}); !res.OK {
		t.Fatalf("delete with plan: %+v", res)
	}
}

func TestPlansReadIsASnapshot(t *testing.T) {
	tools := newTools(t)
	ctx := context.Background()
	if res := tools.ProposePlan(ctx, protocol.ProposePlanArgs{PlanID: "p1", Steps: []string{"one"}}); !res.OK {
		t.Fatalf("propose: %+v", res)
	}
	got := tools.WorldGet(ctx, protocol.WorldGetArgs{Path: "_plans"})
	if !got.OK {
		t.Fatalf("world_get: %+v", got)
	}
	plans, ok := got.Result.(map[string]*journal.Plan)
	if !ok {
		t.Fatalf("result is %T", got.Result)
	}
	if res := tools.ApprovePlan(ctx, protocol.ApprovePlanArgs{PlanID: "p1"}); !res.OK {
		t.Fatalf("approve: %+v", res)
	}
	if res := tools.ProposePlan(ctx, protocol.ProposePlanArgs{PlanID: "p2", Steps: []string{"two"}}); !res.OK {
		t.Fatalf("propose p2: %+v", res)
	}
	if plans["p1"].Approved || plans["p2"] != nil {
		t.Fatal("subsequent plan edits leaked into previously returned _plans snapshot")
	}
}

func TestSetThemeUpdatesWorldAppTheme(t *testing.T) {
	tools := newTools(t)
	if res := tools.SetTheme(context.Background(), protocol.SetThemeArgs{Theme: map[string]string{"background": "#0F172A", "primary": "#22D3EE", "primary-fg": "#0B1220"}}); !res.OK {
		t.Fatalf("SetTheme failed: %+v", res)
	}
	app := tools.Live().Session().World.App
	if app.Theme["background"] != "#0F172A" || app.Theme["primary"] != "#22D3EE" {
		t.Errorf("theme = %v", app.Theme)
	}
	if res := tools.SetTheme(context.Background(), protocol.SetThemeArgs{Theme: nil}); !res.OK {
		t.Fatalf("clear failed: %+v", res)
	}
	if got := tools.Live().Session().World.App.Theme; len(got) != 0 {
		t.Errorf("Theme not cleared: %v", got)
	}
}

func TestUnsafeThemeValueIsAValidationError(t *testing.T) {
	if res := newTools(t).SetTheme(t.Context(), protocol.SetThemeArgs{Theme: map[string]string{"primary": "red;}"}}); res.OK || res.Kind != "validation" || !strings.Contains(res.Error, "primary") {
		t.Errorf("refusal = %+v, want kind validation naming primary", res)
	}
}

func TestOverlappingRouteIsConflict(t *testing.T) {
	tools := newTools(t)
	ctx := context.Background()
	if r := tools.AddRoute(ctx, protocol.AddRouteArgs{Route: &world.Route{Method: "GET", Path: "/x/{id}"}}); !r.OK {
		t.Fatalf("first route: %+v", r)
	}
	if r := tools.AddRoute(ctx, protocol.AddRouteArgs{Route: &world.Route{Method: "GET", Path: "/{name}/y"}}); r.OK || r.Kind != "conflict" || !strings.Contains(r.Error, "GET /x/{id}") {
		t.Fatalf("overlapping route = %+v, want conflict naming GET /x/{id}", r)
	}
	if r := tools.AddRoute(ctx, protocol.AddRouteArgs{Route: &world.Route{Method: "GET", Path: "/x/new"}}); !r.OK {
		t.Fatalf("more specific route: %+v", r)
	}
}

func TestPageOnCRUDMountIsConflict(t *testing.T) {
	tools := newTools(t)
	ctx := context.Background()
	if r := tools.AddEntity(ctx, protocol.AddEntityArgs{Entity: &world.Entity{Name: "posts", Fields: []world.Field{{Name: "title", Type: "string"}}}}); !r.OK {
		t.Fatalf("add_entity: %+v", r)
	}
	if r := tools.AddPage(ctx, protocol.AddPageArgs{Page: &world.Page{Path: "/api/posts", Tree: world.Node{Kind: "div"}}}); r.OK || r.Kind != "conflict" || !strings.Contains(r.Error, `"posts"`) {
		t.Fatalf("page on CRUD mount = %+v, want conflict naming posts", r)
	}
}

func TestEntityTableOntoPageIsConflict(t *testing.T) {
	tools := newTools(t)
	ctx := context.Background()
	fields := []world.Field{{Name: "title", Type: "string"}}
	if r := tools.AddEntity(ctx, protocol.AddEntityArgs{Entity: &world.Entity{Name: "posts", Fields: fields}}); !r.OK {
		t.Fatalf("add_entity: %+v", r)
	}
	if r := tools.AddPage(ctx, protocol.AddPageArgs{Page: &world.Page{Path: "/api/articles", Tree: world.Node{Kind: "div"}}}); !r.OK {
		t.Fatalf("add_page: %+v", r)
	}
	if r := tools.ProposePlan(ctx, protocol.ProposePlanArgs{PlanID: "p", Steps: []string{"rename"}, Targets: []journal.PlanTarget{{Op: "update_entity", Name: "posts"}}}); !r.OK {
		t.Fatalf("propose_plan: %+v", r)
	}
	if r := tools.ApprovePlan(ctx, protocol.ApprovePlanArgs{PlanID: "p"}); !r.OK {
		t.Fatalf("approve_plan: %+v", r)
	}
	if r := tools.UpdateEntity(ctx, protocol.UpdateEntityArgs{PlanID: "p", Entity: &world.Entity{Name: "posts", Table: "articles", Fields: fields}}); r.OK || r.Kind != "conflict" {
		t.Fatalf("table onto page = %+v, want conflict", r)
	}
}

func TestEntityOnPagePathIsConflict(t *testing.T) {
	tools := newTools(t)
	ctx := context.Background()
	if r := tools.AddPage(ctx, protocol.AddPageArgs{Page: &world.Page{Path: "/api/posts", Tree: world.Node{Kind: "div"}}}); !r.OK {
		t.Fatalf("add_page: %+v", r)
	}
	if r := tools.AddEntity(ctx, protocol.AddEntityArgs{Entity: &world.Entity{Name: "posts", Fields: []world.Field{{Name: "title", Type: "string"}}}}); r.OK || r.Kind != "conflict" {
		t.Fatalf("entity on page path = %+v, want conflict", r)
	}
}
