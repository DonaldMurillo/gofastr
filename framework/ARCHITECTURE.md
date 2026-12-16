# GoFastr framework package layout

> Read this before adding, moving, or extracting any package under
> `framework/`. The layout is intentional and non-obvious in places.
> The rules below explain *why* each subpackage exists, what's still in
> the root and why, and how to keep the layered shape intact when adding
> new code.

---

## The shape in one paragraph

`framework/` used to be a single 22k-LOC package. It now exposes the same
public API through a thin **facade** at `framework/`, with the actual
implementations split across ~48 top-level runtime subpackages (plus nested,
`internal/`, test-infra, and `experimental/` packages; see the map). The
facade re-exports types, constants, and functions via `type` aliases, `const`
bindings, and wrapper `func`s so external callers (`framework.Entity`,
`framework.EntityConfig`, etc.) keep working unchanged alongside App-spine
entries like `framework.NewApp`. Subpackages communicate via **abstract
interfaces** defined in low-level packages (`entity.Registry`, `db.Executor`,
`db.Beginner`) so no subpackage needs to back-import the framework root.

---

## The app spec is a generator, not a source of truth

> Read this before changing `cmd/gofastr` (`generate`, `migrate`,
> `pack`), the generated-output layout, or how the project is positioned.
> This is what the code now does. Anything that still contradicts it,
> such as `gen/` output or the `clean`-rewrite, is legacy to remove, not
> progress toward it.

A declaration-first generator can follow one of two mutually exclusive
philosophies:

- **Canonical declaration** (Wasp, Encore, Amplify). The declaration *is*
  the program. You live in it, regenerate from it, and the emitted code
  is the tool's property. You don't hand-edit it. "No drift" holds
  because there is one source. The cost: the declaration must eventually
  express *everything*, so it grows into a second, worse programming
  language.
- **Scaffold-and-own** (Rails `g scaffold`, Angular `ng generate`). The
  generator is a one-way accelerator. It emits code you then own and
  edit. Re-running it on the same thing would clobber you; you re-run it
  *incrementally* to add new things. The escape hatch to plain Go is the
  point, not a failure mode.

**GoFastr is scaffold-and-own.** The app spec is an on-ramp, not an
address. After generation the **owned Go is the only source of truth**.
The app spec never has standing to be diffed against, synced with, or
treated as canonical for a running app.

### The four moves (and the one that is deleted)

| move | direction | standing |
|---|---|---|
| `generate` | YAML → owned Go | one-way on-ramp; scaffold then leave behind |
| `pack` | owned Go → YAML | one-way, lossy off-ramp; snapshot of *shape* |
| `migrate generate` | a schema → reviewable versioned SQL | a **separate action**; takes its schema from an opt-in source (app spec `--from`, owned Go, or a live DB). Emits a migration file you review and commit. It does not treat any source as authoritative-over-the-world. |
| `migrate diff --from=<spec.yml>` | — | **deleted**: it *applied* the app spec onto a live DB, making the app spec authoritative over the running database. |

`generate` (forward) and `pack` (backward) are **not inverses you sync
between**. There is no merge-back, no conflict resolution between YAML
and app. Two independent one-way moves, never a loop.

Note the distinction that keeps `migrate diff` deleted but `migrate
generate` fine: **code generation** (app spec → owned Go) and **schema
migration** (schema → SQL) are *separate concerns*. A migration action
that merely *reads* a schema to emit a reviewable file claims no
authority. `migrate diff` was deleted not because it read the app spec,
but because it *applied* it, reconciling the live database to the
app spec. Reading is fine; applying-as-source-of-truth is not.

### The in-memory app spec

App generation loads YAML into an `appspec.AppSpec` and emits owned Go.
Pack reads the Go AST, the app's `.env` and its endpoint settings to
recover an `appspec.AppSpec`, then serializes it to YAML. Its fidelity
check decodes that YAML and regenerates into memory for comparison
with the original Go files.

### Schema migration is a separate action, not part of the app spec's authority

Code generation (app spec → owned Go) and schema migration (schema →
SQL) are different concerns. The migration *engine* (`framework/migrate`:
`DiffSchema`, `Registry`, `Load/SaveSnapshot`) already works on entity
declarations + a committed `schema.snapshot.json`. It never sees YAML.
At the CLI boundary, `migrate generate` takes its schema from an opt-in
source; today that source is `--from=<spec.yml>`, which is perfectly
fine. *Reading* a schema to emit a reviewable migration file claims no
authority over anything. Owned-Go and live-DB sources are equally valid
inputs and can be added when wanted (e.g. the app's own binary, which has
its entities compiled in, running `myapp migrate generate <name>`, the
Ent/Django shape). None of this is a leftover to remove: there
is no contradiction with "delete the app spec," because the *running
app* never needs the app spec, and schema migration is simply a separate
action you point at whatever schema you have.

### `pack` is one-way by *policy*, lossy by *maturity*

`pack` captures the declarable surface only: custom handlers, hooks, and
business logic do not serialize. It says what it lost: after packing it
regenerates from the spec, checks the Go files at the app root and
directly under `entities/` (tests aside), and names each one the spec
does not reproduce or pack could not read. That is acceptable: `pack` exports
*shape* (for sharing, templating, cheap agent-reading, re-scaffolding
elsewhere), never *state for sync*. Fidelity will improve over time; the
one-way rule will not. Even a perfect-fidelity `pack` has no standing to
sync back, because the owned Go wins **by rule**, not because the YAML is
too lossy to trust. Lossy-today is a maturity state; one-way is
permanent. Stating this is the firewall that stops `pack` → edit →
`generate` from quietly turning the app spec back into a source of truth.

### No `gen/`: generated code lands where a hand-written app would put it

A directory named `gen/`, wiped and rewritten under a `clean: true`
flag on every run, is the giveaway of canonical-declaration output: you
cannot own a file the tool deletes on the next run. (An earlier
iteration of this generator worked exactly that way; nothing in the
tree does anymore: `internal/testapps/ecommerce` scaffolds into an owned `app/`
subpackage via `output_dir`, no `gen/`.) Scaffold-and-own emits an
idiomatic layout the user owns immediately:

```
main.go               # wires App + batteries + framework.MainFunc(buildApp) — yours
app.go                # RegisterGenerated: screens + app wiring               — yours
screens_register.go   # the fixed seam that mounts every screen               — yours
screen_<name>.go      # one file per screen                                   — yours
extensions.go         # the entityui Extensions the screens share             — yours
stubs.go              # middleware/plugin/helper/seed/hook stubs              — yours
view_stubs.go         # view-helper stubs (+ per-entity view files)           — yours
i18n.go, locales/     # locale setup + starter catalog (module apps)          — yours
admin_register.go     # optional: when app.admin.enabled                      — yours
auth_hooks.go         # optional: when a screen hosts an auth form            — yours
siteheader/, sitefooter/ # optional: copied packages for marketing screens    — yours
entities/             # entity registration, models, typed repos, client/,
                      # endpoints.gen.go (derived), <name>_endpoints.go       — yours
migrations/           # versioned SQL (from `migrate generate`)
gofastr.settings.yml  # app settings and declared endpoints
.env, .gitignore      # generated secrets (0600, when present) + ignores
e2e_test.go, axe_test.go # generated browser + a11y tests (when screens exist)
gofastr.yml           # the scaffold input: OPTIONAL, deletable once the code is yours
```

The emitted app files are a flat `package main` at the root: no
`appspec/` subpackage, no importable "generator" namespace. `main.go`
calls `RegisterGenerated(...)` directly.

(`--out=<dir>` / `app.output_dir` scaffolds into a subpackage instead of
the module root, used by monorepo examples like `internal/testapps/ecommerce`,
which keeps its app in an owned `app/` subpackage.)

`generate app` is **one-shot for the app**: it scaffolds once, refuses to
overwrite an existing project (`--force` to insist), then you own the
code and edit it in place. Growth after that is **additive, never a
merge**: `generate app --add` (partial yml) and the `generate entity|screen
<name>` scaffold subcommands write only files that don't exist yet, with
two narrow exceptions: in a `gofastr init` starter project, `generate
screen <name>` inserts the route registration into `main.go`; and when
`generate app --add` declares new endpoints, it updates the endpoints
section of `gofastr.settings.yml` and refreshes derived
`entities/endpoints.gen.go`. Otherwise an owned
file is never touched, so there is no re-run/merge loop and the app spec
never becomes a canonical source you keep regenerating from. Anything the
additive path can't scaffold, you write in the owned Go.

Two rules fall out, and both are load-bearing:

1. **One-shot refuse, `--force` to overwrite (replaces `clean` on scaffolds).**
   There is no quarantine dir and no merge machinery. `generate app` writes
   the whole app when the target is empty; if **any** target file already
   exists it **refuses**, listing the conflicts, rather than clobbering
   hand-edited code. Pass `--force` to overwrite the whole set. (The
   `--clean` / `--no-clean` flag remains only on derived-artifact
   `gofastr generate`.) The emitted code is yours the moment it lands.
2. **No external manifest, no `DO NOT EDIT` headers on owned scaffold.**
   The moment `entities/product.go` carries `// Code generated — DO NOT EDIT`,
   you have told the user it is not theirs. That header survives only on
   genuinely *derived* build artifacts (`entities/endpoints.gen.go`,
   `openapi.json`, build-time route tables) that regenerate cleanly. Owned
   scaffold files carry only a lightweight provenance comment
   (`//gofastr:generated generator=app kind=scaffold version=<ver> sum=<hash>`,
   omitted on `gofastr.settings.yml`) so `generate app --force` and `pack`'s
   fidelity check can report which files were hand-edited since scaffolding
   without claiming ownership over them. Owned scaffold ≠ build output.

### Why this is the better story to tell

The AI-economics claim is two-sided. The README already argues the
*output* should be inspectable because an agent wrote it; scaffold-and-own adds
the *input* side: **an agent does not need to learn the framework to
author an app, only the app spec schema**, which is small,
YAML, and fully documented. Low surface area to author, high surface area
generated, one tool call → a multi-entity app. Two distinct AI surfaces
follow: **author-time → app spec** (write-mostly intent compression) and
**run-time → MCP into the live server** (introspect routes/config/docs,
drive the entity tools against the running app. The agent does *not*
crack open the YAML to learn a running app). Kiln is the third, separate
mode: live IR mutation that graduates to an app spec, then to Go.

---

## The package map

```
framework/
├── access/          Permission / Policy / RolePolicy / RBAC helpers
├── agentsinv/       Process-wide registry of agent-onboarding (agents.md) snippets
├── axecov/          Axe-coverage manifest (.gofastr/axe-coverage.json),
│                    written by testkit/axetest scans, read by uihost strict
│                    mode. Deliberately chromedp-free so production code can
│                    read it without linking a browser.
├── contracts/       Semantic analysis: the rule catalog (stable GOFASTR
│   │                ids, each with Why/Fix + a bad/good example pair) and
│   │                the analyzer runner behind `gofastr verify`.
│   ├── analyzers/   Self-registering contract analyzers
│   └── internal/    Shared source-text (`codetext/`) and doc-gate (`docgate/`) helpers
├── cron/            CronJob / Scheduler: minimal in-process tick loop
├── crud/            HTTP CRUD layer, eager loading, includes, nested
│                    filters, typed query, MCP tool generator,
│                    JSONCase config, owner/tenant scoping, in-tx helper.
│                    The biggest pkg.
├── db/              Executor + tx context primitives shared across
│   │                crud, slowquery, and the framework root tx wrapper
│   └── sqlbusy/     SQLite busy-retry helpers shared by outbox/ and callers
├── dev/             Dev-mode-only helpers (livereload, debug surfaces)
├── docs/            Embedded doc content (framework/docs/content/*.md) + `gofastr docs`.
│   │                Never imported by package framework (#470): a docs edit
│   │                must not widen the affected test set to every importer.
│   └── mcptools/    `Register(*mcp.Server)`: the framework_docs_* MCP tools,
│                    handed to framework.WithMCPTools. Imports framework/docs
│                    and core/mcp, never the framework root.
├── dsl/             ?dsl=… query string parser/builder
├── embed/           Embeddable screens/islands: a customer pastes one
│                    <script> tag and gets a live, themed, authenticated
│                    iframe of the app, gated by a per-surface origin list.
├── entity/          Entity + EntityConfig + Define, all column types
│                    and operators (And/Or/Not/Condition/Order),
│                    relations, validators, EntityDeclaration JSON
│                    loader, and the shared Registry interface
├── entityui/        Auto-CRUD UI screens, detail/form/list views, bulk
│                    actions, and extension seams over framework/ui + crud
├── event/           EventBus / Event / EventHandler
├── fanout/          Postgres LISTEN/NOTIFY implementation of the
│                    core/fanout.Fanout interface: one channel, fallback
│                    table for oversize payloads. Lossy best-effort by
│                    design; durable delivery is outbox's job.
├── file/            FileField + Process/Delete/GeneratePath
├── filter/          Query-string filter & sort parsing
├── gallery/         Importable component catalog behind the /components
│                    showcase: renders every design-system component
│                    against an arbitrary theme. Composes framework/ui, so
│                    like sdkdocs it is deliberately NOT a uihost option.
│                    The icon demo composes ui with ui/icons; ui/icons owns
│                    generated Feather and Lucide SVG data and imports no framework packages.
│                    Its source manifest pins upstream provenance and checksums;
│                    generation retains the full upstream license notice.
│                    RenderIconCatalog takes request search/category values;
│                    ui/icons owns complete category assignments separately from SVG provenance.
├── headless/        The structure and behaviour half of the design system:
│                    components that render tags, roles, labelling and
│                    data-hui-* hooks with no classes, a Classes value that
│                    maps parts to classes, the seams (Slots, Overrides,
│                    Binds, Words, Island), the demand-loaded headless-*
│                    behaviour modules (registered via core-ui/registry),
│                    and the harness that pins every component. framework/ui
│                    renders through it and supplies the .fui-* class maps.
├── hook/            HookRegistry / HookType + lifecycle constants
│                    (BeforeCreate, AfterCreate, etc.)
├── i18nui/          Translated default strings for framework UI surfaces
├── image/           Image decode/encode, variant pipeline, BlurHash encode
│   │                + decode. Imports only framework/internal/exif,
│   │                framework/internal/jpegcost, and its own internal/vp8l;
│   │                nothing below it may import IT (see imagefield/ and the
│   │                framework/ui layering test).
│   └── internal/vp8l/ Lossless WebP (VP8L) decoder helpers
├── imagefield/      Adapter making framework/image satisfy file.ImageDeriver,
│                    so a schema.Image upload auto-produces renditions +
│                    BlurHash. Separate package on purpose: file/ and crud/
│                    must not link every image decoder, so the dependency is
│                    inverted through an interface and only apps that opt in
│                    (framework.WithImagePipeline) pay for the codecs.
├── internal/exif/   TIFF/EXIF orientation parser shared by file/ and
│                    image/ (stdlib-only leaf, so file/ never links codecs)
├── internal/jpegcost/ reads a JPEG's frame header for what image/jpeg
│                    will allocate (the progressive coefficient buffer),
│                    shared by image/ and file/ the same way
├── internal/jpegtest/ hostile JPEG fixtures (the scan bomb) shared by the
│                    image/ and file/ tests; imported by _test.go files only
├── internal/layouttest/ bare and sidebar tree layouts for the root's and
│                    uihost/'s test fixtures
├── internal/livehub/ Live data hub: the topic index of open streams, change
│                    staging on commit queues, descriptors, and the sync and
│                    mutation handlers. Internal so live/ exports only its
│                    contract names while the root wires the hub
├── internal/mcpname/ MCP tool-name validation and normalization shared by
│                    framework root, crud/, and routegroup/
├── internal/ownertest/ installs a test owner extractor for a test's user
│                    type; shared by the root, crud/, entityui/ and pmtestkit
├── internal/pmtestkit/ process-module test helpers (child artifact, demo
│                    binary, broker auth middleware, broker entities, DB and
│                    CRUD routes) shared by the root and processmoduletest
│                    tests; imported by _test.go files only
├── internal/pngtest/ hostile/synthetic PNG test fixtures; _test.go only
├── internal/testdb/ shared SQLite/Postgres test-DB harness; _test.go only
├── internal/wstest/ WebSocket test helpers; _test.go only
├── lifecycle/       Graceful shutdown contract: drain, flush, stop phases
├── live/            Live data regions, fields and mutations (Changed, Flush,
│                    Window); a facade over internal/livehub
├── localapp/        A one-person app's local state: Open(dir) returns its
│                    SQLite app.db, session secret and per-installation
│                    identity, minted owner-only on first run, plus the
│                    fallback owner extractor (desktop, service, mobile)
├── localca/         Private certificate authority for TLSConfig.LocalCA:
│                    Open keeps ca.pem owner-only beside ca.crt, the CA is
│                    name-constrained to local names and private ranges,
│                    and Server issues and renews the app's certificate
├── localentity/     Records kept in the visitor's browser: Define over a
│                    core-ui/localdb store, Form/List/Row/Count helpers that
│                    wrap caller-supplied render.HTML with core-ui/html
│                    elements (does not import framework/ui), and the
│                    `localentity` (lists) and `localentity-form` (forms) behaviours.
├── localrun/        Machine-local registry of running Apps: one 0600
│                    record per run (URL, MCP entry), written by
│                    App.Start, listed with dead pids pruned
├── migrate/         AutoMigrate / DiffSchema / Dialect / Bulk queries
├── openapi/         EntityOpenAPI spec generator + the entity-endpoint
│                    URL builders (EntityEndpointPath etc.)
├── outbox/          Transactional outbox: Append writes the event row in
│                    the caller's tx; a background Relay delivers each
│                    committed row to declared durable consumers with
│                    at-least-once semantics.
├── owner/           "Who owns this row" seam: OwnerField scoping for CRUD
├── pagination/      Cursor + offset pagination
├── pluginhost/      Heavy-JS plugin platform: sandboxed-iframe isolation host
│                    (opaque origin), versioned postMessage broker (host/
│                    pluginhost.js, go:embed'd, never in runtime.js budgets),
│                    plugin manifest, same-origin AssetServer with framed-CSP
│                    relaxation, data-fui-plugin* mount markers, capability
│                    gate over battery/auth scopes. Extracted from the
│                    gofastr-plugins wysiwyg build (#37 client mirror).
├── ratelimit/       Sliding-window + lockout HTTP rate limiter ("N per
│                    period, then block"). battery/auth's login/register/
│                    reset limiters build on it. The token-bucket sibling
│                    is core/middleware.RateLimit.
├── routegroup/      Route groups: prefix, middleware, access, OpenAPI tags
├── sdk/             Shared contract between `gofastr generate sdk` and the
│                    serving side (sdkdocs): artifact manifest schema, the
│                    schema hash both compute for drift detection, and the
│                    deterministic zip packer. Leaf: entity, core/, and
│                    module-root internal/jsonexact only.
├── sdkdocs/         The SDK docs site: sdkdocs.Mount registers public
│   │                screens (install/auth/errors + a live per-entity API
│   │                reference) on the core-ui app plus artifact download
│   │                routes. Composes framework/ui, which is exactly why it
│   │                is NOT a uihost option: uihost must never import
│   │                framework/ui (always-on styles would leak into every
│   │                host's CSS bundle).
│   └── internal/docpage/ Page chrome helpers for sdkdocs screens
├── semcov/          Semantic-coverage manifest: records which routes,
│                    permissions, and entity endpoints a test run actually
│                    exercised through the real router, as opposed to line
│                    coverage's "did this statement run".
├── slowquery/       SlowQueryLogger: wraps any db.Executor
├── softdelete/      SoftDelete / Restore / ForceDelete + filter
├── static/          Static-site exporter (`Builder.Build` / `Builder.Watch`,
│                    behind `App.ExportStatic`). HTTP static-file serving
│                    lives in `core/static`.
├── tenant/          TenantConfig / Middleware / GetTenantID / etc.
├── ui/              Server-rendered UI primitives (PageHeader, FormField,
│   │                DataTable, …). The largest UI surface: composes
│   │                core-ui/html and framework/headless into intent-level
│   │                components; see core-ui/ARCHITECTURE.md for the rule
│   │                on when a primitive lives here vs in core-ui/.
│   ├── icons/       Generated Feather and Lucide SVG data + categories
│   │                (plus icons/internal/generate for regeneration)
│   ├── theme/       Typed component options (Button, Field, etc.)
│   └── internal/treegate/ Source-tree contract gates for framework/ui
└── uihost/          UI host + page renderer (SEO/Screen wiring)
    ├── uinoderender/ Renders validated ui.node.v1 trees through framework/ui
    │                (kept separate so uihost itself never links framework/ui)
    └── internal/sessiontoken/ Signed session-token codec for uihost

Out-of-contract (exempt from the layering rules in framework/layering_test.go,
plus test-only packages and non-framework experimental trees):
  experimental/apiversions   API versioning (URL prefix, deprecation
                             headers, projections). Experimental surface.
  experimental/harness       The GoFastr agent harness: a v0.1 experimental
                             subsystem (lives here so the /experimental/ stability
                             exemption applies). Not imported by the framework
                             root; enforced by harness/layering_test.go. Much of
                             its architecture doc is design intent, not shipped.
  experimental/webmcp        WebMCP bridge: registers server-declared
                             tools on the page's modelContext (the
                             Chrome origin-trial API on Document, with
                             the legacy Navigator binding) and proxies
                             execute() to same-origin endpoints with
                             the visitor's session. Experimental.
  testkit/                   Public test helpers for host apps, plus
                             testkit/axetest (chromedp axe-core scans),
                             testkit/cssweight (stylesheet size gates), and
                             testkit/nojstest (JavaScript-disabled page checks).
  testdata/                  Fixtures for framework tests (no Go packages).
  factory/                   Rails-style fixture/factory helpers (tests).
  isolation/                 Per-worktree local runtime resource resolution.
  processmoduletest/         External test-only package exercising process
                             modules through package framework.
  uie2e/                     External test-only package exercising framework/ui
                             and framework/entityui end-to-end.
  battery/desktop            Desktop host (outside framework/, classified
                             Experimental alongside battery/service,
                             battery/telemetry, kiln, and codegen in
                             stability/stability.go): the app inside the OS
                             WebView from a CGO_ENABLED=0 binary. Its
                             internal/ffi, internal/fakecgo, internal/objc,
                             internal/win32, internal/gtk, internal/placement,
                             internal/update, and internal/windowtest packages
                             are the pure-Go native layer (macOS arm64 and
                             amd64, Windows amd64, Linux amd64 and arm64);
                             internal/ffi's self-test guards the runtime hooks
                             it stands on.
```

The root package `framework/` itself contains:

- **App spine & lifecycle**: `app.go`, `host.go`, `host_http.go`, `main.go`
  (`WithMigrations`, `Main`, `MainFunc`), `tls.go` (`TLSConfig`),
  `shutdown_streams.go`, `inprocess.go` (`InProcessHandler`),
  `localrun_app.go`, `deployshape.go` (`DeployShape`), `plugin.go`,
  `battery.go`, `module.go`, `registry.go`, `typed_hooks.go`, `role.go`,
  `setup.go`, `secret.go`, `unmounted.go`, `api_miss.go`, `localeprefix.go`
- **Boot validation & entity UI wiring**: `display_check.go`,
  `endpoint_check.go`, `exposure_check.go`, `entityui_host.go`,
  `entityui_bulk.go`
- **App-method-tied helpers**: `audit.go` (`App.WithAuditLog`),
  `tx.go` (`App.InTx`), `flags.go` (App feature-flag store),
  `health.go` (App health/readiness probes), `i18n.go` (`App.T` / `App.Translator`),
  `seed.go` (`App.WithSeed`), `metrics.go` (`App.Metrics` accessor),
  `export.go` (`App.ExportStatic`), `export_data.go` / `erase_data.go` /
  `erase_retention.go` / `erase_shared_keys.go`
  (`App.ExportData` / `ImportData` / `EraseUserData`), `dbctx.go`
  (`WithDBContext` / `DBFromContext`), `agents.go`
  (`//go:embed agents.md` registration for package `framework`)
- **Process modules**: `processmodule*.go` (supervisor, runner, broker,
  proxy, store, sandbox backends, P1–P7 probes, migration/tool wiring)
- **MCP surfaces**: `mcp_introspection.go` (`WithMCPIntrospection`),
  `mcp_live_introspection.go` (`WithLiveAdminIntrospection`),
  `mcp_control.go` (`WithMCPControl` / `WithMCPGate`), `mcp_app.go`
  (`WithMCPApp`), `mcp_manifest.go` (`/.well-known/mcp.json`),
  `mcp_contracts.go` + `mcp_contracts_dev.go` (contract tools),
  `mcp_dev_collision.go`, `devmcp_bind.go` (loopback guard for the dev MCP
  listener)
- **Agent-readiness endpoints**: `wellknown.go`, `agent_extras.go`,
  `a2a.go`, `authmd.go`, `oauth_resource.go`
- **Semantic coverage**: `semanticcoverage.go` (`RecordSemanticCoverage`)
- **Test harness**: `testharness.go` (`TestApp` wraps `*App`)
- **Facade re-exports**: `reexports_*.go`, one file per subpackage
  whose symbols are referenced as `framework.X` by external code
- **Doc**: `doc.go`

---

## Layering rules (top imports bottom, reverse is forbidden)

The module-root `internal/` leaves (`internal/casing`, `internal/jsonexact`,
etc.) are shared across `framework/` and `cmd/gofastr` without pulling in the
framework tree. Within `framework/`:

```
L1  framework/internal/exif,                 (stdlib-only framework-internal
    framework/internal/jpegcost,             leaves: exif + jpegcost keep
    framework/internal/mcpname,              file/ from linking image codecs;
    db/sqlbusy, image/internal/vp8l,         mcpname is shared by root, crud/
    ui/icons, ui/theme,                      and routegroup/)
    uihost/internal/sessiontoken
L2  entity                                   (imports core/ + module-root
                                              internal/casing, asciicase,
                                              jsonexact only)
L3  access, agentsinv, axecov, cron, db,     (leaf packages: no framework/*
    dev, docs, fanout, filter, hook,          imports)
    i18nui, lifecycle, localca, localrun,
    owner, pagination, ratelimit, semcov
    file, image, routegroup                   (import L1 framework/internal/*
                                              leaves only)
    dsl, migrate, sdk, softdelete, tenant     (import entity, plus narrow L3
                                              edges listed below)
    contracts, docs/mcptools, embed, event,   (intra-L3 edges, listed below)
    headless, imagefield, localapp,
    outbox, slowquery
L4  crud                                     (uses access, db, entity, event,
                                              file, filter, hook,
                                              internal/mcpname, owner,
                                              pagination, tenant; softdelete
                                              is inlined, not imported)
    openapi                                  (uses access, crud, entity,
                                              filter; sits above crud in L4)
L4+ ui, uihost, and the packages             (the UI stack: same direction
    composing them: entityui, static,        rule; uihost never imports ui.
    gallery, sdkdocs, pluginhost,            Edges listed below)
    localentity, uihost/uinoderender
L5  framework/  (facade)                     (re-exports everything for
                                              the public API surface)
```

(The map above is verified against the real import graph as of v0.99.0; check
with `go list -f '{{join .Imports "\n"}}' ./framework/<pkg>` when in doubt.
The rule is direction: a package may import packages in lower layers, never
higher, and intra-layer edges should stay rare and deliberate.
Today's intra-L3 edges: `slowquery → db`, `migrate → db + entity`,
`softdelete → db + entity`, `event → db` (EmitAsync masks the emitter's
transaction with `db.WithoutTx`), `outbox → db + db/sqlbusy + event`,
`embed → access + db + migrate + tenant`, `imagefield → file + image`,
`contracts → agentsinv`, `contracts/analyzers → codegen + contracts + semcov`,
`docs/mcptools → docs`, `headless → agentsinv`, `localapp → owner` (the
fallback extractor it installs), `dsl → entity + filter` (the LIKE-escape
helpers: one canonical `EscapeLikePattern`/`LikeEscapeSuffix`, not a
per-package re-implementation). Within L4: `openapi → access + crud + entity
+ filter`. In the UI stack: `ui → agentsinv + headless + i18nui + ui/icons +
ui/theme`, `uihost → access + axecov + dev + embed + image +
uihost/internal/sessiontoken`, `entityui → access + crud + dsl + entity +
file + filter + headless + hook + i18nui + pagination + tenant + ui`,
`static → ui + uihost`, `gallery → agentsinv + headless + image + ui +
ui/icons + ui/theme`, `localentity → agentsinv` (plus `core-ui/localdb`,
`core-ui/html`, and `core-ui/registry`), `sdkdocs → crud + entity + filter +
openapi + sdk + sdkdocs/internal/docpage + ui`, `pluginhost → uihost`, and
`uihost/uinoderender → i18nui + ui` (kept separate on purpose so `uihost`
itself never links `framework/ui`).
`contracts` judges design-system code without linking it: the palette
its colour rules compare against comes from `core-ui/style`
(`DefaultTheme` plus `DefaultDarkColors`), and
`TestContractsDoesNotLinkUIStack` fails on any `framework/ui` edge.)

One cross-tree edge is deliberate: **`battery/auth` → `framework/access`.**
The token-scope matcher (`scopeMatches`, backing `auth.HasScope` and the
exported `auth.ScopeMatch`) delegates to `access.ScopeMatch` so the
`resource:verb` wildcard algebra has exactly one home. Batteries sit above
the framework tree, so the edge points downward and introduces no cycle;
`framework/access` stays a leaf (its only gofastr deps are `core/datexport`,
`core/fanout`, `core/fuzzy`, `core/handler`, and `core/query`). `access.Can`,
the exact-match RBAC hot path, is a different matcher on purpose and never
learns wildcards.

**No subpackage may import `battery/` or `framework/`.** The former
`framework/pluginhost` → `battery/auth` upward edge was eliminated once
`framework/access` gained `WithHeldScopes` / `ScopeAllows`; `pluginhost.Allow`
reads the caller's held scopes from `framework/access` directly, leaving zero
upward edges in the tree. If a subpackage needs a type defined in framework
root (App, Registry, CrudHandler), one of three patterns applies. See
"Cycle-breaking interfaces" below. This invariant is enforced mechanically by
`framework/layering_test.go`, which also asserts that `uihost`'s dependency
closure excludes `framework/ui` and that no `core-ui` package imports
`framework`.

---

## Why those things are still in framework root

The remaining root files share one property: their public type or method
set is bound to `*App` (the spine type). Moving any of them out would
either require an API redesign or create an unbreakable import cycle.

| File | Why it stays |
|---|---|
| `app.go` | Defines `App` itself plus all `(a *App)` configuration methods. The package whose name is on the import path is by definition where App lives. |
| `host.go` | `Host`, `Session`, `ServicesHost`, `ServicesReady` and `App.Run`: the one lifecycle engine (`(*App).run`) behind `Start`, `Serve` and `Run`. The engine owns admission, the boot order, rollback through `Shutdown` and the hand-off when `Shutdown` lands mid-boot (the teardown runs on that `Shutdown`'s context, and only a phase error shaped like the stop's own cancellation, `stopShaped`, counts as graceful). The deferred start, which the interactive setup swap runs after boot, joins the same hand-off (see "Every phase that starts work joins the stop hand-off" below). A host owns only its transport and running lifetime. The engine reads and writes App state on every phase, so it lives with App. |
| `host_http.go` | `httpHost`, the built-in host `Start` and `Serve` hand the booted App to: server construction and timeouts, TLS, the bind, the signal handler, the local run record, the banner, `OnReady`, and `Stop`'s drain. It adopts no server once a `Shutdown` has begun. |
| `plugin.go` | `Plugin` interface + `PluginManager` consumed by `App.RegisterPlugin`. Both Plugin and Battery use a single `Init(*App)` integration point; the router late-binds middleware so anything Init does wraps existing routes. |
| `battery.go` | `Battery` interface + `BatteryManager` consumed by `App.RegisterBattery`. Same single-Init shape as plugin, plus dependency-resolved init order and an optional `BatteryLifecycle` for OnStart/OnStop. |
| `module.go` | `Module` interface + `ModuleManager` consumed by `App.RegisterModule`. Module embeds Battery and adds a manifest; the manager holds enable/disable state and the attribution maps (route→module, tool→module) that the dispatch gates read on every request. Bound to App the same way battery.go is. |
| `registry.go` | `Registry` is concrete state (`*sql.DB`, entity map). Subpackages reference it through the `entity.Registry` interface instead. |
| `typed_hooks.go` | Generic `OnBeforeCreate[T any](app *App, …)` etc. Take `*App` directly; their type signatures live with App. |
| `audit.go` | `(a *App) WithAuditLog(...)` is the public entry; the rest of the file (table creation, hook closures) is intrinsically tied to it. Could be split if the closures move out, but the win is small. |
| `secret.go` | `WithSecret` + HKDF key derivation for the app-wide secret (`GOFASTR_SECRET`). Subsystem keys are derived per purpose: the uihost session-signing key is handed to a mounted host at `Mount` time through the duck-typed `SetSessionKey([]byte)` seam (same cycle-breaking shape as `SetFanout`: the framework never imports uihost). Fanout attached + no secret = boot panic, because stateless session tokens minted on one replica must verify on every other. |
| `tx.go` | `(a *App) InTx(...)` is the public entry. The lower-level context helpers already moved to `framework/db`; this file is just App's wrapper. |
| `testharness.go` | `TestApp.App *App` field is used by tests. Over a hundred test files use `TestApp` / `TestHarness` unqualified inside `package framework`. Extracting requires either an interface refactor or qualifying every test. |
| `processmodule*.go` | Process-isolated third-party modules (#37). The supervisor, store, runner, sandbox, broker, and proxy are bound to `*App` (spawn under the app's lifecycle drainer, re-dispatch reverse calls through the app router, enforce the app's `RolePolicy`). `RegisterProcessModule` is the single `(a *App)` entry. See the process-module section below. |
| `role.go` | `Role` (all / serve / worker) + `WithRole` + `resolveRole`. The role decides at boot which responsibilities the binary assumes; the lifecycle engine (`host.go`) consults it to skip worker-scoped consumers (cron, queues, the outbox relay) or the HTTP surface, so it is read directly by the spine. An unknown role fails loudly in `NewApp`. |
| `setup.go` | `SetupRunner` interface + `WithSetup` first-run setup. framework defines the interface rather than importing `battery/setup` to avoid a layering cycle; the lifecycle engine owns the lifecycle (incomplete → wizard or headless run → atomic swap to the real handler). Only the HTTP host can serve the wizard; every other host refuses an interactive setup. |
| `export_data.go`, `erase_data.go` | `(a *App) ExportData` / `ImportData` / `EraseUserData`: data portability and right-to-be-forgotten. Both walk the App's entity registry plus the `core/datexport` registry, and all raw table access funnels through the SafeIdent-guarded path here, so they need the App's DB handle and migrate dialect. |
| `wellknown.go`, `agent_extras.go`, `authmd.go`, `oauth_resource.go` | The agent-readiness discovery endpoints (`/.well-known/api-catalog`, the MCP server card, Web Bot Auth JWKS, UCP/ACP docs, `/auth.md`, RFC 9728 protected-resource metadata). Each auto-serves when its precondition holds: entities registered, WithMCP mounted, or a host opt-in config, all of which is App state. |
| `mcp_manifest.go` | `/.well-known/mcp.json` (is-agentic mcp-server check): one document carrying both the flat endpoint/transport shape and the nested `mcpServers` map. Mounted with the server card under the same `WithMCP` gate; reuses wellknown.go's base/Vary/JSON helpers, so it needs nothing but App state. |
| `api_miss.go` | RFC 9457 `application/problem+json` for `/api/*`-prefixed misses: wraps the router's NotFound fall-through (`router.WrapNotFound`, installed by the lifecycle engine's route finalization after every mount) so an unmatched API path never lands on the UI host's HTML 404. The guarded prefix resolves from `AppConfig.APIPrefix` (default `/api`), which is App state. |
| `mcp_contracts.go` (+ `mcp_contracts_dev.go`) | Contract-catalog MCP tools (`contracts_list` / `_explain` / `_capabilities`) registered alongside `WithMCPIntrospection`; the dev file adds the verify/fix tools that read the source tree and exist only in the dev loop. Registration hangs off the App's `/mcp` server. |
| `mcp_control.go` | `WithMCPControl`: the mutating tools (`app_module_enable` / `app_module_disable`), separate from read-only introspection, plus `WithMCPGate` for caller gating. Outside dev they require `admin` (or `WithMCPControlGate`) and refuse embed grants; dev-implied control tools are ungated, loopback-bound, and marked `mcp.WithDevImplied` for withdrawal as one set; module-store persistence errors stay plain errors so `core/mcp` redacts them to `"internal tool error"`. |
| `semanticcoverage.go` | `RecordSemanticCoverage(t, app)` wires the app's router serve hook and the access/hook/event observers into the `semcov` recorder; `TestHarness` calls it automatically, and `GOFASTR_SEMANTIC_COVERAGE=1` enables it in a serving process. Needs `app.router`, so it stays with App. |

---

## Process-isolated third-party modules (#37)

A process module is a third-party binary the host **installs, upgrades,
crashes, and revokes without touching itself**, so it runs out of process.
The trust boundary is the stdio pipe (`core/moduleproto`, a full-duplex
JSON-RPC-2.0 codec); the host↔module wire is a purpose-built dialect, NOT
MCP (MCP is an optional module *surface* only). The load-bearing rules:

- **Crash isolation, not MCP transport.** `core/moduleproto` carries the
  wire; a child crash yields a buffered 503 on the inbound call, never a
  truncated 200, and never takes the host down.
- **The module holds zero DB credentials.** Every data op is a reverse
  `host.entity.*` call the capability broker checks as
  **module-grant ∩ caller-authority** and re-dispatches through the CRUD
  chokepoint (`crud.Redispatch`), so owner/tenant/permission all re-run.
  The required permission is derived from the trusted method, never a
  child-supplied string (the confused-deputy control). `CrossOwnerRead` is
  non-grantable to a module and stripped on the reverse path even for a
  delegated caller who holds it.
- **Two-layer gate.** Disabled → 404 (indistinguishable from uninstalled);
  enabled-but-not-Ready → 503 + `Retry-After`. `Ready` lives in the proxy
  handler because the router gate can only 404.
- **Fail-closed everywhere.** An untrusted module with no probe-passing
  sandbox backend never reaches Ready (no silent downgrade). A replica that
  cannot refresh desired state past its lease TTL drains its children, the
  deliberate inversion of the in-process `handleRemoteToggle` fail-open.
  Revoke = a `desired_generation` bump the restart circuit keys to.
- **The module never emits markup.** It returns a `ui.node.v1` tree the
  host validates (`core-ui/uinodev1`) and renders
  (`framework/uihost/uinoderender`). See `core-ui/ARCHITECTURE.md`.
- **Sandbox = observable outcomes, not syscalls.** `processmodule_probe.go`
  defines the P1–P7 conformance suite; per-OS wrapper backends live in
  separate build-tagged files (`_linux.go` using `bwrap` + `prlimit`,
  `_darwin.go` using `sandbox-exec`, `_windows.go` currently a fail-closed
  stub pending AppContainer/Job-Object/WFP support, and `_other.go`
  fail-closed), each declaring which probes it enforces on the host and
  failing closed on the rest. The Linux backend (bwrap for namespaces and
  mounts, `prlimit` inside them for the rlimits) conforms; stock
  macOS/Windows do not, and untrusted modules simply refuse to run there.
  On a root host bwrap starts as uid 65534, because the kernel exempts host
  root from RLIMIT_NPROC whatever namespace it is in.
- **The probe child is the host binary, dispatched from package init
  (#608).** The suite re-executes `os.Executable()`, so in production the
  probe child is the app itself. `processmodule_probe_child.go`'s `init`
  answers `GOFASTR_SANDBOX_PROBE` before `main`, so no host can forget a
  hook, and nothing ships beside the binary. Rejected: an exported
  `ProbeChildMaybeRun()` every `main` calls first (forget it and the
  probe boots a second copy of the app), and a dedicated helper binary
  (every deploy carries it, and the probe then proves the helper's
  confinement, not the app's). The cost: inits that sort ahead of the
  framework's run inside the probe child. `App.ProcessModuleSandbox`
  probes once per App, lazily, on the first untrusted registration;
  `WithSandboxBackend` overrides the host default.

The full converged design (transport, capability model, sandbox contract,
migration/DDL isolation, lifecycle, UI validator, phasing, go/no-go gate)
is issue #37's design comment and `framework/docs/content/process-modules.md`.

---

## Cycle-breaking interfaces

When a subpackage needed something from framework root, the answer was
**never** to back-import. Three patterns kept the graph acyclic:

### `entity.Registry` interface

```go
// framework/entity/registry.go
type Registry interface {
    All() map[string]*Entity
    AllSorted() []*Entity
    Get(name string) (*Entity, error)
}
```

(The companion `entity.VersionedRegistry` adds `GetVersioned(name, version string) (*Entity, error)`.)

`*framework.Registry` satisfies this implicitly. Used by:
- `migrate.AutoMigrate(db, registry entity.Registry)`
- `migrate.DiffSchema(ctx, db, registry entity.Registry)`
- `dsl.BuildDSLQuery(registry entity.Registry, input string)`
- `crud.CrudHandler.Registry entity.Registry` field

### `db.Executor` interface

```go
// framework/db/db.go
type Executor interface {
    QueryContext(ctx, query, args...) (*sql.Rows, error)
    QueryRowContext(ctx, query, args...) *sql.Row
    ExecContext(ctx, query, args...) (sql.Result, error)
}
```

Both `*sql.DB` and `*sql.Tx` satisfy this. `framework.DBExecutor` is
kept as a type alias (`type DBExecutor = db.Executor`) for back-compat.
Used by `crud.CrudHandler`, `slowquery.SlowQueryLogger`, the eager
loaders.

### `db.Beginner` + `db.WithTx`/`db.TxFromContext`

```go
// framework/db/db.go
type Beginner interface {
    BeginTx(ctx, opts) (*sql.Tx, error)
}

func WithTx(ctx, tx) context.Context
func TxFromContext(ctx) (*sql.Tx, bool)
```

Both `App.InTx` (framework root) and `CrudHandler.inTx` (crud) call
into `db.WithTx` / `db.TxFromContext`. The previous private
`contextWithTx` helper would have created a cycle when the methods
ended up in different packages.

### `db.CommitQueue` + `db.WithTxQueue`

```go
// framework/db/db.go
type CommitQueue struct{ /* mutex, fns, drained */ }
func (q *CommitQueue) Add(fn func())
func (q *CommitQueue) RunAfterCommit()

func WithTxQueue(ctx, tx) (context.Context, *CommitQueue)
func CommitQueueFromContext(ctx) (*CommitQueue, bool)
```

Work that must run only if the transaction commits — live-bus event
emissions staged by CRUD writes that joined the tx. The tx OWNER
attaches the queue (`App.InTx` and crud's `inTx` both use `WithTxQueue`
instead of bare `WithTx`), drains it after `Commit` returns nil, and
drops it on every other exit path.

This replaced a goroutine that polled `SELECT 1` on the live `*sql.Tx`
to learn when it resolved: that statement races the owner's own
statements on the transaction's single connection, and the interleaved
wire protocol crossed their results (#353 — an `INSERT … RETURNING`
scanning `sql.ErrNoRows`). The poll survives only for a caller-owned tx
wrapped with bare `db.WithTx`, where there is nothing else that can
learn the tx's fate; callers who own their transaction should prefer
`WithTxQueue` and drain after commit themselves.

---

## Conventions established along the way

### When the framework can't do what the app intended, it screams

Configuration the framework accepts but cannot act on is a bug in the
framework's manners, not the app's problem. The Nexus retrospective (#78)
paid a debugging session each for a seed that swallowed its error, a
router param syntax that just 404'd, and grants persisted against
capabilities that never existed. The rule that came out of it: accepting
input that will silently have no effect requires a loud `slog.Warn`
naming the exact thing that won't work (with a nearest-match suggestion
where one exists, as in the capability registry's dead-grant warning), or
an error where the caller can act on one. Silent no-ops, best-effort
fallbacks that hide their fallback, and errors swallowed into defaults
all fail review. When in doubt, scream.

### Every phase that starts work joins the stop hand-off

A lifecycle phase that starts batteries, hooks or loops coordinates
with `Shutdown` under `serverMu`, wherever and whenever it runs. Boot
does it through `booting`. The deferred start that interactive setup
postpones (`startDeferred`) runs after boot ended, from the setup
swap, and the PR #673 review (2026-11) found it racing the teardown.
An HTTP drain that timed out on the wizard's request, or a
`SetupRunner` calling swap from its own goroutine, let `StopAll` run
while `Batteries.StartAll` was still starting batteries. A swap after
`Shutdown` started batteries that nothing would stop.

The fix made it a phase like boot. It checks for a stop and marks
itself running (`deferredStarting`) in one critical section. A
`Shutdown` that finds it running cancels the lifecycle context and
hands the teardown over, and whichever phase ends last runs it
(`takeHandoffLocked`). Two details carry over to any new phase. The
handed-off teardown runs on its own goroutine, because the phase may
be inside a request the HTTP drain waits for. And the phase ends on
every path, a panic's included: a phase left marked running takes
every later `Shutdown`'s teardown and never runs it.

Inside a phase, check for a stop before each step that starts
something, not only between hooks. The check after
`Batteries.StartAll` is the only thing in front of the process-module
loops, and a test that asserts only on `OnStart` hooks passes with it
deleted (`TestStopDuringBatteryStartSkipsProcessModuleLoops` asserts
on the loops).

### Pre-rename to avoid package shadowing

Local variables named `entity` and `crud` were renamed to `ent` / `ch`
across the codebase **before** moving the matching packages. Inside a
function with `func f(entity *entity.Entity)`, Go resolves `entity.X`
in the body against the local var, not the package, so any
reference to a package-level symbol in the same function is impossible.

If you add a local var that would shadow a subpackage import, rename it
first.

### Field-key collisions in struct literals

`gofmt -r 'X -> pkg.X'` rewrites struct field keys too, producing
invalid Go like `Foo{pkg.Index: 0}`. After every gofmt -r pass on a
package whose exports overlap with field names anywhere in the tree
(`Entity`, `Index`, `Required`, `Unique`, `Relation`, `SoftDelete`),
search for `pkg.Sym:` and undo the rewrite where it lands on a field
key. **Do not** undo `case pkg.Sym:`. Those are switch labels and
need to stay qualified.

### Test placement

- **Per-feature internal tests** that read unexported helpers stay in
  the same package as the helper (`framework/cron/cron_test.go`,
  `framework/access/`).
- **Cross-feature tests** (e2e, integration, openapi conformance,
  typed-repo end-to-end) stay at the framework root and exercise the
  facade.
- **Tests that compose the App spine** (almost all of them, since they call
  `NewApp`, `WithDB`, `TestHarness`) must stay at the framework root
  unless they're rewritten to import `framework` as an external test
  package, which only works for tests that don't need internal access
  to the package they're testing.

### Promotions across new boundaries

When a previously-unexported symbol crosses a new package boundary,
prefer **promotion** (rename to exported) over moving to `internal/`.
Promotion shows up in the public API but is documented in the comment;
`internal/` would hide it but break the test surface for free.

Promotions made during the reorg:
`cron.RunOnce`, `event.Snapshot`, `slowquery.TrimSQL`,
`migrate.SQLType/SQLDefault/ReadLiveColumns*/DetectDialect`,
`crud.NormalizePath`, `crud.BatchResponse`,
`crud.ApplyTenantScope/Count/Update/Delete`, `crud.InjectTenant`,
`crud.ApplySoftDeleteFilter/Count`,
`entity.Condition.SQL()`, `entity.Condition.Args()`.

### Agent-onboarding inventory (`agents.md` per package)

Each `battery/*` and every framework subpackage worth surfacing to an
agent ships an `agents.md` next to its source files plus an `agents.go`
that does:

```go
package mybattery

import (
    _ "embed"
    "github.com/DonaldMurillo/gofastr/framework/agentsinv"
)

//go:embed agents.md
var agentsMarkdown string

func init() {
    agentsinv.Register(agentsinv.Entry{
        Name:       "mybattery",                     // dir name
        Kind:       agentsinv.KindBattery,           // or KindFramework
        ImportPath: "github.com/.../battery/mybattery",
        Markdown:   agentsMarkdown,
    })
}
```

Why a registry instead of file globs:

- Importing the battery = its snippet is in scope. No central allow-list
  to update on every new battery.
- `cmd/gofastr/internal/agentscmd` blank-imports the batteries it
  inventories, then walks `agentsinv.All()` to write `AGENTS.md` (see
  `framework/agentsinv/inventory.go`).
- An empty `agents.md` is filed under `MissingMarkdown`; `gofastr agents
  init|sync` prints it as a nonfatal warning. A file the `//go:embed`
  directive names but that is missing is a Go build error before init ever
  runs.

Per-battery `agents.md` content lives next to the code it documents.
Treat it as a short "use this when / shape / don't reinvent" reference
for AI agents, not as a user manual.

### Naming collisions with `core/`

Several `core/` packages share names with what subpackages would want:

| Subpackage rename | Why |
|---|---|
| `framework/entity` (not `framework/schema`) | `core/schema` is imported as `schema` across hundreds of framework files |
| `framework/migrate` aliases `core/migrate` as `coremig` inside its own files | self-name collision |
| `framework/openapi` forces `app.go` to alias `core/openapi` as `coreoa` | same as above |

If you add a subpackage, grep `core/` for name conflicts first.

---

## How to extract a new subpackage (recipe)

1. **Confirm it's actually a leaf.** Grep the file for references to
   `*App`, `(a *App)`, or App methods. If any of those exist, the file
   stays in framework root or needs an API redesign first.

2. **Pre-rename shadowing locals.** If the future package name
   (e.g. `tenant`) appears as a local variable name anywhere in the
   tree, rename to a non-conflicting form before moving anything:
   ```bash
   for f in framework/*.go; do gofmt -r 'tenant -> tenantID' -w "$f"; done
   ```

3. **Move with `git mv` and rewrite the package declaration:**
   ```bash
   mkdir -p framework/<pkg> && \
   git mv framework/<file>.go framework/<pkg>/<file>.go && \
   sed -i '' '1s/^package framework$/package <pkg>/' framework/<pkg>/<file>.go
   ```

4. **Qualify every caller** with `gofmt -r` per exported symbol:
   ```bash
   for sym in Sym1 Sym2 …; do
     for f in framework/*.go; do
       gofmt -r "${sym} -> <pkg>.${sym}" -w "$f"
     done
   done
   goimports -w framework/*.go
   ```

5. **Undo struct-field-key collisions** (see convention above).

6. **Build and fix.** Common categories of failure:
   - Test access to unexported helpers → promote in the new package.
   - Methods on a moved type referenced from framework root → the
     method must travel with the type (Go's package-locality rule);
     either add a wrapper at the call site or move the calling file
     too.
   - External callers using `framework.Sym` → add a re-export in
     `framework/reexports_<pkg>.go`.

7. **Keep tests that compose `App` at framework root.** They use the
   facade re-exports; that's the whole point of the facade.

8. **Run the full suite and repo gates**, including external consumers:
   `./scripts/test-all.sh` (or `make test-all`; note `make test` runs
   affected packages with `-short`), plus `go run ./cmd/primitives lint`
   and `go test ./stability/...` (every new package needs a stability
   classification and primitive ownership). Browser/integration packages
   (`examples/site`, `examples/meridian`, `core-ui/runtime`,
   `framework/headless`, `cmd/gofastr` E2E, etc.) run isolated in
   `scripts/test-all.sh` to exercise the full SSR + island + widget stack
   end-to-end.

---

## What I recommend NOT doing

- **Do not** add a new subpackage just to make `framework/` smaller.
  Each subpackage justified its own move: pure data/helpers, or a
  cluster of related types. Single-file extractions of methods on
  `*App` are not worth the API churn.

- **Do not** delete the facade re-export files. They are the seam
  that lets external code keep using `framework.X`. Removing them
  is a breaking change for every consumer. The root spelling is the
  public API, not a shim awaiting removal. Generated code and the docs
  write it (`framework.EntityConfig`, `framework.EntityDeclaration`);
  the subpackage paths are for plugin authors and codegen that want a
  narrow dependency graph.

- **Do not** bypass the `entity.Registry` / `db.Executor` interfaces
  by adding a back-import to framework root. If a subpackage needs
  more than the interface offers, extend the interface. Don't reach
  for the concrete type.
