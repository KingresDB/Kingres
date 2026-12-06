// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 RooyeKhat Media Co

package ops

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/extregistry"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/peerclient"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// The plan and the install agree (the finding of the release check of 0.2.0): a database that cannot take a cluster-wide install (sharding off) is a blocker of
// the plan for every extension, so the plan never says allowed:true for a request that is answered 422.

func TestPlanSaysNoWhereTheInstallIsNotPossible(t *testing.T) {
	c := newExtCluster(t, "a", "b")
	c.cp.extOn = false
	for _, name := range []string{"fx_pure", "fx_files", "fx_preload", "fx_second"} {
		p := plan(t, c, name, "on")
		if p.Allowed || blockerCodes(p.Blockers) != blkUnsupported {
			t.Errorf("%s: allowed %v, blockers %s", name, p.Allowed, blockerCodes(p.Blockers))
			continue
		}
		b := p.Blockers[0]
		if !strings.Contains(b.Reason, "sharding is off") || !strings.Contains(b.Remedy, "sharding") || b.Count != 0 {
			t.Errorf("%s: %+v", name, b)
		}
		failed := false
		for _, ck := range p.Checks {
			if ck.Name == "sharding" && ck.State == "failed" {
				failed = true
			}
		}
		if !failed {
			t.Errorf("%s: the check sharding did not fail: %+v", name, p.Checks)
		}
		// the request that the plan refuses is answered with the same sentence, as 422 unsupported_operation
		_, err := c.install1(t, name, "")
		pr := wantCode(t, err, problem.UnsupportedOp)
		if !strings.Contains(pr.Detail, "sharding is off") {
			t.Errorf("%s: install detail %q", name, pr.Detail)
		}
	}
	// the removal of an extension that is there
	c.install("fx_pure", "1.0")
	if p := plan(t, c, "fx_pure", "off"); p.Allowed || blockerCodes(p.Blockers) != blkUnsupported {
		t.Errorf("off: allowed %v, blockers %s", p.Allowed, blockerCodes(p.Blockers))
	}
	// the catalogue of the database says the same
	cat, err := c.leader().GetDatabaseExtensionCatalogue(context.Background(), "shop")
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range cat.Items {
		if it.Name == "fx_second" && (it.Switch.CanTurnOn || blockerCodes(it.Switch.Blockers) != blkUnsupported) {
			t.Errorf("catalogue fx_second: %+v", it.Switch)
		}
		if it.Name == "fx_pure" && (it.Switch.CanTurnOff || blockerCodes(it.Switch.Blockers) != blkUnsupported) {
			t.Errorf("catalogue fx_pure: %+v", it.Switch)
		}
	}
	// a registry refusal stays the answer for a refused extension: nothing else matters for it
	if p := plan(t, c, "fx_refused", "on"); blockerCodes(p.Blockers) != blkRefused {
		t.Errorf("refused: %s", blockerCodes(p.Blockers))
	}
}

// For every extension and both states: the plan allows the switch exactly when the request is accepted (here the database has sharding on or off).
func TestPlanAndRequestAgreeWhetherShardingIsOnOrOff(t *testing.T) {
	for _, on := range []bool{true, false} {
		c := newExtCluster(t, "a", "b")
		c.cp.extOn = on
		c.install("fx_second", "1.0")
		for _, name := range []string{"fx_pure", "fx_files", "fx_free", "fx_req", "fx_preload"} {
			p := plan(t, c, name, "on")
			_, err := c.install1(t, name, "")
			if p.Allowed != (err == nil) {
				t.Errorf("sharding %v, %s on: plan allowed %v, request error %v", on, name, p.Allowed, err)
			}
		}
		p := plan(t, c, "fx_second", "off")
		_, err := c.leader().PrepareRemoveExtension(context.Background(), "admin", "shop", "fx_second")
		if p.Allowed != (err == nil) {
			t.Errorf("sharding %v, fx_second off: plan allowed %v, request error %v", on, p.Allowed, err)
		}
	}
}

type failingAvailable struct{ *fakeExtSide }

func (failingAvailable) Available(context.Context, string) (bool, error) {
	return false, errors.New("the database cannot be reached")
}

func TestPlanDoesNotAllowWhatCouldNotBeChecked(t *testing.T) {
	c := newExtCluster(t, "a")
	c.leader().clusterExtOverride = failingAvailable{c.ext}
	p := plan(t, c, "fx_pure", "on")
	if p.Allowed || blockerCodes(p.Blockers) != blkNotChecked {
		t.Errorf("allowed %v, blockers %s", p.Allowed, blockerCodes(p.Blockers))
	}
}

// pg_cron works in one database, and the plan says which: the setting that names a database must name the database of the switch.
func cronLikeCluster(t *testing.T, dbSetting string) *extCluster {
	t.Helper()
	c := newExtCluster(t, "a", "b")
	e := extregistry.Entry{Name: "fx_cron", Summary: "fx_cron", Status: extregistry.StatusSupported, Classes: []string{"preload", "workers"}, Placement: extregistry.PlacementMapGroup,
		Versions: []extregistry.MajorVersions{{Major: 18, Versions: []string{"1.0"}, Default: "1.0"}}, Bundled: true, Contrib: true, TestedVersion: "1.0",
		Preload: []string{"fxcron"}, PreloadRank: 30, NeedsPreload: true,
		Settings: []extregistry.RequiredSetting{{Name: "fxcron.workers", Value: "on", Why: "the jobs need workers"}, {Name: "fxcron.database_name", DatabaseName: true, Why: "the scheduler works in one database"}}}
	reg, err := fixtureRegistry(t).With(e)
	if err != nil {
		t.Fatal(err)
	}
	for _, o := range c.ops {
		o.ExtRegistry = reg
	}
	for _, s := range c.cp.states {
		s.Available["fx_cron"] = "1.0"
		s.Preload = append(s.Preload, "fxcron")
		s.Settings["fxcron.workers"] = "on"
		if dbSetting != "-" {
			s.Settings["fxcron.database_name"] = dbSetting
		}
	}
	return c
}

func TestPlanNamesTheDatabaseThatTheSchedulerWorksIn(t *testing.T) {
	for _, tc := range []struct {
		have    string
		allowed bool
		codes   string
	}{
		{"shop", true, ""},
		{"postgres", false, blkRequirement}, // the default of pg_cron: it cannot be created where kingresd installs nothing
		{"other", false, blkRequirement},
		{"-", false, blkRequirement}, // not readable on the server
	} {
		c := cronLikeCluster(t, tc.have)
		p := plan(t, c, "fx_cron", "on")
		if p.Allowed != tc.allowed || blockerCodes(p.Blockers) != tc.codes {
			t.Errorf("fxcron.database_name %q: allowed %v, blockers %s", tc.have, p.Allowed, blockerCodes(p.Blockers))
			continue
		}
		if tc.allowed {
			continue
		}
		b := p.Blockers[0]
		text := b.Reason + " " + b.Remedy
		if tc.have != "-" && (!strings.Contains(b.Reason, "shop") || !strings.Contains(b.Remedy, "Configuration page") || !strings.Contains(b.Remedy, "restart")) {
			t.Errorf("fxcron.database_name %q: the texts do not say what to do: %q", tc.have, text)
		}
		if len(b.Objects) != 2 { // one line per server
			t.Errorf("fxcron.database_name %q: objects %v", tc.have, b.Objects)
		}
		_, err := c.install1(t, "fx_cron", "")
		wantCode(t, err, problem.ServerRequirementMissing)
	}
	// a server that names another database than the others is named in the blocker, and only that one
	c := cronLikeCluster(t, "shop")
	c.cp.states["b"].Settings["fxcron.database_name"] = "other"
	p := plan(t, c, "fx_cron", "on")
	if p.Allowed || len(p.Blockers) != 1 || len(p.Blockers[0].Objects) != 1 || !strings.HasPrefix(p.Blockers[0].Objects[0], "b:") {
		t.Errorf("one server differs: %+v", p.Blockers)
	}
	// the setting is not read before the library is loaded: the plan then asks for the library, and its remedy names the settings and the second restart
	c = cronLikeCluster(t, "-")
	for _, s := range c.cp.states {
		s.Preload = []string{"kingres_shard", "kingres_ledger", "kingres_columnar", "pg_stat_statements", "kingres_ldap_password", "fxlib"}
	}
	p = plan(t, c, "fx_cron", "on")
	if p.Allowed || blockerCodes(p.Blockers) != blkLibrary {
		t.Fatalf("no library: %s", blockerCodes(p.Blockers))
	}
	r := p.Blockers[0].Remedy
	for _, want := range []string{"Preload page", "fxcron.workers", "fxcron.database_name", "Configuration page", "restart"} {
		if !strings.Contains(r, want) {
			t.Errorf("the remedy of the missing library does not say %q: %q", want, r)
		}
	}
	// an extension without settings keeps the short remedy
	if got := libraryRemedy(extregistry.Entry{}); got != "Add it on the Preload page and restart the servers." {
		t.Errorf("remedy %q", got)
	}
}

func TestSettingBlockerRemedyIsTheRealProcedure(t *testing.T) {
	c := newExtCluster(t, "a")
	c.cp.states["a"].Settings["fxlib.mode"] = "off"
	p := plan(t, c, "fx_preload", "on")
	if p.Allowed || blockerCodes(p.Blockers) != blkRequirement {
		t.Fatalf("%s", blockerCodes(p.Blockers))
	}
	r := p.Blockers[0].Remedy
	if !strings.Contains(r, "Configuration page") || !strings.Contains(r, "cluster level") || !strings.Contains(r, "restart") {
		t.Errorf("remedy %q", r)
	}
}

// mapOnlyExt installs on the first server only, as the sharding extension does for the placement map group.
type mapOnlyExt struct {
	*fakeExtSide
	first string
}

func (x mapOnlyExt) SwitchOn(_ context.Context, _, name, version, _ string) error {
	x.f.mu.Lock()
	defer x.f.mu.Unlock()
	x.f.states[x.first].Installed[name] = extInstalled{Version: version, Schema: "cron"}
	return nil
}

func (x mapOnlyExt) SwitchOff(_ context.Context, _, name string) error {
	x.f.mu.Lock()
	defer x.f.mu.Unlock()
	delete(x.f.states[x.first].Installed, name)
	return nil
}

// An extension with the placement map group is on one server only; the install and the removal end done, and the list does not call it partial.
func TestMapGroupExtensionIsOnOneServerOnly(t *testing.T) {
	c := cronLikeCluster(t, "shop")
	c.leader().clusterExtOverride = mapOnlyExt{c.ext, "a"}
	in, err := c.install1(t, "fx_cron", "1.0")
	if err != nil {
		t.Fatal(err)
	}
	if got := c.run(t, KindExtensionInstall, "extension", "shop/fx_cron", in); got.State != task.Done {
		t.Fatalf("install: %s %+v", got.State, got.Error)
	}
	if _, ok := c.cp.states["b"].Installed["fx_cron"]; ok {
		t.Fatal("the fake put the extension on b")
	}
	list, err := c.leader().ListDatabaseExtensions(context.Background(), "shop")
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, it := range list.Items {
		if it.Name == "fx_cron" {
			found = true
			if it.State != "managed" {
				t.Errorf("state %q, want managed", it.State)
			}
		}
	}
	if !found {
		t.Fatal("fx_cron is not listed")
	}
	in, err = c.leader().PrepareRemoveExtension(context.Background(), "admin", "shop", "fx_cron")
	if err != nil {
		t.Fatal(err)
	}
	if got := c.run(t, KindExtensionRemove, "extension", "shop/fx_cron", in); got.State != task.Done {
		t.Fatalf("remove: %s %+v", got.State, got.Error)
	}
}

// The read-back of an extension of the placement map group is made on the server that holds the primary of the map group, and fails when it is not there; the list
// of the extensions of the database calls it partial then (L2 of the review).
func TestMapGroupReadBackLooksAtThePrimaryOfTheMapGroup(t *testing.T) {
	c := cronLikeCluster(t, "shop")
	// the topology of the fakes: server a holds the primary of group 0 (the map group). The change lands on b: not where the extension must be.
	c.leader().clusterExtOverride = mapOnlyExt{c.ext, "b"}
	in, err := c.install1(t, "fx_cron", "1.0")
	if err != nil {
		t.Fatal(err)
	}
	if got := c.run(t, KindExtensionInstall, "extension", "shop/fx_cron", in); got.State != task.Failed {
		t.Fatalf("the extension is on a server that is not the map group primary, and the install ended %s", got.State)
	}
	list, err := c.leader().ListDatabaseExtensions(context.Background(), "shop")
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range list.Items {
		if it.Name == "fx_cron" && it.State != "partial" {
			t.Errorf("the primary of the map group lacks the extension and the state is %q", it.State)
		}
	}
	if got, err := c.leader().mapGroupServer(context.Background(), []string{"a", "b"}); got != "a" || err != nil {
		t.Errorf("mapGroupServer %q %v", got, err)
	}
	if got, err := c.leader().mapGroupServer(context.Background(), []string{"b"}); err == nil { // not among the servers: no guess
		t.Errorf("mapGroupServer outside the list answered %q", got)
	}
}

type failingTopology struct{ err error }

func (f failingTopology) Instances(context.Context) ([]extregistry.Instance, error) {
	return nil, f.err
}

// The map group primary cannot be determined (N-M2): the read-back fails, it does not guess this server; the list says partial, never managed.
func TestMapGroupReadBackFailsClosedWithoutATopology(t *testing.T) {
	for name, topo := range map[string]preloadTopology{
		"an error":         failingTopology{err: errors.New("the catalog cannot be read")},
		"no group 0 there": fakeTopology{ins: []extregistry.Instance{{Server: "z", ID: 1, Role: "primary", Group: 0}}},
		"only a standby":   fakeTopology{ins: []extregistry.Instance{{Server: "a", ID: 1, Role: "standby", Group: 0}, {Server: "b", ID: 2, Role: "primary", Group: 1}}},
	} {
		c := cronLikeCluster(t, "shop")
		for _, o := range c.ops {
			o.preloadTopologyOverride = topo
		}
		c.leader().clusterExtOverride = mapOnlyExt{c.ext, "a"}
		in, err := c.install1(t, "fx_cron", "1.0")
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := c.run(t, KindExtensionInstall, "extension", "shop/fx_cron", in); got.State != task.Failed || !strings.Contains(fmt.Sprint(got.Error), "map group") {
			t.Fatalf("%s: the install ended %s %+v", name, got.State, got.Error)
		}
		list, err := c.leader().ListDatabaseExtensions(context.Background(), "shop")
		if err != nil {
			t.Fatal(err)
		}
		for _, it := range list.Items {
			if it.Name == "fx_cron" && it.State != "partial" {
				t.Errorf("%s: the list says %q for an extension whose place is not known", name, it.State)
			}
		}
	}
}

// The grants of an install are checked at the read-back and made again when one is missing (N-M3); an error of that check fails the task.
func TestInstallReadBackEnsuresTheGrants(t *testing.T) {
	save := postInstallGrants
	postInstallGrants = map[string][]postGrant{"fx_cron": {{check: "SELECT true", stmt: "SELECT 1"}}}
	defer func() { postInstallGrants = save }()
	c := cronLikeCluster(t, "shop")
	c.leader().clusterExtOverride = mapOnlyExt{c.ext, "a"}
	in, err := c.install1(t, "fx_cron", "1.0")
	if err != nil {
		t.Fatal(err)
	}
	if got := c.run(t, KindExtensionInstall, "extension", "shop/fx_cron", in); got.State != task.Done {
		t.Fatalf("install: %s %+v", got.State, got.Error)
	}
	if strings.Join(c.cp.calls, ",") != "grants fx_cron" {
		t.Errorf("the grants were not checked once: %v", c.cp.calls)
	}
	// a check that cannot be made, or a grant that cannot be made, fails the step
	c2 := cronLikeCluster(t, "shop")
	c2.ext.ensureErr = extErr(problem.ServerRequirementMissing, "the grant of fx_cron is missing and cannot be made (SQLSTATE KE004)")
	c2.leader().clusterExtOverride = mapOnlyExt{c2.ext, "a"}
	in, _ = c2.install1(t, "fx_cron", "1.0")
	if got := c2.run(t, KindExtensionInstall, "extension", "shop/fx_cron", in); got.State != task.Failed {
		t.Errorf("a grant that cannot be made: %s", got.State)
	}
	// a removal makes no grant
	c3 := cronLikeCluster(t, "shop")
	c3.install("fx_cron", "1.0")
	c3.leader().clusterExtOverride = mapOnlyExt{c3.ext, "a"}
	rm, err := c3.leader().PrepareRemoveExtension(context.Background(), "admin", "shop", "fx_cron")
	if err != nil {
		t.Fatal(err)
	}
	c3.run(t, KindExtensionRemove, "extension", "shop/fx_cron", rm)
	if len(c3.cp.calls) != 0 {
		t.Errorf("a removal checked the grants: %v", c3.cp.calls)
	}
}

// grantSide is the grant check of one server: it keeps what it did and whether the grant holds.
type grantSide struct {
	mapOnlyExt
	server string
	st     *grantState
}

type grantState struct {
	has bool
	log []string
}

func (g grantSide) EnsureGrants(_ context.Context, _, name string) error {
	g.st.log = append(g.st.log, "check "+g.server)
	if !g.st.has {
		g.st.log = append(g.st.log, "grant "+g.server)
		g.st.has = true
	}
	return nil
}

// readBackDown is a fan-out that cannot reach one server for the read back only.
type readBackDown struct {
	Fanout
	server string
}

func (d readBackDown) Apply(ctx context.Context, server, kind string, params any) error {
	if kind == ApplyExtensionReadBack && server == d.server {
		return fmt.Errorf("server %s: %w", server, peerclient.ErrUnreachable)
	}
	return d.Fanout.Apply(ctx, server, kind, params)
}

// The grants of an install are checked on the server that holds the extension, the primary of the map group, wherever the task runs (the fourth review): a
// failover or a switchover that moved the map group does not make the install fail, the check goes to that server, and only a server that cannot be reached fails it.
func TestInstallReadBackChecksTheGrantsOnThePrimaryOfTheMapGroup(t *testing.T) {
	save := postInstallGrants
	postInstallGrants = map[string][]postGrant{"fx_cron": {{check: "SELECT true", stmt: "SELECT 1"}}}
	defer func() { postInstallGrants = save }()
	for _, tc := range []struct {
		name    string
		primary string // the server of the map group; the task runs on a
		has     bool
		down    bool
		want    string // the calls of the check, in order
		fails   bool
	}{
		{name: "the leader is the primary", primary: "a", has: false, want: "check a,grant a"},
		{name: "the leader is not the primary, the grant holds", primary: "b", has: true, want: "check b"},
		{name: "the leader is not the primary, the grant is missing", primary: "b", has: false, want: "check b,grant b"},
		{name: "the primary cannot be reached", primary: "b", has: true, down: true, want: "", fails: true},
	} {
		c := cronLikeCluster(t, "shop")
		topo := fakeTopology{ins: []extregistry.Instance{{Server: tc.primary, ID: 1, Role: "primary", Group: 0}, {Server: "z", ID: 2, Role: "primary", Group: 1}}}
		st := &grantState{has: tc.has}
		oldWait := grantServerWait
		grantServerWait = 50 * time.Millisecond
		defer func() { grantServerWait = oldWait }()
		for id, o := range c.ops {
			o.preloadTopologyOverride = topo
			o.clusterExtOverride = grantSide{mapOnlyExt{c.ext, tc.primary}, id, st}
		}
		if tc.down {
			c.leader().Fanout = readBackDown{c.leader().Fanout, "b"}
		}
		in, err := c.install1(t, "fx_cron", "1.0")
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		got := c.run(t, KindExtensionInstall, "extension", "shop/fx_cron", in)
		if tc.fails {
			if got.State != task.Failed || !strings.Contains(fmt.Sprint(got.Error), "server b") || !strings.Contains(fmt.Sprint(got.Error), "grants of fx_cron") || !strings.Contains(fmt.Sprint(got.Error), "did not answer") {
				t.Errorf("%s: the install ended %s %+v", tc.name, got.State, got.Error)
			}
		} else if got.State != task.Done {
			t.Errorf("%s: the install ended %s %+v", tc.name, got.State, got.Error)
		}
		if g := strings.Join(st.log, ","); g != tc.want {
			t.Errorf("%s: the grants were handled as %q, want %q", tc.name, g, tc.want)
		}
	}
}
