package main

import (
	"context"
	"flag"
	"fmt"
	"strings"
	"time"

	"github.com/h3xwave/vdb-guardian/internal/artifacts"
)

type repeatedRetentionFlag []string

func (f *repeatedRetentionFlag) String() string {
	return strings.Join(*f, ",")
}

func (f *repeatedRetentionFlag) Set(value string) error {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil
	}
	*f = append(*f, value)
	return nil
}

// runPlanArtifactRetentionCommand writes a dry-run Artifact Store cleanup plan without deleting files.
func runPlanArtifactRetentionCommand(ctx context.Context, args []string) error {
	options, err := parsePlanArtifactRetentionOptions(args)
	if err != nil {
		return err
	}
	plan, err := artifacts.PlanArtifactRetention(ctx, options)
	if err != nil {
		return err
	}
	fmt.Printf("artifact retention plan completed\n")
	fmt.Printf("delete_candidates: %d\n", len(plan.DeleteCandidates))
	fmt.Printf("protected_artifacts: %d\n", len(plan.ProtectedArtifacts))
	fmt.Printf("unmanaged_artifacts: %d\n", len(plan.UnmanagedArtifacts))
	fmt.Printf("warnings: %d\n", len(plan.Warnings))
	if options.OutputPath != "" {
		fmt.Printf("plan: %s\n", options.OutputPath)
	}
	return nil
}

func parsePlanArtifactRetentionOptions(args []string) (artifacts.RetentionPlanOptions, error) {
	flagSet := flag.NewFlagSet("plan-artifact-retention", flag.ContinueOnError)
	flagSet.SetOutput(discardFlagOutput{})
	var options artifacts.RetentionPlanOptions
	var retentionClasses repeatedRetentionFlag
	var jobIDs repeatedRetentionFlag
	olderThan := flagSet.String("older-than", "", "Select jobs whose artifact manifest created_at is older than this duration")
	flagSet.StringVar(&options.ArtifactDir, "artifact-dir", "", "Local Artifact Store root")
	flagSet.IntVar(&options.KeepLast, "keep-last", 0, "Protect the newest N jobs per retention class")
	flagSet.Var(&retentionClasses, "retention-class", "Retention class filter; repeat for diagnostic, report, or intermediate")
	flagSet.Var(&jobIDs, "job-id", "Job ID filter; repeat to select multiple jobs")
	flagSet.StringVar(&options.OutputPath, "output", "", "Optional JSON retention plan output path")
	if err := flagSet.Parse(args); err != nil {
		return artifacts.RetentionPlanOptions{}, err
	}
	if strings.TrimSpace(options.ArtifactDir) == "" {
		return artifacts.RetentionPlanOptions{}, fmt.Errorf("artifact-dir is required")
	}
	if *olderThan != "" {
		duration, err := time.ParseDuration(*olderThan)
		if err != nil {
			return artifacts.RetentionPlanOptions{}, fmt.Errorf("older-than must be a Go duration such as 168h: %w", err)
		}
		if duration <= 0 {
			return artifacts.RetentionPlanOptions{}, fmt.Errorf("older-than must be positive")
		}
		options.OlderThan = duration
	}
	if options.KeepLast < 0 {
		return artifacts.RetentionPlanOptions{}, fmt.Errorf("keep-last must not be negative")
	}
	options.RetentionClasses = append([]string(nil), retentionClasses...)
	options.JobIDs = append([]string(nil), jobIDs...)
	options.RedactArtifactDir = true
	return options, nil
}

// runCleanupArtifactsCommand deletes only reviewed plan candidates after explicit confirmation.
func runCleanupArtifactsCommand(ctx context.Context, args []string) error {
	options, err := parseCleanupArtifactsOptions(args)
	if err != nil {
		return err
	}
	result, err := artifacts.CleanupArtifacts(ctx, options)
	if err != nil {
		return err
	}
	fmt.Printf("artifact cleanup completed\n")
	fmt.Printf("deleted: %d\n", len(result.Deleted))
	fmt.Printf("skipped: %d\n", len(result.Skipped))
	fmt.Printf("failed: %d\n", len(result.Failed))
	fmt.Printf("warnings: %d\n", len(result.Warnings))
	if options.OutputPath != "" {
		fmt.Printf("result: %s\n", options.OutputPath)
	}
	return nil
}

func parseCleanupArtifactsOptions(args []string) (artifacts.CleanupOptions, error) {
	flagSet := flag.NewFlagSet("cleanup-artifacts", flag.ContinueOnError)
	flagSet.SetOutput(discardFlagOutput{})
	var options artifacts.CleanupOptions
	flagSet.StringVar(&options.ArtifactDir, "artifact-dir", "", "Local Artifact Store root")
	flagSet.StringVar(&options.PlanPath, "plan", "", "Reviewed JSON retention plan path")
	flagSet.StringVar(&options.OutputPath, "output", "", "Optional JSON cleanup result output path")
	flagSet.BoolVar(&options.Confirm, "confirm-delete-artifacts", false, "Explicitly confirm destructive artifact deletion")
	if err := flagSet.Parse(args); err != nil {
		return artifacts.CleanupOptions{}, err
	}
	if strings.TrimSpace(options.ArtifactDir) == "" {
		return artifacts.CleanupOptions{}, fmt.Errorf("artifact-dir is required")
	}
	if strings.TrimSpace(options.PlanPath) == "" {
		return artifacts.CleanupOptions{}, fmt.Errorf("plan is required")
	}
	if !options.Confirm {
		return artifacts.CleanupOptions{}, fmt.Errorf("cleanup requires --confirm-delete-artifacts")
	}
	return options, nil
}
