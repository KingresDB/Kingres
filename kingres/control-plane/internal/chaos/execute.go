// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package chaos

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/bench"
)

// Execute is the whole of one chaos run on a World: start the cluster, refuse
// to start on a full machine, run the register workload and the other
// workloads under the schedule of faults with the budget watcher looking at
// the machine every 500 ms, heal, wait for quiescence, read the final state,
// check the history. The cluster itself (the real World, items G1 of the
// design) is behind two interfaces; a simulated World (simworld.go) runs the
// same code in a unit test.

// WorldSpec is what a World is asked to form.
type WorldSpec struct {
	Major  int    // 18 or 19
	Root   string // the budget file system of the campaign
	Seed   uint64
	Groups int
}

// Live is a formed cluster, ready for a run. Every method may be called from
// several goroutines.
type Live interface {
	Env() Env
	Nemeses() map[NemesisID]Nemesis
	// Dialer opens a connection to the register table (H-mono) through the
	// product's entry point.
	Dialer() Dialer
	// Store is the database side of the other workloads.
	Store() Store
	// Probes lists the instances that H-probe writes to.
	Probes() []ProbeTarget
	// Sampler reads the machine for the watcher (design 5.3 rule 2).
	Sampler() bench.Sampler
	// Topology returns the topology observations that the monitor collected
	// during the run (kind "topology").
	Topology() []Record
	// Settle runs after the last fault is healed: it waits, bounded, for
	// quiescence and returns the observations of C1 and C2 (quiescence,
	// quiescent_state of each instance, prepared transactions, the plan).
	Settle(ctx context.Context) ([]Record, error)
	// Close stops the servers and removes nothing outside the run's root.
	Close(ctx context.Context) error
}

// World forms a cluster.
type World interface {
	Start(ctx context.Context, spec WorldSpec) (Live, error)
}

// Run statuses. Everything but StatusComplete means the run did not reach its
// planned end.
const (
	StatusComplete = "complete"
	// StatusStoppedEarly: the watcher stopped starting new work (the 65
	// percent line, low memory): the run ended early, healed, and is read.
	StatusStoppedEarly = "stopped_early"
)

// RunConfig describes one run.
type RunConfig struct {
	Spec     WorldSpec
	Duration time.Duration
	// Scale is the number of simulated milliseconds per real millisecond
	// (1 for a real run; more only in a simulated World, where it is the only
	// way to see a whole schedule in a unit test).
	Scale float64
	// WatchEvery is the watcher's interval (bench.WatchInterval by default).
	WatchEvery time.Duration
	Register   RegisterConfig // Workload, Duration, Seed, Group and Host are filled in
	Suite      SuiteConfig    // Duration, Seed, Groups and Probes are filled in
	// Mutant, when set, damages the client side of the run: MutantDropAppend
	// acknowledges every 5th insert without sending it, MutantStaleRead makes
	// the register serve an older version. The checker must report both.
	Mutant string
	// OutsidePath is where the outside_write mutant writes: a path outside the
	// budget file system.
	OutsidePath string
}

// The client-side mutants of the self-test.
const (
	MutantDropAppend = "drop_acked_append"
	MutantStaleRead  = "stale_read"
	// MutantOutsideWrite makes the run itself write OutsideWriteBytes to
	// RunConfig.OutsidePath, outside the budget file system: the watcher must
	// stop the run with outside_write (the self-test of the attribution).
	MutantOutsideWrite = "outside_write"
)

// DefaultRunConfig is the Tier 0 shape of design 5.3: 16 clients at most and
// 200 operations per second at most per load.
func DefaultRunConfig(spec WorldSpec, d time.Duration) RunConfig {
	return RunConfig{Spec: spec, Duration: d, Scale: 1, WatchEvery: bench.WatchInterval,
		Register: RegisterConfig{Clients: 6, Writers: 2, Keys: 4, Rate: 20, OpTimeout: 3 * time.Second},
		Suite:    SuiteConfig{Clients: 2, Rate: 10, ProbeRate: 1, OpTimeout: 3 * time.Second, Accounts: 12}}
}

// Outcome is the result of Execute.
type Outcome struct {
	Schedule  *Schedule
	Record    *RunRecord
	History   *History
	Check     *Result
	Status    string
	Decisions []bench.Decision
	// FinalErr is what could not be read at the end (the checker then also
	// reports the missing observation).
	FinalErr error
	// Expected lists the suite workloads that the RunConfig configured: the
	// evidence gate requires these, not the ones seen in the history.
	Expected []string
}

// Class says how the run counts in the campaign (campaign.md, pass and fail).
func (o *Outcome) Class() (class, why string) {
	if o.Check == nil { // a run that was not checked proves nothing
		if o.Record != nil && o.Record.Applied != o.Record.Healed {
			return "fail", fmt.Sprintf("a fault was left applied (%d applied, %d healed)", o.Record.Applied, o.Record.Healed)
		}
		return "inconclusive", "the history was not checked"
	}
	if o.Record != nil && o.Record.Applied != o.Record.Healed {
		return "fail", fmt.Sprintf("a fault was left applied (%d applied, %d healed)", o.Record.Applied, o.Record.Healed)
	}
	if o.Check != nil {
		for _, v := range o.Check.Violations {
			if v.Check != "INPUT" && v.Kind != "linearizability_undecided" { // undecided is no proof of a violation: listed below as inconclusive
				return "fail", v.Check + "/" + v.Kind + ": " + v.Detail
			}
		}
	}
	for _, d := range o.Decisions {
		if d.Action == bench.HealAndStop {
			return "fail", "stopped by the budget watcher: " + d.Status + ": " + d.Reason
		}
	}
	switch {
	case o.Status != StatusComplete:
		return "inconclusive", "the run ended early: " + o.Status
	case o.FinalErr != nil:
		return "inconclusive", "the final state could not be read: " + o.FinalErr.Error()
	case o.Check != nil && len(o.Check.Violations) > 0:
		return "inconclusive", "the history is incomplete: " + o.Check.Violations[0].Detail
	case o.Check != nil && o.Check.Budget.Beyond:
		return "inconclusive", "beyond budget: " + o.Check.Budget.Reason
	}
	// A pass needs evidence (evidence.go): no violation in an empty run is no pass.
	if m := o.missingEvidence(); len(m) > 0 {
		return "inconclusive", evidenceWhy(m)
	}
	return "pass", ""
}

// StartRefused is returned when the machine is too full to start a run.
type StartRefused struct{ Err error }

func (e *StartRefused) Error() string { return "run refused: " + e.Err.Error() }
func (e *StartRefused) Unwrap() error { return e.Err }

// Execute runs one chaos run of a World.
func Execute(ctx context.Context, w World, cfg RunConfig) (out *Outcome, err error) {
	if cfg.Duration <= 0 || cfg.Spec.Groups < 1 {
		return nil, errors.New("execute: duration and groups must be positive")
	}
	if cfg.Scale <= 0 {
		cfg.Scale = 1
	}
	if cfg.WatchEvery <= 0 {
		cfg.WatchEvery = bench.WatchInterval
	}
	live, err := w.Start(ctx, cfg.Spec)
	if err != nil {
		return nil, fmt.Errorf("forming the cluster: %w", err)
	}
	defer func() {
		cerr := live.Close(context.WithoutCancel(ctx))
		if err == nil && cerr != nil {
			err = fmt.Errorf("stopping the cluster: %w", cerr)
		}
	}()
	sampler := live.Sampler()
	start, serr := sampler.Sample()
	if serr != nil {
		return nil, &StartRefused{fmt.Errorf("the watcher cannot read the machine: %w", serr)}
	}
	if err := bench.CheckStart(start); err != nil {
		return nil, &StartRefused{err}
	}

	sch, err := Generate(DefaultParams(cfg.Spec.Seed, bench.Tier0Rig, int64(float64(cfg.Duration.Milliseconds())*cfg.Scale), cfg.Spec.Groups))
	if err != nil {
		return nil, err
	}
	nems := live.Nemeses()
	env := live.Env()

	watchCtx, stopWatch := context.WithCancel(ctx)
	runCtx, stopRun := context.WithCancel(watchCtx)
	finalCtx, stopFinal := context.WithCancel(watchCtx)
	defer stopRun()
	defer stopFinal()
	var decMu sync.Mutex
	var decisions []bench.Decision
	w2 := &bench.Watcher{Sampler: sampler, Start: start, OnDecision: func(d bench.Decision) {
		decMu.Lock()
		seen := false
		for _, x := range decisions {
			seen = seen || x.Action == d.Action // the watcher repeats a standing decision at every tick
		}
		if !seen {
			decisions = append(decisions, d)
		}
		decMu.Unlock()
		stopRun()
		if d.Action == bench.HealAndStop {
			stopFinal()
		}
	}}
	var watchWG sync.WaitGroup
	watchWG.Add(1)
	tick := time.NewTicker(cfg.WatchEvery)
	go func() {
		defer watchWG.Done()
		defer tick.Stop()
		// The watcher returns on HealAndStop; StopNewWork leaves it running
		// through the settling and the final reads.
		w2.Run(watchCtx, tick.C)
	}()
	defer func() { stopWatch(); watchWG.Wait() }()

	rec := NewRecorderAt(time.Now().Add(-time.Duration(env.NowMs()) * time.Millisecond))
	rcfg := cfg.Register
	rcfg.Workload, rcfg.Duration, rcfg.Seed, rcfg.Host, rcfg.Group = WMono, cfg.Duration, cfg.Spec.Seed, "entry", 0
	scfg := cfg.Suite
	scfg.Duration, scfg.Seed, scfg.Groups, scfg.Probes, scfg.Host = cfg.Duration, cfg.Spec.Seed, cfg.Spec.Groups, live.Probes(), "entry"
	dial, store := live.Dialer(), live.Store()
	var mutWG sync.WaitGroup
	var mutErr atomic.Pointer[error]
	defer mutWG.Wait()
	switch cfg.Mutant {
	case "":
	case MutantDropAppend:
		store = DropAckedAppends(store, 5)
	case MutantStaleRead:
		dial = StaleReads(dial)
	case MutantOutsideWrite:
		if cfg.OutsidePath == "" {
			return nil, errors.New("execute: the outside_write mutant needs RunConfig.OutsidePath")
		}
		mutWG.Add(1)
		go func() {
			defer mutWG.Done()
			select { // let the watcher take its first reading
			case <-runCtx.Done():
				return
			case <-time.After(3 * time.Second):
			}
			if err := WriteOutside(runCtx, cfg.OutsidePath, OutsideWriteBytes); err != nil {
				mutErr.Store(&err)
			}
		}()
	default:
		return nil, fmt.Errorf("execute: unknown mutant %q", cfg.Mutant)
	}
	suite, err := NewSuite(scfg, store, rec)
	if err != nil {
		return nil, err
	}
	if err := rcfg.validate(); err != nil {
		return nil, err
	}

	var wg sync.WaitGroup
	var rr *RunRecord
	var runErr, regErr, suiteErr error
	wg.Add(3)
	go func() { defer wg.Done(); rr, runErr = Run(runCtx, sch, nems, env, DefaultOptions()) }()
	go func() { defer wg.Done(); regErr = RunRegister(runCtx, rcfg, dial, rec) }()
	go func() { defer wg.Done(); suiteErr = suite.Run(runCtx) }()
	wg.Wait()
	mutWG.Wait()
	if e := mutErr.Load(); e != nil {
		return nil, *e
	}
	stopped := runCtx.Err() != nil && ctx.Err() == nil // our own watcher, not the caller
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	for _, e := range []error{runErr, regErr, suiteErr} {
		if e != nil && !stopped {
			return nil, e
		}
	}
	if rr == nil {
		rr = &RunRecord{}
	}

	out = &Outcome{Schedule: sch, Record: rr, Status: StatusComplete, Expected: scfg.workloads()}
	decMu.Lock()
	hard := false
	for _, d := range decisions {
		hard = hard || d.Action == bench.HealAndStop
	}
	decMu.Unlock()
	if stopped {
		out.Status = StatusStoppedEarly
	}

	var obs []Record
	obs = append(obs, live.Topology()...)
	if !hard {
		settled, serr := live.Settle(finalCtx)
		obs = append(obs, settled...)
		finals, ferr := suite.Finals(finalCtx, env.NowMs())
		obs = append(obs, finals...)
		out.FinalErr = errors.Join(serr, ferr)
	}
	obs = append(obs, MakeObs(ObsBudget, env.NowMs(), rr.Budget))
	decMu.Lock()
	out.Decisions = append([]bench.Decision(nil), decisions...)
	decMu.Unlock()
	for _, d := range out.Decisions {
		if d.Action == bench.HealAndStop {
			out.Status = d.Status
		}
	}
	out.History = rec.History(obs)
	res, cerr := Check(out.History, Config{Linearizable: true})
	if cerr != nil {
		return out, cerr
	}
	out.Check = res
	return out, nil
}
