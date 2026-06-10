package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/h3xwave/vdb-guardian/internal/connectors"
	"github.com/h3xwave/vdb-guardian/internal/fingerprints"
	"github.com/h3xwave/vdb-guardian/internal/fixtures"
)

func TestParseMilvusArtifactOptions(t *testing.T) {
	options, err := parseMilvusArtifactOptions([]string{
		"--fixture", "fixture.json",
		"--address", "localhost:19530",
		"--output", "source-fingerprint.json",
		"--collection", "vectors",
		"--id-field", "vector_id",
		"--vector-field", "embedding",
		"--top-k", "4",
		"--expand-k", "7",
		"--stable-k", "3",
		"--boundary-k", "2",
		"--metric", "l2",
		"--batch-size", "2",
	})
	if err != nil {
		t.Fatalf("parseMilvusArtifactOptions returned error: %v", err)
	}
	if options.FixturePath != "fixture.json" || options.OutputPath != "source-fingerprint.json" {
		t.Fatalf("unexpected paths: %#v", options)
	}
	if options.Address != "localhost:19530" || options.Collection != "vectors" {
		t.Fatalf("unexpected address/collection options: %#v", options)
	}
	if options.IDField != "vector_id" || options.VectorField != "embedding" {
		t.Fatalf("unexpected field options: %#v", options)
	}
	if options.TopK != 4 || options.ExpandK != 7 || options.StableK != 3 || options.BoundaryK != 2 {
		t.Fatalf("unexpected build options: %#v", options)
	}
	if options.Metric != connectors.MilvusMetricL2 {
		t.Fatalf("unexpected metric: %s", options.Metric)
	}
	if options.BatchSize != 2 {
		t.Fatalf("unexpected batch size: %d", options.BatchSize)
	}
}

func TestParseMilvusArtifactOptionsRejectsInvalidInput(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want string
	}{
		{name: "missing fixture", args: []string{"--address", "localhost:19530", "--output", "out.json"}, want: "fixture"},
		{name: "missing address", args: []string{"--fixture", "fixture.json", "--output", "out.json"}, want: "address"},
		{name: "missing output", args: []string{"--fixture", "fixture.json", "--address", "localhost:19530"}, want: "output"},
		{name: "stable above top k", args: []string{"--fixture", "fixture.json", "--address", "localhost:19530", "--output", "out.json", "--top-k", "2", "--stable-k", "3"}, want: "stable-k"},
		{name: "expand below boundary", args: []string{"--fixture", "fixture.json", "--address", "localhost:19530", "--output", "out.json", "--top-k", "3", "--expand-k", "3", "--boundary-k", "2"}, want: "expand-k"},
		{name: "unsupported metric", args: []string{"--fixture", "fixture.json", "--address", "localhost:19530", "--output", "out.json", "--metric", "dot"}, want: "metric"},
		{name: "zero batch size", args: []string{"--fixture", "fixture.json", "--address", "localhost:19530", "--output", "out.json", "--batch-size", "0"}, want: "batch-size"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := parseMilvusArtifactOptions(tt.args)
			if err == nil {
				t.Fatalf("expected invalid options to fail")
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("expected %q error, got %v", tt.want, err)
			}
		})
	}
}

func TestRunMilvusArtifactWithInjectedConnectorWritesArtifact(t *testing.T) {
	fixturePath := writeSearchMilvusFixture(t, syntheticSearchMilvusDataset())
	outputPath := filepath.Join(t.TempDir(), "source-fingerprint.json")
	fake := &fakeMilvusArtifactConnector{
		response: connectors.SearchResponse{Hits: []connectors.SearchHit{
			{ID: "vec-000002", Rank: 2, Score: 0.9},
			{ID: "vec-000001", Rank: 1, Score: 0.99},
			{ID: "vec-000003", Rank: 3, Score: 0.8},
			{ID: "vec-000004", Rank: 4, Score: 0.7},
		}},
	}
	err := runMilvusArtifactWithFactory(context.Background(), []string{
		"--fixture", fixturePath,
		"--address", "localhost:19530",
		"--output", outputPath,
		"--collection", "items",
		"--id-field", "id",
		"--vector-field", "embedding",
		"--top-k", "3",
		"--expand-k", "4",
		"--stable-k", "2",
		"--boundary-k", "1",
		"--batch-size", "2",
	}, fake.newConnector)
	if err != nil {
		t.Fatalf("runMilvusArtifactWithFactory returned error: %v", err)
	}
	if !fake.connected || !fake.closed {
		t.Fatalf("expected connector to connect and close")
	}
	if fake.address != "localhost:19530" {
		t.Fatalf("unexpected address: %s", fake.address)
	}
	if fake.config.DefaultCollection != "items" || fake.config.IDField != "id" || fake.config.VectorField != "embedding" {
		t.Fatalf("unexpected Milvus config: %#v", fake.config)
	}
	if len(fake.batchRequests) != 1 || len(fake.batchRequests[0]) != 1 {
		t.Fatalf("expected one batched search request, got %#v", fake.batchRequests)
	}
	if fake.batchRequests[0][0].ExpandK != 4 || fake.batchRequests[0][0].TopK != 3 {
		t.Fatalf("unexpected search request: %#v", fake.batchRequests[0][0])
	}
	artifact := readMilvusFingerprintArtifact(t, outputPath)
	if len(artifact.Fingerprints) != 1 {
		t.Fatalf("expected one fingerprint, got %d", len(artifact.Fingerprints))
	}
	fingerprint := artifact.Fingerprints[0]
	assertEqualStringSlices(t, fingerprint.TopKIDs, []string{"vec-000001", "vec-000002", "vec-000003"})
	assertEqualStringSlices(t, fingerprint.StableNeighbors, []string{"vec-000001", "vec-000002"})
	assertEqualStringSlices(t, fingerprint.BoundaryCandidates, []string{"vec-000003", "vec-000004"})
}

func TestRunMilvusArtifactBatchAlignsDistinctResponsesWithFixtureQueries(t *testing.T) {
	dataset := syntheticSearchMilvusDataset()
	dataset.QueryCount = 2
	dataset.Queries = []fixtures.SyntheticVector{
		{ID: "query-a", Vector: []float64{0.7, 0.8, 0.9}},
		{ID: "query-b", Vector: []float64{0.4, 0.5, 0.6}},
	}
	fixturePath := writeSearchMilvusFixture(t, dataset)
	batchOutputPath := filepath.Join(t.TempDir(), "batch-fingerprint.json")
	sequentialOutputPath := filepath.Join(t.TempDir(), "sequential-fingerprint.json")
	responses := []connectors.SearchResponse{
		{Hits: []connectors.SearchHit{
			{ID: "a-1", Rank: 1, Score: 0.99},
			{ID: "a-2", Rank: 2, Score: 0.89},
			{ID: "a-3", Rank: 3, Score: 0.79},
			{ID: "a-4", Rank: 4, Score: 0.69},
		}},
		{Hits: []connectors.SearchHit{
			{ID: "b-1", Rank: 1, Score: 0.98},
			{ID: "b-2", Rank: 2, Score: 0.88},
			{ID: "b-3", Rank: 3, Score: 0.78},
			{ID: "b-4", Rank: 4, Score: 0.68},
		}},
	}
	batchFake := &fakeMilvusArtifactConnector{responses: responses}
	sequentialFake := &fakeMilvusArtifactConnector{responses: responses}
	args := []string{
		"--fixture", fixturePath,
		"--address", "localhost:19530",
		"--collection", "items",
		"--id-field", "id",
		"--vector-field", "embedding",
		"--top-k", "3",
		"--expand-k", "4",
		"--stable-k", "2",
		"--boundary-k", "1",
	}

	if err := runMilvusArtifactWithFactory(context.Background(), append(append([]string{}, args...), "--output", batchOutputPath, "--batch-size", "2"), batchFake.newConnector); err != nil {
		t.Fatalf("run batched Milvus artifact: %v", err)
	}
	if err := runMilvusArtifactWithFactory(context.Background(), append(append([]string{}, args...), "--output", sequentialOutputPath, "--batch-size", "1"), sequentialFake.newConnector); err != nil {
		t.Fatalf("run sequential Milvus artifact: %v", err)
	}
	if len(batchFake.batchRequests) != 1 || len(batchFake.batchRequests[0]) != 2 {
		t.Fatalf("expected one batch with two requests, got %#v", batchFake.batchRequests)
	}
	if len(sequentialFake.searchRequests) != 2 {
		t.Fatalf("expected two sequential requests, got %#v", sequentialFake.searchRequests)
	}
	assertFloat64SlicesEqual(t, batchFake.batchRequests[0][0].QueryVector, dataset.Queries[0].Vector)
	assertFloat64SlicesEqual(t, batchFake.batchRequests[0][1].QueryVector, dataset.Queries[1].Vector)

	batchArtifact := readMilvusFingerprintArtifact(t, batchOutputPath)
	sequentialArtifact := readMilvusFingerprintArtifact(t, sequentialOutputPath)
	if !reflect.DeepEqual(batchArtifact, sequentialArtifact) {
		t.Fatalf("expected deterministic batch and sequential artifacts to match\nbatch: %#v\nsequential: %#v", batchArtifact, sequentialArtifact)
	}
	if len(batchArtifact.Fingerprints) != 2 {
		t.Fatalf("expected two fingerprints, got %d", len(batchArtifact.Fingerprints))
	}
	if batchArtifact.Fingerprints[0].QueryID != "query-a" || batchArtifact.Fingerprints[1].QueryID != "query-b" {
		t.Fatalf("unexpected query ID order: %#v", batchArtifact.Fingerprints)
	}
	assertEqualStringSlices(t, batchArtifact.Fingerprints[0].TopKIDs, []string{"a-1", "a-2", "a-3"})
	assertEqualStringSlices(t, batchArtifact.Fingerprints[1].TopKIDs, []string{"b-1", "b-2", "b-3"})
}

func TestRunMilvusArtifactFallsBackWithoutBatchConnector(t *testing.T) {
	dataset := syntheticSearchMilvusDataset()
	dataset.QueryCount = 2
	dataset.Queries = []fixtures.SyntheticVector{
		{ID: "query-a", Vector: []float64{0.7, 0.8, 0.9}},
		{ID: "query-b", Vector: []float64{0.4, 0.5, 0.6}},
	}
	fixturePath := writeSearchMilvusFixture(t, dataset)
	outputPath := filepath.Join(t.TempDir(), "source-fingerprint.json")
	fake := &fakeSequentialMilvusArtifactConnector{responses: []connectors.SearchResponse{
		{Hits: []connectors.SearchHit{{ID: "a-1", Rank: 1, Score: 0.99}, {ID: "a-2", Rank: 2, Score: 0.89}, {ID: "a-3", Rank: 3, Score: 0.79}, {ID: "a-4", Rank: 4, Score: 0.69}}},
		{Hits: []connectors.SearchHit{{ID: "b-1", Rank: 1, Score: 0.98}, {ID: "b-2", Rank: 2, Score: 0.88}, {ID: "b-3", Rank: 3, Score: 0.78}, {ID: "b-4", Rank: 4, Score: 0.68}}},
	}}

	err := runMilvusArtifactWithFactory(context.Background(), []string{
		"--fixture", fixturePath,
		"--address", "localhost:19530",
		"--output", outputPath,
		"--top-k", "3",
		"--expand-k", "4",
		"--stable-k", "2",
		"--boundary-k", "1",
		"--batch-size", "2",
	}, fake.newConnector)
	if err != nil {
		t.Fatalf("runMilvusArtifactWithFactory returned error: %v", err)
	}
	if len(fake.searchRequests) != 2 {
		t.Fatalf("expected two sequential requests, got %#v", fake.searchRequests)
	}
	artifact := readMilvusFingerprintArtifact(t, outputPath)
	if artifact.Fingerprints[0].QueryID != "query-a" || artifact.Fingerprints[1].QueryID != "query-b" {
		t.Fatalf("unexpected query ID order: %#v", artifact.Fingerprints)
	}
}

type fakeMilvusArtifactConnector struct {
	address        string
	config         connectors.MilvusConfig
	connected      bool
	closed         bool
	searchRequests []connectors.SearchRequest
	batchRequests  [][]connectors.SearchRequest
	response       connectors.SearchResponse
	responses      []connectors.SearchResponse
}

func (f *fakeMilvusArtifactConnector) newConnector(address string, config connectors.MilvusConfig) (milvusSearchConnector, error) {
	f.address = address
	f.config = config
	return f, nil
}

func (f *fakeMilvusArtifactConnector) Connect(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f.connected = true
	return nil
}

func (f *fakeMilvusArtifactConnector) Count(ctx context.Context, collection string) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	return 0, nil
}

func (f *fakeMilvusArtifactConnector) Search(ctx context.Context, req connectors.SearchRequest) (connectors.SearchResponse, error) {
	if err := ctx.Err(); err != nil {
		return connectors.SearchResponse{}, err
	}
	f.searchRequests = append(f.searchRequests, req)
	if len(f.responses) > 0 {
		return f.responses[len(f.searchRequests)-1], nil
	}
	return f.response, nil
}

func (f *fakeMilvusArtifactConnector) SearchBatch(ctx context.Context, requests []connectors.SearchRequest) ([]connectors.SearchResponse, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	f.batchRequests = append(f.batchRequests, append([]connectors.SearchRequest(nil), requests...))
	responses := make([]connectors.SearchResponse, len(requests))
	for index := range responses {
		if len(f.responses) > 0 {
			responses[index] = f.responses[index]
			continue
		}
		responses[index] = f.response
	}
	return responses, nil
}

func (f *fakeMilvusArtifactConnector) Close() error {
	f.closed = true
	return nil
}

type fakeSequentialMilvusArtifactConnector struct {
	connected      bool
	closed         bool
	searchRequests []connectors.SearchRequest
	responses      []connectors.SearchResponse
}

func (f *fakeSequentialMilvusArtifactConnector) newConnector(address string, config connectors.MilvusConfig) (milvusSearchConnector, error) {
	return f, nil
}

func (f *fakeSequentialMilvusArtifactConnector) Connect(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f.connected = true
	return nil
}

func (f *fakeSequentialMilvusArtifactConnector) Count(ctx context.Context, collection string) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	return 0, nil
}

func (f *fakeSequentialMilvusArtifactConnector) Search(ctx context.Context, req connectors.SearchRequest) (connectors.SearchResponse, error) {
	if err := ctx.Err(); err != nil {
		return connectors.SearchResponse{}, err
	}
	f.searchRequests = append(f.searchRequests, req)
	return f.responses[len(f.searchRequests)-1], nil
}

func (f *fakeSequentialMilvusArtifactConnector) Close() error {
	f.closed = true
	return nil
}

func readMilvusFingerprintArtifact(t *testing.T, path string) fingerprints.Artifact {
	t.Helper()
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read output artifact: %v", err)
	}
	var artifact fingerprints.Artifact
	if err := json.Unmarshal(content, &artifact); err != nil {
		t.Fatalf("decode artifact: %v", err)
	}
	return artifact
}

func assertFloat64SlicesEqual(t *testing.T, got []float64, want []float64) {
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
