#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/.." && pwd)"
SMOKE_SCRIPT="${REPO_ROOT}/scripts/smoke-migration-copy-complex.sh"
MAKEFILE="${REPO_ROOT}/Makefile"

if [[ ! -f "${SMOKE_SCRIPT}" ]]; then
  echo "missing complex COPY smoke script: ${SMOKE_SCRIPT}" >&2
  exit 1
fi

bash -n "${SMOKE_SCRIPT}"

if ! make -C "${REPO_ROOT}" -n smoke-migration-copy-complex >/tmp/vdb-guardian-copy-complex-make.out; then
  cat /tmp/vdb-guardian-copy-complex-make.out >&2
  exit 1
fi
if ! grep -q 'scripts/smoke-migration-copy-complex.sh' /tmp/vdb-guardian-copy-complex-make.out; then
  echo "Makefile target must invoke scripts/smoke-migration-copy-complex.sh" >&2
  cat /tmp/vdb-guardian-copy-complex-make.out >&2
  exit 1
fi

if grep -A1 '^smoke-migration-copy:' "${MAKEFILE}" | grep -q 'complex'; then
  echo "fast smoke-migration-copy target must stay unchanged and non-complex" >&2
  exit 1
fi

for required in \
  'testdata/migration/synthetic-complex.json' \
  '"source_field": "title"' '"target_column": "item_title"' \
  '"source_field": "price"' '"target_column": "price_amount"' \
  '"source_field": "quantity"' '"target_column": "stock_count"' \
  '"source_field": "active"' '"target_column": "is_active"' \
  '"source_field": "category"' '"target_column": "category_name"' \
  '"source_field": "_milvus_dynamic"' '"target_column": "milvus_dynamic"' \
  '"source_field": "_milvus_partition"' '"target_column": "milvus_partition"' \
  'EXPECTED_RECORDS="${VDBG_SMOKE_EXPECTED_RECORDS:-12}"' \
  '--pgvector-write-mode copy' \
  'pgvector_connection_url=[REDACTED]'
do
  if ! grep -Fq -- "${required}" "${SMOKE_SCRIPT}"; then
    echo "complex smoke script missing required marker: ${required}" >&2
    exit 1
  fi
done

echo "smoke-migration-copy-complex static contract ok"
