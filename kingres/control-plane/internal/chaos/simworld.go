// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package chaos

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/bench"
)

// SimWorld is a World in memory: a scaled clock, a register store and a
// workload store that share one outage switch, nemeses that only flip it, a
// healthy machine for the watcher, and a topology that is always stable. It
// runs the whole of Execute in a unit test and in `kingres-bench -dry-run`; it
// proves that the parts fit together and that the checker sees a defect, and
// nothing about the product.
type SimWorld struct {
	// Mutant is the defect of the workload store (MutNone for a correct one).
	Mutant SimMutant
	// Scale is the number of simulated milliseconds per real millisecond.
	Scale float64
	// Hook, when set, may change what the watcher reads; it gets the number of
	// the reading (from 1) and the reading.
	Hook func(call int, s *bench.Sample)
	// StartError makes Start fail.
	StartError error

	mu   sync.Mutex
	live []*simLive
}

// Outages returns the number of simulated faults that took the store away,
// over every cluster this world formed.
func (w *SimWorld) Outages() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	n := 0
	for _, l := range w.live {
		for _, nem := range l.nems {
			if sn := nem.(*simNemesis); sn.outage {
				n += int(sn.applied.Load())
			}
		}
	}
	return n
}

// Closed reports how many clusters were closed (every Start must be matched).
func (w *SimWorld) Closed() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	n := 0
	for _, l := range w.live {
		if l.closed.Load() {
			n++
		}
	}
	return n
}

func (w *SimWorld) Start(_ context.Context, spec WorldSpec) (Live, error) {
	if w.StartError != nil {
		return nil, w.StartError
	}
	scale := w.Scale
	if scale <= 0 {
		scale = 1
	}
	reg := &simStore{m: map[string]int64{}, prev: map[string]int64{}}
	st := NewSimStore(12, w.Mutant)
	st.down = &reg.down
	l := &simLive{world: w, env: &simEnv{start: time.Now(), scale: scale, groups: spec.Groups}, reg: reg, st: st, groups: spec.Groups,
		nems: map[NemesisID]Nemesis{}}
	for _, sp := range ForTier(bench.Tier0Rig) {
		l.nems[sp.ID] = &simNemesis{store: reg, outage: sp.ID != N8, on: map[string]bool{}}
	}
	l.sampler = &SimSampler{hook: w.Hook}
	w.mu.Lock()
	w.live = append(w.live, l)
	w.mu.Unlock()
	return l, nil
}

type simLive struct {
	world   *SimWorld
	env     *simEnv
	reg     *simStore
	st      *SimStore
	groups  int
	nems    map[NemesisID]Nemesis
	sampler *SimSampler
	closed  atomic.Bool
}

func (l *simLive) Env() Env                       { return l.env }
func (l *simLive) Nemeses() map[NemesisID]Nemesis { return l.nems }
func (l *simLive) Dialer() Dialer                 { return l.reg.dial }
func (l *simLive) Store() Store                   { return l.st }
func (l *simLive) Sampler() bench.Sampler         { return l.sampler }
func (l *simLive) Close(context.Context) error    { l.closed.Store(true); return nil }

func (l *simLive) Probes() []ProbeTarget {
	var out []ProbeTarget
	for g := 0; g < l.groups; g++ {
		out = append(out, ProbeTarget{fmt.Sprintf("sim-%d-a", g), g}, ProbeTarget{fmt.Sprintf("sim-%d-b", g), g})
	}
	return out
}

// Topology: one primary per group with a valid lease, a rising term.
func (l *simLive) Topology() []Record {
	var out []Record
	for i := int64(0); i < 3; i++ {
		var t TopologyObs
		for g := 0; g < l.groups; g++ {
			var grp struct {
				Group  int   `json:"group"`
				Term   int64 `json:"term"`
				Claims []struct {
					Server     string `json:"server"`
					LeaseValid bool   `json:"lease_valid"`
				} `json:"claims"`
			}
			grp.Group, grp.Term = g, 1+i
			grp.Claims = append(grp.Claims, struct {
				Server     string `json:"server"`
				LeaseValid bool   `json:"lease_valid"`
			}{fmt.Sprintf("sim-%d-a", g), true})
			t.Groups = append(t.Groups, grp)
		}
		out = append(out, MakeObs(ObsTopology, i*1000, t))
	}
	return out
}

func (l *simLive) Settle(context.Context) ([]Record, error) {
	at := l.env.NowMs()
	out := []Record{MakeObs(ObsQuiescence, at, QuiescenceObs{Reached: true}), MakeObs(ObsPlan, at, PlanObs{})}
	for _, inst := range []string{"sim-0-a", "sim-0-b"} {
		out = append(out, MakeObs(ObsQuiescent, at, QuiescentObs{Instance: inst, Term: 4, MapVersion: 7, PlacementHash: "h"}),
			MakeObs(ObsPrepared, at, PreparedObs{Instance: inst}))
	}
	return out, nil
}

// SimSampler is a healthy machine whose readings a test can change.
type SimSampler struct {
	hook func(call int, s *bench.Sample)
	// own is what a hook set as OwnWritten: the one process of the run reports it as write_bytes.
	own   atomic.Int64
	calls atomic.Int64
}

func (s *SimSampler) Sample() (bench.Sample, error) {
	n := int(s.calls.Add(1))
	cur := bench.Sample{BudgetUsed: 1 * bench.GiB, BudgetTotal: bench.BudgetBytes, RootFree: 100 * bench.GiB, TmpFree: 10 * bench.GiB,
		CFree: 100 * bench.GiB, MemAvailable: 20 * bench.GiB}
	if s.hook != nil {
		s.hook(n, &cur)
	}
	s.own.Store(cur.OwnWritten)
	return cur, nil
}

func (s *SimSampler) Processes() ([]bench.ProcInfo, error) {
	return []bench.ProcInfo{{PID: 1, StartTime: 1, Name: "sim", WriteBytes: s.own.Load()}}, nil
}
