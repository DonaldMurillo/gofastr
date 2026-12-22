#!/bin/sh
# Build the app and run every browser check, side by side. Needs playwright and
# @modelcontextprotocol/sdk on NODE_PATH.
cd "$(dirname "$0")/.." || exit 1
CGO_ENABLED=0 go build -o bin/fieldops . || exit 1
logs=$(mktemp -d); failed=0; pids=""
for f in e2e/level*.mjs; do
  node "$f" > "$logs/$(basename "$f" .mjs)" 2>&1 &
  pids="$pids $!"
done
for p in $pids; do wait "$p" || failed=1; done
cat "$logs"/*; rm -r "$logs"; exit $failed
