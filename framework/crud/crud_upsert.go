package crud

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/http"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/core/query"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/event"
	"github.com/DonaldMurillo/gofastr/framework/hook"
	"github.com/DonaldMurillo/gofastr/framework/owner"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
)

var errSoftDeletedResurrection = errors.New("upsert: target row is soft-deleted; restore explicitly before mutating")

var errUpsertForeignRow = errors.New("upsert: target row belongs to a different owner or tenant")

var errUpsertBeforeUpdate = errors.New("upsert: entities with BeforeUpdate hooks require CreateOne or UpdateOne")

type upsertRun struct {
	previous  map[string]any
	kept      map[string]any
	echoed    map[string]any
	readKey   string
	blanked   []string
	existed   bool
	wrote     bool
	eventType string
	belongsTo map[string]any
	objs      []storedObject
	result    map[string]any
	out       map[string]any
}

func (u *upsertRun) isKept(name string) bool {
	_, ok := u.kept[name]
	return ok
}

func (u *upsertRun) keepEchoes(ctx context.Context, ch *CrudHandler, body map[string]any) {
	for _, name := range ch.maskedEchoes(ctx, body, u.previous) {
		u.kept[name], u.echoed[name] = u.previous[ch.convertKey(name)], body[name]
		delete(body, name)
	}
}

// UpsertOne inserts body, or on a primary-key conflict updates the
// existing row with the columns body carries, and returns the resulting
// row. A conflict onto another owner's or tenant's row, a row the caller's
// BeforeGet hooks hide, or a soft-deleted row is refused. BeforeCreate
// hooks run for either arm; the After hooks and event follow a pre-read of
// the key (create when absent, update when present, none when nothing is
// written), so a competing writer between that read and the statement can
// change the arm. An entity with BeforeUpdate hooks is refused: use
// CreateOne or UpdateOne. A Default fills an omitted column on the insert
// arm only; a conflict that writes a column restamps updated_at. Nested
// writes run as CreateOne or UpdateOne would for the arm taken.
func (ch *CrudHandler) UpsertOne(ctx context.Context, body map[string]any) (map[string]any, error) {
	ctx = withEventStamps(ctx)
	body, err := ch.prepareUpsertInput(ctx, body)
	if err != nil {
		return nil, err
	}
	if body == nil {
		body = map[string]any{}
	}
	req := syntheticRequest(ctx, http.MethodPost, "/")
	u := &upsertRun{kept: map[string]any{}, echoed: map[string]any{}, eventType: event.EntityCreated}
	if err := ch.inTx(ctx, func(ctx context.Context, ch *CrudHandler) error {
		return ch.doUpsert(ctx, req, body, u)
	}); err != nil {
		return nil, err
	}
	if u.wrote {
		ch.EmitEvent(ctx, u.eventType, u.result)
	}
	return u.out, nil
}

func (ch *CrudHandler) prepareUpsertInput(ctx context.Context, body map[string]any) (map[string]any, error) {
	if ch.Hooks != nil && len(ch.Hooks.HooksFor(hook.BeforeUpdate)) > 0 {
		return nil, errUpsertBeforeUpdate
	}
	if err := ch.requireOwnerContext(ctx); err != nil {
		return nil, err
	}
	if ch.Entity.Config.Scope.MultiTenant && tenant.GetTenantID(ctx) == "" {
		return nil, &tenantMissingError{}
	}
	if err := ch.bodyColumns(body); err != nil {
		return nil, err
	}
	if body == nil {
		body = map[string]any{}
	}
	if of := ch.Entity.Config.Scope.OwnerField; of != "" {
		delete(body, of)
	}
	if ch.Entity.Config.Scope.MultiTenant {
		delete(body, ch.Entity.Config.TenantColumn())
	}
	return body, nil
}

func (ch *CrudHandler) doUpsert(ctx context.Context, req *http.Request, body map[string]any, u *upsertRun) error {
	if err := ch.upsertInitBody(ctx, req, body, u); err != nil {
		return err
	}
	if err := ch.upsertBeforeHooksAndValidate(ctx, body, u); err != nil {
		return err
	}
	if err := ch.upsertResolvePrevious(ctx, req, body, u); err != nil {
		return err
	}
	ctx, err := ch.upsertCascadeAndChecks(ctx, req, body, u)
	if err != nil {
		return err
	}
	res, dataSet, err := ch.upsertExecStatement(ctx, req, body, u)
	if err != nil {
		return err
	}
	u.wrote = !u.existed || dataSet > 0
	u.result = res
	return ch.upsertFinish(ctx, req, body, u)
}

func (ch *CrudHandler) upsertInitBody(ctx context.Context, req *http.Request, body map[string]any, u *upsertRun) error {
	if err := ch.checkMediaProvenance(ctx, body, ch.currentMediaKeys(ctx, req, "", ch.colKeyVals(body))); err != nil {
		return err
	}
	ch.InjectTenant(body, ctx)
	ch.InjectOwner(body, ctx)
	if err := ch.validateMediaURLs(body); err != nil {
		return err
	}
	for _, f := range ch.Entity.GetFields() {
		if f.AutoGenerate != schema.AutoNone {
			if _, present := body[f.Name]; !present {
				body[f.Name] = generateFieldValue(f.AutoGenerate)
			}
		}
	}
	if !ch.carriesMasked(body) {
		return nil
	}
	if err := ch.upsertPreflight(ctx, body); err != nil {
		return err
	}
	var err error
	if u.previous, err = ch.upsertExistingRow(ctx, body); err != nil {
		return err
	}
	if u.previous != nil && ch.upsertTargetHidden(ctx, req, body) {
		return errUpsertForeignRow
	}
	u.readKey = fmt.Sprint(ch.colKeyVals(body))
	u.keepEchoes(ctx, ch, body)
	return nil
}

func (ch *CrudHandler) upsertBeforeHooksAndValidate(ctx context.Context, body map[string]any, u *upsertRun) error {
	s := ch.entitySchema()
	keys := ch.keyCols()
	s.Fields = slices.DeleteFunc(slices.Clone(s.Fields), func(f schema.Field) bool {
		return slices.Contains(keys, f.Name)
	})
	if ch.Hooks != nil {
		u.blanked = ch.coerceBeforeHooks(s, body, false)
		if err := runHooks(ch.Hooks, ctx, hook.BeforeCreate, body); err != nil {
			return &beforeHookError{err: err}
		}
		u.blanked = slices.DeleteFunc(u.blanked, func(name string) bool {
			_, set := body[name]
			return set
		})
	}
	u.blanked = append(u.blanked, dropEmptyFormValues(s, body, false)...)
	if err := ch.coerceNumberColumnValues(body); err != nil {
		return err
	}
	if err := ch.refuseCascadeUpsertKey(body); err != nil {
		return err
	}
	setKeys := ch.cascadeSetKeys(body)
	if vr := schema.ValidateAll(optional(ch.entitySchema(), func(name string) bool { return setKeys[name] || u.isKept(name) }), body); !vr.Valid {
		return &ValidationError{fields: vr.Errors}
	}
	if err := ch.refuseInexactDecimals(ctx, body); err != nil {
		return err
	}
	return ch.refuseBlankKeyParts(body)
}

func (ch *CrudHandler) upsertResolvePrevious(ctx context.Context, req *http.Request, body map[string]any, u *upsertRun) error {
	if u.readKey == "" || u.readKey != fmt.Sprint(ch.colKeyVals(body)) {
		if err := ch.upsertReloadPrevious(ctx, req, body, u); err != nil {
			return err
		}
	}
	u.existed = u.previous != nil
	if u.existed && ch.upsertTargetHidden(ctx, req, body) {
		return errUpsertForeignRow
	}
	return nil
}

func (ch *CrudHandler) upsertReloadPrevious(ctx context.Context, req *http.Request, body map[string]any, u *upsertRun) error {
	if err := ch.upsertPreflight(ctx, body); err != nil {
		return err
	}
	var err error
	if u.previous, err = ch.upsertExistingRow(ctx, body); err != nil {
		return err
	}
	// A hook moved the key: judge the echoes against the row it names now.
	for name, sent := range u.echoed {
		if _, set := body[name]; !set {
			body[name] = sent
		}
	}
	clear(u.kept)
	clear(u.echoed)
	if u.previous != nil && !ch.upsertTargetHidden(ctx, req, body) {
		u.keepEchoes(ctx, ch, body)
	}
	return nil
}

func (ch *CrudHandler) upsertCascadeAndChecks(ctx context.Context, req *http.Request, body map[string]any, u *upsertRun) (context.Context, error) {
	var err error
	if u.objs, err = ch.objectsBefore(ctx, req, "", ch.colKeyVals(body), body, false); err != nil {
		return ctx, err
	}
	if u.existed {
		ctx = WithAuditPreImage(ctx, u.previous)
		u.eventType = event.EntityUpdated
		for _, name := range u.blanked {
			body[name] = nil
		}
	}
	if u.belongsTo, err = ch.processBelongsToCascadeWrites(ctx, req, body, u.existed); err != nil {
		return ctx, err
	}
	if err := ch.validateBodyValues(ctx, optional(ch.entitySchema(), u.isKept), body, schema.ValidateAll); err != nil {
		return ctx, err
	}
	if ctx, err = ch.checkStateUpsert(ctx, req, body); err != nil {
		return ctx, err
	}
	for _, w := range []fkWrite{
		ch.createWrite(ctx, body),
		{body: body, sets: func(f schema.Field) bool { return ch.upsertSets(ctx, f) }, holds: ch.scopedHeld(ctx)},
	} {
		if err := ch.checkBelongsToScope(ctx, req, w); err != nil {
			return ctx, err
		}
	}
	return ctx, nil
}

func (ch *CrudHandler) upsertExecStatement(ctx context.Context, req *http.Request, body map[string]any, u *upsertRun) (map[string]any, int, error) {
	clearedDerived, imageSources, err := ch.resetImageDerived(ctx, req, ch.colKeyVals(body), body, func(field schema.Field) bool {
		return !ch.isKeyCol(field.Name) && ch.upsertSets(ctx, field) && ch.upsertSetsGuarded(ctx, field.Name, true)
	})
	if err != nil {
		return nil, 0, err
	}
	cols, vals, sent, err := ch.upsertInsertCols(ctx, body, u.kept, clearedDerived)
	if err != nil {
		return nil, 0, err
	}
	setParts, dataSet := ch.upsertConflictSets(ctx, cols, sent)
	if col := autoUpdatedAtColumn(ch.Entity); col != "" && dataSet > 0 {
		vals = append(vals, ch.bindJSONValue(col, generateFieldValue(schema.AutoTimestamp)))
		setParts = append(setParts, fmt.Sprintf("%s = $%d", query.QuoteKeyword(col), len(vals)))
	}
	visFields := ch.visibleFields()
	stmt, vals := ch.buildUpsertSQL(cols, vals, setParts, imageSources, visFields)
	res, err := ch.scanOne(ch.conn(ctx).QueryRowContext(ctx, stmt, vals...), visFields)
	if errors.Is(err, sql.ErrNoRows) {
		res, err = ch.handleUpsertNoRows(ctx, req, body, setParts, imageSources, visFields)
	}
	if err != nil {
		return nil, 0, fmt.Errorf("upsert: %w", err)
	}
	if err := ch.refuseNullKey(res); err != nil {
		return nil, 0, err
	}
	return res, dataSet, nil
}

func (ch *CrudHandler) upsertInsertCols(ctx context.Context, body, kept map[string]any, clearedDerived map[string]bool) ([]string, []any, map[string]bool, error) {
	var cols []string
	var vals []any
	sent := map[string]bool{}
	for _, f := range ch.Entity.GetFields() {
		col, val, include, wasSent, err := ch.upsertFieldColumn(ctx, f, body, kept, clearedDerived)
		if err != nil {
			return nil, nil, nil, err
		}
		if wasSent {
			sent[f.Name] = true
		}
		if include {
			cols = append(cols, col)
			vals = append(vals, val)
		}
	}
	if ch.Entity.Config.Scope.MultiTenant {
		if tid := tenant.GetTenantID(ctx); tid != "" {
			cols = append(cols, ch.Entity.Config.TenantColumn())
			vals = append(vals, tid)
		}
	}
	return cols, vals, sent, nil
}

func (ch *CrudHandler) upsertFieldColumn(ctx context.Context, f schema.Field, body, kept map[string]any, clearedDerived map[string]bool) (string, any, bool, bool, error) {
	if f.AutoGenerate == schema.AutoIncrement {
		if !callerSuppliedIncrement(body[f.Name]) {
			return "", nil, false, false, nil
		}
		bind, err := incrementBindValue(body[f.Name])
		if err != nil {
			return "", nil, false, false, &ValidationError{fields: map[string][]schema.Violation{f.Name: {{Reason: reasonKeyNotExact}}}}
		}
		return f.Name, bind, true, false, nil
	}
	if f.AutoGenerate != schema.AutoNone {
		return f.Name, ch.bindJSONValue(f.Name, body[f.Name]), true, false, nil
	}
	if f.Name != ch.Entity.Config.Scope.OwnerField && !ch.upsertSets(ctx, f) && !clearedDerived[f.Name] {
		if ch.writesStateDefault(f) {
			return f.Name, ch.bindJSONValue(f.Name, f.Default), true, false, nil
		}
		return "", nil, false, false, nil
	}
	if stored, ok := kept[f.Name]; ok {
		return f.Name, ch.bindJSONValue(f.Name, stored), true, false, nil
	}
	val, ok := body[f.Name]
	if !ok {
		if f.Default == nil {
			return "", nil, false, false, nil
		}
		val = f.Default
	}
	return f.Name, ch.bindJSONValue(f.Name, val), true, ok, nil
}

func (ch *CrudHandler) upsertConflictSets(ctx context.Context, cols []string, sent map[string]bool) ([]string, int) {
	setParts := make([]string, 0, len(cols))
	dataSet := 0
	for _, c := range cols {
		if ch.isKeyCol(c) || isAutoField(ch.Entity, c) {
			continue
		}
		if !sent[c] && !(ch.Entity.Config.Scope.MultiTenant && c == ch.Entity.Config.TenantColumn()) {
			continue
		}
		if !ch.upsertSetsGuarded(ctx, c, sent[c]) {
			continue
		}
		qc := query.QuoteKeyword(c)
		setParts = append(setParts, fmt.Sprintf("%s = EXCLUDED.%s", qc, qc))
		if !ch.isScopeColumn(c) {
			dataSet++
		}
	}
	return setParts, dataSet
}

func (ch *CrudHandler) buildUpsertSQL(cols []string, vals []any, setParts []string, imageSources []imageSource, visFields []string) (string, []any) {
	var sb strings.Builder
	sb.WriteString("INSERT INTO ")
	sb.WriteString(query.QuoteKeyword(ch.Entity.GetTable()))
	sb.WriteString(" AS " + upsertTarget)
	if len(cols) == 0 {
		sb.WriteString(" DEFAULT VALUES")
	} else {
		placeholders := make([]string, len(cols))
		for i := range cols {
			placeholders[i] = fmt.Sprintf("$%d", i+1)
		}
		sb.WriteString(" (" + strings.Join(query.QuoteKeywords(cols), ", ") + ") VALUES (" + strings.Join(placeholders, ", ") + ") ON CONFLICT (" + strings.Join(query.QuoteKeywords(ch.keyCols()), ", ") + ") DO ")
		if len(setParts) == 0 {
			sb.WriteString("NOTHING")
		} else {
			sb.WriteString("UPDATE SET " + strings.Join(setParts, ", "))
			guard, updatedVals := ch.upsertWhereGuard(vals, imageSources)
			vals = updatedVals
			if guard != "" {
				sb.WriteString(" WHERE " + guard)
			}
		}
	}
	sb.WriteString(" RETURNING " + strings.Join(query.QuoteKeywords(visFields), ", "))
	return sb.String(), vals
}

func (ch *CrudHandler) upsertWhereGuard(vals []any, imageSources []imageSource) (string, []any) {
	guard := ch.upsertConflictGuard()
	for _, source := range imageSources {
		if guard != "" {
			guard += " AND "
		}
		column := upsertTarget + "." + query.QuoteKeyword(source.column)
		if source.value == nil {
			guard += column + " IS NULL"
		} else {
			vals = append(vals, source.value)
			guard += fmt.Sprintf("%s = $%d", column, len(vals))
		}
	}
	return guard, vals
}

func (ch *CrudHandler) handleUpsertNoRows(ctx context.Context, req *http.Request, body map[string]any, setParts []string, imageSources []imageSource, visFields []string) (map[string]any, error) {
	if len(setParts) > 0 {
		if perr := ch.upsertPreflight(ctx, body); perr != nil {
			return nil, perr
		}
		if len(imageSources) > 0 {
			return nil, errImageSourceChanged
		}
		return nil, errUpsertForeignRow
	}
	kc, ka := ch.keyCond(ch.colKeyVals(body))
	selQB := query.Select(visFields...).From(ch.Entity.GetTable()).Where(kc, ka...)
	applyTenantScope(ch, selQB, req)
	applyOwnerScope(ch, selQB, req, true)
	applySoftDelete(ch, selQB, nil, ctx)
	selSQL, selArgs := selQB.Build()
	return ch.scanOne(ch.conn(ctx).QueryRowContext(ctx, selSQL, selArgs...), visFields)
}

func (ch *CrudHandler) upsertFinish(ctx context.Context, req *http.Request, body map[string]any, u *upsertRun) error {
	if u.wrote {
		if id, ok := ch.rowID(u.result); ok {
			if err := ch.stampRow(ctx, id); err != nil {
				return err
			}
		}
	}
	if err := ch.releaseObjects(ctx, req, "", ch.colKeyVals(body), u.objs, false); err != nil {
		return fmt.Errorf("upsert: %w", err)
	}
	depResults, err := ch.processDependentCascadeWrites(ctx, req, ch.cascadeParentID(u.result, body), body, u.existed)
	if err != nil {
		return err
	}
	maps.Copy(u.result, u.belongsTo)
	maps.Copy(u.result, depResults)
	if len(u.belongsTo)+len(depResults) > 0 {
		u.wrote = true
	}
	if u.wrote {
		phase := hook.AfterCreate
		if u.existed {
			phase = hook.AfterUpdate
		}
		if err := ch.finishRowWrite(ctx, phase, "upsert after hook", u.eventType, u.result); err != nil {
			return err
		}
	}
	u.out, err = ch.scopedReadBack(ctx, u.result)
	return err
}

// optional is s with Required cleared on the fields skip names.
func optional(s schema.Schema, skip func(string) bool) schema.Schema {
	s.Fields = slices.Clone(s.Fields)
	for i := range s.Fields {
		if skip(s.Fields[i].Name) {
			s.Fields[i].Required = false
		}
	}
	return s
}

// upsertExistingRow reads the row holding the body's key, unscoped, or
// nil.
func (ch *CrudHandler) upsertExistingRow(ctx context.Context, body map[string]any) (map[string]any, error) {
	key := ch.colKeyVals(body)
	if key == nil {
		return nil, nil
	}
	kc, ka := ch.keyCond(key)
	columns := ch.visibleFields()
	stmt := fmt.Sprintf("SELECT %s FROM %s WHERE %s", strings.Join(query.QuoteKeywords(columns), ", "), query.QuoteKeyword(ch.Entity.GetTable()), kc)
	if ch.onPostgres(ctx) {
		// Hold the row to the write, so the pre-image is the row it updates.
		stmt += " FOR UPDATE"
	}
	row, err := ch.scanOne(ch.conn(ctx).QueryRowContext(ctx, stmt, ka...), columns)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("upsert: read existing row: %w", err)
	}
	return row, nil
}

// upsertPreflight refuses a body whose key names a row of another owner
// or tenant, or a soft-deleted one, reading it unscoped.
func (ch *CrudHandler) upsertPreflight(ctx context.Context, body map[string]any) error {
	cols := ch.upsertPreflightCols()
	key := ch.colKeyVals(body)
	if len(cols) == 0 || key == nil {
		return nil
	}
	dest := make([]sql.NullString, len(cols))
	ptrs := make([]any, len(cols))
	for i := range dest {
		ptrs[i] = &dest[i]
	}
	kc, ka := ch.keyCond(key)
	q := fmt.Sprintf("SELECT %s FROM %s WHERE %s", strings.Join(query.QuoteKeywords(cols), ", "), query.QuoteKeyword(ch.Entity.GetTable()), kc)
	err := ch.conn(ctx).QueryRowContext(ctx, q, ka...).Scan(ptrs...)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("upsert preflight: %w", err)
	}
	return ch.checkUpsertPreflightVals(ctx, dest)
}

func (ch *CrudHandler) upsertPreflightCols() []string {
	scope := ch.Entity.Config.Scope
	cols := make([]string, 0, 3)
	if scope.OwnerField != "" {
		cols = append(cols, scope.OwnerField)
	}
	if scope.MultiTenant {
		cols = append(cols, ch.Entity.Config.TenantColumn())
	}
	if scope.SoftDelete {
		cols = append(cols, "deleted_at")
	}
	return cols
}

func (ch *CrudHandler) checkUpsertPreflightVals(ctx context.Context, dest []sql.NullString) error {
	scope, idx := ch.Entity.Config.Scope, 0
	if scope.OwnerField != "" {
		want := ""
		if id, ok := owner.Get(ctx); ok && id != nil {
			want = fmt.Sprintf("%v", id)
		}
		if dest[idx].String != want {
			return errUpsertForeignRow
		}
		idx++
	}
	if scope.MultiTenant {
		if dest[idx].String != tenant.GetTenantID(ctx) {
			return errUpsertForeignRow
		}
		idx++
	}
	if scope.SoftDelete && dest[idx].Valid && dest[idx].String != "" {
		return errSoftDeletedResurrection
	}
	return nil
}

// upsertConflictGuard is the DO UPDATE's WHERE: the stored row's owner and
// tenant equal the incoming row's and it is live.
func (ch *CrudHandler) upsertConflictGuard() string {
	scope := ch.Entity.Config.Scope
	tbl := upsertTarget
	var guards []string
	if of := scope.OwnerField; of != "" {
		of = query.QuoteKeyword(of)
		guards = append(guards, fmt.Sprintf("%s.%s = EXCLUDED.%s", tbl, of, of))
	}
	if scope.MultiTenant {
		tc := query.QuoteKeyword(ch.Entity.Config.TenantColumn())
		guards = append(guards, fmt.Sprintf("%s.%s = EXCLUDED.%s", tbl, tc, tc))
	}
	if scope.SoftDelete {
		guards = append(guards, tbl+".deleted_at IS NULL")
	}
	return strings.Join(guards, " AND ")
}

// upsertTarget aliases the upsert's target table, so a table named
// excluded works.
const upsertTarget = "upsert_target"

func isAutoField(ent *entity.Entity, col string) bool {
	for _, f := range ent.GetFields() {
		if f.Name == col && f.AutoGenerate != schema.AutoNone {
			return true
		}
	}
	return false
}

// callerSuppliedIncrement reports whether v is a non-zero AutoIncrement
// key, which the INSERT must carry as its conflict target.
func callerSuppliedIncrement(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case int:
		return x != 0
	case int32:
		return x != 0
	case int64:
		return x != 0
	case float64: // JSON-decoded number
		return x != 0
	case json.Number:
		return x.String() != "0"
	case string:
		return x != "" && x != "0"
	default:
		return true
	}
}

// incrementBindValue binds a caller-supplied AutoIncrement key as int64,
// refusing a float past exact precision.
func incrementBindValue(v any) (any, error) {
	switch x := v.(type) {
	case int:
		return int64(x), nil
	case int32:
		return int64(x), nil
	case float64:
		if i, ok := exactFloatInt64(x); ok {
			return i, nil
		}
		return nil, fmt.Errorf("primary key %v: float64 beyond exact integer precision; send it as a JSON integer literal or a string", x)
	case json.Number:
		if i, err := x.Int64(); err == nil {
			return i, nil
		}
		if fl, err := x.Float64(); err == nil {
			if i, ok := exactFloatInt64(fl); ok {
				return i, nil
			}
			if fl == math.Trunc(fl) {
				return nil, fmt.Errorf("primary key %s: beyond exact float64 precision; send it as a JSON integer literal or a string", x.String())
			}
		}
	}
	return v, nil
}

// upsertSets reports whether an upsert writes f from the body on both
// arms.
func (ch *CrudHandler) upsertSets(ctx context.Context, f schema.Field) bool {
	if f.AutoGenerate != schema.AutoNone || ch.isScopeColumn(f.Name) {
		return false
	}
	return !(f.ReadOnly || f.Hidden) || serverWrites(ctx) || ch.stateOverrideColumn(ctx, f.Name)
}
