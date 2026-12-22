package migrate

import (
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
