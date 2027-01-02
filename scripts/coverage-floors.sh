#!/bin/bash
# The coverage gate: each package's own-package statement coverage against
# its row in scripts/coverage-floors.txt. The rules, and why they stand:
#   go run ./cmd/primitives show tools.coverage
#
#   scripts/coverage-floors.sh                         runs each affected listed package
#   COVERPROFILE=cover.out scripts/coverage-floors.sh  reads one merged profile, as CI does
#   --affected-file <file>  take the scope from <file>, one ./dir a line
#   --rebaseline            raise floors to coverage - SLACK, add and drop rows
#   GOFASTR_TEST_ALL=1      check every row

set -euo pipefail

cd "$(dirname "$0")/.."

TABLE=scripts/coverage-floors.txt
SLACK=0.5
STALE=2.0
DEFAULT=80.0
EXEMPT='^\./(examples|benchmarks|evals|internal/testapps|_scratch|cmd/gofastr)/'

rebaseline=0
affected_file=""
while [ $# -gt 0 ]; do
  case "$1" in
    --affected-file) affected_file="${2:?missing affected file}"; shift 2 ;;
    --rebaseline) rebaseline=1; shift ;;
    *) echo "usage: $0 [--affected-file <file>] [--rebaseline]" >&2; exit 2 ;;
  esac
done

profdir=$(mktemp -d)
trap 'rm -rf "$profdir"' EXIT
: > "$profdir/raises.txt"; : > "$profdir/drops.txt"; : > "$profdir/adds.txt"

affected=""
if [ -n "${COVERPROFILE:-}" ]; then
  if [ ! -e "$COVERPROFILE" ]; then
    # The Test step writes no profile when it tested no package. An affected
    # row then fails below with "no statements".
    echo "note  COVERPROFILE=$COVERPROFILE does not exist (no package tested); reading it as empty"
    COVERPROFILE="$profdir/empty-cover.out"
    : > "$COVERPROFILE"
  elif [ ! -r "$COVERPROFILE" ]; then
    echo "FAIL  COVERPROFILE=$COVERPROFILE is not readable"; exit 2
  fi
  module_path=""
  if [ -r go.mod ]; then
    module_path=$(awk '/^module[[:space:]]+/ { gsub(/\r$/, "", $2); gsub(/^"|"$/, "", $2); print $2; exit }' go.mod)
  fi
  if [ -z "$module_path" ]; then
    module_path=$(go list -m)
  fi
  # One pass: "./dir/ <coverage>" for every package directory in the profile.
  awk -v mod="$module_path/" '
    NR==1 || index($0, mod)!=1 { next }
    {
      line = substr($0, length(mod)+1)
      dir = line; sub(/:[^:]*$/, "", dir)
      if (!sub(/\/[^\/]*$/, "", dir)) dir = ""
      n = split(line, a, " ")
      tot[dir] += a[n-1]; if (a[n]+0 > 0) cov[dir] += a[n-1]
    }
    END {
      for (d in tot) if (tot[d] > 0)
        printf "./%s%s %.1f\n", d, (d == "" ? "" : "/"), 100*cov[d]/tot[d]
    }
  ' "$COVERPROFILE" | LC_ALL=C sort > "$profdir/dirs.txt"
  measured=$'\n'"$(cat "$profdir/dirs.txt")"$'\n'
fi
if [ "${GOFASTR_TEST_ALL:-}" != "1" ]; then
  if [ -n "$affected_file" ]; then
    affected=$(cat "$affected_file")
  else
    affected=$(go run ./cmd/affected -format dir)
  fi
  affected=$'\n'"$affected"$'\n'
fi
skipped=0
is_affected() {
  [ "${GOFASTR_TEST_ALL:-}" = "1" ] && return 0
  [[ "$affected" == *$'\n'"${1%/}"$'\n'* ]]
}

# slice_profile PKG → path to the rows of $COVERPROFILE whose file sits
# directly in PKG; returns 1 when there are none.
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

# profile_for PKG → path to a profile from running PKG's suite once.
profile_for() {
  local pkg="$1"
  local key
  key=$(echo "$pkg" | tr -c 'A-Za-z0-9' '_')
  local prof="$profdir/$key.out"
  if [ ! -f "$prof" ]; then
    if ! go test -coverprofile="$prof" "$pkg" >"$profdir/$key.log" 2>&1 </dev/null; then
      # To stderr: stdout is the caller's $(...). The partial profile go
      # writes for a failed run is removed so no bucket reads it.
      cat "$profdir/$key.log" >&2
      rm -f "$prof"
      return 1
    fi
  fi
  echo "$prof"
}

# bucket_cov PROFILE FILTER → covered statements over total, in percent,
# for the rows FILTER keeps.
bucket_cov() {
  local prof="$1" filter="$2"
  awk -v filter="$filter" '
    NR==1 { next }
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

# verdict COV FLOOR → "below|ok|stale <coverage - SLACK> <1 if that is above FLOOR>", compared in tenths.
verdict() {
  awk -v c="$1" -v f="$2" -v s="$SLACK" -v st="$STALE" 'BEGIN {
    c10 = int(c*10 + 0.5); f10 = int(f*10 + 0.5); w10 = c10 - int(s*10 + 0.5)
    v = (c10 < f10) ? "below" : (c10 - f10 >= int(st*10 + 0.5)) ? "stale" : "ok"
    printf "%s %.1f %d", v, w10 / 10, (w10 > f10)
  }'
}

fail=0
listed=$'\n'
while read -r pkg floor filter; do
  case "$pkg" in ''|'#'*) continue ;; esac
  listed="$listed$pkg"$'\n'
  label="$pkg"
  [ -n "$filter" ] && label="$pkg [$filter]"
  if [ ! -d "$pkg" ]; then
    if [ "$rebaseline" = 1 ]; then
      echo "drop  $label — the package is gone"; echo "$pkg" >> "$profdir/drops.txt"
    else
      echo "FAIL  $label — the package is gone; delete its row"; fail=1
    fi
    continue
  fi
  if ! is_affected "$pkg"; then
    skipped=$((skipped + 1))
    continue
  fi

  if [ -n "${COVERPROFILE:-}" ]; then
    rest="${measured#*$'\n'"$pkg "}"
    if [ "$rest" = "$measured" ]; then
      echo "FAIL  $label — affected, but no statements in COVERPROFILE (was the package tested, or excluded from the sweep?)"; fail=1
      continue
    fi
    cov="${rest%%$'\n'*}"
    if [ -n "$filter" ]; then
      prof=$(slice_profile "$pkg")
      cov=$(bucket_cov "$prof" "$filter")
    fi
  elif [ -z "$filter" ]; then
    if ! out=$(go test -cover "$pkg" 2>&1 </dev/null); then
      echo "$out"; echo "FAIL  $label — tests failed (no coverage measurement)"; fail=1; continue
    fi
    cov=$(echo "$out" | grep -Eo 'coverage: [0-9.]+%' | tail -1 | grep -Eo '[0-9.]+') || true
  else
    if ! prof=$(profile_for "$pkg"); then
      echo "FAIL  $label — tests failed (no coverage measurement)"; fail=1; continue
    fi
    cov=$(bucket_cov "$prof" "$filter")
  fi

  if [ -z "$cov" ] || [ "$cov" = "NA" ]; then
    echo "FAIL  $label — could not compute a coverage percentage"; fail=1; continue
  fi
  read -r state want higher <<< "$(verdict "$cov" "$floor")"
  if [ "$state" = below ]; then
    echo "FAIL  $label — coverage ${cov}% is below floor ${floor}%"; fail=1
  elif [ "$rebaseline" = 1 ] && [ "$higher" = 1 ]; then
    echo "raise $label — floor ${floor}% -> ${want}% (coverage ${cov}%)"
    printf '%s\t%s\t%s\n' "$pkg" "$filter" "$want" >> "$profdir/raises.txt"
  elif [ "$state" = stale ]; then
    echo "FAIL  $label — floor ${floor}% is stale: coverage is ${cov}%, raise the floor to ${want}"; fail=1
  else
    echo "ok    $label — ${cov}% (floor ${floor}%)"
  fi
done < "$TABLE"

# A package in the profile with no row holds the default floor.
if [ -n "${COVERPROFILE:-}" ]; then
  while read -r pkg cov; do
    [ -z "$pkg" ] && continue
    [[ "$listed" == *$'\n'"$pkg"$'\n'* ]] && continue
    [[ "$pkg" =~ $EXEMPT ]] && continue
    is_affected "$pkg" || continue
    read -r state want _ <<< "$(verdict "$cov" "$DEFAULT")"
    if [ "$state" = below ]; then
      echo "FAIL  $pkg — no row, and coverage ${cov}% is below the default floor ${DEFAULT}%"; fail=1
    elif [ "$rebaseline" = 1 ]; then
      echo "add   $pkg — floor ${want}% (coverage ${cov}%)"
      echo "$pkg $want" >> "$profdir/adds.txt"
    else
      echo "ok    $pkg — ${cov}% (no row: default floor ${DEFAULT}%)"
    fi
  done < "$profdir/dirs.txt"
fi

if [ "$rebaseline" = 1 ]; then
  awk -v raises="$profdir/raises.txt" -v drops="$profdir/drops.txt" '
    BEGIN {
      while ((getline l < raises) > 0) { split(l, a, "\t"); up[a[1] "\t" a[2]] = a[3] }
      while ((getline l < drops) > 0) gone[l] = 1
    }
    /^#/ { print; next }
    NF == 0 || ($1 in gone) { next }
    { key = $1 "\t" $3; if (key in up) $2 = up[key]; print }
  ' "$TABLE" | cat - "$profdir/adds.txt" > "$profdir/table.txt"
  { grep '^#' "$profdir/table.txt" || true; { grep -v '^#' "$profdir/table.txt" || true; } | LC_ALL=C sort; } > "$TABLE"
  echo "Wrote $TABLE: $(wc -l < "$profdir/raises.txt" | tr -d ' ') raised, $(wc -l < "$profdir/adds.txt" | tr -d ' ') added, $(wc -l < "$profdir/drops.txt" | tr -d ' ') dropped."
fi

if [ "$fail" -ne 0 ]; then
  echo
  echo "Coverage floor violated. Restore the lost tests, or cover the new"
  echo "code. A stale floor is raised by scripts/coverage-floors.sh --rebaseline;"
  echo "a floor is lowered only by hand, with the reason in the commit."
  if [ -z "${COVERPROFILE:-}" ] && [ -z "${TEST_POSTGRES_DSN:-}" ]; then
    echo "TEST_POSTGRES_DSN is unset: the Postgres suites skipped, so their"
    echo "packages measure lower here than in CI (make postgres-up)."
  fi
  exit 1
fi
if [ "$skipped" -gt 0 ]; then
  echo "All affected coverage floors hold ($skipped unaffected floor(s) skipped; GOFASTR_TEST_ALL=1 checks every floor)."
else
  echo "All coverage floors hold."
fi
