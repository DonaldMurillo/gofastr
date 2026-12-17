# Design record: live data

Status: live data on permission-checked channels, built on branch
`t3/live-channels`. The API reference is
`framework/docs/content/live-data.md`; this file records why the design
looks the way it does, so a later change can tell a deliberate choice from
an accident. Section 6 is the history.

## 1. The rule everything hangs off

A page follows channels. A channel is declared like a route: a pattern
(`project/{project_id}`) and a join function that runs as the viewer and
returns `Deny` or an audience label. The join is the one gate: it runs
when the page's stream joins, on every recheck, and before every sync
render or value read.

The SSE bus says "this address moved". An authorized HTTP read, run as the
viewer, fetches what is fresh. No row travels on the bus. A bump carries
the address, the commit id and opaque record tags; a channel with `Values`
can also carry a merge patch the app hands to `Send`, which must be safe
for every member.

Tally, a production app on GoFastr, arrived at the read-back half of this
by hand: about 900 lines of app Go and JS that send a small "changed" note
to readers of a record, re-render a screen, and return only the regions
whose content tag moved. That code belongs in the framework.

The rule buys these:

- Authorization stays where it already is. The join and the fresh read run
  the same gates a GET runs. Losing access clears the address on the page
  at once; getting it back rejoins without a reload.
- Reconnect recovery is a re-read. No replay log, no per-viewer render on
  the write path.
- The sync holds no server state, so it can land on any replica.
- The writer sees its own write from the HTTP answer to the write (hard
  rule 3): the receipt header carries the bumps its commits made.

The cost is one HTTP request per viewer per coalescing window while data
is changing, and a channel member learns when some row in the channel
changes, though not which one. The reactive benchmark
(`benchmarks/reactive`) measures the cost at 20 and 50 writers.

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
| L4 | Each SSE connection has a mailbox: latest frame per island, monotonic event ids, and live bumps merged per channel address and paced by an adaptive window (`framework.WithLiveWindow`). |
| L5 | `App.Live` registers channels, regions, fields and mutations; demand-loaded client behaviours join the page's channels and refresh what follows them. |
| L6 | Not changed. Live changes leave through the transaction's commit queue, not the event bus, so the unordered fan-out does not reach them. |
| L7 | Live mutations: shared pending state per record field, version checks, a 409 that hands back the current value. |
| L8 | `framework.WithStatementCache` and `App.StatementCache`: a bounded cache per App, on by default for SQLite, off for Postgres. |
| L9 | `InteractiveItems` on the headless sortable list renders an ordered list with a grip button per row. |

## 3. Decisions worth keeping

- Channels are declared, not inferred. `From(entity, by...)` says which
  writes bump which addresses. Inferring dependencies from the SQL a
  render ran was refused: it misses reads done through hooks and makes a
  region's freshness depend on which branch ran last.
- The join is the only gate, and it runs as the viewer. A sync re-runs it
  before every region render and value read, so a descriptor kept from an
  old page grants nothing the join now refuses.
- Per-row precision comes from record tags, not per-row channels. A tag
  is HMAC(key, tenant, entity, id), 8 bytes. `ForRecord` regions and
  fields carry their tag, and a bump names the tags of the records it
  changed, so a board of 500 cards joins one address and one write
  re-reads one card. The price is that a member can tell repeat changes
  of one hidden row apart.
- Past a bound, a bump gets wider, never lost: past 32 tags an address
  names no record, past 8 commit ids none, and a mailbox past its bound
  sends one reset.
- Changes are staged on the commit queue, so a rolled-back transaction or
  savepoint publishes nothing, and one commit is one fanout envelope.
- Permission changes are pushed, not polled: `RecheckOn`, `Recheck` and
  `Channel.Recheck` re-run joins on every replica, and a clear frame goes
  out before any later bump. A budgeted background recheck (256 joins per
  replica per minute) covers what the app forgot.
- Values are small versioned objects. A patch applies only on top of the
  revision it was made from; anything else re-reads through the sync.
- A version is the declared integer column when `VersionColumn` names
  one, then `updated_at`, then a content hash. The column is opt-in
  because a counter one write path forgets would freeze that entity's
  fields on every page.
- The statement cache stays off on Postgres until Postgres numbers
  exist. Padding IN lists to fixed lengths measured slower on SQLite and
  was dropped.
- Every queue and cache is bounded: the join list (64 addresses, 4 KiB),
  the mailbox (256 addresses, 64 patches, 16 KiB), the record cap per
  sync (1024), the recheck budget and its answer cache (4096), the
  browser's commit-id memory (1024 for 60 s), the statement cache, the
  client's record store.

## 4. Refused

A client query cache or normalized store, DOM morphing, CRDT or snapshot
merging in the framework, a WebSocket transport for page data, a replay
log, rendered rows on SSE, subscriptions persisted in the database, per-row
channels and a built-in row channel, a render-once region cache, a
built-in permissions channel, targeted `Send`, batch joins, options for
the recheck period, descriptor expiry, an SQL optimizer, free-form SQL
computed fields (an unscoped subquery leaks the existence of hidden
rows), coalescing knobs beyond the window, and ephemeral or ordered lanes
on the bus.

## 5. Compatibility

Existing islands keep working; island frames still flush at once, and the
mailbox only changes a full queue from drop-newest to latest-wins. Only
live bumps are paced. `App.ProjectEvent`, `CrudHandler` and
`WithReadHooks` keep their behavior. The live behaviours load only on
pages with live markers; the base runtime grew by the SSE hook alone.

Against the first shipped design (section 6), the live API changed:
the dependency helpers On and OnActor and `Region`'s dependency
arguments are gone.
A region now follows channels (`Region(name, fn, channels...)`), and
`ForRecord` replaces a dependency on the entity's key. Fields,
mutations, `Changed`, `Version` and `VersionColumn` are unchanged.

## 6. History

**Version 1: per-connection subscriptions** (branch
`t3/native-reactive-framework-improvements`, December 2026). A region
declared its dependencies with the helpers On and OnActor, for example
On("issues", "project_id"). Each sync registered the region's topics (`entity`,
`entity#id`, `entity:col=val`) on the caller's SSE connection before it
read, and a write marked the subscriptions it touched by number. It
worked, and the benchmark and teamwork example ran on it. It also kept
growing machinery. Every sync wrote server state per tab. A sync that
landed on another replica needed an install over the fanout, a replay
ring of recent changes and per-page sync numbers to stay correct; three
review rounds kept finding ordering bugs in that handoff. A region the
viewer lost access to had to answer not-found and stay gone until the
next page load, because staying subscribed would have told the viewer
when the record changed.

**Version 2: permission-checked channels** (branch `t3/live-channels`).
The owner asked for channels with an explicit join, and three designs
(Astra, Neon, and a lead merge reviewed by Fable) converged on the one in
section 1. It removed the subscription tables, region registration,
installs, the replay ring, fences, tombstones, topic collapse planning and
per-row topics. It added joins, record tags, clears and rechecks, write
receipts, and channel values with `Feed`. The fixes from the unmerged
`t3/live-data-sse-mailbox` branch that still applied were carried over.
