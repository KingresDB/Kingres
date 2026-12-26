// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package lease

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pki"
)

// The files of this file live in the lease directory next to topology.json.
//
// The markers are per group (a server can run the primaries of several groups
// after a failover, and the lease of one must not hold back or release another
// one's instance): "fenced.<group>" and "waitlease.<group>". A marker without the
// suffix is the one an earlier version wrote, when a server ran exactly one
// primary: it applies to every group of the server until the lease manager has
// seen the catalog and renamed it (migrateLegacyMarkers), so an upgrade never
// loses a fence.
const (
	// WaitMarker is the base name of the file whose presence means "this primary was not
	// running when kingresd started and its group lease is enforced: the lease
	// manager starts it once it holds the lease". It is not the fence marker (the
	// instance did not run, so nothing was fenced), and it is not an operator's
	// stop: that one is in memory and never makes the lease manager start anything.
	WaitMarker = "waitlease"
	// StandDownFile is the base name of the file where an orderly stop tells the
	// watchdog of an instance that it is shutting down on purpose (see StandDown);
	// the suffix is the instance directory id.
	StandDownFile = "standdown"

	enforcedFile = "enforced.json"
)

// MarkerPath is the path of the marker with base name base (FencedMarker or
// WaitMarker) of a group.
func MarkerPath(dir, base string, group int32) string {
	return filepath.Join(dir, base+"."+strconv.Itoa(int(group)))
}

// FencedPath is the fence marker of a group.
func FencedPath(dir string, group int32) string { return MarkerPath(dir, FencedMarker, group) }

// StandDownPath is the stand-down file of the watchdog of an instance.
func StandDownPath(dir string, instanceID int) string {
	return filepath.Join(dir, StandDownFile+"."+strconv.Itoa(instanceID))
}

// markerExists tells whether the marker of the group is there (for an unknown group: the marker of any group), or the marker of
// the version that had one primary per server (which holds for every group).
func markerExists(dir, base string, group int32) bool {
	for _, p := range []string{MarkerPath(dir, base, group), filepath.Join(dir, base)} {
		if _, err := os.Stat(p); err == nil {
			return true
		}
	}
	if group == instance.GroupUnknown {
		// An instance whose group is not known yet (no role file: the layout of the earlier version, until the first
		// look at the catalog) is held back by the marker of any group (FO-03): the legacy marker may have been
		// migrated to the per group markers already.
		if m, _ := filepath.Glob(filepath.Join(dir, base+".*")); len(m) > 0 {
			return true
		}
	}
	return false
}

// AnyFenced tells whether any group of this server has a fence marker.
func AnyFenced(dir string) bool {
	m, _ := filepath.Glob(filepath.Join(dir, FencedMarker+"*"))
	return len(m) > 0
}

// removeMarker removes both spellings of a marker of a group and says whether
// one was there.
func removeMarker(dir, base string, group int32) bool {
	removed := false
	for _, p := range []string{MarkerPath(dir, base, group), filepath.Join(dir, base)} {
		if err := os.Remove(p); err == nil {
			removed = true
		}
	}
	return removed
}

// migrateLegacyMarkers replaces a marker of the one-primary layout by a marker of
// every group the server runs the primary of now. It never removes the old file
// before the per-group ones are on disk.
func migrateLegacyMarkers(dir string, groups []int32) {
	if len(groups) == 0 {
		return
	}
	for _, base := range []string{FencedMarker, WaitMarker} {
		legacy := filepath.Join(dir, base)
		b, err := os.ReadFile(legacy) //nolint:gosec // fixed names in the lease directory
		if err != nil {
			continue
		}
		ok := true
		for _, g := range groups {
			if err := pki.WriteFile(MarkerPath(dir, base, g), b, 0o600); err != nil {
				ok = false
			}
		}
		if ok {
			_ = os.Remove(legacy)
		}
	}
}

// enforcedRecord is what the lease manager last knew, per group, about whether the
// lease is enforced. A cold start cannot ask the standby manager's database, so it
// reads this.
type enforcedRecord struct {
	Groups []int32 `json:"groups"`
}

func readEnforced(dir string) enforcedRecord {
	var r enforcedRecord
	if b, err := os.ReadFile(filepath.Join(dir, enforcedFile)); err == nil {
		_ = json.Unmarshal(b, &r)
	}
	return r
}

// recordEnforced notes that group is (or is no longer) enforced; it writes only a
// change. No record means not enforced.
func (m *Manager) recordEnforced(group int32, enforced bool) {
	// The file is read and written without m.mu (fmu orders the writers): a disk that stalls must not hold the lock of every round.
	m.fmu.Lock()
	defer m.fmu.Unlock()
	m.mu.Lock()
	loaded := m.enf != nil
	m.mu.Unlock()
	var fromFile map[int32]bool
	if !loaded {
		fromFile = map[int32]bool{}
		for _, g := range readEnforced(m.c.Dir).Groups {
			fromFile[g] = true
		}
	}
	m.mu.Lock()
	if m.enf == nil {
		if fromFile == nil {
			fromFile = map[int32]bool{}
		}
		m.enf = fromFile
	}
	if m.enf[group] == enforced {
		m.mu.Unlock()
		return
	}
	if enforced {
		m.enf[group] = true
	} else {
		delete(m.enf, group)
	}
	var rec enforcedRecord
	for g := range m.enf {
		rec.Groups = append(rec.Groups, g)
	}
	m.mu.Unlock()
	slices.Sort(rec.Groups)
	if rec.Groups == nil {
		rec.Groups = []int32{}
	}
	b, _ := json.Marshal(rec)
	if err := pki.WriteFile(filepath.Join(m.c.Dir, enforcedFile), b, 0o600); err != nil {
		m.c.Log.Warn("recording which group leases are enforced", "error", err)
	}
}

func readTopology(dir string) Topology {
	var t Topology
	if b, err := os.ReadFile(filepath.Join(dir, topologyFile)); err == nil {
		_ = json.Unmarshal(b, &t)
	}
	return t
}

// PrepareStart runs once when kingresd starts, before it starts the instances.
// For every group of the cached topology whose primary is not running (running
// says so, per group) and whose lease was enforced when the lease manager last
// knew, it writes the wait marker of the group: that instance is then not started
// until the lease is held. A running instance (kingresd was restarted, the
// database kept running) is left alone and a stale marker is removed. A group is
// enforced when the record of the lease manager says so or when standbyEnforced
// (the standby list kept on disk, judged by the predicate the lease uses at run
// time, see standby.EnforcedOnDisk) says so: the record is written only after a
// round that left a lease, so it can lack a group whose standby became ready
// since, and a primary started without a lease would serve until the first round
// ended, while its standby may have been promoted. Only the record or the list
// adds a wait, nothing removes one; a nil standbyEnforced judges by the record
// alone. It returns whether any instance must wait.
// withEpoch are the groups with a primary directory that has an epoch (ADR 0091): such a directory always waits for the lease of its epoch,
// also when the cached topology does not name its group.
func PrepareStart(dir string, running func(group int32) bool, standbyEnforced func(group int32) bool, withEpoch ...int32) (bool, error) {
	topo := readTopology(dir)
	migrateLegacyMarkers(dir, topo.Groups)
	rec := readEnforced(dir)
	waiting := false
	groups := slices.Concat(topo.Groups, withEpoch)
	slices.Sort(groups)
	for _, g := range slices.Compact(groups) {
		if running(g) || !(slices.Contains(withEpoch, g) || slices.Contains(rec.Groups, g) || (standbyEnforced != nil && standbyEnforced(g))) {
			if err := os.Remove(MarkerPath(dir, WaitMarker, g)); err != nil && !errors.Is(err, os.ErrNotExist) {
				return false, err
			}
			continue
		}
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return false, err
		}
		if err := pki.WriteFile(MarkerPath(dir, WaitMarker, g), []byte("waiting for the group lease\n"), 0o600); err != nil {
			return false, err
		}
		waiting = true
	}
	return waiting, nil
}

// Waiting tells whether the primary instance of the group waits for its lease to
// be started (the wait marker exists) or was fenced and waits for it to be
// started again.
func Waiting(dir string, group int32) bool {
	return markerExists(dir, WaitMarker, group) || markerExists(dir, FencedMarker, group)
}

func waitMarkerExists(dir string, group int32) bool { return markerExists(dir, WaitMarker, group) }

// StandDown tells the watchdog of an instance that the postmaster identified by
// postmaster (its process id and start time, as instance.Manager.StopForShutdown
// passes them) was asked to shut down on purpose with a fast shutdown. It is
// written by the orderly stop of the service only, after that request: from then
// on PostgreSQL accepts no new session and ends the existing ones, so it can
// acknowledge no write after the lease ends, and an immediate shutdown by the
// watchdog could only turn a clean stop into a crash. The file names one
// postmaster (process id and start time), so it never applies to a later run of
// the instance, and a hung or killed kingresd is still covered because nothing
// else writes it.
func StandDown(dir string, instanceID int, postmaster string) error {
	if postmaster == "" {
		return nil
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if err := pki.WriteFile(StandDownPath(dir, instanceID), []byte(postmaster+"\n"), 0o600); err != nil {
		return err
	}
	if instanceID == 1 {
		// A watchdog started by the version before the instance mapping reads the old name.
		return pki.WriteFile(filepath.Join(dir, StandDownFile), []byte(postmaster+"\n"), 0o600)
	}
	return nil
}
