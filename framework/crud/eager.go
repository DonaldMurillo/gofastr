package crud

import (
	"context"
	"fmt"
	"strings"

	"github.com/DonaldMurillo/gofastr/core/query"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/filter"
	"github.com/DonaldMurillo/gofastr/framework/owner"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
)

// EagerLoad loads relations for the parent record ids in batched queries
// and returns, by parent id, each relation's row or rows.
//
// With a registry each relation's target is resolved against ent's version
// and its loaded rows get the target's own read scrubs: soft-deleted rows
// excluded, only declared non-Hidden columns served, owner, tenant and read
// scope applied, and values decoded as the target's own read returns them.
// It errors when a target cannot be resolved. Without a registry rows are
// served raw, so a caller loading a scoped, soft-deleting or Hidden-field
// target must pass one.
func EagerLoad(ctx context.Context, db DBExecutor, ent *entity.Entity, relations []entity.Relation, ids []string, reg ...entity.Registry) (map[string]map[string]any, error) {
	if len(ids) == 0 || len(relations) == 0 {
		return make(map[string]map[string]any), nil
	}
	var registry entity.Registry
	if len(reg) > 0 {
		registry = reg[0]
	}
	tableName := ent.GetTable()
	if _, err := query.SafeIdent(tableName); err != nil {
		return nil, fmt.Errorf("eager load: invalid parent table %q: %w", tableName, err)
	}
	result := make(map[string]map[string]any, len(ids))
	for _, id := range ids {
		result[id] = make(map[string]any)
	}
	for _, rel := range relations {
		if err := loadEagerRelation(ctx, db, ent, tableName, ent.KeyColumns(), rel, ids, result, registry); err != nil {
			return nil, err
		}
	}
	return result, nil
}

func loadEagerRelation(ctx context.Context, db DBExecutor, ent *entity.Entity, tableName string, keyCols []string, rel entity.Relation, ids []string, result map[string]map[string]any, registry entity.Registry) error {
	var safeFKs []string
	if rel.Type != entity.RelManyToMany {
		var err error
		if safeFKs, err = relationFKs(rel); err != nil {
			return fmt.Errorf("eager load %s: %w", rel.Name, err)
		}
	}
	target, safeRelEntity, err := resolveEagerTarget(registry, ent, rel)
	if err != nil {
		return err
	}
	if err := entity.CheckRelationKeys(ent, rel, target); err != nil {
		return fmt.Errorf("eager load %s: %w", rel.Name, err)
	}
	targetKey, err := query.SafeColumns(target.KeyColumns(), "column")
	if err != nil {
		return fmt.Errorf("eager load %s: invalid key column: %w", rel.Name, err)
	}
	node := &IncludeNode{
		Relation:   rel,
		Target:     target,
		Filters:    eagerScopeFilters(ctx, target),
		ReadScopes: readScopeFilters(ctx, target, registry),
	}
	if err := dispatchEagerRelation(ctx, db, ent, tableName, keyCols, safeRelEntity, safeFKs, targetKey, node, ids, result, registry); err != nil {
		return fmt.Errorf("eager load %s: %w", rel.Name, err)
	}
	decodeEntityReadColumns(target, gatherLoadedRows(result, rel.Name))
	return nil
}

func resolveEagerTarget(registry entity.Registry, ent *entity.Entity, rel entity.Relation) (*entity.Entity, string, error) {
	var target *entity.Entity
	if registry != nil {
		t, err := entity.ResolveTarget(registry, ent, rel.Entity)
		if err != nil {
			return nil, "", fmt.Errorf("eager load %s: cannot resolve relation target %q: %w", rel.Name, rel.Entity, err)
		}
		if t == nil {
			return nil, "", fmt.Errorf("eager load %s: relation target %q resolved to no entity", rel.Name, rel.Entity)
		}
		target = t
	}
	relTable := resolvedTable(target, rel)
	safeRelEntity, err := query.SafeIdent(relTable)
	if err != nil {
		return nil, "", fmt.Errorf("eager load %s: invalid relation table %q: %w", rel.Name, relTable, err)
	}
	return target, safeRelEntity, nil
}

func dispatchEagerRelation(ctx context.Context, db DBExecutor, ent *entity.Entity, tableName string, keyCols []string, safeRelEntity string, safeFKs, targetKey []string, node *IncludeNode, ids []string, result map[string]map[string]any, registry entity.Registry) error {
	tr := newTargetRead(safeRelEntity, nil, node, hookScope{}, nil)
	switch node.Relation.Type {
	case entity.RelHasOne, entity.RelHasMany:
		tr.key = safeFKs
		return tr.loadHasMany(ctx, db, node.Relation, ids, result)
	case entity.RelManyToOne:
		tr.key = targetKey
		return tr.loadBelongsTo(ctx, db, tableName, keyCols, safeFKs, node.Relation, ids, result)
	case entity.RelManyToMany:
		pivot, err := entity.PivotEntity(registry, ent, node.Relation.Through)
		if err != nil {
			return err
		}
		node.Pivot = pivot
		node.PivotScopes = pivotScopes(ctx, pivot, registry)
		pivotKeys, err := validatePivotIdentifiers(node.Relation)
		if err != nil {
			return err
		}
		return loadManyToManyFiltered(ctx, db, safeRelEntity, targetKey[0], pivotKeys, node, hookScope{}, ids, result, tr.mtmSoftDelete(), tr.served, nil)
	}
	return nil
}

// attachChildRow puts a child row under its parent: HasOne replaces the
// slot, HasMany appends.
func attachChildRow(rel entity.Relation, parentID string, row map[string]any, result map[string]map[string]any) {
	existing, ok := result[parentID]
	if !ok {
		return
	}
	if rel.Type == entity.RelHasOne {
		existing[rel.Name] = row
		return
	}
	var slice []map[string]any
	if prev, ok := existing[rel.Name]; ok {
		slice = prev.([]map[string]any)
	}
	existing[rel.Name] = append(slice, row)
}

// eagerScopeFilters builds a relation target's owner and tenant predicates.
func eagerScopeFilters(ctx context.Context, target *entity.Entity) []filter.ParsedFilter {
	if target == nil {
		return nil
	}
	var out []filter.ParsedFilter
	if f, ok := eagerOwnerFilter(ctx, target); ok {
		out = append(out, f)
	}
	if f, ok := eagerTenantFilter(ctx, target); ok {
		out = append(out, f)
	}
	return out
}

func eagerScopePred(field, val string) filter.ParsedFilter {
	op := filter.OpEq
	if val == "" {
		op = readOpFailClosed
	}
	return filter.ParsedFilter{Field: field, Op: op, Value: val}
}

func eagerOwnerFilter(ctx context.Context, target *entity.Entity) (filter.ParsedFilter, bool) {
	ownerField := target.Config.Scope.OwnerField
	if ownerField == "" || owner.IsCrossOwner(ctx) || (&CrudHandler{Entity: target}).crossOwnerReadGranted(ctx) {
		return filter.ParsedFilter{}, false
	}
	val := ""
	if id, ok := owner.Get(ctx); ok && id != nil {
		val = fmt.Sprintf("%v", id)
	}
	return eagerScopePred(ownerField, val), true
}

func eagerTenantFilter(ctx context.Context, target *entity.Entity) (filter.ParsedFilter, bool) {
	if !target.Config.Scope.MultiTenant || tenant.IsCrossTenant(ctx) {
		return filter.ParsedFilter{}, false
	}
	return eagerScopePred(target.Config.TenantColumn(), tenant.GetTenantID(ctx)), true
}

// scopedTargetQuery builds a one-row target lookup: the caller's
// equality conditions and args first, then the target's owner, tenant
// and read scopes and its soft-delete guard.
func scopedTargetQuery(ctx context.Context, target *entity.Entity, table, selectExpr string, conds []string, args []any, reg entity.Registry) (string, []any) {
	clause, scopeArgs := filterClause(eagerScopeFilters(ctx, target), len(args)+1)
	readClause, readArgs := renderReadScope(readScopeFilters(ctx, target, reg), "", len(args)+1+len(scopeArgs))
	if readClause != "" {
		readClause = " AND " + readClause
	}
	q := fmt.Sprintf("SELECT %s FROM %s WHERE %s%s%s", selectExpr, query.QuoteKeyword(table), strings.Join(conds, " AND "), clause, readClause)
	if target.Config.Scope.SoftDelete {
		q += " AND deleted_at IS NULL"
	}
	return q, append(append(args, scopeArgs...), readArgs...)
}
