package crud

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/internal/ownertest"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
	"github.com/DonaldMurillo/gofastr/framework/owner"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
)

type testUser struct{ id string }

func (u *testUser) GetID() string { return u.id }

func withTestUser(r *http.Request, id string) *http.Request {
	return r.WithContext(handler.SetUser(r.Context(), &testUser{id: id}))
}

func ctxWithUser(uid string) context.Context {
	return handler.SetUser(context.Background(), &testUser{id: uid})
}

func signedIn(id string) context.Context {
	return handler.SetUser(context.Background(), &testUser{id: id})
}

var installOwnerExtractor = ownertest.Install[*testUser]

func setupOwnerScopedHandler(t *testing.T) (*CrudHandler, *sql.DB) {
	t.Helper()
	db := openTestDB(t, `CREATE TABLE logs (id TEXT PRIMARY KEY, user_id TEXT NOT NULL, notes TEXT)`)
	ent := entity.Define("logs", makeEntityConfig("logs", "logs", "user_id", []schema.Field{strField("user_id", true), strField("notes")}))
	ent.SetDB(db)
	return NewCrudHandler(ent, db).WithJSONCase(CaseSnake), db
}

func seedRow(t *testing.T, db *sql.DB, id, userID, notes string) {
	t.Helper()
	mustExec(t, db, `INSERT INTO logs (id, user_id, notes) VALUES (?, ?, ?)`, id, userID, notes)
}

func setupCrossOwnerReadHandler(t *testing.T) (*CrudHandler, *sql.DB) {
	t.Helper()
	cfg := makeEntityConfig("ctickets", "ctickets", "user_id", []schema.Field{strField("user_id"), strField("subject")},
		func(c *entity.EntityConfig) { c.Scope.CrossOwnerRead = "tickets:read:all" })
	ch, db := newTestHandler(t, cfg, `CREATE TABLE ctickets (id TEXT PRIMARY KEY, user_id TEXT, subject TEXT)`)
	seedRows(t, db, "ctickets", []map[string]any{
		{"id": "t-a", "user_id": "alice", "subject": "Alpha"},
		{"id": "t-b", "user_id": "bob", "subject": "Beta"},
	})
	return ch, db
}

func ctxWithGrant(ctx context.Context, perm string) context.Context {
	policy := access.NewRolePolicy()
	policy.Grant("staff", access.Permission(perm))
	return access.WithRoles(access.WithPolicy(ctx, policy), []string{"staff"})
}

func reqWithGrant(r *http.Request, uid, perm string) *http.Request {
	r = withTestUser(r, uid)
	return r.WithContext(ctxWithGrant(r.Context(), perm))
}

func reqWithRolesOnly(r *http.Request, uid string) *http.Request {
	r = withTestUser(r, uid)
	ctx := access.WithRoles(access.WithPolicy(r.Context(), access.NewRolePolicy()), []string{"staff"})
	return r.WithContext(ctx)
}

func tenantItemsConfig() entity.EntityConfig {
	return scopedEntity("items", "", true, false, strField("tenant_id"), strField("name"))
}

const tenantItemsDDL = `CREATE TABLE items (id TEXT PRIMARY KEY, tenant_id TEXT, name TEXT)`

func w2QueryStr(t testing.TB, db *sql.DB, q string, args ...any) string {
	t.Helper()
	var s string
	mustNoErr(t, db.QueryRow(q, args...).Scan(&s))
	return s
}

func w2ContainsAll(t testing.TB, body string, want ...string) {
	t.Helper()
	for _, s := range want {
		if !strings.Contains(body, s) {
			t.Fatalf("body missing %q: %s", s, body)
		}
	}
}

func setupTenantOwnerItems(t *testing.T) (*CrudHandler, *sql.DB) {
	t.Helper()
	cfg := scopedEntity("items", "user_id", true, false, strField("tenant_id"), strField("name"))
	cfg.Fields = []schema.Field{strField("tenant_id"), strField("user_id", true), strField("name")}
	return newTestHandler(t, cfg, `CREATE TABLE items (id TEXT PRIMARY KEY, tenant_id TEXT, user_id TEXT, name TEXT)`)
}

func setupSeededTenantItems(t *testing.T, rows ...map[string]any) (*CrudHandler, *sql.DB) {
	t.Helper()
	ch, db := newTestHandler(t, tenantItemsConfig(), tenantItemsDDL)
	seedRows(t, db, "items", rows)
	return ch, db
}

func assertCrossOwnerHTTPNotGranted(t *testing.T, ch *CrudHandler, uid, route string, spoofHeaders [][2]string, queryRoute, ownID, foreignID, foreignLabel string) {
	t.Helper()
	opts := []reqOpt{asUser(uid)}
	for _, h := range spoofHeaders {
		opts = append(opts, withHeader(h[0], h[1]))
	}
	rec := doHTTP(t, ch.List(), http.MethodGet, route, nil, opts...)
	wantStatus(t, rec, http.StatusOK)
	body := rec.Body.String()
	if strings.Contains(body, foreignID) || strings.Contains(body, foreignLabel) {
		t.Fatalf("spoofed grant leaked foreign row: %s", body)
	}
	if !strings.Contains(body, ownID) {
		t.Fatalf("HTTP List() missing owner row: %s", body)
	}
	rec2 := doHTTP(t, ch.List(), http.MethodGet, queryRoute, nil, asUser(uid))
	wantStatus(t, rec2, http.StatusBadRequest)
	if b := rec2.Body.String(); strings.Contains(b, foreignID) || strings.Contains(b, foreignLabel) {
		t.Fatalf("rejected request leaked foreign row: %s", b)
	}
}

func TestCrossOwnerReadHTTPCannotSpoof(t *testing.T) {
	installOwnerExtractor(t)
	ch, _ := setupCrossOwnerReadHandler(t)
	assertCrossOwnerHTTPNotGranted(t, ch, "alice", "/api/ctickets",
		[][2]string{{"X-Cross-Owner-Read", "tickets:read:all"}, {"X-Role", "staff"}},
		"/api/ctickets?cross_owner_read=tickets:read:all&role=staff", "t-a", "t-b", "Beta")
}

func TestCrossOwnerReadNoPolicyFailsClosed(t *testing.T) {
	installOwnerExtractor(t)
	ch, _ := setupCrossOwnerReadHandler(t)

	rec := httptest.NewRecorder()
	ch.List()(rec, reqWithRolesOnly(httptest.NewRequest(http.MethodGet, "/api/ctickets", nil), "alice"))
	wantStatus(t, rec, http.StatusOK)
	assertBodyNotContains(t, rec, "Beta", "cross-owner-read", "ungranted role leaked bob's row")

	rec2 := doHTTP(t, ch.List(), http.MethodGet, "/api/ctickets", nil, asUser("alice"),
		withCtx(func(ctx context.Context) context.Context { return access.WithPolicy(ctx, access.NewRolePolicy()) }))
	assertBodyNotContains(t, rec2, "Beta", "cross-owner-read", "policy-without-roles leaked bob's row")
}

func checkCrossOwnerReadHTTP(t *testing.T, ch *CrudHandler, grant reqOpt) {
	t.Helper()
	rec := doHTTP(t, ch.List(), http.MethodGet, "/api/ctickets", nil, grant)
	wantStatus(t, rec, http.StatusOK)
	if lr := decodeListResponse(t, rec.Body.String()); len(lr.Data) != 2 || lr.Total != 2 {
		t.Fatalf("granted List len=%d total=%d, want 2/2", len(lr.Data), lr.Total)
	}
	wantStatus(t, doHTTP(t, ch.Get(), http.MethodGet, "/api/ctickets/t-b", nil, grant, withPathID("t-b")), http.StatusOK)

	recCur := doHTTP(t, ch.List(), http.MethodGet, "/api/ctickets?cursor=&limit=10", nil, grant)
	wantStatus(t, recCur, http.StatusOK)
	w2ContainsAll(t, recCur.Body.String(), "cursor", "t-a", "t-b")

	recStream := doHTTP(t, ch.List(), http.MethodGet, "/api/ctickets?stream=true&limit=10", nil, grant)
	wantStatus(t, recStream, http.StatusOK)
	w2ContainsAll(t, recStream.Body.String(), "t-a", "t-b")
}

func TestCrossOwnerReadGrantSpansOwners(t *testing.T) {
	installOwnerExtractor(t)
	ch, _ := setupCrossOwnerReadHandler(t)
	grant := func(r *http.Request) { *r = *reqWithGrant(r, "alice", "tickets:read:all") }
	checkCrossOwnerReadHTTP(t, ch, grant)

	ctx := ctxWithGrant(signedIn("alice"), "tickets:read:all")
	rows, err := ch.ListAll(ctx, ListOptions{})
	mustNoErr(t, err)
	if len(rows) != 2 {
		t.Fatalf("granted ListAll = %d rows, want 2", len(rows))
	}
	n, err := ch.CountAll(ctx, ListOptions{})
	mustNoErr(t, err)
	if n != 2 {
		t.Fatalf("granted CountAll = %d, want 2", n)
	}
	row, err := ch.GetOne(ctx, "t-b", nil)
	mustNoErr(t, err)
	if row["subject"] != "Beta" {
		t.Fatalf("granted GetOne subject=%v, want Beta", row["subject"])
	}
}

func TestCrossOwnerReadWildcardOptInOnly(t *testing.T) {
	installOwnerExtractor(t)
	chOptedIn, _ := setupCrossOwnerReadHandler(t)
	chSib, db2 := newTestHandler(t, scopedEntity("snote", "user_id", false, false, strField("body")),
		`CREATE TABLE snote (id TEXT PRIMARY KEY, user_id TEXT, body TEXT)`)
	seedRows(t, db2, "snote", []map[string]any{
		{"id": "s-a", "user_id": "alice", "body": "SA"},
		{"id": "s-b", "user_id": "bob", "body": "SB"},
	})
	policy := access.NewRolePolicy()
	policy.Grant("admin", access.Wildcard)
	ctx := access.WithRoles(access.WithPolicy(signedIn("alice"), policy), []string{"admin"})

	rows, err := chOptedIn.ListAll(ctx, ListOptions{})
	mustNoErr(t, err)
	if len(rows) != 2 {
		t.Fatalf("opted-in wildcard ListAll = %d rows, want 2", len(rows))
	}
	rowsSib, err := chSib.ListAll(ctx, ListOptions{})
	mustNoErr(t, err)
	if len(rowsSib) != 1 {
		t.Fatalf("sibling wildcard ListAll = %d rows, want 1", len(rowsSib))
	}
}

func TestCrossOwnerReadWritesStayScoped(t *testing.T) {
	installOwnerExtractor(t)
	ch, _ := setupCrossOwnerReadHandler(t)
	grant := func(r *http.Request) { *r = *reqWithGrant(r, "alice", "tickets:read:all") }

	wantStatus(t, doHTTP(t, ch.Update(), http.MethodPut, "/api/ctickets/t-b", `{"subject":"pwned"}`, grant, withPathID("t-b")), http.StatusNotFound)
	wantStatus(t, doHTTP(t, ch.Delete(), http.MethodDelete, "/api/ctickets/t-b", nil, grant, withPathID("t-b")), http.StatusNotFound)

	recCreate := doHTTP(t, ch.Create(), http.MethodPost, "/api/ctickets", `{"subject":"new"}`, grant)
	if recCreate.Code != http.StatusCreated && recCreate.Code != http.StatusOK {
		t.Fatalf("Create status=%d body=%s", recCreate.Code, recCreate.Body.String())
	}
	if created := decodeSingleResponse(t, recCreate.Body.Bytes()); created["user_id"] != "alice" {
		t.Fatalf("Create stamped user_id=%v, want alice", created["user_id"])
	}
}

func TestCrossOwnerReadTenantScopeHolds(t *testing.T) {
	installOwnerExtractor(t)
	cfg := scopedEntity("cdocs", "user_id", true, false, strField("body"), strField("tenant_id"))
	cfg.Scope.CrossOwnerRead = "docs:read:all"
	ch, db := newTestHandler(t, cfg, `CREATE TABLE cdocs (id TEXT PRIMARY KEY, user_id TEXT, body TEXT, tenant_id TEXT)`)
	seedRows(t, db, "cdocs", []map[string]any{
		{"id": "d-a1", "user_id": "alice", "body": "A1", "tenant_id": "ta"},
		{"id": "d-b1", "user_id": "bob", "body": "B1", "tenant_id": "ta"},
		{"id": "d-a2", "user_id": "alice", "body": "A2", "tenant_id": "tb"},
	})
	ctx := tenant.SetTenantID(ctxWithGrant(signedIn("alice"), "docs:read:all"), "ta")
	rows, err := ch.ListAll(ctx, ListOptions{})
	mustNoErr(t, err)
	if len(rows) != 2 {
		t.Fatalf("granted tenant-A ListAll = %d rows, want 2", len(rows))
	}
	for _, r := range rows {
		if r["tenant_id"] == "tb" {
			t.Fatalf("tenant-B row leaked into tenant-A scope: %+v", r)
		}
	}
}

func TestCrossOwnerReadAnonymousStill401(t *testing.T) {
	installOwnerExtractor(t)
	ch, _ := setupCrossOwnerReadHandler(t)
	rec := doHTTP(t, ch.List(), http.MethodGet, "/api/ctickets", nil,
		withCtx(func(ctx context.Context) context.Context { return ctxWithGrant(ctx, "tickets:read:all") }))
	wantStatus(t, rec, http.StatusUnauthorized)
}

func TestDefineCrossOwnerReadRequiresOwnerField(t *testing.T) {
	defer func() {
		r := recover()
		msg, ok := r.(string)
		if r == nil || !ok || !strings.Contains(msg, "CrossOwnerRead") || !strings.Contains(msg, "OwnerField") {
			t.Fatalf("expected CrossOwnerRead/OwnerField panic, got: %v", r)
		}
	}()
	entity.Define("bad", entity.EntityConfig{
		Fields: []schema.Field{strField("n")},
		Scope:  &entity.ScopeConfig{CrossOwnerRead: "x:read:all"},
	}.WithTimestamps(false))
}

func TestCrossOwner_ListSpansOwners(t *testing.T) {
	installOwnerExtractor(t)
	ch, _ := setupOwnerReadInProcHandler(t)
	ctx := signedIn("alice")
	scoped, err := ch.ListAll(ctx, ListOptions{})
	mustNoErr(t, err)
	if len(scoped) != 1 {
		t.Fatalf("default ListAll = %d, want 1", len(scoped))
	}
	all, err := ch.ListAll(owner.AllowCrossOwner(ctx), ListOptions{})
	mustNoErr(t, err)
	if len(all) != 2 {
		t.Fatalf("cross-owner ListAll = %d, want 2", len(all))
	}
}

func TestCrossOwner_CountSpansOwners(t *testing.T) {
	installOwnerExtractor(t)
	ch, _ := setupOwnerReadInProcHandler(t)
	ctx := signedIn("alice")
	scoped, err := ch.CountAll(ctx, ListOptions{})
	mustNoErr(t, err)
	if scoped != 1 {
		t.Fatalf("default CountAll = %d, want 1", scoped)
	}
	all, err := ch.CountAll(owner.AllowCrossOwner(ctx), ListOptions{})
	mustNoErr(t, err)
	if all != 2 {
		t.Fatalf("cross-owner CountAll = %d, want 2", all)
	}
}

func TestCrossOwner_GetOtherOwnersRow(t *testing.T) {
	installOwnerExtractor(t)
	ch, _ := setupOwnerReadInProcHandler(t)
	ctx := signedIn("alice")
	_, err := ch.GetOne(ctx, "note-b", nil)
	w2WantErrIs(t, err, errNotFound, "scoped GetOne of foreign row")
	row, err := ch.GetOne(owner.AllowCrossOwner(ctx), "note-b", nil)
	mustNoErr(t, err)
	if row["title"] != "Beta" {
		t.Fatalf("cross-owner GetOne title=%v, want Beta", row["title"])
	}
}

func TestCrossOwner_AnonymousStillAllowed(t *testing.T) {
	installOwnerExtractor(t)
	ch, _ := setupOwnerReadInProcHandler(t)
	rows, err := ch.ListAll(owner.AllowCrossOwner(context.Background()), ListOptions{})
	mustNoErr(t, err)
	if len(rows) != 2 {
		t.Fatalf("cross-owner anonymous ListAll = %d, want 2", len(rows))
	}
}

func TestCrossOwner_HTTPCannotBypass(t *testing.T) {
	installOwnerExtractor(t)
	ch, _ := setupOwnerReadInProcHandler(t)
	assertCrossOwnerHTTPNotGranted(t, ch, "alice", "/api/onotes",
		[][2]string{{"X-Cross-Owner", "true"}, {"X-All-Owners", "true"}},
		"/api/onotes?all_owners=true&cross_owner=1", "note-a", "note-b", "Beta")
}

func TestCrudAPI_GetOneScopesByOwner(t *testing.T) {
	installOwnerExtractor(t)
	ch, db := setupOwnerScopedHandler(t)
	seedRow(t, db, "log-a1", "alice", "alice secret")
	seedRow(t, db, "log-b1", "bob", "bob secret")
	got, err := ch.GetOne(ctxWithUser("bob"), "log-a1", nil)
	if err == nil {
		t.Fatalf("PROGRAMMATIC BYPASS: bob.GetOne returned alice's row: %+v", got)
	}
	w2WantErrIs(t, err, errNotFound, "cross-user GetOne")
}

func TestCrudAPI_ListAllScopesByOwner(t *testing.T) {
	installOwnerExtractor(t)
	ch, db := setupOwnerScopedHandler(t)
	seedRow(t, db, "log-a1", "alice", "alice row")
	seedRow(t, db, "log-b1", "bob", "bob row")
	rows, err := ch.ListAll(ctxWithUser("alice"), ListOptions{})
	mustNoErr(t, err)
	if len(rows) != 1 || rows[0]["user_id"] != "alice" {
		t.Fatalf("ListAll leaked rows: %+v", rows)
	}
}

func TestCrudAPI_CountAllScopesByOwner(t *testing.T) {
	installOwnerExtractor(t)
	ch, db := setupOwnerScopedHandler(t)
	seedRow(t, db, "log-a1", "alice", "x")
	seedRow(t, db, "log-a2", "alice", "y")
	seedRow(t, db, "log-b1", "bob", "z")
	n, err := ch.CountAll(ctxWithUser("alice"), ListOptions{})
	mustNoErr(t, err)
	if n != 2 {
		t.Errorf("CountAll = %d, want 2", n)
	}
}

func TestUpdate_OwnerIDTamperRejected(t *testing.T) {
	t.Parallel()
	cfg := makeEntityConfig("notes", "notes", "user_id", []schema.Field{strField("user_id", true), strField("title")})
	ch, db := newTestHandler(t, cfg, `CREATE TABLE notes (id TEXT PRIMARY KEY, user_id TEXT NOT NULL, title TEXT)`)
	seedRows(t, db, "notes", []map[string]any{{"id": "n1", "user_id": "alice", "title": "alice note"}})
	rr := doHTTP(t, ch.Update(), http.MethodPut, "/notes/n1", `{"user_id":"bob","title":"updated"}`, asUser("alice"), withPathID("n1"))
	if rr.Code != http.StatusOK && rr.Code != http.StatusNoContent {
		t.Fatalf("update failed: %d %s", rr.Code, rr.Body.String())
	}
	if stored := w2QueryStr(t, db, "SELECT user_id FROM notes WHERE id = ?", "n1"); stored != "alice" {
		t.Errorf("SECURITY: [crud-owner-tamper] owner_id changed from alice to %q", stored)
	}
}

func TestUpdate_InternalErrorNotLeaked(t *testing.T) {
	t.Parallel()
	cfg := makeEntityConfig("things", "things", "user_id", []schema.Field{strField("user_id", true), strField("title")})
	ch, _ := newTestHandler(t, cfg, `CREATE TABLE things_real (id TEXT PRIMARY KEY)`)
	rr := doHTTP(t, ch.Update(), http.MethodPut, "/things/n1", `{"title":"x"}`, asUser("alice"), withPathID("n1"))
	wantStatus(t, rr, http.StatusInternalServerError)
	for _, leak := range []string{"no such table", "things", "sqlite", "syntax"} {
		assertBodyNotContains(t, rr, leak, "crud-error-leak", "internal DB error leaked on PUT")
	}
}

func TestOwnerScope_ListExcludesOtherUsersRows(t *testing.T) {
	installOwnerExtractor(t)
	ch, db := setupOwnerScopedHandler(t)
	seedRow(t, db, "log-a1", "alice", "alice's row")
	seedRow(t, db, "log-b1", "bob", "bob's row")
	rec := doHTTP(t, ch.List(), http.MethodGet, "/api/logs", nil, asUser("alice"))
	wantStatus(t, rec, http.StatusOK)
	resp := decodeListResponse(t, rec.Body.String())
	if resp.Total != 1 || len(resp.Data) != 1 || resp.Data[0]["user_id"] != "alice" {
		t.Fatalf("owner list leaked: total=%d data=%+v", resp.Total, resp.Data)
	}
}

func TestOwnerScope_GetByIdReturns404ForOtherUsersRow(t *testing.T) {
	installOwnerExtractor(t)
	ch, db := setupOwnerScopedHandler(t)
	seedRow(t, db, "log-a1", "alice", "alice secret")
	wantStatus(t, doHTTP(t, ch.Get(), http.MethodGet, "/api/logs/log-a1", nil, asUser("bob"), withPathID("log-a1")), http.StatusNotFound)
}

func TestOwnerScope_CreateAutoStampsOwner(t *testing.T) {
	installOwnerExtractor(t)
	ch, db := setupOwnerScopedHandler(t)
	rec := doHTTP(t, ch.Create(), http.MethodPost, "/api/logs", `{"notes":"hello world"}`, asUser("carol"))
	wantStatus(t, rec, http.StatusCreated)
	got := decodeSingleResponse(t, rec.Body.Bytes())
	if got["user_id"] != "carol" {
		t.Errorf("user_id not auto-stamped: %+v", got)
	}
	if uid := w2QueryStr(t, db, "SELECT user_id FROM logs WHERE id = ?", got["id"]); uid != "carol" {
		t.Errorf("stored user_id = %q, want carol", uid)
	}
}

func TestOwnerScope_HiddenOwnerColumnPersistedOnCreate(t *testing.T) {
	installOwnerExtractor(t)
	cfg := makeEntityConfig("logs", "logs", "user_id", []schema.Field{{Name: "user_id", Type: schema.String, Hidden: true}, strField("notes")})
	ch, db := newTestHandler(t, cfg, `CREATE TABLE logs (id TEXT PRIMARY KEY, user_id TEXT, notes TEXT)`)

	rec := doHTTP(t, ch.Create(), http.MethodPost, "/api/logs", `{"notes":"hidden owner row"}`, asUser("carol"))
	wantStatus(t, rec, http.StatusCreated)
	got := decodeSingleResponse(t, rec.Body.Bytes())
	if _, leaked := got["user_id"]; leaked {
		t.Errorf("hidden owner column leaked into API response: %+v", got)
	}
	if uid := w2QueryStr(t, db, "SELECT user_id FROM logs WHERE id = ?", got["id"]); uid != "carol" {
		t.Fatalf("stored user_id = %q, want carol", uid)
	}
	if resp := decodeListResponse(t, doHTTP(t, ch.List(), http.MethodGet, "/api/logs", nil, asUser("carol")).Body.String()); resp.Total != 1 {
		t.Fatalf("owner sees %d rows, want 1", resp.Total)
	}
	if resp := decodeListResponse(t, doHTTP(t, ch.List(), http.MethodGet, "/api/logs", nil, asUser("mallory")).Body.String()); resp.Total != 0 {
		t.Fatalf("non-owner sees %d rows, want 0", resp.Total)
	}
}

func TestOwnerScope_UpdateRejectsOtherUsersRow(t *testing.T) {
	installOwnerExtractor(t)
	ch, db := setupOwnerScopedHandler(t)
	seedRow(t, db, "log-a1", "alice", "alice original")
	wantStatus(t, doHTTP(t, ch.Update(), http.MethodPut, "/api/logs/log-a1", `{"notes":"bob's edit"}`, asUser("bob"), withPathID("log-a1")), http.StatusNotFound)
	if notes := w2QueryStr(t, db, "SELECT notes FROM logs WHERE id = ?", "log-a1"); notes != "alice original" {
		t.Errorf("row mutated by cross-user PUT: %q", notes)
	}
}

func TestOwnerScope_AnonymousVariantListsAreRejected(t *testing.T) {
	for _, tc := range []struct{ name, path string }{
		{"cursor list", "/api/logs?cursor="},
		{"stream list", "/api/logs?stream=true"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			installOwnerExtractor(t)
			ch, db := setupOwnerScopedHandler(t)
			seedRow(t, db, "log-a1", "alice", "alice secret")
			rec := doHTTP(t, ch.List(), http.MethodGet, tc.path, nil)
			wantStatus(t, rec, http.StatusUnauthorized)
			assertBodyNotContains(t, rec, "alice secret", "owner", "anonymous variant list leaked row")
		})
	}
}

func TestOwnerScope_AnonymousListIsRejected(t *testing.T) {
	installOwnerExtractor(t)
	ch, db := setupOwnerScopedHandler(t)
	seedRow(t, db, "log-a1", "alice", "alice's row")
	seedRow(t, db, "log-b1", "bob", "bob's row")
	rec := doHTTP(t, ch.List(), http.MethodGet, "/api/logs", nil)
	wantStatus(t, rec, http.StatusUnauthorized)
	assertBodyNotContains(t, rec, "alice", "owner", "anonymous list leaked alice")
	assertBodyNotContains(t, rec, "bob", "owner", "anonymous list leaked bob")
}

func TestOwnerScope_AnonymousGetByIdIsRejected(t *testing.T) {
	installOwnerExtractor(t)
	ch, db := setupOwnerScopedHandler(t)
	seedRow(t, db, "log-a1", "alice", "alice secret")
	rec := doHTTP(t, ch.Get(), http.MethodGet, "/api/logs/log-a1", nil, withPathID("log-a1"))
	wantStatus(t, rec, http.StatusUnauthorized)
	assertBodyNotContains(t, rec, "alice secret", "owner", "anonymous get leaked row")
}

func TestOwnerScope_AnonymousCreateIsRejected(t *testing.T) {
	installOwnerExtractor(t)
	ch, _ := setupOwnerScopedHandler(t)
	wantStatus(t, doHTTP(t, ch.Create(), http.MethodPost, "/api/logs", `{"notes":"anonymous attempt"}`), http.StatusUnauthorized)
}

func TestOwnerScope_AnonymousUpdateIsRejected(t *testing.T) {
	installOwnerExtractor(t)
	ch, db := setupOwnerScopedHandler(t)
	seedRow(t, db, "log-a1", "alice", "alice original")
	wantStatus(t, doHTTP(t, ch.Update(), http.MethodPut, "/api/logs/log-a1", `{"notes":"hijack"}`, withPathID("log-a1")), http.StatusUnauthorized)
	if notes := w2QueryStr(t, db, "SELECT notes FROM logs WHERE id = ?", "log-a1"); notes != "alice original" {
		t.Errorf("anonymous PUT mutated row: %q", notes)
	}
}

func TestOwnerScope_AnonymousDeleteIsRejected(t *testing.T) {
	installOwnerExtractor(t)
	ch, db := setupOwnerScopedHandler(t)
	seedRow(t, db, "log-a1", "alice", "alice's row")
	wantStatus(t, doHTTP(t, ch.Delete(), http.MethodDelete, "/api/logs/log-a1", nil, withPathID("log-a1")), http.StatusUnauthorized)
	w2RowCount(t, db, "logs", "id = 'log-a1'", 1)
}

func TestOwnerScope_NoExtractorRegisteredIsRejected(t *testing.T) {
	prev := owner.GetExtractor()
	owner.SetExtractor(nil)
	t.Cleanup(func() { owner.SetExtractor(prev) })
	ch, db := setupOwnerScopedHandler(t)
	seedRow(t, db, "log-a1", "alice", "alice")
	wantStatus(t, doHTTP(t, ch.List(), http.MethodGet, "/api/logs", nil), http.StatusUnauthorized)
}

func TestOwnerScope_DeleteRejectsOtherUsersRow(t *testing.T) {
	installOwnerExtractor(t)
	ch, db := setupOwnerScopedHandler(t)
	seedRow(t, db, "log-a1", "alice", "alice's row")
	wantStatus(t, doHTTP(t, ch.Delete(), http.MethodDelete, "/api/logs/log-a1", nil, asUser("bob"), withPathID("log-a1")), http.StatusNotFound)
	w2RowCount(t, db, "logs", "id = 'log-a1'", 1)
}

func setupUndeclaredOwnerWorld(t *testing.T) (*CrudHandler, *sql.DB) {
	t.Helper()
	db := openTestDB(t)
	ent := entity.Define("ulogs", entity.EntityConfig{
		Table: "ulogs", Fields: []schema.Field{strField("notes")}, Scope: &entity.ScopeConfig{OwnerField: "user_id"},
	}.WithTimestamps(false))
	mustNoErr(t, migrate.AutoMigrate(db, stubRegistry{byName: map[string]*entity.Entity{"ulogs": ent}}))
	ent.SetDB(db)
	installOwnerExtractor(t)
	return NewCrudHandler(ent, db).WithJSONCase(CaseSnake), db
}

func TestOwnerScope_UndeclaredOwnerColumnAutoCreated(t *testing.T) {
	_, db := setupUndeclaredOwnerWorld(t)
	rows, err := db.Query("PRAGMA table_info(ulogs)")
	mustNoErr(t, err)
	defer rows.Close()
	cols := map[string]bool{}
	for rows.Next() {
		var cid, notNull, pk int
		var name, colType string
		var dflt sql.NullString
		mustNoErr(t, rows.Scan(&cid, &name, &colType, &notNull, &dflt, &pk))
		cols[name] = true
	}
	mustNoErr(t, rows.Err())
	if !cols["user_id"] {
		t.Fatalf("user_id column missing from AutoMigrate'd table: %v", cols)
	}
}

func TestOwnerScope_UndeclaredOwnerPersistedOnCreate(t *testing.T) {
	ch, db := setupUndeclaredOwnerWorld(t)
	rec := doHTTP(t, ch.Create(), http.MethodPost, "/api/ulogs", `{"notes":"hello"}`, asUser("carol"))
	wantStatus(t, rec, http.StatusCreated)
	got := decodeSingleResponse(t, rec.Body.Bytes())
	if _, leaked := got["user_id"]; leaked {
		t.Errorf("injected owner column leaked into API response: %+v", got)
	}
	if uid := w2QueryStr(t, db, "SELECT user_id FROM ulogs WHERE id = ?", got["id"]); uid != "carol" {
		t.Fatalf("stored user_id = %q, want carol", uid)
	}
}

func TestOwnerScope_UndeclaredOwnerScopesReads(t *testing.T) {
	ch, _ := setupUndeclaredOwnerWorld(t)
	post := func(user, notes string) string {
		rec := doHTTP(t, ch.Create(), http.MethodPost, "/api/ulogs", `{"notes":"`+notes+`"}`, asUser(user))
		wantStatus(t, rec, http.StatusCreated)
		id, _ := decodeSingleResponse(t, rec.Body.Bytes())["id"].(string)
		return id
	}
	bobID := post("bob", "bob row")
	post("alice", "alice row")

	listRec := doHTTP(t, ch.List(), http.MethodGet, "/api/ulogs", nil, asUser("alice"))
	wantStatus(t, listRec, http.StatusOK)
	resp := decodeListResponse(t, listRec.Body.String())
	if resp.Total != 1 || len(resp.Data) != 1 {
		t.Fatalf("alice sees total=%d len=%d, want 1", resp.Total, len(resp.Data))
	}
	if _, leaked := resp.Data[0]["user_id"]; leaked {
		t.Errorf("injected owner column leaked into list response: %+v", resp.Data[0])
	}
	wantStatus(t, doHTTP(t, ch.Get(), http.MethodGet, "/api/ulogs/"+bobID, nil, asUser("alice"), withPathID(bobID)), http.StatusNotFound)
}

func TestTenant_SpoofedHeaderIgnored(t *testing.T) {
	ch, db := setupTenantOwnerItems(t)
	seedRows(t, db, "items", []map[string]any{
		{"id": "item-1", "tenant_id": "tenant-A", "user_id": "alice", "name": "Tenant A data"},
		{"id": "item-2", "tenant_id": "tenant-B", "user_id": "alice", "name": "Tenant B data"},
	})
	rr := doHTTP(t, ch.List(), http.MethodGet, "/items", nil, asUser("alice"), inTenant("tenant-A"), withHeader("X-Tenant-ID", "tenant-B"))
	assertBodyNotContains(t, rr, "Tenant B data", "tenant", "spoofed X-Tenant-ID header overrides server-set tenant context")
}

func TestTenant_MissingTenantOnCreateHandled(t *testing.T) {
	ch, _ := setupTenantOwnerItems(t)
	rr := doHTTP(t, ch.Create(), http.MethodPost, "/items", `{"name":"orphan record"}`, asUser("alice"))
	if rr.Code == http.StatusCreated || rr.Code == http.StatusOK {
		t.Errorf("SECURITY: [tenant] create without tenant succeeded (status %d)", rr.Code)
	}
}

func TestTenant_CrossTenantBatchDeleteRejected(t *testing.T) {
	ch, db := setupTenantOwnerItems(t)
	seedRows(t, db, "items", []map[string]any{
		{"id": "item-A1", "tenant_id": "tenant-A", "user_id": "alice", "name": "A data"},
		{"id": "item-B1", "tenant_id": "tenant-B", "user_id": "alice", "name": "B data"},
	})
	doHTTP(t, ch.Delete(), http.MethodDelete, "/items/item-B1", nil, asUser("alice"), inTenant("tenant-A"), withPathID("item-B1"))
	w2RowCount(t, db, "items", "id = 'item-B1'", 1)
}

func TestTenant_TenantOwnerComboEnforced(t *testing.T) {
	ch, db := setupTenantOwnerItems(t)
	seedRows(t, db, "items", []map[string]any{
		{"id": "item-A", "tenant_id": "tenant-A", "user_id": "alice", "name": "A secret"},
		{"id": "item-B", "tenant_id": "tenant-B", "user_id": "alice", "name": "B secret"},
	})
	rr := doHTTP(t, ch.List(), http.MethodGet, "/items", nil, asUser("alice"), inTenant("tenant-A"))
	assertBodyNotContains(t, rr, "B secret", "tenant", "same-owner cross-tenant data leaked")
}

func TestTenant_ListWithoutContextIsRejected(t *testing.T) {
	ch, _ := setupSeededTenantItems(t,
		map[string]any{"id": "item-a", "tenant_id": "tenant-A", "name": "A data"},
		map[string]any{"id": "item-b", "tenant_id": "tenant-B", "name": "B data"})
	rr := doHTTP(t, ch.List(), http.MethodGet, "/items", nil)
	wantStatus(t, rr, http.StatusUnauthorized)
	if strings.Contains(rr.Body.String(), "data") && strings.Contains(rr.Body.String(), "tenant-") {
		t.Fatalf("rejected list still leaked tenant rows: %s", rr.Body.String())
	}
}

func TestTenant_GetWithoutContextIsRejected(t *testing.T) {
	ch, _ := setupSeededTenantItems(t, map[string]any{"id": "item-a", "tenant_id": "tenant-A", "name": "A data"})
	rr := doHTTP(t, ch.Get(), http.MethodGet, "/items/item-a", nil, withPathID("item-a"))
	wantStatus(t, rr, http.StatusUnauthorized)
	assertBodyNotContains(t, rr, "A data", "tenant", "rejected get still leaked row")
}

func TestTenant_UpdateWithoutContextIsRejected(t *testing.T) {
	ch, db := setupSeededTenantItems(t, map[string]any{"id": "item-a", "tenant_id": "tenant-A", "name": "A data"})
	rr := doHTTP(t, ch.Update(), http.MethodPut, "/items/item-a", `{"name":"changed by empty tenant"}`, withPathID("item-a"))
	wantStatus(t, rr, http.StatusUnauthorized)
	if name := w2QueryStr(t, db, `SELECT name FROM items WHERE id = ?`, "item-a"); name != "A data" {
		t.Fatalf("rejected cross-tenant update mutated row to %q", name)
	}
}

func TestTenant_DeleteWithoutContextIsRejected(t *testing.T) {
	ch, db := setupSeededTenantItems(t, map[string]any{"id": "item-a", "tenant_id": "tenant-A", "name": "A data"})
	wantStatus(t, doHTTP(t, ch.Delete(), http.MethodDelete, "/items/item-a", nil, withPathID("item-a")), http.StatusUnauthorized)
	w2RowCount(t, db, "items", "id = 'item-a'", 1)
}

func TestTenant_CrossTenantOptInAllowsAccess(t *testing.T) {
	ch, _ := setupSeededTenantItems(t,
		map[string]any{"id": "item-a", "tenant_id": "tenant-A", "name": "A data"},
		map[string]any{"id": "item-b", "tenant_id": "tenant-B", "name": "B data"})
	rr := doHTTP(t, ch.List(), http.MethodGet, "/items", nil, asUser("u1"), withCrossTenant())
	wantStatus(t, rr, http.StatusOK)
	if resp := decodeListResponse(t, rr.Body.String()); resp.Total != 2 || len(resp.Data) != 2 {
		t.Fatalf("cross-tenant List: want 2 rows, got total=%d len=%d", resp.Total, len(resp.Data))
	}
}
