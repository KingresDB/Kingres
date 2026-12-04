// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package wire

import "encoding/json"

// The memory part of the internal calls of Warm-up (phase 20, design sections 8 and 13): the memory facts that POST /warmup/inspect carries for the
// advice, and POST /memory/stage, which writes (or removes) the staged record of the instances of one server. Neither writes a configuration file
// or sends a signal to an instance.

// WarmMemoryInstance is the memory of one instance of a server as its managed settings hold it.
type WarmMemoryInstance struct {
	InstanceID int    `json:"instanceId"`
	Role       string `json:"role"`
	Group      int    `json:"group"`
	// QuotaMegabytes is the quota of the server as the instance holds it (0: not recorded); ShareMegabytes the share of the instance (0: none).
	QuotaMegabytes int    `json:"quotaMegabytes"`
	ShareMegabytes int    `json:"shareMegabytes,omitempty"`
	Profile        string `json:"profile,omitempty"`
	// Custom is the ratios of the profile custom (the JSON of instance.CustomRatios).
	Custom         json.RawMessage `json:"custom,omitempty"`
	MaxConnections int             `json:"maxConnections"`
	// Overrides are the memory settings that the override file of the Configuration page pins (they win over the derived values).
	Overrides []string `json:"overrides,omitempty"`
	// Staged lists the settings a staged record changes; StagedAt is its time (RFC 3339).
	Staged   []WarmStagedSetting `json:"staged,omitempty"`
	StagedAt string              `json:"stagedAt,omitempty"`
	// Fingerprint is a hash of the memory fields of the managed settings and of the staged record: a stage that carries the one the check saw is
	// refused when it changed.
	Fingerprint string `json:"fingerprint"`
}

// WarmStagedSetting is one setting a staged record changes.
type WarmStagedSetting struct {
	Setting         string `json:"setting"`
	Current         string `json:"current"`
	Staged          string `json:"staged"`
	RestartRequired bool   `json:"restartRequired"`
}

// WarmServerMemory is what a server reports of its memory.
type WarmServerMemory struct {
	// PhysicalMegabytes is the memory of the machine (the container's limit when there is one); 0 when it is not known.
	PhysicalMegabytes int64                `json:"physicalMegabytes"`
	Instances         []WarmMemoryInstance `json:"instances"`
}

// MemoryStageInstance is the memory state to stage on one instance (or the instance to revert).
type MemoryStageInstance struct {
	InstanceID     int             `json:"instanceId"`
	QuotaMegabytes int             `json:"quotaMegabytes,omitempty"`
	ShareMegabytes int             `json:"shareMegabytes,omitempty"`
	Profile        string          `json:"profile,omitempty"`
	Custom         json.RawMessage `json:"custom,omitempty"`
	// ExpectedFingerprint is the fingerprint the check saw (stage only).
	ExpectedFingerprint string `json:"expectedFingerprint,omitempty"`
}

// MemoryStageRequest is POST /memory/stage.
type MemoryStageRequest struct {
	// Mode is stage, check (the same refusals as stage and nothing written) or revert. A revert with TaskID set removes only the records that task staged.
	Mode string `json:"mode"`
	// AdviceRevision is the revision of the advice that is being applied (stage only); TaskID the task that applies it.
	AdviceRevision string                `json:"adviceRevision,omitempty"`
	TaskID         int64                 `json:"taskId,omitempty"`
	Instances      []MemoryStageInstance `json:"instances"`
}

// MemoryStageResult is the answer for one instance.
type MemoryStageResult struct {
	InstanceID      int                 `json:"instanceId"`
	Staged          []WarmStagedSetting `json:"staged"`
	RestartRequired bool                `json:"restartRequired"`
	// NothingStaged is a revert of an instance that had no record (it was restarted meanwhile, so its values were taken up).
	NothingStaged bool `json:"nothingStaged,omitempty"`
}

// MemoryStageResponse is the answer of POST /memory/stage.
type MemoryStageResponse struct {
	Instances []MemoryStageResult `json:"instances"`
}
