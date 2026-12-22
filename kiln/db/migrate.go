package db

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"log"
	"sort"

	"github.com/DonaldMurillo/gofastr/core/query"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/core/textsafe"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
)

// Migrate adds the tables, columns and indexes registry declares and d lacks.
func Migrate(d *sql.DB, registry *framework.Registry) (err error) {
	defer recoverTo(&err)
	DeferDanglingRelations(registry)
	if err := framework.AutoMigrate(d, registry); err != nil {
		return err
	}
	for _, entity := range registry.All() {
		if err := alignColumns(d, entity); err != nil {
			return fmt.Errorf("align %s: %w", entity.GetName(), err)
		}
	}
	return nil
}

func recoverTo(err *error) {
	if r := recover(); r != nil {
		*err = fmt.Errorf("kiln/db: panicked: %s", textsafe.Recovered(r))
	}
}

// DeferDanglingRelations drops from registry each many-to-one relation whose target entity it lacks.
func DeferDanglingRelations(registry *framework.Registry) {
	known := make(map[string]bool)
	for _, e := range registry.All() {
		known[e.GetName()] = true
	}
	for _, e := range registry.All() {
		rels := e.Config.Relations
		kept := rels[:0]
		for _, r := range rels {
			if r.Type == framework.RelManyToOne && !known[r.Entity] {
				log.Printf("kiln/db: deferring relation %q on %q → unknown entity %q (target not added yet)",
					r.Name, e.GetName(), r.Entity)
				continue
			}
			kept = append(kept, r)
		}
		e.Config.Relations = kept
	}
}

func alignColumns(d *sql.DB, entity *framework.Entity) error {
	table, err := query.SafeIdent(entity.GetTable())
	if err != nil {
		return fmt.Errorf("align %s: %w", entity.GetName(), err)
	}
	existing, err := tableColumns(d, table)
	if err != nil {
		return err
	}
	var declared []string
	for _, f := range entity.GetFields() {
		if _, err := query.SafeIdent(f.Name); err != nil {
			return fmt.Errorf("align %s: %w", entity.GetName(), err)
		}
		if i := indexFold(declared, f.Name); i >= 0 {
			return fmt.Errorf("align %s: fields %s and %s name one column", entity.GetName(), declared[i], f.Name)
		}
		declared = append(declared, f.Name)
		if indexFold(existing, f.Name) >= 0 {
			continue
		}
		stmt := alterAddColumn(table, f)
		if _, err := d.Exec(stmt); err != nil {
			return fmt.Errorf("alter table %s add %s: %w", table, f.Name, err)
		}
	}
	return nil
}

func tableColumns(d *sql.DB, table string) ([]string, error) {
	if _, err := query.SafeIdent(table); err != nil {
		return nil, err
	}
	rows, err := d.Query(query.SQLitePragma("table_info", query.QuoteFolded(table)))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var cols []string
	for rows.Next() {
		var cid int
		var name, ctype string
		var notnull, pk int
		var dflt any
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			return nil, err
		}
		cols = append(cols, name)
	}
	return cols, rows.Err()
}

func alterAddColumn(table string, f schema.Field) string {
	col := query.QuoteFolded(f.Name) + " " + sqlType(f)
	if f.Default != nil {
		col += fmt.Sprintf(" DEFAULT %s", sqlDefault(f))
	}
	return fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s", query.QuoteFolded(table), col)
}

func sqlType(f schema.Field) string {
	switch f.Type {
	case schema.String:
		if n, ok := schema.VarcharWidth(f.Max); ok {
			return fmt.Sprintf("VARCHAR(%d)", n)
		}
		return "TEXT"
	case schema.Text:
		return "TEXT"
	case schema.Int:
		return "INTEGER"
	case schema.Float:
		return "REAL"
	case schema.Bool:
		return "BOOLEAN"
	case schema.Decimal:
		return schema.DecimalColumnType
	case schema.Enum, schema.UUID, schema.Relation, schema.Image, schema.File, schema.JSON:
		return "TEXT"
	case schema.Timestamp:
		return "DATETIME"
	case schema.Date:
		return "DATE"
	default:
		return "TEXT"
	}
}

func sqlDefault(f schema.Field) string {
	return migrate.SQLDefault(f, migrate.DialectSQLite)
}

type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

func dropTable(ctx context.Context, d execer, table string) error {
	t, err := query.SafeIdent(table)
	if err != nil {
		return fmt.Errorf("kiln/db: drop: %w", err)
	}
	if _, err := d.ExecContext(ctx, "DROP TABLE IF EXISTS "+query.QuoteFolded(t)); err != nil {
		return fmt.Errorf("kiln/db: drop %s: %w", table, err)
	}
	return nil
}

// DropAllTables removes every non-internal table from d.
func DropAllTables(d *sql.DB) error {
	ctx := context.Background()
	conn, err := d.Conn(ctx)
	if err != nil {
		return fmt.Errorf("kiln/db: drop: %w", err)
	}
	defer conn.Close()
	tables, err := listTables(ctx, conn)
	if err != nil {
		return err
	}
	var fk int
	if err := conn.QueryRowContext(ctx, `PRAGMA foreign_keys`).Scan(&fk); err != nil {
		return fmt.Errorf("kiln/db: read foreign_keys: %w", err)
	}
	if _, err := conn.ExecContext(ctx, `PRAGMA foreign_keys = OFF`); err != nil {
		return fmt.Errorf("kiln/db: foreign_keys off: %w", err)
	}
	dropErr := dropTables(ctx, conn, tables)
	if err := restorePragma(ctx, conn, "foreign_keys", fk); err != nil {
		_ = conn.Raw(func(any) error { return driver.ErrBadConn })
		return errors.Join(dropErr, err)
	}
	return dropErr
}

func listTables(ctx context.Context, conn *sql.Conn) ([]string, error) {
	rows, err := conn.QueryContext(ctx, `SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%'`)
	if err != nil {
		return nil, fmt.Errorf("kiln/db: list tables: %w", err)
	}
	defer rows.Close()
	var tables []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, fmt.Errorf("kiln/db: scan table name: %w", err)
		}
		tables = append(tables, name)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("kiln/db: list tables: %w", err)
	}
	sort.Strings(tables)
	return tables, nil
}

func restorePragma(ctx context.Context, conn *sql.Conn, name string, want int) error {
	if _, err := conn.ExecContext(ctx, fmt.Sprintf(`PRAGMA %s = %d`, name, want)); err != nil {
		return fmt.Errorf("kiln/db: restore %s: %w", name, err)
	}
	var got int
	if err := conn.QueryRowContext(ctx, `PRAGMA `+name).Scan(&got); err != nil {
		return fmt.Errorf("kiln/db: read %s: %w", name, err)
	}
	if got != want {
		return fmt.Errorf("kiln/db: %s is %d after restore, want %d", name, got, want)
	}
	return nil
}
