package migrate

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"

	"github.com/DonaldMurillo/gofastr/internal/sqltest"
)

func openSQLiteFile(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite3", "file:"+path+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func mustExec(t *testing.T, db *sql.DB, stmt string) {
	t.Helper()
	if _, err := db.Exec(stmt); err != nil {
		t.Fatalf("%s: %v", stmt, err)
	}
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func captureSlog(t *testing.T) *syncBuffer {
	t.Helper()
	buf := &syncBuffer{}
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return buf
}

func leaseExpiry(t *testing.T, db *sql.DB, table string) (int64, bool) {
	t.Helper()
	var at int64
	err := db.QueryRow(`SELECT expires_at FROM ` + table + ` WHERE id = 1`).Scan(&at)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false
	}
	if err != nil {
		t.Fatal(err)
	}
	return at, true
}

func expectSQLiteLease(mock sqlmock.Sqlmock) {
	mock.ExpectExec(`CREATE TABLE IF NOT EXISTS "_gofastr_migrate_lock"`).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery(`INSERT INTO "_gofastr_migrate_lock"`).WithArgs(int64(60)).WillReturnRows(sqlmock.NewRows([]string{"expires_at"}).AddRow(int64(1000)))
}

func expectSQLiteLeaseRelease(mock sqlmock.Sqlmock) {
	mock.ExpectExec(`DELETE FROM "_gofastr_migrate_lock"`).WithArgs(int64(1000)).WillReturnResult(sqlmock.NewResult(0, 1))
}

func TestWithAdvisoryLock_SQLiteRunsFn(t *testing.T) {
	db, mock, _ := sqlmock.New()
	expectSQLiteLease(mock)
	expectSQLiteLeaseRelease(mock)
	ran := false
	if err := WithAdvisoryLock(context.Background(), db, DialectSQLite, func(_ *sql.Conn) error { ran = true; return nil }); err != nil || !ran {
		t.Fatalf("ran=%v err=%v", ran, err)
	}
	mustMockMet(t, mock)
}

func checkSQLiteLockWaiter(t *testing.T, waiter *sql.DB, workers *sync.WaitGroup, wantErr error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if wantErr == context.Canceled {
		cancel()
	}
	result := make(chan error, 1)
	workers.Go(func() {
		result <- WithAdvisoryLock(ctx, waiter, DialectSQLite, func(*sql.Conn) error { return errors.New("waiter ran") })
	})
	select {
	case err := <-result:
		want := "migrate lock: waiting for SQLite process lock: " + wantErr.Error()
		if !errors.Is(err, wantErr) || err.Error() != want {
			t.Fatalf("got %v, want %q", err, want)
		}
	case <-time.After(time.Second):
		t.Fatal("waiter did not return")
	}
}

func TestWithAdvisoryLock_SQLiteContextDoneWhileWaiting(t *testing.T) {
	holder, waiter := sqltest.OpenMemory(t), sqltest.OpenMemory(t)
	entered, release, holderErr := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	var workers sync.WaitGroup
	t.Cleanup(func() { close(release); workers.Wait() })
	workers.Go(func() {
		holderErr <- WithAdvisoryLock(t.Context(), holder, DialectSQLite, func(*sql.Conn) error {
			close(entered)
			<-release
			return nil
		})
	})
	select {
	case <-entered:
	case err := <-holderErr:
		t.Fatalf("holder failed: %v", err)
	}
	for _, tc := range []struct {
		name string
		want error
	}{{"deadline", context.DeadlineExceeded}, {"already_canceled", context.Canceled}} {
		t.Run(tc.name, func(t *testing.T) { checkSQLiteLockWaiter(t, waiter, &workers, tc.want) })
	}
}

func TestWithAdvisoryLock_SQLiteAlreadyCanceledWithFreeGate(t *testing.T) {
	db := sqltest.OpenMemory(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	ran := false
	for i := range 100 {
		err := WithAdvisoryLock(ctx, db, DialectSQLite, func(*sql.Conn) error { ran = true; return nil })
		const want = "migrate lock: waiting for SQLite process lock: context canceled"
		if ran || !errors.Is(err, context.Canceled) || err.Error() != want {
			t.Fatalf("iter %d: err=%v ran=%v", i, err, ran)
		}
	}
	if len(sqliteMigrateGate) != 0 {
		t.Fatalf("gate still held: %d", len(sqliteMigrateGate))
	}
}

func TestWithAdvisoryLock_NilDBStillRunsFn(t *testing.T) {
	ran := false
	if err := WithAdvisoryLock(context.Background(), nil, DialectPostgres, func(_ *sql.Conn) error { ran = true; return nil }); err != nil || !ran {
		t.Fatalf("ran=%v err=%v", ran, err)
	}
}

func TestWithAdvisoryLock_PropagatesFnError(t *testing.T) {
	db, mock, _ := sqlmock.New()
	expectSQLiteLease(mock)
	expectSQLiteLeaseRelease(mock)
	sentinel := errors.New("boom")
	if err := WithAdvisoryLock(context.Background(), db, DialectSQLite, func(_ *sql.Conn) error { return sentinel }); !errors.Is(err, sentinel) {
		t.Fatalf("got %v", err)
	}
}

func TestWithAdvisoryLock_PostgresLockUnlockOrder(t *testing.T) {
	db, mock, _ := sqlmock.New(sqlmock.MonitorPingsOption(false))
	defer db.Close()
	expectLock(mock)
	expectUnlock(mock)
	ran := false
	if err := WithAdvisoryLock(context.Background(), db, DialectPostgres, func(_ *sql.Conn) error { ran = true; return nil }); err != nil || !ran {
		t.Fatalf("ran=%v err=%v", ran, err)
	}
	mustMockMet(t, mock)
}

func TestWithAdvisoryLock_PostgresRetriesUntilAcquired(t *testing.T) {
	prev := lockPollInterval
	lockPollInterval = time.Millisecond
	defer func() { lockPollInterval = prev }()
	db, mock, _ := sqlmock.New()
	defer db.Close()
	q := regexp.QuoteMeta("SELECT pg_try_advisory_lock($1)")
	mock.ExpectQuery(q).WillReturnRows(sqlmock.NewRows([]string{"pg_try_advisory_lock"}).AddRow(false))
	mock.ExpectQuery(q).WillReturnRows(sqlmock.NewRows([]string{"pg_try_advisory_lock"}).AddRow(false))
	mock.ExpectQuery(q).WillReturnRows(sqlmock.NewRows([]string{"pg_try_advisory_lock"}).AddRow(true))
	mock.ExpectQuery(regexp.QuoteMeta("SELECT pg_advisory_unlock($1)")).WillReturnRows(sqlmock.NewRows([]string{"pg_advisory_unlock"}).AddRow(true))
	ran := false
	if err := WithAdvisoryLock(context.Background(), db, DialectPostgres, func(_ *sql.Conn) error { ran = true; return nil }); err != nil || !ran {
		t.Fatalf("ran=%v err=%v", ran, err)
	}
	mustMockMet(t, mock)
}

func TestWithAdvisoryLock_PostgresCtxCancelWhileWaiting(t *testing.T) {
	prev := lockPollInterval
	lockPollInterval = 5 * time.Millisecond
	defer func() { lockPollInterval = prev }()
	db, mock, _ := sqlmock.New()
	defer db.Close()
	mock.MatchExpectationsInOrder(false)
	q := regexp.QuoteMeta("SELECT pg_try_advisory_lock($1)")
	for range 50 {
		mock.ExpectQuery(q).WillReturnRows(sqlmock.NewRows([]string{"pg_try_advisory_lock"}).AddRow(false))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	ran := false
	if err := WithAdvisoryLock(ctx, db, DialectPostgres, func(_ *sql.Conn) error { ran = true; return nil }); err == nil || ran {
		t.Fatalf("err=%v ran=%v", err, ran)
	}
}

func TestWithAdvisoryLock_PostgresLockAcquireError(t *testing.T) {
	db, mock, _ := sqlmock.New()
	defer db.Close()
	mock.ExpectQuery(regexp.QuoteMeta("SELECT pg_try_advisory_lock($1)")).WillReturnError(errors.New("conn reset"))
	ran := false
	if err := WithAdvisoryLock(context.Background(), db, DialectPostgres, func(_ *sql.Conn) error { ran = true; return nil }); err == nil || ran {
		t.Fatalf("err=%v ran=%v", err, ran)
	}
}

func TestWithAdvisoryLock_PostgresUnlockBoundedOnStall(t *testing.T) {
	prev := postgresUnlockTimeout
	postgresUnlockTimeout = 25 * time.Millisecond
	t.Cleanup(func() { postgresUnlockTimeout = prev })
	db, mock, _ := sqlmock.New()
	defer db.Close()
	expectLock(mock)
	mock.ExpectQuery(regexp.QuoteMeta("SELECT pg_advisory_unlock($1)")).WithArgs(AdvisoryLockKey).WillDelayFor(2 * time.Second).
		WillReturnRows(sqlmock.NewRows([]string{"pg_advisory_unlock"}).AddRow(true))
	done := make(chan error, 1)
	go func() {
		done <- WithAdvisoryLock(context.Background(), db, DialectPostgres, func(_ *sql.Conn) error { return nil })
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("hung on stalled unlock")
	}
}

func TestUnlockAfterCancelDuringFn(t *testing.T) {
	db, mock, _ := sqlmock.New()
	defer db.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	mock.ExpectQuery("SELECT pg_try_advisory_lock").WillReturnRows(sqlmock.NewRows([]string{"got"}).AddRow(true))
	mock.ExpectQuery("SELECT pg_advisory_unlock").WillReturnRows(sqlmock.NewRows([]string{"pg_advisory_unlock"}).AddRow(true))
	sentinel := errors.New("shutdown")
	if err := WithAdvisoryLock(ctx, db, DialectPostgres, func(_ *sql.Conn) error { cancel(); return sentinel }); !errors.Is(err, sentinel) {
		t.Fatalf("err=%v", err)
	}
	mustMockMet(t, mock)
}

func TestCustomLockKeyAcquireAndRelease(t *testing.T) {
	db, mock, _ := sqlmock.New()
	defer db.Close()
	const custom int64 = -9876543210
	mock.ExpectQuery("SELECT pg_try_advisory_lock").WithArgs(custom).WillReturnRows(sqlmock.NewRows([]string{"got"}).AddRow(true))
	mock.ExpectQuery("SELECT pg_advisory_unlock").WithArgs(custom).WillReturnRows(sqlmock.NewRows([]string{"pg_advisory_unlock"}).AddRow(true))
	ran := false
	if err := WithAdvisoryLockKey(context.Background(), db, DialectPostgres, custom, func(_ *sql.Conn) error { ran = true; return nil }); err != nil || !ran {
		t.Fatalf("ran=%v err=%v", ran, err)
	}
	mustMockMet(t, mock)
}

func TestDistinctLockKeysForDdlAndSeed(t *testing.T) {
	if AdvisoryLockKey == SeedAdvisoryLockKey {
		t.Fatal("DDL and seed keys collided")
	}
}

func TestAcquireGate(t *testing.T) {
	shortCtx, cancelShort := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancelShort()
	if _, err := AcquireGate(shortCtx, nil); err == nil || errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("nil gate: %v", err)
	}
	if _, err := AcquireGate(shortCtx, make(chan struct{})); err == nil || errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("unbuffered gate: %v", err)
	}
	gate := make(chan struct{}, 1)
	release, err := AcquireGate(context.Background(), gate)
	if err != nil {
		t.Fatal(err)
	}
	busyCtx, cancel := context.WithTimeout(context.Background(), 15*time.Millisecond)
	defer cancel()
	if _, err := AcquireGate(busyCtx, gate); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("busy gate: %v", err)
	}
	release()
	release()
	release2, err := AcquireGate(context.Background(), gate)
	if err != nil {
		t.Fatal(err)
	}
	release()
	if len(gate) != 1 {
		t.Fatalf("stale release stole gate")
	}
	release2()
	canceledCtx, cancelNow := context.WithCancel(context.Background())
	cancelNow()
	for range 100 {
		if _, err := AcquireGate(canceledCtx, gate); !errors.Is(err, context.Canceled) || len(gate) != 0 {
			t.Fatalf("canceled gate: err=%v len=%d", err, len(gate))
		}
	}
}

func TestStaleLeaseCannotTouchNewer(t *testing.T) {
	logs := captureSlog(t)
	path := filepath.Join(t.TempDir(), "lease.db")
	dbA, dbB := openSQLiteFile(t, path), openSQLiteFile(t, path)
	ctx, table := context.Background(), "_t_lock"
	releaseA, err := AcquireSQLiteLease(ctx, dbA, table, 3*time.Second, "test")
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, dbB, `UPDATE `+table+` SET expires_at = 0`)
	releaseB, err := AcquireSQLiteLease(ctx, dbB, table, 30*time.Second, "test")
	if err != nil {
		t.Fatal(err)
	}
	held, _ := leaseExpiry(t, dbB, table)
	time.Sleep(1300 * time.Millisecond)
	if got, ok := leaseExpiry(t, dbB, table); !ok || got != held {
		t.Fatalf("after heartbeat: %d (%v) want %d", got, ok, held)
	}
	releaseA()
	if got, ok := leaseExpiry(t, dbB, table); !ok || got != held {
		t.Fatalf("after stale release: %d (%v) want %d", got, ok, held)
	}
	if n := strings.Count(logs.String(), "lease lost"); n != 1 {
		t.Fatalf("logged %d times:\n%s", n, logs.String())
	}
	releaseB()
	if _, ok := leaseExpiry(t, dbB, table); ok {
		t.Fatal("release left row")
	}
}

func TestStaleReleaseKeepsNewerRow(t *testing.T) {
	logs := captureSlog(t)
	path := filepath.Join(t.TempDir(), "release.db")
	dbA, dbB := openSQLiteFile(t, path), openSQLiteFile(t, path)
	ctx, table := context.Background(), "_t_lock"
	releaseA, err := AcquireSQLiteLease(ctx, dbA, table, 30*time.Second, "test")
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, dbB, `UPDATE `+table+` SET expires_at = 0`)
	releaseB, err := AcquireSQLiteLease(ctx, dbB, table, 40*time.Second, "test")
	if err != nil {
		t.Fatal(err)
	}
	defer releaseB()
	held, _ := leaseExpiry(t, dbB, table)
	releaseA()
	if got, ok := leaseExpiry(t, dbB, table); !ok || got != held || !strings.Contains(logs.String(), "lease lost") {
		t.Fatalf("got=%d ok=%v logs=%s", got, ok, logs.String())
	}
}

func TestPoolOneRunKeepsLease(t *testing.T) {
	prevLease := migrateLease
	migrateLease = 3 * time.Second
	t.Cleanup(func() { migrateLease = prevLease })
	path := filepath.Join(t.TempDir(), "pool1.db")
	db, other := openSQLiteFile(t, path), openSQLiteFile(t, path)
	db.SetMaxOpenConns(1)
	m := New(db, WithDialect(DialectSQLite))
	for v := uint64(1); v <= 4; v++ {
		mustReg(t, m, Migration{Version: v, Name: "t", Up: "CREATE TABLE t" + string(rune('0'+v)) + " (id INTEGER)"})
	}
	var stolen bool
	testHookAfterMigration = func(mig Migration) {
		time.Sleep(time.Second)
		if mig.Version != 4 {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
		defer cancel()
		if release, err := AcquireSQLiteLease(ctx, other, "_gofastr_migrate_lock", 3*time.Second, "other"); err == nil {
			stolen = true
			release()
		}
	}
	t.Cleanup(func() { testHookAfterMigration = nil })
	if err := m.Up(context.Background()); err != nil || stolen {
		t.Fatalf("Up=%v stolen=%v", err, stolen)
	}
}

func TestLostLeaseStopsRun(t *testing.T) {
	captureSlog(t)
	db := openSQLiteFile(t, filepath.Join(t.TempDir(), "lost.db"))
	m := New(db, WithDialect(DialectSQLite))
	mustReg(t, m, Migration{Version: 1, Name: "steal", Up: "UPDATE _gofastr_migrate_lock SET expires_at = expires_at + 1000"})
	mustReg(t, m, Migration{Version: 2, Name: "after", Up: "CREATE TABLE after_loss (id INTEGER)"})
	if err := m.Up(context.Background()); err == nil || !strings.Contains(err.Error(), "lease lost") {
		t.Fatalf("Up=%v", err)
	}
	if tableExists(t, db, "after_loss") {
		t.Fatal("applied after losing lease")
	}
}

func TestLostLeaseStopsRollback(t *testing.T) {
	captureSlog(t)
	db := openSQLiteFile(t, filepath.Join(t.TempDir(), "lostdown.db"))
	m := New(db, WithDialect(DialectSQLite))
	mustReg(t, m, Migration{Version: 1, Name: "keep", Up: "CREATE TABLE kept (id INTEGER)", Down: "DROP TABLE kept"})
	mustReg(t, m, Migration{Version: 2, Name: "steal", Up: "CREATE TABLE t2 (id INTEGER)", Down: "UPDATE _gofastr_migrate_lock SET expires_at = expires_at + 1000"})
	if err := m.Up(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := m.Down(context.Background(), 2); err == nil || !strings.Contains(err.Error(), "lease lost") {
		t.Fatalf("Down=%v", err)
	}
	if !tableExists(t, db, "kept") {
		t.Fatal("rolled back after losing lease")
	}
}

const failingRebuild = "PRAGMA foreign_keys=OFF; PRAGMA legacy_alter_table=ON; BEGIN; CREATE TABLE half (id INTEGER); INSERT INTO nowhere VALUES (1); " +
	"COMMIT; PRAGMA legacy_alter_table=OFF; PRAGMA foreign_keys=ON"

func wantCleanConnection(t *testing.T, db *sql.DB) {
	t.Helper()
	var enforced, legacy, half int
	if err := db.QueryRow("SELECT foreign_keys, legacy_alter_table, (SELECT COUNT(*) FROM sqlite_master WHERE name = 'half') FROM pragma_foreign_keys, pragma_legacy_alter_table").Scan(&enforced, &legacy, &half); err != nil {
		t.Fatal(err)
	}
	if enforced != 1 || legacy != 0 || half != 0 {
		t.Errorf("enforced=%d legacy=%d half=%d", enforced, legacy, half)
	}
}

func TestFailedNoTxBodyLeavesTheConnectionClean(t *testing.T) {
	ctx := context.Background()
	for name, c := range map[string]struct {
		mig Migration
		run func(*Migrator) error
	}{
		"up":   {Migration{Up: failingRebuild}, func(m *Migrator) error { return m.Up(ctx) }},
		"down": {Migration{Up: "SELECT 1", Down: failingRebuild}, func(m *Migrator) error { return errors.Join(m.Up(ctx), m.Down(ctx, 1)) }},
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "app.db")
			db, other := openSQLiteFile(t, path), openSQLiteFile(t, path)
			db.SetMaxOpenConns(1)
			mustExec(t, db, "PRAGMA foreign_keys=ON")
			c.mig.Version, c.mig.NoTransaction = 1, true
			m := New(db, WithDialect(DialectSQLite))
			mustReg(t, m, c.mig)
			if c.run(m) == nil {
				t.Fatal("failing migration applied")
			}
			mustExec(t, other, "CREATE TABLE free (id INTEGER)")
			if at, held := leaseExpiry(t, other, "_gofastr_migrate_lock"); held {
				t.Errorf("lock still held until %d", at)
			}
			wantCleanConnection(t, db)
			if err := m.Up(ctx); !errors.Is(err, ErrDirty) {
				t.Errorf("second run=%v want ErrDirty", err)
			}
		})
	}
}

func TestNoTxBodyNeedsTheSettingsItMayChange(t *testing.T) {
	for _, unreadable := range []string{"foreign_keys", "legacy_alter_table"} {
		m, mock := newTestMigratorWithDialect(t, DialectSQLite)
		fail := errors.New("disk I/O error")
		if unreadable == "legacy_alter_table" {
			mock.ExpectQuery("PRAGMA foreign_keys").WillReturnRows(sqlmock.NewRows([]string{"on"}).AddRow(1))
		}
		mock.ExpectQuery("PRAGMA " + unreadable).WillReturnError(fail)
		conn, err := m.db.Conn(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if err := m.execNoTx(context.Background(), conn, failingRebuild); !errors.Is(err, fail) || !strings.Contains(err.Error(), unreadable) {
			t.Errorf("%s: got %v", unreadable, err)
		}
	}
}

func TestSQLiteUpStaleReadWaitsNotFails(t *testing.T) {
	path := filepath.Join(t.TempDir(), "stale.db")
	dbA, dbB := openSQLiteFile(t, path), openSQLiteFile(t, path)
	newMig := func(db *sql.DB) *Migrator {
		m := New(db, WithDialect(DialectSQLite))
		mustReg(t, m, Migration{Version: 1, Name: "create_cfg", Up: "CREATE TABLE cfg (k TEXT)", Down: "DROP TABLE cfg"})
		mustReg(t, m, Migration{Version: 2, Name: "seed_cfg", Up: "INSERT INTO cfg (k) VALUES ('one')", Down: "DELETE FROM cfg"})
		return m
	}
	ctx := context.Background()
	mA, mB := newMig(dbA), newMig(dbB)
	connA, err := dbA.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer connA.Close()
	tbl, _ := mA.qtable()
	if err := mA.createMigrationsTable(ctx, connA, tbl, false); err != nil {
		t.Fatal(err)
	}
	tableGa, _ := mA.hasGroupColumn(ctx, connA, tbl)
	applied, _ := mA.appliedVersions(ctx, connA, tbl, tableGa)
	pending := pendingMigrations(mA.selectedMigrations(nil), applied)
	if len(pending) != 2 {
		t.Fatalf("pending=%d", len(pending))
	}
	if err := mB.Up(ctx); err != nil {
		t.Fatal(err)
	}
	for _, mig := range pending {
		if err := mA.runMigrationUp(ctx, connA, tbl, mig, tableGa); err != nil {
			t.Errorf("SECURITY: [sqlite-up-race] migration %d failed: %v", mig.Version, err)
		}
	}
	var n, track int
	_ = dbB.QueryRow("SELECT COUNT(*) FROM cfg").Scan(&n)
	_ = dbB.QueryRow("SELECT COUNT(*) FROM _migrations").Scan(&track)
	if n != 1 || track != 2 {
		t.Errorf("cfg=%d track=%d", n, track)
	}
}
