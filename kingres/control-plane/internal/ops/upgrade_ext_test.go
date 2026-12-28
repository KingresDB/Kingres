// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
)

// orderedExt records every update in one list, in the order of the calls, whichever server makes it.
type orderedExt struct {
	*fakeExt
	server string
	log    *[]string
	mu     *sync.Mutex
}

func (o orderedExt) Install(ctx context.Context, db, ext string) error {
	o.mu.Lock()
	*o.log = append(*o.log, o.server+":"+ext)
	o.mu.Unlock()
	return o.fakeExt.Install(ctx, db, ext)
}

// All five extensions of the project are updated in each database on every server, in the order of the guide, each through its own path (the ledger through the ledger operation,
// the others through the update path of the extension steps); an extension that a database does not have is left alone and not created.
func TestUpgradeExtensionsUpdatesEveryDatabaseOnEveryServer(t *testing.T) {
	c := newFakeCluster("a", "b", "c")
	var log []string
	var mu sync.Mutex
	var ledger []string
	for _, id := range c.ids {
		fe := c.ext[id]
		for _, e := range UpgradeExtensionOrder {
			fe.available[e], fe.installed[e] = "0.3", "0.2"
		}
		delete(fe.installed, ExtColumnar) // not installed: must stay so
		c.ops[id].extBackendOverride = orderedExt{fakeExt: fe, server: id, log: &log, mu: &mu}
		server := id
		c.ops[id].ledgerUpgradeOverride = func(_ context.Context, db string) error {
			mu.Lock()
			ledger = append(ledger, server+":"+db)
			log = append(log, server+":"+ExtLedger)
			mu.Unlock()
			fe.mu.Lock()
			fe.installed[ExtLedger] = fe.available[ExtLedger]
			fe.mu.Unlock()
			return nil
		}
	}
	ctx := context.Background()
	if err := c.ops["a"].UpgradeExtensions(ctx, []string{"shop"}, UpgradeExtensionOrder); err != nil {
		t.Fatal(err)
	}
	for _, id := range c.ids {
		for _, e := range []string{ExtShard, ExtTimepart, ExtSketch, ExtLedger} {
			if c.ext[id].installed[e] != "0.3" {
				t.Errorf("server %s: %s is %q", id, e, c.ext[id].installed[e])
			}
		}
		if _, there := c.ext[id].installed[ExtColumnar]; there {
			t.Errorf("server %s: an extension that the database does not have was created", id)
		}
	}
	// the order is the order of the calls, not a constant: every call of an extension comes before every call of the next
	pos := map[string]int{}
	for i, l := range log {
		_, ext, _ := strings.Cut(l, ":")
		if _, ok := pos[ext]; !ok {
			pos[ext] = i
		}
		for _, later := range UpgradeExtensionOrder[indexOf(UpgradeExtensionOrder, ext)+1:] {
			if p, ok := pos[later]; ok && p < i {
				t.Fatalf("%s was updated after %s began: %v", ext, later, log)
			}
		}
	}
	if len(ledger) != 3 {
		t.Errorf("the ledger operation ran on %v", ledger)
	}
	// a second run changes nothing and fails nowhere
	if err := c.ops["a"].UpgradeExtensions(ctx, []string{"shop"}, UpgradeExtensionOrder); err != nil {
		t.Errorf("a second run: %v", err)
	}
	// a server that is down: its error is named, the others are updated
	for _, id := range c.ids {
		c.ext[id].installed[ExtShard], c.ext[id].installed[ExtLedger] = "0.2", "0.2"
	}
	c.down["b"] = true
	err := c.ops["a"].UpgradeExtensions(ctx, []string{"shop"}, UpgradeExtensionOrder)
	if err == nil || !strings.Contains(err.Error(), "b:") {
		t.Fatalf("the error should name server b: %v", err)
	}
	if c.ext["a"].installed[ExtShard] != "0.3" || c.ext["c"].installed[ExtLedger] != "0.3" || c.ext["b"].installed[ExtShard] != "0.2" {
		t.Errorf("versions: a %v, b %v, c %v", c.ext["a"].installed, c.ext["b"].installed, c.ext["c"].installed)
	}
	// the list of the servers cannot be read: the step fails, it does not update this server only and succeed
	c.down["b"] = false
	fan := c.ops["a"].Fanout
	c.ops["a"].Fanout = listFanout{err: errors.New("no quorum")}
	if err := c.ops["a"].UpgradeExtensions(ctx, []string{"shop"}, UpgradeExtensionOrder); err == nil || !strings.Contains(err.Error(), "cannot be listed") {
		t.Errorf("a list of servers that cannot be read: %v", err)
	}
	c.ops["a"].Fanout = fan
	// an extension that is not of the project is refused on the receiving side
	if err := c.ops["a"].extUpgradeLocal(ctx, extensionOp{Database: "shop", Extension: "pg_stat_statements"}); err == nil {
		t.Error("an extension of PostgreSQL was handled by the upgrade path")
	}
}

func indexOf(l []string, s string) int {
	for i, x := range l {
		if x == s {
			return i
		}
	}
	return len(l) - 1
}

// The restore point of the upgrade is taken in the system database, which has the sharding extension; the override of the tests is still honoured.
func TestTheRestorePointOfTheUpgradeIsTakenInTheSystemDatabase(t *testing.T) {
	if UpgradeRestorePointDatabase != "kingres_system" {
		t.Errorf("the restore point is taken in %q", UpgradeRestorePointDatabase)
	}
	rec := &recordingClusterExt{}
	o := &Ops{clusterExtOverride: rec}
	if got, err := o.UpgradeRestorePoint(context.Background(), "upgrade-0_3_0"); err != nil || got != "upgrade-0_3_0" || rec.name != "upgrade-0_3_0" {
		t.Errorf("%q %v %q", got, err, rec.name)
	}
}

type recordingClusterExt struct{ name string }

func (r *recordingClusterExt) Available(context.Context, string) (bool, error) { return true, nil }
func (r *recordingClusterExt) SwitchOn(context.Context, string, string, string, string) error {
	return nil
}
func (r *recordingClusterExt) Update(context.Context, string, string, string) error { return nil }
func (r *recordingClusterExt) SwitchOff(context.Context, string, string) error      { return nil }
func (r *recordingClusterExt) EnsureGrants(context.Context, string, string) error   { return nil }
func (r *recordingClusterExt) RestorePoint(_ context.Context, name string) (string, error) {
	r.name = name
	return name, nil
}
