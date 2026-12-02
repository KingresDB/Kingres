// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package clonesnap

// The internal call of the storage report (design sections 16.1 and 18): the leader asks each server for the instances it runs, and the server answers from statfs, from
// pg_database_size and from the settings of each instance.

// CallStorageReport is the key of the call in the closed table of internal calls (policy LeaderOnly). The call takes no path, no program name and no SQL text.
const CallStorageReport = "POST /storage/report"

// StorageReportRequest is the body of CallStorageReport. Database is checked as an identifier by the callee.
type StorageReportRequest struct {
	Database string `json:"database"`
}

// StorageReport is the answer: one entry for each instance the server runs. ServerID is set by the leader, not by the callee.
type StorageReport struct {
	Instances []InstanceStorage `json:"instances"`
}

// CloneRequest is the body of cloneDatabase (design 10.1 and 10.3); Source is the database of the path.
type CloneRequest struct {
	Source string `json:"-"`
	// Snapshot is the id of the snapshot of a clone from a snapshot (the path of cloneDatabaseFromSnapshot); 0 for a clone of the live database.
	Snapshot                 int64  `json:"-"`
	Name                     string `json:"name"`
	Mode                     string `json:"mode"`
	Owner                    string `json:"owner,omitempty"`
	CopyGrants               *bool  `json:"copyGrants,omitempty"`
	CopySettings             *bool  `json:"copySettings,omitempty"`
	ConnectionLimit          *int   `json:"connectionLimit,omitempty"`
	Strategy                 string `json:"strategy,omitempty"`
	AcknowledgeClosure       bool   `json:"acknowledgeClosure"`
	ExpectedClosedSecondsMax int    `json:"expectedClosedSecondsMax"`
}

// CloneFromSnapshotRequest is the body of cloneDatabaseFromSnapshot (design 12.5): the body of cloneDatabase without the confirmation of a closure, because nothing is closed.
type CloneFromSnapshotRequest struct {
	Name            string `json:"name"`
	Mode            string `json:"mode"`
	Owner           string `json:"owner,omitempty"`
	CopyGrants      *bool  `json:"copyGrants,omitempty"`
	CopySettings    *bool  `json:"copySettings,omitempty"`
	ConnectionLimit *int   `json:"connectionLimit,omitempty"`
	Strategy        string `json:"strategy,omitempty"`
}

// TableSnapshotRequest is the body of createTableSnapshot (design 14.3); Database, Schema and Table are those of the path.
type TableSnapshotRequest struct {
	Database        string `json:"-"`
	Schema          string `json:"-"`
	Table           string `json:"-"`
	Label           string `json:"label,omitempty"`
	Note            string `json:"note,omitempty"`
	ExpireAfterDays *int   `json:"expireAfterDays,omitempty"`
}

// AckTableReplaced is the one acknowledgement of a going back of a table: the table is not the one the snapshot was taken of (it was dropped and made again with the same columns).
const AckTableReplaced = "tableReplaced"

// TableGoBackRequest is the body of revertTableToSnapshot (design 15.2); Database, Schema, Table and Snapshot are those of the path. KeepBefore nil is true.
type TableGoBackRequest struct {
	Database    string   `json:"-"`
	Schema      string   `json:"-"`
	Table       string   `json:"-"`
	Snapshot    int64    `json:"-"`
	Confirm     string   `json:"confirm"`
	KeepBefore  *bool    `json:"keepBefore,omitempty"`
	Acknowledge []string `json:"acknowledge,omitempty"`
}

// SnapshotRequest is the body of createDatabaseSnapshot (design 12.1 and 12.4); Database is the database of the path.
type SnapshotRequest struct {
	Database                 string `json:"-"`
	Label                    string `json:"label,omitempty"`
	Note                     string `json:"note,omitempty"`
	Strategy                 string `json:"strategy,omitempty"`
	ExpireAfterDays          *int   `json:"expireAfterDays,omitempty"`
	AcknowledgeClosure       bool   `json:"acknowledgeClosure"`
	ExpectedClosedSecondsMax int    `json:"expectedClosedSecondsMax"`
}

// SnapshotUpdate is the body of updateDatabaseSnapshot: only the members that are present change. ExpiresAt is a pointer to a pointer in the sense of "absent, null or a
// time": ExpiresSet says it is present, a nil ExpiresAt then means "never".
type SnapshotUpdate struct {
	Label      *string
	Note       *string
	ExpiresSet bool
	ExpiresAt  *string
}

// The kinds and the states of a snapshot of a database (5.1).
const (
	SnapshotKindManual       = "manual"
	SnapshotKindBeforeGoBack = "beforeGoBack"

	SnapshotCreating   = "creating"
	SnapshotReady      = "ready"
	SnapshotFailed     = "failed"
	SnapshotDeleting   = "deleting"
	SnapshotIncomplete = "incomplete"
)

// Snapshot limits of the labels (5.1).
const (
	SnapshotMaxLabel = 80
	SnapshotMaxNote  = 500
	// SnapshotMaxPerList is the most that a list shows (12.3).
	SnapshotMaxPerList = 50
)
