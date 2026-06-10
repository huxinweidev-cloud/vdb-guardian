package artifacts

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const (
	// RetentionPlanSchemaVersion identifies the first JSON schema for dry-run artifact cleanup plans.
	RetentionPlanSchemaVersion = "artifact-retention-plan/v1"
	// CleanupResultSchemaVersion identifies the first JSON schema for artifact cleanup execution reports.
	CleanupResultSchemaVersion = "artifact-cleanup-result/v1"
)

// RetentionPlanOptions controls dry-run retention planning for local Artifact Store roots.
//
// ArtifactDir is the configured artifact root. OlderThan selects jobs by manifest
// creation time, KeepLast protects the newest jobs per retention class, and optional
// retention class or job filters restrict the candidate set. OutputPath writes a
// private JSON report and never deletes files.
type RetentionPlanOptions struct {
	ArtifactDir       string
	OlderThan         time.Duration
	KeepLast          int
	RetentionClasses  []string
	JobIDs            []string
	OutputPath        string
	Now               time.Time
	RedactArtifactDir bool
}

// CleanupOptions controls destructive cleanup from a previously reviewed retention plan.
//
// Cleanup requires Confirm to be true, revalidates every candidate against ArtifactDir,
// checks size and SHA-256 before removal, and writes an optional private result report.
type CleanupOptions struct {
	ArtifactDir string
	PlanPath    string
	OutputPath  string
	Confirm     bool
}

// RetentionPlan is the machine-readable dry-run report for artifact cleanup.
type RetentionPlan struct {
	SchemaVersion      string               `json:"schema_version"`
	CreatedAt          time.Time            `json:"created_at"`
	ArtifactRoot       string               `json:"artifact_root"`
	Filters            RetentionPlanFilters `json:"filters"`
	DeleteCandidates   []RetentionPlanEntry `json:"delete_candidates"`
	ProtectedArtifacts []RetentionPlanEntry `json:"protected_artifacts"`
	UnmanagedArtifacts []string             `json:"unmanaged_artifacts"`
	Warnings           []string             `json:"warnings"`
}

// RetentionPlanFilters records the operator-selected filters embedded in a retention plan.
type RetentionPlanFilters struct {
	OlderThan        string   `json:"older_than,omitempty"`
	KeepLast         int      `json:"keep_last,omitempty"`
	RetentionClasses []string `json:"retention_classes,omitempty"`
	JobIDs           []string `json:"job_ids,omitempty"`
}

// RetentionPlanEntry describes one manifest-authorized cleanup candidate or protected artifact.
type RetentionPlanEntry struct {
	JobID             string `json:"job_id"`
	ManifestPath      string `json:"manifest_path"`
	ArtifactPath      string `json:"artifact_path"`
	RetentionClass    string `json:"retention_class"`
	Kind              string `json:"kind"`
	SizeBytes         int64  `json:"size_bytes"`
	SHA256            string `json:"sha256"`
	ManifestSizeBytes int64  `json:"manifest_size_bytes"`
	ManifestSHA256    string `json:"manifest_sha256"`
	Reason            string `json:"reason"`
}

// CleanupResult is the machine-readable report emitted after confirmed cleanup execution.
type CleanupResult struct {
	SchemaVersion string               `json:"schema_version"`
	CreatedAt     time.Time            `json:"created_at"`
	Deleted       []RetentionPlanEntry `json:"deleted"`
	Skipped       []CleanupSkip        `json:"skipped"`
	Failed        []CleanupSkip        `json:"failed"`
	Warnings      []string             `json:"warnings"`
}

// CleanupSkip records a candidate that cleanup did not delete and the reason why.
type CleanupSkip struct {
	ArtifactPath string `json:"artifact_path"`
	Reason       string `json:"reason"`
}

type discoveredRetentionArtifact struct {
	Entry         RetentionPlanEntry
	CreatedAt     time.Time
	MatchedFilter bool
	ManagedPath   string
}

// PlanArtifactRetention builds a dry-run retention plan from local Artifact Store manifests.
//
// It only creates delete candidates from valid ArtifactManifest entries, reports unmanaged
// files for operator review, and writes OutputPath with 0600 permissions when requested.
func PlanArtifactRetention(ctx context.Context, options RetentionPlanOptions) (RetentionPlan, error) {
	if err := ctx.Err(); err != nil {
		return RetentionPlan{}, err
	}
	root, err := canonicalArtifactRoot(options.ArtifactDir)
	if err != nil {
		return RetentionPlan{}, err
	}
	if options.KeepLast < 0 {
		return RetentionPlan{}, fmt.Errorf("keep-last must not be negative")
	}
	classFilter, err := retentionClassSet(options.RetentionClasses)
	if err != nil {
		return RetentionPlan{}, err
	}
	jobFilter, err := jobIDSet(options.JobIDs)
	if err != nil {
		return RetentionPlan{}, err
	}
	now := options.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}
	artifacts, managedPaths, warnings := discoverRetentionArtifacts(ctx, root, classFilter, jobFilter)
	applyRetentionFilters(artifacts, options, now)
	deleteCandidates := make([]RetentionPlanEntry, 0)
	protected := make([]RetentionPlanEntry, 0)
	for _, artifact := range artifacts {
		if artifact.MatchedFilter {
			deleteCandidates = append(deleteCandidates, artifact.Entry)
			continue
		}
		protected = append(protected, artifact.Entry)
	}
	unmanaged := discoverUnmanagedArtifacts(root, managedPaths)
	plan := RetentionPlan{
		SchemaVersion:      RetentionPlanSchemaVersion,
		CreatedAt:          now.UTC(),
		ArtifactRoot:       retentionArtifactRootForReport(root, options.RedactArtifactDir),
		Filters:            retentionPlanFilters(options),
		DeleteCandidates:   deleteCandidates,
		ProtectedArtifacts: protected,
		UnmanagedArtifacts: unmanaged,
		Warnings:           warnings,
	}
	if options.OutputPath != "" {
		if err := writePrivateJSONFile(options.OutputPath, plan); err != nil {
			return RetentionPlan{}, err
		}
	}
	return plan, nil
}

// CleanupArtifacts executes a reviewed artifact retention plan after explicit confirmation.
//
// It aborts before deleting if the plan is malformed or contains unsafe logical paths. Safe
// independent candidates with changed or missing files are skipped instead of deleted.
func CleanupArtifacts(ctx context.Context, options CleanupOptions) (CleanupResult, error) {
	if err := ctx.Err(); err != nil {
		return CleanupResult{}, err
	}
	if !options.Confirm {
		return CleanupResult{}, fmt.Errorf("cleanup requires --confirm-delete-artifacts")
	}
	if strings.TrimSpace(options.PlanPath) == "" {
		return CleanupResult{}, fmt.Errorf("cleanup requires a plan path")
	}
	root, err := canonicalArtifactRoot(options.ArtifactDir)
	if err != nil {
		return CleanupResult{}, err
	}
	plan, err := readRetentionPlan(options.PlanPath)
	if err != nil {
		return CleanupResult{}, err
	}
	if plan.SchemaVersion != RetentionPlanSchemaVersion {
		return CleanupResult{}, fmt.Errorf("retention plan schema version must be %q", RetentionPlanSchemaVersion)
	}
	if len(plan.DeleteCandidates) == 0 {
		result := CleanupResult{SchemaVersion: CleanupResultSchemaVersion, CreatedAt: time.Now().UTC()}
		if options.OutputPath != "" {
			if err := writePrivateJSONFile(options.OutputPath, result); err != nil {
				return CleanupResult{}, err
			}
		}
		return result, nil
	}
	for _, candidate := range plan.DeleteCandidates {
		if _, err := resolveArtifactPathUnderRoot(root, candidate.ManifestPath); err != nil {
			return CleanupResult{}, fmt.Errorf("unsafe manifest path in retention plan: %w", err)
		}
		if _, err := resolveArtifactPathUnderRoot(root, candidate.ArtifactPath); err != nil {
			return CleanupResult{}, fmt.Errorf("unsafe artifact path in retention plan: %w", err)
		}
	}
	result := CleanupResult{SchemaVersion: CleanupResultSchemaVersion, CreatedAt: time.Now().UTC()}
	for _, candidate := range plan.DeleteCandidates {
		resolved, _ := resolveArtifactPathUnderRoot(root, candidate.ArtifactPath)
		if err := validateCandidateManifestAuthorization(root, candidate); err != nil {
			result.Skipped = append(result.Skipped, CleanupSkip{ArtifactPath: candidate.ArtifactPath, Reason: err.Error()})
			continue
		}
		if err := rejectSymlinkPath(root, candidate.ArtifactPath); err != nil {
			result.Skipped = append(result.Skipped, CleanupSkip{ArtifactPath: candidate.ArtifactPath, Reason: err.Error()})
			continue
		}
		info, err := os.Lstat(resolved)
		if err != nil {
			if os.IsNotExist(err) {
				result.Skipped = append(result.Skipped, CleanupSkip{ArtifactPath: candidate.ArtifactPath, Reason: "file is missing"})
				continue
			}
			result.Failed = append(result.Failed, CleanupSkip{ArtifactPath: candidate.ArtifactPath, Reason: err.Error()})
			continue
		}
		if info.IsDir() {
			result.Skipped = append(result.Skipped, CleanupSkip{ArtifactPath: candidate.ArtifactPath, Reason: "candidate is not a file"})
			continue
		}
		if info.Size() != candidate.SizeBytes {
			result.Skipped = append(result.Skipped, CleanupSkip{ArtifactPath: candidate.ArtifactPath, Reason: "size/checksum changed before cleanup"})
			continue
		}
		checksum, err := fileSHA256(resolved)
		if err != nil {
			result.Failed = append(result.Failed, CleanupSkip{ArtifactPath: candidate.ArtifactPath, Reason: err.Error()})
			continue
		}
		if checksum != candidate.SHA256 {
			result.Skipped = append(result.Skipped, CleanupSkip{ArtifactPath: candidate.ArtifactPath, Reason: "checksum changed before cleanup"})
			continue
		}
		if err := os.Remove(resolved); err != nil {
			result.Failed = append(result.Failed, CleanupSkip{ArtifactPath: candidate.ArtifactPath, Reason: err.Error()})
			continue
		}
		result.Deleted = append(result.Deleted, candidate)
	}
	if options.OutputPath != "" {
		if err := writePrivateJSONFile(options.OutputPath, result); err != nil {
			return CleanupResult{}, err
		}
	}
	return result, nil
}

func discoverRetentionArtifacts(ctx context.Context, root string, classFilter, jobFilter map[string]struct{}) ([]*discoveredRetentionArtifact, map[string]struct{}, []string) {
	artifacts := make([]*discoveredRetentionArtifact, 0)
	managedPaths := make(map[string]struct{})
	warnings := make([]string, 0)
	jobsRoot := filepath.Join(root, "jobs")
	_ = filepath.WalkDir(jobsRoot, func(path string, dirEntry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			warnings = append(warnings, fmt.Sprintf("skip artifact path: %v", walkErr))
			return nil
		}
		if err := ctx.Err(); err != nil {
			warnings = append(warnings, err.Error())
			return err
		}
		if dirEntry.IsDir() || filepath.Base(path) != "artifact-manifest.json" {
			return nil
		}
		logicalManifestPath, err := logicalPathFromRoot(root, path)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("skip manifest outside root: %v", err))
			return nil
		}
		managedPaths[logicalManifestPath] = struct{}{}
		manifestData, err := os.ReadFile(path)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("skip manifest %s: %v", logicalManifestPath, err))
			return nil
		}
		var manifest ArtifactManifest
		if err := json.Unmarshal(manifestData, &manifest); err != nil {
			warnings = append(warnings, fmt.Sprintf("skip manifest %s: %v", logicalManifestPath, err))
			return nil
		}
		if err := manifest.Validate(); err != nil {
			warnings = append(warnings, fmt.Sprintf("skip manifest %s: %v", logicalManifestPath, err))
			return nil
		}
		if len(jobFilter) > 0 {
			if _, ok := jobFilter[manifest.JobID]; !ok {
				return nil
			}
		}
		manifestChecksum := "sha256:" + sha256Hex(manifestData)
		manifestInfo, err := os.Lstat(path)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("skip manifest %s: %v", logicalManifestPath, err))
			return nil
		}
		for _, manifestEntry := range manifest.Artifacts {
			if len(classFilter) > 0 {
				if _, ok := classFilter[manifestEntry.RetentionClass]; !ok {
					continue
				}
			}
			resolvedArtifactPath, err := resolveArtifactPathUnderRoot(root, manifestEntry.Path)
			if err != nil {
				warnings = append(warnings, fmt.Sprintf("skip manifest entry %s: %v", manifestEntry.Path, err))
				continue
			}
			managedPaths[manifestEntry.Path] = struct{}{}
			entry := RetentionPlanEntry{
				JobID:             manifest.JobID,
				ManifestPath:      logicalManifestPath,
				ArtifactPath:      manifestEntry.Path,
				RetentionClass:    manifestEntry.RetentionClass,
				Kind:              manifestEntry.Kind,
				SizeBytes:         manifestEntry.SizeBytes,
				SHA256:            manifestEntry.SHA256,
				ManifestSizeBytes: manifestInfo.Size(),
				ManifestSHA256:    manifestChecksum,
			}
			if _, err := os.Lstat(resolvedArtifactPath); err != nil && !os.IsNotExist(err) {
				warnings = append(warnings, fmt.Sprintf("stat artifact %s: %v", manifestEntry.Path, err))
			}
			artifacts = append(artifacts, &discoveredRetentionArtifact{Entry: entry, CreatedAt: manifest.CreatedAt, ManagedPath: manifestEntry.Path})
		}
		return nil
	})
	return artifacts, managedPaths, warnings
}

func applyRetentionFilters(artifacts []*discoveredRetentionArtifact, options RetentionPlanOptions, now time.Time) {
	for _, artifact := range artifacts {
		if options.OlderThan > 0 && now.Sub(artifact.CreatedAt) > options.OlderThan {
			artifact.MatchedFilter = true
			artifact.Entry.Reason = appendReason(artifact.Entry.Reason, "older_than")
		}
	}
	if options.KeepLast <= 0 {
		for _, artifact := range artifacts {
			if artifact.Entry.Reason == "" && options.OlderThan <= 0 {
				artifact.MatchedFilter = true
				artifact.Entry.Reason = "matched_filters"
			}
		}
		return
	}
	byClass := make(map[string][]*discoveredRetentionArtifact)
	for _, artifact := range artifacts {
		byClass[artifact.Entry.RetentionClass] = append(byClass[artifact.Entry.RetentionClass], artifact)
	}
	for _, classArtifacts := range byClass {
		sort.SliceStable(classArtifacts, func(left, right int) bool {
			return classArtifacts[left].CreatedAt.After(classArtifacts[right].CreatedAt)
		})
		protected := make(map[*discoveredRetentionArtifact]struct{})
		for index, artifact := range classArtifacts {
			if index < options.KeepLast {
				protected[artifact] = struct{}{}
			}
		}
		for _, artifact := range classArtifacts {
			if _, ok := protected[artifact]; ok {
				artifact.MatchedFilter = false
				artifact.Entry.Reason = "keep_last"
				continue
			}
			if options.OlderThan <= 0 {
				artifact.MatchedFilter = true
				artifact.Entry.Reason = "keep_last_excess"
			}
		}
	}
}

func discoverUnmanagedArtifacts(root string, managedPaths map[string]struct{}) []string {
	unmanaged := make([]string, 0)
	_ = filepath.WalkDir(filepath.Join(root, "jobs"), func(path string, dirEntry fs.DirEntry, err error) error {
		if err != nil || dirEntry.IsDir() {
			return nil
		}
		logicalPath, err := logicalPathFromRoot(root, path)
		if err != nil {
			return nil
		}
		if _, ok := managedPaths[logicalPath]; !ok {
			unmanaged = append(unmanaged, logicalPath)
		}
		return nil
	})
	sort.Strings(unmanaged)
	return unmanaged
}

func validateCandidateManifestAuthorization(root string, candidate RetentionPlanEntry) error {
	resolvedManifestPath, err := resolveArtifactPathUnderRoot(root, candidate.ManifestPath)
	if err != nil {
		return fmt.Errorf("unsafe manifest path: %w", err)
	}
	if err := rejectSymlinkPath(root, candidate.ManifestPath); err != nil {
		return fmt.Errorf("manifest path contains symlink segment: %w", err)
	}
	manifestInfo, err := os.Lstat(resolvedManifestPath)
	if err != nil {
		return fmt.Errorf("manifest revalidation failed: %w", err)
	}
	if manifestInfo.IsDir() {
		return fmt.Errorf("manifest revalidation failed: manifest is not a file")
	}
	if manifestInfo.Size() != candidate.ManifestSizeBytes {
		return fmt.Errorf("manifest size/checksum changed before cleanup")
	}
	manifestData, err := os.ReadFile(resolvedManifestPath)
	if err != nil {
		return fmt.Errorf("manifest revalidation failed: %w", err)
	}
	manifestChecksum := "sha256:" + sha256Hex(manifestData)
	if manifestChecksum != candidate.ManifestSHA256 {
		return fmt.Errorf("manifest checksum changed before cleanup")
	}
	var manifest ArtifactManifest
	if err := json.Unmarshal(manifestData, &manifest); err != nil {
		return fmt.Errorf("manifest revalidation failed: %w", err)
	}
	if err := manifest.Validate(); err != nil {
		return fmt.Errorf("manifest revalidation failed: %w", err)
	}
	if manifest.JobID != candidate.JobID {
		return fmt.Errorf("manifest job id does not match artifact candidate")
	}
	for _, entry := range manifest.Artifacts {
		if entry.Path == candidate.ArtifactPath &&
			entry.RetentionClass == candidate.RetentionClass &&
			entry.Kind == candidate.Kind &&
			entry.SizeBytes == candidate.SizeBytes &&
			entry.SHA256 == candidate.SHA256 {
			return nil
		}
	}
	return fmt.Errorf("manifest does not authorize artifact candidate")
}

func readRetentionPlan(path string) (RetentionPlan, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return RetentionPlan{}, fmt.Errorf("read retention plan: %w", err)
	}
	var plan RetentionPlan
	if err := json.Unmarshal(data, &plan); err != nil {
		return RetentionPlan{}, fmt.Errorf("decode retention plan: %w", err)
	}
	return plan, nil
}

func canonicalArtifactRoot(path string) (string, error) {
	if strings.TrimSpace(path) == "" {
		return "", fmt.Errorf("artifact-dir must not be empty")
	}
	absolutePath, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("resolve artifact-dir %q: %w", path, err)
	}
	cleanPath, err := filepath.EvalSymlinks(absolutePath)
	if err != nil {
		if os.IsNotExist(err) {
			if err := os.MkdirAll(absolutePath, artifactDirMode); err != nil {
				return "", fmt.Errorf("create artifact-dir %q: %w", absolutePath, err)
			}
			cleanPath, err = filepath.EvalSymlinks(absolutePath)
			if err != nil {
				return "", fmt.Errorf("resolve artifact-dir %q: %w", absolutePath, err)
			}
		} else {
			return "", fmt.Errorf("resolve artifact-dir %q: %w", absolutePath, err)
		}
	}
	return cleanPath, nil
}

func resolveArtifactPathUnderRoot(root, logicalPath string) (string, error) {
	cleanPath, err := validateArtifactPath(logicalPath)
	if err != nil {
		return "", err
	}
	resolved := filepath.Join(root, filepath.FromSlash(cleanPath))
	relative, err := filepath.Rel(root, resolved)
	if err != nil {
		return "", fmt.Errorf("resolve artifact path %q: %w", logicalPath, err)
	}
	if relative == "." || filepath.IsAbs(relative) || strings.HasPrefix(relative, "..") {
		return "", fmt.Errorf("unsafe artifact path %q escapes artifact root", logicalPath)
	}
	return resolved, nil
}

func rejectSymlinkPath(root, logicalPath string) error {
	cleanPath, err := validateArtifactPath(logicalPath)
	if err != nil {
		return err
	}
	current := root
	for _, segment := range strings.Split(cleanPath, "/") {
		current = filepath.Join(current, segment)
		info, err := os.Lstat(current)
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("candidate path contains symlink segment")
		}
	}
	return nil
}

func logicalPathFromRoot(root, path string) (string, error) {
	relative, err := filepath.Rel(root, path)
	if err != nil {
		return "", err
	}
	if relative == "." || filepath.IsAbs(relative) || strings.HasPrefix(relative, "..") {
		return "", fmt.Errorf("path %q escapes root", path)
	}
	logicalPath := filepath.ToSlash(relative)
	if _, err := validateArtifactPath(logicalPath); err != nil {
		return "", err
	}
	return logicalPath, nil
}

func retentionClassSet(classes []string) (map[string]struct{}, error) {
	set := make(map[string]struct{}, len(classes))
	for _, class := range classes {
		class = strings.TrimSpace(class)
		if class == "" {
			continue
		}
		if class != RetentionDiagnostic && class != RetentionReport && class != RetentionIntermediate {
			return nil, fmt.Errorf("unsupported retention class %q", class)
		}
		set[class] = struct{}{}
	}
	return set, nil
}

func jobIDSet(jobIDs []string) (map[string]struct{}, error) {
	set := make(map[string]struct{}, len(jobIDs))
	for _, jobID := range jobIDs {
		jobID = strings.TrimSpace(jobID)
		if jobID == "" {
			continue
		}
		if err := validateManifestJobID(jobID); err != nil {
			return nil, err
		}
		set[jobID] = struct{}{}
	}
	return set, nil
}

func retentionPlanFilters(options RetentionPlanOptions) RetentionPlanFilters {
	filters := RetentionPlanFilters{
		KeepLast:         options.KeepLast,
		RetentionClasses: append([]string(nil), options.RetentionClasses...),
		JobIDs:           append([]string(nil), options.JobIDs...),
	}
	if options.OlderThan > 0 {
		filters.OlderThan = options.OlderThan.String()
	}
	sort.Strings(filters.RetentionClasses)
	sort.Strings(filters.JobIDs)
	return filters
}

func retentionArtifactRootForReport(root string, redact bool) string {
	if !redact {
		return root
	}
	return "[REDACTED]/" + filepath.Base(root)
}

func writePrivateJSONFile(path string, value any) error {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal JSON report: %w", err)
	}
	data = append(data, '\n')
	if err := os.MkdirAll(filepath.Dir(path), artifactDirMode); err != nil {
		return fmt.Errorf("create report parent directory: %w", err)
	}
	if err := os.WriteFile(path, data, artifactFileMode); err != nil {
		return fmt.Errorf("write JSON report %q: %w", path, err)
	}
	if err := os.Chmod(path, artifactFileMode); err != nil {
		return fmt.Errorf("set JSON report permissions %q: %w", path, err)
	}
	return nil
}

func fileSHA256(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read artifact for checksum: %w", err)
	}
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}

func appendReason(existing, reason string) string {
	if existing == "" {
		return reason
	}
	return existing + "," + reason
}
