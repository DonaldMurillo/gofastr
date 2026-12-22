# AGENTS.md

GoFastr app. The framework ships most of what an app needs: look before you build.

## Run it

Start `gofastr dev` once in the background (after `go mod tidy`) and leave it.
It rebuilds on save and reloads the browser; only `gofastr dev` sets
`GOFASTR_DEV=1`, so `go run .` never reloads. A 503 with `X-Gofastr-Dev` means
build failed or app exited: fix and save, don't start a second one. In a
linked git worktree, `gofastr.settings.yml` isolates the port and SQLite
file, so open the URL `gofastr dev` prints.

## Project rules

If the project has a `primitives/` registry, use this workflow.

- Before starting, run `gofastr primitives about <work>`.
- Before each edit, run `gofastr primitives for <path>`. Read the owning
  primitive and its north stars.
- Before committing, run `gofastr test` and `gofastr primitives check`.
  Answer the review questions.
- After cloning, run `gofastr primitives install-hooks` once. The pre-commit
  hook checks staged files. Checks are strict by default. Project overrides
  live under `primitives` in `gofastr.settings.yml`.

Keep comments short and local. Reuse docs and skip Markdown work logs.
Put lasting rules and design decisions in `primitives/`. Link rules to tests
or review questions. Never weaken a rule or accepted decision to pass a
check. Ask first. See `gofastr docs building-with-agents`.

1. For an example of a project rule and its check, see `app/rules-have-one-home`.

## Look it up (offline, matches your version)

- `gofastr docs --grep <term>`, `gofastr docs <topic>`; start at
  `backend-capability-map` or `ui-capability-map`.
- Package detail (`battery/<name>`, `framework/ui`, `framework/headless`, …):
  `cat "$(go list -m -f '{{.Dir}}' github.com/DonaldMurillo/gofastr)/<pkg>/agents.md"`
- `gofastr new component [slug]` writes compiling UI starters into this package.
- `gofastr generate screen <name>` adds a screen file and its `site.Register` line.
- Under `gofastr dev`, `/mcp` serves `framework_docs_*`, `app_routes`, `contracts_verify`.

The scaffold (`main.go`, `screens*.go`, plus `layout.go` in fullstack and
ui, `entities/` in fullstack) is the reference wiring.

## Rules you will break unless you read them

1. Per-user data: `Scope: &entity.ScopeConfig{OwnerField: "user_id"}`. Never
   hand-write `WHERE user_id`. CRUD needs a session; `Public: true` on
   `Exposure` opens every verb to anonymous callers, and `framework.Anyone`
   in `Exposure.Access` opens one verb (`gofastr docs access-control`).
2. Zero CSS: no `style=`, no global sheets, no app JS. Compose `framework/ui` components.
   Custom look: `framework/headless` + an owned `<name>.style.css` +
   `gofastr generate styles`, tokens only. Use `ui.Link` for links.
3. Lists: sort, filter and pagination run on the server (`ui.DataTable`,
   `ui.Pagination`, `ui.FilterToolbar`) with state in the query string. In-page
   state stays on its route (query string or island), never a new route,
   never `location.href`.
4. Live data, cheapest first: `data-cui-poll` / widget `Builder.Poll`, then
   client signals, then the SSE bus only for presence or collab. Never
   WebSockets or a hand-written `EventSource` (`gofastr docs reactivity`).
5. POST forms: `ui.Form(ui.FormConfig{Ctx: ctx, ...})`, or `auth.CSRFInputFromCtx(ctx)` in a custom
   form, once `auth.CSRF` is mounted. Never hand-roll bcrypt, cookies or a
   users table (`auth.HashPassword`, `auth.UserEntityFields`).
6. `framework.WithConfig` is the first `NewApp` option. `app.WithAuditLog`
   comes after the `app.Entity` calls; audit failure fails the write.
7. Migrations: `go run . migrate generate <name>` against a dev `DATABASE_URL`
   (it runs `buildApp` and battery `Init`). `//go:embed migrations/*.sql` lives
   in `package main`, registered with `framework.WithMigrations`. Fullstack
   only: then delete the inline v1 in `entities/`.
8. Keep `WithTheme(uitheme.Default())`. A custom theme defines every
   `DarkColors` key.
9. After a mutation, `ui.InvalidateScreens(w, "/path")`. Never `_, _ = db.Exec`.
10. Done means `gofastr verify` is clean and desktop + phone renders checked.
    DB tests use `testkit.NewIsolatedDB`, and fail rather than skip.

## Don't reinvent

<!-- gofastr-batteries:start -->
| Need | Use | Docs |
|---|---|---|
| login, session, roles, passkeys, CSRF | `battery/auth` | auth |
| admin pages, record editing | `battery/admin` | admin |
| background jobs, schedules, retry | `battery/queue` (`DBQueue`; set `Job.UserID`) | queue, cron |
| email | `battery/email` | email |
| notify, magic link, reset link | `battery/notify` | notifications |
| full-text search / site search | `battery/search` / `battery/sitesearch` | search, site-search |
| vector search, RAG | `battery/semantic` | semantic-search |
| uploads, S3 | `battery/storage` + `framework.WithFileStorage` | storage, uploads |
| image thumbnails, blur placeholder | `framework.WithImagePipeline` | image |
| outbound signed webhooks | `battery/webhook` | webhooks |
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
| browser-local data | `framework/localentity` | local-entities |
| SEO, icons, a11y | `uihost.WithSitemap`, `uihost.WithAppIcons`, `gofastr audit a11y` | seo, accessibility, strict-mode |
| upgrade | install new CLI, `gofastr upgrade`, `gofastr agents sync` | upgrading |
<!-- gofastr-batteries:end -->

## Project conventions

> Yours to edit; `gofastr agents sync` keeps everything outside the markers.
