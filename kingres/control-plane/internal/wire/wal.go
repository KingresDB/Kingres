// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package wire

// The internal calls of the WAL root (phase 20, design sections 8 and 17): POST /wal/check, POST /wal/prepare and POST /wal/move, all LeaderOnly. The
// only path that any of them names is the WAL root /var/lib/kingres/wal; a later phase of a move reads its target from the state file and accepts no path.

// WalReason is one finding of the check of the WAL root.
type WalReason struct {
	Code string `json:"code"`
	Text string `json:"text"`
}

// WalCheckRequest asks a server to check its WAL root. NeededBytes is the computed size the device must have (0: not checked); ClusterID and ServerID
// are the ids the markers of the root must name (a server that is not yet in a cluster sends the ids it will have, or none).
type WalCheckRequest struct {
	Directory   string `json:"directory"`
	NeededBytes int64  `json:"neededBytes,omitempty"`
	ClusterID   string `json:"clusterId,omitempty"`
	ServerID    string `json:"serverId,omitempty"`
}

// WalCheckResponse is what the server found.
type WalCheckResponse struct {
	OK             bool        `json:"ok"`
	Reasons        []WalReason `json:"reasons"`
	Warnings       []WalReason `json:"warnings"`
	Mounted        bool        `json:"mounted"`
	MountSource    string      `json:"mountSource,omitempty"`
	MountPoint     string      `json:"mountPoint,omitempty"`
	FilesystemType string      `json:"filesystemType,omitempty"`
	FreeBytes      int64       `json:"freeBytes"`
	NeededBytes    int64       `json:"neededBytes"`
	SameDevice     bool        `json:"sameDevice"`
}

// WalPrepareRequest asks a server to run the checks again on its own handle and write the root marker of this cluster and server.
type WalPrepareRequest struct {
	Directory   string `json:"directory"`
	ClusterID   string `json:"clusterId"`
	ServerID    string `json:"serverId"`
	NeededBytes int64  `json:"neededBytes,omitempty"`
}

// WalPrepareResponse is the check again, with the marker that was written.
type WalPrepareResponse struct {
	WalCheckResponse
	RootMarker string `json:"rootMarker,omitempty"`
}

// WalMovePhase names what a call of POST /wal/move asks of the server for one instance.
type WalMovePhase string

// The phases of a call of POST /wal/move (design section 8). A phase that takes time runs in a goroutine of the server and the leader polls with Status.
const (
	WalMovePrepare  WalMovePhase = "prepare"
	WalMoveRun      WalMovePhase = "run"
	WalMoveStatus   WalMovePhase = "status"
	WalMoveRollback WalMovePhase = "rollback"
	WalMoveInspect  WalMovePhase = "inspect"
	WalMoveResume   WalMovePhase = "resume"
)

// WalMoveRequest is one call about the move of the WAL of one instance. Only Prepare carries the Directory; every later phase reads the target from the
// state file of the instance.
type WalMoveRequest struct {
	Phase      WalMovePhase `json:"phase"`
	InstanceID int          `json:"instanceId"`
	Run        string       `json:"run,omitempty"`
	TaskID     int64        `json:"taskId,omitempty"`
	Directory  string       `json:"directory,omitempty"`
	ClusterID  string       `json:"clusterId,omitempty"`
	ServerID   string       `json:"serverId,omitempty"`
	// StopWaitMinutes and OrphanMinutes are copied into the state file at Prepare (the settings walMove.stopWaitMinutes and walMove.orphanMinutes).
	StopWaitMinutes int `json:"stopWaitMinutes,omitempty"`
	OrphanMinutes   int `json:"orphanMinutes,omitempty"`
}

// WalMoveResponse is the state of the move of the instance at once.
type WalMoveResponse struct {
	Phase   string `json:"phase"`
	State   string `json:"state"` // idle, running, ended, failed, paused
	Detail  string `json:"detail,omitempty"`
	Ended   string `json:"ended,omitempty"`
	Passed  bool   `json:"pointOfNoReturnPassed"`
	Pause   string `json:"pauseReason,omitempty"`
	Warning string `json:"warning,omitempty"`
	// The answer of the phase inspect: where the WAL of the instance is, how big it is, what it links to and whether its marker is ours.
	WalPath    string `json:"walPath,omitempty"`
	WalBytes   *int64 `json:"walBytes,omitempty"`
	LinkTarget string `json:"linkTarget,omitempty"`
	Marker     string `json:"marker,omitempty"` // ok, missing, mismatch
}
