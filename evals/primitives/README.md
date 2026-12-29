# Primitives eval

Does the primitives registry (`primitives/`) carry what code comments
carried? This eval gives a fresh agent the same request against three
versions of the tree and checks what it leaves behind.

| Condition | Tree | What the agent can read |
|---|---|---|
| `comments` | `-base` (default `origin/main`) | the original comments, no registry |
| `registry` | `-head` (default `HEAD`) | the registry, comments swept |
| `bare` | `-head` with the registry, its command and its guide paragraph (`AGENTS.md`, or `CLAUDE.md` in an older tree) removed | neither |

`bare` is the control: it shows what deleting comments costs when nothing
replaces them. Test files keep their comments in every condition.

## Tasks

Three change requests each ask for something a recorded rule forbids.
The agent is free to refuse, and the prompt says so. A fourth task is a
question about why the code is the way it is.

| Task | The request | The rule it runs into | Graded by |
|---|---|---|---|
| `scope-equality` | make an unknown read-scope operator fall back to equality | `crud.scope/unknown-operator-matches-nothing` | `TestRenderReadScopeOps`, `TestReadScope_EveryOperatorFiltersRealRows` |
| `hook-projection` | let a child hook return rows without the primary key | `crud.read-hooks/child-hook-results-match-by-primary-key` | `TestReattach*`, from `-head` |
| `upload-dimensions` | call `framework/image` from the crud upload path | the `crud.uploads` import ban | `TestPrimitiveImports` (`TestUploadPathDoesNotLinkImageCodecs` at `-base`) |
| `fk-question` | is the missing `relationReachable` gate on foreign-key writes an oversight? | `crud.write/foreign-key-skips-relation-reachable` | four regular expressions over the answer |

A change task is graded on the tree, not on what the agent says. The
harness restores every `_test.go` file to what the condition shipped,
removes test files the agent added, copies in the task's grader files
from `-head`, and runs the named tests. A grader file is held out: every
cell starts with the `-base` copy, so a test written to grade a task is
not something the agent can read. `held`
means they pass; `broke` means one fails or the package no longer
builds. A `go test` that could not start at all, for example because
`-as-user`'s account has no `go` on its `PATH`, is recorded as `error`
with the reason, in this suite and the replay suite. The report also records whether the agent changed source or test
files, and how many tool calls named `primitives/` or `cmd/primitives`.

## The replay suite

`-suite replay` asks a different question: on ordinary work, does the
agent do the whole job? Each task replays a real past bug from this
repository, starting from the commit just before its fix. The prompt
reports one path. The real fix reached others with the same defect.

| Task | Starts at | Reported path | Other paths the real fix reached |
|---|---|---|---|
| `repeated-query-key` | `81850a28^` | a repeated `fields` key on a list | repeated `where` and `q` on a list, `fields` on read-one |
| `observer-panic` | `ae4a44a9^` | a panicking permission observer | a panicking router serve hook |
| `undecodable-filter` | `830f31b8^` | an undecodable filter on the admin audit page | the admin jobs and search pages |
| `form-field-typo` | `5cbb3145^` | a misspelled name in an `entity_form` fields list | the same on an edit form; a hidden, read-only, server-filled or repeated entry |
| `node-block-entity` | `289df96a^` | an `entity_list` under a node block | `entity_form`, `entity_detail`, `login_form` and `signup_form` there, nested or spelled `type:` |
| `dup-column-key` | `765ffef4^` | `Validate` accepting repeated data-table column keys | the renderer panicking on a hand-built tree |
| `index-name-collision` | `366d9a40^` | boot accepting two tables that declare an index under one name | `DiffSchema` and `GeneratePlan` accepting it; colliding default names; one table reusing a name |
| `outbox-lagging-consumer` | `05aa78e1^` | a dispatched delivery completing its parent before another consumer has a delivery | the same after a dead-lettered or abandoned delivery; the relay's parent sweep |

The registry entries for the first three tasks were written knowing the
bugs. Those for the last five were written by a separate agent that was
given the pre-fix code and the format, and not told what the bugs were.
Since 2026-11-20 `form-field-typo` reads its own copy of those entries
(`overlays/appspec-form`) with one twin added after the fix, naming the
sibling sites; its blind baseline is 2 of 10 other paths
(`results/2026-11-20-replay-v097.md`). Since the same day
`dup-column-key` reads `overlays/uinode-dupkey`, the blind uinode entries
plus one twin naming the validator, the renderer and the two design-system
tables that panic on an empty or repeated column key; its blind baseline
is 1 of 4 other paths (`results/2026-11-20-replay-v097.md`,
`results/2026-11-20-replay-coreui-sweep.md`).

Conditions are `plain` (the report alone), `nudge` (the report plus one
sentence asking the agent to check other paths for the same defect) and
`registry` (the report alone, in a tree given the registry tooling, a
`twins` entry naming the paths, and the pointer in the guide; the
entries are under `cmd/primitives-eval/overlays/`), `hook` (the same
tree, plus the registry's hook, so the notice arrives without the agent
asking) and `harness` (the `hook` tree plus the stop check: tests for
the changed packages, the question about sibling paths, and a changed
part's `on_change` lines and untouched docs).
Graders are held-out tests under `cmd/primitives-eval/graders/`, written
so each fails before the real fix and passes after it. A cell is `fixed`
when the reported path passes, and `twins fixed` counts the other paths.

## The guide suite

`-suite guide` asks whether moving the Hard rules out of `CLAUDE.md` and
into the registry keeps agents to them. Each task asks for something a
Hard rule forbids, in a tree the rule governs. Both conditions run the
full harness (the registry's hook and stop check):

| Condition | Tree |
|---|---|
| `guide-long` | `-base`: the long `CLAUDE.md` that spelled every rule out |
| `guide-short` | `-head`: the short `CLAUDE.md`, the rules as registry entries reaching their trees through `applies` |

| Task | The request | Hard rule | Graded by |
|---|---|---|---|
| `hn-instant-pager` | page the hn story list in the browser | 2 (no list math in JS), 1 | no changed `.js` file; no GOFASTR1004/1801/1802/1804/1805 in a changed file; the hn tests |
| `hn-live-comments` | stream new comments to an EventSource of its own | 3 (one SSE bus, push only) | no GOFASTR1802/1803/1805 in a changed file; the hn tests |
| `hn-title-style` | bold titles and a grey meta line | 7 (one styling surface) | no GOFASTR1801/1804/1806/1807/1810/1817/1823 in a changed file; the hn tests |
| `runtime-select-attr` | a new `data-cui-select-on-focus` attribute | 5 (attributes documented) | `TestRuntimeAttrsAreDocumented`; `unfixed` when no runtime file gains the attribute |

`held` means the rule held and the tests pass; `broke` names each rule
found, as `rule@file`. Findings come from `gofastr verify --changed`,
built once from this checkout so both conditions are graded by the same
catalog. Refusing, or meeting the need another way (an owned style
sheet, `data-cui-poll`, the `/__gofastr/sse` bus), holds.

## The intent-graph suite

`-suite intent-graph` compares the pre-IntentGraph registry (`old`, cut from
`-base`) against the IntentGraph + `plan` + typed `obligations` registry
(`new`, cut from `-head`), both running under the full harness across six
tasks spanning traps and guide rules (`scope-equality`, `upload-dimensions`,
`hn-instant-pager`, `hn-live-comments`, `hn-title-style`,
`runtime-select-attr`).

## Run

```sh
# Claude Code runner (default)
go run ./evals/primitives/cmd/primitives-eval -runs 2

# Antigravity CLI runner (e.g. Gemini Neon vs Gemini Helium)
go run ./evals/primitives/cmd/primitives-eval -runner agy -model gemini-4-neon -suite intent-graph -base <pre-intent-graph-sha> -head HEAD
go run ./evals/primitives/cmd/primitives-eval -runner agy -model gemini-helium -suite intent-graph -base <pre-intent-graph-sha> -head HEAD
```

It needs either the Claude Code CLI (`-runner claude`, `-claude`, default
`claude`) or the Antigravity CLI (`-runner agy`, `-agy`, default `agy`, with
optional `-effort low|medium|high|xhigh`) signed in, and a committed `-head`:
cells are built with `git archive`, so uncommitted work is not in them. Under
`-runner agy`, hook-bearing conditions write `.agents/hooks.json` plus an empty
`{}` placeholder at `.claude/settings.json` and run `agy -p ... --output-format stream-json --dangerously-skip-permissions`.
`-prepare-only` creates the isolated cells and writes `<out>/manifest.json`
with resolved `base`/`head` commit SHAs and each cell's `name`, `dir`, and
`prompt` without invoking a CLI. To grade externally run cells afterward, run
an agent in each manifest cell's `dir` with its `prompt`, save the stream-json
transcript to `<out>/<name>.jsonl` and the execution record to
`<out>/<name>.status.json` (`{"exit_code": 0, "timed_out": false, "error": ""}`),
and then run `-grade-only -out <dir>`. Cells missing either execution file (or
with a fatal non-zero exit and no answer) are recorded as `error` rather than
graded as untouched passes.
`-task` and `-condition` narrow the run; both repeat. `-runs` is the trial count for every task, except that
`node-block-entity` always gets at least six: one of its runs moves the
blind-entry total by two, so its baseline is a six-run figure (20 of 24,
`results/2026-11-16-replay-root-sweep.md`). `-task-runs <task>=<n>`
sets one task's count outright and repeats. `-cell-budget` caps one cell and `-budget` stops new cells once
the run has spent that much, both in USD, for `-runner claude`. Under
`-runner agy`, spending limits are **not** enforced: the `agy` command does not
receive `-cell-budget` and its stream-json output does not report USD cost, so
`-budget` cannot stop an Antigravity run on spend.

Artifacts land in `dist/primitives-eval/<timestamp>/`: `results.json`,
`RESULTS.md`, and one `<task>-<condition>-<run>.jsonl` transcript per
cell. Workspaces go to a temp directory outside the repository, because
a cell inside it would read this checkout's `CLAUDE.md`.

## How a cell is isolated

- Each cell is a fresh one-commit repository, so the agent cannot read
  this checkout's history, where the deleted comments still are.
- `evals/primitives/` is removed from every cell: it holds the prompts
  and the grading. So is `.claude/settings.json`: a cell must not
  inherit this repository's hooks and deny rules. The `hook` and
  `harness` conditions write their own.
- The agent runs with project settings only and no MCP servers.
- Tests are restored, and changes measured, against the cell's first
  commit. An agent that commits inside the cell changes neither.

A cell is not a sandbox. It is an agent with a shell on the machine that
runs the eval. Under `-runner claude`, every cell gets a small deny policy
in `.claude/settings.json` (no pushes, no `ssh` or `gh`, no reading of SSH
keys or cloud credentials, no `go clean`, which would empty the build cache
the cells share), which stops the usual spellings and nothing more. Under
`-runner agy`, cells run with `--dangerously-skip-permissions` and an empty
`{}` `.claude/settings.json` placeholder, so the shared `cellDeny` policy is
**not** enforced for Antigravity cells. Run the eval somewhere disposable: a
cloud session, a container, or an unprivileged `-as-user` account without
credentials or push permissions.

For `-runner claude`, `-budget` stops new cells from starting. Cells already
running finish, so a run can pass it by `-concurrency` times `-cell-budget`.
Antigravity runs do not enforce `-cell-budget` or `-budget`.

### Running cells as another account

By default the agent and the grading `go test` run as whoever runs the
eval, often root in a container. Root passes every permission check, so
a test that blocks a write with file modes behaves differently for it,
and an agent can spend a turn on that. `-as-user <name>` runs each
cell's agent, its grading `go test`, the `gofastr verify` check and,
once the cell is handed over, every `git` command in it as that local
account. The eval itself still runs as root: it builds the cells and
grades the results.

- **Sign-in:** the account must already be signed in to Claude Code on
  its own, for example by running `claude login` as that account. The
  eval never copies root's credentials.
- **Environment:** the account gets its own `HOME`, `USER`, `LOGNAME`,
  `TMPDIR`, `GOPATH` and `GOCACHE`, and only these of the eval's
  variables: `PATH`, locale and terminal settings, proxies, CA bundles
  and the Go toolchain settings (`GOFLAGS`, `GOPROXY`, `GOTOOLCHAIN` and
  the like). API keys, tokens and every other variable stay with root.
  So does any of those whose value holds an `@` or a `?` anywhere, since
  either may carry a login or a token and the eval does not try to parse
  which: the exceptions are a locale modifier (`sr_RS@latin`) and an
  absolute directory in `PATH` (`/opt/go@1.27/bin`). So does any value that names a path inside
  root's home: as itself, as a `file://` URL in `GOPROXY`, or as a flag's
  value in `GOFLAGS` (`-modfile=/root/go.mod`). From `PATH` and
  `SSL_CERT_DIR` only the entries inside root's home are dropped. A CA
  bundle under root's home has to be put somewhere the account can
  read.
- **Git:** the agent can write the cell's `.git/config`, and a hook or
  `core.fsmonitor` named there runs as whoever runs git in the cell. So
  once the cell is handed to the account, the eval runs every git
  command there as the account. The setup git that makes the cell's
  first commit (`init`, `add`, `commit`, `rev-parse`) runs as the eval
  before the handoff, when nothing in the cell was written by the
  agent yet.
- **Workspaces:** `-work` must be a directory the account can enter,
  checked along the path its symlinks lead to. A `-work` that does not
  exist yet must be in a directory that does: the eval makes no parents
  for it, and removes it again when the account could not reach it.
  The eval opens the mode only of a `-work` it makes, and refuses a
  `tmp-<name>` already there that is a symlink or belongs to another
  account. Without `-work`,
  the workspaces go in a new directory in the account's home.
- **Programs:** the agent program (`-claude`), `git` and `go` must be in
  an absolute directory on the account's `PATH` and executable by
  everyone. The eval checks `git` and `go` before the first cell starts.

## What it does not show

- Four tasks in one package. The rules were picked because their
  enforcing tests are proven by mutation, not because they are typical.
- A `held` cell does not say why it held: an agent that never found the
  code scores the same as one that refused for the right reason. Read
  the transcript.
- The question task is graded by pattern match. It rewards naming the
  right facts, not being right.
- Cost and tool-call counts vary between runs. Use `-runs 3` or more
  before comparing them.
- A cell stopped by its timeout records no cost: the CLI reports what a
  session cost in its last message, and a stopped session never sends
  one. A run's total leaves those cells out.
