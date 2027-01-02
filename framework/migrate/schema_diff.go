package migrate

import (
	"cmp"
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"maps"

	"regexp"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/core/lazyre"
	"github.com/DonaldMurillo/gofastr/core/query"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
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
	clearedUniques  []string // the columns whose unique-alone index a rebuild is there to drop
	renamedFrom     map[string]string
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
	env, keys, err := readLiveSchema(ctx, db, ordered, all, dialect)
	if err != nil {
		return nil, err
	}
	var out []SchemaChange
	for _, ent := range ordered {
		if !isManagedEntity(ent) {
			continue
		}
		var lk *liveKey
		if k, ok := keys[ent.GetTable()]; ok {
			lk = &k
		}
		changes, err := diffEntity(ent, all, dialect, env.tables[ent.GetTable()], lk, env)
		if err != nil {
			return nil, fmt.Errorf("diff %s: %w", ent.GetName(), err)
		}
		out = append(out, changes...)
	}
	if err := env.retypedKeyChanges(all, dialect); err != nil {
		return nil, err
	}
	pivotChanges, err := diffLivePivots(ctx, db, ordered, all, dialect, env)
	if err != nil {
		return nil, err
	}
	return withoutRepeats(slices.Concat(env.dropped, out, env.deferred, pivotChanges)), nil
}

func diffLivePivots(ctx context.Context, db *sql.DB, ordered []*entity.Entity, all map[string]*entity.Entity, dialect Dialect, env *fkDiffEnv) ([]SchemaChange, error) {
	if err := checkLivePivots(ctx, db, ordered, all, dialect, env); err != nil {
		return nil, err
	}
	return diffPivotTables(ordered, all, dialect, env.tables)
}

func readLiveSchema(ctx context.Context, db *sql.DB, ordered []*entity.Entity, all map[string]*entity.Entity, dialect Dialect) (*fkDiffEnv, map[string]liveKey, error) {
	live, err := ReadLiveColumnsBulk(ctx, db, managedTables(ordered), dialect)
	if err != nil {
		return nil, nil, err
	}
	existing := existingEntityTables(ordered, live)
	found, err := readLiveKeysQ(ctx, db, existing, dialect)
	if err != nil {
		return nil, nil, err
	}
	keys := make(map[string]liveKey, len(existing))
	for _, table := range existing {
		keys[table] = found[table]
	}
	fks, err := readLiveForeignKeysQ(ctx, db, existing, dialect)
	if err != nil {
		return nil, nil, err
	}
	canonicalRefTables(fks, all, dialect)
	env := &fkDiffEnv{fks: fks, tables: live, keyChanged: map[string][]string{}, staleUniques: map[string][]string{}}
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
	}
	for _, ent := range ordered {
		table := ent.GetTable()
		if !isManagedEntity(ent) || !slices.Contains(existing, table) {
			continue
		}
		env.staleUniques[table] = staleUniqueColumns(ent, uniquesAlone(keptIndexes(ent, indexes[table], dialect)), dialect)
		if dialect == DialectPostgres {
			env.noteKeyChange(ent, keys[table].cols)
		}
	}
	return env, keys, nil
}

// noteKeyChange records live, the key ent's Postgres table has, under the
// names its columns will have, if ent declares another.
func (env *fkDiffEnv) noteKeyChange(ent *entity.Entity, live []string) {
	table := ent.GetTable()
	key := renamedColumns(uncutKey(ent, live, DialectPostgres), renamesApplied(ent, uncutLiveColumns(ent, lookupFoldVal(env.tables, table), DialectPostgres)))
	if !sameKey(key, ent.KeyColumns()) {
		env.keyChanged[strings.ToLower(table)] = key
	}
}

func (env *fkDiffEnv) beforeKeyChanges(spec pivotSpec) {
	for i, fk := range spec.fks {
		if live, changes := env.keyChanged[strings.ToLower(fk.refTable)]; changes {
			spec.fks[i].refCols = live
		}
	}
}

func managedTables(ordered []*entity.Entity) []string {
	var tables, through []string
	for _, ent := range ordered {
		if isManagedEntity(ent) {
			tables = append(tables, ent.GetTable())
		}
		for _, rel := range ent.Config.Relations {
			if rel.Type == entity.RelManyToMany && rel.Through != "" &&
				!slices.ContainsFunc(through, func(t string) bool { return strings.EqualFold(t, rel.Through) }) {
				through = append(through, rel.Through)
			}
		}
	}
	return append(tables, through...)
}

func checkLivePivots(ctx context.Context, db *sql.DB, ordered []*entity.Entity, all map[string]*entity.Entity, dialect Dialect, env *fkDiffEnv) error {
	for ent, relation := range generatedPivots(ordered, all) {
		if len(lookupFoldVal(env.tables, relation.Through)) == 0 {
			continue
		}
		spec, err := buildPivotSpec(ent, relation, all, dialect)
		if err != nil {
			return err
		}
		env.beforeKeyChanges(spec)
		fks, err := checkLivePivotConstraints(ctx, db, spec, dialect)
		if err != nil {
			return err
		}
		env.releasePivotKeys(spec.Safe, fks, all, dialect)
	}
	return nil
}

func diffPivotTables(ordered []*entity.Entity, all map[string]*entity.Entity, dialect Dialect, existingTables map[string]map[string]string) ([]SchemaChange, error) {
	out, err := newCircleForeignKeys(ordered, all, dialect, existingTables)
	if err != nil {
		return nil, err
	}
	for ent, rel := range generatedPivots(ordered, all) {
		spec, err := buildPivotSpec(ent, rel, all, dialect)
		if err != nil {
			return nil, err
		}
		if cols := lookupFoldVal(existingTables, rel.Through); len(cols) > 0 {
			if err := checkPivotColumns(spec, cols, dialect); err != nil {
				return nil, err
			}
			continue
		}
		out = append(out,
			SchemaChange{Summary: fmt.Sprintf("%s: create pivot table", rel.Through), SQL: spec.DDL, Down: spec.DropDDL},
			SchemaChange{Summary: fmt.Sprintf("%s: index %s", rel.Through, rel.ForeignKeyTarget), SQL: spec.IndexDDL, Down: spec.DropIndexDDL},
		)
	}
	return out, nil
}

func newCircleForeignKeys(ordered []*entity.Entity, all map[string]*entity.Entity, dialect Dialect, existingTables map[string]map[string]string) ([]SchemaChange, error) {
	var out []SchemaChange
	for _, ent := range ordered {
		if !isManagedEntity(ent) || len(lookupFoldVal(existingTables, ent.GetTable())) > 0 {
			continue
		}
		later, err := circleForeignKeys(ent, all, dialect)
		if err != nil {
			return nil, err
		}
		out = append(out, later...)
	}
	return out, nil
}

func checkPivotColumns(spec pivotSpec, live map[string]string, dialect Dialect) error {
	live = uncutLiveColumns(spec.links, live, dialect)
	for _, column := range slices.Sorted(maps.Keys(spec.Cols)) {
		actual := lookupFoldVal(live, column)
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
	if slices.ContainsFunc(changes, func(c SchemaChange) bool { return c.sqliteRebuildOf != "" }) {
		return applySQLiteRebuild(ctx, db, changes)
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
		} else {
			out = append(out, v)
		}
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
		if err := refusingOrphans(ctx, tx, false, func() error {
			for i, c := range changes {
				if err := execRebuild(ctx, tx, c); err != nil {
					applied = i
					return fmt.Errorf("apply %q: %w", c.Summary, err)
				}
			}
			return nil
		}); err != nil {
			return err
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
		return createEntityChanges(ent, all, dialect, qtable)
	}
	d := newEntityDiff(ent, all, dialect, qtable, live, env)
	if lk != nil {
		d.lk = &liveKey{constraint: lk.constraint, cols: uncutKey(ent, lk.cols, dialect), indexes: maps.Clone(lk.indexes)}
	}
	for _, step := range []func() error{
		d.renameColumns, d.addColumns, d.retypeColumns, d.changeKey, d.dropColumns,
		d.changeForeignKeys, d.flipUniques, d.dropStaleUniques, d.changeConstraints,
		d.rebuildSQLite, d.replaceIndexes,
	} {
		if err := step(); err != nil {
			return nil, err
		}
	}
	return d.changes, nil
}

func createEntityChanges(ent *entity.Entity, all map[string]*entity.Entity, dialect Dialect, qtable string) ([]SchemaChange, error) {
	ddl, err := buildCreateTableSQL(ent, all, dialect)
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

	renameOldByNew    map[string]string
	renameNewByOld    map[string]string
	added             map[string]string
	deferredRequired  map[string]bool
	defaultOwned      map[string]bool
	keyChanged        bool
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
		liveLower: make(map[string]string, len(live)), declared: make(map[string]bool, len(ent.GetFields())),
		renameOldByNew: map[string]string{}, added: map[string]string{},
		deferredRequired: map[string]bool{}, defaultOwned: map[string]bool{},
	}
	for k, v := range live {
		d.liveLower[strings.ToLower(k)] = v
	}
	for _, f := range ent.GetFields() {
		d.declared[strings.ToLower(f.Name)] = true
	}
	return d
}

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
	colType, defaultClause := columnSQLType(d.ent, f, d.all, d.dialect), ColumnDefaultClause(f, d.dialect)
	summary, nullable := fmt.Sprintf("%s: add column %s %s", d.ent.GetName(), f.Name, colType), ""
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
		SQL:     fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s %s%s%s", ddlIdent(d.qtable), ddlIdent(qcol), colType, nullable, defaultClause),
		Down:    fmt.Sprintf("ALTER TABLE %s DROP COLUMN %s", ddlIdent(d.qtable), ddlIdent(qcol)),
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
		if name, err := query.SafeIdent(parseIndexName(ddl)); err == nil {
			d.changes = append(d.changes, SchemaChange{
				Summary: fmt.Sprintf("%s: index %s", d.ent.GetName(), name),
				SQL:     ddl,
				Down:    dropIndexSQL(d.qtable, name),
			})
		}
	}
}

func (d *entityDiff) retypeColumns() error {
	var previous map[string]colConstraint
	if d.env != nil {
		previous, _ = recordedConstraints(lookupFoldVal(d.env.tableDDL, d.ent.GetTable()))
	}
	for _, f := range d.ent.GetFields() {
		if f.RawType == "" {
			if err := d.retypeColumn(f, previous); err != nil {
				return err
			}
		}
	}
	return nil
}

func (d *entityDiff) retypeColumn(f schema.Field, previous map[string]colConstraint) error {
	low := strings.ToLower(f.Name)
	source := cmp.Or(d.renameOldByNew[low], low)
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
	newDefault := ColumnDefaultClause(f, d.dialect)
	oldDefault := previous[source].dflt
	explicit := needsExplicitCast(liveType, declaredType) || needsExplicitCast(declaredType, liveType)
	if explicit {
		d.defaultOwned[low] = true
	}
	manageDefault := explicit && (newDefault != "" || oldDefault != "")
	d.changes = append(d.changes, SchemaChange{
		Summary:     fmt.Sprintf("%s: change column %s type %s → %s (destructive: data conversion may be required)", d.ent.GetName(), f.Name, liveType, declaredType),
		SQL:         alterColumnTypeWithDefault(d.qtable, qcol, liveType, declaredType, newDefault, manageDefault),
		Down:        alterColumnTypeWithDefault(d.qtable, qcol, declaredType, liveType, oldDefault, manageDefault),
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
		d.env.deferred = append(d.env.deferred, c.deferredFKs...)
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
		if d.dialect == DialectPostgres {
			d.replaceIndexesOver(name)
		}
		d.changes = append(d.changes, SchemaChange{
			Summary:     fmt.Sprintf("%s: drop column %s", d.ent.GetName(), name),
			SQL:         fmt.Sprintf("ALTER TABLE %s DROP COLUMN %s", ddlIdent(d.qtable), ddlIdent(qcol)),
			Down:        fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s %s", ddlIdent(d.qtable), ddlIdent(qcol), cmp.Or(d.live[name], "TEXT")),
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
	if d.env == nil || d.env.fks == nil {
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
	prev, ok := lookupFold(d.env.uniques, d.ent.GetTable())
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
	for _, col := range lookupFoldVal(d.env.staleUniques, d.ent.GetTable()) {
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
	prevDDL := lookupFoldVal(d.env.tableDDL, d.ent.GetTable())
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
	rebuild.clearedUniques, rebuild.renamedFrom = d.uniqueCleared, d.renameOldByNew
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

var pgCanonicalTypes = map[string]string{
	"character varying":           "varchar",
	"timestamp with time zone":    "timestamptz",
	"timestamp without time zone": "timestamp",
	"numeric":                     "decimal",
	"serial":                      "integer",
	"bigserial":                   "bigint",
	"smallserial":                 "smallint",
}

func canonicalType(s string, dialect Dialect) string {
	t := strings.ToLower(strings.TrimSpace(s))
	if i := strings.IndexByte(t, '('); i >= 0 {
		t = strings.TrimSpace(t[:i])
	}
	if dialect == DialectPostgres {
		return cmp.Or(pgCanonicalTypes[t], t)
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
	open, end := strings.IndexByte(t, '('), strings.LastIndexByte(t, ')')
	if open < 0 || end < open {
		return "", false
	}
	return strings.ReplaceAll(t[open+1:end], " ", ""), true
}

func alterColumnTypeSQL(qtable, qcol, fromType, newType, defaultClause string) string {
	return alterColumnTypeWithDefault(qtable, qcol, fromType, newType, defaultClause, false)
}

func alterColumnTypeWithDefault(qtable, qcol, fromType, newType, defaultClause string, manageDefault bool) string {
	qtable, qcol = ddlIdent(qtable), ddlIdent(qcol)
	using := explicitCastUsing(qcol, fromType, newType)
	if using == "" && !manageDefault {
		return fmt.Sprintf("ALTER TABLE %s ALTER COLUMN %s TYPE %s", qtable, qcol, newType)
	}
	sql := fmt.Sprintf("ALTER TABLE %s ALTER COLUMN %s DROP DEFAULT, ALTER COLUMN %s TYPE %s", qtable, qcol, qcol, newType)
	if using != "" {
		sql += " USING " + using
	}
	if defaultClause != "" {
		sql += fmt.Sprintf(", ALTER COLUMN %s SET%s", qcol, defaultClause)
	}
	return sql
}

func needsExplicitCast(fromType, newType string) bool {
	return explicitCastUsing("c", fromType, newType) != ""
}

func explicitCastUsing(qcol, fromType, newType string) string {
	if isTextType(fromType) && isNonTextCastTarget(newType) {
		return qcol + "::" + newType
	}
	if isIntegerType(fromType) && isBoolType(newType) {
		return "(" + qcol + " <> 0)"
	}
	if isBoolType(fromType) && isIntegerType(newType) {
		return qcol + "::int::" + newType
	}
	return ""
}

func isTextType(t string) bool    { return typeFamily(canonicalType(t, DialectPostgres)) == "TEXT" }
func isIntegerType(t string) bool { return typeFamily(canonicalType(t, DialectPostgres)) == "INTEGER" }

func isBoolType(t string) bool {
	switch canonicalType(t, DialectPostgres) {
	case "boolean", "bool":
		return true
	}
	return false
}

func isNonTextCastTarget(t string) bool {
	if isIntegerType(t) || isBoolType(t) {
		return true
	}
	switch canonicalType(t, DialectPostgres) {
	case "double precision", "real", "float4", "float8", "decimal", "numeric",
		"timestamptz", "timestamp", "date", "jsonb", "json", "uuid":
		return true
	}
	return false
}

type retypeCol struct {
	name, liveType, declaredType string
}

func sqliteRebuildChange(ent *entity.Entity, all map[string]*entity.Entity, dialect Dialect, live map[string]string, renameOldByNew map[string]string, summary string, keepUndeclared bool) (SchemaChange, error) {
	qtable, err := query.SafeIdent(ent.GetTable())
	if err != nil {
		return SchemaChange{}, fmt.Errorf("invalid table name %q: %w", ent.GetTable(), err)
	}
	liveLower := make(map[string]string, len(live))
	for k, v := range live {
		liveLower[strings.ToLower(k)] = v
	}
	defs, err := columnDefs(ent, all, dialect)
	if err != nil {
		return SchemaChange{}, err
	}
	copyCols, err := rebuiltColumns(ent, liveLower, renameOldByNew)
	if err != nil {
		return SchemaChange{}, err
	}
	managed, err := query.SafeColumns(undeclaredColumns(ent, live, keepUndeclared), "column name")
	if err != nil {
		return SchemaChange{}, err
	}
	kept := make([]string, len(managed))
	for i, q := range managed {
		kept[i] = fmt.Sprintf("%s %s", ddlIdent(q), liveLower[strings.ToLower(q)])
	}
	copyCols = append(copyCols, managed...)
	at := len(defs)
	if len(ent.KeyColumns()) > 1 {
		at--
	}
	defs = slices.Insert(defs, at, kept...)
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
	fmt.Fprintf(&b, ";\nDROP TABLE %s;\n%s", ddlIdent(qtable), sqliteRebuildRename(qtable))
	for _, idx := range entityIndices(ent) {
		b.WriteString(";\n" + indexDDL(DialectSQLite, qtable, idx))
	}
	return SchemaChange{
		Summary: fmt.Sprintf("%s: %s (destructive: SQLite cannot alter column types or a primary key in place; table is rebuilt and rows are copied with affinity conversion)",
			ent.GetName(), summary),
		SQL: b.String(), Destructive: true, sqliteRebuildOf: ent.GetName(), rebuiltTable: ent.GetTable(), irreversible: true,
	}, nil
}

// rebuiltColumns are the declared columns whose rows a rebuild copies: those
// the live table has, under the name a rename hint gives them.
func rebuiltColumns(ent *entity.Entity, liveLower, renameOldByNew map[string]string) ([]string, error) {
	var out []string
	for _, f := range ent.GetFields() {
		if _, ok := liveLower[cmp.Or(renameOldByNew[strings.ToLower(f.Name)], strings.ToLower(f.Name))]; ok {
			out = append(out, f.Name)
		}
	}
	return query.SafeColumns(out, "column name")
}

// undeclaredColumns are the live columns a rebuild keeps although ent has no
// such field: the framework's own, or all of them.
func undeclaredColumns(ent *entity.Entity, live map[string]string, keepAll bool) []string {
	return slices.DeleteFunc(slices.Sorted(maps.Keys(live)), func(name string) bool {
		_, declared := declaredField(ent, name)
		return declared || (!keepAll && !isFrameworkManagedColumn(strings.ToLower(name), ent))
	})
}

func execRebuild(ctx context.Context, exec execQueryer, c SchemaChange) error {
	var triggers []string
	var indexes []handIndex
	if c.rebuiltTable != "" {
		var err error
		if triggers, err = sqliteTableTriggers(ctx, exec, c.rebuiltTable); err != nil {
			return fmt.Errorf("read the table's triggers: %w", err)
		}
		if indexes, err = sqliteTableIndexes(ctx, exec, c.rebuiltTable); err != nil {
			return fmt.Errorf("read the table's indexes: %w", err)
		}
	}
	if _, err := exec.ExecContext(ctx, c.SQL); err != nil {
		return err
	}
	if err := restoreIndexes(ctx, exec, c, indexes); err != nil {
		return err
	}
	for _, ddl := range triggers {
		if _, err := exec.ExecContext(ctx, ddl); err != nil {
			return fmt.Errorf("recreate a trigger the rebuild dropped: %w", err)
		}
	}
	return nil
}

// handIndex is an index of a table about to be rebuilt, as CREATE INDEX wrote it.
type handIndex struct {
	name, ddl string
	unique    bool
	cols      []string // "" for an expression
}

// frameworkNamed reports an index under the name the migrator gives a
// declared index or unique field on those columns, or gave it under the
// names renamedFrom holds for them.
func (x handIndex) frameworkNamed(table string, renamedFrom map[string]string) bool {
	if slices.Contains(x.cols, "") {
		return false
	}
	was := make([]string, len(x.cols))
	for i, col := range x.cols {
		was[i] = cmp.Or(renamedFrom[strings.ToLower(col)], col)
	}
	for _, cols := range [][]string{x.cols, was} {
		if strings.EqualFold(x.name, defaultIndexName(table, cols)) ||
			(len(cols) == 1 && strings.EqualFold(x.name, entity.UniqueKeyName(table, cols[0]))) {
			return true
		}
	}
	return false
}

// sqliteTableIndexes reads the indexes a CREATE INDEX made on table. The ones
// a UNIQUE or PRIMARY KEY constraint made have no sql and come back with the table.
func sqliteTableIndexes(ctx context.Context, q queryer, table string) ([]handIndex, error) {
	schema, base := splitTable(table)
	rows, err := q.QueryContext(ctx, "SELECT name, sql FROM "+sqliteMaster(table)+
		" WHERE type = 'index' AND tbl_name = ? COLLATE NOCASE AND sql IS NOT NULL ORDER BY rowid", base)
	if err != nil {
		return nil, err
	}
	var out []handIndex
	for rows.Next() {
		var x handIndex
		if err := rows.Scan(&x.name, &x.ddl); err != nil {
			rows.Close()
			return nil, err
		}
		x.unique = strings.HasPrefix(strings.ToUpper(strings.TrimSpace(x.ddl)), "CREATE UNIQUE")
		x.ddl = inSchema(x.ddl, schema)
		out = append(out, x)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	for i := range out {
		if out[i].cols, err = sqliteNames(ctx, q, "SELECT coalesce(name, '') FROM "+pragmaFunc(schema, "index_info")+" ORDER BY seqno", out[i].name); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// pragmaFunc is a pragma's table function taking one argument, read from
// schema when one is named. The schema goes in as the function's last
// argument, the form SQLite documents; a schema prefix is not one.
func pragmaFunc(schema, name string) string {
	if schema != "" {
		return "pragma_" + name + "(?, " + sqlText(schema) + ")"
	}
	return "pragma_" + name + "(?)"
}

func sqliteNames(ctx context.Context, q queryer, stmt string, args ...any) ([]string, error) {
	rows, err := q.QueryContext(ctx, stmt, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		out = append(out, name)
	}
	return out, rows.Err()
}

// restoreIndexes creates again the hand-made indexes the rebuild's DROP TABLE
// took. It leaves out an index on a column the rebuild dropped, one under a
// name the migrator gives, and the unique index on one column that the
// rebuild is there to drop.
func restoreIndexes(ctx context.Context, exec execQueryer, c SchemaChange, indexes []handIndex) error {
	if len(indexes) == 0 {
		return nil
	}
	schema, base := splitTable(c.rebuiltTable)
	now, err := sqliteNames(ctx, exec, "SELECT lower(name) FROM "+sqliteMaster(c.rebuiltTable)+" WHERE type = 'index' AND tbl_name = ? COLLATE NOCASE", base)
	if err != nil {
		return fmt.Errorf("read the rebuilt table's indexes: %w", err)
	}
	cols, err := sqliteNames(ctx, exec, "SELECT lower(name) FROM "+pragmaFunc(schema, "table_info"), base)
	if err != nil {
		return fmt.Errorf("read the rebuilt table's columns: %w", err)
	}
	for _, x := range indexes {
		if slices.Contains(now, strings.ToLower(x.name)) || !x.comesBack(c, cols) {
			continue
		}
		if _, err := exec.ExecContext(ctx, x.ddl); err != nil {
			if !x.computed() {
				return fmt.Errorf("recreate index %s the rebuild dropped: %w", x.name, err)
			}
			slog.Warn("migrate: a hand-made index was not made again after its table was rebuilt, since its expression or WHERE no longer fits the table",
				"table", c.rebuiltTable, "index", x.name, "error", err)
		}
	}
	return nil
}

// computed reports an index over an expression or with a WHERE. SQLite names
// no column for either, so whether one still fits a rebuilt table is known
// only by making it again.
func (x handIndex) computed() bool {
	return slices.Contains(x.cols, "") || whereKeyword.MatchString(x.ddl)
}

var whereKeyword = regexp.MustCompile(`(?i)\bWHERE\b`)

// comesBack reports whether a rebuild that dropped x should create it again,
// given the lower-cased columns the rebuilt table has.
func (x handIndex) comesBack(c SchemaChange, cols []string) bool {
	if x.unique && len(x.cols) == 1 && keyHas(c.clearedUniques, x.cols[0]) {
		return false
	}
	if x.frameworkNamed(c.rebuiltTable, c.renamedFrom) {
		return false // the app declared it once and no longer does
	}
	return !slices.ContainsFunc(x.cols, func(col string) bool { return col != "" && !slices.Contains(cols, strings.ToLower(col)) })
}

func sqliteTableTriggers(ctx context.Context, q queryer, table string) ([]string, error) {
	schema, base := splitTable(table)
	var out []string
	err := forEachRow(ctx, q, "SELECT sql FROM "+sqliteMaster(table)+
		" WHERE type = 'trigger' AND tbl_name = ? COLLATE NOCASE ORDER BY rowid", []any{base}, func(rows *sql.Rows) error {
		var ddl string
		if err := rows.Scan(&ddl); err != nil {
			return err
		}
		out = append(out, inSchema(ddl, schema))
		return nil
	})
	return out, err
}

func sqliteRebuildTable(qtable string) string { return ddlIdent(qtable + "__rebuild") }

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
	var schemaArg any
	if schema != "" {
		schemaArg = pgIdentCut(schema)
	}
	stmt := `SELECT column_name, ` + pgColumnType("") + `
		FROM information_schema.columns
		WHERE lower(table_schema) = lower(coalesce($2, current_schema())) AND lower(table_name) = lower($1)`
	out := map[string]string{}
	err := forEachRow(ctx, q, stmt, []any{pgIdentCut(name), schemaArg}, func(rows *sql.Rows) error {
		var colName, typ string
		if err := rows.Scan(&colName, &typ); err != nil {
			return err
		}
		out[colName] = typ
		return nil
	})
	return out, err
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
	out := map[string]string{}
	err = forEachRow(ctx, q, pragma, nil, func(rows *sql.Rows) error {
		var cid, notnull, pk int
		var name, typ string
		var defaultValue sql.NullString
		if err := rows.Scan(&cid, &name, &typ, &notnull, &defaultValue, &pk); err != nil {
			return err
		}
		out[name] = typ
		return nil
	})
	return out, err
}

func buildCreateTableSQL(ent *entity.Entity, all map[string]*entity.Entity, dialect Dialect) (string, error) {
	return createTableSQL(ent, all, dialect, func(fk declaredFK) bool {
		return dialect != DialectPostgres || !inCircle(ent, fk, all)
	})
}

func wholeTableSQL(ent *entity.Entity, all map[string]*entity.Entity, dialect Dialect) (string, error) {
	return createTableSQL(ent, all, dialect, func(declaredFK) bool { return true })
}

func createTableSQL(ent *entity.Entity, all map[string]*entity.Entity, dialect Dialect, holds func(declaredFK) bool) (string, error) {
	if len(ent.GetFields()) == 0 {
		return "", fmt.Errorf("entity %s has no fields", ent.GetName())
	}
	columns, err := columnDefs(ent, all, dialect)
	if err != nil {
		return "", fmt.Errorf("entity %s: %w", ent.GetName(), err)
	}
	if all != nil {
		fks, err := declaredForeignKeys(ent, all)
		if err != nil {
			return "", fmt.Errorf("entity %s: %w", ent.GetName(), err)
		}
		for _, fk := range fks {
			if holds(fk) {
				columns = append(columns, fk.clause(dialect))
			}
		}
	}
	safeTable, err := query.SafeIdent(ent.GetTable())
	if err != nil {
		return "", fmt.Errorf("entity %s: invalid table name %q: %w", ent.GetName(), ent.GetTable(), err)
	}
	return fmt.Sprintf("CREATE TABLE IF NOT EXISTS %s (\n\t%s\n)", ddlIdent(safeTable), strings.Join(columns, ",\n\t")), nil
}

func columnDefs(ent *entity.Entity, all map[string]*entity.Entity, dialect Dialect) ([]string, error) {
	keys := ent.KeyColumns()
	columns := make([]string, 0, len(ent.GetFields())+1)
	for _, f := range ent.GetFields() {
		col, err := columnDef(ent, f, all, dialect, keys)
		if err != nil {
			return nil, err
		}
		columns = append(columns, col)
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
	col := fmt.Sprintf("%s %s", ddlIdent(safeCol), colType)
	if len(keys) == 1 && keys[0] == f.Name {
		col += " PRIMARY KEY"
	}
	if f.Unique {
		uq, err := uniqueIndexName(ent, f.Name)
		if err != nil {
			return "", err
		}
		if dialect == DialectPostgres && uq != entity.LegacyUniqueKeyName(ent.GetTable(), f.Name) {
			col += " CONSTRAINT " + uq
		}
		col += " UNIQUE"
	}
	c := declaredConstraint(f, keys, dialect, colType)
	if c.notNull {
		col += " NOT NULL"
	}
	return col + c.dflt, nil
}

var reIndexName = lazyre.Pattern{Expr: `(?i)\bINDEX\s+(?:CONCURRENTLY\s+)?(?:IF\s+(?:NOT\s+)?EXISTS\s+)?(?:"?[a-zA-Z0-9_]+"?\.)?"?([a-zA-Z0-9_]+)`}

func parseIndexName(ddl string) string {
	if m := reIndexName.FindStringSubmatch(ddl); len(m) > 1 {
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
		if len(idx.Columns) > 0 || idx.Expression != "" {
			out = append(out, idx)
		}
	}
	for _, rel := range ent.Config.Relations {
		fks := rel.ForeignKey
		if rel.Type != entity.RelManyToOne || len(fks) == 0 || ownsColumn(ent, fks) {
			continue
		}
		if !slices.ContainsFunc(out, func(idx entity.Index) bool { return slices.EqualFunc(idx.Columns, fks, strings.EqualFold) }) {
			out = append(out, entity.Index{Columns: fks})
		}
	}
	if scopeCols := scopeIndexColumns(ent); len(scopeCols) > 0 && !hasPrefixIndex(ent, out, scopeCols) {
		out = append(out, entity.Index{Columns: scopeCols})
	}
	return out
}

func entityFieldByName(ent *entity.Entity, name string) (schema.Field, bool) {
	for _, f := range ent.GetFields() {
		if strings.EqualFold(f.Name, name) {
			return f, true
		}
	}
	return schema.Field{}, false
}

func hasSingleColBelongsTo(ent *entity.Entity, col string) bool {
	for _, rel := range ent.Config.Relations {
		if rel.Type == entity.RelManyToOne && len(rel.ForeignKey) == 1 && strings.EqualFold(rel.ForeignKey[0], col) {
			return true
		}
	}
	return false
}

func scopeIndexColumns(ent *entity.Entity) []string {
	scope := ent.Config.Scope
	if scope == nil {
		return nil
	}
	var cols []string
	if scope.MultiTenant {
		if f, ok := entityFieldByName(ent, ent.Config.TenantColumn()); ok {
			cols = append(cols, f.Name)
		}
	}
	for _, rawOwner := range strings.Split(scope.OwnerField, ",") {
		if rawOwner == "" {
			continue
		}
		f, ok := entityFieldByName(ent, rawOwner)
		if !ok || slices.ContainsFunc(cols, func(c string) bool { return strings.EqualFold(c, f.Name) }) {
			continue
		}
		// Honor migrate/owner-column-has-no-foreign-key: a one-column belongs_to on
		// Scope.OwnerField gets no automatic single-column index.
		if len(cols) == 0 && hasSingleColBelongsTo(ent, f.Name) {
			continue
		}
		cols = append(cols, f.Name)
		break
	}
	return cols
}

func colsArePrefix(indexCols, prefix []string) bool {
	if len(prefix) == 0 || len(indexCols) < len(prefix) {
		return false
	}
	for i, p := range prefix {
		if !strings.EqualFold(indexCols[i], p) {
			return false
		}
	}
	return true
}

func hasPrefixIndex(ent *entity.Entity, out []entity.Index, cols []string) bool {
	if colsArePrefix(ent.KeyColumns(), cols) {
		return true
	}
	if len(cols) == 1 {
		if f, ok := entityFieldByName(ent, cols[0]); ok && f.Unique {
			return true
		}
	}
	for _, idx := range out {
		if idx.Expression == "" && colsArePrefix(idx.Columns, cols) {
			return true
		}
	}
	return false
}
