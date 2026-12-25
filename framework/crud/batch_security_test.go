package crud

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/access"
)

type refLog struct {
	mu     sync.Mutex
	denyID string
	refs   []access.Ref
}

func (l *refLog) decide(_ context.Context, _ []string, _ access.Permission, res access.Ref) access.Decision {
	l.mu.Lock()
	l.refs = append(l.refs, res)
	l.mu.Unlock()
	if res.Type == "docs" && res.ID == l.denyID {
		return access.DecisionDeny
	}
	return access.DecisionAbstain
}

func (l *refLog) sawID(id string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, r := range l.refs {
		if r.ID == id {
			return true
		}
	}
	return false
}

func batchDeciderWorld(t *testing.T) (*CrudHandler, func() (string, int), func(method, body string) *http.Request, *refLog) {
	t.Helper()
	ch, db := setupPermissionedHandler(t)
	mustExec(t, db, `INSERT INTO docs (id, body) VALUES ('locked','ORIGINAL'),('free','free')`)
	dl := &refLog{denyID: "locked"}
	mk := func(method, body string) *http.Request {
		return reqWithDecider(grantReq(buildTestRequest(t, method, "/docs/_batch", body), "docs:write", "docs:delete"), dl.decide)
	}
	read := func() (string, int) {
		var b string
		_ = db.QueryRow(`SELECT body FROM docs WHERE id='locked'`).Scan(&b)
		return b, rowCount(t, db, "docs", "id = 'locked'")
	}
	return ch, read, mk, dl
}

func decodeBatch(t *testing.T, rec *httptest.ResponseRecorder) BatchResponse {
	t.Helper()
	return decodeJSON[BatchResponse](t, rec)
}

func batchEnvelopeHandler(t *testing.T) (*CrudHandler, *sql.DB) {
	t.Helper()
	return setupSecurityTestHandler(t, makeEntityConfig("posts", "posts", "", []schema.Field{strField("title", true)}),
		`CREATE TABLE posts (id TEXT PRIMARY KEY, title TEXT)`)
}

func batchEnvelopeRequest(t *testing.T, method, body string) *http.Request {
	t.Helper()
	return buildTestRequest(t, method, "/posts/_batch", body, asUser("u1"))
}

func assertBatchEnvelope(t *testing.T, seed []map[string]any, method, body string, serve func(*CrudHandler) http.HandlerFunc, wantCode, wantRows int, wantTitle string) {
	t.Helper()
	ch, db := batchEnvelopeHandler(t)
	seedRows(t, db, "posts", seed)
	rec := httptest.NewRecorder()
	serve(ch)(rec, batchEnvelopeRequest(t, method, body))
	wantStatus(t, rec, wantCode)
	if n := rowCount(t, db, "posts"); n != wantRows {
		t.Fatalf("rows = %d, want %d", n, wantRows)
	}
	if wantTitle != "" {
		var got string
		mustNoErr(t, db.QueryRow("SELECT title FROM posts WHERE id = 'p1'").Scan(&got))
		if got != wantTitle {
			t.Fatalf("title = %q, want %q", got, wantTitle)
		}
	}
}

func TestBatchUpdateAsksDeciderPerItem(t *testing.T) {
	ch, read, mk, dl := batchDeciderWorld(t)
	rec := httptest.NewRecorder()
	ch.BatchUpdate()(rec, mk(http.MethodPatch, `{"items":[{"id":"free","body":"ok"},{"id":"locked","body":"PWNED-BY-BATCH"}]}`))
	resp := decodeBatch(t, rec)
	if resp.Committed || rec.Code != http.StatusBadRequest || resp.Results[1].Error != "access denied" {
		t.Fatalf("batch update = %d %+v, want 400 rollback with access denied", rec.Code, resp)
	}
	if b, _ := read(); b != "ORIGINAL" || !dl.sawID("locked") {
		t.Fatalf("body=%q sawLocked=%v refs=%+v", b, dl.sawID("locked"), dl.refs)
	}
}

func TestBatchDeleteAsksDeciderPerItem(t *testing.T) {
	ch, read, mk, _ := batchDeciderWorld(t)
	rec := httptest.NewRecorder()
	ch.BatchDelete()(rec, mk(http.MethodDelete, `{"ids":["free","locked"]}`))
	if resp := decodeBatch(t, rec); resp.Committed || resp.Results[1].Error != "access denied" {
		t.Fatalf("batch delete = %+v, want rollback with access denied", resp)
	}
	if _, n := read(); n != 1 {
		t.Fatalf("denied row deleted (rows=%d)", n)
	}
}

func TestBatchWritesAllowedIDsCommit(t *testing.T) {
	ch, _, mk, _ := batchDeciderWorld(t)
	for _, tc := range []struct {
		method, body string
		serve        http.HandlerFunc
	}{
		{http.MethodPatch, `{"items":[{"id":"free","body":"ok"}]}`, ch.BatchUpdate()},
		{http.MethodDelete, `{"ids":["free"]}`, ch.BatchDelete()},
	} {
		rec := httptest.NewRecorder()
		tc.serve(rec, mk(tc.method, tc.body))
		if !decodeBatch(t, rec).Committed {
			t.Fatalf("allowed %s did not commit: %s", tc.method, rec.Body.String())
		}
	}
}

func TestBatchEnvelopeRejectsDuplicateKeys(t *testing.T) {
	t.Run("create", func(t *testing.T) {
		assertBatchEnvelope(t, nil, http.MethodPost, `{"items":[{"title":"benign"}],"items":[{"title":"evil-dup"}]}`, (*CrudHandler).BatchCreate, http.StatusBadRequest, 0, "")
	})
	t.Run("update", func(t *testing.T) {
		assertBatchEnvelope(t, []map[string]any{{"id": "p1", "title": "original"}}, http.MethodPatch,
			`{"items":[{"id":"p1","title":"benign"}],"items":[{"id":"p1","title":"evil-dup"}]}`, (*CrudHandler).BatchUpdate, http.StatusBadRequest, 1, "original")
	})
	t.Run("delete", func(t *testing.T) {
		assertBatchEnvelope(t, []map[string]any{{"id": "p1", "title": "keep1"}, {"id": "p2", "title": "keep2"}}, http.MethodDelete,
			`{"ids":["p1"],"ids":["p2"]}`, (*CrudHandler).BatchDelete, http.StatusBadRequest, 2, "")
	})
}

func TestBatchEnvelopeRejectsCaseFoldedKey(t *testing.T) {
	t.Run("create", func(t *testing.T) {
		assertBatchEnvelope(t, nil, http.MethodPost, `{"Items":[{"title":"evil-fold"}]}`, (*CrudHandler).BatchCreate, http.StatusBadRequest, 0, "")
	})
	t.Run("delete", func(t *testing.T) {
		assertBatchEnvelope(t, []map[string]any{{"id": "p1", "title": "keep"}}, http.MethodDelete, `{"IDs":["p1"]}`, (*CrudHandler).BatchDelete, http.StatusBadRequest, 1, "")
	})
}

func TestBatchEnvelopeRejectsUnknownKey(t *testing.T) {
	assertBatchEnvelope(t, nil, http.MethodPost, `{"items":[{"title":"a"}],"smuggled":"x"}`, (*CrudHandler).BatchCreate, http.StatusBadRequest, 0, "")
}

func TestBatchEnvelopeAcceptsSingleKeyBody(t *testing.T) {
	t.Run("create", func(t *testing.T) {
		assertBatchEnvelope(t, nil, http.MethodPost, `{"items":[{"title":"ok"}]}`, (*CrudHandler).BatchCreate, http.StatusOK, 1, "")
	})
	t.Run("update", func(t *testing.T) {
		assertBatchEnvelope(t, []map[string]any{{"id": "p1", "title": "original"}}, http.MethodPatch, `{"items":[{"id":"p1","title":"updated"}]}`, (*CrudHandler).BatchUpdate, http.StatusOK, 1, "updated")
	})
	t.Run("delete", func(t *testing.T) {
		assertBatchEnvelope(t, []map[string]any{{"id": "p1", "title": "gone"}}, http.MethodDelete, `{"ids":["p1"]}`, (*CrudHandler).BatchDelete, http.StatusOK, 0, "")
	})
}

func TestBatch_DatabaseErrorDoesNotLeakDriverText(t *testing.T) {
	for _, tc := range []struct {
		name, method, body string
		serve              func(*CrudHandler) http.HandlerFunc
	}{
		{"batch create", http.MethodPost, `{"items":[{"title":"hello"}]}`, (*CrudHandler).BatchCreate},
		{"batch update", http.MethodPatch, `{"items":[{"id":"p1","title":"changed"}]}`, (*CrudHandler).BatchUpdate},
		{"batch delete", http.MethodDelete, `{"ids":["p1"]}`, (*CrudHandler).BatchDelete},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ch, db := batchEnvelopeHandler(t)
			mustNoErr(t, db.Close())
			rec := doHTTP(t, tc.serve(ch), tc.method, "/posts/_batch", tc.body, asUser("alice"))
			wantStatus(t, rec, http.StatusInternalServerError)
			if body := strings.ToLower(rec.Body.String()); strings.Contains(body, "database is closed") || strings.Contains(body, "sql:") {
				t.Fatalf("SECURITY: [batch-error] %s leaked raw driver text: %s", tc.name, rec.Body.String())
			}
		})
	}
}

func raceOwnerHandler(t *testing.T, table string) (*CrudHandler, *sql.DB) {
	t.Helper()
	return setupSecurityTestHandler(t, makeEntityConfig(table, table, "user_id", []schema.Field{strField("user_id", true), strField("content")}),
		`CREATE TABLE `+table+` (id TEXT PRIMARY KEY, user_id TEXT NOT NULL, content TEXT)`)
}

func assertRaceOwnerRows(t *testing.T, db *sql.DB) {
	t.Helper()
	rows, err := db.Query("SELECT user_id, content FROM race_notes")
	mustNoErr(t, err)
	defer rows.Close()
	for rows.Next() {
		var uid, content string
		mustNoErr(t, rows.Scan(&uid, &content))
		if uid != "alice" && uid != "bob" {
			t.Errorf("SECURITY: [batch_race] unexpected user_id=%q (content=%q)", uid, content)
		}
	}
	mustNoErr(t, rows.Err())
}

func TestBatchRace_ConcurrentCreatePreservesOwner(t *testing.T) {
	users, concurrency := []string{"alice", "bob"}, min(runtime.GOMAXPROCS(0)*10, 20)
	for range 100 {
		ch, db := raceOwnerHandler(t, "race_notes")
		var wg sync.WaitGroup
		for i := range concurrency {
			wg.Add(1)
			go func(u string) {
				defer wg.Done()
				doHTTP(t, ch.Create(), http.MethodPost, "/race_notes", `{"content":"test data"}`, asUser(u))
			}(users[i%2])
		}
		wg.Wait()
		assertRaceOwnerRows(t, db)
	}
}

func TestBatchRace_ConcurrentDeleteScopedToOwner(t *testing.T) {
	for range 50 {
		ch, db := raceOwnerHandler(t, "race_del")
		seedRows(t, db, "race_del", []map[string]any{
			{"id": "bob-keep", "user_id": "bob", "content": "bob must survive"},
			{"id": "alice-del", "user_id": "alice", "content": "alice to delete"},
		})
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			doHTTP(t, ch.Delete(), http.MethodDelete, "/race_del/alice-del", nil, asUser("alice"), withPathID("alice-del"))
		}()
		go func() {
			defer wg.Done()
			doHTTP(t, ch.Get(), http.MethodGet, "/race_del/bob-keep", nil, asUser("bob"), withPathID("bob-keep"))
		}()
		wg.Wait()
		if rowCount(t, db, "race_del", "id = 'bob-keep'") != 1 {
			t.Errorf("SECURITY: [batch_race] bob's record was deleted by concurrent operations")
		}
	}
}
