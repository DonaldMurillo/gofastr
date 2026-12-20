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
go run ./cmd/primitives for <path>...    # what governs these files
go run ./cmd/primitives show <id>        # one north star or primitive's details and its children
go run ./cmd/primitives check [--staged] # lint, gen --check (exit 1 on failure), and advisory review packet (rule edits, twins, docs, on_change, judged, north stars)
go run ./cmd/primitives prove            # break the guards your change touched against their named tests
go run ./cmd/primitives assurance [id] [--json] # verification tier breakdown (formal, property, example, judged)
```

## Enforcement across harnesses

`.githooks/pre-commit` enforces lint and generated-file freshness through
`primitives check --staged` on every commit and feeds its packet into the
3-way pre-commit model review (`.claude/skills/review-gate/review3.py`), so
every harness and human hits the same gate at commit time.

`check --staged` reads the registry, referenced source and documentation, and
generated tests from the index, including a temporary `GIT_INDEX_FILE` supplied
by `git commit <paths>`. An unstaged generated test cannot satisfy this gate;
stage the generated file along with its registry change. Unstaged repairs do
not hide staged findings, and unstaged damage does not invalidate a clean
index. On Windows, if the process lacks symlink privileges, staged links
use the raw target text just as in a `core.symlinks=false` checkout.
Other check modes and `lint` / `gen --check` read the working tree.

`lint`, `hook`, and `stop` accept no arguments or flags. Unsupported arguments
exit 2 with usage, before reading a hook event or checking the registry.

`for <path>` lists import bans declared anywhere whose `from` names the path's
Go package directory, including a new file in that package. Each line names
the declaring primitive and source package. A ban does not extend to nested
packages or apply merely because its declaring primitive owns the file;
`show <id>` lists all declared bans with their explicit `from` scope.

For earlier in-session twin notices (`primitives hook`) and end-of-turn checks
(`primitives stop`), the repo ships thin hook configs for all four supported
harnesses:

- Claude Code: `.claude/settings.json` (`PostToolUse` + `Stop`)
- Codex CLI: `.codex/hooks.json` (`PostToolUse` + `Stop`)
- Antigravity: `.agents/hooks.json` (`PreInvocation` + `Stop`, camelCase protojson)
- Oh My Pi (`omp`): `.omp/extensions/primitives.ts` (`tool_result` + `agent_end`)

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
    # apart says the sites' code cannot be shared. Left out, the sites wait to be merged,
    # which lint reads but this repository refuses (TestNoTwinWaitsToBeMerged).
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

A file has one owner chain, but a rule can govern files of other
primitives. `applies` names them, in the same form as `code`, and the
rule then shows for those files too: in `primitives for`, in the stop
check's notice and as a `judge` question. The rule keeps one home.
Do not copy a rule into each primitive it governs.

A twins entry is a debt, not a feature. One job belongs in one
implementation, and the fix for a twin is to merge its sites and delete
the entry. An entry with no `status` waits for that merge. Lint reads
one, since older trees and the replay eval hold them, but this
repository refuses it (`TestNoTwinWaitsToBeMerged`): a twin found here
is merged in the change that finds it. An entry whose sites cannot share code, such as Go and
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
  tests of every package changed since `origin/main`, leaving out a file
  whose only change is to its comments. Packages under a nested `go.mod`
  run in that module. A testdata module is skipped: those trees exist to
  be wrong, so `go build ./...` there is not a session failure. A failure sends the agent back once, with the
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
- An `imports` entry whose `from` or `deny` uses a wildcard or names a
  directory without non-test Go source.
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
- An analyzer that is not registered or a contract rule that is not in
  the catalog.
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

`go run ./cmd/primitives assurance [id] [--json]` ranks every invariant by its strongest enforcer tier (`formal`: `analyzer`, `contract`, `exhaustive`; `property`: `property`, `model`; `example`: `test`; `judged`: `judge` only) and emits `{target, total, formal, property, example, judged, by_kind}` under `--json`. Promoting an existing invariant to a higher tier is flagged by `DiffRules` so a reviewer checks that the proof covers the full rule text.

## Generated code

`go run ./cmd/primitives gen` writes `primitives_imports_test.go` into every package
an `imports` rule names: a `TestPrimitiveImports` that fails when the banned
package enters that package's dependency closure, printing the rule's
`why` and `instead`. `gen --check` fails when a generated file is missing,
outdated or orphaned. Never edit a generated file.

## Judged invariants

Prefer `enforced_by`. Use `judge` alone only for a rule no test or
analyzer can state. `go run ./cmd/primitives judge --json` lists the questions
that apply to the files changed against `origin/main`, each with its rule
and files, for a reviewer model to answer. It asks nothing itself and
costs nothing: questions are limited to changed files on judged
invariants.

## Proving the named tests

`lint` checks that an `enforced_by` test exists, not that it fails when
the rule breaks. `go run ./cmd/primitives prove` checks that for the
guards a change adds or edits. It takes every `if` condition with a
changed line in the diff against the merge base of `origin/main` (or
`--base <ref>`), leaving out `err != nil` checks, test files, testdata
and nested modules. It breaks each one both ways with `cmd/mutate` and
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
`cmd/mutate`, which puts the file back before prove exits.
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
