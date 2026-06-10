package engine

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// shouldFailWithoutVenv reports whether a missing python/.venv must fail the
// Go-Python protocol integration test instead of skipping it.
//
// ciEnv is the raw value of the CI environment variable. Any non-empty value
// means the test runs in CI, where the workflow is responsible for
// provisioning python/.venv via `cd python && uv sync`; skipping there would
// let protocol drift between the Go and Python schemas pass CI silently. An
// empty value means a local developer environment, where skipping keeps Go
// tests runnable without the Python toolchain.
func shouldFailWithoutVenv(ciEnv string) bool {
	return ciEnv != ""
}

func TestShouldFailWithoutVenvReturnsTrueOnlyWhenCIEnvIsSet(t *testing.T) {
	cases := []struct {
		name  string
		ciEnv string
		want  bool
	}{
		{name: "empty CI env keeps local skip behavior", ciEnv: "", want: false},
		{name: "CI env set to true requires venv", ciEnv: "true", want: true},
		{name: "CI env set to 1 requires venv", ciEnv: "1", want: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := shouldFailWithoutVenv(tc.ciEnv); got != tc.want {
				t.Fatalf("shouldFailWithoutVenv(%q) = %v, want %v", tc.ciEnv, got, tc.want)
			}
		})
	}
}

func TestPythonRunnerCompareInvokesPythonEngine(t *testing.T) {
	repoRoot := repositoryRoot(t)

	// Determine Python executable path based on OS
	var pythonPath string
	if runtime.GOOS == "windows" {
		pythonPath = filepath.Join(repoRoot, "python", ".venv", "Scripts", "python.exe")
	} else {
		pythonPath = filepath.Join(repoRoot, "python", ".venv", "bin", "python")
	}

	if _, err := os.Stat(pythonPath); err != nil {
		if shouldFailWithoutVenv(os.Getenv("CI")) {
			t.Fatalf("python virtual environment not found at %s: CI must provision python/.venv (run `cd python && uv sync` in the workflow) so the Go-Python protocol integration test is never silently skipped", pythonPath)
		}
		t.Skipf("skipping test: python virtual environment not found at %s (run `cd python && uv sync` to enable it)", pythonPath)
	}

	artifactDir := t.TempDir()
	sourcePath := filepath.Join(artifactDir, "source.json")
	targetPath := filepath.Join(artifactDir, "target.json")
	writeFingerprintArtifact(t, sourcePath, `{"fingerprints":[{"query_id":"q-1","stable_neighbors":["a","b","c"],"boundary_candidates":["d","e"],"top_k_ids":["a","b","c","d"]}]}`)
	writeFingerprintArtifact(t, targetPath, `{"fingerprints":[{"query_id":"q-1","stable_neighbors":["a","b","x"],"boundary_candidates":["d","f"],"top_k_ids":["a","b","x","f"]}]}`)

	runner := NewPythonRunner(pythonPath, filepath.Join(repoRoot, "python"))
	output, err := runner.Compare(context.Background(), CompareInput{
		JobID:                 "job-1",
		SourceFingerprintPath: sourcePath,
		TargetFingerprintPath: targetPath,
	})
	if err != nil {
		t.Fatalf("expected python runner compare to succeed: %v", err)
	}

	if output.JobID != "job-1" {
		t.Fatalf("expected job id job-1, got %q", output.JobID)
	}
	if output.ConsistencyScore >= 1 || output.ConsistencyScore <= 0 {
		t.Fatalf("expected changed artifacts to produce score in (0,1), got %f", output.ConsistencyScore)
	}
	if output.Metrics.FingerprintDistance <= 0 {
		t.Fatalf("expected artifact-backed fingerprint distance > 0, got %f", output.Metrics.FingerprintDistance)
	}
	if output.Metrics.BoundaryFlipRate <= 0 {
		t.Fatalf("expected artifact-backed boundary flip rate > 0, got %f", output.Metrics.BoundaryFlipRate)
	}
}

func TestPythonRunnerCompareReturnsErrorWhenPythonPathMissing(t *testing.T) {
	runner := NewPythonRunner("/tmp/vdb-guardian-missing-python", t.TempDir())

	_, err := runner.Compare(context.Background(), CompareInput{JobID: "job-1"})
	if err == nil {
		t.Fatal("expected missing python path to return an error")
	}
	if !strings.Contains(err.Error(), "python") {
		t.Fatalf("expected error to mention python path, got %v", err)
	}
}

func repositoryRoot(t *testing.T) string {
	t.Helper()
	_, currentFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("expected runtime caller to locate test file")
	}
	return filepath.Clean(filepath.Join(filepath.Dir(currentFile), "..", ".."))
}

func writeFingerprintArtifact(t *testing.T, path string, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write fingerprint artifact %s: %v", path, err)
	}
}
