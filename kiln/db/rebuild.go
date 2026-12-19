package db

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"strings"

	"github.com/DonaldMurillo/gofastr/core/query"
	"github.com/DonaldMurillo/gofastr/framework"
)

// ErrTableRestored marks a failed table change whose prior table and indexes were left intact.
var ErrTableRestored = errors.New("kiln/db: the table was put back as it was")

// DropColumns removes cols from table, falling back to RebuildTable when SQLite refuses DROP COLUMN.
func DropColumns(d *sql.DB, registry *framework.Registry, table string, cols []string) error {
	t, err := query.SafeIdent(table)
	if err != nil {
		return fmt.Errorf("kiln/db: drop columns: %w", err)
	}
	ctx := context.Background()
	live, err := orderedColumns(ctx, d, t)
	if err != nil {
		return err
	}
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("kiln/db: drop columns: %w", err)
	}
	defer tx.Rollback()
	for _, c := range cols {
		i := indexFold(live, c)
		if i < 0 {
			continue
		}
		if _, err := tx.ExecContext(ctx, "ALTER TABLE "+query.QuoteFolded(t)+" DROP COLUMN "+query.QuoteFolded(live[i])); err != nil {
			_ = tx.Rollback()
			return RebuildTable(d, registry, t)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("kiln/db: drop columns: %w", err)
	}
	return nil
}

// RebuildTable recreates table from registry, copying shared columns and restoring on failure.
func RebuildTable(d *sql.DB, registry *framework.Registry, table string) error {
	t, err := query.SafeIdent(table)
	if err != nil {
		return fmt.Errorf("kiln/db: rebuild: %w", err)
	}
	if strings.Contains(t, ".") {
		return fmt.Errorf("kiln/db: rebuild %s: a schema-qualified table is not rebuilt", t)
	}
	aside := "_kiln_rebuild_" + t
	ctx := context.Background()
	var indexes []string
	var moved bool
	err = onAlterConn(ctx, d, func(conn *sql.Conn) error {
		var setErr error
		indexes, moved, setErr = setAsideTable(ctx, conn, t, aside)
		return setErr
	})
	if err == nil {
		if err = Migrate(d, registry); err != nil {
			err = fmt.Errorf("kiln/db: rebuild %s: create: %w", t, err)
		}
	}
	if err == nil {
		err = onAlterConn(ctx, d, func(conn *sql.Conn) error { return copyAcross(ctx, conn, t, aside) })
	}
	if err == nil || !moved {
		return err
	}
	if perr := onAlterConn(ctx, d, func(conn *sql.Conn) error { return putBack(ctx, conn, t, aside, indexes) }); perr != nil {
		return errors.Join(err, perr)
	}
	return errors.Join(err, ErrTableRestored)
}

func setAsideTable(ctx context.Context, conn *sql.Conn, t, aside string) ([]string, bool, error) {
	names, sqls, err := explicitIndexes(ctx, conn, t)
	if err != nil {
		return nil, false, err
	}
	if _, err := conn.ExecContext(ctx, "ALTER TABLE "+query.QuoteFolded(t)+" RENAME TO "+query.QuoteFolded(aside)); err != nil {
		return sqls, false, fmt.Errorf("kiln/db: rebuild %s: set aside: %w", t, err)
	}
	for _, n := range names {
		if _, err := conn.ExecContext(ctx, "DROP INDEX "+query.QuoteFolded(n)); err != nil {
			return sqls, true, fmt.Errorf("kiln/db: rebuild %s: drop index %s: %w", t, n, err)
		}
	}
	return sqls, true, nil
}

func copyAcross(ctx context.Context, conn *sql.Conn, t, aside string) error {
	newCols, err := orderedColumns(ctx, conn, t)
	if err != nil {
		return err
	}
	oldCols, err := orderedColumns(ctx, conn, aside)
	if err != nil {
		return err
	}
	var shared []string
	for _, c := range newCols {
		if indexFold(oldCols, c) >= 0 {
			shared = append(shared, query.QuoteFolded(c))
		}
	}
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("kiln/db: rebuild %s: %w", t, err)
	}
	defer tx.Rollback()
	list := strings.Join(shared, ", ")
	if _, err := tx.ExecContext(ctx, "INSERT INTO "+query.QuoteFolded(t)+" ("+list+") SELECT "+list+" FROM "+query.QuoteFolded(aside)); err != nil {
		return fmt.Errorf("kiln/db: rebuild %s: copy rows: %w", t, err)
	}
	if _, err := tx.ExecContext(ctx, "DROP TABLE "+query.QuoteFolded(aside)); err != nil {
		return fmt.Errorf("kiln/db: rebuild %s: drop the old table: %w", t, err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("kiln/db: rebuild %s: %w", t, err)
	}
	return nil
}

func putBack(ctx context.Context, conn *sql.Conn, t, aside string, indexes []string) error {
	if _, err := conn.ExecContext(ctx, "DROP TABLE IF EXISTS "+query.QuoteFolded(t)); err != nil {
		return fmt.Errorf("kiln/db: put %s back: %w", t, err)
	}
	if _, err := conn.ExecContext(ctx, "ALTER TABLE "+query.QuoteFolded(aside)+" RENAME TO "+query.QuoteFolded(t)); err != nil {
		return fmt.Errorf("kiln/db: put %s back: %w", t, err)
	}
	for _, s := range indexes {
		if _, err := conn.ExecContext(ctx, s); err != nil {
			return fmt.Errorf("kiln/db: put %s back: index: %w", t, err)
		}
	}
	return nil
}

func explicitIndexes(ctx context.Context, conn *sql.Conn, t string) (names, sqls []string, err error) {
	rows, err := conn.QueryContext(ctx, `SELECT name, sql FROM sqlite_master WHERE type = 'index' AND lower(tbl_name) = lower(?) AND sql IS NOT NULL ORDER BY name`, t)
	if err != nil {
		return nil, nil, fmt.Errorf("kiln/db: list indexes of %s: %w", t, err)
	}
	defer rows.Close()
	for rows.Next() {
		var n, s string
		if err := rows.Scan(&n, &s); err != nil {
			return nil, nil, fmt.Errorf("kiln/db: list indexes of %s: %w", t, err)
		}
		names, sqls = append(names, n), append(sqls, s)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("kiln/db: list indexes of %s: %w", t, err)
	}
	return names, sqls, nil
}

type queryer interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

func orderedColumns(ctx context.Context, q queryer, t string) ([]string, error) {
	rows, err := q.QueryContext(ctx, `SELECT name FROM pragma_table_info(?) ORDER BY cid`, t)
	if err != nil {
		return nil, fmt.Errorf("kiln/db: columns of %s: %w", t, err)
	}
	defer rows.Close()
	var cols []string
	for rows.Next() {
		var c string
		if err := rows.Scan(&c); err != nil {
			return nil, fmt.Errorf("kiln/db: columns of %s: %w", t, err)
		}
		cols = append(cols, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("kiln/db: columns of %s: %w", t, err)
	}
	return cols, nil
}

func indexFold(cols []string, name string) int {
	for i, c := range cols {
		if strings.EqualFold(c, name) {
			return i
		}
	}
	return -1
}

var alterPragmas = []struct {
	name string
	set  int
}{{"foreign_keys", 0}, {"legacy_alter_table", 1}}

func onAlterConn(ctx context.Context, d *sql.DB, fn func(*sql.Conn) error) error {
	conn, err := d.Conn(ctx)
	if err != nil {
		return fmt.Errorf("kiln/db: rebuild: %w", err)
	}
	defer conn.Close()
	was := make([]int, len(alterPragmas))
	for i, p := range alterPragmas {
		if err := conn.QueryRowContext(ctx, "PRAGMA "+p.name).Scan(&was[i]); err != nil {
			return fmt.Errorf("kiln/db: read %s: %w", p.name, err)
		}
	}
	var fnErr error
	for _, p := range alterPragmas {
		if _, err := conn.ExecContext(ctx, fmt.Sprintf("PRAGMA %s = %d", p.name, p.set)); err != nil {
			fnErr = fmt.Errorf("kiln/db: set %s: %w", p.name, err)
			break
		}
	}
	if fnErr == nil {
		fnErr = fn(conn)
	}
	for i, p := range alterPragmas {
		if err := restorePragma(ctx, conn, p.name, was[i]); err != nil {
			_ = conn.Raw(func(any) error { return driver.ErrBadConn })
			return errors.Join(fnErr, err)
		}
	}
	return fnErr
}
