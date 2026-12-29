package migrate

import (
	"fmt"
	"maps"

	"slices"
	"sort"
	"strings"

	"github.com/DonaldMurillo/gofastr/core/lazyre"
	"github.com/DonaldMurillo/gofastr/core/query"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/internal/asciicase"
)

type generation struct {
	plan      Plan
	prev      SchemaSnapshot
	next      SchemaSnapshot
	dialect   Dialect
	all       map[string]*entity.Entity
	ordered   []*entity.Entity
	env       *fkDiffEnv
	declared  map[string]bool   // the plan's tables, by tableKey
	owners    map[string]string // the table each of the plan's index names is on
	relations map[*entity.Entity][]declaredFK
	creates   map[string]SchemaChange // the CREATE TABLEs of this file, by tableKey
	recorded  *fkDiffEnv              // what the snapshot's CREATE TABLEs hold
}

func newGeneration(plan Plan, prev SchemaSnapshot, dialect Dialect) (*generation, error) {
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
	g := &generation{plan: plan, dialect: dialect, ordered: ordered, all: all, declared: map[string]bool{}}
	if g.plan.Views, err = mergeViews(plan.Views, dialect); err != nil {
		return nil, err
	}
	names := declaredTableNames(g.all)
	for _, t := range names {
		g.declared[tableKey(dialect, t)] = true
	}
	g.prev = respellTables(prev, names, dialect)
	g.prev.Views = respellViews(prev.Views, g.plan.Views, dialect)
	g.next = snapshotFromPlan(g.plan, dialect, &g.prev)
	g.owners = indexOwners(g.next.Indices, dialect)
	g.env = &fkDiffEnv{tables: g.prev.Tables, uniques: snapshotUniques(g.prev), tableDDL: g.prev.TableDDL}
	if err := g.readRelations(); err != nil {
		return nil, err
	}
	g.readRecorded()
	if dialect == DialectSQLite {
		g.env.fks = g.rebuildKeys()
	}
	return g, nil
}

func (g *generation) declares(table string) bool { return g.declared[tableKey(g.dialect, table)] }

func (g *generation) changes() ([]SchemaChange, error) {
	views := orderViews(g.plan.Views, g.dialect)
	viewRoutines := make([]Routine, len(views))
	for i, v := range views {
		viewRoutines[i] = v.routine(g.dialect)
	}
	routines, _ := partitionRoutinesByDialect(g.plan.Routines, g.dialect)
	_, viewDrops, err := routineChanges(viewRoutines, g.prev.Views, nil, func(removed []string, prev map[string]RoutineDef) []string {
		return viewRemovalOrder(g.dialect, removed, prev)
	})
	if err != nil {
		return nil, err
	}
	routineUpserts, routineDrops, err := routineChanges(routines, g.prev.Routines, g.goneNames(), routineRemovalOrder)
	if err != nil {
		return nil, err
	}
	tables, err := g.tableChanges()
	if err != nil {
		return nil, err
	}
	viewRedrops, viewUpserts := viewChanges(views, g.prev.Views, g.dialect, retypedTables(tables, g.dialect))
	rebuilds, err := g.keepLegacyReferences(tables)
	if err != nil {
		return nil, err
	}
	if rebuilds {
		routineUpserts, _, _ = routineChanges(routines, nil, nil, routineRemovalOrder)
	}
	return withoutRepeats(slices.Concat(routineDrops, viewRedrops, viewDrops, tables, viewUpserts, routineUpserts)), nil
}

func (g *generation) tableChanges() ([]SchemaChange, error) {
	moved := g.releasedIndexNames()
	var first, rest []SchemaChange
	for _, ent := range g.creationOrder() {
		if !isManagedEntity(ent) {
			continue
		}
		gone, c, err := g.entityChanges(ent)
		if err != nil {
			return nil, err
		}
		n := g.untilKeyRenamed(ent, c)
		moved, first, rest = append(moved, gone...), append(first, c[:n]...), append(rest, c[n:]...)
	}
	released, keys, err := g.relationChanges(slices.Concat(moved, rest))
	if err != nil {
		return nil, err
	}
	changes := slices.Concat(released, moved, first, rest, g.env.deferred, keys)
	if err := g.checkPivots(); err != nil {
		return nil, err
	}
	pivots, err := diffPivotTables(g.ordered, g.all, g.dialect, g.prev.Tables)
	if err != nil {
		return nil, err
	}
	changes = append(changes, pivots...)
	if err := g.checkRebuilds(changes); err != nil {
		return nil, err
	}
	changes = g.guardNewReferrers(changes)
	drops, err := g.tableDrops()
	return append(changes, drops...), err
}

// untilKeyRenamed is how many of ent's changes come before those of all tables on SQLite, where a
// statement that touches rows needs the key they reference under its new name.
func (g *generation) untilKeyRenamed(ent *entity.Entity, changes []SchemaChange) int {
	if g.dialect == DialectSQLite && g.keyMoves(ent.GetTable()) {
		for i, c := range slices.Backward(changes) {
			if isRenameChange(c.SQL) {
				return i + 1
			}
		}
	}
	return 0
}

func (g *generation) entityChanges(ent *entity.Entity) (moved, changes []SchemaChange, err error) {
	prevCols := lookupFoldVal(g.prev.Tables, ent.GetTable())
	var lk *liveKey
	if cols, ok := lookupFold(g.prev.PrimaryKeys, ent.GetTable()); ok && len(prevCols) > 0 {
		lk = &liveKey{cols: cols, constraint: defaultPKName(ent.GetTable())}
	}
	if changes, err = diffEntity(ent, g.all, g.dialect, prevCols, lk, g.env); err != nil {
		return nil, nil, fmt.Errorf("generate %s: %w", ent.GetName(), err)
	}
	if len(prevCols) == 0 {
		return nil, changes, nil
	}
	g.addReferences(ent, changes)
	moved, drops, adds := g.indexChanges(ent)
	return moved, slices.Concat(drops, changes, adds), nil
}

func (g *generation) indexChanges(ent *entity.Entity) (moved, drops, adds []SchemaChange) {
	safeTable, err := query.SafeIdent(ent.GetTable())
	if err != nil {
		return nil, nil, nil
	}
	var desired []string
	for _, idx := range entityIndices(ent) {
		desired = append(desired, indexDDL(g.dialect, safeTable, idx))
	}
	for _, c := range diffTableIndices(ent.GetName(), safeTable, desired, lookupFoldVal(g.prev.Indices, ent.GetTable())) {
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

func (g *generation) nameMoves(table, index string) bool {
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

// releasedIndexNames drops the indexes of tables that go whose names the
// plan puts on another table: that table comes first.
func (g *generation) releasedIndexNames() []SchemaChange {
	var out []SchemaChange
	for _, table := range g.goingTables() {
		out = append(out, g.releasedIndexes(table)...)
	}
	return out
}

func (g *generation) releasedIndexes(table string) []SchemaChange {
	var out []SchemaChange
	for _, ddl := range lookupFoldVal(g.prev.Indices, table) {
		if name, err := query.SafeIdent(parseIndexName(ddl)); err == nil && g.nameMoves(table, name) {
			out = append(out, SchemaChange{
				Summary: fmt.Sprintf("%s: release index name %s", table, name),
				SQL:     dropIndexSQL(table, name), Down: ddl, Destructive: true,
			})
		}
	}
	return out
}

func (g *generation) goingTables() []string {
	return slices.DeleteFunc(slices.Sorted(maps.Keys(g.prev.Tables)), g.declares)
}

func retypedTables(changes []SchemaChange, dialect Dialect) map[string]bool {
	retyped := map[string]bool{}
	for _, c := range changes {
		for _, name := range c.pgRetypes {
			retyped[strings.ToLower(name)], retyped[tableKey(dialect, name)] = true, true
		}
	}
	return retyped
}

func (g *generation) checkRebuilds(changes []SchemaChange) error {
	var rebuilt []*entity.Entity
	g.creates = map[string]SchemaChange{}
	for _, c := range changes {
		if c.sqliteRebuildOf != "" {
			rebuilt = append(rebuilt, g.all[c.sqliteRebuildOf])
		}
		if table, ok := createdTable(c.SQL); ok {
			g.creates[tableKey(g.dialect, table)] = c
		}
	}
	for _, check := range []func(*entity.Entity, []*entity.Entity) error{g.checkStranded, g.checkMutating, g.checkReferenced} {
		for _, ent := range rebuilt {
			if err := check(ent, rebuilt); err != nil {
				return fmt.Errorf("%s: %w", ent.GetName(), g.thenByHand(err, ent.GetTable()))
			}
		}
	}
	return nil
}

func (g *generation) checkStranded(ent *entity.Entity, rebuilt []*entity.Entity) error {
	oldKey := lookupFoldVal(g.prev.PrimaryKeys, ent.GetTable())
	renames := renamesApplied(ent, lookupFoldVal(g.prev.Tables, ent.GetTable()))
	refs := recordedReferencesOnto(g.dialect, g.prev.TableDDL, ent.GetTable())
	var stranded []string
	for _, t := range slices.Sorted(maps.Keys(refs)) {
		if !g.declares(t) || slices.ContainsFunc(rebuilt, func(r *entity.Entity) bool { return strings.EqualFold(r.GetTable(), t) }) {
			continue
		}
		if slices.ContainsFunc(refs[t], func(cols []string) bool { return strandsReference(ent, oldKey, renamedColumns(cols, renames)) }) {
			stranded = append(stranded, t)
		}
	}
	if len(stranded) > 0 {
		return strandedReferrersError(ent.GetTable(), oldKey, ent.KeyColumns(), stranded, "this migration rebuilds no table but the ones whose columns change")
	}
	return nil
}

func (g *generation) checkMutating(ent *entity.Entity, _ []*entity.Entity) error {
	refs := slices.DeleteFunc(mutatingFKReferrers(ent, g.all), g.createsHere)
	for _, t := range snapshotMutatingReferrers(g.dialect, g.prev, ent.GetTable()) {
		if g.declares(t) && !strings.EqualFold(t, ent.GetTable()) && !keyHas(refs, t) {
			refs = append(refs, t)
		}
	}
	if len(refs) == 0 {
		return nil
	}
	sort.Strings(refs)
	return refuseRebuild("the ON DELETE CASCADE / SET NULL foreign keys in %s would delete or unlink their rows", refs)
}

// createsHere reports a table this file creates. Its absence from the
// snapshot does not make it empty: boot creates tables the snapshot never
// records, so guardNewReferrers has the file check for rows before the DROP.
// An Unmanaged table is created by no file and is never exempt.
func (g *generation) createsHere(table string) bool {
	_, created := g.creates[tableKey(g.dialect, table)]
	return created && len(lookupFoldVal(g.prev.Tables, table)) == 0
}

const createTablePrefix = "CREATE TABLE IF NOT EXISTS "

func createdTable(stmt string) (string, bool) {
	rest, ok := strings.CutPrefix(strings.TrimSpace(stmt), createTablePrefix)
	if !ok {
		return "", false
	}
	name, _, ok := strings.Cut(rest, " (")
	return strings.ReplaceAll(name, `"`, ""), ok
}

// guardNewReferrers puts, before each SQLite rebuild, the checks only the
// database can answer, since DROP TABLE would delete or unlink the rows of an
// ON DELETE CASCADE or SET NULL foreign key. One fails the file when a table
// the migrations did not make holds such a key to the rebuilt table. Then, for every
// table this file creates that holds one, come its CREATE TABLE and a
// statement that fails the file when it holds a row.
func (g *generation) guardNewReferrers(changes []SchemaChange) []SchemaChange {
	out := make([]SchemaChange, 0, len(changes))
	for _, c := range changes {
		if c.sqliteRebuildOf != "" {
			out = append(out, g.rebuildGuards(g.all[c.sqliteRebuildOf])...)
		}
		out = append(out, c)
	}
	return out
}

func (g *generation) rebuildGuards(ent *entity.Entity) []SchemaChange {
	out := []SchemaChange{handMadeReferrerGuard(ent.GetTable(), g.madeByMigrations())}
	for _, r := range mutatingFKReferrers(ent, g.all) {
		if g.createsHere(r) && !strings.EqualFold(r, ent.GetTable()) {
			out = append(out, g.creates[tableKey(g.dialect, r)], rebuildGuard(r, ent.GetTable()))
		}
	}
	return out
}

// rebuildGuard fails with its constraint's name, which SQLite prints, when
// child holds a row. SQLite has no statement that raises outside a trigger.
func rebuildGuard(child, parent string) SchemaChange {
	return guardChange(
		fmt.Sprintf("%s: stop if it holds rows, before %s is rebuilt", child, parent),
		fmt.Sprintf("%s already holds rows and rebuilding %s would delete or unlink them, so write this migration by hand", child, parent),
		"SELECT count(*) FROM "+ddlIdent(child))
}

// madeByMigrations is the tables the migrations make: every declared table
// and pivot but an Unmanaged entity's own table, which is written by hand.
func (g *generation) madeByMigrations() []string {
	byHand := map[string]bool{}
	for _, ent := range g.all {
		if ent.Config.Unmanaged {
			byHand[tableKey(g.dialect, ent.GetTable())] = true
		}
	}
	return slices.DeleteFunc(declaredTableNames(g.all), func(t string) bool { return byHand[tableKey(g.dialect, t)] })
}

// handMadeReferrerGuard fails when a table outside made, one written by hand
// or by a battery, holds an ON DELETE CASCADE, SET NULL or SET DEFAULT
// foreign key to parent. Neither the registry nor the snapshot knows that
// key: an Unmanaged entity declares a relation, and its table says what
// happens on delete.
func handMadeReferrerGuard(parent string, declared []string) SchemaChange {
	schema, base := splitTable(parent)
	known := make([]string, 0, len(declared))
	for _, t := range declared {
		known = append(known, sqlText(strings.ToLower(tableBase(t))))
	}
	fkList := "pragma_foreign_key_list(m.name)"
	if schema != "" {
		fkList = "pragma_foreign_key_list(m.name, " + sqlText(schema) + ")"
	}
	return guardChange(
		fmt.Sprintf("%s: stop if a table the migrations did not make would lose or unlink rows when it is rebuilt", parent),
		fmt.Sprintf("a table the migrations did not make holds an ON DELETE CASCADE, SET NULL or SET DEFAULT foreign key to %s, and rebuilding %s would delete or unlink its rows, so write this migration by hand", parent, parent),
		"SELECT count(*) FROM "+sqliteMaster(parent)+" m JOIN "+fkList+" f WHERE m.type = 'table' AND lower(f.\"table\") = "+sqlText(strings.ToLower(base))+
			" AND upper(f.on_delete) IN ('CASCADE', 'SET NULL', 'SET DEFAULT') AND lower(m.name) NOT IN ("+strings.Join(known, ", ")+")")
}

const rebuildGuardTable = "gofastr_rebuild_guard"

func guardChange(summary, why, count string) SchemaChange {
	//gofastr:allow(quoteident) why is a human-readable SQLite CHECK constraint message, not a folded DB identifier
	constraint := query.QuoteIdent(why)
	return SchemaChange{
		Summary: summary,
		SQL: joinStatements([]string{
			fmt.Sprintf("CREATE TEMP TABLE %s (n INTEGER CONSTRAINT %s CHECK (n = 0))", rebuildGuardTable, constraint),
			"INSERT INTO " + rebuildGuardTable + " " + count,
			"DROP TABLE " + rebuildGuardTable,
		}),
		irreversible: true,
	}
}

func sqlText(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

// checkReferenced counts, beside the recorded foreign keys, the ones that
// ent and the tables rebuilt before it hold by the time ent's is dropped.
func (g *generation) checkReferenced(ent *entity.Entity, rebuilt []*entity.Entity) error {
	refs := g.referrers(ent.GetTable())
	if slices.ContainsFunc(lookupFoldVal(g.recorded.fks, ent.GetTable()), func(l liveFK) bool {
		return strings.EqualFold(l.refTable, ent.GetTable()) && canonicalOnDelete(l.onDelete) == string(entity.OnDeleteRestrict)
	}) {
		refs = append(refs, ent.GetTable())
	}
	for _, r := range rebuilt[:slices.Index(rebuilt, ent)+1] {
		if slices.ContainsFunc(g.relations[r], func(fk declaredFK) bool { return sameTable(fk.target, ent) }) && !slices.Contains(refs, r.GetTable()) {
			refs = append(refs, r.GetTable())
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
		"or apply it with ApplySchemaDiffWithOptions, which turns foreign keys off for the rebuild", strings.Join(refs, ", "))
}

func (g *generation) thenByHand(err error, table string) error {
	tables := strings.Join(slices.Concat(g.prev.byHand, []string{table}), ",")
	return fmt.Errorf("%w; once your own migration makes the table what the app declares, run migrate generate with --by-hand=%s", err, tables)
}

func (g *generation) tableDrops() ([]SchemaChange, error) {
	dropped := sortDroppedTables(g.dialect, g.goingTables(), g.prev.TableDDL)
	for _, table := range dropped {
		if kept := slices.DeleteFunc(g.referrers(table), func(r string) bool { return !g.declares(r) }); len(kept) > 0 {
			return nil, fmt.Errorf("%s: cannot drop table while kept tables %s reference it; remove their foreign keys in a separate migration first", table, strings.Join(kept, ", "))
		}
		if _, err := query.SafeIdent(table); err != nil {
			return nil, fmt.Errorf("generate: invalid table name %q: %w", table, err)
		}
	}
	var out []SchemaChange
	for i, table := range dropped {
		later := dropped[i+1:]
		if g.dialect == DialectPostgres && slices.ContainsFunc(g.referrers(table), func(r string) bool { return slices.Contains(later, r) }) {
			return append(out, g.dropCircle(dropped[i:])), nil
		}
		out = append(out, SchemaChange{
			Summary:     fmt.Sprintf("%s: drop table", table),
			SQL:         fmt.Sprintf("DROP TABLE IF EXISTS %s", ddlIdent(table)),
			Down:        joinStatements(append([]string{g.recordedTable(table)}, lookupFoldVal(g.prev.Indices, table)...)),
			Destructive: true,
		})
	}
	return out, nil
}

func (g *generation) referrers(table string) []string {
	return slices.Sorted(maps.Keys(recordedReferencesOnto(g.dialect, g.prev.TableDDL, table)))
}

func (g *generation) recordedTable(table string) string {
	if ddl := lookupFoldVal(g.prev.TableDDL, table); ddl != "" {
		if g.dialect == DialectPostgres {
			ddl, _ = withoutForeignKeysOnto(ddl, table, g.changesFirst)
		}
		return ddl
	}
	return recreateTableSQL(table, lookupFoldVal(g.prev.Tables, table))
}

func (g *generation) dropCircle(tables []string) SchemaChange {
	var creates, later []string
	for _, table := range tables {
		ddl, fks := withoutForeignKeysOnto(g.recordedTable(table), table, func(ref string) bool {
			return slices.ContainsFunc(tables, func(t string) bool { return t != table && refersTo(g.dialect, table, ref, t) })
		})
		creates = append(append(creates, ddl), lookupFoldVal(g.prev.Indices, table)...)
		later = append(later, fks...)
	}
	return SchemaChange{
		Summary:     strings.Join(tables, ", ") + ": drop tables",
		SQL:         "DROP TABLE IF EXISTS " + strings.Join(ddlIdents(tables), ", "),
		Down:        joinStatements(append(creates, later...)),
		Destructive: true,
	}
}

var reForeignKeyDef = lazyre.Pattern{Expr: `^FOREIGN KEY \(([^)]*)\) REFERENCES ([^\s(]+)\s*\(([^)]*)\)(?: ON DELETE (.+))?$`}

// withoutForeignKeysOnto takes the foreign keys onto the tables that waits
// names out of a recorded CREATE TABLE, and returns what adds each later.
func withoutForeignKeysOnto(ddl, table string, waits func(ref string) bool) (string, []string) {
	head, defs, ok := recordedDefs(ddl)
	if !ok {
		return ddl, nil
	}
	var fks []declaredFK
	for _, def := range defs {
		if m := reForeignKeyDef.FindStringSubmatch(def); m != nil {
			fks = append(fks, declaredFK{cols: ddlColumns(m[1])})
		}
	}
	names := keysByName(table, fks)
	var later []string
	defs = slices.DeleteFunc(defs, func(def string) bool {
		m := reForeignKeyDef.FindStringSubmatch(def)
		if m == nil || !waits(unquoteDDLIdent(m[2])) {
			return false
		}
		add, _ := addForeignKeySQL(table, circleKeyName(table, ddlColumns(m[1]), names), def)
		later = append(later, add)
		return true
	})
	return head + " (\n\t" + strings.Join(defs, ",\n\t") + "\n)", later
}

func joinStatements(stmts []string) string {
	trimmed := make([]string, len(stmts))
	for i, s := range stmts {
		trimmed[i] = normDDL(s)
	}
	return strings.Join(trimmed, ";\n")
}

func (g *generation) keepLegacyReferences(changes []SchemaChange) (bool, error) {
	rebuilds := false
	for i, c := range changes {
		if c.sqliteRebuildOf == "" {
			continue
		}
		rebuilds = true
		table := g.all[c.sqliteRebuildOf].GetTable()
		qtable, err := query.SafeIdent(table)
		if err != nil {
			return false, fmt.Errorf("generate: invalid table name %q: %w", table, err)
		}
		rename := sqliteRebuildRename(qtable)
		changes[i].SQL = strings.Replace(c.SQL, rename, "PRAGMA legacy_alter_table=ON;\n"+rename+";\nPRAGMA legacy_alter_table=OFF", 1)
	}
	return rebuilds, nil
}

func withoutRepeats(changes []SchemaChange) []SchemaChange {
	seen := make(map[string]int, len(changes))
	out := make([]SchemaChange, 0, len(changes))
	for _, c := range changes {
		norm := normDDL(c.SQL)
		if i, ok := seen[norm]; ok && norm != "" {
			out[i].irreversible = out[i].irreversible || c.irreversible
			continue
		}
		seen[norm] = len(out)
		out = append(out, c)
	}
	return out
}

func renderChanges(changes []SchemaChange) (up, down string) {
	if len(changes) == 0 {
		return "", ""
	}
	ups := make([]string, len(changes))
	for i, c := range changes {
		ups[i] = c.SQL
	}
	up = joinStatements(ups) + ";"
	if slices.ContainsFunc(changes, func(c SchemaChange) bool { return c.irreversible }) {
		return up, ""
	}
	var downs []string
	for _, c := range slices.Backward(changes) {
		if strings.TrimSpace(c.Down) != "" {
			downs = append(downs, c.Down)
		}
	}
	if len(downs) == 0 {
		return up, ""
	}
	return up, joinStatements(downs) + ";"
}
