// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package atomicvis

import (
	"context"
	"time"
)

// The seam between kingresd and kingres_shard 0.11.
//
// Ext is everything the control plane needs of the extension; each method is one SQL call with the name given in its comment, in the database
// the call names and on the node the call names. The exact signatures, result columns, privileges and the properties the control plane relies
// on are in kingres/docs/design/phase8-av-seams.md; the later increment of kingres_shard (P8-1) implements exactly that, and a test of the
// extension checks the contract against this file's SQL. Nothing else of the extension is touched by this package.
//
// All methods are safe to call again with the same arguments (the task steps repeat them).
type Ext interface {
	// Status reads the node's view of the database: SELECT * FROM kingres.av_node_status() (one row).
	Status(ctx context.Context, n Node, db string) (NodeStatus, error)
	// Metrics reads the node's counters and gauges: SELECT name, labels, value FROM kingres.av_metrics().
	Metrics(ctx context.Context, n Node, db string) ([]MetricRow, error)
	// Prepared lists the kingres prepared transactions on the node that are older than minAge:
	// SELECT gid, age_ms FROM kingres.av_prepared($1) with minAge in milliseconds. Only gids that the extension made (the tag verifies).
	Prepared(ctx context.Context, n Node, db string, minAge time.Duration) ([]PreparedTx, error)

	// SetMode sets the mode and the scope of the database on the node: SELECT kingres.av_set_mode($1, $2). It leaves the database's
	// "recording" on for record and above and off for off; turning recording on or off is a gap that the extension itself records in av_state
	// (the group is not ready afterwards).
	SetMode(ctx context.Context, n Node, db string, mode Mode, scope Scope) error
	// SetWindowAction sets kingres_shard.dtx_window_action on the node (an instance setting, effective at once for new transactions):
	// SELECT kingres.av_set_window_action($1).
	SetWindowAction(ctx context.Context, n Node, action Action) error
	// SetKill sets the kill switch of the instance and reloads: SELECT kingres.av_set_kill($1). The kill switch is not per database.
	SetKill(ctx context.Context, n Node, on bool) error
	// SetGroupReady writes the readiness of the node's group (the row of kingres.av_state of the database):
	// SELECT kingres.av_set_ready($1, $2) with ready and the note. It is called at the primary of the group.
	SetGroupReady(ctx context.Context, n Node, db string, ready bool, note string) error
	// PushCluster writes the cluster state of the database (kingres.av_cluster) on the node:
	// SELECT kingres.av_push_cluster($1, $2, $3, $4) with ready, the expected settings hash, the catalog version and the note.
	// A version lower than the one the node holds is refused (the call answers the node's version in Status.CatalogVersion unchanged).
	PushCluster(ctx context.Context, n Node, db string, c ClusterState) error
}

// ClusterState is the cluster state of a database that kingresd pushes to every node (design 4.1, N1).
type ClusterState struct {
	// Ready is false from the moment a gap is entered until the readiness is restored.
	Ready bool
	// SettingsHash is the expected settings hash of every node (SettingsHash).
	SettingsHash string
	// CatalogVersion grows with every push; a node acknowledges a push by reporting this version in Status.
	CatalogVersion int64
	// Note says why the cluster is not ready.
	Note string
}

// Topology lists the nodes of the cluster as the catalog has them now.
type Topology interface {
	Nodes(ctx context.Context) ([]Node, error)
}

// NodeStatus is the answer of kingres.av_node_status(): what one node knows. Optional ages are nil when the event has not happened.
type NodeStatus struct {
	// Version is the installed version of kingres_shard, for display only: nothing compares it (owner decision R-INT-1; the gate is the capability).
	Version string
	// Missing lists the objects that atomic visibility needs and the node lacks (capability.go); empty when the node is capable. A node with a list here has no
	// other field set: nothing in its schema was called.
	Missing []string
	// Mode and Scope are the node's settings of the database; Recording tells whether member rows are written.
	Mode      Mode
	Scope     Scope
	Recording bool
	// Kill is the instance's kill switch.
	Kill bool
	// Action and DtxWindow are the node's instance settings; SettingsHash is the hash the node computes from its own settings
	// (SettingsHash with Recording, DtxWindow, Slop, Retention and Action; the version of the extension is not part of it).
	Action    Action
	DtxWindow time.Duration
	// Slop (kingres_shard.av_slop) and Retention (dtx_member_retention) are the node's own: the window of the report is 2 * (DtxWindow + Slop), so a
	// node with a larger slop has a larger Wt; they are part of the settings hash.
	Slop         time.Duration
	Retention    time.Duration
	SettingsHash string
	// GroupReady, ReadyAge and GroupNote are the node's group's row of av_state; ReadyAge is measured by the node (a boot clock).
	GroupReady bool
	ReadyAge   time.Duration
	GroupNote  string
	// ClusterReady, ExpectedHash and CatalogVersion are the cluster state last pushed to the node.
	ClusterReady   bool
	ExpectedHash   string
	CatalogVersion int64
	// Young: the instance started, was promoted or had a clock jump less than Wt + dtx_window ago; ClockAnomaly: the clock check reports a divergence.
	Young        bool
	ClockAnomaly bool
	// LastOverrunAge is how long ago the last prepare phase longer than dtx_window was counted at this node as origin (nil: none since the start).
	LastOverrunAge *time.Duration
	// OldestPreparedAge is the age of the oldest kingres prepared transaction on the node (nil: none).
	OldestPreparedAge *time.Duration
	// MemberRows is the number of rows of dtx_member; DecidedPendingAge is the age of the oldest transaction that is visible at some group and
	// still pending here (nil: none); IncidentRows is the number of rows of dtx_incident that have not been acknowledged.
	MemberRows        int64
	DecidedPendingAge *time.Duration
	IncidentRows      int64
}

// MetricRow is one row of kingres.av_metrics(): a counter (since the node's start) or a gauge.
type MetricRow struct {
	Name   string
	Labels map[string]string
	Value  float64
}

// PreparedTx is a kingres prepared transaction on a node.
type PreparedTx struct {
	GID string
	Age time.Duration
}

// The metric names that kingres.av_metrics() returns (without the "kingres_" prefix of the Prometheus names the design gives). Rows with other names are
// ignored, so that a later extension can add metrics.
const (
	MetricValidations      = "av_validations_total"            // {result}
	MetricNotCovered       = "av_statements_not_covered_total" // {reason}
	MetricRoundsSum        = "av_rounds_sum"
	MetricRoundsCount      = "av_rounds_count"
	MetricWaitSecondsSum   = "av_wait_seconds_sum"
	MetricWaitSecondsCount = "av_wait_seconds_count"
	MetricErrors           = "av_errors_total" // {sqlstate}
	MetricShadowViolations = "av_shadow_violations_total"
	MetricDecidedPending   = "av_decided_pending_age_seconds"
	MetricMemberRows       = "dtx_member_rows"
	MetricWindowOverrun    = "dtx_window_overrun_total"
)

// Metric names the control plane passes through.
var knownMetrics = map[string]bool{
	MetricValidations: true, MetricNotCovered: true, MetricRoundsSum: true, MetricRoundsCount: true, MetricWaitSecondsSum: true, MetricWaitSecondsCount: true,
	MetricErrors: true, MetricShadowViolations: true, MetricDecidedPending: true, MetricMemberRows: true, MetricWindowOverrun: true,
}
