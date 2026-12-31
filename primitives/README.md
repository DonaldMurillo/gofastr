# The primitives registry

What framework contributors, human or agent, must hold true while changing
the code: the primitives the framework is built from, the invariants each
one keeps, and the decisions behind them. One YAML file per primitive,
checked by `go run ./cmd/primitives lint`.

Where this is going, and in what order, is `PLAN.md` beside this file.

It replaces prose. A rule that lives in a code comment, in `AGENTS.md` or
in an architecture document is not enforced and goes stale. An enforced
rule here names the test, analyzer or contract rule that fails when it
is broken. The few that nothing can enforce carry a question for a
reviewer instead (`judge`).

## Read it one level at a time

```
go run ./cmd/primitives                  # the top-level north stars (or `list --all` for top-level primitives)
go run ./cmd/primitives about <work>...  # how we work and what is already built for a type of work
go run ./cmd/primitives plan [--json] <task>... # deterministic Pass-1 IntentGraph work plan (exits 1 when blocked)
go run ./cmd/primitives compile-rule [--json] [--primitive <id>] <english>... # lower English into verified check/obligation YAML
go run ./cmd/primitives for <path>...    # what governs these files
go run ./cmd/primitives show <id>        # one north star or primitive's details and its children
go run ./cmd/primitives lint [--strict]  # validate the registry, its references, check enforcers and configured limits
go run ./cmd/primitives check [--strict] [--staged] # lint, gen --check, co_change obligations (exit 1 on failure), and review packet
go run ./cmd/primitives prove            # break the guards your change touched against their named tests
go run ./cmd/primitives assurance [id] [--json] # verification tier breakdown (formal, property, example, judged)
```

## Enforcement across harnesses

GoFastr itself and projects created by `gofastr init` declare the checker
in `go.mod`. With the CLI installed, use `gofastr primitives` for the same
lookups and checks in either checkout.
Run `gofastr primitives install-hooks` after cloning to install the
local staged check. This command preserves custom hooks and hook paths.
See [Building with agents](../framework/docs/content/building-with-agents.md#project-rules)
for the starter registry and its limits. The rest of this section describes
the framework checkout.

`.githooks/pre-commit` enforces lint and generated-file freshness through
`primitives check --staged` on every commit, so every harness and human hits
the same gate at commit time.

`check --staged` takes one snapshot of the index, including a temporary
`GIT_INDEX_FILE` supplied by `git commit <paths>`. It reads the registry,
referenced files, generated tests and changed paths from that snapshot.
`gofastr primitives` also selects the staged checker and its in-repository
dependencies from the same tree. Stage generated tests with their registry
changes. Working-tree edits cannot hide staged findings or invalidate a clean
index. On Windows, if the process lacks symlink privileges, staged links
use the raw target text just as in a `core.symlinks=false` checkout.
Other check modes and `lint` / `gen --check` read the working tree.
The default base for `check`, `judge`, `prove` and `stop` is `origin/main`
when available, otherwise `HEAD`. They compare the working tree with the
commit your branch shares with that base, so what only `main` gained since
you branched is not listed as yours. For `check`, `judge` and `stop` that
also holds while you are merging it in.
Before the first commit they include indexed files and untracked files that
Git has not ignored.

`lint` accepts only the optional `--strict` flag. `install-hooks`, `hook` and
`stop` accept no arguments or flags. Unsupported arguments exit 2 with
usage before reading a hook event or checking the registry.

`for <path>` lists import bans declared anywhere whose `from` names the path's
Go package directory, including a new file in that package. Each line names
the declaring primitive and source package. A ban does not extend to nested
packages or apply merely because its declaring primitive owns the file;
`show <id>` lists all declared bans with their explicit `from` scope.

For earlier in-session twin notices (`primitives hook`) and end-of-turn checks
(`primitives stop`), the repo ships thin hook configs for all four supported
harnesses:

- Claude Code: `.claude/settings.json` (`PreToolUse` + `PostToolUse` + `Stop`)
- Codex CLI: `.codex/hooks.json` (`PreToolUse` + `PostToolUse` + `Stop`)
- Antigravity: `.agents/hooks.json` (`PreToolUse` + `PreInvocation` + `Stop`, camelCase protojson)
- Oh My Pi (`omp`): `.omp/extensions/primitives.ts` (`tool_call` + `tool_result` + `session_stop`)

The pre-tool entries run `scripts/merge-gate.sh` (`tools.mergegate`), not a
`primitives` command. Claude Code's also run `scripts/session-links.sh`
(`tools.sessionlinks`).

Run `primitives about <type of work>` before starting a task when you do not yet
know which packages exist: it prints the governing north stars' decisions,
existing primitives already built for that work, and matching decisions.

Run `primitives for` on the files you are about to change. It prints the owner
chain, outermost first, with its `on_change` notes, import bans, invariants and
decision summaries. It also shows recorded twins for those files, rules
other primitives apply to them, and the governing north stars.

`primitives show` prints one north star or primitive's summary, code and docs paths,
`on_change` notes, import bans, invariants with their `applies` patterns,
each twin's job with whether it is left to merge or kept apart and its
parity tests, and decisions with their rejected options and revisit
conditions. It lists the primitive's direct children (or a north star's `when`
phrases and `covers` primitives).
Read the primitive's `primitive.yml` or `primitives/northstars/<id>.yml` for the complete entry.

`AGENTS.md` points to `framework/docs/content/runtime-contract.md` for the
embedded runtime attribute tables and to the north stars under
`primitives/northstars/` for repo-wide architecture rules.

## Layout

A primitive is a directory holding `primitive.yml`. Nesting is depth: the
directory `primitives/crud/include/` is the primitive `crud.include`, a part of
`crud`. A primitive follows the job, not the package: it may own files in
several packages, and one package may be split across several primitives.

Top-level north stars live in `primitives/northstars/<id>.yml`. Each north star
declares `northstar`, `summary`, `when` (types of work it governs), `covers`
(primitive ids already built for that work), optional `invariants`, and
`decisions`. Every primitive in the repository is covered by at least one north
star (`TestEveryPrimitiveHasANorthStar`).

## primitive.yml

```yaml
# Must match the directory.
primitive: crud.include
summary: One sentence saying what this part does.
code:
  # A path.Match pattern, or a trailing slash for a whole tree.
  - framework/crud/eager.go
  - framework/imagefield/
docs:
  - framework/docs/content/includes.md
# Each line is shown when this part changes.
on_change:
  - What a change here must also do, that no test can check.
# Generated into primitives_imports_test.go.
imports:
  - deny: framework/image
    from: [framework/crud]
    why: One sentence on what the ban protects.
    instead: What to do when you need the banned package.
# One job done in more than one place.
twins:
  - job: What the sites all do.
    why: What keeps them from being one implementation today.
    # apart says the sites' code cannot be shared. Without it, strict lint
    # reports that the sites are still waiting to merge.
    status: apart
    # <package dir>.<TestName>, required with status apart.
    parity:
      - framework/crud.TestEagerLoadScrubsSoftDeleteAndHidden
    sites:
      - path: framework/crud/include.go
        note: Which function, and for what.
      - path: framework/crud/eager.go
        note: The other one.
invariants:
  - id: match-by-primary-key
    rule: One present-tense sentence that is either true or false of the code.
    enforced_by:
      # <package dir>.<TestName> (example test; also supports property, exhaustive, model)
      - test: framework/crud.TestEagerLoadScrubsSoftDeleteAndHidden
      # A registered internal/analyzers package.
      - analyzer: mapwriter
      # A framework/contracts rule.
      - contract: GOFASTR1407
    judge: A yes/no question where yes means a violation?
    # Files outside code that this rule also governs, using the same patterns.
    applies:
      - framework/crud/include.go
decisions:
  - id: match-by-primary-key
    date: 2026-11-14
    # Use superseded with superseded_by to name a successor.
    status: accepted
    decision: One sentence saying what was chosen.
    rejected:
      - option: The alternative.
        why: The reason it lost.
    revisit_if: The condition that reopens this.
    # An invariant id or <primitive>/<id>.
    upholds: [match-by-primary-key]
```

Quote any string that holds `: ` or ` #`. Block scalars (`|`, `>`) are not
read; a rule or a reason is one sentence on one line.

### Tests in other languages

`test`, `property`, `exhaustive` and `model` name Go tests. For a test in
another language, `enforced_by` takes `test_file`:

```yaml
    enforced_by:
      # The whole test file.
      - test_file: src/lib/billing/proration.test.ts
      # One test, with or without the groups around it.
      - test_file: 'src/lib/billing/proration.test.ts::refunds the unused days'
      - test_file: 'src/lib/billing/proration.test.ts::proration::refunds the unused days'
      - test_file: tests/test_billing.py::TestBilling::test_prorates
```

The file must be a test file of its language. After `::` comes the title
of an `it`, `test`, `describe` or `suite` call in JavaScript and
TypeScript, or the name of a `test_` function in Python. Lint refuses a
title that sits in a comment or a string, one spelled `skip`, `todo`,
`fixme` or with a leading `x`, one inside a group that is skipped, a group
in which no test runs, and a title that is not one plain string, such as
two strings joined or a template that takes a value. In Python it refuses a
function under `@pytest.mark.skip` or `@unittest.skip`, and every test of
a class under one; `skipif` and `skipIf` run sometimes and count. It also
refuses a method of a class that no runner collects: one whose name does
not start with `Test` and that cannot descend from `TestCase`. A base
declared in the same file is followed; one from another module counts,
since lint cannot read it. A Rust
test file can be named, but not a test in it. `test_file` ranks in the `example`
tier. Lint checks that the test exists and would run; running it is the
job of the project's own test command, and `prove` breaks Go guards only.

### Declarative `check`, typed `obligations`, and `where` selectors

- **`enforced_by: - check: "<expr>"`** runs a bounded, zero-LLM static check directly through `fs.FS` during `lint` and `check --staged` (ranked in the `formal` tier). Supported ops: `forbid_call(a, b)`, `require_call(a)`, `forbid_type_assert(Type)` (covering type assertions and type-switch cases), `call_order(first < second) func=<Name>` (requiring `first` to dominate `second` across branches), `lock_order(aMu < bMu, cMu)`, `no_call_under_lock(mu -> target)`, `symbol_pin(<var|const|type|func>: Name)`, `forbid_pattern("<re2>")`, and `file_parity(<pathA> == <pathB>)`. Optional trailing clauses (not accepted on `file_parity`): `in <path>...`, `func=<Name>`, `exclude=<path>,...`. Default scope when `in` is omitted is the primitive's `code` plus any invariant `applies`. A north star owns no code, so a check in one needs `in` or `applies`, except `file_parity`, which names its own paths. A lock that `lock_order` or `no_call_under_lock` names and nothing in the scope takes is a finding, so renaming a mutex cannot leave its check passing on nothing.
  The call checks (`call_order`, `require_call`, `no_call_under_lock`) read
  one package at a time without type-checking it. They follow direct calls,
  same-package helpers and methods, and most callbacks set on the path they
  check, in variables, parameters, slices, maps and struct fields. They do
  not follow every callback. For example, they miss one that code outside
  that path (`init` or another method) stored in a package variable or a
  field, one appended through another slice of the same array, one read from
  a channel or an `any`, and one handed to another package, such as
  `sync.Once.Do`. A clean result says nothing about those: when a rule
  depends on such a call, name a `test` or keep a `judge` beside the check.
- **`obligations:`** declares executable post-change duties on a primitive:
  - `kind: extra_tests` with `targets: [<pkg dir>...]` (or a shell-free non-Go `command:` with optional path `targets:`) — `primitives stop` automatically vets and tests listed Go packages and executes listed non-Go commands (argv-only, rejecting shell metacharacters), and `cmd/affected` includes listed Go packages whenever the primitive's non-test code changes.
  - `kind: co_change` with `when: any_code_changed | exported_api_changed | struct_field_changed` and `targets: [<path>...]` — `primitives check` and `primitives stop` block if the language-adapter API surface trigger fires and none of `targets` changed in the diff (supports Go, JS/TS, Python, Rust, and custom adapters; test files are ignored).
  - `kind: run_gen` with `command:` and `verified_by: <pkg>.<TestName>` (or a non-Go test file path) — `lint` verifies the target exists and `stop` and `cmd/affected` include Go test packages.
  - `kind: manual_gate` with `surface: visual_browser | cross_os | hardware` and `instruction:` — surfaced under `MANUAL GATES` in `check` and `plan`, and reminded once per session by `stop`.
- **`where: "<re2>"`** on a judged invariant narrows `judge`, `check`, and `scripts/claude-review.sh` to changed files with at least one non-comment match (using the file's `LanguageAdapter` comment blanker and enclosing function spans) and attaches exact `file:line (Func): snippet` sites. A changed file that cannot be read, a deleted one included, keeps the question and has no site. A file with no match is not asked about at all, so match the code that breaks the rule (`page * size`), not only the helper that keeps it (`OffsetForPage`).
- **`plan`** grounds mentioned paths (including root-level files), `path_aliases`, primitive IDs, and symbols (Go, JS/TS, Python, Rust, or custom adapters), caching the repository `SymbolIndex` atomically under `.gofastr/primitives-hook/symindex.gob` (`LoadOrBuildSymbolIndex`, keyed by Git tree, dirty file stats, and language adapters), blocks on import bans or configured `concepts` hard rules (escalating matching `guard` rules to `block` regardless of order while keeping pure read-only questions settled), surfaces top matched accepted decisions and invariants (guarding when a task proposes a previously rejected option), and lists sibling symbols, twins, extra test packages, and manual gates. The Go `primitives` package re-exports `GraphVersion` and all `Node*`, `Status*`, and `Edge*` constants for callers inspecting `WorkPlan` and `IntentGraph`.

A file has one owner chain, but a rule can govern files of other
primitives. `applies` names them, in the same form as `code`, and the
rule then shows for those files too: in `primitives for`, in the stop
check's notice and as a `judge` question. The rule keeps one home.
Do not copy a rule into each primitive it governs.

A twins entry is a debt, not a feature. One job belongs in one
implementation, and the fix for a twin is to merge its sites and delete
the entry. An entry with no `status` waits for that merge. Lint rejects
waiting twins by default. A project can allow them by setting
`primitives.strict: false` in `gofastr.settings.yml`. This repository also
enforces `TestNoTwinWaitsToBeMerged`. Merge a twin in the change that
finds it. An entry whose sites cannot share code, such as Go and
`runtime.js` or Postgres and SQLite SQL, stays: it carries
`status: apart`, a `why` that names the reason, and under `parity` the
test that runs one table of inputs through every site. A waiting entry
may name a parity test too. `primitives lint` prints how many twins are
left to merge and how many are kept apart; it checks that a kept-apart
entry names a parity test that exists, not that its `why` is a real
reason. Until a twin is merged, `primitives for` on any of its sites
prints every other site, the twin's status and its parity tests. A site
need not be owned by the primitive that lists it.

### Changes to shared rules

Before editing, use `primitives for` on the related sites it lists.
Read the rules that apply there and test related inputs against the
shared rule. Fix reproducible violations of that rule as part of the
change. Include regression tests for the fixes and for valid behavior
that must still work. In the change summary, explain why any listed
site needs no change.

## Project settings

Configure the checker under `primitives` in `gofastr.settings.yml` at the
registry root (or in a standalone `primitives.yml` for non-GoFastr and
polyglot repositories without `go.mod`). Use the exact lowercase filename on
every platform.
Strict checks apply by default to `lint`, `check` and the agent
Stop hook, including in projects without a settings file.
Set `strict: false` in this section to opt out. Use `lint --strict` or `check --strict` to
override that setting. The staged check reads the staged config, guides,
rules and source. Disabling strict checks, dropping ownership coverage or
changing an enforcer source appears in the review packet.

```yaml
primitives:
  strict: true
  owned_go: [cmd, internal]
  owned_source: [web/src]
  tool_command: "gofastr primitives"
  import_check_pkg: "github.com/DonaldMurillo/gofastr/cmd/primitives/importcheck"
  docs_prefixes: [docs/, framework/docs/content/]
  directive_prefixes: ["//mytool:"]
  analyzers:
    dir: internal/analyzers
    suite: internal/analyzers/suite/suite.go
  contracts:
    catalog: framework/contracts/catalog.go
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
      paths: [src/ui]
```

Each key under `primitives` is optional; keep settings in one file (having both
`gofastr.settings.yml` and `primitives.yml` is a lint error). Lint also checks
that every `concepts` rule, primitive ID, and path and every `path_aliases` path
exists, and that `severity` is paired with a `rule`. Weakening `concepts` or
`path_aliases` in either config file appears in `RuleEdits` during `check` and
`stop`. `check --staged` and `install-hooks` work with either `go.mod` or a
standalone `primitives.yml`. The analyzer and contract paths above are
the defaults. Set them to the files in your own module. An `analyzer` names
a package under `dir` imported by `suite`. A `contract` names a string literal
declared as a Go constant in `catalog`. Lint checks the Go source without
running either tool. For custom languages or programmatic overrides in Go, call
`primitives.LoadWithOptions(root, primitives.Options{...})` with any custom
`LanguageAdapter` implementations alongside the built-in `GoAdapter`,
`JSAdapter`, `PythonAdapter`, and `RustAdapter` returned by `DefaultLanguages()`
(and inspect `reg.Languages()`, `reg.IsSourceFile(path)`, and `reg.IsTestFile(path)`).
The [other-module walkthrough](../framework/docs/content/building-with-agents.md#using-primitives-in-another-go-module)
shows how to use `github.com/DonaldMurillo/gofastr/primitives` from Go tests.

## What the harness enforces

`.githooks/pre-commit` enforces the registry on every commit across all harnesses,
while `.claude/settings.json`, `.codex/hooks.json`, `.agents/hooks.json`, and
`.omp/extensions/primitives.ts` wire the same in-session `primitives hook` and
`primitives stop` checks for each supported harness (with Claude Code deny rules
in `.claude/settings.json`).

- **`primitives hook`** runs after every tool call that can change a
  file. It looks at what the working tree changed and, once per session,
  tells the agent about a changed file that is a twins site.
- **`primitives stop`** runs when a session tries to finish. It checks
  the registry and generated import tests, then runs vet and the short
  tests of every package changed since the default base, leaving out a file
  whose only change is to its comments. A project with prose limits still
  checks those limits for comment-only edits and for Markdown outside its
  owned paths. Packages under a nested `go.mod`
  run in that module. A changed `go.mod` or `go.sum` builds its whole
  module, and the build leaves no program in the tree. A testdata module is
  skipped: those trees exist to be wrong, so `go build ./...` there is not a
  session failure. The checks get five minutes; what still runs then is
  stopped (on Unix, with the test programs it started) and reported as a warning. A
  failure sends the agent back once, with the
  output, as a block decision on stdout: the hook runs through `go run`,
  which cannot pass on the exit code Claude Code treats as blocking. A tree that already passed is not tested again. Once the
  code passes it asks, once per session, whether another code path does
  the same job and needs the same change. For each primitive whose code
  changed it shows the `on_change` lines, and names the `docs` when none
  of them changed. For each changed file, including test files, it shows
  once per session every rule another primitive `applies` to it, with its
  `judge` question. If the session edited, removed, or superseded an
  existing invariant or accepted decision, it also reminds the agent once
  per session to escalate unless the user explicitly approved the change.
  Changing an existing nonempty `revisit_if` or a rejected alternative's `why`
  counts as a decision edit. Adding an alternative or a first revisit
  condition remains additive and does not trigger that notice.
- **Deny rules** cover what cannot be taken back: a forced push, a push
  to `main`, discarding the whole working tree (`git reset --hard`,
  `git clean`, `git checkout .`, `git restore .`), and reading `.env`
  files or SSH keys. A deny rule matches the command as written, so it
  stops the usual spelling, not every route to the same end.

## What lint refuses

- A separate `primitives/config.yml`, a `gofastr.settings.yml` or `primitives.yml` that is
  miscapitalized, invalid or not a regular file at the registry root, both `gofastr.settings.yml`
  and `primitives.yml` present together, an unknown key under `primitives`, an invalid `strict` boolean,
  an unsafe `tool_command`, an overly broad `directive_prefixes` entry, an invalid `import_check_pkg`,
  invalid `concepts` or `path_aliases` entries, a missing configured source, or a path that is not a
  clean, project-relative path. `analyzers` requires both `dir` and `suite`. `contracts` requires `catalog`.
- An empty `owned_go` list, overlapping roots or a root with no non-test Go
  source. Each non-test Go file below those roots must have a `code` owner.
  Use `[.]` for the whole project, including nested modules. The scan skips
  the same directories as the Markdown count.
- An empty `owned_source` list, overlapping roots or a root with no
  non-test source file. Each non-test file below those roots that a
  language adapter reads (Go, JavaScript and TypeScript, Python, Rust or
  a custom one) must have a `code` owner. The scan skips directories that
  start with a dot, `testdata`, `node_modules`, `vendor` and `dist`. It
  reads a directory that starts with an underscore, which only Go
  ignores, so a Go file there needs an owner although `owned_go` skips
  it. A Go file that both scans read is reported once.
- In strict mode (the default), a missing primitive or north star, any
  primitive without a covering north star, or a twin still waiting to merge.
  A root `AGENTS.md` must end at least one numbered instruction with a
  backticked `owner/invariant` reference. Indent continuation lines under
  the numbered item. Each reference must name a real primitive or
  north-star rule. A root `CLAUDE.md`, if present, must
  contain only `@AGENTS.md`.
- An unknown key, a missing `summary`, `rule` or `decision`, an id that is
  not kebab-case, or a `primitive` that does not match its directory.
- An unquoted value that ` #` cuts short: YAML reads the rest of the line
  as a comment.
- A child whose parent has no `primitive.yml`.
- A `code` entry that matches no file, or a file claimed by two primitives
  where neither contains the other.
- A `docs` path that is not a file.
- An `applies` entry that matches no file, or only files its own
  primitive already owns.
- An `imports` entry whose `from` or `deny` uses a wildcard, names a
  directory without non-test Go source or points through a symlink, into a
  nested Go module or into a directory excluded from the Markdown scan.
  Source files that require the `ignore` build tag do not supply a package name.
- Conflicting package names in a directory named by an import rule. A
  build-tagged `package main` helper can sit beside a library. The generated
  test uses the library's package name.
- A `twins` entry with no `why`, with fewer than two sites, or with a
  site that is not a file.
- A `twins` entry whose `status` is anything but `apart` (an empty
  `status:` included), one with `status: apart` and no `parity` test, a
  `parity` test that does not exist, or one listed twice. Lint checks that
  a parity test exists, not that it runs every site; that is a reviewer's
  question.
- An `enforced_by` (`test`, `property`, `exhaustive`, `model`) or `parity` test that does not exist or whose package
  directory is not a plain path (a glob, or one that `path.Clean` would
  change). `property` accepts `Test*` or `Fuzz*` top-level functions (randomized property, differential, or fuzz checks); `exhaustive` (`Test*`) requires a finite-domain exhaustive check over every reachable state; `model` (`Test*`) requires a stateful trace/concurrency model check (ranked in the `property` tier); `test` and `parity` accept `Test*` only. Passing a `Fuzz*` name to `test`, `exhaustive`, `model`, or `parity` is refused. Test files starting with a dot or underscore do not count, because
  Go always ignores them. OS-specific and build-tagged test files still count
  so lint can validate references for other platforms and opt-in test runs.
- A `test_file` that is not a file, that names a Go file or a file that is
  no test file of a language the registry reads, or that names after `::`
  a test the file does not run or a test in a language whose tests cannot
  be listed.
- An analyzer that is not registered or a contract rule that is not in
  the catalog.
- A `check` enforcer with an unknown op, malformed syntax, invalid `forbid_pattern`
  regular expression, nonexistent `in`/`exclude`/`file_parity` path, missing `func=`
  on `call_order`, a lock that nothing in the scope takes, or a live violation
  against the checked tree.
- A `where` selector on an invariant without `judge`, or whose value is not a valid
  regular expression.
- An `obligations` entry with an unknown `kind`, an `extra_tests` entry missing both `targets` and `command`, declaring a `command` with shell metacharacters or control characters, or naming a target that is not a Go package/test directory (or, when `command:` is set, matches no file), a `co_change` entry with an unknown `when` trigger or nonexistent target, a `run_gen` entry missing `command` or a valid `verified_by` Go test (`<pkg>.<TestName>`) or non-Go test file, or a `manual_gate` entry with an unknown `surface` or empty `instruction`.
- A project-wide `enforced_by` limit exceeded or set to an invalid value.
  `max_markdown_files` takes a non-negative integer and counts `.md` files
  case-insensitively. `max_go_comment_percent` takes an integer from 0 to
  100 and counts lines starting with `//` after indentation, excluding
  directives, as a share of all nonblank Go lines including tests.
  A generated-file marker must appear at the start of a comment line
  before the package clause to exclude a file. Both limits skip directories
  beginning with a dot or underscore, `testdata`, `vendor`, `node_modules`
  and `dist`.
  `max_agents_lines` takes a non-negative integer and requires a root
  `AGENTS.md` within that line count. A final line counts even without a
  newline.
- Exceeding a production Go comment limit or setting it to anything other
  than a non-negative integer. `max_go_comment_lines` counts all comment
  lines, `max_go_internal_comment_lines` counts those outside package and
  exported declaration docs, and `max_go_doc_comment_lines` applies to each
  doc comment separately. Docs include leading comments on exported
  fields and methods of exported structs and interfaces. These checks
  parse the Go files, count trailing and block comments, and skip
  directives, `_test.go`, `.gen.go`,
  `_generated.go`, generated headers and the directories excluded above.
  A parse error fails the scan. Only declared limits run.
- Exceeding a source comment limit or setting it to anything other than
  a non-negative integer. Both limits read the files of a language other
  than Go that the registry reads. `max_source_comment_lines` counts the
  lines that hold any part of a comment in the files that are no tests,
  and `max_source_test_comment_lines` counts them in the test files, so a
  project that sets one leaves the other kind of file unlimited. On a
  primitive both count the files its `code` and the invariant's `applies`
  match, and a child's file only where those paths hold it. On a north
  star both count the files below `owned_source`, and a project that names
  no `owned_source` gets a finding. They skip a comment a tool reads (a
  lint or type-check switch, a coverage or bundler hint, a shebang), a
  comment that starts with a `directive_prefixes` entry, a file whose
  leading comment holds `@generated`, or says it is generated and says
  "do not edit" or "do not modify", and the
  directories `owned_source` skips. A line of a block comment that holds
  only whitespace is not counted. The JavaScript scanner does not know
  JSX text, so `//` or `/*` written as text between two tags counts as a
  comment: write it as an expression, `{'https://example.test'}`.
- An invariant with neither `enforced_by` nor `judge`.
- A decision that upholds an invariant that does not exist, or a
  superseded decision that names no successor.
- A north star under `primitives/northstars/` whose file stem is not
  kebab-case, whose `northstar` does not match its file name, whose id
  collides with a primitive, that misses `when`, `covers` or `decisions`,
  that names an unknown or duplicate primitive under `covers`, whose
  accepted decision omits `date` or `rejected`, or whose superseded
  decision carries `upholds` or `revisit_if`.

## Assurance tiers

`go run ./cmd/primitives assurance [id] [--json]` ranks every invariant by its strongest enforcer tier. The `formal` tier includes `analyzer`, `contract`, `exhaustive`, `check` and all `max_*` limits. The `property` tier includes `property` and `model`. The `example` tier means `test`, and `judged` means `judge` only. It emits `{target, total, formal, property, example, judged, by_kind}` under `--json`. Promoting an existing invariant to a higher tier is flagged by `DiffRules` so a reviewer checks that the proof covers the full rule text.

## Generated code

`go run ./cmd/primitives gen` writes `primitives_imports_test.go` into every package
an `imports` rule names: a `TestPrimitiveImports` that fails when the banned
package enters that package's dependency closure, printing the rule's
`why` and `instead`. `gen --check` fails when a generated file is missing,
outdated or orphaned. The orphan scan skips subtrees with their own `go.mod`
and vendored code. Before changing any files, `gen` checks that each existing
output and orphan is a regular file with the primitives generator header.
Move any unrelated file or symlink with that name before running `gen`.

In every external module, `gofastr primitives gen` and `Registry.Generate` emit tests
that import `github.com/DonaldMurillo/gofastr/cmd/primitives/importcheck` (or the
configured `import_check_pkg` override, aliased as `importcheck` when its last path
segment differs). Its `Run` function checks each `Ban` against the app package's
dependencies, listed with no build tags whatever `GOFLAGS` sets.

## Judged invariants

Prefer `enforced_by`. Use `judge` alone only for a rule no test, declarative
`check`, or analyzer can state, and attach a `where` regular expression when
only specific code sites can violate it. `go run ./cmd/primitives judge --json`
lists the questions that apply to the files changed against the default base,
or to the paths you name instead (`judge <path>...`), each with its rule,
files, and matched `sites` (skipping language comments via `LanguageAdapter`),
for a reviewer model to answer. Pass `--ref <ref>` to read file contents for
`where` site matching directly from a Git revision without checking it out. It
asks nothing itself and costs nothing: questions are limited to changed files
on judged invariants.

## Proving the named tests

`lint` checks that an `enforced_by` test exists, not that it fails when
the rule breaks. `go run ./cmd/primitives prove` checks that for the
guards a change adds or edits. It takes every `if` condition with a
changed line in the diff against the merge base of the default ref (or
`--base <ref>`), leaving out `err != nil` checks, test files, testdata
and nested modules or vendored packages. It builds `github.com/DonaldMurillo/gofastr/cmd/mutate`
from the project's GoFastr dependency, breaks each guard both ways, and
runs only the tests the registry names for that file, from its owner
chain and the rules applied to it, in the file's own package.

A `SURVIVED` guard is one no named test catches: add the case that
does, name the test that already does, or delete the guard. `UNPROVEN`
means no named test was shown to catch the file's guards: its package
holds no named test, or `cmd/mutate` failed on it (a survivor, a mutant
that does not build, or a red baseline). Either makes it exit 1, and a
`--base` that shares no commit with HEAD makes it exit 2. A file the
build constraints leave out on this machine (`_windows.go`,
`//go:build integration`) is listed as `SKIPPED`, not proven: run prove
where it builds. `--plan` lists the guards and tests without running
anything. Stopping prove with Ctrl-C or SIGTERM passes the signal to
`cmd/mutate`, which puts the file back before prove exits. On Unix, SIGHUP
and SIGQUIT also wait for restoration.
Each guard costs two test runs, so the stop hook does not run it; run it
before opening a pull request. It proves guards only: a rule that claims
more inputs than its tests try still needs a reviewer.

## Adding an entry

1. Find the owner with `primitives for <path>`. If the path has none, add a
   primitive, under an existing parent where one fits.
2. Write the invariant as a sentence that can be false.
3. Name what enforces it. If nothing does, write the test first, break
   the code, and watch the test fail. `primitives prove` does this for
   the guards your change touched.
4. Record a decision only where an alternative was considered and lost.
5. Run `go run ./cmd/primitives lint` and `go run ./cmd/primitives gen`.
6. Delete the comment or prose the entry replaces.
