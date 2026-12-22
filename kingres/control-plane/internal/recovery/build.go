// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package recovery

import (
	"fmt"
	"sort"
	"time"
)

// Milestone kinds of a group.
const (
	MDetected            = "detected"
	MDecided             = "decided"
	MPromoted            = "promoted"
	MWritesResumed       = "writesResumed"
	MTaskFinished        = "taskFinished"
	MFirstClientRead     = "firstClientRead"
	MFirstClientWrite    = "firstClientWrite"
	MRedundancyRestored  = "redundancyRestored"
	sourceRecorded       = "recorded"
	sourceExternal       = "external"
	sourceUnknown        = "unknown"
	alertKind            = "groupUnderReplicated"
	outstandingOpenState = "Fewer standbys stream than requested. Check the standby tasks and the servers (kingres-cli replication status); the alert groupUnderReplicated shows the same after three checks."
)

// NotClaimed is stated in every report: what the product cannot see.
var NotClaimed = []string{
	"The length of the outage as a client saw it: the first failed request is known only to the client.",
	"A recovery point objective: whether an acknowledged operation was lost is known only by comparing a client's own log with the data.",
	"Redundancy before the first check that saw the shortage, and any shortage shorter than the check interval.",
}

// GroupFacts is what the store knows about one group of a failover run.
type GroupFacts struct {
	Group         int32
	FromServer    string
	ToServer      string
	Outcome       string
	DetectedAt    *time.Time // automatic failover only
	DecidedAt     time.Time  // the start of the run
	PromotedAt    *time.Time
	WritesResumed *time.Time
	FinishedAt    *time.Time // of the group, else of the run
	Episode       *Episode   // the episode that belongs to this failover, nil when none was recorded
	Requested     int        // 0: not known
	Observations  []Observation
}

func at(t *time.Time, source, kind string) Milestone {
	if t == nil {
		return Milestone{Kind: kind, Source: sourceUnknown}
	}
	return Milestone{Kind: kind, At: t, Source: source}
}

func dur(from time.Time, to *time.Time) *float64 {
	if to == nil {
		return nil
	}
	d := to.Sub(from).Seconds()
	if d < -WindowTolerance.Seconds() {
		return nil
	}
	if d < 0 {
		d = 0 // inside the clock tolerance: at the reference, not before it
	}
	return &d
}

// firstPass is the earliest observation of kind that explicitly passed and lies inside the window of the failover (not before it started). An
// observation without a result is never a success.
func firstPass(obs []Observation, kind string) *Observation {
	var best *Observation
	for i := range obs {
		o := &obs[i]
		if o.Kind != kind || o.OutsideWindow || o.Result == nil || *o.Result != ResultPass {
			continue
		}
		if best == nil || o.ObservedAt.Before(best.ObservedAt) {
			best = o
		}
	}
	return best
}

// BuildGroup makes the recovery of one group. Nothing is invented: a time that is not recorded stays null, and every duration is measured
// from the one reference (detected when the failover was automatic, else decided).
func BuildGroup(f GroupFacts, now time.Time) GroupRecovery {
	g := GroupRecovery{ShardGroupID: f.Group, FromServerID: f.FromServer, Outcome: f.Outcome, Observations: append([]Observation{}, f.Observations...),
		Durations: map[string]*float64{}}
	if f.ToServer != "" {
		s := f.ToServer
		g.ToServerID = &s
	}
	sort.Slice(g.Observations, func(i, j int) bool { return g.Observations[i].ObservedAt.Before(g.Observations[j].ObservedAt) })
	for i := range g.Observations {
		o := &g.Observations[i]
		if (o.Kind == KindClientRead || o.Kind == KindClientWrite) && o.ObservedAt.Add(WindowTolerance).Before(f.DecidedAt) {
			o.OutsideWindow = true
		}
	}
	decided := f.DecidedAt
	ref := Milestone{Kind: MDecided, At: &decided, Source: sourceRecorded, Detail: "the failover task started"}
	if f.DetectedAt != nil {
		ref = Milestone{Kind: MDetected, At: f.DetectedAt, Source: sourceRecorded, Detail: "the start of the silence that the automatic failover acted on"}
	}
	g.Reference = ref
	detected := at(f.DetectedAt, sourceRecorded, MDetected)
	if f.DetectedAt == nil {
		detected.Detail = "not recorded (a manual failover, or a failover of an older release)"
	}
	read, write := firstPass(g.Observations, KindClientRead), firstPass(g.Observations, KindClientWrite)
	var rt, wt *time.Time
	if read != nil {
		rt = &read.ObservedAt
	}
	if write != nil {
		wt = &write.ObservedAt
	}
	g.Milestones = []Milestone{detected, at(&decided, sourceRecorded, MDecided), at(f.PromotedAt, sourceRecorded, MPromoted),
		at(f.WritesResumed, sourceRecorded, MWritesResumed), at(f.FinishedAt, sourceRecorded, MTaskFinished),
		at(rt, sourceExternal, MFirstClientRead), at(wt, sourceExternal, MFirstClientWrite)}

	// redundancy
	red := Redundancy{Requested: f.Requested, AlertKind: alertKind, AlertSubject: fmt.Sprintf("cluster|group:%d", f.Group)}
	var restored *time.Time
	if e := f.Episode; e != nil {
		id, min, last := e.ID, e.MinStreaming, e.LastStreaming
		red.Known, red.EpisodeID, red.MinStreaming, red.LastStreaming = true, &id, &min, &last
		red.Requested = e.Requested
		s := e.StartedAt
		red.DegradedSince = &s
		red.Open = e.EndedAt == nil
		red.PreExisting = e.StartedAt.Before(f.DecidedAt)
		red.RestoredAtIsUpperBound = e.EndUncertain
		if e.EndedAt != nil && e.EndReason != nil && *e.EndReason != "whole" {
			// the episode ended because nothing was requested any more or the group left: the redundancy was not restored
			red.Known = true
			red.OutstandingAction = "The shortage ended because no standby is requested any more or the group left the cluster; the redundancy was not restored."
		} else if e.EndedAt != nil {
			restored = e.EndedAt
			red.RestoredAt = e.EndedAt
			d := e.EndedAt.Sub(e.StartedAt).Seconds()
			red.DegradedSeconds = &d
		} else {
			d := e.LastSeenAt.Sub(e.StartedAt).Seconds()
			if now.After(e.LastSeenAt) && now.Sub(e.LastSeenAt) < 2*time.Minute {
				d = now.Sub(e.StartedAt).Seconds()
			}
			red.DegradedSeconds = &d
			red.OutstandingAction = outstandingOpenState
		}
	}
	rm := at(restored, sourceRecorded, MRedundancyRestored)
	switch {
	case !red.Known:
		rm.Detail = "no redundancy episode was recorded for this failover: the redundancy is unknown, not instant"
	case red.Open:
		rm.Detail = "the redundancy is not restored yet"
	case red.PreExisting:
		rm.Detail = "the shortage began before the failover, and this time includes that earlier shortage"
	}
	g.Milestones = append(g.Milestones, rm)
	g.Redundancy = red

	base := *ref.At
	g.Durations["toPromoted"] = dur(base, f.PromotedAt)
	g.Durations["toWritesResumed"] = dur(base, f.WritesResumed)
	g.Durations["toTaskFinished"] = dur(base, f.FinishedAt)
	g.Durations["toFirstClientRead"] = dur(base, rt)
	g.Durations["toFirstClientWrite"] = dur(base, wt)
	g.Durations["toRedundancyRestored"] = dur(base, restored)
	return g
}

// DrillFacts is what the store knows about a restore. Finished is the end of the restore (nil while it has not ended).
type DrillFacts struct {
	State        string
	Finished     *time.Time
	Observations []Observation
}

// MarkDrillWindow flags the checks that lie before the end of the restore (they cannot say anything about the restored copy) and every check of a
// restore that has not completed.
func MarkDrillWindow(state string, finished *time.Time, obs []Observation) {
	for i := range obs {
		o := &obs[i]
		if o.Kind != KindDataCheck && o.Kind != KindApplicationCheck {
			continue
		}
		o.OutsideWindow = state != "completed" || finished == nil || o.ObservedAt.Add(WindowTolerance).Before(*finished)
	}
}

// DrillStatus is the one status of a restore drill. `passed` needs the restore to have completed and at least one data check or application check that
// passed inside the window (not before the restore finished), and no such check whose latest result is a failure: of several results of the same check
// (kind and name) the latest counts, so a typing mistake is corrected by recording the check again. A last confirmed transaction alone is never a
// verification (nothing compares it with the restored data); a verified backup is not an input at all.
func DrillStatus(f DrillFacts) (status string, unknown []string) {
	unknown = []string{}
	obs := append([]Observation(nil), f.Observations...)
	MarkDrillWindow(f.State, f.Finished, obs)
	// "latest" is the order of recording (the id), never the time the client gives: observedAt only feeds the window, so a failure recorded after a
	// pass makes the drill failed whatever time it carries, and a pass cannot hide a failure by carrying a later time.
	sort.SliceStable(obs, func(i, j int) bool { return obs[i].ID < obs[j].ID })
	latest := map[string]Observation{}
	last := 0
	for _, o := range obs {
		if o.Kind == KindLastConfirmedTransaction {
			last++
			continue
		}
		if o.OutsideWindow || (o.Kind != KindDataCheck && o.Kind != KindApplicationCheck) {
			continue
		}
		k := o.Kind + "/" + o.Name
		latest[k] = o
	}
	var passed, failed int
	for _, o := range latest {
		if o.Result != nil && *o.Result == ResultPass {
			passed++
		} else {
			failed++
		}
	}
	if last == 0 {
		unknown = append(unknown, "the last transaction the clients had confirmed before the loss")
	}
	if passed+failed == 0 {
		unknown = append(unknown, "the result of any data check or application check on the restored copy, made after the restore finished")
	}
	switch f.State {
	case "running":
		return DrillInProgress, unknown
	case "failed", "canceled", "rolledBack":
		return DrillFailed, unknown
	case "completed":
		switch {
		case failed > 0:
			return DrillFailed, unknown
		case passed == 0:
			return DrillCompletedUnchecked, unknown
		default:
			return DrillPassed, unknown
		}
	}
	return DrillUntested, unknown
}
