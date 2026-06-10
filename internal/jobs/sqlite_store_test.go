package jobs

import (
	"context"
	"errors"
	"os"
	"testing"
)

func openTestSQLiteJobStore(t *testing.T, path string) *SQLiteJobStore {
	t.Helper()
	store, err := OpenSQLiteJobStore(context.Background(), path)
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

func TestSQLiteJobStoreCreatesSQLiteDatabaseFile(t *testing.T) {
	path := t.TempDir() + "/jobs.sqlite"
	store := openTestSQLiteJobStore(t, path)

	_, err := store.Create(context.Background(), CreateJobRequest{ID: "job-sqlite-file", Name: "SQLite File", Kind: JobKindOfflineVerify})
	if err != nil {
		t.Fatalf("create job: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close sqlite job store: %v", err)
	}

	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read sqlite database file: %v", err)
	}
	const sqliteHeader = "SQLite format 3\x00"
	if len(content) < len(sqliteHeader) || string(content[:len(sqliteHeader)]) != sqliteHeader {
		t.Fatalf("expected SQLite database header, got %q", string(content[:min(len(content), len(sqliteHeader))]))
	}
}

func TestSQLiteJobStoreSeparateOpensShareIdempotencyUniqueness(t *testing.T) {
	path := t.TempDir() + "/jobs.sqlite"
	firstStore := openTestSQLiteJobStore(t, path)
	secondStore := openTestSQLiteJobStore(t, path)

	first, err := firstStore.Create(context.Background(), CreateJobRequest{
		ID:             "job-original",
		Name:           "Original",
		Kind:           JobKindOfflineVerify,
		IdempotencyKey: "same-idempotency-key",
	})
	if err != nil {
		t.Fatalf("create first job: %v", err)
	}

	second, err := secondStore.Create(context.Background(), CreateJobRequest{
		ID:             "job-retry",
		Name:           "Retry",
		Kind:           JobKindMigrateAndVerify,
		IdempotencyKey: "same-idempotency-key",
	})
	if err != nil {
		t.Fatalf("create retry through separate open: %v", err)
	}
	if second.ID != first.ID || second.Name != first.Name || second.Kind != first.Kind {
		t.Fatalf("expected existing record from separate open, got %#v want %#v", second, first)
	}

	records, err := firstStore.List(context.Background(), JobListFilter{})
	if err != nil {
		t.Fatalf("list jobs: %v", err)
	}
	if len(records) != 1 || records[0].ID != first.ID {
		t.Fatalf("expected one idempotent record, got %#v", records)
	}
}

func TestSQLiteJobStoreSeparateOpensEnforceExpectedVersion(t *testing.T) {
	path := t.TempDir() + "/jobs.sqlite"
	firstStore := openTestSQLiteJobStore(t, path)
	secondStore := openTestSQLiteJobStore(t, path)

	record, err := firstStore.Create(context.Background(), CreateJobRequest{ID: "job-version", Name: "Version", Kind: JobKindOfflineVerify})
	if err != nil {
		t.Fatalf("create job: %v", err)
	}
	advanced, err := firstStore.AdvanceState(context.Background(), AdvanceStateRequest{
		JobID:           record.ID,
		ExpectedState:   record.State,
		ExpectedVersion: record.Version,
		NextState:       StateValidatingConfig,
		Message:         "first worker advanced",
	})
	if err != nil {
		t.Fatalf("advance first handle: %v", err)
	}

	_, err = secondStore.AdvanceState(context.Background(), AdvanceStateRequest{
		JobID:           record.ID,
		ExpectedState:   record.State,
		ExpectedVersion: record.Version,
		NextState:       StateValidatingConfig,
		Message:         "stale worker advanced",
	})
	if !errors.Is(err, ErrJobVersionMismatch) {
		t.Fatalf("expected version mismatch from stale separate open, got %v", err)
	}

	got, err := secondStore.Get(context.Background(), record.ID)
	if err != nil {
		t.Fatalf("get through second handle: %v", err)
	}
	if got.Version != advanced.Version || got.State != advanced.State {
		t.Fatalf("expected second handle to observe committed update, got %#v want %#v", got, advanced)
	}
}

func TestSQLiteJobStoreSeparateOpensRejectTerminalMutation(t *testing.T) {
	path := t.TempDir() + "/jobs.sqlite"
	firstStore := openTestSQLiteJobStore(t, path)
	secondStore := openTestSQLiteJobStore(t, path)

	record, err := firstStore.Create(context.Background(), CreateJobRequest{ID: "job-terminal", Name: "Terminal", Kind: JobKindOfflineVerify})
	if err != nil {
		t.Fatalf("create job: %v", err)
	}
	failed, err := firstStore.RecordFailure(context.Background(), FailureRequest{
		JobID:           record.ID,
		ExpectedState:   record.State,
		ExpectedVersion: record.Version,
		ErrorCode:       "ENGINE_ERROR",
		ErrorMessage:    "engine failed",
	})
	if err != nil {
		t.Fatalf("record failure: %v", err)
	}

	_, err = secondStore.AdvanceState(context.Background(), AdvanceStateRequest{
		JobID:           failed.ID,
		ExpectedState:   failed.State,
		ExpectedVersion: failed.Version,
		NextState:       StateSucceeded,
	})
	if !errors.Is(err, ErrTerminalStateMutation) {
		t.Fatalf("expected terminal mutation rejection from separate open, got %v", err)
	}
}

func TestSQLiteJobStoreSeparateOpensKeepAuditEventsConsistent(t *testing.T) {
	path := t.TempDir() + "/jobs.sqlite"
	firstStore := openTestSQLiteJobStore(t, path)
	secondStore := openTestSQLiteJobStore(t, path)

	record, err := firstStore.Create(context.Background(), CreateJobRequest{ID: "job-events", Name: "Events", Kind: JobKindOfflineVerify})
	if err != nil {
		t.Fatalf("create job: %v", err)
	}
	record, err = secondStore.AdvanceState(context.Background(), AdvanceStateRequest{
		JobID:           record.ID,
		ExpectedState:   record.State,
		ExpectedVersion: record.Version,
		NextState:       StateValidatingConfig,
		Message:         "validate password=credential-placeholder token=credential-placeholder",
	})
	if err != nil {
		t.Fatalf("advance through second handle: %v", err)
	}
	_, err = firstStore.Cancel(context.Background(), CancelRequest{
		JobID:           record.ID,
		ExpectedState:   record.State,
		ExpectedVersion: record.Version,
		Message:         "operator canceled",
	})
	if err != nil {
		t.Fatalf("cancel through first handle: %v", err)
	}

	events, err := secondStore.ListEvents(context.Background(), record.ID)
	if err != nil {
		t.Fatalf("list events through second handle: %v", err)
	}
	if len(events) != 3 {
		t.Fatalf("expected three cross-handle audit events, got %d: %#v", len(events), events)
	}
	for index, event := range events {
		if event.EventID != int64(index+1) {
			t.Fatalf("expected monotonic event id %d, got %#v", index+1, events)
		}
	}
	if events[0].EventType != JobEventCreated || events[1].EventType != JobEventStateAdvanced || events[2].EventType != JobEventCanceled {
		t.Fatalf("unexpected event types: %#v", events)
	}
	if events[1].Message != "validate password=[REDACTED] token=[REDACTED]" {
		t.Fatalf("expected sanitized event message, got %q", events[1].Message)
	}
}
