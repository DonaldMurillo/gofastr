package framework

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core/a2a"
	"github.com/DonaldMurillo/gofastr/core/fanout"
	"github.com/DonaldMurillo/gofastr/core/featureflag"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/middleware"
	"github.com/DonaldMurillo/gofastr/core/query"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/cron"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	fdb "github.com/DonaldMurillo/gofastr/framework/db"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/entityui"
	"github.com/DonaldMurillo/gofastr/framework/event"
	"github.com/DonaldMurillo/gofastr/framework/hook"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
	"github.com/DonaldMurillo/gofastr/framework/openapi"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
	"github.com/DonaldMurillo/gofastr/internal/renderdiag"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

type newFeaturesEnv struct {
	app     *App
	server  *httptest.Server
	client  *http.Client
	actor   *atomic.Value
	postIDs []string
}

func setupNewFeaturesE2E(t *testing.T, db *sql.DB) *newFeaturesEnv {
	t.Helper()
	execSQL(t, db,
		`CREATE TABLE authors (id TEXT PRIMARY KEY, name TEXT NOT NULL)`,
		`CREATE TABLE posts (id TEXT PRIMARY KEY, title TEXT NOT NULL, author_id TEXT NOT NULL, created_at TEXT NOT NULL)`,
		`CREATE TABLE comments (id TEXT PRIMARY KEY, body TEXT NOT NULL, status TEXT DEFAULT 'published', post_id TEXT NOT NULL)`,
	)
	app := NewApp(WithDB(db), WithoutDefaultMiddleware())
	app.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			next.ServeHTTP(w, r.WithContext(handler.SetUser(r.Context(), struct{ ID string }{ID: "u1"})))
		})
	})
	app.Entity("authors", entity.EntityConfig{Table: "authors", Fields: []schema.Field{{Name: "name", Type: schema.String, Required: true}}}.WithTimestamps(false))
	app.Entity("posts", entity.EntityConfig{
		Table:      "posts",
		Fields:     []schema.Field{{Name: "title", Type: schema.String, Required: true}, {Name: "author_id", Type: schema.String, Required: true}, {Name: "created_at", Type: schema.String, Required: true}},
		Pagination: &entity.PaginationConfig{CursorFields: []string{"created_at"}},
		Relations:  []entity.Relation{entity.BelongsTo("author", "authors", "author_id"), entity.HasMany("comments", "comments", "post_id")},
	}.WithTimestamps(false))
	app.Entity("comments", entity.EntityConfig{Table: "comments", Fields: []schema.Field{{Name: "body", Type: schema.String, Required: true}, {Name: "status", Type: schema.String}, {Name: "post_id", Type: schema.String, Required: true}}}.WithTimestamps(false))
	actor := &atomic.Value{}
	actor.Store("")
	app.WithAuditLog(AuditConfig{Actor: func(context.Context) string { v, _ := actor.Load().(string); return v }})
	srv := httptest.NewServer(app.Router())
	t.Cleanup(srv.Close)
	return &newFeaturesEnv{app: app, server: srv, client: &http.Client{Timeout: 10 * time.Second}, actor: actor}
}

func (e *newFeaturesEnv) get(t *testing.T, path string) (int, []byte) {
	t.Helper()
	resp, err := e.client.Get(e.server.URL + path)
	mustf(t, err, "GET %s", path)
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, body
}

func (e *newFeaturesEnv) postJSON(t *testing.T, path string, body any) (int, []byte) {
	t.Helper()
	resp, err := e.client.Post(e.server.URL+path, "application/json", strings.NewReader(string(mustMarshalJSON(t, body))))
	mustf(t, err, "POST %s", path)
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, out
}

func testNewFeaturesScopedInclude(t *testing.T, env *newFeaturesEnv) {
	for _, postID := range env.postIDs[:2] {
		env.postJSON(t, "/comments", map[string]any{"body": "draft on " + postID, "status": "draft", "post_id": postID})
		env.postJSON(t, "/comments", map[string]any{"body": "pub on " + postID, "status": "published", "post_id": postID})
	}
	code, body := env.get(t, "/posts?include=comments(status=draft)&limit=10")
	wantEq(t, code, http.StatusOK, string(body))
	resp := unmarshalJSON[crud.ListResponse](t, body)
	for _, row := range resp.Data {
		kids, _ := row["comments"].([]any)
		for _, c := range kids {
			wantAnyEq(t, c.(map[string]any)["status"], "draft")
		}
	}
}

func testNewFeaturesCompositeCursor(t *testing.T, env *newFeaturesEnv) {
	seen := map[string]bool{}
	cursor := ""
	for range 10 {
		code, body := env.get(t, "/posts?cursor="+cursor+"&limit=2")
		wantEq(t, code, http.StatusOK, string(body))
		page := unmarshalJSON[struct {
			Data    []map[string]any `json:"data"`
			Cursor  string           `json:"cursor"`
			HasMore bool             `json:"hasMore"`
		}](t, body)
		for _, r := range page.Data {
			seen[r["id"].(string)] = true
		}
		if !page.HasMore {
			break
		}
		cursor = page.Cursor
	}
	wantTruef(t, len(seen) >= 3, "composite cursor saw %d unique rows", len(seen))
}

func TestE2E_NewFeatures(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		env := setupNewFeaturesE2E(t, db)
		env.actor.Store("seeder")
		seedAuthorsAndPosts(t, env)
		t.Run("nested_filter_belongs_to", func(t *testing.T) {
			code, body := env.get(t, "/posts?author.name=Alice")
			wantEq(t, code, http.StatusOK, string(body))
			wantEq(t, unmarshalJSON[crud.ListResponse](t, body).Total, 2)
		})
		t.Run("scoped_include_filters_children", func(t *testing.T) { testNewFeaturesScopedInclude(t, env) })
		t.Run("composite_cursor_walks_all_rows", func(t *testing.T) { testNewFeaturesCompositeCursor(t, env) })
		t.Run("streaming_envelope", func(t *testing.T) {
			code, body := env.get(t, "/posts?stream=true&limit=100")
			wantEq(t, code, http.StatusOK, string(body))
			wantTruef(t, unmarshalJSON[crud.ListResponse](t, body).Total >= 3, "expected >=3 streamed posts")
		})
		t.Run("audit_records_writes", func(t *testing.T) {
			env.actor.Store("bob")
			env.postJSON(t, "/comments", map[string]any{"body": "audited", "post_id": env.postIDs[0]})
			wantEq(t, queryInt(t, db, `SELECT COUNT(*) FROM audit_log WHERE actor_id = 'bob' AND op = 'create' AND entity = 'comments'`), 1)
		})
		t.Run("client_envelope_contract", func(t *testing.T) {
			vals := url.Values{"limit": {"5"}}
			code, body := env.get(t, "/posts?"+vals.Encode())
			wantEq(t, code, http.StatusOK, string(body))
			resp := unmarshalJSON[struct {
				Data       []map[string]any `json:"data"`
				Total      int              `json:"total"`
				Page       int              `json:"page"`
				PerPage    int              `json:"perPage"`
				TotalPages int              `json:"totalPages"`
			}](t, body)
			wantFalsef(t, resp.PerPage != 5 || resp.Page != 1, "envelope regressed: %+v", resp)
		})
	})
}

func TestE2E_CronFiresInsideApp(t *testing.T) {
	s := cron.NewScheduler()
	var fired atomic.Int32
	must(t, s.Register(cron.CronJob{Name: "tick", Spec: "* * * * *", Run: func(context.Context) error { fired.Add(1); return nil }}))
	s.RunOnce(context.Background(), time.Now())
	for deadline := time.Now().Add(time.Second); fired.Load() == 0 && time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
	}
	wantEq(t, fired.Load(), 1)
}

func seedAuthorsAndPosts(t *testing.T, env *newFeaturesEnv) {
	t.Helper()
	authorIDs := map[string]string{}
	for _, name := range []string{"Alice", "Bob"} {
		code, body := env.postJSON(t, "/authors", map[string]any{"name": name})
		wantEq(t, code, http.StatusCreated, string(body))
		var created map[string]any
		mustf(t, json.Unmarshal(body, singleMap(&created)), "decode author")
		authorIDs[name] = created["id"].(string)
	}
	base := time.Date(2025, 4, 8, 9, 0, 0, 0, time.UTC)
	for i, p := range []struct{ title, author string }{{"Alice 1", "Alice"}, {"Bob 1", "Bob"}, {"Alice 2", "Alice"}} {
		ts := base.Add(time.Duration(i) * time.Minute).Format(time.RFC3339)
		code, body := env.postJSON(t, "/posts", map[string]any{"title": p.title, "author_id": authorIDs[p.author], "created_at": ts})
		wantEq(t, code, http.StatusCreated, string(body))
		var created map[string]any
		_ = json.Unmarshal(body, singleMap(&created))
		env.postIDs = append(env.postIDs, created["id"].(string))
	}
}

// setupTestDB returns a database for the given dialect.
func setupTestDB(t *testing.T, dialect Dialect) *sql.DB { t.Helper(); return openTestDB(t, dialect) }

// createPostsTable creates the portable posts table on db.
func createPostsTable(t *testing.T, db *sql.DB) {
	t.Helper()
	execSQL(t, db, `CREATE TABLE IF NOT EXISTS posts (
		id TEXT PRIMARY KEY, title TEXT NOT NULL, body TEXT DEFAULT '', status TEXT DEFAULT 'draft',
		author_id TEXT DEFAULT '', created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP, updated_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP
	)`)
}

func createCommentsTable(t *testing.T, db *sql.DB) {
	t.Helper()
	execSQL(t, db, `CREATE TABLE IF NOT EXISTS comments (
		id TEXT PRIMARY KEY, body TEXT NOT NULL, post_id TEXT NOT NULL, author_id TEXT DEFAULT '',
		created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP, updated_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP
	)`)
}

func seedPosts(t *testing.T, db *sql.DB, posts ...map[string]string) []string {
	t.Helper()
	var ids []string
	for i, p := range posts {
		id := p["id"]
		if id == "" {
			id = fmt.Sprintf("post-%d", i+1)
		}
		status := p["status"]
		if status == "" {
			status = "draft"
		}
		mustf(t, err2(db.Exec("INSERT INTO posts (id, title, body, status, author_id) VALUES ($1, $2, $3, $4, $5)", id, p["title"], p["body"], status, p["authorId"])), "seed post %d", i)
		ids = append(ids, id)
	}
	return ids
}

var e2ePostFields = []schema.Field{
	{Name: "title", Type: schema.String}, {Name: "body", Type: schema.Text},
	{Name: "status", Type: schema.String, Default: "draft"}, {Name: "author_id", Type: schema.String},
}

var e2ePostReqFields = []schema.Field{
	{Name: "title", Type: schema.String, Required: true}, {Name: "body", Type: schema.Text},
	{Name: "status", Type: schema.String, Default: "draft"}, {Name: "author_id", Type: schema.String},
}

func setupPostsCRUD(t *testing.T, db *sql.DB, cfg entity.EntityConfig) (*App, *TestApp) {
	t.Helper()
	app := NewApp(WithDB(db))
	ent := entity.Define("posts", cfg)
	app.Registry.Register(ent)
	crud.RegisterCrudRoutes(app.Router(), crud.NewCrudHandler(ent, db), "/posts")
	ta := harnessAs(t, app, "u1")
	t.Cleanup(ta.Close)
	return app, ta
}

func decodeSingle(t *testing.T, resp *TestResponse) map[string]any {
	t.Helper()
	var out map[string]any
	mustf(t, resp.JSON(singleMap(&out)), "decode single response")
	return out
}

func queryString(t *testing.T, db *sql.DB, q string, args ...any) string {
	t.Helper()
	var s string
	mustf(t, db.QueryRow(q, args...).Scan(&s), "queryString %q", q)
	return s
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func traceMW(order *[]string, tag string) router.Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			*order = append(*order, tag+"-in")
			next.ServeHTTP(w, r)
			*order = append(*order, tag+"-out")
		})
	}
}

func TestE2E_CRUD_CreateAndGet(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		createPostsTable(t, db)
		_, ta := setupPostsCRUD(t, db, entity.EntityConfig{Table: "posts", Fields: e2ePostReqFields})
		resp := ta.Post("/posts", map[string]string{"title": "Hello World", "body": "My first post"})
		resp.AssertStatus(t, http.StatusCreated).AssertBodyContains(t, "Hello World")
		id := decodeSingle(t, resp)["id"].(string)
		wantFalse(t, id == "", "expected auto-generated ID")
		resp = ta.Get("/posts/"+id).AssertStatus(t, http.StatusOK).AssertBodyContains(t, "Hello World")
		checkAnyEq(t, decodeSingle(t, resp)["title"], "Hello World")
		checkEq(t, queryString(t, db, "SELECT title FROM posts WHERE id = $1", id), "Hello World")
	})
}

func TestE2E_CRUD_AutoGeneratedID(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		createPostsTable(t, db)
		_, ta := setupPostsCRUD(t, db, entity.EntityConfig{Table: "posts", Fields: e2ePostReqFields[:2]})
		resp := ta.Post("/posts", map[string]string{"title": "Auto ID Post", "body": "No ID sent"}).AssertStatus(t, http.StatusCreated)
		id, _ := decodeSingle(t, resp)["id"].(string)
		wantFalse(t, id == "", "expected auto-generated ID")
		checkEq(t, len(id), 36, "UUID length")
		ta.Get("/posts/"+id).AssertStatus(t, http.StatusOK).AssertBodyContains(t, "Auto ID Post")
		assertEqual(t, "db title", "Auto ID Post", queryString(t, db, "SELECT title FROM posts WHERE id = $1", id))
	})
}

func TestE2E_CRUD_SnakeCase(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		createPostsTable(t, db)
		ent := entity.Define("posts", entity.EntityConfig{Table: "posts", Fields: e2ePostReqFields[:2]})
		app := NewApp(WithDB(db))
		app.Registry.Register(ent)
		crud.RegisterCrudRoutes(app.Router(), crud.NewCrudHandler(ent, db).WithJSONCase(crud.CaseSnake), "/posts")
		ta := harnessAs(t, app, "u1")
		defer ta.Close()
		created := decodeSingle(t, ta.Post("/posts", map[string]string{"title": "Snake Case", "body": "Keys stay snake_case"}).AssertStatus(t, http.StatusCreated))
		checkMapKey(t, created, "title")
		checkMapKey(t, created, "body")
		checkNoMapKey(t, created, "createdAt")
		id := created["id"].(string)
		checkAnyEq(t, decodeSingle(t, ta.Get("/posts/"+id).AssertStatus(t, http.StatusOK))["title"], "Snake Case")
		ta.Get("/posts").AssertStatus(t, http.StatusOK)
		checkAnyEq(t, decodeSingle(t, ta.Put("/posts/"+id, map[string]string{"title": "Updated"}).AssertStatus(t, http.StatusOK))["title"], "Updated")
	})
}

func TestE2E_CRUD_List(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		createPostsTable(t, db)
		seedPosts(t, db, map[string]string{"id": "p1", "title": "Post One", "status": "published"}, map[string]string{"id": "p2", "title": "Post Two", "status": "draft"}, map[string]string{"id": "p3", "title": "Post Three", "status": "published"})
		_, ta := setupPostsCRUD(t, db, entity.EntityConfig{Table: "posts", Fields: e2ePostFields})
		resp := ta.Get("/posts").AssertStatus(t, http.StatusOK).AssertBodyContains(t, "Post One").AssertBodyContains(t, "Post Three")
		var list crud.ListResponse
		mustf(t, resp.JSON(&list), "decode list")
		checkEq(t, list.Total, 3)
		checkEq(t, len(list.Data), 3)
	})
}

func TestE2E_CRUD_Update(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		createPostsTable(t, db)
		seedPosts(t, db, map[string]string{"id": "p1", "title": "Original Title"})
		_, ta := setupPostsCRUD(t, db, entity.EntityConfig{Table: "posts", Fields: e2ePostFields})
		ta.Put("/posts/p1", map[string]string{"title": "Updated Title"}).AssertStatus(t, http.StatusOK).AssertBodyContains(t, "Updated Title")
		checkEq(t, queryString(t, db, "SELECT title FROM posts WHERE id = $1", "p1"), "Updated Title")
	})
}

func TestE2E_CRUD_Delete(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		createPostsTable(t, db)
		seedPosts(t, db, map[string]string{"id": "p1", "title": "To Delete"}, map[string]string{"id": "p2", "title": "To Keep"})
		_, ta := setupPostsCRUD(t, db, entity.EntityConfig{Table: "posts", Fields: e2ePostFields})
		ta.Delete("/posts/p1").AssertStatus(t, http.StatusNoContent)
		checkEq(t, queryInt(t, db, "SELECT COUNT(*) FROM posts WHERE id = $1", "p1"), 0)
		checkEq(t, queryInt(t, db, "SELECT COUNT(*) FROM posts WHERE id = $1", "p2"), 1)
		ta.Get("/posts/p1").AssertStatus(t, http.StatusNotFound)
	})
}

func TestE2E_CRUD_GetNotFound(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		createPostsTable(t, db)
		_, ta := setupPostsCRUD(t, db, entity.EntityConfig{Table: "posts", Fields: e2ePostFields})
		ta.Get("/posts/nonexistent").AssertStatus(t, http.StatusNotFound).AssertBodyContains(t, "not found")
	})
}

func TestE2E_Validation_CreateMissingRequired(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		createPostsTable(t, db)
		_, ta := setupPostsCRUD(t, db, entity.EntityConfig{Table: "posts", Fields: e2ePostReqFields[:2]})
		ta.Post("/posts", map[string]string{"id": "post-1"}).AssertStatus(t, http.StatusBadRequest).AssertBodyContains(t, "validation failed")
	})
}

func TestE2E_Hooks_BeforeCreate(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		createPostsTable(t, db)
		app, _ := setupPostsCRUD(t, db, entity.EntityConfig{Table: "posts", Fields: e2ePostReqFields})
		hookCalled := false
		hooks := app.HookRegistry("posts")
		hooks.RegisterHook(hook.BeforeCreate, func(context.Context, any) error { hookCalled = true; return nil })
		mustf(t, hooks.ExecuteHooks(context.Background(), hook.BeforeCreate, map[string]any{"title": "test"}), "execute hooks")
		checkTrue(t, hookCalled, "expected before-create hook to be called")
	})
}

func TestE2E_Events_EntityCreated(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		app := NewApp(WithDB(db))
		var captured event.Event
		app.Events().On(event.EntityCreated, func(_ context.Context, e event.Event) error { captured = e; return nil })
		mustf(t, app.Events().Emit(context.Background(), event.Event{Type: event.EntityCreated, Data: map[string]any{"entity": "posts", "id": "p1"}}), "emit event")
		checkEq(t, captured.Type, event.EntityCreated)
		data, ok := captured.Data.(map[string]any)
		wantTruef(t, ok, "expected map data, got %T", captured.Data)
		checkAnyEq(t, data["id"], "p1")
	})
}

func TestE2E_Plugin_RegisterAndInit(t *testing.T) {
	app := NewApp()
	var initOrder []string
	for _, name := range []string{"alpha", "beta"} {
		app.RegisterPlugin(&stubPlugin{name: name, initFn: func(*App) error { initOrder = append(initOrder, name); return nil }})
	}
	mustInit(t, app)
	checkTruef(t, slices.Equal(initOrder, []string{"alpha", "beta"}), "initOrder = %v", initOrder)
}

func TestE2E_Plugin_HasRoutes(t *testing.T) {
	app := NewApp()
	app.RegisterPlugin(&stubPlugin{name: "stats", initFn: func(a *App) error {
		a.Router().Get("/stats/health", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, map[string]string{"status": "ok"}) }))
		return nil
	}})
	mustInit(t, app)
	harnessAs(t, app, "u1").Get("/stats/health").AssertStatus(t, http.StatusOK).AssertBodyContains(t, "ok")
}

func TestE2E_MultipleEntities(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		createPostsTable(t, db)
		createCommentsTable(t, db)
		app, ta := setupPostsCRUD(t, db, entity.EntityConfig{Table: "posts", Fields: e2ePostReqFields})
		comments := entity.Define("comments", entity.EntityConfig{Table: "comments", Fields: []schema.Field{{Name: "body", Type: schema.String, Required: true}, {Name: "post_id", Type: schema.String, Required: true}, {Name: "author_id", Type: schema.String}}})
		app.Registry.Register(comments)
		crud.RegisterCrudRoutes(app.Router(), crud.NewCrudHandler(comments, db), "/comments")
		ta.Post("/posts", map[string]string{"id": "p1", "title": "My Post", "body": "Content here"}).AssertStatus(t, http.StatusCreated)
		ta.Post("/comments", map[string]string{"id": "c1", "body": "Great post!", "postId": "p1"}).AssertStatus(t, http.StatusCreated)
		ta.Get("/comments").AssertStatus(t, http.StatusOK).AssertBodyContains(t, "Great post!")
		checkEq(t, queryInt(t, db, "SELECT COUNT(*) FROM posts"), 1)
		checkEq(t, queryInt(t, db, "SELECT COUNT(*) FROM comments"), 1)
	})
}

func TestE2E_MiddlewareChain(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		createPostsTable(t, db)
		var order []string
		app, ta := setupPostsCRUD(t, db, entity.EntityConfig{Table: "posts", Fields: e2ePostReqFields})
		app.Router().Use(traceMW(&order, "mw1"))
		app.Router().Use(traceMW(&order, "mw2"))
		ta.Post("/posts", map[string]string{"id": "p1", "title": "Middleware Test"}).AssertStatus(t, http.StatusCreated)
		wantTruef(t, slices.Equal(order, []string{"mw1-in", "mw2-in", "mw2-out", "mw1-out"}), "order = %v", order)
	})
}

func TestE2E_SoftDelete(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		execSQL(t, db, `CREATE TABLE posts (
			id TEXT PRIMARY KEY, title TEXT NOT NULL, body TEXT DEFAULT '', status TEXT DEFAULT 'draft',
			author_id TEXT DEFAULT '', deleted_at TIMESTAMP DEFAULT NULL,
			created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP, updated_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP
		)`)
		_, ta := setupPostsCRUD(t, db, entity.EntityConfig{Table: "posts", Scope: &entity.ScopeConfig{SoftDelete: true}, Fields: e2ePostReqFields})
		id := decodeSingle(t, ta.Post("/posts", map[string]string{"title": "Soft Delete Me"}).AssertStatus(t, http.StatusCreated))["id"].(string)
		ta.Delete("/posts/"+id).AssertStatus(t, http.StatusNoContent)
		var deletedAt sql.NullString
		mustf(t, db.QueryRow("SELECT deleted_at FROM posts WHERE id = $1", id).Scan(&deletedAt), "query deleted_at")
		checkTrue(t, deletedAt.Valid, "expected deleted_at set")
		checkEq(t, queryInt(t, db, "SELECT COUNT(*) FROM posts WHERE id = $1", id), 1)
	})
}

func TestE2E_CustomEndpoint(t *testing.T) {
	app := NewApp()
	app.Router().Get("/health", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, map[string]string{"status": "healthy"}) }))
	harnessAs(t, app, "u1").Get("/health").AssertStatus(t, http.StatusOK).AssertJSON(t, map[string]string{"status": "healthy"})
}

func TestDebugEndpoints_DisabledByDefault(t *testing.T) {
	checkEq(t, harnessAs(t, NewApp(), "u1").Get("/.debug/stats").Status(), http.StatusNotFound)
}

func TestDebugEndpoints_EnabledViaConfig(t *testing.T) {
	app := NewApp(WithConfig(AppConfig{DebugEndpoints: true}))
	admin := debugRoleUser{roles: []string{"admin"}}
	app.Router().Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			next.ServeHTTP(w, r.WithContext(handler.SetUser(r.Context(), admin)))
		})
	})
	app.registerDebugEndpoints()
	resp := TestHarness(t, app).AsUser(admin).Get("/.debug/stats").AssertStatus(t, http.StatusOK)
	var body map[string]any
	mustf(t, resp.JSON(&body), "parse response")
	checkMapKey(t, body, "goroutines")
	checkMapKey(t, body, "memory")
}

func walkCounterCursorPages(t *testing.T, ta *TestApp) ([]any, string) {
	t.Helper()
	first := decodeCursorPage(t, ta.Get("/counters?cursor=&limit=10").Body())
	wantEq(t, len(first.Data), 10)
	seen := make([]any, 0, 25)
	for _, row := range first.Data {
		seen = append(seen, row["id"])
	}
	cursor := first.Cursor
	for hops := 0; hops < 5 && cursor != ""; hops++ {
		next := decodeCursorPage(t, ta.Get("/counters?cursor="+cursor+"&limit=10").Body())
		for _, row := range next.Data {
			seen = append(seen, row["id"])
		}
		if !next.HasMore {
			break
		}
		cursor = next.Cursor
	}
	return seen, cursor
}

func TestGap_CursorWithIntegerPK(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		execSQL(t, db, `CREATE TABLE counters (id INTEGER PRIMARY KEY, label TEXT NOT NULL)`)
		for i := 1; i <= 25; i++ {
			mustf(t, err2(db.Exec("INSERT INTO counters(id, label) VALUES ($1, $2)", i, fmt.Sprintf("c%d", i))), "seed")
		}
		app := NewApp(WithDB(db), WithoutDefaultMiddleware())
		app.Entity("counters", entity.EntityConfig{Table: "counters", Fields: []schema.Field{{Name: "id", Type: schema.Int}, {Name: "label", Type: schema.String, Required: true}}}.WithTimestamps(false))
		seen, cursor := walkCounterCursorPages(t, harnessAs(t, app, "u1"))
		wantEq(t, len(seen), 25, "cursor="+cursor)
		for i := 1; i <= 25; i++ {
			wantEq(t, fmt.Sprintf("%v", seen[i-1]), fmt.Sprintf("%d", i))
		}
	})
}

func TestGap_MultipartLargeFile_RoundTripsExactly(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		seedUploadDB(t, db)
		app, dir := uploadAppOnDB(t, db)
		content := make([]byte, 64*1024)
		for i := range content {
			content[i] = byte(i % 251)
		}
		copy(content, "\x89PNG\r\n\x1a\n")
		body, ct := buildMultipartBody(t, map[string][2]string{"avatar": {"big.bin", string(content)}}, map[string]string{"title": "large"})
		resp := harnessAs(t, app, "u1").Request(http.MethodPost, "/posts", nil).WithHeader("Content-Type", ct).WithBody(body).Execute().AssertStatus(t, http.StatusCreated)
		avatarURL, _ := decodeSingle(t, resp)["avatar"].(string)
		bs, err := readFile(dir + "/" + avatarURL)
		mustf(t, err, "read stored")
		wantTrue(t, slices.Equal(bs, content), "stored file bytes differ from uploaded content")
	})
}

func TestGap_SSE_ConcurrentSubscribersBothReceive(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		seedEventsDB(t, db)
		srv := httptest.NewServer(eventsApp(t, db).Router())
		t.Cleanup(srv.Close)
		subscribe := func() (<-chan sseEvent, context.CancelFunc) {
			ctx, cancel := context.WithCancel(context.Background())
			req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/posts/_events", nil)
			resp, err := http.DefaultClient.Do(req)
			mustf(t, err, "subscribe")
			t.Cleanup(func() { resp.Body.Close() })
			return readSSEEvents(t, ctx, bufio.NewReader(resp.Body)), cancel
		}
		s1, c1 := subscribe()
		defer c1()
		s2, c2 := subscribe()
		defer c2()
		time.Sleep(80 * time.Millisecond)
		go func() {
			_, _ = http.Post(srv.URL+"/posts", "application/json", strings.NewReader(`{"title":"fanout"}`))
		}()
		got := make(chan string, 2)
		var wg sync.WaitGroup
		for _, stream := range []<-chan sseEvent{s1, s2} {
			wg.Go(func() {
				select {
				case ev := <-stream:
					got <- ev.Data
				case <-time.After(2 * time.Second):
					got <- ""
				}
			})
		}
		wg.Wait()
		close(got)
		count := 0
		for p := range got {
			wantContains(t, p, `"title":"fanout"`)
			count++
		}
		wantEq(t, count, 2)
	})
}

func TestGap_BatchAfterFailureNoLeakedWrites(t *testing.T) {
	runBatchTest(t, func(t *testing.T, db *sql.DB, ta *TestApp) {
		mustf(t, err2(db.Exec("INSERT INTO posts(id, title) VALUES ($1, $2)", "p0", "Conflict")), "seed")
		ta.Post("/posts/_batch", map[string]any{"items": []map[string]any{
			{"title": "OK-1"}, {"title": "OK-2"}, {"title": "Conflict"}, {"title": "Should-Skip"}, {"title": "Should-Skip-2"},
		}}).AssertStatus(t, http.StatusBadRequest)
		wantEq(t, queryInt(t, db, "SELECT COUNT(*) FROM posts"), 1)
		for _, title := range []string{"OK-1", "OK-2", "Should-Skip", "Should-Skip-2"} {
			var got string
			wantErrf(t, db.QueryRow("SELECT title FROM posts WHERE title = $1", title).Scan(&got), "unexpected row %q", title)
		}
	})
}

func TestHarnessCreation(t *testing.T) {
	app := NewApp()
	ta := TestHarness(t, app)
	checkTrue(t, ta.App == app, "TestApp wraps App")
	checkFalse(t, ta.router == nil, "TestApp router non-nil")
}

func TestHarnessGetRequest(t *testing.T) {
	app := NewApp()
	app.Router().Get("/ping", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, map[string]string{"message": "pong"}) }))
	TestHarness(t, app).Get("/ping").AssertStatus(t, http.StatusOK).AssertHeader(t, "Content-Type", "application/json").AssertJSON(t, map[string]string{"message": "pong"})
}

func TestHarnessPostRequest(t *testing.T) {
	app := NewApp()
	app.Router().Post("/echo", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		writeJSON(w, body)
	}))
	TestHarness(t, app).Post("/echo", map[string]string{"hello": "world"}).AssertStatus(t, http.StatusOK).AssertJSON(t, map[string]string{"hello": "world"})
}

func TestHarnessPutRequest(t *testing.T) {
	app := NewApp()
	app.Router().Put("/items/{id}", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		body["id"] = r.PathValue("id")
		writeJSON(w, body)
	}))
	TestHarness(t, app).Put("/items/42", map[string]string{"name": "updated"}).AssertStatus(t, http.StatusOK).AssertJSON(t, map[string]string{"id": "42", "name": "updated"})
}

func TestHarnessDeleteRequest(t *testing.T) {
	app := NewApp()
	app.Router().Delete("/items/{id}", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	TestHarness(t, app).Delete("/items/42").AssertStatus(t, http.StatusNoContent)
}

func TestHarnessRequestBuilder(t *testing.T) {
	app := NewApp()
	app.Router().Get("/auth", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]string{"token": r.Header.Get("Authorization")})
	}))
	TestHarness(t, app).Request(http.MethodGet, "/auth", nil).WithHeader("Authorization", "Bearer test-token").Execute().AssertStatus(t, http.StatusOK).AssertJSON(t, map[string]string{"token": "Bearer test-token"})
}

func TestHarnessAsUser(t *testing.T) {
	app := NewApp()
	app.Router().Get("/me", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, ok := handler.GetUser(r.Context())
		if !ok {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		writeJSON(w, map[string]any{"user": user})
	}))
	ta := TestHarness(t, app)
	ta.Get("/me").AssertStatus(t, http.StatusUnauthorized)
	req := ta.Request(http.MethodGet, "/me", nil)
	req.request = req.request.WithContext(handler.SetUser(context.Background(), map[string]string{"id": "user-1"}))
	req.Execute().AssertStatus(t, http.StatusOK)
}

func TestHarnessAssertBodyContains(t *testing.T) {
	app := NewApp()
	app.Router().Get("/html", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("<h1>Hello, World!</h1>")) }))
	TestHarness(t, app).Get("/html").AssertStatus(t, http.StatusOK).AssertBodyContains(t, "Hello, World!")
}

func TestHarnessJSONDecode(t *testing.T) {
	app := NewApp()
	app.Router().Get("/data", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]any{"count": 42, "items": []string{"a", "b"}})
	}))
	resp := TestHarness(t, app).Get("/data").AssertStatus(t, http.StatusOK)
	var result map[string]any
	mustf(t, resp.JSON(&result), "decode JSON")
	checkAnyEq(t, result["count"], float64(42))
}

func TestHarnessFluentChaining(t *testing.T) {
	app := NewApp()
	app.Router().Get("/health", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, map[string]string{"status": "ok"}) }))
	TestHarness(t, app).Get("/health").AssertStatus(t, http.StatusOK).AssertJSON(t, map[string]string{"status": "ok"}).AssertHeader(t, "Content-Type", "application/json")
}

func TestPluginRegistration(t *testing.T) {
	pm := NewPluginManager()
	must(t, pm.Register(&stubPlugin{name: "logger"}))
	got, err := pm.Get("logger")
	must(t, err)
	checkEq(t, got.Name(), "logger")
}

func TestPluginDuplicateRegistration(t *testing.T) {
	pm := NewPluginManager()
	must(t, pm.Register(&stubPlugin{name: "auth"}))
	checkErr(t, pm.Register(&stubPlugin{name: "auth"}), "duplicate plugin name")
}

func TestPluginGetNotFound(t *testing.T) {
	checkErr(t, err2(NewPluginManager().Get("nonexistent")), "missing plugin")
}

func TestPluginRegisterNil(t *testing.T) {
	checkErr(t, NewPluginManager().Register(nil), "nil plugin")
}

func TestPluginInitAll(t *testing.T) {
	pm := NewPluginManager()
	var inited []string
	for _, name := range []string{"first", "second"} {
		mustOK(t, pm.Register(&stubPlugin{name: name, initFn: func(*App) error { inited = append(inited, name); return nil }}))
	}
	must(t, pm.InitAll(NewApp()))
	checkTrue(t, slices.Equal(inited, []string{"first", "second"}), "all plugins initialized")
}

func TestPluginInitError(t *testing.T) {
	pm := NewPluginManager()
	mustOK(t, pm.Register(&stubPlugin{name: "failing", initFn: func(*App) error { return errors.New("init failed") }}))
	checkErr(t, pm.InitAll(NewApp()), "failing plugin init")
}

func TestPluginHasRoutes(t *testing.T) {
	app := NewApp()
	app.RegisterPlugin(&stubPlugin{name: "custom-routes", initFn: func(a *App) error {
		a.Router().Get("/custom/hello", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			writeJSON(w, map[string]string{"message": "hello from plugin"})
		}))
		return nil
	}})
	mustInit(t, app)
	TestHarness(t, app).Get("/custom/hello").AssertStatus(t, http.StatusOK).AssertBodyContains(t, "hello from plugin")
}

func TestPluginHasTools(t *testing.T) {
	app := NewApp()
	app.RegisterPlugin(&stubPlugin{name: "custom-tools", initFn: func(a *App) error {
		return a.MCP.RegisterTool("custom_tool", "A custom tool", map[string]any{"type": "object", "properties": map[string]any{"input": map[string]any{"type": "string"}}}, func(context.Context, map[string]any) (any, error) { return map[string]string{"result": "ok"}, nil })
	}})
	mustInit(t, app)
	checkTrue(t, app.MCP.HasTool("custom_tool"), "custom_tool registered")
}

func TestPluginHasMiddleware(t *testing.T) {
	app := NewApp()
	var called bool
	app.RegisterPlugin(&stubPlugin{name: "custom-middleware", initFn: func(a *App) error {
		a.Router().Use(func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { called = true; next.ServeHTTP(w, r) })
		})
		return nil
	}})
	mustInit(t, app)
	app.Router().Get("/test", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	TestHarness(t, app).Get("/test").AssertStatus(t, http.StatusOK)
	checkTrue(t, called, "middleware plugin called")
}

func TestPluginWithApp(t *testing.T) {
	app := NewApp()
	app.RegisterPlugin(&stubPlugin{name: "via-app"})
	got, err := app.Plugins.Get("via-app")
	must(t, err)
	checkEq(t, got.Name(), "via-app")
}

func TestPluginNames(t *testing.T) {
	pm := NewPluginManager()
	mustOK(t, pm.Register(&stubPlugin{name: "alpha"}))
	mustOK(t, pm.Register(&stubPlugin{name: "beta"}))
	checkEq(t, len(pm.Names()), 2)
}

func TestIntegrationDefineEntityRegisterRoutesHTTP(t *testing.T) {
	app := NewApp()
	app.Entity("posts", entity.EntityConfig{Fields: e2ePostReqFields[:2]})
	app.Router().Get("/posts/count", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, map[string]any{"count": 0}) }))
	TestHarness(t, app).Get("/posts/count").AssertStatus(t, http.StatusOK).AssertJSON(t, map[string]any{"count": float64(0)})
	e, err := app.Registry.Get("posts")
	must(t, err)
	checkEq(t, e.GetName(), "posts")
	checkEq(t, len(e.GetFields()), 5)
}

func TestIntegrationMiddlewareChainOnRoutes(t *testing.T) {
	app := NewApp()
	var order []string
	app.Router().Use(traceMW(&order, "global"))
	api := app.Router().Group("/api", traceMW(&order, "api"))
	api.Get("/posts", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		order = append(order, "handler")
		writeJSON(w, []string{"post1", "post2"})
	}))
	TestHarness(t, app).Get("/api/posts").AssertStatus(t, http.StatusOK)
	wantTruef(t, slices.Equal(order, []string{"global-in", "api-in", "handler", "api-out", "global-out"}), "order = %v", order)
}

func TestIntegrationPluginRegistrationAndInit(t *testing.T) {
	app := NewApp()
	var initOrder []string
	names := []string{"alpha", "beta", "gamma"}
	for _, name := range names {
		app.RegisterPlugin(&stubPlugin{name: name, initFn: func(*App) error { initOrder = append(initOrder, name); return nil }})
	}
	mustInit(t, app)
	checkTruef(t, slices.Equal(initOrder, names), "initOrder = %v", initOrder)
	for _, name := range names {
		p, err := app.Plugins.Get(name)
		wantNoErrf(t, err, "plugin %q", name)
		checkEq(t, p.Name(), name)
	}
}

func TestIntegrationPluginWithRoutesAndTools(t *testing.T) {
	app := NewApp()
	app.RegisterPlugin(&stubPlugin{name: "analytics", initFn: func(a *App) error {
		a.Router().Get("/analytics/stats", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, map[string]any{"events": float64(0)}) }))
		return a.MCP.RegisterTool("analytics_track", "Track an analytics event", map[string]any{"type": "object", "properties": map[string]any{"event": map[string]any{"type": "string"}}}, func(context.Context, map[string]any) (any, error) { return map[string]string{"tracked": "ok"}, nil })
	}})
	mustInit(t, app)
	TestHarness(t, app).Get("/analytics/stats").AssertStatus(t, http.StatusOK).AssertJSON(t, map[string]any{"events": float64(0)})
	checkTrue(t, app.MCP.HasTool("analytics_track"), "analytics_track registered")
}

func TestIntegrationEventsOnCRUD(t *testing.T) {
	app := NewApp()
	var received []event.Event
	app.Events().On(event.EntityCreated, func(_ context.Context, e event.Event) error { received = append(received, e); return nil })
	must(t, app.Events().Emit(context.Background(), event.Event{Type: event.EntityCreated, Data: map[string]any{"entity": "posts", "id": "123"}}))
	wantEq(t, len(received), 1)
	checkEq(t, received[0].Type, event.EntityCreated)
}

func TestIntegrationHookRegistry(t *testing.T) {
	app := NewApp()
	var calls []string
	hooks := app.HookRegistry("posts")
	hooks.RegisterHook(hook.BeforeCreate, func(context.Context, any) error { calls = append(calls, "before-create"); return nil })
	hooks.RegisterHook(hook.AfterCreate, func(context.Context, any) error { calls = append(calls, "after-create"); return nil })
	must(t, hooks.ExecuteHooks(context.Background(), hook.BeforeCreate, map[string]any{"title": "test"}))
	must(t, hooks.ExecuteHooks(context.Background(), hook.AfterCreate, map[string]any{"title": "test"}))
	checkTruef(t, slices.Equal(calls, []string{"before-create", "after-create"}), "calls = %v", calls)
}

func TestIntegrationHandlerAdapter(t *testing.T) {
	app := NewApp()
	type in struct {
		Title string `json:"title"`
		Body  string `json:"body"`
	}
	type out struct {
		ID     string `json:"id"`
		Title  string `json:"title"`
		Status string `json:"status"`
	}
	app.Router().Post("/posts", handler.HandlerAdapter(func(_ context.Context, v in) (out, error) {
		return out{ID: "new-id", Title: v.Title, Status: "created"}, nil
	}))
	TestHarness(t, app).Post("/posts", map[string]string{"title": "Hello", "body": "World"}).AssertStatus(t, http.StatusOK).AssertJSON(t, map[string]string{"id": "new-id", "title": "Hello", "status": "created"})
}

// TestHelper_ForEachDialect_Smoke confirms the dual-dialect harness works end to end.
func TestHelper_ForEachDialect_Smoke(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		execSQL(t, db, `CREATE TABLE smoke (id TEXT PRIMARY KEY, name TEXT NOT NULL)`)
		must(t, err2(db.Exec("INSERT INTO smoke(id, name) VALUES ($1, $2)", "a", "alice")))
		wantEq(t, queryString(t, db, "SELECT name FROM smoke WHERE id = $1", "a"), "alice")
	})
}

func TestResponseCreationErrors(t *testing.T) {
	harness := TestHarness(t, NewApp(WithoutDefaultMiddleware()))
	for name, response := range map[string]*TestResponse{
		"post":    harness.Post("/x", make(chan int)),
		"builder": harness.Request(http.MethodPut, "/x", nil).WithBody(func() {}).Execute(),
	} {
		t.Run(name, func(t *testing.T) {
			wantErr(t, response.err, "request unexpectedly succeeded")
			for helper, assert := range map[string]func(testing.TB){
				"header": func(tb testing.TB) { response.AssertHeader(tb, "X-Test", "value") },
				"body":   func(tb testing.TB) { response.AssertBodyContains(tb, "value") },
			} {
				t.Run(helper, func(t *testing.T) {
					var panicked any
					failed := cov_runFail(func(tb testing.TB) { defer func() { panicked = recover() }(); assert(tb) })
					wantFalsef(t, panicked != nil || !failed, "failed=%v panic=%v", failed, panicked)
				})
			}
			t.Run("json", func(t *testing.T) {
				var decoded struct{}
				wantErrIs(t, response.JSON(&decoded), response.err)
			})
		})
	}
}

type testLifecycleBattery struct {
	name                     string
	startErr                 error
	inited, started, stopped atomic.Bool
}

func (b *testLifecycleBattery) Name() string {
	if b.name != "" {
		return b.name
	}
	return "test-lifecycle"
}
func (b *testLifecycleBattery) Init(app *App) error {
	b.inited.Store(true)
	if b.name == "" {
		app.Router().Get("/__test/battery", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if !b.started.Load() {
				http.Error(w, "not started", http.StatusServiceUnavailable)
				return
			}
			_, _ = w.Write([]byte("ready"))
		}))
	}
	return nil
}
func (b *testLifecycleBattery) OnStart(context.Context) error {
	if b.startErr != nil {
		return b.startErr
	}
	b.started.Store(true)
	return nil
}
func (b *testLifecycleBattery) OnStop(context.Context) error { b.stopped.Store(true); return nil }

func TestTestHandlerRunsBatteryLifecycleAndCleanup(t *testing.T) {
	bat := &testLifecycleBattery{}
	t.Run("subtest", func(t *testing.T) {
		app := NewApp(WithoutDefaultMiddleware())
		app.RegisterBattery(bat)
		h := TestHandler(t, app)
		wantTrue(t, bat.inited.Load() && bat.started.Load(), "battery initialized and started")
		rec := serveReq(t, h, http.MethodGet, "/__test/battery", nil)
		wantStatus(t, rec, http.StatusOK)
		wantEq(t, rec.Body.String(), "ready")
	})
	wantTrue(t, bat.stopped.Load(), "t.Cleanup invokes battery OnStop")
}

type fakeCaptureTB struct {
	testing.TB
	cleanups []func()
	fataled  bool
	errors   int
}

func (f *fakeCaptureTB) Helper()                  {}
func (f *fakeCaptureTB) Context() context.Context { return context.Background() }
func (f *fakeCaptureTB) Cleanup(fn func())        { f.cleanups = append(f.cleanups, fn) }
func (f *fakeCaptureTB) Errorf(string, ...any)    { f.errors++ }
func (f *fakeCaptureTB) Fatalf(string, ...any)    { f.fataled = true; panic("fake-fatal") }
func (f *fakeCaptureTB) runCleanups() {
	for i := len(f.cleanups) - 1; i >= 0; i-- {
		f.cleanups[i]()
	}
}

func TestTestHandlerCleansUpStartedBatteriesOnStartFailure(t *testing.T) {
	first := &testLifecycleBattery{name: "first"}
	second := &testLifecycleBattery{name: "second", startErr: errors.New("boom")}
	app := NewApp(WithoutDefaultMiddleware())
	app.RegisterBattery(first)
	app.RegisterBattery(second, "first")
	tb := &fakeCaptureTB{TB: t}
	mustPanic(t, func() { TestHandler(tb, app) })
	wantTrue(t, tb.fataled, "Fatalf on OnStart failure")
	wantTrue(t, first.started.Load(), "first started before second failed")
	tb.runCleanups()
	wantTrue(t, first.stopped.Load(), "cleanup stopped already-started first battery")
}

func TestTestAppHandlerAccessor(t *testing.T) {
	app := NewApp(WithoutDefaultMiddleware())
	app.Router().Get("/ping", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("pong")) }))
	rec := serveReq(t, TestHarness(t, app).Handler(), http.MethodGet, "/ping", nil)
	wantStatus(t, rec, http.StatusOK)
	wantEq(t, rec.Body.String(), "pong")
}

func TestTestHandlerAttachesRenderGuard(t *testing.T) {
	app := NewApp(WithoutDefaultMiddleware())
	app.Router().Get("/check-guard", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		renderdiag.Report(r.Context(), "screen", nil, "boom")
		renderdiag.ReportRetired(r.Context(), "retired")
		w.WriteHeader(http.StatusOK)
	}))
	tb := &fakeCaptureTB{TB: t}
	t.Cleanup(tb.runCleanups)
	serveReq(t, TestHandler(tb, app), http.MethodGet, "/check-guard", nil)
	wantEq(t, tb.errors, 2)
}

func TestTestHandlerMountsAPICatalog(t *testing.T) {
	app := NewApp(WithoutDefaultMiddleware(), WithConfig(AppConfig{BaseURL: "https://example.com"}), WithAPICatalog(APICatalogEntry{Anchor: "/api/custom", ServiceDesc: "/api/openapi.json", ServiceDoc: "/api", Status: "/healthz"}))
	rec := serveReq(t, TestHandler(t, app), http.MethodGet, "/.well-known/api-catalog", nil)
	wantStatus(t, rec, http.StatusOK)
	checkContains(t, rec.Header().Get("Content-Type"), "application/linkset+json")
	doc := decodeJSON[struct {
		Linkset []map[string]any `json:"linkset"`
	}](t, rec)
	wantFalsef(t, len(doc.Linkset) != 1 || doc.Linkset[0]["anchor"] != "https://example.com/api/custom", "linkset: %+v", doc.Linkset)
}

func TestTestHandlerMountsWellKnownHealthAndMCPRoutes(t *testing.T) {
	app := NewApp(WithoutDefaultMiddleware(), WithConfig(AppConfig{Name: "test-app", BaseURL: "https://example.com"}), WithMCP(),
		WithAgentSkills([]AgentSkillEntry{{Name: "hello", Description: "Say hello", URL: "https://example.com/skills/hello/SKILL.md"}}))
	h := TestHandler(t, app)
	for _, path := range []string{"/healthz", "/readyz", "/.well-known/agent-skills/index.json", "/.well-known/mcp/server-card.json", "/.well-known/mcp/catalog.json", "/.well-known/mcp.json", "/mcp/server-card"} {
		checkStatus(t, serveReq(t, h, http.MethodGet, path, nil), http.StatusOK)
	}
}

func TestTestHandlerFinalizeRoutesIdempotent(t *testing.T) {
	app := NewApp(WithoutDefaultMiddleware(), WithDB(bannerTestDB(t)), WithPublicOpenAPI(), WithMCP(), WithAPICatalog(APICatalogEntry{Anchor: "/api/custom", ServiceDesc: "/openapi.json"}))
	app.Config.DebugEndpoints = true
	app.Entity("posts", postsTitleCfg())
	wantTrue(t, app.MountLLMMDAndDebugRoutes(), "MountLLMMDAndDebugRoutes")
	h := TestHandler(t, app)
	hasAPI, hasLLMMD, err := app.finalizeRoutes()
	mustf(t, err, "second finalizeRoutes")
	wantTrue(t, hasAPI && hasLLMMD, "second finalizeRoutes flags")
	_ = TestHandler(t, app)
	counts := map[string]int{}
	for _, r := range app.router.Routes() {
		if r.Method == http.MethodGet {
			counts[r.Pattern]++
		}
	}
	for _, p := range []string{"/healthz", "/readyz", "/openapi.json", "/api/llm.md", "/.well-known/api-catalog", "/.well-known/agent-skills/index.json", "/.well-known/mcp/server-card.json"} {
		checkEq(t, counts[p], 1, p)
	}
	checkEq(t, len(app.readinessChecks()), 1)
	wantStatus(t, serveReq(t, h, http.MethodGet, "/.well-known/api-catalog", nil), http.StatusOK)
}

func TestTestHandlerFatalsOnFinalizeRoutesErrorBeforeStartingBatteries(t *testing.T) {
	bat := &testLifecycleBattery{name: "probe"}
	app := NewApp(WithoutDefaultMiddleware(), WithA2A(A2AConfig{DisableEntitySkills: true}))
	app.RegisterBattery(bat)
	tb := &fakeCaptureTB{TB: t}
	mustPanic(t, func() { TestHandler(tb, app) })
	wantTrue(t, tb.fataled, "Fatalf on finalizeRoutes error")
	wantTrue(t, bat.inited.Load(), "battery Init ran")
	wantFalse(t, bat.started.Load(), "aborted before StartAll")
	wantEq(t, len(tb.cleanups), 0)
	wantFalse(t, app.routesFinalized, "routesFinalized remains false")
}

func TestFinalizeRoutesRejectsDevMCPAndA2APathCollision(t *testing.T) {
	app := NewApp(WithoutDefaultMiddleware(), WithA2A(A2AConfig{
		Path: "/mcp", Skills: []a2a.Skill{{ID: "echo", Name: "Echo", Description: "Echo test skill", Handler: func(context.Context, a2a.TaskContext) error { return nil }}},
	}))
	app.mcpAutoMount = true
	app.mcpMountDevImplied = true
	mustPanic(t, func() { _, _, _ = app.finalizeRoutes() })
}

// AssertJSON must compare big integers accurately without float64 rounding.
func TestAssertJSONComparesBigIntegers(t *testing.T) {
	app := NewApp(WithoutDefaultMiddleware())
	app.Router().Get("/n", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":9007199254740992,"big":1e20}`))
	}))
	app.Router().Get("/odd", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":9007199254740993}`))
	}))
	ta := TestHarness(t, app)
	checkTrue(t, cov_runFail(func(tb testing.TB) { ta.Get("/odd").AssertJSON(tb, map[string]any{"id": int64(9007199254740992)}) }), "9007199254740993 != 9007199254740992")
	ta.Get("/odd").AssertJSON(t, map[string]any{"id": int64(9007199254740993)})
	checkTrue(t, cov_runFail(func(tb testing.TB) {
		ta.Get("/n").AssertJSON(tb, map[string]any{"id": int64(9007199254740993), "big": 1e20})
	}), "9007199254740992 != 9007199254740993")
	ta.Get("/n").AssertJSON(t, map[string]any{"id": int64(9007199254740992), "big": 1e20})
}

func notesPublicCfg(table string) entity.EntityConfig {
	return entity.EntityConfig{Table: table, Fields: []schema.Field{reqStr("title")}, Exposure: pubExp()}.WithTimestamps(false)
}

func entityUIBootApp(t *testing.T, db *sql.DB) *App {
	t.Helper()
	a := entityUIAuditApp(t, db, "notes", false)
	a.EntityUI(entityui.Extensions{})
	return a
}

func versionedNotesUIApp(t *testing.T, versions ...string) *App {
	t.Helper()
	db := memDB(t)
	a := newSQLApp(t, db, WithoutDefaultMiddleware())
	for _, v := range versions {
		if v == "" {
			a.Entity("notes", notesPublicCfg("notes"))
		} else {
			a.GroupEntity(a.Group(v), "notes", notesPublicCfg("notes"))
		}
	}
	mustAutoMigrate(t, db, a)
	a.EntityUI(entityui.Extensions{})
	return a
}

func mustBulkStore(t *testing.T, db *sql.DB) *sqlBulkStore {
	t.Helper()
	s, err := newSQLBulkStore(context.Background(), db)
	must(t, err)
	return s
}

func claimLease(t *testing.T, s *sqlBulkStore, id, runner string, now, until time.Time) bool {
	t.Helper()
	ok, err := s.Claim(context.Background(), id, runner, now, until)
	must(t, err)
	return ok
}

func openAPIPaths(t *testing.T, a *App) map[string]map[string]any {
	t.Helper()
	p, ok := openapi.EntityOpenAPIWithBulk(a.Registry, "t", "1", a.entityCRUDEnabled, a.entityUIMounted, a.apiPrefix()).Build()["paths"].(map[string]map[string]any)
	wantTruef(t, ok, "spec paths are %T", p)
	return p
}

func mustTrail(t *testing.T, a *App, ctx context.Context, ent, id string, limit int) []entityui.AuditEntry {
	t.Helper()
	reader := entityUIHost{a: a}.Audit()
	wantFalse(t, reader == nil, "no AuditReader")
	got, err := reader.Trail(ctx, ent, id, limit)
	mustf(t, err, "Trail")
	return got
}

func putAuditRows(t *testing.T, db *sql.DB, ent, recID string, t0 time.Time, ops ...string) {
	t.Helper()
	for i, op := range ops {
		putAuditRow(t, db, fmt.Sprintf("aud_%d", i), ent, op, recID, t0.Add(time.Duration(i)*time.Minute))
	}
}

func TestBulkResumeOnlyExpiredLeases(t *testing.T) {
	db, ctx := openTestDB(t, DialectSQLite), context.Background()
	store, now := mustBulkStore(t, db), time.Now().UTC()
	for _, s := range []struct {
		id      string
		until   any
		created time.Time
		status  string
	}{
		{"abandoned", now.Add(-2 * time.Minute), now.Add(-10 * time.Minute), entityui.BulkQueued},
		{"live", now.Add(time.Minute), now.Add(-10 * time.Minute), entityui.BulkQueued},
		{"recent-expiry", now.Add(-30 * time.Second), now.Add(-10 * time.Minute), entityui.BulkQueued},
		{"never-started", nil, now.Add(-10 * time.Minute), entityui.BulkQueued},
		{"young", now.Add(-2 * time.Minute), now, entityui.BulkQueued},
		{"finished", now.Add(-2 * time.Minute), now.Add(-10 * time.Minute), entityui.BulkDone},
	} {
		must(t, err2(store.Create(ctx, bulkStoreJob(s.id, s.id, 1), []string{"row"})))
		must(t, err2(db.Exec(`UPDATE gofastr_bulk_jobs SET enqueued = 1, lease_until = ?, created_at = ?, status = ? WHERE id = ?`, s.until, s.created, s.status, s.id)))
	}
	jobs, err := store.Unenqueued(ctx, now.Add(-time.Minute))
	must(t, err)
	ids := make([]string, len(jobs))
	for i, j := range jobs {
		ids[i] = j.ID
	}
	wantTruef(t, slices.Equal(ids, []string{"abandoned"}), "resume candidates=%v, want only abandoned", ids)
}

// recordingJobs is a JobRunner that records what it was handed.
type recordingJobs struct{ got []string }

func (r *recordingJobs) Enqueue(_ context.Context, job entityui.BulkJob) error {
	r.got = append(r.got, job.ID)
	return nil
}

func (r *recordingJobs) Principal(ctx context.Context, _ entityui.BulkJob) (context.Context, error) {
	return ctx, nil
}

// App start hands the runner the job a crash left unenqueued and drops
// a finished job past the retention window.
func TestEntityUIStartResumesAndPrunes(t *testing.T) {
	db, ctx := memDB(t), context.Background()
	s := mustBulkStore(t, db)
	for _, j := range []entityui.BulkJob{bulkStoreJob("orphan", "k1", 1), bulkStoreJob("old", "k2", 1)} {
		must(t, err2(s.Create(ctx, j, []string{"a"})))
	}
	long := time.Now().Add(-entityui.BulkRetention - time.Hour).UTC()
	wantTrue(t, claimLease(t, s, "old", "r1", long, long.Add(time.Minute)), "claim old")
	must(t, s.Finish(ctx, "old", "r1", entityui.BulkDone, long))
	must(t, err2(db.Exec(`UPDATE `+query.QuoteIdent(bulkJobsTable)+` SET created_at = $1`, long)))
	a, runner := entityUIAuditApp(t, db, "notes", false), &recordingJobs{}
	a.EntityUI(entityui.Extensions{Jobs: runner})
	must(t, a.runStartHooks())
	wantTruef(t, slices.Equal(runner.got, []string{"orphan"}), "start enqueued %v, want [orphan]", runner.got)
	wantErr(t, err2(s.Job(ctx, "old")), "start kept the finished job past retention")
	j, err := s.Job(ctx, "orphan")
	must(t, err)
	wantEq(t, j.Status, entityui.BulkQueued)
}

// EntityUI mounts the bulk bar's route beside the entity's write routes:
// a delete posted to /api/notes/_bulk removes the row and writes the
// run's summary row to the audit log under WithAuditLog's actor.
func TestEntityUIBulkRouteAudits(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		a := entityUIBootApp(t, db)
		id := createNote(t, a, "notes", context.Background(), map[string]any{"title": "first"})
		wantStatus(t, serveReq(t, a.Router(), http.MethodPost, a.entityMountPath("notes")+"/_bulk", `{"action":"delete","scope":"selected","ids":"`+id+`"}`, withJSON()), http.StatusOK)
		wantEq(t, queryInt(t, db, `SELECT COUNT(*) FROM notes`), 0)
		var actor, diff string
		mustf(t, db.QueryRow(`SELECT actor_id, diff FROM audit_log WHERE op = 'bulk'`).Scan(&actor, &diff), "bulk audit row")
		wantEq(t, actor, "alice")
		wantContains(t, diff, `"done":1`)
	})
}

// The export route serves the list's rows as CSV, beside /{id} rather
// than read as an id.
func TestEntityUIExportRoute(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		a := entityUIBootApp(t, db)
		createNote(t, a, "notes", context.Background(), map[string]any{"title": "first"})
		rec := serveReq(t, a.Router(), http.MethodGet, a.entityMountPath("notes")+"/_export.csv", nil)
		wantStatus(t, rec, http.StatusOK)
		wantTruef(t, strings.HasPrefix(rec.Header().Get("Content-Type"), "text/csv"), "Content-Type = %q", rec.Header().Get("Content-Type"))
		wantContains(t, rec.Body.String(), "first")
	})
}

// An entity registered after EntityUI still gets its bulk and export
// routes: the screens draw the bar for it, so the routes must answer.
func TestEntityUILateEntityGetsRoutes(t *testing.T) {
	db := memDB(t)
	a := entityUIBootApp(t, db)
	a.Entity("memos", notesPublicCfg("memos"))
	mustAutoMigrate(t, db, a)
	wantStatus(t, serveReq(t, a.Router(), http.MethodGet, a.entityMountPath("memos")+"/_export.csv", nil), http.StatusOK)
}

// A second EntityUI on one app panics instead of mounting the routes
// twice.
func TestEntityUISecondCallPanics(t *testing.T) {
	a := entityUIBootApp(t, memDB(t))
	mustPanicContains(t, "already called", func() { a.EntityUI(entityui.Extensions{}) })
}

// The bulk answer is JSON the bar's form reads.
func TestEntityUIBulkRouteRefusalIsJSON(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		a := entityUIBootApp(t, db)
		rec := serveReq(t, a.Router(), http.MethodPost, a.entityMountPath("notes")+"/_bulk", `{"action":"nope","scope":"page"}`, withJSON())
		wantStatus(t, rec, http.StatusForbidden)
		out := decodeJSON[struct {
			Success bool   `json:"success"`
			Code    int    `json:"code"`
			Error   string `json:"error"`
			Reason  string `json:"reason"`
		}](t, rec)
		wantFalsef(t, out.Success || out.Code != http.StatusForbidden || out.Error == "" || out.Reason == "", "unknown action = %+v", out)
	})
}

// A grouped entity's bulk and export routes mount inside its group, behind
// the group's middleware, and its screens post to the group's path. A
// route beside /api/<table> would skip a guard only the group carries.
func TestEntityUIGroupedRoutesKeepGroupGuard(t *testing.T) {
	db := memDB(t)
	a := newSQLApp(t, db, WithoutDefaultMiddleware())
	g := a.Group("/v1")
	g.Use(func(http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "group guard", http.StatusTeapot) })
	})
	a.GroupEntity(g, "notes", notesPublicCfg("notes"))
	mustAutoMigrate(t, db, a)
	a.EntityUI(entityui.Extensions{})
	ent, err := a.Registry.Get("notes")
	must(t, err)
	base, ok := (entityUIHost{a: a}).APIPath(ent)
	wantTruef(t, ok && base == "/v1/notes", "APIPath = %q, %v; want /v1/notes", base, ok)
	for _, tc := range [][2]string{{http.MethodPost, "/v1/notes/_bulk"}, {http.MethodGet, "/v1/notes/_export.csv"}} {
		checkStatus(t, serveReq(t, a.Router(), tc[0], tc[1], `{}`), http.StatusTeapot)
	}
	wantNoBulkRoutes(t, a, a.entityMountPath("notes"))
}

// The OpenAPI document lists the bulk and export routes once EntityUI
// mounted them, and not before.
func TestEntityUIRoutesInOpenAPI(t *testing.T) {
	a := entityUIAuditApp(t, memDB(t), "notes", false)
	base := a.entityMountPath("notes")
	p := openAPIPaths(t, a)
	wantFalsef(t, p[base] == nil || p[base+"/_bulk"] != nil || p[base+"/_export.csv"] != nil, "before EntityUI spec should hold %s only: %v", base, p)
	a.EntityUI(entityui.Extensions{})
	p = openAPIPaths(t, a)
	checkTruef(t, p[base+"/_bulk"]["post"] != nil, "missing POST %s/_bulk", base)
	checkTruef(t, p[base+"/_export.csv"]["get"] != nil, "missing GET %s/_export.csv", base)
}

// The EntityUI routes beside a CRUD mount name the mount's resource, so
// a scope gate reads the table from the route, not from the path.
func TestEntityUIRoutesNameTheirResource(t *testing.T) {
	a := entityUIBootApp(t, memDB(t))
	got := map[string]string{}
	a.Use(func(http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			got[r.URL.Path], _ = router.RouteResource(r.Context())
			w.WriteHeader(http.StatusNoContent)
		})
	})
	base := a.entityMountPath("notes")
	for _, rt := range [][2]string{{http.MethodPost, base + "/_bulk"}, {http.MethodGet, base + "/_export.csv"}, {http.MethodPost, base + "/_pick"}, {http.MethodPost, base + "/_batch"}} {
		serveReq(t, a.Router(), rt[0], rt[1], nil)
		checkEq(t, got[rt[1]], "notes", rt[0]+" "+rt[1])
	}
}

func bulkStoreJob(id, key string, count int) entityui.BulkJob {
	return entityui.BulkJob{ID: id, Entity: "notes", Action: "delete", Count: count, Creator: "u1", FilterHash: "h", Key: key}
}

// claimed creates a store, writes job with ids, and takes its lease for
// runner "r1".
func claimed(t *testing.T, db *sql.DB, job entityui.BulkJob, ids []string) (*sqlBulkStore, time.Time) {
	t.Helper()
	ctx, s := context.Background(), mustBulkStore(t, db)
	must(t, err2(s.Create(ctx, job, ids)))
	now := time.Now()
	wantTrue(t, claimLease(t, s, job.ID, "r1", now, now.Add(time.Minute)), "first claim")
	return s, now
}

// The snapshot store keeps a job and its ids, hands back the unsettled
// ids in confirm order, keeps an id's first outcome, and on finish keeps
// the tally on the job and drops the ids.
func TestSQLBulkStoreRoundTrip(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		ctx, ids := context.Background(), make([]string, bulkInsertBatch+3)
		for i := range ids {
			ids[i] = "r" + string(rune('a'+i%26)) + strings.Repeat("x", i/26)
		}
		s, _ := claimed(t, db, bulkStoreJob("j1", "k1", len(ids)), ids)
		mustf(t, err2(newSQLBulkStore(ctx, db)), "second ensure")
		got, err := s.Job(ctx, "j1")
		wantTruef(t, err == nil && got.Status == entityui.BulkQueued && got.Creator == "u1" && got.Count == len(ids) && got.Key == "k1", "job = %+v, %v", got, err)
		first, err := s.Pending(ctx, "j1", 2)
		wantTruef(t, err == nil && slices.Equal(first, ids[:2]), "pending = %v, %v; want %v", first, err, ids[:2])
		must(t, s.Settle(ctx, "j1", "r1", map[string]string{ids[0]: entityui.BulkRowDone, ids[1]: entityui.BulkRowSkipped}))
		must(t, s.Settle(ctx, "j1", "r1", map[string]string{ids[0]: entityui.BulkRowFailed}))
		tally, err := s.Tally(ctx, "j1")
		wantTruef(t, err == nil && len(tally) == 2 && tally[entityui.BulkRowDone] == 1 && tally[entityui.BulkRowSkipped] == 1, "tally = %v, %v", tally, err)
		rest, err := s.Pending(ctx, "j1", len(ids))
		wantTruef(t, err == nil && len(rest) == len(ids)-2 && rest[0] == ids[2], "pending after settle = %d ids, %v", len(rest), err)
		wantErr(t, s.Settle(ctx, "j1", "r1", map[string]string{ids[2]: "maybe"}), "unknown outcome settled")
		wantErr(t, s.Finish(ctx, "j1", "r1", "paused", time.Now()), "unknown status written")
		wantErr(t, s.Finish(ctx, "j1", "r1", entityui.BulkQueued, time.Now()), "Finish wrote queued")
		must(t, s.Finish(ctx, "j1", "r1", entityui.BulkDone, time.Now()))
		got, err = s.Job(ctx, "j1")
		wantTruef(t, err == nil && got.Status == entityui.BulkDone && got.Done == 1 && got.Skipped == 1 && got.Failed == 0, "finished job = %+v, %v", got, err)
		wantEq(t, queryInt(t, db, `SELECT COUNT(*) FROM `+bulkItemsTable+` WHERE job_id = 'j1'`), 0)
		wantErrIs(t, err2(s.Job(ctx, "nope")), errBulkJobUnknown)
		wantErrIs(t, s.Finish(ctx, "nope", "r1", entityui.BulkDone, time.Now()), errBulkJobUnknown)
		wantErrIs(t, s.Enqueued(ctx, "nope"), errBulkJobUnknown)
	})
}

// One runner holds a job at a time. A second runner is refused while the
// lease is live, takes it once it runs out, and the first runner can then
// neither settle nor finish. A finished job cannot be claimed.
func TestSQLBulkStoreLeaseFencesWriters(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		ctx := context.Background()
		s, now := claimed(t, db, bulkStoreJob("j1", "k1", 2), []string{"a", "b"})
		wantFalse(t, claimLease(t, s, "j1", "r2", now.Add(30*time.Second), now.Add(time.Hour)), "SECURITY: second runner took live lease")
		wantTrue(t, claimLease(t, s, "j1", "r1", now.Add(30*time.Second), now.Add(2*time.Minute)), "holder could not renew")
		wantErrIs(t, s.Settle(ctx, "j1", "r2", map[string]string{"a": entityui.BulkRowDone}), entityui.ErrBulkLeaseLost)
		later := now.Add(2 * time.Minute) // exactly the renewed lease's expiry
		wantTrue(t, claimLease(t, s, "j1", "r2", later, later.Add(time.Minute)), "expired lease not taken over")
		wantErrIs(t, s.Settle(ctx, "j1", "r1", map[string]string{"a": entityui.BulkRowDone}), entityui.ErrBulkLeaseLost)
		wantErrIs(t, s.Finish(ctx, "j1", "r1", entityui.BulkDone, later), entityui.ErrBulkLeaseLost)
		tally, _ := s.Tally(ctx, "j1")
		wantEq(t, len(tally), 0, "SECURITY: refused settles wrote tally")
		must(t, s.Finish(ctx, "j1", "r2", entityui.BulkDone, later))
		wantFalse(t, claimLease(t, s, "j1", "r3", later.Add(time.Hour), later.Add(2*time.Hour)), "finished job was claimed")
		ok, err := s.Claim(ctx, "j1", "", later, later)
		wantTrue(t, err != nil && !ok, "claim with no runner token was accepted")
	})
}

// A run key holds one queued job: creating it again answers the queued
// job and writes nothing; once that job finishes, the key is free.
func TestSQLBulkStoreRunKeyOneQueued(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		ctx := context.Background()
		s, now := claimed(t, db, bulkStoreJob("j1", "same", 1), []string{"a"})
		got, err := s.Create(ctx, bulkStoreJob("j2", "same", 1), []string{"a"})
		wantTruef(t, err == nil && got.ID == "j1", "second create = %+v, %v; want j1", got, err)
		wantErrIs(t, err2(s.Job(ctx, "j2")), errBulkJobUnknown)
		wantErr(t, err2(s.Create(ctx, bulkStoreJob("j3", "", 1), []string{"a"})), "job with no run key created")
		must(t, s.Finish(ctx, "j1", "r1", entityui.BulkDone, now))
		got, err = s.Create(ctx, bulkStoreJob("j4", "same", 1), []string{"a"})
		wantTruef(t, err == nil && got.ID == "j4", "create after finish = %+v, %v; want j4", got, err)
	})
}

// Unenqueued lists the queued jobs no Enqueued call marked, created
// before the cutoff; Prune drops finished jobs past it and keeps the rest.
func TestSQLBulkStoreResumeAndPrune(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		ctx := context.Background()
		s, now := claimed(t, db, bulkStoreJob("done", "k1", 1), []string{"a"})
		must(t, s.Finish(ctx, "done", "r1", entityui.BulkDone, now))
		for _, j := range []entityui.BulkJob{bulkStoreJob("orphan", "k2", 1), bulkStoreJob("handed", "k3", 1)} {
			must(t, err2(s.Create(ctx, j, []string{"a"})))
		}
		must(t, s.Enqueued(ctx, "handed"))
		cut := time.Now().Add(time.Minute)
		jobs, err := s.Unenqueued(ctx, cut)
		wantTruef(t, err == nil && len(jobs) == 1 && jobs[0].ID == "orphan", "Unenqueued = %+v, %v", jobs, err)
		early, _ := s.Unenqueued(ctx, now.Add(-time.Hour))
		wantEq(t, len(early), 0)
		n, err := s.Prune(ctx, now.Add(-time.Second))
		wantTruef(t, err == nil && n == 0, "Prune before finish = %d, %v", n, err)
		n, err = s.Prune(ctx, cut)
		wantTruef(t, err == nil && n == 1, "Prune = %d, %v", n, err)
		for _, id := range []string{"orphan", "handed"} {
			mustf(t, err2(s.Job(ctx, id)), "Prune dropped queued job %s", id)
		}
	})
}

// Create is all or nothing: a reused job id or a repeated record id
// leaves no partial job behind. Pending with no room returns nothing.
func TestSQLBulkStoreCreateRollsBack(t *testing.T) {
	db, ctx := memDB(t), context.Background()
	s := mustBulkStore(t, db)
	must(t, err2(s.Create(ctx, bulkStoreJob("j1", "k1", 1), []string{"a"})))
	wantErr(t, err2(s.Create(ctx, bulkStoreJob("j1", "k9", 1), []string{"b"})), "reused job id created")
	wantErr(t, err2(s.Create(ctx, bulkStoreJob("j2", "k2", 2), []string{"a", "a"})), "duplicate record id created")
	wantEq(t, queryInt(t, db, `SELECT COUNT(*) FROM `+bulkJobsTable+` WHERE id = 'j2'`), 0)
	got, err := s.Pending(ctx, "j1", 0)
	wantTruef(t, err == nil && got == nil, "Pending limit 0 = %v, %v", got, err)
}

// Every store call reports a database it cannot reach rather than
// answering as if the job were empty, settled or free.
func TestSQLBulkStoreReportsDBErrors(t *testing.T) {
	db, ctx := memDB(t), context.Background()
	s, now := mustBulkStore(t, db), time.Now()
	_ = db.Close()
	for _, err := range []error{
		err2(s.Create(ctx, bulkStoreJob("j1", "k1", 1), []string{"a"})),
		err2(s.Claim(ctx, "j1", "r1", now, now)),
		err2(s.Pending(ctx, "j1", 10)),
		s.Settle(ctx, "j1", "r1", map[string]string{"a": entityui.BulkRowDone}),
		s.Finish(ctx, "j1", "r1", entityui.BulkDone, now),
		s.Enqueued(ctx, "j1"),
		err2(s.Unenqueued(ctx, now)),
		err2(s.Prune(ctx, now)),
		err2(newSQLBulkStore(ctx, db)),
	} {
		checkErr(t, err, "store call on closed database succeeded")
	}
}

func checkUIEndpointRefusal(t *testing.T, ep entity.Endpoint, reg func(*App, entity.EntityConfig) error) {
	t.Helper()
	base := entity.EntityConfig{Fields: strFields("title")}
	withEP := base
	withEP.Endpoints = []entity.Endpoint{ep}
	// UI registered first: entity registration refused cleanly, then succeeds without colliding endpoint.
	a1 := sqlTestApp(t, memDB(t), "clean", base)
	a1.EntityUI(entityui.Extensions{})
	before1 := len(a1.router.Routes())
	wantErrContains(t, reg(a1, withEP), "EntityUI")
	wantErr(t, err2(a1.Registry.Get("notes")), "refused entity published")
	wantEq(t, len(a1.router.Routes()), before1, "refused entity left routes published")
	mustf(t, reg(a1, base), "corrected registration failed")
	// Entity registered first: EntityUI panics and leaves app.entityUI and routes untouched.
	a2 := sqlTestApp(t, memDB(t), "clean", base)
	must(t, reg(a2, withEP))
	before2 := len(a2.router.Routes())
	mustPanic(t, func() { a2.EntityUI(entityui.Extensions{}) })
	wantTrue(t, a2.entityUI == nil && len(a2.router.Routes()) == before2, "refused EntityUI left pointer or routes published")
}

func TestUIEndpointRefusalIsAtomic(t *testing.T) {
	groupReg := func(a *App, c entity.EntityConfig) (err error) {
		defer func() {
			if r := recover(); r != nil {
				err = fmt.Errorf("%v", r)
			}
		}()
		a.GroupEntity(a.Group("/v1"), "notes", c)
		return nil
	}
	regs := map[string]func(*App, entity.EntityConfig) error{
		"root":  func(a *App, c entity.EntityConfig) error { return a.TryEntity("notes", c) },
		"group": groupReg,
	}
	for _, ep := range []entity.Endpoint{
		{Method: "POST", Path: "_bulk", Handler: http.HandlerFunc(noContent)},
		{Method: "GET", Path: "_export.csv", Handler: http.HandlerFunc(noContent)},
		{Method: "POST", Path: "_pick", Handler: http.HandlerFunc(noContent)},
	} {
		for name, fn := range regs {
			t.Run(ep.Path+"/"+name, func(t *testing.T) { checkUIEndpointRefusal(t, ep, fn) })
		}
	}
}

func TestUIPageCollisionIsAtomic(t *testing.T) {
	a := newSQLApp(t, memDB(t), WithoutDefaultMiddleware())
	a.EntityUI(entityui.Extensions{})
	a.Router().Post("/notes/_bulk", http.HandlerFunc(noContent))
	before := len(a.router.Routes())
	wantErr(t, a.TryEntity("notes", entity.EntityConfig{Fields: strFields("title")}))
	wantEq(t, len(a.router.Routes()), before)
	wantErr(t, err2(a.Registry.Get("notes")), "page collision published the entity")
}

func TestUIUnownedVersionKeepsEndpoint(t *testing.T) {
	a, cfg := newSQLApp(t, memDB(t), WithoutDefaultMiddleware()), entity.EntityConfig{Fields: strFields("title")}
	a.EntityUI(entityui.Extensions{})
	a.GroupEntity(a.Group("/v1"), "notes", cfg)
	cfg.Endpoints = []entity.Endpoint{{Method: "POST", Path: "_bulk", Handler: http.HandlerFunc(noContent)}}
	a.GroupEntity(a.Group("/v2"), "notes", cfg)
	must(t, err2(a.Registry.GetVersioned("notes", "/v2")))
}

func memDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", ":memory:")
	must(t, err)
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// Queued runs keep their selection in the database, so Jobs on an app
// with none is a boot error, not a 500 on the first big selection.
func TestEntityUIJobsNeedDatabase(t *testing.T) {
	mustPanicContains(t, "needs a database", func() { NewApp(WithoutDefaultMiddleware()).EntityUI(entityui.Extensions{Jobs: &recordingJobs{}}) })
}

// With Jobs, EntityUI creates the snapshot tables; without, it creates
// none and the host offers no store.
func TestEntityUIJobsCreateSnapshotTables(t *testing.T) {
	db := memDB(t)
	a := entityUIAuditApp(t, db, "notes", false)
	wantTrue(t, (entityUIHost{a: a}).BulkStore() == nil, "a host with no store offered one")
	a.EntityUI(entityui.Extensions{Jobs: &recordingJobs{}})
	for _, table := range []string{bulkJobsTable, bulkItemsTable} {
		_ = queryInt(t, db, `SELECT COUNT(*) FROM `+table)
	}
}

// A bad extension name is a boot panic that names the framework call.
func TestEntityUIBadExtensionPanics(t *testing.T) {
	a := entityUIAuditApp(t, memDB(t), "notes", false)
	msg := fmt.Sprint(mustPanic(t, func() { a.EntityUI(entityui.Extensions{Entities: map[string]entityui.Extension{"ghost": {}}}) }))
	wantContains(t, msg, "framework: EntityUI")
	wantContains(t, msg, "ghost")
}

// An entity with CRUD turned off has no write routes, so EntityUI mounts
// no bulk or export route for it.
func TestEntityUISkipsEntityWithoutCRUD(t *testing.T) {
	a := sqlTestApp(t, memDB(t), "logs", entity.EntityConfig{Table: "logs", Fields: strFields("line"), Exposure: &entity.ExposureConfig{Public: true, CRUD: new(false)}}.WithTimestamps(false))
	a.EntityUI(entityui.Extensions{})
	logs, err := a.Registry.Get("logs")
	must(t, err)
	wantFalse(t, a.entityUIMounted(logs), "entityUIMounted reports a CRUD-off entity")
	wantNeq(t, serveReq(t, a.Router(), http.MethodGet, "/api/logs/_export.csv", nil).Code, http.StatusOK)
}

// A view mounts read routes only, so it gets no bulk or export route.
func TestEntityUISkipsReadOnlyView(t *testing.T) {
	a := newSQLApp(t, memDB(t), WithoutDefaultMiddleware())
	a.View(migrate.View{Name: "events_view", Select: "SELECT 'a' AS id", Columns: []migrate.Column{{Name: "id", Type: schema.String, PrimaryKey: true}}})
	a.EntityUI(entityui.Extensions{})
	view, err := a.Registry.Get("events_view")
	must(t, err)
	wantFalse(t, a.entityUIMounted(view), "entityUIMounted reports a read-only view")
	wantNeq(t, serveReq(t, a.Router(), http.MethodGet, "/api/events_view/_export.csv", nil).Code, http.StatusOK)
}

// With no audit log the host reads no trail and writes no bulk row.
func TestEntityUIHostWithoutAuditLog(t *testing.T) {
	h := entityUIHost{a: newSQLApp(t, memDB(t), WithoutDefaultMiddleware())}
	wantTrue(t, h.Audit() == nil, "an app with no audit log exposed an AuditReader")
	mustf(t, h.AuditEvent(context.Background(), "notes", "bulk", "", map[string]any{"done": 1}), "AuditEvent with no audit log")
}

// The trail refuses an unsafe table name, clamps a limit outside 1..200,
// and reports a diff it cannot parse instead of dropping it.
func TestAuditTrailEdges(t *testing.T) {
	db, ctx := memDB(t), context.Background()
	a := entityUIAuditApp(t, db, "notes", false)
	id := createNote(t, a, "notes", ctx, map[string]any{"title": "first"})
	wantErr(t, err2((auditTrail{db: db, table: "audit log; --"}).Trail(ctx, "notes", id, 10)), "unsafe audit table queried")
	wantEq(t, len(mustTrail(t, a, ctx, "notes", id, 0)), 1)
	must(t, err2(db.Exec(`UPDATE audit_log SET diff = 'not json' WHERE record_id = $1`, id)))
	wantErrContains(t, err2(entityUIHost{a: a}.Audit().Trail(ctx, "notes", id, 10)), "diff")
}

// TestAuditTrailKeepsBigIntegers: a diff number past 2^53 reaches the
// record's activity with its stored digits, not a rounded float64.
func TestAuditTrailKeepsBigIntegers(t *testing.T) {
	db, ctx := memDB(t), context.Background()
	a := entityUIAuditApp(t, db, "notes", false)
	id := createNote(t, a, "notes", ctx, map[string]any{"title": "first"})
	must(t, err2(db.Exec(`UPDATE audit_log SET diff = $1 WHERE record_id = $2`, `{"old":{"n":9007199254740993},"new":{"n":3}}`, id)))
	got := mustTrail(t, a, ctx, "notes", id, 10)
	wantEq(t, len(got), 1)
	wantEq(t, string(mustMarshalJSON(t, map[string]any{"old": got[0].Before, "new": got[0].After})), `{"new":{"n":3},"old":{"n":9007199254740993}}`)
}

// AppendAuditEvent writes to audit_log when no table is named, and
// refuses a detail map it cannot encode instead of writing a NULL diff.
func TestAppendAuditEventDefaultsAndRefusals(t *testing.T) {
	db, ctx := memDB(t), context.Background()
	must(t, EnsureAuditTable(db, "audit_log"))
	mustf(t, AppendAuditEvent(ctx, db, "", "notes", "bulk", "", "alice", map[string]any{"done": 1}), "default table")
	wantEq(t, queryInt(t, db, `SELECT COUNT(*) FROM audit_log WHERE op = 'bulk'`), 1)
	wantErrContains(t, AppendAuditEvent(ctx, db, "", "notes", "bulk", "", "alice", map[string]any{"bad": make(chan int)}), "marshal diff")
}

// putAuditRow writes one audit row at a fixed time, as the hooks would.
func putAuditRow(t *testing.T, db *sql.DB, id, ent, op, recordID string, at time.Time) {
	t.Helper()
	must(t, err2(db.Exec(`INSERT INTO audit_log (id, entity, op, record_id, created_at) VALUES ($1, $2, $3, $4, $5)`, id, ent, op, recordID, at.UTC())))
}

// A key reused after the first record's hard delete starts a new
// trail: the Activity tab does not show the earlier record's rows.
// The bound is the last end a later row follows, so a deleted key
// still reads its own last life.
func TestAuditTrailStartsAfterDelete(t *testing.T) {
	db, ctx := memDB(t), context.Background()
	a, t0 := entityUIAuditApp(t, db, "notes", false), time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)
	putAuditRows(t, db, "notes", "x", t0, "create", "update", "delete", "create", "update")
	got := mustTrail(t, a, ctx, "notes", "x", 10)
	wantTruef(t, len(got) == 2 && got[0].Operation == "update" && got[1].Operation == "create", "trail = %+v", got)
	// Once the second record is deleted too, its own life stays readable.
	putAuditRow(t, db, "aud_5", "notes", "delete", "x", t0.Add(5*time.Minute))
	got = mustTrail(t, a, ctx, "notes", "x", 10)
	wantTruef(t, len(got) == 3 && got[0].Operation == "delete" && got[2].Operation == "create", "trail after 2nd delete = %+v", got)
}

// On a soft-delete entity a delete is undone by restore, so the trail
// keeps the rows before it; a purge ends the record.
func TestAuditTrailSoftDeleteKeepsHistory(t *testing.T) {
	db, ctx := memDB(t), context.Background()
	cfg := notesPublicCfg("notes")
	cfg.Scope = &entity.ScopeConfig{SoftDelete: true}
	a := sqlTestApp(t, db, "notes", cfg)
	mustAutoMigrate(t, db, a)
	a.WithAuditLog(AuditConfig{})
	t0 := time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)
	putAuditRows(t, db, "notes", "x", t0, "create", "delete", "restore", "update")
	wantEq(t, len(mustTrail(t, a, ctx, "notes", "x", 10)), 4)
	putAuditRow(t, db, "aud_p", "notes", "purge", "x", t0.Add(10*time.Minute))
	putAuditRow(t, db, "aud_c", "notes", "create", "x", t0.Add(11*time.Minute))
	got := mustTrail(t, a, ctx, "notes", "x", 10)
	wantTruef(t, len(got) == 1 && got[0].Operation == "create", "trail after purge = %+v", got)
}

type paramScreen struct{ isAgenticScreen }

func (*paramScreen) SetParams(map[string]string) {}

// The entityui host answers HasScreen from the mounted uihost's screen
// router, so a list can warn when its row links lead nowhere (#503).
func TestEntityUIHostHasScreen(t *testing.T) {
	a := NewApp(WithoutDefaultMiddleware())
	_, known := (entityUIHost{a: a}).HasScreen("/orders/1")
	wantFalse(t, known, "no UI host mounted: HasScreen must answer unknown")
	site := app.NewApp("screens")
	site.RegisterScreen(app.NewScreen("/orders", &isAgenticScreen{}), nil)
	site.RegisterScreen(app.NewScreen("/orders/:id", &paramScreen{}), nil)
	a.Mount(uihost.New(site))
	for _, tc := range []struct {
		path string
		want bool
	}{{"/orders/42", true}, {"/issues/42", false}} {
		has, known := (entityUIHost{a: a}).HasScreen(tc.path)
		checkTruef(t, known && has == tc.want, "HasScreen(%s) = %v, %v", tc.path, has, known)
	}
}

// Both halves of the bridge must keep the method set entityui looks for:
// a renamed method compiles fine and silently turns the warning off.
var (
	_ entityui.ScreenHost = entityUIHost{}
	_ entityui.ScreenHost = (*uihost.UIHost)(nil)
)

// entityUIAuditApp boots one App with audit on and the entity's CRUD
// handlers mounted the way a host mounts them.
func entityUIAuditApp(t *testing.T, db *sql.DB, name string, multiTenant bool) *App {
	t.Helper()
	cfg := notesPublicCfg(name)
	if multiTenant {
		cfg.Scope = &entity.ScopeConfig{MultiTenant: true}
	}
	a := newSQLApp(t, db, WithoutDefaultMiddleware())
	a.Entity(name, cfg)
	mustAutoMigrate(t, db, a)
	a.WithAuditLog(AuditConfig{Actor: func(_ context.Context) string { return "alice" }})
	return a
}

// createNote writes one row through the entity's CRUD handler,
// in-process: the same create path the REST route drives, audit hooks
// included. Returns the new id.
func createNote(t *testing.T, a *App, name string, ctx context.Context, body map[string]any) string {
	t.Helper()
	h, err := a.CrudHandler(name)
	mustf(t, err, "crud handler")
	row, err := h.CreateOne(ctx, body)
	mustf(t, err, "create %s", name)
	s, _ := row["id"].(string)
	return s
}

// updateNote rewrites the row through the same handler's update path.
func updateNote(t *testing.T, a *App, name, id string, ctx context.Context, body map[string]any) {
	t.Helper()
	h, err := a.CrudHandler(name)
	mustf(t, err, "crud handler")
	mustf(t, err2(h.UpdateOne(ctx, id, body)), "update %s %s", name, id)
}

// TestEntityUIAuditTrail: creating and updating a record through the
// CRUD handler leaves audit rows the entityui Host's Audit().Trail
// reads back — newest first, with the actor, the operation and the
// before/after diff — on SQLite and on Postgres when it is available.
func TestEntityUIAuditTrail(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		a := entityUIAuditApp(t, db, "notes", false)
		ctx := handler.SetUser(context.Background(), struct{ ID string }{ID: "u1"})
		id := createNote(t, a, "notes", ctx, map[string]any{"title": "first"})
		updateNote(t, a, "notes", id, ctx, map[string]any{"title": "second"})
		// Coarse wall clocks can stamp both writes identically.
		must(t, err2(db.Exec("UPDATE audit_log SET created_at = $1 WHERE record_id = $2 AND op = 'create'", time.Now().UTC().Add(-time.Hour), id)))
		entries := mustTrail(t, a, ctx, "notes", id, 50)
		wantEq(t, len(entries), 2)
		wantTruef(t, entries[0].Operation == "update" && entries[1].Operation == "create", "operations newest-first, got %q then %q", entries[0].Operation, entries[1].Operation)
		wantEq(t, entries[0].Actor, "alice")
		wantFalse(t, entries[0].At.IsZero(), "created_at did not scan into entry time")
		wantAnyEq(t, entries[0].Before["title"], "first")
		wantAnyEq(t, entries[0].After["title"], "second")
		wantAnyEq(t, entries[1].After["title"], "first")
	})
}

// TestEntityUIAuditTrailTenantIsolation: a trail read under tenant A
// never returns tenant B's rows, the scope the audit writer stamped.
func TestEntityUIAuditTrailTenantIsolation(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		a := entityUIAuditApp(t, db, "tnotes", true)
		ids := map[string]string{}
		for _, tn := range []string{"A", "B"} {
			ctx := tenant.SetTenantID(handler.SetUser(context.Background(), struct{ ID string }{ID: "u-" + tn}), tn)
			ids[tn] = createNote(t, a, "tnotes", ctx, map[string]any{"title": "note " + tn})
		}
		ctxA := tenant.SetTenantID(context.Background(), "A")
		wantEq(t, len(mustTrail(t, a, ctxA, "tnotes", ids["B"], 50)), 0, "SECURITY: tenant A trail returned tenant B rows")
		wantEq(t, len(mustTrail(t, a, ctxA, "tnotes", ids["A"], 50)), 1)
	})
}

// An entity registered after EntityUI gets the checks EntityUI ran on the
// ones before it: an input naming no kind, or a view with no where and no
// filter, panics at App.Entity and names the entity, in a group too.
func TestEntityUILateEntityIsChecked(t *testing.T) {
	memo := func(d *entity.DisplayConfig) entity.EntityConfig {
		return entity.EntityConfig{Table: "memos", Fields: []schema.Field{{Name: "title", Type: schema.String}, {Name: "done", Type: schema.Bool}}, Exposure: &entity.ExposureConfig{Public: true}, Display: d}.WithTimestamps(false)
	}
	bad := map[string]*entity.DisplayConfig{"unknown kind": {Fields: map[string]entity.FieldDisplay{"title": {Input: "typo"}}}, "unfiltered view": {Views: []entity.ListView{{Key: "open"}}}}
	for name, d := range bad {
		for _, fn := range []func(*App, entity.EntityConfig){
			func(a *App, c entity.EntityConfig) { a.Entity("memos", c) },
			func(a *App, c entity.EntityConfig) { a.GroupEntity(a.Group("/v2"), "memos", c) },
		} {
			a := entityUIBootApp(t, memDB(t))
			checkContains(t, fmt.Sprint(mustPanic(t, func() { fn(a, memo(d)) })), `"memos"`, name)
			checkErrf(t, err2(a.Registry.Get("memos")), "%s: refused entity registered", name)
		}
	}
	entityUIBootApp(t, memDB(t)).Entity("memos", memo(&entity.DisplayConfig{Fields: map[string]entity.FieldDisplay{"title": {Input: "markdown"}}, Views: []entity.ListView{{Key: "open", Where: "done = false"}}}))
}

// serve answers the status a request to path gets.
func serve(app *App, method, path string) int {
	rec := httptest.NewRecorder()
	app.Router().ServeHTTP(rec, httptest.NewRequest(method, path, strings.NewReader(`{"action":"delete","scope":"page","page":"x"}`)))
	return rec.Code
}

func wantNoBulkRoutes(t *testing.T, a *App, base string) {
	t.Helper()
	for _, tc := range [][2]string{{http.MethodPost, base + "/_bulk"}, {http.MethodGet, base + "/_export.csv"}} {
		code := serve(a, tc[0], tc[1])
		checkTruef(t, code == http.StatusNotFound || code == http.StatusMethodNotAllowed, "SECURITY: %s %s = %d", tc[0], tc[1], code)
	}
}

// The entity screens and their bulk handlers resolve an entity by name.
// A version that name does not resolve to must not get bulk and export
// routes: they would run another version's handler, hooks and access
// rules under this version's path and middleware.
func TestEntityUIVersionNotNamedGetsNoRoutes(t *testing.T) {
	a := versionedNotesUIApp(t, "", "/v1")
	wantNoBulkRoutes(t, a, "/v1/notes")
	checkEq(t, serve(a, http.MethodGet, a.entityMountPath("notes")+"/_export.csv"), http.StatusOK)
	v1, err := a.Registry.GetVersioned("notes", "/v1")
	must(t, err)
	checkFalse(t, a.entityUIMounted(v1), "entityUIMounted reports the /v1 version the screens do not draw")
}

// Two versions and no unversioned one: the name is ambiguous, so neither
// version gets routes, and the OpenAPI document lists none.
func TestEntityUIAmbiguousVersionsGetNoRoutes(t *testing.T) {
	a := versionedNotesUIApp(t, "/v1", "/v2")
	wantNoBulkRoutes(t, a, "/v1/notes")
	wantNoBulkRoutes(t, a, "/v2/notes")
	for p := range openAPIPaths(t, a) {
		checkFalsef(t, strings.HasSuffix(p, "/_bulk") || strings.HasSuffix(p, "/_export.csv"), "spec lists %s for an ambiguous entity", p)
	}
}

// A sole version owns the name and keeps its routes until a later
// registration takes the name over: then its routes stop answering.
func TestEntityUIVersionLosesRoutesToLaterOwner(t *testing.T) {
	a := versionedNotesUIApp(t, "/v1")
	wantEq(t, serve(a, http.MethodGet, "/v1/notes/_export.csv"), http.StatusOK)
	a.Entity("notes", notesPublicCfg("notes"))
	wantNoBulkRoutes(t, a, "/v1/notes")
	checkEq(t, serve(a, http.MethodGet, a.entityMountPath("notes")+"/_export.csv"), http.StatusOK)
}

func mustOK(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

type sharedPost struct {
	db        *sql.DB
	id, title string
	views     *atomic.Int64
}

func (p *sharedPost) SetParams(m map[string]string) { p.id = m["id"] }

func (p *sharedPost) Load(ctx context.Context) error {
	p.views.Add(1)
	if err := p.db.QueryRowContext(ctx, "SELECT title FROM posts WHERE id = ?", p.id).Scan(&p.title); err != nil {
		return app.ErrNotFound
	}
	app.TagPage(ctx, "posts:"+p.id)
	return nil
}

func (p *sharedPost) Render() render.HTML {
	return render.HTML("<article><h1>[" + p.title + "]</h1></article>")
}

type sharedList struct {
	db     *sql.DB
	titles []string
}

func (p *sharedList) Load(ctx context.Context) error {
	rows, err := p.db.QueryContext(ctx, "SELECT title FROM posts ORDER BY id")
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var t string
		if err := rows.Scan(&t); err != nil {
			return err
		}
		p.titles = append(p.titles, t)
	}
	return rows.Err()
}

func (p *sharedList) Render() render.HTML {
	return render.HTML("<ul><li>[" + strings.Join(p.titles, "]</li><li>[") + "]</li></ul>")
}

// sharedFromContext takes everything it needs from its context.
type sharedFromContext struct{ text string }

func (p *sharedFromContext) Load(ctx context.Context) error {
	db, ok := DBFromContext(ctx)
	if !ok {
		return errors.New("no DB on context")
	}
	var title string
	if err := db.QueryRowContext(ctx, "SELECT title FROM posts WHERE id = 'p1'").Scan(&title); err != nil {
		return err
	}
	_, user := handler.GetUser(ctx)
	p.text = fmt.Sprintf("[%s] flag=%v region=%v user=%v", title, featureflag.Bool(ctx, "banner"), ctx.Value(regionKey{}), user)
	return nil
}

func (p *sharedFromContext) Render() render.HTML { return render.HTML("<main>" + p.text + "</main>") }

type regionKey struct{}

// sharedCount renders one number as [vN].
type sharedCount struct {
	db    *sql.DB
	query string
	n     int
}

func (p *sharedCount) Load(ctx context.Context) error {
	return p.db.QueryRowContext(ctx, p.query).Scan(&p.n)
}

func (p *sharedCount) Render() render.HTML {
	return render.HTML(fmt.Sprintf("<main>[v%d]</main>", p.n))
}

type sharedSite struct {
	app   *App
	host  *uihost.UIHost
	url   string
	loads atomic.Int64 // renders of the post screen
}

func sharedDSN(t *testing.T) string {
	t.Helper()
	dsn := "file:" + filepath.Join(t.TempDir(), "p.db") + "?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, q := range []string{
		`CREATE TABLE posts (id TEXT PRIMARY KEY, title TEXT NOT NULL, created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP, updated_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP)`,
		`INSERT INTO posts (id, title) VALUES ('p1', 'v0'), ('p2', 'other')`,
		`CREATE TABLE replies (id TEXT PRIMARY KEY, post_id TEXT REFERENCES posts(id) ON DELETE CASCADE, parent_id TEXT REFERENCES replies(id) ON DELETE CASCADE)`,
		`INSERT INTO replies VALUES ('r1', 'p1', NULL), ('r2', NULL, 'r1'), ('r3', 'p2', NULL)`,
		`CREATE TABLE marks (id TEXT PRIMARY KEY, reply_id TEXT REFERENCES replies(id) ON DELETE SET NULL)`,
		`INSERT INTO marks VALUES ('m1', 'r2'), ('m2', 'r3')`,
		`CREATE TABLE notes (id TEXT PRIMARY KEY, user_id TEXT NOT NULL, title TEXT)`,
		`INSERT INTO notes VALUES ('n1', 'ana', 'one'), ('n2', 'bo', 'two')`,
		`CREATE TABLE topics (id TEXT PRIMARY KEY, title TEXT, deleted_at TIMESTAMP)`,
		`INSERT INTO topics VALUES ('live', 'a', NULL), ('trashed', 'b', '2026-01-02T03:04:05.000000Z')`,
		`CREATE TABLE pins (id TEXT PRIMARY KEY, topic_id TEXT REFERENCES topics(id) ON DELETE CASCADE)`,
		`INSERT INTO pins VALUES ('i1', 'live'), ('i2', 'trashed')`,
		`CREATE TABLE tabs (id TEXT PRIMARY KEY, topic_id TEXT REFERENCES topics(id) ON DELETE SET NULL)`,
		`INSERT INTO tabs VALUES ('b1', 'live'), ('b2', 'trashed')`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	return dsn
}

func newSharedSite(t *testing.T, dsn string, fo fanout.Fanout, opts ...uihost.Option) *sharedSite {
	t.Helper()
	return newSharedSiteWith(t, dsn, fo, func(*App) {}, opts...)
}

// newSharedSiteWith runs early on the app before anything is mounted.
func newSharedSiteWith(t *testing.T, dsn string, fo fanout.Fanout, early func(*App), opts ...uihost.Option) *sharedSite {
	t.Helper()
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	appOpts := []AppOption{WithDB(db), WithSecret("shared-pages-secret-shared-pages-0123456789")}
	if fo != nil {
		appOpts = append(appOpts, WithFanout(fo))
	}
	s := &sharedSite{app: NewApp(appOpts...)}
	early(s.app)
	s.app.Use(middleware.CSRF(middleware.CSRFConfig{SecretKey: []byte("0123456789abcdef0123456789abcdef"), Skip: func(r *http.Request) bool {
		return strings.HasPrefix(r.URL.Path, "/posts")
	}}))
	s.app.Registry.Register(Define("posts", EntityConfig{Table: "posts", Exposure: &entity.ExposureConfig{Public: true}, Fields: []schema.Field{{Name: "title", Type: schema.String, Required: true}}}))
	plain := func(name string, scope *entity.ScopeConfig, fields []schema.Field, relations ...entity.Relation) {
		s.app.Registry.Register(Define(name, EntityConfig{Table: name, Exposure: &entity.ExposureConfig{Public: true}, Scope: scope, Fields: fields, Relations: relations}.WithTimestamps(false)))
	}
	text := func(name string) schema.Field { return schema.Field{Name: name, Type: schema.String} }
	plain("replies", nil, []schema.Field{text("post_id"), text("parent_id")},
		entity.BelongsTo("post", "posts", "post_id").OnDeleteCascade(), entity.BelongsTo("parent", "replies", "parent_id").OnDeleteCascade())
	plain("marks", nil, []schema.Field{text("reply_id")}, entity.BelongsTo("reply", "replies", "reply_id").OnDeleteAction(entity.OnDeleteSetNull))
	plain("notes", &entity.ScopeConfig{OwnerField: "user_id"}, []schema.Field{text("user_id"), text("title")})
	plain("topics", &entity.ScopeConfig{SoftDelete: true}, []schema.Field{text("title")})
	plain("pins", nil, []schema.Field{text("topic_id")}, entity.BelongsTo("topic", "topics", "topic_id").OnDeleteCascade())
	plain("tabs", nil, []schema.Field{text("topic_id")}, entity.BelongsTo("topic", "topics", "topic_id").OnDeleteAction(entity.OnDeleteSetNull))
	RegisterCrudRoutes(s.app.Router(), s.crud(t, "posts"), "/posts")
	site := app.NewApp("shared")
	for path, count := range map[string][2]string{
		"/count/replies": {"replies", "SELECT count(*) FROM replies"},
		"/count/marks":   {"marks", "SELECT count(reply_id) FROM marks"},
		"/count/notes":   {"notes", "SELECT count(*) FROM notes"},
		"/count/pins":    {"pins", "SELECT count(*) FROM pins"},
		"/count/tabs":    {"tabs", "SELECT count(topic_id) FROM tabs"},
	} {
		site.Register(path, &sharedCount{db: db, query: count[1]}, nil, app.Shared(app.SharedPage{Entities: []string{count[0]}}))
	}
	site.Register("/blog/:id", &sharedPost{db: db, views: &s.loads}, nil, app.Shared(app.SharedPage{Entities: []string{"posts"}}))
	site.Register("/blog", &sharedList{db: db}, nil, app.Shared(app.SharedPage{Entities: []string{"posts"}, Query: []string{"page"}}))
	s.host = uihost.New(site, opts...)
	s.app.Mount(s.host)
	srv := httptest.NewServer(s.app.Router())
	t.Cleanup(srv.Close)
	s.url = srv.URL
	return s
}

func (s *sharedSite) crud(t *testing.T, name string) *CrudHandler {
	t.Helper()
	ch, err := s.app.CrudHandler(name)
	if err != nil {
		t.Fatal(err)
	}
	return ch
}

func fetch(t *testing.T, url string, header ...string) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	resp, err := http.DefaultTransport.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp, string(body)
}

func (s *sharedSite) save(t *testing.T, id, title string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPut, s.url+"/posts/"+id, strings.NewReader(fmt.Sprintf(`{"title":%q}`, title)))
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if body, _ := io.ReadAll(resp.Body); resp.StatusCode != http.StatusOK {
		t.Fatalf("save: %d %s", resp.StatusCode, body)
	}
}

// version returns the number in the first [vN] of a page.
func version(body string) int {
	_, rest, _ := strings.Cut(body, "[v")
	digits, _, _ := strings.Cut(rest, "]")
	n, err := strconv.Atoi(digits)
	if err != nil {
		return -1
	}
	return n
}

func (s *sharedSite) show(t *testing.T, paths []string, n int) {
	t.Helper()
	for _, path := range paths {
		if _, body := fetch(t, s.url+path); version(body) != n {
			t.Fatalf("%s after save %d shows v%d", path, n, version(body))
		}
	}
}

func (s *sharedSite) showsWithin(t *testing.T, path string, n int, within time.Duration) {
	t.Helper()
	for deadline := time.Now().Add(within); ; time.Sleep(time.Millisecond) {
		if _, body := fetch(t, s.url+path); version(body) == n {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s still does not show v%d", path, n)
		}
	}
}

func TestSharedPageIsStaleForNobodyAfterASave(t *testing.T) {
	s := newSharedSite(t, sharedDSN(t), nil)
	paths := []string{"/blog/p1", "/blog"}
	var saved, reads, stale atomic.Int64
	var done atomic.Bool
	var wg sync.WaitGroup
	for i := range 4 {
		wg.Go(func() {
			for !done.Load() {
				answered := saved.Load()
				_, body := fetch(t, s.url+paths[i%2])
				reads.Add(1)
				if int64(version(body)) < answered {
					stale.Add(1)
				}
			}
		})
	}
	const saves = 200
	for n := 1; n <= saves; n++ {
		s.save(t, "p1", "v"+strconv.Itoa(n))
		saved.Store(int64(n))
		s.show(t, paths, n)
	}
	done.Store(true)
	wg.Wait()
	if stale.Load() > 0 {
		t.Errorf("%d of %d concurrent reads were older than a save already answered", stale.Load(), reads.Load())
	}
	if reads.Load() < saves {
		t.Errorf("only %d concurrent reads: the test raced nothing", reads.Load())
	}
}

func TestSharedPageIsKeptUntilItsOwnRecordChanges(t *testing.T) {
	s := newSharedSite(t, sharedDSN(t), nil)
	fetch(t, s.url+"/blog/p1")
	fetch(t, s.url+"/blog/p1?utm_source=mail")
	if n := s.loads.Load(); n != 1 {
		t.Fatalf("two visits rendered the page %d times", n)
	}
	s.save(t, "p2", "changed")
	fetch(t, s.url+"/blog/p1")
	if n := s.loads.Load(); n != 1 {
		t.Errorf("a save to another post rendered the page again (%d renders)", n)
	}
	if err := s.host.BustPages(context.Background(), "posts"); err != nil {
		t.Fatal(err)
	}
	fetch(t, s.url+"/blog/p1")
	if n := s.loads.Load(); n != 2 {
		t.Errorf("BustPages(posts) left a record page in place (%d renders)", n)
	}
	if err := s.host.BustPages(context.Background(), "post"); err == nil {
		t.Error("BustPages took a name no screen lists")
	}
}

func TestSharedPageBustWaitsForTheCommit(t *testing.T) {
	s := newSharedSite(t, sharedDSN(t), nil)
	fetch(t, s.url+"/blog/p1")
	boom := fmt.Errorf("boom")
	err := s.app.InTx(context.Background(), func(ctx context.Context, _ *sql.Tx) error {
		if err := s.host.BustPages(ctx, "posts:p1"); err != nil {
			t.Error(err)
		}
		return boom
	})
	if err == nil {
		t.Fatal("the transaction did not roll back")
	}
	fetch(t, s.url+"/blog/p1")
	if n := s.loads.Load(); n != 1 {
		t.Errorf("a rolled back transaction dropped the page (%d renders)", n)
	}
}

func TestSharedPageOutlivesARolledBackSavepoint(t *testing.T) {
	s := newSharedSite(t, sharedDSN(t), nil)
	fetch(t, s.url+"/blog/p1")
	fetch(t, s.url+"/blog/p2")
	posts := s.crud(t, "posts")
	inTx := func(p1Fails bool, p2 string) {
		t.Helper()
		if err := s.app.InTx(context.Background(), func(ctx context.Context, tx *sql.Tx) error {
			err := fdb.InSavepoint(ctx, tx, func(ctx context.Context, _ *sql.Tx) error {
				if _, err := posts.UpdateOne(ctx, "p1", map[string]any{"title": "v1"}); err != nil {
					t.Error(err)
				}
				if p1Fails {
					return errors.New("boom")
				}
				return nil
			})
			if (err != nil) != p1Fails {
				t.Errorf("savepoint: %v", err)
			}
			_, err = posts.UpdateOne(ctx, "p2", map[string]any{"title": p2})
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	inTx(true, "v2")
	s.show(t, []string{"/blog/p1"}, 0)
	s.show(t, []string{"/blog/p2"}, 2)
	if n := s.loads.Load(); n != 3 {
		t.Errorf("%d renders, want one more for p2 and none for p1, whose write was rolled back", n)
	}
	inTx(false, "v3")
	s.show(t, []string{"/blog/p1"}, 1)
	s.show(t, []string{"/blog/p2"}, 3)
}

// A write in a transaction with no commit queue could not drop the page once it commits.
func TestSharedPageRefusesAWriteItCannotFollow(t *testing.T) {
	s := newSharedSite(t, sharedDSN(t), nil)
	posts := s.crud(t, "posts")
	all := func() *crud.TypedQuery[map[string]any] { return crud.NewTypedQuery[map[string]any](posts) }
	for name, write := range map[string]func(ctx context.Context) error{
		"create": func(ctx context.Context) error {
			_, err := posts.CreateOne(ctx, map[string]any{"title": "new"})
			return err
		},
		"update": func(ctx context.Context) error {
			_, err := posts.UpdateOne(ctx, "p1", map[string]any{"title": "new"})
			return err
		},
		"delete": func(ctx context.Context) error { return posts.DeleteOne(ctx, "p1") },
		"update all": func(ctx context.Context) error {
			_, err := all().UpdateAll(ctx, map[string]any{"title": "new"})
			return err
		},
		"delete all": func(ctx context.Context) error { _, err := all().DeleteAll(ctx); return err },
		"handler bound to the transaction": func(ctx context.Context) error {
			tx, _ := fdb.TxFromContext(ctx)
			bound := *posts
			bound.DB = tx
			_, err := bound.UpdateOne(context.Background(), "p1", map[string]any{"title": "new"})
			return err
		},
		"parent of a listed child": func(ctx context.Context) error {
			_, err := crud.NewTypedQuery[map[string]any](s.crud(t, "replies")).DeleteAll(ctx)
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			tx, err := s.app.DB.BeginTx(context.Background(), nil)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback() }()
			if err := write(fdb.WithTx(context.Background(), tx)); !errors.Is(err, uihost.ErrBustNeedsCommitQueue) {
				t.Errorf("err = %v, want ErrBustNeedsCommitQueue", err)
			}
			var titles, replies int
			if err := tx.QueryRow(`SELECT (SELECT count(*) FROM posts WHERE title IN ('v0', 'other')), (SELECT count(*) FROM replies)`).Scan(&titles, &replies); err != nil || titles != 2 || replies != 3 {
				t.Errorf("the refused write left %d of 2 posts and %d of 3 replies (%v)", titles, replies, err)
			}
		})
	}

	free := NewApp(WithDB(s.app.DB), WithSecret("shared-pages-secret-shared-pages-0123456789"))
	free.Registry.Register(Define("posts", EntityConfig{Table: "posts", Exposure: &entity.ExposureConfig{Public: true}, Fields: []schema.Field{{Name: "title", Type: schema.String}}}))
	ch, err := free.CrudHandler("posts")
	if err != nil {
		t.Fatal(err)
	}
	// With no commit queue the write's event comes from a goroutine that reads
	// the database after the transaction ends, here while the test deletes the
	// database's directory. Nothing listens for the event.
	ch.Events = nil
	tx, err := s.app.DB.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := ch.UpdateOne(fdb.WithTx(context.Background(), tx), "p1", map[string]any{"title": "new"}); err != nil {
		t.Errorf("an app with no shared page refuses the write: %v", err)
	}
}

func eraseAna(t *testing.T, s *sharedSite) error {
	if _, err := s.app.EraseUserData(t.Context(), "ana", WithEraseDryRun()); err != nil {
		return err
	}
	before := s.loads.Load()
	if fetch(t, s.url+"/blog/p1"); s.loads.Load() != before {
		t.Error("a dry run dropped the pages")
	}
	_, err := s.app.EraseUserData(t.Context(), "ana")
	return err
}

func importOverEmptyPages(t *testing.T, s *sharedSite) error {
	dir := t.TempDir()
	if err := s.app.ExportData(t.Context(), dir); err != nil {
		return err
	}
	for _, table := range []string{"marks", "replies", "posts", "notes", "tabs", "pins", "topics"} {
		if _, err := s.app.DB.Exec("DELETE FROM " + table); err != nil {
			return err
		}
	}
	if err := s.host.BustAllPages(t.Context()); err != nil {
		return err
	}
	s.show(t, []string{"/blog"}, -1)
	s.show(t, []string{"/count/replies", "/count/notes"}, 0)
	return s.app.ImportData(t.Context(), dir)
}

func TestSharedPagesFollowEveryKindOfWrite(t *testing.T) {
	ctx := context.Background()
	for name, tc := range map[string]struct {
		write func(t *testing.T, s *sharedSite) error
		shows map[string]int
	}{
		"update all": {func(t *testing.T, s *sharedSite) error {
			n, err := crud.NewTypedQuery[map[string]any](s.crud(t, "posts")).Where(entity.NewStringColumn("id").Eq("p1")).UpdateAll(ctx, map[string]any{"title": "v5"})
			if n != 1 {
				t.Errorf("UpdateAll = %d", n)
			}
			return err
		}, map[string]int{"/blog/p1": 5, "/blog": 5}},
		"delete all": {func(t *testing.T, s *sharedSite) error {
			_, err := crud.NewTypedQuery[map[string]any](s.crud(t, "posts")).DeleteAll(ctx)
			return err
		}, map[string]int{"/blog": -1, "/count/replies": 0, "/count/marks": 0}},
		"delete, with what the database deletes and unlinks": {func(t *testing.T, s *sharedSite) error {
			return s.crud(t, "posts").DeleteOne(ctx, "p1")
		}, map[string]int{"/count/replies": 1, "/count/marks": 1}},
		"copy delete": {func(t *testing.T, s *sharedSite) error {
			return s.crud(t, "posts").Copy().Delete(ctx, "p1")
		}, map[string]int{"/count/replies": 1, "/count/marks": 1}},
		"copy delete of a parent with soft delete": {func(t *testing.T, s *sharedSite) error {
			return s.crud(t, "topics").Copy().Delete(ctx, "live")
		}, map[string]int{"/count/pins": 1, "/count/tabs": 1}},
		"purge": {func(t *testing.T, s *sharedSite) error {
			return s.crud(t, "topics").PurgeOne(ctx, "trashed")
		}, map[string]int{"/count/pins": 1, "/count/tabs": 1}},
		"copy put": {func(t *testing.T, s *sharedSite) error {
			_, err := s.crud(t, "posts").Copy().Put(ctx, map[string]any{"id": "p1", "title": "v6"})
			return err
		}, map[string]int{"/blog/p1": 6}},
		"erase":  {eraseAna, map[string]int{"/count/notes": 1}},
		"import": {importOverEmptyPages, map[string]int{"/blog": 0, "/count/replies": 3, "/count/notes": 2}},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSharedSite(t, sharedDSN(t), nil)
			for _, path := range []string{"/blog", "/blog/p1", "/count/replies", "/count/marks", "/count/notes", "/count/pins", "/count/tabs"} {
				fetch(t, s.url+path)
			}
			if err := tc.write(t, s); err != nil {
				t.Fatal(err)
			}
			for path, n := range tc.shows {
				s.show(t, []string{path}, n)
			}
		})
	}
}

func TestSharedScreenAddedAfterMountIsDropped(t *testing.T) {
	db, err := sql.Open("sqlite", sharedDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	a := NewApp(WithDB(db), WithSecret("shared-pages-secret-shared-pages-0123456789"))
	a.Registry.Register(Define("posts", EntityConfig{Table: "posts", Exposure: &entity.ExposureConfig{Public: true}, Fields: []schema.Field{{Name: "title", Type: schema.String}}}))
	site := app.NewApp("late")
	a.Mount(uihost.New(site))
	site.Register("/blog", &sharedList{db: db}, nil, app.Shared(app.SharedPage{Entities: []string{"posts"}}))
	srv := httptest.NewServer(TestHandler(t, a))
	t.Cleanup(srv.Close)
	s := &sharedSite{app: a, url: srv.URL}
	s.show(t, []string{"/blog"}, 0)
	if _, err := s.crud(t, "posts").UpdateOne(context.Background(), "p1", map[string]any{"title": "v1"}); err != nil {
		t.Fatal(err)
	}
	s.show(t, []string{"/blog"}, 1)
}

func TestSharedPagesHearTheLastWriteOfAShutdown(t *testing.T) {
	dsn, fo := sharedDSN(t), fanout.NewInProcess()
	var last func() error
	writer := newSharedSiteWith(t, dsn, fo, func(a *App) { a.OnStop(func() error { return last() }) })
	reader := newSharedSite(t, dsn, fo)
	last = func() error {
		_, err := writer.crud(t, "posts").UpdateOne(context.Background(), "p1", map[string]any{"title": "v1"})
		return err
	}
	fetch(t, reader.url+"/blog/p1")
	if err := writer.app.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	reader.showsWithin(t, "/blog/p1", 1, 5*time.Second)
}

func TestSharedPageHoldsNothingOfAVisitor(t *testing.T) {
	s := newSharedSite(t, sharedDSN(t), nil)
	first, one := fetch(t, s.url+"/blog/p1", "Cookie", "session=ana; __Host-gofastr-session=x", "Authorization", "Bearer ana", "X-Forwarded-For", "10.9.8.7")
	second, two := fetch(t, s.url+"/blog/p1")
	if one != two {
		t.Error("two visitors got different bytes")
	}
	for _, resp := range []*http.Response{first, second} {
		if c := resp.Header.Values("Set-Cookie"); len(c) > 0 {
			t.Errorf("the page set %q", c)
		}
	}
	if strings.Contains(one, "csrf-token") || !strings.Contains(one, `<meta name="gofastr-sse" content="">`) || strings.Contains(one, "ana") {
		t.Error("the page holds a token, a stream address or the first visitor's credentials")
	}
	if !strings.Contains(first.Header.Get("Content-Security-Policy"), "'sha256-") || first.Header.Get("Content-Security-Policy") != second.Header.Get("Content-Security-Policy") {
		t.Errorf("CSP %q then %q", first.Header.Get("Content-Security-Policy"), second.Header.Get("Content-Security-Policy"))
	}
	again, body := fetch(t, s.url+"/blog/p1", "If-None-Match", first.Header.Get("ETag"))
	if again.StatusCode != http.StatusNotModified || body != "" {
		t.Errorf("If-None-Match got %d with %d bytes", again.StatusCode, len(body))
	}
	if cc := first.Header.Get("Cache-Control"); cc != "private, no-cache" {
		t.Errorf("without a CDN Cache-Control = %q", cc)
	}
	if missing, _ := fetch(t, s.url+"/blog/none"); missing.StatusCode != 404 || missing.Header.Get("ETag") != "" {
		t.Errorf("a missing post got %d with ETag %q", missing.StatusCode, missing.Header.Get("ETag"))
	}
}

func TestSharedPageHasWhatTheAppGivesEveryRequest(t *testing.T) {
	db, err := sql.Open("sqlite", sharedDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	a := NewApp(WithDB(db), WithSecret("shared-pages-secret-shared-pages-0123456789"))
	flags := featureflag.NewMemoryStore()
	if err := flags.Set(featureflag.Flag{Key: "banner", Enabled: true, Rollout: 100}); err != nil {
		t.Fatal(err)
	}
	a.SetFlagStore(flags)
	was := featureflag.Default()
	t.Cleanup(func() { featureflag.SetDefault(was) })
	NewApp().SetFlagStore(featureflag.NewMemoryStore()) // another app in the process, now the default
	a.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			next.ServeHTTP(w, r.WithContext(handler.SetUser(r.Context(), "ana")))
		})
	})
	site := app.NewApp("shared")
	site.Register("/home", &sharedFromContext{}, nil, app.Shared(app.SharedPage{Tags: []string{"home"}}))
	host := uihost.New(site)
	host.AddSharedContext(func(ctx context.Context) context.Context { return context.WithValue(ctx, regionKey{}, "eu") })
	a.Mount(host)
	srv := httptest.NewServer(a.Router())
	t.Cleanup(srv.Close)
	const want = "[v0] flag=true region=eu user=false"
	page, body := fetch(t, srv.URL+"/home")
	if page.StatusCode != 200 || !strings.Contains(body, want) || page.Header.Get("ETag") == "" {
		t.Errorf("the page got %d with ETag %q, want a shared one with %q in\n%s", page.StatusCode, page.Header.Get("ETag"), want, body)
	}
	if part, body := fetch(t, srv.URL+"/home", "X-Gofastr-Navigate", "1"); part.StatusCode != 200 || !strings.Contains(body, want) {
		t.Errorf("navigation got %d %s", part.StatusCode, body)
	}
}

func TestSharedPageDropsOnTheOtherServer(t *testing.T) {
	dsn, fo := sharedDSN(t), fanout.NewInProcess()
	writer, reader := newSharedSite(t, dsn, fo), newSharedSite(t, dsn, fo)
	fetch(t, reader.url+"/blog/p1") // the reader has busted nothing itself yet
	writer.save(t, "p1", "v1")
	reader.showsWithin(t, "/blog/p1", 1, 5*time.Second)
}

func TestSharedScreenListsARegisteredEntity(t *testing.T) {
	db, err := sql.Open("sqlite", sharedDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	a := NewApp(WithDB(db), WithSecret("shared-pages-secret-shared-pages-0123456789"))
	site := app.NewApp("shared")
	site.Register("/blog", &sharedList{db: db}, nil, app.Shared(app.SharedPage{Entities: []string{"post"}}))
	a.Mount(uihost.New(site))
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	go func() {
		<-ctx.Done()
		_ = a.Shutdown(context.Background())
	}()
	if err := a.Start("127.0.0.1:0"); err == nil || !strings.Contains(err.Error(), `"post"`) {
		t.Errorf("Start = %v, want a refusal that names the entity", err)
	}
}
