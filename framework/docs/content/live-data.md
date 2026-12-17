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

Each App has its own live registry, `app.Live()`. Register regions,
fields and mutations on it once, at startup.

<!-- gofastr:compile
stmt: wireBoard(nil)
-->
```go
import (
	"context"
	"fmt"

	"github.com/DonaldMurillo/gofastr/core-ui/island"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/db"
	"github.com/DonaldMurillo/gofastr/framework/filter"
	"github.com/DonaldMurillo/gofastr/framework/live"
)

func wireBoard(app *framework.App) {
	lv := app.Live()
	ch, _ := app.CrudHandler("issues")
	// Pages see the integer version column, which every write raises.
	lv.VersionColumn("issues", "version")

	status := lv.Field("issues", "status", func(_ context.Context, row map[string]any) render.HTML {
		return render.Text(fmt.Sprint(row["status"]))
	})

	board := lv.Region("board", func(ctx context.Context, p live.Params) (render.HTML, error) {
		// A Reader runs the gates GET /issues runs for the viewer.
		issues, err := app.Reader(ctx, "issues")
		if err != nil {
			return "", err
		}
		rows, err := issues.List(crud.ListOptions{
			Where: &filter.Predicate{Field: "project_id", Op: filter.OpEq, Value: p["project_id"]},
			Limit: 200,
		})
		if err != nil {
			return "", err
		}
		ids := make([]string, len(rows))
		for i, r := range rows {
			ids[i] = fmt.Sprint(r["id"])
		}
		// One query for the page; only blockers the viewer may read count.
		blockedBy, err := issues.CountRelated("blocked_by", ids, crud.ListOptions{})
		if err != nil {
			return "", err
		}
		var out render.HTML
		for i, r := range rows {
			out += render.Tag("li", nil,
				render.Text(fmt.Sprint(r["title"])), status.Render(ctx, r),
				render.Text(fmt.Sprintf(" (%d blockers)", blockedBy[ids[i]])))
		}
		return out, nil
	}, live.On("issues", "project_id"), live.On("issue_blocks"))

	setStatus := status.Mutation("set-status", func(ctx context.Context, c live.Change) error {
		issues, err := app.Reader(ctx, "issues")
		if err != nil {
			return err
		}
		row, err := issues.Get(c.ID) // not found when the caller cannot read it
		if err != nil {
			return err
		}
		// Nothing checks Access.Update for a mutation: check the write here.
		if fmt.Sprint(row["assigneeId"]) != island.UserIDFromContext(ctx) {
			return crud.ErrForbidden
		}
		if lv.Version("issues", row) != c.Version {
			return live.ErrConflict
		}
		// Claim the row by raising its version. Of two writers that read
		// the same version, one raises it; the other updates no row and
		// gets a 409.
		tx, _ := db.TxFromContext(ctx)
		res, err := tx.ExecContext(ctx,
			`UPDATE issues SET version = version + 1 WHERE id = $1 AND version = $2`,
			c.ID, row["version"])
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n == 0 {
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
`status.Option(ctx, row, setStatus, "done")`. Put the buttons in a
`<form>`: the attributes are `formaction` and `formmethod`, which do
nothing outside one. `ui.Form` with `Ctx` set also stamps the masked CSRF
token as `_csrf`, which the post needs behind `middleware.CSRF` when
script is off. With script, the module sends `X-CSRF-Token` from the
page's meta instead. A form you write by hand needs
`middleware.CSRFHiddenInput(token)` for the same reason.

<!-- gofastr:compile
import "context"
import "github.com/DonaldMurillo/gofastr/framework/live"
import ui "github.com/DonaldMurillo/gofastr/framework/ui"
var ctx = context.Background()
var row map[string]any
var status *live.Field
var setStatus *live.Mutation
stmt: _ = form
-->
```go
attrs := status.Option(ctx, row, setStatus, "done")
delete(attrs, "type") // ButtonConfig.Type sets it
form := ui.Form(ui.FormConfig{Ctx: ctx, Action: attrs["formaction"], HideSubmit: true},
	ui.Button(ui.ButtonConfig{Label: "Done", Type: "submit", ExtraAttrs: attrs}))
```

The live endpoints mount on the App's root router, so middleware that
identifies the user must run there too. Middleware added only to a route
group never runs for a sync: the region renders anonymous, answers gone,
and the page empties it for a signed-in viewer.

Rows from a Reader or `CrudHandler` use the entity's JSON names
(`assigneeId`, `projectId`). `live.On`, `filter.Predicate`, `Changed` and
`Params` use column names (`project_id`).

The version check against `c.Version` alone is not enough. Two writers can
both read version `w17` before either writes, and both checks pass. The
conditional `UPDATE ... WHERE version = $2` is what lets only one through:
on Postgres the second waits on the first's row lock, then updates no
row. It needs an integer `version` column. Because `VersionColumn` makes
`version` the version pages see, the claim that raises it is also what
moves the field on every page. Every other write to `issues` must raise
it too, or its fields stop moving on open pages; see Versions. The write
itself goes through `UpdateOne`, so hooks, audit and the live change run
as for any CRUD write.

CRUD writes (`CreateOne`, `UpdateOne`, `DeleteOne`, the HTTP handlers,
soft delete, restore, upsert and state transitions) stage their change
themselves. Writes made with plain SQL call `Changed`:

<!-- gofastr:compile
import "database/sql"
import "github.com/DonaldMurillo/gofastr/framework"
import "context"
var app *framework.App
var ctx = context.Background()
var id = "42"
stmt: _ = err
-->
```go
err := app.InTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
	if _, err := tx.ExecContext(ctx, `UPDATE issues SET project_id = $1 WHERE id = $2`, 8, id); err != nil {
		return err
	}
	app.Live().Changed(ctx, "issues", id, map[string]any{"project_id": []any{7, 8}})
	return nil
})
```

## API

| Name | What it does |
|---|---|
| `App.Live()` | The App's live registry, a `*live.Live`. Each App has its own, so two Apps in one process can register the same names. The live endpoints and stream hooks attach on its first registration. |
| `(*Live).Region(name, fn, deps...)` | Registers a region. `fn` renders it as the viewer on `ctx`, on the first page load and on every sync after a dependency changed. |
| `(*Region).Render(ctx, p)` | The region's HTML inside a wrapper carrying `data-cui-live` (the signed descriptor) and `data-cui-live-tag` (a hash of the content). |
| `live.On(entity, by...)` | A dependency on `entity`. Each `by` column narrows it to rows whose column equals the region's param of the same name. A `by` column that is the entity's key (`live.On("users", "id")`) listens to that one record, so any write of it re-renders the region. Rendering the region with params that lack a `by` column panics, naming the region, the entity and the column. |
| `live.OnActor(entity, column)` | A dependency on the rows of `entity` whose `column` is the viewer's user id. A region listing the viewer's projects declares `live.OnActor("team_memberships", "user_id")`, so a membership added or removed for that viewer re-renders it and no one else's. When `column` is the entity's key (`live.OnActor("users", "id")`), it listens to the viewer's own record, so any write of it re-renders the region. For an anonymous viewer it depends on the whole entity. |
| `live.Params` | The region's params, `map[string]string`. They travel signed, so a client cannot change them. Signing stops tampering, not replay: a descriptor has no issue time and verifies until the app secret rotates, so a viewer who kept an old page can sync it again. Render must check, on every call, that the viewer may read what the params name. |
| `(*Live).Field(entity, column, fn)` | Registers how one column renders. |
| `(*Field).Render(ctx, row)` | The column inside a `<span>` carrying `data-cui-live-field="<entity>.<column>"`, `data-cui-live-id` and `data-cui-live-version`. |
| `(*Field).Option(ctx, row, m, value)` | Attributes for a `<button>` that sets the field to `value` through `m`; see below. `m` must be one of this field's mutations: a nil one, or another field's, panics. |
| `(*Field).Mutation(name, fn)` | Registers a mutation of this field at `POST /__gofastr/live/m/<name>`. A request naming another entity or column answers 400 before `fn` runs. `fn` runs in `App.InTx` as the caller. No `Access.Update` gate runs before it: `fn` checks the write itself. |
| `live.Change` | What a mutation receives. `Entity` and `Field` are the mutation's own field. `ID`, `Value` and `Version` (the version the page showed) are client input: check that the caller may write record `ID` and that `Value` is one the field allows. |
| `(*Live).Version(entity, row)` | The version `Field.Render` stamps on a row of `entity`. A mutation compares it with `Change.Version`. |
| `(*Live).VersionColumn(entity, column)` | Versions `entity`'s records by its integer `column` instead of `updated_at`. Every write to the entity must raise it; see Versions. A second, different column for one entity panics. |
| `live.ErrConflict` | Returned from a mutation, it answers 409 with the record as the caller reads it now. |
| `(*Live).Changed(ctx, entity, id, values)` | Stages a write made outside the CRUD routes on `ctx`'s transaction. It goes out after the outer commit and is dropped on rollback or savepoint rollback. Outside a transaction it goes out at once. In a transaction with no commit queue (`db.WithTx` alone) it stages nothing and returns `live.ErrNoCommitQueue`. |
| `framework.WithLiveWindow(min, max)` | Bounds the window live stale frames batch over. Defaults: 25 ms and 200 ms. Island updates never wait on it. |

Every name passed to `Region`, `Field` and `Mutation` must be non-empty
and hold none of `# : = . / ? &` or spaces. A second registration of the
same name on one App panics.

### `values` in `Changed`

`values` maps a `By` column to the value it holds, or to a slice of every
value it held across the write (old and new). A write dirties the entity
topic (`issues`), the record topic (`issues#42`), and `issues:col=v` for
each value listed. A `By` column left out counts as unknown and dirties
every region that depends on that column, which is correct and costs more
syncs. The replica that marks the streams decides which columns are
unknown from its own registry, so a worker whose registry differs still
marks the right regions on the replicas serving pages. The CRUD seam fills
`values` from the row it already reads before an update or delete, so it
never runs an extra query.

The entity's key column is the exception. A region on it listens to the
record topic, which `id` already names, so `values` never needs the key.
Pass `id` as `""` with no key in `values` and the change marks every
region on the entity.

### Lists

A region re-renders whole: a list in one region renders every row again
when any of them changes. Give each row a region of its own on its key,
and put a list region around the rows that depends on what decides which
rows show:

<!-- gofastr:compile
stmt: wireMembers(nil)
-->
```go
import (
	"context"
	"fmt"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/filter"
	"github.com/DonaldMurillo/gofastr/framework/live"
)

func wireMembers(app *framework.App) {
	lv := app.Live()
	member := lv.Region("member", func(ctx context.Context, p live.Params) (render.HTML, error) {
		users, err := app.Reader(ctx, "users")
		if err != nil {
			return "", err
		}
		u, err := users.Get(p["id"])
		if err != nil {
			return "", err
		}
		return render.Tag("li", nil, render.Text(fmt.Sprint(u["name"]))), nil
	}, live.On("users", "id"))

	lv.Region("members", func(ctx context.Context, p live.Params) (render.HTML, error) {
		members, err := app.Reader(ctx, "project_members")
		if err != nil {
			return "", err
		}
		rows, err := members.List(crud.ListOptions{
			Where: &filter.Predicate{Field: "project_id", Op: filter.OpEq, Value: p["project_id"]},
			Limit: 200,
		})
		if err != nil {
			return "", err
		}
		var out render.HTML
		for _, m := range rows {
			out += member.Render(ctx, live.Params{"id": fmt.Sprint(m["user_id"])})
		}
		return out, nil
	}, live.On("project_members", "project_id"))
}
```

A user who renames themselves re-renders one `member` region on every
page that shows them; adding someone to the project re-renders
`members`. Membership in its own entity is what makes the split pay. If
the list depended on `live.On("users", "project_id")` instead, every write
to a user would name that `project_id` and re-render the whole list too.

Each row region is one subscription, and a connection holds at most 256.
Regions past the 256th on a page render once and never sync, so page a
list well before that. Each row region also holds one topic: past 512
topics a connection collapses the entity to its entity-wide topic, and
from then on any write to the entity marks every row.

### Versions

A record's version is `v` followed by its `updated_at` in Unix
microseconds, so a later write has a larger number. A row without
`updated_at` gets `h` and a content hash, which changes with the row but
does not order. Compare `lv.Version(entity, row)` with `Change.Version`
for equality in a mutation, as the example does, and claim the row with a
conditional update before writing.

`lv.VersionColumn("issues", "version")` versions the entity by its
integer column instead: `w` and the column's value. Two writes in the
same microsecond tie on `updated_at` but not on a counter. Declare it
only when every write to the entity raises the column, the CRUD routes
included, for example through a before-update hook. The page moves a
field only to a newer version, so a write that leaves the counter alone
never reaches the page: the server sends a record only when its
version changed. A row whose column is NULL falls back to `updated_at`.

Give a live entity an `updated_at` column. The browser module moves a
field only to a newer `v` or `w` version, compared as numbers against
the same prefix, so an answer that lands late never undoes a newer one.
An `h` version, or a `v` against a `w`, has no order there: the module
applies any such version the server sends that differs from what it
shows. When a write is acked at an `h` version while a sync was in
flight, the module syncs the record again, because that sync's older
answer may land after the ack. A field versioned by `h` can therefore
show an older value for one sync.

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
{"c":"k3f9","g":12,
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
- `g` numbers the page's syncs from 1. A sync with a stream and no `g`
  answers 400. A sync older than one any replica already took for the
  stream, such as a retry's original arriving late, registers nothing and
  answers 409.
- A sync on a replica that cannot subscribe to the fanout answers 503,
  and the page retries.
- `recs`, when present, is every record the page holds; the server
  replaces the connection's held-record topics with it. Leave it out to
  keep them. Every entity in it must have a registered field and every id
  must be non-empty, at most 256 bytes, free of control characters and a
  value of the entity's key (canonical decimal for an integer key, a UUID
  for a UUID key), or the sync answers 400 and registers nothing. More
  than 1000 ids of one entity (one IN list) answer 413.
- A region whose descriptor fails to verify, or whose render answers
  not-found, 401 or 403, goes in `gone` with no html and is unsubscribed.
  The page empties that region and keeps its element, so a viewer who
  lost access stops seeing its rows. A gone region stays gone until the
  next page load: access restored later never refills it. Return
  not-found even when access may come back. A region that answers 200
  with a "no access" message stays subscribed, so every write to the
  record it names still reaches that viewer as a stale mark, a write
  timing feed for a record they may not read.
- A held record the viewer cannot read, or that no longer exists, goes in
  `lost`, and the connection stops listening to it. A sync that fails
  after registering (a read error answers 500, a caller that hung up
  499) keeps none of the regions or held records it registered, since it
  never learned which the viewer may read; the page syncs again.
- A region whose render returns an error while the page renders comes
  out empty with no descriptor, so it never syncs. Check that the viewer
  may read what a URL id names before rendering a region on it anyway.
- The descriptor binds the viewer's user id. A descriptor rendered for one
  user verifies for no other, and a sync registers topics only on a
  connection the same user opened. The id is the user's `GetID()`
  (`island.UserIDFromContext`), read the same way for the stream and the
  sync; a user type needs no `GetEmail`.

### Mutations

```
POST /__gofastr/live/m/set-status
X-Gofastr-Live: k3f9
{"e":"issues","id":"42","field":"status","value":"done","v":"v17","fs":["status","completed_at"]}
-> 200 {"v":"v18","cur":{"v":"v19","f":{"status":"<html>","completed_at":"<html>"}}}
-> 409 {"v":"v19","f":{"status":"<html>","completed_at":"<html>"},"error":"Updated elsewhere"}
-> 4xx {"error":"..."}
```

A 200 carries two versions. `v` is the version the caller's own write
committed, read inside the mutation's transaction; it is `""` when that
read failed. `cur` is the record as the caller reads it after the commit:
another write may already have moved it past `v`. `cur` is left out when
that read fails, for example because the write moved the record out of
the caller's sight. A write that committed always answers 200.

`fs` lists the record's fields the page shows. `cur` and a 409's `f`
render the written field and each listed one a registered field renders,
so a column the write moved along with it, such as a hook setting
`completed_at` with `status`, reaches the writer's page. The stream does
not mark the writer's own record, so this answer is the only way it
arrives. core-ui/live sends every field it holds of the record.

A mutation that fails answers the status its error carries, 404 for a
record the caller cannot read, 403 for `crud.ErrForbidden`, 400 for a
CRUD validation error and 422 for a refused state transition, as the CRUD
routes do; anything else is a 500 and is logged.

`e` and `field`, in the body or the query, name the field the mutation
writes. Either may be left out; one that names another entity or column
answers 400 before the mutation runs. The browser module sends both from
`data-cui-live-set`, and `Option` puts them in the button's `formaction`
for the form post. The connection id
in `X-Gofastr-Live` keeps that connection from getting a stale mark for
the record the response already carries; its regions are still marked.

`Option` returns `type="submit"`, `name="value"`, `value`,
`formmethod="post"` and a `formaction` holding the record, field and
version, so the button works as a plain form post with scripting off. The
server answers that post 303 to the same-origin page in `Referer`, else
`/`, once the write commits. A refused post answers its error status with
a short HTML page that names the reason, `Updated elsewhere` for a 409,
and links back to that page, so a page without script never shows a
refused write as done. `Option` also returns `data-cui-live-m` (the mutation),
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
| Topics per connection | 512 | The entity whose collapse frees the most topics collapses to its entity-wide topic. A set no collapse brings under 512 answers 413 and the connection keeps what it held. |
| Region subscriptions per connection | 256 | The sync answers 413. |
| Records held in one sync, across entities | 1024 | The browser module leaves the rest out of that sync; the server answers 413 to a sync that lists more. |
| Records of one entity held in one sync | 1000, `filter.MaxINListEntries` | The server answers 413. The browser module sends at most 256 per entity. |
| Regions that left the page, named in one sync's `drop` | 256 | The browser module names the rest in the next sync; the server answers 413 to a sync that names more. |
| Changes sent per transaction, savepoints included | 256 | The rest collapse to one entity-wide change per entity. A released savepoint's changes join its parent's under the same bound; a rolled-back savepoint counts for nothing. |
| Entities one transaction sends entity-wide | 64 | The transaction sends one resync instead: every open page on every replica syncs everything it holds. |
| Sync and mutation body | 64 KiB | 413 |
| Stale numbers pending in a mailbox | 257 | One resync frame. |
| Stale-mark window, `framework.WithLiveWindow` | 25 ms, growing to 200 ms while marks keep coming | A mark waits out the rest of the window since the last frame. One that comes later goes out at once, and a gap of 400 ms resets the window to 25 ms. |
| Regions a connection remembers dropping | 512 | The oldest drop is forgotten. An install from another replica about a region the connection can no longer judge resyncs the page instead of guessing. |
| Recent changes each replica keeps for installs to replay | 4096 changes, 30 seconds | The oldest leave. An install that needs a change no longer held resyncs its own page and no other. |

Closing a stream removes every topic it held.

The browser module keeps each sync body under 60 KiB. Records take at
most 45 KiB of it, and the records past that are left out of the sync,
so the server stops watching them. Regions fill the rest, and those that
do not fit wait for the next sync. A region too big to fit beside the
records stays as rendered.

A sync answered 413 anyway is sent again with half as many regions, or,
when it carried no region, with records in half as many bytes. A region
the server refuses on its own stays as rendered, and syncs again the
next time it goes stale. The module never gives up a region because of
a 413.

## In the browser

The page has one sync in flight at a time. Stale frames that arrive
during it lead to one more sync, which waits as long after the last one
as that one took, and never more than 100 ms. A slow server spaces the
syncs out; one slow answer does not stall the page.

A write that fails sets `data-state="error"` on the field and its trigger
and shows the failure as an error toast, which screen readers announce:
the answer's `error` text, else "Could not save that change." On a page
without the runtime's toasts, the module reads it out in a hidden polite
live region (`#cui-live-status`) instead. Translate the fallback words
with the `live.write_failed` and `live.write_conflict` phrase keys.

A write whose answer never arrives, answers 5xx, or acks without `cur`
or without its own `v` may have committed unseen, so the page syncs its
records again. An ack whose `cur` arrives without `v` still shows `cur`
at once.

A write clicked while another write to the same record is in flight is
based on the version the page shows. A sync that brought another
session's change during the first write does not count, because the
first write's prediction hid it, so the second write gets a 409 rather
than overwrite a change nobody saw.

A region swap puts focus back on the element that had it. The module
finds it by id, by the control it drives (`aria-controls`), by its
sortable row's `data-hui-sort-key` (the row's grip if the grip had
focus), or, for a write trigger, by the mutation, field, record and
value it writes.

## Multiple replicas

With `framework.WithFanout`, a committed change goes to the other replicas
as topic sets (entity, record id, By column values, never other row data)
and each replica matches it against the streams it holds. Installs, below,
also carry a stream's id and its signed-in user id, so treat the fanout as
internal traffic. Only an App that registered a region or field sends: a
worker must run the same live registration as the replicas serving pages,
or its writes reach no page. An App with no live data sends nothing on the
lane. A transaction that wrote more than 64 entities past the
per-transaction bound sends one resync instead, and every replica resyncs
the streams it holds.

A page's sync may land on a replica other than the one holding its
stream; no sticky routing is needed. That replica renders the answer as
the caller and registers nothing itself. It sends an install over the
fanout: the whole topic set of every region and record list the sync
touched, the regions it dropped, and the page's sync number. Only the
replica holding the stream registers it, and only when the stream belongs
to the user the install names. The sync answers 200 once the fanout has
taken the install, and 503 when the fanout refused it or did not take it
within 5 seconds; the page retries a 503.

The serving replica reads before its install arrives, so a change can
commit after the read began and still reach the stream's replica before
the install does. To cover that, the install says which message it had
last heard from each replica before it read. Every replica keeps the
changes it matched lately, its own included (the last 4096, none older
than 30 seconds), and the stream's replica checks the ones past those
numbers against what the install registered. When it no longer holds all
of them, that page resyncs.

Sync numbers only rise. A replica answers 409 to a sync numbered no higher
than one it already saw for the stream, an install's included, and an
install never undoes what a newer sync set or dropped.

Each replica numbers its fanout messages and repeats its last number every
5 seconds, at once when it subscribes, and when it first hears another
replica. A replica that sees a number skipped resyncs every stream it
holds, so a message the fanout lost costs a resync, never a stale page. A
replica not heard from for 15 seconds counts as gone, and every other
replica resyncs the streams it holds, because the gone replica may have
committed a change it never sent. A replica serving pages whose
subscription to the fanout fails tries again after 5 seconds, doubling the
wait up to a minute, and resyncs every stream it holds once it succeeds.

Descriptors are keyed from the app secret, so a page rendered on one
replica syncs on any other; set `GOFASTR_SECRET` on every replica. Without
a secret a single replica uses a per-boot key, and a restart makes open
pages resync from scratch.

## Common mistakes

- **Reading with the unscoped handler in a region.** Render through
  `app.Reader(ctx, entity)` so the region shows what a GET by the viewer
  would. The sync renders as the caller, but only through the reads you
  write.
- **Rendering a "no access" message instead of not-found.** The region
  stays subscribed and the viewer keeps hearing when the record they lost
  changes. Return not-found; the region empties, and the next page load
  shows it again if access returns.
- **Putting option buttons outside a `<form>`.** With script off they do
  nothing. Wrap them in `ui.Form` with `Ctx` set, which also adds the
  CSRF field.
- **Treating signed params as authorized.** A client cannot change
  them, but it can replay a descriptor from a page it kept after it lost
  access. Read through `app.Reader` so the render checks access to what
  the params name on every sync.
- **Trusting a mutation to check write access.** A mutation runs as the
  caller, but nothing runs `Access.Update` for it. Read the record through
  the caller's Reader and check the write yourself, as the example does.
- **Putting long text in region params.** Params travel signed in the
  page, and a descriptor longer than 2048 bytes cannot be verified. Such a
  region renders once as static markup, never syncs, and the error log
  names it. Pass an id and read the text in the render.
- **Checking the version without claiming the row.** Comparing
  `lv.Version(entity, row)` with `c.Version` and then writing lets two writers
  that read the same version both win. Use the conditional update.
- **Mixing JSON names and column names.** Rows carry `projectId`; `live.On`,
  `Params` and `Changed` take `project_id`.
- **Leaving `By` columns out of `Changed`.** It is correct, but every
  region on that column re-syncs. Pass the old and new values when you
  have them. The key is the exception: `id` covers it.
- **Rendering a long list as one region.** Every write to any row
  renders all of them again. Give each row a region on its key, as in
  Lists.
- **Calling `Changed` on `context.Background()` inside a transaction.**
  Use the transaction's `ctx`: on `context.Background()` the change goes
  out at once, before the commit, and survives a rollback.
- **Carrying your own transaction with `db.WithTx` alone.** Nothing holds
  a change until the commit, so `Changed` returns `live.ErrNoCommitQueue`
  and a CRUD write in that transaction logs once and reaches no page. Use
  `db.WithTxQueue` and call the queue's `RunAfterCommit` after `Commit`,
  or `App.InTx`, which does both.
- **Expecting the bus to confirm the user's own write.** The mutation's
  HTTP response is the answer. The bus tells other pages and tabs.
- **Rendering a field outside any region and expecting it to vanish when
  the viewer loses access.** A held field leaves the page when the record
  is written or a region around it re-renders; a permission change alone
  does not mark it.
