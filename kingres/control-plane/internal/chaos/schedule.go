// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package chaos

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/bench"
)

// Trigger fires an event when the system reaches a state, instead of at an
// offset (design 12.6): "when a bucket move enters the phase switching".
type Trigger struct {
	Kind  string `json:"kind"` // "bucket_move_phase" or "failover_step"
	Value string `json:"value"`
}

// Event is one fault of a schedule. A timed event has AtMs and no Trigger; a
// triggered event has a Trigger and no offset.
type Event struct {
	ID          int               `json:"id"`
	AtMs        int64             `json:"at_ms,omitempty"`
	Trigger     *Trigger          `json:"trigger,omitempty"`
	Nemesis     NemesisID         `json:"nemesis"`
	Selector    Selector          `json:"selector"`
	Group       int               `json:"group"`
	Args        map[string]string `json:"args,omitempty"`
	HealAfterMs int64             `json:"heal_after_ms"`
}

// Schedule is the schedule file: a pure function of the seed, the topology
// at the start and the parameters, written before the run and committed with a
// failing run (the file, not the PRNG, is the reproducible artefact).
type Schedule struct {
	Seed       uint64     `json:"seed"`
	Tier       bench.Tier `json:"tier"`
	DurationMs int64      `json:"duration_ms"`
	Groups     int        `json:"groups"`
	Events     []Event    `json:"events"`
}

// Params are the parameters of the generator.
type Params struct {
	Seed       uint64
	Tier       bench.Tier
	DurationMs int64
	Groups     int
	// Nemeses restricts the set; empty means every nemesis allowed on the tier.
	Nemeses []NemesisID
	// MinGapMs and MaxGapMs are the pause between a heal and the next event: a
	// lower bound, not the pace (the scheduler waits for a stable cluster).
	MinGapMs, MaxGapMs int64
	// CoolDownMs is the automatic failover cool-down of a group (5 minutes)
	// and StableEstimateMs the time the generator allows for a stable cluster
	// after it; two events that can reach an automatic failover decision on
	// the same group are at least their sum apart.
	CoolDownMs, StableEstimateMs int64
	// TriggeredPercent is the share of events fired by a trigger, when
	// MovePhases is not empty.
	TriggeredPercent int
	MovePhases       []string
	// CompoundPercent is the share of events that start while the previous
	// one is still applied (two faults at once).
	CompoundPercent int
}

// DefaultParams returns the defaults of design 12.5 and 12.6: 20 to 120 s
// between events, a 5 minute cool-down.
func DefaultParams(seed uint64, tier bench.Tier, durationMs int64, groups int) Params {
	return Params{Seed: seed, Tier: tier, DurationMs: durationMs, Groups: groups,
		MinGapMs: 20000, MaxGapMs: 120000, CoolDownMs: 300000, StableEstimateMs: 60000}
}

// Generate builds the schedule. It is a pure function of its argument: the
// same Params give the same schedule, on every call.
func Generate(p Params) (*Schedule, error) {
	if p.Groups < 1 || p.DurationMs <= 0 {
		return nil, fmt.Errorf("schedule: groups and duration must be positive")
	}
	if p.MinGapMs <= 0 || p.MaxGapMs < p.MinGapMs {
		return nil, fmt.Errorf("schedule: gap bounds %d..%d", p.MinGapMs, p.MaxGapMs)
	}
	specs, err := pickSpecs(p)
	if err != nil {
		return nil, err
	}
	rng := rand.New(rand.NewPCG(p.Seed, p.Seed^0x9e3779b97f4a7c15))
	s := &Schedule{Seed: p.Seed, Tier: p.Tier, DurationMs: p.DurationMs, Groups: p.Groups}
	count := map[NemesisID]int{}
	lastAuto := map[int]int64{} // per group: time of the last event that can reach A
	t := p.MinGapMs + rng.Int64N(p.MaxGapMs-p.MinGapMs+1)
	id := 0
	for {
		sp := pickWeighted(rng, specs, count)
		g := rng.IntN(p.Groups)
		at := t
		if sp.CanReachAuto {
			if last, ok := lastAuto[g]; ok && at < last+p.CoolDownMs+p.StableEstimateMs {
				at = last + p.CoolDownMs + p.StableEstimateMs
			}
		}
		if at >= p.DurationMs {
			break
		}
		heal := sp.MinHealMs + rng.Int64N(sp.MaxHealMs-sp.MinHealMs+1)
		id++
		ev := Event{ID: id, AtMs: at, Nemesis: sp.ID, Group: g, HealAfterMs: heal,
			Selector: sp.Selectors[rng.IntN(len(sp.Selectors))]}
		if len(p.MovePhases) > 0 && p.TriggeredPercent > 0 && rng.IntN(100) < p.TriggeredPercent {
			ev.AtMs = 0
			ev.Trigger = &Trigger{Kind: "bucket_move_phase", Value: p.MovePhases[rng.IntN(len(p.MovePhases))]}
		}
		s.Events = append(s.Events, ev)
		count[sp.ID]++
		if sp.CanReachAuto {
			lastAuto[g] = at
		}
		gap := p.MinGapMs + rng.Int64N(p.MaxGapMs-p.MinGapMs+1)
		if p.CompoundPercent > 0 && rng.IntN(100) < p.CompoundPercent {
			// The next event starts while this one is still applied.
			t = at + heal/2
		} else {
			t = at + heal + gap
		}
	}
	if err := s.Validate(); err != nil {
		return nil, err
	}
	return s, nil
}

func pickSpecs(p Params) ([]Spec, error) {
	allowed := ForTier(p.Tier)
	if len(p.Nemeses) == 0 {
		var out []Spec
		for _, sp := range allowed {
			// N8b is a TLS outage listed apart and never part of a random
			// lease run: it must be asked for by name.
			if !sp.NotALeaseTest {
				out = append(out, sp)
			}
		}
		if len(out) == 0 {
			return nil, fmt.Errorf("schedule: no nemesis is allowed on tier %s", p.Tier)
		}
		return out, nil
	}
	var out []Spec
	for _, id := range p.Nemeses {
		sp, ok := Find(id)
		if !ok {
			return nil, fmt.Errorf("schedule: unknown nemesis %s", id)
		}
		if !sp.AllowedOn(p.Tier) {
			return nil, fmt.Errorf("schedule: nemesis %s does not run on tier %s", id, p.Tier)
		}
		out = append(out, sp)
	}
	return out, nil
}

// pickWeighted draws a nemesis with weight divided by one plus the number of
// times it was already used, so that every mechanism gets its turn.
func pickWeighted(rng *rand.Rand, specs []Spec, count map[NemesisID]int) Spec {
	total := 0.0
	w := make([]float64, len(specs))
	for i, sp := range specs {
		w[i] = float64(sp.Weight) / float64(1+count[sp.ID])
		total += w[i]
	}
	x := rng.Float64() * total
	for i := range specs {
		x -= w[i]
		if x < 0 {
			return specs[i]
		}
	}
	return specs[len(specs)-1]
}

// Validate checks a schedule: every event has a heal, a known nemesis that is
// allowed on the tier, a selector that the nemesis supports, a group inside
// the topology, unique ids, and timed events are sorted by offset.
func (s *Schedule) Validate() error {
	ids := map[int]bool{}
	var last int64 = -1
	for _, e := range s.Events {
		sp, ok := Find(e.Nemesis)
		if !ok {
			return fmt.Errorf("event %d: unknown nemesis %s", e.ID, e.Nemesis)
		}
		if !sp.AllowedOn(s.Tier) {
			return fmt.Errorf("event %d: nemesis %s does not run on tier %s", e.ID, e.Nemesis, s.Tier)
		}
		if ids[e.ID] {
			return fmt.Errorf("event %d: duplicate id", e.ID)
		}
		ids[e.ID] = true
		if e.HealAfterMs <= 0 {
			return fmt.Errorf("event %d: every fault has a heal", e.ID)
		}
		if e.Group < 0 || e.Group >= s.Groups {
			return fmt.Errorf("event %d: group %d outside 0..%d", e.ID, e.Group, s.Groups-1)
		}
		okSel := false
		for _, x := range sp.Selectors {
			if x == e.Selector {
				okSel = true
			}
		}
		if !okSel {
			return fmt.Errorf("event %d: selector %s is not valid for %s", e.ID, e.Selector, e.Nemesis)
		}
		if e.Trigger != nil {
			if e.AtMs != 0 || e.Trigger.Kind == "" || e.Trigger.Value == "" {
				return fmt.Errorf("event %d: a triggered event has a trigger and no offset", e.ID)
			}
			continue
		}
		if e.AtMs < last {
			return fmt.Errorf("event %d: timed events must be sorted by offset", e.ID)
		}
		last = e.AtMs
	}
	return nil
}

// JSON returns the schedule file.
func (s *Schedule) JSON() ([]byte, error) { return json.MarshalIndent(s, "", "  ") }

// ParseSchedule reads a schedule file and validates it.
func ParseSchedule(b []byte) (*Schedule, error) {
	var s Schedule
	if err := json.Unmarshal(b, &s); err != nil {
		return nil, fmt.Errorf("schedule: %w", err)
	}
	if err := s.Validate(); err != nil {
		return nil, err
	}
	return &s, nil
}

// CountByNemesis returns how many events each nemesis has.
func (s *Schedule) CountByNemesis() map[NemesisID]int {
	m := map[NemesisID]int{}
	for _, e := range s.Events {
		m[e.Nemesis]++
	}
	return m
}

// Shrink returns the schedules obtained by removing one event at a time, for
// the minimisation of a failing schedule (design 12.6, optional).
func (s *Schedule) Shrink() []*Schedule {
	var out []*Schedule
	for i := range s.Events {
		c := *s
		c.Events = append(append([]Event(nil), s.Events[:i]...), s.Events[i+1:]...)
		out = append(out, &c)
	}
	return out
}
