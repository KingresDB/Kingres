// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"context"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/auth"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/recovery"
)

// fakeRecovery answers with reports built by the real builders from fixed facts, and records what it was asked.
type fakeRecovery struct {
	recorded []recovery.ObservationRequest
	actor    string
}

var fakeT0 = time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)

func (f *fakeRecovery) FailoverRecovery(_ context.Context, id int64) (recovery.FailoverRecovery, error) {
	if id == 404 {
		return recovery.FailoverRecovery{}, problem.New(problem.NotFound, "No failover report 404.")
	}
	prom, end := fakeT0.Add(3*time.Second), fakeT0.Add(80*time.Second)
	ep := recovery.Episode{ID: 1, ShardGroupID: 1, StartedAt: fakeT0.Add(4 * time.Second), EndedAt: &end, Requested: 1, MinStreaming: 0, LastStreaming: 1, LastSeenAt: end}
	pass := "pass"
	g := recovery.BuildGroup(recovery.GroupFacts{Group: 1, FromServer: "a", ToServer: "b", Outcome: "done", DecidedAt: fakeT0, PromotedAt: &prom, FinishedAt: &end, Episode: &ep,
		Observations: []recovery.Observation{{ID: 1, SubjectType: "failoverReport", SubjectID: "7", Kind: "clientRead", Result: &pass, ObservedAt: fakeT0.Add(20 * time.Second), Source: "external"}}}, fakeT0.Add(time.Hour))
	return recovery.FailoverRecovery{ReportID: id, Trigger: "manual", StartedAt: fakeT0, FinishedAt: &end, ResolutionSeconds: 10, Groups: []recovery.GroupRecovery{g}, NotClaimed: recovery.NotClaimed}, nil
}

func (f *fakeRecovery) Episodes(context.Context, int32, bool, int, string) (recovery.EpisodePage, error) {
	end := fakeT0.Add(time.Minute)
	return recovery.EpisodePage{Items: []recovery.Episode{{ID: 1, ShardGroupID: 1, StartedAt: fakeT0, EndedAt: &end, Requested: 1, LastSeenAt: end, DegradedSeconds: 60}}, ResolutionSeconds: 10}, nil
}

func (f *fakeRecovery) Record(_ context.Context, actor string, req recovery.ObservationRequest) (recovery.Observation, error) {
	if err := req.Validate(fakeT0.Add(time.Minute)); err != nil {
		return recovery.Observation{}, err
	}
	f.recorded, f.actor = append(f.recorded, req), actor
	return recovery.Observation{ID: 5, SubjectType: req.SubjectType, SubjectID: req.SubjectID, Kind: req.Kind, Name: req.Name, Result: req.Result, ObservedAt: req.ObservedAt,
		Detail: req.Detail, RecordedBy: actor, RecordedAt: fakeT0, Source: "external"}, nil
}

func (f *fakeRecovery) drill() recovery.RestoreDrill {
	status, unknown := recovery.DrillStatus(recovery.DrillFacts{State: "completed"})
	return recovery.RestoreDrill{RestoreID: 3, Kind: "database", State: "completed", Status: status, RequestedRecoveryPoint: map[string]any{"type": "latest"}, RestoredTo: "kingres-rp-1",
		Backup: &recovery.BackupVerification{Label: "b1", State: "notVerified"}, Checks: []recovery.Check{}, Unknown: unknown, NotClaimed: recovery.NotClaimed[:2]}
}

func (f *fakeRecovery) Drill(_ context.Context, id int64) (recovery.RestoreDrill, error) {
	return f.drill(), nil
}

func (f *fakeRecovery) Drills(context.Context, int, string) (recovery.RestoreDrillPage, error) {
	return recovery.RestoreDrillPage{Items: []recovery.RestoreDrill{f.drill()}}, nil
}

func TestRecoveryReportsMatchTheContractAndTheRoles(t *testing.T) {
	fake := &fakeRecovery{}
	e := newEnv(t, func(d *Deps) { d.Recovery = fake })
	e.initialize()
	chk := newSchemaChecker(t)
	admin, ops, ro := e.token(auth.RoleAdmin), e.token(auth.RoleOps), e.token(auth.RoleReadonly)
	_ = admin

	for _, c := range []struct{ op, path string }{
		{"getFailoverRecoveryReport", "/api/v1/failover/reports/7/recovery"},
		{"listRedundancyEpisodes", "/api/v1/replication/redundancy-episodes?group=1&open=false"},
		{"getRestoreDrill", "/api/v1/backup/restores/3/drill"},
		{"listRestoreDrills", "/api/v1/backup/restore-drills"},
	} {
		w := e.do(req{method: "GET", path: c.path, bearer: ro})
		if w.Code != 200 {
			t.Fatalf("%s: %d %s", c.op, w.Code, w.Body.String())
		}
		if err := chk.validateResponse(c.op, "200", w.Body.Bytes()); err != nil {
			t.Errorf("%s does not match the contract: %v\n%s", c.op, err, w.Body.String())
		}
		if !forwardsToLeader(operationOf(t, c.op)) {
			t.Errorf("%s is not read by the leader", c.op)
		}
		if w := e.do(req{method: "GET", path: c.path}); w.Code != 401 {
			t.Errorf("%s without a sign-in: %d", c.op, w.Code)
		}
	}
	if w := e.do(req{method: "GET", path: "/api/v1/failover/reports/404/recovery", bearer: ro}); w.Code != 404 {
		t.Errorf("an unknown report: %d", w.Code)
	}
	if w := e.do(req{method: "GET", path: "/api/v1/replication/redundancy-episodes?group=-1", bearer: ro}); w.Code != 400 {
		t.Errorf("a negative group: %d", w.Code)
	}

	body := map[string]any{"subjectType": "failoverReport", "subjectId": "7", "shardGroupId": 1, "kind": "clientRead", "result": "pass", "observedAt": fakeT0.Format(time.RFC3339), "detail": "first read"}
	if w := e.do(req{method: "POST", path: "/api/v1/recovery/observations", bearer: ro, body: body}); w.Code != 403 {
		t.Errorf("an observation with the role readonly: %d", w.Code)
	}
	if len(fake.recorded) != 0 {
		t.Fatal("a refused role recorded an observation")
	}
	w := e.do(req{method: "POST", path: "/api/v1/recovery/observations", bearer: ops, body: body})
	if w.Code != 201 {
		t.Fatalf("recordRecoveryObservation: %d %s", w.Code, w.Body.String())
	}
	if err := chk.validateResponse("recordRecoveryObservation", "201", w.Body.Bytes()); err != nil {
		t.Errorf("does not match the contract: %v\n%s", err, w.Body.String())
	}
	if len(fake.recorded) != 1 || fake.actor == "" {
		t.Errorf("recorded %v by %q", fake.recorded, fake.actor)
	}
	for name, b := range map[string]map[string]any{
		"unknown field":        {"subjectType": "restore", "subjectId": "1", "kind": "clientRead", "observedAt": fakeT0.Format(time.RFC3339), "nonsense": 1},
		"bad kind":             {"subjectType": "restore", "subjectId": "1", "kind": "nope", "observedAt": fakeT0.Format(time.RFC3339)},
		"future":               {"subjectType": "restore", "subjectId": "1", "kind": "clientRead", "observedAt": fakeT0.Add(time.Hour).Format(time.RFC3339)},
		"check without result": {"subjectType": "restore", "subjectId": "1", "kind": "dataCheck", "observedAt": fakeT0.Format(time.RFC3339)},
	} {
		if w := e.do(req{method: "POST", path: "/api/v1/recovery/observations", bearer: ops, body: b}); w.Code != 400 {
			t.Errorf("%s: %d %s", name, w.Code, w.Body.String())
		}
	}
	// well formed but meaningless: 422
	for name, b := range map[string]map[string]any{
		"subject id with a leading zero":  {"subjectType": "restore", "subjectId": "05", "kind": "clientRead", "result": "pass", "observedAt": fakeT0.Format(time.RFC3339)},
		"a read without a result":         {"subjectType": "restore", "subjectId": "5", "kind": "clientRead", "observedAt": fakeT0.Format(time.RFC3339)},
		"a failover read without a group": {"subjectType": "failoverReport", "subjectId": "5", "kind": "clientRead", "result": "pass", "observedAt": fakeT0.Format(time.RFC3339)},
	} {
		if w := e.do(req{method: "POST", path: "/api/v1/recovery/observations", bearer: ops, body: b}); w.Code != 422 {
			t.Errorf("%s: %d %s", name, w.Code, w.Body.String())
		}
	}
	if len(fake.recorded) != 1 {
		t.Errorf("a refused observation was recorded: %d", len(fake.recorded))
	}
}
