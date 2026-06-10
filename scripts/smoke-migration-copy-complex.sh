#!/usr/bin/env bash
set -euo pipefail

COMPOSE_FILE="${COMPOSE_FILE:-deployments/docker-compose.migration.yml}"
FIXTURE="${VDBG_SMOKE_FIXTURE:-testdata/migration/synthetic-complex.json}"
RUN_DIR="${VDBG_SMOKE_RUN_DIR:-$(mktemp -d /tmp/vdb-guardian-copy-complex-smoke.XXXXXX)}"
MILVUS_PORT="${VDB_GUARDIAN_MILVUS_PORT:-19530}"
PG_PORT="${VDB_GUARDIAN_POSTGRES_PORT:-15432}"
export VDB_GUARDIAN_POSTGRES_PORT="${PG_PORT}"
PG_PASSWORD="${VDB_GUARDIAN_POSTGRES_PASSWORD:-vdb_guardian_local_password}"
PG_URL="${VDB_GUARDIAN_LOCAL_PG_URL:-postgres://vdb_guardian:${PG_PASSWORD}@localhost:${PG_PORT}/vdb_guardian?sslmode=disable}"
COLLECTION="${VDBG_SMOKE_COLLECTION:-items_complex}"
TARGET_TABLE="${VDBG_SMOKE_TARGET_TABLE:-items_complex}"
JOB_ID="${VDBG_SMOKE_JOB_ID:-copy-complex-smoke}"
BATCH_SIZE="${VDBG_SMOKE_BATCH_SIZE:-4}"
DIMENSION="${VDBG_SMOKE_DIMENSION:-8}"
EXPECTED_RECORDS="${VDBG_SMOKE_EXPECTED_RECORDS:-12}"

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

log "impact=local_disposable_docker compose=${COMPOSE_FILE} milvus_port=${MILVUS_PORT} postgres_port=${PG_PORT} artifacts_retained=${RUN_DIR} production_dbs=none"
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

run_vdbg seed-milvus \
  --fixture "${FIXTURE}" \
  --address "localhost:${MILVUS_PORT}" \
  --collection "${COLLECTION}" \
  --id-field id \
  --vector-field embedding \
  --metric cosine >/dev/null

run_vdbg search-milvus \
  --fixture "${FIXTURE}" \
  --address "localhost:${MILVUS_PORT}" \
  --collection "${COLLECTION}" \
  --id-field id \
  --vector-field embedding \
  --top-k 3 \
  --expand-k 5 \
  --query-index 0 \
  --metric cosine >/dev/null
log "milvus_seed=pass"

INSPECTION_PLAN="${RUN_DIR}/milvus-plan.json"
SCHEMA_PLAN="${RUN_DIR}/pgvector-schema-plan.json"
SCHEMA_COMPARE="${RUN_DIR}/schema-compare-report.json"
SCHEMA_APPLY_DIR="${RUN_DIR}/schema-apply"
LIVE_SCHEMA="${RUN_DIR}/live-pgvector-schema.json"
APPLIED_COMPARE="${RUN_DIR}/applied-schema-compare-report.json"
GENERATED_RECORD_MAPPING="${RUN_DIR}/generated-record-mapping.json"
RECORD_MAPPING="${RUN_DIR}/record-mapping.json"
CHECKPOINT="${RUN_DIR}/migration-checkpoint.json"
MIGRATION_REPORT="${RUN_DIR}/migration-report.json"
SOURCE_ARTIFACT="${RUN_DIR}/source-full-records.json"
TARGET_ARTIFACT="${RUN_DIR}/target-full-records.json"
FULL_RECORD_COMPARE="${RUN_DIR}/full-record-compare.json"
RECONCILE_REPORT="${RUN_DIR}/target-reconciliation.json"

run_vdbg inspect-milvus \
  --milvus-address "localhost:${MILVUS_PORT}" \
  --collection "${COLLECTION}" \
  --output "${INSPECTION_PLAN}" >/dev/null

run_vdbg plan-pgvector-schema \
  --inspection-plan "${INSPECTION_PLAN}" \
  --output "${SCHEMA_PLAN}" >/dev/null

python3 - "${SCHEMA_PLAN}" "${TARGET_TABLE}" "${DIMENSION}" <<'PY'
import json
import sys

path, target_table, dimension = sys.argv[1], sys.argv[2], sys.argv[3]
with open(path, "r", encoding="utf-8") as handle:
    plan = json.load(handle)
columns = [
    {"source_field": "id", "target_column": "id", "target_type": "varchar(256)", "primary_key": True, "nullable": False, "support_level": "supported"},
    {"source_field": "embedding", "target_column": "embedding", "target_type": f"vector({dimension})", "nullable": False, "support_level": "supported"},
    {"source_field": "title", "target_column": "item_title", "target_type": "varchar(512)", "nullable": False, "support_level": "supported"},
    {"source_field": "price", "target_column": "price_amount", "target_type": "double precision", "nullable": False, "support_level": "supported"},
    {"source_field": "quantity", "target_column": "stock_count", "target_type": "bigint", "nullable": False, "support_level": "supported"},
    {"source_field": "active", "target_column": "is_active", "target_type": "boolean", "nullable": False, "support_level": "supported"},
    {"source_field": "category", "target_column": "category_name", "target_type": "varchar(256)", "nullable": False, "support_level": "supported"},
    {"source_field": "_milvus_dynamic", "target_column": "milvus_dynamic", "target_type": "jsonb", "nullable": False, "support_level": "supported"},
    {"source_field": "_milvus_partition", "target_column": "milvus_partition", "target_type": "text", "nullable": True, "support_level": "degraded"},
]
create_cols = []
for col in columns:
    line = f'"{col["target_column"]}" {col["target_type"]}'
    if col.get("primary_key"):
        line += " PRIMARY KEY"
    if not col.get("nullable", True) and not col.get("primary_key"):
        line += " NOT NULL"
    create_cols.append(line)
for table in plan.get("tables", []):
    if table.get("source_collection") == target_table or table.get("target_table") == target_table:
        table["target_table"] = target_table
        table["columns"] = columns
        table["create_table_sql"] = f'CREATE TABLE IF NOT EXISTS "public"."{target_table}" (\n  ' + ",\n  ".join(create_cols) + "\n);"
        table["indexes"] = []
        table["warnings"] = []
plan.setdefault("summary", {})["warning_count"] = 0
plan.setdefault("summary", {})["unsupported_feature_count"] = 0
with open(path, "w", encoding="utf-8") as handle:
    json.dump(plan, handle, indent=2)
    handle.write("\n")
PY
chmod 600 "${SCHEMA_PLAN}"

run_vdbg compare-schema-plans \
  --inspection-plan "${INSPECTION_PLAN}" \
  --schema-plan "${SCHEMA_PLAN}" \
  --output "${SCHEMA_COMPARE}" >/dev/null

run_vdbg apply-pgvector-schema \
  --schema-plan "${SCHEMA_PLAN}" \
  --artifact-dir "${SCHEMA_APPLY_DIR}" \
  --job-id schema-apply-copy-complex-smoke \
  --pgvector-connection-url "${PG_URL}" \
  --execute >/dev/null

run_vdbg inspect-pgvector-schema \
  --pgvector-connection-url "${PG_URL}" \
  --target-schema public \
  --output "${LIVE_SCHEMA}" >/dev/null

run_vdbg compare-applied-schema \
  --schema-plan "${SCHEMA_PLAN}" \
  --live-schema "${LIVE_SCHEMA}" \
  --output "${APPLIED_COMPARE}" >/dev/null

run_vdbg map-migration-records \
  --schema-plan "${SCHEMA_PLAN}" \
  --output "${GENERATED_RECORD_MAPPING}" >/dev/null

cp "${GENERATED_RECORD_MAPPING}" "${RECORD_MAPPING}"
chmod 600 "${RECORD_MAPPING}"
log "schema_gate=pass"

run_vdbg migrate \
  --milvus-address "localhost:${MILVUS_PORT}" \
  --source-collection "${COLLECTION}" \
  --milvus-id-field id \
  --milvus-vector-field embedding \
  --pgvector-connection-url "${PG_URL}" \
  --target-table "${TARGET_TABLE}" \
  --pgvector-id-column id \
  --pgvector-vector-column embedding \
  --pgvector-write-mode copy \
  --dimension "${DIMENSION}" \
  --batch-size "${BATCH_SIZE}" \
  --require-schema-match \
  --schema-plan "${SCHEMA_PLAN}" \
  --live-schema "${LIVE_SCHEMA}" \
  --record-mapping "${RECORD_MAPPING}" \
  --checkpoint-path "${CHECKPOINT}" \
  --output "${MIGRATION_REPORT}" \
  --job-id "${JOB_ID}" >/dev/null

python3 - "${MIGRATION_REPORT}" <<'PY'
import json
import sys

with open(sys.argv[1], "r", encoding="utf-8") as handle:
    report = json.load(handle)
summary = report.get("summary", {})
requested = summary.get("write_mode_requested")
used = summary.get("write_mode_used")
copy_batches = int(summary.get("copy_batches", 0))
batch_upsert_batches = int(summary.get("batch_upsert_batches", 0))
copy_fallbacks = int(summary.get("copy_fallbacks", 0))
if requested != "copy":
    raise SystemExit(f"write_mode_requested={requested!r}")
if used != "copy":
    raise SystemExit(f"write_mode_used={used!r}")
if copy_batches <= 0:
    raise SystemExit(f"copy_batches={copy_batches}")
if batch_upsert_batches != 0:
    raise SystemExit(f"batch_upsert_batches={batch_upsert_batches}")
if copy_fallbacks != 0:
    raise SystemExit(f"copy_fallbacks={copy_fallbacks}")
print(
    "copy_migration=pass "
    f"requested={requested} used={used} copy_batches={copy_batches} "
    f"batch_upsert_batches={batch_upsert_batches} copy_fallbacks={copy_fallbacks}"
)
PY

row_count="$(psql "${PG_URL}" -tAc "SELECT COUNT(*) FROM ${TARGET_TABLE};" | tr -d '[:space:]')"
if [[ "${row_count}" != "${EXPECTED_RECORDS}" ]]; then
  echo "row_count=${row_count}" >&2
  exit 1
fi
log "row_count=${row_count}"

run_vdbg build-milvus-record-artifact \
  --milvus-address "localhost:${MILVUS_PORT}" \
  --record-mapping "${RECORD_MAPPING}" \
  --output "${SOURCE_ARTIFACT}" >/dev/null

run_vdbg build-pgvector-record-artifact \
  --pgvector-connection-url "${PG_URL}" \
  --record-mapping "${RECORD_MAPPING}" \
  --output "${TARGET_ARTIFACT}" >/dev/null

run_vdbg compare-full-records \
  --source "${SOURCE_ARTIFACT}" \
  --target "${TARGET_ARTIFACT}" \
  --output "${FULL_RECORD_COMPARE}" >/dev/null
log "full_record_compare=pass"

run_vdbg reconcile-target \
  --source "${SOURCE_ARTIFACT}" \
  --target "${TARGET_ARTIFACT}" \
  --output "${RECONCILE_REPORT}" >/dev/null

stale_count="$(python3 - "${RECONCILE_REPORT}" <<'PY'
import json
import sys

with open(sys.argv[1], "r", encoding="utf-8") as handle:
    report = json.load(handle)
print(report["summary"]["stale_target_count"])
PY
)"
if [[ "${stale_count}" != "0" ]]; then
  echo "stale_target_count=${stale_count}" >&2
  exit 1
fi
log "target_reconciliation=pass stale_target_count=${stale_count}"

for artifact in \
  "${INSPECTION_PLAN}" "${SCHEMA_PLAN}" "${SCHEMA_COMPARE}" "${LIVE_SCHEMA}" \
  "${APPLIED_COMPARE}" "${GENERATED_RECORD_MAPPING}" "${CHECKPOINT}" \
  "${MIGRATION_REPORT}" "${RECORD_MAPPING}" "${SOURCE_ARTIFACT}" \
  "${TARGET_ARTIFACT}" "${FULL_RECORD_COMPARE}" "${RECONCILE_REPORT}"
do
  require_0600 "${artifact}"
done
while IFS= read -r artifact; do
  require_0600 "${artifact}"
done < <(find "${SCHEMA_APPLY_DIR}" -type f | sort)
log "artifact_permissions=pass"

secret_scan_artifacts
log "secret_scan=pass"
log "smoke_result=pass"
