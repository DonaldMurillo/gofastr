package migrate

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/internal/asciicase"
)

// renamesApplied maps each column a rename hint renames (lower case) to its
// new name. A hint whose new name is already a column is left out, unless
// another hint moves that column away.
func renamesApplied(ent *entity.Entity, live map[string]string) map[string]string {
	out := map[string]string{}
	for _, oldName := range slices.Sorted(maps.Keys(ent.Config.Renames)) {
		if renameConcerns(ent, live, oldName) {
			out[strings.ToLower(oldName)] = ent.Config.Renames[oldName]
		}
	}
	for n := -1; n != len(out); {
		n = len(out)
		maps.DeleteFunc(out, func(_, newName string) bool {
			_, moves := out[strings.ToLower(newName)]
			return !moves && hasColumns(live, []string{newName})
		})
	}
	return out
}

// renameConcerns reports whether oldName is a live column and its hint gives
// it another, declared name.
func renameConcerns(ent *entity.Entity, live map[string]string, oldName string) bool {
	newName := ent.Config.Renames[oldName]
	_, declared := declaredField(ent, newName)
	return declared && !strings.EqualFold(oldName, newName) && hasColumns(live, []string{oldName})
}

// checkRenames refuses the hints one change set cannot carry out by running
// the renames in the order of their old names.
func checkRenames(ent *entity.Entity, live map[string]string) error {
	applied := renamesApplied(ent, live)
	cols := make(map[string]string, len(live))
	for c := range live {
		cols[strings.ToLower(c)] = c
	}
	for _, oldName := range slices.Sorted(maps.Keys(ent.Config.Renames)) {
		newName, low := ent.Config.Renames[oldName], strings.ToLower(oldName)
		_, keeps := declaredField(ent, oldName)
		_, moves := applied[low]
		if !renameConcerns(ent, live, oldName) || (keeps && !moves) {
			continue
		}
		if hasColumns(cols, []string{newName}) {
			return fmt.Errorf("cannot rename %s to %s: the table already has a column %s when this rename runs, and renames run in the order of their old names; "+
				"rename in more than one migration, or move the data by hand and remove the hint from Renames", oldName, newName, newName)
		}
		delete(cols, low)
		cols[strings.ToLower(newName)] = newName
	}
	for _, low := range slices.Sorted(maps.Keys(applied)) {
		if f, keeps := declaredField(ent, low); keeps && !hasColumns(cols, []string{low}) {
			return fmt.Errorf("cannot rename %s to %s while the entity still declares %s: one migration would mix up the old column and the new one; "+
				"take the new %s out, generate the rename, then declare it and generate again", f.Name, applied[low], f.Name, f.Name)
		}
	}
	return nil
}

// indexMove is a live index whose default name a column rename changed;
// wasUnique is what the database has, idx what the entity declares.
type indexMove struct {
	from, to  string
	idx       entity.Index
	wasUnique bool
}

// moveIndexes gives each live index named by default after a renamed column
// the name its declaration has now; RENAME COLUMN leaves the index name as it
// was. Generated files compare the recorded indexes instead.
func (d *entityDiff) moveIndexes() {
	if d.lk == nil {
		return
	}
	for _, m := range freeNamesFirst(d.indexMoves(d.lk.indexNames)) {
		old := m.idx
		old.Name, old.Unique = m.from, m.wasUnique
		change := SchemaChange{
			Summary: fmt.Sprintf("%s: rename index %s → %s", d.ent.GetName(), m.from, m.to),
			SQL:     dropIndexSQL(d.qtable, m.from) + ";\n" + createNewSQL(indexDDL(d.dialect, d.qtable, m.idx)),
			Down:    dropIndexSQL(d.qtable, m.to) + ";\n" + createNewSQL(indexDDL(d.dialect, d.qtable, old)),
		}
		// A foreign key can hang on the index, and then Postgres refuses to
		// drop it.
		if d.dialect == DialectPostgres && m.wasUnique == m.idx.Unique {
			change.SQL, change.Down = renameIndexSQL(d.qtable, m.from, m.to), renameIndexSQL(d.qtable, m.to, m.from)
		}
		d.changes = append(d.changes, change)
	}
}

// freeNamesFirst orders moves so that an index gives its name up before
// another one takes it.
func freeNamesFirst(moves []indexMove) []indexMove {
	var out []indexMove
	for len(moves) > 0 {
		i := slices.IndexFunc(moves, func(m indexMove) bool {
			return !slices.ContainsFunc(moves, func(o indexMove) bool { return asciicase.EqualFold(o.from, m.to) })
		})
		i = max(i, 0)
		out = append(out, moves[i])
		moves = slices.Delete(moves, i, i+1)
	}
	return out
}

// indexMoves lists the declared indexes that live holds under the name their
// columns gave them before the renames, unless a declared index a rename does
// not touch has that name.
func (d *entityDiff) indexMoves(live map[string]bool) []indexMove {
	oldNames := map[string]string{}
	for oldName, newName := range d.ent.Config.Renames {
		if _, ok := d.renameNewByOld[asciicase.Lower(oldName)]; ok {
			oldNames[asciicase.Lower(newName)] = oldName
		}
	}
	var moves []indexMove
	kept := map[string]bool{}
	for _, idx := range entityIndices(d.ent) {
		cols, renamed := slices.Clone(idx.Columns), false
		for i, c := range cols {
			if oldName, ok := oldNames[asciicase.Lower(c)]; ok {
				cols[i], renamed = oldName, true
			}
		}
		if idx.Name != "" || !renamed {
			kept[asciicase.Lower(parseIndexName(indexDDL(d.dialect, d.qtable, idx)))] = true
			continue
		}
		from := defaultIndexName(d.qtable, cols)
		if wasUnique, ok := live[asciicase.Lower(from)]; ok {
			moves = append(moves, indexMove{from: from, to: defaultIndexName(d.qtable, idx.Columns), idx: idx, wasUnique: wasUnique})
		}
	}
	return slices.DeleteFunc(moves, func(m indexMove) bool { return kept[asciicase.Lower(m.from)] })
}

// readIndexNames fills in keys' index names for the live tables whose
// entities have rename hints.
func readIndexNames(ctx context.Context, q queryer, ordered []*entity.Entity, live map[string]map[string]string, keys map[string]liveKey, dialect Dialect) error {
	for _, ent := range ordered {
		table := ent.GetTable()
		if ent.Config.Unmanaged || len(ent.Config.Renames) == 0 || len(live[table]) == 0 {
			continue
		}
		names, err := liveIndexNames(ctx, q, table, dialect)
		if err != nil {
			return err
		}
		k := keys[table]
		k.indexNames = names
		keys[table] = k
	}
	return nil
}

// liveIndexNames returns table's indexes by name, in lower case, and whether
// each is unique.
func liveIndexNames(ctx context.Context, q queryer, table string, dialect Dialect) (map[string]bool, error) {
	stmt, args := "", []any(nil)
	if dialect == DialectPostgres {
		stmt, args = pgTableRefs([]string{table})
		stmt = `SELECT ic.relname, i.indisunique FROM ` + stmt + `
			JOIN pg_namespace n ON n.nspname = coalesce(t.s, current_schema())
			JOIN pg_class c ON c.relnamespace = n.oid AND c.relname = t.n
			JOIN pg_index i ON i.indrelid = c.oid
			JOIN pg_class ic ON ic.oid = i.indexrelid`
	} else {
		schema, base := splitTable(table)
		if schema == "" {
			schema = defaultSchema(dialect)
		}
		stmt, args = `SELECT name, "unique" FROM pragma_index_list(?, ?)`, []any{base, schema}
	}
	rows, err := q.QueryContext(ctx, stmt, args...)
	if err != nil {
		return nil, fmt.Errorf("read the index names of %s: %w", table, err)
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var name string
		var unique bool
		if err := rows.Scan(&name, &unique); err != nil {
			return nil, err
		}
		out[asciicase.Lower(name)] = unique
	}
	return out, rows.Err()
}
