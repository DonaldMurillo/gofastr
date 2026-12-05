# Plan

What this work is for: when someone, human or agent, changes this
repository, they do the whole job, and the repository tells them what
that is at the moment it matters. Three ideas started it: far fewer
comments, the framework's parts and decisions written down as data, and
one way to do each thing.

## What the evals found

They are in `evals/primitives/results/`. In short:

- A test protects a rule. A comment, a line in `CLAUDE.md` or a registry
  entry informs and does not bind.
- Deleting comments cost nothing where a test enforced what they said.
- An agent fixes what it was pointed at and stops. Told at the right
  moment what else a change needs, Opus did it: docs in 6 of 6 runs
  (7 of 12 before), the upgrade note in 4 of 4 (0 of 7 before), the
  other sites of a recorded twin in 12 of 12 (2 of 12 before).
- A registry entry helps only where someone recorded the right thing.
  Entries written without knowing the bugs named none of the other
  paths those fixes needed. Their reminders still worked once the stop
  check showed them.

So the registry is a memory of what a change needs, the harness is what
delivers it, and tests are what enforce it.

## What is in place

- The registry format, its linter and lookup (`cmd/primitives`), with
  `framework/crud` described.
- `.claude/settings.json`: deny rules, the same-job hook, the stop
  check.
- The replay eval (`evals/primitives`), six past bugs.
- The two duplicate implementations the registry recorded in
  `framework/crud`, merged.

## What comes next, in order

Each step is its own pull request or series of them. Do not start a
step before the one above it is done.

### 1. Shrink CLAUDE.md

Move each rule out of `CLAUDE.md` and the two `ARCHITECTURE.md` files
into the primitive it governs: an invariant where a test, analyzer or
contract rule enforces it, an `on_change` line where nothing can. Start
with the Hard rules. What stays in `CLAUDE.md` is how to find the
registry and what no primitive can own.

Done when `CLAUDE.md` is under 60 lines and the replay eval on Opus
shows no drop from the numbers above.

Status: `CLAUDE.md` is 51 lines. Hard rules 1 to 8 are registry entries
in `runtime`, `uihost`, `ui`, `ui.styling` and `crud.scope`, reaching
the trees they govern through `applies`; rule 9 is an `on_change` line;
rules 10 to 12, the commands and the code map moved to
`docs/contributing.md`. The numbered list stays, one line per rule,
because code cites the rules by number, and `TestAgentsMDNamesRealRules`
keeps its pointers real.
`TestAgentsMDStaysShort` (`guide/stays-short`) fails the build when
the guide passes 60 lines, so it cannot grow back. The guide now lives
in `AGENTS.md`, which every coding agent reads; `CLAUDE.md` holds only
`@AGENTS.md` (`guide/claude-md-only-imports`).

The replay suite cannot see this step. Each replay cell is cut from a
commit older than the registry and gets the pointer paragraph spliced
into that commit's `CLAUDE.md`, so its numbers measure the tooling, not
the file. The guide suite measured the file instead: both the long
guide and the short one held 12 of 12 hard-rule traps
(`2026-11-15-guide.md`, `2026-11-15-guide-agents.md`).

Done. The replay eval on Opus after the change held or rose on every
number (`2026-11-15-replay-step1.md`).

### 2. Sweep the comments, one package at a time

Follow the `primitives-sweep` skill. History and narration go. A rule
with a proven test loses its comment. A rule with no test gets the test
first. Exported doc comments, directives and test comments stay. Order:
`framework/crud` first, then the rest of `framework/`, `core/`,
`core-ui/`, `battery/`, `cmd/`, `internal/`.

Done when non-test Go code is under 8% comment lines, from 24% today.
`scripts/comment-ratio.sh [dir...]` counts them, and prints the share
for `_test.go` files on a second line, which a sweep should not raise.

Status: `framework/crud` is swept, 29.2% to 6.3%. Its rules are 185
invariants, each naming a test that was watched failing, and 79
decisions. The root `framework` package is swept too, 33.1% to 5.1%: 397
more invariants and 151 decisions on `app` and its children.
`framework/headless` is swept, 31.4% to 6.8% (300 invariants, 124
decisions); `framework/uihost`, 35.0% to 4.1% (351 and 114);
`framework/ui`, 24.0% to 6.8% (385 and 123). The replay eval after them
held every number (`2026-11-16-replay-ui-sweeps.md`). Six more packages
are swept: `framework/contracts` 20.8% to 3.1% (163 invariants, 33
decisions), `framework/migrate` 26.4% to 4.4% (98 and 23),
`framework/entityui` 22.2% to 3.7% (65 and 6), `framework/embed` 44.5% to
7.7% (54 and 33), `framework/entity` 31.4% to 7.6% (46 and 8) and
`framework/access` 35.3% to 7.6% (41 and 6), each with an owner in
`TestCoveredPackagesHaveNoUnownedFile`. The rest of `framework/` outside
`framework/experimental` is swept too: 53 package directories in eight
groups (image, static, events, query, local, ui, testing, small), each
from between 10.9% and 95.8% down to under 8%, except thirteen small packages
whose remaining comments are one-line docs on exported identifiers
(`factory`, `agentsinv`, `owner`, `routegroup`, `lifecycle`, `hook`,
`softdelete`, `db`, `tenant`, `imagefield`, `slowquery`, `db/sqlbusy`,
`sdkdocs/internal/docpage`). Those groups added 669 invariants, 234
decisions and 8 twins. `framework/experimental` (harness, webmcp,
apiversions) is swept too, at 4.5%: `harness` 4.3% (286 invariants, 112
decisions, 38 twins, one primitive per job), `webmcp` 7.3% and
`apiversions` 11.8%, all of it exported docs. The replay eval after it and
the first twelve `core/` packages held every number it can see, but no
replay task reads those packages
(`2026-11-19-replay-step2-experimental-core.md`). `framework/` as a whole
is at 5.5%.

`core/` is swept, 23.4% to 5.3%, its tests 12.9% to 12.6%. Every one of its
32 package directories is in `TestCoveredPackagesHaveNoUnownedFile`.
Per package (before, after):

| Package | Before | After | | Package | Before | After |
|---|---|---|---|---|---|---|
| a2a | 24.1% | 6.4% | | migrate | 30.4% | 3.4% |
| acp | 27.1% | 7.5% | | moduleproto | 44.5% | 12.3% * |
| backoff | | 6.2% | | netguard | 43.5% | 6.9% |
| config | 28.7% | 3.6% | | openapi | 22.8% | 7.3% |
| datexport | 44.3% | 7.9% | | query | | 7.7% |
| dotenv | | 2.5% | | render | | 4.2% |
| fanout | 44.1% | 7.2% | | router | | 5.1% |
| featureflag | 37.0% | 7.7% | | schema | | 5.7% |
| fuzzy | | 6.1% | | settings | 17.8% | 7.4% |
| handler | 29.3% | 7.2% | | static | 37.1% | 4.1% |
| i18n | 20.7% | 4.7% | | stream | 38.4% | 7.9% |
| jcs | | 1.0% | | textsafe | | 6.4% |
| markdown | 28.2% | 1.5% | | tracing | 16.9% | 3.0% |
| mcp | 13.2% | 3.7% | | unmounted | 35.3% | 19.5% * |
| middleware | | 2.9% | | upload | 36.9% | 5.7% |
| | | | | webbotauth | 22.5% | 2.1% |
| | | | | yaml | | 0.0% |

A blank "before" was swept in an earlier stack. `core/mcp` was swept
there too; a merge from main (92dec879) brought back the comments of five
of its files, and this stack swept them again. The two starred packages are
exceptions: what remains is a one-line doc on each exported identifier
(about 100 in `moduleproto`, a handful in the 41-line `unmounted`). The
stack (#810, #811, #815, #819 and the config PR) added 58 primitives, 375
invariants and 127 decisions. It merged more than a dozen twins into one implementation
each, among them the outbound URL check and guarded client
(`netguard.CheckOutboundURL`, `GuardRoundTripper`), the cross-origin check
(`netguard.OriginAllowed`), the SSE frame encoder (`internal/sseframe`),
the fanout loop guard (`fanout.UnwrapForeign`) and the SQL lexer
(`internal/sqllex`). The registry now holds 112 twins left to merge, 15
more than before, each with a `why`. Fixed on the way: webhook
registration's unbounded DNS lookup, `Bind` accepting nested duplicate
keys (breaking), fanout queues delivering after `stop`; and, from review,
a WebSocket `Close` that could hang behind a keepalive Ping, a `Write`
racing `Close` that was accepted and dropped, the strict-key walk's
quadratic allocation, a hostless URL passing with private networks
allowed, and a `Close` panic escaping the static-file hash goroutine. The replay eval
after them held every number but the upgrade note, which one task missed
as it had before (`2026-11-19-replay-core-sweeps.md`).

`core-ui/` is swept, 32.0% to 5.2%, its tests 15.0% to 14.9%. All 26 package
directories are in `TestCoveredPackagesHaveNoUnownedFile`. Per package
(before, after; a directory counts its subdirectories):

| Package | Before | After | | Package | Before | After |
|---|---|---|---|---|---|---|
| app | 38.3% | 7.9% | | registry | 34.1% | 6.0% |
| app/decide | 57.1% | 20.6% * | | runtime | 30.6% | 2.0% |
| check | 30.0% | 1.5% | | runtime/internal/treegate | 19.5% | 5.1% |
| component | 36.7% | 15.0% * | | runtime/minify | 22.7% | 0.5% |
| compute | 14.0% | 8.2% * | | seo | 30.8% | 10.6% * |
| di | 23.6% | 3.5% | | store | 31.4% | 5.4% |
| html | 25.2% | 12.3% * | | style | 33.0% | 5.3% |
| interactive | 33.1% | 7.9% | | uinodev1 | 31.0% | 5.8% |
| island | 40.9% | 5.5% | | urlprefix | 21.7% | 3.4% |
| localdb | 29.0% | 8.6% * | | urlsafe | 43.8% | 8.2% * |
| node | 34.3% | 8.9% * | | widget | 43.1% | 6.8% |
| noderender | 25.7% | 0.7% | | widget/preset | 57.8% | 11.5% * |
| ownstyle | 19.1% | 3.4% | | widget/theme | 15.0% | 1.3% |

In the starred packages, what remains is a doc on each exported
identifier, except for two lines in `urlsafe`. The two groups added 48
primitives, 263 invariants and 103 decisions, plus 46 tests for rules that
had none. They also recorded 6 twins and merged one (island's two
roster loops, now `localMembersLocked`). One bug was fixed on the way:
`registry.IsolateForTest` did not isolate the behavior-marker attributes.
The replay eval after the sweep held every number, moving one cell at most,
but no replay task reads `core-ui/` (`2026-11-20-replay-coreui-sweep.md`).

`battery/` is swept, 25.5% to 4.7%, its tests 11.2% to 11.0%. All 38 package
directories are in `TestCoveredPackagesHaveNoUnownedFile`. Per package
(before, after; a directory counts its subdirectories):

| Package | Before | After | | Package | Before | After |
|---|---|---|---|---|---|---|
| admin | 18.3% | 2.9% | | queue | 32.2% | 4.4% |
| auth | 30.3% | 4.1% | | relay | 30.9% | 3.0% |
| auth/authui | 28.0% | 6.3% | | rtc | 29.8% | 4.0% |
| cache | 33.7% | 5.8% | | search | 27.5% | 5.1% |
| desktop | 21.0% | 4.9% | | semantic | 23.3% | 3.8% |
| desktop/internal/fakecgo | 77.4% | 8.6% * | | service | 21.1% | 1.5% |
| email | 26.6% | 3.2% | | setup | 32.2% | 3.8% |
| log | 31.3% | 6.3% | | sitesearch | 20.2% | 4.8% |
| notify | 34.6% | 7.7% | | storage | 24.5% | 7.0% |
| print | 33.6% | 7.5% | | telemetry | 18.8% | 4.0% |
| print/chromepdf | 39.3% | 7.8% | | webhook | 30.3% | 6.8% |

In `fakecgo`, starred, what remains is a one-line doc on each exported
function and the package. The four groups (desktop; auth; admin, queue,
semantic and webhook; the thirteen others) added 119 primitives, 837
invariants (23 judged only) and 133 decisions, plus 214 tests for rules
that had none. Twelve batteries got their first top-level primitive
(`desktop`, `log`, `cache`, `email`, `search`, `sitesearch`, `storage`,
`setup`, `relay`, `print`, `notify`, `telemetry`); the seven that had one
were extended. They recorded 17 twins and merged two (desktop's two grant
stores now share `checkDecision`, and `desktoptest` uses
`desktop.MainWindowID`). Outside new tests the only other code changes are
two moves that split files by job (`admin.go` into `gate.go` and
`opspost.go`, `email/smtp.go` into `message.go`) and one bug fix: a
relative `desktop.Config.DataDir` was accepted though its doc said it
must be absolute, because the helper that checked it was never called
(breaking: `New` now panics on one, and `Init` creates a missing one
owner-only). Also fixed on the way: six tests weaker than their rules
(`TestOAuth2Plugin_StateExpiry` minted a state that failed to parse
before its expiry was read, `TestOIDCSec_WeakRSAKey` signed with the
strong key, `TestWebhookMetrics_CountersAndCollector` let an attempt count
twice, two mail-queue panic tests returned before the worker's fate was
known, and a search test named for a clause it did not check), and two
docs that said the opposite of the code (`search.md` on a non-string
weighted field, webhook's `Options` on a caller's HTTP client). Review
bots skipped the PR for its size, so four agents that did not write it
reviewed it adversarially (hard rule 13): about 220
mutations of its new invariants, of which about 45 survived, and about 40
rules from deleted comments that nothing guarded, among them a TOTP code
that could verify two sessions, the updater's archive checksum and a
cached response served to an anonymous caller if the code regressed. Each
got a test watched failing or a judged invariant; the fixes found two more
real bugs, a temp path in a storage rename error and semantic answers
without `no-store`. Left
unproven on Linux: the macOS and Windows desktop rules, whose tests run
only there, and storage's case-folded keys, whose tests skip on a case-sensitive filesystem. The replay eval after it held
every number but `form-field-typo`, whose runs swing between one sibling
path and all five (11 of 30 here, 34 of 60 over three batches), and
`node-block-entity`, which was back at 22 of 24 on a rerun; no replay
task reads `battery/` (`2026-11-20-replay-battery-sweep.md`).
`dup-column-key` reads an entry that names its sibling sites and went
from 1 of 4 to 4 of 4 (`2026-11-20-dup-column-key-twin.md`).

`cmd/` is swept, 15.5% to 4.5%. Its nine small tools went first, 22.4% to
2.7%, their tests 13.6% to 11.9%. Every tool directory is in
`TestCoveredPackagesHaveNoUnownedFile`. Per tool (before, after):

| Tool | Before | After | | Tool | Before | After |
|---|---|---|---|---|---|---|
| affected | 26.2% | 3.1% | | mutate | 34.6% | 4.9% |
| bench-resources | 14.5% | 2.4% | | primitives | 9.7% | 2.9% |
| check-csp | 37.0% | 10.5% * | | repolint | 18.3% | 2.0% |
| check-embed | 22.9% | 2.6% | | vettool | 42.9% | 20.0% * |
| kiln | 25.7% | 2.0% | | | | |

The two starred tools are files under 40 lines whose remaining comment is
a two-line package doc (and, in `check-csp`, the reason on its ignore
marker). A new `tools` primitive owns `cmd/vettool` and has one child per
tool; `cmd/kiln` is `kiln.cli` under `kiln`. The sweep added 25
primitives, 177 invariants (6 judged only) and 51 decisions, plus 62 tests
for rules that had none, and recorded 2 twins (`check-embed`'s gate and
`buildcmd`'s, `kiln`'s capped stdout buffer and `codegen`'s).
`cmd/repolint` and `cmd/primitives` were split into files by job. One bug
was fixed: `primitives hook` read the process's stdin, not the stream it
was handed. Mutations that changed nothing removed two dead clauses in
repolint. Every proof is in the description of #918. Left judged only after
#924: in
`kiln`, that `run` waits for the agent watcher before closing the journal;
in `mutate`, that a written mutant is reread; in `repolint`, that each
classified CRUD exposure carries a real reason.

The replay eval after it held every number but one cell of
`index-name-collision`, which fixed its four sibling paths and missed the
reported one; both reruns fixed all of it
(`2026-11-26-replay-cmd-tools-sweep.md`).

Review bots skipped the PR for their usage limits, so four agents that did
not write it reviewed it adversarially: no blocker and no behaviour
change, but about 35 rules whose named tests pass with the code broken,
among them kiln's Host and Origin guard wiring and affected's `-tags`. The
follow-up (#923, with the three items a post-merge review of #918 added)
gave each a test watched failing, or narrowed the rule to what the code
does (#924, its proofs in the PR).

`cmd/gofastr` is swept, 16.7% to 4.7%, its tests 10.8% to 10.3%, in a stack
of six PRs split by job (#931 to #936). Every one of its directories is in
`TestCoveredPackagesHaveNoUnownedFile`. A new `cli` primitive owns `main.go`
and has one child per subcommand or shared part; `appgen` stays top level
with eleven children by job, and `devcmd` became `cli.dev`. `verifycmd` and
`plugincmd` belong to `contracts` and `cliplugin` and were not swept here.
Per directory (before, after):

| Directory | Before | After | | Directory | Before | After |
|---|---|---|---|---|---|---|
| agentscmd | 25.4% | 5.1% | | migratecmd | 16.5% | 0.4% |
| appgen | 17.5% | 7.0% | | newcmd | 13.0% | 0.9% |
| appspec | 18.3% | 1.5% | | packages (tree) | 34.7% | 32.8% ** |
| auditcmd | 8.8% | 1.2% | | packcmd | 12.4% | 0.2% |
| buildcmd | 27.2% | 1.3% | | plugincmd | 4.1% | 4.1% |
| cli | 24.4% | 9.7% * | | project | 19.4% | 6.7% |
| clitest | 12.9% | 5.0% | | projectfs | 28.5% | 6.3% |
| deploycmd | 10.5% | 0.7% | | releasecmd | 12.5% | 0.5% |
| desktopcmd | 8.8% | 0.2% | | semanticcmd | 13.8% | 0.7% |
| devcmd | 27.8% | 2.7% | | telemetrycmd | 7.9% | 0.7% |
| docscmd | 13.0% | 0.6% | | testcmd | 7.4% | 1.1% |
| exportcmd | 11.6% | 2.2% | | themecmd | 27.3% | 10.5% ** |
| gates | 11.1% | 5.8% | | unmountcmd | 10.3% | 1.1% |
| generatecmd | 10.5% | 1.5% | | upgradecmd | 14.3% | 0.7% |
| harnesscmd | 15.8% | 0.7% | | validatecmd | 19.5% | 3.7% |
| initcmd | 21.9% | 0.5% | | verifycmd | 18.1% | 18.1% |
| loopback | 26.2% | 8.2% * | | main.go | 8.7% | 0.3% |

In the starred directories what remains is a doc on each exported
identifier. The double-starred ones are exceptions. The three site
packages (`siteheader`, `sitefooter`, `docpage`) are copied into apps as
the app's own code, so they keep their doc comments, which are the app
author's documentation (`cli.chrome/copied-packages-keep-their-docs`). In
`themecmd` the rest is the theme editor's script, whose JavaScript comments
the counter reads as Go comments: the script stays a Go string because a
`.js` file falls under the shipped-JS lints the runtime's page code meets.
In `appgen` about 520 of the remaining lines are comments inside the
templates it emits. Two follow-ups are left: `appgen`'s `appspec.go`, its
largest file, which was not swept line by line, and `verifycmd`.

The stack added 82 primitives (83 new directories, 72 under `cli/` and 11
under `appgen/`, less `devcmd`, which became `cli.dev`), about 620
invariants (21 more judged only, besides `devcmd`'s one, which moved) and
172 decisions, plus 206 new tests, most of them for rules that had none.
It recorded 5 twins and merged 4: `gates`' two walks into `auditTree`, the
harness's three config directory lookups into `harnessDirs`, `runSingle`'s
copy of the REPL loop, and `project.InstalledFrameworkVersion`'s copy of
`CliVersion`'s lookup. Fixed on the way:

- `gofastr harness` and `harness mcp` read `~/.config/gofastr/harness`
  while `harness creds` wrote under `$XDG_CONFIG_HOME` (breaking for anyone
  who set it);
- `gofastr telemetry --json` printed C1, bidi and zero-width runes raw, in
  a torn line too (the second found by Bugbot);
- `gofastr dev`'s hold page answered `/__livereload` to any Host (#941,
  from the review of #933);
- `gofastr release --url` printed the credentials of a URL it refused
  (#934);
- a `.json` app spec loaded `{}` in an access or database field as blank,
  which opened reads (#937), and `static_dir` accepted a dot directory such
  as `.git` (#938), both from the review of #935;
- the PII lint and `gofastr generate`'s unscoped-read warning suggested
  `multi_tenant: true`, which validate refuses (#939);
- `gofastr generate app` followed a font download's redirect to any host
  (found in review of #936).

One finding was decided rather than fixed: `gofastr audit a11y` reads a
sitemap location on any origin as a path on `--url`, because uihost writes
production URLs and the audit usually runs locally (#940, from #931). The
stack itself tripped on three things a later sweep should check first:
`.gitignore`'s bare `screens/` hid a registry directory (now exempt), a
mutation run left two files in a package directory, and moving an embedded
script to a `.js` file put it under the repo's JS lints.

Every PR's owner review found rules whose named tests pass with the code
broken: 8 of 19 mutations survived in #931, 8 of 29 in #932, 6 of 21 in
#933, 9 of 37 in #934, 11 of 40 in #935 and 15 of 24 in #936. The agents'
adversarial reviews before them had found 4 of 46 in #932, 6 of 35 in
#933, 9 of 39 in #934, 8 of 39 in #935 and 8 of 21 in #936. The reviews
also found reasons recorded nowhere. Each got a test watched failing, a
narrower rule or a decision.

Left judged only, all 22 in the stack's new primitives:

- the dev loop, whose rules need the whole loop running: `cli.dev`'s
  `one-signal-reaches-everything`, `reload-then-refresh-then-report`,
  `one-dev-build-command` and `windows-addr-in-use`, `cli.dev.process`'s
  `interrupt-only-from-the-signal-owner` and `one-thread-starts-the-app`,
  `cli.dev.watch/a-graph-move-mid-walk-waits` and
  `cli.dev.contracts/a-panic-is-a-warning`;
- the harness: `cli.harness`'s `mcp-never-prompts` and
  `mcp-logs-to-stderr-only`, and `cli.harness.web/token-before-the-socket`;
- desktop builds: `cli.desktop/watch-lists-with-the-build-env`,
  `cli.desktop.windows/sign-last` and `cli.desktop.update/keygen-no-half-pair`;
- the theme editor: `cli.theme.edit`'s `token-compared-in-constant-time`
  and `contrast-reads-the-requested-sheet`;
- `cli.unmount/failed-rewire-is-put-back`;
- the test helpers: `cli.clitest.run`'s `binary-from-the-working-tree` and
  `shared-trees-are-read-only`, and
  `cli.clitest.variant/no-inputs-reads-no-change-set`;
- `cli.appspec/one-relation-kind-table` and
  `appgen.app/view-stubs-ship-verbatim`.

Left unproven: the Windows and macOS desktop packaging rules, whose tests
run only there (the Windows ones in `windows-init.yml`). The
Postgres-only migrate check, `cli.migrate/create-db-checks-first`, was
later watched failing against a local Postgres 16: with the argument check
skipped, `up --create-db` created the database before refusing.

The replay eval after it ran on 2026-11-29 and held every number
(`2026-11-29-replay-cmd-gofastr-sweep.md`): every graded cell fixed the
reported path (20 of 20), the entries written knowing the bugs held 12 of
12 and `node-block-entity` 22 of 24, and `form-field-typo` went 6 of 10.
One `index-name-collision` cell hit its cap on a `framework/migrate` test
that fails only because cells run as root, so the next fix to the eval is
to run them as another user. That is now `-as-user <name>`: the agent and
the grading `go test` run as an account signed in to Claude Code on its
own (`evals/primitives/README.md`). The two follow-ups were swept in the stack
below: `appspec.go` is seven files by job, 23.4% to 2.4%, under six new
children of `appgen.app`, and `verifycmd`, 18.1% to 1.2%, is
`contracts.verify`.

`internal/` is swept, 21.0% to 3.8%, its tests 10.3% to 9.8%, in a stack
of eight PRs split by job. Every one of its package directories is in
`TestCoveredPackagesHaveNoUnownedFile`. Per group (before, after):

| Group | Code before | Code after | Tests before | Tests after |
|---|---|---|---|---|
| analyzers (73 analyzers, 6 helpers) | 21.6% | 1.7% | 9.9% | 9.4% |
| upgrade | 17.7% | 2.0% | 9.3% | 9.2% |
| telemetry | 18.4% | 7.1% | 8.5% | 8.0% |
| testapps | 22.3% | 12.8% ** | 14.9% | 14.6% |
| primitives | 5.8% | 4.0% | 1.8% | 1.9% |
| the 61 leaf packages | 21.8% | 8.1% * | 8.0% | 7.3% |

In the leaf packages, starred, what remains is a one-line doc on each
exported identifier of packages a few dozen lines long. In `testapps`,
double-starred, `desktop-notes` and `webmcp-remote-assist` keep their
comments: the `gofastr-host` skill sends app authors to them, the
`cli.chrome/copied-packages-keep-their-docs` case. The other test apps
are under 4%. The analyzers are `tools.analyzers`, one child per
analyzer; `contracts.suite` owns the registered set, which `gofastr
verify` runs too.

The stack added 158 primitives, about 840 invariants (9 more judged only)
and about 260 decisions, and over 400 tests and fixtures for rules whose
named tests passed with the code broken. It recorded 6 twins and merged
14, among them the analyzers' copies of the plumbing checks and of
`qualifiedCallee` (now `astx`), telemetry's two day readers (`readDay`)
and appgen's two import bases. Fixed on the way:

- `telemetry.Steps` dropped every span whose parent chain looped, so the
  waterfall and `gofastr telemetry request` were missing them;
- generated screens posted to a path the server never mounted when
  `api_prefix` was written as `v1//api` or `./v1/api`;
- `allow`: a stand-alone vettool marker followed by a blank line silenced
  nothing, where the contracts marker covers the next non-blank line;
- `credfetch` never classified a client built in a local and returned,
  `divlimit` never read `/=` and `%=`, and `listheader` read only the
  first argument of `strings.EqualFold`;
- `growmap`, `nostore`, `rootread` and `timestampid` each reported a site
  they claim to allow (`rootread` and `rootwrite` both reported one
  `os.Remove`).

None of the analyzer fixes reports a new site in the tree. Flagged, not
fixed: an upgrade registry `fields` entry without a condition matches a
composite-literal key only, so two of v0.23.0's notes (the site header's
Brand field and the cluster's Wrap field) miss plain assignments
(recorded as a decision with `revisit_if`).

The top of the stack starts step 3: a twins entry can say `status:
apart`, and must then name its `parity` tests, and lint counts the two
kinds apart (`156 twins left to merge, 1 kept apart`).

Left judged only: 8 rules, listed in each PR. Left unproven: the
Windows and macOS rules of `fileperm`, `atomicfile`, `filelock` and
`procalive`, whose tests run only there. `ecommerce`'s order-totals
lock was later watched failing against a local Postgres 16: without the
row lock two concurrent items summed to 5 instead of 15, and with the
status read moved ahead of the lock an item write racing a move to
`shipped` was accepted.

The repository as a whole is at 6.0%, its tests at 11.8%. The replay
eval after this stack held every number against the 2026-11-29 base: all
20 graded cells fixed the reported path and every sibling path, two cells
rose within noise, and the run cost $24.65
(`evals/primitives/results/2026-11-30-replay-internal-sweep.md`). Step 2 is
done.

### 3. Bring the known twins in, and merge them

Follow the `twin-sweep` skill. Every open family from the bug-hunt
ledgers becomes a `twins` entry, then a merge. A twin stays only where
code cannot be shared, with a parity test.

Done when `go run ./cmd/primitives lint` counts no twin whose reason is
work not yet done.

Status: done. A twins entry that stays apart says `status: apart` and
names its `parity` tests, and lint refuses one that names none; an entry
without `status` is left to merge. On 2026-11-30 lint reported 157 twins
left to merge and 1 kept apart. After the twins stack (seven area groups
and two second passes, each a PR) it reports `0 twins left to merge, 43
kept apart` (one of the 43 came with main):

- 116 entries are gone: merged into one implementation that every site
  calls, with an invariant and a test that fails when a site stops
  calling it, or, for six of them, recorded as not twins with a decision.
- 41 entries moved to `status: apart`, each with a `why` that names why
  the code cannot be shared (Go against `runtime.js`, a memory store
  against a SQL one, a dialect's SQL, a battery that `gofastr unmount`
  keeps from importing `internal/`) and a parity test seen failing on a
  break of every site that runs here. The Postgres and pgvector arms were
  seen failing against local Postgres 16 and the pgvector/pgvector:pg16
  image.
- Three entries needed the owner: the harness's client identity is now a
  per-connection ID plus a principal from the token, the two local
  storage backends merged with Delete of a missing key returning nil, and
  the ZAI model catalog and prices are one table taken from OpenRouter's
  list on 2026-12-01.

#949, merged after the stack, added a 44th entry with no `status`: the
floating element that hides while its trigger is scrolled or clipped out
of view, done in `tooltip.js`, `disclosure.js` and `popover.js`. It is
now `status: apart`, with six parity tests, two per site; each pair fails
when its site stops hiding. Lint reports `0 twins left to merge, 44 kept
apart`.

The merges fixed 24 bugs that one copy had and the other did
not, each with a test that failed before the fix (listed in each PR and
in CHANGELOG). The skill's other exit criteria (retired packages, two
quiet hunt rounds) belong to the hunts, not to this step.

The replay eval after the stack held every number but `form-field-typo`,
which fell from 10 of 10 to 11 of 30 sibling paths over six cells, the
score it had on 2026-11-20; every cell got the notice naming its sites
(`2026-12-01-replay-twins-stack.md`).

From here no twin waits to be merged (hard rule 14):
`TestNoTwinWaitsToBeMerged` fails on an entry with no `status`.

### 4. Cover the rest of the framework

A primitive for each part of `framework/`, `core-ui/` and `core/`, each
with its docs and its `on_change` lines. This is what makes the stop
check useful outside `framework/crud`.

Done when `go run ./cmd/primitives for <path>` finds an owner for every
non-test Go file under those three trees.

Status: done. `TestCoveredPackagesHaveNoUnownedFile` walks
`framework/`, `core/`, `core-ui/`, `battery/`, `cmd/` and `internal/` and
fails on any non-test Go file outside `testdata` that no primitive owns.
It used to read a hand-kept list of package directories, and four
packages were missing from it: `framework/internal/pngtest` and
`framework/internal/wstest` (now `image.pngfixtures` and
`harness.control.ws.fixtures`), and `internal/cappedbuf` and
`internal/reservedkey`, made by the twins stack (now in `kiln.cli.turns`
and `headless`, which already held their rules).

The root `framework` package was covered first, so its sweep had owners
to write to: `app` and its children, `app.processmodule` among them, own
all 87 files.

`framework/headless` (`headless` and five children), `framework/uihost`
(thirteen children; `uihost.go` was split into files by job so each has
one) and `framework/ui` (ten children beside `ui.styling`) are covered
too, ahead of their sweeps.
`framework/contracts` (engine, config, report and four analyzer
families), `framework/entityui` (list, bulk, record), `framework/migrate`
(diff, constraints, sqlite, objects), `framework/embed` (credential,
origin, reach), `framework/entity` (display, states) and
`framework/access` (store) are covered as well.
Every other package directory under `framework/` outside
`framework/experimental` is covered too: 91 primitives over 53
directories, split by job.

A rule that spans primitives keeps one home and lists the other files
it governs under `applies` (settled in step 1: `crud.scope`'s
one-builder rule reaches `eager.go` and `include.go` that way).

### 5. Make copied code a decision, merged by composition

`make dupl` (`tools.dupl`) used to fail only when its count of dupl clone
groups grew, and on 2026-12-01 the count stood one under its baseline, so
one new copy would have passed. It now fails unless the groups dupl finds
at threshold 80 are exactly the ones `scripts/dupl-baseline.txt` lists,
each with a written reason, and the threshold can only go down.

Status: threshold 80 is done. Of its 66 groups, 46 were merged into one
implementation each, as were two more that #1004 and a new shared test
helper brought; 20 stay, each with its reason: phrase catalogs (5),
generated code in the ecommerce test app (5), tests of different
functions or fixtures that share only a shape (7), two packages' entry
points into one shared test suite, the copied site header, and frozen
release eras. On the way, five tests turned out to
pass without reaching the code they guard: four security tests in
`battery/semantic` (every request got a 401 first) and a migrate rollback
test (it counted an unexpected statement as the error it wanted). Each
now reaches its code and was watched failing.

The step-downs to 70, 60 and 50 are dropped
(`tools.dupl/threshold-stays-at-80`). Non-test code at 80 is 0.12%
duplicated lines (10 groups in 502,000 lines), and even at 40 it is
1.85%, under Sonar's default gate of 3% on new code. The bugs this work
found came from one job written twice, not from code that looks alike,
and a copy below 80 averages about a dozen lines: merging copies that
small mostly yields a helper its callers steer or hand their own steps
to, the wrong abstraction merge-by-composition refuses. So the rest of the step is:

- Copies are merged by composition (`tools.dupl/merge-by-composition`):
  a shared function, an embedded type, a narrow interface or a func value
  that reads on its own and does a job of its own. A merge callers would
  steer (a flag, a mode, an options field naming the caller, a branch on
  the caller) or hand their own steps to is refused and the copies stay
  apart.
- The 26 groups in non-test code that appear at 70 and not at 80 were
  reviewed once against that test (2026-12-04). Five were merged, each
  into a shared function, a func value or a narrow interface:
  `win32.Call` (a byte-for-byte copy in the Windows shell),
  `check.dropAllowed` for the two CSP lints, `astx.FieldOf` for three
  analyzers, settlectx's `indexFact`, and `localstoragetest`'s
  `servedSecret`. Thirteen stay: the shared part was already extracted
  (`stream.AdmitSeat`, `traced`, `openPlan`, `reapMatching`, pathflow),
  a merge would leave only wiring that each caller steers or hands its
  own steps to (tracing's driver switches, the rootread and rootwrite
  runners), relay's copy of
  mountpath is held apart by the unmount ban, or the lines are data
  tables. Eight are `gofastr generate client` output in the ecommerce
  test app; changing them means changing the generator for every app.
- Twins dupl cannot see, one job written in different words, are found
  the way step 3 found them, by the bug hunts and the twin-sweep skill.
- A cognitive-complexity gate (`tools.gocognit`, 2026-12-05):
  `scripts/gocognit-baseline.txt` lists every function that scores over
  15 (3800 on 2026-12-05, after this change simplified 44 of the
  3844), test files included, each at its score, and
  `make gocognit` fails on any difference. A new function over
  15 or a listed one that grows fails, a lower score must be written down,
  and a change that edits a listed function must bring it to 15 or below.
  15 is a judgment: in this repo's history (`evals/complexity/`) the odds
  that a change is a fix rise from 6 on with no single knee, and 15 holds
  38% of the fix weight while listing a tenth of the non-test functions.

## Rules for all steps

- Use Opus for the work and for the eval runs.
- After each step, rerun the replay eval and add the numbers to
  `evals/primitives/results/`. A step that makes them worse is not done.
- When a bug hunt finds a miss the harness should have caught, add it:
  a twin, an `on_change` line, or a replayed bug in the eval.
- Report an eval with the `eval-report` skill.

## Not planned

- Generating runtime code from the registry. It generates import tests
  and nothing has asked for more.
- A model that judges whether code follows an invariant. The `judge`
  field and `primitives judge` exist; no eval has shown a rule that only
  a judge could hold.
