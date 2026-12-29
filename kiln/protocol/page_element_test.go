package protocol_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/kiln/db"
	"github.com/DonaldMurillo/gofastr/kiln/effect"
	"github.com/DonaldMurillo/gofastr/kiln/internal/kilntest"
	"github.com/DonaldMurillo/gofastr/kiln/journal"
	"github.com/DonaldMurillo/gofastr/kiln/live"
	"github.com/DonaldMurillo/gofastr/kiln/protocol"
	"github.com/DonaldMurillo/gofastr/kiln/world"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

// makeDashboard adds a small page to the world and returns the live
// page so tests can read the assigned _id values without re-fetching.
func makeDashboard(t *testing.T, tools *protocol.Tools) *world.Page {
	t.Helper()
	page := &world.Page{
		Path: "/dashboard",
		Tree: world.Node{
			Kind: "div",
			Children: []world.Node{
				{Kind: "heading", Props: map[string]any{"level": 1, "text": "Dashboard"}},
				{Kind: "div", Children: []world.Node{
					{Kind: "link", Props: map[string]any{"href": "/posts", "text": "Open posts"}},
					{Kind: "link", Props: map[string]any{"href": "/users", "text": "Open users"}},
				}},
			},
		},
	}
	res := tools.AddPage(context.Background(), protocol.AddPageArgs{Page: page})
	if !res.OK {
		t.Fatalf("AddPage: %+v", res)
	}
	live := tools.Live().Session().World.Pages["/dashboard"]
	if live == nil {
		t.Fatal("dashboard not in world after AddPage")
	}
	return live
}

func TestAddPage_AssignsIDsAndVersionOne(t *testing.T) {
	tools := newTools(t)
	page := makeDashboard(t, tools)
	if page.Version != 1 {
		t.Errorf("Version = %d, want 1 on fresh add_page", page.Version)
	}
	if page.Tree.ID == "" {
		t.Error("root id missing — every node should have a stable _id after add_page")
	}
	for _, c := range page.Tree.Children {
		if c.ID == "" {
			t.Errorf("child %q has no _id", c.Kind)
		}
	}
	// Nested children too.
	for _, link := range page.Tree.Children[1].Children {
		if link.ID == "" {
			t.Errorf("nested link has no _id")
		}
	}
}

func TestAddPage_PreservesUserProvidedIDs(t *testing.T) {
	tools := newTools(t)
	page := &world.Page{
		Path: "/x",
		Tree: world.Node{
			ID:   "my-root",
			Kind: "div",
			Children: []world.Node{
				{ID: "user-link", Kind: "link", Props: map[string]any{"href": "/", "text": "home"}},
				{Kind: "paragraph"}, // unidentified, should be auto-assigned
			},
		},
	}
	if res := tools.AddPage(context.Background(), protocol.AddPageArgs{Page: page}); !res.OK {
		t.Fatalf("AddPage: %+v", res)
	}
	live := tools.Live().Session().World.Pages["/x"]
	if live.Tree.ID != "my-root" {
		t.Errorf("root id = %q, want preserved %q", live.Tree.ID, "my-root")
	}
	if live.Tree.Children[0].ID != "user-link" {
		t.Errorf("user-link id = %q, want preserved", live.Tree.Children[0].ID)
	}
	if live.Tree.Children[1].ID == "" {
		t.Error("paragraph id missing — should have been auto-assigned")
	}
}

func TestUpdatePageElement_SetProps(t *testing.T) {
	tools := newTools(t)
	page := makeDashboard(t, tools)
	link := &page.Tree.Children[1].Children[0] // first link, /posts

	res := tools.UpdatePageElement(context.Background(), protocol.UpdatePageElementArgs{
		Path:      "/dashboard",
		ElementID: link.ID,
		Patch: protocol.PageElementOp{
			Op:       "set_props",
			SetProps: map[string]any{"href": "/posts/list"},
		},
	})
	if !res.OK {
		t.Fatalf("UpdatePageElement: %+v", res)
	}

	updated := tools.Live().Session().World.Pages["/dashboard"]
	if updated.Version != 2 {
		t.Errorf("Version = %d, want 2 after one update", updated.Version)
	}
	got := updated.Tree.Children[1].Children[0].Props["href"]
	if got != "/posts/list" {
		t.Errorf("href = %v, want /posts/list", got)
	}
	// set_props is a merge, so other props should still exist.
	if updated.Tree.Children[1].Children[0].Props["text"] != "Open posts" {
		t.Errorf("text was wiped by set_props (should merge, not replace)")
	}
}

func TestUpdatePageElement_ReplaceProps(t *testing.T) {
	tools := newTools(t)
	page := makeDashboard(t, tools)
	link := &page.Tree.Children[1].Children[0]

	res := tools.UpdatePageElement(context.Background(), protocol.UpdatePageElementArgs{
		Path:      "/dashboard",
		ElementID: link.ID,
		Patch: protocol.PageElementOp{
			Op:       "replace_props",
			SetProps: map[string]any{"href": "/p"},
		},
	})
	if !res.OK {
		t.Fatalf("UpdatePageElement: %+v", res)
	}
	props := tools.Live().Session().World.Pages["/dashboard"].
		Tree.Children[1].Children[0].Props
	if props["href"] != "/p" {
		t.Errorf("href = %v, want /p", props["href"])
	}
	if _, has := props["text"]; has {
		t.Errorf("replace_props should drop keys not in set_props; text still present: %v", props)
	}
}

func TestUpdatePageElement_ReplaceSubtree_PreservesID(t *testing.T) {
	tools := newTools(t)
	page := makeDashboard(t, tools)
	originalID := page.Tree.Children[0].ID // heading

	res := tools.UpdatePageElement(context.Background(), protocol.UpdatePageElementArgs{
		Path:      "/dashboard",
		ElementID: originalID,
		Patch: protocol.PageElementOp{
			Op: "replace_subtree",
			Element: &world.Node{
				Kind:  "heading",
				Props: map[string]any{"level": 2, "text": "Welcome back"},
				Children: []world.Node{
					{Kind: "span", Props: map[string]any{"text": "(beta)"}},
				},
			},
		},
	})
	if !res.OK {
		t.Fatalf("UpdatePageElement: %+v", res)
	}
	updated := tools.Live().Session().World.Pages["/dashboard"]
	heading := updated.Tree.Children[0]
	if heading.ID != originalID {
		t.Errorf("ID changed by replace_subtree: was %q, now %q. The id should survive a content swap so cross-call references stay valid.", originalID, heading.ID)
	}
	if heading.Props["level"].(float64) != 2 && heading.Props["level"] != 2 {
		// JSON round-trip can produce float64 or int, accept either
		t.Errorf("level = %v, want 2", heading.Props["level"])
	}
	if len(heading.Children) != 1 || heading.Children[0].Kind != "span" {
		t.Errorf("subtree not replaced; children = %+v", heading.Children)
	}
	// New child should have an _id auto-assigned.
	if heading.Children[0].ID == "" {
		t.Error("inserted span has no _id — AssignNodeIDs should run after every patch")
	}
}

func TestUpdatePageElement_Remove(t *testing.T) {
	tools := newTools(t)
	page := makeDashboard(t, tools)
	usersLink := &page.Tree.Children[1].Children[1] // second link

	res := tools.UpdatePageElement(context.Background(), protocol.UpdatePageElementArgs{
		Path:      "/dashboard",
		ElementID: usersLink.ID,
		Patch:     protocol.PageElementOp{Op: "remove"},
	})
	if !res.OK {
		t.Fatalf("UpdatePageElement: %+v", res)
	}
	links := tools.Live().Session().World.Pages["/dashboard"].
		Tree.Children[1].Children
	if len(links) != 1 {
		t.Errorf("len(links) = %d, want 1 after remove", len(links))
	}
	if len(links) == 1 && links[0].Props["href"] != "/posts" {
		t.Errorf("wrong link removed; remaining = %+v", links[0])
	}
}

func TestUpdatePageElement_RemoveRoot_Rejected(t *testing.T) {
	tools := newTools(t)
	page := makeDashboard(t, tools)
	res := tools.UpdatePageElement(context.Background(), protocol.UpdatePageElementArgs{
		Path:      "/dashboard",
		ElementID: page.Tree.ID,
		Patch:     protocol.PageElementOp{Op: "remove"},
	})
	if res.OK {
		t.Fatal("removing the root should be rejected; use delete_page instead")
	}
	if res.Kind != "validation" {
		t.Errorf("kind = %q, want validation", res.Kind)
	}
}

func TestUpdatePageElement_InsertBefore(t *testing.T) {
	tools := newTools(t)
	page := makeDashboard(t, tools)
	postsLink := &page.Tree.Children[1].Children[0]

	res := tools.UpdatePageElement(context.Background(), protocol.UpdatePageElementArgs{
		Path:      "/dashboard",
		ElementID: postsLink.ID,
		Patch: protocol.PageElementOp{
			Op: "insert_before",
			Element: &world.Node{
				Kind:  "link",
				Props: map[string]any{"href": "/inbox", "text": "Inbox"},
			},
		},
	})
	if !res.OK {
		t.Fatalf("UpdatePageElement: %+v", res)
	}
	links := tools.Live().Session().World.Pages["/dashboard"].
		Tree.Children[1].Children
	if len(links) != 3 {
		t.Fatalf("len(links) = %d, want 3", len(links))
	}
	if links[0].Props["href"] != "/inbox" {
		t.Errorf("Inbox should now be first; got %+v", links)
	}
	if links[0].ID == "" {
		t.Error("inserted element has no _id")
	}
}

func TestUpdatePageElement_InsertAfter(t *testing.T) {
	tools := newTools(t)
	page := makeDashboard(t, tools)
	postsLink := &page.Tree.Children[1].Children[0]

	res := tools.UpdatePageElement(context.Background(), protocol.UpdatePageElementArgs{
		Path:      "/dashboard",
		ElementID: postsLink.ID,
		Patch: protocol.PageElementOp{
			Op: "insert_after",
			Element: &world.Node{
				Kind:  "link",
				Props: map[string]any{"href": "/tags", "text": "Tags"},
			},
		},
	})
	if !res.OK {
		t.Fatalf("UpdatePageElement: %+v", res)
	}
	links := tools.Live().Session().World.Pages["/dashboard"].
		Tree.Children[1].Children
	if len(links) != 3 {
		t.Fatalf("len(links) = %d, want 3", len(links))
	}
	if links[1].Props["href"] != "/tags" {
		t.Errorf("Tags should be second; got %+v", links)
	}
}

func TestUpdatePageElement_AppendChild(t *testing.T) {
	tools := newTools(t)
	page := makeDashboard(t, tools)
	res := tools.UpdatePageElement(context.Background(), protocol.UpdatePageElementArgs{
		Path:      "/dashboard",
		ElementID: page.Tree.ID, // append to root
		Patch: protocol.PageElementOp{
			Op:      "append_child",
			Element: &world.Node{Kind: "footer", Props: map[string]any{"text": "© 2026"}},
		},
	})
	if !res.OK {
		t.Fatalf("UpdatePageElement: %+v", res)
	}
	root := tools.Live().Session().World.Pages["/dashboard"].Tree
	if len(root.Children) != 3 {
		t.Errorf("len(root.children) = %d, want 3 after append", len(root.Children))
	}
	if root.Children[2].Kind != "footer" {
		t.Errorf("footer should be last child; got %+v", root.Children[2])
	}
}

func TestUpdatePageElement_IfMatch_Mismatch(t *testing.T) {
	tools := newTools(t)
	page := makeDashboard(t, tools)
	link := &page.Tree.Children[1].Children[0]

	stale := 7 // Page is at version 1
	res := tools.UpdatePageElement(context.Background(), protocol.UpdatePageElementArgs{
		Path:      "/dashboard",
		ElementID: link.ID,
		IfMatch:   &stale,
		Patch: protocol.PageElementOp{
			Op:       "set_props",
			SetProps: map[string]any{"href": "/x"},
		},
	})
	if res.OK {
		t.Fatal("expected conflict on stale if_match")
	}
	if res.Kind != "conflict" {
		t.Errorf("kind = %q, want conflict", res.Kind)
	}
	// World must not have been mutated.
	current := tools.Live().Session().World.Pages["/dashboard"]
	if current.Version != 1 {
		t.Errorf("Version = %d, want 1 (mutation should have been rejected)", current.Version)
	}
	if current.Tree.Children[1].Children[0].Props["href"] != "/posts" {
		t.Error("href was mutated despite if_match rejection")
	}
}

func TestUpdatePageElement_IfMatch_Match(t *testing.T) {
	tools := newTools(t)
	page := makeDashboard(t, tools)
	link := &page.Tree.Children[1].Children[0]

	v := 1
	res := tools.UpdatePageElement(context.Background(), protocol.UpdatePageElementArgs{
		Path:      "/dashboard",
		ElementID: link.ID,
		IfMatch:   &v,
		Patch: protocol.PageElementOp{
			Op:       "set_props",
			SetProps: map[string]any{"href": "/posts/list"},
		},
	})
	if !res.OK {
		t.Fatalf("expected OK with matching if_match, got %+v", res)
	}
}

func TestUpdatePageElement_UnknownPage(t *testing.T) {
	tools := newTools(t)
	res := tools.UpdatePageElement(context.Background(), protocol.UpdatePageElementArgs{
		Path:      "/nope",
		ElementID: "el_x",
		Patch:     protocol.PageElementOp{Op: "set_props", SetProps: map[string]any{"x": 1}},
	})
	if res.OK || res.Kind != "not_found" {
		t.Errorf("res = %+v, want not_found", res)
	}
}

func TestUpdatePageElement_UnknownElement(t *testing.T) {
	tools := newTools(t)
	makeDashboard(t, tools)
	res := tools.UpdatePageElement(context.Background(), protocol.UpdatePageElementArgs{
		Path:      "/dashboard",
		ElementID: "el_does_not_exist",
		Patch:     protocol.PageElementOp{Op: "set_props", SetProps: map[string]any{"x": 1}},
	})
	if res.OK || res.Kind != "not_found" {
		t.Errorf("res = %+v, want not_found", res)
	}
}

// Pin that update_page_element is wired into the agent dispatcher
// (kiln/agent/loop.go) and the descriptor table. Without these, a
// new tool method on Tools is silently invisible to MCP/ACP/the panel.
func TestUpdatePageElement_DescriptorRegistered(t *testing.T) {
	tools := newTools(t)
	if _, ok := tools.Describe("update_page_element"); !ok {
		t.Error("update_page_element missing from descriptor table — MCP and the panel won't see it")
	}
	d, _ := tools.Describe("update_page_element")
	if d.Destructive {
		t.Error("update_page_element marked Destructive — page edits don't lose persisted data and shouldn't trigger the plan flow")
	}
}

// Every place that says where element ids are read names world_get, and
// the path it names answers them. They used to name an address that
// answers the HTML page.
func TestElementIDsAreReadWhereTheToolsSay(t *testing.T) {
	tools := newTools(t)
	want := makeDashboard(t, tools).Tree.ID
	missing := tools.UpdatePageElement(t.Context(), protocol.UpdatePageElementArgs{Path: "/dashboard"})
	unknown := tools.UpdatePageElement(t.Context(), protocol.UpdatePageElementArgs{
		Path: "/dashboard", ElementID: "nope", Patch: protocol.PageElementOp{Op: "remove"},
	})
	d, _ := tools.Describe("update_page_element")
	idText := d.Schema["properties"].(map[string]any)["element_id"].(map[string]any)["description"].(string)
	for where, text := range map[string]string{
		"missing element_id": missing.Error, "unknown element": unknown.Hint,
		"tool description": d.Description, "element_id description": idText,
	} {
		if !strings.Contains(text, "world_get") || !strings.Contains(text, "pages.") || strings.Contains(text, "/kiln/world") {
			t.Errorf("%s names no read that answers the ids: %q", where, text)
		}
	}
	res := tools.WorldGet(t.Context(), protocol.WorldGetArgs{Path: "pages./dashboard"})
	if page, ok := res.Result.(*world.Page); !ok || page.Tree.ID != want || !strings.Contains(unknown.Hint, "pages./dashboard") {
		t.Errorf("world_get pages./dashboard = %+v, want the page with root id %s", res, want)
	}
}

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

func TestLowContrastThemeIsAValidationError(t *testing.T) {
	tools := newTools(t)
	kept := map[string]string{"primary": "#22D3EE", "primary-fg": "#0B1220"}
	if res := tools.SetTheme(t.Context(), protocol.SetThemeArgs{Theme: kept}); !res.OK {
		t.Fatalf("first theme: %+v", res)
	}
	clash := map[string]string{"primary": "#ab00cd", "primary-fg": "#ab01cd"}
	light := tools.Live().Session().World.App
	light.Name, light.Theme = "kiln-proto", clash
	dark := light
	dark.Theme, dark.ThemeDark = kept, clash
	for name, res := range map[string]protocol.Result{
		"set_theme":                 tools.SetTheme(t.Context(), protocol.SetThemeArgs{Theme: clash}),
		"set_app_config theme":      tools.SetAppConfig(t.Context(), protocol.SetAppConfigArgs{Config: light}),
		"set_app_config theme_dark": tools.SetAppConfig(t.Context(), protocol.SetAppConfigArgs{Config: dark}),
	} {
		if res.OK || res.Kind != "validation" || !strings.Contains(res.Error, "contrast is 1.00:1") ||
			!strings.Contains(res.Error, "primary-fg") || res.Hint == "" {
			t.Errorf("%s = %+v, want kind validation naming the primary-fg contrast, with a hint", name, res)
		}
	}
	if got := tools.Live().Session().World.App.Theme; !maps.Equal(got, kept) {
		t.Errorf("refused theme changed the world: %v, want %v", got, kept)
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

func callRecovered(fn func() protocol.Result) (res protocol.Result, panicked any) {
	defer func() { panicked = recover() }()
	return fn(), nil
}

func addRouteRecovered(t *testing.T, tools *protocol.Tools, method, path string) (protocol.Result, any) {
	t.Helper()
	return callRecovered(func() protocol.Result {
		return tools.AddRoute(context.Background(), protocol.AddRouteArgs{Route: &world.Route{Method: method, Path: path}})
	})
}

func addEntityRecovered(t *testing.T, tools *protocol.Tools, ent *world.Entity) (protocol.Result, any) {
	t.Helper()
	return callRecovered(func() protocol.Result {
		return tools.AddEntity(context.Background(), protocol.AddEntityArgs{Entity: ent})
	})
}

func addPageRecovered(t *testing.T, tools *protocol.Tools, path string) (protocol.Result, any) {
	t.Helper()
	return callRecovered(func() protocol.Result {
		return tools.AddPage(context.Background(), protocol.AddPageArgs{Page: &world.Page{Path: path, Tree: world.Node{Kind: "div"}}})
	})
}

func simpleEntity(name string) *world.Entity {
	return &world.Entity{Name: name, Fields: []world.Field{{Name: "title", Type: "string"}}}
}

func checkMuxPoisonRoute(t *testing.T, method, path string, needsEntity bool) {
	t.Helper()
	tools := newTools(t)
	if needsEntity {
		if er, p := addEntityRecovered(t, tools, simpleEntity("posts")); p != nil || !er.OK {
			t.Fatalf("baseline AddEntity: panicked=%v res=%+v", p, er)
		}
	}
	res, panicked := addRouteRecovered(t, tools, method, path)
	if panicked != nil || res.OK || len(tools.Live().Session().World.Routes) != 0 {
		t.Errorf("SECURITY: add_route(%s %s) panicked=%v ok=%v routes=%d", method, path, panicked, res.OK, len(tools.Live().Session().World.Routes))
	}
	if follow, fp := addEntityRecovered(t, tools, simpleEntity("comments")); fp != nil || !follow.OK {
		t.Errorf("SECURITY: world wedged after rejected add_route: panicked=%v res=%+v", fp, follow)
	}
}

func TestAddRouteRejectsMuxPoisonPatterns(t *testing.T) {
	for _, tc := range []struct {
		name, method, path string
		needsEntity        bool
	}{
		{"lowercase method", "get", "/lower", false},
		{"path without leading slash", "GET", "posts", false},
		{"malformed wildcard", "GET", "/x/{oops", false},
		{"conflicts with kiln openapi registration", "GET", "/openapi.json", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkMuxPoisonRoute(t, tc.method, tc.path, tc.needsEntity)
		})
	}
}

func TestAddPageRejectsScreenPoisonPaths(t *testing.T) {
	for _, tc := range []struct{ name, path string }{
		{"dynamic path without SetParams", "/users/{id}"},
		{"catch-all not final", "/docs/{path...}/edit"},
		{"unknown constraint", "/x/{v:string}"},
		{"malformed catch-all constraint", "/x/{p...:int}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tools := newTools(t)
			res, panicked := addPageRecovered(t, tools, tc.path)
			_, stuck := tools.Live().Session().World.Pages[tc.path]
			if panicked != nil || res.OK || stuck {
				t.Errorf("SECURITY: add_page(%s) panicked=%v ok=%v stuck=%v", tc.path, panicked, res.OK, stuck)
			}
			if follow, fp := addEntityRecovered(t, tools, simpleEntity("comments")); fp != nil || !follow.OK {
				t.Errorf("SECURITY: world wedged after rejected add_page: panicked=%v res=%+v", fp, follow)
			}
		})
	}
}

func TestAddPageRejectsEntityMountCollisions(t *testing.T) {
	for _, tc := range []struct {
		name     string
		entity   *world.Entity
		pagePath string
	}{
		{"default table under api prefix", simpleEntity("posts"), "/api/posts"},
		{"table override", &world.Entity{Name: "stuff", Table: "clashes", Fields: []world.Field{{Name: "title", Type: "string"}}}, "/api/clashes"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tools := newTools(t)
			if base, p := addEntityRecovered(t, tools, tc.entity); p != nil || !base.OK {
				t.Fatalf("baseline AddEntity: panicked=%v res=%+v", p, base)
			}
			res, panicked := addPageRecovered(t, tools, tc.pagePath)
			_, stuck := tools.Live().Session().World.Pages[tc.pagePath]
			if panicked != nil || res.OK || stuck {
				t.Errorf("SECURITY: add_page(%s) collided with %q: panicked=%v ok=%v stuck=%v", tc.pagePath, tc.entity.Name, panicked, res.OK, stuck)
			}
			if follow, fp := addPageRecovered(t, tools, "/later"); fp != nil || !follow.OK {
				t.Errorf("SECURITY: world wedged after rejected collision: panicked=%v res=%+v", fp, follow)
			}
		})
	}
}

func TestWorldGetSelectorsFailClosed(t *testing.T) {
	tools := newTools(t)
	if res, p := addEntityRecovered(t, tools, simpleEntity("posts")); p != nil || !res.OK {
		t.Fatalf("baseline AddEntity: panicked=%v res=%+v", p, res)
	}
	for _, path := range []string{"entities.nonexistent", "entities.", "pages./../etc", "entities.posts.title", "./entities.posts", "_world", "world", "_plans.extra", "*"} {
		res, panicked := callRecovered(func() protocol.Result {
			return tools.WorldGet(context.Background(), protocol.WorldGetArgs{Path: path})
		})
		if panicked != nil || res.OK {
			t.Errorf("SECURITY: world_get(%q) panicked=%v ok=%v", path, panicked, res.OK)
		}
	}
	for _, okPath := range []string{"entities.posts", ""} {
		if res := tools.WorldGet(context.Background(), protocol.WorldGetArgs{Path: okPath}); !res.OK {
			t.Errorf("world_get(%q) failed: %+v", okPath, res)
		}
	}
}

func TestKilnToolsConcurrentUse(t *testing.T) {
	tools := newTools(t)
	ctx := context.Background()
	const n = 300
	var wg sync.WaitGroup
	var addErrs, getErrs int
	var mu sync.Mutex
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := range n {
			if res := tools.AddPage(ctx, protocol.AddPageArgs{Page: &world.Page{Path: fmt.Sprintf("/p%d", i), Tree: world.Node{Kind: "div"}}}); !res.OK {
				mu.Lock()
				addErrs++
				mu.Unlock()
			}
		}
	}()
	go func() {
		defer wg.Done()
		for i := range n {
			if res := tools.WorldGet(ctx, protocol.WorldGetArgs{Path: fmt.Sprintf("pages./p%d", i%50)}); !res.OK && res.Kind != "not_found" {
				mu.Lock()
				getErrs++
				mu.Unlock()
			}
		}
	}()
	wg.Wait()
	if addErrs > 0 || getErrs > 0 {
		t.Fatalf("concurrent errors: add=%d get=%d", addErrs, getErrs)
	}
}

type gatedJournal struct {
	journal.Journal
	mu        sync.Mutex
	held      bool
	entered   chan struct{}
	release   chan struct{}
	truncDone chan struct{}
}

func newGatedJournal(inner journal.Journal) *gatedJournal {
	return &gatedJournal{Journal: inner, entered: make(chan struct{}), release: make(chan struct{}), truncDone: make(chan struct{}, 1)}
}

func (g *gatedJournal) hold() { g.mu.Lock(); g.held = true; g.mu.Unlock() }

func (g *gatedJournal) Append(e journal.Entry) (int, error) {
	g.mu.Lock()
	held := g.held
	g.mu.Unlock()
	if held {
		g.entered <- struct{}{}
		<-g.release
	}
	return g.Journal.Append(e)
}

func (g *gatedJournal) TruncateAfter(n int) error {
	err := g.Journal.TruncateAfter(n)
	select {
	case g.truncDone <- struct{}{}:
	default:
	}
	return err
}

func waitRecv(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(10 * time.Second):
		t.Fatalf("setup broken: %s never fired", what)
	}
}

func runSerializedGatedOp(t *testing.T, dbName string, seeds []string, opName string, op func(*protocol.Tools, context.Context) protocol.Result) (*protocol.Tools, *gatedJournal, bool) {
	t.Helper()
	d, cleanup, err := db.EphemeralSQLite(dbName)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	gated := newGatedJournal(journal.NewMemory())
	l, err := live.New(gated, func() *framework.App { return framework.NewApp(framework.WithDB(d)) })
	if err != nil {
		t.Fatal(err)
	}
	tools := protocol.New(l)
	ctx := context.Background()
	for _, name := range seeds {
		if res := tools.AddEntity(ctx, protocol.AddEntityArgs{Entity: simpleEntity(name)}); !res.OK {
			t.Fatalf("seed add_entity %s: %+v", name, res)
		}
	}
	gated.hold()
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		if res := tools.AddEntity(ctx, protocol.AddEntityArgs{Entity: simpleEntity("racer")}); !res.OK {
			t.Errorf("racer add_entity: %+v", res)
		}
	}()
	waitRecv(t, gated.entered, "racer Append")
	opDone := make(chan struct{})
	go func() {
		defer wg.Done()
		defer close(opDone)
		if res := op(tools, ctx); !res.OK {
			t.Errorf("%s: %+v", opName, res)
		}
	}()
	select {
	case <-opDone:
		t.Errorf("SECURITY: [kiln-undo-reset-outside-funnel] %s returned while Apply was parked under Live mutex", opName)
		close(gated.release)
		wg.Wait()
		return tools, gated, false
	case <-time.After(300 * time.Millisecond):
	}
	close(gated.release)
	wg.Wait()
	waitRecv(t, opDone, opName+" completion")
	return tools, gated, true
}

func TestResetSessionSerializesApply(t *testing.T) {
	tools, gated, ok := runSerializedGatedOp(t, "kiln-reset-serial", []string{"posts"}, "ResetSession", func(tl *protocol.Tools, ctx context.Context) protocol.Result {
		return tl.ResetSession(ctx, protocol.ResetSessionArgs{})
	})
	if !ok {
		return
	}
	if n, err := gated.Len(); err != nil || n != 0 {
		t.Errorf("SECURITY: ResetSession left %d entries (err=%v)", n, err)
	}
	var racerSurvived bool
	tools.Live().ReadSession(func(sess *journal.Session) { _, racerSurvived = sess.World.Entities["racer"] })
	if racerSurvived {
		t.Error("SECURITY: racer survived reset_session")
	}
}

func TestUndoSerializesApply(t *testing.T) {
	tools, gated, ok := runSerializedGatedOp(t, "kiln-undo-serial", []string{"alpha", "beta"}, "Undo", func(tl *protocol.Tools, ctx context.Context) protocol.Result {
		return tl.Undo(ctx, protocol.UndoArgs{})
	})
	if !ok {
		return
	}
	entries, err := gated.Read()
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Kind != journal.KindWorldEdit || e.Op != journal.OpAddEntity {
			continue
		}
		var p journal.AddEntityPayload
		if err := e.Decode(&p); err != nil {
			t.Fatal(err)
		}
		if p.Entity != nil && p.Entity.Name == "racer" {
			t.Errorf("SECURITY: racer entry survived Undo")
		}
	}
	if _, ok := tools.Live().Session().World.Entities["racer"]; ok {
		t.Error("SECURITY: racer entity survived Undo")
	}
}

func TestUpdateEntityPlanGate(t *testing.T) {
	tools := newTools(t)
	ctx := context.Background()
	if res := tools.AddEntity(ctx, protocol.AddEntityArgs{Entity: &world.Entity{Name: "posts", Fields: []world.Field{{Name: "title", Type: "string"}, {Name: "body", Type: "text"}}}}); !res.OK {
		t.Fatalf("add_entity: %+v", res)
	}
	if res := tools.UpdateEntity(ctx, protocol.UpdateEntityArgs{Entity: simpleEntity("posts")}); res.OK || res.Kind != "needs_plan" {
		t.Errorf("SECURITY: ungated update_entity = %+v, want needs_plan", res)
	}
	got := tools.WorldGet(ctx, protocol.WorldGetArgs{Path: "entities.posts"})
	if !got.OK {
		t.Fatalf("world_get: %+v", got)
	}
	if ent, ok := got.Result.(*world.Entity); !ok || len(ent.Fields) != 2 {
		t.Errorf("SECURITY: posts fields changed without plan: %+v", got.Result)
	}
}

func newTools(t *testing.T) *protocol.Tools {
	t.Helper()
	return kilntest.NewTools(t, "kiln-proto")
}

func TestAddRouteRejectsLiteralResponseStatus(t *testing.T) {
	tools := newTools(t)
	for _, status := range []json.Number{"99", "103", "1000"} {
		path := "/status-" + string(status)
		res := tools.AddRoute(t.Context(), protocol.AddRouteArgs{Route: &world.Route{
			Method: "GET", Path: path, Action: world.Action{Kind: world.ActionRespondJSON, Params: map[string]any{"status": status}},
		}})
		if res.OK || res.Kind != "validation" || !strings.Contains(res.Error, path) ||
			!strings.Contains(res.Error, "respond_json status: "+string(status)+" out of range (200-999)") {
			t.Errorf("AddRoute status %s = %+v, want route and out-of-range validation error", status, res)
		}
	}
	if got := tools.Live().Session().World.Routes; len(got) != 0 {
		t.Fatalf("rejected routes reached world: %+v", got)
	}
}

func TestAddRouteLiteralResponseStatusMatchesResolve(t *testing.T) {
	tools := newTools(t)
	for _, tc := range []struct {
		name   string
		status any
		wantOK bool
	}{
		{"zero-int", 0, false},
		{"zero-float", float64(0), false},
		{"zero-number", json.Number("0"), false},
		{"negative-zero-number", json.Number("-0"), false},
		{"fraction-float", float64(200.5), false},
		{"fraction-number", json.Number("200.5"), false},
		{"fraction-rounded-to-integer", json.Number("200.000000000000001"), false},
		{"bool", true, false},
		{"object", map[string]any{}, false},
		{"integral-float", float64(200), true},
		{"exponent", json.Number("2e2"), true},
		{"decimal", json.Number("200.0"), true},
		{"null", nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			action := world.Action{Kind: world.ActionRespondJSON, Params: map[string]any{"status": tc.status}}
			res := tools.AddRoute(t.Context(), protocol.AddRouteArgs{Route: &world.Route{
				Method: "GET", Path: "/status-" + tc.name, Action: action,
			}})
			response, err := effect.Resolve(t.Context(), action, effect.Scope{})
			if res.OK != tc.wantOK || (err == nil) != tc.wantOK {
				t.Fatalf("AddRoute OK = %v (%s), Resolve error = %v, want both accept = %v", res.OK, res.Error, err, tc.wantOK)
			}
			if tc.wantOK && response.Status != 200 {
				t.Fatalf("Resolve status = %d, want 200", response.Status)
			}
			if !tc.wantOK && res.Kind != "validation" {
				t.Fatalf("AddRoute error kind = %q, want validation", res.Kind)
			}
		})
	}
}

func TestAddEntityHappyPath(t *testing.T) {
	tools := newTools(t)
	res := tools.AddEntity(context.Background(), protocol.AddEntityArgs{
		Entity: &world.Entity{
			Name:   "posts",
			Fields: []world.Field{{Name: "title", Type: "string", Required: true}},
		},
	})
	if !res.OK {
		t.Fatalf("expected OK, got %+v", res)
	}
}

func TestSetScaffoldPreservesCurrentAppSpecSurfaces(t *testing.T) {
	tools := newTools(t)
	res := tools.SetScaffold(context.Background(), protocol.SetScaffoldArgs{
		Nav:        []world.NavItem{{Label: "Home", Href: "/"}},
		Endpoints:  []*world.EndpointStub{{Name: "health", Method: "GET", Path: "/healthz"}},
		Middleware: []world.NamedStub{{Name: "request_logger"}},
		Plugins:    []world.NamedStub{{Name: "metrics"}},
		Helpers:    []world.NamedStub{{Name: "slug"}},
	})
	if !res.OK {
		t.Fatalf("SetScaffold: %+v", res)
	}
	w := tools.Live().Session().World
	if len(w.Nav) != 1 || len(w.Endpoints) != 1 || len(w.MiddlewareStubs) != 1 || len(w.Plugins) != 1 || len(w.Helpers) != 1 {
		t.Fatalf("scaffold surface lost: %+v", w)
	}
}

func TestAddPageRejectsSecondStylingSurface(t *testing.T) {
	tools := newTools(t)
	res := tools.AddPage(context.Background(), protocol.AddPageArgs{Page: &world.Page{
		Path: "/bad", Tree: world.Node{Kind: "div", Props: map[string]any{"class": "app-local"}},
	}})
	if res.OK || res.Kind != "validation" {
		t.Fatalf("app-local class should be rejected, got %+v", res)
	}
}

func TestAddEntityDuplicate(t *testing.T) {
	tools := newTools(t)
	posts := &world.Entity{Name: "posts", Fields: []world.Field{{Name: "title", Type: "string"}}}
	res := tools.AddEntity(context.Background(), protocol.AddEntityArgs{Entity: posts})
	if !res.OK {
		t.Fatalf("first add: %+v", res)
	}
	res = tools.AddEntity(context.Background(), protocol.AddEntityArgs{Entity: posts})
	if res.OK {
		t.Fatal("duplicate should fail")
	}
	if res.Kind != "conflict" {
		t.Errorf("kind = %q, want conflict", res.Kind)
	}
}

func TestAddFieldUnknownEntity(t *testing.T) {
	tools := newTools(t)
	res := tools.AddField(context.Background(), protocol.AddFieldArgs{
		Entity: "missing",
		Field:  world.Field{Name: "x", Type: "string"},
	})
	if res.OK {
		t.Fatal("expected failure")
	}
	if res.Kind != "not_found" {
		t.Errorf("kind = %q, want not_found", res.Kind)
	}
}

func TestDeleteEntityRequiresApprovedPlan(t *testing.T) {
	tools := newTools(t)
	posts := &world.Entity{Name: "posts", Fields: []world.Field{{Name: "title", Type: "string"}}}
	if r := tools.AddEntity(context.Background(), protocol.AddEntityArgs{Entity: posts}); !r.OK {
		t.Fatal("add: ", r)
	}

	// 1) No plan_id → needs_plan.
	res := tools.DeleteEntity(context.Background(), protocol.DeleteEntityArgs{Name: "posts"})
	if res.OK {
		t.Fatal("first call without plan must be blocked")
	}
	if res.Kind != "needs_plan" {
		t.Errorf("kind = %q, want needs_plan", res.Kind)
	}

	// 2) Propose a plan but don't approve → still blocked.
	if r := tools.ProposePlan(context.Background(), protocol.ProposePlanArgs{
		PlanID:  "p1",
		Steps:   []string{"drop posts"},
		Targets: []journal.PlanTarget{{Op: "delete_entity", Name: "posts"}},
	}); !r.OK {
		t.Fatal("propose: ", r)
	}
	res = tools.DeleteEntity(context.Background(), protocol.DeleteEntityArgs{Name: "posts", PlanID: "p1"})
	if res.OK || res.Kind != "needs_plan" {
		t.Errorf("unapproved plan should block, got %+v", res)
	}

	// 3) Approved plan → succeeds.
	if r := tools.ApprovePlan(context.Background(), protocol.ApprovePlanArgs{PlanID: "p1"}); !r.OK {
		t.Fatal("approve: ", r)
	}
	res = tools.DeleteEntity(context.Background(), protocol.DeleteEntityArgs{Name: "posts", PlanID: "p1"})
	if !res.OK {
		t.Fatalf("approved plan should authorize delete, got %+v", res)
	}

	// 4) Replay attempt: re-add posts and try the same plan again, must block.
	if r := tools.AddEntity(context.Background(), protocol.AddEntityArgs{Entity: posts}); !r.OK {
		t.Fatal("re-add: ", r)
	}
	res = tools.DeleteEntity(context.Background(), protocol.DeleteEntityArgs{Name: "posts", PlanID: "p1"})
	if res.OK {
		t.Errorf("plan reuse should be blocked, got OK")
	}
	if res.Kind != "needs_plan" {
		t.Errorf("replay kind = %q, want needs_plan", res.Kind)
	}
}

func TestDeleteEntityWrongTargetBlocked(t *testing.T) {
	tools := newTools(t)
	if r := tools.AddEntity(context.Background(), protocol.AddEntityArgs{
		Entity: &world.Entity{Name: "posts", Fields: []world.Field{{Name: "title", Type: "string"}}},
	}); !r.OK {
		t.Fatal(r)
	}
	if r := tools.AddEntity(context.Background(), protocol.AddEntityArgs{
		Entity: &world.Entity{Name: "users", Fields: []world.Field{{Name: "email", Type: "string"}}},
	}); !r.OK {
		t.Fatal(r)
	}
	// Plan covers users, agent tries to delete posts.
	if r := tools.ProposePlan(context.Background(), protocol.ProposePlanArgs{
		PlanID:  "p1",
		Steps:   []string{"drop users"},
		Targets: []journal.PlanTarget{{Op: "delete_entity", Name: "users"}},
	}); !r.OK {
		t.Fatal(r)
	}
	if r := tools.ApprovePlan(context.Background(), protocol.ApprovePlanArgs{PlanID: "p1"}); !r.OK {
		t.Fatal(r)
	}
	res := tools.DeleteEntity(context.Background(), protocol.DeleteEntityArgs{Name: "posts", PlanID: "p1"})
	if res.OK {
		t.Fatalf("plan covering users must not authorize deleting posts, got %+v", res)
	}
}

func TestRejectPlanBlocksApproval(t *testing.T) {
	tools := newTools(t)
	if r := tools.ProposePlan(context.Background(), protocol.ProposePlanArgs{
		PlanID:  "p1",
		Steps:   []string{"drop posts"},
		Targets: []journal.PlanTarget{{Op: "delete_entity", Name: "posts"}},
	}); !r.OK {
		t.Fatal(r)
	}
	if r := tools.RejectPlan(context.Background(), protocol.RejectPlanArgs{PlanID: "p1", Reason: "not now"}); !r.OK {
		t.Fatal(r)
	}
	if r := tools.ApprovePlan(context.Background(), protocol.ApprovePlanArgs{PlanID: "p1"}); r.OK {
		t.Fatal("approve after reject must fail")
	}
}

func TestWorldGetReturnsCurrentState(t *testing.T) {
	tools := newTools(t)
	if r := tools.AddEntity(context.Background(), protocol.AddEntityArgs{
		Entity: &world.Entity{Name: "posts", Fields: []world.Field{{Name: "title", Type: "string"}}},
	}); !r.OK {
		t.Fatal(r)
	}
	res := tools.WorldGet(context.Background(), protocol.WorldGetArgs{})
	if !res.OK {
		t.Fatalf("WorldGet: %+v", res)
	}
	w, ok := res.Result.(*world.World)
	if !ok {
		t.Fatalf("Result type = %T", res.Result)
	}
	if _, exists := w.Entities["posts"]; !exists {
		t.Error("posts missing from WorldGet")
	}
}

func TestWorldGetWithPath(t *testing.T) {
	tools := newTools(t)
	tools.AddEntity(context.Background(), protocol.AddEntityArgs{
		Entity: &world.Entity{Name: "posts", Fields: []world.Field{{Name: "title", Type: "string"}}},
	})
	res := tools.WorldGet(context.Background(), protocol.WorldGetArgs{Path: "entities.posts"})
	if !res.OK {
		t.Fatalf("path get: %+v", res)
	}
	ent, ok := res.Result.(*world.Entity)
	if !ok {
		t.Fatalf("type = %T, want *world.Entity", res.Result)
	}
	if ent.Name != "posts" {
		t.Errorf("got %q", ent.Name)
	}
}

func TestPlanProposeApprove(t *testing.T) {
	tools := newTools(t)
	res := tools.ProposePlan(context.Background(), protocol.ProposePlanArgs{
		PlanID: "p1",
		Steps:  []string{"add posts", "add comments"},
		Reason: "user wants a blog",
	})
	if !res.OK {
		t.Fatalf("propose: %+v", res)
	}
	res = tools.ApprovePlan(context.Background(), protocol.ApprovePlanArgs{PlanID: "p1"})
	if !res.OK {
		t.Fatalf("approve: %+v", res)
	}
	res = tools.ApprovePlan(context.Background(), protocol.ApprovePlanArgs{PlanID: "missing"})
	if res.OK {
		t.Fatal("approving unknown plan should fail")
	}
}

func TestUndoTruncatesJournal(t *testing.T) {
	tools := newTools(t)
	tools.AddEntity(context.Background(), protocol.AddEntityArgs{
		Entity: &world.Entity{Name: "posts", Fields: []world.Field{{Name: "title", Type: "string"}}},
	})
	tools.AddField(context.Background(), protocol.AddFieldArgs{
		Entity: "posts",
		Field:  world.Field{Name: "body", Type: "text"},
	})
	res := tools.Undo(context.Background(), protocol.UndoArgs{})
	if !res.OK {
		t.Fatalf("undo: %+v", res)
	}
	w := tools.WorldGet(context.Background(), protocol.WorldGetArgs{}).Result.(*world.World)
	if len(w.Entities["posts"].Fields) != 1 {
		t.Errorf("after undo, fields = %d, want 1", len(w.Entities["posts"].Fields))
	}
}

func TestChatRecordsMessages(t *testing.T) {
	tools := newTools(t)
	if r := tools.Chat(context.Background(), protocol.ChatArgs{Role: "user", Text: "hello"}); !r.OK {
		t.Fatal(r)
	}
	if r := tools.Chat(context.Background(), protocol.ChatArgs{Role: "assistant", Text: "hi back"}); !r.OK {
		t.Fatal(r)
	}
	w := tools.WorldGet(context.Background(), protocol.WorldGetArgs{Path: "_chat"})
	if !w.OK {
		t.Fatalf("worldget _chat: %+v", w)
	}
	chat, ok := w.Result.([]journal.ChatEvent)
	if !ok {
		t.Fatalf("type = %T", w.Result)
	}
	if len(chat) != 2 {
		t.Errorf("expected 2 chat events, got %d", len(chat))
	}
}

func TestToolsListAndDescribe(t *testing.T) {
	tools := newTools(t)
	all := tools.List()
	if len(all) == 0 {
		t.Fatal("List returned no tools")
	}
	for _, name := range []string{"world_get", "add_entity", "delete_entity", "undo"} {
		if _, ok := tools.Describe(name); !ok {
			t.Errorf("missing tool descriptor for %q", name)
		}
	}
}

func wantRefusal(t *testing.T, what string, r protocol.Result, kind, says string) {
	t.Helper()
	if r.OK || r.Kind != kind || !strings.Contains(r.Error, says) {
		t.Errorf("%s: answered %+v, want %s saying %q", what, r, kind, says)
	}
}

func seedWorld(t *testing.T, tools *protocol.Tools) {
	t.Helper()
	ctx := t.Context()
	posts := &world.Entity{Name: "posts", Fields: []world.Field{{Name: "title", Type: "string"}, {Name: "slug", Type: "string", Unique: true}, {Name: "body", Type: "text"}}}
	for what, r := range map[string]protocol.Result{
		"add_entity": tools.AddEntity(ctx, protocol.AddEntityArgs{Entity: posts}),
		"add_page":   tools.AddPage(ctx, protocol.AddPageArgs{Page: &world.Page{Path: "/about", Tree: world.Node{Kind: "div"}}}),
		"add_hook":   tools.AddHook(ctx, protocol.AddHookArgs{Hook: &world.Hook{ID: "h1", Entity: "posts", When: "before_create", Action: world.Action{Kind: world.ActionNoop}}}),
		"add_route":  tools.AddRoute(ctx, protocol.AddRouteArgs{Route: &world.Route{Method: "GET", Path: "/ping", Action: world.Action{Kind: world.ActionNoop}}}),
	} {
		if !r.OK {
			t.Fatalf("%s: %+v", what, r)
		}
	}
}

func TestDestructiveEditsAreGatedThenApplied(t *testing.T) {
	tools := newTools(t)
	ctx := t.Context()
	seedWorld(t, tools)
	ops := []struct {
		target journal.PlanTarget
		absent protocol.Result
		run    func(plan string) protocol.Result
		left   func(w *world.World) int
	}{
		{journal.PlanTarget{Op: "delete_field", Name: "posts.body"}, tools.DeleteField(ctx, protocol.DeleteFieldArgs{Entity: "posts", Field: "ghost"}),
			func(plan string) protocol.Result {
				return tools.DeleteField(ctx, protocol.DeleteFieldArgs{Entity: "posts", Field: "body", PlanID: plan})
			}, func(w *world.World) int { return len(w.Entities["posts"].Fields) - 2 }},
		{journal.PlanTarget{Op: "delete_page", Name: "/about"}, tools.DeletePage(ctx, protocol.DeletePageArgs{Path: "/ghost"}),
			func(plan string) protocol.Result {
				return tools.DeletePage(ctx, protocol.DeletePageArgs{Path: "/about", PlanID: plan})
			}, func(w *world.World) int { return len(w.Pages) }},
		{journal.PlanTarget{Op: "delete_hook", Name: "h1"}, tools.DeleteHook(ctx, protocol.DeleteHookArgs{ID: "ghost"}),
			func(plan string) protocol.Result {
				return tools.DeleteHook(ctx, protocol.DeleteHookArgs{ID: "h1", PlanID: plan})
			},
			func(w *world.World) int { return len(w.Hooks) }},
		{journal.PlanTarget{Op: "delete_route", Name: "GET /ping"}, tools.DeleteRoute(ctx, protocol.DeleteRouteArgs{Method: "GET", Path: "/ghost"}),
			func(plan string) protocol.Result {
				return tools.DeleteRoute(ctx, protocol.DeleteRouteArgs{Method: "GET", Path: "/ping", PlanID: plan})
			}, func(w *world.World) int { return len(w.Routes) }},
	}
	var targets []journal.PlanTarget
	for _, op := range ops {
		targets = append(targets, op.target)
		wantRefusal(t, op.target.Op+" of something absent", op.absent, "not_found", "not found")
		wantRefusal(t, op.target.Op+" without a plan", op.run(""), "needs_plan", "needs an approved plan")
	}
	if r := tools.ProposePlan(ctx, protocol.ProposePlanArgs{PlanID: "p1", Steps: []string{"tidy"}, Targets: targets}); !r.OK {
		t.Fatalf("propose: %+v", r)
	}
	for _, op := range ops {
		wantRefusal(t, op.target.Op+" before the plan is approved", op.run("p1"), "needs_plan", "needs an approved plan")
	}
	if r := tools.ApprovePlan(ctx, protocol.ApprovePlanArgs{PlanID: "p1"}); !r.OK {
		t.Fatalf("approve: %+v", r)
	}
	for _, op := range ops {
		if r := op.run("p1"); !r.OK {
			t.Errorf("%s under an approved plan: %+v", op.target.Op, r)
		}
		w := tools.WorldGet(ctx, protocol.WorldGetArgs{}).Result.(*world.World)
		if n := op.left(w); n != 0 {
			t.Errorf("%s: %d left in the world, want 0", op.target.Op, n)
		}
	}
}

func TestEditRefusalsSayWhatIsWrong(t *testing.T) {
	tools := newTools(t)
	ctx := t.Context()
	nothingToUndo := tools.Undo(ctx, protocol.UndoArgs{})
	seedWorld(t, tools)
	nav := func(items ...world.NavItem) protocol.Result {
		return tools.SetScaffold(ctx, protocol.SetScaffoldArgs{Nav: items})
	}
	seed := func(rows ...map[string]any) protocol.Result {
		return tools.AddSeed(ctx, protocol.AddSeedArgs{Seed: &world.Seed{Entity: "posts", Rows: rows}})
	}
	hook := world.Hook{ID: "h1", Entity: "posts", When: "after_create", Action: world.Action{Kind: world.ActionNoop}}
	badHook := hook
	badHook.When = "on_save"
	for _, tc := range []struct {
		name       string
		r          protocol.Result
		kind, says string
	}{
		{"undo on an empty journal", nothingToUndo, "validation", "nothing to undo"},
		{"seed without entity", tools.AddSeed(ctx, protocol.AddSeedArgs{}), "validation", "seed.entity required"},
		{"seed for unknown entity", tools.AddSeed(ctx, protocol.AddSeedArgs{Seed: &world.Seed{Entity: "ghosts"}}), "validation", `seed entity "ghosts" not found: add_entity first`},
		{"seed with unknown column", seed(map[string]any{"title": "a", "colour": "red"}), "validation", `seed row 1 for entity "posts" sets "colour", which is not a field of posts`},
		{"seed repeating a unique value", seed(map[string]any{"title": "a", "slug": "same"}, map[string]any{"title": "b", "slug": "same"}), "validation", "rows repeat a value in posts.slug, which must be unique"},
		{"hook missing", tools.AddHook(ctx, protocol.AddHookArgs{}), "validation", "missing hook or hook.id"},
		{"hook with unknown event", tools.AddHook(ctx, protocol.AddHookArgs{Hook: &badHook}), "validation", `unknown hook event "on_save"`},
		{"hook twice", tools.AddHook(ctx, protocol.AddHookArgs{Hook: &hook}), "conflict", `hook "h1" already exists`},
		{"route missing", tools.AddRoute(ctx, protocol.AddRouteArgs{Route: &world.Route{Method: "GET"}}), "validation", "route.method and route.path required"},
		{"route twice", tools.AddRoute(ctx, protocol.AddRouteArgs{Route: &world.Route{Method: "GET", Path: "/ping"}}), "conflict", "route GET /ping already exists"},
		{"nav item without href", nav(world.NavItem{Label: "Docs"}), "validation", "navigation: every item requires label and href"},
		{"nested nav item without label", nav(world.NavItem{Label: "Docs", Href: "/docs", Items: []world.NavItem{{Href: "/x"}}}), "validation", "navigation: every item requires label and href"},
		{"endpoint stub without path", tools.SetScaffold(ctx, protocol.SetScaffoldArgs{Endpoints: []*world.EndpointStub{{Method: "GET"}}}), "validation", "every endpoint requires method and path"},
		{"middleware stub without name", tools.SetScaffold(ctx, protocol.SetScaffoldArgs{Middleware: []world.NamedStub{{}}}), "validation", "every middleware stub requires name"},
		{"helper stub without name", tools.SetScaffold(ctx, protocol.SetScaffoldArgs{Helpers: []world.NamedStub{{}}}), "validation", "every plugin and helper stub requires name"},
		{"field without name", tools.AddField(ctx, protocol.AddFieldArgs{Entity: "posts"}), "validation", "missing field.name"},
		{"field repeated in another case", tools.AddField(ctx, protocol.AddFieldArgs{Entity: "posts", Field: world.Field{Name: "TITLE", Type: "string"}}), "conflict", "posts.title already exists"},
		{"field of unknown type", tools.AddField(ctx, protocol.AddFieldArgs{Entity: "posts", Field: world.Field{Name: "x", Type: "nope"}}), "validation", `entity "posts": field "x"`},
		{"field clashing in JSON", tools.AddField(ctx, protocol.AddFieldArgs{Entity: "posts", Field: world.Field{Name: "createdAt", Type: "string"}}), "conflict", `are both "createdAt" in JSON`},
		{"update without entity", tools.UpdateEntity(ctx, protocol.UpdateEntityArgs{}), "validation", "missing entity or entity.name"},
		{"update of unknown entity", tools.UpdateEntity(ctx, protocol.UpdateEntityArgs{Entity: simpleEntity("ghosts")}), "not_found", `entity "ghosts" not found`},
		{"update to multi_tenant", tools.UpdateEntity(ctx, protocol.UpdateEntityArgs{Entity: &world.Entity{Name: "posts", MultiTenant: true}}), "validation", "sets multi_tenant"},
		{"update to an invalid entity", tools.UpdateEntity(ctx, protocol.UpdateEntityArgs{Entity: &world.Entity{Name: "posts", SearchFields: []string{"ghost"}}}), "validation", `search_fields names "ghost"`},
		{"reject of an unknown plan", tools.RejectPlan(ctx, protocol.RejectPlanArgs{PlanID: "ghost"}), "not_found", `plan "ghost" not found`},
	} {
		wantRefusal(t, tc.name, tc.r, tc.kind, tc.says)
	}
	if r := seed(map[string]any{"title": "a", "slug": "one"}); !r.OK {
		t.Fatalf("a valid seed was refused: %+v", r)
	}
}
