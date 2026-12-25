package framework

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/event"
	"github.com/DonaldMurillo/gofastr/framework/hook"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
	"github.com/DonaldMurillo/gofastr/framework/routegroup"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

func autoIntID() schema.Field {
	return schema.Field{Name: "id", Type: schema.Int, AutoGenerate: schema.AutoIncrement}
}

func r5App(t *testing.T, ddl string) *App {
	t.Helper()
	return NewApp(WithDB(r5DB(t, ddl)))
}

func afterListHook(fn func(*hook.ListPayload)) hook.HookFunc {
	return func(_ context.Context, data any) error {
		if p, ok := data.(*hook.ListPayload); ok {
			fn(p)
		}
		return nil
	}
}

func includeListResp(t testing.TB, ta *TestApp, path string) crud.ListResponse {
	t.Helper()
	resp := ta.Get(path)
	resp.AssertStatus(t, http.StatusOK)
	return unmarshalJSON[crud.ListResponse](t, []byte(resp.Body()))
}

func wantRelCounts(t *testing.T, app *App, user string, counts map[string]int) {
	t.Helper()
	for path, want := range counts {
		checkEq(t, len(relDo(t, app, user, "GET", path, nil).([]any)), want, "GET "+path)
	}
}

func wantNoSchemaDiff(t *testing.T, db *sql.DB, ents ...*entity.Entity) {
	t.Helper()
	changes, err := migrate.DiffSchema(context.Background(), db, regWith(t, ents...))
	must(t, err)
	for _, c := range changes {
		t.Errorf("diff after migrate: %s", c.Summary)
	}
}

func includeColumnsGet(t *testing.T, app *App, path string) (int, string) {
	t.Helper()
	rec := serveReq(t, app.Router(), http.MethodGet, path, nil, withCtx(func(c context.Context) context.Context {
		return handler.SetUser(c, struct{ ID string }{ID: "bob"})
	}))
	return rec.Code, strings.TrimSpace(rec.Body.String())
}

// Two API versions share one table. v2 declares api_secret Hidden; v1 does not
// declare it. The v1 include must serve v1's columns.
func TestIncludeDropsOtherVersionColumn(t *testing.T) {
	db := openTestDB(t, DialectSQLite)
	app := newSQLApp(t, db, WithoutDefaultMiddleware())
	v1, v2 := app.Group("/api/v1", routegroup.WithMCPNamespace("v1")), app.Group("/api/v2", routegroup.WithMCPNamespace("v2"))
	app.GroupEntity(v1, "icusers", entity.EntityConfig{Fields: strFields("name")}.WithTimestamps(false))
	app.GroupEntity(v2, "icusers", entity.EntityConfig{Fields: []schema.Field{strField("name"), {Name: "api_secret", Type: schema.String, Hidden: true}}}.WithTimestamps(false))
	app.GroupEntity(v1, "icposts", entity.EntityConfig{Fields: strFields("title", "author_id"), Relations: []entity.Relation{entity.BelongsTo("author", "icusers", "author_id")}}.WithTimestamps(false))
	mustAutoMigrate(t, db, app)
	execSQL(t, db, `INSERT INTO icusers (id, name, api_secret) VALUES ('u1','alice','IC-TOPSECRET')`, `INSERT INTO icposts (id, title, author_id) VALUES ('p1','hello','u1')`)
	for _, p := range []string{"/api/v1/icposts?include=author", "/api/v1/icposts/p1?include=author"} {
		code, body := includeColumnsGet(t, app, p)
		wantEq(t, code, http.StatusOK, p)
		wantContains(t, body, "alice", p)
		checkNotContains(t, body, "IC-TOPSECRET", p)
		checkNotContains(t, body, "apiSecret", p)
	}
}

// A field removed from the declaration keeps its column and data (boot
// migration is additive only). The include must not serve it.
func TestIncludeDropsRemovedFieldColumn(t *testing.T) {
	db := openTestDB(t, DialectSQLite)
	mustAutoMigrate(t, db, sqlTestApp(t, db, "icpeople", entity.EntityConfig{Fields: strFields("name", "ssn")}.WithTimestamps(false)))
	execSQL(t, db, `INSERT INTO icpeople (id, name, ssn) VALUES ('u1','alice','IC-SSN-123')`)
	app := sqlTestApp(t, db, "icpeople", entity.EntityConfig{Fields: strFields("name")}.WithTimestamps(false))
	app.Entity("icnotes", entity.EntityConfig{Fields: strFields("title", "person_id"), Relations: []entity.Relation{entity.BelongsTo("person", "icpeople", "person_id")}}.WithTimestamps(false))
	app.Entity("icfolders", entity.EntityConfig{Fields: strFields("label"), Relations: []entity.Relation{entity.HasMany("people", "icpeople", "folder_id")}}.WithTimestamps(false))
	mustAutoMigrate(t, db, app)
	// The HasMany loader filters on folder_id, a column only the table holds.
	execSQL(t, db, `ALTER TABLE icpeople ADD COLUMN folder_id TEXT`, `UPDATE icpeople SET folder_id = 'f1' WHERE id = 'u1'`, `INSERT INTO icnotes (id, title, person_id) VALUES ('n1','note','u1')`, `INSERT INTO icfolders (id, label) VALUES ('f1','box')`)
	for _, p := range []string{"/icnotes?include=person", "/icnotes/n1?include=person", "/icfolders?include=people"} {
		code, body := includeColumnsGet(t, app, p)
		wantEq(t, code, http.StatusOK, p)
		wantContains(t, body, "alice", p)
		checkNotContains(t, body, "IC-SSN-123", p)
		checkNotContains(t, body, "folderId", p)
	}
}

func mustExec(t *testing.T, db *sql.DB, q string) { t.Helper(); execSQL(t, db, q) }

func ownerNotesGateApp(t *testing.T, ownerExp *entity.ExposureConfig) (*App, *TestApp) {
	t.Helper()
	app := NewApp(WithConfig(AppConfig{Name: "incgate", APIPrefix: "/api"}), WithDB(sqltest.OpenMemory(t)))
	app.Entity("owners", EntityConfig{Fields: strFields("email"), Exposure: ownerExp})
	app.Entity("notes", EntityConfig{
		Fields:    []schema.Field{strField("title"), {Name: "owner_id", Type: schema.Relation, To: "owners"}},
		Relations: []entity.Relation{{Type: entity.RelManyToOne, Name: "owner", Entity: "owners", ForeignKey: []string{"owner_id"}}},
		Exposure:  pubCRUD(),
	})
	t.Cleanup(covStartAndStop(t, app))
	return app, TestHarness(t, app)
}

func seedOwnerNote(t *testing.T, db *sql.DB, email string) {
	t.Helper()
	execSQL(t, db, `INSERT INTO owners (id, email) VALUES ('o1','`+email+`')`, `INSERT INTO notes (id, title, owner_id) VALUES ('n1','Public note','o1')`)
}

// An `?include=` is a read of ANOTHER entity's rows. Every other guard hanging
// off the include target was already applied, the Hidden-column scrub, owner
// scope, tenant scope, soft delete, but the target's own Exposure.Access was
// not. So `GET /api/posts?include=author` returned whole rows of an entity
// whose own route answers 403, and `?include=comments.author` dumped the table
// in one request. The same held for `?rel.field=` nested filters, which do not
// return the row but make the result count an oracle for its values.
func TestIncludeRespectsTargetEntityReadGate(t *testing.T) {
	app, ta := ownerNotesGateApp(t, &entity.ExposureConfig{CRUD: new(true), Access: entity.AccessControl{Read: "owners:read"}})
	seedOwnerNote(t, app.DB, "secret@example.com")
	wantEq(t, ta.Get("/api/owners").Status(), http.StatusForbidden)
	wantEq(t, ta.Get("/api/notes").Status(), http.StatusOK)
	resp := ta.Get("/api/notes?include=owner")
	checkEq(t, resp.Status(), http.StatusForbidden)
	checkNotContains(t, resp.Body(), "secret@example.com")
}

// Filtering across the relation does not return the row, but the result count
// changes with the guessed value, an oracle over a column the entity refuses
// to serve.
func TestNestedFilterRespectsTargetEntityReadGate(t *testing.T) {
	app, ta := ownerNotesGateApp(t, &entity.ExposureConfig{CRUD: new(true), Access: entity.AccessControl{Read: "owners:read"}})
	seedOwnerNote(t, app.DB, "secret@example.com")
	checkEq(t, ta.Get("/api/notes?owner.email=secret@example.com").Status(), http.StatusForbidden)
	checkEq(t, ta.Get("/api/notes?owner.email=wrong@example.com").Status(), http.StatusForbidden)
}

// The gate must not refuse a relation the caller CAN read, or every legitimate
// include breaks.
func TestIncludeAllowedWhenTargetIsReadable(t *testing.T) {
	app, ta := ownerNotesGateApp(t, pubCRUD())
	seedOwnerNote(t, app.DB, "open@example.com")
	resp := ta.Get("/api/notes?include=owner")
	wantEq(t, resp.Status(), http.StatusOK)
	checkContains(t, resp.Body(), "open@example.com")
}

// The gate is wired on three surfaces. List, read-one, and cursor pagination
// (crud.go, crud_cursor.go), but was tested only through List, so a
// regression on either of the other two would have stayed green.
// The gate walks node.Children, so a gated entity two hops out cannot be
// laundered through a readable first segment.
//
// This needs a real second hop: an earlier version of this test asked for
// `owner.notes`, which the PARSER rejected with 400 because that relation does
// not exist, so it never reached the recursion it claimed to cover, and its
// assertion accepted the 400. The chain here is notes → owner (readable) →
// profile (gated), and only a 403 naming the gated entity passes.
func TestIncludeGateAppliesAtNestedDepth(t *testing.T) {
	app := NewApp(WithConfig(AppConfig{Name: "depthgate", APIPrefix: "/api"}), WithDB(sqltest.OpenMemory(t)))
	app.Entity("profiles", EntityConfig{Fields: []schema.Field{strField("bio"), {Name: "owner_id", Type: schema.Relation, To: "owners"}}, Exposure: &entity.ExposureConfig{CRUD: new(true), Access: entity.AccessControl{Read: "profiles:read"}}})
	app.Entity("owners", EntityConfig{Fields: strFields("email"), Relations: []entity.Relation{{Type: entity.RelHasOne, Name: "profile", Entity: "profiles", ForeignKey: []string{"owner_id"}}}, Exposure: pubCRUD()})
	app.Entity("notes", EntityConfig{Fields: []schema.Field{strField("title"), {Name: "owner_id", Type: schema.Relation, To: "owners"}}, Relations: []entity.Relation{{Type: entity.RelManyToOne, Name: "owner", Entity: "owners", ForeignKey: []string{"owner_id"}}}, Exposure: pubCRUD()})
	defer covStartAndStop(t, app)()
	execSQL(t, app.DB, `INSERT INTO owners (id, email) VALUES ('o1','owner@example.com')`, `INSERT INTO profiles (id, bio, owner_id) VALUES ('p1','secret bio','o1')`, `INSERT INTO notes (id, title, owner_id) VALUES ('n1','Public note','o1')`)
	ta := TestHarness(t, app)
	wantEq(t, ta.Get("/api/notes?include=owner").Status(), http.StatusOK)
	resp := ta.Get("/api/notes?include=owner.profile")
	checkEq(t, resp.Status(), http.StatusForbidden)
	checkContains(t, resp.Body(), "profiles")
	checkNotContains(t, resp.Body(), "secret bio")
}

// The gate must not depend on whether the parent table happens to have rows.
// It once sat below an early return for an empty parent, so the same request
// answered 200 while the table was empty and 403 after the first row existed:
// a table-emptiness oracle, and inconsistent with the nested-filter check,
// which refuses before querying anything.
func TestIncludeGateDoesNotDependOnParentEmptiness(t *testing.T) {
	app, ta := ownerNotesGateApp(t, &entity.ExposureConfig{CRUD: new(true), Access: entity.AccessControl{Read: "owners:read"}})
	empty := ta.Get("/api/notes?include=owner")
	checkEq(t, empty.Status(), http.StatusForbidden)
	seedOwnerNote(t, app.DB, "secret@example.com")
	checkEq(t, ta.Get("/api/notes?include=owner").Status(), empty.Status())
}

func TestIncludeGateAppliesToReadOneAndCursor(t *testing.T) {
	app, ta := ownerNotesGateApp(t, &entity.ExposureConfig{CRUD: new(true), Access: entity.AccessControl{Read: "owners:read"}})
	seedOwnerNote(t, app.DB, "secret@example.com")
	for _, probe := range [][2]string{{"read-one", "/api/notes/n1?include=owner"}, {"cursor", "/api/notes?include=owner&limit=1&cursor="}} {
		resp := ta.Get(probe[1])
		checkEq(t, resp.Status(), http.StatusForbidden, probe[0])
		checkNotContains(t, resp.Body(), "secret@example.com", probe[0])
	}
}

func boardsNotesApp(t *testing.T, name string, scope *entity.ScopeConfig) *App {
	t.Helper()
	app := NewApp(WithConfig(AppConfig{Name: name, APIPrefix: "/api"}), WithDB(sqltest.OpenMemory(t)))
	app.Entity("notes", EntityConfig{Fields: []schema.Field{strField("body"), strField("owner_id"), {Name: "board_id", Type: schema.Relation, To: "boards"}}, Scope: scope, Exposure: &entity.ExposureConfig{CRUD: new(true)}})
	app.Entity("boards", EntityConfig{Fields: strFields("title"), Relations: []entity.Relation{{Type: entity.RelHasMany, Name: "notes", Entity: "notes", ForeignKey: []string{"board_id"}}}, Exposure: pubCRUD()})
	return app
}

// An owner-scoped target is the case the first version of this gate missed.
// It used a narrow predicate that skipped owner and tenant, on the reasoning
// that the include path scopes rows per node. That was true there and false
// here, because buildExistsSubquery emitted no owner or tenant predicate at
// all, so `?rel.field=` counted across every owner's rows while the target's
// own route answered 401.
//
// The subquery now carries the caller's owner predicate, so a signed-in owner
// gets 200 with only their own rows counted rather than a blanket 403. The
// property under test is unchanged and is the only one that matters: a guess
// that hits another owner's row must be indistinguishable from a guess that
// hits nothing. Status alone is too weak an assertion for that now, since both
// answers are 200 — the BODIES have to match too.
func TestNestedFilterRespectsOwnerScopedTarget(t *testing.T) {
	app := boardsNotesApp(t, "ownergate", &entity.ScopeConfig{OwnerField: "owner_id"})
	defer covStartAndStop(t, app)()
	execSQL(t, app.DB, `INSERT INTO boards (id, title) VALUES ('b1','Public board')`, `INSERT INTO notes (id, body, owner_id, board_id) VALUES ('n1','someone secret note','u-other','b1'),('n2','my own note','u-self','b1')`)
	ta := TestHarness(t, app)
	got := ta.Get("/api/notes").Status()
	wantTruef(t, got == http.StatusUnauthorized || got == http.StatusForbidden, "GET /api/notes = %d, want 401/403", got)
	useIDHolderOwner(t)
	signedIn := ta.AsUser(xoUser{id: "u-self"})
	sHit, sMiss := signedIn.Get("/api/boards?notes.body=someone+secret+note"), signedIn.Get("/api/boards?notes.body=not+the+value")
	checkTruef(t, sHit.Status() == sMiss.Status() && sHit.Body() == sMiss.Body(), "signed-in oracle: hit %d %s vs miss %d %s", sHit.Status(), sHit.Body(), sMiss.Status(), sMiss.Body())
	checkNotContains(t, sHit.Body(), "b1")
	own := signedIn.Get("/api/boards?notes.body=my+own+note")
	checkTruef(t, own.Status() == http.StatusOK && strings.Contains(own.Body(), "b1"), "own note = %d %s", own.Status(), own.Body())
	hit, miss := ta.Get("/api/boards?notes.body=someone+secret+note"), ta.Get("/api/boards?notes.body=not+the+value")
	checkEq(t, hit.Status(), miss.Status())
	checkEq(t, hit.Status(), http.StatusForbidden)
}

// A soft-deleted target row is hidden by every other read surface, the routes
// via ApplySoftDeleteFilter, the eager loaders via their soft-delete argument,
// and GET by id with a 404. The EXISTS subquery counted them, so `?rel.field=`
// confirmed values in trashed rows one guess at a time.
func TestNestedFilterHidesSoftDeletedTargetRows(t *testing.T) {
	app := NewApp(WithConfig(AppConfig{Name: "sdgate", APIPrefix: "/api"}), WithDB(sqltest.OpenMemory(t)))
	app.Entity("snotes", EntityConfig{Fields: []schema.Field{strField("body"), {Name: "pub_id", Type: schema.Relation, To: "spubs"}}, Scope: &entity.ScopeConfig{SoftDelete: true}, Exposure: pubCRUD()})
	app.Entity("spubs", EntityConfig{Fields: strFields("title"), Relations: []entity.Relation{{Type: entity.RelHasMany, Name: "snotes", Entity: "snotes", ForeignKey: []string{"pub_id"}}}, Exposure: pubCRUD()})
	defer covStartAndStop(t, app)()
	execSQL(t, app.DB, `INSERT INTO spubs (id, title) VALUES ('p1','Public')`, `INSERT INTO snotes (id, body, pub_id) VALUES ('c1','live-body','p1')`, `INSERT INTO snotes (id, body, pub_id, deleted_at) VALUES ('c2','trashed-secret','p1','2026-01-01T00:00:00Z')`)
	ta := TestHarness(t, app)
	wantNotContains(t, ta.Get("/api/snotes").Body(), "trashed-secret")
	for _, key := range []string{"snotes.body", "snotes.body_in"} {
		nothing := ta.Get("/api/spubs?" + key + "=no-such-value").Body()
		checkEq(t, ta.Get("/api/spubs?"+key+"=trashed-secret").Body(), nothing, key+" trashed")
		checkTruef(t, ta.Get("/api/spubs?"+key+"=live-body").Body() != nothing, "%s live stopped matching", key)
	}
}

// A caller who may already read every row of the target learns nothing from a
// hit/miss count, so the subquery must not be narrowed for them. Narrowing
// would remove a capability without protecting anything. The exemption is the
// same pair the routes honour.
func TestNestedFilterAllowsCrossOwnerCallers(t *testing.T) {
	app := boardsNotesApp(t, "xogate", &entity.ScopeConfig{OwnerField: "owner_id", CrossOwnerRead: "notes:read:all"})
	policy := access.NewRolePolicy()
	policy.Grant("auditor", "notes:read:all")
	app.Use(access.Middleware(policy, access.RequestUserRoles))
	defer covStartAndStop(t, app)()
	execSQL(t, app.DB, `INSERT INTO boards (id, title) VALUES ('b1','Board')`, `INSERT INTO notes (id, body, owner_id, board_id) VALUES ('n1','someone note','u-other','b1')`)
	useIDHolderOwner(t)
	ta := TestHarness(t, app)
	ordinary := ta.AsUser(xoUser{id: "u-self"}).Get("/api/boards?notes.body=someone+note")
	wantEq(t, ordinary.Status(), http.StatusOK)
	wantNotContains(t, ordinary.Body(), "b1")
	auditor := ta.AsUser(xoUser{id: "u-self", roles: []string{"auditor"}})
	granted := auditor.Get("/api/boards?notes.body=someone+note")
	wantEq(t, granted.Status(), http.StatusOK)
	checkContains(t, granted.Body(), "b1")
	checkNotContains(t, auditor.Get("/api/boards?notes.body=no-such-body").Body(), "b1")
}

// xoUser carries the id and roles the cross-owner exemption is keyed on.
type xoUser struct {
	id    string
	roles []string
}

func (u xoUser) GetID() string      { return u.id }
func (u xoUser) GetEmail() string   { return u.id + "@example.test" }
func (u xoUser) GetRoles() []string { return u.roles }

// Relation.Entity is the registry KEY; the table can differ whenever a host
// declares Name != Table. Every check in nested_filter.go is made against the
// RESOLVED target, so the subquery must read that target's table, otherwise
// validation describes one table while the query reads another, which is
// silently wrong data when a same-named table exists and a 500 when it does
// not.
func TestNestedFilterQueriesTheResolvedTargetTable(t *testing.T) {
	app := NewApp(WithConfig(AppConfig{Name: "tablegate", APIPrefix: "/api"}), WithDB(sqltest.OpenMemory(t)))
	app.Entity("authors", EntityConfig{Table: "acct_authors", Fields: strFields("name"), Exposure: pubCRUD()})
	app.Entity("articles", EntityConfig{Fields: []schema.Field{strField("title"), {Name: "author_id", Type: schema.Relation, To: "authors"}}, Relations: []entity.Relation{{Type: entity.RelManyToOne, Name: "author", Entity: "authors", ForeignKey: []string{"author_id"}}}, Exposure: pubCRUD()})
	defer covStartAndStop(t, app)()
	execSQL(t, app.DB, `INSERT INTO acct_authors (id, name) VALUES ('a1','alice')`, `INSERT INTO articles (id, title, author_id) VALUES ('r1','Post','a1')`, `CREATE TABLE authors (id TEXT PRIMARY KEY, name TEXT)`, `INSERT INTO authors (id, name) VALUES ('a1','mallory')`)
	ta := TestHarness(t, app)
	hit := ta.Get("/api/articles?author.name=alice")
	wantEq(t, hit.Status(), http.StatusOK)
	checkContains(t, hit.Body(), `"id":"r1"`)
	checkNotContains(t, ta.Get("/api/articles?author.name=mallory").Body(), `"id":"r1"`)
}

// Every other include test reaches its 403 through a declared read permission
// or owner scoping. Neither exercises the gate's THIRD reason to refuse: the
// baseline session requirement that a default-posture entity carries, no
// Access, no Public, no OwnerField, which is exactly what `gofastr init`
// scaffolds and therefore the most common entity shape there is. With that arm
// dead, an anonymous `?include=` serves whole rows of a session-required entity
// and the rest of this file stays green.
func TestIncludeGateRefusesADefaultPostureTarget(t *testing.T) {
	app, ta := ownerNotesGateApp(t, &entity.ExposureConfig{CRUD: new(true)})
	seedOwnerNote(t, app.DB, "secret@example.com")
	wantEq(t, ta.Get("/api/owners").Status(), http.StatusUnauthorized)
	wantEq(t, ta.Get("/api/notes").Status(), http.StatusOK)
	resp := ta.Get("/api/notes?include=owner")
	checkEq(t, resp.Status(), http.StatusForbidden)
	checkNotContains(t, resp.Body(), "secret@example.com")
	signedIn := ta.AsUser(xoUser{id: "u1"}).Get("/api/notes?include=owner")
	checkEq(t, signedIn.Status(), http.StatusOK)
	checkContains(t, signedIn.Body(), "secret@example.com")
}

func newIncludeHookApp(t *testing.T) *App {
	t.Helper()
	app := r5App(t, `CREATE TABLE ih_authors (id TEXT PRIMARY KEY, name TEXT, card_number TEXT); CREATE TABLE ih_posts (id TEXT PRIMARY KEY, title TEXT, author_id TEXT); INSERT INTO ih_authors (id, name, card_number) VALUES ('a1','alice','4111111111111111'); INSERT INTO ih_posts (id, title, author_id) VALUES ('p1','hello','a1');`)
	app.Entity("ih_authors", entity.EntityConfig{Exposure: pubExp(), Fields: []schema.Field{strField("name"), {Name: "card_number", Type: schema.String, NoQuery: true}}}.WithTimestamps(false))
	app.Entity("ih_posts", entity.EntityConfig{Exposure: pubExp(), Fields: strFields("title", "author_id"), Relations: []entity.Relation{entity.BelongsTo("author", "ih_authors", "author_id")}}.WithTimestamps(false))
	app.HookRegistry("ih_authors").RegisterHook(hook.AfterList, afterListHook(func(p *hook.ListPayload) {
		for i := range p.Results {
			if _, ok := p.Results[i]["cardNumber"]; ok {
				p.Results[i]["cardNumber"] = "****1111"
			}
		}
	}))
	return app
}

func getBody(t *testing.T, app *App, path string) string {
	t.Helper()
	rec := serveReq(t, app.Router(), http.MethodGet, path, nil)
	wantStatus(t, rec, http.StatusOK)
	return rec.Body.String()
}

// TestIncludeAppliesChildReadHooks is the end-to-end guard. The child's own
// list masks the column; the same row reached through the parent's ?include=
// must mask it too, or a redaction is a property of one URL rather than of
// the entity.
func TestIncludeAppliesChildReadHooks(t *testing.T) {
	app := newIncludeHookApp(t)
	wantContains(t, getBody(t, app, "/ih_authors"), "****1111")
	body := getBody(t, app, "/ih_posts?include=author")
	checkNotContains(t, body, "4111111111111111")
	checkContains(t, body, "****1111")
}

// TestIncludeHookSeesJSONCasedKeys pins the casing contract directly. The
// eager loader produces raw column names; the hook must see the keys the
// child's endpoint returns, or a correct hook silently does nothing.
func TestIncludeHookSeesJSONCasedKeys(t *testing.T) {
	body := getBody(t, newIncludeHookApp(t), "/ih_posts?include=author")
	resp := unmarshalJSON[crud.ListResponse](t, []byte(body))
	wantEq(t, len(resp.Data), 1)
	author, _ := resp.Data[0]["author"].(map[string]any)
	wantTruef(t, author != nil, "no author attached: %s", body)
	checkNoMapKey(t, author, "card_number")
	checkAnyEq(t, author["cardNumber"], "****1111")
}

// TestIncludeHookSeesRealRequest pins that a request-dependent redactor
// behaves the same on an include as on the child's own endpoint. Handing the
// hook a synthetic request made role- or header-based masking silently
// inactive one relation hop away.
func TestIncludeHookSeesRealRequest(t *testing.T) {
	app := r5App(t, `CREATE TABLE rr_authors (id TEXT PRIMARY KEY, secret TEXT); CREATE TABLE rr_posts (id TEXT PRIMARY KEY, author_id TEXT); INSERT INTO rr_authors (id, secret) VALUES ('a1','SECRET-042'); INSERT INTO rr_posts (id, author_id) VALUES ('p1','a1');`)
	app.Entity("rr_authors", entity.EntityConfig{Exposure: pubExp(), Fields: strFields("secret")}.WithTimestamps(false))
	app.Entity("rr_posts", entity.EntityConfig{Exposure: pubExp(), Fields: strFields("author_id"), Relations: []entity.Relation{entity.BelongsTo("author", "rr_authors", "author_id")}}.WithTimestamps(false))
	app.HookRegistry("rr_authors").RegisterHook(hook.AfterList, afterListHook(func(p *hook.ListPayload) {
		if p.Request != nil && p.Request.Header.Get("X-Redact") == "1" {
			for i := range p.Results {
				p.Results[i]["secret"] = "REDACTED"
			}
		}
	}))
	get := func(path string) string {
		rec := serveReq(t, app.Router(), http.MethodGet, path, nil, withHeader("X-Redact", "1"))
		wantStatus(t, rec, http.StatusOK)
		return rec.Body.String()
	}
	wantContains(t, get("/rr_authors"), "REDACTED")
	checkNotContains(t, get("/rr_posts?include=author"), "SECRET-042")
}

// newProjectionHookApp registers a child hook on pj_authors for include projection tests.
func newProjectionHookApp(t *testing.T, fn hook.HookFunc) *App {
	t.Helper()
	app := r5App(t, `CREATE TABLE pj_authors (id TEXT PRIMARY KEY, card_number TEXT); CREATE TABLE pj_posts (id TEXT PRIMARY KEY, author_id TEXT); INSERT INTO pj_authors (id, card_number) VALUES ('a1','4111111111111111'); INSERT INTO pj_posts (id, author_id) VALUES ('p1','a1');`)
	app.Entity("pj_authors", entity.EntityConfig{Exposure: pubExp(), Fields: strFields("card_number")}.WithTimestamps(false))
	app.Entity("pj_posts", entity.EntityConfig{Exposure: pubExp(), Fields: strFields("author_id"), Relations: []entity.Relation{entity.BelongsTo("author", "pj_authors", "author_id")}}.WithTimestamps(false))
	app.HookRegistry("pj_authors").RegisterHook(hook.AfterList, fn)
	return app
}

// TestIncludeHonoursProjectionRedaction pins the replacement shape. The
// loader has already keyed each row to its parent, so simply taking
// payload.Results would leave the parent pointing at the pre-hook map, the
// hook would appear to run and change nothing.
func TestIncludeHonoursProjectionRedaction(t *testing.T) {
	app := newProjectionHookApp(t, afterListHook(func(p *hook.ListPayload) {
		for i, row := range p.Results {
			p.Results[i] = map[string]any{"id": row["id"], "cardNumber": "MASK-CARD"}
		}
	}))
	wantContains(t, getBody(t, app, "/pj_authors"), "MASK-CARD")
	body := getBody(t, app, "/pj_posts?include=author")
	checkNotContains(t, body, "4111111111111111")
	checkContains(t, body, "MASK-CARD")
}

// TestIncludeRefusesRowDroppingHook pins the other half: a hook that changes
// the row count cannot be honoured on an include, and must fail the request
// rather than quietly serve the rows it tried to drop.
func TestIncludeRefusesRowDroppingHook(t *testing.T) {
	app := newProjectionHookApp(t, afterListHook(func(p *hook.ListPayload) { p.Results = nil }))
	rec := serveReq(t, app.Router(), http.MethodGet, "/pj_posts?include=author", nil)
	checkNotContains(t, rec.Body.String(), "4111111111111111")
	checkTruef(t, rec.Code != http.StatusOK, "expected fail closed, got 200: %s", rec.Body.String())
}

// seedBlogDB creates the blog test schema (users, profiles, posts, comments,
// tags, post_tags) on the given db and inserts fixture rows. Both dialects
// accept this DDL. TEXT PRIMARY KEY and $N placeholders are portable.
func seedBlogDB(t *testing.T, db *sql.DB) {
	t.Helper()
	execSQL(t, db,
		`CREATE TABLE users (id TEXT PRIMARY KEY, name TEXT NOT NULL)`,
		`CREATE TABLE profiles (id TEXT PRIMARY KEY, user_id TEXT NOT NULL, bio TEXT)`,
		`CREATE TABLE posts (id TEXT PRIMARY KEY, title TEXT NOT NULL, author_id TEXT)`,
		`CREATE TABLE comments (id TEXT PRIMARY KEY, body TEXT NOT NULL, post_id TEXT NOT NULL)`,
		`CREATE TABLE tags (id TEXT PRIMARY KEY, name TEXT NOT NULL)`,
		`CREATE TABLE post_tags (post_id TEXT NOT NULL, tag_id TEXT NOT NULL)`,
		`INSERT INTO users(id, name) VALUES ('u1','Alice'), ('u2','Bob')`,
		`INSERT INTO profiles(id, user_id, bio) VALUES ('prof1','u1','Hello from Alice')`,
		`INSERT INTO posts(id, title, author_id) VALUES ('p1','First','u1'), ('p2','Second','u2')`,
		`INSERT INTO comments(id, body, post_id) VALUES ('c1','nice','p1'), ('c2','great','p1')`,
		`INSERT INTO tags(id, name) VALUES ('t1','go'), ('t2','framework')`,
		`INSERT INTO post_tags(post_id, tag_id) VALUES ('p1','t1'), ('p1','t2')`,
	)
}

// nestedBlogApp registers EVERY entity (users, profiles, posts, comments,
// tags) so the registry has a complete graph for ?include= resolution.
// It replaced a second `blogApp` fixture that deliberately left profiles
// and tags out of the registry: an include whose target is unregistered is
// now refused outright rather than eager-loaded without its guards, so
// there is no "no-target-registered" serving path left to exercise. See
// framework/crud's TestIncludeUnregisteredTargetFails.
func nestedBlogApp(t *testing.T, db *sql.DB) *App {
	t.Helper()
	app := newSQLApp(t, db, WithoutDefaultMiddleware())
	app.Entity("users", entity.EntityConfig{Table: "users", Fields: []schema.Field{reqStr("name")}, Relations: []entity.Relation{entity.HasOne("profile", "profiles", "user_id")}}.WithTimestamps(false))
	app.Entity("profiles", entity.EntityConfig{Table: "profiles", Fields: []schema.Field{reqStr("user_id"), strField("bio")}}.WithTimestamps(false))
	app.Entity("posts", entity.EntityConfig{Table: "posts", Fields: []schema.Field{reqStr("title"), strField("author_id")}, Relations: []entity.Relation{entity.HasMany("comments", "comments", "post_id"), entity.BelongsTo("author", "users", "author_id"), entity.ManyToMany("tags", "tags", "post_tags", "post_id", "tag_id")}}.WithTimestamps(false))
	app.Entity("comments", entity.EntityConfig{Table: "comments", Fields: []schema.Field{reqStr("body"), reqStr("post_id")}, Relations: []entity.Relation{entity.BelongsTo("post", "posts", "post_id")}}.WithTimestamps(false))
	app.Entity("tags", entity.EntityConfig{Table: "tags", Fields: []schema.Field{reqStr("name")}}.WithTimestamps(false))
	return app
}

// runIncludeTest fans the body out across both dialects, seeding the blog
// schema and wiring the entity registrations once per dialect.
func runIncludeTest(t *testing.T, body func(t *testing.T, ta *TestApp)) {
	t.Helper()
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		seedBlogDB(t, db)
		body(t, harnessAs(t, nestedBlogApp(t, db), "u1"))
	})
}

// includeGet fetches path through the harness and decodes the single-object
// JSON body into a map.
func includeGet(t *testing.T, ta *TestApp, path string) map[string]any {
	t.Helper()
	resp := ta.Get(path)
	resp.AssertStatus(t, http.StatusOK)
	return respData(t, resp)
}

// includeObject returns the related object an ?include= pinned at key.
func includeObject(t *testing.T, ta *TestApp, path, key string) map[string]any {
	t.Helper()
	got := includeGet(t, ta, path)
	obj, ok := got[key].(map[string]any)
	wantTruef(t, ok, "expected %s object, got %T (%v)", key, got[key], got[key])
	return obj
}

// includeList returns the related list an ?include= pinned at key.
func includeList(t *testing.T, ta *TestApp, path, key string) []any {
	t.Helper()
	got := includeGet(t, ta, path)
	list, ok := got[key].([]any)
	wantTruef(t, ok, "expected %s list, got %T (%v)", key, got[key], got[key])
	return list
}

func wantIncludeListLen(t *testing.T, path, key string, want int) {
	t.Helper()
	runIncludeTest(t, func(t *testing.T, ta *TestApp) { wantEq(t, len(includeList(t, ta, path, key)), want) })
}

func wantIncludeBad(t *testing.T, path, substr string) {
	t.Helper()
	runIncludeTest(t, func(t *testing.T, ta *TestApp) {
		ta.Get(path).AssertStatus(t, http.StatusBadRequest).AssertBodyContains(t, substr)
	})
}

func TestInclude_HasMany(t *testing.T) {
	wantIncludeListLen(t, "/posts/p1?include=comments", "comments", 2)
}
func TestInclude_HasMany_EmptyDefault(t *testing.T) {
	wantIncludeListLen(t, "/posts/p2?include=comments", "comments", 0)
}
func TestInclude_ManyToMany(t *testing.T) { wantIncludeListLen(t, "/posts/p1?include=tags", "tags", 2) }

func TestInclude_BelongsTo(t *testing.T) {
	runIncludeTest(t, func(t *testing.T, ta *TestApp) {
		wantAnyEq(t, includeObject(t, ta, "/posts/p1?include=author", "author")["name"], "Alice")
	})
}

func TestInclude_HasOne(t *testing.T) {
	runIncludeTest(t, func(t *testing.T, ta *TestApp) {
		wantAnyEq(t, includeObject(t, ta, "/users/u1?include=profile", "profile")["bio"], "Hello from Alice")
	})
}

func TestInclude_HasOne_NilDefault(t *testing.T) {
	runIncludeTest(t, func(t *testing.T, ta *TestApp) {
		got := includeGet(t, ta, "/users/u2?include=profile")
		v, present := got["profile"]
		wantTruef(t, present && v == nil, "expected profile=nil, got present=%v value=%v", present, v)
	})
}

func TestInclude_ListMultipleIncludes(t *testing.T) {
	runIncludeTest(t, func(t *testing.T, ta *TestApp) {
		env := includeListResp(t, ta, "/posts?include=comments,author")
		wantEq(t, env.Total, 2)
		for _, row := range env.Data {
			wantMapKey(t, row, "comments")
			wantMapKey(t, row, "author")
		}
	})
}

func TestInclude_Unknown_400(t *testing.T) { wantIncludeBad(t, "/posts/p1?include=bogus", "bogus") }

func TestInclude_AbsentLeavesResponseUnchanged(t *testing.T) {
	runIncludeTest(t, func(t *testing.T, ta *TestApp) {
		got := includeGet(t, ta, "/posts/p1")
		for _, key := range []string{"comments", "author", "tags"} {
			wantNoMapKey(t, got, key)
		}
	})
}

func TestInclude_Nested_AuthorProfile(t *testing.T) {
	runIncludeTest(t, func(t *testing.T, ta *TestApp) {
		author := includeObject(t, ta, "/posts/p1?include=author.profile", "author")
		wantAnyEq(t, author["name"], "Alice")
		profile, ok := author["profile"].(map[string]any)
		wantTruef(t, ok, "expected nested profile, got %T", author["profile"])
		wantAnyEq(t, profile["bio"], "Hello from Alice")
	})
}

func TestInclude_Nested_Mixed(t *testing.T) {
	runIncludeTest(t, func(t *testing.T, ta *TestApp) {
		got := includeGet(t, ta, "/posts/p1?include=author.profile,comments")
		wantTrue(t, got["author"].(map[string]any)["profile"] != nil, "expected nested profile")
		comments, ok := got["comments"].([]any)
		wantTruef(t, ok && len(comments) == 2, "expected 2 comments, got %v", comments)
	})
}

func TestInclude_Nested_UnknownSegment_400(t *testing.T) {
	wantIncludeBad(t, "/posts/p1?include=author.bogus", "bogus")
}

func TestInclude_Nested_OnList(t *testing.T) {
	runIncludeTest(t, func(t *testing.T, ta *TestApp) {
		env := includeListResp(t, ta, "/posts?include=author.profile")
		wantEq(t, env.Total, 2)
		for _, row := range env.Data {
			author, ok := row["author"].(map[string]any)
			wantTruef(t, ok, "missing author on row: %v", row)
			wantMapKey(t, author, "profile")
		}
	})
}

func TestInclude_Scoped_FilterChildren(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		seedBlogDB(t, db)
		execSQL(t, db, `INSERT INTO comments(id, body, post_id) VALUES ('c3', 'boring', 'p1')`)
		wantEq(t, len(includeList(t, harnessAs(t, nestedBlogApp(t, db), "u1"), "/posts/p1?include=comments(body_like=nice)", "comments")), 1)
	})
}

func TestInclude_Scoped_Mixed(t *testing.T) {
	runIncludeTest(t, func(t *testing.T, ta *TestApp) {
		got := includeGet(t, ta, "/posts/p1?include=author,comments(body=nice)")
		author, _ := got["author"].(map[string]any)
		wantTruef(t, author != nil && author["name"] == "Alice", "expected unfiltered author, got %v", got["author"])
		comments, _ := got["comments"].([]any)
		wantEq(t, len(comments), 1)
		wantAnyEq(t, comments[0].(map[string]any)["body"], "nice")
	})
}

func TestInclude_Scoped_UnknownField_400(t *testing.T) {
	wantIncludeBad(t, "/posts/p1?include=comments(does_not_exist=x)", "does_not_exist")
}

func newReadHookWorld(t *testing.T) (*App, *sql.DB) {
	t.Helper()
	db := r5DB(t, `CREATE TABLE rw_authors (id TEXT PRIMARY KEY, name TEXT, secret TEXT); CREATE TABLE rw_posts (id TEXT PRIMARY KEY, title TEXT, author_id TEXT); CREATE TABLE rw_notes (id TEXT PRIMARY KEY, body TEXT); INSERT INTO rw_authors (id, name, secret) VALUES ('a1','alice','SECRET-CHILD'); INSERT INTO rw_posts (id, title, author_id) VALUES ('p1','hello','a1'); INSERT INTO rw_notes (id, body) VALUES ('n1','SECRET-OLD');`)
	app := NewApp(WithDB(db))
	app.HookRegistry("rw_authors").RegisterHook(hook.AfterList, afterListHook(func(p *hook.ListPayload) {
		for i := range p.Results {
			p.Results[i]["secret"] = "REDACTED-CHILD"
		}
	}))
	return app, db
}

func readHookChildConfig() entity.EntityConfig {
	return entity.EntityConfig{Exposure: pubExp(), Fields: []schema.Field{strField("name"), {Name: "secret", Type: schema.String, NoQuery: true}}}.WithTimestamps(false)
}

func readHookParentConfig() entity.EntityConfig {
	return entity.EntityConfig{Exposure: pubExp(), Fields: strFields("title", "author_id"), Relations: []entity.Relation{entity.BelongsTo("author", "rw_authors", "author_id")}}.WithTimestamps(false)
}

func assertChildMasked(t *testing.T, body string) {
	t.Helper()
	wantNotContains(t, body, "SECRET-CHILD")
	wantContains(t, body, "REDACTED-CHILD")
}

func TestGroupEntityWiresChildHooks(t *testing.T) {
	app, _ := newReadHookWorld(t)
	g := app.Group("/api")
	app.GroupEntity(g, "rw_authors", readHookChildConfig())
	app.GroupEntity(g, "rw_posts", readHookParentConfig())
	assertChildMasked(t, getBody(t, app, "/api/rw_posts?include=author"))
}

func TestAppCrudHandlerWiresChildHooks(t *testing.T) {
	app, _ := newReadHookWorld(t)
	app.Entity("rw_authors", readHookChildConfig())
	app.Entity("rw_posts", readHookParentConfig())
	ch, err := app.CrudHandler("rw_posts")
	must(t, err)
	rows, err := ch.ListAll(crud.WithReadHooks(context.Background()), crud.ListOptions{Includes: []string{"author"}})
	must(t, err)
	wantEq(t, len(rows), 1)
	author, _ := rows[0]["author"].(map[string]any)
	wantTruef(t, author != nil && author["secret"] == "REDACTED-CHILD", "included author = %#v", author)
}

func TestViewRouteWiresChildHooks(t *testing.T) {
	app, db := newReadHookWorld(t)
	app.Entity("rw_authors", readHookChildConfig())
	execSQL(t, db, `CREATE VIEW rw_post_view AS SELECT id, author_id FROM rw_posts`)
	app.View(migrate.View{Name: "rw_post_view", Select: `SELECT id, author_id FROM rw_posts`, Columns: []migrate.Column{{Name: "id", Type: schema.String, PrimaryKey: true}, {Name: "author_id", Type: schema.String}}})
	view, err := app.Registry.Get("rw_post_view")
	must(t, err)
	view.Config.Exposure.Public = true
	view.Config.Relations = []entity.Relation{entity.BelongsTo("author", "rw_authors", "author_id")}
	assertChildMasked(t, getBody(t, app, "/rw_post_view?include=author"))
}

func TestWriteRoutesRunResponseHooks(t *testing.T) {
	app, _ := newReadHookWorld(t)
	app.Entity("rw_notes", entity.EntityConfig{Exposure: pubExp(), Fields: []schema.Field{{Name: "body", Type: schema.String, NoQuery: true}}}.WithTimestamps(false))
	app.HookRegistry("rw_notes").RegisterHook(hook.AfterGet, func(_ context.Context, data any) error {
		if p := data.(*hook.GetPayload); p.Result["body"] != nil {
			p.Result["body"] = "REDACTED"
		}
		return nil
	})
	for _, tc := range []struct {
		name, method, path, body string
		wantStatus               int
	}{
		{"create", http.MethodPost, "/rw_notes", `{"body":"SECRET-CREATE"}`, http.StatusCreated},
		{"update", http.MethodPut, "/rw_notes/n1", `{"body":"SECRET-PUT"}`, http.StatusOK},
		{"patch", http.MethodPatch, "/rw_notes/n1", `{"body":"SECRET-PATCH"}`, http.StatusOK},
		{"batch_create", http.MethodPost, "/rw_notes/_batch", `{"items":[{"body":"SECRET-BATCH-CREATE"}]}`, http.StatusOK},
		{"batch_update", http.MethodPatch, "/rw_notes/_batch", `{"items":[{"id":"n1","body":"SECRET-BATCH-PATCH"}]}`, http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := serveReq(t, app.Router(), tc.method, tc.path, tc.body, withJSON())
			wantStatus(t, rec, tc.wantStatus)
			wantNotContains(t, rec.Body.String(), "SECRET-")
			wantContains(t, rec.Body.String(), "REDACTED")
		})
	}
}

func r5DB(t *testing.T, ddl string) *sql.DB {
	t.Helper()
	db := sqltest.OpenMemory(t)
	execSQL(t, db, ddl)
	return db
}

func r5Do(t *testing.T, app *App, method, path, body string) (int, string) {
	t.Helper()
	var b any
	var opts []reqOpt
	if body != "" {
		b, opts = body, []reqOpt{withJSON()}
	}
	rec := serveReq(t, app.Router(), method, path, b, opts...)
	return rec.Code, rec.Body.String()
}

// A write response is redacted on a COPY, because the raw record has already
// gone to the async event goroutine. The copy was one level deep, so a hook
// masking a field INSIDE an embedded object, the ordinary shape when
// AfterCreate attaches a computed sub-document, wrote straight through the
// shared nested map into the event lane. Deterministic contamination, and a
// data race with whichever subscriber was reading.
func TestWriteResponseHookDoesNotReachEventRecord(t *testing.T) {
	app := r5App(t, `CREATE TABLE r5_rows (id TEXT PRIMARY KEY, name TEXT);`)
	app.Entity("r5_rows", entity.EntityConfig{Exposure: pubExp(), Fields: strFields("name")}.WithTimestamps(false))
	reg := app.HookRegistry("r5_rows")
	reg.RegisterHook(hook.AfterCreate, func(_ context.Context, data any) error {
		if row, ok := data.(map[string]any); ok {
			row["profile"] = map[string]any{"ssn": "111-22-3333"}
		}
		return nil
	})
	reg.RegisterHook(hook.AfterGet, func(_ context.Context, data any) error {
		if p, ok := data.(*hook.GetPayload); ok && p.Result != nil {
			if prof, ok := p.Result["profile"].(map[string]any); ok {
				prof["ssn"] = "***-**-****"
			}
		}
		return nil
	})
	seen := make(chan map[string]any, 4)
	app.Events().On(event.EntityCreated, func(_ context.Context, ev event.Event) error {
		if data, ok := ev.Data.(map[string]any); ok {
			if rec, ok := data["record"].(map[string]any); ok {
				seen <- rec
			}
		}
		return nil
	})
	code, body := r5Do(t, app, http.MethodPost, "/r5_rows", `{"name":"n1"}`)
	wantEq(t, code, http.StatusCreated)
	checkNotContains(t, body, "111-22-3333")
	select {
	case rec := <-seen:
		prof, _ := rec["profile"].(map[string]any)
		wantTruef(t, prof != nil, "event record lost nested object: %#v", rec)
		checkAnyEq(t, prof["ssn"], "111-22-3333")
	case <-time.After(5 * time.Second):
		t.Fatal("no event delivered within 5s")
	}
}

// hookCtx strips the read-hook opt-in from the ctx a hook receives. The hook
// also gets payload.Request, which on the in-process path is synthesised from
// the caller's context, so reading through p.Request.Context(), which is
// ordinary style, re-entered the same hook until the stack was gone.
func TestReadHookCannotRecurseViaPayloadRequest(t *testing.T) {
	app := r5App(t, `CREATE TABLE r5_items (id TEXT PRIMARY KEY, name TEXT); INSERT INTO r5_items (id, name) VALUES ('i1','one');`)
	app.Entity("r5_items", entity.EntityConfig{Exposure: pubExp(), Fields: strFields("name")}.WithTimestamps(false))
	ch, err := app.CrudHandler("r5_items")
	mustf(t, err, "CrudHandler")
	depth := 0
	app.HookRegistry("r5_items").RegisterHook(hook.AfterList, func(_ context.Context, data any) error {
		p, ok := data.(*hook.ListPayload)
		if !ok || p.Request == nil {
			return nil
		}
		depth++
		if depth > 5 {
			return errors.New("recursed")
		}
		_, _ = ch.ListAll(p.Request.Context(), ListOptions{Limit: 1})
		return nil
	})
	mustf(t, err2(ch.ListAll(crud.WithReadHooks(context.Background()), ListOptions{Limit: 10})), "ListAll")
	checkTruef(t, depth <= 1, "read hook re-entered itself %d times", depth)
}

// A child AfterList that SORTS its results is ordinary list-hook behaviour and
// correct on the child's own route. The include fold pairs the hook's output
// with the loader's rows positionally, so a permutation used to write each
// row's contents into a different parent's attachment, and, mutating rows
// later iterations read as sources, duplicated one and destroyed another:
// [A,B,C] came back as [C,B,C]. The order the client sees comes from the
// attachment, which the fold never touches, so the correct handling is to
// leave it alone rather than corrupt it or 500.
func TestIncludeToleratesReorderingChildHook(t *testing.T) {
	app := r5App(t, `CREATE TABLE r5_kids (id TEXT PRIMARY KEY, parent_id TEXT, name TEXT, secret TEXT); CREATE TABLE r5_parents (id TEXT PRIMARY KEY); INSERT INTO r5_parents (id) VALUES ('p1'); INSERT INTO r5_kids (id, parent_id, name, secret) VALUES ('k1','p1','aaa','S1'),('k2','p1','bbb','S2'),('k3','p1','ccc','S3');`)
	app.Entity("r5_kids", entity.EntityConfig{Exposure: pubExp(), Fields: []schema.Field{strField("parent_id"), strField("name"), {Name: "secret", Type: schema.String, NoQuery: true}}}.WithTimestamps(false))
	app.Entity("r5_parents", entity.EntityConfig{Exposure: pubExp(), Relations: []entity.Relation{entity.HasMany("kids", "r5_kids", "parent_id")}}.WithTimestamps(false))
	app.HookRegistry("r5_kids").RegisterHook(hook.AfterList, afterListHook(func(p *hook.ListPayload) {
		for i := range p.Results {
			if _, ok := p.Results[i]["secret"]; ok {
				p.Results[i]["secret"] = "****"
			}
		}
		slices.Reverse(p.Results)
	}))
	code, body := r5Do(t, app, http.MethodGet, "/r5_parents?include=kids", "")
	wantEq(t, code, http.StatusOK)
	for _, raw := range []string{"S1", "S2", "S3"} {
		checkNotContains(t, body, `"`+raw+`"`)
	}
	for _, name := range []string{"aaa", "bbb", "ccc"} {
		checkEq(t, strings.Count(body, `"`+name+`"`), 1, name)
	}
}

// A to-one relation serialises as one object, so the surface it mirrors is
// GET /child/{id}, which runs AfterGet. Running only the child's AfterList
// meant an app masking in AfterGet alone, consistent with its own routes,
// served the stored value through ?include=.
func TestIncludeAppliesChildAfterGetOnToOne(t *testing.T) {
	app := r5App(t, `CREATE TABLE r5_owners (id TEXT PRIMARY KEY, pin TEXT); CREATE TABLE r5_things (id TEXT PRIMARY KEY, owner_id TEXT); INSERT INTO r5_owners (id, pin) VALUES ('o1','PIN-9999'); INSERT INTO r5_things (id, owner_id) VALUES ('t1','o1');`)
	app.Entity("r5_owners", entity.EntityConfig{Exposure: pubExp(), Fields: []schema.Field{{Name: "pin", Type: schema.String, NoQuery: true}}}.WithTimestamps(false))
	app.Entity("r5_things", entity.EntityConfig{Exposure: pubExp(), Fields: strFields("owner_id"), Relations: []entity.Relation{entity.BelongsTo("owner", "r5_owners", "owner_id")}}.WithTimestamps(false))
	app.HookRegistry("r5_owners").RegisterHook(hook.AfterGet, func(_ context.Context, data any) error {
		if p, ok := data.(*hook.GetPayload); ok && p.Result != nil && p.Result["pin"] != nil {
			p.Result["pin"] = "****"
		}
		return nil
	})
	code, body := r5Do(t, app, http.MethodGet, "/r5_things?include=owner", "")
	wantEq(t, code, http.StatusOK)
	checkNotContains(t, body, "PIN-9999")
}

// Keyset mode ignores ?sort=, but it must still refuse one it would refuse
// anywhere else. Returning before ParseSortValues made ?cursor=&sort=<NoQuery>
// answer 200 where ?sort=<NoQuery> answers 400.
func TestCursorStillRefusesUnsortableColumn(t *testing.T) {
	app := r5App(t, `CREATE TABLE r5_cards (id TEXT PRIMARY KEY, number TEXT); INSERT INTO r5_cards (id, number) VALUES ('c1','4111111111111111');`)
	app.Entity("r5_cards", entity.EntityConfig{Exposure: pubExp(), Fields: []schema.Field{{Name: "number", Type: schema.String, NoQuery: true}}}.WithTimestamps(false))
	for _, path := range []string{"/r5_cards?sort=number", "/r5_cards?cursor=&sort=number"} {
		code, _ := r5Do(t, app, http.MethodGet, path, "")
		checkEq(t, code, http.StatusBadRequest, path)
	}
}

// A response hook that errors runs AFTER the write committed and after the
// event shipped. Answering 500 tells the caller a write that happened did not,
// so it retries and creates the row twice. Report the outcome, withhold the
// body: id only.
func TestWriteHookErrorDegradesToIDNotFiveHundred(t *testing.T) {
	db := r5DB(t, `CREATE TABLE r5_writes (id TEXT PRIMARY KEY, secret TEXT);`)
	app := NewApp(WithDB(db))
	app.Entity("r5_writes", entity.EntityConfig{Exposure: pubExp(), Fields: strFields("secret")}.WithTimestamps(false))
	app.HookRegistry("r5_writes").RegisterHook(hook.AfterGet, func(context.Context, any) error { return errors.New("redactor unavailable") })
	code, body := r5Do(t, app, http.MethodPost, "/r5_writes", `{"secret":"SECRET-1"}`)
	wantEq(t, code, http.StatusCreated)
	checkNotContains(t, body, "SECRET-1")
	checkMapKey(t, unmarshalJSON[struct{ Data map[string]any }](t, []byte(body)).Data, "id")
	checkEq(t, queryInt(t, db, `SELECT COUNT(*) FROM r5_writes`), 1)
}

func maskSecretCopyHook(_ context.Context, data any) error {
	p, ok := data.(*hook.ListPayload)
	if !ok {
		return nil
	}
	out := make([]map[string]any, len(p.Results))
	for i, row := range p.Results {
		cp := maps.Clone(row)
		cp["secret"] = "****"
		out[i] = cp
	}
	p.Results = out
	return nil
}

func reverseListHook(_ context.Context, data any) error {
	if p, ok := data.(*hook.ListPayload); ok {
		slices.Reverse(p.Results)
	}
	return nil
}

// The shape that defeated two earlier versions of the fold: a child hook that
// redacts by REPLACING each row with a copy (documented) and also sorts
// (ordinary). Pointer identity cannot see it, every element is a fresh map,
// so it folded positionally and, with two parents in one page, gave one parent
// a child it does not own while another lost one. Served as a 200.
func TestIncludeSurvivesProjectingAndSortingChildHook(t *testing.T) {
	app := r5App(t, `CREATE TABLE r5p_notes (id TEXT PRIMARY KEY, post_id TEXT, body TEXT, secret TEXT); CREATE TABLE r5p_posts (id TEXT PRIMARY KEY); INSERT INTO r5p_posts (id) VALUES ('p1'),('p2'); INSERT INTO r5p_notes (id, post_id, body, secret) VALUES ('n1','p1','one','S1'),('n2','p1','two','S2'),('n3','p2','three','S3');`)
	app.Entity("r5p_notes", entity.EntityConfig{Exposure: pubExp(), Fields: []schema.Field{strField("post_id"), strField("body"), {Name: "secret", Type: schema.String, NoQuery: true}}}.WithTimestamps(false))
	app.Entity("r5p_posts", entity.EntityConfig{Exposure: pubExp(), Relations: []entity.Relation{entity.HasMany("notes", "r5p_notes", "post_id")}}.WithTimestamps(false))
	app.HookRegistry("r5p_notes").RegisterHook(hook.AfterList, maskSecretCopyHook)
	app.HookRegistry("r5p_notes").RegisterHook(hook.AfterList, reverseListHook)
	code, body := r5Do(t, app, http.MethodGet, "/r5p_posts?include=notes&sort=id", "")
	wantEq(t, code, http.StatusOK)
	for _, raw := range []string{"S1", "S2", "S3"} {
		checkNotContains(t, body, `"`+raw+`"`)
	}
	seen := map[string]bool{}
	for _, post := range unmarshalJSON[crud.ListResponse](t, []byte(body)).Data {
		for _, item := range post["notes"].([]any) {
			n := item.(map[string]any)
			nid := fmt.Sprint(n["id"])
			checkEq(t, fmt.Sprint(n["postId"]), fmt.Sprint(post["id"]), nid)
			checkFalsef(t, seen[nid], "note %s duplicated", nid)
			seen[nid] = true
		}
	}
	for _, id := range []string{"n1", "n2", "n3"} {
		checkTruef(t, seen[id], "note %s vanished", id)
	}
}

// A many-to-many child shared by two parents arrives as two DISTINCT maps
// carrying the same primary key, loadManyToManyFiltered builds a fresh map per
// JOIN row, which is what sharing means. Indexing the fold by id
// single-valued kept only the last, so both redacted copies resolved to one
// row and the second tripped the duplicate refusal: a documented hook shape
// 500'd as soon as two parents in a page shared a child.
func TestIncludeHandlesSharedManyToManyChild(t *testing.T) {
	app := r5App(t, `CREATE TABLE r7_tags (id TEXT PRIMARY KEY, label TEXT, secret TEXT); CREATE TABLE r7_posts (id TEXT PRIMARY KEY); CREATE TABLE r7_post_tags (post_id TEXT, tag_id TEXT); INSERT INTO r7_posts (id) VALUES ('p1'),('p2'); INSERT INTO r7_tags (id, label, secret) VALUES ('t1','red','S1'),('t2','blue','S2'); INSERT INTO r7_post_tags (post_id, tag_id) VALUES ('p1','t1'),('p1','t2'),('p2','t1');`)
	app.Entity("r7_tags", entity.EntityConfig{Exposure: pubExp(), Fields: []schema.Field{strField("label"), {Name: "secret", Type: schema.String, NoQuery: true}}}.WithTimestamps(false))
	app.Entity("r7_posts", entity.EntityConfig{Exposure: pubExp(), Relations: []entity.Relation{entity.ManyToMany("tags", "r7_tags", "r7_post_tags", "post_id", "tag_id")}}.WithTimestamps(false))
	app.HookRegistry("r7_tags").RegisterHook(hook.AfterList, maskSecretCopyHook)
	code, body := r5Do(t, app, http.MethodGet, "/r7_posts?include=tags&sort=id", "")
	wantEq(t, code, http.StatusOK)
	for _, raw := range []string{"S1", "S2"} {
		checkNotContains(t, body, `"`+raw+`"`)
	}
	got := map[string][]string{}
	for _, p := range unmarshalJSON[crud.ListResponse](t, []byte(body)).Data {
		got[fmt.Sprint(p["id"])] = relList(p["tags"], "id")
	}
	checkEq(t, len(got["p1"]), 2)
	checkTruef(t, slices.Equal(got["p2"], []string{"t1"}), "p2 tags = %v, want [t1]", got["p2"])
}

// relApp migrates ents and serves them as the user named by X-User.
func relApp(t *testing.T, db *sql.DB, ents ...*entity.Entity) *App {
	t.Helper()
	mustf(t, AutoMigrate(db, regWith(t, ents...)), "AutoMigrate")
	app := newSQLApp(t, db, WithoutDefaultMiddleware())
	app.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			id := r.Header.Get("X-User")
			if id == "" {
				id = "test-user"
			}
			next.ServeHTTP(w, r.WithContext(handler.SetUser(r.Context(), relUser(id))))
		})
	})
	for _, e := range ents {
		app.Entity(e.GetName(), e.Config)
	}
	return app
}

type relUser string

func (u relUser) GetID() string { return string(u) }

// relDo serves one request as user and returns its decoded "data".
func relDo(t *testing.T, app *App, user, method, path string, body any) any {
	t.Helper()
	rec := serveKeyedAs(t, app, user, method, path, body)
	wantFalsef(t, rec.Code >= 300, "%s %s = %d %s", method, path, rec.Code, rec.Body)
	return decodeJSON[struct{ Data any }](t, rec).Data
}

func serveKeyedAs(t *testing.T, app *App, user, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	opts := []reqOpt{withJSON()}
	if user != "" {
		opts = append(opts, withHeader("X-User", user))
	}
	return serveReq(t, app.Router(), method, path, body, opts...)
}

func relID(t *testing.T, app *App, path string, body map[string]any) string {
	t.Helper()
	return fmt.Sprint(relDo(t, app, "", "POST", path, body).(map[string]any)["id"])
}

// relList returns field of every row in rows, sorted.
func relList(rows any, field string) []string {
	var out []string
	switch list := rows.(type) {
	case []any:
		for _, r := range list {
			out = append(out, fmt.Sprint(relField(r, field)))
		}
	case []map[string]any:
		for _, r := range list {
			out = append(out, fmt.Sprint(r[field]))
		}
	}
	slices.Sort(out)
	return out
}

func relField(v any, path ...string) any {
	for _, p := range path {
		m, _ := v.(map[string]any)
		v = m[p]
	}
	return v
}

func schoolEntities(enrollmentScope *entity.ScopeConfig) []*entity.Entity {
	fields := []schema.Field{reqStr("student_id"), reqStr("course_id"), strField("grade")}
	if enrollmentScope != nil && enrollmentScope.OwnerField != "" {
		fields = append(fields, strField(enrollmentScope.OwnerField))
	}
	return []*entity.Entity{
		entity.Define("student", entity.EntityConfig{Table: "students", Fields: strFields("name"), Relations: []entity.Relation{entity.HasMany("enrollments", "enrollment", "student_id"), entity.ManyToMany("courses", "course", "enrollments", "student_id", "course_id")}}.WithTimestamps(false)),
		entity.Define("course", entity.EntityConfig{Table: "courses", Fields: strFields("title")}.WithTimestamps(false)),
		entity.Define("enrollment", entity.EntityConfig{Table: "enrollments", Fields: fields, PrimaryKey: []string{"student_id", "course_id"}, Relations: []entity.Relation{entity.BelongsTo("student", "student", "student_id"), entity.BelongsTo("course", "course", "course_id")}, Scope: enrollmentScope}.WithTimestamps(false)),
	}
}

// A join entity with a payload column is an entity in its own right: it
// includes both ends, each end includes it, and a many_to_many reads
// through it.
func TestJoinEntityRelations(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		app := relApp(t, db, schoolEntities(nil)...)
		s1 := relID(t, app, "/students", map[string]any{"name": "Ann"})
		math, art := relID(t, app, "/courses", map[string]any{"title": "Math"}), relID(t, app, "/courses", map[string]any{"title": "Art"})
		relDo(t, app, "", "POST", "/enrollments", map[string]any{"student_id": s1, "course_id": math, "grade": "A"})
		relDo(t, app, "", "POST", "/enrollments", map[string]any{"student_id": s1, "course_id": art, "grade": "B"})
		one := relDo(t, app, "", "GET", "/enrollments/"+s1+"/"+math+"?include=student,course", nil)
		checkAnyEq(t, relField(one, "course", "title"), "Math")
		checkAnyEq(t, relField(one, "student", "name"), "Ann")
		var titles []string
		for _, r := range relDo(t, app, "", "GET", "/enrollments?include=course", nil).([]any) {
			titles = append(titles, fmt.Sprint(relField(r, "course", "title")))
		}
		slices.Sort(titles)
		checkTruef(t, slices.Equal(titles, []string{"Art", "Math"}), "list include course = %v", titles)
		wantRelList(t, relField(relDo(t, app, "", "GET", "/students/"+s1+"?include=enrollments.course", nil), "enrollments"), "grade", "A", "B")
		wantRelList(t, relField(relDo(t, app, "", "GET", "/students/"+s1+"?include=courses", nil), "courses"), "title", "Art", "Math")
		wantRelCounts(t, app, "", map[string]int{"/enrollments?student.name=Ann&grade=A": 1, "/enrollments?course.title=Nope": 0, "/students?enrollments.grade=B": 1, "/students?enrollments.grade=Z": 0, "/students?courses.title=Art": 1, "/students?courses.title=Nope": 0})
	})
}

// An AfterList hook that replaces a composite-keyed child's rows folds
// back onto the included rows by their key tuple.
func TestCompositeChildIncludeHook(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		app := relApp(t, db, schoolEntities(nil)...)
		app.HookRegistry("enrollment").RegisterHook(hook.AfterList, afterListHook(func(p *hook.ListPayload) {
			for i, row := range p.Results {
				p.Results[i] = map[string]any{"studentId": row["studentId"], "courseId": row["courseId"], "grade": "MASKED"}
			}
		}))
		s1 := relID(t, app, "/students", map[string]any{"name": "Ann"})
		for _, title := range []string{"Math", "Art"} {
			c := relID(t, app, "/courses", map[string]any{"title": title})
			relDo(t, app, "", "POST", "/enrollments", map[string]any{"student_id": s1, "course_id": c, "grade": "A"})
		}
		wantRelList(t, relField(relDo(t, app, "", "GET", "/students/"+s1+"?include=enrollments", nil), "enrollments"), "grade", "MASKED", "MASKED")
	})
}

// wireSchool is schoolEntities with enrollment's key published as
// learner and class.
func wireSchool() []*entity.Entity {
	ents := schoolEntities(nil)
	ents[2] = entity.Define("enrollment", entity.EntityConfig{
		Table: "enrollments", PrimaryKey: []string{"student_id", "course_id"},
		Fields:    []schema.Field{{Name: "student_id", Type: schema.String, Required: true, WireName: "learner"}, {Name: "course_id", Type: schema.String, Required: true, WireName: "class"}, strField("grade")},
		Relations: []entity.Relation{entity.BelongsTo("student", "student", "student_id")},
	}.WithTimestamps(false))
	return ents
}

// The fold-back reads the child's key under the child's own wire names.
func TestCompositeChildHookWireNames(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		app := relApp(t, db, wireSchool()...)
		app.HookRegistry("enrollment").RegisterHook(hook.AfterList, afterListHook(func(p *hook.ListPayload) {
			for i, row := range p.Results {
				p.Results[i] = map[string]any{"learner": row["learner"], "class": row["class"], "grade": "MASKED"}
			}
		}))
		s1, c := relID(t, app, "/students", map[string]any{"name": "Ann"}), relID(t, app, "/courses", map[string]any{"title": "Math"})
		relDo(t, app, "", "POST", "/enrollments", map[string]any{"learner": s1, "class": c, "grade": "A"})
		wantRelList(t, relField(relDo(t, app, "", "GET", "/students/"+s1+"?include=enrollments", nil), "enrollments"), "grade", "MASKED")
		nested := relField(relDo(t, app, "", "GET", "/enrollments/"+s1+"/"+c+"?include=student.enrollments", nil), "student", "enrollments")
		wantRelList(t, nested, "learner", s1)
		wantRelList(t, nested, "grade", "MASKED")
		inc := "student(name=Ann),student(name_like=Ann).enrollments"
		rec := serveKeyedAs(t, app, "", "GET", "/enrollments/"+s1+"/"+c+"?include="+inc, nil)
		checkStatus(t, rec, http.StatusOK)
		checkNotContains(t, rec.Body.String(), `"studentId"`)
	})
}

// Two mentions of one relation whose subtrees differ only below a
// child they share convert every depth with its own target's names.
func TestNestedIncludeWireNames(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		app := relApp(t, db, wireSchool()...)
		s1, c := relID(t, app, "/students", map[string]any{"name": "Ann"}), relID(t, app, "/courses", map[string]any{"title": "Math"})
		relDo(t, app, "", "POST", "/enrollments", map[string]any{"learner": s1, "class": c, "grade": "A"})
		inc := "student.enrollments(grade=A).student,student.enrollments(grade_like=A).student.enrollments"
		rec := serveKeyedAs(t, app, "", "GET", "/enrollments/"+s1+"/"+c+"?include="+inc, nil)
		wantStatus(t, rec, http.StatusOK)
		env := decodeJSON[struct{ Data any }](t, rec)
		var deep []string
		for _, e := range relField(env.Data, "student", "enrollments").([]any) {
			if inner, ok := relField(e, "student", "enrollments").([]any); ok {
				for _, d := range inner {
					deep = append(deep, fmt.Sprint(relField(d, "learner")))
				}
			}
		}
		checkTruef(t, len(deep) > 0 && !slices.Contains(deep, "<nil>"), "enrollments three hops down = %v: %s", deep, rec.Body)
	})
}

// A three-way association keyed by all three of its links.
func TestTernaryEntityRelations(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		named := func(name, table string, rels ...entity.Relation) *entity.Entity {
			return entity.Define(name, entity.EntityConfig{Table: table, Fields: strFields("name"), Relations: rels}.WithTimestamps(false))
		}
		member := entity.Define("membership", entity.EntityConfig{
			Table: "memberships", PrimaryKey: []string{"user_id", "project_id", "role_id"},
			Fields:    []schema.Field{reqStr("user_id"), reqStr("project_id"), reqStr("role_id")},
			Relations: []entity.Relation{entity.BelongsTo("user", "member", "user_id"), entity.BelongsTo("project", "project", "project_id"), entity.BelongsTo("role", "role", "role_id")},
		}.WithTimestamps(false))
		app := relApp(t, db, named("member", "members", entity.HasMany("memberships", "membership", "user_id")), named("project", "projects"), named("role", "roles"), member)
		u, p := relID(t, app, "/members", map[string]any{"name": "Ann"}), relID(t, app, "/projects", map[string]any{"name": "Apollo"})
		admin, dev := relID(t, app, "/roles", map[string]any{"name": "admin"}), relID(t, app, "/roles", map[string]any{"name": "dev"})
		relDo(t, app, "", "POST", "/memberships", map[string]any{"user_id": u, "project_id": p, "role_id": admin})
		relDo(t, app, "", "POST", "/memberships", map[string]any{"user_id": u, "project_id": p, "role_id": dev})
		one := relDo(t, app, "", "GET", "/memberships/"+u+"/"+p+"/"+admin+"?include=user,project,role", nil)
		for path, want := range map[string]string{"user": "Ann", "project": "Apollo", "role": "admin"} {
			checkAnyEq(t, relField(one, path, "name"), want)
		}
		var roles []string
		for _, m := range relField(relDo(t, app, "", "GET", "/members/"+u+"?include=memberships.role", nil), "memberships").([]any) {
			roles = append(roles, fmt.Sprint(relField(m, "role", "name")))
		}
		slices.Sort(roles)
		checkTruef(t, slices.Equal(roles, []string{"admin", "dev"}), "member roles = %v", roles)
		wantRelCounts(t, app, "", map[string]int{"/memberships?role.name=admin": 1, "/members?memberships.role_id=" + dev: 1, "/members?memberships.role_id=none": 0})
	})
}

func checkPivotSoftDelete(t *testing.T, db *sql.DB) {
	ents := schoolEntities(&entity.ScopeConfig{SoftDelete: true})
	app := relApp(t, db, ents...)
	s1 := relID(t, app, "/students", map[string]any{"name": "Ann"})
	math, art := relID(t, app, "/courses", map[string]any{"title": "Math"}), relID(t, app, "/courses", map[string]any{"title": "Art"})
	relDo(t, app, "", "POST", "/enrollments", map[string]any{"student_id": s1, "course_id": math})
	relDo(t, app, "", "POST", "/enrollments", map[string]any{"student_id": s1, "course_id": art})
	wantTruef(t, serveKeyedAs(t, app, "", "DELETE", "/enrollments/"+s1+"/"+art, nil).Code < 300, "DELETE failed")
	wantRelList(t, relField(relDo(t, app, "", "GET", "/students/"+s1+"?include=courses", nil), "courses"), "title", "Math")
	wantRelList(t, relField(relDo(t, app, "", "GET", "/students/"+s1+"?include=courses(title=Math),courses(title=Art)", nil), "courses"), "title", "Math")
	wantRelCounts(t, app, "", map[string]int{"/students?courses.title=Art": 0})
	loaded, err := EagerLoad(context.Background(), db, ents[0], ents[0].Config.Relations[1:], []string{s1}, regWith(t, ents...))
	must(t, err)
	wantRelList(t, loaded[s1]["courses"], "title", "Math")
}

func checkPivotOwner(t *testing.T, db *sql.DB) {
	useIDHolderOwner(t)
	app := relApp(t, db, schoolEntities(&entity.ScopeConfig{OwnerField: "owner_id"})...)
	s1 := relID(t, app, "/students", map[string]any{"name": "Ann"})
	math, art := relID(t, app, "/courses", map[string]any{"title": "Math"}), relID(t, app, "/courses", map[string]any{"title": "Art"})
	relDo(t, app, "alice", "POST", "/enrollments", map[string]any{"student_id": s1, "course_id": math})
	relDo(t, app, "bob", "POST", "/enrollments", map[string]any{"student_id": s1, "course_id": art})
	wantRelList(t, relField(relDo(t, app, "alice", "GET", "/students/"+s1+"?include=courses", nil), "courses"), "title", "Math")
	wantRelCounts(t, app, "alice", map[string]int{"/students?courses.title=Art": 0})
	wantRelCounts(t, app, "bob", map[string]int{"/students?courses.title=Art": 1})
}

// A many_to_many reads its pivot through the entity that owns the pivot,
// so a soft-deleted link stays hidden and another owner's link stays out.
func TestPivotEntityScopes(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		t.Run("soft delete", func(t *testing.T) { checkPivotSoftDelete(t, db) })
		t.Run("owner", func(t *testing.T) { checkPivotOwner(t, db) })
	})
}

// A Relation field naming an entity with an integer key holds an integer:
// Postgres refuses a TEXT foreign key to it.
func TestRelationFieldToIntegerKey(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		team := entity.Define("team", entity.EntityConfig{Table: "teams", Fields: []schema.Field{autoIntID(), strField("name")}, Relations: []entity.Relation{entity.HasMany("players", "player", "team_id")}}.WithTimestamps(false))
		player := entity.Define("player", entity.EntityConfig{Table: "players", Fields: []schema.Field{strField("name"), {Name: "team_id", Type: schema.Relation, To: "team"}}}.WithTimestamps(false))
		app := relApp(t, db, team, player)
		tid := relID(t, app, "/teams", map[string]any{"name": "Owls"})
		relDo(t, app, "", "POST", "/players", map[string]any{"name": "Ann", "team_id": tid})
		rows := relDo(t, app, "", "GET", "/players?include=team_id", nil).([]any)
		checkTruef(t, len(rows) == 1 && relField(rows[0], "teamId", "name") == "Owls", "players include team = %v", rows)
		for _, path := range []string{"/players?team_id=abc", "/teams?players.team_id=abc", "/teams?include=players(team_id=abc)"} {
			checkKeyedStatus(t, app, "", "GET", path, nil, http.StatusBadRequest)
		}
		wantRelCounts(t, app, "", map[string]int{"/players?team_id=" + tid: 1})
		wantRelList(t, relField(relDo(t, app, "", "GET", "/teams/"+tid+"?include=players", nil), "players"), "name", "Ann")
		wantNoSchemaDiff(t, db, team, player)
	})
}

// A Relation key column holding an integer takes its id segment only in
// canonical decimal: Postgres would read "01" as 1.
func TestRelationKeyCanonical(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		team := entity.Define("team", entity.EntityConfig{Table: "teams", Fields: []schema.Field{autoIntID(), strField("name")}}.WithTimestamps(false))
		slot := entity.Define("slot", entity.EntityConfig{Table: "slots", Fields: []schema.Field{{Name: "team_id", Type: schema.Relation, To: "team", Required: true}, reqStr("position")}, PrimaryKey: []string{"team_id", "position"}}.WithTimestamps(false))
		app := relApp(t, db, team, slot)
		tid := relID(t, app, "/teams", map[string]any{"name": "Owls"})
		relDo(t, app, "", "POST", "/slots", map[string]any{"team_id": tid, "position": "keeper"})
		wantStatus(t, serveKeyedAs(t, app, "", "GET", "/slots/"+tid+"/keeper", nil), http.StatusOK)
		for _, alias := range []string{"0" + tid, "+" + tid, tid + ".0"} {
			checkKeyedStatus(t, app, "", "GET", "/slots/"+alias+"/keeper", nil, http.StatusNotFound)
		}
		relDo(t, app, "", "POST", "/slots", map[string]any{"team_id": "0" + tid, "position": "wing"})
		checkKeyedStatus(t, app, "", "GET", "/slots/"+tid+"/wing", nil, http.StatusOK)
		checkKeyedStatus(t, app, "", "POST", "/slots", map[string]any{"team_id": "owls", "position": "back"}, http.StatusBadRequest)
	})
}

// A key that is itself a reference to an integer key holds an integer,
// and so does a reference to it.
func TestRelationKeyChain(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		account := entity.Define("account", entity.EntityConfig{Table: "accounts", Fields: []schema.Field{autoIntID(), strField("email")}}.WithTimestamps(false))
		profile := entity.Define("profile", entity.EntityConfig{Table: "profiles", PrimaryKey: []string{"account_id"}, Fields: []schema.Field{{Name: "account_id", Type: schema.Relation, To: "account", Required: true}, strField("bio"), {Name: "manager_id", Type: schema.Relation, To: "profile"}}}.WithTimestamps(false))
		note := entity.Define("note", entity.EntityConfig{Table: "notes", Fields: []schema.Field{strField("body"), {Name: "profile_id", Type: schema.Relation, To: "profile"}}}.WithTimestamps(false))
		app := relApp(t, db, account, profile, note)
		aid := relID(t, app, "/accounts", map[string]any{"email": "ann@example.com"})
		relDo(t, app, "", "POST", "/profiles", map[string]any{"account_id": aid, "bio": "hi"})
		relDo(t, app, "", "POST", "/notes", map[string]any{"body": "first", "profile_id": "0" + aid})
		rows := relDo(t, app, "", "GET", "/notes?include=profile_id", nil).([]any)
		checkTruef(t, len(rows) == 1 && relField(rows[0], "profileId", "bio") == "hi", "notes include profile = %v", rows)
		bid := relID(t, app, "/accounts", map[string]any{"email": "bo@example.com"})
		relDo(t, app, "", "POST", "/profiles", map[string]any{"account_id": bid, "bio": "bo", "manager_id": "0" + aid})
		checkAnyEq(t, relField(relDo(t, app, "", "GET", "/profiles/"+bid+"?include=manager_id", nil), "managerId", "bio"), "hi")
		wantNoSchemaDiff(t, db, account, profile, note)
	})
}

// A cascade link to a target keyed on a reference to an integer key binds
// the link as that integer, however the caller spelled the number.
func TestCascadeLinkToRelationKey(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		account := entity.Define("account", entity.EntityConfig{Table: "accounts", Fields: []schema.Field{autoIntID(), strField("email")}}.WithTimestamps(false))
		profile := entity.Define("profile", entity.EntityConfig{Table: "profiles", PrimaryKey: []string{"account_id"}, Fields: []schema.Field{{Name: "account_id", Type: schema.Relation, To: "account", Required: true}, strField("bio")}}.WithTimestamps(false))
		team := entity.Define("team", entity.EntityConfig{Table: "teams", Fields: strFields("name"), Relations: []entity.Relation{entity.ManyToMany("members", "profile", "team_members", "team_id", "profile_id").WithCascadeWrite(true)}}.WithTimestamps(false))
		app := relApp(t, db, account, profile, team)
		aid := relID(t, app, "/accounts", map[string]any{"email": "ann@example.com"})
		relDo(t, app, "", "POST", "/profiles", map[string]any{"account_id": aid, "bio": "hi"})
		n, err := strconv.ParseFloat(aid, 64)
		must(t, err)
		ch, err := app.CrudHandler("team")
		must(t, err)
		res, err := ch.CreateOne(context.Background(), map[string]any{"name": "Owls", "members": []any{n}})
		mustf(t, err, "CreateOne linking %v", n)
		wantRelList(t, relField(relDo(t, app, "", "GET", "/teams/"+fmt.Sprint(res["id"])+"?include=members", nil), "members"), "bio", "hi")
		wantNoErrf(t, err2(ch.CreateOne(context.Background(), map[string]any{"name": "Larks", "members": []any{"0" + aid}})), "CreateOne linking 0%s", aid)
		wantValidationErr(t, err2(ch.CreateOne(context.Background(), map[string]any{"name": "Big", "members": []any{float64(1<<53 + 2)}})), "float past 2^53")
	})
}

// Relation columns with upper-case letters resolve on Postgres, which
// folds the unquoted DDL to lower case.
func TestMixedCaseRelationColumns(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		author := entity.Define("author", entity.EntityConfig{Table: "authors", Fields: strFields("name"), Relations: []entity.Relation{entity.HasMany("books", "book", "authorId"), entity.ManyToMany("tags", "tag", "authorTags", "authorId", "tagId")}}.WithTimestamps(false))
		book := entity.Define("book", entity.EntityConfig{Table: "books", Fields: strFields("title", "authorId"), Relations: []entity.Relation{entity.BelongsTo("author", "author", "authorId")}}.WithTimestamps(false))
		tag := entity.Define("tag", entity.EntityConfig{Table: "tags", Fields: strFields("label")}.WithTimestamps(false))
		app := relApp(t, db, author, book, tag)
		a := relID(t, app, "/authors", map[string]any{"name": "Ann"})
		relDo(t, app, "", "POST", "/books", map[string]any{"title": "Dune", "authorId": a})
		tg := relID(t, app, "/tags", map[string]any{"label": "scifi"})
		must(t, err2(db.Exec("INSERT INTO authorTags (authorId, tagId) VALUES ($1, $2)", a, tg)))
		rows := relDo(t, app, "", "GET", "/books?include=author", nil).([]any)
		checkTruef(t, len(rows) == 1 && relField(rows[0], "author", "name") == "Ann", "books include author = %v", rows)
		got := relDo(t, app, "", "GET", "/authors/"+a+"?include=books,tags", nil)
		wantRelList(t, relField(got, "books"), "title", "Dune")
		wantRelList(t, relField(got, "tags"), "label", "scifi")
		wantRelCounts(t, app, "", map[string]int{"/authors?books.title=Dune": 1, "/authors?tags.label=scifi": 1, "/books?author.name=Ann": 1})
	})
}

// A target keyed by a column other than id is joined on that column.
func TestRelationToNonIDKey(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		currency := entity.Define("currency", entity.EntityConfig{Table: "currencies", Fields: []schema.Field{reqStr("code"), strField("label")}, PrimaryKey: []string{"code"}}.WithTimestamps(false))
		product := entity.Define("product", entity.EntityConfig{Table: "products", Fields: strFields("name", "currency_code"), Relations: []entity.Relation{entity.BelongsTo("currency", "currency", "currency_code"), entity.ManyToMany("accepts", "currency", "product_currencies", "product_id", "currency_code")}}.WithTimestamps(false))
		app := relApp(t, db, currency, product)
		relDo(t, app, "", "POST", "/currencies", map[string]any{"code": "EUR", "label": "Euro"})
		relDo(t, app, "", "POST", "/currencies", map[string]any{"code": "USD", "label": "Dollar"})
		p := relID(t, app, "/products", map[string]any{"name": "Lamp", "currency_code": "EUR"})
		must(t, err2(db.Exec("INSERT INTO product_currencies (product_id, currency_code) VALUES ($1, 'USD')", p)))
		got := relDo(t, app, "", "GET", "/products/"+p+"?include=currency,accepts", nil)
		checkAnyEq(t, relField(got, "currency", "label"), "Euro")
		wantRelList(t, relField(got, "accepts"), "label", "Dollar")
		wantRelCounts(t, app, "", map[string]int{"/products?currency.label=Euro": 1, "/products?accepts.label=Dollar": 1, "/products?accepts.label=Euro": 0})
	})
}

func TestScalarFKWritesAndIncludes(t *testing.T) {
	for _, column := range []string{"author_id", "account_ref"} {
		t.Run(column, func(t *testing.T) {
			db := openTestDB(t, migrate.DialectSQLite)
			app := relApp(t, db,
				entity.Define("owners", entity.EntityConfig{Fields: strFields("name")}.WithTimestamps(false)),
				entity.Define("records", entity.EntityConfig{Fields: []schema.Field{strField("title"), {Name: column, Type: schema.String, WireName: "relatedOwner"}}, Relations: []entity.Relation{entity.BelongsTo(column, "owners", column)}}.WithTimestamps(false)),
			)
			first, second := relID(t, app, "/owners", map[string]any{"name": "Ada"}), relID(t, app, "/owners", map[string]any{"name": "Grace"})
			record := relID(t, app, "/records", map[string]any{"title": "before", "relatedOwner": first})
			for _, want := range []struct{ id, name string }{{first, "Ada"}, {second, "Grace"}} {
				if want.id == second {
					relDo(t, app, "", "PATCH", "/records/"+record, map[string]any{"relatedOwner": second})
				}
				checkAnyEq(t, relField(relDo(t, app, "", "GET", "/records/"+record, nil), "relatedOwner"), want.id)
				inc := relDo(t, app, "", "GET", "/records/"+record+"?include="+column, nil)
				checkAnyEq(t, relField(inc, "relatedOwner", "id"), want.id)
				checkAnyEq(t, relField(inc, "relatedOwner", "name"), want.name)
				checkEq(t, queryStr(t, db, "SELECT "+column+" FROM records WHERE id = $1", record), want.id)
			}
		})
	}
}

func TestRelationConstructors(t *testing.T) {
	for _, tt := range []struct {
		name       string
		relation   entity.Relation
		wantType   entity.RelationType
		wantName   string
		wantEntity string
		wantFK     []string
	}{
		{"HasOne", entity.HasOne("profile", "profiles", "user_id"), entity.RelHasOne, "profile", "profiles", []string{"user_id"}},
		{"BelongsTo", entity.BelongsTo("author", "users", "user_id"), entity.RelManyToOne, "author", "users", []string{"user_id"}},
		{"HasMany", entity.HasMany("comments", "comments", "post_id"), entity.RelHasMany, "comments", "comments", []string{"post_id"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := tt.relation
			checkEq(t, r.Type, tt.wantType)
			checkEq(t, r.Name, tt.wantName)
			checkEq(t, r.Entity, tt.wantEntity)
			checkTruef(t, slices.Equal(r.ForeignKey, tt.wantFK), "ForeignKey = %v, want %v", r.ForeignKey, tt.wantFK)
		})
	}
}

func TestRelationManyToMany(t *testing.T) {
	r := entity.ManyToMany("tags", "tags", "post_tags", "post_id", "tag_id")
	checkEq(t, r.Type, entity.RelManyToMany)
	checkEq(t, r.Name, "tags")
	checkEq(t, r.Entity, "tags")
	checkEq(t, r.Through, "post_tags")
	checkEq(t, r.LocalKey, "post_id")
	checkEq(t, r.ForeignKeyTarget, "tag_id")
}

func TestHookRegistrationAndExecution(t *testing.T) {
	hr := hook.NewHookRegistry()
	var order []string
	for _, step := range []string{"first", "second", "third"} {
		hr.RegisterHook(hook.BeforeCreate, func(context.Context, any) error { order = append(order, step); return nil })
	}
	must(t, hr.ExecuteHooks(context.Background(), hook.BeforeCreate, nil))
	checkTruef(t, slices.Equal(order, []string{"first", "second", "third"}), "order = %v", order)
}

func TestHookStopsOnFirstError(t *testing.T) {
	hr := hook.NewHookRegistry()
	var order []string
	hr.RegisterHook(hook.BeforeCreate, func(context.Context, any) error { order = append(order, "first"); return nil })
	hr.RegisterHook(hook.BeforeCreate, func(context.Context, any) error { order = append(order, "second"); return errors.New("hook failed") })
	hr.RegisterHook(hook.BeforeCreate, func(context.Context, any) error { order = append(order, "third"); return nil })
	err := hr.ExecuteHooks(context.Background(), hook.BeforeCreate, nil)
	wantErr(t, err)
	checkEq(t, err.Error(), "hook failed")
	checkTruef(t, slices.Equal(order, []string{"first", "second"}), "order = %v", order)
}

func TestHookCanModifyData(t *testing.T) {
	hr := hook.NewHookRegistry()
	hr.RegisterHook(hook.BeforeCreate, func(_ context.Context, data any) error {
		if m, ok := data.(map[string]any); ok {
			m["modified"] = true
		}
		return nil
	})
	data := map[string]any{"name": "test"}
	must(t, hr.ExecuteHooks(context.Background(), hook.BeforeCreate, data))
	checkAnyEq(t, data["modified"], true)
}

func TestHookDifferentTypes(t *testing.T) {
	hr := hook.NewHookRegistry()
	var called hook.HookType
	for _, ht := range []hook.HookType{hook.BeforeCreate, hook.AfterCreate} {
		hr.RegisterHook(ht, func(context.Context, any) error { called = ht; return nil })
	}
	for _, ht := range []hook.HookType{hook.BeforeCreate, hook.AfterCreate} {
		_ = hr.ExecuteHooks(context.Background(), ht, nil)
		checkEq(t, called, ht)
	}
}

func validateWith(data map[string]any, vs ...entity.ValidatorFunc) map[string]string {
	vr := entity.NewValidationRegistry()
	for _, v := range vs {
		vr.RegisterValidator(v)
	}
	return vr.Validate(context.Background(), data)
}

func TestValidatorCollectsAllErrors(t *testing.T) {
	errs := validateWith(map[string]any{}, entity.Required("name"), entity.Required("email"), func(_ context.Context, data map[string]any) map[string]string {
		if val, ok := data["age"].(int); !ok || val < 18 {
			return map[string]string{"age": "must be at least 18"}
		}
		return map[string]string{}
	})
	wantEq(t, len(errs), 3)
	checkEq(t, errs["name"], "is required")
	checkEq(t, errs["email"], "is required")
	checkEq(t, errs["age"], "must be at least 18")
}

func TestValidatorNoErrorsWhenValid(t *testing.T) {
	checkEq(t, len(validateWith(map[string]any{"name": "Alice", "email": "alice@example.com"}, entity.Required("name", "email"))), 0)
}

func TestRequiredValidatorDetectsMissingFields(t *testing.T) {
	errs := validateWith(map[string]any{}, entity.Required("name", "email", "age"))
	wantEq(t, len(errs), 3)
	for _, f := range []string{"name", "email", "age"} {
		checkEq(t, errs[f], "is required", f)
	}
}

func TestRequiredValidatorDetectsEmptyStrings(t *testing.T) {
	errs := validateWith(map[string]any{"name": ""}, entity.Required("name"))
	wantEq(t, len(errs), 1)
	checkEq(t, errs["name"], "is required")
}

func TestRequiredValidatorDetectsNilValues(t *testing.T) {
	wantEq(t, len(validateWith(map[string]any{"field": nil}, entity.Required("field"))), 1)
}

func TestUniqueValidator(t *testing.T) {
	v := entity.Unique("email", func(_ context.Context, value any) bool { return value != "taken@example.com" })
	checkEq(t, len(validateWith(map[string]any{"email": "new@example.com"}, v)), 0)
	errs := validateWith(map[string]any{"email": "taken@example.com"}, v)
	wantEq(t, len(errs), 1)
	checkEq(t, errs["email"], "is already in use")
}

func TestCustomValidator(t *testing.T) {
	errs := validateWith(map[string]any{"password": "short"}, entity.Custom("password_strength", func(_ context.Context, data map[string]any) map[string]string {
		if pw, _ := data["password"].(string); len(pw) < 8 {
			return map[string]string{"password": "must be at least 8 characters"}
		}
		return map[string]string{}
	}))
	wantEq(t, len(errs), 1)
	checkEq(t, errs["password"], "must be at least 8 characters")
}

func TestFormatValidationErrors(t *testing.T) {
	formatted := entity.FormatValidationErrors(map[string]string{"name": "is required", "email": "must be unique"})
	wantEq(t, len(formatted), 2)
	for _, msg := range formatted {
		checkTruef(t, strings.Contains(msg, "is required") || strings.Contains(msg, "must be unique"), "unexpected: %s", msg)
	}
}

func TestEagerLoadEmptyIDs(t *testing.T) {
	result, err := crud.EagerLoad(context.Background(), nil, entity.Define("users", entity.EntityConfig{Table: "users"}), []entity.Relation{entity.HasMany("posts", "posts", "user_id")}, nil)
	must(t, err)
	checkEq(t, len(result), 0)
}

func TestEagerLoadEmptyRelations(t *testing.T) {
	result, err := crud.EagerLoad(context.Background(), nil, entity.Define("users", entity.EntityConfig{Table: "users"}), nil, []string{"1", "2"})
	must(t, err)
	checkEq(t, len(result), 0)
}

func TestEntityTableName(t *testing.T) {
	checkEq(t, entity.Define("users", entity.EntityConfig{}).GetTable(), "users")
}
func TestHooksForEmpty(t *testing.T) {
	checkEq(t, len(hook.NewHookRegistry().HooksFor(hook.BeforeCreate)), 0)
}

func TestValidatorsCount(t *testing.T) {
	vr := entity.NewValidationRegistry()
	checkEq(t, vr.Validators(), 0)
	vr.RegisterValidator(entity.Required("name"))
	checkEq(t, vr.Validators(), 1)
}

func TestUniqueValidatorMissingField(t *testing.T) {
	checkEq(t, len(validateWith(map[string]any{}, entity.Unique("email", func(context.Context, any) bool { return true }))), 0)
}

func TestFormatValidationErrorsEmpty(t *testing.T) {
	checkTrue(t, entity.FormatValidationErrors(nil) == nil)
	checkTrue(t, entity.FormatValidationErrors(map[string]string{}) == nil)
}

func TestHooksAndValidatorsIntegration(t *testing.T) {
	vr, hr := entity.NewValidationRegistry(), hook.NewHookRegistry()
	vr.RegisterValidator(entity.Required("title"))
	hr.RegisterHook(hook.BeforeCreate, func(_ context.Context, data any) error {
		if m, ok := data.(map[string]any); ok {
			m["slug"] = fmt.Sprintf("%v-slug", m["title"])
		}
		return nil
	})
	data := map[string]any{"title": "My Post"}
	wantEq(t, len(vr.Validate(context.Background(), data)), 0)
	must(t, hr.ExecuteHooks(context.Background(), hook.BeforeCreate, data))
	checkAnyEq(t, data["slug"], "My Post-slug")
}

// TestRelationWarnQuietForVersions is the multi-version twin
// of TestWarnUnresolvableRelationsIsSelective (app_security_test.go:168),
// which only ever exercises unversioned App.Entity registrations.
//
// warnUnresolvableRelations (framework/app.go:2345) asks
// Registry.Get(rel.Entity). Registry.Get was changed in this release range to
// return an AMBIGUITY ERROR when a name has several versions and none is
// unversioned. The warn path reads any error as "not registered", so an app
// that mounts its target entity under /api/v1 and /api/v2, a fully healthy
// graph, logs "relation target is not a registered entity; ?include= on it
// will be refused" for every relation pointing at it, on every boot.
//
// Same defect class as the eager-load fail-open that the review already fixed
// by routing through entity.ResolveTarget; this call site was missed. The harm
// is lower (a diagnostic, not a disclosure) but the fix is the same one line.
//
// Run:
//
//	go test ./framework/ -run TestRelationWarnQuietForVersions -v
func TestRelationWarnQuietForVersions(t *testing.T) {
	var buf bytes.Buffer
	app := NewApp(WithLogger(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn}))))
	usersCfg := entity.EntityConfig{Table: "zzr2_users", Fields: strFields("name")}.WithTimestamps(false)
	postsCfg := entity.EntityConfig{Table: "zzr2_posts", Fields: strFields("title"), Relations: []entity.Relation{{Name: "author", Type: entity.RelManyToOne, Entity: "zzr2_users", ForeignKey: []string{"author_id"}}}}.WithTimestamps(false)
	for _, p := range []string{"/api/v1", "/api/v2"} {
		g := app.Group(p)
		app.GroupEntity(g, "zzr2_users", usersCfg)
		app.GroupEntity(g, "zzr2_posts", postsCfg)
	}
	app.warnUnresolvableRelations()
	wantNotContains(t, buf.String(), "relation target")
}
