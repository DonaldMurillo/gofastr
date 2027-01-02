#!/usr/bin/env bash
# go-pkg-shard.sh deterministically partitions a set of Go packages across N
# shards using greedy longest-processing-time (LPT) bin packing so CI test
# shards finish at roughly the same time while guaranteeing the N shards are
# pairwise disjoint and their union is the exact input set.
#
# Usage:
#   # Filter a newline-separated package list from stdin:
#   go run ./cmd/affected | scripts/go-pkg-shard.sh --list K/N
#
#   # Wrap a command invoked via cmd/affected (preserves affected's env vars):
#   go run ./cmd/affected -- scripts/go-pkg-shard.sh K/N go test -timeout=20m --
#
# In wrapped mode, arguments before `--` form the command prefix and arguments
# after `--` are the package paths appended by cmd/affected. If shard K has no
# packages (for example, a small PR whose entire affected set stays on shard 0),
# the script logs "go-pkg-shard: shard K/N has no packages, skipping" to stderr
# and exits 0. A partition that crashes, or that does not place every input
# package on some shard, exits 1 on every shard.
set -euo pipefail

list_only=0
if [ "${1:-}" = "--list" ]; then
  list_only=1
  shift
fi

spec=${1:?usage: go-pkg-shard.sh [--list] K/N [cmd... -- pkgs...]}
shift

if ! [[ $spec =~ ^([0-9]+)/([0-9]+)$ ]]; then
  echo "go-pkg-shard: want K/N, got '$spec'" >&2
  exit 2
fi
k=$((10#${BASH_REMATCH[1]}))
n=$((10#${BASH_REMATCH[2]}))
if [ "$n" -lt 1 ] || [ "$k" -ge "$n" ]; then
  echo "go-pkg-shard: want 0 <= K < N, got '$spec'" >&2
  exit 2
fi

cmd=()
pkgs=()
if [ "$list_only" -eq 1 ]; then
  while IFS= read -r line; do
    [ -n "$line" ] && pkgs+=("$line")
  done
else
  seen_sep=0
  for arg in "$@"; do
    if [ "$seen_sep" -eq 0 ] && [ "$arg" = "--" ]; then
      seen_sep=1
      continue
    fi
    if [ "$seen_sep" -eq 0 ]; then
      cmd+=("$arg")
    else
      pkgs+=("$arg")
    fi
  done
  if [ "$seen_sep" -eq 0 ] || [ "${#cmd[@]}" -eq 0 ]; then
    echo "go-pkg-shard: wrapped mode requires 'cmd... -- pkgs...'" >&2
    exit 2
  fi
fi

if [ "${#pkgs[@]}" -eq 0 ]; then
  if [ "$list_only" -eq 0 ]; then
    echo "go-pkg-shard: shard $spec has no packages, skipping" >&2
  fi
  exit 0
fi

# Partition packages deterministically via weighted LPT bin packing.
# Small PR fast path: if <= 16 packages and total estimated weight <= 250, keep
# the whole run on shard 0 so the remaining shard runners skip tool setup.
# The first output line is how many packages all the shards got together. The
# output goes through a variable because bash ignores the exit code of a
# process substitution.
if ! chosen=$(
  printf '%s\n' "${pkgs[@]}" | python3 -c '
import os, sys

k, n = int(sys.argv[1]), int(sys.argv[2])
pkgs = sorted({line.strip() for line in sys.stdin if line.strip()})
test_all = os.environ.get("GOFASTR_TEST_ALL") == "1"

# Relative duration weights (seconds, from live CI runs) for the heaviest
# deterministic packages so LPT never stacks multiple giants on the same shard.
weights = {
    "framework/dev": 265,
    "cmd/gofastr/internal/initcmd": 235,
    "cmd/gofastr": 210,
    "framework": 202,
    "framework/ui": 198,
    "cmd/gofastr/internal/desktopcmd": 195,
    "cmd/gofastr/internal/appgen": 190,
    "framework/uihost": 168,
    "cmd/gofastr/internal/generatecmd": 165,
    "cmd/gofastr/internal/devtoolscmd": 150,
    "core-ui/live": 149,
    "framework/experimental/canvas/canvaspng": 121,
    "cmd/gofastr/internal/seoaudit": 117,
    "battery/localfirst": 113,
    "framework/crud": 95,
    "internal/wasmhost": 82,
    "examples/localfirst": 76,
    "internal/testapps/ecommerce/app": 74,
    "framework/experimental/canvas/board": 74,
    "internal/primitives": 65,
    "battery/desktop/desktoptest": 61,
    "examples/teamwork": 57,
    "internal/chromedptest": 55,
    "framework/migrate": 55,
    "battery/service": 50,
    "framework/static": 48,
    "framework/experimental/canvas": 43,
    "internal/upgrade/examplescan": 41,
    "cmd/check-embed/embedcheck": 39,
    "cmd/primitives": 39,
    "cmd/gofastr/internal/auditcmd": 39,
    "cmd/gofastr/internal/buildcmd": 38,
    "cmd/kiln": 37,
    "core-ui/check": 37,
    "framework/uie2e": 35,
    "battery/auth": 32,
    "battery/queue": 30,
    "battery/admin": 28,
    "battery/search": 25,
    "battery/semantic": 25,
    "framework/contracts/analyzers": 25,
    "cmd/repolint": 25,
    "cmd/affected": 25,
    "internal/claudereview": 50,
    "cmd/gofastr/internal/devcmd": 35,
    "cmd/gofastr/internal/verifycmd": 30,
    "cmd/gofastr/internal/upgradecmd": 25,
    "cmd/gofastr/internal/appspec": 25,
}

# VariantBuild tests activate on GOFASTR_TEST_ALL=1 (main/schedule/merge_group).
if test_all:
    weights["cmd/gofastr/internal/initcmd"] = 427
    weights["cmd/gofastr"] = 280  # after TestExampleAppSpecsBoot is sharded across all 4 runners

def weight(p):
    for suffix, w in weights.items():
        if p == suffix or p.endswith("/" + suffix):
            return w
    return 5

weighted = [(weight(p), p) for p in pkgs]
total_weight = sum(w for w, _ in weighted)

buckets = [[] for _ in range(n)]
if n == 1 or (len(pkgs) <= 16 and total_weight <= 250):
    buckets[0] = pkgs
else:
    weighted.sort(key=lambda item: (-item[0], item[1]))
    loads = [0] * n
    for w, p in weighted:
        idx = min(range(n), key=lambda i: (loads[i], i))
        loads[idx] += w
        buckets[idx].append(p)

print(len({p for bucket in buckets for p in bucket}))
for p in sorted(buckets[k]):
    print(p)
' "$k" "$n"
); then
  echo "go-pkg-shard: shard $spec could not partition the packages" >&2
  exit 1
fi

picked=()
placed=
while IFS= read -r line; do
  if [ -z "$placed" ]; then
    placed=$line
  elif [ -n "$line" ]; then
    picked+=("$line")
  fi
done <<<"$chosen"

want=$(printf '%s\n' "${pkgs[@]}" | LC_ALL=C sort -u | wc -l | tr -d ' ')
if [ "$placed" != "$want" ]; then
  echo "go-pkg-shard: the shards got ${placed:-0} of $want packages together" >&2
  exit 1
fi

if [ "$list_only" -eq 1 ]; then
  if [ "${#picked[@]}" -gt 0 ]; then
    printf '%s\n' "${picked[@]}"
  fi
  exit 0
fi

if [ "${#picked[@]}" -eq 0 ]; then
  echo "go-pkg-shard: shard $spec has no packages, skipping" >&2
  exit 0
fi

echo "go-pkg-shard: shard $spec runs ${#picked[@]} of ${#pkgs[@]} packages" >&2
exec "${cmd[@]}" "${picked[@]}"
