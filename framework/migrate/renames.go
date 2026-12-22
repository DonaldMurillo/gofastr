package migrate

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/framework/entity"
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

type indexMove struct {
	from string
	idx  entity.Index
}

// moveIndexes gives each live index named by default after a renamed column
// the name its declaration has now; RENAME COLUMN leaves the index name as it
// was. Generated files compare the recorded indexes instead.
func (d *entityDiff) moveIndexes() {
	if d.lk == nil {
		return
	}
	var names, drops, creates, undoDrops, undoCreates []string
	for _, m := range d.indexMoves(d.lk.indexNames) {
		to := defaultIndexName(d.qtable, m.idx.Columns)
		names = append(names, m.from+" → "+to)
		drops = append(drops, dropIndexSQL(d.qtable, m.from))
		creates = append(creates, createNewSQL(indexDDL(d.dialect, d.qtable, m.idx)))
		undoDrops = append(undoDrops, dropIndexSQL(d.qtable, to))
		m.idx.Name = m.from
		undoCreates = append(undoCreates, createNewSQL(indexDDL(d.dialect, d.qtable, m.idx)))
	}
	if len(names) == 0 {
		return
	}
	d.changes = append(d.changes, SchemaChange{
		Summary: fmt.Sprintf("%s: rename index %s", d.ent.GetName(), strings.Join(names, ", ")),
		SQL:     strings.Join(append(drops, creates...), ";\n"),
		Down:    strings.Join(append(undoDrops, undoCreates...), ";\n"),
	})
}

// indexMoves lists the declared indexes that live holds under the name their
// columns gave them before the renames, unless a declared index a rename does
// not touch has that name.
func (d *entityDiff) indexMoves(live map[string]bool) []indexMove {
	oldNames := map[string]string{}
	for oldName, newName := range d.ent.Config.Renames {
		if _, ok := d.renameNewByOld[strings.ToLower(oldName)]; ok {
			oldNames[strings.ToLower(newName)] = oldName
		}
	}
	var moves []indexMove
	kept := map[string]bool{}
	for _, idx := range entityIndices(d.ent) {
		cols, renamed := slices.Clone(idx.Columns), false
		for i, c := range cols {
			if oldName, ok := oldNames[strings.ToLower(c)]; ok {
				cols[i], renamed = oldName, true
			}
		}
		if idx.Name != "" || !renamed {
			kept[strings.ToLower(parseIndexName(indexDDL(d.dialect, d.qtable, idx)))] = true
			continue
		}
		if from := defaultIndexName(d.qtable, cols); live[strings.ToLower(from)] {
			moves = append(moves, indexMove{from: from, idx: idx})
		}
	}
	return slices.DeleteFunc(moves, func(m indexMove) bool { return kept[strings.ToLower(m.from)] })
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

// liveIndexNames returns the names, in lower case, of table's indexes.
func liveIndexNames(ctx context.Context, q queryer, table string, dialect Dialect) (map[string]bool, error) {
	stmt, args := "SELECT name FROM "+sqliteMaster(table)+" WHERE type = 'index' AND lower(tbl_name) = lower(?)", []any{tableBase(table)}
	if dialect == DialectPostgres {
		var refs string
		refs, args = pgTableRefs([]string{table})
		stmt = `SELECT p.indexname FROM ` + refs + `
			JOIN pg_indexes p ON p.schemaname = coalesce(t.s, current_schema()) AND p.tablename = t.n`
	}
	rows, err := q.QueryContext(ctx, stmt, args...)
	if err != nil {
		return nil, fmt.Errorf("read the index names of %s: %w", table, err)
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		out[strings.ToLower(name)] = true
	}
	return out, rows.Err()
}
