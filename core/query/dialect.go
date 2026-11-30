package query

import (
	"context"
	"database/sql"
	"strings"
)

// ProbePostgres asks q for SELECT version() and reports whether the banner names PostgreSQL, or the query's error.
func ProbePostgres(ctx context.Context, q RowQueryer) (bool, error) {
	var v string
	if err := q.QueryRowContext(ctx, "SELECT version()").Scan(&v); err != nil {
		return false, err
	}
	return strings.Contains(strings.ToLower(v), "postgresql"), nil
}

// IsPostgres is one ProbePostgres call where any error reports false.
func IsPostgres(db *sql.DB) bool {
	pg, err := ProbePostgres(context.Background(), db)
	return err == nil && pg
}
