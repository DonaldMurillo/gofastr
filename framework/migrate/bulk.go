package migrate

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/DonaldMurillo/gofastr/core/query"
)

func forEachRow(ctx context.Context, q queryer, stmt string, args []any, scan func(*sql.Rows) error) error {
	rows, err := q.QueryContext(ctx, stmt, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err := scan(rows); err != nil {
			return err
		}
	}
	return rows.Err()
}

// ReadLiveColumnsBulk reads the columns of several tables, one query on
// Postgres: table name as requested → column name → the type
// ReadLiveColumns reports. A table that does not exist is absent (Postgres)
// or empty (SQLite).
func ReadLiveColumnsBulk(ctx context.Context, db *sql.DB, tables []string, dialect Dialect) (map[string]map[string]string, error) {
	return readLiveColumnsBulkQ(ctx, db, tables, dialect)
}

func readLiveColumnsBulkQ(ctx context.Context, q queryer, tables []string, dialect Dialect) (map[string]map[string]string, error) {
	if len(tables) == 0 {
		return map[string]map[string]string{}, nil
	}
	if dialect == DialectPostgres {
		return readLiveColumnsBulkPostgres(ctx, q, tables)
	}
	result := make(map[string]map[string]string, len(tables))
	for _, table := range tables {
		cols, err := readLiveColumnsSQLiteQ(ctx, q, table)
		if err != nil {
			return nil, fmt.Errorf("bulk read %s: %w", table, err)
		}
		result[table] = cols
	}
	return result, nil
}

func readLiveColumnsBulkPostgres(ctx context.Context, q queryer, tables []string) (map[string]map[string]string, error) {
	refs, args := pgTableRefs(tables)
	stmt := fmt.Sprintf(`
		SELECT t.i, c.column_name, %s
		FROM %s
		JOIN information_schema.columns c
			ON c.table_schema = coalesce(t.s, current_schema()) AND c.table_name = t.n
		WHERE c.column_name = lower(c.column_name)
		ORDER BY t.i, c.ordinal_position`, pgColumnType("c."), refs)
	result := make(map[string]map[string]string, len(tables))
	err := forEachRow(ctx, q, stmt, args, func(rows *sql.Rows) error {
		var i int
		var colName, colType string
		if err := rows.Scan(&i, &colName, &colType); err != nil {
			return err
		}
		table := tables[i]
		if result[table] == nil {
			result[table] = map[string]string{}
		}
		result[table][colName] = colType
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("bulk column read: %w", err)
	}
	return result, nil
}

// TableExistsBulk reports which of tables exist, keyed by the name as
// requested; a missing table maps to false or is absent.
func TableExistsBulk(ctx context.Context, db *sql.DB, tables []string, dialect Dialect) (map[string]bool, error) {
	if len(tables) == 0 {
		return map[string]bool{}, nil
	}
	existing := make(map[string]bool, len(tables))
	if dialect == DialectPostgres {
		refs, args := pgTableRefs(tables)
		stmt := fmt.Sprintf(`SELECT t.i FROM %s JOIN pg_tables p ON p.schemaname = coalesce(t.s, current_schema()) AND p.tablename = t.n`, refs)
		err := forEachRow(ctx, db, stmt, args, func(rows *sql.Rows) error {
			var i int
			if err := rows.Scan(&i); err != nil {
				return err
			}
			existing[tables[i]] = true
			return nil
		})
		return existing, err
	}
	for _, t := range tables {
		if _, err := query.SafeIdent(t); err != nil {
			return nil, err
		}
		var count int
		if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+sqliteMaster(t)+" WHERE type='table' AND name = ? COLLATE NOCASE", tableBase(t)).Scan(&count); err != nil {
			return nil, err
		}
		existing[t] = count > 0
	}
	return existing, nil
}

func pgColumnType(p string) string {
	return fmt.Sprintf("CASE WHEN %[1]scharacter_maximum_length IS NULL THEN %[1]sdata_type "+
		"ELSE %[1]sdata_type || '(' || %[1]scharacter_maximum_length || ')' END", p)
}
