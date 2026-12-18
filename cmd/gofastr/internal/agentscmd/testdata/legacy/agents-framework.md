# AGENTS.md

> **For AI agents (Claude Code / Cursor / Aider / anything else):**
> Read this file FIRST before writing any code in this project. It
> exists to keep you from reinventing primitives the framework
> already provides.

## Run the app while you work

Start `gofastr dev` once, in the background, and leave it running (run
`go mod tidy` first on a fresh scaffold if `go.sum` is missing). It
rebuilds the app on every save and reloads the open browser tab, so you
never restart the server between edits. `go run .` and a binary you build
and launch yourself never reload: `gofastr dev` is the only command that
sets `GOFASTR_DEV=1`. In linked git worktrees, `gofastr.settings.yml`
isolates the port and SQLite path, so open the URL `gofastr dev` prints.
Stop it when you finish.

## Two maps, then the detail

Each is one page and cheaper than the topic docs it routes into. Land on the
row for your job first; open a topic only when a row points you at one.

- `gofastr docs backend-capability-map`: data, auth, APIs, jobs,
  deploys. Every row names the symbols to compose and a command that
  proves the result.
- `gofastr docs ui-capability-map`: screens, state ownership, and
  delivery.

## Secure by default

Entity CRUD requires a signed-in session until you opt out: `Public: true`
on the entity's Exposure opens it to anonymous requests (`gofastr docs entity-declarations`);
wire battery/auth for a real login flow (`gofastr docs auth`). For per-user data, always set
`Scope: &entity.ScopeConfig{OwnerField: "user_id"}` on `EntityConfig`
(re-exported as `framework.ScopeConfig`): anonymous calls return `401`,
cross-user reads/writes return `404`, and REST + `/mcp` share the same check.

## UI starts with product direction

Read `.agents/ui.md` and run `gofastr new component` to see
copyable Go starters you can add straight to your package. For a custom design
system, pair `framework/headless` with an app-owned stylesheet
(`<name>.style.css` + `gofastr generate styles`).

For a new product or material redesign, complete or refresh `DESIGN.md`
first (primary task, density, dominant element, composition model, mobile
priority, and two patterns to avoid), then read
`gofastr docs ui-composition-recipes` and compose named `framework/ui`
primitives rather than approximating them with Box/Card/Stack. When building a
record, incident, or operational page, start with `ui.RecordSummary` +
`ui.MetricBand` (keep actions in an `Actions` slot or `Cluster`,
do not repeat the same state in a Banner, keep descriptions to one or two
sentences, put compact owner/presence context in `Aside`, and use
`MetricBandItem.Hint` for trends). Give a long product name a short phone
wordmark in the app's header package, pair related bounded modules such as
`DetailList`s in `ui.Grid` on wide detail routes (reflowing to one column
on phones), and reserve `ClusterConfig.NoWrap` for compact chrome guaranteed
to fit. Run `gofastr verify` and inspect desktop and mobile renders before
calling UI work complete.

## Don't reinvent index

Scan the table below. When your task matches a **Use this when**
phrase, open the linked detail file under `.agents/` for the
full `Use this when` / `Import` / `Shape` / `Don't reinvent`
breakdown: short enough to load on demand, kept in sync by
`gofastr agents sync`.

The table between the markers below is auto-generated; every detail
file under `.agents/` is too. Edit everything OUTSIDE the
markers (and outside `.agents/`) freely.

<!-- gofastr-batteries:start -->

| Section | Use this when | Details |
|---|---|---|
| **contracts** | verify, lint, check my code, "is this idiomatic", "did I wire this right", pre-merge check, pre-commit hook, CI gate, code quality, contract, rule, `GOFASTR` followed by a number, "why is this flagged", suppress a warning, baseline, technical debt ratchet, semantic coverage, "which routes are untested", "which permissions are never exercised", architecture layering, forbidden import, SARIF, code scanning | [.agents/contracts.md](.agents/contracts.md) |
| **framework** | page layout, app shell, "a sidebar app", header and footer, breadcrumbs, a docs site with a table of contents, list on the left / detail on the right, highlight the current nav item, outlet, chrome that persists across navigation — or audit trail / who did what, hot reload, dev server, browser auto-refresh, livereload, run the app while developing, `.env` loading, live app introspection, image uploads that need thumbnails / responsive sizes / a blur placeholder | [.agents/framework.md](.agents/framework.md) |
| **headless** | headless, unstyled, reskin, a second design system, parts, anatomy, slots, attrs, binds, strings, translated component strings, an island on a table or pager, or a component whose accessibility must be pinned by a golden | [.agents/headless.md](.agents/headless.md) |
| **localentity** | browser-local data, IndexedDB, offline list, per-visitor wishlist/draft/checklist saved without an account, or state that survives reloads and syncs across tabs. Do not reach for it for data other users, other devices, or server code need: that is a server entity (`framework.EntityConfig`) | [.agents/localentity.md](.agents/localentity.md) |
| **ui** | page, screen, layout, form, table, list, card, button, modal, drawer, dropdown, toast, chart, navigation, sidebar, hero, badge, avatar, theme, dark mode, styling, CSS, "make it look …", or any other UI surface | [.agents/ui.md](.agents/ui.md) |
| **battery/admin** | admin page, back office, manage entities, edit records, ops dashboard, view queue, browse audit log, "/admin" | [.agents/battery-admin.md](.agents/battery-admin.md) |
| **battery/ai** | AI, LLM, inference, OpenAI, ChatGPT plan, "draft with a model", structured output, streaming model text | [.agents/battery-ai.md](.agents/battery-ai.md) |
| **battery/auth** | login, signup, session, password, bcrypt, CSRF, "require admin", "log out everywhere", role check, "who is the current user" | [.agents/battery-auth.md](.agents/battery-auth.md) |
| **battery/cache** | cache, memoization, "cache the response", "stop hitting the DB every request", TTL, in-memory cache, Redis, "remember this for N seconds" | [.agents/battery-cache.md](.agents/battery-cache.md) |
| **battery/desktop** | desktop app, native window, WebView, menu bar, menubar app, file dialog, local-first app, `__gofastr.desktop`, clipboard/file-dialog/notification capability, `gofastr desktop` | [.agents/battery-desktop.md](.agents/battery-desktop.md) |
| **battery/email** | send email, transactional email, SMTP, "email the user", invite email, "welcome email", HTML+plaintext message | [.agents/battery-email.md](.agents/battery-email.md) |
| **battery/log** | request log, access log, server log, slog, structured logging, "why did that 500", panic recovery, "log to a file", "ship logs to a webhook", debug the running server | [.agents/battery-log.md](.agents/battery-log.md) |
| **battery/mdns** | local network, LAN, home server, Raspberry Pi, homelab, office network, `.local` name, Bonjour, zeroconf, Avahi, "reach the app from my phone" | [.agents/battery-mdns.md](.agents/battery-mdns.md) |
| **battery/notify** | send notification, email user, in-app notice, password reset link, "send a magic link", "tell the user X happened". (Outbound webhook triggers belong to `battery/webhook`.) | [.agents/battery-notify.md](.agents/battery-notify.md) |
| **battery/print** | print, printable, "print this page", print-friendly, invoice, receipt, packing slip, report, statement, "download PDF", "generate a PDF", `@page`, page size / margins, "set up printing" | [.agents/battery-print.md](.agents/battery-print.md) |
| **battery/queue** | background job, async task, "run later", "send email in the background", scheduled job, retry on failure, job queue, dead-letter, worker pool | [.agents/battery-queue.md](.agents/battery-queue.md) |
| **battery/relay** | analytics proxy, first-party proxy, reverse proxy to a vendor, PostHog/Plausible/Statsig behind your own domain, ad-blocker-resistant tracking, "keep CSP strict but load a third-party script", CSP `connect-src` exceptions | [.agents/battery-relay.md](.agents/battery-relay.md) |
| **battery/rtc** | video call, screen share, camera, microphone, peer-to-peer data channel, WebRTC, signaling, STUN, TURN, perfect negotiation, "connect peers directly" | [.agents/battery-rtc.md](.agents/battery-rtc.md) |
| **battery/search** | search, full-text search, "find records containing X", autocomplete, query, indexing | [.agents/battery-search.md](.agents/battery-search.md) |
| **battery/service** | OS service, background service, daemon, launchd, LaunchAgent, systemd user unit, Task Scheduler, run at login, "install it like a program", local web UI for a background app | [.agents/battery-service.md](.agents/battery-service.md) |
| **battery/setup** | first run, first boot, install wizard, initial admin, bootstrap an empty database, "create the first user", onboarding a fresh deploy, setup token | [.agents/battery-setup.md](.agents/battery-setup.md) |
| **battery/sitesearch** | site search, docs search, search box over pages, ⌘K search, Pagefind, Algolia DocSearch, search on a static site | [.agents/battery-sitesearch.md](.agents/battery-sitesearch.md) |
| **battery/storage** | file upload, save a file, attachments, S3, MinIO, "store user uploads", avatar upload, image hosting | [.agents/battery-storage.md](.agents/battery-storage.md) |
| **battery/telemetry** | traces, tracing on a small server, "see what a request did", keep logs for N days, log retention, disk cap for logs, observability without Datadog or a collector, single-VPS or droplet deployment | [.agents/battery-telemetry.md](.agents/battery-telemetry.md) |
| **battery/webhook** | webhook, "tell our integration partner", signed callback, deliver-event, subscribe-to-event, integrations endpoint, "POST to a customer URL", retry on failure | [.agents/battery-webhook.md](.agents/battery-webhook.md) |

<!-- gofastr-batteries:end -->

## Project conventions

> Edit this section. Document app-specific rules an agent should
> follow (PHI hygiene, env vars, schemas it must not touch, your
> failure posture). Anything below this heading is preserved by
> `gofastr agents sync`.

