package query

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/dsnredact"
)

// ProbePostgres asks q for SELECT version() and reports whether the banner names PostgreSQL, or the query's error.
func ProbePostgres(ctx context.Context, q RowQueryer) (bool, error) {
	var v string
	if err := q.QueryRowContext(ctx, "SELECT version()").Scan(&v); err != nil {
		return false, err
	}
	return strings.Contains(strings.ToLower(v), "postgresql"), nil
}

// ProbePostgresStrict probes a *sql.DB pool with retries on transient errors,
// reporting false without retrying on deterministic non-Postgres SQL errors
// ("no such function", "unknown function", "syntax error" outside quotes)
// and returning a DSN-redacted error if the database stays unreachable or ctx ends.
// It accepts *sql.DB (not *sql.Tx) so its per-attempt timeout cannot cancel and
// abort a caller-owned transaction; probe the pool before opening a transaction,
// or call one-shot ProbePostgres on an existing *sql.Tx or *sql.Conn.
func ProbePostgresStrict(ctx context.Context, db *sql.DB) (bool, error) {
	const attempts = 3
	var lastErr error
	for i := range attempts {
		probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		pg, err := ProbePostgres(probeCtx, db)
		cancel()
		if err := ctx.Err(); err != nil {
			return false, err
		}
		if err == nil {
			return pg, nil
		}
		lastErr = err
		if !isTransientProbeErr(err) {
			return false, nil
		}
		if i < attempts-1 {
			timer := time.NewTimer(time.Duration(i+1) * 100 * time.Millisecond)
			select {
			case <-ctx.Done():
				timer.Stop()
				return false, ctx.Err()
			case <-timer.C:
			}
		}
	}
	return false, fmt.Errorf("dialect probe failed after %d attempts: %w "+
		"(check the database connection / DATABASE_URL)", attempts, dsnredact.Error(lastErr))
}

func isTransientProbeErr(err error) bool {
	msg := stripQuoted(strings.ToLower(err.Error()))
	for _, deterministic := range []string{"no such function", "unknown function", "syntax error"} {
		if strings.Contains(msg, deterministic) {
			return false
		}
	}
	return true
}

func stripQuoted(msg string) string {
	var b strings.Builder
	inQuote := false
	for _, r := range msg {
		if r == '"' {
			inQuote = !inQuote
			continue
		}
		if !inQuote {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// IsPostgres is one ProbePostgres call where any error reports false.
func IsPostgres(db *sql.DB) bool {
	pg, err := ProbePostgres(context.Background(), db)
	return err == nil && pg
}
