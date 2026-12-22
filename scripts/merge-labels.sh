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

labels() { gh api "repos/$REPO/issues/$PR/labels?per_page=100" --jq '.[].name'; }
post() {
  gh api -X POST "repos/$REPO/statuses/$SHA" -f context="merge labels" \
    -f state="$1" -f description="$2" >/dev/null
  echo "$1: $2"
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
  have=$(labels)
  if grep -qxF "$READY" <<<"$have"; then
    gh api -X DELETE "repos/$REPO/issues/$PR/labels/$READY" >/dev/null
  fi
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
