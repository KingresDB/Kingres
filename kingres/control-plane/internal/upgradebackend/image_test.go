// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package upgradebackend

import (
	"context"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clusterupgrade"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/upgradepeer"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/upgradesvc"
)

// imageRemote is a remote whose servers all run from the container image under the operator, as the agents of a Kubernetes cluster say it.
func imageRemote(ids ...string) *remote {
	r := newRemote(ids...)
	for _, s := range r.servers {
		s.status = upgradepeer.StatusResult{Platform: "deb-amd64", FromImage: true, Orchestrator: "kubernetes", ImageRun: true, Installed: "",
			Space: upgradepeer.Space{FreeData: 100 << 30, DataBytes: 1 << 30}}
	}
	return r
}

func TestTheVariantIsReadFromWhatTheServersSay(t *testing.T) {
	read := func(img ...bool) []serverRead {
		var out []serverRead
		for _, b := range img {
			out = append(out, serverRead{m: Member{Reachable: true}, status: upgradepeer.StatusResult{FromImage: b}})
		}
		return out
	}
	for _, c := range []struct {
		name string
		in   []serverRead
		want string
	}{
		{"all images", read(true, true), upgradesvc.VariantImage},
		{"all packages", read(false, false), upgradesvc.VariantPackages},
		{"a mix", read(true, false), upgradesvc.VariantMixed},
		{"none answered", nil, upgradesvc.VariantPackages},
	} {
		if got := variantOf(c.in); got != c.want {
			t.Errorf("%s: %s", c.name, got)
		}
	}
	// a server that does not answer is not counted: P1 blocks it, and it must not turn an image cluster into a mixed one
	rs := append(read(true), serverRead{m: Member{Reachable: false}})
	if got := variantOf(rs); got != upgradesvc.VariantImage {
		t.Errorf("an absent server changed the variant: %s", got)
	}
}

func TestTheFactsOfAnImageClusterNeedNoStoreAndNoHelper(t *testing.T) {
	f := newFx(t)
	f.install()
	ctx := context.Background()
	_ = f.repo.PutRelease(ctx, upgradesvc.ReleaseRec{Version: "0.3.0", Source: "github", Stored: true, Verified: true})
	r := imageRemote("10.0.0.1", "10.0.0.2", "10.0.0.3")
	o := &observer{facts: healthyFacts()}
	o.facts.Groups = []upgradesvc.GroupFacts{{ID: 1, SynchronousCommit: true, StandbyInSync: true, HasSynchronousStandby: true}}
	p := newPlanner(f, threeMembers(), o, r)
	facts, err := p.Facts(ctx, "0.3.0", upgradesvc.DriverOperator)
	if err != nil {
		t.Fatal(err)
	}
	if facts.Variant != upgradesvc.VariantImage || facts.Driver != upgradesvc.DriverOperator {
		t.Fatalf("%s %s", facts.Variant, facts.Driver)
	}
	for _, s := range facts.Servers {
		if !s.FromImage || s.Orchestrator != "kubernetes" || !s.ImageRun {
			t.Errorf("%+v", s)
		}
	}
	if r.count("verify") != 0 {
		t.Errorf("the package manager's dry run was asked of an image: %d", r.count("verify"))
	}
	pf, err := p.Preflight(ctx, "0.3.0", upgradesvc.DriverOperator)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range pf.Checks {
		if (c.ID == "P2" || c.ID == "P3" || c.ID == "P8") && c.Status == clusterupgrade.CheckBlocked {
			t.Errorf("%s is blocked for an image cluster started by the operator: %s", c.ID, c.Reason)
		}
	}
	// the console's start of the same cluster is refused at P3, with the way out
	pf, _ = p.Preflight(ctx, "0.3.0", upgradesvc.DriverConsole)
	if pf.Startable {
		t.Error("the console may start the upgrade of an image cluster")
	}
	for _, c := range pf.Checks {
		if c.ID == "P3" && (c.Status != clusterupgrade.CheckBlocked || !strings.Contains(c.Reason, "change the resource")) {
			t.Errorf("P3: %+v", c)
		}
	}
}

func TestTheInputOfAnImageRunHasNoFilesAndCarriesTheApproval(t *testing.T) {
	f := newFx(t)
	f.install()
	ctx := context.Background()
	_ = f.repo.PutRelease(ctx, upgradesvc.ReleaseRec{Version: "0.3.0", Source: "github", Stored: true, Verified: true})
	r := imageRemote("10.0.0.1", "10.0.0.2", "10.0.0.3")
	p := newPlanner(f, threeMembers(), &observer{facts: healthyFacts()}, r)
	digest := "sha256:" + strings.Repeat("c", 64)
	in, err := p.BuildInput(ctx, upgradesvc.StartRequest{Version: "0.3.0", Confirm: "0.3.0", ConfirmBackup: true, Driver: upgradesvc.DriverOperator, ApprovedBy: "alice", ImageDigest: digest})
	if err != nil {
		t.Fatal(err)
	}
	if !in.IsImage() || in.Driver != "operator" || in.ApprovedBy != "alice" || in.ImageDigest != digest {
		t.Errorf("%+v", in)
	}
	if len(in.Servers) != 3 || in.Servers[2].ID != "10.0.0.2" { // the leader of threeMembers is 10.0.0.2: its server is last
		t.Errorf("%+v", in.Servers)
	}
	for _, s := range in.Servers {
		if s.Platform != "" || len(s.Files) != 0 {
			t.Errorf("an image has no platform and no files: %+v", s)
		}
	}
	fi, err := p.FetchInput(ctx, "0.3.0")
	if err != nil {
		t.Fatal(err)
	}
	if fi.Variant != clusterupgrade.VariantImage || len(fi.Servers) != 3 || fi.Validate() != nil {
		t.Errorf("%+v %v", fi, fi.Validate())
	}
	if got := platformsOf(fi.Servers); len(got) != 0 {
		t.Errorf("an image fetch asks for the packages of %v", got)
	}
}

// The first step of an image run asks the preflight again, as the operator's start.
func TestTheImageRunAsksThePreflightAboutTheOperator(t *testing.T) {
	if driverOf(clusterupgrade.Input{Variant: clusterupgrade.VariantImage}) != upgradesvc.DriverOperator || driverOf(clusterupgrade.Input{}) != upgradesvc.DriverConsole {
		t.Error("driverOf")
	}
}
