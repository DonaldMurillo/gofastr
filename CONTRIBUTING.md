# Contributing to GoFastr

Issues and PRs are welcome, but expect strong opinions about scope: the goal
is a framework an AI agent can drive end-to-end, not a kitchen-sink CMS. If
you're unsure whether a change fits, open an issue first.

Want to validate GoFastr in a real non-author application? Use the
[external pilot checklist](docs/pilot-program.md) so the result produces
comparable evidence for the v1 adoption gate.

Security bugs: see [SECURITY.md](SECURITY.md). Do not open a public issue.

## Prerequisites (the honest list)

- **Go 1.27.5+** (the `go.mod` floor; Go 1.27.0 to 1.27.2 carry GO-2026-6809, 1.27.3 carries GO-2026-6859, and 1.27.4 carries GO-2026-7037, GO-2026-7038, GO-2026-7039, GO-2026-7049, GO-2026-7051, and GO-2026-7052).
- **Docker**: the Postgres suites need a server. `make postgres-up` starts
  the `postgres` service from `docker-compose.yml` (pgvector/pgvector:pg16,
  which also covers `battery/semantic`), and `make test-pg` starts it and runs
  against it. Without one, the Postgres halves of the dual-dialect subtests
  skip; SQLite still runs. (Alternative: point `TEST_POSTGRES_DSN` at any
  Postgres and use `make test-pg-env`, no Docker needed.)
- **Chrome/Chromium**: the chromedp end-to-end suites (`examples/site`,
  `core-ui/runtime`, `kiln/integration`) drive a real browser.

## Building

```sh
make build       # → dist/gofastr, dist/kiln
make build-all   # also builds site and meridian into dist/examples/
```

`dist/` is the **only** sanctioned build output location and is gitignored.
The dev loop (`./scripts/dev-watch.sh`, port `:8082`) writes binaries to
`/tmp` because the watched tree must stay clean.

**Never commit binaries.** Audit before every commit:

```sh
find . -maxdepth 3 -type f -size +500k ! -path "./.git/*" ! -path "./dist/*" ! -name "*.go" ! -name "*.md"
```

Anything that prints is a stray binary: move it to `dist/` or delete it.

## Testing

The full gate (build + vet + test, cache bypassed, generous timeout):

```sh
./scripts/test-all.sh                  # full run
RACE=1 ./scripts/test-all.sh           # with race detector (~2x slower)
SHORT=1 ./scripts/test-all.sh          # -short, skips the slow suites
./scripts/test-all.sh ./core-ui/...    # scope to a subtree
```

Quick iteration: `go test ./path/to/pkg/` on the packages you touched, plus
`make test` (`-short`, the packages your change affects) for a fast sweep.

`scripts/coverage-floors.sh` fails closed when a successful test run emits
no coverage percentage (for example, `[no test files]`). It names the
package and continues checking subsequent floors, then exits nonzero.

`make test` and CI run through `cmd/affected`, which
records the axe and semantic-coverage manifests in a per-checkout
directory under your user cache instead of the module's `.gofastr/`. A
manifest the sweep rewrote inside the module was a test input that moved
on every run, so Go's test cache could never replay the tests that read
it.
To run a strict `gofastr dev` against what the sweep recorded, export it
in that shell first; `make clean` removes it:

```sh
export GOFASTR_AXE_COVERAGE_DIR="$(go run ./cmd/affected -coverage-dir)"
```

`cmd/affected` selects a package when a changed file is in it or in
something it imports. A test that reads files no import reaches, such as
a gate that walks every `_test.go` in the repo, names them in its test
file so a change there still selects it:

```go
//gofastr:test-reads *_test.go
//gofastr:test-reads framework/ui/ /README.md docs/**/*.md importers:github.com/DonaldMurillo/gofastr/core-ui/registry
```

A file a package embeds counts as part of that package even when it sits
inside a nested package, so editing an app spec template under
`cmd/gofastr/packages/` selects the generator and every gate that runs
it. To find tests that read undeclared files, run
`scripts/test-reads-audit.sh` (optionally with package patterns). It
runs the tests with Go's test log on, which records every file a test
binary opens itself, and fails for each recorded file whose change would
not select the package that read it. CI runs it every Monday. It cannot
see reads by a subprocess (`go build`, `go run`, `git`), tests behind a
build tag such as the `red` probes, or a test that depends on which
files a directory holds rather than on their contents; those still need
a directive written by hand.

Selection is per package, so a test belongs in the package whose code it
covers. `cmd/gofastr` is a dispatcher: each subcommand is its own
package under `cmd/gofastr/internal/` (`devcmd`, `generatecmd`, …), the
app generator is `cmd/gofastr/internal/appgen`, and helpers shared by their tests
live in `cmd/gofastr/internal/clitest`. A change to one subcommand then selects that
package and what imports it, not the whole CLI suite. `cmd/gofastr`
itself keeps only the tests that cross subcommands, such as the
end-to-end runs of the built binary.

A test that checks generated code by compiling it builds most of the
framework into a new binary. A pull request runs one such app build:
`TestUnionApp` in `cmd/gofastr/internal/appgen`, whose app spec
(`cmd/gofastr/internal/appgen/testdata/union/gofastr.yml`) uses every generator
feature that fits in one app. The other generated-app tests call
`clitest.VariantBuild` and skip unless one of these holds:

- `GOFASTR_TEST_ALL=1` is set. CI sets it on every run that is not a
  pull request (pushes to main, the merge queue, the scheduled runs),
  and `./scripts/test-all.sh` exports it.
- The change touches one of the inputs the test names. `cmd/affected`
  hands the wrapped command its change set in `GOFASTR_AFFECTED_FILES`,
  one path per line, so a pull request that edits
  `internal/testapps/lms/gofastr.yml` still builds and boots the lms app.

When you add a generator feature, add it to the union app spec and let
`TestUnionApp` compile it. If the feature's own test only needs to know
that the emitted code compiles, it checks the emitted source in process
and leaves the build to the union app.

Tests in one package that need the same generated app share it. Call
`clitest.SharedTree(t, key, prepare)`: the first caller runs `prepare`
(generate, `go build`, and so on) into a directory under the package's
temp root, and every later caller gets that directory, or the same error.
The package's `TestMain` must call `clitest.Main`. A shared tree is never
changed after `prepare`: a test that edits files works on
`clitest.CopyTree(t, dir)`, and a boot keeps its database in its own
`t.TempDir()` (set `DATABASE_URL`). Each test still calls
`clitest.VariantBuild` with its own inputs before it asks for the tree.

To run one variant locally:

```sh
GOFASTR_TEST_ALL=1 go test -run TestExampleAppSpecsBoot/lms ./cmd/gofastr/
```

Windows CI runs one build with `CGO_ENABLED=0`.

### Known isolation rules

Some suites are reliable alone but flake when sharing a `go test` run:

- `examples/site` chromedp e2e and the axe accessibility gate
  (`TestAxe_AllPagesAreClean`) must run **isolated**, e.g.
  `go test ./examples/site/ -run TestAxe_AllPagesAreClean`.
- `core-ui/runtime` and `core-ui/widget` flake under parallel load. Rerun
  them isolated before concluding you broke something.

`test-all.sh` caps package parallelism at 2 for the same reason (ephemeral
port exhaustion); override with `TEST_PARALLELISM=N` at your own risk.

For a fix: write the failing test first, confirm it fails for the right
reason, then fix. Keep test names short and concrete.

## Before sending a PR

```sh
make hooks            # activates .githooks (commit-msg, pre-commit, pre-push)
gofmt -l .            # must print nothing
go vet ./...
```

Run the binary audit above, and `./scripts/test-all.sh` if your change is
more than a local tweak.

The hooks are short on purpose. Pre-commit builds, checks formatting, the
complexity gate and the primitives registry, and refuses a secret or a
credentials file. Commit-msg checks the message, and pre-push refuses a
link to a Claude Code session. They run no tests, so run `make test` and
`make analyze` for what you changed. CI runs the tests, vet, the
analyzers, the contracts, the coverage floors and the vulnerability scan
on every pull request, and a failure there blocks the merge.

To have a model review the staged change before you commit, run
`python3 .claude/skills/review-gate/review3.py --staged`: three
independent reviews, which block only when all three request
changes. The reviewer is the Codex CLI (`codex` on `PATH`, or `CODEX_BIN`);
without Codex it is the Claude Code CLI on Haiku (`claude` on `PATH`, or
`CLAUDE_BIN`). `.claude/skills/review-gate/SKILL.md` covers the rest.

The hooks and CI refuse a link to a Claude Code session in a commit message
or a PR description: this repository is public. If a hook stops you, reword
the commit. Turn the links off for your own sessions elsewhere with
`"attribution": {"sessionUrl": false}` in `~/.claude/settings.json`.

## Commit style

Conventional-ish, matching the existing log and `CHANGELOG.md`
(Keep a Changelog): `feat(scope): …`, `fix: …`, `docs: …`, `chore: …`, with
`!` for breaking changes (e.g. `feat(cli)!: …`). One theme per commit, no
mega-commits.

## Where to start reading

- `AGENTS.md`: repo working agreements (humans benefit too).
- `primitives/` (`go run ./cmd/primitives about <work>`, `for <path>`):
  architecture north stars, invariants, and design decisions.
- `framework/docs/content/runtime-contract.md`: SSR/hydration/island/SSE model
  and the `data-cui-*` / `DOC_MANIFEST` reference.
- `framework/docs/content/*.md`: the user-facing docs, embedded into the
  `gofastr` binary; docs ship in the same commit as the code they describe.
