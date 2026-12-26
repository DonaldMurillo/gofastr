package migrate

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	coremig "github.com/DonaldMurillo/gofastr/core/migrate"
	"github.com/DonaldMurillo/gofastr/core/query"
	"github.com/DonaldMurillo/gofastr/framework/entity"

	"github.com/DonaldMurillo/gofastr/internal/asciicase"
	"github.com/DonaldMurillo/gofastr/internal/lazyre"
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

	byHand []string // the tables of takeByHand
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
		recordTables(&snap, tableEntities(plan.Registry), dialect, prev)
	}
	if len(plan.Views) > 0 {
		snap.Views = map[string]RoutineDef{}
		for _, v := range plan.Views {
			up, down := v.render(dialect)
			snap.Views[v.Name] = RoutineDef{Up: up, Down: down, DependsOn: slices.Clone(v.DependsOn)}
		}
	}
	if routines, _ := partitionRoutinesByDialect(plan.Routines, dialect); len(routines) > 0 {
		snap.Routines = recordedRoutines(routines)
	}
	return snap
}

func recordTables(snap *SchemaSnapshot, all map[string]*entity.Entity, dialect Dialect, prev *SchemaSnapshot) {
	for _, name := range slices.Sorted(maps.Keys(all)) {
		ent := all[name]
		if ent.Config.Unmanaged {
			continue
		}
		if len(ent.GetFields()) == 0 && prev != nil {
			retainSnapshotTable(snap, *prev, ent.GetTable())
			continue
		}
		recordTable(snap, ent, all, dialect)
	}
	for ent, rel := range generatedPivots(pivotOrder(all), all) {
		if spec, err := buildPivotSpec(ent, rel, all, dialect); err == nil {
			recordPivot(snap, rel, spec)
		}
	}
}

func recordTable(snap *SchemaSnapshot, ent *entity.Entity, all map[string]*entity.Entity, dialect Dialect) {
	table := ent.GetTable()
	cols := map[string]string{}
	for _, f := range ent.GetFields() {
		cols[f.Name] = columnSQLType(ent, f, all, dialect)
	}
	snap.Tables[table] = cols
	record(&snap.PrimaryKeys, table, ent.KeyColumns())
	record(&snap.UniqueColumns, table, uniqueColumns(ent))
	if ddl, err := wholeTableSQL(ent, all, dialect); err == nil {
		record(&snap.TableDDL, table, ddl)
	}
	safeTable, err := query.SafeIdent(table)
	if err != nil {
		return
	}
	var idxDDLs []string
	for _, idx := range entityIndices(ent) {
		idxDDLs = append(idxDDLs, indexDDL(dialect, safeTable, idx))
	}
	if len(idxDDLs) > 0 {
		record(&snap.Indices, table, idxDDLs)
	}
}

func record[V any](m *map[string]V, table string, v V) {
	if *m == nil {
		*m = map[string]V{}
	}
	(*m)[table] = v
}

func pivotOrder(all map[string]*entity.Entity) []*entity.Entity {
	if ordered, err := topoSortEntities(all); err == nil {
		return ordered
	}
	ordered := make([]*entity.Entity, 0, len(all))
	for _, n := range slices.Sorted(maps.Keys(all)) {
		ordered = append(ordered, all[n])
	}
	return ordered
}

func recordPivot(snap *SchemaSnapshot, rel entity.Relation, spec pivotSpec) {
	snap.Tables[spec.Safe] = spec.Cols
	record(&snap.PrimaryKeys, spec.Safe, []string{rel.LocalKey, rel.ForeignKeyTarget})
	record(&snap.TableDDL, spec.Safe, spec.DDL)
	record(&snap.Indices, spec.Safe, []string{spec.IndexDDL})
}

func recordedRoutines(routines []Routine) map[string]RoutineDef {
	out := map[string]RoutineDef{}
	for i, r := range routines {
		def := RoutineDef{Up: r.Up, Down: r.Down, Order: i + 1}
		if first, ok := out[r.Name]; ok {
			def.Order = first.Order
		}
		out[r.Name] = def
	}
	return out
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

func (s *SchemaSnapshot) takeByHand(plan Plan, dialect Dialect, tables []string) error {
	declared := snapshotFromPlan(plan, dialect, s)
	s.byHand = tables
	for _, table := range tables {
		is := func(name string) bool { return tableKey(dialect, name) == tableKey(dialect, table) }
		known := false
		for name := range s.Tables {
			if is(name) {
				known = true
				s.forgetTable(name)
			}
		}
		for name := range declared.Tables {
			if is(name) {
				known = true
				retainSnapshotTable(s, declared, name)
			}
		}
		if !known {
			return fmt.Errorf("--by-hand names %q, which is no table that this app's migrations make", table)
		}
	}
	return nil
}

func (s *SchemaSnapshot) forgetTable(table string) {
	delete(s.Tables, table)
	delete(s.TableDDL, table)
	delete(s.Indices, table)
	delete(s.PrimaryKeys, table)
	delete(s.UniqueColumns, table)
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
	record(next, table, entry)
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
		ddl, err := wholeTableSQL(&relaxed, all, dialect)
		if err != nil {
			return err
		}
		record(&next.TableDDL, ent.GetTable(), ddl)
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
	g, err := newGeneration(plan, prev, dialect)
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

func (g *generation) goneNames() map[string]bool {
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

var reDropTrigger = lazyre.Pattern{Expr: `(?i)^\s*DROP\s+TRIGGER\b`}

func triggerDrops(down string) string {
	var drops []string
	walkSQL(down, func(stmt string) {
		if reDropTrigger.MatchString(stmt) {
			drops = append(drops, strings.TrimSpace(stmt))
		}
	}, func(string) {})
	return strings.Join(drops, ";\n")
}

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
		sort.SliceStable(out, func(i, j int) bool {
			return (func(a, b string) int { return prev[b].Order - prev[a].Order })(out[i], out[j]) < 0
		})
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

var reFKReferences = lazyre.Pattern{Expr: `(?i)\bREFERENCES\s+("?[a-zA-Z0-9_]+"?(?:\."?[a-zA-Z0-9_]+"?)*)`}

var reMutatingFK = lazyre.Pattern{Expr: `(?i)\bREFERENCES\s+("?[a-zA-Z0-9_]+"?(?:\."?[a-zA-Z0-9_]+"?)*)\s*\([^)]*\)\s*ON\s+DELETE\s+(?:CASCADE|SET\s+NULL)\b`}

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
