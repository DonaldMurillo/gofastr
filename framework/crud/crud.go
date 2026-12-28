package crud

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/DonaldMurillo/gofastr/framework/internal/changesink"
	"maps"
	"math/big"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"uuid"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/query"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/core/stream"
	"github.com/DonaldMurillo/gofastr/core/upload"
	"github.com/DonaldMurillo/gofastr/framework/db"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/event"
	"github.com/DonaldMurillo/gofastr/framework/file"
	"github.com/DonaldMurillo/gofastr/framework/filter"
	"github.com/DonaldMurillo/gofastr/framework/hook"
	"github.com/DonaldMurillo/gofastr/framework/internal/stmtcache"
	"github.com/DonaldMurillo/gofastr/framework/pagination"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
	"github.com/DonaldMurillo/gofastr/internal/casing"
)

func getHandlerUser(ctx context.Context) (any, bool) {
	return handler.GetUser(ctx)
}

type beforeHookError struct{ err error }

func (e *beforeHookError) Error() string { return e.err.Error() }
func (e *beforeHookError) Unwrap() error { return e.err }

// IsHookRefusal reports whether err is a BeforeCreate, BeforeUpdate or
// BeforeDelete hook's rejection, which the HTTP handlers answer with
// HookRefusalStatus. A hook that panicked is not a refusal.
func IsHookRefusal(err error) bool {
	_, ok := errors.AsType[*beforeHookError](err)
	return ok && !isHookPanic(err)
}

// HookRefusalStatus returns the status the HTTP handlers answer err with
// when IsHookRefusal(err): 409 for an error wrapping ErrReentrantMove, the
// code of a *handler.Error the hook returned when that is a 4xx, 403 for
// an error wrapping ErrForbidden, else 400. For any other err it returns 0.
func HookRefusalStatus(err error) int {
	if !IsHookRefusal(err) {
		return 0
	}
	return hookErrorStatus(err)
}

func hookErrorStatus(err error) int {
	if changedMidWrite(err) {
		return http.StatusConflict
	}
	if he, ok := errors.AsType[*handler.Error](err); ok && he.Code >= 400 && he.Code < 500 {
		return he.Code
	}
	if errors.Is(err, ErrForbidden) {
		return http.StatusForbidden
	}
	return http.StatusBadRequest
}

func changedMidWrite(err error) bool {
	return errors.Is(err, ErrReentrantMove) || errors.Is(err, errImageSourceChanged)
}

func hookRefusal(ctx context.Context, err error, fieldKey func(string) string) refusal {
	code := hookErrorStatus(err)
	he, ok := errors.AsType[*handler.Error](err)
	if !ok {
		if ve, isFields := errors.AsType[*ValidationError](err); isFields {
			return fieldsRefusal(ctx, code, validationFailed, ve.fieldsBy(fieldKey), nil)
		}
		return errRefusal(ctx, code, err, i18n.Phrase{})
	}
	f := refusal{code: code, text: he.Message}
	if !he.Reason.IsZero() {
		f = phraseRefusal(ctx, code, he.Reason, he.Params)
	}
	if len(he.Violations) > 0 {
		f.fieldsShape = true
		f.fields, f.fieldReasons = handler.ViolationBodies(ctx, (&ValidationError{fields: he.Violations}).fieldsBy(fieldKey))
	}
	return f
}

func isHookPanic(err error) bool {
	_, ok := errors.AsType[*hook.PanicError](err)
	return ok
}

type tenantMissingError struct{}

func (e *tenantMissingError) Error() string { return reasonTenantRequired.English() }

// Phrased implements i18n.Phrased.
func (e *tenantMissingError) Phrased() (i18n.Phrase, map[string]any) {
	return reasonTenantRequired, nil
}

// DBExecutor is db.Executor.
type DBExecutor = db.Executor

// CrudHandler provides auto-generated CRUD HTTP handlers for an Entity.
type CrudHandler struct {
	Entity     *entity.Entity
	DB         DBExecutor
	root       *sql.DB
	dialect    *dialectMemo       // the handler's own answer when DB has no *sql.DB behind it
	PrimaryKey []string           // key columns in order; nil means "id"
	JSONCase   JSONCase           // casing strategy for JSON keys
	Hooks      *hook.HookRegistry // optional lifecycle hooks
	Storage    upload.Storage     // optional; enables multipart uploads for Image/File fields
	// ImageDeriver, when set, derives renditions and a BlurHash/LQIP from
	// every schema.Image upload into the sibling columns the entity declares.
	ImageDeriver file.ImageDeriver
	// FieldImageDerivers overrides ImageDeriver per image field, by name.
	FieldImageDerivers map[string]file.ImageDeriver
	// StripUploadMetadata strips EXIF, XMP and text segments from stored
	// uploads (JPEG, PNG, WebP). Off by default: originals are stored verbatim.
	StripUploadMetadata bool
	// StrictInput refuses unknown write-body fields and malformed pagination
	// parameters (?page=, ?limit=, ?per_page=, ?offset=) with 400.
	StrictInput bool
	Events      *event.EventBus // optional; receives entity.created/updated/deleted on commit
	Outbox      EventOutbox     // optional; stages lifecycle events in the write's transaction for the relay
	Registry    entity.Registry // optional; required for nested ?include=
	// ChildHooks resolves another entity's hook registry by name, so included
	// rows run their own entity's read hooks. It runs on the request path and
	// must not create registries; nil leaves includes unhooked.
	ChildHooks   func(entityName string) *hook.HookRegistry
	BasePath     string // optional; URL prefix the entity's routes are mounted under, for MCP dispatch
	MCPNamespace string // optional; names MCP tools "<ns>.<entity>.<action>"
	// MCPRouteScoped marks an entity whose routes sit behind middleware /mcp
	// does not pass through; its MCP tools stay listed and the route decides.
	MCPRouteScoped bool
	// MaxOffset caps the row skip of ?offset= or a deep ?page=. Zero means
	// the page cap × 1000.
	MaxOffset int
	// EventStreamReauth is how often an idle SSE feed re-runs its read gate
	// and writes its heartbeat comment.
	// Zero means 30s; the re-check cannot be switched off.
	EventStreamReauth time.Duration
	// EventStreamSeats caps one principal's concurrent EventStream
	// connections. Zero means 16; negative lifts the cap.
	EventStreamSeats int
	// EventStreamSeatOverflow is what a principal at the cap gets:
	// stream.SeatOverflowRefuse (429, the default) or SeatOverflowEvictOldest.
	EventStreamSeatOverflow stream.SeatOverflowPolicy
	seats                   *streamSeatRegistry
	changes                 changesink.Sink // told about every write; the App's live data hub
	noRollback              bool            // set on runCreate's copy for a create without a transaction
	fcache                  *fieldCache
	stmts                   *stmtcache.Cache
}

// NewCrudHandler creates a CrudHandler for the entity and database.
func NewCrudHandler(ent *entity.Entity, db DBExecutor) *CrudHandler {
	ch := &CrudHandler{Entity: ent, DB: db, PrimaryKey: ent.KeyColumns(), JSONCase: CaseCamel, Hooks: nil}
	ch.fcache = newFieldCache(ch)
	ch.seats = newStreamSeatRegistry()
	ch.dialect = &dialectMemo{}
	return ch
}

func init() {
	stmtcache.RegisterHandlerBinder(func(h any, c *stmtcache.Cache) {
		if ch, ok := h.(*CrudHandler); ok {
			ch.stmts = c
		}
	})
}

// WithMaxOffset sets MaxOffset; n below 1 is ignored.
func (ch *CrudHandler) WithMaxOffset(n int) *CrudHandler {
	if n > 0 {
		ch.MaxOffset = n
	}
	return ch
}

// WithEventStreamReauth sets EventStreamReauth; d below one second is ignored.
func (ch *CrudHandler) WithEventStreamReauth(d time.Duration) *CrudHandler {
	if d >= time.Second {
		ch.EventStreamReauth = d
	}
	return ch
}

func (ch *CrudHandler) WithJSONCase(c JSONCase) *CrudHandler {
	ch.JSONCase = c
	if ch.fcache != nil {
		ch.fcache.publish(buildFieldSnapshot(ch))
	}
	return ch
}

// WithStrictInput enables strict write-body and pagination validation.
func (ch *CrudHandler) WithStrictInput() *CrudHandler {
	ch.StrictInput = true
	return ch
}

func (ch *CrudHandler) strictInput() bool {
	return ch.StrictInput || (ch.Entity != nil && ch.Entity.Config.StrictInput)
}

func (ch *CrudHandler) isAllowedBodyKey(key string) bool {
	snap := ch.snapshot()
	if col, ok := snap.columnOfWire[key]; ok {
		_, vis := snap.visibleSet[col]
		return vis
	}
	if _, ok := snap.rawColumnSet[key]; ok {
		return true
	}
	if ch.Entity != nil {
		for _, rel := range ch.Entity.Config.Relations {
			if !rel.CascadeWrite || ch.Entity.HidesRelation(rel) {
				continue
			}
			conv := ch.convertKey(rel.Name)
			if key == rel.Name || key == conv || key == ch.wireKeyColumn(rel.Name) || key == casing.ToSnake(conv) {
				return true
			}
		}
	}
	return false
}

// checkStrictBodyKeys refuses any top-level key in raw that does not name a
// visible column or declared cascade-write relation, reporting the first
// offending key in sorted order.
func (ch *CrudHandler) checkStrictBodyKeys(raw map[string]any) error {
	for _, k := range slices.Sorted(maps.Keys(raw)) {
		if ch.isFormToken(k) {
			continue
		}
		if !ch.isAllowedBodyKey(k) {
			return i18n.NewError(reasonUnknownBodyField, map[string]any{"field": strconv.Quote(k)})
		}
	}
	return nil
}

// ListResponse is the standard JSON response for list endpoints.
type ListResponse struct {
	Data       []map[string]any `json:"data"`
	Total      int              `json:"total"`
	Page       int              `json:"page"`
	PerPage    int              `json:"perPage"`
	TotalPages int              `json:"totalPages"`
}

type singleResponse struct {
	Data map[string]any `json:"data"`
}

// ApplyTenantScope adds the tenant filter (a $1 placeholder) when the entity
// is multi-tenant and the request carries a tenant.
func (ch *CrudHandler) ApplyTenantScope(qb *query.QueryBuilder, r *http.Request) {
	applyTenantScope(ch, qb, r)
}

// ApplyTenantScopeCount is ApplyTenantScope for a count query.
func (ch *CrudHandler) ApplyTenantScopeCount(cb *query.CountBuilder, r *http.Request) {
	applyTenantScope(ch, cb, r)
}

// ApplyTenantScopeUpdate is ApplyTenantScope for an update.
func (ch *CrudHandler) ApplyTenantScopeUpdate(ub *query.UpdateBuilder, r *http.Request) {
	applyTenantScope(ch, ub, r)
}

// ApplyTenantScopeDelete is ApplyTenantScope for a delete.
func (ch *CrudHandler) ApplyTenantScopeDelete(db *query.DeleteBuilder, r *http.Request) {
	applyTenantScope(ch, db, r)
}

func applyTenantScope[B interface{ Where(string, ...any) B }](ch *CrudHandler, b B, r *http.Request) {
	if ch.Entity.Config.Scope.MultiTenant {
		if tenantID := tenant.GetTenantID(r.Context()); tenantID != "" {
			b.Where(query.QuoteKeyword(ch.Entity.Config.TenantColumn())+" = $1", tenantID)
		}
	}
}

func applySoftDelete[B interface{ Where(string, ...any) B }](ch *CrudHandler, b B, q url.Values, ctx context.Context) {
	if ch.Entity.Config.Scope.SoftDelete && !ch.trashedAllowedQ(q, ctx) {
		b.Where("deleted_at IS NULL")
	}
}

func applyWhereClauses[B interface{ Where(string, ...any) B }](b B, clauses []hook.WhereClause) {
	for _, c := range clauses {
		b.Where(c.SQL, c.Args...)
	}
}

func applyNestedTo[B interface{ Where(string, ...any) B }](ch *CrudHandler, b B, nested []nestedFilter) {
	applyNestedFilters(func(sql string, args ...any) { b.Where(sql, args...) }, ch.Entity.GetTable(), ch.keyCols(), nested)
}

func applyReadScopesQ[B interface{ Where(string, ...any) B }](ch *CrudHandler, b B, r *http.Request, q url.Values) {
	applyTenantScope(ch, b, r)
	applyOwnerScope(ch, b, r, true)
	applyReadScope(ch, b, r.Context())
	applySoftDelete(ch, b, q, r.Context())
}

func applyReadScopes[B interface{ Where(string, ...any) B }](ch *CrudHandler, b B, r *http.Request) {
	applyReadScopesQ(ch, b, r, softDeleteQuery(r))
}

func applyWriteScopes[B interface{ Where(string, ...any) B }](ch *CrudHandler, b B, r *http.Request) {
	applyTenantScope(ch, b, r)
	applyOwnerScope(ch, b, r, false)
}

func applyLiveWriteScopes[B interface{ Where(string, ...any) B }](ch *CrudHandler, b B, r *http.Request) {
	applyWriteScopes(ch, b, r)
	if ch.Entity.Config.Scope.SoftDelete {
		b.Where("deleted_at IS NULL")
	}
}

func applyListClauses[B interface{ Where(string, ...any) B }](ch *CrudHandler, b B, r *http.Request, q url.Values, nested []nestedFilter, extraWhere []hook.WhereClause) {
	applyReadScopesQ(ch, b, r, q)
	applyNestedTo(ch, b, nested)
	applyWhereClauses(b, extraWhere)
}

// InjectTenant sets the tenant column in data from ctx's tenant when the
// entity is multi-tenant.
func (ch *CrudHandler) InjectTenant(data map[string]any, ctx context.Context) {
	if ch.Entity.Config.Scope.MultiTenant {
		if tenantID := tenant.GetTenantID(ctx); tenantID != "" {
			data[ch.Entity.Config.TenantColumn()] = tenantID
		}
	}
}

// ApplySoftDeleteFilter adds deleted_at IS NULL unless the request is
// authenticated and sends ?trashed=true. An undecodable or repeated
// trashed key keeps the filter.
func (ch *CrudHandler) ApplySoftDeleteFilter(qb *query.QueryBuilder, r *http.Request) {
	applySoftDelete(ch, qb, softDeleteQuery(r), r.Context())
}

// ApplySoftDeleteFilterCount is ApplySoftDeleteFilter for a count query.
func (ch *CrudHandler) ApplySoftDeleteFilterCount(cb *query.CountBuilder, r *http.Request) {
	applySoftDelete(ch, cb, softDeleteQuery(r), r.Context())
}

func (ch *CrudHandler) trashedAllowedQ(q url.Values, ctx context.Context) bool {
	if q.Get("trashed") != "true" {
		return false
	}
	_, ok := getHandlerUser(ctx)
	return ok
}

// VisibleFields returns the non-Hidden field names. It re-reads the
// entity's declarations and republishes the field snapshot when they changed.
func (ch *CrudHandler) VisibleFields() []string {
	ch.republishFieldSnapshot()
	return append([]string(nil), ch.snapshot().visible...)
}

func (ch *CrudHandler) visibleFields() []string {
	return ch.snapshot().visible
}

func (ch *CrudHandler) wireKeyOfField(f schema.Field) string {
	if f.WireName != "" {
		return f.WireName
	}
	return ch.convertKeyRaw(f.Name)
}

func (ch *CrudHandler) jsonKeysFor(cols []string) []string {
	s := ch.snapshot()
	if slices.Equal(cols, s.visible) {
		return s.visibleJSONs
	}
	return convertedKeys(cols, ch.convertKey)
}

func (ch *CrudHandler) convertKey(col string) string {
	if wk, ok := ch.snapshot().wireKeyOf[col]; ok {
		return wk
	}
	if relationName, childPath, nested := strings.Cut(col, "."); nested && ch.Entity != nil {
		if converted, ok := ch.convertNestedKey(relationName, childPath); ok {
			return converted
		}
	}
	return ch.convertKeyRaw(col)
}

func (ch *CrudHandler) convertNestedKey(relationName, childPath string) (string, bool) {
	for _, relation := range ch.Entity.Config.Relations {
		if relation.Name != relationName {
			continue
		}
		target, err := entity.ResolveTarget(ch.Registry, ch.Entity, relation.Entity)
		if err != nil || target == nil {
			return "", false
		}
		child := NewCrudHandler(target, ch.DB).WithJSONCase(ch.JSONCase)
		child.Registry = ch.Registry
		return ch.formatNestedKey(relation, child, childPath), true
	}
	return "", false
}

func (ch *CrudHandler) formatNestedKey(relation entity.Relation, child *CrudHandler, childPath string) string {
	prefix := ch.convertKey(relation.Name) + "."
	if relation.Type == entity.RelHasMany || relation.Type == entity.RelManyToMany {
		if index, rest, indexed := strings.Cut(childPath, "."); indexed {
			if _, err := strconv.ParseUint(index, 10, 64); err == nil {
				return prefix + index + "." + child.convertKey(rest)
			}
		}
	}
	return prefix + child.convertKey(childPath)
}

// WireKey is the key a column's value sits under in the rows ListAll,
// GetOne and the HTTP responses return: its WireName, or the column name
// in the handler's JSONCase.
func (ch *CrudHandler) WireKey(col string) string {
	return ch.convertKey(col)
}

func (ch *CrudHandler) convertKeyRaw(col string) string {
	switch ch.JSONCase {
	case CaseSnake:
		return col
	default: // CaseCamel
		return casing.ToCamel(col)
	}
}

func (ch *CrudHandler) itemKeyFoldsUnambiguous(item map[string]any) error {
	seen := make(map[string]string, len(item))
	for _, k := range slices.Sorted(maps.Keys(item)) {
		col := ch.wireKeyColumn(k)
		if prev, dup := seen[col]; dup {
			return i18n.NewError(reasonKeysFold, map[string]any{"first": prev, "second": k, "column": col})
		}
		seen[col] = k
	}
	return nil
}

func (ch *CrudHandler) wireKeyColumn(key string) string {
	if col, ok := ch.snapshot().columnOfWire[key]; ok {
		return col
	}
	return ch.unconvertKeyRaw(key)
}

func (ch *CrudHandler) unconvertMapKeys(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[ch.wireKeyColumn(k)] = v
	}
	return out
}

func (ch *CrudHandler) unconvertKeyRaw(key string) string {
	switch ch.JSONCase {
	case CaseSnake:
		return key
	default: // CaseCamel
		return casing.ToSnake(key)
	}
}

func (ch *CrudHandler) entitySchema() schema.Schema {
	return schema.Schema{Fields: ch.snapshot().fields}
}

type parsedList struct {
	q            url.Values
	page         int
	perPage      int
	cursorMode   bool
	includes     []*IncludeNode
	filters      []filter.ParsedFilter
	nested       []nestedFilter
	searchWheres []hook.WhereClause
}

// List returns the handler that lists records with filters, sort,
// pagination and ?include=. BeforeList may add Where clauses, applied to the
// count and the data; AfterList may change rows but not their count.
func (ch *CrudHandler) List() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ch.serveList(w, r)
	}
}

func (ch *CrudHandler) serveList(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !ch.requireScope(w, r, opRead) {
		return
	}
	ctx := r.Context()
	pl, ok := ch.parseListRequest(w, r)
	if !ok {
		return
	}
	listPayload := &hook.ListPayload{Request: r}
	if ch.Hooks != nil {
		if err := runHooks(ch.Hooks, ctx, hook.BeforeList, listPayload); err != nil {
			writeErrJSON(w, r, http.StatusBadRequest, err, i18n.Phrase{})
			return
		}
	}
	hookWheres := listPayload.Where
	listPayload.Where = append(pl.searchWheres, listPayload.Where...)

	sorts, err := filter.ParseSortValues(pl.q, ch.snapshotFields())
	if err != nil {
		writeBadQuery(w, r, err)
		return
	}
	cols, err := ch.projectFromRequestQ(pl.q)
	if err != nil {
		writeBadQuery(w, r, err)
		return
	}
	if pl.cursorMode {
		ch.serveCursorList(ctx, w, r, pl.q, cols, pl.includes, pl.filters, pl.nested, pl.perPage, listPayload.Where, hookWheres)
		return
	}
	if ch.tryStreamList(ctx, w, r, pl, cols, sorts, listPayload.Where) {
		return
	}
	ch.serveOffsetList(ctx, w, r, pl, cols, sorts, listPayload)
}

func (ch *CrudHandler) parseListRequest(w http.ResponseWriter, r *http.Request) (parsedList, bool) {
	q, err := ch.readQuery(r)
	if err != nil {
		writeBadQuery(w, r, err)
		return parsedList{}, false
	}
	pl := parsedList{q: q, cursorMode: q.Has("cursor")}
	pl.page, pl.perPage = parsePaginationValues(q, ch.Entity.Config.Pagination.MaxListLimit)
	if !pl.cursorMode && !ch.requireBoundedOffset(w, r, q.Get("offset"), q.Get("page"), pl.perPage) {
		return parsedList{}, false
	}
	if pl.includes, err = parseIncludeTreeQ(q, ch.Entity, ch.Registry); err != nil {
		writeBadQuery(w, r, err)
		return parsedList{}, false
	}
	if pl.filters, err = ch.parseListFilters(q); err != nil {
		writeErrJSON(w, r, http.StatusBadRequest, err, reasonInvalidFilters)
		return parsedList{}, false
	}
	if !ch.parseListNestedAndWheres(w, r, &pl) {
		return parsedList{}, false
	}
	return pl, true
}

func (ch *CrudHandler) parseListFilters(q url.Values) ([]filter.ParsedFilter, error) {
	var filterOpts []filter.FilterOption
	if ch.Entity.Config.LenientFilters {
		filterOpts = append(filterOpts, filter.Lenient())
	}
	if extra := ch.Entity.Config.AllowedFilterParams; len(extra) > 0 {
		filterOpts = append(filterOpts, filter.Allow(extra...))
	}
	filterQuery := q
	if len(ch.Entity.Config.SearchFields) > 0 && q.Has("q") {
		filterQuery = maps.Clone(q)
		delete(filterQuery, "q")
	}
	return filter.ParseFiltersValues(filterQuery, ch.queryFields(), filterOpts...)
}

func (ch *CrudHandler) parseListNestedAndWheres(w http.ResponseWriter, r *http.Request, pl *parsedList) bool {
	var err error
	if pl.nested, err = parseNestedFiltersValues(pl.q, ch.Entity, ch.Registry); err != nil {
		writeBadQuery(w, r, err)
		return false
	}
	if err = ch.scopeNestedFiltersForCaller(withRealRequest(r.Context(), r), pl.nested); err != nil {
		writeIncludeError(w, r, "list", err)
		return false
	}
	if pl.searchWheres, err = ch.searchWhereClausesQ(pl.q); err != nil {
		writeErrJSON(w, r, http.StatusBadRequest, err, reasonInvalidFilters)
		return false
	}
	treeWheres, where, err := ch.whereTreeClausesQ(pl.q)
	if err != nil {
		writeErrJSON(w, r, http.StatusBadRequest, err, reasonInvalidWhere)
		return false
	}
	if !ch.checkListTimestampLayout(w, r, r.Context(), pl.filters, where) {
		return false
	}
	pl.searchWheres = append(pl.searchWheres, treeWheres...)
	return true
}

func (ch *CrudHandler) checkListTimestampLayout(w http.ResponseWriter, r *http.Request, ctx context.Context, filters []filter.ParsedFilter, where *filter.Predicate) bool {
	err := ch.refuseLegacyTimestampComparisons(ctx, filters, where)
	if err == nil {
		return true
	}
	var layout *timestampLayoutError
	if errors.As(err, &layout) {
		logf("crud: %v; rewrite it in schema.TimestampLayout or read it through a view that does", err)
		writeJSONError(w, r, http.StatusInternalServerError, reasonTimestampLayout, map[string]any{"field": strconv.Quote(layout.field)})
		return false
	}
	writeInternalError(w, r, "crud: timestamp layout check for %s: %v", ch.Entity.GetTable(), err)
	return false
}

func (ch *CrudHandler) tryStreamList(ctx context.Context, w http.ResponseWriter, r *http.Request, pl parsedList, cols []string, sorts []filter.ParsedSort, extraWhere []hook.WhereClause) bool {
	explicitStream := pl.q.Get("stream") == "true"
	if !explicitStream && pl.perPage < streamListThreshold {
		return false
	}
	if len(pl.includes) > 0 {
		if explicitStream {
			writeJSONError(w, r, http.StatusBadRequest, reasonStreamInclude)
			return true
		}
		return false
	}
	if ch.Hooks != nil && len(ch.Hooks.HooksFor(hook.AfterList)) > 0 {
		if explicitStream {
			writeJSONError(w, r, http.StatusBadRequest, reasonStreamAfterList)
			return true
		}
		return false
	}
	ch.serveStreamingList(ctx, w, r, pl.q, cols, pl.filters, pl.nested, sorts, pl.page, pl.perPage, extraWhere)
	return true
}

func (ch *CrudHandler) countListRows(ctx context.Context, r *http.Request, q url.Values, filters []filter.ParsedFilter, nested []nestedFilter, extraWhere []hook.WhereClause) (int, error) {
	countQb := query.Count(ch.Entity.GetTable())
	filter.ApplyToCountQuery(countQb, filters)
	applyListClauses(ch, countQb, r, q, nested, extraWhere)
	countSQL, countArgs := countQb.Build()
	var total int
	err := ch.conn(ctx).QueryRowContext(ctx, countSQL, countArgs...).Scan(&total)
	return total, err
}

func (ch *CrudHandler) buildListSelect(ctx context.Context, r *http.Request, q url.Values, cols []string, filters []filter.ParsedFilter, nested []nestedFilter, sorts []filter.ParsedSort, page, limit int, extraWhere []hook.WhereClause) (*query.QueryBuilder, int, int) {
	qb := query.Select(cols...).From(ch.Entity.GetTable())
	filter.ApplyToQuery(qb, filters)
	applyListClauses(ch, qb, r, q, nested, extraWhere)
	filter.ApplySortToQuery(qb, ch.sortTerms(ctx, sorts))
	offset := pagination.OffsetForPage(page, limit)
	if o, ok := explicitOffsetValues(q); ok {
		offset = o
		if limit > 0 {
			page = o/limit + 1
		}
	}
	qb.Limit(limit)
	return qb, offset, page
}

func (ch *CrudHandler) serveOffsetList(ctx context.Context, w http.ResponseWriter, r *http.Request, pl parsedList, cols []string, sorts []filter.ParsedSort, listPayload *hook.ListPayload) {
	total, err := ch.countListRows(ctx, r, pl.q, pl.filters, pl.nested, listPayload.Where)
	if err != nil {
		writeInternalError(w, r, "crud: list count failed: %v", err)
		return
	}
	qb, offset, page := ch.buildListSelect(ctx, r, pl.q, cols, pl.filters, pl.nested, sorts, pl.page, pl.perPage, listPayload.Where)
	qb.Offset(offset)
	dataSQL, dataArgs := qb.Build()
	rows, err := ch.conn(ctx).QueryContext(ctx, dataSQL, dataArgs...)
	if err != nil {
		writeInternalError(w, r, "crud: list query failed: %v", err)
		return
	}
	defer rows.Close()

	results, pooledRows, err := ch.scanListRows(rows, cols, len(pl.includes) == 0 && ch.Hooks == nil)
	if err != nil {
		writeInternalError(w, r, "crud: list scan failed: %v", err)
		return
	}
	ch.decodeReadRows(results)
	if err := ch.applyIncludeTree(withRealRequest(WithReadHooks(ctx), r), results, pl.includes); err != nil {
		writeIncludeError(w, r, "list", err)
		return
	}
	ch.maskOwn(ctx, results...)
	if ch.Hooks != nil {
		listPayload.Results = results
		if err := ch.applyAfterList(ctx, listPayload); err != nil {
			writeInternalError(w, r, "crud: after-list hook failed: %v", err)
			return
		}
		results = listPayload.Results
	}
	writeJSONStatus(w, r, http.StatusOK, ListResponse{
		Data:       results,
		Total:      total,
		Page:       page,
		PerPage:    pl.perPage,
		TotalPages: pagination.TotalPages(total, pl.perPage),
	})
	if pooledRows != nil {
		returnRowSlice(pooledRows)
	}
}

func (ch *CrudHandler) scanListRows(rows *sql.Rows, cols []string, pool bool) ([]map[string]any, *[]map[string]any, error) {
	keys := ch.jsonKeysFor(cols)
	if pool {
		pooledRows, err := scanRowsPooledWithKeysForEntity(rows, cols, keys, ch.snapshotFields())
		if err != nil {
			return nil, nil, err
		}
		return *pooledRows, pooledRows, nil
	}
	results, err := scanRowsWithKeysForEntity(rows, cols, keys, ch.snapshotFields())
	return results, nil, err
}

func (ch *CrudHandler) searchWhereClausesQ(q url.Values) ([]hook.WhereClause, error) {
	if len(ch.Entity.Config.SearchFields) == 0 && ch.ownsQParam() {
		return nil, nil
	}
	qVal := q.Get("q")
	if len(ch.Entity.Config.SearchFields) == 0 {
		if strings.TrimSpace(qVal) == "" {
			return nil, nil
		}
		return nil, &i18n.Error{Reason: reasonSearchNotConfigured}
	}
	conds, err := filter.SearchConditions(ch.Entity.Config.SearchFields, qVal)
	if err != nil || len(conds) == 0 {
		return nil, err
	}
	wheres := make([]hook.WhereClause, len(conds))
	for i, c := range conds {
		wheres[i] = hook.WhereClause{SQL: c.SQL, Args: c.Args}
	}
	return wheres, nil
}

func (ch *CrudHandler) ownsQParam() bool {
	for _, f := range ch.queryFields() {
		if !f.Hidden && !f.NoQuery && (f.Name == "q" || f.WireName == "q") {
			return true
		}
	}
	return slices.Contains(ch.Entity.Config.AllowedFilterParams, "q")
}

func (ch *CrudHandler) whereTreeClausesQ(q url.Values) ([]hook.WhereClause, *filter.Predicate, error) {
	raw := q.Get("where")
	if strings.TrimSpace(raw) == "" {
		return nil, nil, nil
	}
	p, err := filter.ParseWhere(raw, ch.queryFields())
	if err != nil || p == nil {
		return nil, nil, err
	}
	if c := filter.BuildPredicate(p); c.SQL != "" {
		return []hook.WhereClause{{SQL: c.SQL, Args: c.Args}}, p, nil
	}
	return nil, p, nil
}

// Get returns the handler that reads one record by id, with ?include=.
// BeforeGet may add Where clauses (a miss is 404); AfterGet may change the row.
func (ch *CrudHandler) Get() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if !ch.requireScope(w, r, opRead) {
			return
		}
		id, ok := ch.requirePathID(w, r)
		if !ok {
			return
		}
		q, includes, cols, ok := ch.parseGetQuery(w, r)
		if !ok {
			return
		}
		ctx := r.Context()
		getPayload := &hook.GetPayload{Request: r, ID: id}
		if ch.Hooks != nil {
			if err := runHooks(ch.Hooks, ctx, hook.BeforeGet, getPayload); err != nil {
				writeErrJSON(w, r, http.StatusBadRequest, err, i18n.Phrase{})
				return
			}
		}
		result, ok := ch.queryGetRow(ctx, w, r, id, q, cols, getPayload.Where)
		if !ok {
			return
		}
		ch.finishGet(ctx, w, r, getPayload, includes, result)
	}
}

func (ch *CrudHandler) requirePathID(w http.ResponseWriter, r *http.Request) (string, bool) {
	id := ch.pathID(r)
	if id == "" {
		writeJSONError(w, r, http.StatusBadRequest, reasonMissingID)
		return "", false
	}
	return id, true
}

func (ch *CrudHandler) parseGetQuery(w http.ResponseWriter, r *http.Request) (url.Values, []*IncludeNode, []string, bool) {
	q, err := ch.readQuery(r)
	if err != nil {
		writeBadQuery(w, r, err)
		return nil, nil, nil, false
	}
	includes, err := parseIncludeTreeQ(q, ch.Entity, ch.Registry)
	if err != nil {
		writeBadQuery(w, r, err)
		return nil, nil, nil, false
	}
	cols, err := ch.projectFromRequestQ(q)
	if err != nil {
		writeBadQuery(w, r, err)
		return nil, nil, nil, false
	}
	return q, includes, cols, true
}

func (ch *CrudHandler) queryGetRow(ctx context.Context, w http.ResponseWriter, r *http.Request, id string, q url.Values, cols []string, hookWhere []hook.WhereClause) (map[string]any, bool) {
	kc, ka := ch.keyWhere(id)
	qb := query.Select(ch.keyedCols(cols)...).From(ch.Entity.GetTable()).Where(kc, ka...)
	applyReadScopesQ(ch, qb, r, q)
	applyWhereClauses(qb, hookWhere)
	sqlStr, args := qb.Build()
	result, err := ch.scanOwn(ctx, id, cols, sqlStr, args)
	if err != nil {
		if err == sql.ErrNoRows {
			writeJSONError(w, r, http.StatusNotFound, i18n.StatusPhrase(http.StatusNotFound))
			return nil, false
		}
		writeInternalError(w, r, "crud: get query failed: %v", err)
		return nil, false
	}
	return result, true
}

func (ch *CrudHandler) finishGet(ctx context.Context, w http.ResponseWriter, r *http.Request, getPayload *hook.GetPayload, includes []*IncludeNode, result map[string]any) {
	if err := ch.applyIncludeTree(withRealRequest(WithReadHooks(ctx), r), []map[string]any{result}, includes); err != nil {
		writeIncludeError(w, r, "get", err)
		return
	}
	ch.maskOwn(ctx, result)
	if ch.Hooks != nil {
		getPayload.Result = result
		if err := runHooks(ch.Hooks, ctx, hook.AfterGet, getPayload); err != nil {
			writeInternalError(w, r, "crud: after-get hook failed: %v", err)
			return
		}
		result = getPayload.Result
	}
	writeJSONStatus(w, r, http.StatusOK, singleResponse{Data: result})
}

func (ch *CrudHandler) prepareHTTPWrite(w http.ResponseWriter, r *http.Request, op crudOp) (*http.Request, bool) {
	r = r.WithContext(withEventStamps(r.Context()))
	if !ch.requireScope(w, r, op) {
		return nil, false
	}
	if err := enforceJSONContentType(r); err != nil {
		writeContentTypeError(w, r, err)
		return nil, false
	}
	return r, true
}

func (ch *CrudHandler) execHTTPWrite(w http.ResponseWriter, r *http.Request, status int, surface, eventType string, mayStandAlone bool, writeFn func(ctx context.Context, ch *CrudHandler, body map[string]any) (map[string]any, error)) {
	limitRequestBody(w, r)
	body, savedFiles, err := ch.readRequestBody(r)
	if err != nil {
		ch.deleteSavedUploads(r.Context(), savedFiles)
		writeBodyError(w, r, err)
		return
	}
	var result map[string]any
	var hidden bool
	sent := sentKeys(body)
	err = ch.runWrite(WithUploadedKeys(WithAuditRequest(r.Context(), r), savedFiles...), mayStandAlone, body, func(ctx context.Context, ch *CrudHandler) error {
		res, err := writeFn(ctx, ch, body)
		if err != nil {
			return err
		}
		result = res
		hidden, err = ch.readScopeHidesRow(ctx, res)
		return err
	})
	if err != nil {
		ch.deleteSavedUploads(r.Context(), savedFiles)
		writeCRUDError(w, r, ch.withConstraintFields(err, sent), ch.convertKey)
		return
	}
	ch.EmitEvent(r.Context(), eventType, result)
	ch.writeRow(w, r, status, result, hidden, surface)
}

// Create returns the handler that creates a record from a JSON or multipart
// body, running BeforeCreate, INSERT and AfterCreate in one transaction.
// Multipart parts for Image/File fields are stored through Storage.
func (ch *CrudHandler) Create() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		r, ok := ch.prepareHTTPWrite(w, r, opCreate)
		if !ok {
			return
		}
		ch.execHTTPWrite(w, r, http.StatusCreated, "create", event.EntityCreated, true, func(ctx context.Context, ch *CrudHandler, body map[string]any) (map[string]any, error) {
			return ch.doCreate(ctx, r, body)
		})
	}
}

// Update returns the handler that updates a record by id, running
// BeforeUpdate, UPDATE and AfterUpdate in one transaction. Bodies as Create.
func (ch *CrudHandler) Update() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		r, ok := ch.prepareHTTPWrite(w, r, opUpdate)
		if !ok {
			return
		}
		id, ok := ch.requirePathID(w, r)
		if !ok {
			return
		}
		ch.execHTTPWrite(w, r, http.StatusOK, "update", event.EntityUpdated, false, func(ctx context.Context, ch *CrudHandler, body map[string]any) (map[string]any, error) {
			return ch.doUpdate(ctx, r, id, body)
		})
	}
}

func (ch *CrudHandler) writeUpdated(w http.ResponseWriter, r *http.Request, result map[string]any, hidden bool) {
	ch.writeRow(w, r, http.StatusOK, result, hidden, "update")
}

func (ch *CrudHandler) writeRow(w http.ResponseWriter, r *http.Request, status int, result map[string]any, hidden bool, surface string) {
	var resp map[string]any
	if hidden || ch.getScopeHidesRow(r, result) {
		resp = ch.identityOnly(result)
	} else {
		var hookErr error
		resp, hookErr = ch.runResponseHooks(r, result)
		if hookErr != nil {
			logf("crud: after-get hook failed on %s response, returning id only: %v", surface, hookErr)
			resp = ch.identityOnly(result)
		}
	}
	writeJSONStatus(w, r, status, singleResponse{Data: resp})
}

// Delete returns the handler that deletes a record by id (sets deleted_at
// under SoftDelete), running BeforeDelete, the write and AfterDelete in one
// transaction.
func (ch *CrudHandler) Delete() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		r = r.WithContext(withEventStamps(r.Context()))
		w.Header().Set("Cache-Control", "no-store")
		if !ch.requireScope(w, r, opDelete) {
			return
		}
		id, ok := ch.requirePathID(w, r)
		if !ok {
			return
		}
		if err := ch.inTx(WithAuditRequest(r.Context(), r), func(ctx context.Context, ch *CrudHandler) error {
			return ch.doDelete(ctx, r, id)
		}); err != nil {
			writeCRUDError(w, r, err, ch.convertKey)
			return
		}
		ch.EmitEvent(r.Context(), event.EntityDeleted, ch.keyPayload(id))
		w.WriteHeader(http.StatusNoContent)
	}
}

// ValidationError is the field-level refusal Create, Update and Upsert
// return when validation rejects the body. Branch on it with errors.As.
type ValidationError struct{ fields map[string][]schema.Violation }

// Error is "validation failed" and each column's violations, in column
// order; an HTTP answer carries them as fields instead.
func (e *ValidationError) Error() string {
	var details []string
	fields := e.Fields()
	for _, column := range slices.Sorted(maps.Keys(fields)) {
		for _, v := range fields[column] {
			details = append(details, column+" "+v.Error())
		}
	}
	text := handler.ReasonValidationFailed.English()
	if len(details) > 0 {
		text += ": " + strings.Join(details, "; ")
	}
	return text
}

// Fields returns the violations by column, none on a nil e. Treat it as
// read-only.
func (e *ValidationError) Fields() map[string][]schema.Violation {
	if e == nil {
		return nil
	}
	return e.fields
}

func (e *ValidationError) fieldsBy(key func(string) string) map[string][]schema.Violation {
	fields := e.Fields()
	out := make(map[string][]schema.Violation, len(fields))
	for column, violations := range fields {
		out[key(column)] = violations
	}
	return out
}

// NewValidationError builds a ValidationError from field violations, for
// hooks and tests. Define each message with i18n.Define("validation.<code>", …).
func NewValidationError(fields map[string][]schema.Violation) *ValidationError {
	return &ValidationError{fields: fields}
}

var validationFailed = schema.Violation{Reason: handler.ReasonValidationFailed}

var (
	errNotFound         = errors.New("not found")
	errNoFieldsToUpdate = errors.New("no fields to update")
)

type refusal struct {
	code                 int
	text                 string // "error"
	reason               string // "reason", sent when set
	fieldsShape          bool
	fields, fieldReasons map[string][]string
	extra                map[string]any
}

func (f refusal) body() map[string]any {
	body := handler.ErrorBody(f.code, f.text, f.reason)
	if f.fieldsShape {
		body["fields"] = f.fields
		body["field_reasons"] = f.fieldReasons
	}
	maps.Copy(body, f.extra)
	return body
}

func phraseRefusal(ctx context.Context, code int, reason i18n.Phrase, params ...map[string]any) refusal {
	return refusal{code: code, text: reason.Text(ctx, params...), reason: reason.Code()}
}

func errRefusal(ctx context.Context, code int, err error, frame i18n.Phrase) refusal {
	text, reason := i18n.ErrorText(ctx, err, frame)
	return refusal{code: code, text: text, reason: reason}
}

func fieldsRefusal(ctx context.Context, code int, head schema.Violation, fields map[string][]schema.Violation, extra map[string]any) refusal {
	messages, codes := handler.ViolationBodies(ctx, fields)
	return refusal{
		code: code, text: head.Text(ctx), reason: head.Reason.Code(),
		fieldsShape: true, fields: messages, fieldReasons: codes, extra: extra,
	}
}

func writeCRUDError(w http.ResponseWriter, r *http.Request, err error, wireKeys ...func(string) string) {
	f := crudRefusal(r.Context(), err, wireKeys...)
	writeErrorBody(w, r, f.code, f.body())
}

func crudRefusal(ctx context.Context, err error, wireKeys ...func(string) string) refusal {
	fieldKey := func(column string) string {
		if len(wireKeys) > 0 {
			return wireKeys[0](column)
		}
		return column
	}
	if changedMidWrite(err) {
		return phraseRefusal(ctx, http.StatusConflict, i18n.StatusPhrase(http.StatusConflict))
	}
	if isHookPanic(err) {
		logf("crud: internal error: %v", err)
		return phraseRefusal(ctx, http.StatusInternalServerError, i18n.StatusPhrase(http.StatusInternalServerError))
	}
	if bhe, ok := errors.AsType[*beforeHookError](err); ok {
		return hookRefusal(ctx, bhe.err, fieldKey)
	}
	if ve, ok := errors.AsType[*ValidationError](err); ok {
		return fieldsRefusal(ctx, http.StatusBadRequest, validationFailed, ve.fieldsBy(fieldKey), nil)
	}
	if se, ok := errors.AsType[*StateError](err); ok {
		p, params := se.Phrased()
		v := schema.Violation{Reason: p, Params: params}
		return fieldsRefusal(ctx, http.StatusUnprocessableEntity, v,
			map[string][]schema.Violation{fieldKey(se.Field): {v}},
			map[string]any{"moves": nonNil(se.Moves)})
	}
	if tce, ok := errors.AsType[*TransitionConflictError](err); ok {
		f := errRefusal(ctx, http.StatusConflict, tce, i18n.Phrase{})
		f.extra = map[string]any{"current": tce.Current, "moves": nonNil(tce.Moves)}
		return f
	}
	if tde, ok := errors.AsType[*transitionDeniedError](err); ok {
		return errRefusal(ctx, http.StatusForbidden, tde, i18n.Phrase{})
	}
	if errors.Is(err, ErrUnknownTransition) {
		return phraseRefusal(ctx, http.StatusNotFound, i18n.StatusPhrase(http.StatusNotFound))
	}
	if tme, ok := errors.AsType[*tenantMissingError](err); ok {
		return errRefusal(ctx, http.StatusBadRequest, tme, i18n.Phrase{})
	}
	if errors.Is(err, errNotFound) {
		return phraseRefusal(ctx, http.StatusNotFound, i18n.StatusPhrase(http.StatusNotFound))
	}
	if errors.Is(err, errNoFieldsToUpdate) {
		return phraseRefusal(ctx, http.StatusBadRequest, reasonNoFieldsToUpdate)
	}
	return databaseRefusal(ctx, err)
}

func databaseRefusal(ctx context.Context, err error) refusal {
	if isUniqueViolation(err) {
		return conflictRefusal(ctx, err, i18n.StatusPhrase(http.StatusConflict))
	}
	if isForeignKeyViolation(err) {
		return conflictRefusal(ctx, err, reasonReferenced)
	}
	if cf, ok := errors.AsType[*constraintFieldsError](err); ok && isNotNullViolation(err) {
		return fieldsRefusal(ctx, http.StatusBadRequest, validationFailed, cf.fields, nil)
	}
	logf("crud: internal error: %v", err)
	return phraseRefusal(ctx, http.StatusInternalServerError, i18n.StatusPhrase(http.StatusInternalServerError))
}

func writeBatchItemError(w http.ResponseWriter, r *http.Request, index int, err error) {
	detail, _ := i18n.ErrorText(r.Context(), err, i18n.Phrase{})
	writeJSONError(w, r, http.StatusBadRequest, reasonBatchItem, map[string]any{"index": index, "detail": detail})
}

func errContainsAny(err error, sigs ...string) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	for _, sig := range sigs {
		if strings.Contains(msg, sig) {
			return true
		}
	}
	return false
}

func isUniqueViolation(err error) bool {
	return errContainsAny(err, "UNIQUE constraint failed", "duplicate key value", "Error 1062")
}

func isForeignKeyViolation(err error) bool {
	return errContainsAny(err, "FOREIGN KEY constraint failed", "violates foreign key constraint", "SQLSTATE 23503", "Error 1451", "Error 1452")
}

const defaultListSize = 20

func parsePaginationValues(q url.Values, entityMax int) (page, perPage int) {
	sizeParam := q.Get("limit")
	if sizeParam == "" {
		sizeParam = q.Get("per_page")
	}
	return pagination.ParsePositiveInt(q.Get("page"), 1), pagination.ParseLimit(sizeParam, defaultListSize, listLimitCap(entityMax))
}

// validatePaginationValues refuses malformed ?page=, ?limit=, ?per_page= and
// ?offset= parameters when strict input mode is enabled. Very large all-digit
// page or offset values that reach requireBoundedOffset pass here so it
// answers with offset_too_large; when offset or cursor suppresses page, an
// overflowing page is refused here instead of silently falling back.
func validatePaginationValues(q url.Values) error {
	if err := validatePageParam(q); err != nil {
		return err
	}
	if err := validatePositiveIntParam(q, "limit"); err != nil {
		return err
	}
	if err := validatePositiveIntParam(q, "per_page"); err != nil {
		return err
	}
	if q.Has("offset") && !isAllASCIIDigits(q.Get("offset")) {
		return i18n.NewError(reasonInvalidOffset)
	}
	return nil
}

func validatePageParam(q url.Values) error {
	if !q.Has("page") {
		return nil
	}
	raw := q.Get("page")
	if !isAllASCIIDigits(raw) || !hasNonZeroDigit(raw) {
		return i18n.NewError(reasonInvalidPagination, map[string]any{"param": "page"})
	}
	if (q.Has("offset") || q.Has("cursor")) && !fitsPositiveInt(raw) {
		return i18n.NewError(reasonInvalidPagination, map[string]any{"param": "page"})
	}
	return nil
}

func validatePositiveIntParam(q url.Values, key string) error {
	if !q.Has(key) {
		return nil
	}
	raw := q.Get(key)
	if !isAllASCIIDigits(raw) || !fitsPositiveInt(raw) {
		return i18n.NewError(reasonInvalidPagination, map[string]any{"param": key})
	}
	return nil
}

func fitsPositiveInt(raw string) bool {
	n, err := strconv.Atoi(raw)
	return err == nil && n >= 1
}

func isAllASCIIDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func hasNonZeroDigit(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] != '0' {
			return true
		}
	}
	return false
}

func explicitOffsetValues(q url.Values) (int, bool) {
	v := q.Get("offset")
	if v == "" {
		return 0, false
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 {
		return 0, false
	}
	return n, true
}

func (ch *CrudHandler) maxListOffset() int {
	if ch.MaxOffset > 0 {
		return ch.MaxOffset
	}
	return listLimitCap(ch.Entity.Config.Pagination.MaxListLimit) * 1000
}

func (ch *CrudHandler) requireBoundedOffset(w http.ResponseWriter, r *http.Request, rawOffset, rawPage string, perPage int) bool {
	offset := requestedOffset(rawOffset, rawPage, perPage)
	if offset.Cmp(big.NewInt(int64(ch.maxListOffset()))) <= 0 {
		return true
	}
	var shown any = offset.String()
	if offset.IsInt64() {
		shown = offset.Int64()
	}
	writeJSONError(w, r, http.StatusBadRequest, reasonOffsetTooLarge, map[string]any{"offset": shown, "max": ch.maxListOffset()})
	return false
}

func requestedOffset(rawOffset, rawPage string, perPage int) *big.Int {
	whole := func(v string) (*big.Int, bool) {
		n, ok := new(big.Int).SetString(v, 10)
		return n, ok && n.Sign() >= 0
	}
	if n, ok := whole(rawOffset); ok {
		return n
	}
	if perPage > 0 {
		if n, ok := whole(rawPage); ok && n.Sign() > 0 {
			n.Sub(n, big.NewInt(1))
			return n.Mul(n, big.NewInt(int64(perPage)))
		}
	}
	return new(big.Int)
}

func listLimitCap(entityMax int) int {
	if entityMax > 0 {
		return min(entityMax, streamListThreshold)
	}
	return 100
}

// ListLimits returns a list's default page size and the ?limit cap for an
// entity whose Pagination.MaxListLimit is entityMax.
func ListLimits(entityMax int) (def, max int) {
	max = listLimitCap(entityMax)
	return pagination.ClampLimit(defaultListSize, max), max
}

func scanRowsForEntity(rows *sql.Rows, cols []string, keyFunc func(string) string, fields []schema.Field) ([]map[string]any, error) {
	return scanRowsWithKeysForEntity(rows, cols, convertedKeys(cols, keyFunc), fields)
}

func scanRowsWithKeysForEntity(rows *sql.Rows, cols, keys []string, fields []schema.Field) ([]map[string]any, error) {
	results, err := scanEntityRows(rows, cols, keys, fields, []map[string]any{}, func() map[string]any {
		return make(map[string]any, len(cols))
	})
	if err != nil {
		return nil, err
	}
	return results, nil
}

func scanRowWithBoolColumns(row interface{ Scan(...any) error }, cols []string, keyFunc func(string) string, boolCols []bool) (map[string]any, error) {
	values := make([]any, len(cols))
	ptrs := make([]any, len(cols))
	for i := range values {
		ptrs[i] = &values[i]
	}
	if err := row.Scan(ptrs...); err != nil {
		return nil, err
	}
	result := make(map[string]any, len(cols))
	for i, col := range cols {
		isBool := i < len(boolCols) && boolCols[i]
		result[keyFunc(col)] = convertDatabaseValue(values[i], isBool)
	}
	return result, nil
}

func (ch *CrudHandler) boolColumns(cols []string) []bool {
	out := make([]bool, len(cols))
	if ch == nil || ch.Entity == nil {
		return out
	}
	return entityBoolColumns(ch.snapshotFields(), cols)
}

func convertValue(v any) any {
	if val, ok := v.([]byte); ok {
		return string(val)
	}
	return v
}

func databaseBoolColumns(rows *sql.Rows, n int) []bool {
	out := make([]bool, n)
	types, err := rows.ColumnTypes()
	if err != nil {
		return out
	}
	for i := 0; i < len(types) && i < n; i++ {
		out[i] = strings.Contains(strings.ToUpper(types[i].DatabaseTypeName()), "BOOL")
	}
	return out
}

func entityFieldsOf(ent *entity.Entity) []schema.Field {
	if ent == nil {
		return nil
	}
	return ent.GetFields()
}

func databaseBoolColumnsForEntity(rows *sql.Rows, n int, fields []schema.Field, cols []string) []bool {
	out := databaseBoolColumns(rows, n)
	for i, isBool := range entityBoolColumns(fields, cols) {
		if i < len(out) && isBool {
			out[i] = true
		}
	}
	return out
}

func entityBoolColumns(fields []schema.Field, cols []string) []bool {
	out := make([]bool, len(cols))
	if fields == nil {
		return out
	}
	types := make(map[string]schema.FieldType, len(fields))
	for _, field := range fields {
		types[field.Name] = field.Type
	}
	for i, col := range cols {
		out[i] = types[col] == schema.Bool
	}
	return out
}

func convertDatabaseValue(v any, boolean bool) any {
	if !boolean {
		return convertValue(v)
	}
	switch val := v.(type) {
	case bool:
		return val
	case int64:
		return val != 0
	case int32:
		return val != 0
	case int:
		return val != 0
	case float64:
		return val != 0
	case []byte:
		return textIsTrue(string(val))
	case string:
		return textIsTrue(val)
	default:
		return convertValue(v)
	}
}

func textIsTrue(s string) bool {
	s = strings.TrimSpace(s)
	return strings.EqualFold(s, "true") || s == "1"
}

func writeJSONError(w http.ResponseWriter, r *http.Request, code int, reason i18n.Phrase, params ...map[string]any) {
	writeErrorBody(w, r, code, phraseRefusal(r.Context(), code, reason, params...).body())
}

func writeInternalError(w http.ResponseWriter, r *http.Request, format string, args ...any) {
	logf(format, args...)
	writeJSONError(w, r, http.StatusInternalServerError, i18n.StatusPhrase(http.StatusInternalServerError))
}

func writeBadQuery(w http.ResponseWriter, r *http.Request, err error) {
	writeErrJSON(w, r, http.StatusBadRequest, err, reasonInvalidQuery)
}

func writeErrJSON(w http.ResponseWriter, r *http.Request, code int, err error, frame i18n.Phrase) {
	if isHookPanic(err) {
		writeInternalError(w, r, "crud: internal error: %v", err)
		return
	}
	writeErrorBody(w, r, code, errRefusal(r.Context(), code, err, frame).body())
}

func writeErrorBody(w http.ResponseWriter, r *http.Request, code int, body map[string]any) {
	w.Header().Set("Cache-Control", "no-store")
	writeJSONStatus(w, r, handler.ErrorStatus(code), body)
}

func writeJSONStatus(w http.ResponseWriter, r *http.Request, status int, body any) {
	b, err := json.Marshal(body)
	if err != nil {
		writeInternalError(w, r, "crud: encode response: %v", err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	w.Write(b)
	w.Write([]byte("\n"))
}

func generateFieldValue(strategy schema.AutoGenerate) any {
	switch strategy {
	case schema.AutoUUID:
		return generateUUID()
	case schema.AutoTimestamp:
		return schema.FormatTimestamp(time.Now())
	case schema.AutoIncrement:
		return 0
	default:
		return nil
	}
}

func generateUUID() string {
	return uuid.NewV4().String()
}

var _ fmt.Stringer = (*entity.Entity)(nil)
