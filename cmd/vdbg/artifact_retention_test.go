package main

import (
	"strings"
	"testing"
	"time"
)

func TestParsePlanArtifactRetentionOptions(t *testing.T) {
	options, err := parsePlanArtifactRetentionOptions([]string{
		"--artifact-dir", "artifacts",
		"--older-than", "168h",
		"--keep-last", "5",
		"--retention-class", "diagnostic",
		"--retention-class", "intermediate",
		"--job-id", "job-1",
		"--output", "plan.json",
	})
	if err != nil {
		t.Fatalf("parsePlanArtifactRetentionOptions returned error: %v", err)
	}
	if options.ArtifactDir != "artifacts" || options.OutputPath != "plan.json" {
		t.Fatalf("unexpected paths: %#v", options)
	}
	if options.OlderThan != 168*time.Hour || options.KeepLast != 5 {
		t.Fatalf("unexpected filters: %#v", options)
	}
	if strings.Join(options.RetentionClasses, ",") != "diagnostic,intermediate" {
		t.Fatalf("unexpected retention classes: %#v", options.RetentionClasses)
	}
	if len(options.JobIDs) != 1 || options.JobIDs[0] != "job-1" {
		t.Fatalf("unexpected job ids: %#v", options.JobIDs)
	}
}

func TestParsePlanArtifactRetentionOptionsRejectsMissingArtifactDir(t *testing.T) {
	_, err := parsePlanArtifactRetentionOptions([]string{"--older-than", "168h"})
	if err == nil || !strings.Contains(err.Error(), "artifact-dir") {
		t.Fatalf("expected artifact-dir error, got %v", err)
	}
}

func TestParseCleanupArtifactsOptionsRequiresPlanAndConfirmation(t *testing.T) {
	_, err := parseCleanupArtifactsOptions([]string{"--artifact-dir", "artifacts", "--confirm-delete-artifacts"})
	if err == nil || !strings.Contains(err.Error(), "plan") {
		t.Fatalf("expected plan error, got %v", err)
	}
	_, err = parseCleanupArtifactsOptions([]string{"--artifact-dir", "artifacts", "--plan", "plan.json"})
	if err == nil || !strings.Contains(err.Error(), "confirm-delete-artifacts") {
		t.Fatalf("expected confirmation error, got %v", err)
	}
	options, err := parseCleanupArtifactsOptions([]string{
		"--artifact-dir", "artifacts",
		"--plan", "plan.json",
		"--output", "result.json",
		"--confirm-delete-artifacts",
	})
	if err != nil {
		t.Fatalf("parseCleanupArtifactsOptions returned error: %v", err)
	}
	if options.ArtifactDir != "artifacts" || options.PlanPath != "plan.json" || options.OutputPath != "result.json" || !options.Confirm {
		t.Fatalf("unexpected options: %#v", options)
	}
}
