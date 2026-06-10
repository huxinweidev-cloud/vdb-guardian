package artifacts

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

const (
	// ArtifactManifestSchemaVersion identifies the first durable local artifact
	// manifest schema used by migrate-and-verify reporting.
	ArtifactManifestSchemaVersion = "artifact-manifest/v1"
	// RedactionSafeSummary marks artifacts that contain sanitized machine-readable
	// summaries suitable for controlled report/API linking.
	RedactionSafeSummary = "safe-summary"
	// RedactionReportSafe marks static report artifacts intended for human review.
	RedactionReportSafe = "report-safe"
	// RetentionDiagnostic marks diagnostic artifacts that should be retained for
	// troubleshooting until an explicit retention cleanup policy is introduced.
	RetentionDiagnostic = "diagnostic"
	// RetentionReport marks human-readable report artifacts.
	RetentionReport = "report"
	// RetentionIntermediate marks intermediate artifacts used to reproduce a run.
	RetentionIntermediate = "intermediate"
)

// ArtifactManifest records the sanitized logical artifact index for one job. It
// intentionally stores logical paths rather than host absolute paths so future
// object-store adapters can reuse the same contract.
type ArtifactManifest struct {
	SchemaVersion string                  `json:"schema_version"`
	JobID         string                  `json:"job_id"`
	CreatedAt     time.Time               `json:"created_at"`
	Artifacts     []ArtifactManifestEntry `json:"artifacts"`
}

// ArtifactManifestEntry describes one generated artifact without embedding
// credentials, connection URLs, raw vectors, or row payloads.
type ArtifactManifestEntry struct {
	Name           string `json:"name"`
	Path           string `json:"path"`
	MediaType      string `json:"media_type"`
	Kind           string `json:"kind"`
	SizeBytes      int64  `json:"size_bytes"`
	SHA256         string `json:"sha256"`
	Redaction      string `json:"redaction"`
	RetentionClass string `json:"retention_class"`
}

// NewArtifactManifestEntry creates a manifest entry and derives size and SHA-256
// metadata from data so callers do not need to duplicate checksum logic.
func NewArtifactManifestEntry(name, path, mediaType, kind string, data []byte, redaction, retentionClass string) (ArtifactManifestEntry, error) {
	entry := ArtifactManifestEntry{
		Name:           name,
		Path:           path,
		MediaType:      mediaType,
		Kind:           kind,
		SizeBytes:      int64(len(data)),
		SHA256:         "sha256:" + sha256Hex(data),
		Redaction:      redaction,
		RetentionClass: retentionClass,
	}
	if err := validateManifestEntry(entry, map[string]struct{}{}); err != nil {
		return ArtifactManifestEntry{}, err
	}
	return entry, nil
}

// ManifestPath returns the stable logical path for a job's local artifact index.
// It rejects unsafe job IDs because the job ID becomes one path segment in the
// manifest location.
func ManifestPath(jobID string) (string, error) {
	if err := validateManifestJobID(jobID); err != nil {
		return "", err
	}
	return fmt.Sprintf("jobs/%s/artifact-manifest.json", jobID), nil
}

// Validate checks that the manifest is complete, deterministic, and safe to
// expose as a sanitized artifact listing.
func (m ArtifactManifest) Validate() error {
	if m.SchemaVersion != ArtifactManifestSchemaVersion {
		return fmt.Errorf("artifact manifest schema version must be %q", ArtifactManifestSchemaVersion)
	}
	if err := validateManifestJobID(m.JobID); err != nil {
		return err
	}
	if m.CreatedAt.IsZero() {
		return fmt.Errorf("artifact manifest created_at must not be zero")
	}
	seenNames := make(map[string]struct{}, len(m.Artifacts))
	for _, entry := range m.Artifacts {
		if err := validateManifestEntry(entry, seenNames); err != nil {
			return err
		}
		seenNames[entry.Name] = struct{}{}
	}
	return nil
}

// WriteArtifactManifest validates and writes manifest JSON through store at the
// stable per-job manifest path. It returns the logical path for report linking.
func WriteArtifactManifest(ctx context.Context, store Store, manifest ArtifactManifest) (string, error) {
	if err := manifest.Validate(); err != nil {
		return "", err
	}
	data, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return "", fmt.Errorf("marshal artifact manifest: %w", err)
	}
	data = append(data, '\n')
	manifestPath, err := ManifestPath(manifest.JobID)
	if err != nil {
		return "", err
	}
	if err := store.Put(ctx, manifestPath, data); err != nil {
		return "", fmt.Errorf("write artifact manifest %q: %w", manifestPath, err)
	}
	return manifestPath, nil
}

func validateManifestJobID(jobID string) error {
	if strings.TrimSpace(jobID) == "" {
		return fmt.Errorf("artifact manifest job id must not be empty")
	}
	if _, err := validateArtifactPath(jobID); err != nil {
		return fmt.Errorf("unsafe artifact manifest job id %q: %w", jobID, err)
	}
	if strings.Contains(jobID, "/") {
		return fmt.Errorf("unsafe artifact manifest job id %q must be one path segment", jobID)
	}
	return nil
}

func validateManifestEntry(entry ArtifactManifestEntry, seenNames map[string]struct{}) error {
	if strings.TrimSpace(entry.Name) == "" {
		return fmt.Errorf("artifact manifest entry name must not be empty")
	}
	if _, ok := seenNames[entry.Name]; ok {
		return fmt.Errorf("duplicate artifact name %q", entry.Name)
	}
	if _, err := validateArtifactPath(entry.Path); err != nil {
		return fmt.Errorf("unsafe artifact path for %q: %w", entry.Name, err)
	}
	if strings.TrimSpace(entry.MediaType) == "" {
		return fmt.Errorf("artifact manifest entry %q media type must not be empty", entry.Name)
	}
	if strings.TrimSpace(entry.Kind) == "" {
		return fmt.Errorf("artifact manifest entry %q kind must not be empty", entry.Name)
	}
	if entry.SizeBytes < 0 {
		return fmt.Errorf("artifact manifest entry %q size must not be negative", entry.Name)
	}
	if !strings.HasPrefix(entry.SHA256, "sha256:") || len(entry.SHA256) != len("sha256:")+64 {
		return fmt.Errorf("artifact manifest entry %q sha256 must use sha256:<hex> format", entry.Name)
	}
	if strings.TrimSpace(entry.Redaction) == "" {
		return fmt.Errorf("artifact manifest entry %q redaction must not be empty", entry.Name)
	}
	if entry.Redaction != RedactionSafeSummary && entry.Redaction != RedactionReportSafe {
		return fmt.Errorf("artifact manifest entry %q redaction %q is not supported", entry.Name, entry.Redaction)
	}
	if strings.TrimSpace(entry.RetentionClass) == "" {
		return fmt.Errorf("artifact manifest entry %q retention class must not be empty", entry.Name)
	}
	if entry.RetentionClass != RetentionDiagnostic && entry.RetentionClass != RetentionReport && entry.RetentionClass != RetentionIntermediate {
		return fmt.Errorf("artifact manifest entry %q retention class %q is not supported", entry.Name, entry.RetentionClass)
	}
	return nil
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
