#!/bin/sh
# Builds the server and the browser worker, then drives two offline browsers.
# "./run.sh serve" serves the app on http://localhost:8099 instead.
set -e
cd "$(dirname "$0")"
mkdir -p tmp bin
cp "$(go env GOROOT)/lib/wasm/wasm_exec.js" web/
go build -o bin/server ./cmd/server
GOOS=js GOARCH=wasm go build -overlay overlay.json -ldflags='-s -w' -trimpath -o web/app.wasm ./cmd/worker
if [ "$1" = serve ]; then exec bin/server localhost:8099 tmp/serve.db; fi
go test ./sync
node check.cjs
