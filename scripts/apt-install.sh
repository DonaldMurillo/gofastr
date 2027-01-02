#!/usr/bin/env bash
# Installs apt packages on a CI runner, re-reading the package lists and
# retrying when a mirror answers with no installation candidate.
set -u

for attempt in 1 2 3; do
  if sudo DEBIAN_FRONTEND=noninteractive apt-get \
    -o Acquire::http::Timeout=30 \
    -o Acquire::https::Timeout=30 \
    -o Acquire::Retries=2 \
    -o DPkg::Lock::Timeout=60 \
    update && sudo DEBIAN_FRONTEND=noninteractive apt-get \
    -o Acquire::http::Timeout=30 \
    -o Acquire::https::Timeout=30 \
    -o Acquire::Retries=2 \
    -o DPkg::Lock::Timeout=60 \
    install -y --no-install-recommends "$@"; then
    exit 0
  fi
  [ "$attempt" -lt 3 ] || break
  echo "apt-install: attempt $attempt of 3 failed; retrying in $((attempt * 20))s" >&2
  sleep $((attempt * 20))
done
echo "apt-install: could not install: $*" >&2
exit 1
