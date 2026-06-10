package jobs

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

const sqliteJobStoreSchemaVersion = 1

// SQLiteJobStore persists job records and audit events in a local SQLite database.
//
// The store uses SQLite transactions and constraints to provide durable local
// concurrency semantics across separate process-like handles. It preserves the
// job-store privacy boundary: rows contain lifecycle metadata, sanitized errors,
// and artifact/config references, never raw connector credentials, query vectors,
// payloads, or report bodies.
type SQLiteJobStore struct {
	db *sql.DB
}

// OpenSQLiteJobStore opens or creates a SQLite-backed durable job store at path.
//
// The parent directory is created with owner-only permissions. The database file
// is created with 0600 permissions when possible, and schema initialization is
// executed before the store is returned so callers fail fast on unusable paths.
func OpenSQLiteJobStore(ctx context.Context, path string) (*SQLiteJobStore, error) {
	if strings.TrimSpace(path) == "" {
		return nil, fmt.Errorf("%w: sqlite job store path must not be empty", ErrInvalidJobRequest)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("create sqlite job store directory: %w", err)
	}
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		file, createErr := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
		if createErr != nil && !errors.Is(createErr, os.ErrExist) {
			return nil, fmt.Errorf("create sqlite job store file: %w", createErr)
		}
		if createErr == nil {
			if closeErr := file.Close(); closeErr != nil {
				return nil, fmt.Errorf("close sqlite job store file: %w", closeErr)
			}
		}
	} else if err != nil {
		return nil, fmt.Errorf("stat sqlite job store file: %w", err)
	}

	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, fmt.Errorf("open sqlite job store: %w", err)
	}
	store := &SQLiteJobStore{db: db}
	if err := store.initialize(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	return store, nil
}

// Close releases the underlying SQLite database handle.
func (s *SQLiteJobStore) Close() error {
	return s.db.Close()
}

// Create inserts a durable job record or returns an existing record for the same idempotency key.
func (s *SQLiteJobStore) Create(ctx context.Context, request CreateJobRequest) (JobRecord, error) {
	if err := validateCreateJobRequest(request); err != nil {
		return JobRecord{}, err
	}
	tx, err := s.beginWriteTx(ctx)
	if err != nil {
		return JobRecord{}, err
	}
	defer rollbackUnlessCommitted(tx)

	if request.IdempotencyKey != "" {
		record, found, err := s.getByIdempotencyKey(ctx, tx, request.IdempotencyKey)
		if err != nil {
			return JobRecord{}, err
		}
		if found {
			if err := tx.Commit(); err != nil {
				return JobRecord{}, fmt.Errorf("commit sqlite idempotent create: %w", err)
			}
			return record, nil
		}
	}
	if exists, err := s.jobIDExists(ctx, tx, request.ID); err != nil {
		return JobRecord{}, err
	} else if exists {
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
	if _, err := tx.ExecContext(ctx, `
INSERT INTO jobs (
  id, name, kind, state, config_ref, artifact_root_ref, result_ref, idempotency_key,
  attempt, version, last_error_code, last_error_message, last_error_stage, last_error_at,
  operator_note, created_at, updated_at, started_at, completed_at
) VALUES (?, ?, ?, ?, ?, ?, ?, NULLIF(?, ''), ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
`, record.ID, record.Name, string(record.Kind), string(record.State), record.ConfigRef, record.ArtifactRootRef, record.ResultRef, record.IdempotencyKey,
		record.Attempt, record.Version, record.LastErrorCode, record.LastErrorMessage, string(record.LastErrorStage), encodeTimePtr(record.LastErrorAt),
		record.OperatorNote, encodeTime(record.CreatedAt), encodeTime(record.UpdatedAt), encodeTimePtr(record.StartedAt), encodeTimePtr(record.CompletedAt)); err != nil {
		return JobRecord{}, fmt.Errorf("insert sqlite job record: %w", err)
	}
	if err := s.insertEvent(ctx, tx, JobEvent{JobID: request.ID, ToState: StateCreated, EventType: JobEventCreated, Message: "job created", CreatedAt: now}); err != nil {
		return JobRecord{}, err
	}
	if err := tx.Commit(); err != nil {
		return JobRecord{}, fmt.Errorf("commit sqlite create: %w", err)
	}
	return record, nil
}

// Get returns a durable job record by id.
func (s *SQLiteJobStore) Get(ctx context.Context, jobID string) (JobRecord, error) {
	if strings.TrimSpace(jobID) == "" {
		return JobRecord{}, fmt.Errorf("%w: job id must not be empty", ErrInvalidJobRequest)
	}
	record, err := scanJobRecord(s.db.QueryRowContext(ctx, selectJobRecordSQL+` WHERE id = ?`, jobID))
	if errors.Is(err, sql.ErrNoRows) {
		return JobRecord{}, ErrJobNotFound
	}
	if err != nil {
		return JobRecord{}, err
	}
	return record, nil
}

// List returns durable job records matching the supplied state and kind filters.
func (s *SQLiteJobStore) List(ctx context.Context, filter JobListFilter) ([]JobRecord, error) {
	query := selectJobRecordSQL
	args := []any{}
	conditions := []string{}
	if filter.State != "" {
		conditions = append(conditions, "state = ?")
		args = append(args, string(filter.State))
	}
	if filter.Kind != "" {
		conditions = append(conditions, "kind = ?")
		args = append(args, string(filter.Kind))
	}
	if len(conditions) > 0 {
		query += " WHERE " + strings.Join(conditions, " AND ")
	}
	query += " ORDER BY created_at DESC, id DESC"

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list sqlite job records: %w", err)
	}
	defer rows.Close()

	records := []JobRecord{}
	for rows.Next() {
		record, err := scanJobRecord(rows)
		if err != nil {
			return nil, err
		}
		records = append(records, record)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate sqlite job records: %w", err)
	}
	return records, nil
}

// AdvanceState moves a non-terminal job through the normal lifecycle path.
func (s *SQLiteJobStore) AdvanceState(ctx context.Context, request AdvanceStateRequest) (JobRecord, error) {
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
func (s *SQLiteJobStore) RecordFailure(ctx context.Context, request FailureRequest) (JobRecord, error) {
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
func (s *SQLiteJobStore) Cancel(ctx context.Context, request CancelRequest) (JobRecord, error) {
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
func (s *SQLiteJobStore) ListEvents(ctx context.Context, jobID string) ([]JobEvent, error) {
	if strings.TrimSpace(jobID) == "" {
		return nil, fmt.Errorf("%w: job id must not be empty", ErrInvalidJobRequest)
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT event_id, job_id, from_state, to_state, event_type, message, metadata_json, created_at
FROM job_events
WHERE job_id = ?
ORDER BY event_id ASC
`, jobID)
	if err != nil {
		return nil, fmt.Errorf("list sqlite job events: %w", err)
	}
	defer rows.Close()

	events := []JobEvent{}
	for rows.Next() {
		event, err := scanJobEvent(rows)
		if err != nil {
			return nil, err
		}
		events = append(events, event)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate sqlite job events: %w", err)
	}
	return events, nil
}

func (s *SQLiteJobStore) initialize(ctx context.Context) error {
	statements := []string{
		`PRAGMA journal_mode=WAL`,
		`PRAGMA busy_timeout=5000`,
		`PRAGMA foreign_keys=ON`,
		`CREATE TABLE IF NOT EXISTS schema_migrations (version INTEGER PRIMARY KEY)`,
		`INSERT OR IGNORE INTO schema_migrations (version) VALUES (1)`,
		`CREATE TABLE IF NOT EXISTS jobs (
  id TEXT PRIMARY KEY,
  name TEXT NOT NULL,
  kind TEXT NOT NULL,
  state TEXT NOT NULL,
  config_ref TEXT NOT NULL DEFAULT '',
  artifact_root_ref TEXT NOT NULL DEFAULT '',
  result_ref TEXT NOT NULL DEFAULT '',
  idempotency_key TEXT UNIQUE,
  attempt INTEGER NOT NULL,
  version INTEGER NOT NULL,
  last_error_code TEXT NOT NULL DEFAULT '',
  last_error_message TEXT NOT NULL DEFAULT '',
  last_error_stage TEXT NOT NULL DEFAULT '',
  last_error_at TEXT,
  operator_note TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  started_at TEXT,
  completed_at TEXT
)`,
		`CREATE TABLE IF NOT EXISTS job_events (
  event_id INTEGER PRIMARY KEY AUTOINCREMENT,
  job_id TEXT NOT NULL REFERENCES jobs(id) ON DELETE CASCADE,
  from_state TEXT NOT NULL DEFAULT '',
  to_state TEXT NOT NULL DEFAULT '',
  event_type TEXT NOT NULL,
  message TEXT NOT NULL DEFAULT '',
  metadata_json TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL
)`,
		`CREATE INDEX IF NOT EXISTS idx_jobs_state_kind_created ON jobs(state, kind, created_at)`,
		`CREATE INDEX IF NOT EXISTS idx_job_events_job_id_event_id ON job_events(job_id, event_id)`,
	}
	for _, statement := range statements {
		if _, err := s.db.ExecContext(ctx, statement); err != nil {
			return fmt.Errorf("initialize sqlite job store: %w", err)
		}
	}
	return nil
}

func (s *SQLiteJobStore) beginWriteTx(ctx context.Context) (*sql.Tx, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin sqlite transaction: %w", err)
	}
	return tx, nil
}

func (s *SQLiteJobStore) updateState(ctx context.Context, request stateUpdateRequest) (JobRecord, error) {
	if strings.TrimSpace(request.jobID) == "" || request.expectedState == "" || request.expectedVersion < 1 || request.nextState == "" {
		return JobRecord{}, fmt.Errorf("%w: job id, expected state/version, and next state are required", ErrInvalidJobRequest)
	}
	tx, err := s.beginWriteTx(ctx)
	if err != nil {
		return JobRecord{}, err
	}
	defer rollbackUnlessCommitted(tx)

	record, err := scanJobRecord(tx.QueryRowContext(ctx, selectJobRecordSQL+` WHERE id = ?`, request.jobID))
	if errors.Is(err, sql.ErrNoRows) {
		return JobRecord{}, ErrJobNotFound
	}
	if err != nil {
		return JobRecord{}, err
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

	result, err := tx.ExecContext(ctx, `
UPDATE jobs
SET state = ?, result_ref = ?, version = ?, last_error_code = ?, last_error_message = ?, last_error_stage = ?, last_error_at = ?,
    updated_at = ?, started_at = ?, completed_at = ?
WHERE id = ? AND state = ? AND version = ?
`, string(record.State), record.ResultRef, record.Version, record.LastErrorCode, record.LastErrorMessage, string(record.LastErrorStage), encodeTimePtr(record.LastErrorAt),
		encodeTime(record.UpdatedAt), encodeTimePtr(record.StartedAt), encodeTimePtr(record.CompletedAt), request.jobID, string(request.expectedState), request.expectedVersion)
	if err != nil {
		return JobRecord{}, fmt.Errorf("update sqlite job record: %w", err)
	}
	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return JobRecord{}, fmt.Errorf("check sqlite job update rows: %w", err)
	}
	if rowsAffected != 1 {
		return JobRecord{}, fmt.Errorf("%w: expected %s/%d", ErrJobVersionMismatch, request.expectedState, request.expectedVersion)
	}
	if err := s.insertEvent(ctx, tx, JobEvent{JobID: request.jobID, FromState: previousState, ToState: request.nextState, EventType: request.eventType, Message: sanitizeStoredMessage(request.message), CreatedAt: now}); err != nil {
		return JobRecord{}, err
	}
	if err := tx.Commit(); err != nil {
		return JobRecord{}, fmt.Errorf("commit sqlite state update: %w", err)
	}
	return record, nil
}

func (s *SQLiteJobStore) getByIdempotencyKey(ctx context.Context, tx *sql.Tx, idempotencyKey string) (JobRecord, bool, error) {
	record, err := scanJobRecord(tx.QueryRowContext(ctx, selectJobRecordSQL+` WHERE idempotency_key = ?`, idempotencyKey))
	if errors.Is(err, sql.ErrNoRows) {
		return JobRecord{}, false, nil
	}
	if err != nil {
		return JobRecord{}, false, err
	}
	return record, true, nil
}

func (s *SQLiteJobStore) jobIDExists(ctx context.Context, tx *sql.Tx, jobID string) (bool, error) {
	var existingID string
	err := tx.QueryRowContext(ctx, `SELECT id FROM jobs WHERE id = ?`, jobID).Scan(&existingID)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("check sqlite job id: %w", err)
	}
	return true, nil
}

func (s *SQLiteJobStore) insertEvent(ctx context.Context, tx *sql.Tx, event JobEvent) error {
	_, err := tx.ExecContext(ctx, `
INSERT INTO job_events (job_id, from_state, to_state, event_type, message, metadata_json, created_at)
VALUES (?, ?, ?, ?, ?, ?, ?)
`, event.JobID, string(event.FromState), string(event.ToState), string(event.EventType), sanitizeStoredMessage(event.Message), event.MetadataJSON, encodeTime(event.CreatedAt))
	if err != nil {
		return fmt.Errorf("insert sqlite job event: %w", err)
	}
	return nil
}

const selectJobRecordSQL = `
SELECT id, name, kind, state, config_ref, artifact_root_ref, result_ref, COALESCE(idempotency_key, ''),
       attempt, version, last_error_code, last_error_message, last_error_stage, last_error_at,
       operator_note, created_at, updated_at, started_at, completed_at
FROM jobs`

type rowScanner interface {
	Scan(dest ...any) error
}

func scanJobRecord(scanner rowScanner) (JobRecord, error) {
	var record JobRecord
	var kind string
	var state string
	var lastErrorStage string
	var lastErrorAt sql.NullString
	var startedAt sql.NullString
	var completedAt sql.NullString
	var createdAt string
	var updatedAt string
	if err := scanner.Scan(
		&record.ID, &record.Name, &kind, &state, &record.ConfigRef, &record.ArtifactRootRef, &record.ResultRef, &record.IdempotencyKey,
		&record.Attempt, &record.Version, &record.LastErrorCode, &record.LastErrorMessage, &lastErrorStage, &lastErrorAt,
		&record.OperatorNote, &createdAt, &updatedAt, &startedAt, &completedAt,
	); err != nil {
		return JobRecord{}, err
	}
	record.Kind = JobKind(kind)
	record.State = State(state)
	record.LastErrorStage = State(lastErrorStage)
	var err error
	record.CreatedAt, err = decodeTime(createdAt)
	if err != nil {
		return JobRecord{}, err
	}
	record.UpdatedAt, err = decodeTime(updatedAt)
	if err != nil {
		return JobRecord{}, err
	}
	record.LastErrorAt, err = decodeTimePtr(lastErrorAt)
	if err != nil {
		return JobRecord{}, err
	}
	record.StartedAt, err = decodeTimePtr(startedAt)
	if err != nil {
		return JobRecord{}, err
	}
	record.CompletedAt, err = decodeTimePtr(completedAt)
	if err != nil {
		return JobRecord{}, err
	}
	return record, nil
}

func scanJobEvent(scanner rowScanner) (JobEvent, error) {
	var event JobEvent
	var fromState string
	var toState string
	var eventType string
	var createdAt string
	if err := scanner.Scan(&event.EventID, &event.JobID, &fromState, &toState, &eventType, &event.Message, &event.MetadataJSON, &createdAt); err != nil {
		return JobEvent{}, err
	}
	event.FromState = State(fromState)
	event.ToState = State(toState)
	event.EventType = JobEventType(eventType)
	parsed, err := decodeTime(createdAt)
	if err != nil {
		return JobEvent{}, err
	}
	event.CreatedAt = parsed
	return event, nil
}

func encodeTime(value time.Time) string {
	return value.UTC().Format(time.RFC3339Nano)
}

func encodeTimePtr(value *time.Time) any {
	if value == nil {
		return nil
	}
	encoded := encodeTime(*value)
	return encoded
}

func decodeTime(value string) (time.Time, error) {
	parsed, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		return time.Time{}, fmt.Errorf("decode sqlite timestamp %q: %w", value, err)
	}
	return parsed, nil
}

func decodeTimePtr(value sql.NullString) (*time.Time, error) {
	if !value.Valid || strings.TrimSpace(value.String) == "" {
		return nil, nil
	}
	parsed, err := decodeTime(value.String)
	if err != nil {
		return nil, err
	}
	return &parsed, nil
}

func rollbackUnlessCommitted(tx *sql.Tx) {
	_ = tx.Rollback()
}
