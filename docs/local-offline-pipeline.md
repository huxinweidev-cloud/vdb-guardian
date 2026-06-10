# Local Offline Verification Pipeline

The local offline verification pipeline is the first database-free end-to-end path in vdb-guardian. It connects deterministic connectors, fingerprint artifact building, and the local verification runner without starting Docker or contacting a real vector database.

## Workflow

```text
source connector
        |
        v
target connector
        |
        v
normalized SearchResponse values
        |
        v
fingerprints.BuildArtifact
        |
        v
<job-id>-source-fingerprint.json
<job-id>-target-fingerprint.json
        |
        v
jobs.VerificationRunner
        |
        v
<job-id>-result.json
```

## Package

The implementation lives in:

```text
internal/pipeline
```

The pipeline is intentionally internal because it is orchestration glue for the Go control plane, not a public SDK boundary.

## CLI

The typed-config CLI entrypoint is:

```bash
rm -rf /tmp/vdb-guardian-offline-pipeline-smoke && mkdir -p /tmp/vdb-guardian-offline-pipeline-smoke
go run ./cmd/vdbg run-offline-pipeline --config configs/offline-pipeline.example.yaml --artifact-dir /tmp/vdb-guardian-offline-pipeline-smoke
```

Optional overrides:

```bash
go run ./cmd/vdbg run-offline-pipeline \
  --config configs/local.yaml \
  --artifact-dir /tmp/vdb-guardian-offline \
  --job-id local-offline \
  --query-id q-1 \
  --query-ids q-2,q-3 \
  --json
```

The command supports `source.type: memory` and `target.type: memory` only. It does not connect to Milvus, pgvector, Docker, or any network service.

## Config fields

The command reads existing typed config plus explicit offline query IDs:

```yaml
job:
  name: local offline
runtime:
  artifact_store:
    type: local
    path: ./artifacts
source:
  type: memory
  params:
    fixture: ./testdata/offline/source-hits.json
target:
  type: memory
  params:
    fixture: ./testdata/offline/target-hits.json
query:
  top_k: 3
  expand_k: 4
  sample_size: 2
  offline_query_ids:
    - q-1
    - q-2
```

Rules:

- `query.offline_query_ids` is optional for existing commands.
- `run-offline-pipeline` rejects an empty effective query ID list.
- `--query-id` and `--query-ids` override config query IDs.
- Config-provided `offline_query_ids` must match `query.sample_size`; flag overrides do not need to match `sample_size`.
- Duplicate and blank query IDs are rejected before pipeline execution.
- `runtime.artifact_store.type: memory` is rejected because this pipeline writes deterministic local files.

## Memory fixture shape

Source and target memory fixtures use this small JSON schema:

```json
{
  "queries": [
    {
      "query_id": "q-1",
      "hits": [
        {"id": "doc-1", "rank": 1, "score": 0.99},
        {"id": "doc-2", "rank": 2, "score": 0.91}
      ]
    }
  ]
}
```

Each fixture must contain every effective query ID. Each query must contain at least `expand_k` hits. Hit IDs must be non-empty and unique per query, and ranks must be positive.

## Core API

```go
pipeline := pipeline.NewOfflinePipeline(
    sourceConnector,
    targetConnector,
    verificationRunner,
    artifactDir,
    fingerprints.BuildOptions{TopK: 3, StableK: 2, BoundaryK: 1},
)

result, err := pipeline.Run(ctx, pipeline.OfflineRequest{
    JobID:    "job-1",
    QueryIDs: []string{"q-1", "q-2"},
    TopK:     3,
    ExpandK:  4,
})
```

## Generated artifacts

The pipeline writes:

```text
<artifact-dir>/<job-id>-source-fingerprint.json
<artifact-dir>/<job-id>-target-fingerprint.json
<artifact-dir>/<job-id>-result.json
```

The source and target fingerprint artifacts use the schema documented in:

```text
docs/fingerprint-artifact-format.md
```

The result artifact is written by the local verification runner documented in:

```text
docs/local-verification-runner.md
```

## Output and redaction

Default stdout contains only stable references:

```text
offline pipeline completed
job_id: local-offline
query_count: 2
consistency_score: 0.980000
source_fingerprint: artifacts/local-offline-source-fingerprint.json
target_fingerprint: artifacts/local-offline-target-fingerprint.json
result: artifacts/local-offline-result.json
```

`--json` prints the same fields as JSON. The command does not print connector DSNs, connector params, fixture payloads, hit metadata, query vectors, or raw records. Credential-like error content is sanitized before returning to the CLI dispatcher.

## Validation

`Run` rejects:

- nil source or target connectors;
- nil verification runner engine;
- empty artifact directory;
- empty job ID;
- empty query ID list;
- non-positive topK;
- expandK smaller than topK;
- connector search errors;
- artifact build errors;
- artifact write errors;
- verification runner errors.

The `run-offline-pipeline` CLI additionally rejects:

- missing `--config`;
- unsupported non-memory connector types;
- missing `source.params.fixture` or `target.params.fixture`;
- missing fixture files;
- fixture queries with fewer than `expand_k` hits;
- non-positive `--top-k`, `--stable-k`, `--boundary-k`, or `--expand-k`;
- `--stable-k` or `--boundary-k` larger than `--top-k`;
- duplicate query IDs or duplicate hit IDs.

## Current connector convention

When used with `MemoryConnector`, each query ID is passed through `SearchRequest.Collection`. This lets the pipeline exercise the same connector interface without real vector search infrastructure. Real Milvus and pgvector connectors can later map query definitions to embeddings and database collections.

## Limitations

The pipeline is exposed through a memory-fixture-backed CLI only. It is not yet exposed through an HTTP API, and it does not perform live vector search against Milvus or pgvector.
