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
	Source                   string `json:"-"`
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
