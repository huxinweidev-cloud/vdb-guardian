package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/h3xwave/vdb-guardian/internal/config"
	"github.com/h3xwave/vdb-guardian/internal/connectors"
	"github.com/h3xwave/vdb-guardian/internal/engine"
	"github.com/h3xwave/vdb-guardian/internal/fingerprints"
	"github.com/h3xwave/vdb-guardian/internal/jobs"
	"github.com/h3xwave/vdb-guardian/internal/pipeline"
)

type runOfflinePipelineOptions struct {
	ConfigPath  string
	ArtifactDir string
	JobID       string
	QueryIDs    []string
	JSON        bool
}

type repeatedStringFlag []string

func (f *repeatedStringFlag) String() string {
	return strings.Join(*f, ",")
}

func (f *repeatedStringFlag) Set(value string) error {
	*f = append(*f, value)
	return nil
}

type offlineMemoryFixture struct {
	Queries []offlineMemoryQueryFixture `json:"queries"`
}

type offlineMemoryQueryFixture struct {
	QueryID string              `json:"query_id"`
	Hits    []offlineHitFixture `json:"hits"`
}

type runOfflinePipelineSummary struct {
	JobID                 string  `json:"job_id"`
	QueryCount            int     `json:"query_count"`
	ConsistencyScore      float64 `json:"consistency_score"`
	SourceFingerprintPath string  `json:"source_fingerprint_path"`
	TargetFingerprintPath string  `json:"target_fingerprint_path"`
	ResultPath            string  `json:"result_path"`
}

var safeJobIDPattern = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

// runOfflinePipelineCommand parses flags, creates a Python-backed engine, and
// executes the typed-config offline pipeline command.
func runOfflinePipelineCommand(ctx context.Context, args []string) error {
	options, err := parseRunOfflinePipelineOptions(args)
	if err != nil {
		return err
	}
	pythonPath, pythonWorkDir, err := discoverPythonEngine()
	if err != nil {
		return sanitizeOfflinePipelineError(err)
	}
	_, err = runOfflinePipeline(ctx, options, engine.NewPythonRunner(pythonPath, pythonWorkDir), os.Stdout)
	return err
}

func parseRunOfflinePipelineOptions(args []string) (runOfflinePipelineOptions, error) {
	flags := flag.NewFlagSet("run-offline-pipeline", flag.ContinueOnError)
	configPath := flags.String("config", "", "path to typed vdb-guardian YAML config")
	artifactDir := flags.String("artifact-dir", "", "override local artifact output directory")
	jobID := flags.String("job-id", "", "override job id used for deterministic artifact names")
	jsonOutput := flags.Bool("json", false, "print machine-readable JSON summary")
	var queryIDFlags repeatedStringFlag
	var commaQueryIDs repeatedStringFlag
	flags.Var(&queryIDFlags, "query-id", "query id override; may be repeated")
	flags.Var(&commaQueryIDs, "query-ids", "comma-separated query id overrides")
	if err := flags.Parse(args); err != nil {
		return runOfflinePipelineOptions{}, err
	}
	if *configPath == "" {
		return runOfflinePipelineOptions{}, errors.New("run-offline-pipeline --config must not be empty")
	}
	queryIDs := append([]string{}, queryIDFlags...)
	for _, value := range commaQueryIDs {
		for _, item := range strings.Split(value, ",") {
			queryIDs = append(queryIDs, strings.TrimSpace(item))
		}
	}
	return runOfflinePipelineOptions{
		ConfigPath:  *configPath,
		ArtifactDir: *artifactDir,
		JobID:       *jobID,
		QueryIDs:    queryIDs,
		JSON:        *jsonOutput,
	}, nil
}

func runOfflinePipeline(
	ctx context.Context,
	options runOfflinePipelineOptions,
	compareEngine engine.Engine,
	stdout io.Writer,
) (runOfflinePipelineSummary, error) {
	if compareEngine == nil {
		return runOfflinePipelineSummary{}, errors.New("run-offline-pipeline engine must not be nil")
	}
	cfg, err := config.LoadFile(options.ConfigPath)
	if err != nil {
		return runOfflinePipelineSummary{}, sanitizeOfflinePipelineError(err)
	}
	queryIDs, err := resolveOfflineQueryIDs(options.QueryIDs, cfg.Query.OfflineQueryIDs, cfg.Query.SampleSize)
	if err != nil {
		return runOfflinePipelineSummary{}, sanitizeOfflinePipelineError(err)
	}
	artifactDir, err := resolveOfflineArtifactDir(options.ArtifactDir, cfg.Runtime.ArtifactStore)
	if err != nil {
		return runOfflinePipelineSummary{}, sanitizeOfflinePipelineError(err)
	}
	jobID, err := resolveOfflineJobID(options.JobID, cfg.Job.Name)
	if err != nil {
		return runOfflinePipelineSummary{}, sanitizeOfflinePipelineError(err)
	}
	sourceConnector, err := connectorFromOfflineConfig("source", cfg.Source, queryIDs, cfg.Query.ExpandK)
	if err != nil {
		return runOfflinePipelineSummary{}, sanitizeOfflinePipelineError(err)
	}
	targetConnector, err := connectorFromOfflineConfig("target", cfg.Target, queryIDs, cfg.Query.ExpandK)
	if err != nil {
		return runOfflinePipelineSummary{}, sanitizeOfflinePipelineError(err)
	}
	runner := jobs.NewVerificationRunner(compareEngine, artifactDir)
	buildOptions, err := offlineBuildOptions(cfg)
	if err != nil {
		return runOfflinePipelineSummary{}, sanitizeOfflinePipelineError(err)
	}
	offlinePipeline := pipeline.NewOfflinePipeline(sourceConnector, targetConnector, runner, artifactDir, buildOptions)
	result, err := offlinePipeline.Run(ctx, pipeline.OfflineRequest{
		JobID:    jobID,
		QueryIDs: queryIDs,
		TopK:     cfg.Query.TopK,
		ExpandK:  cfg.Query.ExpandK,
	})
	if err != nil {
		return runOfflinePipelineSummary{}, sanitizeOfflinePipelineError(err)
	}
	summary := runOfflinePipelineSummary{
		JobID:                 result.JobID,
		QueryCount:            len(queryIDs),
		ConsistencyScore:      result.VerificationResult.Output.ConsistencyScore,
		SourceFingerprintPath: result.SourceFingerprintPath,
		TargetFingerprintPath: result.TargetFingerprintPath,
		ResultPath:            result.VerificationResult.ResultPath,
	}
	if err := writeRunOfflinePipelineSummary(stdout, summary, options.JSON); err != nil {
		return runOfflinePipelineSummary{}, err
	}
	return summary, nil
}

func resolveOfflineQueryIDs(flagQueryIDs []string, configQueryIDs []string, sampleSize int) ([]string, error) {
	queryIDs := configQueryIDs
	if len(flagQueryIDs) > 0 {
		queryIDs = flagQueryIDs
	}
	cleaned := make([]string, 0, len(queryIDs))
	seen := make(map[string]struct{}, len(queryIDs))
	for _, queryID := range queryIDs {
		trimmed := strings.TrimSpace(queryID)
		if trimmed == "" {
			return nil, errors.New("offline query id must not be empty")
		}
		if _, ok := seen[trimmed]; ok {
			return nil, fmt.Errorf("duplicate query id %q", trimmed)
		}
		seen[trimmed] = struct{}{}
		cleaned = append(cleaned, trimmed)
	}
	if len(cleaned) == 0 {
		return nil, errors.New("run-offline-pipeline requires query.offline_query_ids or --query-id")
	}
	if len(flagQueryIDs) == 0 && sampleSize > 0 && len(cleaned) != sampleSize {
		return nil, fmt.Errorf("query.offline_query_ids count %d must match query.sample_size %d", len(cleaned), sampleSize)
	}
	return cleaned, nil
}

func resolveOfflineArtifactDir(override string, store config.ArtifactStoreConfig) (string, error) {
	if override != "" {
		return override, nil
	}
	switch store.Type {
	case "", "local":
		if store.Path == "" {
			return "", errors.New("runtime.artifact_store.path must not be empty for run-offline-pipeline")
		}
		return store.Path, nil
	case "memory":
		return "", errors.New("runtime.artifact_store.type memory is not supported by run-offline-pipeline")
	default:
		return "", fmt.Errorf("runtime.artifact_store.type %q is not supported", store.Type)
	}
}

func resolveOfflineJobID(override string, jobName string) (string, error) {
	if override != "" {
		return validateOfflineJobID(override)
	}
	slug := slugOfflineJobID(jobName)
	return validateOfflineJobID(slug)
}

func slugOfflineJobID(value string) string {
	value = strings.TrimSpace(value)
	var builder strings.Builder
	lastDash := false
	for _, char := range value {
		if (char >= 'a' && char <= 'z') || (char >= 'A' && char <= 'Z') || (char >= '0' && char <= '9') || char == '.' || char == '_' {
			builder.WriteRune(char)
			lastDash = false
			continue
		}
		if char == '-' || !lastDash {
			builder.WriteRune('-')
			lastDash = true
		}
	}
	return strings.Trim(builder.String(), "-")
}

func validateOfflineJobID(value string) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return "", errors.New("offline pipeline job id must not be empty")
	}
	if !safeJobIDPattern.MatchString(value) {
		return "", fmt.Errorf("offline pipeline job id %q contains unsupported characters", value)
	}
	return value, nil
}

func offlineBuildOptions(cfg config.Config) (fingerprints.BuildOptions, error) {
	if cfg.Fingerprint.Boundary.RankBeforeK <= 0 {
		return fingerprints.BuildOptions{}, errors.New("fingerprint.boundary.rank_before_k must be greater than zero for run-offline-pipeline")
	}
	return fingerprints.BuildOptions{
		TopK:      cfg.Query.TopK,
		StableK:   cfg.Query.TopK,
		BoundaryK: cfg.Fingerprint.Boundary.RankBeforeK,
	}, nil
}

func connectorFromOfflineConfig(
	field string,
	cfg config.ConnectorConfig,
	queryIDs []string,
	expandK int,
) (connectors.Connector, error) {
	if cfg.Type != "memory" {
		return nil, fmt.Errorf("%s.type %q is not supported by run-offline-pipeline; only memory is supported", field, cfg.Type)
	}
	fixturePath := strings.TrimSpace(cfg.Params["fixture"])
	if fixturePath == "" {
		return nil, fmt.Errorf("%s.params.fixture must not be empty for run-offline-pipeline", field)
	}
	return loadOfflineMemoryConnector(field, fixturePath, queryIDs, expandK)
}

func loadOfflineMemoryConnector(
	name string,
	fixturePath string,
	queryIDs []string,
	expandK int,
) (connectors.MemoryConnector, error) {
	data, err := os.ReadFile(fixturePath)
	if err != nil {
		return connectors.MemoryConnector{}, fmt.Errorf("read %s memory fixture %q: %w", name, filepath.Clean(fixturePath), err)
	}
	var fixture offlineMemoryFixture
	if err := json.Unmarshal(data, &fixture); err != nil {
		return connectors.MemoryConnector{}, fmt.Errorf("decode %s memory fixture %q: %w", name, filepath.Clean(fixturePath), err)
	}
	results, err := validateOfflineMemoryFixture(name, fixture, queryIDs, expandK)
	if err != nil {
		return connectors.MemoryConnector{}, err
	}
	return connectors.NewMemoryConnector(name, results), nil
}

func validateOfflineMemoryFixture(
	name string,
	fixture offlineMemoryFixture,
	queryIDs []string,
	expandK int,
) (map[string][]connectors.SearchHit, error) {
	if len(fixture.Queries) == 0 {
		return nil, fmt.Errorf("%s memory fixture queries must not be empty", name)
	}
	results := make(map[string][]connectors.SearchHit, len(fixture.Queries))
	for _, query := range fixture.Queries {
		queryID := strings.TrimSpace(query.QueryID)
		if queryID == "" {
			return nil, fmt.Errorf("%s memory fixture query_id must not be empty", name)
		}
		if _, ok := results[queryID]; ok {
			return nil, fmt.Errorf("%s memory fixture duplicate query_id %q", name, queryID)
		}
		if len(query.Hits) < expandK {
			return nil, fmt.Errorf("%s memory fixture query_id %q must contain at least expand_k hits", name, queryID)
		}
		hits, err := validateOfflineMemoryHits(name, queryID, query.Hits)
		if err != nil {
			return nil, err
		}
		results[queryID] = hits
	}
	for _, queryID := range queryIDs {
		if _, ok := results[queryID]; !ok {
			return nil, fmt.Errorf("%s memory fixture missing query_id %q", name, queryID)
		}
	}
	return results, nil
}

func validateOfflineMemoryHits(name string, queryID string, hits []offlineHitFixture) ([]connectors.SearchHit, error) {
	converted := make([]connectors.SearchHit, 0, len(hits))
	seen := make(map[string]struct{}, len(hits))
	for _, hit := range hits {
		id := strings.TrimSpace(hit.ID)
		if id == "" {
			return nil, fmt.Errorf("%s memory fixture query_id %q hit id must not be empty", name, queryID)
		}
		if _, ok := seen[id]; ok {
			return nil, fmt.Errorf("%s memory fixture query_id %q duplicate hit id %q", name, queryID, id)
		}
		seen[id] = struct{}{}
		if hit.Rank <= 0 {
			return nil, fmt.Errorf("%s memory fixture query_id %q hit rank must be positive", name, queryID)
		}
		converted = append(converted, connectors.SearchHit{ID: id, Rank: hit.Rank, Score: hit.Score})
	}
	return converted, nil
}

func writeRunOfflinePipelineSummary(stdout io.Writer, summary runOfflinePipelineSummary, jsonOutput bool) error {
	if jsonOutput {
		encoder := json.NewEncoder(stdout)
		encoder.SetIndent("", "  ")
		return encoder.Encode(summary)
	}
	_, err := fmt.Fprintf(stdout, "offline pipeline completed\njob_id: %s\nquery_count: %d\nconsistency_score: %.6f\nsource_fingerprint: %s\ntarget_fingerprint: %s\nresult: %s\n",
		summary.JobID,
		summary.QueryCount,
		summary.ConsistencyScore,
		summary.SourceFingerprintPath,
		summary.TargetFingerprintPath,
		summary.ResultPath,
	)
	return err
}

func sanitizeOfflinePipelineError(err error) error {
	if err == nil {
		return nil
	}
	message := err.Error()
	message = regexp.MustCompile(`(?i)(postgres(?:ql)?|mysql|mongodb|redis)://[^\s]+`).ReplaceAllString(message, `$1://[REDACTED]`)
	message = regexp.MustCompile(`(?i)(password|passwd|token|secret|api[_-]?key|access[_-]?key)=([^\s&]+)`).ReplaceAllString(message, `$1=[REDACTED]`)
	return errors.New(message)
}
