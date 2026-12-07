// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package api

// Atomic visibility of distributed transactions (phase 8, part 1; contract 0.81.0, a placeholder number). Phase 8 is not released.

// AtomicVisibilityReason is one reason a stage change is refused, or one thing that blocks. It has the shape of TableBlocker.
type AtomicVisibilityReason struct {
	// Code is the problem code the refusal carries (for example av_cluster_not_ready).
	Code string `json:"code"`
	// Object is what the reason is about: a node ("node 3"), a group ("group 1") or "cluster".
	Object string `json:"object"`
	// Message is the human-readable text.
	Message string `json:"message"`
}

// AtomicVisibilityNode is what one node reported for the database; the optional members are null when the node did not answer.
type AtomicVisibilityNode struct {
	NodeID       int32  `json:"nodeId"`
	ShardGroupID int32  `json:"shardGroupId"`
	ServerID     string `json:"serverId"`
	// Role is primary or standby.
	Role      string `json:"role"`
	Reachable bool   `json:"reachable"`
	// Version is the version of kingres_shard on the node.
	Version *string `json:"version"`
	// Mode is the mode the node runs the database in.
	Mode      *string `json:"mode"`
	Recording *bool   `json:"recording"`
	Kill      *bool   `json:"kill"`
	// GroupReady and ReadySeconds are the readiness of the group (av_state) and for how long it has been ready.
	GroupReady   *bool    `json:"groupReady"`
	ReadySeconds *float64 `json:"readySeconds"`
	// ClusterReady is the cluster state that was pushed to the node; SettingsMatch says that its settings hash equals the expected one.
	ClusterReady  *bool `json:"clusterReady"`
	SettingsMatch *bool `json:"settingsMatch"`
	// DtxWindowAction is count or rollback.
	DtxWindowAction *string `json:"dtxWindowAction"`
	Young           *bool   `json:"young"`
	ClockAnomaly    *bool   `json:"clockAnomaly"`
	// Detail says why the node did not answer.
	Detail *string `json:"detail"`
}

// AtomicVisibilityBlocking names the first group and node that keep covered statements from reading, with the reason.
type AtomicVisibilityBlocking struct {
	ShardGroupID *int32  `json:"shardGroupId"`
	NodeID       *int32  `json:"nodeId"`
	ServerID     *string `json:"serverId"`
	// Reason is notReady, clusterNotReady, settingsDiffer, young, clockAnomaly, notRecording, unreachable or unsupported.
	Reason  string `json:"reason"`
	Message string `json:"message"`
}

// AtomicVisibilitySettings are the effective settings of the feature (durations in milliseconds).
type AtomicVisibilitySettings struct {
	DtxWindowMs          int64                    `json:"dtxWindowMs"`
	DtxWindowAction      string                   `json:"dtxWindowAction"`
	SlopMs               int64                    `json:"slopMs"`
	WtMs                 int64                    `json:"wtMs"`
	WaitTimeoutMs        int64                    `json:"waitTimeoutMs"`
	MaxRounds            int32                    `json:"maxRounds"`
	YoungWaitMs          int64                    `json:"youngWaitMs"`
	MemberRetentionMs    int64                    `json:"memberRetentionMs"`
	MemberMaxRows        int64                    `json:"memberMaxRows"`
	MaxParts             int32                    `json:"maxParts"`
	AvoidRepartition     bool                     `json:"avoidRepartition"`
	Strict               bool                     `json:"strict"`
	ExpectedSettingsHash string                   `json:"expectedSettingsHash"`
	SettingsValid        bool                     `json:"settingsValid"`
	SettingsProblems     []AtomicVisibilityReason `json:"settingsProblems"`
}

// AtomicVisibilityMetric is one metric of the nodes summed over the cluster (counters since each node's start).
type AtomicVisibilityMetric struct {
	Name   string            `json:"name"`
	Labels map[string]string `json:"labels"`
	Value  float64           `json:"value"`
}

// AtomicVisibilityKill is the state of the cluster-wide kill switch.
type AtomicVisibilityKill struct {
	Active bool    `json:"active"`
	Since  *Time   `json:"since"`
	By     *string `json:"by"`
	// PendingServerIds are the servers that have not applied the state yet (the keeper repeats it until they have).
	PendingServerIds []string `json:"pendingServerIds"`
}

// AtomicVisibilitySwitch says what the next stage would need now.
type AtomicVisibilitySwitch struct {
	// NextMode is the next stage up, null in enforce.
	NextMode *string `json:"nextMode"`
	// Allowed is true when the request for the next stage would be accepted now.
	Allowed bool                     `json:"allowed"`
	Reasons []AtomicVisibilityReason `json:"reasons"`
}

// AtomicVisibility is the response of GET /databases/{databaseName}/atomic-visibility.
type AtomicVisibility struct {
	Database string `json:"database"`
	// Mode is off, record, observe or enforce; Scope is autocommit or statements.
	Mode  string `json:"mode"`
	Scope string `json:"scope"`
	// Supported is true when every primary has the objects that atomic visibility needs (no version number is compared).
	Supported bool `json:"supported"`
	// Kill is the kill switch (cluster-wide).
	Kill AtomicVisibilityKill `json:"kill"`
	// ClusterReady is the state of the cluster readiness keeper and GapReason the reason it is not ready (null when it is).
	ClusterReady bool                      `json:"clusterReady"`
	GapReason    *string                   `json:"gapReason"`
	Blocking     *AtomicVisibilityBlocking `json:"blocking"`
	Nodes        []AtomicVisibilityNode    `json:"nodes"`
	Settings     AtomicVisibilitySettings  `json:"settings"`
	Metrics      []AtomicVisibilityMetric  `json:"metrics"`
	Switch       AtomicVisibilitySwitch    `json:"switch"`
	// TaskID is the unfinished mode task of the database, null when none.
	TaskID *int64 `json:"taskId"`
	// Partial is true when some nodes did not answer (the nodes list says which).
	Partial bool `json:"partial"`
}

// SetAtomicVisibilityRequest is the body of PUT /databases/{databaseName}/atomic-visibility.
type SetAtomicVisibilityRequest struct {
	// Mode is off, record, observe or enforce. Going up is one stage at a time; going down may skip stages.
	Mode string `json:"mode"`
	// Scope is autocommit (default) or statements; statements needs enforce.
	Scope *string `json:"scope,omitempty"`
}
