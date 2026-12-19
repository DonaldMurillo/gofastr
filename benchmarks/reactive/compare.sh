#!/usr/bin/env bash
# Before/after comparison for the reactive benchmark.
#
# Runs the baseline delivery on the framework as it was before the live
# data work (BEFORE, e89d80d8e), then the native delivery on this
# checkout, back to back, with one load generator and the same flags.
# Each run writes _results/<label>/; COMPARE.md puts them side by side.
#
# The benchmark itself landed after BEFORE, so the "before" SUT is built
# from a worktree of BEFORE with benchmarks/reactive checked out from
# BENCH_AT, the benchmark's first commit. BENCH_AT changes nothing outside
# benchmarks/, and the script refuses to run if that stops being true.
# Both runs use this checkout's reactive-load, so they are counted by the
# same matcher.
#
# Usage: benchmarks/reactive/compare.sh [extra reactive-load flags]
#   WORK=D:/scratch  where the worktree, binaries and databases go
#   STEADY=30s       measured window per scenario
#   SCENARIOS=all    comma-separated scenario names
#   OUT=...          results root (default benchmarks/reactive/_results)
set -euo pipefail

BEFORE=${BEFORE:-e89d80d8e}
BENCH_AT=${BENCH_AT:-04ac051d45}
STEADY=${STEADY:-30s}
SCENARIOS=${SCENARIOS:-all}
LABEL_BEFORE=${LABEL_BEFORE:-baseline-before}
LABEL_AFTER=${LABEL_AFTER:-native}

root=$(git rev-parse --show-toplevel)
OUT=${OUT:-$root/benchmarks/reactive/_results}
WORK=${WORK:-$(mktemp -d)}
exe=$(go env GOEXE)
mkdir -p "$WORK" "$OUT"

if ! git -C "$root" diff --quiet "$BEFORE" "$BENCH_AT" -- . ':!benchmarks'; then
	echo "compare.sh: $BENCH_AT differs from $BEFORE outside benchmarks/; pick a BENCH_AT that only adds the benchmark" >&2
	exit 1
fi

before_tree="$WORK/before"
cleanup() { git -C "$root" worktree remove --force "$before_tree" 2>/dev/null || true; }
trap cleanup EXIT
cleanup
git -C "$root" worktree add --detach "$before_tree" "$BEFORE" >/dev/null
git -C "$before_tree" checkout "$BENCH_AT" -- benchmarks/reactive

echo "compare.sh: building the before SUT ($BEFORE, benchmark at $BENCH_AT)" >&2
(cd "$before_tree" && go build -o "$WORK/sut-before$exe" ./benchmarks/reactive/cmd/reactive-sut)
echo "compare.sh: building the after SUT and the load generator from $root" >&2
(cd "$root" && go build -o "$WORK/sut-after$exe" ./benchmarks/reactive/cmd/reactive-sut &&
	go build -o "$WORK/reactive-load$exe" ./benchmarks/reactive/cmd/reactive-load &&
	go build -o "$WORK/reactive-compare$exe" ./benchmarks/reactive/cmd/reactive-compare)

after_src=$(git -C "$root" rev-parse HEAD)
if [ -n "$(git -C "$root" status --porcelain)" ]; then
	after_src="$after_src plus uncommitted changes"
fi

run() { # label delivery sut source [flags]
	local label=$1 delivery=$2 sut=$3 source=$4
	shift 4
	mkdir -p "$WORK/run-$label"
	"$WORK/reactive-load$exe" -label "$label" -delivery "$delivery" -sut "$sut" \
		-steady "$STEADY" -scenarios "$SCENARIOS" -out "$OUT" -work "$WORK/run-$label" "$@"
	printf '%s\n' "$source" >"$OUT/$label/sut-source.txt"
}

run "$LABEL_BEFORE" baseline "$WORK/sut-before$exe" "$BEFORE (framework), benchmarks/reactive at $BENCH_AT" "$@"
run "$LABEL_AFTER" native "$WORK/sut-after$exe" "$after_src" "$@"

"$WORK/reactive-compare$exe" -o "$OUT/COMPARE.md" "$OUT/$LABEL_BEFORE" "$OUT/$LABEL_AFTER"
echo "compare.sh: $OUT/COMPARE.md" >&2
