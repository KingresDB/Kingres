// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// A seeded model of the cluster over the real Manager and Grantor (ADR 0091). Servers crash and restart in any order, primaries are failed
// over step by step (a crash between any two steps), switchovers are rolled back, grant files are lost, servers are added and removed,
// catalogs go back in time and some servers run 0.5.x. Only the data directories, the catalog and the steps of a failover are modelled.
//
// Properties, once the rule is on: never two running primaries; a primary never starts on an older history; and a cluster whose servers
// are all back has a running primary, or names why not and recovers with the operator's claim.
//
// go test ./internal/lease -run TestEpochModel -model.seeds=20000 runs it longer; -model.seed=N replays one run with its trace.
package lease

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clock"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
)

var (
	modelSeeds = flag.Int("model.seeds", 2, "number of runs of the epoch model for each cluster size")
	modelSeed  = flag.Int("model.seed", -1, "replay this seed of the epoch model only, with its trace")
)

const mg = int32(1) // the one group of the model

// acts is the product's own predicate (instance.ActsAsPrimary) on the modelled directory.
func (d *mdir) acts() bool {
	if d == nil {
		return false
	}
	role := instance.Role{Group: mg, Role: instance.RoleStandby}
	if d.primary {
		role.Role = instance.RolePrimary
	}
	return instance.ActsAsPrimary(role, d.signal)
}

// mdir is the data directory of the group on a server.
type mdir struct {
	primary bool // the role file says primary
	signal  bool // standby.signal: whatever the role file says, it does not run as a primary
	epoch   int64
	branch  int // which history it has
	running bool
}

type mserver struct {
	writeFails   bool
	name         string
	up, legacy   bool
	root         string
	g            *Grantor
	m            *Manager
	dir          *mdir
	view         string // the primary of the group as this server's catalog copy has it
	operatorWord bool
	claimAt      int64 // the epoch the operator's claim has to be above
}

// mfail is a failover or switchover that is under way; step is the next one.
type mfail struct {
	from, to string
	step     int
}

type world struct {
	t       *testing.T
	rng     *rand.Rand
	clk     *clock.Fake
	root    string
	servers map[string]*mserver
	members []string
	primary string // the catalog
	past    []string
	branch  int
	next    int
	fo      *mfail
	ruleOff bool
	on      bool // the rule has been on a majority: from here on the properties hold
	bad     []string
	trace   []string
	// the network: links that are cut (from, to), and messages that are still under way. The faults of a message depend on the seed, the
	// link and its number on that link only, so that a seed replays.
	net    sync.Mutex
	cuts   map[[2]string]bool
	sent   map[[2]string]uint64
	late   []lateMessage
	seed   uint64
	faults bool
}

// lateMessage is a request that arrives after its sender gave up waiting; it reaches only the grantor process it was sent to.
type lateMessage struct {
	from, to string
	g        *Grantor
	req      Request
}

// now is the clock of the claims in the model: it goes with the fake clock of the leases.
func (w *world) now() time.Time { return time.Unix(1_700_000_000, 0).Add(w.clk.Mono()) }

func (w *world) logf(format string, a ...any) { w.trace = append(w.trace, fmt.Sprintf(format, a...)) }

func (w *world) fail(format string, a ...any) {
	w.bad = append(w.bad, fmt.Sprintf(format, a...))
	w.logf("VIOLATION: "+format, a...)
}

type mvoter struct {
	w    *world
	from *mserver
}

func (v mvoter) Grant(_ context.Context, to string, req Request) (Reply, error) {
	w := v.w
	s := w.servers[to]
	if s == nil || !s.up {
		return Reply{}, errors.New("down")
	}
	if v.from.legacy {
		req = Request{Group: req.Group, DurationMs: req.DurationMs, TransferTo: req.TransferTo, Release: req.Release}
	}
	link := [2]string{v.from.name, to}
	w.net.Lock()
	n := w.sent[link]
	w.sent[link]++
	fault := rand.New(rand.NewPCG(w.seed^uint64(len(w.members))<<32, n<<16^uint64(v.from.name[len(v.from.name)-1])<<8^uint64(to[len(to)-1]))).IntN(100)
	cut, back := w.cuts[link], w.cuts[[2]string{to, v.from.name}]
	if w.faults && !req.DryRun && fault < 6 { // delayed, or delivered now and again later
		w.late = append(w.late, lateMessage{v.from.name, to, s.g, req})
	}
	w.net.Unlock()
	if cut || w.faults && fault < 3 {
		return Reply{}, errors.New("lost")
	}
	r, err := deliver(s, v.from.name, req)
	if back || w.faults && fault >= 97 {
		return Reply{}, errors.New("the answer was lost")
	}
	return r, err
}

func deliver(s *mserver, from string, req Request) (Reply, error) {
	var r Reply
	var err error
	switch {
	case req.Release:
		r, err = s.g.Release(req.Group, from)
	case req.TransferTo != "":
		r, err = s.g.Transfer(req.Group, from, req.TransferTo, dur)
	default:
		r, err = s.g.Decide(from, req, dur)
	}
	if s.legacy {
		r.Epoch, r.Owner, r.Blank = 0, "", false
	}
	return r, err
}

// arrive delivers some of the late messages, in any order.
func (w *world) arrive() {
	var keep []lateMessage
	for _, m := range w.late {
		s := w.servers[m.to]
		switch {
		case s == nil || !s.up || s.g != m.g: // the connection ended with the process
		case w.rng.IntN(3) == 0 && !w.cuts[[2]string{m.from, m.to}]:
			w.logf("a late request of %s arrives at %s (epoch %d, held %t, claim %t)", m.from, m.to, m.req.Epoch, m.req.Held, m.req.Claim)
			_, _ = deliver(s, m.from, m.req)
		default:
			keep = append(keep, m)
		}
	}
	w.late = keep
}

type minst struct {
	w *world
	s *mserver
}

func (i minst) Running(context.Context) (bool, error) {
	return i.s.dir != nil && i.s.dir.running, nil
}

func (i minst) Start(context.Context) error {
	d := i.s.dir
	if d == nil || !d.acts() {
		return errors.New("not a primary")
	}
	if i.s.operatorWord && d.epoch > i.s.claimAt {
		// The operator accepted the loss: this history is the current one from now on.
		i.s.operatorWord = false
		i.w.branch++
		d.branch = i.w.branch
		i.w.primary = i.s.name
	}
	if d.branch != i.w.branch && i.w.on {
		i.w.fail("%s started a primary on history %d, the current one is %d", i.s.name, d.branch, i.w.branch)
	}
	d.running = true
	i.w.logf("%s starts (epoch %d, history %d)", i.s.name, d.epoch, d.branch)
	return nil
}

func (i minst) StopImmediate(context.Context) error {
	if i.s.dir != nil && i.s.dir.running {
		i.s.dir.running = false
		i.w.logf("%s is stopped", i.s.name)
	}
	return nil
}

// epochGroups is what Config.Directories answers.
func (s *mserver) epochGroups() []int32 {
	if s.legacy || !s.dir.acts() || s.dir.epoch == 0 {
		return nil
	}
	return []int32{mg}
}

type msource struct {
	w *world
	s *mserver
}

func (c msource) Topology(context.Context) (Topology, error) {
	t := Topology{Members: slices.Clone(c.w.members)}
	if c.s.view == c.s.name {
		t.Groups = []int32{mg}
	}
	return t, nil
}

func (w *world) allNew() bool {
	for _, n := range w.members {
		if w.servers[n].legacy {
			return false
		}
	}
	return true
}

// boot starts kingresd on a server as main does: the grantor, the manager, the wait markers and then the instances the gate lets start.
func (w *world) boot(s *mserver) {
	s.up = true
	leaseDir := filepath.Join(s.root, "lease")
	g, err := NewGrantor(w.clk, margin, leaseDir)
	if err != nil {
		w.t.Fatal(err)
	}
	g.noEpochs = w.ruleOff || s.legacy
	if s.legacy {
		g.blank = false
	}
	s.g = g
	cfg := Config{Self: s.name, Clock: w.clk, Duration: dur, Renew: 2 * time.Second, Margin: margin, Grantor: g, Voter: mvoter{w, s},
		Source: msource{w, s}, Enforced: func(int32) bool { return true }, Dir: leaseDir,
		InstanceFor: func(int32) (Instance, bool) {
			return minst{w, s}, s.dir.acts()
		}}
	if !s.legacy {
		cfg.Epoch = func(int32) int64 {
			if !s.dir.acts() {
				return 0
			}
			return s.dir.epoch
		}
		cfg.SetEpoch = func(_ int32, e int64) error {
			if s.writeFails {
				return errors.New("the role file cannot be written")
			}
			if s.dir == nil {
				return errors.New("no directory")
			}
			s.dir.epoch = e
			return nil
		}
		cfg.ForgetEpoch = func(int32) error { s.dir.epoch = 0; return nil }
		cfg.Activate = func(int32) bool { return w.allNew() }
		cfg.AdoptionIdle = 6 * dur
		cfg.Directories = s.epochGroups
		cfg.Now = w.now
	}
	m, err := New(cfg)
	if err != nil {
		w.t.Fatal(err)
	}
	m.startAnyRound = w.ruleOff
	s.m = m
	if _, err := PrepareStart(leaseDir, func(int32) bool { return s.dir != nil && s.dir.running }, func(int32) bool { return true }, s.epochGroups()...); err != nil {
		w.t.Fatal(err)
	}
	gate := Gate(leaseDir, func(int) (int32, bool) { return mg, s.dir.acts() })
	if s.dir.acts() && !s.dir.running && gate(1) == nil {
		_ = minst{w, s}.Start(context.Background())
	}
}

func (w *world) crash(s *mserver) {
	s.up = false
	if s.dir != nil {
		s.dir.running = false
	}
	w.logf("%s crashes", s.name)
}

// tick lets time pass: every live kingresd judges its leases and runs a round, in a random order.
func (w *world) tick() {
	ctx := context.Background()
	w.clk.Advance(dur / 4)
	names := slices.Clone(w.members)
	w.rng.Shuffle(len(names), func(i, j int) { names[i], names[j] = names[j], names[i] })
	w.arrive()
	for _, n := range names {
		if s := w.servers[n]; s.up {
			s.m.Check(ctx)
		}
	}
	for _, n := range names {
		if s := w.servers[n]; s.up {
			s.m.Renew(ctx)
			s.m.wg.Wait()
			s.m.fl.waitAll()
			if !s.legacy && w.rng.IntN(3) == 0 {
				s.m.RevertUnpromoted(ctx, mrev{w, s})
			}
			if !s.legacy && w.rng.IntN(3) == 0 {
				s.m.Heal(ctx)
			}
		}
	}
	if p := w.servers[w.primary]; p != nil && p.up && p.dir != nil && p.dir.running {
		for _, n := range w.members {
			if s := w.servers[n]; s.up && s.dir != nil && !s.dir.primary {
				s.dir.branch = p.dir.branch // streaming replication
			}
		}
	}
	w.check()
}

// mrev is the server as the product's RevertUnpromoted sees it.
type mrev struct {
	w *world
	s *mserver
}

func (r mrev) Unpromoted() []Unpromoted {
	d := r.s.dir
	if d != nil && d.primary && !d.acts() {
		return []Unpromoted{{ID: 1, Group: mg}}
	}
	return nil
}
func (r mrev) Busy(int32) bool                            { return false }
func (r mrev) Lock(context.Context) (func(), error)       { return func() {}, nil }
func (r mrev) Running(context.Context, int) (bool, error) { return false, nil }
func (r mrev) Stop(context.Context, int) error            { return nil }
func (r mrev) StandbySignal(int) bool                     { return r.s.dir.signal }
func (r mrev) MakeStandby(int) error {
	r.s.dir.primary, r.s.dir.epoch = false, 0
	r.w.logf("%s is a standby again", r.s.name)
	return nil
}
func (r mrev) Start(context.Context, int) error { return nil }

func (w *world) check() {
	count := 0
	for _, n := range w.members {
		s := w.servers[n]
		if s.up && s.dir != nil && s.dir.running {
			count++
		}
	}
	have := 0
	for _, n := range w.members {
		if s := w.servers[n]; s.g != nil && !s.legacy && s.g.Epochs()[mg].Epoch > 0 {
			have++
		}
	}
	if have >= majority(w.members) {
		w.on = true
	}
	if count > 1 && w.on {
		w.fail("%d primaries run at once", count)
	}
}

// step runs the next step of the failover; false when it could not (it is tried again later).
func (w *world) step() bool {
	ctx := context.Background()
	f := w.fo
	if f.step < 3 && f.from != w.primary {
		w.abandon() // the catalog moved on: the failover is stale
		return true
	}
	to := w.servers[f.to]
	if to == nil || !to.up || to.dir == nil {
		return false
	}
	switch f.step {
	case 0: // fence the old primary and take its lease over
		if from := w.servers[f.from]; from != nil && from.up && !w.cuts[[2]string{f.to, f.from}] && !w.cuts[[2]string{f.from, f.to}] {
			if err := from.m.Relinquish(mg); err != nil {
				w.t.Fatal(err)
			}
			_ = minst{w, from}.StopImmediate(ctx)
		}
		if err := to.m.Adopt(mg, AdoptHolder); err != nil {
			w.t.Fatal(err)
		}
	case 1: // the next epoch on a majority, then into the role file
		if !to.m.Holds(mg) {
			if a, _, _ := to.m.Adopted(mg); a == "" {
				_ = to.m.Adopt(mg, AdoptHolder)
			}
			return false
		}
		var e int64
		var err error
		if !w.ruleOff {
			e, err = to.m.TakeEpoch(ctx, mg)
		}
		if err != nil {
			w.logf("take epoch on %s: %v", f.to, err)
			return false
		}
		to.dir.primary, to.dir.epoch = true, e
		w.logf("%s took epoch %d", f.to, e)
	case 2: // pg_promote, then the catalog
		if !to.m.Holds(mg) {
			if a, _, _ := to.m.Adopted(mg); a == "" {
				_ = to.m.Adopt(mg, AdoptHolder)
			}
			return false
		}
		if !to.dir.primary { // the directory was made a standby again meanwhile: the repeat of the call takes the role anew
			f.step = 1
			return false
		}
		if to.dir.branch != w.branch {
			return false
		}
		w.branch++
		to.dir.signal, to.dir.branch, to.dir.running = false, w.branch, true
		w.past = append(w.past, w.primary)
		w.primary, to.view = f.to, f.to
		w.logf("%s is promoted (history %d)", f.to, w.branch)
		w.check()
	case 3:
		if err := to.m.Attach(mg); err != nil {
			w.logf("attach on %s: %v", f.to, err)
			if a, _, _ := to.m.Adopted(mg); a == "" && to.view != f.to {
				_ = to.m.Adopt(mg, AdoptHolder)
			} else if a == "" {
				w.fo = nil // the catalog names it: the ordinary renewal goes on
				return true
			}
			return false
		}
		w.fo = nil
		return true
	}
	f.step++
	return true
}

// rollback gives a switchover up before the promotion, with the proof that nothing was promoted: the new server answers.
func (w *world) rollback() {
	f := w.fo
	if f == nil || f.step >= 3 {
		return
	}
	if f.from != w.primary {
		w.abandon()
		return
	}
	from, to := w.servers[f.from], w.servers[f.to]
	if from == nil || !from.up || to == nil || !to.up || from.dir == nil {
		return
	}
	if w.cuts[[2]string{f.from, f.to}] || w.cuts[[2]string{f.to, f.from}] {
		return // no proof that nothing was promoted
	}
	took := f.step >= 2
	to.m.Unadopt(mg)
	_, _ = to.g.Release(mg, to.name)
	for _, n := range w.members {
		if s := w.servers[n]; s.up {
			_, _ = s.g.Release(mg, to.name)
		}
	}
	// a promotion that was attempted may have recorded the epoch on a minority: the old primary claims above it on the proof
	if err := from.m.Retake(context.Background(), mg, top(w.t, from), []string{f.to}, nil); err != nil {
		w.logf("retake on %s: %v", f.from, err)
	}
	if err := from.m.Resume(context.Background(), mg); err != nil {
		w.t.Fatal(err)
	}
	w.logf("rollback from %s to %s (epoch taken: %t)", f.to, f.from, took)
	w.fo = nil
}

// top is the highest epoch any live grantor has.
func (w *world) top() int64 {
	var top int64
	for _, n := range w.members {
		if s := w.servers[n]; s.up {
			top = max(top, s.g.Epochs()[mg].Epoch)
		}
	}
	return top
}

func (w *world) abandon() {
	// The leader lets go of its own lease only; the candidate may not be reachable, or the leader gone.
	w.logf("the failover to %s is given up", w.fo.to)
	w.fo = nil
}

// claim is the operator's command: give up whatever is newer and take the group on this server.
func (w *world) claim(s *mserver) {
	if s.legacy || s.dir == nil {
		return
	}
	// the command reads the highest epoch from a majority before it writes the marker
	n, top := 0, int64(0)
	for _, name := range w.members {
		if o := w.servers[name]; o.up {
			n++
			top = max(top, o.g.Epochs()[mg].Epoch)
		}
	}
	if n < majority(w.members) {
		return
	}
	s.dir.primary, s.dir.signal = true, false
	// An earlier word of the operator on another server stands until its claim is used, voided or too old.
	s.view, s.operatorWord, s.claimAt = s.name, true, top
	w.past = append(w.past, w.primary)
	// the operator overrules a primary that still runs: the command asks for that word
	if err := ClaimEpoch(filepath.Join(s.root, "lease"), mg, Claim{At: top, Forced: true, Overrule: true, Made: w.now()}); err != nil {
		w.t.Fatal(err)
	}
	if s.up {
		_ = s.m.Resume(context.Background(), mg)
		// the command runs with kingresd stopped
		w.crash(s)
		w.boot(s)
	}
	w.fo = nil
	for _, n := range w.members {
		if o := w.servers[n]; o.up && o != s {
			_ = o.m.Unrelinquish(mg) // the cancelled failover lifts its freeze
		}
	}
	w.logf("operator: %s takes the group", s.name)
}

func (w *world) pick(keep func(*mserver) bool) *mserver {
	var c []*mserver
	for _, n := range w.members {
		if s := w.servers[n]; keep(s) {
			c = append(c, s)
		}
	}
	if len(c) == 0 {
		return nil
	}
	return c[w.rng.IntN(len(c))]
}

func (w *world) add(legacy, newCluster bool) *mserver {
	name := fmt.Sprintf("s%d", w.next)
	w.next++
	s := &mserver{name: name, legacy: legacy, root: filepath.Join(w.root, name), view: w.primary}
	w.servers[name] = s
	w.members = append(w.members, name)
	if newCluster {
		g, err := NewGrantor(w.clk, margin, filepath.Join(s.root, "lease"))
		if err != nil {
			w.t.Fatal(err)
		}
		if err := g.Learn(nil, nil); err != nil {
			w.t.Fatal(err)
		}
	}
	return s
}

// learn hands the records to every server of the new set that can be reached from the primary; a majority of the new set must take them.
func (w *world) learn(records []GroupRecord, members []string) bool {
	n := 0
	for _, name := range members {
		o := w.servers[name]
		if o.up && !o.legacy && !w.cuts[[2]string{w.primary, name}] && !w.cuts[[2]string{name, w.primary}] {
			if err := o.g.Learn(records, members); err != nil {
				w.t.Fatal(err)
			}
			n++
		}
	}
	return n >= majority(members)
}

// caughtUp says that the primary runs and holds its lease: a membership change goes only then.
func (w *world) caughtUp() bool {
	p := w.servers[w.primary]
	return w.fo == nil && p != nil && p.up && p.dir != nil && p.dir.running && p.m.Holds(mg)
}

// staleClaim is a claim made on an old primary while the current one runs, so that it is refused or waits; it expires, and whatever
// happens to the current primary much later, the old directory must not get the group by it.
func (w *world) staleClaim() {
	s := w.pick(func(s *mserver) bool {
		return s.up && !s.legacy && s.name != w.primary && s.dir != nil && s.dir.primary && !s.dir.running
	})
	if s == nil {
		return
	}
	top := w.top()
	// While it lives it is the operator's word.
	s.view, s.operatorWord, s.claimAt = s.name, true, top
	overrule := w.rng.IntN(2) == 0
	if err := ClaimEpoch(filepath.Join(s.root, "lease"), mg, Claim{At: top, Forced: true, Overrule: overrule, Made: w.now()}); err != nil {
		w.t.Fatal(err)
	}
	w.logf("operator: a claim on %s while %s runs (overrule %t)", s.name, w.primary, overrule)
	for range 6 {
		w.tick()
	}
	w.clk.Advance(ClaimLife + time.Minute)
	for range 6 {
		w.tick()
	}
	s.operatorWord = false
	// Much later the current primary stops.
	if p := w.servers[w.primary]; p != nil && p.up && p != s && w.rng.IntN(2) == 0 {
		w.crash(p)
		for range 8 {
			w.tick()
		}
	}
}

func (w *world) op() {
	switch k := w.rng.IntN(108); {
	case k >= 100: // more time passes
		w.tick()
		w.tick()
		w.check()
		return
	case k < 30:
		w.tick()
	case k < 40:
		if s := w.pick(func(s *mserver) bool { return s.up }); s != nil {
			w.crash(s)
		}
	case k < 55:
		if s := w.pick(func(s *mserver) bool { return !s.up }); s != nil {
			if s.legacy && w.rng.IntN(2) == 0 {
				s.legacy = false
				w.logf("%s is upgraded", s.name)
			}
			w.logf("%s restarts", s.name)
			w.boot(s)
		}
	case k < 62:
		if w.fo == nil {
			to := w.pick(func(s *mserver) bool {
				return s.up && !s.legacy && s.name != w.primary && s.dir != nil && !s.dir.primary && s.dir.branch == w.branch
			})
			if to != nil {
				w.fo = &mfail{from: w.primary, to: to.name}
				w.logf("failover %s -> %s", w.primary, to.name)
			}
		}
	case k < 74:
		if w.fo != nil {
			w.step()
		}
	case k < 76:
		w.rollback()
	case k < 78:
		if w.fo != nil && w.fo.step < 3 {
			w.abandon()
		}
	case k < 82:
		// a server that was rebuilt as a standby of the current primary
		p := w.servers[w.primary]
		s := w.pick(func(s *mserver) bool {
			return s.up && s.name != w.primary && s.dir != nil && s.dir.primary && !s.dir.running && s.m.HeldBack(mg)
		})
		if s != nil && w.fo == nil && p != nil && p.up && p.dir != nil && p.dir.running {
			*s.dir = mdir{signal: true, branch: w.branch}
			s.view = w.primary
			if err := s.m.BecameStandby(mg, ""); err != nil {
				w.t.Fatal(err)
			}
			w.logf("%s is rebuilt as a standby", s.name)
		}
	case k < 87:
		// a catalog copy catches up, or goes back in time
		if s := w.pick(func(*mserver) bool { return true }); s != nil {
			if w.rng.IntN(3) == 0 && len(w.past) > 0 {
				s.view = w.past[w.rng.IntN(len(w.past))]
				w.logf("the catalog of %s goes back: primary %s", s.name, s.view)
			} else if s.up {
				s.view = w.primary
			}
		}
	case k < 90:
		if s := w.pick(func(s *mserver) bool { return !s.up }); s != nil {
			_ = os.Remove(filepath.Join(s.root, "lease", GrantsFile))
			w.logf("%s loses its grant file", s.name)
		}
	case k < 92:
		x := w.servers[w.primary]
		if w.on && x != nil && !x.up {
			if s := w.pick(func(s *mserver) bool { return s.up && s.name != w.primary && s.dir != nil }); s != nil {
				w.claim(s)
			}
		} else if w.on && x != nil && x.up && w.fo == nil {
			w.staleClaim()
		}
	case k < 94:
		if w.caughtUp() && len(w.members) < 7 {
			records, err := w.servers[w.primary].m.Records(context.Background(), w.members)
			if err != nil {
				return
			}
			s := w.add(false, false)
			s.dir = &mdir{signal: true, branch: w.branch}
			w.logf("%s joins", s.name)
			w.boot(s)
			if !w.learn(records, w.members) {
				w.crash(s)
				w.members = w.members[:len(w.members)-1]
				return
			}
			for range 4 {
				w.tick()
			}
		}
	case k < 96:
		if w.caughtUp() && len(w.members) > 2 {
			if s := w.pick(func(s *mserver) bool { return s.name != w.primary }); s != nil {
				records, err := w.servers[w.primary].m.Records(context.Background(), w.members)
				if err != nil {
					return
				}
				rest := slices.DeleteFunc(slices.Clone(w.members), func(n string) bool { return n == s.name })
				if !w.learn(records, rest) {
					return
				}
				w.crash(s)
				w.members = rest
				w.logf("%s is removed", s.name)
				for range 4 {
					w.tick()
				}
			}
		}
	case k < 100:
		switch w.rng.IntN(4) {
		case 0: // one direction of a link is cut
			a, b := w.members[w.rng.IntN(len(w.members))], w.members[w.rng.IntN(len(w.members))]
			if a != b {
				w.cuts[[2]string{a, b}] = true
				w.logf("the link from %s to %s is cut", a, b)
			}
		case 1: // a server is cut off
			a := w.members[w.rng.IntN(len(w.members))]
			for _, b := range w.members {
				if a != b {
					w.cuts[[2]string{a, b}], w.cuts[[2]string{b, a}] = true, true
				}
			}
			w.logf("%s is cut off", a)
		case 2:
			clear(w.cuts)
			w.logf("the network is whole")
		case 3: // kingresd restarts, PostgreSQL runs on
			if x := w.pick(func(*mserver) bool { return true }); x != nil && w.rng.IntN(3) == 0 {
				x.writeFails = !x.writeFails
				w.logf("writing the role file fails on %s: %t", x.name, x.writeFails)
			}
			if w.rng.IntN(4) == 0 {
				w.clk.Advance(ClaimLife + time.Minute)
				w.logf("a long time passes")
			}
			if s := w.pick(func(s *mserver) bool { return s.up }); s != nil {
				w.logf("kingresd of %s restarts", s.name)
				s.m.wg.Wait()
				s.m.fl.waitAll()
				w.boot(s)
			}
		}
	default:
		for range 6 {
			w.tick()
		}
	}
	w.check()
}

func (w *world) primaryRuns() bool {
	for _, n := range w.members {
		if s := w.servers[n]; s.up && s.dir != nil && s.dir.running {
			return true
		}
	}
	return false
}

// heal brings every server back, finishes what is under way and says whether the cluster serves or names why not.
func (w *world) heal() {
	w.faults, w.late = false, nil
	for _, s := range w.servers {
		s.writeFails = false
	}
	clear(w.cuts)
	for _, n := range w.members {
		s := w.servers[n]
		if s.legacy || !s.up {
			if s.up {
				w.crash(s)
			}
			s.legacy = false
			w.boot(s)
		}
		if !s.operatorWord {
			s.view = w.primary
		}
		if w.fo == nil {
			if s.name == w.primary {
				_ = s.m.Resume(context.Background(), mg)
			} else {
				_ = s.m.Unrelinquish(mg)
			}
		}
	}
	settle := func() {
		for range 40 {
			if w.fo != nil {
				w.step()
			}
			w.tick()
		}
	}
	settle()
	if w.primaryRuns() {
		return
	}
	p := w.servers[w.primary]
	reason := p.m.HeldReason()
	switch {
	case w.fo != nil:
		reason = "a failover cannot go on: " + reason
	case p.dir == nil || !p.dir.primary:
		reason = "the primary the catalog names has no primary directory"
	}
	if reason == "" {
		var dbg []string
		for _, n := range w.members {
			o := w.servers[n]
			dbg = append(dbg, fmt.Sprintf("%s dir=%+v view=%s epochs=%v blank=%t grants=%v info=%+v", n, o.dir, o.view, o.g.Epochs(), o.g.blank, o.g.Snapshot(), o.m.Info()))
		}
		files, _ := filepath.Glob(filepath.Join(p.root, "lease", "*"))
		w.fail("no primary runs and nothing says why (catalog %s, dir %+v)\n%s\n%v", w.primary, p.dir, strings.Join(dbg, "\n"), files)
		return
	}
	w.logf("down with a reason: %s", reason)
	// The operator's way out, on a server with the current history.
	s := w.pick(func(s *mserver) bool { return s.dir != nil && s.dir.branch == w.branch })
	if s == nil {
		return // every copy of the current history was given up
	}
	w.claim(s)
	settle()
	if !w.primaryRuns() {
		var dbg []string
		for _, n := range w.members {
			o := w.servers[n]
			dbg = append(dbg, fmt.Sprintf("%s dir=%+v view=%s legacy=%t epochs=%v blank=%t grants=%v", n, o.dir, o.view, o.legacy, o.g.Epochs(), o.g.blank, o.g.Snapshot()))
		}
		files, _ := filepath.Glob(filepath.Join(s.root, "lease", "*"))
		w.fail("still no primary after the operator's claim on %s: %s\n%s\n%v\n%+v", s.name, s.m.HeldReason(), strings.Join(dbg, "\n"), files, s.m.Info())
	}
}

func newWorld(t *testing.T, seed uint64, size int, ruleOff, mayMix bool) *world {
	w := &world{t: t, rng: rand.New(rand.NewPCG(seed, uint64(size))), clk: clock.NewFake(time.Unix(0, 0)), root: tempDir(t),
		servers: map[string]*mserver{}, primary: "s0", ruleOff: ruleOff, seed: seed, cuts: map[[2]string]bool{}, sent: map[[2]string]uint64{}}
	mixed := mayMix && w.rng.IntN(4) == 0
	for i := range size {
		s := w.add(mixed && i > 0 && w.rng.IntN(2) == 0, true)
		s.dir = &mdir{signal: i > 0, primary: i == 0}
	}
	for _, n := range w.members {
		w.boot(w.servers[n])
	}
	for range 3 {
		w.tick()
	}
	w.on = w.on || ruleOff && !mixed
	return w
}

func (w *world) drain() {
	for _, s := range w.servers {
		if s.m != nil {
			s.m.wg.Wait()
			s.m.fl.waitAll()
		}
	}
}

func runModel(t *testing.T, seed uint64, size int, ruleOff bool) *world {
	w := newWorld(t, seed, size, ruleOff, true)
	w.faults = true
	for i := 0; i < 120 && len(w.bad) == 0; i++ {
		w.op()
	}
	if len(w.bad) == 0 {
		w.heal()
	}
	w.drain()
	return w
}

// failover runs a whole failover to the server.
func (w *world) failover(to string) {
	w.fo = &mfail{from: w.primary, to: to}
	for i := 0; i < 60 && w.fo != nil; i++ {
		w.step()
		w.tick()
	}
	if w.primary != to {
		w.t.Fatalf("the failover to %s did not happen:\n%s", to, strings.Join(w.trace, "\n"))
	}
}

func (w *world) ticks(n int) {
	for range n {
		w.tick()
	}
}

// The three faults that were found by hand, on the model: with the rule the old directory stays stopped, without it each is found.
func TestEpochModelScenarios(t *testing.T) {
	for name, run := range map[string]func(w *world){
		// issue 120: the old primary comes back while the new one is down
		"the old primary returns while the new one is down": func(w *world) {
			s0, s1 := w.servers["s0"], w.servers["s1"]
			w.crash(s0)
			w.failover("s1")
			w.crash(s1)
			w.boot(s0)
			w.ticks(20)
		},
		// review H1: a lease that is adopted on a server with an old directory must not start it
		"an adoption on the server of the old directory": func(w *world) {
			s0, s1 := w.servers["s0"], w.servers["s1"]
			w.crash(s0)
			w.failover("s1")
			w.crash(s1)
			w.boot(s0)
			if err := s0.m.Adopt(mg, AdoptFence); err != nil {
				w.t.Fatal(err)
			}
			w.ticks(20)
		},
		// review C1: something said before a later failover must not count after it
		"a rolled back switchover, then a failover": func(w *world) {
			s0, s1 := w.servers["s0"], w.servers["s1"]
			w.fo = &mfail{from: "s0", to: "s1"}
			w.step()
			w.ticks(8)
			w.rollback()
			w.ticks(8)
			w.crash(s0)
			w.failover("s1")
			w.crash(s1)
			w.boot(s0)
			w.ticks(20)
		},
		// review H-1: a claim that cannot be used while the owner runs expires; the owner stops much later
		"a claim that was refused and expired": func(w *world) {
			s0, s1 := w.servers["s0"], w.servers["s1"]
			w.crash(s0)
			w.failover("s1")
			w.boot(s0)
			w.ticks(8)
			if err := ClaimEpoch(filepath.Join(s0.root, "lease"), mg, Claim{At: w.top(), Forced: true, Overrule: true, Made: w.now()}); err != nil {
				w.t.Fatal(err)
			}
			w.ticks(8)
			w.clk.Advance(ClaimLife + time.Minute)
			w.ticks(20)
			w.crash(s1)
			w.ticks(20)
		},
		// review: a majority records the claim, and a fault keeps it out of the role file for longer than the claim lives
		"a claim granted and not written stays up": func(w *world) {
			s0 := w.servers["s0"]
			s0.writeFails = true
			if err := ClaimEpoch(filepath.Join(s0.root, "lease"), mg, Claim{At: w.top(), Made: w.now()}); err != nil {
				w.t.Fatal(err)
			}
			w.ticks(8)
			if w.top() <= s0.dir.epoch {
				w.t.Fatal("the claim was not recorded")
			}
			w.crash(s0)
			w.clk.Advance(ClaimLife + time.Minute)
			s0.writeFails = false
			w.boot(s0)
			w.ticks(30)
			if !s0.dir.running {
				w.fail("the sole owner stays held: %s", s0.m.HeldReason())
			}
		},
		// review: the task fails after the epoch was taken, the candidate stays up and keeps its lease
		"a failover that is given up while the candidate stays up": func(w *world) {
			s0 := w.servers["s0"]
			w.crash(s0)
			w.fo = &mfail{from: "s0", to: "s1"}
			w.step()
			w.ticks(12)
			w.step()
			if w.fo == nil || w.fo.step != 2 {
				w.t.Fatal("no epoch was taken")
			}
			w.abandon()
			w.boot(s0)
			for range 8 {
				w.ticks(40)
				_ = s0.m.Retake(context.Background(), mg, top(t, s0), []string{"s1"}, nil)
				_ = s0.m.Resume(context.Background(), mg)
			}
			if !s0.dir.running {
				w.fail("the old primary stays held: %s", s0.m.HeldReason())
			}
		},
		// the operator's claim is made, the server goes away before it uses it, and another failover happens
		"a claim that was not used before a later failover": func(w *world) {
			s0, s1 := w.servers["s0"], w.servers["s1"]
			w.crash(s0)
			if err := ClaimEpoch(filepath.Join(s0.root, "lease"), mg, Claim{At: w.top(), Forced: true, Made: w.now()}); err != nil {
				w.t.Fatal(err)
			}
			w.failover("s1")
			w.crash(s1)
			w.boot(s0)
			w.ticks(20)
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t, 1, 3, false, false)
			run(w)
			w.drain()
			if len(w.bad) > 0 || w.servers["s0"].dir.running != strings.Contains(name, "stays up") {
				t.Fatalf("%v\n%s", w.bad, strings.Join(w.trace, "\n"))
			}
			if strings.HasPrefix(name, "a claim") || strings.Contains(name, "stays up") {
				return // without the rule there is no claim
			}
			w = newWorld(t, 1, 3, true, false)
			run(w)
			w.drain()
			if len(w.bad) == 0 {
				t.Fatalf("not found with the rule off\n%s", strings.Join(w.trace, "\n"))
			}
		})
	}
}

func TestEpochModel(t *testing.T) {
	for _, size := range []int{2, 3, 5} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			t.Parallel()
			for seed := range *modelSeeds {
				if *modelSeed >= 0 && seed != *modelSeed {
					continue
				}
				w := runModel(t, uint64(seed), size, false)
				if len(w.bad) > 0 {
					t.Fatalf("seed %d, %d servers: %s\n%s", seed, size, w.bad[0], strings.Join(w.trace, "\n"))
				}
				if *modelSeed >= 0 {
					t.Log(strings.Join(w.trace, "\n"))
				}
			}
		})
	}
}

// The model finds faults when the rule is off.
func TestEpochModelFindsFaultsWithTheRuleOff(t *testing.T) {
	if *modelSeeds < 100 {
		t.Skip("part of the long run; the scenarios cover the named faults in every run")
	}
	var stale, two bool
	for seed := range 500 {
		w := runModel(t, uint64(seed), 3, true)
		for _, b := range w.bad {
			stale = stale || strings.Contains(b, "started a primary on history")
			two = two || strings.Contains(b, "primaries run at once")
		}
		if stale {
			t.Logf("seed %d: %s (two at once seen: %t)", seed, w.bad[0], two)
			return
		}
	}
	t.Fatal("the model did not find a stale start with the rule off")
}

// A one-server cluster behaves as before: it grants itself the lease whatever its grantor has on disk.
func TestAOneServerClusterWithoutAGrantFileStillHoldsItsLease(t *testing.T) {
	clk := clock.NewFake(time.Unix(0, 0))
	dir := tempDir(t)
	g, err := NewGrantor(clk, margin, dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, epoch := range []func(int32) int64{nil, func(int32) int64 { return 3 }} {
		m, err := New(Config{Self: "a", Clock: clk, Duration: dur, Renew: 2 * time.Second, Margin: margin, Grantor: g, Voter: &fakeVoter{},
			Source: fakeSource{Topology{Groups: []int32{1}, Members: []string{"a"}}}, Instance: &fakeInstance{running: true}, Dir: dir, Epoch: epoch})
		if err != nil {
			t.Fatal(err)
		}
		m.Renew(context.Background())
		m.wg.Wait()
		if !m.Holds(1) {
			t.Fatal("the lease is not held")
		}
	}
}
