package migrate

import (
	"context"
	"database/sql"
	"fmt"

	coremig "github.com/DonaldMurillo/gofastr/core/migrate"
	"github.com/DonaldMurillo/gofastr/core/query"
)

// routineLedgerTable records each applied routine's Up checksum. It is
// reporting-only: it never gates an Up, and a routine that leaves the plan
// keeps its row and its database object.
const routineLedgerTable = "gofastr_routines"

// nowSQL is the dialect's clock function for a ledger timestamp DEFAULT.
func nowSQL(dialect Dialect) string { return pgOr(dialect, "NOW()", "CURRENT_TIMESTAMP") }

// placeholder is the dialect's i-th bind parameter.
func placeholder(dialect Dialect, i int) string {
	if dialect == coremig.DialectPostgres {
		return fmt.Sprintf("$%d", i)
	}
	return "?"
}

func quotedLedger(name string) string { return query.QuoteFolded(query.MustIdent(name)) }

func ensureRoutineLedger(ctx context.Context, exec execQueryer, dialect Dialect) error {
	ddl := fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s (
		name       TEXT NOT NULL PRIMARY KEY,
		checksum   TEXT NOT NULL,
		applied_at TIMESTAMP NOT NULL DEFAULT %s
	)`, quotedLedger(routineLedgerTable), nowSQL(dialect))
	_, err := exec.ExecContext(ctx, ddl)
	return err
}

func readRoutineLedger(ctx context.Context, exec execQueryer) (map[string]string, error) {
	out := map[string]string{}
	err := forEachRow(ctx, exec, "SELECT name, checksum FROM "+quotedLedger(routineLedgerTable), nil, func(rows *sql.Rows) error {
		var name, checksum string
		if err := rows.Scan(&name, &checksum); err != nil {
			return err
		}
		out[name] = checksum
		return nil
	})
	return out, err
}

func upsertRoutineLedger(ctx context.Context, exec execQueryer, dialect Dialect, name, checksum string) error {
	q := fmt.Sprintf(
		"INSERT INTO %s (name, checksum, applied_at) VALUES (%s, %s, %s) "+
			"ON CONFLICT (name) DO UPDATE SET checksum = EXCLUDED.checksum, applied_at = EXCLUDED.applied_at",
		quotedLedger(routineLedgerTable), placeholder(dialect, 1), placeholder(dialect, 2), nowSQL(dialect),
	)
	_, err := exec.ExecContext(ctx, q, name, checksum)
	return err
}
