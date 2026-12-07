// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package api

// The snapshots of a database (contract 0.50.0, phase 23, design section 12).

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

// GoBackCheck is one check of the going back (13.2) with its result.
type GoBackCheck struct {
	Code   string `json:"code"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail"`
}

// GoBackNote is a refusal or a warning of one method.
type GoBackNote struct {
	Code   string `json:"code"`
	Detail string `json:"detail"`
}

// GoBackMethodPlan is what one method costs on this cluster now (13.1).
type GoBackMethodPlan struct {
	Method    string       `json:"method"`
	Available bool         `json:"available"`
	Refusals  []GoBackNote `json:"refusals"`
	// ExtraBytesPerServer is the disk the method adds on every server (the kept state, and the copy for copy and copyOpen); ExtraSnapshots the snapshots it adds to the count.
	ExtraBytesPerServer    int64 `json:"extraBytesPerServer"`
	ExtraSnapshots         int   `json:"extraSnapshots"`
	EstimatedCopySeconds   int64 `json:"estimatedCopySeconds"`
	EstimatedClosedSeconds int64 `json:"estimatedClosedSeconds"`
	ClosureAt              Time  `json:"closureAt"`
	// SnapshotAfter is consumed (swap) or kept (copy, copyOpen).
	SnapshotAfter string `json:"snapshotAfter"`
	// Text is the confirmation text of 13.5 item 0 for the method.
	Text string `json:"text"`
}

// GoBackPlanKept says how the state before the going back is kept: it never expires by itself (C-j).
type GoBackPlanKept struct {
	Label     string `json:"label"`
	ExpiresAt *Time  `json:"expiresAt"`
}

// GoBackPlanEnded says what the going back ends.
type GoBackPlanEnded struct {
	Sessions int `json:"sessions"`
}

// GoBackPlan is the answer of getDatabaseSnapshotGoBackPlan (17.2): the checks of 13.2, the three methods side by side, and what is lost.
type GoBackPlan struct {
	Snapshot     DatabaseSnapshot   `json:"snapshot"`
	TakenAt      *Time              `json:"takenAt"`
	AgeSeconds   int64              `json:"ageSeconds"`
	Checks       []GoBackCheck      `json:"checks"`
	WillBeEnded  GoBackPlanEnded    `json:"willBeEnded"`
	KeptAs       GoBackPlanKept     `json:"keptAs"`
	Methods      []GoBackMethodPlan `json:"methods"`
	Lost         []string           `json:"lost"`
	LogicalSlots []string           `json:"logicalSlots"`
	Warnings     []GoBackNote       `json:"warnings"`
}

// OrphanSnapshotList is the answer of listOrphanDatabaseSnapshots: the snapshots whose database no longer exists, the newest first, at most 50.
type OrphanSnapshotList struct {
	Items []DatabaseSnapshot `json:"items"`
}
