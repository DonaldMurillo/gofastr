#!/usr/bin/env bash
# Runs inside the constrained Lima VM to build and start one stack cleanly.
# Usage: serve-stack.sh <gofastr|htmx|nextjs> <build|start|stop>
set -euo pipefail

STACK="${1:?stack required: gofastr|htmx|nextjs}"
ACTION="${2:?action required: build|start|stop}"
case "${STACK}" in
  gofastr|htmx|nextjs) ;;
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
WORKDIR="/var/tmp/pulsebench"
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
        (cd /workspace/benchmarks/compare/apps/gofastr && CGO_ENABLED=0 go build -ldflags="-s -w" -o "${WORKDIR}/gofastr/server" .)
        artifact_bytes=$(stat -c %s "${WORKDIR}/gofastr/server")
        ;;
      htmx)
        (cd /workspace/benchmarks/compare/apps/htmx && CGO_ENABLED=0 go build -ldflags="-s -w" -o "${WORKDIR}/htmx/server" .)
        cp /opt/pulsebench/htmx.min.js "${WORKDIR}/htmx/htmx.min.js"
        bin_bytes=$(stat -c %s "${WORKDIR}/htmx/server")
        htmx_bytes=$(stat -c %s "${WORKDIR}/htmx/htmx.min.js")
        artifact_bytes=$((bin_bytes + htmx_bytes))
        ;;
      nextjs)
        cp -a /workspace/benchmarks/compare/apps/nextjs/. "${WORKDIR}/nextjs/"
        (cd "${WORKDIR}/nextjs" && npm install --no-audit --no-fund && NODE_ENV=production npm run build)
        artifact_bytes=$(du -sb "${WORKDIR}/nextjs/.next/standalone" "${WORKDIR}/nextjs/.next/static" | awk '{s+=$1} END {print s}')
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
        export HTMX_JS_PATH="${WORKDIR}/htmx/htmx.min.js"
        nohup "${WORKDIR}/htmx/server" > "${WORKDIR}/htmx.log" 2>&1 &
        ;;
      nextjs)
        export NODE_ENV=production
        export HOSTNAME=0.0.0.0
        cp -r "${WORKDIR}/nextjs/.next/static" "${WORKDIR}/nextjs/.next/standalone/.next/static" 2>/dev/null || true
        nohup node "${WORKDIR}/nextjs/.next/standalone/server.js" > "${WORKDIR}/nextjs.log" 2>&1 &
        ;;
    esac
    echo $! > "${PIDFILE}"
    ;;
  *)
    echo "unknown action: ${ACTION}" >&2
    exit 2
    ;;
esac
