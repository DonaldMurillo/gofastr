package migrate

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

func TestRunSeedsSqliteSeedRunsOnce(t *testing.T) {
	db, err := sql.Open("sqlite3", "file:"+filepath.Join(t.TempDir(), "seeds.db"))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	var runs int32
	entered, release := make(chan struct{}, 2), make(chan struct{})
	seed := func(ctx context.Context, _ *sql.DB) error {
		atomic.AddInt32(&runs, 1)
		entered <- struct{}{}
		select {
		case <-release:
		case <-time.After(3 * time.Second):
		case <-ctx.Done():
		}
		return nil
	}
	go func() { <-entered; <-entered; close(release) }()

	seeded := rawEnt("seeded", "seeded", nil, nil, "id")
	seeded.Config.Seed = seed
	reg := testReg{"seeded": seeded}
	errCh := make(chan error, 2)
	for range 2 {
		go func() { errCh <- RunSeeds(context.Background(), db, reg) }()
	}
	for range 2 {
		if err := <-errCh; err != nil {
			t.Fatalf("RunSeeds: %v", err)
		}
	}
	if got := atomic.LoadInt32(&runs); got != 1 {
		t.Fatalf("SECURITY: [seed] Seed ran %d times on SQLite, want 1", got)
	}
}

func holdSQLiteSeedProcess(t *testing.T) *sql.DB {
	t.Helper()
	holder := sqltest.OpenMemory(t)
	entered, release := make(chan struct{}), make(chan struct{})
	holderErr := make(chan error, 1)
	var workers sync.WaitGroup
	t.Cleanup(func() { close(release); workers.Wait() })
	holderEnt := rawEnt("seeded", "seeded", nil, nil, "id")
	holderEnt.Config.Seed = func(context.Context, *sql.DB) error { close(entered); <-release; return nil }
	workers.Go(func() { holderErr <- RunSeeds(t.Context(), holder, testReg{"seeded": holderEnt}) })
	select {
	case <-entered:
	case err := <-holderErr:
		t.Fatalf("SQLite seed holder did not enter Seed: %v", err)
	}
	return sqltest.OpenMemory(t)
}

type endedCtx struct {
	context.Context
	err error
}

func (c endedCtx) Err() error {
	if c.Context.Err() == nil {
		return nil
	}
	return c.err
}

func endAtSeedGate(t *testing.T, err error) context.Context {
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	go func() {
		defer cancel()
		buf := make([]byte, 1<<20)
		for ctx.Err() == nil && !bytes.Contains(buf[:runtime.Stack(buf, true)], []byte("core/migrate.AcquireGate(")) {
			time.Sleep(time.Millisecond)
		}
	}()
	return endedCtx{ctx, err}
}

func TestRunSeeds_SQLiteDeadlineWhileWaiting(t *testing.T) {
	assertSQLiteSeedWaitHonorsCtx(t, holdSQLiteSeedProcess(t), endAtSeedGate(t, context.DeadlineExceeded), context.DeadlineExceeded)
}

func TestRunSeeds_SQLiteCancelWhileWaiting(t *testing.T) {
	assertSQLiteSeedWaitHonorsCtx(t, holdSQLiteSeedProcess(t), endAtSeedGate(t, context.Canceled), context.Canceled)
}

func TestRunSQLiteSeeds_AlreadyCanceledWithFreeGate(t *testing.T) {
	db := sqltest.OpenMemory(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	ran := false
	ent := rawEnt("seeded", "seeded", nil, nil, "id")
	ent.Config.Seed = func(context.Context, *sql.DB) error { ran = true; return nil }
	merged := map[string]*entity.Entity{"seeded": ent}
	for i := range 100 {
		err := runSQLiteSeeds(ctx, db, merged)
		const want = "seed: waiting for SQLite process lock: context canceled"
		if ran || !errors.Is(err, context.Canceled) || err.Error() != want {
			t.Fatalf("iter %d: err=%v ran=%t, want %q", i, err, ran, want)
		}
	}
	if len(sqliteSeedGate) != 0 {
		t.Fatalf("sqliteSeedGate still held: len=%d", len(sqliteSeedGate))
	}
}

func assertSQLiteSeedWaitHonorsCtx(t *testing.T, waiter *sql.DB, ctx context.Context, want error) {
	t.Helper()
	var ran atomic.Bool
	ent := rawEnt("seeded", "seeded", nil, nil, "id")
	ent.Config.Seed = func(context.Context, *sql.DB) error { ran.Store(true); return errors.New("waiter ran Seed") }
	result := make(chan error, 1)
	go func() { result <- RunSeeds(ctx, waiter, testReg{"seeded": ent}) }()
	select {
	case err := <-result:
		msg := "seed: waiting for SQLite process lock: " + want.Error()
		if ran.Load() || !errors.Is(err, want) || err.Error() != msg {
			t.Fatalf("RunSeeds = %v ran=%t, want %q", err, ran.Load(), msg)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("SQLite seed waiter timed out")
	}
}
