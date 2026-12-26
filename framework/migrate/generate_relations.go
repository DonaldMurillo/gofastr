package migrate

import (
	"cmp"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/core/query"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"sync"
)

// recordedKeys has an empty list for a table without foreign keys, and nothing
// for one whose CREATE TABLE an older snapshot lacks.
func recordedKeys(tableDDL map[string]string, all map[string]*entity.Entity, dialect Dialect) map[string][]liveFK {
	out := map[string][]liveFK{}
	for table, ddl := range tableDDL {
		_, defs, ok := recordedDefs(ddl)
		if !ok {
			continue
		}
		out[table] = []liveFK{}
		for _, def := range defs {
			if m := reForeignKeyDef().FindStringSubmatch(def); m != nil {
				ref := unquoteDDLIdent(m[2])
				schema, _ := splitTable(ref)
				schema = cmp.Or(schema, "public")
				out[table] = append(out[table], liveFK{
					cols: ddlColumns(m[1]), refTable: ref, refCols: ddlColumns(m[3]), onDelete: m[4],
					refSchema: schema, refCurrent: strings.EqualFold(schema, "public"),
				})
			}
		}
	}
	canonicalRefTables(out, all, dialect)
	return out
}

var reInlineKey = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`(?i)^(\S+) .*\bPRIMARY KEY\b`)
})

func (g *generation) recordedKey(table string) (key []string, listed bool) {
	if key, listed = lookupKeyCase(g.prev.PrimaryKeys, table); listed {
		return key, true
	}
	_, defs, _ := recordedDefs(lookupStringCase(g.prev.TableDDL, table))
	for _, def := range defs {
		if list, ok := strings.CutPrefix(def, "PRIMARY KEY ("); ok {
			return ddlColumns(strings.TrimSuffix(list, ")")), false
		}
		if m := reInlineKey().FindStringSubmatch(ddlWithoutLiterals(def)); m != nil {
			return ddlColumns(m[1]), false
		}
	}
	return nil, false
}

func ddlColumns(list string) []string { return strings.Split(unquoteDDLIdent(list), ", ") }

func (g *generation) readRelations() error {
	g.relations = map[*entity.Entity][]declaredFK{}
	for _, ent := range g.ordered {
		if ent.Config.Unmanaged || len(ent.GetFields()) == 0 {
			continue
		}
		fks, err := declaredForeignKeys(ent, g.all)
		if err != nil {
			return fmt.Errorf("generate %s: %w", ent.GetName(), err)
		}
		g.relations[ent] = fks
	}
	return nil
}

func (g *generation) readRecorded() {
	g.recorded = &fkDiffEnv{fks: recordedKeys(g.prev.TableDDL, g.all, g.dialect), tables: g.prev.Tables, keyChanged: map[string][]string{}}
	for _, ent := range g.existing() {
		if key, _ := g.recordedKey(ent.GetTable()); len(key) > 0 {
			g.recorded.noteKeyChange(ent, key)
		}
	}
}

func (g *generation) rekeyed(table string) bool {
	_, listed := g.recordedKey(table)
	return listed && g.keyDiffers(table)
}

func (g *generation) keyDiffers(table string) bool {
	for changed := range g.recorded.keyChanged {
		if tableKey(g.dialect, changed) == tableKey(g.dialect, table) {
			return true
		}
	}
	return false
}

func (g *generation) keyMoves(table string) bool {
	ent := entityForTable(g.all, table)
	return g.rekeyed(table) || ent != nil && slices.ContainsFunc(ent.KeyColumns(), func(col string) bool {
		return oldNames(g.renames(ent))[strings.ToLower(col)] != ""
	})
}

func (g *generation) existing() []*entity.Entity {
	return slices.DeleteFunc(slices.Clone(g.ordered), func(ent *entity.Entity) bool { return !g.exists(ent) })
}

func (g *generation) exists(ent *entity.Entity) bool {
	return !ent.Config.Unmanaged && len(ent.GetFields()) > 0 && len(lookupTableCols(g.prev.Tables, ent.GetTable())) > 0
}

func (g *generation) renames(ent *entity.Entity) map[string]string {
	return renamesApplied(ent, lookupTableCols(g.prev.Tables, ent.GetTable()))
}

func (g *generation) relationChanges(changes []SchemaChange) (drops, adds []SchemaChange, err error) {
	if g.dialect != DialectPostgres {
		return nil, nil, nil
	}
	hold := func(name, table string, declared []declaredFK, renames map[string]string) {
		out, in := g.heldKeys(name, table, declared, renames, changes)
		drops, adds = append(drops, out...), append(adds, in...)
	}
	for _, ent := range g.existing() {
		if lookupFKsCase(g.recorded.fks, ent.GetTable()) == nil {
			continue
		}
		declared := g.relations[ent]
		missing, stale := foreignKeyDifference(declared, liveForeignKeys(ent, g.all, g.recorded, declared, g.renames(ent), g.dialect))
		table := query.MustIdent(ent.GetTable())
		for _, l := range stale {
			drops = append(drops, g.dropRecordedKey(ent.GetName(), table, g.asRecorded(ent, l)))
		}
		for _, d := range missing {
			adds = append(adds, g.addDeclaredKey(ent.GetName(), table, d))
		}
		hold(ent.GetName(), table, declared, g.renames(ent))
	}
	for ent, rel := range generatedPivots(g.ordered, g.all) {
		spec, err := buildPivotSpec(ent, rel, g.all, g.dialect)
		if err != nil {
			return nil, nil, err
		}
		hold(rel.Through, spec.Safe, spec.fks, nil)
	}
	return append(drops, g.releasedKeys()...), adds, nil
}

func (g *generation) addDeclaredKey(name, table string, d declaredFK) SchemaChange {
	// The table can hold it: boot made it, or an older release left it behind.
	drop := dropForeignKeysOntoSQL(table, d)
	add, _ := addForeignKeySQL(table, "", d.clause(g.dialect))
	return SchemaChange{
		Summary: addForeignKeySummary(name, d) + " (fails if existing rows violate it)",
		SQL:     joinStatements([]string{drop, add}),
		Down:    drop,
	}
}

// heldKeys takes off the recorded foreign keys of table that stand in the
// way of changes, and puts back the declared ones, but for those onto a
// table whose key changes: that change adds them.
func (g *generation) heldKeys(name, table string, declared []declaredFK, renames map[string]string, changes []SchemaChange) (drops, adds []SchemaChange) {
	for _, l := range lookupFKsCase(g.recorded.fks, table) {
		rekeyed := g.rekeyed(l.refTable)
		if !rekeyed && !g.standsInTheWay(l, changes) {
			continue
		}
		drops = append(drops, g.dropRecordedKey(name, table, l.asDeclared()))
		now := g.recorded.renamedKey(l, g.all, renames)
		if i := slices.IndexFunc(declared, func(d declaredFK) bool { return sameForeignKey(now, d) }); i >= 0 && !rekeyed {
			adds = append(adds, g.addDeclaredKey(name, table, declared[i]))
		}
	}
	return drops, adds
}

func (g *generation) standsInTheWay(l liveFK, changes []SchemaChange) bool {
	parent := entityForTable(g.all, l.refTable)
	return parent != nil && (g.dropsUniqueUnder(changes, parent, l.refCols) ||
		retypesUnder(parent, g.all, lookupTableCols(g.prev.Tables, parent.GetTable()), l.refCols))
}

var reUniqueIndexOn = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`(?i)\bUNIQUE INDEX (?:IF NOT EXISTS )?\S+ ON (\S+) \(([^()]*)\)`)
})

func (g *generation) dropsUniqueUnder(changes []SchemaChange, ent *entity.Entity, cols []string) bool {
	renamed := renamedColumns(cols, g.renames(ent))
	return slices.ContainsFunc(changes, func(c SchemaChange) bool {
		m := reUniqueIndexOn().FindStringSubmatch(c.Down)
		if m == nil || tableKey(g.dialect, unquoteDDLIdent(m[1])) != tableKey(g.dialect, ent.GetTable()) {
			return false
		}
		on := splitKeyColumns(m[2])
		return sameColumnSet(on, cols) || sameColumnSet(on, renamed)
	})
}

// changesFirst reports whether the migration changes table before it drops
// the tables that go, so that their foreign keys onto it go first.
func (g *generation) changesFirst(table string) bool {
	if !g.declares(table) {
		return len(g.releasedIndexes(table)) > 0
	}
	indexes := func(snap SchemaSnapshot) []string {
		return slices.Compact(slices.Sorted(slices.Values(lookupIndicesCase(snap.Indices, table))))
	}
	return g.keyMoves(table) || lookupStringCase(g.prev.TableDDL, table) != lookupStringCase(g.next.TableDDL, table) ||
		!slices.Equal(indexes(g.prev), indexes(g.next))
}

func (g *generation) releasedKeys() []SchemaChange {
	var out []SchemaChange
	for _, table := range slices.Sorted(maps.Keys(g.recorded.fks)) {
		if g.declares(table) {
			continue
		}
		for _, l := range g.recorded.fks[table] {
			if g.changesFirst(l.refTable) {
				out = append(out, g.dropRecordedKey(table, table, g.asRecorded(nil, l)))
			}
		}
	}
	return out
}

func (g *generation) dropRecordedKey(name, table string, was declaredFK) SchemaChange {
	back, _ := addForeignKeySQL(table, "", was.clause(g.dialect))
	return SchemaChange{
		Summary: fmt.Sprintf("%s: drop foreign key %s", name, was.describe()),
		SQL:     dropForeignKeysOntoSQL(table, was),
		Down:    back,
	}
}

// asRecorded is l under the names its columns have before the renames; ent
// is nil for a table that goes.
func (g *generation) asRecorded(ent *entity.Entity, l liveFK) declaredFK {
	fk := l.asDeclared()
	if ent != nil {
		fk.cols = renamedColumns(l.cols, oldNames(g.renames(ent)))
	}
	if ref := entityForTable(g.all, l.refTable); ref != nil {
		fk.refCols = renamedColumns(l.refCols, oldNames(g.renames(ref)))
	}
	return fk
}

func (g *generation) rebuildKeys() map[string][]liveFK {
	fks := recordedKeys(g.prev.TableDDL, g.all, g.dialect)
	for _, ent := range g.existing() {
		recorded := lookupFKsCase(fks, ent.GetTable())
		compared := slices.DeleteFunc(slices.Clone(recorded), func(l liveFK) bool {
			return ownsColumn(ent, renamedColumns(l.cols, g.renames(ent)))
		})
		for i, l := range compared {
			if ref := entityForTable(g.all, l.refTable); ref != nil && g.keyDiffers(l.refTable) {
				compared[i].refCols = ref.KeyColumns()
			}
		}
		for _, d := range g.relations[ent] {
			if recorded == nil || g.comesWithColumn(ent, d) {
				compared = append(compared, liveFK{cols: d.cols, refTable: d.refTable, refCols: d.refCols, onDelete: string(d.onDelete)})
			}
		}
		fks[ent.GetTable()] = compared
	}
	return fks
}

// creationOrder has SQLite create the new tables that one leads to before it.
func (g *generation) creationOrder() []*entity.Entity {
	if g.dialect != DialectSQLite {
		return g.ordered
	}
	var out []*entity.Entity
	placed := map[*entity.Entity]bool{}
	var place func(ent *entity.Entity)
	place = func(ent *entity.Entity) {
		if placed[ent] {
			return
		}
		placed[ent] = true
		for _, fk := range g.relations[ent] {
			if !g.exists(fk.target) {
				place(fk.target)
			}
		}
		out = append(out, ent)
	}
	for _, ent := range slices.Concat(g.missingParents(), g.ordered) {
		place(ent)
	}
	return out
}

// missingParents is the new tables that a table made by hand references already.
func (g *generation) missingParents() []*entity.Entity {
	var out []*entity.Entity
	for _, ent := range g.existing() {
		for _, fk := range lookupFKsCase(g.recorded.fks, ent.GetTable()) {
			if to := entityForTable(g.all, fk.refTable); to != nil && !g.exists(to) {
				out = append(out, to)
			}
		}
	}
	return out
}

var reDefault = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`(?i)\bDEFAULT\b`)
})

func (g *generation) comesWithColumn(ent *entity.Entity, fk declaredFK) bool {
	if g.dialect != DialectSQLite || len(fk.cols) != 1 || !g.exists(ent) || hasColumns(lookupTableCols(g.prev.Tables, ent.GetTable()), fk.cols) {
		return false
	}
	f, ok := declaredField(ent, fk.cols[0])
	_, renamed := oldNames(g.renames(ent))[strings.ToLower(fk.cols[0])]
	return ok && !renamed && ColumnDefaultClause(f, g.dialect) == "" && !reDefault().MatchString(ddlWithoutLiterals(f.RawType))
}

func (g *generation) addReferences(ent *entity.Entity, changes []SchemaChange) {
	for _, d := range g.relations[ent] {
		if !g.comesWithColumn(ent, d) {
			continue
		}
		f, _ := declaredField(ent, d.cols[0])
		add := fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s ", ddlIdent(query.MustIdent(ent.GetTable())), ddlIdent(f.Name))
		_, references, _ := strings.Cut(d.clause(g.dialect), ") ")
		for i, c := range changes {
			if strings.HasPrefix(c.SQL, add) {
				changes[i].SQL += " " + references
			}
		}
	}
}

func (g *generation) checkPivots() error {
	for ent, rel := range generatedPivots(g.ordered, g.all) {
		spec, err := buildPivotSpec(ent, rel, g.all, g.dialect)
		if err != nil {
			return err
		}
		if err := g.checkPivot(spec); err != nil {
			return g.thenByHand(err, spec.Safe)
		}
	}
	return nil
}

func (g *generation) checkPivot(spec pivotSpec) error {
	if cols := lookupTableCols(g.prev.Tables, spec.Safe); len(cols) > 0 {
		if err := checkPivotColumns(spec, cols, g.dialect); err != nil {
			return err
		}
	}
	recorded := lookupFKsCase(g.recorded.fks, spec.Safe)
	if recorded == nil {
		return nil
	}
	for i, fk := range recorded {
		if ref := entityForTable(g.all, fk.refTable); ref != nil {
			recorded[i].refCols = renamedColumns(fk.refCols, g.renames(ref))
		}
	}
	g.recorded.beforeKeyChanges(spec)
	return spec.checkKeys(recorded, g.dialect)
}
