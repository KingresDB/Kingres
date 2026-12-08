// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package upgradebackend

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clusterupgrade"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/helperclient"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/upgradesvc"
)

type crig struct {
	*fx
	r  *remote
	o  *operator
	ob *observer
	c  *Cluster
	in clusterupgrade.Input
}

type fakePlan struct {
	pf  upgradesvc.Preflight
	err error
}

func (p fakePlan) Preflight(context.Context, string, string) (upgradesvc.Preflight, error) {
	return p.pf, p.err
}

func newCrig(t *testing.T) *crig {
	f := newFx(t)
	f.install()
	g := &crig{fx: f, r: newRemote("10.0.0.1", "10.0.0.2", "10.0.0.3"), o: newOperator(), ob: &observer{facts: healthyFacts()}}
	g.in = clusterupgrade.Input{Version: "0.3.0", SysdbVersion: 61, Servers: []clusterupgrade.Server{
		{ID: "10.0.0.1", Platform: "deb-amd64", Files: []string{debMain}}, {ID: "10.0.0.3", Platform: "deb-amd64", Files: []string{debMain, debJit}},
		{ID: "10.0.0.2", Platform: "deb-amd64", Files: []string{debMain}}}}
	g.c = &Cluster{Repo: f.repo, Store: f.store, Members: threeMembers(), Obs: g.ob, Op: g.o, Peers: g.r, Keys: f.keys,
		Plan: fakePlan{pf: upgradesvc.Preflight{Version: "0.3.0", Checks: []upgradesvc.Check{{ID: "P1", Status: "ok", Reason: "fine"}}}}}
	return g
}

func (g *crig) ctx() context.Context { return clusterupgrade.WithInput(context.Background(), g.in) }

func TestThePreflightOfTheRunAddsWhatTheStartHadToAccept(t *testing.T) {
	g := newCrig(t)
	g.c.Plan = fakePlan{pf: upgradesvc.Preflight{Checks: []upgradesvc.Check{{ID: "P1", Status: "ok"}, {ID: "P6", Status: "warning", Reason: "w"}},
		Groups: []upgradesvc.GroupPause{{GroupID: 1, SynchronousStandby: true}, {GroupID: 2}, {GroupID: 3}}, VisibilityDatabases: []string{"shop"}}}
	checks, err := g.c.Preflight(context.Background(), g.in)
	if err != nil {
		t.Fatal(err)
	}
	blocked := map[string]string{}
	for _, c := range checks {
		if c.Status == clusterupgrade.CheckBlocked {
			blocked[c.ID] = c.Reason
		}
	}
	if !strings.Contains(blocked["P9"], "2, 3") || !strings.Contains(blocked["P13"], "shop") || len(checks) != 4 {
		t.Errorf("%+v", checks)
	}
	g.in.AcceptOutageGroups, g.in.AcceptVisibilityGap = []int64{2, 3}, true
	checks, _ = g.c.Preflight(context.Background(), g.in)
	for _, c := range checks {
		if c.Status == clusterupgrade.CheckBlocked {
			t.Errorf("%+v is blocked after the start accepted it", c)
		}
	}
	g.c.Plan = fakePlan{err: errors.New("no facts")}
	if _, err := g.c.Preflight(context.Background(), g.in); err == nil {
		t.Error("a preflight that cannot read its facts passed")
	}
}

func TestVerifySendsWhatIsMissingThenAsksTheHelper(t *testing.T) {
	g := newCrig(t)
	s := g.in.Servers[1] // the server with the optional part
	if err := g.c.Verify(g.ctx(), s); err != nil {
		t.Fatal(err)
	}
	if g.r.count("receive 10.0.0.3") != 5 || g.r.count("verify 10.0.0.3 "+debMain+","+debJit) != 1 {
		t.Errorf("%v", g.r.calls)
	}
	g.r.verifyEr["10.0.0.3"] = &helperclient.Error{Code: "E_HASH", Message: "damaged"}
	if err := g.c.Verify(g.ctx(), s); err == nil {
		t.Error("a refusal of the helper was lost")
	}
	if err := g.c.Verify(context.Background(), s); err == nil {
		t.Error("a call outside a run")
	}
}

func TestTheRoutingSettingsAreRecordedOnceAndSwitchedOff(t *testing.T) {
	g := newCrig(t)
	ctx := g.ctx()
	if err := g.c.SwitchRoutingOff(ctx, g.in); err != nil {
		t.Fatal(err)
	}
	rec, _ := g.repo.RoutingRecord(ctx)
	if rec["kingres_shard.enable_routing"] != "on" || rec["kingres_shard.enable_pushdown"] != "partial" || len(rec) != 2 {
		t.Fatalf("the record is %v", rec)
	}
	if g.o.settings["kingres_shard.enable_routing"] != "off" || g.o.settings["kingres_shard.enable_pushdown"] != "off" {
		t.Errorf("the settings are %v", g.o.settings)
	}
	// a second call (the step runs again after an interruption) reads the settings as off and must not record that
	if err := g.c.SwitchRoutingOff(ctx, g.in); err != nil {
		t.Fatal(err)
	}
	if rec2, _ := g.repo.RoutingRecord(ctx); rec2["kingres_shard.enable_routing"] != "on" {
		t.Errorf("the record was overwritten with the value that the upgrade set: %v", rec2)
	}
	if n := strings.Count(strings.Join(g.o.log, ","), "ReadSettings"); n != 1 {
		t.Errorf("the settings were read %d times", n)
	}
	if strings.Contains(strings.Join(g.o.log, ","), "VisibilityOff") {
		t.Error("the visibility modes were switched off without the accepted gap")
	}
	// the end: back to what was recorded, and the record is gone
	if err := g.c.RestoreRouting(ctx); err != nil {
		t.Fatal(err)
	}
	if g.o.settings["kingres_shard.enable_routing"] != "on" || g.o.settings["kingres_shard.enable_pushdown"] != "partial" {
		t.Errorf("the settings are %v", g.o.settings)
	}
	if rec3, _ := g.repo.RoutingRecord(ctx); len(rec3) != 0 {
		t.Errorf("the record stays: %v", rec3)
	}
	if err := g.c.RestoreRouting(ctx); err != nil || len(g.o.writes) != 3 {
		t.Errorf("a restore with no record wrote: %v (%d writes)", err, len(g.o.writes))
	}
}

func TestARoutingRestoreThatFailsKeepsTheRecord(t *testing.T) {
	g := newCrig(t)
	ctx := g.ctx()
	_ = g.c.SwitchRoutingOff(ctx, g.in)
	g.o.err["WriteSettings"] = errors.New("a server did not take it")
	if err := g.c.RestoreRouting(ctx); err == nil {
		t.Fatal("a failed write was not an error")
	}
	if rec, _ := g.repo.RoutingRecord(ctx); len(rec) != 2 {
		t.Errorf("the record was cleared before the settings were back: %v", rec)
	}
	// and a switch off that cannot read the settings records nothing
	g2 := newCrig(t)
	g2.o.err["ReadSettings"] = errors.New("unknown")
	if err := g2.c.SwitchRoutingOff(g2.ctx(), g2.in); err == nil {
		t.Error("settings that cannot be read")
	}
	if rec, _ := g2.repo.RoutingRecord(g2.ctx()); len(rec) != 0 || len(g2.o.writes) != 0 {
		t.Errorf("record %v writes %v", rec, g2.o.writes)
	}
}

func TestTheVisibilityModesGoOffWithTheAcceptedGap(t *testing.T) {
	g := newCrig(t)
	g.in.AcceptVisibilityGap = true
	if err := g.c.SwitchRoutingOff(g.ctx(), g.in); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(g.o.log, ","), "VisibilityOff") {
		t.Errorf("%v", g.o.log)
	}
	g.o.left = []string{"shop"}
	if err := g.c.RestoreVisibility(g.ctx()); err != nil {
		t.Errorf("a mode that cannot be restored fails the run: %v", err)
	}
	g.o.err["VisibilityBack"] = errors.New("boom")
	if err := g.c.RestoreVisibility(g.ctx()); err == nil {
		t.Error("an error of the operation was lost")
	}
}

func TestInstallStatusAndInstall(t *testing.T) {
	g := newCrig(t)
	ctx := g.ctx()
	s := g.in.Servers[0]
	for _, state := range []string{"", "running", "done", "interrupted", "failed"} {
		g.r.servers["10.0.0.1"].status.State = state
		got, err := g.c.InstallStatus(ctx, s, "k")
		if err != nil || got != state {
			t.Errorf("%q: %q %v", state, got, err)
		}
	}
	// the words of the helper that are not the words of the run
	for said, want := range map[string]string{"unknown": clusterupgrade.InstallUnknown, "install-interrupted": clusterupgrade.InstallInterrupted} {
		g.r.servers["10.0.0.1"].status.State = said
		if got, err := g.c.InstallStatus(ctx, s, "k"); err != nil || got != want {
			t.Errorf("%q: %q %v, want %q", said, got, err, want)
		}
	}
	g.r.servers["10.0.0.1"].status.State = "bizarre"
	if _, err := g.c.InstallStatus(ctx, s, "k"); err == nil {
		t.Error("a state that is not known")
	}
	g.r.servers["10.0.0.1"].status.HelperPresent = false
	if _, err := g.c.InstallStatus(ctx, s, "k"); err == nil {
		t.Error("no helper answers")
	}
	g.r.servers["10.0.0.1"].statusErr = errors.New("down")
	if _, err := g.c.InstallStatus(ctx, s, "k"); err == nil {
		t.Error("the server does not answer")
	}
	if err := g.c.Install(ctx, g.in.Servers[1], "upgrade-7-s1-10.0.0.3"); err != nil {
		t.Fatal(err)
	}
	if g.r.count("install 10.0.0.3 upgrade-7-s1-10.0.0.3 "+debMain+","+debJit) != 1 {
		t.Errorf("%v", g.r.calls)
	}
	g.r.instErr["10.0.0.3"] = &helperclient.Error{Code: "E_BUSY"}
	var he *helperclient.Error
	if err := g.c.Install(ctx, g.in.Servers[1], "k"); !errors.As(err, &he) || he.Code != "E_BUSY" {
		t.Errorf("%v", err)
	}
}

func TestTheStateThePauseAndTheLeaderAreThoseOfTheRepositoryAndTheMembers(t *testing.T) {
	g := newCrig(t)
	ctx := g.ctx()
	if err := g.c.MarkMixed(ctx, "0.3.0"); err != nil {
		t.Fatal(err)
	}
	if err := g.c.MarkMixed(ctx, "0.3.0"); err != nil {
		t.Errorf("the same target again: %v", err)
	}
	if err := g.c.MarkMixed(ctx, "0.4.0"); !errors.Is(err, upgradesvc.ErrStateMixed) {
		t.Errorf("another target: %v", err)
	}
	if st, tg, _ := g.repo.State(ctx); st != "mixed" || tg != "0.3.0" {
		t.Errorf("%s %s", st, tg)
	}
	if err := g.c.ClearMixed(ctx); err != nil {
		t.Fatal(err)
	}
	if st, _, _ := g.repo.State(ctx); st != "none" {
		t.Error(st)
	}
	if p, _ := g.c.PauseRequested(ctx); p {
		t.Error("a request to pause at the start")
	}
	_ = g.repo.RequestPause(ctx)
	if p, _ := g.c.PauseRequested(ctx); !p {
		t.Error("the request was lost")
	}
	_ = g.c.ClearPauseRequest(ctx)
	if p, _ := g.c.PauseRequested(ctx); p {
		t.Error("the request was not cleared")
	}
	if l, err := g.c.LeaderServer(ctx); err != nil || l != "10.0.0.2" {
		t.Errorf("%q %v", l, err)
	}
}

func TestObserveReadsTheServerAgainstTheTargetOfTheRun(t *testing.T) {
	g := newCrig(t)
	g.ob.health = clusterupgrade.Health{Reachable: true, InstancesRunning: true, VersionIsTarget: true, StandbysInSync: true, LeasesHeld: true}
	h, err := g.c.Observe(g.ctx(), g.in.Servers[0])
	if err != nil || !h.Ready() || len(g.ob.asked) != 1 || g.ob.asked[0] != "10.0.0.1@0.3.0" {
		t.Errorf("%+v %v %v", h, err, g.ob.asked)
	}
	if _, err := g.c.Observe(context.Background(), g.in.Servers[0]); err == nil {
		t.Error("a call outside a run")
	}
}

func TestTheOperationsAreThoseOfTheOperator(t *testing.T) {
	g := newCrig(t)
	ctx := g.ctx()
	if err := g.c.RecordStart(ctx, 42, g.in); err != nil {
		t.Fatal(err)
	}
	if err := g.c.RestorePoint(ctx); err != nil {
		t.Fatal(err)
	}
	if v, err := g.c.MigrateSystem(ctx); err != nil || v != 61 {
		t.Errorf("%d %v", v, err)
	}
	if err := g.c.UpdateExtensions(ctx, g.in); err != nil {
		t.Fatal(err)
	}
	g.o.displace = true
	if d, err := g.c.PrimariesDisplaced(ctx); err != nil || !d {
		t.Errorf("%v %v", d, err)
	}
	if err := g.c.RestorePrimaries(ctx); err != nil {
		t.Fatal(err)
	}
	if err := g.c.FinalCheck(ctx, g.in); err != nil {
		t.Fatal(err)
	}
	g.ob.finalErr = errors.New("a database is out of date")
	if err := g.c.FinalCheck(ctx, g.in); err == nil {
		t.Error("the final check lost its error")
	}
	want := "RecordStart 42,RestorePoint,Migrate,UpdateExtensions,Displaced,RestorePrimaries"
	if strings.Join(g.o.log, ",") != want {
		t.Errorf("%v", g.o.log)
	}
}

func TestCleanStoreRemovesTheReleaseUnlessAnotherTaskHoldsIt(t *testing.T) {
	g := newCrig(t)
	ctx := g.ctx()
	release := g.store.Hold("0.3.0", 18)
	if err := g.c.CleanStore(ctx); err != nil {
		t.Errorf("a held release is left to the janitor: %v", err)
	}
	if names, _ := g.store.List("0.3.0", 18); len(names) == 0 {
		t.Error("a held release was removed")
	}
	release()
	if err := g.c.CleanStore(ctx); err != nil {
		t.Fatal(err)
	}
	if names, _ := g.store.List("0.3.0", 18); len(names) != 0 {
		t.Errorf("the release stays: %v", names)
	}
	if err := g.c.CleanStore(context.Background()); err == nil {
		t.Error("a call outside a run")
	}
}
