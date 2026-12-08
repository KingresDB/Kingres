// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package jobs is the task side of backup and restore (design 8.2, 10, 11.3, 12, 19, 20): the tasks backup.repository.probe, backup.run, backup.expire and
// backup.verify, the work that one server does for them (Worker), the calls between the leader and the servers (the internal API calls of design 19) and the start of a
// task that must create the task and claim it in one step (Starter). A task runs on the manager leader; what must happen on a server (the probe of a repository, the
// backup of the primary that runs there) the leader asks that server to do.
package jobs

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/catalog"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/engine"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repo"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repocreds"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/storeopen"
)

// The task kinds of this package.
const (
	KindProbe  = "backup.repository.probe"
	KindExpire = "backup.expire"
	KindRun    = "backup.run"
	KindVerify = "backup.verify"
)

// The subject types of the tasks (design 6.4); the subject id of the run is the fixed "backup".
const (
	SubjectProbe  = "repository-probe"
	SubjectExpire = "repository"
	SubjectRun    = "cluster"
	SubjectVerify = "backup"
	RunSubjectID  = "backup"
)

// The internal calls of this package (design 19, the keys of internalapi.Calls). Every one is made by the leader and is repeatable: a start with a key that is running
// answers the running job.
const (
	CallProbe  = "POST /backup/probe"
	CallRun    = "POST /backup/instance/run"
	CallStatus = "POST /backup/instance/status"
	CallSwitch = "POST /backup/instance/switchwal"
)

// Calls lists the keys, for the table of the internal API and the registration of the handlers.
var Calls = []string{CallProbe, CallRun, CallStatus, CallControl, CallSwitch, CallEnableCheck, CallEnable, CallDisable, CallRestoreFence, CallRestoreStep, CallStatePut, CallRestoreSequences, CallRestoreExit}

// Paths of the calls without the method and the prefix, for the client of the internal API.
const (
	PathProbe  = "/backup/probe"
	PathRun    = "/backup/instance/run"
	PathStatus = "/backup/instance/status"
	PathSwitch = "/backup/instance/switchwal"
)

// RepoSpec names a repository on the wire. It holds no secret: a directory repository has none.
type RepoSpec struct {
	ID                        int64  `json:"id"`
	Name                      string `json:"name"`
	Kind                      string `json:"kind"`
	Directory                 string `json:"directory"`
	AcknowledgePlainDirectory bool   `json:"acknowledgePlainDirectory,omitempty"`
	ClusterID                 string `json:"clusterId"`
	// S3 says where the bucket is (no secret: the keys are in the sealed file of each server) and Encryption is the mode of the repository: none, shared-key or public-key.
	S3 *storeopen.S3Config `json:"s3,omitempty"`
	// Refs name the secrets of the repository in the shared credential store (ids, no secret).
	Refs       repocreds.Refs `json:"refs,omitempty"`
	Encryption string         `json:"encryption,omitempty"`
}

// repoConfig is the document that the repository row keeps in config.
type repoConfig struct {
	Directory                 string              `json:"directory"`
	AcknowledgePlainDirectory bool                `json:"acknowledgePlainDirectory"`
	S3                        *storeopen.S3Config `json:"s3,omitempty"`
}

// SpecOf reads the specification of a repository row.
func SpecOf(r catalog.Repository, clusterID string) (RepoSpec, error) {
	var c repoConfig
	if err := json.Unmarshal(r.Config, &c); err != nil {
		return RepoSpec{}, fmt.Errorf("the configuration of repository %d cannot be read", r.ID)
	}
	mode := engine.EncryptionNone
	var enc struct {
		Mode string `json:"mode"`
	}
	if len(r.Encryption) > 0 && json.Unmarshal(r.Encryption, &enc) == nil && enc.Mode != "" {
		mode = enc.Mode
	}
	return RepoSpec{ID: r.ID, Name: r.Name, Kind: r.Kind, Directory: c.Directory, AcknowledgePlainDirectory: c.AcknowledgePlainDirectory, ClusterID: clusterID, S3: c.S3, Encryption: mode, Refs: repocreds.Refs{S3: r.S3SecretID, Key: r.KeySecretID}}, nil
}

// Repository builds the repository of the engine for the server that calls it: the directory must lie below base (the data directory of kingresd of that server) and the
// data directories of its instances are the file systems it must not lie on.
func (s RepoSpec) Repository(base string, dataPaths []string) engine.Repository {
	return engine.Repository{ID: s.ID, Name: s.Name, Kind: s.Kind, Directory: s.Directory, Base: base, AcknowledgePlainDirectory: s.AcknowledgePlainDirectory, DataPaths: dataPaths,
		ClusterID: s.ClusterID, Encryption: s.mode(), S3: s.S3, Refs: s.Refs}
}

// mode is the encryption of the repository: none when the specification says nothing (a specification from a server of an older build).
func (s RepoSpec) mode() string {
	if s.Encryption == "" {
		return engine.EncryptionNone
	}
	return s.Encryption
}

// ProbeRequest is the body of CallProbe.
type ProbeRequest struct {
	Repo RepoSpec `json:"repo"`
	// Megabytes is the size of the bounded transfer of the last step (settings probe.megabytes); 0 leaves the step out.
	Megabytes int `json:"megabytes"`
}

// RunOptions are the settings that one backup needs, in the units of the settings document.
type RunOptions struct {
	Fast                      bool  `json:"fast,omitempty"`
	RateLimitBytesPerSec      int64 `json:"rateLimitBytesPerSec,omitempty"`
	SwitchWALSeconds          int   `json:"switchWalSeconds,omitempty"`
	EndSegmentDeadlineSeconds int   `json:"endSegmentDeadlineSeconds,omitempty"`
	FallbackToFull            bool  `json:"fallbackToFull,omitempty"`
}

// RunRequest is the body of CallRun: the backup of the primary of one group that runs on the server that receives it.
type RunRequest struct {
	// Key names the job; a start with a key that is known answers that job (the call is repeatable).
	Key   string   `json:"key"`
	Repo  RepoSpec `json:"repo"`
	Group int      `json:"group"`
	Kind  string   `json:"kind"`
	// Source is "primary" (the default) or "standby": the backup is taken from a ready standby of the group that runs on the server that receives the call. PrimaryServer is the
	// server that runs the primary of the group, where the segment switch is made while the end segment is awaited (design 10.1).
	Source        string `json:"source,omitempty"`
	PrimaryServer string `json:"primaryServer,omitempty"`
	RunOptions
}

// StatusRequest is the body of CallStatus; Cancel ends the job when it runs.
type StatusRequest struct {
	Key    string `json:"key"`
	Cancel bool   `json:"cancel,omitempty"`
}

// The states of a job.
const (
	JobRunning = "running"
	JobDone    = "done"
	JobFailed  = "failed"
	// JobUnknown is the answer for a key that the server does not know (it restarted, or the job was cleared).
	JobUnknown = "unknown"
)

// RunStatus is what a server says of a job.
type RunStatus struct {
	Key   string `json:"key"`
	State string `json:"state"`
	Group int    `json:"group"`
	// SystemIdentifier is the identifier of the instance that the backup was taken from: the lineage.
	SystemIdentifier string `json:"systemIdentifier,omitempty"`
	// InstanceID and Role say what the backup was taken from.
	InstanceID int    `json:"instanceId,omitempty"`
	Role       string `json:"role,omitempty"`
	// Phase, Files and Bytes are the progress of a running backup.
	Phase string `json:"phase,omitempty"`
	Files int64  `json:"files,omitempty"`
	Bytes int64  `json:"bytes,omitempty"`
	// Record is the record of the complete backup when State is done.
	Record *repo.BackupRecord `json:"record,omitempty"`
	// Code and Error say why a job failed; Code is one of the codes of the engine ("" for another cause).
	Code  string `json:"code,omitempty"`
	Error string `json:"error,omitempty"`
}

// SwitchRequest is the body of CallSwitch: close the segment that the primary of the group writes.
type SwitchRequest struct {
	Group int `json:"group"`
}

// ErrNoStandbyHere is what a server answers when no ready standby of the group runs on it.
var ErrNoStandbyHere = errors.New("no ready standby of this group runs on this server")

// ErrNoPrimaryHere is what a server answers when the group's primary does not run on it.
var ErrNoPrimaryHere = errors.New("the primary of this group does not run on this server")
