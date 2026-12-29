#!/usr/bin/env bash
# merge-test-shards.sh combines outputs uploaded by the CI test-shards matrix:
#   1. Merges non-empty cover.out files into a single Go coverprofile.
#   2. Set-unions .gofastr/axe-coverage.json and .gofastr/semantic-coverage.json
#      into the target coverage manifest directory.
#   3. When --merge-go-cache is passed (main branch only), unpacks each shard's
#      go-build-delta.tar into GOCACHE with current mtimes and refreshes mtime
#      on every entry listed in replayed.txt so go-cache-prune.sh retains the
#      union of everything any shard read or wrote.
#
# Usage:
#   scripts/merge-test-shards.sh <shards-dir> <out-coverprofile> <cov-manifest-dir> [--merge-go-cache <go-build-dir>]
set -euo pipefail

if [ $# -lt 3 ]; then
  echo "usage: $0 <shards-dir> <out-coverprofile> <cov-manifest-dir> [--merge-go-cache <go-build-dir>]" >&2
  exit 2
fi

shards_dir=$1
out_cover=$2
cov_dir=$3
shift 3

merge_cache=0
go_cache_dir=""
if [ "${1:-}" = "--merge-go-cache" ]; then
  merge_cache=1
  go_cache_dir=${2:?missing <go-build-dir> after --merge-go-cache}
  shift 2
fi

if [ ! -d "$shards_dir" ]; then
  echo "merge-test-shards: shards dir not found: $shards_dir" >&2
  exit 1
fi

# 1. Merge cover.out files and JSON coverage manifests deterministically.
python3 - "$shards_dir" "$out_cover" "$cov_dir" <<'PY'
import glob
import json
import os
import sys

shards_dir, out_cover, cov_dir = sys.argv[1], sys.argv[2], sys.argv[3]
shard_dirs = sorted(d for d in glob.glob(os.path.join(shards_dir, "*")) if os.path.isdir(d))

# --- Coverprofile merge ---
mode = None
lines = []
cover_files = 0
for sd in shard_dirs:
    cp = os.path.join(sd, "cover.out")
    if not os.path.isfile(cp) or os.path.getsize(cp) == 0:
        continue
    with open(cp, "r", encoding="utf-8") as f:
        header = f.readline()
        if not header.startswith("mode: "):
            sys.stderr.write(f"merge-test-shards: invalid cover header in {cp}: {header!r}\n")
            sys.exit(1)
        if mode is None:
            mode = header
        elif header != mode:
            sys.stderr.write(f"merge-test-shards: cover mode mismatch in {cp}: {header!r} vs {mode!r}\n")
            sys.exit(1)
        cover_files += 1
        for line in f:
            if line.strip():
                lines.append(line if line.endswith("\n") else line + "\n")

if mode is not None:
    os.makedirs(os.path.dirname(os.path.abspath(out_cover)), exist_ok=True)
    with open(out_cover, "w", encoding="utf-8") as f:
        f.write(mode)
        f.writelines(lines)
    print(f"merge-test-shards: merged {cover_files} coverprofile(s), {len(lines)} block(s) -> {out_cover}")
else:
    print("merge-test-shards: no shard coverprofiles produced (0 packages tested)")


def load_json(path):
    if not os.path.isfile(path):
        return None
    with open(path, "r", encoding="utf-8") as f:
        return json.load(f)


def write_json(path, obj):
    os.makedirs(os.path.dirname(path), exist_ok=True)
    with open(path, "w", encoding="utf-8") as f:
        json.dump(obj, f, indent=2, sort_keys=False)
        f.write("\n")


# --- Axe coverage manifest union ---
axe_rel = os.path.join(".gofastr", "axe-coverage.json")
axe_sources = [os.path.join(cov_dir, axe_rel)] + [
    os.path.join(sd, "gofastr-coverage", axe_rel) for sd in shard_dirs
]
axe_pages = {}
axe_version = 1
axe_found = False
for p in axe_sources:
    data = load_json(p)
    if not data:
        continue
    axe_found = True
    version = int(data.get("version", 1))
    if version < axe_version:
        continue
    if version > axe_version:
        axe_pages.clear()
        axe_version = version
    for page, schemes in (data.get("pages") or {}).items():
        axe_pages.setdefault(page, set()).update(schemes or [])
if axe_found:
    merged_axe = {
        "version": axe_version,
        "pages": {k: sorted(v) for k, v in sorted(axe_pages.items())},
    }
    write_json(os.path.join(cov_dir, axe_rel), merged_axe)
    print(f"merge-test-shards: merged axe-coverage.json ({len(axe_pages)} pages)")

# --- Semantic coverage manifest union (matches framework/semcov.mergeManifests) ---
sem_rel = os.path.join(".gofastr", "semantic-coverage.json")
sem_sources = [os.path.join(cov_dir, sem_rel)] + [
    os.path.join(sd, "gofastr-coverage", sem_rel) for sd in shard_dirs
]
sem_version = 1
routes, entities, hooks = {}, {}, {}
perms, events, roles = set(), set(), set()
sem_found = False
for p in sem_sources:
    data = load_json(p)
    if not data:
        continue
    sem_found = True
    sem_version = max(sem_version, int(data.get("version", 1)))
    for k, vals in (data.get("routes") or {}).items():
        routes.setdefault(k, set()).update(vals or [])
    for k, vals in (data.get("entities") or {}).items():
        entities.setdefault(k, set()).update(vals or [])
    for k, vals in (data.get("hooks") or {}).items():
        hooks.setdefault(k, set()).update(vals or [])
    perms.update(data.get("permissions") or [])
    events.update(data.get("events") or [])
    roles.update(data.get("roles") or [])
if sem_found:
    merged_sem = {
        "version": sem_version,
        "routes": {k: sorted(v) for k, v in sorted(routes.items())},
        "permissions": sorted(perms),
        "entities": {k: sorted(v) for k, v in sorted(entities.items())},
    }
    if hooks:
        merged_sem["hooks"] = {k: sorted(v) for k, v in sorted(hooks.items())}
    if events:
        merged_sem["events"] = sorted(events)
    if roles:
        merged_sem["roles"] = sorted(roles)
    write_json(os.path.join(cov_dir, sem_rel), merged_sem)
    print(f"merge-test-shards: merged semantic-coverage.json ({len(routes)} routes, {len(entities)} entities)")
PY

# 2. Merge Go build/test cache deltas and touch replayed entries (main only).
if [ "$merge_cache" -eq 1 ]; then
  mkdir -p "$go_cache_dir"
  extracted=0
  for sd in "$shards_dir"/*; do
    [ -d "$sd" ] || continue
    if [ -s "$sd/go-build-delta.tar" ]; then
      # -m gives every extracted cache object the current mtime so
      # go-cache-prune.sh keeps it past the aged marker.
      tar -C "$go_cache_dir" -xmf "$sd/go-build-delta.tar"
      extracted=$((extracted + 1))
    fi
  done
  touched=$(python3 - "$shards_dir" "$go_cache_dir" <<'PY'
import glob
import os
import sys

shards_dir, go_cache_dir = sys.argv[1], sys.argv[2]
count = 0
for sd in sorted(glob.glob(os.path.join(shards_dir, "*"))):
    rp = os.path.join(sd, "replayed.txt")
    if not os.path.isfile(rp):
        continue
    with open(rp, "r", encoding="utf-8") as f:
        for line in f:
            rel = line.strip()
            if not rel:
                continue
            target = os.path.join(go_cache_dir, rel)
            if os.path.exists(target):
                os.utime(target, None)
                count += 1
print(count)
PY
  )
  echo "merge-test-shards: merged $extracted go-build delta archive(s), refreshed $touched replayed entry mtime(s)"
fi
