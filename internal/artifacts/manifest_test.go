package artifacts

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestArtifactManifestValidatesRequiredFieldsAndUnsafePaths(t *testing.T) {
	manifest := ArtifactManifest{
		SchemaVersion: ArtifactManifestSchemaVersion,
		JobID:         "job-1",
		CreatedAt:     time.Date(2026, 6, 8, 9, 0, 0, 0, time.UTC),
		Artifacts: []ArtifactManifestEntry{{
			Name:           "diagnostic_report",
			Path:           "../escape.json",
			MediaType:      "application/json",
			Kind:           "diagnostic_report",
			SizeBytes:      42,
			SHA256:         "sha256:9a667b8231d8b04e1b66d49df0c9e32661a579e81f34adbd4f1ddbd07f341dca",
			Redaction:      RedactionSafeSummary,
			RetentionClass: RetentionDiagnostic,
		}},
	}
	if err := manifest.Validate(); err == nil || !strings.Contains(err.Error(), "unsafe artifact path") {
		t.Fatalf("expected unsafe path validation error, got %v", err)
	}

	manifest.Artifacts[0].Path = "jobs/job-1/reports/diagnostic.json"
	manifest.Artifacts[0].MediaType = ""
	if err := manifest.Validate(); err == nil || !strings.Contains(err.Error(), "media type") {
		t.Fatalf("expected media type validation error, got %v", err)
	}

	manifest.Artifacts[0].MediaType = "application/json"
	manifest.Artifacts[0].Kind = ""
	if err := manifest.Validate(); err == nil || !strings.Contains(err.Error(), "kind") {
		t.Fatalf("expected kind validation error, got %v", err)
	}

	manifest.Artifacts[0].Kind = "diagnostic_report"
	manifest.Artifacts[0].Redaction = ""
	if err := manifest.Validate(); err == nil || !strings.Contains(err.Error(), "redaction") {
		t.Fatalf("expected redaction validation error, got %v", err)
	}

	manifest.Artifacts[0].Redaction = "public"
	if err := manifest.Validate(); err == nil || !strings.Contains(err.Error(), "redaction") {
		t.Fatalf("expected redaction allowlist validation error, got %v", err)
	}

	manifest.Artifacts[0].Redaction = RedactionSafeSummary
	manifest.Artifacts[0].RetentionClass = "download-safe"
	if err := manifest.Validate(); err == nil || !strings.Contains(err.Error(), "retention class") {
		t.Fatalf("expected retention class allowlist validation error, got %v", err)
	}

	manifest.Artifacts[0].RetentionClass = RetentionDiagnostic
	manifest.Artifacts = append(manifest.Artifacts, manifest.Artifacts[0])
	if err := manifest.Validate(); err == nil || !strings.Contains(err.Error(), "duplicate artifact name") {
		t.Fatalf("expected duplicate name validation error, got %v", err)
	}
}

func TestArtifactManifestRejectsUnsafeJobID(t *testing.T) {
	manifest := ArtifactManifest{
		SchemaVersion: ArtifactManifestSchemaVersion,
		JobID:         "../escape",
		CreatedAt:     time.Date(2026, 6, 8, 9, 0, 0, 0, time.UTC),
		Artifacts: []ArtifactManifestEntry{{
			Name:           "html_report",
			Path:           "jobs/job-1/reports/report.html",
			MediaType:      "text/html; charset=utf-8",
			Kind:           "html_report",
			SizeBytes:      17,
			SHA256:         "sha256:9a667b8231d8b04e1b66d49df0c9e32661a579e81f34adbd4f1ddbd07f341dca",
			Redaction:      RedactionReportSafe,
			RetentionClass: RetentionReport,
		}},
	}

	if err := manifest.Validate(); err == nil || !strings.Contains(err.Error(), "job id") {
		t.Fatalf("expected unsafe job id validation error, got %v", err)
	}
}

func TestNewArtifactManifestEntryCalculatesSizeAndChecksum(t *testing.T) {
	entry, err := NewArtifactManifestEntry("html_report", "jobs/job-1/reports/report.html", "text/html; charset=utf-8", "html_report", []byte("<html>safe</html>"), RedactionReportSafe, RetentionReport)
	if err != nil {
		t.Fatalf("NewArtifactManifestEntry returned error: %v", err)
	}
	if entry.SizeBytes != int64(len("<html>safe</html>")) {
		t.Fatalf("unexpected size: %d", entry.SizeBytes)
	}
	if !strings.HasPrefix(entry.SHA256, "sha256:") {
		t.Fatalf("expected sha256 prefix, got %q", entry.SHA256)
	}
	if entry.Path != "jobs/job-1/reports/report.html" {
		t.Fatalf("unexpected logical path %q", entry.Path)
	}
}

func TestWriteArtifactManifestStoresDeterministicJSON(t *testing.T) {
	store := NewMemoryStore()
	manifest := ArtifactManifest{
		SchemaVersion: ArtifactManifestSchemaVersion,
		JobID:         "job-1",
		CreatedAt:     time.Date(2026, 6, 8, 9, 0, 0, 0, time.UTC),
		Artifacts: []ArtifactManifestEntry{{
			Name:           "html_report",
			Path:           "jobs/job-1/reports/report.html",
			MediaType:      "text/html; charset=utf-8",
			Kind:           "html_report",
			SizeBytes:      17,
			SHA256:         "sha256:9a667b8231d8b04e1b66d49df0c9e32661a579e81f34adbd4f1ddbd07f341dca",
			Redaction:      RedactionReportSafe,
			RetentionClass: RetentionReport,
		}},
	}

	path, err := WriteArtifactManifest(context.Background(), store, manifest)
	if err != nil {
		t.Fatalf("WriteArtifactManifest returned error: %v", err)
	}
	if path != "jobs/job-1/artifact-manifest.json" {
		t.Fatalf("unexpected manifest path %q", path)
	}
	data, err := store.Get(context.Background(), path)
	if err != nil {
		t.Fatalf("Get manifest returned error: %v", err)
	}

	var decoded ArtifactManifest
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatalf("manifest is not JSON: %v\n%s", err, string(data))
	}
	if decoded.SchemaVersion != ArtifactManifestSchemaVersion || decoded.JobID != "job-1" || len(decoded.Artifacts) != 1 {
		t.Fatalf("unexpected decoded manifest: %+v", decoded)
	}
	if !strings.Contains(string(data), "\n  \"artifacts\": [") {
		t.Fatalf("expected indented deterministic JSON, got:\n%s", string(data))
	}
}
