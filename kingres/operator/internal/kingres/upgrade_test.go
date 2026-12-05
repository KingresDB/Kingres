// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package kingres

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestTheUpgradeCallsMakeTheRequestsOfTheContract(t *testing.T) {
	c, s := newServer(t, map[string]answer{
		"GET /api/v1/upgrade": {200, `{"state":"mixed","targetVersion":"0.4.1","imageRun":true,"variant":"image","taskId":12,
			"awaiting":{"serverId":"kdb-1.kingres-hl.db.svc","since":"2026-12-05T10:00:00Z"},
			"servers":[{"serverId":"kdb-0.kingres-hl.db.svc","version":"0.4.0","fromImage":true,"orchestrator":"kubernetes"},{"serverId":"kdb-1.kingres-hl.db.svc","version":"0.4.0"}]}`, nil},
		"POST /api/v1/upgrade/preflight": {200, `{"version":"0.4.1","startable":false,"checks":[{"id":"P4","status":"blocked","reason":"newer"},{"id":"P1","status":"ok","reason":"fine"}],
			"groups":[{"groupId":0,"synchronousStandby":true},{"groupId":2,"synchronousStandby":false}],"visibilityDatabases":["sales"]}`, nil},
		"GET /api/v1/upgrade/releases":              {200, `{"items":[{"version":"0.4.1","stored":true,"verified":false},{"version":"0.4.2","stored":true,"verified":true}]}`, nil},
		"GET /api/v1/upgrade/settings":              {200, `{"checkEnabled":false,"checkIntervalSeconds":86400,"fetchEnabled":true}`, nil},
		"POST /api/v1/upgrade/releases/0.4.1/fetch": {202, `{"id":3}`, nil},
		"POST /api/v1/upgrade/runs":                 {202, `{"id":12}`, nil},
		"GET /api/v1/tasks/12":                      {200, `{"id":12,"state":"paused","detail":"server kdb-1 did not run the new image","error":null}`, nil},
		"GET /api/v1/tasks/13":                      {200, `{"id":13,"state":"failed","detail":"x","error":{"message":"the preflight blocks the upgrade"}}`, nil},
	})
	ctx := context.Background()
	st, err := c.UpgradeStatus(ctx, "kdb-0", "tok")
	if err != nil || st.State != "mixed" || !st.ImageRun || st.Variant != "image" || st.TaskID != 12 || st.Target != "0.4.1" {
		t.Fatalf("%+v %v", st, err)
	}
	if st.Awaiting == nil || st.Awaiting.Server != "kdb-1.kingres-hl.db.svc" || !st.Awaiting.Since.Equal(time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)) {
		t.Errorf("%+v", st.Awaiting)
	}
	if len(st.Servers) != 2 || !st.Servers[0].FromImage || st.Servers[1].FromImage || st.Servers[0].Orchestrator != "kubernetes" {
		t.Errorf("%+v", st.Servers)
	}
	pf, err := c.UpgradePreflight(ctx, "kdb-0", "tok", "0.4.1")
	if err != nil || pf.Startable || len(pf.GroupsWithoutStandby) != 1 || pf.GroupsWithoutStandby[0] != 2 || len(pf.VisibilityDatabases) != 1 {
		t.Fatalf("%+v %v", pf, err)
	}
	if b := pf.Blocked(); len(b) != 1 || b[0] != "P4: newer" {
		t.Errorf("%v", b)
	}
	rel, err := c.UpgradeRelease(ctx, "kdb-0", "tok", "0.4.1")
	if err != nil || !rel.Stored || rel.Verified || !rel.FetchEnabled {
		t.Errorf("%+v %v", rel, err)
	}
	if err := c.FetchUpgradeRelease(ctx, "kdb-0", "tok", "0.4.1"); err != nil {
		t.Error(err)
	}
	id, err := c.StartUpgrade(ctx, "kdb-0", "tok", startBody())
	if err != nil || id != 12 {
		t.Fatalf("%d %v", id, err)
	}
	state, msg, err := c.UpgradeAPI().Task(ctx, "kdb-0", "tok", 12)
	if err != nil || state != "paused" || msg != "server kdb-1 did not run the new image" {
		t.Errorf("%s %q %v", state, msg, err)
	}
	if state, msg, _ := c.UpgradeAPI().Task(ctx, "kdb-0", "tok", 13); state != "failed" || msg != "the preflight blocks the upgrade" {
		t.Errorf("%s %q", state, msg)
	}

	// what was sent: the preflight and the start name the operator as the driver, the start carries what the person confirmed, and every call has the bearer token
	var start, preflight *seen
	for i := range s.reqs {
		r := &s.reqs[i]
		if r.Bearer != "tok" {
			t.Errorf("%s %s without the token", r.Method, r.Path)
		}
		switch r.Path {
		case "/api/v1/upgrade/runs":
			start = r
		case "/api/v1/upgrade/preflight":
			preflight = r
		}
	}
	if preflight == nil || preflight.Body["driver"] != "operator" || preflight.Body["version"] != "0.4.1" {
		t.Errorf("%+v", preflight)
	}
	if start == nil {
		t.Fatal("no start")
	}
	for k, want := range map[string]any{"version": "0.4.1", "confirm": "0.4.1", "confirmBackup": true, "acceptVisibilityGap": true, "driver": "operator", "approvedBy": "kubectl-edit", "imageDigest": "sha256:" + string64()} {
		if start.Body[k] != want {
			t.Errorf("start.%s = %v, want %v", k, start.Body[k], want)
		}
	}
	if g, _ := start.Body["acceptOutageGroups"].([]any); len(g) != 1 || g[0] != float64(2) {
		t.Errorf("acceptOutageGroups %v", start.Body["acceptOutageGroups"])
	}
}

// The operations of the tag that the operator must not call are refused before a request is made.
func TestTheOperatorCannotPauseResumeOrCancelTheRun(t *testing.T) {
	c, s := newServer(t, nil)
	for _, op := range []string{"pauseUpgrade", "resumeUpgrade", "cancelUpgrade", "declareUpgradeConsistent", "restoreUpgradePrimaries", "addUpgradeKey", "retireUpgradeKey", "updateUpgradeSettings", "checkUpgrade"} {
		if IsAllowed(op) {
			t.Errorf("%s is on the closed table", op)
		}
		if _, err := c.do(context.Background(), op, "POST", "kdb-0", "/upgrade/x", reqOpts{bearer: "tok"}, nil, nil); !errors.Is(err, ErrNotAllowed) {
			t.Errorf("%s: %v", op, err)
		}
	}
	if len(s.reqs) != 0 {
		t.Errorf("%d requests were made", len(s.reqs))
	}
	for _, op := range []string{"getUpgradeStatus", "getUpgradePreflight", "listUpgradeReleases", "getUpgradeSettings", "fetchUpgradeRelease", "startUpgrade"} {
		if !IsAllowed(op) {
			t.Errorf("%s is not on the closed table", op)
		}
	}
}

func string64() string {
	s := ""
	for i := 0; i < 64; i++ {
		s += "e"
	}
	return s
}
