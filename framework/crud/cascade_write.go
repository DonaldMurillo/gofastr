package crud

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/query"
	"github.com/DonaldMurillo/gofastr/core/schema"
	fwdb "github.com/DonaldMurillo/gofastr/framework/db"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/event"
	"github.com/DonaldMurillo/gofastr/internal/casing"
)

// pivotLink is one many_to_many link; newPivotLink is its only
// constructor and gates each name through query.SafeIdent.
type pivotLink struct {
	through, localKey, fkTarget string
	parent, child               any
}

func newPivotLink(rel entity.Relation, parent, child any) (pivotLink, error) {
	through, err := query.SafeIdent(rel.Through)
	if err != nil {
		return pivotLink{}, fmt.Errorf("relation %q through table %q: %w", rel.Name, rel.Through, err)
	}
	localKey, err := query.SafeIdent(rel.LocalKey)
	if err != nil {
		return pivotLink{}, fmt.Errorf("relation %q local key %q: %w", rel.Name, rel.LocalKey, err)
	}
	fkTarget, err := query.SafeIdent(rel.ForeignKeyTarget)
	if err != nil {
		return pivotLink{}, fmt.Errorf("relation %q foreign key target %q: %w", rel.Name, rel.ForeignKeyTarget, err)
	}
	return pivotLink{through: through, localKey: localKey, fkTarget: fkTarget, parent: parent, child: child}, nil
}

// pivotLinked reports whether the link's pivot row exists under a
// registered pivot's tenant, owner and soft-delete scope.
func (ch *CrudHandler) pivotLinked(ctx context.Context, r *http.Request, pivotHandler *CrudHandler, l pivotLink) (bool, error) {
	cb := query.Count(l.through).
		Where(query.QuoteKeyword(l.localKey)+" = $1", l.parent).
		Where(query.QuoteKeyword(l.fkTarget)+" = $1", l.child)
	if pivotHandler != nil {
		pivotHandler.ApplyTenantScopeCount(cb, r)
		pivotHandler.ApplyOwnerScopeCount(cb, r)
		pivotHandler.ApplySoftDeleteFilterCount(cb, r)
	}
	q, args := cb.Build()
	var n int
	if err := ch.pool().QueryRowContext(ctx, q, args...).Scan(&n); err != nil {
		return false, err
	}
	return n > 0, nil
}

// writePivotLink writes one link unless the caller already holds it,
// through the pivot's own create when it is registered. A unique violation
// is accepted only when a recheck finds the link.
func (ch *CrudHandler) writePivotLink(ctx context.Context, r *http.Request, rel entity.Relation, pivot *entity.Entity, pivotHandler *CrudHandler, fieldPrefix string, l pivotLink) error {
	linked, err := ch.pivotLinked(ctx, r, pivotHandler, l)
	if err != nil {
		return fmt.Errorf("pivot check in %s: %w", rel.Through, err)
	}
	if linked {
		return nil
	}
	var created map[string]any
	insert := func(ctx context.Context) error {
		var err error
		created, err = ch.insertPivotLink(ctx, r, rel, pivot, pivotHandler, fieldPrefix, l)
		return err
	}
	if tx, ok := fwdb.TxFromContext(ctx); ok {
		err = fwdb.InSavepoint(ctx, tx, func(ctx context.Context, _ *sql.Tx) error { return insert(ctx) })
	} else {
		err = insert(ctx)
	}
	if err != nil {
		if !isUniqueViolation(err) {
			return err
		}
		if linked, cerr := ch.pivotLinked(ctx, r, pivotHandler, l); cerr != nil || !linked {
			return err
		}
		return nil
	}
	if created != nil {
		pivotHandler.emitCascade(ctx, event.EntityCreated, created)
	}
	return nil
}

// insertPivotLink runs the registered pivot's create, else a raw insert.
func (ch *CrudHandler) insertPivotLink(ctx context.Context, r *http.Request, rel entity.Relation, pivot *entity.Entity, pivotHandler *CrudHandler, fieldPrefix string, l pivotLink) (map[string]any, error) {
	if pivotHandler == nil {
		//gofastr:allow(emitident) each name went through query.SafeIdent in newPivotLink, the only constructor
		insQ := fmt.Sprintf("INSERT INTO %s (%s, %s) VALUES ($1, $2)", query.QuoteKeyword(l.through), query.QuoteKeyword(l.localKey), query.QuoteKeyword(l.fkTarget))
		if _, err := ch.pool().ExecContext(ctx, insQ, l.parent, l.child); err != nil {
			return nil, fmt.Errorf("pivot insert into %s: %w", rel.Through, err)
		}
		return nil, nil
	}
	lw := pivotHandler.linkWrite(map[string]any{rel.LocalKey: l.parent, rel.ForeignKeyTarget: l.child})
	if err := pivotHandler.checkBelongsToScope(ctx, r, lw); err != nil {
		return nil, wrapCascadeChildError(fieldPrefix, err)
	}
	if !pivotHandler.canCascadeWrite(ctx, r, opCreate, "") {
		return nil, fmt.Errorf("%w: permission denied to create %s", errNotFound, pivot.GetName())
	}
	res, err := pivotHandler.doCreate(ctx, r, maps.Clone(lw.body))
	if err != nil {
		return nil, wrapCascadeChildError(fieldPrefix, err)
	}
	return res, nil
}

func (ch *CrudHandler) childHandlerFor(target *entity.Entity) *CrudHandler {
	child := NewCrudHandler(target, ch.DB).WithJSONCase(ch.JSONCase)
	child.Registry = ch.Registry
	child.Storage = ch.Storage
	child.ImageDeriver = ch.ImageDeriver
	child.StripUploadMetadata = ch.StripUploadMetadata
	child.Events = ch.Events
	child.Outbox = ch.Outbox
	child.ChildHooks = ch.ChildHooks
	child.stmts = ch.stmts
	child.changes = ch.changes
	if ch.ChildHooks != nil {
		child.Hooks = ch.ChildHooks(target.GetName())
	}
	child.BasePath = ch.BasePath
	return child
}

// linkWrite is the pivot row a ManyToMany cascade inserts, by the field each column names, folded.
func (ch *CrudHandler) linkWrite(cols map[string]any) fkWrite {
	link := make(map[string]any, len(cols))
	for c, v := range cols {
		if i := slices.IndexFunc(ch.Entity.GetFields(), func(f schema.Field) bool { return strings.EqualFold(f.Name, c) }); i >= 0 {
			c = ch.Entity.GetFields()[i].Name
		}
		link[c] = v
	}
	return fkWrite{
		body: link,
		sets: func(f schema.Field) bool {
			_, ok := link[f.Name]
			return ok
		},
		holds: func(c string) (any, bool) {
			f := ch.fieldByName(c)
			return f.Default, f.AutoGenerate != schema.AutoIncrement
		},
	}
}

// coerceLinkPK binds a number as an Int key, refusing one that is no exact integer.
func coerceLinkPK(reg entity.Registry, target *entity.Entity, targetPK string, fieldPrefix string, val any) (any, error) {
	if target == nil || val == nil {
		return val, nil
	}
	isPKInt := false
	for _, f := range entity.ValueFields(reg, target) {
		if f.Name == targetPK && f.Type == schema.Int {
			isPKInt = true
			break
		}
	}
	if !isPKInt {
		return val, nil
	}

	switch val.(type) {
	case float64, float32, json.Number:
	default:
		return val, nil
	}
	c := intColumnValue(val)
	if c.converted {
		return c.value, nil
	}
	if c.refused.IsZero() {
		c.refused = schema.ReasonNotInteger
	}
	return nil, &ValidationError{fields: map[string][]schema.Violation{fieldPrefix: {{Reason: c.refused}}}}
}

// coercePKValue binds val as the type of ent's column colName.
func coercePKValue(reg entity.Registry, ent *entity.Entity, colName string, val any) any {
	if ent == nil || val == nil {
		return val
	}
	for _, f := range entity.ValueFields(reg, ent) {
		if f.Name == colName {
			if f.Type == schema.Int {
				if i, ok := coerceInt64(val); ok {
					return i
				}
			}
			return val
		}
	}
	return val
}

// childKey binds val as the target's key column; ok is false when no stored key can equal it.
func (ch *CrudHandler) childKey(target *entity.Entity, targetPK string, val any) (key any, ok bool) {
	key = coercePKValue(ch.Registry, target, targetPK, val)
	switch key.(type) {
	case map[string]any, []any:
		return nil, false
	case string, json.Number, float64, float32, bool:
		return key, !slices.ContainsFunc(entity.ValueFields(ch.Registry, target), func(f schema.Field) bool {
			return f.Name == targetPK && f.Type == schema.Int
		})
	}
	return key, true
}

func resolveTargetIdents(target *entity.Entity, targetPK string) (table, pkCol string, err error) {
	if targetPK == "" {
		targetPK = "id"
	}
	if table, err = query.SafeIdent(target.GetTable()); err != nil {
		return "", "", fmt.Errorf("target table %q: %w", target.GetTable(), err)
	}
	if pkCol, err = query.SafeIdent(targetPK); err != nil {
		return "", "", fmt.Errorf("target key %q: %w", targetPK, err)
	}
	return table, pkCol, nil
}

func (ch *CrudHandler) queryScopedTarget(ctx context.Context, target *entity.Entity, table, selectExpr string, conds []string, args []any) (any, error) {
	q, allArgs := scopedTargetQuery(ctx, target, table, selectExpr, conds, args, ch.Registry)
	var hit any
	err := ch.pool().QueryRowContext(ctx, q, allArgs...).Scan(&hit)
	return hit, err
}

func extractChildID(m map[string]any, pk string, conv func(string) string) (any, bool) {
	if v, ok := m[pk]; ok {
		return v, true
	}
	v, ok := m[conv(pk)]
	return v, ok
}

func hasNonEmptyID(m map[string]any, pk string, conv func(string) string) (string, bool) {
	v, ok := extractChildID(m, pk, conv)
	if !ok || v == nil {
		return "", false
	}
	s := fmt.Sprint(v)
	return s, s != ""
}

// checkChildOwnership refuses, with errNotFound, a child that is missing,
// belongs to another parent, or is hidden from the caller.
func (ch *CrudHandler) checkChildOwnership(ctx context.Context, r *http.Request, rel entity.Relation, target *entity.Entity, targetPK, fkCol string, childIDVal, parentID any) error {
	if serverWrites(ctx) || target == nil {
		return nil
	}
	table, pkCol, err := resolveTargetIdents(target, targetPK)
	if err != nil {
		return err
	}
	foreignCol, err := query.SafeIdent(fkCol)
	if err != nil {
		return fmt.Errorf("foreign key %q: %w", fkCol, err)
	}
	parentPK, err := ch.keyColumn()
	if err != nil {
		return err
	}
	coercedChildID, ok := ch.childKey(target, pkCol, childIDVal)
	if !ok {
		return fmt.Errorf("%w: child %s/%v names no row", errNotFound, target.GetName(), childIDVal)
	}
	conds := []string{query.QuoteKeyword(pkCol) + " = $1", query.QuoteKeyword(foreignCol) + " = $2"}
	args := []any{coercedChildID, coercePKValue(ch.Registry, ch.Entity, parentPK, parentID)}
	if _, err := ch.queryScopedTarget(ctx, target, table, "1", conds, args); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%w: child %s/%v does not belong to parent %v", errNotFound, target.GetName(), childIDVal, parentID)
		}
		return err
	}
	if ch.childScopeHidesKey(ctx, r, target, rel, []any{coercedChildID}, fmt.Sprint(childIDVal)) {
		return fmt.Errorf("%w: child %s/%v does not belong to parent %v", errNotFound, target.GetName(), childIDVal, parentID)
	}
	return nil
}

// findExistingHasOneChild returns the id of parentID's HasOne child the
// caller can read, or nil.
func (ch *CrudHandler) findExistingHasOneChild(ctx context.Context, r *http.Request, rel entity.Relation, target *entity.Entity, targetPK, fkCol string, parentID any) (any, error) {
	if target == nil {
		return nil, nil
	}
	table, pkCol, err := resolveTargetIdents(target, targetPK)
	if err != nil {
		return nil, err
	}
	foreignCol, err := query.SafeIdent(fkCol)
	if err != nil {
		return nil, fmt.Errorf("foreign key %q: %w", fkCol, err)
	}
	parentPK, err := ch.keyColumn()
	if err != nil {
		return nil, err
	}
	coercedParentID := coercePKValue(ch.Registry, ch.Entity, parentPK, parentID)
	existingID, err := ch.queryScopedTarget(ctx, target, table, query.QuoteKeyword(pkCol), []string{query.QuoteKeyword(foreignCol) + " = $1"}, []any{coercedParentID})
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if ch.childScopeHidesKey(ctx, r, target, rel, []any{existingID}, fmt.Sprint(existingID)) {
		return nil, nil
	}
	return existingID, nil
}

// checkTargetRowScope refuses, with errNotFound, a ManyToMany target the
// caller cannot read or reach through a relation.
func (ch *CrudHandler) checkTargetRowScope(ctx context.Context, r *http.Request, rel entity.Relation, target *entity.Entity, targetPK string, idVal any) error {
	if serverWrites(ctx) || target == nil {
		return nil
	}
	if (r == nil || !inProcess(r)) && !(&CrudHandler{Entity: target}).relationReachable(ctx, "read") {
		return fmt.Errorf("%w: target %s/%v is not readable by this caller", errNotFound, target.GetName(), idVal)
	}
	table, pkCol, err := resolveTargetIdents(target, targetPK)
	if err != nil {
		return err
	}
	coercedID, ok := ch.childKey(target, pkCol, idVal)
	if !ok {
		return fmt.Errorf("%w: target %s/%v names no row", errNotFound, target.GetName(), idVal)
	}
	qpk := query.QuoteKeyword(pkCol)
	if _, err := ch.queryScopedTarget(ctx, target, table, qpk, []string{qpk + " = $1"}, []any{coercedID}); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%w: target %s/%v is not readable by this caller", errNotFound, target.GetName(), idVal)
		}
		return fmt.Errorf("target %s/%v lookup: %w", target.GetName(), idVal, err)
	}
	if ch.childScopeHidesKey(ctx, r, target, rel, []any{coercedID}, fmt.Sprint(idVal)) {
		return fmt.Errorf("%w: target %s/%v is not readable by this caller", errNotFound, target.GetName(), idVal)
	}
	return nil
}

func prefixValidationErrors(prefix string, fields map[string][]schema.Violation) map[string][]schema.Violation {
	out := make(map[string][]schema.Violation, len(fields))
	for k, msgs := range fields {
		out[prefix+"."+k] = msgs
	}
	return out
}

func (ch *CrudHandler) findCascadeValue(body map[string]any, relation entity.Relation) (any, bool) {
	if !relation.CascadeWrite {
		return nil, false
	}
	relName := relation.Name
	conv := ch.convertKey(relName)
	for _, k := range []string{relName, conv, ch.wireKeyColumn(relName), casing.ToSnake(conv)} {
		if val, ok := body[k]; ok && val != nil {
			return val, true
		}
	}
	return nil, false
}

func (ch *CrudHandler) hasCascadeWrites(body map[string]any) bool {
	if ch.Entity == nil {
		return false
	}
	for _, rel := range ch.Entity.Config.Relations {
		if _, ok := ch.findCascadeValue(body, rel); ok {
			return true
		}
	}
	return false
}

// cascadeSetKeys names the foreign keys the belongs_to cascades in body
// will set.
func (ch *CrudHandler) cascadeSetKeys(body map[string]any) map[string]bool {
	if ch.Entity == nil {
		return nil
	}
	keys := map[string]bool{}
	for _, rel := range ch.Entity.Config.Relations {
		if rel.Type == entity.RelManyToOne {
			if v, ok := ch.findCascadeValue(body, rel); ok && v != nil {
				keys[oneFK(rel)] = true
			}
		}
	}
	return keys
}

// refuseCascadeUpsertKey refuses an upsert's belongs_to cascade that
// sets a column of the entity's key.
func (ch *CrudHandler) refuseCascadeUpsertKey(body map[string]any) error {
	if ch.Entity == nil {
		return nil
	}
	keys := ch.keyCols()
	fields := map[string][]schema.Violation{}
	for _, rel := range ch.Entity.Config.Relations {
		if rel.Type != entity.RelManyToOne {
			continue
		}
		if v, ok := ch.findCascadeValue(body, rel); !ok || v == nil {
			continue
		}
		for _, fk := range rel.ForeignKey {
			if slices.Contains(keys, fk) {
				fields[rel.Name] = []schema.Violation{{Reason: reasonCascadeUpsertKey, Params: map[string]any{"column": fk}}}
				break
			}
		}
	}
	if len(fields) > 0 {
		return &ValidationError{fields: fields}
	}
	return nil
}

// cascadeParentID is the written row's single key, else the body's.
func (ch *CrudHandler) cascadeParentID(result, body map[string]any) any {
	parentPK, err := ch.keyColumn()
	if err != nil {
		return nil
	}
	for _, m := range []map[string]any{result, body} {
		if v, ok := extractChildID(m, parentPK, ch.convertKey); ok && v != nil {
			return v
		}
	}
	return nil
}

// refuseHiddenCascade refuses a nested write through a relation the
// entity hides, unless ctx carries WithServerWrites.
func (ch *CrudHandler) refuseHiddenCascade(ctx context.Context, rel entity.Relation) error {
	if serverWrites(ctx) || !ch.Entity.HidesRelation(rel) {
		return nil
	}
	return &ValidationError{fields: map[string][]schema.Violation{rel.Name: {{Reason: reasonCascadeHidden}}}}
}

// refuseHiddenDependents runs refuseHiddenCascade over the dependent
// cascades in body, before any row is written.
func (ch *CrudHandler) refuseHiddenDependents(ctx context.Context, body map[string]any) error {
	for _, rel := range ch.Entity.Config.Relations {
		if rel.Type == entity.RelManyToOne {
			continue
		}
		if v, ok := ch.findCascadeValue(body, rel); !ok || v == nil {
			continue
		}
		if err := ch.refuseHiddenCascade(ctx, rel); err != nil {
			return err
		}
	}
	return nil
}

// childColumns keys a child's body by column as its parent's was, leaving m as it is.
func (ch *CrudHandler) childColumns(r *http.Request, field string, m map[string]any) (map[string]any, error) {
	if inProcess(r) {
		out := maps.Clone(m)
		if err := ch.bodyColumns(out); err != nil {
			return nil, fmt.Errorf("%s: %w", field, err)
		}
		return ch.dropBlankGeneratedKey(out), nil
	}
	seen := make(map[string]string, len(m))
	for _, k := range slices.Sorted(maps.Keys(m)) {
		col := ch.wireKeyColumn(k)
		if prev, dup := seen[col]; dup {
			return nil, &ValidationError{fields: map[string][]schema.Violation{field: {{
				Reason: reasonKeysFold, Params: map[string]any{"first": prev, "second": k, "column": col},
			}}}}
		}
		seen[col] = k
	}
	return ch.dropBlankGeneratedKey(ch.wholeKeys(ch.unconvertMapKeys(m))), nil
}

func (ch *CrudHandler) dropBlankGeneratedKey(body map[string]any) map[string]any {
	for _, col := range ch.keyCols() {
		if v := body[col]; (v == nil || v == "") && ch.fieldByName(col).AutoGenerate != schema.AutoNone {
			delete(body, col)
		}
	}
	return body
}

func (ch *CrudHandler) wholeKeys(body map[string]any) map[string]any {
	for _, col := range ch.keyCols() {
		if key, err := coerceLinkPK(ch.Registry, ch.Entity, col, col, body[col]); err == nil && key != nil {
			body[col] = key
		}
	}
	return body
}

// processBelongsToCascadeWrites writes BelongsTo children first and points the parent at them.
func (ch *CrudHandler) processBelongsToCascadeWrites(ctx context.Context, r *http.Request, body map[string]any, isUpdate bool) (map[string]any, error) {
	if ch.Entity == nil || len(ch.Entity.Config.Relations) == 0 {
		return nil, nil
	}
	if err := ch.refuseHiddenDependents(ctx, body); err != nil {
		return nil, err
	}
	attached := make(map[string]any)
	for _, rel := range ch.Entity.Config.Relations {
		if rel.Type != entity.RelManyToOne {
			continue
		}
		rawVal, ok := ch.findCascadeValue(body, rel)
		if !ok {
			continue
		}
		res, err := ch.processBelongsToRelation(ctx, r, rel, rawVal, body, isUpdate)
		if err != nil {
			return nil, err
		}
		attached[ch.convertKey(rel.Name)] = res
	}
	return attached, nil
}

func (ch *CrudHandler) processBelongsToRelation(ctx context.Context, r *http.Request, rel entity.Relation, rawVal any, body map[string]any, isUpdate bool) (map[string]any, error) {
	childMap, ok := rawVal.(map[string]any)
	if !ok {
		return nil, &ValidationError{fields: map[string][]schema.Violation{rel.Name: {{Reason: reasonNotObject}}}}
	}
	target, err := entity.ResolveTarget(ch.Registry, ch.Entity, rel.Entity)
	if err != nil {
		return nil, fmt.Errorf("relation %q target %q cannot be resolved: %w", rel.Name, rel.Entity, err)
	}
	if target == nil {
		return nil, fmt.Errorf("relation %q references unknown entity %q", rel.Name, rel.Entity)
	}
	if fk := oneFK(rel); !ch.declaresField(fk) || !ch.parentSetsKey(ctx, ch.fieldByName(fk), isUpdate) {
		return nil, &ValidationError{fields: map[string][]schema.Violation{rel.Name: {{Reason: reasonCascadeKeyFixed, Params: map[string]any{"column": fk}}}}}
	}
	if err := ch.refuseHiddenCascade(ctx, rel); err != nil {
		return nil, err
	}
	return ch.writeBelongsToChild(ctx, r, rel, target, childMap, body, isUpdate)
}

func (ch *CrudHandler) writeBelongsToChild(ctx context.Context, r *http.Request, rel entity.Relation, target *entity.Entity, childMap, body map[string]any, isUpdate bool) (map[string]any, error) {
	childHandler := ch.childHandlerFor(target)
	childMap, err := childHandler.childColumns(r, rel.Name, childMap)
	if err != nil {
		return nil, err
	}
	targetPK, err := target.KeyColumn()
	if err != nil {
		return nil, fmt.Errorf("cascade write for relation %q: %w", rel.Name, err)
	}
	var childResult map[string]any
	if childID, ok := hasNonEmptyID(childMap, targetPK, childHandler.convertKey); isUpdate && ok {
		childResult, err = cascadeChildUpdate(ctx, r, childHandler, target, rel.Name, childID, childMap)
	} else {
		childResult, err = cascadeChildCreateNoLinkCheck(ctx, r, childHandler, target, rel.Name, childMap)
	}
	if err != nil {
		return nil, err
	}
	childPKVal, _ := extractChildID(childResult, targetPK, childHandler.convertKey)
	body[oneFK(rel)] = childPKVal
	childResult, err = ch.cascadeReadBack(ctx, r, rel, childHandler, childResult)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", rel.Name, err)
	}
	return childResult, nil
}

func (ch *CrudHandler) declaresField(name string) bool {
	return slices.ContainsFunc(ch.Entity.GetFields(), func(f schema.Field) bool { return f.Name == name })
}

func (ch *CrudHandler) parentSetsKey(ctx context.Context, f schema.Field, isUpdate bool) bool {
	if isUpdate {
		return ch.updateSets(ctx, f, true)
	}
	return ch.createWrite(ctx, nil).sets(f)
}

// refuseUnwrittenLink refuses a has_one or has_many child create that
// would not store its link column; ch is the child's handler.
func (ch *CrudHandler) refuseUnwrittenLink(ctx context.Context, rel entity.Relation) error {
	fk := oneFK(rel)
	if ch.declaresField(fk) && ch.createWrite(ctx, nil).sets(ch.fieldByName(fk)) {
		return nil
	}
	return &ValidationError{fields: map[string][]schema.Violation{rel.Name: {{
		Reason: reasonCascadeKeyFixed, Params: map[string]any{"column": fk},
	}}}}
}

// wrapCascadeChildError reports a failed child write under its relation
// path ("notes", "notes.2"), prefixing field names rather than the message
// when it has them. A child hook's refusal stays one, with its status.
func wrapCascadeChildError(path string, err error) error {
	wrapped := fmt.Errorf("%s: %w", path, err)
	if he, ok := errors.AsType[*handler.Error](err); ok {
		if len(he.Violations) > 0 {
			prefixed := *he
			prefixed.Violations = prefixValidationErrors(path, he.Violations)
			wrapped = &prefixed
		}
	} else if ve, ok := errors.AsType[*ValidationError](err); ok {
		wrapped = &ValidationError{fields: prefixValidationErrors(path, ve.Fields())}
	}
	if IsHookRefusal(err) {
		return &beforeHookError{err: wrapped}
	}
	return wrapped
}

// cascadeChildUpdate guards the child row id with the cascade write
// permission, updates it, and emits EntityUpdated on success.
func cascadeChildUpdate(ctx context.Context, r *http.Request, childHandler *CrudHandler, target *entity.Entity, path, id string, childMap map[string]any) (map[string]any, error) {
	if !childHandler.canCascadeWrite(ctx, r, opUpdate, id) {
		return nil, fmt.Errorf("%w: permission denied to update %s", errNotFound, target.GetName())
	}
	res, err := childHandler.doUpdate(ctx, r, id, childMap)
	if err != nil {
		return nil, wrapCascadeChildError(path, err)
	}
	childHandler.emitCascade(ctx, event.EntityUpdated, res)
	return res, nil
}

func cascadeChildCreateNoLinkCheck(ctx context.Context, r *http.Request, childHandler *CrudHandler, target *entity.Entity, path string, childMap map[string]any) (map[string]any, error) {
	if !childHandler.canCascadeWrite(ctx, r, opCreate, "") {
		return nil, fmt.Errorf("%w: permission denied to create %s", errNotFound, target.GetName())
	}
	res, err := childHandler.doCreate(ctx, r, childMap)
	if err != nil {
		return nil, wrapCascadeChildError(path, err)
	}
	childHandler.emitCascade(ctx, event.EntityCreated, res)
	return res, nil
}

// cascadeChildCreate refuses an unwritten link, guards the create with the
// cascade write permission, creates the row, and emits EntityCreated.
func cascadeChildCreate(ctx context.Context, r *http.Request, childHandler *CrudHandler, rel entity.Relation, target *entity.Entity, path string, childMap map[string]any) (map[string]any, error) {
	if err := childHandler.refuseUnwrittenLink(ctx, rel); err != nil {
		return nil, err
	}
	return cascadeChildCreateNoLinkCheck(ctx, r, childHandler, target, path, childMap)
}

type cascadeTarget struct {
	rel          entity.Relation
	target       *entity.Entity
	childHandler *CrudHandler
	parentPK     string
	targetPK     string
	parentID     any
	isUpdate     bool
}

// processDependentCascadeWrites writes the HasOne, HasMany and
// ManyToMany children after the parent.
func (ch *CrudHandler) processDependentCascadeWrites(ctx context.Context, r *http.Request, parentID any, body map[string]any, isUpdate bool) (map[string]any, error) {
	if ch.Entity == nil {
		return nil, nil
	}
	attached := make(map[string]any)
	for _, rel := range ch.Entity.Config.Relations {
		if rel.Type == entity.RelManyToOne {
			continue
		}
		rawVal, ok := ch.findCascadeValue(body, rel)
		if !ok || rawVal == nil {
			continue
		}
		res, err := ch.processDependentRelation(ctx, r, rel, rawVal, parentID, isUpdate)
		if err != nil {
			return nil, err
		}
		attached[ch.convertKey(rel.Name)] = res
	}
	return attached, nil
}

func (ch *CrudHandler) processDependentRelation(ctx context.Context, r *http.Request, rel entity.Relation, rawVal, parentID any, isUpdate bool) (any, error) {
	if ch.Registry == nil {
		return nil, fmt.Errorf("cascade write for relation %q requires an entity registry", rel.Name)
	}
	target, err := entity.ResolveTarget(ch.Registry, ch.Entity, rel.Entity)
	if err != nil || target == nil {
		return nil, fmt.Errorf("relation %q references unknown entity %q", rel.Name, rel.Entity)
	}
	parentPK, err := ch.keyColumn()
	if err != nil {
		return nil, fmt.Errorf("cascade write for relation %q: %w", rel.Name, err)
	}
	targetPK, err := target.KeyColumn()
	if err != nil {
		return nil, fmt.Errorf("cascade write for relation %q: %w", rel.Name, err)
	}
	ct := cascadeTarget{rel: rel, target: target, childHandler: ch.childHandlerFor(target), parentPK: parentPK, targetPK: targetPK, parentID: parentID, isUpdate: isUpdate}
	switch rel.Type {
	case entity.RelHasOne:
		return ch.cascadeHasOne(ctx, r, ct, rawVal)
	case entity.RelHasMany:
		return ch.cascadeHasMany(ctx, r, ct, rawVal)
	case entity.RelManyToMany:
		return ch.cascadeManyToMany(ctx, r, ct, rawVal)
	}
	return nil, nil
}

func (ch *CrudHandler) cascadeHasOne(ctx context.Context, r *http.Request, ct cascadeTarget, rawVal any) (map[string]any, error) {
	childMap, ok := rawVal.(map[string]any)
	if !ok {
		return nil, &ValidationError{fields: map[string][]schema.Violation{ct.rel.Name: {{Reason: reasonNotObject}}}}
	}
	childMap, err := ct.childHandler.childColumns(r, ct.rel.Name, childMap)
	if err != nil {
		return nil, err
	}
	childMap[oneFK(ct.rel)] = ct.parentID
	childResult, err := ch.writeHasOneChild(ctx, r, ct, childMap)
	if err != nil {
		return nil, err
	}
	if childResult, err = ch.cascadeReadBack(ctx, r, ct.rel, ct.childHandler, childResult); err != nil {
		return nil, fmt.Errorf("%s: %w", ct.rel.Name, err)
	}
	return childResult, nil
}

func (ch *CrudHandler) writeHasOneChild(ctx context.Context, r *http.Request, ct cascadeTarget, childMap map[string]any) (map[string]any, error) {
	if !ct.isUpdate {
		return cascadeChildCreate(ctx, r, ct.childHandler, ct.rel, ct.target, ct.rel.Name, childMap)
	}
	if childID, ok := hasNonEmptyID(childMap, ct.targetPK, ct.childHandler.convertKey); ok {
		childIDVal, _ := extractChildID(childMap, ct.targetPK, ct.childHandler.convertKey)
		if err := ch.checkChildOwnership(ctx, r, ct.rel, ct.target, ct.targetPK, oneFK(ct.rel), childIDVal, ct.parentID); err != nil {
			return nil, err
		}
		return cascadeChildUpdate(ctx, r, ct.childHandler, ct.target, ct.rel.Name, childID, childMap)
	}
	existingID, err := ch.findExistingHasOneChild(ctx, r, ct.rel, ct.target, ct.targetPK, oneFK(ct.rel), ct.parentID)
	if err != nil {
		return nil, err
	}
	if existingID != nil {
		return cascadeChildUpdate(ctx, r, ct.childHandler, ct.target, ct.rel.Name, fmt.Sprint(existingID), childMap)
	}
	return cascadeChildCreate(ctx, r, ct.childHandler, ct.rel, ct.target, ct.rel.Name, childMap)
}

func (ch *CrudHandler) cascadeHasMany(ctx context.Context, r *http.Request, ct cascadeTarget, rawVal any) ([]map[string]any, error) {
	slice, ok := rawVal.([]any)
	if !ok {
		return nil, &ValidationError{fields: map[string][]schema.Violation{ct.rel.Name: {{Reason: reasonNotArray}}}}
	}
	childResults := make([]map[string]any, 0, len(slice))
	for idx, item := range slice {
		res, err := ch.cascadeHasManyItem(ctx, r, ct, fmt.Sprintf("%s.%d", ct.rel.Name, idx), item)
		if err != nil {
			return nil, err
		}
		childResults = append(childResults, res)
	}
	return childResults, nil
}

func (ch *CrudHandler) cascadeHasManyItem(ctx context.Context, r *http.Request, ct cascadeTarget, path string, item any) (map[string]any, error) {
	childMap, ok := item.(map[string]any)
	if !ok {
		return nil, &ValidationError{fields: map[string][]schema.Violation{path: {{Reason: reasonNotObject}}}}
	}
	childMap, err := ct.childHandler.childColumns(r, path, childMap)
	if err != nil {
		return nil, err
	}
	childMap[oneFK(ct.rel)] = ct.parentID
	var childResult map[string]any
	if childID, ok := hasNonEmptyID(childMap, ct.targetPK, ct.childHandler.convertKey); ct.isUpdate && ok {
		childIDVal, _ := extractChildID(childMap, ct.targetPK, ct.childHandler.convertKey)
		if err := ch.checkChildOwnership(ctx, r, ct.rel, ct.target, ct.targetPK, oneFK(ct.rel), childIDVal, ct.parentID); err != nil {
			return nil, err
		}
		childResult, err = cascadeChildUpdate(ctx, r, ct.childHandler, ct.target, path, childID, childMap)
	} else {
		childResult, err = cascadeChildCreate(ctx, r, ct.childHandler, ct.rel, ct.target, path, childMap)
	}
	if err != nil {
		return nil, err
	}
	if childResult, err = ch.cascadeReadBack(ctx, r, ct.rel, ct.childHandler, childResult); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return childResult, nil
}

func (ch *CrudHandler) cascadeManyToMany(ctx context.Context, r *http.Request, ct cascadeTarget, rawVal any) ([]map[string]any, error) {
	slice, ok := rawVal.([]any)
	if !ok {
		return nil, &ValidationError{fields: map[string][]schema.Violation{ct.rel.Name: {{Reason: reasonNotArray}}}}
	}
	if _, err := newPivotLink(ct.rel, nil, nil); err != nil {
		return nil, err
	}
	pivot, err := entity.PivotEntity(ch.Registry, ch.Entity, ct.rel.Through)
	if err != nil {
		return nil, fmt.Errorf("relation %q: %w", ct.rel.Name, err)
	}
	var pivotHandler *CrudHandler
	if pivot != nil {
		pivotHandler = ch.childHandlerFor(pivot)
	}
	childResults := make([]map[string]any, 0, len(slice))
	for idx, item := range slice {
		res, err := ch.cascadeManyToManyItem(ctx, r, ct, pivot, pivotHandler, fmt.Sprintf("%s.%d", ct.rel.Name, idx), item)
		if err != nil {
			return nil, err
		}
		childResults = append(childResults, res)
	}
	return childResults, nil
}

func (ch *CrudHandler) cascadeManyToManyItem(ctx context.Context, r *http.Request, ct cascadeTarget, pivot *entity.Entity, pivotHandler *CrudHandler, fieldPrefix string, item any) (map[string]any, error) {
	var (
		childID     any
		childResult map[string]any
		err         error
	)
	switch it := item.(type) {
	case map[string]any:
		childID, childResult, err = ch.cascadeManyToManyObject(ctx, r, ct, fieldPrefix, it)
	case string, int, int64, int32, uint, uint64, float64, json.Number:
		childID, childResult, err = ch.cascadeManyToManyScalar(ctx, r, ct, fieldPrefix, it)
	default:
		return nil, &ValidationError{fields: map[string][]schema.Violation{fieldPrefix: {{Reason: reasonNotObjectOrID}}}}
	}
	if err != nil {
		return nil, err
	}
	link, err := newPivotLink(ct.rel, coercePKValue(ch.Registry, ch.Entity, ct.parentPK, ct.parentID), coercePKValue(ch.Registry, ct.target, ct.targetPK, childID))
	if err != nil {
		return nil, err
	}
	if err := ch.writePivotLink(ctx, r, ct.rel, pivot, pivotHandler, fieldPrefix, link); err != nil {
		return nil, err
	}
	return childResult, nil
}

func (ch *CrudHandler) cascadeManyToManyScalar(ctx context.Context, r *http.Request, ct cascadeTarget, fieldPrefix string, it any) (any, map[string]any, error) {
	coerced, err := coerceLinkPK(ch.Registry, ct.target, ct.targetPK, fieldPrefix, it)
	if err != nil {
		return nil, nil, err
	}
	if err := ch.checkTargetRowScope(ctx, r, ct.rel, ct.target, ct.targetPK, coerced); err != nil {
		return nil, nil, fmt.Errorf("%s: %w", fieldPrefix, err)
	}
	return coerced, map[string]any{ct.childHandler.convertKey(ct.targetPK): coerced}, nil
}

func (ch *CrudHandler) cascadeManyToManyObject(ctx context.Context, r *http.Request, ct cascadeTarget, fieldPrefix string, it map[string]any) (any, map[string]any, error) {
	childMap, err := ct.childHandler.childColumns(r, fieldPrefix, it)
	if err != nil {
		return nil, nil, err
	}
	if idVal, hasID := extractChildID(childMap, ct.targetPK, ct.childHandler.convertKey); hasID {
		return ch.cascadeManyToManyExisting(ctx, r, ct, fieldPrefix, idVal, childMap)
	}
	childResult, err := cascadeChildCreateNoLinkCheck(ctx, r, ct.childHandler, ct.target, fieldPrefix, childMap)
	if err != nil {
		return nil, nil, err
	}
	childID, _ := extractChildID(childResult, ct.targetPK, ct.childHandler.convertKey)
	if childResult, err = ch.cascadeReadBack(ctx, r, ct.rel, ct.childHandler, childResult); err != nil {
		return nil, nil, fmt.Errorf("%s: %w", fieldPrefix, err)
	}
	return childID, childResult, nil
}

func (ch *CrudHandler) cascadeManyToManyExisting(ctx context.Context, r *http.Request, ct cascadeTarget, fieldPrefix string, idVal any, childMap map[string]any) (any, map[string]any, error) {
	childID, err := coerceLinkPK(ch.Registry, ct.target, ct.targetPK, fieldPrefix, idVal)
	if err != nil {
		return nil, nil, err
	}
	if err := ch.checkTargetRowScope(ctx, r, ct.rel, ct.target, ct.targetPK, childID); err != nil {
		return nil, nil, fmt.Errorf("%s: %w", fieldPrefix, err)
	}
	if len(childMap) == 1 {
		return childID, map[string]any{ct.childHandler.convertKey(ct.targetPK): childID}, nil
	}
	childResult, err := cascadeChildUpdate(ctx, r, ct.childHandler, ct.target, fieldPrefix, fmt.Sprint(childID), childMap)
	if err != nil {
		return nil, nil, err
	}
	if childResult, err = ch.cascadeReadBack(ctx, r, ct.rel, ct.childHandler, childResult); err != nil {
		return nil, nil, fmt.Errorf("%s: %w", fieldPrefix, err)
	}
	return childID, childResult, nil
}
