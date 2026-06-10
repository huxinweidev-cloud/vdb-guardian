package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/h3xwave/vdb-guardian/internal/migration"
)

func TestParseCleanupTargetStaleOptionsRequiresExplicitConfirmation(t *testing.T) {
	_, err := parseCleanupTargetStaleOptions([]string{
		"--reconcile-report", "report.json",
		"--pgvector-connection-url", "postgres://[REDACTED]",
		"--target-table", "items",
		"--output", "cleanup-result.json",
	})
	if err == nil || !strings.Contains(err.Error(), "confirm-delete-stale") {
		t.Fatalf("expected confirm-delete-stale error, got %v", err)
	}
}

func TestParseCleanupTargetStaleOptionsRequiresInputs(t *testing.T) {
	cases := []struct {
		name string
		args []string
		want string
	}{
		{name: "report", args: []string{"--pgvector-connection-url", "postgres://[REDACTED]", "--target-table", "items", "--output", "out.json", "--confirm-delete-stale"}, want: "reconcile-report"},
		{name: "connection", args: []string{"--reconcile-report", "report.json", "--target-table", "items", "--output", "out.json", "--confirm-delete-stale"}, want: "pgvector-connection-url"},
		{name: "table", args: []string{"--reconcile-report", "report.json", "--pgvector-connection-url", "postgres://[REDACTED]", "--output", "out.json", "--confirm-delete-stale"}, want: "target-table"},
		{name: "output", args: []string{"--reconcile-report", "report.json", "--pgvector-connection-url", "postgres://[REDACTED]", "--target-table", "items", "--confirm-delete-stale"}, want: "output"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := parseCleanupTargetStaleOptions(tc.args)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected %q error, got %v", tc.want, err)
			}
		})
	}
}

func TestRunCleanupTargetStaleCommandDeletesOnlyReportStaleIDsAndWrites0600Result(t *testing.T) {
	dir := t.TempDir()
	reportPath := filepath.Join(dir, "reconcile.json")
	writeJSONFixture(t, reportPath, cleanupCLIReconciliationReportFixture([]string{"sku-2", "sku-1"}))
	resultPath := filepath.Join(dir, "cleanup-result.json")
	deleter := &recordingCleanupCLIDeleter{deleted: 2}

	err := runCleanupTargetStaleCommandWithDeleter([]string{
		"--reconcile-report", reportPath,
		"--pgvector-connection-url", "postgres://user:***@localhost/db",
		"--target-table", "items",
		"--target-id-column", "sku",
		"--output", resultPath,
		"--confirm-delete-stale",
	}, deleter, io.Discard)
	if err != nil {
		t.Fatalf("runCleanupTargetStaleCommandWithDeleter returned error: %v", err)
	}
	if deleter.connectionURL != "postgres://user:***@localhost/db" {
		t.Fatalf("deleter connectionURL = %q", deleter.connectionURL)
	}
	if deleter.idColumn != "sku" {
		t.Fatalf("deleter idColumn = %q", deleter.idColumn)
	}
	if deleter.table != "items" {
		t.Fatalf("deleter table = %q", deleter.table)
	}
	if got := strings.Join(deleter.ids, ","); got != "sku-1,sku-2" {
		t.Fatalf("deleter ids = %#v", deleter.ids)
	}
	info, err := os.Stat(resultPath)
	if err != nil {
		t.Fatalf("stat cleanup result: %v", err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Fatalf("cleanup result mode = %#o", got)
	}
	data, err := os.ReadFile(resultPath)
	if err != nil {
		t.Fatalf("read cleanup result: %v", err)
	}
	if strings.Contains(string(data), "postgres://") || strings.Contains(string(data), "pass") {
		t.Fatalf("cleanup result leaked connection URL: %s", data)
	}
	var result migration.TargetStaleCleanupResult
	if err := json.Unmarshal(data, &result); err != nil {
		t.Fatalf("decode cleanup result: %v", err)
	}
	if result.RequestedDeleteCount != 2 || result.DeletedCount != 2 || strings.Join(result.DeletedStaleIDs, ",") != "sku-1,sku-2" {
		t.Fatalf("cleanup result = %#v", result)
	}
}

func TestParseCleanupTargetStaleOptionsDefaultsAllowFullWipeToFalse(t *testing.T) {
	options, err := parseCleanupTargetStaleOptions([]string{
		"--reconcile-report", "report.json",
		"--pgvector-connection-url", "postgres://[REDACTED]",
		"--target-table", "items",
		"--output", "cleanup-result.json",
		"--confirm-delete-stale",
	})
	if err != nil {
		t.Fatalf("parseCleanupTargetStaleOptions returned error: %v", err)
	}
	if options.AllowFullWipe {
		t.Fatal("AllowFullWipe defaulted to true, want false")
	}
}

func TestParseCleanupTargetStaleOptionsParsesAllowFullWipeFlag(t *testing.T) {
	options, err := parseCleanupTargetStaleOptions([]string{
		"--reconcile-report", "report.json",
		"--pgvector-connection-url", "postgres://[REDACTED]",
		"--target-table", "items",
		"--output", "cleanup-result.json",
		"--confirm-delete-stale",
		"--allow-full-wipe",
	})
	if err != nil {
		t.Fatalf("parseCleanupTargetStaleOptions returned error: %v", err)
	}
	if !options.AllowFullWipe {
		t.Fatal("AllowFullWipe = false after --allow-full-wipe, want true")
	}
}

func TestRunCleanupTargetStaleCommandRejectsFullWipeWithoutAllowFullWipeFlag(t *testing.T) {
	dir := t.TempDir()
	reportPath := filepath.Join(dir, "reconcile.json")
	writeJSONFixture(t, reportPath, cleanupCLIFullWipeReconciliationReportFixture([]string{"sku-1", "sku-2"}))
	deleter := &recordingCleanupCLIDeleter{}

	err := runCleanupTargetStaleCommandWithDeleter([]string{
		"--reconcile-report", reportPath,
		"--pgvector-connection-url", "postgres://user:***@localhost/db",
		"--target-table", "items",
		"--output", filepath.Join(dir, "cleanup.json"),
		"--confirm-delete-stale",
	}, deleter, io.Discard)
	if err == nil {
		t.Fatal("expected full wipe rejection error without --allow-full-wipe")
	}
	if !errors.Is(err, migration.ErrStaleCleanupRequiresFullWipeConfirmation) {
		t.Fatalf("error = %v, want ErrStaleCleanupRequiresFullWipeConfirmation sentinel", err)
	}
	if !strings.Contains(err.Error(), "--allow-full-wipe") {
		t.Fatalf("error = %v, want --allow-full-wipe flag hint for operators", err)
	}
	if strings.Contains(err.Error(), "AllowFullWipe") {
		t.Fatalf("error = %v, must not leak Go field names to operators", err)
	}
	if deleter.called {
		t.Fatal("deleter was called for full wipe report without --allow-full-wipe")
	}
}

func TestRunCleanupTargetStaleCommandPassesAllowFullWipeFlagThroughToCleanup(t *testing.T) {
	dir := t.TempDir()
	reportPath := filepath.Join(dir, "reconcile.json")
	writeJSONFixture(t, reportPath, cleanupCLIFullWipeReconciliationReportFixture([]string{"sku-1", "sku-2"}))
	deleter := &recordingCleanupCLIDeleter{deleted: 2}

	err := runCleanupTargetStaleCommandWithDeleter([]string{
		"--reconcile-report", reportPath,
		"--pgvector-connection-url", "postgres://user:***@localhost/db",
		"--target-table", "items",
		"--output", filepath.Join(dir, "cleanup.json"),
		"--confirm-delete-stale",
		"--allow-full-wipe",
	}, deleter, io.Discard)
	if err != nil {
		t.Fatalf("runCleanupTargetStaleCommandWithDeleter returned error with --allow-full-wipe: %v", err)
	}
	if !deleter.called {
		t.Fatal("deleter was not called despite --allow-full-wipe")
	}
	if got := strings.Join(deleter.ids, ","); got != "sku-1,sku-2" {
		t.Fatalf("deleter ids = %#v", deleter.ids)
	}
}

func TestRunCleanupTargetStaleCommandPrintsDeleteScaleBeforeDeletion(t *testing.T) {
	dir := t.TempDir()
	reportPath := filepath.Join(dir, "reconcile.json")
	writeJSONFixture(t, reportPath, cleanupCLIReconciliationReportFixture([]string{"sku-2", "sku-1"}))
	deleter := &recordingCleanupCLIDeleter{err: context.DeadlineExceeded}
	var out bytes.Buffer

	err := runCleanupTargetStaleCommandWithDeleter([]string{
		"--reconcile-report", reportPath,
		"--pgvector-connection-url", "postgres://user:***@localhost/db",
		"--target-table", "items",
		"--output", filepath.Join(dir, "cleanup.json"),
		"--confirm-delete-stale",
	}, deleter, &out)
	if err == nil {
		t.Fatal("expected deleter error to propagate")
	}
	if !strings.Contains(out.String(), "pending_delete_count: 2") {
		t.Fatalf("output missing pre-delete pending_delete_count, got %q", out.String())
	}
	if strings.Contains(out.String(), "requested_delete_count") {
		t.Fatalf("pre-delete output must not reuse the post-delete requested_delete_count key, got %q", out.String())
	}
	if !strings.Contains(out.String(), "target_record_count: 5") {
		t.Fatalf("output missing pre-delete target_record_count, got %q", out.String())
	}
}

func TestRunCleanupTargetStaleCommandDoesNotCreateDeleterForInvalidReport(t *testing.T) {
	dir := t.TempDir()
	reportPath := filepath.Join(dir, "reconcile.json")
	writeJSONFixture(t, reportPath, migration.TargetReconciliationReport{SchemaVersion: "unsupported"})
	deleter := &recordingCleanupCLIDeleter{}

	err := runCleanupTargetStaleCommandWithDeleter([]string{
		"--reconcile-report", reportPath,
		"--pgvector-connection-url", "postgres://user:***@localhost/db",
		"--target-table", "items",
		"--output", filepath.Join(dir, "cleanup.json"),
		"--confirm-delete-stale",
	}, deleter, io.Discard)
	if err == nil {
		t.Fatal("expected invalid report error")
	}
	if deleter.called {
		t.Fatal("deleter was called for invalid report")
	}
	if strings.Contains(err.Error(), "postgres://") || strings.Contains(err.Error(), "pass") {
		t.Fatalf("error leaked connection URL: %v", err)
	}
}

func cleanupCLIReconciliationReportFixture(staleIDs []string) migration.TargetReconciliationReport {
	return cleanupCLIReconciliationReportFixtureWithMatched(3, staleIDs)
}

func cleanupCLIFullWipeReconciliationReportFixture(staleIDs []string) migration.TargetReconciliationReport {
	return cleanupCLIReconciliationReportFixtureWithMatched(0, staleIDs)
}

func cleanupCLIReconciliationReportFixtureWithMatched(matched int, staleIDs []string) migration.TargetReconciliationReport {
	return migration.TargetReconciliationReport{
		SchemaVersion: migration.TargetReconciliationReportVersion,
		Status:        migration.TargetReconciliationStatusFail,
		Summary: migration.TargetReconciliationSummary{
			SourceRecordCount:  matched,
			TargetRecordCount:  matched + len(staleIDs),
			MatchedRecordCount: matched,
			StaleTargetCount:   len(staleIDs),
		},
		StaleTargetIDs: append([]string(nil), staleIDs...),
	}
}

type recordingCleanupCLIDeleter struct {
	connectionURL string
	idColumn      string
	called        bool
	table         string
	ids           []string
	deleted       int64
	err           error
}

func (d *recordingCleanupCLIDeleter) New(connectionURL string, idColumn string) migration.TargetStaleDeleter {
	d.connectionURL = connectionURL
	d.idColumn = idColumn
	return d
}

func (d *recordingCleanupCLIDeleter) DeleteTargetRecords(ctx context.Context, table string, ids []string) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	d.called = true
	d.table = table
	d.ids = append([]string(nil), ids...)
	return d.deleted, d.err
}
