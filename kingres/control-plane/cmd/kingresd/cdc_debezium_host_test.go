// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"net/netip"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/transferconn"
)

// The runner of a Debezium kind resolves the host name itself, so the address rule is applied each time it is given the stored login: a name that now points to the metadata
// service of the cloud host, the loopback or the cluster is refused, and a public one is let by.
func TestTheHostOfADebeziumSourceIsCheckedWhenTheRunnerIsGivenTheLogin(t *testing.T) {
	answers := map[string]string{"moved.example.org": "169.254.169.254", "inside.example.org": "10.1.1.1", "db.example.org": "203.0.113.5"}
	g := &transferconn.Guard{
		Resolve: func(_ context.Context, h string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr(answers[h])}, nil
		},
		ClusterAddrs: func(context.Context) ([]netip.Addr, error) { return []netip.Addr{netip.MustParseAddr("10.1.1.1")}, nil },
		LocalAddrs:   func() ([]netip.Addr, error) { return nil, nil },
	}
	d := &cdcDialers{guard: g}
	for _, host := range []string{"moved.example.org", "inside.example.org", "127.0.0.1"} {
		err := d.checkSourceHost(context.Background(), host)
		if err == nil || !strings.Contains(err.Error(), "does not connect") {
			t.Errorf("%s: %v", host, err)
		}
	}
	if err := d.checkSourceHost(context.Background(), "db.example.org"); err != nil {
		t.Errorf("a public address was refused: %v", err)
	}
}

func TestAResumeStartsTheConnectorInRecoveryMode(t *testing.T) {
	if got := startSnapshotMode(nil); got != "initial" {
		t.Errorf("no token: %s", got)
	}
	if got := startSnapshotMode([]byte{}); got != "initial" {
		t.Errorf("empty token: %s", got)
	}
	if got := startSnapshotMode([]byte(`{"file":"x"}`)); got != "recovery" {
		t.Errorf("with a token: %s", got)
	}
}
