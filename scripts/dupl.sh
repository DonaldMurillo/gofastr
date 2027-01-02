#!/bin/bash
# Duplicate-code gate (issue #417). Runs dupl over the repo's Go source
# (test files and files not yet added to git included) and compares the
# clone groups it finds with the accepted list in
# scripts/dupl-baseline.txt, one line per group: each clone as
# <file>:<lines>, sorted, then " # " and why it stays. Rules and reasons:
# primitives/tools/dupl/primitive.yml.
#
# Excluded from the scan: examples/, evals/, dist/, vendor/ and .claude/
# at the root, testdata/ anywhere, *.gen.go generated output.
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

# Unquoted paths, so dupl can open a file whose name is not ASCII.
files=$(git -c core.quotePath=false ls-files -z --cached --others --exclude-standard '*.go' | tr '\0' '\n' |
  grep -Ev '^(examples|evals|dist|vendor|\.claude)/|(^|/)testdata/|\.gen\.go$' |
  LC_ALL=C sort -u || true)
if [ -z "$files" ]; then
  echo "dupl: no Go files to scan" >&2
  exit 1
fi

nfiles=$(printf '%s\n' "$files" | wc -l | tr -d ' ')
echo "==> dupl -t $THRESHOLD over $nfiles Go files"
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
# Built apart from the run, so go's own messages (a module download on a
# cold cache) are not read as dupl failing to read a file.
if [ -n "${GOFASTR_TOOLS_DIR:-}" ]; then
  mkdir -p "$GOFASTR_TOOLS_DIR"
  tools_dir=$(cd "$GOFASTR_TOOLS_DIR" && pwd)
  go_ver=$(go env GOVERSION)
  tool_dir="$tools_dir/dupl-${DUPL_VERSION}-${go_ver}"
  if [ ! -x "$tool_dir/dupl" ]; then
    stage="$tmp/stage"
    mkdir -p "$stage"
    if ! GOBIN="$stage" go install github.com/mibk/dupl@"$DUPL_VERSION" >"$tmp/build.log" 2>&1; then
      echo "dupl: could not build dupl@$DUPL_VERSION:" >&2
      cat "$tmp/build.log" >&2
      exit 1
    fi
    mv "$stage" "$tool_dir.$$"
    mv -n "$tool_dir.$$" "$tool_dir" 2>/dev/null || rm -rf "$tool_dir.$$"
  fi
  ln -s "$tool_dir"/dupl "$tmp/"
else
  if ! GOBIN="$tmp" go install github.com/mibk/dupl@"$DUPL_VERSION" >"$tmp/build.log" 2>&1; then
    echo "dupl: could not build dupl@$DUPL_VERSION:" >&2
    cat "$tmp/build.log" >&2
    exit 1
  fi
fi
errf="$tmp/dupl.err"
out=$(printf '%s\n' "$files" | "$tmp/dupl" -t "$THRESHOLD" -files 2>"$errf")
# dupl logs a file it cannot open or parse and goes on; a skipped file
# would hide its clones, so any message fails the gate.
if [ -s "$errf" ]; then
  echo "dupl: could not read every file:" >&2
  cat "$errf" >&2
  exit 1
fi

count=$(printf '%s\n' "$out" | sed -n 's/^Found total \([0-9][0-9]*\) clone groups\.$/\1/p')
if [ -z "$count" ]; then
  echo "dupl: could not parse a clone-group count from dupl's output:" >&2
  printf '%s\n' "$out" | tail -5 >&2
  exit 1
fi

# One line per group: "<file>:<lines> ..." sorted, a tab, "<file>:<from>,<to> ...".
groups=$(printf '%s\n' "$out" | awk '
  function flush(   i, j, t, key) {
    if (n == 0) return
    for (i = 1; i <= n; i++) for (j = i + 1; j <= n; j++) if (f[j] < f[i]) { t = f[i]; f[i] = f[j]; f[j] = t }
    key = f[1]; for (i = 2; i <= n; i++) key = key " " f[i]
    print key "\t" locs
    n = 0; locs = ""
  }
  /^found [0-9]+ clones:$/ { flush(); next }
  /^  / {
    loc = substr($0, 3)
    p = match(loc, /:[0-9]+,[0-9]+$/)
    span = substr(loc, p + 1); c = index(span, ",")
    f[++n] = substr(loc, 1, p - 1) ":" (substr(span, c + 1) - substr(span, 1, c - 1) + 1)
    locs = locs (locs == "" ? "" : " ") loc
    next
  }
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
baseline_in="$BASELINE_FILE"
[ -f "$baseline_in" ] || baseline_in=/dev/null
listed=$( { grep -v '^#' "$baseline_in" || true; } | tr -d '\r' | sed '/^[[:space:]]*$/d')
accepted=$(printf '%s\n' "$listed" | sed '/^$/d; s/ # .*$//; s/[[:space:]]*$//' | LC_ALL=C sort)

if [ "$rebaseline" = "1" ]; then
  # A group keeps the reason written for the same clones, or for the same
  # files when no clone grew. One whose clones grew is UNREVIEWED with the
  # old reason kept beside it; a new group is UNREVIEWED. The gate refuses
  # both. The baseline is read as a file: awk -v would rewrite backslashes.
  body=$(printf '%s\n' "$found" | sed '/^$/d' | awk '
    function files(k,   n, i, parts, out) {
      n = split(k, parts, " "); out = ""
      for (i = 1; i <= n; i++) { sub(/:[0-9]+$/, "", parts[i]); out = out (i > 1 ? " " : "") parts[i] }
      return out
    }
    function size(e) { return (e ~ /:[0-9]+$/) ? substr(e, match(e, /:[0-9]+$/) + 1) + 0 : -1 }
    function grew(newk, oldk,   n, m, i, a, b) {
      n = split(newk, a, " "); m = split(oldk, b, " ")
      if (n != m) return 1
      for (i = 1; i <= n; i++) if (size(b[i]) < 0 || size(a[i]) > size(b[i])) return 1
      return 0
    }
    FILENAME != "-" {
      sub(/\r$/, "")
      if ($0 ~ /^#/ || $0 ~ /^[[:space:]]*$/) next
      k = $0; r = ""
      if ((p = index(k, " # ")) > 0) { r = substr(k, p + 3); k = substr(k, 1, p - 1) }
      sub(/[[:space:]]+$/, "", k)
      if (substr(r, 1, 17) == "UNREVIEWED (was: " && substr(r, length(r)) == ")") r = substr(r, 18, length(r) - 18)
      else if (substr(r, 1, 10) == "UNREVIEWED") r = ""
      ok[++n] = k; rs[n] = r; of[n] = files(k)
      next
    }
    {
      r = ""; hit = 0
      for (i = 1; i <= n; i++) if (!used[i] && ok[i] == $0) { used[i] = 1; r = rs[i]; hit = 1; break }
      if (!hit) for (i = 1; i <= n; i++) if (!used[i] && of[i] == files($0)) {
        used[i] = 1
        if (rs[i] != "") r = grew($0, ok[i]) ? "UNREVIEWED (was: " rs[i] ")" : rs[i]
        break
      }
      print $0 " # " (r == "" ? "UNREVIEWED" : r)
    }' "$baseline_in" -)
  {
    echo "# Accepted dupl clone groups, read by scripts/dupl.sh. One line per group:"
    echo "# each clone as <file>:<lines>, sorted, then \" # \" and why it stays. A new"
    echo "# line is a twin: see primitives/tools/dupl/primitive.yml first."
    printf '%s\n' "$body" | sed '/^$/d'
  } > "$BASELINE_FILE"
  echo "dupl: baseline written: $count clone groups ($BASELINE_FILE)"
  unreviewed=$(grep -c ' # UNREVIEWED' "$BASELINE_FILE" || true)
  if [ "$unreviewed" != "0" ]; then
    echo "dupl: $unreviewed groups are marked UNREVIEWED: merge them, or write why each stays" >&2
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
  printf '%s\n' "$new" | LC_ALL=C sort -u | while IFS= read -r key; do
    printf '%s\n' "$groups" | awk -F'\t' -v k="$key" '$1 == k { print "  " $2 }' >&2
  done
  cat >&2 <<EOF

Each is the same code written twice, or an accepted copy that grew. Make
it one implementation that every site calls. Only where the code cannot
be shared (another language, a package that may not import the other, a
backend's own dialect), record it as a twins entry with status: apart, a
why and parity tests on the primitive that owns it, run
scripts/dupl.sh --rebaseline, replace the line's UNREVIEWED with why it
stays, and commit both.
EOF
fi
unreasoned=$(printf '%s\n' "$listed" | awk 'NF && (!/ # [^[:space:]]/ || / # UNREVIEWED/)')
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
