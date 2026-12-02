// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package instance

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// AdoptSpec describes an instance directory that is gone and is made again around a restored data directory (phase 22, design 14: the server was reinstalled and the restore
// must create the instance in the same instance directory on the same server).
type AdoptSpec struct {
	// ID is the instance directory id, the node id of the instance in the catalogue.
	ID int
	// Group and Role say what the instance serves and as what; the catalogue knows both. A restored primary is RolePrimary.
	Group int32
	Role  string
	// Settings are the managed settings of the instance (its port above all, and the memory it was given); the restored data directory carries the file of the backup, which
	// is replaced by the one rendered from these when the archive is staged. SocketDir is filled in here.
	Settings ManagedSettings
}

// Adopt makes the instance directory of a restored instance: the marker, the role file, the saved settings and the socket directory, and nothing of PostgreSQL. The data
// directory (pgdata) is not made: the restore puts the restored one there (restoreinst Swap, which renames pgdata.restore-<id> to pgdata when there is no old directory). It
// refuses a directory that exists (ErrExists), so that it can never take over an instance. A failure removes what it made.
func (m *Manager) Adopt(_ context.Context, s AdoptSpec) (err error) {
	dir, err := m.Dir(s.ID)
	if err != nil {
		return err
	}
	if s.Role != RolePrimary && s.Role != RoleStandby {
		return invalid("role %q", trunc(s.Role))
	}
	if s.Group < 0 {
		return invalid("group %d", s.Group)
	}
	if _, statErr := os.Lstat(dir); statErr == nil {
		return fmt.Errorf("%w: %s", ErrExists, dir)
	}
	sock, err := m.SocketDir(s.ID)
	if err != nil {
		return err
	}
	if len(sock) > 90 {
		return invalid("socket directory path %q is too long (limit 90 bytes)", trunc(sock))
	}
	s.Settings.SocketDir = filepath.ToSlash(sock)
	s.Settings.Preload = m.preloadListFor(s.ID)
	if _, err := RenderManaged(s.Settings); err != nil {
		return err
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		return fmt.Errorf("instance: creating %s: %w", dir, err)
	}
	defer func() {
		if err != nil {
			// only our own fresh directory is removed
			if rmErr := os.RemoveAll(dir); rmErr != nil {
				m.log.Error("removing a failed adopted instance directory", "dir", dir, "error", rmErr)
			}
			if m.sockBase != "" {
				_ = os.RemoveAll(sock)
			}
		}
	}()
	if err := os.MkdirAll(sock, 0o700); err != nil {
		return err
	}
	mk, _ := json.Marshal(Marker{NodeID: s.ID, Port: s.Settings.Port, CreatedAt: time.Now().UTC(), Magic: markerMagic})
	if err := os.WriteFile(filepath.Join(dir, MarkerName), mk, 0o600); err != nil {
		return err
	}
	// the data is a copy of what a backup holds: the service role and its password are those of the backup, not made here
	if err := m.WriteRole(s.ID, Role{Group: s.Group, Role: s.Role, Origin: OriginCopy}); err != nil {
		return err
	}
	return m.saveSettings(s.ID, s.Settings)
}
