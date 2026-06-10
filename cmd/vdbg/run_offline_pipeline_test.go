package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/h3xwave/vdb-guardian/internal/engine"
)

func TestParseRunOfflinePipelineOptionsAcceptsQueryFlags(t *testing.T) {
	options, err := parseRunOfflinePipelineOptions([]string{
		"--config", "config.yaml",
		"--artifact-dir", "artifacts",
		"--job-id", "job_1",
		"--query-id", "q-1",
		"--query-id", "q-2",
		"--query-ids", "q-3, q-4",
		"--json",
	})
	if err != nil {
		t.Fatalf("expected options to parse: %v", err)
	}

	if options.ConfigPath != "config.yaml" || options.ArtifactDir != "artifacts" || options.JobID != "job_1" || !options.JSON {
		t.Fatalf("unexpected parsed options: %#v", options)
	}
	assertStrings(t, options.QueryIDs, []string{"q-1", "q-2", "q-3", "q-4"})
}

func TestParseRunOfflinePipelineOptionsRejectsMissingConfig(t *testing.T) {
	_, err := parseRunOfflinePipelineOptions([]string{"--query-id", "q-1"})

	if err == nil {
		t.Fatal("expected missing config error")
	}
	if !strings.Contains(err.Error(), "--config") {
		t.Fatalf("expected --config error, got %v", err)
	}
}

func TestResolveOfflineQueryIDsUsesConfigAndRejectsDuplicates(t *testing.T) {
	queryIDs, err := resolveOfflineQueryIDs([]string{}, []string{" q-1 ", "q-2"}, 2)
	if err != nil {
		t.Fatalf("expected config query ids to resolve: %v", err)
	}
	assertStrings(t, queryIDs, []string{"q-1", "q-2"})

	queryIDs, err = resolveOfflineQueryIDs([]string{"flag-q"}, []string{"q-1", "q-2"}, 2)
	if err != nil {
		t.Fatalf("expected flag query ids to override config ids: %v", err)
	}
	assertStrings(t, queryIDs, []string{"flag-q"})

	_, err = resolveOfflineQueryIDs([]string{}, []string{"q-1", "q-1"}, 2)
	if err == nil {
		t.Fatal("expected duplicate query id error")
	}
	if !strings.Contains(err.Error(), "duplicate query id") || !strings.Contains(err.Error(), "q-1") {
		t.Fatalf("expected duplicate query id detail, got %v", err)
	}
}

func TestLoadOfflineMemoryFixtureRejectsMissingQueryAndShortHits(t *testing.T) {
	fixturePath := writeOfflineMemoryFixture(t, `{
		"queries": [
			{"query_id":"q-1","hits":[{"id":"a","rank":1,"score":0.99}]}
		]
	}`)

	_, err := loadOfflineMemoryConnector("source", fixturePath, []string{"q-1", "q-2"}, 1)
	if err == nil || !strings.Contains(err.Error(), "q-2") {
		t.Fatalf("expected missing query error, got %v", err)
	}

	_, err = loadOfflineMemoryConnector("source", fixturePath, []string{"q-1"}, 2)
	if err == nil || !strings.Contains(err.Error(), "at least expand_k") {
		t.Fatalf("expected short hits error, got %v", err)
	}
}

func TestRunOfflinePipelineWritesArtifactsAndJSONSummary(t *testing.T) {
	workDir := t.TempDir()
	artifactDir := filepath.Join(workDir, "artifacts")
	sourcePath := filepath.Join(workDir, "source.json")
	targetPath := filepath.Join(workDir, "target.json")
	writeFile(t, sourcePath, `{"queries":[{"query_id":"q-1","hits":[{"id":"a","rank":1,"score":0.99},{"id":"b","rank":2,"score":0.95},{"id":"c","rank":3,"score":0.90}]}]}`)
	writeFile(t, targetPath, `{"queries":[{"query_id":"q-1","hits":[{"id":"a","rank":1,"score":0.99},{"id":"x","rank":2,"score":0.94},{"id":"c","rank":3,"score":0.90}]}]}`)
	configPath := filepath.Join(workDir, "config.yaml")
	writeFile(t, configPath, runOfflinePipelineConfigYAML(artifactDir, sourcePath, targetPath))

	var stdout bytes.Buffer
	result, err := runOfflinePipeline(context.Background(), runOfflinePipelineOptions{
		ConfigPath: configPath,
		JSON:       true,
	}, fakeEngine{out: engine.CompareOutput{ConsistencyScore: 0.81}}, &stdout)
	if err != nil {
		t.Fatalf("expected offline pipeline to run: %v", err)
	}

	assertPathExists(t, filepath.Join(artifactDir, "local-offline-source-fingerprint.json"))
	assertPathExists(t, filepath.Join(artifactDir, "local-offline-target-fingerprint.json"))
	assertPathExists(t, filepath.Join(artifactDir, "local-offline-result.json"))
	if result.QueryCount != 1 || result.JobID != "local-offline" {
		t.Fatalf("unexpected result: %#v", result)
	}
	var summary runOfflinePipelineSummary
	if err := json.Unmarshal(stdout.Bytes(), &summary); err != nil {
		t.Fatalf("expected JSON summary: %v", err)
	}
	if summary.ConsistencyScore != 0.81 || summary.SourceFingerprintPath == "" || summary.ResultPath == "" {
		t.Fatalf("unexpected summary: %#v", summary)
	}
	if strings.Contains(stdout.String(), "source.json") || strings.Contains(stdout.String(), "hits") {
		t.Fatalf("summary leaked fixture details: %s", stdout.String())
	}
}

func TestRunOfflinePipelineRejectsCredentialBearingConfigWithoutLeakingSecrets(t *testing.T) {
	workDir := t.TempDir()
	configPath := filepath.Join(workDir, "config.yaml")
	writeFile(t, configPath, `
job:
  name: local offline
runtime:
  artifact_store:
    type: local
    path: ./artifacts
source:
  type: memory
  dsn: postgresql://postgres:super-secret@localhost:5432/postgres
  params: {}
target:
  type: memory
  params:
    fixture: ./missing.json
query:
  top_k: 1
  expand_k: 1
  sample_size: 1
  offline_query_ids: [q-1]
fingerprint:
  boundary:
    rank_before_k: 1
    delta: 0.1
  weights:
    stable_diff: 1
report:
  formats: [json]
`)

	_, err := runOfflinePipeline(context.Background(), runOfflinePipelineOptions{ConfigPath: configPath}, fakeEngine{}, &bytes.Buffer{})
	if err == nil {
		t.Fatal("expected missing fixture error")
	}
	if strings.Contains(err.Error(), "super-secret") || strings.Contains(err.Error(), "postgresql://") {
		t.Fatalf("error leaked credential-bearing config: %v", err)
	}
	if !strings.Contains(err.Error(), "source.params.fixture") {
		t.Fatalf("expected field-specific safe error, got %v", err)
	}
}

func writeOfflineMemoryFixture(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "fixture.json")
	writeFile(t, path, content)
	return path
}

func assertStrings(t *testing.T, got []string, want []string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("expected %v, got %v", want, got)
	}
	for index := range want {
		if got[index] != want[index] {
			t.Fatalf("expected %v, got %v", want, got)
		}
	}
}

func writeFile(t *testing.T, path string, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func runOfflinePipelineConfigYAML(artifactDir string, sourceFixture string, targetFixture string) string {
	return `
job:
  name: local offline
runtime:
  artifact_store:
    type: local
    path: ` + artifactDir + `
source:
  type: memory
  params:
    fixture: ` + sourceFixture + `
target:
  type: memory
  params:
    fixture: ` + targetFixture + `
query:
  top_k: 2
  expand_k: 3
  sample_size: 1
  offline_query_ids: [q-1]
fingerprint:
  boundary:
    rank_before_k: 1
    delta: 0.1
  weights:
    stable_diff: 1
report:
  formats: [json]
`
}
