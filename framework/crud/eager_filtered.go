package crud

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"github.com/DonaldMurillo/gofastr/core/query"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/filter"
)

// loadIncludeNode loads one include node's rows for the parent ids into
// result, shaped as EagerLoad's.
func loadIncludeNode(ctx context.Context, db DBExecutor, parentTable string, parentKey []string, node *IncludeNode, ids []string, result map[string]map[string]any, budget *includeBudget) error {
	safeEntity, safeParentTable, err := validateIncludeNodeIdents(parentTable, parentKey, node)
	if err != nil {
		return err
	}
	rel := node.Relation
	targetKey := node.Target.KeyColumns()
	if rel.Type == entity.RelManyToMany && len(targetKey) > 1 {
		targetKey = targetKey[:1]
	}
	hookPred, hookArgs := hookScopeSubquery(safeEntity, safeEntity, targetKey, node.HookScopes)
	scope := hookScope{sql: hookPred, args: hookArgs}
	tr := newTargetRead(safeEntity, nil, node, scope, budget)

	switch rel.Type {
	case entity.RelHasOne, entity.RelHasMany:
		return loadIncludeHasMany(ctx, db, parentKey, rel, tr, ids, result)
	case entity.RelManyToOne:
		return loadIncludeBelongsTo(ctx, db, safeParentTable, parentKey, targetKey, node, tr, ids, result)
	case entity.RelManyToMany:
		return loadIncludeManyToMany(ctx, db, safeEntity, node, scope, ids, result, tr)
	}
	return nil
}

func validateIncludeNodeIdents(parentTable string, parentKey []string, node *IncludeNode) (string, string, error) {
	rel := node.Relation
	if node.Target == nil {
		return "", "", fmt.Errorf("eager filtered: relation %q has no resolved target entity", rel.Name)
	}
	safeEntity, err := query.SafeIdent(node.Target.GetTable())
	if err != nil {
		return "", "", fmt.Errorf("eager filtered: invalid target table %q: %w", node.Target.GetTable(), err)
	}
	safeParentTable, err := query.SafeIdent(parentTable)
	if err != nil {
		return "", "", fmt.Errorf("eager filtered: invalid parent table %q: %w", parentTable, err)
	}
	if rel.Type == entity.RelManyToMany && len(parentKey) != 1 {
		return "", "", fmt.Errorf("eager filtered: relation %q: %w", rel.Name, entity.ErrCompositeKey)
	}
	for _, k := range parentKey {
		if _, err := query.SafeIdent(k); err != nil {
			return "", "", fmt.Errorf("eager filtered: invalid parent PK %q: %w", k, err)
		}
	}
	for _, f := range node.Filters {
		if _, err := query.SafeIdent(f.Field); err != nil {
			return "", "", fmt.Errorf("eager filtered: invalid filter field %q: %w", f.Field, err)
		}
	}
	return safeEntity, safeParentTable, nil
}

func loadIncludeHasMany(ctx context.Context, db DBExecutor, parentKey []string, rel entity.Relation, tr targetRead, ids []string, result map[string]map[string]any) error {
	safeFKs, err := relationFKs(rel)
	if err != nil {
		return fmt.Errorf("eager filtered: %w", err)
	}
	if len(safeFKs) != len(parentKey) {
		shape := entity.ErrForeignKeyShape
		if len(safeFKs) == 1 {
			shape = entity.ErrCompositeKey
		}
		return fmt.Errorf("eager filtered: relation %q: %w: its parent is keyed on (%s)", rel.Name, shape, strings.Join(parentKey, ", "))
	}
	tr.key = safeFKs
	return tr.loadHasMany(ctx, db, rel, ids, result)
}

func loadIncludeBelongsTo(ctx context.Context, db DBExecutor, safeParentTable string, parentKey, targetKey []string, node *IncludeNode, tr targetRead, ids []string, result map[string]map[string]any) error {
	safeFKs, err := relationFKs(node.Relation)
	if err != nil {
		return fmt.Errorf("eager filtered: %w", err)
	}
	safeTargetKey, err := query.SafeColumns(targetKey, "column")
	if err != nil {
		return fmt.Errorf("eager filtered: invalid target key: %w", err)
	}
	if len(safeTargetKey) != len(safeFKs) {
		return fmt.Errorf("eager filtered: relation %q: %w: %s is keyed on (%s)", node.Relation.Name, entity.ErrForeignKeyShape, node.Target.GetName(), strings.Join(safeTargetKey, ", "))
	}
	tr.key = safeTargetKey
	return tr.loadBelongsTo(ctx, db, safeParentTable, parentKey, safeFKs, node.Relation, ids, result)
}

func loadIncludeManyToMany(ctx context.Context, db DBExecutor, safeEntity string, node *IncludeNode, scope hookScope, ids []string, result map[string]map[string]any, tr targetRead) error {
	targetPK, err := node.Target.KeyColumn()
	if err != nil {
		return err
	}
	if targetPK, err = query.SafeIdent(targetPK); err != nil {
		return fmt.Errorf("eager filtered: invalid target key %q: %w", targetPK, err)
	}
	pivotKeys, err := validatePivotIdentifiers(node.Relation)
	if err != nil {
		return fmt.Errorf("eager filtered: %w", err)
	}
	return loadManyToManyFiltered(ctx, db, safeEntity, targetPK, pivotKeys, node, scope, ids, result, tr.mtmSoftDelete(), tr.served, tr.budget)
}

// servedCols maps each served column, case-folded, to its declared name; nil
// serves every column.
type servedCols map[string]string

func (s servedCols) set(row map[string]any, c string, v any) {
	if s == nil {
		row[c] = v
		return
	}
	if name, ok := s[foldIdent(c)]; ok {
		row[name] = v
	}
}

// foldIdent lowercases ASCII letters, as Postgres folds an unquoted name.
func foldIdent(s string) string {
	b := []byte(s)
	for i, c := range b {
		if 'A' <= c && c <= 'Z' {
			b[i] = c + ('a' - 'A')
		}
	}
	return string(b)
}

func servedColumns(target *entity.Entity) servedCols {
	if target == nil {
		return nil
	}
	set := servedCols{}
	for _, k := range target.KeyColumns() {
		set[foldIdent(k)] = k
	}
	for _, f := range target.GetFields() {
		if !f.Hidden {
			set[foldIdent(f.Name)] = f.Name
		}
	}
	return set
}

// hookScope is a Before-hook predicate numbered from $1; a loader renders it
// first and numbers its own placeholders from next.
type hookScope struct {
	sql  string
	args []any
}

func (h hookScope) next() int { return len(h.args) + 1 }

func (h hookScope) and(where string) string {
	if h.sql == "" {
		return where
	}
	return h.sql + " AND " + where
}

const hookScopeShell = "SELECT 1 FROM t WHERE "

// also is h AND o as one scope numbered from $1, renumbered by the query
// builder.
func (h hookScope) also(o hookScope) hookScope {
	if o.sql == "" {
		return h
	}
	if h.sql == "" {
		return o
	}
	sql, args := query.Select("1").From("t").Where(h.sql, h.args...).Where(o.sql, o.args...).Build()
	where, ok := strings.CutPrefix(sql, hookScopeShell)
	if !ok {
		return hookScope{sql: "1 = 0"}
	}
	return hookScope{sql: where, args: args}
}

// targetRead reads a relation target's rows by key, filtered and scoped.
type targetRead struct {
	table               string
	key                 []string
	target              *entity.Entity
	filters, readScopes []filter.ParsedFilter
	scope               hookScope
	softDeleteFilter    string
	served              servedCols
	budget              *includeBudget
}

func newTargetRead(table string, key []string, node *IncludeNode, scope hookScope, budget *includeBudget) targetRead {
	sd := ""
	if node.Target != nil && node.Target.Config.Scope.SoftDelete {
		sd = " AND deleted_at IS NULL"
	}
	return targetRead{
		table: table, key: key, target: node.Target,
		filters: node.Filters, readScopes: node.ReadScopes, scope: scope,
		softDeleteFilter: sd, served: servedColumns(node.Target), budget: budget,
	}
}

func (tr targetRead) mtmSoftDelete() string {
	if tr.softDeleteFilter == "" {
		return ""
	}
	return " AND " + query.QuoteKeyword(tr.table) + ".deleted_at IS NULL"
}

// each calls add with every row whose key is one of ids, and that key.
func (tr targetRead) each(ctx context.Context, db DBExecutor, ids []string, add func(key string, row map[string]any)) error {
	return eachKeyChunk(ids, len(tr.key), func(ids []string) error {
		q, args, ok, err := tr.statement(ids)
		if err != nil || !ok {
			return err
		}
		rows, err := db.QueryContext(ctx, q, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		return tr.scan(rows, add)
	})
}

func (tr targetRead) statement(ids []string) (string, []any, bool, error) {
	where, keyArgs, ok, err := keyInClause(tr.key, ids, tr.scope.next())
	if err != nil || !ok {
		return "", nil, false, err
	}
	args := append(append([]any(nil), tr.scope.args...), keyArgs...)
	extra, extraArgs := filterClause(tr.filters, len(args)+1)
	readClause, readArgs := renderReadScope(tr.readScopes, "", len(args)+len(extraArgs)+1)
	if readClause != "" {
		readClause = " AND " + readClause
	}
	q := fmt.Sprintf("SELECT * FROM %s WHERE %s%s%s%s",
		query.QuoteKeyword(tr.table), tr.scope.and(where), extra, readClause, tr.softDeleteFilter)
	return q, append(append(args, extraArgs...), readArgs...), true, nil
}

func (tr targetRead) scan(rows *sql.Rows, add func(key string, row map[string]any)) error {
	cols, err := rows.Columns()
	if err != nil {
		return err
	}
	boolCols := databaseBoolColumnsForEntity(rows, len(cols), entityFieldsOf(tr.target), cols)
	for rows.Next() {
		if err := tr.budget.spend(1); err != nil {
			return err
		}
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return err
		}
		row := make(map[string]any, len(cols))
		for i, c := range cols {
			tr.served.set(row, c, convertDatabaseValue(vals[i], boolCols[i]))
		}
		if key, ok := scannedKey(cols, vals, tr.key); ok {
			add(key, row)
		}
	}
	return rows.Err()
}

func (tr targetRead) loadHasMany(ctx context.Context, db DBExecutor, rel entity.Relation, ids []string, result map[string]map[string]any) error {
	return tr.each(ctx, db, ids, func(parentID string, row map[string]any) {
		attachChildRow(rel, parentID, row, result)
	})
}

func (tr targetRead) loadBelongsTo(ctx context.Context, db DBExecutor, parentTable string, parentKey, safeFKs []string, rel entity.Relation, ids []string, result map[string]map[string]any) error {
	sourceToFK, fks, err := belongsToFKs(ctx, db, parentTable, parentKey, safeFKs, ids)
	if err != nil {
		return err
	}
	targetByID := map[string]map[string]any{}
	if err := tr.each(ctx, db, fks, func(id string, row map[string]any) { targetByID[id] = row }); err != nil {
		return err
	}
	for srcID, fk := range sourceToFK {
		if tgt, found := targetByID[fk]; found {
			if entry, ok := result[srcID]; ok {
				entry[rel.Name] = tgt
			}
		}
	}
	return nil
}

type pivotIdentifiers struct {
	through, localKey, foreignKeyTarget string
}

func validatePivotIdentifiers(rel entity.Relation) (pivotIdentifiers, error) {
	through, err := query.SafeIdent(rel.Through)
	if err != nil {
		return pivotIdentifiers{}, fmt.Errorf("invalid through table %q: %w", rel.Through, err)
	}
	localKey, err := query.SafeIdent(rel.LocalKey)
	if err != nil {
		return pivotIdentifiers{}, fmt.Errorf("invalid local key %q: %w", rel.LocalKey, err)
	}
	foreignKeyTarget, err := query.SafeIdent(rel.ForeignKeyTarget)
	if err != nil {
		return pivotIdentifiers{}, fmt.Errorf("invalid FK target %q: %w", rel.ForeignKeyTarget, err)
	}
	return pivotIdentifiers{through: through, localKey: localKey, foreignKeyTarget: foreignKeyTarget}, nil
}

func loadManyToManyFiltered(ctx context.Context, db DBExecutor, safeEntity, targetPK string, pivotKeys pivotIdentifiers, node *IncludeNode, scope hookScope, ids []string, result map[string]map[string]any, softDeleteFilter string, served servedCols, budget *includeBudget) error {
	pivotHook, pivotHookArgs := pivotHookScope(node.Pivot, pivotKeys.through, node.PivotHookScopes)
	scope = scope.also(hookScope{sql: pivotHook, args: pivotHookArgs})
	return eachKeyChunk(ids, 1, func(ids []string) error {
		return loadLinkedRows(ctx, db, safeEntity, targetPK, pivotKeys, node, scope, ids, result, softDeleteFilter, served, budget)
	})
}

func loadLinkedRows(ctx context.Context, db DBExecutor, safeEntity, targetPK string, pivotKeys pivotIdentifiers, node *IncludeNode, scope hookScope, ids []string, result map[string]map[string]any, softDeleteFilter string, served servedCols, budget *includeBudget) error {
	rel := node.Relation
	placeholders := make([]string, len(ids))
	args := make([]any, 0, len(scope.args)+len(ids))
	args = append(args, scope.args...)
	for i, id := range ids {
		placeholders[i] = fmt.Sprintf("$%d", len(args)+1)
		args = append(args, id)
	}
	extra, extraArgs := filterClauseQualified(node.Filters, safeEntity, len(args)+1)
	readClause, readArgs := renderReadScope(node.ReadScopes, safeEntity, len(args)+len(extraArgs)+1)
	if readClause != "" {
		readClause = " AND " + readClause
	}
	pivotWhere, pivotArgs := pivotClause(node.Pivot, node.PivotScopes, pivotKeys.through, len(args)+len(extraArgs)+len(readArgs)+1)
	qEntity, qThrough := query.QuoteKeyword(safeEntity), query.QuoteKeyword(pivotKeys.through)
	qLocal, qFKTarget := query.QuoteKeyword(pivotKeys.localKey), query.QuoteKeyword(pivotKeys.foreignKeyTarget)
	q := fmt.Sprintf("SELECT %s.*, %s.%s AS __parent_id FROM %s JOIN %s ON %s.%s = %s.%s WHERE %s%s.%s IN (%s)%s%s%s%s",
		qEntity, qThrough, qLocal, qEntity, qThrough, qEntity, query.QuoteKeyword(targetPK), qThrough, qFKTarget,
		scope.and(""), qThrough, qLocal, strings.Join(placeholders, ", "), extra, readClause, pivotWhere, softDeleteFilter)
	rows, err := db.QueryContext(ctx, q, append(append(append(args, extraArgs...), readArgs...), pivotArgs...)...)
	if err != nil {
		return err
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return err
	}
	// The pivot key follows target.*. A target may itself declare __parent_id.
	targetCols := cols[:len(cols)-1]
	boolCols := databaseBoolColumnsForEntity(rows, len(targetCols), entityFieldsOf(node.Target), targetCols)
	vals := make([]any, len(targetCols))
	ptrs := make([]any, len(cols))
	for i := range vals {
		ptrs[i] = &vals[i]
	}
	var parentID string
	ptrs[len(targetCols)] = &parentID
	for rows.Next() {
		if err := budget.spend(1); err != nil {
			return err
		}
		if err := rows.Scan(ptrs...); err != nil {
			return err
		}
		row := make(map[string]any, len(targetCols))
		for i, c := range targetCols {
			served.set(row, c, convertDatabaseValue(vals[i], boolCols[i]))
		}
		attachChildRow(rel, parentID, row, result)
	}
	return rows.Err()
}

// filterClause renders filters as " AND col OP $N ...", numbered from
// startIdx, with a run of same-list IN values as one IN list.
func filterClause(filters []filter.ParsedFilter, startIdx int) (string, []any) {
	return renderFilterClause(filters, "", startIdx)
}

// filterClauseQualified is filterClause with each column qualified by table.
func filterClauseQualified(filters []filter.ParsedFilter, table string, startIdx int) (string, []any) {
	return renderFilterClause(filters, table, startIdx)
}

func renderFilterClause(filters []filter.ParsedFilter, table string, startIdx int) (string, []any) {
	if len(filters) == 0 {
		return "", nil
	}
	if !filtersIdentifiersSafe(filters, table) {
		return " AND 1 = 0", nil
	}
	col := qualifiedCol(table)
	var parts []string
	var args []any
	idx := startIdx
	for i := 0; i < len(filters); i++ {
		clause, extra, consumed := renderFilterTerm(filters, i, col, idx)
		parts = append(parts, clause)
		args = append(args, extra...)
		idx += len(extra)
		i += consumed
	}
	return " AND " + strings.Join(parts, " AND "), args
}

func filtersIdentifiersSafe(filters []filter.ParsedFilter, table string) bool {
	if table != "" && !isSafeTable(table) {
		return false
	}
	for _, f := range filters {
		if !isSafeIdentifier(f.Field) {
			return false
		}
	}
	return true
}

func qualifiedCol(table string) func(string) string {
	return func(field string) string {
		if table != "" {
			return query.QuoteKeyword(table + "." + field)
		}
		return query.QuoteKeyword(field)
	}
}

func renderFilterTerm(filters []filter.ParsedFilter, i int, col func(string) string, idx int) (string, []any, int) {
	f := filters[i]
	switch f.Op {
	case readOpFailClosed:
		return fmt.Sprintf("%s IS NULL AND 1 = 0", col(f.Field)), nil, 0
	case filter.OpIn:
		phs := []string{fmt.Sprintf("$%d", idx)}
		args := []any{f.BindValue()}
		consumed := 0
		for i+consumed+1 < len(filters) && f.SameINList(filters[i+consumed+1]) {
			consumed++
			phs = append(phs, fmt.Sprintf("$%d", idx+consumed))
			args = append(args, filters[i+consumed].BindValue())
		}
		return fmt.Sprintf("%s IN (%s)", col(f.Field), strings.Join(phs, ", ")), args, consumed
	case filter.OpLike:
		clause, arg := filter.LikeClause(col(f.Field), idx, f.Value)
		return clause, []any{arg}, 0
	default:
		return fmt.Sprintf("%s %s $%d", col(f.Field), opToSQL(f.Op), idx), []any{f.BindValue()}, 0
	}
}
