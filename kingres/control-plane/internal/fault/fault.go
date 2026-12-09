// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package fault is the fault-injection hook of the tests. It exists so that a
// partition, a one-way cut or a clock step can be produced inside the process
// that is under test, deterministically, without firewall rules or root.
//
// It is off unless kingresd was started with fault-dir. When it is on, the file
// <dir>/faults.json is read (at most every 100 ms) and describes the faults:
//
//	{"blockOutbound": ["127.0.0.3"], "blockInbound": ["127.0.0.3"], "clockOffsetMs": 3600000}
//
// "blockOutbound" makes this server's calls to the listed servers fail as
// unreachable; "blockInbound" makes it drop (close without an answer) the
// internal calls that come from them; the word "*" means every server.
// "clockOffsetMs" shifts the wall clock of the clock package. The file is
// written atomically by the test harness. With fault-dir unset nothing is read
// and the checks are a single nil comparison.
//
// The hook is on the internal API and the peer client only; it never touches the
// REST API, the instances or the files of the data directory, so a test that
// uses it cannot fake anything but the network and the wall clock.
package fault

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// FileName is the name of the fault file inside the fault directory.
const FileName = "faults.json"

// Spec is the content of the fault file.
type Spec struct {
	BlockOutbound []string `json:"blockOutbound,omitempty"`
	BlockInbound  []string `json:"blockInbound,omitempty"`
	ClockOffsetMs int64    `json:"clockOffsetMs,omitempty"`
	// MonitorDiskUsedPercent, when above 0, replaces the disk use the monitor measures (a test of the alerts of a server whose system database is a standby).
	MonitorDiskUsedPercent float64 `json:"monitorDiskUsedPercent,omitempty"`
	// ForceEnforce makes the lease manager treat every group as having a standby
	// (self-fencing enforced), for tests that run before standbys exist.
	ForceEnforce bool `json:"forceEnforce,omitempty"`
	// DirectoryDelayMs holds a finishing server.add task for that long between reading the
	// servers of the cluster and writing the peer directory, which makes the window in
	// which another task introduces a server as wide as a test needs.
	DirectoryDelayMs int64 `json:"directoryDelayMs,omitempty"`
	// GrantDelayMs makes every lease request this server sends wait that long before it is
	// sent (then fail when the server is also blocked): a renewal round that takes long.
	GrantDelayMs int64 `json:"grantDelayMs,omitempty"`
	// LeaseBlackoutSeconds makes every lease request that this process sends to another server fail during the first that many seconds after the process was started (tests
	// only): the first lease rounds of a kingresd that was started again find no majority, as when every kingresd of the cluster is restarted at once (the restore of a cluster).
	LeaseBlackoutSeconds int `json:"leaseBlackoutSeconds,omitempty"`
	// FinishDelayMs holds a joining server between preparing its system database and
	// declaring itself a member.
	FinishDelayMs int64 `json:"finishDelayMs,omitempty"`
	// TaskExitPoint ends this process (as a kill does) when the task engine reaches that crash point
	// (task.Fault* names) of step TaskExitStep of a task of kind TaskExitKind; the tests of the failover use it
	// to end the leader at a step boundary. TaskExitStep -1 means any step.
	TaskExitPoint string `json:"taskExitPoint,omitempty"`
	TaskExitStep  int    `json:"taskExitStep,omitempty"`
	// FailoverPoint, with FailoverMode "fail" or "pause", makes the failover task fail (a code that is not retried) or pause
	// when it reaches "<step name>:before" (for example "Group 1: Make the catalog follow:before"): the tests of the failures
	// after the point of no return use it. Only tests write such a file.
	FailoverPoint string `json:"failoverPoint,omitempty"`
	FailoverMode  string `json:"failoverMode,omitempty"`
	// FailoverTimes limits how many times FailoverInjectionOnce fires for the point (the calls of the callee side, which a repeat
	// must meet healed); 0 means once.
	FailoverTimes int `json:"failoverTimes,omitempty"`
	// FailRewind makes the rebuild of an old primary treat pg_rewind as failed, so that the fallback (a new base backup)
	// is taken (the test of the old primary that comes back).
	FailRewind bool `json:"failRewind,omitempty"`
	// LedgerExitKind ends this process (as a kill does) at the write of the ledger publication of that kind ("tile", "frontier", "pending",
	// "checkpoint", "note", "state", "retired", "digest", "log"), after LedgerExitSkip writes of that kind since the fault was read: the tests of the
	// collector use it to cut a round at each of its writes.
	LedgerExitKind string `json:"ledgerExitKind,omitempty"`
	LedgerExitSkip int    `json:"ledgerExitSkip,omitempty"`
	// PreloadRestartKill lists instance ids of this server whose restart is cut short while the server has extra preload libraries: the instance is
	// stopped and the restart fails (the test of the rollback of a preload change).
	PreloadRestartKill []int `json:"preloadRestartKill,omitempty"`
	// The three faults below are read like every other fault of this file: only when the setting fault-dir (tests only) names a directory with the fault file; a nil
	// hook gives zero, so they do nothing in production (they are not behind the build tag kingres_testhooks).
	// PreloadRestartSlowStop makes the restart of a preload change take the instance down and keep it down for that many seconds, once per process (a stop whose
	// shutdown checkpoint is slow: the lease of the task, a row of the instance that is down, cannot be renewed meanwhile). PreloadRestartCoverSeconds, when set,
	// replaces the time that the step extends the lease for (tests only: the extension is minutes in production).
	PreloadRestartSlowStop     int `json:"preloadRestartSlowStop,omitempty"`
	PreloadRestartCoverSeconds int `json:"preloadRestartCoverSeconds,omitempty"`
	// InstanceStopTimeoutSeconds replaces the timeout of `pg_ctl stop` of a stop or restart of an instance (tests only: a shutdown that outlasts it).
	InstanceStopTimeoutSeconds int `json:"instanceStopTimeoutSeconds,omitempty"`
	// PreloadWriteDelaySeconds makes the write of the preload list on a server wait that many seconds before it begins (tests only: it keeps the write step open while a
	// standby is copied, the window of the standby/preload race).
	PreloadWriteDelaySeconds int `json:"preloadWriteDelaySeconds,omitempty"`
	// StandbyCreateDelaySeconds makes the first creation of a standby that this process makes wait that many seconds before the copy begins (tests only: it keeps
	// the record of a standby in the state creating for a known time). It fires once per process, and again after the fault was cleared.
	StandbyCreateDelaySeconds int `json:"standbyCreateDelaySeconds,omitempty"`
	// StandbyCopyExitPoint ends this process (as a kill does) when the creation of a standby instance on this server reaches that point ("dir-made", "marked", "copying"; see
	// instance.StandbySpec.Point), after StandbyCopyExitSkip reaches of it have passed (tests only: the creation is cut off at each point and the next reconcile must finish it).
	StandbyCopyExitPoint string `json:"standbyCopyExitPoint,omitempty"`
	StandbyCopyExitSkip  int    `json:"standbyCopyExitSkip,omitempty"`
	// WalMoveExitPoint ends this process (as a kill does) when the WAL move of an instance of this server reaches that point of its state machine
	// (walmove.Fault names: "before:stopped", "copy:3", "swap:renamed", "before:started", "recover:finish", ...): the cluster tests of the move cut it at every point (tests only).
	WalMoveExitPoint string `json:"walMoveExitPoint,omitempty"`
	// WalMoveExitSkip lets that many reaches of the point pass before the process ends (the second instance of a move reaches the same points as the first).
	WalMoveExitSkip int `json:"walMoveExitSkip,omitempty"`
	// WalMoveHoldPoint holds the move of an instance of this server at that point (the same names) for as long as the fault file names it, at most WalMoveHoldMaxMinutes
	// (default 30): the move then goes on. The tests of the guards of an instance under a move need a move that stands still (tests only).
	WalMoveHoldPoint      string `json:"walMoveHoldPoint,omitempty"`
	WalMoveHoldMaxMinutes int    `json:"walMoveHoldMaxMinutes,omitempty"`
	// WalMoveHoldSkip lets that many reaches of the hold point pass first (the second instance of a move holds while the first one has been moved).
	WalMoveHoldSkip int `json:"walMoveHoldSkip,omitempty"`
	// ClosureHoldPoint holds the closing task of a clone, a snapshot or a going back (phase 23) at that point of its closure ("closure:record:after", "closure:door:after",
	// "closure:quiet:after", "closure:copy:before", "closure:copy:after", "closure:open:before") for as long as the fault file names it, at most ClosureHoldMaxSeconds (default 60):
	// the tests of the closure (the message a client gets, a failover or a standby registration while the database is closed, a deadline) need a closure that stands
	// still (tests only). ClosureHoldSkip lets that many reaches of the point pass first.
	ClosureHoldPoint      string `json:"closureHoldPoint,omitempty"`
	ClosureHoldMaxSeconds int    `json:"closureHoldMaxSeconds,omitempty"`
	ClosureHoldSkip       int    `json:"closureHoldSkip,omitempty"`
	// ClosureExitPoint ends this process (as a kill does) when the closure of a closing task reaches that point (the names above), after ClosureExitSkip reaches of it have
	// passed: the cluster tests cut a clone, a snapshot and a going back at each point and the next leader, the startup scan or reopenDatabase must put the database back (tests only).
	ClosureExitPoint string `json:"closureExitPoint,omitempty"`
	ClosureExitSkip  int    `json:"closureExitSkip,omitempty"`
}

// Hook reads the fault file. A nil *Hook means "no faults" and is valid.
type Hook struct {
	path string
	now  func() time.Time
	// started is when the hook was made (the start of the process).
	started time.Time

	mu      sync.Mutex
	checked time.Time
	info    os.FileInfo // of the file that spec was read from
	spec    Spec
	// ledgerSeen counts the writes of the kind of the fault, from the moment the fault was first read.
	ledgerFor        string
	ledgerSkip       int
	ledgerSeen       int
	walMoveFor       string
	walMoveSkip      int
	walMoveSeen      int
	holdSeen         int
	holdFor          string
	holdSkip         int
	closureHoldFor   string
	closureHoldSkip  int
	closureHoldSeen  int
	closureExitFor   string
	closureExitSkip  int
	closureExitSeen  int
	slowStopFired    bool
	createDelayFired bool
	copyFor          string
	copySkip         int
	copySeen         int
	// onceKey and onceFired count the firings of FailoverInjectionOnce for the fault that is in force.
	onceKey   string
	onceFired int
}

// New returns a hook that polls dir, or nil when dir is empty.
func New(dir string) *Hook {
	if dir == "" {
		return nil
	}
	return &Hook{path: filepath.Join(dir, FileName), now: time.Now, started: time.Now()}
}

func (h *Hook) load() Spec {
	h.mu.Lock()
	defer h.mu.Unlock()
	// The file is read again when it is a different file (it is replaced by a rename, so a stat tells at once) and, as a backstop,
	// every 100 ms: a test that changes the faults and then starts work never sees the old ones (SetFaults of the harness relies on it).
	fi, serr := os.Stat(h.path)
	changed := (serr == nil) != (h.info != nil) || (serr == nil && (!os.SameFile(fi, h.info) || !fi.ModTime().Equal(h.info.ModTime()) || fi.Size() != h.info.Size()))
	if now := h.now(); changed || now.Sub(h.checked) >= 100*time.Millisecond {
		h.checked = now
		h.info = nil
		if serr == nil {
			h.info = fi
		}
		var s Spec
		if b, err := os.ReadFile(h.path); err == nil {
			_ = json.Unmarshal(b, &s) // a half-written or absent file means no faults
		}
		h.spec = s
	}
	return h.spec
}

func listed(list []string, server string) bool {
	for _, s := range list {
		if s == "*" || s == server {
			return true
		}
	}
	return false
}

// OutboundBlocked tells whether calls to server must fail.
func (h *Hook) OutboundBlocked(server string) bool {
	return h != nil && listed(h.load().BlockOutbound, server)
}

// InboundBlocked tells whether calls from server must be dropped.
func (h *Hook) InboundBlocked(server string) bool {
	return h != nil && listed(h.load().BlockInbound, server)
}

// ClockOffset is the step of the wall clock.
func (h *Hook) ClockOffset() time.Duration {
	if h == nil {
		return 0
	}
	return time.Duration(h.load().ClockOffsetMs) * time.Millisecond
}

// MonitorDiskUsed is the disk use in percent that the fault file asks the monitor to report (false: none).
func (h *Hook) MonitorDiskUsed() (float64, bool) {
	if h == nil {
		return 0, false
	}
	v := h.load().MonitorDiskUsedPercent
	return v, v > 0
}

// ForceEnforce tells the lease manager to enforce self-fencing for every group
// (a test stand-in for "the group has a standby").
func (h *Hook) ForceEnforce() bool {
	return h != nil && h.load().ForceEnforce
}

// RewindFails says that pg_rewind of an old primary must be treated as failed (FailRewind).
func (h *Hook) RewindFails() bool {
	return h != nil && h.load().FailRewind
}

// PreloadRestartKilled says that the restart of the instance must be cut short (PreloadRestartKill).
func (h *Hook) PreloadRestartKilled(id int) bool {
	if h == nil {
		return false
	}
	for _, x := range h.load().PreloadRestartKill {
		if x == id {
			return true
		}
	}
	return false
}

// DirectoryDelay is the pause of DirectoryDelayMs.
func (h *Hook) DirectoryDelay() time.Duration {
	if h == nil {
		return 0
	}
	return time.Duration(h.load().DirectoryDelayMs) * time.Millisecond
}

// FinishDelay is the pause of FinishDelayMs.
func (h *Hook) FinishDelay() time.Duration {
	if h == nil {
		return 0
	}
	return time.Duration(h.load().FinishDelayMs) * time.Millisecond
}

// GrantDelay is the pause of GrantDelayMs.
func (h *Hook) GrantDelay() time.Duration {
	if h == nil {
		return 0
	}
	return time.Duration(h.load().GrantDelayMs) * time.Millisecond
}

// LeaseBlackout tells whether the lease requests of this process to other servers must fail now: the fault file names LeaseBlackoutSeconds and the process is younger.
func (h *Hook) LeaseBlackout() bool {
	if h == nil {
		return false
	}
	n := h.load().LeaseBlackoutSeconds
	return n > 0 && h.now().Sub(h.started) < time.Duration(n)*time.Second
}

// TaskPoint is the crash hook of the task engine: it ends the process when the fault file asks for this point
// and step. Only tests write such a file.
func (h *Hook) TaskPoint(point string, _ int64, step int) {
	if h == nil {
		return
	}
	sp := h.load()
	if sp.TaskExitPoint == "" || sp.TaskExitPoint != point {
		return
	}
	if sp.TaskExitStep >= 0 && sp.TaskExitStep != step {
		return
	}
	os.Exit(137)
}

// holdThis counts the reaches of the hold point since the file named it and says whether this one is held (after WalMoveHoldSkip passes).
func (h *Hook) holdThis(sp Spec) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.holdFor != sp.WalMoveHoldPoint || h.holdSkip != sp.WalMoveHoldSkip {
		h.holdFor, h.holdSkip, h.holdSeen = sp.WalMoveHoldPoint, sp.WalMoveHoldSkip, 0
	}
	h.holdSeen++
	return h.holdSeen > h.holdSkip
}

// WalMovePoint is the crash hook of the WAL move: it ends the process when the fault file asks for this point. Only tests write such a file.
func (h *Hook) WalMovePoint(point string) error {
	if h == nil {
		return nil
	}
	sp := h.load()
	if sp.WalMoveHoldPoint != "" && sp.WalMoveHoldPoint == point && h.holdThis(sp) {
		max := time.Duration(sp.WalMoveHoldMaxMinutes) * time.Minute
		if max <= 0 {
			max = 30 * time.Minute
		}
		for end := time.Now().Add(max); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
			if h.load().WalMoveHoldPoint != point {
				break
			}
		}
		sp = h.load()
	}
	if sp.WalMoveExitPoint == "" || sp.WalMoveExitPoint != point {
		return nil
	}
	h.mu.Lock()
	if h.walMoveFor != sp.WalMoveExitPoint || h.walMoveSkip != sp.WalMoveExitSkip {
		h.walMoveFor, h.walMoveSkip, h.walMoveSeen = sp.WalMoveExitPoint, sp.WalMoveExitSkip, 0
	}
	h.walMoveSeen++
	hit := h.walMoveSeen > h.walMoveSkip
	h.mu.Unlock()
	if hit {
		os.Exit(137)
	}
	return nil
}

// ClosurePoint is the hook of the closure of a closing task (phase 23): it holds at the point that ClosureHoldPoint names, for as long as the fault file names it, and
// then ends the process when ClosureExitPoint names the point. A nil hook, and a point that no fault names, pass at once. Only tests write such a file.
func (h *Hook) ClosurePoint(point string) {
	if h == nil {
		return
	}
	sp := h.load()
	if sp.ClosureHoldPoint != "" && sp.ClosureHoldPoint == point && h.closureReach(&h.closureHoldFor, &h.closureHoldSkip, &h.closureHoldSeen, sp.ClosureHoldPoint, sp.ClosureHoldSkip) {
		max := time.Duration(sp.ClosureHoldMaxSeconds) * time.Second
		if max <= 0 {
			max = time.Minute
		}
		for end := time.Now().Add(max); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
			if h.load().ClosureHoldPoint != point {
				break
			}
		}
		sp = h.load()
	}
	if sp.ClosureExitPoint != "" && sp.ClosureExitPoint == point && h.closureReach(&h.closureExitFor, &h.closureExitSkip, &h.closureExitSeen, sp.ClosureExitPoint, sp.ClosureExitSkip) {
		os.Exit(137)
	}
}

// closureReach counts the reaches of a point since the file named it (with that skip) and says whether this one is past the skip.
func (h *Hook) closureReach(for_ *string, skip, seen *int, point string, want int) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if *for_ != point || *skip != want {
		*for_, *skip, *seen = point, want, 0
	}
	*seen++
	return *seen > *skip
}

// LedgerWrite is the crash hook of the writes of the ledger publication: it ends the process when the fault file asks for a write of this
// kind and the writes before it were let through. Only tests write such a file.
func (h *Hook) LedgerWrite(kind string) {
	if h == nil {
		return
	}
	sp := h.load()
	if sp.LedgerExitKind == "" || sp.LedgerExitKind != kind {
		return
	}
	h.mu.Lock()
	if h.ledgerFor != sp.LedgerExitKind || h.ledgerSkip != sp.LedgerExitSkip {
		h.ledgerFor, h.ledgerSkip, h.ledgerSeen = sp.LedgerExitKind, sp.LedgerExitSkip, 0
	}
	h.ledgerSeen++
	hit := h.ledgerSeen > h.ledgerSkip
	h.mu.Unlock()
	if hit {
		os.Exit(137)
	}
}

// FailoverInjection is the mode ("fail", "pause" or "") that the fault file asks for at this point of the failover task.
func (h *Hook) FailoverInjection(point string) string {
	if h == nil {
		return ""
	}
	sp := h.load()
	if sp.FailoverPoint == "" || sp.FailoverPoint != point {
		return ""
	}
	return sp.FailoverMode
}

// FailoverInjectionOnce is FailoverInjection for the callee side of the failover: it fires at most FailoverTimes times (once when
// the field is 0) for the fault that is in force, so that the repeat of the call meets the state a real interruption leaves.
func (h *Hook) FailoverInjectionOnce(point string) string {
	if h == nil {
		return ""
	}
	sp := h.load()
	if sp.FailoverPoint == "" || sp.FailoverPoint != point {
		return ""
	}
	key := sp.FailoverPoint + "|" + sp.FailoverMode + "|" + fmt.Sprint(sp.FailoverTimes)
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.onceKey != key {
		h.onceKey, h.onceFired = key, 0
	}
	limit := sp.FailoverTimes
	if limit <= 0 {
		limit = 1
	}
	if h.onceFired >= limit {
		return ""
	}
	h.onceFired++
	return sp.FailoverMode
}

// PreloadRestartSlowStopFor is the pause of PreloadRestartSlowStop, returned once per process (zero afterwards and when the fault is not set).
func (h *Hook) PreloadRestartSlowStopFor() time.Duration {
	if h == nil {
		return 0
	}
	s := h.load().PreloadRestartSlowStop
	h.mu.Lock()
	defer h.mu.Unlock()
	if s <= 0 {
		h.slowStopFired = false // the fault is gone: the next one fires again
		return 0
	}
	if h.slowStopFired {
		return 0
	}
	h.slowStopFired = true
	return time.Duration(s) * time.Second
}

// PreloadRestartCover is PreloadRestartCoverSeconds (zero: the production value).
func (h *Hook) PreloadRestartCover() time.Duration {
	if h == nil {
		return 0
	}
	return time.Duration(h.load().PreloadRestartCoverSeconds) * time.Second
}

// InstanceStopTimeout is InstanceStopTimeoutSeconds (zero: the timeout of the manager).
func (h *Hook) InstanceStopTimeout() time.Duration {
	if h == nil {
		return 0
	}
	return time.Duration(h.load().InstanceStopTimeoutSeconds) * time.Second
}

// PreloadWriteDelay is PreloadWriteDelaySeconds (zero: no delay).
func (h *Hook) PreloadWriteDelay() time.Duration {
	if h == nil {
		return 0
	}
	return time.Duration(h.load().PreloadWriteDelaySeconds) * time.Second
}

// StandbyCreateDelay is StandbyCreateDelaySeconds, returned once per process (zero afterwards and when the fault is not set).
func (h *Hook) StandbyCreateDelay() time.Duration {
	if h == nil {
		return 0
	}
	s := h.load().StandbyCreateDelaySeconds
	h.mu.Lock()
	defer h.mu.Unlock()
	if s <= 0 {
		h.createDelayFired = false
		return 0
	}
	if h.createDelayFired {
		return 0
	}
	h.createDelayFired = true
	return time.Duration(s) * time.Second
}

// StandbyCopyPoint is the crash hook of the creation of a standby instance: it ends the process when the fault file asks for this point and the reaches
// before it were let through. Only tests write such a file; with no hook or no fault it does nothing.
func (h *Hook) StandbyCopyPoint(point string) {
	if h == nil {
		return
	}
	sp := h.load()
	if sp.StandbyCopyExitPoint == "" || sp.StandbyCopyExitPoint != point {
		return
	}
	h.mu.Lock()
	if h.copyFor != sp.StandbyCopyExitPoint || h.copySkip != sp.StandbyCopyExitSkip {
		h.copyFor, h.copySkip, h.copySeen = sp.StandbyCopyExitPoint, sp.StandbyCopyExitSkip, 0
	}
	h.copySeen++
	hit := h.copySeen > h.copySkip
	h.mu.Unlock()
	if hit {
		os.Exit(137)
	}
}
