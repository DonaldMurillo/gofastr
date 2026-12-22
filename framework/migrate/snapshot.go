package migrate

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	coremig "github.com/DonaldMurillo/gofastr/core/migrate"
	"github.com/DonaldMurillo/gofastr/core/query"
	"github.com/DonaldMurillo/gofastr/framework/entity"

	"github.com/DonaldMurillo/gofastr/internal/asciicase"
)

// SchemaSnapshot is the committed schema state migrations have been
// generated up to.
type SchemaSnapshot struct {
	// Tables maps a table name to its column name → SQL type set.
	Tables map[string]map[string]string `json:"tables"`
	// TableDDL is each table's CREATE TABLE, the Down of a dropped table;
	// an older snapshot without it falls back to the column set.
	TableDDL map[string]string `json:"table_ddl,omitempty"`
	// Indices is each table's CREATE INDEX statements.
	Indices map[string][]string `json:"indices,omitempty"`
	// PrimaryKeys is each entity and generated pivot table's key columns in
	// key order; a table missing from it has an unknown key.
	PrimaryKeys map[string][]string `json:"primary_keys,omitempty"`
	// UniqueColumns is each entity table's field-level Unique columns; a
	// table missing from it is not compared.
	UniqueColumns map[string][]string `json:"unique_columns,omitempty"`
	// Views and Routines are the declared views and routines by name.
	Views    map[string]RoutineDef `json:"views,omitempty"`
	Routines map[string]RoutineDef `json:"routines,omitempty"`
}

// RoutineDef is the snapshot record of a view or routine.
type RoutineDef struct {
	// Up and Down are the recorded bodies.
	Up   string `json:"up"`
	Down string `json:"down"`
	// DependsOn is a view's declared sources.
	DependsOn []string `json:"depends_on,omitempty"`
	// Order is a routine's place in the plan, from 1; 0 is unrecorded.
	Order int `json:"order,omitempty"`
}

// SnapshotFromRegistry is the snapshot the registered entities describe
// for dialect.
func SnapshotFromRegistry(reg entity.Registry, dialect Dialect) SchemaSnapshot {
	return SnapshotFromPlan(Plan{Registry: reg}, dialect)
}

// SnapshotFromPlan is the snapshot a full Plan describes for dialect.
func SnapshotFromPlan(plan Plan, dialect Dialect) SchemaSnapshot {
	return snapshotFromPlan(plan, dialect, nil)
}

func snapshotFromPlan(plan Plan, dialect Dialect, prev *SchemaSnapshot) SchemaSnapshot {
	snap := SchemaSnapshot{Tables: map[string]map[string]string{}}
	if plan.Registry != nil {
		all := UnionEntities(plan.Registry)
		for _, ent := range all {
			if ent.Config.Unmanaged {
				continue
			}
			fields := ent.GetFields()
			if len(fields) == 0 && prev != nil {
				retainSnapshotTable(&snap, *prev, ent.GetTable())
				continue
			}
			cols := map[string]string{}
			for _, f := range fields {
				cols[f.Name] = columnSQLType(ent, f, all, dialect)
			}
			snap.Tables[ent.GetTable()] = cols
			if snap.PrimaryKeys == nil {
				snap.PrimaryKeys = map[string][]string{}
			}
			snap.PrimaryKeys[ent.GetTable()] = ent.KeyColumns()
			if snap.UniqueColumns == nil {
				snap.UniqueColumns = map[string][]string{}
			}
			snap.UniqueColumns[ent.GetTable()] = uniqueColumns(ent)
			if ddl, err := buildCreateTableSQL(ent, all, dialect); err == nil {
				if snap.TableDDL == nil {
					snap.TableDDL = map[string]string{}
				}
				snap.TableDDL[ent.GetTable()] = ddl
			}
			if safeTable, err := query.SafeIdent(ent.GetTable()); err == nil {
				var idxDDLs []string
				for _, idx := range entityIndices(ent) {
					idxDDLs = append(idxDDLs, indexDDL(dialect, safeTable, idx))
				}
				if len(idxDDLs) > 0 {
					if snap.Indices == nil {
						snap.Indices = map[string][]string{}
					}
					snap.Indices[ent.GetTable()] = idxDDLs
				}
			}
		}

		orderedPivots, err := topoSortEntities(all)
		if err != nil {
			names := make([]string, 0, len(all))
			for n := range all {
				names = append(names, n)
			}
			sort.Strings(names)
			orderedPivots = make([]*entity.Entity, 0, len(names))
			for _, n := range names {
				orderedPivots = append(orderedPivots, all[n])
			}
		}
		for ent, rel := range generatedPivots(orderedPivots, all) {
			spec, err := buildPivotSpec(ent, rel, all, dialect)
			if err != nil {
				continue
			}
			snap.Tables[spec.Safe] = spec.Cols
			if snap.PrimaryKeys == nil {
				snap.PrimaryKeys = map[string][]string{}
			}
			snap.PrimaryKeys[spec.Safe] = []string{rel.LocalKey, rel.ForeignKeyTarget}
			if snap.TableDDL == nil {
				snap.TableDDL = map[string]string{}
			}
			snap.TableDDL[spec.Safe] = spec.DDL
			if snap.Indices == nil {
				snap.Indices = map[string][]string{}
			}
			snap.Indices[spec.Safe] = []string{spec.IndexDDL}
		}
	}
	if len(plan.Views) > 0 {
		snap.Views = map[string]RoutineDef{}
		for _, v := range plan.Views {
			up, down := v.render(dialect)
			snap.Views[v.Name] = RoutineDef{Up: up, Down: down, DependsOn: slices.Clone(v.DependsOn)}
		}
	}
	if routines, _ := partitionRoutinesByDialect(plan.Routines, dialect); len(routines) > 0 {
		snap.Routines = map[string]RoutineDef{}
		for i, r := range routines {
			def := RoutineDef{Up: r.Up, Down: r.Down, Order: i + 1}
			if first, ok := snap.Routines[r.Name]; ok {
				def.Order = first.Order
			}
			snap.Routines[r.Name] = def
		}
	}
	return snap
}

func retainSnapshotTable(next *SchemaSnapshot, prev SchemaSnapshot, table string) {
	cols := lookupTableCols(prev.Tables, table)
	if len(cols) == 0 {
		return
	}
	next.Tables[table] = maps.Clone(cols)
	copySnapshotTableEntry(&next.TableDDL, prev.TableDDL, table, nil)
	copySnapshotTableEntry(&next.Indices, prev.Indices, table, slices.Clone[[]string])
	copySnapshotTableEntry(&next.PrimaryKeys, prev.PrimaryKeys, table, slices.Clone[[]string])
	copySnapshotTableEntry(&next.UniqueColumns, prev.UniqueColumns, table, slices.Clone[[]string])
}

func copySnapshotTableEntry[V any](next *map[string]V, prev map[string]V, table string, clone func(V) V) {
	entry, ok := prev[table]
	if !ok {
		for name, value := range prev {
			if strings.EqualFold(name, table) {
				entry, ok = value, true
				break
			}
		}
	}
	if !ok {
		return
	}
	if clone != nil {
		entry = clone(entry)
	}
	if *next == nil {
		*next = make(map[string]V)
	}
	(*next)[table] = entry
}

func recordDeferredNotNull(all map[string]*entity.Entity, next SchemaSnapshot, dialect Dialect, deferred map[string][]string) error {
	for table, cols := range deferred {
		ent := entityForTable(all, table)
		if ent == nil {
			continue
		}
		relaxed := *ent
		relaxed.Config.Fields = slices.Clone(ent.Config.Fields)
		for i := range relaxed.Config.Fields {
			if slices.Contains(cols, relaxed.Config.Fields[i].Name) {
				relaxed.Config.Fields[i].Required = false
			}
		}
		ddl, err := buildCreateTableSQL(&relaxed, all, dialect)
		if err != nil {
			return err
		}
		if next.TableDDL == nil {
			next.TableDDL = map[string]string{}
		}
		next.TableDDL[ent.GetTable()] = ddl
	}
	return nil
}

// GenerateMigration diffs the registered entities against prev and returns
// the up and down DDL for the delta and the snapshot to save; up is empty
// when nothing changed and down is empty when the delta has no inverse.
func GenerateMigration(reg entity.Registry, prev SchemaSnapshot, dialect Dialect) (up, down string, next SchemaSnapshot, err error) {
	return GeneratePlan(Plan{Registry: reg}, prev, dialect)
}

// GeneratePlan is GenerateMigration for a full Plan, views and routines
// included; routine bodies are compared verbatim. It errors on a delta it
// cannot write safely, such as a SQLite rebuild that foreign keys onto the
// table would break, or a removed routine with no recorded Down.
func GeneratePlan(plan Plan, prev SchemaSnapshot, dialect Dialect) (up, down string, next SchemaSnapshot, err error) {
	g, err := newPlanDiff(plan, prev, dialect)
	if err != nil {
		return "", "", SchemaSnapshot{}, err
	}
	changes, err := g.changes()
	if err != nil {
		return "", "", SchemaSnapshot{}, err
	}
	if err := recordDeferredNotNull(g.all, g.next, dialect, g.env.deferredNotNull); err != nil {
		return "", "", SchemaSnapshot{}, err
	}
	keepRefitted(g.prev, g.next)
	up, down = renderChanges(changes)
	return up, down, g.next, nil
}

type planDiff struct {
	plan     Plan
	prev     SchemaSnapshot
	next     SchemaSnapshot
	dialect  Dialect
	all      map[string]*entity.Entity
	ordered  []*entity.Entity
	declared map[string]bool
	owners   map[string]string
	env      *fkDiffEnv
}

func newPlanDiff(plan Plan, prev SchemaSnapshot, dialect Dialect) (*planDiff, error) {
	ordered, all, err := planEntities(plan.Registry)
	if err != nil {
		return nil, err
	}
	if err := checkIndexNames(ordered, all, defaultSchema(dialect)); err != nil {
		return nil, err
	}
	if err := checkGeneratedPivotDeclarations(ordered, all, dialect); err != nil {
		return nil, err
	}
	if plan.Views, err = mergeViews(plan.Views, dialect); err != nil {
		return nil, err
	}
	g := &planDiff{plan: plan, dialect: dialect, ordered: ordered, all: all, declared: map[string]bool{}}
	tables := declaredTableNames(g.all)
	for _, t := range tables {
		g.declared[tableKey(dialect, t)] = true
	}
	g.prev = respellTables(prev, tables, dialect)
	g.prev.Views = respellViews(prev.Views, plan.Views, dialect)
	g.env = &fkDiffEnv{deferred: newDeferredKeys(ordered, dialect), tables: g.prev.Tables, uniques: snapshotUniques(g.prev), tableDDL: g.prev.TableDDL}
	g.next = snapshotFromPlan(plan, dialect, &g.prev)
	g.owners = indexOwners(g.next.Indices, dialect)
	g.planSQLiteKeys()
	return g, nil
}

func (g *planDiff) changes() ([]SchemaChange, error) {
	views := orderViews(g.plan.Views, g.dialect)
	viewRoutines := make([]Routine, 0, len(views))
	for _, v := range views {
		viewRoutines = append(viewRoutines, v.routine(g.dialect))
	}
	_, viewDrops, err := routineChanges(viewRoutines, g.prev.Views, nil, func(removed []string, prev map[string]RoutineDef) []string {
		return viewRemovalOrder(g.dialect, removed, prev)
	})
	if err != nil {
		return nil, err
	}
	routines, _ := partitionRoutinesByDialect(g.plan.Routines, g.dialect)
	routineUpserts, routineDrops, err := routineChanges(routines, g.prev.Routines, g.goneNames(), routineRemovalOrder)
	if err != nil {
		return nil, err
	}
	moved, tables, err := g.tableChanges()
	if err != nil {
		return nil, err
	}
	viewRedrops, viewUpserts := viewChanges(views, g.prev.Views, g.dialect, retypedTables(tables, g.dialect))
	pivots, err := diffPivotTables(g.ordered, g.all, g.dialect, g.prev.Tables)
	if err != nil {
		return nil, err
	}
	if err := errors.Join(g.checkPivotKeys(), g.checkRebuilds(tables)); err != nil {
		return nil, err
	}
	restored, dropped, err := g.droppedTableChanges()
	if err != nil {
		return nil, err
	}
	released, reattached, err := g.foreignKeyChanges(slices.Concat(moved, tables))
	if err != nil {
		return nil, err
	}
	rebuilt, err := g.renameUnderLegacyAlter(tables)
	if err != nil {
		return nil, err
	}
	if rebuilt {
		routineUpserts, _, _ = routineChanges(routines, nil, nil, routineRemovalOrder)
	}
	return dedupeChanges(slices.Concat(routineDrops, viewRedrops, viewDrops, released, restored, moved,
		tables, reattached, pivots, dropped, viewUpserts, routineUpserts)), nil
}

func (g *planDiff) tableChanges() (moved, changes []SchemaChange, err error) {
	for _, ent := range g.ordered {
		if ent.Config.Unmanaged || len(ent.GetFields()) == 0 {
			continue
		}
		prevCols := lookupTableCols(g.prev.Tables, ent.GetTable())
		var lk *liveKey
		if cols, ok := lookupKeyCase(g.prev.PrimaryKeys, ent.GetTable()); ok && len(prevCols) > 0 {
			lk = &liveKey{cols: cols, constraint: defaultPKName(ent.GetTable())}
		}
		entChanges, err := diffEntity(ent, g.all, g.dialect, prevCols, lk, g.env)
		if err != nil {
			return nil, nil, fmt.Errorf("generate %s: %w", ent.GetName(), err)
		}
		var gone, drops, adds []SchemaChange
		if len(prevCols) > 0 {
			gone, drops, adds = g.indexChanges(ent)
		}
		moved = append(moved, gone...)
		changes = slices.Concat(changes, drops, entChanges, adds)
	}
	return moved, append(changes, g.env.deferred.changes...), nil
}

func (g *planDiff) indexChanges(ent *entity.Entity) (moved, drops, adds []SchemaChange) {
	safeTable, err := query.SafeIdent(ent.GetTable())
	if err != nil {
		return nil, nil, nil
	}
	var desired []string
	for _, idx := range entityIndices(ent) {
		desired = append(desired, indexDDL(g.dialect, safeTable, idx))
	}
	for _, c := range diffTableIndices(ent.GetName(), safeTable, desired, lookupIndicesCase(g.prev.Indices, ent.GetTable())) {
		switch {
		case !isIndexDrop(c.SQL):
			adds = append(adds, c)
		case g.nameMoves(safeTable, parseIndexName(c.SQL)):
			moved = append(moved, c)
		default:
			drops = append(drops, c)
		}
	}
	return moved, drops, adds
}

func (g *planDiff) nameMoves(table, index string) bool {
	owner, ok := g.owners[indexKey(g.dialect, table, index)]
	return ok && owner != tableKey(g.dialect, table)
}

func indexOwners(indices map[string][]string, dialect Dialect) map[string]string {
	out := map[string]string{}
	for table, ddls := range indices {
		for _, ddl := range ddls {
			out[indexKey(dialect, table, parseIndexName(ddl))] = tableKey(dialect, table)
		}
	}
	return out
}

func indexKey(dialect Dialect, table, name string) string {
	schema, _ := splitTable(tableKey(dialect, table))
	return schema + "." + asciicase.Lower(name)
}

func retypedTables(changes []SchemaChange, dialect Dialect) map[string]bool {
	retyped := map[string]bool{}
	for _, c := range changes {
		for _, name := range c.pgRetypes {
			retyped[strings.ToLower(name)] = true
			retyped[tableKey(dialect, name)] = true
		}
	}
	return retyped
}

func (g *planDiff) checkRebuilds(changes []SchemaChange) error {
	var rebuilds []*entity.Entity
	rebuilt := map[string]bool{}
	for _, c := range changes {
		if ent := g.all[c.sqliteRebuildOf]; c.sqliteRebuildOf != "" {
			rebuilds = append(rebuilds, ent)
			rebuilt[strings.ToLower(ent.GetTable())] = true
		}
	}
	for _, check := range []func(*entity.Entity) error{
		func(ent *entity.Entity) error { return g.refuseStrandedReferrers(ent, rebuilt) },
		g.refuseMutatingReferrers,
		func(ent *entity.Entity) error {
			return g.refuseReferrers(ent, rebuilds[:slices.Index(rebuilds, ent)+1])
		},
	} {
		for _, ent := range rebuilds {
			if err := check(ent); err != nil {
				return fmt.Errorf("%s: %w", ent.GetName(), err)
			}
		}
	}
	return nil
}

func (g *planDiff) refuseStrandedReferrers(ent *entity.Entity, rebuilt map[string]bool) error {
	oldKey, _ := lookupKeyCase(g.prev.PrimaryKeys, ent.GetTable())
	renames := g.renamesOf(ent)
	refs := recordedReferencesOnto(g.dialect, g.prev.TableDDL, ent.GetTable())
	var stranded []string
	for _, t := range slices.Sorted(maps.Keys(refs)) {
		if rebuilt[strings.ToLower(t)] || !g.declared[tableKey(g.dialect, t)] {
			continue
		}
		if slices.ContainsFunc(refs[t], func(cols []string) bool {
			return strandsReference(ent, oldKey, renamedColumns(cols, renames))
		}) {
			stranded = append(stranded, t)
		}
	}
	if len(stranded) == 0 {
		return nil
	}
	return strandedReferrersError(ent.GetTable(), oldKey, ent.KeyColumns(), stranded, "this migration rebuilds no table but the ones whose columns change")
}

func renamedColumns(cols []string, renames map[string]string) []string {
	named := slices.Clone(cols)
	for i, col := range cols {
		if n, ok := renames[strings.ToLower(col)]; ok {
			named[i] = n
		}
	}
	return named
}

func (g *planDiff) refuseMutatingReferrers(ent *entity.Entity) error {
	refs := mutatingFKReferrers(ent, g.all)
	for _, t := range snapshotMutatingReferrers(g.dialect, g.prev, ent.GetTable()) {
		if g.declared[tableKey(g.dialect, t)] && !slices.ContainsFunc(refs, func(r string) bool { return strings.EqualFold(r, t) }) {
			refs = append(refs, t)
		}
	}
	if len(refs) == 0 {
		return nil
	}
	sort.Strings(refs)
	return refuseRebuild("the ON DELETE CASCADE / SET NULL foreign keys in %s would delete or unlink their rows", refs)
}

// refuseReferrers takes the tables rebuilt up to ent, itself included: their
// copies hold the declared foreign keys when ent's old table goes.
func (g *planDiff) refuseReferrers(ent *entity.Entity, copies []*entity.Entity) error {
	refs := slices.Sorted(maps.Keys(recordedReferencesOnto(g.dialect, g.prev.TableDDL, ent.GetTable())))
	for _, c := range copies {
		table := c.GetTable()
		if !slices.Contains(refs, table) && slices.ContainsFunc(recordedForeignKeys(lookupStringCase(g.next.TableDDL, table)), func(fk recordedFK) bool {
			return refersTo(g.dialect, table, fk.ref, ent.GetTable())
		}) {
			refs = append(refs, table)
		}
	}
	if len(refs) == 0 {
		return nil
	}
	return refuseRebuild("the foreign keys in %s that reference it fail the DROP while any of their rows do", refs)
}

func refuseRebuild(why string, refs []string) error {
	return fmt.Errorf("cannot generate this SQLite table rebuild: it drops the table, and "+why+"; "+
		"write this migration by hand with -- +migrate NoTransaction and PRAGMA foreign_keys=OFF around the rebuild, "+
		"or apply it with ApplySchemaDiffWithOptions, which turns foreign keys off for the rebuild",
		strings.Join(refs, ", "))
}

// droppedTableChanges returns the DROPs, which run after the table changes,
// and the changes to run before them: the foreign keys onto a table that
// changes, the indexes whose name another table takes, and each table's
// re-creation, which has no Up and brings its foreign keys back.
func (g *planDiff) droppedTableChanges() (before, drops []SchemaChange, err error) {
	var tables []string
	for table := range g.prev.Tables {
		if !g.declared[tableKey(g.dialect, table)] {
			tables = append(tables, table)
		}
	}
	var restores []SchemaChange
	tables = sortDroppedTables(g.dialect, tables, g.prev.TableDDL)
	for i, table := range tables {
		if kept := g.keptReferrers(table); len(kept) > 0 {
			return nil, nil, fmt.Errorf("%s: cannot drop table while kept tables %s reference it; remove their foreign keys in a separate migration first", table, strings.Join(kept, ", "))
		}
		qtable, err := query.SafeIdent(table)
		if err != nil {
			return nil, nil, fmt.Errorf("generate: invalid table name %q: %w", table, err)
		}
		before = append(before, g.releasedKeys(qtable)...)
		before = append(before, g.releasedIndexes(qtable)...)
		later := g.keysOnto(table, tables[:i])
		if len(later) > 0 {
			before = append(before, releaseKeysChange(qtable, later))
		}
		restores = append(restores, SchemaChange{
			Summary: fmt.Sprintf("%s: restore table", table),
			Down:    g.recreateDropped(table, later),
		})
		drops = append(drops, SchemaChange{
			Summary:     fmt.Sprintf("%s: drop table", table),
			SQL:         fmt.Sprintf("DROP TABLE IF EXISTS %s", ddlIdent(qtable)),
			Destructive: true,
		})
	}
	return append(before, restores...), drops, nil
}

// keysOnto is the foreign keys table holds onto the tables dropped before it,
// a cycle: they go first and come back once the Down has every table again.
func (g *planDiff) keysOnto(table string, earlier []string) []recordedFK {
	if g.dialect != DialectPostgres {
		return nil
	}
	return slices.DeleteFunc(recordedForeignKeys(lookupStringCase(g.prev.TableDDL, table)), func(fk recordedFK) bool {
		return !slices.ContainsFunc(earlier, func(parent string) bool { return refersTo(g.dialect, table, fk.ref, parent) })
	})
}

func releaseKeysChange(qtable string, fks []recordedFK) SchemaChange {
	drops := make([]string, len(fks))
	for i, fk := range fks {
		drops[i] = dropForeignKeysSQL(qtable, fk.ref, fk.cols)
	}
	return SchemaChange{
		Summary: fmt.Sprintf("%s: release foreign keys", qtable),
		SQL:     strings.Join(drops, ";\n"),
		Down:    addForeignKeysSQL(qtable, fks),
	}
}

// releasedKeys drops the foreign keys of a table to be dropped when a table
// they reference changes first: Postgres refuses to drop a key, column or
// index a foreign key depends on.
func (g *planDiff) releasedKeys(qtable string) []SchemaChange {
	held := map[string]string{qtable: lookupStringCase(g.prev.TableDDL, qtable)}
	if g.dialect != DialectPostgres || !slices.ContainsFunc(slices.Collect(maps.Keys(g.prev.Tables)), func(parent string) bool {
		return len(recordedReferencesOnto(g.dialect, held, parent)) > 0 && g.changesFirst(parent)
	}) {
		return nil
	}
	return []SchemaChange{{
		Summary: fmt.Sprintf("%s: release foreign keys", qtable),
		SQL:     dropForeignKeysSQL(qtable, "", nil),
	}}
}

// foreignKeyChanges drops the recorded foreign keys of kept tables that no
// relation declares any more or that sit on a key, a unique index or a column
// type the table changes replace, which Postgres refuses (2BP01, 42804), and
// adds the declared ones that are new or were dropped. A key change adds those
// onto its table itself.
func (g *planDiff) foreignKeyChanges(changes []SchemaChange) (dropped, added []SchemaChange, err error) {
	if g.dialect != DialectPostgres {
		return nil, nil, nil
	}
	for _, child := range slices.Sorted(maps.Keys(g.prev.TableDDL)) {
		if !g.altersTable(child) {
			continue
		}
		qchild, err := query.SafeIdent(child)
		if err != nil {
			return nil, nil, fmt.Errorf("generate: invalid table name %q: %w", child, err)
		}
		for _, diff := range g.foreignKeyDiffs(child) {
			out, in := g.foreignKeyChange(qchild, diff, changes)
			dropped, added = append(dropped, out...), append(added, in...)
		}
	}
	return dropped, added, nil
}

// fkDiff is the foreign keys one table holds on one set of columns onto one
// parent: was as the snapshot records them, now as the plan declares them.
type fkDiff struct {
	was, now []recordedFK
	same     bool
}

func (g *planDiff) foreignKeyDiffs(child string) []fkDiff {
	var diffs []fkDiff
	at := map[string]int{}
	group := func(ref string, cols []string) *fkDiff {
		key := fkKeepKey(tableKey(g.dialect, ref), cols)
		if _, ok := at[key]; !ok {
			at[key] = len(diffs)
			diffs = append(diffs, fkDiff{})
		}
		return &diffs[at[key]]
	}
	for _, fk := range recordedForeignKeys(lookupStringCase(g.prev.TableDDL, child)) {
		d := group(fk.ref, g.renamedIn(child, fk.cols))
		d.was = append(d.was, fk)
	}
	for _, fk := range recordedForeignKeys(lookupStringCase(g.next.TableDDL, child)) {
		d := group(fk.ref, fk.cols)
		d.now = append(d.now, fk)
	}
	for i, d := range diffs {
		diffs[i].same = len(d.was) == len(d.now) && !slices.ContainsFunc(d.was, func(was recordedFK) bool {
			return !slices.ContainsFunc(d.now, func(now recordedFK) bool { return g.sameRecordedKey(child, was, now) })
		})
	}
	return diffs
}

func (g *planDiff) sameRecordedKey(child string, was, now recordedFK) bool {
	refCols := was.refCols
	if parent := g.entityOf(child, was.ref); parent != nil {
		refCols = g.renamedIn(parent.GetTable(), refCols)
	}
	return sameForeignKey(
		liveFK{cols: g.renamedIn(child, was.cols), refTable: tableKey(g.dialect, was.ref), refCols: refCols, onDelete: was.onDelete},
		declaredFK{cols: now.cols, refTable: tableKey(g.dialect, now.ref), refCols: now.refCols, onDelete: entity.OnDeleteAction(now.onDelete)})
}

func (g *planDiff) renamedIn(table string, cols []string) []string {
	if ent := entityForTable(g.all, table); ent != nil {
		return renamedColumns(cols, g.renamesOf(ent))
	}
	return cols
}

// checkPivotKeys refuses a generated pivot that recorded a foreign key its
// relation no longer declares, as boot does, unless the key it references
// changes with it.
func (g *planDiff) checkPivotKeys() error {
	for _, rel := range generatedPivots(g.ordered, g.all) {
		for _, d := range g.foreignKeyDiffs(rel.Through) {
			if d.same || len(d.was) == 0 {
				continue
			}
			fk := d.was[0]
			if parent := g.entityOf(rel.Through, fk.ref); len(d.now) > 0 && parent != nil && g.keyChanges(parent) {
				continue
			}
			return fmt.Errorf("pivot table %q: the foreign key %s changed; migrate the pivot explicitly before changing its relation", rel.Through, describeFK(fk.cols, fk.ref, fk.refCols))
		}
	}
	return nil
}

func (g *planDiff) foreignKeyChange(qchild string, d fkDiff, changes []SchemaChange) (dropped, added []SchemaChange) {
	fk := slices.Concat(d.was, d.now)[0]
	ref, rekeyed, held := fk.ref, false, false
	if parent := g.entityOf(qchild, ref); parent != nil {
		ref, rekeyed = parent.GetTable(), g.keyChanges(parent)
		held = rekeyed || g.dropsUniqueUnder(changes, parent, fk.refCols) ||
			retypesUnder(parent, g.all, lookupTableCols(g.prev.Tables, ref), fk.refCols)
	}
	if d.same && !held {
		return nil, nil
	}
	what := fmt.Sprintf("foreign key %s", describeFK(fk.cols, ref, fk.refCols))
	if len(d.was) > 0 {
		dropped = []SchemaChange{{
			Summary: fmt.Sprintf("%s: drop %s", qchild, what),
			SQL:     dropForeignKeysSQL(qchild, ref, d.was[0].cols),
			Down:    addForeignKeysSQL(qchild, d.was),
		}}
	}
	if len(d.now) > 0 && !rekeyed {
		added = []SchemaChange{{
			Summary: fmt.Sprintf("%s: add %s (fails if existing rows violate it)", qchild, what),
			SQL:     addForeignKeysSQL(qchild, d.now),
			Down:    dropForeignKeysSQL(qchild, ref, d.now[0].cols),
		}}
	}
	return dropped, added
}

func addForeignKeysSQL(qtable string, fks []recordedFK) string {
	adds := make([]string, len(fks))
	for i, fk := range fks {
		adds[i] = addClauseSQL(qtable, fk.clause)
	}
	return strings.Join(adds, ";\n")
}

// planSQLiteKeys finds the tables SQLite has to rebuild for their foreign
// keys. An added column brings its own along when it has no default, and an
// old one on the owner column is left to migrate repair.
func (g *planDiff) planSQLiteKeys() {
	g.env.addedRefs, g.env.rebuildFKs = map[string]map[string]string{}, map[string]bool{}
	for _, ent := range g.ordered {
		table := ent.GetTable()
		if g.dialect != DialectSQLite || !g.altersTable(table) || lookupStringCase(g.prev.TableDDL, table) == "" {
			continue
		}
		refs := map[string]string{}
		for _, d := range g.foreignKeyDiffs(table) {
			if d.same || len(d.now) == 0 && slices.EqualFunc(d.was[0].cols, []string{ent.Config.Scope.OwnerField}, asciicase.EqualFold) {
				continue
			}
			if len(d.was) == 0 && g.addsPlainColumn(ent, d.now[0].cols) {
				refs[asciicase.Lower(d.now[0].cols[0])] = d.now[0].clause[strings.Index(d.now[0].clause, " REFERENCES "):]
				continue
			}
			g.env.rebuildFKs[table] = true
		}
		g.env.addedRefs[table] = refs
	}
}

// addsPlainColumn reports whether cols is one column the plan adds to ent's
// table without a default.
func (g *planDiff) addsPlainColumn(ent *entity.Entity, cols []string) bool {
	prev := lookupTableCols(g.prev.Tables, ent.GetTable())
	f, ok := declaredField(ent, cols[0])
	return ok && len(cols) == 1 && !hasColumns(prev, cols) && ColumnDefaultClause(f, g.dialect) == "" &&
		!slices.ContainsFunc(slices.Collect(maps.Values(g.renamesOf(ent))), func(to string) bool { return asciicase.EqualFold(to, f.Name) })
}

func (g *planDiff) altersTable(table string) bool {
	for _, rel := range generatedPivots(g.ordered, g.all) {
		if tableKey(g.dialect, rel.Through) == tableKey(g.dialect, table) {
			return true
		}
	}
	return g.entityOf(table, table) != nil
}

func (g *planDiff) entityOf(child, ref string) *entity.Entity {
	for _, ent := range g.ordered {
		if !ent.Config.Unmanaged && len(ent.GetFields()) > 0 && refersTo(g.dialect, child, ref, ent.GetTable()) {
			return ent
		}
	}
	return nil
}

func (g *planDiff) keyChanges(ent *entity.Entity) bool {
	key, ok := lookupKeyCase(g.prev.PrimaryKeys, ent.GetTable())
	return ok && len(key) > 0 && !sameKey(renamedColumns(key, g.renamesOf(ent)), ent.KeyColumns())
}

func (g *planDiff) renamesOf(ent *entity.Entity) map[string]string {
	return renamesApplied(ent, lookupTableCols(g.prev.Tables, ent.GetTable()))
}

var reUniqueIndexOn = regexp.MustCompile(`(?i)\bUNIQUE INDEX (?:IF NOT EXISTS )?\S+ ON (\S+) \(([^()]*)\)`)

func (g *planDiff) dropsUniqueUnder(changes []SchemaChange, ent *entity.Entity, cols []string) bool {
	renamed := renamedColumns(cols, g.renamesOf(ent))
	return slices.ContainsFunc(changes, func(c SchemaChange) bool {
		m := reUniqueIndexOn.FindStringSubmatch(c.Down)
		if m == nil || tableKey(g.dialect, unquoteDDLIdent(m[1])) != tableKey(g.dialect, ent.GetTable()) {
			return false
		}
		on := splitKeyColumns(m[2])
		return sameColumnSet(on, cols) || sameColumnSet(on, renamed)
	})
}

func (g *planDiff) changesFirst(table string) bool {
	if !g.declared[tableKey(g.dialect, table)] {
		return len(g.releasedIndexes(table)) > 0
	}
	indexes := func(snap SchemaSnapshot) []string {
		return slices.Compact(slices.Sorted(slices.Values(lookupIndicesCase(snap.Indices, table))))
	}
	return lookupStringCase(g.prev.TableDDL, table) != lookupStringCase(g.next.TableDDL, table) ||
		!slices.Equal(indexes(g.prev), indexes(g.next))
}

func (g *planDiff) releasedIndexes(qtable string) []SchemaChange {
	var out []SchemaChange
	for _, ddl := range lookupIndicesCase(g.prev.Indices, qtable) {
		name, err := query.SafeIdent(parseIndexName(ddl))
		if err != nil || !g.nameMoves(qtable, name) {
			continue
		}
		out = append(out, SchemaChange{
			Summary:     fmt.Sprintf("%s: release index name %s", qtable, name),
			SQL:         dropIndexSQL(qtable, name),
			Down:        ddl,
			Destructive: true,
		})
	}
	return out
}

func (g *planDiff) keptReferrers(table string) []string {
	var kept []string
	for _, referrer := range slices.Sorted(maps.Keys(recordedReferencesOnto(g.dialect, g.prev.TableDDL, table))) {
		if g.declared[tableKey(g.dialect, referrer)] {
			kept = append(kept, referrer)
		}
	}
	return kept
}

func (g *planDiff) recreateDropped(table string, without []recordedFK) string {
	down := lookupStringCase(g.prev.TableDDL, table)
	for _, fk := range without {
		down = strings.Replace(down, ",\n\t"+fk.clause, "", 1)
	}
	if down == "" {
		down = recreateTableSQL(table, lookupTableCols(g.prev.Tables, table))
	}
	idxs := lookupIndicesCase(g.prev.Indices, table)
	if len(idxs) == 0 {
		return down
	}
	parts := []string{trimStatement(down)}
	for _, idx := range idxs {
		parts = append(parts, trimStatement(idx))
	}
	return strings.Join(parts, ";\n")
}

func (g *planDiff) renameUnderLegacyAlter(changes []SchemaChange) (rebuilt bool, err error) {
	for i, c := range changes {
		if c.sqliteRebuildOf == "" {
			continue
		}
		rebuilt = true
		table := g.all[c.sqliteRebuildOf].GetTable()
		qtable, err := query.SafeIdent(table)
		if err != nil {
			return false, fmt.Errorf("generate: invalid table name %q: %w", table, err)
		}
		rename := sqliteRebuildRename(qtable)
		changes[i].SQL = strings.Replace(c.SQL, rename,
			"PRAGMA legacy_alter_table=ON;\n"+rename+";\nPRAGMA legacy_alter_table=OFF", 1)
	}
	return rebuilt, nil
}

func trimStatement(sql string) string { return strings.TrimRight(strings.TrimSpace(sql), ";") }

func dedupeChanges(changes []SchemaChange) []SchemaChange {
	seen := make(map[string]int, len(changes))
	out := make([]SchemaChange, 0, len(changes))
	for _, c := range changes {
		norm := trimStatement(c.SQL)
		if i, ok := seen[norm]; ok && norm != "" {
			out[i].irreversible = out[i].irreversible || c.irreversible
			continue
		}
		if norm != "" {
			seen[norm] = len(out)
		}
		out = append(out, c)
	}
	return out
}

func renderChanges(changes []SchemaChange) (up, down string) {
	if len(changes) == 0 {
		return "", ""
	}
	ups := make([]string, 0, len(changes))
	for _, c := range changes {
		if stmt := trimStatement(c.SQL); stmt != "" {
			ups = append(ups, stmt)
		}
	}
	up = strings.Join(ups, ";\n") + ";"
	if slices.ContainsFunc(changes, func(c SchemaChange) bool { return c.irreversible }) {
		return up, ""
	}
	var downs []string
	for _, change := range slices.Backward(changes) {
		if d := strings.TrimSpace(change.Down); d != "" {
			downs = append(downs, strings.TrimRight(d, ";"))
		}
	}
	if len(downs) == 0 {
		return up, ""
	}
	return up, strings.Join(downs, ";\n") + ";"
}

func viewChanges(ordered []View, prev map[string]RoutineDef, dialect Dialect, retyped map[string]bool) (drops, creates []SchemaChange) {
	dependents := viewDependents(ordered)
	redo := map[string]bool{}
	for _, v := range ordered {
		up, _ := v.render(dialect)
		readsRetyped := slices.ContainsFunc(v.DependsOn, func(d string) bool {
			return retyped[strings.ToLower(d)] || retyped[tableKey(dialect, d)]
		})
		if p, ok := prev[v.Name]; ok && (p.Up != up || readsRetyped) {
			redo[v.Name] = true
			for _, d := range dependents[v.Name] {
				redo[d.Name] = true
			}
		}
	}
	for _, v := range slices.Backward(ordered) {
		if p, ok := prev[v.Name]; ok && redo[v.Name] {
			drops = append(drops, SchemaChange{Summary: fmt.Sprintf("view %s: drop to recreate", v.Name), SQL: p.Down, Down: p.Up})
		}
	}
	for _, v := range ordered {
		up, down := v.render(dialect)
		if _, existed := prev[v.Name]; !existed || redo[v.Name] {
			creates = append(creates, SchemaChange{Summary: fmt.Sprintf("view %s: create", v.Name), SQL: up, Down: down})
		}
	}
	return drops, creates
}

func (g *planDiff) goneNames() map[string]bool {
	gone := map[string]bool{}
	for table, cols := range g.prev.Tables {
		next := lookupTableCols(g.next.Tables, table)
		if len(next) == 0 {
			gone[asciicase.Lower(tableBase(table))] = true
		}
		for col, colType := range cols {
			if next[col] != colType {
				gone[asciicase.Lower(col)] = true
			}
		}
	}
	return gone
}

func readsAny(body string, names map[string]bool) bool {
	words := strings.FieldsFunc(body, func(r rune) bool { return r > 127 || !isIdentByte(byte(r)) })
	return slices.ContainsFunc(words, func(w string) bool { return names[asciicase.Lower(w)] })
}

var reDropTrigger = regexp.MustCompile(`(?i)^\s*DROP\s+TRIGGER\b`)

// triggerDrops is the DROP TRIGGER statements of a routine's Down. Nothing
// depends on a trigger, so they can run ahead of the rest.
func triggerDrops(down string) string {
	var drops []string
	walkSQL(down, func(stmt string) {
		if reDropTrigger.MatchString(stmt) {
			drops = append(drops, strings.TrimSpace(stmt))
		}
	}, func(string) {})
	return strings.Join(drops, ";\n")
}

// routineChanges returns the changes that run after the table changes and
// those that run before them. A changed routine whose recorded body reads a
// gone name is in both: its triggers go before the tables change, and the
// Down restores that body once they have changed back.
func routineChanges(current []Routine, prev map[string]RoutineDef, gone map[string]bool, removalOrder func(removed []string, prev map[string]RoutineDef) []string) (upserts, removals []SchemaChange, err error) {
	var early []string
	seen := map[string]bool{}
	byName := map[string]Routine{}
	for _, r := range current {
		byName[r.Name] = r
	}
	for _, r := range current {
		name := r.Name
		if seen[name] {
			continue
		}
		seen[name] = true
		r = byName[name]
		prevDef, ok := prev[name]
		switch {
		case !ok:
			upserts = append(upserts, SchemaChange{
				Summary: fmt.Sprintf("routine %s: create", name),
				SQL:     r.Up,
				Down:    r.Down,
			})
		case prevDef.Up != r.Up && readsAny(prevDef.Up, gone):
			early = append(early, name)
			upserts = append(upserts, SchemaChange{
				Summary: fmt.Sprintf("routine %s: replace", name),
				SQL:     r.Up,
				Down:    triggerDrops(r.Down),
			})
		case prevDef.Up != r.Up:
			upserts = append(upserts, SchemaChange{
				Summary: fmt.Sprintf("routine %s: replace", name),
				SQL:     r.Up,
				Down:    prevDef.Up,
			})
		case strings.TrimSpace(prevDef.Down) == "" && strings.TrimSpace(r.Down) != "":
			upserts = append(upserts, SchemaChange{
				Summary: fmt.Sprintf("routine %s: record Down", name),
				SQL:     r.Up,
			})
		}
	}

	for name := range prev {
		if !seen[name] {
			early = append(early, name)
		}
	}
	sort.Strings(early)
	for _, name := range removalOrder(early, prev) {
		c, err := earlyRoutineChange(name, prev[name], seen[name])
		if err != nil {
			return nil, nil, err
		}
		removals = append(removals, c)
	}
	return upserts, removals, nil
}

func earlyRoutineChange(name string, def RoutineDef, replaced bool) (SchemaChange, error) {
	c := SchemaChange{Summary: fmt.Sprintf("routine %s: drop", name), SQL: strings.TrimSpace(def.Down), Down: def.Up}
	if replaced {
		c.Summary += " triggers to replace"
		c.SQL = triggerDrops(def.Down)
	} else if c.SQL == "" {
		return c, fmt.Errorf("routine %q was removed, but the snapshot records no Down for it, "+
			"so its drop cannot be generated: declare it again with the same Up and a Down "+
			"(e.g. DROP FUNCTION ...), generate to record the Down, then remove it", name)
	}
	return c, nil
}

func viewRemovalOrder(dialect Dialect, removed []string, prev map[string]RoutineDef) []string {
	out := make([]string, 0, len(removed))
	done := map[string]bool{}
	var visit func(name string)
	visit = func(name string) {
		if done[name] {
			return
		}
		done[name] = true
		for _, other := range removed {
			if slices.ContainsFunc(prev[other].DependsOn, func(d string) bool { return tableKey(dialect, d) == tableKey(dialect, name) }) {
				visit(other)
			}
		}
		out = append(out, name)
	}
	for _, name := range removed {
		visit(name)
	}
	return out
}

func routineRemovalOrder(removed []string, prev map[string]RoutineDef) []string {
	out := slices.Clone(removed)
	slices.Reverse(out)
	if !slices.ContainsFunc(out, func(n string) bool { return prev[n].Order == 0 }) {
		slices.SortStableFunc(out, func(a, b string) int { return prev[b].Order - prev[a].Order })
	}
	return out
}

func recreateTableSQL(table string, cols map[string]string) string {
	names := make([]string, 0, len(cols))
	for n := range cols {
		names = append(names, n)
	}
	sort.Strings(names)
	defs := make([]string, 0, len(names))
	for _, n := range names {
		defs = append(defs, fmt.Sprintf("%s %s", ddlIdent(query.MustIdent(n)), cols[n]))
	}
	return fmt.Sprintf("CREATE TABLE IF NOT EXISTS %s (\n\t%s\n)",
		ddlIdent(query.MustIdent(table)), strings.Join(defs, ",\n\t"))
}

// ErrDirectiveInSQL is returned when rendered SQL contains a line the
// migration runner would read as a `-- +migrate` directive.
var ErrDirectiveInSQL = errors.New("migrate: rendered SQL contains a line that would parse as a -- +migrate directive")

func containsDirectiveLine(sql string) bool {
	for line := range strings.SplitSeq(sql, "\n") {
		if coremig.IsDirectiveLine(line) {
			return true
		}
	}
	return false
}

// renderMigrationFile formats a versioned migration in the `-- +migrate`
// layout the runner parses; down may be empty.
func renderMigrationFile(version uint64, name, up, down string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "-- +migrate Version %d\n", version)
	fmt.Fprintf(&b, "-- +migrate Name %s\n", name)
	b.WriteString("-- +migrate Up\n")
	b.WriteString(up)
	b.WriteString("\n")
	if strings.TrimSpace(down) != "" {
		b.WriteString("-- +migrate Down\n")
		b.WriteString(down)
		b.WriteString("\n")
	}
	return b.String()
}

// RenderMigrationFileChecked formats a versioned migration in the
// `-- +migrate` layout the runner parses (down may be empty) and returns
// [ErrDirectiveInSQL] when a line of up, down or name would read as a
// directive to the runner.
func RenderMigrationFileChecked(version uint64, name, up, down string) (string, error) {
	for _, entry := range []struct {
		key string
		val string
	}{{"up", up}, {"down", down}, {"name", name}} {
		label, sql := entry.key, entry.val
		if containsDirectiveLine(sql) {
			return "", fmt.Errorf("%w (in the %s section); a column DEFAULT or other literal spans a line starting with \"-- +migrate\"", ErrDirectiveInSQL, label)
		}
	}
	return renderMigrationFile(version, name, up, down), nil
}

// LoadSnapshot reads a snapshot JSON file; a missing file is an empty
// snapshot, not an error.
func LoadSnapshot(path string) (SchemaSnapshot, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return SchemaSnapshot{Tables: map[string]map[string]string{}}, nil
		}
		return SchemaSnapshot{}, err
	}
	var snap SchemaSnapshot
	if err := json.Unmarshal(data, &snap); err != nil {
		return SchemaSnapshot{}, fmt.Errorf("parse snapshot %s: %w", path, err)
	}
	if snap.Tables == nil {
		snap.Tables = map[string]map[string]string{}
	}
	return snap, nil
}

// SaveSnapshot writes a snapshot as indented JSON, replacing the file
// atomically, at a symlink's target, keeping an existing file's mode (new
// files are 0644).
func SaveSnapshot(path string, snap SchemaSnapshot) error {
	data, _ := json.MarshalIndent(snap, "", "  ")
	data = append(data, '\n')
	if real, err := filepath.EvalSymlinks(path); err == nil {
		path = real
	}
	mode := os.FileMode(0o644)
	if fi, err := os.Stat(path); err == nil {
		mode = fi.Mode().Perm()
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	committed := false
	defer func() {
		if !committed {
			_ = tmp.Close()
			_ = os.Remove(tmp.Name())
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return err
	}
	committed = true
	return nil
}

var reFKReferences = regexp.MustCompile(`(?i)\bREFERENCES\s+("?[a-zA-Z0-9_]+"?(?:\."?[a-zA-Z0-9_]+"?)*)`)

var reMutatingFK = regexp.MustCompile(`(?i)\bREFERENCES\s+("?[a-zA-Z0-9_]+"?(?:\."?[a-zA-Z0-9_]+"?)*)\s*\([^)]*\)\s*ON\s+DELETE\s+(?:CASCADE|SET\s+NULL)\b`)

func ddlWithoutLiterals(ddl string) string {
	var b strings.Builder
	for i := 0; i < len(ddl); {
		j := skipInert(ddl, i)
		switch {
		case j == i:
			b.WriteByte(ddl[i])
			i++
		case ddl[i] == '\'' || ddl[i] == '-' || ddl[i] == '/':
			b.WriteByte(' ')
			i = j
		default:
			b.WriteString(ddl[i:j])
			i = j
		}
	}
	return b.String()
}

func snapshotMutatingReferrers(dialect Dialect, prev SchemaSnapshot, table string) []string {
	var out []string
	for _, name := range slices.Sorted(maps.Keys(prev.TableDDL)) {
		for _, m := range reMutatingFK.FindAllStringSubmatch(ddlWithoutLiterals(prev.TableDDL[name]), -1) {
			if refersTo(dialect, name, unquoteDDLIdent(m[1]), table) {
				out = append(out, name)
				break
			}
		}
	}
	return out
}

func sortDroppedTables(dialect Dialect, tables []string, tableDDL map[string]string) []string {
	if len(tables) <= 1 {
		return tables
	}

	dep := make(map[string][]string, len(tables))
	inDegree := make(map[string]int, len(tables))
	canon := make(map[string]string, len(tables))
	for _, t := range tables {
		low := asciicase.Lower(t)
		canon[low] = t
		inDegree[low] = 0
	}

	for _, t := range tables {
		low := asciicase.Lower(t)
		ddl := lookupStringCase(tableDDL, t)
		if ddl == "" {
			continue
		}
		matches := reFKReferences.FindAllStringSubmatch(ddlWithoutLiterals(ddl), -1)
		seenRef := make(map[string]bool)
		for _, m := range matches {
			if len(m) < 2 {
				continue
			}
			for _, u := range tables {
				target := asciicase.Lower(u)
				if target != low && !seenRef[target] && refersTo(dialect, t, unquoteDDLIdent(m[1]), u) {
					seenRef[target] = true
					dep[low] = append(dep[low], target)
					inDegree[target]++
				}
			}
		}
	}

	var queue []string
	for low, deg := range inDegree {
		if deg == 0 {
			queue = append(queue, low)
		}
	}
	sort.Strings(queue)

	result := make([]string, 0, len(tables))
	visited := make(map[string]bool, len(tables))

	for len(queue) > 0 {
		curr := queue[0]
		queue = queue[1:]
		result = append(result, canon[curr])
		visited[curr] = true

		for _, next := range dep[curr] {
			inDegree[next]--
			if inDegree[next] == 0 {
				queue = append(queue, next)
				sort.Strings(queue)
			}
		}
	}

	if len(result) < len(tables) {
		var remaining []string
		for _, t := range tables {
			if !visited[asciicase.Lower(t)] {
				remaining = append(remaining, t)
			}
		}
		sort.Strings(remaining)
		result = append(result, remaining...)
	}

	return result
}

func lookupTableCols(tables map[string]map[string]string, name string) map[string]string {
	if tables == nil {
		return nil
	}
	if cols, ok := tables[name]; ok {
		return cols
	}
	for k, cols := range tables {
		if strings.EqualFold(k, name) {
			return cols
		}
	}
	return nil
}

func lookupStringCase(m map[string]string, key string) string {
	if m == nil {
		return ""
	}
	if v, ok := m[key]; ok {
		return v
	}
	for k, v := range m {
		if strings.EqualFold(k, key) {
			return v
		}
	}
	return ""
}

func lookupKeyCase(m map[string][]string, key string) ([]string, bool) {
	if cols, ok := m[key]; ok {
		return cols, true
	}
	for k, cols := range m {
		if strings.EqualFold(k, key) {
			return cols, true
		}
	}
	return nil, false
}

func lookupIndicesCase(m map[string][]string, key string) []string {
	if m == nil {
		return nil
	}
	if v, ok := m[key]; ok {
		return v
	}
	for k, v := range m {
		if strings.EqualFold(k, key) {
			return v
		}
	}
	return nil
}

func isIndexDrop(sql string) bool {
	return strings.HasPrefix(strings.ToUpper(strings.TrimSpace(sql)), "DROP INDEX")
}

// refitted reports whether index name, past 63 bytes, is today's
// query.FitIdent name of a desired index with the same definition.
func refitted(name, prevDDL string, desired map[string]string) bool {
	if len(name) <= query.MaxIdentBytes {
		return false
	}
	fitted := query.FitIdent(name)
	ddl, ok := desired[strings.ToLower(fitted)]
	if !ok {
		return false
	}
	norm := func(s string) string { return strings.TrimRight(strings.TrimSpace(s), ";") }
	return norm(strings.Replace(prevDDL, name, fitted, 1)) == norm(ddl)
}

func keepRefitted(prev, next SchemaSnapshot) {
	for table, ddls := range next.Indices {
		desired := make(map[string]string, len(ddls))
		for _, ddl := range ddls {
			if name := parseIndexName(ddl); name != "" {
				desired[strings.ToLower(name)] = ddl
			}
		}
		for _, ddl := range lookupIndicesCase(prev.Indices, table) {
			name := parseIndexName(ddl)
			if _, ok := desired[strings.ToLower(name)]; ok || name == "" || !refitted(name, ddl, desired) {
				continue
			}
			next.Indices[table] = append(next.Indices[table], ddl)
		}
	}
}

func diffTableIndices(entName, safeTable string, desiredDDLs, prevDDLs []string) []SchemaChange {
	var changes []SchemaChange
	prevMap := make(map[string]string)
	for _, ddl := range prevDDLs {
		if name := parseIndexName(ddl); name != "" {
			prevMap[strings.ToLower(name)] = ddl
		}
	}
	desiredMap := make(map[string]string)
	for _, ddl := range desiredDDLs {
		if name := parseIndexName(ddl); name != "" {
			desiredMap[strings.ToLower(name)] = ddl
		}
	}

	for _, ddl := range desiredDDLs {
		name := parseIndexName(ddl)
		if name == "" {
			continue
		}
		safeName, err := query.SafeIdent(name)
		if err != nil {
			continue
		}
		prevDDL, ok := prevMap[strings.ToLower(name)]
		if !ok {
			changes = append(changes, SchemaChange{
				Summary: fmt.Sprintf("%s: index %s", entName, safeName),
				SQL:     ddl,
				Down:    dropIndexSQL(safeTable, safeName),
			})
		} else if unquoteDDLIdent(strings.TrimRight(strings.TrimSpace(prevDDL), ";")) != unquoteDDLIdent(strings.TrimRight(strings.TrimSpace(ddl), ";")) {
			dropSQL := dropIndexSQL(safeTable, safeName)
			changes = append(changes,
				SchemaChange{
					Summary: fmt.Sprintf("%s: drop modified index %s", entName, safeName),
					SQL:     dropSQL,
					Down:    prevDDL,
				},
				SchemaChange{
					Summary: fmt.Sprintf("%s: index %s", entName, safeName),
					SQL:     ddl,
					Down:    dropSQL,
				},
			)
		}
	}

	for _, ddl := range prevDDLs {
		name := parseIndexName(ddl)
		if name == "" {
			continue
		}
		safeName, err := query.SafeIdent(name)
		if err != nil {
			continue
		}
		if _, ok := desiredMap[strings.ToLower(name)]; !ok {
			if refitted(name, ddl, desiredMap) {
				continue
			}
			changes = append(changes, SchemaChange{
				Summary:     fmt.Sprintf("%s: remove index %s", entName, safeName),
				SQL:         dropIndexSQL(safeTable, safeName),
				Down:        ddl,
				Destructive: true,
			})
		}
	}
	return changes
}
