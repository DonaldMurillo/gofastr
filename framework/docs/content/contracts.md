# Contracts: `gofastr verify`

`go build` checks syntax and types; `go vet` checks Go footguns. `gofastr verify` checks whether your app still holds to GoFastr's architectural, security, UI, and testing contracts—attaching the reason, a bad/good example, and the fix to every finding.

```bash
gofastr verify
```

In a runnable app directory, the unfiltered command runs vet and
`go test -count=1 -timeout=60m ./...` before evaluating contracts. It also opens
public UI screens in Chrome, runs axe in both color schemes and
[checks SEO and Core Web Vitals](seo.md#browser-audit). A rendered axe
violation is an error (`GOFASTR1207`). A failed test stops the run.

Only run full verification on trusted code. It can execute the app.
GoFastr builds the main package and starts it in a temporary working directory
with fresh environment settings, a temporary home and copies of
`static/`, `pages/` and `public/` when present. If the app exits before it
listens, the error ends with the last output it wrote to stderr. A
[strict](strict-mode.md) host skips its axe coverage check in this preview, since
this run is what records the scans. This does not sandbox
the process. Apps with special startup requirements can set
`GOFASTR_SEO_URL` to an existing server. When you supply the URL,
make sure that server runs your latest code.

From a monorepo root, select one app with `gofastr verify examples/site`.
For a nested main package in a shared project, run both commands at the
project root.

```bash
gofastr verify --pkg ./cmd/server
gofastr build --pkg ./cmd/server
```

The `--pkg` flag selects the program to launch. Browser discovery uses the
Go files compiled into the selected program and its dependencies. A sibling
web server does not trigger Chrome for a worker. The CLI sets
`contracts.Pass.SEOFiles` for this purpose. Without a file set,
`IncludesSEOFile` accepts every project file.
Tests, contract checks,
static assets and coverage still use the project root. Passing a directory
as a positional argument changes the root for all of those operations.
Use `--pkg` with one main package inside the project and a full verification.

Without `--pkg`, library roots skip test execution and automatic startup.
Capability and rule filters, `--changed`, `--no-vet`,
`--fix`, `--baseline-write`, and `--suppress` skip test execution and automatic startup.
Use the full command after a fix to refresh browser evidence.

## Capabilities & CLI flags

Run all rules, or pass one or more capabilities (or short aliases like `a11y`, `sec`, `perf`, `arch`, `test`, `tests`, `coverage`, `perms`, `authz`, `entity`, `route`, `routes`, `render`, `ui`, `db`, `guidance`, `idiomatic`, `maintainability`, plus `meta` and `quality`):

```bash
gofastr verify routing security
gofastr verify quality                    # complexity, duplication, and repo hygiene (GOFASTR2201–2206)
gofastr verify --list                     # list every rule in the catalog
gofastr verify --explain GOFASTR1002      # print why, fix, and examples for one rule
gofastr verify --changed                  # report only uncommitted + untracked files
gofastr verify --changed=main             # report changes since branch fork point
gofastr verify --rule GOFASTR1005 --fix   # apply safe autofixes for one rule
gofastr verify --no-complexity --no-dupl  # skip complexity and duplicate-code checks once
gofastr verify --max-complexity 20 --dupl-tokens 100
gofastr verify --json                     # machine-readable report for CI/agents
gofastr verify --sarif verify.sarif       # SARIF 2.1.0 for GitHub code scanning
gofastr verify --report                   # what the project uses, and why it writes the rest by hand
```

| Capability | What it catches |
|---|---|
| `routing` | Duplicate routes, `:id` instead of ServeMux `{id}`, lowercase HTTP methods, in-page state modeled as navigation, untested routes, unsafe prefix checks, a second router beside the app's own (`GOFASTR1007`) |
| `permissions` | Per-user entities missing `OwnerField`, mutating routes with no guard found on their group or directly around their handler, auth configured but unmounted |
| `security` | SQL string concatenation, POST forms missing CSRF, raw `render.HTML` concatenation, insecure cookies, committed secrets, raw `encoding/json` bypassing `core/handler` strict decode, protections turned off by an option (`GOFASTR1419`), deploy manifests with `battery/auth` missing `TrustedProxies` (`GOFASTR1420`) |
| `data` | Discarded DB write errors (`db.Exec(...)`) |
| `entities` | MCP tools on non-CRUD entities, public anonymous entities, exposed CRUD with no auth wired |
| `architecture` | Upward layer imports and forbidden package edges |
| `rendering` | Ownerless CSS files (`GOFASTR1809`), stale `*.style.css` / `*_style.gen.go` pairs (`GOFASTR1814`), unknown or duplicated theme tokens and other style rules (`GOFASTR1806`–`1826`), `location.href` hard navigation (`GOFASTR1802`), bespoke `EventSource` (`GOFASTR1803`), inline `style=` / `<script>`, physical CSS directions in kit code (`GOFASTR1824`) |
| `seo` | [public page audits](seo.md#browser-audit) covering rendered metadata, reachability, sitemap membership, crawler directives and Core Web Vitals |
| `accessibility` | Static WCAG floor: missing alt text, unnamed controls/landmarks, broken form wiring, skipped heading levels |
| `performance` | Per-call `regexp.Compile`, N+1 queries, reflection on the request path |
| `testing` | Routes, permissions, roles, entity ops, hooks, and event subscribers unexercised by tests; coverage floor; empty or echo-only `Makefile` `test:` recipes (`GOFASTR1112`) |
| `ai` | Hand-rolled CRUD, write routes by hand for a declared entity (`GOFASTR2004`), components and JavaScript the framework already has (`GOFASTR2005`, `GOFASTR2006`), reimplementing built-in batteries, raw SQL bypassing entity scoping |
| `quality` | Functions exceeding the cognitive complexity ceiling (`GOFASTR2201`, default `15`), duplicate Go AST blocks exceeding the token threshold (`GOFASTR2202`, default `80`), unresolved Git conflict markers (`GOFASTR2203`), all-caps process-artifact Markdown files (`GOFASTR2204`), ad-hoc phase/wave/round/hotfix `*_test.go` sprawl (`GOFASTR2205`), and hardcoded developer home paths or AI harness footers (`GOFASTR2206`) |
| `meta` | Suppression directive checks: missing reasons (`GOFASTR0001`), stale suppressions (`GOFASTR0002`), unknown rules (`GOFASTR0003`), and file-level waivers on vet analyzers (`GOFASTR0004`) |

The entity rules read `CRUD` from source: a literal such as `boolPtr(false)`, or `&noCRUD` when `noCRUD` is a local variable, or an unexported variable of the same package, that only ever holds `true` or only ever holds `false`. Taking the variable's address anywhere outside an `app.Entity` or `app.GroupEntity` call makes it unreadable. When a value cannot be read, such as `Exposure: headless()` or a variable set from the environment, `GOFASTR1901` still reports unscoped personal data and says it could not read the setting. `GOFASTR1701` and `GOFASTR1703` stay quiet, because they state that the routes are off or on.

`GOFASTR1902` accepts any middleware on the route's group, or a guard around its handler. It also finds the guard inside `http.HandlerFunc`, or another `net/http` function that takes only the handler, and inside a middleware a framework package returned, such as `middleware.Timeout(d)`. A guarded handler inside your own wrapper is still reported, because the rule does not read whether the wrapper calls it. Put the guard outside: `auth.RequireSession()(logged(h))`, not `logged(auth.RequireSession()(h))`. In `middleware.Chain`, list the guard before your own middleware.

For `GOFASTR1902` and `GOFASTR1906`, a guard passed to `Use` on the app, a router, or a group covers every route on it and on the groups made from it, registered before the call, or after it when no `return`, `goto`, or `break` or `continue` out of the block lies between the two: `admin.Use(auth.RequireSession())`. The guards verify recognizes are `RequirePermission` from `framework` or `framework/access`, and `RequireAuth`, `RequireRole` and `RequireSession` from `battery/auth`, alone or in a `middleware.Chain`. The `Use` call has to stand in the same block as the variable's declaration, or directly in the function body when the router is a parameter. A `Use` inside an `if`, in another function, or on a variable that is assigned again later does not count.

A local `Scope` binding takes precedence over a package variable of the same name. When verify cannot read the local value, for example a parameter or helper result, `GOFASTR1905` skips the missing-scope check. `GOFASTR1901` still reports exposed personal data without a visible isolation policy.

`GOFASTR1905` also recognizes `tenant.WithMultiTenant` and `framework.WithMultiTenant` on a registered entity. `app.Entity` returns the app. To identify the entity, verify follows a local pointer from `app.Registry.Get("projects")` after `app.Entity("projects", …)` in the same block. Use the same app and literal name and apply the wrapper unconditionally. A separate `entity.Define` creates a different pointer. A wrapped entity still needs tenant middleware.

When a registry lookup uses a dynamic name in a loop or a helper applies the wrapper, verify may be unable to identify the affected entity. It then treats that scope as unreadable. This skips the missing-scope error for possible matches while keeping the personal-data check active. A lookup for a different literal name does not excuse a missing scope.

Verify follows direct calls to functions and methods in the scanned module, including a caller that passes the same app first to registration and then to wrapping. For example, after `app.Entity("projects", …)`, both `tenancy.Scope(app)` and `m.Register(app)` can supply an indirect wrapper. Verify matches imported packages by path, including aliases and dot imports. Inside a nested block, it uses the local declaration visible at the call to identify the app and method receiver. Use an explicit type, a composite literal, or `new` for the receiver. In a method expression such as `(*tenancy.Module).Register(m, app)`, verify treats the first argument as the receiver. A method name alone cannot establish a match. The check ignores unused helpers, deferred calls, and calls inside conditional branches. It counts initializer calls before the condition of an if, switch, or for statement, then stops at a possible early return or branch that could skip a later call.

For `GOFASTR1905`, you can install `tenant.ResolveMiddleware` or `tenant.TenantMiddleware` directly, through a variable in the same package, or through an exported variable from another package in the module. Importing the package alone does not install the middleware. Within a function the check also follows a field, indexed element, or pointer when the same expression is used to store and install the middleware, for example `srv.tenantMW = tenant.ResolveMiddleware(resolve)` followed by `app.Use(srv.tenantMW)`. Storing a handler or passing it directly to a recognized standard logging call does not count as installation. Changing the index between storage and use invalidates the match. Calls into application helpers can install middleware, so the analyzer counts a handler passed to one as used without inspecting the helper body.

`GOFASTR1906` checks sensitive GET screens registered with `RegisterScreen` or on a group whose construction it can trace in the same file. If several functions assign a package variable, a visible assignment without a policy can trigger a warning even when another function assigns a guarded group. The check skips groups with unknown origins, such as parameters, fields, or variables defined in another file.

A sensitive path segment such as `admin`, `users` or `billing` is reported unless `docs`, `health`, `metrics`, `public`, `register` or `signup` comes before it: `/docs/admin` is quiet, `/admin/docs` is not. `login`, `signin` and `logout` make a path quiet wherever they stand, because `/admin/login` has to be open.

`GOFASTR2008` reads a cookie's name as words split at `_`, `-`, `.` and where a camel-case name starts a word, and reports it when one word names a session or token, such as `session`, `sid`, `auth` or `sessionid`. `app_session` and `userSession` are reported; `sidebar_collapsed` and `author_filter` are not.

`gofastr build` applies the configured threshold and baseline. It blocks unresolved deferrals even with `--no-contracts`.

`GOFASTR1812` checks raw viewport widths in owned styles and in kit CSS.
For kit CSS assembled with Go string concatenation or `fmt.Sprintf`, it checks
width conditions with both literal and interpolated values.
Use a container query when a component needs to adapt to the space it has.
In an owned style, use a named breakpoint such as `@media (--above-md)`
when the viewport controls the layout.

### The `vet` stage

Two checks cover mistakes at writer boundaries.

- `wrapwriter` checks HTTP wrappers for a matching `FlushError() error`
  when they expose `Flush()`. Forward the result of
  `http.NewResponseController(w).Flush()` so a stream can stop on failure.
- `retainwrite` checks for direct storage of a caller's byte slice or a
  subslice in an `io.Writer` or a GoFastr log sink. Copy the bytes with
  `bytes.Clone` before queuing them for later use.

Before running contract analyzers, `gofastr verify` runs `go vet` followed by GoFastr's type-aware vettool analyzers (unbounded body reads, `==` secret compares, world-readable secret files, HTTP clients without timeouts, `discardeddecode`, `textbind`, required JSON arrays, `log.Fatal` or `os.Exit` outside `func main`, or a dropped error in setup code, in an app run by `framework.Main` or `framework.MainFunc` (`setupexit`), plus extra `x/tools` checks). Use `--no-vet` to skip both passes.

To waive an intentional vettool finding, add a reasoned directive at the end of the line, or on a line of its own above it (it then covers the next non-blank line). A directive with no reason waives nothing:

```go
//gofastr:allow(clienttimeout) health probe against a local port, bounded by ctx
resp, err := http.Get(probeURL)
```

## Ask why

`--report` prints the same run as a review of the project: what it uses from GoFastr, what it writes by hand that GoFastr already has, and which protections it turned off. For each choice it asks why. If the code already says why, it prints that answer instead of asking.

```bash
gofastr verify --report
```

```text
GoFastr report: example.com/shop on gofastr v0.97.0

What the project uses
  Entities    2 declared · 1 serve CRUD · 1 with CRUD off · 1 public
  Routes      0 screens · 3 hand-written · 3 of them write · 3 of those with no guard found
  Sign-in     battery/auth, configured but not mounted
  ...

Entities and endpoints
  ? Why not use the entity's own endpoints? GOFASTR2004, 1 place
      main.go:20  POST/PUT on /posts is written by hand for entity "posts", whose CRUD is turned off
      Instead: leave the verb to auto-CRUD and put the custom part in a hook, or name the operation in the entity's Endpoints

Answered in the code
  ✓ Why a second router? GOFASTR1007, main.go:24
      the vendor SDK insists on the default mux
```

The questions come in six groups: entities and endpoints, sign-in and protections, batteries, components, styles, and JavaScript. To answer one, change the code or write the reason on the line with a [suppression](#per-site-suppression):

```go
//gofastr:allow(GOFASTR2004) the importer posts 10,000 rows in one transaction
r.Post("/posts", http.HandlerFunc(importPosts))
```

The question then moves to "Answered in the code" with your reason beside it.

- **Exit codes do not change.** The report passes or fails exactly as `gofastr verify` does. Most questions are `info`, which fails a run only with `fail_on: info`; one marked `error` fails it.
- **Filters work as usual.** Capabilities, `--rule` and `--changed` narrow the questions and the answers. "What the project uses" always counts the whole project.
- **Each question prints its first 5 places.** `--verbose` prints them all. The last lines count what is not shown: findings with no question, findings the baseline accepts, and findings outside the change.
- **`go vet` runs first.** Pass `--no-vet` to report on a project that does not compile yet. With `--fix` it runs again on the fixed files: if it fails there, verify exits 1 and names the files it rewrote.
- **`--json` adds one field.** The document is the one `gofastr verify --json` prints, plus `report`, which holds `project`, `framework`, `usage`, `open`, `questions`, `answered`, `other` and `unread`.
- **`--baseline-write` is refused** together with `--report`.

`--report` reads the source without running it. When a variable that sets `CRUD` changes, or a function returns the value, the report says "set CRUD in a way verify cannot read" and does not guess.

## Verify with the code audit

`gofastr verify --audit` also runs [`gofastr audit code`](audit-ui.md) and prints its report after the contracts.
It uses the same optional local code model and built-in Local S1 fallback.
Set `GOFASTR_CODE_AUDIT_MODEL=off` to use Local S1 alone. Verification never
sends code audit findings to an external LLM. Selecting individual analyzers
skips the optional audit stages.

- **Exit 1** when either one has a blocking finding. The audit can block when every contract holds, through your own `code_audit.rules` or a promoted rule.
- **Exit 2** when the `code_audit:` section of `gofastr.settings.yml` cannot be read.
- **Nudges do not change the exit code.**
- **`--json` adds `code_audit`**, and `passed` is false when the audit blocks.

## Suppressions, config & baselines

Every rule runs at its declared severity by default. Relaxations must leave a written trace:

### Per-site suppression

```go
//gofastr:allow(GOFASTR1902) public webhook receiver; signature verified in handler
r.Handle("POST", "/hooks/stripe", stripeWebhook)
```

- A real reason is mandatory (`GOFASTR0001` flags missing reasons, `GOFASTR0003` unknown rules, `GOFASTR0002` stale suppressions that match nothing—clean dead ones with `gofastr verify --rule GOFASTR0002 --fix`).
- A directive at the end of a line covers that line. One on a line of its own covers its line and the next non-blank line (a comment-only line counts as non-blank); inside a Go function's doc-comment group it also covers the `func` declaration line (so `GOFASTR2201` can sit alongside the doc comment without widening into the function body). `gofastr verify`, the vettool and the core-ui source lints `check-csp` runs read the same line scope.
- `//gofastr:allow-block(RULE) reason` covers the immediately following Go declaration or block (`func`, `if`, `for`, `range`, `switch`, `select`, `case`, `{ ... }`, `var`/`const`/`type`, or from a `func` doc comment through the closing `}`).
- `//gofastr:allow-begin(RULE) reason` … `//gofastr:allow-end` (or `//gofastr:allow-end(RULE)`) covers an arbitrary line range in Go, CSS, or JS files. Unclosed `allow-begin` and unmatched `allow-end` are reported as `GOFASTR0004`, and stale pairs are removed together by `gofastr verify --rule GOFASTR0002 --fix`.
- `//gofastr:allow-file(RULE) reason` covers a whole file for any registered contract rule (built-in or custom). Vet analyzer names only honor line-level `//gofastr:allow(<analyzer>) reason`, so `allow-file`, `allow-block`, and `allow-begin` reject vet analyzer names as `GOFASTR0004`. `//gofastr:allow(all)` is rejected.
- In CSS files (`*.style.css` or `.css`), use `/* gofastr:allow(GOFASTR1809) reason */` (must precede the first rule for `GOFASTR1809`). In JS files, use `// gofastr:allow(GOFASTR1802) reason`.

### Project config (`gofastr.settings.yml`)

Tune severities, exemptions, line-number-independent allowlist entries, coverage floors, or code-quality thresholds in the `contracts:` block of [`gofastr.settings.yml`](settings.md):

```yaml
contracts:
  exempt:
    - "**/testdata/**"
  performance: warn
  complexity:
    max: 15               # 0 or enabled: false disables GOFASTR2201
    include_tests: true   # false skips *_test.go
    # command: ["gocognit", "-over", "{threshold}", "{files}"]
    # severity: warn
    # exempt: ["legacy/**"]
  duplication:
    tokens: 80            # 0 or enabled: false disables GOFASTR2202
    include_tests: true   # false skips *_test.go
    # command: ["dupl", "-t", "{threshold}", "-plumbing", "{files}"]
    # severity: warn
    # exempt: ["fixtures/**"]
  allow:
    - rule: GOFASTR2201
      file: internal/parser/parse.go
      function: "(*Parser).parseExpr"
      reason: recursive descent parser mirrors the grammar
    - rule: GOFASTR2202
      files:
        - pkg/a/handler.go
        - pkg/b/handler.go
      reason: separate services intentionally share wire handling
    - rule: GOFASTR1403
      file: internal/legacy/render.go
      match: "legacy template"
      reason: static HTML scheduled for removal
  rules:
    GOFASTR1003:
      severity: warn
      exempt: ["cmd/**"]
  coverage:
    minimum: 90
    routes: true
    permissions: true
    entities: true
```

Record new `contracts.allow` entries directly from live findings without editing YAML by hand:

```bash
gofastr verify --suppress --rule GOFASTR2201 --function parseExpr --reason "parser mirrors grammar"
gofastr verify --suppress --rule GOFASTR2202 --file pkg/a/handler.go --reason "intentional twin"
```

Each entry requires a `rule` (ID or slug, never `all`/`*`), a non-empty `reason`, and at least one selector (`file`, `files`, `function`, `functions`, or `match`). Entries are audited in `gofastr verify --report` and listed under config relaxations, and can never waive unwaivable findings.

Use `quality: off` (or `quality: warn`) to disable or demote the entire `quality` capability (`GOFASTR2201`–`GOFASTR2206`: complexity, duplication, conflict markers, process-artifact Markdown, test-file sprawl, and local path leaks). To disable or demote only complexity and duplication while keeping the hygiene rules active, pass `--no-complexity` / `--no-dupl` for a single run or configure `GOFASTR2201` / `GOFASTR2202` individually under `contracts.rules`. Pass `--max-complexity <n>` or `--dupl-tokens <n>` to adjust thresholds once. Every active relaxation is printed in the report footer so silent downgrades can't hide.

To swap out the built-in complexity or duplication analyzer for your own tool (such as `gocognit`, `gocyclo`, `dupl`, `golangci-lint`, or a custom script), set `command:` as an argv list under `contracts.complexity` or `contracts.duplication`. Placeholders `{threshold}`, `{root}`, and `{files}` expand in arguments (without a shell); when `{files}` is omitted, `-files` receives newline-separated relative file paths on stdin, otherwise stdin receives JSON (`{"rule_id", "root", "threshold", "include_tests", "files"}`). Stdout accepts JSON (`{"diagnostics": [...]}` or `[...]`), `gocognit`/`gocyclo` lines, `dupl` default or `-plumbing` output, or standard `file:line[:col]: message` lines. Commands declared in a discovered `gofastr.settings.yml` require explicit opt-in: `gofastr verify` takes `--allow-commands`, `--config <path>` or `GOFASTR_CONTRACTS_ALLOW_COMMANDS=1`, while commands without those flags, such as `gofastr build`, `gofastr dev` and `gofastr defer`, read the variable alone. The refusal names the choices the command you ran accepts; a program that calls `contracts.Run` itself lists its own flags in `Config.CommandFlags`. Commands run with an allowlisted environment (no app secrets).

### Adopting on an existing codebase (baselines)

Record existing debt once so CI fails only on *new* findings:

```bash
gofastr verify --strict --baseline-write
```

This atomically writes `.gofastr-contracts-baseline.json` (keyed by `(rule, file)`, not line numbers, so formatting edits don't churn it). Commit it to the repo—`gofastr verify`, `gofastr build`, `gofastr dev`, and MCP `contracts_verify` all read that conventional path. When you fix baselined debt, verify nudges you to re-record so the ratchet tightens. (`--baseline-write` refuses `--sarif`, `--report`, and `--rule` / capability / `--analyzer` filters so you never accidentally drop accepted debt; `--changed` is not refused and is ignored during `--baseline-write`, which always writes the full-tree baseline before change narrowing.)

When a rule has both accepted debt and a deferred finding in the same
file, the baseline records the deferred target separately in `deferred`.
This keeps the accepted count stable across runs. A new deferral cannot
free up an existing baseline slot for an unrelated finding.

## Owned-style rules (`*.style.css`)

`gofastr verify` shares `core-ui/ownstyle` with `gofastr generate styles` so CSS checks never disagree with code generation:
- **`GOFASTR1809`:** Non-owned `.css` files outside `*.style.css` / `*.tokens.css` (excluding pure custom-property sheets).
- **`GOFASTR1814`:** Missing or out-of-date `<name>_style.gen.go` / `<name>_tokens.gen.go` (run `gofastr generate styles`).
- **`GOFASTR1806`–`1826`:** Unknown `var(--...)` tokens, hardcoded values that match a theme/app token, kit class overrides (`.fui-*`/`.cui-*`/`.hui-*`), `!important`, raw `@media` widths (use `(--above-md)`), missing `@media (--reduced-motion)`, non-placement CSS on kit component roots (`GOFASTR1817`), cross-package style handle leaks (`GOFASTR1818`), disallowed top-level at-rules (`@import`), and `row-reverse` / `column-reverse` in kit CSS (`GOFASTR1826`).

## Dev loop & MCP integration

- **`gofastr dev`:** Runs changed-file contract analysis *after* each reload (coalescing rapid saves) and prints a compact summary only when findings change. An analyzer that failed or a file that did not parse is listed as `not checked`, and that report is never called clean.
- **MCP tools:** With `framework.WithMCPIntrospection()`, agents can query `contracts_list`, `contracts_explain`, and `contracts_capabilities`. Under `gofastr dev`, `contracts_verify` (honors the baseline; skips `go vet` since the dev loop compiles) and `contracts_fix` (one rule at a time) let agents check and fix without shelling out. Those two need the analyzers in the binary: `gofastr dev` builds the app with `-tags gofastr_dev`, which links them, and a plain `go build` leaves them out. To get the tools without `gofastr dev`, run `GOFASTR_DEV=1 go run -tags gofastr_dev .`. An analyzer of your own does not turn them on without the tag.
- **`--json` output:** Emits a single schema-versioned JSON object (`schema`, `passed`, `vet`, `counts`, `diagnostics` with embedded `ruleDoc`, `baselined`, `outsideChange`, `unparsed`, `relaxations`). Gate CI on `passed`.
- **Scoped passes (`contracts.NewPassForFiles` / `Pass.Scoped()`):** Per-edit hooks can call `contracts.NewPassForFiles(root, cfg, relFiles)` instead of `contracts.NewPass(root, cfg)` to inspect only the directories containing `relFiles` (including sibling `.go`, `.css`, and script files in those directories so package-local rules stay sound). Passing an empty `relFiles` slice falls back to full project discovery (`Pass.Scoped() == false`). When `Pass.Scoped()` is `true`, non-missing directory read failures are recorded in `Pass.Unparsed()` while deleted directories are tolerated, and the `hygiene` analyzer skips repository-wide tree, `Makefile`, and deploy-manifest checks so fast hooks stay scoped to the edited package.

## Deferring work until production

`gofastr defer` and `gofastr defer --clean` serialize settings edits with the
project settings lock. If the file changes outside the lock during an edit,
the command stops so you can review the file and retry.

Use `contracts.defer` in `gofastr.settings.yml` when a test or page
decision needs to wait. Each entry names one rule, one exact target and
the reason. Commit the settings with the change so reviewers see both.

```yaml
contracts:
  defer:
    - rule: testing/route-not-exercised
      route: "POST /api/payments"
      reason: Waiting for the payment sandbox
    - rule: testing/entity-crud-not-exercised
      entity: invoices
      reason: Invoice fixtures are being migrated
    - rule: seo/missing-canonical
      route: /pricing
      reason: Launch domain pending
```

You can also manage the list from the project root.

```sh
gofastr defer GOFASTR1102 --permission invoices:read --reason "Waiting for the billing test account"
gofastr defer --list
gofastr verify --deferred --json
gofastr defer --clean
```

| Rule | Target field | What resolves the entry |
|---|---|---|
| `GOFASTR1003` | `route` | The route exists and a test mentions its path |
| `GOFASTR1101` | `route` | A recorded request matches the method and pattern |
| `GOFASTR1102` | `permission` | A recorded permission check evaluates the permission |
| `GOFASTR1103` | `entity` | A recorded request exercises a CRUD operation on the entity |
| `GOFASTR1107` | `hook` | The named hook fires, using the target format `entity hookType` |
| `GOFASTR1108` | `event` | A test publishes the subscribed event type |
| `GOFASTR1109` | `role` | A caller holds the role during a recorded permission check |
| `accessibility/missing-axe-coverage` | `route` | The axe manifest includes a scan of the exact page path |
| `seo/missing-title`, `seo/missing-description`, `seo/missing-canonical` | `route` | The [browser audit](seo.md#browser-audit) finds the required metadata on that page |
| `seo/missing-sitemap`, `seo/missing-robots`, `seo/indexing-conflict` | `route` | The audit verifies the corresponding crawl check for that page |
| `seo/slow-lcp`, `seo/high-cls`, `seo/slow-inp` | `route` | Chrome measures a value within the [public page limit](seo.md#core-web-vitals) for that metric |

Use `METHOD /pattern` for route tests and just the path for accessibility
and SEO. Catalog slugs and IDs are interchangeable. Wildcards, duplicate
targets for the same rule, blank reasons and other rules are rejected.
For example, you can defer testing a permission, but an unguarded write
route (`GOFASTR1902`) still fails verification.

`gofastr verify` and `gofastr dev` keep these items visible. Even with
`--strict`, only the exact deferred finding leaves the ordinary verdict.
`gofastr verify --deferred` and `gofastr defer --list` inspect the whole
checklist. Both support `--json` and exit successfully when the list can
be read, even with work pending.

**Production builds block on every unresolved entry.** An `open` item
still lacks coverage. An `unverified` item lacks evidence, for example
when a manifest is missing or a route has moved. Re-run the browser
audit after an SEO change. A baseline, line waiver or `--no-contracts`
cannot clear these obligations. After running tests or audits, use
`gofastr defer --clean` to remove only entries marked `resolved`.
If a subdirectory inherits the checklist, listing, cleaning and building
use evidence from the directory that owns the settings. An explicit
`verify --deferred --config <file>` uses the selected root for evidence. SEO page targets
such as `/café` match the browser path `/caf%C3%A9`.
Resolved entries already allow the build to proceed.

## Semantic coverage

Line coverage doesn't prove a route was reached through your real router and middleware, or that a hook or event subscriber actually fired. `framework/semcov` records six runtime dimensions into `.gofastr/semantic-coverage.json` (routes `GOFASTR1101`, permissions `GOFASTR1102`, entity ops `GOFASTR1103`, registered hooks `GOFASTR1107`, event subscribers `GOFASTR1108`, roles `GOFASTR1109`):

- `framework.TestHarness` records automatically, screens as well as API routes; for custom in-process tests call `framework.RecordSemanticCoverage(t, app)`.
- For subprocess E2E tests, pass `GOFASTR_SEMANTIC_COVERAGE=1` in the server's environment.
- Disable with `GOFASTR_NO_SEMANTIC_COVERAGE=1`; override directory with `GOFASTR_SEMANTIC_COVERAGE_DIR`.
- Without a manifest, `GOFASTR1106` reports missing evidence. With a manifest, missing route, permission, entity or role coverage fails by default. Unguarded writes (`GOFASTR1902`) fail independently of coverage.

## Writing your own rules

`framework/contracts` is an importable library. Register custom org rules under your own uppercase prefix (e.g., `ACME101`, never `GOFASTR*`) with `contracts.Register`, or replace a built-in analyzer (such as `"complexity"` or `"duplication"`) in-process with `contracts.Replace`, and run them from a tiny `cmd/contracts-verify` binary—they inherit config severities, exemptions, `//gofastr:allow`, baselines, JSON/SARIF output, and MCP exposure:

```go
package main

import (
	"fmt"
	"os"

	"github.com/DonaldMurillo/gofastr/framework/contracts"
	_ "github.com/DonaldMurillo/gofastr/framework/contracts/analyzers"
)

func init() {
	contracts.RegisterRules(contracts.Rule{
		ID: "ACME101", Slug: "data/orders-are-audited",
		Title: "Order writes bypass the audit trail",
		Capability: contracts.CapData, Severity: contracts.SeverityError,
		Summary: "A write to orders does not go through audit.Record.",
		Why:     "Regulated flows must leave a trail.",
		Fix:     "Wrap the write in audit.Record(...).",
		Doc:     "entity-declarations",
		Examples: []contracts.Example{{
			Bad:  `db.Exec("UPDATE orders ...")`,
			Good: `audit.Record(ctx, func() { db.Exec("UPDATE orders ...") })`,
		}},
	})
	contracts.Register(&contracts.Analyzer{
		Name: "acme-audit", Doc: "audit-trail discipline for order writes",
		Rules: []string{"ACME101"},
		Run: func(p *contracts.Pass) ([]contracts.Diagnostic, error) {
			return nil, nil
		},
	})
}

func main() {
	cfg, _ := contracts.LoadConfig(".", "")
	pass, _ := contracts.NewPass(".", cfg)
	report, _ := contracts.Run(pass, contracts.RunOptions{})
	fmt.Print(contracts.FormatText(report, contracts.TextOptions{}))
	os.Exit(report.ExitCode())
}
```

## Common mistakes

- **Suppressing instead of fixing.** Run `--explain <rule>` first; reserve `//gofastr:allow` for cases where the rule's premise genuinely doesn't apply.
- **Using `:id` in API routes.** Core-UI screens accept `:id`, while `app.Router()` uses Go `ServeMux`'s `{id}` syntax (`GOFASTR1002` intentionally has no autofix because your handler must update its param lookup too).
- **Treating a clean `testing` pass with no manifest as proof.** Run `go test ./...` first so `.gofastr/semantic-coverage.json` exists.
- **Setting `coverage.minimum` without a coverage profile.** Run `go test -coverprofile=coverage.out` before verifying line coverage.
- **Reversing `architecture` layer order in `gofastr.settings.yml`.** Layers are ordered top-first (a layer may import itself and layers below it).
