#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
SCRIPT="${ROOT_DIR}/scripts/smoke-pgvector-seed.sh"
MAKEFILE="${ROOT_DIR}/Makefile"

if [[ ! -x "${SCRIPT}" ]]; then
  echo "missing executable ${SCRIPT}" >&2
  exit 1
fi

require_literal() {
  local path="$1"
  local literal="$2"
  if ! grep -Fq -- "${literal}" "${path}"; then
    echo "missing literal in ${path}: ${literal}" >&2
    exit 1
  fi
}

require_absent_literal() {
  local path="$1"
  local literal="$2"
  if grep -Fq -- "${literal}" "${path}"; then
    echo "forbidden literal in ${path}: ${literal}" >&2
    exit 1
  fi
}

require_literal "${MAKEFILE}" "smoke-pgvector-seed:"
require_literal "${MAKEFILE}" "scripts/smoke-pgvector-seed.sh"

require_literal "${SCRIPT}" "testdata/migration/synthetic-small.json"
require_literal "${SCRIPT}" "seed-pgvector"
require_literal "${SCRIPT}" "search-pgvector"
require_literal "${SCRIPT}" "build-pgvector-artifact"
require_literal "${SCRIPT}" "EXPECTED_RECORDS=\"\${VDBG_SMOKE_EXPECTED_RECORDS:-100}\""
require_literal "${SCRIPT}" "DIMENSION=\"\${VDBG_SMOKE_DIMENSION:-8}\""
require_literal "${SCRIPT}" "--expand-k 5"
require_literal "${SCRIPT}" "artifact_permissions=pass"
require_literal "${SCRIPT}" "secret_scan=pass"
require_literal "${SCRIPT}" "pgvector_connection_url=[REDACTED]"
require_literal "${SCRIPT}" "VDB_GUARDIAN_LOCAL_PG_URL"
require_literal "${SCRIPT}" "smoke_pgvector_seed_items"
require_literal "${SCRIPT}" "vdb_guardian_local_password"
require_absent_literal "${SCRIPT}" "postgres://vdb_guardian:***@localhost"
require_absent_literal "${SCRIPT}" "echo \"\${PG_URL}\""

bash -n "${SCRIPT}"
echo "smoke_pgvector_seed_contract=pass"
