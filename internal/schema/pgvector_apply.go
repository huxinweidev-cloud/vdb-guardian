package schema

import (
	"context"
	"errors"
	"fmt"

	"github.com/h3xwave/vdb-guardian/internal/inspection"
)

const (
	// PGVectorSchemaApplyReportVersion identifies the stable JSON schema for
	// pgvector schema apply reports emitted by the apply planning stage.
	PGVectorSchemaApplyReportVersion = "v1"
	// PGVectorSchemaApplyModeDryRun records the non-mutating mode where SQL is
	// reported but not executed against PostgreSQL.
	PGVectorSchemaApplyModeDryRun = "dry_run"
	// PGVectorSchemaApplyModeExecute records the mutating mode where schema DDL is
	// executed through the supplied executor.
	PGVectorSchemaApplyModeExecute = "execute"
	// PGVectorSchemaApplyStatusPlanned marks a dry-run report that did not mutate
	// PostgreSQL but successfully planned all statements.
	PGVectorSchemaApplyStatusPlanned = "planned"
	// PGVectorSchemaApplyStatusApplied marks an execute report where all selected
	// tables and indexes were applied successfully.
	PGVectorSchemaApplyStatusApplied = "applied"
	// PGVectorSchemaApplyStatusBlocked marks a report blocked before SQL execution
	// because the schema plan required explicit operator acknowledgement.
	PGVectorSchemaApplyStatusBlocked = "blocked"
	// PGVectorSchemaApplyStatusFailed marks a report where SQL execution failed
	// after applying zero or more earlier statements.
	PGVectorSchemaApplyStatusFailed = "failed"
)

// PGVectorSchemaExecutor executes PostgreSQL DDL for a validated pgvector schema
// plan. Implementations may wrap pgx connections, while tests use fakes so the
// apply logic can be verified without a running database.
type PGVectorSchemaExecutor interface {
	Exec(ctx context.Context, sql string) error
}

// PGVectorSchemaApplyOptions controls how a pgvector schema plan is applied or
// dry-run. Execute mode mutates PostgreSQL through the supplied executor; dry-run
// mode only returns the statements that would be executed.
type PGVectorSchemaApplyOptions struct {
	JobID            string
	Mode             string
	SchemaPlanPath   string
	SkipIndexes      bool
	AllowUnsupported bool
}

// PGVectorSchemaApplyReport is the machine-readable result of applying or
// planning application of a pgvector schema plan. It intentionally omits database
// credentials so it is safe to persist as a diagnostic artifact.
type PGVectorSchemaApplyReport struct {
	SchemaVersion string                     `json:"schema_version"`
	JobID         string                     `json:"job_id"`
	Mode          string                     `json:"mode"`
	Status        string                     `json:"status"`
	SchemaPlan    string                     `json:"schema_plan,omitempty"`
	Target        PGVectorPlanTarget         `json:"target"`
	Tables        []PGVectorSchemaApplyTable `json:"tables"`
	Warnings      []string                   `json:"warnings,omitempty"`
	Errors        []string                   `json:"errors,omitempty"`
	Summary       PGVectorSchemaApplySummary `json:"summary"`
}

// PGVectorSchemaApplySummary records aggregate counts for an apply report so
// automation can decide whether the run was a dry-run, complete apply, blocked
// apply, or partial failure without parsing table-level details.
type PGVectorSchemaApplySummary struct {
	TableCount              int `json:"table_count"`
	TableAppliedCount       int `json:"table_applied_count"`
	IndexCount              int `json:"index_count"`
	IndexAppliedCount       int `json:"index_applied_count"`
	WarningCount            int `json:"warning_count"`
	UnsupportedFeatureCount int `json:"unsupported_feature_count"`
}

// PGVectorSchemaApplyTable records table-level SQL and execution outcome for a
// pgvector schema apply run.
type PGVectorSchemaApplyTable struct {
	SourceCollection string `json:"source_collection"`
	TargetTable      string `json:"target_table"`
	CreateTableSQL   string `json:"create_table_sql"`
	Applied          bool   `json:"applied"`
	// Blocked reports that integrity verification refused to execute this
	// table because its create_table_sql diverged from the SQL re-rendered
	// from the structured plan fields, or because a structured field failed
	// whitelist validation.
	Blocked bool                       `json:"blocked,omitempty"`
	Error   string                     `json:"error,omitempty"`
	Indexes []PGVectorSchemaApplyIndex `json:"indexes,omitempty"`
}

// PGVectorSchemaApplyIndex records index-level SQL and execution outcome for a
// pgvector schema apply run.
type PGVectorSchemaApplyIndex struct {
	SourceField    string `json:"source_field"`
	TargetIndex    string `json:"target_index"`
	CreateIndexSQL string `json:"create_index_sql"`
	Applied        bool   `json:"applied"`
	Skipped        bool   `json:"skipped,omitempty"`
	// Blocked reports that integrity verification refused to execute this
	// index because its create_index_sql diverged from the SQL re-rendered
	// from the structured plan fields, or because its index type or operator
	// class failed whitelist validation.
	Blocked bool   `json:"blocked,omitempty"`
	Error   string `json:"error,omitempty"`
}

// ApplyPGVectorSchemaPlan applies or dry-runs a previously generated pgvector
// schema plan. Before any SQL is reported or executed (in both dry-run and
// execute mode) it verifies plan integrity: structured column types, index
// types, and operator classes must pass the planner whitelists, and the
// artifact-supplied create_table_sql/create_index_sql strings must match the
// SQL re-rendered from the structured fields byte for byte. Plans that fail
// verification are reported as blocked. It returns a diagnostic report even
// when execution is blocked or a statement fails so callers can write
// artifacts before surfacing the error.
func ApplyPGVectorSchemaPlan(ctx context.Context, plan PGVectorSchemaPlan, executor PGVectorSchemaExecutor, options PGVectorSchemaApplyOptions) (PGVectorSchemaApplyReport, error) {
	mode := options.Mode
	if mode == "" {
		mode = PGVectorSchemaApplyModeDryRun
	}
	report := newPGVectorSchemaApplyReport(plan, options, mode)
	if validationErr := validatePGVectorSchemaApplyInputs(plan, executor, options, mode, &report); validationErr != nil {
		return report, validationErr
	}
	if verifyErr := verifyPGVectorSchemaPlanSQLIntegrity(plan, &report); verifyErr != nil {
		return report, verifyErr
	}
	if mode == PGVectorSchemaApplyModeDryRun {
		report.Status = PGVectorSchemaApplyStatusPlanned
		return report, nil
	}
	for tableIndex := range report.Tables {
		tableReport := &report.Tables[tableIndex]
		if tableReport.CreateTableSQL == "" {
			report.Status = PGVectorSchemaApplyStatusFailed
			err := fmt.Errorf("table %q is missing create_table_sql", tableReport.TargetTable)
			tableReport.Error = err.Error()
			report.Errors = append(report.Errors, err.Error())
			return report, err
		}
		if err := executor.Exec(ctx, tableReport.CreateTableSQL); err != nil {
			report.Status = PGVectorSchemaApplyStatusFailed
			tableReport.Error = err.Error()
			report.Errors = append(report.Errors, err.Error())
			return report, err
		}
		tableReport.Applied = true
		report.Summary.TableAppliedCount++
		for indexIndex := range tableReport.Indexes {
			indexReport := &tableReport.Indexes[indexIndex]
			if options.SkipIndexes {
				indexReport.Skipped = true
				continue
			}
			if indexReport.CreateIndexSQL == "" {
				report.Status = PGVectorSchemaApplyStatusFailed
				err := fmt.Errorf("index %q is missing create_index_sql", indexReport.TargetIndex)
				indexReport.Error = err.Error()
				report.Errors = append(report.Errors, err.Error())
				return report, err
			}
			if err := executor.Exec(ctx, indexReport.CreateIndexSQL); err != nil {
				report.Status = PGVectorSchemaApplyStatusFailed
				indexReport.Error = err.Error()
				report.Errors = append(report.Errors, err.Error())
				return report, err
			}
			indexReport.Applied = true
			report.Summary.IndexAppliedCount++
		}
	}
	report.Status = PGVectorSchemaApplyStatusApplied
	return report, nil
}

func validatePGVectorSchemaApplyInputs(plan PGVectorSchemaPlan, executor PGVectorSchemaExecutor, options PGVectorSchemaApplyOptions, mode string, report *PGVectorSchemaApplyReport) error {
	if plan.SchemaVersion != PGVectorSchemaPlanVersion {
		return blockedPGVectorSchemaApplyError(report, fmt.Errorf("unsupported pgvector schema plan version %q", plan.SchemaVersion))
	}
	if mode != PGVectorSchemaApplyModeDryRun && mode != PGVectorSchemaApplyModeExecute {
		return blockedPGVectorSchemaApplyError(report, fmt.Errorf("unsupported pgvector schema apply mode %q", mode))
	}
	if mode == PGVectorSchemaApplyModeExecute && executor == nil {
		return blockedPGVectorSchemaApplyError(report, errors.New("execute mode requires a pgvector schema executor"))
	}
	if mode == PGVectorSchemaApplyModeExecute && report.Summary.UnsupportedFeatureCount > 0 && !options.AllowUnsupported {
		return blockedPGVectorSchemaApplyError(report, fmt.Errorf("pgvector schema plan contains %d unsupported features; pass allow-unsupported to execute anyway", report.Summary.UnsupportedFeatureCount))
	}
	return nil
}

func blockedPGVectorSchemaApplyError(report *PGVectorSchemaApplyReport, err error) error {
	report.Status = PGVectorSchemaApplyStatusBlocked
	report.Errors = append(report.Errors, err.Error())
	return err
}

// verifyPGVectorSchemaPlanSQLIntegrity guards the artifact-to-database execution
// chain of a pgvector schema plan loaded from disk. For every table and every
// index that carries executable SQL it re-validates the structured fields
// against the planner whitelists (column types, index types, operator classes,
// and SanitizePGIdentifier fixed-point checks for every schema, table, column,
// and index identifier) and re-renders the DDL with
// RenderCreateTableSQL/RenderCreateIndexSQL, requiring a byte-for-byte match
// with the artifact-supplied create_table_sql/create_index_sql. Any divergence
// marks the affected table or index as blocked in the report, sets the report
// status to blocked, and returns an error describing the suspected tampering.
// It runs for dry-run and execute mode alike so tampered artifacts are caught
// before any statement is reported as plannable or executed.
func verifyPGVectorSchemaPlanSQLIntegrity(plan PGVectorSchemaPlan, report *PGVectorSchemaApplyReport) error {
	var integrityErrors []error
	for tableIndex, table := range plan.Tables {
		tableReport := &report.Tables[tableIndex]
		if err := verifyPGVectorTablePlanSQL(table); err != nil {
			tableReport.Blocked = true
			tableReport.Error = err.Error()
			integrityErrors = append(integrityErrors, err)
		}
		for indexIndex, index := range table.Indexes {
			if index.CreateIndexSQL == "" {
				// Index entries without SQL are warning-only recommendations;
				// they are never executed, so there is nothing to verify.
				continue
			}
			if err := verifyPGVectorIndexPlanSQL(index); err != nil {
				indexReport := &tableReport.Indexes[indexIndex]
				indexReport.Blocked = true
				indexReport.Error = err.Error()
				integrityErrors = append(integrityErrors, err)
			}
		}
	}
	if len(integrityErrors) == 0 {
		return nil
	}
	report.Status = PGVectorSchemaApplyStatusBlocked
	for _, err := range integrityErrors {
		report.Errors = append(report.Errors, err.Error())
	}
	return fmt.Errorf("pgvector schema plan failed SQL integrity verification: %w", errors.Join(integrityErrors...))
}

// verifyPGVectorPlanIdentifier requires an artifact-supplied identifier to be
// a fixed point of SanitizePGIdentifier, which is the only identifier shape
// the planner can legitimately emit. Re-rendering DDL from structured fields
// cannot catch identifier tampering on its own, because a tamperer who edits
// an identifier field can recompute the matching SQL string; the fixed-point
// check closes that channel by rejecting any identifier the planner could not
// have produced before it is interpolated into DDL.
func verifyPGVectorPlanIdentifier(field string, value string) error {
	sanitized, err := SanitizePGIdentifier(value)
	if err != nil || sanitized != value {
		return fmt.Errorf("%s %q is not a sanitized PostgreSQL identifier; the schema plan artifact may have been tampered with", field, value)
	}
	return nil
}

// verifyPGVectorTablePlanSQL validates one table plan's structured fields and
// requires the artifact-supplied create_table_sql to match the re-rendered DDL
// byte for byte. Column target types must pass the type whitelist, and the
// target schema, target table, and every target column must be sanitized
// PostgreSQL identifiers so tampered identifier fields cannot smuggle SQL into
// the rendered DDL even when create_table_sql was recomputed to match. It
// returns an error naming the table and the suspected tampering when the
// artifact diverges from its structured fields.
func verifyPGVectorTablePlanSQL(table PGVectorTablePlan) error {
	if err := verifyPGVectorPlanIdentifier("target schema", table.TargetSchema); err != nil {
		return fmt.Errorf("table %q: %w", table.TargetTable, err)
	}
	if err := verifyPGVectorPlanIdentifier("target table", table.TargetTable); err != nil {
		return fmt.Errorf("table %q: %w", table.TargetTable, err)
	}
	for _, column := range table.Columns {
		if err := validatePGTargetType(column.TargetType); err != nil {
			return fmt.Errorf("table %q column %q: %w", table.TargetTable, column.TargetColumn, err)
		}
		if err := verifyPGVectorPlanIdentifier("target column", column.TargetColumn); err != nil {
			return fmt.Errorf("table %q column %q: %w", table.TargetTable, column.SourceField, err)
		}
	}
	rendered, err := RenderCreateTableSQL(table)
	if err != nil {
		return fmt.Errorf("table %q: re-render create_table_sql from structured plan fields: %w; the schema plan artifact may have been tampered with", table.TargetTable, err)
	}
	if rendered != table.CreateTableSQL {
		return fmt.Errorf("table %q: create_table_sql does not match the SQL re-rendered from the structured plan fields; the schema plan artifact may have been tampered with", table.TargetTable)
	}
	return nil
}

// verifyPGVectorIndexPlanSQL validates one index plan's structured fields and
// requires the artifact-supplied create_index_sql to match the re-rendered DDL
// byte for byte. The index type and operator class must pass the pgvector
// whitelists, and the target index, schema, table, and column must be
// sanitized PostgreSQL identifiers so tampered identifier fields cannot
// smuggle SQL into the rendered DDL even when create_index_sql was recomputed
// to match. It returns an error naming the index and the suspected tampering
// when the artifact diverges from its structured fields.
func verifyPGVectorIndexPlanSQL(index PGVectorIndexPlan) error {
	if err := validatePGVectorIndexType(index.TargetIndexType); err != nil {
		return fmt.Errorf("index %q: %w", index.TargetIndex, err)
	}
	if err := validatePGVectorIndexOps(index.TargetOps); err != nil {
		return fmt.Errorf("index %q: %w", index.TargetIndex, err)
	}
	if err := verifyPGVectorPlanIdentifier("target index", index.TargetIndex); err != nil {
		return fmt.Errorf("index %q: %w", index.TargetIndex, err)
	}
	if err := verifyPGVectorPlanIdentifier("target schema", index.TargetSchema); err != nil {
		return fmt.Errorf("index %q: %w", index.TargetIndex, err)
	}
	if err := verifyPGVectorPlanIdentifier("target table", index.TargetTable); err != nil {
		return fmt.Errorf("index %q: %w", index.TargetIndex, err)
	}
	if err := verifyPGVectorPlanIdentifier("target column", index.TargetColumn); err != nil {
		return fmt.Errorf("index %q: %w", index.TargetIndex, err)
	}
	rendered, err := RenderCreateIndexSQL(index)
	if err != nil {
		return fmt.Errorf("index %q: re-render create_index_sql from structured plan fields: %w; the schema plan artifact may have been tampered with", index.TargetIndex, err)
	}
	if rendered != index.CreateIndexSQL {
		return fmt.Errorf("index %q: create_index_sql does not match the SQL re-rendered from the structured plan fields; the schema plan artifact may have been tampered with", index.TargetIndex)
	}
	return nil
}

func collectPGVectorSchemaPlanWarnings(plan PGVectorSchemaPlan) []string {
	warnings := make([]string, 0, plan.Summary.WarningCount)
	for _, table := range plan.Tables {
		warnings = append(warnings, table.Warnings...)
		for _, column := range table.Columns {
			if column.Warning != "" {
				warnings = append(warnings, column.Warning)
			}
		}
		for _, index := range table.Indexes {
			if index.Warning != "" {
				warnings = append(warnings, index.Warning)
			}
		}
	}
	return warnings
}

func countUnsupportedPGVectorSchemaFeatures(plan PGVectorSchemaPlan) int {
	count := 0
	for _, table := range plan.Tables {
		for _, column := range table.Columns {
			if column.SupportLevel == inspection.SupportLevelUnsupported {
				count++
			}
		}
		for _, index := range table.Indexes {
			if index.SupportLevel == inspection.SupportLevelUnsupported {
				count++
			}
		}
	}
	return count
}

func newPGVectorSchemaApplyReport(plan PGVectorSchemaPlan, options PGVectorSchemaApplyOptions, mode string) PGVectorSchemaApplyReport {
	warnings := collectPGVectorSchemaPlanWarnings(plan)
	unsupportedFeatureCount := countUnsupportedPGVectorSchemaFeatures(plan)
	report := PGVectorSchemaApplyReport{
		SchemaVersion: PGVectorSchemaApplyReportVersion,
		JobID:         options.JobID,
		Mode:          mode,
		SchemaPlan:    options.SchemaPlanPath,
		Target:        plan.Target,
		Warnings:      warnings,
		Summary: PGVectorSchemaApplySummary{
			TableCount:              len(plan.Tables),
			WarningCount:            len(warnings),
			UnsupportedFeatureCount: unsupportedFeatureCount,
		},
	}
	for _, table := range plan.Tables {
		tableReport := PGVectorSchemaApplyTable{
			SourceCollection: table.SourceCollection,
			TargetTable:      table.TargetTable,
			CreateTableSQL:   table.CreateTableSQL,
		}
		for _, index := range table.Indexes {
			tableReport.Indexes = append(tableReport.Indexes, PGVectorSchemaApplyIndex{
				SourceField:    index.SourceField,
				TargetIndex:    index.TargetIndex,
				CreateIndexSQL: index.CreateIndexSQL,
			})
			report.Summary.IndexCount++
		}
		report.Tables = append(report.Tables, tableReport)
	}
	return report
}
