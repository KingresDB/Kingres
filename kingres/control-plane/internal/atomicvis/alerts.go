// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package atomicvis

import (
	"fmt"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/monitor"
)

// The alert kinds of atomic visibility (design 8; contract 0.36.0). All of them are about the cluster (subject "cluster|database:<name>|..."), raised by the keeper
// and cleared by it when the condition is gone. clockSkew of the design is not raised here: the wall clocks are not used for correctness, and the existing alert
// clockDifference already says when they differ.
const (
	AlertMemberBacklog = "dtxMemberBacklog"
	AlertWaitHigh      = "atomicVisibilityWaitHigh"
	AlertInDoubt       = "inDoubtDecidedTransaction"
	AlertErrorsHigh    = "atomicVisibilityErrorsHigh"
	AlertGroupNotReady = "atomicVisibilityGroupNotReady"
	AlertWindowOverrun = "dtxWindowOverrun"
	AlertIncident      = "dtxIncident"
	AlertClockAnomaly  = "monotonicClockAnomaly"
)

// Titles of the alerts (the alert table shows them).
var AlertTitles = map[string]string{
	AlertMemberBacklog: "The evidence table of distributed transactions is growing", AlertWaitHigh: "Reads wait long for distributed transactions",
	AlertInDoubt: "A decided distributed transaction is not complete everywhere", AlertErrorsHigh: "Atomic visibility fails many statements",
	AlertGroupNotReady: "Atomic visibility cannot read a group", AlertWindowOverrun: "A prepare phase was longer than dtx_window",
	AlertIncident: "A distributed transaction lost a part", AlertClockAnomaly: "The monotonic clock of a node is not steady",
}

// Thresholds of the conditions.
const (
	inDoubtWarn     = 10 * time.Second
	inDoubtCritical = 60 * time.Second // the design: critical after 60 s
	errorsMinCount  = 5
	errorsWarnRate  = 0.01
	errorsCritRate  = 0.10
	waitMinCount    = 10
)

func alertKinds() map[string]bool {
	m := map[string]bool{}
	for k := range AlertTitles {
		m[k] = true
	}
	return m
}

func subject(db string, more ...string) string {
	s := "cluster|database:" + api.SubjectEscape(db)
	for _, m := range more {
		s += "|" + m
	}
	return s
}

// conditionsFor are the problems that a pass saw for a database that records. The group and the node that block are named in the subject and the message.
func conditionsFor(st DBState, smp *sample, set Settings) []monitor.Condition {
	var out []monitor.Condition
	db := st.Database
	add := func(kind, sev, subj, msg string) {
		out = append(out, monitor.Condition{Kind: kind, Severity: sev, Subject: subj, Message: msg})
	}
	enforcing := st.Mode == ModeEnforce
	failSev := "warning"
	if enforcing {
		failSev = "critical"
	}

	var incidents int64
	for _, r := range smp.Readings {
		if !r.ok() {
			continue
		}
		host := "server:" + api.SubjectEscape(r.Node.Host)
		grp := fmt.Sprintf("group:%d", r.Node.GroupID)
		if r.St.MemberRows >= set.MemberMaxRows {
			add(AlertMemberBacklog, "critical", subject(db, grp, host), fmt.Sprintf("dtx_member of database %q holds %d rows on %s, the cap is %d: the oldest rows are removed after the cluster is marked not ready.", db, r.St.MemberRows, r.Node, set.MemberMaxRows))
		} else if r.St.MemberRows*2 >= set.MemberMaxRows {
			add(AlertMemberBacklog, "warning", subject(db, grp, host), fmt.Sprintf("dtx_member of database %q holds %d rows on %s, half of the cap of %d: a participant may be down or removed, or a snapshot is open for long.", db, r.St.MemberRows, r.Node, set.MemberMaxRows))
		}
		if a := r.St.DecidedPendingAge; a != nil && *a >= inDoubtWarn {
			sev := "warning"
			if *a >= inDoubtCritical {
				sev = "critical"
			}
			add(AlertInDoubt, sev, subject(db, grp, host), fmt.Sprintf("A distributed transaction of database %q that is committed on one group is still prepared on group %d (%s) after %s: statements that read both groups wait or fail until it is committed.", db, r.Node.GroupID, r.Node, a.Round(time.Second)))
		}
		if r.St.ClockAnomaly {
			add(AlertClockAnomaly, failSev, subject(db, grp, host), fmt.Sprintf("%s reports that its monotonic clock and its boot clock diverge: statements that include group %d fail until it has been steady for Wt.", r.Node, r.Node.GroupID))
		}
		incidents += r.St.IncidentRows
	}
	if incidents > 0 {
		add(AlertIncident, "warning", subject(db), fmt.Sprintf("%d row(s) of dtx_incident in database %q: after an asynchronous failover a distributed transaction lost its part. It is partial in the database itself and is read as it is (design 0).", incidents, db))
	}

	// Readiness: the group and the node that block, named. Only a database that is expected to read (observe, enforce) raises it; in record it is the
	// precondition of the next stage and the status shows it.
	if st.Mode.Rank() >= ModeObserve.Rank() {
		if !st.ClusterReady {
			why := st.GapReason
			if why == "" {
				why = "no reason recorded"
			}
			add(AlertGroupNotReady, failSev, subject(db, "readiness"), fmt.Sprintf("The cluster is not ready for atomic visibility of database %q: %s. Covered statements fail with evidence missing until the readiness is restored.", db, why))
		}
		for _, r := range smp.Readings {
			if !r.ok() || !r.Node.Primary {
				continue
			}
			host := "server:" + api.SubjectEscape(r.Node.Host)
			grp := fmt.Sprintf("group:%d", r.Node.GroupID)
			switch {
			case !r.St.GroupReady:
				note := r.St.GroupNote
				if note == "" {
					note = "no reason given"
				}
				add(AlertGroupNotReady, failSev, subject(db, grp, host, "notReady"), fmt.Sprintf("Group %d (%s) is not ready for atomic visibility of database %q (%s): statements that include it fail with evidence missing.", r.Node.GroupID, r.Node, db, note))
			case r.St.Young:
				add(AlertGroupNotReady, "info", subject(db, grp, host, "young"), fmt.Sprintf("Group %d (%s) is young (it started or was promoted less than Wt + dtx_window ago): statements that include it wait up to av_young_wait, then fail.", r.Node.GroupID, r.Node))
			}
		}
		for _, bad := range settingsDiffer(set, st, smp.Readings) {
			add(AlertGroupNotReady, failSev, subject(db, fmt.Sprintf("group:%d", bad.group), "settings"), fmt.Sprintf("%s Statements that include group %d fail with evidence missing.", bad.msg, bad.group))
		}
	}

	if smp.Overruns > 0 {
		sev := "warning"
		msg := fmt.Sprintf("%.0f prepare phase(s) of database %q were longer than dtx_window (%s) since the last pass; they were only counted.", smp.Overruns, db, set.DtxWindow)
		if enforcing {
			sev = "critical"
			msg = fmt.Sprintf("%.0f prepare phase(s) of database %q were longer than dtx_window (%s) since the last pass; the distributed transactions were rolled back.", smp.Overruns, db, set.DtxWindow)
		}
		add(AlertWindowOverrun, sev, subject(db), msg)
	}
	if smp.WaitCount >= waitMinCount {
		if mean := smp.WaitSum / smp.WaitCount; mean >= set.WaitTimeout.Seconds()/2 {
			add(AlertWaitHigh, "warning", subject(db), fmt.Sprintf("Covered statements of database %q waited %.1f s on average for decided transactions since the last pass (the limit av_wait_timeout is %s).", db, mean, set.WaitTimeout))
		}
	}
	if smp.Errors >= errorsMinCount {
		rate := 1.0
		if smp.Validations > 0 {
			rate = smp.Errors / smp.Validations
		}
		if rate > errorsWarnRate {
			sev := "warning"
			if rate >= errorsCritRate {
				sev = "critical"
			}
			add(AlertErrorsHigh, sev, subject(db), fmt.Sprintf("%.0f statement(s) of database %q failed with an atomic visibility error since the last pass (%.1f percent of the validations). Lower the stage or press the kill switch if it keeps up.", smp.Errors, db, rate*100))
		}
	}
	return out
}

type settingsProblem struct {
	group int32
	msg   string
}

// settingsDiffer lists the primaries whose settings differ from what the cluster expects, one line each (the first reason of the node).
func settingsDiffer(set Settings, st DBState, rs []reading) []settingsProblem {
	var out []settingsProblem
	version := commonVersion(rs)
	for _, r := range rs {
		if !r.ok() || !r.Node.Primary {
			continue
		}
		switch {
		case version == "":
			out = append(out, settingsProblem{r.Node.GroupID, "The nodes do not report one version of kingres_shard."})
		case r.St.Mode != st.Mode:
			out = append(out, settingsProblem{r.Node.GroupID, fmt.Sprintf("%s runs the mode %q, the cluster is in %q.", r.Node, r.St.Mode, st.Mode)})
		case r.St.Action != actionFor(st.Mode):
			out = append(out, settingsProblem{r.Node.GroupID, fmt.Sprintf("%s has dtx_window_action %q, it must be %q.", r.Node, r.St.Action, actionFor(st.Mode))})
		case r.St.DtxWindow != set.DtxWindow:
			out = append(out, settingsProblem{r.Node.GroupID, fmt.Sprintf("%s has dtx_window %s, the cluster setting is %s.", r.Node, r.St.DtxWindow, set.DtxWindow)})
		case st.ExpectedHash != "" && r.St.ExpectedHash != "" && r.St.SettingsHash != r.St.ExpectedHash:
			out = append(out, settingsProblem{r.Node.GroupID, fmt.Sprintf("The settings hash of %s differs from the expected one.", r.Node)})
		}
	}
	return out
}
