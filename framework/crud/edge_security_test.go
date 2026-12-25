package crud

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/hook"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
)

func edgeOwned(t *testing.T, table string, extra ...schema.Field) (*CrudHandler, *sql.DB) {
	t.Helper()
	fields := append([]schema.Field{strField("user_id", true)}, extra...)
	cols := []string{"id TEXT PRIMARY KEY", "user_id TEXT NOT NULL"}
	for _, f := range extra {
		if f.Name == "id" || f.Name == "user_id" {
			continue
		}
		colType := "TEXT"
		if f.Type == schema.Int || f.Type == schema.Bool {
			colType = "INTEGER"
		}
		if f.Unique {
			colType += " UNIQUE"
		}
		cols = append(cols, f.Name+" "+colType)
	}
	ch, db := newTestHandler(t, makeEntityConfig(table, table, "user_id", fields), "CREATE TABLE "+table+" ("+strings.Join(cols, ", ")+")")
	ch.Hooks = hook.NewHookRegistry()
	return ch, db
}

func edgeNoPanic(t *testing.T, label string, fn func()) {
	t.Helper()
	defer func() {
		if r := recover(); r != nil {
			t.Errorf("SECURITY: %s caused panic: %v", label, r)
		}
	}()
	fn()
}

func probeNot500(t *testing.T, table string, fields []schema.Field, method, path, body, pathID, label string, serve func(*CrudHandler) http.HandlerFunc) {
	t.Helper()
	t.Parallel()
	ch, _ := edgeOwned(t, table, fields...)
	opts := []reqOpt{asUser("alice")}
	if pathID != "" {
		opts = append(opts, withPathID(pathID))
	}
	if rr := doHTTP(t, serve(ch), method, path, body, opts...); rr.Code == http.StatusInternalServerError {
		t.Errorf("SECURITY: %s returned 500: %s", label, rr.Body.String())
	}
}

func mockJSONRouter(got *url.Values, called *bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if called != nil {
			*called = true
		}
		*got = r.URL.Query()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[],"total":0}`))
	}
}

// --- Create operation attacks ---

func TestCreate_NullByteInField(t *testing.T) {
	t.Parallel()
	ch, _ := edgeOwned(t, "posts", strField("title", true), strField("body"))
	rr := doHTTP(t, ch.Create(), http.MethodPost, "/posts", "{\"title\":\"hello\\x00world\",\"body\":\"safe content\"}", asUser("alice"))
	if rr.Code != http.StatusCreated && rr.Code != http.StatusBadRequest {
		t.Errorf("SECURITY: [create] null-byte caused status %d, want 201 or 400", rr.Code)
	}
}

func TestCreate_UnderscorePrefixFields(t *testing.T) {
	t.Parallel()
	ch, _ := edgeOwned(t, "items", strField("name"))
	rr := doHTTP(t, ch.Create(), http.MethodPost, "/items", `{"name":"test","_internal_flag":"true","_role":"admin"}`, asUser("alice"))
	wantStatus(t, rr, http.StatusCreated)
	for k := range decodeJSON[map[string]any](t, rr) {
		if strings.HasPrefix(k, "_internal") || strings.HasPrefix(k, "_role") {
			t.Errorf("SECURITY: [create] underscore-prefixed field %q leaked into response", k)
		}
	}
}

func TestCreate_ReadOnlyFieldIgnored(t *testing.T) {
	t.Parallel()
	ch, db := edgeOwned(t, "accounts", schema.Field{Name: "role", Type: schema.String, ReadOnly: true}, schema.Field{Name: "credit_limit", Type: schema.String, ReadOnly: true})
	if rr := doHTTP(t, ch.Create(), http.MethodPost, "/accounts", `{"role":"admin","credit_limit":"999999"}`, asUser("alice")); rr.Code == http.StatusCreated {
		var role sql.NullString
		mustNoErr(t, db.QueryRow("SELECT role FROM accounts LIMIT 1").Scan(&role))
		if role.Valid && role.String == "admin" {
			t.Errorf("SECURITY: [create] read-only field 'role' persisted as 'admin'")
		}
	}
}

func TestCreate_AutoGenerateNotOverridden(t *testing.T) {
	t.Parallel()
	ch, _ := edgeOwned(t, "tokens",
		schema.Field{Name: "id", Type: schema.String, AutoGenerate: schema.AutoUUID},
		schema.Field{Name: "created_at", Type: schema.String, AutoGenerate: schema.AutoTimestamp},
		strField("token"))
	rr := doHTTP(t, ch.Create(), http.MethodPost, "/tokens", `{"id":"i-predict-this","created_at":"1900-01-01T00:00:00Z","token":"mytoken"}`, asUser("alice"))
	if rr.Code == http.StatusCreated {
		var resp map[string]any
		if json.Unmarshal(rr.Body.Bytes(), &resp) == nil {
			if id, _ := resp["id"].(string); id == "i-predict-this" {
				t.Errorf("SECURITY: [create] auto-generated id overridden by client")
			}
			if created, _ := resp["created_at"].(string); strings.HasPrefix(created, "1900") {
				t.Errorf("SECURITY: [create] auto-generated created_at overridden by client")
			}
		}
	}
}

func TestCreate_EmptyJSONBody(t *testing.T) {
	probeNot500(t, "notes", []schema.Field{strField("title", true)}, http.MethodPost, "/notes", `{}`, "", "[create] empty JSON body", (*CrudHandler).Create)
}

func TestCreate_InvalidJSONBody(t *testing.T) {
	t.Parallel()
	ch, _ := edgeOwned(t, "notes", strField("title"))
	wantStatus(t, doHTTP(t, ch.Create(), http.MethodPost, "/notes", `{invalid json!!!`, asUser("alice")), http.StatusBadRequest)
}

func TestCreate_FieldValueTooLong(t *testing.T) {
	t.Parallel()
	ch, _ := edgeOwned(t, "docs", strField("content"))
	body, err := json.Marshal(map[string]string{"content": strings.Repeat("A", 1<<20)})
	mustNoErr(t, err)
	var rr *httptest.ResponseRecorder
	edgeNoPanic(t, "[create] 1 MB field", func() { rr = doHTTP(t, ch.Create(), http.MethodPost, "/docs", body, asUser("alice")) })
	if rr != nil && rr.Code == http.StatusInternalServerError {
		t.Errorf("SECURITY: [create] 1 MB field returned 500")
	}
}

func TestCreate_NegativeIntForUnsignedField(t *testing.T) {
	t.Parallel()
	minZero := 0.0
	ch, db := edgeOwned(t, "counters", schema.Field{Name: "score", Type: schema.Int, Min: &minZero})
	if rr := doHTTP(t, ch.Create(), http.MethodPost, "/counters", `{"score":-42}`, asUser("alice")); rr.Code == http.StatusCreated {
		var score int
		mustNoErr(t, db.QueryRow("SELECT score FROM counters LIMIT 1").Scan(&score))
		if score < 0 {
			t.Errorf("SECURITY: [create] negative value %d persisted for Min=0 field", score)
		}
	}
}

func TestCreate_ArrayInsteadOfString(t *testing.T) {
	probeNot500(t, "tags", []schema.Field{strField("label")}, http.MethodPost, "/tags", `{"label":["malicious","array"]}`, "", "[create] array for string", (*CrudHandler).Create)
}

func TestCreate_DuplicateUniqueField(t *testing.T) {
	t.Parallel()
	ch, _ := edgeOwned(t, "users", schema.Field{Name: "email", Type: schema.String, Unique: true})
	wantStatus(t, doHTTP(t, ch.Create(), http.MethodPost, "/users", `{"email":"alice@example.com"}`, asUser("alice")), http.StatusCreated)
	if rr2 := doHTTP(t, ch.Create(), http.MethodPost, "/users", `{"email":"alice@example.com"}`, asUser("alice")); rr2.Code == http.StatusInternalServerError {
		t.Errorf("SECURITY: [create] duplicate unique field returned 500: %s", rr2.Body.String())
	}
}

// --- Update operation attacks ---

func TestUpdate_PartialUpdatePreservesFields(t *testing.T) {
	t.Parallel()
	ch, db := edgeOwned(t, "profiles", strField("name"), strField("bio"))
	seedRows(t, db, "profiles", []map[string]any{{"id": "p1", "user_id": "alice", "name": "Alice", "bio": "original bio"}})
	if rr := doHTTP(t, ch.Update(), http.MethodPut, "/profiles/p1", `{"name":"New Name"}`, asUser("alice"), withPathID("p1")); rr.Code == http.StatusOK || rr.Code == http.StatusCreated {
		if bio := w2QueryStr(t, db, "SELECT bio FROM profiles WHERE id = ?", "p1"); bio != "original bio" {
			t.Errorf("SECURITY: [update] partial update erased bio: got %q", bio)
		}
	}
}

func TestUpdate_IDInBodyIgnored(t *testing.T) {
	t.Parallel()
	ch, db := edgeOwned(t, "records", strField("data"))
	seedRows(t, db, "records", []map[string]any{{"id": "rec-1", "user_id": "alice", "data": "original"}})
	doHTTP(t, ch.Update(), http.MethodPut, "/records/rec-1", `{"id":"rec-hijacked","data":"modified"}`, asUser("alice"), withPathID("rec-1"))
	w2RowCount(t, db, "records", "id = 'rec-1'", 1)
	w2RowCount(t, db, "records", "id = 'rec-hijacked'", 0)
}

func TestUpdate_ReadOnlyFieldChangeRejected(t *testing.T) {
	t.Parallel()
	ch, db := edgeOwned(t, "plans", schema.Field{Name: "tier", Type: schema.String, ReadOnly: true}, strField("max_storage"))
	seedRows(t, db, "plans", []map[string]any{{"id": "plan-1", "user_id": "alice", "tier": "free", "max_storage": "100"}})
	if rr := doHTTP(t, ch.Update(), http.MethodPut, "/plans/plan-1", `{"tier":"enterprise","max_storage":"unlimited"}`, asUser("alice"), withPathID("plan-1")); rr.Code == http.StatusOK || rr.Code == http.StatusCreated {
		if tier := w2QueryStr(t, db, "SELECT tier FROM plans WHERE id = ?", "plan-1"); tier == "enterprise" {
			t.Errorf("SECURITY: [update] read-only field 'tier' escalated to 'enterprise'")
		}
	}
}

func TestUpdate_EmptyBody(t *testing.T) {
	probeNot500(t, "notes", []schema.Field{strField("title")}, http.MethodPut, "/notes/any", `{}`, "any", "[update] empty body", (*CrudHandler).Update)
}

func TestUpdate_NonexistentID(t *testing.T) {
	probeNot500(t, "notes", []schema.Field{strField("title")}, http.MethodPut, "/notes/nonexistent-id-99999", `{"title":"hacked"}`, "nonexistent-id-99999", "[update] nonexistent ID", (*CrudHandler).Update)
}

func TestUpdate_MalformedJSON(t *testing.T) {
	t.Parallel()
	ch, _ := edgeOwned(t, "notes", strField("title"))
	wantStatus(t, doHTTP(t, ch.Update(), http.MethodPut, "/notes/any", `{broken json!!}`, asUser("alice"), withPathID("any")), http.StatusBadRequest)
}

func TestUpdate_OwnerIDTamper(t *testing.T) {
	t.Parallel()
	ch, db := edgeOwned(t, "docs", strField("content"))
	seedRows(t, db, "docs", []map[string]any{{"id": "doc-1", "user_id": "alice", "content": "alice content"}})
	doHTTP(t, ch.Update(), http.MethodPut, "/docs/doc-1", `{"user_id":"bob","content":"stolen"}`, asUser("alice"), withPathID("doc-1"))
	if ownerID := w2QueryStr(t, db, "SELECT user_id FROM docs WHERE id = ?", "doc-1"); ownerID != "alice" {
		t.Errorf("SECURITY: [update] owner_id tampered to %q", ownerID)
	}
}

func TestUpdate_TenantIDTamper(t *testing.T) {
	t.Parallel()
	cfg := scopedEntity("tdata", "user_id", true, false, strField("tenant_id"), strField("name"))
	cfg.Fields = []schema.Field{strField("tenant_id"), strField("user_id", true), strField("name")}
	ch, db := newTestHandler(t, cfg, `CREATE TABLE tdata (id TEXT PRIMARY KEY, tenant_id TEXT, user_id TEXT NOT NULL, name TEXT)`)
	seedRows(t, db, "tdata", []map[string]any{{"id": "td-1", "tenant_id": "tenant-A", "user_id": "alice", "name": "secret data"}})
	doHTTP(t, ch.Update(), http.MethodPut, "/tdata/td-1", `{"tenant_id":"tenant-B","name":"leaked"}`, asUser("alice"), inTenant("tenant-A"), withPathID("td-1"))
	if tid := w2QueryStr(t, db, "SELECT tenant_id FROM tdata WHERE id = ?", "td-1"); tid != "tenant-A" {
		t.Errorf("SECURITY: [update] tenant_id tampered to %q", tid)
	}
}

func TestUpdate_DeletedRecord(t *testing.T) {
	t.Parallel()
	cfg := scopedEntity("sitems", "user_id", false, true, strField("title"))
	cfg.Fields = []schema.Field{strField("user_id", true), strField("title")}
	ch, db := newTestHandler(t, cfg, `CREATE TABLE sitems (id TEXT PRIMARY KEY, user_id TEXT NOT NULL, title TEXT, deleted_at TEXT)`)
	seedRows(t, db, "sitems", []map[string]any{{"id": "deleted-id", "user_id": "alice", "title": "original", "deleted_at": "2024-01-01T00:00:00Z"}})
	rr := doHTTP(t, ch.Update(), http.MethodPut, "/sitems/deleted-id", `{"title":"resurrected"}`, asUser("alice"), withPathID("deleted-id"))
	if rr.Code == http.StatusOK || rr.Code == http.StatusCreated {
		t.Errorf("SECURITY: [update] soft-deleted record was updated")
	}
	if title := w2QueryStr(t, db, "SELECT title FROM sitems WHERE id = ?", "deleted-id"); title != "original" {
		t.Errorf("SECURITY: [update] soft-deleted title mutated to %q", title)
	}
}

func TestUpdate_ConcurrentUpdates(t *testing.T) {
	t.Parallel()
	ch, _ := edgeOwned(t, "counters", strField("value"))
	rr := doHTTP(t, ch.Create(), http.MethodPost, "/counters", `{"value":"initial"}`, asUser("alice"))
	wantStatus(t, rr, http.StatusCreated)
	id, _ := decodeSingleResponse(t, rr.Body.Bytes())["id"].(string)
	var wg sync.WaitGroup
	codes := [2]int{}
	for i, val := range []string{"update-A", "update-B"} {
		wg.Add(1)
		go func(idx int, v string) {
			defer wg.Done()
			codes[idx] = doHTTP(t, ch.Update(), http.MethodPut, "/counters/"+id, `{"value":"`+v+`"}`, asUser("alice"), withPathID(id)).Code
		}(i, val)
	}
	wg.Wait()
	if codes[0] == http.StatusInternalServerError || codes[1] == http.StatusInternalServerError {
		t.Errorf("SECURITY: [update] concurrent updates caused 500: %v", codes)
	}
}

// --- Delete operation attacks ---

func TestDelete_NonexistentID(t *testing.T) {
	probeNot500(t, "notes", []schema.Field{strField("title")}, http.MethodDelete, "/notes/nonexistent-99999", "", "nonexistent-99999", "[delete] nonexistent ID", (*CrudHandler).Delete)
}

func TestDelete_AlreadyDeleted(t *testing.T) {
	t.Parallel()
	cfg := scopedEntity("sdocs", "user_id", false, true, strField("title"))
	cfg.Fields = []schema.Field{strField("user_id", true), strField("title")}
	ch, _ := newTestHandler(t, cfg, `CREATE TABLE sdocs (id TEXT PRIMARY KEY, user_id TEXT NOT NULL, title TEXT, deleted_at TEXT)`)
	if rr := doHTTP(t, ch.Delete(), http.MethodDelete, "/sdocs/already-deleted", nil, asUser("alice"), withPathID("already-deleted")); rr.Code == http.StatusInternalServerError {
		t.Errorf("SECURITY: [delete] double-delete returned 500: %s", rr.Body.String())
	}
}

func TestDelete_EmptyID(t *testing.T) {
	probeNot500(t, "notes", []schema.Field{strField("title")}, http.MethodDelete, "/notes/", "", "", "[delete] empty ID", (*CrudHandler).Delete)
}

func TestDelete_SpecialCharsInID(t *testing.T) {
	t.Parallel()
	ch, _ := edgeOwned(t, "files", strField("name"))
	for _, id := range []string{"1-or-1-eq-1", "1-drop-table", "..-etc-passwd", "script-alert-1", "日本語テスト"} {
		t.Run(id, func(t *testing.T) {
			var rr *httptest.ResponseRecorder
			edgeNoPanic(t, "[delete] special char ID "+id, func() {
				rr = doHTTP(t, ch.Delete(), http.MethodDelete, "/files/"+id, nil, asUser("alice"), withPathID(id))
			})
			if rr != nil && rr.Code == http.StatusInternalServerError {
				t.Errorf("SECURITY: [delete] special char ID %q returned 500", id)
			}
		})
	}
}

func TestDelete_OwnerScopeOnDelete(t *testing.T) {
	t.Parallel()
	ch, db := edgeOwned(t, "tasks", strField("title"))
	seedRows(t, db, "tasks", []map[string]any{{"id": "bob-task-1", "user_id": "bob", "title": "bob's task"}})
	wantStatus(t, doHTTP(t, ch.Delete(), http.MethodDelete, "/tasks/bob-task-1", nil, asUser("alice"), withPathID("bob-task-1")), http.StatusNotFound)
	w2RowCount(t, db, "tasks", "id = 'bob-task-1'", 1)
}

// --- MCP tool attacks ---

func TestMCP_ToolInputValidation(t *testing.T) {
	t.Parallel()
	ch, _ := edgeOwned(t, "mcp_items", strField("name", true))
	_, err := ch.createTool(http.NewServeMux())(context.Background(), map[string]any{})
	mustErr(t, err)
}

func TestMCP_ToolSQLInjection(t *testing.T) {
	t.Parallel()
	ch, db := edgeOwned(t, "mcp_data", strField("name"))
	seedRows(t, db, "mcp_data", []map[string]any{{"id": "md-1", "user_id": "alice", "name": "normal data"}})
	_, _ = ch.listTool(http.NewServeMux())(context.Background(), map[string]any{
		"name": "normal data'; DROP TABLE mcp_data;--", "name_like": "'; DELETE FROM mcp_data;--",
	})
	w2RowCount(t, db, "mcp_data", "", 1)
}

func TestMCP_ToolExposesOnlyVisibleFields(t *testing.T) {
	t.Parallel()
	ch, _ := edgeOwned(t, "secrets", strField("name"), schema.Field{Name: "api_key", Type: schema.String, Hidden: true})
	_ = ch.getTool(http.NewServeMux())
	props, ok := writeToolSchema(ch.Entity, nil)["properties"].(map[string]any)
	if !ok {
		t.Fatal("write schema has no properties")
	}
	if _, hasHidden := props["api_key"]; hasHidden {
		t.Errorf("SECURITY: [mcp] hidden field 'api_key' exposed in MCP write schema")
	}
}

func TestMCP_ToolRespectsOwnerScope(t *testing.T) {
	t.Parallel()
	ch, _ := edgeOwned(t, "owned", strField("data"))
	_, err := ch.listTool(http.NewServeMux())(context.Background(), map[string]any{})
	mustErr(t, err)
}

func TestMCP_ToolRespectsTenantScope(t *testing.T) {
	t.Parallel()
	cfg := scopedEntity("titems", "user_id", true, false, strField("tenant_id"), strField("name"))
	cfg.Fields = []schema.Field{strField("tenant_id"), strField("user_id", true), strField("name")}
	ch, _ := newTestHandler(t, cfg, `CREATE TABLE titems (id TEXT PRIMARY KEY, tenant_id TEXT, user_id TEXT NOT NULL, name TEXT)`)
	_, err := ch.listTool(http.NewServeMux())(context.Background(), map[string]any{})
	mustErr(t, err)
}

func TestMCP_ToolCountDoesntLeak(t *testing.T) {
	t.Parallel()
	cfg := scopedEntity("tenant_records", "user_id", true, false, strField("tenant_id"), strField("val"))
	cfg.Fields = []schema.Field{strField("tenant_id"), strField("user_id", true), strField("val")}
	ch, db := newTestHandler(t, cfg, `CREATE TABLE tenant_records (id TEXT PRIMARY KEY, tenant_id TEXT, user_id TEXT NOT NULL, val TEXT)`)
	seedRows(t, db, "tenant_records", []map[string]any{
		{"id": "one", "tenant_id": "tenant-A", "user_id": "alice", "val": "first"},
		{"id": "two", "tenant_id": "tenant-A", "user_id": "alice", "val": "second"},
		{"id": "other-owner", "tenant_id": "tenant-A", "user_id": "bob", "val": "private"},
		{"id": "other-tenant", "tenant_id": "tenant-B", "user_id": "alice", "val": "private"},
	})
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+ch.mcpBase(), ch.List())
	res, err := ch.listTool(mux)(tenant.SetTenantID(ctxWithUser("alice"), "tenant-A"), map[string]any{"page": 1, "limit": 1})
	mustNoErr(t, err)
	if resp, ok := res.(map[string]any); !ok || fmt.Sprint(resp["total"]) != "2" {
		t.Fatalf("scoped MCP total = %#v, want 2", res)
	}
}

func TestMCP_ToolCreateValidatesFields(t *testing.T) {
	t.Parallel()
	ch, _ := edgeOwned(t, "mcp_validated", strField("email", true), strField("name"))
	_, err := ch.createTool(http.NewServeMux())(context.Background(), map[string]any{"name": "test"})
	mustErr(t, err)
}

func TestMCP_ToolUpdateValidatesFields(t *testing.T) {
	t.Parallel()
	ch, _ := edgeOwned(t, "mcp_upd", intField("score"))
	_, err := ch.updateTool(http.NewServeMux())(context.Background(), map[string]any{"id": "test-id", "score": "not-a-number"})
	mustErr(t, err)
}

func TestMCP_ToolDeleteValidatesID(t *testing.T) {
	t.Parallel()
	ch, _ := edgeOwned(t, "mcp_del", strField("name"))
	mux := http.NewServeMux()
	for name, params := range map[string]map[string]any{"empty_id": {"id": ""}, "missing_id": {}, "null_id": {"id": nil}} {
		t.Run(name, func(t *testing.T) {
			_, err := ch.deleteTool(mux)(context.Background(), params)
			mustErr(t, err)
		})
	}
}

func TestMCP_ToolListPaginationEnforced(t *testing.T) {
	t.Parallel()
	ch, _ := edgeOwned(t, "mcp_pages", strField("val"))
	props, ok := listToolSchema(ch.Entity, nil)["properties"].(map[string]any)
	if !ok {
		t.Fatal("list schema missing properties")
	}
	limitField, ok := props["limit"].(map[string]any)
	if !ok {
		t.Fatal("list schema missing limit field")
	}
	maxVal, ok := limitField["maximum"]
	if !ok {
		t.Errorf("SECURITY: [mcp] list schema 'limit' has no maximum")
	} else if f, ok := maxVal.(float64); ok && f > 1000 {
		t.Errorf("SECURITY: [mcp] list schema 'limit' maximum %v too high", f)
	}
}

func TestMCP_ListToolOmitsHiddenFieldFilters(t *testing.T) {
	t.Parallel()
	ch, _ := edgeOwned(t, "mcp_secrets", strField("name"), schema.Field{Name: "password_hash", Type: schema.String, Hidden: true})
	var called bool
	var gotQuery url.Values
	tool := ch.listTool(mockJSONRouter(&gotQuery, &called))
	for _, k := range []string{"password_hash", "password_hash_like"} {
		called = false
		if _, err := tool(context.Background(), map[string]any{"name": "visible", k: "$2a$10$abc"}); err == nil || called {
			t.Errorf("SECURITY: [mcp] _list tool leaked hidden filter %q (err=%v called=%v q=%v)", k, err, called, gotQuery)
		}
	}
	_, err := tool(context.Background(), map[string]any{"name": "visible"})
	mustNoErr(t, err)
	if !gotQuery.Has("name") {
		t.Errorf("visible filter 'name' was dropped")
	}
}

func TestMCPListToolArrayFilterValues(t *testing.T) {
	t.Parallel()
	ch, _ := edgeOwned(t, "mcp_arrays", strField("status"))
	var gotQuery url.Values
	_, _ = ch.listTool(mockJSONRouter(&gotQuery, nil))(context.Background(), map[string]any{"status_in": []any{"draft", "archived"}})
	if got := gotQuery["status_in"]; len(got) != 2 || got[0] != "draft" || got[1] != "archived" {
		t.Errorf("SECURITY: [mcp] _list tool forwarded array status_in as %q", got)
	}
}

// --- JSON case/field mapping attacks ---

func TestJSONCase_SnakeToCamel(t *testing.T) {
	t.Parallel()
	ch, db := edgeOwned(t, "jitems", strField("item_name"))
	seedRows(t, db, "jitems", []map[string]any{{"id": "j-1", "user_id": "alice", "item_name": "test item"}})
	if rr := doHTTP(t, ch.Get(), http.MethodGet, "/jitems/j-1", nil, asUser("alice"), withPathID("j-1")); rr.Code == http.StatusOK && !strings.Contains(rr.Body.String(), "item_name") {
		t.Errorf("SECURITY: [jsoncase] snake_case key 'item_name' missing: %s", rr.Body.String())
	}
}

func TestJSONCase_CaseMismatchFilter(t *testing.T) {
	probeNot500(t, "cfitems", []schema.Field{strField("status")}, http.MethodGet, "/cfitems?Status=active", "", "", "[jsoncase] case-mismatch filter", (*CrudHandler).List)
}

func TestJSONCase_CaseMismatchSort(t *testing.T) {
	probeNot500(t, "csitems", []schema.Field{strField("priority")}, http.MethodGet, "/csitems?sort=Priority", "", "", "[jsoncase] case-mismatch sort", (*CrudHandler).List)
}

func TestJSONCase_FieldInjectionViaCase(t *testing.T) {
	t.Parallel()
	ch, _ := edgeOwned(t, "hiditems", strField("name"), schema.Field{Name: "secret_key", Type: schema.String, Hidden: true})
	for _, qs := range []string{"?fields=secretKey", "?fields=SecretKey", "?fields=SECRET_KEY", "?fields=secret_key"} {
		rr := doHTTP(t, ch.List(), http.MethodGet, "/hiditems"+qs, nil, asUser("alice"))
		assertBodyNotContains(t, rr, "secret_key", "jsoncase", "hidden field exposed via "+qs)
	}
}

func TestJSONCase_UnicodeFieldNames(t *testing.T) {
	t.Parallel()
	ch, _ := edgeOwned(t, "uitems", strField("name"))
	for _, qs := range []string{"?sort=\u540d\u524d", "?\u540d\u524d=test", "?fields=\u540d\u524d"} {
		var rr *httptest.ResponseRecorder
		edgeNoPanic(t, "[jsoncase] unicode "+qs, func() { rr = doHTTP(t, ch.List(), http.MethodGet, "/uitems"+qs, nil, asUser("alice")) })
		if rr != nil && rr.Code == http.StatusInternalServerError {
			t.Errorf("SECURITY: [jsoncase] unicode field name %q caused 500", qs)
		}
	}
}

// --- Hook / ops attacks ---

func TestHook_BeforeCreateModifiesData(t *testing.T) {
	t.Parallel()
	ch, db := edgeOwned(t, "hitems", strField("name", true), strField("name_hash"))
	ch.Hooks.RegisterHook(hook.BeforeCreate, func(_ context.Context, payload any) error {
		if m, ok := payload.(map[string]any); ok {
			if name, ok := m["name"].(string); ok {
				m["name_hash"] = "hash-" + name
			}
		}
		return nil
	})
	if rr := doHTTP(t, ch.Create(), http.MethodPost, "/hitems", `{"name":"test"}`, asUser("alice")); rr.Code == http.StatusCreated {
		if hash := w2QueryStr(t, db, "SELECT name_hash FROM hitems LIMIT 1"); hash != "hash-test" {
			t.Errorf("SECURITY: [hook] BeforeCreate name_hash = %q, want hash-test", hash)
		}
	}
}

func TestHook_BeforeCreateRejectsInvalid(t *testing.T) {
	t.Parallel()
	ch, db := edgeOwned(t, "hblocks", strField("name", true))
	ch.Hooks.RegisterHook(hook.BeforeCreate, func(_ context.Context, payload any) error {
		if m, ok := payload.(map[string]any); ok {
			if name, _ := m["name"].(string); strings.Contains(name, "banned") {
				return fmt.Errorf("name contains banned word")
			}
		}
		return nil
	})
	wantStatus(t, doHTTP(t, ch.Create(), http.MethodPost, "/hblocks", `{"name":"this is banned"}`, asUser("alice")), http.StatusBadRequest)
	w2RowCount(t, db, "hblocks", "", 0)
}

func TestHook_AfterCreateDoesntModifyResponse(t *testing.T) {
	t.Parallel()
	ch, db := edgeOwned(t, "hredact", strField("email"))
	ch.Hooks.RegisterHook(hook.AfterCreate, func(_ context.Context, payload any) error {
		if m, ok := payload.(map[string]any); ok {
			delete(m, "email")
		}
		return nil
	})
	if rr := doHTTP(t, ch.Create(), http.MethodPost, "/hredact", `{"email":"secret@example.com"}`, asUser("alice")); rr.Code == http.StatusCreated {
		assertBodyNotContains(t, rr, "secret@example.com", "hook", "AfterCreate did not redact sensitive field")
	}
	if email := w2QueryStr(t, db, "SELECT email FROM hredact LIMIT 1"); email != "secret@example.com" {
		t.Errorf("SECURITY: [hook] AfterCreate mutated DB email to %q", email)
	}
}

func TestHook_BeforeDeleteBlocksAction(t *testing.T) {
	t.Parallel()
	ch, db := edgeOwned(t, "hprotected", strField("title"), boolField("is_system"))
	ch.Hooks.RegisterHook(hook.BeforeDelete, func(_ context.Context, payload any) error {
		if id, _ := payload.(string); id == "system-record" {
			return fmt.Errorf("cannot delete system record")
		}
		return nil
	})
	seedRows(t, db, "hprotected", []map[string]any{{"id": "system-record", "user_id": "alice", "title": "system", "is_system": 1}})
	wantStatus(t, doHTTP(t, ch.Delete(), http.MethodDelete, "/hprotected/system-record", nil, asUser("alice"), withPathID("system-record")), http.StatusBadRequest)
	w2RowCount(t, db, "hprotected", "id = 'system-record'", 1)
}

func TestHook_PanicInBeforeHook(t *testing.T) {
	t.Parallel()
	ch, db := edgeOwned(t, "hpanic", strField("name", true))
	ch.Hooks.RegisterHook(hook.BeforeCreate, func(context.Context, any) error { panic("deliberate test panic") })
	var rr *httptest.ResponseRecorder
	edgeNoPanic(t, "[hook] BeforeCreate panic", func() { rr = doHTTP(t, ch.Create(), http.MethodPost, "/hpanic", `{"name":"trigger"}`, asUser("alice")) })
	wantStatus(t, rr, http.StatusInternalServerError)
	w2RowCount(t, db, "hpanic", "", 0)
	lower := strings.ToLower(rr.Body.String())
	for _, f := range []string{"goroutine", "runtime.", "created by", "stack trace"} {
		if strings.Contains(lower, f) {
			t.Errorf("SECURITY: [hook] panic leaked stack trace fragment %q", f)
		}
	}
}

func TestHook_ContextCancellation(t *testing.T) {
	t.Parallel()
	ch, db := edgeOwned(t, "hcancel", strField("name"))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	edgeNoPanic(t, "[hook] cancelled context", func() {
		doHTTP(t, ch.Create(), http.MethodPost, "/hcancel", `{"name":"test"}`, asUser("alice"), withCtx(func(context.Context) context.Context { return ctx }))
	})
	w2RowCount(t, db, "hcancel", "", 0)
}

func TestOps_ConvertKeyHandlesSpecialChars(t *testing.T) {
	t.Parallel()
	ch, _ := newTestHandler(t, makeEntityConfig("dummy", "dummy", "", nil), `CREATE TABLE dummy (id TEXT PRIMARY KEY)`)
	for _, col := range []string{"id", "user_id", "_internal", "field-with-hyphens", "field.with.dots", "\u65e5\u672c\u8a9e", "", "UPPERCASE", "CamelCase"} {
		edgeNoPanic(t, "[ops] convertKey "+col, func() { _ = ch.convertKey(col) })
	}
}

func TestOps_ScanRowsNullValues(t *testing.T) {
	t.Parallel()
	cfg := makeEntityConfig("nulltest", "nulltest", "user_id", []schema.Field{strField("user_id"), strField("name"), intField("score"), boolField("active")})
	ch, _ := newTestHandler(t, cfg, `CREATE TABLE nulltest (id TEXT PRIMARY KEY, user_id TEXT, name TEXT, score INTEGER, active INTEGER)`)
	var rr *httptest.ResponseRecorder
	edgeNoPanic(t, "[ops] scanning NULL values", func() { rr = doHTTP(t, ch.List(), http.MethodGet, "/nulltest", nil) })
	if rr != nil && rr.Code == http.StatusInternalServerError {
		t.Errorf("SECURITY: [ops] scanning NULL values returned 500: %s", rr.Body.String())
	}
}

func TestOps_ConvertValueTypes(t *testing.T) {
	t.Parallel()
	for name, input := range map[string]any{
		"nil": nil, "string": "hello", "int": 42, "int64": int64(42), "float64": 3.14,
		"bool": true, "[]byte": []byte("binary data"), "time": time.Now(), "map": map[string]any{"key": "value"}, "slice": []any{1, 2, 3},
	} {
		t.Run(name, func(t *testing.T) { edgeNoPanic(t, "[ops] convertValue "+name, func() { _ = convertValue(input) }) })
	}
}

func TestOps_WriteCRUDErrorDoesntLeakInternal(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		err       error
		forbidden []string
	}{
		{"raw_sql_error", fmt.Errorf("pq: relation \"users\" does not exist"), []string{"pq:", "relation", "does not exist"}},
		{"table_name_leak", fmt.Errorf("insert: table \"internal_accounts\" permission denied"), []string{"internal_accounts", "permission denied"}},
		{"connection_string_leak", fmt.Errorf("dial tcp 10.0.0.1:5432: connect: connection refused"), []string{"10.0.0.1", "5432", "connection refused"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rr := httptest.NewRecorder()
			writeCRUDError(rr, httptest.NewRequest(http.MethodGet, "/", nil), tc.err)
			wantStatus(t, rr, http.StatusInternalServerError)
			for _, f := range tc.forbidden {
				assertBodyNotContains(t, rr, f, "ops", "writeCRUDError leaked internal detail")
			}
		})
	}
}
