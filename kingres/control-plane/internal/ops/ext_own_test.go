// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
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

// A connection that fails (a restarting local instance) is the retryable 503; a real refusal of the setting stays a conflict.
func TestSettingProblemConnectionErrorsAreRetryable(t *testing.T) {
	for _, e := range []error{io.EOF, io.ErrUnexpectedEOF, &net.OpError{Op: "dial", Err: errors.New("connection refused")}, errors.New("closed pool")} {
		wrapped := fmt.Errorf("making kingres_shard: %w", e)
		err := settingProblem("Sharding could not be switched on", wrapped)
		var p *problem.Problem
		if errors.Is(e, io.EOF) || errors.Is(e, io.ErrUnexpectedEOF) || errors.As(e, new(net.Error)) {
			if !errors.As(err, &p) || p.Code != problem.ServiceUnavailable {
				t.Errorf("%v: %v", e, err)
			}
		} else if !errors.As(err, &p) || p.Code != problem.Conflict {
			t.Errorf("%v: %v", e, err)
		}
	}
}

// The update of an extension of KingresDB reaches every server that has it, also when the server that runs the step does not.
func TestStepExtUpdateOwnUpdatesServersThatHaveIt(t *testing.T) {
	c := newFakeCluster("a", "b")
	for _, id := range c.ids {
		c.ext[id].available[ExtShard] = "0.3"
	}
	c.ext["b"].installed[ExtShard] = "0.2"
	delete(c.ext["a"].installed, ExtShard)
	in, _ := json.Marshal(extTaskParams{Database: "shop", Name: ExtShard, Own: true})
	if err := c.ops["a"].stepExtUpdateOwn(context.Background(), &task.Env{Task: task.Task{Input: in}}); err != nil {
		t.Fatal(err)
	}
	if got := c.ext["b"].installed[ExtShard]; got != "0.3" {
		t.Fatalf("server b has %q", got)
	}
	if _, there := c.ext["a"].installed[ExtShard]; there {
		t.Fatal("the extension was created on a server that lacked it")
	}
}

// A rolling upgrade (the servers offer different default versions) is refused up front, by the name of the server, and no update is offered.
func TestOwnExtensionUpdateRefusesMixedPackages(t *testing.T) {
	c := newExtCluster(t, "a", "b")
	c.cp.states["a"].Available["kingres_shard"] = "0.13"
	c.cp.states["b"].Available["kingres_shard"] = "0.12"
	for _, id := range []string{"a", "b"} {
		c.cp.states[id].Installed["kingres_shard"] = extInstalled{Version: "0.12", Schema: "kingres"}
	}
	o := c.leader()
	_, err := o.PrepareUpdateExtension(context.Background(), "admin", "shop", "kingres_shard", api.UpdateExtensionRequest{Version: "0.13"})
	var p *problem.Problem
	if !errors.As(err, &p) || p.Code != problem.ExtensionVersionMismatch || !strings.Contains(p.Detail, "Server b") {
		t.Fatalf("%v", err)
	}
	list, err := o.ListDatabaseExtensions(context.Background(), "shop")
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range list.Items {
		if d.Name == "kingres_shard" && d.UpdateAvailable {
			t.Fatalf("an update is offered: %+v", d)
		}
	}
}
