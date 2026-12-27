package framework

import (
	"bytes"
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
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/a2a"
	"github.com/DonaldMurillo/gofastr/core/fanout"
	"github.com/DonaldMurillo/gofastr/core/featureflag"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/hostenv"
	"github.com/DonaldMurillo/gofastr/core/mcp"
	"github.com/DonaldMurillo/gofastr/core/middleware"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/core/upload"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/cron"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/event"
	"github.com/DonaldMurillo/gofastr/framework/hook"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
	"github.com/DonaldMurillo/gofastr/framework/owner"
	"github.com/DonaldMurillo/gofastr/framework/ratelimit"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
	"github.com/DonaldMurillo/gofastr/internal/clientip"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
)

func strField(name string) schema.Field { return schema.Field{Name: name, Type: schema.String} }
func reqStr(name string) schema.Field {
	return schema.Field{Name: name, Type: schema.String, Required: true}
}
func intField(name string) schema.Field { return schema.Field{Name: name, Type: schema.Int} }
func reqInt(name string) schema.Field {
	return schema.Field{Name: name, Type: schema.Int, Required: true}
}
func pubExp() *entity.ExposureConfig    { return &entity.ExposureConfig{Public: true} }
func pubCRUD() *entity.ExposureConfig   { return &entity.ExposureConfig{CRUD: new(true), Public: true} }
func noCRUDExp() *entity.ExposureConfig { return &entity.ExposureConfig{CRUD: new(false)} }

func strFields(names ...string) []schema.Field {
	out := make([]schema.Field, len(names))
	for i, n := range names {
		out[i] = strField(n)
	}
	return out
}

func regWith(t testing.TB, ents ...*entity.Entity) *Registry {
	t.Helper()
	reg := NewRegistry()
	for _, e := range ents {
		must(t, reg.Register(e))
	}
	return reg
}

func sqlTestApp(t testing.TB, db *sql.DB, name string, cfg entity.EntityConfig) *App {
	t.Helper()
	app := newSQLApp(t, db, WithoutDefaultMiddleware())
	app.Entity(name, cfg)
	return app
}

func queryStr(t testing.TB, db *sql.DB, q string, args ...any) string {
	t.Helper()
	var s string
	mustf(t, db.QueryRow(q, args...).Scan(&s), "queryStr %q", q)
	return s
}

func respData(t testing.TB, resp *TestResponse) map[string]any {
	t.Helper()
	return unmarshalJSON[struct {
		Data map[string]any `json:"data"`
	}](t, []byte(resp.Body())).Data
}

func mustCrudHandler(t testing.TB, a *App, name string) *crud.CrudHandler {
	t.Helper()
	e, err := a.Registry.Get(name)
	must(t, err)
	ch, err := a.CrudHandlerForEntity(e)
	must(t, err)
	return ch
}

func wantValidationErr(t testing.TB, err error, label string) {
	t.Helper()
	var ve *crud.ValidationError
	checkTruef(t, errors.As(err, &ve), "%s: err = %v; want *crud.ValidationError", label, err)
}

func waitUntil(t testing.TB, d time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for !cond() && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
}

func runCascadeTest(t *testing.T, fn func(t *testing.T, db *sql.DB, app *App, ta *TestApp)) {
	t.Helper()
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		seedCascadeDB(t, db)
		app := cascadeTestApp(t, db)
		fn(t, db, app, harnessAs(t, app, "u1"))
	})
}

func redactProfileBio(app *App) {
	app.HookRegistry("profiles").RegisterHook(hook.AfterGet, func(_ context.Context, data any) error {
		if p, ok := data.(*hook.GetPayload); ok {
			p.Result["bio"] = "[redacted]"
		}
		return nil
	})
}

func migratedAuthApp(t *testing.T, db *sql.DB, name string, cfg entity.EntityConfig) *App {
	t.Helper()
	mustf(t, AutoMigrate(db, regWith(t, entity.Define(name, cfg))), "AutoMigrate")
	app := newSQLApp(t, db, WithoutDefaultMiddleware())
	app.Use(stubAuthMiddleware)
	app.Entity(name, cfg)
	return app
}

func checkKeyedStatus(t *testing.T, app *App, user, method, path string, body any, want int) {
	t.Helper()
	checkStatus(t, serveKeyedAs(t, app, user, method, path, body), want)
}

func wantRelList(t *testing.T, rows any, field string, want ...string) {
	t.Helper()
	got := relList(rows, field)
	checkTruef(t, slices.Equal(got, want), "%s list = %v, want %v", field, got, want)
}

// pivotGateApp registers the join table of posts⇄tags as its own entity
// with the given exposure.
func pivotGateApp(t *testing.T, pivotExposure *entity.ExposureConfig) *App {
	t.Helper()
	app := NewApp(WithConfig(AppConfig{Name: "pivotgate", APIPrefix: "/api"}), WithDB(sqltest.OpenMemory(t)))
	app.Entity("posts", EntityConfig{Fields: strFields("title"), Relations: []entity.Relation{entity.ManyToMany("tags", "tags", "post_tags", "post_id", "tag_id").WithCascadeWrite(true)}, Exposure: pubCRUD()})
	app.Entity("tags", EntityConfig{Fields: strFields("name"), Exposure: pubCRUD()})
	app.Entity("post_tags", EntityConfig{Fields: []schema.Field{{Name: "post_id", Type: schema.Relation, To: "posts"}, {Name: "tag_id", Type: schema.Relation, To: "tags"}}, Exposure: pivotExposure})
	return app
}

// A cascade link writes the pivot through the pivot's own gates: a
// caller its create route refuses cannot add the row through posts.
func TestPivotLinkHonoursPivotGates(t *testing.T) {
	for name, exp := range map[string]*entity.ExposureConfig{"access": {CRUD: new(true), Public: true, Access: entity.AccessControl{Create: "post_tags:write"}}, "no crud": {CRUD: new(false)}} {
		t.Run(name, func(t *testing.T) {
			app := pivotGateApp(t, exp)
			defer covStartAndStop(t, app)()
			execSQL(t, app.DB, `INSERT INTO tags (id, name) VALUES ('t1','go')`)
			got := TestHarness(t, app).Post("/api/posts", map[string]any{"title": "x", "tags": []any{"t1"}}).Status()
			checkTruef(t, got >= http.StatusBadRequest, "refused cascade link answered %d", got)
			checkEq(t, queryInt(t, app.DB, `SELECT COUNT(*) FROM post_tags`), 0)
		})
	}
}

// A multi-tenant pivot row written by the cascade carries the caller's
// tenant, so ?include= reads the link back.
func TestPivotLinkStampsTenant(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		app := newSQLApp(t, db, WithoutDefaultMiddleware())
		scope := &entity.ScopeConfig{MultiTenant: true, TenantField: "tenant_id"}
		app.Entity("tags_mt", entity.EntityConfig{Table: "tags_mt", Scope: scope, Fields: strFields("id", "name", "tenant_id")}.WithTimestamps(false))
		app.Entity("posts_mt", entity.EntityConfig{Table: "posts_mt", Scope: scope, Fields: strFields("id", "title", "tenant_id"), Relations: []entity.Relation{entity.ManyToMany("tags", "tags_mt", "post_tags_mt", "post_id", "tag_id").WithCascadeWrite(true)}}.WithTimestamps(false))
		app.Entity("post_tags_mt", entity.EntityConfig{Table: "post_tags_mt", Scope: scope, PrimaryKey: []string{"post_id", "tag_id"}, Fields: strFields("post_id", "tag_id", "tenant_id")}.WithTimestamps(false))
		execSQL(t, db, `CREATE TABLE posts_mt (id TEXT PRIMARY KEY, title TEXT, tenant_id TEXT); CREATE TABLE tags_mt (id TEXT PRIMARY KEY, name TEXT, tenant_id TEXT); CREATE TABLE post_tags_mt (post_id TEXT NOT NULL, tag_id TEXT NOT NULL, tenant_id TEXT, PRIMARY KEY (post_id, tag_id));`, `INSERT INTO tags_mt (id, name, tenant_id) VALUES ('t1', 'go', 'tenant-a')`)
		harnessAs(t, app, "u1").AsTenant("tenant-a").Post("/posts_mt", map[string]any{"id": "p1", "title": "hello", "tags": []any{"t1"}}).AssertStatus(t, http.StatusCreated)
		var tenantID sql.NullString
		must(t, db.QueryRow(`SELECT tenant_id FROM post_tags_mt WHERE post_id = 'p1'`).Scan(&tenantID))
		wantEq(t, tenantID.String, "tenant-a")
	})
}

// With the gate open the link still lands: the gate refuses the
// caller, not the relation.
func TestPivotLinkPassesOpenPivot(t *testing.T) {
	app := pivotGateApp(t, pubCRUD())
	defer covStartAndStop(t, app)()
	execSQL(t, app.DB, `INSERT INTO tags (id, name) VALUES ('t1','go')`)
	wantEq(t, TestHarness(t, app).Post("/api/posts", map[string]any{"title": "x", "tags": []any{"t1"}}).Status(), http.StatusCreated)
	wantEq(t, queryInt(t, app.DB, `SELECT COUNT(*) FROM post_tags WHERE tag_id = 't1'`), 1)
}

// gateCascadeApp: a public parent whose cascade relations point at a
// default-gated entity (no owner, no Access, not Public), whose own route
// answers 401 to an anonymous caller.
func gateCascadeApp(t *testing.T, db *sql.DB) *App {
	t.Helper()
	execSQL(t, db,
		`CREATE TABLE guestbooks (id TEXT PRIMARY KEY, title TEXT NOT NULL, note_id TEXT)`,
		`CREATE TABLE gated_notes (id TEXT PRIMARY KEY, guestbook_id TEXT, body TEXT NOT NULL)`,
		`CREATE TABLE guestbook_notes (guestbook_id TEXT NOT NULL, note_id TEXT NOT NULL, PRIMARY KEY(guestbook_id, note_id))`,
	)
	app := newSQLApp(t, db, WithoutDefaultMiddleware())
	app.Entity("guestbooks", entity.EntityConfig{
		Table: "guestbooks", Fields: []schema.Field{reqStr("title"), strField("note_id")}, Exposure: pubExp(),
		Relations: []entity.Relation{
			entity.HasMany("notes", "gated_notes", "guestbook_id").WithCascadeWrite(true),
			entity.BelongsTo("pinned", "gated_notes", "note_id").WithCascadeWrite(true),
			entity.ManyToMany("linked", "gated_notes", "guestbook_notes", "guestbook_id", "note_id").WithCascadeWrite(true),
		},
	}.WithTimestamps(false))
	app.Entity("gated_notes", entity.EntityConfig{Table: "gated_notes", Fields: []schema.Field{strField("guestbook_id"), reqStr("body")}}.WithTimestamps(false))
	return app
}

// TestCascadeWriteHonorsSessionGate: an anonymous write to a public parent
// cannot create rows in a session-gated entity through any cascade relation.
func TestCascadeWriteHonorsSessionGate(t *testing.T) {
	cases := map[string]map[string]any{
		"has-many":     {"title": "t", "notes": []any{map[string]any{"body": "x"}}},
		"belongs-to":   {"title": "t", "pinned": map[string]any{"body": "x"}},
		"many-to-many": {"title": "t", "linked": []any{map[string]any{"body": "x"}}},
	}
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		app := gateCascadeApp(t, db)
		anon := TestHarness(t, app)
		anon.Post("/gated_notes", map[string]any{"body": "direct"}).AssertStatus(t, http.StatusUnauthorized)
		for name, payload := range cases {
			checkTruef(t, anon.Post("/guestbooks", payload).Status() >= 400, "%s: anonymous cascade was not refused", name)
		}
		wantEq(t, queryInt(t, db, "SELECT COUNT(*) FROM gated_notes"), 0)
		user := harnessAs(t, app, "u1")
		for name, payload := range cases {
			checkEq(t, user.Post("/guestbooks", payload).Status(), http.StatusCreated, name)
		}
	})
}

// TestCascadeRollbackEmitsNoChildEvent: a cascade that rolls back on its
// second child publishes no created event for the first one.
func TestCascadeRollbackEmitsNoChildEvent(t *testing.T) {
	runCascadeTest(t, func(t *testing.T, _ *sql.DB, app *App, ta *TestApp) {
		var mu sync.Mutex
		items := 0
		defer app.Events().Subscribe(event.EntityCreated, func(_ context.Context, e event.Event) error {
			if d, ok := e.Data.(map[string]any); ok && d["entity"] == "order_items" {
				mu.Lock()
				items++
				mu.Unlock()
			}
			return nil
		})()
		ta.Post("/orders", map[string]any{"customer_name": "Bob", "items": []any{map[string]any{"name": "ok", "price": 1}, map[string]any{"price": 2}}}).AssertStatus(t, http.StatusBadRequest)
		// Barrier: one committed child, so the counter has something to wait for; a leaked rollback event would make it 2.
		ta.Post("/orders", map[string]any{"customer_name": "Ann", "items": []any{map[string]any{"name": "ok", "price": 1}}}).AssertStatus(t, http.StatusCreated)
		waitUntil(t, 2*time.Second, func() bool { mu.Lock(); defer mu.Unlock(); return items >= 1 })
		time.Sleep(100 * time.Millisecond)
		mu.Lock()
		defer mu.Unlock()
		wantEq(t, items, 1, "order_items created events")
	})
}

// TestCascadeOnlyUpdateUsesWriteScope: a PUT that carries only cascade
// relations must find its parent under the owner WRITE scope. A caller
// holding CrossOwnerRead can read another owner's deck, and must still not
// be able to link cards to it.
func TestCascadeOnlyUpdateUsesWriteScope(t *testing.T) {
	app := NewApp(WithConfig(AppConfig{Name: "xowrite", APIPrefix: "/api"}), WithDB(sqltest.OpenMemory(t)))
	app.Entity("decks", EntityConfig{
		Fields: strFields("title", "owner_id"), Relations: []entity.Relation{entity.ManyToMany("cards", "cards", "deck_cards", "deck_id", "card_id").WithCascadeWrite(true)},
		Scope: &entity.ScopeConfig{OwnerField: "owner_id", CrossOwnerRead: "decks:read:all"}, Exposure: &entity.ExposureConfig{CRUD: new(true)},
	})
	app.Entity("cards", EntityConfig{Fields: strFields("name"), Exposure: &entity.ExposureConfig{CRUD: new(true), Public: true}})
	policy := access.NewRolePolicy()
	policy.Grant("auditor", "decks:read:all")
	app.Use(access.Middleware(policy, access.RequestUserRoles))
	defer covStartAndStop(t, app)()
	execSQL(t, app.DB, `INSERT INTO decks (id, title, owner_id) VALUES ('d1','theirs','u-other')`, `INSERT INTO cards (id, name) VALUES ('c1','card')`)
	useIDHolderOwner(t)
	auditor := TestHarness(t, app).AsUser(xoUser{id: "u-self", roles: []string{"auditor"}})
	wantEq(t, auditor.Get("/api/decks/d1").Status(), http.StatusOK)
	checkEq(t, auditor.Put("/api/decks/d1", map[string]any{"cards": []any{"c1"}}).Status(), http.StatusNotFound)
	wantEq(t, queryInt(t, app.DB, `SELECT COUNT(*) FROM deck_cards`), 0)
}

func useIDHolderOwner(t *testing.T) {
	t.Helper()
	prev := owner.GetExtractor()
	owner.SetExtractor(func(ctx context.Context) (any, bool) {
		if u, ok := handler.GetUser(ctx); ok && u != nil {
			if idh, ok := u.(interface{ GetID() string }); ok {
				return idh.GetID(), true
			}
		}
		return nil, false
	})
	t.Cleanup(func() { owner.SetExtractor(prev) })
}

// TestCascadeChildRedactionIsResponseOnly: a child's read hook redacts the
// HTTP response only. The parent's AfterCreate hook, which runs inside the
// write, still sees the stored child values.
func TestCascadeChildRedactionIsResponseOnly(t *testing.T) {
	runCascadeTest(t, func(t *testing.T, _ *sql.DB, app *App, ta *TestApp) {
		redactProfileBio(app)
		var seen any
		app.HookRegistry("users").RegisterHook(hook.AfterCreate, func(_ context.Context, data any) error {
			if row, ok := data.(map[string]any); ok {
				if prof, ok := row["profile"].(map[string]any); ok {
					seen = prof["bio"]
				}
			}
			return nil
		})
		resp := ta.Post("/users", map[string]any{"name": "S", "profile": map[string]any{"bio": "stored bio"}})
		resp.AssertStatus(t, http.StatusCreated).AssertBodyContains(t, "[redacted]")
		wantAnyEq(t, seen, "stored bio")
	})
}

// TestBelongsToUnregisteredTargetSkips: a belongs_to FK onto a table the
// registry does not hold (a battery's self-migrated user table) is not
// scope-checked, so the write succeeds as it did before the check existed.
func TestBelongsToUnregisteredTargetSkips(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		execSQL(t, db, `CREATE TABLE posts (id TEXT PRIMARY KEY, title TEXT NOT NULL, author_id TEXT)`)
		app := newSQLApp(t, db, WithoutDefaultMiddleware())
		app.Entity("posts", entity.EntityConfig{Table: "posts", Fields: []schema.Field{reqStr("title"), strField("author_id")}, Relations: []entity.Relation{entity.BelongsTo("author", "auth_users", "author_id")}}.WithTimestamps(false))
		harnessAs(t, app, "u1").Post("/posts", map[string]any{"title": "t", "author_id": "u1"}).AssertStatus(t, http.StatusCreated)
	})
}

type cascadeEventLog struct {
	mu       sync.Mutex
	users    []map[string]any
	profiles int
}

func (l *cascadeEventLog) record(_ context.Context, e event.Event) error {
	d, ok := e.Data.(map[string]any)
	if !ok {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	switch d["entity"] {
	case "users":
		rec, _ := d["record"].(map[string]any)
		l.users = append(l.users, rec)
	case "profiles":
		l.profiles++
	}
	return nil
}

// TestCascadeParentEventOmitsChildren: the parent's created/updated event
// carries the parent row only. The cascade-written child rides its own
// event, gated and redacted as its own entity; a copy inside the parent's
// payload would reach a parent subscriber past the child's read gate.
func TestCascadeParentEventOmitsChildren(t *testing.T) {
	runCascadeTest(t, func(t *testing.T, _ *sql.DB, app *App, ta *TestApp) {
		log := &cascadeEventLog{}
		defer app.Events().Subscribe(event.EntityCreated, log.record)()
		defer app.Events().Subscribe(event.EntityUpdated, log.record)()
		resp := ta.Post("/users", map[string]any{"name": "Ann", "profile": map[string]any{"bio": "private"}})
		resp.AssertStatus(t, http.StatusCreated)
		data := respData(t, resp)
		_, hasProfile := data["profile"].(map[string]any)
		wantTruef(t, hasProfile, "response lost the cascade child: %v", data)
		id, _ := data["id"].(string)
		ta.Put("/users/"+id, map[string]any{"name": "Ann", "profile": map[string]any{"bio": "still private"}}).AssertStatus(t, http.StatusOK)
		waitUntil(t, 2*time.Second, func() bool { log.mu.Lock(); defer log.mu.Unlock(); return len(log.users) >= 2 && log.profiles >= 2 })
		log.mu.Lock()
		defer log.mu.Unlock()
		wantTruef(t, len(log.users) == 2 && log.profiles == 2, "got %d users and %d profiles events, want 2 and 2", len(log.users), log.profiles)
		for _, rec := range log.users {
			checkNoMapKey(t, rec, "profile")
		}
	})
}

func cascadeTestApp(t *testing.T, db *sql.DB) *App {
	t.Helper()
	app := newSQLApp(t, db, WithoutDefaultMiddleware())
	app.Entity("orders", entity.EntityConfig{Table: "orders", Fields: []schema.Field{reqStr("customer_name"), {Name: "status", Type: schema.String, Default: "pending"}}, Relations: []entity.Relation{entity.HasMany("items", "order_items", "order_id").WithCascadeWrite(true)}}.WithTimestamps(false))
	app.Entity("order_items", entity.EntityConfig{Table: "order_items", Fields: []schema.Field{reqStr("order_id"), reqStr("name"), reqInt("price"), intField("unit_price")}, Relations: []entity.Relation{entity.BelongsTo("order", "orders", "order_id")}}.WithTimestamps(false))
	app.Entity("users", entity.EntityConfig{Table: "users", Fields: []schema.Field{reqStr("name")}, Relations: []entity.Relation{entity.HasOne("profile", "profiles", "user_id").WithCascadeWrite(true)}}.WithTimestamps(false))
	app.Entity("profiles", entity.EntityConfig{Table: "profiles", Fields: []schema.Field{reqStr("user_id"), reqStr("bio")}}.WithTimestamps(false))
	app.Entity("articles", entity.EntityConfig{Table: "articles", Fields: []schema.Field{reqStr("title"), reqStr("author_id")}, Relations: []entity.Relation{entity.BelongsTo("author", "users", "author_id").WithCascadeWrite(true), entity.ManyToMany("tags", "tags", "article_tags", "article_id", "tag_id").WithCascadeWrite(true)}}.WithTimestamps(false))
	app.Entity("tags", entity.EntityConfig{Table: "tags", Fields: []schema.Field{reqStr("name")}}.WithTimestamps(false))
	return app
}

func seedCascadeDB(t *testing.T, db *sql.DB) {
	t.Helper()
	execSQL(t, db,
		`CREATE TABLE orders (id TEXT PRIMARY KEY, customer_name TEXT NOT NULL, status TEXT)`,
		`CREATE TABLE order_items (id TEXT PRIMARY KEY, order_id TEXT NOT NULL, name TEXT NOT NULL, price INTEGER NOT NULL, unit_price INTEGER)`,
		`CREATE TABLE users (id TEXT PRIMARY KEY, name TEXT NOT NULL)`,
		`CREATE TABLE profiles (id TEXT PRIMARY KEY, user_id TEXT NOT NULL, bio TEXT NOT NULL)`,
		`CREATE TABLE articles (id TEXT PRIMARY KEY, title TEXT NOT NULL, author_id TEXT NOT NULL)`,
		`CREATE TABLE tags (id TEXT PRIMARY KEY, name TEXT NOT NULL)`,
		`CREATE TABLE article_tags (article_id TEXT NOT NULL, tag_id TEXT NOT NULL, PRIMARY KEY(article_id, tag_id))`,
	)
}

// TestCascadeWrite_HasMany asserts that creating an order with nested items creates
// both parent and children within the same transaction.
func TestCascadeWrite_HasMany(t *testing.T) {
	runCascadeTest(t, func(t *testing.T, db *sql.DB, _ *App, ta *TestApp) {
		resp := ta.Post("/orders", map[string]any{"customer_name": "Alice", "items": []any{map[string]any{"name": "Book", "price": 15}, map[string]any{"name": "Pen", "price": 3}}})
		resp.AssertStatus(t, http.StatusCreated)
		orderID, _ := respData(t, resp)["id"].(string)
		wantNeq(t, orderID, "", "order id")
		wantEq(t, queryInt(t, db, "SELECT COUNT(*) FROM orders WHERE id = $1", orderID), 1)
		wantEq(t, queryInt(t, db, "SELECT COUNT(*) FROM order_items WHERE order_id = $1", orderID), 2)
	})
}

// TestCascadeWrite_HasMany_Rollback asserts that if child validation fails,
// the entire transaction rolls back and neither parent nor child is persisted.
func TestCascadeWrite_HasMany_Rollback(t *testing.T) {
	runCascadeTest(t, func(t *testing.T, db *sql.DB, _ *App, ta *TestApp) {
		payload := map[string]any{"customer_name": "Bob", "items": []any{map[string]any{"name": "ValidItem", "price": 10}, map[string]any{"price": 20}}}
		ta.Post("/orders", payload).AssertStatus(t, http.StatusBadRequest).AssertBodyContains(t, "items.1.name")
		wantEq(t, queryInt(t, db, "SELECT COUNT(*) FROM orders"), 0)
		wantEq(t, queryInt(t, db, "SELECT COUNT(*) FROM order_items"), 0)
	})
}

// TestCascadeWrite_BelongsTo asserts that creating an article with a nested author
// creates the author first, injects the author's ID into the article, and rolls back
// both if article creation fails.
func TestCascadeWrite_BelongsTo(t *testing.T) {
	runCascadeTest(t, func(t *testing.T, db *sql.DB, _ *App, ta *TestApp) {
		resp := ta.Post("/articles", map[string]any{"title": "Introduction to GoFastr", "author": map[string]any{"name": "Charlie"}})
		resp.AssertStatus(t, http.StatusCreated)
		data := respData(t, resp)
		authorID, _ := data["author_id"].(string)
		if authorID == "" {
			authorID, _ = data["authorId"].(string)
		}
		wantNeq(t, authorID, "", "author_id")
		wantEq(t, queryInt(t, db, "SELECT COUNT(*) FROM users WHERE id = $1", authorID), 1)
	})
}

// TestCascadeWrite_HasOne asserts creating a user with a nested profile.
func TestCascadeWrite_HasOne(t *testing.T) {
	runCascadeTest(t, func(t *testing.T, db *sql.DB, _ *App, ta *TestApp) {
		resp := ta.Post("/users", map[string]any{"name": "Diana", "profile": map[string]any{"bio": "Software Architect"}})
		resp.AssertStatus(t, http.StatusCreated)
		userID, _ := respData(t, resp)["id"].(string)
		wantEq(t, queryInt(t, db, "SELECT COUNT(*) FROM profiles WHERE user_id = $1", userID), 1)
		// Rollback test: profile missing bio
		ta.Post("/users", map[string]any{"name": "Eve", "profile": map[string]any{"bio": ""}}).AssertStatus(t, http.StatusBadRequest).AssertBodyContains(t, "profile.bio")
		wantEq(t, queryInt(t, db, "SELECT COUNT(*) FROM users WHERE name = 'Eve'"), 0)
		// Update existing user's profile without providing child ID (exercising findExistingHasOneChild)
		ta.Put("/users/"+userID, map[string]any{"profile": map[string]any{"bio": "Principal Architect"}}).AssertStatus(t, http.StatusOK)
		wantEq(t, queryStr(t, db, "SELECT bio FROM profiles WHERE user_id = $1", userID), "Principal Architect")
	})
}

// TestCascadeWrite_HTTPResponse_RedactsChildViaReadHooks asserts that cascade write
// HTTP responses run child entity read hooks (e.g. AfterGet) to redact sensitive child fields.
func TestCascadeWrite_HTTPResponse_RedactsChildViaReadHooks(t *testing.T) {
	runCascadeTest(t, func(t *testing.T, _ *sql.DB, app *App, ta *TestApp) {
		redactProfileBio(app)
		resp := ta.Post("/users", map[string]any{"name": "SecretUser", "profile": map[string]any{"bio": "classified bio"}})
		resp.AssertStatus(t, http.StatusCreated)
		prof, ok := respData(t, resp)["profile"].(map[string]any)
		wantTruef(t, ok, "expected profile map in response, got %#v", respData(t, resp)["profile"])
		wantAnyEq(t, prof["bio"], "[redacted]")
	})
}

// TestCascadeWrite_ManyToMany asserts creating an article with nested tags creates
// the tags and the pivot table rows atomically.
func TestCascadeWrite_ManyToMany(t *testing.T) {
	runCascadeTest(t, func(t *testing.T, db *sql.DB, _ *App, ta *TestApp) {
		resp := ta.Post("/articles", map[string]any{"title": "Full Stack Go", "author": map[string]any{"name": "Frank"}, "tags": []any{map[string]any{"name": "golang"}, map[string]any{"name": "web"}}})
		resp.AssertStatus(t, http.StatusCreated)
		articleID, _ := respData(t, resp)["id"].(string)
		wantEq(t, queryInt(t, db, "SELECT COUNT(*) FROM tags"), 2)
		wantEq(t, queryInt(t, db, "SELECT COUNT(*) FROM article_tags WHERE article_id = $1", articleID), 2)
	})
}

// TestCascadeWrite_Update_HasMany asserts that updating an order can add new items.
func TestCascadeWrite_Update_HasMany(t *testing.T) {
	runCascadeTest(t, func(t *testing.T, db *sql.DB, _ *App, ta *TestApp) {
		must(t, err2(db.Exec("INSERT INTO orders(id, customer_name, status) VALUES ($1, $2, $3)", "ord1", "Grace", "pending")))
		ta.Put("/orders/ord1", map[string]any{"status": "processing", "items": []any{map[string]any{"name": "Keyboard", "price": 100}}}).AssertStatus(t, http.StatusOK)
		wantEq(t, queryInt(t, db, "SELECT COUNT(*) FROM order_items WHERE order_id = 'ord1'"), 1)
	})
}

// TestCascadeWrite_ManyToMany_ExistingIDs_Security asserts that linking an existing ID
// succeeds when the row exists and fails with 404 when it doesn't exist or is not readable.
func TestCascadeWrite_ManyToMany_ExistingIDs_Security(t *testing.T) {
	runCascadeTest(t, func(t *testing.T, db *sql.DB, _ *App, ta *TestApp) {
		execSQL(t, db, "INSERT INTO tags(id, name) VALUES ('t1', 'existing-tag')")
		ta.Post("/articles", map[string]any{"title": "Existing Tag Article", "author": map[string]any{"name": "Henry"}, "tags": []any{"t1"}}).AssertStatus(t, http.StatusCreated)
		ta.Post("/articles", map[string]any{"title": "Bogus Tag Article", "author": map[string]any{"name": "Henry2"}, "tags": []any{"ghost_tag_id"}}).AssertStatus(t, http.StatusNotFound)
	})
}

// TestCascadeWrite_ManyToMany_CrossTenant_Rejection asserts that linking an existing ManyToMany
// record that belongs to another tenant/scope returns 404 and prevents mutation.
func TestCascadeWrite_ManyToMany_CrossTenant_Rejection(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		app := newSQLApp(t, db, WithoutDefaultMiddleware())
		scope := &entity.ScopeConfig{MultiTenant: true, TenantField: "tenant_id"}
		app.Entity("tags_scoped", entity.EntityConfig{Table: "tags_scoped", Scope: scope, Fields: strFields("id", "name", "tenant_id")}.WithTimestamps(false))
		app.Entity("posts_scoped", entity.EntityConfig{Table: "posts_scoped", Scope: scope, Fields: strFields("id", "title", "tenant_id"), Relations: []entity.Relation{entity.ManyToMany("tags", "tags_scoped", "post_tags_scoped", "post_id", "tag_id").WithCascadeWrite(true)}}.WithTimestamps(false))
		execSQL(t, db, `CREATE TABLE posts_scoped (id TEXT PRIMARY KEY, title TEXT, tenant_id TEXT); CREATE TABLE tags_scoped (id TEXT PRIMARY KEY, name TEXT, tenant_id TEXT); CREATE TABLE post_tags_scoped (post_id TEXT NOT NULL, tag_id TEXT NOT NULL, PRIMARY KEY (post_id, tag_id));`, "INSERT INTO tags_scoped(id, name, tenant_id) VALUES ('tag-tenant-b', 'secret-tag', 'tenant-b')")
		harnessAs(t, app, "u1").AsTenant("tenant-a").Post("/posts_scoped", map[string]any{"id": "p-tenant-a", "title": "Tenant A Post", "tags": []any{"tag-tenant-b"}}).AssertStatus(t, http.StatusNotFound)
		wantEq(t, queryInt(t, db, "SELECT COUNT(*) FROM posts_scoped"), 0)
		wantEq(t, queryInt(t, db, "SELECT COUNT(*) FROM post_tags_scoped"), 0)
	})
}

// TestCascadeWrite_ManyToMany_JsonNumber asserts that json.Number IDs are handled gracefully in-process.
func TestCascadeWrite_ManyToMany_JsonNumber(t *testing.T) {
	runCascadeTest(t, func(t *testing.T, db *sql.DB, app *App, _ *TestApp) {
		execSQL(t, db, "INSERT INTO tags(id, name) VALUES ('42', 'numeric-tag')")
		ch, err := app.CrudHandler("articles")
		mustf(t, err, "app.CrudHandler")
		res, err := ch.CreateOne(context.Background(), map[string]any{"title": "Json Number Article", "author": map[string]any{"name": "Ian"}, "tags": []any{json.Number("42")}})
		mustf(t, err, "CreateOne with json.Number")
		wantAnyEq(t, res["title"], "Json Number Article")
	})
}

// TestCascadeWrite_ExplicitParentID asserts that cascade writes work when the parent ID is explicitly supplied.
func TestCascadeWrite_ExplicitParentID(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		seedCascadeDB(t, db)
		app := newSQLApp(t, db, WithoutDefaultMiddleware())
		app.Entity("orders", entity.EntityConfig{Table: "orders", Fields: []schema.Field{strField("id"), reqStr("customer_name"), {Name: "status", Type: schema.String, Default: "pending"}}, Relations: []entity.Relation{entity.HasMany("items", "order_items", "order_id").WithCascadeWrite(true)}}.WithTimestamps(false))
		app.Entity("order_items", entity.EntityConfig{Table: "order_items", Fields: []schema.Field{reqStr("order_id"), reqStr("name"), reqInt("price")}, Relations: []entity.Relation{entity.BelongsTo("order", "orders", "order_id")}}.WithTimestamps(false))
		resp := harnessAs(t, app, "u1").Post("/orders", map[string]any{"id": "ord-explicit-1", "customer_name": "Jack", "items": []any{map[string]any{"name": "Mouse", "price": 50}}})
		resp.AssertStatus(t, http.StatusCreated)
		createdID, _ := respData(t, resp)["id"].(string)
		wantEq(t, createdID, "ord-explicit-1")
		wantEq(t, queryInt(t, db, "SELECT COUNT(*) FROM order_items WHERE order_id = $1", createdID), 1)
	})
}

// TestCascadeWrite_HasMany_IDOR_Rejection ensures that attempting to update an item belonging to
// another parent via cascade write is rejected with 404 (IDOR prevention).
func TestCascadeWrite_HasMany_IDOR_Rejection(t *testing.T) {
	runCascadeTest(t, func(t *testing.T, db *sql.DB, _ *App, ta *TestApp) {
		r1 := ta.Post("/orders", map[string]any{"customer_name": "Alice", "items": []any{map[string]any{"name": "Item 1", "price": 10}}})
		r1.AssertStatus(t, http.StatusCreated)
		order1ID, _ := respData(t, r1)["id"].(string)
		r2 := ta.Post("/orders", map[string]any{"customer_name": "Bob", "items": []any{map[string]any{"name": "Item 2", "price": 20}}})
		r2.AssertStatus(t, http.StatusCreated)
		d2 := respData(t, r2)
		items2, _ := d2["items"].([]any)
		wantTruef(t, len(items2) > 0, "expected items in r2 response: %s", r2.Body())
		order2ID, _ := d2["id"].(string)
		item2ID, _ := items2[0].(map[string]any)["id"].(string)
		wantNeq(t, item2ID, "", "item2ID")
		ta.Put("/orders/"+order1ID, map[string]any{"customer_name": "Alice Modified", "items": []any{map[string]any{"id": item2ID, "name": "Hijacked Item", "price": 99}}}).AssertStatus(t, http.StatusNotFound)
		var name, orderID string
		var price int
		mustf(t, db.QueryRow("SELECT name, price, order_id FROM order_items WHERE id = $1", item2ID).Scan(&name, &price, &orderID), "query item-2")
		wantTruef(t, name == "Item 2" && price == 20 && orderID == order2ID, "item-2 modified: name=%s price=%d orderID=%s", name, price, orderID)
	})
}

// TestCascadeWrite_CamelCase_NestedFields verifies unconvertMapKeys on nested child objects.
func TestCascadeWrite_CamelCase_NestedFields(t *testing.T) {
	runCascadeTest(t, func(t *testing.T, db *sql.DB, _ *App, ta *TestApp) {
		ta.Post("/orders", map[string]any{"customer_name": "Camel Customer", "items": []any{map[string]any{"name": "Widget", "price": 100, "unitPrice": 42}}}).AssertStatus(t, http.StatusCreated)
		wantEq(t, queryInt(t, db, "SELECT unit_price FROM order_items WHERE name = 'Widget'"), 42)
	})
}

// TestCascadeWrite_EmptySlice_SerializesAsEmptyArray asserts that an empty slice
// in cascade writes serializes as [] instead of null in JSON response.
func TestCascadeWrite_EmptySlice_SerializesAsEmptyArray(t *testing.T) {
	runCascadeTest(t, func(t *testing.T, _ *sql.DB, _ *App, ta *TestApp) {
		resp := ta.Post("/orders", map[string]any{"customer_name": "Empty Items Customer", "items": []any{}})
		resp.AssertStatus(t, http.StatusCreated)
		wantTrue(t, respData(t, resp)["items"] != nil, "items was null, expected empty array []")
	})
}

// TestCascadeWrite_ManyToMany_UpdateExistingTargetWithAttrs asserts that ManyToMany
// cascade writes carrying both an ID and attributes update the existing target entity
// rather than creating a duplicate row.
func TestCascadeWrite_ManyToMany_UpdateExistingTargetWithAttrs(t *testing.T) {
	runCascadeTest(t, func(t *testing.T, db *sql.DB, _ *App, ta *TestApp) {
		execSQL(t, db, "INSERT INTO tags (id, name) VALUES ('t1', 'Old Tag 1')")
		ta.Post("/articles", map[string]any{"title": "M2M Update Article", "author": map[string]any{"name": "Jane"}, "tags": []any{map[string]any{"id": "t1", "name": "Renamed Tag 1"}}}).AssertStatus(t, http.StatusCreated)
		wantEq(t, queryInt(t, db, "SELECT COUNT(*) FROM tags WHERE id = 't1' AND name = 'Renamed Tag 1'"), 1)
	})
}

// TestCascadeWrite_CustomPrimaryKey_Child asserts that cascade writes work when the child entity
// has a custom primary key (e.g. sku_code instead of id).
func TestCascadeWrite_CustomPrimaryKey_Child(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		app := newSQLApp(t, db, WithoutDefaultMiddleware())
		app.Entity("products", entity.EntityConfig{Table: "products", Fields: []schema.Field{reqStr("name")}, Relations: []entity.Relation{entity.HasMany("skus", "product_skus", "product_id").WithCascadeWrite(true)}}.WithTimestamps(false))
		skuEnt := entity.Define("product_skus", entity.EntityConfig{Table: "product_skus", PrimaryKey: []string{"sku_code"}, Fields: []schema.Field{reqStr("sku_code"), reqStr("product_id"), reqStr("size")}}.WithTimestamps(false))
		app.Registry.Register(skuEnt)
		mustAutoMigrate(t, db, app)
		harnessAs(t, app, "u1").Post("/products", map[string]any{"name": "T-Shirt", "skus": []any{map[string]any{"sku_code": "SKU-SM", "size": "S"}, map[string]any{"sku_code": "SKU-MD", "size": "M"}}}).AssertStatus(t, http.StatusCreated)
		wantEq(t, queryInt(t, db, "SELECT COUNT(*) FROM product_skus WHERE sku_code IN ('SKU-SM', 'SKU-MD')"), 2)
	})
}

// TestCascadeWrite_NilRegistry_FailsClosed asserts that requesting a cascade write
// on a handler with no registry returns an error instead of silently ignoring the child write.
func TestCascadeWrite_NilRegistry_FailsClosed(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		postEnt := entity.Define("posts", entity.EntityConfig{Table: "posts", Fields: strFields("id", "title"), Relations: []entity.Relation{entity.HasMany("items", "items", "post_id").WithCascadeWrite(true)}}.WithTimestamps(false))
		postEnt.SetDB(db)
		execSQL(t, db, "CREATE TABLE posts (id TEXT PRIMARY KEY, title TEXT)")
		ch := NewCrudHandler(postEnt, db)
		ch.Registry = nil
		wantErr(t, err2(ch.CreateOne(context.Background(), map[string]any{"id": "p1", "title": "Post 1", "items": []any{map[string]any{"name": "Item 1"}}})), "cascade with nil registry")
	})
}

// TestCascadeWrite_ManyToMany_IntegerPK_FloatExactness asserts that linking ManyToMany
// records with an integer PK rejects float64 values at or beyond ±2^53 that may have suffered precision loss.
func TestCascadeWrite_ManyToMany_IntegerPK_FloatExactness(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		app := newSQLApp(t, db, WithoutDefaultMiddleware())
		app.Entity("tags_int", entity.EntityConfig{Table: "tags_int", Fields: []schema.Field{intField("id"), strField("name")}}.WithTimestamps(false))
		app.Entity("posts_int", entity.EntityConfig{Table: "posts_int", Fields: strFields("id", "title"), Relations: []entity.Relation{entity.ManyToMany("tags", "tags_int", "post_tags_int", "post_id", "tag_id").WithCascadeWrite(true)}}.WithTimestamps(false))
		execSQL(t, db, `CREATE TABLE posts_int (id TEXT PRIMARY KEY, title TEXT); CREATE TABLE tags_int (id BIGINT PRIMARY KEY, name TEXT); CREATE TABLE post_tags_int (post_id TEXT NOT NULL, tag_id BIGINT NOT NULL, PRIMARY KEY (post_id, tag_id));`)
		bigID := int64(1 << 53) // 9007199254740992
		must(t, err2(db.Exec("INSERT INTO tags_int(id, name) VALUES ($1, 'big-tag')", bigID)))
		ch, err := app.CrudHandler("posts_int")
		mustf(t, err, "app.CrudHandler")
		for _, tc := range []struct {
			id, label string
			tag       any
		}{
			{"p1", "bare float64 at 2^53", float64(bigID)},
			{"p2", "object float64 at 2^53", map[string]any{"id": float64(bigID)}},
			{"p_frac", "non-integral float", 1.5},
		} {
			wantErr(t, err2(ch.CreateOne(context.Background(), map[string]any{"id": tc.id, "title": tc.id, "tags": []any{tc.tag}})), tc.label)
		}
		mustf(t, err2(ch.CreateOne(context.Background(), map[string]any{"id": "p3", "title": "Post 3", "tags": []any{bigID}})), "exact int64 link")
		harnessAs(t, app, "u1").Post("/posts_int", map[string]any{"id": "p4", "title": "Post 4", "tags": []any{bigID}}).AssertStatus(t, http.StatusCreated)
		wantEq(t, queryInt(t, db, "SELECT COUNT(*) FROM post_tags_int WHERE post_id = 'p4' AND tag_id = $1", bigID), 1)
	})
}

// orderEntities: an order keyed on (store, no), and lines that belong to
// it through a two-column foreign key (order_store, order_no).
func orderEntities(orderScope *entity.ScopeConfig, orderNoType schema.FieldType) []*entity.Entity {
	orderFields := []schema.Field{reqStr("store"), reqInt("no"), intField("total")}
	if orderScope != nil && orderScope.OwnerField != "" {
		orderFields = append(orderFields, strField(orderScope.OwnerField))
	}
	return []*entity.Entity{
		entity.Define("order", entity.EntityConfig{Table: "orders", PrimaryKey: []string{"store", "no"}, Fields: orderFields, Relations: []entity.Relation{entity.HasMany("lines", "line", "order_store", "order_no")}, Scope: orderScope}.WithTimestamps(false)),
		entity.Define("line", entity.EntityConfig{Table: "lines", Fields: []schema.Field{strField("order_store"), {Name: "order_no", Type: orderNoType}, strField("sku")}, Relations: []entity.Relation{entity.BelongsTo("order", "order", "order_store", "order_no")}}.WithTimestamps(false)),
	}
}

func seedOrdersAndLines(t *testing.T, app *App) {
	t.Helper()
	for _, o := range []map[string]any{{"store": "s1", "no": 7, "total": 10}, {"store": "s1", "no": 8, "total": 20}, {"store": "s2", "no": 7, "total": 30}} {
		relDo(t, app, "", "POST", "/orders", o)
	}
	for _, l := range []struct {
		store, sku string
		no         int
	}{{"s1", "a", 7}, {"s1", "b", 7}, {"s1", "c", 8}, {"s2", "d", 7}} {
		relDo(t, app, "", "POST", "/lines", map[string]any{"order_store": l.store, "order_no": l.no, "sku": l.sku})
	}
}

// A foreign key of two columns to a two-column key joins on both: the
// database enforces it, includes and nested filters follow it from either
// end, and EagerLoad reads it.
func TestCompositeForeignKey(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		ents := orderEntities(nil, schema.Int)
		app := relApp(t, db, ents...)
		seedOrdersAndLines(t, app)
		// (s2, 8) names no order, though each half names one.
		checkTruef(t, serveKeyedAs(t, app, "", "POST", "/lines", map[string]any{"order_store": "s2", "order_no": 8, "sku": "x"}).Code >= 400, "missing composite FK accepted")
		gotTotals := map[string]any{}
		for _, l := range relDo(t, app, "", "GET", "/lines?include=order", nil).([]any) {
			gotTotals[relField(l, "sku").(string)] = relField(l, "order", "total")
		}
		for sku, want := range map[string]float64{"a": 10, "b": 10, "c": 20, "d": 30} {
			checkAnyEq(t, gotTotals[sku], want)
		}
		wantRelList(t, relField(relDo(t, app, "", "GET", "/orders/s1/7?include=lines", nil), "lines"), "sku", "a", "b")
		for _, tc := range []struct {
			path, field string
			want        []string
		}{
			{"/lines?order.total=10", "sku", []string{"a", "b"}},
			{"/lines?order.total=30", "sku", []string{"d"}},
			{"/orders?lines.sku=c", "no", []string{"8"}},
			{"/orders?lines.sku=d", "no", []string{"7"}},
			{"/orders?lines.sku=none", "no", nil},
		} {
			wantRelList(t, relDo(t, app, "", "GET", tc.path, nil), tc.field, tc.want...)
		}
		id := entity.JoinKey([]string{"s1", "7"})
		loaded, err := EagerLoad(context.Background(), db, ents[0], ents[0].Config.Relations, []string{id}, regWith(t, ents...))
		must(t, err)
		wantRelList(t, loaded[id]["lines"], "sku", "a", "b")
	})
}

// A write sets a composite reference whole or not at all: naming one of
// its columns, or nulling one and not the other, would leave the row
// pointing half at the old order and half at a new one.
func TestCompositeForeignKeyPartialWrite(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		app := relApp(t, db, orderEntities(nil, schema.Int)...)
		relDo(t, app, "", "POST", "/orders", map[string]any{"store": "s1", "no": 7})
		relDo(t, app, "", "POST", "/orders", map[string]any{"store": "s2", "no": 8})
		line := relID(t, app, "/lines", map[string]any{"order_store": "s1", "order_no": 7, "sku": "a"})
		for name, tc := range map[string]struct {
			method, path string
			body         map[string]any
		}{
			"create with one column": {"POST", "/lines", map[string]any{"order_store": "s1", "sku": "b"}},
			"patch one column":       {"PATCH", "/lines/" + line, map[string]any{"order_no": 8}},
			"patch one column null":  {"PATCH", "/lines/" + line, map[string]any{"order_store": nil, "order_no": 7}},
		} {
			rec := serveKeyedAs(t, app, "", tc.method, tc.path, tc.body)
			checkTruef(t, rec.Code == http.StatusBadRequest && strings.Contains(rec.Body.String(), "partial_foreign_key"), "%s = %d %s", name, rec.Code, rec.Body)
		}
		checkAnyEq(t, relField(relDo(t, app, "", "GET", "/lines/"+line, nil), "orderStore"), "s1")
		relDo(t, app, "", "PATCH", "/lines/"+line, map[string]any{"order_store": "s2", "order_no": 8})
		checkAnyEq(t, relField(relDo(t, app, "", "GET", "/lines/"+line+"?include=order", nil), "order", "no"), float64(8))
		relDo(t, app, "", "PATCH", "/lines/"+line, map[string]any{"order_store": nil, "order_no": nil})
		row, _ := relDo(t, app, "", "GET", "/lines/"+line, nil).(map[string]any)
		got, ok := row["orderNo"]
		checkTruef(t, ok && got == nil, "after clearing orderNo = %v (present %v), want null", got, ok)
	})
}

// A write may not point a line at an order its caller cannot read: the
// lookup checks the whole tuple under the order's owner scope.
func TestCompositeForeignKeyOwnerScope(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		useIDHolderOwner(t)
		app := relApp(t, db, orderEntities(&entity.ScopeConfig{OwnerField: "owner_id"}, schema.Int)...)
		relDo(t, app, "alice", "POST", "/orders", map[string]any{"store": "s1", "no": 7})
		relDo(t, app, "bob", "POST", "/orders", map[string]any{"store": "s1", "no": 8})
		checkKeyedStatus(t, app, "bob", "POST", "/lines", map[string]any{"order_store": "s1", "order_no": 7, "sku": "x"}, http.StatusNotFound)
		relDo(t, app, "bob", "POST", "/lines", map[string]any{"order_store": "s1", "order_no": 8, "sku": "y"})
		relDo(t, app, "alice", "POST", "/lines", map[string]any{"order_store": "s1", "order_no": 7, "sku": "z"})
		// A blank key column is a value, not an absent reference: the lookup still runs on the whole tuple.
		execSQL(t, db, `INSERT INTO orders (store, no, owner_id) VALUES ('', 9, 'alice')`)
		checkKeyedStatus(t, app, "bob", "POST", "/lines", map[string]any{"order_store": "", "order_no": 9, "sku": "w"}, http.StatusNotFound)
	})
}

// keptKeyEntities: orders keyed on (store, no), owned; lines keyed on
// (order_store, line_id), so the store half of their reference is a key
// column no update writes; slips, whose store half is ReadOnly.
func keptKeyEntities() []*entity.Entity {
	ref := func(name string, fields []schema.Field, key ...string) *entity.Entity {
		return entity.Define(name, entity.EntityConfig{Table: name + "s", PrimaryKey: key, Fields: fields, Relations: []entity.Relation{entity.BelongsTo("order", "order", "order_store", "order_no")}}.WithTimestamps(false))
	}
	return []*entity.Entity{
		entity.Define("order", entity.EntityConfig{Table: "orders", PrimaryKey: []string{"store", "no"}, Fields: []schema.Field{reqStr("store"), reqStr("no"), strField("owner_id")}, Scope: &entity.ScopeConfig{OwnerField: "owner_id"}}.WithTimestamps(false)),
		ref("line", []schema.Field{strField("order_store"), reqStr("line_id"), strField("order_no"), strField("sku")}, "order_store", "line_id"),
		ref("slip", []schema.Field{reqStr("id"), {Name: "order_store", Type: schema.String, ReadOnly: true}, strField("order_no")}, "id"),
		ref("chit", []schema.Field{reqStr("id"), {Name: "order_store", Type: schema.String, ReadOnly: true, Default: "A"}, strField("order_no")}, "id"),
		ref("gen", []schema.Field{reqStr("id"), {Name: "order_store", Type: schema.String, AutoGenerate: schema.AutoUUID}, {Name: "order_no", Type: schema.String, AutoGenerate: schema.AutoUUID}}, "id"),
		ref("tag", []schema.Field{reqStr("id"), {Name: "order_store", Type: schema.String, AutoGenerate: schema.AutoUUID}, strField("order_no")}, "id"),
		entity.Define("pick", entity.EntityConfig{
			Table: "picks", PrimaryKey: []string{"order_store", "pick_id"},
			Fields:    []schema.Field{strField("order_store"), reqStr("pick_id"), strField("order_no"), strField("alt_no")},
			Relations: []entity.Relation{entity.BelongsTo("order", "order", "order_store", "order_no"), entity.BelongsTo("alt", "order", "order_store", "alt_no")},
		}.WithTimestamps(false)),
	}
}

func seedKeptKeyApp(t *testing.T, db *sql.DB) *App {
	t.Helper()
	useIDHolderOwner(t)
	app := relApp(t, db, keptKeyEntities()...)
	relDo(t, app, "alice", "POST", "/orders", map[string]any{"store": "A", "no": "7"})
	for _, o := range [][2]string{{"A", "8"}, {"A", "9"}, {"B", "7"}} {
		relDo(t, app, "bob", "POST", "/orders", map[string]any{"store": o[0], "no": o[1]})
	}
	return app
}

// Each reference reads as the row will hold it, one at a time. A create
// that drops a ReadOnly column holds its default; an upsert cannot know a
// generated column, which its two arms write differently; a PATCH moving
// one reference leaves another that shares its kept column alone; and a
// reference with a null column names no row.
func TestCompositeForeignKeyHeldColumn(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		app := seedKeptKeyApp(t, db)
		// (B, 7) is bob's, but the INSERT drops order_store and the row would hold (A, 7), alice's.
		checkKeyedStatus(t, app, "bob", "POST", "/chits", map[string]any{"id": "c1", "order_store": "B", "order_no": "7"}, http.StatusNotFound)
		relDo(t, app, "bob", "POST", "/chits", map[string]any{"id": "c2", "order_no": "8"})
		ctx := handler.SetUser(context.Background(), relUser("bob"))
		wantValidationErr(t, err2(mustCrudHandler(t, app, "tag").UpsertOne(ctx, map[string]any{"id": "t1", "order_store": "B", "order_no": "7"})), "upsert writing generated store")
		// Every column generated: the conflict arm moves nothing, and the insert arm writes (A, 7), alice's.
		checkErr(t, err2(mustCrudHandler(t, app, "gen").UpsertOne(ctx, map[string]any{"id": "g1", "order_store": "A", "order_no": "7"})), "bob upserting gen onto alice's order")
		relDo(t, app, "bob", "POST", "/picks", map[string]any{"order_store": "A", "pick_id": "p1", "order_no": "8", "alt_no": "8"})
		relDo(t, app, "bob", "PATCH", "/picks/A/p1", map[string]any{"order_no": "9"})
		relDo(t, app, "bob", "PATCH", "/picks/A/p1", map[string]any{"alt_no": nil})
		row, _ := relDo(t, app, "bob", "GET", "/picks/A/p1", nil).(map[string]any)
		checkTruef(t, row["orderNo"] == "9" && row["altNo"] == nil, "pick holds %v / %v, want 9 / null", row["orderNo"], row["altNo"])
	})
}

// A reference through the tenant column holds the caller's tenant: the
// create drops the column from the body and the lookup reads the tenant
// the INSERT writes.
func TestCompositeForeignKeyTenantColumn(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		useIDHolderOwner(t)
		app := relApp(t, db,
			entity.Define("torder", entity.EntityConfig{Table: "torders", PrimaryKey: []string{"tenant_id", "no"}, Fields: []schema.Field{reqStr("tenant_id"), reqStr("no"), strField("owner_id")}, Scope: &entity.ScopeConfig{MultiTenant: true, OwnerField: "owner_id"}}.WithTimestamps(false)),
			entity.Define("bin", entity.EntityConfig{Table: "bins", Fields: strFields("tenant_id", "order_no"), Relations: []entity.Relation{entity.BelongsTo("order", "torder", "tenant_id", "order_no")}, Scope: &entity.ScopeConfig{MultiTenant: true}}.WithTimestamps(false)),
		)
		execSQL(t, db, `INSERT INTO torders (tenant_id, no, owner_id) VALUES ('ta', '1', 'alice'), ('ta', '2', 'bob')`)
		ch, bob := mustCrudHandler(t, app, "bin"), tenant.SetTenantID(handler.SetUser(context.Background(), relUser("bob")), "ta")
		checkErr(t, err2(ch.CreateOne(bob, map[string]any{"order_no": "1"})), "create on alice's order")
		wantNoErrf(t, err2(ch.CreateOne(bob, map[string]any{"order_no": "2"})), "create on bob's order")
		wantNoErrf(t, err2(ch.UpsertOne(bob, map[string]any{"id": "b1", "order_no": "2"})), "upsert on bob's order")
		checkErr(t, err2(ch.UpsertOne(bob, map[string]any{"id": "b2", "order_no": "1"})), "upsert on alice's order")
		wantNoErrf(t, err2(NewTypedQuery[struct{}](ch).UpdateAll(bob, map[string]any{"order_no": "2"})), "bulk update on bob's order")
		checkErr(t, err2(NewTypedQuery[struct{}](ch).UpdateAll(bob, map[string]any{"order_no": "1"})), "bulk update on alice's order")
	})
}

// A reference through the owner column holds the caller's owner on the
// upsert's conflict update and the bulk update, which keep it; a
// cross-owner bulk update reaches other owners' rows, so it does not.
func TestCompositeForeignKeyOwnerColumn(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		useIDHolderOwner(t)
		app := relApp(t, db,
			entity.Define("oorder", entity.EntityConfig{Table: "oorders", PrimaryKey: []string{"owner_id", "no"}, Fields: []schema.Field{reqStr("owner_id"), reqStr("no")}}.WithTimestamps(false)),
			entity.Define("obin", entity.EntityConfig{Table: "obins", Fields: strFields("owner_id", "order_no"), Relations: []entity.Relation{entity.BelongsTo("order", "oorder", "owner_id", "order_no")}, Scope: &entity.ScopeConfig{OwnerField: "owner_id"}}.WithTimestamps(false)),
		)
		execSQL(t, db, `INSERT INTO oorders (owner_id, no) VALUES ('alice', '1'), ('bob', '2')`)
		ch, bob := mustCrudHandler(t, app, "obin"), handler.SetUser(context.Background(), relUser("bob"))
		wantNoErrf(t, err2(ch.UpsertOne(bob, map[string]any{"id": "b1", "order_no": "2"})), "upsert on bob's order")
		checkErr(t, err2(ch.UpsertOne(bob, map[string]any{"id": "b1", "order_no": "1"})), "upsert on nonexistent (bob, 1)")
		wantNoErrf(t, err2(NewTypedQuery[struct{}](ch).UpdateAll(bob, map[string]any{"order_no": "2"})), "bulk update on bob's order")
		checkErr(t, err2(NewTypedQuery[struct{}](ch).UpdateAll(bob, map[string]any{"order_no": "1"})), "bulk update on nonexistent (bob, 1)")
		checkErr(t, err2(NewTypedQuery[struct{}](ch).UpdateAll(owner.AllowCrossOwner(bob), map[string]any{"order_no": "2"})), "cross-owner bulk update")
	})
}

// A write checks the reference the row will hold. A PATCH that moves the
// store of a line keyed on it keeps the stored store, so the check reads
// that; the upsert and bulk update, which cannot read one stored tuple,
// refuse moving part of a reference they keep the rest of; and a blank
// tuple is a reference like any other.
func TestCompositeForeignKeyKeptColumn(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		app := seedKeptKeyApp(t, db)
		relDo(t, app, "bob", "POST", "/lines", map[string]any{"order_store": "A", "line_id": "l1", "order_no": "8"})
		// (B, 7) is bob's, but the row would hold (A, 7), alice's.
		checkKeyedStatus(t, app, "bob", "PATCH", "/lines/A/l1", map[string]any{"order_store": "B", "order_no": "7"}, http.StatusNotFound)
		checkAnyEq(t, relField(relDo(t, app, "bob", "GET", "/lines/A/l1", nil), "orderNo"), "8")
		relDo(t, app, "bob", "PATCH", "/lines/A/l1", map[string]any{"order_no": "9"})
		relDo(t, app, "bob", "PATCH", "/lines/A/l1", map[string]any{"order_store": "B", "sku": "y"})
		checkAnyEq(t, relField(relDo(t, app, "bob", "GET", "/lines/A/l1", nil), "orderNo"), "9")
		execSQL(t, db, `INSERT INTO orders (store, no, owner_id) VALUES ('', '', 'alice')`)
		rec := serveKeyedAs(t, app, "bob", "POST", "/lines", map[string]any{"order_store": "", "line_id": "l2", "order_no": ""})
		checkTruef(t, rec.Code == http.StatusNotFound || rec.Code == http.StatusBadRequest, "blank key tuple = %d %s", rec.Code, rec.Body)
		ctx := handler.SetUser(context.Background(), relUser("bob"))
		wantValidationErr(t, err2(NewTypedQuery[struct{}](mustCrudHandler(t, app, "line")).UpdateAll(ctx, map[string]any{"order_store": "B", "order_no": "7"})), "bulk update under kept store")
		wantValidationErr(t, err2(mustCrudHandler(t, app, "slip").UpsertOne(ctx, map[string]any{"id": "s1", "order_store": "A", "order_no": "8"})), "upsert under ReadOnly store")
	})
}

// The columns of a two-column foreign key are plain fields, typed by their
// own declarations; one whose type differs from the key column it
// references is refused before any DDL runs.
func TestCompositeForeignKeyTypes(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		err := AutoMigrate(db, regWith(t, orderEntities(nil, schema.String)...))
		wantErrIs(t, err, entity.ErrForeignKeyShape)
		wantErrContains(t, err, "order_no")
	})
}

// A raw migrate.Table references a two-column key through Columns.
func TestTableCompositeForeignKey(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		reg := regWith(t,
			(migrate.Table{Name: "stores_orders", Columns: []migrate.Column{{Name: "store", Type: schema.String, PrimaryKey: true}, {Name: "no", Type: schema.Int, PrimaryKey: true}}}).ToEntity(),
			(migrate.Table{Name: "order_notes", Columns: []migrate.Column{{Name: "id", Type: schema.String, PrimaryKey: true}, {Name: "order_store", Type: schema.String}, {Name: "order_no", Type: schema.Int}}, ForeignKeys: []migrate.ForeignKey{{Columns: []string{"order_store", "order_no"}, RefTable: "stores_orders"}}}).ToEntity(),
		)
		mustf(t, AutoMigrate(db, reg), "AutoMigrate")
		execSQL(t, db, `INSERT INTO stores_orders (store, no) VALUES ('s1', 7)`, `INSERT INTO order_notes (id, order_store, order_no) VALUES ('n1', 's1', 7)`)
		checkErr(t, err2(db.Exec(`INSERT INTO order_notes (id, order_store, order_no) VALUES ('n2', 's1', 8)`)), "note on missing order accepted")
	})
}

// A many_to_many cascade inserts its pivot row through the pivot's own
// belongs_to checks: a tagging references the grant keyed on its
// (post_id, tag_id), so linking a tag needs the caller's grant, however
// the many_to_many spells the link columns.
func TestCascadePivotForeignKey(t *testing.T) {
	for _, link := range [][2]string{{"post_id", "tag_id"}, {"POST_ID", "TAG_ID"}} {
		t.Run(link[0], func(t *testing.T) { cascadePivotForeignKey(t, link) })
	}
}

func cascadePivotForeignKey(t *testing.T, link [2]string) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		useIDHolderOwner(t)
		pair := strFields("post_id", "tag_id")
		app := relApp(t, db,
			entity.Define("grant", entity.EntityConfig{Table: "grants", PrimaryKey: []string{"post_id", "tag_id"}, Fields: append(slices.Clone(pair), strField("owner_id")), Scope: &entity.ScopeConfig{OwnerField: "owner_id"}}.WithTimestamps(false)),
			entity.Define("tagging", entity.EntityConfig{Table: "taggings", PrimaryKey: []string{"post_id", "tag_id"}, Fields: pair, Relations: []entity.Relation{entity.BelongsTo("grant", "grant", "post_id", "tag_id")}}.WithTimestamps(false)),
			entity.Define("tag", entity.EntityConfig{Table: "tags", Fields: strFields("name")}.WithTimestamps(false)),
			entity.Define("post", entity.EntityConfig{Table: "posts", Fields: strFields("title"), Relations: []entity.Relation{entity.ManyToMany("tags", "tag", "taggings", link[0], link[1]).Cascade()}}.WithTimestamps(false)),
		)
		id := func(data any) string { return fmt.Sprint(data.(map[string]any)["id"]) }
		post := id(relDo(t, app, "bob", "POST", "/posts", map[string]any{"title": "p"}))
		alices := id(relDo(t, app, "bob", "POST", "/tags", map[string]any{"name": "a"}))
		bobs := id(relDo(t, app, "bob", "POST", "/tags", map[string]any{"name": "b"}))
		must(t, err2(db.Exec(`INSERT INTO grants (post_id, tag_id, owner_id) VALUES ($1, $2, 'alice'), ($1, $3, 'bob')`, post, alices, bobs)))
		checkTruef(t, serveKeyedAs(t, app, "bob", "PATCH", "/posts/"+post, map[string]any{"tags": []any{alices}}).Code >= 400, "bob linked through alice's grant")
		relDo(t, app, "bob", "PATCH", "/posts/"+post, map[string]any{"tags": []any{bobs}})
		checkEq(t, queryInt(t, db, `SELECT COUNT(*) FROM taggings WHERE post_id = $1`, post), 1)
	})
}

// A transition may not write a column of a multi-column belongs_to on
// its table: not the entity's own, another version's, or another name's
// over the same table. A move writes its column with no reference check.
// Registration refuses it, so an app that never migrates is covered.
func TestTransitionForeignKeyTable(t *testing.T) {
	fields := []schema.Field{
		strField("store"),
		{Name: "status", Type: schema.Enum, Default: "a", Values: []string{"a", "b"}},
		{Name: "note", Type: schema.Enum, Default: "a", Values: []string{"a", "b"}},
		{Name: "day", Type: schema.Date},
	}
	decl := func(name, v string, rel *entity.Relation, field, stamp string) *entity.Entity {
		cfg := entity.EntityConfig{Table: "lines", Fields: fields}
		if rel != nil {
			cfg.Relations = []entity.Relation{*rel}
		}
		if field != "" {
			cfg.States = &entity.StatesConfig{Field: field, Transitions: []entity.Transition{{Key: "go", From: []string{"a"}, To: "b", Stamp: stamp}}}
		}
		e := entity.Define(name, cfg)
		e.Version = v
		return e
	}
	belongs := func(col string) *entity.Relation { r := entity.BelongsTo("order", "orders", "store", col); return &r }
	hasMany := entity.HasMany("items", "items", "store", "status")
	for _, c := range []struct {
		name, refused string
		decls         []*entity.Entity
	}{
		{"own states", "status", []*entity.Entity{decl("lines", "", belongs("status"), "status", "")}},
		{"relation first", "status", []*entity.Entity{decl("lines", "/api/v1", belongs("status"), "", ""), decl("lines", "/api/v2", nil, "status", "")}},
		{"states first", "status", []*entity.Entity{decl("lines", "/api/v1", nil, "status", ""), decl("lines", "/api/v2", belongs("status"), "", "")}},
		{"stamp", "day", []*entity.Entity{decl("lines", "/api/v1", belongs("day"), "", ""), decl("lines", "/api/v2", nil, "note", "day")}},
		{"other name", "status", []*entity.Entity{decl("lines", "", belongs("status"), "", ""), decl("workflow_lines", "", nil, "status", "")}},
		{"states elsewhere", "", []*entity.Entity{decl("lines", "/api/v1", belongs("status"), "", ""), decl("lines", "/api/v2", nil, "note", "day")}},
		{"has_many", "", []*entity.Entity{decl("lines", "/api/v1", &hasMany, "", ""), decl("lines", "/api/v2", nil, "status", "")}},
	} {
		t.Run(c.name, func(t *testing.T) {
			last := len(c.decls) - 1
			err := regWith(t, c.decls[:last]...).Register(c.decls[last])
			if c.refused != "" {
				wantErrContains(t, err, fmt.Sprintf("write %q", c.refused))
				return
			}
			must(t, err)
		})
	}
}

// Including a relation that is also a key column replaces its value with
// the related row; the cursor still pages on the stored key.
func TestCursorIncludeOnKeyRelation(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		team := entity.Define("team", entity.EntityConfig{Table: "teams", Fields: []schema.Field{autoIntID(), strField("name")}}.WithTimestamps(false))
		slot := entity.Define("slot", entity.EntityConfig{Table: "slots", Fields: []schema.Field{{Name: "team_id", Type: schema.Relation, To: "team", Required: true}, reqStr("position")}, PrimaryKey: []string{"team_id", "position"}}.WithTimestamps(false))
		app := relApp(t, db, team, slot)
		tid := relID(t, app, "/teams", map[string]any{"name": "Owls"})
		for _, pos := range []string{"a", "b", "c"} {
			relDo(t, app, "", "POST", "/slots", map[string]any{"team_id": tid, "position": pos})
		}
		var seen []string
		cursor := ""
		for range 5 {
			rec := serveKeyedAs(t, app, "", "GET", "/slots?limit=1&include=team_id&cursor="+url.QueryEscape(cursor), nil)
			wantStatus(t, rec, http.StatusOK)
			page := decodeCursorPage(t, rec.Body.String())
			for _, row := range page.Data {
				seen = append(seen, row["position"].(string))
			}
			if !page.HasMore {
				break
			}
			cursor = page.Cursor
		}
		wantTruef(t, slices.Equal(seen, []string{"a", "b", "c"}), "paged positions = %v, want [a b c]", seen)
	})
}

// A belongs-to cascade needs only the target's key, so a parent keyed on
// two columns still creates its nested author.
func TestCascadeBelongsToCompositeParent(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		author := entity.Define("author", entity.EntityConfig{Table: "authors", Fields: []schema.Field{autoIntID(), strField("name")}}.WithTimestamps(false))
		post := entity.Define("post", entity.EntityConfig{Table: "posts", Fields: []schema.Field{reqInt("author_id"), reqStr("slug")}, PrimaryKey: []string{"author_id", "slug"}, Relations: []entity.Relation{entity.BelongsTo("author", "author", "author_id").WithCascadeWrite(true)}}.WithTimestamps(false))
		app := relApp(t, db, author, post)
		wantStatus(t, serveKeyedAs(t, app, "", "POST", "/posts", map[string]any{"slug": "hello", "author": map[string]any{"name": "Ann"}}), http.StatusCreated)
		wantEq(t, queryInt(t, db, "SELECT COUNT(*) FROM posts"), 1)
	})
}

// SplitKey refuses an empty part, so a row with a blank key column could
// never be named again; the write is refused instead.
func TestCompositeKeyRefusesBlankPart(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		pair := entity.Define("pair", entity.EntityConfig{Table: "pairs", Fields: strFields("a", "b", "note"), PrimaryKey: []string{"a", "b"}}.WithTimestamps(false))
		app := relApp(t, db, pair)
		refused := func(rec *httptest.ResponseRecorder) {
			t.Helper()
			checkTruef(t, rec.Code == http.StatusBadRequest || rec.Code == http.StatusUnprocessableEntity, "blank key = %d %s", rec.Code, rec.Body)
		}
		refused(serveKeyedAs(t, app, "", "POST", "/pairs", map[string]any{"a": "", "b": "x"}))
		relDo(t, app, "", "POST", "/pairs", map[string]any{"a": "k", "b": "x"})
		refused(serveKeyedAs(t, app, "", "PATCH", "/pairs/k/x", map[string]any{"a": ""}))
	})
}

// compositeApp serves the composite-keyed enrollments over HTTP.
func compositeApp(t *testing.T, db *sql.DB) *App {
	t.Helper()
	mustf(t, AutoMigrate(db, enrollmentRegistry(t, true)), "AutoMigrate")
	app := newSQLApp(t, db, WithoutDefaultMiddleware())
	app.Use(stubAuthMiddleware)
	app.Entity("enrollment", enrollment(true).Config)
	return app
}

func serveKeyed(t *testing.T, app *App, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	return serveReq(t, app.Router(), method, path, body, withJSON())
}

func wantGrade(t *testing.T, app *App, path string, wantCode int, wantG string) {
	t.Helper()
	rec := serveKeyed(t, app, "GET", path, nil)
	wantStatus(t, rec, wantCode)
	if wantG != "" {
		g, _ := decodeJSON[struct{ Data map[string]any }](t, rec).Data["grade"].(string)
		wantEq(t, g, wantG, path)
	}
}

// A composite-keyed entity names a record with one path segment per key
// column, and a value holding a slash travels escaped in its segment.
func TestCompositeKeyRoutes(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		app := compositeApp(t, db)
		wantStatus(t, serveKeyed(t, app, "POST", "/enrollments", map[string]any{"student_id": "s/1", "course_id": "c9", "grade": "A"}), http.StatusCreated)
		serveKeyed(t, app, "POST", "/enrollments", map[string]any{"student_id": "s/1", "course_id": "c8", "grade": "C"})
		wantGrade(t, app, "/enrollments/s%2F1/c9", http.StatusOK, "A")
		wantStatus(t, serveKeyed(t, app, "PATCH", "/enrollments/s%2F1/c9", map[string]any{"grade": "B"}), http.StatusOK)
		wantGrade(t, app, "/enrollments/s%2F1/c9", http.StatusOK, "B")
		wantGrade(t, app, "/enrollments/s%2F1/c8", http.StatusOK, "C")
		wantGrade(t, app, "/enrollments/s1/c9", http.StatusNotFound, "")
		wantTruef(t, serveKeyed(t, app, "DELETE", "/enrollments/s%2F1/c9", nil).Code < 300, "DELETE failed")
		wantGrade(t, app, "/enrollments/s%2F1/c9", http.StatusNotFound, "")
		wantGrade(t, app, "/enrollments/s%2F1/c8", http.StatusOK, "C")
	})
}

// An integer key takes its canonical decimal only: "01" would reach the
// row keyed 1 through either database's coercion, under an id a Decider
// asked about the string never saw.
func TestIntKeyRefusesAliases(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		app := migratedAuthApp(t, db, "seat", entity.EntityConfig{Table: "seats", Fields: []schema.Field{reqInt("room_no"), reqInt("seat_no"), strField("label")}, PrimaryKey: []string{"room_no", "seat_no"}}.WithTimestamps(false))
		wantStatus(t, serveKeyed(t, app, "POST", "/seats", map[string]any{"room_no": 1, "seat_no": 2, "label": "kept"}), http.StatusCreated)
		wantStatus(t, serveKeyed(t, app, "GET", "/seats/1/2", nil), http.StatusOK)
		for _, path := range []string{"/seats/01/2", "/seats/1/+2", "/seats/1/2.0"} {
			checkStatus(t, serveKeyed(t, app, "GET", path, nil), http.StatusNotFound)
			checkStatus(t, serveKeyed(t, app, "PATCH", path, map[string]any{"label": "aliased"}), http.StatusNotFound)
		}
		serveKeyed(t, app, "PATCH", "/seats/_batch", map[string]any{"items": []any{map[string]any{"roomNo": "01", "seatNo": 2, "label": "aliased"}}})
		checkEq(t, queryStr(t, db, `SELECT label FROM seats WHERE room_no = 1 AND seat_no = 2`), "kept")
	})
}

// A key column whose type the database chose compares a second spelling
// equal: a Postgres UUID matches either case, as does a SQLite NOCASE
// column. A record id still names one spelling, the row's own.
func TestUnmanagedKeyRefusesAliases(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, dialect Dialect) {
		col := "TEXT COLLATE NOCASE"
		if dialect == DialectPostgres {
			col = "UUID"
		}
		execSQL(t, db, `CREATE TABLE claims (room `+col+`, slot TEXT, label TEXT, PRIMARY KEY (room, slot))`)
		const room = "550e8400-e29b-41d4-a716-446655440000"
		must(t, err2(db.Exec(`INSERT INTO claims (room, slot, label) VALUES ($1, 'x', 'kept')`, room)))
		app := newSQLApp(t, db, WithoutDefaultMiddleware())
		app.Use(stubAuthMiddleware)
		app.Entity("claim", entity.EntityConfig{Table: "claims", Fields: []schema.Field{{Name: "room", Type: schema.UUID, Required: true}, reqStr("slot"), strField("label")}, PrimaryKey: []string{"room", "slot"}, Unmanaged: true}.WithTimestamps(false))
		wantStatus(t, serveKeyed(t, app, "GET", "/claims/"+room+"/x", nil), http.StatusOK)
		alias := "/claims/" + strings.ToUpper(room) + "/x"
		checkStatus(t, serveKeyed(t, app, "GET", alias, nil), http.StatusNotFound)
		checkStatus(t, serveKeyed(t, app, "PATCH", alias, map[string]any{"label": "aliased"}), http.StatusNotFound)
		checkEq(t, queryStr(t, db, `SELECT label FROM claims`), "kept")
	})
}

func checkUnmanagedKeyCase(t *testing.T, db *sql.DB, name, column, aliasVal string) {
	t.Helper()
	table := "codes_" + name
	execSQL(t, db, `CREATE TABLE `+table+` (code `+column+`, scope TEXT, label TEXT, PRIMARY KEY (code, scope))`, `INSERT INTO `+table+` (code, scope, label) VALUES ('ab', 's', 'kept')`)
	stored := queryStr(t, db, `SELECT code FROM `+table)
	app := newSQLApp(t, db, WithoutDefaultMiddleware())
	app.Use(stubAuthMiddleware)
	app.Entity("code_"+name, entity.EntityConfig{Table: table, Fields: []schema.Field{reqStr("code"), reqStr("scope"), strField("label")}, PrimaryKey: []string{"code", "scope"}, Unmanaged: true}.WithTimestamps(false))
	own := "/" + table + "/" + entity.JoinKey([]string{stored, "s"})
	wantStatus(t, serveKeyed(t, app, "GET", own, nil), http.StatusOK)
	if aliasVal == "" {
		return
	}
	alias := "/" + table + "/" + entity.JoinKey([]string{aliasVal, "s"})
	checkStatus(t, serveKeyed(t, app, "GET", alias, nil), http.StatusNotFound)
	checkStatus(t, serveKeyed(t, app, "PATCH", alias, map[string]any{"label": "aliased"}), http.StatusNotFound)
	checkStatus(t, serveKeyed(t, app, "DELETE", alias, nil), http.StatusNotFound)
	checkStatus(t, serveKeyed(t, app, "PATCH", own, map[string]any{"label": "owned"}), http.StatusOK)
}

// An Unmanaged key column's own spelling is the one the database stores:
// a Postgres CHAR(n) pads it, and its id carries the padding. A spelling
// equality accepts beside it (the unpadded value, another case under a
// nondeterministic collation) names no record.
func TestUnmanagedKeyOwnSpelling(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, dialect Dialect) {
		type keyCase struct{ name, column, alias string }
		cases := []keyCase{{"char", "CHAR(5)", ""}, {"nocase", "TEXT COLLATE NOCASE", "AB"}}
		if dialect == DialectPostgres {
			execSQL(t, db, `CREATE COLLATION IF NOT EXISTS ci_key (provider = icu, locale = 'und-u-ks-level2', deterministic = false)`)
			cases = []keyCase{{"char", "CHAR(5)", "ab"}, {"collation", "TEXT COLLATE ci_key", "AB"}}
		}
		for _, c := range cases {
			t.Run(c.name, func(t *testing.T) { checkUnmanagedKeyCase(t, db, c.name, c.column, c.alias) })
		}
	})
}

// A move on an entity whose key holds a column named "key" reads the
// move from its own wildcard, not from the key column's.
func TestCompositeKeyTransition(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		app := migratedAuthApp(t, db, "setting", entity.EntityConfig{
			Table: "settings", PrimaryKey: []string{"scope", "key"},
			Fields: []schema.Field{reqStr("scope"), reqStr("key"), {Name: "status", Type: schema.Enum, Default: "draft", Values: []string{"draft", "live"}}},
			States: &entity.StatesConfig{Field: "status", Initial: []string{"draft"}, Transitions: []entity.Transition{{Key: "publish", From: []string{"draft"}, To: "live"}}},
		}.WithTimestamps(false))
		wantStatus(t, serveKeyed(t, app, "POST", "/settings", map[string]any{"scope": "site", "key": "theme", "status": "draft"}), http.StatusCreated)
		wantStatus(t, serveKeyed(t, app, "POST", "/settings/site/theme/transitions/publish", nil), http.StatusOK)
		wantAnyEq(t, decodeJSON[struct{ Data map[string]any }](t, serveKeyed(t, app, "GET", "/settings/site/theme", nil)).Data["status"], "live")
	})
}

// TestRegistry_RejectsConflictingRelationsAcrossVersions pins the F9
// invariant, two versions of one entity share a physical table, so a
// relation on the same column/key MUST reference the same target. The gate
// fires for EVERY relation type, not only BelongsTo: a HasOne, a
// ManyToMany, or a name-deduped logical relation that diverges across
// versions is rejected at registration with a message naming the conflict.
// Each subtest registers a v1, then a conflicting v2, and expects the
// registration to panic.
func TestRegistry_RejectsConflictingRelationsAcrossVersions(t *testing.T) {
	widgetCfg := func(rels []entity.Relation) EntityConfig {
		return EntityConfig{Table: "widgets", Fields: strFields("title"), Relations: rels, Exposure: &ExposureConfig{CRUD: new(false)}}.WithTimestamps(false)
	}
	for _, tc := range []struct {
		name   string
		v1, v2 []entity.Relation
	}{
		{"HasOne_name_dedup", []entity.Relation{{Type: entity.RelHasOne, Name: "profile", Entity: "profiles"}}, []entity.Relation{{Type: entity.RelHasOne, Name: "profile", Entity: "avatars"}}},
		{"ManyToMany_fk_target", []entity.Relation{{Type: entity.RelManyToMany, Name: "tags", Entity: "tags", ForeignKey: []string{"tag_id"}, ForeignKeyTarget: "id"}}, []entity.Relation{{Type: entity.RelManyToMany, Name: "tags", Entity: "labels", ForeignKey: []string{"tag_id"}, ForeignKeyTarget: "id"}}},
		{"extra_relation_skipped_then_conflict", []entity.Relation{{Type: entity.RelHasMany, Name: "comments", Entity: "comments", ForeignKey: []string{"post_id"}}}, []entity.Relation{{Type: entity.RelHasMany, Name: "likes", Entity: "likes", ForeignKey: []string{"like_id"}}, {Type: entity.RelHasMany, Name: "comments", Entity: "other_comments", ForeignKey: []string{"post_id"}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app := NewApp(WithoutDefaultMiddleware())
			app.GroupEntity(app.Group("/v1"), "widgets", widgetCfg(tc.v1))
			mustPanicContains(t, "incompatible definitions across versions", func() { app.GroupEntity(app.Group("/v2"), "widgets", widgetCfg(tc.v2)) })
		})
	}
}

// ent-1: Registry.Register must run Entity.Validate so misconfigs surface at
// registration time with the actionable message, not as an opaque SQL error
// three phases later.
func TestRegisterRejectsInvalidConfig(t *testing.T) {
	e := entity.Define("posts", entity.EntityConfig{Fields: strFields("title", "title")})
	wantErrContains(t, NewRegistry().Register(e), "duplicate field")
}

func TestRegistryZeroValueRegistersEntity(t *testing.T) {
	var registry Registry
	ent := Define("Task", EntityConfig{})
	must(t, registry.Register(ent))
	got, err := registry.Get("Task")
	must(t, err)
	wantEq(t, got, ent)
}

// checkRowIsolationCompat stops two versions of one entity disagreeing on
// MultiTenant / OwnerField / SoftDelete, on the principle that letting them
// differ makes the weaker version a bypass of the stronger one over the SHARED
// PHYSICAL TABLE.
//
// EntityConfig.Access and EntityConfig.Public are enforced per-version by the
// very same CRUD handlers (framework/crud/owner.go permissionForOp reads
// ch.Entity.Config.Access; requireAuthenticated reads Config.Public), against
// the very same table, and they are NOT compared. A v2 declaring blank
// Access, or Public: true, is a straight authz/authn bypass of v1 reached by
// changing one path prefix.
//
// Note Public's own doc: "Has no effect when OwnerField or Access is set",
// so the Public case bites exactly when v1's only protection is the
// framework's secure-by-default session requirement, which is the default
// posture for every entity that does not opt into owner scoping.
func TestVersionsMustAgreeOnAccess(t *testing.T) {
	titleOnly := strFields("title")
	withOwner := []schema.Field{strField("title"), {Name: "owner_id", Type: schema.String, Hidden: true}}
	for _, tc := range []struct {
		name, want string
		v1, v2     entity.EntityConfig
	}{
		{"RBAC-gated beside un-gated", "access", entity.EntityConfig{Fields: titleOnly, Exposure: &entity.ExposureConfig{Access: entity.AccessControl{Read: "records:read"}}}, entity.EntityConfig{Fields: titleOnly}},
		{"session-required beside Public", "public", entity.EntityConfig{Fields: titleOnly}, entity.EntityConfig{Fields: titleOnly, Exposure: &entity.ExposureConfig{Public: true}}},
		{"owner-scoped beside cross-owner-read", "cross", entity.EntityConfig{Fields: withOwner, Scope: &entity.ScopeConfig{OwnerField: "owner_id"}}, entity.EntityConfig{Fields: withOwner, Scope: &entity.ScopeConfig{OwnerField: "owner_id", CrossOwnerRead: "records:read_all"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := regTwoVersions(t, tc.v1, tc.v2)
			wantErr(t, err, "accepted incompatible versions")
			checkContains(t, strings.ToLower(err.Error()), tc.want)
		})
	}
}

const shapeTestSecret = "0123456789abcdef0123456789abcdef"

// refuses is a finding naming the component that raised it.
func refuses(tag string) []DeployFinding {
	return []DeployFinding{{Refuse: true, Problem: tag + " refuses.", Fix: "Fix " + tag + "."}}
}

type (
	heldStorage      struct{ upload.Storage }
	heldIdempotency  struct{ middleware.IdempotencyStore }
	heldFlags        struct{ featureflag.Store }
	heldA2A          struct{ a2a.Store }
	heldQueue        struct{}
	heldLease        struct{}
	sliceChecker     struct{ v any }
	shapeSessionHost struct{ stubMount }
	panickingChecker struct{ stubPlugin }
)

func (heldStorage) CheckDeployShape(DeployShape) []DeployFinding       { return refuses("storage") }
func (heldIdempotency) CheckDeployShape(DeployShape) []DeployFinding   { return refuses("idempotency") }
func (heldFlags) CheckDeployShape(DeployShape) []DeployFinding         { return refuses("flags") }
func (heldA2A) CheckDeployShape(DeployShape) []DeployFinding           { return refuses("a2a") }
func (heldQueue) Start(context.Context)                                {}
func (heldQueue) Close() error                                         { return nil }
func (heldQueue) CheckDeployShape(DeployShape) []DeployFinding         { return refuses("queue") }
func (heldLease) Acquire(context.Context) (bool, func(), error)        { return true, func() {}, nil }
func (sliceChecker) CheckDeployShape(DeployShape) []DeployFinding      { return nil }
func (*shapeSessionHost) SetSessionKey([]byte)                         {}
func (*panickingChecker) CheckDeployShape(DeployShape) []DeployFinding { panic("boom") }

type shapeStub struct {
	stubPlugin
	checkFn func(DeployShape) []DeployFinding
}

func (*shapeStub) Mount(*router.Router)                              {}
func (s *shapeStub) CheckDeployShape(sh DeployShape) []DeployFinding { return s.checkFn(sh) }

func refusingBatteryStub() *shapeStub {
	return &shapeStub{
		stubPlugin: stubPlugin{name: "shape-refuser"},
		checkFn: func(s DeployShape) []DeployFinding {
			return []DeployFinding{{Refuse: true, Problem: "the battery refuses " + s.String() + ".", Fix: "Fix it."}}
		},
	}
}

func shapeApp(t *testing.T, db *sql.DB, opts ...AppOption) (*App, *bytes.Buffer) {
	t.Helper()
	logs, logger := newTextLogger()
	base := []AppOption{WithLogger(logger)}
	if db != nil {
		base = append(base, WithDB(db))
	}
	app := bareApp(append(base, opts...)...)
	app.Entity("posts", titleCfg())
	return app, logs
}

func replicatedShapeApp(t *testing.T, opts ...AppOption) (*App, *bytes.Buffer) {
	t.Helper()
	clearShapeEnv(t)
	return shapeApp(t, nil, append([]AppOption{WithDeployShape(DeployShape{Replicas: 2}), WithSecret(shapeTestSecret)}, opts...)...)
}

func checkShape(app *App) error { return app.checkDeployShape(context.Background(), true) }

// shapeMigrate boots app through Main's migrate command, which runs the
// deploy shape check without binding a port, and returns the exit code
// and stderr.
func shapeMigrate(t *testing.T, app *App) (int, string) {
	t.Helper()
	code, _, stderr := execMain(app, "127.0.0.1:0", "app", "migrate")
	return code, stderr
}

func wantShapeMigrateOK(t *testing.T, app *App) {
	t.Helper()
	code, stderr := shapeMigrate(t, app)
	wantTruef(t, code == 0, "exit %d, stderr %q", code, stderr)
}

func wantShapeMigrateFail(t *testing.T, app *App, wantSub string) {
	t.Helper()
	code, stderr := shapeMigrate(t, app)
	wantEq(t, code, 1)
	wantContains(t, stderr, wantSub)
}

// shapeVerdict boots app's final deploy shape pass and reports "refuse"
// with the error, "warn" with the log, or "" when nothing was found.
func shapeVerdict(t *testing.T, app *App, logs *bytes.Buffer) (string, string) {
	t.Helper()
	if err := checkShape(app); err != nil {
		return "refuse", err.Error()
	}
	if strings.Contains(logs.String(), "level=WARN msg=\"deploy shape:") {
		return "warn", logs.String()
	}
	return "", ""
}

func sqliteFileDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite3", "file:"+filepath.Join(t.TempDir(), "shape.db"))
	must(t, err)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func clearShapeEnv(t *testing.T) {
	t.Helper()
	for _, k := range []string{"GOFASTR_REPLICAS", "GOFASTR_DISK", "GOFASTR_SCALE_TO_ZERO"} {
		t.Setenv(k, "")
	}
}

func clearSetupEnv(t *testing.T) {
	t.Helper()
	t.Setenv("GOFASTR_SETUP", "")
	t.Setenv("GOFASTR_ROLE", "")
}

func postSetup(t *testing.T, addr string) {
	t.Helper()
	post(t, addr, "/setup", "application/x-www-form-urlencoded", "").Body.Close()
}

func TestDeployShapeAsksHeldValues(t *testing.T) {
	for _, tc := range []struct {
		tag  string
		opts []AppOption
		then func(*App)
	}{
		{tag: "storage", opts: []AppOption{WithFileStorage(heldStorage{})}},
		{tag: "idempotency", opts: []AppOption{WithIdempotency(middleware.IdempotencyConfig{Store: heldIdempotency{}})}},
		{tag: "flags", then: func(a *App) { a.SetFlagStore(heldFlags{}) }},
		{tag: "a2a", opts: []AppOption{WithA2A(A2AConfig{Store: heldA2A{}})}},
		{tag: "queue", then: func(a *App) { a.AddQueue(heldQueue{}) }},
	} {
		t.Run(tc.tag, func(t *testing.T) {
			app, _ := replicatedShapeApp(t, tc.opts...)
			if tc.then != nil {
				tc.then(app)
			}
			wantErrContains(t, checkShape(app), tc.tag+" refuses.")
		})
	}
}

func TestDeployShapeServeRoleSkipsQueues(t *testing.T) {
	app, _ := replicatedShapeApp(t, WithRole(RoleServe))
	app.AddQueue(heldQueue{})
	mustf(t, checkShape(app), "a serve process runs no queue, so its queue is not judged")
}

func TestDeployShapeDiskShared(t *testing.T) {
	clearShapeEnv(t)
	t.Setenv("GOFASTR_DISK", "Shared")
	app, _ := shapeApp(t, nil)
	wantEq(t, app.DeployShape().Disk, DiskShared)
}

func TestMCPCursorKeyFollowsTheAppSecret(t *testing.T) {
	clearShapeEnv(t)
	withTools := func(opts ...AppOption) *App {
		a, _ := shapeApp(t, nil, opts...)
		for i := range 101 {
			must(t, a.MCP.RegisterTool(fmt.Sprintf("tool_%03d", i), "a tool", map[string]any{"type": "object"},
				func(context.Context, map[string]any) (any, error) { return nil, nil }))
		}
		return a
	}
	list := func(a *App, cursor string) map[string]any {
		req := mcp.Request{JSONRPC: "2.0", ID: 1, Method: "tools/list"}
		if cursor != "" {
			req.Params = json.RawMessage(`{"cursor":"` + cursor + `"}`)
		}
		resp := a.MCP.HandleRequest(context.Background(), req)
		wantTruef(t, resp.Error == nil, "tools/list: %v", resp.Error)
		return unmarshalJSON[map[string]any](t, mustMarshalJSON(t, resp.Result))
	}
	one, two := withTools(WithSecret(shapeTestSecret)), withTools(WithSecret(shapeTestSecret))
	next, _ := list(one, "")["nextCursor"].(string)
	wantFalse(t, next == "", "no second page")
	tools, _ := list(two, next)["tools"].([]any)
	wantEq(t, len(tools), 1)
	// Without a secret each server keeps a random key of its own, never one derived from an empty secret.
	lone, other := withTools(), withTools()
	next, _ = list(lone, "")["nextCursor"].(string)
	req := mcp.Request{JSONRPC: "2.0", ID: 1, Method: "tools/list", Params: json.RawMessage(`{"cursor":"` + next + `"}`)}
	wantFalse(t, other.MCP.HandleRequest(context.Background(), req).Error == nil, "a server without a secret accepted another server's cursor")
}

// A worker answers only /healthz and /readyz, so the stores that serve
// requests (idempotency, A2A, the embed host, mounted components) are not
// judged there; the stores a job can use still are.
func TestDeployShapeWorkerSkipsRequestStores(t *testing.T) {
	for _, tc := range []struct {
		tag   string
		opts  []AppOption
		then  func(*testing.T, *App)
		asked bool
	}{
		{tag: "idempotency", opts: []AppOption{WithIdempotency(middleware.IdempotencyConfig{Store: heldIdempotency{}})}},
		{tag: "a2a", opts: []AppOption{WithA2A(A2AConfig{Store: heldA2A{}})}},
		{tag: "embed burn store", then: func(t *testing.T, a *App) { a.Mount(&embedMountable{host: newTestEmbedHost(t)}) }},
		{tag: "mounted", then: func(_ *testing.T, a *App) {
			a.Mount(&shapeStub{checkFn: func(DeployShape) []DeployFinding { return refuses("mounted") }})
		}},
		{tag: "storage", opts: []AppOption{WithFileStorage(heldStorage{})}, asked: true},
		{tag: "flags", then: func(_ *testing.T, a *App) { a.SetFlagStore(heldFlags{}) }, asked: true},
		{tag: "queue", then: func(_ *testing.T, a *App) { a.AddQueue(heldQueue{}) }, asked: true},
	} {
		t.Run(tc.tag, func(t *testing.T) {
			app, _ := replicatedShapeApp(t, append([]AppOption{WithRole(RoleWorker)}, tc.opts...)...)
			if tc.then != nil {
				tc.then(t, app)
			}
			err := checkShape(app)
			wantEq(t, err != nil && strings.Contains(err.Error(), tc.tag), tc.asked, tc.tag)
		})
	}
}

// The in-memory idempotency, A2A and embed burn stores refuse 3 web
// replicas, and 3 workers with the same setup pass.
func TestDeployShapeWorkersPassWithInMemoryRequestStores(t *testing.T) {
	clearShapeEnv(t)
	mustf(t, checkShape(requestStoresApp(t, RoleWorker)), "3 workers refused for stores no request reaches")
	err := checkShape(requestStoresApp(t, RoleAll))
	for _, says := range []string{"in-memory idempotency store", "in-memory A2A store", "embed burn store"} {
		wantErrContains(t, err, says)
	}
}

// requestStoresApp is an app on 3 replicas in role with the default
// in-memory idempotency and A2A stores and an embed host.
func requestStoresApp(t *testing.T, role Role) *App {
	app, _ := shapeApp(t, nil, WithDeployShape(DeployShape{Replicas: 3}), WithSecret(shapeTestSecret), WithRole(role), WithIdempotency(middleware.IdempotencyConfig{}), WithA2A(A2AConfig{}))
	app.Mount(&embedMountable{host: newTestEmbedHost(t)})
	return app
}

// The stores the framework builds by default are judged too, not only the
// ones an app passes in.
func TestDeployShapeJudgesDefaultStores(t *testing.T) {
	for _, tc := range []struct {
		name string
		opts []AppOption
		then func(*App)
		says string
	}{
		{name: "idempotency", opts: []AppOption{WithIdempotency(middleware.IdempotencyConfig{})}, says: "in-memory idempotency store"},
		{name: "local uploads", opts: []AppOption{WithFileStorage(upload.NewLocalStorage("uploads"))}, says: "Uploads saved under uploads"},
		{name: "a2a without a database", opts: []AppOption{WithA2A(A2AConfig{})}, says: "in-memory A2A store"},
		{name: "flags", then: func(a *App) { a.Flags() }, says: "in-memory flag store"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app, logs := replicatedShapeApp(t, tc.opts...)
			if tc.then != nil {
				tc.then(app)
			}
			_, text := shapeVerdict(t, app, logs)
			wantContains(t, text, tc.says)
		})
	}
}

func TestDeployShapeAsksTheMountedEmbedHost(t *testing.T) {
	app, logs := replicatedShapeApp(t)
	app.Mount(&embedMountable{host: newTestEmbedHost(t)})
	got, text := shapeVerdict(t, app, logs)
	wantEq(t, got, "refuse")
	wantContains(t, text, "embed burn store")
}

// The A2A store is built once, so the store the deploy shape check judges
// is the store the A2A server serves.
func TestA2AStoreIsResolvedOnce(t *testing.T) {
	clearShapeEnv(t)
	app, _ := shapeApp(t, nil, WithA2A(A2AConfig{}))
	first, err := app.resolveA2AStore()
	must(t, err)
	wantFalse(t, first == nil, "resolveA2AStore returned nil")
	again, _ := app.resolveA2AStore()
	wantTrue(t, again == first, "a second resolveA2AStore built another store")
}

// A component mounted with app.Mount is asked even when it is neither a
// plugin nor a battery.
func TestDeployShapeAsksMountedComponents(t *testing.T) {
	app, _ := replicatedShapeApp(t)
	app.Mount(&shapeStub{checkFn: func(DeployShape) []DeployFinding { return refuses("mounted") }})
	wantErrContains(t, checkShape(app), "mounted")
}

// A part asked through its holder and on its own is reported once.
func TestDeployShapeReportsAFindingOnce(t *testing.T) {
	app, _ := replicatedShapeApp(t)
	part := &shapeStub{checkFn: func(DeployShape) []DeployFinding { return refuses("inner") }}
	app.AddDeployShapeChecker(&shapeStub{checkFn: func(s DeployShape) []DeployFinding { return part.CheckDeployShape(s) }})
	app.AddDeployShapeChecker(part)
	err := checkShape(app)
	wantErr(t, err)
	wantEq(t, strings.Count(err.Error(), "- inner refuses"), 1)
}

// Migrate, the static export and a worker never serve the setup wizard, so
// an unfinished setup does not stop them.
func TestDeployShapeJudgesSetupOnlyWhereItIsServed(t *testing.T) {
	for _, tc := range []struct {
		name   string
		opts   []AppOption
		then   func(*testing.T, *App)
		refuse bool
	}{
		{name: "serve", refuse: true},
		{name: "migrate", then: func(_ *testing.T, a *App) { a.migrateOnly = true }},
		{name: "static export", then: func(t *testing.T, _ *App) { t.Setenv(envExport, t.TempDir()) }},
		{name: "worker", opts: []AppOption{WithRole(RoleWorker)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app, _ := replicatedShapeApp(t, append([]AppOption{WithSetup(&mockSetupRunnerSwappable{incomplete: true})}, tc.opts...)...)
			if tc.then != nil {
				tc.then(t, app)
			}
			err := checkShape(app)
			wantEq(t, err != nil && strings.Contains(err.Error(), "setup wizard"), tc.refuse)
			wantFalsef(t, !tc.refuse && err != nil, "a run that serves no wizard failed: %v", err)
		})
	}
}

// Registered modules with a database but no fanout are warned on replicas:
// a toggle reaches the others only when they restart.
func TestDeployShapeWarnsModulesWithoutAFanout(t *testing.T) {
	clearShapeEnv(t)
	app, _ := shapeApp(t, sqliteFileDB(t), WithSecret(shapeTestSecret))
	app.RegisterModule(&modStub{name: "reports", init: noopInit})
	got := app.sharedStateShapeFindings(DeployShape{Replicas: 2})
	wantFalsef(t, len(got) != 1 || got[0].Refuse || !strings.Contains(got[0].Problem, "module"), "modules with a database, no fanout: %+v", got)
}

// Flags may run on another goroutine while the boot checks the shape.
func TestDeployShapeReadsTheFlagStoreUnderItsLock(t *testing.T) {
	app, _ := replicatedShapeApp(t)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() { defer wg.Done(); app.Flags() }()
	_ = checkShape(app)
	wg.Wait()
}

func TestDeployShapeSharedStateAndHostFindings(t *testing.T) {
	clearShapeEnv(t)
	replicas := DeployShape{Replicas: 2}
	autoCert := WithTLS(TLSConfig{AutoCert: &AutoCertConfig{Domains: []string{"example.com"}, CacheDir: "certs"}})
	localCA := WithTLS(TLSConfig{LocalCA: &LocalCAConfig{Dir: "ca"}})
	regMod := func(a *App) { a.RegisterModule(&modStub{name: "reports", init: noopInit}) }
	for _, tc := range []struct {
		name     string
		shape    DeployShape
		opts     []AppOption
		then     func(*App)
		want     string
		says     string
		not      string // a finding the logs must not hold
		noSecret bool
	}{
		{name: "one replica keeps per-process state", shape: DeployShape{Replicas: 1, Disk: DiskPersistent}, noSecret: true, opts: []AppOption{WithMCP(), WithGrantStore(access.NewGrantStore(nil, access.NewRolePolicy()))}, then: regMod},
		{name: "grant store without fanout", shape: replicas, want: "refuse", says: "revoked permission", opts: []AppOption{WithGrantStore(access.NewGrantStore(sqliteFileDB(t), access.NewRolePolicy()))}},
		{name: "grant store with fanout", shape: replicas, opts: []AppOption{WithFanout(fanout.NewInProcess()), WithGrantStore(access.NewGrantStore(nil, access.NewRolePolicy()))}},
		{name: "modules without a database", shape: replicas, want: "refuse", says: "module toggles", then: regMod},
		{name: "mcp without a secret", shape: replicas, want: "warn", says: "MCP list cursors", noSecret: true, opts: []AppOption{WithMCP()}},
		{name: "autocert on replicas", shape: DeployShape{Replicas: 2, Disk: DiskShared}, want: "refuse", says: "ACME challenge", opts: []AppOption{autoCert}},
		{name: "autocert on an ephemeral disk", shape: DeployShape{Replicas: 1, Disk: DiskEphemeral}, want: "refuse", says: "rate limit", opts: []AppOption{autoCert}},
		{name: "autocert on one persistent replica", shape: DeployShape{Replicas: 1, Disk: DiskPersistent}, opts: []AppOption{autoCert}},
		{name: "mcp with a secret", shape: replicas, opts: []AppOption{WithFanout(fanout.NewInProcess()), WithMCP()}},
		{name: "mcp in a worker", shape: replicas, noSecret: true, opts: []AppOption{WithRole(RoleWorker), WithFanout(fanout.NewInProcess()), WithMCP()}},
		{name: "local CA on an ephemeral disk", shape: DeployShape{Replicas: 1, Disk: DiskEphemeral}, want: "warn", says: "LocalCA", opts: []AppOption{localCA}},
		{name: "local CA on replicas", shape: replicas, want: "warn", says: "LocalCA", opts: []AppOption{localCA}},
		{name: "setup wizard on replicas", shape: replicas, want: "refuse", says: "setup wizard", not: "stops the idle app", opts: []AppOption{WithSetup(&mockSetupRunnerSwappable{incomplete: true})}},
		{name: "headless setup on replicas", shape: replicas, opts: []AppOption{WithFanout(fanout.NewInProcess()), WithSetup(&mockSetupRunnerSwappable{incomplete: true, canHeadless: true})}},
		{name: "setup wizard scaled to zero", shape: DeployShape{Replicas: 1, ScaleToZero: true}, want: "warn", says: "setup wizard", opts: []AppOption{WithSetup(&mockSetupRunnerSwappable{incomplete: true})}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts := []AppOption{WithDeployShape(tc.shape)}
			if !tc.noSecret {
				opts = append(opts, WithSecret(shapeTestSecret))
			}
			app, logs := shapeApp(t, nil, append(opts, tc.opts...)...)
			if tc.then != nil {
				tc.then(app)
			}
			got, text := shapeVerdict(t, app, logs)
			wantEq(t, got, tc.want)
			wantContains(t, text, tc.says)
			if tc.not != "" {
				wantNotContains(t, logs.String(), tc.not)
			}
		})
	}
}

func TestDeployShapeUndeclaredChecksNothing(t *testing.T) {
	clearShapeEnv(t)
	app, logs := shapeApp(t, sqliteFileDB(t))
	wantShapeMigrateOK(t, app)
	wantNotContains(t, logs.String(), "deploy shape")
}

func TestDeployShapeFromEnv(t *testing.T) {
	t.Setenv("GOFASTR_REPLICAS", " 3 ")
	t.Setenv("GOFASTR_DISK", "Ephemeral\n")
	t.Setenv("GOFASTR_SCALE_TO_ZERO", "true")
	wantEq(t, bareApp().DeployShape(), DeployShape{Replicas: 3, Disk: DiskEphemeral, ScaleToZero: true})
	opt := DeployShape{Replicas: 1, Disk: DiskPersistent}
	wantEq(t, bareApp(WithDeployShape(opt)).DeployShape(), DeployShape{Replicas: 1, Disk: DiskPersistent, ScaleToZero: true})
	wantEq(t, bareApp(WithDeployShape(DeployShape{})).DeployShape(), DeployShape{Replicas: 3, Disk: DiskEphemeral, ScaleToZero: true})
}

func TestDeployShapeRefusesBadValues(t *testing.T) {
	for name, set := range map[string]func(t *testing.T) AppOption{
		"replicas env": func(t *testing.T) AppOption { t.Setenv("GOFASTR_REPLICAS", "two"); return nil },
		"negative env": func(t *testing.T) AppOption { t.Setenv("GOFASTR_REPLICAS", "-1"); return nil },
		"disk env":     func(t *testing.T) AppOption { t.Setenv("GOFASTR_DISK", "tmpfs"); return nil },
		"zero env":     func(t *testing.T) AppOption { t.Setenv("GOFASTR_SCALE_TO_ZERO", "sometimes"); return nil },
		"option disk":  func(*testing.T) AppOption { return WithDeployShape(DeployShape{Disk: "tmpfs"}) },
		"option count": func(*testing.T) AppOption { return WithDeployShape(DeployShape{Replicas: -2}) },
	} {
		t.Run(name, func(t *testing.T) {
			opts := []AppOption{WithDB(openTestDB(t, DialectSQLite))}
			if o := set(t); o != nil {
				opts = append(opts, o)
			}
			code, stderr := shapeMigrate(t, bareApp(opts...))
			wantFalsef(t, code != 1 || !strings.Contains(stderr, "framework: invalid") && !strings.Contains(stderr, "framework: deploy shape"), "accepted bad deploy shape: exit %d, stderr %q", code, stderr)
		})
	}
}

func TestDeployShapeRefusesSQLiteOnReplicasBeforeMigrating(t *testing.T) {
	for name, db := range map[string]*sql.DB{"file": sqliteFileDB(t), "memory": openTestDB(t, DialectSQLite)} {
		t.Run(name, func(t *testing.T) {
			app, _ := shapeApp(t, db, WithSecret(shapeTestSecret), WithDeployShape(DeployShape{Replicas: 2}))
			wantShapeMigrateFail(t, app, "2 replicas cannot share")
			wantFalse(t, migratedTable(t, db, "posts"), "the shape check ran after auto-migrate")
		})
	}
}

func TestDeployShapeRefusesSQLiteOnEphemeralDisk(t *testing.T) {
	app, _ := shapeApp(t, sqliteFileDB(t), WithDeployShape(DeployShape{Replicas: 1, Disk: DiskEphemeral}))
	wantShapeMigrateFail(t, app, "lost on every redeploy")
}

func TestDeployShapeAllowsSQLiteOnOnePersistentReplica(t *testing.T) {
	app, logs := shapeApp(t, sqliteFileDB(t), WithDeployShape(DeployShape{Replicas: 1, Disk: DiskPersistent}))
	wantShapeMigrateOK(t, app)
	wantContains(t, logs.String(), "deploy shape checked")
}

func TestDeployShapeReplicasNeedASecret(t *testing.T) {
	t.Setenv("GOFASTR_SECRET", "")
	shape := WithDeployShape(DeployShape{Replicas: 2})
	app, _ := shapeApp(t, nil, shape)
	app.Mount(&shapeSessionHost{})
	wantErrContains(t, checkShape(app), "GOFASTR_SECRET")
	with, _ := shapeApp(t, nil, WithSecret(shapeTestSecret), shape)
	with.Mount(&shapeSessionHost{})
	mustf(t, checkShape(with), "replicas with a secret")
	api, _ := shapeApp(t, nil, shape)
	mustf(t, checkShape(api), "an app that signs nothing with the secret was refused")
	worker, _ := shapeApp(t, nil, shape, WithRole(RoleWorker))
	worker.Mount(&shapeSessionHost{})
	mustf(t, checkShape(worker), "worker replicas, which serve no UI sessions, were refused")
}

func TestDeployShapeWarnsWithoutFanout(t *testing.T) {
	app, logs := replicatedShapeApp(t)
	must(t, checkShape(app))
	wantContains(t, logs.String(), "reach only the browsers connected to the replica")
}

func TestDeployShapeCron(t *testing.T) {
	app, _ := replicatedShapeApp(t)
	app.AddCron(cron.NewScheduler())
	wantErrContains(t, checkShape(app), "each job runs 2 times")
	leased, _ := replicatedShapeApp(t)
	s := cron.NewScheduler()
	s.WithLeaderElection(heldLease{})
	leased.AddCron(s)
	mustf(t, checkShape(leased), "cron with a lease")
	served, _ := replicatedShapeApp(t, WithRole(RoleServe))
	served.AddCron(cron.NewScheduler())
	mustf(t, checkShape(served), "cron on serve replicas, which do not run it")
	asleep, logs := shapeApp(t, nil, WithDeployShape(DeployShape{Replicas: 1, ScaleToZero: true}))
	asleep.AddCron(cron.NewScheduler())
	must(t, checkShape(asleep))
	wantContains(t, logs.String(), "Cron jobs do not fire while the host has the app stopped")
}

func TestDeployShapeAsksPluginsAndBatteries(t *testing.T) {
	app, logs := shapeApp(t, nil, WithDeployShape(DeployShape{Replicas: 1}))
	app.RegisterPlugin(&shapeStub{
		stubPlugin: stubPlugin{name: "shape-warner"},
		checkFn: func(DeployShape) []DeployFinding {
			return []DeployFinding{{Problem: "the plugin warns.", Fix: "Look."}}
		},
	})
	app.RegisterBattery(refusingBatteryStub())
	wantErrContains(t, checkShape(app), "the battery refuses 1 replica.")
	wantContains(t, logs.String(), "the plugin warns.")
}

func TestDeployShapeChecksWhatInitAdds(t *testing.T) {
	app, _ := shapeApp(t, openTestDB(t, DialectPostgres), WithSecret(shapeTestSecret), WithDeployShape(DeployShape{Replicas: 2}))
	app.RegisterPlugin(&stubPlugin{name: "shape-cron", initFn: func(a *App) error { a.AddCron(cron.NewScheduler()); return nil }})
	wantShapeMigrateFail(t, app, "each job runs 2 times")
}

func TestDeployShapeChecksAgainAfterInit(t *testing.T) {
	app, _ := shapeApp(t, sqliteFileDB(t), WithDeployShape(DeployShape{Replicas: 1, Disk: DiskPersistent}))
	app.RegisterPlugin(&stubPlugin{name: "shape-late", initFn: func(a *App) error { a.AddDeployShapeChecker(refusingBatteryStub()); return nil }})
	wantShapeMigrateFail(t, app, "the battery refuses")
}

func TestDeployShapeAddedCheckerIsAskedOnce(t *testing.T) {
	calls := 0
	c := &shapeStub{
		stubPlugin: stubPlugin{name: "counting"},
		checkFn: func(DeployShape) []DeployFinding {
			calls++
			return []DeployFinding{{Problem: "the added checker warns.", Fix: "Look."}}
		},
	}
	app, logs := shapeApp(t, nil, WithDeployShape(DeployShape{Replicas: 1}))
	app.AddDeployShapeChecker(c)
	must(t, checkShape(app))
	wantEq(t, calls, 1)
	wantContains(t, logs.String(), "the added checker warns.")
	app.RegisterBattery(c)
	must(t, checkShape(app))
	wantEq(t, calls, 2)
}

func TestDeployShapeCheckerPanicFailsTheBoot(t *testing.T) {
	app, _ := shapeApp(t, nil, WithDeployShape(DeployShape{Replicas: 1}))
	app.RegisterBattery(&panickingChecker{stubPlugin{name: "panicker"}})
	wantErrContains(t, checkShape(app), "panickingChecker")
}

func TestDeployShapeWarnsInMemorySQLiteScaledToZero(t *testing.T) {
	app, logs := shapeApp(t, openTestDB(t, DialectSQLite), WithDeployShape(DeployShape{Replicas: 1, ScaleToZero: true}))
	must(t, checkShape(app))
	wantContains(t, logs.String(), "lost each time the host stops the idle app")
}

func TestDeployShapeAllowsInMemorySQLiteOnEphemeralDisk(t *testing.T) {
	app, _ := shapeApp(t, openTestDB(t, DialectSQLite), WithDeployShape(DeployShape{Replicas: 1, Disk: DiskEphemeral}))
	mustf(t, checkShape(app), "in-memory SQLite should not be refused on ephemeral disk")
	// Attaching a file-backed SQLite database must still refuse on ephemeral disk and keep the scale-to-zero warning.
	db := openTestDB(t, DialectSQLite)
	db.SetMaxOpenConns(1)
	mustf(t, err2(db.Exec(`ATTACH DATABASE ? AS aux`, filepath.Join(t.TempDir(), "attached.db"))), "ATTACH DATABASE")
	appAttached, attachedLogs := shapeApp(t, db, WithDeployShape(DeployShape{Replicas: 1, Disk: DiskEphemeral, ScaleToZero: true}))
	wantErrContains(t, checkShape(appAttached), "lost on every redeploy")
	wantContains(t, attachedLogs.String(), "lost each time the host stops the idle app")
}

func TestDeployShapeEarlyPassChecksOnlyTheDatabase(t *testing.T) {
	ready := false
	app, _ := shapeApp(t, sqliteFileDB(t), WithDeployShape(DeployShape{Replicas: 1, Disk: DiskPersistent}))
	app.RegisterBattery(&shapeStub{
		stubPlugin: stubPlugin{name: "shape-store", initFn: func(*App) error { ready = true; return nil }},
		checkFn: func(DeployShape) []DeployFinding {
			if ready {
				return nil
			}
			return []DeployFinding{{Refuse: true, Problem: "the store is not set up yet.", Fix: "Wait for Init."}}
		},
	})
	wantShapeMigrateOK(t, app)
}

func TestDeployShapeCheckersWithUncomparableValues(t *testing.T) {
	app, _ := shapeApp(t, nil, WithDeployShape(DeployShape{Replicas: 1}))
	app.AddDeployShapeChecker(sliceChecker{v: []int{1}})
	app.AddDeployShapeChecker(sliceChecker{v: []int{1}})
	checkers, err := app.deployShapeCheckers()
	must(t, err)
	wantEq(t, len(checkers), 2)
}

func TestDeployShapeOptionHidesABadVariable(t *testing.T) {
	t.Setenv("GOFASTR_REPLICAS", "two")
	t.Setenv("GOFASTR_DISK", "tmpfs")
	got, err := resolveDeployShape(DeployShape{Replicas: 1, Disk: DiskPersistent}, true)
	must(t, err)
	wantEq(t, got, DeployShape{Replicas: 1, Disk: DiskPersistent})
}

// mockSetupRunnerSwappable is a richer mock for integration tests: it
// captures the swap callback so tests can trigger it via HTTP.
type mockSetupRunnerSwappable struct {
	incomplete, canHeadless                 bool
	incompleteErr, headlessErr, runStepsErr error
	runStepsCalled                          atomic.Int32
	setupURLStr                             string
	handlerFn                               func() http.Handler
	mu                                      sync.Mutex
	swapFn                                  func()
}

func (m *mockSetupRunnerSwappable) Incomplete(context.Context) (bool, error) {
	return m.incomplete, m.incompleteErr
}
func (m *mockSetupRunnerSwappable) CanRunHeadless(context.Context) (bool, error) {
	return m.canHeadless, m.headlessErr
}
func (m *mockSetupRunnerSwappable) RunSteps(context.Context) error {
	m.runStepsCalled.Add(1)
	return m.runStepsErr
}
func (m *mockSetupRunnerSwappable) SetupURL(scheme, addr string) string {
	if m.setupURLStr != "" {
		return m.setupURLStr
	}
	return scheme + "://" + addr + "/setup"
}
func (m *mockSetupRunnerSwappable) Handler(swap func(), healthz, readyz http.HandlerFunc) http.Handler {
	m.mu.Lock()
	m.swapFn = swap
	m.mu.Unlock()
	if m.handlerFn != nil {
		return m.handlerFn()
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/healthz" && healthz != nil:
			healthz(w, r)
		case r.URL.Path == "/readyz" && readyz != nil:
			readyz(w, r)
		case r.URL.Path != "/setup":
			w.WriteHeader(http.StatusServiceUnavailable)
		default:
			if r.Method == http.MethodPost && swap != nil {
				swap()
			}
			w.WriteHeader(http.StatusOK)
		}
	})
}

// TestSetup_WorkerRoleIncompleteFails: worker role + incomplete setup →
// Start returns a descriptive error.
func TestSetup_WorkerRoleIncompleteFails(t *testing.T) {
	clearSetupEnv(t)
	wantErrContains(t, bareApp(WithRole(RoleWorker), WithSetup(&mockSetupRunnerSwappable{incomplete: true})).Start("127.0.0.1:0"), "serve/all")
}

// TestSetup_OffSkipsSetupCheck: GOFASTR_SETUP=off bypasses setup even
// when Incomplete returns true.
func TestSetup_OffSkipsSetupCheck(t *testing.T) {
	t.Setenv("GOFASTR_SETUP", "off")
	t.Setenv("GOFASTR_ROLE", "")
	startOnRandomPort(t, bareApp(WithSetup(&mockSetupRunnerSwappable{incomplete: true})))
}

// TestSetup_ConsumersDeferredUntilSwap: interactive setup defers
// consumer startup, the queue must not start until the wizard completes.
func TestSetup_ConsumersDeferredUntilSwap(t *testing.T) {
	clearSetupEnv(t)
	f := &fakeStartStop{}
	app := bareApp(WithSetup(&mockSetupRunnerSwappable{incomplete: true}))
	app.AddQueue(f)
	addr, _ := startOnRandomPort(t, app)
	wantEq(t, f.starts.Load(), int32(0))
	postSetup(t, addr)
	time.Sleep(200 * time.Millisecond)
	wantEq(t, f.starts.Load(), int32(1))
}

// TestSetup_HeadlessRunsStepsBeforePort: headless setup runs steps
// inline before the port binds.
func TestSetup_HeadlessRunsStepsBeforePort(t *testing.T) {
	clearSetupEnv(t)
	mock := &mockSetupRunnerSwappable{incomplete: true, canHeadless: true}
	startOnRandomPort(t, bareApp(WithSetup(mock)))
	wantEq(t, mock.runStepsCalled.Load(), int32(1))
}

// getDuringSetup starts an app whose interactive setup is incomplete and
// cannot run headless — so the setup handler serves every request — then
// GETs path on the bound port and returns the status code.
func getDuringSetup(t *testing.T, path string) int {
	t.Helper()
	clearSetupEnv(t)
	addr, _ := startOnRandomPort(t, bareApp(WithSetup(&mockSetupRunnerSwappable{incomplete: true})))
	return getCode(t, addr, path)
}

// TestSetup_PreSetupNonSetupPath503: during interactive setup, a
// non-setup path returns 503.
func TestSetup_PreSetupNonSetupPath503(t *testing.T) {
	wantEq(t, getDuringSetup(t, "/some/random/path"), http.StatusServiceUnavailable)
}

// TestSetup_HealthzDuringSetup: /healthz returns 200 during interactive setup.
func TestSetup_HealthzDuringSetup(t *testing.T) {
	wantEq(t, getDuringSetup(t, "/healthz"), http.StatusOK)
}

// TestSetup_SwapSwitchesToRealRouter: after the wizard completes and
// swap fires, the real app router serves instead of the setup handler.
func TestSetup_SwapSwitchesToRealRouter(t *testing.T) {
	clearSetupEnv(t)
	app := bareApp()
	app.Router().Get("/real-route", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("real"))
	}))
	app.setup = &mockSetupRunnerSwappable{incomplete: true} // set after NewApp so routes are registered first
	addr, _ := startOnRandomPort(t, app)
	wantEq(t, getCode(t, addr, "/real-route"), http.StatusServiceUnavailable)
	postSetup(t, addr)
	time.Sleep(200 * time.Millisecond)
	wantEq(t, getCode(t, addr, "/real-route"), http.StatusOK)
}

// Every setup-runner error path aborts Start with a wrapped error.
func TestSetup_RunnerErrorsAbortStart(t *testing.T) {
	for name, r := range map[string]*mockSetupRunnerSwappable{
		"incomplete": {incomplete: true, canHeadless: true, incompleteErr: errors.New("boom incomplete")},
		"headless":   {incomplete: true, canHeadless: true, headlessErr: errors.New("boom headless")},
		"runsteps":   {incomplete: true, canHeadless: true, runStepsErr: errors.New("boom runsteps")},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("GOFASTR_SETUP", "")
			app := bareApp(WithSetup(r))
			app.Config.DisableSignalHandling = true
			wantErrContains(t, app.Start("127.0.0.1:0"), "setup")
		})
	}
}

// An invalid GOFASTR_SETUP value fails Start loudly (mirrors GOFASTR_ROLE).
func TestSetup_InvalidEnvAbortsStart(t *testing.T) {
	t.Setenv("GOFASTR_SETUP", "bananas")
	app := bareApp(WithSetup(&mockSetupRunnerSwappable{incomplete: true}))
	app.Config.DisableSignalHandling = true
	wantErrContains(t, app.Start("127.0.0.1:0"), "GOFASTR_SETUP")
}

// A deferred start hook failing at swap time must get boot-parity
// fail-loud semantics: the real handler serves (setup IS complete), the
// failure is logged, and the process shuts down, never a silent
// half-up server, never a setup surface serving 503s forever.
func TestSetup_SwapHookFailureShutsDown(t *testing.T) {
	t.Setenv("GOFASTR_SETUP", "")
	app := bareApp(WithSetup(&mockSetupRunnerSwappable{incomplete: true}))
	app.Config.DisableSignalHandling = true
	app.OnStart(func(context.Context) error { return errors.New("boom consumer") })
	addr, startDone := startForTest(t, app)
	postSetup(t, addr)
	_ = waitDone(t, startDone, 5*time.Second, "Start after swap-time hook failure")
}

func wantSetupMode(t *testing.T, raw string, want hostenv.SetupMode) {
	t.Helper()
	t.Setenv("GOFASTR_SETUP", raw)
	mode, err := hostenv.Setup()
	mustf(t, err, "hostenv.Setup")
	wantEq(t, mode, want)
}

func TestResolveSetupEnv_Off(t *testing.T)             { wantSetupMode(t, "off", hostenv.SetupOff) }
func TestResolveSetupEnv_Force(t *testing.T)           { wantSetupMode(t, "force", hostenv.SetupForce) }
func TestResolveSetupEnv_Auto(t *testing.T)            { wantSetupMode(t, "", hostenv.SetupAuto) }
func TestResolveSetupEnv_CaseInsensitive(t *testing.T) { wantSetupMode(t, "OFF", hostenv.SetupOff) }
func TestResolveSetupEnv_Invalid(t *testing.T) {
	t.Setenv("GOFASTR_SETUP", "yes")
	wantErrContains(t, err2(hostenv.Setup()), "yes")
}

// TestWithSetup_NilPanics verifies WithSetup panics on nil.
func TestWithSetup_NilPanics(t *testing.T) { mustPanic(t, func() { _ = WithSetup(nil) }) }

// TestWithSetup_StoresRunner verifies the runner is stored on the App.
func TestWithSetup_StoresRunner(t *testing.T) {
	wantFalse(t, NewApp(WithSetup(&mockSetupRunnerSwappable{})).setup == nil, "expected Setup runner to be set")
}

// TestSetSetupWiresRunnerAfterNewApp pins the post-construction setup path.
// setup.HealthStep needs the *App to run readiness checks, so an app that
// wants a health step cannot pass WithSetup to NewApp, the runner does not
// exist yet. SetSetup is the supported way out; without it, the only spellings
// are an unexported field (in-package only) or re-applying the option as a
// function, which first-run.md used to document.
func TestSetSetupWiresRunnerAfterNewApp(t *testing.T) {
	app := bareApp()
	wantTrue(t, app.setup == nil, "fresh app should have no setup runner")
	mock := &mockSetupRunnerSwappable{incomplete: true}
	checkTrue(t, app.SetSetup(mock) == app, "SetSetup should return the app for chaining")
	checkTrue(t, app.setup == SetupRunner(mock), "SetSetup did not wire the runner")
}

func TestSetSetupNilPanics(t *testing.T) { mustPanic(t, func() { bareApp().SetSetup(nil) }) }

func doGetWithHeaders(t *testing.T, url string, hdrs map[string]string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, url, nil)
	for k, v := range hdrs {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	must(t, err)
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body)
}

// The setup wizard serves outside the router, so the App hands it the same
// TrustedProxies the router's requests carry: behind a listed proxy the
// setup cookie is Secure, and from an unlisted peer the header is ignored.
func TestSetupWizardSeesAppTrustedProxies(t *testing.T) {
	trustHandler := func() http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if clientip.IsHTTPS(r, clientip.TrustedFrom(r.Context())) {
				io.WriteString(w, "https")
				return
			}
			io.WriteString(w, "http")
		})
	}
	for _, tc := range []struct {
		name    string
		trusted []string
		want    string
	}{{"listed peer", []string{"127.0.0.1"}, "https"}, {"no proxies", nil, "http"}, {"unlisted peer", []string{"10.0.0.1"}, "http"}} {
		t.Run(tc.name, func(t *testing.T) {
			clearSetupEnv(t)
			addr, _ := startOnRandomPort(t, bareApp(WithConfig(AppConfig{TrustedProxies: tc.trusted}), WithSetup(&mockSetupRunnerSwappable{incomplete: true, handlerFn: trustHandler})))
			_, body := doGetWithHeaders(t, "http://"+addr+"/setup", map[string]string{"X-Forwarded-Proto": "https"})
			wantEq(t, body, tc.want)
		})
	}
}

// A WrapServer wrapper runs outside the router, so the App stamps its
// TrustedProxies outermost: a wrapper's own handler.IsHTTPS and
// ratelimit.ClientIP read the same list the router's requests carry.
func TestServerWrappersSeeAppTrustedProxies(t *testing.T) {
	for _, tc := range []struct {
		name    string
		trusted []string
		want    string
	}{{"listed peer", []string{"127.0.0.1"}, "https 198.51.100.7"}, {"no proxies", nil, "http 127.0.0.1"}, {"unlisted peer", []string{"10.0.0.1"}, "http 127.0.0.1"}} {
		t.Run(tc.name, func(t *testing.T) {
			clearSetupEnv(t)
			app := bareApp(WithConfig(AppConfig{TrustedProxies: tc.trusted}))
			app.WrapServer(func(http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					scheme := "http"
					if handler.IsHTTPS(r) {
						scheme = "https"
					}
					io.WriteString(w, scheme+" "+ratelimit.ClientIP(r))
				})
			})
			addr, _ := startOnRandomPort(t, app)
			_, body := doGetWithHeaders(t, "http://"+addr+"/", map[string]string{"X-Forwarded-Proto": "https", "X-Forwarded-For": "198.51.100.7"})
			wantEq(t, body, tc.want)
		})
	}
}
