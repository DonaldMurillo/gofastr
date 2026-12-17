package crud

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/core/query"
	"github.com/DonaldMurillo/gofastr/framework/entity"
)

// relationBatchSize is how many parent ids one relation-count query binds.
// Each id binds twice (the relation's key and the parent's gate), so a chunk
// stays under SQLite's oldest 999-variable limit with room for scope args.
const relationBatchSize = 400

// CountRelated counts, for each id, the rows of relation the caller may
// read, as many as GET /<target> would list for opts. A parent the caller
// may not read counts zero. opts takes Filters, Where and Search over the
// target; Fields, Sorts, Limit, Offset, Includes, NestedFilters and Deleted
// are refused. Every id comes back, so the map has one entry per distinct
// id.
func (r *Reader) CountRelated(relation string, ids []string, opts ListOptions) (map[string]int, error) {
	return r.countRelated("CountRelated", relation, ids, opts)
}

// zeroCounts starts every requested id at zero and returns the distinct,
// non-empty ids worth a query.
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

// relatedRead is one relation count's resolved handlers: the target and,
// for a many_to_many with a registered join entity, the pivot.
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

// resolveRelated finds relation and refuses it when the caller may not read
// its target or its registered pivot.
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

// relatedHandler is a handler for ent carrying ent's own hooks, so its
// scopedSelect runs the BeforeList a GET of ent runs.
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

// relatedRows is one chunk's related keys before grouping: inner selects
// the group columns (and, for a many_to_many, the target key count reads).
type relatedRows struct {
	inner *query.QueryBuilder
	group []string
	count string
}

// countQuery is one chunk's grouped count: "SELECT <parent key>, COUNT FROM
// (<related keys>) GROUP BY <parent key>", where every table's gates render
// as its own key subquery. group names the parent-key columns scanned back;
// an empty stmt means the chunk names no usable key.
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

// childRows is a has_one or has_many chunk: the target's readable rows whose
// foreign key names a readable parent.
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

// referencedRows is a many_to_one chunk: the readable parents whose foreign
// key names a readable target.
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

// referencingAlias names the parent table in a many_to_one count onto
// target, so the target's EXISTS reaches the outer row even when the
// relation points at its own table. It is target's name made longer, so it
// never names the target, in any case.
func referencingAlias(target string) string {
	return strings.ReplaceAll(target, ".", "_") + "_ref"
}

// linkedRows is a many_to_many chunk: the readable link rows joining a
// readable parent to a readable target, counted once per target.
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

// linkSelect reads the pivot's two keys under its registered entity's list
// gates, or plain when the migrator made the table.
func (rr *relatedRead) linkSelect(ctx context.Context, pk pivotIdentifiers) (*query.QueryBuilder, error) {
	cols := []string{pk.localKey, pk.foreignKeyTarget}
	if rr.pivot == nil {
		return query.Select(cols...).From(pk.through), nil
	}
	qb, _, err := rr.pivot.scopedSelect(ctx, rr.op, ListOptions{}, cols)
	return qb, err
}

// gatedSQL is a built subquery and its args.
type gatedSQL struct {
	sql  string
	args []any
}

// gatedKeys is "SELECT key FROM <entity> WHERE <list gates> AND key IN ids".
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

// targetSelect is SELECT cols over the target's rows the caller may read
// under rr.opts: its list gates, plus BeforeGet for a to-one relation as
// ?include= runs it.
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

// targetExists is "EXISTS (SELECT key FROM <target> WHERE <gates> AND
// <target>.key = outer.fks)": the outer row's reference names a target row
// the caller may read. The probe runs per outer row on the target's key,
// where "fks IN (<every readable target>)" made SQLite seek the outer index
// once per readable target. The gates stay unqualified, so they bind to the
// target, the innermost table.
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

// restrictToKeys adds "cols IN (ids)" to qb; false when no id splits into
// len(cols) parts.
func restrictToKeys(qb *query.QueryBuilder, cols, ids []string) bool {
	where, args, ok, err := keyInClause(cols, ids, 1)
	if err != nil || !ok {
		return false
	}
	qb.Where(where, args...)
	return true
}

// keyList renders cols as "a" or "(a, b)".
func keyList(cols []string) string {
	quoted := query.QuoteKeywords(cols)
	if len(quoted) == 1 {
		return quoted[0]
	}
	return "(" + strings.Join(quoted, ", ") + ")"
}

// scanRelatedCounts adds each grouped row's count to out under its key.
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
