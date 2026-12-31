# Building with agents

We designed GoFastr so a coding agent could write most of an application and one developer could still understand and maintain it. A good test of that design is to start a fresh conversation. Can another agent pick up the work from the repository and the running app alone?

Try it with the writing room from [Get started](get-started.md). Open a new session with your coding agent and ask:

> Sometimes I press **New prompt** and it looks like nothing happened. Find out why. Make sure I never get the same prompt twice in a row in a writing session. Keep my round count and minutes intact.

## Finding the cause

`gofastr init` writes `AGENTS.md` into the project, with a `CLAUDE.md` that imports it. `AGENTS.md` holds the dev loop, the rules an agent tends to break, and a table naming the battery for each common need. It points the agent to the docs bundled with the installed CLI and to each package's `agents.md` in the Go module cache, both matching the installed version. For example, `gofastr docs overview` explains how the counter and prompt work.

Run `gofastr dev` locally. New apps, except barebones, include a `.mcp.json` that connects Claude Code to the [development server](dev-livereload.md#dev-loop-and-agents). After an edit, the agent calls `dev_status` to see whether the app rebuilt, `browser_open` and `browser_screenshot` to look at the page, and `dev_request` to see the SQL and the panic behind a response. It can also inspect the live routes with `app_routes` and config with `app_config` (plus recent logs with `log_recent` when `battery/log` is mounted). You can use those tools without exposing MCP in production. See [Agent-readiness](agent-ready.md) for production setup.

Here the button works. It sends `GET /islands/prompt`, and the handler in `prompt.go` picks one of three lines at random. It has no idea which line you’re looking at. Once you’ve drawn a prompt, the next click has a one-in-three chance of giving you the same one.

## Project rules

Every `gofastr init` template starts with two files in `primitives/`.

- The **north star** in `northstars/architecture.yml` records decisions and limits that apply across the app.
- The **primitive** in `app/primitive.yml` names the files it owns, what to check when they change, and a question for review. Add a path under `code` when you move work into a new package. A trailing slash covers a directory tree.

Install `gofastr` once and keep it on the path that Git and your agent use. The CLI uses the checker declared in the project's `go.mod`, so it matches the app's GoFastr version. Run `go mod tidy` before building or testing the app. In the writing room, an agent can start with these commands.

```bash
gofastr primitives about changing a handler
gofastr primitives for prompt.go
gofastr primitives show architecture
```

For a working example, find `configured-port` in `primitives/app/primitive.yml`. It points to `TestPortOverride` in `main_test.go`. Run `gofastr test` to see what happens when `PORT` is set or empty. The fullstack starter also tests login redirects, the registration notice and `DATABASE_URL` selection. The PostgreSQL starter can test a missing URL without a running database. The barebones starter checks the URL it prints for a bare port.

Put durable rules in the owning primitive. For example, after adding a test named `TestPromptDoesNotRepeat` in the root package, append this item to the existing `invariants` list in `primitives/app/primitive.yml`. The first dot in `..TestPromptDoesNotRepeat` means the current package directory. The second separates the directory from the test name.

```yaml
  - id: prompts-vary
    rule: The next prompt differs from the previous one.
    enforced_by:
      - test: ..TestPromptDoesNotRepeat
```

Run `gofastr primitives check` before committing. It checks the registry against the working tree, including test references, declarative `check` enforcers, `co_change` obligations, and generated files. It also shows relevant decisions, manual gates, changes to existing rules, and review questions narrowed by any `where` selector. Answer the questions yourself or with your agent. The checker runs locally and makes no model calls. Run `gofastr test` to execute the tests.

Before editing, run `gofastr primitives plan <task>...` to build a deterministic work plan from your task description: it grounds mentioned paths, primitive IDs, and Go, JavaScript/TypeScript, Python, and Rust symbols (or custom `LanguageAdapter` symbols) against a Git-keyed repository symbol index cached under `.gofastr/primitives-hook/symindex.gob`, blocks on declared import bans or forbidden patterns (exiting 1), surfaces relevant accepted decisions and guards when a task proposes a previously rejected option, flags cross-package sibling symbols, and lists extra test packages, non-Go test commands (which `stop` executes directly without a shell), and manual gates (which `stop` surfaces once per session). When authoring a new rule, run `gofastr primitives compile-rule --primitive <id> <english>...` to lower plain English into a locked `check:` or `obligations:` YAML snippet verified against the live tree.

An invariant can also carry a declarative `check:` entry under `enforced_by` (ranked in the `formal` assurance tier and evaluated directly by `lint` and `check --staged` through `fs.FS`) using nine bounded operations: `forbid_call`, `require_call`, `forbid_type_assert`, `call_order`, `lock_order`, `no_call_under_lock`, `symbol_pin`, `forbid_pattern`, and `file_parity` (with optional `in <paths>`, `func=<Name>`, and `exclude=<paths>`). The call checks (`call_order`, `require_call`, `no_call_under_lock`) follow direct calls, same-package helpers and most callbacks set on the path they check. They do not follow every callback: they miss, for example, one stored by code outside that path, read from a channel or an `any`, or handed to another package. Back a rule that depends on such a call with a `test` or a `judge`. Primitives can declare typed `obligations:` (`extra_tests`, `co_change` triggered on `any_code_changed`, `exported_api_changed`, or `struct_field_changed`, `run_gen`, and `manual_gate`), and judged invariants can attach a `where:` regular expression so `judge` and `check` show only matched source lines and skip unrelated files.

To see just the review questions, use `gofastr primitives judge`, or `gofastr primitives judge <path>...` for files you name (pass `--ref <ref>` to match `where:` sites against a Git revision's blobs without checking it out). To see which changed Go conditions have a named test, use `gofastr primitives prove --plan`. A plan with an uncovered condition exits 1. Run `gofastr primitives prove` to temporarily change each condition, run the named tests and restore the file. These commands work before the first commit. Once you have history, they report what changed since your branch left `origin/main`, or since `HEAD` if there is no `origin/main`. You can choose another branch with `--base`.

For a dependency rule, add an `imports` list to the primitive. For example, in an app with `model/` and `storage/` packages, this rule keeps the model independent of the database.

```yaml
imports:
  - deny: storage
    from: [model]
    why: Keep the model independent of storage.
    instead: Pass a value.
```

Run `gofastr primitives gen` and commit the generated test with the rule. The test passes each ban to `importcheck.Run` from `github.com/DonaldMurillo/gofastr/cmd/primitives/importcheck`. Run `go test -count=1 ./...` to check direct and indirect imports against the current dependency graph, even when Go could reuse a cached result.

Keep `from` and `deny` in the registry's Go module. If a subdirectory has its own `go.mod`, declare its import rules there. Choose real package directories outside `vendor`, `testdata`, `dist`, `node_modules` and directories starting with a dot or underscore. The generator skips files that require the `ignore` tag. If the directory also contains a build-tagged `package main` helper, the generated test uses the library’s package name.

The generator checks every output before writing. It updates or removes only regular files carrying the primitives generator header. If you already have a handwritten `primitives_imports_test.go` or a symlink with that name, move it to another name and run `gofastr primitives gen` again.

The starter north star sets three limits. Adjust them there to match your project.

- `max_markdown_files: 5` counts Markdown files, including `AGENTS.md` and `CLAUDE.md`. Reuse a guide for user documentation and keep work logs out of the tree.
- `max_go_comment_percent: 20` limits lines starting with `//` after indentation as a share of nonblank Go lines, including tests. Directives do not count as comments. Generated Go files are excluded. Keep useful API docs and local explanations.
- `max_agents_lines: 120` limits the length of the root `AGENTS.md`. Point to the owning rule when an explanation belongs in the registry.

The Markdown and Go scans skip hidden and underscore-prefixed directories, `vendor`, `node_modules`, `dist` and `testdata`.

Projects with tighter limits can add any of these entries under an invariant's `enforced_by` list. These examples allow two lines per public doc comment and no internal commentary.

```yaml
    enforced_by:
      - max_go_internal_comment_lines: 0
      - max_go_doc_comment_lines: 2
      - max_go_comment_lines: 640
```

These three checks parse production Go files. They count trailing and block comments and ignore comment markers inside strings. Doc comments belong to the package or an exported function, method, type, constant or variable. They include leading comments on exported struct fields and interface methods of public types, even inside generic type arguments or anonymous structs assigned to exported variables. Other comments count toward the internal limit. The total covers both kinds.

Directives, tests and generated files are excluded. A generated-file marker must start a comment line before the package clause. A marker inside a template string leaves the file subject to the limits. Try the limits against your current code before adopting them.

For TypeScript, JavaScript, Python and Rust, two more entries cap the lines that hold a comment. Set each to today's count and lower it as rules move into the registry.

```yaml
    enforced_by:
      - max_source_comment_lines: 310
      - max_source_test_comment_lines: 45
```

The first counts files that are no tests and the second counts test files. On a primitive they count the files its `code` matches, and the files an invariant's `applies` adds, so one folder can reach zero while the others catch up. On a north star they count the files below `owned_source`. A comment that a tool reads does not count: `eslint-disable`, `@ts-expect-error`, `# type: ignore`, a coverage or bundler hint, a shebang, and anything that starts with a `directive_prefixes` entry. Neither does a file whose leading comment says it is generated and not to be edited. Text between two JSX tags that holds `//` or `/*` counts as a comment, so write it as an expression: `{'https://example.test'}`.

### What runs automatically

New projects ship tracked Git hooks in `.githooks/pre-commit` (`gofastr primitives check --staged` plus `gofastr verify --no-vet --changed`) and `.githooks/pre-push` (`gofastr verify --strict --changed` plus `go test -race` on changed packages), activated via `core.hooksPath .githooks`. Projects without `.githooks/` fall back to a local `.git/hooks/pre-commit` running `gofastr primitives check --staged`. The CLI takes one snapshot of the index and finds the nearest registry in it. It uses the staged `go.mod`, `go.sum`, vendored dependencies and local replacements inside the checkout. Replacements outside the checkout still use the path specified in `go.mod`. The checker ignores local `go.work` overrides. Stage the module files, registry and referenced files together on the first commit. Invalid rules, stale generated files and exceeded limits block the commit. Review questions are advisory.

Git does not enable hooks automatically on clone. Run `gofastr primitives install-hooks` (or `git config core.hooksPath .githooks` when `.githooks/` is present) once in the main checkout after cloning. If you already have a hook or use another `core.hooksPath`, add `gofastr primitives check --staged` to your hook and propagate its failure. If Git was unavailable at setup, run `git init` first.

For a module inside a larger checkout, `install-hooks` prints the command to add to the parent hook. For example, `(cd './apps/shop' && gofastr primitives check --staged) || exit 1` checks just the shop module and stops the commit on failure.

Codex reads `.codex/hooks.json`. The framework starters also set up `.claude/settings.json` for Claude Code. When enabled in the agent, the `PostToolUse` command `gofastr primitives hook` points out related implementations recorded as twins. The `Stop` command `gofastr primitives stop` checks the registry, runs vet and short tests for changed packages, and reminds the agent about related rules. If you already have settings, keep them and add those two commands to their respective events. If you already have an `.mcp.json`, init keeps it; add the `gofastr-dev` entry from [Dev loop and agents](dev-livereload.md#dev-loop-and-agents). The barebones starter leaves `.claude/` alone and has no `.mcp.json`.

Stop checks for missing references even when you remove the last file in a package. If Git cannot identify the changed files, Stop reports that it skipped the Go checks and still validates the registry. If a plugin or the checker cannot start, Stop asks the agent to fix the problem once and lets an active continuation finish.

## Using primitives in another Go module

In an existing Go module, run `go get -tool github.com/DonaldMurillo/gofastr/cmd/primitives` once beside the root `go.mod`. This pins the checker without scaffolding an app. For a first rule, create `primitives/app/primitive.yml`. Replace `main.go` with a path in your project.

```yaml
primitive: app
summary: Application entry point.
code: [main.go]
invariants:
  - id: startup-errors
    rule: Report startup errors to the caller.
    judge: Does startup fail without telling the caller why?
```

Run `gofastr primitives for main.go` to see the rule. From a nested module the CLI finds the nearest module with a registry inside the checkout. A Go package named `primitives` on its own does not hide the parent registry. File arguments stay relative to where you ran the command.

`prove` tests changed guards in the registry's own Go module. The checker and the mutation runner resolve missing tool dependencies in temporary copies of `go.mod` and `go.sum`. In a project that uses `go mod vendor`, the runner builds from the pinned GoFastr module, which must be cached or available to download. The project tests still use the vendored dependencies.

The checker and mutation runner build for the host even when your shell targets another platform. The project tests in `prove` and Stop use `go.work` when its `use` directive names the module’s path. If you enter through a symlink or Windows junction, GoFastr keeps the path you used to find the workspace. If the workspace omits that module path or names it through a different link, the tests run in the module alone.

If an upgrade reports outdated `primitives_imports_test.go` files, run `gofastr primitives gen`. Review the new imports of the shared `github.com/DonaldMurillo/gofastr/cmd/primitives/importcheck` package and run `go test -count=1 ./...` before committing the regenerated tests.

### Meeting the default checks

Strict mode requires at least one primitive and north star. Each primitive must be covered directly or through an ancestor. Merge duplicate implementations listed as twins or record why they must stay apart and name their parity test. For the example app, create `primitives/northstars/architecture.yml`.

```yaml
northstar: architecture
summary: Make startup failures visible.
when: [changing startup]
covers: [app]
decisions:
  - id: return-errors
    date: 2026-12-20
    status: accepted
    decision: Return startup errors to main.
    rejected:
      - option: Log the error and continue.
        why: The process would appear ready before it could serve requests.
```

In `AGENTS.md`, end a numbered instruction with a reference to a real invariant. Indent any continuation lines under the same list item. For the example above, write the following line.

```md
1. Return a useful startup error. `app/startup-errors`.
```

Run `gofastr primitives lint` or stage the files and run `gofastr primitives check --staged`. Both commands and the agent stop hook use strict checks by default, including in existing projects. Strict mode requires at least one guide reference and validates each one. If you keep a `CLAUDE.md`, its only content should be `@AGENTS.md`.

To opt out, set `strict: false` under `primitives` in [`gofastr.settings.yml`](settings.md#the-primitives-section). The change appears in the review report. A project that opts out can still require strict checks in CI with `gofastr primitives check --strict`. Declared limits and file ownership checks apply in either mode.

### Choosing project paths

Set paths under `primitives` in the `gofastr.settings.yml` next to `primitives/`, or in a standalone `primitives.yml` at the root of a non-GoFastr or polyglot repository (even without `go.mod`). Each key is optional. If the section already exists, add the keys to it.

```yaml
primitives:
  strict: true
  owned_go: [.]
  owned_source: [web/src]
  tool_command: "primitives"
  import_check_pkg: "example.com/myrepo/internal/importcheck"
  docs_prefixes: [docs/]
  directive_prefixes: ["//mytool:"]
  analyzers:
    dir: lint
    suite: cmd/quality/main.go
  contracts:
    catalog: api/rules.go
  path_aliases:
    - match: '\btheme-token\b'
      paths: [src/ui]
  concepts:
    - effect: inline_css
      surface: ui
      match: '(?i)\binline style\b'
      rule: ui/no-inline-style
      severity: block
      instead: "Use theme tokens."
      primitives: [ui]
```

`owned_go: [.]` requires a primitive to own every non-test Go file, including files in nested modules. It skips the same directories as the Markdown scan. To start with specific directories, use `owned_go: [cmd, internal]`. The review report flags lost coverage. Expanding `[cmd, internal]` to `[.]` keeps the original coverage. `owned_source: [web/src]` does the same for every language the registry reads: each non-test Go, JavaScript, TypeScript, Python or Rust file below those roots needs an owner. It also reads directories that start with an underscore, which the Go scan skips. `import_check_pkg` overrides the Go import-checker package that `gen` imports in generated `primitives_imports_test.go` files (defaulting to `github.com/DonaldMurillo/gofastr/cmd/primitives/importcheck`). `path_aliases` and `concepts` let any repository define its own Pass-1 `plan` domain grounding and hard-rule blocks in YAML without modifying Go code.

A rule in a TypeScript, JavaScript or Python project names its test with `test_file`, as a file or as `<file>::<test name>`:

```yaml
    enforced_by:
      - test_file: 'src/lib/billing/proration.test.ts::refunds the unused days'
```

Lint refuses a file that is no test file and a name the file does not run, such as a skipped test. Run the tests with your own command. [The registry format](https://github.com/DonaldMurillo/gofastr/blob/main/primitives/README.md#tests-in-other-languages) has the details.

With these paths, `enforced_by` can name `analyzer: orderly` if `cmd/quality/main.go` imports your module's `lint/orderly` package. A `contract: RULE1` reference needs a string constant with the value `"RULE1"` in `api/rules.go`. Lint reads Go source to verify these references. Run the analyzers and contract checks in your own test or CI commands.

### Checking rules from Go tests

Import `github.com/DonaldMurillo/gofastr/primitives` to use the CLI's parser from a project test. Check both the findings from `Load` (or `LoadWithOptions` when passing custom `Options` or `LanguageAdapter` implementations) and those from lint. `reg.Lint()` runs strict checks by default. `reg.LintStrict()` also runs them when the project opts out. Built-in adapters from `DefaultLanguages()` cover Go (`GoAdapter`), JavaScript/TypeScript (`JSAdapter`), Python (`PythonAdapter`), and Rust (`RustAdapter`) for comment-aware `forbid_pattern` and `where:` site matching, `co_change` API/field triggers, and `BuildSymbolIndex` / `PlanWork` symbol grounding.

```go
package main

import (
    "testing"

    "github.com/DonaldMurillo/gofastr/primitives"
)

func TestProjectRules(t *testing.T) {
    root, err := primitives.FindRoot()
    if err != nil {
        t.Fatal(err)
    }
    reg, findings, err := primitives.Load(root)
    if err != nil {
        t.Fatal(err)
    }
    defer reg.Close()
    for _, finding := range append(findings, reg.Lint()...) {
        t.Error(finding)
    }
}
```

For project-specific tests, inspect `reg.Primitives`, `reg.NorthStars`, `reg.NorthStarsOf(id)`, `reg.Languages()`, and `reg.PlanWork` directly (using the re-exported `GraphVersion`, `Status*`, `Node*`, and `Edge*` constants). `primitives.EnforcerKinds()` lists the supported `enforced_by` keys. A custom `LanguageAdapter` that also implements `primitives.TestLister` lets `test_file` name a test in its files. `primitives.FindRoot()` locates the nearest `primitives/` beside either `go.mod` or `primitives.yml` and returns `primitives.ErrNoRegistry` when none exists.

## Reviewing the change

Ask the agent to show you how the handler knows which prompt to exclude. The browser already knows which one you’re reading. It can send that choice with the request.

Run `gofastr verify` to check the [framework contracts](contracts.md). A handler that returns the same line twice is perfectly valid as far as GoFastr is concerned. Ask the agent to put the no-repeat rule in a test and run `go test ./...`. That test tells the next person or agent what you decided, even if you delete the conversation.

In the browser, set **Minutes per round** to **25**, press **+** twice and request another prompt. The text should change. The slider should still read **25** and the counter **2**.

## Common mistakes

- **Saving the last prompt in a package variable.** Now another writer’s clicks affect which choices you get. Keep the previous choice local to the writing session.
- **Testing a handful of random draws.** The original bug can pass that test. Take each prompt in turn and check that the other two are the only choices left.
