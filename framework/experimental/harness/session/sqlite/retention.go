package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// DropMetadata deletes event rows older than age, except those of exemptSessions, and returns how many it deleted.
func (s *Store) DropMetadata(ctx context.Context, age time.Duration, exemptSessions []string) (int64, error) {
	query, args := `DELETE FROM events WHERE ts < ?`, []any{tsFormat(time.Now().Add(-age))}
	if len(exemptSessions) > 0 {
		query += ` AND session NOT IN (` + inPlaceholders(len(exemptSessions)) + `)`
		for _, id := range exemptSessions {
			args = append(args, id)
		}
	}
	return s.execCount(ctx, sql.Result.RowsAffected, query, args...)
}

// MonthlyRollover keeps one session log per UTC month, sessions-YYYYMM.db, under one directory.
type MonthlyRollover struct {
	mu         sync.Mutex
	dir, month string
	current    *Store
}

// NewMonthlyRollover opens the current month's store under dir.
func NewMonthlyRollover(dir string) (*MonthlyRollover, error) {
	m := &MonthlyRollover{dir: dir}
	_, err := m.Current()
	return m, err
}

// Current returns the current month's store, closing last month's when the month has changed.
func (m *MonthlyRollover) Current() (*Store, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	month := time.Now().UTC().Format("200601")
	if m.current == nil || m.month != month {
		if m.current != nil {
			_ = m.current.Close()
			m.current = nil
		}
		s, err := Open(filepath.Join(m.dir, "sessions-"+month+".db"))
		if err != nil {
			return nil, err
		}
		m.current, m.month = s, month
	}
	return m.current, nil
}

// ListArchives returns every month file in the directory, oldest first.
func (m *MonthlyRollover) ListArchives() ([]string, error) {
	entries, err := os.ReadDir(m.dir)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if n := e.Name(); len(n) >= len("sessions-YYYYMM.db") && strings.HasPrefix(n, "sessions-") && filepath.Ext(n) == ".db" {
			out = append(out, filepath.Join(m.dir, n))
		}
	}
	slices.Sort(out)
	return out, nil
}

// Close closes the current month's store.
func (m *MonthlyRollover) Close() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.current == nil {
		return nil
	}
	err := m.current.Close()
	m.current = nil
	return err
}

// CostLedger is an owner-only SQLite file of per-call cost rows, separate from the event log.
type CostLedger struct {
	db   *sql.DB
	path string
	mu   sync.Mutex
}

const costLedgerSchema = `CREATE TABLE IF NOT EXISTS cost_rows (
	id INTEGER PRIMARY KEY AUTOINCREMENT, session TEXT NOT NULL, ts TEXT NOT NULL, provider TEXT NOT NULL, model TEXT NOT NULL,
	input_tokens INTEGER NOT NULL, output_tokens INTEGER NOT NULL, cache_tokens INTEGER NOT NULL, usd REAL NOT NULL);
CREATE INDEX IF NOT EXISTS idx_cost_session_ts ON cost_rows (session, ts);
CREATE INDEX IF NOT EXISTS idx_cost_provider ON cost_rows (provider);`

// OpenCostLedger opens or creates the owner-only cost ledger at path.
func OpenCostLedger(path string) (*CostLedger, error) {
	db, err := openOwnerDB(path, "_journal=WAL&_busy_timeout=5000")
	if err != nil {
		return nil, err
	}
	if _, err := db.Exec(costLedgerSchema); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("cost ledger schema: %w", err)
	}
	return &CostLedger{db: db, path: path}, nil
}

// Record inserts one cost row.
func (c *CostLedger) Record(ctx context.Context, session, provider, model string, inputT, outputT, cacheT int, usd float64) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	_, err := c.db.ExecContext(ctx, `INSERT INTO cost_rows(session, ts, provider, model, input_tokens, output_tokens, cache_tokens, usd) VALUES(?, ?, ?, ?, ?, ?, ?, ?)`,
		session, tsFormat(time.Now()), provider, model, inputT, outputT, cacheT, usd)
	return err
}

// CostByProvider returns USD totals grouped by provider since `since`.
func (c *CostLedger) CostByProvider(ctx context.Context, since time.Time) (map[string]float64, error) {
	return c.groupedUSD(ctx, since, `SELECT provider, SUM(usd) FROM cost_rows WHERE ts >= ? GROUP BY provider`)
}

// CostBySession returns USD totals grouped by session since `since`.
func (c *CostLedger) CostBySession(ctx context.Context, since time.Time) (map[string]float64, error) {
	return c.groupedUSD(ctx, since, `SELECT session, SUM(usd) FROM cost_rows WHERE ts >= ? GROUP BY session`)
}

func (c *CostLedger) groupedUSD(ctx context.Context, since time.Time, query string) (map[string]float64, error) {
	type row struct {
		k string
		v float64
	}
	rows, err := querySlice(ctx, c.db, query, func(r *sql.Rows) (row, error) { var x row; return x, r.Scan(&x.k, &x.v) }, tsFormat(since))
	if err != nil {
		return nil, err
	}
	out := make(map[string]float64, len(rows))
	for _, x := range rows {
		out[x.k] = x.v
	}
	return out, nil
}

// Close closes the ledger.
func (c *CostLedger) Close() error { return c.db.Close() }

// ErrLedgerClosed reports use of a closed ledger.
var ErrLedgerClosed = errors.New("sqlite: cost ledger closed")

// DefaultCostLedgerPath returns ~/.local/state/gofastr/harness/cost-ledger.db.
func DefaultCostLedgerPath() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".local", "state", "gofastr", "harness", "cost-ledger.db")
}
