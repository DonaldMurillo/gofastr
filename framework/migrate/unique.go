package migrate

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/core/query"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/internal/asciicase"
)

// uniqueColumns lists ent's field-level Unique columns; never nil.
func uniqueColumns(ent *entity.Entity) []string {
	out := []string{}
	for _, f := range ent.GetFields() {
		if f.Unique {
			out = append(out, f.Name)
		}
	}
	return out
}

// snapshotUniques is prev's unique columns per table, read from the
// recorded CREATE TABLE for a snapshot that predates the list.
func snapshotUniques(prev SchemaSnapshot) map[string][]string {
	out := maps.Clone(prev.UniqueColumns)
	if out == nil {
		out = map[string][]string{}
	}
	for table, ddl := range prev.TableDDL {
		if _, ok := lookupFold(out, table); !ok {
			if cols, ok := recordedUniqueColumns(ddl); ok {
				out[table] = cols
			}
		}
	}
	return out
}

func recordedUniqueColumns(ddl string) ([]string, bool) {
	defs, ok := recordedColumnDefs(ddl)
	if !ok {
		return nil, false
	}
	out := []string{}
	for _, def := range defs {
		if strings.Contains(" "+def.head+" ", " UNIQUE ") {
			out = append(out, def.name)
		}
	}
	return out, true
}

// uniqueIndexName names the unique index a field-level Unique column gets
// outside CREATE TABLE (entity.UniqueKeyName).
func uniqueIndexName(ent *entity.Entity, col string) (string, error) {
	name, err := query.SafeIdent(entity.UniqueKeyName(ent.GetTable(), col))
	if err != nil {
		return "", fmt.Errorf("invalid unique index name for %q: %w", col, err)
	}
	return name, nil
}

func (d *entityDiff) renameUniqueIndex(oldName, newName, qcol string) error {
	if f, _ := declaredField(d.ent, newName); !f.Unique || d.env == nil {
		return nil
	}
	if prev, known := lookupFold(d.env.uniques, d.ent.GetTable()); known && !keyHas(prev, oldName) {
		return nil
	}
	from, err := uniqueIndexName(d.ent, oldName)
	if err != nil {
		return err
	}
	to, err := uniqueIndexName(d.ent, newName)
	if err != nil {
		return err
	}
	move := func(a, b string) string {
		if d.dialect == DialectSQLite {
			return dropIndexSQL(d.qtable, a) + ";\n" + createNewUniqueIndexSQL(d.dialect, b, d.qtable, qcol)
		}
		return renameIndexSQL(d.qtable, a, b)
	}
	d.changes = append(d.changes, SchemaChange{
		Summary: fmt.Sprintf("%s: rename unique index %s → %s", d.ent.GetName(), from, to),
		SQL:     move(from, to),
		Down:    move(to, from),
	})
	return nil
}

func uniqueFlipChange(ent *entity.Entity, dialect Dialect, qtable string, f schema.Field, src string) (add, drop *SchemaChange, cleared bool, err error) {
	qcol, err := query.SafeIdent(f.Name)
	if err != nil {
		return nil, nil, false, fmt.Errorf("invalid column name %q: %w", f.Name, err)
	}
	if f.Unique {
		name, err := uniqueIndexName(ent, f.Name)
		if err != nil {
			return nil, nil, false, err
		}
		return &SchemaChange{
			Summary: fmt.Sprintf("%s: unique index %s", ent.GetName(), name),
			SQL:     createIndexSQL(dialect, true, name, qtable, ddlIdent(qcol)),
			Down:    dropIndexSQL(qtable, name),
		}, nil, false, nil
	}
	if dialect == DialectSQLite {
		return nil, nil, true, nil
	}
	name, err := uniqueIndexName(ent, src)
	if err != nil {
		return nil, nil, false, err
	}
	return nil, &SchemaChange{
		Summary: fmt.Sprintf("%s: drop unique on %s", ent.GetName(), f.Name),
		SQL:     dropUniqueConstraintSQL(qtable, src, f.Name) + ";\n" + dropIndexSQL(qtable, name),
		Down:    createIndexSQL(dialect, true, name, qtable, ddlIdent(qcol)),
	}, true, nil
}

// uniqueFlipChanges compares ent's unique columns with prevUnique for the
// columns live already holds; cleared names the columns no longer Unique.
func uniqueFlipChanges(ent *entity.Entity, dialect Dialect, qtable string, liveLower, renameOldByNew map[string]string, prevUnique []string) (adds, drops []SchemaChange, cleared []string, err error) {
	for _, f := range ent.GetFields() {
		src := cmp.Or(renameOldByNew[strings.ToLower(f.Name)], f.Name)
		if _, ok := liveLower[strings.ToLower(src)]; !ok || f.Unique == keyHas(prevUnique, src) {
			continue
		}
		add, drop, isCleared, err := uniqueFlipChange(ent, dialect, qtable, f, src)
		if err != nil {
			return nil, nil, nil, err
		}
		if add != nil {
			adds = append(adds, *add)
		}
		if drop != nil {
			drops = append(drops, *drop)
		}
		if isCleared {
			cleared = append(cleared, f.Name)
		}
	}
	return adds, drops, cleared, nil
}

func pgDropUniqueConstraintLoop(tableLit, colCond string) string {
	return fmt.Sprintf(`	FOR r IN SELECT con.conname FROM pg_constraint con
		JOIN pg_attribute a ON a.attrelid = con.conrelid AND a.attnum = con.conkey[1]
		WHERE con.conrelid = %[1]s::regclass AND con.contype = 'u' AND cardinality(con.conkey) = 1
			AND %[2]s
	LOOP
		EXECUTE format('ALTER TABLE %%s DROP CONSTRAINT %%I', %[1]s::regclass, r.conname);
	END LOOP;`, tableLit, colCond)
}

// dropUniqueConstraintSQL renders a Postgres block that drops each UNIQUE
// constraint on qtable covering oldCol or col alone, whatever its name.
func dropUniqueConstraintSQL(qtable, oldCol, col string) string {
	colCond := fmt.Sprintf("a.attname IN (%s, %s)", quoteSQLLiteral(pgIdentCut(asciicase.Lower(oldCol))), quoteSQLLiteral(pgIdentCut(asciicase.Lower(col))))
	return "DO $$\nDECLARE r record;\nBEGIN\n" + pgDropUniqueConstraintLoop(quoteSQLLiteral(qtable), colCond) + "\nEND $$"
}

func createNewUniqueIndexSQL(dialect Dialect, name, qtable, qcol string) string {
	return createNewSQL(createIndexSQL(dialect, true, name, qtable, ddlIdent(qcol)))
}

func createNewSQL(ddl string) string { return strings.Replace(ddl, " IF NOT EXISTS", "", 1) }

// ensureUniqueIndexes gives every Unique column of an existing table that
// no single-column unique index covers a unique index.
func ensureUniqueIndexes(ctx context.Context, q execQueryer, ent *entity.Entity, dialect Dialect) error {
	cols := uniqueColumns(ent)
	if len(cols) == 0 {
		return nil
	}
	qtable, err := query.SafeIdent(ent.GetTable())
	if err != nil {
		return fmt.Errorf("migrate %s: invalid table name %q: %w", ent.GetName(), ent.GetTable(), err)
	}
	live, err := readEntityColumnsQ(ctx, q, ent.GetTable(), dialect)
	if err != nil {
		return fmt.Errorf("read columns of %s: %w", ent.GetTable(), err)
	}
	present := make(map[string]bool, len(live))
	for c := range uncutLiveColumns(ent, live, dialect) {
		present[strings.ToLower(c)] = true
	}
	covered, err := liveUniqueColumns(ctx, q, qtable, dialect)
	if err != nil {
		return fmt.Errorf("read unique indexes of %s: %w", ent.GetTable(), err)
	}
	for _, c := range cols {
		if !present[strings.ToLower(c)] || holdsColumn(covered, c, dialect) {
			continue
		}
		qcol, err := query.SafeIdent(c)
		if err != nil {
			return fmt.Errorf("invalid column name %q: %w", c, err)
		}
		name, err := uniqueIndexName(ent, c)
		if err != nil {
			return err
		}
		if _, err := q.ExecContext(ctx, createNewUniqueIndexSQL(dialect, name, qtable, qcol)); err != nil {
			return fmt.Errorf("%s.%s is declared unique, and its unique index %s could not be created (do rows repeat a value, or does another table hold an index of that name? a unique index of another name on the column alone also counts): %w", ent.GetTable(), c, name, err)
		}
	}
	return nil
}

func liveUniqueColumns(ctx context.Context, q queryer, table string, dialect Dialect) (map[string]bool, error) {
	indexes, err := liveIndexes(ctx, q, []string{table}, dialect)
	return uniquesAlone(indexes[table]), err
}

// holdsColumn reports whether cols, read from the database in lower case and
// cut at 63 bytes on Postgres, holds col.
func holdsColumn(cols map[string]bool, col string, dialect Dialect) bool {
	low := strings.ToLower(col)
	return cols[low] || (dialect == DialectPostgres && cols[pgIdentCut(low)])
}

func hasCompositeUnique(ent *entity.Entity) bool {
	return slices.ContainsFunc(ent.Config.Indices, func(idx entity.Index) bool {
		return idx.Unique && idx.Expression == "" && len(idx.Columns) > 1
	})
}

func uniqueAlone(ent *entity.Entity) map[string]bool {
	alone := map[string]bool{}
	for _, c := range uniqueColumns(ent) {
		alone[strings.ToLower(c)] = true
	}
	if key := ent.KeyColumns(); len(key) == 1 {
		alone[strings.ToLower(key[0])] = true
	}
	for _, idx := range ent.Config.Indices {
		if idx.Unique && idx.Expression == "" && len(idx.Columns) == 1 {
			alone[strings.ToLower(idx.Columns[0])] = true
		}
	}
	return alone
}

// staleUniqueColumns returns the columns of ent's composite unique indexes
// that liveUnique holds unique alone while ent declares them unique alone
// nowhere.
func staleUniqueColumns(ent *entity.Entity, liveUnique map[string]bool, dialect Dialect) []string {
	alone := uniqueAlone(ent)
	var out []string
	for _, idx := range ent.Config.Indices {
		if !idx.Unique || idx.Expression != "" || len(idx.Columns) < 2 {
			continue
		}
		for _, c := range idx.Columns {
			low := strings.ToLower(c)
			if !alone[low] && holdsColumn(liveUnique, c, dialect) {
				alone[low] = true
				out = append(out, c)
			}
		}
	}
	return out
}

func refuseStaleUniques(ctx context.Context, q queryer, ent *entity.Entity, dialect Dialect) error {
	if !hasCompositeUnique(ent) {
		return nil
	}
	covered, err := liveUniqueColumns(ctx, q, ent.GetTable(), dialect)
	if err != nil {
		return fmt.Errorf("read unique indexes of %s: %w", ent.GetTable(), err)
	}
	stale := staleUniqueColumns(ent, covered, dialect)
	if len(stale) == 0 {
		return nil
	}
	cols := make([]string, len(stale))
	for i, c := range stale {
		cols[i] = ent.GetTable() + "." + c
	}
	return fmt.Errorf("%s is unique on its own in the database, but the entity declares it unique only within a composite unique index, "+
		"so a value one row holds is refused for every other owner or tenant: boot does not drop a unique constraint; "+
		"apply DiffSchema's changes with ApplySchemaDiffWithOptions (AllowDestructive on SQLite, where the table is rebuilt, and for an index you changed under its own name), "+
		"or drop it in a reviewed migration",
		strings.Join(cols, ", "))
}

// dropSingleColumnUniquesSQL renders a Postgres block that drops every
// UNIQUE constraint and non-partial unique index on qtable covering col
// alone, the primary key left.
func dropSingleColumnUniquesSQL(qtable, col string) string {
	tableLit, colLit := quoteSQLLiteral(qtable), quoteSQLLiteral(pgIdentCut(asciicase.Lower(col)))
	return fmt.Sprintf(`DO $$
DECLARE r record;
BEGIN
%s
	FOR r IN SELECT n.nspname, ic.relname FROM pg_index i
		JOIN pg_class ic ON ic.oid = i.indexrelid
		JOIN pg_namespace n ON n.oid = ic.relnamespace
		JOIN pg_attribute a ON a.attrelid = i.indrelid AND a.attnum = i.indkey[0]
		WHERE i.indrelid = %[2]s::regclass AND i.indisunique AND NOT i.indisprimary
			AND i.indnkeyatts = 1 AND i.indpred IS NULL AND i.indexprs IS NULL
			AND a.attname = %[3]s
			AND NOT EXISTS (SELECT 1 FROM pg_constraint c WHERE c.conindid = i.indexrelid)
	LOOP
		EXECUTE format('DROP INDEX %%I.%%I', r.nspname, r.relname);
	END LOOP;
END $$`, pgDropUniqueConstraintLoop(tableLit, "a.attname = "+colLit), tableLit, colLit)
}
