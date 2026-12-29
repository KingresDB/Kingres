// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/auth"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/store"
)

func TestJudgeHealth(t *testing.T) {
	healthy := store.ClusterSummary{Health: "healthy"}
	for _, tc := range []struct {
		name   string
		sum    store.ClusterSummary
		alerts api.OpenAlerts
		silent bool
		want   string
		why    string
	}{
		{name: "nothing wrong", sum: healthy, alerts: api.OpenAlerts{Warning: 3, Info: 2}, want: "healthy"},
		{name: "a critical alert", sum: healthy, alerts: api.OpenAlerts{Critical: 1}, want: "degraded", why: "1 critical alerts"},
		{name: "not every server answered", sum: healthy, alerts: api.OpenAlerts{Partial: true}, want: "degraded", why: "not fully known"},
		{name: "the leader did not answer", sum: healthy, silent: true, want: "degraded", why: "leader did not answer"},
		{name: "critical stays critical", sum: store.ClusterSummary{Health: "critical", HealthReasons: []string{"map"}}, alerts: api.OpenAlerts{Partial: true}, want: "critical", why: "map"},
	} {
		health, reasons := judgeHealth(tc.sum, tc.alerts, tc.silent)
		if health != tc.want || !strings.Contains(strings.Join(reasons, ";"), tc.why) || (tc.want == "healthy" && len(reasons) != 0) {
			t.Errorf("%s: %s %v", tc.name, health, reasons)
		}
	}
}

func overview(t *testing.T, e *env) api.ClusterOverview {
	t.Helper()
	w := e.do(req{method: "GET", path: "/api/v1/cluster", bearer: e.token(auth.RoleAdmin)})
	var out api.ClusterOverview
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &out) != nil {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	return out
}

func TestClusterStatusIsNotHealthyWhenAServerDidNotAnswer(t *testing.T) {
	e := newEnv(t)
	e.initialize()
	e.srv.deps.OpenAlertCounter = func(context.Context) (api.OpenAlerts, error) { return api.OpenAlerts{Partial: true}, nil }
	if got := overview(t, e); got.Health != "degraded" || len(got.HealthReasons) == 0 {
		t.Fatalf("%s %v", got.Health, got.HealthReasons)
	}
}

// Issue 126: a follower showed the default automatic failover settings and counted the groups with its own replica target.
func TestClusterStatusOfAFollowerHasTheLeadersSettings(t *testing.T) {
	fw := &direct{leader: "leader-1"}
	leader, follower := twoServers(t, fw)
	leader.mem.Settings.AutoFailover = api.AutoFailoverSettings{Enabled: true, TimeoutSeconds: 30, MaxCount: 10}
	leader.mem.Settings.DefaultReplicaCount = 2
	follower.mem.Settings.DefaultReplicaCount = 0
	follower.mem.Summary.Servers.Total = 3
	follower.mem.Summary.StandbyCounts = []int{1, 2}
	got := overview(t, follower)
	if !got.AutoFailover.Enabled || got.AutoFailover.MaxCount != 10 {
		t.Fatalf("auto failover: %+v", got.AutoFailover)
	}
	if got.UnderReplicatedGroups != 1 || got.Health != "degraded" {
		t.Fatalf("%d %s %v", got.UnderReplicatedGroups, got.Health, got.HealthReasons)
	}
	// Without the leader the follower says that it does not know.
	fw.target = nil
	got = overview(t, follower)
	if got.Health != "degraded" || !strings.Contains(strings.Join(got.HealthReasons, ";"), "leader did not answer") {
		t.Fatalf("%s %v", got.Health, got.HealthReasons)
	}
}

func TestSettingsWarnWhenTheCAKeyIsNotEscrowed(t *testing.T) {
	for _, tc := range []struct {
		name    string
		enabled bool
		auto    bool
		servers int
		want    string
	}{
		{"off, automatic failover", false, true, 3, warnCaAutoFailover},
		{"off, several servers", false, false, 2, warnCaManyServers},
		{"off, one server", false, true, 1, ""},
		{"on", true, true, 3, ""},
	} {
		e := newEnv(t, func(d *Deps) { d.Members = &escrowStatusOnly{enabled: tc.enabled} })
		e.initialize()
		e.mem.Settings.AutoFailover.Enabled = tc.auto
		e.mem.ServerList = make([]api.Server, tc.servers)
		w := e.do(req{method: "GET", path: "/api/v1/settings/cluster", bearer: e.token(auth.RoleAdmin)})
		var out api.ClusterSettings
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &out) != nil {
			t.Fatalf("%s: %d %s", tc.name, w.Code, w.Body.String())
		}
		if got := strings.Join(out.Warnings, ";"); got != tc.want {
			t.Errorf("%s: %q", tc.name, got)
		}
	}
}

type escrowStatusOnly struct {
	escrowMembers
	enabled bool
}

func (e *escrowStatusOnly) EscrowStatus(context.Context) (api.CaEscrowStatus, error) {
	return api.CaEscrowStatus{Enabled: e.enabled, HoldsKey: true}, nil
}
