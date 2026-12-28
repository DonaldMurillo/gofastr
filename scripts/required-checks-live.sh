#!/usr/bin/env bash
# required-checks-live.sh: compares scripts/release-required-checks.txt with
# the checks GitHub requires before a merge into main. Run it before a
# release, and after a CI job is added or renamed. It only reads: a
# difference is fixed by hand, in main's branch protection or in the list.
#
# Exits 1 naming each check only one side has, or when GitHub does not
# answer. Exits 0 with a notice when gh is absent or has no login.
#
# Usage:  required-checks-live.sh [repo] [manifest]
# Env:    GH_BIN  gh binary (default: gh)
set -euo pipefail
export LC_ALL=C

REPO="${1:-DonaldMurillo/gofastr}"
MANIFEST="${2:-$(dirname "$0")/release-required-checks.txt}"
GH_BIN="${GH_BIN:-gh}"

if ! "$GH_BIN" auth token >/dev/null 2>&1; then
	echo "required checks: skipped, gh is not installed or has no login"
	exit 0
fi

listed="$(sed -e 's/^[[:space:]]*//' -e 's/[[:space:]]*$//' -e '/^#/d' -e '/^$/d' "$MANIFEST" | sort -u)"
if [ -z "$listed" ]; then
	echo "required checks: $MANIFEST lists no checks" >&2
	exit 1
fi
if ! live="$("$GH_BIN" api "repos/$REPO/branches/main" --jq '.protection.required_status_checks.contexts[]?')"; then
	echo "required checks: could not read the protection of main in $REPO" >&2
	exit 1
fi
live="$(printf '%s\n' "$live" | sed '/^$/d' | sort -u)"

lacking="$(comm -23 <(printf '%s\n' "$listed") <(printf '%s\n' "$live"))"
extra="$(comm -13 <(printf '%s\n' "$listed") <(printf '%s\n' "$live") | sed '/^$/d')"
if [ -z "$lacking$extra" ]; then
	echo "required checks: main in $REPO requires the $(printf '%s\n' "$listed" | wc -l | tr -d ' ') checks $MANIFEST lists"
	exit 0
fi
[ -z "$lacking" ] || printf '%s\n' "$lacking" | sed "s/^/required checks: main in ${REPO//\//\\/} does not require: /" >&2
[ -z "$extra" ] || printf '%s\n' "$extra" | sed 's/^/required checks: main requires a check that is not in the list: /' >&2
exit 1
