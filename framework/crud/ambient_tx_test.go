package crud

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"maps"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
	"uuid"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/db"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/event"
	"github.com/DonaldMurillo/gofastr/framework/hook"
	"github.com/DonaldMurillo/gofastr/framework/owner"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
	"github.com/DonaldMurillo/gofastr/internal/pgtest"
)

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}
func (s *syncBuffer) String() string { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

func mustVal[T any](v T, err error) func(testing.TB) T {
	return func(t testing.TB) T { t.Helper(); mustNoErr(t, err); return v }
}
func mustEq[T comparable](t testing.TB, what string, got, want T) {
	t.Helper()
	if got != want {
		t.Fatalf("%s = %v, want %v", what, got, want)
	}
}

func waitChan[T any](t testing.TB, ch <-chan T, d time.Duration, msg string) (got T) {
	t.Helper()
	select {
	case got = <-ch:
		return got
	case <-time.After(d):
		t.Fatal(msg)
		return got
	}
}

func wantQuiet[T any](t testing.TB, ch <-chan T, d time.Duration, msg string) {
	t.Helper()
	select {
	case v := <-ch:
		t.Fatalf("%s: %v", msg, v)
	case <-time.After(d):
	}
}

func mustBeginTx(t *testing.T, conn *sql.DB) *sql.Tx {
	t.Helper()
	tx := mustVal(conn.Begin())(t)
	t.Cleanup(func() { _ = tx.Rollback() })
	return tx
}

func txBoundSetup(t *testing.T, ch *CrudHandler, conn *sql.DB) (*CrudHandler, *sql.Tx, <-chan event.Event) {
	t.Helper()
	got := subscribeBusEvent(t, ch, event.EntityCreated)
	tx := mustBeginTx(t, conn)
	bound := *ch
	bound.DB = tx
	return &bound, tx, got
}

func runAmbientDelete(t *testing.T, op string, finish func(*sql.Tx) error) <-chan event.Event {
	ch, conn := covNotesHandler(t)
	if op != "hard" {
		ch.Entity.Config.Scope.SoftDelete = true
		mustExec(t, conn, `ALTER TABLE notes ADD COLUMN deleted_at TIMESTAMP`)
	}
	mustExec(t, conn, `INSERT INTO notes (id, title) VALUES ('note', 'test')`)
	if op == "purge" {
		mustExec(t, conn, `UPDATE notes SET deleted_at = CURRENT_TIMESTAMP`)
	}
	got, tx := subscribeBusEvent(t, ch, event.EntityDeleted), mustBeginTx(t, conn)
	ctx := db.WithTx(WithServerWrites(context.Background()), tx)
	if op == "purge" {
		mustNoErr(t, ch.PurgeOne(ctx, "note"))
	} else {
		mustNoErr(t, ch.DeleteOne(ctx, "note"))
	}
	wantQuiet(t, got, 50*time.Millisecond, "delete announced before transaction ended")
	mustNoErr(t, finish(tx))
	return got
}

func TestAmbientDeleteFollowsCommit(t *testing.T) {
	for _, op := range []string{"soft", "hard", "purge"} {
		t.Run(op+"/rollback", func(t *testing.T) {
			wantQuiet(t, runAmbientDelete(t, op, (*sql.Tx).Rollback), 500*time.Millisecond, "rolled-back delete announced")
		})
		t.Run(op+"/commit", func(t *testing.T) {
			waitChan(t, runAmbientDelete(t, op, (*sql.Tx).Commit), 500*time.Millisecond, "committed delete not announced")
		})
	}
}

func setupNullUpdateTx(t *testing.T) (*sql.Tx, <-chan event.Event) {
	t.Helper()
	ch, dbc := covNotesHandler(t)
	created := mustVal(ch.CreateOne(context.Background(), map[string]any{"title": "kept", "body": "text"}))(t)
	got, tx := subscribeBusEvent(t, ch, event.EntityUpdated), mustBeginTx(t, dbc)
	mustVal(ch.UpdateOne(db.WithTx(context.Background(), tx), fmt.Sprint(created[ch.convertKey(ch.PrimaryKey[0])]), map[string]any{"body": nil}))(t)
	return tx, got
}

func TestAmbientNullUpdateRollbackSilent(t *testing.T) {
	tx, got := setupNullUpdateTx(t)
	mustNoErr(t, tx.Rollback())
	wantQuiet(t, got, time.Second, "EntityUpdated published for a rolled-back NULL-only edit")
}

func TestAmbientNullUpdateCommitEmits(t *testing.T) {
	tx, got := setupNullUpdateTx(t)
	mustNoErr(t, tx.Commit())
	waitChan(t, got, time.Second, "no EntityUpdated for a committed NULL-only edit")
}

func TestAmbientUpdateWithTimestampsAndJSONFollowsCommit(t *testing.T) {
	ch, dbc := newTestHandler(t, entity.EntityConfig{
		Name: "ts_notes", Table: "ts_notes",
		Fields: []schema.Field{
			strField("title", true),
			{Name: "meta", Type: schema.JSON},
		},
	}.WithTimestamps(true), `CREATE TABLE ts_notes (id TEXT PRIMARY KEY, title TEXT, meta TEXT, created_at DATETIME, updated_at DATETIME)`)
	created := mustVal(ch.CreateOne(context.Background(), map[string]any{"title": "v1", "meta": 42}))(t)
	id := fmt.Sprint(created[ch.convertKey(ch.PrimaryKey[0])])

	t.Run("rollback", func(t *testing.T) {
		got, tx := subscribeBusEvent(t, ch, event.EntityUpdated), mustBeginTx(t, dbc)
		mustVal(ch.UpdateOne(db.WithTx(context.Background(), tx), id, map[string]any{"title": "rolled", "meta": true}))(t)
		mustNoErr(t, tx.Rollback())
		wantQuiet(t, got, 400*time.Millisecond, "rolled-back timestamped update announced")
	})
	t.Run("commit", func(t *testing.T) {
		got, tx := subscribeBusEvent(t, ch, event.EntityUpdated), mustBeginTx(t, dbc)
		mustVal(ch.UpdateOne(db.WithTx(context.Background(), tx), id, map[string]any{"title": "v2", "meta": true}))(t)
		mustNoErr(t, tx.Commit())
		waitChan(t, got, time.Second, "no EntityUpdated for committed timestamped/JSON update")
	})
}

func TestAmbientUpdateAfterHookRedactionFollowsCommit(t *testing.T) {
	ch, dbc := covNotesHandler(t)
	ch.Hooks = hook.NewHookRegistry()
	ch.Hooks.RegisterHook(hook.AfterUpdate, func(_ context.Context, data any) error {
		if row, ok := data.(map[string]any); ok {
			row["title"] = "REDACTED"
		}
		return nil
	})
	created := mustVal(ch.CreateOne(context.Background(), map[string]any{"title": "secret"}))(t)
	id := fmt.Sprint(created[ch.convertKey(ch.PrimaryKey[0])])

	t.Run("rollback", func(t *testing.T) {
		got, tx := subscribeBusEvent(t, ch, event.EntityUpdated), mustBeginTx(t, dbc)
		mustVal(ch.UpdateOne(db.WithTx(context.Background(), tx), id, map[string]any{"title": "phantom"}))(t)
		mustNoErr(t, tx.Rollback())
		wantQuiet(t, got, 400*time.Millisecond, "rolled-back redacted update announced")
	})
	t.Run("commit", func(t *testing.T) {
		got, tx := subscribeBusEvent(t, ch, event.EntityUpdated), mustBeginTx(t, dbc)
		mustVal(ch.UpdateOne(db.WithTx(context.Background(), tx), id, map[string]any{"title": "updated"}))(t)
		mustNoErr(t, tx.Commit())
		waitChan(t, got, time.Second, "no EntityUpdated for committed update mutated by AfterUpdate")
	})
}

func TestAmbientRestoreFollowsCommit(t *testing.T) {
	setup := func(t *testing.T) (*CrudHandler, *sql.DB, string) {
		ch, conn := covNotesHandler(t)
		ch.Entity.Config.Scope.SoftDelete = true
		mustExec(t, conn, `ALTER TABLE notes ADD COLUMN deleted_at TIMESTAMP`)
		mustExec(t, conn, `INSERT INTO notes (id, title, deleted_at) VALUES ('n1', 'test', '2027-01-01T00:00:00.000000Z')`)
		return ch, conn, "n1"
	}
	t.Run("rollback", func(t *testing.T) {
		ch, conn, id := setup(t)
		got, tx := subscribeBusEvent(t, ch, event.EntityUpdated), mustBeginTx(t, conn)
		mustNoErr(t, ch.RestoreOne(db.WithTx(WithServerWrites(context.Background()), tx), id))
		mustNoErr(t, tx.Rollback())
		wantQuiet(t, got, 400*time.Millisecond, "rolled-back restore announced")
	})
	t.Run("commit", func(t *testing.T) {
		ch, conn, id := setup(t)
		got, tx := subscribeBusEvent(t, ch, event.EntityUpdated), mustBeginTx(t, conn)
		mustNoErr(t, ch.RestoreOne(db.WithTx(WithServerWrites(context.Background()), tx), id))
		mustNoErr(t, tx.Commit())
		waitChan(t, got, time.Second, "committed restore not announced")
	})
}

func TestAmbientOverwriteBeforeProbeLogsDrop(t *testing.T) {
	prevOut := log.Writer()
	var logs syncBuffer
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(prevOut) })

	ch, dbc := covNotesHandler(t)
	created := mustVal(ch.CreateOne(context.Background(), map[string]any{"title": "v0"}))(t)
	id := fmt.Sprint(created[ch.convertKey(ch.PrimaryKey[0])])

	got, tx := subscribeBusEvent(t, ch, event.EntityUpdated), mustBeginTx(t, dbc)
	ctx := db.WithTx(context.Background(), tx)
	mustVal(ch.UpdateOne(ctx, id, map[string]any{"title": "v1"}))(t)
	mustVal(ch.UpdateOne(ctx, id, map[string]any{"title": "v2"}))(t)
	mustNoErr(t, tx.Commit())

	ev := waitChan(t, got, time.Second, "latest committed update was not announced")
	rec := ev.Data.(map[string]any)[eventKeyRecord].(map[string]any)
	mustEq(t, "announced title", rec["title"], any("v2"))

	deadline := time.After(time.Second)
	for !strings.Contains(logs.String(), "row did not match") {
		select {
		case <-deadline:
			t.Fatalf("superseded ambient update dropped silently with no log; log=%q", logs.String())
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func TestReadsInTxSeeOwnWrites(t *testing.T) {
	booksCfg := scopedEntity("books", "user_id", false, false, strField("author_id"), intField("pages"))
	booksCfg.Relations = []entity.Relation{entity.BelongsTo("author", "authors", "author_id")}
	h, _, conn := newGraphHandlers(t, []entity.EntityConfig{
		scopedEntity("authors", "user_id", false, false, strField("name")), booksCfg,
	}, `CREATE TABLE authors (id TEXT PRIMARY KEY, user_id TEXT NOT NULL, name TEXT)`,
		`CREATE TABLE books (id TEXT PRIMARY KEY, user_id TEXT NOT NULL, author_id TEXT, pages INTEGER)`)
	user := handler.SetUser(context.Background(), &testUser{id: "alice"})
	old := mustVal(h["books"].CreateOne(user, map[string]any{"pages": 1}))(t)
	tx := mustBeginTx(t, conn)
	ctx, cancel := context.WithTimeout(db.WithTx(user, tx), 2*time.Second)
	defer cancel()
	aid := mustVal(h["authors"].CreateOne(ctx, map[string]any{"name": "Ann"}))(t)["id"].(string)
	b := mustVal(h["books"].CreateOne(ctx, map[string]any{"pages": 5, "author_id": aid}))(t)
	mustVal(h["authors"].GetOne(ctx, aid, nil))(t)
	mustEq(t, "ListAll rows", len(mustVal(h["authors"].ListAll(ctx, ListOptions{}))(t)), 1)
	mustEq(t, "CountAll", mustVal(h["authors"].CountAll(ctx, ListOptions{}))(t), 1)
	mustEq(t, "SumAll", mustVal(h["books"].SumAll(ctx, "pages", ListOptions{}))(t), "6")
	got := mustVal(h["books"].GetOne(ctx, b["id"].(string), []string{"author"}))(t)
	if inc, _ := got["author"].(map[string]any); inc == nil || inc["name"] != "Ann" {
		t.Fatalf("included author = %v, want Ann", got["author"])
	}
	mustEq(t, "UpdateAll", mustVal(NewTypedQuery[struct{ ID string }](h["books"]).Where(entity.NewStringColumn("id").Eq(old["id"].(string))).UpdateAll(ctx, map[string]any{"author_id": aid}))(t), 1)
	mustNoErr(t, tx.Commit())
}

func TestTxBoundBatchUndoesItsItems(t *testing.T) {
	ch, conn := cascadeNotesHandler(t, CaseSnake, "")
	bound, tx, _ := txBoundSetup(t, ch, conn)
	_, err := bound.BatchCreateMany(context.Background(), []map[string]any{{"title": "first"}, {"title": "second", "notes": []any{17}}})
	mustErr(t, err)
	var n int
	mustNoErr(t, tx.QueryRow(`SELECT COUNT(*) FROM posts`).Scan(&n))
	mustEq(t, "posts on tx after failed batch", n, 0)
	mustVal(bound.CreateOne(context.Background(), map[string]any{"title": "after"}))(t)
	mustNoErr(t, tx.Commit())
	mustEq(t, "posts after commit", rowCount(t, conn, "posts"), 1)
}

func TestTxBoundCascadeAnnouncesChild(t *testing.T) {
	ch, conn := cascadeNotesHandler(t, CaseSnake, "")
	bound, tx, got := txBoundSetup(t, ch, conn)
	ctx, queue := db.WithTxQueue(context.Background(), tx)
	mustVal(bound.CreateOne(ctx, map[string]any{"title": "t", "notes": []any{map[string]any{"status": "published", "body": "child"}}}))(t)
	mustNoErr(t, tx.Commit())
	queue.RunAfterCommit()
	for range 2 {
		waitChan(t, got, 2*time.Second, "the post and its note were not both announced")
	}
}

func TestTxBoundRollbackAnnouncesNothing(t *testing.T) {
	ch, conn := covNotesHandler(t)
	bound, tx, got := txBoundSetup(t, ch, conn)
	mustVal(bound.CreateOne(context.Background(), map[string]any{"title": "phantom"}))(t)
	mustNoErr(t, tx.Rollback())
	wantQuiet(t, got, 500*time.Millisecond, "rolled-back write on a tx-bound handler announced")
}

func TestTxBoundQueueEmitsAfterCommit(t *testing.T) {
	ch, conn := covNotesHandler(t)
	bound, tx, got := txBoundSetup(t, ch, conn)
	ctx, queue := db.WithTxQueue(context.Background(), tx)
	mustVal(bound.CreateOne(ctx, map[string]any{"title": "kept"}))(t)
	wantQuiet(t, got, 200*time.Millisecond, "announced before commit")
	mustNoErr(t, tx.Commit())
	queue.RunAfterCommit()
	waitChan(t, got, 2*time.Second, "no EntityCreated after the queue drained")
}

func TestAmbientProbeDropsOnDeadline(t *testing.T) {
	prev, prevOut := ambientTxProbeTimeout, log.Writer()
	ambientTxProbeTimeout = 150 * time.Millisecond
	var logs syncBuffer
	log.SetOutput(&logs)
	t.Cleanup(func() { ambientTxProbeTimeout = prev; log.SetOutput(prevOut) })
	ch, conn := covNotesHandler(t)
	got, tx := subscribeBusEvent(t, ch, event.EntityCreated), mustBeginTx(t, conn)
	mustVal(ch.CreateOne(db.WithTx(context.Background(), tx), map[string]any{"title": "slow"}))(t)
	busy := make(chan struct{})
	go func() {
		defer close(busy)
		var n int
		_ = tx.QueryRow(`WITH RECURSIVE c(x) AS (SELECT 1 UNION ALL SELECT x+1 FROM c WHERE x < 30000000) SELECT count(*) FROM c`).Scan(&n)
	}()
	deadline := time.After(time.Second)
	for !strings.Contains(logs.String(), "still open after") {
		select {
		case <-busy:
			t.Fatal("the long statement finished first; the test proves nothing")
		case <-deadline:
			t.Fatalf("probe did not give up within 1s; log: %q", logs.String())
		case <-time.After(10 * time.Millisecond):
		}
	}
	select {
	case ev := <-got:
		t.Fatalf("event published for an unresolved transaction: %v", ev.Data)
	default:
	}
	<-busy
}

func TestLandedHonoursDeadline(t *testing.T) {
	_, conn := covNotesHandler(t)
	_ = mustBeginTx(t, conn)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- errOnly(landed(ctx, conn, event.EntityCreated, "notes", []string{"id"}, []any{"x"}, nil, false))
	}()
	mustErr(t, waitChan(t, done, 2*time.Second, "landed ignored its deadline"))
}

func TestLandedRetriesSQLiteBusy(t *testing.T) {
	dsn := "file:" + filepath.ToSlash(filepath.Join(t.TempDir(), "busy.db")) + "?_journal_mode=DELETE&_busy_timeout=1"
	db1 := mustVal(sql.Open("sqlite3", dsn))(t)
	t.Cleanup(func() { _ = db1.Close() })
	db2 := mustVal(sql.Open("sqlite3", dsn))(t)
	t.Cleanup(func() { _ = db2.Close() })
	mustExec(t, db1, `CREATE TABLE notes (id TEXT PRIMARY KEY, title TEXT)`)
	mustExec(t, db1, `INSERT INTO notes (id, title) VALUES ('n1', 'ok')`)

	conn, err := db2.Conn(context.Background())
	mustNoErr(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	mustNoErr(t, errOnly(conn.ExecContext(context.Background(), "BEGIN EXCLUSIVE")))
	go func() {
		time.Sleep(100 * time.Millisecond)
		_, _ = conn.ExecContext(context.Background(), "ROLLBACK")
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	ok, err := landed(ctx, db1, event.EntityCreated, "notes", []string{"id"}, []any{"n1"}, nil, false)
	mustNoErr(t, err)
	mustEq(t, "landed after busy clears", ok, true)
}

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

func phraseItemsHandler(t *testing.T, jsonCase JSONCase) *CrudHandler {
	t.Helper()
	ch, db := newTestHandler(t, entity.EntityConfig{
		Name: "items", Table: "items", Fields: []schema.Field{strField("title"), strField("body_text")},
		Exposure: &entity.ExposureConfig{Public: true},
	}.WithTimestamps(false), `CREATE TABLE items (id TEXT PRIMARY KEY, title TEXT, body_text TEXT)`)
	seedRows(t, db, "items", []map[string]any{{"id": "i1", "title": "a"}})
	return ch.WithJSONCase(jsonCase)
}

func assertDeterministic400(t *testing.T, call func() *httptest.ResponseRecorder) string {
	t.Helper()
	seen := map[string]bool{}
	var body string
	for range 64 {
		rec := call()
		wantStatus(t, rec, http.StatusBadRequest)
		body = rec.Body.String()
		seen[body] = true
	}
	if len(seen) != 1 {
		t.Fatalf("answered %d different responses: %v", len(seen), seen)
	}
	return body
}

func TestBatchEnvelopeRefusalTranslates(t *testing.T) {
	cat := i18n.NewMapCatalog()
	cat.Set("es", "error.invalid_body", i18n.Message{Text: "cuerpo no válido: {{detail}}"})
	cat.Set("es", "error.envelope.not_object", i18n.Message{Text: "el cuerpo debe ser un objeto JSON"})
	cat.Set("es", "error.envelope.duplicate_key", i18n.Message{Text: "clave {{key}} repetida"})
	cat.Set("es", "error.envelope.unknown_key", i18n.Message{Text: "clave {{key}} desconocida (se espera {{expected}})"})
	tr := i18n.NewTranslator(cat, "en")
	for _, tc := range []struct{ body, want string }{
		{`[1]`, "cuerpo no válido: el cuerpo debe ser un objeto JSON"},
		{`{"items":[{"title":"a"}],"items":[{"title":"b"}]}`, `cuerpo no válido: clave "items" repetida`},
		{`{"Items":[{"title":"a"}]}`, `cuerpo no válido: clave "Items" desconocida (se espera "items")`},
	} {
		ch, _ := batchEnvelopeHandler(t)
		req := batchEnvelopeRequest(t, http.MethodPost, tc.body)
		rec := httptest.NewRecorder()
		ch.BatchCreate()(rec, req.WithContext(i18n.WithTranslator(i18n.WithContext(req.Context(), i18n.Locale{Tag: "es"}), tr)))
		wantStatus(t, rec, http.StatusBadRequest)
		if b := decodeJSON[struct{ Error, Reason string }](t, rec); b.Error != tc.want || b.Reason != "invalid_body" {
			t.Fatalf("%s: body = %+v, want %q and invalid_body", tc.body, b, tc.want)
		}
	}
}

func TestBatchItemErrorMatchesSingleWrite(t *testing.T) {
	type errBody struct {
		Error        string              `json:"error"`
		Reason       string              `json:"reason"`
		Fields       map[string][]string `json:"fields"`
		FieldReasons map[string][]string `json:"field_reasons"`
	}
	for _, err := range []error{
		&ValidationError{fields: map[string][]schema.Violation{"a": {{Reason: schema.ReasonRequired}}}},
		&beforeHookError{err: errors.New("hook said no")}, errNotFound, errNoFieldsToUpdate,
		&StateError{Field: "status", Current: "draft", Moves: []string{"publish"}},
		&StateError{Field: "status", Current: "draft", hidden: true},
		&TransitionConflictError{Key: "publish", Current: "draft", Moves: []string{"archive"}},
		&transitionDeniedError{perm: "posts:publish"}, ErrUnknownTransition, ErrReentrantMove, &tenantMissingError{},
		fmt.Errorf("insert: %w", errors.New("UNIQUE constraint failed: bn.title")), errors.New("FOREIGN KEY constraint failed"),
		&constraintFieldsError{err: errors.New("NOT NULL constraint failed: bn.title"), fields: map[string][]schema.Violation{"title": {{Reason: schema.ReasonRequired}}}},
		errors.New("driver boom"),
	} {
		rec := httptest.NewRecorder()
		writeCRUDError(rec, httptest.NewRequest(http.MethodPost, "/bn", nil), err)
		body, raw := decodeJSON[errBody](t, rec), decodeJSON[map[string]any](t, rec)
		_, hasReason := raw["reason"]
		res := classifyDoErr(context.Background(), 2, err)
		if hasReason != (res.Reason != "") || res.Index != 2 || res.Error != body.Error || res.Reason != body.Reason ||
			!maps.EqualFunc(res.Fields, body.Fields, slices.Equal) || !maps.EqualFunc(res.FieldReasons, body.FieldReasons, slices.Equal) {
			t.Errorf("%T %v: batch %+v (hasReason=%v) != single %d %+v", err, err, res, hasReason, rec.Code, body)
		}
	}
}

func TestBatchUpdateMissingKeyHasReason(t *testing.T) {
	rec := doHTTP(t, phraseItemsHandler(t, CaseSnake).BatchUpdate(), http.MethodPatch, "/items/_batch", `{"items":[{"title":"x"}]}`)
	if resp := decodeBatch(t, rec); rec.Code != http.StatusBadRequest || len(resp.Results) != 1 || resp.Results[0].Reason != reasonItemMissingKey.Code() || resp.Results[0].Error != "missing id" {
		t.Fatalf("batch update = %d %+v", rec.Code, resp)
	}
}

func TestBatchDeleteManyMissingIDRollsBack(t *testing.T) {
	ch, db := covBatchHandler(t)
	mustExec(t, db, `INSERT INTO bn (id, title) VALUES ('a', 'first'), ('', 'legacy')`)
	if ids, err := ch.BatchDeleteMany(t.Context(), []string{"a", ""}); err == nil || rowCount(t, db, "bn") != 2 {
		t.Fatalf("BatchDeleteMany ids=%q err=%v rows=%d", ids, err, rowCount(t, db, "bn"))
	}
}

func TestBatchDeleteMissingIDRollsBack(t *testing.T) {
	for _, missing := range []string{`null`, `""`} {
		t.Run(missing, func(t *testing.T) {
			ch, db := covBatchHandler(t)
			mustExec(t, db, `INSERT INTO bn (id, title) VALUES ('a', 'first'), ('', 'legacy'), ('b', 'last')`)
			rec := httptest.NewRecorder()
			ch.BatchDelete()(rec, batchReq(http.MethodDelete, `{"ids":["a",`+missing+`,"b"]}`))
			if resp := decodeBatch(t, rec); rec.Code != http.StatusBadRequest || resp.Committed || len(resp.Results) != 3 ||
				resp.Results[1].Reason != reasonMissingID.Code() || !resp.Results[2].Skipped || rowCount(t, db, "bn") != 3 {
				t.Fatalf("batch delete = %d %+v rows=%d", rec.Code, resp, rowCount(t, db, "bn"))
			}
		})
	}
}

func TestBatchFoldRefusalIsDeterministic(t *testing.T) {
	ch := phraseItemsHandler(t, CaseCamel)
	body := assertDeterministic400(t, func() *httptest.ResponseRecorder {
		return doHTTP(t, ch.BatchCreate(), http.MethodPost, "/items/_batch", `{"items":[{"bodyText":"a","body_text":"b"}]}`)
	})
	if !strings.Contains(body, "bodyText") || !strings.Contains(body, "body_text") || strings.Contains(body, "another spelling") {
		t.Fatalf("refusal = %s, want keys_fold naming both spellings", body)
	}
}

func TestMultipartRefusalIsDeterministic(t *testing.T) {
	ch, _ := dupFormHandler(t)
	raw := "--B\r\nContent-Disposition: form-data; name=\"title\"\r\n\r\none\r\n--B\r\nContent-Disposition: form-data; name=\"title\"\r\n\r\ntwo\r\n" +
		"--B\r\nContent-Disposition: form-data; name=\"zeta\"\r\n\r\none\r\n--B\r\nContent-Disposition: form-data; name=\"zeta\"\r\n\r\ntwo\r\n--B--\r\n"
	body := assertDeterministic400(t, func() *httptest.ResponseRecorder {
		return doHTTP(t, ch.Create(), http.MethodPost, "/dupmp_notes", raw, asUser("alice"), withHeader("Content-Type", "multipart/form-data; boundary=B"))
	})
	if !strings.Contains(body, `"reason":"`+reasonDupFormKey.Code()+`"`) || !strings.Contains(body, `\"title\"`) {
		t.Fatalf("refusal = %s, want duplicate_form_key naming title", body)
	}
}

func TestBatchCreate_AnonymousIsRejected(t *testing.T) {
	installOwnerExtractor(t)
	ch, _ := setupOwnerScopedHandler(t)
	wantStatus(t, doHTTP(t, ch.BatchCreate(), http.MethodPost, "/api/logs/_batch", `{"items":[{"notes":"a"},{"notes":"b"}]}`), http.StatusUnauthorized)
}

func TestBatchUpdate_AnonymousIsRejected(t *testing.T) {
	installOwnerExtractor(t)
	ch, db := setupOwnerScopedHandler(t)
	seedRow(t, db, "log-a1", "alice", "alice original")
	wantStatus(t, doHTTP(t, ch.BatchUpdate(), http.MethodPost, "/api/logs/_batch_update", `{"items":[{"id":"log-a1","notes":"hijacked"}]}`), http.StatusUnauthorized)
	var notes string
	if mustNoErr(t, db.QueryRow(`SELECT notes FROM logs WHERE id=?`, "log-a1").Scan(&notes)); notes != "alice original" {
		t.Errorf("anonymous BatchUpdate mutated row: %q", notes)
	}
}

func TestBatchDelete_AnonymousIsRejected(t *testing.T) {
	installOwnerExtractor(t)
	ch, db := setupOwnerScopedHandler(t)
	seedRow(t, db, "log-a1", "alice", "alice's row")
	wantStatus(t, doHTTP(t, ch.BatchDelete(), http.MethodPost, "/api/logs/_batch_delete", `{"ids":["log-a1"]}`), http.StatusUnauthorized)
	if rowCount(t, db, "logs", "id = 'log-a1'") != 1 {
		t.Errorf("anonymous BatchDelete removed row")
	}
}

func TestBatchRoutesMatchSingleRow(t *testing.T) {
	ch, db := setupSecurityTestHandler(t, makeEntityConfig("posts", "posts", "", []schema.Field{strField("title"), strField("parent_id")}, func(c *entity.EntityConfig) {
		c.Exposure, c.Relations = &entity.ExposureConfig{Public: true}, []entity.Relation{entity.BelongsTo("parent", "posts", "parent_id")}
	}), `CREATE TABLE posts (id TEXT PRIMARY KEY, title TEXT, parent_id TEXT)`)
	seedRows(t, db, "posts", []map[string]any{{"id": "p1", "title": "seed"}})
	seen := map[hook.HookType][2]string{}
	ch.Registry, ch.Hooks = stubRegistry{byName: map[string]*entity.Entity{"posts": ch.Entity}}, hook.NewHookRegistry()
	ch.ChildHooks = func(string) *hook.HookRegistry { return ch.Hooks }
	ch.Hooks.RegisterHook(hook.BeforeGet, func(_ context.Context, d any) error { return d.(*hook.GetPayload).Request.ParseForm() })
	for _, ht := range []hook.HookType{hook.AfterCreate, hook.AfterUpdate, hook.AfterDelete} {
		ch.Hooks.RegisterHook(ht, func(ctx context.Context, _ any) error {
			if r := AuditRequestFromContext(ctx); r != nil {
				seen[ht] = [2]string{r.UserAgent(), r.Form.Get("audit")}
			}
			return nil
		})
	}
	for _, rt := range []struct {
		name, method, body string
		serve              http.HandlerFunc
		hook               hook.HookType
	}{
		{"create", http.MethodPost, `{"items":[{"title":"a","parent_id":"p1"}]}`, ch.BatchCreate(), hook.AfterCreate},
		{"update", http.MethodPatch, `{"items":[{"id":"p1","title":"b"}]}`, ch.BatchUpdate(), hook.AfterUpdate},
		{"delete", http.MethodDelete, `{"ids":["p1"]}`, ch.BatchDelete(), hook.AfterDelete},
	} {
		rec := doHTTP(t, rt.serve, rt.method, "/posts/_batch?audit="+rt.name, rt.body, withHeader("User-Agent", "batch-agent/"+rt.name))
		wantStatus(t, rec, http.StatusOK)
		if rec.Header().Get("Cache-Control") != "no-store" || seen[rt.hook] != [2]string{"batch-agent/" + rt.name, rt.name} {
			t.Errorf("batch %s: cc=%q meta=%v", rt.name, rec.Header().Get("Cache-Control"), seen[rt.hook])
		}
	}
}

func TestCascadeRefusesHiddenRelation(t *testing.T) {
	for _, c := range []struct {
		name, value string
		rel         entity.Relation
		field       *schema.Field
	}{
		{"has_many hidden", `[{"id":"n1","body_text":"SECRET"}]`, entity.HasMany("child_rows", "notes", "post_id").WithCascadeWrite(true), nil},
		{"has_one hidden", `{"id":"n1","body_text":"SECRET"}`, entity.HasOne("profile_row", "notes", "post_id").WithCascadeWrite(true), nil},
		{"belongs_to hidden", `{"id":"n1","body_text":"SECRET"}`, entity.BelongsTo("lead_row", "notes", "note_id").WithCascadeWrite(true), nil},
		{"many_to_many hidden", `["seed"]`, entity.ManyToMany("tag_rows", "notes", "post_notes", "post_id", "note_id").WithCascadeWrite(true), nil},
		{"has_many behind a hidden field", `[{"id":"n1","body_text":"SECRET"}]`, entity.HasMany("child_rows", "notes", "post_id").WithCascadeWrite(true),
			&schema.Field{Name: "child_rows", Type: schema.JSON, Hidden: true}},
	} {
		t.Run(c.name, func(t *testing.T) {
			rel := c.rel
			if c.field == nil {
				rel.Hidden = true
			}
			ch, conn := hiddenCascadeFixture(t, rel, c.field)
			checkHiddenCascadePost(t, ch, conn, rel, c.value)
			checkHiddenCascadeMutate(t, ch, conn, rel)
		})
	}
}

func checkHiddenCascadePost(t *testing.T, ch *CrudHandler, conn *sql.DB, rel entity.Relation, rawVal string) {
	t.Helper()
	rec := doHTTP(t, ch.Create(), http.MethodPost, "/posts", fmt.Sprintf(`{"id":"p1","title":"t",%q:%s}`, ch.convertKey(rel.Name), rawVal))
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "cascade_relation_hidden") || strings.Contains(rec.Body.String(), "SECRET") {
		t.Errorf("POST through hidden relation = %d %s", rec.Code, rec.Body.String())
	}
	if got := cascadeCounts(t, conn); got != [3]int{0, 1, 0} {
		t.Errorf("refused write left counts=%v, want [0 1 0]", got)
	}
}

func checkHiddenCascadeMutate(t *testing.T, ch *CrudHandler, conn *sql.DB, rel entity.Relation) {
	t.Helper()
	row := map[string]any{"id": "n2", "body_text": "server"}
	nested := map[entity.RelationType]any{entity.RelHasMany: []any{row}, entity.RelManyToMany: []any{"seed"}}[rel.Type]
	if nested == nil {
		nested = row
	}
	_, err := ch.CreateOne(WithServerWrites(context.Background()), map[string]any{"id": "p2", "title": "t", rel.Name: nested})
	mustNoErr(t, err)
	before := cascadeCounts(t, conn)
	if _, err := ch.UpdateOne(context.Background(), "p2", map[string]any{"title": "moved", rel.Name: nested}); !hasViolation(err, rel.Name, "validation.cascade_relation_hidden") {
		t.Errorf("update through hidden relation = %v", err)
	}
	if cascadeCounts(t, conn) != before || queryVal[string](t, conn, `SELECT title FROM posts WHERE id = 'p2'`) != "t" {
		t.Errorf("refused update mutated rows")
	}
	for _, id := range []string{"p2", "p3"} {
		if _, err := ch.UpsertOne(context.Background(), map[string]any{"id": id, "title": "moved", rel.Name: nested}); !hasViolation(err, rel.Name, "validation.cascade_relation_hidden") {
			t.Errorf("upsert %s through hidden relation = %v", id, err)
		}
	}
	if cascadeCounts(t, conn) != before {
		t.Errorf("refused upsert mutated rows")
	}
}

func hiddenCascadeFixture(t *testing.T, rel entity.Relation, extra *schema.Field) (*CrudHandler, *sql.DB) {
	t.Helper()
	fields := []schema.Field{strField("id"), strField("title"), strField("note_id")}
	if extra != nil {
		fields = append(fields, *extra)
	}
	pub := &entity.ExposureConfig{Public: true}
	hs, _, conn := newGraphHandlers(t, []entity.EntityConfig{
		entity.EntityConfig{Name: "notes", Table: "notes", Fields: []schema.Field{strField("id"), strField("post_id"), strField("body_text")}, Exposure: pub}.WithTimestamps(false),
		entity.EntityConfig{Name: "posts", Table: "posts", Fields: fields, Relations: []entity.Relation{rel}, Exposure: pub}.WithTimestamps(false),
	}, `CREATE TABLE posts (id TEXT PRIMARY KEY, title TEXT, note_id TEXT, child_rows TEXT)`,
		`CREATE TABLE notes (id TEXT PRIMARY KEY, post_id TEXT, body_text TEXT)`,
		`CREATE TABLE post_notes (post_id TEXT, note_id TEXT, PRIMARY KEY (post_id, note_id))`)
	seedRows(t, conn, "notes", []map[string]any{{"id": "seed", "body_text": "seed"}})
	return hs["posts"], conn
}

func cascadeCounts(t *testing.T, conn *sql.DB) [3]int {
	t.Helper()
	return [3]int{rowCount(t, conn, "posts"), rowCount(t, conn, "notes"), rowCount(t, conn, "post_notes")}
}

func hasViolation(err error, field, code string) bool {
	var verr *ValidationError
	if !errors.As(err, &verr) {
		return false
	}
	for _, v := range verr.fields[field] {
		if v.Reason.Key() == code {
			return true
		}
	}
	return false
}

func hookScopedNotesHandler(t *testing.T) (*CrudHandler, *sql.DB) {
	t.Helper()
	conn := openTestDB(t,
		`CREATE TABLE notes (id TEXT PRIMARY KEY, post_id TEXT, status TEXT, body TEXT)`,
		`CREATE TABLE posts (id TEXT PRIMARY KEY, title TEXT, note_id TEXT)`,
		`CREATE TABLE post_notes (post_id TEXT NOT NULL, note_id TEXT NOT NULL, PRIMARY KEY (post_id, note_id))`)
	notes, posts := cascadeEntity("notes", []schema.Field{strField("post_id"), strField("status"), strField("body")}), cascadePostsEntity()
	notes.SetDB(conn)
	posts.SetDB(conn)
	ch := cascadeHandler(conn, CaseSnake, posts, notes)
	nh := hook.NewHookRegistry()
	pubOnly := func(_ context.Context, d any) error {
		switch p := d.(type) {
		case *hook.ListPayload:
			p.AddWhere("status = $1", "published")
		case *hook.GetPayload:
			p.AddWhere("status = $1", "published")
		}
		return nil
	}
	nh.RegisterHook(hook.BeforeList, pubOnly)
	nh.RegisterHook(hook.BeforeGet, pubOnly)
	ch.ChildHooks = func(name string) *hook.HookRegistry { return map[string]*hook.HookRegistry{"notes": nh}[name] }
	return ch, conn
}

func sendPosts(ch *CrudHandler, method, path, id, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	if id != "" {
		r.SetPathValue("id", id)
	}
	rec := httptest.NewRecorder()
	if method == http.MethodPost {
		ch.Create()(rec, r)
	} else {
		ch.Update()(rec, r)
	}
	return rec
}

func TestCascadeHonoursChildBeforeHookScope(t *testing.T) {
	ch, conn := hookScopedNotesHandler(t)
	seedRows(t, conn, "notes", []map[string]any{
		{"id": "n-draft", "post_id": "p0", "status": "draft", "body": "DRAFT-SECRET"},
		{"id": "n-pub", "post_id": "p1", "status": "published", "body": "PUB"},
	})
	seedRows(t, conn, "posts", []map[string]any{{"id": "p0", "title": "seed"}, {"id": "p1", "title": "seed"}})
	if gr := doHTTP(t, ch.Get(), http.MethodGet, "/posts/p0?include=notes", nil, withPathID("p0")); gr.Code != http.StatusOK || strings.Contains(gr.Body.String(), "DRAFT-SECRET") {
		t.Fatalf("precondition include = %d %s", gr.Code, gr.Body.String())
	}
	for _, c := range []struct{ name, method, path, id, body string }{
		{"m2m bare-id link", http.MethodPost, "/posts", "", `{"title":"t","tagged":["%s"]}`},
		{"m2m item update", http.MethodPost, "/posts", "", `{"title":"t","tagged":[{"id":"%s","status":"draft"}]}`},
		{"has_many item update", http.MethodPut, "/posts/p0", "p0", `{"title":"t","notes":[{"id":"%s","body":"x"}]}`},
		{"has_one item update", http.MethodPut, "/posts/p0", "p0", `{"title":"t","note":{"id":"%s","body":"x"}}`},
		{"belongs_to reference", http.MethodPost, "/posts", "", `{"title":"t","note_id":"%s"}`},
	} {
		missing := sendPosts(ch, c.method, c.path, c.id, strings.ReplaceAll(c.body, "%s", "no-such-note"))
		hidden := sendPosts(ch, c.method, c.path, c.id, strings.ReplaceAll(c.body, "%s", "n-draft"))
		if hidden.Code != missing.Code || hidden.Code != http.StatusNotFound || strings.Contains(hidden.Body.String(), "DRAFT-SECRET") {
			t.Errorf("SECURITY: %s: hidden=%d missing=%d (%s)", c.name, hidden.Code, missing.Code, hidden.Body.String())
		}
	}
	if rec := sendPosts(ch, http.MethodPut, "/posts/p0", "p0", `{"title":"t","note":{"body":"OVERWRITE"}}`); strings.Contains(rec.Body.String(), "DRAFT-SECRET") {
		t.Errorf("SECURITY: has_one update leaked draft: %s", rec.Body.String())
	}
	if queryVal[string](t, conn, `SELECT body FROM notes WHERE id = 'n-draft'`) != "DRAFT-SECRET" {
		t.Errorf("SECURITY: cascade write changed hook-hidden note")
	}
	if rec := sendPosts(ch, http.MethodPost, "/posts", "", `{"title":"t","tagged":[{"id":"n-pub","body":"PUB2"}],"note_id":"n-pub"}`); rec.Code != http.StatusCreated || !strings.Contains(rec.Body.String(), "PUB2") {
		t.Fatalf("visible note: %d %s", rec.Code, rec.Body.String())
	}
}

func TestCascadeReadBackHonoursChildBeforeHookScope(t *testing.T) {
	ch, conn := hookScopedNotesHandler(t)
	seedRows(t, conn, "notes", []map[string]any{{"id": "n-pub", "status": "published", "body": "WAS-PUBLIC"}})
	draft, pub := `{"status":"draft","body":"DRAFT-SECRET"}`, `{"status":"published","body":"PUB"}`
	got := postCascade(t, ch, `{"title":"t","note":`+draft+`,"notes":[`+draft+`],"tagged":[`+draft+`,{"id":"n-pub","status":"draft"}]}`)
	tagged, _ := got["tagged"].([]any)
	if len(tagged) != 2 {
		t.Fatalf("tagged = %v, want 2", got["tagged"])
	}
	for rel, c := range map[string]any{"note": got["note"], "notes": firstOf(t, got["notes"]), "tagged created": tagged[0], "tagged moved": tagged[1]} {
		if m, ok := c.(map[string]any); !ok || len(m) != 1 || m["id"] == nil {
			t.Errorf("SECURITY: %s = %v, want id only", rel, c)
		}
	}
	if got = postCascade(t, ch, `{"title":"t","note":`+pub+`,"notes":[`+pub+`]}`); got["note"].(map[string]any)["body"] != "PUB" {
		t.Fatalf("published cascade child = %v", got["note"])
	}
}

type undeclaredBelongsToCase struct {
	name, method, payloadFmt string
	seedParent               bool
}

func TestBelongsToNeedsDeclaredKey(t *testing.T) {
	ops := []undeclaredBelongsToCase{
		{"create", http.MethodPost, `{"id":"p1","title":"after",%q:{"id":"new","name":"SECRET"}}`, false},
		{"update-new", http.MethodPatch, `{"title":"after",%q:{"name":"SECRET"}}`, true},
		{"update-existing", http.MethodPatch, `{"id":"p1","title":"after",%q:{"id":"old","name":"SECRET"}}`, true},
	}
	for _, relation := range []string{"lead", "reviewer"} {
		for _, op := range ops {
			t.Run(relation+"/"+op.name, func(t *testing.T) { checkBelongsToUndeclaredKey(t, relation, op) })
		}
	}
}

func checkBelongsToUndeclaredKey(t *testing.T, relation string, op undeclaredBelongsToCase) {
	t.Helper()
	fk, pub := relation+"_id", &entity.ExposureConfig{Public: true}
	hs, _, conn := newGraphHandlers(t, []entity.EntityConfig{
		entity.EntityConfig{Name: "people", Table: "people", Fields: []schema.Field{{Name: "id", Type: schema.String, AutoGenerate: schema.AutoUUID}, strField("name")}, Exposure: pub}.WithTimestamps(false),
		entity.EntityConfig{Name: "parents", Table: "parents", Fields: []schema.Field{strField("id"), strField("title")}, Relations: []entity.Relation{entity.BelongsTo(relation, "people", fk).WithCascadeWrite(true)}, Exposure: pub}.WithTimestamps(false),
	}, `CREATE TABLE people (id TEXT PRIMARY KEY, name TEXT)`, fmt.Sprintf(`CREATE TABLE parents (id TEXT PRIMARY KEY, title TEXT, %s TEXT)`, fk))
	seedRows(t, conn, "people", []map[string]any{{"id": "old", "name": "original"}})
	write := hs["parents"].Create()
	if op.seedParent {
		seedRows(t, conn, "parents", []map[string]any{{"id": "p1", "title": "before", fk: "old"}})
		write = hs["parents"].Update()
	}
	rec := doHTTP(t, write, op.method, "/parents/p1", fmt.Sprintf(op.payloadFmt, relation), withPathID("p1"))
	body := rec.Body.String()
	if rec.Code != http.StatusBadRequest || !strings.Contains(body, relation) || !strings.Contains(body, "cascade_key_not_writable") || strings.Contains(body, "SECRET") {
		t.Errorf("%s = %d %s", op.method, rec.Code, body)
	}
	if rowCount(t, conn, "people") != 1 || queryVal[string](t, conn, `SELECT name FROM people WHERE id = 'old'`) != "original" {
		t.Errorf("people mutated")
	}
	if !op.seedParent && rowCount(t, conn, "parents") != 0 {
		t.Errorf("created parent row")
	}
	if op.seedParent && (queryVal[string](t, conn, `SELECT title FROM parents WHERE id = 'p1'`) != "before" || queryVal[string](t, conn, `SELECT `+fk+` FROM parents WHERE id = 'p1'`) != "old") {
		t.Errorf("parent mutated")
	}
}

func relwriteWorld(t *testing.T) *CrudHandler {
	t.Helper()
	hs, _, conn := newGraphHandlers(t, []entity.EntityConfig{
		makeEntityConfig("orders", "orders", "user_id", []schema.Field{strField("user_id", true), strField("total")}),
		makeEntityConfig("items", "items", "user_id", []schema.Field{strField("id"), strField("user_id", true), strField("order_id"), strField("label")},
			func(c *entity.EntityConfig) {
				c.Relations = []entity.Relation{entity.BelongsTo("order", "orders", "order_id")}
			}),
	}, `CREATE TABLE orders (id TEXT PRIMARY KEY, user_id TEXT NOT NULL, total TEXT)`, `CREATE TABLE items (id TEXT PRIMARY KEY, user_id TEXT NOT NULL, order_id TEXT, label TEXT)`)
	seedRows(t, conn, "orders", []map[string]any{{"id": "o-alice", "user_id": "alice", "total": "10.00"}, {"id": "o-bob", "user_id": "bob", "total": "20.00"}})
	return hs["items"]
}

func TestRelWriteForeignBelongsToRefused(t *testing.T) {
	ch := relwriteWorld(t)
	wantStatus(t, doHTTP(t, ch.Create(), http.MethodPost, "/items", `{"id":"i1","label":"mine","order_id":"o-bob"}`, asUser("alice")), http.StatusNotFound)
	wantStatus(t, doHTTP(t, ch.Create(), http.MethodPost, "/items", `{"id":"i2","label":"mine","order_id":"o-alice"}`, asUser("alice")), http.StatusCreated)
	wantStatus(t, doHTTP(t, ch.Update(), http.MethodPatch, "/items/i2", `{"order_id":"o-bob"}`, asUser("alice"), withPathID("i2")), http.StatusNotFound)
	wantStatus(t, doHTTP(t, ch.Update(), http.MethodPatch, "/items/i2", `{"order_id":"o-alice","label":"moved"}`, asUser("alice"), withPathID("i2")), http.StatusOK)
}

func TestRelWriteCrossOwnerAndServerWritesExempt(t *testing.T) {
	ch := relwriteWorld(t)
	wantStatus(t, doHTTP(t, ch.Create(), http.MethodPost, "/items", `{"id":"i3","label":"admin","order_id":"o-bob"}`, asUser("alice"), withCrossOwner()), http.StatusCreated)
	wantStatus(t, doHTTP(t, ch.Create(), http.MethodPost, "/items", `{"id":"i4","label":"import","order_id":"o-bob"}`, asUser("alice"), withCtx(WithServerWrites)), http.StatusCreated)
}

func TestRelWriteUnscopedTargetUntouched(t *testing.T) {
	hs, _, conn := newGraphHandlers(t, []entity.EntityConfig{
		makeEntityConfig("catalogs", "catalogs", "", []schema.Field{strField("name")}),
		makeEntityConfig("widgets", "widgets", "user_id", []schema.Field{strField("id"), strField("user_id", true), strField("catalog_id"), strField("label")},
			func(c *entity.EntityConfig) {
				c.Relations = []entity.Relation{entity.BelongsTo("catalog", "catalogs", "catalog_id")}
			}),
	}, `CREATE TABLE catalogs (id TEXT PRIMARY KEY, name TEXT)`, `CREATE TABLE widgets (id TEXT PRIMARY KEY, user_id TEXT NOT NULL, catalog_id TEXT, label TEXT)`)
	seedRows(t, conn, "catalogs", []map[string]any{{"id": "c1", "name": "shared"}})
	wantStatus(t, doHTTP(t, hs["widgets"].Create(), http.MethodPost, "/widgets", `{"id":"w1","label":"x","catalog_id":"c1"}`, asUser("alice")), http.StatusCreated)
}

func TestRelWriteMissingTargetStill404sViaGuard(t *testing.T) {
	wantStatus(t, doHTTP(t, relwriteWorld(t).Create(), http.MethodPost, "/items", `{"id":"i5","label":"ghost","order_id":"o-ghost"}`, asUser("alice")), http.StatusNotFound)
}

func queryVal[T any](t testing.TB, conn *sql.DB, q string, args ...any) T {
	t.Helper()
	var v T
	mustNoErr(t, conn.QueryRow(q, args...).Scan(&v))
	return v
}

func beginTestTx(t testing.TB, conn *sql.DB) *sql.Tx {
	t.Helper()
	tx, err := conn.Begin()
	mustNoErr(t, err)
	return tx
}

func cascadeEntity(name string, fields []schema.Field, rels ...entity.Relation) *entity.Entity {
	id := schema.Field{Name: "id", Type: schema.UUID, AutoGenerate: schema.AutoUUID, ReadOnly: true}
	return entity.Define(name, entity.EntityConfig{
		Fields: append([]schema.Field{id}, fields...), Relations: rels, Exposure: &entity.ExposureConfig{Public: true},
	}.WithTimestamps(false))
}

func cascadeHandler(conn *sql.DB, casing JSONCase, root *entity.Entity, others ...*entity.Entity) *CrudHandler {
	byName := map[string]*entity.Entity{root.GetName(): root}
	for _, e := range others {
		byName[e.GetName()] = e
	}
	ch := NewCrudHandler(root, conn).WithJSONCase(casing)
	ch.Registry = stubRegistry{byName: byName}
	return ch
}

func cascadePostsEntity() *entity.Entity {
	return entity.Define("posts", entity.EntityConfig{
		Table: "posts", Fields: []schema.Field{strField("title"), strField("note_id")}, Exposure: &entity.ExposureConfig{Public: true},
		Relations: []entity.Relation{entity.BelongsTo("lead", "notes", "note_id").WithCascadeWrite(true), entity.HasOne("note", "notes", "post_id").WithCascadeWrite(true), entity.HasMany("notes", "notes", "post_id").WithCascadeWrite(true), entity.ManyToMany("tagged", "notes", "post_notes", "post_id", "note_id").WithCascadeWrite(true)},
	}.WithTimestamps(false))
}

func cascadeNotesHandler(t *testing.T, jsonCase JSONCase, noteKey string) (*CrudHandler, *sql.DB) {
	t.Helper()
	conn := openTestDB(t, `CREATE TABLE notes (id TEXT PRIMARY KEY, post_id TEXT, status TEXT, body TEXT)`, `CREATE TABLE posts (id TEXT PRIMARY KEY, title TEXT, note_id TEXT)`, `CREATE TABLE post_notes (post_id TEXT NOT NULL, note_id TEXT NOT NULL, PRIMARY KEY (post_id, note_id))`)
	notes := entity.Define("notes", entity.EntityConfig{
		Table: "notes", Fields: []schema.Field{{Name: "id", Type: schema.UUID, AutoGenerate: schema.AutoUUID, ReadOnly: true, WireName: noteKey}, strField("post_id"), strField("status"), strField("body")},
		Exposure: &entity.ExposureConfig{Public: true, ReadScope: &entity.ReadScopeConfig{Filter: []entity.RowPredicate{{Field: "status", Value: "published"}}}},
	}.WithTimestamps(false))
	posts := cascadePostsEntity()
	notes.SetDB(conn)
	posts.SetDB(conn)
	return cascadeHandler(conn, jsonCase, posts, notes), conn
}

func postCascade(t *testing.T, ch *CrudHandler, body string) map[string]any {
	t.Helper()
	rec := doHTTP(t, ch.Create(), http.MethodPost, "/posts", body)
	wantStatus(t, rec, http.StatusCreated)
	return decodeSingleResponse(t, rec.Body.Bytes())
}

func firstOf(t *testing.T, v any) any {
	t.Helper()
	s, ok := v.([]any)
	if !ok || len(s) == 0 {
		t.Fatalf("relation = %v, want non-empty list", v)
	}
	return s[0]
}

func intCascadeHandler(t *testing.T, pg bool) (*CrudHandler, *sql.DB) {
	t.Helper()
	key, conn := "INTEGER PRIMARY KEY", (*sql.DB)(nil)
	if pg {
		key, conn = "BIGINT GENERATED BY DEFAULT AS IDENTITY PRIMARY KEY", pgtest.DB(t)
	}
	ddl := []string{`CREATE TABLE notes (id ` + key + `, post_id BIGINT, body TEXT)`, `CREATE TABLE posts (id ` + key + `, lead_id BIGINT)`, `CREATE TABLE post_notes (post_id BIGINT, note_id BIGINT, PRIMARY KEY (post_id, note_id))`}
	if conn == nil {
		conn = openTestDB(t, ddl...)
	} else {
		for _, s := range ddl {
			mustExec(t, conn, s)
		}
	}
	intEnt := func(name string, fields []schema.Field, rels ...entity.Relation) *entity.Entity {
		return entity.Define(name, entity.EntityConfig{Fields: append([]schema.Field{{Name: "id", Type: schema.Int, AutoGenerate: schema.AutoIncrement, ReadOnly: true}}, fields...), Relations: rels, Exposure: &entity.ExposureConfig{Public: true}}.WithTimestamps(false))
	}
	posts := intEnt("posts", []schema.Field{intField("lead_id")},
		entity.BelongsTo("lead", "notes", "lead_id").WithCascadeWrite(true), entity.HasOne("note", "notes", "post_id").WithCascadeWrite(true),
		entity.HasMany("notes", "notes", "post_id").WithCascadeWrite(true), entity.ManyToMany("tagged", "notes", "post_notes", "post_id", "note_id").WithCascadeWrite(true))
	return cascadeHandler(conn, CaseSnake, posts, intEnt("notes", []schema.Field{intField("post_id"), strField("body")})), conn
}

func wantUnusableIDRefused(t *testing.T, ch *CrudHandler, body string) {
	t.Helper()
	rec := sendPosts(ch, http.MethodPatch, "/posts/1", "1", body)
	if rec.Code != http.StatusNotFound && !(rec.Code == http.StatusBadRequest && strings.Contains(rec.Body.String(), "validation_failed")) {
		t.Errorf("PATCH %s = %d %s, want 404", body, rec.Code, rec.Body.String())
	}
}

func readOnlyLeadHandler(t *testing.T) (*CrudHandler, *sql.DB) {
	t.Helper()
	hs, _, conn := newGraphHandlers(t, []entity.EntityConfig{
		entity.EntityConfig{Name: "notes", Table: "notes", Fields: []schema.Field{strField("id"), strField("status"), strField("body")},
			Exposure: &entity.ExposureConfig{Public: true, ReadScope: &entity.ReadScopeConfig{Filter: []entity.RowPredicate{{Field: "status", Value: "published"}}}}}.WithTimestamps(false),
		entity.EntityConfig{Name: "posts", Table: "posts", Fields: []schema.Field{strField("id"), strField("title"), {Name: "note_id", Type: schema.String, ReadOnly: true}},
			Relations: []entity.Relation{entity.BelongsTo("lead", "notes", "note_id").WithCascadeWrite(true)}, Exposure: &entity.ExposureConfig{Public: true}}.WithTimestamps(false),
	}, `CREATE TABLE notes (id TEXT PRIMARY KEY, status TEXT, body TEXT)`, `CREATE TABLE posts (id TEXT PRIMARY KEY, title TEXT, note_id TEXT)`)
	return hs["posts"], conn
}

func TestBelongsToCascadeNeedsWritableKey(t *testing.T) {
	ch, conn := readOnlyLeadHandler(t)
	seedRows(t, conn, "notes", []map[string]any{{"id": "n1", "status": "published", "body": "one"}, {"id": "n2", "status": "published", "body": "DRAFT-SECRET"}})
	seedRows(t, conn, "posts", []map[string]any{{"id": "p1", "title": "t", "note_id": "n1"}})
	if rec := doHTTP(t, ch.Update(), http.MethodPatch, "/posts/p1", `{"lead":{"id":"n2","status":"draft"}}`, withPathID("p1")); rec.Code != http.StatusBadRequest || strings.Contains(rec.Body.String(), "DRAFT-SECRET") {
		t.Errorf("PATCH = %d %s", rec.Code, rec.Body.String())
	}
	if queryVal[string](t, conn, `SELECT note_id FROM posts WHERE id = 'p1'`) != "n1" || queryVal[string](t, conn, `SELECT status FROM notes WHERE id = 'n2'`) != "published" {
		t.Errorf("refused PATCH mutated rows")
	}
	ch2, conn2 := readOnlyLeadHandler(t)
	if rec := doHTTP(t, ch2.Create(), http.MethodPost, "/posts", `{"id":"p2","title":"t","lead":{"id":"n3","status":"draft","body":"DRAFT-SECRET"}}`); rec.Code != http.StatusBadRequest || strings.Contains(rec.Body.String(), "DRAFT-SECRET") || rowCount(t, conn2, "notes") != 0 {
		t.Errorf("POST = %d %s, notes=%d", rec.Code, rec.Body.String(), rowCount(t, conn2, "notes"))
	}
}

func TestBelongsToCascadeOwnerKeyOnUpdate(t *testing.T) {
	installOwnerExtractor(t)
	pub := &entity.ExposureConfig{Public: true}
	hs, _, conn := newGraphHandlers(t, []entity.EntityConfig{
		entity.EntityConfig{Name: "people", Table: "people", Fields: []schema.Field{strField("id"), strField("name")}, Exposure: pub}.WithTimestamps(false),
		entity.EntityConfig{Name: "posts", Table: "posts", Fields: []schema.Field{strField("id"), strField("title"), strField("owner_id")},
			Relations: []entity.Relation{entity.BelongsTo("owner", "people", "owner_id").WithCascadeWrite(true)}, Scope: &entity.ScopeConfig{OwnerField: "owner_id"}, Exposure: pub}.WithTimestamps(false),
	}, `CREATE TABLE people (id TEXT PRIMARY KEY, name TEXT)`, `CREATE TABLE posts (id TEXT PRIMARY KEY, title TEXT, owner_id TEXT)`)
	seedRows(t, conn, "people", []map[string]any{{"id": "u1", "name": "one"}})
	seedRows(t, conn, "posts", []map[string]any{{"id": "p1", "title": "t", "owner_id": "u1"}})
	if rec := doHTTP(t, hs["posts"].Update(), http.MethodPatch, "/posts/p1", `{"owner":{"id":"u2","name":"two"}}`, withPathID("p1"), asUser("u1")); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "cascade_key_not_writable") || rowCount(t, conn, "people") != 1 {
		t.Errorf("PATCH = %d %s, people=%d", rec.Code, rec.Body.String(), rowCount(t, conn, "people"))
	}
}

func TestBelongsToCascadeChildHonorsReadScope(t *testing.T) {
	ch, conn := cascadeNotesHandler(t, CaseSnake, "")
	tx := beginTestTx(t, conn)
	defer tx.Rollback()
	txh := *ch
	txh.DB = tx
	got, err := txh.processBelongsToCascadeWrites(context.Background(), httptest.NewRequest(http.MethodPost, "/posts", nil),
		map[string]any{"lead": map[string]any{"status": "draft", "body": "DRAFT-SECRET"}}, false)
	mustNoErr(t, err)
	if lead, _ := got["lead"].(map[string]any); len(lead) != 1 || lead["id"] == nil {
		t.Errorf("belongs-to child = %v, want id only", got["lead"])
	}
}

func TestCascadeChildUnusableIDIsNotFound(t *testing.T) {
	for engine, pg := range map[string]bool{"sqlite": false, "postgres": true} {
		t.Run(engine, func(t *testing.T) {
			ch, conn := intCascadeHandler(t, pg)
			mustExec(t, conn, `INSERT INTO posts (id) VALUES (1)`)
			for _, id := range []string{`"abc"`, `1.5`, `99999999999999999999`, `true`, `{"x":1}`, `[1]`} {
				child := fmt.Sprintf(`{"id":%s,"body":"b"}`, id)
				for _, body := range []string{`{"lead":` + child + `}`, `{"note":` + child + `}`, `{"notes":[` + child + `]}`, `{"tagged":[` + child + `]}`} {
					wantUnusableIDRefused(t, ch, body)
				}
			}
			wantUnusableIDRefused(t, ch, `{"tagged":["abc"]}`)
		})
	}
}

func TestCascadeRefusesMisshapenRelationValues(t *testing.T) {
	ch, conn := cascadeNotesHandler(t, CaseSnake, "")
	for body, want := range map[string][2]string{
		`{"title":"x","notes":{"body":"b"}}`:                             {"notes", "not_array"},
		`{"title":"x","tagged":"abc"}`:                                   {"tagged", "not_array"},
		`{"title":"x","tagged":[true]}`:                                  {"tagged.0", "not_object_or_id"},
		`{"title":"x","tagged":[{"body":"b","status":"published"},[1]]}`: {"tagged.1", "not_object_or_id"},
		`{"title":"x","note":[1]}`:                                       {"note", "not_object"},
	} {
		rec := doHTTP(t, ch.Create(), http.MethodPost, "/posts", body)
		wantStatus(t, rec, http.StatusBadRequest)
		reasons := decodeJSON[struct {
			FieldReasons map[string][]string `json:"field_reasons"`
		}](t, rec).FieldReasons
		if len(reasons) != 1 || !slices.Equal(reasons[want[0]], []string{want[1]}) {
			t.Errorf("%s: field reasons = %v, want %s: %s", body, reasons, want[0], want[1])
		}
	}
	if n := rowCount(t, conn, "posts") + rowCount(t, conn, "notes") + rowCount(t, conn, "post_notes"); n != 0 {
		t.Errorf("a refused cascade left %d rows behind", n)
	}
}

func TestCascadeChildBlankIDIsCreated(t *testing.T) {
	for engine, pg := range map[string]bool{"sqlite": false, "postgres": true} {
		t.Run(engine, func(t *testing.T) {
			ch, conn := intCascadeHandler(t, pg)
			post := fmt.Sprint(queryVal[int64](t, conn, `INSERT INTO posts (lead_id) VALUES (NULL) RETURNING id`))
			for path, write := range blankIDWrites(t, ch, post) {
				for _, rel := range []string{"lead", "note", "notes", "tagged"} {
					writeBlankIDChild(t, conn, rel, "", rel+" empty "+path, write)
					writeBlankIDChild(t, conn, rel, nil, rel+" null "+path, write)
				}
			}
		})
	}
}

func writeBlankIDChild(t *testing.T, conn *sql.DB, rel string, blank any, label string, write func(map[string]any) error) {
	t.Helper()
	var child any = map[string]any{"id": blank, "body": label}
	if rel == "notes" || rel == "tagged" {
		child = []any{child}
	}
	if err := write(map[string]any{rel: child}); err != nil {
		t.Errorf("%s: %v", label, err)
		return
	}
	attached := map[string]string{"lead": `EXISTS (SELECT 1 FROM posts WHERE lead_id = notes.id)`, "note": `post_id IS NOT NULL`, "notes": `post_id IS NOT NULL`, "tagged": `EXISTS (SELECT 1 FROM post_notes WHERE note_id = notes.id)`}[rel]
	if n := queryVal[int](t, conn, `SELECT COUNT(*) FROM notes WHERE body = $1 AND `+attached, label); n != 1 {
		t.Errorf("%s: %d attached notes stored, want 1", label, n)
	}
}

func blankIDWrites(t *testing.T, ch *CrudHandler, post string) map[string]func(map[string]any) error {
	ctx := context.Background()
	send := func(method, path, id string, body any, handle http.HandlerFunc) error {
		if rec := doHTTP(t, handle, method, path, body, withPathID(id)); rec.Code >= 300 {
			return fmt.Errorf("%s = %d %s", method, rec.Code, rec.Body.String())
		}
		return nil
	}
	return map[string]func(map[string]any) error{
		"http create": func(b map[string]any) error { return send(http.MethodPost, "/posts", "", b, ch.Create()) },
		"http update": func(b map[string]any) error { return send(http.MethodPatch, "/posts/"+post, post, b, ch.Update()) },
		"batch create": func(b map[string]any) error {
			return send(http.MethodPost, "/posts/_batch", "", map[string]any{"items": []any{b}}, ch.BatchCreate())
		},
		"batch update": func(b map[string]any) error {
			b["id"] = post
			return send(http.MethodPatch, "/posts/_batch", "", map[string]any{"items": []any{b}}, ch.BatchUpdate())
		},
		"go create": func(b map[string]any) error { _, err := ch.CreateOne(ctx, b); return err },
		"go update": func(b map[string]any) error { _, err := ch.UpdateOne(ctx, post, b); return err },
	}
}

func childKeysHandler(t *testing.T, jsonCase JSONCase) (*CrudHandler, *sql.DB) {
	t.Helper()
	conn := openTestDB(t, `CREATE TABLE notes (id TEXT PRIMARY KEY, post_id TEXT, line_2 TEXT, body_text TEXT)`,
		`CREATE TABLE posts (id TEXT PRIMARY KEY, title TEXT, note_id TEXT)`, `CREATE TABLE post_notes (post_id TEXT NOT NULL, note_id TEXT NOT NULL, PRIMARY KEY (post_id, note_id))`)
	notes := cascadeEntity("notes", []schema.Field{strField("post_id"), strField("line_2"), strField("body_text")})
	posts := cascadeEntity("posts", []schema.Field{strField("title"), strField("note_id")},
		entity.BelongsTo("lead", "notes", "note_id").WithCascadeWrite(true), entity.HasOne("note", "notes", "post_id").WithCascadeWrite(true),
		entity.HasMany("notes", "notes", "post_id").WithCascadeWrite(true), entity.ManyToMany("tagged", "notes", "post_notes", "post_id", "note_id").WithCascadeWrite(true))
	return cascadeHandler(conn, jsonCase, posts, notes), conn
}

func TestInProcessCascadeChildNamesColumns(t *testing.T) {
	ch, conn := childKeysHandler(t, CaseSnake)
	_, err := ch.CreateOne(context.Background(), map[string]any{
		"title": "t", "lead": map[string]any{"line2": "a"}, "note": map[string]any{"line2": "b"},
		"notes": []any{map[string]any{"line2": "c"}}, "tagged": []any{map[string]any{"line2": "d"}},
	})
	mustNoErr(t, err)
	if got := strings.Join(queryLines(t, conn, `SELECT COALESCE(line_2, '') FROM notes ORDER BY line_2`), ","); got != "a,b,c,d" {
		t.Fatalf("child line_2 = %q, want a,b,c,d", got)
	}
}

func TestCascadeChildFoldedKeysRefused(t *testing.T) {
	ch, conn := childKeysHandler(t, CaseCamel)
	for _, body := range []string{
		`{"title":"t","note":{"bodyText":"a","body_text":"b"}}`, `{"title":"t","notes":[{"bodyText":"a","body_text":"b"}]}`,
		`{"title":"t","lead":{"bodyText":"a","body_text":"b"}}`, `{"title":"t","tagged":[{"bodyText":"a","body_text":"b"}]}`,
	} {
		if rec := doHTTP(t, ch.Create(), http.MethodPost, "/posts", body); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "body_text") {
			t.Errorf("%s = %d %s", body, rec.Code, rec.Body.String())
		}
	}
	if n := rowCount(t, conn, "notes") + rowCount(t, conn, "posts") + rowCount(t, conn, "post_notes"); n != 0 {
		t.Fatalf("refused writes stored %d rows", n)
	}
}

func TestCascadeChildFloatIDNamesTheRow(t *testing.T) {
	ch, conn := intCascadeHandler(t, false)
	mustExec(t, conn, `INSERT INTO notes VALUES (3000000, 2000000, 'old')`)
	mustExec(t, conn, `INSERT INTO posts VALUES (2000000, 3000000)`)
	stored := func() string { return queryVal[string](t, conn, `SELECT group_concat(id || body) FROM notes`) }
	for rel, wrap := range map[string]func(any) any{
		"lead": func(c any) any { return c }, "note": func(c any) any { return c },
		"notes": func(c any) any { return []any{c} }, "tagged": func(c any) any { return []any{c} },
	} {
		if _, err := ch.UpdateOne(context.Background(), "2000000", map[string]any{rel: wrap(map[string]any{"id": float64(3000000), "body": rel})}); err != nil || stored() != "3000000"+rel {
			t.Errorf("in process %s: %v, stored %q", rel, err, stored())
		}
	}
	for rel, body := range map[string]string{"lead": `{"lead":{"id":3e6,"body":"http lead"}}`, "note": `{"note":{"id":3e6,"body":"http note"}}`, "notes": `{"notes":[{"id":3e6,"body":"http notes"}]}`} {
		if rec := sendPosts(ch, http.MethodPatch, "/posts/2000000", "2000000", body); rec.Code != http.StatusOK || stored() != "3000000http "+rel {
			t.Errorf("%s = %d %s, stored %q", body, rec.Code, rec.Body.String(), stored())
		}
	}
	if rec := doHTTP(t, ch.BatchUpdate(), http.MethodPatch, "/posts/_batch", `{"items":[{"id":2e6,"lead_id":null}]}`); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"committed":true`) {
		t.Errorf("batch update 2e6 = %d %s", rec.Code, rec.Body.String())
	}
}

func TestCascadeRefusesUnwritableChildLink(t *testing.T) {
	for name, fk := range map[string]*schema.Field{
		"hidden": {Name: "post_id", Type: schema.String, Hidden: true}, "read only": {Name: "post_id", Type: schema.String, ReadOnly: true}, "undeclared": nil,
	} {
		t.Run(name, func(t *testing.T) { checkUnwritableChildLink(t, fk) })
	}
}

func checkUnwritableChildLink(t *testing.T, fk *schema.Field) {
	t.Helper()
	conn := openTestDB(t, `CREATE TABLE notes (id TEXT PRIMARY KEY, post_id TEXT, body TEXT)`, `CREATE TABLE posts (id TEXT PRIMARY KEY, title TEXT)`)
	fields := []schema.Field{strField("body")}
	if fk != nil {
		fields = append(fields, *fk)
	}
	ch := cascadeHandler(conn, CaseSnake,
		cascadeEntity("posts", []schema.Field{strField("title")}, entity.HasOne("note", "notes", "post_id").WithCascadeWrite(true), entity.HasMany("notes", "notes", "post_id").WithCascadeWrite(true)),
		cascadeEntity("notes", fields))
	seedRows(t, conn, "posts", []map[string]any{{"id": "p1", "title": "kept"}})
	for _, body := range []string{`{"title":"t","note":{"body":"one"}}`, `{"title":"t","notes":[{"body":"one"},{"body":"two"}]}`} {
		for _, rec := range []*httptest.ResponseRecorder{sendPosts(ch, http.MethodPost, "/posts", "", body), sendPosts(ch, http.MethodPatch, "/posts/p1", "p1", body)} {
			if rec.Code < 400 || !strings.Contains(rec.Body.String(), "cascade_key_not_writable") {
				t.Errorf("%s = %d %s", body, rec.Code, rec.Body.String())
			}
		}
	}
	if rowCount(t, conn, "notes") != 0 || rowCount(t, conn, "posts") != 1 || queryVal[string](t, conn, `SELECT title FROM posts WHERE id = 'p1'`) != "kept" {
		t.Errorf("refused cascade mutated rows")
	}
}

func TestCascadeWritableChildLinkAttaches(t *testing.T) {
	conn := openTestDB(t, `CREATE TABLE notes (id TEXT PRIMARY KEY, post_id TEXT, body TEXT)`, `CREATE TABLE posts (id TEXT PRIMARY KEY, title TEXT)`)
	ch := cascadeHandler(conn, CaseSnake,
		cascadeEntity("posts", []schema.Field{strField("title")}, entity.HasMany("notes", "notes", "post_id").WithCascadeWrite(true)),
		cascadeEntity("notes", []schema.Field{strField("post_id"), strField("body")}))
	got := postCascade(t, ch, `{"title":"t","notes":[{"body":"one"}]}`)
	if n := queryVal[int](t, conn, `SELECT COUNT(*) FROM notes WHERE post_id = ?`, got["id"]); n != 1 {
		t.Fatalf("linked notes = %d, want 1", n)
	}
}

func subscribeCascadeCreates(t *testing.T, ch *CrudHandler) <-chan event.Event {
	t.Helper()
	bus, got := event.NewEventBus(), make(chan event.Event, 8)
	ch.Events = bus
	t.Cleanup(bus.Subscribe(event.EntityCreated, func(_ context.Context, ev event.Event) error { got <- ev; return nil }))
	return got
}

func wantNoCascadeEvent(t *testing.T, got <-chan event.Event, wait time.Duration, label string) {
	t.Helper()
	select {
	case ev := <-got:
		t.Fatalf("%s announced %v", label, ev.Data)
	case <-time.After(wait):
	}
}

func TestFailedCascadeAnnouncesNoChild(t *testing.T) {
	badBody := func() map[string]any {
		return map[string]any{"title": "t", "notes": []any{map[string]any{"status": "published", "body": "phantom"}, 17}}
	}
	run := func(t *testing.T, invoke func(*CrudHandler, *sql.Tx) error) {
		ch, conn := cascadeNotesHandler(t, CaseSnake, "")
		got, tx := subscribeCascadeCreates(t, ch), beginTestTx(t, conn)
		mustErr(t, invoke(ch, tx))
		mustNoErr(t, tx.Rollback())
		wantNoCascadeEvent(t, got, time.Second, "failed cascade")
	}
	t.Run("caller-owned tx", func(t *testing.T) {
		run(t, func(ch *CrudHandler, tx *sql.Tx) error {
			_, err := ch.CreateOne(db.WithTx(context.Background(), tx), badBody())
			return err
		})
	})
	t.Run("handler bound to a tx", func(t *testing.T) {
		run(t, func(ch *CrudHandler, tx *sql.Tx) error {
			b := *ch
			b.DB = tx
			_, err := b.CreateOne(context.Background(), badBody())
			return err
		})
	})
}

func TestRolledBackCascadeAnnouncesNoChild(t *testing.T) {
	ch, conn := cascadeNotesHandler(t, CaseSnake, "")
	got, tx := subscribeCascadeCreates(t, ch), beginTestTx(t, conn)
	_, err := ch.CreateOne(db.WithTx(context.Background(), tx), map[string]any{"title": "t", "notes": []any{map[string]any{"status": "published", "body": "gone"}}})
	mustNoErr(t, err)
	mustNoErr(t, tx.Rollback())
	wantNoCascadeEvent(t, got, time.Second, "rolled-back cascade")
}

func TestCommitQueueOutranksHold(t *testing.T) {
	ch, conn := cascadeNotesHandler(t, CaseSnake, "")
	ch.Events = event.NewEventBus()
	tx := beginTestTx(t, conn)
	defer func() { _ = tx.Rollback() }()
	heldCtx, held := holdCascadeEmits(context.Background())
	queueCtx, _ := db.WithTxQueue(heldCtx, tx)
	ch.emitCascade(queueCtx, event.EntityCreated, map[string]any{"id": "n1"})
	if len(held.pending) != 0 {
		t.Fatalf("hold took %d emissions", len(held.pending))
	}
}

func TestNestedHoldJoinsEnclosing(t *testing.T) {
	ch, _ := cascadeNotesHandler(t, CaseSnake, "")
	got := subscribeCascadeCreates(t, ch)
	outerCtx, outer := holdCascadeEmits(context.Background())
	innerCtx, inner := holdCascadeEmits(outerCtx)
	ch.emitCascade(innerCtx, event.EntityCreated, map[string]any{"id": "n1"})
	inner.release(outerCtx, ch.DB)
	if len(outer.pending) != 1 {
		t.Fatalf("outer holds %d emissions, want 1", len(outer.pending))
	}
	wantNoCascadeEvent(t, got, 200*time.Millisecond, "nested release")
}

func TestCascadeChildAnnouncedAfterCommit(t *testing.T) {
	ch, conn := cascadeNotesHandler(t, CaseSnake, "")
	got, tx := subscribeCascadeCreates(t, ch), beginTestTx(t, conn)
	_, err := ch.CreateOne(db.WithTx(context.Background(), tx), map[string]any{"title": "t", "notes": []any{map[string]any{"status": "published", "body": "kept"}}})
	mustNoErr(t, err)
	mustNoErr(t, tx.Commit())
	seen, deadline := map[string]int{}, time.After(3*time.Second)
	for len(seen) < 2 {
		select {
		case ev := <-got:
			seen[ev.Data.(map[string]any)[eventKeyEntity].(string)]++
		case <-deadline:
			t.Fatalf("announced %v, want posts and notes", seen)
		}
	}
	if seen["posts"] != 1 || seen["notes"] != 1 {
		t.Errorf("announced %v, want 1 posts and 1 notes", seen)
	}
}

func TestCascadeResponseRunsGrandchildHooks(t *testing.T) {
	conn := openTestDB(t, `CREATE TABLE posts (id TEXT PRIMARY KEY, title TEXT)`, `CREATE TABLE notes (id TEXT PRIMARY KEY, post_id TEXT, body TEXT)`, `CREATE TABLE attachments (id TEXT PRIMARY KEY, note_id TEXT, secret TEXT)`)
	ch := cascadeHandler(conn, CaseSnake,
		cascadeEntity("posts", []schema.Field{strField("title")}, entity.HasMany("notes", "notes", "post_id").WithCascadeWrite(true)),
		cascadeEntity("notes", []schema.Field{strField("post_id"), strField("body")}, entity.HasMany("attachments", "attachments", "note_id").WithCascadeWrite(true), entity.HasOne("cover", "attachments", "note_id").WithCascadeWrite(true)),
		cascadeEntity("attachments", []schema.Field{strField("note_id"), strField("secret")}))
	hooks := map[string]*hook.HookRegistry{"attachments": maskField("secret")}
	ch.ChildHooks = func(name string) *hook.HookRegistry { return hooks[name] }
	mustExec(t, conn, `INSERT INTO posts (id, title) VALUES ('p1', 'old')`)
	for name, body := range map[string]string{
		"has_many grandchild": `{"title":"t","notes":[{"body":"b","attachments":[{"secret":"GRANDCHILD-SECRET"}]}]}`,
		"has_one grandchild":  `{"title":"t","notes":[{"body":"b","cover":{"secret":"GRANDCHILD-SECRET"}}]}`,
	} {
		checkGrandchildMasked(t, name+" POST", doHTTP(t, ch.Create(), http.MethodPost, "/posts", body), http.StatusCreated)
		checkGrandchildMasked(t, name+" PATCH", doHTTP(t, ch.Update(), http.MethodPatch, "/posts/p1", body, withPathID("p1")), http.StatusOK)
	}
	if n := rowCount(t, conn, "attachments", "secret = 'GRANDCHILD-SECRET'"); n != 4 {
		t.Fatalf("stored raw attachments = %d, want 4", n)
	}
}

func checkGrandchildMasked(t *testing.T, label string, rec *httptest.ResponseRecorder, want int) {
	t.Helper()
	wantStatus(t, rec, want)
	if strings.Contains(rec.Body.String(), "GRANDCHILD-SECRET") || !strings.Contains(rec.Body.String(), "MASKED") {
		t.Fatalf("%s: unexpected grandchild response: %s", label, rec.Body.String())
	}
}

func TestAttachedRowsShapesAndDedupe(t *testing.T) {
	shared, a, b, c := map[string]any{"id": "s"}, map[string]any{"id": "a"}, map[string]any{"id": "b"}, map[string]any{"id": "c"}
	rows := []map[string]any{{"rel": shared}, {"rel": shared}, {"rel": []map[string]any{a, nil}}, {"rel": []any{b, "not a row", nil}}, {"rel": c, "other": []any{map[string]any{"id": "x"}}}, {"rel": nil}, {}}
	var got []string
	for _, m := range attachedRows(rows, "rel") {
		got = append(got, m["id"].(string))
	}
	if strings.Join(got, ",") != "s,a,b,c" {
		t.Fatalf("attachedRows = %v, want [s a b c]", got)
	}
}

func TestCascadeChildHonorsReadScope(t *testing.T) {
	ch, _ := cascadeNotesHandler(t, CaseSnake, "")
	draft := `{"status":"draft","body":"DRAFT-SECRET"}`
	got := postCascade(t, ch, `{"title":"t","note":`+draft+`,"notes":[`+draft+`],"tagged":[`+draft+`]}`)
	for rel, c := range map[string]any{"note": got["note"], "notes": firstOf(t, got["notes"]), "tagged": firstOf(t, got["tagged"])} {
		if m, ok := c.(map[string]any); !ok || len(m) != 1 || m["id"] == nil {
			t.Errorf("%s = %v, want id only", rel, c)
		}
	}
	if got = postCascade(t, ch, `{"title":"t","note":{"status":"published","body":"PUB"}}`); got["note"].(map[string]any)["body"] != "PUB" {
		t.Fatalf("published cascade child = %v", got["note"])
	}
}

func TestCascadeM2MUpdateHonorsReadScope(t *testing.T) {
	ch, conn := cascadeNotesHandler(t, CaseSnake, "")
	seedRows(t, conn, "notes", []map[string]any{{"id": "n1", "status": "published", "body": "SECRET"}})
	got := postCascade(t, ch, `{"title":"t","tagged":[{"id":"n1","status":"draft"}]}`)
	if m, _ := firstOf(t, got["tagged"]).(map[string]any); len(m) != 1 || m["id"] != "n1" {
		t.Fatalf("tagged = %v, want {id: n1}", got["tagged"])
	}
}

func TestCascadeChildKeyWireName(t *testing.T) {
	ch, conn := cascadeNotesHandler(t, CaseCamel, "noteKey")
	pub := `{"status":"published","body":"PUB"}`
	got := postCascade(t, ch, `{"title":"t","lead":`+pub+`,"tagged":[`+pub+`]}`)
	lead, _ := got["lead"].(map[string]any)
	if got["noteId"] == nil || got["noteId"] != lead["noteKey"] || rowCount(t, conn, "post_notes", "note_id IS NOT NULL AND note_id <> ''") != 1 {
		t.Fatalf("wire key mismatch: got=%v lead=%v", got, lead)
	}
	got = postCascade(t, ch, `{"title":"t","tagged":[{"noteKey":"`+lead["noteKey"].(string)+`"}]}`)
	if m, _ := firstOf(t, got["tagged"]).(map[string]any); m["noteKey"] != lead["noteKey"] {
		t.Fatalf("linked note = %v, want {noteKey: %v}", got["tagged"], lead["noteKey"])
	}
}

type txCountingDB struct {
	*sql.DB
	begins atomic.Int64
}

func (c *txCountingDB) BeginTx(ctx context.Context, opts *sql.TxOptions) (*sql.Tx, error) {
	c.begins.Add(1)
	return c.DB.BeginTx(ctx, opts)
}

type noopOutbox struct{}

func (noopOutbox) AppendFor(context.Context, DBExecutor, string, string, any) (string, error) {
	return "ev-1", nil
}
func (noopOutbox) Nudge() {}

const simpleNotesDDL = `CREATE TABLE notes (id TEXT PRIMARY KEY, title TEXT NOT NULL, created_at TEXT, updated_at TEXT)`

func publicEntity(table string, fields ...schema.Field) entity.EntityConfig {
	return entity.EntityConfig{Table: table, Fields: fields, Exposure: &entity.ExposureConfig{Public: true}}
}

func countingHandler(t *testing.T, ddl string, cfg entity.EntityConfig) (*CrudHandler, *txCountingDB) {
	t.Helper()
	cdb := &txCountingDB{DB: setupDB(t, ddl)}
	return NewCrudHandler(entity.Define(cfg.Table, cfg), cdb), cdb
}

func createBegins(t *testing.T, ctx context.Context, ch *CrudHandler, body map[string]any, want int64) {
	t.Helper()
	_, err := ch.CreateOne(ctx, body)
	mustNoErr(t, err)
	mustEq(t, "BeginTx count", ch.DB.(*txCountingDB).begins.Load(), want)
}

func TestSimpleCreateSkipsTransaction(t *testing.T) {
	ch, cdb := countingHandler(t, simpleNotesDDL, publicEntity("notes", strField("title", true)))
	ch.Hooks = hook.NewHookRegistry() // empty registry, as App.wireCrudHandler attaches

	wantStatus(t, doHTTP(t, ch.Create(), http.MethodPost, "/notes", `{"title":"one"}`), http.StatusCreated)
	mustEq(t, "BeginTx count of an HTTP create", cdb.begins.Load(), 0)

	row, err := ch.CreateOne(context.Background(), map[string]any{"title": "two"})
	mustNoErr(t, err)
	mustEq(t, "CreateOne title", row["title"], any("two"))
	mustEq(t, "BeginTx count of CreateOne", cdb.begins.Load(), 0)
}

func TestComplexCreateUsesTransaction(t *testing.T) {
	bg, notes, titled := context.Background(), publicEntity("notes", strField("title", true)), map[string]any{"title": "one"}
	t.Run("BeforeCreate hook", func(t *testing.T) { testCreateHookUsesTx(t, hook.BeforeCreate) })
	t.Run("AfterCreate hook", func(t *testing.T) { testCreateHookUsesTx(t, hook.AfterCreate) })
	t.Run("Outbox", func(t *testing.T) {
		ch, _ := countingHandler(t, simpleNotesDDL, notes)
		ch.Outbox = noopOutbox{}
		createBegins(t, bg, ch, titled, 1)
	})
	t.Run("Cascade write", func(t *testing.T) {
		ch := authoredPosts(t, entity.Relation{CascadeWrite: true}, false)
		createBegins(t, bg, ch, map[string]any{"title": "linked", "author": map[string]any{"name": "Ada"}}, 1)
	})
	t.Run("Non-auto primary key", func(t *testing.T) {
		cfg := publicEntity("codes", strField("code", true), strField("label", true)).WithTimestamps(false)
		cfg.PrimaryKey = []string{"code"}
		ch, _ := countingHandler(t, `CREATE TABLE codes (code TEXT PRIMARY KEY, label TEXT NOT NULL)`, cfg)
		createBegins(t, bg, ch, map[string]any{"code": "A1", "label": "Alpha"}, 1)
	})
	t.Run("OwnerField", func(t *testing.T) {
		prev := owner.GetExtractor()
		owner.SetExtractor(func(context.Context) (any, bool) { return "u1", true })
		t.Cleanup(func() { owner.SetExtractor(prev) })
		cfg := publicEntity("docs", strField("title", true), strField("user_id"))
		cfg.Scope = &entity.ScopeConfig{OwnerField: "user_id"}
		ch, _ := countingHandler(t, `CREATE TABLE docs (id TEXT PRIMARY KEY, title TEXT NOT NULL, user_id TEXT NOT NULL, created_at TEXT, updated_at TEXT)`, cfg)
		createBegins(t, bg, ch, titled, 1)
	})
	t.Run("MultiTenant", func(t *testing.T) {
		cfg := publicEntity("items", strField("title", true))
		cfg.Scope = &entity.ScopeConfig{MultiTenant: true}
		ch, _ := countingHandler(t, `CREATE TABLE items (id TEXT PRIMARY KEY, title TEXT NOT NULL, tenant_id TEXT NOT NULL, created_at TEXT, updated_at TEXT)`, cfg)
		createBegins(t, tenant.SetTenantID(bg, "t1"), ch, titled, 1)
	})
	t.Run("Active ReadScope", func(t *testing.T) { createBegins(t, bg, readScopedPosts(t, ""), titled, 1) })
	t.Run("AutoIncrement NULL key rolls back in tx", testCreateAutoIncrementNullRollsBack)
	t.Run("BelongsTo reference relation", func(t *testing.T) {
		ch := authoredPosts(t, entity.Relation{}, true)
		mustExec(t, ch.DB, `INSERT INTO authors (id, name) VALUES ('a1', 'Ada')`)
		createBegins(t, bg, ch, map[string]any{"title": "ref", "author_id": "a1"}, 1)
	})
	t.Run("Ambient tx rollback", func(t *testing.T) {
		ch, cdb := countingHandler(t, simpleNotesDDL, notes)
		tx := mustBeginTx(t, cdb.DB)
		ctx, _ := db.WithTxQueue(bg, tx)
		createBegins(t, ctx, ch, titled, 0)
		mustNoErr(t, tx.Rollback())
		mustEq(t, "rows after the ambient rollback", rowCount(t, cdb.DB, "notes"), 0)
	})
	t.Run("Mutated PrimaryKey invalidates autoKeys", func(t *testing.T) {
		ch, _ := countingHandler(t, `CREATE TABLE notes (id TEXT, code TEXT PRIMARY KEY, title TEXT NOT NULL, created_at TEXT, updated_at TEXT)`,
			publicEntity("notes", strField("code", true), strField("title", true)))
		ch.PrimaryKey = []string{"code"}
		createBegins(t, bg, ch, map[string]any{"code": "C1", "title": "mutated"}, 1)
	})
	t.Run("Uploaded files", func(t *testing.T) {
		ch, _ := countingHandler(t, simpleNotesDDL, notes)
		createBegins(t, WithUploadedKeys(bg, "uploads/photo.png"), ch, titled, 1)
	})
	t.Run("ReadScope the caller is exempt from", testCreateExemptReadScopeUsesTx)
	t.Run("Given key", func(t *testing.T) {
		ch, cdb := countingHandler(t, simpleNotesDDL, notes)
		_, err := ch.CreateWithID(bg, uuid.NewV4().String(), titled)
		mustNoErr(t, err)
		mustEq(t, "BeginTx count", cdb.begins.Load(), 1)
	})
	t.Run("Timestamp key", func(t *testing.T) {
		cfg := publicEntity("ticks", schema.Field{Name: "at", Type: schema.String, AutoGenerate: schema.AutoTimestamp}, strField("title", true)).WithTimestamps(false)
		cfg.PrimaryKey = []string{"at"}
		ch, _ := countingHandler(t, `CREATE TABLE ticks (at TEXT PRIMARY KEY, title TEXT NOT NULL)`, cfg)
		createBegins(t, bg, ch, titled, 1)
	})
}

func testCreateHookUsesTx(t *testing.T, ht hook.HookType) {
	ch, _ := countingHandler(t, simpleNotesDDL, publicEntity("notes", strField("title", true)))
	ch.Hooks = hook.NewHookRegistry()
	ch.Hooks.RegisterHook(ht, func(ctx context.Context, _ any) error {
		if _, ok := db.TxFromContext(ctx); !ok {
			t.Errorf("hook %v did not receive transaction on ctx", ht)
		}
		return nil
	})
	createBegins(t, context.Background(), ch, map[string]any{"title": "hooked"}, 1)
}

// authoredPosts is posts that belong to authors through rel.
func authoredPosts(t *testing.T, rel entity.Relation, softDelete bool) *CrudHandler {
	t.Helper()
	rel.Name, rel.Type, rel.Entity, rel.ForeignKey = "author", entity.RelManyToOne, "authors", []string{"author_id"}
	authors, posts := publicEntity("authors", strField("name", true)), publicEntity("posts", strField("title", true), strField("author_id"))
	authors.Scope = &entity.ScopeConfig{SoftDelete: softDelete}
	posts.Relations = []entity.Relation{rel}
	ch, cdb := countingHandler(t, `CREATE TABLE posts (id TEXT PRIMARY KEY, title TEXT NOT NULL, author_id TEXT, created_at TEXT, updated_at TEXT)`, posts)
	mustExec(t, cdb.DB, `CREATE TABLE authors (id TEXT PRIMARY KEY, name TEXT NOT NULL, deleted_at TEXT, created_at TEXT, updated_at TEXT)`)
	reg := newTestRegistry(t)
	reg.add(t, entity.Define("authors", authors))
	reg.add(t, ch.Entity)
	ch.Registry = reg
	return ch
}

func readScopedPosts(t *testing.T, unrestricted string) *CrudHandler {
	t.Helper()
	cfg := publicEntity("posts", strField("title", true), schema.Field{Name: "status", Type: schema.String, Default: "draft"})
	cfg.Exposure.ReadScope = &entity.ReadScopeConfig{Filter: []entity.RowPredicate{{Field: "status", Value: "published"}}, Unrestricted: unrestricted}
	ch, _ := countingHandler(t, `CREATE TABLE posts (id TEXT PRIMARY KEY, title TEXT NOT NULL, status TEXT NOT NULL, created_at TEXT, updated_at TEXT)`, cfg)
	return ch
}

func testCreateExemptReadScopeUsesTx(t *testing.T) {
	for _, permission := range []string{"", "posts:all"} {
		ch := readScopedPosts(t, permission)
		policy := access.NewRolePolicy()
		policy.Grant("editor", "posts:all")
		ctx := access.WithRoles(access.WithPolicy(handler.SetUser(context.Background(), "ada"), policy), []string{"editor"})
		if len(readScopeFilters(ctx, ch.Entity, nil)) != 0 {
			t.Fatalf("Unrestricted %q: the caller is not exempt, so this proves nothing", permission)
		}
		createBegins(t, ctx, ch, map[string]any{"title": "draft"}, 1)
	}
}

// SQLite aliases rowid for INTEGER PRIMARY KEY only, so omitting this INT key
// inserts NULL, and refuseNullKey has to roll it back.
func testCreateAutoIncrementNullRollsBack(t *testing.T) {
	cfg := publicEntity("seq_items", schema.Field{Name: "id", Type: schema.Int, AutoGenerate: schema.AutoIncrement}, strField("title", true)).WithTimestamps(false)
	cfg.PrimaryKey, cfg.Unmanaged = []string{"id"}, true
	ch, cdb := countingHandler(t, `CREATE TABLE seq_items (id INT PRIMARY KEY, title TEXT NOT NULL)`, cfg)
	_, err := ch.CreateOne(context.Background(), map[string]any{"title": "bad"})
	mustErr(t, err)
	mustEq(t, "BeginTx count", cdb.begins.Load(), 1)
	mustEq(t, "rows after refuseNullKey", rowCount(t, cdb.DB, "seq_items"), 0)
}

type aroundInsertDB struct {
	*sql.DB
	before, after func()
}

func (d *aroundInsertDB) QueryRowContext(ctx context.Context, q string, args ...any) *sql.Row {
	if !strings.HasPrefix(q, "INSERT") {
		return d.DB.QueryRowContext(ctx, q, args...)
	}
	if d.before != nil {
		d.before()
	}
	row := d.DB.QueryRowContext(ctx, q, args...)
	if d.after != nil {
		d.after()
	}
	return row
}

func simpleNotes(t *testing.T, after func()) (*CrudHandler, func() int) {
	t.Helper()
	rawDB := setupDB(t, simpleNotesDDL)
	ch := NewCrudHandler(entity.Define("notes", publicEntity("notes", strField("title", true))), &aroundInsertDB{DB: rawDB, after: after})
	ch.Hooks = hook.NewHookRegistry()
	return ch, func() int { return rowCount(t, rawDB, "notes") }
}

func TestSimpleCreateOutlivesCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	ch, stored := simpleNotes(t, func() {
		cancel()
		time.Sleep(20 * time.Millisecond) // time for database/sql to act on the cancel
	})
	if _, err := ch.CreateOne(ctx, map[string]any{"title": "kept"}); err != nil {
		t.Errorf("create canceled after its INSERT = %v with %d rows stored, want success", err, stored())
	}
	if _, err := ch.CreateOne(ctx, map[string]any{"title": "late"}); !errors.Is(err, context.Canceled) {
		t.Errorf("create on a canceled context = %v, want context.Canceled", err)
	}
	mustEq(t, "rows stored", stored(), 1)
}

func TestCreateCanceledPastTheGraceTellsTheTruth(t *testing.T) {
	t.Run("after the INSERT", func(t *testing.T) { synctest.Test(t, testCancelAfterInsert) })
	t.Run("before the INSERT", func(t *testing.T) { synctest.Test(t, testCancelBeforeInsert) })
	t.Run("database gone", func(t *testing.T) { synctest.Test(t, testCancelThenDatabaseGone) })
}

// pastGrace cancels and lets the grace run out, on synctest's clock.
func pastGrace(cancel context.CancelFunc) {
	cancel()
	time.Sleep(createSettleTime + time.Second)
	synctest.Wait()
}

func testCancelAfterInsert(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	plain, _ := simpleNotes(t, nil)
	want, err := plain.CreateOne(ctx, map[string]any{"title": "kept"})
	mustNoErr(t, err)
	ch, stored := simpleNotes(t, func() { pastGrace(cancel) })
	got, err := ch.CreateOne(ctx, map[string]any{"title": "kept"})
	if err != nil || stored() != 1 {
		t.Fatalf("create = %v with %d rows stored, want success with 1", err, stored())
	}
	if w, g := typesByKey(want), typesByKey(got); got["title"] != "kept" || !maps.Equal(w, g) {
		t.Errorf("row = %v with types %v, want the types %v a plain create answers", got, g, w)
	}
}

func typesByKey(row map[string]any) map[string]string {
	out := make(map[string]string, len(row))
	for k, v := range row {
		out[k] = fmt.Sprintf("%T", v)
	}
	return out
}

func testCancelBeforeInsert(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	ch, stored := simpleNotes(t, nil)
	ch.DB.(*aroundInsertDB).before = func() { pastGrace(cancel) }
	_, err := ch.CreateOne(ctx, map[string]any{"title": "lost"})
	if !errors.Is(err, context.Canceled) || strings.Contains(err.Error(), "may be stored") || stored() != 0 {
		t.Errorf("create = %v with %d rows stored, want a plain context.Canceled with none", err, stored())
	}
}

func testCancelThenDatabaseGone(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	ch, _ := simpleNotes(t, nil)
	db := ch.DB.(*aroundInsertDB)
	db.after = func() {
		pastGrace(cancel)
		_ = db.Close()
	}
	_, err := ch.CreateOne(ctx, map[string]any{"title": "unsure"})
	if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "may be stored") {
		t.Errorf("create = %v, want context.Canceled that says the row may be stored", err)
	}
}

func TestSimpleCreateIgnoresAHookRegisteredMidway(t *testing.T) {
	var ch *CrudHandler
	register := sync.OnceFunc(func() {
		ch.Hooks.RegisterHook(hook.AfterCreate, func(context.Context, any) error { return errors.New("refused") })
	})
	ch, stored := simpleNotes(t, func() { register() })
	if _, err := ch.CreateOne(context.Background(), map[string]any{"title": "one"}); err != nil {
		t.Errorf("create with a hook registered after its INSERT = %v with %d rows stored, want success", err, stored())
	}
	if _, err := ch.CreateOne(context.Background(), map[string]any{"title": "two"}); err == nil {
		t.Error("the next create ignored the hook")
	}
	mustEq(t, "rows stored", stored(), 1)
}

func TestOutliveCancelStopsAfterTheGrace(t *testing.T) {
	parent, cancel := context.WithCancel(context.Background())
	out, stop := outliveCancel(parent, 30*time.Millisecond)
	defer stop()
	cancel()
	if out.Err() != nil {
		t.Fatal("canceled with its parent, before the grace")
	}
	waitChan(t, out.Done(), 5*time.Second, "still running long after the grace")
}

func BenchmarkSimpleCreateVsTx(b *testing.B) {
	run := func(b *testing.B, withHook bool) {
		rawDB := openTestDB(b, `CREATE TABLE notes (id TEXT PRIMARY KEY, title TEXT NOT NULL, body TEXT, created_at TEXT, updated_at TEXT)`)
		ch := NewCrudHandler(entity.Define("notes", publicEntity("notes", strField("title", true), schema.Field{Name: "body", Type: schema.Text})), rawDB)
		if withHook {
			ch.Hooks = hook.NewHookRegistry()
			ch.Hooks.RegisterHook(hook.BeforeCreate, func(context.Context, any) error { return nil })
		}
		b.ResetTimer()
		for b.Loop() {
			wantStatus(b, doHTTP(b, ch.Create(), http.MethodPost, "/notes", `{"title":"hello","body":"world"}`), http.StatusCreated)
		}
	}
	b.Run("simple_no_tx", func(b *testing.B) { run(b, false) })
	b.Run("hooked_in_tx", func(b *testing.B) { run(b, true) })
}
