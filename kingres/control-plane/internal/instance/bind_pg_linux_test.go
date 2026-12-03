// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build linux

package instance_test

import (
	"context"
	"net"
	"strconv"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
)

// A real postmaster that cannot bind its port (another program holds it) is seen as a port clash, although the logging
// collector, which every managed instance runs, takes the error away from the startup log. Then, with the port free
// again, the same instance starts.
func TestARealPostmasterThatCannotBindItsPortIsAPortClash(t *testing.T) {
	m, _ := realManager(t)
	port := pgtest.FreePort(t)
	held, err := net.Listen("tcp", ":"+strconv.Itoa(port))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = held.Close() }()
	ctx := context.Background()
	hba := []instance.HBARule{{Type: "host", Databases: []string{"all"}, Users: []string{"all"}, Address: "127.0.0.0/8", Method: "scram-sha-256"}}
	if err := m.Init(ctx, instance.Spec{ID: 1, SuperuserPassword: pgtest.Password, HBA: hba,
		Settings: instance.ManagedSettings{Port: port, ListenAddresses: "127.0.0.1", MaxConnections: 50}}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Stop(context.Background(), 1) })
	err = m.Start(ctx, 1)
	if err == nil {
		t.Fatal("the start worked on a port that is held")
	}
	if !instance.IsPortInUse(err) {
		t.Fatalf("a bind failure is not seen as a port clash: %v", err)
	}
	if !strings.Contains(err.Error(), "Address already in use") {
		t.Errorf("the reason is in the error: %v", err)
	}
	_ = held.Close()
	if err := m.Start(ctx, 1); err != nil {
		t.Fatalf("the start after the port is free: %v", err)
	}
	// An earlier bind error stays in the log file but is not the reason of a failure now.
	if err := m.Stop(ctx, 1); err != nil {
		t.Fatal(err)
	}
}
