// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package engine is the interface between the backup feature and the tools that make a backup (design: backup-restore-phase22.md, section 3.4). Everything outside it
// (the tasks, the planner, the console) is written against Engine. It has one implementation, internal/backup/native (PostgreSQL's own incremental backup and the
// project's repository layer), and a fake (Fake) that the unit tests use.
package engine

import (
	"context"
	"crypto/ecdh"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repo"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repocreds"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/settings"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/storeopen"
)

// ErrNotImplemented is returned by a call that a later step of the build adds (restore, verification, expiry).
var ErrNotImplemented = errors.New("not implemented in this step of the build")

// Encryption modes of a repository (design 17). Only "none" is built in this step; the others are refused by RepositoryInit with ErrEncryptionUnsupported.
const (
	EncryptionNone      = "none"
	EncryptionSharedKey = "shared-key"
	EncryptionPublicKey = "public-key"
)

// ErrEncryptionUnsupported means the repository asks for an encryption mode that this build does not have.
var ErrEncryptionUnsupported = errors.New("encryption is not available in this build")

// Repository is the place the archive and the backups of every lineage of the cluster live in (section 8). No secret is part of it: the credentials of an S3 store are
// sealed files that the helper reads itself.
type Repository struct {
	ID   int64
	Name string
	// Kind is "directory" (the only one of this build) or "s3".
	Kind string
	// Directory is the path of a directory repository; Base is the place it must lie below once its links are resolved.
	Directory string
	Base      string
	// AcknowledgePlainDirectory is the administrator's confirmation that the directory is not a mount point.
	AcknowledgePlainDirectory bool
	// DataPaths are the directories of the instances on this server, for the check that the repository is not on their disk.
	DataPaths []string
	// ClusterID is written in the identity file; every use of the repository checks it (R5).
	ClusterID string
	// Encryption is the mode of the repository; KeyID names the key and is not a secret.
	Encryption string
	KeyID      string
	// S3 says where the bucket of an S3 repository is (no secret: the keys are in the sealed file of this server).
	S3 *storeopen.S3Config
	// Refs are the ids of the secrets of the repository in the shared credential store (no secret: a name).
	Refs repocreds.Refs
	// PrivateKey is the administrator's private key of a public-key repository, given by a restore that has it; it is never written anywhere.
	PrivateKey *ecdh.PrivateKey `json:"-"`
}

// Identity is the content of the identity file.
type Identity = repo.Identity

// Lineage is one shard group of one repository: the unit of an archive and of a chain of backups (R5).
type Lineage struct {
	Repository       Repository
	GroupID          int
	SystemIdentifier string
}

// Ref returns the lineage as the repository names it.
func (l Lineage) Ref() repo.Lineage {
	return repo.Lineage{GroupID: l.GroupID, SystemIdentifier: l.SystemIdentifier}
}

// InstanceRef names a running instance to take a backup from. The password is a secret: it is given to the child as an environment variable and never printed (String
// leaves it out, and so does every format of the value).
type InstanceRef struct {
	// ID is the instance directory id (design K6) and Role its role when the backup began: "primary" or "standby".
	ID   int
	Role string
	// BinDir holds pg_basebackup and pg_combinebackup of the major of the instance.
	BinDir string
	// Host is a host name, an address or the directory of a unix socket; Port, User and Password connect the replication session of the service role.
	Host     string
	Port     int
	User     string
	Password Secret
	// Database is the database of the control session (default "postgres").
	Database string
}

// String prints the instance without its password.
func (i InstanceRef) String() string {
	return fmt.Sprintf("instance %d (%s) at %s:%d as %s", i.ID, i.Role, i.Host, i.Port, i.User)
}

// Secret is a string that prints as a placeholder in every format.
type Secret string

// String implements fmt.Stringer.
func (Secret) String() string { return "[secret]" }

// GoString implements fmt.GoStringer.
func (Secret) GoString() string { return "[secret]" }

// MarshalText implements encoding.TextMarshaler (so JSON and YAML print the placeholder too).
func (Secret) MarshalText() ([]byte, error) { return []byte("[secret]"), nil }

// Value returns the secret itself, for the one place that uses it.
func (s Secret) Value() string { return string(s) }

// BackupKind is the kind of a backup.
type BackupKind string

// The kinds of a backup.
const (
	Full        BackupKind = "full"
	Incremental BackupKind = "incremental"
)

// Progress is what a running backup reports.
type Progress struct {
	Label string
	// Phase is "files", "waiting for the end segment" or "publishing".
	Phase string
	Files int64
	Bytes int64
}

// BackupOpts are the options of one backup.
type BackupOpts struct {
	// Primary is the primary of the group, where pg_switch_wal is called while the end segment is awaited; nil means the instance itself.
	Primary *InstanceRef
	// SwitchWAL, when set, is what closes the segment that the primary writes while the end segment is awaited; it takes the place of Primary. A backup of a standby whose
	// primary runs on another server gives the call to that server.
	SwitchWAL func(ctx context.Context) error
	// Fast asks for a fast checkpoint (backup.checkpointFast); the default is a spread one.
	Fast bool
	// RateLimitBytesPerSec limits the read of the stream (0 = none), design 10.6.
	RateLimitBytesPerSec int64
	// SwitchWALInterval is the silence after which pg_switch_wal is called, and again every interval (backup.switchWalSeconds, default 30 s).
	SwitchWALInterval time.Duration
	// EndSegmentDeadline is the longest wait for the end segment to reach the repository (backup.endSegmentDeadlineSeconds, default 900 s); after it the backup is
	// failed with the code wal_missing and the child is killed.
	EndSegmentDeadline time.Duration
	// FallbackToFull makes a failed incremental a full backup (backup.fallbackToFull); the fallback is recorded.
	FallbackToFull bool
	// WorkDir is where the manifest of the parent is put for the incremental call; it is created if missing and the file is removed after the call.
	WorkDir string
	// Progress, when set, is called as the backup advances.
	Progress func(Progress)
	// Now stands for the clock (labels), for the tests.
	Now func() time.Time
}

// BackupRef names a backup in a lineage.
type BackupRef struct {
	Lineage Lineage
	Label   string
}

// Error codes of a failed backup (the problem codes of design 10 and 25).
const (
	CodeWALMissing          = "wal_missing"
	CodeInstanceRoleChanged = "instance_role_changed"
	CodeLineageMismatch     = "lineage_mismatch"
	CodeNoParent            = "no_parent"
	CodeIncrementalFailed   = "incremental_failed"
	CodeBackupToolFailed    = "backup_tool_failed"
	CodeTablespaces         = "tablespaces_not_supported"
	CodeRepositoryNotReady  = "repository_not_ready"
)

// Error is a failure with a code of the contract.
type Error struct {
	Code string
	Err  error
}

func (e *Error) Error() string { return e.Code + ": " + e.Err.Error() }

// Unwrap returns the cause.
func (e *Error) Unwrap() error { return e.Err }

// Errorf makes an Error.
func Errorf(code, format string, a ...any) *Error {
	return &Error{Code: code, Err: fmt.Errorf(format, a...)}
}

// ArchiveTimeline is the state of one timeline of an archive.
type ArchiveTimeline = repo.TimelineState

// ArchiveState is what the repository holds of the archive of a lineage.
type ArchiveState struct {
	Timelines []ArchiveTimeline
	// LastArchived is the newest segment on the newest timeline ("" for an empty archive).
	LastArchived string
	// HasGap is true when any timeline has a gap.
	HasGap bool
}

// ProbeResult is the result of a probe with the warnings of the directory checks.
type ProbeResult struct {
	repo.ProbeResult
	Warnings []repo.Warning `json:"warnings,omitempty"`
}

// RetentionPlan, ExpireResult, RecoveryTarget, RestoreOpts, VerifyLevel and VerifyResult are the types of the calls that later steps build.
type (
	// RetentionPlan is what Expire is asked to apply: the policy of the repository, the time it is measured against, the labels that must stay with their chain
	// (the parent of a running backup, the newest verified backup) and whether to only say what would go (the dry run of the console).
	RetentionPlan struct {
		Policy  settings.RetentionPolicy
		Now     time.Time
		Protect map[string]bool
		DryRun  bool
	}
	// ExpireResult is what Expire did, or with a dry run would do: the labels kept and expired, the reason for each kept chain, and the WAL files deleted.
	ExpireResult struct {
		Kept       []string
		Expired    []string
		Reasons    map[string]string
		WALDeleted int
		DryRun     bool
	}
	// RecoveryTarget is where a restore ends. Every restore has an explicit end (design 9.2, R19): a recovery with no target ends in a promotion, so there is no empty
	// target. Kind is one of the Target constants; Value is the LSN, the time or the name. The action at the target is always pause: the caller promotes.
	RecoveryTarget struct {
		Kind  string
		Value string
		// Timeline, when not zero, is recovery_target_timeline as a number: the restore follows exactly that timeline (a restore point names the timeline it was taken on).
		Timeline uint32
	}
	// RestoreOpts are the options of a restore.
	RestoreOpts struct {
		// BinDir holds pg_combinebackup, pg_verifybackup and pg_waldump of the major of the backup (required).
		BinDir string
		// RestoreID is the restore and StateInstance the instance that is restored: together they name the state file that the restore command of the helper reads
		// (archive.RestoreStatePath), which the restore writes, so that every restored instance has its own lineage. A scratch restore takes a number of its own and
		// ignores both.
		RestoreID     int
		StateInstance int
		// WorkDir is where the downloaded chain is put (default: beside dir); it is removed when the restore ends.
		WorkDir string
		// Scratch makes the directory a scratch instance (design 15.3): its configuration is replaced, not added to.
		Scratch bool
		// Instance makes the directory the data directory of a live instance that will be promoted (design 13.2 step 6): no recovery setting is written to any file,
		// postgresql.auto.conf is deleted (it is read after the managed file and would beat it), and the settings are returned in StartOptions as name=value, to be given
		// as options of the start command.
		Instance bool
		// StartOptions receives the recovery settings of an Instance restore.
		StartOptions *[]string
		// SkipVerify leaves out the pg_verifybackup of the combined directory (it is on by default: a restore always checks its own output).
		SkipVerify bool
	}
	// VerifyLevel is how far a verification goes: each level includes the one before (design 12).
	VerifyLevel int
	// VerifyStep is one check of a verification.
	VerifyStep struct {
		Name   string `json:"name"`
		OK     bool   `json:"ok"`
		Millis int64  `json:"millis"`
		Detail string `json:"detail,omitempty"`
	}
	// VerifyResult is the outcome of a verification. Failure is the first failed step.
	VerifyResult struct {
		Level   VerifyLevel  `json:"level"`
		OK      bool         `json:"ok"`
		Steps   []VerifyStep `json:"steps"`
		Failure string       `json:"failure,omitempty"`
		// Proves says in plain words what a pass of this level proves (the report of the console).
		Proves string `json:"proves"`
	}
)

// Engine is what the rest of KingresDB calls to make and read backups (design 3.4).
type Engine interface {
	// RepositoryInit creates or adopts a repository: it writes the identity file to an empty root and accepts a root that carries this cluster's identity, and refuses
	// every other content (R5).
	RepositoryInit(ctx context.Context, r Repository, ident Identity) error
	// RepositoryProbe proves that this server can use the repository (R10).
	RepositoryProbe(ctx context.Context, r Repository, o repo.ProbeOptions) (ProbeResult, error)
	// ArchiveCommand returns the archive line that the managed file of an instance carries and the restore line that a restore gives as a start option. No part of
	// either comes from a user: the helper path is a constant, the id an integer and %p, %f are PostgreSQL's own.
	ArchiveCommand(inst InstanceRef, lin Lineage) (archive, restore string)
	// ArchiveStatus reads what the archive of the lineage holds.
	ArchiveStatus(ctx context.Context, lin Lineage) (ArchiveState, error)
	// Backup takes a full or incremental backup of one instance into the repository and returns its reference when it is complete.
	Backup(ctx context.Context, inst InstanceRef, lin Lineage, kind BackupKind, opts BackupOpts) (BackupRef, error)
	// List returns the complete backups of the lineage, oldest first.
	List(ctx context.Context, lin Lineage) ([]repo.BackupRecord, error)
	// Sweep removes the objects of the backups of every lineage of the repository that have no complete marker and whose newest object is older than olderThan: the leftovers of
	// a backup that failed, was cancelled or lost its writer. It never touches a complete backup or the archive.
	Sweep(ctx context.Context, r Repository, olderThan time.Time) ([]Swept, error)
	// SwitchWAL closes the segment that the primary instance is writing (pg_switch_wal), so that a segment that holds a restore point or the end of a backup is archived.
	SwitchWAL(ctx context.Context, inst InstanceRef) error
	// WriteObject writes one object (the tar of the control files of a server) under key, whole or not at all.
	WriteObject(ctx context.Context, r Repository, key string, body io.Reader) error
	// OpenStore opens the repository for what reads it as a whole (the rebuild of the catalogue).
	OpenStore(r Repository) (repo.Store, error)
	// Expire, Restore and Verify are built in later steps and return ErrNotImplemented until then.
	Expire(ctx context.Context, lin Lineage, keep RetentionPlan) (ExpireResult, error)
	Restore(ctx context.Context, lin Lineage, ref BackupRef, target RecoveryTarget, dir string, opts RestoreOpts) error
	Verify(ctx context.Context, lin Lineage, ref BackupRef, level VerifyLevel) (VerifyResult, error)
}

// SafeDataDir is the form of a data directory that may appear in an archive command: absolute, plain characters only.
var safePath = regexp.MustCompile(`^/[A-Za-z0-9_./-]*$`)

// ArchiveCommandLines builds the two lines of ArchiveCommand for the helper at helper and, when dataDir is not "", with the flag --data-dir. A helper or data directory
// that is not a plain absolute path is refused with ok false: a line that PostgreSQL passes to a shell is never built from anything else.
func ArchiveCommandLines(helper, dataDir string, instanceID int) (archive, restore string, ok bool) {
	if !safePath.MatchString(helper) || (dataDir != "" && !safePath.MatchString(dataDir)) || instanceID < 0 {
		return "", "", false
	}
	dd := ""
	if dataDir != "" {
		dd = " --data-dir " + dataDir
	}
	id := strconv.Itoa(instanceID)
	return helper + " push --instance " + id + dd + " %p", helper + " fetch --restore " + id + dd + " %f %p", true
}

// RestoreCommandLine is the restore_command of the restored instance instanceID of the restore restoreID (instanceID 0: a scratch restore, which has its number only).
func RestoreCommandLine(helper, dataDir string, restoreID, instanceID int) (string, bool) {
	_, restore, ok := ArchiveCommandLines(helper, dataDir, restoreID)
	if !ok || instanceID < 0 {
		return "", false
	}
	if instanceID > 0 {
		id := " fetch --restore " + strconv.Itoa(restoreID)
		restore = strings.Replace(restore, id, id+" --instance "+strconv.Itoa(instanceID), 1)
	}
	return restore, true
}

// The kinds of a recovery target.
const (
	// TargetImmediate ends recovery at the consistency point of the backup: the backup restores to its own end (its WAL range is read from the archive).
	TargetImmediate = "immediate"
	// TargetLSN is recovery_target_lsn with recovery_target_inclusive on; TargetTime and TargetName are recovery_target_time and recovery_target_name.
	TargetLSN  = "lsn"
	TargetTime = "time"
	TargetName = "name"
	// TargetLatest is the end of the archive: the start LSN of the last record that lies completely inside it, found with pg_waldump (design 9.2, P19). A target at the
	// end of the last segment would never be reached, because the next record is in a segment that is not there.
	TargetLatest = "latest"
)

// The levels of a verification (design 12).
const (
	// VerifyRepository checks the repository only: every object against its recorded digest, the manifest, the chain, the WAL of the backup and of the archive after it.
	VerifyRepository VerifyLevel = 1
	// VerifyRestore also restores into a scratch directory, recovers to the end of the backup and runs the checks of a session.
	VerifyRestore VerifyLevel = 2
	// VerifyCombined also checks the combined directory with pg_verifybackup (the restore does this itself; level 3 is the check on request).
	VerifyCombined VerifyLevel = 3
)

// Swept names one backup that Sweep removed (its incomplete objects).
type Swept struct {
	GroupID          int    `json:"groupId"`
	SystemIdentifier string `json:"systemIdentifier"`
	Label            string `json:"label"`
}
