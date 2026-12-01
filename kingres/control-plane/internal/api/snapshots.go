// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package api

// The snapshots of a database (contract 0.43.0, phase 23, design section 12).

// DatabaseSnapshotSize is the size of the snapshot on one group, read when it was copied.
type DatabaseSnapshotSize struct {
	GroupID    int32  `json:"groupId"`
	InstanceID int32  `json:"instanceId"`
	ServerID   string `json:"serverId"`
	Bytes      int64  `json:"bytes"`
}

// DatabaseSnapshotTopology is what the stored fingerprint of a snapshot says of the cluster it was taken on.
type DatabaseSnapshotTopology struct {
	Groups      int      `json:"groups"`
	Servers     []string `json:"servers"`
	CatalogTerm int64    `json:"catalogTerm"`
}

// DatabaseSnapshot is one snapshot of a database.
type DatabaseSnapshot struct {
	ID           int64  `json:"id"`
	DatabaseName string `json:"databaseName"`
	Label        string `json:"label"`
	Note         string `json:"note"`
	// Kind is manual or beforeGoBack; State is creating, ready, failed, deleting or incomplete.
	Kind               string                   `json:"kind"`
	State              string                   `json:"state"`
	TakenAt            *Time                    `json:"takenAt"`
	TakenBy            string                   `json:"takenBy"`
	ExpiresAt          *Time                    `json:"expiresAt"`
	ClosedMilliseconds *int                     `json:"closedMilliseconds"`
	TaskID             *int64                   `json:"taskId"`
	Sizes              []DatabaseSnapshotSize   `json:"sizes"`
	TotalBytes         int64                    `json:"totalBytes"`
	Topology           DatabaseSnapshotTopology `json:"topology"`
	// Extensions are the extensions of the database with their versions as they were at the closure (the item of the list leaves them out).
	Extensions          []string `json:"extensions,omitempty"`
	CanGoBack           bool     `json:"canGoBack"`
	CannotGoBackBecause []string `json:"cannotGoBackBecause"`
	CreatedAt           Time     `json:"createdAt"`
}

// DatabaseSnapshotLimits are the limits of section 12.4 against what the database holds now.
type DatabaseSnapshotLimits struct {
	MaxPerDatabase  int   `json:"maxPerDatabase"`
	Count           int   `json:"count"`
	MaxBytesPercent int   `json:"maxBytesPercent"`
	TotalBytes      int64 `json:"totalBytes"`
}

// DatabaseSnapshotList is the answer of listDatabaseSnapshots (at most 50 items, not paginated).
type DatabaseSnapshotList struct {
	Items  []DatabaseSnapshot     `json:"items"`
	Limits DatabaseSnapshotLimits `json:"limits"`
}
