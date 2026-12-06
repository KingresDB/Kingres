// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package upgradebackend

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clusterupgrade"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/upgradepeer"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/upgradestore"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/upgradesvc"
)

type catalog struct {
	groups []upgradesvc.GroupFacts
	kinds  []string
	alerts int
	lease  bool
	fo     bool
	err    error
}

func (c *catalog) Groups(context.Context) ([]upgradesvc.GroupFacts, error) { return c.groups, c.err }
func (c *catalog) FailoverRunning(context.Context) (bool, error)           { return c.fo, nil }
func (c *catalog) LeaseLost(context.Context) (bool, error)                 { return c.lease, nil }
func (c *catalog) CriticalAlerts(context.Context) (int, error)             { return c.alerts, nil }
func (c *catalog) ActiveTaskKinds(context.Context) ([]string, error)       { return c.kinds, nil }

type dbs struct {
	names []string
	check map[string][]string
	cerr  map[string]error
	exts  map[string]string // extension -> version, in every database
}

func (d *dbs) Databases(context.Context) ([]string, error) { return d.names, nil }
func (d *dbs) CheckCluster(_ context.Context, db string) ([]string, error) {
	return d.check[db], d.cerr[db]
}
func (d *dbs) Extensions(_ context.Context, db string) ([]upgradesvc.ExtensionFacts, error) {
	var out []upgradesvc.ExtensionFacts
	for n, v := range d.exts {
		out = append(out, upgradesvc.ExtensionFacts{Database: db, Name: n, Version: v})
	}
	return out, nil
}

type vis struct {
	modes []upgradesvc.VisibilityDB
	left  []string
	log   []string
}

func (v *vis) Modes(context.Context) ([]upgradesvc.VisibilityDB, error) { return v.modes, nil }
func (v *vis) SetOff(context.Context) error                             { v.log = append(v.log, "off"); return nil }
func (v *vis) Restore(context.Context) ([]string, error) {
	v.log = append(v.log, "back")
	return v.left, nil
}

type serverPort struct {
	flags map[string]ServerFlags
	inst  map[string]InstanceHealth
}

func (s *serverPort) Flags(_ context.Context, id string) (ServerFlags, error) {
	return s.flags[id], nil
}
func (s *serverPort) Instances(_ context.Context, id string) (InstanceHealth, error) {
	return s.inst[id], nil
}

func allPorts(f *fx) (ClusterObserver, *catalog, *dbs, *serverPort) {
	c := &catalog{groups: []upgradesvc.GroupFacts{{ID: 1, SynchronousCommit: true, StandbyInSync: true, HasSynchronousStandby: true}}}
	d := &dbs{names: []string{"shop"}, check: map[string][]string{}, cerr: map[string]error{}, exts: map[string]string{"kingres_shard": "0.10"}}
	sp := &serverPort{flags: map[string]ServerFlags{}, inst: map[string]InstanceHealth{}}
	for _, id := range []string{"10.0.0.1", "10.0.0.2", "10.0.0.3"} {
		sp.flags[id] = ServerFlags{ServiceRunning: true, InstancesRunning: true, ConfigKeys: []string{"data_dir"}}
		sp.inst[id] = InstanceHealth{InstancesRunning: true, StandbysInSync: true, LeasesHeld: true}
	}
	o := ClusterObserver{Catalog: c, Databases: d, Visibility: &vis{}, Servers: sp, Members: threeMembers(), InternalVersion: "1", SysdbReadableMax: 70,
		Release: func(ctx context.Context, v string) (Release, error) {
			return LoadRelease(f.store, []upgradestore.Key{f.key}, v, 18)
		}}
	return o, c, d, sp
}

// For a normal cluster the observer reads every fact: nothing is Unread, so the preflight has no check P0 and is startable.
func TestTheUnreadListIsEmptyForANormalCluster(t *testing.T) {
	f := newFx(t)
	f.install()
	_ = f.repo.PutRelease(context.Background(), upgradesvc.ReleaseRec{Version: "0.3.0", Source: "github", Stored: true, Verified: true})
	r := newRemote("10.0.0.1", "10.0.0.2", "10.0.0.3")
	for _, s := range r.servers {
		for _, n := range []string{debMain, upgradestore.ManifestName("0.3.0"), upgradepeer.SumsName, upgradepeer.NoteName} {
			s.files[n] = true
		}
	}
	obs, _, _, _ := allPorts(f)
	cf, err := obs.Cluster(context.Background())
	if err != nil || len(cf.Unread) != 0 {
		t.Fatalf("unread %v, error %v", cf.Unread, err)
	}
	p := &Planner{Repo: f.repo, Store: f.store, Members: threeMembers(), Obs: obs, Peers: r, Keys: f.keys}
	pf, err := p.Preflight(context.Background(), "0.3.0", "console")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range pf.Checks {
		if c.ID == "P0" {
			t.Errorf("a normal cluster has a check P0: %+v", c)
		}
		if c.Status == clusterupgrade.CheckBlocked {
			t.Errorf("%s is blocked: %s", c.ID, c.Reason)
		}
	}
	if !pf.Startable || len(pf.Checks) != 14 {
		t.Errorf("startable %v with %d checks", pf.Startable, len(pf.Checks))
	}
	// the same observer without a port names what it does not read
	obs.Catalog, obs.Databases, obs.Visibility, obs.Servers = nil, nil, nil, nil
	cf, _ = obs.Cluster(context.Background())
	if len(cf.Unread) != 4 {
		t.Errorf("unread %v", cf.Unread)
	}
}

func TestTheObserverReadsWhatIsWrong(t *testing.T) {
	f := newFx(t)
	obs, c, d, sp := allPorts(f)
	c.fo, c.lease, c.alerts, c.kinds = true, true, 2, []string{"rebalance", "ledger.key.rotate"}
	d.check["shop"] = []string{"nodeBehind (node 3)"}
	d.cerr["blog"] = errors.New("no connection")
	d.names = []string{"shop", "blog"}
	sp.flags["10.0.0.2"] = ServerFlags{StoppedOnPurpose: true}
	obs.Visibility = &vis{modes: []upgradesvc.VisibilityDB{{Name: "shop", Mode: "enforce"}}}
	cf, err := obs.Cluster(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !cf.FailoverRunning || !cf.LeaseLost || cf.CriticalAlerts != 2 || !cf.KeyOpRunning || len(cf.ActiveTaskKinds) != 2 || len(cf.Visibility) != 1 || !cf.Servers["10.0.0.2"].StoppedOnPurpose {
		t.Errorf("%+v", cf)
	}
	if len(cf.CheckClusterBad) != 2 || !strings.Contains(cf.CheckClusterBad[0], "nodeBehind") || !strings.Contains(cf.CheckClusterBad[1], "could not run") || len(cf.Extensions) != 2 {
		t.Errorf("%v %v", cf.CheckClusterBad, cf.Extensions)
	}
	c.err = errors.New("no database")
	if _, err := obs.Cluster(context.Background()); err == nil {
		t.Error("a catalog that cannot be read passed")
	}
}

func TestHealthOfAServerForTheWaitStep(t *testing.T) {
	f := newFx(t)
	obs, _, _, sp := allPorts(f)
	ctx := context.Background()
	h, err := obs.Health(ctx, "10.0.0.1", "0.2.0")
	if err != nil || !h.Ready() {
		t.Fatalf("%+v %v", h, err)
	}
	if h, _ = obs.Health(ctx, "10.0.0.1", "0.3.0"); h.Ready() || h.VersionIsTarget || !strings.Contains(h.Detail, "0.2.0") {
		t.Errorf("a server that is not at the target: %+v", h)
	}
	sp.inst["10.0.0.1"] = InstanceHealth{InstancesRunning: true, StandbysInSync: false, LeasesHeld: true, Detail: "the standby of group 1 is not in the synchronous set"}
	if h, _ = obs.Health(ctx, "10.0.0.1", "0.2.0"); h.Ready() || !strings.Contains(h.Detail, "synchronous set") {
		t.Errorf("%+v", h)
	}
	sp.flags["10.0.0.1"] = ServerFlags{StoppedOnPurpose: true}
	if h, _ = obs.Health(ctx, "10.0.0.1", "0.2.0"); !h.StoppedOnPurpose || h.Ready() {
		t.Errorf("%+v", h)
	}
	m := threeMembers()
	m.list[2].Reachable = false
	obs.Members = m
	if h, _ = obs.Health(ctx, "10.0.0.3", "0.2.0"); h.Reachable || h.Ready() {
		t.Errorf("%+v", h)
	}
	if h, _ = obs.Health(ctx, "10.9.9.9", "0.2.0"); h.Reachable {
		t.Errorf("a server that is not a member: %+v", h)
	}
}

func TestTheFinalCheck(t *testing.T) {
	f := newFx(t)
	f.install()
	obs, _, d, sp := allPorts(f)
	ctx := context.Background()
	in := clusterupgrade.Input{Version: "0.2.0"}
	if err := obs.FinalCheck(ctx, in); err == nil {
		t.Error("the release 0.2.0 is not in the store: the check must say so")
	}
	in.Version = "0.3.0"
	m := threeMembers()
	for i := range m.list {
		m.list[i].Version = "0.3.0"
	}
	obs.Members = m
	if err := obs.FinalCheck(ctx, in); err != nil {
		t.Fatalf("a clean cluster at the target: %v", err)
	}
	d.exts["kingres_shard"] = "0.9"
	d.check["shop"] = []string{"orphan"}
	sp.inst["10.0.0.3"] = InstanceHealth{InstancesRunning: false}
	err := obs.FinalCheck(ctx, in)
	if err == nil || !strings.Contains(err.Error(), "kingres_shard is at 0.9, the release has 0.10") || !strings.Contains(err.Error(), "check_cluster() reports orphan") || !strings.Contains(err.Error(), "10.0.0.3 is not ready") {
		t.Errorf("%v", err)
	}
}

type settingsPort struct {
	values map[string]string
	err    error
	calls  []map[string]string
}

func (s *settingsPort) ClusterValues(_ context.Context, names []string) (map[string]string, error) {
	out := map[string]string{}
	for _, n := range names {
		out[n] = s.values[n]
	}
	return out, s.err
}
func (s *settingsPort) Apply(_ context.Context, v map[string]string) error {
	s.calls = append(s.calls, v)
	for k, x := range v {
		s.values[k] = x
	}
	return s.err
}

type primaries struct{ displaced, restored bool }

func (p *primaries) Displaced(context.Context) (bool, error) { return p.displaced, nil }
func (p *primaries) Restore(context.Context) error           { p.restored = true; return nil }

// A setting that had no value at the cluster level goes back to having none (the record holds an empty value), not to the value it showed.
func TestTheRoutingSettingsGoBackToUnsetWhenTheyWereUnset(t *testing.T) {
	g := newCrig(t)
	sp := &settingsPort{values: map[string]string{"kingres_shard.enable_routing": "on"}}
	g.c.Op = OperatorImpl{Settings: sp}
	ctx := g.ctx()
	if err := g.c.SwitchRoutingOff(ctx, g.in); err != nil {
		t.Fatal(err)
	}
	if sp.values["kingres_shard.enable_routing"] != "off" || sp.values["kingres_shard.enable_pushdown"] != "off" {
		t.Fatalf("%v", sp.values)
	}
	rec, _ := g.repo.RoutingRecord(ctx)
	if rec["kingres_shard.enable_routing"] != "on" || rec["kingres_shard.enable_pushdown"] != "" || len(rec) != 2 {
		t.Fatalf("the record is %v", rec)
	}
	if err := g.c.RestoreRouting(ctx); err != nil {
		t.Fatal(err)
	}
	if sp.values["kingres_shard.enable_routing"] != "on" || sp.values["kingres_shard.enable_pushdown"] != "" {
		t.Errorf("%v", sp.values)
	}
}

func TestTheOperatorAnswersNotWiredForAMissingPort(t *testing.T) {
	var o OperatorImpl
	ctx := context.Background()
	errs := []error{o.RecordStart(ctx, 1, clusterupgrade.Input{}), o.RestorePoint(ctx), o.WriteSettings(ctx, nil), o.SwitchVisibilityOff(ctx), o.UpdateExtensions(ctx, clusterupgrade.Input{}), o.RestorePrimaries(ctx)}
	_, e1 := o.ReadSettings(ctx, nil)
	_, e2 := o.RestoreVisibility(ctx)
	_, e3 := o.MigrateSystem(ctx)
	_, e4 := o.PrimariesDisplaced(ctx)
	for i, e := range append(errs, e1, e2, e3, e4) {
		if !errors.Is(e, ErrNotWired) {
			t.Errorf("%d: %v", i, e)
		}
	}
	p := &primaries{displaced: true}
	v := &vis{left: []string{"shop"}}
	o = OperatorImpl{Primaries: p, Visibility: v, Migrate: func(context.Context) (int, error) { return 61, nil }}
	if d, _ := o.PrimariesDisplaced(ctx); !d {
		t.Error("displaced")
	}
	_ = o.RestorePrimaries(ctx)
	_ = o.SwitchVisibilityOff(ctx)
	if left, _ := o.RestoreVisibility(ctx); len(left) != 1 || !p.restored || strings.Join(v.log, ",") != "off,back" {
		t.Errorf("%v %v %v", left, p.restored, v.log)
	}
	if n, _ := o.MigrateSystem(ctx); n != 61 {
		t.Error(n)
	}
}

func TestTheCleanerNamesTheReleasesThatStayOnEveryServer(t *testing.T) {
	f := newFx(t)
	ctx := context.Background()
	_ = f.repo.PutRelease(ctx, upgradesvc.ReleaseRec{Version: "0.3.0", Source: "github"})
	_ = f.repo.PutRelease(ctx, upgradesvc.ReleaseRec{Version: "0.2.5", Source: "github"})
	r := newRemote("10.0.0.1", "10.0.0.2", "10.0.0.3")
	r.servers["10.0.0.3"].statusErr = errors.New("down")
	c := Cleaner{Members: threeMembers(), Peers: r, Repo: f.repo}
	err := c.Clean(ctx, func(v string, _ int) bool { return v == "0.3.0" })
	if err == nil || !strings.Contains(err.Error(), "10.0.0.3") {
		t.Errorf("the server that did not answer is named: %v", err)
	}
	if r.count("clean 10.0.0.1 1") != 1 || r.count("clean 10.0.0.2 1") != 1 {
		t.Errorf("%v", r.calls)
	}
}

// A final check whose only finding is a standby that the leader is still rebuilding says so by its type (the run waits for it); the same finding next to anything else is an
// ordinary error (the run pauses at once).
func TestTheFinalCheckTellsRebuildingStandbysFromOtherFindings(t *testing.T) {
	f := newFx(t)
	f.install()
	obs, _, _, sp := allPorts(f)
	ctx := context.Background()
	in := clusterupgrade.Input{Version: "0.3.0"}
	m := threeMembers()
	for i := range m.list {
		m.list[i].Version = "0.3.0"
	}
	obs.Members = m
	sp.inst["10.0.0.3"] = InstanceHealth{InstancesRunning: true, StandbysInSync: false, LeasesHeld: true, Detail: "the standbys of group(s) 1 are not ready"}
	var sr *clusterupgrade.StandbysRebuilding
	err := obs.FinalCheck(ctx, in)
	if !errors.As(err, &sr) || len(sr.Servers) != 1 || sr.Servers[0] != "10.0.0.3" || !strings.Contains(err.Error(), "the standbys of group(s) 1 are not ready") {
		t.Fatalf("only a rebuilding standby: %T %v", err, err)
	}
	// a server whose instances are not running is not "rebuilding": it is an ordinary finding, and the standby finding is listed with it
	sp.inst["10.0.0.1"] = InstanceHealth{InstancesRunning: false, StandbysInSync: true, LeasesHeld: true}
	err = obs.FinalCheck(ctx, in)
	if err == nil || errors.As(err, &sr) || !strings.Contains(err.Error(), "10.0.0.1 is not ready") || !strings.Contains(err.Error(), "10.0.0.3 is not ready") {
		t.Fatalf("a mixed finding: %T %v", err, err)
	}
}
