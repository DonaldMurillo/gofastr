package migrate

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"iter"
	"log/slog"
	"maps"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	coremig "github.com/DonaldMurillo/gofastr/core/migrate"
	"github.com/DonaldMurillo/gofastr/core/query"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/internal/dsnredact"
)

var jsonNumberLiteral = regexp.MustCompile(`^-?(?:0|[1-9][0-9]*)(?:\.[0-9]+)?(?:[eE][+-]?[0-9]+)?$`)

// Dialect identifies the SQL dialect the migrator emits for.
type Dialect = coremig.Dialect

// The dialects the migrator supports.
const (
	DialectSQLite   = coremig.DialectSQLite
	DialectPostgres = coremig.DialectPostgres
)

// DetectDialect returns the dialect of an open *sql.DB, Postgres when
// SELECT version() names it and SQLite otherwise. When the probe cannot
// reach the database it logs and returns SQLite; a caller that decides
// anything beyond DDL types uses DetectDialectStrict.
func DetectDialect(db *sql.DB) Dialect {
	d, err := DetectDialectStrict(db)
	if err != nil {
		slog.Default().Warn("migrate: dialect probe failed; assuming SQLite for best-effort caller",
			"err", err)
		return DialectSQLite
	}
	return d
}

// DetectDialectStrict is DetectDialect that returns an error, never a
// guess, when the probe keeps failing for a transient reason.
func DetectDialectStrict(db *sql.DB) (Dialect, error) {
	return DetectDialectStrictContext(context.Background(), db)
}

// DetectDialectStrictContext is DetectDialectStrict with the caller's
// context bounding both the query attempts and the waits between them.
func DetectDialectStrictContext(ctx context.Context, db *sql.DB) (Dialect, error) {
	const attempts = 3
	var lastErr error
	for i := range attempts {
		probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		pg, err := query.ProbePostgres(probeCtx, db)
		cancel()
		if err := ctx.Err(); err != nil {
			return "", err
		}
		if err == nil {
			if pg {
				return DialectPostgres, nil
			}
			return DialectSQLite, nil
		}
		lastErr = err
		if !isTransientProbeErr(err) {
			return DialectSQLite, nil
		}
		if i < attempts-1 {
			timer := time.NewTimer(time.Duration(i+1) * 100 * time.Millisecond)
			select {
			case <-ctx.Done():
				timer.Stop()
				return "", ctx.Err()
			case <-timer.C:
			}
		}
	}
	return "", fmt.Errorf("dialect probe failed after %d attempts: %w "+
		"(check the database connection / DATABASE_URL)", attempts, dsnredact.Error(lastErr))
}

func isConnectionErr(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	for _, frag := range []string{
		"unable to open database file",
		"connection refused",
		"connection reset",
		"no such host",
		"dial tcp",
		"i/o timeout",
		"broken pipe",
		"admin shutdown",
		"server closed the connection",
	} {
		if strings.Contains(msg, frag) {
			return true
		}
	}
	return false
}

func wrapConnErr(err error) error {
	if err == nil || !isConnectionErr(err) {
		return err
	}
	return fmt.Errorf("%w (cannot reach the database: check the database connection / DATABASE_URL)", err)
}

func isTransientProbeErr(err error) bool {
	msg := stripQuoted(strings.ToLower(err.Error()))
	for _, deterministic := range []string{"no such function", "unknown function", "syntax error"} {
		if strings.Contains(msg, deterministic) {
			return false
		}
	}
	return true
}

func stripQuoted(msg string) string {
	var b strings.Builder
	inQuote := false
	for _, r := range msg {
		if r == '"' {
			inQuote = !inQuote
			continue
		}
		if !inQuote {
			b.WriteRune(r)
		}
	}
	return b.String()
}

type execQueryer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// AutoMigrate is AutoMigrateContext with a background context.
func AutoMigrate(db *sql.DB, registry entity.Registry) error {
	return AutoMigrateContext(context.Background(), db, registry)
}

// AutoMigrateContext converges the database with the registered entities
// additively: it creates missing tables and indexes and adds missing
// columns, and never drops, renames or retypes. The run holds the migration
// lock and is one transaction, so a failure leaves no partial schema.
// db == nil is a no-op.
func AutoMigrateContext(ctx context.Context, db *sql.DB, registry entity.Registry) error {
	return AutoMigratePlanContext(ctx, db, Plan{Registry: registry})
}

// AutoMigratePlanContext is AutoMigrateContext for a full Plan: tables,
// then views, then every routine whose Dialect is empty or matches the
// database, in the same transaction. Each matching routine's Up runs on
// every boot, and the gofastr_routines ledger records its checksum. A
// ledger row with no registered routine is logged, never dropped.
func AutoMigratePlanContext(ctx context.Context, db *sql.DB, plan Plan) error {
	if db == nil {
		return nil
	}
	ordered, all, err := planEntities(plan.Registry)
	if err != nil {
		return err
	}
	dialect, err := DetectDialectStrictContext(ctx, db)
	if err != nil {
		return fmt.Errorf("migrate: %w", err)
	}
	if err := checkLiveIndexNames(ctx, db, ordered, all, dialect); err != nil {
		return err
	}
	if err := checkGeneratedPivotDeclarations(ordered, all, dialect); err != nil {
		return err
	}
	b := bootRun{plan: plan, dialect: dialect, ordered: ordered, all: all}
	b.applies, b.skipped = partitionRoutinesByDialect(plan.Routines, dialect)
	b.logSkippedRoutines()
	if err := b.readTables(ctx, db); err != nil {
		return fmt.Errorf("migrate: read live schema: %w", wrapConnErr(err))
	}
	if err := coremig.WithAdvisoryLock(ctx, db, dialect, func(conn *sql.Conn) error { return b.apply(ctx, conn) }); err != nil {
		return fmt.Errorf("migrate: %w", wrapConnErr(err))
	}
	if dialect == DialectSQLite {
		warnStaleOwnerKeys(ctx, db, plan.Registry)
	}
	warnUniquesNotInForce(ctx, db, ordered, dialect)
	warnMissingForeignKeys(ctx, db, ordered, all, dialect)
	return nil
}

func planEntities(reg entity.Registry) (ordered []*entity.Entity, all map[string]*entity.Entity, err error) {
	if reg == nil {
		return nil, map[string]*entity.Entity{}, nil
	}
	all = tableEntities(reg)
	ordered, err = topoSortEntities(all)
	return ordered, all, err
}

type bootRun struct {
	plan             Plan
	dialect          Dialect
	ordered          []*entity.Entity
	all              map[string]*entity.Entity
	applies, skipped []Routine
	live             map[string]map[string]string
	keys             map[string]liveKey
}

func (b *bootRun) logSkippedRoutines() {
	if len(b.skipped) == 0 {
		return
	}
	names := make([]string, 0, len(b.skipped))
	for _, r := range b.skipped {
		names = append(names, r.Name)
	}
	sort.Strings(names)
	slog.Info("migrate: skipping routines declared for a different dialect",
		"declared", DialectLabel(b.skipped[0].Dialect),
		"running", DialectLabel(b.dialect),
		"routines", strings.Join(names, ","),
		"count", len(names),
	)
}

func (b *bootRun) readTables(ctx context.Context, q queryer) error {
	var tables []string
	for _, ent := range b.ordered {
		if !ent.Config.Unmanaged && len(ent.GetFields()) > 0 {
			tables = append(tables, ent.GetTable())
		}
	}
	if len(tables) == 0 {
		return nil
	}
	var err error
	if b.live, err = readLiveColumnsBulkQ(ctx, q, tables, b.dialect); err != nil {
		return err
	}
	b.keys, err = readLiveKeysQ(ctx, q, existingEntityTables(b.ordered, b.live), b.dialect)
	return err
}

func (b *bootRun) apply(ctx context.Context, conn *sql.Conn) error {
	rebuilds, err := b.rebuildsEnforced(ctx, conn)
	if err != nil {
		return err
	}
	if !rebuilds {
		return b.applyPlan(ctx, conn, false)
	}
	return withoutForeignKeys(ctx, conn, func() error { return b.applyPlan(ctx, conn, len(b.applies) > 0) })
}

func (b *bootRun) rebuildsEnforced(ctx context.Context, conn *sql.Conn) (bool, error) {
	if b.dialect != DialectSQLite || len(b.live) == 0 {
		return false, nil
	}
	if on, err := enforcesForeignKeys(ctx, conn); err != nil || !on {
		return false, err
	}
	if err := b.readTables(ctx, conn); err != nil {
		return false, err
	}
	return b.rebuildsAhead()
}

func (b *bootRun) rebuildsAhead() (bool, error) {
	rebuilt, ready := map[*entity.Entity]bool{}, map[*entity.Entity]bool{}
	for _, ent := range b.ordered {
		there := !ent.Config.Unmanaged && len(b.live[ent.GetTable()]) > 0
		rebuilt[ent] = there && b.changesKey(ent)
		ready[ent] = there && !rebuilt[ent]
	}
	for _, ent := range b.ordered {
		if ready[ent] || ent.Config.Unmanaged {
			continue
		}
		fks, err := declaredForeignKeys(ent, b.all)
		if err != nil {
			return false, err
		}
		if slices.ContainsFunc(fks, func(fk declaredFK) bool { return !ready[fk.target] && (rebuilt[ent] || rebuilt[fk.target]) }) {
			return true, nil
		}
		ready[ent] = true
	}
	return false, nil
}

func (b *bootRun) changesKey(ent *entity.Entity) bool {
	return !sameKey(uncutKey(ent, b.keys[ent.GetTable()].cols, b.dialect), ent.KeyColumns())
}

func (b *bootRun) applyPlan(ctx context.Context, conn *sql.Conn, refuseOrphans bool) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("migrate: begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	apply := func() error {
		if err := b.applyTables(ctx, tx); err != nil {
			return err
		}
		return b.applyObjects(ctx, tx)
	}
	if refuseOrphans {
		err = refusingOrphans(ctx, tx, true, apply)
	} else {
		err = apply()
	}
	if err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("migrate: commit: %w", err)
	}
	return nil
}

func (b *bootRun) applyTables(ctx context.Context, tx *sql.Tx) error {
	var deferred []SchemaChange
	for _, ent := range b.ordered {
		var lk *liveKey
		if len(b.live[ent.GetTable()]) > 0 {
			k := b.keys[ent.GetTable()]
			lk = &k
		}
		if err := migrateEntity(ctx, tx, ent, b.all, b.dialect, b.live[ent.GetTable()], lk, &deferred); err != nil {
			return fmt.Errorf("migrate %s: %w", ent.GetName(), err)
		}
	}
	for _, c := range deferred {
		if _, err := tx.ExecContext(ctx, c.SQL); err != nil {
			return fmt.Errorf("migrate: %s: %w", c.Summary, err)
		}
	}
	return migratePivotTables(ctx, tx, b.ordered, b.all, b.dialect)
}

func (b *bootRun) applyObjects(ctx context.Context, tx *sql.Tx) error {
	if len(b.plan.Routines) == 0 {
		return applyViews(ctx, tx, b.plan.Views, b.dialect)
	}
	if err := ensureRoutineLedger(ctx, tx, b.dialect); err != nil {
		return fmt.Errorf("migrate: ensure routine ledger: %w", err)
	}
	prevLedger, err := readRoutineLedger(ctx, tx)
	if err != nil {
		return fmt.Errorf("migrate: read routine ledger: %w", err)
	}
	if err := applyViews(ctx, tx, b.plan.Views, b.dialect); err != nil {
		return err
	}
	for _, r := range b.applies {
		if _, err := tx.ExecContext(ctx, r.Up); err != nil {
			return fmt.Errorf("migrate routine %s: %w", r.Name, err)
		}
	}
	var changed, firstTime int
	for _, r := range b.applies {
		newSum := RoutineChecksum(r)
		if oldSum, ok := prevLedger[r.Name]; !ok {
			firstTime++
		} else if oldSum != newSum {
			changed++
		}
		if err := upsertRoutineLedger(ctx, tx, b.dialect, r.Name, newSum); err != nil {
			return fmt.Errorf("migrate: record routine %s: %w", r.Name, err)
		}
	}
	slog.Info("migrate: routine apply summary",
		"applied", len(b.applies),
		"changed", changed,
		"first_time", firstTime,
		"skipped", len(b.skipped),
		"orphaned", b.warnOrphanedRoutines(prevLedger),
	)
	return nil
}

func (b *bootRun) warnOrphanedRoutines(ledger map[string]string) int {
	registered := map[string]bool{}
	for _, r := range b.plan.Routines {
		registered[r.Name] = true
	}
	orphaned := 0
	for _, name := range slices.Sorted(maps.Keys(ledger)) {
		if registered[name] {
			continue
		}
		orphaned++
		slog.Warn("migrate: previously applied routine is no longer registered; not dropped (additive-only)",
			"routine", name,
			"hint", "drop via Routine.Down in a versioned migration, or remove the ledger row manually",
		)
	}
	return orphaned
}

func warnStaleOwnerKeys(ctx context.Context, db *sql.DB, reg entity.Registry) {
	stale, err := FindStaleOwnerForeignKeys(ctx, db, reg)
	if err != nil {
		slog.Warn("migrate: could not scan for stale owner-column foreign keys", "err", err)
	}
	for _, s := range stale {
		slog.Warn("migrate: table carries a foreign key on the column its entity declares as Scope.OwnerField; creates that stamp it from the session fail unless the referenced table holds those ids",
			"table", s.Table,
			"column", s.Column,
			"references", s.References,
			"fix", "gofastr migrate repair --from=<gofastr.yml> --db-url=<url> --apply",
		)
	}
}

func partitionRoutinesByDialect(routines []Routine, running Dialect) (applies, skipped []Routine) {
	applies = make([]Routine, 0, len(routines))
	skipped = make([]Routine, 0)
	for _, r := range routines {
		if r.Dialect == "" || r.Dialect == running {
			applies = append(applies, r)
			continue
		}
		skipped = append(skipped, r)
	}
	return applies, skipped
}

// MigrateEntity creates one entity's table and indexes if the table does
// not exist, with no foreign keys and no column convergence (AutoMigrate
// does both). The dialect is detected from db.
func MigrateEntity(db *sql.DB, ent *entity.Entity) error {
	dialect, err := DetectDialectStrict(db)
	if err != nil {
		return fmt.Errorf("migrate: %w", err)
	}
	return migrateEntity(context.Background(), db, ent, nil, dialect, nil, nil, nil)
}

// MigrateEntityDialect is MigrateEntity for a known dialect.
func MigrateEntityDialect(db *sql.DB, ent *entity.Entity, dialect Dialect) error {
	return migrateEntity(context.Background(), db, ent, nil, dialect, nil, nil, nil)
}

func migrateEntity(ctx context.Context, exec execQueryer, ent *entity.Entity, all map[string]*entity.Entity, dialect Dialect, live map[string]string, lk *liveKey, deferred *[]SchemaChange) error {
	if ent.Config.Unmanaged || len(ent.GetFields()) == 0 {
		return nil
	}
	if len(live) == 0 && all != nil {
		var err error
		if live, lk, err = rereadTable(ctx, exec, ent.GetTable(), dialect); err != nil {
			return err
		}
	}
	var err error
	if len(live) == 0 {
		err = createTable(ctx, exec, ent, all, dialect, deferred)
	} else {
		err = convergeTable(ctx, exec, ent, all, dialect, live, lk, deferred)
	}
	if err != nil {
		return err
	}
	return createEntityIndexes(ctx, exec, ent, dialect)
}

func createEntityIndexes(ctx context.Context, exec execQueryer, ent *entity.Entity, dialect Dialect) error {
	safeTable, err := query.SafeIdent(ent.GetTable())
	if err != nil {
		return fmt.Errorf("migrate %s: invalid table name %q: %w", ent.GetName(), ent.GetTable(), err)
	}
	for _, idx := range entityIndices(ent) {
		if _, err := exec.ExecContext(ctx, indexDDL(dialect, safeTable, idx)); err != nil {
			return fmt.Errorf("create index on %s: %w", ent.GetTable(), err)
		}
	}
	return nil
}

func rereadTable(ctx context.Context, exec execQueryer, table string, dialect Dialect) (map[string]string, *liveKey, error) {
	live, err := readEntityColumnsQ(ctx, exec, table, dialect)
	if err != nil {
		return nil, nil, fmt.Errorf("re-read columns for %s: %w", table, err)
	}
	if len(live) == 0 {
		return nil, nil, nil
	}
	keys, err := readLiveKeysQ(ctx, exec, []string{table}, dialect)
	if err != nil {
		return nil, nil, fmt.Errorf("re-read the key of %s: %w", table, err)
	}
	k := keys[table]
	return live, &k, nil
}

func createTable(ctx context.Context, exec execQueryer, ent *entity.Entity, all map[string]*entity.Entity, dialect Dialect, deferred *[]SchemaChange) error {
	stmt, err := buildCreateTableSQL(ent, all, dialect)
	if err != nil {
		return fmt.Errorf("migrate %s: %w", ent.GetName(), err)
	}
	if _, err := exec.ExecContext(ctx, stmt); err != nil || all == nil {
		return err
	}
	later, err := circleForeignKeys(ent, all, dialect)
	if err != nil {
		return err
	}
	*deferred = append(*deferred, later...)
	return nil
}

func convergeTable(ctx context.Context, exec execQueryer, ent *entity.Entity, all map[string]*entity.Entity, dialect Dialect, live map[string]string, lk *liveKey, deferred *[]SchemaChange) error {
	if err := addMissingColumns(ctx, exec, ent, all, dialect, live); err != nil {
		return err
	}
	if lk != nil {
		if err := convergeKey(ctx, exec, ent, all, dialect, *lk, deferred); err != nil {
			return err
		}
	}
	if err := ensureUniqueIndexes(ctx, exec, ent, dialect); err != nil {
		return err
	}
	return refuseStaleUniques(ctx, exec, ent, dialect)
}

func addMissingColumns(ctx context.Context, exec execQueryer, ent *entity.Entity, all map[string]*entity.Entity, dialect Dialect, preRead map[string]string) error {
	adds, err := additiveChanges(ent, all, dialect, preRead)
	if err != nil || len(adds) == 0 {
		return err
	}
	liveNow, err := readEntityColumnsQ(ctx, exec, ent.GetTable(), dialect)
	if err != nil {
		return fmt.Errorf("re-read columns for %s: %w", ent.GetTable(), err)
	}
	if len(liveNow) == 0 {
		return nil
	}
	adds, err = additiveChanges(ent, all, dialect, liveNow)
	if err != nil {
		return err
	}
	for _, c := range adds {
		if _, err := exec.ExecContext(ctx, c.SQL); err != nil {
			return fmt.Errorf("%s: %w", c.Summary, err)
		}
	}
	return nil
}

func additiveChanges(ent *entity.Entity, all map[string]*entity.Entity, dialect Dialect, live map[string]string) ([]SchemaChange, error) {
	changes, err := diffEntityFromLive(ent, all, dialect, live)
	if err != nil {
		return nil, err
	}
	adds := changes[:0]
	for _, c := range changes {
		if c.Destructive || isRenameChange(c.SQL) {
			continue
		}
		adds = append(adds, c)
	}
	return adds, nil
}

func isRenameChange(sql string) bool {
	target, alter := strings.CutPrefix(sql, "ALTER TABLE ")
	_, action, _ := strings.Cut(target, " ")
	return alter && strings.HasPrefix(action, "RENAME COLUMN ")
}

func indexDDL(dialect Dialect, table string, idx entity.Index) string {
	name := idx.Name
	if name == "" {
		if idx.Expression != "" {
			panic(fmt.Sprintf("migrate: index on %s has Expression but no Name: expression indices require an explicit Name", table))
		}
		name = defaultIndexName(table, idx.Columns)
	}
	safeName, err := query.SafeIdent(name)
	if err != nil {
		panic(fmt.Sprintf("migrate: invalid index name %q: %v", name, err))
	}
	var body string
	if idx.Expression != "" {
		body = sanitizeIndexExpression(idx.Expression)
	} else {
		safeCols := make([]string, len(idx.Columns))
		for i, col := range idx.Columns {
			safeCols[i] = ddlIdent(query.MustIdent(col))
		}
		body = strings.Join(safeCols, ", ")
	}
	return createIndexSQL(dialect, idx.Unique, safeName, table, body)
}

func sanitizeIndexExpression(expr string) string {
	trimmed := strings.TrimSpace(expr)
	if trimmed == "" {
		panic("migrate: index Expression is empty after trim")
	}
	for _, banned := range []string{";", "--", "/*", "*/"} {
		if strings.Contains(trimmed, banned) {
			panic(fmt.Sprintf("migrate: index Expression %q contains forbidden token %q", trimmed, banned))
		}
	}
	return trimmed
}

func foreignKeyClauses(ent *entity.Entity, all map[string]*entity.Entity, dialect Dialect) ([]string, error) {
	fks, err := declaredForeignKeys(ent, all)
	if err != nil {
		return nil, err
	}
	out := make([]string, len(fks))
	for i, fk := range fks {
		out[i] = fk.clause(dialect)
	}
	return out, nil
}

type declaredFK struct {
	cols     []string
	target   *entity.Entity
	refTable string
	refCols  []string
	onDelete entity.OnDeleteAction
}

func (fk declaredFK) clause(dialect Dialect) string {
	c := fmt.Sprintf("FOREIGN KEY (%s) REFERENCES %s(%s)",
		strings.Join(ddlIdents(fk.cols), ", "), referencedTable(dialect, fk.refTable), strings.Join(ddlIdents(fk.refCols), ", "))
	if fk.onDelete != "" {
		c += " ON DELETE " + string(fk.onDelete)
	}
	return c
}

func declaredForeignKeys(ent *entity.Entity, all map[string]*entity.Entity) ([]declaredFK, error) {
	var out []declaredFK
	seen := make(map[string]bool)
	for _, rel := range ent.Config.Relations {
		dedup := strings.Join(rel.ForeignKey, ",")
		if rel.Type != entity.RelManyToOne || dedup == "" || seen[dedup] {
			continue
		}
		seen[dedup] = true
		if ownsColumn(ent, rel.ForeignKey) {
			continue
		}
		target, ok := all[rel.Entity]
		if !ok {
			return nil, fmt.Errorf("relation %q references unknown entity %q", rel.Name, rel.Entity)
		}
		fk, err := relationKey(ent, rel, target)
		if err != nil {
			return nil, fmt.Errorf("relation %q: %w", rel.Name, err)
		}
		out = append(out, fk)
	}
	return out, nil
}

func relationKey(ent *entity.Entity, rel entity.Relation, target *entity.Entity) (declaredFK, error) {
	if err := entity.CheckRelationKeys(ent, rel, target); err != nil {
		return declaredFK{}, err
	}
	safeFKs, err := query.SafeColumns(rel.ForeignKey, "column")
	if err != nil {
		return declaredFK{}, fmt.Errorf("invalid FK: %w", err)
	}
	safeTargetTable, err := query.SafeIdent(target.GetTable())
	if err != nil {
		return declaredFK{}, fmt.Errorf("invalid target table %q: %w", target.GetTable(), err)
	}
	safeTargetKey, err := query.SafeColumns(target.KeyColumns(), "column")
	if err != nil {
		return declaredFK{}, fmt.Errorf("invalid target key: %w", err)
	}
	switch rel.OnDelete {
	case "", entity.OnDeleteCascade, entity.OnDeleteSetNull, entity.OnDeleteRestrict, entity.OnDeleteNoAction:
	default:
		return declaredFK{}, fmt.Errorf("invalid ON DELETE action %q", rel.OnDelete)
	}
	return declaredFK{cols: safeFKs, target: target, refTable: safeTargetTable, refCols: safeTargetKey, onDelete: rel.OnDelete}, nil
}

func checkForeignKeyTypes(ent *entity.Entity, rel entity.Relation, all map[string]*entity.Entity) error {
	fks := rel.ForeignKey
	if len(fks) < 2 {
		return nil
	}
	holder, ref := ent, all[rel.Entity]
	if rel.Type == entity.RelHasOne || rel.Type == entity.RelHasMany {
		holder, ref = ref, ent
	}
	if holder == nil || ref == nil {
		return nil
	}
	for i, k := range ref.KeyColumns() {
		ft := keyColumnType(holder, fks[i], all, DialectPostgres, map[columnRef]bool{})
		kt := keyColumnType(ref, k, all, DialectPostgres, map[columnRef]bool{})
		if typeFamily(ft) != typeFamily(kt) {
			return fmt.Errorf("%w: %s.%s is %s and references %s.%s, which is %s",
				entity.ErrForeignKeyShape, holder.GetName(), fks[i], ft, ref.GetName(), k, kt)
		}
	}
	return nil
}

func typeFamily(t string) string {
	t = strings.ToUpper(t)
	if i := strings.IndexByte(t, '('); i >= 0 {
		t = t[:i]
	}
	switch t {
	case "SMALLINT", "INTEGER", "INT", "BIGINT":
		return "INTEGER"
	case "TEXT", "VARCHAR", "CHAR", "CHARACTER VARYING":
		return "TEXT"
	}
	return t
}

func mutatingFKReferrers(ent *entity.Entity, all map[string]*entity.Entity) []string {
	seen := map[string]bool{}
	for _, holder := range all {
		for _, rel := range holder.Config.Relations {
			if table := mutatingReferrer(holder, rel, all[rel.Entity], ent); table != "" {
				seen[table] = true
			}
		}
	}
	return slices.Sorted(maps.Keys(seen))
}

// mutatingReferrer is the table where rel, which holder declares onto target,
// deletes or unlinks rows as ent's go, if it does.
func mutatingReferrer(holder *entity.Entity, rel entity.Relation, target, ent *entity.Entity) string {
	switch rel.Type {
	case entity.RelManyToMany:
		if sameTable(holder, ent) || sameTable(target, ent) {
			return rel.Through
		}
	case entity.RelManyToOne:
		mutates := rel.OnDelete == entity.OnDeleteCascade || rel.OnDelete == entity.OnDeleteSetNull
		if mutates && !ownsColumn(holder, rel.ForeignKey) && len(rel.ForeignKey) > 0 && sameTable(target, ent) {
			return holder.GetTable()
		}
	}
	return ""
}

// UnionEntities returns one entity per name. A name with one registered
// version maps to that entity unchanged; a name with several maps to a copy
// of its unversioned (else lex-first) version whose fields, indexes,
// relations and seed are the union of every version's, first declaration
// winning.
func UnionEntities(reg entity.Registry) map[string]*entity.Entity {
	sorted := reg.AllSorted()
	byName := make(map[string][]*entity.Entity, len(sorted))
	for _, e := range sorted {
		byName[e.Config.Name] = append(byName[e.Config.Name], e)
	}
	out := make(map[string]*entity.Entity, len(byName))
	for name, versions := range byName {
		if len(versions) == 1 {
			out[name] = versions[0]
			continue
		}
		out[name] = mergeVersions(versions)
	}
	return out
}

func tableEntities(reg entity.Registry) map[string]*entity.Entity {
	all := UnionEntities(reg)
	onTable := map[string][]*entity.Entity{}
	for _, name := range slices.Sorted(maps.Keys(all)) {
		if ent := all[name]; !ent.Config.Unmanaged {
			table := strings.ToLower(ent.GetTable())
			onTable[table] = append(onTable[table], ent)
		}
	}
	for _, sharing := range onTable {
		if len(sharing) > 1 {
			shareTable(sharing, all)
		}
	}
	return all
}

func shareTable(sharing []*entity.Entity, all map[string]*entity.Entity) {
	table := sharing[0].GetTable()
	var fields []schema.Field
	var owners []string
	var relations []entity.Relation
	var indices []entity.Index
	for _, ent := range sharing {
		fields = append(fields, ent.GetFields()...)
		owners = append(owners, ent.Config.Scope.OwnerField)
		relations = append(relations, ent.Config.Relations...)
		indices = append(indices, ent.Config.Indices...)
	}
	relations = slices.DeleteFunc(relations, func(rel entity.Relation) bool { return rel.Type != entity.RelManyToOne })
	relations = firstOf(relations, func(rel entity.Relation) string { return strings.Join(rel.ForeignKey, ",") })
	indices = firstOf(indices, func(idx entity.Index) string {
		return cmp.Or(idx.Name, defaultIndexName(table, idx.Columns)+idx.Expression)
	})
	for _, ent := range sharing {
		out, scope := *ent, *ent.Config.Scope
		scope.OwnerField = strings.Join(owners, ",")
		out.Config.Scope, out.Config.Table = &scope, table
		out.Config.Relations = slices.DeleteFunc(slices.Clone(ent.Config.Relations), func(rel entity.Relation) bool { return rel.Type == entity.RelManyToOne })
		for _, rel := range relations {
			if cols := spelledBy(ent, rel.ForeignKey); !slices.Contains(cols, "") {
				rel.ForeignKey = cols
				out.Config.Relations = append(out.Config.Relations, rel)
			}
		}
		out.Config.Indices = slices.DeleteFunc(slices.Clone(indices), func(idx entity.Index) bool {
			return slices.Contains(spelledBy(ent, indexColumns(idx, fields)), "")
		})
		all[ent.GetName()] = &out
	}
}

// spelledBy is cols as ent's fields spell them, "" for one it lacks.
func spelledBy(ent *entity.Entity, cols []string) []string {
	out := make([]string, len(cols))
	for i, col := range cols {
		f, _ := declaredField(ent, col)
		out[i] = f.Name
	}
	return out
}

var reWord = regexp.MustCompile(`\w+`)

func indexColumns(idx entity.Index, fields []schema.Field) []string {
	words := reWord.FindAllString(idx.Expression, -1)
	return append(slices.DeleteFunc(words, func(word string) bool {
		return !slices.ContainsFunc(fields, func(f schema.Field) bool { return strings.EqualFold(f.Name, word) })
	}), idx.Columns...)
}

func firstOf[T any](list []T, key func(T) string) []T {
	seen := map[string]bool{}
	return slices.DeleteFunc(list, func(v T) bool {
		k := strings.ToLower(key(v))
		again := seen[k]
		seen[k] = true
		return again
	})
}

func ownsColumn(ent *entity.Entity, cols []string) bool {
	return len(cols) == 1 && slices.ContainsFunc(strings.Split(ent.Config.Scope.OwnerField, ","), func(owner string) bool { return strings.EqualFold(owner, cols[0]) })
}

func sameTable(a, b *entity.Entity) bool {
	return a != nil && b != nil && strings.EqualFold(a.GetTable(), b.GetTable())
}

func mergeVersions(versions []*entity.Entity) *entity.Entity {
	base := versions[0]
	for _, e := range versions {
		if e.Version == "" {
			base = e
			break
		}
	}
	merged := *base
	merged.Config = mergeEntityConfig(base.Config, versions)
	return &merged
}

func mergeEntityConfig(base entity.EntityConfig, versions []*entity.Entity) entity.EntityConfig {
	cfg := base
	cfg.Fields = unionBy(versions,
		func(c entity.EntityConfig) []schema.Field { return c.Fields },
		func(_ entity.EntityConfig, f schema.Field) string { return strings.ToLower(f.Name) })
	cfg.Indices = unionBy(versions,
		func(c entity.EntityConfig) []entity.Index { return c.Indices },
		func(c entity.EntityConfig, idx entity.Index) string {
			if idx.Name == "" && len(idx.Columns) > 0 {
				return defaultIndexName(c.Table, idx.Columns)
			}
			return idx.Name
		})
	cfg.Relations = unionBy(versions,
		func(c entity.EntityConfig) []entity.Relation { return c.Relations },
		func(_ entity.EntityConfig, rel entity.Relation) string {
			if len(rel.ForeignKey) == 0 {
				return rel.Name
			}
			return fmt.Sprintf("%d %s %s", rel.Type, rel.Entity, strings.Join(rel.ForeignKey, ","))
		})

	for _, v := range versions {
		if v.Config.Seed != nil {
			cfg.Seed = v.Config.Seed
			cfg.SeedFS = v.Config.SeedFS
			cfg.SeedPath = v.Config.SeedPath
		}
	}

	return cfg
}

func unionBy[T any](versions []*entity.Entity, items func(entity.EntityConfig) []T, key func(entity.EntityConfig, T) string) []T {
	seen := make(map[string]bool)
	var out []T
	for _, v := range versions {
		for _, item := range items(v.Config) {
			k := key(v.Config, item)
			if k != "" && seen[k] {
				continue
			}
			seen[k] = true
			out = append(out, item)
		}
	}
	return out
}

func topoSortEntities(all map[string]*entity.Entity) ([]*entity.Entity, error) {
	names := make([]string, 0, len(all))
	for n := range all {
		names = append(names, n)
	}
	sort.Strings(names)

	visited := make(map[string]bool)
	tempMark := make(map[string]bool)
	out := make([]*entity.Entity, 0, len(all))

	var visit func(name string) error
	visit = func(name string) error {
		if visited[name] {
			return nil
		}
		if tempMark[name] {
			return nil
		}
		ent := all[name]
		tempMark[name] = true
		for _, rel := range ent.Config.Relations {
			if err := entity.CheckRelationKeys(ent, rel, all[rel.Entity]); err != nil {
				return fmt.Errorf("entity %q relation %q: %w", name, rel.Name, err)
			}
			if err := checkForeignKeyTypes(ent, rel, all); err != nil {
				return fmt.Errorf("entity %q relation %q: %w", name, rel.Name, err)
			}
			if rel.Type == entity.RelManyToMany {
				if err := checkPivotEntity(ent, rel, all); err != nil {
					return err
				}
			}
			if rel.Type == entity.RelManyToOne {
				if _, ok := all[rel.Entity]; !ok {
					return fmt.Errorf("entity %q has BelongsTo to unknown entity %q", name, rel.Entity)
				}
				if err := visit(rel.Entity); err != nil {
					return err
				}
			}
		}
		tempMark[name] = false
		visited[name] = true
		out = append(out, ent)
		return nil
	}

	for _, n := range names {
		if err := visit(n); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// SQLType maps a field to its SQL column type for dialect; a RawType is
// returned as written. An Int is BIGINT on Postgres (BIGSERIAL when
// auto-incremented) and INTEGER on SQLite.
func SQLType(f schema.Field, dialect Dialect) string {
	if f.RawType != "" {
		return f.RawType
	}
	switch f.Type {
	case schema.String:
		if n, ok := schema.VarcharWidth(f.Max); ok {
			return fmt.Sprintf("VARCHAR(%d)", n)
		}
		return "TEXT"
	case schema.Text:
		return "TEXT"
	case schema.Int:
		if dialect == DialectPostgres {
			if f.AutoGenerate == schema.AutoIncrement {
				return "BIGSERIAL"
			}
			return "BIGINT"
		}
		return "INTEGER"
	case schema.Float:
		if dialect == DialectPostgres {
			return "DOUBLE PRECISION"
		}
		return "REAL"
	case schema.Bool:
		return "BOOLEAN"
	case schema.Decimal:
		return schema.DecimalColumnType
	case schema.Enum:
		return "TEXT"
	case schema.UUID:
		return "TEXT"
	case schema.Timestamp:
		if dialect == DialectPostgres {
			return "TIMESTAMPTZ"
		}
		return "DATETIME"
	case schema.Date:
		return "DATE"
	case schema.JSON:
		if dialect == DialectPostgres {
			return "JSONB"
		}
		return "TEXT"
	case schema.Relation:
		return "TEXT"
	case schema.Image:
		return "TEXT"
	case schema.File:
		return "TEXT"
	default:
		return "TEXT"
	}
}

// ColumnDefaultClause returns a column's " DEFAULT ..." fragment, with its
// leading space, or "". An explicit Default wins; otherwise an AutoUUID
// field on Postgres defaults to gen_random_uuid(). An AutoTimestamp field
// gets no default: the application stamps it.
func ColumnDefaultClause(f schema.Field, dialect Dialect) string {
	if f.Default != nil {
		return " DEFAULT " + SQLDefault(f, dialect)
	}
	if f.AutoGenerate == schema.AutoUUID && dialect == DialectPostgres {
		return " DEFAULT gen_random_uuid()"
	}
	return ""
}

// SQLDefault renders a field's Default as a SQL literal: integers and
// floats bare, a bool as TRUE/FALSE on Postgres and 1/0 on SQLite, a JSON
// field's non-string value as its JSON text, and anything else as a quoted
// string literal that cannot be closed from inside.
func SQLDefault(f schema.Field, dialect Dialect) string {
	if _, isString := f.Default.(string); f.Type == schema.JSON && !isString {
		if b, err := json.Marshal(f.Default); err == nil {
			return quoteSQLLiteral(string(b))
		}
	}
	switch v := f.Default.(type) {
	case string:
		return quoteSQLLiteral(v)
	case int:
		return fmt.Sprintf("%d", v)
	case int64:
		return strconv.FormatInt(v, 10)
	case json.Number:
		if jsonNumberLiteral.MatchString(string(v)) {
			return string(v)
		}
		return quoteSQLLiteral(string(v))
	case float64:
		return strconv.FormatFloat(v, 'g', -1, 64)
	case bool:
		if dialect == DialectPostgres {
			if v {
				return "TRUE"
			}
			return "FALSE"
		}
		if v {
			return "1"
		}
		return "0"
	default:
		return quoteSQLLiteral(fmt.Sprintf("%v", v))
	}
}

func quoteSQLLiteral(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

func fkColumnSQLType(ent *entity.Entity, pkName string, all map[string]*entity.Entity, dialect Dialect) string {
	return keyColumnType(ent, pkName, all, dialect, map[columnRef]bool{})
}

func keyColumnType(ent *entity.Entity, pkName string, all map[string]*entity.Entity, dialect Dialect, seen map[columnRef]bool) string {
	for _, f := range ent.GetFields() {
		if strings.EqualFold(f.Name, pkName) {
			t := relationColumnType(ent, f, all, dialect, seen)
			if dialect == DialectPostgres {
				switch strings.ToLower(strings.TrimSpace(t)) {
				case "serial", "bigserial", "smallserial":
					return integerFKType(t, dialect)
				}
			}
			return t
		}
	}
	return "TEXT"
}

func columnSQLType(ent *entity.Entity, f schema.Field, all map[string]*entity.Entity, dialect Dialect) string {
	return relationColumnType(ent, f, all, dialect, map[columnRef]bool{})
}

type columnRef struct {
	e   *entity.Entity
	col string
}

func relationColumnType(ent *entity.Entity, f schema.Field, all map[string]*entity.Entity, dialect Dialect, seen map[columnRef]bool) string {
	t := SQLType(f, dialect)
	ref := columnRef{ent, f.Name}
	if f.Type != schema.Relation || f.RawType != "" || all == nil || seen[ref] {
		return t
	}
	seen[ref] = true
	for _, rel := range ent.Config.Relations {
		if rel.Type != entity.RelManyToOne || len(rel.ForeignKey) != 1 || !strings.EqualFold(rel.ForeignKey[0], f.Name) {
			continue
		}
		target, ok := all[rel.Entity]
		if !ok {
			return t
		}
		pk, err := target.KeyColumn()
		if err != nil {
			return t
		}
		if ft := keyColumnType(target, pk, all, dialect, seen); isIntegerType(ft) {
			return integerFKType(ft, dialect)
		}
		return t
	}
	return t
}

func integerFKType(keyType string, dialect Dialect) string {
	if dialect != DialectPostgres {
		return "INTEGER"
	}
	switch canonicalType(keyType, DialectPostgres) {
	case "bigint", "int8":
		return "BIGINT"
	case "smallint", "int2":
		return "SMALLINT"
	}
	return "INTEGER"
}

func generatedPivots(ordered []*entity.Entity, all map[string]*entity.Entity) iter.Seq2[*entity.Entity, entity.Relation] {
	return func(yield func(*entity.Entity, entity.Relation) bool) {
		seen := make(map[string]bool)
		for _, ent := range ordered {
			for _, rel := range ent.Config.Relations {
				if rel.Type != entity.RelManyToMany || rel.Through == "" {
					continue
				}
				key := strings.ToLower(rel.Through)
				if seen[key] {
					continue
				}
				seen[key] = true
				if pivotHasEntity(rel.Through, all) {
					continue
				}
				if !yield(ent, rel) {
					return
				}
			}
		}
	}
}

func checkPivotEntity(ent *entity.Entity, rel entity.Relation, all map[string]*entity.Entity) error {
	for _, name := range slices.Sorted(maps.Keys(all)) {
		e := all[name]
		if !strings.EqualFold(e.GetTable(), rel.Through) {
			if entity.TableSchemaSpellingDiffers(e.GetTable(), rel.Through) {
				return fmt.Errorf("entity %q relation %q: through table %q and join entity %q's table %q may name one table with and without its schema: spell them the same", ent.GetName(), rel.Name, rel.Through, e.GetName(), e.GetTable())
			}
			continue
		}
		for _, col := range []string{rel.LocalKey, rel.ForeignKeyTarget} {
			if !slices.ContainsFunc(e.GetFields(), func(f schema.Field) bool { return strings.EqualFold(f.Name, col) }) {
				return fmt.Errorf("entity %q relation %q: join entity %q declares no column %q", ent.GetName(), rel.Name, e.GetName(), col)
			}
		}
	}
	return nil
}

func pivotHasEntity(table string, all map[string]*entity.Entity) bool {
	if all[table] != nil {
		return true
	}
	for _, e := range all {
		if strings.EqualFold(e.GetTable(), table) {
			return true
		}
	}
	return false
}

type pivotSpec struct {
	Safe         string
	Cols         map[string]string
	DDL          string
	DropDDL      string
	IndexDDL     string
	DropIndexDDL string
	fks          []declaredFK
	links        *entity.Entity // an entity holding only the link columns
}

func buildPivotSpec(ent *entity.Entity, rel entity.Relation, all map[string]*entity.Entity, dialect Dialect) (pivotSpec, error) {
	safeThrough, err := query.SafeIdent(rel.Through)
	if err != nil {
		return pivotSpec{}, fmt.Errorf("relation %q: invalid through table %q: %w", rel.Name, rel.Through, err)
	}
	target, ok := all[rel.Entity]
	if !ok {
		return pivotSpec{}, fmt.Errorf("relation %q references unknown entity %q", rel.Name, rel.Entity)
	}
	safeLocalKey, err := query.SafeIdent(rel.LocalKey)
	if err != nil {
		return pivotSpec{}, fmt.Errorf("relation %q: invalid local key %q: %w", rel.Name, rel.LocalKey, err)
	}
	safeTargetKey, err := query.SafeIdent(rel.ForeignKeyTarget)
	if err != nil {
		return pivotSpec{}, fmt.Errorf("relation %q: invalid foreign key target %q: %w", rel.Name, rel.ForeignKeyTarget, err)
	}
	safeSourceTable, err := query.SafeIdent(ent.GetTable())
	if err != nil {
		return pivotSpec{}, fmt.Errorf("relation %q: invalid source table %q: %w", rel.Name, ent.GetTable(), err)
	}
	safeTargetTable, err := query.SafeIdent(target.GetTable())
	if err != nil {
		return pivotSpec{}, fmt.Errorf("relation %q: invalid target table %q: %w", rel.Name, target.GetTable(), err)
	}
	sourcePK, err := ent.KeyColumn()
	if err != nil {
		return pivotSpec{}, fmt.Errorf("relation %q: %w", rel.Name, err)
	}
	safeSourcePK, err := query.SafeIdent(sourcePK)
	if err != nil {
		return pivotSpec{}, fmt.Errorf("relation %q: invalid source PK %q: %w", rel.Name, sourcePK, err)
	}
	targetPK, err := target.KeyColumn()
	if err != nil {
		return pivotSpec{}, fmt.Errorf("relation %q: %w", rel.Name, err)
	}
	safeTargetPK, err := query.SafeIdent(targetPK)
	if err != nil {
		return pivotSpec{}, fmt.Errorf("relation %q: invalid target PK %q: %w", rel.Name, targetPK, err)
	}

	sourcePKType := fkColumnSQLType(ent, sourcePK, all, dialect)
	targetPKType := fkColumnSQLType(target, targetPK, all, dialect)
	idxName := defaultIndexName(safeThrough, []string{safeTargetKey})
	return pivotSpec{
		Safe: safeThrough,
		Cols: map[string]string{safeLocalKey: sourcePKType, safeTargetKey: targetPKType},
		DDL: fmt.Sprintf(
			"CREATE TABLE IF NOT EXISTS %s (\n\t%s %s NOT NULL,\n\t%s %s NOT NULL,\n\tPRIMARY KEY (%s, %s),\n\tFOREIGN KEY (%s) REFERENCES %s(%s) ON DELETE CASCADE,\n\tFOREIGN KEY (%s) REFERENCES %s(%s) ON DELETE CASCADE\n)",
			ddlIdent(safeThrough),
			ddlIdent(safeLocalKey), sourcePKType,
			ddlIdent(safeTargetKey), targetPKType,
			ddlIdent(safeLocalKey), ddlIdent(safeTargetKey),
			ddlIdent(safeLocalKey), referencedTable(dialect, safeSourceTable), ddlIdent(safeSourcePK),
			ddlIdent(safeTargetKey), referencedTable(dialect, safeTargetTable), ddlIdent(safeTargetPK),
		),
		DropDDL:      fmt.Sprintf("DROP TABLE IF EXISTS %s", ddlIdent(safeThrough)),
		IndexDDL:     createIndexSQL(dialect, false, idxName, safeThrough, ddlIdent(safeTargetKey)),
		DropIndexDDL: dropIndexSQL(safeThrough, idxName),
		fks: []declaredFK{
			{cols: []string{safeLocalKey}, target: ent, refTable: safeSourceTable, refCols: []string{safeSourcePK}, onDelete: entity.OnDeleteCascade},
			{cols: []string{safeTargetKey}, target: target, refTable: safeTargetTable, refCols: []string{safeTargetPK}, onDelete: entity.OnDeleteCascade},
		},
		links: &entity.Entity{Config: entity.EntityConfig{Fields: []schema.Field{{Name: safeLocalKey}, {Name: safeTargetKey}}}},
	}, nil
}

func checkStoredPivot(ctx context.Context, q queryer, table string, spec pivotSpec, dialect Dialect) error {
	cols, err := readLiveColumnsQ(ctx, q, table, dialect)
	if err != nil {
		return fmt.Errorf("read pivot table %s: %w", table, err)
	}
	if len(cols) == 0 {
		return nil
	}
	if err := checkPivotColumns(spec, cols, dialect); err != nil {
		return err
	}
	_, err = checkLivePivotConstraints(ctx, q, spec, dialect)
	return err
}

func migratePivotTables(ctx context.Context, exec execQueryer, ordered []*entity.Entity, all map[string]*entity.Entity, dialect Dialect) error {
	for ent, rel := range generatedPivots(ordered, all) {
		spec, err := buildPivotSpec(ent, rel, all, dialect)
		if err != nil {
			return err
		}
		if err := checkStoredPivot(ctx, exec, rel.Through, spec, dialect); err != nil {
			return err
		}
		if _, err := exec.ExecContext(ctx, spec.DDL); err != nil {
			return fmt.Errorf("create pivot table %s: %w", rel.Through, err)
		}
		if _, err := exec.ExecContext(ctx, spec.IndexDDL); err != nil {
			return fmt.Errorf("create index on pivot table %s(%s): %w", rel.Through, rel.ForeignKeyTarget, err)
		}
	}
	return nil
}
