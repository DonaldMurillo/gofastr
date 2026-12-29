package adoption

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/handler"
)

func service(t *testing.T) (*http.ServeMux, *sql.DB) {
	t.Helper()
	db, err := openStore(t.Context(), ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return existingService(db), db
}

func request(t *testing.T, mux http.Handler, route, user string, want int) string {
	t.Helper()
	method, path, _ := strings.Cut(route, " ")
	r := httptest.NewRequestWithContext(handler.SetUser(t.Context(), "unrelated-service"), method, path, nil)
	if user != "" {
		r = r.WithContext(context.WithValue(r.Context(), sessionKey{}, user))
	}
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	if w.Code != want {
		t.Fatalf("%s as %q got %d, want %d: %s", route, user, w.Code, want, w.Body)
	}
	return w.Body.String()
}

func checkTables(t *testing.T, db *sql.DB, want string) {
	t.Helper()
	var got string
	if err := db.QueryRowContext(t.Context(), "SELECT group_concat(name, ',' ORDER BY name) FROM sqlite_schema WHERE type = 'table'").Scan(&got); err != nil || got != want {
		t.Fatalf("tables = %q, want %q, error %v", got, want, err)
	}
}

func TestOneRouteAtATime(t *testing.T) {
	mux, db := service(t)
	request(t, mux, "POST /notes", "alice", 201)
	addCount(mux, db)
	addNote(mux, db)
	request(t, mux, "POST /notes", "bob", 201)
	request(t, mux, "GET /notes/count", "", 401)
	if got := request(t, mux, "GET /notes/count", "alice", 200); strings.TrimSpace(got) != `{"count":1}` {
		t.Fatal(got)
	}
	request(t, mux, "GET /notes/1", "", 401)
	request(t, mux, "GET /notes/1", "bob", 404)
	request(t, mux, "GET /notes/1", "alice", 200)
	request(t, mux, "PATCH /notes/1", "alice", 405)
	request(t, mux, "GET /v2/notes", "alice", 404)
	checkTables(t, db, "notes")
}

func TestEmbeddedReads(t *testing.T) {
	mux, db := service(t)
	request(t, mux, "POST /notes", "alice", 201)
	checkTables(t, db, "notes")
	app, err := addReadAPI(t.Context(), mux, db)
	if err != nil {
		t.Fatal(err)
	}
	request(t, mux, "POST /notes", "bob", 201)
	request(t, mux, "GET /v2/notes", "", 401)
	request(t, mux, "GET /v2/notes/1", "bob", 404)
	request(t, mux, "POST /v2/notes", "alice", 405)
	request(t, mux, "GET /readyz", "", 404)
	request(t, mux, "GET /openapi.json", "", 401)
	var list struct{ Data []struct{ ID int } }
	got := request(t, mux, "GET /v2/notes", "alice", 200)
	if err := json.Unmarshal([]byte(got), &list); err != nil || len(list.Data) != 1 || list.Data[0].ID != 1 {
		t.Fatalf("expected only Alice's note: %s", got)
	}
	var spec struct {
		Paths map[string]map[string]json.RawMessage
	}
	got = request(t, mux, "GET /openapi.json", "alice", 200)
	if err := json.Unmarshal([]byte(got), &spec); err != nil || len(spec.Paths) != 3 {
		t.Fatalf("unexpected notes API: %s", got)
	}
	for _, path := range []string{"/v2/notes", "/v2/notes/{id}", "/v2/notes/_events"} {
		if methods := spec.Paths[path]; len(methods) != 1 || methods["get"] == nil {
			t.Errorf("expected only GET for %s, got %v", path, methods)
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := app.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	checkTables(t, db, "gofastr_modules,notes")
	var owner string
	if err := db.QueryRowContext(t.Context(), "SELECT user_id FROM notes WHERE id = 1").Scan(&owner); err != nil || owner != "alice" {
		t.Fatalf("original note after rollback: owner %q, error %v", owner, err)
	}
	original := existingService(db)
	request(t, original, "GET /v2/notes", "alice", 404)
	request(t, original, "POST /notes", "alice", 201)
}
