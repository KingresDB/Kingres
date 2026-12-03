// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package upgradebackend

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clusterupgrade"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// The whole run, with the real step list of the task engine over this backend and the fakes of the helpers, the instances and the operations: every step does what the design
// says, in the order of the design, and the state, the record of the routing settings and the store are what they must be at the end.
func TestAWholeRunOverTheRealBackend(t *testing.T) {
	g := newCrig(t)
	g.ob.health = clusterupgrade.Health{Reachable: true, InstancesRunning: true, VersionIsTarget: true, StandbysInSync: true, LeasesHeld: true}
	g.in.AcceptVisibilityGap = false
	clk := clusterupgrade.Clock{Now: time.Now, Sleep: func(context.Context, time.Duration) error { return nil }}
	def := clusterupgrade.Definition(clusterupgrade.Deps{Cluster: g.c, Clock: clk, Timing: clusterupgrade.DefaultTiming()})
	st := task.NewMemStore()
	eng, err := task.NewEngine(st, []task.Definition{def}, task.Options{Holder: "A", Lease: 30 * time.Second, StoreTries: 1, Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	tk, err := eng.Submit(ctx, clusterupgrade.Kind, task.Subject{Type: clusterupgrade.SubjectType, ID: clusterupgrade.SubjectID}, g.in, "admin")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eng.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	got, err := eng.Get(ctx, tk.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != task.Done {
		t.Fatalf("%s %+v", got.State, got.Error)
	}
	// every server was verified and then installed in the order of the input, each with the key of the run and its own set
	var installs []string
	for _, c := range g.r.calls {
		if strings.HasPrefix(c, "install ") {
			installs = append(installs, strings.Fields(c)[1])
		}
	}
	if strings.Join(installs, ",") != "10.0.0.1,10.0.0.3,10.0.0.2" {
		t.Errorf("installs %v", installs)
	}
	for _, id := range []string{"10.0.0.1", "10.0.0.3", "10.0.0.2"} {
		if g.r.count("verify "+id) != 1 {
			t.Errorf("%s was verified %d times", id, g.r.count("verify "+id))
		}
	}
	// the operations in the order of the design: the start, the restore point, the routing off, (installs), the migration, the extensions, the routing back
	want := "RecordStart " + itoa(tk.ID) + ",RestorePoint,ReadSettings,WriteSettings,Migrate,UpdateExtensions,WriteSettings,Displaced"
	if strings.Join(g.o.log, ",") != want {
		t.Errorf("the operations were\n%v\nwant\n%s", g.o.log, want)
	}
	if g.o.settings["kingres_shard.enable_routing"] != "on" || g.o.settings["kingres_shard.enable_pushdown"] != "partial" {
		t.Errorf("the routing settings are %v", g.o.settings)
	}
	if rec, _ := g.repo.RoutingRecord(ctx); len(rec) != 0 {
		t.Errorf("the record stays: %v", rec)
	}
	if s, _, _ := g.repo.State(ctx); s != "none" {
		t.Errorf("the state is %s", s)
	}
	if names, _ := g.store.List("0.3.0", 18); len(names) != 0 {
		t.Errorf("the store of the leader holds %v", names)
	}
	if !strings.HasPrefix(got.Mark, "committed:0.3.0") {
		t.Errorf("mark %q", got.Mark)
	}
}

func itoa(n int64) string {
	b := []byte{}
	if n == 0 {
		return "0"
	}
	for ; n > 0; n /= 10 {
		b = append([]byte{byte('0' + n%10)}, b...)
	}
	return string(b)
}
