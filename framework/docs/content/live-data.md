# Live data

`framework/live` keeps server-rendered regions, fields and small JSON
values current while a page is open. A page follows **channels**: named
addresses such as `project/7`. When the page's stream opens it joins
each address once, and the channel's join function, run as the viewer,
decides whether the viewer may follow it. A committed write bumps the
addresses its entity feeds. The bump names the address, the commit and
opaque tags of the records that changed. The page then reads the
regions and fields that follow that address back through one sync,
rendered as its viewer. No row ever rides the bus, so a frame cannot
leak a row the viewer may not read.

Use it when other people's writes should show up on an open page within a
second. For a counter that can lag a few seconds, a `data-cui-poll` region
is cheaper; see [Reactivity](reactivity.md).

What it costs: while data changes, each open page posts one sync per
batch window. A channel member learns that some record behind an address
changed, though not what changed, and since a bump names opaque record
tags, it can tell two changes of one hidden record from changes of two.
The [reactive load benchmark](benchmarks.md#reactive-load-benchmark)
measures the cost at 20 and 50 writers.

## A board that stays current

Each App has its own live registry, `app.Live()`. Register channels,
regions, fields and mutations on it once, at startup.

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

	// project/{project_id} admits whoever can read the project. A write to
	// an issue bumps its project, the old one and the new one when it
	// moves; any write to issue_blocks bumps every joined project.
	project := lv.Channel("project/{project_id}", func(ctx context.Context, p live.Params) (live.Audience, error) {
		projects, err := app.Reader(ctx, "projects")
		if err != nil {
			return live.Deny, err
		}
		if _, err := projects.Get(p["project_id"]); crud.IsNotFound(err) {
			return live.Deny, nil
		} else if err != nil {
			return live.Deny, err
		}
		return "member", nil
	}).From("issues", "project_id").From("issue_blocks")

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
	}, project)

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

The join is the one gate. It runs when the page's stream joins, on every
recheck, before every `Feed` and value read, and before every region
render, always as the viewer. That includes the first render in the
page: `Region.Render` runs the join of every channel the region follows
before it calls `fn`, so a denied viewer gets an empty element with no
descriptor and `fn` never runs. A page load (a GET or HEAD) and a sync
run each address's join once and share the answer across every region,
nested ones included, keeping at most 1024 answers. On other requests
each top-level `Render` shares one answer with the regions nested in it,
since the handler's own writes may change what a join answers. Return
`live.Deny` for a viewer who may not follow the address,
and an error only for a failure; both refuse. Any other value is the
viewer's audience, a label you choose ("member", "staff") that
`NotifyTo` and `Values` can tell apart.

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

The live endpoints and the stream mount on the App's root router, so
middleware that identifies the user must run there too. Middleware added
only to a route group never runs for a join or a sync: the viewer is
anonymous, the join refuses, and the page empties the region for a
signed-in viewer.

Rows from a Reader or `CrudHandler` use the entity's JSON names
(`assigneeId`, `projectId`). `From`, `filter.Predicate`, `Changed` and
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
| `(*Live).Channel(pattern, join)` | Registers a channel. `pattern` is literal segments and `{param}` segments, such as `project/{project_id}`. An empty param value is a value: `group/{name}` with name `""` is the address `group/`, and a write that moves a row out of the empty group bumps it. A pattern that is one param alone cannot take an empty value, since the address would be empty; Notify, NotifyTo and Send refuse it. `join func(ctx, live.Params) (live.Audience, error)` runs as the viewer and returns the viewer's audience; `live.Deny` or an error refuses. Two patterns that can match one address panic. |
| `(*Channel).From(entity, by...)` | A write to `entity` bumps the channel. Each `by` column fills the param of the same name, from the write's old and new values. With no `by` column, every write to `entity` bumps every joined address of the channel in the tenant. |
| `(*Channel).FromMap(entity, columnToParam)` | `From` for columns whose param has another name. |
| `(*Channel).CheckEachChange()` | Runs the join again for each member before every delivery batch, so a revoked viewer gets no bump between rechecks. It costs one join per member per batch. |
| `(*Channel).Values(read)` | Lets the channel carry a JSON value. `read func(ctx, p, a live.Audience) (rev uint64, obj map[string]any, err error)` returns the current revision and the whole object audience `a` may see. It serves the first paint (`Feed`) and recovery (sync). A nil `read` panics. |
| `(*Channel).Notify(ctx, p)` | Bumps the address at `p` for every joined viewer, naming no record. Staged like `Changed`. |
| `(*Channel).NotifyTo(ctx, p, to, more...)` | Bumps the address only for streams whose join returned one of the listed audiences. Staged like `Changed`. |
| `(*Channel).Send(ctx, p, prev, rev, patch)` | Moves the value at `p` from revision `prev` to `rev` (`rev` must be larger) with an RFC 7396 merge patch, sent to every joined viewer, so it must be safe for all of them. Needs `Values`. Staged like `Changed`. |
| `(*Channel).Recheck(ctx, p)` | Runs the join again, on every replica, for every stream that joined the address. Staged like `Changed`. |
| `(*Live).Recheck(ctx, userID)` | Runs the joins again, on every replica, for every address `userID`'s streams joined; what is now denied is cleared, and the pages re-read and retry what they were refused. Staged like `Changed`. |
| `(*Live).RecheckOn(entity, column)` | Calls `Recheck` for the old and new user ids in `column` whenever `entity` is written. A write whose old value is unknown rechecks every stream of the tenant. |
| `live.Feed(ctx, c, p, key, dst)` | Fills the store slice `dst` from `key` of the channel value at `p` (`key` `""` is the channel's bump counter, for an `int` or `float64` slice) and returns the inert `<template>` that wires it. Show `dst` with its own `Bind`, `BindAttr` or `Computed`; `BindHTML` on it panics on that page. It runs the join as the viewer: a refusal returns an error and no element. A non-empty `key` on a channel with no `Values`, or a value under `key` that does not decode into the slice's type, also returns an error and seeds nothing. A second address for one slice on one page panics. |
| `(*Live).Region(name, fn, channels...)` | Registers a region that follows each channel at the address its params fill in. `fn` renders it as the viewer, on the first page load and on every sync after a bump, and only after the join of every channel it follows admitted the viewer. A region with no channel renders once and never syncs. |
| `(*Region).ForRecord(entity, param)` | Marks the region as showing one record of `entity`, whose key is `Params[param]`. It re-reads only on bumps that name that record, or bumps that name no record. |
| `(*Region).Render(ctx, p)` | The region's HTML inside a wrapper carrying `data-cui-live` (the signed descriptor), `data-cui-live-tag` (a hash of the content), `data-cui-live-ch` (the addresses it follows) and, with `ForRecord`, `data-cui-live-rt` (the record's tag). It runs the joins first: when any of them refuses, the wrapper is empty, carries no descriptor, and `fn` never runs. Rendering with params missing a pattern param panics. |
| `live.Params` | The params of a region or a channel address, `map[string]string`. A region's travel signed, so a client cannot change them. Signing stops tampering, not replay: a descriptor has no issue time and verifies until the app secret rotates. The joins run before every render, the first one in the page included; the render must still check what the params name that no channel covers. |
| `live.Audience`, `live.Deny` | A join's answer. `Deny` (`""`) refuses. |
| `(*Live).Field(entity, column, fn)` | Registers how one column renders. |
| `(*Field).Render(ctx, row)` | The column inside a `<span>` carrying `data-cui-live-field="<entity>.<column>"`, `data-cui-live-id`, `data-cui-live-version` and `data-cui-live-rt`. A field refreshes when a bump on any address the page joined names its record, or names no record. |
| `(*Field).Option(ctx, row, m, value)` | Attributes for a `<button>` that sets the field to `value` through `m`; see below. `m` must be one of this field's mutations: a nil one, or another field's, panics. |
| `(*Field).Mutation(name, fn)` | Registers a mutation of this field at `POST /__gofastr/live/m/<name>`. A request naming another entity or column answers 400 before `fn` runs. `fn` runs in `App.InTx` as the caller. No `Access.Update` gate runs before it: `fn` checks the write itself. |
| `live.Change` | What a mutation receives. `Entity` and `Field` are the mutation's own field. `ID`, `Value` and `Version` (the version the page showed) are client input: check that the caller may write record `ID` and that `Value` is one the field allows. |
| `(*Live).Version(entity, row)` | The version `Field.Render` stamps on a row of `entity`. A mutation compares it with `Change.Version`. |
| `(*Live).VersionColumn(entity, column)` | Versions `entity`'s records by its integer `column` instead of `updated_at`. Every write to the entity must raise it; see Versions. A second, different column for one entity panics. |
| `live.ErrConflict` | Returned from a mutation, it answers 409 with the record as the caller reads it now. |
| `(*Live).Changed(ctx, entity, id, values)` | Stages a write made outside the CRUD routes on `ctx`'s transaction. It goes out after the outer commit and is dropped on rollback or savepoint rollback. Outside a transaction it goes out at once. In a transaction with no commit queue (`db.WithTx` alone) it stages nothing and returns `live.ErrNoCommitQueue`. |
| `framework.WithLiveWindow(min, max)` | Bounds the window live bumps batch over. Defaults: 25 ms and 200 ms. Island updates never wait on it. |

Every name passed to `Region`, `Field` and `Mutation` must be non-empty
and hold none of `# : = . / ? &` or spaces. A second registration of the
same name on one App panics.

### `values` in `Changed`

`values` maps a `From` or `RecheckOn` column to the value it holds, or
to a slice of every value it held across the write (old and new). The
write bumps every address those values spell. A column left out counts
as unknown: the write bumps every joined address of the channel with no
record tag, which is correct and costs more syncs. The replica that bumps
the streams decides which columns are unknown from its own registry, so
a worker whose registry differs still reaches the right pages. The CRUD
seam fills `values` from the row it already reads before an update or
delete, so it never runs an extra query.

A write that spells more than 16 addresses of one channel bumps the
joined addresses that match instead of naming each one.

### Record tags

A bump carries the tags of the records that changed. A tag is an HMAC of
the tenant, entity and id, 8 bytes in base64url. The page matches it
against the `data-cui-live-rt` a field or a `ForRecord` region carries,
but cannot learn the id from it. A member of a channel learns that some
row in it changed, and can tell repeat changes of one row apart, which
joining the channel already shows. Past 32 tags on one address in one
flush the bump names none, and everything that follows the address
re-reads.

### Lists

A region re-renders whole: a list in one region renders every row again
when any of them changes. Give each row a region of its own, on the same
channel, with `ForRecord`:

<!-- gofastr:compile
stmt: wireRows(nil)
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

func wireRows(app *framework.App) {
	lv := app.Live()
	project := lv.Channel("project/{project_id}", func(ctx context.Context, p live.Params) (live.Audience, error) {
		projects, err := app.Reader(ctx, "projects")
		if err != nil {
			return live.Deny, err
		}
		if _, err := projects.Get(p["project_id"]); err != nil {
			return live.Deny, nil
		}
		return "member", nil
	}).From("issues", "project_id")

	row := lv.Region("issue-row", func(ctx context.Context, p live.Params) (render.HTML, error) {
		issues, err := app.Reader(ctx, "issues")
		if err != nil {
			return "", err
		}
		r, err := issues.Get(p["id"])
		if err != nil {
			return "", err
		}
		return render.Tag("li", nil, render.Text(fmt.Sprint(r["title"]))), nil
	}, project).ForRecord("issues", "id")

	lv.Region("issue-list", func(ctx context.Context, p live.Params) (render.HTML, error) {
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
		var out render.HTML
		for _, r := range rows {
			out += row.Render(ctx, live.Params{"project_id": p["project_id"], "id": fmt.Sprint(r["id"])})
		}
		return out, nil
	}, project).ForRecord("projects", "project_id")
}
```

A write to one issue re-reads that issue's row region on every page that
shows the project, and nothing else: the list is `ForRecord` on the
project, so only a bump that names the project, or names no record,
re-renders it. Writes that change which rows show, such as a new issue
or an issue moving project, need the list too: bump it with `Notify`,
which names no record, from the code that makes them.

All the rows follow one address, so the page joins one channel however
many rows it shows. A page joins at most 64 addresses. Addresses past
that are skipped, and the regions that follow them refresh only on a
reconnect, when the tab comes back into view, and after the page's own
writes.

### Channel values

A channel with `Values` carries a JSON object, read for each audience. A
page wires its keys into store slices with `Feed`, and a write moves
them with `Send`, a merge patch that travels on the bus:

<!-- gofastr:compile
stmt: wireCounts(nil, nil)
-->
```go
import (
	"context"
	"database/sql"

	"github.com/DonaldMurillo/gofastr/core-ui/store"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/live"
)

var openCount = store.New("project").Int("open", 0)

func wireCounts(app *framework.App, sqlDB *sql.DB) {
	counts := app.Live().Channel("counts/{project_id}", func(ctx context.Context, p live.Params) (live.Audience, error) {
		projects, err := app.Reader(ctx, "projects")
		if err != nil {
			return live.Deny, err
		}
		if _, err := projects.Get(p["project_id"]); err != nil {
			return live.Deny, nil
		}
		return "member", nil
	}).Values(func(ctx context.Context, p live.Params, _ live.Audience) (uint64, map[string]any, error) {
		var rev uint64
		var open int
		err := sqlDB.QueryRowContext(ctx,
			`SELECT counts_rev, open_count FROM projects WHERE id = $1`, p["project_id"]).Scan(&rev, &open)
		return rev, map[string]any{"open": open}, err
	})

	// In a page: the slice starts at the viewer's value and follows it.
	page := func(ctx context.Context) error {
		_, err := live.Feed(ctx, counts, live.Params{"project_id": "7"}, "open", openCount)
		return err
	}
	// After a write that moved the count from revision 41 to 42.
	write := func(ctx context.Context) error {
		return app.InTx(ctx, func(ctx context.Context, _ *sql.Tx) error {
			return counts.Send(ctx, live.Params{"project_id": "7"}, 41, 42, map[string]any{"open": 12})
		})
	}
	_, _ = page, write
}
```

The page applies a patch only when `prev` is the revision it holds. Any
other patch, a lost frame or a reconnect reads the value again through
the sync, and a snapshot older than what the page holds never applies.
A value is at most 16 KiB and 16 levels deep and a patch at most 4 KiB,
and neither may hold a `__proto__`, `constructor` or `prototype` key; the
server refuses both. The browser checks the same shape again, in objects
and arrays at every depth, on a patch, a sync's value and a `Feed` the
page renders, and applies none of a value that fails. Values reach the
page as text only: on a page where `Feed` fills a slice, the slice's
`BindHTML` panics, and so does a `Feed` into a slice `BindHTML` already
rendered there. A `store.Computed` that reads the fed slice, directly or
through another computed, counts as fed too: its `BindHTML` panics on that
page in either order. Use `Bind`, which escapes the value.

`Feed` decodes the value under `key` into the slice's type with JSON
rules, so a `store.String`, `store.Int` or `store.Bool` slice takes a
JSON string, integer or boolean, and a `store.JSON[T]` slice takes
whatever decodes into `T`. Key `""` feeds the bump counter and needs an
`int` or `float64` slice. A value that does not decode, such as
`"twelve"` for an `Int` slice, makes `Feed` return an error, as does a
non-empty `key` on a channel with no `Values`.

A key the value lacks, or holds as `null`, seeds the slice's zero value
on the server. In the browser, a key the value lacks or a patch deletes
(`null` in the patch) sets the slice to `null`.

The revision must keep rising for the life of the address, across a
deletion and recreation of the value too. A page drops any snapshot
older than the one it holds, so a value recreated at revision 1 after
reaching 40 stays stale on open pages until it passes 40. Keep the
revision in a counter that outlives the row, or derive it from a
sequence.

### Rechecks

A join decides what a viewer may follow when the stream opens. When a
permission changes later, run the joins again:

- `RecheckOn("team_memberships", "user_id")` rechecks the user whose
  membership a write moved.
- `lv.Recheck(ctx, userID)` and `channel.Recheck(ctx, p)` cover a change
  the code knows about, such as a project made private.
- Every replica also rechecks its streams in the background, at most 256
  joins a minute per tenant: 128 for one signed-in user's streams and
  64 for all of the tenant's anonymous streams together. A stream past
  its share goes first the next minute, up to 1024 such streams and 2
  per user (or per tenant's anonymous streams). Each stream runs its own joins;
  no answer is shared between streams. The three calls above never count
  against this budget.

An address that is now denied leaves the stream, and the page gets a
clear frame before any later bump. It empties every region that follows
the address at once, a form with unsent edits included, and drops the
values it fed. A field follows no address, so the clear also re-reads
every record the page holds: a field outside every region whose record
the viewer lost leaves the page, and a sync answer read before the clear
moves no field. A viewer whose access comes back gets a recheck frame,
and the page joins the addresses it was refused again on a new stream,
so the regions fill without a reload.

Only a real refusal clears. A refusal counts even when it comes back
just after the recheck's 2 second deadline. A join that returns an
error other than not found, 401 or 403, or misses that deadline, leaves
the address as it was. A requested recheck frame still goes out when
the check ends, so the page can rejoin addresses it can now see. The
new stream runs its own joins before it admits the viewer.

An explicit check retries its own addresses after about 5 seconds.
Repeated failures double that delay up to about a minute. If a new
address fails while others wait, they retry together at the earlier
of the existing deadline and the new address's first retry. A repeat
failure for an address already waiting leaves the deadline alone.
Changes held by `CheckEachChange` wait for an answer. A periodic check that runs
joins but gets no answer immediately requests an explicit check of
just the affected addresses. If the join budget runs out, the periodic
check retries separately under the same budget. It never adds other
addresses to the explicit retry.

A sync returns 500 if a join gives no answer, including a nested
region's join. A refusal from the region's own render still marks that
region gone. The browser retries the failed sync in smaller batches.
For example, if the check for one card fails and the viewer has lost
access to another, the first card keeps its old content and the second
empties as soon as its own sync confirms the refusal.

A stream also closes when the request's user or tenant is no longer the
one it was admitted as, checked before every frame and every recheck. The
page reconnects and joins again as the new one.

All open tabs of one viewer share one stream, so many tabs do not use up
the browser's six connections to a host over HTTP/1.1. One tab holds the
stream, joined to what every tab follows, and passes its frames on over a
`BroadcastChannel`; a tab applies only what is said of addresses it
follows. When the holding tab closes, or the browser freezes it, another
opens a stream and every page reads its live data again, so nothing is
missed. A tab out of sight stays live, and reads what changed when it is
seen.

Tabs share only under one user, tenant and sign-in session. The server
signs these into the stream's address and checks them against the request
that opens it; after a sign-in or sign-out, tabs rendered before it each
hold their own stream. So a `Join` must decide from the user, the tenant
and the sign-in session. One that reads anything else from the request,
such as a cookie of your own, answers for every tab that shares.

These hold a stream of their own: a page with a `data-cui-push` island or
declared presence, a tab whose addresses do not fit in one join beside
the others', a user signed in by code that names no session
(`handler.SetCredential`), and a browser without `BroadcastChannel`.

### Knowing the page is stale

The runtime tells the page when what it shows may be out of date, and
draws nothing: each app shows it the way it wants. Two things make a
part of the page stale:

- The server holds the changes of an address because a check of the
  viewer's access got no answer. The stream sends a stale frame naming
  those addresses. It sends a fresh frame once all of them have
  answers or have been cleared. An explicit check queued for the same
  address during a retry must also finish. A periodic check waiting
  for its share of the join budget does not delay the fresh frame.
  While it waits, later changes of the address reach the page without
  their data: a value patch arrives as a plain "read this again" bump,
  and the sync that reads it runs the join first.
- A sync failed (an error status, a refusal the page does not retry, a
  timeout or no network). Each affected region, channel value or
  record counts toward `syncFailing` until the page applies an answer
  for it, clears it or stops showing it. A response from a replaced
  stream has no effect. If a clear makes the page read a record
  again, the record stays stale until that read settles.

A region stays stale while either cause holds. One that comes into the
page while its address is stale is marked as it arrives.

A swap is silent for a screen reader. Put `data-cui-live-say="Marcus wrote:
…"` on an element inside the region and the page speaks those words when a
swap changes them. While someone is typing in a region its new content waits;
an element there with `data-cui-live-held` and `hidden` is shown meanwhile, to
say that something changed. Its words come from the content that waits, so it
can name what happened and who did it.

A region inside a form waits while that form is being sent, and for a moment
after a send that went through, so the page can go on to the answer.

A viewer who signs out in another tab, or is removed, loses every channel, and
the regions empty at once. Put words for that outside the regions, on an element
with `data-cui-live-lost` and `hidden`: the page shows it while every address it
follows is denied, so an open page says why it went blank.

```html
<p data-cui-live-lost hidden role="alert">You are signed out. <a href="/sign-in">Sign in again</a></p>
```

A stale region carries `data-cui-live-stale`. `window.__gofastr.liveStatus`
holds `{stale, addresses, syncFailing}`, updated in place, and
`gofastr:live-status` fires on `document` each time the addresses or
`syncFailing` change, with that object as `detail`. The page refreshes on
its own when the server answers, so the app only has to say so:

```js
document.addEventListener('gofastr:live-status', (e) => {
  document.getElementById('stale-note').hidden = !e.detail.stale;
});
```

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

1. The page renders regions, fields and feeds as usual. Each carries the
   addresses it follows in `data-cui-live-ch`. Declaring a channel,
   region or field registers `core-ui/live`'s `live`, `live-region`,
   `live-field`, `live-value` and `live-write` browser modules, so a page
   that renders one loads them and an app without live data ships none.
2. The `/__gofastr/sse` stream opens with `j`, the base64url JSON array
   of the addresses the page follows. The server runs each channel's
   join as the viewer, then sends the ready frame first:
   `{"ready":1,"denied":[...],"skipped":[...]}`. The page reads
   everything it shows once, which covers any write that landed between
   the page render and the join. Every frame on the stream has an SSE
   `id:` one above the last.
3. A committed write bumps the addresses it feeds:
   `{"b":[{"k":"project/7","x":"c1","r":["Zk3a..."]}]}`. `k` is the
   address, `x` the commit id, `r` the record tags (left out: every
   record). A `Send` entry adds `pv`, `v` and `p`, the patch. `"q":1`
   marks a bump that stands for a patch sent without its data: the page
   reads the value again and does not count it.
4. The page posts `POST /__gofastr/live` with the regions, records and
   values a bump reached. The server runs the joins again and renders
   as the caller.
5. `{"clear":[...]}` empties what follows those addresses at once.
   `{"recheck":1}`, `{"r":1}` or an id gap makes the page re-read
   everything and rejoin what it was refused. Every ready frame, a
   rejoin's included, makes it re-read everything, empty what the ready
   denies at once, and drop any sync answer read before it.
6. `{"stale":[...]}` names every address whose changes the server holds
   because a check got no answer; `{"fresh":1}` says none waits any
   more. A new stream starts fresh. See [Knowing the page is stale](#knowing-the-page-is-stale).

### Sync

```
POST /__gofastr/live
{"regions":[{"i":0,"d":"<descriptor>","tag":"9f2c"}],
 "recs":{"issues":{"42":"v17","43":"v4"}},
 "fields":{"issues":["status"]},
 "values":["counts/7"]}
->
{"regions":{"0":{"tag":"a1","html":"..."}},
 "gone":[2],
 "recs":{"issues":{"42":{"v":"v18","f":{"status":"<html>"}}}},
 "lost":{"issues":["43"]},
 "values":{"counts/7":{"v":"42","o":{"open":12}}},
 "denied":[]}
```

- The sync is stateless: it registers nothing, so it can land on any
  replica.
- `i` is the region's index in this sync. A region whose tag did not
  change comes back empty.
- A region whose join denies, whose descriptor fails to verify, or whose
  render answers not-found, 401 or 403, goes in `gone` with no html. The
  page empties it and keeps its element.
- `recs` names entities with a registered field and ids that are
  non-empty, at most 256 bytes, free of control characters and a value of
  the entity's key (canonical decimal for an integer key, a UUID for a
  UUID key). Any other entity or id goes in `lost` unread, as does a held
  record the viewer cannot read or that no longer exists, so the answer
  does not tell which entities exist or what their keys look like. More
  than 1000 ids of one entity (one IN list) answer 413.
- A sync that lists one name and params twice answers 400 before any
  join or render, even when the two descriptors were signed under
  different keys. The browser module sends each once and hands the
  answer to every region on the page with the same descriptor; when
  those regions show different content it sends no tag, so the answer
  carries the HTML. A region of the same name and params signed apart,
  say for the viewer before a sign-in, goes in a later sync on its own
  signature, so a signature that no longer verifies empties only the
  regions that carry it.
- The answer holds at most 4 MiB (`MaxSyncAnswer`) of region HTML,
  record fields and values, counted as JSON encodes them. Past that the
  sync answers 413 and the browser module splits it. A region past the
  cap on its own stays as rendered.
- `values` names channel addresses. Each comes back read as the viewer's
  audience, or in `denied`.
- A region whose render returns an error while the page renders comes
  out empty with no descriptor, so it never syncs. So does a region one
  of whose joins refuses the viewer; its render never runs.
- The descriptor binds the viewer's user id and tenant. A descriptor
  rendered for one user verifies for no other.
- A caller that hung up answers 499 and logs nothing.
- A sync gets 5 seconds for its joins, renders and reads. Past that it
  answers 503. The browser splits the request as it does for 413 and
  500, so a page whose full re-read takes longer can still finish in
  smaller syncs.

### Receipts

Every same-origin write the runtime sends carries
`X-Gofastr-Live-Want`, the page's addresses in the `j` encoding (a call to
the runtime's `fetch` with a `Headers` object goes out without it; pass
plain headers). The
answer carries `X-Gofastr-Live-Changes`: the bumps the write's own
commits made on those addresses, `{"b":[...]}` in the frame's shape,
with value patches read as the writer's audience. Every entry passes the
writer's join, run after the commit, so a writer never learns of a bump,
record tag or commit on an address its join refuses, one its own write
just revoked included. The page applies them before the stream delivers the
same commit, and remembers the last 1024 effects for 60 seconds, an
effect being a commit's bump of one address or its patch to one revision
there, so each effect applies once whichever path brings it first. A writer whose
stream lags still sees its own write at once. The receipt middleware runs
innermost, inside every `App.Use` middleware whether it was added before
or after the first live registration, so the receipt reads the user and
tenant your auth and tenant middleware set, the same ones the handler
commits under.

### Mutations

```
POST /__gofastr/live/m/set-status
X-Gofastr-Live-Want: WyJwcm9qZWN0LzciXQ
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
`completed_at` with `status`, reaches the writer's page at once.
core-ui/live sends every field it holds of the record.

A mutation that fails answers the status its error carries, 404 for a
record the caller cannot read, 403 for `crud.ErrForbidden`, 400 for a
CRUD validation error, 422 for a refused state transition and, when a
`Before` hook refused the write, the hook's status, as the CRUD routes
do; anything else is a 500 and is logged.

`e` and `field`, in the body or the query, name the field the mutation
writes. Either may be left out; one that names another entity or column
answers 400 before the mutation runs. The browser module sends both from
`data-cui-live-set`, and `Option` puts them in the button's `formaction`
for the form post. Like any write, the answer carries its receipt in
`X-Gofastr-Live-Changes`.

`Option` returns `type="submit"`, `name="value"`, `value`,
`formmethod="post"` and a `formaction` holding the record, field and
version, so the button works as a plain form post with scripting off. The
server answers that post 303 to the same-origin page in `Referer`, else
`/`, once the write commits. A refused post answers its error status with
a short HTML page that names the reason, `Updated elsewhere` for a 409
unless a hook refused the write, and links back to that page, so a page
without script never shows a refused write as done. `Option` also returns `data-cui-live-m` (the mutation),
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
| Addresses one stream joins | 64, each at most 256 bytes, `j` at most 4 KiB | The browser module joins the first 64 that fit and lists the rest as skipped; the server refuses a `j` past the bounds before the stream takes a seat. |
| Join time at admission | 2 seconds | The addresses still waiting are denied. |
| Join time for one receipt | 2 seconds, at most 64 joins, one per address the write's commits hit | The entries still waiting are left out. |
| Time one sync takes | 5 seconds | The server answers 503 and the browser module sends it again in halves, then retries later. |
| Background rechecks | Per replica per minute, 256 joins per tenant, of them 128 per signed-in user and 64 for all anonymous streams; 256 tenants and 4096 users with a share of their own | The rest wait, and the streams that waited go first the next minute, up to 1024 of them and 2 per user (or per tenant's anonymous streams). Past the table bounds, the remaining tenants share one more share, and so do the remaining users. |
| Joins named by one client's stream requests | 2048 at once, refilled at 256 a second, per client (the signed-in user in its tenant, else the address); 4096 clients with a rate of their own | The stream answers 429 before it takes a seat, and the page reconnects later. Past 4096 clients the rest share one rate. |
| Regions in one sync | 256 | The browser module sends the rest in the next sync; the server answers 413. |
| Records held in one sync, across entities | 1024 | The browser module leaves the rest out of that sync; the server answers 413 to a sync that lists more. |
| Records of one entity held in one sync | 1000, `filter.MaxINListEntries` | The server answers 413. The browser module sends at most 256 per entity. |
| Values in one sync | 64 | The browser module reads the rest in the next sync. |
| Changes sent per transaction, savepoints included | 256 | The rest collapse to one entity-wide change per entity. A released savepoint's changes join its parent's under the same bound; a rolled-back savepoint counts for nothing. |
| Entities one transaction sends entity-wide | 64 | Every stream of the tenant re-reads everything. |
| Envelope sent per transaction | 64 KiB as encoded | Every stream of the tenants it names re-reads everything, after the rechecks the transaction asked for. If those rechecks still do not fit, the tenant with the longest list of them gets a recheck of every stream of that tenant instead, then the next longest, until the envelope fits. Other tenants keep the rechecks they asked for, and tenants that asked for none see none. Only when one reset per tenant does not fit does every stream of every tenant recheck and re-read. |
| Record tags per address per flush | 32 | The bump names no record. |
| Commit ids per address per flush | 8 | The bump names no commit, so it is never skipped as a duplicate. |
| Live work pending in one stream's mailbox | 256 addresses, 64 patches, 16 KiB | One reset frame. |
| A channel value, a patch | 16 KiB and 16 deep, 4 KiB | The server refuses it. |
| Receipt header | 4 KiB, counted after every non-ASCII character becomes a `\u` escape | The receipt says `{"r":1}` and the writer re-reads everything. |
| Sync and mutation body | 64 KiB | 413 |
| Sync answer, `MaxSyncAnswer` | 4 MiB of region HTML, record fields and values, as JSON encodes them | 413, and the browser module sends it again in halves. |
| One name and params in one sync | Once | 400 |
| Bump window, `framework.WithLiveWindow` | 25 ms, growing to 200 ms while bumps keep coming | A bump waits out the rest of the window since the last frame. One that comes later goes out at once, and a gap of 400 ms resets the window to 25 ms. |

Closing a stream removes every index entry it held.

The browser module keeps each sync body under 60 KiB. Records take at
most 30 KiB of it, and the records past that are left out of the sync.
Regions fill the rest, and those that do not fit wait for the next sync.
A region too big to fit beside the records stays as rendered.

After a 413, 500 or 503, the browser halves the number of regions and
values per sync. With at most one of each, it halves the record byte
budget. When a sync with one item of each remaining kind still fails,
the browser sends regions, values and records separately, in turn.
Only items sent in a failed sync move to the back of their queue.
All 500s trigger this split because the response does not distinguish
an unanswered join from another server error. A new stream restores
the full bounds and sends the kinds together.

A lone item that gets a 413 stays as rendered until another bump
reaches it. After a 500 or 503 the browser waits before retrying it,
behind the rest of its kind.

## In the browser

The page has one sync in flight at a time. Bumps that arrive during it
lead to one more sync, which waits as long after the last one as that
one took, and never more than 100 ms. A slow server spaces the syncs
out; one slow answer does not stall the page. A bump that reaches
nothing the page reads, such as a feed's bump counter alone, posts no
sync.

When the page comes to follow a new address, for example after a region
swap, it opens a second stream with the new set beside the open one and
retires the old one when the new one's first frame arrives, so no bump
falls between them. A set that only shrank waits 2 seconds first.

A region that arrives after the stream was admitted, by a client
navigation for example, is read once at once, since it may have been
rendered before a change the stream already brought. One that follows an
address the page did not follow yet waits instead for the new stream's
first frame, which re-reads every region, so it is read once, not twice.

A region, field or feed that arrives inside another region's swap is not
read again, unless a bump or a clear that reaches it came after that
swap's sync went out. Then it is, because the swap's content may be older
than the change.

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

Such a write keeps `data-state="error"` on its field even when the sync
then shows a newer version, and even when that version is the write's
own commit. The page cannot tell: the answer and its receipt are lost,
a stream entry's commit id is not tied to the request that made it, and
the sync names no commit. So a change another session made never clears
the error, and the error stays until a later write of that field gets an
answer.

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

With `framework.WithFanout`, each committed transaction goes to the other
replicas as one envelope: for each change, the entity, the tenant, the
record id, the `From` column values and the record tags, never other row
data, and for `Send` the patch you passed. Treat the fanout as internal
traffic. Each replica bumps only the streams it holds. Only an App that
registered live data sends: a worker must run the same live registration
as the replicas serving pages, or its writes reach no page.

The sync registers nothing, so a page's sync can land on any replica; no
sticky routing is needed. Rechecks travel the fanout too, so `Recheck`
on one replica reaches the user's streams on every replica.

Each replica numbers its fanout messages and repeats its last number every
5 seconds, at once when it subscribes, and when it first hears another
replica. A replica that sees a number skipped checks every stream it
holds and then has each re-read everything, so a message the fanout lost
costs a re-read, never a stale page. A replica not heard from for 15
seconds counts as gone, and every other replica does the same, because
the gone replica may have committed a change it never sent. A replica
serving pages whose subscription to the fanout fails tries again after 5
seconds, doubling the wait up to a minute, one try at a time, and resets
its streams once it succeeds.

Descriptors and record tags are keyed from the app secret, so a page
rendered on one replica syncs on any other; set `GOFASTR_SECRET` on every
replica. Without a secret a single replica uses a per-boot key, and a
restart makes open pages re-read from scratch.

### Rolling deploys

Live data travels on its own fanout topic, `gofastr.live`, which releases
without live data never publish on or subscribe to. So during a deploy
that adds live data, the old replicas and the new ones ignore each
other's live traffic. A page whose stream lands on an old replica gets no
live frames. When it reconnects to a new replica, the stream's first frame
makes the page re-read every region, field and value it holds, so it
catches up on what it missed.

A page rendered by a new replica can show fields of an entity an old
replica registers no field for; when it syncs on that old replica, the
sync answers those records `lost` and the page removes their fields until
it reloads.

## Security

The join is the one gate. A stream, a region render, a sync and a write's
receipt each run it as the viewer before they hand over anything about an
address. A refused address, an unknown one and one whose join failed look
the same on the wire.

The answers look the same, but the time they take does not. An address
that matches no channel pattern is refused without a join, while one that
matches runs its join, which usually reads the database. So a caller who
times many stream or sync requests can learn which channel patterns
exist. A value address on a channel without `Values` is refused just as
fast, and a held record of an entity no field renders is answered `lost`
with no read. Keep secrets out of channel patterns and entity names, and
put a [rate limit](rate-limit.md) in front of `/__gofastr/sse` and
`/__gofastr/live` if this probing matters to you.

The sync answers `lost`, not an error, for a held record of an unknown
entity or with an id the entity's key cannot hold, so its status says
nothing about your schema. The mutation endpoint answers 404 for a name
no mutation has and 400 or 415 for a bad request to one that exists.
Mutation names are not secret: every page that renders an `Option` puts
its name in the button's `formaction`.

A write's receipt runs the writer's join after the commit, once for each
address the write's commits hit, at most 64 joins in 2 seconds. A writer
whose join refuses an address gets no entry for it, so a write cannot be
used to probe which records sit on channels the writer cannot join.

One sync refuses with 400 a body that lists one region and params twice,
before any join or render, holds its answer to 4 MiB and stops after 5
seconds, so a body that lists one large public region 256 times costs
nothing, and 256 different ones cost at most 4 MiB of answer.

A stream's admission stops running joins once its 2 seconds are up or
the client hangs up. Before a stream takes a seat, the addresses it asks
for are charged to its client, the signed-in user of the request's
tenant or else the caller's address: 2048 joins at once, then 256 a
second. A client past that gets 429 and the page reconnects later. One
page with many regions stays far below it. The joins are charged first,
so a stream the stream caps then refuse has still spent them.

Behind a reverse proxy, every anonymous viewer has the proxy's address
until you list the proxy in `AppConfig.TrustedProxies` (or
`uihost.WithTrustedProxies`). Until then they all share one join rate and
one per-client stream cap.

The background recheck has a budget per tenant and, inside it, per
signed-in user, with one small share for all anonymous streams of a
tenant. One user, or a crowd of anonymous streams, cannot use up the
rechecks of another user or another tenant, and a stream the budget put
off goes first the next minute. `Recheck`, `Channel.Recheck` and
`RecheckOn` never wait for this budget, and a commit big enough to reset
its tenant still runs them first.

A reset whose check the budget puts off still sends its reset frame at
once, so the page re-reads through the sync, which runs every join. Until
the stream's own check runs, nothing waits for it: its bumps go out
naming no record, and a value patch goes out as a quiet bump (`"q":1`)
without its data, so the page reads the value again through the sync and
does not count a bump on the feed's bump counter. A bump that names no
record makes the page read every record it holds again, so while the
check waits, each bump on a busy address costs a page with many fields a
sync of all of them. We accept that cost: it stops when the stream's
check runs, and the budget's shares bound how long that takes.

A channel value other people wrote never becomes markup on the page. On
the server, `BindHTML` panics on a fed slice and on any `store.Computed`
that reads one. In the browser, the runtime reads the page's `Feed`
templates at boot and before each navigation's seed merge, and an
html-mode binding of a fed slice, or of a computed over one, sets text
instead. That holds for the first paint, a client navigation's seed, a
navigation between two pages that feed the slice from one address, and
a value a feed left behind after it leaves the page. A `Feed` template
that arrives after the page loaded counts as soon as it lands, before
any value that came with it: in an outlet fill of a client navigation, in
a deferred outlet's part (with or without a seed), in a live region's
update, or in any other swap the live-value module reads. The server
check runs per request, so it cannot see a `BindHTML` on the page and a
`Feed` in a deferred part, which are two requests; the browser covers
that case.

A join runs on each stream's own request context, and no answer is shared
between streams, not even two of one user's. So a join may depend on the
request's session, such as a token's scopes or a step-up the session
passed, and not only on the user id.

## Common mistakes

- **Reading with the unscoped handler in a region or a join.** Read
  through `app.Reader(ctx, entity)` so the join and the region see what a
  GET by the viewer would.
- **A join that admits more than the regions show.** The join is the
  gate for bumps: a member learns when some row in the channel changes.
  If a channel feeds rows some members may not read, split it into a
  channel per audience, or use `NotifyTo`.
- **Rendering a "no access" message instead of not-found.** A region the
  viewer may no longer read should answer not-found. It empties, and a
  recheck after access returns fills it again.
- **Putting option buttons outside a `<form>`.** With script off they do
  nothing. Wrap them in `ui.Form` with `Ctx` set, which also adds the
  CSRF field.
- **Treating signed params as authorized.** A client cannot change
  them, but it can replay a descriptor from a page it kept. The joins run
  before every render, the first one in the page included; check
  anything the params name that no channel covers.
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
- **Mixing JSON names and column names.** Rows carry `projectId`; `From`,
  `Params` and `Changed` take `project_id`.
- **Leaving `From` columns out of `Changed`.** It is correct, but every
  joined address of the channel re-reads. Pass the old and new values when
  you have them.
- **A channel per row.** `issue/{id}` makes a board of 500 cards join 500
  addresses, past the 64 a page may join. Put the rows on their
  project's channel and give each row region `ForRecord`.
- **Calling `Changed`, `Notify` or `Send` on `context.Background()`
  inside a transaction.** Use the transaction's `ctx`: on
  `context.Background()` the change goes out at once, before the commit,
  and survives a rollback.
- **Carrying your own transaction with `db.WithTx` alone.** Nothing holds
  a change until the commit, so `Changed` returns `live.ErrNoCommitQueue`
  and a CRUD write in that transaction reaches no page. Use
  `db.WithTxQueue` and call the queue's `RunAfterCommit` after `Commit`,
  or `App.InTx`, which does both.
- **Forgetting the recheck.** A join runs when the stream opens. A
  permission change after that needs `RecheckOn`, `Recheck` or
  `CheckEachChange`; the background recheck alone may take minutes on a
  busy replica.

## Reference app

`examples/teamwork` is a small issue tracker shared by three teams, with
no generated CRUD route and no app JavaScript. Run it with
`go run ./examples/teamwork`; it listens on `localhost:8090` (or `$PORT`)
and seeds three people. Open two browsers as two of them to watch a
change travel.

- Its entities are headless, and each gets one SQL read gate as
  `BeforeList` and `BeforeGet` hooks: you read a project if you are on
  its team, an issue if you read its project, and a blocker link only if
  you read both ends. Every read goes through `App.Reader`, so lists,
  counts and `CountRelated` apply the gate.
- A project page joins one channel, `project/{id}`, whose join admits a
  member of the project's team. The list, the board and the issue drawer
  are regions that follow it; priority and status are fields with
  `Field.Option` buttons, written through the `issue-priority` and
  `issue-status` mutations.
- Each command runs in `App.InTx`, reads its target as the caller and
  claims an integer `version` column with a conditional `UPDATE`; losing
  the claim is a 409.
- Removing someone from a team reruns their joins
  (`RecheckOn("team_memberships", "user_id")`), which empties their open
  pages of that team's projects at once.
- `issue_links` has no project column, so closing a blocker calls
  `Changed` for each issue it blocks (`touchBlocked` in `commands.go`).
  The fields stay versioned by `updated_at`, not by `VersionColumn`,
  because a board move through `UpdateOne` does not raise `version`.

`go test ./examples/teamwork/` checks that no cross-team row reaches a
list, a count, a detail page, a blocker badge or an SSE frame, and drives
two people side by side in headless Chrome; `-short` skips the browser.
