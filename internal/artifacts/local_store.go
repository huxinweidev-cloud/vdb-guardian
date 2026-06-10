package artifacts

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

const (
	artifactDirMode  os.FileMode = 0o700
	artifactFileMode os.FileMode = 0o600
)

// LocalStore stores artifacts under a single local filesystem root while exposing
// only logical relative artifact paths to callers.
type LocalStore struct {
	root string
}

// NewLocalStore creates a local disk artifact store rooted at root. The root
// directory is created with private permissions so generated migration artifacts
// and diagnostic reports do not become world-readable by default.
func NewLocalStore(root string) (*LocalStore, error) {
	if strings.TrimSpace(root) == "" {
		return nil, fmt.Errorf("local artifact store root must not be empty")
	}
	cleanRoot, err := filepath.Abs(root)
	if err != nil {
		return nil, fmt.Errorf("resolve local artifact store root %q: %w", root, err)
	}
	if err := os.MkdirAll(cleanRoot, artifactDirMode); err != nil {
		return nil, fmt.Errorf("create local artifact store root %q: %w", cleanRoot, err)
	}
	if err := os.Chmod(cleanRoot, artifactDirMode); err != nil {
		return nil, fmt.Errorf("set local artifact store root permissions %q: %w", cleanRoot, err)
	}
	return &LocalStore{root: cleanRoot}, nil
}

// Put writes data to path using a same-directory temporary file followed by
// rename. It rejects unsafe logical paths before touching the filesystem.
func (s *LocalStore) Put(ctx context.Context, path string, data []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	finalPath, err := s.resolve(path)
	if err != nil {
		return err
	}
	parent := filepath.Dir(finalPath)
	if err := os.MkdirAll(parent, artifactDirMode); err != nil {
		return fmt.Errorf("create artifact parent directory: %w", err)
	}
	if err := os.Chmod(parent, artifactDirMode); err != nil {
		return fmt.Errorf("set artifact parent directory permissions: %w", err)
	}
	tmpFile, err := os.CreateTemp(parent, ".artifact-*.tmp")
	if err != nil {
		return fmt.Errorf("create temporary artifact file: %w", err)
	}
	tmpPath := tmpFile.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if err := tmpFile.Chmod(artifactFileMode); err != nil {
		_ = tmpFile.Close()
		return fmt.Errorf("set temporary artifact permissions: %w", err)
	}
	if _, err := tmpFile.Write(append([]byte(nil), data...)); err != nil {
		_ = tmpFile.Close()
		return fmt.Errorf("write temporary artifact file: %w", err)
	}
	if err := tmpFile.Sync(); err != nil {
		_ = tmpFile.Close()
		return fmt.Errorf("sync temporary artifact file: %w", err)
	}
	if err := tmpFile.Close(); err != nil {
		return fmt.Errorf("close temporary artifact file: %w", err)
	}
	if err := os.Rename(tmpPath, finalPath); err != nil {
		return fmt.Errorf("replace artifact %q: %w", path, err)
	}
	cleanup = false
	if err := os.Chmod(finalPath, artifactFileMode); err != nil {
		return fmt.Errorf("set artifact permissions %q: %w", path, err)
	}
	return nil
}

// Get reads path from disk and returns a fresh byte slice. Missing artifacts
// return contextual errors matching the Store contract used by job runners.
func (s *LocalStore) Get(ctx context.Context, path string) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	finalPath, err := s.resolve(path)
	if err != nil {
		return nil, err
	}
	file, err := os.Open(finalPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, fmt.Errorf("artifact %q not found", path)
		}
		return nil, fmt.Errorf("open artifact %q: %w", path, err)
	}
	defer file.Close()
	data, err := io.ReadAll(file)
	if err != nil {
		return nil, fmt.Errorf("read artifact %q: %w", path, err)
	}
	return append([]byte(nil), data...), nil
}

// Exists reports whether path resolves to an existing artifact file under the
// store root. Unsafe logical paths are rejected instead of treated as missing.
func (s *LocalStore) Exists(ctx context.Context, path string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	finalPath, err := s.resolve(path)
	if err != nil {
		return false, err
	}
	_, err = os.Stat(finalPath)
	if err == nil {
		return true, nil
	}
	if os.IsNotExist(err) {
		return false, nil
	}
	return false, fmt.Errorf("stat artifact %q: %w", path, err)
}

func (s *LocalStore) resolve(path string) (string, error) {
	cleanPath, err := validateArtifactPath(path)
	if err != nil {
		return "", err
	}
	joined := filepath.Join(s.root, filepath.FromSlash(cleanPath))
	rel, err := filepath.Rel(s.root, joined)
	if err != nil {
		return "", fmt.Errorf("resolve artifact path %q: %w", path, err)
	}
	if rel == "." || strings.HasPrefix(rel, "..") || filepath.IsAbs(rel) {
		return "", fmt.Errorf("unsafe artifact path %q escapes store root", path)
	}
	return joined, nil
}

func validateArtifactPath(path string) (string, error) {
	if path == "" {
		return "", errEmptyArtifactPath
	}
	if strings.ContainsRune(path, '\x00') {
		return "", fmt.Errorf("unsafe artifact path %q contains NUL byte", path)
	}
	if filepath.IsAbs(path) || strings.HasPrefix(path, "/") || strings.HasPrefix(path, `\\`) {
		return "", fmt.Errorf("unsafe artifact path %q must be relative", path)
	}
	if len(path) >= 2 && path[1] == ':' {
		return "", fmt.Errorf("unsafe artifact path %q must not use a drive prefix", path)
	}
	if strings.Contains(path, `\`) {
		return "", fmt.Errorf("unsafe artifact path %q must use forward slash separators", path)
	}
	cleanPath := filepath.ToSlash(filepath.Clean(path))
	if cleanPath == "." || cleanPath == "" {
		return "", errEmptyArtifactPath
	}
	parts := strings.Split(cleanPath, "/")
	for _, part := range parts {
		if part == ".." || part == "." || part == "" {
			return "", fmt.Errorf("unsafe artifact path %q contains traversal", path)
		}
		if strings.HasPrefix(part, "~") {
			return "", fmt.Errorf("unsafe artifact path %q must not use home-relative segments", path)
		}
	}
	if runtime.GOOS == "windows" && filepath.IsAbs(cleanPath) {
		return "", fmt.Errorf("unsafe artifact path %q must be relative", path)
	}
	if cleanPath != path {
		return "", fmt.Errorf("unsafe artifact path %q must already be clean", path)
	}
	return cleanPath, nil
}
