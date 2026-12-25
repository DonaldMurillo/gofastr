package crud

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/hook"
	"github.com/DonaldMurillo/gofastr/framework/pagination"
)

func deepItems(t *testing.T, table string, seedN int, muts ...func(*entity.EntityConfig)) (*CrudHandler, *sql.DB) {
	t.Helper()
	cfg := makeEntityConfig(table, table, "user_id", []schema.Field{strField("user_id", true), strField("title")}, muts...)
	ch, db := newTestHandler(t, cfg, `CREATE TABLE `+table+` (id TEXT PRIMARY KEY, user_id TEXT NOT NULL, title TEXT)`)
	ch.Hooks = hook.NewHookRegistry()
	for i := range seedN {
		seedRows(t, db, table, []map[string]any{{"id": fmt.Sprintf("%s-%d", table, i), "user_id": "alice", "title": fmt.Sprintf("item %d", i)}})
	}
	return ch, db
}

func dpParsePage(path string, maxLimit int) (int, int) {
	return parsePaginationValues(httptest.NewRequest(http.MethodGet, path, nil).URL.Query(), maxLimit)
}

func requireNot500(t *testing.T, rr *httptest.ResponseRecorder, category, desc string) {
	t.Helper()
	if rr.Code == http.StatusInternalServerError {
		body := rr.Body.String()
		if len(body) > 120 {
			body = body[:120] + "…"
		}
		t.Fatalf("SECURITY: [%s] handler returned 500 (body: %s). Attack: %s", category, body, desc)
	}
}

func assertNotCommitted(t *testing.T, rr *httptest.ResponseRecorder, label string) {
	t.Helper()
	var resp BatchResponse
	if json.Unmarshal(rr.Body.Bytes(), &resp) == nil && resp.Committed {
		t.Errorf("SECURITY: [batch] %s committed=true", label)
	}
}

func batchEmptyPayloadRejected(t *testing.T, table, method, path, body, desc string, serve func(*CrudHandler) http.HandlerFunc) {
	t.Helper()
	t.Parallel()
	ch, _ := deepItems(t, table, 0)
	assertStatus(t, doHTTP(t, serve(ch), method, path, body, asUser("alice")), http.StatusBadRequest, "batch", desc)
}

func sqlInjectionLeavesTableIntact(t *testing.T, table, path, category, via, attack, _ string) {
	t.Helper()
	t.Parallel()
	ch, db := deepItems(t, table, 1)
	doHTTP(t, ch.List(), http.MethodGet, path, nil, asUser("alice"))
	var count int
	if err := db.QueryRow("SELECT COUNT(*) FROM " + table).Scan(&count); err != nil {
		t.Errorf("SECURITY: [%s] SQL injection via %s dropped table: %v. Attack: %s", category, via, err, attack)
	}
}

func nestedFilterPosts(t *testing.T, prefix string) (*CrudHandler, *sql.DB) {
	t.Helper()
	posts, users := prefix+"_posts", prefix+"_users"
	cfg := makeEntityConfig(posts, posts, "user_id", []schema.Field{strField("user_id", true), strField("title")}, func(c *entity.EntityConfig) {
		c.Relations = []entity.Relation{{Name: "author", Type: entity.RelManyToOne, Entity: users, ForeignKey: []string{"author_id"}}}
	})
	return newTestHandler(t, cfg,
		`CREATE TABLE `+posts+` (id TEXT PRIMARY KEY, user_id TEXT NOT NULL, title TEXT, author_id TEXT)`,
		`CREATE TABLE `+users+` (id TEXT PRIMARY KEY, name TEXT)`)
}

// --- Pagination attacks ---

func TestPagination_NegativePage(t *testing.T) {
	t.Parallel()
	if page, _ := dpParsePage("/items?page=-1", 0); page != 1 {
		t.Errorf("SECURITY: [pagination] page=-1 returned %d, want 1", page)
	}
}

func TestPagination_ZeroPage(t *testing.T) {
	t.Parallel()
	if page, _ := dpParsePage("/items?page=0", 0); page != 1 {
		t.Errorf("SECURITY: [pagination] page=0 returned %d, want 1", page)
	}
}

func TestPagination_HugePage(t *testing.T) {
	t.Parallel()
	ch, _ := deepItems(t, "posts", 1)
	rr := doHTTP(t, ch.List(), http.MethodGet, "/posts?page=50", nil, asUser("alice"))
	wantStatus(t, rr, http.StatusOK)
	if resp := decodeListResponse(t, rr.Body.String()); len(resp.Data) != 0 {
		t.Errorf("SECURITY: [pagination] page=50 returned %d rows, want 0", len(resp.Data))
	}
	wantStatus(t, doHTTP(t, ch.List(), http.MethodGet, "/posts?page=999999", nil, asUser("alice")), http.StatusBadRequest)
}

func TestPagination_NegativePerPage(t *testing.T) {
	t.Parallel()
	if _, perPage := dpParsePage("/items?limit=-1", 0); perPage <= 0 {
		t.Errorf("SECURITY: [pagination] limit=-1 returned %d, want >0", perPage)
	}
}

func TestPagination_ZeroPerPage(t *testing.T) {
	t.Parallel()
	if _, perPage := dpParsePage("/items?limit=0", 0); perPage <= 0 {
		t.Errorf("SECURITY: [pagination] limit=0 returned %d, want >0", perPage)
	}
}

func TestPagination_MaxListLimitEnforced(t *testing.T) {
	t.Parallel()
	if _, perPage := dpParsePage("/items?limit=1000", 10); perPage == 1000 {
		t.Errorf("SECURITY: [pagination] MaxListLimit=10 bypassed with perPage=1000")
	}
}

func TestPagination_OffsetOverflow(t *testing.T) {
	t.Parallel()
	page, perPage := dpParsePage("/items?page=2147483647&limit=100", 0)
	if offset := (page - 1) * perPage; offset < 0 {
		t.Errorf("SECURITY: [pagination] offset overflow: page=%d perPage=%d offset=%d", page, perPage, offset)
	}
}

func TestPagination_NonNumericPage(t *testing.T) {
	t.Parallel()
	if page, _ := dpParsePage("/items?page=abc", 0); page != 1 {
		t.Errorf("SECURITY: [pagination] page=abc returned %d, want 1", page)
	}
}

func TestPagination_NonNumericPerPage(t *testing.T) {
	t.Parallel()
	if _, perPage := dpParsePage("/items?limit=xyz", 0); perPage <= 0 {
		t.Errorf("SECURITY: [pagination] limit=xyz returned %d, want >0", perPage)
	}
}

func TestPagination_TotalPagesRounding(t *testing.T) {
	ch, _ := deepItems(t, "round_items", 3)
	rr := doHTTP(t, ch.List(), http.MethodGet, "/round_items?limit=2", nil, asUser("alice"))
	wantStatus(t, rr, http.StatusOK)
	if resp := decodeListResponse(t, rr.Body.String()); resp.TotalPages != 2 {
		t.Errorf("SECURITY: [pagination] total=3 perPage=2 -> totalPages=%d, want 2", resp.TotalPages)
	}
}

// --- Cursor attacks ---

func TestCursor_MalformedBase64(t *testing.T) {
	t.Parallel()
	ch, _ := deepItems(t, "cursor_items", 0)
	requireNot500(t, doHTTP(t, ch.List(), http.MethodGet, "/cursor_items?cursor=this-is-not-base64!!!", nil, asUser("alice")), "cursor", "malformed base64 cursor")
}

func TestCursor_TamperedSignature(t *testing.T) {
	t.Parallel()
	valid := pagination.EncodeCursor("id", "some-id")
	tampered := valid[:len(valid)-2] + "XX"
	if _, _, err := pagination.DecodeCursor(tampered); err == nil {
		if _, err2 := decodeCursorAny(tampered, []string{"id"}); err2 == nil {
			t.Errorf("SECURITY: [cursor] tampered cursor %q accepted by decodeCursorAny", tampered)
		}
	}
}

func TestCursor_EmptyCursor(t *testing.T) {
	t.Parallel()
	ch, _ := deepItems(t, "ec_items", 2)
	rr := doHTTP(t, ch.List(), http.MethodGet, "/ec_items?cursor=", nil, asUser("alice"))
	wantStatus(t, rr, http.StatusOK)
	body := decodeJSON[map[string]any](t, rr)
	if arr, ok := body["data"].([]any); !ok || len(arr) == 0 {
		t.Errorf("SECURITY: [cursor] empty cursor returned empty/missing data: %v", body)
	}
}

func TestCursor_SQLInjectionInCursor(t *testing.T) {
	t.Parallel()
	ch, db := deepItems(t, "sqli_cursor", 1)
	mal := pagination.EncodeCursor("id", "1 OR 1=1; DROP TABLE sqli_cursor;--")
	requireNot500(t, doHTTP(t, ch.List(), http.MethodGet, "/sqli_cursor?cursor="+mal, nil, asUser("alice")), "cursor", "SQL payload in cursor")
	w2RowCount(t, db, "sqli_cursor", "", 1)
}

func TestCursor_ExpiredCursor(t *testing.T) {
	t.Parallel()
	if _, _, err := pagination.DecodeCursor(pagination.EncodeCursor("id", "old-deleted-id")); err != nil {
		t.Errorf("SECURITY: [cursor] old cursor failed to decode: %v", err)
	}
}

func TestCursor_FieldsNotInEntity(t *testing.T) {
	t.Parallel()
	if decoded, err := decodeCursorAny(pagination.EncodeCursor("nonexistent_column", "value"), []string{"id"}); err == nil {
		t.Fatalf("foreign cursor field accepted: %#v", decoded)
	}
}

func TestCursor_ReverseDirectionPreservesScope(t *testing.T) {
	t.Parallel()
	ch, db := deepItems(t, "rev_cursor", 0)
	seedRows(t, db, "rev_cursor", []map[string]any{
		{"id": "rc-1", "user_id": "alice", "title": "alice visible"},
		{"id": "rc-2", "user_id": "bob", "title": "bob secret"},
	})
	rr := doHTTP(t, ch.List(), http.MethodGet, "/rev_cursor?cursor=&direction=backward", nil, asUser("alice"))
	wantStatus(t, rr, http.StatusOK)
	assertBodyNotContains(t, rr, "bob secret", "cursor", "backward cursor leaks other users' data")
}

func TestCursor_LimitEnforced(t *testing.T) {
	t.Parallel()
	ch, _ := deepItems(t, "cl_items", 10, func(c *entity.EntityConfig) { c.Pagination = &entity.PaginationConfig{MaxListLimit: 3} })
	rr := doHTTP(t, ch.List(), http.MethodGet, "/cl_items?cursor=&limit=100", nil, asUser("alice"))
	wantStatus(t, rr, http.StatusOK)
	if data, _ := decodeJSON[map[string]any](t, rr)["data"].([]any); len(data) > 3 {
		t.Fatalf("cursor path bypassed MaxListLimit: got %d rows, want <=3", len(data))
	}
}

func TestCursor_IncludeNotInCursor(t *testing.T) {
	t.Parallel()
	ch, _ := deepItems(t, "ic_items", 2)
	requireNot500(t, doHTTP(t, ch.List(), http.MethodGet, "/ic_items?cursor=&include=nonexistent", nil, asUser("alice")), "cursor", "unknown include crashes cursor path")
}

func TestCursor_ConcurrentCursorRequests(t *testing.T) {
	t.Parallel()
	ch, _ := deepItems(t, "cc_items", 5)
	var wg sync.WaitGroup
	for i := range 10 {
		wg.Add(1)
		go func(iter int) {
			defer wg.Done()
			if rr := doHTTP(t, ch.List(), http.MethodGet, "/cc_items?cursor=", nil, asUser("alice")); rr.Code != http.StatusOK {
				t.Errorf("SECURITY: [cursor] concurrent cursor %d returned %d", iter, rr.Code)
			}
		}(i)
	}
	wg.Wait()
}

// --- Batch operation attacks ---

func TestBatchCreate_EmptyArray(t *testing.T) {
	batchEmptyPayloadRejected(t, "bc_items", http.MethodPost, "/bc_items/_batch", `{"items":[]}`, "empty items array in batch create", (*CrudHandler).BatchCreate)
}

func TestBatchCreate_OversizedArray(t *testing.T) {
	t.Parallel()
	ch, _ := deepItems(t, "bo_items", 0)
	items := make([]map[string]string, 101)
	for i := range items {
		items[i] = map[string]string{"title": fmt.Sprintf("item-%d", i)}
	}
	rr := doHTTP(t, ch.BatchCreate(), http.MethodPost, "/bo_items/_batch", map[string]any{"items": items}, asUser("alice"))
	assertStatus(t, rr, http.StatusBadRequest, "batch", "101 items exceeds MaxBatchSize=100")
}

func TestBatchCreate_MixedValidInvalid(t *testing.T) {
	t.Parallel()
	ch, db := edgeOwned(t, "mi_items", strField("title", true), strField("email"))
	rr := doHTTP(t, ch.BatchCreate(), http.MethodPost, "/mi_items/_batch", `{"items":[{"title":"valid"},{"title":""}]}`, asUser("alice"))
	assertNotCommitted(t, rr, "mixed valid/invalid batch")
	w2RowCount(t, db, "mi_items", "", 0)
}

func TestBatchCreateAllocatesUniqueIDs(t *testing.T) {
	t.Parallel()
	ch, db := deepItems(t, "dup_items", 0)
	wantStatus(t, doHTTP(t, ch.BatchCreate(), http.MethodPost, "/dup_items/_batch", `{"items":[{"title":"dup"},{"title":"dup"}]}`, asUser("alice")), http.StatusOK)
	var count, distinct int
	mustNoErr(t, db.QueryRow("SELECT COUNT(*), COUNT(DISTINCT id) FROM dup_items WHERE user_id = 'alice' AND title = 'dup'").Scan(&count, &distinct))
	if count != 2 || distinct != 2 {
		t.Fatalf("duplicate-content batch stored %d rows and %d distinct IDs, want 2/2", count, distinct)
	}
}

func TestBatchUpdate_IDMismatch(t *testing.T) {
	t.Parallel()
	ch, _ := deepItems(t, "bu_items", 0)
	assertNotCommitted(t, doHTTP(t, ch.BatchUpdate(), http.MethodPatch, "/bu_items/_batch", `{"items":[{"title":"no id here"}]}`, asUser("alice")), "batch update without IDs")
}

func TestBatchUpdate_NonexistentIDs(t *testing.T) {
	t.Parallel()
	ch, _ := deepItems(t, "bn_items", 0)
	rr := doHTTP(t, ch.BatchUpdate(), http.MethodPatch, "/bn_items/_batch", `{"items":[{"id":"nonexistent-xyz","title":"hacked"}]}`, asUser("alice"))
	requireNot500(t, rr, "batch", "batch update with nonexistent ID")
	assertNotCommitted(t, rr, "batch update with nonexistent ID")
}

func TestBatchDelete_EmptyIDList(t *testing.T) {
	batchEmptyPayloadRejected(t, "bd_items", http.MethodDelete, "/bd_items/_batch", `{"ids":[]}`, "empty ids array in batch delete", (*CrudHandler).BatchDelete)
}

func TestBatchDelete_NonexistentIDs(t *testing.T) {
	t.Parallel()
	ch, _ := deepItems(t, "bdn_items", 0)
	rr := doHTTP(t, ch.BatchDelete(), http.MethodDelete, "/bdn_items/_batch", `{"ids":["ghost-1","ghost-2"]}`, asUser("alice"))
	requireNot500(t, rr, "batch", "batch delete with nonexistent IDs")
	assertNotCommitted(t, rr, "batch delete with nonexistent IDs")
}

func TestBatchCreate_HookRollback(t *testing.T) {
	t.Parallel()
	ch, db := edgeOwned(t, "hr_items", strField("title", true))
	ch.Hooks.RegisterHook(hook.BeforeCreate, func(_ context.Context, payload any) error {
		if body, ok := payload.(map[string]any); ok {
			if title, _ := body["title"].(string); strings.Contains(title, "blocked") {
				return fmt.Errorf("title contains blocked word")
			}
		}
		return nil
	})
	rr := doHTTP(t, ch.BatchCreate(), http.MethodPost, "/hr_items/_batch", `{"items":[{"title":"safe"},{"title":"blocked content"}]}`, asUser("alice"))
	w2RowCount(t, db, "hr_items", "", 0)
	assertNotCommitted(t, rr, "hook rejection batch")
}

func TestBatchUpdate_OwnerScopeEnforced(t *testing.T) {
	t.Parallel()
	ch, db := deepItems(t, "bou_items", 0)
	seedRows(t, db, "bou_items", []map[string]any{
		{"id": "bou-alice", "user_id": "alice", "title": "alice original"},
		{"id": "bou-bob", "user_id": "bob", "title": "bob original"},
	})
	doHTTP(t, ch.BatchUpdate(), http.MethodPatch, "/bou_items/_batch",
		`{"items":[{"id":"bou-alice","title":"alice updated"},{"id":"bou-bob","title":"bob hacked"}]}`, asUser("alice"))
	if title := w2QueryStr(t, db, "SELECT title FROM bou_items WHERE id = ?", "bou-bob"); title == "bob hacked" {
		t.Errorf("SECURITY: [batch] batch update modified other user's record")
	}
}

// --- Include / relation attacks ---

func TestInclude_DeeplyNested(t *testing.T) {
	t.Parallel()
	ch, _ := deepItems(t, "dn_items", 0)
	requireNot500(t, doHTTP(t, ch.List(), http.MethodGet, "/dn_items?include=a.b.c.d.e.f", nil, asUser("alice")), "include", "deeply nested include")
}

func TestInclude_CircularRelation(t *testing.T) {
	t.Parallel()
	cfg := makeEntityConfig("circular_items", "circular_items", "user_id", []schema.Field{strField("user_id", true), strField("title")}, func(c *entity.EntityConfig) {
		c.Relations = []entity.Relation{
			{Name: "parent", Type: entity.RelManyToOne, Entity: "circular_items", ForeignKey: []string{"parent_id"}},
			{Name: "children", Type: entity.RelHasMany, Entity: "circular_items", ForeignKey: []string{"parent_id"}},
		}
	})
	ch, _ := newTestHandler(t, cfg, `CREATE TABLE circular_items (id TEXT PRIMARY KEY, user_id TEXT NOT NULL, title TEXT, parent_id TEXT)`)
	requireNot500(t, doHTTP(t, ch.List(), http.MethodGet, "/circular_items?include=parent.children", nil, asUser("alice")), "include", "circular relation include")
}

func TestInclude_NonexistentRelation(t *testing.T) {
	t.Parallel()
	ch, _ := deepItems(t, "nr_items", 0)
	if rr := doHTTP(t, ch.List(), http.MethodGet, "/nr_items?include=nonexistent_relation", nil, asUser("alice")); rr.Code == http.StatusOK {
		t.Errorf("SECURITY: [include] unknown relation returned 200")
	}
}

func TestInclude_SQLInjectionInRelationName(t *testing.T) {
	sqlInjectionLeavesTableIntact(t, "sqli_items", "/sqli_items?include=users%3BDROP%20TABLE%20sqli_items", "include", "include parameter", "relation name SQL payload", "include")
}

func TestInclude_SensitiveRelationNotExposed(t *testing.T) {
	t.Parallel()
	ch, db := edgeOwned(t, "sr_items", strField("title"), schema.Field{Name: "password_hash", Type: schema.String, Hidden: true})
	seedRows(t, db, "sr_items", []map[string]any{{"id": "sr-1", "user_id": "alice", "title": "visible", "password_hash": "super_secret_hash"}})
	rr := doHTTP(t, ch.List(), http.MethodGet, "/sr_items", nil, asUser("alice"))
	wantStatus(t, rr, http.StatusOK)
	assertBodyNotContains(t, rr, "super_secret_hash", "include", "hidden password_hash leaked")
}

func TestNestedFilter_SQLInjection(t *testing.T) {
	t.Parallel()
	ch, db := nestedFilterPosts(t, "nf")
	doHTTP(t, ch.List(), http.MethodGet, "/nf_posts?author.name=Robert%27%29%3BDROP%20TABLE%20nf_users%3B--", nil, asUser("alice"))
	w2RowCount(t, db, "nf_users", "", 0)
}

func TestNestedFilter_DeeplyNested(t *testing.T) {
	t.Parallel()
	ch, _ := deepItems(t, "dnf_items", 0)
	wantStatus(t, doHTTP(t, ch.List(), http.MethodGet, "/dnf_items?a.b.c.d.e=value", nil, asUser("alice")), http.StatusBadRequest)
}

func TestNestedFilter_NonexistentField(t *testing.T) {
	t.Parallel()
	ch, _ := nestedFilterPosts(t, "nff")
	usersEnt := entity.Define("nff_users", entity.EntityConfig{Table: "nff_users", Fields: []schema.Field{strField("name")}}.WithTimestamps(false))
	ch.Registry = stubRegistry{byName: map[string]*entity.Entity{"nff_users": usersEnt}}
	wantStatus(t, doHTTP(t, ch.List(), http.MethodGet, "/nff_posts?author.nonexistent_field=value", nil, asUser("alice")), http.StatusBadRequest)
}

func TestInclude_LimitBypassViaInclude(t *testing.T) {
	t.Parallel()
	ch, _ := deepItems(t, "lbv_items", 5, func(c *entity.EntityConfig) { c.Pagination = &entity.PaginationConfig{MaxListLimit: 2} })
	if rr := doHTTP(t, ch.List(), http.MethodGet, "/lbv_items?limit=100&include=nonexistent", nil, asUser("alice")); rr.Code == http.StatusOK {
		if resp := decodeListResponse(t, rr.Body.String()); len(resp.Data) > 2 {
			t.Errorf("SECURITY: [include] MaxListLimit=2 bypassed with %d rows", len(resp.Data))
		}
	}
}

func TestInclude_CountQueryExcludesRelations(t *testing.T) {
	t.Parallel()
	ch, _ := deepItems(t, "cq_items", 3)
	rr := doHTTP(t, ch.List(), http.MethodGet, "/cq_items", nil, asUser("alice"))
	wantStatus(t, rr, http.StatusOK)
	if resp := decodeListResponse(t, rr.Body.String()); resp.Total != 3 {
		t.Errorf("SECURITY: [include] count query total=%d, want 3", resp.Total)
	}
}

// --- Streaming / list attacks ---

func TestStreaming_ContentTypeSet(t *testing.T) {
	t.Parallel()
	ch, _ := deepItems(t, "ct_items", 2)
	rr := doHTTP(t, ch.List(), http.MethodGet, "/ct_items?stream=true", nil, asUser("alice"))
	wantStatus(t, rr, http.StatusOK)
	if ct := rr.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Errorf("SECURITY: [streaming] Content-Type=%q, want application/json", ct)
	}
}

func TestStreaming_LimitEnforced(t *testing.T) {
	t.Parallel()
	ch, _ := deepItems(t, "sl_items", 10, func(c *entity.EntityConfig) { c.Pagination = &entity.PaginationConfig{MaxListLimit: 3} })
	rr := doHTTP(t, ch.List(), http.MethodGet, "/sl_items?stream=true&limit=1000", nil, asUser("alice"))
	wantStatus(t, rr, http.StatusOK)
	if itemCount := strings.Count(rr.Body.String(), `"title"`); itemCount > 3 {
		t.Fatalf("MaxListLimit unenforced in stream: ~%d rows, want <=3", itemCount)
	}
}

func TestStreaming_AbortedConnectionCleanup(t *testing.T) {
	t.Parallel()
	ch, db := deepItems(t, "ac_items", 5)
	ctx, cancel := context.WithCancel(context.Background())
	req := buildTestRequest(t, http.MethodGet, "/ac_items?stream=true", nil, asUser("alice")).WithContext(ctx)
	rr, done := httptest.NewRecorder(), make(chan struct{})
	go func() { defer close(done); ch.List()(rr, req) }()
	time.Sleep(10 * time.Millisecond)
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Errorf("SECURITY: [streaming] handler did not return after context cancel")
	}
	w2RowCount(t, db, "ac_items", "", 5)
}

func TestStreaming_ConcurrentStreams(t *testing.T) {
	t.Parallel()
	ch, _ := deepItems(t, "cs_items", 3)
	var wg sync.WaitGroup
	for range 5 {
		wg.Go(func() {
			if rr := doHTTP(t, ch.List(), http.MethodGet, "/cs_items?stream=true", nil, asUser("alice")); rr.Code != http.StatusOK {
				t.Errorf("SECURITY: [streaming] concurrent stream returned %d", rr.Code)
			}
		})
	}
	wg.Wait()
}

func TestList_SortInjection(t *testing.T) {
	sqlInjectionLeavesTableIntact(t, "si_items", "/si_items?sort=name%3BDROP%20TABLE%20si_items", "list", "?sort=", "sort parameter SQL payload", "sort")
}

func TestList_FilterInjection(t *testing.T) {
	sqlInjectionLeavesTableIntact(t, "fi_items", "/fi_items?title=Robert%27%29%3BDROP%20TABLE%20fi_items%3B--", "list", "?title=", "filter value SQL payload", "filter")
}

func TestList_FieldsParameterSQLInjection(t *testing.T) {
	sqlInjectionLeavesTableIntact(t, "fpi_items", "/fpi_items?fields=id%2Ctitle%3BDROP%20TABLE%20fpi_items", "list", "?fields=", "fields parameter SQL payload", "fields")
}

func TestList_WhereClauseFromHook(t *testing.T) {
	t.Parallel()
	ch, db := edgeOwned(t, "hc_items", strField("title"), strField("category"))
	ch.Hooks.RegisterHook(hook.BeforeList, func(_ context.Context, payload any) error {
		if lp, ok := payload.(*hook.ListPayload); ok {
			lp.AddWhere("category = $1", "public")
		}
		return nil
	})
	seedRows(t, db, "hc_items", []map[string]any{
		{"id": "hc-1", "user_id": "alice", "title": "public doc", "category": "public"},
		{"id": "hc-2", "user_id": "alice", "title": "private doc", "category": "private"},
	})
	rr := doHTTP(t, ch.List(), http.MethodGet, "/hc_items", nil, asUser("alice"))
	wantStatus(t, rr, http.StatusOK)
	resp := decodeListResponse(t, rr.Body.String())
	if len(resp.Data) == 0 {
		t.Errorf("SECURITY: [list] hook WHERE returned 0 rows, want public row")
	}
	for _, row := range resp.Data {
		if cat, ok := row["category"]; ok && cat != "public" {
			t.Errorf("SECURITY: [list] hook WHERE leaked category=%v", cat)
		}
	}
}

func TestList_ConcurrentOwnerScope(t *testing.T) {
	t.Parallel()
	ch, db := deepItems(t, "co_items", 0)
	seedRows(t, db, "co_items", []map[string]any{
		{"id": "co-alice-1", "user_id": "alice", "title": "alice secret"},
		{"id": "co-bob-1", "user_id": "bob", "title": "bob secret"},
	})
	var wg sync.WaitGroup
	for _, pair := range [][2]string{{"alice", "bob secret"}, {"bob", "alice secret"}} {
		for range 20 {
			wg.Add(1)
			go func(uid, forbidden string) {
				defer wg.Done()
				rr := doHTTP(t, ch.List(), http.MethodGet, "/co_items", nil, asUser(uid))
				if rr.Code != http.StatusOK {
					t.Errorf("SECURITY: [list] concurrent list for %q returned %d", uid, rr.Code)
					return
				}
				assertBodyNotContains(t, rr, forbidden, "list", "concurrent list leaks other user's data")
			}(pair[0], pair[1])
		}
	}
	wg.Wait()
}

func TestList_EmptyResultValidJSON(t *testing.T) {
	t.Parallel()
	ch, _ := deepItems(t, "ej_items", 0)
	rr := doHTTP(t, ch.List(), http.MethodGet, "/ej_items", nil, asUser("alice"))
	wantStatus(t, rr, http.StatusOK)
	resp := decodeListResponse(t, rr.Body.String())
	if resp.Data == nil || resp.Total != 0 {
		t.Errorf("SECURITY: [list] empty result data=%v total=%d, want []/0", resp.Data, resp.Total)
	}
}
