# Milvus Connector

The minimal Milvus connector implements the shared `connectors.Connector` interface for source-side retrieval behavior collection in the Milvus to pgvector migration MVP.

## Current scope

Implemented capabilities:

- Validate Milvus connector configuration.
- Create a real Milvus Go SDK adapter from a Milvus address.
- Connect, count, search, and close through a small adapter boundary.
- Read Milvus collection `row_count` through SDK collection statistics.
- Execute one-query vector search through the SDK and convert Milvus hits into normalized `connectors.SearchResponse` values.
- Seed synthetic fixtures into Milvus through `vdbg seed-milvus` and the opt-in `make smoke-milvus-seed` Docker smoke.
- Apply normalized string equality metadata filters from `SearchRequest.Filters`.
- Scope source-side smoke searches to explicit Milvus partitions from `SearchRequest.Partitions`.
- Execute optional ordered multi-query batches through `connectors.BatchSearcher`.
- Normalize metric score direction so larger `SearchHit.Score` values are better.
- Support both Int64 and VarChar primary key collections; integer result IDs are normalized to base-10 strings in `SearchHit.ID`.

Not yet implemented:

- Collection creation from the connector package.
- Index creation or load orchestration from the connector package.
- Raw Milvus boolean expressions, range filters, `IN`, `LIKE`, JSON filters, or array filters.
- Always-on CI integration tests against the Docker migration stack; the seed/search/artifact path is covered by the opt-in local Docker smoke.

The SDK adapter is intentionally narrow and remains behind an internal adapter boundary so connector normalization and SDK request/result conversion stay unit-testable without Docker or network state.

## Configuration

The connector is configured with `MilvusConfig`:

```go
type MilvusConfig struct {
    Name              string
    Address           string
    DefaultCollection string
    IDField           string
    VectorField       string
    Metric            string
}
```

Defaults:

```text
Name:              milvus
DefaultCollection: items
IDField:           id
VectorField:       embedding
Metric:            cosine
```

The local Docker stack exposes Milvus at `localhost:19530` by default, but production or shared environment addresses must be supplied through runtime configuration. Do not commit real credentials or private endpoints.

## Search behavior

The connector maps the shared `SearchRequest` into a Milvus adapter request:

```text
SearchRequest.Collection  -> collection name, or DefaultCollection when empty
SearchRequest.QueryVector -> query vector
SearchRequest.ExpandK     -> Milvus search limit
SearchRequest.Filters     -> validated equality expression
SearchRequest.Partitions  -> optional Milvus partition list
SearchRequest.Params      -> reserved for connector-specific search params
```

`SearchRequest.Filters` is a normalized `map[string]string` contract. Each key must be a safe Milvus identifier, and each value is treated as string data. The connector builds expressions such as:

```text
tenant == "acme" && doc_type == "policy"
```

String literal escaping is handled by connector code before the expression reaches the SDK. Passing raw boolean expressions through `Filters` is unsupported and rejected.

The real SDK adapter currently uses the Milvus SDK `IndexFlatSearchParam`. Single-query search returns one result set, and `SearchBatch` can submit multiple query vectors in one SDK search when batch request shape is identical: collection, ID field, vector field, metric, limit, params, filter expression, and partitions must match. Empty `SearchRequest.Partitions` preserves Milvus all-loaded-partition search behavior.

The connector returns ranked hits in Milvus result order:

```go
SearchResponse{
    Hits: []SearchHit{
        {ID: "vec-000001", Rank: 1, Score: 0.98},
    },
}
```

`ExpandK` is used as the search limit so the fingerprint builder can observe boundary candidates around the business `TopK` cutoff.

## Score normalization

The project-wide normalized score rule is:

```text
larger SearchHit.Score means better match
```

Milvus metric handling:

```text
cosine: pass score through
ip:     pass score through
l2:     convert distance to negative score
```

This keeps Milvus output comparable with pgvector and future connectors.

## Safe identifiers

Milvus collection, field, and partition names are restricted to simple identifiers:

```text
^[A-Za-z_][A-Za-z0-9_]*$
```

Supported examples:

```text
items
embedding
id
```

Rejected examples:

```text
items;drop
public.items
"items"
```

Although Milvus is not SQL, rejecting unsafe dynamic names prevents accidental SDK misuse and keeps configuration behavior predictable.

## MVP role

This connector is the source-side search connector for the migration MVP. The intended later flow is:

```text
synthetic fixture records
        ↓
seed Milvus collection
        ↓
Milvus Search(query vectors)
        ↓
connectors.SearchResponse
        ↓
fingerprint artifact builder
        ↓
verification runner
```

With the real SDK adapter and fixture seeding in place, this connector feeds source-side retrieval behavior into the same artifact comparison path already used by local offline verification.
