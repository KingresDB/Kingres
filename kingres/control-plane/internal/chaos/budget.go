// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package chaos

import "fmt"

// GroupObs is what the monitor sees of one group (design 12.5, 13.3).
type GroupObs struct {
	Group         int
	Primary       string
	StreamingSync int    // streaming standbys with sync_state sync or quorum
	SyncNames     string // value of synchronous_standby_names
}

// Observation is one reading of the monitor, taken at least every 500 ms.
type Observation struct {
	AtMs              int64
	Groups            []GroupObs
	MajorityReachable bool
	// Stable is true when there is one primary per group, the expected
	// standbys stream and no critical alert is open.
	Stable     bool
	Durability string // "sync" is the only value inside the budget
}

// Group returns the observation of a group.
func (o Observation) Group(g int) (GroupObs, bool) {
	for _, x := range o.Groups {
		if x.Group == g {
			return x, true
		}
	}
	return GroupObs{}, false
}

// BudgetState is the live class of a run (design 12.5): within budget until
// the first event applied under a condition that the system is not built to
// survive without loss. It is computed from what was observed, never from the
// schedule.
type BudgetState struct {
	Beyond  bool
	AtEvent int
	AtMs    int64
	Reason  string
}

// Apply records the observation made at the moment event ev is applied. The
// state only ever moves from within to beyond.
func (b *BudgetState) Apply(ev Event, obs Observation) {
	if b.Beyond {
		return
	}
	reason := ""
	g, ok := obs.Group(ev.Group)
	switch {
	case !ok:
		reason = fmt.Sprintf("group %d was not observed", ev.Group)
	case g.StreamingSync == 0:
		reason = fmt.Sprintf("group %d had no streaming synchronous standby", ev.Group)
	case !obs.MajorityReachable:
		reason = "no majority of servers could reach each other"
	case obs.Durability != "sync":
		reason = fmt.Sprintf("database durability is %q, not sync", obs.Durability)
	case !obs.Stable:
		reason = "an earlier event's recovery was not complete (no stable cluster)"
	}
	if reason != "" {
		*b = BudgetState{Beyond: true, AtEvent: ev.ID, AtMs: obs.AtMs, Reason: reason}
	}
}

// MarkNoStable marks the run beyond budget at the event whose wait for a
// stable cluster timed out (design 12.5, pacing).
func (b *BudgetState) MarkNoStable(ev Event, atMs int64) {
	if !b.Beyond {
		*b = BudgetState{Beyond: true, AtEvent: ev.ID, AtMs: atMs, Reason: "no_stable_cluster"}
	}
}

// LossExcused implements the rule for C3: in a within-budget run a lost
// acknowledged write is never excused. In a beyond-budget run the loss is
// excused only for operations acknowledged after the named event and only up
// to the bound that the failover's dry run announced.
func (b BudgetState) LossExcused(ackAtMs int64, lost, announcedBound int) bool {
	if !b.Beyond {
		return false
	}
	return ackAtMs > b.AtMs && lost <= announcedBound
}

// Signal is something the monitor saw happen, used to label the mechanism.
type Signal string

const (
	SigAutoFailoverTask Signal = "auto_failover_task" // in the audit log
	SigLeaseLost        Signal = "lease_lost"         // a lease loss or fencing event
	SigInstanceRestart  Signal = "instance_restart"   // supervised restart
	SigManualTask       Signal = "manual_task"        // a switchover or failover by REST
)

// LabelMechanism decides the mechanism of an event from what was observed, not
// from what the schedule intended (design 12.3 rule 1). An automatic failover
// outranks a lease loss, which outranks a local restart.
func LabelMechanism(sig []Signal) Mechanism {
	has := map[Signal]bool{}
	for _, s := range sig {
		has[s] = true
	}
	switch {
	case has[SigAutoFailoverTask]:
		return MechAuto
	case has[SigManualTask]:
		return MechManual
	case has[SigLeaseLost]:
		return MechLease
	case has[SigInstanceRestart]:
		return MechLocal
	}
	return MechNone
}
