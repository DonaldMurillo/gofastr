package crud

import (
	"context"
	"database/sql"
	"slices"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/db"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/internal/pgtest"
)

// Under READ COMMITTED two writers can read the same old row. The first
// moves card c1 from lane a to b and commits, and a page showing only b
// reads it there. If the second still saw a as the old value, its move
// to c would tell lanes a and c and leave b's page showing c1. The
// pre-image read locks the row, so the second writer waits for the first
// and reads b.
func TestConcurrentWritersTellTheLaneTheRowLeft(t *testing.T) {
	cfg := entity.EntityConfig{
		Name: "lanecards", Table: "lanecards",
		Fields: []schema.Field{{Name: "lane", Type: schema.String}},
	}.WithTimestamps(false)
	ch, conn := pgCrudSetup(t, cfg, `CREATE TABLE lanecards (id TEXT PRIMARY KEY, lane TEXT)`)
	pgSeed(t, conn, "lanecards", []map[string]any{{"id": "c1", "lane": "a"}})
	sink := &recordingSink{by: []string{"lane"}}
	ch.changes = sink

	// Each writer and the lock probe get a session of their own: the
	// test pool holds one.
	begin := func(pool *sql.DB) (context.Context, func() error) {
		tx, err := pool.Begin()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = tx.Rollback() })
		ctx, q := db.WithTxQueue(context.Background(), tx)
		return ctx, func() error {
			if err := tx.Commit(); err != nil {
				return err
			}
			q.RunAfterCommit()
			return nil
		}
	}
	second, probe := pgtest.Replica(t, conn), pgtest.Replica(t, conn)
	ctx1, commit1 := begin(conn)
	if _, err := ch.UpdateOne(ctx1, "c1", map[string]any{"lane": "b"}); err != nil {
		t.Fatal(err)
	}
	ctx2, commit2 := begin(second)
	done := make(chan error, 1)
	go func() {
		_, err := ch.UpdateOne(ctx2, "c1", map[string]any{"lane": "c"})
		done <- err
	}()
	// The second writer is waiting on the first's row lock.
	waitForLockWait(t, probe)
	if err := commit1(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if err := commit2(); err != nil {
		t.Fatal(err)
	}
	if got := held(sink.last(t).values["lane"]); !slices.Equal(got, []string{"b", "c"}) {
		t.Fatalf("the second move told lanes %v, want [b c]: b's page keeps a card that left", got)
	}
}

// waitForLockWait returns once a session of conn's database waits on a lock.
func waitForLockWait(t *testing.T, conn *sql.DB) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		var n int
		if err := conn.QueryRow(`SELECT count(*) FROM pg_stat_activity WHERE wait_event_type = 'Lock' AND datname = current_database()`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n > 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the second writer never waited on the first")
}
