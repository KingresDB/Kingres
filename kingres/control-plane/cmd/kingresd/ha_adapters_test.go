// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

// The pieces that join the lease manager to this server (ADR 0091), tested as they are wired: a fake in the manager's own tests would hide
// a mistake here.

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clock"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/config"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/failover/journal"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/lease"
)

func standbySignal(t *testing.T, d *haDeps, id int) {
	t.Helper()
	dd, err := d.Svc.Manager().DataDir(id)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dd, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dd, "standby.signal"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestUnpromotedDirectories(t *testing.T) {
	svc, data := epochService(t, map[int]instance.Role{1: primaryRole(0, 3), 2: primaryRole(1, 4)})
	d := &haDeps{Svc: svc, Cfg: config.Config{DataDir: data}}
	standbySignal(t, d, 2)
	u := unpromotedDirs{d}
	if got := u.Unpromoted(); !slices.Equal(got, []lease.Unpromoted{{ID: 2, Group: 1}}) {
		t.Fatalf("unpromoted %v", got)
	}
	also := unpromotedInstances(svc)
	if len(also(1)) != 1 || len(also(0)) != 0 {
		t.Fatalf("instances a fence also stops: group 1 %v, group 0 %v", also(1), also(0))
	}
	if !u.StandbySignal(2) || u.StandbySignal(1) {
		t.Fatal("standby.signal")
	}
	if err := u.MakeStandby(2); err != nil {
		t.Fatal(err)
	}
	role, _, err := svc.Manager().RoleOf(2)
	if err != nil || role.Role != instance.RoleStandby || role.Epoch != 0 || role.Group != 1 {
		t.Fatalf("%+v %v", role, err)
	}
	if len(u.Unpromoted()) != 0 || len(also(1)) != 0 {
		t.Fatal("still unpromoted")
	}
}

func TestBusyWhileTheMapGroupIsPromoted(t *testing.T) {
	data := tempDir(t)
	u := unpromotedDirs{&haDeps{Cfg: config.Config{DataDir: data}}}
	if u.Busy(0) || u.Busy(1) {
		t.Fatal("busy with no journal")
	}
	js, err := journal.Open(filepath.Join(data, "failover"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.Begin("run", "old", 1, "manual", "admin", false); err != nil {
		t.Fatal(err)
	}
	if !u.Busy(0) || u.Busy(1) {
		t.Fatal("a bootstrap in the journal")
	}
	if err := os.WriteFile(filepath.Join(data, "failover", journal.FileName), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !u.Busy(0) {
		t.Fatal("a journal that cannot be read must count as busy")
	}
}

func TestActivationNeedsEveryMember(t *testing.T) {
	ep := newEpochPeers("a", func(_ context.Context, s string) (bool, error) { return s == "b", nil })
	members := []string{"a", "b", "c"}
	on := true
	activate, waits := activationRule(func(int32) bool { return on }, ep, func() []string { return members })
	ep.look(context.Background(), members)
	if activate(1) || !slices.Equal(waits(), []string{"c"}) {
		t.Fatalf("activated with %v waiting", waits())
	}
	members = []string{"a", "b"}
	if !activate(1) || len(waits()) != 0 {
		t.Fatal("not activated")
	}
	on = false
	if activate(1) {
		t.Fatal("a group without a standby was activated")
	}
}

// The handler of the rollback passes the servers that were seen to be standbys on to the lease manager, which then claims above an epoch
// that one of them took.
func TestResumeHandlerGivesTheEpochBack(t *testing.T) {
	for _, c := range []struct {
		body  string
		claim bool
	}{
		{`{"group":1,"expectedTerm":-1,"unpromoted":["b"],"provenEpoch":2,"provenOwner":"b"}`, true},
		{`{"group":1,"expectedTerm":-1,"unpromoted":["b"]}`, false}, // no epoch is named: nothing is claimed above this directory's
		{`{"group":1,"expectedTerm":-1,"unpromoted":["b"],"provenEpoch":1,"provenOwner":"b"}`, false},
		{`{"group":1,"expectedTerm":-1}`, false},
		{`{"group":1,"expectedTerm":-1,"unpromoted":["c"]}`, false},
	} {
		dir := tempDir(t)
		g, err := lease.NewGrantor(clock.NewReal(), time.Second, dir)
		if err != nil {
			t.Fatal(err)
		}
		if err := g.Learn([]lease.GroupRecord{{Group: 1, Epoch: 2, Owner: "b"}}, []string{"a"}); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "topology.json"), []byte(`{"members":["a"]}`), 0o600); err != nil {
			t.Fatal(err)
		}
		m, err := lease.New(lease.Config{Self: "a", Clock: clock.NewReal(), Duration: 10 * time.Second, Renew: time.Second, Margin: time.Second, Grantor: g,
			Dir: dir, Epoch: func(int32) int64 { return 1 }})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := handleFailoverResume(context.Background(), &haDeps{LeaseMgr: m}, []byte(c.body)); (err == nil) != c.claim {
			// a hold whose epoch is not taken back stays, and the caller is told
			t.Fatal(c.body, err)
		}
		_, serr := os.Stat(lease.MarkerPath(dir, "claimepoch", 1))
		if (serr == nil) != c.claim {
			t.Errorf("%s: claim written %v, want %v", c.body, serr == nil, c.claim)
		}
	}
}
