// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/auth"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/gather"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/internalapi"
)

// counts gives a server the open alerts it "holds" (the alert store is behind monitor.CountOpen, which needs PostgreSQL; its set is tested in
// package monitor and by the cluster test).
func (s *gsrv) counts(c, w, i int) {
	s.env.srv.deps.OpenAlertCounter = func(context.Context) (api.OpenAlerts, error) {
		return api.OpenAlerts{Critical: c, Warning: w, Info: i}, nil
	}
}

func openAlertsOf(t *testing.T, body map[string]any) map[string]any {
	t.Helper()
	m, ok := body["openAlerts"].(map[string]any)
	if !ok {
		t.Fatalf("no openAlerts in %v", body)
	}
	return m
}

func wantCounts(t *testing.T, m map[string]any, c, w, i float64) {
	t.Helper()
	if m["critical"] != c || m["warning"] != w || m["info"] != i {
		t.Errorf("counts %v, want %v/%v/%v", m, c, w, i)
	}
}

func TestClusterOverviewCountsOpenAlertsOfEveryServer(t *testing.T) {
	c := newGCluster(t, []map[int]string{{}, {}, {}}, time.Second)
	c.servers[0].counts(1, 0, 0)
	c.servers[1].counts(2, 3, 0)
	c.servers[2].counts(0, 1, 4)
	for _, s := range c.servers {
		st, body := s.get("/api/v1/cluster", auth.RoleReadonly)
		if st != 200 {
			t.Fatalf("%s: %d %v", s.id, st, body)
		}
		m := openAlertsOf(t, body)
		wantCounts(t, m, 3, 4, 4)
		if m["partial"] != nil || m["missingServers"] != nil {
			t.Errorf("%s: complete counts carry partial: %v", s.id, m)
		}
	}
}

func TestClusterOverviewNamesTheServersWhoseCountIsMissing(t *testing.T) {
	for name, tc := range map[string]struct {
		set    func(s *gsrv)
		reason string
	}{
		"down":    {func(s *gsrv) { s.down = true }, gather.ReasonUnreachable},
		"refuses": {func(s *gsrv) { s.refuse = true }, gather.ReasonRefused},
		"slow":    {func(s *gsrv) { s.slow = true }, gather.ReasonTimeout},
	} {
		t.Run(name, func(t *testing.T) {
			c := newGCluster(t, []map[int]string{{}, {}, {}}, 300*time.Millisecond)
			c.servers[0].counts(1, 0, 0)
			c.servers[1].counts(0, 2, 0)
			c.servers[2].counts(5, 5, 5)
			tc.set(c.servers[2])
			begin := time.Now()
			st, body := c.servers[0].get("/api/v1/cluster", auth.RoleReadonly)
			if st != 200 {
				t.Fatalf("%d %v", st, body)
			}
			if d := time.Since(begin); d > 3*time.Second {
				t.Errorf("the overview waited %s for a peer", d)
			}
			m := openAlertsOf(t, body)
			wantCounts(t, m, 1, 2, 0) // the missing server is not counted as zero in disguise: it is named
			ms, _ := m["missingServers"].([]any)
			if m["partial"] != true || len(ms) != 1 || ms[0].(map[string]any)["serverId"] != "s3" || ms[0].(map[string]any)["reason"] != tc.reason {
				t.Errorf("partial %v missing %v", m["partial"], m["missingServers"])
			}
		})
	}
}

// oldPeer answers as a 0.3.x server does to the gathered call it does not know (an error, or an answer without the counts).
type oldPeer struct {
	fakeGatherer
	old    string
	answer internalapi.ForwardResponse
}

func (o oldPeer) Ask(ctx context.Context, server string, req internalapi.ForwardRequest, max int64) (internalapi.ForwardResponse, error) {
	if server == o.old {
		return o.answer, nil
	}
	return o.fakeGatherer.Ask(ctx, server, req, max)
}

func TestClusterOverviewTreatsAPeerThatCannotCountAsMissingNotZero(t *testing.T) {
	for name, answer := range map[string]internalapi.ForwardResponse{
		"refused":          {Status: http.StatusBadRequest, Body: []byte(`{"code":"validation_failed"}`)},
		"no counts":        {Status: http.StatusOK, Body: []byte(`{"clusterId":null,"serverCount":3}`)},
		"another answer":   {Status: http.StatusOK, Body: []byte(`{"items":[]}`)},
		"negative":         {Status: http.StatusOK, Body: []byte(`{"openAlerts":{"critical":-1,"warning":0,"info":0}}`)},
		"not json at all":  {Status: http.StatusOK, Body: []byte(`<html>`)},
		"explicit null":    {Status: http.StatusOK, Body: []byte(`{"openAlerts":null}`)},
		"summary integer":  {Status: http.StatusOK, Body: []byte(`{"openAlerts":0}`)},
		"overflow":         {Status: http.StatusOK, Body: []byte(`{"openAlerts":{"critical":0,"warning":0,"info":9223372036854775807}}`)},
		"summary integer2": {Status: http.StatusOK, Body: []byte(`{"openAlerts":3}`)},
	} {
		t.Run(name, func(t *testing.T) {
			c := newGCluster(t, []map[int]string{{}, {}}, time.Second)
			c.servers[0].counts(0, 0, 2)
			c.servers[0].env.srv.deps.Gatherer = oldPeer{fakeGatherer{c, c.servers[0]}, "s2", answer}
			st, body := c.servers[0].get("/api/v1/cluster", auth.RoleReadonly)
			if st != 200 {
				t.Fatalf("%d %v", st, body)
			}
			m := openAlertsOf(t, body)
			wantCounts(t, m, 0, 0, 2)
			if m["partial"] != true || len(m["missingServers"].([]any)) != 1 {
				t.Errorf("not partial: %v", m)
			}
		})
	}
}

// A server that cannot count its own alerts (its system database is away) still answers, and names itself.
func TestClusterOverviewNamesThisServerWhenItCannotCount(t *testing.T) {
	c := newGCluster(t, []map[int]string{{}, {}}, time.Second)
	c.servers[0].env.srv.deps.OpenAlertCounter = func(context.Context) (api.OpenAlerts, error) { return api.OpenAlerts{}, errors.New("no connection") }
	c.servers[1].counts(2, 0, 0)
	st, body := c.servers[0].get("/api/v1/cluster", auth.RoleReadonly)
	if st != 200 {
		t.Fatalf("%d %v", st, body)
	}
	m := openAlertsOf(t, body)
	wantCounts(t, m, 2, 0, 0)
	ms, _ := m["missingServers"].([]any)
	if m["partial"] != true || len(ms) != 1 || ms[0].(map[string]any)["serverId"] != "s1" {
		t.Errorf("%v", m)
	}
}

// Without a managed instance (no alert store) the count is zero and complete, as the overview answered before.
func TestClusterOverviewWithoutAlertStoreCountsZero(t *testing.T) {
	c := newGCluster(t, []map[int]string{{}}, time.Second)
	st, body := c.servers[0].get("/api/v1/cluster", auth.RoleReadonly)
	if st != 200 {
		t.Fatalf("%d", st)
	}
	m := openAlertsOf(t, body)
	wantCounts(t, m, 0, 0, 0)
	if m["partial"] != nil {
		t.Errorf("%v", m)
	}
}

func TestClusterSummaryAddsUpTheCountsForAStatisticsAccount(t *testing.T) {
	c := newGCluster(t, []map[int]string{{}, {}, {}}, 300*time.Millisecond)
	c.servers[0].counts(1, 1, 0)
	c.servers[1].counts(0, 0, 3)
	c.servers[2].counts(1, 0, 0)
	st, body := c.servers[0].get("/api/v1/cluster/summary", auth.RoleStats)
	if st != 200 || body["openAlerts"] != float64(6) || body["openAlertsPartial"] != nil {
		t.Fatalf("%d %v", st, body)
	}
	c.servers[1].down = true
	st, body = c.servers[0].get("/api/v1/cluster/summary", auth.RoleStats)
	if st != 200 || body["openAlerts"] != float64(3) || body["openAlertsPartial"] != true {
		t.Fatalf("%d %v", st, body)
	}
}

// The gathered form of the summary (what a server answers to another) holds the counts only.
func TestGatheredSummaryAnswersTheCountsOnly(t *testing.T) {
	c := newGCluster(t, []map[int]string{{}, {}}, time.Second)
	c.servers[1].counts(4, 5, 6)
	resp, err := c.servers[1].env.srv.ServeGathered(context.Background(), "s1", internalapi.ForwardRequest{
		OperationID: "getClusterSummary", Identity: internalapi.ForwardIdentity{Username: c.servers[1].env.testUser([]string{auth.RoleStats}), ClusterRoles: []string{auth.RoleStats}}})
	if err != nil || resp.Status != 200 || string(resp.Body) != `{"openAlerts":{"critical":4,"warning":5,"info":6}}`+"\n" {
		t.Fatalf("%v %d %q", err, resp.Status, resp.Body)
	}
}

// A count that hit its bound is not presented as complete: this server is named and the answer is partial.
func TestClusterOverviewNamesThisServerWhenItsCountHitTheBound(t *testing.T) {
	c := newGCluster(t, []map[int]string{{}, {}}, time.Second)
	c.servers[0].env.srv.deps.OpenAlertCounter = func(context.Context) (api.OpenAlerts, error) {
		return api.OpenAlerts{Critical: 5, Partial: true}, nil
	}
	c.servers[1].counts(1, 0, 0)
	st, body := c.servers[0].get("/api/v1/cluster", auth.RoleReadonly)
	if st != 200 {
		t.Fatalf("%d %v", st, body)
	}
	m := openAlertsOf(t, body)
	ms, _ := m["missingServers"].([]any)
	if m["partial"] != true || len(ms) != 1 || ms[0].(map[string]any)["serverId"] != "s1" || ms[0].(map[string]any)["reason"] != "invalidAnswer" {
		t.Errorf("%v", m)
	}
}

// The local count runs while the peers are asked, so a slow count and a slow peer cost one bound, not two.
func TestClusterOverviewCountsLocallyWhileAskingPeers(t *testing.T) {
	c := newGCluster(t, []map[int]string{{}, {}}, 400*time.Millisecond)
	c.servers[0].env.srv.deps.OpenAlertCounter = func(ctx context.Context) (api.OpenAlerts, error) {
		<-ctx.Done()
		return api.OpenAlerts{}, ctx.Err()
	}
	c.servers[0].env.srv.deps.Gatherer = oldPeerSlow{fakeGatherer{c, c.servers[0]}}
	start := time.Now()
	st, _ := c.servers[0].get("/api/v1/cluster", auth.RoleReadonly)
	if st != 200 {
		t.Fatalf("%d", st)
	}
	if d := time.Since(start); d > 700*time.Millisecond {
		t.Errorf("took %v: the local count waited for the peers", d)
	}
}

// oldPeerSlow answers after the context is done, like a peer that hangs.
type oldPeerSlow struct{ fakeGatherer }

func (o oldPeerSlow) Ask(ctx context.Context, server string, req internalapi.ForwardRequest, max int64) (internalapi.ForwardResponse, error) {
	<-ctx.Done()
	return internalapi.ForwardResponse{}, ctx.Err()
}

// After an old leader came back as a standby of the map group it reads the rows that the new primary's server lists too:
// each is one alert and is counted once.
func TestClusterOverviewCountsAnAlertThatTwoServersHoldOnce(t *testing.T) {
	c := newGCluster(t, []map[int]string{{}, {}}, time.Second)
	raised := time.Date(2026, 12, 29, 6, 0, 0, 0, time.UTC)
	shared := api.Alert{ID: 1, Kind: "failoverBlocked", Severity: "critical", State: "open", RaisedAt: raised}
	own := api.Alert{ID: 2, Kind: "serverDown", Severity: "warning", State: "open", RaisedAt: raised}
	c.servers[0].env.srv.deps.OpenAlertLister = func(context.Context) ([]api.Alert, error) { return []api.Alert{shared}, nil }
	c.servers[1].env.srv.deps.OpenAlertLister = func(context.Context) ([]api.Alert, error) { return []api.Alert{shared, own}, nil }
	for _, s := range c.servers {
		st, body := s.get("/api/v1/cluster", auth.RoleReadonly)
		if st != 200 {
			t.Fatalf("%s: %d %v", s.id, st, body)
		}
		wantCounts(t, openAlertsOf(t, body), 1, 1, 0)
	}
}
