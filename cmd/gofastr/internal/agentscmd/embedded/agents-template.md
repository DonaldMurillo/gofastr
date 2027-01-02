# AGENTS.md

GoFastr app. Look before building: the framework ships most of what you need.

## Run it

Start `gofastr dev` once (`go mod tidy` first); rebuilds, reloads, sets `GOFASTR_DEV=1` (`go run .` won't). 503 + `X-Gofastr-Dev` = build error (`dev_status`). Use `browser_*` (`as`, `browser_audit_ui`), `dev_request`, `dev_db_query`. Worktrees isolate port/SQLite (`gofastr.settings.yml`).

{{projectRules}}

## Look it up

- `gofastr docs --grep <term>`, `gofastr docs <topic>` (`ui-composition-recipes`, `theming`, `backend-capability-map`, `ui-capability-map`).
- Pkg: `cat "$(go list -m -f '{{.Dir}}' github.com/DonaldMurillo/gofastr)/<pkg>/agents.md"` (`framework/ui`, `battery/<name>`).
- UI: `gofastr generate package siteheader|sitefooter|docpage`, `gofastr theme init`, `gofastr new component [slug]`, `gofastr generate screen <name>` (+ `site.Register`).
- MCP (`/mcp`): `dev_recipes`, `dev_verify`, `browser_taste_profile`, `browser_audit_ui`, `framework_docs_*`, `contracts_verify`.

`main.go`/`entities/` = wiring. Replace starter `layout.go`/`screens.go` with a real shell, brand theme & composed screens.

## Rules you will break unless you read them

1. Scoping: `Scope: &entity.ScopeConfig{OwnerField: "user_id"}` for user data (no raw `WHERE user_id`); `MultiTenant: true` + `tenant.ResolveMiddleware` for tenants (both if user-in-tenant). CRUD needs session; `Public: true` or `framework.Anyone` in `Exposure.Access` opens it (`gofastr docs access-control`).
2. Zero ad-hoc CSS/JS (`style=`, global sheets) & NO Tailwind (`Class:` is not Tailwind): read `gofastr docs ui-composition-recipes` + `framework/ui/agents.md`; compose `framework/ui` (`RecordSummary`, `MetricBand`, `HeroSplit`, `Sidebar`+`ContentRow`, `DataTable`, `DetailList`, `Timeline`, `FilterToolbar`, `Gallery`). Chrome: `gofastr generate package siteheader|sitefooter|docpage` (or `framework/headless` + `<name>.style.css` + `gofastr generate styles`). Links: `ui.Link`.
3. Server-side sort/filter/page (`ui.DataTable`, `ui.Pagination`, `ui.FilterToolbar`) via query string. Keep state on-route (query/island), never `location.href`.
4. Live data, cheapest first: `data-cui-poll`/`Builder.Poll`, signals, SSE only for presence/collab. No WebSockets/custom `EventSource` (`gofastr docs reactivity`).
5. POST forms: `ui.Form(ui.FormConfig{Ctx: ctx, ...})` or `auth.CSRFInputFromCtx(ctx)` (`auth.CSRF`). Never hand-roll auth (`auth.HashPassword`, `auth.UserEntityFields`).
6. `framework.WithConfig` first in `NewApp`; `app.WithAuditLog` after `app.Entity`.
7. Migrations: `go run . migrate generate <name>` (`DATABASE_URL`); `//go:embed migrations/*.sql` lives in `package main` + `framework.WithMigrations` (drop v1).
8. Brand via `uitheme.Default(uitheme.Overrides{Primary: ..., Background: ..., Dark: &uitheme.Overrides{...}})` (or `gofastr theme init`) — no flat default chrome. Pair light overrides with `Dark` + `ui.ThemeToggle`; custom `style.Theme` defines all `DarkColors`.
9. After mutations, `ui.InvalidateScreens(w, "/path")`. Never `_, _ = db.Exec`.
10. Done means `gofastr verify`, `gofastr audit code` (`dev_verify`), `gofastr audit ui --dir .` (`browser_audit_ui`) pass, 1440px+390px light/dark renders look strong, and PRs pass `scripts/pr-review-findings.sh <N> --gate`. DB tests use `testkit.NewIsolatedDB`.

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
