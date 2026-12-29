#!/bin/bash
# Enforce coverage floors for the audited packages so their coverage
# can't drift silently. This script is the single source of truth for
# the floors.
#
# Methodology: own-package coverage (`go test -coverprofile ./<pkg>/`),
# the cheapest reproducible measurement. No -count=1: coverage runs are
# served from Go's content-addressed test cache when a package's sources
# and deps are unchanged, same inputs, same percentage, so repeat runs
# (locally and in CI, which persists GOCACHE per-SHA) skip re-execution. A
# floor may gate a
# whole package OR a file-filtered *bucket* within one. See below. The
# audited packages sit below a literal 100% by design: defensive
# fail-closed guards that are unreachable today are kept (not rewritten to
# chase the number), and CLI serve-loops / interactive entry points + a few
# OS-IO fault branches are accepted as untestable without real listeners or
# stdin.
#
# Per-bucket floors: a package that hosts two subsystems with genuinely
# different testability can gate each separately instead of blending them
# into one diluted number that hides a regression in either. `framework`
# does this: the App spine (app/module/plugin/battery/...) is held to a
# strict floor, while the process-isolated-module subsystem
# (processmodule_*.go, #37), 87% of the package by volume, and dominated by
# subprocess spawn/kill, OS-specific sandbox backends, and Postgres-only DDL
# that no portable test env can exercise, is held to a floor matching its
# nature (the same way framework/migrate is floored at 73.5 and
# framework/entity at 86.5). Both buckets are computed from ONE profile.
#
# Each floor is set ~2 points below the value measured when the bucket was
# last (re)baselined. The slack absorbs ordinary churn (a refactor that adds
# a handful of uncovered defensive lines shouldn't block CI) while still
# catching real regressions, a deleted test file or a newly untested
# feature moves coverage far more than 2 points. If you intentionally change
# a bucket's coverage profile, re-measure and update the floor here in the
# same commit.
#
# 2026-10-10: Go 1.27.2 counts statements differently from 1.27.0. The same
# main-branch code measured lower under it (core/openapi 87.4 -> 85.4,
# core/upload 80.6 -> 77.6, kiln/acp 80.2 -> 78.7), so eight floors were
# re-baselined from CI's 1.27.2 run at measured - 1.5: core/openapi,
# core/upload, examples/backoffice (since deleted), framework (nomatch processmodule),
# framework/axecov, harness/provider/internal/openai, harness/session and
# kiln/acp. framework/sdk followed (90.4 -> 86.8 on the same code). No
# test was removed.
# 2026-08-21: ./framework/experimental/harness/client/tui re-baselined
# 78.5 -> 68.9 after Go 1.27's `go fix` minmax analyzer collapsed if/else
# clamping into min()/max() calls. The collapsed statements were COVERED, so
# the ratio falls while the denominator shrinks. No test was lost: the package
# has the same 67 test functions before and after, and measures 70.9%.
# 2026-08-21: ./framework's match:/processmodule bucket re-baselined
# 84.0 → 80.3 after the #208 race-gate split moved the supervisor and
# gate e2e suites to framework/processmoduletest (a test-only package
# with no statements of its own, so no floor entry for it here).
#
# 2026-08-16 extension sweep: every remaining package the blocking CI job
# runs (i.e. not the chromedp-isolated packages ci.yml's Test step excludes,
# not cmd/gofastr per below) was measured with `go test -cover`; every one
# at ≥70% got a floor at measured − 1.5. Packages below 70% were left
# unfloored deliberately: a floor under weak coverage pins the weakness
# instead of catching drift.
# 2026-10-03: the helper packages PR #415's dedupe created were measured
# with `go test -cover`: framework/internal/exif,
# internal/analyzers/internal/astx, internal/chromedptest, and
# framework/experimental/harness/provider/providertest have no test
# files of their own (0.0%; their behaviour is exercised through the
# packages that import them). All below 70%, left unfloored
# deliberately: a floor under weak coverage pins the weakness instead of
# catching drift. core/textsafe measured 23.3% that day (only
# recovered_test.go); 2026-10-04 gave every helper its own tests, the
# package measures 98.6, and it is floored below. The no-test-file four
# cannot be floored in the COVERPROFILE form CI uses: they
# contribute no statements to the Test step's merged profile, and an
# affected floor with no statements in the profile fails the gate closed.
#
# Exclusions:
#   cmd/gofastr and its internal/ packages (claimed 84% full-suite when
#   it was one package) are NOT gated here: the suite is dominated by
#   slow, environment-sensitive e2e tests (subprocess hot-reload servers,
#   chromedp, an installed `gofastr` binary on PATH, generated-app
#   builds) that the CI test/browser-e2e jobs already run, re-running them
#   for a floor check would double the longest part of the blocking job
#   and import their flake surface into this gate.
#
# Usage:
#   ./scripts/coverage-floors.sh                          # runs each floored package itself
#   COVERPROFILE=cover.out ./scripts/coverage-floors.sh   # reads one merged profile instead
#
# The second form is CI's: the blocking job's Test step already runs every
# affected package with -coverprofile, so measuring the floors from that one
# file removes a second run of the same suites (four to five minutes of the
# job). Whole-package and bucket percentages are the same arithmetic in both
# forms (covered statements over total), which is what `go test -cover`
# prints.

set -euo pipefail

cd "$(dirname "$0")/.."

# pkg<space>floor[<space>filter].
#   filter absent           → whole-package coverage.
#   filter "match:REGEX"    → only statements in files whose path matches REGEX.
#   filter "nomatch:REGEX"  → only statements in files whose path does NOT match.
# Buckets sharing a pkg reuse a single cached coverprofile (the suite runs once).
FLOORS="
./battery/admin/ 90.0
./battery/auth/ 77.5
./battery/cache/ 80.1
./battery/consent/ 94.0
./battery/localfirst/ 84.5
./battery/log/ 78.1
./battery/notify/ 81.7
./battery/print/ 87.6
./battery/queue/ 78.9
./battery/setup/ 81.2
./battery/storage/ 79.8
./battery/webhook/ 82.9
./cmd/check-embed/embedcheck/ 78.0
./cmd/mutate/ 28.8
./cmd/mutate/guardmut/ 96.3
./cmd/repolint/ 76.7
./codegen/ 77.4
./core-ui/app/ 87.1
./core-ui/check/ 84.6
./core-ui/component/ 88.2
./core-ui/compute/ 95.2
./core-ui/di/ 95.6
./core-ui/html/ 90.6
./core-ui/interactive/ 93.5
./core-ui/island/ 85.4
./core-ui/node/ 91.0
./core-ui/registry/ 84.8
./core-ui/runtime/minify/ 85.5
./core-ui/seo/ 92.3
./core-ui/store/ 79.3
./core-ui/style/ 82.8
./core-ui/uinodev1/ 80.8
./core-ui/urlsafe/ 94.1
./core-ui/widget/preset/ 93.5
./core-ui/widget/theme/ 98.5
./core/cache/ 93.0
./core/config/ 82.0
./core/datexport/ 98.0
./core/dotenv/ 93.3
./core/fanout/ 93.8
./core/featureflag/ 78.6
./core/fuzzy/ 98.5
./core/handler/ 85.9
./core/i18n/ 86.3
./core/markdown/ 90.8
./core/acp/ 85.0
./core/mcp/ 82.1
./core/middleware/ 80.7
./core/migrate/ 98.0
./core/moduleproto/ 81.2
./core/netguard/ 94.2
./core/openapi/ 83.9
./core/query/ 94.3
./core/render/ 92.8
./core/router/ 90.7
./core/schema/ 97.0
./core/static/ 80.1
./core/stream/ 89.5
./core/textsafe/ 97.0
./core/upload/ 76.4
./core/yaml/ 84.1
./framework/ 80.3 match:/processmodule
./framework/ 93.8 nomatch:/processmodule
./framework/access/ 80.5
./framework/agentsinv/ 98.5
./framework/axecov/ 80.7
./framework/contracts/ 72.0
./framework/contracts/analyzers/ 70.5
./framework/cron/ 84.0
./framework/crud/ 86.0
./framework/dev/ 81.3
./framework/docs/ 81.8
./framework/dsl/ 72.7
./framework/embed/ 87.0
./framework/entity/ 86.5
./framework/event/ 80.5
./framework/experimental/canvas/ 97.5
./framework/experimental/canvas/board/ 96.0
./framework/experimental/canvas/canvaspng/ 95.5
./framework/experimental/harness/ 79.5
./framework/experimental/harness/client/tui/ 68.9
./framework/experimental/harness/context/ 78.2
./framework/experimental/harness/control/auth/ 72.3
./framework/experimental/harness/engine/ 75.9
./framework/experimental/harness/hook/ 75.0
./framework/experimental/harness/internal/ulid/ 83.5
./framework/experimental/harness/logging/ 82.5
./framework/experimental/harness/memory/ 86.7
./framework/experimental/harness/profile/ 75.3
./framework/experimental/harness/provider/ 79.7
./framework/experimental/harness/provider/credstore/ 77.5
./framework/experimental/harness/provider/helper/ 90.8
./framework/experimental/harness/provider/internal/openai/ 71.2
./framework/experimental/harness/secrets/ 84.5
./framework/experimental/harness/session/ 73.5
./framework/experimental/harness/session/sqlite/ 74.6
./framework/experimental/harness/skill/ 78.3
./framework/experimental/harness/skill/skillmd/ 75.6
./framework/experimental/harness/slash/ 88.9
./framework/experimental/harness/tool/ 73.5
./framework/experimental/harness/tool/builtins/ 76.2
./framework/experimental/harness/tool/permission/ 79.3
./framework/experimental/harness/tracing/ 84.2
./framework/factory/ 81.0
./framework/file/ 73.7
./framework/filter/ 88.9
./framework/hook/ 82.2
./framework/i18nui/ 90.5
./framework/image/ 81.8
./framework/image/internal/vp8l/ 89.5
./framework/imagefield/ 83.9
./framework/isolation/ 74.6
./framework/lifecycle/ 79.9
./framework/migrate/ 73.5
./framework/openapi/ 93.4
./framework/outbox/ 76.2
./framework/owner/ 92.9
./framework/pagination/ 68.7
./framework/pluginhost/ 94.0
./framework/ratelimit/ 91.0
./framework/routegroup/ 85.4
./framework/sdk/ 85.3
./framework/sdkdocs/ 77.1
./framework/semcov/ 87.0
./framework/tenant/ 85.5
./framework/ui/ 84.0
./framework/ui/theme/ 90.7
./framework/uihost/ 85.5
./framework/uihost/internal/sessiontoken/ 93.7
./framework/uihost/uinoderender/ 87.7
./internal/fileperm/ 98.5
./kiln/acp/ 77.2
./kiln/agent/mcp/ 73.5
./kiln/effect/ 75.1
./kiln/expr/ 71.7
./sqlite/stdlib/ 81.8
./stability/ 91.4
"

profdir=$(mktemp -d)
trap 'rm -rf "$profdir"' EXIT

# Affected packages only: a floor can move only when the package or
# something it imports changed, so unaffected rows are skipped. cmd/affected
# computes the closure against origin/main; GOFASTR_TEST_ALL=1 checks every
# floor, and so does an edit to this file: cmd/affected lists the floor
# table as a widen-to-everything trigger, so a changed floor is checked. A row whose package is not in the set prints nothing, the summary
# line below says how many were skipped.
#
# COVERPROFILE=<file>: measure every floor from one merged profile that an
# earlier `go test -coverprofile=<file> <packages>` wrote (CI's Test step
# runs every affected package that way) instead of re-running the suites
# here. The affected set still decides which floors are checked (the same
# cmd/affected walk the Test step scoped by); an affected floor with no
# statements in the file FAILS rather than skips. The profile is evidence
# the package was tested, and a floored package the sweep did not reach
# (excluded, or a run that never wrote it) is a floor nobody checked.
# Under GOFASTR_TEST_ALL=1 every floor is affected, so every one must be
# present.
affected=""
if [ -n "${COVERPROFILE:-}" ]; then
  if [ ! -e "$COVERPROFILE" ]; then
    # The Test step writes no profile when its affected set is empty (a
    # change that only touches packages its sweep excludes). Read that as
    # an empty profile: an affected floor still fails closed below with
    # "no statements", and a run with no affected floor passes.
    echo "note  COVERPROFILE=$COVERPROFILE does not exist (no package tested); reading it as empty"
    COVERPROFILE="$profdir/empty-cover.out"
    : > "$COVERPROFILE"
  elif [ ! -r "$COVERPROFILE" ]; then
    echo "FAIL  COVERPROFILE=$COVERPROFILE is not readable"; exit 2
  fi
  module_path=$(go list -m)
fi
if [ "${GOFASTR_TEST_ALL:-}" != "1" ]; then
  # CI computes the same scope alongside the test shards, so the final
  # runner can check the merged profile without restoring the build cache.
  if [ "${1:-}" = --affected-file ]; then
    affected=$(cat "${2:?missing affected file}")
  else
    affected=$(go run ./cmd/affected -format dir)
  fi
  # Match whole lines in Bash instead of starting grep for every floor.
  affected=$'\n'"$affected"$'\n'
fi
skipped=0
is_affected() {
  [ "${GOFASTR_TEST_ALL:-}" = "1" ] && return 0
  [[ "$affected" == *$'\n'"${1%/}"$'\n'* ]]
}

# slice_profile PKG → path to PKG's slice of $COVERPROFILE: the mode header
# plus every row whose file sits DIRECTLY in the package directory (a
# subpackage's rows carry another path segment and belong to its own row).
# Returns 1 when the package has no rows.
slice_profile() {
  local pkg="$1" key prof rel prefix
  key=$(echo "$pkg" | tr -c 'A-Za-z0-9' '_')
  prof="$profdir/$key.out"
  if [ ! -f "$prof" ]; then
    rel="${pkg#./}"; rel="${rel%/}"
    prefix="$module_path/$rel/"
    awk -v pre="$prefix" '
      NR==1 { print; next }
      index($0, pre)==1 {
        rest = substr($0, length(pre)+1)
        sub(/:.*/, "", rest)
        if (rest !~ /\//) print
      }
    ' "$COVERPROFILE" > "$prof"
  fi
  [ "$(wc -l < "$prof")" -gt 1 ] || return 1
  echo "$prof"
}

# profile_for PKG → path to a cached coverprofile for PKG (runs the suite
# once per package, reused across that package's buckets).
profile_for() {
  local pkg="$1"
  local key
  key=$(echo "$pkg" | tr -c 'A-Za-z0-9' '_')
  local prof="$profdir/$key.out"
  if [ ! -f "$prof" ]; then
    if ! go test -coverprofile="$prof" "$pkg" >"$profdir/$key.log" 2>&1; then
      # stderr, not stdout. This function is called as $(profile_for ...), so
      # anything on stdout is captured into the caller's variable instead of
      # reaching the log, which is how a filtered package could fail a
      # BLOCKING gate while printing nothing but "tests failed (no coverage
      # measurement)". The failing test name was simply swallowed.
      cat "$profdir/$key.log" >&2
      # Go writes a partial coverprofile even when the run fails. Leaving it
      # behind let the package's SECOND bucket skip the re-run, read the
      # partial data, and report a comfortable "ok NN%" for a suite that had
      # just failed. Remove it so every bucket of a failed package reports the
      # failure.
      rm -f "$prof"
      return 1
    fi
  fi
  echo "$prof"
}

# bucket_cov PROFILE FILTER → coverage percentage of the filtered statements.
# Each profile line after the mode header is:
#   <file>:<sL>.<sC>,<eL>.<eC> <numStmts> <count>
# Bucket coverage = covered statements / total statements, matching what
# `go test -cover` reports for the whole file set.
bucket_cov() {
  local prof="$1" filter="$2"
  awk -v filter="$filter" '
    NR==1 { next }                       # skip "mode:" header
    {
      n = split($0, a, " ")
      stmts = a[n-1]; cnt = a[n]
      keep = 1
      if (filter ~ /^match:/)   { re = substr(filter,7);  keep = ($0 ~ re) }
      if (filter ~ /^nomatch:/) { re = substr(filter,9);  keep = ($0 !~ re) }
      if (keep) { tot += stmts; if (cnt+0 > 0) cov += stmts }
    }
    END { if (tot > 0) printf "%.1f", 100*cov/tot; else print "NA" }
  ' "$prof"
}

fail=0
while read -r pkg floor filter; do
  [ -z "$pkg" ] && continue
  if ! is_affected "$pkg"; then
    skipped=$((skipped + 1))
    continue
  fi
  label="$pkg"
  [ -n "$filter" ] && label="$pkg [$filter]"

  if [ -n "${COVERPROFILE:-}" ]; then
    # One merged profile from the Test step; no second run of the suite.
    if ! prof=$(slice_profile "$pkg"); then
      echo "FAIL  $label — affected, but no statements in COVERPROFILE (was the package tested, or excluded from the sweep?)"; fail=1
      continue
    fi
    cov=$(bucket_cov "$prof" "$filter")
  elif [ -z "$filter" ]; then
    # Whole-package fast path.
    if ! out=$(go test -cover "$pkg" 2>&1); then
      echo "$out"; echo "FAIL  $label — tests failed (no coverage measurement)"; fail=1; continue
    fi
    cov=$(echo "$out" | grep -Eo 'coverage: [0-9.]+%' | tail -1 | grep -Eo '[0-9.]+') || true
  else
    # File-filtered bucket: compute from a cached coverprofile.
    if ! prof=$(profile_for "$pkg"); then
      echo "FAIL  $label — tests failed (no coverage measurement)"; fail=1; continue
    fi
    cov=$(bucket_cov "$prof" "$filter")
  fi

  if [ -z "$cov" ] || [ "$cov" = "NA" ]; then
    echo "FAIL  $label — could not compute a coverage percentage"; fail=1; continue
  fi
  if awk -v c="$cov" -v f="$floor" 'BEGIN { exit !(c + 0 < f + 0) }'; then
    echo "FAIL  $label — coverage ${cov}% is below floor ${floor}%"; fail=1
  else
    echo "ok    $label — ${cov}% (floor ${floor}%)"
  fi
done <<EOF
$FLOORS
EOF

if [ "$fail" -ne 0 ]; then
  echo
  echo "Coverage floor violated. Either restore the lost tests or, if the"
  echo "drop is intentional, re-measure and update the floor here."
  exit 1
fi
if [ "$skipped" -gt 0 ]; then
  echo "All affected coverage floors hold ($skipped unaffected floor(s) skipped; GOFASTR_TEST_ALL=1 checks every floor)."
else
  echo "All coverage floors hold."
fi
