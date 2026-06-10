package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/h3xwave/vdb-guardian/internal/engine"
	"github.com/h3xwave/vdb-guardian/internal/jobs"
	"github.com/h3xwave/vdb-guardian/internal/migration"
)

func TestParseMigrateAndVerifyOptions(t *testing.T) {
	options, err := parseMigrateAndVerifyOptions([]string{
		"--fixture", "testdata/migration/synthetic-small.json",
		"--milvus-address", "localhost:19530",
		"--source-collection", "source_items",
		"--milvus-id-field", "vector_id",
		"--milvus-vector-field", "embedding",
		"--pgvector-connection-url", "local-placeholder",
		"--target-table", "target_items",
		"--pgvector-id-column", "vector_id",
		"--pgvector-vector-column", "embedding",
		"--artifact-dir", "/tmp/vdb-guardian-run",
		"--job-id", "mv-smoke",
		"--dimension", "8",
		"--batch-size", "25",
		"--top-k", "3",
		"--expand-k", "5",
		"--stable-k", "2",
		"--boundary-k", "1",
		"--metric", "l2",
	})
	if err != nil {
		t.Fatalf("parseMigrateAndVerifyOptions returned error: %v", err)
	}
	if options.FixturePath != "testdata/migration/synthetic-small.json" {
		t.Fatalf("unexpected fixture path: %s", options.FixturePath)
	}
	if options.Migrate.MilvusConfig.Address != "localhost:19530" {
		t.Fatalf("unexpected milvus address: %s", options.Migrate.MilvusConfig.Address)
	}
	if options.Migrate.MigrationConfig.SourceCollection != "source_items" || options.Migrate.MigrationConfig.TargetTable != "target_items" {
		t.Fatalf("unexpected migration config: %+v", options.Migrate.MigrationConfig)
	}
	if options.Migrate.PGVectorConfig.ConnectionURL != "local-placeholder" {
		t.Fatalf("unexpected connection URL: %s", options.Migrate.PGVectorConfig.ConnectionURL)
	}
	if options.Migrate.PGVectorConfig.WriteMode != "batch-upsert" {
		t.Fatalf("unexpected pgvector write mode: %q", options.Migrate.PGVectorConfig.WriteMode)
	}
	if options.Migrate.MigrationConfig.WriteModeRequested != "batch-upsert" {
		t.Fatalf("unexpected migration write mode requested: %q", options.Migrate.MigrationConfig.WriteModeRequested)
	}
	if options.ArtifactDir != "/tmp/vdb-guardian-run" || options.JobID != "mv-smoke" {
		t.Fatalf("unexpected artifact options: %+v", options)
	}
	if options.TopK != 3 || options.ExpandK != 5 || options.StableK != 2 || options.BoundaryK != 1 {
		t.Fatalf("unexpected fingerprint options: %+v", options)
	}
	if options.Metric != "l2" {
		t.Fatalf("unexpected metric: %s", options.Metric)
	}
}

func TestParseMigrateAndVerifyOptionsAcceptsExplicitPGVectorWriteModes(t *testing.T) {
	for _, mode := range []string{"copy", "auto"} {
		t.Run(mode, func(t *testing.T) {
			options, err := parseMigrateAndVerifyOptions([]string{
				"--fixture", "fixture.json",
				"--milvus-address", "localhost:19530",
				"--pgvector-connection-url", "local-placeholder",
				"--artifact-dir", t.TempDir(),
				"--dimension", "8",
				"--pgvector-write-mode", mode,
			})
			if err != nil {
				t.Fatalf("parseMigrateAndVerifyOptions returned error: %v", err)
			}
			if options.Migrate.PGVectorConfig.WriteMode != mode || options.Migrate.MigrationConfig.WriteModeRequested != mode {
				t.Fatalf("expected write mode %q to be propagated, got pgvector=%q requested=%q", mode, options.Migrate.PGVectorConfig.WriteMode, options.Migrate.MigrationConfig.WriteModeRequested)
			}
		})
	}
}

func TestRunMigrateAndVerifyRejectsInvalidPGVectorWriteModeBeforeSteps(t *testing.T) {
	steps := &fakeMigrateAndVerifySteps{}
	_, err := runMigrateAndVerifyWithSteps(context.Background(), []string{
		"--fixture", "fixture.json",
		"--milvus-address", "localhost:19530",
		"--pgvector-connection-url", "local-placeholder",
		"--artifact-dir", t.TempDir(),
		"--dimension", "8",
		"--pgvector-write-mode", "stream",
	}, steps)
	if err == nil || !strings.Contains(err.Error(), "pgvector-write-mode") {
		t.Fatalf("expected pgvector-write-mode validation error, got %v", err)
	}
	if steps.migrated || steps.resetTarget {
		t.Fatalf("steps should not run for invalid write mode: %+v", steps)
	}
}

func TestParseMigrateAndVerifyOptionsParsesResetTarget(t *testing.T) {
	options, err := parseMigrateAndVerifyOptions([]string{
		"--fixture", "fixture.json",
		"--milvus-address", "localhost:19530",
		"--pgvector-connection-url", "local-placeholder",
		"--artifact-dir", "/tmp/vdb-guardian-run",
		"--dimension", "8",
		"--reset-target",
	})
	if err != nil {
		t.Fatalf("parseMigrateAndVerifyOptions returned error: %v", err)
	}
	if !options.ResetTarget {
		t.Fatal("expected reset-target flag to enable target reset")
	}
}

func TestParseMigrateAndVerifyOptionsParsesRecordMapping(t *testing.T) {
	options, err := parseMigrateAndVerifyOptions([]string{
		"--fixture", "fixture.json",
		"--milvus-address", "localhost:19530",
		"--pgvector-connection-url", "local-placeholder",
		"--artifact-dir", t.TempDir(),
		"--dimension", "8",
		"--record-mapping", "/tmp/record-mapping.json",
	})
	if err != nil {
		t.Fatalf("parseMigrateAndVerifyOptions returned error: %v", err)
	}
	if options.Migrate.RecordMappingPath != "/tmp/record-mapping.json" {
		t.Fatalf("record mapping path = %q", options.Migrate.RecordMappingPath)
	}
}

func TestParseMigrateAndVerifyOptionsParsesCheckpointAndResume(t *testing.T) {
	options, err := parseMigrateAndVerifyOptions([]string{
		"--fixture", "fixture.json",
		"--milvus-address", "localhost:19530",
		"--pgvector-connection-url", "local-placeholder",
		"--artifact-dir", t.TempDir(),
		"--dimension", "8",
		"--checkpoint-path", "/tmp/migrate-checkpoint.json",
		"--resume-from", "/tmp/previous-checkpoint.json",
	})
	if err != nil {
		t.Fatalf("parseMigrateAndVerifyOptions returned error: %v", err)
	}
	if options.Migrate.CheckpointPath != "/tmp/migrate-checkpoint.json" || options.Migrate.ResumeFromPath != "/tmp/previous-checkpoint.json" {
		t.Fatalf("unexpected checkpoint options: %+v", options.Migrate)
	}
	if options.Migrate.MigrationConfig.CheckpointPath != "/tmp/migrate-checkpoint.json" {
		t.Fatalf("checkpoint path not forwarded to migration config: %+v", options.Migrate.MigrationConfig)
	}
}

func TestParseMigrateAndVerifyOptionsDefaultsCheckpointToResumePath(t *testing.T) {
	options, err := parseMigrateAndVerifyOptions([]string{
		"--fixture", "fixture.json",
		"--milvus-address", "localhost:19530",
		"--pgvector-connection-url", "local-placeholder",
		"--artifact-dir", t.TempDir(),
		"--dimension", "8",
		"--resume-from", "/tmp/migrate-checkpoint.json",
	})
	if err != nil {
		t.Fatalf("parseMigrateAndVerifyOptions returned error: %v", err)
	}
	if options.Migrate.CheckpointPath != "/tmp/migrate-checkpoint.json" || options.Migrate.ResumeFromPath != "/tmp/migrate-checkpoint.json" {
		t.Fatalf("unexpected checkpoint defaults: %+v", options.Migrate)
	}
}

func TestParseMigrateAndVerifyOptionsRejectsResetTargetWithResume(t *testing.T) {
	_, err := parseMigrateAndVerifyOptions([]string{
		"--fixture", "fixture.json",
		"--milvus-address", "localhost:19530",
		"--pgvector-connection-url", "local-placeholder",
		"--artifact-dir", t.TempDir(),
		"--dimension", "8",
		"--resume-from", "/tmp/migrate-checkpoint.json",
		"--reset-target",
	})
	if err == nil || !strings.Contains(err.Error(), "reset-target") {
		t.Fatalf("expected reset-target/resume validation error, got %v", err)
	}
}

func TestRunMigrateAndVerifyPassesCheckpointOptionsToMigration(t *testing.T) {
	artifactDir := t.TempDir()
	fake := &fakeMigrateAndVerifySteps{}
	_, err := runMigrateAndVerifyWithSteps(context.Background(), []string{
		"--fixture", "fixture.json",
		"--milvus-address", "localhost:19530",
		"--pgvector-connection-url", "local-placeholder",
		"--artifact-dir", artifactDir,
		"--dimension", "8",
		"--checkpoint-path", filepath.Join(artifactDir, "checkpoint.json"),
		"--resume-from", filepath.Join(artifactDir, "checkpoint.json"),
	}, fake)
	if err != nil {
		t.Fatalf("runMigrateAndVerifyWithSteps returned error: %v", err)
	}
	if fake.migrateCheckpointPath == "" || fake.migrateResumeFromPath == "" {
		t.Fatalf("expected checkpoint options to reach migrate step: %+v", fake)
	}
}

func TestRunMigrateAndVerifyUsesRecordMappingNamesForAllVerificationSteps(t *testing.T) {
	artifactDir := t.TempDir()
	mappingPath := filepath.Join(artifactDir, "record-mapping.json")
	mappingPlan := migrateRecordMappingFixture()
	mappingPlan.Mappings[0].SourceCollection = "products_source"
	mappingPlan.Mappings[0].TargetTable = "products_target"
	writeJSONFixture(t, mappingPath, mappingPlan)
	fake := &fakeMigrateAndVerifySteps{targetCount: 100}
	result, err := runMigrateAndVerifyWithSteps(context.Background(), []string{
		"--fixture", "fixture.json",
		"--milvus-address", "localhost:19530",
		"--source-collection", "items",
		"--pgvector-connection-url", "local-placeholder",
		"--target-table", "items",
		"--artifact-dir", artifactDir,
		"--dimension", "8",
		"--record-mapping", mappingPath,
		"--reset-target",
		"--strict-count",
	}, fake)
	if err != nil {
		t.Fatalf("runMigrateAndVerifyWithSteps returned error: %v", err)
	}
	if fake.resetTargetTable != "products_target" {
		t.Fatalf("reset-target should truncate the mapping table, got %q", fake.resetTargetTable)
	}
	if fake.countTargetTable != "products_target" {
		t.Fatalf("strict-count should count the mapping table, got %q", fake.countTargetTable)
	}
	if fake.sourceArtifactCollection != "products_source" {
		t.Fatalf("source fingerprint should read the mapping collection, got %q", fake.sourceArtifactCollection)
	}
	if fake.targetArtifactTable != "products_target" {
		t.Fatalf("target fingerprint should read the mapping table, got %q", fake.targetArtifactTable)
	}
	if result.Migration.SourceCollection != "products_source" || result.Migration.TargetTable != "products_target" {
		t.Fatalf("migration step should receive mapping names, got %+v", result.Migration)
	}
}

func TestRunMigrateAndVerifyKeepsFlagCollectionAndTableWithoutRecordMapping(t *testing.T) {
	fake := &fakeMigrateAndVerifySteps{targetCount: 100}
	_, err := runMigrateAndVerifyWithSteps(context.Background(), []string{
		"--fixture", "fixture.json",
		"--milvus-address", "localhost:19530",
		"--source-collection", "flag_source",
		"--pgvector-connection-url", "local-placeholder",
		"--target-table", "flag_target",
		"--artifact-dir", t.TempDir(),
		"--dimension", "8",
		"--reset-target",
		"--strict-count",
	}, fake)
	if err != nil {
		t.Fatalf("runMigrateAndVerifyWithSteps returned error: %v", err)
	}
	if fake.resetTargetTable != "flag_target" || fake.countTargetTable != "flag_target" || fake.targetArtifactTable != "flag_target" {
		t.Fatalf("target steps should keep the flag table without a mapping, got %+v", fake)
	}
	if fake.sourceArtifactCollection != "flag_source" {
		t.Fatalf("source fingerprint should keep the flag collection without a mapping, got %q", fake.sourceArtifactCollection)
	}
}

func TestRunMigrateAndVerifyFailsBeforeStepsWhenRecordMappingIsInvalid(t *testing.T) {
	fixtureDir := t.TempDir()
	blockedPath := filepath.Join(fixtureDir, "blocked-mapping.json")
	blockedPlan := migrateRecordMappingFixture()
	blockedPlan.Status = migration.RecordMappingStatusFail
	writeJSONFixture(t, blockedPath, blockedPlan)
	malformedPath := filepath.Join(fixtureDir, "malformed-mapping.json")
	if err := os.WriteFile(malformedPath, []byte("{not json"), 0o600); err != nil {
		t.Fatalf("write malformed mapping fixture: %v", err)
	}
	tests := []struct {
		name string
		path string
		want string
	}{
		{name: "missing file", path: filepath.Join(fixtureDir, "missing-mapping.json"), want: "record mapping"},
		{name: "malformed json", path: malformedPath, want: "record mapping"},
		{name: "blocking status", path: blockedPath, want: "record mapping status"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fake := &fakeMigrateAndVerifySteps{}
			_, err := runMigrateAndVerifyWithSteps(context.Background(), []string{
				"--fixture", "fixture.json",
				"--milvus-address", "localhost:19530",
				"--pgvector-connection-url", "local-placeholder",
				"--artifact-dir", t.TempDir(),
				"--dimension", "8",
				"--record-mapping", tt.path,
				"--reset-target",
			}, fake)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("expected %q error, got %v", tt.want, err)
			}
			if len(fake.calls) != 0 {
				t.Fatalf("expected no steps to run before mapping failure, got %v", fake.calls)
			}
		})
	}
}

func TestRunMigrateAndVerifyFailsBeforeStepsWhenRecordMappingIdentifiersAreInvalid(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(plan *migration.RecordMappingPlan)
		want   string
	}{
		{
			name: "empty target table",
			mutate: func(plan *migration.RecordMappingPlan) {
				plan.Mappings[0].TargetTable = ""
			},
			want: "target table",
		},
		{
			name: "empty source collection",
			mutate: func(plan *migration.RecordMappingPlan) {
				plan.Mappings[0].SourceCollection = ""
			},
			want: "source collection",
		},
		{
			name: "source collection with illegal characters",
			mutate: func(plan *migration.RecordMappingPlan) {
				plan.Mappings[0].SourceCollection = "items; drop"
			},
			want: "source collection",
		},
		{
			name: "target table with illegal characters",
			mutate: func(plan *migration.RecordMappingPlan) {
				plan.Mappings[0].TargetTable = "items; drop"
			},
			want: "target table",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mappingPath := filepath.Join(t.TempDir(), "record-mapping.json")
			mappingPlan := migrateRecordMappingFixture()
			tt.mutate(&mappingPlan)
			writeJSONFixture(t, mappingPath, mappingPlan)
			fake := &fakeMigrateAndVerifySteps{}
			_, err := runMigrateAndVerifyWithSteps(context.Background(), []string{
				"--fixture", "fixture.json",
				"--milvus-address", "localhost:19530",
				"--pgvector-connection-url", "local-placeholder",
				"--artifact-dir", t.TempDir(),
				"--dimension", "8",
				"--record-mapping", mappingPath,
				"--reset-target",
			}, fake)
			if err == nil || !strings.Contains(err.Error(), tt.want) || !strings.Contains(err.Error(), "non-empty identifier") {
				t.Fatalf("expected non-empty identifier error mentioning %q, got %v", tt.want, err)
			}
			if len(fake.calls) != 0 {
				t.Fatalf("expected no steps to run before mapping validation failure, got %v", fake.calls)
			}
		})
	}
}

func TestParseMigrateAndVerifyOptionsParsesFullRecordCompare(t *testing.T) {
	options, err := parseMigrateAndVerifyOptions([]string{
		"--fixture", "fixture.json",
		"--milvus-address", "localhost:19530",
		"--pgvector-connection-url", "local-placeholder",
		"--artifact-dir", t.TempDir(),
		"--dimension", "8",
		"--record-mapping", "/tmp/record-mapping.json",
		"--full-record-compare",
	})
	if err != nil {
		t.Fatalf("parseMigrateAndVerifyOptions returned error: %v", err)
	}
	if !options.FullRecordCompare {
		t.Fatal("expected full-record-compare flag to be enabled")
	}
}

func TestParseMigrateAndVerifyOptionsRequiresRecordMappingForFullRecordCompare(t *testing.T) {
	_, err := parseMigrateAndVerifyOptions([]string{
		"--fixture", "fixture.json",
		"--milvus-address", "localhost:19530",
		"--pgvector-connection-url", "local-placeholder",
		"--artifact-dir", t.TempDir(),
		"--dimension", "8",
		"--full-record-compare",
	})
	if err == nil || !strings.Contains(err.Error(), "record-mapping") {
		t.Fatalf("expected record-mapping error, got %v", err)
	}
}

func TestParseMigrateAndVerifyOptionsParsesStrictCount(t *testing.T) {
	options, err := parseMigrateAndVerifyOptions([]string{
		"--fixture", "fixture.json",
		"--milvus-address", "localhost:19530",
		"--pgvector-connection-url", "local-placeholder",
		"--artifact-dir", "/tmp/vdb-guardian-run",
		"--dimension", "8",
		"--strict-count",
	})
	if err != nil {
		t.Fatalf("parseMigrateAndVerifyOptions returned error: %v", err)
	}
	if !options.StrictCount {
		t.Fatal("expected strict-count flag to enable count validation")
	}
}

func TestParseMigrateAndVerifyOptionsParsesThresholds(t *testing.T) {
	options, err := parseMigrateAndVerifyOptions([]string{
		"--fixture", "fixture.json",
		"--milvus-address", "localhost:19530",
		"--pgvector-connection-url", "local-placeholder",
		"--artifact-dir", "/tmp/vdb-guardian-run",
		"--dimension", "8",
		"--min-consistency-score", "0.999",
		"--max-fingerprint-distance", "0.001",
	})
	if err != nil {
		t.Fatalf("parseMigrateAndVerifyOptions returned error: %v", err)
	}
	if options.MinConsistencyScore != 0.999 || options.MaxFingerprintDistance != 0.001 {
		t.Fatalf("unexpected thresholds: %+v", options)
	}
}

func TestParseMigrateAndVerifyOptionsRejectsMissingRequiredFlags(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want string
	}{
		{name: "missing fixture", args: []string{"--milvus-address", "localhost:19530", "--pgvector-connection-url", "local-placeholder", "--artifact-dir", "/tmp/out", "--dimension", "8"}, want: "fixture"},
		{name: "missing milvus address", args: []string{"--fixture", "fixture.json", "--pgvector-connection-url", "local-placeholder", "--artifact-dir", "/tmp/out", "--dimension", "8"}, want: "milvus-address"},
		{name: "missing connection url", args: []string{"--fixture", "fixture.json", "--milvus-address", "localhost:19530", "--artifact-dir", "/tmp/out", "--dimension", "8"}, want: "pgvector-connection-url"},
		{name: "missing artifact dir", args: []string{"--fixture", "fixture.json", "--milvus-address", "localhost:19530", "--pgvector-connection-url", "local-placeholder", "--dimension", "8"}, want: "artifact-dir"},
		{name: "bad dimension", args: []string{"--fixture", "fixture.json", "--milvus-address", "localhost:19530", "--pgvector-connection-url", "local-placeholder", "--artifact-dir", "/tmp/out", "--dimension", "0"}, want: "dimension"},
		{name: "bad expand", args: []string{"--fixture", "fixture.json", "--milvus-address", "localhost:19530", "--pgvector-connection-url", "local-placeholder", "--artifact-dir", "/tmp/out", "--dimension", "8", "--top-k", "3", "--expand-k", "3", "--boundary-k", "1"}, want: "expand-k"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := parseMigrateAndVerifyOptions(tt.args)
			if err == nil {
				t.Fatal("expected invalid options to fail")
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("expected %q error, got %v", tt.want, err)
			}
		})
	}
}

func TestParseMigrateAndVerifyOptionsRejectsInvalidThresholds(t *testing.T) {
	baseArgs := []string{
		"--fixture", "fixture.json",
		"--milvus-address", "localhost:19530",
		"--pgvector-connection-url", "local-placeholder",
		"--artifact-dir", "/tmp/vdb-guardian-run",
		"--dimension", "8",
	}
	tests := []struct {
		name string
		args []string
	}{
		{
			name: "min consistency below zero",
			args: append(append([]string{}, baseArgs...), "--min-consistency-score", "-0.1"),
		},
		{
			name: "max fingerprint distance above one",
			args: append(append([]string{}, baseArgs...), "--max-fingerprint-distance", "1.1"),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := parseMigrateAndVerifyOptions(tt.args); err == nil {
				t.Fatal("expected invalid threshold to be rejected")
			}
		})
	}
}

func TestRunMigrateAndVerifyWithInjectedSteps(t *testing.T) {
	artifactDir := t.TempDir()
	fake := &fakeMigrateAndVerifySteps{}
	result, err := runMigrateAndVerifyWithSteps(context.Background(), []string{
		"--fixture", "fixture.json",
		"--milvus-address", "localhost:19530",
		"--source-collection", "items",
		"--pgvector-connection-url", "local-placeholder",
		"--target-table", "items",
		"--artifact-dir", artifactDir,
		"--job-id", "mv-smoke",
		"--dimension", "8",
	}, fake)
	if err != nil {
		t.Fatalf("runMigrateAndVerifyWithSteps returned error: %v", err)
	}
	if !fake.migrated || !fake.sourceBuilt || !fake.targetBuilt || !fake.compared {
		t.Fatalf("expected all steps to run, got %+v", fake)
	}
	if result.Migration.RecordsRead != 100 || result.Migration.RecordsWritten != 100 {
		t.Fatalf("unexpected migration result: %+v", result.Migration)
	}
	if result.SourceFingerprintPath != filepath.Join(artifactDir, "mv-smoke-source-fingerprint.json") {
		t.Fatalf("unexpected source fingerprint path: %s", result.SourceFingerprintPath)
	}
	if result.TargetFingerprintPath != filepath.Join(artifactDir, "mv-smoke-target-fingerprint.json") {
		t.Fatalf("unexpected target fingerprint path: %s", result.TargetFingerprintPath)
	}
	if result.SourceFullRecordPath != "" || result.TargetFullRecordPath != "" || result.FullRecordComparePath != "" {
		t.Fatalf("expected full-record artifact paths to be empty by default: %+v", result)
	}
	if result.MarkdownReportPath != filepath.Join(artifactDir, "mv-smoke-report.md") {
		t.Fatalf("unexpected markdown report path: %s", result.MarkdownReportPath)
	}
	if result.DiagnosticJSONReportPath != filepath.Join(artifactDir, "mv-smoke-diagnostic-report.json") {
		t.Fatalf("unexpected diagnostic JSON report path: %s", result.DiagnosticJSONReportPath)
	}
	if result.HTMLReportPath != filepath.Join(artifactDir, "jobs", "mv-smoke", "reports", "report.html") {
		t.Fatalf("unexpected HTML report path: %s", result.HTMLReportPath)
	}
	if result.ArtifactManifestPath != filepath.Join(artifactDir, "jobs", "mv-smoke", "artifact-manifest.json") {
		t.Fatalf("unexpected artifact manifest path: %s", result.ArtifactManifestPath)
	}
	htmlInfo, err := os.Stat(result.HTMLReportPath)
	if err != nil {
		t.Fatalf("expected HTML report to be written: %v", err)
	}
	if htmlInfo.Mode().Perm() != 0o600 {
		t.Fatalf("expected HTML report mode 0600, got %o", htmlInfo.Mode().Perm())
	}
	manifestInfo, err := os.Stat(result.ArtifactManifestPath)
	if err != nil {
		t.Fatalf("expected artifact manifest to be written: %v", err)
	}
	if manifestInfo.Mode().Perm() != 0o600 {
		t.Fatalf("expected artifact manifest mode 0600, got %o", manifestInfo.Mode().Perm())
	}
	htmlData, err := os.ReadFile(result.HTMLReportPath)
	if err != nil {
		t.Fatalf("expected HTML report to be readable: %v", err)
	}
	if !strings.Contains(string(htmlData), "vdb-guardian migrate-and-verify report") || !strings.Contains(string(htmlData), "Quality gates passed") {
		t.Fatalf("unexpected HTML report contents:\n%s", string(htmlData))
	}
	manifestData, err := os.ReadFile(result.ArtifactManifestPath)
	if err != nil {
		t.Fatalf("expected artifact manifest to be readable: %v", err)
	}
	if !strings.Contains(string(manifestData), "\"schema_version\": \"artifact-manifest/v1\"") || !strings.Contains(string(manifestData), "\"html_report\"") {
		t.Fatalf("unexpected artifact manifest contents:\n%s", string(manifestData))
	}
	reportData, err := os.ReadFile(result.MarkdownReportPath)
	if err != nil {
		t.Fatalf("expected markdown report to be written: %v", err)
	}
	if !strings.Contains(string(reportData), "# vdb-guardian migrate-and-verify report") {
		t.Fatalf("unexpected markdown report contents:\n%s", string(reportData))
	}
	if !strings.Contains(string(reportData), "- Write mode requested: `batch-upsert`") || !strings.Contains(string(reportData), "- Write mode used: `batch-upsert`") {
		t.Fatalf("expected markdown report to include default write modes, got:\n%s", string(reportData))
	}
	diagnosticReportData, err := os.ReadFile(result.DiagnosticJSONReportPath)
	if err != nil {
		t.Fatalf("expected diagnostic JSON report to be written: %v", err)
	}
	if !strings.Contains(string(diagnosticReportData), "\"schema_version\": \"v1\"") || !strings.Contains(string(diagnosticReportData), "\"job_id\": \"mv-smoke\"") {
		t.Fatalf("unexpected diagnostic JSON report contents:\n%s", string(diagnosticReportData))
	}
	if !strings.Contains(string(diagnosticReportData), "\"write_mode_requested\": \"batch-upsert\"") || !strings.Contains(string(diagnosticReportData), "\"write_mode_used\": \"batch-upsert\"") {
		t.Fatalf("expected diagnostic JSON report to include default write modes, got:\n%s", string(diagnosticReportData))
	}
	if result.Verification.Output.ConsistencyScore != 1.0 {
		t.Fatalf("unexpected consistency score: %+v", result.Verification.Output)
	}
}

func TestRunMigrateAndVerifyRunsFullRecordCompareWhenEnabled(t *testing.T) {
	artifactDir := t.TempDir()
	mappingPath := filepath.Join(artifactDir, "record-mapping.json")
	writeJSONFixture(t, mappingPath, migrateRecordMappingFixture())
	fake := &fakeMigrateAndVerifySteps{}
	result, err := runMigrateAndVerifyWithSteps(context.Background(), []string{
		"--fixture", "fixture.json",
		"--milvus-address", "localhost:19530",
		"--pgvector-connection-url", "local-placeholder",
		"--artifact-dir", artifactDir,
		"--job-id", "mv-smoke",
		"--dimension", "8",
		"--record-mapping", mappingPath,
		"--full-record-compare",
	}, fake)
	if err != nil {
		t.Fatalf("runMigrateAndVerifyWithSteps returned error: %v", err)
	}
	want := []string{"migrate", "build-source", "build-target", "compare", "build-full-source", "build-full-target", "compare-full-records"}
	if strings.Join(fake.calls, ",") != strings.Join(want, ",") {
		t.Fatalf("unexpected call order: got %v want %v", fake.calls, want)
	}
	if result.SourceFullRecordPath != filepath.Join(artifactDir, "mv-smoke-source-full-records.json") {
		t.Fatalf("unexpected source full-record path: %s", result.SourceFullRecordPath)
	}
	if result.TargetFullRecordPath != filepath.Join(artifactDir, "mv-smoke-target-full-records.json") {
		t.Fatalf("unexpected target full-record path: %s", result.TargetFullRecordPath)
	}
	if result.FullRecordComparePath != filepath.Join(artifactDir, "mv-smoke-full-record-compare.json") {
		t.Fatalf("unexpected full-record compare path: %s", result.FullRecordComparePath)
	}
}

func TestRunMigrateAndVerifyPreservesReportsWhenFullRecordCompareFails(t *testing.T) {
	artifactDir := t.TempDir()
	mappingPath := filepath.Join(artifactDir, "record-mapping.json")
	writeJSONFixture(t, mappingPath, migrateRecordMappingFixture())
	fake := &fakeMigrateAndVerifySteps{fullCompareErr: errors.New("full-record mismatch")}
	result, err := runMigrateAndVerifyWithSteps(context.Background(), []string{
		"--fixture", "fixture.json",
		"--milvus-address", "localhost:19530",
		"--pgvector-connection-url", "local-placeholder",
		"--artifact-dir", artifactDir,
		"--dimension", "8",
		"--record-mapping", mappingPath,
		"--full-record-compare",
	}, fake)
	if err == nil || !strings.Contains(err.Error(), "full-record mismatch") {
		t.Fatalf("expected full-record compare error, got %v", err)
	}
	if !fake.fullSourceBuilt || !fake.fullTargetBuilt || !fake.fullCompared {
		t.Fatalf("expected full-record artifact and compare steps, got %+v", fake)
	}
	if result.MarkdownReportPath == "" || result.DiagnosticJSONReportPath == "" || result.FullRecordComparePath == "" {
		t.Fatalf("expected diagnostic paths to be preserved: %+v", result)
	}
	if _, statErr := os.Stat(result.MarkdownReportPath); statErr != nil {
		t.Fatalf("expected markdown report before full-record failure: %v", statErr)
	}
	if _, statErr := os.Stat(result.DiagnosticJSONReportPath); statErr != nil {
		t.Fatalf("expected diagnostic JSON before full-record failure: %v", statErr)
	}
}

func TestRunMigrateAndVerifyResetsTargetBeforeMigration(t *testing.T) {
	fake := &fakeMigrateAndVerifySteps{}
	_, err := runMigrateAndVerifyWithSteps(context.Background(), []string{
		"--fixture", "fixture.json",
		"--milvus-address", "localhost:19530",
		"--pgvector-connection-url", "local-placeholder",
		"--artifact-dir", "/tmp/vdb-guardian-run",
		"--dimension", "8",
		"--reset-target",
	}, fake)
	if err != nil {
		t.Fatalf("runMigrateAndVerifyWithSteps returned error: %v", err)
	}
	want := []string{"reset-target", "migrate", "build-source", "build-target", "compare"}
	if strings.Join(fake.calls, ",") != strings.Join(want, ",") {
		t.Fatalf("unexpected call order: got %v want %v", fake.calls, want)
	}
}

func TestRunMigrateAndVerifyDoesNotResetTargetByDefault(t *testing.T) {
	fake := &fakeMigrateAndVerifySteps{}
	_, err := runMigrateAndVerifyWithSteps(context.Background(), []string{
		"--fixture", "fixture.json",
		"--milvus-address", "localhost:19530",
		"--pgvector-connection-url", "local-placeholder",
		"--artifact-dir", "/tmp/vdb-guardian-run",
		"--dimension", "8",
	}, fake)
	if err != nil {
		t.Fatalf("runMigrateAndVerifyWithSteps returned error: %v", err)
	}
	if fake.resetTarget {
		t.Fatal("expected reset-target step to be skipped by default")
	}
}

func TestRunMigrateAndVerifyValidatesTargetCountWhenStrictCountEnabled(t *testing.T) {
	fake := &fakeMigrateAndVerifySteps{targetCount: 100}
	_, err := runMigrateAndVerifyWithSteps(context.Background(), []string{
		"--fixture", "fixture.json",
		"--milvus-address", "localhost:19530",
		"--pgvector-connection-url", "local-placeholder",
		"--artifact-dir", t.TempDir(),
		"--dimension", "8",
		"--strict-count",
	}, fake)
	if err != nil {
		t.Fatalf("runMigrateAndVerifyWithSteps returned error: %v", err)
	}
	want := []string{"migrate", "count-target", "build-source", "build-target", "compare"}
	if strings.Join(fake.calls, ",") != strings.Join(want, ",") {
		t.Fatalf("unexpected call order: got %v want %v", fake.calls, want)
	}
}

func TestRunMigrateAndVerifyFailsWhenStrictCountMismatches(t *testing.T) {
	fake := &fakeMigrateAndVerifySteps{targetCount: 99}
	_, err := runMigrateAndVerifyWithSteps(context.Background(), []string{
		"--fixture", "fixture.json",
		"--milvus-address", "localhost:19530",
		"--pgvector-connection-url", "local-placeholder",
		"--artifact-dir", t.TempDir(),
		"--dimension", "8",
		"--strict-count",
	}, fake)
	if err == nil || !strings.Contains(err.Error(), "strict count") {
		t.Fatalf("expected strict count mismatch error, got %v", err)
	}
	if fake.sourceBuilt || fake.targetBuilt || fake.compared {
		t.Fatalf("expected artifact and compare steps to be skipped, got %+v", fake)
	}
}

func TestRunMigrateAndVerifyFailsWhenConsistencyScoreBelowThreshold(t *testing.T) {
	artifactDir := t.TempDir()
	fake := &fakeMigrateAndVerifySteps{consistencyScore: 0.95}
	_, err := runMigrateAndVerifyWithSteps(context.Background(), []string{
		"--fixture", "fixture.json",
		"--milvus-address", "localhost:19530",
		"--pgvector-connection-url", "local-placeholder",
		"--artifact-dir", artifactDir,
		"--dimension", "8",
		"--min-consistency-score", "0.99",
	}, fake)
	if err == nil || !strings.Contains(err.Error(), "consistency score") {
		t.Fatalf("expected consistency score threshold error, got %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(artifactDir, "migrate-and-verify-report.md")); statErr != nil {
		t.Fatalf("expected report to be written before threshold failure: %v", statErr)
	}
}

func TestRunMigrateAndVerifyFailsWhenFingerprintDistanceAboveThreshold(t *testing.T) {
	fake := &fakeMigrateAndVerifySteps{consistencyScore: 1.0, fingerprintDistance: 0.02}
	_, err := runMigrateAndVerifyWithSteps(context.Background(), []string{
		"--fixture", "fixture.json",
		"--milvus-address", "localhost:19530",
		"--pgvector-connection-url", "local-placeholder",
		"--artifact-dir", t.TempDir(),
		"--dimension", "8",
		"--max-fingerprint-distance", "0.01",
	}, fake)
	if err == nil || !strings.Contains(err.Error(), "fingerprint distance") {
		t.Fatalf("expected fingerprint distance threshold error, got %v", err)
	}
}

func TestRunMigrateAndVerifyStopsWhenResetTargetFails(t *testing.T) {
	fake := &fakeMigrateAndVerifySteps{resetErr: errors.New("reset failed")}
	_, err := runMigrateAndVerifyWithSteps(context.Background(), []string{
		"--fixture", "fixture.json",
		"--milvus-address", "localhost:19530",
		"--pgvector-connection-url", "local-placeholder",
		"--artifact-dir", "/tmp/vdb-guardian-run",
		"--dimension", "8",
		"--reset-target",
	}, fake)
	if err == nil || !strings.Contains(err.Error(), "reset failed") {
		t.Fatalf("expected reset error, got %v", err)
	}
	if fake.migrated || fake.sourceBuilt || fake.targetBuilt || fake.compared {
		t.Fatalf("expected later steps to be skipped, got %+v", fake)
	}
}

func TestRunMigrateAndVerifyStopsOnStepError(t *testing.T) {
	fake := &fakeMigrateAndVerifySteps{migrateErr: errors.New("migrate failed")}
	_, err := runMigrateAndVerifyWithSteps(context.Background(), []string{
		"--fixture", "fixture.json",
		"--milvus-address", "localhost:19530",
		"--pgvector-connection-url", "local-placeholder",
		"--artifact-dir", "/tmp/vdb-guardian-run",
		"--dimension", "8",
	}, fake)
	if err == nil || !strings.Contains(err.Error(), "migrate failed") {
		t.Fatalf("expected migrate error, got %v", err)
	}
	if fake.sourceBuilt || fake.targetBuilt || fake.compared {
		t.Fatalf("expected later steps to be skipped, got %+v", fake)
	}
}

type fakeMigrateAndVerifySteps struct {
	calls                    []string
	resetTarget              bool
	migrated                 bool
	sourceBuilt              bool
	targetBuilt              bool
	compared                 bool
	fullSourceBuilt          bool
	fullTargetBuilt          bool
	fullCompared             bool
	targetCount              int64
	resetErr                 error
	migrateErr               error
	consistencyScore         float64
	fingerprintDistance      float64
	fullCompareErr           error
	migrateCheckpointPath    string
	migrateResumeFromPath    string
	resetTargetTable         string
	countTargetTable         string
	sourceArtifactCollection string
	targetArtifactTable      string
}

func (f *fakeMigrateAndVerifySteps) ResetTarget(ctx context.Context, options migrateAndVerifyOptions) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if f.resetErr != nil {
		return f.resetErr
	}
	f.calls = append(f.calls, "reset-target")
	f.resetTarget = true
	f.resetTargetTable = options.Migrate.MigrationConfig.TargetTable
	return nil
}

func (f *fakeMigrateAndVerifySteps) Migrate(ctx context.Context, options migrateOptions) (migration.VectorMigrationResult, error) {
	if err := ctx.Err(); err != nil {
		return migration.VectorMigrationResult{}, err
	}
	if f.migrateErr != nil {
		return migration.VectorMigrationResult{}, f.migrateErr
	}
	f.calls = append(f.calls, "migrate")
	f.migrated = true
	f.migrateCheckpointPath = options.CheckpointPath
	f.migrateResumeFromPath = options.ResumeFromPath
	return migration.VectorMigrationResult{
		SourceCollection:   options.MigrationConfig.SourceCollection,
		TargetTable:        options.MigrationConfig.TargetTable,
		Dimension:          options.MigrationConfig.Dimension,
		RecordsRead:        100,
		RecordsWritten:     100,
		WriteModeRequested: options.MigrationConfig.WriteModeRequested,
		WriteModeUsed:      options.PGVectorConfig.WriteMode,
		BatchUpsertBatches: 4,
	}, nil
}

func (f *fakeMigrateAndVerifySteps) CountTarget(ctx context.Context, options migrateAndVerifyOptions) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	f.calls = append(f.calls, "count-target")
	f.countTargetTable = options.Migrate.MigrationConfig.TargetTable
	return f.targetCount, nil
}

func (f *fakeMigrateAndVerifySteps) BuildSourceArtifact(ctx context.Context, options migrateAndVerifyOptions, outputPath string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f.calls = append(f.calls, "build-source")
	f.sourceBuilt = strings.HasSuffix(outputPath, "-source-fingerprint.json")
	f.sourceArtifactCollection = options.Migrate.MigrationConfig.SourceCollection
	return nil
}

func (f *fakeMigrateAndVerifySteps) BuildTargetArtifact(ctx context.Context, options migrateAndVerifyOptions, outputPath string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f.calls = append(f.calls, "build-target")
	f.targetBuilt = strings.HasSuffix(outputPath, "-target-fingerprint.json")
	f.targetArtifactTable = options.Migrate.MigrationConfig.TargetTable
	return nil
}

func (f *fakeMigrateAndVerifySteps) Compare(ctx context.Context, options compareArtifactsOptions, compareEngine engine.Engine) (jobs.VerificationResult, error) {
	if err := ctx.Err(); err != nil {
		return jobs.VerificationResult{}, err
	}
	f.calls = append(f.calls, "compare")
	f.compared = true
	consistencyScore := f.consistencyScore
	if consistencyScore == 0 {
		consistencyScore = 1.0
	}
	return jobs.VerificationResult{
		JobID:      options.JobID,
		State:      jobs.StateSucceeded,
		ResultPath: options.ArtifactDir + "/" + options.JobID + "-result.json",
		Output: engine.CompareOutput{
			ConsistencyScore: consistencyScore,
			Metrics: engine.MetricSummary{
				FingerprintDistance: f.fingerprintDistance,
				MatchedQueryCount:   10,
			},
		},
	}, nil
}

func (f *fakeMigrateAndVerifySteps) BuildSourceFullRecordArtifact(ctx context.Context, options migrateAndVerifyOptions, outputPath string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f.calls = append(f.calls, "build-full-source")
	f.fullSourceBuilt = strings.HasSuffix(outputPath, "-source-full-records.json")
	return nil
}

func (f *fakeMigrateAndVerifySteps) BuildTargetFullRecordArtifact(ctx context.Context, options migrateAndVerifyOptions, outputPath string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f.calls = append(f.calls, "build-full-target")
	f.fullTargetBuilt = strings.HasSuffix(outputPath, "-target-full-records.json")
	return nil
}

func (f *fakeMigrateAndVerifySteps) CompareFullRecords(ctx context.Context, sourcePath, targetPath, outputPath string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f.calls = append(f.calls, "compare-full-records")
	f.fullCompared = strings.HasSuffix(sourcePath, "-source-full-records.json") && strings.HasSuffix(targetPath, "-target-full-records.json") && strings.HasSuffix(outputPath, "-full-record-compare.json")
	return f.fullCompareErr
}
