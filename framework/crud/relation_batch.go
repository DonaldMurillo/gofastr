package crud

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/core/query"
	"github.com/DonaldMurillo/gofastr/framework/entity"
)

// relationBatchSize binds each id twice and stays under SQLite's 999 limit.
const relationBatchSize = 400

// CountRelated counts, for each id, the rows of relation the caller may read,
// as GET /<target> would list them for opts.
func (r *Reader) CountRelated(relation string, ids []string, opts ListOptions) (map[string]int, error) {
	return r.countRelated("CountRelated", relation, ids, opts)
}

func zeroCounts(ids []string) (map[string]int, []string) {
	out := make(map[string]int, len(ids))
	var keys []string
	for _, id := range ids {
		if _, seen := out[id]; seen {
			continue
		}
		out[id] = 0
		if id != "" {
			keys = append(keys, id)
		}
	}
	return out, keys
}

type relatedRead struct {
	op            string
	rel           entity.Relation
	target, pivot *CrudHandler
	opts          ListOptions
}

func (r *Reader) countRelated(op, relation string, ids []string, opts ListOptions) (map[string]int, error) {
	ch, ctx := r.ch, r.ctx
	if err := r.listGate(op); err != nil {
		return nil, err
	}
	if len(opts.Fields) > 0 || len(opts.Sorts) > 0 || opts.Limit != 0 || opts.Offset != 0 ||
		len(opts.Includes) > 0 || len(opts.NestedFilters) > 0 || opts.Deleted {
		return nil, fmt.Errorf("%s: Fields, Sorts, Limit, Offset, Includes, NestedFilters and Deleted do not apply to a relation count", op)
	}
	rr, err := r.resolveRelated(op, relation, opts)
	if err != nil {
		return nil, err
	}
	out, keys := zeroCounts(ids)
	for chunk := range slices.Chunk(keys, relationBatchSize) {
		stmt, args, group, err := rr.countQuery(ctx, ch, chunk)
		if err != nil {
			return nil, err
		}
		if stmt == "" {
			continue
		}
		if err := scanRelatedCounts(ctx, ch, stmt, args, group, out); err != nil {
			return nil, fmt.Errorf("%s %s: %w", op, relation, err)
		}
	}
	return out, nil
}

func (r *Reader) resolveRelated(op, relation string, opts ListOptions) (*relatedRead, error) {
	ch, ctx := r.ch, r.ctx
	rel, ok := relationByName(ch.Entity, relation)
	if !ok {
		return nil, fmt.Errorf("%s: %s has no relation %q", op, ch.Entity.GetName(), relation)
	}
	if ch.Registry == nil {
		return nil, fmt.Errorf("%s: a registry is required to resolve relation %q", op, relation)
	}
	target, err := entity.ResolveTarget(ch.Registry, ch.Entity, rel.Entity)
	if err != nil || target == nil {
		return nil, fmt.Errorf("%s: relation %q: %w", op, relation, err)
	}
	tch, err := ch.relatedHandler(target)
	if err != nil {
		return nil, err
	}
	if !tch.relationReachable(ctx, "read") || tch.scopeGate(ctx, opRead, "") != nil {
		return nil, fmt.Errorf("%s: relation %q: %w", op, relation, ErrForbidden)
	}
	rr := &relatedRead{op: op, rel: rel, target: tch, opts: opts}
	if rel.Type != entity.RelManyToMany {
		return rr, nil
	}
	pivot, err := entity.PivotEntity(ch.Registry, ch.Entity, rel.Through)
	if err != nil {
		return nil, fmt.Errorf("%s: relation %q: %w", op, relation, err)
	}
	if pivot == nil {
		return rr, nil
	}
	if ch.checkPivotReadable(ctx, pivot) != nil {
		return nil, fmt.Errorf("%s: relation %q: %w", op, relation, ErrForbidden)
	}
	if rr.pivot, err = ch.relatedHandler(pivot); err != nil {
		return nil, err
	}
	return rr, nil
}

func (ch *CrudHandler) relatedHandler(ent *entity.Entity) (*CrudHandler, error) {
	h := ch.forEntity(ent)
	h.ChildHooks = ch.ChildHooks
	if ch.ChildHooks == nil {
		return h, nil
	}
	reg, err := ch.childHookRegistry(ent.GetName())
	if err != nil {
		return nil, err
	}
	h.Hooks = reg
	return h, nil
}

type relatedRows struct {
	inner *query.QueryBuilder
	group []string
	count string
}

func (rr *relatedRead) countQuery(ctx context.Context, parent *CrudHandler, ids []string) (stmt string, args []any, group []string, err error) {
	visibleParents, err := gatedKeys(ctx, parent, rr.op, ListOptions{}, parent.keyCols(), ids)
	if err != nil {
		return "", nil, nil, err
	}
	var rows *relatedRows
	switch rr.rel.Type {
	case entity.RelHasOne, entity.RelHasMany:
		rows, err = rr.childRows(ctx, parent, visibleParents, ids)
	case entity.RelManyToOne:
		rows, err = rr.referencedRows(ctx, parent, visibleParents, ids)
	case entity.RelManyToMany:
		rows, err = rr.linkedRows(ctx, parent, visibleParents, ids)
	default:
		err = fmt.Errorf("%s: relation %q has an unknown type %v", rr.op, rr.rel.Name, rr.rel.Type)
	}
	if err != nil || rows == nil {
		return "", nil, nil, err
	}
	sub, args := rows.inner.Build()
	quoted := strings.Join(query.QuoteKeywords(rows.group), ", ")
	stmt = "SELECT " + quoted + ", " + rows.count + " FROM (" + sub + ") AS rel_src GROUP BY " + quoted
	return stmt, args, rows.group, nil
}

func (rr *relatedRead) childRows(ctx context.Context, parent *CrudHandler, visibleParents gatedSQL, ids []string) (*relatedRows, error) {
	fks, err := relationFKs(rr.rel)
	if err != nil {
		return nil, err
	}
	if len(fks) != len(parent.keyCols()) {
		return nil, fmt.Errorf("%s: relation %q: %w", rr.op, rr.rel.Name, entity.ErrForeignKeyShape)
	}
	inner, err := rr.targetSelect(ctx, fks, rr.rel.Type == entity.RelHasOne)
	if err != nil || !restrictToKeys(inner, fks, ids) {
		return nil, err
	}
	inner.Where(keyList(fks)+" IN ("+visibleParents.sql+")", visibleParents.args...)
	return &relatedRows{inner: inner, group: fks, count: "COUNT(*)"}, nil
}

func (rr *relatedRead) referencedRows(ctx context.Context, parent *CrudHandler, visibleParents gatedSQL, ids []string) (*relatedRows, error) {
	fks, err := relationFKs(rr.rel)
	if err != nil {
		return nil, err
	}
	alias := referencingAlias(rr.target.Entity.GetTable())
	visibleTarget, err := rr.targetExists(ctx, alias, fks, true)
	if err != nil {
		return nil, err
	}
	parentKey := parent.keyCols()
	inner := query.Select(parentKey...).From(query.QuoteKeyword(parent.Entity.GetTable()) + " AS " + alias)
	if !restrictToKeys(inner, parentKey, ids) {
		return nil, nil
	}
	inner.Where(keyList(parentKey)+" IN ("+visibleParents.sql+")", visibleParents.args...)
	inner.Where(visibleTarget.sql, visibleTarget.args...)
	return &relatedRows{inner: inner, group: parentKey, count: "COUNT(*)"}, nil
}

func referencingAlias(target string) string {
	if strings.EqualFold(target[strings.LastIndex(target, ".")+1:], "gofastr_ref") {
		return "gofastr_ref2"
	}
	return "gofastr_ref"
}

func (rr *relatedRead) linkedRows(ctx context.Context, parent *CrudHandler, visibleParents gatedSQL, ids []string) (*relatedRows, error) {
	if len(parent.keyCols()) != 1 {
		return nil, fmt.Errorf("%s: relation %q: %w", rr.op, rr.rel.Name, entity.ErrCompositeKey)
	}
	pk, err := validatePivotIdentifiers(rr.rel)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", rr.op, err)
	}
	if strings.EqualFold(pk.through, rr.target.Entity.GetTable()) {
		return nil, fmt.Errorf("%s: relation %q joins through its own target table %q", rr.op, rr.rel.Name, pk.through)
	}
	visibleTarget, err := rr.targetExists(ctx, pk.through, []string{pk.foreignKeyTarget}, false)
	if err != nil {
		return nil, err
	}
	inner, err := rr.linkSelect(ctx, pk)
	local := []string{pk.localKey}
	if err != nil || !restrictToKeys(inner, local, ids) {
		return nil, err
	}
	inner.Where(keyList(local)+" IN ("+visibleParents.sql+")", visibleParents.args...)
	inner.Where(visibleTarget.sql, visibleTarget.args...)
	return &relatedRows{inner: inner, group: local,
		count: "COUNT(DISTINCT " + query.QuoteKeyword(pk.foreignKeyTarget) + ")"}, nil
}

func (rr *relatedRead) linkSelect(ctx context.Context, pk pivotIdentifiers) (*query.QueryBuilder, error) {
	cols := []string{pk.localKey, pk.foreignKeyTarget}
	if rr.pivot == nil {
		return query.Select(cols...).From(pk.through), nil
	}
	qb, _, err := rr.pivot.scopedSelect(ctx, rr.op, ListOptions{}, cols)
	return qb, err
}

type gatedSQL struct {
	sql  string
	args []any
}

func gatedKeys(ctx context.Context, h *CrudHandler, op string, opts ListOptions, key, ids []string) (gatedSQL, error) {
	qb, _, err := h.scopedSelect(ctx, op, opts, key)
	if err != nil {
		return gatedSQL{}, err
	}
	if !restrictToKeys(qb, key, ids) {
		qb.Where("1 = 0")
	}
	sql, args := qb.Build()
	return gatedSQL{sql: sql, args: args}, nil
}

func (rr *relatedRead) targetSelect(ctx context.Context, cols []string, toOne bool) (*query.QueryBuilder, error) {
	qb, req, err := rr.target.scopedSelect(ctx, rr.op, rr.opts, cols)
	if err != nil {
		return nil, err
	}
	if !toOne {
		return qb, nil
	}
	where, err := rr.target.runBeforeGet(ctx, req, "")
	if err != nil {
		return nil, err
	}
	for _, c := range where {
		qb.Where(c.SQL, c.Args...)
	}
	return qb, nil
}

func (rr *relatedRead) targetExists(ctx context.Context, outer string, fks []string, toOne bool) (gatedSQL, error) {
	targetKey := rr.target.keyCols()
	if len(fks) != len(targetKey) {
		return gatedSQL{}, fmt.Errorf("%s: relation %q: %w", rr.op, rr.rel.Name, entity.ErrForeignKeyShape)
	}
	qb, err := rr.targetSelect(ctx, targetKey, toOne)
	if err != nil {
		return gatedSQL{}, err
	}
	table := query.QuoteKeyword(rr.target.Entity.GetTable())
	for i, k := range targetKey {
		qb.Where(table + "." + query.QuoteKeyword(k) + " = " + query.QuoteKeyword(outer) + "." + query.QuoteKeyword(fks[i]))
	}
	sql, args := qb.Build()
	return gatedSQL{sql: "EXISTS (" + sql + ")", args: args}, nil
}

func restrictToKeys(qb *query.QueryBuilder, cols, ids []string) bool {
	where, args, ok, err := keyInClause(cols, ids, 1)
	if err != nil || !ok {
		return false
	}
	qb.Where(where, args...)
	return true
}

func keyList(cols []string) string {
	quoted := query.QuoteKeywords(cols)
	if len(quoted) == 1 {
		return quoted[0]
	}
	return "(" + strings.Join(quoted, ", ") + ")"
}

func scanRelatedCounts(ctx context.Context, ch *CrudHandler, stmt string, args []any, group []string, out map[string]int) error {
	rows, err := ch.conn(ctx).QueryContext(ctx, stmt, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	names, err := rows.Columns()
	if err != nil {
		return err
	}
	vals := make([]any, len(group))
	ptrs := make([]any, len(group)+1)
	for i := range vals {
		ptrs[i] = &vals[i]
	}
	var n int
	ptrs[len(group)] = &n
	for rows.Next() {
		if err := rows.Scan(ptrs...); err != nil {
			return err
		}
		if id, ok := scannedKey(names[:len(group)], vals, group); ok {
			out[id] += n
		}
	}
	return rows.Err()
}
