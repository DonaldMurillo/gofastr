package migrate

import (
	"context"
	"database/sql"
	"errors"
	"regexp"
	"sync"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
)

// expectSQLiteLease registers the two statements the SQLite lease issues
// on the pinned connection: the idempotent lease-table create and the
// winning upsert (60s lease), which returns the expiry it wrote.
func expectSQLiteLease(mock sqlmock.Sqlmock) {
	mock.ExpectExec(`CREATE TABLE IF NOT EXISTS "_gofastr_migrate_lock"`).
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery(`INSERT INTO "_gofastr_migrate_lock"`).
		WithArgs(int64(60)).
		WillReturnRows(sqlmock.NewRows([]string{"expires_at"}).AddRow(int64(1000)))
}

// expectSQLiteLeaseRelease registers the DELETE the deferred release runs
// after fn has returned, fenced on the expiry the upsert returned.
func expectSQLiteLeaseRelease(mock sqlmock.Sqlmock) {
	mock.ExpectExec(`DELETE FROM "_gofastr_migrate_lock"`).
		WithArgs(int64(1000)).
		WillReturnResult(sqlmock.NewResult(0, 1))
}

func TestWithAdvisoryLock_SQLiteRunsFn(t *testing.T) {
	db, mock, _ := sqlmock.New()
	expectSQLiteLease(mock)
	expectSQLiteLeaseRelease(mock)
	ran := false
	err := WithAdvisoryLock(context.Background(), db, DialectSQLite, func(_ *sql.Conn) error {
		ran = true
		return nil
	})
	if err != nil {
		t.Fatalf("WithAdvisoryLock: %v", err)
	}
	if !ran {
		t.Fatal("fn did not run between the SQLite lease acquire and release")
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("unmet: %v", err)
	}
}

func TestWithAdvisoryLock_SQLiteContextDoneWhileWaiting(t *testing.T) {
	holder := sqltest.OpenMemory(t)
	waiter := sqltest.OpenMemory(t)
	entered := make(chan struct{})
	release := make(chan struct{})
	holderErr := make(chan error, 1)
	var workers sync.WaitGroup
	t.Cleanup(func() {
		close(release)
		workers.Wait()
	})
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
		t.Fatalf("SQLite lock holder did not enter its callback: %v", err)
	}

	for _, tc := range []struct {
		name string
		want error
	}{
		{"deadline", context.DeadlineExceeded},
		{"already_canceled", context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
			defer cancel()
			if tc.want == context.Canceled {
				cancel()
			}
			result := make(chan error, 1)
			workers.Go(func() {
				result <- WithAdvisoryLock(ctx, waiter, DialectSQLite, func(*sql.Conn) error {
					return errors.New("SQLite lock waiter ran its callback")
				})
			})
			select {
			case err := <-result:
				want := "migrate lock: waiting for SQLite process lock: " + tc.want.Error()
				if !errors.Is(err, tc.want) || err.Error() != want {
					t.Fatalf("WithAdvisoryLock = %v, want %q wrapping %v", err, want, tc.want)
				}
			case <-time.After(time.Second):
				t.Fatal("SQLite lock waiter did not return before the holder released the lock")
			}
		})
	}
}

func TestWithAdvisoryLock_SQLiteAlreadyCanceledWithFreeGate(t *testing.T) {
	db := sqltest.OpenMemory(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	ran := false
	for i := range 100 {
		err := WithAdvisoryLock(ctx, db, DialectSQLite, func(*sql.Conn) error {
			ran = true
			return nil
		})
		const want = "migrate lock: waiting for SQLite process lock: context canceled"
		if ran || !errors.Is(err, context.Canceled) || err.Error() != want {
			t.Fatalf("iteration %d: WithAdvisoryLock = %v, ran=%t, want %q wrapping context.Canceled", i, err, ran, want)
		}
	}
	if held := len(sqliteMigrateGate); held != 0 {
		t.Fatalf("sqliteMigrateGate still held after canceled waits: len=%d", held)
	}
}

func TestWithAdvisoryLock_NilDBStillRunsFn(t *testing.T) {
	ran := false
	err := WithAdvisoryLock(context.Background(), nil, DialectPostgres, func(_ *sql.Conn) error {
		ran = true
		return nil
	})
	if err != nil {
		t.Fatalf("WithAdvisoryLock(nil db): %v", err)
	}
	if !ran {
		t.Fatal("fn did not run with a nil db")
	}
}

func TestWithAdvisoryLock_PropagatesFnError(t *testing.T) {
	db, mock, _ := sqlmock.New()
	expectSQLiteLease(mock)
	expectSQLiteLeaseRelease(mock)
	sentinel := errors.New("boom")
	err := WithAdvisoryLock(context.Background(), db, DialectSQLite, func(_ *sql.Conn) error {
		return sentinel
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("expected sentinel error, got %v", err)
	}
}

// TestWithAdvisoryLock_PostgresLockUnlockOrder asserts the Postgres path takes
// pg_advisory_lock before fn and releases it after, on the same pinned
// connection.
func TestWithAdvisoryLock_PostgresLockUnlockOrder(t *testing.T) {
	db, mock, err := sqlmock.New(sqlmock.MonitorPingsOption(false))
	if err != nil {
		t.Fatalf("sqlmock.New: %v", err)
	}
	defer db.Close()

	mock.ExpectQuery(regexp.QuoteMeta("SELECT pg_try_advisory_lock($1)")).
		WithArgs(AdvisoryLockKey).
		WillReturnRows(sqlmock.NewRows([]string{"pg_try_advisory_lock"}).AddRow(true))
	mock.ExpectQuery(regexp.QuoteMeta("SELECT pg_advisory_unlock($1)")).
		WithArgs(AdvisoryLockKey).WillReturnRows(sqlmock.NewRows([]string{"pg_advisory_unlock"}).AddRow(true))

	ran := false
	err = WithAdvisoryLock(context.Background(), db, DialectPostgres, func(_ *sql.Conn) error {
		ran = true
		return nil
	})
	if err != nil {
		t.Fatalf("WithAdvisoryLock(postgres): %v", err)
	}
	if !ran {
		t.Fatal("fn did not run between lock and unlock")
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("unmet expectations: %v", err)
	}
}

// TestWithAdvisoryLock_PostgresRetriesUntilAcquired asserts the poll loop
// keeps trying while the lock is held elsewhere (pg_try_advisory_lock returns
// false), then proceeds once it wins.
func TestWithAdvisoryLock_PostgresRetriesUntilAcquired(t *testing.T) {
	prev := lockPollInterval
	lockPollInterval = time.Millisecond
	defer func() { lockPollInterval = prev }()

	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatalf("sqlmock.New: %v", err)
	}
	defer db.Close()

	falseRow := func() *sqlmock.Rows {
		return sqlmock.NewRows([]string{"pg_try_advisory_lock"}).AddRow(false)
	}
	trueRow := func() *sqlmock.Rows {
		return sqlmock.NewRows([]string{"pg_try_advisory_lock"}).AddRow(true)
	}
	q := regexp.QuoteMeta("SELECT pg_try_advisory_lock($1)")
	mock.ExpectQuery(q).WillReturnRows(falseRow())
	mock.ExpectQuery(q).WillReturnRows(falseRow())
	mock.ExpectQuery(q).WillReturnRows(trueRow())
	mock.ExpectQuery(regexp.QuoteMeta("SELECT pg_advisory_unlock($1)")).
		WillReturnRows(sqlmock.NewRows([]string{"pg_advisory_unlock"}).AddRow(true))

	ran := false
	if err := WithAdvisoryLock(context.Background(), db, DialectPostgres, func(_ *sql.Conn) error {
		ran = true
		return nil
	}); err != nil {
		t.Fatalf("WithAdvisoryLock: %v", err)
	}
	if !ran {
		t.Fatal("fn did not run after the lock was finally acquired")
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("unmet expectations: %v", err)
	}
}

// TestWithAdvisoryLock_PostgresCtxCancelWhileWaiting asserts that a contended
// lock returns promptly when ctx is cancelled, and fn never runs, the
// deadlock-avoidance guarantee.
func TestWithAdvisoryLock_PostgresCtxCancelWhileWaiting(t *testing.T) {
	prev := lockPollInterval
	lockPollInterval = 5 * time.Millisecond
	defer func() { lockPollInterval = prev }()

	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatalf("sqlmock.New: %v", err)
	}
	defer db.Close()

	// Always "held by someone else".
	mock.MatchExpectationsInOrder(false)
	q := regexp.QuoteMeta("SELECT pg_try_advisory_lock($1)")
	for range 50 {
		mock.ExpectQuery(q).WillReturnRows(
			sqlmock.NewRows([]string{"pg_try_advisory_lock"}).AddRow(false))
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()

	ran := false
	err = WithAdvisoryLock(ctx, db, DialectPostgres, func(_ *sql.Conn) error {
		ran = true
		return nil
	})
	if err == nil {
		t.Fatal("expected a context error while waiting for the lock")
	}
	if ran {
		t.Fatal("fn must not run when the lock was never acquired")
	}
}

func TestWithAdvisoryLock_PostgresLockAcquireError(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatalf("sqlmock.New: %v", err)
	}
	defer db.Close()

	mock.ExpectQuery(regexp.QuoteMeta("SELECT pg_try_advisory_lock($1)")).
		WillReturnError(errors.New("conn reset"))

	ran := false
	err = WithAdvisoryLock(context.Background(), db, DialectPostgres, func(_ *sql.Conn) error {
		ran = true
		return nil
	})
	if err == nil {
		t.Fatal("expected an error when the lock acquire fails")
	}
	if ran {
		t.Fatal("fn must not run when the lock cannot be acquired")
	}
}

func TestWithAdvisoryLock_PostgresUnlockBoundedOnStall(t *testing.T) {
	prev := postgresUnlockTimeout
	postgresUnlockTimeout = 25 * time.Millisecond
	t.Cleanup(func() { postgresUnlockTimeout = prev })

	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatalf("sqlmock.New: %v", err)
	}
	defer db.Close()

	mock.ExpectQuery(regexp.QuoteMeta("SELECT pg_try_advisory_lock($1)")).
		WithArgs(AdvisoryLockKey).
		WillReturnRows(sqlmock.NewRows([]string{"pg_try_advisory_lock"}).AddRow(true))
	mock.ExpectQuery(regexp.QuoteMeta("SELECT pg_advisory_unlock($1)")).
		WithArgs(AdvisoryLockKey).
		WillDelayFor(2 * time.Second).
		WillReturnRows(sqlmock.NewRows([]string{"pg_advisory_unlock"}).AddRow(true))

	done := make(chan error, 1)
	go func() {
		done <- WithAdvisoryLock(context.Background(), db, DialectPostgres, func(_ *sql.Conn) error {
			return nil
		})
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("WithAdvisoryLock: %v", err)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("WithAdvisoryLock hung on a stalled pg_advisory_unlock beyond postgresUnlockTimeout")
	}
}

func TestAcquireGate(t *testing.T) {
	shortCtx, cancelShort := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancelShort()
	if _, err := AcquireGate(shortCtx, nil); err == nil || errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("nil gate got %v, want immediate invalid-gate error", err)
	}
	if _, err := AcquireGate(shortCtx, make(chan struct{})); err == nil || errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("unbuffered gate got %v, want immediate invalid-gate error", err)
	}

	gate := make(chan struct{}, 1)
	release, err := AcquireGate(context.Background(), gate)
	if err != nil {
		t.Fatalf("AcquireGate free gate: %v", err)
	}
	// Busy gate honors context cancellation.
	busyCtx, cancel := context.WithTimeout(context.Background(), 15*time.Millisecond)
	defer cancel()
	if _, err := AcquireGate(busyCtx, gate); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("busy gate got %v, want DeadlineExceeded", err)
	}
	// Repeated release calls must be safe and must not steal a later holder's lock.
	release()
	release()

	release2, err := AcquireGate(context.Background(), gate)
	if err != nil {
		t.Fatalf("AcquireGate after double release: %v", err)
	}
	release() // stale call from first holder must not release release2
	if len(gate) != 1 {
		t.Fatalf("stale release stole active gate: len=%d", len(gate))
	}
	release2()

	// Already-canceled context on a free gate always leaves the gate released.
	canceledCtx, cancelNow := context.WithCancel(context.Background())
	cancelNow()
	for range 100 {
		if _, err := AcquireGate(canceledCtx, gate); !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled gate got %v, want Canceled", err)
		}
		if len(gate) != 0 {
			t.Fatalf("gate leaked after canceled acquire: len=%d", len(gate))
		}
	}
}
