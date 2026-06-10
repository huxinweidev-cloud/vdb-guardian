package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

const localJobStoreSchemaVersion = 1

var secretAssignmentPattern = regexp.MustCompile(`(?i)(password|passwd|pwd|token|secret|api[_-]?key)=([^\s&]+)`)

// LocalJobStore persists job records and audit events in a local JSON file.
//
// The store is a dependency-free durable backend for CLI-first deployments and
// tests. It preserves the same metadata boundary intended for future SQLite or
// server-backed stores: only lifecycle state, sanitized errors, and artifact
// references are persisted, never raw connector credentials or artifact bodies.
type LocalJobStore struct {
	path string
	mu   sync.Mutex
}

// OpenLocalJobStore opens or creates a dependency-free local durable job store at path.
//
// The parent directory is created with owner-only permissions and the store file
// is written with 0600 permissions. An empty path returns an error because
// callers must make the durable storage location explicit.
func OpenLocalJobStore(ctx context.Context, path string) (*LocalJobStore, error) {
	if strings.TrimSpace(path) == "" {
		return nil, fmt.Errorf("%w: local job store path must not be empty", ErrInvalidJobRequest)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("create local job store directory: %w", err)
	}
	store := &LocalJobStore{path: path}
	if _, err := store.load(ctx); err != nil {
		return nil, err
	}
	return store, nil
}

// Close releases resources held by the local job store.
//
// LocalJobStore does not keep open file handles, so Close currently returns nil;
// it is provided to satisfy JobStore and to preserve parity with future SQL-backed stores.
func (s *LocalJobStore) Close() error {
	return nil
}

// Create inserts a durable job record or returns an existing record for the same idempotency key.
//
// A new record starts in CREATED with attempt and version set to 1. If the
// request reuses an idempotency key, the previously persisted record is returned
// unchanged so retries do not create duplicate migration verification jobs.
func (s *LocalJobStore) Create(ctx context.Context, request CreateJobRequest) (JobRecord, error) {
	if err := validateCreateJobRequest(request); err != nil {
		return JobRecord{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	data, err := s.load(ctx)
	if err != nil {
		return JobRecord{}, err
	}
	if request.IdempotencyKey != "" {
		for _, record := range data.Records {
			if record.IdempotencyKey == request.IdempotencyKey {
				return record, nil
			}
		}
	}
	if _, exists := data.Records[request.ID]; exists {
		return JobRecord{}, fmt.Errorf("%w: %s", ErrJobAlreadyExists, request.ID)
	}

	now := time.Now().UTC()
	record := JobRecord{
		ID:              request.ID,
		Name:            request.Name,
		Kind:            request.Kind,
		State:           StateCreated,
		ConfigRef:       sanitizeReference(request.ConfigRef),
		ArtifactRootRef: sanitizeReference(request.ArtifactRootRef),
		ResultRef:       sanitizeReference(request.ResultRef),
		IdempotencyKey:  request.IdempotencyKey,
		Attempt:         1,
		Version:         1,
		OperatorNote:    sanitizeStoredMessage(request.OperatorNote),
		CreatedAt:       now,
		UpdatedAt:       now,
	}
	data.Records[request.ID] = record
	data.NextEventID++
	data.Events = append(data.Events, JobEvent{
		EventID:   data.NextEventID,
		JobID:     request.ID,
		ToState:   StateCreated,
		EventType: JobEventCreated,
		Message:   "job created",
		CreatedAt: now,
	})
	if err := s.save(ctx, data); err != nil {
		return JobRecord{}, err
	}
	return record, nil
}

// Get returns a durable job record by id.
//
// ErrJobNotFound is returned when the id has not been persisted so callers can
// distinguish missing jobs from file I/O failures.
func (s *LocalJobStore) Get(ctx context.Context, jobID string) (JobRecord, error) {
	if strings.TrimSpace(jobID) == "" {
		return JobRecord{}, fmt.Errorf("%w: job id must not be empty", ErrInvalidJobRequest)
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	data, err := s.load(ctx)
	if err != nil {
		return JobRecord{}, err
	}
	record, exists := data.Records[jobID]
	if !exists {
		return JobRecord{}, ErrJobNotFound
	}
	return record, nil
}

// List returns durable job records matching the supplied state and kind filters.
//
// Empty filter fields are wildcards. Results are ordered newest-first by creation
// time and then id for deterministic CLI and API list views.
func (s *LocalJobStore) List(ctx context.Context, filter JobListFilter) ([]JobRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	data, err := s.load(ctx)
	if err != nil {
		return nil, err
	}
	records := []JobRecord{}
	for _, record := range data.Records {
		if filter.State != "" && record.State != filter.State {
			continue
		}
		if filter.Kind != "" && record.Kind != filter.Kind {
			continue
		}
		records = append(records, record)
	}
	sort.Slice(records, func(left int, right int) bool {
		if records[left].CreatedAt.Equal(records[right].CreatedAt) {
			return records[left].ID > records[right].ID
		}
		return records[left].CreatedAt.After(records[right].CreatedAt)
	})
	return records, nil
}

// AdvanceState moves a non-terminal job through the normal lifecycle path.
//
// The update is persisted atomically and succeeds only when ExpectedState and
// ExpectedVersion match the stored row, preventing concurrent callers from
// silently overwriting progress.
func (s *LocalJobStore) AdvanceState(ctx context.Context, request AdvanceStateRequest) (JobRecord, error) {
	return s.updateState(ctx, stateUpdateRequest{
		jobID:           request.JobID,
		expectedState:   request.ExpectedState,
		expectedVersion: request.ExpectedVersion,
		nextState:       request.NextState,
		resultRef:       request.ResultRef,
		message:         request.Message,
		eventType:       JobEventStateAdvanced,
		validate:        validateNormalTransition,
	})
}

// RecordFailure marks a non-terminal job as FAILED and stores sanitized error fields.
//
// The persisted error message is redacted and bounded before insertion so raw
// credentials, tokens, and long exception chains do not leak into durable records.
func (s *LocalJobStore) RecordFailure(ctx context.Context, request FailureRequest) (JobRecord, error) {
	return s.updateState(ctx, stateUpdateRequest{
		jobID:            request.JobID,
		expectedState:    request.ExpectedState,
		expectedVersion:  request.ExpectedVersion,
		nextState:        StateFailed,
		message:          firstNonEmpty(request.Message, request.ErrorMessage),
		eventType:        JobEventFailed,
		validate:         validateTerminalTransition,
		lastErrorCode:    sanitizeStoredMessage(request.ErrorCode),
		lastErrorMessage: sanitizeStoredMessage(request.ErrorMessage),
	})
}

// Cancel marks a non-terminal job as CANCELED.
//
// Cancellation is explicit operator control-plane metadata. It does not delete
// artifacts or mutate any external vector database resources.
func (s *LocalJobStore) Cancel(ctx context.Context, request CancelRequest) (JobRecord, error) {
	return s.updateState(ctx, stateUpdateRequest{
		jobID:           request.JobID,
		expectedState:   request.ExpectedState,
		expectedVersion: request.ExpectedVersion,
		nextState:       StateCanceled,
		message:         request.Message,
		eventType:       JobEventCanceled,
		validate:        validateTerminalTransition,
	})
}

// ListEvents returns sanitized audit events for a durable job record.
//
// Events are ordered by their monotonically increasing event id so callers can
// reconstruct the lifecycle history without inspecting mutable row fields.
func (s *LocalJobStore) ListEvents(ctx context.Context, jobID string) ([]JobEvent, error) {
	if strings.TrimSpace(jobID) == "" {
		return nil, fmt.Errorf("%w: job id must not be empty", ErrInvalidJobRequest)
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	data, err := s.load(ctx)
	if err != nil {
		return nil, err
	}
	events := []JobEvent{}
	for _, event := range data.Events {
		if event.JobID == jobID {
			events = append(events, event)
		}
	}
	sort.Slice(events, func(left int, right int) bool {
		return events[left].EventID < events[right].EventID
	})
	return events, nil
}

type localJobStoreData struct {
	SchemaVersion int                  `json:"schema_version"`
	NextEventID   int64                `json:"next_event_id"`
	Records       map[string]JobRecord `json:"records"`
	Events        []JobEvent           `json:"events"`
}

type stateUpdateRequest struct {
	jobID            string
	expectedState    State
	expectedVersion  int
	nextState        State
	resultRef        string
	message          string
	eventType        JobEventType
	validate         func(State, State) error
	lastErrorCode    string
	lastErrorMessage string
}

func (s *LocalJobStore) updateState(ctx context.Context, request stateUpdateRequest) (JobRecord, error) {
	if strings.TrimSpace(request.jobID) == "" || request.expectedState == "" || request.expectedVersion < 1 || request.nextState == "" {
		return JobRecord{}, fmt.Errorf("%w: job id, expected state/version, and next state are required", ErrInvalidJobRequest)
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	data, err := s.load(ctx)
	if err != nil {
		return JobRecord{}, err
	}
	record, exists := data.Records[request.jobID]
	if !exists {
		return JobRecord{}, ErrJobNotFound
	}
	if record.State != request.expectedState || record.Version != request.expectedVersion {
		return JobRecord{}, fmt.Errorf("%w: expected %s/%d got %s/%d", ErrJobVersionMismatch, request.expectedState, request.expectedVersion, record.State, record.Version)
	}
	if record.State.IsTerminal() {
		return JobRecord{}, fmt.Errorf("%w: %s", ErrTerminalStateMutation, record.State)
	}
	if err := request.validate(record.State, request.nextState); err != nil {
		return JobRecord{}, err
	}

	now := time.Now().UTC()
	previousState := record.State
	record.State = request.nextState
	record.Version++
	record.UpdatedAt = now
	if record.StartedAt == nil && previousState == StateCreated && request.nextState != StateCreated {
		record.StartedAt = &now
	}
	if request.resultRef != "" {
		record.ResultRef = sanitizeReference(request.resultRef)
	}
	if request.nextState.IsTerminal() {
		record.CompletedAt = &now
	}
	if request.nextState == StateFailed {
		record.LastErrorCode = request.lastErrorCode
		record.LastErrorMessage = request.lastErrorMessage
		record.LastErrorStage = previousState
		record.LastErrorAt = &now
	}
	data.Records[request.jobID] = record
	data.NextEventID++
	data.Events = append(data.Events, JobEvent{
		EventID:   data.NextEventID,
		JobID:     request.jobID,
		FromState: previousState,
		ToState:   request.nextState,
		EventType: request.eventType,
		Message:   sanitizeStoredMessage(request.message),
		CreatedAt: now,
	})
	if err := s.save(ctx, data); err != nil {
		return JobRecord{}, err
	}
	return record, nil
}

func (s *LocalJobStore) load(ctx context.Context) (localJobStoreData, error) {
	if err := ctx.Err(); err != nil {
		return localJobStoreData{}, err
	}
	content, err := os.ReadFile(s.path)
	if errors.Is(err, os.ErrNotExist) {
		data := localJobStoreData{
			SchemaVersion: localJobStoreSchemaVersion,
			Records:       map[string]JobRecord{},
			Events:        []JobEvent{},
		}
		return data, s.save(ctx, data)
	}
	if err != nil {
		return localJobStoreData{}, fmt.Errorf("read local job store %q: %w", s.path, err)
	}
	var data localJobStoreData
	if err := json.Unmarshal(content, &data); err != nil {
		return localJobStoreData{}, fmt.Errorf("decode local job store %q: %w", s.path, err)
	}
	if data.SchemaVersion != localJobStoreSchemaVersion {
		return localJobStoreData{}, fmt.Errorf("unsupported local job store schema version %d", data.SchemaVersion)
	}
	if data.Records == nil {
		data.Records = map[string]JobRecord{}
	}
	if data.Events == nil {
		data.Events = []JobEvent{}
	}
	return data, nil
}

func (s *LocalJobStore) save(ctx context.Context, data localJobStoreData) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	payload, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		return fmt.Errorf("encode local job store: %w", err)
	}
	temporaryPath := s.path + ".tmp"
	if err := os.WriteFile(temporaryPath, payload, 0o600); err != nil {
		return fmt.Errorf("write local job store temp file: %w", err)
	}
	if err := os.Rename(temporaryPath, s.path); err != nil {
		return fmt.Errorf("replace local job store file: %w", err)
	}
	return nil
}

func validateCreateJobRequest(request CreateJobRequest) error {
	if strings.TrimSpace(request.ID) == "" || strings.TrimSpace(request.Name) == "" || strings.TrimSpace(string(request.Kind)) == "" {
		return fmt.Errorf("%w: id, name, and kind are required", ErrInvalidJobRequest)
	}
	return nil
}

func validateNormalTransition(from State, to State) error {
	allowed := map[State]State{
		StateCreated:                  StateValidatingConfig,
		StateValidatingConfig:         StateConnectingSource,
		StateConnectingSource:         StateConnectingTarget,
		StateConnectingTarget:         StateSamplingQueries,
		StateSamplingQueries:          StateCollectingSourceResults,
		StateCollectingSourceResults:  StateCollectingTargetResults,
		StateCollectingTargetResults:  StateRunningFingerprintEngine,
		StateRunningFingerprintEngine: StateGeneratingReport,
		StateGeneratingReport:         StateSucceeded,
	}
	if allowed[from] != to {
		return fmt.Errorf("%w: %s -> %s", ErrInvalidStateTransition, from, to)
	}
	return nil
}

func validateTerminalTransition(from State, to State) error {
	if from.IsTerminal() {
		return fmt.Errorf("%w: %s", ErrTerminalStateMutation, from)
	}
	if to != StateFailed && to != StateCanceled {
		return fmt.Errorf("%w: %s -> %s", ErrInvalidStateTransition, from, to)
	}
	return nil
}

func sanitizeReference(value string) string {
	return sanitizeStoredMessage(value)
}

func sanitizeStoredMessage(value string) string {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return ""
	}
	trimmed = redactURLs(trimmed)
	trimmed = secretAssignmentPattern.ReplaceAllString(trimmed, "$1=[REDACTED]")
	if len(trimmed) > MaxStoredErrorMessageLength {
		trimmed = trimmed[:MaxStoredErrorMessageLength]
	}
	return trimmed
}

func redactURLs(value string) string {
	fields := strings.Fields(value)
	for index, field := range fields {
		parsed, err := url.Parse(field)
		if err == nil && parsed.Scheme != "" && parsed.User != nil {
			parsed.User = url.UserPassword("[REDACTED]", "[REDACTED]")
			fields[index] = parsed.String()
		}
	}
	return strings.Join(fields, " ")
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}
