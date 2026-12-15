// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
)

func TestOwnTargetVersionAndUpdateAvailable(t *testing.T) {
	g := gathered{states: []extServerState{
		{Server: "a", Reachable: true, Available: map[string]string{"kingres_shard": "0.13"}, Installed: map[string]extInstalled{"kingres_shard": {Version: "0.12", Schema: "kingres"}}},
		{Server: "b", Reachable: true, Available: map[string]string{"kingres_shard": "0.12"}, Installed: map[string]extInstalled{"kingres_shard": {Version: "0.12", Schema: "kingres"}}},
		{Server: "c", Reachable: false},
	}}
	if got := ownTargetVersion(g, "kingres_shard"); got != "0.13" {
		t.Fatalf("target %q", got)
	}
	if got := ownTargetVersion(g, "kingres_ledger"); got != "" {
		t.Fatalf("no package: %q", got)
	}
}

func TestOwnExtensionUpdateAvailableAndPrepared(t *testing.T) {
	c := newExtCluster(t, "a", "b")
	for _, id := range []string{"a", "b"} {
		s := c.cp.states[id]
		if s.Available == nil {
			s.Available = map[string]string{}
		}
		s.Available["kingres_shard"] = "0.13"
		s.Installed["kingres_shard"] = extInstalled{Version: "0.12", Schema: "kingres"}
	}
	o := c.leader()
	list, err := o.ListDatabaseExtensions(context.Background(), "shop")
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, d := range list.Items {
		if d.Name == "kingres_shard" {
			found = true
			if !d.UpdateAvailable || d.TargetVersion == nil || *d.TargetVersion != "0.13" {
				t.Fatalf("%+v", d)
			}
		}
	}
	if !found {
		t.Fatal("kingres_shard not listed")
	}
	in, err := o.PrepareUpdateExtension(context.Background(), "admin", "shop", "kingres_shard", api.UpdateExtensionRequest{Version: "0.13"})
	if err != nil {
		t.Fatal(err)
	}
	if p := in.(extTaskParams); !p.Own || len(p.Servers) != 2 {
		t.Fatalf("%+v", p)
	}
	if _, err := o.PrepareUpdateExtension(context.Background(), "admin", "shop", "kingres_shard", api.UpdateExtensionRequest{Version: "0.11"}); err == nil {
		t.Fatal("another version than the package must be refused")
	}
}

func TestSettingProblemNamesTheReason(t *testing.T) {
	err := settingProblem("Sharding could not be switched on for database w", errors.New("making kingres_shard in database w on server n3: group 2 has no primary node"))
	var p *problem.Problem
	if !errors.As(err, &p) || p.Code == problem.ServiceUnavailable || !strings.Contains(p.Detail, "group 2 has no primary node") {
		t.Fatalf("%v", err)
	}
}
