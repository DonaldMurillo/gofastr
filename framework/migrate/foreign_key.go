package migrate

import (
	"context"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/core/query"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/internal/asciicase"
)

// liveFK is one foreign key as the database records it.
type liveFK struct {
	name     string
	cols     []string
	refTable string
	refCols  []string
	onDelete string

	refSchema  string
	refCurrent bool
}

// canonicalRefTables renames each live foreign key's columns, referenced
// table and referenced columns to the spelling the declarations use.
func canonicalRefTables(fks map[string][]liveFK, all map[string]*entity.Entity, dialect Dialect) {
	names := slices.Sorted(maps.Keys(all))
	for _, table := range slices.Sorted(maps.Keys(fks)) {
		list := fks[table]
		child := entityForTable(all, table)
		for i := range list {
			if child != nil {
				list[i].cols = uncutKey(child, list[i].cols, dialect)
			}
			for _, n := range names {
				if e := all[n]; !e.Config.Unmanaged && refIsTable(list[i], e.GetTable(), dialect) {
					list[i].refTable = e.GetTable()
					list[i].refCols = uncutKey(e, list[i].refCols, dialect)
					break
				}
			}
		}
	}
}

func refIsTable(fk liveFK, table string, dialect Dialect) bool {
	schema, name := splitTable(table)
	if dialect != DialectPostgres {
		return strings.EqualFold(tableBase(fk.refTable), name)
	}
	if !strings.EqualFold(tableBase(fk.refTable), pgIdentCut(name)) {
		return false
	}
	if schema == "" {
		return fk.refCurrent
	}
	return strings.EqualFold(pgIdentCut(schema), fk.refSchema)
}

func canonicalOnDelete(a string) string {
	a = strings.ToUpper(strings.TrimSpace(a))
	if a == "" {
		return string(entity.OnDeleteNoAction)
	}
	return a
}

// sameForeignKey reports whether a live and a declared foreign key have the
// same referenced table, column pairs in any order, and ON DELETE action.
func sameForeignKey(l liveFK, d declaredFK) bool {
	if !strings.EqualFold(l.refTable, d.refTable) || len(l.cols) != len(d.cols) || len(l.refCols) != len(l.cols) {
		return false
	}
	if canonicalOnDelete(l.onDelete) != canonicalOnDelete(string(d.onDelete)) {
		return false
	}
	type pair struct{ col, ref string }
	pairs := make(map[pair]bool, len(l.cols))
	for i := range l.cols {
		pairs[pair{strings.ToLower(l.cols[i]), strings.ToLower(l.refCols[i])}] = true
	}
	for i := range d.cols {
		if !pairs[pair{strings.ToLower(d.cols[i]), strings.ToLower(d.refCols[i])}] {
			return false
		}
	}
	return true
}

func describeFK(cols []string, refTable string, refCols []string) string {
	return fmt.Sprintf("(%s) → %s(%s)", strings.Join(cols, ", "), refTable, strings.Join(refCols, ", "))
}

// readLiveForeignKeysQ returns the foreign keys each table holds.
func readLiveForeignKeysQ(ctx context.Context, q queryer, tables []string, dialect Dialect) (map[string][]liveFK, error) {
	out := make(map[string][]liveFK, len(tables))
	if len(tables) == 0 {
		return out, nil
	}
	if dialect == DialectPostgres {
		return readLiveForeignKeysPostgres(ctx, q, tables)
	}
	for _, table := range tables {
		pragma, err := sqlitePragma("foreign_key_list", table)
		if err != nil {
			return nil, err
		}
		rows, err := q.QueryContext(ctx, pragma)
		if err != nil {
			return nil, fmt.Errorf("read foreign keys of %s: %w", table, err)
		}
		byID := map[int]*liveFK{}
		var ids []int
		for rows.Next() {
			var (
				id, seq                         int
				ref, from                       string
				to                              *string
				onUpdate, onDelete, matchClause string
			)
			if err := rows.Scan(&id, &seq, &ref, &from, &to, &onUpdate, &onDelete, &matchClause); err != nil {
				rows.Close()
				return nil, err
			}
			fk, ok := byID[id]
			if !ok {
				fk = &liveFK{refTable: ref, onDelete: canonicalOnDelete(onDelete)}
				byID[id] = fk
				ids = append(ids, id)
			}
			fk.cols = append(fk.cols, from)
			if to != nil {
				fk.refCols = append(fk.refCols, *to)
			}
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, err
		}
		slices.Sort(ids)
		for _, id := range ids {
			fk := *byID[id]
			if len(fk.refCols) == 0 {
				keys, err := readLiveKeysQ(ctx, q, []string{fk.refTable}, dialect)
				if err != nil {
					return nil, fmt.Errorf("read the key %s.%v references: %w", table, fk.cols, err)
				}
				fk.refCols = keys[fk.refTable].cols
			}
			out[table] = append(out[table], fk)
		}
	}
	return out, nil
}

func readLiveForeignKeysPostgres(ctx context.Context, q queryer, tables []string) (map[string][]liveFK, error) {
	refs, args := pgTableRefs(tables)
	rows, err := q.QueryContext(ctx, fmt.Sprintf(`
		SELECT t.i, con.conname, rn.nspname, rn.nspname = current_schema(), rc.relname,
			a.attname, ra.attname, con.confdeltype
		FROM %s
		JOIN pg_namespace n ON n.nspname = coalesce(t.s, current_schema())
		JOIN pg_class c ON c.relnamespace = n.oid AND c.relname = t.n
		JOIN pg_constraint con ON con.conrelid = c.oid AND con.contype = 'f'
		JOIN pg_class rc ON rc.oid = con.confrelid
		JOIN pg_namespace rn ON rn.oid = rc.relnamespace
		CROSS JOIN LATERAL unnest(con.conkey, con.confkey) WITH ORDINALITY AS k(attnum, refattnum, ord)
		JOIN pg_attribute a ON a.attrelid = con.conrelid AND a.attnum = k.attnum
		JOIN pg_attribute ra ON ra.attrelid = con.confrelid AND ra.attnum = k.refattnum
		ORDER BY t.i, con.conname, k.ord
	`, refs), args...)
	if err != nil {
		return nil, fmt.Errorf("read foreign keys: %w", err)
	}
	defer rows.Close()
	out := make(map[string][]liveFK, len(tables))
	for rows.Next() {
		var i int
		var current bool
		var name, refSchema, ref, col, refCol, action string
		if err := rows.Scan(&i, &name, &refSchema, &current, &ref, &col, &refCol, &action); err != nil {
			return nil, err
		}
		table := tables[i]
		fks := out[table]
		if n := len(fks); n == 0 || fks[n-1].name != name {
			refTable := ref
			if !current {
				refTable = refSchema + "." + ref
			}
			fks = append(fks, liveFK{name: name, refTable: refTable, refSchema: refSchema, refCurrent: current, onDelete: postgresDeleteAction(action)})
		}
		last := &fks[len(fks)-1]
		last.cols = append(last.cols, col)
		last.refCols = append(last.refCols, refCol)
		out[table] = fks
	}
	return out, rows.Err()
}

func postgresDeleteAction(code string) string {
	switch code {
	case "r":
		return string(entity.OnDeleteRestrict)
	case "c":
		return string(entity.OnDeleteCascade)
	case "n":
		return string(entity.OnDeleteSetNull)
	case "d":
		return "SET DEFAULT"
	}
	return string(entity.OnDeleteNoAction)
}

// deferredKeys is the foreign keys a run adds after every table's own changes.
// place is each entity's position in the order Postgres creates the tables in:
// a foreign key onto a table created later cannot be in the CREATE TABLE.
type deferredKeys struct {
	place   map[*entity.Entity]int
	changes []SchemaChange
}

func newDeferredKeys(ordered []*entity.Entity, dialect Dialect) deferredKeys {
	place := map[*entity.Entity]int{}
	if dialect == DialectPostgres {
		for i, ent := range ordered {
			place[ent] = i
		}
	}
	return deferredKeys{place: place}
}

func (k *deferredKeys) list() *[]SchemaChange {
	if k == nil {
		return nil
	}
	return &k.changes
}

func (k *deferredKeys) waits(ent *entity.Entity, fk declaredFK) bool {
	return k != nil && k.place[fk.target] > k.place[ent]
}

func (k *deferredKeys) add(ent *entity.Entity, qtable string, fk declaredFK) {
	c := addKeyChange(ent, qtable, fk, nil)
	c.SQL = addClauseOnceSQL(qtable, fk)
	c.Down = dropForeignKeysSQL(qtable, fk.refTable, fk.cols)
	k.changes = append(k.changes, c)
}

// fkDiffEnv carries what the foreign-key comparison needs beyond the one
// table.
type fkDiffEnv struct {
	fks             map[string][]liveFK
	tables          map[string]map[string]string
	keyChanged      map[string][]string
	deferred        deferredKeys
	deferredNotNull map[string][]string
	uniques         map[string][]string
	staleUniques    map[string][]string
	tableDDL        map[string]string
	indexed         map[string]map[string]bool
	addedRefs       map[string]map[string]string
	rebuildFKs      map[string]bool
}

func entityForTable(all map[string]*entity.Entity, table string) *entity.Entity {
	for _, name := range slices.Sorted(maps.Keys(all)) {
		if e := all[name]; !e.Config.Unmanaged && strings.EqualFold(e.GetTable(), table) {
			return e
		}
	}
	return nil
}

// waitsForKey reports whether a table after ent's gets the key fk references,
// as a new table or by a change.
func (env *fkDiffEnv) waitsForKey(ent *entity.Entity, fk declaredFK) bool {
	_, changed := env.keyChanged[strings.ToLower(fk.refTable)]
	return env.deferred.waits(ent, fk) && (changed || len(lookupTableCols(env.tables, fk.refTable)) == 0)
}

// foreignKeyChanges compares an existing table's live foreign keys with the
// declared ones: constraint changes on Postgres, only whether they differ on
// SQLite.
func foreignKeyChanges(ent *entity.Entity, all map[string]*entity.Entity, dialect Dialect, qtable string, env *fkDiffEnv, renameNewByOld map[string]string) (changes []SchemaChange, differ bool, err error) {
	declared, err := declaredForeignKeys(ent, all)
	if err != nil {
		return nil, false, err
	}
	missing, stale := unmatchedKeys(env.keysToCompare(ent, all, declared, renameNewByOld), declared)
	if len(missing) == 0 && len(stale) == 0 {
		return nil, false, nil
	}
	if dialect != DialectPostgres {
		return nil, true, nil
	}
	for _, d := range missing {
		if env.waitsForKey(ent, d) {
			env.deferred.add(ent, qtable, d)
			continue
		}
		replaces := func(l liveFK) bool {
			return strings.EqualFold(l.refTable, d.refTable) && sameColumnSet(l.cols, d.cols)
		}
		var replaced []liveFK
		for _, l := range stale {
			if replaces(l) {
				replaced = append(replaced, l)
			}
		}
		stale = slices.DeleteFunc(stale, replaces)
		changes = append(changes, addKeyChange(ent, qtable, d, replaced))
	}
	for _, l := range stale {
		changes = append(changes, SchemaChange{
			Summary:      fmt.Sprintf("%s: drop foreign key %s (destructive: no relation declares it)", ent.GetName(), describeFK(l.cols, l.refTable, l.refCols)),
			SQL:          dropConstraintSQL(qtable, l.name),
			Destructive:  true,
			irreversible: true,
		})
	}
	return changes, true, nil
}

// keysToCompare is the live foreign keys of ent's table, renames applied; the
// ones a changed key of their parent re-adds count as live already.
func (env *fkDiffEnv) keysToCompare(ent *entity.Entity, all map[string]*entity.Entity, declared []declaredFK, renames map[string]string) []liveFK {
	var live []liveFK
	for _, fk := range lookupFKsCase(env.fks, ent.GetTable()) {
		fk = env.renamedKey(fk, all, renames)
		old, rekeyed := env.keyChanged[strings.ToLower(fk.refTable)]
		if rekeyed && sameColumnSet(fk.refCols, old) && slices.ContainsFunc(declared, func(d declaredFK) bool {
			return strings.EqualFold(d.refTable, fk.refTable) && sameColumnSet(d.cols, fk.cols)
		}) {
			continue
		}
		live = append(live, fk)
	}
	for _, d := range declared {
		if len(env.keyChanged[strings.ToLower(d.refTable)]) > 0 {
			live = append(live, liveFK{cols: d.cols, refTable: d.refTable, refCols: d.refCols, onDelete: canonicalOnDelete(string(d.onDelete))})
		}
	}
	return live
}

func (env *fkDiffEnv) renamedKey(fk liveFK, all map[string]*entity.Entity, renames map[string]string) liveFK {
	fk.cols = renamedColumns(fk.cols, renames)
	fk.refCols = env.renamedCols(fk.refTable, fk.refCols, all)
	return fk
}

func (env *fkDiffEnv) renamedCols(table string, cols []string, all map[string]*entity.Entity) []string {
	ent := entityForTable(all, table)
	if ent == nil {
		return cols
	}
	return renamedColumns(cols, renamesApplied(ent, lookupTableCols(env.tables, table)))
}

func unmatchedKeys(live []liveFK, declared []declaredFK) (missing []declaredFK, stale []liveFK) {
	for _, d := range declared {
		if !slices.ContainsFunc(live, func(l liveFK) bool { return sameForeignKey(l, d) }) {
			missing = append(missing, d)
		}
	}
	for _, l := range live {
		if !slices.ContainsFunc(declared, func(d declaredFK) bool { return sameForeignKey(l, d) }) {
			stale = append(stale, l)
		}
	}
	return missing, stale
}

func addKeyChange(ent *entity.Entity, qtable string, d declaredFK, replaced []liveFK) SchemaChange {
	var stmts, from []string
	for _, l := range replaced {
		stmts = append(stmts, dropConstraintSQL(qtable, l.name))
		from = append(from, describeFK(l.cols, l.refTable, l.refCols))
	}
	summary := fmt.Sprintf("%s: add foreign key %s", ent.GetName(), describeFK(d.cols, d.refTable, d.refCols))
	if len(from) > 0 {
		summary = fmt.Sprintf("%s: change foreign key %s → %s", ent.GetName(), strings.Join(from, ", "), describeFK(d.cols, d.refTable, d.refCols))
	}
	if d.onDelete != "" {
		summary += " ON DELETE " + string(d.onDelete)
	}
	return SchemaChange{
		Summary:      summary + " (fails if existing rows violate it)",
		SQL:          strings.Join(append(stmts, addClauseSQL(qtable, d.clause(DialectPostgres))), ";\n"),
		irreversible: len(from) > 0,
	}
}

func addClauseSQL(qtable, clause string) string {
	return fmt.Sprintf("ALTER TABLE %s ADD %s", ddlIdent(qtable), clause)
}

// addClauseOnceSQL adds fk after dropping the ones it repeats, since a key
// change or an earlier boot can have added it.
func addClauseOnceSQL(qtable string, fk declaredFK) string {
	return dropForeignKeysSQL(qtable, fk.refTable, fk.cols) + ";\n" + addClauseSQL(qtable, fk.clause(DialectPostgres))
}

func dropConstraintSQL(qtable, name string) string {
	//gofastr:allow(quoteident) name was read from pg_constraint with its case kept
	return fmt.Sprintf("ALTER TABLE %s DROP CONSTRAINT IF EXISTS %s", ddlIdent(qtable), query.QuoteIdent(name))
}

// retypedKeyChanges drops the live foreign keys onto a column whose type
// changes, to run before the table changes, and puts the declared ones back,
// to run after them. A key change puts back the ones onto its table itself.
func (env *fkDiffEnv) retypedKeyChanges(all map[string]*entity.Entity) (dropped, added []SchemaChange, err error) {
	for _, child := range slices.Sorted(maps.Keys(env.fks)) {
		ent := entityForTable(all, child)
		if ent == nil {
			continue
		}
		qchild, err := query.SafeIdent(ent.GetTable())
		if err != nil {
			return nil, nil, fmt.Errorf("invalid table name %q: %w", child, err)
		}
		declared, err := declaredForeignKeys(ent, all)
		if err != nil {
			return nil, nil, err
		}
		renames := renamesApplied(ent, uncutLiveColumns(ent, env.tables[child], DialectPostgres))
		for _, fk := range env.fks[child] {
			out, in := env.retypedKeyChange(ent, qchild, fk, declared, all, renames)
			dropped, added = append(dropped, out...), append(added, in...)
		}
	}
	return dropped, added, nil
}

func (env *fkDiffEnv) retypedKeyChange(ent *entity.Entity, qchild string, fk liveFK, declared []declaredFK, all map[string]*entity.Entity, renames map[string]string) (dropped, added []SchemaChange) {
	parent := entityForTable(all, fk.refTable)
	if parent == nil || !retypesUnder(parent, all, env.tables[parent.GetTable()], fk.refCols) {
		return nil, nil
	}
	was := declaredFK{cols: fk.cols, refTable: fk.refTable, refCols: fk.refCols, onDelete: entity.OnDeleteAction(fk.onDelete)}
	dropped = []SchemaChange{{
		Summary: fmt.Sprintf("%s: release foreign key %s", ent.GetName(), describeFK(fk.cols, fk.refTable, fk.refCols)),
		SQL:     dropConstraintSQL(qchild, fk.name),
		Down:    addClauseSQL(qchild, was.clause(DialectPostgres)),
	}}
	now := env.renamedKey(fk, all, renames)
	i := slices.IndexFunc(declared, func(d declaredFK) bool { return sameForeignKey(now, d) })
	if _, rekeyed := env.keyChanged[strings.ToLower(fk.refTable)]; i < 0 || rekeyed {
		return dropped, nil
	}
	return dropped, []SchemaChange{{
		Summary: fmt.Sprintf("%s: restore foreign key %s", ent.GetName(), describeFK(now.cols, now.refTable, now.refCols)),
		SQL:     addClauseSQL(qchild, declared[i].clause(DialectPostgres)),
		Down:    dropForeignKeysSQL(qchild, parent.GetTable(), now.cols),
	}}
}

// retypesUnder reports whether one of cols, columns of ent's table as live
// has it, changes to a type Postgres does not compare with the old one, so
// that no foreign key can hold it to a column still, or already, changed.
func retypesUnder(ent *entity.Entity, all map[string]*entity.Entity, live map[string]string, cols []string) bool {
	live = uncutLiveColumns(ent, live, DialectPostgres)
	family := func(t string) string { return typeFamily(canonicalType(t, DialectPostgres)) }
	for i, name := range renamedColumns(cols, renamesApplied(ent, live)) {
		f, ok := declaredField(ent, name)
		was := lookupStringCase(live, cols[i])
		if ok && was != "" && f.RawType == "" && family(was) != family(columnSQLType(ent, f, all, DialectPostgres)) {
			return true
		}
	}
	return false
}

func hasColumns(set map[string]string, cols []string) bool {
	for _, c := range cols {
		found := false
		for k := range set {
			if strings.EqualFold(k, c) {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

func sameColumnSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for _, c := range a {
		if !keyHas(b, c) {
			return false
		}
	}
	return true
}

func lookupFKsCase(m map[string][]liveFK, table string) []liveFK {
	if fks, ok := m[table]; ok {
		return fks
	}
	for k, fks := range m {
		if strings.EqualFold(k, table) {
			return fks
		}
	}
	return nil
}

// incomingFKs is what a Postgres key change needs about the foreign keys
// onto its table.
type incomingFKs struct {
	children []string
	keep     []string
	readd    []string
	deferred []SchemaChange
}

// fkKeepKey identifies a foreign key by its child table and sorted
// lower-case column set, each name as Postgres cuts it.
func fkKeepKey(table string, cols []string) string {
	schema, name := splitTable(asciicase.Lower(table))
	if name = pgIdentCut(name); schema != "" {
		name = pgIdentCut(schema) + "." + name
	}
	return name + ":" + fkColumns(cols)
}

func fkColumns(cols []string) string {
	low := make([]string, len(cols))
	for i, c := range cols {
		low[i] = pgIdentCut(asciicase.Lower(strings.Trim(strings.TrimSpace(c), `"`)))
	}
	slices.Sort(low)
	return strings.Join(low, ",")
}

const fkColumnsSQL = `(SELECT string_agg(lower(a.attname), ',' ORDER BY lower(a.attname)) FROM unnest(con.conkey) AS k(n)
				JOIN pg_attribute a ON a.attrelid = con.conrelid AND a.attnum = k.n)`

var reFKReferenceCols = regexp.MustCompile(`(?i)\bREFERENCES\s+("?[a-zA-Z0-9_]+"?(?:\."?[a-zA-Z0-9_]+"?)*)\s*(?:\(([^)]*)\))?`)

// recordedReferencesOnto lists, per table, the column lists of the foreign
// keys onto table in the snapshot's CREATE TABLEs; an empty list references
// the key.
func recordedReferencesOnto(dialect Dialect, tableDDL map[string]string, table string) map[string][][]string {
	out := map[string][][]string{}
	for _, name := range slices.Sorted(maps.Keys(tableDDL)) {
		if strings.EqualFold(name, table) {
			continue
		}
		for _, m := range reFKReferenceCols.FindAllStringSubmatch(ddlWithoutLiterals(tableDDL[name]), -1) {
			if !refersTo(dialect, name, unquoteDDLIdent(m[1]), table) {
				continue
			}
			out[name] = append(out[name], splitKeyColumns(m[2]))
		}
	}
	return out
}

var reForeignKeyClause = regexp.MustCompile(`(?i)\bFOREIGN KEY \(([^)]*)\) REFERENCES ("?[a-zA-Z0-9_]+"?(?:\."?[a-zA-Z0-9_]+"?)*)\s*\(([^)]*)\)(?: ON DELETE (CASCADE|SET NULL|RESTRICT|NO ACTION))?`)

type recordedFK struct {
	clause, ref, onDelete string
	cols, refCols         []string
}

func recordedForeignKeys(ddl string) []recordedFK {
	var out []recordedFK
	for _, m := range reForeignKeyClause.FindAllStringSubmatch(ddlWithoutLiterals(ddl), -1) {
		out = append(out, recordedFK{clause: m[0], cols: splitKeyColumns(m[1]), ref: unquoteDDLIdent(m[2]), refCols: splitKeyColumns(m[3]), onDelete: m[4]})
	}
	return out
}

func splitKeyColumns(list string) []string {
	var cols []string
	for _, c := range strings.Split(list, ",") {
		if c = strings.Trim(strings.TrimSpace(c), `"`); c != "" {
			cols = append(cols, c)
		}
	}
	return cols
}

// dropForeignKeysSQL renders a Postgres block that drops the foreign keys
// qtable holds, or, given its columns, the one onto parent.
func dropForeignKeysSQL(qtable, parent string, cols []string) string {
	only := ""
	if parent != "" {
		only = fmt.Sprintf(" AND con.confrelid = to_regclass(%s)\n\t\t\tAND %s = %s", quoteSQLLiteral(parent), fkColumnsSQL, quoteSQLLiteral(fkColumns(cols)))
	}
	return fmt.Sprintf(`DO $$
DECLARE fk name;
BEGIN
	FOR fk IN SELECT con.conname FROM pg_constraint con WHERE con.contype = 'f' AND con.conrelid = to_regclass(%[1]s)%[2]s LOOP
		EXECUTE format('ALTER TABLE %%s DROP CONSTRAINT %%I', to_regclass(%[1]s), fk);
	END LOOP;
END $$`, quoteSQLLiteral(qtable), only)
}

// incomingForeignKeys lists the declared foreign keys onto ent held by the
// tables in tables, entity tables and generated pivots.
func incomingForeignKeys(ent *entity.Entity, all map[string]*entity.Entity, tables map[string]map[string]string, extraKeep []string) (incomingFKs, error) {
	in := incomingFKs{keep: slices.Clone(extraKeep)}
	for _, name := range slices.Sorted(maps.Keys(all)) {
		other := all[name]
		if other.Config.Unmanaged {
			continue
		}
		cols := uncutLiveColumns(other, lookupTableCols(tables, other.GetTable()), DialectPostgres)
		if len(cols) == 0 {
			continue
		}
		fks, err := declaredForeignKeys(other, all)
		if err != nil {
			return incomingFKs{}, err
		}
		oldNames, renames := map[string]string{}, renamesApplied(other, cols)
		for o, n := range renames {
			oldNames[strings.ToLower(n)] = o
		}
		ready := maps.Clone(cols)
		maps.DeleteFunc(ready, func(c, _ string) bool {
			_, moves := renames[strings.ToLower(c)]
			return moves || retypesUnder(other, all, cols, []string{c})
		})
		if err := in.add(ent, other.GetName(), other.GetTable(), ready, oldNames, fks); err != nil {
			return incomingFKs{}, err
		}
	}
	if err := in.addPivots(ent, all, tables); err != nil {
		return incomingFKs{}, err
	}
	return in, nil
}

// add records those of fks, held by table, that reference ent; cols are the
// columns table holds as the relations need them.
func (in *incomingFKs) add(ent *entity.Entity, holder, table string, cols, oldNames map[string]string, fks []declaredFK) error {
	qchild, err := query.SafeIdent(table)
	if err != nil {
		return fmt.Errorf("invalid table name %q: %w", table, err)
	}
	for _, fk := range fks {
		if fk.target != ent {
			continue
		}
		if !slices.Contains(in.children, qchild) {
			in.children = append(in.children, qchild)
		}
		old := slices.Clone(fk.cols)
		for i, c := range fk.cols {
			if o, ok := oldNames[asciicase.Lower(c)]; ok {
				old[i] = o
			}
		}
		in.keep = append(in.keep, fkKeepKey(table, old))
		if hasColumns(cols, fk.cols) {
			in.readd = append(in.readd, addClauseSQL(qchild, fk.clause(DialectPostgres)))
			continue
		}
		in.deferred = append(in.deferred, SchemaChange{
			Summary: fmt.Sprintf("%s: add foreign key %s after the key change of %s (fails if existing rows violate it)",
				holder, describeFK(fk.cols, fk.refTable, fk.refCols), ent.GetTable()),
			SQL: addClauseOnceSQL(qchild, fk),
		})
	}
	return nil
}

func (in *incomingFKs) addPivots(ent *entity.Entity, all map[string]*entity.Entity, tables map[string]map[string]string) error {
	ordered, err := topoSortEntities(all)
	if err != nil {
		return err
	}
	for owner, rel := range generatedPivots(ordered, all) {
		cols := lookupTableCols(tables, rel.Through)
		if len(cols) == 0 {
			continue
		}
		spec, err := buildPivotSpec(owner, rel, all, DialectPostgres)
		if err != nil {
			return err
		}
		cols = uncutLiveColumns(spec.links, cols, DialectPostgres)
		fks := slices.DeleteFunc(slices.Clone(spec.fks), func(fk declaredFK) bool { return !hasColumns(cols, fk.cols) })
		if err := in.add(ent, rel.Through, rel.Through, cols, nil, fks); err != nil {
			return err
		}
	}
	return nil
}

func pivotTablesOnto(ent *entity.Entity, all map[string]*entity.Entity) ([]string, error) {
	ordered, err := topoSortEntities(all)
	if err != nil {
		return nil, err
	}
	var out []string
	for owner, rel := range generatedPivots(ordered, all) {
		if owner == ent || all[rel.Entity] == ent {
			out = append(out, rel.Through)
		}
	}
	return out, nil
}

// detachForeignKeysSQL renders a Postgres block that drops the foreign keys
// children hold onto table's primary key and fails on one not in keep.
func detachForeignKeysSQL(qtable string, children, keep []string) string {
	regs := make([]string, len(children))
	for i, c := range children {
		regs[i] = "to_regclass(" + quoteSQLLiteral(c) + ")"
	}
	keeps := make([]string, len(keep))
	for i, k := range keep {
		keeps[i] = quoteSQLLiteral(k)
	}
	return fmt.Sprintf(`DO $$
DECLARE r record;
BEGIN
	FOR r IN SELECT con.conrelid::regclass AS child, c.relname, n.nspname, con.conname,
			`+fkColumnsSQL+` AS cols
		FROM pg_constraint con JOIN pg_class c ON c.oid = con.conrelid
			JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE con.contype = 'f' AND con.confrelid = %[1]s::regclass AND con.conrelid IN (%[2]s)
			AND con.conindid = (SELECT pk.conindid FROM pg_constraint pk WHERE pk.conrelid = %[1]s::regclass AND pk.contype = 'p')
	LOOP
		IF NOT (lower(r.nspname) || '.' || lower(r.relname) || ':' || r.cols = ANY (ARRAY[%[3]s]::text[])
				OR (r.nspname = current_schema() AND lower(r.relname) || ':' || r.cols = ANY (ARRAY[%[3]s]::text[]))) THEN
			RAISE EXCEPTION 'foreign key %% on %% depends on the primary key of %% and no relation declares it: the key change does not drop it; drop it first, or apply DiffSchema''s changes with AllowDestructive', r.conname, r.child, %[1]s;
		END IF;
		EXECUTE format('ALTER TABLE %%s DROP CONSTRAINT %%I', r.child, r.conname);
	END LOOP;
END $$`, quoteSQLLiteral(qtable), strings.Join(regs, ", "), strings.Join(keeps, ", "))
}
