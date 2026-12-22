// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package recovery builds the recovery drill reports of issue 118 (ADR 0089): what a failover or a restore did to the service, to the
// redundancy of the shard groups and to the data, each apart. It records redundancy episodes (the leader's standby check feeds it) and the
// external observations an operator adds, and it never starts, changes or repairs anything.
package recovery

import "time"

// Observation kinds and results.
const (
	KindClientRead               = "clientRead"
	KindClientWrite              = "clientWrite"
	KindDataCheck                = "dataCheck"
	KindApplicationCheck         = "applicationCheck"
	KindLastConfirmedTransaction = "lastConfirmedTransaction"

	ResultPass = "pass"
	ResultFail = "fail"

	SubjectFailover = "failoverReport"
	SubjectRestore  = "restore"

	// MaxObservationsPerSubject is the most observations one report takes.
	MaxObservationsPerSubject = 200
	// MaxFuture is how far in the future an observation may lie (clock difference between a client and the server).
	MaxFuture = 5 * time.Minute
	// WindowTolerance is how far before the start of a failover, or before the end of a restore, a client's clock may be and the observation still count:
	// the clients' clocks are not the leader's. It is the order of MaxFuture's smaller sibling and is stated in the guide.
	WindowTolerance = 30 * time.Second
)

// Observation is something only a client can know; it is written by an operator and never changed.
type Observation struct {
	ID           int64     `json:"id"`
	SubjectType  string    `json:"subjectType"`
	SubjectID    string    `json:"subjectId"`
	ShardGroupID *int32    `json:"shardGroupId"`
	Kind         string    `json:"kind"`
	Name         string    `json:"name"`
	Result       *string   `json:"result"`
	ObservedAt   time.Time `json:"observedAt"`
	Detail       string    `json:"detail"`
	RecordedBy   string    `json:"recordedBy"`
	RecordedAt   time.Time `json:"recordedAt"`
	Source       string    `json:"source"`
	// OutsideWindow is true for an observation that lies before the time it could mean anything (a client read before the failover started, a data
	// check before the restore finished): it is listed but never counts as a milestone, a duration or a verification.
	OutsideWindow bool `json:"outsideWindow"`
}

// ObservationRequest is the body of recordRecoveryObservation.
type ObservationRequest struct {
	SubjectType  string    `json:"subjectType"`
	SubjectID    string    `json:"subjectId"`
	ShardGroupID *int32    `json:"shardGroupId"`
	Kind         string    `json:"kind"`
	Name         string    `json:"name"`
	Result       *string   `json:"result"`
	ObservedAt   time.Time `json:"observedAt"`
	Detail       string    `json:"detail"`
}

// Episode is a time during which fewer standbys streamed than were requested.
type Episode struct {
	ID            int64      `json:"id"`
	ShardGroupID  int32      `json:"shardGroupId"`
	StartedAt     time.Time  `json:"startedAt"`
	EndedAt       *time.Time `json:"endedAt"`
	Open          bool       `json:"open"`
	Requested     int        `json:"requested"`
	MinStreaming  int        `json:"minStreaming"`
	LastStreaming int        `json:"lastStreaming"`
	LastSeenAt    time.Time  `json:"lastSeenAt"`
	// EndReason is whole, notRequested or groupGone (null while open). EndUncertain says the end is an upper bound: the check that saw the group
	// whole came after a gap (a leader change), so the group may have been whole earlier.
	EndReason    *string `json:"endReason"`
	EndUncertain bool    `json:"endUncertain"`
	// DegradedSeconds is the length of the episode; while it is open it runs up to the last check that saw it.
	DegradedSeconds float64 `json:"degradedSeconds"`
}

// EpisodePage is a page of episodes, newest first.
type EpisodePage struct {
	Items             []Episode `json:"items"`
	NextCursor        *string   `json:"nextCursor"`
	ResolutionSeconds int       `json:"resolutionSeconds"`
}

// Milestone is one point of the timeline of a group. At is null when nothing is known; Source says where a time comes from.
type Milestone struct {
	Kind   string     `json:"kind"`
	At     *time.Time `json:"at"`
	Source string     `json:"source"`
	Detail string     `json:"detail"`
}

// Redundancy is the redundancy block of a group in a failover recovery report.
type Redundancy struct {
	Requested       int        `json:"requested"`
	MinStreaming    *int       `json:"minStreaming"`
	LastStreaming   *int       `json:"lastStreaming"`
	DegradedSince   *time.Time `json:"degradedSince"`
	RestoredAt      *time.Time `json:"restoredAt"`
	DegradedSeconds *float64   `json:"degradedSeconds"`
	EpisodeID       *int64     `json:"episodeId"`
	Open            bool       `json:"open"`
	Known           bool       `json:"known"`
	// PreExisting is true when the shortage began before the failover started (it is the same, continuing shortage). RestoredAtIsUpperBound says the
	// end was seen after a gap (a leader change) and may have been earlier.
	PreExisting            bool   `json:"preExisting"`
	RestoredAtIsUpperBound bool   `json:"restoredAtIsUpperBound"`
	AlertKind              string `json:"alertKind"`
	AlertSubject           string `json:"alertSubject"`
	OutstandingAction      string `json:"outstandingAction"`
}

// GroupRecovery is the recovery of one shard group.
type GroupRecovery struct {
	ShardGroupID int32               `json:"shardGroupId"`
	FromServerID string              `json:"fromServerId"`
	ToServerID   *string             `json:"toServerId"`
	Outcome      string              `json:"outcome"`
	Reference    Milestone           `json:"reference"`
	Milestones   []Milestone         `json:"milestones"`
	Durations    map[string]*float64 `json:"durations"`
	Redundancy   Redundancy          `json:"redundancy"`
	Observations []Observation       `json:"observations"`
}

// FailoverRecovery is the report of getFailoverRecoveryReport.
type FailoverRecovery struct {
	ReportID          int64           `json:"reportId"`
	Trigger           string          `json:"trigger"`
	Outcome           *string         `json:"outcome"`
	StartedAt         time.Time       `json:"startedAt"`
	FinishedAt        *time.Time      `json:"finishedAt"`
	ResolutionSeconds int             `json:"resolutionSeconds"`
	Groups            []GroupRecovery `json:"groups"`
	NotClaimed        []string        `json:"notClaimed"`
}

// Check is one recorded check of a restore.
type Check struct {
	Name       string    `json:"name"`
	Kind       string    `json:"kind"`
	Result     string    `json:"result"`
	ObservedAt time.Time `json:"observedAt"`
	Observer   string    `json:"observer"`
	Detail     string    `json:"detail"`
	// OutsideWindow is true for a check made before the restore finished: it is listed, and never counts.
	OutsideWindow bool `json:"outsideWindow"`
}

// BackupVerification is what is known about the verification of the backup a restore used.
type BackupVerification struct {
	Label      string     `json:"label"`
	State      string     `json:"state"`
	Mode       string     `json:"mode"`
	FinishedAt *time.Time `json:"finishedAt"`
}

// Drill statuses.
const (
	DrillUntested           = "untested"
	DrillInProgress         = "inProgress"
	DrillPassed             = "passed"
	DrillCompletedUnchecked = "completedUnchecked"
	DrillFailed             = "failed"
)

// RestoreDrill is the report of getRestoreDrill.
type RestoreDrill struct {
	RestoreID                int64               `json:"restoreId"`
	Kind                     string              `json:"kind"`
	State                    string              `json:"state"`
	Status                   string              `json:"status"`
	StartedAt                *time.Time          `json:"startedAt"`
	FinishedAt               *time.Time          `json:"finishedAt"`
	RequestedRecoveryPoint   map[string]any      `json:"requestedRecoveryPoint"`
	RestoredTo               any                 `json:"restoredTo"`
	Backup                   *BackupVerification `json:"backup"`
	LastConfirmedTransaction *Observation        `json:"lastConfirmedTransaction"`
	Checks                   []Check             `json:"checks"`
	Unknown                  []string            `json:"unknown"`
	NotClaimed               []string            `json:"notClaimed"`
}

// RestoreDrillPage is a page of drills, newest first.
type RestoreDrillPage struct {
	Items      []RestoreDrill `json:"items"`
	NextCursor *string        `json:"nextCursor"`
}
