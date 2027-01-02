# Hooks & transactions

Entity lifecycle hooks run inside the same database transaction as the write they observe. Returning an error from a `Before*` hook cancels the operation; returning an error from an `After*` hook rolls back the transaction. That keeps audit logs, denormalizations, and side-effect SQL atomic with the write.

## Hook points

| Constant | Fires | `data` argument |
|---|---|---|
| `BeforeCreate` | Before schema validation and `INSERT` | `map[string]any` (mutable body) |
| `AfterCreate` | After `INSERT`, before tx commit | `map[string]any` (response record) |
| `BeforeUpdate` | Before schema validation and `UPDATE` | `map[string]any` (mutable patch) |
| `AfterUpdate` | After `UPDATE`, before tx commit | `map[string]any` (response record) |
| `BeforeDelete` | Before `DELETE` / soft-delete | `string` (record ID) |
| `AfterDelete` | After `DELETE`, before tx commit | `string` (record ID) |
| `BeforeList` | Before `SELECT` (data + count queries) | `*hook.ListPayload` |
| `AfterList` | After `SELECT`, before response | `*hook.ListPayload` |
| `BeforeGet` | Before single-row `SELECT` | `*hook.GetPayload` |
| `AfterGet` | After single-row `SELECT`, before response | `*hook.GetPayload` |

- Hooks run in registration order per entity (`app.HookRegistry("posts").RegisterHook(...)`).
- A `Before*` error refuses the request. Over HTTP a `BeforeCreate`, `BeforeUpdate` or `BeforeDelete` hook picks the status: a `*handler.Error` with a 4xx code answers with that code, an error wrapping `crud.ErrForbidden` answers `403`, and any other error answers `400`. In process, `crud.IsHookRefusal(err)` is true and `crud.HookRefusalStatus(err)` is that status.

  ```go
  import "github.com/DonaldMurillo/gofastr/core/handler"

  app.HookRegistry("jobs").RegisterHook(framework.BeforeUpdate, func(ctx context.Context, data any) error {
      if _, ok := data.(map[string]any)["technician_id"]; ok && !isDispatcher(ctx) {
          return handler.Errorf(http.StatusForbidden, "only a dispatcher may reassign a job")
      }
      return nil
  })
  ```

  A hook that returns a `*crud.ValidationError` or `handler.ValidationError` answers with a `fields` object, so forms show the message beside the field; in a nested write the field carries the child's path (`notes.0.body`). A `_batch` request with a refused item stays `400` and names the item. An error from `BeforeList`, or from `BeforeGet` on a read, is always `400`; from `BeforeGet` before an update or delete it is `404`.

  The client receives a plain error's text. When a hook fails on a query or on a write to another entity, return `&handler.Error{Code: http.StatusConflict, Message: "could not add the invoice", Err: err}`: the message is sent and `Err` is not.
- A panic is recovered, logged, rolled back, and returned as `*hook.PanicError` (`500` on HTTP).
- The CSRF form field (`_csrf`) is removed from the top level of a create or update body before any hook runs, unless the entity declares a column of that name.
- `BeforeCreate`/`BeforeUpdate` run **before** schema validation so you can compute or normalize fields that must pass validation.
- `BeforeUpdate`/`BeforeDelete` only run after the target row passes tenant, owner, soft-delete, and `BeforeGet` scope checks—missing or out-of-scope rows return `404` before any hook runs.
- Any `crud.WithElevation` on the outer context is stripped before hooks execute so hooks never inherit elevated privileges.

## Scoping & redacting reads (`BeforeList`/`BeforeGet`, `AfterList`/`AfterGet`)

Use `BeforeList` and `BeforeGet` to add SQL `WHERE` predicates when `Scope.OwnerField` or `Exposure.ReadScope` isn't enough (e.g., team membership or custom visibility rules). `BeforeList` clauses apply to both the rows query and the `COUNT(*)` query:

```go
import "github.com/DonaldMurillo/gofastr/framework/hook"

framework.OnBeforeList(app, "posts", func(ctx context.Context, p *hook.ListPayload) error {
    if !isEditor(p.Request) {
        p.AddWhere("status = $1", "published")
    }
    return nil
})

framework.OnBeforeGet(app, "posts", func(ctx context.Context, p *hook.GetPayload) error {
    p.AddWhere("team_id = $1", teamOf(p.Request))
    return nil
})
```

- **`BeforeGet` scopes bind writes too:** Any row `GET /posts/{id}` hides with `404` via `BeforeGet` is also refused with `404` on `PUT`, `PATCH`, `DELETE`, state transitions, `_batch` updates/deletes, and MCP write tools (checked inside the write transaction). In-process writes honor `BeforeGet` when called with `crud.WithReadHooks(ctx)` (`WithServerWrites` skips it).
- **`AfterList` / `AfterGet` redaction:** Mutate fields in place using **wire JSON keys** (`camelCase` by default, e.g., `"internalNotes"`, not `"internal_notes"`). Register masks on **both** `AfterGet` and `AfterList` so every surface (List, Get, cursor pages, `?include=`, `_events`, create/update responses) stays consistent, and pair with `NoQuery` so callers can't leak masked values via filters or sorts (or use `Hidden` to exclude columns in SQL).
- **`AfterList` must preserve row count:** Never drop or add rows in `AfterList` (returns `500` on HTTP / error in process)—filter visibility in `BeforeList`. Because streaming lists (`?stream=true`) don't buffer rows, `?stream=true` returns `400` when any `AfterList` hook is registered (auto-streaming falls back to buffered).

## Scoped reads (`App.Reader`)

`App.Reader(ctx, "issues")` returns a `crud.Reader` that reads the entity
the way `GET /issues` would for the caller on `ctx`. Every method runs the
route's gates first: sign-in unless `Exposure.Public`, `Access.Read`, the
owner and the tenant. Then it reads under `ReadScope`, soft delete, the
`BeforeList`/`BeforeGet` hooks, the masks and the `AfterList`/`AfterGet`
hooks. The entity's CRUD routes do not have to be mounted, so an app that
turns routes off (`Exposure.CRUD: false`) still gets the routes' checks on
its own screens, once the entity sets `Exposure.Reader`. `CrudHandler.Reader(ctx)`
builds the same thing from a handler you already hold.

An entity with CRUD off is closed to a Reader until it sets
`Exposure.Reader: true`. Without it, every method refuses before its query
with an error wrapping `crud.ErrForbidden`, and `ProjectEvent` answers
`false`. A CRUD-off entity often has no `Access.Read` rule, owner or tenant
scope, because nothing was meant to read it over HTTP. Its gates would
pass any signed-in caller, so the flag is how you say you wrote them for
callers. An entity with CRUD on needs no flag.

A caller with an API token or an embed grant reads an entity through a
Reader only when its scopes grant `<table>:read`, as the HTTP route
requires. Without it every method refuses with an error wrapping
`crud.ErrForbidden`. A session, a JWT or server code holds no scopes and
is not affected.

```go
off := false
app.Entity("issues", framework.EntityConfig{
    // ...
    Exposure: &framework.ExposureConfig{CRUD: &off, Reader: true},
})
```

```go
issues, err := app.Reader(r.Context(), "issues")
if err != nil {
    return err
}
page, err := issues.List(crud.ListOptions{Limit: 50})
if err != nil {
    return err
}
ids := make([]string, len(page))
for i, row := range page {
    ids[i] = fmt.Sprint(row["id"]) // integer keys too
}
// One query for the whole page. Only blockers the caller may read count.
blockedBy, err := issues.CountRelated("blocked_by", ids, crud.ListOptions{})
```

- `Get` answers the same not-found error for a missing row and for one the
  caller may not read (`crud.IsNotFound` reports true for both), so a
  caller cannot probe ids.
- `List`, `Count`, `Exists` and `CountRelated` refuse a
  caller the list route refuses with an error wrapping `crud.ErrForbidden`,
  on an empty page too.
- `Count` counts the rows `List` returns, and `Exists` reports whether
  there is one, stopping at the first. `AfterList` may not add or drop
  rows, so neither sees a row the list hides.
- `CountRelated(relation, ids, opts)` counts, for each id, the related rows
  the caller may read: the target's own gates, scopes and `BeforeList`
  apply (and `BeforeGet` for a to-one relation, as `?include=` runs it).
  A many-to-many link row must also pass its join entity's scopes and
  hooks. A parent the caller may not read counts zero, and every id comes
  back in the map. `opts` filters the target rows with `Filters`, `Where`
  and `Search`. The ids run in one grouped query per 400. The query checks
  each related row's target by its key (a correlated `EXISTS`), so its
  cost follows the page and its links, not the size of the target table.
  A many-to-many whose join table is its own target table, in any letter
  case, is refused.
- `Count` and `Exists` refuse an include the caller may not read, as `List`
  does.
- `Get` and `List` includes, `NestedFilters` and `CountRelated` check that
  the caller may read the target. They refuse a target, or a many-to-many
  join entity, with CRUD off unless it sets `Exposure.Reader`.
- `App.Reader` errors on an entity whose CRUD routes mount through
  `App.GroupEntity`: the group's `WithAccess` and middleware need a request,
  so a Reader cannot run them. Put the read rule in `Exposure.Access`, or
  register the entity with `App.Entity`.
- `ProjectEvent(ev)` shows a lifecycle event of this entity as `Get` would
  show its record, mounted or not. It refuses an event of another entity
  or version, and answers `false` for any other event, custom events
  included: a Reader speaks only for its entity. `App.ProjectEvent` passes
  custom events through and keeps refusing entities without routes.
- A Reader made from a context inside `App.InTx` reads through that
  transaction, so it sees the transaction's own writes.

The `CrudHandler` methods (`GetOne`, `ListAll`, `CountAll`) stay the
trusted internal handle: they skip the route gates and, without
`crud.WithReadHooks`, the read hooks. Use them for jobs and
read-modify-write; use a Reader wherever rows reach a user.

`CrudHandler.TableEmpty(ctx)` reports whether the table holds no row at all.
It also counts the rows that `ReadScope`, an owner, a tenant or a soft delete
hides from the reads above, so use it to decide whether to seed a table.

A Reader cannot sort or filter by a relation count before pagination. To
keep rows that have a matching related row, use `ListOptions.NestedFilters`,
which the Reader scopes to the related rows the caller may read.

## Transactions & `App.InTx`

Inside a hook, get the active `*sql.Tx` from `framework.TxFromContext(ctx)` so your SQL commits or rolls back atomically with the CRUD write:

```go
app.HookRegistry("posts").RegisterHook(framework.AfterCreate,
    func(ctx context.Context, data any) error {
        tx, ok := framework.TxFromContext(ctx)
        if !ok {
            return errors.New("expected tx in context")
        }
        _, err := tx.ExecContext(ctx,
            "INSERT INTO audit_log (entity, record_id) VALUES ($1, $2)",
            "posts", data.(map[string]any)["id"])
        return err
    })
```

To wrap multi-entity writes in one transaction from your own handlers, jobs, or seeders, use `App.InTx`:

```go
ordersCH := app.MustCrudHandler("orders")
linesCH  := app.MustCrudHandler("order_lines")

err := app.InTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
    if _, err := ordersCH.CreateOne(ctx, order); err != nil { return err }
    if _, err := linesCH.CreateOne(ctx, line); err != nil { return err }
    return nil
})
```

- **Ambient join & savepoints:** CRUD reads (`GetOne`, `ListAll`, `CountAll`, `TypedQuery`) and writes (`CreateOne`, `UpdateOne`, `DeleteOne`, `softdelete` helpers) automatically join the `InTx` transaction. Calling `App.InTx` (or a CRUD write) inside an existing transaction uses a **savepoint**, so a failed inner operation rolls back cleanly without poisoning the outer Postgres transaction.
- **Single-statement create fast path:** A single-row create (the `Create` handler or `CreateOne`) on a handler built with `crud.NewCrudHandler` skips opening a transaction when there is no ambient transaction, no `BeforeCreate`/`AfterCreate` hooks (including audit logging), no uploaded files, no cascade writes, no `BelongsTo` reference lookups, no outbox or live change sink, no `OwnerField`/`MultiTenant` stamping, no `ReadScope` filter, and every primary-key column is a UUID the framework generates (not one given to `CreateWithID`). It runs as one auto-committed `INSERT ... RETURNING` statement directly through the statement cache. Once it starts, canceling the request does not stop it for another 5 seconds. If it is stopped after that, the framework looks the row up by its key and answers with it when it was stored, so a canceled create is not reported as failed after its row was stored. When that lookup fails too, the error says the row may be stored. A create hook registered while it runs applies from the next create. An entity registered on a `framework.App` always has a live change sink, so its creates keep the transaction.
- **Options:** Pass `framework.TxIsolation(sql.LevelSerializable)` or `framework.TxReadOnly()` on the outermost `App.InTx` (passing options on a nested `InTx` returns `framework.ErrTxOptionsNested`).
- On SQLite, `App.InTx` releases the read-only connection before running after-commit callbacks. A callback can use the database even when the pool has a single connection.
- **Events on commit:** Lifecycle events emitted inside `App.InTx` are queued and published only after the outer transaction commits. If you manage a `*sql.Tx` manually instead of `App.InTx`, attach a commit queue with `ctx, q := db.WithTxQueue(ctx, tx)` and call `q.RunAfterCommit()` after `tx.Commit()`. Without a commit queue, the handler waits for the transaction to end and probes the database for the written row. That probe cannot tell a rolled-back write apart from a committed write that another statement or transaction changed or removed before the probe ran; when the row does not match, it drops the event and logs the drop rather than risking an event for a rolled-back write. Use `db.WithTxQueue` and `RunAfterCommit` whenever live-bus events must not be missed.
- **Prepared statements:** CRUD inside a transaction reuses the App's [statement cache](statement-cache.md) through `Tx.StmtContext`, binding each statement once per transaction. A statement first seen inside a transaction runs uncached and is prepared from the commit queue after commit, so a manual `*sql.Tx` without `db.WithTxQueue` runs every statement uncached and never warms the cache.
- **Validation errors in process:** Check `var ve *crud.ValidationError; errors.As(err, &ve)` and read `ve.Fields()`. `ve.Error()` names each field and its message: `validation failed: name is required`.
- **What the routes would answer:** `ch.Refusal(ctx, err, body)` turns an error of a write into the status, the text in the caller's language and the messages per field that the entity's own routes send. An unknown error is logged and becomes a generic 500.
- **A row another database already named:** `ch.CreateWithID(ctx, id, body)` is `CreateOne` with the id given: same hooks, validation and defaults. The key must be a generated UUID or one a create request carries. A taken id is a unique conflict.
- **The row before an update:** `ch.UpdateTarget(ctx, id)` returns the stored row that `UpdateOne` would write, under the owner, tenant and soft-delete scopes of a write. It also finds a row that `Exposure.ReadScope` hides, because `ReadScope` filters reads only. Its error satisfies `crud.IsNotFound` when `UpdateOne` would find no row.
- **A nil body:** `CreateOne`, `UpsertOne`, `UpdateOne` and each body passed to `BatchCreateMany` or `BatchUpdateMany` treat a nil map as an empty one. Defaults, required-field checks and hooks still apply.

If an after-commit callback panics, `RunAfterCommit` finishes the remaining
callbacks in registration order, then propagates the first panic. The
transaction has already committed.

## Hook-skip & behavior matrix

| Operation | Hooks behavior |
|---|---|
| `_batch` requests | One transaction; per-item `Before*`/`After*` fire in order; any error rolls back the entire batch; events publish after commit. |
| `TypedQuery.UpdateAll` / `DeleteAll` | Skips `Before*`/`After*` hooks and lifecycle events (bulk SQL), joins the ambient transaction, and enforces tenant and owner scoping (failing closed when `ctx` has no owner on an `OwnerField` entity unless wrapped with `owner.AllowCrossOwner(ctx)`). `UpdateAll` does run the converters below. Pages on live data refresh and shared pages are dropped. |
| `UpsertOne` | **Refuses entities with any `BeforeUpdate` hook** (prevents TOCTOU—use `CreateOne` or `UpdateOne`). Without `BeforeUpdate`: `BeforeCreate` prepares the body; inserts run `AfterCreate`, conflict updates run `AfterUpdate`, no-op conflicts run no after-hooks. |
| `CrudHandler.Copy()`: `Get`, `Put`, `Delete` | Skips hooks, validation, permissions, scopes and lifecycle events, and keeps the ids and timestamps it is given. For a second copy of rows that were accepted elsewhere, as [`battery/localfirst`](local-first.md) keeps. Pages on live data still refresh. |
| `?include=` children | Runs the child entity's `BeforeList`/`AfterList` (and `BeforeGet`/`AfterGet` for to-one relations). |
| `_events` SSE deliveries | Evaluates each subscriber's `BeforeList`/`BeforeGet` and redacts with `AfterGet` at delivery time. |
| Create/update HTTP responses | Runs `Exposure.ReadScope`, `BeforeGet`, and `AfterGet` on the returned body after commit (if `ReadScope` or `BeforeGet` hides the written row, or `BeforeGet`/`AfterGet` errors, responds with its primary key ID only without rolling back the write). |
| In-process reads (`ListAll`, `CountAll`, `GetOne`, `TypedQuery.Find`/`First`/`Count`) | Skips read hooks by default so background code and read-modify-write see stored values. Owner-scoped `TypedQuery` calls (`Find`, `First`, `Count`, `Exists`) fail closed when `ctx` carries no owner unless opted in with `owner.AllowCrossOwner(ctx)`. Pass `crud.WithReadHooks(ctx)` whenever rows reach an end user (generated `entityui` screens opt in automatically), or read through `App.Reader`, which also runs the route gates. A hook's own reads are not opted in. In such a call `p.Request` is an empty `GET /` with no headers, cookies or address. Pass `crud.WithRequest(ctx, r)` as well when you make the call for a request `r`, and the hooks get `r`. |

`SumAll` and `GroupCountAll` accept a column name or its configured JSON
name. For example, with default casing, `total_cents` and `totalCents`
select the same field. With read hooks enabled, aggregating a masked field
or a collection with an `AfterList` hook returns `crud.ErrAggregateMasked`.

## Converters

A converter turns a value of the written body into what its column stores, as
`contentui.Field` does. Register it with `RegisterConverter` in place of a
`BeforeCreate` and a `BeforeUpdate` hook. It runs as both, and `UpdateAll`, which
runs no other hook, runs it too. It gets the body alone, so it must not depend on
the row or on which operation is running.

```go
app.HookRegistry("posts").RegisterConverter(func(ctx context.Context, data any) error {
	body, _ := data.(map[string]any)
	if s, ok := body["slug"].(string); ok {
		body["slug"] = strings.ToLower(s)
	}
	return nil
})
```

## Typed hooks

For generated or custom Go structs, use the typed helpers instead of `map[string]any`:

```go
framework.OnAfterCreate[Post](app, "posts", func(ctx context.Context, p *Post) error {
    log.Printf("created post %q", p.Title)
    return nil
})
```

- Write helpers: `OnBeforeCreate[T]`, `OnAfterCreate[T]`, `OnBeforeUpdate[T]`, `OnAfterUpdate[T]`, `OnBeforeDelete`, `OnAfterDelete`.
- Read helpers: `OnBeforeList`, `OnAfterList`, `OnBeforeGet`, `OnAfterGet`.
- `OnBefore*[T]` mutations write to the DB; `OnAfter*[T]` mutations run inside the transaction before commit (errors roll back) and redact the HTTP response body without altering the stored row. Both `camelCase` and `snake_case` `json` struct tags work.

## Pre-image access (old row before update/delete)

Inside `AfterUpdate` or `AfterDelete`, inspect the row's prior state using the pre-image helpers from `framework/crud`:

- **`crud.AuditPreImageAs[T](ctx) (T, bool)`** (preferred): decodes into your struct with standard `json` tags.
- **`crud.AuditPreImageSnakeFromContext(ctx) map[string]any`**: map keyed by `snake_case` DB column names.
- **`crud.AuditPreImageFromContext(ctx) map[string]any`**: raw map keyed by the handler's `JSONCase` (`camelCase` by default—not `snake_case`).

On Postgres the read that takes the pre-image locks the row (`SELECT ... FOR UPDATE`). A second writer of the same row waits there until the first commits, then reads what the first wrote, so its pre-image is never a value another writer already replaced. SQLite runs one writer at a time, so it needs no lock.

```go
pre := crud.AuditPreImageSnakeFromContext(ctx)
if pre != nil && pre["status_id"] != data.(map[string]any)["statusId"] {
    return notifyStatusChange(ctx, pre["status_id"])
}
```

## Common mistakes

- **Indexing `crud.AuditPreImageFromContext(ctx)` with `snake_case` keys.** It uses the handler's `JSONCase` (`camelCase` by default). Use `AuditPreImageAs[T]` or `AuditPreImageSnakeFromContext`.
- **Using `app.DB.ExecContext` inside a hook.** That bypasses the write transaction—use `framework.TxFromContext(ctx)`.
- **Expecting an `AfterDelete` error to keep the delete.** `After*` errors roll back the transaction; run non-atomic side effects via `EventStream` subscribers after commit.
- **Doing slow network I/O inside a hook.** Hooks hold the DB transaction open—enqueue slow work onto a background queue.
- **Expecting `AfterCreate`/`AfterUpdate` mutations to change stored columns.** Those mutations redact the response body only; modify stored values in `BeforeCreate`/`BeforeUpdate`.
- **Using `AfterList` to filter out rows.** `AfterList` must keep the row count unchanged; put visibility filters in `BeforeList`.
