package migrate

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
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
			if e := referencedEntity(list[i], table, all, names, dialect); e != nil {
				list[i].refTable = e.GetTable()
				list[i].refCols = uncutKey(e, list[i].refCols, dialect)
			}
		}
	}
}

// referencedEntity prefers, on SQLite, the table in child's own database.
func referencedEntity(fk liveFK, child string, all map[string]*entity.Entity, names []string, dialect Dialect) *entity.Entity {
	var namesake *entity.Entity
	for _, n := range names {
		e := all[n]
		if !refIsTable(fk, e.GetTable(), dialect) {
			continue
		}
		if dialect == DialectPostgres || refersTo(dialect, child, fk.refTable, e.GetTable()) {
			return e
		}
		namesake = cmp.Or(namesake, e)
	}
	return namesake
}

func refIsTable(fk liveFK, table string, dialect Dialect) bool {
	schema, name := splitTable(table)
	if dialect != DialectPostgres {
		return strings.EqualFold(tableBase(fk.refTable), name)
	}
	if !asciicase.EqualFold(pgIdentCut(tableBase(fk.refTable)), pgIdentCut(name)) {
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

// fkDiffEnv carries what the foreign-key comparison needs beyond the one
// table.
type fkDiffEnv struct {
	fks             map[string][]liveFK
	tables          map[string]map[string]string
	keyChanged      map[string][]string
	dropped         []SchemaChange // run first: a key change frees no key it does not add
	deferred        []SchemaChange
	deferredNotNull map[string][]string
	uniques         map[string][]string
	staleUniques    map[string][]string
	tableDDL        map[string]string
	indexed         map[string]map[string]bool
}

func entityForTable(all map[string]*entity.Entity, table string) *entity.Entity {
	for _, name := range slices.Sorted(maps.Keys(all)) {
		if e := all[name]; !e.Config.Unmanaged && strings.EqualFold(e.GetTable(), table) {
			return e
		}
	}
	return nil
}

// foreignKeyChanges compares an existing table's live foreign keys with the
// declared ones: constraint changes on Postgres, only whether they differ on
// SQLite.
func foreignKeyChanges(ent *entity.Entity, all map[string]*entity.Entity, dialect Dialect, qtable string, env *fkDiffEnv, renameNewByOld map[string]string) (changes []SchemaChange, differ bool, err error) {
	declared, err := declaredForeignKeys(ent, all)
	if err != nil {
		return nil, false, err
	}
	missing, stale := foreignKeyDifference(declared, liveForeignKeys(ent, all, env, declared, renameNewByOld, dialect))
	if len(missing) == 0 && len(stale) == 0 {
		return nil, false, nil
	}
	if dialect != DialectPostgres {
		return nil, true, nil
	}
	for _, d := range missing {
		var replaced []liveFK
		stale = slices.DeleteFunc(stale, func(l liveFK) bool {
			same := strings.EqualFold(l.refTable, d.refTable) && sameColumnSet(l.cols, d.cols)
			if same {
				replaced = append(replaced, l)
			}
			return same
		})
		if !inCircle(ent, d, all) {
			changes = append(changes, declareForeignKey(ent, qtable, d, "", replaced))
			continue
		}
		taken := keysByName(qtable, declared)
		for _, l := range lookupFKsCase(env.fks, ent.GetTable()) {
			taken[l.name] = append(taken[l.name], l.cols)
		}
		env.deferred = append(env.deferred, declareForeignKey(ent, qtable, d, circleKeyName(qtable, d.cols, taken), replaced))
	}
	for _, l := range stale {
		env.dropped = append(env.dropped, SchemaChange{
			Summary:      fmt.Sprintf("%s: drop foreign key %s (destructive: no relation declares it)", ent.GetName(), describeFK(l.cols, l.refTable, l.refCols)),
			SQL:          dropForeignKeySQL(qtable, l.name),
			Destructive:  true,
			irreversible: true,
		})
	}
	return changes, true, nil
}

// liveForeignKeys lists the foreign keys of ent's table under the names its
// columns and the tables it references will have. A key onto a table whose
// key changes counts as the declared one, which that change re-adds.
func liveForeignKeys(ent *entity.Entity, all map[string]*entity.Entity, env *fkDiffEnv, declared []declaredFK, renameNewByOld map[string]string, dialect Dialect) []liveFK {
	var live []liveFK
	for _, fk := range lookupFKsCase(env.fks, ent.GetTable()) {
		fk = env.renamedKey(fk, all, renameNewByOld)
		old, ok := env.keyChanged[strings.ToLower(fk.refTable)]
		if ok && sameColumnSet(fk.refCols, old) && slices.ContainsFunc(declared, func(d declaredFK) bool {
			return strings.EqualFold(d.refTable, fk.refTable) && sameColumnSet(d.cols, fk.cols)
		}) {
			continue
		}
		for _, d := range declared {
			fk = d.named(fk, dialect)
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

func oldNames(newByOld map[string]string) map[string]string {
	out := make(map[string]string, len(newByOld))
	for o, n := range newByOld {
		out[strings.ToLower(n)] = o
	}
	return out
}

func renamedColumns(cols []string, newByOld map[string]string) []string {
	out := slices.Clone(cols)
	for i, c := range out {
		if n, ok := newByOld[strings.ToLower(c)]; ok {
			out[i] = n
		}
	}
	return out
}

func foreignKeyDifference(declared []declaredFK, live []liveFK) (missing []declaredFK, stale []liveFK) {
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

func declareForeignKey(ent *entity.Entity, qtable string, d declaredFK, name string, replaced []liveFK) SchemaChange {
	var stmts, from []string
	for _, l := range replaced {
		stmts = append(stmts, dropForeignKeySQL(qtable, l.name))
		from = append(from, describeFK(l.cols, l.refTable, l.refCols))
	}
	add, down := addForeignKeySQL(qtable, name, d.clause(DialectPostgres))
	summary := addForeignKeySummary(ent.GetName(), d)
	if len(from) > 0 {
		summary = fmt.Sprintf("%s: change foreign key %s → %s", ent.GetName(), strings.Join(from, ", "), d.describe())
		down = ""
	}
	return SchemaChange{
		Summary:      summary + " (fails if existing rows violate it)",
		SQL:          strings.Join(append(stmts, add), ";\n"),
		Down:         down,
		irreversible: len(from) > 0,
	}
}

func dropForeignKeySQL(qtable, name string) string {
	//gofastr:allow(quoteident) name was read from pg_constraint, or folded like one, with its case kept
	return fmt.Sprintf("ALTER TABLE %s DROP CONSTRAINT IF EXISTS %s", ddlIdent(qtable), query.QuoteIdent(name))
}

func addForeignKeySummary(name string, fk declaredFK) string {
	return fmt.Sprintf("%s: add foreign key %s", name, fk.describe())
}

func (fk declaredFK) describe() string {
	s := describeFK(fk.cols, fk.refTable, fk.refCols)
	if fk.onDelete != "" {
		s += " ON DELETE " + string(fk.onDelete)
	}
	return s
}

func (env *fkDiffEnv) retypedKeyChanges(all map[string]*entity.Entity, dialect Dialect) error {
	if dialect != DialectPostgres {
		return nil
	}
	for _, child := range slices.Sorted(maps.Keys(env.fks)) {
		ent := entityForTable(all, child)
		if ent == nil {
			continue
		}
		qchild, err := query.SafeIdent(ent.GetTable())
		if err != nil {
			return fmt.Errorf("invalid table name %q: %w", child, err)
		}
		declared, err := declaredForeignKeys(ent, all)
		if err != nil {
			return err
		}
		renames := renamesApplied(ent, uncutLiveColumns(ent, env.tables[child], DialectPostgres))
		for _, fk := range env.fks[child] {
			if env.releaseRetyped(ent.GetName(), qchild, fk, all) {
				env.restoreKey(ent, qchild, fk, declared, all, renames)
			}
		}
	}
	return nil
}

func (env *fkDiffEnv) releaseRetyped(name, qchild string, fk liveFK, all map[string]*entity.Entity) bool {
	parent := entityForTable(all, fk.refTable)
	if parent == nil || !retypesUnder(parent, all, env.tables[parent.GetTable()], fk.refCols) {
		return false
	}
	was := fk.asDeclared()
	back, _ := addForeignKeySQL(qchild, "", was.clause(DialectPostgres))
	env.dropped = append(env.dropped, SchemaChange{
		Summary: fmt.Sprintf("%s: release foreign key %s", name, was.describe()),
		SQL:     dropForeignKeySQL(qchild, fk.name),
		Down:    back,
	})
	return true
}

func (env *fkDiffEnv) releasePivotKeys(table string, fks []liveFK, all map[string]*entity.Entity, dialect Dialect) {
	if dialect != DialectPostgres {
		return
	}
	canonicalRefTables(map[string][]liveFK{table: fks}, all, dialect)
	for _, fk := range fks {
		env.releaseRetyped(table, table, fk, all)
	}
}

func (env *fkDiffEnv) restoreKey(ent *entity.Entity, qchild string, fk liveFK, declared []declaredFK, all map[string]*entity.Entity, renames map[string]string) {
	if _, rekeyed := env.keyChanged[strings.ToLower(fk.refTable)]; rekeyed {
		return
	}
	fk = env.renamedKey(fk, all, renames)
	i := slices.IndexFunc(declared, func(d declaredFK) bool { return sameForeignKey(fk, d) })
	if i < 0 {
		return
	}
	add, _ := addForeignKeySQL(qchild, "", declared[i].clause(DialectPostgres))
	env.deferred = append(env.deferred, SchemaChange{
		Summary: fmt.Sprintf("%s: restore foreign key %s", ent.GetName(), declared[i].describe()),
		SQL:     add,
		Down:    dropForeignKeysOntoSQL(qchild, declared[i]),
	})
}

func (l liveFK) asDeclared() declaredFK {
	return declaredFK{cols: l.cols, refTable: l.refTable, refCols: l.refCols, onDelete: entity.OnDeleteAction(l.onDelete)}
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

func inCircle(ent *entity.Entity, fk declaredFK, all map[string]*entity.Entity) bool {
	if sameTable(fk.target, ent) {
		return false
	}
	reached := map[*entity.Entity]bool{}
	for next := []*entity.Entity{fk.target}; len(next) > 0; next = next[1:] {
		if sameTable(next[0], ent) {
			return true
		}
		if next[0] == nil || reached[next[0]] {
			continue
		}
		reached[next[0]] = true
		for _, rel := range next[0].Config.Relations {
			if rel.Type == entity.RelManyToOne {
				next = append(next, all[rel.Entity])
			}
		}
	}
	return false
}

func circleForeignKeys(ent *entity.Entity, all map[string]*entity.Entity, dialect Dialect) ([]SchemaChange, error) {
	if dialect != DialectPostgres {
		return nil, nil
	}
	fks, err := declaredForeignKeys(ent, all)
	if err != nil {
		return nil, err
	}
	table := query.MustIdent(ent.GetTable())
	names := keysByName(table, fks)
	var out []SchemaChange
	for _, fk := range fks {
		if inCircle(ent, fk, all) {
			up, down := addForeignKeySQL(table, circleKeyName(table, fk.cols, names), fk.clause(dialect))
			out = append(out, SchemaChange{Summary: addForeignKeySummary(ent.GetName(), fk), SQL: up, Down: down})
		}
	}
	return out, nil
}

func addForeignKeySQL(table, name, clause string) (up, down string) {
	alter := "ALTER TABLE " + ddlIdent(table)
	if name == "" {
		return alter + " ADD " + clause, ""
	}
	down = alter + " DROP CONSTRAINT IF EXISTS " + ddlIdent(name)
	return fmt.Sprintf("%s, ADD CONSTRAINT %s %s", down, ddlIdent(name), clause), down
}

func keysByName(table string, fks []declaredFK) map[string][][]string {
	out := map[string][][]string{}
	for _, fk := range fks {
		name := postgresKeyName(table, fk.cols)
		out[name] = append(out[name], fk.cols)
	}
	return out
}

func postgresKeyName(table string, cols []string) string {
	return strings.ToLower(query.ObjectName(tableBase(table), strings.Join(cols, "_"), "fkey"))
}

func circleKeyName(table string, cols []string, taken map[string][][]string) string {
	return cmp.Or(sharedKeyName(table, cols, taken), postgresKeyName(table, cols))
}

func sharedKeyName(table string, cols []string, taken map[string][][]string) string {
	if !slices.ContainsFunc(taken[postgresKeyName(table, cols)], func(other []string) bool { return !sameColumnSet(other, cols) }) {
		return ""
	}
	sum := sha256.Sum256([]byte(strings.ToLower(strings.Join(cols, ","))))
	return strings.ToLower(query.ObjectName(tableBase(table), strings.Join(cols, "_"), hex.EncodeToString(sum[:4])+"_fkey"))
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

// fkKeepKey identifies a foreign key by its child table and sorted column
// set, as Postgres spells their names.
func fkKeepKey(table string, cols []string) string {
	low := make([]string, len(cols))
	for i, c := range cols {
		low[i] = pgIdentCut(asciicase.Lower(strings.Trim(strings.TrimSpace(c), `"`)))
	}
	slices.Sort(low)
	parts := strings.Split(asciicase.Lower(table), ".")
	for i, part := range parts {
		parts[i] = pgIdentCut(part)
	}
	return strings.Join(parts, ".") + ":" + strings.Join(low, ",")
}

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

func splitKeyColumns(list string) []string {
	var cols []string
	for _, c := range strings.Split(list, ",") {
		if c = strings.Trim(strings.TrimSpace(c), `"`); c != "" {
			cols = append(cols, c)
		}
	}
	return cols
}

// incomingForeignKeys lists the declared foreign keys onto ent held by the
// tables in tables, entity tables and generated pivots. extraKeep is the
// fkKeepKey of others to detach.
func incomingForeignKeys(ent *entity.Entity, all map[string]*entity.Entity, tables map[string]map[string]string, extraKeep []string) (incomingFKs, error) {
	in := incomingFKs{keep: slices.Clone(extraKeep)}
	for _, name := range slices.Sorted(maps.Keys(all)) {
		if err := in.ofEntity(all[name], ent, all, lookupTableCols(tables, all[name].GetTable())); err != nil {
			return incomingFKs{}, err
		}
	}
	ordered, err := topoSortEntities(all)
	if err != nil {
		return incomingFKs{}, err
	}
	for owner, rel := range generatedPivots(ordered, all) {
		cols := lookupTableCols(tables, rel.Through)
		if len(cols) == 0 {
			continue
		}
		spec, err := buildPivotSpec(owner, rel, all, DialectPostgres)
		if err != nil {
			return incomingFKs{}, err
		}
		cols = uncutLiveColumns(spec.links, cols, DialectPostgres)
		fks := slices.DeleteFunc(slices.Clone(spec.fks), func(fk declaredFK) bool { return !hasColumns(cols, fk.cols) })
		if err := in.add(rel.Through, rel.Through, ent, cols, nil, fks, func(declaredFK) bool { return false }); err != nil {
			return incomingFKs{}, err
		}
	}
	return in, nil
}

func (in *incomingFKs) ofEntity(holder, ent *entity.Entity, all map[string]*entity.Entity, cols map[string]string) error {
	if holder.Config.Unmanaged || len(cols) == 0 {
		return nil
	}
	fks, err := declaredForeignKeys(holder, all)
	if err != nil {
		return err
	}
	cols = uncutLiveColumns(holder, cols, DialectPostgres)
	renames := renamesApplied(holder, cols)
	ready := maps.Clone(cols)
	maps.DeleteFunc(ready, func(c, _ string) bool {
		_, moves := renames[strings.ToLower(c)]
		return moves || retypesUnder(holder, all, cols, []string{c})
	})
	return in.add(holder.GetName(), holder.GetTable(), ent, ready, oldNames(renames), fks,
		func(fk declaredFK) bool { return inCircle(holder, fk, all) })
}

// add records those of fks, held by table, that reference ent; cols are the
// columns table holds as the relations need them.
func (in *incomingFKs) add(holder, table string, ent *entity.Entity, cols, oldNames map[string]string, fks []declaredFK, circle func(declaredFK) bool) error {
	qchild, err := query.SafeIdent(table)
	if err != nil {
		return fmt.Errorf("invalid table name %q: %w", table, err)
	}
	names := keysByName(qchild, fks)
	for _, fk := range fks {
		if !sameTable(fk.target, ent) {
			continue
		}
		if !slices.Contains(in.children, qchild) {
			in.children = append(in.children, qchild)
		}
		in.keep = append(in.keep, fkKeepKey(table, renamedColumns(fk.cols, oldNames)), fkKeepKey(table, fk.cols))
		name := sharedKeyName(qchild, fk.cols, names)
		if circle(fk) {
			name = circleKeyName(qchild, fk.cols, names)
		}
		stmt, _ := addForeignKeySQL(qchild, name, fk.clause(DialectPostgres))
		if hasColumns(cols, fk.cols) {
			if !slices.Contains(in.readd, stmt) {
				in.readd = append(in.readd, stmt)
			}
			continue
		}
		in.deferred = append(in.deferred, SchemaChange{
			Summary: fmt.Sprintf("%s: add foreign key %s after the key change of %s (fails if existing rows violate it)",
				holder, describeFK(fk.cols, fk.refTable, fk.refCols), ent.GetTable()),
			SQL: stmt,
		})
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
		if sameTable(owner, ent) || sameTable(all[rel.Entity], ent) {
			out = append(out, rel.Through)
		}
	}
	return out, nil
}

func dropForeignKeysOntoSQL(qtable string, fk declaredFK) string {
	pairs := make([]string, len(fk.cols))
	for i, c := range fk.cols {
		pairs[i] = pgIdentCut(strings.ToLower(c)) + " " + pgIdentCut(strings.ToLower(fk.refCols[i]))
	}
	slices.Sort(pairs)
	return fmt.Sprintf(`DO $$
DECLARE fk name;
BEGIN
	FOR fk IN SELECT con.conname FROM pg_constraint con
		WHERE con.contype = 'f' AND con.conrelid = to_regclass(%[1]s) AND con.confrelid = to_regclass(%[2]s)
			AND (SELECT string_agg(p.pair, ',' ORDER BY p.pair COLLATE "C") FROM (
				SELECT a.attname || ' ' || r.attname AS pair FROM unnest(con.conkey, con.confkey) AS k(n, m)
				JOIN pg_attribute a ON a.attrelid = con.conrelid AND a.attnum = k.n
				JOIN pg_attribute r ON r.attrelid = con.confrelid AND r.attnum = k.m) AS p) = %[3]s
	LOOP
		EXECUTE format('ALTER TABLE %%s DROP CONSTRAINT %%I', to_regclass(%[1]s), fk);
	END LOOP;
END $$`, quoteSQLLiteral(qtable), quoteSQLLiteral(fk.refTable), quoteSQLLiteral(strings.Join(pairs, ",")))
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
			(SELECT string_agg(lower(a.attname), ',' ORDER BY lower(a.attname)) FROM unnest(con.conkey) AS k(n)
				JOIN pg_attribute a ON a.attrelid = con.conrelid AND a.attnum = k.n) AS cols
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
