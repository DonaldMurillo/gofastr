package auth

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/DonaldMurillo/gofastr/core/query"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
)

type storeDialect struct {
	resolved atomic.Pointer[migrate.Dialect]
}

func (c *storeDialect) set(d migrate.Dialect) { c.resolved.Store(&d) }

func (c *storeDialect) of(db *sql.DB) migrate.Dialect {
	if d := c.resolved.Load(); d != nil {
		return *d
	}
	d, err := migrate.DetectDialectStrict(db)
	if err != nil {
		slog.Default().Warn("auth: dialect probe failed; assuming SQLite for this call", "err", err)
		return migrate.DialectSQLite
	}
	c.resolved.Store(&d)
	return d
}

// sqlTable holds the connection, table name, and lazy dialect cache shared by SQL stores.
type sqlTable struct {
	db      *sql.DB
	table   string
	dialect storeDialect
}

func (t *sqlTable) sqlDialect() migrate.Dialect { return t.dialect.of(t.db) }
func (t *sqlTable) isPostgres() bool            { return t.sqlDialect() == migrate.DialectPostgres }
func (t *sqlTable) isSQLite() bool              { return t.sqlDialect() == migrate.DialectSQLite }
func (t *sqlTable) quoted() string              { return query.QuoteFolded(t.table) }
func (t *sqlTable) qTable(stmt string) string   { return fmt.Sprintf(stmt, t.quoted()) }

func (t *sqlTable) refuseCaseKept(ctx context.Context, cols ...string) error {
	return refuseCaseKeptTable(ctx, t.db, t.sqlDialect(), t.table, cols...)
}

func (t *sqlTable) addColumnIfMissing(ctx context.Context, col, typ string) error {
	return addColumnIfMissing(ctx, t.db, t.sqlDialect(), t.table, col, typ)
}

func (t *sqlTable) boolColumnSQL() (colType, falseDefault string) {
	if t.isPostgres() {
		return "BOOLEAN", "FALSE"
	}
	return "INTEGER", "0"
}

func (t *sqlTable) tsColumnSQL() string {
	if t.isPostgres() {
		return "TIMESTAMP"
	}
	return "DATETIME"
}

func (t *sqlTable) execAll(ctx context.Context, stmts ...string) error {
	for _, q := range stmts {
		if _, err := t.db.ExecContext(ctx, q); err != nil {
			return err
		}
	}
	return nil
}

func (t *sqlTable) execCount(ctx context.Context, q string, args ...any) (int, error) {
	res, err := t.db.ExecContext(ctx, q, args...)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	return int(n), err
}

func (t *sqlTable) execOne(ctx context.Context, q string, args ...any) (bool, error) {
	n, err := t.execCount(ctx, q, args...)
	return n == 1, err
}

// periodicSweep throttles opportunistic background cleanup queries across calls.
type periodicSweep struct {
	sweepMu   sync.Mutex
	lastSweep time.Time
}

func (p *periodicSweep) run(now time.Time, interval, retry time.Duration, sweep func() error, onErr func(error)) {
	p.sweepMu.Lock()
	if now.Sub(p.lastSweep) < interval {
		p.sweepMu.Unlock()
		return
	}
	p.lastSweep = now
	p.sweepMu.Unlock()
	if err := sweep(); err != nil {
		onErr(err)
		p.sweepMu.Lock()
		if p.lastSweep.Equal(now) {
			if retry == 0 {
				p.lastSweep = time.Time{}
			} else {
				p.lastSweep = now.Add(retry - interval)
			}
		}
		p.sweepMu.Unlock()
	}
}
