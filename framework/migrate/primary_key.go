package migrate

import (
	"cmp"
	"context"
	"database/sql"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/core/query"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
)

// liveKey is a table's primary key columns in key order and, on Postgres,
// the constraint's name.
type liveKey struct {
	cols       []string
	constraint string
	// indexes is read only for a live diff.
	indexes map[string]liveIndex
}

func sameKey(a, b []string) bool { return slices.EqualFunc(a, b, strings.EqualFold) }

func keyHas(cols []string, col string) bool {
	return slices.ContainsFunc(cols, func(c string) bool { return strings.EqualFold(c, col) })
}

// defaultPKName is the name Postgres gives an unnamed primary-key
// constraint.
func defaultPKName(table string) string {
	t := strings.ToLower(tableBase(table))
	if len(t) > 58 {
		t = t[:58]
	}
	return t + "_pkey"
}

// readLiveKeysQ returns the primary key of each table that has one.
func readLiveKeysQ(ctx context.Context, q queryer, tables []string, dialect Dialect) (map[string]liveKey, error) {
	out := make(map[string]liveKey, len(tables))
	if len(tables) == 0 {
		return out, nil
	}
	if dialect == DialectPostgres {
		return readLiveKeysPostgres(ctx, q, tables)
	}
	for _, table := range tables {
		cols, err := readSQLiteKey(ctx, q, table)
		if err != nil {
			return nil, err
		}
		if len(cols) > 0 {
			out[table] = liveKey{cols: cols}
		}
	}
	return out, nil
}

func readSQLiteKey(ctx context.Context, q queryer, table string) ([]string, error) {
	pragma, err := sqlitePragma("table_info", table)
	if err != nil {
		return nil, err
	}
	type keyCol struct {
		name string
		pos  int
	}
	var cols []keyCol
	err = forEachRow(ctx, q, pragma, nil, func(rows *sql.Rows) error {
		var cid, notnull, pk int
		var name, typ string
		var dflt any
		if err := rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk); err != nil {
			return err
		}
		if pk > 0 {
			cols = append(cols, keyCol{name, pk})
		}
		return nil
	})
	if err != nil || len(cols) == 0 {
		return nil, err
	}
	slices.SortFunc(cols, func(a, b keyCol) int { return cmp.Compare(a.pos, b.pos) })
	out := make([]string, len(cols))
	for i, c := range cols {
		out[i] = c.name
	}
	return out, nil
}

func readLiveKeysPostgres(ctx context.Context, q queryer, tables []string) (map[string]liveKey, error) {
	refs, args := pgTableRefs(tables)
	stmt := fmt.Sprintf(`
		SELECT t.i, con.conname, a.attname
		FROM %s
		JOIN pg_namespace n ON n.nspname = coalesce(t.s, current_schema())
		JOIN pg_class c ON c.relnamespace = n.oid AND c.relname = t.n
		JOIN pg_constraint con ON con.conrelid = c.oid AND con.contype = 'p'
		CROSS JOIN LATERAL unnest(con.conkey) WITH ORDINALITY AS k(attnum, ord)
		JOIN pg_attribute a ON a.attrelid = con.conrelid AND a.attnum = k.attnum
		ORDER BY t.i, k.ord`, refs)
	out := make(map[string]liveKey, len(tables))
	err := forEachRow(ctx, q, stmt, args, func(rows *sql.Rows) error {
		var i int
		var constraint, col string
		if err := rows.Scan(&i, &constraint, &col); err != nil {
			return err
		}
		table := tables[i]
		k := out[table]
		k.constraint, k.cols = constraint, append(k.cols, col)
		out[table] = k
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("read primary keys: %w", err)
	}
	return out, nil
}

func existingEntityTables(ordered []*entity.Entity, liveByTable map[string]map[string]string) []string {
	var out []string
	for _, ent := range ordered {
		table := ent.GetTable()
		if !ent.Config.Unmanaged && len(liveByTable[table]) > 0 && !slices.Contains(out, table) {
			out = append(out, table)
		}
	}
	return out
}

func keyChangeSummary(from, to []string) string {
	return fmt.Sprintf("change primary key (%s) → (%s)", strings.Join(from, ", "), strings.Join(to, ", "))
}

func quoteKeyCols(cols []string) (string, error) {
	safe, err := query.SafeColumns(cols, "key column")
	if err != nil {
		return "", err
	}
	return strings.Join(ddlIdents(safe), ", "), nil
}

func dropNotNullStmts(ent *entity.Entity, tq string, cols, keep []string) (stmts []string, dropsUndeclared bool, err error) {
	for _, col := range cols {
		if keyHas(keep, col) {
			continue
		}
		f, ok := declaredField(ent, col)
		if !ok && !isFrameworkManagedColumn(strings.ToLower(col), ent) {
			dropsUndeclared = true
		}
		if ok && f.Required && f.AutoGenerate == schema.AutoNone {
			continue
		}
		qcol, err := query.SafeIdent(col)
		if err != nil {
			return nil, false, fmt.Errorf("invalid column name %q: %w", col, err)
		}
		stmts = append(stmts, fmt.Sprintf("ALTER TABLE %s ALTER COLUMN %s DROP NOT NULL", tq, ddlIdent(qcol)))
	}
	return stmts, dropsUndeclared, nil
}

// postgresKeyChange renders the Postgres DDL that moves a table from its
// live key to the declared one; a nil tables map skips detaching the
// foreign keys onto it.
func postgresKeyChange(ent *entity.Entity, all map[string]*entity.Entity, qtable string, lk liveKey, tables map[string]map[string]string, extraKeep []string) (SchemaChange, error) {
	newKey, tq := ent.KeyColumns(), ddlIdent(qtable)
	var up, readd []string
	var deferred []SchemaChange
	reversible := true
	if tables != nil && len(lk.cols) > 0 {
		in, err := incomingForeignKeys(ent, all, tables, extraKeep)
		if err != nil {
			return SchemaChange{}, err
		}
		if len(in.children) > 0 {
			up = append(up, detachForeignKeysSQL(qtable, in.children, in.keep))
			readd, deferred, reversible = in.readd, in.deferred, false
		}
	}
	if len(lk.cols) > 0 {
		//gofastr:allow(quoteident) lk.constraint was read from pg_constraint with its case kept
		up = append(up, fmt.Sprintf("ALTER TABLE %s DROP CONSTRAINT %s", tq, query.QuoteIdent(lk.constraint)))
	}
	dropOld, dropsUndec, err := dropNotNullStmts(ent, tq, lk.cols, newKey)
	if err != nil {
		return SchemaChange{}, err
	}
	reversible = reversible && !dropsUndec
	addUp, down, err := postgresKeyAddAndDown(ent, tq, lk.cols, newKey)
	if err != nil {
		return SchemaChange{}, err
	}
	up = append(append(up, dropOld...), addUp...)
	downSQL := ""
	if reversible {
		downSQL = strings.Join(down, ";\n")
	}
	return SchemaChange{
		Summary:      fmt.Sprintf("%s: %s (destructive: fails if rows repeat the new key)", ent.GetName(), keyChangeSummary(lk.cols, newKey)),
		SQL:          strings.Join(append(up, readd...), ";\n"),
		Down:         downSQL,
		Destructive:  true,
		irreversible: !reversible,
		deferredFKs:  deferred,
	}, nil
}

func postgresKeyAddAndDown(ent *entity.Entity, tq string, oldKey, newKey []string) (up, down []string, err error) {
	if len(newKey) > 0 {
		cols, err := quoteKeyCols(newKey)
		if err != nil {
			return nil, nil, err
		}
		dropNew, _, err := dropNotNullStmts(ent, tq, newKey, oldKey)
		if err != nil {
			return nil, nil, err
		}
		up = append(up, fmt.Sprintf("ALTER TABLE %s ADD PRIMARY KEY (%s)", tq, cols))
		down = append(append(down, fmt.Sprintf("ALTER TABLE %s DROP CONSTRAINT %s", tq, ddlIdent(defaultPKName(ent.GetTable())))), dropNew...)
	}
	if len(oldKey) > 0 {
		cols, err := quoteKeyCols(oldKey)
		if err != nil {
			return nil, nil, err
		}
		down = append(down, fmt.Sprintf("ALTER TABLE %s ADD PRIMARY KEY (%s)", tq, cols))
	}
	return up, down, nil
}

func declaredField(ent *entity.Entity, col string) (schema.Field, bool) {
	for _, f := range ent.GetFields() {
		if strings.EqualFold(f.Name, col) {
			return f, true
		}
	}
	return schema.Field{}, false
}

// convergeKey brings an existing table's primary key in line with the
// entity's at boot; pre is the key read before the advisory lock.
func convergeKey(ctx context.Context, exec execQueryer, ent *entity.Entity, all map[string]*entity.Entity, dialect Dialect, pre liveKey, deferred *[]SchemaChange) error {
	declared := ent.KeyColumns()
	if sameKey(uncutKey(ent, pre.cols, dialect), declared) {
		return nil
	}
	table := ent.GetTable()
	qtable, err := query.SafeIdent(table)
	if err != nil {
		return fmt.Errorf("invalid table name %q: %w", table, err)
	}
	keys, err := readLiveKeysQ(ctx, exec, []string{table}, dialect)
	if err != nil {
		return fmt.Errorf("re-read primary key of %s: %w", table, err)
	}
	cur := keys[table]
	cur.cols = uncutKey(ent, cur.cols, dialect)
	if sameKey(cur.cols, declared) {
		return nil
	}
	if err := checkKeyIsFree(ctx, exec, table, qtable, cur.cols, declared); err != nil {
		return err
	}
	change, err := bootKeyChange(ctx, exec, ent, all, dialect, qtable, cur)
	if err != nil {
		return err
	}
	if err := execUnderLegacyAlter(ctx, exec, dialect, change); err != nil {
		return err
	}
	if deferred != nil {
		*deferred = append(*deferred, change.deferredFKs...)
	} else if len(change.deferredFKs) > 0 {
		return fmt.Errorf("%s: %s needs running after the other tables converge, and this caller runs none", change.Summary, change.deferredFKs[0].Summary)
	}
	return nil
}

func checkKeyIsFree(ctx context.Context, exec execQueryer, table, qtable string, live, declared []string) error {
	rows, err := exec.QueryContext(ctx, fmt.Sprintf("SELECT 1 FROM %s LIMIT 1", ddlIdent(qtable)))
	if err != nil {
		return fmt.Errorf("count rows of %s: %w", table, err)
	}
	populated := rows.Next()
	err = rows.Err()
	rows.Close()
	if err != nil {
		return fmt.Errorf("count rows of %s: %w", table, err)
	}
	if !populated {
		return nil
	}
	const hint = "generate a migration with `gofastr migrate generate` and review it, or apply DiffSchema's changes with ApplySchemaDiffWithOptions and AllowDestructive"
	if len(live) == 0 {
		return fmt.Errorf("table %s has rows and no primary key, and the entity declares (%s): boot does not add a populated table's primary key; "+hint,
			table, strings.Join(declared, ", "))
	}
	return fmt.Errorf("table %s is keyed on (%s) but the entity declares (%s), and the table has rows: boot does not change a populated table's primary key; "+hint,
		table, strings.Join(live, ", "), strings.Join(declared, ", "))
}

func bootKeyChange(ctx context.Context, exec execQueryer, ent *entity.Entity, all map[string]*entity.Entity, dialect Dialect, qtable string, cur liveKey) (SchemaChange, error) {
	table := ent.GetTable()
	if dialect == DialectPostgres {
		referrers, err := tablesOnto(ent, all)
		if err != nil {
			return SchemaChange{}, err
		}
		tables := make(map[string]map[string]string, len(referrers))
		for _, t := range referrers {
			if tables[t], err = readEntityColumnsQ(ctx, exec, t, dialect); err != nil {
				return SchemaChange{}, fmt.Errorf("re-read columns for %s: %w", t, err)
			}
		}
		return postgresKeyChange(ent, all, qtable, cur, tables, nil)
	}
	stranded, err := sqliteStrandedReferrers(ctx, exec, ent, cur.cols)
	if err != nil {
		return SchemaChange{}, err
	}
	if len(stranded) > 0 {
		return SchemaChange{}, strandedReferrersError(table, cur.cols, ent.KeyColumns(), stranded, "boot rebuilds no table but the one whose key changes")
	}
	live, err := readEntityColumnsQ(ctx, exec, table, dialect)
	if err != nil {
		return SchemaChange{}, fmt.Errorf("re-read columns for %s: %w", table, err)
	}
	return sqliteRebuildChange(ent, all, dialect, live, nil, keyChangeSummary(cur.cols, ent.KeyColumns()), true)
}

func tablesOnto(ent *entity.Entity, all map[string]*entity.Entity) ([]string, error) {
	var out []string
	for _, name := range slices.Sorted(maps.Keys(all)) {
		other := all[name]
		if other.Config.Unmanaged {
			continue
		}
		fks, err := declaredForeignKeys(other, all)
		if err != nil {
			return nil, err
		}
		if slices.ContainsFunc(fks, func(fk declaredFK) bool { return sameTable(fk.target, ent) }) {
			out = append(out, other.GetTable())
		}
	}
	pivots, err := pivotTablesOnto(ent, all)
	return append(out, pivots...), err
}

func execUnderLegacyAlter(ctx context.Context, exec execQueryer, dialect Dialect, change SchemaChange) error {
	if dialect == DialectSQLite {
		if _, err := exec.ExecContext(ctx, "PRAGMA legacy_alter_table=ON"); err != nil {
			return fmt.Errorf("enable legacy_alter_table for the rebuild: %w", err)
		}
	}
	rerr := execRebuild(ctx, exec, change)
	if dialect == DialectSQLite {
		if _, err := exec.ExecContext(context.WithoutCancel(ctx), "PRAGMA legacy_alter_table=OFF"); err != nil && rerr == nil {
			return fmt.Errorf("restore legacy_alter_table after the rebuild: %w", err)
		}
	}
	if rerr != nil {
		return fmt.Errorf("%s: %w", change.Summary, rerr)
	}
	return nil
}

func uniqueColumnSets(ent *entity.Entity) [][]string {
	sets := [][]string{ent.KeyColumns()}
	for _, f := range ent.Config.Fields {
		if f.Unique {
			sets = append(sets, []string{f.Name})
		}
	}
	for _, idx := range ent.Config.Indices {
		if idx.Unique && idx.Expression == "" && len(idx.Columns) > 0 {
			sets = append(sets, idx.Columns)
		}
	}
	return sets
}

// strandsReference reports whether a foreign key onto refCols of a table
// keyed on oldKey stops resolving once the table is rebuilt from ent.
func strandsReference(ent *entity.Entity, oldKey, refCols []string) bool {
	if len(refCols) == 0 {
		return len(oldKey) != len(ent.KeyColumns())
	}
	return !slices.ContainsFunc(uniqueColumnSets(ent), func(set []string) bool { return sameColumnSet(set, refCols) })
}

func sqliteStrandedReferrers(ctx context.Context, exec execQueryer, ent *entity.Entity, oldKey []string) ([]string, error) {
	table := ent.GetTable()
	type fkRef struct {
		child string
		id    int
	}
	var order []fkRef
	refs := map[fkRef][]string{}
	stmt := `SELECT m.name, f.id, f."table", f."to"
		FROM sqlite_master m JOIN pragma_foreign_key_list(m.name) f
		WHERE m.type = 'table' AND lower(m.name) <> lower(?) AND lower(f."table") = lower(?)
		ORDER BY m.name, f.id, f.seq`
	err := forEachRow(ctx, exec, stmt, []any{table, table}, func(rows *sql.Rows) error {
		var k fkRef
		var ref string
		var to sql.NullString
		if err := rows.Scan(&k.child, &k.id, &ref, &to); err != nil {
			return err
		}
		if _, ok := refs[k]; !ok {
			order, refs[k] = append(order, k), nil
		}
		if to.Valid && to.String != "" {
			refs[k] = append(refs[k], to.String)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("read foreign keys onto %s: %w", table, err)
	}
	var out []string
	for _, k := range order {
		if strandsReference(ent, oldKey, refs[k]) && !slices.Contains(out, k.child) {
			out = append(out, k.child)
		}
	}
	return out, nil
}

func strandedReferrersError(table string, oldKey, newKey, stranded []string, why string) error {
	return fmt.Errorf("table %s is keyed on (%s) but the entity declares (%s), and %s reference the old key: "+
		"SQLite cannot repoint a foreign key in place, and %s, so those tables would fail every later write with \"foreign key mismatch\"; "+
		"apply DiffSchema's changes with ApplySchemaDiffWithOptions and AllowDestructive, which rebuilds the entity tables that reference it "+
		"(not a generated many_to_many pivot), or write the migration by hand",
		table, strings.Join(oldKey, ", "), strings.Join(newKey, ", "), strings.Join(stranded, ", "), why)
}
