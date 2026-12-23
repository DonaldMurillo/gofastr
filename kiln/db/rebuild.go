package db

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/core/query"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
)

// ErrTableRestored marks a failed table change whose prior table and indexes were left intact.
var ErrTableRestored = errors.New("kiln/db: the table was put back as it was")

// DropColumns removes cols from table, falling back to RebuildTable when SQLite refuses DROP COLUMN.
func DropColumns(d *sql.DB, registry *framework.Registry, table string, cols []string) error {
	t, err := MainName(table)
	if err != nil {
		return fmt.Errorf("kiln/db: drop columns: %w", err)
	}
	ctx := context.Background()
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("kiln/db: drop columns: %w", err)
	}
	defer tx.Rollback()
	if err := dropInPlace(ctx, tx, t, cols); err != nil {
		_ = tx.Rollback()
		return RebuildTable(d, registry, t)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("kiln/db: drop columns: %w", err)
	}
	return nil
}

func dropInPlace(ctx context.Context, tx *sql.Tx, table string, cols []string) error {
	live, err := orderedColumns(ctx, tx, table)
	if err != nil {
		return err
	}
	for _, c := range cols {
		i := indexFold(live, c)
		if i < 0 {
			continue
		}
		if _, err := tx.ExecContext(ctx, "ALTER TABLE "+query.QuoteFolded(table)+" DROP COLUMN "+query.QuoteFolded(live[i])); err != nil {
			return fmt.Errorf("kiln/db: drop column %s.%s: %w", table, c, err)
		}
	}
	return nil
}

// RebuildTable recreates table from registry, copying shared columns and restoring on failure.
func RebuildTable(d *sql.DB, registry *framework.Registry, table string) error {
	return rebuildTables(d, registry, []tableMove{{from: table, to: table}}, nil)
}

type tableMove struct {
	from, to string
	loose    bool // a required column some row has no value for stays nullable
	moved    bool
	indexes  []string
}

func (m *tableMove) aside() string { return "_kiln_rebuild_" + m.from }

// MainName returns a table or index name without a leading "main.", or an error for a name SQLite's main schema cannot hold.
func MainName(name string) (string, error) {
	t, err := query.SafeIdent(name)
	if err != nil {
		return "", err
	}
	if schema, bare, ok := strings.Cut(t, "."); ok && strings.EqualFold(schema, "main") {
		t = bare
	}
	if strings.Contains(t, ".") {
		return "", fmt.Errorf("%s: a table outside the main schema is not rebuilt", t)
	}
	return t, nil
}

func (m *tableMove) resolve() (err error) {
	if m.from, err = MainName(m.from); err == nil {
		m.to, err = MainName(m.to)
	}
	return err
}

func rebuildTables(d *sql.DB, registry *framework.Registry, moves []tableMove, drops []string) error {
	ctx := context.Background()
	added, err := missingTables(ctx, d, registry)
	if err == nil {
		err = setTablesAside(ctx, d, moves)
	}
	if err == nil {
		err = createTables(ctx, d, registry, moves)
	}
	if err == nil {
		err = finishMoves(ctx, d, moves, drops)
	}
	if err == nil {
		return nil
	}
	if perr := putTablesBack(ctx, d, moves, added); perr != nil {
		return errors.Join(err, perr)
	}
	return errors.Join(err, ErrTableRestored)
}

// missingTables returns the tables registry declares and d lacks.
func missingTables(ctx context.Context, d *sql.DB, registry *framework.Registry) (missing []string, err error) {
	defer recoverTo(&err)
	rows, err := listTables(ctx, d)
	if err != nil {
		return nil, err
	}
	for table := range migrate.SnapshotFromRegistry(registry, migrate.DialectSQLite).Tables {
		t, err := MainName(table)
		if err != nil {
			return nil, fmt.Errorf("kiln/db: rebuild: %w", err)
		}
		if indexFold(rows, t) < 0 {
			missing = append(missing, t)
		}
	}
	return missing, nil
}

func createTables(ctx context.Context, d *sql.DB, registry *framework.Registry, moves []tableMove) error {
	for _, e := range registry.All() {
		declared := e.Config.Fields
		defer func() { e.Config.Fields = declared }()
		for _, m := range moves {
			if t, err := MainName(e.GetTable()); err != nil || !m.loose || !strings.EqualFold(m.to, t) {
				continue
			}
			loosened, err := m.loosen(ctx, d, e.Config.Fields)
			if err != nil {
				return err
			}
			e.Config.Fields = loosened
		}
	}
	if err := Migrate(d, registry); err != nil {
		return fmt.Errorf("kiln/db: create tables: %w", err)
	}
	return nil
}

func (m *tableMove) loosen(ctx context.Context, d *sql.DB, declared []schema.Field) ([]schema.Field, error) {
	cols, err := orderedColumns(ctx, d, m.aside())
	if err != nil {
		return nil, err
	}
	fields := slices.Clone(declared)
	for i, f := range fields {
		if !f.Required {
			continue
		}
		without := ""
		if indexFold(cols, f.Name) >= 0 {
			without = " WHERE " + query.QuoteFolded(f.Name) + " IS NULL"
		} else if f.Default != nil {
			continue
		}
		var lacks bool
		if err := d.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM "+query.QuoteFolded(m.aside())+without+")").Scan(&lacks); err != nil {
			return nil, fmt.Errorf("kiln/db: rebuild %s: read %s: %w", m.from, f.Name, err)
		}
		fields[i].Required = !lacks
	}
	return fields, nil
}

func setTablesAside(ctx context.Context, d *sql.DB, moves []tableMove) error {
	if len(moves) == 0 {
		return nil
	}
	for i := range moves {
		if err := moves[i].resolve(); err != nil {
			return fmt.Errorf("kiln/db: rebuild: %w", err)
		}
	}
	return onAlterConn(ctx, d, func(conn *sql.Conn) error {
		for i := range moves {
			if err := moves[i].setAside(ctx, conn); err != nil {
				return err
			}
		}
		return nil
	})
}

func (m *tableMove) setAside(ctx context.Context, conn *sql.Conn) error {
	names, sqls, err := explicitIndexes(ctx, conn, m.from)
	if err != nil {
		return err
	}
	if err := renameTable(ctx, conn, m.from, m.aside()); err != nil {
		return fmt.Errorf("kiln/db: rebuild %s: set aside: %w", m.from, err)
	}
	m.moved, m.indexes = true, sqls
	for _, n := range names {
		if _, err := conn.ExecContext(ctx, "DROP INDEX "+query.QuoteFolded(n)); err != nil {
			return fmt.Errorf("kiln/db: rebuild %s: drop index %s: %w", m.from, n, err)
		}
	}
	return nil
}

func finishMoves(ctx context.Context, d *sql.DB, moves []tableMove, drops []string) error {
	if len(moves) == 0 && len(drops) == 0 {
		return nil
	}
	return onAlterConn(ctx, d, func(conn *sql.Conn) error {
		tx, err := conn.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("kiln/db: rebuild: %w", err)
		}
		defer tx.Rollback()
		if err := moveRows(ctx, tx, moves, drops); err != nil {
			return err
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("kiln/db: rebuild: %w", err)
		}
		return nil
	})
}

func moveRows(ctx context.Context, tx *sql.Tx, moves []tableMove, drops []string) error {
	for i := range moves {
		if err := moves[i].copyAcross(ctx, tx); err != nil {
			return err
		}
	}
	return dropTables(ctx, tx, drops)
}

func (m *tableMove) copyAcross(ctx context.Context, tx *sql.Tx) error {
	newCols, err := orderedColumns(ctx, tx, m.to)
	if err != nil {
		return err
	}
	oldCols, err := orderedColumns(ctx, tx, m.aside())
	if err != nil {
		return err
	}
	var shared []string
	for _, c := range newCols {
		if indexFold(oldCols, c) >= 0 {
			shared = append(shared, query.QuoteFolded(c))
		}
	}
	list := strings.Join(shared, ", ")
	if _, err := tx.ExecContext(ctx, "INSERT INTO "+query.QuoteFolded(m.to)+" ("+list+") SELECT "+list+" FROM "+query.QuoteFolded(m.aside())); err != nil {
		return fmt.Errorf("kiln/db: rebuild %s: copy rows: %w", m.to, err)
	}
	if err := dropTable(ctx, tx, m.aside()); err != nil {
		return fmt.Errorf("kiln/db: rebuild %s: drop the old table: %w", m.to, err)
	}
	return nil
}

func putTablesBack(ctx context.Context, d *sql.DB, moves []tableMove, added []string) error {
	return onAlterConn(ctx, d, func(conn *sql.Conn) error {
		errs := []error{dropTables(ctx, conn, added)}
		for i := range moves {
			if err := moves[i].putBack(ctx, conn); err != nil {
				errs = append(errs, fmt.Errorf("kiln/db: put %s back: %w", moves[i].from, err))
			}
		}
		return errors.Join(errs...)
	})
}

func (m *tableMove) putBack(ctx context.Context, conn *sql.Conn) error {
	if !m.moved {
		return nil
	}
	if err := dropTable(ctx, conn, m.from); err != nil {
		return err
	}
	if err := renameTable(ctx, conn, m.aside(), m.from); err != nil {
		return err
	}
	for _, s := range m.indexes {
		if _, err := conn.ExecContext(ctx, s); err != nil {
			return fmt.Errorf("index: %w", err)
		}
	}
	return nil
}

func renameTable(ctx context.Context, conn *sql.Conn, from, to string) error {
	_, err := conn.ExecContext(ctx, "ALTER TABLE "+query.QuoteFolded(from)+" RENAME TO "+query.QuoteFolded(to))
	return err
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
