# Changelog

All notable changes to GoFastr. Follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/) with semver-ish
calendar versions (`YYYY-MM-DD` per substantive release until the API
stabilises). Breaking changes are clearly marked with **BREAKING**.

Older releases live in [`changelog/`](changelog/), ten minor versions per
file: [v0.100–v0.109](changelog/v0.100-v0.109.md),
[v0.90–v0.99](changelog/v0.90-v0.99.md),
[v0.80–v0.89](changelog/v0.80-v0.89.md),
[v0.70–v0.79](changelog/v0.70-v0.79.md),
[v0.60–v0.69](changelog/v0.60-v0.69.md),
[v0.50–v0.59](changelog/v0.50-v0.59.md),
[v0.40–v0.49](changelog/v0.40-v0.49.md),
[v0.30–v0.39](changelog/v0.30-v0.39.md),
[v0.20–v0.29](changelog/v0.20-v0.29.md),
[v0.10–v0.19](changelog/v0.10-v0.19.md) and
[v0.3–v0.9](changelog/v0.3-v0.9.md). This file holds Unreleased and the
current ten. When a v0.N0.0 release ships, the ten before it move to
`changelog/` unchanged except for repo-relative links, which gain `../`;
`TestChangelogArchiveLayout` in `internal/upgrade` fails until they do.

Keep each entry to what changed and what a reader must do about it, in a
few lines, and link the PR or the docs page for the rest.

## [Unreleased]

### Added

- **Agent discovery documents** ([#1409](https://github.com/DonaldMurillo/gofastr/pull/1409)). `framework.WithARD`, `WithDIDWeb`, `WithAgentPlugin`, `WithRSL` and `WithNLWeb` publish an agent catalog, a did:web document, an Agent Plugins package, license terms and an `/ask` endpoint. See [Agent-ready endpoints](framework/docs/content/agent-ready.md). With `WithARD` and `WithMCP` on and `AppConfig.BaseURL` set, call `App.InitPlugins` before `App.ExportStatic`, which otherwise returns an error; `gofastr export` already does.

### Changed

- **SQLite files switch to WAL when first opened**
  ([#1407](https://github.com/DonaldMurillo/gofastr/pull/1407)). Applies to
  writable database files whose DSN does not set `journal_mode`; see
  [the driver's defaults](framework/docs/content/sqlite-driver.md#default-parameters-added-by-the-dsn-rewrite).
  - Recent writes can sit in the `-wal` file, so a backup that copies only
    the `.db` file can miss them.
  - If another process holds a read open for more than 5 seconds during that
    first switch, the first query fails with `database is locked`. Retry once
    the reader finishes.
  - Code that runs `PRAGMA journal_mode=DELETE` on an open connection should
    also run `PRAGMA synchronous=FULL`.
- **SQLite search finds a document's row without a scan**
  ([#1408](https://github.com/DonaldMurillo/gofastr/pull/1408)).
  `SQLiteFTS.EnsureSchema` adds a `<table>_ids` table, so replacing or
  deleting a document no longer reads the whole index. Adding a new one
  still does. An older build can keep using the same database.
- **Plugin assets are sent gzipped and with an ETag**
  ([#1408](https://github.com/DonaldMurillo/gofastr/pull/1408)). This covers
  `AssetServer.AddBytes` and files from an `embed.FS`; HTML stays
  uncompressed, and any other filesystem is read on each request as before.
- **Shared progressive hydration engine across all runtime bundles** ([#1360](https://github.com/DonaldMurillo/gofastr/issues/1360), [#1400](https://github.com/DonaldMurillo/gofastr/issues/1400)). Extracted marker discovery, scanner activation, `_detach` callbacks, and the single `MutationObserver` into `core-ui/runtime/frag/hydrate.js`, shared verbatim by `runtime.js`, `static`, `embed-runtime.js`, `hydration.js`, and `hydration-root.js`, and moved the scoped module allowlist check to the top of `loadModule` in `frag/loader.js` before the cache lookup. Scoped containers now rescan emptied signal elements, document bundles skip nodes removed in the same mutation batch, and explicit out-of-scope loads reject before consulting the cache.
- **Less work when rendering and streaming**
  ([#1410](https://github.com/DonaldMurillo/gofastr/pull/1410)). Node trees
  render into one pooled buffer, and a streamed CRUD list (`?stream=true`)
  is flushed after its first row and then in batches instead of after every
  row. The output is the same.
- **`TypedQuery.Exists` stops at the first match** instead of counting
  every one ([#1410](https://github.com/DonaldMurillo/gofastr/pull/1410)).
- **The outbox relay purges expired rows at most once a minute** once the
  backlog is gone, in batches of 1000, instead of on every pump
  ([#1410](https://github.com/DonaldMurillo/gofastr/pull/1410)).

### Fixed

- **Empty callout blocks in `core/content` and `framework/contentui` are now dropped on save and normalization instead of failing validation with HTTP 400.** Callouts with no nonblank title and no non-empty child blocks (including ones holding only empty paragraphs or nested empty callouts) are removed like empty paragraphs and headings, older stored articles containing them open as editable across formats, and callouts with invalid properties, text, or children are still refused; see [Rich content](framework/docs/content/content.md).
- **`gofastr dev --share` now allows `/__gofastr/visitor.js` (GET and HEAD)** so shared pages load their visitor bootstrap script through the preview gateway while keeping `/__gofastr/visitor` blocked.
- **Headless keyboard controls no longer intercept `Alt`, `Ctrl`, or `Meta` arrow and navigation shortcuts** (such as `Alt+Left` browser back). Added shared `window.__gofastr._modKey` in the core kernel and applied it to arrow/Home/End and type-ahead handlers across `tabs`, `tree`, `menu`, `resizable`, `sortablelist`, `combobox`, and the other headless/runtime key handlers while keeping `Shift` behaviour, combobox `Alt+ArrowDown`/`Alt+ArrowUp`, and non-navigation keys (`Enter`, `Space`, `Tab`) unchanged.
- **The back-to-top button no longer stays hidden while scrolled down after a multi-entry `IntersectionObserver` callback.** `headless-navigation` now reads the newest entry (`es[es.length - 1]`) instead of the oldest (`es[0]`).
- **SQLite queue claims now wait while a settle in the same process is in flight or retrying**, preventing heavy claim traffic from starving `Ack`, `Nack`, or release past the 10-second settle timeout and running a finished job again. This covers one process only; see [Background jobs](framework/docs/content/queue.md#lanes-and-leases-dbqueue).
- **Ambient-transaction CRUD writes no longer drop events on SQLite timestamps, JSON scalars, `AfterUpdate` redaction, or transient `SQLITE_BUSY` during the commit probe.** Rolled-back `RestoreOne` calls on soft-delete entities without `updated_at` no longer emit `entity.updated`, and an ambient write whose row no longer matches after the transaction ends (rolled back or overwritten before the probe) now logs the drop instead of returning silently; see [Hooks & transactions](framework/docs/content/hooks-and-transactions.md#transactions--appintx).
- **Nav-less runtime bundles no longer load router modules** ([#1360](https://github.com/DonaldMurillo/gofastr/issues/1360), [#1400](https://github.com/DonaldMurillo/gofastr/issues/1400)). Moved `intercept`, `preload`, `parts`, and `activelink` module loading into `nav.js` (`__gofastr._routeModules()`) and removed the `typeof loadPage` probe from `boot.js` (and the `loadPage` parameter from `composeHydration`), so `hydration.js` and `embed-runtime.js` never request router modules even when a host page defines `window.loadPage` and `window.__gofastr_routes`.
- **Scoped hydration containers no longer receive `data-cui-os`** ([#1360](https://github.com/DonaldMurillo/gofastr/issues/1360), [#1400](https://github.com/DonaldMurillo/gofastr/issues/1400)). `frag/kernel.js` now writes `data-cui-os` only when the scope is `document`, leaving the host's container attributes untouched under `HydrationTagFor`.
- **An outbox purge no longer leaves deliveries without their event**
  ([#1410](https://github.com/DonaldMurillo/gofastr/pull/1410)). It deletes
  the events and exactly their deliveries in one transaction. Before, an
  event that settled during the purge could lose its row and keep its
  deliveries.

## [0.112.0] - 2027-01-01

### Added

- **Camera and microphone in Linux desktop apps.** The app's own pages may
  use them; other sites and screen capture are refused. Open `camera` or
  `microphone` in your `Permissions-Policy` first. See
  [the Linux notes](https://github.com/DonaldMurillo/gofastr/blob/v0.112.0/framework/docs/content/desktop.md#running-on-linux-desktops).
- **WebKit's page sandbox is on in Linux desktop apps where the system
  allows it.** On Ubuntu 23.10 and later it needs an AppArmor profile, and
  the app logs a warning without one. See
  [how to add it](https://github.com/DonaldMurillo/gofastr/blob/v0.112.0/framework/docs/content/desktop.md#the-page-sandbox).
- **`localrun.ListIn(dir)`** lists the runs of a registry you name.
- **Flexible file uploads** ([#1388](https://github.com/DonaldMurillo/gofastr/pull/1388)).
  `framework/headless` and `framework/ui` add customizable upload previews,
  custom triggers, multi-file queues, and async/chunked uploads.
- **Tracked local hooks, opt-in CI, review gates, and scoped audit hook**
  ([#1384](https://github.com/DonaldMurillo/gofastr/pull/1384),
  [#1390](https://github.com/DonaldMurillo/gofastr/pull/1390),
  [#1391](https://github.com/DonaldMurillo/gofastr/pull/1391)).
  `gofastr init` ships repo guardrails, preserves custom `AGENTS.md` on
  `--reinit --guardrails`, and scopes `pr-review-findings` to the current
  head SHA.
- **Expanded `gofastr verify` rules and browser probes**
  ([#1383](https://github.com/DonaldMurillo/gofastr/pull/1383),
  [#1386](https://github.com/DonaldMurillo/gofastr/pull/1386)).
  Ports repolint hygiene checks as six contract rules and adds five
  `appguard` AST analyzers plus three `uiaudit` browser probes.
- **Runtime radio playlist configuration and private admin page for `examples/site`**
  ([#1398](https://github.com/DonaldMurillo/gofastr/pull/1398)).
  `siteradio.MediaStore` persists track order and visibility atomically
  under `$XDG_STATE_HOME`, `siteradio/radioadmin.Page` manages order,
  per-track visibility, and seasonal metadata tags from a private
  `battery/admin` host, and hiding all tracks omits the site's radio
  trigger. See [static export](https://github.com/DonaldMurillo/gofastr/blob/v0.112.0/framework/docs/content/static-export.md#example-site-radio-player-and-upstream-asset-cache-examplessitesiteradio).

### Fixed

- **`gofastr desktop install` works on a fresh Ubuntu, Debian or Fedora
  account.** It refused `~/.local/bin` because those systems make folders
  group-writable. It now accepts that when the group is your own and has
  nobody else in it, and names the folder when it still refuses.
- **The Linux tray icon works on GNOME and no longer uses CPU while idle.**
  It took about 3% of a core, `CloseHidesWindow` did not see GNOME's tray, and
  an icon over 256 pixels was refused.
- **A tray row that opens a page now shows the window.** With the window
  hidden by `CloseHidesWindow`, the page opened where nobody could see it, on
  every platform. On Linux the tray menu no longer lists Show and Quit twice.
- **A Linux desktop app survives the end of its session bus,** and
  `Window.SetFrame` answers `unsupported` on Wayland when it is asked for a
  position, which Wayland does not let an app choose.
- **The production memory limit follows systemd.** An app in a unit with
  `MemoryMax` ignored it and read only a container's limit.
- **Refused process modules say why.** On a host that keeps user namespaces
  from the server, the error now names the cause and points to
  [the AppArmor profile](https://github.com/DonaldMurillo/gofastr/blob/v0.112.0/framework/docs/content/process-modules.md#linux-sandbox)
  to add.
- **The ChatGPT plan store says what is missing on Linux:** the `secret-tool`
  program, or a keyring that answers. `chatgpt.New` now wraps
  `ai.ErrUnavailable`, so compare with `errors.Is`.
- **`service install` after `su` or `sudo` says to log in as that user.**
- **Generated entities and clients keep zeros.** A required number or bool
  with the value `0` or `false` was left out of the JSON. Run
  `gofastr generate` to get the change.
- **Fixes on 32-bit servers.** A bash tool timeout, a CDN's `Retry-After`,
  seed counts and GGUF header values could overflow, and choosing a port for
  an isolated run could fail, on a 32-bit build such as 32-bit ARM.
- **`gofastr verify` no longer lists its preview app among your running
  apps,** and a macOS bundle's executable is always `0755`.
- **Shared-page shutdown, Redis error handling, SQL quoting, and YAML diagnostics**
  ([#1389](https://github.com/DonaldMurillo/gofastr/pull/1389),
  [#1393](https://github.com/DonaldMurillo/gofastr/pull/1393)).
- **A refused analyzer command names only the opt-ins you can use** ([#1328](https://github.com/DonaldMurillo/gofastr/issues/1328)).
  When `contracts.complexity.command` or `contracts.duplication.command` comes
  from a discovered settings file, `gofastr build`, `dev` and `defer` told you
  to pass `--allow-commands` or `--config`, which only `gofastr verify` takes.
  They now name `GOFASTR_CONTRACTS_ALLOW_COMMANDS=1` alone.
- **`gofastr audit code` lists the analyzers that did not run, and exits 1** ([#1328](https://github.com/DonaldMurillo/gofastr/issues/1328)).
  It and the `dev_verify` MCP tool dropped analyzer errors and could report
  "Clean" for a check that never ran. The errors are in the text report and
  under `errors` in the JSON. A CI job that passed with a refused or failing
  analyzer now fails: fix the analyzer, or set
  `GOFASTR_CONTRACTS_ALLOW_COMMANDS=1` to allow its command.
- **Paths in printed commands work in the Windows Command Prompt** ([#1328](https://github.com/DonaldMurillo/gofastr/issues/1328)).
  They are in double quotes there, since `cmd.exe` keeps single quotes as part
  of the path. A path holding `$` or a backtick keeps single quotes for
  PowerShell and Git Bash, so paste that one there.
- **`gofastr primitives` finds Python base classes the way Python does** ([#1328](https://github.com/DonaldMurillo/gofastr/issues/1328)).
  A nested test class took its base from any enclosing class body, so a cited
  test could be missed or accepted wrongly. Only the class body directly around
  it, then the module, is searched now.

## [0.111.0] - 2026-12-31

### Added

- **Accept the sessions of Clerk, WorkOS or another hosted service** ([#1070](https://github.com/DonaldMurillo/gofastr/issues/1070)).
  `auth.NewJWTSessions` checks the service's signed session token against its
  published keys, without an SDK, and plugs into `ExternalSessionMiddleware`.
  `auth.ClerkSessions` and `auth.WorkOSSessions` hold the settings, and the
  `ExternalSessionProvider` interface lets an app change the service in one
  place. See [the guide](https://github.com/DonaldMurillo/gofastr/blob/v0.111.0/framework/docs/content/auth.md#accept-clerk-workos-or-another-services-token).

## [0.110.0] - 2026-12-31

### Changed

- **`gofastr audit model install` needs no `--file` or `--url`.** It downloads
  the UI audit model, or the code audit model with `--code`, from a pinned
  release and checks its SHA-256. Passing both flags now exits 2. See
  [the UI audit guide](https://github.com/DonaldMurillo/gofastr/blob/v0.110.0/framework/docs/content/audit-ui.md).
- **`gofastr verify --audit`, the post-edit hook and `dev_verify` use the local
  code audit model** when one is installed, as `gofastr audit code` does. Set
  `GOFASTR_CODE_AUDIT_MODEL=off` to keep the built-in checks only.

### Fixed

- **A popover no longer jumps the first time it opens.** One anchored to its
  button stays unseen until it is placed, and a second click on that button
  closes it.
- **[Agent permissions](https://github.com/DonaldMurillo/gofastr/blob/v0.110.0/framework/docs/content/agent-permissions.md) work on
  Postgres.** The plugin created and read its tables with SQLite syntax, so an
  app on Postgres stopped at start. Changes to one company's permissions wait
  for each other there.
- **Overlay Tab containment and background isolation** ([#1371](https://github.com/DonaldMurillo/gofastr/pull/1371)) — `Tab` and `Shift+Tab` inside modals, intercepted drawers, pane overlays, and trapped disclosures now step explicitly across every control (including buttons, links, checkboxes, radio groups, open shadow roots, iframes, and media controls on WebKit) while preserving native segment navigation in date/time inputs and inner drawer traps. Intercepted drawers and sheets now isolate the page behind them with shared `inert` ownership until the last layer closes, allowing modal dialogs to escape cleanly. See [Runtime Contract](https://github.com/DonaldMurillo/gofastr/blob/v0.110.0/framework/docs/content/runtime-contract.md).
