package reporting

import (
	"strings"
	"testing"

	"github.com/h3xwave/vdb-guardian/internal/engine"
	"github.com/h3xwave/vdb-guardian/internal/jobs"
	"github.com/h3xwave/vdb-guardian/internal/migration"
)

func TestRenderMigrateAndVerifyHTMLIncludesEscapedSummaryExplanationsAndSafeArtifactLinks(t *testing.T) {
	htmlReport, err := RenderMigrateAndVerifyHTML(MigrateAndVerifyHTMLReport{
		MigrateAndVerifyDiagnosticReport: MigrateAndVerifyDiagnosticReport{
			MigrateAndVerifyReport: MigrateAndVerifyReport{
				JobID:                    `mv-<script>alert(1)</script>`,
				State:                    jobs.StateFailed,
				SourceFingerprintPath:    "/tmp/run/source.json",
				TargetFingerprintPath:    "/tmp/run/target.json",
				ResultPath:               "/tmp/run/result.json",
				ResetTarget:              true,
				StrictCount:              true,
				FullRecordCompareEnabled: true,
				SourceFullRecordPath:     "/tmp/run/source-full-records.json",
				TargetFullRecordPath:     "/tmp/run/target-full-records.json",
				FullRecordComparePath:    "/tmp/run/full-record-compare.json",
				CheckpointPath:           "/tmp/run/checkpoint.json",
				ResumeFromPath:           "/tmp/run/checkpoint.json",
				Migration: migration.VectorMigrationResult{
					SourceCollection:   `items<script>`,
					TargetTable:        `target<table>`,
					Dimension:          8,
					RecordsRead:        100,
					RecordsWritten:     99,
					WriteModeRequested: "auto",
					WriteModeUsed:      "mixed",
					CopyBatches:        2,
					BatchUpsertBatches: 1,
					CopyFallbacks:      1,
				},
				Output: engine.CompareOutput{
					ConsistencyScore: 0.998,
					Metrics: engine.MetricSummary{
						FingerprintDistance:       0.002,
						StableNeighborDistance:    0.1,
						BoundaryCandidateDistance: 0.2,
						BoundaryFlipRate:          0.3,
						MatchedQueryCount:         10,
						MissingSourceQueryCount:   1,
						MissingTargetQueryCount:   2,
					},
				},
			},
			MinConsistencyScore:    0.999,
			MaxFingerprintDistance: 0.001,
		},
		ArtifactLinks: []MigrateAndVerifyHTMLArtifactLink{{
			Label: "HTML report",
			Path:  "jobs/mv-report/reports/report.html",
		}, {
			Label: "Absolute report",
			Path:  "/tmp/run/report.html",
		}, {
			Label: "Remote report",
			Path:  "https://example.invalid/report.html",
		}, {
			Label: "JavaScript report",
			Path:  "javascript:alert(1)",
		}, {
			Label: "Data report",
			Path:  "data:text/html,hi",
		}, {
			Label: "VBScript report",
			Path:  "vbscript:msgbox(1)",
		}, {
			Label: "Protocol-relative report",
			Path:  "//host/path",
		}, {
			Label: "File report",
			Path:  "file:///tmp/report.html",
		}, {
			Label: "Traversal report",
			Path:  "../report.html",
		}, {
			Label: "Backslash traversal report",
			Path:  `..\\report.html`,
		}, {
			Label: "Leading tilde report",
			Path:  "~",
		}, {
			Label: "Home-relative report",
			Path:  "~/report.html",
		}, {
			Label: "Tilde segment report",
			Path:  "jobs/~user/report.html",
		}},
	})
	if err != nil {
		t.Fatalf("RenderMigrateAndVerifyHTML returned error: %v", err)
	}

	for _, want := range []string{
		"vdb-guardian migrate-and-verify report",
		"mv-&lt;script&gt;alert(1)&lt;/script&gt;",
		"items&lt;script&gt;",
		"target&lt;table&gt;",
		"Quality gates failed",
		"Missing source queries: 1",
		"Missing target queries: 2",
		"Boundary flip rate is 0.300000",
		"Stable neighbor distance is 0.100000",
		"This run used reset-target",
		"This run resumed from a checkpoint artifact",
		"Full-record equality artifacts were generated",
		`href="jobs/mv-report/reports/report.html"`,
		"HTML report",
		"Trend and history summaries are future work",
	} {
		if !strings.Contains(htmlReport, want) {
			t.Fatalf("expected HTML report to contain %q, got:\n%s", want, htmlReport)
		}
	}
	for _, unwanted := range []string{
		"<script>alert(1)</script>",
		"/tmp/",
		"/home/",
		"/var/",
		"file://",
		`href="/tmp/run/report.html"`,
		`href="https://example.invalid/report.html"`,
		`href="javascript:alert(1)"`,
		`href="data:text/html,hi"`,
		`href="vbscript:msgbox(1)"`,
		`href="//host/path"`,
		`href="file:///tmp/report.html"`,
		`href="../report.html"`,
		`href="..\\report.html"`,
		`href="~"`,
		`href="~/report.html"`,
		`href="jobs/~user/report.html"`,
		"postgres://",
		"postgresql://",
	} {
		if strings.Contains(htmlReport, unwanted) {
			t.Fatalf("expected HTML report to omit unsafe content %q, got:\n%s", unwanted, htmlReport)
		}
	}
}

func TestRenderMigrateAndVerifyHTMLRejectsMissingArtifacts(t *testing.T) {
	_, err := RenderMigrateAndVerifyHTML(MigrateAndVerifyHTMLReport{
		MigrateAndVerifyDiagnosticReport: MigrateAndVerifyDiagnosticReport{
			MigrateAndVerifyReport: MigrateAndVerifyReport{JobID: "mv-smoke"},
		},
	})
	if err == nil || !strings.Contains(err.Error(), "artifact paths") {
		t.Fatalf("expected artifact path validation error, got %v", err)
	}
}
