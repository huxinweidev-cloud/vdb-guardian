#!/usr/bin/env bash
set -euo pipefail

COMPOSE_FILE="${COMPOSE_FILE:-deployments/docker-compose.migration.yml}"
FIXTURE="${VDBG_SMOKE_FIXTURE:-testdata/migration/synthetic-small.json}"
RUN_DIR="${VDBG_SMOKE_RUN_DIR:-$(mktemp -d /tmp/vdb-guardian-pgvector-seed-smoke.XXXXXX)}"
PG_PORT="${VDB_GUARDIAN_POSTGRES_PORT:-15432}"
export VDB_GUARDIAN_POSTGRES_PORT="${PG_PORT}"
PG_URL="${VDB_GUARDIAN_LOCAL_PG_URL:-postgres://vdb_guardian:vdb_guardian_local_password@localhost:${PG_PORT}/vdb_guardian?sslmode=disable}"
TARGET_TABLE="${VDBG_SMOKE_TARGET_TABLE:-smoke_pgvector_seed_items}"
DIMENSION="${VDBG_SMOKE_DIMENSION:-8}"
EXPECTED_RECORDS="${VDBG_SMOKE_EXPECTED_RECORDS:-100}"
EXPECTED_QUERIES="${VDBG_SMOKE_EXPECTED_QUERIES:-10}"
TARGET_ARTIFACT="${RUN_DIR}/target-fingerprint.json"

log() {
  printf '%s\n' "$*"
}

run_vdbg() {
  go run ./cmd/vdbg "$@"
}

require_0600() {
  local path="$1"
  local mode
  mode="$(stat -c '%a' "${path}")"
  if [[ "${mode}" != "600" ]]; then
    echo "artifact_permissions=fail path=${path} mode=${mode}" >&2
    exit 1
  fi
}

secret_scan_artifacts() {
  local hits
  hits="$(grep -RIlE 'postgres://|postgresql://|password|token|credential|Bearer|api[_-]?key' "${RUN_DIR}" || true)"
  if [[ -n "${hits}" ]]; then
    echo "secret_scan=fail" >&2
    echo "secret_scan_matching_files_begin" >&2
    printf '%s\n' "${hits}" >&2
    echo "secret_scan_matching_files_end" >&2
    exit 1
  fi
}

log "impact=local_disposable_docker compose=${COMPOSE_FILE} postgres_port=${PG_PORT} artifacts_retained=${RUN_DIR} production_dbs=none"
log "run_dir=${RUN_DIR}"
log "pgvector_connection_url=[REDACTED]"
mkdir -p "${RUN_DIR}"

if [[ ! "${TARGET_TABLE}" =~ ^[A-Za-z_][A-Za-z0-9_]*$ ]]; then
  echo "invalid_target_table=${TARGET_TABLE}" >&2
  exit 1
fi

make migration-stack-config >/dev/null
make migration-stack-up >/dev/null
make migration-stack-check >/dev/null
log "stack_ready=pass"

run_vdbg seed-pgvector \
  --fixture "${FIXTURE}" \
  --connection-url "${PG_URL}" \
  --table "${TARGET_TABLE}" \
  --id-column id \
  --vector-column embedding >/dev/null
log "pgvector_seed=pass"

row_count="$(docker compose -f "${COMPOSE_FILE}" exec -T postgres-pgvector psql -U vdb_guardian -d vdb_guardian -tAc "SELECT COUNT(*) FROM ${TARGET_TABLE};" | tr -d '[:space:]')"
if [[ "${row_count}" != "${EXPECTED_RECORDS}" ]]; then
  echo "row_count=${row_count}" >&2
  exit 1
fi
log "row_count=${row_count}"

vector_dimension="$(docker compose -f "${COMPOSE_FILE}" exec -T postgres-pgvector psql -U vdb_guardian -d vdb_guardian -tAc "SELECT vector_dims(embedding) FROM ${TARGET_TABLE} ORDER BY id LIMIT 1;" | tr -d '[:space:]')"
if [[ "${vector_dimension}" != "${DIMENSION}" ]]; then
  echo "vector_dimension=${vector_dimension}" >&2
  exit 1
fi
log "vector_dimension=${vector_dimension}"

SEARCH_OUTPUT="$(run_vdbg search-pgvector \
  --fixture "${FIXTURE}" \
  --connection-url "${PG_URL}" \
  --table "${TARGET_TABLE}" \
  --top-k 3 \
  --expand-k 5 \
  --query-index 0 \
  --metric cosine)"

if grep -Fq "${PG_URL}" <<<"${SEARCH_OUTPUT}"; then
  echo "search_output_secret_leak=fail" >&2
  exit 1
fi
if ! grep -Fq "expand_k: 5" <<<"${SEARCH_OUTPUT}"; then
  echo "search_expand_k=fail" >&2
  printf '%s\n' "${SEARCH_OUTPUT}" >&2
  exit 1
fi
if ! grep -Fq "hits: 5" <<<"${SEARCH_OUTPUT}"; then
  echo "search_hits=fail" >&2
  printf '%s\n' "${SEARCH_OUTPUT}" >&2
  exit 1
fi
log "pgvector_search=pass expand_k=5 hits=5"

run_vdbg build-pgvector-artifact \
  --fixture "${FIXTURE}" \
  --connection-url "${PG_URL}" \
  --output "${TARGET_ARTIFACT}" \
  --table "${TARGET_TABLE}" \
  --top-k 3 \
  --expand-k 5 \
  --stable-k 2 \
  --boundary-k 1 \
  --metric cosine >/dev/null

python3 - "${TARGET_ARTIFACT}" "${EXPECTED_QUERIES}" <<'PY'
import json
import sys

path, expected_queries = sys.argv[1], int(sys.argv[2])
with open(path, "r", encoding="utf-8") as handle:
    artifact = json.load(handle)
fingerprints = artifact.get("fingerprints", [])
if len(fingerprints) != expected_queries:
    raise SystemExit(f"fingerprint_count={len(fingerprints)}")
for fingerprint in fingerprints:
    if not fingerprint.get("query_id"):
        raise SystemExit("missing_query_id")
    if len(fingerprint.get("top_k_ids", [])) != 3:
        raise SystemExit(f"top_k_ids={len(fingerprint.get('top_k_ids', []))}")
    if len(fingerprint.get("boundary_candidates", [])) != 2:
        raise SystemExit(f"boundary_candidates={len(fingerprint.get('boundary_candidates', []))}")
print(f"target_fingerprint=pass fingerprints={len(fingerprints)}")
PY

require_0600 "${TARGET_ARTIFACT}"
log "artifact_permissions=pass"

secret_scan_artifacts
log "secret_scan=pass"
log "smoke_result=pass"
