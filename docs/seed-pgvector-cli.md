# seed-pgvector CLI

`vdbg seed-pgvector` writes deterministic synthetic fixture records into a real PostgreSQL table backed by pgvector.

This is the first real database write command for the Milvus to pgvector migration-and-verification MVP. It does not start Docker or create services; it connects to an already-running PostgreSQL instance using the supplied connection URL.

## Command

```bash
go run ./cmd/vdbg seed-pgvector \
  --fixture testdata/migration/synthetic-small.json \
  --connection-url '[REDACTED]' \
  --table items \
  --id-column id \
  --vector-column embedding
```

Required flags:

- `--fixture`: path to a synthetic fixture JSON file.
- `--connection-url`: PostgreSQL connection URL for the pgvector database.

Optional flags:

- `--table`: target table name, default `items`.
- `--id-column`: text primary key column, default `id`.
- `--vector-column`: pgvector column, default `embedding`.

Do not commit real connection URLs. Use `[REDACTED]` in documentation, issue comments, and shared logs.

## Behavior

The command:

1. Loads the synthetic fixture JSON.
2. Uses the fixture `dimension` as the pgvector column dimension.
3. Creates a pgx-backed seeding adapter.
4. Runs `migration.PGVectorSeeder`.
5. Prints a small summary.

The seeder executes:

```sql
CREATE EXTENSION IF NOT EXISTS vector;
```

```sql
CREATE TABLE IF NOT EXISTS "items" (
  "id" TEXT PRIMARY KEY,
  "embedding" vector(8) NOT NULL
);
```

```sql
INSERT INTO "items" ("id", "embedding")
VALUES ($1, $2::vector)
ON CONFLICT ("id")
DO UPDATE SET "embedding" = EXCLUDED."embedding";
```

The command is idempotent for the same fixture because records are upserted by ID.

## Safety

The command validates table and column identifiers before executing SQL. Identifiers must match:

```text
^[A-Za-z_][A-Za-z0-9_]*$
```

The command rejects unsafe names such as:

```text
items;drop
public.items
"items"
items-name
```

Vector values are encoded as pgvector literals and rejected when they are empty, `NaN`, or infinite.

## Local migration stack smoke check

After explicit approval to start Docker services, the command can be verified against the local pgvector service:

```bash
make migration-stack-config
docker compose -f deployments/docker-compose.migration.yml up -d postgres-pgvector
scripts/check-migration-stack.sh postgres
```

Then run the seeder with a local-only connection URL:

```bash
go run ./cmd/vdbg seed-pgvector \
  --fixture testdata/migration/synthetic-small.json \
  --connection-url '[REDACTED]' \
  --table items \
  --id-column id \
  --vector-column embedding
```

Verify the row count and vector dimensions from inside the PostgreSQL container:

```bash
docker compose -f deployments/docker-compose.migration.yml exec -T postgres-pgvector psql \
  -U vdb_guardian \
  -d vdb_guardian \
  -c "SELECT COUNT(*) AS seeded_records FROM items; SELECT id, vector_dims(embedding) AS dims FROM items ORDER BY id LIMIT 3;"
```

Expected result for `testdata/migration/synthetic-small.json`:

```text
seeded_records = 100
first sample dimensions = 8
```

If the full Milvus stack cannot pull MinIO or Milvus images because of registry/mirror issues, the pgvector smoke check can still run with only `postgres-pgvector`. That verifies the target-side write loop without claiming source-side Milvus readiness.

## Current limitations

Implemented:

- Real pgx-backed PostgreSQL execution.
- Synthetic fixture loading.
- pgvector extension/table creation.
- Record upsert.
- CLI option parsing and unit tests.
- Manual local Docker pgvector smoke verification.
- Opt-in `make smoke-pgvector-seed` seed/search/artifact gate.
- Source-to-target loop support alongside `vdbg seed-milvus` and `vdbg migrate-and-verify`.

Not yet implemented:

- Automatic Docker stack startup.
- Index creation such as HNSW or IVFFlat.
- Metadata columns or schema mapping.

## MVP role

This command enables the target-side real database write loop:

```text
synthetic fixture JSON
        ↓
vdbg seed-pgvector
        ↓
PostgreSQL pgvector table
        ↓
PGVectorConnector.Search
        ↓
target fingerprint artifact
```

Use `make smoke-pgvector-seed` for the target-side seed/search/artifact gate and `make smoke-milvus-seed` for the matching Milvus source-side seed/search/artifact gate. The broader `vdbg migrate-and-verify` command now provides the runnable source-to-target verification loop when local services are available.
