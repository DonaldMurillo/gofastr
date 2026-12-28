package needs

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"

	"github.com/DonaldMurillo/gofastr/framework/db"
)

var placeholder = regexp.MustCompile(`\$(\d+)|[A-Za-z_][\w$]*|'[^']*'|"[^"]*"|--[^\n]*|(?s:/\*.*?\*/|\$([A-Za-z_]\w*)?\$.*?\$([A-Za-z_]\w*)?\$)`)

func sortedKeys[V any](m map[string]V) []string { return slices.Sorted(maps.Keys(m)) }

func (c *checker) opens(stmt string) (columns, tables []string, err error) {
	tx, err := c.app.db.BeginTx(c.ctx, &sql.TxOptions{ReadOnly: c.postgres})
	if err != nil {
		return nil, nil, err
	}
	defer func() {
		if rerr := tx.Rollback(); rerr != nil && !errors.Is(rerr, sql.ErrTxDone) {
			err = errors.Join(err, rerr)
		}
	}()
	args, err := placeholderArgs(stmt)
	if err != nil {
		return nil, nil, err
	}
	if c.postgres {
		tables, err = postgresTables(c.ctx, tx, stmt)
	} else {
		tables, err = sqliteTables(c.ctx, tx, stmt, args)
	}
	if err != nil {
		return nil, nil, err
	}
	rows, err := tx.QueryContext(c.ctx, "SELECT * FROM ("+stmt+") AS q LIMIT 0", args...)
	if err != nil {
		return nil, nil, fmt.Errorf("not one SELECT: %w", err)
	}
	columns, err = rows.Columns()
	return columns, tables, errors.Join(err, rows.Close())
}

func placeholderArgs(stmt string) ([]any, error) {
	args := make([]any, 0, 4)
	for _, m := range placeholder.FindAllStringSubmatch(stmt, -1) {
		if m[1] == "" {
			continue
		}
		n, err := strconv.Atoi(m[1])
		if err != nil || n > 100 {
			return nil, fmt.Errorf("the placeholder %s is out of range", m[0])
		}
		for len(args) < n {
			args = append(args, nil)
		}
	}
	return args, nil
}

func postgresTables(ctx context.Context, tx *sql.Tx, stmt string) ([]string, error) {
	prepared, err := tx.PrepareContext(ctx, stmt)
	if err != nil {
		return nil, err
	}
	if err := prepared.Close(); err != nil {
		return nil, err
	}
	return names(ctx, tx, `SELECT DISTINCT c.oid::regclass::text FROM pg_locks l JOIN pg_class c ON c.oid = l.relation
		WHERE l.pid = pg_backend_pid() AND l.locktype = 'relation' AND c.relkind IN ('r', 'p', 'f', 'm')
		AND c.oid <> 'pg_class'::regclass ORDER BY 1`)
}

func sqliteTables(ctx context.Context, tx *sql.Tx, stmt string, args []any) ([]string, error) {
	pages, err := sqlitePages(ctx, tx, stmt, args)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	for _, page := range pages {
		found, err := names(ctx, tx, `SELECT tbl_name FROM sqlite_schema WHERE rootpage = $1`, page)
		if err != nil {
			return nil, err
		}
		if len(found) != 1 {
			return nil, errors.New("it opens a table the database does not name")
		}
		seen[found[0]] = true
	}
	return sortedKeys(seen), nil
}

func sqlitePages(ctx context.Context, tx *sql.Tx, stmt string, args []any) (pages []int, err error) {
	rows, err := tx.QueryContext(ctx, "EXPLAIN "+stmt, args...)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	for rows.Next() {
		var op string
		var page, schema int
		var skip any
		if err := rows.Scan(&skip, &op, &skip, &page, &schema, &skip, &skip, &skip); err != nil {
			return nil, err
		}
		switch op {
		case "OpenRead", "ReopenIdx":
			if schema != 0 {
				page = 0
			}
			pages = append(pages, page)
		case "OpenWrite", "VOpen":
			pages = append(pages, 0)
		}
	}
	return pages, rows.Err()
}

func names(ctx context.Context, exec db.Executor, stmt string, args ...any) (out []string, err error) {
	rows, err := exec.QueryContext(ctx, stmt, args...)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		out = append(out, name)
	}
	return out, rows.Err()
}
