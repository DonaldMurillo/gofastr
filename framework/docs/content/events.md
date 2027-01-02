# Entity events

Every CRUD-enabled entity emits structured lifecycle events (`entity.created`, `entity.updated`, and `entity.deleted` — state transitions emit `entity.updated`) both in-process in Go and over a per-entity SSE endpoint (`GET /<table>/_events`).

> **Remember the reactivity ladder:** for UI freshness, prefer `data-cui-poll` before reaching for SSE. When you do need sub-second push in the browser, subscribe through the single `/__gofastr/sse` bus rather than opening ad-hoc `EventSource` connections per widget — see [Reactivity](reactivity.md).

## Subscribing in Go

Register in-process subscribers on `app.Events` or through the generated typed wrappers in `entities/events.go` (each returns an unsubscribe `func()`):

```go
unsub := entities.OnOrdersCreated(app, func(ctx context.Context, order *entities.Orders) error {
	// enqueue email, update projection, etc.
	return nil
})
defer unsub()
```

Delivery semantics:
- **Post-commit only:** events fire only after the database write commits. A rolled-back transaction emits nothing. For a caller-owned `*sql.Tx`, attach a commit queue with `db.WithTxQueue` and drain it after `Commit`; without one, the probe drops and logs an event whenever the row no longer matches after the transaction ends (see [Transactions & `App.InTx`](hooks-and-transactions.md#transactions--appintx)).
- **Non-blocking:** subscribers receive committed notifications without holding open the SQL transaction. Their `ctx` has the values of the writer's, such as its user and tenant, but not its transaction, deadline or cancellation, and none of the marks the writer set for its own calls, such as `crud.WithServerWrites`, `crud.WithElevation`, `crud.WithReadHooks` or `owner.AllowCrossOwner`. A subscriber that needs one sets it itself. Keep handlers fast or hand off heavy work to `battery/queue`.
- **Multi-replica & durable delivery:** by default the event bus is in-process. Attach `framework.WithFanout(...)` to broadcast live events across replicas, or `framework.WithOutbox(...)` + `framework.WithOutboxConsumer(...)` for transactional, restart-safe delivery (see [Scaling](scaling.md), [Queue](queue.md), and [Webhooks](webhooks.md)).
- **Panic and error scrubbing:** `EmitStrict` scrubs recovered subscriber panics through `textsafe.Recovered`; durable outbox consumers log panics via `textsafe.LogRecovered`, record a type-only error in `last_error` without the panic payload, and scrub control and invisible codepoints from stored delivery errors.

If an outbox consumer panics, the stored delivery error includes the panic type and omits the value. The operator log includes the panic value and stack. Keep sensitive event data out of panic values and returned errors.

On shutdown, an app with fanout stops the event bridge: it unsubscribes from the fanout, stops tapping the bus, and waits for the publish in flight, but only until the drain context ends. Then `Shutdown` reports `event bridge stop abandoned after the drain deadline` wrapping the context error and runs the remaining stop hooks. The event whose publish was in flight is not cancelled: it keeps running in the background, bounded by the bridge's 5-second publish timeout when the fanout backend honors its context. It may still reach other replicas, or be lost if the process exits first. Events still queued behind it may be dropped, as on any lossy fanout lane; use `framework.WithOutbox(...)` for delivery that survives shutdown. A standalone `event.AttachFanout` stop waits for the publisher with no deadline.

## Event data and the read shape

A CRUD event's `Data` is a map with the entity name (`event.DataKeyEntity`, `"entity"`), its version when the entity is versioned (`event.DataKeyVersion`, `"entityVersion"`, the route group prefix such as `"/v2"`), its table (`"table"`), the record (`"record"`), and, when the entity has them, the record's owner (`event.DataKeyOwnerID`, `"ownerId"`) and tenant (`event.DataKeyTenantID`, `"tenantId"`), both as strings.

The record is the stored row: Hidden fields are already gone, but Mask fields are not masked and no AfterGet hook has run. Before handing a record to someone outside the app, pass the event through `app.ProjectEvent(ctx, ev)` (or `crud.CrudHandler.ProjectEvent`). It returns the event as a GET of the record by `ctx`'s caller would show it, and `false` when a GET would refuse that caller: no read route (`App.ProjectEvent` refuses an entity whose CRUD routes are not mounted, such as `Exposure.CRUD` off or an app with no database), no signed-in user on an entity that is not `Public`, a scoped token or embed grant without `<table>:read` (even for a public entity), no `Access.Read` permission on the record, another owner's record on an `OwnerField` entity (unless the caller holds `Scope.CrossOwnerRead`), another tenant's on a `MultiTenant` entity, or a row the ReadScope or BeforeList/BeforeGet hooks hide. Otherwise Mask fields are masked and AfterGet runs. A `ctx` with no user is read as an anonymous caller. `App.ProjectEvent` reads the record with the config of the version the event names and refuses one it cannot resolve; an event that is not a CRUD lifecycle event passes unchanged. The HTTP stream below sends each subscriber the same view. `battery/webhook` uses it for users' own webhooks (see [Webhooks](webhooks.md)). For an entity with CRUD routes off, project through a Reader instead: `Reader.ProjectEvent` applies the same view to its own entity, mounted or not, once the entity sets `Exposure.Reader` (see [Scoped reads](hooks-and-transactions.md#scoped-reads-appreader)).

## HTTP event stream (`GET /<table>/_events`)

External consumers, CLIs, and local tools can subscribe to `GET /<table>/_events` (`text/event-stream`):

- **Auth & scoping:** the stream enforces the entity's `Exposure.Access.Read` (on each record, so a Decider is asked about it), `Scope.OwnerField`, `Scope.MultiTenant`, and `ReadScope`. A subscriber only receives events for rows it is allowed to read.
- **Versions:** a versioned entity's stream (`/v2/<table>/_events`) carries only events written through that version, and the unversioned stream only unversioned ones, so each record is shown with the config of the version that wrote it.
- **Hidden fields stripped:** `Hidden` columns never appear in SSE payloads.
- **Event payload:** each SSE message carries the event type (`entity.created`, `entity.updated`, `entity.deleted`), entity name, record ID, and sanitized record JSON (using the mount's JSON wire casing). The stream does not apply query-string filters.
- **Backpressure & heartbeats:** each subscriber has a 32-event buffer; if a slow client falls behind, the oldest queued events are dropped rather than stalling writers. A `: heartbeat` comment every 30 seconds (`CrudHandler.WithEventStreamReauth` changes it) keeps proxies from dropping an idle connection.

## Live data instead of a browser event stream

To keep a page current as records change, use [Live data](live-data.md) rather than piping `_events` into the browser. CRUD writes stage a live change in the same transaction as their event; the page learns only which of its regions went stale and reads them back as its viewer, so the masks, owner and tenant scopes of a GET apply without projecting each event.

## Common mistakes

- **Opening multiple `EventSource` connections from browser UI widgets:** use `data-cui-poll` for passive freshness or the shared `/__gofastr/sse` bus for live push (see [Reactivity](reactivity.md)).
- **Relying on the default in-process bus for durable or multi-replica workflows:** add `framework.WithOutbox` for restart-safe delivery, `framework.WithFanout` for cross-replica broadcast, or `battery/queue` for background work.
- **Doing slow network I/O synchronously inside an event subscriber:** offload slow calls (emails, webhooks, LLM calls) to a background job so event dispatch stays fast.
- **Expecting events from rolled-back transactions:** events fire after commit, never before.
