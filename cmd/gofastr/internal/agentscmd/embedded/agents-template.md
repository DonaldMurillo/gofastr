# AGENTS.md

GoFastr app. The framework ships most of what an app needs: look before you build.

## Run it

Start `gofastr dev` once in the background (after `go mod tidy`) and leave it.
It rebuilds on save and reloads open tabs; sets `GOFASTR_DEV=1` (`go run .`
does not). A 503 with `X-Gofastr-Dev` means a build error or crash: fix and
save, never start a second. MCP `dev_status` has the error (`after_build` waits
for rebuild). Check with `browser_*` (`as` signs in; `browser_audit_ui` audits
layout), `dev_request`, `dev_db_query`. In a git worktree port/SQLite differ
(`gofastr.settings.yml`): open the printed URL.

{{projectRules}}

## Look it up (offline, matches your version)

- `gofastr docs --grep <term>`, `gofastr docs <topic>`; start at
  `backend-capability-map` or `ui-capability-map`.
- Package detail (`battery/<name>`, `framework/ui`, `framework/headless`, …):
  `cat "$(go list -m -f '{{.Dir}}' github.com/DonaldMurillo/gofastr)/<pkg>/agents.md"`
- `gofastr new component [slug]` writes compiling UI starters into this package.
- `gofastr generate screen <name>` adds a screen and its `site.Register` line.
- MCP (or `/mcp`): `framework_docs_*`, `contracts_verify`.

The scaffold (`main.go`, `screens*.go`, `layout.go`, `entities/`) is reference wiring.

## Rules you will break unless you read them

1. Per-user data: `Scope: &entity.ScopeConfig{OwnerField: "user_id"}`. Never
   hand-write `WHERE user_id`. CRUD needs a session; `Public: true` on
   `Exposure` opens every verb anonymously, and `framework.Anyone` in
   `Exposure.Access` opens one verb (`gofastr docs access-control`).
2. Zero CSS: no `style=`, no global sheets, no app JS. Compose `framework/ui`.
   Custom look: `framework/headless` + owned `<name>.style.css` +
   `gofastr generate styles`, tokens only. Use `ui.Link` for links.
3. Lists: sort, filter, pagination run on server (`ui.DataTable`,
   `ui.Pagination`, `ui.FilterToolbar`) via query string. In-page state stays
   on its route (query string or island), never a new route or `location.href`.
4. Live data, cheapest first: `data-cui-poll` / `Builder.Poll`, then client
   signals, then SSE bus only for presence/collab. Never WebSockets or custom
   `EventSource` (`gofastr docs reactivity`).
5. POST forms: `ui.Form(ui.FormConfig{Ctx: ctx, ...})`, or `auth.CSRFInputFromCtx(ctx)` in a custom
   form once `auth.CSRF` is mounted. Never hand-roll bcrypt, cookies or a users
   table (`auth.HashPassword`, `auth.UserEntityFields`).
6. `framework.WithConfig` is the first `NewApp` option. `app.WithAuditLog`
   comes after `app.Entity` calls; audit failure fails the write.
7. Migrations: `go run . migrate generate <name>` against dev `DATABASE_URL`
   (runs `buildApp` + battery `Init`). `//go:embed migrations/*.sql` in
   `package main` with `framework.WithMigrations` (fullstack: delete inline v1).
8. Keep `WithTheme(uitheme.Default())`. Custom themes define every `DarkColors` key.
9. After a mutation, `ui.InvalidateScreens(w, "/path")`. Never `_, _ = db.Exec`.
10. Done means `gofastr verify` is clean, `gofastr audit ui --dir .` (or MCP
    `browser_audit_ui`) reports 0 findings, and desktop + phone renders checked.
    DB tests use `testkit.NewIsolatedDB`, and fail rather than skip.

## Don't reinvent

<!-- gofastr-batteries:start -->
| Need | Use | Docs |
|---|---|---|
| login, session, roles, passkeys, CSRF | `battery/auth` | auth |
| admin pages, editing | `battery/admin` | admin |
| background jobs, schedules, retry | `battery/queue` (`DBQueue`; set `Job.UserID`) | queue, cron |
| email | `battery/email` | email |
| notify, magic link, reset link | `battery/notify` | notifications |
| full-text / site search | `battery/search` / `battery/sitesearch` | search, site-search |
| cookie banner, gated analytics | `battery/consent` | consent |
| vector search, RAG | `battery/semantic` | semantic-search |
| uploads, S3 | `battery/storage` + `framework.WithFileStorage` | storage, uploads |
| thumbnails, blur placeholder | `framework.WithImagePipeline` | image |
| signed webhooks | `battery/webhook` | webhooks |
| cache | `battery/cache` | cache |
| request logs, panic recovery | `battery/log` | log |
| traces, log retention | `battery/telemetry` | telemetry, observability |
| PDF, print, invoices | `battery/print` | print |
| first-run admin wizard | `battery/setup` | first-run |
| analytics vendor proxy | `battery/relay` | analytics-recipes |
| WebRTC, video | `battery/rtc` | rtc |
| LLM calls | `battery/ai` | ai |
| desktop app / OS service / LAN `.local` | `battery/desktop` / `battery/service` / `battery/mdns` | desktop, service, local-network |
| audit trail | `app.WithAuditLog` | audit-log |
| browser-local data / sync (experimental) | `framework/localentity` / `battery/localfirst` | local-entities, local-first |
| SEO, icons, UI/a11y | `uihost.WithSitemap`, `uihost.WithAppIcons`, `gofastr audit ui`, `gofastr audit a11y` | seo, audit-ui, accessibility |
| upgrade | new CLI, `gofastr upgrade`, `gofastr agents sync` | upgrading |
<!-- gofastr-batteries:end -->

## Project conventions

> Yours to edit; `gofastr agents sync` keeps everything outside the markers.
