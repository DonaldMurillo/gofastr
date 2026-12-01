#!/bin/bash
# Duplicate-code gate (issue #417). Runs dupl over the repo's Go source
# (test files included) and compares the clone groups it finds with the
# accepted list in scripts/dupl-baseline.txt, one line per group: the
# files of its clones, sorted, one entry per clone. Rules and reasons:
# primitives/tools/dupl/primitive.yml.
#
# Excluded from the scan: examples/ and evals/, testdata/ fixtures,
# *.gen.go generated output, .claude/, dist/, vendor/.
#
# Usage:
#   ./scripts/dupl.sh                # gate: fail on any difference
#   ./scripts/dupl.sh --rebaseline   # write the groups found now
set -euo pipefail

cd "$(dirname "$0")/.."

DUPL_VERSION=v1.1.0
BASELINE_FILE=scripts/dupl-baseline.txt
# Only goes down: TestDuplThresholdOnlyGoesDown pins the highest value.
THRESHOLD=80

rebaseline=0
case "${1:-}" in
  "") ;;
  --rebaseline) rebaseline=1 ;;
  *) echo "usage: $0 [--rebaseline]" >&2; exit 2 ;;
esac

files=$(git ls-files '*.go' |
  grep -Ev '(^|/)(examples|evals|testdata|\.claude|dist|vendor)/|\.gen\.go$' |
  sort || true)
if [ -z "$files" ]; then
  echo "dupl: no Go files to scan" >&2
  exit 1
fi

nfiles=$(printf '%s\n' "$files" | wc -l | tr -d ' ')
echo "==> dupl -t $THRESHOLD over $nfiles Go files"
out=$(printf '%s\n' "$files" | go run github.com/mibk/dupl@"$DUPL_VERSION" -t "$THRESHOLD" -files)

count=$(printf '%s\n' "$out" | sed -n 's/^Found total \([0-9][0-9]*\) clone groups\.$/\1/p')
if [ -z "$count" ]; then
  echo "dupl: could not parse a clone-group count from dupl's output:" >&2
  printf '%s\n' "$out" | tail -5 >&2
  exit 1
fi

# One line per group: "<sorted files>\t<file:lines ...>".
groups=$(printf '%s\n' "$out" | awk '
  function flush() {
    if (n == 0) return
    for (i = 1; i <= n; i++) for (j = i + 1; j <= n; j++) if (f[j] < f[i]) { t = f[i]; f[i] = f[j]; f[j] = t }
    key = f[1]; for (i = 2; i <= n; i++) key = key " " f[i]
    print key "\t" locs
    n = 0; locs = ""
  }
  /^found [0-9]+ clones:$/ { flush(); next }
  /^  / { loc = substr($0, 3); file = loc; sub(/:[0-9]+,[0-9]+$/, "", file); f[++n] = file; locs = locs (locs == "" ? "" : " ") loc; next }
  END { flush() }
' | LC_ALL=C sort)
found=$(printf '%s\n' "$groups" | sed '/^$/d' | cut -f1)
nfound=$(printf '%s\n' "$found" | sed '/^$/d' | wc -l | tr -d ' ')
if [ "$nfound" != "$count" ]; then
  echo "dupl: read $nfound clone groups from dupl's output, which says $count" >&2
  exit 1
fi

if [ ! -f "$BASELINE_FILE" ] && [ "$rebaseline" = "0" ]; then
  echo "dupl: missing baseline $BASELINE_FILE" >&2
  exit 1
fi
# Baseline lines are "<files> # <reason>".
listed=$( { [ -f "$BASELINE_FILE" ] && grep -v '^#' "$BASELINE_FILE" || true; } | sed '/^$/d')
accepted=$(printf '%s\n' "$listed" | sed '/^$/d; s/ # .*$//; s/[[:space:]]*$//' | LC_ALL=C sort)

if [ "$rebaseline" = "1" ]; then
  # Each group still found keeps a reason written for its files; a new
  # one is UNREVIEWED, which the gate refuses until someone writes why.
  body=$(printf '%s\n' "$found" | sed '/^$/d' | awk -v listed="$listed" '
    BEGIN {
      n = split(listed, rows, "\n")
      for (i = 1; i <= n; i++) {
        if (rows[i] == "") continue
        k = rows[i]; r = ""
        if ((p = index(k, " # ")) > 0) { r = substr(k, p + 3); k = substr(k, 1, p - 1) }
        q[k, ++c[k]] = r
      }
    }
    { r = ($0 in c) && u[$0] < c[$0] ? q[$0, ++u[$0]] : ""; print $0 " # " (r == "" ? "UNREVIEWED" : r) }')
  {
    echo "# Accepted dupl clone groups, read by scripts/dupl.sh. One line per group:"
    echo "# the files of its clones, sorted, then \" # \" and why it stays. A new"
    echo "# line is a twin: see primitives/tools/dupl/primitive.yml first."
    printf '%s\n' "$body" | sed '/^$/d'
  } > "$BASELINE_FILE"
  echo "dupl: baseline written: $count clone groups ($BASELINE_FILE)"
  unreviewed=$(grep -c ' # UNREVIEWED$' "$BASELINE_FILE" || true)
  if [ "$unreviewed" != "0" ]; then
    echo "dupl: $unreviewed new groups are marked UNREVIEWED: merge them, or replace UNREVIEWED with why each stays" >&2
  fi
  exit 0
fi

# comm reads both sides as multisets, so a second clone group between the
# same files is new even when one is already accepted.
new=$(LC_ALL=C comm -23 <(printf '%s\n' "$found" | sed '/^$/d') <(printf '%s\n' "$accepted" | sed '/^$/d'))
gone=$(LC_ALL=C comm -13 <(printf '%s\n' "$found" | sed '/^$/d') <(printf '%s\n' "$accepted" | sed '/^$/d'))

status=0
if [ -n "$new" ]; then
  status=1
  echo "FAIL: dupl found clone groups that $BASELINE_FILE does not accept:" >&2
  while IFS= read -r key; do
    printf '%s\n' "$groups" | awk -F'\t' -v k="$key" '$1 == k { print "  " $2 }' | head -1 >&2
  done <<< "$new"
  cat >&2 <<EOF

Each is the same code written twice. Make it one implementation that
every site calls. Only where the code cannot be shared (another
language, a package that may not import the other, a backend's own
dialect), record it as a twins entry with status: apart, a why and
parity tests on the primitive that owns it, run
scripts/dupl.sh --rebaseline, replace the new line's UNREVIEWED with
why it stays, and commit both.
EOF
fi
unreasoned=$(printf '%s\n' "$listed" | awk 'NF && (!/ # [^[:space:]]/ || / # UNREVIEWED[[:space:]]*$/)')
if [ -n "$unreasoned" ]; then
  status=1
  echo "FAIL: $BASELINE_FILE accepts clone groups with no reason:" >&2
  printf '%s\n' "$unreasoned" | sed 's/^/  /' >&2
  echo "Merge each, or write after \" # \" why its code cannot be shared." >&2
fi
if [ -n "$gone" ]; then
  status=1
  echo "FAIL: $BASELINE_FILE accepts clone groups dupl no longer finds:" >&2
  printf '%s\n' "$gone" | sed 's/^/  /' >&2
  echo "Run scripts/dupl.sh --rebaseline and commit the shorter list, so the slot cannot be reused." >&2
fi
if [ "$status" = 0 ]; then
  echo "dupl: $count clone groups, all accepted (threshold -t $THRESHOLD)"
fi
exit "$status"
