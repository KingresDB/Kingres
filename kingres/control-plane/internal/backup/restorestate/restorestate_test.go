// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package restorestate

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestMarkerScopes(t *testing.T) {
	g := Marker{RestoreID: 3, Scope: ScopeGroup, GroupID: 2}
	c := Marker{RestoreID: 3, Scope: ScopeCluster}
	if !g.Holds(2) || g.Holds(1) {
		t.Fatal("a group scope holds its own group only: a failover of any other group goes on")
	}
	if !c.Holds(0) || !c.Holds(7) {
		t.Fatal("a cluster scope holds every group")
	}
}

func TestMarkerLifecycle(t *testing.T) {
	d := t.TempDir()
	if HoldsGroup(d, 1) {
		t.Fatal("no marker, no fence")
	}
	if err := WriteMarker(d, Marker{RestoreID: 5, Scope: ScopeGroup, GroupID: 1}); err != nil {
		t.Fatal(err)
	}
	if !HoldsGroup(d, 1) || HoldsGroup(d, 2) {
		t.Fatal("the marker holds group 1 only")
	}
	if err := WriteMarker(d, Marker{RestoreID: 5, Scope: ScopeGroup, GroupID: 1}); err != nil {
		t.Fatalf("the same restore writes its marker again: %v", err)
	}
	if err := WriteMarker(d, Marker{RestoreID: 6, Scope: ScopeCluster}); !errors.Is(err, ErrOtherRestore) {
		t.Fatalf("a second restore must not take the server: %v", err)
	}
	if err := RemoveMarker(d, 6); !errors.Is(err, ErrOtherRestore) {
		t.Fatalf("a restore removes only its own marker: %v", err)
	}
	if !HoldsGroup(d, 1) {
		t.Fatal("the marker of another restore was removed")
	}
	if err := RemoveMarker(d, 5); err != nil {
		t.Fatal(err)
	}
	if HoldsGroup(d, 1) {
		t.Fatal("the fence did not end")
	}
	if err := RemoveMarker(d, 5); err != nil {
		t.Fatalf("an absent marker is not an error: %v", err)
	}
}

func TestADamagedMarkerFencesEveryGroup(t *testing.T) {
	d := t.TempDir()
	if err := os.MkdirAll(dir(d), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(MarkerPath(d), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !HoldsGroup(d, 9) {
		t.Fatal("a marker that cannot be read must hold every group (a fence that a damaged file removes is no fence)")
	}
	if err := RemoveMarker(d, 1); err != nil {
		t.Fatalf("the restore that ends removes a broken marker of its server: %v", err)
	}
	if HoldsGroup(d, 9) {
		t.Fatal("the broken marker stayed")
	}
}

func TestJournalSequenceAndMirror(t *testing.T) {
	d, e := t.TempDir(), t.TempDir()
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	j := &Journal{RestoreID: 8, Kind: "instance", Executor: "s1"}
	j.Mark("stop", "", now)
	if err := WriteJournal(d, j, now); err != nil {
		t.Fatal(err)
	}
	j.Mark("restore", "backup X", now)
	j.MarkPromoted(4)
	j.MarkPromoted(4)
	if err := WriteJournal(d, j, now); err != nil {
		t.Fatal(err)
	}
	got, ok, err := ReadJournal(d)
	if err != nil || !ok || got.Seq != 2 || !got.Done("restore") || !got.IsPromoted(4) || len(got.Promoted) != 1 {
		t.Fatalf("%+v %v %v", got, ok, err)
	}
	if err := StoreMirror(e, got); err != nil {
		t.Fatal(err)
	}
	older := got
	older.Seq = 1
	if err := StoreMirror(e, older); !errors.Is(err, ErrOlderJournal) {
		t.Fatalf("a mirror never replaces a newer journal: %v", err)
	}
	other := got
	other.RestoreID = 9
	// the restore of the journal that is there still holds this server: the journal of another restore is refused
	if err := WriteMarker(e, Marker{RestoreID: 8, Scope: ScopeCluster}); err != nil {
		t.Fatal(err)
	}
	if err := StoreMirror(e, other); !errors.Is(err, ErrOtherRestore) {
		t.Fatalf("a mirror of another restore is refused while the first one holds the server: %v", err)
	}
	// it has ended (its marker is gone, the journal was kept): the next restore's journal takes its place
	if err := RemoveMarker(e, 8); err != nil {
		t.Fatal(err)
	}
	if err := StoreMirror(e, other); err != nil {
		t.Fatalf("the journal of an ended restore gives way: %v", err)
	}
	if cur, _, err := ReadJournal(e); err != nil || cur.RestoreID != 9 {
		t.Fatalf("%+v %v", cur, err)
	}
	// a late copy of the earlier restore's journal does not take the newer one's place; a lower number that is newer does
	late := got
	late.UpdatedAt = got.UpdatedAt.Add(-time.Hour)
	if err := StoreMirror(e, late); !errors.Is(err, ErrOlderJournal) {
		t.Fatalf("a late mirror of an older restore: %v", err)
	}
	again := got
	again.RestoreID, again.UpdatedAt = 7, got.UpdatedAt.Add(time.Hour)
	if err := StoreMirror(e, again); err != nil {
		t.Fatalf("a lower number that is newer: %v", err)
	}
	if err := RemoveJournal(e, 7); err != nil {
		t.Fatal(err)
	}
	if err := StoreMirror(e, got); err != nil {
		t.Fatal(err)
	}
	if err := RemoveJournal(e, 9); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := ReadJournal(e); !ok {
		t.Fatal("the journal of another restore was removed")
	}
	if err := RemoveJournal(e, 8); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := ReadJournal(e); ok {
		t.Fatal("the journal stayed")
	}
}

func TestMarkerValidation(t *testing.T) {
	for _, m := range []Marker{{Scope: ScopeCluster}, {RestoreID: 1, Scope: "all"}, {RestoreID: 1, Scope: ScopeGroup, GroupID: -1}} {
		if m.Validate() == nil {
			t.Fatalf("%+v accepted", m)
		}
	}
}

// While a marker is on this server the first line of the fence refuses the kinds of the exclusion rows: a cluster restore every server-changing kind and every failover; an
// instance restore the same server-changing kinds and a failover that concerns its group (or names none); the kinds of the restore itself and the kinds that are in no set
// are never refused here; a marker that cannot be read refuses like a cluster restore.
func TestTheMarkerForbidsTheKindsOfTheExclusionRows(t *testing.T) {
	dir := t.TempDir()
	if r := ForbidsTask(dir, "server.failover", nil); r.Refused {
		t.Fatalf("no marker, and a failover is refused: %+v", r)
	}
	write := func(m Marker) {
		t.Helper()
		if cur, ok, _ := ReadMarker(dir); ok {
			if err := RemoveMarker(dir, cur.RestoreID); err != nil {
				t.Fatal(err)
			}
		}
		if err := WriteMarker(dir, m); err != nil {
			t.Fatal(err)
		}
	}
	groups := func(g ...int) json.RawMessage { b, _ := json.Marshal(map[string]any{"groups": g}); return b }

	write(Marker{RestoreID: 7, Scope: ScopeCluster})
	for _, k := range []string{"server.add", "server.remove", "server.leave", "config.restart", "config.apply", "preload.update", "preload.check", "rebalance", "bucket.split",
		"schema.move", "wal.move", "cluster.upgrade", "server.failover", "replication.restorePreferredPrimaries"} {
		if r := ForbidsTask(dir, k, groups(3)); !r.Refused || r.Other != "backup.restore.cluster" {
			t.Errorf("%s under a cluster restore: %+v", k, r)
		}
	}
	for _, k := range []string{"backup.restore.cluster", "backup.restore.rollback", "backup.run", "database.create", "table.distribute", "ledger.verify", "instance.start"} {
		if r := ForbidsTask(dir, k, nil); r.Refused {
			t.Errorf("%s is refused by the marker of a restore: %+v", k, r)
		}
	}

	write(Marker{RestoreID: 8, Scope: ScopeGroup, GroupID: 2})
	if r := ForbidsTask(dir, "server.add", nil); !r.Refused || r.Other != "backup.restore.instance" {
		t.Errorf("a server operation under an instance restore: %+v", r)
	}
	for name, c := range map[string]struct {
		in   json.RawMessage
		want bool
	}{"its group": {groups(2), true}, "another group": {groups(1, 3), false}, "its group among others": {groups(1, 2), true}, "no group named": {nil, true}, "an empty list": {groups(), true}} {
		if r := ForbidsTask(dir, "server.failover", c.in); r.Refused != c.want {
			t.Errorf("a failover of %s: %+v", name, r)
		}
		if r := ForbidsTask(dir, "replication.restorePreferredPrimaries", c.in); r.Refused != c.want {
			t.Errorf("a restore of the preferred primaries of %s: %+v", name, r)
		}
	}

	if err := os.WriteFile(filepath.Join(dir, "restore", "active.json"), []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	if r := ForbidsTask(dir, "server.failover", groups(1)); !r.Refused {
		t.Errorf("a marker that cannot be read holds nothing back: %+v", r)
	}
	if r := ForbidsTask(dir, "database.create", nil); r.Refused {
		t.Errorf("a marker that cannot be read refuses a kind that is in no set: %+v", r)
	}
}

// The server that may make the calls of the restore under way without being known as the leader: the executor of the journal, only while the marker of the same restore
// is here, and for the calls of a cluster restore only while the marker is one of the cluster.
func TestTheExecutorOfTheRestoreUnderWay(t *testing.T) {
	d := t.TempDir()
	check := func(name, group, cluster string) {
		t.Helper()
		if g, c := Executor(d, false), Executor(d, true); g != group || c != cluster {
			t.Errorf("%s: %q and %q (want %q and %q)", name, g, c, group, cluster)
		}
	}
	check("nothing", "", "")
	if err := WriteJournal(d, &Journal{RestoreID: 1, Kind: "cluster", Executor: "s1"}, time.Unix(100, 0)); err != nil {
		t.Fatal(err)
	}
	check("a journal that was left behind", "", "")
	m := Marker{RestoreID: 2, Scope: ScopeCluster, Since: time.Unix(100, 0)}
	if err := WriteMarker(d, m); err != nil {
		t.Fatal(err)
	}
	check("the journal of another restore", "", "")
	if err := os.Remove(MarkerPath(d)); err != nil {
		t.Fatal(err)
	}
	m.RestoreID = 1
	if err := WriteMarker(d, m); err != nil {
		t.Fatal(err)
	}
	check("cluster", "s1", "s1")
	if err := os.Remove(MarkerPath(d)); err != nil {
		t.Fatal(err)
	}
	m.Scope, m.GroupID = ScopeGroup, 1
	if err := WriteMarker(d, m); err != nil {
		t.Fatal(err)
	}
	check("one group", "s1", "")
}
