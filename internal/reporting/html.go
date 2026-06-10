package reporting

import (
	"bytes"
	"html/template"
	"path"
	"strings"
)

// MigrateAndVerifyHTMLReport contains migrate-and-verify report inputs plus
// optional report-safe artifact links for rendering static productized HTML.
type MigrateAndVerifyHTMLReport struct {
	MigrateAndVerifyDiagnosticReport
	ArtifactLinks []MigrateAndVerifyHTMLArtifactLink
}

// MigrateAndVerifyHTMLArtifactLink describes a report-safe artifact reference.
// Path must be a relative logical path to be rendered as a clickable HTML link.
type MigrateAndVerifyHTMLArtifactLink struct {
	Label string
	Path  string
}

type migrateAndVerifyHTMLView struct {
	Report             MigrateAndVerifyDiagnosticReport
	QualityGatesPassed bool
	ArtifactLinks      []migrateAndVerifyHTMLArtifactLink
	SourceFingerprint  string
	TargetFingerprint  string
	ResultPath         string
	CheckpointPath     string
	ResumeFromPath     string
}

type migrateAndVerifyHTMLArtifactLink struct {
	Label string
	Path  string
	Href  string
}

// RenderMigrateAndVerifyHTML renders a static, self-contained HTML report for a
// completed migrate-and-verify run. It preserves Markdown and diagnostic JSON as
// separate outputs while adding escaped human-review sections and safe relative
// artifact links when callers provide them.
func RenderMigrateAndVerifyHTML(report MigrateAndVerifyHTMLReport) (string, error) {
	if _, err := RenderMigrateAndVerifyDiagnosticJSON(report.MigrateAndVerifyDiagnosticReport); err != nil {
		return "", err
	}
	view := migrateAndVerifyHTMLView{
		Report:             report.MigrateAndVerifyDiagnosticReport,
		QualityGatesPassed: qualityGatesPassed(report.MigrateAndVerifyDiagnosticReport),
		ArtifactLinks:      safeHTMLArtifactLinks(report.ArtifactLinks),
		SourceFingerprint:  safeHTMLArtifactText(report.SourceFingerprintPath),
		TargetFingerprint:  safeHTMLArtifactText(report.TargetFingerprintPath),
		ResultPath:         safeHTMLArtifactText(report.ResultPath),
		CheckpointPath:     safeHTMLArtifactText(report.CheckpointPath),
		ResumeFromPath:     safeHTMLArtifactText(report.ResumeFromPath),
	}
	var buffer bytes.Buffer
	if err := migrateAndVerifyHTMLTemplate.Execute(&buffer, view); err != nil {
		return "", err
	}
	return buffer.String(), nil
}

func qualityGatesPassed(report MigrateAndVerifyDiagnosticReport) bool {
	metrics := report.Output.Metrics
	return report.Output.ConsistencyScore >= report.MinConsistencyScore && metrics.FingerprintDistance <= report.MaxFingerprintDistance
}

func safeHTMLArtifactLinks(links []MigrateAndVerifyHTMLArtifactLink) []migrateAndVerifyHTMLArtifactLink {
	safeLinks := make([]migrateAndVerifyHTMLArtifactLink, 0, len(links))
	for _, link := range links {
		href := safeRelativeHTMLHref(link.Path)
		if href == "" {
			continue
		}
		safeLinks = append(safeLinks, migrateAndVerifyHTMLArtifactLink{Label: link.Label, Path: href, Href: href})
	}
	return safeLinks
}

func safeRelativeHTMLHref(value string) string {
	if value == "" || strings.HasPrefix(value, "/") || strings.HasPrefix(value, `\`) || strings.Contains(value, "\x00") || strings.Contains(value, ":") || strings.Contains(value, `\`) {
		return ""
	}
	cleaned := path.Clean(value)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") || strings.HasPrefix(cleaned, "//") {
		return ""
	}
	parts := strings.Split(cleaned, "/")
	for _, part := range parts {
		if strings.HasPrefix(part, "~") {
			return ""
		}
	}
	return cleaned
}

func safeHTMLArtifactText(value string) string {
	if value == "" {
		return ""
	}
	if safePath := safeRelativeHTMLHref(value); safePath != "" {
		return safePath
	}
	return "[redacted host path]"
}

var migrateAndVerifyHTMLTemplate = template.Must(template.New("migrate-and-verify-html").Parse(`<!doctype html>
<html lang="en">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <title>vdb-guardian migrate-and-verify report</title>
  <style>
    body { color: #172033; font-family: system-ui, -apple-system, BlinkMacSystemFont, "Segoe UI", sans-serif; line-height: 1.5; margin: 2rem auto; max-width: 960px; padding: 0 1rem; }
    h1, h2 { color: #0f172a; }
    .status { border-radius: 0.5rem; margin: 1rem 0; padding: 0.75rem 1rem; }
    .passed { background: #ecfdf5; border: 1px solid #10b981; }
    .failed { background: #fef2f2; border: 1px solid #ef4444; }
    table { border-collapse: collapse; width: 100%; }
    th, td { border: 1px solid #cbd5e1; padding: 0.5rem; text-align: left; }
    th { background: #f8fafc; }
    code { background: #f1f5f9; border-radius: 0.25rem; padding: 0.1rem 0.25rem; }
    ul { padding-left: 1.25rem; }
  </style>
</head>
<body>
  <h1>vdb-guardian migrate-and-verify report</h1>
  {{if .QualityGatesPassed}}<div class="status passed">Quality gates passed</div>{{else}}<div class="status failed">Quality gates failed</div>{{end}}

  <h2>Summary</h2>
  <ul>
    <li>Job ID: <code>{{.Report.JobID}}</code></li>
    <li>State: <code>{{.Report.State.String}}</code></li>
    <li>Source collection: <code>{{.Report.Migration.SourceCollection}}</code></li>
    <li>Target table: <code>{{.Report.Migration.TargetTable}}</code></li>
    <li>Dimension: <code>{{.Report.Migration.Dimension}}</code></li>
    <li>Records read: <code>{{.Report.Migration.RecordsRead}}</code></li>
    <li>Records written: <code>{{.Report.Migration.RecordsWritten}}</code></li>
  </ul>

  <h2>Migration metrics</h2>
  <ul>
    <li>Dimension: <code>{{.Report.Migration.Dimension}}</code></li>
    <li>Records read: <code>{{.Report.Migration.RecordsRead}}</code></li>
    <li>Records written: <code>{{.Report.Migration.RecordsWritten}}</code></li>
  </ul>

  <h2>Write-mode metrics</h2>
  <ul>
    <li>Requested: <code>{{.Report.Migration.WriteModeRequested}}</code></li>
    <li>Used: <code>{{.Report.Migration.WriteModeUsed}}</code></li>
    <li>COPY batches: <code>{{.Report.Migration.CopyBatches}}</code></li>
    <li>Batch upsert batches: <code>{{.Report.Migration.BatchUpsertBatches}}</code></li>
    <li>COPY fallbacks: <code>{{.Report.Migration.CopyFallbacks}}</code></li>
  </ul>

  <h2>Verification metrics</h2>
  <table>
    <tr><th>Metric</th><th>Value</th></tr>
    <tr><td>Consistency score</td><td>{{printf "%.6f" .Report.Output.ConsistencyScore}}</td></tr>
    <tr><td>Fingerprint distance</td><td>{{printf "%.6f" .Report.Output.Metrics.FingerprintDistance}}</td></tr>
    <tr><td>Stable neighbor distance</td><td>{{printf "%.6f" .Report.Output.Metrics.StableNeighborDistance}}</td></tr>
    <tr><td>Boundary candidate distance</td><td>{{printf "%.6f" .Report.Output.Metrics.BoundaryCandidateDistance}}</td></tr>
    <tr><td>Boundary flip rate</td><td>{{printf "%.6f" .Report.Output.Metrics.BoundaryFlipRate}}</td></tr>
    <tr><td>Matched queries</td><td>{{.Report.Output.Metrics.MatchedQueryCount}}</td></tr>
    <tr><td>Missing source queries</td><td>{{.Report.Output.Metrics.MissingSourceQueryCount}}</td></tr>
    <tr><td>Missing target queries</td><td>{{.Report.Output.Metrics.MissingTargetQueryCount}}</td></tr>
  </table>

  <h2>Explainable differences</h2>
  <ul>
    <li>Missing source queries: {{.Report.Output.Metrics.MissingSourceQueryCount}}. Non-zero values mean target-only query coverage needs review.</li>
    <li>Missing target queries: {{.Report.Output.Metrics.MissingTargetQueryCount}}. Non-zero values mean source queries did not produce target fingerprints.</li>
    <li>Boundary flip rate is {{printf "%.6f" .Report.Output.Metrics.BoundaryFlipRate}}, indicating how often candidates around the topK cutoff changed.</li>
    <li>Stable neighbor distance is {{printf "%.6f" .Report.Output.Metrics.StableNeighborDistance}}, summarizing leading-neighbor drift without exposing raw vectors or row payloads.</li>
    <li>Fingerprint distance is {{printf "%.6f" .Report.Output.Metrics.FingerprintDistance}} with max threshold {{printf "%.6f" .Report.MaxFingerprintDistance}}.</li>
  </ul>

  <h2>Artifact references</h2>
  <ul>
    {{if .SourceFingerprint}}<li>Source fingerprint: <code>{{.SourceFingerprint}}</code></li>{{end}}
    {{if .TargetFingerprint}}<li>Target fingerprint: <code>{{.TargetFingerprint}}</code></li>{{end}}
    {{if .ResultPath}}<li>Result JSON: <code>{{.ResultPath}}</code></li>{{end}}
    {{range .ArtifactLinks}}<li>{{.Label}}: <a href="{{.Href}}"><code>{{.Path}}</code></a></li>{{end}}
  </ul>

  {{if .Report.FullRecordCompareEnabled}}
  <h2>Full-record equality</h2>
  <p>Full-record equality artifacts were generated for source, target, and compare output. Review sanitized paths in the diagnostic JSON before exposing downloads.</p>
  {{end}}

  {{if or .CheckpointPath .ResumeFromPath}}
  <h2>Checkpoint / resume</h2>
  <ul>
    {{if .CheckpointPath}}<li>Checkpoint path: <code>{{.CheckpointPath}}</code></li>{{end}}
    {{if .ResumeFromPath}}<li>This run resumed from a checkpoint artifact: <code>{{.ResumeFromPath}}</code></li>{{end}}
  </ul>
  {{end}}

  <h2>Safety notes</h2>
  <ul>
    {{if .Report.ResetTarget}}<li>This run used reset-target; only use this mode for disposable smoke runs or explicitly approved destructive cleanup.</li>{{else}}<li>This run did not use reset-target; stale target rows may require separate cleanup review.</li>{{end}}
    <li>Generated reports must not include credentials, connection URLs, raw vectors, or row payloads.</li>
    <li>Trend and history summaries are future work until a durable job index exists.</li>
  </ul>
</body>
</html>
`))
