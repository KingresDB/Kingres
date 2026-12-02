// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package api

// The snapshots of a table (contract 0.43.0, phase 23, design section 14).

// TableSnapshot is one snapshot of a table, kept in the schema kingres_snapshot of the same database.
type TableSnapshot struct {
	ID           int64  `json:"id"`
	DatabaseName string `json:"databaseName"`
	Schema       string `json:"schema"`
	Table        string `json:"table"`
	Label        string `json:"label"`
	Note         string `json:"note"`
	// State is creating, ready, failed, deleting, sourceMissing or sourceChanged (the last two are read from the catalog when the snapshot is read).
	State string `json:"state"`
	// TableClass is ordinary, reference or distributed.
	TableClass          string   `json:"tableClass"`
	SnapshotTable       string   `json:"snapshotTable"`
	Rows                *int64   `json:"rows"`
	Bytes               *int64   `json:"bytes"`
	TakenAt             *Time    `json:"takenAt"`
	TakenBy             string   `json:"takenBy"`
	ExpiresAt           *Time    `json:"expiresAt"`
	TaskID              *int64   `json:"taskId"`
	CanGoBack           bool     `json:"canGoBack"`
	CannotGoBackBecause []string `json:"cannotGoBackBecause"`
	CreatedAt           Time     `json:"createdAt"`
}

// TableSnapshotLimits are the limits of section 14.4 against what the table holds now.
type TableSnapshotLimits struct {
	MaxPerTable int   `json:"maxPerTable"`
	Count       int   `json:"count"`
	MaxBytes    int64 `json:"maxBytes"`
	TotalBytes  int64 `json:"totalBytes"`
}

// TableSnapshotList is the answer of listTableSnapshots (at most 50 items, not paginated).
type TableSnapshotList struct {
	Items  []TableSnapshot     `json:"items"`
	Limits TableSnapshotLimits `json:"limits"`
}

// TableSnapshotPlan is the answer of getTableSnapshotPlan.
type TableSnapshotPlan struct {
	Database string `json:"database"`
	Schema   string `json:"schema"`
	Table    string `json:"table"`
	// TableClass is ordinary, reference, distributed or other (a table that cannot be snapshotted).
	TableClass string              `json:"tableClass"`
	Rows       *int64              `json:"rows"`
	Bytes      int64               `json:"bytes"`
	Cut        string              `json:"cut"`
	Snapshots  int                 `json:"snapshots"`
	Limits     TableSnapshotLimits `json:"limits"`
	Warnings   []string            `json:"warnings"`
	Refusals   []GoBackNote        `json:"refusals"`
}
