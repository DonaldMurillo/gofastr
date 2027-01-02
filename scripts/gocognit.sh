#!/bin/bash
# Cognitive-complexity gate. Runs gocognit over the repo's Go source (test
# files and files not yet added to git included) and compares every
# function that scores over the threshold with
# scripts/gocognit-baseline.txt, one line per function:
# "<score> <file> <function>". A listed function may only get simpler;
# a function that is not listed may not cross the threshold; and a change
# that edits a function over the threshold must bring it under. Rules:
# primitives/tools/gocognit/primitive.yml.
#
# Excluded from the scan: the same trees as scripts/dupl.sh.
#
# The change is the working tree against a base: --base <rev>, else
# $GOFASTR_AFFECTED_BASE (CI's pull request base), else the merge-base of
# HEAD (MERGE_HEAD during a merge) with origin/main or main. The
# pre-commit hook runs it with that default.
#
# Usage:
#   ./scripts/gocognit.sh [--base <rev>]  # gate: fail on any difference
#   ./scripts/gocognit.sh --rebaseline    # write lowered and dropped lines only
set -euo pipefail

here="$(cd "$(dirname "$0")" && pwd)"

cd "$(dirname "$0")/.."

GOCOGNIT_VERSION=v1.3.0
BASELINE_FILE=scripts/gocognit-baseline.txt
# Only goes down: TestCognitThresholdOnlyGoesDown pins the highest value.
THRESHOLD=15

rebaseline=0
base="${GOFASTR_AFFECTED_BASE:-}"
while [ $# -gt 0 ]; do
  case "$1" in
    --rebaseline) rebaseline=1; shift ;;
    --base) [ $# -ge 2 ] || { echo "usage: $0 [--base <rev>] [--rebaseline]" >&2; exit 2; }; base=$2; shift 2 ;;
    *) echo "usage: $0 [--base <rev>] [--rebaseline]" >&2; exit 2 ;;
  esac
done

files=$(git -c core.quotePath=false ls-files -z --cached --others --exclude-standard '*.go' | tr '\0' '\n' |
  grep -Ev '^(examples|evals|dist|vendor|\.claude)/|(^|/)testdata/|\.gen\.go$' |
  LC_ALL=C sort -u || true)
if [ -z "$files" ]; then
  echo "gocognit: no Go files to scan" >&2
  exit 1
fi
if printf '%s\n' "$files" | grep -q '[[:space:]]'; then
  echo "gocognit: a Go file name holds white space, which the baseline cannot key:" >&2
  printf '%s\n' "$files" | grep '[[:space:]]' | sed 's/^/  /' >&2
  exit 1
fi

nfiles=$(printf '%s\n' "$files" | wc -l | tr -d ' ')
echo "==> gocognit -over $THRESHOLD over $nfiles Go files"
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
# Built apart from the run, so go's own messages (a module download on a
# cold cache) are not read as gocognit failing to read a file.
# The module cache first, so a machine with a warm cache builds it offline
# (go install asks the proxy about deprecations even for a cached module),
# then the configured proxy. Checksums stay on: go checks the cached zip
# against the sumdb data it cached beside it.
file_url() {
  local p="$1"
  if command -v cygpath >/dev/null 2>&1; then
    p=$(cygpath -m "$p")
  fi
  case "$p" in
  [A-Za-z]:*) printf 'file:///%s' "$(printf '%s' "$p" | tr '\\' /)" ;;
  *) printf 'file://%s' "$p" ;;
  esac
}
gocognit_pkg=github.com/uudashr/gocognit/cmd/gocognit@"$GOCOGNIT_VERSION"
modcache=$(go env GOMODCACHE)
cache_proxy=$(file_url "$modcache/cache/download")
# Go discards errors when rewriting @v/list on cache populate; if the cached
# .mod exists without @v/list, supply only @v/list from a temp fallback proxy
# so offline builds still verify the cached zip against sumdb.
vdir="$modcache/cache/download/github.com/uudashr/gocognit/@v"
if [ -f "$vdir/$GOCOGNIT_VERSION.mod" ] && [ ! -f "$vdir/list" ]; then
  mkdir -p "$tmp/proxy/github.com/uudashr/gocognit/@v"
  printf '%s\n' "$GOCOGNIT_VERSION" >"$tmp/proxy/github.com/uudashr/gocognit/@v/list"
  cache_proxy="$cache_proxy,$(file_url "$tmp/proxy")"
fi
if [ -n "${GOFASTR_TOOLS_DIR:-}" ]; then
  mkdir -p "$GOFASTR_TOOLS_DIR"
  tools_dir=$(cd "$GOFASTR_TOOLS_DIR" && pwd)
  go_ver=$(go env GOVERSION)
  tool_dir="$tools_dir/gocognit-${GOCOGNIT_VERSION}-${go_ver}"
  if [ ! -x "$tool_dir/gocognit" ]; then
    stage="$tmp/stage"
    mkdir -p "$stage"
    if ! GOBIN="$stage" GOPROXY="$cache_proxy" \
        go install "$gocognit_pkg" >"$tmp/build.log" 2>&1 &&
      ! GOBIN="$stage" go install "$gocognit_pkg" >>"$tmp/build.log" 2>&1; then
      echo "gocognit: could not build gocognit@$GOCOGNIT_VERSION:" >&2
      cat "$tmp/build.log" >&2
      exit 1
    fi
    mv "$stage" "$tool_dir.$$"
    mv -n "$tool_dir.$$" "$tool_dir" 2>/dev/null || rm -rf "$tool_dir.$$"
  fi
  ln -s "$tool_dir"/gocognit "$tmp/"
else
  if ! GOBIN="$tmp" GOPROXY="$cache_proxy" \
      go install "$gocognit_pkg" >"$tmp/build.log" 2>&1 &&
    ! GOBIN="$tmp" go install "$gocognit_pkg" >>"$tmp/build.log" 2>&1; then
    echo "gocognit: could not build gocognit@$GOCOGNIT_VERSION:" >&2
    cat "$tmp/build.log" >&2
    exit 1
  fi
fi
errf="$tmp/gocognit.err"
# The list is longer than one command line allows: run-chunked.sh splits it
# into runs, each printing its own lines. gocognit exits 1 whenever it lists
# a function, which run-chunked.sh reports as 123, so the status only tells
# a crash apart; stderr tells the rest.
rc=0
printf '%s\n' "$files" | "$here/run-chunked.sh" "$tmp/gocognit" -over "$THRESHOLD" \
  -f '{{.Complexity}} {{.Pos.Filename}} {{.Pos.Line}} {{.FuncName}}' >"$tmp/found.raw" 2>"$errf" || rc=$?
if [ "$rc" != 0 ] && [ "$rc" != 123 ]; then
  echo "gocognit: the run failed (exit $rc):" >&2
  cat "$errf" >&2
  exit 1
fi
# A note that recursion may be under-counted is expected; anything else
# means a file went unscored.
if grep -v '^gocognit: note: ' "$errf" | grep -q .; then
  echo "gocognit: could not score every file:" >&2
  grep -v '^gocognit: note: ' "$errf" >&2
  exit 1
fi

# One line per function: "<file> <function>\t<score>", sorted by key and
# then by score, highest first, so repeated keys (several init) pair up.
norm() { awk '{ print $2 " " $3 "\t" $1 }' | LC_ALL=C sort -t "$(printf '\t')" -k1,1 -k2,2nr; }
found=$(awk '{ print $1, $2, $4 }' "$tmp/found.raw" | norm)

if [ ! -f "$BASELINE_FILE" ] && [ "$rebaseline" = "0" ]; then
  echo "gocognit: missing baseline $BASELINE_FILE" >&2
  exit 1
fi
baseline_in="$BASELINE_FILE"
[ -f "$baseline_in" ] || baseline_in=/dev/null
malformed=$( { grep -v '^#' "$baseline_in" || true; } | tr -d '\r' | sed '/^[[:space:]]*$/d' |
  grep -Ev '^[1-9][0-9]* [^ ]+ [^ ]+$' || true)
if [ -n "$malformed" ]; then
  echo "FAIL: $BASELINE_FILE has lines that are not \"<score> <file> <function>\":" >&2
  printf '%s\n' "$malformed" | sed 's/^/  /' >&2
  exit 1
fi
listed=$( { grep -v '^#' "$baseline_in" || true; } | tr -d '\r' | sed '/^[[:space:]]*$/d' | norm)

# Pairs each found function with the listed one of the same key, in score
# order, and prints one line per difference: NEW, GREW, LOWER or GONE,
# then the key, the listed score and the found score.
diffs=$( { printf '%s\n' "$listed" | sed '/^$/d; s/^/L\t/'; printf '%s\n' "$found" | sed '/^$/d; s/^/F\t/'; } | awk -F'\t' '
  $1 == "L" { nl[$2]++; ls[$2, nl[$2]] = $3; keys[$2] = 1; next }
  $1 == "F" { nf[$2]++; fs[$2, nf[$2]] = $3; keys[$2] = 1; next }
  END {
    for (k in keys) {
      n = nl[k] > nf[k] ? nl[k] : nf[k]
      for (i = 1; i <= n; i++) {
        if (i > nl[k]) print "NEW\t" k "\t-\t" fs[k, i]
        else if (i > nf[k]) print "GONE\t" k "\t" ls[k, i] "\t-"
        else if (fs[k, i] + 0 > ls[k, i] + 0) print "GREW\t" k "\t" ls[k, i] "\t" fs[k, i]
        else if (fs[k, i] + 0 < ls[k, i] + 0) print "LOWER\t" k "\t" ls[k, i] "\t" fs[k, i]
      }
    }
  }' | LC_ALL=C sort)
pick() { printf '%s\n' "$diffs" | awk -F'\t' -v w="$1" '$1 == w'; }
new=$(pick NEW)
grew=$(pick GREW)

header() {
  echo "# Functions over the cognitive-complexity threshold, read by scripts/gocognit.sh."
  echo "# One line per function: \"<score> <file> <function>\". A score may only go"
  echo "# down; see primitives/tools/gocognit/primitive.yml before adding a line."
}

if [ "$rebaseline" = "1" ] && [ ! -f "$BASELINE_FILE" ]; then
  # The first baseline lists every function found.
  { header; printf '%s\n' "$found" | sed '/^$/d' | awk -F'\t' '{ print $2 " " $1 }'; } >"$BASELINE_FILE"
  echo "gocognit: baseline written: $(printf '%s\n' "$found" | sed '/^$/d' | wc -l | tr -d ' ') functions ($BASELINE_FILE)"
  exit 0
fi
if [ "$rebaseline" = "1" ]; then
  # Lowers and drops lines only. A new or grown function is not written:
  # simplify it, or, where it is a listed function moved or renamed, edit
  # its line by hand so the change shows in review.
  kept=$( { printf '%s\n' "$listed" | sed '/^$/d; s/^/L\t/'; printf '%s\n' "$found" | sed '/^$/d; s/^/F\t/'; } | awk -F'\t' '
    $1 == "L" { nl[$2]++; ls[$2, nl[$2]] = $3; next }
    $1 == "F" { nf[$2]++; fs[$2, nf[$2]] = $3; next }
    END {
      for (k in nl) for (i = 1; i <= nl[k] && i <= nf[k]; i++) {
        s = fs[k, i] + 0 < ls[k, i] + 0 ? fs[k, i] : ls[k, i]
        print s " " k
      }
    }' | LC_ALL=C sort -k2,2 -k3,3 -k1,1nr)
  { header; printf '%s\n' "$kept" | sed '/^$/d'; } >"$BASELINE_FILE"
  echo "gocognit: baseline written: $(printf '%s\n' "$kept" | sed '/^$/d' | wc -l | tr -d ' ') functions ($BASELINE_FILE)"
  if [ -n "$new$grew" ]; then
    echo "gocognit: not written, because a score may not rise:" >&2
    printf '%s\n' "$new" "$grew" | sed '/^$/d' | awk -F'\t' '{ print "  " $4 " " $2 " (listed: " $3 ")" }' >&2
    exit 1
  fi
  exit 0
fi

status=0

# Functions over the threshold that the change edits: a changed or added
# line inside one, or a deletion between two of its lines. go/parser gives
# each function's last line, so a raw string or a nested func cannot end
# its span early or late.
if [ -n "$base" ]; then
  if ! git rev-parse -q --verify "$base^{commit}" >/dev/null; then
    echo "gocognit: the base $base is not a commit in this clone; fetch it" >&2
    exit 1
  fi
else
  # While a merge is being committed, HEAD is still the branch's old tip,
  # so its merge-base would count what the merge brings in as edits; the
  # merged side's merge-base leaves only this branch's own.
  from=HEAD
  if git rev-parse -q --verify MERGE_HEAD >/dev/null; then from=MERGE_HEAD; fi
  for ref in origin/main main; do
    if git rev-parse -q --verify "$ref^{commit}" >/dev/null; then
      base=$(git merge-base "$from" "$ref" || true)
      break
    fi
  done
fi
edited=""
if [ -z "$base" ]; then
  echo "gocognit: no base to compare with (no --base, origin/main or main); edited functions not checked"
else
  git -c core.quotePath=false diff -U0 --no-color --no-ext-diff --src-prefix=a/ --dst-prefix=b/ "$base" -- '*.go' >"$tmp/change.diff"
  # Reads "<file> <line>" lines and prints "<file> <line> <first> <last>"
  # for the function gocognit reported at that line.
  mkdir "$tmp/span"
  cat >"$tmp/span/main.go" <<'GO'
package main

import (
	"bufio"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
)

func main() {
	fset := token.NewFileSet()
	parsed := map[string]*ast.File{}
	in := bufio.NewScanner(os.Stdin)
	for in.Scan() {
		var file string
		var line int
		if _, err := fmt.Sscan(in.Text(), &file, &line); err != nil {
			die(err)
		}
		f, ok := parsed[file]
		if !ok {
			var err error
			if f, err = parser.ParseFile(fset, file, nil, parser.SkipObjectResolution); err != nil {
				die(err)
			}
			parsed[file] = f
		}
		first, last := span(fset, f, line)
		fmt.Println(file, line, first, last)
	}
	if err := in.Err(); err != nil {
		die(err)
	}
}

// span finds the function gocognit reported at line, a line //line
// directives may have moved, and returns its first and last lines in the
// file as the diff numbers them.
func span(fset *token.FileSet, f *ast.File, line int) (int, int) {
	for _, d := range f.Decls {
		if fn, ok := d.(*ast.FuncDecl); ok && fset.Position(fn.Pos()).Line == line {
			return fset.PositionFor(fn.Pos(), false).Line, fset.PositionFor(fn.End(), false).Line
		}
	}
	die(fmt.Errorf("%s: no function declared at line %d", fset.File(f.Pos()).Name(), line))
	return 0, 0
}

func die(err error) {
	fmt.Fprintln(os.Stderr, "gocognit span:", err)
	os.Exit(1)
}
GO
  touched=$(sed -n 's/^+++ b\///p' "$tmp/change.diff")
  # Through the environment: BSD awk refuses a -v value with a newline.
  t="$touched" awk 'BEGIN { n = split(ENVIRON["t"], a, "\n"); for (i = 1; i <= n; i++) keep[a[i]] = 1 } keep[$2] { print $2, $3 }' "$tmp/found.raw" >"$tmp/spans.in"
  : >"$tmp/spans"
  if [ -s "$tmp/spans.in" ]; then
    span_bin="$tmp/span/span"
    if [ -n "${GOFASTR_TOOLS_DIR:-}" ]; then
      go_ver=$(go env GOVERSION)
      span_hash=$( (sha256sum "$tmp/span/main.go" 2>/dev/null || shasum -a 256 "$tmp/span/main.go") | awk '{print substr($1, 1, 16)}')
      cached_span="$tools_dir/gocognit-span-${span_hash}-${go_ver}"
      if [ -x "$cached_span" ]; then
        span_bin="$cached_span"
      else
        (cd "$tmp/span" && export GOWORK=off GOFLAGS= GO111MODULE=on && go mod init span >/dev/null 2>&1 && go build -o span .) ||
          { echo "gocognit: could not build the span reader" >&2; exit 1; }
        cp "$tmp/span/span" "$cached_span.$$" && mv -f "$cached_span.$$" "$cached_span"
        span_bin="$cached_span"
      fi
    else
      (cd "$tmp/span" && export GOWORK=off GOFLAGS= GO111MODULE=on && go mod init span >/dev/null 2>&1 && go build -o span .) ||
        { echo "gocognit: could not build the span reader" >&2; exit 1; }
    fi
    "$span_bin" <"$tmp/spans.in" >"$tmp/spans" || exit 1
  fi
  edited=$(awk -v found="$tmp/found.raw" -v spans="$tmp/spans" '
    /^\+\+\+ / { f = substr($0, 5); if (f == "/dev/null") f = ""; else sub(/^b\//, "", f); next }
    /^@@ / && f != "" {
      if (!match($0, /\+[0-9]+(,[0-9]+)?/)) next
      h = substr($0, RSTART + 1, RLENGTH - 1); c = index(h, ",")
      start = c ? substr(h, 1, c - 1) + 0 : h + 0; n = c ? substr(h, c + 1) + 0 : 1
      if (n == 0) gap[f, start] = 1
      for (l = start; l < start + n; l++) changed[f, l] = 1
      next
    }
    END {
      while ((getline row < spans) > 0) { split(row, s, " "); fbeg[s[1], s[2]] = s[3] + 0; fend[s[1], s[2]] = s[4] + 0 }
      while ((getline row < found) > 0) {
        split(row, a, " "); file = a[2]; at = a[3] + 0
        if (!((file, at) in fend)) continue
        first = fbeg[file, at]; end = fend[file, at]
        hit = 0
        for (l = first; l <= end && !hit; l++) if (changed[file, l] || (gap[file, l] && l < end)) hit = 1
        if (hit) print a[1] " " file " " a[4]
      }
    }' "$tmp/change.diff" | LC_ALL=C sort -k2,2 -k3,3)
fi
if [ -n "$edited" ]; then
  status=1
  echo "FAIL: this change edits functions that score over $THRESHOLD; bring each to $THRESHOLD or below:" >&2
  printf '%s\n' "$edited" | sed 's/^/  /' >&2
  cat >&2 <<EOF

A function you change is a function you simplify: split it into smaller
functions that each do a job of their own, or return early instead of
nesting, then run scripts/gocognit.sh --rebaseline to drop its line.
EOF
fi
if [ -n "$new" ]; then
  status=1
  echo "FAIL: these functions score over $THRESHOLD and $BASELINE_FILE does not list them:" >&2
  printf '%s\n' "$new" | awk -F'\t' '{ print "  " $4 " " $2 }' >&2
fi
if [ -n "$grew" ]; then
  status=1
  echo "FAIL: these listed functions got more complex:" >&2
  printf '%s\n' "$grew" | awk -F'\t' '{ print "  " $4 " " $2 " (listed: " $3 ")" }' >&2
fi
if [ -n "$new$grew" ]; then
  cat >&2 <<EOF

Split the function into smaller ones that each do a job of their own, or
return early instead of nesting. Where a listed function only moved or was
renamed, edit its line in $BASELINE_FILE by hand, at its old score.
EOF
fi
stale=$(printf '%s\n' "$diffs" | awk -F'\t' '$1 == "LOWER" || $1 == "GONE"')
if [ -n "$stale" ]; then
  status=1
  echo "FAIL: $BASELINE_FILE lists scores higher than the code's:" >&2
  printf '%s\n' "$stale" | awk -F'\t' '{ print "  " $2 ": listed " $3 ", now " ($4 == "-" ? "at or under the threshold, or gone" : $4) }' >&2
  echo "Run scripts/gocognit.sh --rebaseline and commit the lower list, so the room cannot be reused." >&2
fi
if [ "$status" = 0 ]; then
  echo "gocognit: $(printf '%s\n' "$found" | sed '/^$/d' | wc -l | tr -d ' ') functions over $THRESHOLD, all listed at their scores"
fi
exit "$status"
