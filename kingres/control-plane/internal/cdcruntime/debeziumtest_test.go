// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcruntime

import (
	"context"
	"errors"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcframe"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcstore"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
)

func dbzServer(id string, pkg, socket bool, driverKinds ...string) api.CdcServer {
	sv := api.CdcServer{ServerID: id, Runners: []int64{}}
	if pkg {
		v := "0.5.3+pg18-1"
		sv.PackageVersion = &v
	}
	if socket {
		s := "/run/kingres-cdc/runner.sock"
		sv.Socket = &s
	}
	for _, k := range driverKinds {
		sv.Drivers = append(sv.Drivers, struct {
			Kind    string `json:"kind"`
			File    string `json:"file"`
			Version string `json:"version"`
			Digest  string `json:"digest"`
		}{Kind: k, File: k + ".jar", Digest: "d"})
	}
	return sv
}

func TestDebeziumSourceTest(t *testing.T) {
	probed := 0
	mk := func(servers []api.CdcServer, probe error) DebeziumTest {
		return DebeziumTest{
			Address: func(context.Context, string) error { return nil },
			Servers: func(context.Context) ([]api.CdcServer, error) { return servers, nil },
			Probe:   func(context.Context, cdcstore.Source) error { probed++; return probe },
		}
	}
	ctx := context.Background()
	// everything in place: ok, and the session was made
	got, err := mk([]api.CdcServer{dbzServer("s1", true, true, "mysql")}, nil).Test(ctx, cdcstore.Source{Kind: "mysql"})
	if err != nil || got.Code != "ok" || probed != 1 {
		t.Fatalf("%+v %v probed %d", got, err, probed)
	}
	// a server without the package or the driver or the socket: named, and the source is not touched
	probed = 0
	got, _ = mk([]api.CdcServer{dbzServer("s1", true, true, "oracle"), dbzServer("s2", false, true, "oracle")}, nil).Test(ctx, cdcstore.Source{Kind: "oracle"})
	if got.Code != "package" || probed != 0 {
		t.Fatalf("%+v probed %d", got, probed)
	}
	bad := false
	for _, c := range got.Checks {
		if c.Name == "package" && !c.OK && c.ServerID != nil && *c.ServerID == "s2" {
			bad = true
		}
	}
	if !bad {
		t.Fatalf("the failing server is not named: %+v", got.Checks)
	}
	got, _ = mk([]api.CdcServer{dbzServer("s1", true, true)}, nil).Test(ctx, cdcstore.Source{Kind: "db2"})
	if got.Code != "driver" {
		t.Fatalf("a kind that needs a driver: %+v", got)
	}
	got, _ = mk([]api.CdcServer{dbzServer("s1", true, true)}, nil).Test(ctx, cdcstore.Source{Kind: "sqlserver"})
	if got.Code != "ok" {
		t.Fatalf("a kind without a driver file: %+v", got)
	}
	got, _ = mk([]api.CdcServer{dbzServer("s1", true, false)}, nil).Test(ctx, cdcstore.Source{Kind: "sqlserver"})
	if got.Code != "runner" {
		t.Fatalf("no socket: %+v", got)
	}
	// the runner's error is the code
	got, _ = mk([]api.CdcServer{dbzServer("s1", true, true)}, &cdcframe.Error{Code: "source_login_failed"}).Test(ctx, cdcstore.Source{Kind: "mariadb"})
	if got.Code != "source_login_failed" || got.Checks[len(got.Checks)-1].Name != "source" {
		t.Fatalf("%+v", got)
	}
	got, _ = mk([]api.CdcServer{dbzServer("s1", true, true)}, errors.New("socket closed")).Test(ctx, cdcstore.Source{Kind: "mariadb"})
	if got.Code != "source" {
		t.Fatalf("%+v", got)
	}
	// the address rule fails first and the rest is still reported
	r := mk([]api.CdcServer{dbzServer("s1", true, true)}, nil)
	r.Address = func(context.Context, string) error { return errors.New("refused") }
	probed = 0
	if got, _ = r.Test(ctx, cdcstore.Source{Kind: "mariadb"}); got.Code != "address" || probed != 0 {
		t.Fatalf("%+v", got)
	}
	// a report that cannot be read is a 503, never a pass
	r.Servers = func(context.Context) ([]api.CdcServer, error) { return nil, errors.New("x") }
	_, err = r.Test(ctx, cdcstore.Source{Kind: "mariadb"})
	var p *problem.Problem
	if !errors.As(err, &p) || p.Code != problem.ServiceUnavailable {
		t.Fatalf("%v", err)
	}
}
