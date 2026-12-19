package auth_test

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/battery/auth"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/event"
	"github.com/DonaldMurillo/gofastr/framework/filter"
)

func readerRelApp(t *testing.T, users entity.EntityConfig) (*framework.App, context.Context) {
	t.Helper()
	db := relScopeDB(t)
	app := framework.NewApp(framework.WithDB(db), framework.WithoutDefaultMiddleware())
	app.Entity("users", users)
	app.Entity("notes", entity.EntityConfig{
		Fields: []schema.Field{
			{Name: "owner_id", Type: schema.String},
			{Name: "title", Type: schema.String},
			{Name: "author_id", Type: schema.String},
		},
		Scope:     &entity.ScopeConfig{OwnerField: "owner_id"},
		Relations: []entity.Relation{entity.BelongsTo("author", "users", "author_id")},
	}.WithTimestamps(false))
	if err := framework.AutoMigrate(db, app.Registry); err != nil {
		t.Fatalf("automigrate: %v", err)
	}
	mustExecRel(t, db, `INSERT INTO users (id, email, password_hash, roles, password_set, created_at, updated_at) VALUES ('u-alice','alice@example.test','HASH','["admin"]',1,CURRENT_TIMESTAMP,CURRENT_TIMESTAMP)`)
	bob := &auth.BasicUser{ID: "u-bob", Email: "bob@example.test", Roles: []string{"user"}}
	if code, body := relScopeDo(app, "POST", "/notes", `{"title":"n","authorId":"u-alice"}`, bob, ""); code != http.StatusCreated {
		t.Fatalf("POST /notes = %d %s", code, body)
	}
	return app, handler.SetUser(context.Background(), bob)
}

// readerReachesAuthor runs every Reader path into notes.author and reports
// the ones that were served; a refusal must wrap crud.ErrForbidden.
func readerReachesAuthor(t *testing.T, app *framework.App, ctx context.Context) []string {
	t.Helper()
	r, err := app.Reader(ctx, "notes")
	if err != nil {
		t.Fatal(err)
	}
	notes, err := r.List(crud.ListOptions{})
	if err != nil || len(notes) != 1 {
		t.Fatalf("List notes = %v, %v", notes, err)
	}
	noteID, _ := notes[0]["id"].(string)
	nested := []crud.NestedFilter{{Relation: "author", Field: "email", Op: filter.OpLike, Value: "alice"}}
	paths := []struct {
		name string
		read func() error
	}{
		{"include", func() error { _, err := r.List(crud.ListOptions{Includes: []string{"author"}}); return err }},
		{"get include", func() error { _, err := r.Get(noteID, "author"); return err }},
		{"nested filter", func() error { _, err := r.List(crud.ListOptions{NestedFilters: nested}); return err }},
		{"count", func() error { _, err := r.Count(crud.ListOptions{NestedFilters: nested}); return err }},
		{"count related", func() error { _, err := r.CountRelated("author", []string{noteID}, crud.ListOptions{}); return err }},
	}
	var served []string
	for _, p := range paths {
		switch err := p.read(); {
		case err == nil:
			served = append(served, p.name)
		case !errors.Is(err, crud.ErrForbidden):
			t.Errorf("%s refusal = %v; want an error wrapping crud.ErrForbidden", p.name, err)
		}
	}
	return served
}

// A Reader refuses a CRUD-off target reached through a relation, as HTTP
// does: auth's users are not served to posts' includes or nested filters.
func TestReaderRefusesCRUDOffTargetOnRelations(t *testing.T) {
	app, bob := readerRelApp(t, auth.UserEntityConfig())
	if served := readerReachesAuthor(t, app, bob); len(served) > 0 {
		t.Errorf("SECURITY: a Reader reached CRUD-off users through %v", served)
	}
}

// Exposure.Reader opens a CRUD-off target to a Reader's relation
// reads only: HTTP includes and nested filters keep refusing it.
func TestReaderOptInReachesRelationsReaderOnly(t *testing.T) {
	cfg := auth.UserEntityConfig()
	x := *cfg.Exposure
	x.Reader = true
	cfg.Exposure = &x
	app, bob := readerRelApp(t, cfg)
	if served := readerReachesAuthor(t, app, bob); len(served) != 5 {
		t.Errorf("Reader with Exposure.Reader served %v, want every path", served)
	}
	user := &auth.BasicUser{ID: "u-bob", Email: "bob@example.test", Roles: []string{"user"}}
	for _, p := range []string{"/notes?include=author", "/notes?author.email_like=alice"} {
		if code, body := relScopeDo(app, "GET", p, "", user, ""); code != http.StatusForbidden || strings.Contains(body, "alice@example.test") {
			t.Errorf("SECURITY: GET %s = %d %s, want 403", p, code, body)
		}
	}
}

// A Reader of auth's users, CRUD off and no opt-in, refuses every read
// before its query: a signed-in caller gets no row, count or event.
func TestReaderRefusesCRUDOffEntityDirectly(t *testing.T) {
	app, bob := readerRelApp(t, auth.UserEntityConfig())
	r, err := app.Reader(bob, "users")
	if err != nil {
		t.Fatal(err)
	}
	if rows, err := r.List(crud.ListOptions{}); err == nil || !errors.Is(err, crud.ErrForbidden) {
		t.Errorf("SECURITY: List of CRUD-off users = %v, %v; want ErrForbidden", rows, err)
	}
	if row, err := r.Get("u-alice"); err == nil || !errors.Is(err, crud.ErrForbidden) {
		t.Errorf("SECURITY: Get of CRUD-off users = %v, %v; want ErrForbidden", row, err)
	}
	if n, err := r.Count(crud.ListOptions{}); !errors.Is(err, crud.ErrForbidden) {
		t.Errorf("SECURITY: Count of CRUD-off users = %d, %v; want ErrForbidden", n, err)
	}
	if ok, err := r.Exists(crud.ListOptions{}); !errors.Is(err, crud.ErrForbidden) {
		t.Errorf("SECURITY: Exists of CRUD-off users = %v, %v; want ErrForbidden", ok, err)
	}
	if _, err := r.CountRelated("sessions", []string{"u-alice"}, crud.ListOptions{}); !errors.Is(err, crud.ErrForbidden) {
		t.Errorf("SECURITY: CountRelated of CRUD-off users = %v; want ErrForbidden", err)
	}
	ev := event.Event{Type: event.EntityUpdated, Data: map[string]any{"entity": "users", "id": "u-alice", "record": map[string]any{"id": "u-alice", "email": "alice@example.test"}}}
	if out, ok := r.ProjectEvent(ev); ok {
		t.Errorf("SECURITY: ProjectEvent of CRUD-off users = %v", out)
	}
}

// Exposure.Reader lets a Reader read a CRUD-off entity directly, through
// its own gates, and HTTP stays off.
func TestReaderOptInReadsDirectly(t *testing.T) {
	cfg := auth.UserEntityConfig()
	x := *cfg.Exposure
	x.Reader = true
	cfg.Exposure = &x
	app, bob := readerRelApp(t, cfg)
	r, err := app.Reader(bob, "users")
	if err != nil {
		t.Fatal(err)
	}
	if rows, err := r.List(crud.ListOptions{}); err != nil || len(rows) != 1 {
		t.Errorf("List with Exposure.Reader = %v, %v; want alice", rows, err)
	}
	user := &auth.BasicUser{ID: "u-bob", Email: "bob@example.test", Roles: []string{"user"}}
	if code, body := relScopeDo(app, "GET", "/users", "", user, ""); code == http.StatusOK || strings.Contains(body, "alice@example.test") {
		t.Errorf("SECURITY: GET /users = %d %s with Exposure.Reader", code, body)
	}
}

// A scope-restricted caller (an API token, an embed grant) reads an entity
// through a Reader only with <table>:read, as the HTTP route requires.
func TestReaderHonorsTokenScopes(t *testing.T) {
	cfg := auth.UserEntityConfig()
	x := *cfg.Exposure
	x.Reader = true
	cfg.Exposure = &x
	app, bob := readerRelApp(t, cfg)
	ev := event.Event{Type: event.EntityUpdated, Data: map[string]any{"entity": "users", "id": "u-alice", "record": map[string]any{"id": "u-alice", "email": "alice@example.test"}}}
	for _, tc := range []struct {
		entity string
		scopes []string
		want   bool
	}{
		{"users", []string{"notes:read"}, false},
		{"users", []string{"users:read"}, true},
		{"notes", []string{"users:read"}, false},
		{"notes", []string{"notes:read"}, true},
	} {
		r, err := app.Reader(access.WithHeldScopes(bob, tc.scopes), tc.entity)
		if err != nil {
			t.Fatal(err)
		}
		_, err = r.List(crud.ListOptions{})
		if got := err == nil; got != tc.want || (!got && !errors.Is(err, crud.ErrForbidden)) {
			t.Errorf("SECURITY: List %s with scopes %v = %v; want served %v", tc.entity, tc.scopes, err, tc.want)
		}
		if tc.entity == "users" {
			if _, ok := r.ProjectEvent(ev); ok != tc.want {
				t.Errorf("SECURITY: ProjectEvent users with scopes %v = %v; want %v", tc.scopes, ok, tc.want)
			}
		}
	}
}
