// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package task_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// The in-process store follows the trigger of migration 0071: the same refusals, the same detail, on creation and on the resume of a paused task.
func TestMemStoreRefusesWhatTheUpgradeStateRefuses(t *testing.T) {
	m := task.NewMemStore()
	ctx := context.Background()
	n := 0
	create := func(kind, input string) (task.Task, error) {
		n++
		return m.Create(ctx, task.Task{Kind: kind, SubjectType: "x", SubjectID: kind + string(rune('a'+n)), Input: []byte(input), CreatedAt: time.Now(), CreatedBy: "u"})
	}
	if _, err := create("rebalance", `{}`); err != nil {
		t.Fatalf("state none: %v", err)
	}
	m.SetUpgradeState("mixed", "0.3.0")
	var x *task.ExcludedError
	for _, k := range []string{"rebalance", "bucket.split", "table.import", "database.create", "server.add", "config.restart", "preload.update", "extension.install", "ledger.upgrade"} {
		if _, err := create(k, `{}`); !errors.As(err, &x) || x.Other != "0.3.0" || x.Problem().Code != "cluster_upgrade_in_progress" {
			t.Errorf("%s: %v", k, err)
		}
	}
	for _, k := range []string{"server.failover", "replication.restorePreferredPrimaries", "server.remove", "server.leave", "config.apply", "ledger.verify", "upgrade.fetch"} {
		if _, err := create(k, `{}`); err != nil {
			t.Errorf("%s is on the allow-list: %v", k, err)
		}
	}
	if _, err := create("cluster.upgrade", `{"version":"0.4.0"}`); !errors.As(err, &x) {
		t.Errorf("a run for another target: %v", err)
	}
	if _, err := create("cluster.upgrade", `{"version":"0.3.0"}`); err != nil {
		t.Errorf("a run for the same target: %v", err)
	}
	// a paused task of a refused kind is not resumed in the state mixed
	m2 := task.NewMemStore()
	p, err := m2.Create(ctx, task.Task{State: task.Pending, Kind: "rebalance", SubjectType: "x", SubjectID: "1", CreatedAt: time.Now(), CreatedBy: "u"})
	if err != nil {
		t.Fatal(err)
	}
	l, err := m2.Claim(ctx, "A", time.Hour)
	if err != nil || l == nil || l.ID != p.ID {
		t.Fatalf("claim: %v %v", l, err)
	}
	if err := m2.Pause(ctx, p.ID, task.Lease{Holder: "A", Epoch: l.Epoch}, "x"); err != nil {
		t.Fatal(err)
	}
	m2.SetUpgradeState("mixed", "0.3.0")
	if err := m2.Resume(ctx, p.ID); !errors.As(err, &x) {
		t.Errorf("a paused rebalance resumed in the state mixed: %v", err)
	}
	m2.SetUpgradeState("none", "")
	if err := m2.Resume(ctx, p.ID); err != nil {
		t.Errorf("after the state is none: %v", err)
	}
}
