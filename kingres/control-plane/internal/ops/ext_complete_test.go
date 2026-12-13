// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// Issue 79: an extension that was made with SQL on some servers (pg_restore) is completed by the install, never refused as already installed.

func (c *extCluster) installOn(server, name, version, schema string) {
	c.cp.states[server].Installed[name] = extInstalled{Version: version, Schema: schema}
}

func TestInstallCompletesAPartialExtension(t *testing.T) {
	c := newExtCluster(t, "a", "b", "c")
	c.installOn("b", "fx_pure", "9.9", "ext")
	in, err := c.install1(t, "fx_pure", "")
	if err != nil {
		t.Fatalf("the install of a partial extension is refused: %v", err)
	}
	p, ok := in.(extTaskParams)
	if !ok || p.Version != "9.9" || p.Schema != "ext" {
		t.Fatalf("the task makes %+v, want the existing version 9.9 in schema ext", in)
	}
	got := c.run(t, KindExtensionInstall, "extension", "shop/fx_pure", in)
	if got.State != task.Done {
		t.Fatalf("%s %+v", got.State, got.Error)
	}
	for id, s := range c.cp.states {
		if s.Installed["fx_pure"].Version != "9.9" {
			t.Errorf("server %s has %+v", id, s.Installed["fx_pure"])
		}
	}
}

func TestPlanOfAPartialExtensionAllowsTheSwitch(t *testing.T) {
	c := newExtCluster(t, "a", "b")
	c.installOn("a", "fx_pure", "9.9", "public")
	p := plan(t, c, "fx_pure", "on")
	if !p.Allowed || len(p.Blockers) != 0 {
		t.Fatalf("blockers %s", blockerCodes(p.Blockers))
	}
	if p.Version == nil || *p.Version != "9.9" {
		t.Errorf("the plan says version %v, want the existing 9.9", p.Version)
	}
}

// An extension on every server is still refused, and the blocker names the servers that have it: a blocker that counts no server must not be the reason.
func TestAlreadyInstalledNamesTheServers(t *testing.T) {
	c := newExtCluster(t, "a", "b")
	c.install("fx_pure", "1.0")
	p := plan(t, c, "fx_pure", "on")
	if p.Allowed || len(p.Blockers) != 1 || p.Blockers[0].Code != blkInstalled || p.Blockers[0].Count != 2 || strings.Join(p.Blockers[0].Objects, ",") != "a,b" {
		t.Fatalf("blockers %+v", p.Blockers)
	}
	_, err := c.install1(t, "fx_pure", "")
	wantCode(t, err, problem.AlreadyExists)
}

func TestNoBlockerOfTheServersBasisCountsZeroServers(t *testing.T) {
	for _, setup := range []func(c *extCluster){
		func(c *extCluster) {},
		func(c *extCluster) { c.install("fx_pure", "1.0") },
		func(c *extCluster) { c.installOn("a", "fx_pure", "1.0", "public") },
		func(c *extCluster) { c.installOn("a", "fx_pure", "7.7", "public") },
	} {
		c := newExtCluster(t, "a", "b")
		setup(c)
		for _, b := range plan(t, c, "fx_pure", "on").Blockers {
			if b.Code == blkInstalled && b.Count == 0 {
				t.Errorf("blocker %+v counts no server", b)
			}
		}
	}
}

func TestPartialExtensionRefusals(t *testing.T) {
	cases := []struct {
		name    string
		setup   func(c *extCluster)
		version string
		schema  string
		want    string
	}{
		{"the servers that have it differ in version", func(c *extCluster) {
			c.installOn("a", "fx_pure", "1.0", "public")
			c.installOn("b", "fx_pure", "9.9", "public")
		}, "", "", blkVersionDiffer},
		{"the servers that have it differ in schema", func(c *extCluster) {
			c.installOn("a", "fx_pure", "1.0", "public")
			c.installOn("b", "fx_pure", "1.0", "ext")
		}, "", "", blkVersionDiffer},
		{"the existing version is not one the registry lists", func(c *extCluster) { c.installOn("a", "fx_pure", "7.7", "public") }, "", "", blkNotListed},
		{"the request names another version", func(c *extCluster) { c.installOn("a", "fx_pure", "1.0", "public") }, "9.9", "", blkVersionDiffer},
		{"the request names another schema", func(c *extCluster) { c.installOn("a", "fx_pure", "1.0", "public") }, "", "ext", blkVersionDiffer},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := newExtCluster(t, "a", "b", "c")
			tc.setup(c)
			p, err := c.leader().PlanSwitch(context.Background(), "shop", "fx_pure", api.ExtensionSwitchPlanRequest{State: "on", Version: tc.version, Schema: tc.schema})
			if err != nil {
				t.Fatal(err)
			}
			if p.Allowed || !strings.Contains(blockerCodes(p.Blockers), tc.want) {
				t.Fatalf("allowed %v, blockers %s", p.Allowed, blockerCodes(p.Blockers))
			}
			for _, b := range p.Blockers {
				if b.Reason == "" || b.Remedy == "" {
					t.Errorf("blocker %+v has no reason or remedy", b)
				}
			}
			_, err = c.leader().PrepareInstallExtension(context.Background(), "admin", "shop", api.InstallExtensionRequest{Name: "fx_pure", Version: tc.version, Schema: tc.schema})
			if err == nil {
				t.Error("the install is not refused")
			}
		})
	}
}

// The update of an extension that is on some servers only is not an install: it keeps asking for its own version.
func TestUpdateOfAPartialExtensionIsNotTurnedIntoAnInstall(t *testing.T) {
	c := newExtCluster(t, "a", "b")
	c.installOn("a", "fx_pure", "1.0", "public")
	in, err := c.leader().PrepareUpdateExtension(context.Background(), "admin", "shop", "fx_pure", api.UpdateExtensionRequest{Version: "9.9"})
	if err != nil {
		t.Fatal(err)
	}
	if p := in.(extTaskParams); p.Version != "9.9" {
		t.Errorf("the update names %s", p.Version)
	}
}

// Issue 78: an extension of KingresDB is not switched by the registry; the plan says so, and names the way when it is missing on a server.
func TestOwnExtensionPlan(t *testing.T) {
	c := newExtCluster(t, "a", "b")
	delete(c.cp.states["b"].Installed, "kingres_shard")
	p := plan(t, c, "kingres_shard", "on")
	if p.Allowed || len(p.Blockers) != 1 || p.Blockers[0].Code != blkRefused || !strings.Contains(p.Blockers[0].Remedy, "sharding") {
		t.Fatalf("blockers %+v", p.Blockers)
	}
	c.cp.states["b"].Installed["kingres_shard"] = extInstalled{Version: "0.8", Schema: "kingres"}
	p = plan(t, c, "kingres_shard", "on")
	if len(p.Blockers) != 1 || p.Blockers[0].Code != blkInstalled || p.Blockers[0].Count != 2 {
		t.Fatalf("blockers %+v", p.Blockers)
	}
}

func TestAlertOfAMissingExtensionSaysWhatToDo(t *testing.T) {
	c := newExtCluster(t, "a", "b")
	c.installOn("a", "fx_pure", "1.0", "public")
	delete(c.cp.states["b"].Installed, "kingres_shard")
	g := c.leader().gather(context.Background(), "shop", nil)
	if h := extHint("kingres_shard", false, g); !strings.Contains(h, "sharding") {
		t.Errorf("hint %q", h)
	}
	if h := extHint("fx_pure", true, g); !strings.Contains(h, "Install it again") {
		t.Errorf("hint %q", h)
	}
	if h := extHint("fx_files", true, g); h != "" {
		t.Errorf("hint %q for an extension that no server has", h)
	}
}
