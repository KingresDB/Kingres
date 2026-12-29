// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package restoreinst

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/user"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/archive"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/enable"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repo"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
)

// ManagerHost is the Host of a server: the instances of internal/instance and the state files of the backup feature under the data directory of kingresd.
type ManagerHost struct {
	Manager *instance.Manager
	// StateDir is the data directory of kingresd (the state files and server.json lie below it).
	StateDir string
	// Dial opens a session of the service role to the database postgres of an instance (the way the control plane reaches it).
	Dial func(ctx context.Context, id int) (*pgx.Conn, error)
}

var (
	_ Host           = (*ManagerHost)(nil)
	_ accessPreparer = (*ManagerHost)(nil)
)

// DataDir implements Host.
func (h *ManagerHost) DataDir(id int) (string, error) { return h.Manager.DataDir(id) }

// Stop implements Host.
func (h *ManagerHost) Stop(ctx context.Context, id int) error {
	// Nothing runs from an instance directory that a restore made and has not yet filled (see Running): there is nothing to stop.
	if data, err := h.Manager.DataDir(id); err == nil {
		if _, serr := os.Stat(data); errors.Is(serr, os.ErrNotExist) {
			return nil
		}
	}
	return h.Manager.Stop(ctx, id)
}

// Running implements Host.
func (h *ManagerHost) Running(ctx context.Context, id int) (bool, error) {
	// An instance directory that was made for a restore (Manager.Adopt) has no data directory until the restore puts it there; nothing runs from a directory that is not there.
	// This holds for the restore's own question only: Manager.Running answers an error for a missing data directory (an unmounted volume at the boot of a primary), and the
	// shortcut that p22 once had in the manager broke TestAMissingOrEmptyDataDirectoryWithoutTheMarkStaysAnError of the standby package (found by the PostgreSQL tests of the package).
	if data, err := h.Manager.DataDir(id); err == nil {
		if _, serr := os.Stat(data); errors.Is(serr, os.ErrNotExist) {
			return false, nil
		}
	}
	return h.Manager.Running(ctx, id)
}

// Start implements Host.
func (h *ManagerHost) Start(ctx context.Context, id int, options []string) error {
	return h.Manager.StartWithOptions(ctx, id, options)
}

// Conn implements Host.
func (h *ManagerHost) Conn(ctx context.Context, id int) (*pgx.Conn, error) {
	if h.Dial == nil {
		return nil, errors.New("this host has no way to open a session")
	}
	return h.Dial(ctx, id)
}

// PrepareAccess makes the access files of the restored data directory of the instance let kingresd in (see instance.Manager.EnsureCopyAccess).
func (h *ManagerHost) PrepareAccess(ctx context.Context, id int) error {
	u, err := user.Current()
	if err != nil {
		return err
	}
	_, err = h.Manager.EnsureCopyAccess(ctx, id, u.Username)
	return err
}

// StageArchive implements Host. The state file is written first (a block without a state file would make the helper fail every segment), then the managed file is
// rendered from the settings saved beside the data directory with the block of the feature in it, which also replaces the file that the backup carried.
func (h *ManagerHost) StageArchive(ctx context.Context, id int, lin repo.Lineage, state string, summarize bool) error {
	cfg, err := enable.ReadServerConfig(h.StateDir)
	if err != nil {
		return fmt.Errorf("instance %d: the backup of this server is not set up (server.json): %w", id, err)
	}
	p := archive.StatePath(h.StateDir, false, id)
	st, err := archive.ReadState(p)
	if errors.Is(err, os.ErrNotExist) {
		st = archive.State{Instance: id, Repository: cfg.Repository, ClusterID: cfg.ClusterID, Lineage: lin, Compression: cfg.Compression, CompressionLvl: cfg.CompressionLvl,
			DeadlineSeconds: cfg.DeadlineSeconds, Tunables: cfg.Tunables}
	} else if err != nil {
		return fmt.Errorf("instance %d: the state file: %w", id, err)
	}
	st.State, st.Lineage = state, lin
	if err := archive.WriteState(p, st); err != nil {
		return fmt.Errorf("instance %d: the state file: %w", id, err)
	}
	blk := &instance.BackupBlock{Instance: id, Helper: cfg.Helper, DataDir: h.StateDir, TimeoutSeconds: cfg.TimeoutSeconds, KeepDays: cfg.KeepDays, Summarize: summarize}
	if err := h.Manager.UpdateManaged(ctx, id, func(s *instance.ManagedSettings) error { s.Backup = blk; return nil }); err != nil {
		return fmt.Errorf("instance %d: the managed settings: %w", id, err)
	}
	return h.Manager.SetBackupAccess(id, true)
}

// ArchiveHeld says whether the state file of the archive of the instance says hold.
func (h *ManagerHost) ArchiveHeld(id int) (bool, error) {
	st, err := archive.ReadState(archive.StatePath(h.StateDir, false, id))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return st.State == archive.StateHold, nil
}

// RestoreStatePath is where the restore command's state file of restore id lies (the engine writes it; Cleanup of the task removes it).
func RestoreStatePath(dataDir string, id int) string { return archive.StatePath(dataDir, true, id) }
