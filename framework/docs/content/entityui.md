# Entity screens (entityui)

`framework/entityui` builds server-rendered list, create, and record screens directly from an entity's schema, `Display` config, and `States`. Generated apps call it, `battery/admin` composes it, and any hand-written screen can embed its builders as ordinary `ui.Component` values.

EntityUI draws no client islands. It reserves three internal routes beneath each entity it owns — `POST _bulk`, `GET _export.csv`, and `POST _pick` — and refuses custom entity endpoints that collide with those method/path pairs in either registration order.

## Setup

Create one `*entityui.UI` per app after registering the entities referenced by your `Extensions` (entities registered later still receive their bulk, export, and picker routes). Calling `App.EntityUI` twice panics so your screens and `battery/admin` always share one instance:

<!-- gofastr:compile
import "context"
import "github.com/DonaldMurillo/gofastr/framework"
import "github.com/DonaldMurillo/gofastr/framework/entityui"
var fwApp *framework.App
var ctx = context.Context(nil)
stmt: _ = appUI
-->
```go
appUI := fwApp.EntityUI(entityui.Extensions{})
```

`App.EntityUI` validates every entity, field, and view name in `Extensions` at boot and panics immediately on a mismatch (`UI.CheckEntity` runs the same checks for entities registered afterwards).

## Mounting app-owned screens

Builders return components without an outer page frame (`ui.Container`), so wrap them in your layout container:

| Screen | Default route | Builder |
| --- | --- | --- |
| List | `/deals` | `appUI.List("deals").Base("/deals")` |
| Create | `/deals/create` | `appUI.Create("deals").Base("/deals")` |
| Record | `/deals/{id}` | `appUI.Record("deals", id).Base("/deals")` |

<!-- gofastr:compile
import "context"
import "github.com/DonaldMurillo/gofastr/framework/entityui"
import "github.com/DonaldMurillo/gofastr/framework/ui"
var appUI *entityui.UI
var ctx context.Context
-->
```go
page := ui.Container(ui.ContainerConfig{}, appUI.List("deals").Base("/deals").RenderCtx(ctx))
_ = page
```

Key routing details:
- **Composite keys:** register one path segment per key column (for example `/enrollments/{student_id}/{course_id}`) and pass `entity.JoinKey` of the params as the record `id`.
- **Create route:** default links (New, Duplicate, Create another, related-list Add, picker New) target `<base>/create`. To use another path (like `/deals/new`), configure one shared function with `WithCreatePath` and register your screen at the same path:

<!-- gofastr:compile
import "github.com/DonaldMurillo/gofastr/framework/entity"
import "github.com/DonaldMurillo/gofastr/framework/entityui"
var appUI *entityui.UI
-->
```go
createPath := func(e *entity.Entity) (string, bool) {
	return "/" + e.GetName() + "/new", true
}
appUI = appUI.WithCreatePath(createPath)
```

Returning `false` hides create links for that entity. Use `WithRecordPath` to customize record URLs and `WithAPIPath` to customize write endpoints.
- **Missing route detection:** the first time a list renders record links pointing at an unregistered route, entityui logs a warning (`entityui: list rows link to a path no screen serves`). Pass `.NoLinks()` to disable row links.
- **Form wire names:** form inputs submit using the CRUD handler's JSON wire key (`WireName` or default camelCase, e.g., `addressLine1` for `address_line_1`), so validation errors bind directly back to each field.
- **JSON defaults:** create forms render JSON defaults as JSON text. They preserve pre-encoded JSON and serialize typed Go maps and slices.
- **Decimal inputs:** a `schema.Decimal` input steps by its column's scale: four digits for the default `DECIMAL(19,4)`, eight for a `RawType` of `NUMERIC(20,8)`. The `money` input steps by at most two digits.
- **Server-owned columns:** `Scope.OwnerField`, `MultiTenant` tenant columns, auto-generated primary keys, and state/stamp fields never render as editable inputs. Caller-assigned primary keys (composite keys or required non-auto keys) render on Create, become read-only on Record, and clear on Duplicate.

## List screens

`appUI.List(name)` renders a responsive `ui.DataTable` (collapsing to two-line `ui.ResponsiveRows` cards on narrow viewports) driven by `Display`:

- Columns from `Display.Columns` (falling back to key columns if empty), with title links to the record; `?sort=` honours only shown, queryable, non-omitted, non-JSON columns, and `?cols=` stays inside the list's offered columns without re-adding an excluded or omitted title field
- View tabs (`Display.Views`), one-click facet chips (`Display.Facets`), search box (`EntityConfig.SearchFields`), filter chips, sort headers, and pagination; when the caller cannot read a relation's target entity, the column draws muted and is excluded from facets, filters, filter rows, saved views, sorts, stats, and charts
- Row menu with Open, Duplicate (`.Duplicate()`), and Delete (`.Delete()`)

Optional power-user controls (off by default on app screens, on in `battery/admin`):
- `.QueryBox()` — structured query expression bar
- `.ColumnsMenu()` — toggle visible columns
- `.Deleted()` — trash view and restore for `Scope.SoftDelete` entities. Requires a signed-in user even on `Public` entities: anonymous callers do not see the Deleted tab, its count, or soft-deleted rows, and anonymous posts to `<write base>/<id>/_restore` or `_purge` return `401`.
- `.SavedViews()` — save and recall named filter combinations. Filters are checked against the caller's queryable fields (excluding relations whose target the caller cannot read) when saving, opening, and counting saved-view tabs; a stored view whose filter no longer passes shows the stale-view notice, leaves its tab count blank, and applies nothing. A successful native save or delete returns to the original list URL if adding or removing the selected view would produce a redirect longer than 2,048 bytes.
- `.TabCounts()` — row badges that count the same result as each tab's link, including filters submitted through the query box. Switching from a saved view to a built-in tab carries explicitly submitted filters.
- `.Undo()` — 10-second Undo toast after soft-deleting (posts `<write base>/<id>/_restore`)

Dashboard helpers (`StatValue`, `Count`, `CountInt`, `CountUpTo`, `GroupBars`, `GroupSlices`, `LineChart`) run under the caller's read scope and hooks, and refuse `NoQuery` fields and unreadable relation columns at runtime. A chart labels a relation's groups by the related record's title, or its id when the caller cannot read that record, and a number, date or yes/no group as the list shows it. A field drawn by a `Kind` of your own is labelled with its plain value.

## Record and create screens

When a field's `ShowWhen` condition refers to the entity's state, the create screen uses the state field's default. The record screen uses the stored state.

`appUI.Record(name, id)` renders:
- **Header:** title, current state badge, timestamps, non-danger state transition buttons, primary Save button (`Mod+S`, idle until dirty), and an overflow menu (Copy link, Copy API URL, danger transitions with confirm dialog, Duplicate, Create another, Delete). Copy links trust `X-Forwarded-Proto` only from `AppConfig.TrustedProxies`.
- **Tabs:**
  - **Edit:** form generated from `Display.Form`, plus a Details sidebar (ID with copy button, timestamps, transition stamps).
  - **Related:** embedded lists for the entities named with `.Related("invoices", "payments")`, each gated by the related entity's own read scope and offering prefilled Add links. The related entity must hold the foreign key to this record: a `belongs_to`, or a relation to itself. The key's columns may not be `Hidden` or `NoQuery`, because no list can filter on those; when the entity points at this record more than once, the first key free of them is used. An entity that has no such key, or only declares a `has_many` to this one, shows a section that could not load, and the log names it. Links go to the related entity's path beside `Base` (`/deals` gives `/invoices`). Use `.RelatedAt("payments", "/money/payments")` for a list whose screens are elsewhere, or `.RelatedAt("payments", "")` for one with no screens: it draws no links and no New. An entity named in both is listed once, at the `RelatedAt` path.
  - **Activity** (opt-in): newest-first audit timeline using `ui.ChangeList`, omitting `Hidden`, `NoQuery`, and `AfterGet`-masked fields. It shows each actor's id until `UI.WithActorName` gives a function that turns an id into a name. `UI.ActorName(ctx, id)` returns that name, or `""`, for a page of your own.
  - **API** (opt-in): raw JSON view of the record.
  - Custom tabs added via `Extensions`.
- **Drawer mode:** when opened via `app.InterceptFrom`, the record renders inside `ui.DrawerBar`. Pass `.Steps(list)` with the same `ListBuilder` to step to the previous or next record in the active filtered order (skipping rows refused by the per-record read gate or `BeforeGet`), and `.Panel()` on the full record page to offer an "Open in panel" link.
- **Write controls and create prefills:** a record read only through `Scope.CrossOwnerRead` renders read-only with no edit form, delete, move, override, or action controls. URL `?prefill_<field>` query parameters ignore `Image` and `File` fields on create screens. Duplicate copies an `Image` or `File` field only when it holds an absolute `http(s)` URL and the app has no upload storage. Otherwise the copy's file input starts empty, and a required one asks for the file again. The image's derived columns (`<field>_blurhash`, `<field>_placeholder`, `<field>_variants`, see [Image](image.md)) then start empty too.

Relation fields render as `ui.Picker`: focusing lists the first 20 related records, typing searches through `POST <api>/_pick?field=<field>` (POST-only with `Allow: POST` on 405, JSON-only, 4 KB cap, strict same-origin refusing cross-site requests and a bare `Origin: null` with 403, host read gate checked before `field`, 404 on locked or omitted relations, gated by target read permissions and per-row `Decider`), and `WithRecordPath` adds Open and New shortcuts.

Picker options, `UI.SearchRecords`, and `UI.RecordHidden` honor both `BeforeList` and `BeforeGet` read hooks (for live and soft-deleted rows alike), and titles reflect `AfterGet`.

## Bulk actions and CSV export

`App.EntityUI` mounts `POST <api>/_bulk` and `GET <api>/_export.csv` alongside each entity's CRUD routes:
- **Bulk actions** accept only `POST` (`405` with `Allow: POST`), refuse cross-site requests and a bare `Origin: null` with `403`, check the entity read gate before decoding JSON or checking `Display.NoBulk`, require an authenticated user on `scope: "deleted"` (`401` even on `Public` entities), filter live, trashed, and "every match" selections (capped by `EveryMatchCap`) through the per-record read gate and `BeforeGet` before computing digests, counts, or queued snapshots, and never run app actions on another owner's rows read only through `Scope.CrossOwnerRead`. Soft-delete bulk actions support `.Undo()`.
- **CSV export** streams the active view/search/filter/sort result using the caller's read scope, refuses `?saved=` (and `<key>_saved=`) with `400`, checks every exported row against the per-record read gate and `BeforeGet`/`AfterGet` hooks, and omits `Hidden`/`NoQuery` fields.

## Extensions

Pass `entityui.Extensions` to `App.EntityUI` to customize behavior without forking screens:
- **Custom columns and cells** for computed or formatted values
- **Custom tabs** on record pages
- **Named views (`Where`)** and **custom record/bulk actions** with role/permission gates
- **Custom field widgets** and **inline editors**; for an article written in Tiptap, Lexical or another editor, see [Rich content](content.md)
- **`FilesURL`**, the path of your download route (`"/files/"`), so `Image` and `File` values draw as previews and links; see [Uploads](uploads.md#quickstart)

## Common mistakes

- **Calling `App.EntityUI` more than once:** it panics. Build one `*entityui.UI` at startup and share it between your screens and `battery/admin`.
- **Mounting `/deals/new` without calling `WithCreatePath`:** built-in New, Duplicate, and related Add links default to `<base>/create` and will hit `/deals/{id}` as a missing record named `"create"`.
- **Passing a different `ListBuilder` to `.Steps(list)`:** drawer next/previous navigation must receive the same configured `ListBuilder` as the list screen or it will step through rows the user cannot see in the list.
- **Registering custom entity endpoints at `POST _bulk`, `GET _export.csv`, or `POST _pick`:** those paths are reserved by entityui and rejected at registration.
- **Forgetting `AppConfig.TrustedProxies` behind TLS termination:** Copy link and Copy API URL will emit `http://` instead of `https://`.
- **Expecting `OwnerField` or tenant columns to be editable in forms:** server-scoped columns are always stripped from editable inputs.
