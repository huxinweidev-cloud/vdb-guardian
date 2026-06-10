package artifacts

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLocalStoreRejectsUnsafePaths(t *testing.T) {
	store, err := NewLocalStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewLocalStore returned error: %v", err)
	}

	for _, path := range []string{"", "/abs", "../escape", "jobs/../escape", `C:\\escape`, "jobs/bad\x00name", "~", "~/escape"} {
		t.Run(path, func(t *testing.T) {
			if err := store.Put(context.Background(), path, []byte("data")); err == nil {
				t.Fatalf("expected unsafe path %q to be rejected", path)
			}
			if _, err := store.Get(context.Background(), path); err == nil {
				t.Fatalf("expected unsafe path %q read to be rejected", path)
			}
			if _, err := store.Exists(context.Background(), path); err == nil {
				t.Fatalf("expected unsafe path %q exists to be rejected", path)
			}
		})
	}
}

func TestLocalStoreWritesNestedArtifactWithPrivatePermissions(t *testing.T) {
	root := t.TempDir()
	store, err := NewLocalStore(root)
	if err != nil {
		t.Fatalf("NewLocalStore returned error: %v", err)
	}

	ctx := context.Background()
	path := "jobs/job-1/reports/report.html"
	if err := store.Put(ctx, path, []byte("<html>safe</html>")); err != nil {
		t.Fatalf("Put returned error: %v", err)
	}

	content, err := store.Get(ctx, path)
	if err != nil {
		t.Fatalf("Get returned error: %v", err)
	}
	if string(content) != "<html>safe</html>" {
		t.Fatalf("unexpected content %q", string(content))
	}
	content[0] = 'X'
	again, err := store.Get(ctx, path)
	if err != nil {
		t.Fatalf("Get second read returned error: %v", err)
	}
	if string(again) != "<html>safe</html>" {
		t.Fatalf("store returned mutable internal content %q", string(again))
	}

	fileInfo, err := os.Stat(filepath.Join(root, filepath.FromSlash(path)))
	if err != nil {
		t.Fatalf("stat artifact: %v", err)
	}
	if fileInfo.Mode().Perm() != 0o600 {
		t.Fatalf("expected artifact mode 0600, got %o", fileInfo.Mode().Perm())
	}
	dirInfo, err := os.Stat(filepath.Join(root, "jobs", "job-1", "reports"))
	if err != nil {
		t.Fatalf("stat artifact dir: %v", err)
	}
	if dirInfo.Mode().Perm() != 0o700 {
		t.Fatalf("expected artifact dir mode 0700, got %o", dirInfo.Mode().Perm())
	}
}

func TestLocalStoreOverwritesAndDoesNotExposeTemporaryFiles(t *testing.T) {
	root := t.TempDir()
	store, err := NewLocalStore(root)
	if err != nil {
		t.Fatalf("NewLocalStore returned error: %v", err)
	}

	ctx := context.Background()
	path := "jobs/job-1/result.json"
	if err := store.Put(ctx, path, []byte(`{"state":"old"}`)); err != nil {
		t.Fatalf("first Put returned error: %v", err)
	}
	if err := store.Put(ctx, path, []byte(`{"state":"new"}`)); err != nil {
		t.Fatalf("second Put returned error: %v", err)
	}
	content, err := store.Get(ctx, path)
	if err != nil {
		t.Fatalf("Get returned error: %v", err)
	}
	if string(content) != `{"state":"new"}` {
		t.Fatalf("unexpected overwritten content %q", string(content))
	}

	entries, err := os.ReadDir(filepath.Join(root, "jobs", "job-1"))
	if err != nil {
		t.Fatalf("read artifact dir: %v", err)
	}
	for _, entry := range entries {
		if strings.Contains(entry.Name(), ".tmp") {
			t.Fatalf("unexpected temporary file left behind: %s", entry.Name())
		}
	}
}

func TestLocalStoreExistsReportsMissingArtifact(t *testing.T) {
	store, err := NewLocalStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewLocalStore returned error: %v", err)
	}
	exists, err := store.Exists(context.Background(), "jobs/job-1/missing.json")
	if err != nil {
		t.Fatalf("Exists returned error: %v", err)
	}
	if exists {
		t.Fatal("expected missing artifact to not exist")
	}
	_, err = store.Get(context.Background(), "jobs/job-1/missing.json")
	if err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("expected missing artifact error, got %v", err)
	}
}
