package crud

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"log"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/framework/db"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/event"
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
