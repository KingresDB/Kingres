// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package restoreplan

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repo"
)

const seg = uint64(16 << 20)

func lsn(segNo uint64, off uint64) string { return repo.FormatLSN(segNo*seg + off) }

type fixture struct {
	store *repo.MemStore
	lin   repo.Lineage
}

func newFixture(t *testing.T) *fixture {
	return &fixture{store: repo.NewMemStore(), lin: repo.Lineage{GroupID: 0, SystemIdentifier: "7000000000000000001"}}
}

func (f *fixture) wal(t *testing.T, tli uint32, from, to uint64) {
	t.Helper()
	for n := from; n <= to; n++ {
		w, err := repo.ParseWALName(repo.SegmentName(tli, n*seg, seg))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.store.Put(context.Background(), repo.ArchiveKey(f.lin, w, ""), bytes.NewReader([]byte("wal")), repo.PutOptions{}); err != nil {
			t.Fatal(err)
		}
	}
}

func (f *fixture) history(t *testing.T, tli uint32, body string) {
	t.Helper()
	w, err := repo.ParseWALName(fmt.Sprintf("%08X.history", tli))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.Put(context.Background(), repo.ArchiveKey(f.lin, w, ""), strings.NewReader(body), repo.PutOptions{}); err != nil {
		t.Fatal(err)
	}
}

// backup makes the record of a backup that starts in segment s and ends in segment e of timeline tli.
func backup(label, parent string, tli uint32, s, e uint64, finished time.Time) repo.BackupRecord {
	kind := repo.KindFull
	if parent != "" {
		kind = repo.KindIncremental
	}
	return repo.BackupRecord{Label: label, Kind: kind, ParentLabel: parent, Timeline: tli, StartLSN: lsn(s, 100), EndLSN: lsn(e, 200), WALSegmentSize: int64(seg),
		WALRanges: []repo.WALRange{{Timeline: tli, StartLSN: lsn(s, 100), EndLSN: lsn(e, 200)}}, SizeBytes: 1 << 30, StoredBytes: 400 << 20, FinishedAt: finished}
}

var now = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

func (f *fixture) inputs(req Request, backups ...repo.BackupRecord) Inputs {
	return Inputs{Request: req, Groups: map[int]Group{0: {GroupID: 0, Lineage: f.lin, Backups: backups}}, Store: f.store, Now: now,
		Servers: []Server{{ID: "s1", FreeBytes: 1 << 40, Groups: []int{0}}}}
}

func point(name string, s uint64, tli uint32, arrived bool) *Point {
	return &Point{ID: 7, Name: name, TakenAt: now.Add(-2 * time.Hour), State: "taken", Nodes: []PointNode{{NodeID: 1, GroupID: 0, RestoreLSN: lsn(s, 5000), Timeline: tli, WALArrived: arrived}}}
}

func tableReq(p int64) Request {
	return Request{Kind: KindTable, Target: Target{Type: TargetRestorePoint, RestorePointID: &p}, Database: "shop", Table: "orders", NewName: "orders_old"}
}

func code(err error) string {
	var r *Refusal
	if errors.As(err, &r) {
		return r.Code
	}
	var i *Invalid
	if errors.As(err, &i) {
		return "invalid:" + i.Field
	}
	if err != nil {
		return "other:" + err.Error()
	}
	return ""
}

// A restore to a point starts from the newest backup that ended before the point, and not from one that ended after it.
func TestThePlanStartsFromTheNewestBackupThatEndedBeforeThePoint(t *testing.T) {
	f := newFixture(t)
	f.wal(t, 1, 1, 12)
	in := f.inputs(tableReq(7), backup("full-a", "", 1, 1, 2, now.Add(-9*time.Hour)), backup("full-b", "", 1, 5, 6, now.Add(-5*time.Hour)), backup("full-c", "", 1, 10, 11, now.Add(-1*time.Hour)))
	in.Point = point("rp-1", 8, 1, true)
	plan, err := Build(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	if got := plan.Groups[0].Backups; len(got) != 1 || got[0] != "full-b" {
		t.Fatalf("chose %v, want full-b", got)
	}
	g := plan.Groups[0]
	if !g.ArchiveComplete || g.WALRange.Count != 4 || g.WALRange.First != repo.SegmentName(1, 5*seg, seg) || g.WALRange.Last != repo.SegmentName(1, 8*seg, seg) {
		t.Errorf("WAL range %+v", g.WALRange)
	}
	if g.Target.Kind != "name" || g.Target.Value != "rp-1" || g.Target.Timeline != 1 {
		t.Errorf("target %+v", g.Target)
	}
}

// A chain is restored whole: the incremental and the full backup it rests on.
func TestTheChainOfAnIncrementalBackupIsPlannedWhole(t *testing.T) {
	f := newFixture(t)
	f.wal(t, 1, 1, 12)
	in := f.inputs(tableReq(7), backup("full-a", "", 1, 1, 2, now.Add(-9*time.Hour)), backup("inc-b", "full-a", 1, 5, 6, now.Add(-5*time.Hour)))
	in.Point = point("rp-1", 8, 1, true)
	plan, err := Build(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(plan.Groups[0].Backups, ","); got != "full-a,inc-b" {
		t.Fatalf("chain %q", got)
	}
	// a chain whose parent is missing is not a chain
	in = f.inputs(tableReq(7), backup("inc-b", "full-a", 1, 5, 6, now.Add(-5*time.Hour)))
	in.Point = point("rp-1", 8, 1, true)
	if _, err := Build(context.Background(), in); code(err) != CodeNoBackup {
		t.Fatalf("a chain without its full backup: %v", err)
	}
}

// A hole in the archive between the backup and the point is the refusal archive_gap, and the plan names the segment.
func TestAHoleInTheArchiveIsRefusedNamingTheSegment(t *testing.T) {
	f := newFixture(t)
	f.wal(t, 1, 1, 6)
	f.wal(t, 1, 8, 12) // segment 7 is missing
	in := f.inputs(tableReq(7), backup("full-b", "", 1, 5, 6, now.Add(-5*time.Hour)))
	in.Point = point("rp-1", 9, 1, true)
	_, err := Build(context.Background(), in)
	if code(err) != CodeArchiveGap || !strings.Contains(err.Error(), repo.SegmentName(1, 7*seg, seg)) {
		t.Fatalf("got %v", err)
	}
	// a point whose WAL has not arrived is not usable either
	f3 := newFixture(t)
	f3.wal(t, 1, 1, 12)
	in = f3.inputs(tableReq(7), backup("full-b", "", 1, 5, 6, now.Add(-5*time.Hour)))
	in.Point = point("rp-1", 9, 1, false)
	if _, err := Build(context.Background(), in); code(err) != CodeArchiveGap {
		t.Fatalf("a point whose WAL has not arrived: %v", err)
	}
}

// R6: the kinds and the targets they allow.
func TestTheTargetsThatEachKindAllows(t *testing.T) {
	f := newFixture(t)
	f.wal(t, 1, 1, 12)
	b := backup("full-b", "", 1, 5, 6, now.Add(-5*time.Hour))
	p := int64(7)
	cases := []struct {
		name string
		req  Request
		want string
	}{
		{"cluster to a time", Request{Kind: KindCluster, Target: Target{Type: TargetTime, Time: "2026-12-01T10:00:00Z"}}, CodeTargetNotAllowed},
		{"cluster to latest", Request{Kind: KindCluster, Target: Target{Type: TargetLatest}}, CodeTargetNotAllowed},
		{"instance to a point", Request{Kind: KindInstance, GroupID: new(int), Target: Target{Type: TargetRestorePoint, RestorePointID: &p}}, CodeTargetNotAllowed},
		{"instance to a time", Request{Kind: KindInstance, GroupID: new(int), Target: Target{Type: TargetTime, Time: "2026-12-01T10:00:00Z"}}, CodeTargetNotAllowed},
		{"instance to latest", Request{Kind: KindInstance, GroupID: new(int), Target: Target{Type: TargetLatest}}, ""},
		{"table to a time, one group", Request{Kind: KindTable, Target: Target{Type: TargetTime, Time: "2026-12-01T10:00:00Z"}, Database: "shop", Table: "orders", NewName: "o2"}, ""},
		{"database to latest, one group", Request{Kind: KindDatabase, Target: Target{Type: TargetLatest}, Database: "shop", NewName: "shop2"}, ""},
	}
	for _, c := range cases {
		in := f.inputs(c.req, b)
		in.Point = point("rp-1", 8, 1, true)
		_, err := Build(context.Background(), in)
		if code(err) != c.want {
			t.Errorf("%s: %q, want %q (%v)", c.name, code(err), c.want, err)
		}
	}
	// several groups: a time is not one moment on all of them
	in := f.inputs(Request{Kind: KindTable, Target: Target{Type: TargetTime, Time: "2026-12-01T10:00:00Z"}, Database: "shop", Table: "orders", NewName: "o2"}, b)
	in.Groups[1] = Group{GroupID: 1, Lineage: repo.Lineage{GroupID: 1, SystemIdentifier: "7000000000000000002"}, Backups: []repo.BackupRecord{b}}
	if _, err := Build(context.Background(), in); code(err) != CodeTargetNotAllowed {
		t.Errorf("a time in a cluster of two groups: %v", err)
	}
}

// A request that is malformed, or that would overwrite, is refused before anything is read.
func TestARequestThatWouldOverwriteIsInvalid(t *testing.T) {
	p := int64(1)
	pt := Target{Type: TargetRestorePoint, RestorePointID: &p}
	for name, c := range map[string]struct {
		req  Request
		want string
	}{
		"the same table":                  {Request{Kind: KindTable, Target: pt, Database: "shop", Table: "orders", NewName: "orders"}, "invalid:newName"},
		"the same table, explicit schema": {Request{Kind: KindTable, Target: pt, Database: "shop", Table: "orders", NewName: "public.orders"}, "invalid:newName"},
		"the same database":               {Request{Kind: KindDatabase, Target: pt, Database: "shop", NewName: "shop"}, "invalid:newName"},
		"a bad new name":                  {Request{Kind: KindDatabase, Target: pt, Database: "shop", NewName: "x; drop"}, "invalid:newName"},
		"no table":                        {Request{Kind: KindTable, Target: pt, Database: "shop", NewName: "x"}, "invalid:table"},
		"an unknown kind":                 {Request{Kind: "all", Target: pt}, "invalid:kind"},
		"a time without zone":             {Request{Kind: KindTable, Target: Target{Type: TargetTime, Time: "yesterday"}, Database: "shop", Table: "t", NewName: "u"}, "invalid:target.time"},
		"a point not named":               {Request{Kind: KindCluster, Target: Target{Type: TargetRestorePoint}}, "invalid:target.restorePointId"},
		"instance no group":               {Request{Kind: KindInstance, Target: Target{Type: TargetLatest}}, "invalid:groupId"},
	} {
		if err := c.req.Validate(); code(err) != c.want {
			t.Errorf("%s: %q, want %q", name, code(err), c.want)
		}
	}
}

// A backup taken on a branch that the point's timeline left before the backup ended is not an ancestor, even when its LSN is smaller.
func TestABackupOnAnAbandonedBranchIsNotUsed(t *testing.T) {
	f := newFixture(t)
	// timeline 2 branched off timeline 1 at the start of segment 6 (the history file says so); a backup of timeline 1 that ended after that is on a dead branch
	f.history(t, 2, "1\t"+lsn(6, 0)+"\tno recovery target specified\n")
	f.wal(t, 1, 1, 5)
	f.wal(t, 2, 6, 12)
	in := f.inputs(tableReq(7), backup("good", "", 1, 2, 3, now.Add(-9*time.Hour)), backup("dead", "", 1, 7, 8, now.Add(-5*time.Hour)))
	in.Point = point("rp-1", 10, 2, true)
	plan, err := Build(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	if got := plan.Groups[0].Backups; len(got) != 1 || got[0] != "good" {
		t.Fatalf("chose %v, want good", got)
	}
	if plan.Groups[0].Target.Timeline != 2 {
		t.Errorf("target timeline %d", plan.Groups[0].Target.Timeline)
	}
	// without the history file the path cannot be known
	f2 := newFixture(t)
	f2.wal(t, 1, 1, 12)
	in = f2.inputs(tableReq(7), backup("good", "", 1, 2, 3, now.Add(-9*time.Hour)))
	in.Point = point("rp-1", 10, 2, true)
	if _, err := Build(context.Background(), in); code(err) != CodeArchiveGap {
		t.Fatalf("without the history file: %v", err)
	}
}

// The digest says what the restore would do: a new backup that changes the choice changes it, a change of the free space does not.
func TestTheDigestFollowsTheChoiceAndNotTheFreeSpace(t *testing.T) {
	f := newFixture(t)
	f.wal(t, 1, 1, 12)
	b1 := backup("full-b", "", 1, 5, 6, now.Add(-5*time.Hour))
	mk := func(free int64, bs ...repo.BackupRecord) Plan {
		in := f.inputs(tableReq(7), bs...)
		in.Servers[0].FreeBytes = free
		in.Point = point("rp-1", 8, 1, true)
		p, err := Build(context.Background(), in)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	a, b := mk(1<<40, b1), mk(1<<39, b1)
	if a.Digest == "" || a.Digest != b.Digest {
		t.Errorf("the digest changed with the free space: %q %q", a.Digest, b.Digest)
	}
	c := mk(1<<40, backup("full-a", "", 1, 1, 2, now.Add(-9*time.Hour)), backup("full-new", "", 1, 7, 7, now.Add(-4*time.Hour)))
	if c.Digest == a.Digest {
		t.Error("a newer backup that is the better start did not change the digest")
	}
	d := Request{}
	_ = d
}

// TestRestoreDiskFormula: need = D + C + W + O; a server whose free space does not cover it and the reserve is a refusal of the plan (the plan itself is still answered).
func TestRestoreDiskFormula(t *testing.T) {
	f := newFixture(t)
	f.wal(t, 1, 1, 12)
	b := backup("full-b", "", 1, 5, 6, now.Add(-5*time.Hour)) // D 1 GiB, C 400 MiB, W 1 GiB
	need := int64(1<<30 + 400<<20 + 1<<30)
	in := f.inputs(tableReq(7), b)
	in.Point = point("rp-1", 8, 1, true)
	in.Servers[0].FreeBytes = need + need/5 // room for the need and more than the 10 percent reserve
	plan, err := Build(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Servers[0].DiskNeededBytes != need || len(plan.Refusals) != 0 {
		t.Fatalf("need %d (want %d), refusals %v", plan.Servers[0].DiskNeededBytes, need, plan.Refusals)
	}
	in.Servers[0].FreeBytes = need // the need fits but the reserve does not
	plan, err = Build(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Refusals) != 1 || plan.Refusals[0].Code != CodeScratchNoRoom {
		t.Fatalf("refusals %v", plan.Refusals)
	}
	in.Servers[0].FreeBytes = -1 // not read: the plan says nothing about it
	plan, _ = Build(context.Background(), in)
	if len(plan.Refusals) != 0 {
		t.Errorf("a server whose space was not read was refused: %v", plan.Refusals)
	}
}

// A cluster restore needs every group of the point to have a server now; one that has none is topology_changed.
func TestAClusterRestoreRefusesAGroupThatHasNoServerNow(t *testing.T) {
	f := newFixture(t)
	f.wal(t, 1, 1, 12)
	p := int64(7)
	in := f.inputs(Request{Kind: KindCluster, Target: Target{Type: TargetRestorePoint, RestorePointID: &p}}, backup("full-b", "", 1, 5, 6, now.Add(-5*time.Hour)))
	in.Point = point("rp-1", 8, 1, true)
	in.LiveGroups = []int{0}
	plan, err := Build(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	if !plan.Reissues.Sequences || len(plan.Confirmations) < 5 || plan.Loses.HoursAfterPoint < 1.9 {
		t.Errorf("plan %+v", plan)
	}
	in.LiveGroups = []int{3}
	if _, err := Build(context.Background(), in); code(err) != CodeTopologyChanged {
		t.Fatalf("got %v", err)
	}
}

// An instance restore goes to the end of the archive of its group and the plan says where that is.
func TestAnInstanceRestoreEndsAtTheNewestSegment(t *testing.T) {
	f := newFixture(t)
	f.wal(t, 1, 1, 12)
	g := 0
	in := f.inputs(Request{Kind: KindInstance, GroupID: &g, Target: Target{Type: TargetLatest}}, backup("full-b", "", 1, 5, 6, now.Add(-5*time.Hour)))
	plan, err := Build(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Groups[0].LastArchivedSegment != repo.SegmentName(1, 12*seg, seg) || plan.Groups[0].Target.Kind != "latest" {
		t.Errorf("group plan %+v", plan.Groups[0])
	}
	// a hole after the backup is refused
	f2 := newFixture(t)
	f2.wal(t, 1, 5, 6)
	f2.wal(t, 1, 9, 12)
	in = f2.inputs(Request{Kind: KindInstance, GroupID: &g, Target: Target{Type: TargetLatest}}, backup("full-b", "", 1, 5, 6, now.Add(-5*time.Hour)))
	if _, err := Build(context.Background(), in); code(err) != CodeArchiveGap {
		t.Fatalf("a hole after the backup: %v", err)
	}
}

// A server has the reserve of its own (restore.scratchReservePercent with its override over the cluster's value): the same free space is enough on a server that leaves 10 percent
// and refused on one that leaves 40.
func TestAServerReserveOfItsOwnDecidesTheRoom(t *testing.T) {
	f := newFixture(t)
	f.wal(t, 1, 1, 12)
	b := backup("full-b", "", 1, 5, 6, now.Add(-5*time.Hour))
	need := int64(1<<30 + 400<<20 + 1<<30)
	in := f.inputs(tableReq(7), b)
	in.Point = point("rp-1", 8, 1, true)
	in.ReservePercent = 10
	in.Servers[0].FreeBytes = need + need/5
	plan, err := Build(context.Background(), in)
	if err != nil || len(plan.Refusals) != 0 {
		t.Fatalf("the cluster reserve of 10 percent: %v %v", err, plan.Refusals)
	}
	in.Servers[0].ReservePercent = 40
	plan, err = Build(context.Background(), in)
	if err != nil || len(plan.Refusals) != 1 || plan.Refusals[0].Code != CodeScratchNoRoom || !strings.Contains(plan.Refusals[0].Text, "40%") {
		t.Fatalf("a server that leaves 40 percent: %v %v", err, plan.Refusals)
	}
}

// M10 of the review: a recovery to a time or to the end of the archive ends on the newest timeline, so the backup that it starts from must be on the path to it, as for a
// restore point: a newer backup of an abandoned branch is not used, and the history file that proves the path is asked for.
func TestATimeOrLatestTargetStartsFromABackupOnThePathToTheNewestTimeline(t *testing.T) {
	f := newFixture(t)
	// timeline 2 branched off timeline 1 at the start of segment 6; the newest backup ended on timeline 1 after that
	f.history(t, 2, "1\t"+lsn(6, 0)+"\tno recovery target specified\n")
	f.wal(t, 1, 1, 5)
	f.wal(t, 2, 6, 12)
	good := backup("good", "", 1, 2, 3, now.Add(-9*time.Hour))
	dead := backup("dead", "", 1, 7, 8, now.Add(-5*time.Hour))
	for name, req := range map[string]Request{
		"latest": {Kind: KindInstance, GroupID: new(int), Target: Target{Type: TargetLatest}},
		"time":   {Kind: KindTable, Target: Target{Type: TargetTime, Time: "2026-12-01T11:00:00Z"}, Database: "shop", Table: "orders", NewName: "o2"},
	} {
		plan, err := Build(context.Background(), f.inputs(req, good, dead))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := plan.Groups[0].Backups; len(got) != 1 || got[0] != "good" {
			t.Errorf("%s: chose %v, want good (the newer backup is on an abandoned branch)", name, got)
		}
	}
	// only the dead one: nothing is on the path
	if _, err := Build(context.Background(), f.inputs(Request{Kind: KindInstance, GroupID: new(int), Target: Target{Type: TargetLatest}}, dead)); code(err) != CodeNoBackup {
		t.Errorf("a backup of an abandoned branch only: %v", err)
	}
	// the history file is not in the archive: the path cannot be proved
	f2 := newFixture(t)
	f2.wal(t, 1, 1, 5)
	f2.wal(t, 2, 6, 12)
	if _, err := Build(context.Background(), f2.inputs(Request{Kind: KindInstance, GroupID: new(int), Target: Target{Type: TargetLatest}}, good)); code(err) != CodeArchiveGap {
		t.Errorf("without the history file: %v", err)
	}
}

// A cluster restore while an upgrade of the cluster is unfinished names it in the plan, in the list of confirmations and in the notes; without one the plan has none.
func TestAClusterRestoreNamesTheUnfinishedUpgrade(t *testing.T) {
	f := newFixture(t)
	f.wal(t, 1, 1, 12)
	p := int64(7)
	in := f.inputs(Request{Kind: KindCluster, Target: Target{Type: TargetRestorePoint, RestorePointID: &p}}, backup("full-b", "", 1, 5, 6, now.Add(-5*time.Hour)))
	in.Point = point("rp-1", 8, 1, true)
	in.LiveGroups = []int{0}
	plan, err := Build(context.Background(), in)
	if err != nil || plan.Upgrade != nil {
		t.Fatalf("no upgrade: %v %+v", err, plan.Upgrade)
	}
	in.Upgrade = &UpgradeInfo{Name: "41", Target: "0.3.1", State: "mixed"}
	plan, err = Build(context.Background(), in)
	if err != nil || plan.Upgrade == nil || plan.Upgrade.Name != "41" {
		t.Fatalf("%v %+v", err, plan.Upgrade)
	}
	var conf, note bool
	for _, c := range plan.Confirmations {
		conf = conf || strings.HasPrefix(c, "confirm.upgrade")
	}
	for _, n := range plan.Notes {
		note = note || strings.Contains(n, "unfinished (id 41")
	}
	if !conf || !note {
		t.Fatalf("%v %v", plan.Confirmations, plan.Notes)
	}
}

// A target time is read as RFC 3339 and written in one form (issue 71): Z, an offset and fractions give one instant, one plan digest and a value that
// recovery_target_time reads.
func TestATargetTimeIsNormalisedBeforeTheDigest(t *testing.T) {
	for in, want := range map[string]string{
		"2026-12-01T11:00:00Z":           "2026-12-01 11:00:00+00:00",
		"2026-12-01T11:00:00+00:00":      "2026-12-01 11:00:00+00:00",
		"2026-12-01 14:30:00+03:30":      "2026-12-01 11:00:00+00:00",
		"2026-12-01T11:00:00.123456789Z": "2026-12-01 11:00:00.123456+00:00",
		"2026-12-01T11:00:00.5-00:00":    "2026-12-01 11:00:00.5+00:00",
	} {
		got, err := NormalTime(in)
		if err != nil || got != want {
			t.Errorf("%q: %q %v, want %q", in, got, err, want)
		}
		if _, err := ParseTime(got); err != nil {
			t.Errorf("the normal form %q is not read back: %v", got, err)
		}
	}
	f := newFixture(t)
	f.wal(t, 1, 1, 12)
	b := backup("full-b", "", 1, 5, 6, now.Add(-5*time.Hour))
	var digests []string
	for _, tm := range []string{"2026-12-01T11:00:00Z", "2026-12-01T11:00:00+00:00", "2026-12-01T14:30:00+03:30"} {
		req := Request{Kind: KindTable, Target: Target{Type: TargetTime, Time: tm}, Database: "shop", Table: "orders", NewName: "o2"}
		plan, err := Build(context.Background(), f.inputs(req, b))
		if err != nil {
			t.Fatalf("%s: %v", tm, err)
		}
		if plan.Groups[0].Target.Value != "2026-12-01 11:00:00+00:00" || plan.Request.Target.Time != "2026-12-01 11:00:00+00:00" {
			t.Errorf("%s: the plan keeps %q", tm, plan.Groups[0].Target.Value)
		}
		digests = append(digests, plan.Digest)
	}
	if digests[0] != digests[1] || digests[1] != digests[2] {
		t.Errorf("one instant, several digests: %v", digests)
	}
	for _, bad := range []string{"", "yesterday", "2026-12-01", "2026-12-01T11:00:00"} {
		req := Request{Kind: KindTable, Target: Target{Type: TargetTime, Time: bad}, Database: "shop", Table: "orders", NewName: "o2"}
		if _, err := Build(context.Background(), f.inputs(req, b)); code(err) != "invalid:target.time" {
			t.Errorf("%q: %v", bad, err)
		}
	}
}

// A target time later than the newest archived WAL is refused by the plan (issue 72), and one before it carries a note that names the end of the archive.
func TestATargetTimeAfterTheArchiveIsRefused(t *testing.T) {
	f := newFixture(t) // the objects of the store are stamped with the real clock
	f.wal(t, 1, 1, 12)
	b := backup("full-b", "", 1, 5, 6, time.Now().Add(-5*time.Hour))
	in := f.inputs(Request{Kind: KindTable, Target: Target{Type: TargetTime, Time: time.Now().Add(2 * time.Hour).UTC().Format(time.RFC3339)}, Database: "shop", Table: "orders", NewName: "o2"}, b)
	if _, err := Build(context.Background(), in); code(err) != CodeTargetNotAllowed {
		t.Fatalf("a target after the archive: %v", err)
	}
	in = f.inputs(Request{Kind: KindTable, Target: Target{Type: TargetTime, Time: time.Now().Add(30 * time.Second).UTC().Format(time.RFC3339)}, Database: "shop", Table: "orders", NewName: "o2"}, b)
	_, err := Build(context.Background(), in)
	if code(err) != CodeTargetNotAllowed || !strings.Contains(err.Error(), "not archived yet") {
		t.Fatalf("a target 30 s after the archive: %v", err)
	}
	// a target a moment after the listing time is inside the tolerance (clock skew, a segment not yet listed)
	in = f.inputs(Request{Kind: KindTable, Target: Target{Type: TargetTime, Time: time.Now().Add(2 * time.Second).UTC().Format(time.RFC3339)}, Database: "shop", Table: "orders", NewName: "o2"}, b)
	if _, err := Build(context.Background(), in); err != nil {
		t.Fatalf("a target inside the tolerance: %v", err)
	}
	in = f.inputs(Request{Kind: KindTable, Target: Target{Type: TargetTime, Time: time.Now().Add(-1 * time.Hour).UTC().Format(time.RFC3339)}, Database: "shop", Table: "orders", NewName: "o2"}, b)
	plan, err := Build(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Notes) == 0 || !strings.Contains(plan.Notes[0], "archive holds WAL up to segment") {
		t.Errorf("notes %v", plan.Notes)
	}
}

// A database that is not sharded is wholly on group 0: when the repository has a backup of group 1 only, the plan refuses (it chose group 1 as "the only group" and the run then
// restored an empty database), and a group other than 0 named by the request is refused too.
func TestADatabaseThatIsNotShardedIsPlannedFromGroupZeroOnly(t *testing.T) {
	f := newFixture(t)
	f.wal(t, 1, 1, 12)
	b := backup("full-b", "", 1, 5, 6, now.Add(-5*time.Hour))
	in := f.inputs(tableReq(7), b)
	in.Point = point("rp-1", 8, 1, true)
	in.Database = &DatabaseFacts{Sharded: false}
	if _, err := Build(context.Background(), in); err != nil {
		t.Fatalf("group 0 has a backup: %v", err)
	}
	// only group 1 has a backup
	lin1 := repo.Lineage{GroupID: 1, SystemIdentifier: "7000000000000000002"}
	only1 := in
	only1.Groups = map[int]Group{1: {GroupID: 1, Lineage: lin1, Backups: []repo.BackupRecord{b}}}
	only1.Point = &Point{ID: 7, Name: "rp-1", TakenAt: now, State: "taken", Nodes: []PointNode{{NodeID: 1, GroupID: 0, RestoreLSN: lsn(8, 5000), Timeline: 1, WALArrived: true}, {NodeID: 2, GroupID: 1, RestoreLSN: lsn(8, 5000), Timeline: 1, WALArrived: true}}}
	if _, err := Build(context.Background(), only1); code(err) != CodeNoBackup {
		t.Errorf("only group 1 has a backup: %v, want %s", err, CodeNoBackup)
	}
	// with no facts the planner cannot know and takes the only group (the run refuses what it cannot do): it gets as far as the archive, not to a no_backup
	unknown := only1
	unknown.Database = nil
	if _, err := Build(context.Background(), unknown); code(err) == CodeNoBackup {
		t.Errorf("without facts: %v", err)
	}
	// a group other than 0
	named := in
	g := 1
	named.Request.GroupID = &g
	if _, err := Build(context.Background(), named); code(err) != CodeTargetNotAllowed {
		t.Errorf("group 1 named for a database that is not sharded: %v", err)
	}
}

// What the run cannot do for a sharded database the plan refuses: a restore of the database, and of a distributed table of it (the run fails with "only an ordinary table").
func TestAShardedDatabaseOrADistributedTableIsRefusedInThePlan(t *testing.T) {
	f := newFixture(t)
	f.wal(t, 1, 1, 12)
	b := backup("full-b", "", 1, 5, 6, now.Add(-5*time.Hour))
	p := int64(7)
	dbReq := Request{Kind: KindDatabase, Target: Target{Type: TargetRestorePoint, RestorePointID: &p}, Database: "shop", NewName: "shop2"}
	in := f.inputs(dbReq, b)
	in.Point = point("rp-1", 8, 1, true)
	in.Database = &DatabaseFacts{Sharded: true}
	if _, err := Build(context.Background(), in); code(err) != CodeTargetNotAllowed {
		t.Errorf("a sharded database: %v", err)
	}
	in = f.inputs(tableReq(7), b)
	in.Point = point("rp-1", 8, 1, true)
	in.Database = &DatabaseFacts{Sharded: true, Distributed: []string{"public.orders"}}
	if _, err := Build(context.Background(), in); code(err) != CodeTargetNotAllowed {
		t.Errorf("a distributed table: %v", err)
	}
	in.Database = &DatabaseFacts{Sharded: true}
	if _, err := Build(context.Background(), in); err != nil {
		t.Errorf("a table that is not distributed in a sharded database: %v", err)
	}
}

// The refusal of a sharded database is one text, with or without distributed tables; it names at most ten of them and counts the rest.
func TestTheRefusalOfAShardedDatabaseIsOneTextThatNamesTenTables(t *testing.T) {
	var many []string
	for i := 0; i < 25; i++ {
		many = append(many, fmt.Sprintf("public.t%02d", i))
	}
	got := ShardedDatabaseRefusal("shop", many)
	if !strings.Contains(got, "public.t09") || strings.Contains(got, "public.t10") || !strings.Contains(got, "and 15 more") {
		t.Errorf("%s", got)
	}
	bare := ShardedDatabaseRefusal("shop", nil)
	if strings.Contains(bare, "distributed tables:") || !strings.HasPrefix(got, strings.TrimSuffix(strings.Split(bare, ". A sharded")[0], "")) {
		t.Errorf("a sharded database without distributed tables says the same first sentence: %q vs %q", bare, got)
	}
	f := newFixture(t)
	f.wal(t, 1, 1, 12)
	b := backup("full-b", "", 1, 5, 6, now.Add(-5*time.Hour))
	p := int64(7)
	in := f.inputs(Request{Kind: KindDatabase, Target: Target{Type: TargetRestorePoint, RestorePointID: &p}, Database: "shop", NewName: "shop2"}, b)
	in.Point = point("rp-1", 8, 1, true)
	for _, facts := range []*DatabaseFacts{{Sharded: true}, {Sharded: true, Distributed: many}, {Distributed: []string{"public.a"}}} {
		in.Database = facts
		_, err := Build(context.Background(), in)
		var r *Refusal
		if !errors.As(err, &r) || r.Code != CodeTargetNotAllowed || !strings.Contains(r.Text, "the database shop is sharded") {
			t.Errorf("%+v: %v", facts, err)
		}
	}
}
