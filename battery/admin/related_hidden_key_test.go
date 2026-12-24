package admin

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/i18nui"
	"github.com/DonaldMurillo/gofastr/framework/owner"
)

// A list cannot filter on a Hidden or NoQuery column, so an entity that
// points at the record only through one is on no Related tab, and one that
// also holds a visible key is listed by that key.
func TestRelatedTabSkipsAKeyNoListCanFilterOn(t *testing.T) {
	prev := owner.GetExtractor()
	owner.SetExtractor(func(context.Context) (any, bool) { return theAdmin.id, true })
	t.Cleanup(func() { owner.SetExtractor(prev) })

	title := schema.Field{Name: "title", Type: schema.String}
	assignee := schema.Field{Name: "assignee_id", Type: schema.Relation, To: "users"}
	author := entity.BelongsTo("user", "users", "user_id")
	for name, tc := range map[string]struct {
		notes  entity.EntityConfig
		listed bool
	}{
		"owner column": {entity.EntityConfig{
			Fields:    []schema.Field{title},
			Scope:     &entity.ScopeConfig{OwnerField: "user_id"},
			Relations: []entity.Relation{author},
		}, false},
		"hidden relation field": {entity.EntityConfig{
			Fields: []schema.Field{title, {Name: "user_id", Type: schema.Relation, To: "users", Hidden: true}},
		}, false},
		"NoQuery relation field": {entity.EntityConfig{
			Fields: []schema.Field{title, {Name: "user_id", Type: schema.Relation, To: "users", NoQuery: true}},
		}, false},
		"owner column and a visible key": {entity.EntityConfig{
			Fields:    []schema.Field{title, assignee},
			Scope:     &entity.ScopeConfig{OwnerField: "user_id"},
			Relations: []entity.Relation{author},
		}, true},
	} {
		t.Run(name, func(t *testing.T) {
			body := userRelatedTab(t, tc.notes, tc.listed)
			if strings.Contains(body, i18nui.EntitySlotFailedBody.English()) {
				t.Error("the user's record shows a related list that cannot load")
			}
			if got := strings.Contains(body, "?tab=related"); got != tc.listed {
				t.Errorf("Related tab shown = %v, want %v", got, tc.listed)
			}
			if got := strings.Contains(body, "Water the plants"); got != tc.listed {
				t.Errorf("the note assigned to the user is listed = %v, want %v", got, tc.listed)
			}
		})
	}
}

// userRelatedTab renders user u1's Related tab beside a note the admin
// wrote, assigned to u1 when assigned is true.
func userRelatedTab(t *testing.T, notes entity.EntityConfig, assigned bool) string {
	t.Helper()
	notes.Table = "notes"
	users := entity.EntityConfig{Table: "users", Fields: []schema.Field{{Name: "name", Type: schema.String}}}
	x := setup(t, map[string]entity.EntityConfig{
		"users": users.WithTimestamps(false), "notes": notes.WithTimestamps(false),
	}, Config{Entities: []string{"users", "notes"}}, nil)
	for _, id := range []string{"u1", theAdmin.id} {
		x.insert("users", map[string]any{"id": id, "name": "User " + id})
	}
	note := map[string]any{"id": "n1", "title": "Water the plants", "user_id": theAdmin.id}
	if assigned {
		note["assignee_id"] = "u1"
	}
	x.insert("notes", note)
	body := serve(x.as(theAdmin), httptest.NewRequest(http.MethodGet, "/admin/entities/users/u1?tab=related", nil)).Body.String()
	if !strings.Contains(body, "User u1") {
		t.Fatalf("the user's record did not render:\n%s", body)
	}
	return body
}
