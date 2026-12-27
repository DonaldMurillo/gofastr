# Admin panel (`battery/admin`)

`battery/admin` mounts a role-gated back-office over your app's entities, audit log, background job queue, RBAC roles/users, process modules, and email previews — composed directly from `framework/entityui` and `framework/ui` with zero bespoke CSS.

## Quickstart

Mount a `UIHost` first — either with `framework.NewUIHostApp(uihost.New(site), ...)` or by calling `fwApp.Mount(uihost.New(site, ...))` (as `gofastr init` does) before startup — build your `EntityUI` once, and opt into exposed entities with `Entities` or `AllEntities`:

```go
import "github.com/DonaldMurillo/gofastr/battery/admin"

entityUI := app.EntityUI(entityui.Extensions{})

adm := admin.New(admin.Config{
	PathPrefix:  "/admin",
	AdminRole:   "admin", // or provide a custom Authorize func
	LoginPath:   "/login",
	UI:          entityUI,
	AllEntities: true, // or Entities: []string{"users", "orders"}
})
app.RegisterBattery(adm)
```

Because `battery/admin` reuses your app's `*entityui.UI` (passed via `Config.UI`), every entity's `Display` config, `States` transitions, `Extensions`, hooks, and scopes work identically in the admin panel.

## What it mounts

| Route | Purpose |
| --- | --- |
| `<prefix>` | Overview dashboard (entity counts, recent audit entries, queue stats) |
| `<prefix>/search` | Global search across exposed entities and admin pages |
| `<prefix>/entities/<name>` | List view with query box, columns menu, facets, trash view, opt-in saved views (`Config.SavedViews: true`), bulk actions, and CSV export |
| `<prefix>/entities/<name>/create` | Create record form |
| `<prefix>/entities/<name>/<id>` | Record detail with Edit, Related (one list per exposed entity that holds a foreign key to this one in a column that is neither `Hidden` nor `NoQuery`), Activity (audit trail), and API JSON tabs |
| `<prefix>/queue` | `battery/queue` job inspector and dead-letter replay (when `Config.Queue` is set; platform-only—returns `403` in any tenant context) |
| `<prefix>/audit` | Filterable audit log viewer (tenant-scoped when a tenant is in context) |
| `<prefix>/rbac/roles` | Role permissions manager (when `Config.Policy` is set; editing requires `Config.GrantStore`; platform-only—returns `403` in any tenant context) |
| `<prefix>/rbac/users` | User role assignments (when `Config.Auth` is set; platform-only—returns `403` in any tenant context) |
| `<prefix>/modules` | Process module status and controls (when `Config.ProcessModules` is set; mutating controls require `Config.Policy` + `modules:manage`; platform-only—returns `403` in any tenant context) |
| `<prefix>/emails` | Preview registered email templates with sample data (when `Config.EmailPreviews` is set) |

The admin names who made a change by the email of the account `Config.Auth` holds. When `Config.Auth` is unset or has no such account, it uses the name the `UI.WithActorName` function on `Config.UI` gives, and the raw id when that gives none:

```go
entityUI := app.EntityUI(entityui.Extensions{}).WithActorName(
	func(ctx context.Context, id string) string {
		return employeeName(ctx, id) // your lookup; "" shows the id
	})
adm := admin.New(admin.Config{UI: entityUI, AllEntities: true})
```

The name replaces the id on the page, so return one that tells two people apart. The actor filter still takes the id.

Setting `Config.Auth` also adds the User roles page, which lists the accounts the store's `auth.UserLister` returns. The built-in SQL store implements it and leaves out soft-deleted accounts. With a store that does not implement it, the page answers that it could not load the accounts.

The audit page shows the changed fields only for entities the admin exposes (`Entities` or `AllEntities`); a change to any other entity shows its id and `—`. Changes the admin makes to a role's permissions or an account's roles are always shown.

## Security posture

- **Fail-closed:** `battery/admin` requires an authenticated user, refuses embed grants, enforces the `admin:access` scope on scoped tokens, and honors `access.Decider` denials before checking `AdminRole` (default `"admin"`) or `Config.Authorize`. Anonymous callers get `401` (or redirect to `LoginPath` on any `GET` request when `LoginPath` is set); signed-in users without access get `403`.
- **Same entity pipeline:** admin reads and writes go through the entity's CRUD handlers, hooks, validation, and `AuditLog` — never raw SQL bypasses.
- **Tenant scoping:** when the request context carries a tenant ID, `/admin/audit`, entity lists, and overview entity metrics scope strictly to that tenant (`WHERE tenant_id = $1`), while platform-only routes (`/queue`, `/rbac/*`, `/modules`, and dashboard job widgets) return `403`. Platform operators with no tenant context see cross-tenant records and platform routes.
- **API tokens:** a token needs the `admin:access` scope to pass the admin gate, and also the permissions each entity names in `Access`, such as `posts:read`. A create, update or delete the entity leaves blank needs `<table>:write`. Browser sessions carry no scopes, so this does not limit them.
- **Cross-site checks:** the admin itself refuses a cross-site form POST, bulk action, role update, or job replay. CSRF tokens are checked too when you mount the CSRF middleware.

## Email previews

Register sample payloads in `Config.EmailPreviews` so operators and developers can inspect transactional email templates right inside `<prefix>/emails` before sending:

- Renders subject, plain-text body, and HTML body (inside a sandboxed `<iframe>` so template HTML/CSS cannot touch the admin session or layout).
- Works with templates loaded via `email.LoadFromDir` or `email.LoadFromFS` (see [Email](email.md)).

## Customizing the admin

- Opt into [agent permissions](agent-permissions.md) with `ConfigureAdmin` for company policy and activity pages. `AddAgentTab` adds a read-only summary to an existing agent profile. Only the owner can change a grant.

- Add custom entity columns, record tabs, views, and actions once via `app.EntityUI(entityui.Extensions{...})` and pass the returned `*entityui.UI` in `admin.Config.UI`.
- Customize navigation, `AdminRole`/`Authorize`, `LoginPath`, email previews, and dashboard options via `admin.Config`.
- Set how times show with `admin.Config.Time`, a `browserzone.Display` with a `Zone` and `Hours`. Unset, times are in the reader's browser zone (UTC until the browser has said which) and on their locale's 12- or 24-hour clock. Each reader can change both on the account page, under Appearance, and the choice stays in that browser. It covers the dashboard, jobs, audit log and [telemetry](telemetry.md) pages. In your own `Page` or `Card`, write a time with `i18n.DateTime(ctx, browserzone.In(ctx, t), ...)`. Two things keep their zone: a record's own timestamps, which match its edit form, and the audit log's From and To days, which are UTC.
  ```go
  berlin, err := time.LoadLocation("Europe/Berlin")
  // ...
  admin.Config{Time: browserzone.Display{Zone: berlin, Hours: i18n.Hour24}}
  ```
- Add pages of your own with `admin.Config.Pages`, a list of `admin.Page` (`Path`, `Title`, `Nav`, `Build`, optional `Part` for a polled region at `PagePartPath`, optional `Action` for POST handlers at `PageActionPath`, and optional `NoCache` to opt out of the client router's screen cache so every navigation fetches fresh server state). `Build`, `Part`, and `Action` get the caller's own context, never the admin's elevation. Set `Page.Access` to narrow who sees or posts to a page beyond the admin gate: it returns false for a caller who gets 403, and a panic in it counts as false. Nil admits every admin.
- Add dashboard cards with `admin.Config.Cards` (`Key`, `Title`, `Build`, optional `Poll`, and optional `Access` to gate both initial render and `/_card/{key}` polling beyond the admin gate; nil admits every admin).
  ```go
  var payoutsTitle = i18n.Define("admin.payouts", "Payouts")

  admin.Page{
  	Path:  "/payouts",
  	Title: payoutsTitle,
  	Access: func(ctx context.Context) bool {
  		u := auth.GetCurrentUser(ctx)
  		return u != nil && slices.Contains(u.GetRoles(), "finance")
  	},
  	Build: payoutsPage,
  }
  ```

## Common mistakes

- **Calling `app.EntityUI(...)` twice (once for app screens and once for admin):** `App.EntityUI` panics on a second call. Build it once and pass it into `admin.Config.UI`.
- **A `queue.MemoryQueue` behind `Config.Queue` or `Config.BulkJobs` on a host that scales to zero:** queued jobs are lost when the host stops the app. With a declared [deploy shape](deploy.md#deploy-shape-check-the-setup-against-the-host), the battery asks both queues (once when they are the same queue), so boot refuses this and warns on more than 1 replica. Use a durable queue.
- **Forgetting `Entities` / `AllEntities` or `UI`:** by default `Entities` is empty, so no entity panels appear until you opt in and pass `UI: app.EntityUI(...)`.
- **Forgetting to mount auth middleware or `LoginPath`:** without session/auth middleware wired, every admin request sees an anonymous caller and refuses access; set `LoginPath` if you want browser visits redirected to `/login`.
- **Looking for a feature-flag page:** the admin has none. Edit flags from your own page with a [`featureflag.MutableStore`](feature-flags.md).
- **Rendering user-supplied HTML previews outside the sandboxed frame:** always use `Config.EmailPreviews` rather than building an un-sandboxed preview handler.
