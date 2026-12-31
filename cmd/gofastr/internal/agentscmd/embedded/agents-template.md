# AGENTS.md

GoFastr app. Look before you build: the framework ships most of what you need.

## Run it

Start `gofastr dev` once in the background (after `go mod tidy`); never start a second.
It rebuilds on save, reloads tabs, and sets `GOFASTR_DEV=1` (`go run .` does not).
A 503 with `X-Gofastr-Dev` means a build error/crash: fix and save. MCP `dev_status`
(`after_build` waits) has the error. Check via `browser_*` (`as` signs in; `browser_audit_ui`
audits layout), `dev_request`, `dev_db_query`. Worktrees use distinct port/SQLite
(`gofastr.settings.yml`): open the printed URL.

{{projectRules}}

## Look it up (offline, matches your version)

- `gofastr docs --grep <term>`, `gofastr docs <topic>` (`backend-capability-map`, `ui-capability-map`).
- Package detail (`battery/<name>`, `framework/ui`, `framework/headless`, …):
  `cat "$(go list -m -f '{{.Dir}}' github.com/DonaldMurillo/gofastr)/<pkg>/agents.md"`
- `gofastr new component [slug]` writes UI starters; `gofastr generate screen <name>` adds a screen + `site.Register`.
- MCP (`/mcp`): `dev_recipes`, `dev_verify`, `browser_taste_profile`, `browser_audit_ui`, `framework_docs_*`, `contracts_verify`.

The scaffold (`main.go`, `screens*.go`, `layout.go`, `entities/`) is reference wiring.

## Rules you will break unless you read them

1. Scoping: require `Scope: &entity.ScopeConfig{OwnerField: "user_id"}` for private
   per-user records (never hand-write `WHERE user_id`), and add `MultiTenant: true` +
   `tenant.ResolveMiddleware` for tenant-scoped data (use both when private per-user
   records live inside a tenant). CRUD needs a session; `Public: true` opens all verbs,
   `framework.Anyone` in `Exposure.Access` opens one (`gofastr docs access-control`).
2. Zero CSS: no `style=`, global sheets, or app JS. Compose `framework/ui`. Custom look:
   `framework/headless` + owned `<name>.style.css` + `gofastr generate styles` (tokens only).
   Use `ui.Link` for links.
3. Server-side sort/filter/pagination (`ui.DataTable`, `ui.Pagination`, `ui.FilterToolbar`)
   via query string. Keep in-page state on its route (query/island), never `location.href`.
4. Live data, cheapest first: `data-cui-poll` / `Builder.Poll`, signals, SSE bus only for
   presence/collab. Never WebSockets or custom `EventSource` (`gofastr docs reactivity`).
5. POST forms: `ui.Form(ui.FormConfig{Ctx: ctx, ...})`, or `auth.CSRFInputFromCtx(ctx)` when
   `auth.CSRF` is mounted. Never hand-roll bcrypt/cookies/users (`auth.HashPassword`, `auth.UserEntityFields`).
6. `framework.WithConfig` first in `NewApp`; `app.WithAuditLog` after `app.Entity` calls.
7. Migrations: `go run . migrate generate <name>` against dev `DATABASE_URL` (`buildApp` +
   battery `Init`). `//go:embed migrations/*.sql` lives in `package main` with
   `framework.WithMigrations` (fullstack: delete inline v1).
8. Keep `WithTheme(uitheme.Default())`; custom themes define every `DarkColors` key.
9. After mutations, `ui.InvalidateScreens(w, "/path")`. Never `_, _ = db.Exec`.
10. Done means `gofastr verify`, `gofastr audit code` (`dev_verify`), and
    `gofastr audit ui --dir .` (`browser_audit_ui`) pass, desktop + phone renders are
    checked, and before merging a PR `scripts/pr-review-findings.sh <N> --gate` passes.
    DB tests use `testkit.NewIsolatedDB` and fail, never skip.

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
