#!/bin/bash
# Level 9, the part that runs without a server or a domain: a production build
# serves HTTPS with a verified certificate, and data, uploads, sessions and
# agent tokens survive a redeploy. The certificate comes from a throwaway CA.
set -euo pipefail
cd "$(dirname "$0")/.."
dir=$(mktemp -d); pid=
trap 'kill $pid 2>/dev/null || true; rm -rf "$dir"' EXIT
mkdir -p "$dir/data" "$dir/tls"
quiet() { "$@" >"$dir/log.tool" 2>&1 || { cat "$dir/log.tool"; exit 1; }; }
quiet openssl req -x509 -newkey rsa:2048 -nodes -days 2 -subj "/CN=FieldOps test CA" -keyout "$dir/tls/ca.key" -out "$dir/tls/ca.pem"
quiet openssl req -newkey rsa:2048 -nodes -subj "/CN=fieldops.test" -keyout "$dir/tls/key.pem" -out "$dir/tls/csr.pem"
printf 'subjectAltName=DNS:fieldops.test,DNS:localhost\n' >"$dir/tls/ext"
quiet openssl x509 -req -days 2 -in "$dir/tls/csr.pem" -CA "$dir/tls/ca.pem" -CAkey "$dir/tls/ca.key" -CAcreateserial -extfile "$dir/tls/ext" -out "$dir/tls/cert.pem"
export GOFASTR_ENV=production GOFASTR_REPLICAS=1 GOFASTR_DISK=persistent PORT=127.0.0.1:8443
export DATABASE_URL=file:fieldops.db UPLOAD_DIR=uploads TLS_CERT_FILE=$dir/tls/cert.pem TLS_KEY_FILE=$dir/tls/key.pem
export JWT_SECRET=$(openssl rand -hex 32) GOFASTR_SECRET=$(openssl rand -hex 32)
get() { curl -s -m 5 --noproxy '*' --cacert "$dir/tls/ca.pem" --resolve fieldops.test:8443:127.0.0.1 "$@"; }

release() { # build a release, stop the old one, start the new one
  quiet env CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X main.release=$1" -o "$dir/app-$1" .
  if [ -n "$pid" ]; then kill "$pid"; wait "$pid" || true; fi
  (cd "$dir/data" && exec "$dir/app-$1") >"$dir/log.$1" 2>&1 & pid=$!
  for _ in $(seq 100); do get -f https://fieldops.test:8443/healthz >/dev/null && return; sleep 0.1; done
  cat "$dir/log.$1"; exit 1
}

release 1
get -f -o /dev/null https://fieldops.test:8443/ && echo "PASS  HTTPS with a certificate that verifies for fieldops.test"
curl -s -m 5 --noproxy '*' https://localhost:8443/ >/dev/null 2>&1 && { echo "FAIL  an unknown CA was trusted"; exit 1; }
export BASE=https://localhost:8443 NODE_EXTRA_CA_CERTS=$dir/tls/ca.pem INSECURE=1 STATE=$dir/state.json
node e2e/redeploy.js before
release 2
node e2e/redeploy.js after
grep -aiE 'panic|"level":"ERROR"' "$dir"/log.[12] && exit 1 || true
# LEVELS="1 2 3" also runs those levels' checks on this production build, each on
# a fresh instance: the sign-in limits are per address and stay on.
checks=() apps=()
trap 'kill $pid "${apps[@]}" 2>/dev/null || true; rm -rf "$dir"' EXIT
for n in ${LEVELS:-}; do
  mkdir -p "$dir/data$n"
  (cd "$dir/data$n" && PORT=127.0.0.1:$((8450 + n)) exec "$dir/app-2") >"$dir/log.level$n" 2>&1 & apps+=($!)
done
for n in ${LEVELS:-}; do
  export BASE=https://localhost:$((8450 + n))
  for _ in $(seq 100); do get -f "$BASE/healthz" >/dev/null && break; sleep 0.1; done
  node "e2e/level$n.js" >"$dir/level$n" & checks+=($!)
done
failed=0
for c in "${checks[@]}"; do wait "$c" || failed=1; done
for n in ${LEVELS:-}; do echo "level $n on the production build: $(grep -c ^PASS "$dir/level$n") passed"; grep -v ^PASS "$dir/level$n"; done
exit $failed
