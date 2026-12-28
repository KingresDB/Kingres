// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package lease

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"
)

// WatchdogFile is the lease file next to the instance that the watchdog reads
// (the contract between kingresd and cmd/kingres-watchdog): kingresd replaces
// it atomically after every renewal pass.
//
//	{"seq": 7, "validMs": 4200}
//
// seq changes with every write; validMs is how long the file lets the primary
// run, measured by kingresd at the moment of writing. While the group is
// enforced it is the rest of the lease (renewal start plus duration minus
// margin, minus the time since); while it is not enforced (no standby) it is
// duration minus margin, written again at every pass whether or not the lease was
// renewed. It carries no time of day: the watchdog measures with its own monotonic
// clock how long ago it last saw seq change and stops the instance when that
// exceeds validMs.
//
// Why a file that is not refreshed fences also when the group is not enforced (FO-01): the watchdog
// exists for a kingresd that is dead or hung. A group without a standby gets one later, and a failover of
// it proves the old primary fenced by the expiry of its lease at the grantors; a primary that was told
// "nothing to protect" for ever would still run then, beside the promoted standby. So only a live kingresd
// keeps a primary running: the file stays valid for as long as kingresd keeps writing it.
//
// Every file has validMs above zero, also Off: a watchdog of the version before the Off state
// (FO-05) ignores the field and counts validMs down like for a lease, and it must not read zero.
type WatchdogFile struct {
	Seq     uint64 `json:"seq"`
	ValidMs int64  `json:"validMs"`
	// Off says that the instance is not a primary now (a demotion that keeps it running as a standby): the
	// watchdog never fences on it, however long ago the file was written. A later file without Off arms it again
	// (a promotion writes one before the instance can accept a write). ValidMs of an Off file is long (offValid)
	// for the sake of a watchdog that does not know the field.
	Off bool `json:"off,omitempty"`
}

// offValid is the validMs of an Off file: only a watchdog that ignores Off counts it down.
const offValid = 24 * time.Hour

// writeWatchdogFile writes the file the watchdog of the group reads and says whether it wrote a fresh one of an enforced group (the lease it carries is
// valid, the write succeeded). A caller that starts a watchdog must do it only after true: a watchdog started beside a file that was not written reads the
// stale one, counts a fresh validity from "seq changed" and outlives the real lease (review M1 of 0.3.1).
func (m *Manager) writeWatchdogFile(group int32) bool {
	wf := m.watchdogFile(group)
	if wf == "" {
		return false
	}
	if !m.enforced(group) {
		m.writeWatchdogIdle(wf)
		return false
	}
	// The state is read and the file is written under one lock (F6-05): a round that took its sequence number before a demotion wrote the file of "not a primary" cannot write after it
	// and arm the watchdog of an instance that is a standby now. The demotion deletes the state first, so a round that comes after it finds none.
	m.wmu.Lock()
	defer m.wmu.Unlock()
	m.mu.Lock()
	st := m.groups[group]
	if st == nil {
		// The state of the group was dropped (a release, an end of adoption, a demotion) between the round that found the lease valid and this write: there
		// is nothing to write for a lease that is not held any more. Found by a cluster test of the rollback of a map group switchover (a nil dereference).
		m.mu.Unlock()
		return false
	}
	rem := (st.validUntil - m.c.Margin - m.c.Clock.Mono()).Milliseconds()
	m.seq++
	seq := m.seq
	m.mu.Unlock()
	if rem < 1 {
		return false
	}
	return m.writeFile(wf, WatchdogFile{Seq: seq + m.base, ValidMs: rem}) == nil
}

func (m *Manager) writeFile(wf string, f WatchdogFile) error {
	b, _ := json.Marshal(f)
	// The sequence only has to differ from every earlier one, also across a
	// restart of kingresd: the process start time in nanoseconds is its base.
	begin := time.Now()
	err := writeVolatile(filepath.Clean(wf), b)
	if err != nil {
		m.c.Log.Warn("writing the watchdog lease file", "error", err)
	}
	if took := time.Since(begin); took > slowLeaseFile {
		m.c.Log.Warn("writing the watchdog lease file took long: a write that takes longer than the lease lets the watchdog stop the primary", "file", wf, "ms", took.Milliseconds())
	}
	return err
}

// WatchdogFence is the text the watchdog writes into the fence marker; kingresd writes another one. Only the log depends on it: any fence marker
// holds the primary back.
const WatchdogFence = "fenced by the watchdog\n"

// fencedByWatchdog says whether the fence marker of the group was written by the watchdog.
func fencedByWatchdog(dir string, group int32) bool {
	b, err := os.ReadFile(FencedPath(dir, group))
	return err == nil && string(b) == WatchdogFence
}

// slowLeaseFile is the time of one write of the lease file above which it is logged.
const slowLeaseFile = time.Second

// writeVolatile replaces a file at once and does not flush it. The lease file means something only to a watchdog that
// runs now: after a crash of the machine the watchdog and the instance are gone too, and kingresd writes a new file
// before it starts a watchdog. A flush would wait for the disk, and on a busy one (a backup, a base backup) for longer
// than the lease, so that the watchdog stopped a primary whose lease was held.
func writeVolatile(path string, b []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".lease-*") // made with mode 0600
	if err != nil {
		return err
	}
	_, werr := tmp.Write(b)
	cerr := tmp.Close()
	err = errors.Join(werr, cerr)
	if err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	if err != nil {
		_ = os.Remove(tmp.Name())
	}
	return err
}

// writeWatchdogIdle refreshes the file of a group that is not enforced: it stays valid for duration minus
// margin, as a lease would, and is written at every pass (also when the lease was not renewed: a group that is
// not enforced does not lose its primary for that, but a kingresd that stops writing does). It is written only when a
// lease file exists: a watchdog that was never started has nothing to be told.
func (m *Manager) writeWatchdogIdle(wf string) {
	if _, err := os.Stat(filepath.Clean(wf)); err != nil {
		return
	}
	m.wmu.Lock()
	defer m.wmu.Unlock()
	m.mu.Lock()
	m.seq++
	seq := m.seq
	m.mu.Unlock()
	m.writeFile(wf, WatchdogFile{Seq: seq + m.base, ValidMs: (m.c.Duration - m.c.Margin).Milliseconds()})
}

// writeWatchdogOff tells the watchdog of an instance that it is not a primary now.
func (m *Manager) writeWatchdogOff(wf string) {
	if _, err := os.Stat(filepath.Clean(wf)); err != nil {
		return
	}
	m.wmu.Lock()
	defer m.wmu.Unlock()
	m.mu.Lock()
	m.seq++
	seq := m.seq
	m.mu.Unlock()
	m.writeFile(wf, WatchdogFile{Seq: seq + m.base, ValidMs: offValid.Milliseconds(), Off: true})
}

// DisarmWatchdog tells the watchdog of the group's instance that the instance must not be fenced
// for a lapsed lease file any more: it is not a primary now (a demotion that keeps it running). The
// caller does it before it stops writing the file. It is not for a group that merely has no standby: that
// is the refreshed file of writeWatchdogIdle.
func (m *Manager) DisarmWatchdog(group int32) {
	if wf := m.watchdogFile(group); wf != "" {
		m.writeWatchdogOff(wf)
	}
}

// enforced is Config.Enforced, and true for a group whose primary was given away (the hand-over marker is on disk, written by Relinquish and HoldBack before anything
// is stopped, so it also holds after a restart of kingresd): a relinquished primary that does not stop must be stopped by its lapsed lease, whether or not the plan of this
// server still lists a standby of the group (a plan push during a hard failover may have emptied the list), and its watchdog file must never be refreshed as idle.
func (m *Manager) enforced(group int32) bool {
	return m.c.Enforced(group) || markerExists(m.c.Dir, RelinquishedMarker, group)
}

// InstanceStarted is called by the instance manager when the primary instance of the group was started (a restart, config.restart, a start after a stop): the
// lease watchdog ends with its instance, and the next lease round is up to a renewal period away, so a switchover or a failover asked right after the start
// would find no watchdog (0.3.1; ADR 0064). It starts one at once, and only when this server holds a valid lease of the group and the group is
// enforced: the file the watchdog reads is written first, with the rest of that lease (never longer), so the new watchdog fences exactly when the one it
// replaces would have. A group whose lease is not held (lost, relinquished, not yet won) gets none here: the start gate keeps such an instance down, and the round
// that wins the lease starts the watchdog (afterAcquired). It never starts or stops an instance and takes no lock of the lease manager that a start holds.
func (m *Manager) InstanceStarted(group int32) {
	if !m.enforced(group) {
		return
	}
	m.mu.Lock()
	held := m.groups[group] != nil && m.groups[group].have && !m.groups[group].lost && m.c.Clock.Mono() < m.groups[group].validUntil-m.c.Margin
	m.mu.Unlock()
	if !held || markerExists(m.c.Dir, FencedMarker, group) || markerExists(m.c.Dir, RelinquishedMarker, group) {
		return
	}
	// The watchdog is started only after the file it reads was written: beside a stale file it would count a fresh validity from "seq changed".
	if m.writeWatchdogFile(group) {
		m.ensureWatchdog(group)
	}
}
