package schema

import (
	"strings"
	"testing"

	"github.com/h3xwave/vdb-guardian/internal/inspection"
)

func TestBuildPGVectorSchemaPlanFromInspectionPlan(t *testing.T) {
	inspectionPlan := inspection.MilvusInspectionPlan{
		SchemaVersion: inspection.MilvusInspectionSchemaVersion,
		Collections: []inspection.MilvusCollectionPlan{
			{
				Name:                "Items.Collection",
				DynamicFieldEnabled: true,
				PrimaryKey:          "ID",
				Fields: []inspection.MilvusFieldPlan{
					{Name: "ID", SourceType: inspection.MilvusDataTypeVarChar, TargetType: "varchar(64)", MaxLength: 64, PrimaryKey: true, SupportLevel: inspection.SupportLevelSupported},
					{Name: "Embedding", SourceType: inspection.MilvusDataTypeFloatVector, TargetType: "vector(8)", Dimension: 8, SupportLevel: inspection.SupportLevelSupported},
				},
				Indexes: []inspection.MilvusIndexPlan{
					{Field: "Embedding", SourceIndexType: "HNSW", SourceMetric: "COSINE", TargetIndexType: "hnsw", TargetOps: "vector_cosine_ops", SupportLevel: inspection.SupportLevelDegraded},
				},
				Partitions: []inspection.MilvusPartitionPlan{{Name: "p2026", SupportLevel: inspection.SupportLevelDegraded, RecommendedStrategy: "metadata_column"}},
			},
		},
	}

	plan, err := BuildPGVectorSchemaPlan(inspectionPlan, PGVectorSchemaPlannerOptions{TargetSchema: "public"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if plan.SchemaVersion != PGVectorSchemaPlanVersion {
		t.Fatalf("schema version mismatch: %q", plan.SchemaVersion)
	}
	if plan.Target.Schema != "public" {
		t.Fatalf("target schema mismatch: %q", plan.Target.Schema)
	}
	if len(plan.Tables) != 1 {
		t.Fatalf("table count: got %d", len(plan.Tables))
	}
	table := plan.Tables[0]
	if table.SourceCollection != "Items.Collection" || table.TargetTable != "items_collection" {
		t.Fatalf("table mapping mismatch: %#v", table)
	}
	assertColumn(t, table.Columns, "ID", "id", "varchar(64)", true)
	assertColumn(t, table.Columns, "Embedding", "embedding", "vector(8)", false)
	assertColumn(t, table.Columns, "_milvus_dynamic", "_milvus_dynamic", "jsonb", false)
	assertColumn(t, table.Columns, "_milvus_partition", "_milvus_partition", "text", false)
	if !strings.Contains(table.CreateTableSQL, "CREATE TABLE IF NOT EXISTS public.items_collection") {
		t.Fatalf("missing create table SQL: %s", table.CreateTableSQL)
	}
	if len(table.Indexes) != 1 || !strings.Contains(table.Indexes[0].CreateIndexSQL, "USING hnsw") {
		t.Fatalf("missing hnsw index SQL: %#v", table.Indexes)
	}
	if plan.Summary.TableCount != 1 || plan.Summary.WarningCount != 0 || plan.Summary.UnsupportedFeatureCount != 0 {
		t.Fatalf("summary mismatch: %#v", plan.Summary)
	}
}

func TestBuildPGVectorSchemaPlanSkipsPhysicalIndexForMilvusFlatExactScan(t *testing.T) {
	inspectionPlan := inspection.MilvusInspectionPlan{
		SchemaVersion: inspection.MilvusInspectionSchemaVersion,
		Collections: []inspection.MilvusCollectionPlan{
			{
				Name:       "items",
				PrimaryKey: "id",
				Fields: []inspection.MilvusFieldPlan{
					{Name: "id", SourceType: inspection.MilvusDataTypeVarChar, TargetType: "varchar(64)", PrimaryKey: true, SupportLevel: inspection.SupportLevelSupported},
					{Name: "embedding", SourceType: inspection.MilvusDataTypeFloatVector, TargetType: "vector(8)", Dimension: 8, SupportLevel: inspection.SupportLevelSupported},
				},
				Indexes: []inspection.MilvusIndexPlan{
					{Field: "embedding", SourceIndexType: "FLAT", TargetIndexType: "flat", SupportLevel: inspection.SupportLevelSupported},
				},
			},
		},
	}

	plan, err := BuildPGVectorSchemaPlan(inspectionPlan, PGVectorSchemaPlannerOptions{TargetSchema: "public"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(plan.Tables) != 1 {
		t.Fatalf("table count: got %d", len(plan.Tables))
	}
	if len(plan.Tables[0].Indexes) != 0 {
		t.Fatalf("FLAT exact-scan should not produce physical pgvector indexes: %#v", plan.Tables[0].Indexes)
	}
}

func TestBuildPGVectorSchemaPlanRejectsUnsupportedInspectionVersion(t *testing.T) {
	_, err := BuildPGVectorSchemaPlan(inspection.MilvusInspectionPlan{SchemaVersion: "future"}, PGVectorSchemaPlannerOptions{})
	if err == nil || !strings.Contains(err.Error(), "unsupported inspection schema version") {
		t.Fatalf("expected unsupported version error, got %v", err)
	}
}

func TestRenderCreateTableSQL(t *testing.T) {
	table := PGVectorTablePlan{
		TargetSchema: "public",
		TargetTable:  "items",
		Columns: []PGVectorColumnPlan{
			{TargetColumn: "id", TargetType: "varchar(64)", PrimaryKey: true},
			{TargetColumn: "embedding", TargetType: "vector(8)", Nullable: false},
		},
	}
	sql, err := RenderCreateTableSQL(table)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := "CREATE EXTENSION IF NOT EXISTS vector;\nCREATE TABLE IF NOT EXISTS public.items (\n  id varchar(64) PRIMARY KEY,\n  embedding vector(8) NOT NULL\n);"
	if sql != want {
		t.Fatalf("SQL mismatch:\ngot:\n%s\nwant:\n%s", sql, want)
	}
}

func TestRenderPGVectorIndexSQL(t *testing.T) {
	index := PGVectorIndexPlan{TargetSchema: "public", TargetTable: "items", TargetColumn: "embedding", TargetIndex: "items_embedding_hnsw_idx", TargetIndexType: "hnsw", TargetOps: "vector_cosine_ops"}
	sql, err := RenderCreateIndexSQL(index)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := "CREATE INDEX IF NOT EXISTS items_embedding_hnsw_idx ON public.items USING hnsw (embedding vector_cosine_ops);"
	if sql != want {
		t.Fatalf("SQL mismatch: got %q want %q", sql, want)
	}
}

func TestBuildPGVectorSchemaPlanRejectsMaliciousTargetTypeInjection(t *testing.T) {
	maliciousType := "text); DROP TABLE users;--"
	inspectionPlan := inspection.MilvusInspectionPlan{
		SchemaVersion: inspection.MilvusInspectionSchemaVersion,
		Collections: []inspection.MilvusCollectionPlan{{
			Name:       "items",
			PrimaryKey: "id",
			Fields: []inspection.MilvusFieldPlan{
				{Name: "id", SourceType: inspection.MilvusDataTypeInt64, TargetType: "bigint", PrimaryKey: true, SupportLevel: inspection.SupportLevelSupported},
				{Name: "payload", SourceType: inspection.MilvusDataTypeVarChar, TargetType: maliciousType, SupportLevel: inspection.SupportLevelSupported},
			},
		}},
	}

	_, err := BuildPGVectorSchemaPlan(inspectionPlan, PGVectorSchemaPlannerOptions{TargetSchema: "public"})
	if err == nil {
		t.Fatal("expected malicious target type to be rejected by the type whitelist")
	}
	if !strings.Contains(err.Error(), maliciousType) || !strings.Contains(err.Error(), "payload") {
		t.Fatalf("error should identify the offending field and target type value, got %v", err)
	}
}

func TestBuildPGVectorSchemaPlanRejectsUnknownTargetIndexType(t *testing.T) {
	maliciousIndexType := "gin); DROP TABLE users;--"
	inspectionPlan := inspectionPlanWithVectorIndexFixture(maliciousIndexType, "vector_cosine_ops")

	_, err := BuildPGVectorSchemaPlan(inspectionPlan, PGVectorSchemaPlannerOptions{TargetSchema: "public"})
	if err == nil {
		t.Fatal("expected unknown target index type to be rejected by the index whitelist")
	}
	if !strings.Contains(err.Error(), maliciousIndexType) || !strings.Contains(err.Error(), "embedding") {
		t.Fatalf("error should identify the offending field and index type value, got %v", err)
	}
}

func TestBuildPGVectorSchemaPlanRejectsMaliciousTargetOpsInjection(t *testing.T) {
	maliciousOps := "vector_cosine_ops); DROP TABLE users;--"
	inspectionPlan := inspectionPlanWithVectorIndexFixture("hnsw", maliciousOps)

	_, err := BuildPGVectorSchemaPlan(inspectionPlan, PGVectorSchemaPlannerOptions{TargetSchema: "public"})
	if err == nil {
		t.Fatal("expected malicious target ops to be rejected by the operator class whitelist")
	}
	if !strings.Contains(err.Error(), maliciousOps) || !strings.Contains(err.Error(), "embedding") {
		t.Fatalf("error should identify the offending field and operator class value, got %v", err)
	}
}

func TestBuildPGVectorSchemaPlanAcceptsAllInspectionTargetTypesAndIndexWhitelist(t *testing.T) {
	fields := []inspection.MilvusFieldPlan{
		{Name: "id", SourceType: inspection.MilvusDataTypeInt64, TargetType: "bigint", PrimaryKey: true, SupportLevel: inspection.SupportLevelSupported},
		{Name: "flag", SourceType: inspection.MilvusDataTypeBool, TargetType: "boolean", SupportLevel: inspection.SupportLevelSupported},
		{Name: "tiny", SourceType: inspection.MilvusDataTypeInt8, TargetType: "smallint", SupportLevel: inspection.SupportLevelSupported},
		{Name: "count", SourceType: inspection.MilvusDataTypeInt32, TargetType: "integer", SupportLevel: inspection.SupportLevelSupported},
		{Name: "score", SourceType: inspection.MilvusDataTypeFloat, TargetType: "real", SupportLevel: inspection.SupportLevelSupported},
		{Name: "ratio", SourceType: inspection.MilvusDataTypeDouble, TargetType: "double precision", SupportLevel: inspection.SupportLevelSupported},
		{Name: "title", SourceType: inspection.MilvusDataTypeVarChar, TargetType: "varchar(64)", MaxLength: 64, SupportLevel: inspection.SupportLevelSupported},
		{Name: "body", SourceType: inspection.MilvusDataTypeVarChar, TargetType: "text", SupportLevel: inspection.SupportLevelSupported},
		{Name: "meta", SourceType: inspection.MilvusDataTypeJSON, TargetType: "jsonb", SupportLevel: inspection.SupportLevelSupported},
		{Name: "embedding", SourceType: inspection.MilvusDataTypeFloatVector, TargetType: "vector(8)", Dimension: 8, SupportLevel: inspection.SupportLevelSupported},
		{Name: "embedding_l2", SourceType: inspection.MilvusDataTypeFloatVector, TargetType: "vector(8)", Dimension: 8, SupportLevel: inspection.SupportLevelSupported},
		{Name: "embedding_ip", SourceType: inspection.MilvusDataTypeFloatVector, TargetType: "vector(8)", Dimension: 8, SupportLevel: inspection.SupportLevelSupported},
		{Name: "embedding_unreviewed", SourceType: inspection.MilvusDataTypeFloatVector, TargetType: "vector(8)", Dimension: 8, SupportLevel: inspection.SupportLevelSupported},
		{Name: "raw_embedding", SourceType: inspection.MilvusDataTypeFloatVector, TargetType: "vector", SupportLevel: inspection.SupportLevelDegraded},
		{Name: "binary_embedding", SourceType: inspection.MilvusDataTypeBinaryVector, TargetType: "bytea", SupportLevel: inspection.SupportLevelDegraded},
	}
	indexes := []inspection.MilvusIndexPlan{
		{Field: "embedding", SourceIndexType: "HNSW", SourceMetric: "COSINE", TargetIndexType: "hnsw", TargetOps: "vector_cosine_ops", SupportLevel: inspection.SupportLevelDegraded},
		{Field: "embedding_l2", SourceIndexType: "IVF_FLAT", SourceMetric: "L2", TargetIndexType: "ivfflat", TargetOps: "vector_l2_ops", SupportLevel: inspection.SupportLevelDegraded},
		{Field: "embedding_ip", SourceIndexType: "HNSW", SourceMetric: "IP", TargetIndexType: "hnsw", TargetOps: "vector_ip_ops", SupportLevel: inspection.SupportLevelDegraded},
		{Field: "embedding_unreviewed", SourceIndexType: "HNSW", SourceMetric: "JACCARD", TargetIndexType: "hnsw", TargetOps: "", SupportLevel: inspection.SupportLevelDegraded},
	}
	inspectionPlan := inspection.MilvusInspectionPlan{
		SchemaVersion: inspection.MilvusInspectionSchemaVersion,
		Collections: []inspection.MilvusCollectionPlan{{
			Name:       "items",
			PrimaryKey: "id",
			Fields:     fields,
			Indexes:    indexes,
		}},
	}

	plan, err := BuildPGVectorSchemaPlan(inspectionPlan, PGVectorSchemaPlannerOptions{TargetSchema: "public"})
	if err != nil {
		t.Fatalf("all inspection-produced target types must pass the whitelist, got error: %v", err)
	}
	if len(plan.Tables) != 1 || len(plan.Tables[0].Columns) != len(fields) {
		t.Fatalf("expected one table with %d columns, got %#v", len(fields), plan.Tables)
	}
	if len(plan.Tables[0].Indexes) != len(indexes) {
		t.Fatalf("expected %d index plans, got %#v", len(indexes), plan.Tables[0].Indexes)
	}
	for _, index := range plan.Tables[0].Indexes {
		if index.CreateIndexSQL == "" {
			t.Fatalf("whitelisted index should render SQL: %#v", index)
		}
	}
}

func TestBuildPGVectorSchemaPlanPreservesMetadataOnlyIndexWarnings(t *testing.T) {
	warning := "Milvus index type \"DISKANN\" is metadata-only in phase one"
	inspectionPlan := inspection.MilvusInspectionPlan{
		SchemaVersion: inspection.MilvusInspectionSchemaVersion,
		Collections: []inspection.MilvusCollectionPlan{{
			Name:       "items",
			PrimaryKey: "id",
			Fields: []inspection.MilvusFieldPlan{
				{Name: "id", SourceType: inspection.MilvusDataTypeInt64, TargetType: "bigint", PrimaryKey: true, SupportLevel: inspection.SupportLevelSupported},
				{Name: "embedding", SourceType: inspection.MilvusDataTypeFloatVector, TargetType: "vector(8)", Dimension: 8, SupportLevel: inspection.SupportLevelSupported},
			},
			Indexes: []inspection.MilvusIndexPlan{
				{Field: "embedding", SourceIndexType: "DISKANN", SupportLevel: inspection.SupportLevelUnsupported, Warning: warning},
			},
		}},
	}

	plan, err := BuildPGVectorSchemaPlan(inspectionPlan, PGVectorSchemaPlannerOptions{TargetSchema: "public"})
	if err != nil {
		t.Fatalf("metadata-only index warning should not block schema planning: %v", err)
	}
	if len(plan.Tables) != 1 {
		t.Fatalf("expected one table, got %#v", plan.Tables)
	}
	if len(plan.Tables[0].Indexes) != 0 {
		t.Fatalf("metadata-only index should not produce executable pgvector index plans: %#v", plan.Tables[0].Indexes)
	}
	if !containsString(plan.Tables[0].Warnings, warning) {
		t.Fatalf("expected table warnings to include metadata-only index warning %q, got %#v", warning, plan.Tables[0].Warnings)
	}
	if plan.Summary.WarningCount != 1 || plan.Summary.UnsupportedFeatureCount != 0 {
		t.Fatalf("summary should count preserved warning without executable unsupported index, got %#v", plan.Summary)
	}
}

func TestBuildPGVectorSchemaPlanRejectsCollectionsNormalizingToSameTargetTable(t *testing.T) {
	inspectionPlan := inspection.MilvusInspectionPlan{
		SchemaVersion: inspection.MilvusInspectionSchemaVersion,
		Collections: []inspection.MilvusCollectionPlan{
			{
				Name:   "Items",
				Fields: []inspection.MilvusFieldPlan{{Name: "id", SourceType: inspection.MilvusDataTypeInt64, TargetType: "bigint", PrimaryKey: true, SupportLevel: inspection.SupportLevelSupported}},
			},
			{
				Name:   "items",
				Fields: []inspection.MilvusFieldPlan{{Name: "id", SourceType: inspection.MilvusDataTypeInt64, TargetType: "bigint", PrimaryKey: true, SupportLevel: inspection.SupportLevelSupported}},
			},
		},
	}

	_, err := BuildPGVectorSchemaPlan(inspectionPlan, PGVectorSchemaPlannerOptions{TargetSchema: "public"})
	if err == nil {
		t.Fatal("expected duplicate target table error for collections that normalize to the same name")
	}
	for _, fragment := range []string{`"Items"`, `"items"`, `target table "items"`} {
		if !strings.Contains(err.Error(), fragment) {
			t.Fatalf("error %q should contain %q", err.Error(), fragment)
		}
	}
}

func inspectionPlanWithVectorIndexFixture(targetIndexType, targetOps string) inspection.MilvusInspectionPlan {
	return inspection.MilvusInspectionPlan{
		SchemaVersion: inspection.MilvusInspectionSchemaVersion,
		Collections: []inspection.MilvusCollectionPlan{{
			Name:       "items",
			PrimaryKey: "id",
			Fields: []inspection.MilvusFieldPlan{
				{Name: "id", SourceType: inspection.MilvusDataTypeInt64, TargetType: "bigint", PrimaryKey: true, SupportLevel: inspection.SupportLevelSupported},
				{Name: "embedding", SourceType: inspection.MilvusDataTypeFloatVector, TargetType: "vector(8)", Dimension: 8, SupportLevel: inspection.SupportLevelSupported},
			},
			Indexes: []inspection.MilvusIndexPlan{
				{Field: "embedding", SourceIndexType: "HNSW", SourceMetric: "COSINE", TargetIndexType: targetIndexType, TargetOps: targetOps, SupportLevel: inspection.SupportLevelDegraded},
			},
		}},
	}
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func assertColumn(t *testing.T, columns []PGVectorColumnPlan, source, target, targetType string, primaryKey bool) {
	t.Helper()
	for _, column := range columns {
		if column.SourceField == source && column.TargetColumn == target {
			if column.TargetType != targetType || column.PrimaryKey != primaryKey {
				t.Fatalf("column mismatch for %q: %#v", source, column)
			}
			return
		}
	}
	t.Fatalf("missing column source=%q target=%q in %#v", source, target, columns)
}
