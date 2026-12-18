package auth_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/battery/auth"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/entity"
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
// the ones that were served.
func readerReachesAuthor(t *testing.T, app *framework.App, ctx context.Context) []string {
	t.Helper()
	r, err := app.Reader(ctx, "notes")
	if err != nil {
		t.Fatal(err)
	}
	var served []string
	if _, err := r.List(crud.ListOptions{Includes: []string{"author"}}); err == nil {
		served = append(served, "include")
	}
	nested := []crud.NestedFilter{{Relation: "author", Field: "email", Op: filter.OpLike, Value: "alice"}}
	if _, err := r.List(crud.ListOptions{NestedFilters: nested}); err == nil {
		served = append(served, "nested filter")
	}
	if _, err := r.Count(crud.ListOptions{NestedFilters: nested}); err == nil {
		served = append(served, "count")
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

// Exposure.ReaderRelations opens a CRUD-off target to a Reader's relation
// reads only: HTTP includes and nested filters keep refusing it.
func TestReaderRelationsOptInIsReaderOnly(t *testing.T) {
	cfg := auth.UserEntityConfig()
	x := *cfg.Exposure
	x.ReaderRelations = true
	cfg.Exposure = &x
	app, bob := readerRelApp(t, cfg)
	if served := readerReachesAuthor(t, app, bob); len(served) != 3 {
		t.Errorf("Reader with ReaderRelations served %v, want include, nested filter and count", served)
	}
	user := &auth.BasicUser{ID: "u-bob", Email: "bob@example.test", Roles: []string{"user"}}
	for _, p := range []string{"/notes?include=author", "/notes?author.email_like=alice"} {
		if code, body := relScopeDo(app, "GET", p, "", user, ""); code != http.StatusForbidden || strings.Contains(body, "alice@example.test") {
			t.Errorf("SECURITY: GET %s = %d %s, want 403", p, code, body)
		}
	}
}
