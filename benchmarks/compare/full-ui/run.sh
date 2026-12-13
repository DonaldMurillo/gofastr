#!/usr/bin/env bash
# PulseBench Full-UI runner: executes GoFastr, HTMX+Alpine+Tailwind, Next.js+Radix+Tailwind,
# and Astro 7 SSR+Islands inside a constrained 1 vCPU / 1 GiB RAM (no swap) Lima VM or Docker
# container, measuring both loopback and throttled 4G Chromium CDP UX/a11y + sustained load.
#
# Usage:
#   ./benchmarks/compare/full-ui/run.sh --runtime lima
#   ./benchmarks/compare/full-ui/run.sh --runtime docker
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
COMPARE_DIR="$(cd "${SCRIPT_DIR}/.." && pwd)"
REPO_ROOT="$(cd "${COMPARE_DIR}/../.." && pwd)"

RUNTIME="docker"
STACKS="gofastr,htmx,nextjs,astro"
CONCURRENCY=16
DURATION="8s"
WARMUP="2s"
BROWSER_RUNS=3
PORT=18080
LIMA_VM="pulsebench"
OUT_DIR=""
LOADGEN_BIN=""
ACTIVE_STACK=""
ACTIVE_CID=""
FORCE=0

cleanup() {
  if [[ -n "${ACTIVE_STACK}" ]]; then
    limactl shell "${LIMA_VM}" bash /workspace/benchmarks/compare/full-ui/lima/serve-stack.sh "${ACTIVE_STACK}" stop >/dev/null 2>&1 || true
    ACTIVE_STACK=""
  fi
  if [[ -n "${ACTIVE_CID}" ]]; then
    docker rm -f "${ACTIVE_CID}" >/dev/null 2>&1 || true
    ACTIVE_CID=""
  fi
  if [[ "${RUNTIME}" == "lima" && -n "${LOADGEN_BIN}" ]]; then
    rm -f "${LOADGEN_BIN}"
    LOADGEN_BIN=""
  fi
}
trap cleanup EXIT

while [[ $# -gt 0 ]]; do
  case "$1" in
    --runtime) RUNTIME="$2"; shift 2 ;;
    --stacks) STACKS="$2"; shift 2 ;;
    --concurrency) CONCURRENCY="$2"; shift 2 ;;
    --duration) DURATION="$2"; shift 2 ;;
    --warmup) WARMUP="$2"; shift 2 ;;
    --browser-runs) BROWSER_RUNS="$2"; shift 2 ;;
    --port) PORT="$2"; shift 2 ;;
    --vm) LIMA_VM="$2"; shift 2 ;;
    --out) OUT_DIR="$2"; shift 2 ;;
    --force) FORCE=1; shift ;;
    *) echo "unknown arg: $1" >&2; exit 2 ;;
  esac
done

case "${RUNTIME}" in
  docker|lima) ;;
  *) echo "unsupported --runtime: ${RUNTIME} (allowed: docker, lima)" >&2; exit 2 ;;
esac

if [[ ! "${PORT}" =~ ^[0-9]+$ ]] || (( PORT < 1 || PORT > 65535 )); then
  echo "invalid --port: ${PORT}" >&2
  exit 2
fi
if [[ "${RUNTIME}" == "lima" && "${PORT}" != "18080" ]]; then
  echo "--port ${PORT} is unsupported with --runtime lima (lima/bench.yaml forwards fixed port 18080)" >&2
  exit 2
fi

IFS=',' read -ra STACK_LIST <<< "${STACKS}"
if [[ ${#STACK_LIST[@]} -eq 0 ]]; then
  echo "no stacks specified" >&2
  exit 2
fi
for stack in "${STACK_LIST[@]}"; do
  case "${stack}" in
    gofastr|htmx|nextjs|astro) ;;
    *) echo "unknown stack: ${stack} (allowed: gofastr, htmx, nextjs, astro)" >&2; exit 2 ;;
  esac
done

TS="$(date -u +%Y%m%dT%H%M%SZ)"
if [[ -z "${OUT_DIR}" ]]; then
  OUT_DIR="${SCRIPT_DIR}/results/${TS}-${RUNTIME}"
fi
if [[ -d "${OUT_DIR}" && "${FORCE:-0}" != "1" ]] && [[ -n "$(ls -A "${OUT_DIR}" 2>/dev/null)" ]]; then
  echo "refusing to reuse non-empty output directory: ${OUT_DIR} (pass a fresh --out or --force)" >&2
  exit 2
fi
mkdir -p "${OUT_DIR}"
OUT_DIR="$(cd "${OUT_DIR}" && pwd)"

if [[ "${RUNTIME}" == "lima" ]]; then
  LOADGEN_BIN="$(mktemp "${OUT_DIR}/loadgen.XXXXXX")"
  (cd "${COMPARE_DIR}/harness/loadgen" && go build -o "${LOADGEN_BIN}" .)
else
  NET_NAME="pulsebench-fullui-net"
  docker network inspect "${NET_NAME}" >/dev/null 2>&1 || docker network create "${NET_NAME}" >/dev/null
  LOADGEN_IMG="pulsebench-loadgen:latest"
  DOCKER_BUILDKIT=1 docker build -f "${COMPARE_DIR}/docker/Dockerfile.loadgen" -t "${LOADGEN_IMG}" "${REPO_ROOT}"
fi

if [[ ! -d "${COMPARE_DIR}/harness/browser/node_modules" ]]; then
  (cd "${COMPARE_DIR}/harness/browser" && npm install --no-audit --no-fund)
fi

STACKS_JSON="$(printf '"%s",' "${STACK_LIST[@]}")"
STACKS_JSON="[${STACKS_JSON%,}]"
GIT_SHA="$(git -C "${REPO_ROOT}" rev-parse --short HEAD 2>/dev/null || echo unknown)"
HOST_INFO="$(uname -srm)"
cat > "${OUT_DIR}/env.json" <<EOF
{
  "timestamp": "$(date -u +%Y-%m-%dT%H:%M:%SZ)",
  "suite": "full-ui",
  "runtime": "${RUNTIME}",
  "constraint": "1 vCPU / 1 GiB RAM (no swap)",
  "stacks": ${STACKS_JSON},
  "concurrency": ${CONCURRENCY},
  "duration": "${DURATION}",
  "warmup": "${WARMUP}",
  "browser_runs": ${BROWSER_RUNS},
  "host": "${HOST_INFO}",
  "git_sha": "${GIT_SHA}"
}
EOF

if [[ "${RUNTIME}" == "lima" ]]; then
  if ! command -v limactl >/dev/null 2>&1; then
    echo "limactl not found. Install Lima (https://lima-vm.io) or use --runtime docker." >&2
    exit 1
  fi
  if ! limactl list -q | grep -qx "${LIMA_VM}"; then
    (cd "${REPO_ROOT}" && limactl start --name="${LIMA_VM}" --param workspace="${REPO_ROOT}" --tty=false "${COMPARE_DIR}/lima/bench.yaml")
  else
    limactl start "${LIMA_VM}" --tty=false >/dev/null 2>&1 || true
  fi
  if [[ ",${STACKS}," == *,astro,* ]] && ! limactl shell "${LIMA_VM}" bash -c 'dpkg --compare-versions "$(node -p process.versions.node)" ge 22.23.4'; then
    echo "Astro requires Node.js 22.23.4 or newer inside ${LIMA_VM}. Upgrade nodejs in the VM or pass --vm with a fresh VM name." >&2
    exit 1
  fi
fi

IFS=',' read -ra STACK_LIST <<< "${STACKS}"
for stack in "${STACK_LIST[@]}"; do
  echo ""
  echo "============================================================"
  echo "  Full-UI Stack: ${stack} (runtime=${RUNTIME}, 1 vCPU / 1 GiB)"
  echo "============================================================"

  if [[ "${RUNTIME}" == "lima" ]]; then
    limactl shell "${LIMA_VM}" bash /workspace/benchmarks/compare/full-ui/lima/serve-stack.sh "${stack}" build \
      | tail -n 1 > "${OUT_DIR}/${stack}.build.json"
    limactl shell "${LIMA_VM}" bash /workspace/benchmarks/compare/full-ui/lima/serve-stack.sh "${stack}" start
    ACTIVE_STACK="${stack}"
  else
    IMG="pulsebench-fullui-${stack}:latest"
    CID_NAME="pulsebench-fullui-${stack}"
    docker rm -f "${CID_NAME}" >/dev/null 2>&1 || true

    t0=$(node -e 'process.stdout.write(String(Date.now()))')
    DOCKER_BUILDKIT=1 docker build --no-cache -f "${SCRIPT_DIR}/docker/Dockerfile.${stack}" -t "${IMG}" "${REPO_ROOT}"
    t1=$(node -e 'process.stdout.write(String(Date.now()))')
    build_ms=$((t1 - t0))

    case "${stack}" in
      gofastr)
        artifact_bytes=$(docker run --rm --entrypoint sh "${IMG}" -c 'stat -c %s /usr/local/bin/pulsebench-fullui-gofastr')
        ;;
      htmx)
        artifact_bytes=$(docker run --rm --entrypoint sh "${IMG}" -c 'echo $(( $(stat -c %s /usr/local/bin/pulsebench-fullui-htmx) + $(du -sb /opt/pulsebench/static | cut -f1) ))')
        ;;
      nextjs|astro)
        artifact_bytes=$(docker run --rm --entrypoint sh "${IMG}" -c 'du -sb /app | cut -f1')
        ;;
    esac
    cat > "${OUT_DIR}/${stack}.build.json" <<EOF
{"stack":"${stack}","build_ms":${build_ms},"artifact_bytes":${artifact_bytes}}
EOF

    docker run -d --name "${CID_NAME}" \
      --network "${NET_NAME}" \
      --cpus=1 \
      --memory=1g \
      --memory-swap=1g \
      -p "127.0.0.1:${PORT}:18080" \
      -e BENCH_STATS=1 \
      -e PORT=18080 \
      "${IMG}" >/dev/null
    ACTIVE_CID="${CID_NAME}"
  fi

  if [[ "${RUNTIME}" == "lima" ]]; then
    "${LOADGEN_BIN}" -base "http://127.0.0.1:${PORT}" -stack "${stack}" -concurrency "${CONCURRENCY}" -duration "${DURATION}" -warmup "${WARMUP}" -out "${OUT_DIR}/${stack}.load.json"
  else
    docker run --rm --network "${NET_NAME}" -v "${OUT_DIR}:/results" "${LOADGEN_IMG}" \
      -base "http://${CID_NAME}:18080" -stack "${stack}" -concurrency "${CONCURRENCY}" -duration "${DURATION}" -warmup "${WARMUP}" -out "/results/${stack}.load.json"
  fi

  node "${SCRIPT_DIR}/harness/browser-full.mjs" --base "http://127.0.0.1:${PORT}" --stack "${stack}" --profile loopback --runs "${BROWSER_RUNS}" --out "${OUT_DIR}/${stack}.browser-loopback.json"
  node "${SCRIPT_DIR}/harness/browser-full.mjs" --base "http://127.0.0.1:${PORT}" --stack "${stack}" --profile mobile4g --runs "${BROWSER_RUNS}" --out "${OUT_DIR}/${stack}.browser-mobile4g.json"

  if [[ "${RUNTIME}" == "lima" ]]; then
    limactl shell "${LIMA_VM}" bash /workspace/benchmarks/compare/full-ui/lima/serve-stack.sh "${stack}" stop || true
    ACTIVE_STACK=""
  else
    docker rm -f "pulsebench-fullui-${stack}" >/dev/null 2>&1 || true
    ACTIVE_CID=""
  fi
done

if [[ "${RUNTIME}" == "lima" && -n "${LOADGEN_BIN}" ]]; then
  rm -f "${LOADGEN_BIN}"
  LOADGEN_BIN=""
fi
if [[ "${RUNTIME}" == "docker" ]]; then
  docker network rm "${NET_NAME}" >/dev/null 2>&1 || true
fi

node "${SCRIPT_DIR}/harness/report-full.mjs" --dir "${OUT_DIR}" --out "${OUT_DIR}/REPORT.md"
echo ""
echo "Done. Report written to: ${OUT_DIR}/REPORT.md"
