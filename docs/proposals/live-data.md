# Design record: live data

Status: shipped on branch `t3/native-reactive-framework-improvements`. The
API reference is `framework/docs/content/live-data.md`; this file records why
the design looks the way it does, so a later change can tell a deliberate
choice from an accident.

## 1. The rule everything hangs off

The SSE bus says "this is stale". An authorized HTTP read, run as the viewer,
fetches what is fresh. No row data travels on the bus.

Tally, a production app on GoFastr, arrived at the same design by hand: about
900 lines of app Go and JS that send a small "changed" note to readers of a
record, re-render a screen, and return only the regions whose content tag
moved. That code belongs in the framework.

The rule buys four things:

- Authorization stays where it already is. The fresh read runs the same gates a
  GET runs. A subscription grants nothing; losing access makes the next read
  answer `gone`, and the client empties the region.
- Reconnect recovery is a re-read. No replay log, no per-viewer render on the
  write path.
- One authority for a viewer's own writes: the HTTP response to the write
  (hard rule 3).
- The bus frame is a list of small integers, so coalescing is a set union.

The cost is one HTTP request per viewer per coalescing window while data is
changing. The reactive benchmark (`benchmarks/reactive`) measures it at 20 and
50 writers.

Two of the three outside design proposals pushed values on the bus instead.
They were refused because every pushed value needs its own per-viewer
authorization on the write path, and a missed frame then needs a replay log.

## 2. Confirmed limitations

| # | Limitation | Evidence |
|---|---|---|
| L1 | In-process reads skip read hooks and masks unless the caller remembers `crud.WithReadHooks`. Tally wraps it in its own `Cards` type. | `framework/crud/readhooks.go:39-48`; `orbit/internal/company/entities.go:220-245` |
| L2 | `App.ProjectEvent` refuses entities without mounted CRUD routes. This is an accepted rule (`crud/events` `projected-event-is-the-stream-view`) and stays. Headless projection gets its own path (section 3.1). | `framework/app.go:1633` |
| L3 | Aggregates refuse entities with post-read hooks; no batched relation counts. Tally hand-writes reply counts. | `framework/crud/aggregate.go:17-20,186`; `orbit/internal/company/entities.go:317-347` |
| L4 | The page bus carries one frame type (island HTML), has no event ids, and drops the newest frame for a slow client, so a stale island can win. | `core-ui/island/stream.go:17-20`; `core-ui/island/manager.go:239,285-303`; `core-ui/runtime/src/sse.js:94` |
| L5 | Tally bypasses the bus: one `SSEBroker` per tab, 878 lines of app JS for coalesced region refresh and predictions. | `orbit/internal/web/live.go`, `live.js`, `updates.js` |
| L6 | Event fan-out spawns a goroutine per event per handler, unordered. | `framework/event/event.go:209-230` |
| L7 | Optimistic UI is per control: no shared pending state across bindings, no ordering across overlapping writes to one record. | `framework/docs/content/optimistic-ui.md` |
| L8 | No statement reuse. modernc SQLite prepares per call; lib/pq parses an unnamed statement per call. Tally prepares by hand. | `core/tracing/sql.go` is the only `PrepareContext`; `orbit/internal/tracker/reads.go` |
| L9 | Sortable list roles are fixed to `listbox`/`option`, which is invalid around interactive cards. | `framework/headless/sortablelist.go:72,114` |

Already built and reused, not rebuilt: `db.CommitQueue` and `InSavepoint`
(post-commit staging that drops on rollback), `App.InTx`, `viewEvent` (one
projection with every GET gate), the eager loader's scoped batch loading,
`registry.RegisterBehavior` with `Markers` (demand-loaded JS), stream caps and
principal recheck, cross-replica fanout, the signal store.

How each one closed:

| # | Outcome |
|---|---|
| L1 | `App.Reader` returns a `crud.Reader` that runs the route's GET gates, read hooks and masks, mounted or not. A refused `Get` answers the same not-found as a missing row. |
| L2 | `App.ProjectEvent` is unchanged; `crud.Reader` has its own `ProjectEvent` for headless entities. |
| L3 | `crud.Reader.CountRelated` counts one relation for a page of ids in one grouped query, after pagination, under the related entity's gates. |
| L4 | Each SSE connection has a mailbox: latest frame per island, monotonic event ids, and live stale marks paced by an adaptive window (`framework.WithLiveWindow`). |
| L5 | `App.Live` registers regions, fields and mutations; a demand-loaded client chunk refreshes them. |
| L6 | Not changed. Live changes leave through the transaction's commit queue, not the event bus, so the unordered fan-out does not reach them. |
| L7 | Live mutations: shared pending state per record field, version checks, a 409 that hands back the current value. |
| L8 | `framework.WithStatementCache` and `App.StatementCache`: a bounded cache per App, on by default for SQLite, off for Postgres. |
| L9 | `InteractiveItems` on the headless sortable list renders an ordered list with a grip button per row. |

## 3. Decisions worth keeping

- Dependencies are explicit (`live.On`, `live.OnActor`). Inferring them from
  the SQL a render ran was refused: it misses reads done through hooks and
  makes a region's freshness depend on which branch ran last.
- Topics are `entity`, `entity#id` and `entity:col=val`. A link table cannot be
  followed; the app calls `Changed` for it.
- Changes are staged on the commit queue, so a rolled-back transaction or
  savepoint publishes nothing.
- A version is the declared integer column when `VersionColumn` names one, then
  `updated_at`, then a content hash. The column is opt-in because a counter one
  write path forgets would freeze that entity's fields on every page.
- Across replicas, only the replica holding a page's SSE stream holds its
  subscriptions. A replica that serves a sync for another replica's stream
  sends it an install over the existing fanout and answers 200 only once the
  install left. The install names the last change it had heard from each
  replica before its read, and the stream's replica replays any newer change
  it holds, so a write the read missed still marks the page. No sticky
  routing. An earlier design kept shadow copies on every replica a page's
  syncs touched; three review rounds kept finding bugs in keeping those copies
  in step, so it was replaced.
- A region the viewer can no longer read answers not-found and stays empty
  until the next page load. Rendering a "no access" message instead keeps the
  region subscribed, which tells a viewer who lost access when the record
  changes.
- The statement cache stays off on Postgres until Postgres numbers exist.
  Padding IN lists to fixed lengths measured slower on SQLite and was dropped.
- Every queue and cache is bounded: the mailbox, the record cap per sync
  (1024), the change ring each replica keeps for replay (4096 changes, 30
  seconds), the statement cache, the client's record store.

## 4. Refused

A client query cache or normalized store, DOM morphing, CRDT or snapshot merging
in the framework, a WebSocket transport for page data, a replay log, row data on
SSE, subscriptions persisted in the database, an SQL optimizer, free-form SQL
computed fields (an unscoped subquery leaks the existence of hidden rows),
coalescing knobs beyond the window, and ephemeral or ordered lanes on the bus
(cut in review: nothing in the PR used them).

## 5. Compatibility

Existing islands keep working; island frames still flush at once, and the
mailbox only changes a full queue from drop-newest to latest-wins. Only live
stale marks are paced. `App.ProjectEvent`, `CrudHandler` and `WithReadHooks`
keep their behavior. The live chunk loads only on pages with live markers; the
base runtime grew by the SSE hook alone. Every new API is additive.
