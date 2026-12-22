// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package api

// The migration assessment (issue 115, ADR 0087): one read-only report for a set of proposed distribution keys and planned statements.

// AssessmentReportVersion is the version of the shape and the vocabulary of DistributionAssessment. A change that is not additive raises it.
const AssessmentReportVersion = 1

// AssessedTableProposal is one table of the migration with the distribution proposed for it.
type AssessedTableProposal struct {
	Schema             string    `json:"schema"`
	Table              string    `json:"table"`
	Method             string    `json:"method,omitempty"` // hash (default) or reference
	DistributionColumn string    `json:"distributionColumn,omitempty"`
	ColocateWith       *TableRef `json:"colocateWith,omitempty"`
	BucketCount        *int      `json:"bucketCount,omitempty"`
}

// AssessedStatementInput is one planned statement.
type AssessedStatementInput struct {
	ID  string `json:"id,omitempty"`
	SQL string `json:"sql"`
}

// DistributionAssessmentRequest is the body of assessDistribution.
type DistributionAssessmentRequest struct {
	Tables        []AssessedTableProposal  `json:"tables"`
	Statements    []AssessedStatementInput `json:"statements,omitempty"`
	DefaultSchema string                   `json:"defaultSchema,omitempty"`
}

// Finding is one line of the report of a table: a blocker, a warning or a note.
type Finding struct {
	Severity string   `json:"severity"`
	Code     string   `json:"code"`
	Object   string   `json:"object"`
	Message  string   `json:"message"`
	NextStep string   `json:"nextStep"`
	Protects []string `json:"protects"`
}

// FindingGroup is the findings about one object (an index, a constraint, a trigger, the table itself) of one table.
type FindingGroup struct {
	Object     string    `json:"object"`
	ObjectKind string    `json:"objectKind"`
	Findings   []Finding `json:"findings"`
}

// Alternative is a way to clear a blocker, with what it gives up.
type Alternative struct {
	Kind                string   `json:"kind"`
	Description         string   `json:"description"`
	Resolves            []string `json:"resolves"`
	PreservesGuarantees bool     `json:"preservesGuarantees"`
	Weakens             []string `json:"weakens"`
	NeedsReview         bool     `json:"needsReview"`
	DistributionColumn  *string  `json:"distributionColumn"`
}

// AssessedTable is the report of one proposed table.
type AssessedTable struct {
	Schema             string         `json:"schema"`
	Table              string         `json:"table"`
	Method             string         `json:"method"`
	DistributionColumn *string        `json:"distributionColumn"`
	Status             string         `json:"status"` // ready, blocked, notFound, alreadyDistributed
	EstimatedRows      *int64         `json:"estimatedRows"`
	SizeBytes          *int64         `json:"sizeBytes"`
	Groups             []FindingGroup `json:"groups"`
	Alternatives       []Alternative  `json:"alternatives"`
}

// AssessedStatement is the verdict of one planned statement.
type AssessedStatement struct {
	Index    int     `json:"index"`
	ID       *string `json:"id"`
	Verdict  string  `json:"verdict"` // supported, local, refused, unknown, notAffected, notDdl
	Code     string  `json:"code"`
	Table    *string `json:"table"`
	Message  string  `json:"message"`
	NextStep string  `json:"nextStep"`
}

// AssessmentSummary counts the report.
type AssessmentSummary struct {
	Tables               int `json:"tables"`
	TablesReady          int `json:"tablesReady"`
	TablesBlocked        int `json:"tablesBlocked"`
	TablesWithWarnings   int `json:"tablesWithWarnings"`
	Blockers             int `json:"blockers"`
	WeakeningChanges     int `json:"weakeningChanges"`
	Statements           int `json:"statements"`
	StatementsRefused    int `json:"statementsRefused"`
	StatementsToRehearse int `json:"statementsToRehearse"`
	// FindingsToReview counts the findings the check could not decide (an unknown size, a colocation it could not read): they keep the verdict from ready.
	FindingsToReview int `json:"findingsToReview"`
}

// DistributionAssessment is the answer of assessDistribution.
type DistributionAssessment struct {
	ReportVersion int                 `json:"reportVersion"`
	Database      string              `json:"database"`
	DefaultSchema string              `json:"defaultSchema"` // the schema an unqualified name in the statements was read in
	Verdict       string              `json:"verdict"`       // ready, needsReview (nothing is refused but something could not be decided) or needsChanges
	Summary       AssessmentSummary   `json:"summary"`
	Tables        []AssessedTable     `json:"tables"`
	Statements    []AssessedStatement `json:"statements"`
}
