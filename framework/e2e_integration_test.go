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
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/a2a"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/cron"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/event"
	"github.com/DonaldMurillo/gofastr/framework/hook"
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
		_ = pm.Register(&stubPlugin{name: name, initFn: func(*App) error { inited = append(inited, name); return nil }})
	}
	must(t, pm.InitAll(NewApp()))
	checkTrue(t, slices.Equal(inited, []string{"first", "second"}), "all plugins initialized")
}

func TestPluginInitError(t *testing.T) {
	pm := NewPluginManager()
	_ = pm.Register(&stubPlugin{name: "failing", initFn: func(*App) error { return errors.New("init failed") }})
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
	_ = pm.Register(&stubPlugin{name: "alpha"})
	_ = pm.Register(&stubPlugin{name: "beta"})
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
