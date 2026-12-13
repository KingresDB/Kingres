// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcnames

import (
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdccutover"
)

func TestListsAreClosedAndUnique(t *testing.T) {
	check := func(name string, items []string, prefix string) {
		seen := map[string]bool{}
		for _, s := range items {
			if seen[s] {
				t.Errorf("%s: %s twice", name, s)
			}
			seen[s] = true
			if prefix != "" && !strings.HasPrefix(s, prefix) {
				t.Errorf("%s: %s lacks the prefix %s", name, s, prefix)
			}
			if strings.Contains(strings.ToLower(s), "kingress") {
				t.Errorf("%s: the product is spelled with one s", s)
			}
		}
	}
	var kinds []string
	for _, a := range AlertKinds {
		kinds = append(kinds, a.Kind)
	}
	check("alerts", kinds, "")
	check("audit", AuditActions, "")
	check("events", SystemEvents, "cdc.")
	check("metrics", Metrics, "kingres_cdc_")
	if len(AlertKinds) != 14 || len(Metrics) != 17 || len(SystemEvents) != 8 {
		t.Errorf("sizes: %d alerts, %d metrics, %d events", len(AlertKinds), len(Metrics), len(SystemEvents))
	}
	for _, need := range []string{"updateCdcMirrorSettings", "applyCdcTruncate", "planCdcCutover", "cutoverCdcMirror", "finishCdcMirror", "cancelCdcCutover", "resumeCdcMirrorAfterRestore"} {
		found := false
		for _, a := range AuditActions {
			found = found || a == need
		}
		if !found {
			t.Errorf("audit action %s missing", need)
		}
	}
}

func TestRoles(t *testing.T) {
	if RoleAccess(RoleAdmin) != Full || RoleAccess(RoleOps) != Read || RoleAccess(RoleReadOnly) != None || RoleAccess("other") != None {
		t.Error("roles: kingres_admin everything, kingres_ops read, kingres_readonly nothing")
	}
}

func TestExclusionMatrix(t *testing.T) {
	// a failover is never refused, in any state of a mirror (rule C14)
	for _, s := range cdccutover.AllStates {
		for _, op := range []string{"server.failover", "replication.restorePreferredPrimaries"} {
			if _, ok := Refuses(s, op, true, false); ok {
				t.Errorf("%s refused by a mirror in %s", op, s)
			}
		}
	}
	// row A: every active state refuses; an inactive one never does
	for _, s := range cdccutover.AllStates {
		for _, op := range opsRowA {
			r, ok := Refuses(s, op, false, false)
			if ok != s.Active() || (ok && r.Code != CodeA) {
				t.Errorf("%s in %s: %v %v", op, s, r, ok)
			}
		}
	}
	// whole-cluster restores: refused unless endMirrors
	if _, ok := Refuses(cdccutover.Streaming, "backup.restore.cluster", false, false); !ok {
		t.Error("restore.cluster must be refused")
	}
	if _, ok := Refuses(cdccutover.Streaming, "backup.restore.cluster", false, true); ok {
		t.Error("restore.cluster with endMirrors")
	}
	// row B needs a mirrored table
	if r, ok := Refuses(cdccutover.Streaming, "table.alter", true, false); !ok || r.Code != CodeB {
		t.Errorf("table.alter on a mirrored table: %v %v", r, ok)
	}
	if _, ok := Refuses(cdccutover.Streaming, "table.alter", false, false); ok {
		t.Error("table.alter on another table")
	}
	// row C only in cutover and finishing
	if r, ok := Refuses(cdccutover.Cutover, "bucket.move", true, false); !ok || r.Code != CodeC {
		t.Errorf("bucket.move in cutover: %v %v", r, ok)
	}
	if _, ok := Refuses(cdccutover.Streaming, "bucket.move", true, false); ok {
		t.Error("a bucket move is not excluded while streaming (it meets the applier as a writer)")
	}
	if _, ok := Refuses(cdccutover.Finished, "bucket.move", true, false); ok {
		t.Error("a finished mirror excludes nothing")
	}
	if len(Operations()) < 20 {
		t.Error("Operations")
	}
}
