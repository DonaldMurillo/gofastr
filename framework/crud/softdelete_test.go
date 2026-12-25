package crud

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/event"
	"github.com/DonaldMurillo/gofastr/framework/hook"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
)

const trashedTS = "2026-01-01T00:00:00Z"

func setupSoftDeleteWorld(t *testing.T) (*CrudHandler, *sql.DB) {
	t.Helper()
	cfg := scopedEntity("invoices", "user_id", false, true, strField("title"))
	cfg.Fields = []schema.Field{strField("user_id", true), strField("title")}
	ch, db := newTestHandler(t, cfg, `CREATE TABLE invoices (id TEXT PRIMARY KEY, user_id TEXT NOT NULL, title TEXT, deleted_at TEXT)`)
	installOwnerExtractor(t)
	ch.Hooks = hook.NewHookRegistry()
	return ch, db
}

func seedInvoice(t *testing.T, db *sql.DB, id, user, deletedAt any) {
	t.Helper()
	mustExec(t, db, `INSERT INTO invoices (id, user_id, title, deleted_at) VALUES (?, ?, ?, ?)`, id, user, "row "+id.(string), deletedAt)
}

func rowDeletedAt(t *testing.T, db *sql.DB, table, id string) (isNull bool) {
	t.Helper()
	var deleted sql.NullString
	mustNoErr(t, db.QueryRow(`SELECT deleted_at FROM `+table+` WHERE id = ?`, id).Scan(&deleted))
	return !deleted.Valid
}

func w2WantErrIs(t testing.TB, err, target error, label string) {
	t.Helper()
	if !errors.Is(err, target) {
		t.Fatalf("%s = %v, want %v", label, err, target)
	}
}

func assertStillTrashed(t *testing.T, db *sql.DB, table, id string) {
	t.Helper()
	if rowDeletedAt(t, db, table, id) {
		t.Fatalf("%s/%s unexpectedly cleared deleted_at", table, id)
	}
}

func w2RowCount(t testing.TB, db *sql.DB, table, where string, want int) {
	t.Helper()
	if got := rowCount(t, db, table, where); got != want {
		t.Fatalf("%s (%s) count = %d, want %d", table, where, got, want)
	}
}

func setupTenantSoftDelete(t *testing.T, table string) (*CrudHandler, *sql.DB) {
	t.Helper()
	ch, db := newTestHandler(t, scopedEntity(table, "", true, true, strField("title")),
		`CREATE TABLE `+table+` (id TEXT PRIMARY KEY, tenant_id TEXT, title TEXT, deleted_at TEXT)`)
	seedRows(t, db, table, []map[string]any{{"id": "t2row", "tenant_id": "t2", "deleted_at": trashedTS}})
	return ch, db
}

func setupSoftDeleteTasks(t *testing.T) (*CrudHandler, *sql.DB) {
	t.Helper()
	cfg := scopedEntity("tasks", "user_id", false, true, strField("title"))
	cfg.Fields = []schema.Field{strField("user_id", true), strField("title")}
	return newTestHandler(t, cfg, `CREATE TABLE tasks (id TEXT PRIMARY KEY, user_id TEXT NOT NULL, title TEXT, deleted_at TEXT)`)
}

func setupSoftDeletePublicAnnouncements(t *testing.T) (*CrudHandler, *sql.DB) {
	t.Helper()
	cfg := scopedEntity("announcements", "", false, true, strField("title"))
	cfg.Exposure = &entity.ExposureConfig{Public: true}
	ch, db := newTestHandler(t, cfg, `CREATE TABLE announcements (id TEXT PRIMARY KEY, title TEXT, deleted_at TEXT)`)
	seedRows(t, db, "announcements", []map[string]any{{"id": "ann-1", "title": "deleted announcement", "deleted_at": "2024-01-01T00:00:00Z"}})
	return ch, db
}

func subscribeRecordID(bus *event.EventBus, kind string) (<-chan string, func()) {
	ch := make(chan string, 1)
	cancel := bus.Subscribe(kind, func(_ context.Context, ev event.Event) error {
		if d, ok := ev.Data.(map[string]any); ok {
			if m, _ := d[eventKeyRecord].(map[string]any); m != nil {
				ch <- m["id"].(string)
			}
		}
		return nil
	})
	return ch, cancel
}

func expectEventID(t *testing.T, ch <-chan string, want, name string) {
	t.Helper()
	select {
	case id := <-ch:
		if id != want {
			t.Fatalf("%s carried id %q, want %q", name, id, want)
		}
	case <-time.After(time.Second):
		t.Fatalf("%s event not emitted", name)
	}
}

func TestRestoreDenialWrapsErrForbidden(t *testing.T) {
	ctx := access.WithRoles(access.WithPolicy(ctxWithUser("alice"), access.NewRolePolicy()), []string{"member"})

	restore, db := setupSoftDeleteWorld(t)
	restore.Entity.Config.Exposure = &entity.ExposureConfig{Access: entity.AccessControl{Update: "invoices:write"}}
	seedInvoice(t, db, "locked", "alice", trashedTS)
	w2WantErrIs(t, restore.RestoreOne(ctx, "locked"), ErrForbidden, "denied restore")
	assertStillTrashed(t, db, "invoices", "locked")

	purge, pdb := setupSoftDeleteWorld(t)
	purge.Entity.Config.Exposure = &entity.ExposureConfig{Access: entity.AccessControl{Delete: "invoices:delete"}}
	seedInvoice(t, pdb, "gone", "alice", trashedTS)
	w2WantErrIs(t, purge.PurgeOne(ctx, "gone"), ErrForbidden, "denied purge")
	w2RowCount(t, pdb, "invoices", "id = 'gone'", 1)
}

func TestCrossOwnerReadCannotRestoreForeign(t *testing.T) {
	ch, db := setupSoftDeleteWorld(t)
	ch.Entity.Config.Scope.CrossOwnerRead = "invoices:read:all"
	seedInvoice(t, db, "a1", "alice", trashedTS)
	seedInvoice(t, db, "a2", "alice", nil)
	hookRan := false
	ch.Hooks.RegisterHook(hook.BeforeUpdate, func(_ context.Context, _ any) error { hookRan = true; return nil })
	ctx := withPermission(ctxWithUser("bob"), "invoices:read:all")

	row, err := ch.GetOne(ctx, "a2", nil)
	mustNoErr(t, err)
	if row["user_id"] != "alice" {
		t.Fatalf("control read %v, want alice's row", row)
	}
	w2WantErrIs(t, ch.RestoreOne(ctx, "a1"), errNotFound, "SECURITY: cross-owner read restore foreign")
	if hookRan {
		t.Fatal("SECURITY: update hooks ran for a foreign trashed row")
	}
	assertStillTrashed(t, db, "invoices", "a1")
}

func TestCrossOwnerReadCannotPurgeForeign(t *testing.T) {
	ch, db := setupSoftDeleteWorld(t)
	ch.Entity.Config.Scope.CrossOwnerRead = "invoices:read:all"
	seedInvoice(t, db, "a1", "alice", trashedTS)
	ctx := withPermission(ctxWithUser("bob"), "invoices:read:all")
	w2WantErrIs(t, ch.PurgeOne(ctx, "a1"), errNotFound, "SECURITY: cross-owner read purge foreign")
	w2RowCount(t, db, "invoices", "id = 'a1'", 1)
}

func TestRestoreOneClearsDeletedAt(t *testing.T) {
	ch, db := setupSoftDeleteWorld(t)
	seedInvoice(t, db, "a1", "alice", trashedTS)
	mustNoErr(t, ch.RestoreOne(ctxWithUser("alice"), "a1"))
	if !rowDeletedAt(t, db, "invoices", "a1") {
		t.Fatal("deleted_at not cleared")
	}
	rows, err := ch.ListAll(ctxWithUser("alice"), ListOptions{})
	mustNoErr(t, err)
	if len(rows) != 1 || rows[0]["id"] != "a1" {
		t.Fatalf("restored row not listed: %v", rows)
	}
}

func TestRestoreOneOwnerIsolation(t *testing.T) {
	ch, db := setupSoftDeleteWorld(t)
	seedInvoice(t, db, "a1", "alice", trashedTS)
	w2WantErrIs(t, ch.RestoreOne(ctxWithUser("bob"), "a1"), errNotFound, "SECURITY: bob restoring alice's row")
	assertStillTrashed(t, db, "invoices", "a1")
}

func TestRestoreOneTenantIsolation(t *testing.T) {
	ch, db := setupTenantSoftDelete(t, "tdocs")
	w2WantErrIs(t, ch.RestoreOne(tenant.SetTenantID(context.Background(), "t1"), "t2row"), errNotFound, "SECURITY: cross-tenant restore")
	assertStillTrashed(t, db, "tdocs", "t2row")
}

func TestRestoreOneNotDeletedRefused(t *testing.T) {
	ch, db := setupSoftDeleteWorld(t)
	seedInvoice(t, db, "live", "alice", nil)
	w2WantErrIs(t, ch.RestoreOne(ctxWithUser("alice"), "live"), ErrNotSoftDeleted, "restoring live row")
}

func TestRestoreOneUnknownIdNotFound(t *testing.T) {
	ch, _ := setupSoftDeleteWorld(t)
	w2WantErrIs(t, ch.RestoreOne(ctxWithUser("alice"), "nope"), errNotFound, "unknown id")
}

func TestRestoreOneRefusesWithoutSoftDelete(t *testing.T) {
	ch, _ := setupOwnerScopedHandler(t)
	w2WantErrIs(t, ch.RestoreOne(ctxWithUser("alice"), "log-a1"), ErrNoSoftDelete, "restore without soft delete")
	w2WantErrIs(t, ch.PurgeOne(ctxWithUser("alice"), "log-a1"), ErrNoSoftDelete, "purge without soft delete")
}

func TestRestoreOneDeciderDeny(t *testing.T) {
	ch, db := setupSoftDeleteWorld(t)
	ch.Entity.Config.Exposure = &entity.ExposureConfig{Access: entity.AccessControl{Update: "invoices:write"}}
	seedInvoice(t, db, "locked", "alice", trashedTS)
	ctx := access.WithDecider(withPermission(ctxWithUser("alice"), "invoices:write"),
		func(_ context.Context, _ []string, _ access.Permission, ref access.Ref) access.Decision {
			if ref.ID == "locked" {
				return access.DecisionDeny
			}
			return access.DecisionAbstain
		})
	mustErr(t, ch.RestoreOne(ctx, "locked"))
	assertStillTrashed(t, db, "invoices", "locked")
	seedInvoice(t, db, "free", "alice", trashedTS)
	mustNoErr(t, ch.RestoreOne(ctx, "free"))
}

func TestRestoreOneHooksAuditOpAndEvent(t *testing.T) {
	ch, db := setupSoftDeleteWorld(t)
	seedInvoice(t, db, "a1", "alice", trashedTS)
	ch.Events = event.NewEventBus()
	var before, after, auditOp, preImageDeleted bool
	ch.Hooks.RegisterHook(hook.BeforeUpdate, func(_ context.Context, _ any) error { before = true; return nil })
	ch.Hooks.RegisterHook(hook.AfterUpdate, func(ctx context.Context, _ any) error {
		after = true
		auditOp = AuditOperationFor(ctx, "invoices", "a1") == "restore"
		pre := AuditPreImageFromContext(ctx)
		preImageDeleted = pre != nil && pre["deleted_at"] != nil
		return nil
	})
	updated, cancel := subscribeRecordID(ch.Events, event.EntityUpdated)
	defer cancel()
	mustNoErr(t, ch.RestoreOne(ctxWithUser("alice"), "a1"))
	if !before || !after || !auditOp || !preImageDeleted {
		t.Fatalf("restore hooks/audit failed: before=%v after=%v auditOp=%v preImageDeleted=%v", before, after, auditOp, preImageDeleted)
	}
	expectEventID(t, updated, "a1", "entity.updated")
}

func TestPurgeOneRefusesLiveRow(t *testing.T) {
	ch, db := setupSoftDeleteWorld(t)
	seedInvoice(t, db, "live", "alice", nil)
	w2WantErrIs(t, ch.PurgeOne(ctxWithUser("alice"), "live"), ErrNotSoftDeleted, "purging live row")
	w2RowCount(t, db, "invoices", "id = 'live'", 1)
}

func TestPurgeOneRemovesTrashedRow(t *testing.T) {
	ch, db := setupSoftDeleteWorld(t)
	seedInvoice(t, db, "gone", "alice", trashedTS)
	mustNoErr(t, ch.PurgeOne(ctxWithUser("alice"), "gone"))
	w2RowCount(t, db, "invoices", "id = 'gone'", 0)
}

func TestPurgeOneOwnerIsolation(t *testing.T) {
	ch, db := setupSoftDeleteWorld(t)
	seedInvoice(t, db, "a1", "alice", trashedTS)
	w2WantErrIs(t, ch.PurgeOne(ctxWithUser("bob"), "a1"), errNotFound, "SECURITY: bob purging alice's row")
	w2RowCount(t, db, "invoices", "id = 'a1'", 1)
}

func TestPurgeOneTenantIsolation(t *testing.T) {
	ch, db := setupTenantSoftDelete(t, "tdocs2")
	w2WantErrIs(t, ch.PurgeOne(tenant.SetTenantID(context.Background(), "t1"), "t2row"), errNotFound, "SECURITY: cross-tenant purge")
	w2RowCount(t, db, "tdocs2", "", 1)
}

func TestPurgeOneDeciderDeny(t *testing.T) {
	ch, db := setupSoftDeleteWorld(t)
	ch.Entity.Config.Exposure = &entity.ExposureConfig{Access: entity.AccessControl{Delete: "invoices:delete"}}
	seedInvoice(t, db, "locked", "alice", trashedTS)
	ctx := access.WithDecider(withPermission(ctxWithUser("alice"), "invoices:delete"),
		func(_ context.Context, _ []string, _ access.Permission, _ access.Ref) access.Decision {
			return access.DecisionDeny
		})
	mustErr(t, ch.PurgeOne(ctx, "locked"))
	w2RowCount(t, db, "invoices", "id = 'locked'", 1)
}

func TestPurgeOneHooksAuditOpAndEvent(t *testing.T) {
	ch, db := setupSoftDeleteWorld(t)
	seedInvoice(t, db, "gone", "alice", trashedTS)
	ch.Events = event.NewEventBus()
	var before, after, auditOp bool
	ch.Hooks.RegisterHook(hook.BeforeDelete, func(_ context.Context, _ any) error { before = true; return nil })
	ch.Hooks.RegisterHook(hook.AfterDelete, func(ctx context.Context, _ any) error {
		after = true
		auditOp = AuditOperationFor(ctx, "invoices", "gone") == "purge"
		return nil
	})
	deleted, cancel := subscribeRecordID(ch.Events, event.EntityDeleted)
	defer cancel()
	mustNoErr(t, ch.PurgeOne(ctxWithUser("alice"), "gone"))
	if !before || !after || !auditOp {
		t.Fatalf("purge hooks/audit failed: before=%v after=%v auditOp=%v", before, after, auditOp)
	}
	expectEventID(t, deleted, "gone", "entity.deleted")
}

func TestPurgeOneResultInvisible(t *testing.T) {
	ch, db := setupSoftDeleteWorld(t)
	seedInvoice(t, db, "gone", "alice", trashedTS)
	mustNoErr(t, ch.PurgeOne(ctxWithUser("alice"), "gone"))
	w2RowCount(t, db, "invoices", "", 0)
}

func TestRestoreOneWithTimestamps(t *testing.T) {
	db := openTestDB(t, `CREATE TABLE notes (id TEXT PRIMARY KEY, title TEXT, created_at TEXT, updated_at TEXT, deleted_at TEXT)`,
		`INSERT INTO notes (id, title, deleted_at) VALUES ('n1', 'x', '2026-01-01T00:00:00Z')`)
	ent := entity.Define("notes", entity.EntityConfig{
		Name: "notes", Table: "notes", Scope: &entity.ScopeConfig{SoftDelete: true}, Fields: []schema.Field{strField("title")},
	})
	ent.SetDB(db)
	mustNoErr(t, NewCrudHandler(ent, db).WithJSONCase(CaseSnake).RestoreOne(context.Background(), "n1"))
	if !rowDeletedAt(t, db, "notes", "n1") {
		t.Fatal("deleted_at not cleared")
	}
	var updated sql.NullString
	mustNoErr(t, db.QueryRow(`SELECT updated_at FROM notes WHERE id = 'n1'`).Scan(&updated))
	if !updated.Valid {
		t.Fatal("updated_at not set on restore")
	}
}

func TestSoftDelete_PublicListDoesNotExposeDeletedRecords(t *testing.T) {
	ch, _ := setupSoftDeletePublicAnnouncements(t)
	rec := doHTTP(t, ch.List(), http.MethodGet, "/announcements?trashed=true", nil)
	wantStatus(t, rec, http.StatusOK)
	assertBodyNotContains(t, rec, "deleted announcement", "softdelete", "anonymous caller retrieved deleted rows via ?trashed=true")
	if resp := decodeListResponse(t, rec.Body.String()); resp.Total != 0 {
		t.Fatalf("SECURITY: [softdelete] trashed=true public list returned total=%d", resp.Total)
	}
}

func TestSoftDelete_PublicGetWithTrashedReturnsNotFound(t *testing.T) {
	ch, _ := setupSoftDeletePublicAnnouncements(t)
	rec := doHTTP(t, ch.Get(), http.MethodGet, "/announcements/ann-1?trashed=true", nil, withPathID("ann-1"))
	assertStatus(t, rec, http.StatusNotFound, "softdelete", "anonymous caller fetched soft-deleted public record via GET ?trashed=true")
	assertBodyNotContains(t, rec, "deleted announcement", "softdelete", "anonymous caller fetched soft-deleted public record")
}

func TestSoftDelete_PublicPagedListDoesNotExposeDeletedRecords(t *testing.T) {
	for _, tc := range []struct{ name, path, attack string }{
		{"stream", "/announcements?trashed=true&stream=true&limit=100000", "stream=true bypassed soft-delete visibility controls"},
		{"cursor", "/announcements?trashed=true&cursor=", "anonymous caller paged through deleted rows via ?trashed=true"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ch, _ := setupSoftDeletePublicAnnouncements(t)
			rec := doHTTP(t, ch.List(), http.MethodGet, tc.path, nil)
			wantStatus(t, rec, http.StatusOK)
			assertBodyNotContains(t, rec, "deleted announcement", "softdelete", tc.attack)
		})
	}
}

func TestSoftDelete_IncludeHidesDeletedRelatedRows(t *testing.T) {
	postCfg := entity.EntityConfig{
		Name: "posts", Table: "posts", Fields: []schema.Field{strField("title")},
		Relations: []entity.Relation{entity.HasMany("comments", "comments", "post_id")},
	}.WithTimestamps(false)
	commentCfg := scopedEntity("comments", "", false, true, strField("post_id", true), strField("body"))
	handlers, _, db := newGraphHandlers(t, []entity.EntityConfig{postCfg, commentCfg},
		`CREATE TABLE posts (id TEXT PRIMARY KEY, title TEXT)`,
		`CREATE TABLE comments (id TEXT PRIMARY KEY, post_id TEXT NOT NULL, body TEXT, deleted_at TEXT)`)
	seedRows(t, db, "posts", []map[string]any{{"id": "p1", "title": "post"}})
	seedRows(t, db, "comments", []map[string]any{
		{"id": "c-live", "post_id": "p1", "body": "live comment", "deleted_at": nil},
		{"id": "c-dead", "post_id": "p1", "body": "deleted comment", "deleted_at": "2024-01-01T00:00:00Z"},
	})
	rr := doHTTP(t, handlers["posts"].List(), http.MethodGet, "/posts?include=comments", nil, asUser("u1"))
	wantStatus(t, rr, http.StatusOK)
	assertBodyNotContains(t, rr, "deleted comment", "softdelete", "include=comments leaked a soft-deleted related row")
	if !strings.Contains(rr.Body.String(), "live comment") {
		t.Errorf("include dropped live comment: %s", rr.Body.String())
	}
}

func TestSoftDelete_UnauthenticatedTrashedListRejected(t *testing.T) {
	ch, db := setupSoftDeleteTasks(t)
	seedRows(t, db, "tasks", []map[string]any{{"id": "task-1", "user_id": "alice", "title": "deleted task", "deleted_at": "2024-01-01T00:00:00Z"}})
	rr := doHTTP(t, ch.List(), http.MethodGet, "/tasks?trashed=true", nil)
	assertStatus(t, rr, http.StatusUnauthorized, "softdelete", "anonymous user accesses trashed records via ?trashed=true")
	assertBodyNotContains(t, rr, "deleted task", "softdelete", "trashed records leaked to unauthenticated user")
}

func TestSoftDelete_CrossUserTrashedAccessRejected(t *testing.T) {
	ch, db := setupSoftDeleteTasks(t)
	seedRows(t, db, "tasks", []map[string]any{
		{"id": "task-bob", "user_id": "bob", "title": "bob's deleted secret", "deleted_at": "2024-01-01T00:00:00Z"},
		{"id": "task-alice", "user_id": "alice", "title": "alice's active task", "deleted_at": ""},
	})
	rr := doHTTP(t, ch.List(), http.MethodGet, "/tasks?trashed=true", nil, asUser("alice"))
	assertBodyNotContains(t, rr, "bob's deleted secret", "softdelete", "cross-user access to trashed records via ?trashed=true")
}

func TestSoftDelete_ForceDeleteScopedToOwner(t *testing.T) {
	ch, db := setupSoftDeleteTasks(t)
	seedRows(t, db, "tasks", []map[string]any{{"id": "task-bob", "user_id": "bob", "title": "bob data", "deleted_at": "2024-01-01T00:00:00Z"}})
	rr := doHTTP(t, ch.Delete(), http.MethodDelete, "/tasks/task-bob?force=true", nil, asUser("alice"), withPathID("task-bob"))
	assertStatus(t, rr, http.StatusNotFound, "softdelete", "cross-user force-delete of soft-deleted record")
	w2RowCount(t, db, "tasks", "id = 'task-bob'", 1)
}

func TestSoftDeleteStoresCanonicalTimestampLayout(t *testing.T) {
	db := openTestDB(t, `CREATE TABLE docs (id TEXT PRIMARY KEY, title TEXT, deleted_at TIMESTAMP); INSERT INTO docs (id, title) VALUES ('d1', 'One'), ('d2', 'Two')`)
	ent := entity.Define("docs", entity.EntityConfig{
		Table: "docs", Scope: &entity.ScopeConfig{SoftDelete: true},
		Fields: []schema.Field{strField("id"), strField("title"), {Name: "deleted_at", Type: schema.Timestamp}},
	}.WithTimestamps(false))
	ch := NewCrudHandler(ent, db)
	mustNoErr(t, ch.doDelete(context.Background(), httptest.NewRequest("DELETE", "/docs/d1", nil), "d1"))
	type docRow struct {
		ID string `json:"id"`
	}
	if n, err := NewTypedQuery[docRow](ch).Where(entity.NewStringColumn("id").Eq("d2")).DeleteAll(context.Background()); err != nil || n != 1 {
		t.Fatalf("DeleteAll = (%d, %v), want (1, nil)", n, err)
	}
	for _, id := range []string{"d1", "d2"} {
		var raw string
		mustNoErr(t, db.QueryRow(`SELECT deleted_at || '' FROM docs WHERE id = ?`, id).Scan(&raw))
		if parsed, err := time.Parse(schema.TimestampLayout, raw); err != nil || schema.FormatTimestamp(parsed) != raw {
			t.Errorf("%s deleted_at = %q, want canonical UTC TimestampLayout (%s): %v", id, raw, schema.TimestampLayout, err)
		}
	}
}
