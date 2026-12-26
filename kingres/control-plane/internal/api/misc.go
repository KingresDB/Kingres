// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package api

// ReplicationMember is one instance of a shard group in the topology.
type ReplicationMember struct {
	// InstanceID is the instance identifier.
	InstanceID int32 `json:"instanceId"`
	// ServerID is the server the instance runs on.
	ServerID string `json:"serverId"`
	// Role is primary or standby.
	Role string `json:"role"`
	// State is the process state.
	State string `json:"state"`
	// Port is the PostgreSQL port.
	Port int `json:"port"`
	// Timeline is the PostgreSQL timeline id.
	Timeline int `json:"timeline"`
	// SyncState is the synchronous state; null for a primary.
	SyncState *string `json:"syncState"`
	// LagBytes is the WAL bytes behind the primary; null for a primary.
	LagBytes *int64 `json:"lagBytes"`
	// LagSeconds is the replay lag; null for a primary.
	LagSeconds *float64 `json:"lagSeconds"`
	// IsOnPreferredServer tells whether a primary is on its home server.
	IsOnPreferredServer bool `json:"isOnPreferredServer"`
}

// ReplicationSlot is a replication slot on a primary.
type ReplicationSlot struct {
	// Name is the slot name.
	Name string `json:"name"`
	// Type is physical or logical.
	Type string `json:"type"`
	// Active tells whether a consumer is connected.
	Active bool `json:"active"`
	// InstanceID owns the slot.
	InstanceID int32 `json:"instanceId"`
	// RetainedWalBytes is the WAL retained for the slot.
	RetainedWalBytes int64 `json:"retainedWalBytes"`
}

// ShardGroup is a shard group with its replication state.
type ShardGroup struct {
	// ID is the shard group identifier.
	ID int32 `json:"id"`
	// IsMapGroup tells whether this is the map group.
	IsMapGroup bool `json:"isMapGroup"`
	// PreferredPrimaryServerID is the home server.
	PreferredPrimaryServerID string `json:"preferredPrimaryServerId"`
	// Health is healthy, degraded or unavailable.
	Health string `json:"health"`
	// Primary is the current primary; null when none.
	Primary *ReplicationMember `json:"primary"`
	// Standbys are the standbys.
	Standbys []ReplicationMember `json:"standbys"`
	// Slots are the replication slots on the primary.
	Slots []ReplicationSlot `json:"slots"`
	// Lease is the group lease as the answering server knows it (contract 0.7.0,
	// optional): who holds it and whether this server holds, lost or granted it.
	Lease *GroupLease `json:"lease,omitempty"`
	// Failover is whether a failover of the group would be possible now (contract 0.10.0, optional).
	Failover *FailoverReadiness `json:"failover,omitempty"`
}

// ReplicationTopology is the replication state of the cluster.
type ReplicationTopology struct {
	// GeneratedAt is when the topology was read.
	GeneratedAt Time `json:"generatedAt"`
	// Groups are all shard groups including the map group.
	Groups []ShardGroup `json:"groups"`
}

// TaskStep is one step of a task.
type TaskStep struct {
	// Name is the step name.
	Name string `json:"name"`
	// State is pending, running, done, failed or skipped.
	State string `json:"state"`
	// Detail is extra information.
	Detail *string `json:"detail"`
	// ItemsDone is the items completed.
	ItemsDone *int `json:"itemsDone"`
	// ItemsTotal is the items in total.
	ItemsTotal *int `json:"itemsTotal"`
	// StartedAt is when the step started.
	StartedAt *Time `json:"startedAt"`
	// FinishedAt is when the step ended.
	FinishedAt *Time `json:"finishedAt"`
}

// TaskProgress is the progress of a task.
type TaskProgress struct {
	// Percent is the overall progress.
	Percent float64 `json:"percent"`
	// CurrentStep is the name of the running step.
	CurrentStep *string `json:"currentStep"`
	// Steps are the steps in execution order.
	Steps []TaskStep `json:"steps"`
}

// TaskError says why a task failed.
type TaskError struct {
	// Code is the machine-readable reason.
	Code string `json:"code"`
	// Message is the human-readable explanation.
	Message string `json:"message"`
	// Step is the step that failed.
	Step *string `json:"step,omitempty"`
	// Retryable tells whether trying again may succeed.
	Retryable *bool `json:"retryable,omitempty"`
}

// TaskSubject is the resource a task works on.
type TaskSubject struct {
	// Type is the resource type.
	Type string `json:"type"`
	// ID is the resource identifier.
	ID string `json:"id"`
}

// Task is a durable long-running operation.
type Task struct {
	// ID is the task identifier.
	ID int64 `json:"id"`
	// Kind is the task kind, for example database.create.
	Kind string `json:"kind"`
	// State is pending, running, paused, failed or done.
	State string `json:"state"`
	// Progress is the task progress.
	Progress TaskProgress `json:"progress"`
	// Error is set when the task failed.
	Error *TaskError `json:"error"`
	// Subject is the resource the task works on.
	Subject *TaskSubject `json:"subject"`
	// Detail is free text the running step recorded for the operator, for
	// example the server it waits for; null when there is none.
	Detail *string `json:"detail"`
	// Cancellable tells whether cancel is accepted now.
	Cancellable bool `json:"cancellable"`
	// CreatedAt is the creation time.
	CreatedAt Time `json:"createdAt"`
	// UpdatedAt is the last change.
	UpdatedAt Time `json:"updatedAt"`
	// CreatedBy is the role that started the task.
	CreatedBy string `json:"createdBy"`
}

// TaskPage is a page of tasks.
type TaskPage struct {
	// Items are the tasks, newest first.
	Items []Task `json:"items"`
	// NextCursor is null on the last page.
	NextCursor *string `json:"nextCursor"`
}

// Role is a PostgreSQL role.
type Role struct {
	// Name is the role name.
	Name string `json:"name"`
	// CanLogin is the LOGIN attribute.
	CanLogin bool `json:"canLogin"`
	// IsSuperuser is the SUPERUSER attribute.
	IsSuperuser bool `json:"isSuperuser"`
	// CanCreateDatabase is the CREATEDB attribute.
	CanCreateDatabase bool `json:"canCreateDatabase"`
	// CanCreateRole is the CREATEROLE attribute.
	CanCreateRole bool `json:"canCreateRole"`
	// ConnectionLimit is the connection limit; -1 is unlimited.
	ConnectionLimit int `json:"connectionLimit"`
	// ValidUntil is the password expiry.
	ValidUntil *Time `json:"validUntil"`
	// MemberOf are ordinary roles this role belongs to.
	MemberOf []string `json:"memberOf"`
	// ClusterRoles are built-in cluster roles this role belongs to.
	ClusterRoles []string `json:"clusterRoles"`
	// ExternalAuth is true for a role that can log in and has no password verifier (contract 0.40.0).
	ExternalAuth bool `json:"externalAuth"`
}

// RolePage is a page of roles.
type RolePage struct {
	// Items are the roles ordered by name.
	Items []Role `json:"items"`
	// NextCursor is null on the last page.
	NextCursor *string `json:"nextCursor"`
}

// Grant is the privileges of a role on one object.
type Grant struct {
	// Grantee holds the privileges.
	Grantee string `json:"grantee"`
	// Level is database, schema or table.
	Level string `json:"level"`
	// Database is the database.
	Database string `json:"database"`
	// Schema is null at database level.
	Schema *string `json:"schema"`
	// Table is null at database and schema level.
	Table *string `json:"table"`
	// Privileges are the privileges held.
	Privileges []string `json:"privileges"`
}

// GrantPage is a page of grants.
type GrantPage struct {
	// Items are the grants.
	Items []Grant `json:"items"`
	// NextCursor is null on the last page.
	NextCursor *string `json:"nextCursor"`
}

// AuditEvent is one audit log entry.
type AuditEvent struct {
	// ID is the monotonic event identifier.
	ID int64 `json:"id"`
	// Timestamp is when the action happened.
	Timestamp Time `json:"timestamp"`
	// Actor is the role that performed it, or system.
	Actor string `json:"actor"`
	// ActorAddress is the client IP address.
	ActorAddress string `json:"actorAddress,omitempty"`
	// Source is panel, cli, rest or system.
	Source string `json:"source"`
	// Action is the action name.
	Action string `json:"action"`
	// ResourceType is the type of the affected resource.
	ResourceType string `json:"resourceType,omitempty"`
	// ResourceID identifies the affected resource.
	ResourceID string `json:"resourceId,omitempty"`
	// Outcome is success, failure or denied.
	Outcome string `json:"outcome"`
	// TaskID is the task started by the action.
	TaskID *int64 `json:"taskId"`
	// RequestID is the request identifier.
	RequestID string `json:"requestId,omitempty"`
	// Details is action-specific data; secrets are never recorded.
	Details map[string]any `json:"details,omitempty"`
	// ServerID is the server whose audit log holds the event (contract 0.6.0, optional).
	ServerID *string `json:"serverId,omitempty"`
}

// AuditPage is a page of audit events.
type AuditPage struct {
	// Items are the events, newest first.
	Items []AuditEvent `json:"items"`
	// NextCursor is null on the last page.
	NextCursor *string `json:"nextCursor"`
	// Partial and MissingServers (contract 0.6.0): the servers that did not answer.
	Partial        bool            `json:"partial"`
	MissingServers []MissingServer `json:"missingServers,omitempty"`
}

// AutoFailoverSettings are the auto-failover cluster settings.
type AutoFailoverSettings struct {
	// Enabled tells whether failed servers fail over automatically.
	Enabled bool `json:"enabled"`
	// TimeoutSeconds is the time without heartbeat before failover.
	TimeoutSeconds int `json:"timeoutSeconds"`
	// MaxCount is the maximum automatic failovers.
	MaxCount int `json:"maxCount"`
	// EventsSinceReset is the automatic failovers since the last reset.
	EventsSinceReset int `json:"eventsSinceReset"`
}

// RebalanceSettings are the rebalance defaults.
type RebalanceSettings struct {
	// MaxConcurrentMoves is the default number of concurrent bucket moves.
	MaxConcurrentMoves int `json:"maxConcurrentMoves"`
	// The members below are added in contract 0.15.0 (optional in a request, always present in an answer).
	// Strategy is the default strategy: byBucketCount or byDiskSize.
	Strategy string `json:"strategy,omitempty"`
	// Threshold is the default threshold; null takes the strategy's own (0, or 0.1 by disk size).
	Threshold *float64 `json:"threshold"`
	// MaxMovesPerServer is the limit of moves that involve one server (default 2).
	MaxMovesPerServer int `json:"maxMovesPerServer,omitempty"`
	// MaxMoveAttempts is how often a failed move is tried in one run (default 3).
	MaxMoveAttempts int `json:"maxMoveAttempts,omitempty"`
	// MaxDiskUsedFraction is the share of a data volume a move may fill (default 0.85).
	MaxDiskUsedFraction float64 `json:"maxDiskUsedFraction,omitempty"`
	// MaxStandbyLagBytes is the lag of a standby above which a group counts as degraded (default 64 MiB).
	MaxStandbyLagBytes int64 `json:"maxStandbyLagBytes,omitempty"`
	// Automatic is the automatic mode, off by default (contract 0.15.0).
	Automatic *AutomaticSettings `json:"automatic,omitempty"`
}

// RestartState is the pending-restart part of the cluster settings.
type RestartState struct {
	// Required is true while a server must restart.
	Required bool `json:"required"`
	// ServerIDs are the servers that need a restart.
	ServerIDs []string `json:"serverIds"`
}

// ClusterSettings are the cluster-wide settings.
type ClusterSettings struct {
	// DefaultReplicaCount is the number of standbys per shard group.
	DefaultReplicaCount int `json:"defaultReplicaCount"`
	// DefaultDurability is async, sync or syncApply.
	DefaultDurability string `json:"defaultDurability"`
	// AutoFailover are the auto-failover settings.
	AutoFailover AutoFailoverSettings `json:"autoFailover"`
	// Rebalance are the rebalance defaults.
	Rebalance RebalanceSettings `json:"rebalance"`
	// Features are the engine feature flags.
	Features FeatureFlags `json:"features"`
	// Restart is the pending restart state.
	Restart RestartState `json:"restart"`
	// Clock holds the clock settings (contract 0.8.0).
	Clock *ClockSettings `json:"clock,omitempty"`
	// Analytics holds the settings of the analytics (contract 0.17.0).
	Analytics *AnalyticsSettings `json:"analytics,omitempty"`
	// DataTransfer holds the settings of the table export and import (contract 0.19.0).
	DataTransfer *DataTransferSettings `json:"dataTransfer,omitempty"`
	// LiveTransfer holds the settings of the live transfer of a database (contract 0.52.0).
	LiveTransfer *LiveTransferSettings `json:"liveTransfer,omitempty"`
	// Cdc holds the settings of change data capture (contract 0.55.0): the nested document of internal/cdcsettings.
	Cdc map[string]any `json:"cdc,omitempty"`
	// Warnings are things the administrator should know about the settings as they are (read only; absent when there is none). None refuses a change.
	Warnings []string `json:"warnings,omitempty"`
}

// AnalyticsSettings are the analytics settings of the cluster.
type AnalyticsSettings struct {
	// AllowNonSuperuserOwners allows conversions and policy runs for tables whose owner is not a superuser (default false).
	//
	// Deprecated: it trusts every role; TrustedOwners is the narrower way.
	AllowNonSuperuserOwners bool `json:"allowNonSuperuserOwners"`
	// TrustedOwners are the roles whose tables the analytics operations may touch, sorted, never nil (empty by default).
	TrustedOwners []string `json:"trustedOwners"`
	// TrustedOwnersInfo describes each listed role (read only; filled by the handler).
	TrustedOwnersInfo []TrustedOwnerInfo `json:"trustedOwnersInfo,omitempty"`
	// TrustedOwnersWarnings (the answer of a change only) lists the servers that could not be read or have no such role, where the added role is not bound.
	TrustedOwnersWarnings []string `json:"trustedOwnersWarnings,omitempty"`
}

// TrustedOwnerInfo says what is true of a listed role now. Identity is ok, renamed, missing, changed or pending.
type TrustedOwnerInfo struct {
	Name        string   `json:"name"`
	Exists      bool     `json:"exists"`
	CanLogin    bool     `json:"canLogin"`
	Identity    string   `json:"identity"`
	Members     []string `json:"members"`
	MembersMore bool     `json:"membersMore,omitempty"`
	// BoundGroups is the identity that is bound for each server group (group key to role OID).
	BoundGroups map[string]uint32 `json:"boundGroups,omitempty"`
}

// AnalyticsSettingsUpdate is the analytics member of a settings update: the switch, the list of trusted owners, or both.
type AnalyticsSettingsUpdate struct {
	AllowNonSuperuserOwners *bool                `json:"allowNonSuperuserOwners,omitempty"`
	TrustedOwners           *TrustedOwnersUpdate `json:"trustedOwners,omitempty"`
}

// TrustedOwnersUpdate adds and removes entries of the list of trusted table owners (add and remove, never a replacement list).
type TrustedOwnersUpdate struct {
	Add            []string `json:"add,omitempty"`
	Remove         []string `json:"remove,omitempty"`
	AllowGroupRole bool     `json:"allowGroupRole,omitempty"`
	// ConfirmDifferences names added roles whose attributes or memberships differ between the server groups; the administrator checked them and wants them bound.
	ConfirmDifferences []string `json:"confirmDifferences,omitempty"`
}

// DataTransferSettings are the cluster settings of the data transfer (contract 0.19.0).
type DataTransferSettings struct {
	// Enabled is false until an administrator turns the data transfer on.
	Enabled bool `json:"enabled"`
	// RetentionHours is how long an export file is kept by default.
	RetentionHours int `json:"retentionHours"`
	// MaxFileBytes is the largest staged file.
	MaxFileBytes int64 `json:"maxFileBytes"`
	// StagingQuotaBytes is the sum of the reservations of the staging area.
	StagingQuotaBytes int64 `json:"stagingQuotaBytes"`
	// MaxConcurrent is the number of transfers running at once in the cluster.
	MaxConcurrent int `json:"maxConcurrent"`
	// MaxAtomicBytes is the largest decompressed file that one import of this server accepts (a flag of the server); read only.
	MaxAtomicBytes int64 `json:"maxAtomicBytes,omitempty"`
}

// ClockSettings are the clock settings of the cluster.
type ClockSettings struct {
	// MaxDifferenceMs is the threshold of the alert clockDifference.
	MaxDifferenceMs int `json:"maxDifferenceMs"`
}

// LedgerChainStatus is the status of one ledger chain.
type LedgerChainStatus struct {
	// ShardGroupID owns the chain.
	ShardGroupID int32 `json:"shardGroupId"`
	// LatestBlockHeight is null before the first block.
	LatestBlockHeight *int64 `json:"latestBlockHeight"`
	// LatestBlockHash is the hash of the latest block.
	LatestBlockHash *string `json:"latestBlockHash"`
	// LatestBlockAt is the time of the latest block.
	LatestBlockAt *Time `json:"latestBlockAt"`
	// LastVerifiedBlockHeight is the highest verified height.
	LastVerifiedBlockHeight *int64 `json:"lastVerifiedBlockHeight"`
	// VerificationState is never, running, passed or failed; null when not
	// available.
	VerificationState *string `json:"verificationState"`
}

// LedgerStatus is the ledger status of a database.
type LedgerStatus struct {
	// DatabaseName is the database.
	DatabaseName string `json:"databaseName"`
	// Mode is off, optIn, appendOnly or updatable.
	Mode *string `json:"mode"`
	// DigestIntervalSeconds is the automatic digest interval.
	DigestIntervalSeconds *int `json:"digestIntervalSeconds"`
	// VerificationState is never, running, passed or failed; null when not
	// available.
	VerificationState *string `json:"verificationState"`
	// LastVerifiedAt is when the last verification finished.
	LastVerifiedAt *Time `json:"lastVerifiedAt"`
	// LedgerTableCount is the number of ledger tables.
	LedgerTableCount *int `json:"ledgerTableCount"`
	// Complete and UncoveredShardGroupIDs (contract 0.7.0): chains holds the chain of the shard
	// group of the answering server; the other shard groups of the database are listed here.
	Complete               bool    `json:"complete"`
	UncoveredShardGroupIDs []int32 `json:"uncoveredShardGroupIds"`
	// Chains has one entry per chain.
	Chains []LedgerChainStatus `json:"chains"`
	// Publication and Anchoring (contract 0.11.0, filled from 0.54.0): the publication of this database's logs and the anchoring of its aggregate; nil when this server
	// cannot read them (the console then says that it does not report them).
	Publication *LedgerStatusPublication `json:"publication,omitempty"`
	Anchoring   *LedgerStatusAnchoring   `json:"anchoring,omitempty"`
}

// LedgerStatusList is the response of GET /ledger/status.
type LedgerStatusList struct {
	// Items are the statuses.
	Items []LedgerStatus `json:"items"`
}

// LedgerBlock is a ledger block header.
type LedgerBlock struct {
	// ShardGroupID is the chain the block belongs to.
	ShardGroupID int32 `json:"shardGroupId"`
	// Height is the block height.
	Height int64 `json:"height"`
	// PrevHash is null for the first block.
	PrevHash *string `json:"prevHash"`
	// TxMerkleRoot is the Merkle root of the transactions.
	TxMerkleRoot string `json:"txMerkleRoot"`
	// BlockHash is the block hash.
	BlockHash string `json:"blockHash"`
	// Timestamp is when the block was closed.
	Timestamp Time `json:"timestamp"`
	// HashVersion is the canonical hash format version.
	HashVersion int `json:"hashVersion"`
	// TransactionCount is the transactions in the block.
	TransactionCount int `json:"transactionCount"`
	// Signed tells whether the block carries a signature.
	Signed bool `json:"signed"`
}

// LedgerBlockPage is a page of blocks.
type LedgerBlockPage struct {
	// Items are the blocks, highest first.
	Items []LedgerBlock `json:"items"`
	// NextCursor is null on the last page.
	NextCursor *string `json:"nextCursor"`
}

// GroupLease is the lease of a shard group (contract 0.7.0): the server that
// holds it and its state at the server that answers. State is held (the answering
// server holds it), lost (it ran the primary and could not renew), granted (it
// granted the lease to Holder) or none. Enforced says that losing the lease stops
// the instance (the group has a standby); since 0.56.0 it is the answer of the server that runs the primary, named in EnforcedBy.
type GroupLease struct {
	// Holder is null when State is none (contract 0.9.0).
	Holder          *string `json:"holder"`
	State           string  `json:"state"`
	RemainingMillis *int64  `json:"remainingMillis,omitempty"`
	Enforced        bool    `json:"enforced"`
	// EnforcedBy is the server whose answer Enforced is: the server that runs the primary of the group (contract 0.56.0).
	// null when that server could not be asked, then Enforced is false and means "not known".
	EnforcedBy *string `json:"enforcedBy"`
	// OldPrimaryRefused says that an old primary of the group that comes back stays stopped (contract 0.61.0, ADR 0091); absent when the
	// server that runs the primary could not be asked. OldPrimaryWaitsFor names, while it is false, the servers it waits for.
	OldPrimaryRefused  *bool    `json:"oldPrimaryRefused,omitempty"`
	OldPrimaryWaitsFor []string `json:"oldPrimaryWaitsFor,omitempty"`
}

// FailoverBlocker is why a failover cannot proceed as asked.
type FailoverBlocker struct {
	// Code is the problem code the request would get, or failoverNeedsDecision.
	Code string `json:"code"`
	// ShardGroupID is the group the blocker is about; null for the cluster.
	ShardGroupID *int32 `json:"shardGroupId"`
	// Message is the blocker in words.
	Message string `json:"message"`
}

// FailoverReadiness is whether a failover of a group would be possible now (contract 0.10.0, ShardGroup.failover).
type FailoverReadiness struct {
	// Possible says whether a failover of the group could start now.
	Possible bool `json:"possible"`
	// CandidateServerID is the server of the standby that would be promoted; null when there is none.
	CandidateServerID *string `json:"candidateServerId"`
	// DataLossVerdict is none, asyncOnly, possible or unknown; null when there is no candidate.
	DataLossVerdict *string `json:"dataLossVerdict"`
	// Blockers are what stands in the way; empty when the failover is possible.
	Blockers []FailoverBlocker `json:"blockers"`
	// CheckedAt is when the topology it is computed from was read.
	CheckedAt Time `json:"checkedAt"`
}

// LedgerStatusPublication is the publication member of LedgerStatus.
type LedgerStatusPublication struct {
	Enabled          bool   `json:"enabled"`
	LastCheckpointAt *Time  `json:"lastCheckpointAt"`
	State            string `json:"state"`
}

// LedgerStatusAnchoring is the anchoring member of LedgerStatus.
type LedgerStatusAnchoring struct {
	Targets          int    `json:"targets"`
	NewestAnchoredAt *Time  `json:"newestAnchoredAt"`
	State            string `json:"state"`
}
