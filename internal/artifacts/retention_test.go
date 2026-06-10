package artifacts

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestPlanArtifactRetentionSelectsOlderArtifactsAndReportsUnmanaged(t *testing.T) {
	root := t.TempDir()
	oldCreatedAt := time.Date(2026, 6, 1, 9, 0, 0, 0, time.UTC)
	newCreatedAt := time.Date(2026, 6, 8, 9, 0, 0, 0, time.UTC)
	writeRetentionJob(t, root, "job-old", oldCreatedAt, map[string][]byte{
		"jobs/job-old/reports/diagnostic.json": []byte("old diagnostic"),
	})
	writeRetentionJob(t, root, "job-new", newCreatedAt, map[string][]byte{
		"jobs/job-new/reports/diagnostic.json": []byte("new diagnostic"),
	})
	writePrivateFile(t, filepath.Join(root, "jobs", "job-old", "orphan.log"), []byte("manual orphan"))

	planPath := filepath.Join(root, "retention-plan.json")
	plan, err := PlanArtifactRetention(context.Background(), RetentionPlanOptions{
		ArtifactDir:       root,
		OlderThan:         72 * time.Hour,
		RetentionClasses:  []string{RetentionDiagnostic},
		Now:               time.Date(2026, 6, 8, 10, 0, 0, 0, time.UTC),
		OutputPath:        planPath,
		RedactArtifactDir: true,
	})
	if err != nil {
		t.Fatalf("PlanArtifactRetention returned error: %v", err)
	}
	if len(plan.DeleteCandidates) != 1 {
		t.Fatalf("expected one delete candidate, got %#v", plan.DeleteCandidates)
	}
	candidate := plan.DeleteCandidates[0]
	if candidate.JobID != "job-old" || candidate.ArtifactPath != "jobs/job-old/reports/diagnostic.json" || candidate.Reason != "older_than" {
		t.Fatalf("unexpected candidate: %#v", candidate)
	}
	if len(plan.ProtectedArtifacts) != 1 || plan.ProtectedArtifacts[0].JobID != "job-new" {
		t.Fatalf("expected new artifact to be protected, got %#v", plan.ProtectedArtifacts)
	}
	if len(plan.UnmanagedArtifacts) != 1 || plan.UnmanagedArtifacts[0] != "jobs/job-old/orphan.log" {
		t.Fatalf("expected unmanaged orphan, got %#v", plan.UnmanagedArtifacts)
	}
	if strings.Contains(plan.ArtifactRoot, root) || !strings.Contains(plan.ArtifactRoot, "[REDACTED]") {
		t.Fatalf("expected redacted artifact root, got %q", plan.ArtifactRoot)
	}
	assertPrivateFileMode(t, planPath)
}

func TestPlanArtifactRetentionKeepsLastPerRetentionClass(t *testing.T) {
	root := t.TempDir()
	for index, jobID := range []string{"job-1", "job-2", "job-3"} {
		createdAt := time.Date(2026, 6, 1+index, 9, 0, 0, 0, time.UTC)
		writeRetentionJob(t, root, jobID, createdAt, map[string][]byte{
			"jobs/" + jobID + "/reports/diagnostic.json": []byte(jobID + " diagnostic"),
			"jobs/" + jobID + "/reports/report.html":     []byte(jobID + " report"),
		})
	}

	plan, err := PlanArtifactRetention(context.Background(), RetentionPlanOptions{
		ArtifactDir:      root,
		KeepLast:         1,
		RetentionClasses: []string{RetentionDiagnostic},
		Now:              time.Date(2026, 6, 8, 10, 0, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatalf("PlanArtifactRetention returned error: %v", err)
	}
	if len(plan.DeleteCandidates) != 2 {
		t.Fatalf("expected two older diagnostic candidates, got %#v", plan.DeleteCandidates)
	}
	for _, candidate := range plan.DeleteCandidates {
		if candidate.RetentionClass != RetentionDiagnostic || candidate.JobID == "job-3" {
			t.Fatalf("unexpected candidate after keep-last: %#v", candidate)
		}
	}
	for _, protected := range plan.ProtectedArtifacts {
		if protected.RetentionClass == RetentionDiagnostic && protected.JobID != "job-3" {
			t.Fatalf("unexpected protected diagnostic: %#v", protected)
		}
	}
}

func TestPlanArtifactRetentionFiltersByRetentionClassAndJobID(t *testing.T) {
	root := t.TempDir()
	createdAt := time.Date(2026, 6, 1, 9, 0, 0, 0, time.UTC)
	writeRetentionJob(t, root, "job-1", createdAt, map[string][]byte{
		"jobs/job-1/reports/diagnostic.json": []byte("diagnostic"),
		"jobs/job-1/reports/report.html":     []byte("report"),
	})
	writeRetentionJob(t, root, "job-2", createdAt, map[string][]byte{
		"jobs/job-2/reports/diagnostic.json": []byte("diagnostic 2"),
	})

	plan, err := PlanArtifactRetention(context.Background(), RetentionPlanOptions{
		ArtifactDir:      root,
		OlderThan:        time.Hour,
		RetentionClasses: []string{RetentionReport},
		JobIDs:           []string{"job-1"},
		Now:              time.Date(2026, 6, 8, 10, 0, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatalf("PlanArtifactRetention returned error: %v", err)
	}
	if len(plan.DeleteCandidates) != 1 {
		t.Fatalf("expected one filtered report candidate, got %#v", plan.DeleteCandidates)
	}
	if got := plan.DeleteCandidates[0].ArtifactPath; got != "jobs/job-1/reports/report.html" {
		t.Fatalf("unexpected candidate path %q", got)
	}
}

func TestCleanupArtifactsRequiresConfirmationAndDeletesManifestListedFiles(t *testing.T) {
	root := t.TempDir()
	writeRetentionJob(t, root, "job-old", time.Date(2026, 6, 1, 9, 0, 0, 0, time.UTC), map[string][]byte{
		"jobs/job-old/reports/diagnostic.json": []byte("old diagnostic"),
	})
	planPath := filepath.Join(root, "retention-plan.json")
	_, err := PlanArtifactRetention(context.Background(), RetentionPlanOptions{
		ArtifactDir: root,
		OlderThan:   time.Hour,
		Now:         time.Date(2026, 6, 8, 10, 0, 0, 0, time.UTC),
		OutputPath:  planPath,
	})
	if err != nil {
		t.Fatalf("PlanArtifactRetention returned error: %v", err)
	}

	_, err = CleanupArtifacts(context.Background(), CleanupOptions{ArtifactDir: root, PlanPath: planPath})
	if err == nil || !strings.Contains(err.Error(), "confirm-delete-artifacts") {
		t.Fatalf("expected confirmation error, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "jobs", "job-old", "reports", "diagnostic.json")); err != nil {
		t.Fatalf("artifact should remain after unconfirmed cleanup: %v", err)
	}

	resultPath := filepath.Join(root, "cleanup-result.json")
	result, err := CleanupArtifacts(context.Background(), CleanupOptions{
		ArtifactDir: root,
		PlanPath:    planPath,
		Confirm:     true,
		OutputPath:  resultPath,
	})
	if err != nil {
		t.Fatalf("CleanupArtifacts returned error: %v", err)
	}
	if len(result.Deleted) != 1 || result.Deleted[0].ArtifactPath != "jobs/job-old/reports/diagnostic.json" {
		t.Fatalf("unexpected cleanup result: %#v", result)
	}
	if _, err := os.Stat(filepath.Join(root, "jobs", "job-old", "reports", "diagnostic.json")); !os.IsNotExist(err) {
		t.Fatalf("expected artifact file to be deleted, stat err=%v", err)
	}
	assertPrivateFileMode(t, resultPath)
}

func TestCleanupArtifactsRefusesUnsafePlanPaths(t *testing.T) {
	root := t.TempDir()
	for _, unsafePath := range []string{"/tmp/escape.json", "../escape.json", `jobs\\job\\artifact.json`, "C:/escape.json", "~/escape.json"} {
		t.Run(unsafePath, func(t *testing.T) {
			planPath := filepath.Join(root, strings.NewReplacer("/", "_", `\\`, "_").Replace(unsafePath)+".json")
			writeRetentionPlanFile(t, planPath, RetentionPlan{
				SchemaVersion: RetentionPlanSchemaVersion,
				CreatedAt:     time.Date(2026, 6, 8, 10, 0, 0, 0, time.UTC),
				DeleteCandidates: []RetentionPlanEntry{{
					JobID:             "job-1",
					ManifestPath:      "jobs/job-1/artifact-manifest.json",
					ArtifactPath:      unsafePath,
					RetentionClass:    RetentionDiagnostic,
					Kind:              "diagnostic_report",
					SizeBytes:         1,
					SHA256:            "sha256:" + strings.Repeat("a", 64),
					ManifestSizeBytes: 1,
					ManifestSHA256:    "sha256:" + strings.Repeat("b", 64),
					Reason:            "older_than",
				}},
			})
			_, err := CleanupArtifacts(context.Background(), CleanupOptions{ArtifactDir: root, PlanPath: planPath, Confirm: true})
			if err == nil || !strings.Contains(err.Error(), "unsafe") {
				t.Fatalf("expected unsafe path error, got %v", err)
			}
		})
	}
}

func TestCleanupArtifactsRefusesSymlinkAndChangedChecksum(t *testing.T) {
	root := t.TempDir()
	writeRetentionJob(t, root, "job-old", time.Date(2026, 6, 1, 9, 0, 0, 0, time.UTC), map[string][]byte{
		"jobs/job-old/reports/diagnostic.json": []byte("old diagnostic"),
	})
	planPath := filepath.Join(root, "retention-plan.json")
	plan, err := PlanArtifactRetention(context.Background(), RetentionPlanOptions{
		ArtifactDir: root,
		OlderThan:   time.Hour,
		Now:         time.Date(2026, 6, 8, 10, 0, 0, 0, time.UTC),
		OutputPath:  planPath,
	})
	if err != nil {
		t.Fatalf("PlanArtifactRetention returned error: %v", err)
	}
	if len(plan.DeleteCandidates) != 1 {
		t.Fatalf("expected one candidate")
	}
	writePrivateFile(t, filepath.Join(root, "jobs", "job-old", "reports", "diagnostic.json"), []byte("tamper content"))
	result, err := CleanupArtifacts(context.Background(), CleanupOptions{ArtifactDir: root, PlanPath: planPath, Confirm: true})
	if err != nil {
		t.Fatalf("CleanupArtifacts returned error for changed checksum: %v", err)
	}
	if len(result.Skipped) != 1 || !strings.Contains(result.Skipped[0].Reason, "checksum") {
		t.Fatalf("expected checksum skip, got %#v", result)
	}

	root = t.TempDir()
	writeRetentionJob(t, root, "job-old", time.Date(2026, 6, 1, 9, 0, 0, 0, time.UTC), map[string][]byte{
		"jobs/job-old/reports/diagnostic.json": []byte("old diagnostic"),
	})
	planPath = filepath.Join(root, "retention-plan.json")
	_, err = PlanArtifactRetention(context.Background(), RetentionPlanOptions{
		ArtifactDir: root,
		OlderThan:   time.Hour,
		Now:         time.Date(2026, 6, 8, 10, 0, 0, 0, time.UTC),
		OutputPath:  planPath,
	})
	if err != nil {
		t.Fatalf("PlanArtifactRetention returned error: %v", err)
	}
	if err := os.Remove(filepath.Join(root, "jobs", "job-old", "reports", "diagnostic.json")); err != nil {
		t.Fatalf("remove original artifact: %v", err)
	}
	if err := os.Symlink(filepath.Join(t.TempDir(), "outside.json"), filepath.Join(root, "jobs", "job-old", "reports", "diagnostic.json")); err != nil {
		t.Fatalf("create symlink: %v", err)
	}
	result, err = CleanupArtifacts(context.Background(), CleanupOptions{ArtifactDir: root, PlanPath: planPath, Confirm: true})
	if err != nil {
		t.Fatalf("CleanupArtifacts returned error for symlink candidate: %v", err)
	}
	if len(result.Skipped) != 1 || !strings.Contains(result.Skipped[0].Reason, "symlink") {
		t.Fatalf("expected symlink skip, got %#v", result)
	}
}

func TestCleanupArtifactsSkipsTamperedPlanManifestRevalidationFailures(t *testing.T) {
	for _, testCase := range []struct {
		name         string
		mutate       func(t *testing.T, root string, plan *RetentionPlan, injectedPath string)
		expectedWord string
	}{
		{
			name: "manifest_unlisted_file",
			mutate: func(t *testing.T, root string, plan *RetentionPlan, injectedPath string) {
				data := []byte("injected unmanaged file")
				writePrivateFile(t, filepath.Join(root, filepath.FromSlash(injectedPath)), data)
				plan.DeleteCandidates[0].ArtifactPath = injectedPath
				plan.DeleteCandidates[0].SizeBytes = int64(len(data))
				plan.DeleteCandidates[0].SHA256 = "sha256:" + sha256Hex(data)
			},
			expectedWord: "manifest",
		},
		{
			name: "changed_manifest_checksum",
			mutate: func(t *testing.T, root string, plan *RetentionPlan, injectedPath string) {
				manifestPath := filepath.Join(root, filepath.FromSlash(plan.DeleteCandidates[0].ManifestPath))
				file, err := os.OpenFile(manifestPath, os.O_APPEND|os.O_WRONLY, 0)
				if err != nil {
					t.Fatalf("open manifest: %v", err)
				}
				if _, err := file.WriteString("\n"); err != nil {
					t.Fatalf("tamper manifest: %v", err)
				}
				if err := file.Close(); err != nil {
					t.Fatalf("close manifest: %v", err)
				}
			},
			expectedWord: "manifest",
		},
		{
			name: "manifest_symlink_segment",
			mutate: func(t *testing.T, root string, plan *RetentionPlan, injectedPath string) {
				outside := t.TempDir()
				writePrivateFile(t, filepath.Join(outside, "artifact-manifest.json"), []byte("{}"))
				if err := os.Remove(filepath.Join(root, "jobs", "job-old", "artifact-manifest.json")); err != nil {
					t.Fatalf("remove manifest: %v", err)
				}
				if err := os.Symlink(outside, filepath.Join(root, "jobs", "job-old", "manifest-link")); err != nil {
					t.Fatalf("create manifest symlink dir: %v", err)
				}
				plan.DeleteCandidates[0].ManifestPath = "jobs/job-old/manifest-link/artifact-manifest.json"
			},
			expectedWord: "symlink",
		},
		{
			name: "missing_manifest",
			mutate: func(t *testing.T, root string, plan *RetentionPlan, injectedPath string) {
				if err := os.Remove(filepath.Join(root, filepath.FromSlash(plan.DeleteCandidates[0].ManifestPath))); err != nil {
					t.Fatalf("remove manifest: %v", err)
				}
			},
			expectedWord: "manifest",
		},
		{
			name: "invalid_manifest",
			mutate: func(t *testing.T, root string, plan *RetentionPlan, injectedPath string) {
				writePrivateFile(t, filepath.Join(root, filepath.FromSlash(plan.DeleteCandidates[0].ManifestPath)), []byte("not json"))
				info, err := os.Stat(filepath.Join(root, filepath.FromSlash(plan.DeleteCandidates[0].ManifestPath)))
				if err != nil {
					t.Fatalf("stat manifest: %v", err)
				}
				plan.DeleteCandidates[0].ManifestSizeBytes = info.Size()
				plan.DeleteCandidates[0].ManifestSHA256 = "sha256:" + sha256Hex([]byte("not json"))
			},
			expectedWord: "manifest",
		},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			root := t.TempDir()
			writeRetentionJob(t, root, "job-old", time.Date(2026, 6, 1, 9, 0, 0, 0, time.UTC), map[string][]byte{
				"jobs/job-old/reports/diagnostic.json": []byte("old diagnostic"),
			})
			planPath := filepath.Join(root, "retention-plan.json")
			plan, err := PlanArtifactRetention(context.Background(), RetentionPlanOptions{
				ArtifactDir: root,
				OlderThan:   time.Hour,
				Now:         time.Date(2026, 6, 8, 10, 0, 0, 0, time.UTC),
			})
			if err != nil {
				t.Fatalf("PlanArtifactRetention returned error: %v", err)
			}
			if len(plan.DeleteCandidates) != 1 {
				t.Fatalf("expected one candidate")
			}
			injectedPath := "jobs/job-old/reports/injected.json"
			testCase.mutate(t, root, &plan, injectedPath)
			writeRetentionPlanFile(t, planPath, plan)

			result, err := CleanupArtifacts(context.Background(), CleanupOptions{ArtifactDir: root, PlanPath: planPath, Confirm: true})
			if err != nil {
				t.Fatalf("CleanupArtifacts returned error: %v", err)
			}
			if len(result.Deleted) != 0 || len(result.Skipped) != 1 || !strings.Contains(result.Skipped[0].Reason, testCase.expectedWord) {
				t.Fatalf("expected manifest revalidation skip, got %#v", result)
			}
			if _, err := os.Stat(filepath.Join(root, "jobs", "job-old", "reports", "diagnostic.json")); err != nil {
				t.Fatalf("original artifact should remain: %v", err)
			}
			if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(injectedPath))); err != nil && !os.IsNotExist(err) {
				t.Fatalf("stat injected artifact: %v", err)
			}
		})
	}
}

func TestPlanArtifactRetentionRejectsManifestTraversal(t *testing.T) {
	root := t.TempDir()
	manifest := ArtifactManifest{
		SchemaVersion: ArtifactManifestSchemaVersion,
		JobID:         "job-evil",
		CreatedAt:     time.Date(2026, 6, 1, 9, 0, 0, 0, time.UTC),
		Artifacts: []ArtifactManifestEntry{{
			Name:           "evil",
			Path:           "../escape.json",
			MediaType:      "application/json",
			Kind:           "diagnostic_report",
			SizeBytes:      1,
			SHA256:         "sha256:" + strings.Repeat("a", 64),
			Redaction:      RedactionSafeSummary,
			RetentionClass: RetentionDiagnostic,
		}},
	}
	data, err := json.Marshal(manifest)
	if err != nil {
		t.Fatalf("marshal manifest: %v", err)
	}
	writePrivateFile(t, filepath.Join(root, "jobs", "job-evil", "artifact-manifest.json"), data)

	plan, err := PlanArtifactRetention(context.Background(), RetentionPlanOptions{
		ArtifactDir: root,
		OlderThan:   time.Hour,
		Now:         time.Date(2026, 6, 8, 10, 0, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatalf("PlanArtifactRetention returned error: %v", err)
	}
	if len(plan.DeleteCandidates) != 0 {
		t.Fatalf("tampered manifest should not produce candidates: %#v", plan.DeleteCandidates)
	}
	if len(plan.Warnings) == 0 || !strings.Contains(plan.Warnings[0], "manifest") {
		t.Fatalf("expected manifest warning, got %#v", plan.Warnings)
	}
}

func writeRetentionJob(t *testing.T, root, jobID string, createdAt time.Time, files map[string][]byte) {
	t.Helper()
	entries := make([]ArtifactManifestEntry, 0, len(files))
	for logicalPath, data := range files {
		writePrivateFile(t, filepath.Join(root, filepath.FromSlash(logicalPath)), data)
		retentionClass := RetentionDiagnostic
		kind := "diagnostic_report"
		redaction := RedactionSafeSummary
		mediaType := "application/json"
		if strings.HasSuffix(logicalPath, "report.html") {
			retentionClass = RetentionReport
			kind = "html_report"
			redaction = RedactionReportSafe
			mediaType = "text/html; charset=utf-8"
		}
		entry, err := NewArtifactManifestEntry(filepath.Base(logicalPath), logicalPath, mediaType, kind, data, redaction, retentionClass)
		if err != nil {
			t.Fatalf("NewArtifactManifestEntry: %v", err)
		}
		entries = append(entries, entry)
	}
	manifest := ArtifactManifest{
		SchemaVersion: ArtifactManifestSchemaVersion,
		JobID:         jobID,
		CreatedAt:     createdAt,
		Artifacts:     entries,
	}
	data, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		t.Fatalf("marshal manifest: %v", err)
	}
	manifestPath, err := ManifestPath(jobID)
	if err != nil {
		t.Fatalf("ManifestPath: %v", err)
	}
	writePrivateFile(t, filepath.Join(root, filepath.FromSlash(manifestPath)), append(data, '\n'))
}

func writeRetentionPlanFile(t *testing.T, path string, plan RetentionPlan) {
	t.Helper()
	data, err := json.MarshalIndent(plan, "", "  ")
	if err != nil {
		t.Fatalf("marshal plan: %v", err)
	}
	writePrivateFile(t, path, append(data, '\n'))
}

func writePrivateFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("write file %s: %v", path, err)
	}
}

func assertPrivateFileMode(t *testing.T, path string) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Fatalf("expected %s to be 0600, got %o", path, got)
	}
}
