// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package atomicvis

import (
	"fmt"
	"time"
)

// settingsReasons are the reasons that a node does not run what the cluster expects (design 4.1, N1): recording, the mode, the action, the window and the
// settings hash. wantAction is the action the nodes must have. Every reachable node is looked at, standbys too: one that is promoted must be right.
func (s *Service) settingsReasons(set Settings, st DBState, rs []reading, wantAction Action) []Reason {
	var out []Reason
	version := commonVersion(rs)
	want := ""
	if version != "" {
		want = expectedHash(version, st.Mode, set, wantAction)
	}
	versionNoted := false
	for _, r := range rs {
		if !r.ok() {
			continue // baseReasons names it
		}
		obj := fmt.Sprintf("node %d", r.Node.ID)
		if !r.St.Recording {
			out = append(out, reason(CodeClusterNotReady, obj, "%s does not record distributed transactions for this database.", r.Node))
		}
		if r.St.Mode != st.Mode {
			out = append(out, reason(CodeSettingsDiffer, obj, "%s runs the mode %q, the cluster is in %q.", r.Node, r.St.Mode, st.Mode))
		}
		if version == "" && !versionNoted {
			versionNoted = true
			out = append(out, reason(CodeSettingsDiffer, "cluster", "The nodes have different versions of kingres_shard."))
		}
		if r.St.Action != wantAction {
			out = append(out, reason(CodeSettingsDiffer, obj, "%s has dtx_window_action %q, it must be %q.", r.Node, r.St.Action, wantAction))
		}
		if r.St.Slop != set.Slop {
			out = append(out, reason(CodeSettingsDiffer, obj, "%s has av_slop %s, the cluster setting is %s: the manager does not read changed values yet, so a stage above record is refused.", r.Node, r.St.Slop, set.Slop))
		}
		if r.St.Retention != set.MemberRetention {
			out = append(out, reason(CodeSettingsDiffer, obj, "%s has dtx_member_retention %s, the cluster setting is %s: the manager does not read changed values yet, so a stage above record is refused.", r.Node, r.St.Retention, set.MemberRetention))
		}
		if r.St.DtxWindow != set.DtxWindow {
			out = append(out, reason(CodeSettingsDiffer, obj, "%s has dtx_window %s, the cluster setting is %s.", r.Node, r.St.DtxWindow, set.DtxWindow))
		}
		if want != "" && r.St.SettingsHash != want && r.St.Action == wantAction && r.St.DtxWindow == set.DtxWindow && r.St.Slop == set.Slop && r.St.Retention == set.MemberRetention && r.St.Mode == st.Mode {
			out = append(out, reason(CodeSettingsDiffer, obj, "The settings hash of %s differs from the expected one.", r.Node))
		}
	}
	return out
}

// readyReasons are the reasons that the cluster is not ready for a mode that records (design 4.1, 4.3 step 2): the state of the keeper, the settings of the nodes,
// the group of every primary, the acknowledgement of the push, the clock and start of the instance. wantAction is the action the nodes must have; needAge,
// when above zero, is how long every group must have been ready (the record stage).
func (s *Service) readyReasons(set Settings, st DBState, rs []reading, wantAction Action, needAge time.Duration) []Reason {
	var out []Reason
	if !st.ClusterReady {
		why := st.GapReason
		if why == "" {
			why = "recording has not been made continuous yet"
		}
		out = append(out, reason(CodeClusterNotReady, "cluster", "The cluster is not ready: %s.", why))
	}
	out = append(out, s.settingsReasons(set, st, rs, wantAction)...)
	for _, r := range rs {
		if !r.ok() || !r.Node.Primary {
			continue
		}
		obj := fmt.Sprintf("node %d", r.Node.ID)
		g := fmt.Sprintf("group %d", r.Node.GroupID)
		if !r.St.GroupReady {
			note := r.St.GroupNote
			if note == "" {
				note = "no reason given"
			}
			out = append(out, reason(CodeClusterNotReady, g, "Group %d is not ready (%s).", r.Node.GroupID, note))
		} else if needAge > 0 && r.St.ReadyAge < needAge {
			out = append(out, reason(CodeClusterNotReady, g, "Group %d has been ready for %s; the next stage needs %s of continuous recording (dtx_member_retention + Wt).", r.Node.GroupID, r.St.ReadyAge.Round(time.Second), needAge.Round(time.Second)))
		}
		if st.ExpectedHash != "" && (r.St.CatalogVersion != st.CatalogVersion || r.St.ClusterReady != st.ClusterReady || r.St.ExpectedHash != st.ExpectedHash) {
			out = append(out, reason(CodeClusterNotReady, obj, "%s has not acknowledged the cluster state of version %d (it holds %d).", r.Node, st.CatalogVersion, r.St.CatalogVersion))
		}
		if r.St.Young {
			out = append(out, reason(CodeClusterNotReady, g, "%s is young: it started, was promoted or had a clock jump less than Wt + dtx_window ago.", r.Node))
		}
		if r.St.ClockAnomaly {
			out = append(out, reason(CodeClusterNotReady, g, "%s reports a clock anomaly.", r.Node))
		}
	}
	return out
}
