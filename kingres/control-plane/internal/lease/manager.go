// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package lease

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clock"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ha"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pki"
)

// Names of the states in ha.LeaseInfo.State.
const (
	StateHeld    = "held"
	StateLost    = "lost"
	StateGranted = "granted"
	StateNone    = "none"
)

// Audit action names of the lease events (contract 0.7.0 adds them to AuditAction).
const (
	AuditLeaseLost     = "leaseLost"
	AuditLeaseFenced   = "leaseFenced"
	AuditLeaseAcquired = "leaseAcquired"
)

// Topology is what the holder needs from the catalog.
type Topology struct {
	// Groups are the shard groups whose primary instance this server runs.
	Groups []int32 `json:"groups"`
	// Members are the server ids of every server of the cluster (this one
	// included): the majority is counted over them.
	Members []string `json:"members"`
}

// Source reads the topology (the local copy of the catalog).
type Source interface {
	Topology(ctx context.Context) (Topology, error)
}

// Voter asks another server's grantor.
type Voter interface {
	Grant(ctx context.Context, server string, req Request) (Reply, error)
}

// Instance is the primary instance the lease protects.
type Instance interface {
	Running(ctx context.Context) (bool, error)
	Start(ctx context.Context) error
	StopImmediate(ctx context.Context) error
}

// Config configures a Manager.
type Config struct {
	Self                    string
	Clock                   clock.Clock
	Duration, Renew, Margin time.Duration
	Grantor                 *Grantor
	Voter                   Voter
	Source                  Source
	Instance                Instance
	// InstanceFor returns the primary instance of a group this server runs; it replaces
	// Instance when set (after a failover a server runs primaries that are not
	// instance 1). false: no instance of this server serves the group now.
	InstanceFor func(group int32) (Instance, bool)
	// Unattributed returns the instances that may be the primary of the group but that the role files cannot
	// attribute to it (a role file that cannot be read, two directories claiming the group, a role file that names
	// another group than the catalog): the lease fails closed for them (F2-06). A fence stops them, a hand-over of
	// the lease is refused while one runs.
	Unattributed func(group int32) []Instance
	// FenceAlso returns the instances that a fence of the group stops as well, although they are not its primary and do not hold back a
	// hand-over: directories whose promotion may still be running (ADR 0091).
	FenceAlso func(group int32) []Instance
	// Enforced tells whether losing the lease of the group stops the instance (a
	// group with a standby). It is asked at the moment of the decision.
	Enforced func(group int32) bool
	// OnFenceFailed, when set, is called every time a stop of a primary whose lease is lost fails (the alert
	// oldPrimaryNotStopped of the design, 6.4).
	OnFenceFailed func(group int32, err error)
	// Dir holds the fence marker and the cached topology (the lease directory).
	Dir string
	// WatchdogFile is the file the watchdog reads (empty: no watchdog).
	WatchdogFile string
	// WatchdogFileFor and EnsureWatchdogFor are the per group forms of the two fields
	// around this one: each primary instance has its own lease file and its own watchdog.
	WatchdogFileFor   func(group int32) string
	EnsureWatchdogFor func(group int32)
	// EnsureWatchdog makes sure the watchdog runs next to the instance; called
	// after a successful renewal of an enforced group.
	EnsureWatchdog func()
	// Epoch is the epoch in the role file of this server's primary of the group, and SetEpoch writes it there, flushed (epoch.go). Both nil: no epochs.
	Epoch    func(group int32) int64
	SetEpoch func(group int32, epoch int64) error
	// ForgetEpoch takes the epoch out of that role file, after a rollback to a version without epochs (rollback.go).
	ForgetEpoch func(group int32) error
	// Directories are the groups of which this server has a primary directory with an epoch: they wait for and renew their lease whatever
	// the catalog copy says, so that the directory and its epoch decide, and not a cache.
	Directories func() []int32
	// Activate says that the epoch rule may be switched on for the group: every member runs 0.6.0 and the group has a standby.
	Activate func(group int32) bool
	// ActivationWaits names the servers that are not known to keep epochs (nil: not told).
	ActivationWaits func() []string
	// AdoptionIdle replaces the lifetime of an idle holder adoption (0: AdoptionIdle).
	AdoptionIdle time.Duration
	// Now is the clock of the claims (nil: the system clock).
	Now func() time.Time
	// Audit records an audited event (nil: none).
	Audit func(ctx context.Context, action string, group int32, detail string)
	Log   *slog.Logger
}

type groupState struct {
	// validUntil is the end of the lease on this server's monotonic clock: the
	// start of the renewal round that obtained it plus the duration.
	validUntil time.Duration
	have       bool
	// roundDone is set when the first round after start has finished, whatever
	// its outcome: until then the instance is not judged (see Check).
	roundDone bool
	lost      bool
	// lastFence is when a fence of this group was last tried while the lease stayed lost (F2-05).
	lastFence  time.Duration
	triedFence bool
	// rounds counts the finished rounds; refused and waitMs are what the last round that did not
	// reach a majority learned (AdoptionStatus).
	rounds  int
	refused map[string]string
	waitMs  int64
	// What the log says when the lease is lost, so that a loss is explained by what the rounds saw: when the last round started
	// and how long it took (monotonic), how many grantors answered yes, and when a round last reached a majority.
	lastStart, lastTook, lastOKStart time.Duration
	lastGranted                      int
	// data and epoch say what the last round that reached a majority was made for: a data directory, and its epoch.
	data  bool
	epoch int64
	// quietUntil: no round before it, after a refusal for a higher epoch.
	quietUntil time.Duration
}

// Manager is the holder side of the lease protocol. It implements ha.Leases.
type Manager struct {
	c Config

	mu     sync.Mutex
	groups map[int32]*groupState
	topo   Topology
	haveT  bool
	seq    uint64
	base   uint64 // distinguishes the sequence numbers of one process start from the next

	// wmu is held while the watchdog file of a group is written, from the reading of the state to the end of the write (F6-05); it is taken before mu.
	wmu sync.Mutex
	// fmu orders the writes of the small state files (topology cache, enforced record); they are written without mu.
	fmu sync.Mutex
	// topoSeq numbers the topologies that were taken into the cache (under mu); savedSeq is the newest one that reached the cache file (under fmu): the file is written
	// outside mu, and a write that was overtaken by a newer one is dropped, so the file never goes back to an older topology.
	topoSeq  uint64
	savedSeq uint64

	op sync.Mutex // serializes fencing and starting the instance

	// rmus holds, per group, the lock a renewal round of that group keeps while it runs; a release takes it after the group
	// is marked as given up, so that a renewal sent before the release cannot be received by a grantor after it (FO-13).
	// The rounds of different groups run side by side (phase 5 review M2), so each group has its own lock; rsem bounds how
	// many rounds run at once.
	rmus map[int32]*sync.Mutex
	// rsem is taken before a round lock (a group that waits in the queue holds nothing a release waits for), and hands its
	// places on in the order of asking (phase 5 review M-C).
	rsem *fairSem
	// renewing is the set of groups with a round that runs or waits for a place (the loop starts no second one).
	renewing map[int32]bool

	// fl counts the renewal requests that are on their way to a grantor (flights.go).
	fl flights

	// starting is set while the instance is being started after the lease was won;
	// the start runs beside the renewal rounds, so that the lease is renewed while
	// PostgreSQL starts or recovers. wg tracks it (tests wait on it).
	starting map[int32]bool
	// fencing is set from the moment a fence of the group begins until its stop has ended. A round that wins the
	// lease in that time must not start the instance: the start would find it still running (and do nothing),
	// the stop would then end it, and the markers the start removed would leave nothing to start it again.
	fencing map[int32]bool
	// fenceRun is set from the moment Check hands a fence of the group to a goroutine until that goroutine ended: a second
	// fence of the same group is never started while one runs (phase 5 review M-A).
	fenceRun map[int32]bool
	wg       sync.WaitGroup
	// enf is what the lease manager last knew about which groups are enforced
	// (loaded lazily from the lease directory, see recordEnforced).
	enf map[int32]bool
	// adopted are the groups renewed although the catalog does not name this server as
	// their primary (adopt.go); relinq the groups whose lease was given up and is not renewed.
	adopted map[int32]*adoption
	relinq  map[int32]bool
	// ambWarned is when the warning about an unattributed instance of the group was last logged.
	ambWarned map[int32]time.Duration
	// heldWhy is, per group, why the epochs keep the primary of this server back ("" when they do not).
	heldWhy map[int32]string
	// retakeWhy is why a held primary was not given its group back (RetakeUnused).
	retakeWhy map[int32]string
	// markMu orders the writers of the hand-over marks with the retake that ends one; markGen tells a mark that was written again from the one that was read.
	// handing counts the hand-overs of a group that run now (guarded by markMu too).
	markMu  sync.Mutex
	markGen map[int32]uint64
	handing map[int32]int
	atStep  func(string) // tests only
	// claimWhy is, per group, why a claim waits or was dropped; it is shown before heldWhy.
	claimWhy map[int32]string
	// restored is, per group, since when a claim of a restore is still to be made.
	restored map[int32]time.Time
	// started is when the manager was made, on the clock of the claims.
	started time.Time
	// startAnyRound switches off the guard that nothing starts under a lease without a data directory; only the model test sets it.
	startAnyRound bool
	// fenceFail is the set of groups whose last fence could not stop an instance (the alert oldPrimaryNotStopped, F2-05).
	fenceFail map[int32]bool
}

const (
	topologyFile = "topology.json"
	// FencedMarker is the name of the file whose presence means "this primary was
	// fenced and may not start without a lease". The watchdog writes it too.
	FencedMarker = "fenced"
)

// New builds a manager.
func New(c Config) (*Manager, error) {
	if c.Duration <= c.Margin || c.Renew <= 0 || c.Margin <= 0 {
		return nil, errors.New("lease: duration must exceed the margin, renew and margin must be positive")
	}
	if c.Log == nil {
		c.Log = slog.New(slog.DiscardHandler)
	}
	if c.Enforced == nil {
		c.Enforced = func(int32) bool { return false }
	}
	if err := os.MkdirAll(c.Dir, 0o700); err != nil {
		return nil, fmt.Errorf("lease: creating %s: %w", c.Dir, err)
	}
	m := &Manager{c: c, rmus: map[int32]*sync.Mutex{}, rsem: newFairSem(maxParallelRounds), renewing: map[int32]bool{}, groups: map[int32]*groupState{}, starting: map[int32]bool{}, fencing: map[int32]bool{}, fenceRun: map[int32]bool{}, adopted: map[int32]*adoption{}, relinq: map[int32]bool{}, base: uint64(time.Now().UnixNano())}
	m.started = m.now()
	m.loadRelinquished()
	if b, err := os.ReadFile(filepath.Join(c.Dir, topologyFile)); err == nil {
		var t Topology
		if json.Unmarshal(b, &t) == nil {
			m.topo, m.haveT = t, true
		}
	}
	return m, nil
}

// Gate is the start gate of the instance manager (instance.Manager.SetStartGate):
// an instance whose lease was lost, or that waits for its lease since kingresd
// started (the wait marker), does not start until the manager holds a lease and
// removes the marker. A standby instance this server runs for another server's
// group belongs to that group's lease, not to this one, and is never held back.
func Gate(dir string, primaryGroup func(id int) (group int32, primary bool)) func(id int) error {
	return func(id int) error {
		group, primary := primaryGroup(id)
		if !primary {
			return nil
		}
		if markerExists(dir, RelinquishedMarker, group) {
			return fmt.Errorf("%w: this server gave the lease of the group up", instance.ErrLeaseRequired)
		}
		if markerExists(dir, FencedMarker, group) {
			return fmt.Errorf("%w: the lease of the group was lost", instance.ErrLeaseRequired)
		}
		if waitMarkerExists(dir, group) {
			return fmt.Errorf("%w: the lease of the group is not held yet", instance.ErrLeaseRequired)
		}
		return nil
	}
}

func majority(members []string) int { return len(members)/2 + 1 }

func (m *Manager) state(g int32) *groupState {
	s := m.groups[g]
	if s == nil {
		s = &groupState{}
		m.groups[g] = s
	}
	return s
}

// maxParallelRounds bounds how many renewal rounds of different groups run at the same time.
const maxParallelRounds = 8

// rmuFor returns the round lock of a group.
func (m *Manager) rmuFor(g int32) *sync.Mutex {
	m.mu.Lock()
	defer m.mu.Unlock()
	l := m.rmus[g]
	if l == nil {
		l = &sync.Mutex{}
		m.rmus[g] = l
	}
	return l
}

// Renew reads the topology and runs one renewal round for every group this server runs the primary of, and returns when
// all of them ended. The lease obtained is valid from the START of the round, never from the moment the answers arrived.
func (m *Manager) Renew(ctx context.Context) {
	m.refreshTopology(ctx)
	m.renewGroups(ctx, true)
}

// refreshTopology reads the catalog's list of groups and members into the cache the rounds use. The catalog is read
// within one renewal period: a catalog that does not answer (its instance is busy, or starting again) must not keep the
// rounds from being asked, the cached topology serves (as for any error), or the lease runs out because nothing asked for
// it. Run calls it from a loop of its own, so that a slow catalog never delays a round (phase 5 review M2).
func (m *Manager) refreshTopology(ctx context.Context) {
	tctx, tcancel := context.WithTimeout(ctx, max(m.c.Renew, 500*time.Millisecond))
	topo, err := m.c.Source.Topology(tctx)
	tcancel()
	if err != nil {
		return
	}
	// File work never runs under m.mu: every round, every check and the answers of Info and Confirming take it, and a disk that stalls
	// (a checkpoint, a backup, a full volume) must not hold them, or a lease that every grantor still honours is judged lost.
	migrateLegacyMarkers(m.c.Dir, topo.Groups)
	m.mu.Lock()
	changed := !sameTopology(m.topo, topo)
	m.topo, m.haveT = topo, true
	var saved []byte
	var seq uint64
	if changed {
		m.topoSeq++
		seq = m.topoSeq
		saved = m.topologyBytesLocked()
	}
	m.mu.Unlock()
	if saved != nil {
		m.saveTopology(seq, saved)
	}
	m.dropStatesOfOtherServers()
}

// dropStatesOfOtherServers forgets the lease state of a group that this server does not run the primary of any more: the catalog does not name it, nothing of this
// server's serves it, it is not adopted, not given up and no start or fence of it is on its way. Without it the state of a group whose primary was failed over (or
// switched over) and rebuilt as a standby here stays "lost" for ever once its lease ran out: the console shows a critical "A group lease was lost" alert, saying the
// primary was stopped, for a group of another server, and it never closes.
func (m *Manager) dropStatesOfOtherServers() {
	m.mu.Lock()
	var cands []int32
	for g := range m.groups {
		if m.servesLocked(g) {
			continue
		}
		cands = append(cands, g)
	}
	m.mu.Unlock()
	for _, g := range cands {
		if len(m.instancesOf(g)) > 0 {
			continue
		}
		m.mu.Lock()
		if !m.servesLocked(g) {
			delete(m.groups, g)
		}
		m.mu.Unlock()
	}
}

// servesLocked says that the group is this server's to judge: the catalog names it, or it is adopted, given up, or a start or a fence of it runs.
func (m *Manager) servesLocked(g int32) bool {
	if slices.Contains(m.directories(), g) || slices.Contains(m.topo.Groups, g) || m.adopted[g] != nil || m.relinq[g] || m.starting[g] || m.fencing[g] || m.fenceRun[g] {
		return true
	}
	return false
}

// renewGroups runs a round for every group from the cached topology, side by side (at most maxParallelRounds at once):
// the rounds of the groups of one server must not wait for each other, or the lease of a later group lapses although
// every round succeeds (phase 5 review M2). With wait the call returns when every round ended; without it a group whose
// previous round still runs is skipped (its next round follows at the next tick) and the rounds go on in the background,
// tracked by m.wg.
func (m *Manager) renewGroups(ctx context.Context, wait bool) {
	m.mu.Lock()
	t, ok := m.topo, m.haveT
	var groups []int32
	if ok {
		groups = m.groupsToRenewLocked(t)
	}
	m.mu.Unlock()
	if !ok {
		return
	}
	var local sync.WaitGroup
	for _, g := range groups {
		if wait {
			local.Add(1)
			go func() { defer local.Done(); m.renewOne(ctx, g) }()
			continue
		}
		m.mu.Lock()
		busy := m.renewing[g]
		m.renewing[g] = true
		m.mu.Unlock()
		if busy {
			continue // the round of this group is still on its way (or waits for a place)
		}
		m.wg.Add(1)
		go func() {
			defer m.wg.Done()
			defer func() { m.mu.Lock(); delete(m.renewing, g); m.mu.Unlock() }()
			m.renewOne(ctx, g)
		}()
	}
	local.Wait()
}

// renewOne runs the round of one group. It takes a place of the semaphore first and the round lock of the group after it:
// a group that waits for a place holds no lock, so ReleaseGroup waits only for a round of its own group that really runs
// (phase 5 review M-C). The topology is read once both are held, not the one of the start of the pass: after a wait in the
// queue it may be several round times old, and a group removed or moved meanwhile must not be renewed.
func (m *Manager) renewOne(ctx context.Context, g int32) {
	if !m.rsem.acquire(ctx) {
		return
	}
	defer m.rsem.release()
	rl := m.rmuFor(g)
	rl.Lock()
	// A group that was released or handed over meanwhile is not asked for (F2-02). The check is made with the round lock
	// held, which ReleaseGroup waits for.
	m.warnUnattributed(g)
	if t, ok := m.topologyNow(); ok && m.mayRenew(g, t) {
		m.round(ctx, g, m.memberList())
	}
	rl.Unlock()
	// A group that is not enforced keeps its watchdog file fresh whether or not the round succeeded (FO-01).
	if wf := m.watchdogFile(g); wf != "" && !m.enforced(g) {
		m.writeWatchdogIdle(wf)
	}
}

// touchIdle refreshes the watchdog file of every group of this server that is not enforced.
func (m *Manager) touchIdle() {
	m.mu.Lock()
	t := m.topo
	groups := append([]int32(nil), t.Groups...)
	for g := range m.adopted {
		groups = append(groups, g)
	}
	m.mu.Unlock()
	for _, g := range groups {
		if wf := m.watchdogFile(g); wf != "" && !m.enforced(g) {
			m.writeWatchdogIdle(wf)
		}
	}
}

// mayRenew says whether a round for the group may be sent now: not for a group that was relinquished, and not for one
// that is neither in the catalog's list nor adopted any more.
func (m *Manager) mayRenew(g int32, t Topology) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.relinq[g] {
		return false
	}
	if st := m.groups[g]; st != nil && st.quietUntil > m.c.Clock.Mono() && m.adopted[g] == nil && !markerExists(m.c.Dir, ClaimMarker, g) {
		return false
	}
	for _, x := range t.Groups {
		if x == g {
			return true
		}
	}
	return m.adopted[g] != nil || slices.Contains(m.directories(), g)
}

func (m *Manager) directories() []int32 {
	if m.c.Directories == nil {
		return nil
	}
	return m.c.Directories()
}

func sameTopology(a, b Topology) bool {
	if len(a.Groups) != len(b.Groups) || len(a.Members) != len(b.Members) {
		return false
	}
	for i := range a.Groups {
		if a.Groups[i] != b.Groups[i] {
			return false
		}
	}
	for i := range a.Members {
		if a.Members[i] != b.Members[i] {
			return false
		}
	}
	return true
}

// topologyBytesLocked is the content of the topology cache file; the caller holds m.mu and writes it with saveTopology after it let go.
func (m *Manager) topologyBytesLocked() []byte {
	sort.Slice(m.topo.Members, func(i, j int) bool { return m.topo.Members[i] < m.topo.Members[j] })
	b, _ := json.Marshal(m.topo)
	return b
}

// saveTopology writes the cache file, without m.mu (fmu orders the writers). Only a topology newer than the last one written is written: two refreshes that ran side by
// side may reach the file in the other order than they took the topology.
func (m *Manager) saveTopology(seq uint64, b []byte) {
	m.fmu.Lock()
	defer m.fmu.Unlock()
	if seq <= m.savedSeq {
		return
	}
	m.savedSeq = seq
	if err := pki.WriteFile(filepath.Join(m.c.Dir, topologyFile), b, 0o600); err != nil {
		m.c.Log.Warn("caching the lease topology", "error", err)
	}
}

func (m *Manager) round(ctx context.Context, group int32, members []string) {
	start := m.c.Clock.Mono()
	need := majority(members)
	req := m.roundRequest(ctx, group, members)
	rctx, cancel := context.WithTimeout(ctx, m.c.Duration-m.c.Margin)
	defer cancel()
	type vote struct {
		server  string
		granted bool
		reply   Reply
	}
	results := make(chan vote, len(members))
	for _, s := range members {
		m.fl.add(group)
		go func() {
			defer m.fl.done(group)
			if s == m.c.Self {
				r, err := m.c.Grantor.Decide(m.c.Self, req, m.c.Duration)
				results <- vote{s, err == nil && r.Granted, r}
				return
			}
			r, err := m.c.Voter.Grant(rctx, s, req)
			results <- vote{s, err == nil && r.Granted, r}
		}()
	}
	granted := 0
	ok := false
	refused := map[string]string{}
	var waits []int64
	var higher Reply
	blank, rolled := 0, 0
	for i := 0; i < len(members); i++ {
		v := <-results
		if v.reply.Epoch > higher.Epoch {
			higher = v.reply
		}
		if v.reply.Blank && !v.granted {
			blank++
		}
		if v.reply.RolledBack && !v.granted {
			rolled++
		}
		if v.granted {
			granted++
		} else if v.reply.Holder != "" {
			refused[v.server] = v.reply.Holder
			waits = append(waits, v.reply.WaitMs)
		}
		if granted >= need {
			ok = true
			break
		}
	}
	var waitMs int64
	if !ok && len(waits) >= need-granted && need-granted > 0 {
		sort.Slice(waits, func(i, j int) bool { return waits[i] < waits[j] })
		waitMs = waits[need-granted-1]
	}
	m.mu.Lock()
	st := m.state(group)
	st.roundDone = true
	st.rounds++
	st.lastStart, st.lastTook, st.lastGranted = start, m.c.Clock.Mono()-start, granted
	if ok {
		st.lastOKStart = start
		st.refused, st.waitMs = nil, 0
	} else {
		st.refused, st.waitMs = refused, waitMs
	}
	wasLost := st.lost
	if ok {
		st.data, st.epoch = !req.NoData, req.Epoch
	}
	if ok && start+m.c.Duration > st.validUntil {
		st.validUntil, st.have = start+m.c.Duration, true
	}
	valid := st.have && m.c.Clock.Mono() < st.validUntil-m.c.Margin
	if ok && valid {
		st.lost = false
		delete(m.fenceFail, group) // the lease is held again: nothing to stop
	}
	m.mu.Unlock()
	if !ok {
		m.refused(ctx, group, req, higher, blank, rolled)
		return
	}
	m.setHeld(group, "")
	if !valid {
		return
	}
	if !req.NoData {
		m.wonData(ctx, group, req)
	}
	m.acquired(ctx, group, wasLost, req.NoData && !m.startAnyRound)
}

// acquired runs after a round that left a valid lease.
func (m *Manager) acquired(ctx context.Context, group int32, wasLost, noData bool) {
	m.writeWatchdogFile(group)
	enforced := m.enforced(group)
	m.recordEnforced(group, enforced)
	m.mu.Lock()
	if m.starting[group] {
		m.mu.Unlock()
		return // the start that is under way finishes the work below
	}
	if m.fencing[group] {
		// A fence is stopping the primary right now. Its marker is on disk, so the next round that holds the lease
		// starts the instance once the stop has ended; starting now would race with the stop.
		m.mu.Unlock()
		return
	}
	if Waiting(m.c.Dir, group) && !noData {
		// The primary was fenced, or kingresd found it stopped at its start while the
		// lease is enforced: the lease is held, so it may start. This runs beside the
		// next rounds: a start with crash recovery can take longer than a lease.
		m.starting[group] = true
		m.wg.Add(1)
		m.mu.Unlock()
		go func() {
			defer m.wg.Done()
			m.startPrimary(ctx, group, wasLost)
		}()
		return
	}
	m.mu.Unlock()
	m.afterAcquired(ctx, group, wasLost)
}

// startPrimary removes the markers, starts the instance and finishes what
// acquired does for a running one. A failed start puts the markers back, so that
// nothing but this path starts the primary and the next round tries again.
func (m *Manager) startPrimary(ctx context.Context, group int32, wasLost bool) {
	defer func() { m.mu.Lock(); delete(m.starting, group); m.mu.Unlock() }()
	m.op.Lock()
	marks := map[string]bool{}
	for _, n := range []string{FencedMarker, WaitMarker} {
		if markerExists(m.c.Dir, n, group) {
			marks[MarkerPath(m.c.Dir, n, group)] = true
			removeMarker(m.c.Dir, n, group)
		}
	}
	if len(marks) > 0 {
		inst, have := m.instance(group)
		var err error
		if !have {
			err = fmt.Errorf("no instance of this server serves shard group %d", group)
		} else if !m.startAnyRound && !m.leaseIsForDirectory(group) {
			err = fmt.Errorf("the lease of shard group %d was not won for the epoch of this directory", group)
		} else {
			err = inst.Start(ctx)
		}
		if err == nil && markerExists(m.c.Dir, FencedMarker, group) {
			// A fence arrived while the start ran (it did not wait for it): the instance that came up must not
			// stay up. The fence wrote its marker before it looked at the instance.
			sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
			_ = inst.StopImmediate(sctx)
			cancel()
			m.op.Unlock()
			return
		}
		if errors.Is(err, instance.ErrRestoring) {
			// A restore has the instance (design 13.2): it is started by the restore only, and the restore asks for the lease first (the start gate), so the markers stay
			// off: this server holds the lease, and the restore starts the instance in its next step.
			m.c.Log.Info("the group lease is held; a restore has the instance and starts it", "group", group)
			m.op.Unlock()
			return
		}
		if err != nil {
			m.c.Log.Error("starting the primary after the lease was won", "group", group, "error", err)
			for p := range marks {
				_ = pki.WriteFile(p, []byte("waiting for the group lease\n"), 0o600) // not started: stay held back
			}
			m.op.Unlock()
			return
		}
		if marks[MarkerPath(m.c.Dir, FencedMarker, group)] && !wasLost {
			// This kingresd did not lose the lease and did not write the marker: the watchdog did.
			m.c.Log.Warn("the primary instance had been stopped by the lease watchdog and was started again: the lease file was not refreshed in time (a stalled disk or machine, or kingresd was not running)", "group", group)
		}
		m.c.Log.Info("the group lease is held: the primary instance was started", "group", group)
	}
	m.op.Unlock()
	m.afterAcquired(ctx, group, wasLost)
}

func (m *Manager) afterAcquired(ctx context.Context, group int32, wasLost bool) {
	if wasLost {
		m.c.Log.Warn("the group lease is held again", "group", group)
		m.audit(ctx, AuditLeaseAcquired, group, "the lease was obtained again after it was lost")
	}
	if m.enforced(group) {
		if m.writeWatchdogFile(group) {
			m.ensureWatchdog(group)
		}
	}
}

// Check judges the leases against the monotonic clock and fences when an
// enforced lease has expired. It runs every few hundred milliseconds. Until the
// first renewal round after start has finished it judges nothing, so a restart
// of kingresd does not stop a healthy primary before the first round could
// succeed; that window is at most one round (duration minus margin), and a
// primary that was stopped while kingresd was away stays stopped (the fence
// marker).
//
// Check returns when the fences it started ended (tests rely on that); Run uses check without waiting.
func (m *Manager) Check(ctx context.Context) { m.check(ctx, true) }

// check is Check; without wait it returns as soon as the fences are on their way, tracked by m.wg. A stop that hangs
// (up to 30 s) must not keep the next pass from judging the other groups (phase 5 review M-A).
func (m *Manager) check(ctx context.Context, wait bool) {
	m.mu.Lock()
	var expired, refence []int32
	now := m.c.Clock.Mono()
	for g, st := range m.groups {
		if st.roundDone && st.lost {
			// The lease is over and was not won again: the stop is repeated until it succeeds, and whether the group is
			// enforced is asked every time (a group that became enforced after its lease ran out must not keep a primary
			// that runs with no lease, F2-05).
			if (!st.triedFence || now-st.lastFence >= FenceRetry) && !m.fenceRun[g] {
				st.triedFence, st.lastFence = true, now
				m.fenceRun[g] = true
				refence = append(refence, g)
			}
			continue
		}
		if !st.roundDone || st.lost {
			continue
		}
		if !st.have && waitMarkerExists(m.c.Dir, g) {
			// This kingresd has not started the primary yet because it holds no
			// lease: there is nothing to fence and nothing was lost, the lease is
			// simply not held yet (state "none"). The first round that wins it starts
			// the instance.
			continue
		}
		if !st.have || m.c.Clock.Mono() >= st.validUntil-m.c.Margin {
			st.lost = true
			st.triedFence, st.lastFence = true, now
			if !m.fenceRun[g] {
				// A fence of an earlier loss may still run; the retry path above takes the group after it ended.
				m.fenceRun[g] = true
				expired = append(expired, g)
			}
		}
	}
	m.mu.Unlock()
	// Each group is fenced in its own goroutine: a stop that hangs (up to 30 s) must not delay the fence of another group past its margin
	// (phase 5 review L3). With wait, check returns when every one ended.
	var wg sync.WaitGroup
	run := func(g int32, f func(context.Context, int32)) {
		wg.Add(1)
		m.wg.Add(1)
		go func() {
			defer wg.Done()
			defer m.wg.Done()
			defer func() { m.mu.Lock(); delete(m.fenceRun, g); m.mu.Unlock() }()
			f(ctx, g)
		}()
	}
	for _, g := range expired {
		run(g, m.lose)
	}
	for _, g := range refence {
		run(g, m.refence)
	}
	if wait {
		wg.Wait()
	}
}

// FenceRetry is how often the stop of a primary whose lease is lost is tried again while it still runs.
const FenceRetry = 5 * time.Second

// refence stops the primary of a group whose lease is still lost, when it runs and the group is enforced now.
func (m *Manager) refence(ctx context.Context, group int32) {
	if a := m.adoptionOf(group); a != nil && !a.attached {
		if a.kind == AdoptHolder {
			// The holder of a promotion: a stop of its promoted instance that failed is repeated like any other (phase 5 review M5).
			m.mu.Lock()
			busy := m.fencing[group]
			m.mu.Unlock()
			if !busy {
				m.fenceUnattached(ctx, group)
			}
		}
		return
	}
	m.mu.Lock()
	busy := m.fencing[group]
	m.mu.Unlock()
	if busy || !m.enforced(group) {
		return
	}
	insts := m.instancesOf(group)
	anyUp := false
	for _, inst := range insts {
		if up, err := inst.Running(ctx); err != nil || up {
			anyUp = true
		}
	}
	if !anyUp {
		return
	}
	if err := m.Fence(ctx, group); err != nil {
		m.c.Log.Error("fencing the primary again", "group", group, "error", err)
		if m.c.OnFenceFailed != nil {
			m.c.OnFenceFailed(group, err)
		}
	}
}

func (m *Manager) lose(ctx context.Context, group int32) {
	if a := m.adoptionOf(group); a != nil && !a.attached {
		// The fence holder of a failover guards no instance: there is nothing to stop and no marker to write.
		m.c.Log.Warn("an adopted group lease was lost", "group", group, "kind", a.kind)
		if a.kind == AdoptHolder {
			// The server that promotes a standby (phase 5 review L1): the promoting call writes the role file and promotes before the lease is
			// attached, so an instance that runs here may already be promoted and guarded by nothing. It is stopped here, not left to the watchdog.
			m.fenceUnattached(ctx, group)
		}
		return
	}
	// Nothing runs here that the lease protects: no instance serves the group and none may be its primary. The group is
	// still in the cached topology of a server whose old primary was rebuilt as a standby while its catalog could not be
	// read; a marker written now would hold the next primary of the group back for ever.
	if len(m.instancesOf(group)) == 0 {
		m.c.Log.Warn("a group lease was lost and no instance of this server serves the group: nothing to fence", "group", group)
		return
	}
	enforced := m.enforced(group)
	m.mu.Lock()
	var why []any
	if st := m.groups[group]; st != nil {
		now := m.c.Clock.Mono()
		why = []any{"rounds", st.rounds, "lastRoundStartedAgo", (now - st.lastStart).Round(time.Millisecond), "lastRoundTook", st.lastTook.Round(time.Millisecond),
			"lastRoundGranted", st.lastGranted, "lastMajorityStartedAgo", (now - st.lastOKStart).Round(time.Millisecond), "refusedBy", st.refused}
	}
	m.mu.Unlock()
	m.c.Log.Warn("the group lease was lost", append([]any{"group", group, "enforced", enforced}, why...)...)
	m.audit(ctx, AuditLeaseLost, group, fmt.Sprintf("no majority renewed the lease in time; enforced=%t", enforced))
	if !enforced {
		return
	}
	if err := m.Fence(ctx, group); err != nil {
		m.c.Log.Error("fencing the primary", "group", group, "error", err)
	}
}

// Fence stops the primary instance with an immediate shutdown after writing the
// marker that keeps it from starting without a lease.
func (m *Manager) Fence(ctx context.Context, group int32) error {
	m.mu.Lock()
	m.fencing[group] = true
	m.mu.Unlock()
	defer func() { m.mu.Lock(); delete(m.fencing, group); m.mu.Unlock() }()
	// A fence never waits behind anything (ST-04): not behind m.op, which a start of the primary holds
	// across its Start, and StopImmediate takes no lifecycle lock. A start that is under way is stopped
	// again by the check at its end (startPrimary).
	if err := pki.WriteFile(FencedPath(m.c.Dir, group), []byte("fenced\n"), 0o600); err != nil {
		return fmt.Errorf("writing the fence marker: %w", err)
	}
	// The instance that serves the group, and every instance that may (F2-06): all of them are stopped.
	insts := m.instancesOf(group)
	var first error
	stopped := false
	for _, inst := range insts {
		if up, err := inst.Running(ctx); err == nil && !up {
			// Nothing runs that could be stopped: the marker keeps it from starting
			// without a lease, and no stop is claimed in the audit log.
			continue
		}
		// The stop must not be cut short by the caller's context: a fence that
		// does not happen is the failure the whole protocol exists to prevent.
		sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		err := inst.StopImmediate(sctx)
		cancel()
		if err != nil {
			if first == nil {
				first = fmt.Errorf("stopping the primary: %w", err)
			}
			continue
		}
		stopped = true
	}
	if stopped {
		m.audit(ctx, AuditLeaseFenced, group, "the primary instance was stopped with an immediate shutdown")
	}
	m.mu.Lock()
	if first != nil {
		if m.fenceFail == nil {
			m.fenceFail = map[int32]bool{}
		}
		m.fenceFail[group] = true
	} else {
		delete(m.fenceFail, group)
	}
	m.mu.Unlock()
	return first
}

// FenceFailures lists the groups whose instance a fence could not stop and whose lease has not been won again since
// (the alert oldPrimaryNotStopped; the stop is repeated every FenceRetry).
func (m *Manager) FenceFailures() []int32 {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []int32
	for g := range m.fenceFail {
		out = append(out, g)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// instancesOf are all the instances a fence of the group has to stop: its primary, those that may be it (F2-06) and those whose promotion
// may still be under way. Everything that decides whether there is something to stop asks here.
func (m *Manager) instancesOf(group int32) []Instance {
	var insts []Instance
	if inst, have := m.instance(group); have {
		insts = append(insts, inst)
	}
	insts = append(insts, m.unattributed(group)...)
	return append(insts, m.fenceAlso(group)...)
}

// fenceAlso is Config.FenceAlso, nil-safe.
func (m *Manager) fenceAlso(group int32) []Instance {
	if m.c.FenceAlso == nil {
		return nil
	}
	return m.c.FenceAlso(group)
}

// unattributed is Config.Unattributed, nil-safe.
func (m *Manager) unattributed(group int32) []Instance {
	if m.c.Unattributed == nil {
		return nil
	}
	return m.c.Unattributed(group)
}

func (m *Manager) audit(ctx context.Context, action string, group int32, detail string) {
	if m.c.Audit != nil {
		m.c.Audit(ctx, action, group, detail)
	}
}

// Run renews every Renew and checks every few hundred milliseconds until ctx ends.
func (m *Manager) Run(ctx context.Context) {
	checkEvery := min(100*time.Millisecond, m.c.Renew/4)
	done := make(chan struct{})
	go func() {
		defer close(done)
		t := time.NewTicker(checkEvery)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				m.check(ctx, false)
			}
		}
	}()
	// The file of a group that is not enforced is refreshed by a loop of its own (F2-07), never behind a round: a pass
	// of rounds that get no answer lasts one round time per group, and a file written only after each round would
	// run out meanwhile and make the watchdog stop a healthy single-copy primary. The rule: a group without a standby
	// is stopped for a lapsed lease by nothing, only for a kingresd that stopped running.
	idleDone := make(chan struct{})
	go func() {
		defer close(idleDone)
		it := time.NewTicker(min(m.c.Renew, time.Second))
		defer it.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-it.C:
				m.touchIdle()
			}
		}
	}()
	// The topology is read first (the cache of the last run serves when the catalog does not answer), then by a loop of its
	// own: a slow catalog must not delay a round, and a round of one group must not delay another group (phase 5 review M2).
	m.refreshTopology(ctx)
	topoDone := make(chan struct{})
	go func() {
		defer close(topoDone)
		tt := time.NewTicker(m.c.Renew)
		defer tt.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tt.C:
				m.refreshTopology(ctx)
			}
		}
	}()
	t := time.NewTicker(m.c.Renew)
	defer t.Stop()
	for {
		m.renewGroups(ctx, false)
		select {
		case <-ctx.Done():
			<-done
			<-idleDone
			<-topoDone
			m.wg.Wait()
			return
		case <-t.C:
		}
	}
}

// Holds implements ha.Leases: true only while the lease is valid with the safety
// margin applied.
func (m *Manager) Holds(group int32) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	st := m.groups[group]
	return st != nil && st.have && !st.lost && m.c.Clock.Mono() < st.validUntil-m.c.Margin
}

// Info implements ha.Leases: the leases this server holds or lost, and the
// leases it granted to others.
func (m *Manager) Info() []ha.LeaseInfo {
	m.mu.Lock()
	now := m.c.Clock.Mono()
	byGroup := map[int32]ha.LeaseInfo{}
	for g, st := range m.groups {
		li := ha.LeaseInfo{Group: g, Holder: m.c.Self, State: StateNone}
		switch {
		case st.have && !st.lost && now < st.validUntil-m.c.Margin:
			li.State = StateHeld
			li.RemainingMillis = (st.validUntil - m.c.Margin - now).Milliseconds()
		case st.lost:
			li.State = StateLost
		}
		byGroup[g] = li
	}
	m.mu.Unlock()
	// Enforced asks the standby registry and the lease directory: not under m.mu.
	for g, li := range byGroup {
		li.Enforced = m.enforced(g)
		if m.c.Epoch != nil && li.State != StateNone {
			if li.Protected = m.c.Epoch(g) > 0; !li.Protected && m.c.ActivationWaits != nil {
				li.ProtectionWaitsFor = m.c.ActivationWaits()
			}
		}
		byGroup[g] = li
	}
	if m.c.Grantor != nil {
		for _, e := range m.c.Grantor.Snapshot() {
			if _, mine := byGroup[e.Group]; mine {
				continue
			}
			byGroup[e.Group] = ha.LeaseInfo{Group: e.Group, Holder: e.Holder, State: StateGranted, RemainingMillis: e.RemainingMs}
		}
	}
	out := make([]ha.LeaseInfo, 0, len(byGroup))
	for _, li := range byGroup {
		out = append(out, li)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Group < out[j].Group })
	return out
}

var _ ha.Leases = (*Manager)(nil)

// Confirming tells whether an enforced group whose primary this server runs is not
// yet confirmed by a lease: it has none that is valid and the manager has not yet
// judged it lost. That is the time before the first renewal round of this kingresd
// has finished: a restarted kingresd finds the instance running, but the watchdog
// still counts down the lease the previous kingresd renewed and fences the
// instance when it runs out before the first round has written a new one. Until
// the round is done the instance may disappear at any moment, so the API must not
// sign anybody in against it (the window is at most one round, duration minus
// margin).
//
// A group none of whose primary instances runs here counts for nothing: there is nothing the watchdog could fence. Without this a group that was
// handed to another server, while the catalog (the cached topology) still names this one as its primary, would keep every sign-in out until the
// catalog followed, and a failover that pauses before that step can only be resumed by someone who is signed in.
//
// It is not true while a renewal fails but the lease still holds: the instance
// runs until the lease ends, and a follower that lost its leader for a few seconds
// must go on serving. When the lease ends the manager marks the group lost and
// fences the instance (see Check); from then on the instance is simply not there,
// which the requests meet in the usual way.
func (m *Manager) Confirming() bool {
	// The state is copied under m.mu and judged after it: the judgement reads files and asks the standby registry.
	type view struct {
		g    int32
		have bool // the group has a state
		held bool // the state says the lease is held or lost
	}
	m.mu.Lock()
	if !m.haveT {
		m.mu.Unlock()
		return false // unknown groups
	}
	now := m.c.Clock.Mono()
	var views []view
	for _, g := range m.topo.Groups {
		v := view{g: g}
		if st := m.groups[g]; st != nil {
			v.have = true
			v.held = st.lost || (st.have && now < st.validUntil-m.c.Margin)
		}
		views = append(views, v)
	}
	m.mu.Unlock()
	for _, v := range views {
		if waitMarkerExists(m.c.Dir, v.g) {
			continue // an instance that is held back anyway
		}
		if v.held {
			continue
		}
		if (m.enforced(v.g) || (!v.have && slices.Contains(readEnforced(m.c.Dir).Groups, v.g))) && m.anyRuns(v.g) {
			return true
		}
	}
	return false
}

// anyRuns says that an instance that serves the group, or may, runs on this server. One that cannot be asked counts as running.
func (m *Manager) anyRuns(group int32) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for _, inst := range m.instancesOf(group) {
		if up, err := inst.Running(ctx); err != nil || up {
			return true
		}
	}
	return false
}

// instance is the primary instance of the group on this server.
func (m *Manager) instance(group int32) (Instance, bool) {
	if m.c.InstanceFor != nil {
		return m.c.InstanceFor(group)
	}
	return m.c.Instance, m.c.Instance != nil
}

func (m *Manager) watchdogFile(group int32) string {
	if m.c.WatchdogFileFor != nil {
		return m.c.WatchdogFileFor(group)
	}
	return m.c.WatchdogFile
}

func (m *Manager) ensureWatchdog(group int32) {
	switch {
	case m.c.EnsureWatchdogFor != nil:
		m.c.EnsureWatchdogFor(group)
	case m.c.EnsureWatchdog != nil:
		m.c.EnsureWatchdog()
	}
}

func (m *Manager) adoptionOf(group int32) *adoption {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.adopted[group]
}

// warnUnattributed logs, once a minute per group, an instance that may be the primary of the group and that the role
// files cannot attribute to it (F2-06). The alert kinds of the contract have none for it; the log line is what there is.
func (m *Manager) warnUnattributed(group int32) {
	if m.c.Unattributed == nil || len(m.c.Unattributed(group)) == 0 {
		return
	}
	now := m.c.Clock.Mono()
	m.mu.Lock()
	last, seen := m.ambWarned[group]
	if seen && now-last < time.Minute {
		m.mu.Unlock()
		return
	}
	if m.ambWarned == nil {
		m.ambWarned = map[int32]time.Duration{}
	}
	m.ambWarned[group] = now
	m.mu.Unlock()
	m.c.Log.Error("an instance of this server may be the primary of the group and cannot be attributed to it by its role file: it is held by the start gate, stopped by a fence and counted as running by a hand-over of the lease", "group", group)
}

// fenceUnattached stops the instance that this server runs as the primary of a group whose adopted lease (the holder of a promotion) was lost before it was attached
// (phase 5 review L1), whether the group is enforced or not. Nothing is written when none runs.
func (m *Manager) fenceUnattached(ctx context.Context, group int32) {
	for _, inst := range m.instancesOf(group) {
		if up, err := inst.Running(ctx); err != nil || up {
			m.c.Log.Error("the lease of a promotion was lost before it was attached: the instance is stopped", "group", group)
			if err := m.Fence(ctx, group); err != nil {
				m.c.Log.Error("fencing the instance of a promotion whose lease was lost", "group", group, "error", err)
				if m.c.OnFenceFailed != nil {
					m.c.OnFenceFailed(group, err)
				}
			}
			return
		}
	}
}

// StartIfHeld runs start, a start of the primary instance of the group that something else than the lease manager makes (the supervisor of crashed
// primaries), in the order the lease protocol needs. It holds the same lock as the start the lease manager makes after it won the lease, refuses the start
// when a marker keeps the instance down (a hand-over, a fence, the wait for the first lease) or, for an enforced group, when the lease is not held, and
// looks again after the start: a fence that arrived while the instance came up (it does not wait for a start, ST-04) or a lease that ended meanwhile gets
// the instance an immediate stop, so that no primary without a lease stays up. A refusal wraps instance.ErrLeaseRequired.
func (m *Manager) StartIfHeld(ctx context.Context, group int32, start func(context.Context) error) error {
	m.op.Lock()
	defer m.op.Unlock()
	if err := m.startAllowed(group); err != nil {
		return err
	}
	if err := start(ctx); err != nil {
		return err
	}
	err := m.startAllowed(group)
	if err == nil {
		return nil
	}
	if inst, have := m.instance(group); have {
		sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		if serr := inst.StopImmediate(sctx); serr != nil {
			return fmt.Errorf("%w; stopping the instance again failed: %v", err, serr)
		}
	}
	return fmt.Errorf("%w (the instance that came up was stopped again)", err)
}

// startAllowed says why the primary of the group may not start now (nil: it may).
func (m *Manager) startAllowed(group int32) error {
	for _, c := range []struct{ marker, why string }{
		{RelinquishedMarker, "this server gave the lease of the group up"},
		{FencedMarker, "the lease of the group was lost"},
		{WaitMarker, "the lease of the group is not held yet"},
	} {
		if markerExists(m.c.Dir, c.marker, group) {
			return fmt.Errorf("%w: %s", instance.ErrLeaseRequired, c.why)
		}
	}
	if m.enforced(group) && !m.Holds(group) {
		return fmt.Errorf("%w: the lease of the group is not held", instance.ErrLeaseRequired)
	}
	if m.enforced(group) && !m.startAnyRound && !m.leaseIsForDirectory(group) {
		return fmt.Errorf("%w: the lease of the group was not won for the epoch of this directory", instance.ErrLeaseRequired)
	}
	return nil
}
