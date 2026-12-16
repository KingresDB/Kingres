// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package enable

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/archive"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
)

// An instance that is made after the switch-on (a new standby, a rebuilt old primary, the first instance of a server that joins) gets its archive from its first start
// (design 9.3): the switch-on leaves on every server the file of what the archive of an instance is made of, and the start of an instance that has no state file yet
// stages it from that file. The file is removed by the switch-off, so an instance made after it starts without an archive.

// ServerConfig is the file <data-dir>/backup/server.json: the part of the switch-on that every instance of the server shares. It holds no secret (a directory repository
// has none).
type ServerConfig struct {
	Repository      archive.RepoRef `json:"repository"`
	ClusterID       string          `json:"clusterId"`
	Compression     string          `json:"compression"`
	CompressionLvl  int             `json:"compressionLevel"`
	DeadlineSeconds int             `json:"helperDeadlineSeconds"`
	archive.Tunables
	TimeoutSeconds int    `json:"archiveTimeoutSeconds"`
	KeepDays       int    `json:"summaryKeepDays"`
	Helper         string `json:"helper"`
}

// ConfigPath is where the file lies.
func ConfigPath(dataDir string) string { return filepath.Join(dataDir, "backup", "server.json") }

// WriteServerConfig writes the file whole or not at all.
func WriteServerConfig(dataDir string, c ServerConfig) error {
	p := ConfigPath(dataDir)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	tf, err := os.CreateTemp(filepath.Dir(p), ".server-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tf.Name()) }()
	if _, err := tf.Write(b); err != nil {
		_ = tf.Close()
		return err
	}
	if err := tf.Sync(); err != nil {
		_ = tf.Close()
		return err
	}
	if err := tf.Close(); err != nil {
		return err
	}
	return os.Rename(tf.Name(), p)
}

// ReadServerConfig reads the file; os.ErrNotExist when the server has none (the feature is off for it).
func ReadServerConfig(dataDir string) (ServerConfig, error) {
	var c ServerConfig
	b, err := os.ReadFile(ConfigPath(dataDir)) //nolint:gosec // below the data directory of kingresd
	if err != nil {
		return c, err
	}
	if err := json.Unmarshal(b, &c); err != nil {
		return c, fmt.Errorf("the file %s cannot be read: %w", ConfigPath(dataDir), err)
	}
	return c, nil
}

// RemoveServerConfig removes the file; a file that is not there is not an error.
func RemoveServerConfig(dataDir string) error {
	if err := os.Remove(ConfigPath(dataDir)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// RefreshState lays the settings of the archive that a change of the settings reaches (compression, its level, the deadline of the helper and the tunables) over the state
// file of every instance of the server that exists, and leaves what is not a setting (the state, the repository, the lineage, the abandon counters) alone. A file in the state
// off is left as it is: the helper writes its counters, and nothing is pushed there. It returns how many files it changed.
func RefreshState(dataDir string, cfg ServerConfig) (int, error) {
	files, err := filepath.Glob(filepath.Join(dataDir, "backup", "instances", "*.json"))
	if err != nil {
		return 0, err
	}
	changed := 0
	for _, p := range files {
		st, err := archive.ReadState(p)
		if err != nil {
			return changed, fmt.Errorf("%s: %w", filepath.Base(p), err)
		}
		if st.State == archive.StateOff {
			continue
		}
		if st.Compression == cfg.Compression && st.CompressionLvl == cfg.CompressionLvl && st.DeadlineSeconds == cfg.DeadlineSeconds && st.Tunables == cfg.Tunables {
			continue
		}
		st.Compression, st.CompressionLvl, st.DeadlineSeconds, st.Tunables = cfg.Compression, cfg.CompressionLvl, cfg.DeadlineSeconds, cfg.Tunables
		if err := archive.WriteState(p, st); err != nil {
			return changed, fmt.Errorf("%s: %w", filepath.Base(p), err)
		}
		changed++
	}
	return changed, nil
}

// Provision stages the archive of an instance that has no state file yet, from the file of the server: the state file, the block of the managed settings and the
// replication rule. It reloads nothing (the instance is about to start, and archive_mode is read at the start). It returns true when it staged the instance, and false
// when there was nothing to do: the server has no file (the feature is off), or the instance has a state file already, in whatever state: an instance that was
// abandoned stays abandoned, and a repeated start never writes twice.
func Provision(ctx context.Context, m Instances, dataDir string, in Instance) (bool, error) {
	cfg, err := ReadServerConfig(dataDir)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if _, err := archive.ReadState(archive.StatePath(dataDir, false, in.ID)); err == nil {
		return false, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return false, fmt.Errorf("instance %d: the state file: %w", in.ID, err)
	}
	state := archive.StateActive
	lin := in.Lineage
	if in.GroupUnknown {
		// the first start of an instance whose group the catalog has not named: the archive is armed, and every segment waits in pg_wal until CompleteGroup
		state, lin.GroupID = archive.StateAwaitGroup, 0
	}
	if err := lin.Validate(); err != nil {
		return false, err
	}
	st := archive.State{Instance: in.ID, State: state, Repository: cfg.Repository, ClusterID: cfg.ClusterID, Lineage: lin,
		Compression: cfg.Compression, CompressionLvl: cfg.CompressionLvl, DeadlineSeconds: cfg.DeadlineSeconds, Tunables: cfg.Tunables}
	if err := archive.WriteState(archive.StatePath(dataDir, false, in.ID), st); err != nil {
		return false, fmt.Errorf("instance %d: the state file: %w", in.ID, err)
	}
	blk := &instance.BackupBlock{Instance: in.ID, Helper: cfg.Helper, DataDir: dataDir, TimeoutSeconds: cfg.TimeoutSeconds, KeepDays: cfg.KeepDays, Summarize: in.Primary}
	if err := m.UpdateManaged(ctx, in.ID, func(s *instance.ManagedSettings) error { s.Backup = blk; return nil }); err != nil {
		return false, fmt.Errorf("instance %d: the managed settings: %w", in.ID, err)
	}
	if err := m.SetBackupAccess(in.ID, true); err != nil {
		return false, fmt.Errorf("instance %d: the access rule: %w", in.ID, err)
	}
	return true, nil
}

// CompleteGroup makes the archive of an instance that Provision staged in the state awaitGroup active, now that the catalog names its group: the state file gets the
// lineage and the helper pushes what waited. It returns true when it changed the file. An instance with no state file, or whose state is another, is left alone, and so is an
// instance whose system identifier differs from the one that was recorded (it was made again).
func CompleteGroup(dataDir string, in Instance) (bool, error) {
	p := archive.StatePath(dataDir, false, in.ID)
	st, err := archive.ReadState(p)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("instance %d: the state file: %w", in.ID, err)
	}
	if st.State != archive.StateAwaitGroup {
		return false, nil
	}
	if err := in.Lineage.Validate(); err != nil {
		return false, err
	}
	if st.Lineage.SystemIdentifier != in.Lineage.SystemIdentifier {
		return false, fmt.Errorf("instance %d: the system identifier is %s, the state file has %s", in.ID, in.Lineage.SystemIdentifier, st.Lineage.SystemIdentifier)
	}
	st.State, st.Lineage = archive.StateActive, in.Lineage
	if err := archive.WriteState(p, st); err != nil {
		return false, fmt.Errorf("instance %d: the state file: %w", in.ID, err)
	}
	return true, nil
}
