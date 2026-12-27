package crud

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/mcp"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/entity"
)

// mcpToolGate answers each entity tool's listing and call precondition. It
// must leave to the route a caller it cannot judge (no user, or no policy
// and no Decider on the context: a group-scoped policy runs only on the
// redispatch; or an item tool with a Decider, which may answer per record),
// let any caller through an operation the entity does not gate, and refuse
// a judged caller without the operation's permission.
func TestMCPToolGateBranches(t *testing.T) {
	ent := entity.Define("notes", entity.EntityConfig{
		Name: "notes", Table: "notes",
		Fields: []schema.Field{{Name: "title", Type: schema.String}},
		Exposure: &entity.ExposureConfig{
			Access: entity.AccessControl{Read: "", Create: "notes:write", Update: "notes:write"},
		},
	})
	ch := NewCrudHandler(ent, nil)

	policy := access.NewRolePolicy()
	policy.Grant("editor", "notes:write")
	user := handler.SetUser(context.Background(), struct{ ID string }{ID: "u1"})
	anonViewer := access.WithRoles(access.WithPolicy(context.Background(), policy), []string{"viewer"})
	withCreds := func(ctx context.Context) context.Context {
		r := httptest.NewRequest("POST", "/mcp", nil)
		r.Header.Set("Cookie", "gofastr-session=s1")
		return mcp.WithRequest(ctx, r)
	}
	as := func(role string) context.Context {
		return access.WithRoles(access.WithPolicy(user, policy), []string{role})
	}

	cases := []struct {
		name string
		ctx  context.Context
		op   crudOp
		item bool
		deny bool
	}{
		{"unresolved caller is left to the route", context.Background(), opCreate, false, false},
		{"a policy without a user is left to the route", withCreds(anonViewer), opCreate, false, false},
		// No user and no credential the redispatch could resolve: the
		// call can only run anonymous, so the gate judges it now rather
		// than listing the tool's schema to a caller the route refuses.
		{"a credential-less caller is judged", anonViewer, opCreate, false, true},
		{"a bare request is judged", mcp.WithRequest(anonViewer, httptest.NewRequest("POST", "/mcp", nil)), opCreate, false, true},
		{"a credential-less caller keeps ungated", anonViewer, opRead, false, false},
		{"ungated operation", as("viewer"), opRead, false, false},
		{"granted", as("editor"), opCreate, false, false},
		{"missing permission", as("viewer"), opCreate, false, true},
		{"no policy on the context is left to the route", user, opCreate, false, false},
		{"a Decider alone is enough to judge", access.WithDecider(user, denyAll), opCreate, false, true},
		{"an item tool under a role policy is judged", as("viewer"), opUpdate, true, true},
		{"an item tool with a Decider is left to the route", access.WithDecider(as("viewer"), perRecord), opUpdate, true, false},
		// Delete is blank in a declared block: refused before any route.
		{"a blank write is refused to an unresolved caller", context.Background(), opDelete, true, true},
		{"a blank write is refused to a granted caller", as("editor"), opDelete, true, true},
		{"an elevated context still deletes", WithElevation(context.Background(), "notes"), opDelete, true, false},
	}
	for _, tc := range cases {
		err := ch.mcpToolGate(tc.op, tc.item, "")(tc.ctx)
		if tc.deny != (err != nil) {
			t.Errorf("SECURITY: [authz] %s: gate err = %v, want deny=%v", tc.name, err, tc.deny)
		}
		if err != nil && !errors.Is(err, errMCPToolForbidden) {
			t.Errorf("%s: err = %v, want errMCPToolForbidden", tc.name, err)
		}
	}

	// A grouped entity's route runs the group's middleware, which may
	// install another policy: the same refused caller is left to the route.
	grouped := NewCrudHandler(ent, nil)
	grouped.MCPRouteScoped = true
	if err := grouped.mcpToolGate(opCreate, false, "notes:move")(as("viewer")); err != nil {
		t.Errorf("SECURITY: [authz] a route-scoped entity was judged on the /mcp policy: %v", err)
	}
}

func denyAll(context.Context, []string, access.Permission, access.Ref) access.Decision {
	return access.DecisionDeny
}

// perRecord refuses the entity as a whole and allows one record, as a
// Decider granting a shared document does; the route asks with the ID.
func perRecord(_ context.Context, _ []string, _ access.Permission, r access.Ref) access.Decision {
	if r.ID == "shared" {
		return access.DecisionAllow
	}
	return access.DecisionDeny
}

// Single-record MCP tools must not address sibling CRUD routes (_events,
// _batch, llm.md) or traverse out via dot segments, and runToolRequest
// must treat 3xx redirects as errors rather than decoding HTML bodies.
func TestMCPRecordToolsCannotHitSiblingRoutes(t *testing.T) {
	db := setupDB(t, `CREATE TABLE notes (id TEXT PRIMARY KEY, title TEXT)`)
	if _, err := db.Exec(`INSERT INTO notes (id, title) VALUES ('n1', 'keep')`); err != nil {
		t.Fatal(err)
	}
	ent := entity.Define("notes", entity.EntityConfig{
		Name: "notes", Table: "notes",
		Fields: []schema.Field{{Name: "title", Type: schema.String}},
	}.WithTimestamps(false))
	ent.SetDB(db)
	ch := NewCrudHandler(ent, db)
	r := router.New()
	RegisterCrudRoutes(r, ch, "/notes")

	dispatched := 0
	counting := http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		dispatched++
		r.ServeHTTP(w, req)
	})
	srv := mcp.NewServer()
	if err := RegisterEntityMCPTools(srv, ch, counting); err != nil {
		t.Fatal(err)
	}
	ctx := handler.SetUser(context.Background(), &testUser{id: "u1"})

	cases := []struct {
		name string
		tool string
		args map[string]any
	}{
		{"get _events", "notes_get", map[string]any{"id": "_events"}},
		{"get llm.md", "notes_get", map[string]any{"id": "llm.md"}},
		{"get dotdot", "notes_get", map[string]any{"id": ".."}},
		{"get dot", "notes_get", map[string]any{"id": "."}},
		{"update _batch with items", "notes_update", map[string]any{"id": "_batch", "items": []any{map[string]any{"id": "n1", "title": "pwn"}}}},
		{"update _batch", "notes_update", map[string]any{"id": "_batch", "title": "x"}},
		{"delete _batch with ids", "notes_delete", map[string]any{"id": "_batch", "ids": []any{"n1"}}},
		{"delete _batch", "notes_delete", map[string]any{"id": "_batch"}},
		{"delete dotdot", "notes_delete", map[string]any{"id": ".."}},
	}
	for _, tc := range cases {
		before := dispatched
		if _, err := srv.CallTool(ctx, tc.tool, tc.args); err == nil {
			t.Errorf("SECURITY: %s succeeded unexpectedly", tc.name)
		}
		if dispatched != before {
			t.Errorf("SECURITY: %s reached the HTTP router instead of being refused upfront", tc.name)
		}
	}
	var title string
	if err := db.QueryRow(`SELECT title FROM notes WHERE id = 'n1'`).Scan(&title); err != nil || title != "keep" {
		t.Fatalf("SECURITY: note n1 mutated or deleted: title=%q err=%v", title, err)
	}

	redir := http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		http.Redirect(w, req, "/elsewhere", http.StatusMovedPermanently)
	})
	if _, err := runToolRequest(ctx, redir, http.MethodGet, "/notes/n1", nil); err == nil {
		t.Fatal("SECURITY: runToolRequest accepted a 3xx redirect as success")
	}
}
