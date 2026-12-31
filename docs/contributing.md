# Contributing to GoFastr: commands, process and where things live

`AGENTS.md` is the short version. This page holds what it points to: how to
build, test and check the tree, how a pull request is reviewed and merged,
and where each kind of code lives. Rules about the code itself live in the
primitives registry; `AGENTS.md` says how to look a file's rules up.

## Before you start, at length

The original form of the guide's reading list, with the history behind it.

**Before writing any UI, runtime, `framework/uihost`, OR code that *emits*
UI, read [`framework/docs/content/runtime-contract.md`](../framework/docs/content/runtime-contract.md)
and check the `frontend` north star in the primitives registry. Emitting UI
covers the app generator (`cmd/gofastr`), batteries, and anything
that produces markup or CSS. This is mandatory.
Emitting a styled `<div>` is writing UI. A generator that ships CSS is a
generator writing UI badly.**

**Before adding, moving, or extracting anything under `framework/`, check
the `architecture` north star in the primitives registry.** It captures the
layering rules, scaffold-and-own policy, facade, and cycle-breaking
interfaces (`entity.Registry`, `db.Executor`).

The primitives registry and runtime contract capture failure *classes*
caught the hard way so they don't repeat:
- **Navigation**: three wrong attempts before the SSR/island/SSE model
  was written down.
- **Styling/structure ownership**: caught 2026-06 building the Meridian
  flagship. The app generator accreted ~70 bespoke CSS rules
  (`.mrd-*`, `.gofastr-*`, an `AppSpecBaseCSS` string) and hand-rolled
  markup that duplicated, or worked around, components that already
  existed (`ui.Grid`, `ui.Stack`, `ui.ThemeToggle`, the `--font-heading`
  token). The fix was to delete all of it and compose/extend the design
  system. The app generator now ships **zero** CSS. See Hard rules 7–9.

**Before adding, renaming, or removing any exported API, route, CLI
subcommand, JSON field, or auto-generated artifact, the `gofastr-docs`
skill at `.claude/skills/gofastr-docs/SKILL.md` auto-loads. Docs ship
in the same commit as the code change, not a follow-up. The docs
live in `framework/docs/content/*.md` and are embedded into the
`gofastr` binary at build time. `gofastr docs` browses them; the
MCP tools `framework_docs_list` / `framework_docs_get` /
`framework_docs_search` (`framework.WithMCPTools(mcptools.Register)` from
`framework/docs/mcptools`; package framework never imports the corpus)
expose them to agents connected to a live app.**

The registry paragraph that opened this list is still in `AGENTS.md`.

## Common operations

- **Build / run the example website**: `./scripts/dev-watch.sh` (auto-rebuild + livereload, port `:8082`). Dev-watch writes to `/tmp/` because the watched tree must stay clean.
- **Build canonical binaries**: `make build` (→ `dist/gofastr`, `dist/kiln`) or `make build-all` (also builds `site` and `meridian` into `dist/examples/`). The `dist/` directory is the **only** sanctioned build output location and is gitignored.
- **Test what you changed**: `make test`. Every local gate (`make test`,
  `make analyze`, `make test-race`, `make test-pg`, `make red-tests`,
  `scripts/coverage-floors.sh`) and CI's
  pull-request run scope to the AFFECTED packages: `go run ./cmd/affected`
  walks the import graph from what differs between the working tree and
  `origin/main` (staged, unstaged, untracked and deleted files; a file
  under testdata or an embedded asset marks its owning package) and
  prints the closure, or runs the command after `--` with it appended.
  Changing go.mod, go.sum, cmd/affected or the coverage gate
  (scripts/coverage-floors.sh) widens to everything; a changed row of its
  table (scripts/coverage-floors.txt) selects that row's package. A base
  ref that cannot be resolved also widens to everything: the tool degrades
  to the full run, never to a skipped one. A test that reads files outside its package
  (a repo walk, a doc, another package's source) declares them with
  `//gofastr:test-reads <pattern>` in the test file, or the selection
  never picks it up when those files change: `dir/`, a base name like
  `*_test.go`, a root-anchored `/README.md`, a glob with `**`, or
  `importers:<import path>`. `scripts/test-reads-audit.sh [pkgs]` finds
  the undeclared ones: it records every file each test binary opens
  itself (Go's test log) and fails on a file whose change would not
  select its reader. CI runs it weekly. Subprocess reads (`go run`,
  `git`) and build-tagged tests stay invisible to it. The command after
  `--` also gets the change set in `GOFASTR_AFFECTED_FILES` (or
  `GOFASTR_TEST_ALL=1` on a full run). A command line longer than
  `-max-line` gets `./relative/dir` paths instead of import paths; the
  default is 24,000 characters on Windows and no limit elsewhere. `cmd/gofastr`'s generated-app
  builds read it through `clitest.VariantBuild`: outside a full run the
  one app that builds is appgen's `TestUnionApp`, plus any variant whose
  named inputs changed. A new generator feature goes into that union app
  spec (`cmd/gofastr/internal/appgen/testdata/union/gofastr.yml`).
- **Test everything**: `./scripts/test-all.sh` (or `make test-all`), or
  `GOFASTR_TEST_ALL=1` in front of any of the gates above. Pushes to main
  and the merge queue always run everything in CI.
- **Repo analyzers (type-aware invariants as vet checks)**: `make
  analyze` builds `cmd/vettool` and runs it over the tree; it also runs
  in CI's vet step, and the pre-push hook runs it over the packages you
  changed (`cmd/affected -direct`), on the host OS only. `make analyze` and CI vet
  each affected package on the host OS, then on windows and darwin the
  packages whose Go files differ from the ones that first pass read
  (`cmd/affected -files-differ-from`), so `_windows.go` and `_darwin.go`
  files are checked without reading the rest three times. Every build of `cmd/vettool` passes
  `-buildvcs=false` (repolint's `vettool-buildvcs` rule): go vet caches
  each result under the vettool binary's hash, and a commit stamped into
  the binary makes every commit re-vet everything. The registered set is
  `internal/analyzers/suite/suite.go`. Each analyzer package's registry
  entry, `tools.analyzers.<package>`, holds the bug shapes its analyzers
  catch and the postures they stay quiet on, and each diagnostic names
  the fix: read them when a finding fires. Where a diagnostic's name is
  not its package (`clienttimeout` lives in `hygiene`), the analyzer
  index in `internal/analyzers/README.md` gives the package in brackets.
  `internal/analyzers/README.md` indexes the analyzers, one line each,
  and lists the lints and gates that hold the same kind of rule outside
  the vet suite. The rule most code trips
  is `mapwriter`: never range a map while writing output, iterate
  `slices.Sorted(maps.Keys(m))`, so SSR/email/prompt bytes are
  deterministic. New invariants go in
  `internal/analyzers/` ONLY when they need type information;
  pattern-shaped rules belong in the contracts pipeline
  (`framework/contracts`, `gofastr verify`), which already owns bespoke
  CSS, hard navigation, bespoke EventSource, and inline style/script.
  Every reader of a hand-written text file strips a leading byte order
  mark through `core/bom` (including `core/dotenv`, `core/markdown`, and
  `core/yaml`); a new reader joins `TestReadersIgnoreBOM`.

  Every registration is wrapped in `allow.Guard`
  (`internal/analyzers/allow`): a site that is the shape ON PURPOSE
  carries `//gofastr:allow(<analyzer>) <why>` on the diagnostic line or
  alone on the line immediately above it. The contracts pipeline uses
  the same marker spelling. The reason is mandatory: a bare marker
  silences nothing. That is the
  only exception mechanism — never add a per-site silent posture to a
  rule for one caller.
  An analyzer package that is written but not registered must say why
  in `internal/analyzers/suite/suite.go` — `TestEveryAnalyzerIsWiredOrExplained`
  fails on one that is neither registered nor explained.
- **Check coverage floors**: `scripts/coverage-floors.sh` holds each
  package's own statement coverage to its row in
  `scripts/coverage-floors.txt`. A row sits 0.5 under what CI measures.
  The gate fails when coverage falls below a row, and also when it is
  2.0 or more above one: run `scripts/coverage-floors.sh --rebaseline`
  and commit the table. A package with no row must hold 80%.
  `--rebaseline` raises rows, adds rows for packages at 80% or more and
  drops rows of deleted packages. It never lowers a floor: do that by
  hand, with the reason in the commit. CI reads the merged profile its
  Test step wrote (`COVERPROFILE=<file>`), measured with Postgres up.
  Without `TEST_POSTGRES_DSN` the Postgres suites skip and their
  packages measure lower than their rows. Rules: `tools.coverage`.
- **Run the adversarial red probes**: `make red-tests` (or
  `scripts/red-tests.sh Red` to run only the probes). Red probes are
  `*_red_test.go` files tagged `//go:build red` that assert the SECURE
  behaviour and fail while the finding is open; `go test ./...` never
  sees them. A fix converts its probe into a permanent
  `*_security_test.go`; a probe that is deleted says why in the commit
  message and beside the sibling test that carries the contract. The raw
  `go test` output is kept at `.gofastr/red-tests.log`.
- **Check for duplicated code**: `make dupl` (dupl at threshold 80 over
  the repo's Go files, examples/evals/testdata/`*.gen.go` excluded). It
  fails unless the clone groups it finds are exactly the ones
  `scripts/dupl-baseline.txt` lists, each clone by file and length, each
  group with a reason after ` # `. A new or grown group whose sites do
  one job is a twin (hard rule 14): make it one implementation. Keep it
  only where the code cannot be shared, with a twins entry on the
  owning primitive with `status: apart` and a `parity` test that pins
  the sites; or where the sites do two
  jobs that only share a shape, which a merge would have to steer (see
  below). For either, run `scripts/dupl.sh --rebaseline` and replace
  the new line's `UNREVIEWED` with the reason, naming both jobs for the
  second. After a merge, `--rebaseline` drops the
  group's line. The threshold stays at 80
  (`tools.dupl/threshold-stays-at-80`), and
  `TestDuplThresholdOnlyGoesDown` refuses raising it. Merge by composition: a shared
  function, embedded type, narrow interface or func value that reads on
  its own and does a job of its own. A merge callers would steer (a flag,
  a mode, an options field naming the caller, a branch on the caller) or
  hand their own steps to is refused (`tools.dupl/merge-by-composition`).
- **Check cognitive complexity**: `make gocognit` (gocognit over the
  same files as dupl: tests, and new files you have not added to git
  yet, included). Every function scoring over 15 is
  listed in `scripts/gocognit-baseline.txt` as
  `<score> <file> <function>`, and a listed score may only fall. Two
  things fail: a new function over 15 or a listed one that grew, and a
  change that edits a line inside any function over 15, however small the
  edit: the function you change is the function you simplify, in the same
  change. The change is your working tree against `--base <rev>`, CI's
  pull request base, or the merge-base with main. Split the function into
  functions that each do a job of their own, or return early instead of
  nesting, then run `scripts/gocognit.sh --rebaseline`, which lowers or
  drops lines and never adds or raises one. A merge of copies that would
  raise a score is one its callers steer, so keep the copies apart. A
  listed function that only moved or was renamed gets its line edited by
  hand at its old score. `TestCognitThresholdOnlyGoesDown` refuses
  raising the threshold. The pre-commit hook runs
  the gate on every commit with no skip variable, and CI runs it again.
  Why 15: `evals/complexity/`. Rules:
  `tools.gocognit`.
- **Run the FULL repo suite (build + vet + test, no cache, generous timeout)**: `./scripts/test-all.sh`. Use this before/after large refactors: it covers the slow chromedp suite (`examples/site`) and `kiln/integration`. `RACE=1`, `SHORT=1`, and a trailing package path are all supported.
- **Test the site end-to-end (chromedp)** with `go test ./examples/site/ -run TestE2E`.
  Set `GOFASTR_BROWSER_PATH` to a Chrome, Chromium, or Edge executable
  to use it before the search of PATH and standard install locations.
- **Clean build artifacts**: `make clean` (wipes `dist/`, `bin/`, `gen/`, `.gofastr/`).
- **Audit no-binaries-committed**: `find . -maxdepth 3 -type f -size +500k ! -path "./.git/*" ! -path "./dist/*" ! -name "*.go" ! -name "*.md"`. Anything in the result is a stray binary in the source tree; either move it to `dist/` or remove it before commit.

## Pull requests and proving guards

These are the guide's Hard rules 10 to 13 in full.

10. **Read the PR's line-level review comments before merging.** After
    opening a PR and after every push to it, run
    `./scripts/pr-review-findings.sh <N>` — it collects line comments,
    review bodies, and issue comments (paginated) from every reviewer,
    and `--gate` exits non-zero while any review thread is unresolved,
    so triage is enforced, not remembered: reply to each thread with the
    accept/reject disposition, resolve it, and only then merge. The raw
    calls behind it, for when you need them:
    `gh api --paginate repos/DonaldMurillo/gofastr/pulls/<N>/comments`. The
    `--paginate` is load-bearing: without it the fetch silently stops at the
    first page, so a multi-page review (exactly the miss this rule exists to
    catch) looks empty. The line-level review lives there, NOT in
    `repos/DonaldMurillo/gofastr/issues/<N>/comments`, which returns only
    issue-level comments. Read `/pulls/<N>/reviews` too, and read the BODY,
    not just its "Actionable comments posted" count: findings the bot could
    not attach to a line sit there under "Outside diff range comments", and
    PR #206 hid five that way, including a Major on the change set's own
    anti-vacuity gate. A review bot showing `pass`
    in `gh pr checks` means it RAN, not that it found nothing: PR #198
    showed `CodeRabbit pass` while holding 12 unread comments, six of
    them Major. Triage every finding on merit and say which you rejected
    and why. Silence is not triage.

11. **Prove the guard, don't reason about it.** A condition you argued was
    correct is untested until you have watched it fail. Break it, run the
    test, put it back. v0.67.0's review found three guards written that same
    week that nobody had made fail: a DSN check that read a bare key as
    consent nobody gave, a scope exemption where a cross-tenant grant cleared
    an owner refusal, and an anti-vacuity gate that skipped its own assertion
    on a populated table. Each took one mutation to expose and none had cost
    more than a minute to prove.

12. **Watch every PR you open, without asking.** Right after creating a
    PR, subscribe to its activity (`subscribe_pr_activity`) so review
    comments, CI results and merge conflicts reach the session, and
    handle them as they come. Never end with "want me to watch the PR?":
    the answer is always yes. Resolve a merge conflict with main as soon
    as it shows up (merge main in, no force-push).

13. **Always a reviewer.** A PR merges only after a reviewer has read the
    diff and its findings are triaged (rule 10). The author's own review
    and green CI are not a review. A reviewer is a person, a review bot,
    or an adversarial review: agents that did not write the change, each
    told to break it rather than confirm it, with every finding checked
    against the code. A bot that skips a PR for its size (CodeRabbit stops
    at 100 files, Bugbot at a line count) has not reviewed it, and Greptile
    reviews one PR an hour, so splitting a large PR for the bots alone
    trades one wait for several: review it adversarially instead. Its
    findings and their triage go on the PR, not in the repo.

**The Claude review.** Adding `ready-to-merge` to a PR starts it, so taking
the label off and adding it again after a push reviews the new commits. To
ask at any other time, or on a fork's PR, comment
`@gofastr-agent-review review` as an owner, member or collaborator. It
reads the whole diff, however many files change: the diff is split into parts of
up to 150,000 characters, one session reads each, and their answers become one
review. Only a diff over about 38 MB (256 parts, the most GitHub runs) fails.
The generated `.tar.gz` archives named in the workflow count as read, since a CI
test compares each with its source files.
The GoFastr Agent Review app then posts:

- **One summary comment**, which every later review rewrites: the risk if the
  change is wrong, how confident the review is that it can be merged (1 to 5,
  at most 3 while something must be fixed or was not read), what the change
  does, and a list of the findings.
- **A comment on the line** of each new finding that must be fixed. A problem
  that a thread already reports is linked from the summary instead.
- **A review and a check.** The check, "GoFastr Agent Review", is set on the
  commit it read:

| What it found | Review | Check |
|---|---|---|
| something that must be fixed | requests changes and adds `changes-needed` | fails |
| nits only, or nothing | approves | passes |
| nothing that must be fixed, but it could not read every file, or commits arrived while it read | comments only | fails |
| anything on a fork's PR | comments only | fails |

A run that breaks off or is cancelled marks the check as an error and says so
in the summary comment. The check belongs to one commit, so a push needs a
new review. Changes to the base branch never affect it. If you move a PR to
another base, ask for a review again.

A PR that is merged before its review ends, or that never had one, can still be
reviewed: the diff is then taken against the commit it was merged onto. Read
the result, and fix what must be fixed in a new PR.

An approval means Claude found nothing that must be fixed. No test shows how
hard it looked, and text in a PR could talk it out of a finding, so read a PR
from someone you do not know yourself.

Nits go to the open "Review nits" issue, one comment per PR, and never hold
up a merge. To clear them, take a batch in one PR, check that each still
applies, and close the issue; the next nit opens a new one. If you think a
request for changes is wrong, say why on its thread, resolve it, and ask
again: the next review reads the reply. Dismissing the review does not
change the check.

Each review counts against the owner's Claude subscription limits, and a PR
with a large diff counts once for each part. If some parts fail, "Re-run failed
jobs" on the run reads only those. The rules are in `tools.claudereview`. A comment runs the workflow from `main`,
and the label runs the PR's own copy of it. A PR that edits the workflow can
therefore make the check say anything: read that edit yourself.

It needs the app installed with write access to pull requests, issues and
commit statuses, one repository variable, `REVIEW_APP_CLIENT_ID` (the app's
client ID), and two Actions secrets:

- `REVIEW_APP_PRIVATE_KEY`: a private key made on the app's settings page.
- `CLAUDE_CODE_OAUTH_TOKEN`: the output of `claude setup-token`, valid for a
  year.

**Merge labels.** The labels say whose turn it is. Each agent harness runs
`scripts/merge-gate.sh` before a tool call and refuses to merge a PR until
they allow it and every review thread is resolved (`tools.mergegate`). Only
sessions started in this repository load that hook; in any other, check both
yourself. When it lets a merge through, the hook also tells an agent whose
harness reads hook output, such as Claude Code, if the Claude review of that
commit has not finished, broke off or did not approve it, and what to do about
it. It does not hold the merge for that.

| Label | Set by | Meaning |
|---|---|---|
| `agent-working` | the author, on opening the PR and before each round of changes | still being written; do not merge |
| `ready-to-merge` | the author, when finished | CI passes, every thread is answered and resolved; review the latest commit and merge |
| `changes-needed` | the reviewer | the review found something to fix; the author removes it once every point is handled |
| `needs-owner` | anyone | waiting for the repository owner's decision; removed only after they answer |
| `review-follow-up` | anyone, on an issue | a review point the owner agreed to postpone |

An agent that stops with a pushed, green PR that still lacks
`ready-to-merge` is sent back once per commit by `scripts/review-nudge.sh`
(a Stop hook in the Claude Code, Codex and Antigravity configs, and the
omp extension's `session_stop` handler) with the command that swaps the
labels, so nobody has to ask it to start the review.

Whoever merges also checks what labels cannot show: a review of the latest
commit has nothing left to fix, including points in its body or summary, and
each postponed point has its own `review-follow-up` issue; the Claude
review's nits need neither. When finished,
the author takes `agent-working` off and adds `ready-to-merge`. A push
makes that mark stale: take the label off and add it again once the new
commits are reviewed. The merger never adds it to a PR another
agent is still writing. On a PR with no author at work, such as Dependabot's,
the reviewer adds it after reviewing. The owner can tell an agent to merge
anyway; it then quotes them: `MERGE_PERMISSION='<their words>' gh pr merge <N>`.
On a stack merge that covers every PR it lands.

**Stacked PRs.** A series of PRs that build on each other lands as one
GitHub stack, merged all or nothing. Base each PR on the one below it,
then `./scripts/stack.sh create <bottom> ... <top>`. A PR opened later
joins the top with `./scripts/stack.sh add <stack> <pr>`: `create`
refuses a PR already in a stack, so never create a second stack for
the same series. When every layer is green and triaged,
`./scripts/stack.sh merge <top>`. `scripts/stack.sh view <N>` shows a
PR's stack, and `scripts/stack.sh unstack <stack>` dissolves one. `gh stack` does the same
where GraphQL is reachable; Claude Code cloud sessions cannot reach it,
so there the script, and the REST fallback in `pr-review-findings.sh`,
are the way.

## Styling and the design system

The full text of Hard rules 7 to 9. Each is also a registry entry
(`ui.styling/one-styling-surface`, `ui/survey-before-building`, and the
Meridian screenshot `on_change` line on `ui` and `ui.styling`).

7. **One styling surface.** Generators and apps ship ZERO bespoke CSS and
   ZERO hand-rolled structural markup. ALL styling + layout lives in the
   design system: `framework/ui` components (CSS via
   `registry.RegisterStyle`), `core-ui/app` layouts, `core-ui/style`
   tokens. A surface that needs styling the design system doesn't provide
   is a MISSING component / layout / token: add it *upstream* and compose
   it. Tripwires that mean STOP, you're drifting: a `*BaseCSS` string
   accreting rules; an invented `.mrd-*`/`.gofastr-*` class; setting a CSS
   property where a `var(--*)` token belongs; overriding a component's
   internals from outside instead of giving the component a config/variant.
   The one app-side surface is the owned style sheet (`<name>.style.css`
   + `gofastr gen styles`): scoped to its own markup, tokens only, and
   barred from kit internals. It is how an app draws what the kit
   deliberately does not ship: its site header, footer and docs page
   (`examples/site/{siteheader,sitefooter,docpage}`; the app spec
   writes the same packages into generated apps). It is never a patch
   for a component that should have a variant.
8. **Survey before you build.** Before hand-rolling any UI markup or CSS,
   `grep` `framework/ui` + `core-ui` for an existing primitive. The
   catalog is large (Hero, Grid, Stack, Cluster, DetailList, Form,
   FormField, AuthCard, Sidebar, ThemeToggle, Card, Section,
   DataTable, StatCard, charts, PageHeader, …). Reinventing or
   CSS-overriding an existing component is the #1 failure mode here. If
   it's genuinely missing, add it to the design system, not locally.
9. **Pixels, not probes, and dogfood the flagship.** Never claim a UI
   "works / polished / verified" from a DOM dump, a11y tree, or
   computed-style probe: those cannot see layout or composition.
   Screenshot the *rendered* page and read it (use `chromedp` →
   `FullScreenshot` to a PNG if Playwright hangs on the SSE connection).
   For any framework/design-system change, verify `examples/meridian`
   end-to-end: marketing, app, auth, admin, mobile, light + dark. Meridian
   is the design-system completeness canary: a surface there that needs
   CSS the components don't provide is a gap to fix upstream, never a patch.

## Publishing the DevTools extension

Every GoFastr release carries `gofastr-devtools.zip`. The stores take that file as it is. A maintainer uploads it by hand from the project's own publisher account.

### Before the first upload

- **Chrome Web Store:** [register a developer account](https://developer.chrome.com/docs/webstore/register). It costs a one-time fee and needs 2-Step Verification. The account's email address cannot be changed later, so use one the project keeps.
- **Edge Add-ons:** [register in Partner Center](https://learn.microsoft.com/en-us/microsoft-edge/extensions/publish/create-dev-account). It is free and needs a personal Microsoft or GitHub account.

### For each release

1. Download `gofastr-devtools.zip` from the GitHub release. Upload final releases only: a store takes each version number once, and `v1.2.0-rc.1` and `v1.2.0` are both `1.2.0` in the manifest.
2. Load it unpacked and open its tab on a GoFastr app and on a page that is not one.
3. Upload it to each store, check the listing and the privacy answers below, and submit it for review.

A release that did not touch `cmd/gofastr/internal/devtoolscmd/` or the look of the UI kit needs no upload.

### Listing

**Name:** GoFastr DevTools (from the manifest)

**Summary:** from the manifest

**Category:** Developer Tools

**Language:** English

**Description:**

> Adds a GoFastr tab to DevTools for apps built with GoFastr, the Go web framework.
>
> - Page: the islands, polls, widgets and components on the page. Point at one to highlight it, or open it in the Elements panel.
> - Signals: each signal's value, its scope, and how many elements show it.
> - Requests: what made each request (a navigation, a poll, an RPC), its status and its time.
> - Events: the runtime's events, signal writes and server pushes, newest first.
> - Logs: the server's log, live, for an app running under gofastr dev.
> - Server: the Go type and source file behind the page, and the app's pages, under gofastr dev.
>
> It works on any page that loads the GoFastr runtime. On other sites it adds nothing.
>
> It reads only the tab whose DevTools are open, and sends nothing to its publisher. Chrome lists "Read and change all your data on all websites" for it, as it does for every extension that adds a DevTools panel.
>
> Docs: https://gofastr.dev/docs/devtools

**Images:** at least one screenshot of 1280 × 800 pixels. The 128-pixel store icon is `icon-128.png` in the zip.

### Privacy answers

These are true of the extension today. Check them against the code before you certify them.

- **Single purpose:** Shows developers what the GoFastr runtime is doing on the page they are inspecting.
- **Permissions:** the manifest asks for none. Chrome still shows "Read and change all your data on all websites", because of `devtools_page`. If a form asks for the reason: the extension adds a DevTools panel, and reads and highlights parts of the page a developer is inspecting.
- **Remote code:** no. Every script is in the package. The panel passes its own `page.js` to the inspected page through `chrome.devtools.inspectedWindow.eval`.
- **Data collected:** none. The panel shows the inspected page's state inside DevTools and keeps it in memory, never on disk. The recorder it puts in the page stops 75 seconds after DevTools closes. Its only requests go to the inspected app's own `/mcp`. They carry the page's CSRF token, which goes nowhere else.
- **Privacy policy, if a store asks for one:** https://gofastr.dev/docs/devtools, under "What it can read".

## Where to look first

- Architecture rules, invariants, and design decisions live in the primitives
  registry (`AGENTS.md` shows how to query it).

- New UI / any styling decision? It goes in the design system, full stop
  (Hard rules 7–8). Start in `framework/ui/` if it composes intent
  (PageHeader, FormField, DataTable, Hero, AuthCard). Use `core-ui/html`
  if it maps 1:1 to an HTML tag, `framework/headless` for the unstyled
  structure + accessibility contract a styled component renders
  through, `framework/ui` for page frames
  (`ui.Stack{Screen: true}`, `ui.ContentRow`, `ui.Container`: the
  page column, the sidebar row, the centered container), and
  `core-ui/style` for tokens (incl. `DarkColors`).
- Applying general design or visual-polish guidance? Implementing
  aesthetic detail here means **extending `framework/ui` and the theme
  tokens**: never inline CSS into a page, an app, or the generator.
  Aesthetics ship as components + tokens, so every surface inherits them.
- New island? Use `core-ui/widget` builder.
- Uploading the DevTools extension to the Chrome Web Store or Edge
  Add-ons? [Publishing the DevTools extension](#publishing-the-devtools-extension).
- Theme tokens? `framework/ui/theme` for the canonical theme;
  `core-ui/style` for the underlying machinery.
- Entity model, columns, relations, validators, EntityDeclaration?
  `framework/entity/`. Most other framework subpackages depend on it.
- HTTP CRUD handler / batch / cursor / stream / upload / typed query /
  MCP tool generator / eager loading / includes? `framework/crud/`.
- Filtering, sorting, pagination, DSL parsing? `framework/filter/`,
  `framework/pagination/`, `framework/dsl/` (each is its own pkg).
- Lifecycle hooks (BeforeCreate/AfterUpdate/etc.)? `framework/hook/`.
- Auto-migration / schema diffing / dialect detection?
  `framework/migrate/`.
- Multi-tenancy, soft delete, RBAC? `framework/{tenant,softdelete,access}/`.
- Cron, events, file-field upload helper, slow-query logger?
  `framework/{cron,event,file,slowquery}/`.
- App lifecycle, plugins, registry, typed hooks? Stay in `framework/`
  root. These are the App spine (see `primitives/northstars/architecture.yml`
  and `primitives/app/`).
