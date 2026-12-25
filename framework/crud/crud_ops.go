package crud

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/core/query"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/event"
	"github.com/DonaldMurillo/gofastr/framework/hook"
	"github.com/DonaldMurillo/gofastr/framework/owner"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
)

// doCreate writes one record on a tx-bound handler; body is keyed by
// column and is modified in place.
func (ch *CrudHandler) doCreate(ctx context.Context, r *http.Request, body map[string]any) (map[string]any, error) {
	if body == nil {
		body = map[string]any{}
	}
	ctx, err := ch.fillCreate(ctx, body)
	if err != nil {
		return nil, err
	}
	if ch.Hooks != nil {
		ch.coerceBeforeHooks(ch.entitySchema(), body, false)
		if err := runHooks(ch.Hooks, ctx, hook.BeforeCreate, body); err != nil {
			return nil, &beforeHookError{err: err}
		}
	}
	belongsToResults, err := ch.processBelongsToCascadeWrites(ctx, r, body, false)
	if err != nil {
		return nil, err
	}
	if err := ch.checkCreate(ctx, r, body); err != nil {
		return nil, err
	}
	result, err := ch.insertRow(ctx, body)
	if err != nil {
		return nil, err
	}
	depResults, err := ch.processDependentCascadeWrites(ctx, r, ch.cascadeParentID(result, body), body, false)
	if err != nil {
		return nil, err
	}
	maps.Copy(result, belongsToResults)
	maps.Copy(result, depResults)
	if err := ch.finishRowWrite(ctx, hook.AfterCreate, "after-create hook", event.EntityCreated, result); err != nil {
		return nil, err
	}
	return result, nil
}

func (ch *CrudHandler) finishRowWrite(ctx context.Context, afterHook hook.HookType, hookLabel, eventType string, result map[string]any) error {
	if ch.Hooks != nil {
		if err := ch.afterRow(ctx, afterHook, result); err != nil {
			return fmt.Errorf("%s: %w", hookLabel, err)
		}
	}
	if err := ch.StageEvent(ctx, eventType, result); err != nil {
		return fmt.Errorf("stage event: %w", err)
	}
	return nil
}

func (ch *CrudHandler) finishDeleteWrite(ctx context.Context, id string) error {
	if ch.Hooks != nil {
		if err := runHooks(ch.Hooks, ctx, hook.AfterDelete, id); err != nil {
			return fmt.Errorf("after-delete hook: %w", err)
		}
	}
	if err := ch.StageEvent(ctx, event.EntityDeleted, ch.keyPayload(id)); err != nil {
		return fmt.Errorf("stage event: %w", err)
	}
	return nil
}

func (ch *CrudHandler) validateBodyValues(ctx context.Context, s schema.Schema, body map[string]any, validate func(schema.Schema, map[string]any) schema.ValidationResult) error {
	if err := ch.coerceNumberColumnValues(body); err != nil {
		return err
	}
	if vr := validate(s, body); !vr.Valid {
		return &ValidationError{fields: vr.Errors}
	}
	return ch.refuseInexactDecimals(ctx, body)
}

func (ch *CrudHandler) requireWriteOwner(ctx context.Context) error {
	if ch.Entity != nil && ch.Entity.Config.Scope.OwnerField != "" && !serverWrites(ctx) {
		return ch.requireOwnerContext(ctx)
	}
	return nil
}

func (ch *CrudHandler) fillCreate(ctx context.Context, body map[string]any) (context.Context, error) {
	if err := ch.requireWriteOwner(ctx); err != nil {
		return nil, err
	}
	if err := ch.checkMediaProvenance(ctx, body, nil); err != nil {
		return nil, err
	}
	ch.InjectTenant(body, ctx)
	ch.InjectOwner(body, ctx)
	ctx, given := takeGivenKey(ctx)
	for _, f := range ch.Entity.GetFields() {
		if f.AutoGenerate == schema.AutoNone {
			continue
		}
		body[f.Name] = generateFieldValue(f.AutoGenerate)
		if part, ok := given[f.Name]; ok {
			body[f.Name] = part
		}
	}
	return ctx, nil
}

func (ch *CrudHandler) checkCreate(ctx context.Context, r *http.Request, body map[string]any) error {
	if err := ch.validateMediaURLs(body); err != nil {
		return err
	}
	dropEmptyFormValues(ch.entitySchema(), body, false)
	if err := ch.validateBodyValues(ctx, ch.entitySchema(), body, schema.ValidateAll); err != nil {
		return err
	}
	if err := ch.refuseBlankKeyParts(body); err != nil {
		return err
	}
	if err := ch.checkBelongsToScope(ctx, r, ch.createWrite(ctx, body)); err != nil {
		return err
	}
	return ch.checkStateCreate(ctx, body)
}

func (ch *CrudHandler) isScopeColumn(name string) bool {
	if ownerField := ch.Entity.Config.Scope.OwnerField; ownerField != "" && name == ownerField {
		return true
	}
	return ch.Entity.Config.Scope.MultiTenant && name == ch.Entity.Config.TenantColumn()
}

func (ch *CrudHandler) createFieldWritable(ctx context.Context, f schema.Field) bool {
	scope := ch.Entity.Config.Scope
	switch {
	case f.AutoGenerate == schema.AutoIncrement:
		return false
	case f.AutoGenerate != schema.AutoNone:
		return true
	case scope.MultiTenant && f.Name == ch.Entity.Config.TenantColumn():
		return false
	case (f.ReadOnly || f.Hidden) && f.Name != scope.OwnerField:
		return serverWrites(ctx) || ch.stateOverrideColumn(ctx, f.Name)
	}
	return true
}

func (ch *CrudHandler) createValue(ctx context.Context, f schema.Field, body map[string]any) (any, bool) {
	if !ch.createFieldWritable(ctx, f) {
		if (f.ReadOnly || f.Hidden) && f.AutoGenerate == schema.AutoNone &&
			!(ch.Entity.Config.Scope.MultiTenant && f.Name == ch.Entity.Config.TenantColumn()) {
			return f.Default, ch.writesStateDefault(f)
		}
		return nil, false
	}
	if f.AutoGenerate != schema.AutoNone {
		return body[f.Name], true
	}
	if val, ok := body[f.Name]; ok {
		return val, true
	}
	return f.Default, f.Default != nil
}

func (ch *CrudHandler) insertRow(ctx context.Context, body map[string]any) (map[string]any, error) {
	var cols []string
	var vals []any
	for _, f := range ch.Entity.GetFields() {
		if val, ok := ch.createValue(ctx, f, body); ok {
			cols = append(cols, f.Name)
			vals = append(vals, ch.bindJSONValue(f.Name, val))
		}
	}
	if ch.Entity.Config.Scope.MultiTenant {
		tenantID := tenant.GetTenantID(ctx)
		if tenantID == "" {
			return nil, &tenantMissingError{}
		}
		cols = append(cols, ch.Entity.Config.TenantColumn())
		vals = append(vals, tenantID)
	}

	visFields := ch.visibleFields()
	sqlStr, args := query.Insert(ch.Entity.GetTable()).
		Columns(cols...).
		Values(vals...).
		Returning(visFields...).
		Build()
	result, err := ch.scanOne(ch.conn(ctx).QueryRowContext(ctx, sqlStr, args...), visFields)
	if err != nil {
		return nil, fmt.Errorf("insert: %w", err)
	}
	if err := ch.refuseNullKey(result); err != nil {
		return nil, err
	}
	if id, ok := ch.rowID(result); ok {
		if err := ch.stampRow(ctx, id); err != nil {
			return nil, err
		}
	}
	return result, nil
}

// doUpdate patches record id on a tx-bound handler.
func (ch *CrudHandler) doUpdate(ctx context.Context, r *http.Request, id string, body map[string]any) (map[string]any, error) {
	if body == nil {
		body = map[string]any{}
	}
	idKey, _ := ch.idVals(id)
	ctx, err := ch.prepareUpdate(ctx, r, id, idKey, body)
	if err != nil {
		return nil, err
	}
	belongsToResults, err := ch.processBelongsToCascadeWrites(ctx, r, body, true)
	if err != nil {
		return nil, err
	}
	ctx, err = ch.validateUpdate(ctx, r, id, body)
	if err != nil {
		return nil, err
	}
	result, err := ch.applyUpdate(ctx, r, id, idKey, body)
	if err != nil {
		return nil, err
	}
	depResults, err := ch.processDependentCascadeWrites(ctx, r, id, body, true)
	if err != nil {
		return nil, err
	}
	maps.Copy(result, belongsToResults)
	maps.Copy(result, depResults)
	if err := ch.finishRowWrite(ctx, hook.AfterUpdate, "after-update hook", event.EntityUpdated, result); err != nil {
		return nil, err
	}
	return result, nil
}

func (ch *CrudHandler) prepareUpdate(ctx context.Context, r *http.Request, id string, idKey []any, body map[string]any) (context.Context, error) {
	if err := ch.requireWriteOwner(ctx); err != nil {
		return ctx, err
	}
	if err := ch.refuseHiddenTarget(ctx, r, id, targetLive, hook.BeforeUpdate); err != nil {
		return ctx, err
	}
	if err := ch.checkMediaProvenance(ctx, body, ch.currentMediaKeys(ctx, r, id, idKey)); err != nil {
		return ctx, err
	}
	pre, err := ch.selectPreImage(ctx, r, id)
	if err != nil {
		pre = nil
	}
	if pre != nil {
		ctx = WithAuditPreImage(ctx, pre)
	}
	if err := ch.dropMaskedEchoes(ctx, r, id, body, pre); err != nil {
		return ctx, err
	}
	if ch.Entity != nil {
		ctx = withRecordWrite(ctx, ch.Entity.GetName(), id)
	}
	if ch.Hooks != nil {
		ch.coerceBeforeHooks(ch.entitySchema(), body, true)
		if err := runHooks(ch.Hooks, ctx, hook.BeforeUpdate, body); err != nil {
			return ctx, &beforeHookError{err: err}
		}
	}
	return ctx, nil
}

func (ch *CrudHandler) validateUpdate(ctx context.Context, r *http.Request, id string, body map[string]any) (context.Context, error) {
	if err := ch.validateMediaURLs(body); err != nil {
		return ctx, err
	}
	dropEmptyFormValues(ch.entitySchema(), body, true)
	if err := ch.validateBodyValues(ctx, ch.entitySchema(), body, schema.ValidatePartial); err != nil {
		return ctx, err
	}
	ctx, err := ch.checkStateUpdate(ctx, r, id, body)
	if err != nil {
		return ctx, err
	}
	w, err := ch.updateWrite(ctx, r, id, body)
	if err != nil {
		return ctx, err
	}
	if err := ch.checkBelongsToScope(ctx, r, w); err != nil {
		return ctx, err
	}
	return ctx, nil
}

func (ch *CrudHandler) applyUpdateSets(ub *query.UpdateBuilder, body map[string]any, allowed func(schema.Field) bool) bool {
	anySet := false
	for _, f := range ch.Entity.GetFields() {
		if !allowed(f) {
			continue
		}
		if val, ok := body[f.Name]; ok {
			ub.Set(f.Name, ch.bindJSONValue(f.Name, val))
			anySet = true
		}
	}
	return anySet
}

func (ch *CrudHandler) applyUpdate(ctx context.Context, r *http.Request, id string, idKey []any, body map[string]any) (map[string]any, error) {
	clearedDerived, imageSources, err := ch.resetImageDerived(ctx, r, idKey, body, func(field schema.Field) bool {
		return ch.updateSets(ctx, field, true)
	})
	if err != nil {
		return nil, err
	}
	if err := ch.stampRow(ctx, id); err != nil {
		return nil, err
	}
	objs, err := ch.objectsBefore(ctx, r, id, idKey, body, false)
	if err != nil {
		return nil, err
	}
	ub := query.Update(ch.Entity.GetTable())
	anySet := ch.applyUpdateSets(ub, body, func(f schema.Field) bool {
		return ch.updateSets(ctx, f, true) || clearedDerived[f.Name]
	})
	if !anySet {
		return ch.selectCascadeOnlyTarget(ctx, r, id, body)
	}
	return ch.execUpdateRow(ctx, r, id, idKey, ub, imageSources, objs)
}

func (ch *CrudHandler) selectCascadeOnlyTarget(ctx context.Context, r *http.Request, id string, body map[string]any) (map[string]any, error) {
	if !ch.hasCascadeWrites(body) {
		return nil, errNoFieldsToUpdate
	}
	result, err := ch.selectWriteTarget(ctx, r, id)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && result == nil) {
		return nil, errNotFound
	}
	return result, err
}

func (ch *CrudHandler) execUpdateRow(ctx context.Context, r *http.Request, id string, idKey []any, ub *query.UpdateBuilder, imageSources []imageSource, objs []storedObject) (map[string]any, error) {
	if col := autoUpdatedAtColumn(ch.Entity); col != "" {
		ub.Set(col, generateFieldValue(schema.AutoTimestamp))
	}
	kc, ka := ch.keyWhere(id)
	ub.Where(kc, ka...)
	for _, source := range imageSources {
		column := query.QuoteKeyword(source.column)
		if source.value == nil {
			ub.Where(column + " IS NULL")
		} else {
			ub.Where(column+" = $1", source.value)
		}
	}
	applyLiveWriteScopes(ch, ub, r)
	visFields := ch.visibleFields()
	ub.Returning(ch.keyedCols(visFields)...)
	sqlStr, args := ub.Build()
	result, err := ch.writeOwn(ctx, id, visFields, sqlStr, args)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) || errors.Is(err, errNotFound) {
			return nil, errNotFound
		}
		return nil, fmt.Errorf("update: %w", err)
	}
	if err := ch.releaseObjects(ctx, r, id, idKey, objs, false); err != nil {
		return nil, fmt.Errorf("update: %w", err)
	}
	return result, nil
}

// checkBelongsToScope refuses a write whose BelongsTo foreign key names
// a row the caller cannot read, with errNotFound.
func (ch *CrudHandler) checkBelongsToScope(ctx context.Context, r *http.Request, w fkWrite) error {
	if err := ch.checkForeignKeyTuples(w); err != nil {
		return err
	}
	if serverWrites(ctx) {
		return nil
	}
	rels := ch.referenceRelations()
	if len(rels) == 0 || ch.Registry == nil {
		return nil
	}
	var registered map[string]*entity.Entity
	for _, rel := range rels {
		if err := ch.checkBelongsToRelation(ctx, r, w, rel, &registered); err != nil {
			return err
		}
	}
	return nil
}

func (ch *CrudHandler) checkBelongsToRelation(ctx context.Context, r *http.Request, w fkWrite, rel entity.Relation, registered *map[string]*entity.Entity) error {
	raws, named := w.tuple(ch, rel)
	if !named || slices.Contains(raws, nil) || (w.kept != nil && w.kept(rel, raws)) {
		return nil
	}
	parts := make([]string, len(raws))
	for i, v := range raws {
		parts[i] = fmt.Sprint(v)
	}
	fk := entity.JoinKey(parts)
	if *registered == nil {
		*registered = ch.Registry.All()
	}
	if _, known := (*registered)[rel.Entity]; !known {
		return nil
	}
	target, err := entity.ResolveTarget(ch.Registry, ch.Entity, rel.Entity)
	if err != nil {
		return fmt.Errorf("check belongs_to %q: cannot resolve target %q: %w", rel.Name, rel.Entity, err)
	}
	if target == nil {
		return fmt.Errorf("check belongs_to %q: unknown target entity %q", rel.Name, rel.Entity)
	}
	return ch.checkBelongsToTargetRow(ctx, r, rel, target, raws, fk)
}

func (ch *CrudHandler) checkBelongsToTargetRow(ctx context.Context, r *http.Request, rel entity.Relation, target *entity.Entity, raws []any, fk string) error {
	hasReadScope := len(readScopeFilters(ctx, target, ch.Registry)) > 0
	if target.Config.Scope.OwnerField == "" && !target.Config.Scope.MultiTenant && !target.Config.Scope.SoftDelete && !hasReadScope {
		return ch.belongsToHookScope(ctx, r, rel, target, raws, fk)
	}
	table, err := query.SafeIdent(target.GetTable())
	if err != nil {
		return fmt.Errorf("relation %q target table %q: %w", rel.Name, target.GetTable(), err)
	}
	if err := entity.CheckRelationKeys(ch.Entity, rel, target); err != nil {
		return fmt.Errorf("check belongs_to %q: %w", rel.Name, err)
	}
	targetKey := target.KeyColumns()
	keyCols, err := query.SafeColumns(targetKey, "column")
	if err != nil {
		return fmt.Errorf("relation %q target key: %w", rel.Name, err)
	}
	conds := make([]string, len(keyCols))
	allArgs := make([]any, len(keyCols))
	for i, c := range keyCols {
		conds[i] = fmt.Sprintf("%s = $%d", query.QuoteKeyword(c), i+1)
		allArgs[i] = coercePKValue(ch.Registry, target, targetKey[i], raws[i])
	}
	q, allArgs := scopedTargetQuery(ctx, target, table, query.QuoteKeyword(keyCols[0]), conds, allArgs, ch.Registry)
	var hit any
	if err := ch.conn(ctx).QueryRowContext(ctx, q, allArgs...).Scan(&hit); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%w: relation %q target %s/%s is not readable by this caller", errNotFound, rel.Name, rel.Entity, fk)
		}
		return fmt.Errorf("relation %q target lookup: %w", rel.Name, err)
	}
	return ch.belongsToHookScope(ctx, r, rel, target, raws, fk)
}

// belongsToHookScope refuses a reference onto a row the target's own
// Before hooks hide from this caller.
func (ch *CrudHandler) belongsToHookScope(ctx context.Context, r *http.Request, rel entity.Relation, target *entity.Entity, raws []any, fk string) error {
	vals := make([]any, len(raws))
	for i, c := range target.KeyColumns() {
		if i < len(raws) {
			vals[i] = coercePKValue(ch.Registry, target, c, raws[i])
		}
	}
	if ch.childScopeHidesKey(ctx, r, target, rel, vals, fk) {
		return fmt.Errorf("%w: relation %q target %s/%s is not readable by this caller", errNotFound, rel.Name, rel.Entity, fk)
	}
	return nil
}

// referenceRelations is the belongs-to relations plus each Many relation
// field, whose column holds one target id.
func (ch *CrudHandler) referenceRelations() []entity.Relation {
	var out []entity.Relation
	for _, rel := range ch.Entity.Config.Relations {
		if rel.Type == entity.RelManyToOne {
			out = append(out, rel)
		}
	}
	for _, f := range ch.Entity.Config.Fields {
		if f.Type == schema.Relation && f.Many && f.To != "" {
			out = append(out, entity.BelongsTo(f.Name, f.To, f.Name))
		}
	}
	return out
}

// updateSets reports whether an update writes f from the body.
func (ch *CrudHandler) updateSets(ctx context.Context, f schema.Field, overrides bool) bool {
	if ch.isKeyCol(f.Name) || f.AutoGenerate != schema.AutoNone || ch.isScopeColumn(f.Name) {
		return false
	}
	return !(f.ReadOnly || f.Hidden) || serverWrites(ctx) || (overrides && ch.stateOverrideColumn(ctx, f.Name))
}

// fkWrite is one write as the foreign-key checks read it: each reference
// as the row will hold it, not as the body spells it.
type fkWrite struct {
	body map[string]any
	sets func(f schema.Field) bool
	// holds is what a column the write does not take holds afterwards,
	// or false when the write cannot know.
	holds func(c string) (any, bool)
	// kept reports whether rel's tuple is the one the row holds now; nil
	// except on an update.
	kept func(rel entity.Relation, raws []any) bool
}

func (w fkWrite) takes(ch *CrudHandler, c string) bool {
	_, ok := w.body[c]
	return ok && w.sets(ch.fieldByName(c))
}

func (w fkWrite) tuple(ch *CrudHandler, rel entity.Relation) ([]any, bool) {
	fks := rel.ForeignKey
	if !slices.ContainsFunc(fks, func(c string) bool { return w.takes(ch, c) }) {
		return nil, false
	}
	vals := make([]any, len(fks))
	for i, c := range fks {
		if w.takes(ch, c) {
			vals[i] = w.body[c]
		} else {
			vals[i], _ = w.holds(c)
		}
	}
	return vals, true
}

func unknownHeld(string) (any, bool) { return nil, false }

// scopedHeld is fkWrite.holds for the upsert's conflict arm and the bulk
// update: the caller's tenant and owner columns, else unknown.
func (ch *CrudHandler) scopedHeld(ctx context.Context) func(string) (any, bool) {
	return func(c string) (any, bool) {
		if ch.Entity.Config.Scope.MultiTenant && c == ch.Entity.Config.TenantColumn() {
			if id := tenant.GetTenantID(ctx); id != "" {
				return id, true
			}
		}
		if of := ch.Entity.Config.Scope.OwnerField; of != "" && c == of && !owner.IsCrossOwner(ctx) {
			if id, ok := owner.Get(ctx); ok {
				return id, true
			}
		}
		return nil, false
	}
}

// createWrite reads a create as doCreate's column loop writes it.
func (ch *CrudHandler) createWrite(ctx context.Context, body map[string]any) fkWrite {
	return fkWrite{
		body: body,
		sets: func(f schema.Field) bool { return ch.createFieldWritable(ctx, f) },
		holds: func(c string) (any, bool) {
			if ch.Entity.Config.Scope.MultiTenant && c == ch.Entity.Config.TenantColumn() {
				return tenant.GetTenantID(ctx), true
			}
			f := ch.fieldByName(c)
			if f.AutoGenerate == schema.AutoIncrement {
				return nil, false
			}
			return f.Default, true
		},
	}
}

// updateWrite reads a PATCH as its SET writes it, with the stored values
// of the references the body names, read under the UPDATE's scopes.
func (ch *CrudHandler) updateWrite(ctx context.Context, r *http.Request, id string, body map[string]any) (fkWrite, error) {
	w := fkWrite{
		body:  body,
		sets:  func(f schema.Field) bool { return ch.updateSets(ctx, f, true) },
		holds: unknownHeld,
	}
	read := ch.namedRefColumns(w)
	if len(read) == 0 {
		return w, nil
	}
	stored, err := ch.selectStored(ctx, r, id, read)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && stored == nil) {
		return fkWrite{}, errNotFound
	}
	if err != nil {
		return fkWrite{}, err
	}
	w.holds = func(c string) (any, bool) {
		v, ok := stored[ch.convertKey(c)]
		return v, ok
	}
	w.kept = func(rel entity.Relation, raws []any) bool {
		return keptFKTuple(rel, raws, w.holds)
	}
	return w, nil
}

func (ch *CrudHandler) namedRefColumns(w fkWrite) []string {
	var read []string
	for _, rel := range ch.referenceRelations() {
		if _, named := w.tuple(ch, rel); !named {
			continue
		}
		for _, c := range rel.ForeignKey {
			if !slices.Contains(read, c) {
				read = append(read, c)
			}
		}
	}
	return read
}

func keptFKTuple(rel entity.Relation, raws []any, holds func(string) (any, bool)) bool {
	for i, c := range rel.ForeignKey {
		v, _ := holds(c)
		if v == nil || fmt.Sprint(v) != fmt.Sprint(raws[i]) {
			return false
		}
	}
	return true
}

// checkForeignKeyTuples refuses a write that sets part of a multi-column
// foreign key, or names one while a column it does not take is unknown.
func (ch *CrudHandler) checkForeignKeyTuples(w fkWrite) error {
	var fields map[string][]schema.Violation
	add := func(c string, v schema.Violation) {
		if fields == nil {
			fields = map[string][]schema.Violation{}
		}
		fields[c] = append(fields[c], v)
	}
	for _, rel := range ch.Entity.Config.Relations {
		if rel.Type == entity.RelManyToOne && len(rel.ForeignKey) >= 2 {
			ch.checkOneFKTuple(w, rel, add)
		}
	}
	if fields != nil {
		return &ValidationError{fields: fields}
	}
	return nil
}

func (ch *CrudHandler) checkOneFKTuple(w fkWrite, rel entity.Relation, add func(string, schema.Violation)) {
	fks := rel.ForeignKey
	settable, named, null, kept := ch.classifyFKTuple(w, fks)
	if named == 0 {
		return
	}
	if named != settable || (null != 0 && null != named) {
		v := schema.Violation{Reason: reasonPartialKey, Params: map[string]any{"relation": rel.Name, "columns": strings.Join(fks, ", ")}}
		for _, c := range fks {
			add(c, v)
		}
		return
	}
	if len(kept) == 0 {
		return
	}
	v := schema.Violation{Reason: reasonKeptKey, Params: map[string]any{"relation": rel.Name, "kept": strings.Join(kept, ", ")}}
	for _, c := range fks {
		if w.takes(ch, c) {
			add(c, v)
		}
	}
}

func (ch *CrudHandler) classifyFKTuple(w fkWrite, fks []string) (settable, named, null int, kept []string) {
	for _, c := range fks {
		switch {
		case w.takes(ch, c):
			named++
			settable++
			if w.body[c] == nil {
				null++
			}
		case w.sets(ch.fieldByName(c)):
			settable++
		default:
			if _, known := w.holds(c); !known {
				kept = append(kept, c)
			}
		}
	}
	return settable, named, null, kept
}

// readScopeHidesRow reports whether the caller's ReadScope hides the row
// a write produced, asking the database on the tx-bound handler.
func (ch *CrudHandler) readScopeHidesRow(ctx context.Context, row map[string]any) (bool, error) {
	if serverWrites(ctx) {
		return false, nil
	}
	preds := readScopeFilters(ctx, ch.Entity, ch.Registry)
	if len(preds) == 0 {
		return false, nil
	}
	vals, ok := ch.rowKeyVals(row)
	if !ok {
		return true, nil
	}
	kc, ka := ch.keyCond(vals)
	qb := query.Select(ch.keyCols()[0]).From(ch.Entity.GetTable()).Where(kc, ka...)
	applyReadScopeWhere(func(sql string, args ...any) { qb.Where(sql, args...) }, preds)
	sqlStr, args := qb.Build()
	var hit any
	if err := ch.conn(ctx).QueryRowContext(ctx, sqlStr, args...).Scan(&hit); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return true, nil
		}
		return false, fmt.Errorf("read-scope check: %w", err)
	}
	return false, nil
}

// getScopeHidesRow reports whether the BeforeGet chain would hide a row
// an HTTP write committed; run after commit, outside the transaction.
func (ch *CrudHandler) getScopeHidesRow(r *http.Request, row map[string]any) bool {
	if ch.Hooks == nil || len(ch.Hooks.HooksFor(hook.BeforeGet)) == 0 {
		return false
	}
	vals, ok := ch.rowKeyVals(row)
	if !ok {
		return true
	}
	id, _ := ch.rowID(row)
	return ch.hookScopeHidesKey(r.Context(), r, vals, id, false)
}

func (ch *CrudHandler) scopedReadBack(ctx context.Context, row map[string]any) (map[string]any, error) {
	hidden, err := ch.readScopeHidesRow(ctx, row)
	if err != nil {
		return nil, err
	}
	if hidden {
		return ch.identityOnly(row), nil
	}
	return row, nil
}

func autoUpdatedAtColumn(ent *entity.Entity) string {
	for _, f := range ent.GetFields() {
		if f.Name == "updated_at" && f.AutoGenerate == schema.AutoTimestamp {
			return f.Name
		}
	}
	return ""
}

// doDelete deletes, or soft-deletes, record id on a tx-bound handler.
func (ch *CrudHandler) doDelete(ctx context.Context, r *http.Request, id string) error {
	if err := ch.refuseHiddenTarget(ctx, r, id, targetLive, hook.BeforeDelete); err != nil {
		return err
	}
	if pre, err := ch.selectPreImage(ctx, r, id); err == nil && pre != nil {
		ctx = WithAuditPreImage(ctx, pre)
	}
	if ch.Hooks != nil {
		if err := runHooks(ch.Hooks, ctx, hook.BeforeDelete, id); err != nil {
			return &beforeHookError{err: err}
		}
	}
	if err := ch.stampRow(ctx, id); err != nil {
		return err
	}
	var affected int64
	var err error
	if ch.Entity.Config.Scope.SoftDelete {
		affected, err = ch.execSoftDelete(ctx, r, id)
	} else {
		affected, err = ch.execHardDelete(ctx, r, id)
	}
	if err != nil {
		return err
	}
	if affected == 0 {
		return errNotFound
	}
	return ch.finishDeleteWrite(ctx, id)
}

func (ch *CrudHandler) execSoftDelete(ctx context.Context, r *http.Request, id string) (int64, error) {
	kc, ka := ch.keyWhere(id)
	ub := query.Update(ch.Entity.GetTable()).Set("deleted_at", schema.FormatTimestamp(time.Now())).Where(kc, ka...)
	applyWriteScopes(ch, ub, r)
	ub.Where("deleted_at IS NULL")
	n, err := ch.execOwn(ctx, id, ub.Matching, func(returning []string) (string, []any) {
		return ub.Returning(returning...).Build()
	})
	if err != nil {
		return 0, fmt.Errorf("soft delete: %w", err)
	}
	return n, nil
}

func (ch *CrudHandler) execHardDelete(ctx context.Context, r *http.Request, id string) (int64, error) {
	kc, ka := ch.keyWhere(id)
	idKey, _ := ch.idVals(id)
	objs, err := ch.objectsBefore(ctx, r, id, idKey, nil, false)
	if err != nil {
		return 0, fmt.Errorf("delete: %w", err)
	}
	db := query.Delete(ch.Entity.GetTable()).Where(kc, ka...)
	applyWriteScopes(ch, db, r)
	n, err := ch.execOwn(ctx, id, db.Matching, func(returning []string) (string, []any) {
		return db.Returning(returning...).Build()
	})
	if err != nil {
		return 0, fmt.Errorf("delete: %w", err)
	}
	if n > 0 {
		if err := ch.releaseObjects(ctx, r, id, idKey, objs, true); err != nil {
			return 0, fmt.Errorf("delete: %w", err)
		}
	}
	return n, nil
}

// selectPreImage reads row id for the audit pre-image; callers ignore a
// failure.
func (ch *CrudHandler) selectPreImage(ctx context.Context, r *http.Request, id string) (map[string]any, error) {
	cols := ch.visibleFields()
	kc, ka := ch.keyWhere(id)
	qb := query.Select(ch.keyedCols(cols)...).From(ch.Entity.GetTable()).Where(kc, ka...)
	applyTenantScope(ch, qb, r)
	applyOwnerScope(ch, qb, r, true)
	ch.ApplySoftDeleteFilter(qb, r)
	sqlStr, args := qb.Build()
	if ch.onPostgres(ctx) {
		// FOR UPDATE holds the row from this read to the write.
		sqlStr += " FOR UPDATE"
	}
	return ch.scanOwn(ctx, id, cols, sqlStr, args)
}

// selectWriteTarget reads the row a cascade-only update writes into,
// under the scalar UPDATE's scope.
func (ch *CrudHandler) selectWriteTarget(ctx context.Context, r *http.Request, id string) (map[string]any, error) {
	return ch.selectStored(ctx, r, id, ch.visibleFields())
}

// selectStored reads cols of row id under the tenant and owner write
// scope, live rows only.
func (ch *CrudHandler) selectStored(ctx context.Context, r *http.Request, id string, cols []string) (map[string]any, error) {
	kc, ka := ch.keyWhere(id)
	qb := query.Select(ch.keyedCols(cols)...).From(ch.Entity.GetTable()).Where(kc, ka...)
	applyLiveWriteScopes(ch, qb, r)
	sqlStr, args := qb.Build()
	return ch.scanOwn(ctx, id, cols, sqlStr, args)
}

// dropEmptyFormValues reads a blank form value of a non-text field, or of an
// optional text field whose Min or Pattern refuses it, as not provided: removed
// on create, nil on update or when required, and left alone for a file on
// update. It returns the create-removed fields an update would have set to nil.
func dropEmptyFormValues(s schema.Schema, body map[string]any, update bool) (cleared []string) {
	for _, f := range s.Fields {
		if v, ok := body[f.Name]; !ok || v != "" || blankIsAValue(f) {
			continue
		}
		isFile := f.Type == schema.Image || f.Type == schema.File
		if !(isFile && update) && (f.Required || update) {
			body[f.Name] = nil
			continue
		}
		delete(body, f.Name)
		if !isFile {
			cleared = append(cleared, f.Name)
		}
	}
	return cleared
}

func blankIsAValue(f schema.Field) bool {
	if f.Type != schema.String && f.Type != schema.Text {
		return false
	}
	return f.Required || schema.Validate(f, "") == nil
}
