#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/.." && pwd)"
SMOKE_SCRIPT="${REPO_ROOT}/scripts/smoke-milvus-seed.sh"
MAKEFILE="${REPO_ROOT}/Makefile"

if [[ ! -f "${SMOKE_SCRIPT}" ]]; then
  echo "missing Milvus seed smoke script: ${SMOKE_SCRIPT}" >&2
  exit 1
fi

bash -n "${SMOKE_SCRIPT}"

if ! make -C "${REPO_ROOT}" -n smoke-milvus-seed >/tmp/vdb-guardian-milvus-seed-make.out; then
  cat /tmp/vdb-guardian-milvus-seed-make.out >&2
  exit 1
fi
if ! grep -q 'scripts/smoke-milvus-seed.sh' /tmp/vdb-guardian-milvus-seed-make.out; then
  echo "Makefile target must invoke scripts/smoke-milvus-seed.sh" >&2
  cat /tmp/vdb-guardian-milvus-seed-make.out >&2
  exit 1
fi

for required in \
  'testdata/migration/synthetic-small.json' \
  'VDB_GUARDIAN_MILVUS_PORT' \
  'EXPECTED_RECORDS="${VDBG_SMOKE_EXPECTED_RECORDS:-100}"' \
  'EXPECTED_DIMENSION="${VDBG_SMOKE_EXPECTED_DIMENSION:-8}"' \
  'EXPECTED_QUERIES="${VDBG_SMOKE_EXPECTED_QUERIES:-10}"' \
  '--expand-k 5' \
  'seed-milvus recreates the selected local collection' \
  'artifact_permissions=pass' \
  'secret_scan_artifacts()' \
  'grep -RIlE' \
  'secret_scan=pass' \
  'fingerprint_queries=10' \
  'milvus_seed_search_artifact=pass' \
  'connection_details=[REDACTED]'
do
  if ! grep -Fq -- "${required}" "${SMOKE_SCRIPT}"; then
    echo "Milvus seed smoke script missing required marker: ${required}" >&2
    exit 1
  fi
done

if grep -Fq 'docker compose down -v' "${SMOKE_SCRIPT}"; then
  echo "Milvus seed smoke script must not delete Docker volumes" >&2
  exit 1
fi

if grep -Fq 'pgvector_connection_url=[REDACTED]' "${SMOKE_SCRIPT}"; then
  echo "Milvus seed smoke script must not use pgvector-specific redaction marker" >&2
  exit 1
fi

if ! grep -Fq 'smoke-milvus-seed' "${MAKEFILE}"; then
  echo "Makefile PHONY list must include smoke-milvus-seed" >&2
  exit 1
fi

echo "smoke-milvus-seed static contract ok"
