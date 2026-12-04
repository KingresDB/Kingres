// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package upgradebackend

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clusterupgrade"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// A setting that a later release adds to the list of the manifest is recorded beside the ones that a run recorded before, and a name that has a record keeps its value.
func TestASettingThatALaterReleaseAddsIsRecordedBesideTheOthers(t *testing.T) {
	g := newCrig(t)
	ctx := g.ctx()
	// an earlier run recorded one of the two names of this release; the cluster shows it off (the run switched it) and the other one as it was
	_, _ = g.repo.RecordRouting(ctx, map[string]string{"kingres_shard.enable_routing": "on"})
	g.o.settings["kingres_shard.enable_routing"] = "off"
	if err := g.c.SwitchRoutingOff(ctx, g.in); err != nil {
		t.Fatal(err)
	}
	rec, _ := g.repo.RoutingRecord(ctx)
	if rec["kingres_shard.enable_routing"] != "on" || rec["kingres_shard.enable_pushdown"] != "partial" || len(rec) != 2 {
		t.Errorf("the record is %v", rec)
	}
}

// A run that ends before its first install sets the routing settings back; one that ended with servers installed (the state is mixed) leaves them to the run that finishes it.
func TestAbandonRestoresTheRoutingSettingsOnlyBeforeTheFirstInstall(t *testing.T) {
	g := newCrig(t)
	ctx := g.ctx()
	if err := g.c.SwitchRoutingOff(ctx, g.in); err != nil {
		t.Fatal(err)
	}
	_ = g.repo.SetMixed(ctx, "0.3.0")
	if err := g.c.Abandon(ctx); err != nil {
		t.Fatal(err)
	}
	if g.o.settings["kingres_shard.enable_routing"] != "off" {
		t.Error("the settings were put back under a mixed cluster")
	}
	_ = g.repo.ClearState(ctx)
	if err := g.c.Abandon(ctx); err != nil {
		t.Fatal(err)
	}
	if g.o.settings["kingres_shard.enable_routing"] != "on" || g.o.settings["kingres_shard.enable_pushdown"] != "partial" {
		t.Errorf("%v", g.o.settings)
	}
	if rec, _ := g.repo.RoutingRecord(ctx); len(rec) != 0 {
		t.Errorf("%v", rec)
	}
}

// The whole run: the step that switches the settings off fails; the engine records the failure and the hook puts the settings back, so the cluster is as it was.
func TestAFailedRunBeforeTheFirstInstallLeavesTheSettingsAsTheyWere(t *testing.T) {
	g := newCrig(t)
	sp := &settingsPort{values: map[string]string{"kingres_shard.enable_routing": "on", "kingres_shard.enable_pushdown": "partial"}}
	g.ob.health = clusterupgrade.Health{Reachable: true, InstancesRunning: true, VersionIsTarget: true, StandbysInSync: true, LeasesHeld: true}
	// the first write (off) reaches the servers and then reports a failure; the write of the restore goes through
	clk := clusterupgrade.Clock{Now: time.Now, Sleep: func(context.Context, time.Duration) error { return nil }}
	def := clusterupgrade.Definition(clusterupgrade.Deps{Cluster: g.c, Clock: clk, Timing: clusterupgrade.DefaultTiming()})
	eng, err := task.NewEngine(task.NewMemStore(), []task.Definition{def}, task.Options{Holder: "A", Lease: 30 * time.Second, StoreTries: 1, Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	g.c.Op = OperatorImpl{Settings: &applyThenFail{settingsPort: sp}, Point: func(context.Context) error { return nil }, Start: func(context.Context, int64, clusterupgrade.Input) error { return nil }}
	tk, err := eng.Submit(ctx, clusterupgrade.Kind, task.Subject{Type: clusterupgrade.SubjectType, ID: clusterupgrade.SubjectID}, g.in, "admin")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eng.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	got, _ := eng.Get(ctx, tk.ID)
	if got.State != task.Failed {
		t.Fatalf("the run is %s", got.State)
	}
	if sp.values["kingres_shard.enable_routing"] != "on" || sp.values["kingres_shard.enable_pushdown"] != "partial" {
		t.Errorf("the settings after the failure: %v", sp.values)
	}
	if rec, _ := g.repo.RoutingRecord(ctx); len(rec) != 0 {
		t.Errorf("the record stays: %v", rec)
	}
}

// applyThenFail applies the first write and then reports an error (a push that reached some servers), and applies the others.
type applyThenFail struct {
	*settingsPort
	done bool
}

func (a *applyThenFail) Apply(ctx context.Context, v map[string]string) error {
	err := a.settingsPort.Apply(ctx, v)
	if !a.done {
		a.done = true
		return errors.New("a server did not confirm")
	}
	return err
}
