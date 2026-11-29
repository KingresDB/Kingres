// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package api

import "time"

// The schemas of the checks of a ledger verification and of the audit of the publication (contract 0.37.0, phase 18 task 1).

// The results of a check and of one of its items. "incomplete" is never "ok": it says that an input that the check needs was not there.
const (
	CheckOK         = "ok"
	CheckFailed     = "failed"
	CheckIncomplete = "incomplete"
)

// The kinds and the sources of a check report.
const (
	CheckKindAnchors     = "anchors"
	CheckKindPublication = "publication"

	CheckSourceTask         = "task"
	CheckSourceScheduled    = "scheduled"
	CheckSourceRequested    = "requested"
	CheckSourceAcknowledged = "acknowledged"
)

// LedgerCheckProblem is one finding of a check, with a stable code.
type LedgerCheckProblem struct {
	Code string `json:"code"`
	// Result is failed (the evidence or the publication is not what it claims) or incomplete (an input was missing, so the check could not say).
	Result string `json:"result"`
	Detail string `json:"detail"`
}

// LedgerAnchorCheckItem is the result for one anchor record (one checkpoint at one target), or for a target that has none.
type LedgerAnchorCheckItem struct {
	AnchorID      *int64 `json:"anchorId"`
	TargetID      *int64 `json:"targetId"`
	TargetName    string `json:"targetName"`
	Kind          string `json:"kind"`
	AggregateSize int64  `json:"aggregateSize"`
	// Origin is the origin of the aggregate log whose checkpoint was anchored ("" when there is no record).
	Origin string `json:"origin"`
	// Digest is the SHA-256 of the text of the checkpoint, recomputed from the stored note (lower case hex), "" when none.
	Digest       string     `json:"digest"`
	EvidenceTime *time.Time `json:"evidenceTime"`
	Result       string     `json:"result"`
	// Checked says what was compared, in plain sentences; NotChecked what was not and why.
	Checked    []string             `json:"checked"`
	NotChecked []string             `json:"notChecked"`
	Problems   []LedgerCheckProblem `json:"problems"`
}

// LedgerAnchorsCheck is the document of the check "anchors".
type LedgerAnchorsCheck struct {
	Scope string `json:"scope"`
	// CheckpointsChecked is the number of distinct aggregate checkpoints that the items cover.
	CheckpointsChecked int `json:"checkpointsChecked"`
	// Truncated is true when more records existed than one run reads (the newest are checked).
	Truncated bool                    `json:"truncated"`
	Items     []LedgerAnchorCheckItem `json:"items"`
	// NotProved says what no result of this check proves.
	NotProved []string `json:"notProved"`
}

// LedgerPublicationLogCheck is the result of the audit for one log of the publication.
type LedgerPublicationLogCheck struct {
	Origin       string `json:"origin"`
	Kind         string `json:"kind"`
	ShardGroupID *int32 `json:"shardGroupId"`
	// Result is ok, failed (the publication was altered) or incomplete (behind, or it could not be read).
	Result string `json:"result"`
	// Finding is altered, behind, unreadable or "" when the log is intact.
	Finding        string               `json:"finding"`
	CheckedSize    int64                `json:"checkedSize"`
	BlocksCompared int64                `json:"blocksCompared"`
	Checked        []string             `json:"checked"`
	NotChecked     []string             `json:"notChecked"`
	Problems       []LedgerCheckProblem `json:"problems"`
}

// LedgerPublicationCheck is the document of the audit of the publication of one database.
type LedgerPublicationCheck struct {
	Logs      []LedgerPublicationLogCheck `json:"logs"`
	NotProved []string                    `json:"notProved"`
	// Acknowledgements is set on the report that an acknowledgement writes: who accepted which finding, when, why, and the mark that was reset.
	Acknowledgements []LedgerAuditAcknowledgement `json:"acknowledgements,omitempty"`
}

// LedgerAuditAcknowledgement is one acknowledged log.
type LedgerAuditAcknowledgement struct {
	Origin       string    `json:"origin"`
	ShardGroupID *int32    `json:"shardGroupId"`
	By           string    `json:"by"`
	At           time.Time `json:"at"`
	Reason       string    `json:"reason"`
	Finding      string    `json:"finding"`
	// OldHighSize is the high-water mark that was reset.
	OldHighSize int64 `json:"oldHighSize"`
}

// LedgerCheckReport is one stored result of a check: of the task of a verification, or of the scheduled audit.
type LedgerCheckReport struct {
	ID           int64     `json:"id"`
	DatabaseName string    `json:"databaseName"`
	Kind         string    `json:"kind"`
	Source       string    `json:"source"`
	TaskID       *int64    `json:"taskId"`
	Result       string    `json:"result"`
	Summary      string    `json:"summary"`
	StartedAt    time.Time `json:"startedAt"`
	FinishedAt   time.Time `json:"finishedAt"`
	// Anchors is set for kind anchors, Publication for kind publication.
	Anchors     *LedgerAnchorsCheck     `json:"anchors,omitempty"`
	Publication *LedgerPublicationCheck `json:"publication,omitempty"`
}

// LedgerCheckReportPage is the answer of listLedgerCheckReports.
type LedgerCheckReportPage struct {
	Items      []LedgerCheckReport `json:"items"`
	NextCursor *string             `json:"nextCursor"`
}

// LedgerAuditDatabase is the state of the audit for one database.
type LedgerAuditDatabase struct {
	DatabaseName string `json:"databaseName"`
	// State is idle (no cycle has run yet or the last one is complete), running (a cycle is in progress) or disabled.
	State          string     `json:"state"`
	LastStartedAt  *time.Time `json:"lastStartedAt"`
	LastFinishedAt *time.Time `json:"lastFinishedAt"`
	LastResult     string     `json:"lastResult"`
	LastReportID   *int64     `json:"lastReportId"`
	// LogsChecked and LogsTotal show the progress of a cycle in progress.
	LogsChecked int `json:"logsChecked"`
	LogsTotal   int `json:"logsTotal"`
	// LastAcknowledged* say what the newest acknowledgement of a finding of this database was (null: none).
	LastAcknowledgedAt     *time.Time `json:"lastAcknowledgedAt"`
	LastAcknowledgedBy     *string    `json:"lastAcknowledgedBy"`
	LastAcknowledgedReason *string    `json:"lastAcknowledgedReason"`
	// Open findings: the logs that are altered, behind or unreadable now.
	Altered    int `json:"altered"`
	Behind     int `json:"behind"`
	Unreadable int `json:"unreadable"`
}

// LedgerPublicationAudit is the answer of getLedgerPublicationAudit.
type LedgerPublicationAudit struct {
	Enabled         bool       `json:"enabled"`
	IntervalSeconds int        `json:"intervalSeconds"`
	RunRequestedAt  *time.Time `json:"runRequestedAt"`
	// NextRunAt is when the next cycle is due, null when the audit is off or a run is requested.
	NextRunAt *time.Time            `json:"nextRunAt"`
	Databases []LedgerAuditDatabase `json:"databases"`
}

// LedgerPublicationAuditUpdate is the body of updateLedgerPublicationAudit; a nil member is left as it is.
type LedgerPublicationAuditUpdate struct {
	Enabled         *bool `json:"enabled"`
	IntervalSeconds *int  `json:"intervalSeconds"`
}

// LedgerPublicationAcknowledge is the body of acknowledgeLedgerPublicationAlteration.
type LedgerPublicationAcknowledge struct {
	Reason string `json:"reason"`
	// ShardGroupID, when set, acknowledges the chain log of that group only (absent: every log of the database that has a finding).
	ShardGroupID *int32 `json:"shardGroupId,omitempty"`
}
