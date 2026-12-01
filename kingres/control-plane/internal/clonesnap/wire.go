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
