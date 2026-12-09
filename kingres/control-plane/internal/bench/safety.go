// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package bench

import (
	"context"
	"fmt"
	"path"
	"sort"
	"strings"
	"time"
)

// This file is the safety contract of a run on the developer machine (design
// 5.3). Its purpose is that a run can never take the machine down: what a run
// can write, use or start is bounded by its settings (by construction), and a
// watcher stops a run that nevertheless nears a limit (by watching).

const (
	MiB = int64(1) << 20
	GiB = int64(1) << 30

	// BudgetBytes is the size of the size-limited file system of Tier 0: both
	// the default and the hard maximum (decision P17-L1).
	BudgetBytes = 4 * GiB
	// WorkingShare is the share of the budget that the itemised sum may use.
	WorkingShare = 0.60
	// NoNewWorkPercent and StopPercent are the lines at which the watcher stops
	// starting new work and at which it heals and stops.
	NoNewWorkPercent = 65
	StopPercent      = 75
	// WatchInterval is how often the watcher samples.
	WatchInterval = 500 * time.Millisecond

	// OutsideWriteLimit is the drop of free space of /, /tmp or C: since the
	// start of the run that stops it (a write outside the budget, a crash
	// dump) when the run's own process tree wrote as much outside the budget
	// (see Judge). On a shared machine other jobs also lower the free space,
	// so a drop alone is not proof that the run wrote it.
	OutsideWriteLimit = 200 * MiB
	// OutsideWriteGlobalLimit is the much larger drop that stops a run
	// whoever caused it: it protects the disk of a shared machine and needs
	// no attribution.
	OutsideWriteGlobalLimit = 16 * GiB
	CFreeAtStart            = 40 * GiB
	CFreeDuring             = 25 * GiB
	// RootFreeFloor is the absolute free space of / (the virtual disk of WSL)
	// below which a run does not start and a running one is healed and stopped,
	// whoever used the space: the attribution of the outside-write check is
	// not an upper bound (it misses short-lived processes and processes
	// reparented out of the tree), so this floor is the check that does not
	// depend on it (review M2).
	RootFreeFloor = 8 * GiB

	// Memory lines on the WSL machine, as MemAvailable.
	MemStartMin = 6 * GiB
	MemNoNew    = 3 * GiB
	MemStop     = 2 * GiB

	// MaxProcessRSS is the largest resident size of any single process of a
	// run. No process may pass it.
	MaxProcessRSS = 2 * GiB
	// MaxProcesses is the largest number of processes of a run.
	MaxProcesses = 600
	// MaxWriteBytes is the cap on the total bytes written by a run.
	MaxWriteBytes = 24 * GiB

	HistoryCap    = 50 * MiB
	CollectorCap  = 30 * MiB
	PgbenchLogCap = 20 * MiB
)

// BudgetSettings are the settings from which the itemised sum is computed.
type BudgetSettings struct {
	Instances    int   // PostgreSQL instances (six for the product's own topology)
	DataDirMB    int64 // data directory after initdb, each
	MaxWALSizeMB int64 // max_wal_size
	WALOvershoot float64
	SlotKeepMB   int64 // max_slot_wal_keep_size
	LogMB        int64 // log files per instance (rotation size times two files)
	TableDataMB  int64 // table data of the data caps, all instances
	InstallMB    int64 // one private installation
	BinariesMB   int64
	HistoryMB    int64 // history, collector series and pgbench logs together
	TinyFSMB     int64 // the tiny file system of the full-disk nemesis
}

// Tier0Budget returns the settings that the design itemises in 5.3 rule 3.
func Tier0Budget() BudgetSettings {
	return BudgetSettings{
		Instances: 6, DataDirMB: 40, MaxWALSizeMB: 96, WALOvershoot: 1.5, SlotKeepMB: 48,
		LogMB: 20, TableDataMB: 200, InstallMB: 400, BinariesMB: 200,
		HistoryMB: 100, TinyFSMB: 128,
	}
}

// BudgetItem is one line of the table that the harness prints before a run.
type BudgetItem struct {
	Name    string
	Count   int
	EachMB  int64
	TotalMB int64
}

// BudgetTable computes the itemised sum.
func BudgetTable(s BudgetSettings) []BudgetItem {
	n := int64(s.Instances)
	wal := int64(float64(s.MaxWALSizeMB) * s.WALOvershoot)
	return []BudgetItem{
		{"data directory after initdb", s.Instances, s.DataDirMB, n * s.DataDirMB},
		{"WAL (max_wal_size with overshoot)", s.Instances, wal, n * wal},
		{"slot retention (max_slot_wal_keep_size)", s.Instances, s.SlotKeepMB, n * s.SlotKeepMB},
		{"log files", s.Instances, s.LogMB, n * s.LogMB},
		{"table data of the data caps", 0, 0, s.TableDataMB},
		{"one private installation", 1, s.InstallMB, s.InstallMB},
		{"prebuilt binaries", 0, 0, s.BinariesMB},
		{"history, collector series, pgbench logs", 0, 0, s.HistoryMB},
		{"tiny file system of the full-disk nemesis", 1, s.TinyFSMB, s.TinyFSMB},
	}
}

// CheckBudget refuses a run whose itemised sum exceeds the working share of
// the budget. It returns the table (to be printed) and the total in MB.
func CheckBudget(s BudgetSettings, budgetBytes int64) ([]BudgetItem, int64, error) {
	if budgetBytes <= 0 || budgetBytes > BudgetBytes {
		return nil, 0, fmt.Errorf("budget of %d bytes is outside 0 to %d: a larger budget needs a new decision of the owner", budgetBytes, BudgetBytes)
	}
	t := BudgetTable(s)
	var total int64
	for _, it := range t {
		total += it.TotalMB
	}
	// The items are counted in MB of 10^6 bytes, as the design counts them
	// (2,540 MB is 59 percent of 4 GiB only in that unit).
	limit := BudgetLimitMB(budgetBytes)
	if total > limit {
		return t, total, fmt.Errorf("the itemised sum of %d MB exceeds %.0f percent of the budget (%d MB): run refused", total, WorkingShare*100, limit)
	}
	return t, total, nil
}

// Tier0Request is what a Tier 0 run asks for; Check refuses what the contract
// does not allow (design 5.3 rule 5).
type Tier0Request struct {
	PgbenchScale   int
	KVRows         int64
	AnalyticMB     int64
	Servers        int
	Instances      int
	SystemsAtOnce  int
	Clients        int
	RatePerSec     float64 // 0 means unlimited, which is refused
	LoaderMBPerSec float64
	DurationSec    int
	PerTxLog       bool
	GOMAXPROCS     int
}

// Check returns every violation of the Tier 0 caps.
func (r Tier0Request) Check() []error {
	var errs []error
	bad := func(format string, a ...any) { errs = append(errs, fmt.Errorf(format, a...)) }
	if r.PgbenchScale > 5 {
		bad("pgbench scale %d exceeds 5", r.PgbenchScale)
	}
	if r.KVRows > 200000 {
		bad("kv rows %d exceed 200000", r.KVRows)
	}
	if r.AnalyticMB > 100 {
		bad("analytic data %d MB exceeds 100 MB", r.AnalyticMB)
	}
	if r.Servers > 3 {
		bad("%d servers exceed 3", r.Servers)
	}
	if r.Instances > 6 {
		bad("%d instances exceed 6", r.Instances)
	}
	if r.SystemsAtOnce > 1 {
		bad("%d systems at once: one system at a time", r.SystemsAtOnce)
	}
	if r.Clients > 16 {
		bad("%d clients exceed 16", r.Clients)
	}
	if r.RatePerSec <= 0 || r.RatePerSec > 200 {
		bad("rate %.0f per second is not in (0, 200]: every load is rate limited", r.RatePerSec)
	}
	if r.LoaderMBPerSec <= 0 || r.LoaderMBPerSec > 20 {
		bad("loader rate %.0f MB per second is not in (0, 20]", r.LoaderMBPerSec)
	}
	if r.PerTxLog && r.DurationSec > 60 {
		bad("per-transaction logs only for runs of at most 60 seconds, not %d", r.DurationSec)
	}
	if r.GOMAXPROCS == 0 || r.GOMAXPROCS > 2 {
		bad("GOMAXPROCS %d: the driver runs with 2", r.GOMAXPROCS)
	}
	return errs
}

// Sample is one reading of the watcher.
type Sample struct {
	BudgetUsed     int64 // bytes used in the budget file system
	BudgetTotal    int64
	RootFree       int64 // free bytes of /
	TmpFree        int64
	CFree          int64 // free bytes of C: seen through /mnt/c
	MemAvailable   int64
	HistoryBytes   int64
	CollectorBytes int64

	// BudgetDevWritten is the bytes written to the block device of the
	// budget file system so far (read by the Sampler; BudgetDevIdentity is
	// the device it was read from, BudgetDevKnown is false when it could not
	// be read).
	BudgetDevKnown    bool
	BudgetDevWritten  int64
	BudgetDevIdentity uint64

	// Attribution of writes (filled by the Watcher from the readings above
	// and the processes of the run): OwnWritten is what the run's own process
	// tree wrote since the watcher started (write_bytes of /proc/<pid>/io,
	// the processes that ended included) and BudgetDevWritten is then the
	// bytes that reached the budget device in the same time. Their difference
	// is an estimate of what the run wrote outside the budget file system
	// (not an upper bound: see OwnOutsideWrite).
	// OwnKnown is false when nothing was measured; Judge then uses the
	// free-space drop alone, as before.
	OwnKnown   bool
	OwnWritten int64
}

// Action is the watcher's decision.
type Action int

const (
	Continue Action = iota
	StopNewWork
	HealAndStop
)

func (a Action) String() string {
	return [...]string{"continue", "stop_new_work", "heal_and_stop"}[a]
}

// Decision is an action with its reason, recorded in the run.
type Decision struct {
	Action Action
	// Status is the run status when the action is HealAndStop.
	Status string
	Reason string
}

// CheckStart refuses to start a run when the machine is already too full.
func CheckStart(s Sample) error {
	if s.CFree < CFreeAtStart {
		return fmt.Errorf("free space of C: is %d GiB, at least %d GiB are needed to start", s.CFree/GiB, CFreeAtStart/GiB)
	}
	if s.RootFree < RootFreeFloor {
		return fmt.Errorf("free space of / is %d GiB, at least %d GiB are needed to start", s.RootFree/GiB, RootFreeFloor/GiB)
	}
	if s.MemAvailable < MemStartMin {
		return fmt.Errorf("MemAvailable is %d MiB, at least %d MiB are needed to start", s.MemAvailable/MiB, MemStartMin/MiB)
	}
	if s.BudgetTotal <= 0 || s.BudgetTotal > BudgetBytes {
		return fmt.Errorf("budget file system of %d bytes is outside the hard maximum of %d", s.BudgetTotal, BudgetBytes)
	}
	return nil
}

// Judge decides what to do with a reading, given the reading at the start.
// The most severe applicable decision wins.
func Judge(start, cur Sample) Decision {
	worst := Decision{Action: Continue}
	raise := func(a Action, status, reason string) {
		if a > worst.Action {
			worst = Decision{Action: a, Status: status, Reason: reason}
		}
	}
	if cur.BudgetTotal > 0 {
		used := cur.BudgetUsed * 100 / cur.BudgetTotal
		// Integer arithmetic: a share is reached when used*100 >= total*share.
		switch {
		case cur.BudgetUsed*100 >= cur.BudgetTotal*StopPercent:
			raise(HealAndStop, "budget_stop", fmt.Sprintf("budget file system %d percent used", used))
		case cur.BudgetUsed*100 >= cur.BudgetTotal*NoNewWorkPercent:
			raise(StopNewWork, "", fmt.Sprintf("budget file system %d percent used", used))
		}
	}
	if cur.RootFree < RootFreeFloor {
		raise(HealAndStop, "root_low", fmt.Sprintf("free space of / is %d GiB, below the floor of %d GiB", cur.RootFree/GiB, RootFreeFloor/GiB))
	}
	if cur.CFree < CFreeDuring {
		raise(HealAndStop, "c_low", fmt.Sprintf("free space of C: is %d GiB", cur.CFree/GiB))
	}
	for _, v := range []struct {
		name       string
		start, cur int64
	}{{"/", start.RootFree, cur.RootFree}, {"/tmp", start.TmpFree, cur.TmpFree}, {"C:", start.CFree, cur.CFree}} {
		if reason := outsideWrite(v.name, v.start-v.cur, cur); reason != "" {
			raise(HealAndStop, "outside_write", reason)
		}
	}
	switch {
	case cur.MemAvailable < MemStop:
		raise(HealAndStop, "memory_stop", fmt.Sprintf("MemAvailable is %d MiB", cur.MemAvailable/MiB))
	case cur.MemAvailable < MemNoNew:
		raise(StopNewWork, "", fmt.Sprintf("MemAvailable is %d MiB", cur.MemAvailable/MiB))
	}
	if cur.HistoryBytes >= HistoryCap {
		raise(HealAndStop, "history_cap", "the history file reached its cap")
	}
	if cur.CollectorBytes >= CollectorCap {
		raise(HealAndStop, "collector_cap", "the collector series reached their cap")
	}
	return worst
}

// OwnOutsideWrite is an estimate of what the run wrote outside the budget
// file system: everything its processes wrote, less what reached the budget
// file system's block device. It is NOT an upper bound (review M1): it misses
// processes that live for less than one tick of the watcher and processes that
// were reparented out of the tree, and journal writes of the budget device are
// slack in the subtraction. The two counters are also not exact (one counts
// when a page is dirtied, the other when a block is written). It is therefore
// only ever used together with a fall of free space, and the global bound and
// the floor of free space of / do not depend on it. A follow-up is accounting
// by cgroup or systemd scope, which follows every process of the run; it is
// not built. ok is false when the run's writes were not measured.
func OwnOutsideWrite(cur Sample) (n int64, ok bool) {
	if !cur.OwnKnown {
		return 0, false
	}
	n = cur.OwnWritten
	if cur.BudgetDevKnown {
		n -= cur.BudgetDevWritten
	}
	if n < 0 {
		n = 0
	}
	return n, true
}

// outsideWrite decides one volume. A fall above OutsideWriteGlobalLimit stops
// the run whoever wrote it. A fall above OutsideWriteLimit stops it when the
// run itself wrote more than OutsideWriteLimit outside the budget file system
// (so the fall can be its own), or when its writes were not measured; a fall
// of that size that the run's own writes cannot explain is another job's.
func outsideWrite(name string, fall int64, cur Sample) string {
	switch {
	case fall > OutsideWriteGlobalLimit:
		return fmt.Sprintf("free space of %s fell by %d MB (the global bound of %d MB, whoever wrote it)", name, fall/MiB, OutsideWriteGlobalLimit/MiB)
	case fall > OutsideWriteLimit:
		own, ok := OwnOutsideWrite(cur)
		if !ok {
			return fmt.Sprintf("free space of %s fell by %d MB", name, fall/MiB)
		}
		if own > OutsideWriteLimit {
			return fmt.Sprintf("free space of %s fell by %d MB and the run's own processes wrote %d MB outside the budget file system (%d MB written by them, %d MB of it into the budget device)", name, fall/MiB, own/MiB, cur.OwnWritten/MiB, cur.BudgetDevWritten/MiB)
		}
	}
	return ""
}

// WriteTracker adds up the write_bytes of the processes of a run over time.
// A process that has ended keeps what it wrote (its /proc entry is gone, its
// last reading stays), which a sum over the live processes would lose.
// Processes seen at the first reading count from that reading on; a process
// seen later started after it and counts from zero.
type WriteTracker struct {
	started          bool
	last             map[procKey][2]int64 // write_bytes and cancelled_write_bytes at the last reading
	total            int64                // the bytes that reached, or are on their way to, the storage: written less cancelled
	Gross, Cancelled int64
}

type procKey struct {
	pid   int
	start int64
}

// Observe takes one reading of the run's processes and returns the total
// written since the tracker's first reading.
func (t *WriteTracker) Observe(procs []ProcInfo) int64 {
	if t.last == nil {
		t.last = map[procKey][2]int64{}
	}
	for _, p := range procs {
		k := procKey{p.PID, p.StartTime}
		prev, seen := t.last[k]
		cur := [2]int64{p.WriteBytes, p.CancelledBytes}
		if !seen && !t.started {
			t.last[k] = cur // the baseline of a process of the first reading
			continue
		}
		if !seen {
			prev = [2]int64{} // started after the first reading: counts from zero
		}
		dw, dc := cur[0]-prev[0], cur[1]-prev[1]
		if dw < 0 {
			dw = 0
		}
		if dc < 0 {
			dc = 0
		}
		t.Gross += dw
		t.Cancelled += dc
		t.total += dw - dc
		if t.total < 0 {
			t.total = 0
		}
		t.last[k] = [2]int64{max(cur[0], prev[0]), max(cur[1], prev[1])}
	}
	t.started = true
	return t.total
}

// ProcInfo is one process of a run as read from /proc.
type ProcInfo struct {
	PID        int
	StartTime  int64 // clock ticks since boot, from /proc/<pid>/stat
	Name       string
	RSSBytes   int64
	WriteBytes int64
	// CancelledBytes is cancelled_write_bytes of /proc/<pid>/io: bytes counted in WriteBytes that never reached the storage (a file deleted or truncated before its pages were written).
	CancelledBytes int64
}

// JudgeProcesses applies the process rules: no process over MaxProcessRSS, at
// most MaxProcesses processes, at most MaxWriteBytes written in total.
func JudgeProcesses(procs []ProcInfo) Decision {
	if len(procs) > MaxProcesses {
		return Decision{HealAndStop, "process_cap", fmt.Sprintf("%d processes exceed %d", len(procs), MaxProcesses)}
	}
	var written int64
	for _, p := range procs {
		if p.RSSBytes > MaxProcessRSS {
			return Decision{HealAndStop, "process_memory", fmt.Sprintf("process %d (%s) holds %d MiB, above %d MiB", p.PID, p.Name, p.RSSBytes/MiB, MaxProcessRSS/MiB)}
		}
		written += p.WriteBytes
	}
	if written > MaxWriteBytes {
		return Decision{HealAndStop, "write_cap", fmt.Sprintf("%d GiB written exceed %d GiB", written/GiB, MaxWriteBytes/GiB)}
	}
	return Decision{Action: Continue}
}

// Sampler reads the machine. A fake is used in tests; the real one reads
// /proc and statfs inside WSL.
type Sampler interface {
	Sample() (Sample, error)
	Processes() ([]ProcInfo, error)
}

// Watcher runs the watcher loop.
type Watcher struct {
	Sampler Sampler
	Start   Sample
	// OnDecision is called for every non-Continue decision. HealAndStop ends
	// the loop after the call returns.
	OnDecision func(Decision)

	own        WriteTracker
	budgetSeen bool
	budgetDev  uint64
	budgetBase int64
}

// Run samples on every tick until the context ends or a HealAndStop decision
// is made, and returns the last decision. A failing sampler is itself a
// reason to stop: a watcher that cannot see must not let the run go on.
func (w *Watcher) Run(ctx context.Context, tick <-chan time.Time) Decision {
	last := Decision{Action: Continue}
	for {
		select {
		case <-ctx.Done():
			return last
		case <-tick:
		}
		d := w.step()
		if d.Action != Continue {
			last = d
			if w.OnDecision != nil {
				w.OnDecision(d)
			}
			if d.Action == HealAndStop {
				return d
			}
		}
	}
}

func (w *Watcher) step() Decision {
	cur, err := w.Sampler.Sample()
	if err != nil {
		return Decision{HealAndStop, "watcher_blind", "the sampler failed: " + err.Error()}
	}
	procs, err := w.Sampler.Processes()
	if err != nil {
		return Decision{HealAndStop, "watcher_blind", "the process reader failed: " + err.Error()}
	}
	// The attribution of writes: what the run's own processes wrote and what
	// reached the budget file system's device, both counted from the first
	// reading of this watcher.
	cur.OwnKnown, cur.OwnWritten = true, w.own.Observe(procs)
	if cur.BudgetDevKnown {
		if !w.budgetSeen || w.budgetDev != cur.BudgetDevIdentity {
			w.budgetSeen, w.budgetDev, w.budgetBase = true, cur.BudgetDevIdentity, cur.BudgetDevWritten
		}
		cur.BudgetDevWritten -= w.budgetBase
	}
	d := Judge(w.Start, cur)
	if pd := JudgeProcesses(procs); pd.Action > d.Action {
		d = pd
	}
	return d
}

// CheckEnv refuses a run whose environment would write outside the budget
// (design 5.3 rule 14). env is the environment the harness will start with;
// root is the mount point of the budget file system.
func CheckEnv(env map[string]string, root string) error {
	root = path.Clean(root)
	inside := func(p string) bool {
		p = path.Clean(p)
		return p == root || strings.HasPrefix(p, root+"/")
	}
	var bad []string
	for _, k := range []string{"HOME", "TMPDIR", "XDG_CACHE_HOME", "GOCACHE", "GOTMPDIR", "KINGRES_TEST_ROOT"} {
		v, ok := env[k]
		switch {
		case !ok || v == "":
			bad = append(bad, k+" is unset")
		case !path.IsAbs(v):
			bad = append(bad, k+" is not an absolute path")
		case !inside(v):
			bad = append(bad, k+" is outside the budget file system")
		}
	}
	if env["PSQL_HISTORY"] != "/dev/null" {
		bad = append(bad, "PSQL_HISTORY is not /dev/null")
	}
	if len(bad) > 0 {
		sort.Strings(bad)
		return fmt.Errorf("environment refused: %s", strings.Join(bad, "; "))
	}
	return nil
}

// CheckCorePattern applies design 5.3 rule 13. A pattern that is a path must
// lie inside the budget; a pipe or a relative pattern is allowed only when the
// probe showed that nothing was written.
func CheckCorePattern(pattern, root string, probeWroteNothing bool) error {
	pattern = strings.TrimSpace(pattern)
	// A pipe, or a relative name such as "core" (written into the working
	// directory of the crashing process, wherever that is), is allowed only when
	// the probe showed that nothing was written under the hard core limit of zero.
	if strings.HasPrefix(pattern, "|") || !strings.HasPrefix(pattern, "/") {
		if !probeWroteNothing {
			return fmt.Errorf("core_pattern %q is a pipe or a relative name and the probe did not show that nothing is written: run refused", pattern)
		}
		return nil
	}
	root = path.Clean(root)
	if !strings.HasPrefix(path.Clean(pattern), root+"/") {
		return fmt.Errorf("core_pattern %q is outside the budget file system: run refused", pattern)
	}
	return nil
}

// CheckPrefix refuses an installation prefix that is not private to the
// harness (rule 6): it must be inside the root and carry the marker file.
func CheckPrefix(prefix, root string, hasMarker bool) error {
	p, r := path.Clean(prefix), path.Clean(root)
	if !strings.HasPrefix(p, r+"/") {
		return fmt.Errorf("prefix %q is outside the harness root: refused", prefix)
	}
	if !hasMarker {
		return fmt.Errorf("prefix %q carries no harness marker: refused", prefix)
	}
	return nil
}

// CheckDestructiveHost is the guard of rule 10 for the scripts that are fatal
// on the wrong machine (sysrq, date, dmsetup, fallocate, iptables, tc): the
// host must be listed in rig.env AND carry the marker AND not be a WSL
// machine. Either refusal is enough.
func CheckDestructiveHost(host string, listed []string, markerPresent bool, procVersion string) error {
	found := false
	for _, h := range listed {
		if h == host {
			found = true
		}
	}
	if !found {
		return fmt.Errorf("host %q is not listed in rig.env: refused", host)
	}
	if !markerPresent {
		return fmt.Errorf("host %q carries no marker written by prepare-host.sh: refused", host)
	}
	if strings.Contains(strings.ToLower(procVersion), "microsoft") || strings.Contains(strings.ToLower(procVersion), "wsl") {
		return fmt.Errorf("host %q is a WSL machine: refused", host)
	}
	if strings.TrimSpace(procVersion) == "" {
		return fmt.Errorf("host %q: /proc/version could not be read: refused", host)
	}
	return nil
}

// Owned is the registry of processes the harness started, by id and start
// time. A pause or a kill acts only on a process in it (rule 8).
type Owned struct {
	m map[int]int64
}

// NewOwned returns an empty registry.
func NewOwned() *Owned { return &Owned{m: map[int]int64{}} }

// Register records a process that the harness started.
func (o *Owned) Register(pid int, startTime int64) { o.m[pid] = startTime }

// Forget removes a process.
func (o *Owned) Forget(pid int) { delete(o.m, pid) }

// neverSignal are names that the harness never signals whoever owns them: the
// WSL host processes (killing wsl.exe takes every WSL session down).
var neverSignal = []string{"wsl.exe", "wslhost.exe", "wslservice.exe", "wslg.exe", "init", "systemd", "sshd"}

// MaySignal reports whether the harness may pause or kill the process. The id
// alone is not enough: pids are reused, so the start time must match too.
func (o *Owned) MaySignal(p ProcInfo) error {
	for _, n := range neverSignal {
		if strings.EqualFold(p.Name, n) {
			return fmt.Errorf("process %d (%s) is never signalled", p.PID, p.Name)
		}
	}
	st, ok := o.m[p.PID]
	if !ok {
		return fmt.Errorf("process %d (%s) was not started by the harness", p.PID, p.Name)
	}
	if st != p.StartTime {
		return fmt.Errorf("process %d has another start time than the one recorded (pid reused): refused", p.PID)
	}
	return nil
}

// Wrap returns the command line that starts argv under the limits of rule 15:
// a wall-clock timeout, idle I/O class, low priority, a CPU set, and no core
// dump. The returned slice is for exec, never for a shell. timeout sends
// TERM first and KILL after a grace period; it never targets wsl.exe because
// the whole line runs inside the WSL machine.
func Wrap(argv []string, wall time.Duration, cpus string) ([]string, error) {
	if len(argv) == 0 {
		return nil, fmt.Errorf("empty command")
	}
	if wall <= 0 {
		return nil, fmt.Errorf("every command runs under a timeout")
	}
	if cpus == "" {
		return nil, fmt.Errorf("a CPU set is required")
	}
	out := []string{
		"timeout", "--kill-after=10", fmt.Sprintf("%d", int(wall.Seconds())),
		"prlimit", "--core=0:0",
		"nice", "-n", "10",
		"ionice", "-c", "3",
		"taskset", "-c", cpus,
	}
	return append(out, argv...), nil
}

// BudgetLimitMB is the working limit of the itemised sum for a budget, in MB
// of 10^6 bytes.
func BudgetLimitMB(budgetBytes int64) int64 {
	return int64(float64(budgetBytes) * WorkingShare / 1e6)
}
