package entityui

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	appui "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/interactive"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/query"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/core/settle"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/db"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/hook"
	"github.com/DonaldMurillo/gofastr/framework/i18nui"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

const (
	bulkBodyLimit     = 256 << 10
	undoActionBudget  = 2 << 10
	bulkScopeSelected = "selected"
	bulkScopePage     = "page"
	bulkScopeEvery    = "every"
	bulkScopeRecord   = "record"
	bulkScopeDeleted  = "deleted"
	bulkRestoreKey    = "restore"

	// BulkJobLease is how long one RunBulkJob call holds a job between chunks;
	// each chunk renews it.
	BulkJobLease = 5 * time.Minute
	bulkLease    = BulkJobLease
	// BulkResumeGrace is how old an unenqueued bulk job must be before
	// ResumeBulkJobs hands it over again, so a job a confirm still owns is
	// left alone.
	BulkResumeGrace = time.Minute
	// BulkRetention is how long a finished bulk job's row is kept.
	BulkRetention = 30 * 24 * time.Hour
)

type bulkKind int

const (
	bulkDelete bulkKind = iota + 1
	bulkSet
	bulkMove
	bulkRun
	bulkRestore
)

type bulkAction struct {
	key, label, field, move, perm string
	kind                          bulkKind
	value                         any
	app                           Action
}

func bulkSetActions(ctx context.Context, m *meta) []bulkAction {
	var out []bulkAction
	for _, f := range m.fields {
		if !bulkSettable(m, f) {
			continue
		}
		for _, v := range bulkValues(f) {
			var value any = v
			if f.Type == schema.Bool {
				value = v == "true"
			}
			out = append(out, bulkAction{
				key: "set:" + f.Name + ":" + v, kind: bulkSet, field: f.Name, value: value,
				label: i18nui.EntityBulkSet.Text(ctx, map[string]any{"field": m.label(ctx, f.Name), "value": bulkValueLabel(ctx, m, f, v)}),
			})
		}
	}
	return out
}

func (u *UI) bulkActions(ctx context.Context, m *meta) []bulkAction {
	var out []bulkAction
	if m.ch.CanDeleteRecordScoped(ctx, "") {
		out = append(out, bulkAction{key: "delete", kind: bulkDelete, label: i18nui.EntityBulkDelete.Text(ctx)})
	}
	if !m.ch.CanUpdateRecordScoped(ctx, "") {
		return out
	}
	out = append(out, bulkSetActions(ctx, m)...)
	for _, t := range crud.RoutableTransitions(m.states) {
		if holdsExact(ctx, m, t.Permission) {
			name := i18nui.TransitionLabel(ctx, m.tr, m.name, t.Key, t.Label)
			out = append(out, bulkAction{
				key: "move:" + t.Key, kind: bulkMove, move: t.Key, perm: t.Permission,
				label: i18nui.EntityBulkMove.Text(ctx, map[string]any{"move": name}),
			})
		}
	}
	for _, a := range m.ext.Actions {
		if a.Bulk && holdsExact(ctx, m, a.Permission) {
			out = append(out, bulkAction{key: "run:" + a.Key, kind: bulkRun, label: actionLabel(ctx, a), perm: a.Permission, app: a})
		}
	}
	return out
}

func recordActions(ctx context.Context, m *meta) []bulkAction {
	out := make([]bulkAction, len(m.ext.Actions))
	for i, a := range m.ext.Actions {
		out[i] = bulkAction{key: "run:" + a.Key, kind: bulkRun, label: actionLabel(ctx, a), perm: a.Permission, app: a}
	}
	return out
}

func restoreActions(ctx context.Context, m *meta) []bulkAction {
	if !m.e.Config.Scope.SoftDelete {
		return nil
	}
	return []bulkAction{{key: bulkRestoreKey, kind: bulkRestore, label: i18nui.EntityRestore.Text(ctx)}}
}

func actionLabel(ctx context.Context, a Action) string {
	if a.Label.IsZero() {
		return a.Key
	}
	return a.Label.Text(ctx)
}

func holdsExact(ctx context.Context, m *meta, perm string) bool {
	return perm == "" || access.CanResourceExact(ctx, access.Permission(perm), access.Ref{Type: m.name})
}

func bulkSettable(m *meta, f schema.Field) bool {
	if m.locked(f) || m.omitted(f.Name) {
		return false
	}
	return f.Type == schema.Bool || (f.Type == schema.Enum && len(f.Values) > 0)
}

func bulkValues(f schema.Field) []string {
	if f.Type == schema.Bool {
		return []string{"true", "false"}
	}
	return f.Values
}

func bulkValueLabel(ctx context.Context, m *meta, f schema.Field, v string) string {
	if f.Type == schema.Bool {
		if v == "true" {
			return i18nui.EntityYes.Text(ctx)
		}
		return i18nui.EntityNo.Text(ctx)
	}
	return m.valueLabel(ctx, f.Name, v)
}

func findBulkAction(actions []bulkAction, key string) (bulkAction, bool) {
	if i := slices.IndexFunc(actions, func(a bulkAction) bool { return a.key == key }); i >= 0 {
		return actions[i], true
	}
	return bulkAction{}, false
}

func bulkOn(m *meta) bool { return m.hasAPI && !m.d.NoBulk }

type stringList []string

func (l *stringList) UnmarshalJSON(b []byte) error {
	var one string
	if err := json.Unmarshal(b, &one); err == nil {
		*l = stringList{one}
		return nil
	}
	var many []string
	if err := json.Unmarshal(b, &many); err != nil {
		return fmt.Errorf("want a string or a list of strings")
	}
	*l = many
	return nil
}

type bulkBody struct {
	CSRF   string     `json:"_csrf"`
	Action string     `json:"action"`
	Scope  string     `json:"scope"`
	IDs    stringList `json:"ids"`
	Page   stringList `json:"page"`
	Key    string     `json:"key"`
	Query  string     `json:"query"`
	Match  string     `json:"match"`
	// Undo and Back ask for Undo on a delete's toast and name the list it returns to.
	Undo string `json:"undo"`
	Back string `json:"back"`
}

type bulkRefusal struct {
	status int
	reason i18n.Phrase
	params map[string]any
}

func (e *bulkRefusal) Error() string { return e.reason.Format(e.params) }

func refuse(status int, reason i18n.Phrase, params ...map[string]any) error {
	ref := &bulkRefusal{status: status, reason: reason}
	if len(params) > 0 {
		ref.params = params[0]
	}
	return ref
}

func (u *UI) resolveSelection(ctx context.Context, m *meta, body bulkBody) ([]string, error) {
	var ids []string
	switch body.Scope {
	case bulkScopeSelected:
		ids = body.IDs
	case bulkScopePage:
		ids = body.Page
	case bulkScopeEvery:
		return u.everyMatch(ctx, m, body)
	case bulkScopeRecord:
		if ids = dedupeIDs(body.IDs); len(ids) != 1 {
			return nil, refuse(http.StatusUnprocessableEntity, reasonBulkBadScope)
		}
		return u.visibleIDs(ctx, m, ids)
	case bulkScopeDeleted:
		ids = dedupeIDs(body.IDs)
		if len(ids) > InRequestCap {
			return nil, refuse(http.StatusUnprocessableEntity, reasonBulkOverCap, map[string]any{"cap": InRequestCap})
		}
		return u.readIDs(ctx, m, ids, true)
	default:
		return nil, refuse(http.StatusUnprocessableEntity, reasonBulkBadScope)
	}
	ids = dedupeIDs(ids)
	if len(ids) == 0 {
		return nil, refuse(http.StatusUnprocessableEntity, reasonBulkNone)
	}
	if len(ids) > EveryMatchCap {
		return nil, refuse(http.StatusUnprocessableEntity, reasonBulkOverCap, map[string]any{"cap": EveryMatchCap})
	}
	return u.visibleIDs(ctx, m, ids)
}

func (u *UI) visibleIDs(ctx context.Context, m *meta, ids []string) ([]string, error) {
	return u.readIDs(ctx, m, ids, false)
}

func (u *UI) readIDs(ctx context.Context, m *meta, ids []string, deleted bool) ([]string, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := m.listByIDs(ctx, ids, crud.ListOptions{Fields: m.keys, Deleted: deleted})
	if err != nil {
		return nil, err
	}
	found := make(map[string]bool, len(rows))
	for _, row := range rows {
		if id := m.rowID(row); bulkRowReadable(ctx, m, id, row, deleted) {
			found[id] = true
		}
	}
	out := make([]string, 0, len(found))
	for _, id := range ids {
		if found[id] {
			out = append(out, id)
		}
	}
	return out, nil
}

func bulkRowReadable(ctx context.Context, m *meta, id string, row map[string]any, deleted bool) bool {
	if deleted {
		return id != "" && canReadRecord(ctx, m.ch, id) && trashedBeforeGetVisible(ctx, m, id)
	}
	return m.lookupRecord(ctx, id, row) != nil
}

func hookRequest(srcCtx, hookCtx context.Context) *http.Request {
	if req := appui.RequestFromContext(srcCtx); req != nil {
		return req.WithContext(hookCtx)
	}
	req, _ := http.NewRequestWithContext(hookCtx, http.MethodGet, "/", nil)
	return req
}

func trashedBeforeGetVisible(ctx context.Context, m *meta, id string) bool {
	if m.ch.Hooks == nil || len(m.ch.Hooks.HooksFor(hook.BeforeGet)) == 0 {
		return true
	}
	payload := &hook.GetPayload{Request: hookRequest(ctx, ctx), ID: id}
	if err := m.ch.Hooks.ExecuteHooks(ctx, hook.BeforeGet, payload); err != nil {
		return false
	}
	return len(payload.Where) == 0 || trashedMatchesClauses(ctx, m, id, payload.Where)
}

func trashedMatchesClauses(ctx context.Context, m *meta, id string, clauses []hook.WhereClause) bool {
	vals, err := entity.KeyValues(id, m.keys, entity.ValueFields(m.ch.Registry, m.e))
	if err != nil || len(vals) != len(m.keys) {
		return false
	}
	qb := query.Select(m.keys[0]).From(m.e.GetTable()).Where("deleted_at IS NOT NULL")
	for i, k := range m.keys {
		qb.Where(query.QuoteKeyword(k)+" = $1", vals[i])
	}
	for _, c := range clauses {
		qb.Where(c.SQL, c.Args...)
	}
	sqlStr, args := qb.Build()
	conn := trashedDBConn(ctx, m)
	if conn == nil {
		return false
	}
	var hit any
	return conn.QueryRowContext(ctx, sqlStr, args...).Scan(&hit) == nil
}

func trashedDBConn(ctx context.Context, m *meta) crud.DBExecutor {
	if tx, ok := db.TxFromContext(ctx); ok {
		return tx
	}
	if m.ch.DB != nil {
		return m.ch.DB
	}
	if m.e != nil && m.e.DB != nil {
		return m.e.DB
	}
	return nil
}

func filterReadableRows(ctx context.Context, m *meta, rows []map[string]any) []map[string]any {
	out := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		if rec := m.lookupRecord(ctx, m.rowID(row), row); rec != nil {
			out = append(out, rec)
		}
	}
	return out
}

func (u *UI) everyMatch(ctx context.Context, m *meta, body bulkBody) ([]string, error) {
	q, err := url.ParseQuery(body.Query)
	if err != nil || body.Match == "" {
		return nil, refuse(http.StatusUnprocessableEntity, reasonBulkBadScope)
	}
	ids, err := u.matchIDs(ctx, m, body.Key, q)
	if err != nil {
		return nil, err
	}
	if matchDigest(ids) != body.Match {
		return nil, refuse(http.StatusConflict, reasonBulkStale)
	}
	return ids, nil
}

func (u *UI) matchIDs(ctx context.Context, m *meta, key string, q url.Values) ([]string, error) {
	rows, err := u.matchRows(ctx, m, key, q, m.keys, false)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(rows))
	for _, row := range rows {
		if id := m.rowID(row); m.lookupRecord(ctx, id, row) != nil {
			ids = append(ids, id)
		}
	}
	return ids, nil
}

func matchDigest(ids []string) string {
	h := sha256.New()
	for _, id := range slices.Sorted(slices.Values(ids)) {
		fmt.Fprintf(h, "%d:%s,", len(id), id)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// matchRows reads every row the list query q names, in key order, or in the list's order when
// listOrder is set.
func (u *UI) matchRows(ctx context.Context, m *meta, key string, q url.Values, fields []string, listOrder bool) ([]map[string]any, error) {
	if key != "" && !entity.ValidKey(key) {
		return nil, refuse(http.StatusUnprocessableEntity, reasonBulkBadScope)
	}
	s := &listState{m: m, key: key, p: listParamsFor(key), q: q}
	b := &ListBuilder{ui: u, entity: m.name, key: key}
	if err := b.narrow(ctx, s); err != nil {
		return nil, err
	}
	if s.filterBad {
		return nil, refuse(http.StatusUnprocessableEntity, reasonBulkBadFilter)
	}
	where, err := s.predicate(b)
	if err != nil {
		return nil, err
	}
	sorts := m.keySorts()
	if listOrder {
		s.resolveSort(b)
		sorts = append(slices.Clone(s.sorts), sorts...)
	}
	rows, err := m.listRows(ctx, crud.ListOptions{
		Where: where, Filters: s.facetFilters(), Search: s.search, Fields: fields, Sorts: sorts, Limit: EveryMatchCap + 1,
	})
	if err != nil {
		return nil, err
	}
	if len(rows) > EveryMatchCap {
		return nil, refuse(http.StatusUnprocessableEntity, reasonBulkEveryOverCap, map[string]any{"cap": EveryMatchCap})
	}
	return rows, nil
}

func dedupeIDs(ids []string) []string {
	seen, out := make(map[string]bool, len(ids)), make([]string, 0, len(ids))
	for _, id := range ids {
		if id != "" && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out
}

type bulkTally struct{ done, skipped, failed int }

func (t *bulkTally) add(outcomes map[string]string) {
	for _, o := range outcomes {
		switch o {
		case BulkRowDone:
			t.done++
		case BulkRowSkipped:
			t.skipped++
		default:
			t.failed++
		}
	}
}

func (u *UI) runBulk(ctx context.Context, m *meta, act bulkAction, ids []string, run string) map[string]string {
	ctx = crud.WithReadHooks(ctx)
	out := make(map[string]string, len(ids))
	if act.kind == bulkRun {
		u.runAppAction(ctx, m, act, ids, run, out)
		return out
	}
	for _, id := range ids {
		out[id] = u.runOne(ctx, m, act, id)
	}
	return out
}

func mayRun(ctx context.Context, m *meta, act bulkAction, id string) bool {
	return mayRunAction(ctx, m, act, id) && inWriteOwnerScope(ctx, m, id)
}

func mayRunAction(ctx context.Context, m *meta, act bulkAction, id string) bool {
	return m.ch.CanUpdateRecordScoped(ctx, id) &&
		(act.perm == "" || access.CanResourceExact(ctx, access.Permission(act.perm), access.Ref{Type: m.name, ID: id}))
}

func (u *UI) runOne(ctx context.Context, m *meta, act bulkAction, id string) string {
	ctx = crud.WithReadHooks(ctx)
	var err error
	switch act.kind {
	case bulkDelete:
		if !m.ch.CanDeleteRecordScoped(ctx, id) || !inWriteOwnerScope(ctx, m, id) {
			return BulkRowSkipped
		}
		err = m.ch.DeleteOne(ctx, id)
	case bulkSet:
		if !mayRun(ctx, m, act, id) {
			return BulkRowSkipped
		}
		_, err = m.ch.UpdateOne(ctx, id, map[string]any{act.field: act.value})
	case bulkMove:
		if !mayRun(ctx, m, act, id) {
			return BulkRowSkipped
		}
		_, err = m.ch.RunTransition(ctx, id, act.move)
		if _, conflict := errors.AsType[*crud.TransitionConflictError](err); conflict {
			return BulkRowSkipped
		}
	case bulkRestore:
		err = m.ch.RestoreOne(ctx, id)
		if errors.Is(err, crud.ErrForbidden) || crud.IsNotFound(err) || errors.Is(err, crud.ErrNotSoftDeleted) {
			return BulkRowSkipped
		}
	}
	if err != nil {
		slog.WarnContext(ctx, "entityui: bulk record failed", "entity", m.name, "action", act.key, "error", err)
		return BulkRowFailed
	}
	return BulkRowDone
}

func (u *UI) runAppAction(ctx context.Context, m *meta, act bulkAction, ids []string, run string, out map[string]string) {
	owned := writeOwnedIDs(ctx, m, ids)
	allowed := make([]string, 0, len(ids))
	for _, id := range ids {
		if (owned != nil && !owned[id]) || !mayRunAction(ctx, m, act, id) {
			out[id] = BulkRowSkipped
		} else {
			allowed = append(allowed, id)
		}
	}
	if len(allowed) == 0 {
		return
	}
	outcome := BulkRowDone
	if !runAction(ctx, m.name, act.app, ActionContext{Entity: m.name, IDs: allowed, Crud: m.ch, Run: run}) {
		outcome = BulkRowFailed
	}
	for _, id := range allowed {
		out[id] = outcome
	}
}

func runAction(ctx context.Context, entityName string, a Action, actx ActionContext) (ok bool) {
	defer func() {
		if r := recover(); r != nil {
			//gofastr:allow(recoverlog) logs only the panic value's type: its text may carry record contents
			slog.ErrorContext(ctx, "entityui: action panicked", "entity", entityName, "action", a.Key, "panic", fmt.Sprintf("%T", r))
			ok = false
		}
	}()
	if err := a.Run(asCaller(ctx), actx); err != nil {
		slog.ErrorContext(ctx, "entityui: action failed", "entity", entityName, "action", a.Key, "error", err)
		return false
	}
	return true
}

func (u *UI) bulkHost() BulkHost {
	bh, _ := u.host.(BulkHost)
	return bh
}

func (u *UI) bulkStore() BulkStore {
	if bh := u.bulkHost(); bh != nil {
		return bh.BulkStore()
	}
	return nil
}

func (u *UI) auditBulk(ctx context.Context, m *meta, runID, action, creator string, count int, t bulkTally, status string) error {
	bh := u.bulkHost()
	if bh == nil {
		return nil
	}
	ctx, cancel := settle.Context(ctx)
	defer cancel()
	detail := map[string]any{
		"action": action, "count": count, "status": status,
		"done": t.done, "skipped": t.skipped, "failed": t.failed,
	}
	if creator != "" {
		detail["creator"] = creator
	}
	return bh.AuditEvent(ctx, m.name, "bulk", runID, detail)
}

func newRunID() string { return strings.ToLower(rand.Text()) }

// BulkHandler serves POST <api>/_bulk: the bulk bar's form RPC and the
// record header's actions (scope "record"). It answers 404 for an entity
// with no write routes or a list scope under Display.NoBulk; 415, 413 or
// 400 for a body that is not JSON, too large or malformed; the list
// route's refusal for a caller who may not read; 403 for an action not
// offered; 422 naming what to fix; else 200 with the counts or 202 queued.
func (u *UI) BulkHandler(entityName string) http.Handler {
	return u.fetchPostHandler(func(w http.ResponseWriter, r *http.Request) { u.serveBulk(w, r, entityName) })
}

func (u *UI) serveBulk(w http.ResponseWriter, r *http.Request, entityName string) {
	ctx, m, body, ok := u.decodeBulkRequest(w, r, entityName)
	if !ok {
		return
	}
	if body.Scope == bulkScopeDeleted && !canReadTrashed(ctx) {
		writeBulkError(w, r, http.StatusUnauthorized, handler.ReasonAuthenticationRequired)
		return
	}
	act, ok := u.bulkActionForScope(ctx, m, body)
	if !ok {
		writeBulkError(w, r, http.StatusForbidden, reasonBulkUnknown)
		return
	}
	ids, err := u.resolveSelection(ctx, m, body)
	if err == nil && len(ids) == 0 {
		err = refuse(http.StatusUnprocessableEntity, reasonBulkNone)
	}
	if err != nil {
		writeBulkRefusal(ctx, w, r, m, "entityui: bulk selection", err)
		return
	}
	if len(ids) > InRequestCap {
		u.queueBulk(ctx, w, r, m, act, body, ids)
		return
	}
	u.executeBulkSync(ctx, w, r, m, act, body, ids)
}

func (u *UI) decodeBulkRequest(w http.ResponseWriter, r *http.Request, entityName string) (context.Context, *meta, bulkBody, bool) {
	m, err := u.meta(entityName)
	if err != nil || !m.hasAPI {
		writeStatusError(w, r, http.StatusNotFound)
		return nil, nil, bulkBody{}, false
	}
	ctx := m.withTranslator(r.Context())
	if !requireRead(w, r, ctx, m) {
		return nil, nil, bulkBody{}, false
	}
	if !handler.IsJSONContentType(r.Header.Get("Content-Type")) {
		writeBulkError(w, r, http.StatusUnsupportedMediaType, i18n.ReasonJSONMediaType)
		return nil, nil, bulkBody{}, false
	}
	var body bulkBody
	if !decodeBody(w, r, bulkBodyLimit, &body) {
		return nil, nil, bulkBody{}, false
	}
	if body.Scope != bulkScopeRecord && !bulkOn(m) {
		writeStatusError(w, r, http.StatusNotFound)
		return nil, nil, bulkBody{}, false
	}
	return ctx, m, body, true
}

func (u *UI) bulkActionForScope(ctx context.Context, m *meta, body bulkBody) (bulkAction, bool) {
	offered := u.bulkActions
	switch body.Scope {
	case bulkScopeRecord:
		offered = recordActions
	case bulkScopeDeleted:
		offered = restoreActions
	}
	return findBulkAction(offered(ctx, m), body.Action)
}

func (u *UI) executeBulkSync(ctx context.Context, w http.ResponseWriter, r *http.Request, m *meta, act bulkAction, body bulkBody, ids []string) {
	runID := newRunID()
	restorable := restorableIDs(ctx, m, act, body, ids)
	outcomes := u.runBulk(ctx, m, act, ids, runID)
	var t bulkTally
	t.add(outcomes)
	if err := u.auditBulk(ctx, m, runID, act.key, "", len(ids), t, BulkDone); err != nil {
		slog.ErrorContext(ctx, "entityui: bulk audit row", "entity", m.name, "run", runID, "error", err)
	}
	if body.Scope == bulkScopeRecord {
		answerRecordAction(w, r, runID, t)
		return
	}
	variant := ui.StatusSuccess
	if t.failed > 0 {
		variant = ui.StatusWarning
	}
	ui.AddToast(w, ui.ToastTrigger{Variant: variant, TTL: 6000, Title: bulkToast(ctx, m, act, t),
		Action: bulkUndo(ctx, m, ids, outcomes, restorable, body.Back)})
	writeBulkJSON(w, http.StatusOK, map[string]any{"run": runID, "done": t.done, "skipped": t.skipped, "failed": t.failed})
}

func restorableIDs(ctx context.Context, m *meta, act bulkAction, body bulkBody, ids []string) map[string]bool {
	if act.kind != bulkDelete || body.Undo != "1" || !m.e.Config.Scope.SoftDelete {
		return nil
	}
	restorable := make(map[string]bool, len(ids))
	for _, id := range ids {
		if canUpdate(ctx, m, id) {
			restorable[id] = true
		}
	}
	return restorable
}

func bulkToast(ctx context.Context, m *meta, act bulkAction, t bulkTally) string {
	key := i18nui.EntityBulkUpdated
	switch act.kind {
	case bulkDelete:
		key = i18nui.EntityBulkDeleted
	case bulkRestore:
		key = i18nui.EntityBulkRestored
	case bulkRun:
		key = i18n.Phrase{}
	}
	if key.IsZero() || t.skipped > 0 || t.failed > 0 {
		return i18nui.EntityBulkDone.Text(ctx, map[string]any{"done": t.done, "skipped": t.skipped, "failed": t.failed})
	}
	return key.Text(ctx, map[string]any{"count": t.done, "entity": m.noun(ctx, t.done != 1)})
}

func bulkUndo(ctx context.Context, m *meta, ids []string, outcomes map[string]string, restorable map[string]bool, back string) *interactive.ToastAction {
	back, ok := scrubBackPath(back)
	if !ok || len(restorable) == 0 {
		return nil
	}
	var undo []string
	for _, id := range ids {
		if outcomes[id] == BulkRowDone && restorable[id] {
			undo = append(undo, id)
		}
	}
	if len(undo) == 0 {
		return nil
	}
	body, err := json.Marshal(map[string]any{"action": bulkRestoreKey, "scope": bulkScopeDeleted, "ids": undo})
	if err != nil {
		return nil
	}
	a := interactive.NewToastAction(i18nui.EntityUndo.Text(ctx),
		interactive.Post(m.api+"/_bulk").WithBody(string(body)).
			OnSuccess(interactive.Navigate(back)).
			OnErrorToast(i18nui.EntityRestoreFailed.Text(ctx)))
	if enc, err := json.Marshal(a); err != nil || len(enc) > undoActionBudget {
		return nil
	}
	return a
}

func answerRecordAction(w http.ResponseWriter, r *http.Request, runID string, t bulkTally) {
	switch {
	case t.done == 1:
		writeBulkJSON(w, http.StatusOK, map[string]any{"run": runID, "done": 1, "skipped": 0, "failed": 0})
	case t.skipped == 1:
		writeBulkError(w, r, http.StatusForbidden, reasonBulkUnknown)
	default:
		writeBulkError(w, r, http.StatusInternalServerError, reasonBulkFailed)
	}
}

func (u *UI) queueBulk(ctx context.Context, w http.ResponseWriter, r *http.Request, m *meta, act bulkAction, body bulkBody, ids []string) {
	store := u.bulkStore()
	if u.ext.Jobs == nil || store == nil {
		writeBulkError(w, r, http.StatusUnprocessableEntity, reasonBulkOverCap, map[string]any{"cap": InRequestCap})
		return
	}
	if _, scoped := access.HeldScopes(ctx); scoped {
		writeBulkError(w, r, http.StatusForbidden, reasonBulkNeedsSession)
		return
	}
	creator := access.UserID(ctx)
	if creator == "" {
		writeBulkError(w, r, http.StatusUnprocessableEntity, reasonBulkNeedsUser, map[string]any{"cap": InRequestCap})
		return
	}
	sum := sha256.Sum256([]byte(body.Scope + "\x00" + body.Key + "\x00" + body.Query))
	job := BulkJob{
		ID: newRunID(), Entity: m.name, Action: act.key, Count: len(ids),
		Creator: creator, Tenant: tenant.GetTenantID(ctx), FilterHash: hex.EncodeToString(sum[:]), Status: BulkQueued,
	}
	job.Key = runKey(job, ids)
	held, err := store.Create(ctx, job, ids)
	if err != nil {
		slog.ErrorContext(ctx, "entityui: bulk snapshot", "entity", m.name, "error", err)
		writeBulkError(w, r, http.StatusInternalServerError, reasonBulkFailed)
		return
	}
	if held.ID == job.ID {
		if err := u.enqueueJob(ctx, job); err != nil {
			slog.ErrorContext(ctx, "entityui: bulk enqueue", "entity", m.name, "job", job.ID, "error", err)
			u.abandonJob(ctx, store, m, job)
			writeBulkError(w, r, http.StatusInternalServerError, reasonBulkFailed)
			return
		}
		if err := store.Enqueued(ctx, job.ID); err != nil {
			slog.WarnContext(ctx, "entityui: bulk enqueued mark", "entity", m.name, "job", job.ID, "error", err)
		}
	}
	ui.AddToast(w, ui.ToastTrigger{Variant: ui.StatusInfo, TTL: 6000, Title: i18nui.EntityBulkQueued.Text(ctx, map[string]any{
		"count": held.Count, "entity": m.plural(ctx),
	})})
	writeBulkJSON(w, http.StatusAccepted, map[string]any{"job": held.ID, "count": held.Count})
}

func (u *UI) abandonJob(ctx context.Context, store BulkStore, m *meta, job BulkJob) {
	ctx, cancel := settle.Context(ctx)
	defer cancel()
	runner, now := newRunID(), u.now()
	ok, err := store.Claim(ctx, job.ID, runner, now, now.Add(bulkLease))
	if err == nil && ok {
		err = store.Finish(ctx, job.ID, runner, BulkStopped, now)
	}
	if err != nil {
		slog.ErrorContext(ctx, "entityui: bulk stop", "entity", m.name, "job", job.ID, "error", err)
	}
}

func runKey(job BulkJob, ids []string) string {
	h := sha256.New()
	for _, part := range []string{job.Creator, job.Tenant, job.Entity, job.Action, matchDigest(ids)} {
		fmt.Fprintf(h, "%d:%s,", len(part), part)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func (u *UI) finishBulkJob(ctx, actor context.Context, store BulkStore, m *meta, job BulkJob, runner, status string) error {
	counts, err := store.Tally(ctx, job.ID)
	if err != nil {
		return err
	}
	t := bulkTally{done: counts[BulkRowDone], skipped: counts[BulkRowSkipped], failed: counts[BulkRowFailed]}
	if err := u.auditBulk(actor, m, job.ID, job.Action, job.Creator, job.Count, t, status); err != nil {
		return fmt.Errorf("entityui: bulk audit row: %w", err)
	}
	return store.Finish(ctx, job.ID, runner, status, u.now())
}

func (u *UI) runBulkChunk(ctx context.Context, store BulkStore, m *meta, job BulkJob, runner string, ids []string) (done bool, err error) {
	cctx, perr := u.jobPrincipal(ctx, job)
	if len(ids) == 0 {
		if perr != nil {
			cctx = ctx
		}
		return true, u.finishBulkJob(ctx, cctx, store, m, job, runner, BulkDone)
	}
	if perr != nil {
		slog.WarnContext(ctx, "entityui: bulk job stopped: creator context", "entity", m.name, "job", job.ID, "error", perr)
		return true, u.finishBulkJob(ctx, ctx, store, m, job, runner, BulkStopped)
	}
	if !bulkOn(m) || !canRead(cctx, m.ch) {
		fctx, cancel := settle.Context(ctx)
		defer cancel()
		actx, acancel := settle.Context(cctx)
		defer acancel()
		return true, u.finishBulkJob(fctx, actx, store, m, job, runner, BulkStopped)
	}
	act, ok := findBulkAction(u.bulkActions(cctx, m), job.Action)
	if !ok {
		slog.WarnContext(ctx, "entityui: bulk job stopped: action no longer offered", "entity", m.name, "job", job.ID)
		fctx, cancel := settle.Context(ctx)
		defer cancel()
		actx, acancel := settle.Context(cctx)
		defer acancel()
		return true, u.finishBulkJob(fctx, actx, store, m, job, runner, BulkStopped)
	}
	visible, err := u.visibleIDs(cctx, m, ids)
	if err != nil {
		return false, err
	}
	outcomes := u.runBulk(cctx, m, act, visible, job.ID)
	for _, rid := range ids {
		if _, ran := outcomes[rid]; !ran {
			outcomes[rid] = BulkRowSkipped
		}
	}
	settleCtx, cancel := settle.Context(ctx)
	err = store.Settle(settleCtx, job.ID, runner, outcomes)
	cancel()
	return false, err
}

func (u *UI) claimBulkLease(ctx context.Context, store BulkStore, id, runner string) (bool, error) {
	now := u.now()
	held, err := store.Claim(ctx, id, runner, now, now.Add(bulkLease))
	if err != nil || held {
		return held, err
	}
	cur, err := store.Job(ctx, id)
	if err != nil {
		return false, err
	}
	if cur.Status != BulkQueued {
		return false, nil
	}
	return false, ErrBulkJobBusy
}

func (u *UI) releaseBulkLease(ctx context.Context, store BulkStore, m *meta, id, runner string) {
	now := u.now()
	rctx, cancel := settle.Context(ctx)
	defer cancel()
	if _, rerr := store.Claim(rctx, id, runner, now, now); rerr != nil {
		slog.WarnContext(ctx, "entityui: bulk lease release", "entity", m.name, "job", id, "error", rerr)
	}
}

func (u *UI) runBulkLoop(ctx context.Context, store BulkStore, m *meta, job BulkJob, runner string) (held bool, err error) {
	for {
		if held, err = u.claimBulkLease(ctx, store, job.ID, runner); err != nil || !held {
			return held, err
		}
		ids, err := store.Pending(ctx, job.ID, InRequestCap)
		if err != nil {
			return held, err
		}
		if done, err := u.runBulkChunk(ctx, store, m, job, runner, ids); done || err != nil {
			return held, err
		}
	}
}

// RunBulkJob runs the queued bulk job id under its lease, in chunks of
// InRequestCap, each re-read and re-gated under the creator's rebuilt
// context. A finished or stopped job answers nil; a held lease
// ErrBulkJobBusy, a lost one ErrBulkLeaseLost.
func (u *UI) RunBulkJob(ctx context.Context, id string) (err error) {
	store := u.bulkStore()
	if u.ext.Jobs == nil || store == nil {
		return fmt.Errorf("entityui: RunBulkJob needs Extensions.Jobs and a host that keeps snapshots")
	}
	job, err := store.Job(ctx, id)
	if err != nil || job.Status != BulkQueued {
		return err
	}
	m, err := u.meta(job.Entity)
	if err != nil {
		return err
	}
	runner := newRunID()
	held, err := u.runBulkLoop(ctx, store, m, job, runner)
	if err != nil && held && !errors.Is(err, ErrBulkLeaseLost) {
		u.releaseBulkLease(ctx, store, m, id, runner)
	}
	return err
}

// ResumeBulkJobs hands the JobRunner every queued job older than grace
// that was never marked enqueued or whose lease expired, and reports how many.
func (u *UI) ResumeBulkJobs(ctx context.Context, grace time.Duration) (int, error) {
	store := u.bulkStore()
	if u.ext.Jobs == nil || store == nil {
		return 0, fmt.Errorf("entityui: ResumeBulkJobs needs Extensions.Jobs and a host that keeps snapshots")
	}
	if grace < 0 {
		return 0, fmt.Errorf("entityui: ResumeBulkJobs: grace %v is negative", grace)
	}
	jobs, err := store.Unenqueued(ctx, u.now().Add(-grace))
	if err != nil {
		return 0, err
	}
	for i, job := range jobs {
		if err := u.enqueueJob(ctx, job); err != nil {
			return i, fmt.Errorf("entityui: resume bulk job %s: %w", job.ID, err)
		}
		if err := store.Enqueued(ctx, job.ID); err != nil {
			return i, err
		}
	}
	return len(jobs), nil
}

// PruneBulkJobs deletes the jobs that finished more than keep ago, and
// reports how many.
func (u *UI) PruneBulkJobs(ctx context.Context, keep time.Duration) (int, error) {
	store := u.bulkStore()
	if store == nil {
		return 0, fmt.Errorf("entityui: PruneBulkJobs needs a host that keeps snapshots")
	}
	if keep < 0 {
		return 0, fmt.Errorf("entityui: PruneBulkJobs: keep %v is negative", keep)
	}
	return store.Prune(ctx, u.now().Add(-keep))
}

func writeBulkJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		slog.Debug("entityui: bulk response write", "error", err)
	}
}

func writeBulkError(w http.ResponseWriter, r *http.Request, status int, reason i18n.Phrase, params ...map[string]any) {
	status = handler.ErrorStatus(status)
	writeBulkJSON(w, status, handler.ErrorBody(status, reason.Text(r.Context(), params...), reason.Code()))
}

func writeStatusError(w http.ResponseWriter, r *http.Request, status int) {
	writeBulkError(w, r, status, i18n.StatusPhrase(status))
}

// writeBulkRefusal answers err on the bulk envelope: a *bulkRefusal
// with its own status, anything else logged under label and answered
// with the generic 500 bulk failure.
func writeBulkRefusal(ctx context.Context, w http.ResponseWriter, r *http.Request, m *meta, label string, err error) {
	if ref, ok := errors.AsType[*bulkRefusal](err); ok {
		writeBulkError(w, r, ref.status, ref.reason, ref.params)
		return
	}
	slog.ErrorContext(ctx, label, "entity", m.name, "error", err)
	writeBulkError(w, r, http.StatusInternalServerError, reasonBulkFailed)
}

// refuseCrossSitePost answers a cross-site request with the 403 reason its
// handler names, and reports whether it did.
func refuseCrossSitePost(w http.ResponseWriter, r *http.Request, reason i18n.Phrase) bool {
	if !handler.IsCrossSiteRequest(r) {
		return false
	}
	writeBulkError(w, r, http.StatusForbidden, reason)
	return true
}

// refuseCrossSiteFetch is refuseCrossSitePost for fetch-only JSON endpoints,
// refusing a bare Origin: null with no Fetch Metadata too.
func refuseCrossSiteFetch(w http.ResponseWriter, r *http.Request, reason i18n.Phrase) bool {
	if !handler.IsCrossSiteRequestStrict(r) {
		return false
	}
	writeBulkError(w, r, http.StatusForbidden, reason)
	return true
}

func postOnlyHandler(serve func(http.ResponseWriter, *http.Request)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			writeStatusError(w, r, http.StatusMethodNotAllowed)
			return
		}
		serve(w, r)
	})
}

func postFormHandler(reason i18n.Phrase, serve func(http.ResponseWriter, *http.Request)) http.Handler {
	return postOnlyHandler(func(w http.ResponseWriter, r *http.Request) {
		if refuseCrossSitePost(w, r, reason) {
			return
		}
		serve(w, r)
	})
}

// fetchPostHandler wraps a fetch-only JSON endpoint: it answers 405 with
// Allow: POST to another method and 403 to a cross-site request before
// serve reads anything, and sends Cache-Control: no-store.
func (u *UI) fetchPostHandler(serve func(http.ResponseWriter, *http.Request)) http.Handler {
	return postOnlyHandler(func(w http.ResponseWriter, r *http.Request) {
		if refuseCrossSiteFetch(w, r, reasonAccessDenied) {
			return
		}
		serve(w, r)
	})
}

func (u *UI) enqueueJob(ctx context.Context, job BulkJob) (err error) {
	defer func() {
		if recover() != nil {
			err = errors.New("entityui: the job runner's Enqueue panicked")
		}
	}()
	return u.ext.Jobs.Enqueue(ctx, job)
}

func (u *UI) jobPrincipal(ctx context.Context, job BulkJob) (c context.Context, err error) {
	defer func() {
		if recover() != nil {
			c, err = nil, errors.New("entityui: the job runner's Principal panicked")
		}
	}()
	return u.ext.Jobs.Principal(ctx, job)
}
