// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package api

import (
	"encoding/json"
	"time"
)

// The types of the tag Cdc (contract 0.56.0, phase 25). The cluster settings of the feature are a nested document whose shape the table of internal/cdcsettings defines
// (the schema CdcSettings of the contract lists every member), so ClusterSettings.Cdc and the update are maps and no field is written twice.

// CdcSource is a source of a mirror; no secret is a member.
type CdcSource struct {
	SourceID     int64     `json:"sourceId"`
	Name         string    `json:"name"`
	Kind         string    `json:"kind"`
	Host         string    `json:"host"`
	Port         int       `json:"port"`
	DatabaseName string    `json:"databaseName"`
	Container    *string   `json:"container"`
	Instance     *string   `json:"instance"`
	UserName     string    `json:"userName"`
	SSLMode      string    `json:"sslmode"`
	CADigest     *string   `json:"caDigest"`
	HasPassword  bool      `json:"hasPassword"`
	CreatedBy    string    `json:"createdBy"`
	CreatedAt    time.Time `json:"createdAt"`
	LastTest     *struct {
		At            time.Time `json:"at"`
		Code          string    `json:"code"`
		ServerVersion *string   `json:"serverVersion"`
	} `json:"lastTest"`
}

// CdcSourceList is the answer of listCdcSources.
type CdcSourceList struct {
	Items []CdcSource `json:"items"`
}

// CdcSourceCreate is the body of createCdcSource. The four secret members are write-only.
type CdcSourceCreate struct {
	Name              string `json:"name"`
	Kind              string `json:"kind"`
	Host              string `json:"host"`
	Port              int    `json:"port"`
	DatabaseName      string `json:"databaseName"`
	Container         string `json:"container,omitempty"`
	Instance          string `json:"instance,omitempty"`
	UserName          string `json:"userName"`
	SSLMode           string `json:"sslmode"`
	Password          string `json:"password,omitempty"`
	ClientKey         string `json:"clientKey,omitempty"`
	ClientCertificate string `json:"clientCertificate,omitempty"`
	RootCertificate   string `json:"rootCertificate,omitempty"`
}

// CdcSourceUpdate is the body of updateCdcSource.
type CdcSourceUpdate struct {
	Kind              *string `json:"kind,omitempty"`
	Host              *string `json:"host,omitempty"`
	Port              *int    `json:"port,omitempty"`
	DatabaseName      *string `json:"databaseName,omitempty"`
	Container         *string `json:"container,omitempty"`
	Instance          *string `json:"instance,omitempty"`
	UserName          *string `json:"userName,omitempty"`
	SSLMode           *string `json:"sslmode,omitempty"`
	Password          *string `json:"password,omitempty"`
	ClientKey         *string `json:"clientKey,omitempty"`
	ClientCertificate *string `json:"clientCertificate,omitempty"`
	RootCertificate   *string `json:"rootCertificate,omitempty"`
}

// CdcSourceCheck is one check of a test of a source.
type CdcSourceCheck struct {
	Name     string  `json:"name"`
	OK       bool    `json:"ok"`
	ServerID *string `json:"serverId,omitempty"`
}

// CdcSourceTest is the answer of testCdcSource.
type CdcSourceTest struct {
	Code          string           `json:"code"`
	ServerVersion *string          `json:"serverVersion"`
	Checks        []CdcSourceCheck `json:"checks"`
	// Notes are information items that are never a failure (added in 0.6.0): egress_address_not_stable on a cluster of the Kubernetes chart or operator (the runner and the reader
	// connect from the pod of the leader, whose address changes at every recreation and leader move).
	Notes []string `json:"notes,omitempty"`
}

// CdcTables is the summary of the tables of a mirror.
type CdcTables struct {
	Total   int            `json:"total"`
	ByState map[string]int `json:"byState"`
}

// CdcMirror is a mirror.
type CdcMirror struct {
	MirrorID       int64          `json:"mirrorId"`
	Name           string         `json:"name"`
	SourceID       int64          `json:"sourceId"`
	DatabaseName   string         `json:"databaseName"`
	State          string         `json:"state"`
	StateDetail    *string        `json:"stateDetail"`
	NameCase       string         `json:"nameCase"`
	OnTruncate     string         `json:"onTruncate"`
	OnBlockedTable string         `json:"onBlockedTable"`
	SnapshotMode   string         `json:"snapshotMode"`
	Options        map[string]any `json:"options"`
	// Preflight is the report of the last preflight; absent before the first.
	Preflight  json.RawMessage `json:"preflight,omitempty"`
	LagSeconds *float64        `json:"lagSeconds"`
	Position   *string         `json:"position"`
	Tables     CdcTables       `json:"tables"`
	CreatedBy  string          `json:"createdBy"`
	CreatedAt  time.Time       `json:"createdAt"`
	UpdatedAt  time.Time       `json:"updatedAt"`
	StartedAt  *time.Time      `json:"startedAt"`
	StoppedAt  *time.Time      `json:"stoppedAt"`
}

// CdcMirrorList is the answer of listCdcMirrors.
type CdcMirrorList struct {
	Items []CdcMirror `json:"items"`
}

// CdcMirrorTableSpec is a table in a request to create or change a mirror.
type CdcMirrorTableSpec struct {
	SourceSchema string         `json:"sourceSchema"`
	SourceTable  string         `json:"sourceTable"`
	TargetSchema string         `json:"targetSchema,omitempty"`
	TargetTable  string         `json:"targetTable,omitempty"`
	Kind         string         `json:"kind,omitempty"`
	Distribution map[string]any `json:"distribution,omitempty"`
	InsertOnly   bool           `json:"insertOnly,omitempty"`
	OnTruncate   string         `json:"onTruncate,omitempty"`
}

// CdcMirrorCreate is the body of createCdcMirror.
type CdcMirrorCreate struct {
	Name           string               `json:"name"`
	SourceID       int64                `json:"sourceId"`
	DatabaseName   string               `json:"databaseName"`
	NameCase       string               `json:"nameCase,omitempty"`
	OnTruncate     string               `json:"onTruncate,omitempty"`
	OnBlockedTable string               `json:"onBlockedTable,omitempty"`
	SnapshotMode   string               `json:"snapshotMode,omitempty"`
	Options        map[string]any       `json:"options,omitempty"`
	Tables         []CdcMirrorTableSpec `json:"tables,omitempty"`
}

// CdcMirrorUpdate is the body of updateCdcMirror.
type CdcMirrorUpdate struct {
	NameCase       *string               `json:"nameCase,omitempty"`
	OnBlockedTable *string               `json:"onBlockedTable,omitempty"`
	SnapshotMode   *string               `json:"snapshotMode,omitempty"`
	Options        map[string]any        `json:"options,omitempty"`
	Tables         *[]CdcMirrorTableSpec `json:"tables,omitempty"`
}

// CdcTableTruncate is the truncate setting of a table.
type CdcTableTruncate struct {
	Schema     string `json:"schema"`
	Table      string `json:"table"`
	OnTruncate string `json:"onTruncate"`
}

// CdcMirrorSettingsUpdate is the body of updateCdcMirrorSettings.
type CdcMirrorSettingsUpdate struct {
	OnTruncate *string             `json:"onTruncate,omitempty"`
	Tables     *[]CdcTableTruncate `json:"tables,omitempty"`
}

// CdcMirrorSettings is the answer of updateCdcMirrorSettings.
type CdcMirrorSettings struct {
	OnTruncate string             `json:"onTruncate"`
	Tables     []CdcTableTruncate `json:"tables"`
	ChangedBy  *string            `json:"changedBy"`
	ChangedAt  *time.Time         `json:"changedAt"`
}

// CdcMirrorTable is a table of a mirror.
type CdcMirrorTable struct {
	SourceSchema  string  `json:"sourceSchema"`
	SourceTable   string  `json:"sourceTable"`
	TargetSchema  string  `json:"targetSchema"`
	TargetTable   string  `json:"targetTable"`
	Kind          string  `json:"kind"`
	State         string  `json:"state"`
	InsertOnly    bool    `json:"insertOnly"`
	BlockedCode   *string `json:"blockedCode"`
	SkippedEvents int64   `json:"skippedEvents"`
	OnTruncate    string  `json:"onTruncate"`
	RowsCopied    int64   `json:"rowsCopied"`
	RowsApplied   int64   `json:"rowsApplied"`
	LastCode      *string `json:"lastCode"`
}

// CdcMirrorTableList is the answer of listCdcMirrorTables.
type CdcMirrorTableList struct {
	Items []CdcMirrorTable `json:"items"`
}

// CdcEvent is an entry of the journal of a mirror.
type CdcEvent struct {
	EventID int64           `json:"eventId"`
	At      time.Time       `json:"at"`
	Code    string          `json:"code"`
	Table   *string         `json:"table"`
	Detail  json.RawMessage `json:"detail"`
}

// CdcEventList is the answer of listCdcMirrorEvents.
type CdcEventList struct {
	Items      []CdcEvent `json:"items"`
	NextCursor *string    `json:"nextCursor"`
}

// CdcConfirm is a body with the confirmation text.
type CdcConfirm struct {
	Confirm string `json:"confirm"`
}

// CdcMirrorStart is the body of startCdcMirror.
type CdcMirrorStart struct {
	PreflightDigest string   `json:"preflightDigest"`
	Acknowledge     []string `json:"acknowledge,omitempty"`
}

// CdcMirrorStop is the body of stopCdcMirror.
type CdcMirrorStop struct {
	Tables  string `json:"tables"`
	Confirm string `json:"confirm"`
}

// CdcMirrorResnapshot is the body of resnapshotCdcMirror.
type CdcMirrorResnapshot struct {
	Tables      []string `json:"tables,omitempty"`
	Confirm     string   `json:"confirm"`
	Acknowledge []string `json:"acknowledge,omitempty"`
}

// CdcRelease is the body of releaseCdcMirrorTables.
type CdcRelease struct {
	DatabaseName string   `json:"databaseName"`
	Tables       []string `json:"tables"`
	Confirm      string   `json:"confirm"`
}

// CdcDriverConfirm is the body of confirmCdcDriver.
type CdcDriverConfirm struct {
	Kind   string `json:"kind"`
	Digest string `json:"digest"`
}

// CdcServer is what one server reports for the runner.
type CdcServer struct {
	ServerID       string  `json:"serverId"`
	PackageVersion *string `json:"packageVersion"`
	Runtime        *struct {
		Version string `json:"version"`
		Digest  string `json:"digest"`
	} `json:"runtime"`
	Drivers []struct {
		Kind    string `json:"kind"`
		File    string `json:"file"`
		Version string `json:"version"`
		Digest  string `json:"digest"`
	} `json:"drivers"`
	Socket          *string `json:"socket"`
	Runners         []int64 `json:"runners"`
	FreeMemoryBytes *int64  `json:"freeMemoryBytes"`
	// MaxRunners is the most runners (JVMs) this server's runner can hold at once (the report of the sidecar on Kubernetes: the launcher's -max-runners); omitted when the server does not say.
	MaxRunners *int64 `json:"maxRunners,omitempty"`
	// RunnerFailures is the number of consecutive failed runs of the runners of this server's sidecar (an end with an error within 60 s; a runner that lived 60 s clears it, a clean end of another runner does not; 0 when the last failure is older than 10 minutes); RunnerFailing says it is at or above
	// CdcRunnerFailingAfter (the sidecar keeps running and refuses nothing; each mirror is paced and paused as runner_failing by kingresd on its own); LastRunnerExit and LastRunnerExitAt
	// say how and when the last failed one ended. Added in 0.6.0; omitted when the report has none.
	RunnerFailures   *int64  `json:"runnerFailures,omitempty"`
	RunnerFailing    bool    `json:"runnerFailing,omitempty"`
	LastRunnerExit   *string `json:"lastRunnerExit,omitempty"`
	LastRunnerExitAt *string `json:"lastRunnerExitAt,omitempty"`
	// Unreported is set by the leader (never on the wire) for a server that could not be asked; a test of a source then names it as such instead of as a server without the package.
	Unreported bool `json:"-"`
}

// CdcServerList is the answer of listCdcServers.
type CdcServerList struct {
	Items []CdcServer `json:"items"`
}

// CdcCutoverRequest is the body of cutoverCdcMirror.
type CdcCutoverRequest struct {
	Confirm           string            `json:"confirm"`
	PlanDigest        string            `json:"planDigest"`
	Verification      string            `json:"verification"`
	TableVerification map[string]string `json:"tableVerification,omitempty"`
	SequenceMargin    *int64            `json:"sequenceMargin,omitempty"`
	Owner             string            `json:"owner"`
	Acknowledge       []string          `json:"acknowledge,omitempty"`
}

// CdcFinishRequest is the body of finishCdcMirror.
type CdcFinishRequest struct {
	Confirm string `json:"confirm"`
	Owner   string `json:"owner"`
}

// CdcCutover is the cutover record of a mirror.
type CdcCutover struct {
	MirrorID     int64           `json:"mirrorId"`
	Phase        string          `json:"phase"`
	Plan         json.RawMessage `json:"plan"`
	PlanDigest   string          `json:"planDigest"`
	PlannedBy    string          `json:"plannedBy"`
	PlannedAt    time.Time       `json:"plannedAt"`
	Options      json.RawMessage `json:"options"`
	LevelTarget  json.RawMessage `json:"levelTarget"`
	LevelReached json.RawMessage `json:"levelReached"`
	ProofAt      *time.Time      `json:"proofAt"`
	Verification json.RawMessage `json:"verification"`
	ConfirmedBy  *string         `json:"confirmedBy"`
	ConfirmedAt  *time.Time      `json:"confirmedAt"`
	FinishedAt   *time.Time      `json:"finishedAt"`
	LastCode     *string         `json:"lastCode"`
}

// CdcRunnerFailingAfter is the number of consecutive quick runner failures from which a server's runner counts as failing.
const CdcRunnerFailingAfter = 3
