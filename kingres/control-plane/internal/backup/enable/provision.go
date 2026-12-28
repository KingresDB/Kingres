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
	"sync"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/abandon"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/archive"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repo"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
)

// An instance that is made after the switch-on (a new standby, a rebuilt old primary, the first instance of a server that joins) gets its archive from its first start
// (design 9.3): the switch-on leaves on every server the file of what the archive of an instance is made of, and the start of an instance that has no state file yet
// stages it from that file. The file is removed by the switch-off, so an instance made after it starts without an archive.

// Writing the state file and the block of an instance is one at a time per instance, never across instances: the care for one instance runs before every start, and a
// failover must not wait for the reload and the queries that a switch-on makes on the others. cfgMu keeps the file of the switch-on the same while an instance is
// cared for; switchMu lets one switch-on or switch-off run at a time.
var (
	switchMu sync.Mutex
	cfgMu    sync.RWMutex
	instMu   sync.Map // instance id -> *sync.Mutex
	// accessOwed holds the instances whose access rule could not be written after their block: the next Ensure writes it.
	accessOwed sync.Map // data directory and instance id -> true
)

func lockInstance(id int) (unlock func()) {
	l, _ := instMu.LoadOrStore(id, &sync.Mutex{})
	m := l.(*sync.Mutex)
	m.Lock()
	return m.Unlock
}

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

// Change says what Ensure did to the archive of an instance.
type Change struct {
	// Block is true when the block in the managed settings was written; a running instance has to be reloaded to take it.
	Block bool
	// State is true when the state file of the instance was written.
	State bool
	// WasInstance is the instance number that the block named before when that was not the instance's own, else -1.
	WasInstance int
}

// Any reports whether something was written.
func (c Change) Any() bool { return c.Block || c.State }

// Provision is Ensure for the callers that only ask whether something was written.
func Provision(ctx context.Context, m Instances, dataDir string, in Instance) (bool, error) {
	c, err := Ensure(ctx, m, dataDir, in)
	return c.Any(), err
}

// Ensure makes the archive of one instance belong to that instance: it is called before every start of an instance and for every instance at the start of kingresd and
// from time to time. It reloads nothing (the caller reloads a running instance when Change.Block is set; archive_mode is read at a start).
//
// While the server has the file of the switch-on, the instance gets
//   - a state file of its own present life: an instance number is used again (a standby that is made again, a server that joins again), so a state file whose system
//     identifier, shard group, cluster or repository is not the present one is replaced. A state file that fits stays, with an abandon that the journal records; an
//     off state that no journal line explains is what a switch-off left behind, and it is replaced too. A state file in the state hold (a restore) is never touched.
//   - a block that names the instance itself: a missing block, the block of another instance and the block of a switch-off are replaced; a block that fits is left alone.
//
// Without the file (the feature is off) nothing is staged; a block that names another instance is given the instance's own number, so that the instance can never
// push into another's lineage.
func Ensure(ctx context.Context, m Instances, dataDir string, in Instance) (Change, error) {
	cfgMu.RLock()
	defer cfgMu.RUnlock()
	defer lockInstance(in.ID)()
	none := Change{WasInstance: -1}
	cfg, err := ReadServerConfig(dataDir)
	if errors.Is(err, os.ErrNotExist) {
		return repairWithoutFile(ctx, m, dataDir, in)
	}
	if err != nil {
		return none, err
	}
	state := archive.StateActive
	lin := in.Lineage
	if in.GroupUnknown {
		// the first start of an instance whose group the catalog has not named: the archive is armed, and every segment waits in pg_wal until CompleteGroup
		state, lin.GroupID = archive.StateAwaitGroup, 0
	}
	if err := lin.Validate(); err != nil {
		return none, err
	}
	out := none
	p := archive.StatePath(dataDir, false, in.ID)
	st, err := archive.ReadState(p)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return none, fmt.Errorf("instance %d: the state file: %w", in.ID, err)
	}
	if err != nil || ofAnotherLife(dataDir, st, cfg, in) {
		st = archive.State{Instance: in.ID, State: state, Repository: cfg.Repository, ClusterID: cfg.ClusterID, Lineage: lin,
			Compression: cfg.Compression, CompressionLvl: cfg.CompressionLvl, DeadlineSeconds: cfg.DeadlineSeconds, Tunables: cfg.Tunables}
		if err := archive.WriteState(p, st); err != nil {
			return none, fmt.Errorf("instance %d: the state file: %w", in.ID, err)
		}
		out.State = true
	}
	blk := &instance.BackupBlock{Instance: in.ID, Helper: cfg.Helper, DataDir: dataDir, TimeoutSeconds: cfg.TimeoutSeconds, KeepDays: cfg.KeepDays,
		Summarize: in.Primary && st.State != archive.StateOff && !st.SummariesOff}
	err = m.UpdateManaged(ctx, in.ID, func(s *instance.ManagedSettings) error {
		if s.Backup != nil && s.Backup.Instance == in.ID && !s.Backup.Off {
			return errUnchanged
		}
		if s.Backup != nil && s.Backup.Instance != in.ID {
			out.WasInstance = s.Backup.Instance
		}
		s.Backup = blk
		return nil
	})
	switch {
	case errors.Is(err, errUnchanged):
	case err != nil:
		return none, fmt.Errorf("instance %d: the managed settings: %w", in.ID, err)
	default:
		out.Block = true
	}
	owed := fmt.Sprintf("%s#%d", dataDir, in.ID)
	if _, was := accessOwed.Load(owed); was || out.Any() {
		if err := m.SetBackupAccess(in.ID, true); err != nil {
			// what was written is reported all the same: a running instance still has to be reloaded
			accessOwed.Store(owed, true)
			return out, fmt.Errorf("instance %d: the access rule: %w", in.ID, err)
		}
		accessOwed.Delete(owed)
	}
	return out, nil
}

// errUnchanged ends an update of the managed settings without writing.
var errUnchanged = errors.New("backup: the block is right already")

// ofAnotherLife reports whether the state file of an instance number belongs to something else than the instance that has the number now.
func ofAnotherLife(dataDir string, st archive.State, cfg ServerConfig, in Instance) bool {
	switch {
	case st.State == archive.StateHold:
		return false
	case st.Lineage.SystemIdentifier != in.Lineage.SystemIdentifier:
		return true
	case st.ClusterID == cfg.ClusterID && st.Repository.RepositoryID == cfg.Repository.RepositoryID && st.State == archive.StateOff && st.Abandoned:
		// an abandon that the journal records stays, whatever the group says: one made while the group was not known yet records group 0
		return !abandonJournalled(dataDir, in.ID, st.Lineage)
	case !in.GroupUnknown && st.State != archive.StateAwaitGroup && st.Lineage.GroupID != in.Lineage.GroupID:
		return true
	case st.ClusterID != cfg.ClusterID || st.Repository.RepositoryID != cfg.Repository.RepositoryID:
		return true
	}
	return false
}

// abandonJournalled reports whether the journal of the server has an abandon of the archive of this instance and lineage. A journal that cannot be read counts as
// having one: an abandon is never undone on a doubt.
func abandonJournalled(dataDir string, id int, lin repo.Lineage) bool {
	entries, err := abandon.ReadJournal(dataDir)
	if err != nil {
		return true
	}
	for _, e := range entries {
		if e.Kind == abandon.KindArchive && e.Instance == id && e.Lineage == lin {
			return true
		}
	}
	return false
}

// repairWithoutFile is Ensure for a server that has no file of the switch-on: a block that names another instance (releases up to 0.5.6 copied it into a new one) gets
// the instance's own number. For the block of a switch-off the instance also gets the off state of the switch-off when it has none, so that the helper lets its
// segments go as it does for the others. A live block keeps everything else: without a state file of its own the helper refuses, and the WAL stays.
func repairWithoutFile(ctx context.Context, m Instances, dataDir string, in Instance) (Change, error) { // under the locks of Ensure
	out := Change{WasInstance: -1}
	off := false
	err := m.UpdateManaged(ctx, in.ID, func(s *instance.ManagedSettings) error {
		if s.Backup == nil || s.Backup.Instance == in.ID {
			return errUnchanged
		}
		out.WasInstance = s.Backup.Instance
		b := *s.Backup
		b.Instance, b.DataDir = in.ID, dataDir
		if b.Off {
			off = true
		}
		s.Backup = &b
		return nil
	})
	if errors.Is(err, errUnchanged) || errors.Is(err, os.ErrNotExist) {
		return Change{WasInstance: -1}, nil
	}
	if err != nil {
		return Change{WasInstance: -1}, fmt.Errorf("instance %d: the managed settings: %w", in.ID, err)
	}
	out.Block = true
	if !off || in.Lineage.Validate() != nil {
		return out, nil
	}
	p := archive.StatePath(dataDir, false, in.ID)
	if _, err := archive.ReadState(p); !errors.Is(err, os.ErrNotExist) {
		return out, nil
	}
	if err := archive.WriteState(p, archive.State{Instance: in.ID, State: archive.StateOff, Abandoned: true, Lineage: in.Lineage}); err != nil {
		return out, fmt.Errorf("instance %d: the state file: %w", in.ID, err)
	}
	out.State = true
	return out, nil
}

// CompleteGroup makes the archive of an instance that Provision staged in the state awaitGroup active, now that the catalog names its group: the state file gets the
// lineage and the helper pushes what waited. It returns true when it changed the file. An instance with no state file, or whose state is another, is left alone, and so is an
// instance whose system identifier differs from the one that was recorded (it was made again).
func CompleteGroup(dataDir string, in Instance) (bool, error) {
	defer lockInstance(in.ID)()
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
