# The gofastr CLI

One binary covers scaffolding, hot reload, migrations, contract verification, SDK/CLI generation, static exports, deployment, and offline docs.

## Install

With Go 1.27.5+:

```bash
go install github.com/DonaldMurillo/gofastr/cmd/gofastr@latest
```

To install the CLI binary itself without compiling it from source, use the prebuilt installer from [GitHub Releases](https://github.com/DonaldMurillo/gofastr/releases) (building and running GoFastr apps still requires Go 1.27.5+):

```bash
# macOS / Linux
curl -fsSL https://github.com/DonaldMurillo/gofastr/releases/latest/download/install.sh | sh
```

```powershell
# Windows
irm https://github.com/DonaldMurillo/gofastr/releases/latest/download/install.ps1 | iex
```

Run `gofastr help` for an overview or `gofastr <command> --help` for every flag.

## Scaffold

- **`gofastr init <name>`** (or `gofastr init .`): scaffold a flat GoFastr app—`main.go`, `layout.go`, `screens.go` (shared layout, progressive hydration slider, local signal counter, and server island), `screens_auth.go`, `entities/entities.go`, `migrations/`, `static/`, `gofastr.settings.yml`, `.env`, git, and agent onboarding files: `AGENTS.md` (dev loop, rules and a battery table), a `CLAUDE.md` holding only `@AGENTS.md`, and `.claude/skills/gofastr-host/SKILL.md`. Every template writes the same `CLAUDE.md`; `barebones` writes its own short `AGENTS.md` and no skill.
  - Every template includes a [project registry](building-with-agents.md#project-rules) in `primitives/`, a `main_test.go` with tests named by the registry, and Codex hooks. Framework templates also include Claude Code hooks. In an existing directory, `init` preserves your registry and `main_test.go`. It skips the starter tests if either exists or another test file in the root package already declares a starter test name. If a template switch would leave incompatible starter tests, `init` stops before writing files. Adapt the tests and rules first or use `--reinit` to refresh only agent guidance.
  - `init` scaffolds tracked local Git hooks in `.githooks/pre-commit` (`gofastr primitives check --staged` and `gofastr verify --no-vet --changed`) and `.githooks/pre-push` (`gofastr verify --strict --changed` and `go test -race` on changed packages), plus `scripts/pr-review-findings.sh` for PR review gating, and sets `core.hooksPath .githooks` automatically on a fresh repository. In a fresh clone, run `gofastr primitives install-hooks`. Existing hooks, custom hook paths, agent settings and project rules are preserved even with `--force`. When switching templates, adapt starter tests that still use helpers from the old template. `init` stops before replacing those helpers, even with `--force`. Plain `--reinit` leaves the registry, tool declaration and hooks alone; add `--guardrails` to install missing hooks, scripts and settings into an existing project.
  - `--ci`: opt-in flag that writes a `.github/workflows/ci.yml` template (omitted by default so private GitHub repositories do not spend Actions minutes unexpectedly). Works with both `gofastr init <name> --ci` and `gofastr init . --reinit --ci`.
  - `--guardrails`: with `--reinit`, also install missing tracked `.githooks/`, `scripts/pr-review-findings.sh`, agent hooks and default `gofastr.settings.yml` guardrail rules without overwriting customized files (hand-written `AGENTS.md` with no auto-generated markers or legacy `gofastr-host/SKILL.md` without its generated header are preserved with a warning unless `--force` is passed; malformed marker pairs still error).
  - `--template=<name>`: pick a starter template:
    - `fullstack` (default): shared layout, progressive hydration, signal, server island, SQLite/Postgres, `posts` entity, auth screens, and MCP.
    - `ui`: shared layout, progressive hydration, signal, and server island without database, entities, or auth.
    - `minimal`: blank framework + UIHost `HomeScreen` with no database, entities, auth, or layout (used in [Get started](get-started.md)).
    - `barebones` (alias `core`): standalone `core/` router, typed JSON handler, and HTML rendering in a single `main.go`. The generated test exercises both routes and records coverage.
  - `--no-entity`: alias for `--template=minimal` (omits the sample `posts` entity, auth screens, database wiring, and starter layout).
  - `--no-git`: skip running `git init` and installing the local pre-commit hook (`init` also automatically skips creating a nested `.git` repository when the target directory is already inside an existing Git worktree).
  - `--db=sqlite|postgres`: pick the database driver for `fullstack` (default `sqlite`).
  - `--module=<path>`: set the Go module path.
  - `--reinit`: refresh agent onboarding files (`AGENTS.md`, `CLAUDE.md`, `.claude/skills/gofastr-host/SKILL.md`) in an existing project without touching Go code (cannot be combined with `--template`, `--no-entity`, `--no-git`, `--db`, or `--module`). `AGENTS.md` is synced between its markers; `CLAUDE.md` is left alone if modified unless `--force` is passed; the host skill is rewritten while it keeps its generated header, and a header-less (hand-authored) skill aborts the refresh unless `--force` is passed. When upgrading a `barebones` app to `framework/`, delete `AGENTS.md`, run `gofastr agents init`, then `gofastr init . --reinit` to add the host skill.
- **`gofastr new handler <name>`** / **`gofastr new route <path>`**: scaffold a single handler file or print a validated route registration (`--method`, `--path`, `--handler`).
- **`gofastr new component [slug]`**: list available [component starters](codegen.md#component-starters) or write one Go file in the current package. Use `--dry-run` after the slug to print the source instead.
- **`gofastr agents init|sync|skill [dir]`**: `init` writes `AGENTS.md`, `sync` rewrites only the battery table between its `<!-- gofastr-batteries:start -->` and `<!-- gofastr-batteries:end -->` markers while keeping your notes outside them, and `skill` writes the Claude Code host skill (rewriting it while it keeps its generated header; `skill --force` overwrites a hand-authored skill without that header).
- **`gofastr theme init`** / **`gofastr theme edit`**: write an owned `theme/theme.go` (`--out`, `--force`) or launch the live browser theme editor (`--addr`, `--out`, `--force`, `--no-open`).

## Project rules

Run **`gofastr primitives`** in the app. The CLI uses the GoFastr version in your project's `go.mod` with no separate install. You can look up the rules immediately after `gofastr init` pins a release. The CLI resolves the tool in the selected module using temporary copies of `go.mod` and any `go.sum`. This works before `go mod tidy` and preserves your module files. See [Building with agents](building-with-agents.md#project-rules) for the starter rules and an example.

| Task | Command |
| --- | --- |
| List north stars or top-level primitives | `gofastr primitives` or `gofastr primitives list --all` |
| Find relevant rules before starting | `gofastr primitives about changing a handler` |
| Find a file's owners and rules | `gofastr primitives for main.go` |
| Read a north star or primitive | `gofastr primitives show architecture` |
| Check the working tree or the Git index | `gofastr primitives check` or `gofastr primitives check --staged` |
| Install the pre-commit hook after cloning | `gofastr primitives install-hooks` |
| Validate the registry, limits, north-star coverage, twins and guide references | `gofastr primitives lint` |
| Require strict checks even if the project opts out | `gofastr primitives lint --strict` or `gofastr primitives check --strict` |
| Generate import tests or check for stale files | `gofastr primitives gen` or `gofastr primitives gen --check` |
| List review questions | `gofastr primitives judge` |
| Plan or run tests against changed guards | `gofastr primitives prove --plan` or `gofastr primitives prove` |
| See how rules are verified | `gofastr primitives assurance [id]` |
| Build a deterministic pre-edit work plan | `gofastr primitives plan <task>...` |
| Compile plain English into a check or obligation YAML snippet | `gofastr primitives compile-rule [--primitive <id>] <english>...` |

`lint`, `check` and the agent Stop hook run strict checks by default in every project. To opt out, set `strict: false` under `primitives` in [`gofastr.settings.yml`](settings.md#the-primitives-section). Add `--strict` to `lint` or `check` to override it for one run.

The GoFastr checkout declares the same tool as a new app, so `gofastr primitives` runs the local checker there too. In a nested Go module, the checker, settings and CLI version warning use the nearest module with a registry. If that module sits inside a larger Git checkout, change reports use paths relative to the module and omit changes outside it. See [Using primitives in another Go module](building-with-agents.md#using-primitives-in-another-go-module) for setup, optional Go file ownership checks, custom analyzer and contract paths, and the Go API.

Use `--base <ref>` with `check`, `judge` or `prove` to choose the comparison point, `origin/main` by default. They compare with the commit your branch shares with it, so commits it gained since are not counted as yours; `stop` does the same. For a committed range use `check --range <a...b>`. With `check`, pick at most one of `--staged`, `--base` and `--range`. Add `--json` to `check`, `judge`, `assurance`, `plan` or `compile-rule` for a machine-readable report. The generated agent hooks send events to `gofastr primitives hook` and `gofastr primitives stop` on standard input. CLI plugin hooks receive empty standard input for those two commands.

`check --json` reports settings errors in `problems` alongside lint findings and rule edits. If a registry file cannot be parsed, the report contains the parse findings and the review stops. Both cases exit 1.

If the checker cannot start, for example after a broken `go.mod` edit, `stop` asks the agent to fix it once. A repeated Stop event with the continuation flag set can finish. The edit hook stays silent. During `prove`, progress appears as each file is tested. If you interrupt it, wait for the command to restore the source before editing again. An interrupted run exits 130.

## Daily development

- **`gofastr dev`**: run the dev loop—rebuilds on save, swaps the new build into open tabs, runs contract checks on changed files, and gives coding agents its build errors, output and app tools over MCP ([dev-livereload](dev-livereload.md#dev-loop-and-agents)). It builds the app with the `gofastr_dev` build tag added to any tags in `GOFLAGS`, which links the [contract analyzers](contracts.md) a deployed app leaves out; `gofastr desktop run` does the same.
  - Flags: `--dir <path>`, `--pkg <pkg>`, `--addr <host:port>` / `-p <port>`, `--no-a11y`, `--no-mcp` (no dev MCP tools and no build and output record).
  - **`gofastr dev mcp`** `[--dir <path>]`: the stdio MCP server an agent's client runs. New apps, except barebones, list it in `.mcp.json`. It stays connected while the app builds, fails or restarts, and gives the agent a browser, requests, the database and the app's users ([the tools](dev-livereload.md#dev-loop-and-agents)).
  - Previews: `--share=lan|cloudflare`, `--share-routes` (Cloudflare), `--share-qr`, and `--json`. See [Development previews](local-network.md#development-previews).
  - While building or after a compile error, the server responds `503` with the build error rather than dropping connections.
  - On Unix, interruptible dev and desktop builds keep a process-group holder until cleanup finishes. Shutdown kills compiler/linker descendants, and cleanup cannot signal an unrelated group that reused the build process ID.
- **`gofastr devtools [dir]`** / **`gofastr devtools --zip=<file.zip> [--version=<v>]`**: write the browser extension that adds a GoFastr tab to Chrome's DevTools, with the page's islands, signals, requests and events, and, under `gofastr dev`, the server's log and the app's pages. The Events tab records `gofastr:requestnavigate` when a hydrated control asks the host router to navigate, as well as `hui:upload-*` file-upload lifecycle events. The default directory is `$XDG_DATA_HOME/gofastr/devtools` or `~/.local/share/gofastr/devtools`. `--zip` packs it into one file to hand out or upload to an extension store ([Browser DevTools panel](devtools.md)).
- **`gofastr build`**: run codegen, `go vet`, accessibility checks, embed checks, contract verification, and `go build -trimpath -ldflags="-s -w"` (merged with any `-ldflags` in `GOFLAGS`, default output `bin/server`).
  - For a nested `--pkg`, the build checks the full project from the working directory, including its baseline. It uses project source and coverage to check deferrals in the selected package’s settings. With `--no-contracts`, both sets of deferrals still apply.
  - Flags: `-o`/`--output`, `--pkg`, `--ldflags` (native builds only; incompatible with `--target` and `--check`), `--no-generate`, `--no-a11y`, `--no-embed-check`, `--no-contracts`, `--allow-unverified-embeds`.
  - `--target=browser` or `--target=cloudflare`: compile the app to WebAssembly and write the files that run it there (default `dist/browser` or `dist/cloudflare`). Both are experiments and not supported yet. The build names each package that cannot work there and stops if one does not compile ([WebAssembly builds](wasm.md)).
  - `--check` with `--target`: only run that package check, and for Cloudflare the check of the app's size. `--env-file <path>` with `--target=browser`: the app's environment, which anyone can read.
- **`gofastr test [flags] [packages]`**: run Go tests (`./...` by default). Supports `--run`, `--bench`, `--timeout`, `--race`, `--cover`, `--short`.
  - Test logs are printed with terminal control characters removed. Long log lines do not change whether a test passes or fails.
- **`gofastr docs [topic]`**: browse embedded docs offline (`--list`, `--grep <term>`).
- **`gofastr docs serve`**: serve the docs site locally on `127.0.0.1:8083` (`--open`, `--port`, `--release vX.Y.Z`, `--refresh`, `--dir <path>`, or `--full` for live interactive demos).

## Verification & audits

In a trusted app directory, `gofastr verify` runs tests and checks public pages in Chrome for accessibility, SEO and Core Web Vitals. [Builds](contracts.md#deferring-work-until-production) require current browser evidence for screen apps and block unresolved deferrals even with `--no-contracts`.

For a nested main package, run `gofastr verify --pkg ./cmd/server` and
`gofastr build --pkg ./cmd/server` from the same project root. Both use
project-wide evidence. Browser discovery follows the selected program's
Go dependencies, so a worker can share a project with a web app without
starting Chrome. Entering the project through a symlink preserves the same
package identity. Pass a main package directory or import path to
`--pkg`. Individual Go files cannot identify the whole program for a browser
audit. Use `gofastr verify cmd/server` only when
`cmd/server` itself is the project you want to check.

With `gofastr verify --json`, a failed app test or browser run returns a
report with `passed: false` and the failure in `analyzerErrors`. The command
exits with status 1.

- **`gofastr defer <rule> --route <path> --reason <text>`** records a specific decision in `gofastr.settings.yml`. Inspect with `gofastr verify --deferred` and remove verified fixes with `gofastr defer --clean`.
- **`gofastr audit seo --url <origin>`** runs the [public page audit](seo.md#browser-audit) against one server.
- **`gofastr verify [capability...]`**: check your app against the contract rules covering routing, permissions, security, data, entities, architecture, rendering, accessibility, performance, testing, AI, quality, and meta ([contracts](contracts.md)).
  - `--report`: print what the project uses, what it writes by hand that GoFastr already has, and which protections are off, with the reason on record for each ([report](contracts.md#ask-why)).
  - `--audit`: also run the optional GoFastr code/recipe/hygiene audit alongside `verify` (a blocking finding from the audit exits 1, a broken `code_audit:` section exits 2; `--json` attaches `"code_audit"`).
  - `--list` / `--explain <rule>`: inspect rules, rationale, and worked fixes.
  - `--fix` / `--rule <id> --fix`: apply mechanical fixes and re-verify.
  - `--changed[=<ref>]`: report only findings in touched files (for pre-commit hooks and PR checks).
  - `--strict --baseline-write`: baseline existing debt so only new findings fail.
  - `--suppress --reason <text>`: record matched findings under `contracts.allow` in `gofastr.settings.yml` (narrow with `--rule`, `--file`, `--function`, `--match`, or `--changed`).
  - `--json` / `--sarif <file>`: machine-readable output (each JSON finding includes its full rule text).
  - `--analyzer <name>`, `--config <file>`, `--no-vet`, `--no-complexity`, `--no-dupl`, `--max-complexity <n>`, `--dupl-tokens <n>`, `--allow-commands`.
- **`gofastr audit a11y --url <base>`**: run a live axe-core accessibility scan in light and dark mode, and report a second skip link (`--email`, `--password -` reads from `GOFASTR_AUDIT_PASSWORD` or stdin).
- **`gofastr audit ui --url <base>`**: run the 3-tier UI/UX layout, interaction, and advisory taste auditor (horizontal overflow, feedback layout shifts, sidebar scroll-out, visual hierarchy, focus-ring clipping, `100dvh` overlay bounce across top-level and `@layer`/`@media`/`@supports` CSS rules, HTTP 500 error-recovery wedges under `--probe-mutations` bypassing native HTML5 form validation, Taste Profiles, offline local S1 + optional BYO-LLM contact-sheet escalation). Exits 1 on a blocking defect, an unreachable page, or when it checked no page, and lists what it could not check ([UI audit](audit-ui.md#what-counts-as-a-failure)).
- **`gofastr audit code [flags]`** / **`gofastr audit code recipes [topic] [--json]`** / **`gofastr audit code hook`**: run the 3-tier recipe-nudge and app-hygiene auditor (hand-rolled HTML/auth/middleware/UI/jobs/SSE/uploads, unverified webhooks, tenant wiring/scoping, unguarded sensitive GET routes, missing tests, seamless `--promote`/`--demote` between `audit code` and `verify`, and Pass 2 pure-Go GGUF / Local S1 triage via `--dir` / `--model`; exits 1 on a blocking finding or an analyzer that did not run, which it lists under `errors` in the JSON, and 0 on nudges), look up canonical GoFastr recipes (`recipes`), or run the PostToolUse edit hook (`hook`) ([UI & Code Audit](audit-ui.md)).
- **`gofastr audit taste profile|label|train`**: inspect active Taste Profiles, record pairwise UI preferences, and fit local Bradley-Terry taste weights in pure Go ([UI audit](audit-ui.md)).
- **`gofastr audit model status|install|verify [--code]`** manages the optional local GGUF models. The code model serves `gofastr audit code`, `verify --audit`, MCP `dev_verify` and post-edit hooks. `install` downloads the pinned `audit-s1-v1` release (~219 MB for the UI, ~369 MB for code) and checks its SHA-256, or takes `--file` or `--url` for your own model. See [model selection and fallback](audit-ui.md).
- **`gofastr audit deps`**: list the calls to global registration APIs in a source tree, and any [unmounted](unmount.md) packages.

## Generators & packages

- **`gofastr validate <gofastr.yml>`**: validate an app spec (including unscoped-PII checks) without writing files.
- **`gofastr generate app <gofastr.yml>`**: one-shot scaffold of a full app as plain Go you own ([app spec tutorial](tutorial-app-spec.md)), enforcing the same unscoped-PII refusal as `gofastr validate`. Use `--add`, `generate entity <name>`, or `generate screen <name>` (`--from-a11y=<file>`) to add to an app-spec project. With `--add --dry-run`, the preview omits a client from the updates if the real run would preserve it as application-owned. In an `init` starter, `generate screen` creates one new file and adds just the registration to `main.go` when the starter mount and existing routes can be checked. Otherwise, it leaves wiring to you and includes `manual_registration` in `--json` output.
- **`gofastr generate [--config <file>] [--watch]`**: run configured generators from `gofastr.settings.yml` ([codegen](codegen.md)).
- **`gofastr generate endpoints`**: regenerate derived `entities/endpoints.gen.go` registrations from `gofastr.settings.yml` ([endpoints](endpoints.md)).
- **`gofastr generate styles [patterns]`**: check `*.tokens.css` and `*.style.css` files against theme tokens, emit typed `*_tokens.gen.go` / `*_style.gen.go` bindings, and write `.gofastr/tokens.css` for editor completion ([theming](theming.md#app-tokens-in-css-nametokenscss)).
- **`gofastr generate package [<name>]`**: copy a canonical chrome package (`siteheader`, `sitefooter`, `docpage`) into your module as owned code (`--out`, `--dry-run`).
- **`gofastr generate client`**: rebuild `entities/client/client.go` from `entities/*.go` (`--force`, `--dry-run`, `--json`).
- **`gofastr generate sdk`**: generate a Go module and JS/TS client from your entities or `--from-openapi <path|url>` ([sdk](sdk.md)).
- **`gofastr generate cli`**: generate a branded customer terminal client with scoped API-token auth ([app-cli](app-cli.md)).
- **`gofastr pack [app-dir]`**: export a best-effort, lossy `gofastr.yml` snapshot of an app's declarable shape (reads secrets back from `.env` when present, and fails if `.env` is malformed or unreadable). It fails on an entity setting it cannot read, and names the entity, the setting, and the file, line and column. Pack reads literals: `OwnerField: "user_id"`, `MultiTenant: true`, `CRUD: boolPtr(false)` or `new(false)`, `Max: floatPtr(80)` (a helper of any name works for `Max` and `Min`), and constants of the framework such as `schema.String`, `framework.RelManyToOne` and `framework.Anyone`. It refuses a value, or a whole config, held in your own constant or variable, an expression, any other helper or method call (`WithTimestamps(true)` on the config is read), a config or struct without field names, and a key `EntityConfig` does not have. Skipping such a value could turn CRUD routes back on, or lose the tenant, owner or soft-delete setting that keeps one user's rows from another. To fix it, write the value inline. It treats access limits outside the entities the same way. A screen packs its access only from `WithPolicy(authPolicy("/login", "editor"))`, with the role written inline; pack reads past `guestPolicy(home)` and refuses any other policy, two different roles on one screen, and a create screen whose policy differs from its list's. A nav item needs named fields and at most one inline role in `Roles`. In `app.go` and `main.go`, pack refuses an `AdminRole` or `NoLLMMD` that is not a literal, the limits the app spec cannot hold (`Authorize`, `Entities` or an `AllEntities` that is not `true` in `admin.Config`; `InviteOnly` and `DefaultRoles` in `AuthConfig`), any of these assigned after the config literal, and `WithPublicOpenAPI()` or `WithPublicLLMMD()` under an `if` or `case`. Pack does not read a limit you set in a file of your own, such as an admin configurator; after packing it lists that file as hand-written. The app spec supports only column indexes. If an index sets `Expression` to a non-empty string or a value pack cannot read, pack names the entity and index and stops before writing YAML. Pack does not read `Endpoints`, `Seed`, `SeedFS`, `SeedPath`, `Unmanaged`, `LenientFilters`, `AllowedFilterParams` or `Renames`; after packing it names the file that sets one. `generate client`, `sdk`, `cli` and `endpoints`, and `gofastr build`, read past a setting pack refuses, except a field key the spec cannot hold and a field's `Type`, `AutoGenerate`, `Max` or `Min` or a relation's `OnDelete`, where they fail too.
- **`gofastr unmount <package>`** / **`gofastr remount <package>`**: copy a GoFastr package into your repo to customize it, or switch back ([unmount](unmount.md)).

## Database & shipping

- **`gofastr migrate up|down|status|generate|force|repair`**: manage versioned SQL migrations with checksum and dirty-state guards ([migrations](migrations.md)); `repair` fixes legacy SQLite owner keys ([SQLite driver](sqlite-driver.md)). An app that ends `main` with `framework.Main` or `framework.MainFunc`, as `gofastr init` and `gofastr generate app` write it, also applies its schema with `./app migrate` and generates SQL migrations directly from its Go entity declarations with `./app migrate generate <name>` (or `go run . migrate generate <name>`, no `gofastr.yml` needed), without this CLI ([deploy](deploy.md#running-migrations-from-the-app-binary)).
- **`gofastr export [--base /sub] [--pkg ./cmd/web] <dir>`**: render every static route—and any dynamic route implementing `StaticPaths`—to static HTML + assets (and site search index if mounted) ([static export](static-export.md)).
- **`gofastr deploy <user@host>`**: cross-build for the server's Linux CPU (x86_64, aarch64, 32-bit ARM), copy over SSH, install/restart a systemd unit, and verify `/healthz` with automatic rollback on failure ([deploy](deploy.md)).
  - Subcommands: `deploy rollback <user@host>`, `deploy status <user@host>`.
  - Use `--domain shop.example.com` for Let's Encrypt HTTPS on port 443. Repeat for additional names. Add `--email ops@example.com` for a contact or `--staging` to try with untrusted certificates.
  - Other flags include `--name`, `--pkg`, `--bin`, `--env-file`, `--port`, `--health`, `--wait`, `--keep`, `--ssh-port`, `-i`.
- **`gofastr release --version=<semver> [--pkg <pkg>] [--url <https-url>]`**: cross-build macOS/Linux/Windows archives, `checksums.txt`, and `install.sh` / `install.ps1` installers (`--service` wires OS service install) ([release](release.md)).
- **`gofastr upgrade [--to vX.Y.Z] [--from vX.Y.Z] [--apply]`**: list breaking changes and exact affected source lines between your `go.mod` version and the target release; `--apply` updates `go.mod` ([upgrading](upgrading.md)).

## Telemetry, desktop & extras

- **`gofastr telemetry stats|logs|requests|issues|request`**: inspect on-disk logs and traces written by `battery/telemetry`, even when the app is stopped ([telemetry](telemetry.md)). Supports `--dir`, `--app`, `--since`, `--limit`, `--route`, `--level`, `--grep`, `--failed`, `--slow`, `--json`.
- **`gofastr desktop run|build|install|uninstall|types|keygen|feed`**: run and package pure-Go OS WebView binaries/bundles (`--format=deb` or `tar.gz` on Linux), manage per-user Linux installs, emit TypeScript bridge types, mint signing keys, and build signed update feeds ([desktop](desktop.md#the-gofastr-desktop-verbs)).
- **`gofastr plugin list|add|remove|trust|untrust|doctor`**: register and verify external CLI plugins (such as `gofastr-native`), trust repo-declared extensions in `gofastr.settings.yml`, and opt into command hooks or built-in overrides ([CLI plugins](cli-plugins.md)). Pass `--builtin` (or `GOFASTR_NO_PLUGINS=1`) to run a built-in command directly without plugin hooks or overrides.
- **`gofastr semantic index|watch|query|stats|clear`**: manage the local semantic search index (`query` and `stats` print JSON, with or without `--json` for `stats`) under `$XDG_STATE_HOME/gofastr/semantic` (defaulting to `~/.local/state/gofastr/semantic`, falling back to pre-existing `~/.gofastr/semantic` directories) ([semantic search](semantic-search.md)).
- **`gofastr harness`**: experimental agent harness (`harness mcp`, `harness creds`).
- **`gofastr version`** (`--version`, `-v`): print the installed CLI version.

## CLI behavior & safety

- **Version mismatch check:** Project commands compare your `go.mod` GoFastr version against the installed CLI and warn on stderr if they differ (silence with `GOFASTR_NO_VERSION_CHECK=1`).
- **Machine-readable `--json`:** Commands supporting `--json` write one JSON document to stdout and all prose/warnings to stderr (`generate --watch --json` and `telemetry --json` stream one JSON object per line).
- **Project confinement & safe output:** Scaffold commands (`init`, `generate app`, `generate package`) refuse to follow symlinks outside the project root and never overwrite existing files, except `init .` and `generate app` when you pass `--force` (derived generators like `generate styles`, `generate client`, `generate cli`, and `generate sdk` rebuild their derived outputs on each run). External text is scrubbed of terminal control and bidi sequences before printing.
- **Windows `init` double-invocation:** `gofastr init <name>` exits 1 if the destination already exists and leaves it untouched. If a wrapper or agent runner reports "already exists" alongside a complete scaffold, check whether the runner retried the command after it already succeeded rather than passing `--force`.

## Common mistakes

- **Updating `go.mod` without updating the CLI.** They version independently. After `gofastr upgrade --apply`, run `go install github.com/DonaldMurillo/gofastr/cmd/gofastr@vX.Y.Z` so codegen and checks match.
- **Running `generate app --force` on hand-edited code.** `--force` overwrites the entire generated set. To add new files safely, use `generate app --add`, `generate entity <name>`, or `generate screen <name>`.
- **Running `gofastr dev` from a subdirectory instead of the repo root.** Run from the project root and pass `--pkg ./cmd/server` so file watching covers `internal/` and relative paths (SQLite DBs, `static/`) resolve cleanly.
- **Using `migrate force` for routine schema fixes.** It only updates the migration tracking table; use it only for dirty-state recovery or baselining ([migrations](migrations.md)).
