#!/usr/bin/env bash
# review-nudge.sh
#
# Stop hook for coding agents: reads the event on stdin and, once for each
# pushed commit, sends the agent back when its branch's pull request is green
# and still lacks ready-to-merge, the label that starts the GoFastr Agent
# Review. cmd/mergegate -stop decides. A check that cannot run says nothing:
# this hook reminds, and scripts/merge-gate.sh is what refuses a merge.
set -uo pipefail

payload=$(cat)
cd "$(dirname "$0")/.." || exit 0
GOWORK=off go run ./cmd/mergegate -stop <<<"$payload" 2>/dev/null || true
