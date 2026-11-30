// Package pgtest is the real-Postgres test harness any package in the
// module can use, from TEST_POSTGRES_DSN.
package pgtest

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/dsnredact"
)

var (
	once       sync.Once
	baseDSN    string
	resolveErr error
	using      string
	schemaSeq  atomic.Int64
	logged     atomic.Bool
)

// DSNEnv names the environment variable that supplies a Postgres test DSN.
const DSNEnv = "TEST_POSTGRES_DSN"

// ErrNoPostgres is the error when TEST_POSTGRES_DSN is unset; it names how
// to supply one.
var ErrNoPostgres = errors.New(
	"TEST_POSTGRES_DSN is not set — start one with `make postgres-up` (docker compose) " +
		"or point at an existing server, e.g. " +
		"TEST_POSTGRES_DSN='postgres://test:test@localhost:5432/pgtest?sslmode=disable'")

// ResolveEnv returns the trimmed TEST_POSTGRES_DSN and "env" as its source,
// or ErrNoPostgres, read once per process.
func ResolveEnv() (dsn string, source string, err error) {
	once.Do(func() {
		if dsn := strings.TrimSpace(os.Getenv(DSNEnv)); dsn != "" {
			baseDSN, using = dsn, "env"
			return
		}
		resolveErr = ErrNoPostgres
	})
	return baseDSN, using, resolveErr
}

func resolve() (string, error) {
	dsn, _, err := ResolveEnv()
	return dsn, err
}

func required() bool {
	if strings.TrimSpace(os.Getenv("PGTEST_REQUIRED")) != "" {
		return true
	}
	return os.Getenv("GITHUB_ACTIONS") == "true"
}

// BaseDSN returns the resolved base DSN without connecting, skipping the
// test when none is set, or failing it when Postgres is required.
func BaseDSN(t *testing.T) string {
	t.Helper()
	dsn, err := resolve()
	if err != nil {
		if required() {
			t.Fatalf("pgtest: Postgres is required (PGTEST_REQUIRED/GITHUB_ACTIONS) but unreachable — real-PG suites would otherwise silently skip. resolve error: %v", err)
		}
		t.Skipf("Postgres unavailable: %v", err)
	}
	if logged.CompareAndSwap(false, true) {
		t.Logf("pgtest using %s", using)
	}
	return dsn
}

// RewriteDBName returns the URL dsn pointed at database name, dropping any
// dbname or database query selector.
func RewriteDBName(dsn, name string) (string, error) {
	u, err := url.Parse(dsn)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return "", fmt.Errorf("pgtest.RewriteDBName: parse: %w", err)
	}
	if u.Scheme != "postgres" && u.Scheme != "postgresql" {
		return "", fmt.Errorf("pgtest.RewriteDBName: expected postgres scheme, got %q", u.Scheme)
	}
	u.Path = "/" + name
	q := u.Query()
	q.Del("dbname")
	q.Del("database")
	u.RawQuery = q.Encode()
	return u.String(), nil
}

func skipOrFail(t *testing.T, format string, args ...any) {
	t.Helper()
	if required() {
		t.Fatalf(format, args...)
	}
	t.Skipf(format, args...)
}

// DB returns a *sql.DB scoped to a fresh, uniquely-named schema on the
// shared Postgres, dropped at cleanup.
func DB(t *testing.T) *sql.DB {
	t.Helper()
	base := BaseDSN(t)
	schema := fmt.Sprintf("pgt_%d_%d", os.Getpid(), schemaSeq.Add(1))
	dsn, err := DSNWithSearchPath(base, schema)
	if err != nil {
		t.Fatalf("pgtest: invalid TEST_POSTGRES_DSN: %v", err)
	}
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatalf("open pg: %v", err)
	}
	db.SetMaxOpenConns(1) // advisory-lock correctness on one session
	if err := PingRetry(db, 30, 2*time.Second, 200*time.Millisecond); err != nil {
		db.Close()
		t.Fatalf("ping pg: %v", err)
	}
	if _, err := db.Exec("CREATE SCHEMA " + schema); err != nil {
		db.Close()
		t.Fatalf("create schema %s: %v", schema, err)
	}
	t.Cleanup(func() {
		// best-effort: test cleanup must not replace the original assertion.
		_, _ = db.Exec("DROP SCHEMA " + schema + " CASCADE")
		db.Close()
	})
	return db
}

// SideSchema creates a sibling schema beside db's, for objects a test must
// create outside its search_path, and drops it at cleanup.
func SideSchema(t *testing.T, db *sql.DB, suffix string) string {
	t.Helper()
	var cur string
	if err := db.QueryRow(`SELECT current_schema()`).Scan(&cur); err != nil {
		t.Fatal(err)
	}
	s := cur + suffix
	if _, err := db.Exec("CREATE SCHEMA " + s); err != nil {
		t.Fatalf("create schema %s: %v", s, err)
	}
	// best-effort: test cleanup must not replace the original assertion.
	t.Cleanup(func() { _, _ = db.Exec("DROP SCHEMA " + s + " CASCADE") })
	return s
}

// Replica opens a second pool on the schema db is scoped to, closed at
// cleanup before that schema is dropped.
func Replica(t *testing.T, db *sql.DB) *sql.DB {
	t.Helper()
	var schema string
	if err := db.QueryRow(`SELECT current_schema()`).Scan(&schema); err != nil {
		t.Fatal(err)
	}
	dsn, err := DSNWithSearchPath(BaseDSN(t), schema)
	if err != nil {
		t.Fatal(err)
	}
	other, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { other.Close() })
	return other
}

// FreshDatabaseDSN creates a uniquely-named database and returns a URL DSN
// for it, dropped at cleanup. It skips when the DSN is not URL-form.
func FreshDatabaseDSN(t *testing.T) string {
	t.Helper()
	base := BaseDSN(t)
	if u, err := url.Parse(base); err != nil || u.Scheme == "" {
		skipOrFail(t, "pgtest.FreshDatabaseDSN needs a URL-form base DSN, got %q", RedactDSN(base))
	}
	admin, err := sql.Open("postgres", base)
	if err != nil {
		t.Fatalf("open admin: %v", err)
	}
	if err := PingRetry(admin, 30, 2*time.Second, 200*time.Millisecond); err != nil {
		admin.Close()
		t.Fatalf("ping admin: %v", err)
	}
	name := fmt.Sprintf("clitest_%d_%d", os.Getpid(), schemaSeq.Add(1))
	if _, err := admin.Exec("CREATE DATABASE " + name); err != nil {
		admin.Close()
		t.Fatalf("create database %s: %v", name, err)
	}
	t.Cleanup(func() {
		// best-effort: cleanup only; the test already completed its contract.
		_, _ = admin.Exec("DROP DATABASE IF EXISTS " + name + " WITH (FORCE)")
		admin.Close()
	})
	dsn, err := RewriteDBName(base, name)
	if err != nil {
		skipOrFail(t, "pgtest.FreshDatabaseDSN needs a URL-form base DSN, got %q (%v)", RedactDSN(base), err)
	}
	return dsn
}

// UnusedDSN returns a URL DSN for a database that does not exist yet, and
// a cleanup that drops it if something created it. Only the cleanup
// connects.
func UnusedDSN(t *testing.T) (string, func()) {
	t.Helper()
	base := BaseDSN(t)
	if u, err := url.Parse(base); err != nil || u.Scheme == "" {
		skipOrFail(t, "pgtest.UnusedDSN needs a URL-form base DSN, got %q", RedactDSN(base))
	}
	name := fmt.Sprintf("created_%d_%d", os.Getpid(), schemaSeq.Add(1))
	dsn, err := RewriteDBName(base, name)
	if err != nil {
		skipOrFail(t, "pgtest.UnusedDSN needs a URL-form base DSN, got %q (%v)", RedactDSN(base), err)
	}
	drop := func() {
		admin, err := sql.Open("postgres", base)
		if err != nil {
			return
		}
		defer admin.Close()
		// best-effort: returned cleanup cannot report after its caller exits.
		_, _ = admin.Exec("DROP DATABASE IF EXISTS " + name + " WITH (FORCE)")
	}
	return dsn, drop
}

// RedactDSN masks credentials in a DSN for logging (dsnredact.Redact).
func RedactDSN(dsn string) string {
	return dsnredact.Redact(dsn)
}

// PingRetry pings db up to attempts times, with a timeout per ping and an
// interval between attempts, returning the last error until a ping succeeds.
func PingRetry(db *sql.DB, attempts int, timeout, interval time.Duration) error {
	return pingRetry(db, timeout, interval, func(attempt int) bool { return attempt < attempts })
}

// PingRetryFor starts pings for budget, with a timeout per ping and an
// interval between attempts. A ping in progress keeps its own timeout.
func PingRetryFor(db *sql.DB, budget, timeout, interval time.Duration) error {
	deadline := time.Now().Add(budget)
	return pingRetry(db, timeout, interval, func(int) bool { return time.Now().Before(deadline) })
}

func pingRetry(db *sql.DB, timeout, interval time.Duration, canTry func(int) bool) error {
	var err error
	for attempt := 0; canTry(attempt); attempt++ {
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		err = db.PingContext(ctx)
		cancel()
		if err == nil {
			return nil
		}
		time.Sleep(interval)
	}
	return err
}
