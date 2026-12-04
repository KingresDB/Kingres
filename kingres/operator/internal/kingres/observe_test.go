// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package kingres

import (
	"context"
	"strings"
	"testing"
)

func TestObservation(t *testing.T) {
	c, s := newServer(t, map[string]answer{
		"GET /api/v1/servers": {200, `{"items":[
			{"id":"kdb-0.kingres-hl.db.svc","address":"kdb-0.kingres-hl.db.svc:8091","status":"live","version":"0.3.0","isManagerLeader":true},
			{"id":"kdb-1.kingres-hl.db.svc","address":"kdb-1.kingres-hl.db.svc:8091","status":"suspect","version":null,"isManagerLeader":false}]}`, nil},
		"GET /api/v1/alerts":                                        {200, `{"items":[{"severity":"critical"},{"severity":"warning"},{"severity":"warning"},{"severity":"info"}],"nextCursor":null}`, nil},
		"GET /api/v1/failover":                                      {200, `{"state":"running"}`, nil},
		"GET /api/v1/rebalance":                                     {200, `{"state":"idle"}`, nil},
		"GET /api/v1/settings/cluster":                              {200, `{"autoFailover":{"enabled":true,"timeoutSeconds":60}}`, nil},
		"GET /api/v1/certificate-authority/escrow":                  {200, `{"enabled":true,"complete":false,"recipients":[]}`, nil},
		"GET /api/v1/servers/kdb-2.kingres-hl.db.svc/drain-preview": {200, `{"canDrain":false,"blockers":[{"code":"group_degraded","detail":"a group has fewer standbys"}],"localData":[{"databaseName":"d"}]}`, nil},
		"POST /api/v1/servers/kdb-2.kingres-hl.db.svc/drain":        {202, `{"id":9}`, nil},
	})
	ctx := context.Background()
	srv, err := c.Servers(ctx, "x", "b")
	if err != nil || len(srv) != 2 || !srv[0].ManagerLeader || srv[0].Version != "0.3.0" || srv[1].Status != "suspect" || srv[1].Version != "" {
		t.Fatalf("%+v %v", srv, err)
	}
	crit, warn, err := c.OpenAlerts(ctx, "x", "b")
	if err != nil || crit != 1 || warn != 2 {
		t.Fatalf("%d %d %v", crit, warn, err)
	}
	a, err := c.Activity(ctx, "x", "b")
	if err != nil || a.Failover != "running" || a.Rebalance != "idle" {
		t.Fatalf("%+v %v", a, err)
	}
	if on, err := c.AutoFailover(ctx, "x", "b"); err != nil || !on {
		t.Fatalf("%v %v", on, err)
	}
	if e, err := c.CaEscrow(ctx, "x", "b"); err != nil || !e.Enabled || e.Complete {
		t.Fatalf("%+v %v", e, err)
	}
	p, err := c.PreviewDrain(ctx, "x", "b", "kdb-2.kingres-hl.db.svc")
	if err != nil || p.CanDrain || !p.LocalData || len(p.Blockers) != 1 || !strings.Contains(p.Blockers[0], "group_degraded") {
		t.Fatalf("%+v %v", p, err)
	}
	tid, err := c.Drain(ctx, "x", "b", "kdb-2.kingres-hl.db.svc")
	if err != nil || tid != 9 {
		t.Fatalf("%d %v", tid, err)
	}
	// The drain asks for removal and for nothing that a person must give.
	for _, r := range s.reqs {
		if r.Method == "POST" && strings.HasSuffix(r.Path, "/drain") {
			if len(r.Body) != 1 || r.Body["removeWhenDone"] != true {
				t.Errorf("drain body %v", r.Body)
			}
			for _, bad := range []string{"acknowledgeLocalData", "acceptFewerReplicas"} {
				if _, ok := r.Body[bad]; ok {
					t.Errorf("the operator sends %s", bad)
				}
			}
		}
	}
	for _, r := range s.reqs {
		if r.Path == "/api/v1/alerts" {
			continue
		}
		if r.Bearer != "b" {
			t.Errorf("%s without the bearer", r.Path)
		}
	}
}

func TestAlertsArePaged(t *testing.T) {
	calls := 0
	c, _ := newServer(t, nil)
	_ = calls
	// A server that answers two pages.
	c2, s2 := newServer(t, map[string]answer{
		"GET /api/v1/alerts": {200, `{"items":[{"severity":"critical"}],"nextCursor":"c2"}`, nil},
	})
	_ = c
	crit, _, err := c2.OpenAlerts(context.Background(), "x", "b")
	if err != nil {
		t.Fatal(err)
	}
	// The fake answers the same body for the second page, so the loop is bounded
	// by 10 pages and does not run forever.
	if len(s2.reqs) != 10 || crit != 10 {
		t.Errorf("%d requests, %d critical", len(s2.reqs), crit)
	}
	if !strings.Contains(s2.reqs[1].Path, "alerts") {
		t.Errorf("%s", s2.reqs[1].Path)
	}
}

// The fields the observation reads exist in the contract.
func TestObservationFieldsExistInTheContract(t *testing.T) {
	sp := loadSpec(t)
	has := func(schema string, fields ...string) {
		sch := sp.resolve(sp.get("components", "schemas", schema))
		props, _ := sch["properties"].(map[string]any)
		for _, f := range fields {
			if _, ok := props[f]; !ok {
				t.Errorf("%s has no field %q that the client reads", schema, f)
			}
		}
	}
	has("Server", "id", "address", "status", "version", "isManagerLeader")
	has("Alert", "severity")
	has("AlertPage", "items", "nextCursor")
	has("FailoverStatus", "state")
	has("RebalanceStatus", "state")
	has("ClusterSettings", "autoFailover")
	has("CaEscrowStatus", "enabled", "complete")
	has("DrainPreview", "canDrain", "blockers", "localData")
	has("DrainBlocker", "code", "detail")
	// The request of the drain.
	schema := sp.requestSchema("POST", "/servers/{serverId}/drain")
	props, _ := schema["properties"].(map[string]any)
	if _, ok := props["removeWhenDone"]; !ok {
		t.Errorf("the drain request has no removeWhenDone")
	}
	// The enums the controller compares with.
	srvStatus := sp.resolve(sp.get("components", "schemas", "ServerStatus"))
	var have []string
	for _, v := range srvStatus["enum"].([]any) {
		have = append(have, v.(string))
	}
	for _, want := range []string{"live", "suspect", "draining"} {
		found := false
		for _, h := range have {
			found = found || h == want
		}
		if !found {
			t.Errorf("ServerStatus has no %q: %v", want, have)
		}
	}
	for _, name := range []string{"FailoverStatus", "RebalanceStatus"} {
		state := sp.resolve(sp.resolve(sp.get("components", "schemas", name))["properties"].(map[string]any)["state"])
		got := ""
		for _, v := range state["enum"].([]any) {
			got += v.(string) + " "
		}
		if !strings.Contains(got, "idle") || !strings.Contains(got, "running") {
			t.Errorf("%s states: %s", name, got)
		}
	}
}
