package framework

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/hook"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
	"github.com/DonaldMurillo/gofastr/internal/pgtest"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
)

type auditActorUser struct{ id string }

func (u *auditActorUser) GetID() string { return u.id }

func audRemoteAddr(addr string) reqOpt { return func(r *http.Request) { r.RemoteAddr = addr } }
func audPathVal(k, v string) reqOpt    { return func(r *http.Request) { r.SetPathValue(k, v) } }
func audDiff(t *testing.T, row map[string]any) map[string]any {
	t.Helper()
	return unmarshalJSON[map[string]any](t, []byte(row["diff"].(string)))
}
func audDiffNew(t *testing.T, row map[string]any) map[string]any {
	t.Helper()
	return audDiff(t, row)["new"].(map[string]any)
}
func audDiffStr(t *testing.T, db *sql.DB) string {
	t.Helper()
	s, _ := audLastRow(t, db)["diff"].(string)
	return s
}
func audSingleMap(t *testing.T, resp *TestResponse) map[string]any {
	t.Helper()
	var m map[string]any
	mustf(t, json.Unmarshal([]byte(resp.Body()), singleMap(&m)), "decode create")
	return m
}
func audCreatePost(t *testing.T, ta *TestApp, body map[string]any) string {
	t.Helper()
	resp := ta.Post("/posts", body)
	resp.AssertStatus(t, http.StatusCreated)
	return audSingleMap(t, resp)["id"].(string)
}
func audWantRows(t *testing.T, db *sql.DB, want int) []map[string]any {
	t.Helper()
	rows := readAuditRows(t, db)
	wantTruef(t, len(rows) == want, "expected %d audit row(s), got %d (%+v)", want, len(rows), rows)
	return rows
}
func audLastRow(t *testing.T, db *sql.DB) map[string]any {
	t.Helper()
	rows := readAuditRows(t, db)
	wantFalse(t, len(rows) == 0, "expected at least 1 audit row")
	return rows[len(rows)-1]
}
func audWantCols(t *testing.T, row, want map[string]any) {
	t.Helper()
	for k, v := range want {
		wantAnyEq(t, row[k], v)
	}
}
func audOnDeleteID(fn func(string) map[string]any) func(string, map[string]any) map[string]any {
	return func(_ string, row map[string]any) map[string]any {
		if id, ok := row["id"].(string); ok && len(row) == 1 {
			return fn(id)
		}
		return row
	}
}
func audServeNoPanic(t *testing.T, h http.Handler, method, path string, body any, wantCode int, label string, opts ...reqOpt) {
	t.Helper()
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("SECURITY: [audit] %s panicked: %v", label, r)
		}
	}()
	wantStatus(t, serveReq(t, h, method, path, body, opts...), wantCode)
}
func audForRedact(t *testing.T, redact func(string, map[string]any) map[string]any, fn func(t *testing.T, db *sql.DB, app *App, ta *TestApp)) {
	t.Helper()
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		app := auditAppWithRedact(t, db, redact)
		fn(t, db, app, TestHarness(t, app))
	})
}
func audForActor(t *testing.T, actor string, fn func(t *testing.T, db *sql.DB, ta *TestApp)) {
	t.Helper()
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) { fn(t, db, TestHarness(t, auditApp(t, db, actor))) })
}
func audCheckCreateMeta(t *testing.T, wantSub string, opts ...reqOpt) {
	t.Helper()
	audForRedact(t, nil, func(t *testing.T, db *sql.DB, app *App, _ *TestApp) {
		wantStatus(t, serveReq(t, app.Router(), http.MethodPost, "/posts", `{"title":"hello","secret":"shh"}`, append([]reqOpt{withJSON()}, opts...)...), http.StatusCreated)
		wantContains(t, audDiffStr(t, db), wantSub)
	})
}
func audCheckPostOpMeta(t *testing.T, method string, body any, wantCode int, wantSub string, opts ...reqOpt) {
	t.Helper()
	audForRedact(t, nil, func(t *testing.T, db *sql.DB, app *App, ta *TestApp) {
		id := audCreatePost(t, ta, map[string]any{"title": "hello", "secret": "shh"})
		wantStatus(t, serveReq(t, app.Router(), method, "/posts/"+id, body, append([]reqOpt{audPathVal("id", id)}, opts...)...), wantCode)
		wantContains(t, audDiffStr(t, db), wantSub)
	})
}
func audCheckActorPanicAfterCreate(t *testing.T, method string, body any, wantCode int, label string, extra ...reqOpt) {
	t.Helper()
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		armed := false
		app := auditApp(t, db, "")
		app.WithAuditLog(AuditConfig{Actor: func(context.Context) string {
			if armed {
				panic("boom")
			}
			return ""
		}})
		id := audCreatePost(t, harnessAs(t, app, "u1"), map[string]any{"title": "before"})
		armed = true
		audServeNoPanic(t, app.Router(), method, "/posts/"+id, body, wantCode, label, append([]reqOpt{audPathVal("id", id)}, extra...)...)
	})
}

// With no AuditConfig.Actor the trail names the request's user, so a
// write a signed-in caller made never reads as a system write. A write
// with no user on the request still records no actor.
func TestAuditDefaultActorIsRequestUser(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		app := audPostsApp(t, db, []schema.Field{migReqStr("title")}, AuditConfig{})
		wantStatus(t, serveReq(t, app.Router(), http.MethodPost, "/posts", `{"title":"x"}`, withJSON(), withReqCtx(handler.SetUser(context.Background(), &auditActorUser{id: "u-42"}))), http.StatusCreated)
		wantStatus(t, serveReq(t, app.Router(), http.MethodPost, "/posts", `{"title":"x"}`, withJSON()), http.StatusCreated)
		rows := audWantRows(t, db, 2)
		checkAnyEq(t, rows[0]["actor_id"], "u-42")
		checkNoMapKey(t, rows[1], "actor_id")
	})
}

func appendAuditRow(t *testing.T, db *sql.DB, table, entity, op, recordID, actor string, diff map[string]any) {
	t.Helper()
	mustf(t, AppendAuditEvent(context.Background(), db, table, entity, op, recordID, actor, diff), "AppendAuditEvent")
}

func TestAppendAuditEvent_WritesAllColumns(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		mustf(t, EnsureAuditTable(db, "audit_log"), "EnsureAuditTable")
		appendAuditRow(t, db, "audit_log", "auth", "login.failed", "u_1", "u_1", map[string]any{"email": "alice@example.com", "reason": "bad_credentials"})
		r := audWantRows(t, db, 1)[0]
		audWantCols(t, r, map[string]any{"entity": "auth", "op": "login.failed", "record_id": "u_1", "actor_id": "u_1"})
		got := audDiff(t, r)
		checkFalsef(t, got["email"] != "alice@example.com" || got["reason"] != "bad_credentials", "diff = %v", got)
	})
}

func TestAppendAuditEvent_NilDiffWritesNULL(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		mustf(t, EnsureAuditTable(db, "audit_log"), "EnsureAuditTable")
		appendAuditRow(t, db, "audit_log", "auth", "login.succeeded", "u_2", "u_2", nil)
		appendAuditRow(t, db, "audit_log", "auth", "login.succeeded", "u_3", "u_3", map[string]any{})
		for _, r := range audWantRows(t, db, 2) {
			checkNoMapKey(t, r, "diff")
		}
	})
}

// Sanitisation parity: a control character injected into a TEXT column must
// be stripped exactly as the CRUD delete path strips it
// (sanitizeAuditField). A forged newline in record_id would split audit
// records in forensics tooling.
func TestAppendAuditEvent_SanitisesTextColumns(t *testing.T) {
	db := sqltest.OpenMemory(t)
	mustf(t, EnsureAuditTable(db, "audit_log"), "EnsureAuditTable")
	injected := "u_1\nFAKE_AUDIT_LINE"
	appendAuditRow(t, db, "audit_log", "auth\nX", "login.failed\nX", injected, "actor\tY", map[string]any{"k": "v"})
	r := audWantRows(t, db, 1)[0]
	for _, c := range []struct{ name, raw string }{{"entity", "auth\nX"}, {"op", "login.failed\nX"}, {"record_id", injected}, {"actor_id", "actor\tY"}} {
		got := r[c.name].(string)
		checkEq(t, got, sanitizeAuditField(c.raw), c.name)
		checkFalsef(t, strings.ContainsAny(got, "\n\t\r\x00"), "%s still contains control bytes: %q", c.name, got)
	}
}

func TestAppendAuditEvent_InvalidTableErrors(t *testing.T) {
	wantErr(t, AppendAuditEvent(context.Background(), sqltest.OpenMemory(t), "audit log", "auth", "x", "r", "a", nil), "expected error for invalid table name")
}

func TestAppendAuditEvent_EmptyRecordIDKept(t *testing.T) {
	db := sqltest.OpenMemory(t)
	mustf(t, EnsureAuditTable(db, "audit_log"), "EnsureAuditTable")
	appendAuditRow(t, db, "audit_log", "auth", "login.failed", "", "", map[string]any{"email": "x@y.z"})
	r := audWantRows(t, db, 1)[0]
	checkAnyEq(t, r["record_id"], "")
	checkNoMapKey(t, r, "actor_id")
}

// An older build created a configured "AuditTrail" with its case kept.
// This build names audittrail and would write the trail into an empty
// table, so EnsureAuditTable refuses and prints the rename.
func TestEnsureAuditTableRefusesCaseKeptPG(t *testing.T) {
	db := pgtest.DB(t)
	execSQL(t, db, `CREATE TABLE "AuditTrail" (id TEXT PRIMARY KEY)`)
	wantErrContains(t, EnsureAuditTable(db, "AuditTrail"), `ALTER TABLE "AuditTrail" RENAME TO "audittrail"`)
}

func TestAudit_DefaultCreateRedactsSensitiveFields(t *testing.T) {
	audForRedact(t, nil, func(t *testing.T, db *sql.DB, _ *App, ta *TestApp) {
		audCreatePost(t, ta, map[string]any{"title": "hello", "secret": "shh"})
		wantNoMapKey(t, audDiffNew(t, audWantRows(t, db, 1)[0]), "secret")
	})
}

func TestAudit_DefaultUpdateRedactsSensitiveFields(t *testing.T) {
	audForRedact(t, nil, func(t *testing.T, db *sql.DB, _ *App, ta *TestApp) {
		id := audCreatePost(t, ta, map[string]any{"title": "hello", "secret": "shh"})
		ta.Put("/posts/"+id, map[string]any{"secret": "new-secret"}).AssertStatus(t, http.StatusOK)
		wantNoMapKey(t, audDiffNew(t, audWantRows(t, db, 2)[1]), "secret")
	})
}

func TestAudit_CreateIncludesClientIPAddress(t *testing.T) {
	audCheckCreateMeta(t, "198.51.100.44", audRemoteAddr("198.51.100.44:1234"))
}
func TestAudit_CreateIncludesUserAgent(t *testing.T) {
	audCheckCreateMeta(t, "security-test-agent/1.0", withHeader("User-Agent", "security-test-agent/1.0"))
}
func TestAudit_UpdateIncludesClientIPAddress(t *testing.T) {
	audCheckPostOpMeta(t, http.MethodPut, `{"title":"updated"}`, http.StatusOK, "198.51.100.77", withJSON(), audRemoteAddr("198.51.100.77:4444"))
}
func TestAudit_UpdateIncludesUserAgent(t *testing.T) {
	audCheckPostOpMeta(t, http.MethodPut, `{"title":"updated"}`, http.StatusOK, "security-test-agent/2.0", withJSON(), withHeader("User-Agent", "security-test-agent/2.0"))
}

func TestAudit_UpdateIncludesPreviousValues(t *testing.T) {
	audForRedact(t, nil, func(t *testing.T, db *sql.DB, _ *App, ta *TestApp) {
		id := audCreatePost(t, ta, map[string]any{"title": "before", "secret": "shh"})
		ta.Put("/posts/"+id, map[string]any{"title": "after"}).AssertStatus(t, http.StatusOK)
		wantContains(t, audDiffStr(t, db), "before")
	})
}

func TestAudit_DeleteIncludesDeletedRecordSnapshot(t *testing.T) {
	audForRedact(t, nil, func(t *testing.T, db *sql.DB, _ *App, ta *TestApp) {
		id := audCreatePost(t, ta, map[string]any{"title": "to-delete", "secret": "shh"})
		ta.Delete("/posts/"+id).AssertStatus(t, http.StatusNoContent)
		wantContains(t, audDiffStr(t, db), "to-delete")
	})
}

func TestAudit_DeleteIncludesClientIPAddress(t *testing.T) {
	audCheckPostOpMeta(t, http.MethodDelete, nil, http.StatusNoContent, "198.51.100.88", audRemoteAddr("198.51.100.88:7777"))
}
func TestAudit_DeleteIncludesUserAgent(t *testing.T) {
	audCheckPostOpMeta(t, http.MethodDelete, nil, http.StatusNoContent, "security-test-agent/3.0", withHeader("User-Agent", "security-test-agent/3.0"))
}

func auditKeyedApp(t *testing.T, db *sql.DB, redact func(string, map[string]any) map[string]any) *App {
	t.Helper()
	app := NewApp(WithDB(db), WithoutDefaultMiddleware())
	keys := entity.Define("keys", entity.EntityConfig{Table: "keys", Exposure: &entity.ExposureConfig{Public: true}, Fields: []schema.Field{migReqStr("api_key"), migStr("label")}}.WithTimestamps(false))
	keys.Config.PrimaryKey = []string{"api_key"}
	must(t, app.Registry.Register(keys))
	mustAutoMigrate(t, db, app)
	ch := crud.NewCrudHandler(keys, db)
	ch.Hooks = app.HookRegistry("keys")
	crud.RegisterCrudRoutes(app.router, ch, "/keys", crud.CrudRouteOptions{})
	app.WithAuditLog(AuditConfig{Redact: redact})
	return app
}

func audRunKeyCRUD(t *testing.T, app *App, key string) {
	t.Helper()
	ta := TestHarness(t, app)
	ta.Post("/keys", map[string]any{"api_key": key, "label": "a"}).AssertStatus(t, http.StatusCreated)
	ta.Put("/keys/"+key, map[string]any{"label": "b"}).AssertStatus(t, http.StatusOK)
	ta.Delete("/keys/"+key).AssertStatus(t, http.StatusNoContent)
}

func TestAudit_SecretKeyStaysOutOfRecordID(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		app := auditKeyedApp(t, db, nil)
		audRunKeyCRUD(t, app, "sk_live_secret")
		rows := audWantRows(t, db, 3)
		for _, r := range rows {
			wantNotContains(t, fmt.Sprint(r), "sk_live_secret")
			wantAnyEq(t, r["record_id"], rows[0]["record_id"])
		}
		trail, err := entityUIHost{a: app}.Audit().Trail(context.Background(), "keys", "sk_live_secret", 0)
		wantFalsef(t, err != nil || len(trail) != 3, "Activity tab found %d rows (%v), want 3", len(trail), err)
	})
}

// A host Redact remaps the delete row's id and nothing else: create and
// update rows keep the raw id the Activity tab and the admin's live
// record link look up, as rows written before this change did.
func TestAudit_RedactRemapsDeleteOnly(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		app := auditKeyedApp(t, db, audOnDeleteID(func(id string) map[string]any { return map[string]any{"id": "p:" + strings.ToUpper(id)} }))
		audRunKeyCRUD(t, app, "k1")
		want := map[string]string{"create": "k1", "update": "k1", "delete": "p:K1"}
		for _, r := range readAuditRows(t, db) {
			wantAnyEq(t, r["record_id"], want[r["op"].(string)])
		}
		trail, err := entityUIHost{a: app}.Audit().Trail(context.Background(), "keys", "k1", 0)
		wantFalsef(t, err != nil || len(trail) != 2, "Activity tab found %d rows (%v), want 2", len(trail), err)
	})
}

// A key column is sensitive under its WireName too, and every mapped id
// loses its control bytes, hashed or not, so the Activity tab's lookup
// matches what the hooks wrote.
func TestAuditKeyID(t *testing.T) {
	plain := entity.Define("p", entity.EntityConfig{Fields: []schema.Field{migStr("user_code")}})
	plain.Config.PrimaryKey = []string{"user_code"}
	secret := entity.Define("s", entity.EntityConfig{Fields: []schema.Field{{Name: "user_code", Type: schema.String, WireName: "apiKey"}}})
	secret.Config.PrimaryKey = []string{"user_code"}
	var cfg AuditConfig
	wantEq(t, cfg.keyID(versionKey(secret), "\n"), "")
	wantTrue(t, strings.HasPrefix(cfg.keyID(versionKey(secret), "sk_live"), "sha256:"), "want sha256 digest")
	wantEq(t, cfg.keyID(versionKey(plain), "a\nb\x00c"), "abc")
	wantEq(t, cfg.keyID(versionKey(secret), "a\nb"), cfg.keyID(versionKey(secret), "ab"))
	cfg.Redact = func(_ string, row map[string]any) map[string]any { return row }
	wantEq(t, cfg.keyID(versionKey(secret), "k\n1"), "k1")
}

// The hooks are keyed by name, so a v2 row reaches the hook v1's fields
// built: the key is read under each version's wire key, and a version's
// alias that is another version's ordinary field does not win.
func TestAuditKeyEveryVersion(t *testing.T) {
	reg := NewRegistry()
	for v, wires := range map[string][2]string{"/api/v1": {"legacyId", "externalId"}, "/api/v2": {"newId", "legacyId"}} {
		e := entity.Define("records", entity.EntityConfig{Fields: []schema.Field{{Name: "id", Type: schema.String, WireName: wires[0]}, {Name: "external_id", Type: schema.String, WireName: wires[1]}}}.WithTimestamps(false))
		e.Version = v
		mustf(t, reg.Register(e), "register %s", v)
	}
	k := auditKeyOf(reg, "records")
	for _, row := range []map[string]any{{"legacyId": "r1", "externalId": "x9"}, {"newId": "r1", "legacyId": "x9"}} {
		wantEq(t, stringifyPK(row, k), "r1")
	}
}

// Two versions that give the key and another column each other's wire
// names write rows no reading can tell apart. The handler names the
// record from its own key columns, so the audit row does too.
func TestAuditSwappedWireNames(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		app := NewApp(WithDB(db), WithoutDefaultMiddleware())
		var v2 *entity.Entity
		for v, wires := range map[string][2]string{"/api/v1": {"legacyId", "newId"}, "/api/v2": {"newId", "legacyId"}} {
			e := entity.Define("records", entity.EntityConfig{Table: "records", Exposure: &entity.ExposureConfig{Public: true}, Fields: []schema.Field{{Name: "id", Type: schema.String, Required: true, WireName: wires[0]}, {Name: "external_id", Type: schema.String, WireName: wires[1]}}}.WithTimestamps(false))
			e.Version = v
			mustf(t, app.Registry.Register(e), "register %s", v)
			if v == "/api/v2" {
				v2 = e
			}
		}
		mustAutoMigrate(t, db, app)
		ch := crud.NewCrudHandler(v2, db)
		ch.Hooks = app.HookRegistry("records")
		crud.RegisterCrudRoutes(app.router, ch, "/records", crud.CrudRouteOptions{})
		app.WithAuditLog(AuditConfig{})
		ta := TestHarness(t, app)
		ta.Post("/records", map[string]any{"newId": "r1", "legacyId": "x9"}).AssertStatus(t, http.StatusCreated)
		ta.Put("/records/r1", map[string]any{"legacyId": "x8"}).AssertStatus(t, http.StatusOK)
		for _, r := range audWantRows(t, db, 2) {
			wantAnyEq(t, r["record_id"], "r1")
		}
	})
}

func TestAuditDigestID(t *testing.T) {
	sum := sha256.Sum256([]byte("k1"))
	digest := "sha256:" + hex.EncodeToString(sum[:])
	wantTruef(t, AuditDigestID(digest), "%q is not read as a digest", digest)
	for _, id := range []string{"k1", "sha256:", "sha256:zz", digest + "0", digest[:len(digest)-1]} {
		wantFalsef(t, AuditDigestID(id), "%q is read as a digest", id)
	}
}

func TestAudit_RedactPanicOnCreateDoesNotAbortRequest(t *testing.T) {
	audForRedact(t, func(string, map[string]any) map[string]any { panic("boom") }, func(t *testing.T, _ *sql.DB, app *App, _ *TestApp) {
		audServeNoPanic(t, app.Router(), http.MethodPost, "/posts", `{"title":"hello"}`, http.StatusCreated, "create/Redact", withJSON())
	})
}

func TestAudit_RedactPanicOnUpdateDoesNotAbortRequest(t *testing.T) {
	audForRedact(t, func(_ string, row map[string]any) map[string]any {
		if row["title"] == "after" {
			panic("boom")
		}
		return row
	}, func(t *testing.T, _ *sql.DB, app *App, ta *TestApp) {
		id := audCreatePost(t, ta, map[string]any{"title": "before"})
		audServeNoPanic(t, app.Router(), http.MethodPut, "/posts/"+id, `{"title":"after"}`, http.StatusOK, "update/Redact", withJSON(), audPathVal("id", id))
	})
}

func TestAudit_RedactPanicOnDeleteDoesNotAbortRequest(t *testing.T) {
	audForRedact(t, audOnDeleteID(func(string) map[string]any { panic("boom") }), func(t *testing.T, _ *sql.DB, app *App, ta *TestApp) {
		id := audCreatePost(t, ta, map[string]any{"title": "to-delete"})
		audServeNoPanic(t, app.Router(), http.MethodDelete, "/posts/"+id, nil, http.StatusNoContent, "delete/Redact", audPathVal("id", id))
	})
}

func TestAudit_DeleteRedactOmittedIDKeepsOriginalRecordID(t *testing.T) {
	audForRedact(t, audOnDeleteID(func(string) map[string]any { return map[string]any{} }), func(t *testing.T, db *sql.DB, _ *App, ta *TestApp) {
		id := audCreatePost(t, ta, map[string]any{"title": "to-delete"})
		ta.Delete("/posts/"+id).AssertStatus(t, http.StatusNoContent)
		wantAnyEq(t, audLastRow(t, db)["record_id"], id)
	})
}

func actorStripsControl(t *testing.T, actor, control string) {
	t.Helper()
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		app := audPostsApp(t, db, []schema.Field{migReqStr("title")}, AuditConfig{Actor: func(_ context.Context) string { return actor }})
		harnessAs(t, app, "u1").Post("/posts", map[string]any{"title": "hello"}).AssertStatus(t, http.StatusCreated)
		wantTruef(t, readAuditRows(t, db)[0]["actor_id"] == "aliceadmin", "actor_id retained %s bytes: %q", control, readAuditRows(t, db)[0]["actor_id"])
	})
}

func TestAudit_ActorStripsNewlines(t *testing.T) { actorStripsControl(t, "alice\nadmin", "newline") }

func deleteRedactStripsRecordID(t *testing.T, forgedID, control string) {
	t.Helper()
	audForRedact(t, audOnDeleteID(func(string) map[string]any { return map[string]any{"id": forgedID} }), func(t *testing.T, db *sql.DB, _ *App, ta *TestApp) {
		id := audCreatePost(t, ta, map[string]any{"title": "to-delete"})
		ta.Delete("/posts/"+id).AssertStatus(t, http.StatusNoContent)
		last := audLastRow(t, db)
		wantTruef(t, last["record_id"] == "public-idforged", "record_id retained %s payload: %q", control, last["record_id"])
	})
}

func TestAudit_DeleteRedactStripsNewlinesFromRecordID(t *testing.T) {
	deleteRedactStripsRecordID(t, "public-id\nforged", "newline")
}
func TestAudit_ActorStripsNUL(t *testing.T) { actorStripsControl(t, "alice\x00admin", "NUL") }
func TestAudit_DeleteRedactStripsNULFromRecordID(t *testing.T) {
	deleteRedactStripsRecordID(t, "public-id\x00forged", "NUL")
}

func TestAudit_ActorPanicOnCreateDoesNotAbortRequest(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		app := auditApp(t, db, "")
		app.WithAuditLog(AuditConfig{Actor: func(context.Context) string { panic("boom") }})
		audServeNoPanic(t, app.Router(), http.MethodPost, "/posts", `{"title":"hello"}`, http.StatusCreated, "create/Actor", withJSON())
	})
}

func TestAudit_ActorPanicOnUpdateDoesNotAbortRequest(t *testing.T) {
	audCheckActorPanicAfterCreate(t, http.MethodPut, `{"title":"after"}`, http.StatusOK, "update/Actor", withJSON())
}
func TestAudit_ActorPanicOnDeleteDoesNotAbortRequest(t *testing.T) {
	audCheckActorPanicAfterCreate(t, http.MethodDelete, nil, http.StatusNoContent, "delete/Actor")
}

func TestAudit_RedactUnmarshalableCreateValueDoesNotEraseDiff(t *testing.T) {
	audForRedact(t, func(_ string, row map[string]any) map[string]any { row["poison"] = func() {}; return row }, func(t *testing.T, db *sql.DB, _ *App, ta *TestApp) {
		ta.Post("/posts", map[string]any{"title": "hello"}).AssertStatus(t, http.StatusCreated)
		wantFalse(t, audDiffStr(t, db) == "", "create audit diff disappeared on unmarshalable Redact output")
	})
}

func TestAudit_RedactUnmarshalableUpdateValueDoesNotEraseDiff(t *testing.T) {
	audForRedact(t, func(_ string, row map[string]any) map[string]any {
		if row["title"] == "after" {
			row["poison"] = make(chan int)
		}
		return row
	}, func(t *testing.T, db *sql.DB, _ *App, ta *TestApp) {
		id := audCreatePost(t, ta, map[string]any{"title": "before"})
		ta.Put("/posts/"+id, map[string]any{"title": "after"}).AssertStatus(t, http.StatusOK)
		wantFalse(t, audDiffStr(t, db) == "", "update audit diff disappeared on unmarshalable Redact output")
	})
}

func TestAuditUpdateMasksOnlyFailedImage(t *testing.T) {
	row, bad, good := map[string]any{"title": "private"}, map[string]any{"value": make(chan int)}, map[string]any{"title": "public"}
	checkEq(t, string(buildAuditUpdateDiff(bad, good, row, row, nil)), `{"new":{"title":"public"},"old":{"title":"[redaction failed]"}}`)
	checkEq(t, string(buildAuditUpdateDiff(good, bad, row, row, nil)), `{"new":{"title":"[redaction failed]"},"old":{"title":"public"}}`)
}

type auditEncodeOnce struct{ calls int }

func (v *auditEncodeOnce) MarshalJSON() ([]byte, error) {
	v.calls++
	if v.calls == 1 {
		return nil, &json.UnsupportedValueError{Str: "cannot encode fixture"}
	}
	return []byte(`"private"`), nil
}

func TestAuditUpdateDoesNotRetryFailedEncoder(t *testing.T) {
	value := new(auditEncodeOnce)
	row := map[string]any{"title": value}
	got := string(buildAuditUpdateDiff(nil, row, nil, row, nil))
	wantEq(t, value.calls, 1)
	wantEq(t, got, `{"new":{"title":"[redaction failed]"}}`)
}

func TestAuditUpdateDoesNotRetryOldEncoder(t *testing.T) {
	value := new(auditEncodeOnce)
	old, current := map[string]any{"title": value}, map[string]any{"title": "public"}
	got := string(buildAuditUpdateDiff(old, current, old, current, nil))
	wantEq(t, value.calls, 1)
	wantEq(t, got, `{"new":{"title":"public"},"old":{"title":"[redaction failed]"}}`)
}

func audPostsApp(t *testing.T, db *sql.DB, fields []schema.Field, cfg AuditConfig) *App {
	t.Helper()
	app := NewApp(WithDB(db), WithoutDefaultMiddleware())
	app.Entity("posts", entity.EntityConfig{Scope: &entity.ScopeConfig{}, Table: "posts", Exposure: &entity.ExposureConfig{Public: true}, Fields: fields}.WithTimestamps(false))
	mustAutoMigrate(t, db, app)
	app.WithAuditLog(cfg)
	return app
}

func auditAppWithRedact(t *testing.T, db *sql.DB, redact func(string, map[string]any) map[string]any) *App {
	t.Helper()
	return audPostsApp(t, db, []schema.Field{migReqStr("title"), migStr("secret")}, AuditConfig{Actor: func(_ context.Context) string { return "rachel" }, Redact: redact})
}

// Redact = nil → audit JSON contains every non-sensitive column
// verbatim. The default scrubber (defaultSensitiveSuffixes) still
// removes fields whose names look like passwords / tokens / secrets;
// "title" is neutral so it must pass through unchanged.
func TestAudit_RedactNilKeepsAllColumns(t *testing.T) {
	audForRedact(t, nil, func(t *testing.T, db *sql.DB, _ *App, ta *TestApp) {
		audCreatePost(t, ta, map[string]any{"title": "hello"})
		wantAnyEq(t, audDiffNew(t, audWantRows(t, db, 1)[0])["title"], "hello")
	})
}

// Redact returning a stripped map → only its keys appear in the diff.
func TestAudit_RedactStripsSensitiveKeys(t *testing.T) {
	audForRedact(t, func(entityName string, row map[string]any) map[string]any {
		if entityName != "posts" {
			return row
		}
		out := maps.Clone(row)
		delete(out, "secret")
		return out
	}, func(t *testing.T, db *sql.DB, _ *App, ta *TestApp) {
		audCreatePost(t, ta, map[string]any{"title": "hello", "secret": "shh"})
		newRow := audDiffNew(t, readAuditRows(t, db)[0])
		wantNoMapKey(t, newRow, "secret")
		wantAnyEq(t, newRow["title"], "hello")
	})
}

// When Redact returns nil the audit diff must NOT contain `{"new":null}`.
// The doc claims nil ⇒ empty map; this test asserts that contract.
func TestAudit_RedactNilProducesEmptyMapNotNull(t *testing.T) {
	audForRedact(t, func(_ string, _ map[string]any) map[string]any { return nil }, func(t *testing.T, db *sql.DB, _ *App, ta *TestApp) {
		ta.Post("/posts", map[string]any{"title": "hello"}).AssertStatus(t, http.StatusCreated)
		newVal, ok := audDiff(t, readAuditRows(t, db)[0])["new"]
		wantTrue(t, ok, "diff missing 'new' key")
		wantFalse(t, newVal == nil, "diff.new == null")
		m, ok := newVal.(map[string]any)
		wantTruef(t, ok, "diff.new is %T, want map", newVal)
		wantEq(t, len(m), 0)
	})
}

// Redact must fire on AfterDelete too, otherwise per-entity redaction
// has a hole for the very op (delete) most likely to leak natural-key
// PHI through record_id.
func TestAudit_RedactFiresOnDelete(t *testing.T) {
	var deleteCalls int
	var sawEntity, sawID string
	audForRedact(t, func(entityName string, row map[string]any) map[string]any {
		out := maps.Clone(row)
		if id, ok := out["id"].(string); ok {
			deleteCalls++
			sawEntity, sawID, out["id"] = entityName, id, "REDACTED"
		}
		return out
	}, func(t *testing.T, db *sql.DB, _ *App, ta *TestApp) {
		deleteCalls, sawEntity, sawID = 0, "", ""
		id := audCreatePost(t, ta, map[string]any{"title": "to delete"})
		ta.Delete("/posts/"+id).AssertStatus(t, http.StatusNoContent)
		audWantCols(t, audWantRows(t, db, 2)[1], map[string]any{"op": "delete", "record_id": "REDACTED"})
		wantFalsef(t, deleteCalls == 0 || sawEntity != "posts" || sawID != id, "Redact log: calls=%d entity=%q id=%q", deleteCalls, sawEntity, sawID)
	})
}

// A Redact callback that mutates its input map must NOT leak the
// mutation into the API response payload. The framework defensively
// copies the row before handing it to Redact, so even a misbehaving
// host can't corrupt the user-visible body.
func TestAudit_RedactMutationDoesNotLeakIntoResponse(t *testing.T) {
	audForRedact(t, func(_ string, row map[string]any) map[string]any {
		row["title"], row["injected_by_redact"] = "MUTATED-BY-REDACT", true
		return row
	}, func(t *testing.T, _ *sql.DB, _ *App, ta *TestApp) {
		resp := ta.Post("/posts", map[string]any{"title": "original-title"})
		resp.AssertStatus(t, http.StatusCreated)
		body := audSingleMap(t, resp)
		wantAnyEq(t, body["title"], "original-title")
		wantNoMapKey(t, body, "injected_by_redact")
	})
}

// Audit IDs must not collide under concurrent CRUD. The PK is `id TEXT
// PRIMARY KEY`; a `fmt.Sprintf("aud_%d", UnixNano())` ID space loses
// in any race where two After-hooks land in the same nanosecond,
// rolling back the *user's* transaction along with the audit insert.
func TestAudit_IDsDoNotCollideUnderConcurrency(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, dialect Dialect) {
		if dialect == DialectSQLite {
			t.Skip("sqlite :memory: doesn't share state across goroutines")
		}
		ta := TestHarness(t, auditAppWithRedact(t, db, nil))
		const N = 60
		errs := make(chan error, N)
		for i := range N {
			go func(n int) {
				resp := ta.Post("/posts", map[string]any{"title": fmt.Sprintf("p%d", n)})
				if resp.Status() != http.StatusCreated {
					errs <- fmt.Errorf("post %d: status %d body %s", n, resp.Status(), resp.Body())
					return
				}
				errs <- nil
			}(i)
		}
		for range N {
			mustf(t, <-errs, "concurrent post failed")
		}
		audWantRows(t, db, N)
	})
}

// Redact receives the entity name so callers can apply per-entity rules.
func TestAudit_RedactReceivesEntityName(t *testing.T) {
	seen := ""
	audForRedact(t, func(entityName string, row map[string]any) map[string]any { seen = entityName; return row }, func(t *testing.T, _ *sql.DB, _ *App, ta *TestApp) {
		seen = ""
		ta.Post("/posts", map[string]any{"title": "x"}).AssertStatus(t, http.StatusCreated)
		wantEq(t, seen, "posts")
	})
}

// TestAuditScrubsEverySpelling pins the default audit scrub against
// every casing the wire keys arrive in (2026-10-27 bug bash S18). The
// app default is camelCase JSON, so hook rows carry oauthToken, not
// oauth_token; a suffix walk over the snake form alone stored the raw
// credential in diff.old and diff.new.
func TestAuditScrubsEverySpelling(t *testing.T) {
	for _, k := range []string{"password", "oauth_token", "recovery_secret", "api_key", "oauthToken", "resetToken", "recoverySecret", "userPassword", "clientSecret", "OAuthToken", "user-password", "APIKey", "passwordHash", "session.key"} {
		checkTruef(t, isDefaultSensitiveField(k), "isDefaultSensitiveField(%q) = false", k)
	}
	for _, k := range []string{"name", "email", "status", "tokenCount", "sortKey", "keyboard"} {
		checkFalsef(t, isDefaultSensitiveField(k), "isDefaultSensitiveField(%q) = true", k)
	}
}

// TestAuditDropsCamelCaseToken drives the wire shape: a reset_token
// column posted as resetToken under the default camelCase JSON never
// reaches the audit diff.
func TestAuditDropsCamelCaseToken(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		app := NewApp(WithDB(db), WithoutDefaultMiddleware())
		app.Entity("accounts", entity.EntityConfig{Table: "accounts", Exposure: &entity.ExposureConfig{Public: true}, Fields: []schema.Field{migReqStr("title"), migStr("reset_token")}}.WithTimestamps(false))
		mustAutoMigrate(t, db, app)
		app.WithAuditLog(AuditConfig{Actor: func(context.Context) string { return "rachel" }})
		TestHarness(t, app).Post("/accounts", map[string]any{"title": "a", "resetToken": "rt-raw-credential"}).AssertStatus(t, http.StatusCreated)
		diff := audDiffStr(t, db)
		wantContains(t, diff, `"title"`)
		checkNotContains(t, diff, "rt-raw-credential")
	})
}

func auditSoftDeleteApp(t *testing.T, db *sql.DB) (*App, *crud.CrudHandler) {
	t.Helper()
	app := NewApp(WithDB(db), WithoutDefaultMiddleware())
	app.Entity("posts", entity.EntityConfig{Table: "posts", Scope: &entity.ScopeConfig{SoftDelete: true}, Fields: []schema.Field{migReqStr("title")}}.WithTimestamps(false))
	mustAutoMigrate(t, db, app)
	app.WithAuditLog(AuditConfig{Actor: func(context.Context) string { return "alice" }})
	return app, app.MustCrudHandler("posts")
}

// RestoreOne and PurgeOne are an update and a delete in mechanism, but the
// audit trail must say what actually happened: the op column reads
// "restore" and "purge", not "update" and "delete". This pins the
// crud.withAuditOperation seam WithAuditLog consults.
func TestAudit_RestoreAndPurgeOps(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		_, ch := auditSoftDeleteApp(t, db)
		ctx := context.Background()
		id := txCreate(t, ctx, ch, map[string]any{"title": "hello"})["id"].(string)
		must(t, ch.DeleteOne(ctx, id))
		mustf(t, ch.RestoreOne(ctx, id), "RestoreOne")
		must(t, ch.DeleteOne(ctx, id))
		mustf(t, ch.PurgeOne(ctx, id), "PurgeOne")
		rows := readAuditRows(t, db)
		ops := make([]string, len(rows))
		for i, r := range rows {
			ops[i] = r["op"].(string)
		}
		wantTruef(t, slices.Equal(ops, []string{"create", "delete", "restore", "delete", "purge"}), "audit ops = %v", ops)
	})
}

// The restore/purge audit override is keyed to the entity and record it
// is about: an AfterUpdate hook on entity A that writes a row of entity
// B during A's restore must leave B's audit row saying "update" — the
// operation B's write actually was — while A's own row says "restore".
// Unkeyed, the override stained every nested write the hook chain made.
func TestAudit_RestoreNestedWriteKeepsOwnOp(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		app := NewApp(WithDB(db), WithoutDefaultMiddleware())
		app.Entity("posts", entity.EntityConfig{Table: "posts", Scope: &entity.ScopeConfig{SoftDelete: true}, Fields: []schema.Field{migReqStr("title")}}.WithTimestamps(false))
		app.Entity("notes", entity.EntityConfig{Table: "notes", Fields: []schema.Field{migStr("body")}}.WithTimestamps(false))
		mustAutoMigrate(t, db, app)
		app.WithAuditLog(AuditConfig{Actor: func(context.Context) string { return "alice" }})
		posts, notes, ctx := app.MustCrudHandler("posts"), app.MustCrudHandler("notes"), context.Background()
		postID := txCreate(t, ctx, posts, map[string]any{"title": "hello"})["id"].(string)
		noteID := txCreate(t, ctx, notes, map[string]any{"body": "untouched"})["id"].(string)
		must(t, posts.DeleteOne(ctx, postID))
		app.HookRegistry("posts").RegisterHook(hook.AfterUpdate, func(ctx context.Context, _ any) error {
			return err2(notes.UpdateOne(ctx, noteID, map[string]any{"body": "touched"}))
		})
		mustf(t, posts.RestoreOne(ctx, postID), "RestoreOne")
		ops := map[string]string{}
		for _, r := range readAuditRows(t, db) {
			if r["entity"] == "notes" && r["record_id"] == noteID {
				ops["notes"] = r["op"].(string)
			}
			if r["entity"] == "posts" && r["record_id"] == postID && r["op"] == "restore" {
				ops["posts"] = "restore"
			}
		}
		wantEq(t, ops["posts"], "restore")
		wantEq(t, ops["notes"], "update")
	})
}

// The same keying leaves one hole the entity check cannot close: an
// AfterUpdate hook that updates the record being restored names the same
// entity and id, so the override matched and the hook's ordinary update
// was audited as a second "restore". Every write entry now starts clean:
// the override answers only for the write that set it.
func TestAudit_RestoreSameRecordUpdateIsUpdate(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		app, posts := auditSoftDeleteApp(t, db)
		ctx, touched := context.Background(), false
		postID := txCreate(t, ctx, posts, map[string]any{"title": "hello"})["id"].(string)
		must(t, posts.DeleteOne(ctx, postID))
		app.HookRegistry("posts").RegisterHook(hook.AfterUpdate, func(ctx context.Context, _ any) error {
			if touched {
				return nil
			}
			touched = true
			return err2(posts.UpdateOne(ctx, postID, map[string]any{"title": "touched"}))
		})
		mustf(t, posts.RestoreOne(ctx, postID), "RestoreOne")
		count := map[string]int{}
		for _, r := range readAuditRows(t, db) {
			if r["record_id"] == postID {
				count[r["op"].(string)]++
			}
		}
		wantFalsef(t, count["restore"] != 1 || count["update"] != 1, "audit ops = %v, want 1 restore and 1 update", count)
	})
}

// statesAuditFields is the invoices field set the states audit fixture is
// written against.
func statesAuditFields() []schema.Field {
	return []schema.Field{migReqStr("number"), {Name: "status", Type: schema.Enum, Default: "draft", Values: []string{"draft", "open", "paid", "void"}}, {Name: "paid_on", Type: schema.Date}}
}

func statesAuditStates() *entity.StatesConfig {
	return &entity.StatesConfig{Field: "status", Initial: []string{"draft", "open"}, Transitions: []entity.Transition{{Key: "pay", From: []string{"open"}, To: "paid", Stamp: "paid_on"}, {Key: "void", From: []string{"draft", "open", "paid"}, To: "void"}}}
}

// statesAuditApp builds the invoices states app with the audit helper on,
// over the caller's database.
func statesAuditApp(t *testing.T, db *sql.DB) *App {
	t.Helper()
	app := NewApp(WithDB(db), WithoutDefaultMiddleware())
	app.Entity("invoices", entity.EntityConfig{Table: "invoices", Exposure: &entity.ExposureConfig{Public: true}, Fields: statesAuditFields(), States: statesAuditStates()}.WithTimestamps(false))
	mustAutoMigrate(t, db, app)
	app.WithAuditLog(AuditConfig{Actor: func(context.Context) string { return "alice" }})
	return app
}

func readAuditRowsCol(t *testing.T, db *sql.DB, optCol string) []map[string]any {
	t.Helper()
	order := "created_at, id"
	if migrate.DetectDialect(db) == migrate.DialectSQLite {
		order = "rowid"
	}
	rows, err := db.Query("SELECT entity, op, record_id, " + optCol + ", diff FROM audit_log ORDER BY " + order)
	mustf(t, err, "query audit_log")
	defer rows.Close()
	var out []map[string]any
	for rows.Next() {
		var ent, op, recordID string
		var optVal, diff sql.NullString
		mustf(t, rows.Scan(&ent, &op, &recordID, &optVal, &diff), "scan")
		row := map[string]any{"entity": ent, "op": op, "record_id": recordID}
		if optVal.Valid {
			row[optCol] = optVal.String
		}
		if diff.Valid {
			row["diff"] = diff.String
		}
		out = append(out, row)
	}
	mustf(t, rows.Err(), "rows.Err")
	return out
}

// readAuditRows pulls every audit row in insertion order. Returned as
// a slice of maps so tests can index by column without scan boilerplate.
func readAuditRows(t *testing.T, db *sql.DB) []map[string]any {
	return readAuditRowsCol(t, db, "actor_id")
}
func readAuditStateRows(t *testing.T, db *sql.DB) []map[string]any {
	return readAuditRowsCol(t, db, "reason")
}

// A move writes an audit row of its own: op "transition:<key>", with the
// old and the new status in the diff.
func TestAuditTransitionOp(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		ta := TestHarness(t, statesAuditApp(t, db))
		id := oaPostData(t, ta, "/invoices", map[string]any{"number": "INV-1", "status": "open"})["id"].(string)
		ta.Request(http.MethodPost, "/invoices/"+id+"/transitions/pay", nil).WithBody(map[string]any{}).Execute().AssertStatus(t, 200)
		rows := readAuditStateRows(t, db)
		wantEq(t, len(rows), 2)
		wantAnyEq(t, rows[0]["op"], "create")
		audWantCols(t, rows[1], map[string]any{"op": "transition:pay", "record_id": id})
		diff := audDiff(t, rows[1])
		wantAnyEq(t, getNestedMap(diff, "old")["status"], "open")
		wantAnyEq(t, getNestedMap(diff, "new")["status"], "paid")
	})
}

// An override write is audited with its reason: op "state_override" on an
// update, op "create" on a create, the reason in the reason column both
// times.
func TestAuditStateOverrideOpAndReason(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		ch, ctx := statesAuditApp(t, db).MustCrudHandler("invoices"), crud.WithStateOverride(context.Background(), "ledger import backfill")
		id := txCreate(t, ctx, ch, map[string]any{"number": "INV-1", "status": "paid"})["id"].(string)
		mustf(t, err2(ch.UpdateOne(ctx, id, map[string]any{"status": "void"})), "override update")
		rows := readAuditStateRows(t, db)
		wantEq(t, len(rows), 2)
		audWantCols(t, rows[0], map[string]any{"op": "create", "reason": "ledger import backfill"})
		audWantCols(t, rows[1], map[string]any{"op": "state_override", "reason": "ledger import backfill"})
	})
}

// An override upsert that lands on an existing row is audited as the
// override it is, with its reason, not as a create.
func TestAuditStateOverrideUpsertOp(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		ch := statesAuditApp(t, db).MustCrudHandler("invoices")
		id := txCreate(t, context.Background(), ch, map[string]any{"number": "INV-1", "status": "open"})["id"].(string)
		mustf(t, err2(ch.UpsertOne(crud.WithStateOverride(context.Background(), "ledger repair"), map[string]any{"id": id, "number": "INV-1", "status": "void"})), "override upsert")
		rows := readAuditStateRows(t, db)
		wantEq(t, len(rows), 2)
		audWantCols(t, rows[1], map[string]any{"op": "state_override", "record_id": id, "reason": "ledger repair"})
	})
}

func audLegacyTable(t *testing.T, db *sql.DB, table, extraCols string, dialect Dialect) {
	t.Helper()
	ts := "DATETIME"
	if dialect == DialectPostgres {
		ts = "TIMESTAMPTZ"
	}
	execSQL(t, db, "CREATE TABLE "+table+" (id TEXT PRIMARY KEY, entity TEXT NOT NULL, op TEXT NOT NULL, record_id TEXT NOT NULL, actor_id TEXT, created_at "+ts+" NOT NULL, diff TEXT"+extraCols+")")
}

// EnsureAuditTable widens a table created with the old column set (no
// tenant_id, no reason) so an existing audit table needs no manual
// migration.
func TestEnsureAuditTableAddsReasonAndTenant(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, dialect Dialect) {
		audLegacyTable(t, db, "audit_log", "", dialect)
		mustf(t, EnsureAuditTable(db, "audit_log"), "EnsureAuditTable")
		mustf(t, EnsureAuditTable(db, "audit_log"), "EnsureAuditTable")
		oaHasKeys(t, liveColumns(t, db, "audit_log"), "tenant_id", "reason")
	})
}

// A write with no override never names the reason column, so a table that
// predates only reason still takes every ordinary row; a write under an
// override puts its reason in the column when the table has one.
func TestAuditWriteNeverNamesReason(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, dialect Dialect) {
		audLegacyTable(t, db, "audit_mid", ", tenant_id TEXT", dialect)
		mustf(t, writeAuditRow(context.Background(), db, "audit_mid", "invoices", auditOpCreate, "i1", "alice", nil), "write into reason-less table")
		audLegacyTable(t, db, "audit_new", ", tenant_id TEXT, reason TEXT", dialect)
		mustf(t, writeAuditRow(crud.WithStateOverride(context.Background(), "repair job"), db, "audit_new", "invoices", "state_override", "i1", "alice", nil), "write with reason")
		wantEq(t, migQueryStr(t, db, `SELECT reason FROM audit_new WHERE op = 'state_override'`), "repair job")
		must(t, writeAuditRow(context.Background(), db, "audit_new", "invoices", auditOpCreate, "i2", "alice", nil))
		var nullReason sql.NullString
		must(t, db.QueryRow(`SELECT reason FROM audit_new WHERE record_id = 'i2'`).Scan(&nullReason))
		wantFalsef(t, nullReason.Valid, "no-override write named reason: %q", nullReason.String)
	})
}

// WithAuditLog marks each entity it records, the flag a state override
// requires.
func TestWithAuditLogMarksAudited(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		app := NewApp(WithDB(db), WithoutDefaultMiddleware())
		app.Entity("invoices", entity.EntityConfig{Table: "invoices", Exposure: &entity.ExposureConfig{Public: true}, Fields: statesAuditFields(), States: statesAuditStates()}.WithTimestamps(false))
		ent, err := app.Registry.Get("invoices")
		must(t, err)
		wantFalse(t, ent.Audited(), "entity reports audited before WithAuditLog")
		app.WithAuditLog(AuditConfig{})
		wantTrue(t, ent.Audited(), "WithAuditLog did not mark the entity audited")
	})
}

// Every version of a grouped entity shares the name-keyed audit hooks, so
// WithAuditLog marks every version audited, not only the one Registry.All
// picks: an override on /v2 lands in the same trail as one on /v1.
func TestWithAuditLogMarksEveryVersion(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		app := NewApp(WithDB(db), WithoutDefaultMiddleware())
		for _, v := range []string{"/v1", "/v2"} {
			app.GroupEntity(app.Group(v), "invoices", entity.EntityConfig{Table: "invoices", Exposure: &entity.ExposureConfig{Public: true}, Fields: statesAuditFields(), States: statesAuditStates()}.WithTimestamps(false))
		}
		app.WithAuditLog(AuditConfig{})
		n := 0
		for _, ent := range app.Registry.AllSorted() {
			if ent.GetName() == "invoices" {
				n++
				wantTruef(t, ent.Audited(), "version %q not marked audited", ent.Version)
			}
		}
		wantEq(t, n, 2)
	})
}

// Two replicas booting on one old audit table both read reason as missing
// and both add it. The second add meets a column that is already there and
// must pass: a stale catalog read is not a failed migration.
func TestAuditColumnsStaleCatalog(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		must(t, EnsureAuditTable(db, "audit_race"))
		mustf(t, addAuditColumns(db, "audit_race", migrate.DetectDialect(db), map[string]string{"id": "TEXT", "entity": "TEXT"}), "stale catalog add")
		mustf(t, EnsureAuditTable(db, "audit_race"), "re-run")
	})
}

// TestAudit_StampsTenantID asserts that a write performed under a tenant
// context records that tenant_id on the audit row, so multi-tenant apps
// don't mix every tenant's audit trail in one undifferentiated table.
func TestAudit_StampsTenantID(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		app := NewApp(WithDB(db), WithoutDefaultMiddleware())
		app.Use(func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				next.ServeHTTP(w, r.WithContext(SetTenantID(r.Context(), "acme")))
			})
		})
		app.Entity("posts", entity.EntityConfig{Table: "posts", Fields: []schema.Field{migReqStr("title")}}.WithTimestamps(false))
		mustAutoMigrate(t, db, app)
		app.WithAuditLog(AuditConfig{Actor: func(_ context.Context) string { return "alice" }})
		harnessAs(t, app, "u1").Post("/posts", map[string]any{"title": "hello"}).AssertStatus(t, http.StatusCreated)
		var tenantID sql.NullString
		mustf(t, db.QueryRow(`SELECT tenant_id FROM audit_log ORDER BY created_at, id LIMIT 1`).Scan(&tenantID), "query tenant_id")
		wantFalsef(t, !tenantID.Valid || tenantID.String != "acme", "tenant_id: got %v (valid=%v), want acme", tenantID.String, tenantID.Valid)
	})
}

// auditApp builds a single-entity app with the audit helper enabled.
// The Actor callback returns a fixed id so tests can assert it round-trips.
func auditApp(t *testing.T, db *sql.DB, actor string) *App {
	t.Helper()
	return audPostsApp(t, db, []schema.Field{migReqStr("title")}, AuditConfig{Actor: func(_ context.Context) string { return actor }})
}

func TestAudit_CreateFiresOnce(t *testing.T) {
	audForActor(t, "alice", func(t *testing.T, db *sql.DB, ta *TestApp) {
		ta.Post("/posts", map[string]any{"title": "hello"}).AssertStatus(t, http.StatusCreated)
		r := audWantRows(t, db, 1)[0]
		audWantCols(t, r, map[string]any{"op": "create", "entity": "posts", "actor_id": "alice"})
		wantAnyEq(t, audDiffNew(t, r)["title"], "hello")
	})
}

func TestAudit_UpdateCapturesNewState(t *testing.T) {
	audForActor(t, "bob", func(t *testing.T, db *sql.DB, ta *TestApp) {
		id := audCreatePost(t, ta, map[string]any{"title": "v1"})
		ta.Put("/posts/"+id, map[string]any{"title": "v2"}).AssertStatus(t, http.StatusOK)
		r := audWantRows(t, db, 2)[1]
		audWantCols(t, r, map[string]any{"op": "update", "record_id": id})
		wantAnyEq(t, audDiffNew(t, r)["title"], "v2")
	})
}

func TestAudit_DeleteRecordsID(t *testing.T) {
	audForActor(t, "carol", func(t *testing.T, db *sql.DB, ta *TestApp) {
		id := audCreatePost(t, ta, map[string]any{"title": "gone soon"})
		ta.Delete("/posts/"+id).AssertStatus(t, http.StatusNoContent)
		r := audWantRows(t, db, 2)[1]
		audWantCols(t, r, map[string]any{"op": "delete", "record_id": id})
		raw, hasDiff := r["diff"].(string)
		wantFalsef(t, !hasDiff || raw == "", "expected non-empty diff on delete, got %v", r["diff"])
		wantMapKey(t, unmarshalJSON[map[string]any](t, []byte(raw)), "old")
	})
}

func TestAudit_AnonymousActor(t *testing.T) {
	audForActor(t, "", func(t *testing.T, db *sql.DB, ta *TestApp) {
		ta.Post("/posts", map[string]any{"title": "anon"}).AssertStatus(t, http.StatusCreated)
		wantNoMapKey(t, audWantRows(t, db, 1)[0], "actor_id")
	})
}

func TestAudit_EntityFilter(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		app := NewApp(WithDB(db), WithoutDefaultMiddleware())
		app.Entity("posts", entity.EntityConfig{Table: "posts", Fields: []schema.Field{migReqStr("title")}}.WithTimestamps(false))
		app.Entity("notes", entity.EntityConfig{Table: "notes", Fields: []schema.Field{migReqStr("body")}}.WithTimestamps(false))
		mustAutoMigrate(t, db, app)
		app.WithAuditLog(AuditConfig{Entities: []string{"posts"}})
		ta := harnessAs(t, app, "u1")
		ta.Post("/posts", map[string]any{"title": "tracked"}).AssertStatus(t, http.StatusCreated)
		ta.Post("/notes", map[string]any{"body": "untracked"}).AssertStatus(t, http.StatusCreated)
		wantAnyEq(t, audWantRows(t, db, 1)[0]["entity"], "posts")
	})
}

func TestAuditFieldsReplaceInvalidUTF8(t *testing.T) {
	for _, input := range []string{"operator\xff reason", "operator\xe2\x82", "operator\x00\xfe\nreason"} {
		checkTruef(t, utf8.ValidString(sanitizeAuditField(input)), "audit field is not UTF-8: %q", sanitizeAuditField(input))
	}
	checkEq(t, sanitizeAuditField("répair\x00\n"), "répair")
}

func TestOverrideStoresValidUTF8Reason(t *testing.T) {
	db := openTestDB(t, migrate.DialectSQLite)
	ch := statesAuditApp(t, db).MustCrudHandler("invoices")
	for _, reason := range []string{"repair\xff", "repair\xe2\x82"} {
		must(t, err2(ch.CreateOne(crud.WithStateOverride(context.Background(), reason), map[string]any{"number": reason[:6], "status": "paid"})))
	}
	rows := readAuditStateRows(t, db)
	wantEq(t, len(rows), 2)
	for _, row := range rows {
		checkAnyEq(t, row["reason"], "repair\uFFFD")
	}
}

func TestUpsertAuditsItsWriteArm(t *testing.T) {
	db := openTestDB(t, DialectSQLite)
	app := audPostsApp(t, db, []schema.Field{migStr("id"), migStr("title")}, AuditConfig{})
	created, updated := 0, 0
	app.HookRegistry("posts").RegisterHook(hook.AfterCreate, func(context.Context, any) error { created++; return nil })
	app.HookRegistry("posts").RegisterHook(hook.AfterUpdate, func(context.Context, any) error { updated++; return nil })
	ch := app.MustCrudHandler("posts")
	for _, body := range []map[string]any{{"id": "p1", "title": "before"}, {"id": "p1", "title": "after"}, {"id": "p1"}} {
		must(t, err2(ch.UpsertOne(context.Background(), body)))
	}
	checkFalsef(t, created != 1 || updated != 1, "after hooks: create=%d update=%d, want 1 each", created, updated)
	rows := audWantRows(t, db, 2)
	checkAnyEq(t, rows[0]["op"], "create")
	checkAnyEq(t, rows[1]["op"], "update")
	diff := unmarshalJSON[map[string]map[string]any](t, []byte(rows[1]["diff"].(string)))
	checkFalsef(t, diff["old"]["title"] != "before" || diff["new"]["title"] != "after", "update images=%v, want before and after", diff)
}

func TestEnsureAuditTableSecondaryIndexes(t *testing.T) {
	db := openTestDB(t, DialectSQLite)
	must(t, EnsureAuditTable(db, "audit_log"))
	must(t, EnsureAuditTable(db, "audit_log")) // idempotent
	for _, idx := range []string{
		"idx_audit_log_entity_record_at",
		"idx_audit_log_tenant_at",
		"idx_audit_log_created_at",
		"idx_audit_log_actor_id",
	} {
		var n int
		must(t, db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND tbl_name='audit_log' AND name=?`, idx).Scan(&n))
		wantEq(t, n, 1)
	}
}

func TestAuditTrailCutoffEdgeCases(t *testing.T) {
	db := openTestDB(t, DialectSQLite)
	must(t, EnsureAuditTable(db, "audit_log"))
	tr := auditTrail{db: db, table: "audit_log"}
	t0 := time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)
	insert := func(id, op string, at time.Time) {
		must(t, err2(db.Exec(`INSERT INTO audit_log (id, entity, op, record_id, created_at) VALUES ($1, 'notes', $2, 'r1', $3)`, id, op, at)))
	}
	// Empty trail.
	got, err := tr.Trail(context.Background(), "notes", "r1", 10)
	must(t, err)
	wantEq(t, len(got), 0)
	// Same-timestamp update + delete followed by recreate excludes both at t0+1m.
	insert("a1", "create", t0)
	insert("a2", "update", t0.Add(time.Minute))
	insert("a3", "delete", t0.Add(time.Minute))
	insert("a4", "create", t0.Add(2*time.Minute))
	insert("a5", "delete", t0.Add(3*time.Minute))
	got, err = tr.Trail(context.Background(), "notes", "r1", 10)
	must(t, err)
	wantTruef(t, len(got) == 2 && got[0].Operation == "delete" && got[1].Operation == "create", "trail = %+v", got)
}

func BenchmarkAuditTrailQuery(b *testing.B) {
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		b.Fatal(err)
	}
	defer db.Close()
	if err := EnsureAuditTable(db, "audit_log"); err != nil {
		b.Fatal(err)
	}
	tx, err := db.Begin()
	if err != nil {
		b.Fatal(err)
	}
	stmt, err := tx.Prepare(`INSERT INTO audit_log (id, entity, op, record_id, actor_id, tenant_id, created_at) VALUES (?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		b.Fatal(err)
	}
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := range 10000 {
		recID := "rec-" + strconv.Itoa(i%500)
		op := "update"
		if i%250 == 0 {
			op = "delete"
		}
		if _, err := stmt.Exec("aud_"+strconv.Itoa(i), "notes", op, recID, "u"+strconv.Itoa(i%50), "t"+strconv.Itoa(i%10), t0.Add(time.Duration(i)*time.Second)); err != nil {
			b.Fatal(err)
		}
	}
	_ = stmt.Close()
	if err := tx.Commit(); err != nil {
		b.Fatal(err)
	}
	tr := auditTrail{db: db, table: "audit_log"}
	ctx := SetTenantID(context.Background(), "t0")
	b.ResetTimer()
	for range b.N {
		if _, err := tr.Trail(ctx, "notes", "rec-0", 50); err != nil {
			b.Fatal(err)
		}
	}
}
