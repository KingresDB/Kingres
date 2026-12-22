// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package problem implements the error model of the REST API: RFC 9457
// "problem details" documents served as application/problem+json, exactly as
// the Problem schema of the contract defines them.
//
// Every error response of the server is produced by Write; handlers return a
// *Problem (which implements error) and never format error bodies themselves.
package problem

import (
	"encoding/json"
	"net/http"
	"strconv"
)

// MediaType is the content type of every error response.
const MediaType = "application/problem+json"

// typeBase is the prefix of the "type" URIs used by the contract examples.
const typeBase = "https://kingresdb.dev/problems/"

// Code is a value of the ProblemCode enum of the contract.
type Code string

// The problem codes of the contract (schema ProblemCode).
const (
	BadRequest             Code = "bad_request"
	ValidationFailed       Code = "validation_failed"
	Unauthenticated        Code = "unauthenticated"
	InvalidCredentials     Code = "invalid_credentials"
	SessionExpired         Code = "session_expired"
	CSRFTokenInvalid       Code = "csrf_token_invalid"
	Forbidden              Code = "forbidden"
	SetupTokenInvalid      Code = "setup_token_invalid"
	NotFound               Code = "not_found"
	MethodNotAllowed       Code = "method_not_allowed"
	Conflict               Code = "conflict"
	AlreadyExists          Code = "already_exists"
	ImmutableField         Code = "immutable_field"
	RebalanceInProgress    Code = "rebalance_in_progress"
	OperationInProgress    Code = "operation_in_progress"
	TaskNotCancellable     Code = "task_not_cancellable"
	LastAdmin              Code = "last_admin"
	ServerOwnsBuckets      Code = "server_owns_buckets"
	ServerHostsMapGroup    Code = "server_hosts_map_group"
	LastServer             Code = "last_server"
	RoleInUse              Code = "role_in_use"
	OptimisticLockFail     Code = "optimistic_lock_failed"
	NoReplicaAvailable     Code = "no_replica_available"
	InstanceAlreadyRunning Code = "instance_already_running"
	InstanceAlreadyStopped Code = "instance_already_stopped"
	SystemDatabaseStopped  Code = "system_database_stopped"
	LedgerEntryPending     Code = "ledger_entry_pending"
	QuorumUnavailable      Code = "quorum_unavailable"
	ServerGroupNotEmpty    Code = "server_group_not_empty"
	Unprocessable          Code = "unprocessable"
	SQLError               Code = "sql_error"
	UnsupportedOp          Code = "unsupported_operation"
	NodeStateInvalid       Code = "node_state_invalid"
	NodeUninitialized      Code = "node_uninitialized"
	MapGroupUnavailable    Code = "map_group_unavailable"
	LeaderUnavailable      Code = "leader_unavailable"
	RateLimited            Code = "rate_limited"
	ServiceUnavailable     Code = "service_unavailable"
	// WorkbenchBusy (429) was added in contract 0.7.0: too many statements run on this server.
	WorkbenchBusy Code = "workbench_busy"
	InternalError Code = "internal_error"
	// CertificateAuthorityUnavailable (503) and CertificateRevoked (409) were added in contract 0.5.0.
	CertificateAuthorityUnavailable Code = "certificate_authority_unavailable"
	CertificateRevoked              Code = "certificate_revoked"
	// InternalAPIDisabled (409) was added in contract 0.6.0: the server runs without its internal API.
	InternalAPIDisabled Code = "internal_api_disabled"
	// Added in contract 0.8.0 (configuration from the console).
	ConfigParameterUnknown Code = "config_parameter_unknown"
	ConfigParameterManaged Code = "config_parameter_managed"
	ConfigParameterRefused Code = "config_parameter_refused"
	ConfigLevelNotAllowed  Code = "config_level_not_allowed"
	ConfigValueBelowFloor  Code = "config_value_below_floor"
	ConfigChangeSuperseded Code = "config_change_superseded"
	ConfigRestartOrder     Code = "config_restart_order_conflict"
	NothingPending         Code = "nothing_pending"
	// Added in contract 0.9.0 (rebalancing): the reasons a rebalance does not start.
	NothingToRebalance  Code = "nothing_to_rebalance"
	RebalanceNotRunning Code = "rebalance_not_running"
	ClusterInconsistent Code = "cluster_inconsistent"
	VersionMismatch     Code = "version_mismatch"
	FailoverInProgress  Code = "failover_in_progress"
	GroupDegraded       Code = "group_degraded"
	InsufficientDisk    Code = "insufficient_disk"
	NoReceivingServer   Code = "no_receiving_server"
	// ReplicasCannotBeKept: a drain would leave fewer servers than the replica count needs (contract 0.15.0).
	ReplicasCannotBeKept Code = "replicas_cannot_be_kept"
	// Distributed schemas (contract 0.15.0).
	ShardingModeInUse      Code = "sharding_mode_in_use"
	SchemaNotDistributable Code = "schema_not_distributable"
	SchemaPinned           Code = "schema_pinned"
	SchemaMoveInProgress   Code = "schema_move_in_progress"
	// BucketBusy: the bucket has a move or a split in progress (contract 0.15.0).
	BucketBusy Code = "bucket_busy"
	// SplitUnsupported: a table of the colocation group cannot be split (contract 0.15.0).
	SplitUnsupported Code = "split_unsupported"
	// Added in contract 0.10.0 (failover).
	FailoverNeedsDecision Code = "failover_needs_decision"
	LeaseSettingsDiffer   Code = "lease_settings_differ"
	// Added in contract 0.11.0 (ledger phase 7).
	LedgerNotPublished Code = "ledger_not_published"
	OriginPrefixLocked Code = "origin_prefix_locked"
	SigningKeyMissing  Code = "signing_key_missing"
	LastSigningKey     Code = "last_signing_key"
	ChainNotDiverged   Code = "chain_not_diverged"
	// Added in contract 0.51.0 (witnesses of the ledger): the threshold, the maximum age or the assumed collusion do not make a policy that the
	// verifier accepts for the enabled witnesses (the threshold is not more than half of them, or 2k - n is not above f).
	LedgerWitnessPolicyInvalid Code = "ledger_witness_policy_invalid"
	// Added in contract 0.51.0: a new epoch of the aggregate log cannot be started (no witness, no witness holds a checkpoint, the head is not held by
	// enough of them, or no witness accepted the closing statement); the detail says which and nothing was changed.
	LedgerEpochRefused Code = "ledger_epoch_refused"
	// Added in contract 0.14.0 (the table lifecycle): the table cannot take the requested change; Blockers says why.
	TableNotEligible Code = "table_not_eligible"
	// Added in contract 0.17.0 (phase 12): the extensions of the analytics, the storage format and the time-partitioning policy.
	ExtensionUnavailable     Code = "extension_unavailable"
	ExtensionVersionMismatch Code = "extension_version_mismatch"
	SketchHashMismatch       Code = "sketch_hash_mismatch"
	ExtensionMissing         Code = "extension_missing"
	// Phase 15 (contract 0.35.0): extension management.
	ExtensionNotListed       Code = "extension_not_listed"
	ExtensionRefused         Code = "extension_refused"
	ServerRequirementMissing Code = "server_requirement_missing"
	ExtensionHasDependents   Code = "extension_has_dependents"
	FeatureLocked            Code = "feature_locked"
	PreloadRolledBack        Code = "preload_rolled_back"
	// Added in contract 0.50.0 (phase 23, clone and snapshot).
	CloneSnapshotDisabled      Code = "clone_snapshot_disabled"
	SourceBusy                 Code = "source_busy"
	DatabaseTaskRunning        Code = "database_task_running"
	DatabaseClosed             Code = "database_closed"
	ClosureTaskRunning         Code = "closure_task_running"
	ClosureDeadline            Code = "closure_deadline"
	PlanChanged                Code = "plan_changed"
	SharedBlocksRequired       Code = "shared_blocks_required"
	ServersMixedVersions       Code = "servers_mixed_versions"
	InDoubtTransactions        Code = "in_doubt_transactions"
	LayoutChanged              Code = "layout_changed"
	ServerUnreachable          Code = "server_unreachable"
	SyncApplyInUse             Code = "sync_apply_in_use"
	LedgerInUse                Code = "ledger_in_use"
	ExtensionVersionRequired   Code = "extension_version_required"
	StandbyReplayTooLong       Code = "standby_replay_too_long"
	CopySpeedNotMeasured       Code = "copy_speed_not_measured"
	TablespaceInUse            Code = "tablespace_in_use"
	TruncateTriggerPresent     Code = "truncate_trigger_present"
	SnapshotLimit              Code = "snapshot_limit"
	SnapshotNotReady           Code = "snapshot_not_ready"
	TopologyChanged            Code = "topology_changed"
	SettingsChanged            Code = "settings_changed"
	LogicalSlotsPresent        Code = "logical_slots_present"
	TableIsLedger              Code = "table_is_ledger"
	TableNotSupported          Code = "table_not_supported"
	TableHasCode               Code = "table_has_code"
	TableReferenced            Code = "table_referenced"
	TableChanged               Code = "table_changed"
	TableHasSnapshots          Code = "table_has_snapshots"
	RestoreViolatesConstraints Code = "restore_violates_constraints"
	RestoreCountMismatch       Code = "restore_count_mismatch"
	// The stored LDAP bind password (contract 0.40.0, phase 16).
	SecretGenerationMismatch Code = "secret_generation_mismatch"
	SecretInUse              Code = "secret_in_use"
	SecretServersUnavailable Code = "secret_servers_unavailable"
	ConversionRefused        Code = "conversion_refused"
	PartitionPolicyConflict  Code = "partition_policy_conflict"
	// Added in contract 0.19.0 (data transfer).
	DataTransferDisabled   Code = "data_transfer_disabled"
	InsecureTransport      Code = "insecure_transport"
	TransferQuotaExceeded  Code = "transfer_quota_exceeded"
	UploadIncomplete       Code = "upload_incomplete"
	UploadOffsetMismatch   Code = "upload_offset_mismatch"
	ChunkTooLarge          Code = "chunk_too_large"
	UploadChecksumMismatch Code = "upload_checksum_mismatch"
	ImportHeaderMismatch   Code = "import_header_mismatch"
	ImportLedgerPolicy     Code = "import_ledger_policy"
	ImportTooLarge         Code = "import_too_large"
	ImportEndMarker        Code = "import_end_marker"
	ExportUntrustedCode    Code = "export_untrusted_code"

	// Contract 0.29.0 (database export and archive validation).
	ExportNotReadable   Code = "export_not_readable"
	LargeObjectsPresent Code = "large_objects_present"
	SchemaUnrecognised  Code = "schema_unrecognised"
	ArchiveInvalid      Code = "archive_invalid"
	ArchiveIncompatible Code = "archive_incompatible"

	// Contract 0.30.0 (database import).
	ArchiveStatementRefused      Code = "archive_statement_refused"
	LedgerRestartNotAcknowledged Code = "ledger_restart_not_acknowledged"
	// Added in contract 0.51.0 (phase 8, atomic visibility): the refusals of a change of the mode of a database. The reasons are in Reasons.
	AVObjectsMissing    Code = "av_objects_missing"
	AVNodeUnreachable   Code = "av_node_unreachable"
	AVClusterNotReady   Code = "av_cluster_not_ready"
	AVSettingsDiffer    Code = "av_settings_differ"
	AVWindowAction      Code = "av_window_action"
	AVOverrunRecent     Code = "av_overrun_recent"
	AVPreparedTooOld    Code = "av_prepared_too_old"
	AVInvalidTransition Code = "av_invalid_transition"
	AVAckTimeout        Code = "av_ack_timeout"

	// The codes of backup and restore (contract 0.49.0, phase 22).
	BackupDisabled                    Code = "backup_disabled"
	BackupSettingConflict             Code = "backup_setting_conflict"
	RepositoryBelongsToAnotherCluster Code = "repository_belongs_to_another_cluster"
	RepositoryUnreachable             Code = "repository_unreachable"
	RepositoryOnDataDisk              Code = "repository_on_data_disk"
	ScheduleIntervalTooShort          Code = "schedule_interval_too_short"
	WalDeviceChoiceRequired           Code = "wal_device_choice_required"
	WalDeviceTooSmall                 Code = "wal_device_too_small"
	TargetNotAllowed                  Code = "target_not_allowed"
	ArchiveGap                        Code = "archive_gap"
	PlanStale                         Code = "plan_stale"
	RestoreInProgress                 Code = "restore_in_progress"
	NewNameExists                     Code = "new_name_exists"
	RepositoryInUse                   Code = "repository_in_use"
	ScratchNoRoom                     Code = "scratch_no_room"
	RestorePromoted                   Code = "restore_promoted"
	OlderGeneration                   Code = "older_generation"
	CredentialsMissing                Code = "credentials_missing"
	KeyCheckFailed                    Code = "key_check_failed"
	KeySheetUnchecked                 Code = "key_sheet_unchecked"
	RepositoryFull                    Code = "repository_full"
	BackupArchiveWaiting              Code = "backup_archive_waiting"
	EngineMajorMismatch               Code = "engine_major_mismatch"

	// Contract 0.52.0 (live transfer, phase 24).
	LiveTransferDisabled      Code = "live_transfer_disabled"
	TransferInProgress        Code = "transfer_in_progress"
	CredentialSealUnavailable Code = "credential_seal_unavailable"
	AddressRefused            Code = "address_refused"
	ConnectionInUse           Code = "connection_in_use"
	TransferConnectionFailed  Code = "transfer_connection_failed"
	PreflightFailed           Code = "preflight_failed"
	PreflightStale            Code = "preflight_stale"
	TargetUnreachable         Code = "target_unreachable"

	// Contract 0.55.0 (phase 25, change data capture).
	CdcDisabled              Code = "cdc_disabled"
	MirrorActive             Code = "mirror_active"
	SourceInUse              Code = "source_in_use"
	MirrorTargetsDatabase    Code = "mirror_targets_database"
	CutoverNotReady          Code = "cutover_not_ready"
	CutoverOpen              Code = "cutover_open"
	SettingsNotApplicable    Code = "settings_not_applicable"
	CutoverNotLevel          Code = "cutover_not_level"
	FinishCommitted          Code = "finish_committed"
	NotBlockedByTruncate     Code = "not_blocked_by_truncate"
	ResnapshotRequired       Code = "resnapshot_required"
	DriverChanged            Code = "driver_changed"
	PositionLost             Code = "position_lost"
	RestoreUnsafe            Code = "restore_unsafe"
	VerificationFailed       Code = "verification_failed"
	FkUnresolved             Code = "fk_unresolved"
	OwnerRoleInvalid         Code = "owner_role_invalid"
	SecretRebindRequired     Code = "secret_rebind_required"
	DurabilityAsync          Code = "durability_async"
	AckRequired              Code = "ack_required"
	PackageMissing           Code = "package_missing"
	DriverMissing            Code = "driver_missing"
	RunnerIncompatible       Code = "runner_incompatible"
	SourceNotReady           Code = "source_not_ready"
	SourceVersionUnsupported Code = "source_version_unsupported"
	TypeRefused              Code = "type_refused"
	TablesWithoutKey         Code = "tables_without_key"
	NameCollision            Code = "name_collision"
	SnapshotTooLong          Code = "snapshot_too_long"
	NotAvailableInContainer  Code = "not_available_in_container"
	RunnerUnavailable        Code = "runner_unavailable"
	// RunnerMemoryUnavailable is raised (0.6.0) by the start of a mirror of a Debezium kind and the test of such a source when the free memory of the leader's runner (the sidecar's cgroup on Kubernetes, MemAvailable on a host) does not hold one more runner.
	RunnerMemoryUnavailable Code = "runner_memory_unavailable"
	// Contract 0.55.0 (the incoming direction of the live transfer).
	TransferNotReady       Code = "transfer_not_ready"
	AcknowledgementMissing Code = "acknowledgement_missing"
	// Contract 0.41.0 (phase 20: Warm-up).
	WarmupDisabled                Code = "warmup_disabled"
	WarmupSettingConflict         Code = "warmup_setting_conflict"
	WarmBudgetExceeded            Code = "warm_budget_exceeded"
	TableNotWarmable              Code = "table_not_warmable"
	NewestNotSupported            Code = "newest_not_supported"
	PolicyBindingOK               Code = "policy_binding_ok"
	AdoptStale                    Code = "adopt_stale"
	TableNotFound                 Code = "table_not_found"
	RevisionConflict              Code = "revision_conflict"
	WarmupRunInProgress           Code = "warmup_run_in_progress"
	WarmupRunFinished             Code = "warmup_run_finished"
	WarmupNoTarget                Code = "warmup_no_target"
	ExtensionUntrusted            Code = "extension_untrusted"
	WarmupBusy                    Code = "warmup_busy"
	AdviceStale                   Code = "advice_stale"
	AdviceCannotFit               Code = "advice_cannot_fit"
	MemoryLoweringNotAcknowledged Code = "memory_lowering_not_acknowledged"
	MemoryOverridePresent         Code = "memory_override_present"
	MemorySharesPresent           Code = "memory_shares_present"
	MemoryChangeStaged            Code = "memory_change_staged"
	NothingStaged                 Code = "nothing_staged"
	PreloadWorkerSlots            Code = "preload_worker_slots"
	WalDirectoryUnusable          Code = "wal_directory_unusable"
	WalMoveSystemDatabase         Code = "wal_move_system_database"
	WalMoveSwitchoverRequired     Code = "wal_move_switchover_required"
	WalMoveInProgress             Code = "wal_move_in_progress"
	WarmupDatabaseOff             Code = "warmup_database_off"
	MemoryCeilingExceeded         Code = "memory_ceiling_exceeded"
	MemoryOvercommitted           Code = "memory_overcommitted"
	AutoPrewarmNotAvailable       Code = "autoprewarm_not_available"
	// Contract 0.39.0 (phase 19, upgrade of a cluster).
	ClusterUpgradeInProgress Code = "cluster_upgrade_in_progress"
	UpgradeInProgress        Code = "upgrade_in_progress"
	UpgradeBlocked           Code = "upgrade_blocked"
	UpgradeCheckUnavailable  Code = "upgrade_check_unavailable"
	UpgradeFetchUnavailable  Code = "upgrade_fetch_unavailable"
	UpgradeNotConsistent     Code = "upgrade_not_consistent"
	KeyWithdrawn             Code = "key_withdrawn"
	StatementInvalid         Code = "statement_invalid"
	UseCancelUpgrade         Code = "use_cancel_upgrade"
	UpgradeUploadOrder       Code = "upgrade_upload_order"
	// Contract 0.46.0 (issue 59, adoption of a database).
	AdoptionRefused Code = "adoption_refused"
	// Contract 0.54.0 (release 0.4.1): the password is right and the role has no cluster role.
	NoClusterRole Code = "no_cluster_role"
)

// FieldError is one entry of the "errors" extension (schema ValidationIssue).
type FieldError struct {
	// Field is a JSON Pointer to the invalid body property, or the name of an
	// invalid query or path parameter.
	Field string `json:"field"`
	// Message explains the problem.
	Message string `json:"message"`
	// Code is a short machine-readable reason such as "required".
	Code string `json:"code,omitempty"`
}

// Problem is an RFC 9457 problem details document (schema Problem). It is
// also an error, so handlers can return it.
type Problem struct {
	// Type identifies the problem type (URI reference).
	Type string `json:"type"`
	// Title is a short, constant summary of the problem type.
	Title string `json:"title"`
	// Status is the HTTP status code of the response.
	Status int `json:"status"`
	// Detail explains this occurrence.
	Detail string `json:"detail,omitempty"`
	// Instance is the path of the request that caused the problem.
	Instance string `json:"instance,omitempty"`
	// Code is the machine-readable code clients branch on.
	Code Code `json:"code"`
	// RequestID is the value of the X-Request-Id response header.
	RequestID string `json:"requestId,omitempty"`
	// Errors are field-level problems for validation_failed.
	Errors []FieldError `json:"errors,omitempty"`
	// SQLState is the PostgreSQL SQLSTATE for sql_error.
	SQLState string `json:"sqlState,omitempty"`
	// SQLPosition is the 1-based error position for sql_error.
	SQLPosition int `json:"sqlPosition,omitempty"`
	// ServerIDs are servers that can be opened instead (leader_unavailable).
	ServerIDs []string `json:"serverIds,omitempty"`
	// Plan is the plan of a failover request that needs a decision (failover_needs_decision; contract 0.12.0).
	Plan any `json:"plan,omitempty"`
	// Blockers are the lines of the report of the sharding extension that make a table not eligible (table_not_eligible; contract 0.14.0).
	Blockers any `json:"blockers,omitempty"`
	// Reasons are further reasons in the shape of Blockers (contract 0.19.0, optional).
	Reasons any `json:"reasons,omitempty"`
	// Instances are the figures of every instance for warm_budget_exceeded (contract 0.41.0).
	Instances any `json:"instances,omitempty"`
	// Checks are the refusing checks of the preflight of an adoption (adoption_refused; contract 0.46.0).
	Checks any `json:"checks,omitempty"`

	// retryAfter, when positive, is sent as a Retry-After header (seconds).
	retryAfter int
	// headers are extra response headers such as WWW-Authenticate or Allow.
	headers map[string]string
}

// Error implements error.
func (p *Problem) Error() string {
	if p.Detail != "" {
		return string(p.Code) + ": " + p.Detail
	}
	return string(p.Code) + ": " + p.Title
}

// specs maps each code to its HTTP status, title and type slug. The statuses
// follow the table in kingres/api/README.md.
var specs = map[Code]struct {
	status int
	title  string
	slug   string
}{
	BadRequest:                      {400, "Bad request", "bad-request"},
	ValidationFailed:                {400, "Validation failed", "validation-failed"},
	Unauthenticated:                 {401, "Authentication required", "unauthenticated"},
	InvalidCredentials:              {401, "Invalid credentials", "invalid-credentials"},
	SessionExpired:                  {401, "Session expired", "session-expired"},
	SetupTokenInvalid:               {401, "Setup token invalid", "setup-token-invalid"},
	CSRFTokenInvalid:                {403, "CSRF token invalid", "csrf-token-invalid"},
	Forbidden:                       {403, "Forbidden", "forbidden"},
	NotFound:                        {404, "Not found", "not-found"},
	MethodNotAllowed:                {405, "Method not allowed", "method-not-allowed"},
	Conflict:                        {409, "Conflict", "conflict"},
	AlreadyExists:                   {409, "Already exists", "already-exists"},
	ImmutableField:                  {409, "Immutable field", "immutable-field"},
	RebalanceInProgress:             {409, "Rebalance in progress", "rebalance-in-progress"},
	OperationInProgress:             {409, "Operation in progress", "operation-in-progress"},
	TaskNotCancellable:              {409, "Task not cancellable", "task-not-cancellable"},
	LastAdmin:                       {409, "Last administrator", "last-admin"},
	ServerOwnsBuckets:               {409, "Server owns buckets", "server-owns-buckets"},
	ServerHostsMapGroup:             {409, "Server hosts the map group", "server-hosts-map-group"},
	LastServer:                      {409, "Last server", "last-server"},
	RoleInUse:                       {409, "Role in use", "role-in-use"},
	OptimisticLockFail:              {409, "Optimistic lock failed", "optimistic-lock-failed"},
	NoReplicaAvailable:              {409, "No replica available", "no-replica-available"},
	InstanceAlreadyRunning:          {409, "Instance already running", "instance-already-running"},
	InstanceAlreadyStopped:          {409, "Instance already stopped", "instance-already-stopped"},
	SystemDatabaseStopped:           {503, "System database stopped", "system-database-stopped"},
	LedgerEntryPending:              {409, "Ledger entry pending", "ledger-entry-pending"},
	ServerGroupNotEmpty:             {409, "Server group not empty", "server-group-not-empty"},
	Unprocessable:                   {422, "Unprocessable request", "unprocessable"},
	SQLError:                        {422, "SQL error", "sql-error"},
	UnsupportedOp:                   {422, "Operation not supported yet", "unsupported-operation"},
	NodeStateInvalid:                {422, "Invalid node state", "node-state-invalid"},
	RateLimited:                     {429, "Too many requests", "rate-limited"},
	NodeUninitialized:               {503, "Node uninitialized", "node-uninitialized"},
	MapGroupUnavailable:             {503, "Map group unavailable", "map-group-unavailable"},
	LeaderUnavailable:               {503, "Leader unavailable", "leader-unavailable"},
	QuorumUnavailable:               {503, "Quorum unavailable", "quorum-unavailable"},
	ServiceUnavailable:              {503, "Service unavailable", "service-unavailable"},
	WorkbenchBusy:                   {429, "Too many statements", "workbench-busy"},
	InternalError:                   {500, "Internal error", "internal-error"},
	CertificateAuthorityUnavailable: {503, "Certificate authority unavailable", "certificate-authority-unavailable"},
	CertificateRevoked:              {409, "Certificate revoked", "certificate-revoked"},
	InternalAPIDisabled:             {409, "Internal API disabled", "internal-api-disabled"},
	ConfigParameterUnknown:          {404, "Unknown parameter", "config-parameter-unknown"},
	ConfigParameterManaged:          {422, "Managed parameter", "config-parameter-managed"},
	ConfigParameterRefused:          {422, "Refused parameter", "config-parameter-refused"},
	ConfigLevelNotAllowed:           {422, "Level not allowed", "config-level-not-allowed"},
	ConfigValueBelowFloor:           {422, "Value below the floor", "config-value-below-floor"},
	ConfigChangeSuperseded:          {409, "Change superseded", "config-change-superseded"},
	ConfigRestartOrder:              {409, "No safe restart order", "config-restart-order-conflict"},
	NothingPending:                  {409, "Nothing pending", "nothing-pending"},
	NothingToRebalance:              {409, "Nothing to rebalance", "nothing-to-rebalance"},
	RebalanceNotRunning:             {409, "No rebalance running", "rebalance-not-running"},
	ClusterInconsistent:             {409, "Cluster inconsistent", "cluster-inconsistent"},
	VersionMismatch:                 {409, "Version mismatch", "version-mismatch"},
	FailoverInProgress:              {409, "Failover in progress", "failover-in-progress"},
	GroupDegraded:                   {409, "Shard group degraded", "group-degraded"},
	InsufficientDisk:                {409, "Insufficient disk space", "insufficient-disk"},
	NoReceivingServer:               {409, "No receiving server", "no-receiving-server"},
	ReplicasCannotBeKept:            {409, "Replicas cannot be kept", "replicas-cannot-be-kept"},
	ShardingModeInUse:               {409, "Sharding mode in use", "sharding-mode-in-use"},
	SchemaNotDistributable:          {422, "Schema not distributable", "schema-not-distributable"},
	SchemaPinned:                    {409, "Schema pinned", "schema-pinned"},
	SchemaMoveInProgress:            {409, "Schema move in progress", "schema-move-in-progress"},
	BucketBusy:                      {409, "Bucket busy", "bucket-busy"},
	SplitUnsupported:                {422, "Split not supported", "split-unsupported"},
	FailoverNeedsDecision:           {409, "The failover needs a decision", "failover-needs-decision"},
	LeaseSettingsDiffer:             {409, "Lease settings differ", "lease-settings-differ"},
	LedgerNotPublished:              {409, "The ledger is not published", "ledger-not-published"},
	OriginPrefixLocked:              {409, "The origin prefix is locked", "origin-prefix-locked"},
	SigningKeyMissing:               {409, "No signing key", "signing-key-missing"},
	LastSigningKey:                  {409, "Last signing key", "last-signing-key"},
	ChainNotDiverged:                {409, "The chain is not diverged", "chain-not-diverged"},
	LedgerWitnessPolicyInvalid:      {422, "The witness policy is not valid", "ledger-witness-policy-invalid"},
	LedgerEpochRefused:              {409, "A new epoch of the aggregate log cannot be started", "ledger-epoch-refused"},
	TableNotEligible:                {422, "The table cannot take this change", "table-not-eligible"},
	ExtensionUnavailable:            {422, "The extension is not available", "extension-unavailable"},
	ExtensionVersionMismatch:        {409, "The extension versions differ", "extension-version-mismatch"},
	SketchHashMismatch:              {409, "The sketch hashes differ", "sketch-hash-mismatch"},
	ExtensionMissing:                {409, "An extension is missing", "extension-missing"},
	ExtensionNotListed:              {422, "The extension is not in the registry", "extension-not-listed"},
	ExtensionRefused:                {422, "The extension is refused", "extension-refused"},
	ServerRequirementMissing:        {409, "A server lacks a requirement", "server-requirement-missing"},
	ExtensionHasDependents:          {409, "Objects depend on the extension", "extension-has-dependents"},
	FeatureLocked:                   {409, "A feature is locked or in use", "feature-locked"},
	PreloadRolledBack:               {409, "The preload list was rolled back", "preload-rolled-back"},
	CloneSnapshotDisabled:           {403, "Clone and snapshot are switched off", "clone-snapshot-disabled"},
	SourceBusy:                      {409, "The database has a layout task", "source-busy"},
	DatabaseTaskRunning:             {409, "A task is running on the database", "database-task-running"},
	DatabaseClosed:                  {409, "The database is closed", "database-closed"},
	ClosureTaskRunning:              {409, "The task of the closure is still running", "closure-task-running"},
	ClosureDeadline:                 {409, "The closed time passed its limit", "closure-deadline"},
	PlanChanged:                     {409, "The plan changed", "plan-changed"},
	SharedBlocksRequired:            {409, "Shared blocks are required", "shared-blocks-required"},
	ServersMixedVersions:            {409, "The servers run different versions", "servers-mixed-versions"},
	InDoubtTransactions:             {409, "There are prepared transactions in doubt", "in-doubt-transactions"},
	LayoutChanged:                   {409, "The layout changed during the task", "layout-changed"},
	ServerUnreachable:               {409, "A server cannot be reached", "server-unreachable"},
	SyncApplyInUse:                  {409, "A database uses synchronous apply", "sync-apply-in-use"},
	LedgerInUse:                     {409, "The database has the ledger", "ledger-in-use"},
	ExtensionVersionRequired:        {409, "A newer extension version is required", "extension-version-required"},
	StandbyReplayTooLong:            {409, "A standby would replay the copy for too long", "standby-replay-too-long"},
	CopySpeedNotMeasured:            {409, "The copy speed is not measured yet", "copy-speed-not-measured"},
	TablespaceInUse:                 {409, "The database has objects in a tablespace", "tablespace-in-use"},
	TruncateTriggerPresent:          {409, "A table has a truncate trigger", "truncate-trigger-present"},
	SnapshotLimit:                   {409, "The snapshot limit is reached", "snapshot-limit"},
	SnapshotNotReady:                {409, "The snapshot is not ready", "snapshot-not-ready"},
	TopologyChanged:                 {409, "The servers are not the ones of the snapshot or the restore point", "topology-changed"},
	SettingsChanged:                 {409, "The settings changed since the snapshot", "settings-changed"},
	LogicalSlotsPresent:             {409, "Logical replication ties the database", "logical-slots-present"},
	TableIsLedger:                   {409, "The table is a ledger table", "table-is-ledger"},
	TableNotSupported:               {409, "The table is not supported", "table-not-supported"},
	TableHasCode:                    {409, "The table has code that would run", "table-has-code"},
	TableReferenced:                 {409, "The table is referenced", "table-referenced"},
	TableChanged:                    {409, "The table changed since the snapshot", "table-changed"},
	TableHasSnapshots:               {409, "The table has snapshots", "table-has-snapshots"},
	RestoreViolatesConstraints:      {409, "The snapshot violates the constraints", "restore-violates-constraints"},
	RestoreCountMismatch:            {409, "The restored count does not match", "restore-count-mismatch"},
	SecretGenerationMismatch:        {409, "The staged generation differs", "secret-generation-mismatch"},
	SecretInUse:                     {409, "The stored password is in use", "secret-in-use"},
	SecretServersUnavailable:        {409, "A server cannot take part", "secret-servers-unavailable"},
	ConversionRefused:               {409, "The storage format cannot be changed", "conversion-refused"},
	PartitionPolicyConflict:         {409, "The table cannot have this policy", "partition-policy-conflict"},
	DataTransferDisabled:            {403, "Data transfer is disabled", "data-transfer-disabled"},
	InsecureTransport:               {403, "Insecure transport", "insecure-transport"},
	TransferQuotaExceeded:           {409, "Staging quota exceeded", "transfer-quota-exceeded"},
	UploadIncomplete:                {409, "Upload incomplete", "upload-incomplete"},
	UploadOffsetMismatch:            {409, "Upload offset mismatch", "upload-offset-mismatch"},
	ChunkTooLarge:                   {413, "Chunk too large", "chunk-too-large"},
	UploadChecksumMismatch:          {422, "Upload checksum mismatch", "upload-checksum-mismatch"},
	ImportHeaderMismatch:            {422, "The header does not match", "import-header-mismatch"},
	ImportLedgerPolicy:              {422, "The ledger policy refuses unsigned writes", "import-ledger-policy"},
	ImportTooLarge:                  {422, "The file is too large to import", "import-too-large"},
	ImportEndMarker:                 {422, "The file has an end-of-data line", "import-end-marker"},
	ExportUntrustedCode:             {422, "The read would run code of another role", "export-untrusted-code"},
	ExportNotReadable:               {422, "The role cannot read every table", "export-not-readable"},
	LargeObjectsPresent:             {422, "The database has large objects", "large-objects-present"},
	SchemaUnrecognised:              {422, "The schema has an object the archive does not carry", "schema-unrecognised"},
	ArchiveInvalid:                  {422, "The archive is not valid", "archive-invalid"},
	ArchiveIncompatible:             {422, "The archive does not fit this cluster", "archive-incompatible"},
	ArchiveStatementRefused:         {422, "The archive has a statement that is not allowed", "archive-statement-refused"},
	LedgerRestartNotAcknowledged:    {422, "The import restarts the ledger chains", "ledger-restart-not-acknowledged"},

	AVObjectsMissing: {422, "A node lacks objects of atomic visibility", "av-objects-missing"}, AVNodeUnreachable: {409, "A node did not answer", "av-node-unreachable"}, AVClusterNotReady: {409, "The cluster is not ready for atomic visibility", "av-cluster-not-ready"}, AVSettingsDiffer: {409, "The settings of the nodes differ", "av-settings-differ"}, AVWindowAction: {409, "dtx_window_action is not rollback on every node", "av-window-action"}, AVOverrunRecent: {409, "A prepare phase overran dtx_window recently", "av-overrun-recent"}, AVPreparedTooOld: {409, "A prepared transaction is too old", "av-prepared-too-old"}, AVInvalidTransition: {409, "The change of mode is not a stage change", "av-invalid-transition"}, AVAckTimeout: {409, "A node did not acknowledge the cluster state", "av-ack-timeout"},

	// backup and restore (contract 0.49.0)
	BackupDisabled:                    {409, "Backup is switched off", "backup-disabled"},
	BackupSettingConflict:             {422, "The stored backup settings are not valid", "backup-setting-conflict"},
	RepositoryBelongsToAnotherCluster: {409, "The repository belongs to another cluster", "repository-belongs-to-another-cluster"},
	RepositoryUnreachable:             {409, "The repository cannot be reached", "repository-unreachable"},
	RepositoryOnDataDisk:              {409, "The repository is on the disk of the instances", "repository-on-data-disk"},
	ScheduleIntervalTooShort:          {422, "The schedule runs too often", "schedule-interval-too-short"},
	WalDeviceChoiceRequired:           {409, "A choice is needed for the shared WAL device", "wal-device-choice-required"},
	WalDeviceTooSmall:                 {409, "The shared WAL device is too small", "wal-device-too-small"},
	TargetNotAllowed:                  {422, "The restore cannot go to that target", "target-not-allowed"},
	ArchiveGap:                        {409, "The archive has a gap", "archive-gap"},
	PlanStale:                         {409, "The plan is stale", "plan-stale"},
	RestoreInProgress:                 {409, "A restore is under way", "restore-in-progress"},
	NewNameExists:                     {409, "The new name is taken", "new-name-exists"},
	RepositoryInUse:                   {409, "The repository is in use", "repository-in-use"},
	ScratchNoRoom:                     {409, "There is no room for the scratch restore", "scratch-no-room"},
	RestorePromoted:                   {409, "The restored instance was promoted", "restore-promoted"},
	OlderGeneration:                   {409, "A server holds newer keys", "older-generation"},
	CredentialsMissing:                {409, "A server holds no keys of the repository", "credentials-missing"},
	KeyCheckFailed:                    {422, "The key does not open the repository", "key-check-failed"},
	KeySheetUnchecked:                 {409, "The recovery sheet was never checked", "key-sheet-unchecked"},
	RepositoryFull:                    {409, "The repository is full", "repository-full"},
	BackupArchiveWaiting:              {409, "WAL archiving is waiting for a restart", "backup-archive-waiting"},
	EngineMajorMismatch:               {409, "The backup is of another PostgreSQL major", "engine-major-mismatch"},
	WarmupDisabled:                    {409, "Warm-up is switched off", "warmup-disabled"},
	WarmupSettingConflict:             {422, "The settings disagree", "warmup-setting-conflict"},
	WarmBudgetExceeded:                {409, "The warm tables do not fit the budget", "warm-budget-exceeded"},
	TableNotWarmable:                  {409, "The table cannot be warmed", "table-not-warmable"},
	NewestNotSupported:                {409, "The table has no single range key", "newest-not-supported"},
	PolicyBindingOK:                   {409, "There is nothing to adopt", "policy-binding-ok"},
	AdoptStale:                        {409, "The table at the name changed", "adopt-stale"},
	TableNotFound:                     {409, "The table is missing", "table-not-found"},
	RevisionConflict:                  {409, "The revision is not the stored one", "revision-conflict"},
	WarmupRunInProgress:               {409, "A warm-up run is in progress", "warmup-run-in-progress"},
	WarmupRunFinished:                 {409, "The warm-up run is finished", "warmup-run-finished"},
	WarmupNoTarget:                    {409, "There is nothing to warm", "warmup-no-target"},
	ExtensionUntrusted:                {409, "The extension fails the trust check", "extension-untrusted"},
	WarmupBusy:                        {503, "Warm-up is busy", "warmup-busy"},
	AdviceStale:                       {409, "The advice is stale", "advice-stale"},
	AdviceCannotFit:                   {409, "The advice cannot fit a server", "advice-cannot-fit"},
	MemoryLoweringNotAcknowledged:     {409, "The lowering of the memory is not acknowledged", "memory-lowering-not-acknowledged"},
	MemoryOverridePresent:             {409, "A memory setting is overridden", "memory-override-present"},
	MemorySharesPresent:               {409, "The instances have memory shares", "memory-shares-present"},
	MemoryChangeStaged:                {409, "A memory change is staged", "memory-change-staged"},
	NothingStaged:                     {409, "Nothing is staged", "nothing-staged"},
	PreloadWorkerSlots:                {409, "The worker slots do not fit", "preload-worker-slots"},
	WalDirectoryUnusable:              {409, "The WAL directory cannot be used", "wal-directory-unusable"},
	WalMoveSystemDatabase:             {409, "The server holds the system database", "wal-move-system-database"},
	WalMoveSwitchoverRequired:         {409, "A switchover is required first", "wal-move-switchover-required"},
	WalMoveInProgress:                 {409, "The WAL of the instance is being moved", "wal-move-in-progress"},
	WarmupDatabaseOff:                 {409, "Warm-up is off for the database", "warmup-database-off"},
	MemoryCeilingExceeded:             {409, "The memory ceiling would be exceeded", "memory-ceiling-exceeded"},
	MemoryOvercommitted:               {409, "The memory would be overcommitted", "memory-overcommitted"},
	AutoPrewarmNotAvailable:           {409, "The automatic prewarm is not available", "autoprewarm-not-available"},
	ClusterUpgradeInProgress:          {409, "The cluster is being upgraded", "cluster-upgrade-in-progress"},
	UpgradeInProgress:                 {409, "An upgrade is unfinished", "upgrade-in-progress"},
	UpgradeBlocked:                    {409, "The preflight blocks the upgrade", "upgrade-blocked"},
	UpgradeCheckUnavailable:           {409, "The check for a release is unavailable", "upgrade-check-unavailable"},
	UpgradeFetchUnavailable:           {409, "The release cannot be fetched", "upgrade-fetch-unavailable"},
	UpgradeNotConsistent:              {409, "The servers do not run one version", "upgrade-not-consistent"},
	KeyWithdrawn:                      {409, "The release key was withdrawn", "key-withdrawn"},
	StatementInvalid:                  {422, "The statement is not valid", "statement-invalid"},
	UseCancelUpgrade:                  {422, "An upgrade is ended with cancelUpgrade", "use-cancel-upgrade"},
	UpgradeUploadOrder:                {409, "The sums and the note come first", "upgrade-upload-order"},
	AdoptionRefused:                   {409, "The database cannot be adopted", "adoption-refused"},
	NoClusterRole:                     {403, "No cluster role", "no-cluster-role"},

	// live transfer (contract 0.52.0)
	LiveTransferDisabled:      {403, "Live transfer is disabled", "live-transfer-disabled"},
	TransferInProgress:        {409, "A transfer is in progress", "transfer-in-progress"},
	CredentialSealUnavailable: {422, "A server cannot seal a secret", "credential-seal-unavailable"},
	AddressRefused:            {422, "The address is refused", "address-refused"},
	ConnectionInUse:           {409, "The connection is in use", "connection-in-use"},
	TransferConnectionFailed:  {422, "The connection to the other server failed", "transfer-connection-failed"},
	PreflightFailed:           {422, "The preflight found a blocker", "preflight-failed"},
	PreflightStale:            {409, "The preflight is out of date", "preflight-stale"},
	TargetUnreachable:         {409, "The target does not answer", "target-unreachable"},

	// change data capture (contract 0.55.0)
	CdcDisabled:              {403, "Mirroring is disabled", "cdc-disabled"},
	MirrorActive:             {409, "The mirror is active", "mirror-active"},
	SourceInUse:              {409, "The source is in use", "source-in-use"},
	MirrorTargetsDatabase:    {409, "A mirror targets the database", "mirror-targets-database"},
	CutoverNotReady:          {409, "The cutover is not ready", "cutover-not-ready"},
	CutoverOpen:              {409, "A cutover is open", "cutover-open"},
	SettingsNotApplicable:    {409, "The setting cannot be changed in this state", "settings-not-applicable"},
	CutoverNotLevel:          {409, "The mirror is not level with the source", "cutover-not-level"},
	FinishCommitted:          {409, "The finish is committed", "finish-committed"},
	NotBlockedByTruncate:     {409, "The table is not blocked by a truncate", "not-blocked-by-truncate"},
	ResnapshotRequired:       {409, "The table must be copied again", "resnapshot-required"},
	DriverChanged:            {409, "A driver changed", "driver-changed"},
	PositionLost:             {409, "The source no longer has the position", "position-lost"},
	RestoreUnsafe:            {409, "The mirror cannot continue after a restore", "restore-unsafe"},
	VerificationFailed:       {422, "The verification failed", "verification-failed"},
	FkUnresolved:             {422, "A foreign key cannot be made", "fk-unresolved"},
	OwnerRoleInvalid:         {422, "The owner role is not valid", "owner-role-invalid"},
	SecretRebindRequired:     {422, "The secret must be given again", "secret-rebind-required"},
	DurabilityAsync:          {422, "The target database has asynchronous durability", "durability-async"},
	AckRequired:              {422, "An acknowledgement is required", "ack-required"},
	PackageMissing:           {422, "A server lacks the package", "package-missing"},
	DriverMissing:            {422, "A server lacks the driver", "driver-missing"},
	RunnerIncompatible:       {422, "The runner is not compatible", "runner-incompatible"},
	SourceNotReady:           {422, "The source is not set up for a mirror", "source-not-ready"},
	SourceVersionUnsupported: {422, "The source version is not supported", "source-version-unsupported"},
	TypeRefused:              {422, "A column type is refused", "type-refused"},
	TablesWithoutKey:         {422, "A table has no key", "tables-without-key"},
	NameCollision:            {422, "A target name is taken", "name-collision"},
	SnapshotTooLong:          {422, "The snapshot would take longer than the log is kept", "snapshot-too-long"},
	NotAvailableInContainer:  {422, "Not available in this container", "not-available-in-container"},
	RunnerUnavailable:        {503, "The runner is not available", "runner-unavailable"},
	RunnerMemoryUnavailable:  {503, "There is not enough memory for the runner", "runner-memory-unavailable"},
	TransferNotReady:         {409, "The transfer is not in a state that allows this", "transfer-not-ready"},
	AcknowledgementMissing:   {422, "An acknowledgement is missing", "acknowledgement-missing"},
}

// New returns a Problem for the code with the standard status, title and
// type, and the given occurrence-specific detail. An unknown code becomes
// internal_error.
func New(code Code, detail string) *Problem {
	s, ok := specs[code]
	if !ok {
		s = specs[InternalError]
		code = InternalError
	}
	return &Problem{
		Type:   typeBase + s.slug,
		Title:  s.title,
		Status: s.status,
		Detail: detail,
		Code:   code,
	}
}

// Validation returns a validation_failed problem carrying field errors.
func Validation(detail string, errs ...FieldError) *Problem {
	p := New(ValidationFailed, detail)
	p.Errors = errs
	return p
}

// SQL returns a sql_error problem with the SQLSTATE and, if positive, the
// 1-based position of the error in the statement.
func SQL(detail, sqlState string, position int) *Problem {
	p := New(SQLError, detail)
	p.SQLState = sqlState
	p.SQLPosition = position
	return p
}

// WithRetryAfter sets the Retry-After header in seconds and returns p.
func (p *Problem) WithRetryAfter(seconds int) *Problem {
	p.retryAfter = seconds
	return p
}

// WithHeader adds a response header and returns p.
func (p *Problem) WithHeader(name, value string) *Problem {
	if p.headers == nil {
		p.headers = map[string]string{}
	}
	p.headers[name] = value
	return p
}

// Write sends p as application/problem+json. instance is the request path
// and requestID the value of the X-Request-Id header; both are copied into
// the body. It is the single place where error bodies are written.
func Write(w http.ResponseWriter, instance, requestID string, p *Problem) {
	out := *p
	out.Instance = instance
	out.RequestID = requestID
	body, err := json.Marshal(&out)
	if err != nil {
		// A Problem holds only strings and integers; this cannot happen.
		body = []byte(`{"type":"about:blank","title":"Internal error","status":500,"code":"internal_error"}`)
		out.Status = http.StatusInternalServerError
	}
	h := w.Header()
	h.Set("Content-Type", MediaType)
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	for k, v := range p.headers {
		h.Set(k, v)
	}
	if p.retryAfter > 0 {
		h.Set("Retry-After", strconv.Itoa(p.retryAfter))
	}
	w.WriteHeader(out.Status)
	_, _ = w.Write(append(body, '\n'))
}

// WithBlockers attaches the blockers of a table_not_eligible problem (contract 0.14.0).
func (p *Problem) WithBlockers(b any) *Problem {
	p.Blockers = b
	return p
}

// WithReasons attaches the reasons of an archive problem or of export_not_readable, in the shape of the blockers (contract 0.29.0).
func (p *Problem) WithReasons(r any) *Problem {
	p.Reasons = r
	return p
}

// WithChecks attaches the refusing checks of an adoption to an adoption_refused problem (contract 0.46.0).
func (p *Problem) WithChecks(c any) *Problem {
	p.Checks = c
	return p
}

// WithPlan attaches the plan of a failover request to a failover_needs_decision problem (contract 0.12.0).
func (p *Problem) WithPlan(plan any) *Problem {
	p.Plan = plan
	return p
}

// WithInstances attaches the instances that a problem names (the figures of warm_budget_exceeded, contract 0.41.0; the instances that wait for the archive restart in
// backup_archive_waiting, issue 114).
func (p *Problem) WithInstances(i any) *Problem {
	p.Instances = i
	return p
}
