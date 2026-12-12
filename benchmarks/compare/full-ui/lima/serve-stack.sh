#!/usr/bin/env bash
# Runs inside the constrained 1 vCPU / 1 GiB Lima VM to build and start one full-ui stack.
# Usage: serve-stack.sh <gofastr|htmx|nextjs|astro> <build|start|stop>
set -euo pipefail

STACK="${1:?stack required: gofastr|htmx|nextjs|astro}"
ACTION="${2:?action required: build|start|stop}"
case "${STACK}" in
  gofastr|htmx|nextjs|astro) ;;
  *)
    echo "unknown stack: ${STACK}" >&2
    exit 2
    ;;
esac
case "${ACTION}" in
  build|start|stop) ;;
  *)
    echo "unknown action: ${ACTION}" >&2
    exit 2
    ;;
esac
WORKDIR="/var/tmp/pulsebench-fullui"
PIDFILE="${WORKDIR}/server.pid"
METAFILE="${WORKDIR}/${STACK}.build.json"

mkdir -p "${WORKDIR}"

stop_server() {
  if [[ -f "${PIDFILE}" ]]; then
    pid="$(cat "${PIDFILE}")"
    if kill -0 "${pid}" 2>/dev/null; then
      kill "${pid}" || true
      for _ in $(seq 1 30); do
        kill -0 "${pid}" 2>/dev/null || break
        sleep 0.1
      done
      kill -9 "${pid}" 2>/dev/null || true
    fi
    rm -f "${PIDFILE}"
  fi
}

case "${ACTION}" in
  stop)
    stop_server
    ;;
  build)
    stop_server
    rm -rf "${WORKDIR}/${STACK}"
    mkdir -p "${WORKDIR}/${STACK}"
    t0=$(date +%s%3N)
    case "${STACK}" in
      gofastr)
        (cd /workspace/benchmarks/compare/full-ui/apps/gofastr && CGO_ENABLED=0 go build -ldflags="-s -w" -o "${WORKDIR}/gofastr/server" .)
        artifact_bytes=$(stat -c %s "${WORKDIR}/gofastr/server")
        ;;
      htmx)
        cp -a /workspace/benchmarks/compare/full-ui/apps/htmx/. "${WORKDIR}/htmx/"
        (cd "${WORKDIR}/htmx" && npm install --no-audit --no-fund && mkdir -p static && npx tailwindcss -i ./src/input.css -o ./static/app.css --minify && cp node_modules/htmx.org/dist/htmx.min.js static/htmx.min.js && cp node_modules/@alpinejs/focus/dist/cdn.min.js static/alpine-focus.min.js && cp node_modules/alpinejs/dist/cdn.min.js static/alpine.min.js && CGO_ENABLED=0 go build -ldflags="-s -w" -o "${WORKDIR}/htmx/server" .)
        artifact_bytes=$(( $(stat -c %s "${WORKDIR}/htmx/server") + $(du -sb "${WORKDIR}/htmx/static" | cut -f1) ))
        ;;
      nextjs)
        cp -a /workspace/benchmarks/compare/full-ui/apps/nextjs/. "${WORKDIR}/nextjs/"
        (cd "${WORKDIR}/nextjs" && npm install --no-audit --no-fund && NEXT_TELEMETRY_DISABLED=1 NODE_ENV=production npm run build)
        artifact_bytes=$(du -sb "${WORKDIR}/nextjs/.next/standalone" "${WORKDIR}/nextjs/.next/static" | awk '{s+=$1} END {print s}')
        ;;
      astro)
        cp -a /workspace/benchmarks/compare/full-ui/apps/astro/. "${WORKDIR}/astro/"
        (cd "${WORKDIR}/astro" && npm install --no-audit --no-fund && ASTRO_TELEMETRY_DISABLED=1 npm run build)
        artifact_bytes=$(du -sb "${WORKDIR}/astro/dist" "${WORKDIR}/astro/node_modules" | awk '{s+=$1} END {print s}')
        ;;
      *)
        echo "unknown stack: ${STACK}" >&2
        exit 2
        ;;
    esac
    t1=$(date +%s%3N)
    build_ms=$((t1 - t0))
    cat > "${METAFILE}" <<EOF
{"stack":"${STACK}","build_ms":${build_ms},"artifact_bytes":${artifact_bytes}}
EOF
    cat "${METAFILE}"
    ;;
  start)
    stop_server
    export PORT=18080
    export BENCH_STATS=1
    case "${STACK}" in
      gofastr)
        export GOFASTR_ISOLATION=off
        nohup "${WORKDIR}/gofastr/server" > "${WORKDIR}/gofastr.log" 2>&1 &
        ;;
      htmx)
        export STATIC_DIR="${WORKDIR}/htmx/static"
        nohup "${WORKDIR}/htmx/server" > "${WORKDIR}/htmx.log" 2>&1 &
        ;;
      nextjs)
        export NODE_ENV=production
        export HOSTNAME=0.0.0.0
        cp -r "${WORKDIR}/nextjs/.next/static" "${WORKDIR}/nextjs/.next/standalone/.next/static" 2>/dev/null || true
        nohup node "${WORKDIR}/nextjs/.next/standalone/server.js" > "${WORKDIR}/nextjs.log" 2>&1 &
        ;;
      astro)
        export NODE_ENV=production
        (cd "${WORKDIR}/astro" && exec nohup node server.mjs) > "${WORKDIR}/astro.log" 2>&1 < /dev/null &
        ;;
    esac
    echo $! > "${PIDFILE}"
    ;;
  *)
    echo "unknown action: ${ACTION}" >&2
    exit 2
    ;;
esac
