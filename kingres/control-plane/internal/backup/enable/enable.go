// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package enable switches the WAL archiving of the backup feature on and off for the instances of one server (design 9.1, 9.3, 9.6, R1, R2). Switching on is two
// things and this package does the first: it writes the state file of every instance, puts the block of the archive parameters into its managed file, adds the
// replication rule to its access rules and reloads it. It never restarts anything: archive_mode is read at a restart, so the instance reports it as pending and an
// administrator takes the restart (config.restart). Everything is written again the same way when it is repeated.
package enable

import (
	"context"
	"errors"
	"fmt"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/archive"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repo"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/settings"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
)

// Instances is what this package needs of the instance manager.
type Instances interface {
	UpdateManaged(ctx context.Context, id int, f func(*instance.ManagedSettings) error) error
	SetBackupAccess(id int, on bool) error
	Reload(ctx context.Context, id int) error
}

// Instance is one instance of this server that is part of a lineage.
type Instance struct {
	ID int
	// Primary is true for the instance whose role is primary: only it runs the WAL summarizer (design 9.1a).
	Primary bool
	Lineage repo.Lineage
	// GroupUnknown is true for an instance whose group the catalog has not named yet: Provision then stages it in the state awaitGroup (only Lineage.SystemIdentifier is
	// used) and CompleteGroup makes it active once the group is known.
	GroupUnknown bool
}

// Config is what the switch-on needs.
type Config struct {
	// Helper is the path of kingres-backup and DataDir the data directory of kingresd that holds the state files.
	Helper, DataDir string
	// Repository, ClusterID say where the archive goes and whose it is.
	Repository archive.RepoRef
	ClusterID  string
	Settings   settings.Settings
}

// Result says what happened to one instance.
type Result struct {
	ID int
	// RestartPending is true while archive_mode waits for a restart (R2): archiving is not working yet.
	RestartPending bool
	// Reloaded is false when the instance was not running (the block is taken when it starts).
	Reloaded bool
}

// TunablesOf is what the helper reads of the settings at every push: archive.pushParallelism and repository.hardFloorPercentFree.
func TunablesOf(s settings.Settings) archive.Tunables {
	return archive.Tunables{PushParallelism: s.Archive.PushParallelism, HardFloorPercent: s.Repository.HardFloorPercentFree}
}

// PendingFunc says whether an instance has archive_mode waiting for a restart; the caller asks the running instance.
type PendingFunc func(ctx context.Context, id int) (bool, error)

func reload(ctx context.Context, m Instances, id int) (bool, error) {
	err := m.Reload(ctx, id)
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, instance.ErrNotRunning):
		return false, nil
	}
	return false, err
}

// Enable switches archiving on for the instances. The compression of the state file is the one of the settings; an unsupported one (zstd, lz4) is refused here,
// before anything is written, so that a cluster cannot be switched on with an archive that the helper would refuse every segment of.
func Enable(ctx context.Context, m Instances, cfg Config, insts []Instance, pending PendingFunc) ([]Result, error) {
	switchMu.Lock()
	defer switchMu.Unlock()
	if cfg.DataDir == "" || cfg.Helper == "" {
		return nil, errors.New("backup enable: the helper and the data directory are needed")
	}
	if err := cfg.Settings.Validate(); err != nil {
		return nil, err
	}
	comp := cfg.Settings.Archive.Compression
	if comp != settings.CompressionGzip && comp != settings.CompressionNone {
		return nil, fmt.Errorf("%w: %q (use gzip or none)", archive.ErrCompressionUnsupported, comp)
	}
	// the file that an instance made later is staged from (design 9.3), written before the instances so that none starts without it
	cfgMu.Lock()
	err := WriteServerConfig(cfg.DataDir, ServerConfig{Repository: cfg.Repository, ClusterID: cfg.ClusterID, Compression: comp, CompressionLvl: cfg.Settings.Archive.CompressionLevel,
		DeadlineSeconds: cfg.Settings.Archive.HelperDeadlineSecs, TimeoutSeconds: cfg.Settings.Archive.TimeoutSeconds, KeepDays: cfg.Settings.Summaries.KeepDays, Helper: cfg.Helper,
		Tunables: TunablesOf(cfg.Settings)})
	cfgMu.Unlock()
	if err != nil {
		return nil, fmt.Errorf("backup enable: the file of the server: %w", err)
	}
	var out []Result
	for _, in := range insts {
		if err := in.Lineage.Validate(); err != nil {
			return out, err
		}
		st := archive.State{Instance: in.ID, State: archive.StateActive, Repository: cfg.Repository, ClusterID: cfg.ClusterID, Lineage: in.Lineage,
			Compression: comp, CompressionLvl: cfg.Settings.Archive.CompressionLevel, DeadlineSeconds: cfg.Settings.Archive.HelperDeadlineSecs, Tunables: TunablesOf(cfg.Settings)}
		blk := &instance.BackupBlock{Instance: in.ID, Helper: cfg.Helper, DataDir: cfg.DataDir, TimeoutSeconds: cfg.Settings.Archive.TimeoutSeconds,
			KeepDays: cfg.Settings.Summaries.KeepDays, Summarize: in.Primary}
		if err := stage(ctx, m, cfg.DataDir, in.ID, st, blk); err != nil {
			return out, err
		}
		r := Result{ID: in.ID}
		var err error
		if r.Reloaded, err = reload(ctx, m, in.ID); err != nil {
			return out, fmt.Errorf("instance %d: reload: %w", in.ID, err)
		}
		if pending != nil && r.Reloaded {
			if r.RestartPending, err = pending(ctx, in.ID); err != nil {
				return out, fmt.Errorf("instance %d: reading archive_mode: %w", in.ID, err)
			}
		}
		out = append(out, r)
	}
	return out, nil
}

// stage writes the state file, the block and the access rule of one instance, under its lock.
func stage(ctx context.Context, m Instances, dataDir string, id int, st archive.State, blk *instance.BackupBlock) error {
	defer lockInstance(id)()
	if err := archive.WriteState(archive.StatePath(dataDir, false, id), st); err != nil {
		return fmt.Errorf("instance %d: the state file: %w", id, err)
	}
	if err := m.UpdateManaged(ctx, id, func(s *instance.ManagedSettings) error { s.Backup = blk; return nil }); err != nil {
		return fmt.Errorf("instance %d: the managed settings: %w", id, err)
	}
	if err := m.SetBackupAccess(id, true); err != nil {
		return fmt.Errorf("instance %d: the access rule: %w", id, err)
	}
	return nil
}

// unstage writes what a switch-off writes for one instance, under its lock.
func unstage(ctx context.Context, m Instances, dataDir string, id int) error {
	defer lockInstance(id)()
	p := archive.StatePath(dataDir, false, id)
	st, err := archive.ReadState(p)
	if err != nil {
		return fmt.Errorf("instance %d: the state file: %w", id, err)
	}
	st.State, st.Abandoned = archive.StateOff, true
	if err := archive.WriteState(p, st); err != nil {
		return fmt.Errorf("instance %d: the state file: %w", id, err)
	}
	err = m.UpdateManaged(ctx, id, func(s *instance.ManagedSettings) error {
		if s.Backup != nil {
			b := *s.Backup
			b.TimeoutSeconds, b.Summarize, b.Off = 0, false, true
			s.Backup = &b
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("instance %d: the managed settings: %w", id, err)
	}
	if err := m.SetBackupAccess(id, false); err != nil {
		return fmt.Errorf("instance %d: the access rule: %w", id, err)
	}
	return nil
}

// Disable switches archiving off (design 9.6): the state of each instance becomes off with an abandon, which the helper answers for every segment by letting it go
// and counting it, because a switch-off is the administrator's knowing break of the chain; the neutral values (no archive_timeout, no summarizer) are reloaded at once
// so that nothing keeps forcing a segment every few minutes; the replication rule goes. The block stays until the next restart of the instance (archive_mode is
// still always, and an empty archive_command with it would keep every segment); the file says archive_mode off, so PostgreSQL reports it as waiting for a restart, and
// Manager.restart drops the block (RemoveBlock does the same when called).
func Disable(ctx context.Context, m Instances, dataDir string, insts []Instance) ([]Result, error) {
	switchMu.Lock()
	defer switchMu.Unlock()
	// an instance made from now on starts without an archive
	cfgMu.Lock()
	err := RemoveServerConfig(dataDir)
	cfgMu.Unlock()
	if err != nil {
		return nil, fmt.Errorf("backup disable: the file of the server: %w", err)
	}
	var out []Result
	for _, in := range insts {
		if err := unstage(ctx, m, dataDir, in.ID); err != nil {
			return out, err
		}
		r := Result{ID: in.ID}
		var err error
		if r.Reloaded, err = reload(ctx, m, in.ID); err != nil {
			return out, fmt.Errorf("instance %d: reload: %w", in.ID, err)
		}
		out = append(out, r)
	}
	return out, nil
}

// RemoveBlock takes the block out of the managed settings of an instance: called when the instance is restarted for any reason after a switch-off, it ends the
// residue (one process start per segment) and archive_mode is off again at that start.
func RemoveBlock(ctx context.Context, m Instances, id int) error {
	return m.UpdateManaged(ctx, id, func(s *instance.ManagedSettings) error { s.Backup = nil; return nil })
}

// ApplyArchiveTimeout sets archive_timeout on the instances that have a block of the archive: a change of archive.timeoutSeconds reaches the managed file and the running
// instance (archive_timeout is read at a reload, so nothing is restarted; issue 72). An instance whose block is off or missing is left alone, and one whose block holds the value
// already is not reloaded. It returns the ids of the instances that changed.
func ApplyArchiveTimeout(ctx context.Context, m Instances, ids []int, seconds int) ([]int, error) {
	// A value of 0 or less is "not sent": a leader of release 0.4.0 in a rolling upgrade does not know the field, and archive_timeout 0 would switch the forced segment switch off.
	if seconds <= 0 {
		return nil, nil
	}
	var changed []int
	for _, id := range ids {
		did := false
		err := m.UpdateManaged(ctx, id, func(s *instance.ManagedSettings) error {
			if s.Backup == nil || s.Backup.Off || s.Backup.TimeoutSeconds == seconds {
				return nil
			}
			b := *s.Backup
			b.TimeoutSeconds = seconds
			s.Backup = &b
			did = true
			return nil
		})
		if err != nil {
			return changed, fmt.Errorf("instance %d: the managed settings: %w", id, err)
		}
		if !did {
			continue
		}
		changed = append(changed, id)
		if _, err := reload(ctx, m, id); err != nil {
			return changed, fmt.Errorf("instance %d: reload: %w", id, err)
		}
	}
	return changed, nil
}
