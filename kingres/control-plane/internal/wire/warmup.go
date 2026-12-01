// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package wire

// The internal calls of Warm-up (phase 20, design section 8): POST /warmup/inspect, POST /warmup/slice and POST /warmup/stop, all LeaderOnly. No
// field carries SQL text, a program name or a path. The list of relations never travels: the server resolves and keeps it, the leader sends policy
// ids, options and a cursor, and receives counts, sizes, plan signatures and cursors.

// WarmOptions are the options of a policy that the server needs to resolve its relations.
type WarmOptions struct {
	Indexes          bool `json:"indexes"`
	Toast            bool `json:"toast"`
	NewestPartitions int  `json:"newestPartitions,omitempty"`
}

// WarmPolicyRef names a policy and its table; the server resolves the relations itself.
type WarmPolicyRef struct {
	PolicyID int64       `json:"policyId"`
	Schema   string      `json:"schema"`
	Table    string      `json:"table"`
	Options  WarmOptions `json:"options"`
}

// WarmDatabaseRef is a database with the policies to look at in it.
type WarmDatabaseRef struct {
	Name     string          `json:"name"`
	Policies []WarmPolicyRef `json:"policies"`
}

// WarmInspectRequest is POST /warmup/inspect.
type WarmInspectRequest struct {
	Databases []WarmDatabaseRef `json:"databases"`
	// Exact reads the sizes of the relations one by one (R4); otherwise they are estimated from the page counts of the catalog.
	Exact bool `json:"exact"`
	// ReadBuffers reads the residency (R5) in ReadingDatabase, where pg_buffercache is installed for the phase.
	ReadBuffers     bool   `json:"readBuffers"`
	ReadingDatabase string `json:"readingDatabase,omitempty"`
	MaxRelations    int    `json:"maxRelations,omitempty"`
	// Probe asks for the light probe of the keeper tick: the postmaster start time, the state of recovery and whether an autoprewarm backend runs, read in
	// ReadingDatabase (postgres when empty) even when no table is named.
	Probe bool `json:"probe,omitempty"`
	// LossPercent, when above zero, reads R7 for every resolved policy and sets LossDue when the blocks read from disk since the baseline of the policy
	// exceed that share of its expected blocks. The baseline is taken at every exact reading (ReadBuffers).
	LossPercent int `json:"lossPercent,omitempty"`
	// ReadMemory asks for the memory facts of the server (WarmInspectResponse.Memory): the managed settings, the physical memory, the staged
	// records and the overrides. It opens no session.
	ReadMemory bool `json:"readMemory,omitempty"`
	// MemoryOnly answers only the memory facts and opens no session (the revert of a staged change works while Warm-up is off, so it reads nothing else).
	MemoryOnly bool `json:"memoryOnly,omitempty"`
}

// WarmPolicyState is what an instance found for one policy.
type WarmPolicyState struct {
	PolicyID int64  `json:"policyId"`
	Database string `json:"database"`
	// State is ok, absent (the table is not on this instance), or failed with Code.
	State         string `json:"state"`
	Code          string `json:"code,omitempty"`
	Reason        string `json:"reason,omitempty"`
	Relations     int    `json:"relations"`
	ExpectedBytes int64  `json:"expectedBytes"`
	ExpectedExact bool   `json:"expectedExact"`
	PlanSignature string `json:"planSignature,omitempty"`
	RootOID       uint32 `json:"rootOid,omitempty"`
	DatabaseOID   uint32 `json:"databaseOid,omitempty"`
	RootSignature string `json:"rootSignature,omitempty"`
	// RootKind is the relkind of the root (r or p).
	RootKind string `json:"rootKind,omitempty"`
	// ResidentBytes is read from the buffers (R5); null when it was not read, never an estimate.
	ResidentBytes *int64 `json:"residentBytes"`
	// LossDue is R7: the next exact reading of the instance is due now (set only when the request asked for it).
	LossDue bool `json:"lossDue,omitempty"`
}

// WarmSetting is a value of pg_settings with its unit.
type WarmSetting struct {
	Setting string `json:"setting"`
	Unit    string `json:"unit,omitempty"`
}

// WarmBufferTotals are the figures of R6.
type WarmBufferTotals struct {
	Used         int64   `json:"used"`
	Unused       int64   `json:"unused"`
	Dirty        int64   `json:"dirty"`
	Pinned       int64   `json:"pinned"`
	AverageUsage float64 `json:"averageUsage"`
}

// WarmInstanceInspect is the answer for one instance of the server.
type WarmInstanceInspect struct {
	InstanceID int    `json:"instanceId"`
	Port       int    `json:"port"`
	Role       string `json:"role"`
	// Group is the shard group the instance serves (0 is the map group); -1 when the catalog has not said.
	Group      int  `json:"group"`
	InRecovery bool `json:"inRecovery"`
	// Settings are read from pg_settings (never the text of SHOW).
	Settings map[string]WarmSetting `json:"settings"`
	Policies []WarmPolicyState      `json:"policies"`
	// Error is set when the instance could not be read (busy, down): the leader treats it as unreachable, not as empty.
	Error  string            `json:"error,omitempty"`
	Totals *WarmBufferTotals `json:"totals,omitempty"`
	// PostmasterStart is pg_postmaster_start_time() as RFC 3339 (the light probe; empty when it was not read).
	PostmasterStart string `json:"postmasterStart,omitempty"`
	// AutoprewarmRunning says that an autoprewarm backend runs on the instance now (the light probe).
	AutoprewarmRunning bool `json:"autoprewarmRunning,omitempty"`
	// AutoPrewarm is the light probe of the automatic prewarm of the instance (set only with Probe).
	AutoPrewarm *WarmAutoPrewarm `json:"autoPrewarm,omitempty"`
}

// WarmAutoPrewarm is what the light probe reads of the automatic prewarm of one instance (design section 14): the library in the preload list, the
// worker of the load, the leader (never expected in pg_stat_activity, trial T-A5), the two settings and max_worker_processes.
type WarmAutoPrewarm struct {
	// Loaded says that pg_prewarm is in shared_preload_libraries of the instance.
	Loaded bool `json:"loaded"`
	// Worker is true when a backend of type "autoprewarm worker" exists (a load runs); Database is the database it loads.
	Worker   bool   `json:"worker"`
	Database string `json:"database,omitempty"`
	// Leader is true when a backend of type "autoprewarm leader" is visible in pg_stat_activity (it is not, on 18 and 19; the field records the fact).
	Leader bool `json:"leader"`
	// Enabled is pg_prewarm.autoprewarm and IntervalSeconds pg_prewarm.autoprewarm_interval; nil when the setting does not exist.
	Enabled            *bool `json:"enabled,omitempty"`
	IntervalSeconds    *int  `json:"intervalSeconds,omitempty"`
	MaxWorkerProcesses *int  `json:"maxWorkerProcesses,omitempty"`
	// RestartPending is the pending_restart flag of one of the two settings.
	RestartPending bool `json:"restartPending,omitempty"`
	// PreloadLibraries is shared_preload_libraries as a list (the leader computes the worker slots the list needs from it).
	PreloadLibraries []string `json:"preloadLibraries,omitempty"`
}

// WarmInspectResponse is the answer of POST /warmup/inspect.
type WarmInspectResponse struct {
	Instances []WarmInstanceInspect `json:"instances"`
	// Memory is the memory of the server and of each of its instances as their managed settings hold it (the advice reads it); nil when the
	// request did not ask (ReadMemory) or the server cannot say.
	Memory *WarmServerMemory `json:"memory,omitempty"`
}

// WarmLimits are the limits of a slice (section 6).
type WarmLimits struct {
	ReadLimitBytesPerSecond int64 `json:"readLimitBytesPerSecond"`
	ChunkBlocks             int64 `json:"chunkBlocks"`
	ChunkTargetMillis       int64 `json:"chunkTargetMillis"`
	StatementTimeoutMs      int   `json:"statementTimeoutMs"`
	LockTimeoutMs           int   `json:"lockTimeoutMs"`
	// MaxReplayDelayMillis is limits.maxReplayDelayMillis: a standby whose replay is behind by more than this at the start of a slice is not warmed
	// (0: not read).
	MaxReplayDelayMillis int `json:"maxReplayDelayMillis,omitempty"`
}

// WarmCursor is where an instance goes on.
type WarmCursor struct {
	PolicyID      int64  `json:"policyId"`
	PlanSignature string `json:"planSignature"`
	Ordinal       int    `json:"ordinal"`
	Block         int64  `json:"block"`
}

// WarmSliceRequest is POST /warmup/slice.
type WarmSliceRequest struct {
	// Token names the run or the pass (the stop flag is keyed by it).
	Token          string     `json:"token"`
	InstanceID     int        `json:"instanceId"`
	Port           int        `json:"port"`
	DeadlineMillis int        `json:"deadlineMillis"`
	Limits         WarmLimits `json:"limits"`
	// Policies are in the order of priority and only those that are in budget.
	Databases []WarmDatabaseRef `json:"databases"`
	Cursor    *WarmCursor       `json:"cursor"`
}

// WarmSliceResponse is the answer of POST /warmup/slice.
type WarmSliceResponse struct {
	Cursor WarmCursor `json:"cursor"`
	// Outcome is ok-or-done, locked, timeout, conflict, changed, failed, gaveWay or done (every policy finished).
	Outcome       string `json:"outcome"`
	Code          string `json:"code,omitempty"`
	Chunks        int64  `json:"chunks"`
	BlocksPassed  int64  `json:"blocksPassed"`
	ChunksLocked  int64  `json:"chunksLocked"`
	ChunksTimeout int64  `json:"chunksTimeout"`
	GaveWayMillis int64  `json:"gaveWayMillis"`
	Relations     int64  `json:"relations"`
	// PolicyID is the policy the slice stopped in (locked parks that whole table on the instance).
	PolicyID int64 `json:"policyId"`
	// Stop is the reason the server gives way before its first chunk (an unfinished bucket move or online table operation of the catalog of
	// kingres_shard, a standby whose replay is behind, or a state it could not read): fixed keys, empty when the slice ran.
	Stop string `json:"stop,omitempty"`
	// Outcomes are the relations the slice worked on, in the order of the plan, at most 64 (for the display of a run).
	Outcomes []WarmRelationOutcome `json:"outcomes,omitempty"`
}

// WarmRelationOutcome is what a slice did with one relation.
type WarmRelationOutcome struct {
	Relation    string `json:"relation"`
	Kind        string `json:"kind"`
	BlocksTotal int64  `json:"blocksTotal"`
	BlocksRead  int64  `json:"blocksRead"`
	Millis      int64  `json:"millis"`
	Outcome     string `json:"outcome"`
}

// WarmStopRequest is POST /warmup/stop: the slices of the token end before their next chunk (All: every slice).
type WarmStopRequest struct {
	Token string `json:"token,omitempty"`
	All   bool   `json:"all,omitempty"`
}

// WarmInstallRequest is POST /warmup/install (design section 14, "Switching Warm-up on for a database", M12): the phases of the task warmup.install on
// the primaries of this server. Phase is check, create or undo. TaskID marks what a create made, so that a repeated create is recognised and an undo
// drops only what this task made. ReadingDatabase is the maintenance database where pg_buffercache is installed (never undone).
type WarmInstallRequest struct {
	Database        string `json:"database"`
	Phase           string `json:"phase"`
	TaskID          int64  `json:"taskId"`
	ReadingDatabase string `json:"readingDatabase,omitempty"`
	// RevokePublic revokes EXECUTE from PUBLIC on the functions of an existing trusted installation of pg_prewarm (the one-click action of the page).
	RevokePublic bool `json:"revokePublic,omitempty"`
}

// WarmInstalled is one extension on one instance.
type WarmInstalled struct {
	InstanceID      int    `json:"instanceId"`
	Database        string `json:"database"`
	Extension       string `json:"extension"`
	Schema          string `json:"schema"`
	Version         string `json:"version"`
	CreatedBySwitch bool   `json:"createdBySwitch"`
	// PublicExecute says whether PUBLIC still has EXECUTE on the functions of pg_prewarm (nil: not read, or not pg_prewarm).
	PublicExecute *bool `json:"publicExecute,omitempty"`
	// Removed is set by an undo for what it dropped.
	Removed bool `json:"removed,omitempty"`
}

// WarmInstallResponse is the answer: what is there, and the first failure with its code (extension_untrusted, extension_missing, failed).
type WarmInstallResponse struct {
	Installed  []WarmInstalled `json:"installed"`
	Code       string          `json:"code,omitempty"`
	Reason     string          `json:"reason,omitempty"`
	InstanceID int             `json:"instanceId,omitempty"`
}

// AutoPrewarmStopRequest is POST /warmup/autoprewarm/stop (design section 14, M25 and M30): the instances of this server whose load is to be ended
// (empty: all). The leader checked the switches and the part before it called.
type AutoPrewarmStopRequest struct {
	InstanceIDs []int `json:"instanceIds,omitempty"`
	// WaitSeconds is autoPrewarm.stopWaitSeconds.
	WaitSeconds int `json:"waitSeconds"`
}

// AutoPrewarmStopLine is the outcome for one instance: stopped, noLoadRunning, notLoaded, unreachable or failed with Reason.
type AutoPrewarmStopLine struct {
	InstanceID     int    `json:"instanceId"`
	Outcome        string `json:"outcome"`
	WorkersEnded   int    `json:"workersEnded"`
	LeaderSignaled bool   `json:"leaderSignalled"`
	Reason         string `json:"reason,omitempty"`
}

// AutoPrewarmStopResponse is the answer of POST /warmup/autoprewarm/stop.
type AutoPrewarmStopResponse struct {
	Instances []AutoPrewarmStopLine `json:"instances"`
}
