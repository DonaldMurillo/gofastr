package framework

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/query"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/core/upload"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/dsl"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/event"
	"github.com/DonaldMurillo/gofastr/framework/file"
	"github.com/DonaldMurillo/gofastr/framework/filter"
	"github.com/DonaldMurillo/gofastr/framework/hook"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
	"github.com/DonaldMurillo/gofastr/framework/pagination"
	"github.com/DonaldMurillo/gofastr/framework/routegroup"
	"github.com/DonaldMurillo/gofastr/framework/softdelete"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	"github.com/DonaldMurillo/gofastr/internal/teststorage"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

func migratedHarness(t *testing.T, db *sql.DB, name string, cfg entity.EntityConfig) *TestApp {
	t.Helper()
	app := newSQLApp(t, db, WithoutDefaultMiddleware())
	app.Entity(name, cfg)
	mustAutoMigrate(t, db, app)
	return harnessAs(t, app, "u1")
}

func seedPostsRows(t *testing.T, db *sql.DB, titles ...string) {
	t.Helper()
	for i, title := range titles {
		mustf(t, err2(db.Exec("INSERT INTO posts(id, title) VALUES ($1, $2)", fmt.Sprintf("p%d", i+1), title)), "seed")
	}
}

func batchDo(t *testing.T, ta *TestApp, method string, body any, wantStatus int) crud.BatchResponse {
	t.Helper()
	resp := ta.Request(method, "/posts/_batch", nil).WithBody(body).Execute()
	resp.AssertStatus(t, wantStatus)
	return unmarshalJSON[crud.BatchResponse](t, []byte(resp.Body()))
}

func assertBatchScrubbed(t *testing.T, label string, resp crud.BatchResponse) {
	t.Helper()
	wantFalsef(t, resp.Committed, "[%s] batch committed unexpectedly: %+v", label, resp)
	for i, r := range resp.Results {
		wantTruef(t, r.Data == nil, "[%s] rolled-back item %d leaked success data: %+v", label, i, r)
	}
}

func rejectTitleHook(_ context.Context, data any) error {
	if m, _ := data.(map[string]any); m["title"] == "reject" {
		return errors.New("policy reject")
	}
	return nil
}

func TestBatchCreate_RollbackScrubsData(t *testing.T) {
	runBatchTestWithApp(t, func(app *App) { app.HookRegistry("posts").RegisterHook(hook.BeforeCreate, rejectTitleHook) },
		func(t *testing.T, _ *sql.DB, ta *TestApp) {
			items := []map[string]any{{"title": "ok-0"}, {"title": "ok-1"}, {"title": "reject"}, {"title": "ok-3"}}
			assertBatchScrubbed(t, "create", batchDo(t, ta, http.MethodPost, map[string]any{"items": items}, http.StatusBadRequest))
		})
}

func TestBatchUpdate_RollbackScrubsData(t *testing.T) {
	runBatchTestWithApp(t, func(app *App) { app.HookRegistry("posts").RegisterHook(hook.BeforeUpdate, rejectTitleHook) },
		func(t *testing.T, db *sql.DB, ta *TestApp) {
			seedPostsRows(t, db, "seed-1", "seed-2", "seed-3", "seed-4")
			items := []map[string]any{{"id": "p1", "title": "updated-0"}, {"id": "p2", "title": "updated-1"}, {"id": "p3", "title": "reject"}, {"id": "p4", "title": "updated-3"}}
			assertBatchScrubbed(t, "update", batchDo(t, ta, http.MethodPatch, map[string]any{"items": items}, http.StatusBadRequest))
		})
}

func TestBatchDelete_RollbackScrubsData(t *testing.T) {
	runBatchTestWithApp(t, func(app *App) {
		app.HookRegistry("posts").RegisterHook(hook.BeforeDelete, func(_ context.Context, data any) error {
			if id, _ := data.(string); id == "p3" {
				return errors.New("protected")
			}
			return nil
		})
	}, func(t *testing.T, db *sql.DB, ta *TestApp) {
		seedPostsRows(t, db, "seed-1", "seed-2", "seed-3", "seed-4")
		assertBatchScrubbed(t, "delete", batchDo(t, ta, http.MethodDelete, map[string]any{"ids": []string{"p1", "p2", "p3", "p4"}}, http.StatusBadRequest))
	})
}

// columnTestRow is the model the column-coverage tests use. Mirrors the
// shape codegen produces for a multi-typed entity.
type columnTestRow struct {
	ID       string  `json:"id,omitempty"`
	Name     string  `json:"name,omitempty"`
	Score    int     `json:"score,omitempty"`
	Rating   float64 `json:"rating,omitempty"`
	Active   bool    `json:"active,omitempty"`
	JoinedAt string  `json:"joinedAt,omitempty"`
}

func runColumnTest(t *testing.T, fn func(t *testing.T, ch *crud.CrudHandler)) {
	t.Helper()
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		execSQL(t, db,
			`CREATE TABLE rows (id TEXT PRIMARY KEY, name TEXT NOT NULL, score INTEGER DEFAULT 0, rating REAL DEFAULT 0, active BOOLEAN DEFAULT FALSE, joined_at TEXT DEFAULT '')`,
			`INSERT INTO rows(id, name, score, rating, active, joined_at) VALUES ('r1','alice',10,4.2,TRUE,'2026-01-01T00:00:00Z'), ('r2','bob',20,3.5,FALSE,'2026-02-01T00:00:00Z'), ('r3','carol',30,4.9,TRUE,'2026-03-01T00:00:00Z'), ('r4','dave',40,2.1,FALSE,'2026-04-01T00:00:00Z')`,
		)
		app := newSQLApp(t, db, WithoutDefaultMiddleware())
		app.Entity("rows", entity.EntityConfig{Table: "rows", Fields: []schema.Field{reqStr("name"), intField("score"), {Name: "rating", Type: schema.Float}, {Name: "active", Type: schema.Bool}, strField("joined_at")}}.WithTimestamps(false))
		fn(t, mustCrudHandler(t, app, "rows"))
	})
}

func findColumnRows(t *testing.T, ch *crud.CrudHandler, cond entity.Condition) []*columnTestRow {
	t.Helper()
	out, err := NewTypedQuery[columnTestRow](ch).Where(cond).Order(colScore.Asc()).Find(context.Background())
	mustf(t, err, "find")
	return out
}

// "Generated"-style column constants, one of each numeric/bool/temporal type.
var (
	colName     = entity.NewStringColumn("name")
	colScore    = entity.NewIntColumn("score")
	colRating   = entity.NewFloatColumn("rating")
	colActive   = entity.NewBoolColumn("active")
	colJoinedAt = entity.NewTimestampColumn("joined_at")
	colID       = entity.NewUUIDColumn("id")
)

func TestColumn_Int_Methods(t *testing.T) {
	runColumnTest(t, func(t *testing.T, ch *crud.CrudHandler) {
		for _, tc := range []struct {
			name    string
			cond    entity.Condition
			wantLen int
			first   int
		}{
			{"Eq", colScore.Eq(20), 1, 20},
			{"Neq", colScore.Neq(20), 3, 0},
			{"Gt", colScore.Gt(20), 2, 30},
			{"Gte", colScore.Gte(20), 3, 0},
			{"Lt", colScore.Lt(20), 1, 10},
			{"Lte", colScore.Lte(20), 2, 0},
			{"In", colScore.In(10, 30), 2, 0},
		} {
			got := findColumnRows(t, ch, tc.cond)
			wantEq(t, len(got), tc.wantLen, tc.name)
			if tc.first != 0 {
				wantEq(t, got[0].Score, tc.first, tc.name)
			}
		}
	})
}

func TestColumn_Float_Methods(t *testing.T) {
	runColumnTest(t, func(t *testing.T, ch *crud.CrudHandler) {
		for _, tc := range []struct {
			name    string
			cond    entity.Condition
			wantLen int
		}{{"Gt", colRating.Gt(4.0), 2}, {"Lt", colRating.Lt(3.0), 1}, {"Gte", colRating.Gte(4.2), 2}} {
			wantEq(t, len(findColumnRows(t, ch, tc.cond)), tc.wantLen, tc.name)
		}
	})
}

func TestColumn_Bool_Methods(t *testing.T) {
	runColumnTest(t, func(t *testing.T, ch *crud.CrudHandler) {
		wantEq(t, len(findColumnRows(t, ch, colActive.IsTrue())), 2)
		wantEq(t, len(findColumnRows(t, ch, colActive.IsFalse())), 2)
	})
}

func TestColumn_Timestamp_Methods(t *testing.T) {
	runColumnTest(t, func(t *testing.T, ch *crud.CrudHandler) {
		mid := "2026-02-15T00:00:00Z"
		wantEq(t, len(findColumnRows(t, ch, colJoinedAt.Gt(mid))), 2)
		wantEq(t, len(findColumnRows(t, ch, colJoinedAt.Lt(mid))), 2)
	})
}

func TestColumn_UUID_Methods(t *testing.T) {
	runColumnTest(t, func(t *testing.T, ch *crud.CrudHandler) {
		one, err := NewTypedQuery[columnTestRow](ch).Where(colID.Eq("r1")).First(context.Background())
		must(t, err)
		wantEq(t, one.ID, "r1")
		two, err := NewTypedQuery[columnTestRow](ch).Where(colID.In("r1", "r3")).Order(colID.Asc()).Find(context.Background())
		must(t, err)
		wantTruef(t, len(two) == 2 && two[0].ID == "r1" && two[1].ID == "r3", "In ids: %+v", two)
		wantEq(t, len(findColumnRows(t, ch, colID.Neq("r1"))), 3)
	})
}

func TestColumn_AndOrNot(t *testing.T) {
	runColumnTest(t, func(t *testing.T, ch *crud.CrudHandler) {
		got := findColumnRows(t, ch, entity.Or(colName.Eq("alice"), colName.Eq("dave")))
		wantTruef(t, len(got) == 2 && got[0].Name == "alice" && got[1].Name == "dave", "Or: %+v", got)
		got = findColumnRows(t, ch, entity.And(colScore.Gte(20), colActive.IsTrue()))
		wantTruef(t, len(got) == 1 && got[0].Name == "carol", "And: %+v", got)
		got = findColumnRows(t, ch, entity.Or(entity.And(colScore.Lt(15), colActive.IsTrue()), entity.And(colScore.Gt(35), colActive.IsFalse())))
		wantTruef(t, len(got) == 2 && got[0].Name == "alice" && got[1].Name == "dave", "nested Or: %+v", got)
		wantEq(t, len(findColumnRows(t, ch, entity.Not(colActive.IsTrue()))), 2)
	})
}

// inProcessApp builds a posts entity wired with a HookRegistry, suitable for
// exercising the in-process CRUD API.
func inProcessApp(t *testing.T, db *sql.DB) (*App, *crud.CrudHandler) {
	t.Helper()
	createPostsTestTable(t, db)
	app, ch := postsHandlerApp(t, db, []schema.Field{reqStr("title"), {Name: "body", Type: schema.Text}})
	ch.Events = app.Events()
	return app, ch
}

func TestCRUDApi_CreateOne_FullPipeline(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		app, ch := inProcessApp(t, db)
		var beforeRan, afterRan, eventReceived bool
		app.HookRegistry("posts").RegisterHook(hook.BeforeCreate, func(context.Context, any) error { beforeRan = true; return nil })
		app.HookRegistry("posts").RegisterHook(hook.AfterCreate, func(context.Context, any) error { afterRan = true; return nil })
		done := make(chan struct{}, 1)
		defer app.Events().Subscribe(event.EntityCreated, func(context.Context, event.Event) error {
			eventReceived = true
			select {
			case done <- struct{}{}:
			default:
			}
			return nil
		})()
		got, err := ch.CreateOne(context.Background(), map[string]any{"title": "Hello"})
		mustf(t, err, "CreateOne")
		wantAnyEq(t, got["title"], "Hello")
		wantTruef(t, got["id"] != nil && got["id"] != "", "expected auto-generated id, got %v", got["id"])
		wantTrue(t, beforeRan, "BeforeCreate did not run")
		wantTrue(t, afterRan, "AfterCreate did not run")
		<-done
		wantTrue(t, eventReceived, "expected EntityCreated event")
	})
}

func TestCRUDApi_CreateOne_HookRollback(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		app, ch := inProcessApp(t, db)
		app.HookRegistry("posts").RegisterHook(hook.AfterCreate, func(context.Context, any) error { return errors.New("boom") })
		wantErr(t, err2(ch.CreateOne(context.Background(), map[string]any{"title": "should-rollback"})), "expected hook error")
		wantEq(t, queryInt(t, db, "SELECT COUNT(*) FROM posts"), 0)
	})
}

func TestCRUDApi_GetOne_WithIncludes(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		seedBlogDB(t, db)
		app := nestedBlogApp(t, db)
		got, err := mustCrudHandler(t, app, "posts").GetOne(context.Background(), "p1", []string{"author.profile", "comments"})
		mustf(t, err, "GetOne")
		wantAnyEq(t, got["title"], "First")
		author, ok := got["author"].(map[string]any)
		wantTruef(t, ok, "expected author map, got %T", got["author"])
		wantAnyEq(t, author["name"], "Alice")
		wantTrue(t, author["profile"] != nil, "expected nested profile")
	})
}

func TestCRUDApi_ListAll_FilterSortLimit(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		_, ch := inProcessApp(t, db)
		ctx := context.Background()
		for _, title := range []string{"alpha", "bravo", "charlie", "delta"} {
			must(t, err2(ch.CreateOne(ctx, map[string]any{"title": title})))
		}
		got, err := ch.ListAll(ctx, crud.ListOptions{
			Filters: []filter.ParsedFilter{{Field: "title", Op: filter.OpLike, Value: "a"}},
			Sorts:   []filter.ParsedSort{{Field: "title"}},
			Limit:   2,
		})
		mustf(t, err, "ListAll")
		wantTruef(t, len(got) == 2 && got[0]["title"] == "alpha" && got[1]["title"] == "bravo", "got %+v", got)
	})
}

// seedBatchDB creates a minimal posts table with a unique title column so we
// can engineer per-item failures via uniqueness violations.
func seedBatchDB(t *testing.T, db *sql.DB) {
	t.Helper()
	execSQL(t, db, `CREATE TABLE posts (id TEXT PRIMARY KEY, title TEXT NOT NULL UNIQUE, body TEXT DEFAULT '')`)
}

// runBatchTest fans the body across both dialects, providing both the raw db
// (for direct assertions) and the TestApp (for HTTP calls).
func runBatchTest(t *testing.T, body func(t *testing.T, db *sql.DB, ta *TestApp)) {
	t.Helper()
	runBatchTestWithApp(t, nil, body)
}

// runBatchTestWithApp is like runBatchTest but lets the test customize the
// app (e.g. registering hooks) before constructing the harness. body receives
// the open db and an `addApp` callback to register hooks; once it returns
// (nil), the harness wraps the now-mutated app and the inner body runs.
func runBatchTestWithApp(t *testing.T, configure func(*App), body func(t *testing.T, db *sql.DB, ta *TestApp)) {
	t.Helper()
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		seedBatchDB(t, db)
		app := newPostsApp(t, db)
		if configure != nil {
			configure(app)
		}
		body(t, db, harnessAs(t, app, "u1"))
	})
}

func TestBatchCreate_AllSucceed(t *testing.T) {
	runBatchTest(t, func(t *testing.T, db *sql.DB, ta *TestApp) {
		got := batchDo(t, ta, http.MethodPost, map[string]any{"items": []map[string]any{{"title": "First"}, {"title": "Second"}, {"title": "Third"}}}, http.StatusOK)
		wantTrue(t, got.Committed, "expected committed=true")
		wantEq(t, len(got.Results), 3)
		for i, r := range got.Results {
			wantEq(t, r.Index, i)
			wantTruef(t, r.Error == "" && !r.Skipped && r.Data["title"] != nil, "result %d: %+v", i, r)
		}
		wantEq(t, queryInt(t, db, "SELECT COUNT(*) FROM posts"), 3)
	})
}

func TestBatchCreate_PartialFailRollsBack(t *testing.T) {
	runBatchTest(t, func(t *testing.T, db *sql.DB, ta *TestApp) {
		execSQL(t, db, "INSERT INTO posts(id, title) VALUES ('p0', 'Conflict')")
		got := batchDo(t, ta, http.MethodPost, map[string]any{"items": []map[string]any{{"title": "A"}, {"title": "Conflict"}, {"title": "C"}}}, http.StatusBadRequest)
		wantFalse(t, got.Committed, "expected committed=false")
		wantEq(t, len(got.Results), 3)
		wantEq(t, got.Results[0].Error, "")
		wantNeq(t, got.Results[1].Error, "")
		wantTrue(t, got.Results[2].Skipped)
		wantEq(t, queryInt(t, db, "SELECT COUNT(*) FROM posts"), 1)
	})
}

func TestBatchCreate_ValidationFailure_ExposesFields(t *testing.T) {
	runBatchTest(t, func(t *testing.T, _ *sql.DB, ta *TestApp) {
		got := batchDo(t, ta, http.MethodPost, map[string]any{"items": []map[string]any{{"title": "Valid One"}, {"body": "missing title"}}}, http.StatusBadRequest)
		wantFalse(t, got.Committed)
		wantEq(t, got.Results[1].Error, "validation failed")
		wantMapKey(t, got.Results[1].Fields, "title")
	})
}

func TestBatchCreate_EmptyRejected(t *testing.T) {
	runBatchTest(t, func(t *testing.T, _ *sql.DB, ta *TestApp) {
		ta.Post("/posts/_batch", map[string]any{"items": []map[string]any{}}).AssertStatus(t, http.StatusBadRequest).AssertBodyContains(t, "non-empty")
	})
}

func TestBatchCreate_OversizeRejected(t *testing.T) {
	runBatchTest(t, func(t *testing.T, db *sql.DB, ta *TestApp) {
		items := make([]map[string]any, crud.MaxBatchSize+1)
		for i := range items {
			items[i] = map[string]any{"title": fmt.Sprintf("Item %d", i)}
		}
		ta.Post("/posts/_batch", map[string]any{"items": items}).AssertStatus(t, http.StatusBadRequest).AssertBodyContains(t, "exceeds max")
		wantEq(t, queryInt(t, db, "SELECT COUNT(*) FROM posts"), 0)
	})
}

func TestBatchUpdate_AllSucceed(t *testing.T) {
	runBatchTest(t, func(t *testing.T, db *sql.DB, ta *TestApp) {
		seedPostsRows(t, db, "A", "B", "C")
		got := batchDo(t, ta, http.MethodPatch, map[string]any{"items": []map[string]any{{"id": "p1", "title": "A2"}, {"id": "p2", "title": "B2"}}}, http.StatusOK)
		wantTruef(t, got.Committed && len(got.Results) == 2, "got %+v", got)
		wantEq(t, queryStr(t, db, "SELECT title FROM posts WHERE id = 'p1'"), "A2")
		wantEq(t, queryStr(t, db, "SELECT title FROM posts WHERE id = 'p2'"), "B2")
	})
}

func TestBatchUpdate_MissingID_RollsBack(t *testing.T) {
	runBatchTest(t, func(t *testing.T, db *sql.DB, ta *TestApp) {
		seedPostsRows(t, db, "Original")
		got := batchDo(t, ta, http.MethodPatch, map[string]any{"items": []map[string]any{{"id": "p1", "title": "Changed"}, {"title": "no id here"}}}, http.StatusBadRequest)
		wantFalse(t, got.Committed)
		wantContains(t, got.Results[1].Error, "missing")
		wantEq(t, queryStr(t, db, "SELECT title FROM posts WHERE id = 'p1'"), "Original")
	})
}

func TestBatchDelete_AllSucceed(t *testing.T) {
	runBatchTest(t, func(t *testing.T, db *sql.DB, ta *TestApp) {
		seedPostsRows(t, db, "A", "B", "C")
		got := batchDo(t, ta, http.MethodDelete, map[string]any{"ids": []string{"p1", "p3"}}, http.StatusOK)
		wantTruef(t, got.Committed && len(got.Results) == 2, "got %+v", got)
		wantEq(t, queryInt(t, db, "SELECT COUNT(*) FROM posts"), 1)
	})
}

func TestBatchDelete_MissingID_RollsBack(t *testing.T) {
	runBatchTest(t, func(t *testing.T, db *sql.DB, ta *TestApp) {
		seedPostsRows(t, db, "Keep")
		got := batchDo(t, ta, http.MethodDelete, map[string]any{"ids": []string{"p1", "does-not-exist"}}, http.StatusBadRequest)
		wantFalse(t, got.Committed)
		wantNeq(t, got.Results[1].Error, "")
		wantEq(t, queryInt(t, db, "SELECT COUNT(*) FROM posts"), 1)
	})
}

func TestBatchCreate_AfterHookError_RollsBack(t *testing.T) {
	var calls int
	runBatchTestWithApp(t, func(app *App) {
		app.HookRegistry("posts").RegisterHook(hook.AfterCreate, func(context.Context, any) error {
			calls++
			if calls == 2 {
				return errors.New("policy reject")
			}
			return nil
		})
	}, func(t *testing.T, db *sql.DB, ta *TestApp) {
		calls = 0
		got := batchDo(t, ta, http.MethodPost, map[string]any{"items": []map[string]any{{"title": "ok-1"}, {"title": "fail-2"}, {"title": "skipped-3"}}}, http.StatusBadRequest)
		wantFalse(t, got.Committed)
		wantNeq(t, got.Results[1].Error, "")
		wantTrue(t, got.Results[2].Skipped)
		wantEq(t, queryInt(t, db, "SELECT COUNT(*) FROM posts"), 0)
	})
}

// seedCursorDB creates the posts table on db and inserts N rows whose ids
// sort lexically ("p001", "p002", …) so keyset pagination has a stable order
// across both dialects.
func seedCursorDB(t *testing.T, db *sql.DB, n int) {
	t.Helper()
	execSQL(t, db, `CREATE TABLE posts (id TEXT PRIMARY KEY, title TEXT NOT NULL)`)
	for i := 1; i <= n; i++ {
		mustf(t, err2(db.Exec("INSERT INTO posts(id, title) VALUES ($1, $2)", fmt.Sprintf("p%03d", i), fmt.Sprintf("Post %d", i))), "seed")
	}
}

// runCursorTest fans the body across both dialects. n controls how many rows
// to seed; 0 means leave the table empty.
func runCursorTest(t *testing.T, n int, body func(t *testing.T, ta *TestApp)) {
	t.Helper()
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		seedCursorDB(t, db, n)
		body(t, harnessAs(t, cursorApp(t, db), "u1"))
	})
}

func cursorApp(t *testing.T, db *sql.DB) *App {
	t.Helper()
	app := newSQLApp(t, db, WithoutDefaultMiddleware())
	app.Entity("posts", postsNoTS(reqStr("title")))
	return app
}

func decodeCursorPage(t *testing.T, body string) pagination.CursorPage {
	t.Helper()
	return unmarshalJSON[pagination.CursorPage](t, []byte(body))
}

func walkCursorField(t *testing.T, ta *TestApp, path, field string, limit int) []string {
	t.Helper()
	var vals []string
	seen := map[string]bool{}
	cursor := ""
	for hop := 0; ; hop++ {
		wantFalsef(t, hop > 20, "cursor walk did not terminate after %d pages (%v)", hop, vals)
		resp := ta.Get(fmt.Sprintf("%s?cursor=%s&limit=%d", path, url.QueryEscape(cursor), limit))
		resp.AssertStatus(t, http.StatusOK)
		page := decodeCursorPage(t, resp.Body())
		for _, row := range page.Data {
			id := fmt.Sprint(row["id"])
			wantFalsef(t, seen[id], "page %d repeats id %s", hop, id)
			seen[id] = true
			vals = append(vals, fmt.Sprint(row[field]))
		}
		if !page.HasMore {
			return vals
		}
		wantNeq(t, page.Cursor, "", "hasMore without cursor")
		cursor = page.Cursor
	}
}

func TestCursor_FirstPage(t *testing.T) {
	runCursorTest(t, 25, func(t *testing.T, ta *TestApp) {
		resp := ta.Get("/posts?cursor=&limit=10")
		resp.AssertStatus(t, http.StatusOK)
		page := decodeCursorPage(t, resp.Body())
		wantEq(t, len(page.Data), 10)
		wantTrue(t, page.HasMore)
		wantNeq(t, page.Cursor, "")
		wantAnyEq(t, page.Data[0]["id"], "p001")
		wantAnyEq(t, page.Data[9]["id"], "p010")
	})
}

func TestCursor_WalksToLastPage(t *testing.T) {
	runCursorTest(t, 25, func(t *testing.T, ta *TestApp) {
		seen := walkCursorField(t, ta, "/posts", "id", 10)
		wantEq(t, len(seen), 25)
		for i := 1; i <= 25; i++ {
			wantEq(t, seen[i-1], fmt.Sprintf("p%03d", i))
		}
	})
}

func TestCursor_LastPageHasNoMore(t *testing.T) {
	runCursorTest(t, 12, func(t *testing.T, ta *TestApp) {
		first := decodeCursorPage(t, ta.Get("/posts?cursor=&limit=10").Body())
		wantTrue(t, first.HasMore)
		wantNeq(t, first.Cursor, "")
		second := decodeCursorPage(t, ta.Get("/posts?cursor="+url.QueryEscape(first.Cursor)+"&limit=10").Body())
		wantEq(t, len(second.Data), 2)
		wantFalse(t, second.HasMore)
		wantEq(t, second.Cursor, "")
	})
}

func TestCursor_InvalidCursor_400(t *testing.T) {
	runCursorTest(t, 5, func(t *testing.T, ta *TestApp) {
		ta.Get("/posts?cursor="+url.QueryEscape("not-base64-!@#")).AssertStatus(t, http.StatusBadRequest).AssertBodyContains(t, "invalid cursor")
	})
}

func TestCursor_AbsentCursor_UsesOffset(t *testing.T) {
	runCursorTest(t, 5, func(t *testing.T, ta *TestApp) {
		off := includeListResp(t, ta, "/posts?limit=10")
		wantEq(t, off.Total, 5)
		wantTruef(t, off.Page == 1 && off.PerPage == 10, "offset = %+v", off)
	})
}

func TestCursor_RespectsFilters(t *testing.T) {
	runCursorTest(t, 25, func(t *testing.T, ta *TestApp) {
		resp := ta.Get("/posts?cursor=&limit=10&title_like=" + url.QueryEscape("Post 2"))
		resp.AssertStatus(t, http.StatusOK)
		page := decodeCursorPage(t, resp.Body())
		wantTrue(t, len(page.Data) > 0, "expected filtered cursor results")
		for _, row := range page.Data {
			wantContains(t, fmt.Sprint(row["title"]), "Post 2")
		}
	})
}

func TestCursor_PerEntityCursorField(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		execSQL(t, db,
			`CREATE TABLE events (id TEXT PRIMARY KEY, created_at TEXT NOT NULL UNIQUE, label TEXT NOT NULL)`,
			`INSERT INTO events(id, created_at, label) VALUES ('z','2026-01-01T00:00:00Z','first'),('y','2026-01-02T00:00:00Z','second'),('x','2026-01-03T00:00:00Z','third'),('w','2026-01-04T00:00:00Z','fourth'),('v','2026-01-05T00:00:00Z','fifth')`,
		)
		app := newSQLApp(t, db, WithoutDefaultMiddleware())
		app.Entity("events", entity.EntityConfig{Table: "events", Pagination: &entity.PaginationConfig{CursorField: "created_at"}, Fields: []schema.Field{reqStr("created_at"), reqStr("label")}}.WithTimestamps(false))
		ta := harnessAs(t, app, "u1")
		first := decodeCursorPage(t, ta.Get("/events?cursor=&limit=3").Body())
		wantEq(t, len(first.Data), 3)
		wantTruef(t, slices.Equal(walkCursorField(t, ta, "/events", "label", 3), []string{"first", "second", "third", "fourth", "fifth"}), "order mismatch")
	})
}

func TestCursor_Composite(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		execSQL(t, db,
			`CREATE TABLE feed (id TEXT PRIMARY KEY, created_at TEXT NOT NULL, label TEXT NOT NULL)`,
			`INSERT INTO feed(id, created_at, label) VALUES ('a','2026-01-01T00:00:00Z','a'),('b','2026-01-02T00:00:00Z','b'),('c','2026-01-02T00:00:00Z','c'),('d','2026-01-03T00:00:00Z','d'),('e','2026-01-04T00:00:00Z','e')`,
		)
		app := newSQLApp(t, db, WithoutDefaultMiddleware())
		app.Entity("feed", entity.EntityConfig{Table: "feed", Pagination: &entity.PaginationConfig{CursorFields: []string{"created_at", "id"}}, Fields: []schema.Field{reqStr("created_at"), reqStr("label")}}.WithTimestamps(false))
		ta := harnessAs(t, app, "u1")
		first := decodeCursorPage(t, ta.Get("/feed?cursor=&limit=2").Body())
		wantTruef(t, len(first.Data) == 2 && first.HasMore && first.Data[0]["label"] == "a" && first.Data[1]["label"] == "b", "first page = %+v", first)
		wantTruef(t, slices.Equal(walkCursorField(t, ta, "/feed", "label", 2), []string{"a", "b", "c", "d", "e"}), "composite cursor order mismatch")
	})
}

func contains(s, substr string) bool { return strings.Contains(s, substr) }

// An HTML form posts every control, so a number the user left blank
// arrives as "". The validator used to answer "must be an integer" for a
// field the user never touched and the form failed silently; a blank
// optional field now takes its default (create) or clears to null
// (update: blanking the control is how an edit form clears it), and a
// blank required one says "is required".
func TestEmptyFormValuesForNonTextFields(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		app := newSQLApp(t, db, WithoutDefaultMiddleware())
		app.Entity("gadgets", entity.EntityConfig{
			Exposure: &entity.ExposureConfig{Public: true},
			Fields:   []schema.Field{reqStr("name"), {Name: "estimate", Type: schema.Int, Default: 3}, {Name: "weight", Type: schema.Float}, {Name: "note", Type: schema.Text}, reqInt("slots")},
		})
		mustAutoMigrate(t, db, app)
		ta := TestHarness(t, app)
		created := ta.Post("/gadgets", map[string]any{"name": "one", "estimate": "", "weight": "", "note": "", "slots": "2"}).AssertStatus(t, http.StatusCreated)
		wantContains(t, created.Body(), `"estimate":3`)
		wantContains(t, created.Body(), `"note":""`)
		ta.Post("/gadgets", map[string]any{"name": "two", "slots": ""}).AssertStatus(t, http.StatusBadRequest).AssertBodyContains(t, `"slots":["is required"]`)
		id, _ := respData(t, created)["id"].(string)
		updated := ta.Put("/gadgets/"+id, map[string]any{"name": "one again", "estimate": ""}).AssertStatus(t, http.StatusOK)
		wantContains(t, updated.Body(), `"estimate":null`)
		wantContains(t, updated.Body(), `"slots":2`)
	})
}

// stubAuthUser is a minimal user stored on every request context for the
// SSE tests. The SSE endpoint refuses anonymous subscribers (a real-time
// event firehose is sensitive even on entities without OwnerField), so
// the legacy tests need to attach _some_ caller identity to clear the
// 401 gate. Anything non-nil works.
type stubAuthUser struct{}

func (stubAuthUser) GetID() string { return "test-user" }

// stubAuthMiddleware injects a stub user into every request context.
// Used only by the SSE event tests in this file; production apps mount
// real auth middleware in this slot.
func stubAuthMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r.WithContext(handler.SetUser(r.Context(), stubAuthUser{})))
	})
}

// stubTenantFromHeaderMiddleware mirrors X-Tenant-ID into the
// handler-resolved tenant slot. The production TenantMiddleware
// refuses to trust the raw header value (impersonation risk) and only
// reads handler.GetTenant, so tests that want the legacy
// header-is-tenant behaviour install this in front of it.
func stubTenantFromHeaderMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if t := r.Header.Get("X-Tenant-ID"); t != "" {
			r = r.WithContext(handler.SetTenant(r.Context(), t))
		}
		next.ServeHTTP(w, r)
	})
}

func seedEventsDB(t *testing.T, db *sql.DB) {
	t.Helper()
	execSQL(t, db, `CREATE TABLE posts (id TEXT PRIMARY KEY, title TEXT NOT NULL)`)
}

func eventsApp(t *testing.T, db *sql.DB) *App {
	t.Helper()
	app := newSQLApp(t, db, WithoutDefaultMiddleware())
	app.Use(stubAuthMiddleware)
	app.Entity("posts", postsNoTS(reqStr("title")))
	return app
}

// readSSEEvents reads SSE-framed events from rdr until ctx is done. Each
// {event:, data:} pair becomes one entry in the returned channel. Blocking
// reader; cancel ctx to stop.
type sseEvent struct {
	Type string
	Data string
}

func parseSSELine(line string, eventName *string, dataLines *[]string) (sseEvent, bool) {
	line = strings.TrimRight(line, "\n")
	if strings.HasPrefix(line, ":") {
		return sseEvent{}, false
	}
	if after, ok := strings.CutPrefix(line, "event: "); ok {
		*eventName = after
		return sseEvent{}, false
	}
	if after, ok := strings.CutPrefix(line, "data: "); ok {
		*dataLines = append(*dataLines, after)
		return sseEvent{}, false
	}
	if line == "" && *eventName != "" {
		ev := sseEvent{Type: *eventName, Data: strings.Join(*dataLines, "\n")}
		*eventName, *dataLines = "", nil
		return ev, true
	}
	return sseEvent{}, false
}

func readSSEEvents(t *testing.T, ctx context.Context, body *bufio.Reader) <-chan sseEvent {
	t.Helper()
	out := make(chan sseEvent, 16)
	go func() {
		defer close(out)
		var eventName string
		var dataLines []string
		for {
			line, err := body.ReadString('\n')
			if err != nil {
				return
			}
			if ev, ok := parseSSELine(line, &eventName, &dataLines); ok {
				select {
				case out <- ev:
				case <-ctx.Done():
					return
				}
			}
		}
	}()
	return out
}

func openSSEStream(t *testing.T, endpoint, tenantID string) (<-chan sseEvent, context.CancelFunc) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	req.Header.Set("Accept", "text/event-stream")
	if tenantID != "" {
		req.Header.Set("X-Tenant-ID", tenantID)
	}
	resp, err := http.DefaultClient.Do(req)
	mustf(t, err, "subscribe")
	t.Cleanup(func() { resp.Body.Close() })
	wantEq(t, resp.StatusCode, http.StatusOK)
	return readSSEEvents(t, ctx, bufio.NewReader(resp.Body)), cancel
}

func sseServer(t *testing.T, app *App) string {
	t.Helper()
	srv := httptest.NewServer(app.Router())
	t.Cleanup(srv.Close)
	return srv.URL
}

func waitSSEEvent(ch <-chan sseEvent, d time.Duration) (sseEvent, bool) {
	select {
	case ev := <-ch:
		return ev, true
	case <-time.After(d):
		return sseEvent{}, false
	}
}

func TestSSE_ReceivesCreateEvent(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		seedEventsDB(t, db)
		base := sseServer(t, eventsApp(t, db))
		events, cancel := openSSEStream(t, base+"/posts/_events", "")
		defer cancel()
		go func() {
			time.Sleep(50 * time.Millisecond)
			_, _ = http.Post(base+"/posts", "application/json", strings.NewReader(`{"title":"live"}`))
		}()
		ev, ok := waitSSEEvent(events, 2*time.Second)
		wantTrue(t, ok, "timed out waiting for entity.created event")
		wantEq(t, ev.Type, event.EntityCreated)
		wantContains(t, ev.Data, `"entity":"posts"`)
		wantContains(t, ev.Data, `"title":"live"`)
	})
}

func TestSSE_FiltersByEntity(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		execSQL(t, db, `CREATE TABLE posts (id TEXT PRIMARY KEY, title TEXT NOT NULL)`, `CREATE TABLE comments (id TEXT PRIMARY KEY, body TEXT NOT NULL)`)
		app := eventsApp(t, db)
		app.Entity("comments", entity.EntityConfig{Table: "comments", Fields: []schema.Field{reqStr("body")}}.WithTimestamps(false))
		base := sseServer(t, app)
		events, cancel := openSSEStream(t, base+"/posts/_events", "")
		defer cancel()
		go func() {
			time.Sleep(50 * time.Millisecond)
			_, _ = http.Post(base+"/comments", "application/json", strings.NewReader(`{"body":"noise"}`))
		}()
		ev, ok := waitSSEEvent(events, 300*time.Millisecond)
		wantFalsef(t, ok, "unexpected event on /posts stream: %q %s", ev.Type, ev.Data)
	})
}

func TestSSE_DisconnectUnsubscribes(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		seedEventsDB(t, db)
		app := eventsApp(t, db)
		base, bus := sseServer(t, app), app.Events()
		before := len(bus.Snapshot(event.EntityCreated))
		ctx, cancel := context.WithCancel(context.Background())
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, base+"/posts/_events", nil)
		resp, err := http.DefaultClient.Do(req)
		mustf(t, err, "subscribe")
		waitUntil(t, time.Second, func() bool { return len(bus.Snapshot(event.EntityCreated)) == before+1 })
		wantEq(t, len(bus.Snapshot(event.EntityCreated)), before+1)
		cancel()
		resp.Body.Close()
		waitUntil(t, time.Second, func() bool { return len(bus.Snapshot(event.EntityCreated)) == before })
		wantEq(t, len(bus.Snapshot(event.EntityCreated)), before)
	})
}

func TestSSE_FiltersByTenant(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		execSQL(t, db, `CREATE TABLE posts (id TEXT PRIMARY KEY, title TEXT NOT NULL, tenant_id TEXT)`)
		app := newSQLApp(t, db, WithoutDefaultMiddleware())
		app.Use(stubAuthMiddleware)
		app.Use(stubTenantFromHeaderMiddleware)
		app.Use(tenant.TenantMiddleware("X-Tenant-ID"))
		app.Entity("posts", entity.EntityConfig{Table: "posts", Scope: &entity.ScopeConfig{MultiTenant: true}, Fields: []schema.Field{reqStr("title")}}.WithTimestamps(false))
		base := sseServer(t, app)
		streamA, cancelA := openSSEStream(t, base+"/posts/_events", "tenant-a")
		defer cancelA()
		streamB, cancelB := openSSEStream(t, base+"/posts/_events", "tenant-b")
		defer cancelB()
		go func() {
			time.Sleep(80 * time.Millisecond)
			req, _ := http.NewRequest(http.MethodPost, base+"/posts", strings.NewReader(`{"title":"A only"}`))
			req.Header.Set("X-Tenant-ID", "tenant-a")
			req.Header.Set("Content-Type", "application/json")
			_, _ = http.DefaultClient.Do(req)
		}()
		var gotA, gotB string
		var wg sync.WaitGroup
		wg.Add(2)
		go func() { defer wg.Done(); ev, _ := waitSSEEvent(streamA, 2*time.Second); gotA = ev.Data }()
		go func() { defer wg.Done(); ev, _ := waitSSEEvent(streamB, 700*time.Millisecond); gotB = ev.Data }()
		wg.Wait()
		wantNeq(t, gotA, "", "tenant-a stream got nothing")
		wantContains(t, gotA, `"title":"A only"`)
		wantEq(t, gotB, "", "tenant-b received tenant-a event")
	})
}

func TestSSE_NoEventBus_503(t *testing.T) {
	ch := crud.NewCrudHandler(entity.Define("posts", postsNoTS(reqStr("title"))), nil)
	ch.Events = nil
	rec := serveReq(t, ch.EventStream(), http.MethodGet, "/posts/_events", nil, withCtx(func(c context.Context) context.Context {
		return handler.SetUser(c, &a2aTestUser{id: "u-alice"})
	}))
	wantStatus(t, rec, http.StatusServiceUnavailable)
}

// CrudHandlerForEntity said it was wired like CrudHandler(name) and set
// neither ChildHooks, ImageDeriver, FieldImageDerivers nor
// StripUploadMetadata, so the entityui back office, which builds its
// handler through it, saved images with no renditions and cascaded
// without child hooks (2026-10-27 S5, S21). Every field but BasePath,
// which each sets for its own mount, must match.
func TestCrudHandlerForEntityWiredLikeCrudHandler(t *testing.T) {
	app := NewApp(WithDB(sqltest.OpenMemory(t)), WithoutDefaultMiddleware(), WithImagePipeline(stubDeriver{"all"}), WithImagePipelineFor("posts", "cover", stubDeriver{"cover"}), WithStripUploadMetadata())
	app.Entity("posts", entity.EntityConfig{Fields: strFields("title", "cover")})
	byName, err := app.CrudHandler("posts")
	must(t, err)
	byEnt := mustCrudHandler(t, app, "posts")
	exportedFieldsMatch(t, reflect.ValueOf(byName).Elem(), reflect.ValueOf(byEnt).Elem())
	checkTrue(t, byEnt.ImageDeriver != nil && byEnt.FieldImageDerivers["cover"] != nil && byEnt.StripUploadMetadata && byEnt.ChildHooks != nil, "CrudHandlerForEntity left options unset")
}

// exportedFieldsMatch compares every exported field of the two handlers
// but BasePath; a func field must be set on both or on neither.
func exportedFieldsMatch(t *testing.T, a, b reflect.Value) {
	t.Helper()
	for i := range a.NumField() {
		f := a.Type().Field(i)
		if !f.IsExported() || f.Name == "BasePath" {
			continue
		}
		x, y := a.Field(i), b.Field(i)
		if f.Type.Kind() == reflect.Func {
			checkEq(t, x.IsNil(), y.IsNil(), f.Name)
			continue
		}
		checkTruef(t, reflect.DeepEqual(x.Interface(), y.Interface()), "%s differs: %v vs %v", f.Name, x.Interface(), y.Interface())
	}
}

func projectionApp(t *testing.T, db *sql.DB) *App {
	t.Helper()
	execSQL(t, db, `CREATE TABLE posts (id TEXT PRIMARY KEY, title TEXT NOT NULL, body TEXT DEFAULT '', secret TEXT DEFAULT '')`, `INSERT INTO posts(id, title, body, secret) VALUES ('p1', 'hi', 'world', 'sssh')`)
	return sqlTestApp(t, db, "posts", postsNoTS(reqStr("title"), schema.Field{Name: "body", Type: schema.Text}, strField("secret")))
}

func TestProjection_Get(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		got := includeGet(t, harnessAs(t, projectionApp(t, db), "u1"), "/posts/p1?fields=title")
		wantMapKey(t, got, "id")
		wantAnyEq(t, got["title"], "hi")
		wantNoMapKey(t, got, "body")
		wantNoMapKey(t, got, "secret")
	})
}

func TestProjection_List(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		env := includeListResp(t, harnessAs(t, projectionApp(t, db), "u1"), "/posts?fields=title,body")
		wantEq(t, len(env.Data), 1)
		row := env.Data[0]
		wantMapKey(t, row, "id")
		wantAnyEq(t, row["title"], "hi")
		wantAnyEq(t, row["body"], "world")
		wantNoMapKey(t, row, "secret")
	})
}

func TestProjection_CamelCaseInput(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		execSQL(t, db, `CREATE TABLE posts (id TEXT PRIMARY KEY, title TEXT NOT NULL, author_id TEXT)`, `INSERT INTO posts(id, title, author_id) VALUES ('p1', 'hi', 'u1')`)
		got := includeGet(t, harnessAs(t, sqlTestApp(t, db, "posts", postsNoTS(reqStr("title"), strField("author_id"))), "u1"), "/posts/p1?fields=authorId")
		wantAnyEq(t, got["authorId"], "u1")
		wantAnyEq(t, got["title"], "hi")
	})
}

func TestProjection_WithInclude(t *testing.T) {
	runIncludeTest(t, func(t *testing.T, ta *TestApp) {
		got := includeGet(t, ta, "/posts/p1?fields=title&include=comments")
		wantAnyEq(t, got["title"], "First")
		wantMapKey(t, got, "comments")
		wantNoMapKey(t, got, "authorId")
	})
}

func TestProjection_UnknownField_400(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		harnessAs(t, projectionApp(t, db), "u1").Get("/posts?fields=bogus").AssertStatus(t, http.StatusBadRequest).AssertBodyContains(t, "unknown projection field")
	})
}

func TestStreamingList_EnvelopeShape(t *testing.T) {
	runCursorTest(t, 5, func(t *testing.T, ta *TestApp) {
		env := includeListResp(t, ta, "/posts?stream=true&limit=10")
		wantTruef(t, env.Total == 5 && env.PerPage == 10 && env.Page == 1 && len(env.Data) == 5, "envelope = %+v", env)
	})
}

func TestStreamingList_OptInExplicit(t *testing.T) {
	runCursorTest(t, 150, func(t *testing.T, ta *TestApp) {
		env := includeListResp(t, ta, "/posts?stream=true&limit=100")
		wantTruef(t, env.Total == 150 && len(env.Data) == 100, "envelope = %+v", env)
	})
}

func TestStreamingList_EmptyResult(t *testing.T) {
	runCursorTest(t, 0, func(t *testing.T, ta *TestApp) {
		env := includeListResp(t, ta, "/posts?stream=true")
		wantTruef(t, env.Total == 0 && len(env.Data) == 0, "envelope = %+v", env)
	})
}

// authedTestUser stamps an authenticated caller into a raw *http.Request's
// context for CrudHandler tests that call Create()/Update()/Delete()
// directly (bypassing TestHarness/AsUser), the "posts" entities in this
// file have no OwnerField/Access/Public, so the secure-by-default session
// gate (issue #65) requires a session for every write.
func authedTestUser(req *http.Request) *http.Request {
	return req.WithContext(handler.SetUser(req.Context(), struct{ ID string }{ID: "u1"}))
}

func multiTenantPosts() *entity.Entity {
	ent := entity.Define("posts", entity.EntityConfig{})
	tenant.WithMultiTenant(ent, tenant.DefaultTenantConfig())
	return ent
}

func TestCrudApplyTenantScope_QueryBuilder(t *testing.T) {
	req := httptest.NewRequest("GET", "/posts", nil).WithContext(tenant.SetTenantID(context.Background(), "tenant-123"))
	qb := query.Select("*").From("posts")
	(&crud.CrudHandler{Entity: multiTenantPosts()}).ApplyTenantScope(qb, req)
	sqlStr, args := qb.Build()
	checkContains(t, sqlStr, "tenant_id = $")
	checkTruef(t, slices.Contains(args, any("tenant-123")), "args = %v", args)
}

func TestCrudApplyTenantScope_NotMultiTenant(t *testing.T) {
	req := httptest.NewRequest("GET", "/posts", nil).WithContext(tenant.SetTenantID(context.Background(), "tenant-123"))
	qb := query.Select("*").From("posts")
	(&crud.CrudHandler{Entity: entity.Define("posts", entity.EntityConfig{})}).ApplyTenantScope(qb, req)
	sqlStr, args := qb.Build()
	checkNotContains(t, sqlStr, "tenant_id")
	checkEq(t, len(args), 0)
}

func TestCrudApplyTenantScope_EmptyTenantID(t *testing.T) {
	qb := query.Select("*").From("posts")
	(&crud.CrudHandler{Entity: multiTenantPosts()}).ApplyTenantScope(qb, httptest.NewRequest("GET", "/posts", nil))
	sqlStr, args := qb.Build()
	checkNotContains(t, sqlStr, "tenant_id")
	checkEq(t, len(args), 0)
}

func TestCrudInjectTenant(t *testing.T) {
	data := map[string]any{"title": "Hello"}
	(&crud.CrudHandler{Entity: multiTenantPosts()}).InjectTenant(data, tenant.SetTenantID(context.Background(), "tenant-abc"))
	checkAnyEq(t, data["tenant_id"], "tenant-abc")
}

func TestCrudInjectTenant_NotMultiTenant(t *testing.T) {
	data := map[string]any{"title": "Hello"}
	(&crud.CrudHandler{Entity: entity.Define("posts", entity.EntityConfig{})}).InjectTenant(data, tenant.SetTenantID(context.Background(), "tenant-abc"))
	checkNoMapKey(t, data, "tenant_id")
}

func TestCrudApplyTenantScopeCount(t *testing.T) {
	req := httptest.NewRequest("GET", "/posts", nil).WithContext(tenant.SetTenantID(context.Background(), "tenant-xyz"))
	cb := query.Count("posts")
	(&crud.CrudHandler{Entity: multiTenantPosts()}).ApplyTenantScopeCount(cb, req)
	sqlStr, args := cb.Build()
	checkContains(t, sqlStr, "tenant_id = $")
	checkTruef(t, slices.Contains(args, any("tenant-xyz")), "args = %v", args)
}

func TestCrudApplySoftDeleteFilter(t *testing.T) {
	softDelete := entity.EntityConfig{Scope: &entity.ScopeConfig{SoftDelete: true}, Exposure: &entity.ExposureConfig{}}
	for _, tt := range []struct {
		name string
		cfg  entity.EntityConfig
		url  string
		want string
	}{
		{"soft delete scope filters deleted rows", softDelete, "/posts", "deleted_at IS NULL"},
		{"anonymous trashed=true keeps the filter", softDelete, "/posts?trashed=true", "deleted_at IS NULL"},
		{"entity without soft delete is untouched", entity.EntityConfig{}, "/posts", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			qb := query.Select("*").From("posts")
			(&crud.CrudHandler{Entity: entity.Define("posts", tt.cfg)}).ApplySoftDeleteFilter(qb, httptest.NewRequest("GET", tt.url, nil))
			sqlStr, _ := qb.Build()
			if tt.want == "" {
				checkNotContains(t, sqlStr, "deleted_at")
				return
			}
			checkContains(t, sqlStr, tt.want)
		})
	}
}

func TestCrudApplySoftDeleteFilterCount(t *testing.T) {
	cb := query.Count("posts")
	(&crud.CrudHandler{Entity: entity.Define("posts", entity.EntityConfig{Scope: &entity.ScopeConfig{SoftDelete: true}, Exposure: &entity.ExposureConfig{}})}).ApplySoftDeleteFilterCount(cb, httptest.NewRequest("GET", "/posts", nil))
	sqlStr, _ := cb.Build()
	checkContains(t, sqlStr, "deleted_at IS NULL")
}

// Exported helpers are also used outside read routes, including write pre-images.
// Malformed or ambiguous query input must never grant trashed visibility there.
func TestCrudApplySoftDeleteFiltersFailClosed(t *testing.T) {
	ch := &crud.CrudHandler{Entity: entity.Define("posts", entity.EntityConfig{Scope: &entity.ScopeConfig{SoftDelete: true}})}
	for _, raw := range []string{"trashed=true", "trashed=false", "trashed=%ZZ", "trashed=true&other=%ZZ", "trashed=true&trashed=false", "trashed=true&trashed=true", "trashed=true;other=x"} {
		t.Run(raw, func(t *testing.T) {
			req := authedTestUser(httptest.NewRequest(http.MethodGet, "/posts?"+raw, nil))
			qb, cb := query.Select("*").From("posts"), query.Count("posts")
			ch.ApplySoftDeleteFilter(qb, req)
			ch.ApplySoftDeleteFilterCount(cb, req)
			s1, _ := qb.Build()
			s2, _ := cb.Build()
			for _, s := range []string{s1, s2} {
				checkEq(t, strings.Contains(s, "deleted_at IS NULL"), raw != "trashed=true", s)
			}
		})
	}
}

func serveAuthedCrud(t *testing.T, h http.Handler, method, path, pathID string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var opts []reqOpt
	if body != nil {
		opts = append(opts, withJSON())
	}
	opts = append(opts, func(r *http.Request) {
		*r = *authedTestUser(r)
		r.SetPathValue("id", pathID)
	})
	return serveReq(t, h, method, path, body, opts...)
}

func mockPostsHandler(t *testing.T, fields ...schema.Field) (sqlmock.Sqlmock, *crud.CrudHandler) {
	t.Helper()
	db, mock := softMock(t)
	ch := crud.NewCrudHandler(entity.Define("posts", postsNoTS(fields...)), db)
	ch.Hooks = hook.NewHookRegistry()
	return mock, ch
}

func TestCrudCreate_SkipsReadOnlyFields(t *testing.T) {
	mock, ch := mockPostsHandler(t, reqStr("title"), schema.Field{Name: "status", Type: schema.String, ReadOnly: true})
	mock.ExpectBegin()
	mock.ExpectQuery(`INSERT INTO posts .*`).WithArgs(sqlmock.AnyArg(), sqlmock.AnyArg()).WillReturnRows(sqlmock.NewRows([]string{"id", "title", "status"}).AddRow("test-id", "Hello", ""))
	mock.ExpectCommit()
	wantStatus(t, serveAuthedCrud(t, ch.Create(), "POST", "/posts", "", map[string]any{"title": "Hello", "status": "published"}), http.StatusCreated)
}

func TestCrudCreate_SkipsHiddenFields(t *testing.T) {
	mock, ch := mockPostsHandler(t, reqStr("title"), schema.Field{Name: "internal_flag", Type: schema.String, Hidden: true})
	mock.ExpectBegin()
	mock.ExpectQuery(`INSERT INTO posts .*`).WithArgs(sqlmock.AnyArg(), sqlmock.AnyArg()).WillReturnRows(sqlmock.NewRows([]string{"id", "title"}).AddRow("test-id", "Hello"))
	mock.ExpectCommit()
	serveAuthedCrud(t, ch.Create(), "POST", "/posts", "", map[string]any{"title": "Hello", "internal_flag": "secret"})
}

func TestCrudCreate_ExecutesHooks(t *testing.T) {
	mock, ch := mockPostsHandler(t, reqStr("title"))
	var beforeCalled, afterCalled bool
	var beforeData map[string]any
	ch.Hooks.RegisterHook(hook.BeforeCreate, func(_ context.Context, data any) error {
		beforeCalled = true
		beforeData, _ = data.(map[string]any)
		return nil
	})
	ch.Hooks.RegisterHook(hook.AfterCreate, func(context.Context, any) error { afterCalled = true; return nil })
	mock.ExpectBegin()
	mock.ExpectQuery(`INSERT INTO posts .*`).WithArgs(sqlmock.AnyArg(), sqlmock.AnyArg()).WillReturnRows(sqlmock.NewRows([]string{"id", "title"}).AddRow("test-id", "Hello"))
	mock.ExpectCommit()
	serveAuthedCrud(t, ch.Create(), "POST", "/posts", "", map[string]any{"title": "Hello"})
	checkTrue(t, beforeCalled && afterCalled, "create hooks not called")
	checkFalsef(t, beforeData != nil && beforeData["title"] != "Hello", "beforeData = %v", beforeData)
}

func TestCrudCreate_BeforeCreateHookRejects(t *testing.T) {
	mock, ch := mockPostsHandler(t, reqStr("title"))
	ch.Hooks.RegisterHook(hook.BeforeCreate, func(context.Context, any) error { return fmt.Errorf("rejected by policy") })
	mock.ExpectBegin()
	mock.ExpectRollback()
	checkStatus(t, serveAuthedCrud(t, ch.Create(), "POST", "/posts", "", map[string]any{"title": "Hello"}), http.StatusBadRequest)
}

func TestCrudUpdate_ExecutesHooks(t *testing.T) {
	mock, ch := mockPostsHandler(t, strField("title"))
	var beforeCalled, afterCalled bool
	ch.Hooks.RegisterHook(hook.BeforeUpdate, func(context.Context, any) error { beforeCalled = true; return nil })
	ch.Hooks.RegisterHook(hook.AfterUpdate, func(context.Context, any) error { afterCalled = true; return nil })
	mock.ExpectBegin()
	mock.ExpectQuery(`SELECT id FROM posts WHERE .*`).WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow("p1"))
	mock.ExpectQuery(`UPDATE posts .*`).WithArgs(sqlmock.AnyArg(), sqlmock.AnyArg()).WillReturnRows(sqlmock.NewRows([]string{"id", "title"}).AddRow("p1", "Updated"))
	mock.ExpectCommit()
	serveAuthedCrud(t, ch.Update(), "PUT", "/posts/p1", "p1", map[string]any{"title": "Updated"})
	checkTrue(t, beforeCalled && afterCalled, "update hooks not called")
}

func TestCrudDelete_ExecutesHooks(t *testing.T) {
	mock, ch := mockPostsHandler(t, strField("title"))
	var beforeCalled, afterCalled bool
	ch.Hooks.RegisterHook(hook.BeforeDelete, func(context.Context, any) error { beforeCalled = true; return nil })
	ch.Hooks.RegisterHook(hook.AfterDelete, func(context.Context, any) error { afterCalled = true; return nil })
	mock.ExpectBegin()
	mock.ExpectQuery(`SELECT id FROM posts WHERE .*`).WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow("p1"))
	mock.ExpectExec(`DELETE FROM posts .*`).WithArgs(sqlmock.AnyArg()).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	serveAuthedCrud(t, ch.Delete(), "DELETE", "/posts/p1", "p1", nil)
	checkTrue(t, beforeCalled && afterCalled, "delete hooks not called")
}

func TestSqlDefault_StringEscapesSingleQuotes(t *testing.T) {
	for _, tt := range [][3]string{{"no quotes", "hello", "'hello'"}, {"single quote", "it's", "'it''s'"}, {"multiple quotes", "it's a test's result", "'it''s a test''s result'"}, {"empty string", "", "''"}} {
		t.Run(tt[0], func(t *testing.T) { checkEq(t, migrate.SQLDefault(schema.Field{Default: tt[1]}, DialectSQLite), tt[2]) })
	}
}

func TestSqlDefault_NonStringTypes(t *testing.T) {
	for _, tt := range []struct {
		name     string
		input    any
		expected string
	}{{"int", 42, "42"}, {"float", 3.14, "3.14"}, {"float below 1e-6", 1e-7, "1e-07"}, {"bool true", true, "1"}, {"bool false", false, "0"}} {
		t.Run(tt.name, func(t *testing.T) {
			checkEq(t, migrate.SQLDefault(schema.Field{Default: tt.input}, DialectSQLite), tt.expected)
		})
	}
}

func TestE2E_SoftDelete_ListFiltersDeleted(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		execSQL(t, db, `CREATE TABLE posts (id TEXT PRIMARY KEY, title TEXT NOT NULL, body TEXT DEFAULT '', status TEXT DEFAULT 'draft', author_id TEXT DEFAULT '', deleted_at TIMESTAMP DEFAULT NULL, created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP, updated_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP)`)
		must(t, err2(db.Exec("INSERT INTO posts (id, title) VALUES ($1, $2)", "p1", "Active Post")))
		must(t, err2(db.Exec("INSERT INTO posts (id, title, deleted_at) VALUES ($1, $2, $3)", "p2", "Deleted Post", time.Now().UTC().Format("2006-01-02T15:04:05Z"))))
		app := NewApp(WithDB(db))
		app.Entity("posts", entity.EntityConfig{Table: "posts", Scope: &entity.ScopeConfig{SoftDelete: true}, Exposure: pubExp(), Fields: []schema.Field{reqStr("title"), {Name: "body", Type: schema.Text}, strField("status"), strField("author_id")}})
		ta := TestHarness(t, app)
		defer ta.Close()
		resp := ta.Get("/posts").AssertStatus(t, http.StatusOK).AssertBodyContains(t, "Active Post")
		checkNotContains(t, resp.Body(), "Deleted Post")
		checkEq(t, unmarshalJSON[crud.ListResponse](t, []byte(resp.Body())).Total, 1)
		ta.Get("/posts/p1").AssertStatus(t, http.StatusOK)
		ta.Get("/posts/p2").AssertStatus(t, http.StatusNotFound)
		// Anonymous ?trashed=true must NOT expose soft-deleted rows.
		trashed := ta.Get("/posts?trashed=true").AssertStatus(t, http.StatusOK).AssertBodyContains(t, "Active Post")
		checkNotContains(t, trashed.Body(), "Deleted Post")
	})
}

func TestE2E_ReadOnlyFieldRejected(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		execSQL(t, db, `CREATE TABLE posts (id TEXT PRIMARY KEY, title TEXT NOT NULL, slug TEXT DEFAULT '', created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP, updated_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP)`)
		app := NewApp(WithDB(db))
		app.Entity("posts", entity.EntityConfig{Table: "posts", Fields: []schema.Field{reqStr("title"), {Name: "slug", Type: schema.String, ReadOnly: true}}})
		ta := harnessAs(t, app, "u1")
		defer ta.Close()
		ta.Post("/posts", map[string]string{"title": "Hello", "slug": "hacked-slug"}).AssertStatus(t, http.StatusCreated)
		var slug sql.NullString
		must(t, db.QueryRow("SELECT slug FROM posts LIMIT 1").Scan(&slug))
		checkFalse(t, slug.Valid && slug.String == "hacked-slug", "ReadOnly slug was written")
	})
}

func TestE2E_Hooks_CreateLifecycle(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		execSQL(t, db, `CREATE TABLE posts (id TEXT PRIMARY KEY, title TEXT NOT NULL, body TEXT DEFAULT '', status TEXT DEFAULT 'draft', author_id TEXT DEFAULT '', created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP, updated_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP)`)
		app := NewApp(WithDB(db))
		app.Entity("posts", entity.EntityConfig{Table: "posts", Fields: []schema.Field{reqStr("title"), {Name: "body", Type: schema.Text}, strField("status"), strField("author_id")}})
		var beforeCalled, afterCalled bool
		app.HookRegistry("posts").RegisterHook(hook.BeforeCreate, func(_ context.Context, data any) error {
			beforeCalled = true
			if m, ok := data.(map[string]any); ok {
				m["status"] = "auto-draft"
			}
			return nil
		})
		app.HookRegistry("posts").RegisterHook(hook.AfterCreate, func(context.Context, any) error { afterCalled = true; return nil })
		ta := harnessAs(t, app, "u1")
		defer ta.Close()
		resp := ta.Post("/posts", map[string]string{"title": "Hook Test"}).AssertStatus(t, http.StatusCreated)
		checkTrue(t, beforeCalled && afterCalled, "create hooks not called")
		checkEq(t, queryStr(t, db, "SELECT status FROM posts WHERE id = $1", extractIDFromResponse(t, resp)), "auto-draft")
	})
}

func TestE2E_MultiTenant_CRUDScoping(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		execSQL(t, db,
			`CREATE TABLE posts (id TEXT PRIMARY KEY, title TEXT NOT NULL, body TEXT DEFAULT '', status TEXT DEFAULT 'draft', author_id TEXT DEFAULT '', tenant_id TEXT DEFAULT '', created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP, updated_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP)`,
			`INSERT INTO posts (id, title, tenant_id) VALUES ('p1', 'Tenant A Post', 'tenant-a'), ('p2', 'Tenant B Post', 'tenant-b')`,
		)
		app := NewApp(WithDB(db))
		app.Router().Use(stubTenantFromHeaderMiddleware)
		app.Router().Use(tenant.TenantMiddleware("X-Tenant-ID"))
		app.Entity("posts", entity.EntityConfig{Table: "posts", Scope: &entity.ScopeConfig{MultiTenant: true}, Fields: []schema.Field{reqStr("title"), {Name: "body", Type: schema.Text}, strField("status"), strField("author_id")}})
		ta := harnessAs(t, app, "u1")
		defer ta.Close()
		resp := ta.Request(http.MethodGet, "/posts", nil).WithHeader("X-Tenant-ID", "tenant-a").Execute().AssertStatus(t, http.StatusOK)
		list := unmarshalJSON[crud.ListResponse](t, []byte(resp.Body()))
		checkEq(t, list.Total, 1)
		if len(list.Data) > 0 {
			checkAnyEq(t, list.Data[0]["title"], "Tenant A Post")
		}
		resp2 := ta.Request(http.MethodPost, "/posts", strings.NewReader(`{"title":"New Post"}`)).WithHeader("X-Tenant-ID", "tenant-a").WithHeader("Content-Type", "application/json").Execute().AssertStatus(t, http.StatusCreated)
		checkEq(t, queryStr(t, db, "SELECT tenant_id FROM posts WHERE id = $1", extractIDFromResponse(t, resp2)), "tenant-a")
	})
}

func TestE2E_SoftDelete_UsesTimestamp(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		execSQL(t, db, `CREATE TABLE posts (id TEXT PRIMARY KEY, title TEXT NOT NULL, deleted_at TIMESTAMP DEFAULT NULL, created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP, updated_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP)`)
		app := NewApp(WithDB(db))
		app.Entity("posts", entity.EntityConfig{Table: "posts", Scope: &entity.ScopeConfig{SoftDelete: true}, Fields: []schema.Field{reqStr("title")}})
		ta := harnessAs(t, app, "u1")
		defer ta.Close()
		id := extractIDFromResponse(t, ta.Post("/posts", map[string]string{"title": "Delete Test"}).AssertStatus(t, http.StatusCreated))
		var before, after sql.NullString
		_ = db.QueryRow("SELECT deleted_at FROM posts WHERE id = $1", id).Scan(&before)
		checkFalse(t, before.Valid, "deleted_at non-NULL before delete")
		ta.Delete("/posts/"+id).AssertStatus(t, http.StatusNoContent)
		must(t, db.QueryRow("SELECT deleted_at FROM posts WHERE id = $1", id).Scan(&after))
		wantTrue(t, after.Valid, "deleted_at not set")
		checkFalse(t, after.String == "NOW()", "deleted_at should be a real timestamp, not literal NOW()")
	})
}

func extractIDFromResponse(t *testing.T, resp *TestResponse) string {
	t.Helper()
	id, _ := respData(t, resp)["id"].(string)
	wantNeq(t, id, "", "missing id in response")
	return id
}

// seedUploadDB creates a posts table with an avatar TEXT column to receive
// the URL of the uploaded file.
func seedUploadDB(t *testing.T, db *sql.DB) {
	t.Helper()
	execSQL(t, db, `CREATE TABLE posts (id TEXT PRIMARY KEY, title TEXT NOT NULL, avatar TEXT DEFAULT '')`)
}

// uploadAppOnDB registers a posts entity with one Image field (avatar) on the
// given db and wires a LocalStorage backed by a temp directory.
func uploadAppOnDB(t *testing.T, db *sql.DB) (*App, string) {
	t.Helper()
	dir := t.TempDir()
	app := newSQLApp(t, db, WithoutDefaultMiddleware(), WithFileStorage(teststorage.New(t, dir)))
	app.Entity("posts", postsNoTS(reqStr("title"), schema.Field{Name: "avatar", Type: schema.Image}))
	return app, dir
}

// runUploadTest fans an upload test across both dialects. body receives the
// open db, the TestApp, and the local storage directory (for assertions on
// what got written to disk).
func runUploadTest(t *testing.T, body func(t *testing.T, db *sql.DB, ta *TestApp, dir string)) {
	t.Helper()
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		seedUploadDB(t, db)
		app, dir := uploadAppOnDB(t, db)
		body(t, db, harnessAs(t, app, "u1"), dir)
	})
}

// pngBytes is rest behind the PNG signature: an Image field sniffs its
// upload and takes only a raster image.
func pngBytes(rest string) string { return "\x89PNG\r\n\x1a\n" + rest }

// buildMultipartBody assembles a multipart form body. files map field name →
// (filename, content). values map name → string.
func buildMultipartBody(t *testing.T, files map[string][2]string, values map[string]string) (*bytes.Buffer, string) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for name, val := range values {
		mustf(t, mw.WriteField(name, val), "write field %q", name)
	}
	for name, fc := range files {
		fw, err := mw.CreateFormFile(name, fc[0])
		mustf(t, err, "create form file %q", name)
		mustf(t, err2(io.WriteString(fw, fc[1])), "write file %q", name)
	}
	mustf(t, mw.Close(), "close mw")
	return &buf, mw.FormDataContentType()
}

func sendMultipart(t *testing.T, ta *TestApp, method, path string, files map[string][2]string, values map[string]string) *TestResponse {
	t.Helper()
	body, ct := buildMultipartBody(t, files, values)
	return ta.Request(method, path, nil).WithHeader("Content-Type", ct).WithBody(body).Execute()
}

func TestUpload_Create_StoresFileAndPersistsURL(t *testing.T) {
	runUploadTest(t, func(t *testing.T, _ *sql.DB, ta *TestApp, dir string) {
		resp := sendMultipart(t, ta, http.MethodPost, "/posts", map[string][2]string{"avatar": {"hello.png", pngBytes("fake-png-bytes")}}, map[string]string{"title": "Hello"}).AssertStatus(t, http.StatusCreated)
		avatar, _ := respData(t, resp)["avatar"].(string)
		wantTruef(t, strings.HasPrefix(avatar, "uploads/posts/avatar/"), "avatar = %q", avatar)
		mustf(t, err2(readFile(filepath.Join(dir, avatar))), "expected stored file")
	})
}

func TestUpload_NoStorage_RejectsMultipart(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		seedUploadDB(t, db)
		app := newSQLApp(t, db, WithoutDefaultMiddleware())
		app.Entity("posts", postsNoTS(reqStr("title"), schema.Field{Name: "avatar", Type: schema.Image}))
		sendMultipart(t, harnessAs(t, app, "u1"), http.MethodPost, "/posts", map[string][2]string{"avatar": {"hello.png", pngBytes("fake")}}, map[string]string{"title": "Hello"}).AssertStatus(t, http.StatusBadRequest).AssertBodyContains(t, "no file storage configured")
	})
}

func TestUpload_MissingRequiredField_400(t *testing.T) {
	runUploadTest(t, func(t *testing.T, _ *sql.DB, ta *TestApp, _ string) {
		sendMultipart(t, ta, http.MethodPost, "/posts", map[string][2]string{"avatar": {"a.png", pngBytes("ok")}}, nil).AssertStatus(t, http.StatusBadRequest)
	})
}

func TestUpload_Update_ReplacesURL(t *testing.T) {
	runUploadTest(t, func(t *testing.T, db *sql.DB, ta *TestApp, dir string) {
		execSQL(t, db, "INSERT INTO posts(id, title, avatar) VALUES ('p1', 'Original', 'old-url')")
		sendMultipart(t, ta, http.MethodPut, "/posts/p1", map[string][2]string{"avatar": {"new.png", pngBytes("new-bytes")}}, map[string]string{"title": "Updated"}).AssertStatus(t, http.StatusOK)
		got := queryStr(t, db, "SELECT avatar FROM posts WHERE id = 'p1'")
		wantTruef(t, strings.HasPrefix(got, "uploads/posts/avatar/"), "avatar = %q", got)
		mustf(t, err2(readFile(filepath.Join(dir, got))), "expected new file on disk")
	})
}

func TestUpload_JSONStillWorks(t *testing.T) {
	runUploadTest(t, func(t *testing.T, _ *sql.DB, ta *TestApp, _ string) {
		const safe = "https://cdn.example.com/avatar.png"
		resp := ta.Post("/posts", map[string]any{"title": "JSON Path", "avatar": safe}).AssertStatus(t, http.StatusCreated)
		wantAnyEq(t, respData(t, resp)["avatar"], safe)
	})
}

func TestUpload_CoercesFormValues(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		execSQL(t, db, `CREATE TABLE posts (id TEXT PRIMARY KEY, title TEXT NOT NULL, views INTEGER, published BOOLEAN)`)
		app := newSQLApp(t, db, WithoutDefaultMiddleware(), WithFileStorage(teststorage.New(t, t.TempDir())))
		app.Entity("posts", postsNoTS(reqStr("title"), intField("views"), schema.Field{Name: "published", Type: schema.Bool}))
		sendMultipart(t, harnessAs(t, app, "u1"), http.MethodPost, "/posts", nil, map[string]string{"title": "Coerced", "views": "42", "published": "true"}).AssertStatus(t, http.StatusCreated)
		var views int
		var pub bool
		must(t, db.QueryRow("SELECT views, published FROM posts").Scan(&views, &pub))
		wantEq(t, views, 42)
		wantTrue(t, pub)
	})
}

// readFile reads a file from disk for assertion purposes.
func readFile(path string) ([]byte, error) { return os.ReadFile(path) }

// postsHandlerApp registers a posts entity with the given fields over db and
// returns the app with a fully wired CRUD handler (hooks + registry): the
// shape every test that drives a crud.CrudHandler directly needs. Shared by
// crud_upsert_test.go and typed_query_test.go.
func postsHandlerApp(t *testing.T, db *sql.DB, fields []schema.Field) (*App, *crud.CrudHandler) {
	t.Helper()
	app := newSQLApp(t, db, WithoutDefaultMiddleware())
	app.Entity("posts", postsNoTS(fields...))
	ent, _ := app.Registry.Get("posts")
	ch := crud.NewCrudHandler(ent, db)
	ch.Hooks = app.HookRegistry("posts")
	ch.Registry = app.Registry
	return app, ch
}

func runUpsertTest(t *testing.T, fn func(t *testing.T, db *sql.DB, app *App, ch *crud.CrudHandler)) {
	t.Helper()
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		createPostsTestTable(t, db)
		app, ch := postsHandlerApp(t, db, []schema.Field{reqStr("title"), {Name: "body", Type: schema.Text}})
		fn(t, db, app, ch)
	})
}

func TestUpsert_InsertOnNew(t *testing.T) {
	runUpsertTest(t, func(t *testing.T, db *sql.DB, _ *App, ch *crud.CrudHandler) {
		got, err := ch.UpsertOne(context.Background(), map[string]any{"id": "p1", "title": "hello", "body": "world"})
		mustf(t, err, "UpsertOne")
		wantAnyEq(t, got["title"], "hello")
		wantEq(t, queryInt(t, db, "SELECT COUNT(*) FROM posts"), 1)
	})
}

func TestUpsert_FiresHooks(t *testing.T) {
	runUpsertTest(t, func(t *testing.T, _ *sql.DB, app *App, ch *crud.CrudHandler) {
		var before, create, update int
		app.HookRegistry("posts").RegisterHook(hook.BeforeCreate, func(context.Context, any) error { before++; return nil })
		app.HookRegistry("posts").RegisterHook(hook.AfterCreate, func(context.Context, any) error { create++; return nil })
		app.HookRegistry("posts").RegisterHook(hook.AfterUpdate, func(context.Context, any) error { update++; return nil })
		must(t, err2(ch.UpsertOne(context.Background(), map[string]any{"id": "p1", "title": "first"})))
		must(t, err2(ch.UpsertOne(context.Background(), map[string]any{"id": "p1", "title": "second"})))
		wantTruef(t, before == 2 && create == 1 && update == 1, "hooks = %d/%d/%d, want 2/1/1", before, create, update)
	})
}

func TestUpsert_ValidationRollsBack(t *testing.T) {
	runUpsertTest(t, func(t *testing.T, db *sql.DB, _ *App, ch *crud.CrudHandler) {
		wantErr(t, err2(ch.UpsertOne(context.Background(), map[string]any{"id": "p1"})), "expected validation error")
		wantEq(t, queryInt(t, db, "SELECT COUNT(*) FROM posts"), 0)
	})
}

func TestUpsert_AutoGeneratesID(t *testing.T) {
	runUpsertTest(t, func(t *testing.T, _ *sql.DB, _ *App, ch *crud.CrudHandler) {
		got, err := ch.UpsertOne(context.Background(), map[string]any{"title": "auto"})
		must(t, err)
		id, _ := got["id"].(string)
		wantEq(t, len(id), 36, "UUID length")
	})
}

func TestUpsert_PreservesIDOnConflict(t *testing.T) {
	runUpsertTest(t, func(t *testing.T, _ *sql.DB, _ *App, ch *crud.CrudHandler) {
		must(t, err2(ch.UpsertOne(context.Background(), map[string]any{"id": "p1", "title": "v1"})))
		got, err := ch.UpsertOne(context.Background(), map[string]any{"id": "p1", "title": "v2"})
		must(t, err)
		wantAnyEq(t, got["id"], "p1")
	})
}

func TestUpsert_InjectsTenantID(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		execSQL(t, db, `CREATE TABLE posts (id TEXT PRIMARY KEY, title TEXT NOT NULL, tenant_id TEXT)`)
		app := newSQLApp(t, db, WithoutDefaultMiddleware())
		app.Entity("posts", entity.EntityConfig{Table: "posts", Scope: &entity.ScopeConfig{MultiTenant: true}, Fields: []schema.Field{reqStr("title")}}.WithTimestamps(false))
		ch := mustCrudHandler(t, app, "posts")
		must(t, err2(ch.UpsertOne(tenant.SetTenantID(context.Background(), "tenant-a"), map[string]any{"id": "p1", "title": "scoped"})))
		wantEq(t, queryStr(t, db, "SELECT tenant_id FROM posts WHERE id = 'p1'"), "tenant-a")
	})
}

func TestUpsert_UpdateOnExisting(t *testing.T) {
	runUpsertTest(t, func(t *testing.T, db *sql.DB, _ *App, ch *crud.CrudHandler) {
		must(t, err2(ch.UpsertOne(context.Background(), map[string]any{"id": "p1", "title": "v1", "body": "old"})))
		got, err := ch.UpsertOne(context.Background(), map[string]any{"id": "p1", "title": "v2", "body": "new"})
		must(t, err)
		wantAnyEq(t, got["title"], "v2")
		wantAnyEq(t, got["body"], "new")
		wantEq(t, queryInt(t, db, "SELECT COUNT(*) FROM posts WHERE id = 'p1'"), 1)
	})
}

func checkBulkWriteRollsBackInTx(t *testing.T, db *sql.DB, app *App, table, name string, op func(context.Context, *crud.CrudHandler) error) {
	t.Helper()
	execSQL(t, db, `DELETE FROM `+table, `INSERT INTO `+table+` (id, title) VALUES ('n1', 'keep')`)
	ch, err := app.CrudHandler(table)
	must(t, err)
	sentinel := errors.New("roll back")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err = app.InTx(ctx, func(ctx context.Context, _ *sql.Tx) error {
		if err := op(ctx, ch); err != nil {
			return err
		}
		return sentinel
	})
	checkErrIs(t, err, sentinel)
	var title string
	var deleted sql.NullString
	if err := db.QueryRow(`SELECT title, deleted_at FROM `+table+` WHERE id = 'n1'`).Scan(&title, &deleted); err != nil {
		t.Errorf("%s %s survived rollback: %v", table, name, err)
		return
	}
	checkTruef(t, title == "keep" && !deleted.Valid, "%s %s survived rollback: title=%q deleted=%v", table, name, title, deleted)
}

// A typed query's bulk writes run on the transaction in ctx: UpdateAll
// and DeleteAll inside App.InTx used the pool, so they committed (or, on
// SQLite, blocked) whatever the transaction's owner decided.
func TestBulkWritesJoinInTx(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		app := newSQLApp(t, db, WithoutDefaultMiddleware())
		app.Entity("bnotes", entity.EntityConfig{Table: "bnotes", Fields: strFields("title")}.WithTimestamps(false))
		app.Entity("bsoft", entity.EntityConfig{Table: "bsoft", Fields: strFields("title"), Scope: &entity.ScopeConfig{SoftDelete: true}}.WithTimestamps(false))
		execSQL(t, db, `CREATE TABLE bnotes (id TEXT PRIMARY KEY, title TEXT, deleted_at TIMESTAMP)`, `CREATE TABLE bsoft (id TEXT PRIMARY KEY, title TEXT, deleted_at TIMESTAMP)`)
		ops := map[string]func(context.Context, *crud.CrudHandler) error{
			"UpdateAll": func(ctx context.Context, ch *crud.CrudHandler) error {
				return err2(NewTypedQuery[struct{}](ch).UpdateAll(ctx, map[string]any{"title": "changed"}))
			},
			"DeleteAll": func(ctx context.Context, ch *crud.CrudHandler) error {
				return err2(NewTypedQuery[struct{}](ch).DeleteAll(ctx))
			},
		}
		for _, table := range []string{"bnotes", "bsoft"} {
			for name, op := range ops {
				checkBulkWriteRollsBackInTx(t, db, app, table, name, op)
			}
		}
		ch, err := app.CrudHandler("bnotes")
		must(t, err)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = app.InTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
			must(t, err2(tx.ExecContext(ctx, `INSERT INTO bnotes (id, title) VALUES ('n2', 'new')`)))
			n, err := NewTypedQuery[struct{}](ch).Count(ctx)
			checkTruef(t, err == nil && n == 2, "Count in tx = %d, %v", n, err)
			return errors.New("roll back")
		})
	})
}

type bigIntHookRow struct {
	Title string         `json:"title,omitempty"`
	Meta  map[string]any `json:"meta,omitempty"`
}

// A typed Before hook that edits a JSON field keeps the field's other
// numbers exact: the JSON round trip into map[string]any read
// 9007199254740993 as a float64, and the merge wrote 9007199254740992.
func TestTypedHookKeepsBigJSONInt(t *testing.T) {
	for _, phase := range []hook.HookType{hook.BeforeCreate, hook.BeforeUpdate} {
		app := NewApp(WithoutDefaultMiddleware())
		redact := func(_ context.Context, v *bigIntHookRow) error { delete(v.Meta, "secret"); return nil }
		OnBeforeCreate[bigIntHookRow](app, "rows", redact)
		OnBeforeUpdate[bigIntHookRow](app, "rows", redact)
		body := map[string]any{"title": "t", "meta": map[string]any{"externalId": int64(9007199254740993), "secret": "x", "ratio": 0.5}}
		must(t, app.HookRegistry("rows").ExecuteHooks(context.Background(), phase, body))
		meta := body["meta"].(map[string]any)
		checkNoMapKey(t, meta, "secret")
		checkAnyEq(t, meta["externalId"], int64(9007199254740993))
		checkAnyEq(t, meta["ratio"], 0.5)
		for _, n := range []json.Number{"9223372036854775809", "9007199254740993e0"} {
			b := map[string]any{"meta": map[string]any{"n": n, "secret": "x"}}
			must(t, app.HookRegistry("rows").ExecuteHooks(context.Background(), phase, b))
			checkEq(t, string(mustMarshalJSON(t, b["meta"].(map[string]any)["n"])), string(n))
		}
		checkAnyEq(t, body["title"], "t")
	}
}

// TestMapHookKeepsBigIntegers: a typed hook over a map type (the merge's
// marshal fallback) writes the payload's numbers back with their digits.
func TestMapHookKeepsBigIntegers(t *testing.T) {
	app := NewApp(WithoutDefaultMiddleware())
	OnBeforeCreate[map[string]any](app, "rows", func(_ context.Context, v *map[string]any) error { (*v)["title"] = "edited"; return nil })
	body := map[string]any{"title": "t", "external_id": int64(9007199254740993), "meta": map[string]any{"n": int64(9007199254740993)}}
	must(t, app.HookRegistry("rows").ExecuteHooks(context.Background(), hook.BeforeCreate, body))
	wantEq(t, string(mustMarshalJSON(t, body)), `{"external_id":9007199254740993,"meta":{"n":9007199254740993},"title":"edited"}`)
}

// A pivot insert refused by a constraint other than the link's own key
// is an error: it was swallowed as a racing duplicate, so SQLite
// committed the parent and reported a link that does not exist.
func TestPivotLinkConflictRollsBack(t *testing.T) {
	runCascadeTest(t, func(t *testing.T, db *sql.DB, _ *App, ta *TestApp) {
		execSQL(t, db,
			`CREATE UNIQUE INDEX article_tags_one_article ON article_tags (tag_id)`,
			`INSERT INTO users (id, name) VALUES ('u1', 'Ann')`,
			`INSERT INTO articles (id, title, author_id) VALUES ('a1', 'first', 'u1')`,
			`INSERT INTO tags (id, name) VALUES ('t1', 'go')`,
			`INSERT INTO article_tags (article_id, tag_id) VALUES ('a1', 't1')`,
		)
		checkEq(t, ta.Post("/articles", map[string]any{"id": "a2", "title": "second", "author_id": "u1", "tags": []any{"t1"}}).Status(), http.StatusConflict)
		checkEq(t, queryInt(t, db, `SELECT COUNT(*) FROM articles WHERE id = 'a2'`), 0)
		ta.Put("/articles/a1", map[string]any{"title": "first", "author_id": "u1", "tags": []any{"t1"}}).AssertStatus(t, http.StatusOK)
	})
}

// Another tenant's link does not stand in for the caller's: the
// existence check read the pivot unscoped, found tenant A's row and
// skipped tenant B's insert.
func TestPivotLinkScopedToTenant(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		app := newSQLApp(t, db, WithoutDefaultMiddleware())
		app.Entity("tags_sh", entity.EntityConfig{Table: "tags_sh", Fields: strFields("id", "name")}.WithTimestamps(false))
		app.Entity("posts_sh", entity.EntityConfig{Table: "posts_sh", Fields: strFields("id", "title"), Relations: []entity.Relation{entity.ManyToMany("tags", "tags_sh", "post_tags_tn", "post_id", "tag_id").WithCascadeWrite(true)}}.WithTimestamps(false))
		app.Entity("post_tags_tn", entity.EntityConfig{Table: "post_tags_tn", Scope: &entity.ScopeConfig{MultiTenant: true, TenantField: "tenant_id"}, PrimaryKey: []string{"tenant_id", "post_id", "tag_id"}, Fields: strFields("tenant_id", "post_id", "tag_id")}.WithTimestamps(false))
		execSQL(t, db,
			`CREATE TABLE posts_sh (id TEXT PRIMARY KEY, title TEXT)`,
			`CREATE TABLE tags_sh (id TEXT PRIMARY KEY, name TEXT)`,
			`CREATE TABLE post_tags_tn (tenant_id TEXT NOT NULL, post_id TEXT NOT NULL, tag_id TEXT NOT NULL, PRIMARY KEY (tenant_id, post_id, tag_id))`,
			`INSERT INTO posts_sh (id, title) VALUES ('p1', 'shared')`,
			`INSERT INTO tags_sh (id, name) VALUES ('t1', 'go')`,
			`INSERT INTO post_tags_tn (tenant_id, post_id, tag_id) VALUES ('tenant-a', 'p1', 't1')`,
		)
		harnessAs(t, app, "u1").AsTenant("tenant-b").Put("/posts_sh/p1", map[string]any{"title": "shared", "tags": []any{"t1"}}).AssertStatus(t, http.StatusOK)
		checkEq(t, queryInt(t, db, `SELECT COUNT(*) FROM post_tags_tn WHERE tenant_id = 'tenant-b' AND post_id = 'p1' AND tag_id = 't1'`), 1)
	})
}

// softdelete.SoftDelete stamped deleted_at with NOW(), which SQLite does
// not define, so the row stayed live there.
func TestSoftDeleteHelperBothDialects(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		execSQL(t, db, `CREATE TABLE sd_posts (id TEXT PRIMARY KEY, deleted_at TIMESTAMP)`, `INSERT INTO sd_posts (id) VALUES ('p1')`)
		mustf(t, softdelete.SoftDelete(context.Background(), db, "sd_posts", "p1"), "SoftDelete")
		var deleted sql.NullString
		must(t, db.QueryRow(`SELECT deleted_at FROM sd_posts WHERE id = 'p1'`).Scan(&deleted))
		checkTrue(t, deleted.Valid, "SoftDelete left the row live")
	})
}

// A link a concurrent request committed between the check and the insert
// is no error. The pivot's BeforeCreate hook stages that race: it commits
// the same row on another connection. The insert then runs under a
// savepoint, so the refused statement leaves the Postgres transaction
// usable for the recheck that finds the link. SQLite serializes writers,
// so the race cannot happen there.
func TestPivotLinkRaceIsNoError(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, dialect Dialect) {
		if dialect != DialectPostgres {
			t.Skip("SQLite serializes writers: no concurrent link")
		}
		schemaName := queryStr(t, db, `SELECT current_schema()`)
		dsn, err := resolvePostgresOnce()
		must(t, err)
		other, err := sql.Open("postgres", dsn)
		must(t, err)
		t.Cleanup(func() { other.Close() })
		app := newSQLApp(t, db, WithoutDefaultMiddleware())
		app.Entity("posts_rc", entity.EntityConfig{Table: "posts_rc", Fields: strFields("id", "title"), Relations: []entity.Relation{entity.ManyToMany("tags", "tags_rc", "post_tags_rc", "post_id", "tag_id").WithCascadeWrite(true)}}.WithTimestamps(false))
		app.Entity("tags_rc", entity.EntityConfig{Table: "tags_rc", Fields: strFields("id", "name")}.WithTimestamps(false))
		app.Entity("post_tags_rc", entity.EntityConfig{Table: "post_tags_rc", PrimaryKey: []string{"post_id", "tag_id"}, Fields: strFields("post_id", "tag_id")}.WithTimestamps(false))
		app.HookRegistry("post_tags_rc").RegisterHook(hook.BeforeCreate, func(ctx context.Context, _ any) error {
			if _, ok := TxFromContext(ctx); !ok {
				return errors.New("no transaction in the pivot create")
			}
			return err2(other.ExecContext(ctx, `INSERT INTO `+schemaName+`.post_tags_rc (post_id, tag_id) VALUES ('p1', 't1')`))
		})
		execSQL(t, db,
			`CREATE TABLE posts_rc (id TEXT PRIMARY KEY, title TEXT)`,
			`CREATE TABLE tags_rc (id TEXT PRIMARY KEY, name TEXT)`,
			`CREATE TABLE post_tags_rc (post_id TEXT NOT NULL, tag_id TEXT NOT NULL, PRIMARY KEY (post_id, tag_id))`,
			`INSERT INTO tags_rc (id, name) VALUES ('t1', 'go')`,
		)
		harnessAs(t, app, "u1").Post("/posts_rc", map[string]any{"id": "p1", "title": "x", "tags": []any{"t1"}}).AssertStatus(t, http.StatusCreated)
		checkEq(t, queryInt(t, db, `SELECT COUNT(*) FROM post_tags_rc WHERE post_id = 'p1'`), 1)
	})
}

// A number out of float64's range is refused, as json.Unmarshal refuses
// it, rather than landing as zero.
func TestHookJSONRefusesHugeNumber(t *testing.T) {
	var dest struct {
		Meta map[string]any `json:"meta"`
	}
	checkErrf(t, decodeHookJSON([]byte(`{"meta":{"x":1e400}}`), &dest), "decoded 1e400 as %v", dest.Meta["x"])
}

func TestParseDSL(t *testing.T) {
	got, err := dsl.ParseDSL(`posts.where(status="published", views>=10).include(author).order(created_at DESC).limit(5).after("cursor-1")`)
	mustf(t, err, "ParseDSL")
	wantEq(t, got.Entity, "posts")
	wantEq(t, len(got.Filters), 2)
	wantEq(t, got.Filters[0], dsl.DSLFilter{Field: "status", Operator: "=", Value: "published"})
	wantEq(t, got.Orders[0], dsl.DSLOrder{Field: "created_at", Direction: "DESC"})
	wantEq(t, got.Limit, 5)
	wantEq(t, got.After, "cursor-1")
}

func TestBuildDSLQuery(t *testing.T) {
	reg := NewRegistry()
	must(t, reg.Register(entity.Define("posts", entity.EntityConfig{Table: "posts", Fields: []schema.Field{strField("status"), intField("views"), {Name: "author_id", Type: schema.Relation, To: "users"}, {Name: "created_at", Type: schema.Timestamp}}})))
	qb, err := dsl.BuildDSLQuery(reg, `posts.where(status="published", views in [10, 20]).include(author).order(created_at DESC).limit(2)`)
	mustf(t, err, "BuildDSLQuery")
	sqlStr, args := qb.Build()
	wantEq(t, sqlStr, "SELECT id, status, views, author_id, created_at, updated_at FROM posts WHERE (status = $1) AND (views IN ($2, $3)) ORDER BY created_at DESC NULLS FIRST LIMIT $4")
	wantTruef(t, reflect.DeepEqual(args, []any{"published", int64(10), int64(20), 2}), "args = %#v", args)
}

func TestBuildDSLQueryRejectsUnknownField(t *testing.T) {
	reg := NewRegistry()
	must(t, reg.Register(entity.Define("posts", entity.EntityConfig{Fields: strFields("title")})))
	wantErr(t, err2(dsl.BuildDSLQuery(reg, `posts.where(missing="x")`)), "expected unknown field error")
}

func listCount(t *testing.T, ta *TestApp, path string) int {
	t.Helper()
	return len(includeListResp(t, ta, path).Data)
}

// An entity may declare stage beside stage_in (and status beside
// status_ne): every column stays reachable through the bracket form, and
// the bare key that reads two ways answers 400 on every surface instead
// of filtering whichever column the suffix rule picked. Registration
// used to refuse the pair, because before the bracket form one of the
// two columns could never be filtered.
func TestBracketFiltersReachCollidingFields(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		app := newSQLApp(t, db, WithoutDefaultMiddleware())
		app.Entity("rosters", entity.EntityConfig{Table: "rosters", Fields: []schema.Field{reqStr("name")}, Relations: []entity.Relation{entity.HasMany("members", "members", "roster_id")}}.WithTimestamps(false))
		mustf(t, app.TryEntity("members", entity.EntityConfig{Table: "members", Fields: []schema.Field{reqStr("roster_id"), strField("stage"), strField("stage_in")}}.WithTimestamps(false)), "colliding pair must register")
		mustAutoMigrate(t, db, app)
		execSQL(t, db, "INSERT INTO rosters(id, name) VALUES ('r1', 'one'), ('r2', 'two')", `INSERT INTO members(id, roster_id, stage, stage_in) VALUES ('m1', 'r1', 'a', 'Morning'), ('m2', 'r1', 'b', 'noon'), ('m3', 'r2', 'a', 'noon')`)
		ta := harnessAs(t, app, "u1")
		for _, tc := range []struct {
			path string
			want int
		}{
			{"/members?stage_in[eq]=noon", 2}, {"/members?stage_in%5Beq%5D=noon", 2}, {"/members?stage[in]=a", 2},
			{"/members?stage[in]=a,b", 3}, {"/members?stage[eq]=b", 1}, {"/members?stage=b", 1},
			{"/members?stage_in[eq]=noon&stage[eq]=a", 1}, {"/members?stage_in[like]=MORN", 1},
			{"/members?stage_in[eq]=noon&cursor=", 2}, {"/members?stage[in]=a&stream=true", 2},
			{"/rosters?members.stage_in[eq]=Morning", 1}, {"/rosters?members.stage[in]=b", 1}, {"/rosters?members.stage[in]=a", 2},
		} {
			checkEq(t, listCount(t, ta, tc.path), tc.want, tc.path)
		}
		for _, tc := range []struct {
			clause string
			want   int
		}{{"members(stage_in[eq]=noon)", 1}, {"members(stage[in]=a|b)", 2}, {"members(stage[in]=a|b,stage_in[eq]=noon)", 1}} {
			checkEq(t, len(includeList(t, ta, "/rosters/r1?include="+url.QueryEscape(tc.clause), "members")), tc.want, tc.clause)
		}
		for _, path := range []string{"/members?stage_in=noon", "/members?stage_in=noon&cursor=", "/members?stage_in=noon&stream=true", "/rosters?members.stage_in=noon", "/rosters/r1?include=" + url.QueryEscape("members(stage_in=noon)")} {
			resp := ta.Get(path)
			checkEq(t, resp.Status(), http.StatusBadRequest, path)
			checkContains(t, resp.Body(), "stage_in[eq]", path)
			checkContains(t, resp.Body(), "stage[in]", path)
		}
		for _, path := range []string{"/members?stage_in[within]=noon", "/rosters?members.stage_in[within]=noon", "/rosters/r1?include=" + url.QueryEscape("members(stage_in[within]=noon)")} {
			resp := ta.Get(path)
			checkEq(t, resp.Status(), http.StatusBadRequest, path)
			checkContains(t, resp.Body(), "within", path)
		}
	})
}

// GroupEntity registers the same colliding pair App.Entity does.
func TestGroupEntityAcceptsCollidingFilterKeys(t *testing.T) {
	app := atomicTestApp(t)
	app.GroupEntity(app.Group("/billing"), "invoices", entity.EntityConfig{Fields: strFields("status", "status_ne")})
}

// stubDeriver is an identity ImageDeriver: the options under test only store
// and route it, so the tests assert WHICH deriver a field resolves to, not
// what deriving does.
type stubDeriver struct{ id string }

func (stubDeriver) DeriveImage(context.Context, upload.Storage, []byte, string) (*file.ImageDerivatives, error) {
	return nil, nil
}

// WithImagePipeline sets the app-wide deriver; WithImagePipelineFor overrides
// it per (entity, field), because one config cannot describe both an avatar
// and a hero cover. A nil per-field deriver opts that field out entirely
// without disturbing the app-wide default, so "absent" and "explicitly none"
// have to stay distinguishable.
func TestWithImagePipeline_AppWideAndPerFieldOverride(t *testing.T) {
	app := NewApp(WithoutDefaultMiddleware(), WithImagePipeline(stubDeriver{"app-wide"}), WithImagePipelineFor("users", "avatar", stubDeriver{"avatars"}), WithImagePipelineFor("users", "banner", nil))
	wantTrue(t, app.imageDeriver != nil)
	checkEq(t, app.imageDeriver.(stubDeriver).id, "app-wide")
	fields := app.fieldImageDerivers["users"]
	wantMapKey(t, fields, "avatar")
	checkEq(t, fields["avatar"].(stubDeriver).id, "avatars")
	banner, present := fields["banner"]
	checkTrue(t, present, "nil override was dropped")
	checkTrue(t, banner == nil, "banner deriver should be nil")
	checkNoMapKey(t, fields, "nonexistent")
}

// The per-field map is built lazily, so registering an override without any
// app-wide default must not panic on a nil map.
func TestWithImagePipelineFor_WithoutAppWideDefault(t *testing.T) {
	app := NewApp(WithoutDefaultMiddleware(), WithImagePipelineFor("posts", "cover", stubDeriver{"covers"}))
	checkTrue(t, app.imageDeriver == nil)
	checkEq(t, app.fieldImageDerivers["posts"]["cover"].(stubDeriver).id, "covers")
}

var dangerousMediaURLs = []string{
	"javascript:alert(1)", "JAVASCRIPT:alert(1)", "data:text/html,<svg/onload=1>", "vbscript:msgbox(1)",
	"file:///etc/passwd", "blob:https://evil.example/123", "../../../etc/passwd", "//evil.example/x.png",
	"mailto:attacker@example.com", "https://example.com/%0d%0aX-Test:1", "view-source:https://example.com",
}

func TestUpload_JSONCreateRejectsUnsafeURL(t *testing.T) {
	for _, payload := range dangerousMediaURLs {
		t.Run(payload, func(t *testing.T) {
			runUploadTest(t, func(t *testing.T, db *sql.DB, ta *TestApp, _ string) {
				wantNeq(t, ta.Post("/posts", map[string]any{"title": "JSON", "avatar": payload}).Status(), http.StatusCreated)
				wantEq(t, queryInt(t, db, "SELECT COUNT(*) FROM posts"), 0)
			})
		})
	}
}

func TestUpload_JSONUpdateRejectsUnsafeURL(t *testing.T) {
	for _, payload := range dangerousMediaURLs {
		t.Run(payload, func(t *testing.T) {
			runUploadTest(t, func(t *testing.T, db *sql.DB, ta *TestApp, _ string) {
				execSQL(t, db, "INSERT INTO posts(id, title, avatar) VALUES ('p1', 'Original', 'safe.png')")
				wantNeq(t, ta.Put("/posts/p1", map[string]any{"title": "Updated", "avatar": payload}).Status(), http.StatusOK)
				wantEq(t, queryStr(t, db, "SELECT avatar FROM posts WHERE id = 'p1'"), "safe.png")
			})
		})
	}
}

type kwUser struct{ ID string }

func (u kwUser) GetID() string { return u.ID }

func kwApp(t *testing.T, db *sql.DB) *App {
	t.Helper()
	app := newSQLApp(t, db, WithoutDefaultMiddleware())
	app.Entity("kwitems", entity.EntityConfig{
		Fields:       []schema.Field{reqInt("order"), strField("group"), strField("user"), strField("end"), strField("desc"), {Name: "limit", Type: schema.Int, Unique: true}},
		Scope:        &entity.ScopeConfig{SoftDelete: true, OwnerField: "user", MultiTenant: true, TenantField: "end"},
		SearchFields: []string{"desc", "group"},
		Pagination:   &entity.PaginationConfig{CursorField: "order", MaxListLimit: 2},
		Relations:    []entity.Relation{entity.HasMany("lines", "order", "order")},
	}.WithTimestamps(false))
	app.Entity("order", entity.EntityConfig{Fields: strFields("order", "select"), Relations: []entity.Relation{entity.BelongsTo("item", "kwitems", "order")}, Exposure: &entity.ExposureConfig{Public: true}}.WithTimestamps(false))
	mustAutoMigrate(t, db, app)
	useIDHolderOwner(t)
	return app
}

// kwDo serves one request as user alice in tenant t1 and decodes the JSON
// body (nil when there is none), a record envelope's data unwrapped.
func kwDo(t *testing.T, app *App, method, path, body string) (int, map[string]any) {
	t.Helper()
	opts := []reqOpt{withCtx(func(c context.Context) context.Context {
		return tenant.SetTenantID(handler.SetUser(c, kwUser{ID: "alice"}), "t1")
	})}
	var b any
	if body != "" {
		b, opts = body, append(opts, withJSON())
	}
	rec := serveReq(t, app.Router(), method, path, b, opts...)
	var out map[string]any
	if s := strings.TrimSpace(rec.Body.String()); s != "" {
		mustf(t, json.Unmarshal([]byte(s), &out), "%s %s = %d: %s", method, path, rec.Code, s)
	}
	if data, ok := out["data"].(map[string]any); ok {
		out = data
	}
	wantFalsef(t, rec.Code >= 400, "%s %s = %d: %s", method, path, rec.Code, rec.Body.String())
	return rec.Code, out
}

func kwRows(t *testing.T, out map[string]any) []map[string]any {
	t.Helper()
	raw, ok := out["data"].([]any)
	wantTruef(t, ok, "list response has no data array: %v", out)
	rows := make([]map[string]any, len(raw))
	for i, r := range raw {
		rows[i] = r.(map[string]any)
	}
	return rows
}

func kwField(rows []map[string]any, f string) []string {
	out := make([]string, len(rows))
	for i, r := range rows {
		b, _ := json.Marshal(r[f])
		out[i] = string(b)
	}
	return out
}

func wantKWField(t *testing.T, app *App, path, field string, want ...string) map[string]any {
	t.Helper()
	_, list := kwDo(t, app, http.MethodGet, path, "")
	got := kwField(kwRows(t, list), field)
	wantTruef(t, slices.Equal(got, want), "GET %s %s = %v, want %v", path, field, got, want)
	return list
}

func walkKWCursor(t *testing.T, app *App) []string {
	t.Helper()
	var seen []string
	cursor := ""
	for range 4 {
		_, page := kwDo(t, app, http.MethodGet, "/kwitems?cursor="+url.QueryEscape(cursor), "")
		seen = append(seen, kwField(kwRows(t, page), "order")...)
		if more, _ := page["hasMore"].(bool); !more {
			break
		}
		cursor, _ = page["cursor"].(string)
	}
	return seen
}

func TestKeywordColumnsCRUD(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		app := kwApp(t, db)
		var ids []string
		for _, b := range []string{`{"order":3,"group":"g1","desc":"c","limit":30}`, `{"order":1,"group":"g1","desc":"a","limit":10}`, `{"order":2,"group":"g2","desc":"b","limit":20}`} {
			code, row := kwDo(t, app, http.MethodPost, "/kwitems", b)
			wantEq(t, code, http.StatusCreated)
			wantTruef(t, row["user"] == "alice" && row["end"] == "t1", "create did not stamp owner/tenant: %v", row)
			ids = append(ids, row["id"].(string))
		}
		_, got := kwDo(t, app, http.MethodGet, "/kwitems/"+ids[0], "")
		wantTruef(t, got["order"] == float64(3) && got["group"] == "g1" && got["user"] == "alice" && got["desc"] == "c", "get = %v", got)
		where := url.QueryEscape(`{"or":[{"field":"limit","op":"gte","value":"30"},{"field":"desc","op":"like","value":"A"}]}`)
		for _, tc := range []struct {
			path, field string
			want        []string
		}{
			{"/kwitems?sort=-order&page=1", "order", []string{"3", "2"}},
			{"/kwitems?group=g1&sort=desc", "desc", []string{`"a"`, `"c"`}},
			{"/kwitems?where=" + where + "&sort=-limit", "limit", []string{"30", "10"}},
			{"/kwitems?q=g2", "desc", []string{`"b"`}},
		} {
			wantKWField(t, app, tc.path, tc.field, tc.want...)
		}
		_, list := kwDo(t, app, http.MethodGet, "/kwitems?order[gt]=1&user=alice&end=t1&desc[in]=b,c", "")
		wantEq(t, len(kwRows(t, list)), 2)
		wantTruef(t, slices.Equal(walkKWCursor(t, app), []string{"1", "2", "3"}), "cursor walk failed")
		_, upd := kwDo(t, app, http.MethodPatch, "/kwitems/"+ids[1], `{"order":9,"group":"g9","desc":"z","limit":90}`)
		wantTruef(t, upd["order"] == float64(9) && upd["group"] == "g9" && upd["limit"] == float64(90), "patch = %v", upd)
		_, upd = kwDo(t, app, http.MethodPut, "/kwitems/"+ids[1], `{"order":8,"group":"g8","desc":"y","limit":80}`)
		wantTruef(t, upd["order"] == float64(8) && upd["desc"] == "y", "put = %v", upd)
		code, line := kwDo(t, app, http.MethodPost, "/order", `{"order":"`+ids[0]+`","select":"first"}`)
		wantEq(t, code, http.StatusCreated)
		_, inc := kwDo(t, app, http.MethodGet, "/kwitems/"+ids[0]+"?include=lines", "")
		lines := inc["lines"].([]any)
		wantTruef(t, len(lines) == 1 && lines[0].(map[string]any)["select"] == "first", "include=lines = %v", inc)
		wantKWField(t, app, "/kwitems?lines.select=first", "desc", `"c"`)
		_, list = kwDo(t, app, http.MethodGet, "/order?include=item&select=first", "")
		rows := kwRows(t, list)
		wantTruef(t, len(rows) == 1 && rows[0]["item"].(map[string]any)["desc"] == "c", "include=item = %v", rows)
		_, list = kwDo(t, app, http.MethodGet, "/kwitems?include=lines&sort=order", "")
		rows = kwRows(t, list)
		wantTruef(t, len(rows) == 2 && list["total"] == float64(3) && len(rows[1]["lines"].([]any)) == 1, "list with include = %v", list)
		code, _ = kwDo(t, app, http.MethodDelete, "/order/"+line["id"].(string), "")
		wantEq(t, code, http.StatusNoContent)
		code, _ = kwDo(t, app, http.MethodDelete, "/kwitems/"+ids[2], "")
		wantEq(t, code, http.StatusNoContent)
		wantKWField(t, app, "/kwitems?sort=order", "order", "3", "8")
		trashed := wantKWField(t, app, "/kwitems?trashed=true&sort=order", "order", "2", "3")
		wantAnyEq(t, trashed["total"], float64(3))
		code, _ = kwDo(t, app, http.MethodPost, "/kwitems/_batch", `{"items":[{"order":4,"group":"g4","desc":"d","limit":40}]}`)
		wantTrue(t, code < 300)
		wantKWField(t, app, "/kwitems?group=g4", "order", "4")
		rec := serveReq(t, app.Router(), http.MethodPost, "/kwitems", `{"order":5,"limit":40}`, withJSON(), withCtx(func(c context.Context) context.Context {
			return tenant.SetTenantID(handler.SetUser(c, kwUser{ID: "alice"}), "t1")
		}))
		wantStatus(t, rec, http.StatusConflict)
		wantContains(t, rec.Body.String(), `"limit"`)
	})
}

// walkCursor follows ?cursor= from the first page until hasMore is false and
// returns every id it saw, failing on a repeat or a walk that never ends.
func walkCursor(t *testing.T, ta *TestApp, path string, limit int) []string {
	t.Helper()
	return walkCursorField(t, ta, path, "id", limit)
}

// The setup docs/content/cursor-pagination.md recommends: timestamps on,
// keyset on created_at (alone, or with the id tiebreak). A time.Time used to
// reach the token as JSON text with its quotes, which SQLite compared as
// '"2026-…' and matched every row, so the walk never ended.
func TestCursorWalksCreatedAtKeyset(t *testing.T) {
	for _, tc := range []struct {
		name string
		pg   entity.PaginationConfig
	}{{"composite", entity.PaginationConfig{CursorFields: []string{"created_at", "id"}}}, {"single", entity.PaginationConfig{CursorField: "created_at"}}} {
		t.Run(tc.name, func(t *testing.T) {
			forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
				pg := tc.pg
				ta := migratedHarness(t, db, "notes", entity.EntityConfig{Table: "notes", Pagination: &pg, Fields: []schema.Field{reqStr("title")}}.WithTimestamps(true))
				for i := range 5 {
					ta.Post("/notes", map[string]any{"title": fmt.Sprintf("n%d", i)}).AssertStatus(t, http.StatusCreated)
				}
				wantEq(t, len(walkCursor(t, ta, "/notes", 2)), 5)
			})
		})
	}
}

// A cursor on created_at carries the last row's timestamp, in the layout
// crud stores (pagination.KeysetString, six fractional digits, UTC), and
// its key as the tiebreak, so SQLite compares the token against the
// stored text byte for byte.
func TestCursorTimestampInStoredLayout(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		ta := migratedHarness(t, db, "notes", entity.EntityConfig{Table: "notes", Pagination: &entity.PaginationConfig{CursorField: "created_at"}, Fields: []schema.Field{reqStr("title")}}.WithTimestamps(true))
		for i := range 3 {
			ta.Post("/notes", map[string]any{"title": fmt.Sprintf("n%d", i)}).AssertStatus(t, http.StatusCreated)
		}
		page := decodeCursorPage(t, ta.Get("/notes?cursor=&limit=1").Body())
		fields, err := pagination.DecodeMultiCursor(page.Cursor)
		wantTruef(t, err == nil && len(fields) == 2 && fields[0].Name == "created_at" && fields[1].Name == "id", "decode cursor: %+v, %v", fields, err)
		wantTruef(t, len(page.Data) == 1 && page.Data[0]["id"] == fields[1].Value, "cursor id mismatch")
		wantTruef(t, storedTimestamp.MatchString(fields[0].Value), "cursor created_at %q not in stored layout", fields[0].Value)
	})
}

var storedTimestamp = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}\.\d{6}Z$`)

// A whole-second time is where a trimming layout (RFC3339Nano) goes wrong:
// the cursor "…07Z" sorts after the stored "…07.500000Z" as text ('.' <
// 'Z'), so SQLite skipped the half-second row.
func TestCursorWalksWholeSecondTimes(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		ta := migratedHarness(t, db, "notes", entity.EntityConfig{Table: "notes", Pagination: &entity.PaginationConfig{CursorFields: []string{"created_at", "id"}}, Fields: []schema.Field{reqStr("title")}}.WithTimestamps(true))
		base := time.Date(2026, 10, 27, 7, 5, 7, 0, time.UTC)
		for i := range 5 {
			at := base.Add(time.Duration(i) * 500 * time.Millisecond).Format("2006-01-02T15:04:05.000000Z07:00")
			must(t, err2(db.Exec("INSERT INTO notes(id, title, created_at, updated_at) VALUES ($1, $2, $3, $3)", fmt.Sprintf("n%d", i), "t", at)))
		}
		wantEq(t, len(walkCursor(t, ta, "/notes", 1)), 5)
	})
}

// tieTicketsApp seeds n tickets whose status takes three values, inserted in
// shuffled id order so neither heap order nor rowid order matches the key.
func tieTicketsApp(t *testing.T, db *sql.DB, n int) (*TestApp, *crud.CrudHandler) {
	t.Helper()
	ta := migratedHarness(t, db, "tickets", entity.EntityConfig{Table: "tickets", Fields: []schema.Field{reqStr("status")}}.WithTimestamps(false))
	statuses := []string{"open", "closed", "pending"}
	for _, i := range rand.New(rand.NewSource(7)).Perm(n) {
		must(t, err2(db.Exec("INSERT INTO tickets(id, status) VALUES ($1, $2)", fmt.Sprintf("t%04d", i), statuses[i%len(statuses)])))
	}
	ch, err := ta.App.CrudHandler("tickets")
	must(t, err)
	return ta, ch
}

// walkOffset reads pages 1..pages of path (which carries its own query) and
// returns the ids in the order served.
func walkOffset(t *testing.T, ta *TestApp, path string, pages int) []string {
	t.Helper()
	var ids []string
	for p := 1; p <= pages; p++ {
		resp := ta.Get(fmt.Sprintf("%s&page=%d", path, p)).AssertStatus(t, http.StatusOK)
		body := unmarshalJSON[struct {
			Data []map[string]any `json:"data"`
		}](t, []byte(resp.Body()))
		for _, row := range body.Data {
			ids = append(ids, fmt.Sprint(row["id"]))
		}
	}
	return ids
}

func assertDistinct(t *testing.T, ids []string, want int) {
	t.Helper()
	seen := map[string]bool{}
	for _, id := range ids {
		seen[id] = true
	}
	wantTruef(t, len(ids) == want && len(seen) == want, "served %d ids, %d distinct, want %d", len(ids), len(seen), want)
}

// Sorting on a column with ties used to leave the order inside a tie to the
// planner: Postgres's top-N sort served some rows on two pages and others on
// none. The primary key now breaks every tie.
func TestOffsetSortOnTiesCoversAll(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		ta, _ := tieTicketsApp(t, db, 300)
		for _, path := range []string{"/tickets?sort=status&limit=10", "/tickets?sort=-status&limit=10", "/tickets?sort=status&limit=10&stream=true"} {
			assertDistinct(t, walkOffset(t, ta, path, 30), 300)
		}
	})
}

// With no ?sort= the list had no ORDER BY at all; it now pages in key order.
func TestOffsetNoSortPagesInKeyOrder(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		ta, _ := tieTicketsApp(t, db, 300)
		for _, path := range []string{"/tickets?limit=10", "/tickets?limit=10&stream=true"} {
			ids := walkOffset(t, ta, path, 30)
			assertDistinct(t, ids, 300)
			wantTruef(t, slices.IsSorted(ids), "%s not sorted", path)
		}
	})
}

// An entity with timestamps lists unsorted rows oldest first, the order
// they were written, not the order of their random ids.
func TestNoSortListsOldestFirst(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		ta := migratedHarness(t, db, "memos", entity.EntityConfig{Table: "memos", Fields: []schema.Field{reqStr("body")}})
		base, want := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), []string{"m9", "m3", "m7", "m1", "m5"}
		for i, id := range want {
			at := base.Add(time.Duration(i) * time.Minute).Format("2006-01-02T15:04:05.000000Z07:00")
			must(t, err2(db.Exec("INSERT INTO memos(id, body, created_at, updated_at) VALUES ($1, $2, $3, $3)", id, "x", at)))
		}
		for _, path := range []string{"/memos?limit=2", "/memos?limit=2&stream=true"} {
			wantTruef(t, slices.Equal(walkOffset(t, ta, path, 3), want), "%s order mismatch", path)
		}
	})
}

// ListAll (the admin list's reader) pages by Limit/Offset too.
func TestListAllSortOnTiesCoversAll(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		_, ch := tieTicketsApp(t, db, 300)
		var ids []string
		for p := range 30 {
			rows, err := ch.ListAll(context.Background(), crud.ListOptions{Sorts: []filter.ParsedSort{{Field: "status"}}, Limit: 10, Offset: p * 10})
			must(t, err)
			for _, row := range rows {
				ids = append(ids, fmt.Sprint(row["id"]))
			}
		}
		assertDistinct(t, ids, 300)
		type ticket struct {
			ID string `json:"id"`
		}
		ids = ids[:0]
		for p := range 30 {
			got, err := crud.NewTypedQuery[ticket](ch).Order(entity.NewStringColumn("status").Asc()).Limit(10).Offset(p * 10).Find(context.Background())
			must(t, err)
			for _, row := range got {
				ids = append(ids, row.ID)
			}
		}
		assertDistinct(t, ids, 300)
	})
}

// ListAll refuses a mistyped filter value the way the HTTP parser does.
func TestListAllFilterWrongTypeErrs(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		ch, err := typedFilterApp(t, db).App.CrudHandler("gauges")
		must(t, err)
		wantErrContains(t, err2(ch.ListAll(context.Background(), crud.ListOptions{Filters: []filter.ParsedFilter{{Field: "n", Op: filter.OpEq, Value: "abc"}}})), "not a valid int")
		rows, err := ch.ListAll(context.Background(), crud.ListOptions{Filters: []filter.ParsedFilter{{Field: "n", Op: filter.OpEq, Value: "5"}}})
		wantTruef(t, err == nil && len(rows) == 1, "n=5: %d rows, err=%v", len(rows), err)
	})
}

// typedFilterApp is an entity with one column of every type a filter value
// is checked against.
func typedFilterApp(t *testing.T, db *sql.DB) *TestApp {
	t.Helper()
	ta := migratedHarness(t, db, "gauges", entity.EntityConfig{
		Table: "gauges",
		Fields: []schema.Field{
			intField("n"), {Name: "ratio", Type: schema.Float}, {Name: "price", Type: schema.Decimal},
			{Name: "active", Type: schema.Bool}, {Name: "due", Type: schema.Date}, strField("status"), {Name: "payload", Type: schema.JSON},
		},
	}.WithTimestamps(true))
	ta.Post("/gauges", map[string]any{"n": 5, "ratio": 0.5, "price": "1.25", "active": true, "due": "2026-10-01", "status": "Open"}).AssertStatus(t, http.StatusCreated)
	return ta
}

// A value that is not of the column's type is a client error on both
// dialects. It used to reach the bind: Postgres answered 500 (22P02) and
// SQLite 200 with no rows.
func TestFilterValueWrongTypeIs400(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		ta := typedFilterApp(t, db)
		where := func(js string) string { return "where=" + url.QueryEscape(js) }
		for _, tc := range [][2]string{
			{"n=abc", "n"}, {"n_gt=1.5", "n"}, {"n_in=1,abc", "n"}, {"n_ne=1e3", "n"},
			{"ratio=abc", "ratio"}, {"ratio_gt=NaN", "ratio"}, {"price=0x10", "price"},
			{"active=yes", "active"}, {"active_in=true,maybe", "active"}, {"due=2026-13-45", "due"},
			{"created_at_gt=yesterday", "created_at"}, {"payload=not-json", "payload"}, {"payload_in=1,{", "payload"},
			{where(`{"field":"n","value":"abc"}`), "n"}, {where(`{"field":"n","op":"gt","value":"1.5"}`), "n"},
			{where(`{"field":"n","op":"in","values":["1","x"]}`), "n"}, {where(`{"field":"active","value":"yes"}`), "active"},
		} {
			resp := ta.Get("/gauges?" + tc[0])
			checkEq(t, resp.Status(), http.StatusBadRequest, tc[0])
			checkContains(t, resp.Body(), `\"`+tc[1]+`\"`, tc[0])
		}
		for _, q := range []string{"n=5", "n_gt=4", "n_in=5,6", "ratio_lt=1", "price=1.25", "active=true", "active=1", "due=2026-10-01", "created_at_gt=2020-01-01", "created_at_gt=2020-01-01T00:00:00Z"} {
			checkEq(t, listCount(t, ta, "/gauges?"+q), 1, q)
		}
	})
}

// A tampered cursor value on an integer key is refused like a filter value.
func TestCursorTamperedIntKeyIs400(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		ta := migratedHarness(t, db, "counters", entity.EntityConfig{Table: "counters", PrimaryKey: []string{"seq"}, Fields: []schema.Field{{Name: "seq", Type: schema.Int, AutoGenerate: schema.AutoIncrement, ReadOnly: true}, reqStr("label")}}.WithTimestamps(false))
		for i := range 3 {
			ta.Post("/counters", map[string]any{"label": fmt.Sprint(i)}).AssertStatus(t, http.StatusCreated)
		}
		ta.Get("/counters?cursor="+url.QueryEscape(pagination.EncodeCursor("seq", 1))+"&limit=1").AssertStatus(t, http.StatusOK)
		ta.Get("/counters?cursor="+url.QueryEscape(pagination.EncodeCursor("seq", "abc"))+"&limit=1").AssertStatus(t, http.StatusBadRequest)
	})
}

// _like is case-insensitive on both dialects, as ?q= is. Postgres LIKE used
// to be case-sensitive while SQLite's folded ASCII case.
func TestFilterLikeIgnoresCase(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		ta := typedFilterApp(t, db)
		for _, q := range []string{"status_like=open", "status_like=OPEN", "status_like=pE", "where=" + url.QueryEscape(`{"field":"status","op":"like","value":"oPEN"}`)} {
			checkEq(t, listCount(t, ta, "/gauges?"+q), 1, q)
		}
		checkEq(t, listCount(t, ta, "/gauges?status_like="+url.QueryEscape("o%n")), 0)
	})
}

// A field whose name ends in an operator suffix (opt_in, check_in) is a
// plain field when the cut name is not one. The top-level parser fell back
// to the whole name; ?include=rel(…) and ?rel.field= cut the suffix and
// refused the field as unknown.
func TestSuffixNamedFieldFiltersEverywhere(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		app := newSQLApp(t, db, WithoutDefaultMiddleware())
		app.Entity("rosters", entity.EntityConfig{Table: "rosters", Fields: []schema.Field{reqStr("name")}, Relations: []entity.Relation{entity.HasMany("members", "members", "roster_id")}}.WithTimestamps(false))
		app.Entity("members", entity.EntityConfig{Table: "members", Fields: []schema.Field{reqStr("roster_id"), {Name: "opt_in", Type: schema.Bool}, strField("check_in")}}.WithTimestamps(false))
		mustAutoMigrate(t, db, app)
		execSQL(t, db, "INSERT INTO rosters(id, name) VALUES ('r1', 'one'), ('r2', 'two')", "INSERT INTO members(id, roster_id, opt_in, check_in) VALUES ('m1', 'r1', TRUE, 'Morning'), ('m2', 'r1', FALSE, 'noon'), ('m3', 'r2', FALSE, 'noon')")
		ta := harnessAs(t, app, "u1")
		for _, tc := range []struct {
			path string
			want int
		}{{"/members?opt_in=true", 1}, {"/members?opt_in_in=true,false&check_in_like=noon", 2}, {"/rosters?members.opt_in=true", 1}, {"/rosters?members.check_in_like=MORN", 1}} {
			wantEq(t, listCount(t, ta, tc.path), tc.want, tc.path)
		}
		wantEq(t, len(includeList(t, ta, "/rosters/r1?include="+url.QueryEscape("members(opt_in=true,check_in_like=morn)"), "members")), 1)
		for _, path := range []string{"/rosters?members.opt_in=maybe", "/rosters/r1?include=" + url.QueryEscape("members(opt_in=maybe)")} {
			resp := ta.Get(path)
			checkEq(t, resp.Status(), http.StatusBadRequest, path)
			checkContains(t, resp.Body(), "not a valid bool", path)
		}
	})
}

// A Date keyset walks: the token carries the date the column holds, which
// the cursor check accepts. Both drivers read DATE as time.Time, and the
// token used to carry a full timestamp the Date check refused on page two.
func TestCursorWalksDateKeyset(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		ta := migratedHarness(t, db, "shifts", entity.EntityConfig{Table: "shifts", Pagination: &entity.PaginationConfig{CursorFields: []string{"due", "id"}}, Fields: []schema.Field{{Name: "due", Type: schema.Date, Required: true}}})
		for _, d := range []string{"2026-10-27", "2026-10-28", "2026-10-28", "2026-10-29"} {
			ta.Post("/shifts", map[string]any{"due": d}).AssertStatus(t, http.StatusCreated)
		}
		wantEq(t, len(walkCursor(t, ta, "/shifts", 1)), 4)
	})
}

// A Timestamp the client wrote is stored in the layout the cursor carries,
// so SQLite's text comparison orders the two alike. "...00Z" stored raw
// sorted after the token "...00.000000Z" and the walk repeated page one.
func TestCursorWalksClientTimestamps(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		ta := migratedHarness(t, db, "pings", entity.EntityConfig{Table: "pings", Pagination: &entity.PaginationConfig{CursorField: "at"}, Fields: []schema.Field{{Name: "at", Type: schema.Timestamp, Required: true}}})
		for _, at := range []string{"2026-10-27T00:00:00Z", "2026-10-27T02:00:01+02:00", "2026-10-27T00:00:02.5Z"} {
			ta.Post("/pings", map[string]any{"at": at}).AssertStatus(t, http.StatusCreated)
		}
		wantEq(t, len(walkCursor(t, ta, "/pings", 1)), 3)
	})
}

func wantNestedID(t *testing.T, path, wantID string) {
	t.Helper()
	runIncludeTest(t, func(t *testing.T, ta *TestApp) {
		env := includeListResp(t, ta, path)
		wantEq(t, env.Total, 1)
		wantAnyEq(t, env.Data[0]["id"], wantID)
	})
}

func TestNestedFilter_BelongsTo(t *testing.T)  { wantNestedID(t, "/posts?author.name=Alice", "p1") }
func TestNestedFilter_ManyToMany(t *testing.T) { wantNestedID(t, "/posts?tags.name=go", "p1") }

func TestNestedFilter_BelongsTo_Like(t *testing.T) {
	runIncludeTest(t, func(t *testing.T, ta *TestApp) {
		wantEq(t, includeListResp(t, ta, "/posts?author.name_like="+url.QueryEscape("Ali")).Total, 1)
		wantEq(t, includeListResp(t, ta, "/posts?author.name_like="+url.QueryEscape("A%")).Total, 0)
	})
}

func TestNestedFilter_HasMany_NoDuplication(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		seedBlogDB(t, db)
		execSQL(t, db, `INSERT INTO comments(id, body, post_id) VALUES ('c3', 'nice as well', 'p1')`)
		wantEq(t, includeListResp(t, harnessAs(t, nestedBlogApp(t, db), "u1"), "/posts?comments.body_like="+url.QueryEscape("nice")).Total, 1)
	})
}

func TestNestedFilter_UnknownRelation_400(t *testing.T) {
	wantIncludeBad(t, "/posts?bogus.name=alice", "bogus")
}
func TestNestedFilter_UnknownField_400(t *testing.T) {
	wantIncludeBad(t, "/posts?author.does_not_exist=x", "does_not_exist")
}
func TestNestedFilter_ExceedsMaxDepth_400(t *testing.T) {
	wantIncludeBad(t, "/posts?a.b.c.d.e.name=x", "too many relation hops")
}

func TestNestedFilter_MultiHop_2Hops(t *testing.T) {
	runIncludeTest(t, func(t *testing.T, ta *TestApp) {
		env := includeListResp(t, ta, "/posts?author.profile.bio_like="+url.QueryEscape("Alice"))
		wantEq(t, env.Total, 1)
		wantAnyEq(t, env.Data[0]["id"], "p1")
		wantEq(t, includeListResp(t, ta, "/posts?author.profile.bio_like="+url.QueryEscape("Bob")).Total, 0)
		wantEq(t, includeListResp(t, ta, "/comments?post.author.name=Alice").Total, 2)
	})
}

func TestNestedFilter_MultiHop_3Hops(t *testing.T) {
	runIncludeTest(t, func(t *testing.T, ta *TestApp) {
		wantEq(t, includeListResp(t, ta, "/comments?post.author.profile.bio_like="+url.QueryEscape("Alice")).Total, 2)
		wantEq(t, includeListResp(t, ta, "/comments?post.author.profile.bio_like="+url.QueryEscape("Nonexistent")).Total, 0)
	})
}

func TestNestedFilter_ComposesWithTopLevel(t *testing.T) {
	runIncludeTest(t, func(t *testing.T, ta *TestApp) {
		wantEq(t, includeListResp(t, ta, "/posts?author.name=Alice&title_like="+url.QueryEscape("Fir")).Total, 1)
	})
}

func TestNestedFilter_CustomPrimaryKey(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		app := newSQLApp(t, db, WithoutDefaultMiddleware())
		app.Registry.Register(entity.Define("publishers", entity.EntityConfig{Table: "publishers", PrimaryKey: []string{"pub_code"}, Fields: []schema.Field{reqStr("pub_code"), reqStr("name")}}.WithTimestamps(false)))
		app.Entity("books", entity.EntityConfig{Table: "books", Fields: []schema.Field{reqStr("title"), reqStr("publisher_id")}, Relations: []entity.Relation{entity.BelongsTo("publisher", "publishers", "publisher_id")}}.WithTimestamps(false))
		mustAutoMigrate(t, db, app)
		execSQL(t, db, "INSERT INTO publishers(pub_code, name) VALUES ('pub1', 'OReilly')", "INSERT INTO books(id, title, publisher_id) VALUES ('b1', 'Learning Go', 'pub1')")
		env := includeListResp(t, harnessAs(t, app, "u1"), "/books?publisher.name=OReilly")
		wantEq(t, env.Total, 1)
		wantAnyEq(t, env.Data[0]["id"], "b1")
	})
}

// TestNestedFilter_SelfReferencing tests filtering on a self-referencing relation (e.g. category -> parent category)
// where the parent table and relation table have the same name, verifying table aliasing prevents shadowing.
func TestNestedFilter_SelfReferencing(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		ta := migratedHarness(t, db, "categories", entity.EntityConfig{Table: "categories", Fields: []schema.Field{reqStr("name"), strField("parent_id")}, Relations: []entity.Relation{entity.BelongsTo("parent", "categories", "parent_id")}}.WithTimestamps(false))
		execSQL(t, db, "INSERT INTO categories(id, name, parent_id) VALUES ('c1', 'Electronics', NULL), ('c2', 'Laptops', 'c1'), ('c3', 'Apparel', NULL)")
		env := includeListResp(t, ta, "/categories?parent.name=Electronics")
		wantEq(t, env.Total, 1)
		wantAnyEq(t, env.Data[0]["id"], "c2")
	})
}

// TestNestedFilter_UnsupportedOp_ReturnsError asserts that in-process nested filters
// with unknown/unsupported operators return an error rather than silently defaulting to =.
func TestNestedFilter_UnsupportedOp_ReturnsError(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		seedBlogDB(t, db)
		ch, err := nestedBlogApp(t, db).CrudHandler("posts")
		must(t, err)
		q := NewTypedQuery[struct{ ID, Title string }](ch).WhereNested(NestedFilter{Relation: "author", Field: "name", Op: filter.FilterOp("invalid_op"), Value: "Alice"})
		wantErrContains(t, err2(q.Find(context.Background())), "unsupported operator")
	})
}

// "Open reads, gated writes", a blank Access.Read beside real Create/Update/
// Delete permissions, is the shape `gofastr generate` recommends in place of
// `public: true`, precisely because Public also grants anonymous writes.
//
// framework/crud enforces this correctly when a CrudHandler is exercised
// directly (see crud/open_read_gated_write_security_test.go). This test drives
// the same declaration through App, registration, route mounting, and the
// real middleware chain, which is what every generated app uses and what a
// user actually deploys.
func openReadGatedWriteApp(t *testing.T) *App {
	t.Helper()
	app := NewApp(WithConfig(AppConfig{Name: "gated", APIPrefix: "/api"}), WithDB(sqltest.OpenMemory(t)))
	app.Entity("users", EntityConfig{Fields: strFields("email"), Exposure: &entity.ExposureConfig{CRUD: new(true), Access: entity.AccessControl{Read: "users:read", Create: "users:write", Update: "users:write", Delete: "users:admin"}}})
	app.Entity("posts", EntityConfig{
		Fields:    []schema.Field{strField("title"), {Name: "author_id", Type: schema.Relation, To: "users"}},
		Relations: []entity.Relation{{Type: entity.RelManyToOne, Name: "author", Entity: "users", ForeignKey: []string{"author_id"}}},
		Scope:     &entity.ScopeConfig{SoftDelete: true},
		Exposure:  &entity.ExposureConfig{MCP: true, CRUD: new(true), Access: entity.AccessControl{Read: "", Create: "posts:write", Update: "posts:write", Delete: "posts:admin"}},
	})
	policy := access.NewRolePolicy()
	policy.Grant("admin", access.Wildcard)
	app.Use(access.Middleware(policy, access.RequestUserRoles))
	return app
}

func TestApp_OpenReadGatedWrite_AnonymousWritesRefused(t *testing.T) {
	app := openReadGatedWriteApp(t)
	defer covStartAndStop(t, app)()
	ta := TestHarness(t, app)
	wantEq(t, ta.Get("/api/posts").Status(), http.StatusOK)
	checkEq(t, ta.Post("/api/posts", map[string]any{"title": "anon"}).Status(), http.StatusForbidden)
	checkNotContains(t, ta.Get("/api/posts").Body(), "anon")
}

// A text column declared as an integer converts on apply: Postgres has no
// assignment cast from text, so the change carries its own.
func TestRetypeTextToInteger(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		ctx := context.Background()
		execSQL(t, db, `CREATE TABLE tallies (id TEXT PRIMARY KEY, n TEXT)`, `INSERT INTO tallies (id, n) VALUES ('a', '7')`)
		changes, err := migrate.DiffSchema(ctx, db, regWith(t, &entity.Entity{Config: entity.EntityConfig{Name: "tallies", Table: "tallies", Fields: []schema.Field{strField("id"), intField("n")}, PrimaryKey: []string{"id"}}}))
		must(t, err)
		mustf(t, err2(migrate.ApplySchemaDiffWithOptions(ctx, db, changes, migrate.ApplyOptions{AllowDestructive: true})), "apply")
		wantEq(t, queryInt(t, db, `SELECT n + 1 FROM tallies WHERE id = 'a'`), 8)
	})
}

type singleMapDecoder struct{ target *map[string]any }

func singleMap(target *map[string]any) *singleMapDecoder { return &singleMapDecoder{target: target} }

func (d *singleMapDecoder) UnmarshalJSON(raw []byte) error {
	var envelope struct {
		Data map[string]any `json:"data"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return err
	}
	*d.target = envelope.Data
	return nil
}

// softMock is a regexp-matching sqlmock whose expectations must all be
// met when the test ends.
func softMock(t *testing.T) (*sql.DB, sqlmock.Sqlmock) {
	t.Helper()
	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
	mustf(t, err, "sqlmock")
	t.Cleanup(func() { wantNoErrf(t, mock.ExpectationsWereMet(), "unfulfilled expectations"); db.Close() })
	return db, mock
}

const softUpdateSQL = `^UPDATE "posts" SET deleted_at = \$1 WHERE \(id = \$2\)$`

func TestSoftDelete(t *testing.T) {
	db, mock := softMock(t)
	mock.ExpectExec(softUpdateSQL).WithArgs(sqlmock.AnyArg(), "123").WillReturnResult(sqlmock.NewResult(0, 1))
	must(t, softdelete.SoftDelete(context.Background(), db, "posts", "123"))
}

func TestSoftRestore(t *testing.T) {
	db, mock := softMock(t)
	mock.ExpectExec(softUpdateSQL).WithArgs(nil, "123").WillReturnResult(sqlmock.NewResult(0, 1))
	must(t, softdelete.Restore(context.Background(), db, "posts", "123"))
}

func TestSoftForceDelete(t *testing.T) {
	db, mock := softMock(t)
	mock.ExpectExec(`DELETE FROM posts WHERE \(id = \$1\)`).WithArgs("123").WillReturnResult(sqlmock.NewResult(0, 1))
	must(t, softdelete.ForceDelete(context.Background(), db, "posts", "123"))
}

func TestSoftDeleteFilterExcludes(t *testing.T) {
	qb := query.Select("*").From("posts")
	softdelete.ApplySoftDeleteFilter(qb, false)
	sqlStr, _ := qb.Build()
	checkContains(t, sqlStr, "deleted_at IS NULL")
}

func TestSoftDeleteWithTrashed(t *testing.T) {
	qb := query.Select("*").From("posts")
	softdelete.ApplySoftDeleteFilter(qb, true)
	sqlStr, _ := qb.Build()
	checkNotContains(t, sqlStr, "deleted_at")
	checkTrue(t, softdelete.WithTrashed(httptest.NewRequest("GET", "/posts?trashed=true", nil)))
	checkFalse(t, softdelete.WithTrashed(httptest.NewRequest("GET", "/posts", nil)))
}

func TestSoftDeleteWithSoftDeleteConfig(t *testing.T) {
	ent := entity.Define("posts", entity.EntityConfig{})
	checkFalse(t, ent.Config.Scope.SoftDelete)
	softdelete.WithSoftDelete(ent)
	checkTrue(t, ent.Config.Scope.SoftDelete)
}

func TestTenantFilter(t *testing.T) {
	qb := query.Select("*").From("posts")
	tenant.ApplyTenantFilter(qb, "tenant-abc123")
	sqlStr, args := qb.Build()
	checkContains(t, sqlStr, "tenant_id = $")
	checkTruef(t, slices.Contains(args, any("tenant-abc123")), "args = %v", args)
}

func TestTenantFilterEmptyID(t *testing.T) {
	qb := query.Select("*").From("posts")
	tenant.ApplyTenantFilter(qb, "")
	sqlStr, _ := qb.Build()
	checkContains(t, sqlStr, "tenant_id")
}

func TestTenantMiddleware(t *testing.T) {
	var got string
	h := tenant.TenantMiddleware("X-Tenant-ID")(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { got = tenant.GetTenantID(r.Context()) }))
	serveReq(t, h, "GET", "/", nil, withCtx(func(c context.Context) context.Context { return handler.SetTenant(c, "tenant-456") }))
	checkEq(t, got, "tenant-456")
}

func TestTenantMiddlewareMissingHeader(t *testing.T) {
	var got string
	h := tenant.TenantMiddleware("X-Tenant-ID")(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { got = tenant.GetTenantID(r.Context()) }))
	serveReq(t, h, "GET", "/", nil)
	checkEq(t, got, "")
}

func TestTenantSetGetID(t *testing.T) {
	ctx := context.Background()
	checkEq(t, tenant.GetTenantID(ctx), "")
	checkEq(t, tenant.GetTenantID(tenant.SetTenantID(ctx, "tenant-789")), "tenant-789")
}

func TestTenantInjectID(t *testing.T) {
	data := map[string]any{"title": "Hello"}
	tenant.InjectTenantID(data, tenant.SetTenantID(context.Background(), "tenant-inject"))
	checkAnyEq(t, data["tenant_id"], "tenant-inject")
}

func TestTenantInjectIDEmpty(t *testing.T) {
	data := map[string]any{"title": "Hello"}
	tenant.InjectTenantID(data, context.Background())
	checkNoMapKey(t, data, "tenant_id")
}

func TestTenantDefaultConfig(t *testing.T) {
	checkEq(t, tenant.DefaultTenantConfig().Field, "tenant_id")
}

func TestTenantWithMultiTenant(t *testing.T) {
	ent := entity.Define("posts", entity.EntityConfig{})
	checkFalse(t, ent.Config.Scope.MultiTenant)
	tenant.WithMultiTenant(ent, tenant.TenantConfig{Field: "org_id"})
	checkTrue(t, ent.Config.Scope.MultiTenant)
}

func TestFilePathGeneration(t *testing.T) {
	p := file.GenerateFilePath("posts", "avatar", "photo.png")
	checkTruef(t, strings.HasPrefix(p, "uploads/posts/avatar/"), "path = %s", p)
	checkTruef(t, strings.HasSuffix(p, ".png"), "path = %s", p)
	checkNotContains(t, p, "..")
}

func TestFilePathSanitizes(t *testing.T) {
	for _, tt := range []struct {
		name, filename string
		bad            []string
	}{
		{"path traversal", "../../../etc/passwd", []string{"..", "/etc"}},
		{"null bytes", "file\x00name.txt", []string{"\x00"}},
		{"hidden file", ".htaccess", []string{"/.htaccess"}},
		{"mixed separators", "path\\to/file.png", []string{"\\"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			p := file.GenerateFilePath("posts", "file", tt.filename)
			for _, bad := range tt.bad {
				checkNotContains(t, p, bad)
			}
		})
	}
}

func TestFilePathMultipleFiles(t *testing.T) {
	p1 := file.GenerateFilePath("posts", "avatar", "photo.png")
	time.Sleep(time.Microsecond)
	checkTrue(t, p1 != file.GenerateFilePath("posts", "avatar", "photo.png"), "expected unique paths")
}

func TestFileFieldProcess(t *testing.T) {
	ff, err := file.ProcessFileField(context.Background(), &mockStorage{}, strings.NewReader("hello world file content"), "document.txt", "posts", "attachment")
	must(t, err)
	checkEq(t, ff.Filename, "document.txt")
	checkTruef(t, ff.Size >= 0, "size = %d", ff.Size)
	checkTruef(t, strings.HasPrefix(ff.StorageRef, "uploads/posts/attachment/"), "ref = %s", ff.StorageRef)
}

func TestFileFieldDeleteNil(t *testing.T) {
	store := &mockStorage{}
	wantNoErrf(t, file.DeleteFileField(context.Background(), store, nil), "nil FileField")
	wantNoErrf(t, file.DeleteFileField(context.Background(), store, &file.FileField{}), "empty StorageRef")
}

func TestFileFieldDeleteWithRef(t *testing.T) {
	store := &mockStorage{}
	wantNoErrf(t, file.DeleteFileField(context.Background(), store, &file.FileField{StorageRef: "uploads/test/file.txt"}), "delete")
	checkEq(t, store.deletedKey, "uploads/test/file.txt")
}

func TestFileFieldProcessNilStorage(t *testing.T) {
	checkErr(t, err2(file.ProcessFileField(context.Background(), nil, strings.NewReader("test"), "test.txt", "posts", "file")), "nil storage")
}

func TestFileFieldDeleteNilStorage(t *testing.T) {
	checkErr(t, file.DeleteFileField(context.Background(), nil, &file.FileField{StorageRef: "test"}), "nil storage")
}

type mockStorage struct{ savedKey, savedData, deletedKey string }

func (m *mockStorage) Save(_ context.Context, key string, r io.Reader) error {
	m.savedKey = key
	buf := make([]byte, 1024)
	n, _ := r.Read(buf)
	m.savedData = string(buf[:n])
	return nil
}
func (m *mockStorage) Delete(_ context.Context, key string) error         { m.deletedKey = key; return nil }
func (m *mockStorage) Get(context.Context, string) (io.ReadCloser, error) { return nil, nil }
func (m *mockStorage) Exists(context.Context, string) (bool, error)       { return false, nil }

func joinTitles(rows []map[string]any) string {
	out := make([]string, len(rows))
	for i, r := range rows {
		out[i] = fmt.Sprint(r["title"])
	}
	return strings.Join(out, ",")
}

func readNullOrderHTTP(t *testing.T, ta *TestApp, path string) string {
	t.Helper()
	return joinTitles(includeListResp(t, ta, path).Data)
}

func readNullOrderTyped(t *testing.T, ch *crud.CrudHandler, order entity.Order) string {
	t.Helper()
	type row struct {
		Title string `json:"title"`
	}
	found, err := crud.NewTypedQuery[row](ch).Order(order).Find(context.Background())
	must(t, err)
	out := make([]string, len(found))
	for i, r := range found {
		out[i] = r.Title
	}
	return strings.Join(out, ",")
}

func readNullOrderDSL(t *testing.T, app *App, db *sql.DB, dir string) string {
	t.Helper()
	qb, err := dsl.BuildDSLQuery(app.Registry, "posts.order(views "+dir+")")
	must(t, err)
	stmt, args := qb.Build()
	rows, err := db.QueryContext(context.Background(), stmt, args...)
	must(t, err)
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id, title string
		var v sql.NullInt64
		must(t, rows.Scan(&id, &title, &v))
		out = append(out, title)
	}
	must(t, rows.Err())
	return strings.Join(out, ",")
}

// Every read surface that takes a sort orders a nullable column the same
// way on SQLite and Postgres: nulls last ascending, first descending.
func TestSortNullOrderMatchesAcrossDialects(t *testing.T) {
	const asc, desc = "two,ten,none", "none,ten,two"
	views := entity.NewIntColumn("views")
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		app := sqlTestApp(t, db, "posts", entity.EntityConfig{Table: "posts", Exposure: pubExp(), Fields: []schema.Field{reqStr("title"), intField("views")}}.WithTimestamps(false))
		mustAutoMigrate(t, db, app)
		ta := TestHarness(t, app)
		for _, body := range []map[string]any{{"title": "ten", "views": 10}, {"title": "none"}, {"title": "two", "views": 2}} {
			ta.Post("/posts", body).AssertStatus(t, http.StatusCreated)
		}
		ch := app.MustCrudHandler("posts")
		listAll := func(s filter.ParsedSort) string {
			rows, err := ch.ListAll(context.Background(), crud.ListOptions{Sorts: []filter.ParsedSort{s}})
			must(t, err)
			return joinTitles(rows)
		}
		for _, tc := range []struct{ label, got, want string }{
			{"offset asc", readNullOrderHTTP(t, ta, "/posts?sort=views"), asc},
			{"offset desc", readNullOrderHTTP(t, ta, "/posts?sort=-views"), desc},
			{"stream asc", readNullOrderHTTP(t, ta, "/posts?sort=views&stream=true"), asc},
			{"stream desc", readNullOrderHTTP(t, ta, "/posts?sort=-views&stream=true"), desc},
			{"ListAll asc", listAll(filter.ParsedSort{Field: "views"}), asc},
			{"ListAll desc", listAll(filter.ParsedSort{Field: "views", Desc: true}), desc},
			{"TypedQuery asc", readNullOrderTyped(t, ch, views.Asc()), asc},
			{"TypedQuery desc", readNullOrderTyped(t, ch, views.Desc()), desc},
			{"dsl asc", readNullOrderDSL(t, app, db, "ASC"), asc},
			{"dsl desc", readNullOrderDSL(t, app, db, "DESC"), desc},
		} {
			checkEq(t, tc.got, tc.want, tc.label)
		}
		groups, err := ch.GroupCountAll(context.Background(), "views", crud.ListOptions{}, 0)
		must(t, err)
		got := make([]string, len(groups))
		for i, g := range groups {
			got[i] = fmt.Sprint(g.Value)
		}
		checkEq(t, strings.Join(got, ","), "2,10,<nil>")
	})
}

// App pre-flight: an endpoint whose MCP tool name equals one of the
// entity's move tools is refused before anything registers, the same
// guard that holds the five CRUD tool names. A System move claims no tool
// name, so its spelling stays free.
func TestAppEndpointCollidingWithMoveTool(t *testing.T) {
	app := atomicTestApp(t)
	noop := http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})
	tool := func(context.Context, map[string]any) (any, error) { return nil, nil }
	err := app.TryEntity("invoices", EntityConfig{Table: "invoices", Fields: statesAuditFields(), States: statesAuditStates(), Exposure: &entity.ExposureConfig{MCP: true}, Endpoints: []entity.Endpoint{{Method: "POST", Path: "/resend", Name: "invoices_pay", MCP: true, Handler: noop, MCPHandler: tool}}})
	wantErrContains(t, err, `MCP tool name "invoices_pay" is already claimed`)
	wantErr(t, err2(app.Registry.Get("invoices")), "rejected entity remained in registry")
	mustf(t, app.TryEntity("invoices", EntityConfig{Table: "invoices", Fields: statesAuditFields(), States: withSystemMove(statesAuditStates()), Exposure: &entity.ExposureConfig{MCP: true}, Endpoints: []entity.Endpoint{{Method: "POST", Path: "/flag", Name: "invoices_mark_overdue", MCP: true, Handler: noop, MCPHandler: tool}}}), "System move tool name should stay free")
	for _, name := range []string{"invoices_mark_overdue", "invoices_pay", "invoices_void"} {
		wantTruef(t, app.MCP.HasTool(name), "tool %q missing", name)
	}
}

// withSystemMove adds the System move whose flat tool name the retry uses.
func withSystemMove(st *entity.StatesConfig) *entity.StatesConfig {
	st.Transitions = append(st.Transitions, entity.Transition{Key: "mark_overdue", From: []string{"open"}, To: "void", System: true})
	return st
}

// GroupEntity runs the same preflight before it registers anything: a
// grouped endpoint on the generated transition route, or one whose tool
// name a namespaced move tool claims, is refused with the registry, the
// router and the MCP server untouched.
func TestGroupEntityPreflightBeforeRegister(t *testing.T) {
	noop := http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})
	tool := func(context.Context, map[string]any) (any, error) { return nil, nil }
	for name, ep := range map[string]entity.Endpoint{
		"route": {Method: "POST", Path: "{id}/transitions/{key}", Handler: noop},
		"tool":  {Method: "POST", Path: "/resend", Name: "invoices.pay", MCP: true, Handler: noop, MCPHandler: tool},
	} {
		t.Run(name, func(t *testing.T) {
			app := atomicTestApp(t)
			g, routes := app.Group("/v1", routegroup.WithMCPNamespace("billing")), len(app.router.Routes())
			mustPanic(t, func() {
				app.GroupEntity(g, "invoices", EntityConfig{Table: "invoices", Fields: statesAuditFields(), States: statesAuditStates(), Exposure: &entity.ExposureConfig{MCP: true}, Endpoints: []entity.Endpoint{ep}})
			})
			wantErr(t, err2(app.Registry.GetVersioned("invoices", "/v1")), "refused entity remained")
			wantEq(t, len(app.router.Routes()), routes)
			wantFalse(t, app.MCP.HasTool("billing.invoices.list"), "refused entity registered MCP tools")
		})
	}
}

// The refusals run against each dialect's SQL: a PUT that changes the
// state field answers 422, a PUT writing the stored value back passes, and
// a move whose From no longer holds the stored value answers 409 with the
// first move's state and stamp left in place.
func TestStatesRefusalsPerDialect(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, dialect Dialect) {
		ta := TestHarness(t, statesAuditApp(t, db))
		id := extractIDFromResponse(t, ta.Post("/invoices", map[string]any{"number": "INV-1", "status": "open"}).AssertStatus(t, 201))
		ta.Put("/invoices/"+id, map[string]any{"number": "INV-1", "status": "paid"}).AssertStatus(t, 422)
		ta.Put("/invoices/"+id, map[string]any{"number": "INV-2", "status": "open"}).AssertStatus(t, 200)
		ta.Post("/invoices/"+id+"/transitions/pay", map[string]any{}).AssertStatus(t, 200)
		ta.Post("/invoices/"+id+"/transitions/pay", map[string]any{}).AssertStatus(t, 409)
		q := "SELECT status, paid_on FROM invoices WHERE id = ?"
		if dialect == migrate.DialectPostgres {
			q = "SELECT status, paid_on FROM invoices WHERE id = $1"
		}
		var status string
		var paidOn sql.NullString
		must(t, db.QueryRow(q, id).Scan(&status, &paidOn))
		wantTruef(t, status == "paid" && paidOn.Valid && paidOn.String != "", "status=%q paid_on=%+v", status, paidOn)
	})
}

// Two moves of one record on two Postgres connections: the winner commits
// after the loser read "open" and before its UPDATE, and the loser's
// statement, pinned to From, matches zero rows under READ COMMITTED and
// answers a typed conflict naming the winner's state. (SQLite's version of
// the race, which fails the write with SQLITE_BUSY, is in crud.)
func TestStatesMoveRacePostgres(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, dialect Dialect) {
		if dialect != migrate.DialectPostgres {
			t.Skip("SQLite's race is TestRunTransitionSQLiteBusyConflict in framework/crud")
		}
		db.SetMaxOpenConns(2)
		app := statesAuditApp(t, db)
		h, err := app.CrudHandler("invoices")
		must(t, err)
		created, err := h.CreateOne(context.Background(), map[string]any{"number": "INV-1", "status": "open"})
		must(t, err)
		id := created["id"].(string)
		var raced bool
		var winner error
		app.HookRegistry("invoices").RegisterHook(hook.BeforeUpdate, func(ctx context.Context, _ any) error {
			if crud.TransitionFromContext(ctx) != "pay" || raced {
				return nil
			}
			raced = true
			_, winner = h.RunTransition(context.Background(), id, "void")
			return nil
		})
		_, err = h.RunTransition(context.Background(), id, "pay")
		must(t, winner)
		tce, ok := errors.AsType[*crud.TransitionConflictError](err)
		wantTruef(t, ok && tce.Current == "void", "losing move = %v", err)
		var status string
		var paidOn sql.NullString
		must(t, db.QueryRow("SELECT status, paid_on FROM invoices WHERE id = $1", id).Scan(&status, &paidOn))
		wantTruef(t, status == "void" && !paidOn.Valid, "stored %q paid_on %v", status, paidOn)
	})
}

// WithStripUploadMetadata reaches every CRUD handler the app builds, the
// way WithImagePipeline does.
func TestWithStripUploadMetadataReachesHandlers(t *testing.T) {
	wantTrue(t, NewApp(WithoutDefaultMiddleware(), WithStripUploadMetadata()).stripUploadMetadata)
	wantFalse(t, NewApp(WithoutDefaultMiddleware()).stripUploadMetadata)
}
