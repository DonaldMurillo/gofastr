#!/usr/bin/env bash
# merge-labels.sh <pr-number> <head-sha> <event-action>
#
# Posts the "merge labels" commit status: success only while the pull
# request has ready-to-merge and none of the blocking labels, pending
# otherwise. A push takes ready-to-merge off, so the new commit has to be
# marked ready again. Run by .github/workflows/merge-labels.yml.
set -euo pipefail

REPO="${GITHUB_REPOSITORY:?}"
PR="${1:?usage: merge-labels.sh <pr-number> <head-sha> <event-action>}"
SHA="${2:?missing head sha}"
ACTION="${3:?missing event action}"

READY="ready-to-merge"
BLOCKING="agent-working changes-needed needs-owner"

# retry runs a command up to three times and prints the output of the try
# that worked: gh prints the body of a failed response too.
retry() {
  local out
  for _ in 1 2 3; do
    if out=$("$@"); then printf '%s\n' "$out"; return 0; fi
    sleep "${RETRY_DELAY:-2}"
  done
  echo "failed three times: $*" >&2
  return 1
}

labels() { retry gh api "repos/$REPO/issues/$PR/labels?per_page=100" --jq '.[].name'; }
head_commit() { retry gh api "repos/$REPO/pulls/$PR" --jq .head.sha; }

# post sets the status on every commit in TARGETS.
TARGETS="$SHA"
post() {
  local sha
  for sha in $TARGETS; do
    retry gh api -X POST "repos/$REPO/statuses/$sha" -f context="merge labels" \
      -f state="$1" -f description="$2" >/dev/null
  done
  echo "$1: $2"
}

# drop_ready takes the label off, or fails if it is still on after three tries.
drop_ready() {
  local have
  for _ in 1 2 3; do
    have=$(labels)
    if ! grep -qxF "$READY" <<<"$have"; then return 0; fi
    gh api -X DELETE "repos/$REPO/issues/$PR/labels/$READY" >/dev/null || sleep "${RETRY_DELAY:-2}"
  done
  have=$(labels)
  if grep -qxF "$READY" <<<"$have"; then
    echo "could not remove $READY; remove it by hand" >&2
    exit 1
  fi
}

# verdict sets state and why from the labels on the pull request now.
verdict() {
  local have label
  have=$(labels)
  state=pending
  for label in $BLOCKING; do
    if grep -qxF "$label" <<<"$have"; then why="Blocked by the $label label"; return; fi
  done
  if ! grep -qxF "$READY" <<<"$have"; then why="Waiting for the $READY label"; return; fi
  state=success why="Marked $READY"
}

if [ "$ACTION" = synchronize ] || [ "$ACTION" = reopened ]; then
  # A late run for an older push takes the label off a newer commit, so the
  # current head comes first. It turns pending before the label comes off: a
  # failure in between must not leave a success behind.
  head=$(head_commit)
  if [ "$head" != "$SHA" ]; then TARGETS="$head $SHA"; fi
  post pending "Taking $READY off after a push or a reopen"
  drop_ready
  # A push during the removal has a newer head, which lost the label too.
  newer=$(head_commit)
  if [ "$newer" != "$head" ]; then TARGETS="$newer $TARGETS"; fi
fi

# Runs for one pull request can overlap, so read the labels again after each
# post: whichever run posts last then leaves the status matching the labels.
posted=""
for _ in 1 2 3 4 5; do
  verdict
  if [ "$state: $why" = "$posted" ]; then exit 0; fi
  post "$state" "$why"
  posted="$state: $why"
done
echo "the labels kept changing; the status may be out of date" >&2
exit 1
