package migrate

import (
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
	for name, x := range d.lk.indexes {
		x.cols = liveNames(d.dialect, renamedColumns(x.cols, d.renameNewByOld)...)
		d.lk.indexes[name] = x
	}
	for _, m := range freeNamesFirst(d.indexMoves(d.lk.indexes)) {
		old := m.idx
		old.Name, old.Unique = m.from, m.wasUnique
		change := SchemaChange{
			Summary: fmt.Sprintf("%s: rename index %s → %s", d.ent.GetName(), m.from, m.to),
			SQL:     dropIndexSQL(d.qtable, m.from) + ";\n" + createNewSQL(indexDDL(d.dialect, d.qtable, m.idx)),
			Down:    dropIndexSQL(d.qtable, m.to) + ";\n" + createNewSQL(indexDDL(d.dialect, d.qtable, old)),
		}
		from, to := liveNames(d.dialect, m.from)[0], liveNames(d.dialect, m.to)[0]
		x := d.lk.indexes[from]
		// A foreign key can hang on the index, and then Postgres refuses to
		// drop it.
		if d.dialect == DialectPostgres {
			change.SQL, change.Down = renameIndexSQL(d.qtable, m.from, m.to), renameIndexSQL(d.qtable, m.to, m.from)
		} else {
			x.unique = m.idx.Unique
		}
		d.changes = append(d.changes, change)
		delete(d.lk.indexes, from)
		d.lk.indexes[to] = x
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
func (d *entityDiff) indexMoves(live map[string]liveIndex) []indexMove {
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
		if x, ok := live[liveNames(d.dialect, from)[0]]; ok {
			moves = append(moves, indexMove{from: from, to: defaultIndexName(d.qtable, idx.Columns), idx: idx, wasUnique: x.unique})
		}
	}
	return slices.DeleteFunc(moves, func(m indexMove) bool { return kept[asciicase.Lower(m.from)] })
}
