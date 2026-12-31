# Changelog

All notable changes to GoFastr. Follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/) with semver-ish
calendar versions (`YYYY-MM-DD` per substantive release until the API
stabilises). Breaking changes are clearly marked with **BREAKING**.

Older releases live in [`changelog/`](changelog/), ten minor versions per
file: [v0.90–v0.99](changelog/v0.90-v0.99.md),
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

- **Accept the sessions of Clerk, WorkOS or another hosted service** ([#1070](https://github.com/DonaldMurillo/gofastr/issues/1070)).
  `auth.NewJWTSessions` checks the service's signed session token against its
  published keys, without an SDK, and plugs into `ExternalSessionMiddleware`.
  `auth.ClerkSessions` and `auth.WorkOSSessions` hold the settings, and the
  `ExternalSessionProvider` interface lets an app change the service in one
  place. See [the guide](framework/docs/content/auth.md#accept-clerk-workos-or-another-services-token).

### Changed

- **`gofastr audit model install` needs no `--file` or `--url`.** It downloads
  the UI audit model, or the code audit model with `--code`, from a pinned
  release and checks its SHA-256. Passing both flags now exits 2. See
  [the UI audit guide](framework/docs/content/audit-ui.md).
- **`gofastr verify --audit`, the post-edit hook and `dev_verify` use the local
  code audit model** when one is installed, as `gofastr audit code` does. Set
  `GOFASTR_CODE_AUDIT_MODEL=off` to keep the built-in checks only.

## [0.109.1] - 2026-12-31

### Fixed

- **A popover no longer jumps the first time it opens.** One anchored to its
  button stays unseen until it is placed, and a second click on that button
  closes it.
- **[Agent permissions](https://github.com/DonaldMurillo/gofastr/blob/v0.109.1/framework/docs/content/agent-permissions.md) work on
  Postgres.** The plugin created and read its tables with SQLite syntax, so an
  app on Postgres stopped at start. Changes to one company's permissions wait
  for each other there.
- **Overlay Tab containment and background isolation** ([#1371](https://github.com/DonaldMurillo/gofastr/pull/1371)) — `Tab` and `Shift+Tab` inside modals, intercepted drawers, pane overlays, and trapped disclosures now step explicitly across every control (including buttons, links, checkboxes, radio groups, open shadow roots, iframes, and media controls on WebKit) while preserving native segment navigation in date/time inputs and inner drawer traps. Intercepted drawers and sheets now isolate the page behind them with shared `inert` ownership until the last layer closes, allowing modal dialogs to escape cleanly. See [Runtime Contract](https://github.com/DonaldMurillo/gofastr/blob/v0.109.1/framework/docs/content/runtime-contract.md).

## [0.109.0] - 2026-12-31

### Added

- **Localize live numbers inside one container.** With
  `widget.HydrationTagFor(id)`, number bindings use the nearest `lang` on
  the container or its ancestors. A binding inserted later picks up the
  current signal value. See [the example](https://github.com/DonaldMurillo/gofastr/blob/v0.109.0/framework/docs/content/browser-runtime.md#keep-hydration-inside-one-container).
- **Adopt conditional fields one form at a time.** Keep the form, watched
  controls and `headless.ConditionalField` inside the hydration root.
  Input, change and reset events update the fields there. Controls outside
  the root cannot drive them, even if associated with the same form.
- **Hydrate interactive controls in one container.** Counters, steppers,
  sliders, copy buttons and live validation summaries now work with
  `widget.HydrationTagFor(id)`. Keep each control and its copy source
  inside the root. Copy feedback stays local and native form validation
  stays enabled. Use one hydration root per document. [#1363](https://github.com/DonaldMurillo/gofastr/pull/1363)
- **Style a standalone control.** An existing Go page can combine theme
  tokens with `ui.ComponentCSS` for the controls it renders. Include the
  styles for controls you intend to insert later. [See the example](https://github.com/DonaldMurillo/gofastr/blob/v0.109.0/framework/docs/content/browser-runtime.md#style-a-control-without-a-gofastr-layout).
- **Keep the host database schema.** Apps that use no modules can pair
  `framework.WithoutModules()` with `framework.WithoutAutoMigrate()` to
  skip the module settings table and entity migrations. Registering a
  module in this mode panics. Configured migrations and seeds still run.
  [#1365](https://github.com/DonaldMurillo/gofastr/pull/1365)
- **Keep your existing login.** Install `auth.ExternalSessionMiddleware`
  before session and role checks. The host verifies each sign-in and
  supplies the user and roles. Streams recheck that same sign-in and
  stop on revocation, verification failure or a change of user. [#1367](https://github.com/DonaldMurillo/gofastr/pull/1367)
- **Refresh an island from a host endpoint.** Set an HTML signal with
  trusted server markup to hydrate newly inserted controls. The host
  supplies styles and handles the request. Automatic RPC forms still
  require document hydration. [#1368](https://github.com/DonaldMurillo/gofastr/pull/1368)
- **Configure UI behavior.** Resizable panes can remember their size,
  comboboxes can highlight the first option and fetch on focus, and table
  rows can follow their primary link. [#1361](https://github.com/DonaldMurillo/gofastr/pull/1361)
- **Check code quality.** Run `gofastr verify quality` for complexity and
  duplicate code. Configure thresholds or external tools in
  `gofastr.settings.yml` and use `--suppress` to record a reason for a
  specific exception. [#1364](https://github.com/DonaldMurillo/gofastr/pull/1364)
- **Say why a macOS app wants the microphone or camera** with
  `gofastr desktop build --mic-usage="..." --camera-usage="..."`. A notarized
  build also needs `--entitlements`. The build names any missing entitlements.
- **`desktop.MenuItem.Checked`** draws a check mark beside a menu item on
  macOS. Custom shells get `WindowConfig.AppOrigin`, which tells the app's own
  pages from others a window may show.
- **Standard macOS menus** include Hide, Hide Others and Show All, and a Window
  menu with Minimize and Close. ⌘H, ⌥⌘H, ⌘M and ⌘W no longer reach the page,
  and ⌘W on the main window quits the app unless `Tray.CloseHidesWindow` is
  set. A menu item of yours with the same `Key` keeps it.

### Fixed

- Scoped HTML updates no longer load stylesheets from the page's widget
  catalog. Supply any required fragment styles in the host page.
- Confirmation dialogs now support Tab and arrow key navigation.
  [#1369](https://github.com/DonaldMurillo/gofastr/pull/1369)
- **macOS desktop windows handle file inputs, downloads, new windows, and the
  camera and microphone.** File inputs, downloads and new windows did nothing
  before. A link to another site that opens a new window now goes to the
  default browser. The app still refuses same-tab links to other sites. The app's own pages
  can request camera and microphone access. Tab also stops on links. A
  download replaces an existing file only once it is complete. See
  [the desktop guide](https://github.com/DonaldMurillo/gofastr/blob/v0.109.0/framework/docs/content/desktop.md#links-downloads-uploads-and-the-camera-on-macos).
- **A new app's MCP manifest and server card use `APP_BASE_URL`.** Behind a
  proxy that ends TLS they named `http://<host>/mcp`, which often answers a
  POST with a redirect. The site at gofastr.dev had the same fault. In an existing app,
  add `BaseURL: os.Getenv("APP_BASE_URL")` to `framework.AppConfig`, or list
  the proxy in `AppConfig.TrustedProxies`. See
  [Base URL and proxy trust](https://github.com/DonaldMurillo/gofastr/blob/v0.109.0/framework/docs/content/agent-ready.md).

## [0.108.0] - 2026-12-30

### Added

- **Hydrate controls in an existing Go page.** Mount `widget.HydrationHandler()`
  on your HTTP mux. Use `widget.HydrationTagFor("account")` for signals and
  tabs in one container, or `widget.HydrationTag()` for controls across the
  page. Both load behavior modules on demand and leave routing to your app.
  Custom behaviors can opt into scoped hydration with `registry.RootScoped()`.
- **Add navigation and widget discovery** with `widget.RuntimeHandler()` and
  `widget.RuntimeTag()`. See [the adoption guide](framework/docs/content/browser-runtime.md#hydrate-a-control-in-an-existing-go-page)
  to choose a runtime and mount it on `net/http`.

### Changed

- **Every package holds a coverage floor.** `scripts/coverage-floors.sh`
  reads `scripts/coverage-floors.txt`: 490 rows, each half a point under
  what the package measures. The script used to hold 136 rows that sat 9
  points under on average. A package with no row must reach 80%. The gate
  also fails when coverage is 2 points or more above its floor, so run
  `scripts/coverage-floors.sh --rebaseline` after adding tests: it raises
  rows and lowers none. New tests take the gated packages from 87.5% to
  91.3% of statements. See [Contributing](docs/contributing.md).

### Fixed

- **A harness key file with a damaged nonce is refused with an error.**
  A `.dek` header or escrow file whose nonce was not 12 bytes panicked the
  process. `ImportDEK`, `LoadOrCreateDEK`, `RotateKEK`, `ExportDEK` and
  `OpenWithKEK` now return `sqlite: nonce is N bytes, want 12`.

- **Kiln's `set_theme` and `set_app_config` refuse a low-contrast theme
  with a `validation` error.** They answered `internal error` when
  filled-button text had less than 4.5:1 contrast against its fill. The
  answer names the pair and its ratio, and the theme stays as it was.

- **Kiln refuses an index that names one field in two cases**, such as
  `title` and `TITLE`, like an exact repeat.

- **`style.Theme.Validate` refuses a nil or non-struct entry in
  `Theme.Extensions`.** `ApplyTokens` panicked on one. The error names the
  entry, such as `Theme.Extensions[1]`.

- **A heading's auto id no longer ends in a hyphen when its slug is cut at
  64 bytes.** Only ids that ended in a hyphen at the cap change.

- **`core-ui/store` stamps a non-finite float as `Infinity`, `-Infinity`
  or `NaN`.** `Bind` and `BindAttr` wrote `+Inf` for a float64 and an
  empty string for a float32, and the runtime then painted another value.

- **`GOFASTR1414` names each dialect arm by the dialect its condition
  selects.** The arms of `if dialect == "sqlite"` were labelled the wrong
  way round. An arm is also compared only with the other arm of its own
  statement: two unrelated dialect switches over one table were reported
  against each other.

- **`GOFASTR1907` follows a wrapped webhook handler.**
  `r.Post("/webhooks/x", wrap(handler))` was reported as unverified when
  the handler checked the signature in another file.

- **The `rootwrite` analyzer no longer takes `os.Lstat(filepath.Dir(p))`
  for a symlink check of `p`.**

- **`primitives.yml` accepts an unquoted `version: 1` beside a
  `primitives:` section.** It was refused with "version must be 1", so
  settings such as `strict: false` were not applied.

- **The registry tool reads `impl Trait for &T`, `&mut T`, `*const T` and
  `*mut T` in Rust as impl blocks**, so adding or removing one counts as
  an API change.

- **`cmd/auditeval` refuses a `-gold` file with no cases.** It printed
  `NaN%` and exited 0.

## [0.107.0] - 2026-12-29

### Added

- **Add one route to an existing Go service.** Use `owner.WithExtractor`
  for one request or `framework.WithOwnerExtractor` for one app to reuse
  your login for row ownership. `app.Prepare(ctx)` returns an `http.Handler`
  for your server. See [the example and how to roll back](examples/README.md#add-reads-to-an-existing-service)
  and [application hosts](framework/docs/content/application-hosts.md#using-an-existing-http-server).

- **Use a cache on its own.** [`core/cache`](framework/docs/content/cache.md)
  provides in-memory and Redis caches and shares concurrent loads for a key.
  Existing `battery/cache` imports keep working.

- **Articles from the editor you choose.** People write in Tiptap, ProseMirror,
  Lexical, an HTML or Markdown editor, or one you connect yourself. `core/content`
  saves the result in one format that belongs to no editor, and
  `framework/contentui` draws it in Go with the components the rest of the site
  uses, your own blocks included. The page needs no editor code. A
  `contentui.Field` puts it in an entity's forms and API, with a Markdown text box
  until you connect an editor. See
  [Rich content](framework/docs/content/content.md).

- **A plugin's frame can stay in the browser's cache.** `pluginhost.WithInlineScript`
  allows one script inside a framed document by its hash, and `cached: true` in the
  manifest loads an entry with a hash in its name as it is. Browsers fetch a script
  file again for every sandboxed frame, but keep the document. See
  [Plugin platform](framework/docs/content/plugin-platform.md#let-the-browser-keep-the-frame).

- **`ui.MarkdownHTML`** draws prose that is already HTML as `ui.Markdown` draws its
  source. `ui.Markdown` tables now follow the alignment row (`|:-:|--:|`), which
  they ignored before.

- **Shared pages, in memory and at a CDN.** Mark a screen that looks the same to
  everyone with `app.Shared(app.SharedPage{Entities: []string{"posts"}})`. The
  server renders it once and answers every visitor from memory. A CRUD write, a bulk
  write, a generated repository, `App.EraseUserData` or `App.ImportData` drops the
  pages that show what it changed before the call returns. A write to an entity on such a page fails in a
  transaction without a commit queue, so use `App.InTx` there. `uihost.WithPageCDN` with
  `cdn.Cloudflare` or `cdn.Fastly` from the new `battery/cdn` lets the CDN keep the
  page too, tagged and purged when it changes. Call `UIHost.BustPages` after a
  write that does not go through CRUD. A shared page is public: its render sees no
  user, and it cannot have a policy. See
  [Shared pages and CDNs](framework/docs/content/shared-pages.md).

- **`HookRegistry.RegisterConverter`** registers a function that turns a written
  value into what its column stores. It runs before a create and an update, and in
  `TypedQuery.UpdateAll`, which runs no other hook. See
  [Converters](framework/docs/content/hooks-and-transactions.md#converters).

### Changed

- **BREAKING** [Verification](framework/docs/content/contracts.md) now runs
  tests in a trusted app directory and checks public pages in Chrome for
  accessibility, SEO and Core Web Vitals. Missing route, role, permission
  and entity coverage in a manifest and unguarded mutations fail by default.
  Run `gofastr verify` before building a screen app. Production builds
  block unresolved entries in `contracts.defer` even with `--no-contracts`.
  For nested apps, pass the same `--pkg ./cmd/server` to verify and build
  from the project root. `--pkg` requires a main package directory or import
  path. Individual Go files cannot establish which app was audited.

### Fixed

- **`TypedQuery.UpdateAll` and `DeleteAll` refresh pages on live data.** Those pages
  kept the old rows until something else changed.

- **A delete refreshes live pages that show the rows it takes along.** A row the
  database deleted by `CASCADE`, or unlinked by `SET NULL`, stayed on open pages.

- **A generated repository writes like the entity's own routes.** Its handler came
  from `NewCrudHandler`, so its writes did not reach live data or the outbox. Run
  `gofastr generate app` again to get the new repositories.

- **The `Link` header of a page under a locale prefix names the markdown of that
  locale.** `/es/about` pointed to the markdown of `/about`.

- **The code block's language label and copy button are easier to read.** In
  the default dark palette they sat at APCA Lc 41, below the 60 `audit ui`
  asks for; they now reach 62.

- **`ui.TabNav` opens on its current tab.** A strip wider than the phone
  started at its first tab, with the current one cut off or out of view. A
  browser without `scroll-initial-target` still starts at the first.

- **`gofastr audit ui --as` signs in to an app that mounts `auth.CSRF`.**
  The app refused the audit's `dev_session` call with a 403.

- **`gofastr audit ui` reads tinted backgrounds and hidden headings.** A
  `color-mix()` or `oklab()` color counted as opaque, so readable text was
  reported at zero contrast. Text, a surface or a border colored with `lab()`,
  `lch()` or `color()` was left out of the contrast and surface checks. A
  heading kept for screen readers and a trail
  with `CompactMobile` on a phone were reported as clipped text. A submit button drawn
  as secondary no longer counts as a competing primary button.

- **`gofastr audit ui --a11y --schemes light,dark` audits each page in its own
  scheme.** The accessibility scan saved its scheme in the browser, and the
  next page opened in it.

- **`gofastr audit code` accepts a name quoted by `query.QuoteFolded`.** SQL
  joined from string literals and quoted identifiers is no longer reported
  as `code.s1.raw_sql_interpolation`.

- **`GOFASTR1102` sees a scope checked with `auth.HasScope` or an embed
  grant's `HasScope`.** The coverage recorder now notes it, so a test that
  exercises the check clears the warning. Run `gofastr test` again.

- **`gofastr dev` does not call a contract report clean when part of it was
  not checked.** An analyzer that failed or a file that did not parse is now
  listed as `not checked`. `gofastr verify` no longer prints "Contracts
  verified" above the count of files it could not parse.

- **`GOFASTR2008` reports a session cookie with a camel-case name again.**
  `userSession`, `appSession` and `JWTToken` are read as words, like
  `user_session`. Since v0.104.0 only names split at `_`, `-` or `.` were.
  See [Contracts](framework/docs/content/contracts.md).

- **A `test_file` rule cannot name a test its runner never runs.** Lint now
  refuses a Playwright test or group marked `fixme`, and a `test_` method of
  a Python class that is not named `Test...` and cannot descend from
  `TestCase`. See
  [the registry format](primitives/README.md#tests-in-other-languages).

- **`GOFASTR1408`, `1415`, `1416` and `1418` read the column or assignment
  that follows a SQL comment.** `id TEXT PRIMARY KEY, -- the key` followed
  by `user_id TEXT` on the next line hid `user_id` from them, and since
  v0.104.0 a comma inside the comment did too. A column named in double
  quotes with `--`, a comma or `'` in it no longer hides the columns after it.
  `GOFASTR1417` and `GOFASTR1414` skip such a name too: a column called
  `"from"` no longer ends the `SET` list, and `and` inside a quoted name no
  longer splits a `WHERE` predicate.

- **A password change is refused again when the account's two-factor state
  cannot be read.** Since v0.104.0 a failed lookup let the change through. It
  answers 500 again and the password stays as it was.

- **A `BeforeGet` hook runs before `?fields=` is checked.** Since v0.104.0 a
  GET that named an unknown field answered `unknown_projection_field`
  without running the hook, so a hook that refuses the request was skipped.

- **An upsert refused because its row changed mid-write says `upsert:`
  once.** Since v0.104.0 it read `upsert: upsert: ...`.

- **The admin activity feed asks `UI.ActorName` only for an account Auth
  cannot name.** Since v0.104.0 the hook ran for every actor, also one whose
  email was shown.

- **`admin.Link` has its fields in the order `Group, Label, Href, Icon`
  again.** v0.104.0 to v0.106.0 had them in another order, which changed what
  a literal written without field names means.

- **A SQLite table rebuild drops the unique index of a column that one step
  renames and stops declaring `Unique`.** The index kept the column's old
  name, came back after the rebuild and went on refusing duplicates.

- **`migrate generate` no longer lists `DROP TABLE gofastr_rebuild_guard`
  as a destructive drop.** That is the temporary table a SQLite rebuild's
  safety check makes and removes.

- **The `db` readiness check pings the database `App.DB` holds when it
  runs.** Since v0.104.0 it kept the handle from boot, so a host that swapped
  `App.DB` and closed the old one got 503 from `/readyz` from then on.

- **`gofastr generate app` writes the same files on every run for a node
  with several text props.** Its phrases were numbered in map order, so a
  second run could swap them.

- **A spec whose `crud` and `exposure.crud` disagree is refused with both
  values.** The message showed a memory address in place of the second one.

- **`CSRFConfig`, `IdempotencyConfig`, `RateLimitConfig` and
  `SecurityHeadersConfig` have their fields in the v0.103.0 order again.**
  v0.104.0 to v0.106.0 had some in another order, which changes what a
  literal written without field names sets.

- **`gofastr pack` keeps the signed-in home when `app.go` has a method
  named like a function it reads.** A method called `marketingHeader`
  above the function hid it, so the home screen lost `layout: app`.

- **`gofastr pack` refuses `nil` where a string, a bool or a schema
  constant belongs.** It read such a setting as unset.

- **A spec that writes `read_scope` twice, once with `filter: []`, loads
  again.** Since v0.104.0 the two were refused as conflicting, with a
  message that showed the same value on both sides.

- **`Idempotency` hands the handler an empty body when the request has
  none.** Since v0.104.0 a request built with a nil `Body` reached the handler
  with it still nil.

## [0.106.0] - 2026-12-28

### Added

- **Comment limits for the languages other than Go.** A registry rule can
  now cap comment lines in TypeScript, JavaScript, Python and Rust with
  `max_source_comment_lines` and `max_source_test_comment_lines`. On a
  primitive they count the files it owns, on a north star the files below
  `owned_source`. Tool directives and generated files do not count. See
  [Building with agents](framework/docs/content/building-with-agents.md).

## [0.105.0] - 2026-12-28

### Added

- **A registry rule can name a test in TypeScript, JavaScript or Python.**
  `enforced_by` takes `test_file: <file>` or `<file>::<test name>`, and
  lint refuses a name the file does not run, such as a skipped test. The
  new `owned_source` setting requires an owner for every source file of
  any language the registry reads. See
  [the registry format](primitives/README.md#tests-in-other-languages).

## [0.104.0] - 2026-12-28

### Added

- **People can approve an agent to act for them.** `auth.AgentPlugin` serves
  `/auth/agent/*`: a registered client asks for one HTTPS resource, such as an
  MCP endpoint, the person signs in and allows or denies it, and the client
  gets a token for that resource alone. It takes an authorization code with
  PKCE or a device code. The answer reaches a client on another origin under
  the default security headers, and a required passkey still applies. See
  [Delegated agent access](framework/docs/content/auth.md#delegated-agent-access).

- **`battery/agentpermissions` lets a person choose what their agent may do.**
  You list the actions, a company policy narrows them, and the owner ticks the
  ones to delegate on a permissions page. `Check` allows an action only when
  the policy, the owner's own authority and the owner's consent all do. The
  pages ask for the second sign-in step first, a required passkey included.
  `AuthManager.TwoFactorEnabled` reports whether an account has one. See
  [Agent permissions](framework/docs/content/agent-permissions.md).

- **Strict input for CRUD routes.** `framework.WithStrictInput()`, or
  `StrictInput: true` on one entity (`strict_input: true` in a declaration),
  answers 400 to a write with an unknown key and to a malformed `?page=`,
  `?limit=`, `?per_page=` or `?offset=`. Without it both are ignored as before.
  See [Strict input mode](framework/docs/content/entity-declarations.md#strict-input-mode-strictinput).

- **`gofastr audit ui` checks a running app in headless Chrome.** It finds sideways
  scrolling, layout shifts after a form submit, sidebars that scroll away, stacked
  filter rows, clipped text and broken images at four screen sizes. Add your own
  rules under `ui_audit:` in `gofastr.settings.yml`, and accept today's findings
  with `--write-baseline`. It exits 1 on a blocking defect and lists every check it
  could not run. See [UI audit](framework/docs/content/audit-ui.md).

- **`gofastr audit code` points out hand-written code the framework already
  covers**, such as sessions, uploads, webhooks and HTML pages. These notes do not
  fail the run; blocking errors exit 1. `gofastr verify --audit` runs it with the
  contracts, and `gofastr audit code recipes` prints the packages to use. New apps
  run it after each agent edit.

- **`gofastr verify` has 11 new rules.** `GOFASTR1905` is an error (see Changed).
  `GOFASTR1906` (sensitive GET with no guard) and `GOFASTR1907` (webhook with no
  signature check) warn. `GOFASTR1111` and `GOFASTR2007` to `GOFASTR2013` are notes.

- **`CrudHandler.TableEmpty` reports whether a table holds no row**, counting
  the rows the caller cannot read: soft-deleted ones, and those a `read_scope`
  or an owner field hides. A generated app's seed uses it. See
  [Hooks and transactions](framework/docs/content/hooks-and-transactions.md).

- **`embed.Surface.Components` names extra components whose actions a frame
  gets.** See Changed, and
  [Embeddable surfaces](framework/docs/content/embed.md).

- **Contributors: `scripts/required-checks-live.sh` names each release check
  that `main`'s branch protection does not require.** Run it before a release.

- **Require a passkey for the accounts you name.** `PasskeyConfig.RequiredFor`
  leaves a password, magic link, emailed code or OAuth sign-in of those accounts
  pending at `TwoFactorURL` until a passkey finishes it. The first one is added
  there, the last one cannot be removed, and a password reset keeps them. Magic
  links and emailed codes now add `?next=` when they send a sign-in to
  `TwoFactorURL`, the authenticator-app page included. See
  [Requiring a passkey](framework/docs/content/auth.md#requiring-a-passkey).

- **Choose how the admin shows times.** The account page has a time zone
  (this browser, UTC or the app's) and a 12- or 24-hour clock, kept in that
  browser. `admin.Config.Time` and `telemetryui.Config.Time` set the default.
  `i18n.WithHourCycle` and `browserzone.With` do the same for your own pages.
  See [Customizing the admin](framework/docs/content/admin.md#customizing-the-admin).

- **`gofastr audit a11y --url` reports a second skip link.** Every page already
  starts with a link to the main content, so one in your layout makes keyboard
  users tab through two. The audit names yours as `duplicate-skip-link` and exits 1.
  Remove it, and set the words with `App.WithSkipLabel`.

- **Desktop notifications can open a page.** Set `Path` on `desktop.Notification`, or pass
  `path` to `notifications.show`, and a click shows the main window, hidden or minimised,
  and opens that path. `Config.OnNotificationClick` lets the app decide instead. In tests,
  `desktoptest` can click a notification and the Dock icon. See
  [desktop](framework/docs/content/desktop.md#notifications-and-what-a-click-opens).

- **`gofastr primitives plan <task>` writes a work plan before an edit.** It
  finds the paths, primitives and symbols the task names in the repository and
  stops on a declared import ban. `gofastr primitives compile-rule` turns a
  rule written in English into the YAML of a `check:`, which `lint`,
  `check --staged` and `stop` then run. A repository with no `go.mod` can keep
  a registry too, with a `primitives.yml` at its root. See
  [Building with agents](framework/docs/content/building-with-agents.md).

### Changed

- **BREAKING: `gofastr verify` fails on incomplete multi-tenant setup**
  (`GOFASTR1905`). It reports an exposed entity with a `tenant_id`, `org_id` or
  `workspace_id` field and no `Scope.MultiTenant`, and a multi-tenant entity in an
  app that mounts no tenant middleware. Set the scope and mount
  `tenant.ResolveMiddleware`, or write why not with
  `//gofastr:allow(GOFASTR1905) <why>`.

- **An embedded frame's script carries only the actions of the screens it
  shows.** `/__gofastr/embed-runtime.js` used to carry every compiled action in
  the app, an admin screen's included. A component that a surface's screen
  builds inside `Render` is no longer among them, so its buttons do nothing in
  the frame until you name its `CompileActions` id in `Surface.Components`. The
  host logs each compiled component no surface reaches or names.

- **An anonymous rtc peer cannot take over a `PeerID` that is in use.** A join
  with an empty `User` and a `PeerID` another socket holds closes with 4409,
  where it used to replace that socket. A guest whose connection drops without
  a close frame stays out until the server notices the dead socket. Return a
  `User` with a fixed `PeerID`, or leave `PeerID` empty for anonymous joins. See
  [rtc](framework/docs/content/rtc.md).

- **Postgres search splits words at a hyphen.** `INV-1042` is indexed as `inv`
  and `1042`, so a search for `1042` finds it, as it does on SQLite and in
  memory. The first start after the upgrade writes the vectors of existing
  rows again, in batches, so old documents are found the same way.

- **BREAKING: the query builders refuse a malformed table or column name.**
  `query.Select`, `Insert`, `Update`, `Delete`, `Count`, joins, `Order` and
  `Cursor` used to remove the bad characters and run with the rest, so
  `Delete("po-sts")` deleted from `posts`. The statement now fails with a
  database syntax error. If you pass an expression such as `COUNT(*)` or
  `lower(name)` as a name, write that query in SQL. See
  [names the builders accept](framework/docs/content/query-dsl.md#table-column-sort-and-cursor-names).

- **Admin and telemetry pages write times in the reader's browser zone**
  instead of UTC. To keep UTC as the default, set
  `Time: browserzone.Display{Zone: time.UTC}`; a reader can still choose
  another zone. The audit log's From and To are still UTC days.

- **BREAKING:** the phrase `i18nui.TelemetryUTC` is gone. Translate
  `i18nui.TelemetryZoned`, `{{time}} {{zone}}`, instead, and write
  `{{zone}}` for UTC in your translation of `ui.telemetry.chartPeak`.

- **BREAKING:** `TypedQuery` (`Find`, `First`, `Count`, `Exists`, `UpdateAll`,
  `DeleteAll`) on owner-scoped entities (`Scope.OwnerField`) now fails closed
  with an error when `ctx` carries no owner instead of reading or mutating
  across all owners. Wrap `ctx` with `owner.AllowCrossOwner(ctx)` in background
  jobs or admin Go callers when cross-owner access is intended. See
  [Row-level filtering, OpenAPI & in-process reads](framework/docs/content/access-control.md#row-level-filtering-openapi-in-process-reads)
  (PR #1279).

- **BREAKING:** An API token that holds only `admin:access` no longer reads or
  writes, through the admin, an entity that declares `Access`. Give the token
  the permissions those entities name in `Access` too, such as `posts:read`. A
  create, update or delete the entity leaves blank needs `<table>:write`.
  Browser sessions are unaffected.
  See [Admin](framework/docs/content/admin.md) (PR #1279).

- **Tools wrapped with `mcp.Gated` no longer show their name to callers they
  refuse.** `tools/list` and `list_changed` leave them out, as they already did
  for `mcp.WithToolGate`. To show the name on purpose, check permission inside
  the tool's handler instead of gating it. See
  [MCP](framework/docs/content/mcp.md).

- **Contributors: this repository's git hooks run no tests.** Pre-commit takes
  seconds. Pre-push runs vet, the analyzers and the contracts on what you
  changed, in about half a minute. CI runs the tests. The three-run model
  review, its skill and the `GOFASTR_SKIP_COMMIT_*` and `GOFASTR_SKIP_PUSH_TESTS`
  variables are gone.

- **`gofastr build` writes a stripped binary.** It runs
  `go build -trimpath -ldflags="-s -w"`, as `gofastr deploy` and
  `gofastr release` already did. The file has no symbol table and no debug
  information, so a debugger such as Delve cannot read it: build with
  `go build` when you need one. `--ldflags` adds your own linker flags, and an
  `-ldflags` in `GOFLAGS` is kept. See [CLI](framework/docs/content/cli.md).

- **Apps are smaller.** A stripped linux/amd64 build of the minimal benchmark
  app went from 32.3 to 13.3 MiB, the CRUD one from 36.1 to 20.1 MiB and the
  docs site from 42.5 to 26.7 MiB. The framework's embedded files are
  compressed and read on first use, and the parts an app does not turn on stay
  out of its binary. Nothing to change.

- **Outside dev mode, an app runs with a smaller heap.** `NewApp` sets the GC
  percent to 50 instead of Go's 100 and, on Linux, a memory limit of 80% of the
  container's cgroup limit. Both are left alone when `GOGC` or `GOMEMLIMIT` is
  set, or when the app set them before `NewApp`. In the comparison benchmark
  the same app idles at 16.9 MiB and peaks at 37.4, where the run of
  2026-12-11 measured 31.6 and 67.2. Set `GOGC=100` and `GOMEMLIMIT=off` for
  Go's own settings. See
  [Memory limits and garbage collection](framework/docs/content/deploy.md#memory-limits-and-garbage-collection).

- **MCP and rtc refuse a browser request that names another site.** A request
  with `Sec-Fetch-Site: cross-site` or `same-site` gets 403. On an MCP server,
  pass the page's origin to `SetAllowedOrigins` to let it in. An rtc signaler
  with its own `WS.CheckOrigin` is unchanged. Requests with no `Sec-Fetch-Site`
  header, such as those from a CLI or an agent, pass as before.

- **A create through a handler you build with `crud.NewCrudHandler` can run as
  one statement with no transaction.** That holds for one row on an entity
  with no create hooks, uploads, cascade writes, relations to check, owner or
  tenant field or `ReadScope`. An entity registered on a `framework.App` keeps
  its transaction. See
  [Hooks and transactions](framework/docs/content/hooks-and-transactions.md).

- **A request signed in with a JWT reads its user in one query instead of
  two** when the user store is `EntityUserStore`.

### Fixed

- **Security fixes in sign-in and the admin** (#1279):
  - The admin's permissions page refuses a change to a role the caller could
    not assign, with 403 `grant-refused` and an audit record. A sub-admin could
    grant permissions to a role that had none and then take that role, or
    change the grants of a role above their own.
  - A person who proves an email address takes over the unverified account
    made with it. The authenticator app an earlier holder set up on that
    account is now removed, as their sessions already were.
  - `/auth/tokens` answers 401 to a bearer JWT that comes without a session
    cookie. It took one on an account with no second sign-in step.
  - Finishing the second sign-in step gives the browser a new session. A
    cookie copied before that step stops working.
  - `/auth/send-verification` and `/auth/verify-email` wait for the second
    sign-in step on an account that has one.
  - An API token cannot queue a background bulk job in the admin. It gets 403.
  - The MCP tools that take a record id refuse `.`, `..`, `_events`, `_batch`
    and `llm.md`, which reached the route beside the record, and report a
    redirect as an error.
  - On SQLite, `SQLOAuthTokenStore` binds its parameters in the right order
    when it refreshes a token, and its table set-up no longer hangs on a pool
    of one connection.

- **Security fixes in webhooks, Web Bot Auth, queues and migrations** (#1280):
  - Matching an event name against a webhook's pattern takes time in line with
    their lengths. A pattern with many wildcards could take exponential time.
  - Web Bot Auth checks a signature's length and form before it looks up the
    agent's key directory, and looks the directory's host up only when it has
    to fetch. A refused request gets one fixed body; internal host names, IP
    addresses and network errors go to the server log only.
  - A `RedisQueue` job past its `MaxAge`, or out of attempts, goes to the
    dead-letter queue when it is reclaimed from a worker that died. A dequeue
    that fails puts the job back as it was.
  - On Postgres, changing a column's type writes a `USING` cast from text to a
    boolean, number, date, JSON or UUID column and between integer and
    boolean, and rolling the change back restores the column's old default.
  - On Postgres, a migration drops a unique constraint whose name is over 63
    bytes by the name Postgres cut it to.
  - A search word over 2047 bytes is left out of a `PgVectorStore` keyword
    query instead of failing it.
  - On Windows, an upload path under a drive or share root no longer loops
    forever while the store resolves it.

- **Fixes in the browser runtime and static export** (#1281):
  - `WithHeadHTML` keeps `<meta>`, `<link>` and `<title>` tags and drops the
    rest. An unclosed `<script>`, a `</script x>` and an `http-equiv` written
    with character references got past the old filter.
  - In a static export, a link to a redirected path goes to the target without
    fetching the redirect's stub page first. The targets in the exported route
    list carry the base path and the trailing slash of the exported pages.
  - A page scrolls again after an open dialog or fullscreen element is removed
    from it. The scroll lock used to stay.
  - A prefetched page that names a slot the current page lacks is loaded in
    full. Its content used to be dropped.
  - A signal named like a method of `Object`, such as `toString`, is seeded
    and read like any other.
  - A plain form whose request fails on the network shows the error toast, and
    a screen reader announces the fallback error toast at once.

- **A store that keeps its rows in SQL stops at its start when the database
  does not answer.** The database queue, the outbox, the webhook stores, the
  admin's saved views, the A2A store, the SQL idempotency and feature-flag
  stores and `access.EnsureSchema` asked once whether the database was
  Postgres. A first query that failed was read as "not Postgres" and kept, so
  every later statement was written for SQLite. They now try three times and
  return the error. `query.ProbePostgresStrict` makes the same check for your
  own code. See [Migrations](framework/docs/content/migrations.md).

- **`framework.TestHandler` serves the routes an app adds when it starts**,
  such as `/healthz`, `/readyz`, `/openapi.json` and `/.well-known/*`. They
  answered 404 in a test. See [Testkit](framework/docs/content/testkit.md).

- **On SQLite, `gofastr migrate generate` no longer writes a rebuild that
  empties or unlinks a child table it has no record of.** A table that a new
  entity points at, created in the same migration, was treated as empty. If it
  already existed with rows (made by an earlier boot or by hand), rebuilding
  its parent deleted those rows under `ON DELETE CASCADE` or cleared their keys
  under `SET NULL`. The migration now stops before the rebuild when the child
  holds rows, and names the table. It also stops when a table the
  migrations did not make, one written by hand, by a battery or for an
  `Unmanaged` entity, holds such a key. If
  you ran a v0.103.0 migration that rebuilt a parent table, check
  its child tables against a backup. See
  [Migrations](framework/docs/content/migrations.md).

- **A SQLite table rebuild keeps an index you made by hand.** `ApplySchemaDiff`
  dropped it with the old table, a unique one included, and said nothing. An
  index over an expression or with a `WHERE` that no longer fits the rebuilt
  table is left out with a warning.

- **`battery/localfirst` refuses an entity whose table name has a schema**
  (`main.memos`) at registration, whether or not it is in `Entities`. The server used to start, and the browser
  copy then failed on its first boot with "The app stopped".

- **Web Bot Auth no longer verifies against lapsed keys while its resolver is
  busy.** When a directory's cache time had run out and every fetch slot was
  taken, the old keys still verified the request, so slow origins filling the
  slots could keep a removed key working. That signature is now unverified and
  retryable (`503` with `Retry-After: 1` in Require mode, unless another
  signature on the request verifies or is invalid). The same holds when the
  caller leaves before a slot frees up. A refetch that ran and failed still
  keeps the held keys.

- **One busy moment no longer makes Web Bot Auth refuse an agent's rotated key
  for five minutes.** A key lookup that found the resolver busy was remembered
  as a failed one.

- **A form with a leave guard notices an added or removed tag.** `ui.TagInput`
  now counts as changed when a tag is added or removed with ×, so leaving the
  page asks first and the tag is not lost.

- **`ui.RecordSummary` and `ui.ListDetail` fill the row in a `Stack` with
  `AlignStart` or in a `Cluster`.** The record summary shrank to a strip there
  and the list-detail to zero width. `ui.CommentThread`, `ui.Waterfall`,
  `ui.FilterRows` and `ui.FilterToolbar` had the same fault and fill the row
  too.

- **`LineChart.Reference` is drawn when it lies above or below the data.** The
  chart's range now takes the reference value in.

- **A kept trace has the steps that finished under a span still open when the
  request ended**, their SQL and their error with them. After a request
  timeout the trace held the request's span alone, and its error was the bare
  "Gateway Timeout". Requests that continue one trace each keep their own
  steps.

- **A generated app no longer seeds a table again when `read_scope`, a soft
  delete or an owner field hides its rows.** A later start added the seed rows
  a second time, or stopped on a unique column.

- **`gofastr validate` refuses two seed references the app would fail on:** one
  to a row the target's `read_scope` hides, and one that names a generated
  `id`, which the app replaces.

- **`gofastr verify` counts a guard added with `Use`** for the routes and groups
  under it, so `GOFASTR1902` no longer reports them. A `Use` written after a
  route counts only when no `return` lies between the two.

- **Contributors: the merge gate checks T3 Code's `pull_request_merge` tool**,
  and the CI package shard script fails when its partition step fails or drops
  a package.

- **`gofastr pack` and `--add` stop on any entity setting they cannot read**
  instead of leaving it out. `MultiTenant`, `TenantField`, `SoftDelete`,
  `OwnerField` or `CrossOwnerRead` held in a constant or variable came back
  unset, so an app generated from that spec showed every tenant's or owner's
  rows. `Hidden`, state move permissions and every other setting had the same
  gap. The error names the entity, the setting, and the file, line and column:
  write the value inline. Entity files from before settings were grouped
  (`OwnerField` directly on `EntityConfig`) are refused too. If you packed an
  app that holds settings in constants, check that spec against the app. See
  [`gofastr pack`](framework/docs/content/cli.md).

- **`gofastr pack` stops on a screen role or other access limit it cannot
  read.** `authPolicy("/login", bossRole)` packed without the role, and a screen
  with any other policy, such as `WithPolicy(membersOnly)`, packed as public. A
  nav item's `Roles` and the admin's `AdminRole` in a constant came back unset.
  Pack also stops on `Authorize`, `Entities`, `InviteOnly` and `DefaultRoles`,
  which the app spec cannot hold, and on `WithPublicOpenAPI()` under an `if`. The
  error gives the file, line and column. If you packed an app that uses any of
  these, check that spec against the app. See
  [`gofastr pack`](framework/docs/content/cli.md).

- **A Mac desktop app with updates turned on no longer opens ten seconds
  late.** With `Config.Update` set, the window waited out a ten-second timeout
  on every launch, and the version an update replaced stayed beside the app as
  `<Name>.app.old`. The window now opens at once and the next launch removes
  that copy. Rebuild your app to get this.

- **A click pressed while a page was still animating in is no longer lost.** With
  view transitions on, pressing the mouse during the animation and letting go
  after it did nothing. The click now reaches what is under the pointer.

- **Discard after Back always leaves the page.** If the reader answered the
  unsaved-changes dialog before the browser had put the page back, usually on a
  slow device, Discard dropped the edits but stayed where it was.

- **A refused reorder no longer leaves a wrong order on screen.** If a
  `SortableList` save failed, or a conflict refreshed the rows, while the
  keyboard held another row, the list went back to the refused order. It now
  shows the order the server has. After a failed save you still hold the row.

- **`ShowFolder` works on an `.app` on macOS.** It answered `internal`
  instead of opening the folder in Finder.

- **Seven component fixes from manual testing** (#1217):
  - `ui.DetailList` wraps long values such as URLs instead of running past its box.
  - `ui.Tag` keeps one height on touch screens, dismissible or not. The × still takes
    a 44px tap, and that area no longer changes the chip's size.
  - `ui.Gauge` keeps its reading clear of the arc. A reading too long to fit goes
    below the dial.
  - `ui.Lightbox` has a close button, and a click anywhere beside the image, caption
    or toolbar closes it. The caption is white, so it reads on the backdrop in light
    mode; `--ui-lightbox-caption-fg` changes it.
  - `ui.Gallery` overlay captions let a click on the empty part of the bar open the
    image. The words stay selectable.
  - `ui.CommentThread` keeps its indent and thread line visible on phones.
  - `ui.DrawerBar` puts its close button after its other controls, before `Actions`.

  `headless.Gallery` now wraps each caption's text in a `<span>`, and
  `headless.LightboxViewerProps` gains `Close` and `CloseIcon`.

- **Component fixes from a second round of manual testing** (#1200):
  - `ui.TagInput` splits typed and pasted commas into tags, on phone keyboards too.
  - `ui.FileUpload` and `ui.FileDropzone` refuse a file outside `Accept`, picked or
    dropped. If you list only MIME types, add the extensions (`.csv,text/csv`):
    Windows can report a CSV as a spreadsheet. A file the browser cannot name a
    type for passes a MIME type, so the server must still check files.
    The message is a new phrase, `ui.fileUpload.wrongType`: add it to your own
    translations.
  - Choosing another file clears the error the server left on the field. The message
    about a refused file now stays on a form the server has refused before.
  - Going back to a page left in fullscreen shows it closed and lets it scroll.
    `ui.Workbench` scrolls by touch in fullscreen, and a `ui.PaneHost` drawer no
    longer covers the exit button.
  - `ui.BackToTop` keeps working after Back and Forward.
  - `ui.Resizable` marks only the preset you chose when several hit the same limit.
  - The Selection and DataTable guides use `ui.ButtonSecondary` in the floating bar.
    Do the same in yours: a primary button there can have the bar's own colour.
  - `ui.TabNav` no longer shows a stray scrollbar.

- **A generated app's tests no longer fail when another program takes their
  port.** The server in `e2e_test.go` and `axe_test.go` now picks its own. Your
  copies are yours to keep: `gofastr generate app gofastr.yml --force` rewrites
  them along with the rest of the scaffold, so commit first.

- **`gofastr verify` gives advice that compiles, and misses less.** Its rule
  texts named functions that do not exist, such as `auth.BFF` and `ui.Toast`.
  An app that wires auth with `auth.WithBFFPosture` is no longer told that auth
  is not wired. `GOFASTR2002` now recognises the svix SDK and the `/v2` and later
  versions of the modules it knows. Importing `battery/email` turns off only
  the HTML page check (`GOFASTR2007`) in that file, so a file that also handles
  sessions or uploads by hand can report new findings.

- **A metric band of five or six items on a phone has no border on its outer
  edge.**

- **Two copies of one inbound webhook that arrive together run once, not twice.**
  This needs a `Queue`, a `DedupeKeyFunc` and `SQLInboundStore` or
  `MemoryInboundStore`. A delivery for which `DedupeKeyFunc` returns an empty
  key is not checked for copies. A second delivery that arrives while the first is still
  being queued now gets a 503 with `Retry-After`, and so does a first delivery
  whose dedupe claim could not be committed. Senders that retry on 5xx need no
  change. A custom `InboundStore` works as before, so two copies that arrive
  together can still both run. Older replicas do not know these claims, so
  replace them all in one deploy. Before a downgrade, pause the sender, let open
  requests finish, and let the newer workers empty the inbound queue. After one,
  do not replay inbound jobs that failed on the newer version. The older version
  can run a delivery that a retry already replaced.

- **A Postgres queue in a named schema keeps its scheduler tables on upgrade.**
  Long `schema.table` names were cut differently before. Existing schedules,
  occurrences, leases and indexes stay under the names they have. A new install
  uses the new names, so rolling it back to an older release starts that
  release's scheduler on empty tables.

- On macOS, a click on the Dock icon shows a desktop app's hidden main window or restores a
  minimised one. It did nothing while the window was hidden, which is where
  `Tray.CloseHidesWindow` puts it.

- On macOS, a desktop app's first notification waits up to ten minutes while the person
  answers the system's permission question. It was lost after ten seconds. Cancel the context
  you pass to `Notify` to stop waiting sooner.

- On macOS, commands that make the same lock file at the same moment no longer fail with "no
  such file or directory". It affected restart requests to `gofastr dev`, writers of
  `gofastr.settings.yml`, the screen generator and the semantic index.

- **A save that comes back to its own page no longer jumps to the top.** A
  `data-cui-spa` form (`ui.Form` with `SPA: true`) whose redirect names the
  page it is on, under any query, leaves the reader where they were. A
  redirect to another page still starts at its top. Nothing to change. See
  [Server redirects](framework/docs/content/runtime-contract.md#server-redirects-after-intercept).

- A nav link with `data-cui-match-prefix="true"` now stays current on the pages under
  its href, the same as with an empty value. The runtime read `true` as the path to
  match, so a Blog link lit up on `/blog` but on no post under it.

- An agent that calls the harness over MCP with `wait: "turn"` gets the answer that
  follows a failed tool call. The call used to end at the first error while the turn
  went on. A turn that fails, is cancelled or loses its session now answers with an
  error and the reason; it could come back as a finished answer with half the text.

- A `ui.Themed` section inside `ui.ColorScheme(ui.SchemeLight, ...)` paints its light
  colours on a dark page. It took the dark ones from any dark ancestor, even with a
  light one nearer. The rule uses CSS `@scope`; a browser without it paints as before.

- `@media (--dark)` rules in an owned style (`*.style.css`) stop at a
  `ui.ColorScheme(ui.SchemeLight, ...)` section on a dark page. They applied inside it.
  The app's style now also applies them in a dark section on a light page, as a layout's,
  screen's or component's style did for owners inside one. For a dark section within an
  owner's own markup, see "Dark mode" in [Theming](framework/docs/content/theming.md).

- `gofastr validate` refuses a string or text field whose `pattern` is not a Go regular
  expression, such as one with a look-ahead, and names the field. The app used to start
  and then refuse every value of that field.

- A sub-agent in the harness follows the `system` instructions that the calling model
  gives it. OpenRouter and ZAI models were never sent them.

- An answer that a model cuts off at its token limit ends its turn in the harness as
  `length`. It was logged and shown as `complete`.

- `gofastr harness --prompt` prints all of a long answer when something reads its output
  slowly, such as a pager. Parts were missing with exit code 0, or the command never
  ended.

- A page with an HTML comment written `<!-->` or `<!--->`, or one that ends in `--!>`,
  loads the stylesheets of all its components. Next to a `<template>`, such a comment
  could leave some out.

- An app that imports `framework/experimental/webmcp` from a published version now
  compiles. The published module left out the package's polyfill file.

- `gofastr remount` and `gofastr unmount` stop and name the file when a Go file that
  imports the package does not parse. Remount used to delete the copy such a file still
  imported.

- `gofastr audit a11y --url` lists a page that answers a 4xx or 5xx as unreachable and
  exits 1. It used to scan the error page and report it as clean.

- `gofastr verify --fix` changes a cookie's `HttpOnly: false` or `Secure: false` to true
  in place. It used to write the field a second time, which does not compile, and
  reported success. It now runs `go vet` again after a fix, and exits 1 and names the
  files when that fails.

- An app with a many-to-many relation to an `Unmanaged` entity starts a second time
  when that entity's table is named with its schema, or is longer than 63 bytes on
  Postgres. `DiffSchema` no longer offers to drop and add foreign keys to such tables,
  or to a table that two entities name in two ways, with and without its schema.

- `gofastr generate screen --from-a11y` gives two tables with similar captions, such as
  `Users` and `Users!`, different ids, and two options with one label different values.

- Kiln names what to change, with a hint, in the cases that still answered "internal
  error": an index named like a table, a many-to-many relation with a wrong target or
  table, text ids under an `int` id, and a file field whose name storage cannot hold.
  It also refuses a relation without an entity, an index without columns and a
  `pattern` that is no regular expression; it took these without a word.

- The `log_filter` tool says when it skipped a line over 1 MiB in the log file. A request
  whose record was that long looked as if it had never been logged.

- Kiln: an edit that is refused because of the rows leaves nothing behind in the
  preview. The join table of a new relation, or the columns of an entity moving
  into another table, stayed there until the next reload.

- The refusal of a rename hint whose old name is in use again says that you can
  remove the hint once the rename has run.

- `gofastr validate` refuses a button link such as `/ /host`. The page that drew
  it panicked. `ui.CheckLinkButtonHref` gives the reason a link is refused.

- `gofastr validate` judges demo data as the app stores it. It refuses a whole
  number in quotes below `min`, `..` in an image address and `"1.0"` beside `1`
  in a unique decimal column. The first start on an empty database stopped at
  each of these.

- `kiln freeze --diff` lists every kind of edit. It called the world empty when
  only the navigation, the theme or the middleware had changed. It also names
  the JSON names the app really serves (camelCase) and prints no control codes
  from the journal.

- `kiln serve`, `mcp`, `acp` and `freeze` stop with exit code 2 at an argument
  they do not know. `kiln freeze myapp` wrote to `build/` without a word, and
  flags after such an argument were not read.

- Kiln says what is wrong with an entity or a field it refuses, such as an enum
  without values, a relation without a target or a `search_fields` entry that
  names no field. It answered only "internal error" before.

- An app logs a warning at its start for each foreign key you declared that the
  database lacks, or holds with another target or `OnDelete`. A start adds none
  to a table that is already there, and nothing said so.

- `list -o table` of a generated CLI no longer ends the last page of a
  `--cursor` list with "page 0/0, 0 total". With `--fields`, the table draws
  only the columns the server answered with, `created_at` included, and no
  blank ones.

- `kiln freeze` writes `driver: postgres` for a database address in the form
  `host=... dbname=...`. The generated app opened a SQLite file instead, or
  `gofastr generate app` refused the spec that freeze had just written.

- `gofastr validate` and `gofastr generate` warn about an endpoint whose handler
  file has a name that Go builds on one system only, such as
  `entities/refund_windows.go`. The app then failed to build elsewhere with
  "undefined" for a handler that was there.

- A program that ends well and leaves another one running no longer counts as
  failed when it is a CLI plugin asked for its manifest, a command extension of
  the code generator, a tool the service battery runs, or the generate step of
  `kiln freeze`.

- `gofastr migrate` says so when `DATABASE_URL` or `--db-url` holds a Postgres
  URL with quotes or spaces around it. It took the address for a SQLite file and
  answered "unable to open database file".

- `gofastr validate` names the columns of a unique index that leaves out the
  entity's owner when the index has no name. It said `field "" is unique`.

- `kiln serve`, `kiln mcp` and `kiln acp` refuse an `--addr` that is not
  `host:port` with exit code 2. With `--addr 8765`, `kiln mcp` ran without its
  HTTP server and panel, and an empty address listened on a random port of every
  network interface.

- Kiln's chat no longer ends a turn with "-2 tools" when the agent reset the
  session during it. The line counts the tools of that turn only.

- `gofastr validate` refuses demo data whose relation names a row that is not
  there, such as `plan_id: "@plans.name=Taem"`, and says which row, field and
  value. It used to pass, and the generated app then stopped at its first start
  with a foreign key error. The docs now describe how a
  [seed row names another row](framework/docs/content/app-spec.md#seed-data-seed).

- A CLI made with `gofastr generate cli --from-openapi` can
  [download a file of any size](framework/docs/content/app-cli.md). It stopped
  with an error at 1 MiB. The OpenAPI document must declare the answer's media
  type, such as `text/csv`. Generate your CLI again to get this.

- A generated `client.js` no longer calls another address for an id of `".."`,
  `"."` or `""`. Deleting the member `".."` of an org sent
  `DELETE /orgs/a/`. Such a call now
  [throws a `TypeError`](framework/docs/content/sdk.md#common-mistakes) and
  nothing is sent. Generate your SDK again to get this.

- A CLI made with `gofastr generate cli --from-openapi` no longer sends your
  token to the address of a webhook. On an operation whose body has a `url`
  field, `--url https://example.com/hook` was taken as the server, and the call
  went there. It is now refused, as is a call without a required body field that
  has no flag of its own; the
  [command's help](framework/docs/content/app-cli.md) lists those fields.
  Generate your CLI again to get this.

- A generated app on SQLite finds the right rows when it compares a `date`
  field with a `time.Time`. `Eq` and `Gte` missed the rows of that day and `Lt`
  returned them. Generate the app again: a date field's typed column is now made
  with [`framework.NewDateColumn`](framework/docs/content/entity-declarations.md),
  which compares by day. On Postgres too, a time now stands for the day its own
  clock shows, not the day in UTC.

- When a page or the app settings changed under an edit, Kiln tells the agent to
  call `world_get` with the page's path. It named a URL that an agent on
  `kiln mcp --no-http` does not have.

- `kiln freeze` carries a callout's text, a card's title and description and a
  hero's buttons into the app, whichever name the page used for them. It dropped
  them without a word. It now prints a warning for each part of a block that
  `gofastr.yml` cannot hold, such as a
  [card's link](framework/docs/content/kiln.md#graduating-to-owned-go).

- On Postgres, a migration that changes a table's key while another table
  renames columns in a chain (`b` to `c` and `d` to `b`) keeps the foreign key on
  the right column. It landed on `c` without an error.

- A column that is both a `schema.Relation` field and an `entity.BelongsTo` gets
  one index statement in a generated migration instead of two, and `DiffSchema`
  can rename it: SQLite refused with "index already exists", and on Postgres the
  change could not be undone.

- A generated app adds an entity's demo data in one step. When a row failed on
  the first start, the rows before it stayed, and every later start saw a table
  with data and left out the rest.

- `kiln serve` exits with an error when its port is taken. It said "Kiln runtime
  ready" with no server behind it, and an `--agent` could end up editing the app
  of the Kiln that held the port. `kiln mcp` and `kiln acp` still work over
  stdio then, say that the HTTP server and the panel are off, and
  [start no agent](framework/docs/content/kiln.md).

- `gofastr validate` and `gofastr generate` warn when a screen's name makes Go
  leave its file out of the app, as with `smoke_test`. Its page answers 404.

- An entity whose name ends in an operating system, a CPU type or `test`, such
  as `user_windows`, is now part of the generated app. Go left its file out, so
  there was no table and no route, without a message. In an app that still has
  the old file, `gofastr generate --add` asks you to
  [rename it](framework/docs/content/app-spec.md#additive-generation---add).

- Two Kilns can no longer write one journal, which could leave a file neither
  could open. The second is refused and told to use its own `--journal`.

- The e2e test of a generated app no longer fails when the app's name holds an
  ampersand, an apostrophe or a quote.

- `gofastr validate` refuses a field whose `min` and `max` no value fits, such
  as a negative `max` on a string. The app used to start and then refuse every
  value sent for that field.

- A `null` in a decimal column of a seed row no longer stops a generated app
  from starting.

- A database address that cannot be read, for example because of a `#` in its
  password, no longer puts the password in the error that `gofastr migrate` or
  a starting app prints or logs. The message says what to change in the
  address.

- `gofastr validate` refuses seed rows that belong to a user (`owner_field`)
  when the app creates no admin to own them, and names the missing settings.
  Before, such an app stopped at every start.

- `gofastr validate` refuses seed rows the app's first start would refuse,
  naming the entity, row and field: a required field left out, a unique value
  used twice, a date or decimal that is none. A seed's `count:` now makes
  values that fit the field's `min`, `max` and `unique`.

- A command that worked is no longer reported as failed when it leaves a
  program running, such as a dev server started with `&`: in the harness
  Bash tool and hooks, in CLI plugins and in Kiln's agent turns. A command
  that ended in time is also no longer called timed out because of that
  program.

- Kiln says which field is wrong when its type does not exist or its name
  cannot be a column, and what is allowed, instead of "internal error". New:
  `entity.FieldTypeNames()` lists the field types a declaration takes.

- Kiln tells its agent where to read the ids of page elements, and no longer
  says that `undo` and `reset_session` need an approved plan.

- Kiln answers a field or entity name that already exists in another case
  with a conflict that names it, instead of "internal error".

- A coding tool connected to Kiln over ACP gets tool results as JSON. Before,
  what `world_get` returned held Go memory addresses.

- `gofastr.yml` refuses a number written in quotes or in words, for `min`,
  `max`, `max_list_limit`, `limit` and `level`, and names the line. Before,
  it was read as 0, so `max: "200"` made an app that refused every value.

- A Kiln page with a card, callout or link button the design system refuses
  now shows its other blocks. Before, one such block made the whole page
  answer 500, although `add_page` had said ok.

- `primitives stop` no longer leaves things behind. In a module with a single
  program, its build wrote that program into the folder as a new file. And
  when its tests ran past five minutes, the test programs kept running for up
  to ten more, with their temporary files left on disk.

- Two views with the same name, in any letter case, but different definitions
  now stop the start of the app and `gofastr migrate generate` with an error
  that names them. Before, one of the two was silently left out. The same view
  declared twice is still created once.

- A view whose `DependsOn` names another view with the default schema
  (`public.v`, or `main.v` on SQLite) is now created after that view and
  dropped before it. Before, the app could fail to start on Postgres.

- The Kiln preview's database now follows every entity edit at once and keeps
  the rows: deleting an entity, removing a relation, renaming a table, and
  changing a field's type, default or the case of its name. Before, it stayed
  wrong until a restart, and creating a record could answer 500. An edit the
  rows do not allow now says which column to change. **BREAKING** if you call
  `kiln/db.DropTable` yourself: it is gone, use `db.Converge`.

- Kiln keeps a field's seed values when `update_entity` renames it only by
  case, such as `title` to `Title`. Before, the next restart lost them.

- A `gofastr.yml` with a `postgres://` `app.db.url` and no `app.db.driver` now
  generates a Postgres app. Before, the app opened the URL as a SQLite file
  while `gofastr migrate generate` wrote Postgres SQL. An address written as
  `host=... dbname=...` with no driver is now refused.

- An app whose many-to-many link column has a name over 63 bytes now starts
  again on Postgres. Before, the first start created the tables and every
  later one was refused, because Postgres had cut the name.

- On Postgres, a primary key can now change between text and a number while
  other tables reference it, both in files from `gofastr migrate generate` and
  in `DiffSchema`. Before, the whole migration failed with a foreign key
  error.

- An index you change under the same name, by making it unique or moving it to
  other columns, is now replaced by `DiffSchema`. When the new index lets rows
  repeat that the old one refused, that needs `AllowDestructive`. Before, boot and
  `DiffSchema` both left the old index in place without a message, so the
  table went on taking rows the new index should refuse. Boot still drops
  nothing, and now logs a warning for each unique index you declared that the
  database does not enforce.

- `gofastr migrate` refuses a `host=... dbname=...` database address when no
  driver is named, instead of creating a SQLite file of that name and
  reporting success. Write it as `postgres://...` or add `--driver=postgres`;
  an app spec with such an `app.db.url` needs `app.db.driver`.

- A view's `DependsOn` now matches the other view's name in any case, so on
  Postgres boot and generated migrations create the two in the right order.

- Renaming a column with `DiffSchema` now renames the indexes named after it
  too, so a new column that takes the old name gets its own index. Before, a
  unique one was left out without a message and duplicates got in.

- On Postgres, a generated migration that changes a table's primary key, or
  drops a unique index on it, no longer fails with "other objects depend on
  it" or leaves the old foreign key behind when a table that stays references
  it.

- Two tables that use the same index name in one schema are now refused when
  only one of them names the schema, as with `main.orders` and `invoices` on
  SQLite. Before, the second table's index was left out without a message, so
  a unique one let duplicates in.

- **Renaming a `Unique` column in a generated migration renames its index too.**
  The index kept the old column's name, so a new `Unique` column given that
  name got none and accepted duplicates, and clearing `Unique` on the renamed
  column could do nothing on Postgres. A database that already renamed such a
  column keeps the old index name: check it before you reuse the old column
  name.

- **`migrate generate` handles a rename hint whose old name is in use again.**
  A hint in `Renames` stays in the code after its rename has run. When a new
  column took the old name, every later file repeated the rename and failed to
  apply; the hint now does nothing once both columns exist. Renaming a column
  and declaring a new one under its old name in the same step used to leave
  the new column out for good. That is now refused, with the columns named,
  and so are a swap, a merge and a chain the renames cannot run in order.

- **On Postgres, a generated migration can drop a table and change the key of
  a table it referenced.** The old key could not go while the dropped table's
  foreign key still depended on it. The same holds for a unique index whose
  name moves to another table in that file.

- **A generated migration can change a trigger or function together with a
  column it reads.** Rolling back a rename failed, because the old body came
  back before the column had its old name, and dropping a column failed while
  the old trigger still read it.

- **The admin's Related tab shows no "Couldn't load this section" box for an
  entity that points at the record only through a `Hidden` or `NoQuery`
  column.** An entity that also holds a visible key is listed by that one:
  `ForeignKeyTo` returns a hidden key only when there is no other.

- **Rolling back a generated migration that dropped a table and renamed its
  parent's key works on Postgres.** The rollback created the dropped table
  again before the key had its old name back, so it failed and changed
  nothing.

- **`gofastr migrate generate` keeps an index whose name moves to another
  table.** The generated file created it while the old table still held the
  name, which was skipped without an error, so the new table could end up with
  no index, a unique one included.

- **A record's Related tab lists only entities that hold a key to it.** With
  `HasMany` and `BelongsTo` declared on both sides, the admin gave each child
  record a section that could not load, and opened the parent's New form over
  it. `entity.ForeignKeyTo` answers which columns an entity holds for another.

- **A chart grouped by a relation shows names, not ids.** The label is the
  related record's title, or its id when the caller cannot read that record.
  A number keeps its minus sign, and a date or yes/no value reads as it does
  in the list.

- **A decimal input follows its column's scale.** Every one stepped by
  0.0001, so the browser refused fine values a `NUMERIC(20,8)` column holds
  and took ones a `NUMERIC(10,2)` column refuses. Lists round to that scale
  too, so `NUMERIC(30,18)` shows all its digits.

- **Duplicating a record with an image leaves out the image's previews.** The
  copy got the original's variants, blurhash and placeholder without its
  image, so saving it answered 400. `crud.DerivedColumns` names those columns.

- **Duplicating a record asks for its uploaded image or file again.** The
  form showed the original's, but saving the copy answered 400, or stored it
  without the file when the field was optional.

- **Duplicating a record keeps its empty text fields empty.** The copy's form
  filled them with the field's default, so saving it stored a value the
  original never had.

- **A bulk action works on more than 1,000 selected records.** It answered
  500, and a list page of more than 1,000 rows showed none of its related
  records' names. Both read every id in one query, past the list limit.

- **A list filter with more than ten terms survives Apply.** The query box
  drew a row for every term but read back only ten, so pressing Apply
  without a change dropped the rest and the excluded rows came back.

- **The record drawer steps in the order its list shows.** With
  `ColumnsMenu`, a list ignores a sort on a column the reader hid, but the
  drawer's previous and next kept using it.

- **The Replace form of a masked Decimal or Float field takes fractions.**
  The record screen drew the input without a step, so the browser accepted
  whole numbers only and refused `12.50`.

## [0.103.0] - 2026-12-24

### Added

- **Experimental: hooks, pages, routes and jobs that list what they may
  touch.** With `framework/experimental/needs`, a function's second parameter
  names the queries it runs, the columns it writes, the jobs it queues and the
  messages it sends, and the compiler refuses anything else. The app does not
  start when the list breaks a rule, such as a route that writes past its
  caller or a job that sends mail inside a transaction. `Sites` and the
  `app_needs` MCP tool list what each function can reach and what that sets
  off; the tool needs `WithMCPIntrospection`. No existing API changes. See
  [Handlers that list what they need](framework/docs/content/needs.md).

- **`core/hostenv` reads `GOFASTR_SECRET`, `GOFASTR_SETUP` and
  `GOFASTR_WASM_HOST`.** The framework and the batteries that need these
  settings now call it, so they always agree on what a value means. What each
  value does has not changed. See
  [Core packages](framework/docs/content/core-packages.md).

- **`gofastr devtools` writes a browser extension for GoFastr apps.** It adds
  a GoFastr tab to DevTools in Chrome, Edge and other Chromium browsers, with
  the page's islands, polls, signals, requests, events and server pushes.
  Under `gofastr dev` it also follows the server's log and shows the page's
  Go type and source file and the app's pages. It reads only the tab whose
  DevTools are open. The access log of `battery/log` leaves out the panel's
  reads of the log under `gofastr dev`. Each release carries the extension as
  `gofastr-devtools.zip`, and `gofastr devtools --zip=<file>` makes one.
  See [Browser DevTools panel](framework/docs/content/devtools.md).

- **A desktop app can show a file in Finder, Explorer or the Linux file
  manager.** `d.Shell().FileManager()` has `Reveal(ctx, path)`, which
  selects the file in its folder, and `ShowFolder(ctx, path)`. A page calls
  `fs.reveal` and `fs.showFolder` on paths the user picked. **BREAKING** if
  you wrote your own `desktop.Shell`: add `FileManager()`. Not tested on a
  real Mac ([#1209](https://github.com/DonaldMurillo/gofastr/issues/1209))
  or Windows computer ([#1210](https://github.com/DonaldMurillo/gofastr/issues/1210))
  yet. See
  [Desktop apps](framework/docs/content/desktop.md#showing-a-file-in-finder-explorer-or-the-linux-file-manager).

- **A desktop app can ship files and helper programs.** `gofastr desktop
  build --resources=<dir>` packages the folder, and `desktop.ResourceDir()`
  finds it at run time. Helpers are signed with the app, and updates,
  install and uninstall account for every file. On Windows and Linux, an app
  already released cannot update to its first build with the folder: release
  one version built with this GoFastr and no `--resources` first. Not tested
  on a real Mac ([#1209](https://github.com/DonaldMurillo/gofastr/issues/1209))
  or Windows computer ([#1210](https://github.com/DonaldMurillo/gofastr/issues/1210))
  yet. See
  [Shipping files and helper programs](framework/docs/content/desktop.md#shipping-files-and-helper-programs-with-the-app).

- **People can install a Linux desktop app without a terminal.** `gofastr
  desktop build --format=deb --maintainer="Name <email>"` writes a package
  that Debian, Ubuntu and systems built on them open in their software
  installer. An app installed this way does not update itself. On macOS,
  `--zip` now writes `<Name>.zip` without notarizing; that is not tested on
  a real Mac yet ([#1209](https://github.com/DonaldMurillo/gofastr/issues/1209)).
  See
  [Files a person can install](framework/docs/content/desktop.md#files-a-person-can-install-without-a-terminal).

- **`gofastr dev` swaps edits into open tabs.** After a rebuild, a tab
  changes only the HTML and CSS that differ. Typed text, focus, scroll and
  open dialogs stay. A changed script or route, an edit to a part the page
  has changed since it loaded, or any other change the tab cannot apply
  safely is still a full reload, and the browser console says why. A
  build error now shows in a panel over the page instead of replacing it.
  In dev the tab requests each page and its files again after it loads, so
  a screen's `Load` runs two or three times per visit. Set
  `GOFASTR_DEV_SWAP=0` for a full reload every time. See
  [Dev livereload](framework/docs/content/dev-livereload.md#hot-swap).

- **`gofastr dev` shows a coding agent what the terminal shows, by
  default.** The MCP tool `dev_status` reports the build state, compiler
  error or crash. `dev_output` returns recent build and app output, panics
  included. `gofastr dev mcp`, which new apps except barebones list in
  `.mcp.json`, keeps Claude Code connected while the app is down. In any
  other app, add [that entry](framework/docs/content/dev-livereload.md#dev-loop-and-agents).
  Turn it off with `gofastr dev --no-mcp` or `GOFASTR_DEV_MCP=0`. With it
  on, the app's stdout and stderr are pipes, and recent output is kept in
  `.gofastr/dev/`, ignored by Git.

- **A coding agent can use the app `gofastr dev` runs.** `gofastr dev mcp`
  gives it a headless browser (`browser_open`, `browser_act`,
  `browser_screenshot`, `browser_page`, `browser_eval`, `browser_audit`),
  requests with their SQL, panic and output (`dev_request`, `dev_requests`),
  the database read-only (`dev_db_schema`, `dev_db_query`), the app's
  accounts to act as (`dev_users`, `dev_user_create`), cron jobs
  (`dev_cron`), a restart (`dev_restart`), and the code behind a URL
  (`app_find_route`, `app_pages`, `app_entities`). To see SQL in an app you
  already have, open its database with `tracing.OpenDB`. Do not point the
  dev app at a database that a deployed app uses. See
  [the tools, who can call them and what to know first](framework/docs/content/dev-livereload.md#dev-loop-and-agents).

- **Add your own tools to `gofastr dev mcp`.** `app.AddDevTool` gives the
  agent a tool for a step your project repeats, or replaces one of GoFastr's.
  It does nothing outside `gofastr dev`. See
  [Add your own tools](framework/docs/content/dev-livereload.md#add-your-own-tools).

- `print.Config.Refuse` answers a refused or missing print document with the
  app's own page. `Battery.File` renders a document as one HTML page that opens
  without the app, for a download or a mail.

- New in the packages under those tools: `tracing.WithStatements`,
  `middleware.Observe`, `Router.Match`, `cron.Scheduler.Jobs` and `RunJob`,
  `App.SetDevPeople` and `App.DevPeople`.

- `ui.SearchInputConfig.SubmitLabel` adds a submit button beside the field, and
  `Autofocus` puts the cursor in an empty one when its page opens, after a
  client navigation too. `ui.OneTimeCodeConfig.Autofocus` does the same for a code.
- A refusal that names no field scrolls into view as the form's last line. It
  used to be a toast over the button the reader had to press again. An element
  marked `data-cui-clear-on-refusal` (a "Saved" notice) goes when a form is refused.
- `data-cui-live-say` in a live region speaks its words to a screen reader when
  a swap changes them, and `data-cui-live-held` shows words of yours, taken from
  the new content, while an edit keeps that content waiting ([live data](framework/docs/content/live-data.md)).
- `data-cui-live-lost` on a hidden element shows it while the viewer may follow
  none of the page's live channels, so a page left open after signing out can
  say why it is empty ([live data](framework/docs/content/live-data.md)).
- `ui.FileUpload` and `ui.FileDropzone` refuse a file over `MaxSizeMB` as it is
  chosen, beside the picker, and gain a button that takes the chosen files
  back. `headless.FileUploadProps` has `MaxMB` and `Clearable`.
- `--size-widget-bottom` sets how far the toasts and other bottom-corner
  widgets sit from the edge, to clear a bar fixed to the bottom.
- `core-ui/browserzone` tells a page the browser's time zone:
  `browserzone.Detect(zone)` marks a page that shows times and
  `browserzone.From(ctx)` reads the zone on the next render
  ([runtime contract](framework/docs/content/runtime-contract.md)).
- `auth.EmailCodePlugin.SentTo` is the address the browser asked a code for,
  for the page that takes it ([auth](framework/docs/content/auth.md)).
- `auth.EmailCodeConfig.OnFailureURL` names the page that holds the code
  form, so a wrong code returns there with its reason
  ([auth](framework/docs/content/auth.md)).
- `ui.FormConfig.SubmitVariant` gives a form that is not the page's main
  action a quieter submit button.
- `ui.MarkdownConfig.TopLevel` sets the level a `#` heading renders at, so
  a text inside a page does not add a second h1.
- `interactive.Confirm.Cancel` (`data-cui-confirm-cancel`) labels the button
  that declines a confirm dialog, and `ui.FormConfig.LeaveGuardCancel` the
  one that keeps the reader on a form with unsaved edits.
- `interactive.Confirm.If` (`data-cui-confirm-if`) asks a confirm question only
  while a field its selector matches holds words
  ([runtime contract](framework/docs/content/runtime-contract.md)).
- The open tabs of one viewer share one event stream over a `BroadcastChannel`,
  so many tabs no longer use up the browser's connections. A live channel's
  `Join` must decide from the user, the tenant and the sign-in session alone,
  since its answer now holds for every tab that shares; code that signs a user in
  itself names the session with `handler.SetCredential` to take part
  ([live data](framework/docs/content/live-data.md)).
- `auth.MagicLinkConfig.OnFailureURL` sends a used or expired magic link to a
  page of the app, with the reason in `?error=`, instead of answering JSON
  ([auth](framework/docs/content/auth.md)).
- `auth.AuthConfig.InviteOnly` stops every sign-in flow from creating
  accounts. Register is not mounted, and mailed sign-ins answer a stranger
  and a member alike. `MagicLinkPlugin.CreateLink` mints a sign-in link for
  your own invitation mail, with its own lifetime and landing page. An
  emailed-code form now honours `next`, and keeps it after a wrong code.
  See [Invite-only apps](framework/docs/content/auth.md#invite-only-apps).
- `auth.EntityUserStore.CreateUserNoPasswordTx` creates an account in the
  caller's transaction, so it commits with the app's own row for the person.
  It, `CreateUserNoPassword` and `ChangeEmailTx` store the canonical form of
  the address and refuse an empty one.
- `auth.EntityUserStore.DeleteUserTx` ends an account in the caller's
  transaction and leaves the audit log as it is.
- `auth.EntityUserStore.ChangeEmailTx` moves an account to another proven
  address in the caller's transaction and keeps its id and sessions.
- `auth.AuthManager.WithdrawMailedSignIns` ends the codes, sign-in links and
  password-reset links already mailed to an account's address, for after an account is deleted or its address changes.
- `queue.DBQueue.EnqueueTx` inserts a job in the caller's transaction, so the
  job commits or rolls back with the write it is about. See
  [Enqueue with a write](framework/docs/content/queue.md#enqueue-with-a-write).
- `axetest.NewBrowserContextWith` starts the audit browser with chromedp
  allocator options of your own.
- Experimental and not supported yet: `gofastr build --target=browser` writes
  static files that run the whole app, its server and SQLite included, in the
  visitor's browser, and `--target=cloudflare` writes a Cloudflare Worker that
  runs it in a Durable Object. Both name the packages that cannot work there;
  `--check` runs only that check. Open the database through `sqlite/stdlib`. A
  handler of a browser build passes a request on to a server with
  `X-Gofastr-Answer: network`. See
  [WebAssembly builds](framework/docs/content/wasm.md).
- Experimental: `battery/localfirst` keeps a copy of the app and of the
  signed-in person's rows in their browser, so pages open and edits save
  without a connection, and syncs it with your server. The copy is the same
  app built with `gofastr build --target=browser`. `CrudHandler.Copy`,
  `CrudHandler.CreateWithID`, `CrudHandler.Refusal`, `auth.SessionManager`,
  `auth.BrowserCSRFPrefix`, `(*auth.TwoFAPlugin).SetStore`,
  `middleware.CSRFConfig.Carries`, `sqlite/guard` and
  `framework.SchemaPreparer`, for a battery that rearranges its tables before
  they are migrated, are new. In a browser build `auth.CSRF` puts `gofastr_`
  in front of its cookie's name and keeps one key per browser. See
  [Local-first apps](framework/docs/content/local-first.md).
- `gofastr migrate generate` and `./app migrate generate` take
  `--by-hand=<table>` once you wrote a refused change as a migration of your
  own. The snapshot then records that table as declared. Before, every later run
  stopped at the same table. See
  [Migrations](framework/docs/content/migrations.md#changes-you-write-by-hand).
- `app.Modules().EntityEnabled(ent)` reports whether the module that registered
  an entity is enabled. A module's `EntityCount` now includes its views and the
  entities it registers in a route group.
- `battery/consent` shows a cookie notice (`NoticeOnly`) or an opt-in
  banner (`Consent`), keeps the choice in a first-party cookie, and loads
  gated scripts only for granted categories. `ui.ConsentBanner`,
  `ui.ConsentSettings` and `uihost.IsStaticExport` are new. gofastr.dev
  lists what it stores on a new `/cookies` page. See
  [Cookie consent](framework/docs/content/consent.md).
- `framework/experimental/canvas` draws on an HTML canvas from Go.
  `canvas.Render` records typed 2D calls on the server, and a runtime
  module draws them at the screen's pixel ratio and in the page's theme.
  `FillCircles` and `Polyline` send points in about 5 bytes each,
  `Transition` moves marks between updates, `Link` puts links on a
  drawing, and `Select` sends the area a reader marks to a handler.
  `canvaspng` draws the same `Config` as a PNG without a browser.
  gofastr.dev has a live page at `/examples/canvas`. Experimental: it can
  change in any release. See [Canvas](framework/docs/content/canvas.md).
- `framework/experimental/canvas/board` shows nodes joined by wires on a
  board the reader pans and zooms. `Move` and `Connect` send a node the
  reader moved and a wire they drew to your handler, and a node holds any
  HTML. gofastr.dev has a workflow editor made with it at
  `/examples/workflow`. Experimental. See
  [A board of nodes and wires](framework/docs/content/canvas.md#a-board-of-nodes-and-wires).
- `uihost.WithFirstPaintCache` lets applications choose fixed, adaptive,
  compact or uncached component CSS builds, with byte and idle limits.
  The new adaptive default caches recurring styles. Every mode now keeps
  at most about 16 MiB of prepared CSS per host; set `MaxBytes` to change
  it. Select `uihost.FirstPaintCacheFixed` for first-use admission. Cached
  styles no longer retain pages through component names. See [first-paint CSS caching](framework/docs/content/runtime-contract.md#first-paint-css-caching).
- `ui.StatusPillConfig.Slice` binds a status pill's label to a client
  signal or a `store.Computed` slice. The server paints the slice's value
  and the runtime updates the label in place. See
  [the signal store](framework/docs/content/signal-store.md).
- `app.NoScreenCache()` and `Screen.WithNoScreenCache()` (plus
  `admin.Page.NoCache`) opt live operational screens out of the client
  router's per-tab screen cache and preloader (`noCache: true` in the
  route manifest), and `data-cui-poll` swaps now send `X-Gofastr-Poll: 1`
  and evict the currently displayed route from the screen cache. See
  [runtime contract](framework/docs/content/runtime-contract.md).
- `battery/telemetry` adds pseudonymous visitor tracking (per-minute
  HyperLogLog sketches, a 2-generation 256 KiB sliding `visitors.bloom`
  filter, and opt-in `VisitorCookie` off by default), issue triage
  (`Resolve`, `Mute`, `Reopen`, automatic `Regressed` detection), a
  redesigned observability UI (`Overview`, `Requests`, `Issues`, `Logs`,
  plus `telemetryadmin.DashboardCard`), and chart extensions
  (`ui.HeatmapConfig.CellHref`, `ui.ChartMarker`, `ui.WaterfallInfo`,
  and container-query responsive `ui.ListDetail` / `ui.RecordSummary`).
  See [telemetry](framework/docs/content/telemetry.md).
- `middleware.SecurityHeadersConfig.MediaSources` adds origins to the
  default policy's `media-src`, in served pages and in static exports.
  Setting it beside `ContentSecurityPolicy` panics, since the default
  policy is not used then. See [security](framework/docs/content/security.md).

- **gofastr.dev has changelog, roadmap, security, license, contributing
  and FAQ pages.** The first five render this repo's `CHANGELOG.md`,
  `ROADMAP.md`, `SECURITY.md`, `LICENSE` and `CONTRIBUTING.md`, which a
  new root package embeds as `gofastr.ProjectDocs`. Links between those
  files and the docs now land on site pages. The footer links them, the
  header's Docs button opens `/docs/`, and `/examples` lists the apps
  built with GoFastr.

- **`gofastr verify --report` asks why.** It prints what a project uses from
  GoFastr, what it writes by hand that GoFastr already has, which
  protections are off, and the reasons already in the code. It passes or
  fails as `gofastr verify` does. Five new rules back it, all `info`, so
  only a build with `fail_on: info` can start failing: `GOFASTR1007` (a
  second router), `GOFASTR1419` (a protection turned off), `GOFASTR2004` (an
  entity's write routes by hand), `GOFASTR2005` (a kit component by hand)
  and `GOFASTR2006` (JavaScript the runtime does not manage). See
  [Contracts](framework/docs/content/contracts.md#ask-why).

- `crud.HookRefusalStatus(err)` is the HTTP status a hook's refusal
  answers with, for code that writes in process. `uihost.SetObserver`
  reports the screen each page request matched, for test tooling.

- **`gofastr primitives judge` takes paths.** `judge <path>...` lists the
  review questions for the files you name, without comparing branches.
- **`core-ui/seo`, `framework/uihost`, `core-ui/html`, `core/middleware` and
  `framework` additions:** typed Schema.org `BlogPosting`, `Service`,
  `ProfessionalService`, `SoftwareApplication`, `CollectionPage`, `AboutPage`,
  `ContactPage` and richer `Person` fields (`JobTitle`, `Email`, `Description`,
  `Image`, `SameAs`); `uihost.OG.SiteName`, `Locale` and `Article`
  (`OGArticle`) for `og:site_name`, `og:locale` and `article:*` tags;
  `html.ButtonHTML` for composite buttons with accessible-name validation;
  `middleware.SecurityHeadersConfig.ConnectSources` and `ConnectSrcDirective`
  (live and static export); `framework.WithAPICatalog` for custom RFC 9727
  entries at `/.well-known/api-catalog`; `framework.TestHandler` and
  `(*TestApp).Handler()` for `httptest` suites with battery lifecycles; and
  `gofastr init --no-git`.

### Changed

- **`gofastr init` inside an existing Git repository creates neither a nested
  `.git` repository nor a local pre-commit hook.** Run
  `gofastr primitives install-hooks` inside the module to print the command to
  add to the parent repository's pre-commit hook, or pass `--no-git` to opt out
  explicitly.
- **Explicit `role` in `ExtraAttrs` now wins on `html.Nav`, `NavNode`,
  `Section` and `Aside`.** Passing a non-empty `role` (such as `role="menu"`)
  is preserved instead of overwritten by the default landmark role.
- **A page's `article:*` tags replace the site's.** `ScreenSEO` and page
  `HeadHTML` override host-level `article:*` tags (matching `og:*` and
  `twitter:*`), and `seo.BlogPosting` suppresses the duplicate auto-generated
  `Article` JSON-LD block.
- **Contract checks tightened for false positives:** `GOFASTR1821` compares
  `(light, dark)` colour pairs against the default light+dark palette so tokens
  with distinct dark overrides pass; `GOFASTR1822` exempts full-viewport fills
  (`100vh`, `100svh`, `100dvh`); `GOFASTR1202` accepts `html.Button` with
  `AriaLabel`; and `GOFASTR2006` skips Node.js CLI scripts carrying a
  `#!/usr/bin/env node` or `#!/usr/bin/node` shebang.
- **BREAKING: a subscriber of an entity's live events no longer gets the marks
  that the writing code put on its context**: `crud.WithServerWrites`,
  `crud.WithElevation`, `crud.WithStateOverride`, `crud.WithReadHooks`,
  `owner.AllowCrossOwner`, `tenant.AllowCrossTenant` and the rest. Its own calls
  had the writer's rights and, with `crud.WithReadHooks`, its masks. A subscriber
  that needs a mark puts it on its context itself. Check those that read or
  write owned or tenant rows after a write by a job with no user: such a call now
  fails, and the bus does not report a subscriber's error. See
  [Events](framework/docs/content/events.md).
- **Pages inline less component CSS.** The copy a page carries no longer
  repeats the layer wrapper per component, or most fallbacks of a `var()` whose
  token the theme sets. Meridian's heaviest page ships about 700 bytes less
  gzipped CSS. Sheets served on their own are unchanged. A test that looks for
  `var(--token,fallback)` in a page's inline CSS needs the shorter form.
- `ui.DiffViewer` is one Tab stop that scrolls sideways as a whole, named
  "Code changes" or by the new `Label`. Every line used to be its own scroller
  and its own Tab stop.
- **A `BeforeCreate`, `BeforeUpdate` or `BeforeDelete` hook picks its HTTP
  status.** Returning
  `handler.Errorf(http.StatusForbidden, ...)` or an error wrapping
  `crud.ErrForbidden` now answers that status; it answered 400 before. A
  client that checks for the 400 needs the new code. A hook's
  `ValidationError` now answers with its `fields`, and any other error is
  still 400. A trash restore or purge and a live mutation answer the same
  status; they answered 500 before. See
  [hooks](framework/docs/content/hooks-and-transactions.md#hook-points)
  ([#1121](https://github.com/DonaldMurillo/gofastr/issues/1121)).
- **`battery/rtc` is listed as Experimental.** `stability.md` and the
  stability manifest left it out, though its guide already said so. The
  package is unchanged.
- **`make bench-pg` needs `TEST_POSTGRES_DSN`** and runs only the Postgres
  half of the benchmarks.
- **`kiln serve` warns on a public bind.** Its tool API has no sign-in, and
  `--addr 0.0.0.0:...` used to say nothing about it.

- **Deployed apps no longer carry the contract analyzers.** Only the dev
  loop runs them, so `framework` links them behind the `gofastr_dev` build
  tag, which `gofastr dev` and `gofastr desktop` set. A small app's binary
  is about 3 MB smaller and boots about a fifth faster. An app started
  with `GOFASTR_DEV=1 go run .` has no `contracts_verify` or
  `contracts_fix` until you add `-tags gofastr_dev`, and neither has one
  started by a `gofastr` CLI older than the app's framework, which does
  not set the tag. See
  [contracts](framework/docs/content/contracts.md#dev-loop--mcp-integration).

- **Pages built with `app.NewNodeLayout` cost less CPU and memory.** Such
  a page, when it has one layout and no outlets, settles its ids in the
  render buffer instead of in page-sized strings. `render.RegionBatch`
  gains `SettleBuf` and `ReserveRenderedBytes` for this. On every page the
  host also skips the template and social-tag parsing when the page holds
  neither.

- **An open live connection holds less memory.** A streaming or hijacked
  response gives its page buffer back when it starts, instead of when the
  connection closes. The compression, idempotency and response cache
  wrappers also drop what they buffered once a response streams, and the
  locale prefix wrapper does for any response that is not an HTML page.

- **The Acme Tracker example is gone.** `/examples/tracker` and
  its pages no longer exist on the docs site. `examples/meridian` carries
  the app shell and marketing layouts the
  [composition recipes](framework/docs/content/ui-composition-recipes.md)
  describe. Branch protection that requires the `browser e2e · tracker`
  check must drop it.
- The docs site's wizard demo at `/forms/wizard` renders through the
  host's document pipeline, as an island with a no-script POST fallback,
  instead of writing its own HTML documents.
- **Sign in with ChatGPT is tested on macOS.** The ticket desk example
  (`examples/ai-desktop`) ran its smoke test with a real ChatGPT plan on
  macOS arm64. Its [README](examples/ai-desktop/README.md) lists what passed
  and what is still unchecked. Windows and Linux are still untested with a real account. After
  it connects, the example now says it is connected instead of asking for
  a model it has already picked.

- **`html.ListItem` writes a plain `<li>`.** It no longer adds
  `role="listitem"`, which an `<li>` already has. The list keeps
  `role="list"`. Pages with long menus get smaller: the docs rail sheds
  380 of them.

- **The docs site lives at [gofastr.dev](https://gofastr.dev/) only.**
  Releases no longer deploy a copy to GitHub Pages. The README, the docs
  index, the component guide and every contract rule's doc link point at
  gofastr.dev, and the site's canonicals, sitemap and share card use it
  when no origin is stamped at build time.

### Fixed

- When a replica's rtc fanout is stopped while the app keeps running, its own clients are
  now told that the people on the other replicas left. They used to stay listed for good.
- On SQLite, a hand-written `NoTransaction` migration that fails inside its own `BEGIN`
  no longer holds the migration lock for a minute, or leaves the database locked with
  foreign keys off. The open transaction is rolled back and the settings are put back.
- A route resolver that reads its own key, or two that read each other, answers an
  error that names the keys. The page used to load for good.
- The markdown of a page (`llm.md`) keeps the texts of neighbouring blocks on separate
  lines: a legend and a label came out as `ShippingStreet`. Items of a nested list have
  their own marker and indentation, table captions are kept, an icon or picture no
  longer splits its sentence, and a card link is one line.
- A hybrid search over `PgVectorStore` returns an error when Postgres fails while its
  word matches are read. It answered from the vector search alone, or with nothing, as
  if no document held the words.
- The `log_filter` tool searches the log file itself, up to 32 MiB back, and says when
  older entries were left out. It read only the last few hundred lines, so a request
  ID from earlier was not found. `log_filter` and `log_recent` also keep entries with a
  level of your own, such as `ERROR+4`.
- `gofastr semantic clear <path>` stops with exit code 2. It ignored the path and
  deleted the index of the current folder. `semantic stats <path>` stops too, and
  `stats` works when `GOFASTR_URL` ends in a slash.
- `gofastr harness --prompt` exits 1 when the model request fails, the model answers
  nothing or the turn reaches its limit of rounds; it exited 0. With piped input, the
  prompt after a failed one prints its answer again.
- `gofastr harness` prints the answer a model gives after a tool call that failed; with
  `--prompt` it stopped at the failure.
- `gofastr harness creds add` refuses an empty secret, which replaced a good key when a
  shell variable was not set. `creds delete` fails for a credential that is not stored.
- `gofastr harness`, `harness mcp` and `harness creds` stop with exit code 2 at an
  argument they do not know, and no longer ignore it.
- The log battery's console escapes control and invisible characters inside groups,
  lists, maps and raw JSON too. It did so for plain text values only, so text from
  a request could change what your terminal shows.
- Search on Postgres finds email addresses, host names, file names, paths,
  version numbers and decimals, as the memory and SQLite backends do. Index
  your existing documents once more to make them findable this way; until then
  they are found by the same words as before.
- `/llm-pages.md` links `/api/llm.md` only when the app serves it. A static
  export and an app without entities linked a page that is not there.
- A static export under a base path keeps a video's poster and a button's
  `formaction` on that path.
- Going back plays the mirrored slide, for the `slide` preset and for a typed
  `app.Slide`. The browser never matched the rule for it, so the page slid in
  the same direction as going forward.
- Entities whose relations point at each other can be created on Postgres.
  Boot stopped with `relation "..." does not exist`. Auto-migrate,
  `DiffSchema` and `migrate generate` now create the tables first and add the
  foreign keys between them afterwards. Removing all of them at once also
  generates SQL that Postgres runs. See
  [Migrations](framework/docs/content/migrations.md#tables-that-reference-each-other).
- `DiffSchema` returns the foreign key onto a table together with the primary
  key that table lacked. It took a second run.
- `gofastr migrate generate` writes the foreign key when you add, remove or
  change a relation of a table that already exists. It left the foreign keys as
  they were and recorded the change as done. A file generated before this release
  is not corrected: `DiffSchema` shows what a database is missing. A
  many-to-many relation that would point its generated join table at another
  table is now refused, as it already was at start. See
  [Migrations](framework/docs/content/migrations.md#declarative-migration-generation).
- `gofastr migrate generate` refuses to rebuild a SQLite table that references
  itself, for a column's new type for example, unless the same file removes that
  relation and it is not `ON DELETE RESTRICT`. The file it wrote failed once rows
  referenced each other.
- Two entities on one table get one list of foreign keys and one of indexes, from
  the relations and indexes of both. Which ones the table had depended on the
  entities' names, and `DiffSchema` and `gofastr migrate generate` dropped the
  others. See
  [Migrations](framework/docs/content/migrations.md#declarative-migration-generation).
- A SQLite app starts after the primary key of an empty table changed when that
  table references itself or is in a circle of relations. It stopped with
  `foreign key mismatch` or `no such table`.
- On Postgres, a changed primary key no longer fails on a table that references
  it and has a name over 63 bytes, or that references itself through a column
  renamed with it. `DiffSchema`'s changes no longer fail when a relation is
  removed or moved and the primary key it referenced changes with it, and a generated
  file no longer fails when it also drops a table that references the key. Its
  `Down` no longer fails when that key's column was renamed instead.
- A link from another site keeps a signed-in person signed in when a service
  worker passes the visit to the server. It used to open the sign-in page,
  because `battery/auth` took the visit for a script's request.
- **The log tools of `battery/log` keep a record's own `time`, `level` and
  `msg`** when an attribute has the same name, and give the attribute as
  `attr.time`, `attr.level` or `attr.msg`. Before, the attribute replaced the
  field, so a filter by time or level could leave the line out.
- **`ui.TabNav` no longer shows a vertical scrollbar** in browsers whose
  scrollbars take up space.

- An RPC that sets the page's address (`X-Gofastr-Push-State` or
  `data-cui-push-state`) writes it once its whole answer is read, so an
  answer that breaks off no longer leaves a new address on the old page.
  A reader who clicks a link, or opens or closes a pane, before the answer
  keeps the address of what they went to. When the browser refuses the write, a
  toast says so (`runtime.address_failed`).
- A modal that an RPC opens (`data-cui-rpc-open`) from an intercepted pane
  closes with that pane, as one that a `data-cui-open` button opens does. It
  stayed open when the button had lost the focus while it was disabled.
- Closing an intercepted pane no longer goes back one entry too far when the
  browser refused a change of its address after it opened.
- Back in an intercepted pane shows that entry's content, also when the reader
  opened another pane before it came. The first pane kept the content it had.
- A live region with a form no longer syncs as changed each time its channel
  is bumped. The form's CSRF token, masked anew in every render, counted as
  new content, so a reader who was typing saw "this changed" for nothing.
- A form with a live region inside it goes on to its answer. A booking whose
  region was read again while it was being sent stayed on the form, and said
  that the time it had just booked was taken.
- Without a connection, a `data-cui-spa` form, a confirm and the leave guard
  still answer when none of them was used before it dropped. A press did
  nothing, or left for the browser's error page. The toast says that nothing
  was sent, in the new phrase `runtime.submit_offline`.
- A form does not go out while a file that was too large is still named beside
  its picker. It used to go without the file.
- A form with `data-cui-confirm-if` and no words to ask about submits when the
  confirm module is already in. The press did nothing.
- The toast that says no answer came to a submit leaves when a later submit is
  answered, instead of staying after the connection is back.
- A server's refusal of a `ui.FileUpload` is dressed as an error, and an error
  of several lines keeps its lines.

- A live region's swap no longer moves what the reader is looking at, and a
  form that emptied itself after its save lets the region's new content in.
- The second press of a double click no longer sends a form its first press
  has just emptied.
- A form that got no answer says so until the message is closed, and to check
  whether it went through before sending it again.
- A server's refusal of a file reads beside `ui.FileUpload` and
  `ui.FileDropzone`, not under the form's button.
- Back to an earlier search shows that search's words in `ui.SearchInput`.
- **`gofastr primitives stop`, `check` and `judge` list only what your
  branch changed.** They compared with the tip of `origin/main`, so files
  changed on `main` after you branched were listed as yours. `stop` also no
  longer leaves a compiled program in a module whose only package is `main`.
- `gofastr upgrade --apply` no longer leaves a compiled program in an app
  whose only package is `main`. Delete the file named after your module if
  it left one.
- Under `gofastr dev mcp`, `dev_output` shows only the current build's output
  when the app's last line had no line end, and two `dev_restart` calls at the
  same moment both report the restart. One of them said it had not begun.
- A [local entity](framework/docs/content/local-entities.md) refuses a `Pattern`
  that JavaScript cannot compile, such as `^[\w-.]+$`, and says how to write it.
  The app used to start, and the browser then refused every value.
- The [image guide](framework/docs/content/image.md)'s first example makes an
  upright thumbnail with the photo's own proportions. It said `Decode` turns a
  photo and `Resize` keeps its proportions, which neither does by itself.
- A JSON body or an MCP tool param can no longer set a field that only a
  `header`, `query` or `path` tag names. An input made only of embedded structs,
  such as `struct { PathID; UpdateBody }`, let the body replace the id from the
  path. Nested structs, maps, lists at the top and keys in another case were
  open too. Such a key is a 400, as it already was
  [elsewhere](framework/docs/content/core-packages.md).
- A JSON field answers 400 naming the field for a value Postgres `jsonb` cannot
  store: a number with more than 131072 digits before the decimal point or
  16383 after it, or half of a surrogate pair (`\ud800`) in JSON sent as text.
  Postgres answered 500, and SQLite, which stored such values, now refuses them
  too.
- WebRTC rooms: two peers that join a busy server at the same moment no longer
  wait for each other for good. A peer could be told of another that could not
  receive yet, and its first offer was lost.
- `gofastr generate --no-clean`, and a run whose write fails halfway, no
  longer lose track of generated files, so the next clean run removes the
  ones whose generator is gone. A list of files (`.codegen-manifest.json`)
  that cannot be read now stops a `--no-clean` run instead of being replaced.
- `gofastr migrate up --create-db` accepts every way a Postgres address can
  name its database: a quoted or spaced `dbname`, and `?dbname=` in a URL.
  An address that names two now creates the one the driver connects to.
- Markdown bold text that ends in italic text, such as `**a *b***`, and the
  reverse, no longer shows its asterisks. An escaped `\*` or `\_` inside
  emphasis no longer ends it.
- The OpenAPI document now lists the `multipart/form-data` body that creating
  and updating an entity with `File` or `Image` fields accepts, the relations a
  list can filter through (`?author.name=`), and the query keys an app allows
  with `AllowedFilterParams`. It no longer offers `?include=` for a relation
  the route always refuses.
  `gofastr generate cli --from-openapi` now gives each allowed key a flag, and
  refuses the document if the CLI already uses that name, such as `url`:
  rename the key, or delete that parameter from the document you saved.
- A line that holds only an HTML comment is no longer dropped from a code
  block inside a Markdown list item.
- In a linked git worktree, an in-memory SQLite database written as
  `file::memory:` or with `mode=memory` or options stays in memory, instead of
  becoming a file that kept the last run's rows. Two ports or
  `isolation.services` are never given the same isolated port. A SQLite
  address without `file:` and with a slash in its options, such as
  `app.db?_timezone=America/New_York`, keeps its file name and options, so
  such a worktree starts on a new `app.db`.
- **Markdown links and images may have a title.** `[a](/x "title")` put the
  title into the address, so the link was broken. It is now the `title`
  attribute.
- **Markdown list items may start with a code block, heading, quote, table or
  nested list.** A code block there came out as plain text followed by an
  empty box, and the others kept their markers.
- **The ACP server's answer to a line it cannot parse has an `id`.** JSON-RPC
  requires one, `null` when the request's own could not be read, and it was
  missing.
- **The webhook management routes answer `400` when a request body breaks
  off.** They answered `413`, as if the body were too large.
- **A process module that answers and exits right away has its answer
  delivered.** The host sometimes reported the exit instead and answered `503`
  with `Retry-After`, which asked the client to repeat a write already made.
- **`gofastr migrate` no longer crashes on some non-English comments while it
  repairs owner keys on SQLite.** It panicked when a hand-written table had a
  letter such as the Turkish `ı` before `REFERENCES`, and refused a table with
  `ɐ` there.
- **A move label or entity name that starts with an accented letter reads
  correctly in the API docs.** `éditer` showed as two replacement characters
  and `diter`.
- **The page cache drops a page when the write that changed it panics.** A
  handler that saved its change and then panicked left the old page cached
  until it expired.
- **`/openapi.json` lists the refusals and read parameters its routes have.**
  It left out the `400` of a refused delete or move, the `401` of the bulk,
  export and pick routes, the `429` and `503` of `_events`, the `403` of a
  public entity's reads and form posts, the error body of a refused `_batch`,
  `?where=` on lists and `?trashed=` on a single read.
- **`CacheMiddleware` sends `Age` on a cache hit.** Without it, a browser
  counted `max-age` from the hit and could keep a page almost twice as long
  as the handler allowed.
- **`CacheMiddleware` does not store a page that was read before a write
  evicted it.** A slow `GET` that finished after the write put the old page
  back, and anonymous visitors got it until it expired.
- **`gofastr migrate generate` counts hand-written files such as `0007.sql`
  and `0007-backfill.sql`.** It gave their number out again, and
  `gofastr migrate up` then refused the directory.
- **`gofastr migrate force` works on a tracking table an older build left
  half upgraded.** The table had the group column but still a key on the
  version alone, so a dirty migration could not be cleared.
- **Including a relation works for any number of rows.** `ListAll` without a
  limit, or `EagerLoad` with a long id list, failed with "too many SQL
  variables" past 32,766 rows on SQLite (65,535 on Postgres).
- **An upload still being received when `LocalStorage`'s base folder is moved
  or replaced is stored in the folder now at that path.** It went into the old
  folder, and `Save` reported it stored.
- **Web Bot Auth accepts a signature over a header such as `Content-Type:
  application/json` covered with `;sf` or `;key`.** It refused a token holding
  `/` or `:` or starting with `*`, a dictionary member with parameters and no
  value, and a list of inner lists, so a correct signature was answered as
  invalid.
- **A nested child sent with an id its key cannot hold answers 404,** such as
  text for an integer key. It answered 500 on Postgres, and an object or a
  list as the id answered 500 on SQLite too.
- **Subscribing a webhook again under the same ID keeps its first creation
  date on the memory store too.** `Subscribe` now answers the creation date
  and creator the store holds, on every store.
- **Site search waits 30 seconds before it rebuilds after a page source
  panics,** as it already did after one returned an error. It rendered the
  whole site again on every query.
- **`gofastr migrate up --create-db` accepts an existing database named like
  `my-app`.** It refused the name before checking that the database was
  there. `EnsureDatabase` still refuses to create such a name.
- **A nested many-to-many child sent with an empty id is created**, as the
  other relation types already did. The whole write answered 404, or 500 on
  Postgres with an integer id. `null` works too.
- **`CreateMigrationsTable` leaves an older tracking table usable.** Called
  from a runner with migration groups, it added the group column without its
  key, so `Force` from a runner without groups failed.
- **App specs and settings files report block text and text after a list.**
  `key: |` or `key: >-` with nothing under it was stored as the text `|` or
  `>-`, and `[a] [b]` read as one item. Both are now errors with the line and
  column.
- **Web Bot Auth skips a directory key it cannot use, such as X25519.** One
  such key made the agent's whole key directory unusable, so every signed
  request from it was refused in require mode.
- **An entity served at several versions can have two relations that name the
  same column.** Posts whose comments and likes both use `post_id`, or a tree
  with children and a parent, failed at boot with "declared with incompatible
  definitions across versions" although the versions were identical.
- **An entity served at several versions keeps its `BelongsTo` foreign key.**
  When a `HasMany` named the same column and came first, the new table got no
  foreign key or index, and on Postgres a text column beside an integer id.
- **A missing S3 object answers 404 whatever error your `S3Client` returns.**
  `S3Storage.Get` passed the client's own error through, so
  `upload.ServeHandler` answered 500. It now asks `HeadObject` when
  `GetObject` fails.
- **`LocalStorage` follows its base folder when it is replaced while the app
  runs.** After a move, new files went into the old folder. After a delete,
  every save failed until a restart. A missing folder is created again.
- **A webhook subscriber stored before an upgrade is guarded against stale
  writes.** Saving a copy read before its secret was rotated brought the old
  secret back. It answers `ErrConflict` now. `NewSQLStore` moves such rows
  to revision 1.
- **`UpsertOne` finds its row by a float id when the body has a masked value
  or a file key.** Such an id, at a million or more, was refused as another
  owner's row when a `BeforeGet` hook checked ids. On Postgres a
  `json.Number` like `3e6` gave a driver error.
- **Nested and batch updates find a row whose integer id arrives as a
  float.** An id of a million or more, from `json.Unmarshal` or written `3e6`,
  answered not found for a row that exists.
- **A many-to-many child sent with an id like `1.0000000000000001` is
  refused.** The id was rounded, so the write linked or updated row 1.
- **Web Bot Auth verifies `@target-uri` behind a proxy that ends TLS.** With
  the proxy in `AppConfig.TrustedProxies`, the signed address was still
  checked as `http`, so a correct `https` signature got a 403. An address
  ending in a bare `?` failed too.
- **Local file storage answers 404 for a path under a stored file**, such as
  `/photo.jpg/x`, as memory storage does. It answered 500.
- **`gofastr primitives check` reports a weakened import ban.** Removing an
  `imports` entry from a `primitive.yml`, or a package from its `from` list,
  did not appear among the rule edits, so a change could drop the ban it broke
  without the reviewer seeing it. The agent stop hook reports it too.
- **Web Bot Auth no longer refuses a signed request because another one hung
  up.** Requests from one agent share a fetch of its key directory. When the
  first of them left early, the others got its error and a 403.
- **A harness WebSocket client gets every event sent after it connects.**
  The server answered the upgrade before it subscribed the socket to the
  session, so an event published right after the 101 was lost.
- **A failed queue job on Postgres is retried whatever its error says.** An
  error quoting invalid UTF-8 made Postgres refuse the update, so the job
  stayed claimed until its lease ran out. A NUL in a stored job error now
  reads as `U+FFFD`, not `%00`.
- **The A2A server refuses a message that names one conversation's task and
  another's `contextId`.** It used to add the message to the task and run
  it. It now answers `-32602` and the task stays paused; leaving
  `contextId` out still works. See [A2A](framework/docs/content/a2a.md).
- **A failed inbound webhook on Postgres is marked failed whatever its
  error says.** An error quoting a NUL byte or invalid UTF-8 made Postgres
  refuse the whole update, so the event stayed `processing` or `received`.
  The new `textsafe.StorableText` rewrites such text for the outbox,
  inbound events and stored delivery responses. A NUL in a stored delivery
  response now reads as `U+FFFD`, not `%00`.
- **Web Bot Auth matches a signed query parameter by its encoded name.**
  RFC 9421 has an agent sign `?a%20b=x` as `name="a%20b"`. Such requests
  were refused, and a captured signature could be replayed on a query
  where that parameter had another value. A signature that gives the name
  unencoded is now refused. See
  [Web Bot Auth](framework/docs/content/web-bot-auth.md).
- **An MCP client that reconnects its `subscriptions/listen` stream keeps
  getting resource updates.** If the old stream finished closing after the
  new one opened on the same URI, the new stream silently stopped
  receiving `notifications/resources/updated`.
- **An inbound webhook whose sender hangs up is still recorded.** When the
  sender closed the connection just as its event was queued,
  `webhook.IngestHandler` lost the event's dedupe key with
  `SQLInboundStore`, so the resend ran the event twice. An event the queue
  refused stayed `received` instead of `failed`.
- **Fixes from three timed first-app runs** ([#1121](https://github.com/DonaldMurillo/gofastr/issues/1121)):
  - Hooks no longer receive the `_csrf` form field.
  - An in-process write or a hook may set a Timestamp to a `time.Time`.
    `ValidationError.Error()` names each field and its message, and a
    generated app's failed seed row prints that text once.
  - `gofastr verify` counts a screen a `TestHarness` test requested as
    reached (`GOFASTR1101`), and a handler wrapped in
    `framework.RequirePermission` or `auth.RequireSession` as guarded
    (`GOFASTR1902`). The rule's example now compiles.
  - An entity named in both `Related` and `RelatedAt` is listed once.
  - The docs cover `Extensions.FilesURL`, `RelatedAt`, and the names MCP
    tools use for arguments and answers.
  - The admin's audit page, dashboard and Activity tab show the name
    `UI.WithActorName` gives when no account matches the actor. They
    showed the raw id. An account's email still comes first
    ([Admin](framework/docs/content/admin.md#what-it-mounts)).
- **An optional text field with a `Pattern` or `Min` can be left empty in a
  form.** The form posts `""`, and the server refused it as not matching. It
  now counts as no value: the `Default` or `NULL` on create, `NULL` on
  update. JSON writes, `CreateOne` and `UpdateOne` follow the same rule. A
  required field still refuses it.
- `gofastr init` writes `screens_auth.go` the way `gofmt` does.
- The docs show how to write an `Exposure.ReadScope`, name the `"record"`
  and `"table"` keys of a CRUD event, and say that a transition request
  needs a JSON content type, that rows deleted by a database cascade keep
  their stored files, and that a route group guarding a form's `POST` also
  answers the page at that path.
- A checkbox or radio that posts on click goes back when the server
  refuses the choice or does not answer, or the reader declines its
  `data-cui-confirm` question. The page showed a choice the server did not
  have ([#1170](https://github.com/DonaldMurillo/gofastr/issues/1170)).
  - The put-back fires `input` and `change`, so a `ui.ConditionalField`
    follows it.
  - Clicking a control twice while its question loads no longer changes what
    the answer sends.
- A checkbox or radio in a `headless.Disclosure` summary can be changed. A
  click on it used to fold or unfold the section and undo the choice.
- A live page no longer keeps showing old data when a change arrives while a
  region that holds other live regions, fields or feeds is being read again.
  The change was forgotten when the region's older content came in; now the
  page reads that content again.
- `EntityUserStore.CreateUser` and `CreateUserNoPassword` store an empty,
  non-nil role list as no roles. They stored `["user"]` and returned a user
  without roles. Nil still means `["user"]`.

- The leave guard no longer asks about an edit that was taken back: it
  compares each control with what the page rendered or last saved.
- Saving one form no longer discards, or asks about, what another guarded form
  on the same page holds: the redraw puts it back in the same record's form,
  or shows it when that form is gone. Mark a hidden input `data-hui-carry` when
  it names the version the edit began from, and `data-hui-carry="new"` when its
  value differs on every page, which a live region then takes for no change. A form whose action names its record sets
  `ui.FormConfig.LeaveGuardAnyQuery`, so a notice in the query does not matter
  ([runtime contract](framework/docs/content/runtime-contract.md)).
- A live region swapped under a focused control that has no id or other name no
  longer throws, which held back the regions after it.
- A refusal that names no field stays as the form's last line until the next
  answer. It used to leave with its toast after six seconds.
- A form still sending after a moment shows it on its submit button.
- A failed navigation says "Could not load this page" instead of naming its
  path, stays up for eight seconds and clears a bar fixed to the bottom.
- A form inside a live region follows the redirect of its save even when the
  region redraws before the answer. The page used to stay as it was.
- A live or polled region no longer redraws while a control in it waits for
  its confirm dialog, which made the answer submit nothing.
- A confirm dialog asks about a form that has a control named
  `setAttribute` or `removeAttribute`, and a second ask no longer lets the
  first one's form redraw behind its dialog.
- A form error goes once the reader changes the field it is about, and a
  refusal shown in the form is no longer toasted as well while it is in view.
- An autogrowing `ui.TextArea` stops at 60vh and scrolls, so a long paste no
  longer pushes the send button screens away.
- `ui.FileUpload` and `ui.FileDropzone` name a chosen file once.
- Their prompt says "Choose a file, or drop it here", which is also true on a
  touch screen. It used to ask for a drop or a click.
- The leave guard shows what a reader had typed when the form for it is gone
  after another form's save redraws the page.
- A field that takes focus scrolls into view with its label.
- A printed page uses the theme's body font for its text. Only its headings did.
- `ui.CodeBlock` counts one line as `1 line`.
- With `--size-widget-bottom` set, a focused control stops above the bar fixed
  to the bottom instead of under it.
- A live region that redraws keeps an open `<details>` without an id, such as
  `ui.Collapsible`, open. It used to shut under the reader.
- A mailed link or code survives a sign-in the database failed to look up.
- `__gofastr.refresh()` on a page where nothing holds focus moves none. It
  used to focus the main landmark, and browsers drew a ring round the page.
- `ui.OneTimeCode` keeps its cells on one line in a narrow column, and a
  `ui.SearchInput` with a `size` stops at the width of its container.
- An auto-growing `ui.TextArea` no longer widens the page when its container
  is narrower than 20 characters, and inline code in `ui.Markdown` wraps
  instead of widening a narrow column.
- **Concurrent Redis replays queue a failed job once.** Over a client
  without `queue.ScriptRunner`, two `ReplayJob` calls for one job could both
  queue it and both report true. Now only the caller whose `LRem` removed the
  job queues it. If the process dies in between, `Reclaim` puts the job back
  on the dead-letter list. Your adapter's `LRem` must return the number of
  entries it removed. See [Queues](framework/docs/content/queue.md#optional-scriptrunner).
- **The docs match the code.** The guides, the README and the site were
  checked claim by claim, and 66 guides changed. Quickstarts that did
  not run now do (the AppSpec tutorial's owned files, `battery/service`,
  `battery/telemetry`), and
  [the harness design](framework/docs/content/harness-architecture.md#maturity-what-is-and-isnt-built)
  lists everything it describes that is not built. Tests now fail when a
  quoted default, the core runtime's size, the experimental battery list or
  the auth event list stops matching the code.
- **`app.AddQueue` accepts a `queue.Scheduler`.** `Scheduler.Start` blocks,
  so the app hung in boot and never answered. A queue whose `StartBlocks()`
  returns true now starts on its own goroutine, and shutdown waits for it.
  See [Queues](framework/docs/content/queue.md).
- **`gofastr verify` reports route reads in a layout's static chrome.** The
  `layoutfunc` analyzer only ever fired in this repository, not in apps.
  An app with such a read now fails verify: read the state inside
  `l.RouteArea`, or bind a `route.*` signal. For a read that never reaches
  the markup, add `//gofastr:allow(layoutfunc) <reason>` to its line. See
  [Layouts](framework/docs/content/layouts.md).
- **A page left for another keeps its event stream closed.** A DOM change
  still being scanned when the page was hidden could reopen the stream, so
  a page in the back/forward cache held one of the browser's connections.
- **An idle `/{table}/_events` stream sends a heartbeat comment** each time
  the caller's access is checked again, so proxies no longer drop a quiet
  connection.
- **Three discovery endpoints send `X-Content-Type-Options: nosniff`** as
  documented: `/auth.md`, `/.well-known/agent-card.json` and
  `/.well-known/jwks.json`.
- **`gofastr verify` reads `CRUD: &noCRUD`.** The spelling the docs teach
  was read as CRUD on, so an entity with no routes got `GOFASTR1901` and
  `GOFASTR1703` findings, and `MCP: true` beside it got no `GOFASTR1701`.
  A variable that only ever holds one literal value now counts. If you
  waived one of those findings, `GOFASTR0002` asks you to delete the
  waiver. When the setting cannot be read, `GOFASTR1901` still reports and
  says so, and `GOFASTR1703` no longer does. See
  [Contracts](framework/docs/content/contracts.md).
- **A radio or checkbox that posts on click keeps the new choice.** The
  runtime cancelled the click before sending the request, and the browser
  then put the old choice back. `ui.SegmentedControl` with `RPCPath` sent
  the right value once and then looked stuck on its first option (#1170).
- `ui.CopyButton` keeps its width while it shows "Copied", so it no longer
  jumps to another line and back in a narrow row (#1170).
- The help and error text of a lone `ui.Checkbox`, `ui.Radio` or
  `ui.Switch` lines up with its label (#1170).
- Telemetry pages no longer leave out a whole day when they are read in the
  moment that day's file is being compressed.
- **Tabs under `gofastr dev` and Kiln notice a restarted server sooner.**
  They ask again every 150 ms. Before, the browser waited about three
  seconds.
- **iMessage shows link cards.** Apple's preview creates its own
  Trusted Types policy, which the default CSP's named list refused, so
  it showed no card. A request whose User-Agent names
  `facebookexternalhit/` or `Twitterbot/` now gets `trusted-types *
  'allow-duplicates'`, and that response varies on User-Agent. Browsers
  keep the named list. See
  [Security](framework/docs/content/security.md#trusted-types).
- **Shared links unfurl with the page's own title and description.** On a
  site with `og:` or `twitter:` tags, each page, error pages included,
  now shares its `<title>` and its own meta description, unless it sets
  its own share tags. Values from `WithOpenGraph`, `WithTwitterCard` and
  `og:` or `twitter:` tags in `WithHeadHTML` are defaults: a page's own
  title, description or `og:image` also replaces the site's `twitter:`
  one, and a page titled only with the app name keeps the site's title.
  Before, every link showed the site-wide title, and Discord showed no
  text. See [SEO](framework/docs/content/seo.md).
- `ScreenDescription` and `ScreenSEO` can read a route resolver with
  `Key.Get(ctx)`, for the page and for its `llm.md`; it answered
  `ErrNoResolver` there before.
- **The section menu sheet's title bar holds still.** A `BottomSheet`
  slot root marked `.cui-slot-scroll` becomes the sheet's scroller.
  `SectionMenuDrawer` uses it, so its title, close button and filter no
  longer slide up to the sheet's edge as the list scrolls. See
  [Widgets](framework/docs/content/widgets.md).
- A command palette closed and opened again by a click opened with its
  list hidden. Pressing the palette's shortcut while it was open also
  hid the list.
- Picking a command palette or combobox row with the keyboard left a
  page with unsaved edits in a `data-hui-leave-guard` form without
  asking. It now asks first, as a link click does.
- A click inside a command palette but outside its search field and
  list, such as on its footer, hid the list.
- **A refused hijack no longer makes an idempotent write run twice.** When
  a handler tried to take over the connection and could not, as on every
  HTTP/2 request, `middleware.Idempotency` did not store the answer the
  handler then wrote, so a retry with the same key ran the handler again.
- A handler behind `cache.CacheMiddleware` can flush from one goroutine
  while another writes. Before, the client could lose part of the
  response, or the request could panic.
- A handler behind `middleware.Idempotency` can write from several
  goroutines. Before, a retry could get the bytes in another order than
  the first client did.
- `__gofastr.connectRoom` replaces a peer connection that cannot be
  negotiated. Before, two peers never connected when Chrome handed out
  a broken connection, and a reconnect of the signaling socket could
  end a call that had a data channel and video. A change of network
  while both sides added video could also end the call or lose a video.
  See [WebRTC](framework/docs/content/rtc.md).
- An app that stops while a process module is still starting waits for that
  module and stops it. An app whose port was taken could exit first and leave
  the module's `gofastr-module-*` directory in the temp folder.

## [0.102.0] - 2026-12-20

GoFastr 0.102 adds live data, scoped reads and HTTPS deployment with
custom domains. The docs site now plays [GoFastr FM](https://media.gofastr.dev/)
as you browse.

### Added

- **GoFastr FM.** Open the radio in the header on [gofastr.dev](https://gofastr.dev/)
  to play 21 AI-generated songs from GoFastr Media. The player stays open
  as you navigate. [Static exports](framework/docs/content/static-export.md)
  include three short demo tracks for offline listening by default.
  Set `GOFASTR_RADIO_BASE_URL` to export audio from a configured upstream.
- **HTTPS deployment.** Repeat [`gofastr deploy --domain`](framework/docs/content/deploy.md)
  to serve multiple names with automatic certificates.
- **Browser compute.** [Module workers and read-only filesystems](framework/docs/content/compute.md)
  let a worker load model files and WASM assets from the same origin.
- **Project rules.** [`gofastr init`](framework/docs/content/cli.md)
  includes a project registry, starter tests and hooks. After cloning a
  generated project, run `gofastr primitives install-hooks`.

- **Live data.** `framework/live` regions, fields and values update as the
  viewer after a committed write. Register them on `App.Live()`; each App
  has its own registry. A page joins permission-checked channels
  (`Live.Channel(pattern, join)`) on its `/__gofastr/sse` stream, and the
  join function decides each viewer's audience. The bus carries bumps with
  opaque record tags and no row data; the page reads fresh HTML through a
  stateless `POST /__gofastr/live`. `Region.ForRecord` limits a region to
  one record's bumps. `Channel.Recheck` and `Live.Recheck` rerun joins
  after a permission change, and a refused address is cleared at once.
  `Channel.Notify`, `NotifyTo`, `Send` and `live.Feed` push values to a
  channel's audiences. A mutation, which `Field.Mutation` binds to one
  field, posts to `/__gofastr/live/m/<name>`, answering 200 with the
  committed and current versions or 409 for `live.ErrConflict`, and the
  writer gets its own changes in the `X-Gofastr-Live-Changes` header. CRUD
  writes stage their change themselves; app SQL calls
  `App.Live().Changed`. With `WithFanout`, each committed write's bumps
  cross replicas on the `gofastr.live` fanout topic, so every replica must
  run the same live registration. `framework.WithLiveWindow` sets the
  batch window. `App.Live().VersionColumn` versions an entity by an
  integer column, and `App.Live().Version(entity, row)` reads a version.
  Pages served behind `middleware.CSRF` carry a masked `csrf-token` meta.
  When the server cannot answer a check of the viewer's access, or a sync
  fails, the page keeps what it shows and marks it stale: the region gets
  `data-cui-live-stale`, `window.__gofastr.liveStatus` names what is
  stale, and `gofastr:live-status` fires. The runtime draws nothing, and
  the page refreshes on its own once the server answers. A refusal that
  comes back just after the check's 2 second deadline still clears, and
  while a check waits, later changes reach the page without their data.
  The browser splits a failed sync on HTTP 500 so one unanswered access
  check cannot keep another item's confirmed refusal from clearing it.
  Stale status follows pending checks and items still on the page.
  See [Live data](framework/docs/content/live-data.md).
- **Scoped reads for headless entities.** `App.Reader(ctx, entity)` and
  `CrudHandler.Reader(ctx)` return a `crud.Reader` whose `Get`, `List`,
  `Count`, `Exists`, `CountRelated` and `ProjectEvent`
  run every gate a GET runs for the caller on `ctx`, whether or not the
  entity's CRUD routes are mounted. `CountRelated` counts a page's related
  rows in one grouped query and never counts a row the caller cannot read.
  A Reader reads an entity with CRUD off, directly or through a relation,
  only when that entity sets `Exposure.Reader` (`exposure.reader` in
  `gofastr.yml`); without it every method refuses. A caller with an API
  token or embed grant reads only entities its scopes grant `<table>:read`,
  and every Reader refusal, an include or nested filter's too, wraps
  `crud.ErrForbidden`. `App.Reader` refuses an entity whose routes mount through
  `App.GroupEntity`.
  See [Scoped reads](framework/docs/content/hooks-and-transactions.md#scoped-reads-appreader).
- A prepared statement cache for CRUD, typed queries and `?include=` loads, on by default for SQLite (128 statements) and off for Postgres. `WithStatementCache(n)` sets the size and `WithStatementCache(0)` turns it off; `App.StatementCache()` reads its counters and resets it after your own DDL. Each App owns its cache. See [Statement cache](framework/docs/content/statement-cache.md).
- `SortableListConfig.InteractiveItems` (and `headless.SortableListProps.InteractiveItems`) for rows that hold links, buttons or fields. The list keeps plain `<ol>`/`<li>` semantics and each row's grip is a named button, the only control that grabs or drags the row (Space or Enter, with `aria-pressed` true while it holds the row), so a card's own controls keep their tab stops and keys. Set it on the `SortableListItems` your `ConflictRPC` returns too. See [interactive patterns](framework/docs/content/interactive-patterns.md#rows-that-hold-links-buttons-or-fields).
- **`gofastr init --template=<fullstack|ui|minimal|barebones>`** lets new projects pick the full-stack starter (default, showcasing progressive hydration, shared layouts, auth, owner-scoped CRUD, and MCP), UI-only, minimal (`--no-entity`), or barebones (`core/` only, alias `core`). See `framework/docs/content/cli.md`.
- **Owned-Go `migrate generate <name>` inside `framework.Main` / `framework.MainFunc`:** apps now run `go run . migrate generate <name>` (or `./app migrate generate <name>`) directly from their Go entity declarations with no `gofastr.yml`. It stops on SIGINT or SIGTERM, runs the `OnStop` hooks after the step in flight returns, and writes no migration once stopped. See `framework/docs/content/migrations.md`.

### Changed

- **On Postgres a CRUD update or delete locks its row when it reads the
  pre-image.** A second writer of the same row now waits at that read
  instead of at its UPDATE, so its audit pre-image and live data's old
  values are what the first writer committed.
- **Island updates keep the newest HTML per island.** Each SSE stream now has
  a mailbox instead of a buffered channel: a slow tab gets the latest HTML of
  each island rather than losing the newest push, and `DroppedUpdates` counts
  only a distinct island past 64 pending. Island updates still go out at
  once; only live data's batch frames wait out a window. The channels
  `Subscribe` and `ConnectSession` return are fed by a goroutine and
  coalesce the same way: an update arrives shortly after `PushUpdate`
  returns, not before, and two pushes to one island that land together
  may arrive as the newer one alone. Every frame on `/__gofastr/sse` carries an SSE `id:`.
- **Unified README, docs site, coding-agent onboarding, and scaffolds** into one consistent story: canonical `framework/docs/content/philosophy.md` and `get-started.md`, static-friendly `/components/` and `/headless/` browse directories, rewritten `/llms.txt`, `/llms-full.txt`, and `html2md` fenced-code/chart output, owner-scoped starter `posts` entity, and aligned auth/migration/CSS guidance.
- **`gofastr init` writes about 6 KB of agent onboarding instead of 166 KB.** `AGENTS.md` now holds the dev loop, where to look things up, ten rules and a one-row-per-need battery table; `CLAUDE.md` is `@AGENTS.md` on every template; the `gofastr-host` skill is 23 lines. `DESIGN.md` and the `.agents/` detail files are no longer written; full API reference lives in `gofastr docs` and each package's `agents.md` in the module cache. `gofastr agents sync` rewrites only the battery table between its markers; `gofastr init . --reinit` also refreshes the host skill and `CLAUDE.md` (keeping an existing `CLAUDE.md` other than `@AGENTS.md` unless `--force` is given). To move an older project onto the compact guide, delete `AGENTS.md`, run `gofastr agents init` and `gofastr init . --reinit` (add `--force` to replace an edited `CLAUDE.md` or header-less skill), and delete `DESIGN.md` and `.agents/` by hand. See `framework/docs/content/cli.md`.

### Fixed

- **`gofastr generate app --add` and `gofastr generate entity` refuse a project whose existing entities cannot be read back**, instead of treating the project as empty and writing as if those entities were never there. That covers an `Exposure` flag that is not the literal `true` or `false`, and a field key the app spec cannot hold, such as `WireName`. The error names the key and points to scratch generation.
- **`gofastr pack` and `--add` refuse an entity's `Exposure` written in a form they cannot read in full**, instead of reading it as unset. `CRUD: &off` or an `Exposure: headless()` helper came back with CRUD routes on, and an `Access` permission or `ReadScope` filter held in a variable or constant came back with no rule. So did a positional literal, a method call on a literal, and an entity config held in a variable. The error names the entity and the key; write the value inline (`CRUD: boolPtr(false)` or `new(false)`, string literals, named fields) or generate in a scratch directory. The client, SDK, CLI and endpoint generators never use `Exposure` and read past it, so a build does not fail on it.
- `ContentRow.Dense` now tightens controls in a served app. Its root rule sits in the kit cascade layer, where the theme's unlayered root tokens outranked it, so a dense row kept 44px controls on a mouse. The rule's values are now important.
- An open `ui.Menu` fills its trigger the way an open `ui.Dropdown` does, so a table's row menus show which row's menu is open.
- **Static export:** `--export-base` now rewrites poll, action and route-graph URLs; poll and action fetches are off on pages marked `data-cui-static`; anonymous widget `/state` is exported; and a page's own `og:` and `twitter:` tags replace the site defaults instead of repeating them. See `framework/docs/content/static-export.md`.
- **`gofastr init` no longer pins `gofastr` to the version of a CLI built from a checkout** (`+dirty` or a pseudo-version), which `go mod tidy` could not fetch.
- **`gofastr init --no-entity --db=<driver>` exits 2** like `--template=minimal --db=<driver>`, instead of ignoring `--db`.
- **The `main.go` that `gofastr generate` writes from an app spec exits on a malformed `.env`** instead of ignoring the error.
- **iOS no longer zooms into a focused form field on a phone in landscape or a tablet.** Most kit text controls kept 16px only below 768px wide, so an iPhone held sideways (932px) got 14px fields. Every text control now floors at 16px on a coarse pointer too, and at 16px even when a theme sets `Typography.Base` under 1rem; desktop fields stay 14px. New `style.TouchFloor`; see `framework/docs/content/ui-new-components.md`.

## [0.101.0] - 2026-12-17

**BREAKING.** Run `gofastr upgrade` to find the breaking changes that touch your app's code. v0.101.0 reworks the GoFastr website and component guides/starters, adds durable OAuth state replay protection, typed `ui.DataTable`, SPA GET forms, segmented `OneTimeCode`, collapsible `ui.Toolbar`, reload state persistence, and `battery/ai`, and hardens `X-Forwarded-Proto` / `X-Forwarded-For` proxy trust (with construction-time `TrustedProxies` validation, `setup.Config.TrustAnyForwardedHTTPS`, and RFC 3986 ASCII case-insensitive scheme handling).

### Added

- **`gofastr new component [slug] [--dry-run]`** scaffolds starter components wired to GoFastr's headless/UI conventions.
- **New headless & UI capabilities:** `headless.CopyButton`, segmented `headless.OneTimeCode` / `ui.OneTimeCode` (`headless-otp`), collapsible `ui.Toolbar` (`Collapsible: true`, `ToolbarGroup.Pin`, `headless.ToolbarPinHooks`, `headless-toolbar`), fractional `ui.Rating` displays (`RatingDisplayConfig.Icon`), `ui.SortableList` local/form modes and `SortableItem.Preview`, `ui.HeroConfig.Centered` / `HeadingLevel`, `headless.SelectionItem` and `ui.SelectionConfig` helpers (`CustomBar`, `Name`, `SignalName`, `SelectAll`, `Checkbox`, `RowCheckbox`, `Item`), `ui.LinkConfig.External`, `ui.GlobalSearchRows`, `interactive.SectionMenu` subgroups/group links/SSR current-path matching (`SectionItem.Subgroup`, `SectionGroup.Href`, `SectionMenuConfig.CurrentPath`, `NoPersist`), additional component/style config options (`CodeTabsConfig.Scroll`, `ComboboxConfig.EmptyText` / `PickerConfig.EmptyText`, `ActionListItem` description/disabled/external/separator, `Disabled` on `ColorField`/`OptimisticAction`/`PasswordInput`, `SearchInputConfig.Label`/`Value`, `TextAreaConfig.LabelHidden`, `ShortcutHintConfig.AlwaysShow`, `style.BelowMD`, `style.TextControlCSS` — see `framework/docs/content/ui-new-components.md`), `core/render` request-context helpers (`WithRequestPath`, `RequestPath`, `WithRequestQuery`, `RequestQuery`, `WithRequestEscapedPath`, `RequestURI`, `WithRequestOrigin`, `RequestOrigin`), `headless.ValidateRepeatedIcon`, and reload/history scroll, disclosure, and TOC state preservation.

### Changed

- **BREAKING: `ui.ActionListItem.Do` was renamed to `Action`.**
  Replace `ui.ActionListItem{..., Do: act}` with `Action: act`.
- **BREAKING: `ui.RatingDisplayConfig.Value` changed from `int` to `float64` to support fractional ratings.**
  Untyped integer literals still compile; convert typed `int` variables with `float64(score)`.
- **BREAKING: `ui.RatingInput` and `headless.Rating` now panic at render when a custom `Icon` contains an `id` attribute.**
  Custom rating icons repeat once per star/choice (and twice in a partial `ui.Rating` slot), so `id` attributes produce duplicate DOM IDs. Remove `id` attributes from custom SVG icons passed to `RatingConfig.Icon`, `RatingProps.Icon`, or `RatingDisplayConfig.Icon`.
- **BREAKING: `ui.Form` GET forms default to client-side SPA submission (`data-cui-spa`).**
  GET forms without `data-cui-rpc` now submit through the client router unless `NativeSubmit: true` is set; setting `NativeSubmit: true` alongside `SPA: true` or `data-cui-spa` panics at render.
- **BREAKING: `headless.Password` and `ui.PasswordInput` reveal buttons dropped `aria-pressed` and added four required `ui.*` i18n keys.**
  The reveal control now swaps its visible label (`Show` ↔ `Hide`) and accessible name (`Show password` ↔ `Hide password`) without `aria-pressed`. Update any CSS or test selectors targeting `[aria-pressed]`, and add translations for `ui.passwordInput.hide`, `ui.passwordInput.revealHide`, `ui.oneTimeCode.digit`, and `ui.toolbar.more` in translated catalogs checked with `i18n.CheckCatalog(..., i18n.Require("ui."))`.
- **BREAKING: `ui.OneTimeCode` switched from a single `ui.Control` `<input>` to segmented `headless.OneTimeCode` cells (`[data-hui-otp]`) backed by a canonical `[data-hui-otp-input]`.**
  Update tests or selectors that assumed single-input `ui.Control` markup.
- **BREAKING: `ui.DataTable` now takes Go records and typed columns.**
  Remove `Columns` and `Rows` from `ui.DataTableConfig`. Use [typed columns](framework/docs/content/ui-new-components.md#tables-from-go-structs) with `ui.DataTable(cfg, items, columns...)` or pass prebuilt rows to `ui.DataTableRows(cfg, columns, rows)`.
- **BREAKING: OAuth replay protection requires durable storage in production.**
  `EntityUserStore` supplies SQL replay storage automatically; custom user stores
  must set `OAuth2Config.StateStore` using `auth.NewSQLOAuthStateStore(db)` or
  another durable implementation. Store failures refuse callbacks, and evicting
  local cache entries no longer revives consumed state. See [Auth](framework/docs/content/auth.md#identity-linking--security-guarantees).

- **BREAKING: RPC-only island identities no longer request SSE.**
  Mark background push and presence slots with `data-cui-push`, or use
  `island.NewIsland(id, component).WithPush()`. Replace positional Go literals
  with `island.Island{ID: id, Component: component}` even for RPC-only islands.
  The offline connection
  banner still requests the stream. See [Reactivity](framework/docs/content/reactivity.md#4-sse-push).
- **BREAKING** Role resolution denies a present blank or non-string auth tenant. Pass a nonblank string ID to `handler.SetTenant`.
- **BREAKING** Disabled modules no longer run their HTTP middleware or fallback handlers. Keep mandatory middleware outside toggleable modules.
- An explicit `WithMCPControlGate` now also restricts control tool discovery and calls in development.
- **BREAKING: `ui.FilterToolbar.Action` and non-empty `ui.SearchInput.Action` now panic at render on URLs refused by `urlsafe.CleanAnchor`.**
  Matching `headless.Form`, `ui.Form`, and `ui.StepWizard`, malformed or unsafe developer-configured form actions fail closed at render instead of silently degrading to `action="#"`.
- **Standardized JSON media-type, body-limit, and auth-order responses across `core/a2a`, `framework/crud`, `battery/desktop`, and the harness web client.**
  `core/a2a` now checks `Config.Owner` (401) before media-type (415) and body-size (413) validation; `framework/crud` JSON routes and `battery/desktop` routes now accept RFC 6839 `+json` media types via `handler.IsJSONContentType`; and `battery/desktop` bridge/preferences and `framework/experimental/harness/client/web` now return HTTP `413` instead of `400` when a request body exceeds `bodylimit.MaxJSONBodyBytes`.
- **BREAKING: the generated `<table>_list` MCP tool refuses arguments it used to drop.**
  Its input schema now sets `additionalProperties: false`, and an unknown argument, a `Hidden` or `NoQuery` field's filter, or an operator the field's type refuses is an error instead of being ignored. A client that sent one used to get a wider, unfiltered page; it now gets no page. Send only the arguments the tool's schema lists. See [MCP tool arguments](framework/docs/content/query-dsl.md#mcp-tool-arguments) ([#1083](https://github.com/DonaldMurillo/gofastr/pull/1083)).
- **BREAKING: `battery/semantic` checks the bearer token before the body.**
  `POST /index` and `POST /query` answer 401 to an unauthenticated caller before the 413 and 415 checks, so a client without a token sees 401 where it used to see 413 or 415. Both routes now accept `+json` media types such as `application/vnd.api+json`, and the 415 message says so ([#1083](https://github.com/DonaldMurillo/gofastr/pull/1083)).
- **BREAKING: error bodies from `battery/semantic` and the `entityui` bulk, export, picker and record endpoints gain `code` and `success: false`.**
  They use `handler.ErrorBody` now, the shape the rest of the framework answers with: `{"error", "reason", "code", "success": false}`. A client that decoded them strictly into `{error, reason}` must allow the new fields ([#1083](https://github.com/DonaldMurillo/gofastr/pull/1083)).
- **BREAKING: the harness REST API answers an oversize command body with 413 `BodyTooLarge`.**
  It used to answer 400 `InvalidBody`. A client that retried or reported on the 400 must handle the 413 ([#1083](https://github.com/DonaldMurillo/gofastr/pull/1083)).
- **MCP SSE streams from IPv6 callers share one seat budget per /64.**
  Anonymous callers on the `core/mcp` notification stream are counted by `clientip`: an IPv4 address as is, an IPv6 address by its /64, and the forwarded address only when the peer is in `TrustedProxies`. Many clients in one IPv6 /64 now share the 16-stream cap; raise it with `Server.SetSSESeatCap` if they are separate users ([#1083](https://github.com/DonaldMurillo/gofastr/pull/1083)).
- **BREAKING: `X-Forwarded-Proto: https` now requires `TrustedProxies` in `middleware.SecurityHeaders`, `middleware.CSRF`, and `uihost` session cookies.**
  Spoofed `X-Forwarded-Proto: https` headers from untrusted peers are now ignored instead of minting HSTS or `__Host-`/Secure cookies. Behind a TLS-terminating reverse proxy, configure `AppConfig.TrustedProxies` (automatically propagated before default middleware), `SecurityHeadersConfig.TrustedProxies`, `CSRFConfig.TrustedProxies`, `uihost.WithTrustedProxies`, or set `Secure: true` / `CookieSecure: true`.
- **BREAKING: `ratelimit.ClientIP(r)` and `framework.AgentRateLimitKey()` drop their `trustXFF` bool.**
  With `true`, any client could pick its own rate-limit key by sending a made-up `X-Forwarded-For`. Both now read the header only when the TCP peer is listed in `AppConfig.TrustedProxies`; otherwise they key on the peer. See [Rate limiting](framework/docs/content/rate-limit.md#proxies-and-x-forwarded-for).
- **BREAKING: a `TrustedProxies` entry that is neither an IP nor a CIDR panics at construction.**
  This covers `AppConfig`, `uihost.WithTrustedProxies`, `island.WithTrustedProxies`, the `SecurityHeaders`, `CSRF` and `RateLimit` middleware configs, and `ratelimit.Config`. Before, a typo was dropped without a word, and each surface handled the empty result differently.
- **A request with `X-Forwarded-Proto: https` from a peer not in `TrustedProxies` logs a one-time warning** naming the peer and, if it is your proxy, `AppConfig.TrustedProxies` or `uihost.WithTrustedProxies` to list it in, since HSTS and Secure or `__Host-` cookies turn off without an error behind an unlisted proxy. The setup wizard's cookie now follows the same trusted-proxy rule, through the new `handler.IsHTTPS(r)` that your own handlers can call too. See [Security](framework/docs/content/security.md).
- **Reject ineffective `//gofastr:allow-file(<analyzer>)` directives and unwired `gofastr harness` flags.**
  `gofastr verify` now flags `//gofastr:allow-file(<analyzer>)` with `GOFASTR0004` (vettool analyzers only honor line-level `//gofastr:allow(<analyzer>)`), and `gofastr harness` now refuses the unwired `--auto-approve` and `--no-listen` flags with exit 2 instead of silently ignoring them.
- **Promoted `bodylimit`, `bom`, `mountpath`, and `settle` from `internal/` to `core/`.**
  Unmountable batteries (`auth`, `queue`, `relay`, `webhook`) and unmountable
  `core/` readers (`dotenv`, `markdown`, `yaml`) now call `core/bodylimit`,
  `core/bom`, `core/mountpath`, and `core/settle` directly, retiring all five
  unmount `apart` twins.
- **BREAKING: `uihost.WithAppIcon` is replaced by `uihost.WithAppIcons` + opt-in `framework/image.AppIcons`.**
  `framework/uihost` no longer imports `framework/image`, keeping heavy image
  decoders and the WebP encoder out of web apps that do not derive icons at
  startup. Pass `uihost.WithAppIcons(image.AppIcons(src))` (or
  `image.DeriveAppIcons(src)` for explicit errors) to keep single-source icon
  derivation, or pass a pre-rendered `map[int][]byte` for sizes 32, 180, 192,
  and 512 without importing `framework/image`.

### Security

- **BREAKING: `text/ping`, `application/csp-report` and `application/reports+json` POSTs are now forgeable cross-site writes.**
  `handler.IsForgeableRequest` admits the media types a browser posts with no form and no preflight, so `handler.RefuseCrossSite` and `auth.RejectCrossSiteForm` (the auth, admin and setup routes) answer 403 to them from another site. A hyperlink audit can no longer disable the second factor or sign a session out from a sibling subdomain. Leave an endpoint that must take those POSTs cross-site unwrapped.
- **`Sec-Fetch-Site` is read on every header line, in any case, and the strictest value decides.**
  `handler.IsCrossSiteRequest` took the first line only and matched it exactly, so `same-origin` on one line and `cross-site` on the next passed as same-origin. It reads every line and comma-separated token now. `handler.IsCrossOriginFetchMetadata` answers `cross-site` or `same-site` alone; `core/a2a` calls it instead of its own copy of the predicate.
- **The auth gate answers before shape checks, and a locale prefix no longer opens a gated route.**
  `framework/crud` write routes and `_events` answer the scope gate before the 415 and the no-bus 503. The `battery/service` gate judges the path the router dispatches, so `/<locale>/<gated>` stays behind the gate, and a server wrapper that rewrites the path (an alias or a mount) is judged by the path it wrote.
- **Auth hardening: refusals before limiters, bound verification links, second factor for OAuth links.**
  Mailed-token, 2FA and passkey routes refuse a request before their limiter counts it. `GET /auth/verify-email` and the OAuth callback get a 30/min per-IP floor (`EmailVerificationConfig.VerifyRateLimit`, `OAuth2Config.CallbackRateLimit`). A verification link is bound to the address it was mailed to: links mailed before this change are refused, ask for a new one. Linking a provider needs a session that passed the second factor. A password change or reset answers 500 when other sessions or mailed links could not be dropped.
- **`X-Forwarded-Proto` counts only when every line agrees, UI host paths are judged canonical, and span names are bounded.**
  A multi-line `X-Forwarded-Proto` whose lines disagree is not HTTPS. A request path with a dot or empty segment no longer reaches a screen. Page requests with NUL, CR, or LF in the decoded path return 404 before a truncated parameter can select a different record. A server action is judged on the canonical page path with its query and fragment left out, `RouteMatchMiddleware` reads the wire spelling a browser resolves, and server spans truncate the request method and path as the logs do.
- **`Start` refuses an idempotency claim shorter than a route's budget.**
  With `WithIdempotency`, the store's in-flight TTL must now outlive the longest deadline a route is enforced under (`Router.SetTimeout`, `SetRouteTimeout`), a group's own 404 and 405 handlers included, not only `RequestTimeout`; before, a retry could run such a handler a second time while the first was still running. `Router.LongestBudget()` reports that deadline. The check runs after the batteries registered their routes, on every host, and again after the start hooks of an interactive setup.
- **A trashed user is not signed in on the first boot either.**
  The `battery/auth` user store read the users table for `deleted_at` once, at `EnsureSchema`. A manager built before `Start` migrated never saw the column that boot added, so a trashed account kept signing in until a restart. An absent column is read for again within a second, and once the column is seen the filter never turns off.
- **Erasing a user removes the login-limit rows kept under a folded key.**
  The per-account login limiter stores a key too long or unstorable under its sha256, and the eraser matched the address as written, leaving those rows behind. `datexport.DataEraser.Spell` lets an eraser name the stored form of an identity, the user id included (`ratelimit.StoreKey` names this one).
- **BREAKING: `handler.Bind` no longer lets a JSON body write a field that only a `header`, `query` or `path` tag names.**
  `{"ID":"7"}` on `PUT /things/42` replaced the path id a route or a gate had already read. Such a body key is now an unknown field (400), at any depth and inside an embedded struct, and an MCP tool param that names one is refused the same way. Add a `json` tag beside the source tag to let the body replace the field.
- **`entityui` bulk and picker endpoints answer POST only and refuse cross-site requests.**
  `BulkHandler` ran bulk deletes on `GET` and on cross-site posts, and `PickerHandler` answered a bare `Origin: null` fetch. Both answer 405 (`Allow: POST`) to other methods and 403 to cross-site requests, before they read the body.
- **`entityui` gates before it inspects.**
  An anonymous caller could tell an editable relation field from an unknown one by the picker's 401 against 404, and trigger body parsing or the bulk check before the read gate. Omitted relation fields were searchable too. Both handlers run the read gate first, and the picker answers 404 for omitted relations.
- **A bulk request over trashed rows needs a signed-in caller on a public entity too.**
  On a `Public: true` entity with soft delete, an anonymous `POST _bulk` with `scope: "deleted"` restored rows, and its answer told an existing trashed id from a missing one. It answers 401 before it reads the selection.
- **A record a gate or `BeforeGet` refuses stays refused on every `entityui` surface.**
  Exports, bulk selections, app actions and drawer steps could still read it, exports with the unmasked `AfterGet` values. A trashed selection and a queued "every match" skipped `BeforeGet`, so a hidden trashed id answered differently from a missing one and hidden rows were counted in the digest and the count. Each now asks the per-record read gate and the `BeforeGet` and `AfterGet` hooks.
- **`Scope.CrossOwnerRead` stays read-only in `entityui`.**
  A caller holding it could run bulk or record app actions on another owner's rows and saw the write controls on their record screen. Writes and write controls enforce the write-owner scope.
- **`entityui.RecordHidden` checks both hooks on live and trashed rows.**
  Records hidden only by `BeforeList` (live) or only by `BeforeGet` (trashed) were reported visible, which exposed audit snapshots.
- **Create-screen `?prefill_` ignores `Image` and `File` fields.**
  A crafted link could put an external download link or a tracking image into a signed-in create form, and drop `required` from a file input.
- **The `entityui` export refuses `?saved=`.**
  `_export.csv?saved=<id>` accepted and ignored the parameter and exported every readable row, wider than the saved view. It answers 400 now.
- **`core/a2a` streams end when the caller's scopes change.**
  An SSE task stream opened under broader scopes kept delivering updates after the credential narrowed. Each event and keep-alive now re-checks the scope set, as it re-checks the owner and tenant.
- **`core/a2a` push-URL refusals name no internal address.**
  Registering an internal push URL echoed the resolved IP or internal host from the network guard, which served as a resolution oracle. Every registration path now answers one fixed message.
- **`core/a2a` refuses a cross-site browser post whose Origin is not on the allow-list.**
  A POST with `Sec-Fetch-Site: cross-site` or `same-site` and no `Origin`, or with a scheme-downgraded same-host `Origin` beside an unrelated allow-list, ran the owner check and the method. `ServeHTTP` answers 403 first: every `Sec-Fetch-Site` line is read, and under those values the single `Origin` must itself be on `AllowedOrigins`.
- **`core/a2a` push clients carry no cookie jar.**
  A supplied `PushOptions.Client` with a `CookieJar` saved one push receiver's cookies and sent them on another owner's delivery to the same host. The guarded client clears the jar.
- **BREAKING: `/a2a` refuses `framework/embed` grants.**
  A grant minted for a third-party iframe authenticated to `/a2a` as the embedded user and ran its skills. `WithA2A` answers 403 (`Cache-Control: no-store`, JSON-RPC `-31403`) before dispatch, as `/mcp` does. Send a session or an API token instead.
- **A refused caller cannot list an entity's A2A operations.**
  An invalid or missing `operation` sent to a derived `entity.*` skill returned the full operation list in the rejection text. The skill checks the caller's MCP gate first and lists only what that caller may call.
- **`core/acp` treats a permission choice the agent never offered as cancelled.**
  A client could answer `allow-always` when only `allow-once` was offered, and get it.
- **`core/acp` errors stay inside.**
  A failing `Authenticate` callback or a wrapped `ErrSessionNotFound` echoed raw Go error text, DSNs included, over JSON-RPC. Both return fixed messages.
- **`battery/webhook` deliveries never follow a redirect.**
  A subscriber could answer 307 to forward the signed payload and the signature headers to another host, whenever the app supplied an `Options.HTTPClient` without a `CheckRedirect` or on scoped owner and tenant webhooks. Such a client, and every scoped subscriber's client, now stops at the 3xx.
- **Webhook signature verifiers refuse repeated header lines.**
  A second `X-GoFastr-Signature`, event or delivery-id line, a timestamp header that disagrees with the signed `t=`, or a newline in an event id passed verification. `VerifyRequest`, `TimestampedVerifier`, `SignatureFormat.Verify` and `HMACSHA256Verifier` refuse them.
- **`webhookapi` refuses a forgeable cross-site write before any middleware runs.**
  A sandboxed frame posting `Origin: null` with no Fetch Metadata could rotate a secret, queue a test send or replay a delivery, and spent the limiter's budget first. The routes answer 403 before `Config.Middleware`. A host that lets a sandboxed frame post non-JSON bodies to these routes must send JSON.
- **A failed webhook delivery stores a clean error.**
  A hostile endpoint's TLS certificate names, or a transport error, put control bytes, NULs or a subscriber credential into `Delivery.LastError`. Stored errors are scrubbed and redacted.
- **`battery/relay` refuses a response with two `Content-Type` lines.**
  The relay checked the first line and forwarded both. Browsers render the last, so `text/plain` followed by `text/html` (or `image/png` followed by SVG) rendered active content on the app's origin. A bodied response with several `Content-Type` lines is a 502.
- **`battery/relay` reads `Link` values as RFC 8288.**
  A `<` inside a quoted `title` hid the next cross-origin target from the same-origin filter.
- **`battery/relay` drops trailers both ways.**
  Request trailers carried `Cookie` and `Authorization` to the upstream past the header stripping, and response trailers carried `Set-Cookie`, `Clear-Site-Data`, HSTS and a cross-origin `Link` to the client.
- **`battery/relay` reads every `Location` line and scrubs what it logs.**
  A 302 with an empty first `Location` and a second one bypassed the redirect refusal. Any non-empty line is a 502 now, and the logged location drops control and bidi bytes.
- **`battery/relay` keeps the sanitized query.**
  `Rewrite` copied the raw inbound query back over the reverse proxy's sanitized one, so semicolon-delimited and malformed parameters reached the upstream.
- **`battery/rtc` binds a peer id to the user that joined with it.**
  Another signed-in user could join with a participant's active `PeerID`, evade `MaxPeers`, evict them and receive their signals. That join is refused with 409 (close 4409).
- **`battery/rtc` checks `Origin` before `Authorize`.**
  A cross-origin request, or one with two `Origin` headers, ran the host's authorize hook and the room checks before the upgrade refused it. It answers 403 first.
- **`battery/notify` screens what it hands the mail sender.**
  `EmailChannel` forwarded control or invisible bytes in the subject, in attachment names and types, and in `Resent-*` and `Return-Path` headers. These are refused with `notify.ErrUnsafeHeader`.
- **`battery/notify` logs no forged lines.**
  `LoggerChannel` wrote `Notification.Type` unquoted and unscrubbed, and its recover points formatted panic values raw. Both are scrubbed.
- **BREAKING: `battery/log` MCP tools need a platform admin.**
  A tenant-scoped `admin` could read every tenant's server logs and change the process-wide log level through `log_recent`, `log_filter`, `log_metrics` and `log_set_level`. The default gate refuses a caller with a tenant; set `Config.MCPGate` to admit one.
- **`battery/log` keeps its gate in dev when the host enabled MCP itself.**
  With `EnableMCP: true`, `GOFASTR_DEV=1` and `AllowMCPMutation` off, the read tools answered anyone. They keep the admin gate. When dev turned MCP on, all four tools are marked dev-implied, so a non-loopback bind withdraws `log_metrics` with the rest.
- **`email.LogSender` and `email.RedactBody` see through obfuscation.**
  A zero-width space or a NUL inside `token=` or `Bearer`, a padded sensitive header name, a credential in `Subject`, or one behind a `#` fragment wrote a live secret into the dev log. Unsafe codepoints are stripped before bodies are redacted and header names matched, and `Subject` and `#` fragments are redacted.
- **`battery/email` refuses encoded words that hide control characters.**
  CR, LF, ANSI escapes or bidi overrides inside an RFC 2047 encoded word reached mail headers and attachment names. `buildMessage`, `ValidateAddress` and `ValidateHeaders` decode the word first and refuse the message; an unsupported charset is refused too.
- **BREAKING: `email.ValidateAddress` and `SMTPSender.Send`'s `From` accept one mailbox.**
  RFC 5322 group syntax (`"admin@corp.com": attacker@evil.test;`) and comma-padded lists passed as one address and spoofed a display prefix in `From:`. Pass a single mailbox.
- **`framework/cron`, `framework/event` and `framework/outbox` scrub recovered panics.**
  A panic value, or a stored `last_error`, could carry CR, LF, ANSI escapes or bidi bytes into `OnError`, the returned error, the logs and `ListDeliveries`. They pass through `textsafe.Recovered`, and a consumer panic is stored as a type-only error.
- **`queue.MemoryQueue.ReplayJob` fences concurrent replays.**
  Two racing replay requests both read the same dead job, enqueued two copies and both reported `true`. One caller re-enqueues it now, as `DBQueue` and `RedisQueue` already did, and a replay that fails or panics leaves the job replayable.
- **`battery/queue` worker, gate and scheduler logs scrub job metadata and errors.**
  A job id, type or schedule id, or a handler error, with newlines, ANSI escapes or bidi bytes was logged raw.
- **A static export writes no `llm.md` for a gated screen.**
  Policy-blocked and policy-redirected screens still got `<path>/llm.md`, which exposed private dynamic route ids in `llm-pages.md`, `Result.Assets` and `service-worker.js`, and old files survived a rebuild.
- **A static export omits a widget scoped to pages it does not export.**
  A widget scoped with `.Pages`, `.PagesPrefix` or `.PagesMatch` to gated or excluded routes was still listed in `/__gofastr/widgets.json`, its chrome and `style.css` were written, and it was precached. Page-scoped widgets that match no exported page are left out.
- **A static export rebuild prunes a newly gated widget's files.**
  Widget chrome, locale copies included, stayed on disk after the widget or its page became gated. Generated widget assets are tracked by the prune manifest.
- **A static export's `gofastr-routes` lists only exported routes.**
  Every exported page and `404.html` embedded the full route table, stealth `decide.NotFound` routes, blocked routes and `ExcludeRoutes` entries with their loading HTML.
- **An embed stream re-verifies its origin and config on each recheck.**
  An open embed stream (`/__gofastr/sse`) stayed open after its origin was revoked from `OriginSource` or the lookup began to fail, and a host without resolvers installed no principal check. `Host.Middleware` installs one on every grant request.
- **Embed middleware refuses a cross-origin or `null`-origin grant request.**
  A foreign origin, a sandboxed `Origin: null` frame, or a request with two `Origin` headers could execute routes behind `Host.Middleware` with a leaked `X-Gofastr-Embed` token. `Host.Middleware` checks `Origin` against the request host and answers 403.
- **Embed middleware and `RequireScope` refuse a smuggled grant header.**
  A leading empty `X-Gofastr-Embed:` line hid the second line from `Header.Get`, so the request passed with its cookies intact, and two grant lines were accepted. Both surfaces read every line: 401 in `Host.Middleware`, 403 in `Host.RequireScope`.
- **A whitespace-only tenant id fails closed.**
  `tenant.SetTenantID`, `tenant.GetTenantID`, `ApplyTenantFilter`, `InjectTenantID`, `TenantMiddleware` and `ResolveMiddleware` passed `" "` or `"\t"` through as a tenant value. A blank id is the empty tenant now: it gets the empty-tenant predicate and is stripped from writes.
- **`localapp` reads `identity` the way it reads `secret`.**
  A symlink at `<dir>/identity` was followed and its contents taken as the local owner id. The file is opened owner-only, without following a symlink, and size-capped.
- **A blank owner id is no owner.**
  `localapp.Extractor` returned `("", true)` for a context user with an empty id, and `owner.Get` passed a `nil` or blank extractor answer through as an authenticated owner. Both answer `(nil, false)`.
- **A name too long keeps the extension that passed the upload allow-list.**
  `upload.SanitizeFilename` cut a name longer than 1,020 bytes at the front, so `aaa…a.php.png` passed the `.png` check and was stored under `.php`, `.svg` or `.html`. It keeps the trailing bytes now.
- **`upload.SanitizeFilename` emits no `..` and no hidden dotfile.**
  A dot landing on the 255-byte boundary produced `..png`, and a leading space before a dot (`" .htaccess"`) produced `.htaccess`.
- **BREAKING: `upload.ServeHandler` forces more stored files to download.**
  A file whose bytes are an SVG, whatever its name, or an archive, WebAssembly, PostScript or an executable binary, or whose name ends in `.js`, `.sh`, `.exe`, `.php`, `.shtml`, `.zip` and the like, was served inline with its own type, which runs script on the app's origin. These answer `application/octet-stream` with `Content-Disposition: attachment` now. An app that serves uploaded scripts, modules or archives inline on purpose needs its own handler.
- **`file.ProcessFileField` does not label markup from the file's name.**
  Unknown binary bytes named `.svg` or `.xml` were stored as `image/svg+xml` or `application/xml`. They stay `application/octet-stream`.
- **`AllowTypes` runs before the image is parsed.**
  `ProcessFileField` checked the sniffed type only after `StripMetadata` had decoded the image, so a disallowed format still reached the decoder.
- **BREAKING: a `FileField` URL allows `http`, `https` and relative paths only.**
  `FileField.Validate` refused three schemes by name, so `file:`, `blob:`, a protocol-relative `//` URL or a leading `\` was stored. `URL`, `StorageRef` and every variant's `StorageRef` are checked on `FileField` and `ImageDerivatives`.
- **`ImageDerivatives.Validate` refuses control and invisible runes in `BlurHash`.**
- **`image.Open`, `OpenFS` and `DecodeBytes` stop at `MaxSourceBytes`.**
  The cap applied on some decode paths only. A larger file was buffered whole before it was decoded.
- **A long image name mints no hidden or reserved rendition file.**
  Cutting a long base name at the front produced a key that starts with a dot or with a reserved Windows device name (`CON`, `NUL`), which `LocalStorage` could not write.
- **`battery/print` runs the access policy before it reports PDF rendering as not configured.**
  `GET …/pdf` answered 501 on an app without a `PDFRenderer` before `admit` ran, which let anyone probe print routes. A refused caller gets 401 or 403 first.
- **`battery/sitesearch` indexes only pages an anonymous visitor may open.**
  A gated screen whose policy answers a sign-in prompt (`RenderAlt`) had its route and the prompt's content indexed for everyone. The index now holds routes whose anonymous policy is `DecisionAllow` only.
- **`storage.MemoryStorage` refuses malformed keys like the other backends.**
  `..`, an absolute path, `a//b`, a backslash, a control byte or an empty key was accepted in memory, and `upload.ServeHandler` answered 404 where the other backends answer 400. Every operation runs `DefaultKeyValidator` now.
- **`battery/semantic` limits failed bearer guesses per client address.**
  Ten failures in 15 minutes lock that address out for 30 minutes (429 with `Retry-After`), with IPv6 collapsed to `/64` and an untrusted `X-Forwarded-For` ignored. The lock is checked before the credential is compared.
- **`core/query` column slots cannot form an SQL comment.**
  Scrubbing a column, `SET` or `RETURNING` slot stripped spaces and delimiters after each other, so `name -;- drop` came out as `name--drop` and `name / * x` as `name/*x`. Comment markers are stripped outside double quotes now, and a quoted identifier such as `"a--b"` stays as written.
- **BREAKING: `Order`, `OrderPinNulls`, `OrderTerm` and `Cursor` accept a column name only.**
  A sort or cursor slot took a raw expression. `CASE WHEN … END` sorted rows by a predicate over a hidden column, `"id", secret` added a column, and `1=1 OR id` ran as written. Order and cursor slots keep a plain, dotted or quoted identifier, quote every keyword (`TRUE` included) and drop everything else. Sort by an expression through a column the entity declares.
- **A forged or truncated cursor is a 400.**
  `pagination.DecodeCursor` accepted `null`, `{}`, a missing or `null` value, an unknown key or a repeated field and returned empty strings, which widened a keyset query to the whole table (`WHERE id > ''`).
- **`?sort=` refuses a `schema.JSON` column.**
  On Postgres the sort was a 500, on SQLite it ordered raw JSON text. It is a 400 now, under the column's Go and wire names.
- **An `entityui` list sorts and selects columns inside the shown set.**
  `?sort=` could reorder rows by an omitted, unshown or JSON column, and `?cols=` or a saved view could bring back an excluded title column. Both stay inside the list's offered columns.
- **A relation the caller cannot read is left out of every `entityui` list query.**
  The list cell muted the foreign key, yet `?f_<col>=`, `?filter=`, the relation filters and `?sort=` still read it and answered questions about the related rows. Unreadable relation columns are excluded from facets, DSL filters, filter rows, QueryBox fields and sorts.
- **Saved views are parsed against the caller's readable fields.**
  A caller who could not read a relation's target saved a filter on its foreign key, and the saved-view tab badge rendered `COUNT(*)` for it, the oracle the list query closed. A saved view that names a relation the caller cannot read is refused on save (400), reported stale on open and given no tab count.
- **BREAKING: the `entityui` Deleted view needs a signed-in user on a public entity too.**
  On a `Public: true` entity with soft delete, an anonymous caller could read trashed rows through `?view=deleted` and restore or purge them through `_restore` and `_purge`. The view, its tab count and both handlers answer 401 to anonymous callers, as `framework/crud`'s `?trashed=true` already did.
- **`entityui` stats and charts refuse a `NoQuery` column at runtime.**
  `StatValue` summed a `NoQuery` column, group charts published its distinct values and the raw foreign keys of unreadable relations, and `Count*` took a `where` that probed them. These answer `—`, an empty slice or `false`.
- **BREAKING: every session-authenticated auth route refuses API tokens and embed grants.**
  An API token or embed grant sent beside a browser session cookie called `/auth/accounts`, `/auth/unlink/{provider}`, the 2FA routes, the passkey routes, the OAuth link route and the verification routes as the signed-in user, and a session from before the account enrolled a second factor could disable it. These routes need an interactive session that passed the second factor when the account has one. Drive them from a browser session.
- **A soft-deleted user reaches no account route.**
  `SessionMiddleware` stopped resolving the user, but `/auth/accounts`, `/auth/unlink`, the 2FA routes and `/auth/passkey/list` still took the cookie's session, a pending second-factor cookie could finish `/auth/2fa/challenge`, a pre-delete password-reset link still wrote the row, and a credential minted just before the delete was not rolled back. Those routes verify the user still exists, and the store's password and verification methods skip a trashed row.
- **BREAKING: `/auth/me` and `/auth/logout` act on the caller's own session only.**
  With another principal's JWT or first cookie beside a victim's cookie, `/auth/me` read the victim's profile and `/auth/logout` revoked the victim's session. Both refuse API tokens and embed grants (401) and act only on sessions the context principal owns. Drive them from a browser session.
- **The roles and the name of a trashed user stay put.**
  `UpdateRoles`, `SetUserRoles`, `UserName` and `SetUserName` read and changed soft-deleted rows, and passed an unstorable id to SQL. All four answer `auth.ErrUserNotFound`.
- **A refused login, register or password request spends no rate-limit budget.**
  A POST with an undecoded `Content-Type` (`text/plain`), or a password change with no session, was counted against the shared per-IP limiter before its 415 or 401, so invalid requests could lock a visitor's address out of `/auth/login`. Each route refuses first.
- **`auth.RequireAuth` clears the second-factor assurance when it binds a JWT.**
  Inside `SessionMiddleware`, a request carrying a 2FA-verified cookie and a Bearer token kept the cookie's assurance after the session was revoked, so `RequireTwoFA` still passed.
- **The harness control gate refuses several `Origin` headers.**
  An empty or allowed `Origin` line followed by a foreign one passed the REST, WebSocket and MCP HTTP gate, which read the first line only. Several `Origin` lines, or an empty one, are a 403.
- **The harness REST server gates every path.**
  A rebound `Host` or a foreign `Origin` on an unknown `/v1/*` path, or on a dot-segment path, got the mux's 404 or a redirect with no `Cache-Control: no-store`. The Host, Origin and token checks now run ahead of the mux for every path but exactly `/v1/handshake` and `/v1/health`, so an unauthenticated unknown path is a 401.
- **A revoked token closes an open harness WebSocket at once.**
  The socket kept receiving live events until the 10-second idle check. The token is verified again before every event.
- **A harness MCP `POST` answers 401 when its token is revoked mid-call.**
  A blocking `wait=turn` call still returned 200 with the agent's output. The revocation cancels the running turn as well.
- **`Mcp-Session-Id` is cut at the first control byte.**
  Only CR, LF and NUL were cut, so ESC, BEL and DEL passed into a response header.
- **The harness token prompt scrubs the mint description.**
  An attacker-influenced description could put ANSI escapes, a fake code line or a bidi override into the terminal confirmation.
- **BREAKING: a duplicate `CallID` cannot take over a permission prompt.**
  `multiplex.Mux.Subscribe` overwrote the pending channel, so a second call with the same id stood in for a human approval, and an owner who unsubscribed first left a stale prompt behind. The unsubscribe a subscription returns is bound to its own pending entry, and a rejected duplicate gets a no-op. `engine.AnswerRouter` has the one `Subscribe` method now: its callers take the returned unsubscribe func instead of calling `Unsubscribe`.
- **Harness secrets stay inside the repository root.**
  A symlink in a cloned repository could load credentials from above `.git`, and remembered key consents followed a symlinked directory instead of the repository's real path.
- **Quiet mode sees through quotes in `Grep` and `Glob` arguments.**
  A double quote in a `Grep` word, or a backslash in a path, hid an outside path from the check. Root-relative and drive-relative paths are refused.
- **Quiet-mode Bash checks the flags it used to skip.**
  Quoted `git branch` flags, `grep -if/etc/passwd`, `find -files0-from=` and `cat {.,..}/secret` ran without a prompt.
- **A literal `Deny` rule matches every path to the file.**
  `./x`, `sub/..`, an absolute path or a symlink to the denied file bypassed the rule and could fall through to a quiet-mode allow. `Allow` rules are not widened.
- **A harness export replaces its file atomically.**
  `ExportBundle.Write` opened a predictable `OutPath.tmp` with truncation, so a symlink planted in a shared directory redirected the write.
- **A maintainer export redacts harness tokens.**
  Two-part control tokens, and uppercase emails or hex tokens, stayed in `events.jsonl`.
- **The harness stream cap covers tool-call headers.**
  `ToolUseStart` ids and names were not charged to the per-turn byte cap, and an invalid `ThinkingDelta` broke the history that followed.
- **A bad frame on a harness WebSocket is refused before its payload is read.**
  A bare continuation, a binary frame or a text frame inside an open fragmented message was read up to its declared 4 MiB before the socket closed.
- **BREAKING: `core/netguard` refuses more spellings of an internal target.**
  An outbound URL, or a `Signature-Agent` URL, written as a trailing-dot internal name (`metadata.google.internal.`), a Unicode look-alike (`ｌｏｃａｌｈｏｓｔ`), an IPv6 literal with a zone id, or a decimal, octal, hex or short IPv4 literal (`2130706433`, `0177.0.0.1`, `0x7f000001`, `127.1`) passed `CheckOutboundURL`, `ResolveGuard` and the web-bot fetch check. `netguard.ParseHostIP` parses each spelling and `netguard.CheckHostLiteral` applies it at every check: an internal target is refused before DNS, an address with a leading-zero part (`010.0.0.1`) is refused as ambiguous, and only a plain IP literal skips the lookup, so a legacy spelling that parses as public (`0xdeadbeef`) is still resolved through the guard. A `ResolveGuard` that reaches `localhost` or `*.internal`, or whose resolver answers nothing, fails closed. A public target spelled any of these ways is still allowed.
- **`netguard.IsInternal` classifies local-use NAT64 and SIIT addresses.**
  An address in `64:ff9b:1::/96` or `::ffff:0:0:0/96` that carries loopback or link-local passed as public. It is judged by the IPv4 address it carries.
- **`netguard.OriginAllowed` reads one non-empty `Origin` line that is an origin.**
  Two `Origin` lines, an empty one followed by a foreign one, or a value such as `//app.example`, `javascript://app.example` or `https://app.example/evil` passed the same-host match that the WebSocket, MCP, A2A, UI host and harness guards use. An empty `Origin` line and a value carrying `?` or `#` are refused too.
- **Web-bot signature dictionaries keep the last duplicate key.**
  A repeated key in `Signature`, `Signature-Input` or `Signature-Agent` was read first-wins here and last-wins by an RFC 9651 intermediary.
- **A web-bot signature needs a host and a real window.**
  `@authority` and `@target-uri` verified against a hostless request, and a signature whose `expires` was not after `created` verified inside the clock-skew window.
- **A trailing dot no longer multiplies a site's fetch slots.**
  One slow site could take all eight global fetch slots by spelling its subdomains with a trailing dot, which starved other agents into 503. Per-site bucketing strips the dot.
- **A WebSocket upgrade needs one key and one version.**
  Duplicate `Sec-WebSocket-Key` or `Sec-WebSocket-Version` headers, or CR, LF or non-canonical padding bits in the key, made the server and a stricter proxy read the handshake differently.
- **A bad WebSocket frame is refused before its payload is read.**
  A reserved opcode, a misordered continuation, or a fragment chain past `ReadLimit` was detected only after the bytes were read.
- **A gated MCP App's resource and listings are gated too.**
  `mcp.Server.RegisterApp` ran the handler's gates on `tools/call` only, so a caller the gate refuses could read the app's `ui://` widget HTML through `resources/read`, list the resource and the tool, and receive `list_changed`. The gates cover the resource, both listings and the notification now. A host that fetched a gated app's widget before signing in sends its credentials first.
- **Dev-implied MCP control tools withdraw with the rest.**
  `app.MCP.UnregisterDevImpliedTools()` left `app_module_enable` and `app_module_disable` registered and callable with no gate, and let them register again later. They are marked dev-implied now. Tools from an explicit `WithMCPControl()` stay behind their gate.
- **MCP control tools keep a store error inside.**
  A module-store write failure came back over JSON-RPC as `-32602` with the raw database or file error. It is logged on the server and answered `-32603 "internal tool error"`. An unknown module or a dependency refusal stays `-32602`.
- **BREAKING: a `RequestView` that answers `nil` serves an empty OpenAPI document.**
  `core/openapi` fell back to the full, unfiltered spec on every gated surface (`Handler`, `GatedHandler`, the docs page and its spec) for a caller whose view resolved to nothing. It answers an empty document now. A hand-written `RequestView` that returned `nil` to mean no filter returns the base spec itself.
- **A gated OpenAPI refusal is not cached.**
  `GatedHandler` sent its 404 without `Cache-Control: no-store`, unlike `Handler` and `DocsHandlerWith`, so a shared cache could keep one caller's refusal for another.
- **A hidden input field stays out of the OpenAPI document.**
  An `SDK: true` GET or DELETE custom endpoint published `Hidden: true` fields of its `InputSchema` as query parameters, and copied a hidden field's enum onto path parameters.
- **A filtered `/openapi.json` leaves out relations the caller cannot read.**
  A caller denied the target entity still got its name in the readable entity's `?include=` description and read schema. The entity's own foreign-key column stays.
- **BREAKING: a filtered `/openapi.json` lists only operations the caller can invoke.**
  The per-request view filtered entities by read access only, so an anonymous caller or a read-only token saw write, batch, bulk, picker, state-transition and custom-endpoint operations it could not call. An unfiltered `WithPublicOpenAPI` spec is unchanged.
- **A `GetConfigForClient` callback cannot lower the TLS floor.**
  A callback that returned a lower `MinVersion`, or no `CipherSuites`, let a TLS 1.2 client complete a handshake on a TLS 1.3 listener and negotiate a cipher the config had dropped. The configured version and ciphers hold on every config the callback returns.
- **JSON well-known endpoints set `nosniff` themselves.**
  `/.well-known/api-catalog`, `/.well-known/oauth-protected-resource` and six other JSON discovery endpoints relied on the default middleware for `X-Content-Type-Options: nosniff`, so `WithoutDefaultMiddleware()` dropped it.
- **The runtime refuses a cross-origin `X-Gofastr-Location`.**
  A navigation partial could point the browser at `https://evil.example`, `//evil.example`, `/\evil.example` or `javascript:`. On a page with an outlet layout the envelope navigator fetched the attacker's URL and swapped its HTML into `<main>`, and both navigators recorded the off-origin URL as the current path. Both stop before they touch history or fetch.
- **BREAKING: credentialed runtime fetches refuse redirects.**
  A 3xx from `/kiln/tool/<tool>`, a desktop bridge call, the embed grant refresh, a page partial fetch or `/__gofastr/action` was followed with the `X-CSRF-Token`, window or embed grant header attached, and a 307 or 308 replayed the POST body. These fetches pass `redirect: 'error'`. An endpoint that answered them with a redirect answers with a document or `X-Gofastr-Location` instead.
- **A `GET` or `HEAD` RPC sends no CSRF token.**
  `data-cui-rpc` attached the page's `X-CSRF-Token` to safe reads, which exposed the token wherever a redirected `GET` went.
- **An intercepted SPA or JSON form submit follows a same-origin `resp.url` only.**
  A redirect from the form's handler to a CORS-enabled foreign origin moved `location.assign` off-site.
- **Locale-switch links fall back to `/` on an unsafe path.**
  `/es//evil.example`, `/es/\evil.example`, `/es/%2F/evil.example` or `/es/..` made `ui.LanguageMenu` emit unsafe alternate links and made the runtime write `href="//evil.example"` into one, an open redirect on click. The server menu and the runtime accept a safe relative path only.
- **`X-Gofastr-From` is a safe relative path or nothing.**
  `/\t/evil.example`, `/%2F/evil.example`, `/%5Cevil.example`, a CRLF or a `..` segment passed the overlay origin's prefix check and reached `OverlayOriginFromContext`, which feeds the post-save return URL.
- **Route params and pattern paths drop what cannot be routed.**
  A backslash, a `.` or `..` segment, CR, LF or NUL in a URL parameter reached `Match.Param`, `Match.Path`, the `route.path` signal and `PatternPath`, which built `//evil.example` and `/docs/../edit`. Each is cut at the first such byte, by one rule the HTTP router's `Param` shares. A screen that relied on a literal backslash or a lone `.` in a parameter must encode it otherwise.
- **Role-gated sidebar items are filtered on every render path.**
  With `SetRolesExtractor` installed, `Sidebar.Render()`, `SidebarBody` and the drawer slot's `Render()` skipped the filter and sent a link such as `/admin/billing` to viewers without the role.

- **BREAKING: Go 1.27.5 and `golang.org/x/net v0.65.0` are the minimum floor.**
  `go.mod` and `battery/print/chromepdf/go.mod` now declare `go 1.27.5` and
  `golang.org/x/net v0.65.0` (with `golang.org/x/crypto v0.61.0`), clearing
  GO-2026-7037, GO-2026-7038, GO-2026-7039, GO-2026-7049, GO-2026-7051, and
  GO-2026-7052 in `net/http`, `encoding/json`, `mime/multipart`, and
  `golang.org/x/net`. With default `GOTOOLCHAIN=auto`, Go downloads 1.27.5;
  with `GOTOOLCHAIN=local`, install Go 1.27.5 first. `gofastr init` now writes
  `go 1.27.5`.

### Fixed

- **A panic with a cyclic value no longer kills the server.**
  `middleware.Recovery`, Timeout's late-panic log and the `battery/log`
  recovery middleware formatted the value with `fmt.Sprint`, which
  recurses forever on a map that holds itself and dies with a fatal stack
  overflow. They now log it with `textsafe.Recovered`, which writes the Go
  type, such as `<map[string]interface {}>`.
- **`textsafe.Recovered` keeps the message of a wrapped error.** It walked
  every value 8 levels deep before formatting it, so three or more
  `fmt.Errorf` wraps, or the `*url.Error` from a failed `http.Client.Get`,
  logged only the Go type. It now walks each error in the `Unwrap` chain
  8 levels deep as a layer of its own, on chains up to 64 errors long, and
  calls `Error()` or `String()` when no layer holds a cycle. An error that
  holds cyclic data, or more than 65,536 pointers, maps, slices, structs and
  unwrapped errors, still logs as its Go type. An `Error()` or `String()` that calls itself without end,
  with no cycle in its data, still crashes, as it does under `fmt`.
- **`battery/mdns` no longer misses a name conflict when the OS is slow to list interfaces.**
  The responder read every interface's addresses on each incoming packet, and on Windows that took longer than the probe window. It reads them once before probing and then at most every 5 seconds.
- **A peer that moves to another replica always displaces its old seat.**
  `battery/rtc` stamped a join's seat `Order` from the wall clock, so two joins in one clock tick, or skewed replica clocks, dropped the displacement. The Order now comes from a monotonic counter and is lifted above every seat that peer already holds.
- **The WebSocket Close status reaches the peer after a refused frame.**
  `core/stream` wrote its Close frame and closed the socket with the offending frame's bytes unread, and the reset that follows discarded the Close frame on Windows. It now half-closes and drains up to 64 KiB within 20 ms before closing.
- **On Windows the dev CSRF key directory and the harness permission rule directories are owner-only.**
  Both were created with `os.MkdirAll` and a Unix mode, which leaves the inherited ACL in place on Windows. They now go through `fileperm.MkdirPrivate`.
- **The Windows process-module probe reads a planted file's identity.**
  `probeFileIdentity` was a stub that reported none, so the parent gave up on P3 before it reached the backend. Windows still never conforms: the probe bodies report the stub backend as before.
- **`gofastr dev` stop waits for the app to exit on Windows.**
  `KillServer` asked the process for signal 0 and waited for `os.ErrProcessDone`, which Windows never answers with, so every stop ran out its whole grace period. The exit check now asks the Windows process handle.
- **On Windows, `gofastr dev` ends the app and every helper it started when the dev server dies.**
  The tie to the dev loop was a Linux-only parent-death signal, so a killed dev server left its app running. On Windows it is a Job Object now.
- **On Windows, `semantic query` and `stats` fail when the state directory sits under a regular file.**
  Windows answers "not found" where Unix answers "not a directory", so the read-only commands printed an empty result instead of failing. They walk the ancestors and fail now.
- **On Windows, generated app-spec file names and `gofastr audit deps` paths use `/`.**
  Both carried the OS separator, which differed from every other generated file and from the documented names.
- **The harness closes its daily log file when the command ends.**
- **The complexity gate scores a tree with an unstaged deletion, and builds from a cache that lacks `@v/list`.**
  `scripts/gocognit.sh` failed on a tracked Go file deleted from the working tree but not yet staged; it leaves that file out now, as the hook's gofmt step does. A module cache holding gocognit's `.mod` without `@v/list` (Go drops that write's errors) is read through a proxy holding the one list file, with checksum checks still on.
- **`gofastr repolint` reports a `cmd/` that is a regular file on Windows too.**
  Windows answered "not found" where Unix answers "not a directory", so the check saw no commands to lint. `primitives prove` also builds its `mutate` helper with the name Windows needs.
- **The hooks run `scripts/coverage-floors.sh` through its shebang.**
  A bare `bash` on `PATH` can be another bash (WSL's launcher on Windows), which drops the hook's environment; the gate scripts were already run that way.
- **No hook, gate or tested script hands a file list to `xargs`.**
  The `xargs` of MSYS aborts under memory pressure (an assertion in its `main`), which failed the complexity gate, the commit, and the test that runs `scripts/red-tests.sh`. `scripts/gocognit.sh` and the hook's gofmt step run their tool through `scripts/run-chunked.sh`, which passes every path once, in order, in runs that fit one Windows command line, and gives the tool `/dev/null` for stdin; `scripts/red-tests.sh` takes each directory with `sed`.
- **A migration test hung for the whole timeout on Windows.**
  It attached a database file named `aux.db`. On Windows that name opens the AUX device whatever folder it is in, and the read never returns. The file is named `attached.db` now.
- **The test suite runs on Windows.**
  Tests that depend on Unix file modes, symlinks, `/tmp`, signals or a POSIX shell skip there with the reason, or assert the Windows equivalent through `filepermtest`. Tests that start a built binary name it with `.exe`, and those that run a shell script pick Git Bash over WSL. `heldfiletest.Held` opens through `atomicfile.Open`, so a rename-over write replaces the file under a held handle there as on Unix.
- **`framework/pluginhost` has zero upward edges into `battery/auth`.**
  `pluginhost.Allow` now reads caller scopes through `framework/access`
  (`ScopeMatch` and `ScopeAllows`), removing the last `GOFASTR1301` exemption
  and the last `framework` root carve-out in `framework/layering_test.go`.
- **`ModuleToolRegistry.UnregisterTools` removes module tools from `core/mcp.Server`.**
  Unregistering a process module now calls `mcp.Server.UnregisterTool` before
  clearing ownership records so removed tools are no longer leaked or left
  unowned during concurrent calls.

## [0.100.0] - 2026-12-09

**BREAKING.** Run `gofastr upgrade` to find the breaking changes that
touch your app's code. v0.100.0 adds the deploy-shape check
at boot, MCP `2026-07-28` with form elicitation and the OpenAI host
bridge, owner and tenant webhook subscribers, and `gofastr dev --share`.
`App.Shutdown` now waits for the erasure-retention sweep, so a stopped
app no longer opens its SQLite file after stop hooks run.

### Added

- **Deploy shape: the boot refuses a setup the host breaks.** Set
  `GOFASTR_REPLICAS`, `GOFASTR_DISK` (`persistent`, `shared` or
  `ephemeral`) and `GOFASTR_SCALE_TO_ZERO`, or `framework.WithDeployShape`,
  and the app checks its own setup at boot, before migrations and again
  after every plugin and battery `Init`. A setup that is wrong on the
  shape stops the boot with the fix: SQLite, a UI host without an app
  secret, cron or `queue.Scheduler` without a lease, in-memory auth,
  idempotency, A2A, webhook and embed nonce stores, modules without
  `WithDB`, `storage.MemoryStorage`, local uploads on replicas that share
  no disk, a `queue.MemoryQueue` on a host that scales to zero, a grant
  store or RTC signaler without a fanout, OAuth2 without a `StateSecret`,
  TLS AutoCert, and the setup wizard. A setup that only works worse logs
  a warning: in-memory rate limits, caches, flags, `search.Memory` and
  semantic indexes, the telemetry and log batteries on an ephemeral disk
  or a disk replicas share, and more. The types are in the new
  `core/deploy` package (`framework.DeployShape` and the rest are
  aliases, and `deploy.Ask` and `deploy.NilPointer` help a holder ask
  what it holds), so each store type judges itself with
  `CheckDeployShape`; the app asks its plugins and batteries, mounted
  components, the stores it holds and anything added with
  `App.AddDeployShapeChecker`, and a `queue.Scheduler` asks its queues.
  `ratelimit.Limiter` gains `Shared()` and `Scope()`.
  `core/deploy/deploytest` tests a checker against a table of shapes
  (`Grid` builds the four a store kept in memory is judged on). An
  app that declares no shape is not checked. See
  [Deploy shape](framework/docs/content/deploy.md#deploy-shape-check-the-setup-against-the-host)
  and [Scaling](framework/docs/content/scaling.md) for what is not checked.

- **`framework.MainFunc`: the command line is read before setup touches
  the database.** `framework.MainFunc(build)` answers `./app migrate --help`
  and a malformed `migrate` command without calling `build`, then serves or
  migrates the App `build` returns. An error or panic in `build` exits `1`
  with one line. `gofastr init`, `--no-entity` included, and
  `gofastr generate app` now write `main.go` as
  `framework.MainFunc(buildApp)`. An existing generated app
  keeps working. To get the same behavior, move the body of `main` into
  `func buildApp() (*framework.App, string, error)`, change each
  `log.Fatal(err)` there to `return nil, "", err`, and end it with
  `return fwApp, addr, nil` in place of `framework.Main(fwApp, addr)`. See
  [Migrations](framework/docs/content/migrations.md#when-setup-touches-the-database-frameworkmainfunc).

- **`setupexit` analyzer: setup errors reach `MainFunc`.** In a package
  whose `main` calls `framework.Main` or `framework.MainFunc`, it reports
  `log.Fatal`, `log.Fatalf`, `log.Fatalln`, `os.Exit` and `syscall.Exit`
  anywhere outside `func main`. In setup code, it also reports a call
  statement that drops the error it returns, such as
  `rolePolicy.Grant("admin", access.Wildcard)`. Setup code is `func
  main`, the build function passed to `MainFunc`, and the functions and
  function literals of the package they call directly. A handler is passed as a value, not
  called, so a handler in package main is not checked for dropped errors. `fmt.Print*`,
  `fmt.Fprint*` to `os.Stdout` or `os.Stderr`, and the write methods of
  `strings.Builder` and `bytes.Buffer` are exempt. Write `_ = f()` to
  drop an error on purpose. `gofastr verify` runs it. Fix a finding by
  returning the error up to `buildApp`. An app generated before this
  release gets up to three findings, `log.Fatal` in `app.go`,
  `log.Fatalf` in `i18n.go` and, with `access:` permissions, the
  unchecked `rolePolicy.Grant` in `app.go`. They stay until you
  regenerate it with `gofastr generate app --force` (`--add` leaves those
  files alone) or fix them by hand.

- **`framework.WithMigrations` and `framework.Main`: the app binary runs
  its own migrations.** `WithMigrations(register)` gives the app its
  versioned migrations; `Start` applies them before auto-migrate.
  `framework.Main(app, addr)` replaces `app.Start(addr)` and adds
  `./app migrate`, which applies the schema and exits without serving, so
  a platform's pre-deploy step can run it in a distroless image.
  `gofastr init` scaffolds both. See
  [Migrations](framework/docs/content/migrations.md#versioned-migrations-in-the-app-binary),
  [#1041](https://github.com/DonaldMurillo/gofastr/pull/1041).

- **`core/mcp/openai`: OpenAI MCP Extensions metadata**
  ([agent-host](framework/docs/content/agent-host.md)).
  `openai.Entrypoints(openai.Global(), openai.Thread(), openai.File(".json"))`
  builds `AppConfig.ToolMeta`, and `openai.DisplayMetadata` builds
  `openai/ui` display modes (`openai.Inline`, `openai.Fullscreen`) for
  `mcp.WithResourceMeta`. Both return an error for a declaration the spec
  or the package refuses. `core/mcp` never imports the package
  ([#1031](https://github.com/DonaldMurillo/gofastr/pull/1031)).

- **MCP extension capabilities and the OpenAI host bridge**
  ([mcp](framework/docs/content/mcp.md),
  [agent-host](framework/docs/content/agent-host.md)).
  `Server.RegisterExtension(name, capability)` advertises a capability under
  `capabilities.extensions` in `initialize` and `server/discover`; nothing is
  advertised until one is registered. `mcp.AppConfig.ResourceMeta` adds UI
  resource metadata, such as `openai.DisplayMetadata`, through `RegisterApp`
  and `WithMCPApp`; CSP and permissions stay in their own fields.
  `openai.BridgeJS()` is an opt-in widget script for drafts that never send,
  labeled model context and app-relative deep links, and it refuses any
  action the host does not advertise
  ([#1032](https://github.com/DonaldMurillo/gofastr/pull/1032)).

- **OpenAI native settings and composer mentions**
  ([agent-host](framework/docs/content/agent-host.md),
  [mcp](framework/docs/content/mcp.md)).
  `openai.RegisterSettings(server, openai.SettingsConfig{...})` installs a
  read tool and an update tool for `openai.Setting` fields and advertises
  `openai/settings`; `openai.RegisterMentions(server, openai.MentionsConfig{...})`
  installs a read-only, app-visible search tool that returns `openai.Mention`
  resource links and advertises `openai/mentions`. Every gate is required.
  `mcp.ValidateToolArguments` checks a value against the schema subset
  `tools/call` enforces
  ([#1036](https://github.com/DonaldMurillo/gofastr/pull/1036)).

- **OpenAI file entrypoints and widget WebMCP**
  ([agent-host](framework/docs/content/agent-host.md)).
  `openai.FileInputSchema()` describes a file entrypoint's arguments and
  `openai.ParseFileInput(args)` returns its `openai.FileInput` (a display
  name and an opaque host `resourceUri`) without resolving it; a name with a
  path separator, `.` or `..`, or a URI that is a local path or a `file:` URL
  is refused. `openai.FileBridgeJS()` adds two opt-in widget globals:
  `window.__gofastrOpenAIFile` reads and saves the host file by its exact URI,
  only after an explicit confirmation and against the version last read, and
  `window.__gofastrOpenAIWebMCP` lists an explicit set of read-only tools on
  `document.modelContext`, each run through `app.callTool`
  ([#1037](https://github.com/DonaldMurillo/gofastr/pull/1037)).

- **Form elicitation for 2026-07-28 tool calls**
  ([agent-host](framework/docs/content/agent-host.md#modern-form-elicitation)).
  `mcp.ElicitForm(ctx, mcp.FormConfig{...})` lets a tool handler ask the user
  to fill in a form: the first call returns a pending result with
  `resultType: input_required`, and the client's retry returns a validated
  `mcp.FormAnswer` (`accept`, `decline` or `cancel`).
  `mcp.SupportsForm(ctx, extended)` says whether the client declared form
  elicitation (and, with `extended`, `openai/elicitation`); without it
  `ElicitForm` answers -32021. The request state is a signed, expiring token
  bound to the caller, tool, arguments and form. It can be replayed until it
  expires, so make side effects idempotent. Only the tool the client called
  can ask a form: a tool run through `CallTool` from another tool's handler
  gets -32603
  ([#1038](https://github.com/DonaldMurillo/gofastr/pull/1038)).

- **`dotenv.SplitAssignment`, `dotenv.ParseLiteralValue` and
  `dotenv.ValidateLine`.** Split an assignment with an optional `export`
  prefix, read its quotes and escapes without expanding variable references,
  or check a line for NUL bytes
  ([#1018](https://github.com/DonaldMurillo/gofastr/pull/1018)).

- **`go run ./cmd/primitives prove`** breaks each `if` guard a change adds
  or edits, both ways, and runs the tests the registry names for its file
  against it. A guard none of them catches fails the run
  ([primitives/README.md](primitives/README.md#proving-the-named-tests)).
  `cmd/mutate`'s `-line` now takes a comma-separated list, and `-file`
  matches only the exact base name (`-file a.go` no longer selects
  `data.go`).

- **Apps on a local network** ([local-network](framework/docs/content/local-network.md)).
  `framework.TLSConfig.LocalCA` serves HTTPS from a private certificate
  authority limited to local names and private addresses; install its
  `ca.crt` once on each device. `battery/mdns` answers multicast DNS for
  one `.local` name.
- **Open a `gofastr dev` app from another device with `--share`**
  ([local-network](framework/docs/content/local-network.md),
  [#1022](https://github.com/DonaldMurillo/gofastr/pull/1022)).
  `--share=lan` with an explicit `--addr`, such as `0.0.0.0:8080`, prints
  the app's addresses on your private network; set up app sign-in
  (`battery/auth` or your own) before you open the listener to other
  devices. `--share=cloudflare` opens
  a one-hour Cloudflare Quick Tunnel (it needs `cloudflared` on PATH);
  each device enters a pairing code, read from the file named on stderr,
  and reaches only `/`, the core assets, the runtime modules components
  load and the paths you list in `--share-routes`. `--share-qr` prints a
  QR code (it needs `qrencode`), and `--json` writes one readiness
  document to stdout, or one `{"error": ...}` document if the command
  fails before it is ready. Both modes turn
  off live reload, the dev MCP and the layout overlay, so refresh by hand.
  Plain `gofastr dev` shares nothing.
- **A cognitive-complexity gate** (`scripts/gocognit.sh`, `make gocognit`,
  CI and the pre-commit hook). It runs gocognit v1.3.0 over the same Go
  files as `scripts/dupl.sh`, test files included.
  `scripts/gocognit-baseline.txt` lists each function that scores over
  15, at its score, and a listed score may only fall. A commit that edits
  a line inside a function over 15 fails until that function is at 15 or
  below. The hook runs the gate on every commit with no skip variable;
  gocognit is built from the module cache when it is there, so the hook
  works offline. Why 15: `evals/complexity/results/2026-12-05.md`.
- **`upload.LocalOption`, `upload.WithPermissions`, `upload.WithTempDir`
  and `upload.LocalStorage.BaseDir`.** `upload.NewLocalStorage` takes
  `battery/storage`'s options, because `storage.LocalStorage` is now
  `upload.LocalStorage` and the two packages share one local backend. See
  [Storage](framework/docs/content/storage.md#the-local-backend).
- **`mcp.NegotiateProtocolVersion`, `mcp.VersionHeaderError`,
  `mcp.DecodeEnvelope`, `mcp.DecodeRequest`, `mcp.HTTPHeaderRefusal`,
  `mcp.EnvelopeRefusal` and `mcp.ToolNotFound`** export core/mcp's
  `initialize` negotiation, its `MCP-Protocol-Version` check, its strict
  envelope decode, its notification, HTTP header and id/version checks and
  its unknown-tool answer. The harness control-plane MCP server now runs
  all of them, so it refuses a `jsonrpc` other than 2.0, a missing one, an
  object or array id and a per-request revision header as core/mcp does,
  and it answers `ping`. See [MCP](framework/docs/content/mcp.md).
- **`handler.ErrorBody` and `handler.ErrorStatus`** build the flat JSON
  error envelope and clamp its status to 400-599. `handler.WriteError`,
  the auth battery, the CRUD routes and the admin's ops posts all use
  them, so the auth battery no longer sends an empty `"reason"`,
  `WriteError`'s keys now come in sorted order, and an admin ops refusal
  sent as JSON now carries `"code"`, `"success":false` and its result name
  as `"reason"` beside `"error"` and `"fields"`. See
  [Core packages](framework/docs/content/core-packages.md).

- **`headless.DropHooks`, `DropListHooks` and `DropStatusHooks`** return
  the attributes the file drop module binds, for a component that lays out
  its own drop zone; `headless.FileUpload` and `ui.FileDropzone` use them,
  and their markup is unchanged.
- **`upload.CheckKeySegment`** reports whether a string can be one path
  segment of a key `upload.LocalStorage.Save` accepts. See
  [Storage](framework/docs/content/storage.md#the-local-backend).
- **`netguard.LoopbackGuards`, `netguard.HostAllowed` and
  `netguard.IsWildcardHost`** compute and check the Host and Origin
  allow-lists of a local-only server from the address it bound. They moved
  out of the CLI, and the harness web sidecar now pins its Host with them
  instead of admitting any loopback host. See
  [Core packages](framework/docs/content/core-packages.md).
- **`textsafe.StripANSI`** removes whole escape sequences (CSI, OSC, DCS,
  SOS, PM, APC, 7-bit and 8-bit, an 8-bit introducer as UTF-8 or as a raw
  byte) with their parameters. The harness TUI's
  modals and the dev hold page use it. See
  [Core packages](framework/docs/content/core-packages.md).
- `migrate.DialectLabel` renders a dialect the way the `app_routines` MCP
  tool shows it, `all` for a routine with no dialect.

- **Owner and tenant webhook subscribers (opt-in)**: `webhook.Options.Scoped`
  with `webhook.WithSQLScoping()` lets an app's users register their own
  webhooks that hear only about their own (or their tenant's) records.
  `Manager.PublishScoped`, `Manager.PublishScopedFunc`, the scoped `*In`
  methods (which refuse the global scope with `webhook.ErrGlobalScope`),
  `webhook.OwnerScope`, `webhook.TenantScope` and `Scope.Admits`; `Bridge`
  now reads `event.DataKeyTenantID` and sends bridged events to global
  subscribers only. User subscribers keep the SSRF guard even with
  `AllowPrivateNetworks`. Off by default: no new columns and no behavior
  change. **Create no owner or tenant subscriber until every replica runs
  this version, and do not roll back past it while any exist**: older
  binaries read them as global subscribers. See
  [Outbound webhooks](framework/docs/content/webhooks.md#owner-and-tenant-subscribers-opt-in).
- **User webhooks get the read shape of a record**: `App.ProjectEvent` (and
  `crud.CrudHandler.ProjectEvent`) returns a CRUD event the way a GET by the
  context's caller shows it, with the GET's read gates (read route, sign-in,
  `Access.Read` on the record, owner and tenant match). With
  `webhook.WithBridgeProjector(app.ProjectEvent)` and
  `webhook.WithBridgeViewer(...)`, which builds each subscriber's reader,
  owner and tenant subscribers get that view; without a projector they get
  no bridged events, and without a viewer the reader is anonymous. Global
  subscribers still get the stored record, Mask fields unmasked. New
  `event.DataKeyEntity` and `event.DataKeyVersion`: a versioned entity's
  CRUD events name their version, `App.ProjectEvent` reads them with that
  version's config, and a versioned `_events` stream carries only its own
  version's events.
- **`battery/webhook/webhookapi`**: self-service routes for a signed-in
  user's own webhooks (list, create with a one-time secret, update, delete,
  test, deliveries, replay) and, opt-in, tenant-wide ones behind a
  permission. Users pick from an exact event catalog; API tokens are
  refused unless `Authorize` allows them. URLs must be https (`AllowHTTP`
  for local development), a cross-site form post is refused, and every
  answer is `no-store`. New `netguard.ErrInternalTarget` marks an
  internal-address refusal; a delivery refused at dial time stores a
  fixed last error without the address. New in `battery/webhook`:
  `Manager.TestIn`, `Manager.Scoped`, `ErrRefused`, `ErrTooSoon`,
  `ErrPaused`. See
  [Self-service routes](framework/docs/content/webhooks.md#self-service-routes-webhookapi).
- **Webhook secret rotation with an overlap**: `Manager.RotateSecret` /
  `RotateSecretIn` keep the old secret on `X-GoFastr-Signature` for the
  overlap and add `X-GoFastr-Signature-Next` signed with the new one.
  `webhook.VerifyRequest` (and `TimestampedVerifier`,
  `SignatureFormat.Verify`) accept either header. New
  `SignatureFormat.NextHeader`, `Subscriber.PreviousSecret` /
  `PreviousSecretUntil` (sealed at rest), and the
  `POST /webhooks/{id}/rotate-secret` route. Existing SQL subscriber tables
  gain `previous_secret`, `previous_until` and `revision` columns on open.
  `Subscriber.Revision`, `webhook.ErrConflict` and `webhook.RetryOnConflict`:
  a `Subscribe` of a subscriber read from the store fails with
  `ErrConflict` if it changed since, so a stale write cannot undo a
  rotation, and `Subscribe` answers the revision the store now holds. Both
  stores drop an ended previous secret on read by the Manager's clock.
- **Webhook auto-pause and re-authorization**: `Options.AutoPauseAfter`
  pauses a subscriber after N dead deliveries in a row and calls
  `Options.OnAutoPause` once; `Subscriber.ConsecutiveFailures` and the
  `FailureCounter` store interface back it (SQL tables gain
  `consecutive_failures`); a delivery counts only once its dead write
  lands, and the SQL store extends the run and pauses in one statement. `Options.AuthorizeScoped` re-checks owner and
  tenant subscribers at publish and before each send, under a 5s deadline,
  and with it set `New` raises a `LeasedStore`'s `LeasePeriod` to hold
  that deadline, the full client timeout and a claim slack of
  max(2s, a fifth of the two), and a send starts only with the full client
  timeout left on its claim; `Subscriber.CreatedBy` (SQL column `created_by`) names who made one, and
  `webhookapi.New` refuses a Manager without the hook unless
  `Config.SkipReauthorization`. Test sends neither count toward nor reset
  the run, and an auto-pause bumps the revision, so a stale write cannot
  resume the subscriber.
- **`webhookapi` operations from Go**, for a settings page of your own:
  `API.OwnerScope`, `Create`, `SetPaused`, `RotateSecret`, `Replay`,
  `Events`, `Limit` and `RefusalDetail` apply the routes' rules (scope
  from the session, catalog, caps, overlap bounds), refusing with
  `ErrSignIn`, `ErrForbidden`, `ErrBadEvents`, `ErrLimit`, `ErrNeedHTTPS`,
  `ErrBadOverlap` or `ErrNotDead`. The routes now call them. Meridian's new
  Webhooks screen (`/app/webhooks`) is built on them, and its Manager
  re-checks each webhook's account and reads bridged events as the
  webhook's owner. See
  [Self-service routes](framework/docs/content/webhooks.md#the-same-operations-from-go).
- **`middleware.CSRFHiddenInput(masked)`** returns the hidden `_csrf`
  input for a masked CSRF token, and `middleware.CSRFFormField` names the
  field. `ui.Form` and `battery/auth`'s `CSRFInputHTML` and
  `CSRFInputFromCtx` render through it. See
  [Security](framework/docs/content/security.md#masked-tokens).
- **`stream.AdmitSeatFunc` and `stream.SeatCap`** in `core/stream`:
  `AdmitSeat` with an eviction callback, and the per-caller cap it applies
  (16 for 0). The MCP server's SSE subscriber seats now go through them. See
  [Core packages](framework/docs/content/core-packages.md#corestream).
- **`moduleproto.EncodeFrame(f, maxFrameBytes)`** marshals a process-module
  frame and returns `*moduleproto.OvercapError` when it passes the cap. The
  codec and the host's `413` check for `module.http` both use it. See
  [Process modules](framework/docs/content/process-modules.md).
- **`schema.FieldProperty(f)`** in `core/schema` returns the JSON Schema
  property that `schema.JSONSchema` and `openapi.FieldToSchema` now both
  build on. `JSONSchema` changes to match the OpenAPI output: a decimal
  field no longer carries `minimum`/`maximum` (a string cannot be bounded
  that way), and an `Enum` with no values has no `enum` key instead of an
  empty or null one. See
  [Core packages](framework/docs/content/core-packages.md#coreschema).
- **`query.ProbePostgres(ctx, q)`** in `core/query` asks once for
  `SELECT version()` and reports whether the banner names PostgreSQL, or
  the query's error. `query.IsPostgres`, `migrate.DetectDialectStrictContext`
  and the CRUD handler's dialect probe all call it. See
  [Migrations](framework/docs/content/migrations.md).
- **Project CLI plugins can declare `go_package` and `config`**
  in `gofastr.settings.yml`. `gofastr plugin trust` builds and verifies the Go
  command before caching its executable. See
  [CLI plugins](framework/docs/content/cli-plugins.md#project-plugins-from-go-source).
- **MCP `subscriptions/listen`** on `ServeSSE` (what `framework.WithMCP()`
  mounts): a `2026-07-28` client opens one long-lived stream that carries
  only the change notifications its filter asks for, each tagged with
  `_meta["io.modelcontextprotocol/subscriptionId"]`
  (`mcp.MetaSubscriptionID`), under the same gates and limits as the
  legacy GET stream. A caller at its stream cap gets `429` with
  `mcp.ErrTooManyStreams` (-32000). `ServeHTTP` and stdio answer `-32601`. See
  [MCP server](framework/docs/content/mcp.md#per-request-protocol-2026-07-28)
  ([#946](https://github.com/DonaldMurillo/gofastr/pull/946)).
- **MCP `2026-07-28`, beside the handshake revisions.** A request whose
  `params._meta` names `io.modelcontextprotocol/protocolVersion` is served
  under `2026-07-28` with no `initialize`, on stdio and HTTP; every other
  request is served as before. New: `server/discover`, the result fields
  (`resultType`, serverInfo in `_meta`, `ttlMs`/`cacheScope`), the
  `Mcp-Method`/`Mcp-Name` header checks, `LatestHandshakeVersion`,
  `HandshakeProtocolVersions()`, `ErrHeaderMismatch`,
  `ErrMissingRequiredClientCapability`, `ErrUnsupportedProtocolVersion`
  and the `Meta*` key constants. A `-32022` refusal's `data.supported`
  lists only the per-request revisions; a request naming a handshake
  revision in `_meta` is refused with a message that says to use
  `initialize`. See
  [MCP server](framework/docs/content/mcp.md#per-request-protocol-2026-07-28)
  ([#945](https://github.com/DonaldMurillo/gofastr/pull/945)).
- **MCP `2025-11-25`.** `initialize` now negotiates `2025-11-25` beside
  `2025-06-18` and `2025-03-26`. New: `WithToolIcons`,
  `WithResourceIcons`, `WithResourceTemplateIcons`, `WithPromptIcons`
  (an `https` or `data:` src, else they panic), `SetServerDetails` for
  serverInfo's title, description, websiteUrl and icons, and
  `ErrResourceNotFound` (-32002). See [MCP server](framework/docs/content/mcp.md)
  ([#944](https://github.com/DonaldMurillo/gofastr/pull/944)).
- **`mcp.ProtocolVersionHeader`** names the `MCP-Protocol-Version` HTTP
  header. See [MCP server](framework/docs/content/mcp.md)
  ([#943](https://github.com/DonaldMurillo/gofastr/pull/943)).
- **`migrate.DetectDialectStrictContext(ctx, db)`** detects the dialect
  like `DetectDialectStrict` and stops probing, or waiting to retry, when
  `ctx` ends, returning its error. See
  [Migrations](framework/docs/content/migrations.md)
  ([#908](https://github.com/DonaldMurillo/gofastr/pull/908)).
- **Kiln's prefix and hook rules as Go values.** `world.CleanAPIPrefix`
  returns an `api_prefix` as the app mounts entity CRUD, without the
  leading slash (`v1//api` gives `v1/api`). `world.HookTypes` maps each
  hook `when` value, `before_create` to `after_list`, to its
  `hook.HookType`; the app spec checks read it too. See
  [Kiln](framework/docs/content/kiln.md#api-prefix-and-hook-points)
  ([#992](https://github.com/DonaldMurillo/gofastr/pull/992)).
- **Helpers that `gofastr` commands and the framework now share**:
  `dev.LiveReloadKept(loopback)` is the rule for keeping the livereload
  stream on a listener. `credstore.DirKey` and `credstore.OpenDir` resolve
  the harness credential key and open `creds.enc` in a config directory;
  `DirKey` returns `credstore.ErrNoKey` when it has neither a 32-byte
  machine key nor a passphrase. `filter.NewSortIndex(fields).Column`
  resolves a sort name to its column, or refuses a hidden, unknown or
  `no_query` name (`filter.SortIndex`). `urlsafe.InlineRaster` reports
  whether a string is a data URI image the page will paint.
  `i18n.Expand` walks the `{{name}}` placeholders in a string
  ([#992](https://github.com/DonaldMurillo/gofastr/pull/992)).

### Changed

- **`service.Run` closes `app.DB` before it returns.** The database
  `rt.AppOptions()` opened is closed whether the run stopped or the
  builder failed, so Windows can delete the state directory afterwards.
  Code that uses `app.DB` after `Run` returns gets `sql: database is
  closed`; do that work inside the run instead. See
  [Background services](framework/docs/content/service.md). (#1066)

- **Date formatting follows the locale calendar.** The date picker,
  `i18n.Date`, and `i18n.DateTime` use Buddhist dates for Thai locales
  and Persian dates for Iranian and Afghan locales by default. Use
  `-u-ca-gregory` to keep Gregorian display. Stored dates and form values
  remain Gregorian ISO dates. See [Upgrading](framework/docs/content/upgrading.md#locale-calendars).

- **BREAKING: generated `RegisterGenerated` and `translatorOption` return
  errors.** `gofastr generate app` now writes
  `func RegisterGenerated(...) error`, with the auth setup in its own
  `registerAuth` and the admin seed in `seedBootstrapAdmin`, and
  `func translatorOption() (framework.AppOption, error)`. A failed auth
  `Init` or unreadable `locales/` now reaches `MainFunc`, which prints it
  and exits `1`, instead of `log.Fatal`. Regenerating writes `main.go`
  to match. Code of your own that calls `RegisterGenerated` should check
  its error: a bare call still compiles and drops it. A spec hook whose
  `handler:` is `registerAuth`, `seedBootstrapAdmin` or
  `verifyBootstrapAdmin` is now refused, since the generated app declares
  those names; rename the handler.

- **BREAKING: chromedp moves to v0.24.3 and cdproto to v0.161.1.** Both
  have a new API, and your module builds with at least these versions, so
  tests that call chromedp, a generated `axe_test.go` included, must be
  ported: `chromedp.Do` runs steps, `chromedp.Run` returns a value,
  selectors are typed, and protocol commands go through `chromedp.Call`.
  `axetest.WaitReady` and `axetest.Prepare` now return
  `chromedp.Action[chromedp.Void]`; run them with `chromedp.Do`.
  `gofastr generate app` emits the new API. Chrome starts over a pipe,
  so chromedp's websocket dependency `github.com/gobwas/ws` is gone
  ([upgrading](framework/docs/content/upgrading.md)).
- **`gofastr generate app` writes `main.go` ending with `framework.Main`.**
  The built binary now runs `./app migrate` (auto-migrate and seeds, then
  exit without serving), like a `gofastr init` project. A generated
  `main.go` from an earlier release keeps calling `Start` until it is
  regenerated or edited by hand.
- **`gofastr deploy` builds for 32-bit ARM servers** (`armv6l`,
  `armv7l`, `armv8l`), so it covers every Raspberry Pi
  ([deploy](framework/docs/content/deploy.md)).
- **The generated Go client is shorter.** `gofastr generate client` (and
  the Go SDK's client) now emits small generic helpers, `jsonAs` and
  `singleAs`, plus `withFilesAs` when an entity has a file or image
  field, and each entity's list, get, create, update, patch, upload,
  state-move and endpoint method is one call to one of them, so an app's
  `entities/client/client.go` loses a few lines per method. The methods'
  names, signatures and behaviour are unchanged: a
  call that fails still returns its type's zero value with the error. Run
  `gofastr generate` to refresh an existing client.

- **`app.RenderPage` and `app.RenderPartial` return one error format** for a
  policy redirect or block. A page error now names the page (`app: page "/x"
  policy returned redirect to "/login"; use RenderPageResult to handle`), and a
  partial block reads `block status 403; use RenderPartialResult to handle`
  where it read `block 403; use RenderPartialResult`. Code that matched the old
  text should switch to `RenderPageResult` or `RenderPartialResult`, which
  return the decision itself.
- **`gofastr theme init` and `gofastr theme edit` no longer write
  `Name: "none"` for `Radii.None`** in the `theme.go` they emit. The name was
  redundant: `style.AutoFillNames` derives `none` from the field name, so the
  theme renders the same.
- **BREAKING: `upload.LocalStorage.Delete` on a missing key now returns nil**
  instead of an error wrapping `os.ErrNotExist`. A key naming a directory
  also returns nil and leaves the directory, as `storage.LocalStorage`
  already did. Code that checked `errors.Is(err, os.ErrNotExist)` keeps
  working.
- **BREAKING: `upload.LocalStorage.Save` refuses a key that is not portable to
  Windows** with `upload.ErrInvalidKey`, as `storage.LocalStorage` did: a
  key holding a control byte or a `:`, one starting with `\`, or one with a
  segment that ends in a dot or a space (`x.`) or is a Windows device name
  before its first dot (`aux/x`, `dir/con.txt`; CON, PRN, AUX, NUL,
  COM1-9, LPT1-9 in any case). Other characters Windows forbids, such as
  `<` or `?`, are still accepted. Objects already
  stored under such keys stay readable and removable.
- **`upload.UniqueFilename` mints only keys `upload.LocalStorage.Save`
  accepts.** A filename ending in a dot or a space (`report.`, `notes .`)
  loses that trailing extension, and one starting with a Windows device
  name (`con.tar.gz`) gets an underscore after it, so `upload.Handler` and
  file fields store it instead of answering `500`.
- **BREAKING: an entity with a file or image field is refused at registration** when
  the entity or field name is a Windows device name (`aux`, `con`, `nul`)
  or ends in a dot or space, since every upload under it would fail. See
  [Uploads](framework/docs/content/uploads.md).
- **`upload.LocalStorage` reads refuse a key holding a NUL byte** with
  `upload.ErrInvalidKey` (a `400` from `upload.ServeHandler`, not a `500`),
  answer a canceled context with its error, and word their errors like
  `storage.LocalStorage`'s: `storage: open "<key>": ...`.
- **`storage.LocalStorage` and `storage.LocalOption` are aliases of the
  `upload` types**, and a store built with `WithPermissions(0)` or as a
  bare struct saves files `0o600` instead of mode `0`.
- **The harness MCP server speaks the revisions core/mcp speaks.**
  `initialize` negotiates 2025-11-25, 2025-06-18 or 2025-03-26 instead of
  always answering 2024-11-05; over HTTP an unsupported or repeated
  `MCP-Protocol-Version` header is answered `400` with `-32600`; an
  unknown tool answers `-32602` instead of `-32601`; and an envelope with a
  duplicate, case-folded or unknown key answers `400` with `-32600`, and
  bytes that are not JSON `-32700`, instead of `-32602`. See
  [Harness architecture](framework/docs/content/harness-architecture.md).
- **A WebMCP tool path and an external script src share one grammar.**
  `webmcp` `Tool.Path` now also refuses a C1 control character and a
  percent-encoded second leading slash (`/%2Fhost`), as
  `RegisterExternalScript` already did.
- **`file.AllowTypes` matches a type the way `core/upload` does.** An
  allowed type now matches by its base media type without parameters or
  case, so `AllowTypes("Image/PNG")` accepts a PNG. Both sides go through
  the new `upload.MIMEAllowed` and `upload.MediaType`.
- **LineChart and PieChart resolve `Color` like BarChart.** A
  registered status variant name now draws in its accent color, and a
  value that is no palette token or CSS color falls back to the palette,
  where before both were written verbatim as the stroke or fill.
- **Same-origin paths in the UI kit and headless refuse control
  characters.** CommandPalette and ShortcutSheet `FallbackHref`, InlineEdit
  `Action` and `Return`, and every headless endpoint now panic on a tab,
  newline or other control character, or on a percent-encoded backslash or
  second leading slash. A browser drops a tab or newline from a URL, so
  `/\t/evil.example` became `//evil.example`, a link to another site.
  They now use the same rule as webmcp tool paths and external script srcs.
- **Headless endpoints refuse a backslash anywhere in the path.** A
  headless component's endpoint, Path or RPC (an Island, Pagination,
  Table, Menu, Tree and the rest) now panics on a backslash at any
  position, as the `framework/ui` kit already did, since a browser reads
  a backslash as a slash. Before, only `/\` at the start was refused.
- **The log battery's file sink, the harness log and kiln's journal open
  their file one way**: a symlink already at the path is refused on every
  platform (the file sink refused it only where `O_NOFOLLOW` exists). On
  Unix all three also open with `O_NOFOLLOW`, so a symlink swapped in after
  the check is not followed either; Windows has no such flag, so there only
  the check before the open guards the path.

- **The harness ZAI catalog and prices are one table, updated.**
  `provider.ZAIModels()` lists 16 GLM models with the limits and
  prices OpenRouter showed on 2026-12-01; `zai.Provider.Models` and
  `PricingForModel("zai", id)` both read it. `glm-z1` and `glm-4-plus`
  are gone, and `glm-5.1` now costs $1.40/$4.40 per million tokens.
- **BREAKING: the harness argv summary moved to `permission.ArgvSummary`**, beside
  quiet mode's parser of it; `engine.FormatArgvSummary` is gone. The
  summaries it writes are unchanged.

- **The harness replaces its credential store, repository-secrets
  approvals and permission rule files whole** through
  `fileperm.ReplaceOwnerOnly`: a fresh owner-only temporary file renamed
  over the old one. The approvals file was rewritten in place, so a crash
  could truncate it, and the other three wrote a fixed `<name>.tmp` that
  followed a symlink planted there.

- **The harness's `skillmd.Parse` reads through an `os.Root`** over the
  file's directory and refuses a `SKILL.md` that is a symlink leaving that
  directory, as the skill
  registry already did; the registry now calls it.

- **The harness maintainer export redacts every secret shape the session
  store redacts on write**, from one shared list, plus e-mail addresses
  and hex tokens. It now also catches `gho_` tokens, short `sk-` keys,
  whole PEM key bodies and `NAME_API_KEY=value` assignments, and
  `redactions.json` counts fine-grained GitHub tokens as `github-pat` and
  provider keys as `provider-key`.

- **The harness control transports share one set of request checks**,
  package `control/gate`. `mcpserver.HTTPHandler` gains `AllowedHosts`
  and `AllowedOrigins` and now refuses a browser `Origin` it does not
  list, reads the token from `X-Harness-Token` or `?token=` as well as
  `Bearer`, refuses a POST over 4 MiB with 413 instead of truncating it,
  and rechecks revocation every 10 s. A `ws` message is capped at 4 MiB
  (was 16 MiB) and `ws` accepts a `Bearer` token. The rest events stream
  answers `Cache-Control: no-store`. The scope check is
  `auth.Claims.Authorize`. See
  [Harness architecture](framework/docs/content/harness-architecture.md).

- **The harness control plane's MCP POST accepts the same JSON media types
  as `core/mcp`**: any type with a `+json` suffix, through
  `handler.IsJSONContentType`, instead of only `application/*+json`. Its GET
  stream no longer has a replay backlog, which nothing ever filled, and the
  handler keeps no per-`Mcp-Session-Id` record: `DELETE` answers 204 and
  changes nothing.

- **`registry.InjectAttribute`, `Attribute` and `AddAttributeToken` take
  the attribute names `render.Attr` writes.** They now refuse an `on*`
  name and a dotted name, and the rule is exported as
  `render.SafeAttrName`.

- **`gofastr build` and `check-embed` print one verdict.** Both now print
  every note with a `check-embed:` prefix, the same fix line for a server
  action, and the same advice for a path they cannot verify.

- **The embed gates catch more server-action calls.** The embed boot
  check and `check-embed` now refuse client JS that reads
  `G.serverAction` in any way, including `G.serverAction.call(...)`,
  `(0, G.serverAction)(...)` or an alias, since `G.serverAction` is
  refused inside a frame however it is reached. A `/` after `x++` or an
  object literal is now read as division, so a call behind one is no
  longer missed. An embedded screen that passed before can now fail; use
  an island RPC, a form POST or polling instead
  ([#951](https://github.com/DonaldMurillo/gofastr/pull/951)).
- **BREAKING — `dsl.ParseDSL` requires complete dot-separated calls.**
  Put a dot between the entity name and the first call, and between
  subsequent calls. Remove trailing dots. The same grammar applies to
  `dsl.BuildDSLQuery`. See [Query DSL](framework/docs/content/query-dsl.md#programmatic-dsl-frameworkdsl)
  ([#922](https://github.com/DonaldMurillo/gofastr/pull/922)).
- **BREAKING: `mcp.LatestProtocolVersion` is now `2026-07-28`**, which has
  no handshake. `initialize` falls back to the new `LatestHandshakeVersion`
  (`2025-11-25`), and `SupportedProtocolVersions()` now lists `2026-07-28`
  first; use `HandshakeProtocolVersions()` for the revisions `initialize`
  negotiates. Code that sent `LatestProtocolVersion` in `initialize`
  should send `LatestHandshakeVersion`
  ([#945](https://github.com/DonaldMurillo/gofastr/pull/945)).
- **BREAKING: MCP not-found codes and argument refusals follow the spec.**
  An unknown or gate-hidden tool now answers `-32602` and an unknown or
  hidden resource `-32002`; both answered `-32601` before. Arguments that
  fail a tool's `inputSchema` now answer `tools/call` with an `isError`
  result naming the argument, not a JSON-RPC error, so a model can retry;
  `CallTool` still returns the `-32602` `*RPCError`. Only the call's own
  schema check answers `isError`: a handler returning a nested `CallTool`'s
  refusal answers it as that JSON-RPC error. A client that branched
  on those codes must read the new ones. See
  [MCP server](framework/docs/content/mcp.md)
  ([#944](https://github.com/DonaldMurillo/gofastr/pull/944)).
- **BREAKING: `core/mcp` refuses an unsupported `MCP-Protocol-Version`
  header.** `ServeHTTP` and `ServeSSE` answer `400` with `-32600` and
  `{supported, requested}` when the header names a revision `initialize`
  does not negotiate, or is repeated. Before, the header was ignored. A
  client that sends its own newest revision instead of the one `initialize`
  negotiated now gets `400`; send the negotiated one. An absent header is
  still served. See [MCP server](framework/docs/content/mcp.md)
  ([#943](https://github.com/DonaldMurillo/gofastr/pull/943)).
- **BREAKING: `gofastr validate` refuses an `app.static_dir` with a
  directory whose name starts with a dot**, such as `.git`, `.env.d` or
  `public/.git`. The app would have served the repository's history or
  config to anyone. Serve a directory of its own, such as `static`
  ([#938](https://github.com/DonaldMurillo/gofastr/issues/938)).

- **BREAKING: a `.json` app spec refuses `{}` where an access or database
  setting takes a single value** (`read`, `create`, `update`, `delete`,
  `role`, `owner_field`, `tenant_field`, `read_scope.unrestricted`,
  `app.db.driver` and the rest). `{}` used to load as blank, the weakest
  setting: `"read": {}` opened reads to everyone, and
  `"unrestricted": {}` let every signed-in user past the read scope. Write
  the value, or leave the key out
  ([#937](https://github.com/DonaldMurillo/gofastr/issues/937)).

- **BREAKING: `gofastr harness` and `gofastr harness mcp` read their
  config directory (repository-key approvals, `permissions.json`, user
  `skills/`, the credential salt and `creds.enc`) from
  `$XDG_CONFIG_HOME/gofastr/harness`**, where `gofastr harness creds`
  already wrote it. Before, they always read `~/.config/gofastr/harness`,
  so with `XDG_CONFIG_HOME` set a stored credential was never seen. If you
  set `XDG_CONFIG_HOME` and kept files under `~/.config/gofastr/harness`,
  move them to the new directory. A relative `XDG_CONFIG_HOME` is now
  ignored by all three commands, as the XDG spec says, and they use
  `~/.config/gofastr/harness`: run inside a cloned repository, a relative
  path named files the repository's author wrote. If `gofastr harness creds`
  stored files under a relative `XDG_CONFIG_HOME`, move them to
  `~/.config/gofastr/harness` or set an absolute path.
- **BREAKING: a bare list control key no longer filters a same-named
  column.** `?direction=desc`, `?page=2`, `?sort=...` and the other
  control keys (`q` too, when the entity has `SearchFields`) are read only
  as the control; before, they also filtered a column with that name.
  Filter such a column with the bracket key, `?direction[eq]=in`. The
  entity's `llm.md`, the OpenAPI parameter, the MCP list tool and the SDK
  readmes now name the bracket key, mounting the routes logs one line per
  such field, and the OpenAPI document no longer lists the bare key twice.
  A process module's `host.entity.query` filter may still name the column
  bare: the broker sends the bracket key.
  Regenerate SDKs, CLIs and OpenAPI clients. See
  [Query DSL](framework/docs/content/query-dsl.md#columns-named-like-a-list-control)
  ([#915](https://github.com/DonaldMurillo/gofastr/issues/915)).
- **`ui.Tooltip` is stricter** (#706). It renders through
  `headless.Tooltip`, so it now panics where it used to render: on a
  `Placement` other than top (or empty), bottom, left or right, on an
  `ID` that is not a fragment identifier (whitespace, `#`, quotes, `<`
  or `>`), on whitespace-only `Text` and on a blank trigger. `ExtraAttrs`
  now go through `headless.Safe`, which also drops `role`, `style`,
  `on*` and the framework's `data-hui-*`, `data-cui-*`, `data-action*`,
  `data-param-*` and `data-kiln-*` keys.
- **BREAKING: `entity.Define` refuses a JSON field as a cursor column**
  (`CursorField`, `CursorFields`; `cursor_field` and `cursor_fields` in
  `gofastr.yml`). A keyset cursor over a JSON column repeated its own page
  on SQLite. Page on a non-null scalar column instead.
- **BREAKING: regenerated OpenAPI SDKs keep `null`.** Nullable scalar
  results and nullable array or map members are pointers in Go (`*int64`,
  `[]*int64`, `map[string]*bool`) and gain `| null` in TypeScript. Check
  for nil before using the value.
- **BREAKING: `entityui.UI.CountView` returns `(n int, ok bool, err error)`.**
  A failed count is an error now, not `ok == false`, and the admin
  attention card says "Could not check every watched view." when one
  fails.
- **MCP `tools/call` answers `-32602` for `"arguments": null`** or any other
  value that is not an object. Omit `arguments` to call a tool without
  them.
- **`/openapi.json` describes an entity registered with
  `App.GroupEntity(app.Group("/"), ...)` at the path it is served on**
  (`/items`), not under `WithAPIPrefix` (`/api/items`).
  `CrudHandlerForEntity` and the startup banner report the same path.
  Regenerate clients built from the spec.
- **BREAKING: Migration files with SQL before the first section are
  rejected.** That SQL used to be skipped even when the migration was
  recorded as applied. If the migration hasn't been applied, move the SQL
  under `-- +migrate Up` (or `-- +migrate Down` for rollback SQL). If it
  has already been applied, remove the stray SQL from that file and put
  it in a new migration. See
  [Migrations](framework/docs/content/migrations.md#sql-file-format).
- **CI actions run on Node 24 (#891).** `checkout` v5, `setup-go` v6,
  `cache` v5, `setup-chrome` v2, `upload-pages-artifact` v5 and
  `deploy-pages` v5 replace the majors GitHub was forcing off Node 20.
  `TestActionsArePinnedBySHA` holds every external `uses:` to one commit
  SHA per action with a `# vN` comment. The Pages job no longer writes
  `.nojekyll`: an Actions deploy runs no Jekyll, and `upload-pages-artifact`
  v5 leaves dotfiles out.

### Fixed

- **Serving no longer rewrites `os.Args[0]`.** `Start` and `Serve` set it to
  `gofastr-<name>`, which never changed the process name `ps` shows and
  broke a test that re-runs its own binary after serving an app.
- **Local runs and process modules stop filling the disk with leftovers.**
  `localrun.Register` now prunes the records of dead runs, which piled up
  in `<UserConfigDir>/gofastr/runs` when nothing called `List`.
  `ProcessModuleSupervisor.Close` now reaps the children it kills, so each
  one's `gofastr-module-*` scratch dir in `TMPDIR` is removed. See
  [local runs](framework/docs/content/local-runs.md).
- **MCP list cursors work across replicas.** With an app secret, every
  replica signs list cursors with a key derived from it
  (`mcp.Server.SetCursorSecret`), so page two can reach any replica.
- **The email-code per-challenge guess limit shares
  `VerifyRateLimit.Store`.** It counted in memory, so each replica gave a
  guesser five more tries at one code.
- **A graceful stop sends the auth mail that was queued.** The mail queue
  cancelled every queued and running send as soon as stop began, so a
  password-reset or notice email answered with 200 just before a deploy
  was never sent. Stop now lets the sends finish until the shutdown
  deadline and cancels only what is left.
- **`cmd/mutate` stops its `go test` on Ctrl-C or SIGTERM.** It used to
  restore the file and exit while the test binary ran on to its
  `-timeout`. On Unix it now kills that run's whole process group and
  exits 130 within seconds; on Windows it kills only the `go` command.
  Signal handling also starts before the package lock is taken, so a
  signal can no longer leave a stale `.mutate.lock`, and a signal during
  the `go list` calls stops them too.
- **An interrupted `cmd/mutate` run cleans up after `go test`.** On Unix
  the test's process group now gets SIGINT first, so `go` removes its
  `/tmp/go-build*` work directory; the group is killed after two seconds,
  or at once on a second Ctrl-C, if `go` is still running, and anything
  the test started that outlives `go` is killed with it. A holder
  process keeps the group's id until the last kill, so a kill never
  reaches another group that reused the id. A hangup or
  Ctrl-\ now restores the source and stops the test like Ctrl-C, and an
  interrupted run no longer prints a stray `context canceled` line.
- **`store.JSON` defaults** are snapshotted at declaration. Editing the
  input or a returned default no longer changes later defaults or seeds,
  except through an unexported struct embedded by pointer, which stays
  shared ([Signal store](framework/docs/content/signal-store.md)).
  Redeclaring a name still compares the value passed with the first value
  passed, as it is now, using `reflect.DeepEqual`, as before; keep a
  declared default unchanged.
  ([#1026](https://github.com/DonaldMurillo/gofastr/issues/1026), [#1040](https://github.com/DonaldMurillo/gofastr/pull/1040))
- **`stream.SSEWriter`** preserves caller-set `Cache-Control`, `Connection`, and
  valid `text/event-stream` content types, replacing missing or invalid-for-SSE
  content types with `text/event-stream`. ([#1033](https://github.com/DonaldMurillo/gofastr/pull/1033))
- **`static.Handler` and `middleware.Compress`** skip space-and-tab-only lines
  when combining ETag precondition headers.
  For static files, a wholly blank `If-Match` or `If-None-Match` is treated
  as absent, so the corresponding date precondition can apply. This also
  applies to `framework/uihost` static assets and direct callers of
  `static.PreconditionStatus` and `static.NormalizeETagPreconditions`.
  ([#1035](https://github.com/DonaldMurillo/gofastr/pull/1035))
- **`stream.SSEWriter.Flush`** now sends the SSE headers even when called
  before the first event. ([#1023](https://github.com/DonaldMurillo/gofastr/pull/1023))
- **`ProcessModuleSupervisor.ProxyHandler`** joins `Accept`, `Accept-Language`,
  and `Accept-Encoding` field lines in request order before forwarding them to
  the child. It skips empty lines and lines containing only spaces or tabs,
  and omits a header if no lines remain.
  See [Process modules](framework/docs/content/process-modules.md).
  ([#1021](https://github.com/DonaldMurillo/gofastr/pull/1021), [#1028](https://github.com/DonaldMurillo/gofastr/pull/1028), [#1035](https://github.com/DonaldMurillo/gofastr/pull/1035))
- **`search.Backend.Search` keeps prefix-matching the final query term when it
  repeats an earlier one.** `foo bar foo` no longer prefix-matches `bar` and
  returns `foo barn` on the Memory, SQLite FTS5 and Postgres backends
  ([#1020](https://github.com/DonaldMurillo/gofastr/pull/1020)).
- **BREAKING:** `gofastr harness` reads `export KEY=value` and decodes
  double-quoted escapes in `.harness-secrets/env`. A provider-key line
  with an unclosed quote, a trailing backslash inside double quotes, or
  any text after the closing quote, including a comment, now rejects the
  file. Move comments to their own lines and use single quotes when
  escapes should stay literal. A newly read `export` key can change the
  set of keys the harness asks you to approve. The harness also rejects
  NUL bytes before asking for consent
  ([#1018](https://github.com/DonaldMurillo/gofastr/pull/1018)).
- **BREAKING:** `store.Computed` panics if the same name is redeclared with a
  different reducer or ordered dependency list. Use the same reducer and
  dependencies for that name, or give the other computed value a new name.
  Later edits to the caller's dependency slice no longer change the rendered
  list. ([#1024](https://github.com/DonaldMurillo/gofastr/pull/1024))
- **`framework.EntityOpenAPI` and `openapi.Spec.AddPath`** document
  catch-all routes with one required path parameter instead of adding a
  separate `path...` parameter. A catch-all that shares a path item with a
  same-method single-segment operation, or whose template differs from the
  path item's, is listed under `x-gofastr-catch-all-operations`; the
  single-segment operation keeps its standard method key in either
  registration order.
  Regenerate external clients from the updated OpenAPI document.
  ([#1025](https://github.com/DonaldMurillo/gofastr/pull/1025))
- **`i18n.Negotiate`** now honors every `Accept-Language` header line, so
  a higher-quality locale on a later line can win. ([#1014](https://github.com/DonaldMurillo/gofastr/pull/1014))
- **Static ETag preconditions now read every `If-Match` and `If-None-Match`
  header line.** `core/static` (`static.PreconditionStatus`,
  `static.NormalizeETagPreconditions`, `static.IfNoneMatch`),
  `framework/uihost` (`StaticFS`, `StaticDir`, and versioned assets), and
  `core/middleware` (`middleware.Compress`) now read all field lines instead of only
  `Header.Get`, preventing false `412`s and missed `304`s on split header
  lists across seekable and non-seekable paths. Two changes reach
  single-line requests too, both as net/http does it: a malformed entry
  ends the list, so `If-None-Match: junk, "<etag>"` is a `200` and
  `If-Match: junk, "<etag>"` a `412`; and a Unix-epoch modtime counts as
  unknown, so no `Last-Modified` is sent and the date preconditions are
  skipped
  ([#1016](https://github.com/DonaldMurillo/gofastr/pull/1016)).
- **Session redirects, Kiln's HTML fallback, and the `gofastr dev` hold
  page honor split `Accept` headers.** `auth.RequireSession(auth.WithRedirectOnFail(...))`,
  Kiln's `live.Live` fallback, and the hold page now recognize HTML on a
  later field line just as they do on one comma-separated line.
  ([#1013](https://github.com/DonaldMurillo/gofastr/pull/1013))
- **`gofastr migrate` and `gofastr pack` surface `.env` parse and open errors.**
  Malformed or unreadable dotenv files (`.env.local`, `.env.<APP_ENV>`, `.env`
  in `migrate`; `.env` in `pack`) now fail with the parse or open error instead
  of reporting `"database URL is required"` or packing with empty secrets.
  Missing dotenv files are still skipped, and `--db-url` / `DATABASE_URL`
  precedence in `migrate` is unchanged
  ([#1012](https://github.com/DonaldMurillo/gofastr/pull/1012)).
- **`gofastr harness` and `gofastr harness mcp` read the first key from a
  UTF-8 BOM-prefixed `.harness-secrets/env`.** Read errors now include the
  secrets file path
  ([#1011](https://github.com/DonaldMurillo/gofastr/pull/1011)).
- **`live.Live.ServeHTTP` preserves app route streaming with Kiln's HTML
  fallback enabled.** Non-404 responses pass through as the handler writes and
  flushes. App headers such as CSP replace matching Kiln headers instead of
  being appended, just as without the fallback. Eligible HTML `GET` and
  `HEAD` requests that return 404 still receive the widget host page
  ([#1010](https://github.com/DonaldMurillo/gofastr/pull/1010)).
- **`migrate.WithAdvisoryLock`, `migrate.WithAdvisoryLockKey`, and
  `migrate.RunSeeds` honor SQLite lock-wait cancellation.** `Migrator.Up`,
  `Down`, `Force`, and `RunSeeds` can now return on context cancellation or
  deadline while waiting for a process-wide lock. Migrations and `RunSeeds`
  each wait on their own process-wide lock. ([#1015](https://github.com/DonaldMurillo/gofastr/pull/1015))
- **`gofastr deploy` no longer rolls back an app that serves HTTPS on
  its port, on a server with `curl`.** When the plain-HTTP health probe gets `400`, it asks again
  over HTTPS with `curl` on the server; a server without `curl` fails the
  check and says to install it.
- **`ui.LineChart`, `ui.PieChart` and `ui.Sparkline` mark their insides
  internal.** Their lines, areas, slices, axis and legend labels, legend
  swatches and a donut's center text now carry `data-cui-internal`, as
  the other charts' do, so a page's owned styles stop at them. The line
  chart's legend labels also gain `text-anchor="start"`. The kit-marks
  check rendered these charts only empty before, so it never saw them; it
  now renders them with data.
- **A deep link that opened or reached a desktop app could lose its
  `deep_link` event.** Delivery waited only for the core runtime's
  `navigate`, but the event goes through the desktop module, which
  `bridge.js` loads after it; a link arriving in between navigated the
  window and dropped the event. Delivery now waits for both.
- **The harness control socket closes on an unmasked client frame**, as
  RFC 6455 5.1 requires and `core/stream` already did, and every close it
  sends for a bad frame carries a status: 1002 for a protocol error, 1009
  for a message over 4 MiB, and 1008 for a command sent with a token that
  no longer verifies, which used to close with no status. A 64-bit frame
  length with its top bit set is a protocol error (1002) on both sockets
  instead of an oversized message (1009).
- **A menu or dropdown panel is where it shows from the moment it
  opens.** It used to sit in the page's flow until the next task, and
  after a scroll its first position in the top layer could be where the
  trigger was before the scroll. A click aimed at it then could land on
  the page under it and close it; the icon catalog's filter Search button
  missed this way (#994). Kit sheets now anchor only the raised panel: a
  skin that sets `position-anchor: --hui-disclosure` on a panel should
  set it on `[popover]`.
- **An anchored popover follows its trigger out of view**
  ([#949](https://github.com/DonaldMurillo/gofastr/issues/949)). It is
  hidden while its trigger is scrolled off the page or out of a box that
  scrolls, and shows again when the trigger comes back, as a tooltip
  does. A popover holding focus stays drawn until focus has settled
  outside it, so a window switch keeps it; its root now carries
  `tabindex="-1"`, so a click on its text keeps focus in the popover. A
  trigger removed from the page (an island swap, a poll) closes its
  popover at once instead of at the next scroll. A `Menu` or `Dropdown`
  panel in a browser without CSS anchor positioning hides with its
  trigger the same way.
- **A checkbox or radio label longer than its line wraps beside the box**
  instead of dropping under it, and a `DataTable` `Fit` column in a
  phone-row slot is as wide as its content instead of 1% (a "just now"
  drew as "j").
- **`decide.Redirect`** percent-encodes spaces in screen policy redirect
  headers for HTML, in-app navigation (including `X-Gofastr-Document` for
  an absolute URL), and negotiated Markdown. For example, `/search?q=a b`
  is sent as `/search?q=a%20b`
  ([#977](https://github.com/DonaldMurillo/gofastr/pull/977)).
- **BREAKING: the harness control plane now tells a connection apart from
  the token behind it.** `control.Client` gains `Principal()` (the token's JTI), and
  turn ownership and the agent self-approval check use it, so an agent
  can no longer approve its own prompt from a second socket or MCP call.
  Each REST request is now its own connection, so a REST-started turn's
  `originator` is no longer the same across requests. The
  `TurnInProgress` message names neither the turn's connection nor its
  token, since the refused sender may hold another token. A custom `control.Client` must add `Principal()`.

- The harness control socket closes on a malformed WebSocket frame
  header: a reserved bit set or a length not in its minimal encoding is
  refused as RFC 6455 requires, now that it shares core/stream's frame
  codec.

- **The entity `client.js` from `gofastr generate sdk` refuses redirects**:
  a 3xx answer, to a call or to the event stream `watch()` opens, throws
  `ApiError` instead of being followed with the token,
  as the Go SDK and the `--from-openapi` client already did. Both JS
  clients now share one `do`; the OpenAPI client's `do` also sends
  `Accept: application/json` and passes a `FormData` body through.
  Regenerate the SDK to pick this up.
- A signal bound to an attribute (`BindAttr`, `data-cui-signal-mode="attr"`)
  paints an object or array as JSON on a client update, as its server
  render and text bindings already did, instead of `[object Object]` or a
  comma list. A bound `json.Number` or an integer past 2^53 renders on the
  server as the browser shows it after `JSON.parse`.
- The harness TUI keeps a tool call's `●` marker out of markdown styling,
  as it already did for the other entry markers, and draws the call's
  arguments as written, so `Bash(echo **x**)` or a `**/*.go` glob keeps its
  stars instead of turning bold.
- The `gofastr dev` hold page drops OSC and 8-bit escape sequences from the
  build output it shows, not only CSI colour codes, so its text/plain body
  cannot set a terminal's title or hyperlinks.
- **The harness control plane's MCP POST reads its body as one JSON-RPC
  message.** A pretty-printed request was split at its newlines and got
  five -32700 answers; two messages in one POST got two answers joined by
  a newline. A body of exactly 4 MiB is served instead of answered 500.
- **The harness control plane's MCP POST runs as the token's identity
  class**, as `rest` and `ws` do. It used the class of the `Server` the
  handler was built with, so an agent token on a human-class server could
  answer permission prompts.
- **The harness session store's `LoadOrCreateDEK` makes a new DEK only when
  the `.dek` header does not exist.** Any other read error (too many open
  files, a symlink loop) wrote a fresh DEK over the header, leaving the
  encrypted log unreadable; it is now returned.
- The harness session store's `RotateKEK` and `ImportDEK` refuse a key
  that is not 32 bytes. They used to wrap the DEK under a 16- or 24-byte
  key, which `LoadOrCreateDEK` can never unwrap, locking the log.
- The WebSocket upgrade's default origin check (`stream.WSConfig` with no
  `CheckOrigin`) is `netguard.OriginAllowed`, so a hostless `Origin` such
  as `null` is refused even on a request with no `Host`.
- `auth.MemoryTwoFAStore.CompareAndSwapTwoFA` stores a copy of the new
  state, so a caller that changes its backup-code slice afterwards no
  longer changes the stored state.
- **`MemoryQueue.Nack` dead-letters a job whose `MaxAttempts` is negative**,
  as the memory worker and `DBQueue` already did, instead of
  requeueing it forever. All backends now share one retry decision.


- **A signal-bound URL attribute is blanked the same on the server and in
  the browser.** `BindAttr`'s server stamp now also strips the Unicode
  spaces the runtime strips before it reads the scheme, so a value like
  `"\u00a0javascript:..."` is blanked on first paint too.

- **`textsafe.Truncate` no longer cuts inside a multi-byte character.**
  A capped log line stays valid UTF-8. A recovered panic value is capped
  by the same function, so it now fits in 4 KiB and ends in
  ` … (truncated)` instead of `…(truncated)`.
- **BREAKING:** `handler.IsSafeRelativePath` and `handler.SafeRelativePathOr`
  reject paths with `.` or `..` segments, including percent-encoded forms.
  Use the final rooted target (for example, `/reports` instead of
  `/drafts/../reports`) for redirects. `app.Redirect` and
  `app.RedirectPattern` panic at registration on such a target, and a
  pattern substitution that produces one is not redirected. ([#976](https://github.com/DonaldMurillo/gofastr/pull/976))
- **BREAKING:** `static.Builder.BasePath` and `App.ExportStatic` now reject
  invalid URL bases before writing files. Use a clean absolute path such as
  `/docs` instead of a full URL, relative path, or ambiguous segments.
  Both `""` and `"/"` export at the root without adding a second slash to
  generated URLs; one trailing slash on a subpath is removed. ([#975](https://github.com/DonaldMurillo/gofastr/pull/975))
- **Generated entity watches handle more SSE streams.** Go `Watch<Entity>`
  and JavaScript `client.<entity>.watch` accept a leading UTF-8 BOM, lone
  CR line endings, and bare `data` fields, and preserve event-field spacing
  after the optional first ASCII space. A single field can carry the full
  1 MiB of raw payload, even when JavaScript replaces malformed UTF-8;
  anything larger reports the event data cap. The generated CLI escapes
  DEL and C1 controls in JSON output, including `watch`, `get`,
  and `list -o json`, without changing decoded values
  ([#967](https://github.com/DonaldMurillo/gofastr/pull/967)).

- `App.ExportStatic` with PWA on now fails, naming both paths, when an exact
  redirect's stub would be the generated offline page
  (`/__gofastr/pwa/offline`, in any case or Unicode spelling). Before, the
  exact path and its trailing-slash form exported and the offline page
  overwrote the redirect stub. An offline page the static source supplies is
  unchanged. Change the redirect source
  ([#979](https://github.com/DonaldMurillo/gofastr/pull/979), follows
  [#970](https://github.com/DonaldMurillo/gofastr/pull/970)).

- **BREAKING:** `App.ExportStatic` names both paths when an exact redirect
  needs a directory where a copied or generated file goes, including at a
  parent of the stub. It now also rejects collisions that differ only in case
  or Unicode normalization, even on filesystems that kept both paths.
  Move the file or change the redirect source
  ([#970](https://github.com/DonaldMurillo/gofastr/pull/970)).

- **BREAKING:** `app.Redirect` and `app.RedirectPattern` now validate the
  redirect target with `handler.IsSafeRelativePath` at registration and panic
  on targets whose percent-decoded path is unsafe (such as `/%2F%2Fevil.com`
  or `/a%5Cb`) or malformed. Before, those targets registered without error
  and then silently never redirected ([#974](https://github.com/DonaldMurillo/gofastr/pull/974)).

- **`gofastr harness` and `gofastr harness mcp` read repo secrets files with
  lines longer than 64 KiB.** Long lines in `.harness-secrets/env` no longer
  stop the harness from loading provider keys. Files larger than 1 MiB are
  rejected with an error
  ([#969](https://github.com/DonaldMurillo/gofastr/pull/969)).

- **`gofastr migrate` and `Migrator.RegisterFromReader` accept SQL lines
  longer than 64 KiB.** Long statements no longer fail with
  `bufio.Scanner: token too long`
  ([#968](https://github.com/DonaldMurillo/gofastr/pull/968)).

- **Kiln `render.Apply` route handlers log `effect.Response.WriteTo` errors
  and answer `500` when the failure happens before response headers are
  written**, instead of silently returning and letting `net/http` emit an
  implicit empty `200 OK`. Post-header write errors are logged without
  sending a duplicate header or error body
  ([#965](https://github.com/DonaldMurillo/gofastr/pull/965)).

- **BREAKING:** `freeze.AppSpecYAML` rejects map keys with control or invisible
  characters or invalid UTF-8. Rename those keys in your Kiln world before
  freezing. Freeze now quotes keys containing `:` or `#`
  ([#961](https://github.com/DonaldMurillo/gofastr/pull/961))

- **`Redirect` and `RedirectPattern`** collapse chains with intermediate query
  strings or fragments to a single hop, carrying them to the final target.
  A query-only self-redirect such as `Redirect("/a", "/a?x=1")` used to loop
  in 308 responses; now `/a` does not redirect and returns 404 if no screen
  matches. Exact redirect sources are normalized like requests: registering both
  `Redirect("/café", …)` and `Redirect("/caf%C3%A9", …)` now panics as a duplicate
  ([#964](https://github.com/DonaldMurillo/gofastr/pull/964)).

- **`ResolveRedirect`** refuses a target whose percent-decoded path
  `handler.IsSafeRelativePath` refuses, such as `/%2F%2Fevil.com`. A chain
  stops at the hop before it, so the live server redirects to that last safe
  hop instead of not redirecting, and the static export no longer writes a
  stub or `_redirects` rule pointing at it ([#971](https://github.com/DonaldMurillo/gofastr/pull/971)).

- **`Redirect` and `RedirectPattern`** percent-encode spaces in redirect
  targets for both 308 responses and in-app navigation. For example,
  `/legacy/a%20b` now redirects to `/posts/a%20b`, not `/posts/a b`
  ([#972](https://github.com/DonaldMurillo/gofastr/pull/972)).

- **Generated SDK watches preserve SSE data.** Go `Watch<Entity>` and
  JavaScript `client.<entity>.watch` preserve payload whitespace, join
  `data:` fields with newlines, and deliver empty data events. The generated
  CLI's `watch` command always prints one valid JSON line per event, using
  a JSON string for empty or non-JSON data. Regenerate with
  `gofastr generate sdk`, or `gofastr generate client` and
  `gofastr generate cli` for the CLI
  ([#962](https://github.com/DonaldMurillo/gofastr/pull/962)).

- **BREAKING:** Kiln `effect.Resolve` (`respond_json`) and `effect.Response.WriteTo`
  reject informational 1xx HTTP status codes (`100`–`199`), accepting only
  final `200`–`999` statuses (and `0` defaulting to `200` in `WriteTo`).
  Writing a 1xx status without a final response caused `net/http` to emit
  an implicit empty `200 OK` on the wire
  ([#963](https://github.com/DonaldMurillo/gofastr/pull/963)).
- **`gofastr test` no longer fails passing tests that log a line longer
  than 64 KiB.** It prints the full scrubbed line and reports the test result
  ([#960](https://github.com/DonaldMurillo/gofastr/pull/960)).

- **`cache.MemoryCache.Set` preserves live entries when expired entries can make room.**
  With `WithMaxEntries`, inserting a new key at capacity removes expired entries
  before it evicts the least recently used live entry
  ([#959](https://github.com/DonaldMurillo/gofastr/pull/959)).

- **`middleware.NewMemoryIdempotencyStore` preserves live entries when expired entries can make room.**
  Claiming a new key at capacity reclaims expired responses and in-flight claims
  before evicting live ones, even between periodic cleanups
  ([#973](https://github.com/DonaldMurillo/gofastr/pull/973)).

- **BREAKING:** Kiln `add_route` rejects a numeric `respond_json` status
  that is not an integer from 200 to 999 after JSON decoding. A number that
  rounds to an integer during decoding counts as that integer. Kiln also
  rejects booleans, arrays, and objects. Omit the status to use 200, or use a
  string expression
  ([#966](https://github.com/DonaldMurillo/gofastr/pull/966)).

- **Anchored popovers go with their trigger**
  ([#947](https://github.com/DonaldMurillo/gofastr/issues/947)). A popover
  opened from inside a phone sheet stays inside it, so clicking in the
  popover no longer closes the sheet, and it closes when the sheet does;
  Back to the page no longer brings back a stale copy of it, or its
  trigger drawn pressed. After Back, a widget trigger no longer announces
  as expanded a modal or popover the navigation closed, or a panel closed
  on another page. A
  `NotificationBell` or any other `data-cui-open` link inside a
  `PhoneSheet` no longer closes the sheet. An anchored popover closes when
  a client navigation takes its trigger off the page.

- **HTTP cache and discovery.** Conditional GETs reach the origin, the
  cache forwards early hints and trailers, OpenAPI path parameters are
  required, and the API catalog uses `application/linkset+json`.
  `cache.GetOrSet` rejects an invalid destination before loading data
  ([#922](https://github.com/DonaldMurillo/gofastr/pull/922)).
- **SDK archives and shutdown.** SDK ZIP paths are validated before
  packing, concurrent calls can stop the outbox relay safely, and
  lifecycle readiness becomes false as shutdown begins
  ([#922](https://github.com/DonaldMurillo/gofastr/pull/922)).

- **Every spelling of `api_prefix` now names the path the framework
  mounts.** With `v1//api`, `./v1/api` or `v1/api/.`, generated screens
  posted to `/v1//api/...` and the PWA deny list, the route checks, the Go
  SDK and its `local` client, the generated CLI and the `sdkdocs` reference
  named paths the server never mounts, while the API answered at
  `/v1/api`. `auth.RequireAPIScopes` and `WithBFFPosture` watched that
  wrong path too, so with such a prefix a read-only token could write and
  a foreign Origin reached the API. All of them now clean the prefix the
  way `framework.WithAPIPrefix` does
  ([#950](https://github.com/DonaldMurillo/gofastr/pull/950)).

- **`gofastr generate app` writes a `stubs.go` that compiles when every
  hook, middleware or plugin of a kind is skipped** for a name that is not
  a Go identifier; it imported `context`, `net/http` or the framework
  for stubs it never wrote
  ([#950](https://github.com/DonaldMurillo/gofastr/pull/950)).

- **A `//gofastr:allow` marker on a line of its own covers the next
  non-blank line in the core-ui source lints too**, as it already did in
  `gofastr verify` and the vettool. `check-csp` (GOFASTR1805) and the
  runtime JavaScript lints covered only the line right below the marker,
  so a blank line between marker and code waived nothing
  ([#954](https://github.com/DonaldMurillo/gofastr/pull/954)).

- **`gofastr generate app` no longer follows a font download's redirect
  to another host or to plain http.** It asks only https fonts.googleapis.com
  and fonts.gstatic.com for a theme's fonts, but followed any redirect
  their answers named; a redirect within the same https host
  still works ([#936](https://github.com/DonaldMurillo/gofastr/pull/936)).

- **The app-spec PII lint no longer suggests `multi_tenant: true`**, which
  `gofastr validate` refuses for a generated app. It names `owner_field` and
  an `access.read` permission
  ([#939](https://github.com/DonaldMurillo/gofastr/issues/939)).

- **`gofastr generate`'s unscoped-read warning no longer suggests
  `multi_tenant: true`**, which `gofastr validate` refuses for a generated
  app. It names `owner_field` and an `access.read` permission
  ([#939](https://github.com/DonaldMurillo/gofastr/issues/939)).

- **`gofastr release --url` no longer prints the credentials in a URL it
  refuses.** The error shows `https://REDACTED@host/...`, so a token in
  the URL stays out of the terminal and CI logs
  ([#934](https://github.com/DonaldMurillo/gofastr/pull/934)).

- **`gofastr dev`'s hold page answers `/__livereload` only to its own host
  names** on a loopback bind, as the page already did for the build output.
  A page on a name rebound to 127.0.0.1 gets 403
  ([#941](https://github.com/DonaldMurillo/gofastr/issues/941)).

- **`gofastr telemetry … --json` escapes C1, bidi and zero-width runes**
  in every subcommand, so a stored route or error cannot reach the terminal
  raw. A byte that is not UTF-8 inside a stored line's string prints as the
  escape for U+FFFD. A program reading the JSON decodes the same values.
- **Toasts show on the top layer and wait out a modal** (#706). The
  toast stack's widget is a manual popover while it holds a toast, so a
  toast shows above menus, popovers and tooltips already open, including
  one opened after an earlier toast, and stays in its corner. A toast
  raised while a modal dialog or widget modal is open, or while its stack
  is inert, where it would never be announced, is held and shows once
  none of those holds; `__gofastr.toast` still returns its id. See
  [Widgets](framework/docs/content/widgets.md).
- **`primitives hook` reads the event it is given** rather than the
  process's stdin, so a caller that passes its own reader gets that event
  ([#918](https://github.com/DonaldMurillo/gofastr/pull/918)).
- **`bench-resources` reports peak build memory in bytes on FreeBSD and
  the other BSDs**, whose `Maxrss` is in kilobytes; only Darwin's was
  bytes already ([#918](https://github.com/DonaldMurillo/gofastr/pull/918)).
- **`repolint` flags a `go build ./cmd/vettool/` written with a trailing
  slash** that lacks `-buildvcs=false`, as it already did without the
  slash ([#924](https://github.com/DonaldMurillo/gofastr/pull/924)).
- **Anchored popovers show on the top layer** (#706). An open popover
  widget opened with `data-cui-popover-anchor` is a manual popover, so
  a menu, toast or tooltip already open no longer covers it. The
  runtime still places it and its arrow beside the trigger.
- **Menu and dropdown panels show on the top layer** (#706). Where the
  browser has CSS anchor positioning, an open `ui.Menu` or
  `ui.Dropdown` panel is a manual popover anchored to its trigger, so a
  box that clips or scrolls its content no longer cuts it off. It sits
  4px from the trigger: a menu on the side and edge its `Position`
  names, a dropdown under the trigger lined up with the edge its `Align`
  names. It flips when that side or edge has no room. Elsewhere the panel is placed as
  before. A `headless.Disclosure` the kit does not style stays in its
  flow.
- **Tooltip meets WCAG 1.4.13** (#706). With the `headless-tooltip`
  module, `ui.Tooltip` opens in the top layer, so a scrolling or
  clipping container no longer cuts it off. It stays open while the
  pointer is over it, and Escape closes it without moving the pointer or
  focus. It sits beside its trigger by CSS anchor positioning, or by the
  module where the browser lacks it, and flips when its side has no
  room. Without script it still shows on hover and focus. A trigger
  that already has an `aria-describedby` keeps it, with the tooltip's id
  added to the list. A tap on a trigger that cannot take focus keeps
  it open until the next tap elsewhere, a click on the open pop stays on
  the pop and dismisses it, so a control it covered takes the next click, and a left or right tooltip with no room on either side
  moves below or above its trigger. A tooltip that closed when another opened
  over it comes back once that one closes, if its trigger still has
  focus, and under forced colours the pop keeps a border. It now renders
  through the new `headless.Tooltip`, and the new
  `registry.AddAttributeToken` adds one id to such a list. See
  [New components](framework/docs/content/ui-new-components.md).
- **Registry attribute reads follow the browser:** `registry.Attribute`,
  `InjectAttribute`, the component marker and the template scan now read
  a start tag as the HTML tokenizer does, so an attribute after `/` or a
  closing quote, a word after `title= ` and quotes inside an unquoted
  value are read as a browser reads them, and `<!-->` counts as a whole
  comment.
- **Static export:** under `--base`, the Markdown index and every
  root-relative link in exported page docs carry the base path, and the
  HTML rewrite matches URL attributes in any case (`HREF="/up"`). A page
  whose `ScreenStatusCode` is outside 100–999 keeps its `llm.md`, as live
  pages do. Copying the static source no longer overwrites built assets,
  and a static-source `404.html` still replaces the generated one. An
  export fails when a Block-policy outlet's default loader errors, instead
  of writing a blank outlet. `Watch` no longer rebuilds in a loop when
  `OutDir` is reached through a symlink, even before it exists. The static
  guide names the Markdown index the export writes.
- **PWA:** the worker refreshes when the static source replaces the
  offline page, manifest or `register.js`, and the export includes the
  scripts the offline page loads.
- **Layouts and outlets:** layout keys resolve typed group parameters,
  so soft navigation between two records of a typed group swaps the
  layout, and deferred parts resolve colon-form addresses. A secondary
  outlet gets its keyed view-transition name.
- **Markdown pages** (`/llm.md` and negotiated) answer 404 or 500 when a
  screen's Load, Render or resolver fails, as HTML does. Markdown 404s
  link the sitemap and `llms.txt` only when the app mounts them.
- **Soft navigation and recovery pages** guard and trim `ScreenLang` as a
  full load does, so a panic no longer breaks navigation; recovery pages
  keep `lang` and `dir` on both shapes, and their title hooks and layouts
  get the request.
- **Article pages** whose `ScreenTitle` panics serve with an empty
  headline, as the page title already did, instead of failing the request.
- **`headless.Mark`, `headless.Flag` and `entity.ValidationRegistry.Validate`
  take a nil map.** Mark and Flag return a new map; Validate hands its
  validators an empty one, so a validator that writes no longer panics.
- **`service` on macOS** reads the default browser from `plutil` stdout
  only, so a warning on stderr no longer breaks the JSON read. A failing
  tool's error still quotes both streams.
- **Forms with a control named `requestSubmit`** submit and clear
  through SearchInput, submit-on-enter, the repeater's Enter key, the
  confirm dialog and passkey step-up. A control named `elements`,
  `enctype` or `reset` no longer breaks form errors, the hidden-checkbox
  pair, multipart detection, local-entity forms or the validity tracker.
  A multipart form with no file input and a control named `enctype` was
  sent as JSON.
- **MCP list tools:** the equality filter on a column named after a
  reserved list key (`page`, `limit`, `sort`, `fields`, `where`, `cursor`
  and the rest, or `q` on a searchable entity) takes the bracket key
  (`page[eq]`), so the route no longer reads it as the control and the
  tool's own arguments keep their name and type. `limit: 1` was refused
  when the entity had a `limit` column, and `fields: "x"` answered 400.
- **CopyButton** copies a `<pre>`'s text exactly, and copies nothing from a
  PasswordInput, hidden or revealed.
- **Sortable lists:** a late conflict refresh no longer overwrites a newer
  save, and is applied if the newer move fails. A row can no longer be
  moved into a list inside itself.
- **RTL:** carousel arrows and the skeleton row chevron point along the
  reading direction.
- **Card** title links accept `<audio>` and `<video>` without `controls`.
- **Theme validation** holds a color written as opaque-alpha hex
  (`#RRGGBBFF`, `#RGBF`) to the 4.5:1 contrast floor.
- **The Trusted Types lint** flags `window.eval`, `globalThis.eval`,
  `self.eval` and their `?.` spellings.
- **Entity lists and forms:** lookups and pickers apply the record's read
  hooks, and a hook error hides only that record. Tab counts include the
  filters a filter-row submit carries. CSV export follows the list's sort.
  Create forms evaluate field conditions against the initial state, render
  typed JSON defaults as JSON, and leave out fields `RecordBuilder.Omit`
  names. Saving or deleting a saved view redirects to the checked return
  path when the rewritten URL is too long.
- **Admin:** Replay failed shows the number of jobs it queues (at most
  10,000) and says when more will remain. When job counts fail, the Jobs
  page keeps the requested page and says counts and page links are
  unavailable; a huge `?p=` no longer wraps the offset.
- **CRUD:** `?q=` is no longer read as a column filter, so a column named
  `q` or wired as `query` keeps its filter beside a search. A direct
  `ServeStreamingList` call checks `MaxOffset` against its own page
  arguments. `CountAll` refuses an unknown include, as `ListAll` does. A
  JSON `null` write body, or a `null` batch item, answers 400. Typed writes
  (`CreateOne`, `UpsertOne`, `UpdateOne` and the batch forms) treat a nil
  body as empty instead of panicking, hooks included.
- **The cursor-pagination quickstart** defines an entity that passes
  `Define`.
- **Erasure retries:** each further run for a kind carries only its own
  kept value, so another kind's expiry no longer skips it and a dry run
  counts each record once.
- **MCP:** an entity keyed on a column other than `id`, with a field called
  `id`, names its key argument after the key column, so `_update` can
  write `id`. `ServeStdio` returns reply write errors instead of exiting
  cleanly.
- **`gofastr generate app --add`** renders an added screen against the
  project's API prefix, auth base path and shell (layout, login route,
  guest policy), finds those helpers in any project Go file, and refuses a
  screen that needs a helper an older project lacks. Generated relation
  options keep integer keys past 2^53 exact.
- **Deploy:** discovery and install read SSH replies from stdout only, so
  SSH warnings no longer break them. A failed deploy removes its staged
  upload. The guide names the env file systemd reads.
- **`gofastr plugin untrust`** finds the project by its settings file when
  the file fails to decode.
- **Router:** group fallbacks match hosts and wildcard segments as
  `http.ServeMux` does, and custom NotFound and MethodNotAllowed handlers
  no longer call the serve hook.
- **Redirect query parameters stay before URL fragments.** Added
  `handler.WithQuery` and routed `battery/auth` form-error and policy
  redirects (`SetDefaultLoginErrorPath`, `SetDefaultRegisterErrorPath`,
  `WithRedirect`), `battery/admin` login redirects (`LoginPath`), and
  `framework/entityui` saved-view redirects through it, so query parameters
  are no longer appended inside `#fragment` or dropped
  ([#905](https://github.com/DonaldMurillo/gofastr/pull/905)).
- **`App.Shutdown` waits for the erasure-retention sweep before stop hooks.**
  This prevents the sweep from racing SQLite cleanup during graceful shutdown.
  If the wait reaches the shutdown deadline, teardown proceeds and
  `Shutdown` reports the deadline error unless an earlier step failed
  ([#903](https://github.com/DonaldMurillo/gofastr/pull/903)).
- `App.Shutdown` no longer waits past its deadline for the access grant-store
  fanout to stop. A panic in a queue `Close`, the outbox relay stop or the
  access store fanout stop is returned as a shutdown error instead of
  crashing the process ([#913](https://github.com/DonaldMurillo/gofastr/pull/913)).
- `App.Shutdown` no longer waits past its deadline for mounted island
  fanout to stop; it reports `island fanout stop abandoned after the drain
  deadline`. The stop unsubscribes first, so islands stop receiving peer
  updates even when shutdown gives up on it. Presence goodbyes still follow
  in-flight rosters when time permits
  ([#910](https://github.com/DonaldMurillo/gofastr/pull/910)).

- **BREAKING:** `config.Load` now rejects `validate` tags whose highest
  `min` exceeds their lowest `max`, even in unset optional nested structs.
  Correct or remove the conflicting bounds before upgrading
  ([#904](https://github.com/DonaldMurillo/gofastr/pull/904)).

- **BREAKING:** `InsertBuilder.Build` panics on mismatched column and
  value counts instead of returning invalid SQL. Supply one value per
  column, or leave both lists empty for `DEFAULT VALUES`. See
  [Programmatic inserts](framework/docs/content/query-dsl.md#programmatic-inserts)
  ([#901](https://github.com/DonaldMurillo/gofastr/pull/901)).

- **BREAKING:** `UpdateBuilder.Build` panics when no `Set` assignments
  were added instead of returning invalid SQL. Handle updates with no
  fields before calling `Build`. See
  [Programmatic updates](framework/docs/content/query-dsl.md#programmatic-updates)
  ([#887](https://github.com/DonaldMurillo/gofastr/pull/887)).

- **SecurityHeaders preserves multiple `Reporting-Endpoints` lines** and
  honors an existing `csp-endpoint` on any line ([#900](https://github.com/DonaldMurillo/gofastr/pull/900)).

- `App.Shutdown` stops waiting for an event bridge publish that is stuck
  in the fanout backend when the drain deadline expires, reports the
  deadline error and runs the remaining stop hooks. The stuck publish keeps
  running in the background and may still reach other replicas or be lost
  at exit. ([#912](https://github.com/DonaldMurillo/gofastr/pull/912))

- `App.Shutdown` stops waiting for a stuck outbox relay when the drain
  deadline expires and reports the deadline error. ([#907](https://github.com/DonaldMurillo/gofastr/pull/907))

- `handler.SameSiteHopTarget` now adds the hop marker to the query before
  any fragment in the supplied target. ([#899](https://github.com/DonaldMurillo/gofastr/pull/899))

- **JSON-LD rendering skips nil schema items.** `seo.Render` no longer
  panics on a nil interface or emits a `null` script for a typed-nil pointer
  ([#898](https://github.com/DonaldMurillo/gofastr/pull/898)).

- **Paired email templates no longer include the leading `Subject: ` line
  in the HTML body.** A `.txt` body also drops its leading `Subject: ` line
  when a `.subject` file sets the subject
  ([#885](https://github.com/DonaldMurillo/gofastr/pull/885)).
- **In-memory scheduler payloads.** The scheduler copies the payload at
  registration and for each queue on every run, so changing the caller's
  buffer or a dispatched job no longer changes other jobs
  ([#896](https://github.com/DonaldMurillo/gofastr/pull/896)).
- **Article JSON-LD deduplication for `*seo.Article` pointers.** Article
  screens that return `&article` from `ScreenSchema` or `ScreenSEO` no
  longer emit a second synthesized `Article` JSON-LD block
  ([#902](https://github.com/DonaldMurillo/gofastr/pull/902)).
- `App.SweepErasureRetention`, auto-migration, schema diffing, seeding, and
  the stale owner foreign key scan now stop probing the database dialect when
  their caller's context ends. When the probe is cancelled or the database
  stays unreachable, `SweepErasureRetention` returns the error and deletes
  nothing, instead of sweeping with a guessed SQLite dialect
  ([#908](https://github.com/DonaldMurillo/gofastr/pull/908)).
- **Kiln spells `api_prefix` the way the app mounts it.** A prefix such as
  `v1//api` or `v1/./api` is stored as `v1/api`, so the PWA deny list and the
  page and entity collision checks name the path entity CRUD is served at.
- **In-process nested filters refuse with the HTTP reasons.** A
  `ListOptions.NestedFilters` or TypedQuery nested filter that names an unknown
  relation or field, a `no_query` field or a bad value now returns the same
  `error.nested_*` reason as the `?rel.field=` query, keyed `relation.field`.
- **A file field's `placeholder` is refused when the page would not paint
  it.** `ImageDerivatives.Validate` now checks it with `urlsafe.InlineRaster`,
  the render sink's rule, so a data URI carrying `%0d`, `%0a` or a backslash is
  refused instead of stored as a placeholder that never shows.
- **`i18nui.HTML` reads an unknown placeholder the way `i18n.Fill` does.** A
  translation such as `{{x {{verb}}` now stays as written, up to the first
  `}}`, instead of filling the inner `{{verb}}`; `Fill`, `Phrase.Text` and the
  runtime's `say()` already read it that way.
- **A `gofastr:allow` marker after a byte order mark covers the next line.**
  When a file starts with a BOM and the marker is alone on that first line,
  the repo's vettool (`go vet -vettool`) and the `core-ui/check` source
  lints now waive the next line too, as `gofastr verify` already did
  ([#992](https://github.com/DonaldMurillo/gofastr/pull/992)).

#### Fixes that may need a change in your app

- Config fields with repeated `min` or `max` tags now enforce the strictest
  bounds. A float value or string length that passed only because a later tag
  was looser now fails `Load`. Check the configured value against the strictest
  bounds, or update the tags to match the range you intend to accept.
