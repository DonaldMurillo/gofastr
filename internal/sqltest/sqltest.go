// Package sqltest holds the SQL read helpers tests across the module share.
package sqltest

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"

	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

// OpenMemory opens an in-memory SQLite database on one connection, since
// each :memory: connection is its own database, and closes it at cleanup.
func OpenMemory(t testing.TB) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	return db
}

// Column runs a one-column query and returns its rows as strings, in the
// order the query returns them, failing t on any error.
func Column(t testing.TB, db *sql.DB, query string, args ...any) []string {
	t.Helper()
	rows, err := db.Query(query, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			t.Fatal(err)
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// AssertTransientDialectProbeFailsClosed verifies that open fails closed with a
// dialect probe error (after 3 retries, with zero DDL executed) when SELECT version()
// keeps failing transiently.
func AssertTransientDialectProbeFailsClosed(t *testing.T, open func(context.Context, *sql.DB) error) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		var probes atomic.Int32
		var execs atomic.Int32
		db := sql.OpenDB(failingProbeConnector{probes: &probes, execs: &execs})
		defer db.Close()

		err := open(t.Context(), db)
		if err == nil || !strings.Contains(err.Error(), "dialect") {
			t.Fatalf("err = %v, want dialect probe error", err)
		}
		if got := execs.Load(); got != 0 {
			t.Fatalf("executed %d statements after failed dialect probe, want 0", got)
		}
		if got := probes.Load(); got != 3 {
			t.Fatalf("dialect probe ran %d times, want 3", got)
		}
	})
}

type failingProbeConnector struct {
	probes *atomic.Int32
	execs  *atomic.Int32
}

func (c failingProbeConnector) Connect(context.Context) (driver.Conn, error) {
	return failingProbeConn(c), nil
}

func (failingProbeConnector) Driver() driver.Driver { return nil }

type failingProbeConn struct {
	probes *atomic.Int32
	execs  *atomic.Int32
}

func (failingProbeConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("unused") }
func (failingProbeConn) Close() error                        { return nil }
func (failingProbeConn) Begin() (driver.Tx, error)           { return nil, errors.New("unused") }

func (c failingProbeConn) QueryContext(_ context.Context, q string, _ []driver.NamedValue) (driver.Rows, error) {
	if !strings.Contains(strings.ToLower(q), "version") {
		return nil, errors.New("unexpected query: " + q)
	}
	c.probes.Add(1)
	return nil, errors.New("connection reset by peer")
}

func (c failingProbeConn) ExecContext(_ context.Context, q string, _ []driver.NamedValue) (driver.Result, error) {
	c.execs.Add(1)
	return nil, errors.New("unexpected exec after failed dialect probe: " + q)
}
