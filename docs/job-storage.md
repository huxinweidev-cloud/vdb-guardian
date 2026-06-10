# Job Storage

`vdb-guardian` exposes a configuration seam for durable job lifecycle metadata through `runtime.job_store`. This is separate from Artifact Store: job storage tracks control-plane state and audit references, while Artifact Store owns fingerprint artifacts, JSON/Markdown/HTML reports, manifests, and generated payloads.

The current integration adds typed config validation, a true local SQLite backend, and operator documentation. It does not add HTTP job routes or server-side job listing yet; runner/API wiring remains a future integration step.

## Configuration

```yaml
runtime:
  artifact_store:
    type: local
    path: ./artifacts
  job_store:
    type: sqlite
    path: ./.vdb-guardian/jobs.sqlite
```

Validation rules:

- `runtime.job_store.type` may be empty, `sqlite`, or `memory`.
- An empty type keeps existing CLI commands backward compatible and avoids unexpected local database writes.
- `sqlite` requires `runtime.job_store.path` to point to a database file, not only a directory.
- `memory` is reserved for tests and non-durable local scaffolding.

SQLite backend semantics:

- `OpenSQLiteJobStore` creates a real SQLite database file and initializes `jobs` plus `job_events` tables.
- Job ids are primary keys; non-empty idempotency keys are unique and return the existing job on retry.
- State mutations use optimistic checks on expected state and version, so stale workers cannot overwrite committed progress.
- Terminal states remain immutable across separate store handles; audit event ids are monotonically assigned by SQLite.

## Lifecycle states

Persisted state names use the wire values from `internal/jobs.State`:

```text
CREATED
VALIDATING_CONFIG
CONNECTING_SOURCE
CONNECTING_TARGET
SAMPLING_QUERIES
COLLECTING_SOURCE_RESULTS
COLLECTING_TARGET_RESULTS
RUNNING_FINGERPRINT_ENGINE
GENERATING_REPORT
SUCCEEDED
FAILED
CANCELED
```

`SUCCEEDED`, `FAILED`, and `CANCELED` are terminal states. Future durable store methods should reject ordinary automatic advancement from terminal states and require an explicit retry or new job action.

## Storage boundary

Job storage may store:

- job id, name, kind, state, attempt, version, and timestamps;
- sanitized config or artifact references;
- final result references;
- bounded sanitized error code, stage, message, and timestamp;
- audit events for create, state advance, failure, cancel, artifact attach, and retry.

Job storage must not store:

- raw source or target database credentials, DSNs, tokens, or private keys;
- raw query vectors, full record payloads, dynamic customer metadata, or production data;
- full fingerprint artifacts, comparison reports, manifests, HTML, Markdown, or JSON report payloads.

Use `[REDACTED]` for sensitive values in examples and diagnostics.

## Local DB path operations

The recommended local SQLite path is `./.vdb-guardian/jobs.sqlite` relative to the operator's workspace.

Operator guidance:

- Create backups by copying the SQLite file before risky upgrades or schema migrations.
- Stop the process before copying or removing the database file when a future server keeps it open.
- Remove the local job history by deleting only the configured job store file after confirming no active jobs depend on it.
- Do not delete Artifact Store directories when the goal is only to clear job lifecycle history.

## API/server seam

This document intentionally leaves HTTP API routes out of scope. Future API Server work should consume the same job-store configuration and store interface, then expose read/write routes with explicit auth, pagination, and redaction behavior.
