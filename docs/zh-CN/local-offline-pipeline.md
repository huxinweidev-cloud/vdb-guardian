# 本地离线验证流水线 (Local Offline Verification Pipeline)

本地离线验证流水线是 `vdb-guardian` 中第一个实现了端到端 (end-to-end) 串联、却又完全脱离真实数据库的验证路径。它将确定性的连接器 (deterministic connectors)、指纹产物构建机制以及本地验证运行器无缝衔接，在这个过程中，既不需要启动 Docker 容器，也无需与真实的向量数据库进行任何网络通信。

## 工作流 (Workflow)

```text
源端连接器 (source connector)
        |
        v
目标端连接器 (target connector)
        |
        v
标准化的 SearchResponse (搜索结果) 数据结构
        |
        v
调用 fingerprints.BuildArtifact (构建产物)
        |
        v
<job-id>-source-fingerprint.json
<job-id>-target-fingerprint.json
        |
        v
移交 jobs.VerificationRunner (验证运行器)
        |
        v
输出 <job-id>-result.json (最终比对报告)
```

## 所在模块 (Package)

具体的实现代码位于：

```text
internal/pipeline
```

该流水线被刻意设计为内部 (internal) 模块，因为它本质上是 Go 控制平面的编排胶水层 (orchestration glue)，而非对外开放的公共 SDK API。

## CLI

该流水线已经通过类型化配置 CLI 暴露本地 memory-fixture 冒烟入口：

```bash
rm -rf /tmp/vdb-guardian-offline-pipeline-smoke && mkdir -p /tmp/vdb-guardian-offline-pipeline-smoke
go run ./cmd/vdbg run-offline-pipeline --config configs/offline-pipeline.example.yaml --artifact-dir /tmp/vdb-guardian-offline-pipeline-smoke
```

也可以通过命令行参数覆盖配置中的 job ID、artifact 目录、查询 ID 和指纹构建参数：

```bash
go run ./cmd/vdbg run-offline-pipeline \
  --config configs/local.yaml \
  --artifact-dir /tmp/vdb-guardian-offline \
  --job-id local-offline \
  --query-id q-1 \
  --query-id q-2 \
  --top-k 3 \
  --stable-k 2 \
  --boundary-k 1 \
  --expand-k 5
```

`--query-ids q-1,q-2` 可作为重复 `--query-id` 的简写；命令行查询 ID 会覆盖配置文件中的 `query.offline_query_ids`。加上 `--json` 后，命令会以 JSON 输出同一组摘要字段。

该命令仅支持 `source.type: memory` 和 `target.type: memory`。它不会连接 Milvus、pgvector、Docker 或任何网络服务。

## 配置字段 (Config fields)

该命令读取既有类型化配置，并额外使用显式离线查询 ID：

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

规则：

- `query.offline_query_ids` 对既有命令是可选字段。
- `run-offline-pipeline` 会拒绝空的有效查询 ID 列表。
- `--query-id` 和 `--query-ids` 会覆盖配置中的查询 ID。
- 配置文件中的 `offline_query_ids` 数量必须与 `query.sample_size` 一致；命令行覆盖值不需要与 `sample_size` 一致。
- 重复或空白查询 ID 会在流水线执行前被拒绝。
- `runtime.artifact_store.type: memory` 会被拒绝，因为该流水线需要写出确定性的本地文件。

## Memory fixture 结构 (Memory fixture shape)

源端和目标端 memory fixture 使用这个小型 JSON schema：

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

每个 fixture 必须包含所有有效查询 ID。每个 query 至少需要包含 `expand_k` 条命中。Hit ID 不能为空，且在同一个 query 内必须唯一；rank 必须为正数。

## 核心 API (Core API)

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

## 生成的产物 (Generated artifacts)

运行该流水线将在文件系统中输出以下文件：

```text
<artifact-dir>/<job-id>-source-fingerprint.json
<artifact-dir>/<job-id>-target-fingerprint.json
<artifact-dir>/<job-id>-result.json
```

源端与目标端的指纹产物将严格遵循以下文档中定义的 Schema 规范：

```text
docs/fingerprint-artifact-format.md
```

而最终的比对结果产物，则由本地验证运行器生成，其格式定义见：

```text
docs/local-verification-runner.md
```

## 输出与脱敏 (Output and redaction)

默认 stdout 只包含稳定引用：

```text
offline pipeline completed
job_id: local-offline
query_count: 2
consistency_score: 0.980000
source_fingerprint: artifacts/local-offline-source-fingerprint.json
target_fingerprint: artifacts/local-offline-target-fingerprint.json
result: artifacts/local-offline-result.json
```

`--json` 会输出同一组字段的 JSON 版本。该命令不会打印 connector DSN、connector params、fixture payload、hit metadata、query vectors 或 raw records。返回给 CLI dispatcher 前，credential-like 错误内容会被清洗。

## 验证与容错行为 (Validation)

`Run` 方法会主动拦截并拒绝以下情况：

- 源端或目标端连接器为空 (`nil`)；
- 验证运行器引擎为空 (`nil`)；
- 产物输出目录为空；
- 作业 ID (Job ID) 为空；
- 查询 ID (Query ID) 列表为空；
- `TopK` 不是正整数；
- `ExpandK` 的值小于 `TopK`；
- 连接器执行搜索时发生错误；
- 指纹产物构建过程中发生错误；
- 写入产物文件时发生 I/O 错误；
- 验证运行器执行时发生错误。

`run-offline-pipeline` CLI 还会额外拒绝以下情况：

- 缺少 `--config`；
- 非 memory 连接器类型；
- 缺少 `source.params.fixture` 或 `target.params.fixture`；
- fixture 文件不存在；
- fixture query 命中数少于 `expand_k`；
- `--top-k`、`--stable-k`、`--boundary-k` 或 `--expand-k` 非正数；
- `--stable-k` 或 `--boundary-k` 大于 `--top-k`；
- 配置文件中的 `query.offline_query_ids` 为空，且命令行未提供查询 ID 覆盖；
- 配置文件中的 `query.offline_query_ids` 数量与 `query.sample_size` 不一致。命令行查询 ID 覆盖不需要与 `sample_size` 一致；
- 重复的查询 ID 或重复的 hit ID。

## 当前连接器的约定 (Current connector convention)

当该流水线配合内存连接器 (`MemoryConnector`) 使用时，每一个单独的查询 ID 都会被注入到 `SearchRequest.Collection` 字段中。这使得流水线能够在没有任何真实向量检索基础设施的情况下，依然完整地行使与验证相同的连接器接口契约。在稍后的迭代中，真实的 Milvus 与 pgvector 连接器会将真实的查询向量 (embeddings) 映射到数据库中对应的集合或表上进行检索。

## 局限性 (Limitations)

目前，该流水线仅通过 memory-fixture-backed CLI 暴露给本地离线验证使用。它尚未开放 HTTP API 接口，也不会对 Milvus 或 pgvector 执行 live vector search。真实数据库路径仍由 Milvus/pgvector seed、search、artifact builder、migration 和 migrate-and-verify CLI 覆盖。
