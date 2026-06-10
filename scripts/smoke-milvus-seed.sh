#!/usr/bin/env bash
set -euo pipefail

COMPOSE_FILE="${COMPOSE_FILE:-deployments/docker-compose.migration.yml}"
FIXTURE="${VDBG_SMOKE_FIXTURE:-testdata/migration/synthetic-small.json}"
RUN_DIR="${VDBG_SMOKE_RUN_DIR:-$(mktemp -d /tmp/vdb-guardian-milvus-seed-smoke.XXXXXX)}"
MILVUS_PORT="${VDB_GUARDIAN_MILVUS_PORT:-19530}"
COLLECTION="${VDBG_SMOKE_COLLECTION:-items}"
EXPECTED_RECORDS="${VDBG_SMOKE_EXPECTED_RECORDS:-100}"
EXPECTED_DIMENSION="${VDBG_SMOKE_EXPECTED_DIMENSION:-8}"
EXPECTED_QUERIES="${VDBG_SMOKE_EXPECTED_QUERIES:-10}"
MAX_ATTEMPTS="${VDBG_SMOKE_MAX_ATTEMPTS:-12}"
RETRY_SECONDS="${VDBG_SMOKE_RETRY_SECONDS:-5}"
SOURCE_ARTIFACT="${RUN_DIR}/milvus-source-fingerprint.json"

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

retry() {
  local label="$1"
  shift
  local attempt
  for attempt in $(seq 1 "${MAX_ATTEMPTS}"); do
    if "$@"; then
      log "${label}=pass attempt=${attempt}"
      return 0
    fi
    if [[ "${attempt}" == "${MAX_ATTEMPTS}" ]]; then
      echo "${label}=fail attempts=${MAX_ATTEMPTS}" >&2
      return 1
    fi
    sleep "${RETRY_SECONDS}"
  done
}

seed_milvus() {
  run_vdbg seed-milvus \
    --fixture "${FIXTURE}" \
    --address "localhost:${MILVUS_PORT}" \
    --collection "${COLLECTION}" \
    --id-field id \
    --vector-field embedding \
    --metric cosine >"${RUN_DIR}/seed-milvus.out"
}

search_milvus() {
  run_vdbg search-milvus \
    --fixture "${FIXTURE}" \
    --address "localhost:${MILVUS_PORT}" \
    --collection "${COLLECTION}" \
    --id-field id \
    --vector-field embedding \
    --top-k 3 \
    --expand-k 5 \
    --query-index 0 \
    --metric cosine >"${RUN_DIR}/search-milvus.out"
}

build_source_artifact() {
  run_vdbg build-milvus-artifact \
    --fixture "${FIXTURE}" \
    --address "localhost:${MILVUS_PORT}" \
    --output "${SOURCE_ARTIFACT}" \
    --collection "${COLLECTION}" \
    --id-field id \
    --vector-field embedding \
    --top-k 3 \
    --expand-k 5 \
    --stable-k 2 \
    --boundary-k 1 \
    --metric cosine >"${RUN_DIR}/build-milvus-artifact.out"
}

log "run_dir=${RUN_DIR}"
log "connection_details=[REDACTED]"
log "artifact_retention=retained run_dir=${RUN_DIR}"
log "local_destructive_scope=seed-milvus recreates the selected local collection collection=${COLLECTION}"
mkdir -p "${RUN_DIR}"

make migration-stack-config >/dev/null
make migration-stack-up >/dev/null
scripts/check-migration-stack.sh milvus-port >/dev/null
log "milvus_port_ready=pass port=${MILVUS_PORT}"

retry milvus_seed seed_milvus

python3 - "${RUN_DIR}/seed-milvus.out" "${EXPECTED_RECORDS}" "${EXPECTED_DIMENSION}" <<'PY'
import sys

path, expected_records, expected_dimension = sys.argv[1:]
values = {}
with open(path, "r", encoding="utf-8") as handle:
    for line in handle:
        if ": " in line:
            key, value = line.strip().split(": ", 1)
            values[key] = value
if values.get("records_total") != expected_records:
    raise SystemExit(f"records_total={values.get('records_total')!r}")
if values.get("records_seeded") != expected_records:
    raise SystemExit(f"records_seeded={values.get('records_seeded')!r}")
if values.get("dimension") != expected_dimension:
    raise SystemExit(f"dimension={values.get('dimension')!r}")
print(f"seed_summary=pass records={expected_records} dimension={expected_dimension}")
PY

retry milvus_search search_milvus

python3 - "${RUN_DIR}/search-milvus.out" "${EXPECTED_RECORDS}" <<'PY'
import sys

path, expected_records = sys.argv[1:]
values = {}
with open(path, "r", encoding="utf-8") as handle:
    for line in handle:
        if ": " in line:
            key, value = line.strip().split(": ", 1)
            values[key] = value
if values.get("records_count") != expected_records:
    raise SystemExit(f"records_count={values.get('records_count')!r}")
if values.get("expand_k") != "5":
    raise SystemExit(f"expand_k={values.get('expand_k')!r}")
if values.get("hits") != "5":
    raise SystemExit(f"hits={values.get('hits')!r}")
print(f"search_summary=pass records={expected_records} expand_k=5 hits=5")
PY

retry milvus_artifact build_source_artifact

python3 - "${SOURCE_ARTIFACT}" "${EXPECTED_QUERIES}" <<'PY'
import json
import sys

path, expected_queries = sys.argv[1:]
with open(path, "r", encoding="utf-8") as handle:
    artifact = json.load(handle)
fingerprints = artifact.get("fingerprints")
if not isinstance(fingerprints, list):
    raise SystemExit("fingerprints must be a list")
if len(fingerprints) != int(expected_queries):
    raise SystemExit(f"fingerprint_queries={len(fingerprints)}")
for fingerprint in fingerprints:
    if not fingerprint.get("query_id"):
        raise SystemExit("missing query_id")
    if len(fingerprint.get("top_k_ids", [])) != 3:
        raise SystemExit(f"top_k_ids={fingerprint.get('top_k_ids')!r}")
    if len(fingerprint.get("stable_neighbors", [])) != 2:
        raise SystemExit(f"stable_neighbors={fingerprint.get('stable_neighbors')!r}")
    if len(fingerprint.get("boundary_candidates", [])) != 2:
        raise SystemExit(f"boundary_candidates={fingerprint.get('boundary_candidates')!r}")
print(f"fingerprint_queries={expected_queries}")
PY
log "fingerprint_queries=10"

require_0600 "${SOURCE_ARTIFACT}"
log "artifact_permissions=pass"
secret_scan_artifacts
log "secret_scan=pass"
log "source_artifact=${SOURCE_ARTIFACT}"
log "milvus_seed_search_artifact=pass"
