package crud

import (
	"context"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/query"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/filter"
	"github.com/DonaldMurillo/gofastr/framework/hook"
	"github.com/DonaldMurillo/gofastr/internal/casing"
)

func isSafeIdentifier(s string) bool {
	return query.IsSafeSingleIdent(s)
}

// isSafeTable reports whether s is an identifier or a schema-qualified one.
func isSafeTable(s string) bool {
	_, err := query.SafeIdent(s)
	return err == nil
}

// selfJoinAlias is a self-joining hop's alias: app.nodes becomes nodes_sub.
func selfJoinAlias(table string) string {
	return tableBase(table) + "_sub"
}

type relationHop struct {
	Relation   entity.Relation
	Target     *entity.Entity
	Table      string
	SoftDelete bool
	Scopes     []filter.ParsedFilter
	// Pivot owns a many_to_many hop's Through table; nil when the migrator made it.
	Pivot           *entity.Entity
	PivotScopes     []filter.ParsedFilter
	HookScopes      []hook.WhereClause
	PivotHookScopes []hook.WhereClause
}

// nestedFilter is one parsed ?author.name=alice predicate.
type nestedFilter struct {
	Hops       []relationHop
	Relation   entity.Relation
	Field      string
	Op         filter.FilterOp
	Value      string
	Values     []string
	colType    schema.FieldType
	softDelete bool
	scopes     []filter.ParsedFilter
	table      string
}

// parseNestedFiltersValues parses the dotted keys of q (?comments.post.author.name_like=al)
// into nested filters; an unknown relation or field is an error.
func parseNestedFiltersValues(q url.Values, ent *entity.Entity, registry entity.Registry) ([]nestedFilter, error) {
	if ent == nil {
		return nil, nil
	}
	var out []nestedFilter
	for _, key := range slices.Sorted(maps.Keys(q)) {
		values := q[key]
		if !strings.Contains(key, ".") || len(values) == 0 {
			continue
		}
		parts := strings.Split(key, ".")
		hops, target, err := nestedPath(ent, registry, key, parts[:len(parts)-1])
		if err != nil {
			return nil, err
		}
		fieldName, op, err := splitFieldOp(target, parts[len(parts)-1])
		if err != nil {
			return nil, i18n.Wrap(reasonNestedFilter, err, map[string]any{"key": strconv.Quote(key)})
		}
		nf, err := nestedTarget(registry, target, hops, key, fieldName, op)
		if err != nil {
			return nil, err
		}
		total := len(values)
		if op == filter.OpIn {
			values, total = filter.SplitINValuesBounded(values, filter.MaxINListEntries)
		}
		if err := nestedValues(&nf, key, fieldName, values, total); err != nil {
			return nil, err
		}
		out = append(out, nf)
	}
	return out, nil
}

// nestedPath resolves the relation path rels from ent, one hop per relation; key names the filter in a refusal.
func nestedPath(ent *entity.Entity, registry entity.Registry, key string, rels []string) ([]relationHop, *entity.Entity, error) {
	if len(rels) > maxIncludeDepth {
		return nil, nil, i18n.NewError(reasonNestedTooManyHops, map[string]any{"key": strconv.Quote(key), "max": maxIncludeDepth})
	}
	currentEntity := ent
	var hops []relationHop
	for _, relName := range rels {
		rel, ok := relationByName(currentEntity, relName)
		if !ok {
			rel, ok = relationByName(currentEntity, casing.ToSnake(relName))
		}
		if !ok {
			return nil, nil, i18n.NewError(reasonNestedUnknownRel, map[string]any{"key": strconv.Quote(key), "relation": strconv.Quote(relName)})
		}
		target, err := entity.ResolveTarget(registry, currentEntity, rel.Entity)
		if err != nil {
			return nil, nil, i18n.Wrap(reasonNestedTargetFailed, err, map[string]any{"key": strconv.Quote(key), "target": strconv.Quote(rel.Entity)})
		}
		if target == nil {
			return nil, nil, i18n.NewError(reasonNestedTargetMissing, map[string]any{"key": strconv.Quote(key), "target": strconv.Quote(rel.Entity)})
		}
		if err := entity.CheckRelationKeys(currentEntity, rel, target); err != nil {
			return nil, nil, i18n.Wrap(reasonNestedCompositeKey, err, map[string]any{"key": strconv.Quote(key)})
		}
		hop, err := newRelationHop(registry, currentEntity, rel, target)
		if err != nil {
			return nil, nil, i18n.Wrap(reasonNestedTargetFailed, err, map[string]any{"key": strconv.Quote(key), "target": strconv.Quote(rel.Entity)})
		}
		hops = append(hops, hop)
		currentEntity = target
	}
	return hops, currentEntity, nil
}

// nestedTarget checks fieldName on the path's target, refusing an unsafe, hidden, unknown or no_query
// field and an op its type does not take, and returns the filter without its values.
func nestedTarget(registry entity.Registry, target *entity.Entity, hops []relationHop, key, fieldName string, op filter.FilterOp) (nestedFilter, error) {
	if !isSafeIdentifier(fieldName) {
		return nestedFilter{}, i18n.NewError(reasonNestedUnsafeField, map[string]any{"key": strconv.Quote(key)})
	}
	known, blocked := false, false
	var colType schema.FieldType
	if f, ok := nestedField(registry, target, fieldName); ok {
		known = !f.Hidden
		blocked = known && f.NoQuery
		if known {
			fieldName = f.Name
			colType = f.Type
		}
	}
	if blocked {
		return nestedFilter{}, i18n.NewError(reasonNestedNotFilterable, map[string]any{"key": strconv.Quote(key), "field": strconv.Quote(fieldName)})
	}
	if !known {
		return nestedFilter{}, i18n.NewError(reasonNestedUnknownField, map[string]any{"key": strconv.Quote(key), "field": strconv.Quote(fieldName), "entity": strconv.Quote(target.GetName())})
	}
	if err := filter.CheckOpType(fieldName, op, colType); err != nil {
		return nestedFilter{}, i18n.Wrap(reasonNestedFilter, err, map[string]any{"key": strconv.Quote(key)})
	}
	return nestedFilter{
		Hops:       hops,
		Relation:   hops[0].Relation,
		Field:      fieldName,
		Op:         op,
		colType:    colType,
		softDelete: hops[0].SoftDelete,
		table:      hops[0].Table,
	}, nil
}

// nestedValues sets nf's values, refusing an in-list of more than filter.MaxINListEntries (total counts them before
// any cut), a repeated single value and a value the column cannot hold; sent is the field as the caller named it.
func nestedValues(nf *nestedFilter, key, sent string, values []string, total int) error {
	if nf.Op == filter.OpIn {
		if total > filter.MaxINListEntries {
			return i18n.NewError(reasonNestedInListOverCap, map[string]any{
				"key": strconv.Quote(key), "field": strconv.Quote(nf.Field), "count": total, "max": filter.MaxINListEntries,
			})
		}
		nf.Values = values
	} else {
		if len(values) > 1 {
			return filter.RepeatedFilterError(key, len(values))
		}
		nf.Value = values[0]
	}
	if err := checkNestedValues(sent, *nf); err != nil {
		return i18n.Wrap(reasonNestedFilter, err, map[string]any{"key": strconv.Quote(key)})
	}
	return nil
}

// nestedField finds the field name names on target, by column, wire or
// camelCase name, Hidden fields included.
func nestedField(registry entity.Registry, target *entity.Entity, name string) (schema.Field, bool) {
	for _, f := range entity.ValueFields(registry, target) {
		if f.Name == name || (f.WireName != "" && f.WireName == name) || casing.ToSnake(name) == f.Name {
			return f, true
		}
	}
	return schema.Field{}, false
}

// splitFieldOp splits a nested key's last segment into field and operator
// as filter.ReadKey splits a top-level key.
func splitFieldOp(target *entity.Entity, raw string) (string, filter.FilterOp, error) {
	visible := func(name string) bool {
		f, ok := nestedField(nil, target, name)
		return ok && !f.Hidden
	}
	name, op, _, err := filter.ReadKey(raw, visible)
	return name, op, err
}

// checkNestedValues refuses a value filter.CoerceValue refuses for the
// target column; a like value is checked as text.
func checkNestedValues(sent string, nf nestedFilter) error {
	switch nf.Op {
	case filter.OpLike:
		_, err := filter.CoerceValue(sent, schema.String, nf.Value)
		return err
	case filter.OpIn:
		for _, v := range nf.Values {
			if _, err := filter.CoerceValue(sent, nf.colType, v); err != nil {
				return err
			}
		}
		return nil
	default:
		_, err := filter.CoerceValue(sent, nf.colType, nf.Value)
		return err
	}
}

// NestedFilter is the in-process form of ?author.name=alice. Relation is a
// relation path on the parent entity and Field a field of its target. For
// OpIn set Values; Value is ignored.
type NestedFilter struct {
	Relation string
	Field    string
	Op       filter.FilterOp
	Value    string
	Values   []string
}

// resolveNestedFilters is parseNestedFiltersValues for in-process specs.
func resolveNestedFilters(ent *entity.Entity, registry entity.Registry, specs []NestedFilter) ([]nestedFilter, error) {
	if ent == nil || len(specs) == 0 {
		return nil, nil
	}
	out := make([]nestedFilter, 0, len(specs))
	for _, spec := range specs {
		key := spec.Relation + "." + spec.Field
		hops, target, err := nestedPath(ent, registry, key, strings.Split(spec.Relation, "."))
		if err != nil {
			return nil, err
		}
		op := spec.Op
		if op == "" {
			op = filter.OpEq
		}
		switch op {
		case filter.OpEq, filter.OpNe, filter.OpGt, filter.OpGte, filter.OpLt, filter.OpLte, filter.OpLike, filter.OpIn:
		default:
			return nil, fmt.Errorf("nested filter %q: unsupported operator %q", key, spec.Op)
		}
		nf, err := nestedTarget(registry, target, hops, key, spec.Field, op)
		if err != nil {
			return nil, err
		}
		values := []string{spec.Value}
		if op == filter.OpIn {
			values = spec.Values
		}
		if err := nestedValues(&nf, key, spec.Field, values, len(values)); err != nil {
			return nil, err
		}
		out = append(out, nf)
	}
	return out, nil
}

// applyNestedFilters adds one EXISTS subquery per filter through addWhere.
func applyNestedFilters(addWhere func(sql string, args ...any), parentTable string, parentKey []string, filters []nestedFilter) {
	for _, nf := range filters {
		sql, args := buildExistsSubquery(parentTable, parentKey, nf)
		addWhere(sql, args...)
	}
}

// buildExistsSubquery returns the WHERE fragment for one nested filter;
// its $N placeholders are renumbered by the outer builder.
func buildExistsSubquery(parentTable string, parentKey []string, nf nestedFilter) (string, []any) {
	hops := nf.Hops
	if len(hops) == 0 {
		relTable := nf.table
		if relTable == "" {
			relTable = nf.Relation.Entity
		}
		hops = []relationHop{{
			Relation:   nf.Relation,
			Table:      relTable,
			SoftDelete: nf.softDelete,
			Scopes:     nf.scopes,
		}}
	}

	col := nf.Field
	if !isSafeIdentifier(col) {
		return "1 = 0", nil
	}

	for _, hop := range hops {
		for _, sc := range hop.Scopes {
			if !isSafeIdentifier(sc.Field) {
				return "1 = 0", nil
			}
		}
	}

	return buildHopSubquery(parentTable, parentKey, hops, nf)
}

// keyJoin renders "lt.a = rt.x AND lt.b = rt.y" for lcols and rcols.
func keyJoin(lt string, lcols []string, rt string, rcols []string) string {
	conds := make([]string, len(lcols))
	for i := range lcols {
		conds[i] = query.QuoteKeyword(lt+"."+lcols[i]) + " = " + query.QuoteKeyword(rt+"."+rcols[i])
	}
	return strings.Join(conds, " AND ")
}

// safeIdentifiers reports whether cols is non-empty and all plain identifiers.
func safeIdentifiers(cols []string) bool {
	return len(cols) > 0 && !slices.ContainsFunc(cols, func(c string) bool { return !isSafeIdentifier(c) })
}

func buildHopSubquery(parentTable string, parentKey []string, hops []relationHop, nf nestedFilter) (string, []any) {
	if len(hops) == 0 {
		return "1 = 1", nil
	}

	hop := hops[0]
	rel := hop.Relation
	relTable := hop.Table
	if relTable == "" {
		relTable = rel.Entity
	}
	targetKey := hop.Target.KeyColumns()
	fks := rel.ForeignKey
	var joinable bool
	switch rel.Type {
	case entity.RelManyToOne:
		joinable = len(fks) == len(targetKey)
	case entity.RelHasOne, entity.RelHasMany:
		joinable = len(fks) == len(parentKey)
	case entity.RelManyToMany:
		joinable = len(parentKey) == 1 && len(targetKey) == 1
	}
	if !joinable || !isSafeTable(parentTable) || !safeIdentifiers(parentKey) || !isSafeTable(relTable) || !safeIdentifiers(targetKey) {
		return "1 = 0", nil
	}
	if rel.Type != entity.RelManyToMany && !safeIdentifiers(fks) {
		return "1 = 0", nil
	}

	subTable := relTable
	aliasClause := query.QuoteKeyword(relTable)
	if relTable == parentTable {
		subTable = selfJoinAlias(relTable)
		aliasClause = fmt.Sprintf("%s %s", query.QuoteKeyword(relTable), query.QuoteKeyword(subTable))
	}

	var args []any
	var scopeClause string
	if len(hop.Scopes) > 0 {
		var scopeArgs []any
		scopeClause, scopeArgs = renderReadScope(hop.Scopes, subTable, 1)
		if scopeClause == "" {
			return "1 = 0", nil
		}
		args = append(args, scopeArgs...)
	}
	if hookPred, hookArgs := hookScopeSubquery(subTable, relTable, targetKey, hop.HookScopes); hookPred != "" {
		if scopeClause != "" {
			scopeClause += " AND "
		}
		scopeClause += hookPred
		args = append(args, hookArgs...)
	}

	var innerPredicate string
	if len(hops) == 1 {
		col := nf.Field
		var fieldPred string
		if nf.Op == filter.OpIn {
			if len(nf.Values) == 0 {
				return "1 = 0", nil
			}
			ph := make([]string, len(nf.Values))
			for i, v := range nf.Values {
				ph[i] = fmt.Sprintf("$%d", len(args)+1)
				args = append(args, filter.TypedBind(nf.colType, v))
			}
			fieldPred = fmt.Sprintf("%s IN (%s)", query.QuoteKeyword(subTable+"."+col), strings.Join(ph, ","))
		} else if nf.Op == filter.OpLike {
			var arg string
			fieldPred, arg = filter.LikeClause(subTable+"."+col, len(args)+1, nf.Value)
			args = append(args, arg)
		} else {
			fieldPred = fmt.Sprintf("%s %s $%d", query.QuoteKeyword(subTable+"."+col), opToSQL(nf.Op), len(args)+1)
			args = append(args, filter.TypedBind(nf.colType, nf.Value))
		}
		innerPredicate = fieldPred
	} else {
		subSQL, subArgs := buildHopSubquery(subTable, targetKey, hops[1:], nf)
		args = append(args, subArgs...)
		innerPredicate = subSQL
	}

	if scopeClause != "" {
		innerPredicate = scopeClause + " AND " + innerPredicate
	}
	if hop.SoftDelete {
		innerPredicate = fmt.Sprintf("%s.deleted_at IS NULL AND %s", query.QuoteKeyword(subTable), innerPredicate)
	}

	switch rel.Type {
	case entity.RelManyToOne:
		return fmt.Sprintf(
			"EXISTS (SELECT 1 FROM %s WHERE %s AND %s)",
			aliasClause, keyJoin(subTable, targetKey, parentTable, fks), innerPredicate,
		), args
	case entity.RelHasOne, entity.RelHasMany:
		return fmt.Sprintf(
			"EXISTS (SELECT 1 FROM %s WHERE %s AND %s)",
			aliasClause, keyJoin(subTable, fks, parentTable, parentKey), innerPredicate,
		), args
	case entity.RelManyToMany:
		if !isSafeTable(rel.Through) || !isSafeIdentifier(rel.ForeignKeyTarget) || !isSafeIdentifier(rel.LocalKey) {
			return "1 = 0", nil
		}
		pivotWhere, pivotArgs := pivotClause(hop.Pivot, hop.PivotScopes, rel.Through, len(args)+1)
		args = append(args, pivotArgs...)
		if hookPred, hookArgs := pivotHookScope(hop.Pivot, rel.Through, hop.PivotHookScopes); hookPred != "" {
			pivotWhere += " AND " + hookPred
			args = append(args, hookArgs...)
		}
		return fmt.Sprintf(
			"EXISTS (SELECT 1 FROM %s JOIN %s ON %s = %s WHERE %s = %s AND %s%s)",
			aliasClause, query.QuoteKeyword(rel.Through),
			query.QuoteKeyword(subTable+"."+targetKey[0]), query.QuoteKeyword(rel.Through+"."+rel.ForeignKeyTarget),
			query.QuoteKeyword(rel.Through+"."+rel.LocalKey), query.QuoteKeyword(parentTable+"."+parentKey[0]),
			innerPredicate,
			pivotWhere,
		), args
	default:
		return "1 = 0", nil
	}
}

func opToSQL(op filter.FilterOp) string {
	switch op {
	case filter.OpEq:
		return "="
	case filter.OpNe:
		return "!="
	case filter.OpGt:
		return ">"
	case filter.OpGte:
		return ">="
	case filter.OpLt:
		return "<"
	case filter.OpLte:
		return "<="
	case filter.OpLike:
		return "LIKE"
	case filter.OpIn:
		return "="
	}
	return "="
}

// scopeNestedFiltersForCaller narrows every filter to the rows the caller
// may read and refuses a target they may not read at all.
func (ch *CrudHandler) scopeNestedFiltersForCaller(ctx context.Context, filters []nestedFilter) error {
	return ch.scopeNestedFilters(ctx, filters, true)
}

// scopeNestedFilters narrows every filter to the caller's owner, tenant,
// read and hook scopes; checkPosture also asks whether they may read each target.
func (ch *CrudHandler) scopeNestedFilters(ctx context.Context, filters []nestedFilter, checkPosture bool) error {
	if len(filters) == 0 {
		return nil
	}
	if ch.Registry == nil {
		return fmt.Errorf("nested filter: registry required for scoping")
	}
	for i := range filters {
		if err := ch.scopeOneNestedFilter(ctx, &filters[i], checkPosture); err != nil {
			return err
		}
	}
	return nil
}

func (ch *CrudHandler) scopeOneNestedFilter(ctx context.Context, nf *nestedFilter, checkPosture bool) error {
	if len(nf.Hops) == 0 {
		return ch.scopeDirectNestedFilter(ctx, nf, checkPosture)
	}
	parent := ch.Entity
	for h := range nf.Hops {
		target, err := ch.scopeNestedHop(ctx, parent, &nf.Hops[h], checkPosture)
		if err != nil {
			return err
		}
		if h == 0 {
			nf.scopes = nf.Hops[h].Scopes
		}
		parent = target
	}
	return nil
}

func (ch *CrudHandler) scopeDirectNestedFilter(ctx context.Context, nf *nestedFilter, checkPosture bool) error {
	target, err := entity.ResolveTarget(ch.Registry, ch.Entity, nf.Relation.Entity)
	if err != nil || target == nil {
		return &includeForbiddenError{Entity: nf.Relation.Entity}
	}
	probe := ch.forEntity(target)
	if checkPosture && (!probe.relationReachable(ctx, "read") || !probe.CanReadScoped(ctx)) {
		return &includeForbiddenError{Entity: target.GetName()}
	}
	var scopes []filter.ParsedFilter
	scopes = append(scopes, eagerScopeFilters(ctx, target)...)
	scopes = append(scopes, readScopeFilters(ctx, target, ch.Registry)...)
	nf.scopes = scopes
	return nil
}

func (ch *CrudHandler) scopeNestedHop(ctx context.Context, parent *entity.Entity, hop *relationHop, checkPosture bool) (*entity.Entity, error) {
	target := hop.Target
	if target == nil {
		var err error
		target, err = entity.ResolveTarget(ch.Registry, parent, hop.Relation.Entity)
		if err != nil || target == nil {
			return nil, &includeForbiddenError{Entity: hop.Relation.Entity}
		}
		hop.Target = target
	}
	if err := ch.checkNestedHopAccess(ctx, target, hop.Pivot, checkPosture); err != nil {
		return nil, err
	}
	var scopes []filter.ParsedFilter
	scopes = append(scopes, eagerScopeFilters(ctx, target)...)
	scopes = append(scopes, readScopeFilters(ctx, target, ch.Registry)...)
	hop.Scopes = scopes
	hop.PivotScopes = pivotScopes(ctx, hop.Pivot, ch.Registry)
	if err := ch.applyNestedHopHooks(ctx, target, hop, checkPosture); err != nil {
		return nil, err
	}
	return target, nil
}

func (ch *CrudHandler) checkNestedHopAccess(ctx context.Context, target, pivot *entity.Entity, checkPosture bool) error {
	if !checkPosture {
		return nil
	}
	probe := ch.forEntity(target)
	if !probe.relationReachable(ctx, "read") || !probe.CanReadScoped(ctx) {
		return &includeForbiddenError{Entity: target.GetName()}
	}
	return ch.checkPivotReadable(ctx, pivot)
}

func (ch *CrudHandler) applyNestedHopHooks(ctx context.Context, target *entity.Entity, hop *relationHop, checkPosture bool) error {
	if !checkPosture && !readHooksEnabled(ctx) {
		return nil
	}
	where, err := ch.childBeforeScopes(ctx, target, hop.Relation)
	if err != nil {
		return err
	}
	hop.HookScopes = where
	pivotWhere, err := ch.childBeforeScopes(ctx, hop.Pivot, hop.Relation)
	if err != nil {
		return err
	}
	hop.PivotHookScopes = pivotWhere
	return nil
}

func newRelationHop(registry entity.Registry, source *entity.Entity, rel entity.Relation, target *entity.Entity) (relationHop, error) {
	hop := relationHop{
		Relation:   rel,
		Target:     target,
		Table:      resolvedTable(target, rel),
		SoftDelete: target.Config.Scope.SoftDelete,
	}
	if rel.Type == entity.RelManyToMany {
		pivot, err := entity.PivotEntity(registry, source, rel.Through)
		if err != nil {
			return relationHop{}, err
		}
		hop.Pivot = pivot
	}
	return hop, nil
}

func resolvedTable(target *entity.Entity, rel entity.Relation) string {
	if target != nil && target.GetTable() != "" {
		return target.GetTable()
	}
	return rel.Entity
}

func (ch *CrudHandler) scopeNestedFiltersInProcess(ctx context.Context, filters []nestedFilter) error {
	if len(filters) == 0 {
		return nil
	}
	return ch.scopeNestedFilters(ctx, filters, inScopedReader(ctx))
}
