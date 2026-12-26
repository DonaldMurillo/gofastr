package framework

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

func openStrictTestDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	db.SetMaxOpenConns(1)
	return db
}

func assertAppRequestStatus(t *testing.T, app *App, method, path, body string, want int) {
	t.Helper()
	var req *http.Request
	if body != "" {
		req = httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
	} else {
		req = httptest.NewRequest(method, path, nil)
	}
	rec := httptest.NewRecorder()
	app.Router().ServeHTTP(rec, req)
	if rec.Code != want {
		t.Fatalf("%s %s = %d, want %d: %s", method, path, rec.Code, want, rec.Body.String())
	}
}

func TestAppWithStrictInput(t *testing.T) {
	t.Run("App-wide WithStrictInput", testAppWideStrictInput)
	t.Run("Per-entity StrictInput leaves sibling lenient", testPerEntityStrictInput)
}

func testAppWideStrictInput(t *testing.T) {
	db := openStrictTestDB(t)
	app := NewApp(WithDB(db), WithStrictInput())
	app.Entity("posts", EntityConfig{
		Table:    "posts",
		Fields:   []schema.Field{{Name: "title", Type: schema.String, Required: true}},
		Exposure: &ExposureConfig{Public: true},
	})
	g := app.Group("/v2")
	app.GroupEntity(g, "notes", EntityConfig{
		Table:    "notes",
		Fields:   []schema.Field{{Name: "title", Type: schema.String, Required: true}},
		Exposure: &ExposureConfig{Public: true},
	})
	if err := AutoMigrate(db, app.Registry); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	for _, path := range []string{"/posts", "/v2/notes"} {
		assertAppRequestStatus(t, app, http.MethodPost, path, `{"title":"ok","titel":"typo"}`, http.StatusBadRequest)
		assertAppRequestStatus(t, app, http.MethodGet, path+"?page=0", "", http.StatusBadRequest)
		assertAppRequestStatus(t, app, http.MethodPost, path, `{"title":"ok"}`, http.StatusCreated)
	}
}

func testPerEntityStrictInput(t *testing.T) {
	db := openStrictTestDB(t)
	var decl entity.EntityDeclaration
	if err := json.Unmarshal([]byte(`{
		"name": "strict_items",
		"strict_input": true,
		"fields": [{"name": "title", "type": "string", "required": true}],
		"exposure": {"public": true}
	}`), &decl); err != nil {
		t.Fatalf("unmarshal EntityDeclaration: %v", err)
	}
	strictCfg, err := decl.Config()
	if err != nil {
		t.Fatalf("EntityDeclaration.Config: %v", err)
	}
	app := NewApp(WithDB(db))
	app.Entity("strict_items", strictCfg)
	app.Entity("lenient_items", EntityConfig{
		Table:    "lenient_items",
		Fields:   []schema.Field{{Name: "title", Type: schema.String, Required: true}},
		Exposure: &ExposureConfig{Public: true},
	})
	if err := AutoMigrate(db, app.Registry); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	assertAppRequestStatus(t, app, http.MethodPost, "/strict_items", `{"title":"ok","extra":"bad"}`, http.StatusBadRequest)
	assertAppRequestStatus(t, app, http.MethodPost, "/lenient_items", `{"title":"ok","extra":"ignored"}`, http.StatusCreated)
}
