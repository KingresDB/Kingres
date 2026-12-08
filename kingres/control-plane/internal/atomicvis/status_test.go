// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package atomicvis

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func (r *rig) status(db string) map[string]any {
	r.t.Helper()
	st, err := r.svc.Status(context.Background(), db)
	if err != nil {
		r.t.Fatal(err)
	}
	b, err := json.Marshal(st)
	if err != nil {
		r.t.Fatal(err)
	}
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	return m
}

// The status of a database that was never touched: off, nothing blocking, the next stage is record and is allowed.
func TestStatusOfAnUntouchedDatabase(t *testing.T) {
	r := newRig(t)
	m := r.status(testDB)
	if m["mode"] != "off" || m["scope"] != "autocommit" || m["supported"] != true || m["clusterReady"] != false || m["blocking"] != nil || m["partial"] != false || m["taskId"] != nil {
		t.Fatalf("%v", m)
	}
	sw := m["switch"].(map[string]any)
	if sw["nextMode"] != "record" || sw["allowed"] != true || len(sw["reasons"].([]any)) != 0 {
		t.Fatalf("%v", sw)
	}
	if len(m["nodes"].([]any)) != 6 {
		t.Fatalf("nodes: %v", m["nodes"])
	}
	k := m["kill"].(map[string]any)
	if k["active"] != false || len(k["pendingServerIds"].([]any)) != 0 || k["since"] != nil {
		t.Fatalf("%v", k)
	}
	s := m["settings"].(map[string]any)
	if s["dtxWindowMs"].(float64) != 1000 || s["wtMs"].(float64) != 3000 || s["settingsValid"] != true || s["dtxWindowAction"] != "count" {
		t.Fatalf("%v", s)
	}
}

// The status names the blocking group, shows the readiness per node and what the next stage needs, with the metrics summed over the nodes.
func TestStatusBlockingAndSwitch(t *testing.T) {
	r := newRig(t)
	r.steady(testDB, ModeObserve, time.Hour)
	r.fake.With(5, func(n *FakeNode) {
		n.db(testDB).GroupReady, n.db(testDB).Note = false, "restore"
		n.Rows[testDB] = []MetricRow{row(MetricShadowViolations, 4), row("av_unknown", 1)}
	})
	r.fake.With(3, func(n *FakeNode) { n.Rows[testDB] = []MetricRow{row(MetricShadowViolations, 6)} })
	m := r.status(testDB)
	b := m["blocking"].(map[string]any)
	if b["shardGroupId"].(float64) != 2 || b["nodeId"].(float64) != 5 || b["serverId"] != "h3" || b["reason"] != "notReady" || !strings.Contains(b["message"].(string), "restore") {
		t.Fatalf("blocking: %v", b)
	}
	sw := m["switch"].(map[string]any)
	if sw["nextMode"] != "enforce" || sw["allowed"] != false || len(sw["reasons"].([]any)) == 0 {
		t.Fatalf("switch: %v", sw)
	}
	mets := m["metrics"].([]any)
	if len(mets) != 1 || mets[0].(map[string]any)["value"].(float64) != 10 || mets[0].(map[string]any)["name"] != MetricShadowViolations {
		t.Fatalf("metrics: %v", mets)
	}
	var node5 map[string]any
	for _, n := range m["nodes"].([]any) {
		if n.(map[string]any)["nodeId"].(float64) == 5 {
			node5 = n.(map[string]any)
		}
	}
	if node5["groupReady"] != false || node5["role"] != "primary" || node5["settingsMatch"] != true || node5["dtxWindowAction"] != "count" || node5["detail"] != "restore" {
		t.Fatalf("node 5: %v", node5)
	}
}

// A node that does not answer is listed with the reason and makes the answer partial; an old extension makes the cluster unsupported.
func TestStatusPartialAndUnsupported(t *testing.T) {
	r := newRig(t)
	r.steady(testDB, ModeRecord, time.Hour)
	r.fake.With(6, func(n *FakeNode) { n.Reachable = false })
	r.fake.With(3, func(n *FakeNode) { n.Missing = []string{"function kingres.av_set_kill(boolean)"} })
	m := r.status(testDB)
	if m["partial"] != true || m["supported"] != false {
		t.Fatalf("%v", m)
	}
	for _, n := range m["nodes"].([]any) {
		nm := n.(map[string]any)
		if nm["nodeId"].(float64) == 6 && (nm["reachable"] != false || nm["detail"] == nil || nm["mode"] != nil) {
			t.Fatalf("%v", nm)
		}
	}
	if m["blocking"].(map[string]any)["reason"] != "unsupported" {
		t.Fatalf("%v", m["blocking"])
	}
}

// A running task is shown; a gap shows its reason; enforce has no next stage.
func TestStatusTaskGapAndTop(t *testing.T) {
	r := newRig(t)
	r.steady(testDB, ModeEnforce, time.Hour)
	if m := r.status(testDB); m["switch"].(map[string]any)["nextMode"] != nil || m["switch"].(map[string]any)["allowed"] != false {
		t.Fatalf("%v", m["switch"])
	}
	st := r.state(testDB)
	st.ClusterReady, st.GapReason = false, "group 1 was promoted"
	_ = r.store.Put(context.Background(), st)
	r.mu.Lock()
	r.running[testDB] = 42
	r.mu.Unlock()
	m := r.status(testDB)
	if m["gapReason"] != "group 1 was promoted" || m["clusterReady"] != false || m["taskId"].(float64) != 42 {
		t.Fatalf("%v", m)
	}
	if b := m["blocking"].(map[string]any); b["reason"] != "clusterNotReady" && b["reason"] != "settingsDiffer" && b["reason"] != "notReady" {
		t.Fatalf("%v", b)
	}
}
