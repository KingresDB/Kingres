// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package native

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/engine"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repo"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/settings"
)

const seg = 16 << 20

func fillRepo(t *testing.T, dir string) (engine.Lineage, []repo.BackupRecord) {
	t.Helper()
	ctx := context.Background()
	r := engine.Repository{Name: "r", Kind: "directory", Directory: dir, ClusterID: "c"}
	e := New(Options{})
	if err := e.RepositoryInit(ctx, r, engine.Identity{ClusterID: "c"}); err != nil {
		t.Fatal(err)
	}
	lin := engine.Lineage{Repository: r, GroupID: 0, SystemIdentifier: "42"}
	st, _ := e.Store(r)
	l := lin.Ref()
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	mk := func(day int, incr bool, parent string, startSeg int) repo.BackupRecord {
		rec := repo.BackupRecord{Lineage: l, Label: repo.NewLabel(base.AddDate(0, 0, day), incr), Kind: repo.KindFull, ParentLabel: parent, PGMajor: 18, Timeline: 1,
			WALSegmentSize: seg, Files: 1, WALRanges: []repo.WALRange{{Timeline: 1, StartLSN: repo.FormatLSN(uint64(startSeg) * seg), EndLSN: repo.FormatLSN(uint64(startSeg)*seg + seg/2)}}}
		if incr {
			rec.Kind = repo.KindIncremental
		}
		if _, err := st.Put(ctx, repo.BackupDataKey(l, rec.Label, "backup_manifest"), strings.NewReader("m"), repo.PutOptions{}); err != nil {
			t.Fatal(err)
		}
		if err := repo.WriteBackupComplete(ctx, st, rec); err != nil {
			t.Fatal(err)
		}
		return rec
	}
	f1 := mk(0, false, "", 2)
	i1 := mk(1, true, f1.Label, 4)
	f2 := mk(20, false, "", 8)
	i2 := mk(21, true, f2.Label, 10)
	for n := 1; n <= 12; n++ {
		name := fmt.Sprintf("00000001%08X%08X", 0, n)
		w, _ := repo.ParseWALName(name)
		if _, err := st.Put(ctx, repo.ArchiveKey(l, w, ".gz"), strings.NewReader("w"), repo.PutOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	w, _ := repo.ParseWALName("00000002.history")
	_, _ = st.Put(ctx, repo.ArchiveKey(l, w, ""), strings.NewReader("h"), repo.PutOptions{})
	return lin, []repo.BackupRecord{f1, i1, f2, i2}
}

func TestExpireDeletesTheTailAndKeepsWhatIsNeeded(t *testing.T) {
	ctx := context.Background()
	lin, recs := fillRepo(t, t.TempDir())
	e := New(Options{})
	pol := settings.DefaultRetention()
	pol.FullCount, pol.FullDays = 1, 5
	now := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)

	dry, err := e.Expire(ctx, lin, engine.RetentionPlan{Policy: pol, Now: now, DryRun: true})
	if err != nil || !dry.DryRun || len(dry.Expired) != 2 || len(dry.Kept) != 2 || dry.WALDeleted != 7 {
		t.Fatalf("%+v %v", dry, err)
	}
	if got, _ := e.List(ctx, lin); len(got) != 4 {
		t.Fatalf("a dry run deleted: %d backups are left", len(got))
	}
	res, err := e.Expire(ctx, lin, engine.RetentionPlan{Policy: pol, Now: now})
	if err != nil || len(res.Expired) != 2 {
		t.Fatalf("%+v %v", res, err)
	}
	got, _ := e.List(ctx, lin)
	if len(got) != 2 || got[0].Label != recs[2].Label || got[1].Label != recs[3].Label {
		t.Fatalf("%+v", got)
	}
	st, _ := e.Store(lin.Repository)
	if _, inc, _ := repo.ListBackups(ctx, st, lin.Ref()); len(inc) != 0 {
		t.Fatalf("the files of an expired backup are left: %v", inc)
	}
	// every segment from the first one that the oldest kept backup needs is still there, the older ones are gone, the history file stays
	for n := 1; n <= 12; n++ {
		ok, _ := repo.HasWAL(ctx, st, lin.Ref(), fmt.Sprintf("00000001%08X%08X", 0, n))
		if want := n >= 8; ok != want {
			t.Errorf("segment %d present %v, want %v", n, ok, want)
		}
	}
	if _, err := st.Stat(ctx, "archive/0-42/00000002/00000002.history"); err != nil {
		t.Errorf("the history file was deleted: %v", err)
	}
	// and the kept backups can still be chained back to a full one
	if _, err := e.Chain(ctx, lin, recs[3].Label); err != nil {
		t.Fatal(err)
	}
	// a second expiry has nothing to do
	if again, err := e.Expire(ctx, lin, engine.RetentionPlan{Policy: pol, Now: now}); err != nil || len(again.Expired) != 0 || again.WALDeleted != 0 {
		t.Fatalf("%+v %v", again, err)
	}
}

func TestExpireRefusesAnInvalidPolicy(t *testing.T) {
	lin, _ := fillRepo(t, t.TempDir())
	pol := settings.DefaultRetention()
	pol.FullCount = 0
	if _, err := New(Options{}).Expire(context.Background(), lin, engine.RetentionPlan{Policy: pol}); err == nil {
		t.Fatal("a policy that keeps no full backup was applied")
	}
	if got, _ := New(Options{}).List(context.Background(), lin); len(got) != 4 {
		t.Fatal("a refused policy deleted backups")
	}
}
