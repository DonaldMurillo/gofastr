# Live data

`framework/live` keeps server-rendered regions and fields current while a
page is open. A committed write marks topics stale; the SSE bus tells each
affected page which of its subscriptions went stale, by number only; the
page then posts one sync and gets fresh HTML rendered as its viewer. No
row, id or value ever rides the bus, so a frame cannot leak a row the
viewer may not read.

Use it when other people's writes should show up on an open page within a
second. For a counter that can lag a few seconds, a `data-cui-poll` region
is cheaper; see [Reactivity](reactivity.md).

## A board that stays current

```go
import (
	"context"
	"fmt"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/live"
)

func wireBoard(app *framework.App) {
	ch, _ := app.CrudHandler("issues")

	status := live.NewField("issues", "status", func(_ context.Context, row map[string]any) render.HTML {
		return render.Text(fmt.Sprint(row["status"]))
	})

	board := live.NewRegion("board", func(ctx context.Context, p live.Params) (render.HTML, error) {
		rows, err := ch.ListAll(crud.WithReadHooks(ctx), crud.ListOptions{})
		if err != nil {
			return "", err
		}
		var out render.HTML
		for _, r := range rows {
			if fmt.Sprint(r["projectId"]) == p["project_id"] {
				out += render.Tag("li", nil, render.Text(fmt.Sprint(r["title"])), status.Render(ctx, r))
			}
		}
		return out, nil
	}, live.On("issues", "project_id"))

	setStatus := live.NewMutation("set-status", func(ctx context.Context, c live.Change) error {
		row, err := ch.GetOne(ctx, c.ID, nil)
		if err != nil {
			return err
		}
		if c.Version != "" && c.Version != live.Version(row) {
			return live.ErrConflict
		}
		_, err = ch.UpdateOne(ctx, c.ID, map[string]any{"status": c.Value})
		return err
	})
	_, _ = board, setStatus
}
```

In a screen, `board.Render(ctx, live.Params{"project_id": "7"})` emits the
region, and a status button takes its attributes from
`status.Option(ctx, row, setStatus, "done")`. Regions, fields and
mutations register by name when created, so declare them once at startup.

CRUD writes (`CreateOne`, `UpdateOne`, `DeleteOne`, the HTTP handlers,
soft delete, restore, upsert and state transitions) stage their change
themselves. Writes made with plain SQL call `live.Changed`:

```go
err := app.InTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
	if _, err := tx.ExecContext(ctx, `UPDATE issues SET project_id = $1 WHERE id = $2`, 8, id); err != nil {
		return err
	}
	live.Changed(ctx, "issues", id, map[string]any{"project_id": []any{7, 8}})
	return nil
})
```

## API

| Name | What it does |
|---|---|
| `live.NewRegion(name, fn, deps...)` | Registers a region. `fn` renders it as the viewer on `ctx`, on the first page load and on every sync after a dependency changed. |
| `(*Region).Render(ctx, p)` | The region's HTML inside a wrapper carrying `data-cui-live` (the signed descriptor) and `data-cui-live-tag` (a hash of the content). |
| `live.On(entity, by...)` | A dependency on `entity`. Each `by` column narrows it to rows whose column equals the region's param of the same name. A `by` column missing from the params falls back to the whole entity. |
| `live.OnActor(entity, column)` | A dependency on the rows of `entity` whose `column` is the viewer's user id. |
| `live.Params` | The region's params, `map[string]string`. They travel signed, so a client cannot change them. |
| `live.NewField(entity, column, fn)` | Registers how one column renders. |
| `(*Field).Render(ctx, row)` | The column inside a `<span>` carrying `data-cui-live-field="<entity>.<column>"`, `data-cui-live-id` and `data-cui-live-version`. |
| `(*Field).Option(ctx, row, m, value)` | Attributes for a `<button>` that sets the field to `value` through `m`; see below. |
| `live.NewMutation(name, fn)` | Registers a mutation at `POST /__gofastr/live/m/<name>`. `fn` runs in `App.InTx` as the caller. |
| `live.Change` | What a mutation receives: `ID`, `Field`, `Value`, `Version` (what the client saw) and `Key` (the client's idempotency key). |
| `live.Version(row)` | The version `Field.Render` stamps on `row`. A mutation compares it with `Change.Version`. |
| `live.ErrConflict` | Returned from a mutation, it answers 409 with the record as the caller reads it now. |
| `live.Changed(ctx, entity, id, values)` | Stages a write on `ctx`'s transaction. It goes out after the outer commit and is dropped on rollback or savepoint rollback. Outside a transaction it goes out at once. |
| `live.Flush(ctx)` | Sends what `ctx`'s transaction staged without waiting out the flush window. |
| `framework.WithLive(live.Window(min, max))` | Bounds the flush window. Defaults: 100 ms and 400 ms. |

Every name passed to `NewRegion`, `NewField` and `NewMutation` must be
non-empty and hold none of `# : = . / ? &` or spaces. A second
registration of the same name panics.

### `values` in `Changed`

`values` maps a `By` column to the value it holds, or to a slice of every
value it held across the write (old and new). A write dirties the entity
topic (`issues`), the record topic (`issues#42`), and `issues:col=v` for
each value listed. A `By` column left out counts as unknown and dirties
every region that depends on that column, which is correct and costs more
syncs. The CRUD seam fills `values` from the row it already reads before
an update or delete, so it never runs an extra query.

### Versions

A record's version is `v` followed by its `updated_at` in Unix
microseconds, so a later write has a larger number. A row without
`updated_at` gets `h` and a content hash, which changes with the row but
does not order. Compare `live.Version(row)` with `Change.Version` for
equality in a mutation, as the example does.

Give a live entity an `updated_at` column. The browser module moves a
field only to a newer `v` version, so an answer that lands late never
undoes a newer one. Two `h` versions have no order: the module applies
any `h` version the server sends that differs from what it shows, and
the sync every write starts corrects an older answer that landed after a
newer one. A field on a row without `updated_at` can therefore show an
older value for one sync.

## How a page stays current

1. The page renders regions and fields as usual. Each carries what the
   client needs to sync it. `framework/live` imports `core-ui/live`,
   which registers the `live`, `live-region` and `live-write` browser
   modules, so a page that renders a region, field or option loads them.
2. The `/__gofastr/sse` stream opens. Its first frame names the
   connection: `event: live` with `{"c":"<id>"}`. Every frame on the
   stream has an SSE `id:` one above the last.
3. The client posts `POST /__gofastr/live` with its subscriptions and held
   records. The server registers their topics on the connection, then
   reads. Registering first means a write that lands during the read
   marks the subscription stale again, so the page never settles on old
   data.
4. A committed write marks the matching subscriptions:
   `{"s":[3,7]}`. Subscription `0` is the connection's held records. A
   mailbox past its bound, or a client that sees an id gap or reconnects,
   gets `{"r":1}` and syncs everything.

### Sync

```
POST /__gofastr/live
{"c":"k3f9",
 "subs":[{"i":3,"d":"<descriptor>","tag":"9f2c"}],
 "recs":{"issues":{"42":"v17","43":"v4"}},
 "fields":{"issues":["status"]},
 "drop":[5]}
->
{"subs":{"3":{"tag":"a1","html":"..."}},
 "gone":[7],
 "recs":{"issues":{"42":{"v":"v18","f":{"status":"<html>"}}}},
 "lost":{"issues":["43"]}}
```

- A subscription whose tag did not change comes back empty.
- A subscription number already held is replaced, so a client re-sends
  only what went stale.
- `drop` lists the regions that left the page. They are unsubscribed
  before the rest register, and free their slots.
- `recs`, when present, is every record the page holds; the server
  replaces the connection's held-record topics with it. Leave it out to
  keep them.
- A region whose descriptor fails to verify, or whose render answers
  not-found, 401 or 403, goes in `gone` and is unsubscribed. The page
  empties that region and keeps its element, so a viewer who lost access
  stops seeing its rows.
- A held record the viewer cannot read, or that no longer exists, goes in
  `lost`.
- The descriptor binds the viewer's user id. A descriptor rendered for one
  user verifies for no other, and a sync registers topics only on a
  connection the same user opened.

### Mutations

```
POST /__gofastr/live/m/set-status
X-Gofastr-Live: k3f9
{"e":"issues","id":"42","field":"status","value":"done","v":"v17","k":"<idempotency key>"}
-> 200 {"v":"v18","f":{"status":"<html>"}}
-> 409 {"v":"v19","f":{"status":"<html>"},"error":"Updated elsewhere"}
-> 4xx {"error":"..."}
```

A mutation that fails answers the status its error carries, 404 for a
record the caller cannot read, 403 for `crud.ErrForbidden`, 400 for a
CRUD validation error and 422 for a refused state transition, as the CRUD
routes do; anything else is a 500 and is logged.

`e` in the body, or the `e` query parameter, names the entity. The
browser module sends it from `data-cui-live-set`, and `Option` puts it in
the button's `formaction` for the form post. Without it the field
resolves by column alone, which works only when one entity registers a
live field on that column. The connection id
in `X-Gofastr-Live` keeps that connection from getting a stale mark for
the record the response already carries; its regions are still marked.

`Option` returns `type="submit"`, `name="value"`, `value`,
`formmethod="post"` and a `formaction` holding the record, field and
version, so the button works as a plain form post with scripting off. The
server answers that post 303 to the same-origin page in `Referer`, else
`/`. It also returns `data-cui-live-m` (the mutation),
`data-cui-live-set`, `data-cui-live-id`, `data-cui-live-value`,
`data-cui-live-version` and `data-cui-live-html` (the field rendered with
the new value), which the `live-write` browser module reads to post the
write and paint the prediction at once.

An error answer is the framework's JSON error body: `error`, `code` and
`success: false`. The sync endpoint takes only JSON and the mutation
endpoint JSON or a form; anything else gets 415.

Both endpoints answer 403 to a request whose `Origin` or `Sec-Fetch-Site`
names another site, so a form on another site cannot post a mutation as
your user.

## Bounds

| Table | Bound | Past it |
|---|---|---|
| Topics per connection | 512 | The entity with the most topics collapses to its entity-wide topic. |
| Region subscriptions per connection | 256 | The sync answers 413. |
| Records held in one sync, across entities | 1024 | The browser module leaves the rest out of that sync. |
| Changes staged per transaction, savepoints included | 256 | The rest collapse to one entity-wide change per entity. |
| Sync and mutation body | 64 KiB, 256 held records per entity | 413 |
| Stale numbers pending in a mailbox | 257 | One resync frame. |

Closing a stream removes every topic it held.

The browser module sends a sync answered 413 again with half as many
regions. A region the server refuses on its own stays as rendered until
the page reconnects.

## In the browser

A write that fails sets `data-state="error"` on the field and its trigger
and reads the failure out in a polite live region (`#cui-live-status`):
the answer's `error` text, else "Could not save that change." A write
whose answer never arrives, answers 5xx, or acks without `cur` may have
committed unseen, so the page syncs its records again. Translate the
fallback words with the `live.write_failed` and `live.write_conflict`
phrase keys.

## Multiple replicas

With `framework.WithFanout`, a committed change goes to the other replicas
as topic sets (entity, record id, By column values, never other row data)
and each replica serving pages marks its own connections. A replica with
no UI host, such as a worker, only publishes. Descriptors are keyed from the
app secret, so a page rendered on one replica syncs on any other; set
`GOFASTR_SECRET` on every replica. Without a secret a single replica uses a
per-boot key, and a restart makes open pages resync from scratch.

## Common mistakes

- **Reading with the unscoped handler in a region.** Render with
  `crud.WithReadHooks(ctx)` so the region shows what a GET
  by the viewer would. The sync renders as the caller, but only through
  the reads you write.
- **Leaving `By` columns out of `live.Changed`.** It is correct, but every
  region on that column re-syncs. Pass the old and new values when you
  have them.
- **Calling `live.Changed` on `context.Background()` inside a
  transaction.** Use the transaction's `ctx`; a change staged without the
  commit queue goes out before the commit and survives a rollback.
- **Expecting the bus to confirm the user's own write.** The mutation's
  HTTP response is the answer. The bus tells other pages and tabs.
- **Rendering a field outside any region and expecting it to vanish when
  the viewer loses access.** A held field leaves the page when the record
  is written or a region around it re-renders; a permission change alone
  does not mark it.
