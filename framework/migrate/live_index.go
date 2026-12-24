package migrate

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/internal/asciicase"
)

// liveIndex is an index as the database holds it. constraint says a UNIQUE
// constraint owns it, and cols has "" in the place of an expression.
type liveIndex struct {
	unique, partial, constraint bool
	cols                        []string
}

func (x liveIndex) hasExpression() bool { return slices.Contains(x.cols, "") }

// liveIndexes returns each table's indexes by name. An invalid Postgres index
// counts as not unique.
func liveIndexes(ctx context.Context, q queryer, tables []string, dialect Dialect) (map[string]map[string]liveIndex, error) {
	tables = slices.Compact(slices.Sorted(slices.Values(tables)))
	out := make(map[string]map[string]liveIndex, len(tables))
	if len(tables) == 0 {
		return out, nil
	}
	if dialect == DialectPostgres {
		refs, args := pgTableRefs(tables)
		return out, readIndexRows(ctx, q, tables, out, `
			SELECT t.i, ic.relname, i.indisunique AND i.indisvalid, i.indpred IS NOT NULL,
				EXISTS (SELECT 1 FROM pg_constraint con WHERE con.conindid = i.indexrelid AND con.contype = 'u'), a.attname
			FROM `+refs+`
			JOIN pg_namespace n ON n.nspname = coalesce(t.s, current_schema())
			JOIN pg_class c ON c.relnamespace = n.oid AND c.relname = t.n
			JOIN pg_index i ON i.indrelid = c.oid
			JOIN pg_class ic ON ic.oid = i.indexrelid
			CROSS JOIN LATERAL unnest(i.indkey) WITH ORDINALITY AS k(attnum, ord)
			LEFT JOIN pg_attribute a ON a.attrelid = c.oid AND a.attnum = k.attnum
			WHERE k.ord <= i.indnkeyatts
			ORDER BY t.i, ic.relname, k.ord`, args)
	}
	for i, table := range tables {
		schema, base := splitTable(asciicase.Lower(table))
		if schema == "" {
			schema = defaultSchema(dialect)
		}
		err := readIndexRows(ctx, q, tables, out, `
			SELECT ?, lower(l.name), l."unique", l.partial, 0, lower(c.name)
			FROM pragma_index_list(?, ?) l JOIN pragma_index_info(l.name, ?) c
			ORDER BY l.seq, c.seqno`, []any{i, base, schema, schema})
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

func readIndexRows(ctx context.Context, q queryer, tables []string, out map[string]map[string]liveIndex, stmt string, args []any) error {
	rows, err := q.QueryContext(ctx, stmt, args...)
	if err != nil {
		return fmt.Errorf("read indexes: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var i int
		var name string
		var row liveIndex
		var col sql.NullString
		if err := rows.Scan(&i, &name, &row.unique, &row.partial, &row.constraint, &col); err != nil {
			return fmt.Errorf("read indexes: %w", err)
		}
		held := out[tables[i]]
		if held == nil {
			held = map[string]liveIndex{}
			out[tables[i]] = held
		}
		row.cols = append(held[name].cols, col.String)
		held[name] = row
	}
	return rows.Err()
}

func liveNames(dialect Dialect, names ...string) []string {
	out := make([]string, len(names))
	for i, n := range names {
		if out[i] = asciicase.Lower(n); dialect == DialectPostgres {
			out[i] = pgIdentCut(out[i])
		}
	}
	return out
}

func declaredIndexName(dialect Dialect, table string, idx entity.Index) string {
	return liveNames(dialect, parseIndexName(indexDDL(dialect, table, idx)))[0]
}

func uniquesAlone(indexes map[string]liveIndex) map[string]bool {
	out := map[string]bool{}
	for _, x := range indexes {
		if x.unique && !x.partial && len(x.cols) == 1 && x.cols[0] != "" {
			out[x.cols[0]] = true
		}
	}
	return out
}

func (x liveIndex) differs(dialect Dialect, idx entity.Index) bool {
	if x.partial && (x.unique || !idx.Unique) {
		return false
	}
	return x.unique != idx.Unique || (idx.Expression == "" && !slices.Equal(x.cols, liveNames(dialect, idx.Columns...)))
}

// keptIndexes is live without the indexes replaceIndexes gives ent.
func keptIndexes(ent *entity.Entity, live map[string]liveIndex, dialect Dialect) map[string]liveIndex {
	kept := maps.Clone(live)
	for _, idx := range entityIndices(ent) {
		if name := declaredIndexName(dialect, ent.GetTable(), idx); kept[name].differs(dialect, idx) {
			delete(kept, name)
		}
	}
	return kept
}

func (x liveIndex) enforces(dialect Dialect, idx entity.Index) bool {
	return x.unique && (x.partial || x.hasExpression() || idx.Expression != "" || sameColumnSet(x.cols, liveNames(dialect, idx.Columns...)))
}

// givenUpBy reports whether idx in x's place lets rows repeat that x refuses:
// a unique index on some of x's columns refuses at least as much as x.
func (x liveIndex) givenUpBy(dialect Dialect, idx entity.Index) bool {
	return x.unique && (!idx.Unique || slices.ContainsFunc(liveNames(dialect, idx.Columns...), func(c string) bool {
		return !slices.Contains(x.cols, c)
	}))
}

func declaration(idx entity.Index) string {
	if idx.Expression != "" {
		return uniqueness(idx.Unique) + "(" + idx.Expression + ")"
	}
	return uniqueness(idx.Unique) + "(" + strings.Join(idx.Columns, ", ") + ")"
}

func (x liveIndex) String() string {
	cols := slices.Clone(x.cols)
	for i, c := range cols {
		if c == "" {
			cols[i] = "an expression"
		}
	}
	return uniqueness(x.unique) + "(" + strings.Join(cols, ", ") + ")"
}

func uniqueness(unique bool) string {
	if unique {
		return "unique "
	}
	return ""
}

func (d *entityDiff) replaceIndexes() error {
	if len(d.rebuildReasons()) == 0 {
		d.replaceIndexesOver("")
	}
	return nil
}

// replaceIndexesOver replaces the changed indexes that hold the live column
// col, or all of them when col is empty. Postgres drops an index with its
// column, so there each one goes before the column does, and a rollback puts
// the column back before the index.
func (d *entityDiff) replaceIndexesOver(col string) {
	if d.lk == nil {
		return
	}
	for _, idx := range entityIndices(d.ent) {
		live, ok := d.lk.indexes[declaredIndexName(d.dialect, d.qtable, idx)]
		if !ok || !live.differs(d.dialect, idx) || (col != "" && !slices.Contains(live.cols, col)) {
			continue
		}
		ddl := indexDDL(d.dialect, d.qtable, idx)
		name := parseIndexName(ddl)
		drop := dropIndexSQL(d.qtable, name)
		change := SchemaChange{
			Summary:     fmt.Sprintf("%s: replace index %s %s with %s", d.ent.GetName(), name, live, declaration(idx)),
			Destructive: live.givenUpBy(d.dialect, idx),
		}
		if !live.partial && !live.hasExpression() {
			back := indexDDL(d.dialect, d.qtable, entity.Index{Name: name, Columns: live.cols, Unique: live.unique})
			change.Down = swapIndexSQL(d.dialect, d.qtable, name, idx.Unique, drop, back)
		}
		if live.constraint {
			drop = fmt.Sprintf("ALTER TABLE %s DROP CONSTRAINT %s", ddlIdent(d.qtable), ddlIdent(name))
		}
		change.SQL = swapIndexSQL(d.dialect, d.qtable, name, live.unique, drop, ddl)
		d.changes = append(d.changes, change)
	}
}

// swapIndexSQL renders drop, of the index name, and then create. Postgres
// refuses to drop a unique index a foreign key depends on, so there the block
// takes those keys off and puts them back, which fails, and changes nothing,
// when no unique index is left for one.
func swapIndexSQL(dialect Dialect, qtable, name string, wasUnique bool, drop, create string) string {
	create = createNewSQL(create)
	if dialect != DialectPostgres || !wasUnique {
		return drop + ";\n" + create
	}
	return fmt.Sprintf(`DO $gofastr$
DECLARE r record; back text[] := '{}'; stmt text;
BEGIN
	FOR r IN SELECT con.conrelid::regclass AS child, con.conname, pg_get_constraintdef(con.oid) AS def
		FROM pg_constraint con WHERE con.contype = 'f' AND con.conindid = to_regclass(%s)
	LOOP
		back := array_append(back, format('ALTER TABLE %%s ADD CONSTRAINT %%I %%s', r.child, r.conname, r.def));
		EXECUTE format('ALTER TABLE %%s DROP CONSTRAINT %%I', r.child, r.conname);
	END LOOP;
	%s;
	%s;
	FOREACH stmt IN ARRAY back LOOP
		EXECUTE stmt;
	END LOOP;
END $gofastr$`, quoteSQLLiteral(indexInSchemaOf(qtable, name)), drop, create)
}

func uniqueIndices(ent *entity.Entity) []entity.Index {
	return slices.DeleteFunc(entityIndices(ent), func(idx entity.Index) bool { return !idx.Unique })
}

func warnUniquesNotInForce(ctx context.Context, db *sql.DB, ordered []*entity.Entity, dialect Dialect) {
	declared := map[string][]entity.Index{}
	for _, ent := range ordered {
		if idx := uniqueIndices(ent); !ent.Config.Unmanaged && len(ent.GetFields()) > 0 && len(idx) > 0 {
			declared[ent.GetTable()] = append(declared[ent.GetTable()], idx...)
		}
	}
	tables := slices.Sorted(maps.Keys(declared))
	live, err := liveIndexes(ctx, db, tables, dialect)
	if err != nil {
		slog.Warn("migrate: could not check the declared unique indexes against the database", "err", err)
		return
	}
	warned := map[string]bool{}
	for _, table := range tables {
		for _, idx := range declared[table] {
			name := declaredIndexName(dialect, table, idx)
			x, ok := live[table][name]
			key := indexKey(dialect, table, name)
			if warned[key] || (ok && x.enforces(dialect, idx)) {
				continue
			}
			warned[key] = true
			warnNotInForce(table, name, idx, x, ok)
		}
	}
}

func warnNotInForce(table, name string, idx entity.Index, x liveIndex, exists bool) {
	holds, fix := x.String(), "apply DiffSchema's changes with ApplySchemaDiff, or drop the index and create it again in a migration"
	if !exists {
		holds, fix = "no such index on the table", "another table or object has the name: give the index its own Name"
	}
	slog.Warn("migrate: a declared unique index is not in force: boot creates what is missing and never drops an index",
		"table", table, "index", name, "declared", declaration(idx), "database", holds, "fix", fix)
}
