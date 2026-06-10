package jobs

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func newTestLocalJobStore(t *testing.T) *LocalJobStore {
	t.Helper()
	store, err := OpenLocalJobStore(context.Background(), t.TempDir()+"/jobs.json")
	if err != nil {
		t.Fatalf("open sqlite job store: %v", err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Fatalf("close sqlite job store: %v", err)
		}
	})
	return store
}

func TestLocalJobStoreCreatePersistsAndGetReturnsRecord(t *testing.T) {
	storePath := t.TempDir() + "/jobs.json"
	store, err := OpenLocalJobStore(context.Background(), storePath)
	if err != nil {
		t.Fatalf("open local job store: %v", err)
	}

	record, err := store.Create(context.Background(), CreateJobRequest{
		ID:              "job-create",
		Name:            "Milvus to pgvector verification",
		Kind:            JobKindOfflineVerify,
		ConfigRef:       "configs/local.yaml",
		ArtifactRootRef: "artifacts/job-create",
		IdempotencyKey:  "create-key",
	})
	if err != nil {
		t.Fatalf("create job: %v", err)
	}

	got, err := store.Get(context.Background(), record.ID)
	if err != nil {
		t.Fatalf("get job: %v", err)
	}

	if got.ID != "job-create" || got.Name != "Milvus to pgvector verification" || got.Kind != JobKindOfflineVerify {
		t.Fatalf("unexpected record identity: %#v", got)
	}
	if got.State != StateCreated {
		t.Fatalf("expected CREATED state, got %s", got.State)
	}
	if got.Version != 1 || got.Attempt != 1 {
		t.Fatalf("expected initial version and attempt to be 1, got version=%d attempt=%d", got.Version, got.Attempt)
	}
	if got.CreatedAt.IsZero() || got.UpdatedAt.IsZero() {
		t.Fatalf("expected timestamps to be persisted: %#v", got)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close local job store: %v", err)
	}
	reopened, err := OpenLocalJobStore(context.Background(), storePath)
	if err != nil {
		t.Fatalf("reopen local job store: %v", err)
	}
	reopenedRecord, err := reopened.Get(context.Background(), record.ID)
	if err != nil {
		t.Fatalf("get reopened job: %v", err)
	}
	if reopenedRecord.ID != record.ID || reopenedRecord.State != StateCreated {
		t.Fatalf("expected record to survive reopen, got %#v", reopenedRecord)
	}
}

func TestLocalJobStoreCreateWithSameIdempotencyKeyReturnsExistingRecord(t *testing.T) {
	store := newTestLocalJobStore(t)

	first, err := store.Create(context.Background(), CreateJobRequest{
		ID:             "job-original",
		Name:           "Original",
		Kind:           JobKindOfflineVerify,
		IdempotencyKey: "shared-key",
	})
	if err != nil {
		t.Fatalf("create first job: %v", err)
	}

	second, err := store.Create(context.Background(), CreateJobRequest{
		ID:             "job-duplicate-request",
		Name:           "Duplicate Request",
		Kind:           JobKindMigrateAndVerify,
		IdempotencyKey: "shared-key",
	})
	if err != nil {
		t.Fatalf("create idempotent job: %v", err)
	}

	if second.ID != first.ID || second.Name != first.Name || second.Kind != first.Kind {
		t.Fatalf("expected existing record for idempotency key, got %#v want %#v", second, first)
	}
}

func TestLocalJobStoreRejectsDuplicateJobIDWithoutIdempotencyMatch(t *testing.T) {
	store := newTestLocalJobStore(t)

	_, err := store.Create(context.Background(), CreateJobRequest{ID: "job-duplicate", Name: "First", Kind: JobKindOfflineVerify})
	if err != nil {
		t.Fatalf("create first job: %v", err)
	}

	_, err = store.Create(context.Background(), CreateJobRequest{ID: "job-duplicate", Name: "Second", Kind: JobKindOfflineVerify})
	if !errors.Is(err, ErrJobAlreadyExists) {
		t.Fatalf("expected ErrJobAlreadyExists, got %v", err)
	}
}

func TestLocalJobStoreAdvanceStateFollowsLifecyclePath(t *testing.T) {
	store := newTestLocalJobStore(t)
	record, err := store.Create(context.Background(), CreateJobRequest{ID: "job-lifecycle", Name: "Lifecycle", Kind: JobKindOfflineVerify})
	if err != nil {
		t.Fatalf("create job: %v", err)
	}

	path := []State{
		StateValidatingConfig,
		StateConnectingSource,
		StateConnectingTarget,
		StateSamplingQueries,
		StateCollectingSourceResults,
		StateCollectingTargetResults,
		StateRunningFingerprintEngine,
		StateGeneratingReport,
		StateSucceeded,
	}
	for _, nextState := range path {
		record, err = store.AdvanceState(context.Background(), AdvanceStateRequest{
			JobID:           record.ID,
			ExpectedState:   record.State,
			ExpectedVersion: record.Version,
			NextState:       nextState,
			Message:         "advance lifecycle",
		})
		if err != nil {
			t.Fatalf("advance to %s: %v", nextState, err)
		}
	}

	if record.State != StateSucceeded || record.CompletedAt == nil || record.StartedAt == nil {
		t.Fatalf("expected succeeded terminal timestamps, got %#v", record)
	}
}

func TestLocalJobStoreRejectsSkippedOrBackwardTransitions(t *testing.T) {
	store := newTestLocalJobStore(t)
	record, err := store.Create(context.Background(), CreateJobRequest{ID: "job-invalid-transition", Name: "Invalid", Kind: JobKindOfflineVerify})
	if err != nil {
		t.Fatalf("create job: %v", err)
	}

	_, err = store.AdvanceState(context.Background(), AdvanceStateRequest{
		JobID:           record.ID,
		ExpectedState:   record.State,
		ExpectedVersion: record.Version,
		NextState:       StateConnectingSource,
	})
	if !errors.Is(err, ErrInvalidStateTransition) {
		t.Fatalf("expected skipped transition to be rejected, got %v", err)
	}

	record, err = store.AdvanceState(context.Background(), AdvanceStateRequest{
		JobID:           record.ID,
		ExpectedState:   record.State,
		ExpectedVersion: record.Version,
		NextState:       StateValidatingConfig,
	})
	if err != nil {
		t.Fatalf("advance to validating config: %v", err)
	}

	_, err = store.AdvanceState(context.Background(), AdvanceStateRequest{
		JobID:           record.ID,
		ExpectedState:   record.State,
		ExpectedVersion: record.Version,
		NextState:       StateCreated,
	})
	if !errors.Is(err, ErrInvalidStateTransition) {
		t.Fatalf("expected backward transition to be rejected, got %v", err)
	}
}

func TestLocalJobStoreRejectsTerminalStateMutation(t *testing.T) {
	store := newTestLocalJobStore(t)
	record, err := store.Create(context.Background(), CreateJobRequest{ID: "job-terminal", Name: "Terminal", Kind: JobKindOfflineVerify})
	if err != nil {
		t.Fatalf("create job: %v", err)
	}
	record, err = store.RecordFailure(context.Background(), FailureRequest{
		JobID:           record.ID,
		ExpectedState:   record.State,
		ExpectedVersion: record.Version,
		ErrorCode:       "ENGINE_ERROR",
		ErrorMessage:    "engine failed",
	})
	if err != nil {
		t.Fatalf("record failure: %v", err)
	}

	_, err = store.AdvanceState(context.Background(), AdvanceStateRequest{
		JobID:           record.ID,
		ExpectedState:   record.State,
		ExpectedVersion: record.Version,
		NextState:       StateSucceeded,
	})
	if !errors.Is(err, ErrTerminalStateMutation) {
		t.Fatalf("expected terminal mutation rejection, got %v", err)
	}
}

func TestLocalJobStoreRecordFailureStoresSanitizedBoundedError(t *testing.T) {
	store := newTestLocalJobStore(t)
	record, err := store.Create(context.Background(), CreateJobRequest{ID: "job-failure", Name: "Failure", Kind: JobKindOfflineVerify})
	if err != nil {
		t.Fatalf("create job: %v", err)
	}

	record, err = store.RecordFailure(context.Background(), FailureRequest{
		JobID:           record.ID,
		ExpectedState:   record.State,
		ExpectedVersion: record.Version,
		ErrorCode:       "CONNECTOR_ERROR",
		ErrorMessage:    strings.Repeat("prefix ", 80) + "connector://user:credential-placeholder@localhost/db token=credential-placeholder password=credential-placeholder",
	})
	if err != nil {
		t.Fatalf("record failure: %v", err)
	}

	if record.State != StateFailed || record.CompletedAt == nil || record.LastErrorAt == nil {
		t.Fatalf("expected failed record with terminal timestamps, got %#v", record)
	}
	if strings.Contains(record.LastErrorMessage, "credential-placeholder") {
		t.Fatalf("expected sensitive error fragments to be redacted, got %q", record.LastErrorMessage)
	}
	if len(record.LastErrorMessage) > MaxStoredErrorMessageLength {
		t.Fatalf("expected bounded error message, got length %d", len(record.LastErrorMessage))
	}
}

func TestLocalJobStoreCancelFromNonTerminalSetsCompletedAt(t *testing.T) {
	store := newTestLocalJobStore(t)
	record, err := store.Create(context.Background(), CreateJobRequest{ID: "job-cancel", Name: "Cancel", Kind: JobKindOfflineVerify})
	if err != nil {
		t.Fatalf("create job: %v", err)
	}

	record, err = store.Cancel(context.Background(), CancelRequest{
		JobID:           record.ID,
		ExpectedState:   record.State,
		ExpectedVersion: record.Version,
		Message:         "operator canceled",
	})
	if err != nil {
		t.Fatalf("cancel job: %v", err)
	}

	if record.State != StateCanceled || record.CompletedAt == nil {
		t.Fatalf("expected canceled terminal record, got %#v", record)
	}
}

func TestLocalJobStoreAdvanceStateRequiresExpectedVersion(t *testing.T) {
	store := newTestLocalJobStore(t)
	record, err := store.Create(context.Background(), CreateJobRequest{ID: "job-version", Name: "Version", Kind: JobKindOfflineVerify})
	if err != nil {
		t.Fatalf("create job: %v", err)
	}

	_, err = store.AdvanceState(context.Background(), AdvanceStateRequest{
		JobID:           record.ID,
		ExpectedState:   record.State,
		ExpectedVersion: record.Version + 1,
		NextState:       StateValidatingConfig,
	})
	if !errors.Is(err, ErrJobVersionMismatch) {
		t.Fatalf("expected version mismatch, got %v", err)
	}
}

func TestLocalJobStoreWritesAuditEventsForCreateTransitionAndFailure(t *testing.T) {
	store := newTestLocalJobStore(t)
	record, err := store.Create(context.Background(), CreateJobRequest{ID: "job-events", Name: "Events", Kind: JobKindOfflineVerify})
	if err != nil {
		t.Fatalf("create job: %v", err)
	}
	record, err = store.AdvanceState(context.Background(), AdvanceStateRequest{
		JobID:           record.ID,
		ExpectedState:   record.State,
		ExpectedVersion: record.Version,
		NextState:       StateValidatingConfig,
		Message:         "validate",
	})
	if err != nil {
		t.Fatalf("advance state: %v", err)
	}
	_, err = store.RecordFailure(context.Background(), FailureRequest{
		JobID:           record.ID,
		ExpectedState:   record.State,
		ExpectedVersion: record.Version,
		ErrorCode:       "CONFIG_INVALID",
		ErrorMessage:    "invalid config",
	})
	if err != nil {
		t.Fatalf("record failure: %v", err)
	}

	events, err := store.ListEvents(context.Background(), record.ID)
	if err != nil {
		t.Fatalf("list events: %v", err)
	}
	if len(events) != 3 {
		t.Fatalf("expected create, transition, failure events, got %d: %#v", len(events), events)
	}
	if events[0].EventType != JobEventCreated || events[1].EventType != JobEventStateAdvanced || events[2].EventType != JobEventFailed {
		t.Fatalf("unexpected event types: %#v", events)
	}
}

func TestLocalJobStoreListFiltersByStateAndKind(t *testing.T) {
	store := newTestLocalJobStore(t)

	first, err := store.Create(context.Background(), CreateJobRequest{ID: "job-list-1", Name: "List 1", Kind: JobKindOfflineVerify})
	if err != nil {
		t.Fatalf("create first job: %v", err)
	}
	_, err = store.AdvanceState(context.Background(), AdvanceStateRequest{
		JobID:           first.ID,
		ExpectedState:   first.State,
		ExpectedVersion: first.Version,
		NextState:       StateValidatingConfig,
	})
	if err != nil {
		t.Fatalf("advance first job: %v", err)
	}
	_, err = store.Create(context.Background(), CreateJobRequest{ID: "job-list-2", Name: "List 2", Kind: JobKindMigrateAndVerify})
	if err != nil {
		t.Fatalf("create second job: %v", err)
	}

	records, err := store.List(context.Background(), JobListFilter{State: StateValidatingConfig, Kind: JobKindOfflineVerify})
	if err != nil {
		t.Fatalf("list jobs: %v", err)
	}
	if len(records) != 1 || records[0].ID != "job-list-1" {
		t.Fatalf("expected only validating offline verify job, got %#v", records)
	}
}

func TestLocalJobStoreReturnsNotFoundForMissingJob(t *testing.T) {
	store := newTestLocalJobStore(t)

	_, err := store.Get(context.Background(), "missing-job")
	if !errors.Is(err, ErrJobNotFound) {
		t.Fatalf("expected ErrJobNotFound, got %v", err)
	}
}
