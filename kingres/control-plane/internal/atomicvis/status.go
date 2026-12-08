// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package atomicvis

import (
	"context"
	"sort"
	"strconv"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
)

func ptr[T any](v T) *T { return &v }

func ms(d time.Duration) int64 { return d.Milliseconds() }

func settingsView(set Settings, hash string) api.AtomicVisibilitySettings {
	probs := []api.AtomicVisibilityReason{}
	for _, p := range set.Validate() {
		probs = append(probs, api.AtomicVisibilityReason{Code: CodeSettingsDiffer, Object: p.Setting, Message: p.Message})
	}
	return api.AtomicVisibilitySettings{
		DtxWindowMs: ms(set.DtxWindow), DtxWindowAction: string(set.DtxWindowAction), SlopMs: ms(set.Slop), WtMs: ms(set.Wt()), WaitTimeoutMs: ms(set.WaitTimeout),
		MaxRounds: int32(set.MaxRounds), YoungWaitMs: ms(set.YoungWait), MemberRetentionMs: ms(set.MemberRetention), MemberMaxRows: set.MemberMaxRows,
		MaxParts: int32(set.MaxParts), AvoidRepartition: set.AvoidRepartition, Strict: set.Strict, ExpectedSettingsHash: hash,
		SettingsValid: len(probs) == 0, SettingsProblems: probs,
	}
}

func nodeView(r reading, st DBState, set Settings) api.AtomicVisibilityNode {
	role := "standby"
	if r.Node.Primary {
		role = "primary"
	}
	n := api.AtomicVisibilityNode{NodeID: r.Node.ID, ShardGroupID: r.Node.GroupID, ServerID: r.Node.Host, Role: role, Reachable: r.ok()}
	if !r.ok() {
		n.Detail = ptr("The node did not answer.")
		return n
	}
	s := r.St
	if len(s.Missing) > 0 {
		// Nothing of the node's schema was read: the version is shown as the installed one, and what is missing is the detail.
		n.Version = ptr(s.Version)
		n.Detail = ptr("It lacks what atomic visibility needs: " + SummariseMissing(s.Missing) + ".")
		return n
	}
	n.Version, n.Mode, n.Recording, n.Kill = ptr(s.Version), ptr(string(s.Mode)), ptr(s.Recording), ptr(s.Kill)
	n.GroupReady, n.ReadySeconds = ptr(s.GroupReady), ptr(s.ReadyAge.Seconds())
	n.ClusterReady = ptr(s.ClusterReady)
	n.DtxWindowAction, n.Young, n.ClockAnomaly = ptr(string(s.Action)), ptr(s.Young), ptr(s.ClockAnomaly)
	match := st.ExpectedHash != "" && s.SettingsHash == st.ExpectedHash
	n.SettingsMatch = &match
	if s.GroupNote != "" {
		n.Detail = ptr(s.GroupNote)
	}
	return n
}

// blocking names the first group and node that keep covered statements from reading, or nil; it is only about a database that records.
func blocking(st DBState, rs []reading, set Settings) *api.AtomicVisibilityBlocking {
	if !st.Mode.Recording() {
		return nil
	}
	mk := func(r reading, reason, msg string) *api.AtomicVisibilityBlocking {
		return &api.AtomicVisibilityBlocking{ShardGroupID: ptr(r.Node.GroupID), NodeID: ptr(r.Node.ID), ServerID: ptr(r.Node.Host), Reason: reason, Message: msg}
	}
	for _, r := range primaries(rs) {
		switch {
		case !r.ok():
			return mk(r, "unreachable", r.Node.String()+" does not answer.")
		case len(r.St.Missing) > 0:
			return mk(r, "unsupported", r.Node.String()+" lacks what atomic visibility needs: "+SummariseMissing(r.St.Missing)+".")
		case !r.St.Recording:
			return mk(r, "notRecording", r.Node.String()+" does not record distributed transactions for this database.")
		case !r.St.GroupReady:
			note := r.St.GroupNote
			if note != "" {
				note = " (" + note + ")"
			}
			return mk(r, "notReady", "Group "+strconv.Itoa(int(r.Node.GroupID))+" is not ready"+note+".")
		case r.St.ClockAnomaly:
			return mk(r, "clockAnomaly", r.Node.String()+" reports a clock anomaly.")
		case r.St.Young:
			return mk(r, "young", r.Node.String()+" is young (it started or was promoted a moment ago).")
		}
	}
	if bad := settingsDiffer(set, st, rs); len(bad) > 0 {
		for _, r := range primaries(rs) {
			if r.Node.GroupID == bad[0].group {
				return mk(r, "settingsDiffer", bad[0].msg)
			}
		}
	}
	if !st.ClusterReady {
		why := st.GapReason
		if why == "" {
			why = "recording has not been made continuous yet"
		}
		return &api.AtomicVisibilityBlocking{Reason: "clusterNotReady", Message: "The cluster is not ready: " + why + "."}
	}
	return nil
}

// Status is getAtomicVisibility: the state of the keeper, what every node says, the settings, the metrics summed over the nodes, the kill switch, and what the
// next stage needs now.
func (s *Service) Status(ctx context.Context, db string) (api.AtomicVisibility, error) {
	st, err := s.cfg.Store.Get(ctx, db)
	if err != nil {
		return api.AtomicVisibility{}, err
	}
	set, err := s.settings(ctx)
	if err != nil {
		return api.AtomicVisibility{}, err
	}
	rs, err := s.gather(ctx, db)
	if err != nil {
		return api.AtomicVisibility{}, err
	}
	kill, err := s.cfg.Store.Kill(ctx)
	if err != nil {
		return api.AtomicVisibility{}, err
	}
	out := api.AtomicVisibility{
		Database: db, Mode: string(st.Mode), Scope: string(st.Scope), Supported: true, ClusterReady: st.ClusterReady,
		Nodes: []api.AtomicVisibilityNode{}, Metrics: []api.AtomicVisibilityMetric{},
		Settings: settingsView(set, st.ExpectedHash),
		Kill:     api.AtomicVisibilityKill{Active: kill.Active, PendingServerIds: []string{}},
	}
	if st.GapReason != "" && !st.ClusterReady {
		out.GapReason = ptr(st.GapReason)
	}
	if kill.Active || !kill.Since.IsZero() {
		if !kill.Since.IsZero() {
			t := kill.Since.UTC()
			out.Kill.Since = &t
		}
		if kill.By != "" {
			out.Kill.By = ptr(kill.By)
		}
	}
	pending := map[string]bool{}
	for _, r := range rs {
		out.Nodes = append(out.Nodes, nodeView(r, st, set))
		if !r.ok() {
			out.Partial = true
			pending[r.Node.Host] = true
			continue
		}
		if r.Node.Primary && len(r.St.Missing) > 0 {
			out.Supported = false
		}
		if r.St.Kill != kill.Active {
			pending[r.Node.Host] = true
		}
	}
	for h := range pending {
		out.Kill.PendingServerIds = append(out.Kill.PendingServerIds, h)
	}
	sort.Strings(out.Kill.PendingServerIds)
	out.Blocking = blocking(st, rs, set)
	for _, m := range aggregate(s.readMetrics(ctx, db, rs)) {
		labels := m.Labels
		if labels == nil {
			labels = map[string]string{}
		}
		out.Metrics = append(out.Metrics, api.AtomicVisibilityMetric{Name: m.Name, Labels: labels, Value: m.Value})
	}
	out.Switch = api.AtomicVisibilitySwitch{Reasons: []api.AtomicVisibilityReason{}}
	if next, ok := st.Mode.Next(); ok {
		out.Switch.NextMode = ptr(string(next))
		rsn := s.stageReasons(set, st, rs, next, ScopeAutocommit)
		out.Switch.Allowed = len(rsn) == 0
		if len(rsn) > 0 {
			out.Switch.Reasons = rsn
		}
	}
	if s.cfg.TaskOf != nil {
		if id, running, err := s.cfg.TaskOf(ctx, db); err == nil && running {
			out.TaskID = &id
		}
	}
	return out, nil
}
