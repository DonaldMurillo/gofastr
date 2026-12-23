package crud

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/query"
	"github.com/DonaldMurillo/gofastr/core/stream"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/db"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/event"
	"github.com/DonaldMurillo/gofastr/framework/hook"
	"github.com/DonaldMurillo/gofastr/framework/owner"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
	"github.com/DonaldMurillo/gofastr/internal/deepcopy"
)

const (
	eventKeyEntity   = event.DataKeyEntity
	eventKeyTable    = "table"
	eventKeyRecord   = "record"
	eventKeyTenantID = event.DataKeyTenantID
	eventKeyOwnerID  = event.DataKeyOwnerID
	eventKeyVersion  = event.DataKeyVersion
)

// EventOutbox is the transactional outbox CRUD stages lifecycle events to,
// satisfied by *outbox.Outbox. Its consumers receive the raw staged row,
// with no AfterGet pass.
type EventOutbox interface {
	// AppendFor writes an event row through ex; owner is the record's
	// owner id, "" on an entity with no owner field.
	AppendFor(ctx context.Context, ex DBExecutor, owner, eventType string, data any) (string, error)
	// Nudge wakes the relay ahead of its poll interval.
	Nudge()
}

func (ch *CrudHandler) eventData(ctx context.Context, record any) map[string]any {
	data := map[string]any{
		eventKeyEntity: ch.Entity.GetName(),
		eventKeyTable:  ch.Entity.GetTable(),
		eventKeyRecord: ch.withoutCascadeChildren(record),
	}
	if v := ch.Entity.Version; v != "" {
		data[eventKeyVersion] = v
	}
	if ch.Entity.Config.Scope.MultiTenant {
		if tid, ok := ch.recordColumn(record, ch.Entity.Config.TenantColumn()); ok && tid != nil && fmt.Sprint(tid) != "" {
			data[eventKeyTenantID] = fmt.Sprint(tid)
		} else if s, ok := ch.rowStampFor(ctx, record); ok && s.tenant != nil && fmt.Sprint(s.tenant) != "" {
			data[eventKeyTenantID] = fmt.Sprint(s.tenant)
		} else if tid := tenant.GetTenantID(ctx); tid != "" {
			data[eventKeyTenantID] = tid
		}
	}
	if id, ok := ch.eventOwner(ctx, record); ok {
		data[eventKeyOwnerID] = id
	}
	return data
}

func (ch *CrudHandler) eventOwner(ctx context.Context, record any) (string, bool) {
	if ch.Entity.Config.Scope.OwnerField != "" {
		if id, ok := ch.recordColumn(record, ch.Entity.Config.Scope.OwnerField); ok && id != nil {
			return fmt.Sprint(id), true
		} else if s, ok := ch.rowStampFor(ctx, record); ok && s.owner != nil {
			return fmt.Sprint(s.owner), true
		} else if id, ok := owner.Get(ctx); ok {
			return fmt.Sprint(id), true
		}
	}
	return "", false
}

func (ch *CrudHandler) recordColumn(record any, col string) (any, bool) {
	rec, ok := record.(map[string]any)
	if !ok || col == "" {
		return nil, false
	}
	if v, ok := rec[ch.convertKey(col)]; ok {
		return v, true
	}
	v, ok := rec[col]
	return v, ok
}

// withoutCascadeChildren returns a copy of record minus its cascade-written
// relations, leaving the caller's map intact.
func (ch *CrudHandler) withoutCascadeChildren(record any) any {
	row, ok := record.(map[string]any)
	if !ok || ch.Entity == nil {
		return record
	}
	var out map[string]any
	for _, rel := range ch.Entity.Config.Relations {
		if !rel.CascadeWrite {
			continue
		}
		key := ch.convertKey(rel.Name)
		if _, ok := row[key]; !ok {
			continue
		}
		if out == nil {
			out = maps.Clone(row)
		}
		delete(out, key)
	}
	if out == nil {
		return record
	}
	return out
}

// StageEvent writes an entity lifecycle event to the outbox through ch.DB
// and tells the change sink; call it inside the write's transaction.
func (ch *CrudHandler) StageEvent(ctx context.Context, eventType string, record any) error {
	ch.stageChange(ctx, eventType, record)
	if ch.Outbox == nil {
		return nil
	}
	owner, _ := ch.eventOwner(ctx, record)
	_, err := ch.Outbox.AppendFor(ctx, ch.DB, owner, eventType, ch.eventData(ctx, record))
	return err
}

// EmitEvent publishes an entity lifecycle event on the live bus, best
// effort and asynchronously, once the write's transaction has committed,
// and nudges the outbox relay when one is configured.
func (ch *CrudHandler) EmitEvent(ctx context.Context, eventType string, record any) {
	if ch.Events != nil {
		if tx, ok := db.TxFromContext(ctx); ok {
			ch.emitAfterAmbientTx(ctx, tx, eventType, record)
		} else if tx, ok := ch.DB.(*sql.Tx); ok {
			ch.emitAfterAmbientTx(ctx, tx, eventType, record)
		} else {
			publish(ctx, ch.Events, eventType, ch.eventData(ctx, record))
		}
	}
	if ch.Outbox != nil {
		ch.Outbox.Nudge()
	}
}

func publish(ctx context.Context, bus *event.EventBus, eventType string, data any) {
	bus.EmitAsync(subscriberCtx{ctx}, event.Event{Type: eventType, Data: data})
}

// subscriberCtx is a writer's context without the marks put on it for the write.
type subscriberCtx struct{ context.Context }

var markPkgs = []string{
	reflect.TypeFor[subscriberCtx]().PkgPath(), reflect.TypeFor[owner.Extractor]().PkgPath(), reflect.TypeFor[tenant.TenantConfig]().PkgPath(),
}

func (c subscriberCtx) Value(key any) any {
	switch key.(type) {
	case nil, brokeredCallKey, auditRequestKey, auditOperationKey:
	default:
		if slices.Contains(markPkgs, reflect.TypeOf(key).PkgPath()) {
			return nil
		}
	}
	return c.Context.Value(key)
}

func (ch *CrudHandler) eventStreamReauthInterval() time.Duration {
	if ch.EventStreamReauth >= time.Second {
		return ch.EventStreamReauth
	}
	return 30 * time.Second
}

// EventStream returns a handler that serves this entity's created, updated
// and deleted events as Server-Sent Events, one `event: <type>` and
// `data: <Event JSON>` pair each, filtered to the caller's tenant, owner
// and read scope. It answers 401 or 403 when the caller may not read the
// entity, 503 with no event bus, and 429 with Retry-After when the caller
// holds all its stream seats. The caller's authority is re-checked on each
// delivery and every EventStreamReauth, and the stream closes once it is
// refused; a tick it passes writes a heartbeat comment. A client too slow
// for the 32-event buffer loses the oldest.
func (ch *CrudHandler) EventStream() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ownerID, ok := ch.requireStream(w, r)
		if !ok {
			return
		}
		seat, admitted := ch.admitStreamSeat(w, r, ownerID)
		if !admitted {
			return
		}
		defer ch.seatRegistry().release(seat)

		sse := stream.NewSSEWriter(w)
		authz := ch.newStreamAuthz(r)
		queue := newEventQueue()
		filter := ch.streamFilter(ch.streamScope(r, ownerID), authz, queue)
		reauth := time.NewTicker(ch.eventStreamReauthInterval())
		defer reauth.Stop()
		defer ch.subscribeStream(filter)()
		if err := sse.WriteComment("subscribed " + ch.Entity.GetName()); err != nil {
			return
		}
		ch.serveStream(r, seat, sse, authz, queue, reauth.C)
	}
}

// eventStreamBuffer is how many undelivered events one stream holds.
const eventStreamBuffer = 32

// requireStream runs the gates the _events route answers before it opens a
// stream: owner, the session unless the entity is Public, tenant, the read
// permission, then the event bus. ownerID is RequireOwner's.
func (ch *CrudHandler) requireStream(w http.ResponseWriter, r *http.Request) (ownerID any, ok bool) {
	ownerID, ok = ch.RequireOwner(w, r)
	if !ok {
		return nil, false
	}
	if ch.Entity.Config.Scope.OwnerField == "" && !ch.Entity.Config.Exposure.Public {
		if _, ok := handler.GetUser(r.Context()); !ok {
			writeJSONError(w, r, http.StatusUnauthorized, handler.ReasonAuthenticationRequired)
			return nil, false
		}
	}
	if !ch.RequireTenant(w, r) {
		return nil, false
	}
	if !ch.requirePermission(w, r, opRead, "") {
		return nil, false
	}
	if ch.Events == nil {
		writeJSONError(w, r, http.StatusServiceUnavailable, reasonEventBusMissing)
		return nil, false
	}
	return ownerID, true
}

// admitStreamSeat takes a stream seat for the caller or answers 429 with
// Retry-After.
func (ch *CrudHandler) admitStreamSeat(w http.ResponseWriter, r *http.Request, ownerID any) (*streamSeat, bool) {
	rc := http.NewResponseController(w)
	seat, admitted := ch.seatRegistry().admit(
		ch.streamSeatPrincipal(r, ownerID),
		ch.EventStreamSeats, ch.EventStreamSeatOverflow,
		func() { _ = rc.SetWriteDeadline(time.Now()) })
	if !admitted {
		w.Header().Set("Retry-After", "1")
		writeJSONError(w, r, http.StatusTooManyRequests, i18n.ReasonTooManyStreams)
	}
	return seat, admitted
}

// streamScope is what an open stream is scoped to: its entity and version,
// and the caller's tenant and owner where the entity has them.
type streamScope struct {
	entity, version string
	tenant          string
	tenantScoped    bool
	owner           any
	ownerScoped     bool
}

func (ch *CrudHandler) streamScope(r *http.Request, ownerID any) streamScope {
	return streamScope{
		entity:       ch.Entity.GetName(),
		version:      ch.Entity.Version,
		tenant:       tenant.GetTenantID(r.Context()),
		tenantScoped: ch.Entity.Config.Scope.MultiTenant,
		owner:        ownerID,
		ownerScoped:  ch.Entity.Config.Scope.OwnerField != "",
	}
}

// admits reports whether ev is one of this entity's events, at its version,
// inside the caller's tenant, owner and ReadScope; live is the context of
// the stream's last re-check.
func (s streamScope) admits(ch *CrudHandler, live context.Context, ev event.Event) bool {
	data, ok := ev.Data.(map[string]any)
	if !ok {
		return false
	}
	if data[eventKeyEntity] != s.entity || eventVersion(data) != s.version {
		return false
	}
	if s.tenantScoped && s.tenant != "" && data[eventKeyTenantID] != s.tenant {
		return false
	}
	if s.ownerScoped && s.owner != nil && fmt.Sprint(data[eventKeyOwnerID]) != fmt.Sprint(s.owner) {
		return false
	}
	return readScopeUnrestricted(live, ch.Entity) || ch.readScopeAllowsRecord(data[eventKeyRecord])
}

// streamAuthz re-checks the caller of an open stream on each delivery and
// each re-auth tick, keeping the context the next delivery reads from.
type streamAuthz struct {
	ch           *CrudHandler
	r            *http.Request
	tenant       string
	tenantScoped bool
	readPerm     string

	mu   sync.Mutex
	live context.Context
}

func (ch *CrudHandler) newStreamAuthz(r *http.Request) *streamAuthz {
	return &streamAuthz{
		ch:           ch,
		r:            r,
		tenant:       tenant.GetTenantID(r.Context()),
		tenantScoped: ch.Entity.Config.Scope.MultiTenant,
		readPerm:     ch.permissionForOp(opRead),
		live:         r.Context(),
	}
}

// liveCtx is the context of the last held re-check.
func (a *streamAuthz) liveCtx() context.Context {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.live
}

// held re-checks the caller and reports whether the stream may go on.
func (a *streamAuthz) held() bool {
	fresh, ok := handler.RecheckPrincipal(a.r.Context())
	if !ok {
		return false
	}
	if a.tenantScoped && tenant.GetTenantID(fresh) != a.tenant {
		return false
	}
	a.mu.Lock()
	a.live = fresh
	a.mu.Unlock()
	if a.readPerm == "" {
		return true
	}
	return a.ch.accessAllows(fresh, a.readPerm, "")
}

// eventQueue is one stream's bounded event buffer; offer drops the oldest
// event when the buffer is full.
type eventQueue struct {
	mu sync.Mutex
	ch chan event.Event
}

func newEventQueue() *eventQueue {
	return &eventQueue{ch: make(chan event.Event, eventStreamBuffer)}
}

func (q *eventQueue) offer(ev event.Event) {
	q.mu.Lock()
	defer q.mu.Unlock()
	select {
	case q.ch <- ev:
	default:
		select {
		case <-q.ch:
		default:
		}
		q.ch <- ev
	}
}

// streamFilter is the bus filter of one open stream: it queues each event
// the caller is scoped to.
func (ch *CrudHandler) streamFilter(scope streamScope, a *streamAuthz, q *eventQueue) func(context.Context, event.Event) error {
	return func(_ context.Context, ev event.Event) error {
		if scope.admits(ch, a.liveCtx(), ev) {
			q.offer(ev)
		}
		return nil
	}
}

// subscribeStream subscribes filter to the three lifecycle events and
// returns what cancels the subscriptions.
func (ch *CrudHandler) subscribeStream(filter func(context.Context, event.Event) error) (cancel func()) {
	cancels := []func(){
		ch.Events.Subscribe(event.EntityCreated, filter),
		ch.Events.Subscribe(event.EntityUpdated, filter),
		ch.Events.Subscribe(event.EntityDeleted, filter),
	}
	return func() {
		for _, c := range cancels {
			c()
		}
	}
}

// serveStream is the stream's delivery loop: every buffered event and every
// re-auth tick re-checks the caller, and the stream closes once it is
// refused. A tick that holds writes a comment, so a proxy sees traffic on an
// idle stream.
func (ch *CrudHandler) serveStream(r *http.Request, seat *streamSeat, sse *stream.SSEWriter, a *streamAuthz, q *eventQueue, reauth <-chan time.Time) {
	for {
		select {
		case <-r.Context().Done():
			return
		case <-seat.done:
			return
		case <-reauth:
			if !a.held() || sse.WriteComment("heartbeat") != nil {
				return
			}
		case ev := <-q.ch:
			if !a.held() {
				return
			}
			if !ch.deliver(r.WithContext(a.liveCtx()), sse, ev) {
				return
			}
		}
	}
}

// deliver sends ev to the stream's caller as r may see it, and reports
// whether the stream may go on: false once a write fails. An event the
// caller may not see, or one that cannot be encoded, is skipped.
func (ch *CrudHandler) deliver(r *http.Request, sse *stream.SSEWriter, ev event.Event) bool {
	seen, ok := ch.viewEvent(r, ev)
	if !ok {
		return true
	}
	payload, err := json.Marshal(seen)
	if err != nil {
		return true
	}
	return sse.WriteEvent(seen.Type, string(payload)) == nil
}

// viewEvent returns ev as r's caller may see it: withheld when a GET of the
// record would refuse the caller or the caller's ReadScope or
// BeforeList/BeforeGet hooks hide the row, otherwise masked and run through
// AfterGet.
func (ch *CrudHandler) viewEvent(r *http.Request, ev event.Event) (event.Event, bool) {
	data, _ := ev.Data.(map[string]any)
	if !ch.eventReadable(r.Context(), data) {
		return ev, false
	}
	if !readScopeUnrestricted(r.Context(), ch.Entity) {
		if !ch.readScopeAllowsRecord(data[eventKeyRecord]) {
			return ev, false
		}
	}
	if ch.eventHookScopeHides(r, ev) {
		return ev, false
	}
	return ch.redactEventRecord(r, ev), true
}

// eventVersion is the entity version a CRUD event's data names, "" for an
// unversioned entity.
func eventVersion(data map[string]any) string {
	v, _ := data[eventKeyVersion].(string)
	return v
}

// eventReadable runs the gates a GET of the event's record runs before its
// query, including the caller's table read scope, authentication, read
// permission on the record, and the record's owner and tenant.
func (ch *CrudHandler) eventReadable(ctx context.Context, data map[string]any) bool {
	if !access.ScopeAllows(ctx, access.Permission(ch.Entity.GetTable()+":read")) {
		return false
	}
	cfg := ch.Entity.Config
	if cfg.Scope.OwnerField == "" && !cfg.Exposure.Public {
		if _, ok := handler.GetUser(ctx); !ok {
			return false
		}
	}
	id := ""
	if row, ok := data[eventKeyRecord].(map[string]any); ok {
		id, _ = ch.rowID(row)
	}
	if ch.scopeGate(ctx, opRead, id) != nil {
		return false
	}
	if cfg.Scope.OwnerField != "" && !owner.IsCrossOwner(ctx) && !ch.crossOwnerReadGranted(ctx) {
		me, _ := owner.Get(ctx)
		if fmt.Sprint(data[eventKeyOwnerID]) != fmt.Sprint(me) {
			return false
		}
	}
	if cfg.Scope.MultiTenant && !tenant.IsCrossTenant(ctx) {
		if fmt.Sprint(data[eventKeyTenantID]) != tenant.GetTenantID(ctx) {
			return false
		}
	}
	return true
}

// ProjectEvent returns a lifecycle event of this entity as a GET by ctx's
// caller would show its record, the shape the event stream sends: false
// when the caller may not see the row. ctx carries the viewer; one with no
// user is read as an anonymous caller. Whether the entity has a read route
// at all is the caller's to check (App.ProjectEvent does).
func (ch *CrudHandler) ProjectEvent(ctx context.Context, ev event.Event) (event.Event, bool) {
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, "/", nil)
	if err != nil {
		return ev, false
	}
	return ch.viewEvent(r, ev)
}

// eventHookScopeHides reports whether the subscriber's BeforeList or
// BeforeGet scope hides the row ev is about.
func (ch *CrudHandler) eventHookScopeHides(r *http.Request, ev event.Event) bool {
	if ch.Hooks == nil || (len(ch.Hooks.HooksFor(hook.BeforeList)) == 0 && len(ch.Hooks.HooksFor(hook.BeforeGet)) == 0) {
		return false
	}
	data, _ := ev.Data.(map[string]any)
	row, ok := data[eventKeyRecord].(map[string]any)
	if !ok {
		return true
	}
	vals, ok := ch.rowKeyVals(row)
	if !ok {
		return true
	}
	id, _ := ch.rowID(row)
	ctx := r.Context()
	clauses, err := ch.ownBeforeScopes(ctx, r, id, true)
	if err != nil {
		return true
	}
	if len(clauses) == 0 {
		return false
	}
	if ev.Type == event.EntityDeleted && !ch.Entity.Config.Scope.SoftDelete {
		return true
	}
	return beforeScopeHidesKey(ctx, ch.conn(ctx), ch.Entity.GetTable(), ch.keyCols(), vals, clauses)
}

// redactEventRecord returns a copy of ev whose record has been masked and
// run through AfterGet, as a GET would return it.
func (ch *CrudHandler) redactEventRecord(r *http.Request, ev event.Event) event.Event {
	hooked := ch.Hooks != nil && len(ch.Hooks.HooksFor(hook.AfterGet)) > 0
	if !hooked && !ch.hasMasks() {
		return ev
	}
	data, ok := ev.Data.(map[string]any)
	if !ok {
		return ev
	}
	row, ok := data[eventKeyRecord].(map[string]any)
	if !ok {
		return ev
	}
	if ev.Type == event.EntityDeleted {
		return ev
	}

	clone := deepcopy.Map(row)
	id, _ := entity.RowKey(clone, ch.keyCols(), ch.convertKey)
	hctx := context.Background()
	if r != nil {
		hctx = r.Context()
	}
	ch.maskOwn(hctx, clone)
	payload := &hook.GetPayload{Request: r, ID: id, Result: clone}
	if hooked {
		if err := runHooks(ch.Hooks, hookCtx(hctx), hook.AfterGet, payload); err != nil {
			logf("crud: after-get hook failed on %s event; omitting record: %v", ch.Entity.GetName(), err)
			payload.Result = nil
		}
	}

	out := make(map[string]any, len(data))
	maps.Copy(out, data)
	out[eventKeyRecord] = payload.Result
	ev.Data = out
	return ev
}

const ambientTxProbeInterval = 5 * time.Millisecond

var ambientTxProbeTimeout = 2 * time.Minute

var unconfirmedWarnOnce sync.Once

var probeWarnOnce sync.Once

// emitAfterAmbientTx publishes a live-bus event only once the ambient
// transaction tx has committed: through its commit queue when one is on
// ctx, else by waiting for tx to end and checking the write landed.
func (ch *CrudHandler) emitAfterAmbientTx(ctx context.Context, tx *sql.Tx, eventType string, record any) {
	if q, ok := db.CommitQueueFromContext(ctx); ok {
		data := ch.eventData(ctx, record)
		bus := ch.Events
		q.Add(func() {
			publish(ctx, bus, eventType, data)
		})
		return
	}
	base, ok := ch.DB.(*sql.DB)
	id, hasKey := ch.recordPrimaryKey(record)
	if !ok || !hasKey {
		unconfirmedWarnOnce.Do(func() {
			logf("crud: dropping unconfirmed events across all entity types and tables: writes in caller-owned transactions " +
				"with no commit queue " +
				"and no way to confirm they landed; carry the transaction with db.WithTxQueue and drain the queue " +
				"after Commit (see hooks-and-transactions docs)")
		})
		return
	}

	probeWarnOnce.Do(func() {
		logf("crud: a CRUD write joined a caller-owned transaction (db.WithTx with no commit queue); " +
			"its lifecycle event is confirmed by polling the live *sql.Tx, which can race the owner's statements — " +
			"prefer db.WithTxQueue + RunAfterCommit (see hooks-and-transactions docs)")
	})

	data := ch.eventData(ctx, record)
	table := ch.Entity.GetTable()
	pk := ch.keyCols()
	bus := ch.Events
	match := ch.comparableColumns(record)
	softDelete := ch.Entity.Config.Scope.SoftDelete
	if recordMap, ok := record.(map[string]any); ok {
		if recordID, ok := ch.rowID(recordMap); ok {
			softDelete = softDelete && AuditOperationFor(ctx, ch.Entity.GetName(), recordID) != "purge"
		}
	}

	go func() {
		pctx, cancel := context.WithTimeout(context.Background(), ambientTxProbeTimeout)
		defer cancel()
		if !waitTxDone(pctx, tx) {
			logf("crud: dropping %s for %s/%v: ambient transaction still open after %s",
				eventType, table, fmt.Sprint(id...), ambientTxProbeTimeout)
			return
		}

		committed, err := landed(pctx, base, eventType, table, pk, id, match, softDelete)
		if err != nil {
			logf("crud: dropping %s for %s/%v: cannot confirm the ambient transaction committed: %v",
				eventType, table, fmt.Sprint(id...), err)
			return
		}
		if !committed {
			return
		}
		publish(ctx, bus, eventType, data)
	}()
}

// waitTxDone reports true once tx has committed or rolled back, false if
// ctx ends first.
func waitTxDone(ctx context.Context, tx *sql.Tx) bool {
	for {
		res := make(chan error, 1)
		go func() {
			_, err := tx.ExecContext(context.Background(), "SELECT 1")
			res <- err
		}()
		select {
		case err := <-res:
			if errors.Is(err, sql.ErrTxDone) {
				return true
			}
		case <-ctx.Done():
			return false
		}
		select {
		case <-time.After(ambientTxProbeInterval):
		case <-ctx.Done():
			return false
		}
	}
}

// landed reports whether the write an event of eventType describes is
// visible on base.
func landed(ctx context.Context, base *sql.DB, eventType, table string, pk []string, id []any, match map[string]any, softDelete bool) (bool, error) {
	safeTable, err := query.SafeIdent(table)
	if err != nil {
		return false, err
	}
	var where []string
	var args []any
	for i, col := range pk {
		safePK, err := query.SafeIdent(col)
		if err != nil {
			return false, err
		}
		where = append(where, fmt.Sprintf("%s = $%d", query.QuoteFolded(safePK), i+1))
		args = append(args, id[i])
	}
	if eventType == event.EntityUpdated {
		for _, col := range slices.Sorted(maps.Keys(match)) {
			safeCol, err := query.SafeIdent(col)
			if err != nil {
				continue
			}
			if match[col] == nil {
				where = append(where, query.QuoteFolded(safeCol)+" IS NULL")
				continue
			}
			where = append(where, fmt.Sprintf("%s = $%d",
				query.QuoteFolded(safeCol), len(args)+1))
			args = append(args, match[col])
		}
	}
	var n int
	if eventType == event.EntityDeleted && softDelete {
		where = append(where, "deleted_at IS NOT NULL")
	}
	stmt := fmt.Sprintf("SELECT COUNT(*) FROM %s WHERE %s",
		query.QuoteFolded(safeTable), strings.Join(where, " AND "))
	if err := base.QueryRowContext(ctx, stmt, args...).Scan(&n); err != nil {
		return false, err
	}
	if eventType == event.EntityDeleted && !softDelete {
		return n == 0, nil
	}
	return n > 0, nil
}

// comparableColumns maps a record's non-key scalar values, NULL included,
// onto their columns.
func (ch *CrudHandler) comparableColumns(record any) map[string]any {
	m, ok := record.(map[string]any)
	if !ok {
		return nil
	}
	known := map[string]bool{}
	for _, f := range ch.Entity.GetFields() {
		known[f.Name] = true
	}
	out := map[string]any{}
	for key, v := range m {
		col := ch.wireKeyColumn(key)
		if ch.isKeyCol(col) || !known[col] {
			continue
		}
		switch v.(type) {
		case nil:
			out[col] = nil
		case string, bool,
			int, int8, int16, int32, int64,
			uint, uint8, uint16, uint32, uint64,
			float32, float64, time.Time:
			out[col] = v
		}
	}
	return out
}

func (ch *CrudHandler) recordPrimaryKey(record any) ([]any, bool) {
	m, ok := record.(map[string]any)
	if !ok {
		return nil, false
	}
	return ch.rowKeyVals(m)
}
