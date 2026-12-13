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

### Changed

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

- **BREAKING: `ui.FilterToolbar.Action` and non-empty `ui.SearchInput.Action` now panic at render on URLs refused by `urlsafe.CleanAnchor`.**
  Matching `headless.Form`, `ui.Form`, and `ui.StepWizard`, malformed or unsafe developer-configured form actions fail closed at render instead of silently degrading to `action="#"`.
- **Standardized JSON media-type, body-limit, and auth-order responses across `core/a2a`, `framework/crud`, `battery/desktop`, and the harness web client.**
  `core/a2a` now checks `Config.Owner` (401) before media-type (415) and body-size (413) validation; `framework/crud` JSON routes and `battery/desktop` routes now accept RFC 6839 `+json` media types via `handler.IsJSONContentType`; and `battery/desktop` bridge/preferences and `framework/experimental/harness/client/web` now return HTTP `413` instead of `400` when a request body exceeds `bodylimit.MaxJSONBodyBytes`.
- **BREAKING: `X-Forwarded-Proto: https` now requires `TrustedProxies` in `middleware.SecurityHeaders`, `middleware.CSRF`, and `uihost` session cookies.**
  Spoofed `X-Forwarded-Proto: https` headers from untrusted peers are now ignored instead of minting HSTS or `__Host-`/Secure cookies. Behind a TLS-terminating reverse proxy, configure `AppConfig.TrustedProxies` (automatically propagated before default middleware), `SecurityHeadersConfig.TrustedProxies`, `CSRFConfig.TrustedProxies`, `uihost.WithTrustedProxies`, or set `Secure: true` / `CookieSecure: true`.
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

- **BREAKING: Go 1.27.5 and `golang.org/x/net v0.64.0` are the minimum floor.**
  `go.mod` and `battery/print/chromepdf/go.mod` now declare `go 1.27.5` and
  `golang.org/x/net v0.64.0` (with `golang.org/x/crypto v0.60.0`), clearing
  GO-2026-7037, GO-2026-7038, GO-2026-7039, GO-2026-7049, GO-2026-7051, and
  GO-2026-7052 in `net/http`, `encoding/json`, `mime/multipart`, and
  `golang.org/x/net`. With default `GOTOOLCHAIN=auto`, Go downloads 1.27.5;
  with `GOTOOLCHAIN=local`, install Go 1.27.5 first. `gofastr init` now writes
  `go 1.27.5`.

### Fixed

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
