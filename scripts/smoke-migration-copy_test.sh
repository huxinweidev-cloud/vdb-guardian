#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/.." && pwd)"
SMOKE_SCRIPT="${REPO_ROOT}/scripts/smoke-migration-copy.sh"
MAKEFILE="${REPO_ROOT}/Makefile"

if [[ ! -f "${SMOKE_SCRIPT}" ]]; then
  echo "missing COPY smoke script: ${SMOKE_SCRIPT}" >&2
  exit 1
fi

bash -n "${SMOKE_SCRIPT}"

if ! make -C "${REPO_ROOT}" -n smoke-migration-copy >/tmp/vdb-guardian-copy-make.out; then
  cat /tmp/vdb-guardian-copy-make.out >&2
  exit 1
fi
if ! grep -q 'scripts/smoke-migration-copy.sh' /tmp/vdb-guardian-copy-make.out; then
  echo "Makefile target must invoke scripts/smoke-migration-copy.sh" >&2
  cat /tmp/vdb-guardian-copy-make.out >&2
  exit 1
fi

for required in \
  'COLLECTION="${VDBG_SMOKE_COLLECTION:-items_copy_smoke}"' \
  'TARGET_TABLE="${VDBG_SMOKE_TARGET_TABLE:-items_copy_smoke}"' \
  'testdata/migration/synthetic-small.json' \
  'EXPECTED_RECORDS="${VDBG_SMOKE_EXPECTED_RECORDS:-100}"' \
  '--pgvector-write-mode copy' \
  'pgvector_connection_url=[REDACTED]'
do
  if ! grep -Fq -- "${required}" "${SMOKE_SCRIPT}"; then
    echo "copy smoke script missing required marker: ${required}" >&2
    exit 1
  fi
done

if grep -Eq 'VDBG_SMOKE_(COLLECTION|TARGET_TABLE):-items}' "${SMOKE_SCRIPT}"; then
  echo "copy smoke defaults must not reuse shared items collection/table" >&2
  exit 1
fi

if grep -A1 '^smoke-migration-copy:' "${MAKEFILE}" | grep -q 'complex'; then
  echo "smoke-migration-copy target must stay non-complex" >&2
  exit 1
fi

echo "smoke-migration-copy static contract ok"
