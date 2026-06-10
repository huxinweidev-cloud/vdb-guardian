package jobs

import (
	"context"
	"errors"
	"time"
)

// JobKind identifies the durable job workflow family stored by JobStore.
//
// It allows CLI, API, and future worker callers to filter records without
// persisting connector credentials or algorithm payloads in the job store.
type JobKind string

const (
	// JobKindOfflineVerify identifies an artifact-backed retrieval behavior verification job.
	JobKindOfflineVerify JobKind = "offline_verify"
	// JobKindCompareArtifacts identifies a direct comparison of pre-existing fingerprint artifacts.
	JobKindCompareArtifacts JobKind = "compare_artifacts"
	// JobKindMigrate identifies a vector migration job without an immediate verification run.
	JobKindMigrate JobKind = "migrate"
	// JobKindMigrateAndVerify identifies a migration job followed by retrieval behavior verification.
	JobKindMigrateAndVerify JobKind = "migrate_and_verify"
)

const (
	// MaxStoredErrorMessageLength bounds sanitized error summaries so job records cannot grow without limit.
	MaxStoredErrorMessageLength = 512
)

var (
	// ErrJobAlreadyExists reports that a create request reused an existing job id without an idempotency match.
	ErrJobAlreadyExists = errors.New("job already exists")
	// ErrJobNotFound reports that no durable job record exists for the requested id.
	ErrJobNotFound = errors.New("job not found")
	// ErrInvalidJobRequest reports that a create or mutation request is missing required safe metadata.
	ErrInvalidJobRequest = errors.New("invalid job request")
	// ErrInvalidStateTransition reports that a requested lifecycle transition skips or reverses the allowed path.
	ErrInvalidStateTransition = errors.New("invalid job state transition")
	// ErrTerminalStateMutation reports that a caller attempted to mutate a terminal job record.
	ErrTerminalStateMutation = errors.New("terminal job state cannot be mutated")
	// ErrJobVersionMismatch reports that optimistic concurrency checks failed.
	ErrJobVersionMismatch = errors.New("job version mismatch")
)

// JobStore persists lifecycle metadata, sanitized errors, and audit events for
// vdb-guardian jobs.
//
// Implementations store control-plane metadata only: job identity, lifecycle
// state, artifact references, bounded sanitized errors, and audit history. They
// must not persist raw connector DSNs, query vectors, customer payloads, or full
// fingerprint/report bodies because those belong outside the job-store boundary.
type JobStore interface {
	Create(ctx context.Context, request CreateJobRequest) (JobRecord, error)
	Get(ctx context.Context, jobID string) (JobRecord, error)
	List(ctx context.Context, filter JobListFilter) ([]JobRecord, error)
	AdvanceState(ctx context.Context, request AdvanceStateRequest) (JobRecord, error)
	RecordFailure(ctx context.Context, request FailureRequest) (JobRecord, error)
	Cancel(ctx context.Context, request CancelRequest) (JobRecord, error)
	ListEvents(ctx context.Context, jobID string) ([]JobEvent, error)
	Close() error
}

// JobRecord describes the durable lifecycle row for a vdb-guardian job.
//
// It intentionally stores references to configuration and artifact locations
// rather than raw configuration bodies so secrets and customer data stay outside
// the durable job store.
type JobRecord struct {
	ID               string
	Name             string
	Kind             JobKind
	State            State
	ConfigRef        string
	ArtifactRootRef  string
	ResultRef        string
	IdempotencyKey   string
	Attempt          int
	Version          int
	LastErrorCode    string
	LastErrorMessage string
	LastErrorStage   State
	LastErrorAt      *time.Time
	OperatorNote     string
	CreatedAt        time.Time
	UpdatedAt        time.Time
	StartedAt        *time.Time
	CompletedAt      *time.Time
}

// CreateJobRequest contains the safe metadata required to create a durable job record.
//
// ConfigRef and artifact references must be sanitized caller-visible references;
// callers must not pass raw database credentials or customer payloads.
type CreateJobRequest struct {
	ID              string
	Name            string
	Kind            JobKind
	ConfigRef       string
	ArtifactRootRef string
	ResultRef       string
	IdempotencyKey  string
	OperatorNote    string
}

// JobListFilter limits durable job listing by state and kind.
//
// Empty fields are treated as wildcards so CLI and API callers can request all
// jobs, only a lifecycle state, only a workflow kind, or both.
type JobListFilter struct {
	State State
	Kind  JobKind
}

// AdvanceStateRequest asks the store to move a job to the next normal lifecycle state.
//
// ExpectedState and ExpectedVersion provide optimistic concurrency protection;
// the transition succeeds only when the stored record still matches both values.
type AdvanceStateRequest struct {
	JobID           string
	ExpectedState   State
	ExpectedVersion int
	NextState       State
	ResultRef       string
	Message         string
}

// FailureRequest records a terminal FAILED state with sanitized error details.
//
// ErrorMessage is redacted and bounded before persistence so connector secrets,
// tokens, passwords, and long exception chains do not enter durable storage.
type FailureRequest struct {
	JobID           string
	ExpectedState   State
	ExpectedVersion int
	ErrorCode       string
	ErrorMessage    string
	Message         string
}

// CancelRequest records an operator-requested CANCELED terminal state.
//
// ExpectedState and ExpectedVersion prevent concurrent workers from overwriting
// more recent progress when cancellation races with normal lifecycle execution.
type CancelRequest struct {
	JobID           string
	ExpectedState   State
	ExpectedVersion int
	Message         string
}

// JobEventType identifies the audit event kind stored for a job mutation.
type JobEventType string

const (
	// JobEventCreated records initial durable job creation.
	JobEventCreated JobEventType = "created"
	// JobEventStateAdvanced records a normal lifecycle state transition.
	JobEventStateAdvanced JobEventType = "state_advanced"
	// JobEventFailed records a terminal failure transition.
	JobEventFailed JobEventType = "failed"
	// JobEventCanceled records a terminal operator cancellation transition.
	JobEventCanceled JobEventType = "canceled"
)

// JobEvent describes one sanitized audit event for a durable job record.
//
// MetadataJSON is reserved for small non-secret values such as counts, checksums,
// and artifact references; it must not contain raw connector credentials or data payloads.
type JobEvent struct {
	EventID      int64
	JobID        string
	FromState    State
	ToState      State
	EventType    JobEventType
	Message      string
	MetadataJSON string
	CreatedAt    time.Time
}
