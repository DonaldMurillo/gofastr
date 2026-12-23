package migrate

import (
	"context"
	"database/sql"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/core/query"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/internal/asciicase"
)

// SchemaChange is one DDL statement of a diff, with a summary.
type SchemaChange struct {
	// Summary describes the change, e.g. "posts: add column views INTEGER".
	Summary string
	// SQL is the statement to run.
	SQL string
	// Down is the inverse statement, or empty when no safe inverse is
	// known; a re-added column gets its old type, not its rows.
	Down string
	// Destructive marks a change that can lose data (a drop or a retype),
	// which ApplySchemaDiff refuses without AllowDestructive.
	Destructive bool

	sqliteRebuildOf string
	rebuiltTable    string
	deferredFKs     []SchemaChange
	pgRetypes       []string
	irreversible    bool
}

// DestructiveChangeError is returned by ApplySchemaDiff when the change set
// holds destructive changes the caller did not allow.
type DestructiveChangeError struct {
	// Summaries are the blocked changes' summaries.
	Summaries []string
}

func (e *DestructiveChangeError) Error() string {
	return fmt.Sprintf("refusing %d destructive change(s) without explicit opt-in: %s",
		len(e.Summaries), strings.Join(e.Summaries, "; "))
}

// DiffSchema returns the changes that bring db in line with the registry,
// a missing table as its CREATE TABLE. The dialect is detected from db.
func DiffSchema(ctx context.Context, db *sql.DB, registry entity.Registry) ([]SchemaChange, error) {
	dialect, err := DetectDialectStrictContext(ctx, db)
	if err != nil {
		return nil, fmt.Errorf("migrate: %w", err)
	}
	ordered, all, err := planEntities(registry)
	if err != nil {
		return nil, err
	}
	if err := checkLiveIndexNames(ctx, db, ordered, all, dialect); err != nil {
		return nil, err
	}
	if err := checkGeneratedPivotDeclarations(ordered, all, dialect); err != nil {
		return nil, err
	}
	env, keys, err := readLiveDiffEnv(ctx, db, ordered, all, dialect)
	if err != nil {
		return nil, err
	}
	out, err := diffLiveTables(ordered, all, dialect, env, keys)
	if err != nil {
		return nil, err
	}
	if err := checkLivePivots(ctx, db, ordered, all, dialect, env); err != nil {
		return nil, err
	}
	pivotChanges, err := diffPivotTables(ordered, all, dialect, env.tables)
	if err != nil {
		return nil, err
	}
	return dedupeChanges(append(out, pivotChanges...)), nil
}

func diffLiveTables(ordered []*entity.Entity, all map[string]*entity.Entity, dialect Dialect, env *fkDiffEnv, keys map[string]liveKey) ([]SchemaChange, error) {
	var out []SchemaChange
	for _, ent := range ordered {
		if ent.Config.Unmanaged || len(ent.GetFields()) == 0 {
			continue
		}
		var lk *liveKey
		if len(env.tables[ent.GetTable()]) > 0 {
			k := keys[ent.GetTable()]
			lk = &k
		}
		changes, err := diffEntity(ent, all, dialect, env.tables[ent.GetTable()], lk, env)
		if err != nil {
			return nil, fmt.Errorf("diff %s: %w", ent.GetName(), err)
		}
		out = append(out, changes...)
	}
	out = append(out, env.deferred.changes...)
	if dialect != DialectPostgres {
		return out, nil
	}
	released, restored, err := env.retypedKeyChanges(all)
	return slices.Concat(released, out, restored), err
}

func throughTables(ordered []*entity.Entity) []string {
	var out []string
	seen := map[string]bool{}
	for _, ent := range ordered {
		for _, rel := range ent.Config.Relations {
			key := asciicase.Lower(rel.Through)
			if rel.Type == entity.RelManyToMany && key != "" && !seen[key] {
				seen[key] = true
				out = append(out, rel.Through)
			}
		}
	}
	return out
}

func readLiveDiffEnv(ctx context.Context, db *sql.DB, ordered []*entity.Entity, all map[string]*entity.Entity, dialect Dialect) (*fkDiffEnv, map[string]liveKey, error) {
	live, err := ReadLiveColumnsBulk(ctx, db, append(managedTables(ordered), throughTables(ordered)...), dialect)
	if err != nil {
		return nil, nil, err
	}
	existing := existingEntityTables(ordered, live)
	keys, err := readLiveKeysQ(ctx, db, existing, dialect)
	if err != nil {
		return nil, nil, err
	}
	fks, err := readLiveForeignKeysQ(ctx, db, existing, dialect)
	if err != nil {
		return nil, nil, err
	}
	canonicalRefTables(fks, all, dialect)
	env := &fkDiffEnv{deferred: newDeferredKeys(ordered, dialect), fks: fks, tables: live, keyChanged: map[string][]string{}, staleUniques: map[string][]string{}}
	indexes, err := liveIndexes(ctx, db, existing, dialect)
	if err != nil {
		return nil, nil, err
	}
	for table, held := range indexes {
		k := keys[table]
		k.indexes = held
		keys[table] = k
	}
	if dialect == DialectSQLite {
		env.indexed = indexedColumns(indexes)
	} else {
		env.recordKeyChanges(ordered, keys)
	}
	for _, ent := range ordered {
		stale := staleUniqueColumns(ent, uniquesAlone(indexes[ent.GetTable()]), dialect)
		if !ent.Config.Unmanaged && len(stale) > 0 {
			env.staleUniques[ent.GetTable()] = stale
		}
	}
	return env, keys, nil
}

// recordKeyChanges runs before any table is compared: a key change puts back
// the foreign keys onto its table, also those of a table that comes first.
func (env *fkDiffEnv) recordKeyChanges(ordered []*entity.Entity, keys map[string]liveKey) {
	for _, ent := range ordered {
		live := uncutLiveColumns(ent, env.tables[ent.GetTable()], DialectPostgres)
		if ent.Config.Unmanaged || len(ent.GetFields()) == 0 || len(live) == 0 {
			continue
		}
		old := renamedColumns(uncutKey(ent, keys[ent.GetTable()].cols, DialectPostgres), renamesApplied(ent, live))
		if !sameKey(old, ent.KeyColumns()) {
			env.keyChanged[strings.ToLower(ent.GetTable())] = old
		}
	}
}

func checkLivePivots(ctx context.Context, db *sql.DB, ordered []*entity.Entity, all map[string]*entity.Entity, dialect Dialect, env *fkDiffEnv) error {
	for ent, relation := range generatedPivots(ordered, all) {
		if len(lookupTableCols(env.tables, relation.Through)) == 0 {
			continue
		}
		spec, err := buildPivotSpec(ent, relation, all, dialect)
		if err != nil {
			return err
		}
		for index, foreignKey := range spec.fks {
			if liveCols, rewritten := env.keyChanged[strings.ToLower(foreignKey.refTable)]; rewritten {
				spec.fks[index].refCols = liveCols
			}
		}
		if err := checkLivePivotConstraints(ctx, db, spec, all, dialect); err != nil {
			return err
		}
	}
	return nil
}

func diffPivotTables(ordered []*entity.Entity, all map[string]*entity.Entity, dialect Dialect, existingTables map[string]map[string]string) ([]SchemaChange, error) {
	var out []SchemaChange
	for ent, rel := range generatedPivots(ordered, all) {
		spec, err := buildPivotSpec(ent, rel, all, dialect)
		if err != nil {
			return nil, err
		}
		if cols := lookupTableCols(existingTables, rel.Through); len(cols) > 0 {
			if err := checkPivotColumns(spec, cols, dialect); err != nil {
				return nil, err
			}
			continue
		}
		out = append(out, SchemaChange{
			Summary: fmt.Sprintf("%s: create pivot table", rel.Through),
			SQL:     spec.DDL,
			Down:    spec.DropDDL,
		})
		out = append(out, SchemaChange{
			Summary: fmt.Sprintf("%s: index %s", rel.Through, rel.ForeignKeyTarget),
			SQL:     spec.IndexDDL,
			Down:    spec.DropIndexDDL,
		})
	}
	return out, nil
}

func checkPivotColumns(spec pivotSpec, live map[string]string, dialect Dialect) error {
	live = uncutLiveColumns(spec.links, live, dialect)
	for _, column := range slices.Sorted(maps.Keys(spec.Cols)) {
		actual := lookupStringCase(live, column)
		if actual == "" || !typesEquivalent(spec.Cols[column], actual, dialect) {
			return fmt.Errorf("pivot table %q column %q: declared %s, stored %q; migrate the pivot explicitly before changing its relation", spec.Safe, column, spec.Cols[column], actual)
		}
	}
	return nil
}

// ApplyOptions tunes ApplySchemaDiffWithOptions.
type ApplyOptions struct {
	// AllowDestructive permits destructive changes; without it a change set
	// holding one fails with *DestructiveChangeError before any DDL runs.
	AllowDestructive bool
}

// ApplySchemaDiff applies changes in order in one transaction and returns
// how many applied; an error rolls everything back. Destructive changes are
// refused.
func ApplySchemaDiff(ctx context.Context, db *sql.DB, changes []SchemaChange) (int, error) {
	return ApplySchemaDiffWithOptions(ctx, db, changes, ApplyOptions{})
}

// ApplySchemaDiffWithOptions is ApplySchemaDiff with options. A set that
// rebuilds a SQLite table runs with foreign keys off and is rolled back if
// it leaves a new foreign key violation.
func ApplySchemaDiffWithOptions(ctx context.Context, db *sql.DB, changes []SchemaChange, opts ApplyOptions) (int, error) {
	if len(changes) == 0 {
		return 0, nil
	}
	if !opts.AllowDestructive {
		var blocked []string
		for _, c := range changes {
			if c.Destructive {
				blocked = append(blocked, c.Summary)
			}
		}
		if len(blocked) > 0 {
			return 0, &DestructiveChangeError{Summaries: blocked}
		}
	}
	for _, c := range changes {
		if c.sqliteRebuildOf != "" {
			return applySQLiteRebuild(ctx, db, changes)
		}
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	if i, err := execChanges(ctx, tx, changes); err != nil {
		_ = tx.Rollback()
		return i, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return len(changes), nil
}

func newViolations(before, after []string) []string {
	seen := make(map[string]int, len(before))
	for _, v := range before {
		seen[v]++
	}
	var out []string
	for _, v := range after {
		if seen[v] > 0 {
			seen[v]--
			continue
		}
		out = append(out, v)
	}
	return out
}

func execChanges(ctx context.Context, tx *sql.Tx, changes []SchemaChange) (int, error) {
	for i, c := range changes {
		if _, err := tx.ExecContext(ctx, c.SQL); err != nil {
			return i, fmt.Errorf("apply %q: %w", c.Summary, err)
		}
	}
	return len(changes), nil
}

func applySQLiteRebuild(ctx context.Context, db *sql.DB, changes []SchemaChange) (int, error) {
	applied := 0
	err := withSQLiteRebuildConn(ctx, db, func(conn *sql.Conn) error {
		tx, err := conn.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback() }()
		before, err := foreignKeyViolations(ctx, tx)
		if err != nil {
			return fmt.Errorf("verify foreign keys before the rebuild: %w", err)
		}
		for i, c := range changes {
			if err := execRebuild(ctx, tx, c); err != nil {
				applied = i
				return fmt.Errorf("apply %q: %w", c.Summary, err)
			}
		}
		after, err := foreignKeyViolations(ctx, tx)
		if err != nil {
			return fmt.Errorf("verify foreign keys after the rebuild: %w", err)
		}
		if violations := newViolations(before, after); len(violations) > 0 {
			return fmt.Errorf("the rebuild would leave %d foreign key violation(s): %s; rolled back",
				len(violations), strings.Join(violations, ", "))
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		applied = len(changes)
		return nil
	})
	return applied, err
}

func diffEntityFromLive(ent *entity.Entity, all map[string]*entity.Entity, dialect Dialect, live map[string]string) ([]SchemaChange, error) {
	return diffEntity(ent, all, dialect, live, nil, nil)
}

func diffEntity(ent *entity.Entity, all map[string]*entity.Entity, dialect Dialect, live map[string]string, lk *liveKey, env *fkDiffEnv) ([]SchemaChange, error) {
	qtable, err := query.SafeIdent(ent.GetTable())
	if err != nil {
		return nil, fmt.Errorf("invalid table name %q: %w", ent.GetTable(), err)
	}
	live = uncutLiveColumns(ent, live, dialect)
	if len(live) == 0 {
		var deferred *deferredKeys
		if env != nil {
			deferred = &env.deferred
		}
		return createEntityChanges(ent, all, dialect, qtable, deferred)
	}
	d := newEntityDiff(ent, all, dialect, qtable, live, env)
	if lk != nil {
		d.lk = &liveKey{constraint: lk.constraint, cols: uncutKey(ent, lk.cols, dialect), indexes: maps.Clone(lk.indexes)}
	}
	for _, step := range []func() error{
		d.renameColumns,
		d.addColumns,
		d.retypeColumns,
		d.changeKey,
		d.dropColumns,
		d.changeForeignKeys,
		d.flipUniques,
		d.dropStaleUniques,
		d.changeConstraints,
		d.rebuildSQLite,
		d.replaceIndexes,
	} {
		if err := step(); err != nil {
			return nil, err
		}
	}
	return d.changes, nil
}

func createEntityChanges(ent *entity.Entity, all map[string]*entity.Entity, dialect Dialect, qtable string, deferred *deferredKeys) ([]SchemaChange, error) {
	ddl, err := deferred.createTableSQL(ent, all, dialect)
	if err != nil {
		return nil, err
	}
	sqlParts := []string{ddl}
	for _, idx := range entityIndices(ent) {
		sqlParts = append(sqlParts, indexDDL(dialect, qtable, idx))
	}
	return []SchemaChange{{
		Summary: fmt.Sprintf("%s: create table", ent.GetName()),
		SQL:     strings.Join(sqlParts, ";\n"),
		Down:    fmt.Sprintf("DROP TABLE IF EXISTS %s", ddlIdent(qtable)),
	}}, nil
}

// entityDiff is one existing table's diff in progress: diffEntity runs its
// steps in order, and a later step reads what the earlier ones recorded.
type entityDiff struct {
	ent       *entity.Entity
	all       map[string]*entity.Entity
	dialect   Dialect
	qtable    string
	live      map[string]string
	liveLower map[string]string
	declared  map[string]bool
	lk        *liveKey
	env       *fkDiffEnv
	changes   []SchemaChange

	renameOldByNew map[string]string
	renameNewByOld map[string]string

	added            map[string]string
	deferredRequired map[string]bool
	defaultOwned     map[string]bool
	keyChanged       bool

	sqliteRetypes     []retypeCol
	rebuildDrops      []string
	rebuildDropNotes  string
	fkDiffer          bool
	uniqueCleared     []string
	constraintChanged []string
}

func newEntityDiff(ent *entity.Entity, all map[string]*entity.Entity, dialect Dialect, qtable string, live map[string]string, env *fkDiffEnv) *entityDiff {
	d := &entityDiff{
		ent: ent, all: all, dialect: dialect, qtable: qtable, live: live, env: env,
		liveLower:        make(map[string]string, len(live)),
		declared:         make(map[string]bool, len(ent.GetFields())),
		renameOldByNew:   map[string]string{},
		added:            map[string]string{},
		deferredRequired: map[string]bool{},
		defaultOwned:     map[string]bool{},
	}
	for k, v := range live {
		d.liveLower[strings.ToLower(k)] = v
	}
	for _, f := range ent.GetFields() {
		d.declared[strings.ToLower(f.Name)] = true
	}
	return d
}

// renameColumns runs the entity's rename hints. Boot passes no env and
// applies no rename, so a hint it cannot run is not its error.
func (d *entityDiff) renameColumns() error {
	if d.env != nil {
		if err := checkRenames(d.ent, d.live); err != nil {
			return err
		}
	}
	d.renameNewByOld = renamesApplied(d.ent, d.live)
	for _, oldName := range slices.Sorted(maps.Keys(d.ent.Config.Renames)) {
		oldLow := strings.ToLower(oldName)
		newName, ok := d.renameNewByOld[oldLow]
		if !ok {
			continue
		}
		qOld, err := query.SafeIdent(oldName)
		if err != nil {
			return fmt.Errorf("invalid rename source %q: %w", oldName, err)
		}
		qNew, err := query.SafeIdent(newName)
		if err != nil {
			return fmt.Errorf("invalid rename target %q: %w", newName, err)
		}
		d.changes = append(d.changes, SchemaChange{
			Summary: fmt.Sprintf("%s: rename column %s → %s", d.ent.GetName(), oldName, newName),
			SQL:     fmt.Sprintf("ALTER TABLE %s RENAME COLUMN %s TO %s", ddlIdent(d.qtable), ddlIdent(qOld), ddlIdent(qNew)),
			Down:    fmt.Sprintf("ALTER TABLE %s RENAME COLUMN %s TO %s", ddlIdent(d.qtable), ddlIdent(qNew), ddlIdent(qOld)),
		})
		d.renameOldByNew[strings.ToLower(newName)] = oldLow
		if err := d.renameUniqueIndex(oldName, newName, qNew); err != nil {
			return err
		}
	}
	d.moveIndexes()
	return nil
}

func (d *entityDiff) addColumns() error {
	for _, f := range d.ent.GetFields() {
		low := strings.ToLower(f.Name)
		if _, ok := d.liveLower[low]; ok {
			continue
		}
		if _, renamed := d.renameOldByNew[low]; renamed {
			continue
		}
		if err := d.addColumn(f); err != nil {
			return err
		}
	}
	return nil
}

func (d *entityDiff) addColumn(f schema.Field) error {
	qcol, err := query.SafeIdent(f.Name)
	if err != nil {
		return fmt.Errorf("invalid column name %q: %w", f.Name, err)
	}
	colType := columnSQLType(d.ent, f, d.all, d.dialect)
	defaultClause := ColumnDefaultClause(f, d.dialect)
	summary := fmt.Sprintf("%s: add column %s %s", d.ent.GetName(), f.Name, colType)
	nullable := ""
	if f.Required && f.AutoGenerate == schema.AutoNone {
		if defaultClause != "" {
			nullable = " NOT NULL"
		} else {
			summary += " (NOT NULL deferred: no default for existing rows)"
			d.deferNotNull(f.Name)
		}
	}
	d.added[f.Name] = colType
	d.changes = append(d.changes, SchemaChange{
		Summary: summary,
		SQL: fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s %s%s%s%s",
			ddlIdent(d.qtable), ddlIdent(qcol), colType, nullable, defaultClause, d.addedRef(f.Name)),
		Down: fmt.Sprintf("ALTER TABLE %s DROP COLUMN %s", ddlIdent(d.qtable), ddlIdent(qcol)),
	})
	if f.Unique {
		uqName, err := uniqueIndexName(d.ent, f.Name)
		if err != nil {
			return err
		}
		d.changes = append(d.changes, SchemaChange{
			Summary: fmt.Sprintf("%s: unique index %s", d.ent.GetName(), uqName),
			SQL:     createIndexSQL(d.dialect, true, uqName, d.qtable, ddlIdent(qcol)),
			Down:    dropIndexSQL(d.qtable, uqName),
		})
	}
	d.indexAddedColumn(f.Name)
	return nil
}

func (d *entityDiff) addedRef(col string) string {
	if d.env == nil {
		return ""
	}
	return d.env.addedRefs[d.ent.GetTable()][asciicase.Lower(col)]
}

func (d *entityDiff) deferNotNull(col string) {
	d.deferredRequired[col] = true
	if d.env == nil {
		return
	}
	if d.env.deferredNotNull == nil {
		d.env.deferredNotNull = map[string][]string{}
	}
	d.env.deferredNotNull[d.ent.GetTable()] = append(d.env.deferredNotNull[d.ent.GetTable()], col)
}

func (d *entityDiff) indexAddedColumn(col string) {
	for _, idx := range entityIndices(d.ent) {
		if len(idx.Columns) != 1 || !strings.EqualFold(idx.Columns[0], col) {
			continue
		}
		ddl := indexDDL(d.dialect, d.qtable, idx)
		name, err := query.SafeIdent(parseIndexName(ddl))
		if err != nil {
			continue
		}
		d.changes = append(d.changes, SchemaChange{
			Summary: fmt.Sprintf("%s: index %s", d.ent.GetName(), name),
			SQL:     ddl,
			Down:    dropIndexSQL(d.qtable, name),
		})
	}
}

func (d *entityDiff) retypeColumns() error {
	var previous map[string]colConstraint
	if d.env != nil {
		previous, _ = recordedConstraints(lookupStringCase(d.env.tableDDL, d.ent.GetTable()))
	}
	for _, f := range d.ent.GetFields() {
		if f.RawType != "" {
			continue
		}
		if err := d.retypeColumn(f, previous); err != nil {
			return err
		}
	}
	return nil
}

func (d *entityDiff) retypeColumn(f schema.Field, previous map[string]colConstraint) error {
	low := strings.ToLower(f.Name)
	source := low
	if old, renamed := d.renameOldByNew[low]; renamed {
		source = old
	}
	liveType, ok := d.liveLower[source]
	if !ok {
		return nil
	}
	declaredType := columnSQLType(d.ent, f, d.all, d.dialect)
	if typesEquivalent(declaredType, liveType, d.dialect) {
		return nil
	}
	qcol, err := query.SafeIdent(f.Name)
	if err != nil {
		return fmt.Errorf("invalid column name %q: %w", f.Name, err)
	}
	if d.dialect == DialectSQLite {
		d.sqliteRetypes = append(d.sqliteRetypes, retypeCol{name: f.Name, liveType: liveType, declaredType: declaredType})
		return nil
	}
	if isTextType(liveType) && isIntegerType(declaredType) {
		d.defaultOwned[low] = true
	}
	d.changes = append(d.changes, SchemaChange{
		Summary:     fmt.Sprintf("%s: change column %s type %s → %s (destructive: data conversion may be required)", d.ent.GetName(), f.Name, liveType, declaredType),
		SQL:         alterColumnTypeSQL(d.qtable, qcol, liveType, declaredType, ColumnDefaultClause(f, d.dialect)),
		Down:        alterColumnTypeSQL(d.qtable, qcol, declaredType, liveType, previous[source].dflt),
		Destructive: true,
		pgRetypes:   []string{d.ent.GetTable(), d.ent.GetName()},
	})
	return nil
}

func (d *entityDiff) changeKey() error {
	if d.lk == nil {
		return nil
	}
	d.lk.cols = renamedColumns(d.lk.cols, d.renameNewByOld)
	d.keyChanged = !sameKey(d.lk.cols, d.ent.KeyColumns())
	if !d.keyChanged || d.dialect != DialectPostgres {
		return nil
	}
	var tables map[string]map[string]string
	if d.env != nil {
		tables = d.env.tables
	}
	c, err := postgresKeyChange(d.ent, d.all, d.qtable, *d.lk, tables, d.liveReferrers())
	if err != nil {
		return err
	}
	d.changes = append(d.changes, c)
	if d.env != nil {
		d.env.deferred.changes = append(d.env.deferred.changes, c.deferredFKs...)
	}
	return nil
}

func (d *entityDiff) liveReferrers() []string {
	if d.env == nil {
		return nil
	}
	var out []string
	for _, child := range slices.Sorted(maps.Keys(d.env.fks)) {
		for _, fk := range d.env.fks[child] {
			if strings.EqualFold(fk.refTable, d.ent.GetTable()) {
				out = append(out, fkKeepKey(child, fk.cols), fkKeepKey(child, d.env.renamedCols(child, fk.cols, d.all)))
			}
		}
	}
	return out
}

func (d *entityDiff) dropColumns() error {
	var held map[string]bool
	if d.dialect == DialectSQLite {
		held = sqliteHeldColumns(d.ent, d.env)
	}
	for _, name := range slices.Sorted(maps.Keys(d.live)) {
		if !d.drops(name) {
			continue
		}
		qcol, err := query.SafeIdent(name)
		if err != nil {
			return fmt.Errorf("invalid column name %q: %w", name, err)
		}
		if d.dialect == DialectSQLite && ((d.keyChanged && keyHas(d.lk.cols, name)) || held[strings.ToLower(name)]) {
			d.rebuildDrops = append(d.rebuildDrops, name)
			d.rebuildDropNotes += sqliteRebuildDropNote(d.qtable, qcol)
			continue
		}
		downType := d.live[name]
		if downType == "" {
			downType = "TEXT"
		}
		d.changes = append(d.changes, SchemaChange{
			Summary:     fmt.Sprintf("%s: drop column %s", d.ent.GetName(), name),
			SQL:         fmt.Sprintf("ALTER TABLE %s DROP COLUMN %s", ddlIdent(d.qtable), ddlIdent(qcol)),
			Down:        fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s %s", ddlIdent(d.qtable), ddlIdent(qcol), downType),
			Destructive: true,
		})
	}
	return nil
}

func (d *entityDiff) drops(col string) bool {
	low := strings.ToLower(col)
	_, renamed := d.renameNewByOld[low]
	return !renamed && !d.declared[low] && !isFrameworkManagedColumn(col, d.ent)
}

func (d *entityDiff) changeForeignKeys() error {
	if d.env == nil {
		return nil
	}
	if d.env.fks == nil {
		d.fkDiffer = d.env.rebuildFKs[d.ent.GetTable()]
		return nil
	}
	changes, differ, err := foreignKeyChanges(d.ent, d.all, d.dialect, d.qtable, d.env, d.renameNewByOld)
	if err != nil {
		return err
	}
	d.changes = append(d.changes, changes...)
	d.fkDiffer = differ && d.dialect == DialectSQLite
	return nil
}

func (d *entityDiff) flipUniques() error {
	if d.env == nil || d.env.uniques == nil {
		return nil
	}
	prev, ok := lookupKeyCase(d.env.uniques, d.ent.GetTable())
	if !ok {
		return nil
	}
	adds, drops, cleared, err := uniqueFlipChanges(d.ent, d.dialect, d.qtable, d.liveLower, d.renameOldByNew, prev)
	if err != nil {
		return err
	}
	d.uniqueCleared = cleared
	d.changes = slices.Concat(d.changes, drops, adds)
	return nil
}

func (d *entityDiff) dropStaleUniques() error {
	if d.env == nil {
		return nil
	}
	stale, _ := lookupKeyCase(d.env.staleUniques, d.ent.GetTable())
	for _, col := range stale {
		if keyHas(d.uniqueCleared, col) {
			continue
		}
		d.uniqueCleared = append(d.uniqueCleared, col)
		if d.dialect == DialectSQLite {
			continue
		}
		qcol, err := query.SafeIdent(col)
		if err != nil {
			return fmt.Errorf("invalid column name %q: %w", col, err)
		}
		name, err := uniqueIndexName(d.ent, col)
		if err != nil {
			return err
		}
		d.changes = append(d.changes, SchemaChange{
			Summary: fmt.Sprintf("%s: drop unique on %s alone", d.ent.GetName(), col),
			SQL:     dropSingleColumnUniquesSQL(d.qtable, col),
			Down:    createIndexSQL(d.dialect, true, name, d.qtable, ddlIdent(qcol)),
		})
	}
	return nil
}

func (d *entityDiff) changeConstraints() error {
	if d.env == nil {
		return nil
	}
	prevDDL := lookupStringCase(d.env.tableDDL, d.ent.GetTable())
	if prevDDL == "" {
		return nil
	}
	alters, changed, err := constraintChanges(d.ent, d.dialect, d.qtable, prevDDL, d.renameOldByNew, d.defaultOwned)
	if err != nil {
		return err
	}
	d.constraintChanged = changed
	d.changes = append(d.changes, alters...)
	return nil
}

// rebuildReasons says what only a SQLite table rebuild can change, nil when
// nothing needs one.
func (d *entityDiff) rebuildReasons() []string {
	if d.dialect != DialectSQLite {
		return nil
	}
	var retypes, reasons []string
	for _, r := range d.sqliteRetypes {
		retypes = append(retypes, fmt.Sprintf("%s type %s → %s", r.name, r.liveType, r.declaredType))
	}
	if len(retypes) > 0 {
		reasons = append(reasons, "change column "+strings.Join(retypes, ", "))
	}
	if d.keyChanged {
		reasons = append(reasons, keyChangeSummary(d.lk.cols, d.ent.KeyColumns()))
	}
	for _, name := range d.rebuildDrops {
		reasons = append(reasons, "drop column "+name)
	}
	if d.fkDiffer {
		reasons = append(reasons, "change foreign keys to the declared relations")
	}
	if len(d.uniqueCleared) > 0 {
		reasons = append(reasons, "drop unique on "+strings.Join(d.uniqueCleared, ", "))
	}
	if len(d.constraintChanged) > 0 {
		reasons = append(reasons, "change NOT NULL or default on "+strings.Join(d.constraintChanged, ", "))
	}
	return reasons
}

func (d *entityDiff) rebuildSQLite() error {
	reasons := d.rebuildReasons()
	if len(reasons) == 0 {
		return nil
	}
	live := maps.Clone(d.live)
	maps.Copy(live, d.added)
	ent := *d.ent
	ent.Config.Fields = slices.Clone(d.ent.Config.Fields)
	for i := range ent.Config.Fields {
		if field := &ent.Config.Fields[i]; d.deferredRequired[field.Name] {
			field.Required = false
		}
	}
	rebuild, err := sqliteRebuildChange(&ent, d.all, d.dialect, live, d.renameOldByNew, strings.Join(reasons, "; "), false)
	if err != nil {
		return err
	}
	rebuild.SQL = d.rebuildDropNotes + rebuild.SQL
	d.changes = append(d.changes, rebuild)
	return nil
}

func isFrameworkManagedColumn(name string, ent *entity.Entity) bool {
	if ent.Config.Scope.MultiTenant && (name == ent.Config.TenantColumn() || name == "tenant_id") {
		return true
	}
	switch name {
	case "created_at", "updated_at":
		return ent.Config.Timestamps != nil && *ent.Config.Timestamps
	case "deleted_at":
		return ent.Config.Scope.SoftDelete
	}
	return false
}

func canonicalType(s string, dialect Dialect) string {
	t := strings.ToLower(strings.TrimSpace(s))
	if i := strings.IndexByte(t, '('); i >= 0 {
		t = strings.TrimSpace(t[:i])
	}
	if dialect == DialectPostgres {
		switch t {
		case "character varying":
			t = "varchar"
		case "timestamp with time zone":
			t = "timestamptz"
		case "timestamp without time zone":
			t = "timestamp"
		case "numeric":
			t = "decimal"
		case "serial":
			t = "integer"
		case "bigserial":
			t = "bigint"
		case "smallserial":
			t = "smallint"
		}
	}
	return t
}

func typesEquivalent(declared, live string, dialect Dialect) bool {
	d, l := canonicalType(declared, dialect), canonicalType(live, dialect)
	if dialect == DialectPostgres && d == "bigint" && l == "integer" {
		return true
	}
	if d != l {
		return false
	}
	if dialect == DialectPostgres && (d == "varchar" || d == "character" || d == "char") {
		dw, dok := typeWidth(declared)
		lw, lok := typeWidth(live)
		return !dok || !lok || dw == lw
	}
	return true
}

func typeWidth(t string) (string, bool) {
	open := strings.IndexByte(t, '(')
	end := strings.LastIndexByte(t, ')')
	if open < 0 || end < open {
		return "", false
	}
	return strings.ReplaceAll(t[open+1:end], " ", ""), true
}

func alterColumnTypeSQL(qtable, qcol, fromType, newType, defaultClause string) string {
	qtable, qcol = ddlIdent(qtable), ddlIdent(qcol)
	if isTextType(fromType) && isIntegerType(newType) {
		sql := fmt.Sprintf("ALTER TABLE %s ALTER COLUMN %s DROP DEFAULT, ALTER COLUMN %s TYPE %s USING %s::%s",
			qtable, qcol, qcol, newType, qcol, newType)
		if defaultClause != "" {
			sql += fmt.Sprintf(", ALTER COLUMN %s SET%s", qcol, defaultClause)
		}
		return sql
	}
	return fmt.Sprintf("ALTER TABLE %s ALTER COLUMN %s TYPE %s", qtable, qcol, newType)
}

func isTextType(t string) bool {
	switch canonicalType(t, DialectPostgres) {
	case "text", "varchar", "char", "character":
		return true
	}
	return false
}

func isIntegerType(t string) bool {
	switch canonicalType(t, DialectPostgres) {
	case "smallint", "integer", "int", "int2", "int4", "int8", "bigint":
		return true
	}
	return false
}

type retypeCol struct {
	name         string
	liveType     string
	declaredType string
}

func sqliteRebuildChange(ent *entity.Entity, all map[string]*entity.Entity, dialect Dialect, live map[string]string, renameOldByNew map[string]string, summary string, keepUndeclared bool) (SchemaChange, error) {
	qtable, err := query.SafeIdent(ent.GetTable())
	if err != nil {
		return SchemaChange{}, fmt.Errorf("invalid table name %q: %w", ent.GetTable(), err)
	}
	defs, copyCols, err := rebuiltColumns(ent, all, dialect, live, renameOldByNew, keepUndeclared)
	if err != nil {
		return SchemaChange{}, err
	}
	if all != nil {
		fks, err := foreignKeyClauses(ent, all, DialectSQLite)
		if err != nil {
			return SchemaChange{}, err
		}
		defs = append(defs, fks...)
	}

	newTable := sqliteRebuildTable(qtable)
	var b strings.Builder
	fmt.Fprintf(&b, "CREATE TABLE %s (\n\t%s\n)", newTable, strings.Join(defs, ",\n\t"))
	if len(copyCols) > 0 {
		joined := strings.Join(ddlIdents(copyCols), ", ")
		fmt.Fprintf(&b, ";\nINSERT INTO %s (%s) SELECT %s FROM %s", newTable, joined, joined, ddlIdent(qtable))
	}
	fmt.Fprintf(&b, ";\nDROP TABLE %s", ddlIdent(qtable))
	fmt.Fprintf(&b, ";\n%s", sqliteRebuildRename(qtable))
	for _, idx := range entityIndices(ent) {
		b.WriteString(";\n")
		b.WriteString(indexDDL(DialectSQLite, qtable, idx))
	}
	return SchemaChange{
		Summary: fmt.Sprintf("%s: %s (destructive: SQLite cannot alter column types or a primary key in place; table is rebuilt and rows are copied with affinity conversion)",
			ent.GetName(), summary),
		SQL:             b.String(),
		Destructive:     true,
		sqliteRebuildOf: ent.GetName(),
		rebuiltTable:    ent.GetTable(),
		irreversible:    true,
	}, nil
}

// rebuiltColumns is the column definitions of a rebuilt table and the columns
// whose values its rows keep.
func rebuiltColumns(ent *entity.Entity, all map[string]*entity.Entity, dialect Dialect, live, renameOldByNew map[string]string, keepUndeclared bool) (defs, copied []string, err error) {
	if defs, err = columnDefs(ent, all, dialect); err != nil {
		return nil, nil, err
	}
	liveLower := make(map[string]string, len(live))
	for k, v := range live {
		liveLower[strings.ToLower(k)] = v
	}
	for _, f := range ent.GetFields() {
		present := strings.ToLower(f.Name)
		if old, renamed := renameOldByNew[present]; renamed {
			present = old
		}
		if _, ok := liveLower[present]; !ok {
			continue
		}
		q, err := query.SafeIdent(f.Name)
		if err != nil {
			return nil, nil, fmt.Errorf("invalid column name %q: %w", f.Name, err)
		}
		copied = append(copied, q)
	}
	var kept []string
	for _, name := range undeclaredColumns(ent, live, keepUndeclared) {
		q, err := query.SafeIdent(name)
		if err != nil {
			return nil, nil, fmt.Errorf("invalid column name %q: %w", name, err)
		}
		kept = append(kept, fmt.Sprintf("%s %s", ddlIdent(q), liveLower[strings.ToLower(name)]))
		copied = append(copied, q)
	}
	at := len(defs)
	if len(ent.KeyColumns()) > 1 {
		at--
	}
	return slices.Insert(defs, at, kept...), copied, nil
}

func undeclaredColumns(ent *entity.Entity, live map[string]string, every bool) []string {
	declared := make(map[string]bool, len(ent.GetFields()))
	for _, f := range ent.GetFields() {
		declared[strings.ToLower(f.Name)] = true
	}
	var out []string
	for _, name := range slices.Sorted(maps.Keys(live)) {
		low := strings.ToLower(name)
		if !declared[low] && (every || isFrameworkManagedColumn(low, ent)) {
			out = append(out, name)
		}
	}
	return out
}

func execRebuild(ctx context.Context, exec execQueryer, c SchemaChange) error {
	var triggers []string
	if c.rebuiltTable != "" {
		var err error
		if triggers, err = sqliteTableTriggers(ctx, exec, c.rebuiltTable); err != nil {
			return fmt.Errorf("read the table's triggers: %w", err)
		}
	}
	if _, err := exec.ExecContext(ctx, c.SQL); err != nil {
		return err
	}
	for _, ddl := range triggers {
		if _, err := exec.ExecContext(ctx, ddl); err != nil {
			return fmt.Errorf("recreate a trigger the rebuild dropped: %w", err)
		}
	}
	return nil
}

func sqliteTableTriggers(ctx context.Context, q queryer, table string) ([]string, error) {
	schema, base := splitTable(table)
	rows, err := q.QueryContext(ctx, "SELECT sql FROM "+sqliteMaster(table)+
		" WHERE type = 'trigger' AND tbl_name = ? COLLATE NOCASE ORDER BY rowid", base)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var ddl string
		if err := rows.Scan(&ddl); err != nil {
			return nil, err
		}
		out = append(out, inSchema(ddl, schema))
	}
	return out, rows.Err()
}

func sqliteRebuildTable(qtable string) string { return qtable + "__rebuild" }

func sqliteRebuildRename(qtable string) string {
	return fmt.Sprintf("ALTER TABLE %s RENAME TO %s", sqliteRebuildTable(qtable), ddlIdent(tableBase(qtable)))
}

type queryer interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// ReadLiveColumns returns a live table's column name → type, empty when
// the table does not exist. On Postgres the type is data_type with a
// character type's width ("character varying(255)"); on SQLite it is the
// declared type. The table name matches without case.
func ReadLiveColumns(ctx context.Context, db *sql.DB, table string, dialect Dialect) (map[string]string, error) {
	return readLiveColumnsQ(ctx, db, table, dialect)
}

func readLiveColumnsQ(ctx context.Context, q queryer, table string, dialect Dialect) (map[string]string, error) {
	if dialect == DialectPostgres {
		return readLiveColumnsPostgresQ(ctx, q, table)
	}
	return readLiveColumnsSQLiteQ(ctx, q, table)
}

func readEntityColumnsQ(ctx context.Context, q queryer, table string, dialect Dialect) (map[string]string, error) {
	if dialect != DialectPostgres {
		return readLiveColumnsSQLiteQ(ctx, q, table)
	}
	live, err := readLiveColumnsBulkPostgres(ctx, q, []string{table})
	if err != nil || live[table] != nil {
		return live[table], err
	}
	return map[string]string{}, nil
}

// ReadLiveColumnsPostgres is ReadLiveColumns on Postgres: column name →
// data_type, with a character type's width ("character varying(255)").
func ReadLiveColumnsPostgres(ctx context.Context, db *sql.DB, table string) (map[string]string, error) {
	return readLiveColumnsPostgresQ(ctx, db, table)
}

func readLiveColumnsPostgresQ(ctx context.Context, q queryer, table string) (map[string]string, error) {
	schema, name := splitTable(table)
	name = pgIdentCut(name)
	var schemaArg any
	if schema != "" {
		schemaArg = pgIdentCut(schema)
	}
	where := `lower(table_schema) = lower(coalesce($2, current_schema())) AND lower(table_name) = lower($1)`
	rows, err := q.QueryContext(ctx, `
		SELECT column_name, `+pgColumnType("")+`
		FROM information_schema.columns
		WHERE `+where, name, schemaArg)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var name, typ string
		if err := rows.Scan(&name, &typ); err != nil {
			return nil, err
		}
		out[name] = typ
	}
	return out, rows.Err()
}

// ReadLiveColumnsSQLite is ReadLiveColumns on SQLite.
func ReadLiveColumnsSQLite(ctx context.Context, db *sql.DB, table string) (map[string]string, error) {
	return readLiveColumnsSQLiteQ(ctx, db, table)
}

func readLiveColumnsSQLiteQ(ctx context.Context, q queryer, table string) (map[string]string, error) {
	pragma, err := sqlitePragma("table_info", table)
	if err != nil {
		return nil, err
	}
	rows, err := q.QueryContext(ctx, pragma)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var (
			cid          int
			name, typ    string
			notnull, pk  int
			defaultValue sql.NullString
		)
		if err := rows.Scan(&cid, &name, &typ, &notnull, &defaultValue, &pk); err != nil {
			return nil, err
		}
		out[name] = typ
	}
	return out, rows.Err()
}

func buildCreateTableSQL(ent *entity.Entity, all map[string]*entity.Entity, dialect Dialect) (string, error) {
	var none *deferredKeys
	return none.createTableSQL(ent, all, dialect)
}

// createTableSQL renders ent's CREATE TABLE, its foreign keys that wait for
// another table added to k.
func (k *deferredKeys) createTableSQL(ent *entity.Entity, all map[string]*entity.Entity, dialect Dialect) (string, error) {
	if len(ent.GetFields()) == 0 {
		return "", fmt.Errorf("entity %s has no fields", ent.GetName())
	}
	defs, err := columnDefs(ent, all, dialect)
	if err != nil {
		return "", fmt.Errorf("entity %s: %w", ent.GetName(), err)
	}
	safeTable, err := query.SafeIdent(ent.GetTable())
	if err != nil {
		return "", fmt.Errorf("entity %s: invalid table name %q: %w", ent.GetName(), ent.GetTable(), err)
	}
	if all != nil {
		fks, err := declaredForeignKeys(ent, all)
		if err != nil {
			return "", fmt.Errorf("entity %s: %w", ent.GetName(), err)
		}
		for _, fk := range fks {
			if k.waits(ent, fk) {
				k.add(ent, safeTable, fk)
				continue
			}
			defs = append(defs, fk.clause(dialect))
		}
	}
	return fmt.Sprintf("CREATE TABLE IF NOT EXISTS %s (\n\t%s\n)",
		ddlIdent(safeTable), strings.Join(defs, ",\n\t")), nil
}

func columnDefs(ent *entity.Entity, all map[string]*entity.Entity, dialect Dialect) ([]string, error) {
	var columns []string
	keys := ent.KeyColumns()
	for _, f := range ent.GetFields() {
		def, err := columnDef(ent, f, all, dialect, keys)
		if err != nil {
			return nil, err
		}
		columns = append(columns, def)
	}
	if len(keys) > 1 {
		safe, err := query.SafeColumns(keys, "key column")
		if err != nil {
			return nil, err
		}
		columns = append(columns, "PRIMARY KEY ("+strings.Join(ddlIdents(safe), ", ")+")")
	}
	return columns, nil
}

func columnDef(ent *entity.Entity, f schema.Field, all map[string]*entity.Entity, dialect Dialect, keys []string) (string, error) {
	safeCol, err := query.SafeIdent(f.Name)
	if err != nil {
		return "", fmt.Errorf("invalid column name %q: %w", f.Name, err)
	}
	colType := columnSQLType(ent, f, all, dialect)
	def := fmt.Sprintf("%s %s", ddlIdent(safeCol), colType)
	if len(keys) == 1 && keys[0] == f.Name {
		def += " PRIMARY KEY"
	}
	if f.Unique {
		uq, err := uniqueIndexName(ent, f.Name)
		if err != nil {
			return "", err
		}
		if dialect == DialectPostgres && uq != entity.LegacyUniqueKeyName(ent.GetTable(), f.Name) {
			def += " CONSTRAINT " + uq
		}
		def += " UNIQUE"
	}
	c := declaredConstraint(f, keys, dialect, colType)
	if c.notNull {
		def += " NOT NULL"
	}
	return def + c.dflt, nil
}

var reIndexName = regexp.MustCompile(`(?i)\bINDEX\s+(?:CONCURRENTLY\s+)?(?:IF\s+(?:NOT\s+)?EXISTS\s+)?(?:"?[a-zA-Z0-9_]+"?\.)?"?([a-zA-Z0-9_]+)`)

func parseIndexName(ddl string) string {
	m := reIndexName.FindStringSubmatch(ddl)
	if len(m) > 1 {
		return m[1]
	}
	return ""
}

func entityIndices(ent *entity.Entity) []entity.Index {
	if ent == nil {
		return nil
	}
	var out []entity.Index
	for _, idx := range ent.Config.Indices {
		if len(idx.Columns) == 0 && idx.Expression == "" {
			continue
		}
		out = append(out, idx)
	}
	for _, rel := range ent.Config.Relations {
		fks := rel.ForeignKey
		if rel.Type != entity.RelManyToOne || len(fks) == 0 {
			continue
		}
		if len(fks) == 1 && ent.Config.Scope.OwnerField != "" && strings.EqualFold(fks[0], ent.Config.Scope.OwnerField) {
			continue
		}
		hasIdx := slices.ContainsFunc(out, func(idx entity.Index) bool {
			return slices.EqualFunc(idx.Columns, fks, strings.EqualFold)
		})
		if !hasIdx {
			out = append(out, entity.Index{Columns: fks})
		}
	}
	return out
}
