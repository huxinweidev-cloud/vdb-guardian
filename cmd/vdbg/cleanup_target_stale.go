package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/h3xwave/vdb-guardian/internal/migration"
)

type cleanupTargetStaleOptions struct {
	ReconcileReportPath   string
	PGVectorConnectionURL string
	TargetTable           string
	TargetIDColumn        string
	OutputPath            string
	ConfirmDeleteStale    bool
	AllowFullWipe         bool
}

type targetStaleDeleterFactory interface {
	New(connectionURL string, idColumn string) migration.TargetStaleDeleter
}

type pgvectorTargetStaleDeleterFactory struct{}

func (pgvectorTargetStaleDeleterFactory) New(connectionURL string, idColumn string) migration.TargetStaleDeleter {
	return migration.NewPGXPGVectorStaleTargetDeleterWithIDColumn(connectionURL, idColumn)
}

// runCleanupTargetStaleCommand deletes stale pgvector target rows from an audited reconciliation report.
func runCleanupTargetStaleCommand(ctx context.Context, args []string) error {
	return runCleanupTargetStaleCommandWithFactory(ctx, args, pgvectorTargetStaleDeleterFactory{}, os.Stdout)
}

func runCleanupTargetStaleCommandWithDeleter(args []string, factory targetStaleDeleterFactory, out io.Writer) error {
	return runCleanupTargetStaleCommandWithFactory(context.Background(), args, factory, out)
}

func runCleanupTargetStaleCommandWithFactory(ctx context.Context, args []string, factory targetStaleDeleterFactory, out io.Writer) error {
	options, err := parseCleanupTargetStaleOptions(args)
	if err != nil {
		return err
	}
	report, err := readTargetReconciliationReport(options.ReconcileReportPath)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "pending_delete_count: %d\n", len(report.StaleTargetIDs))
	fmt.Fprintf(out, "target_record_count: %d\n", report.Summary.TargetRecordCount)
	deleter := factory.New(options.PGVectorConnectionURL, options.TargetIDColumn)
	result, err := migration.CleanupStaleTargetRecords(ctx, deleter, migration.TargetStaleCleanupRequest{
		TargetTable:        options.TargetTable,
		Report:             report,
		ConfirmDeleteStale: options.ConfirmDeleteStale,
		AllowFullWipe:      options.AllowFullWipe,
	})
	if err != nil {
		if !options.AllowFullWipe && errors.Is(err, migration.ErrStaleCleanupRequiresFullWipeConfirmation) {
			// The library layer reports the wipe circuit breaker in
			// interface-neutral terms; translate the required confirmation
			// into the CLI flag the operator can actually pass.
			return fmt.Errorf("%w (pass --allow-full-wipe to confirm)", err)
		}
		return err
	}
	if err := writeTargetStaleCleanupResult(options.OutputPath, result); err != nil {
		return err
	}
	fmt.Fprintf(out, "target stale cleanup completed\n")
	fmt.Fprintf(out, "target_table: %s\n", result.TargetTable)
	fmt.Fprintf(out, "requested_delete_count: %d\n", result.RequestedDeleteCount)
	fmt.Fprintf(out, "deleted_count: %d\n", result.DeletedCount)
	fmt.Fprintf(out, "result: %s\n", options.OutputPath)
	return nil
}

func parseCleanupTargetStaleOptions(args []string) (cleanupTargetStaleOptions, error) {
	flagSet := flag.NewFlagSet("cleanup-target-stale", flag.ContinueOnError)
	flagSet.SetOutput(discardFlagOutput{})

	options := cleanupTargetStaleOptions{TargetIDColumn: "id"}
	flagSet.StringVar(&options.ReconcileReportPath, "reconcile-report", "", "path to target reconciliation report JSON")
	flagSet.StringVar(&options.PGVectorConnectionURL, "pgvector-connection-url", "", "PostgreSQL connection URL for pgvector target")
	flagSet.StringVar(&options.TargetTable, "target-table", "", "pgvector target table to delete stale records from")
	flagSet.StringVar(&options.TargetIDColumn, "target-id-column", "id", "pgvector target id column")
	flagSet.StringVar(&options.OutputPath, "output", "", "path to write stale cleanup result JSON")
	flagSet.BoolVar(&options.ConfirmDeleteStale, "confirm-delete-stale", false, "explicitly confirm deletion of stale target records")
	flagSet.BoolVar(&options.AllowFullWipe, "allow-full-wipe", false, "explicitly allow mass stale deletion when zero records matched or the stale ratio exceeds the wipe threshold")
	if err := flagSet.Parse(args); err != nil {
		return cleanupTargetStaleOptions{}, err
	}
	if options.ReconcileReportPath == "" {
		return cleanupTargetStaleOptions{}, errors.New("reconcile-report is required")
	}
	if options.PGVectorConnectionURL == "" {
		return cleanupTargetStaleOptions{}, errors.New("pgvector-connection-url is required")
	}
	if options.TargetTable == "" {
		return cleanupTargetStaleOptions{}, errors.New("target-table is required")
	}
	if options.TargetIDColumn == "" {
		return cleanupTargetStaleOptions{}, errors.New("target-id-column is required")
	}
	if options.OutputPath == "" {
		return cleanupTargetStaleOptions{}, errors.New("output is required")
	}
	if !options.ConfirmDeleteStale {
		return cleanupTargetStaleOptions{}, errors.New("confirm-delete-stale is required for destructive stale target cleanup")
	}
	return options, nil
}

func readTargetReconciliationReport(path string) (migration.TargetReconciliationReport, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return migration.TargetReconciliationReport{}, fmt.Errorf("read target reconciliation report: %w", err)
	}
	var report migration.TargetReconciliationReport
	if err := json.Unmarshal(data, &report); err != nil {
		return migration.TargetReconciliationReport{}, fmt.Errorf("decode target reconciliation report: %w", err)
	}
	return report, nil
}

func writeTargetStaleCleanupResult(path string, result migration.TargetStaleCleanupResult) error {
	data, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal target stale cleanup result: %w", err)
	}
	data = append(data, '\n')
	return migration.WriteSensitiveJSONFile0600(path, data, "target stale cleanup result")
}
