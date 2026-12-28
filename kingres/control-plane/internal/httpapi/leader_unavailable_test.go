// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/auth"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/failover"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/internalapi"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// leader_unavailable names the servers that can be opened instead: the leader first, never this server.
func TestLeaderUnavailableNamesOtherServers(t *testing.T) {
	e := newEnv(t, func(d *Deps) { d.LeaderTrusted = func() bool { return false } })
	e.initialize()
	self := "a"
	e.mem.LocalServer = &self
	e.mem.ServerList = []api.Server{{ID: "a"}, {ID: "b"}, {ID: "c"}}
	e.mem.Leader = "c"
	tok := e.token(auth.RoleAdmin)
	m := wantProblem(t, e.do(req{method: "GET", path: "/api/v1/cluster", bearer: tok}), 503, "leader_unavailable")
	var got []string
	for _, v := range m["serverIds"].([]any) {
		got = append(got, v.(string))
	}
	if !reflect.DeepEqual(got, []string{"c", "b"}) {
		t.Errorf("serverIds = %v", got)
	}
}

// fakeMapFailover answers the operations of the map-group failover on this server.
type fakeMapFailover struct {
	status    failover.Status
	abandoned int
}

func (f *fakeMapFailover) Handles(context.Context, string) bool { return true }
func (f *fakeMapFailover) Start(_ context.Context, _ string, _ internalapi.ForwardIdentity, server string, _ failover.Request) (task.Task, error) {
	return task.Task{ID: 0, SubjectID: server}, nil
}
func (f *fakeMapFailover) Active() bool                    { return true }
func (f *fakeMapFailover) TaskZero() (task.Task, bool)     { return task.Task{}, false }
func (f *fakeMapFailover) Status() (failover.Status, bool) { return f.status, true }
func (f *fakeMapFailover) RemoteStatus(context.Context) (failover.Status, bool) {
	return failover.Status{}, false
}
func (f *fakeMapFailover) Abandon(context.Context, string, internalapi.ForwardIdentity, string, string) (failover.MapAbandonResult, error) {
	f.abandoned++
	return failover.MapAbandonResult{Abandoned: true}, nil
}

// Issue 83: while the manager leader is gone for longer than the bound, a failover of the map group that waits for a decision can still be seen,
// answered and given up through the surviving servers; every other session-authorized call stays 503 leader_unavailable.
func TestMapGroupFailoverCallsAreAnsweredWithoutTheLeader(t *testing.T) {
	reason := "The failover of the map group could lose data"
	mf := &fakeMapFailover{status: failover.Status{State: "paused", PausedReason: &reason, NeedsDecision: []failover.Blocker{{Code: "failoverNeedsDecision", Message: reason}}, Groups: []failover.GroupProgress{}}}
	fw := &direct{leader: "dead-leader"}
	e := newEnv(t, func(d *Deps) {
		d.LeaderTrusted = func() bool { return false }
		d.Forwarder = fw
		d.MapFailover = mf
	})
	e.initialize()
	tok := e.token(auth.RoleAdmin)
	wantProblem(t, e.do(req{method: "GET", path: "/api/v1/cluster", bearer: tok}), 503, "leader_unavailable")
	w := e.do(req{method: "GET", path: "/api/v1/failover", bearer: tok})
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "failoverNeedsDecision") {
		t.Fatalf("failover status without the leader: %d %s", w.Code, w.Body.String())
	}
	w = e.do(req{method: "POST", path: "/api/v1/servers/dead-leader/failover", bearer: tok, body: map[string]any{"mode": "hard", "allowDataLoss": true}})
	if w.Code != http.StatusAccepted {
		t.Fatalf("the decision without the leader: %d %s", w.Code, w.Body.String())
	}
	w = e.do(req{method: "POST", path: "/api/v1/failover/map/abandon", bearer: tok, body: map[string]any{"reason": "test"}})
	if w.Code != http.StatusOK || mf.abandoned != 1 {
		t.Fatalf("abandon without the leader: %d %s (abandoned %d)", w.Code, w.Body.String(), mf.abandoned)
	}
	// Only the task 0 is exempt: another task is read from the leader, so it stays 503.
	wantProblem(t, e.do(req{method: "GET", path: "/api/v1/tasks/5", bearer: tok}), 503, "leader_unavailable")
	if w := e.do(req{method: "GET", path: "/api/v1/tasks/0", bearer: tok}); w.Code == http.StatusServiceUnavailable && strings.Contains(w.Body.String(), "leader_unavailable") {
		t.Errorf("task 0 was refused for the lost leader: %d %s", w.Code, w.Body.String())
	}
	// The role is still needed: a read-only session is refused by role, not let through.
	if w := e.do(req{method: "POST", path: "/api/v1/servers/dead-leader/failover", bearer: e.token(auth.RoleReadonly), body: map[string]any{"mode": "hard"}}); w.Code != http.StatusForbidden {
		t.Errorf("a read-only session asked for a failover: %d", w.Code)
	}
}

// The contract of startRebalance says 503 map_group_unavailable while the map group fails over: it is what is
// answered, with or without the leader, and not leader_unavailable or service_unavailable.
func TestRebalanceIsMapGroupUnavailableDuringItsFailover(t *testing.T) {
	for _, trusted := range []bool{false, true} {
		e := newEnv(t, func(d *Deps) {
			d.LeaderTrusted = func() bool { return trusted }
			d.Forwarder = &direct{leader: "dead-leader"}
			d.MapFailover = &fakeMapFailover{}
		})
		e.initialize()
		tok := e.token(auth.RoleAdmin)
		wantProblem(t, e.do(req{method: "POST", path: "/api/v1/rebalance", bearer: tok, body: map[string]any{}}), 503, "map_group_unavailable")
	}
}

// The role is checked before the answer map_group_unavailable: a user who may not start a rebalance is told 403 and
// not that the map group fails over (and so learns nothing about it), with the leader trusted or not.
func TestRebalanceRoleIsCheckedBeforeMapGroupUnavailable(t *testing.T) {
	for _, trusted := range []bool{false, true} {
		e := newEnv(t, func(d *Deps) {
			d.LeaderTrusted = func() bool { return trusted }
			d.Forwarder = &direct{leader: "dead-leader"}
			d.MapFailover = &fakeMapFailover{}
		})
		e.initialize()
		for _, role := range []string{auth.RoleStats, auth.RoleReadonly} {
			if w := e.do(req{method: "POST", path: "/api/v1/rebalance", bearer: e.token(role), body: map[string]any{}}); w.Code != http.StatusForbidden {
				t.Errorf("trusted=%v, %s: %d, want 403", trusted, role, w.Code)
			}
		}
		wantProblem(t, e.do(req{method: "POST", path: "/api/v1/rebalance", bearer: e.token(auth.RoleAdmin), body: map[string]any{}}), 503, "map_group_unavailable")
	}
}

// Issue 111: a failover call that cannot be authorized because the server does not hear the leader and its own PostgreSQL does not run says so (the same
// 503 service_unavailable); with a running instance, or with the leader heard, the text stays the generic one, and no authentication changed.
func TestLeaderLostWithAStoppedInstanceSaysWhatHappened(t *testing.T) {
	trusted := true
	ie := newInstanceEnv(t, func(d *Deps) {
		d.LeaderTrusted = func() bool { return trusted }
		d.Forwarder = &direct{leader: "dead-leader"}
		d.MapFailover = &fakeMapFailover{}
	})
	tok := ie.token(auth.RoleAdmin)
	if w := ie.do(req{method: "GET", path: "/api/v1/cluster", bearer: tok}); w.Code != 200 {
		t.Fatal(w.Code)
	}
	body := map[string]any{"mode": "hard", "allowDataLoss": true}
	post := func() map[string]any {
		return wantProblem(t, ie.do(req{method: "POST", path: "/api/v1/servers/dead-leader/failover", bearer: tok, body: body}), 503, "service_unavailable")
	}
	trusted = false
	ie.clock.Advance(10 * time.Second)
	ie.fa.mu.Lock()
	ie.fa.err = auth.ErrUnavailable
	ie.fa.mu.Unlock()
	// The instance runs but cannot be asked: the generic text.
	if d, _ := post()["detail"].(string); d != "The role of this session cannot be checked right now." {
		t.Errorf("running instance: %q", d)
	}
	// The instance was stopped by the watchdog (not by an operator): the explanation.
	ie.fi.mu.Lock()
	ie.fi.running = false
	ie.fi.mu.Unlock()
	if d, _ := post()["detail"].(string); d != LeaderLostInstanceStoppedDetail || !strings.Contains(d, "start the lost server again") {
		t.Errorf("stopped instance: %q", d)
	}
	// Every other call keeps its text, and no call is authorized from a stale role.
	if w := ie.do(req{method: "GET", path: "/api/v1/cluster", bearer: tok}); w.Code != http.StatusServiceUnavailable || strings.Contains(w.Body.String(), "lease watchdog") {
		t.Errorf("another call: %d %s", w.Code, w.Body.String())
	}
}

type pausedElsewhere struct{ fakeMapFailover }

func (f *pausedElsewhere) Status() (failover.Status, bool) { return failover.Status{}, false }
func (f *pausedElsewhere) RemoteStatus(context.Context) (failover.Status, bool) {
	return f.status, true
}

// Issue 120: the leader may not be able to read the failover state because the map group waits for a decision on another server: that state is answered, not
// the error, so that the console can offer to give the move up.
func TestFailoverStatusAnswersAPauseOfAnotherServerWhenTheStateCannotBeRead(t *testing.T) {
	mf := &pausedElsewhere{fakeMapFailover{status: failover.Status{State: "paused"}}}
	s := &Server{deps: Deps{Failover: &fakeFailover{statusErr: errors.New("the database is down")}, MapFailover: mf}, log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	w := httptest.NewRecorder()
	if err := s.getFailoverStatus(nil, w, httptest.NewRequest(http.MethodGet, "/api/v1/failover", nil)); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(w.Body.String(), `"paused"`) {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
}
