#!/usr/bin/env bash
# merge-gate.sh [-json]
#
# Pre-tool hook for coding agents: reads the event on stdin and refuses a
# pull request merge that cmd/mergegate finds a reason to hold. A refusal is
# the reason on stderr and exit 2, or a deny decision on stdout with -json.
# A check that cannot run refuses anything that could merge a pull request.
# Without -json, a merge that may go ahead can still print advice for the agent,
# as hook output on stdout with exit 0.
set -uo pipefail

payload=$(cat)
# Most tool calls never mention a merge; let them go without starting Go.
case "$payload" in
  *merge*|*Merge*|*enqueuePullRequest*) ;;
  *) exit 0 ;;
esac

if ! out=$(cd "$(dirname "$0")/.." && GOWORK=off go run ./cmd/mergegate "$@" <<<"$payload"); then
  # A checkout that does not build still needs git merge to be repaired.
  if ! grep -qiE '(^|[^a-z]|\\[nt])(gh|curl)([^a-z]|$)|stack\.sh|merge_pull_request|pull_request_merge|auto_merge' <<<"$payload"; then exit 0; fi
  out="Merge check failed to run, so this command is refused. Run go build ./cmd/mergegate to see why."
  if [ "${1:-}" = -json ]; then out="{\"decision\":\"deny\",\"reason\":\"$out\"}"; fi
fi
if [ -z "$out" ]; then exit 0; fi
case "$out" in
  '{"hookSpecificOutput"'*) printf '%s\n' "$out"; exit 0 ;;
esac
if [ "${1:-}" = -json ]; then printf '%s\n' "$out"; exit 0; fi
printf '%s\n' "$out" >&2
exit 2
