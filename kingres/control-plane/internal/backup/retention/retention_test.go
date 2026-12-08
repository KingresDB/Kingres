// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package retention

import (
	"fmt"
	"math/rand"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repo"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/settings"
)

const seg = 16 << 20

var base = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

func rec(at time.Time, incr bool, parent string, startSeg uint64) repo.BackupRecord {
	start := startSeg * seg
	end := start + seg/2
	r := repo.BackupRecord{Label: repo.NewLabel(at, incr), Kind: repo.KindFull, ParentLabel: parent, PGMajor: 18, WALSegmentSize: seg,
		WALRanges: []repo.WALRange{{Timeline: 1, StartLSN: repo.FormatLSN(start), EndLSN: repo.FormatLSN(end)}}}
	if incr {
		r.Kind = repo.KindIncremental
	}
	return r
}

func policy(count, days int) settings.RetentionPolicy {
	p := settings.DefaultRetention()
	p.FullCount, p.FullDays = count, days
	return p
}

func set(ss []string) map[string]bool {
	m := map[string]bool{}
	for _, s := range ss {
		m[s] = true
	}
	return m
}

func TestChainsAreKeptOrExpiredWhole(t *testing.T) {
	d := func(n int) time.Time { return base.AddDate(0, 0, n) }
	f1 := rec(d(0), false, "", 2)
	i1 := rec(d(1), true, f1.Label, 4)
	f2 := rec(d(10), false, "", 8)
	i2 := rec(d(11), true, f2.Label, 10)
	f3 := rec(d(20), false, "", 14)
	i3 := rec(d(21), true, f3.Label, 16)
	all := []repo.BackupRecord{f1, i1, f2, i2, f3, i3}
	now := d(40)

	p, err := Compute(Input{Backups: all, Policy: policy(2, 14), Now: now})
	if err != nil {
		t.Fatal(err)
	}
	if got := set(p.Expire); !got[f1.Label] || !got[i1.Label] || len(got) != 2 {
		t.Fatalf("expire %v: the oldest chain, and only it, is beyond two fulls and 14 days", p.Expire)
	}
	if len(p.Keep) != 4 {
		t.Fatalf("keep %v", p.Keep)
	}
	// the WAL of the oldest kept backup (f2 starts in segment 8) is the first that is kept
	if p.WALFrom[1] != 8 {
		t.Fatalf("WAL from %v", p.WALFrom)
	}
	for name, want := range map[string]bool{"000000010000000000000007": true, "000000010000000000000008": false, "000000010000000000000002.partial": true, "00000001.history": false, "000000020000000000000001": false} {
		if got := p.WALDeletable(name); got != want {
			t.Errorf("WALDeletable(%s) = %v, want %v", name, got, want)
		}
	}
	if !p.WALDeletable("000000010000000000000003.gz") {
		t.Error("a compressed segment is judged like its plain name")
	}
	// younger than the days keeps a chain beyond the count
	p, _ = Compute(Input{Backups: all, Policy: policy(1, 60), Now: now})
	if len(p.Expire) != 0 {
		t.Fatalf("every chain is younger than 60 days: %v", p.Expire)
	}
	// a protected backup keeps its whole chain, even a full one that is old
	p, _ = Compute(Input{Backups: all, Policy: policy(1, 1), Now: now, Protect: map[string]bool{i1.Label: true}})
	if set(p.Expire)[f1.Label] || set(p.Expire)[i1.Label] || !set(p.Expire)[f2.Label] {
		t.Fatalf("expire %v", p.Expire)
	}
	// the newest full backup is never expired, whatever the policy says
	old := []repo.BackupRecord{f1, i1}
	p, _ = Compute(Input{Backups: old, Policy: policy(1, 1), Now: d(4000)})
	if len(p.Expire) != 0 || len(p.Keep) != 2 {
		t.Fatalf("%v %v", p.Keep, p.Expire)
	}
}

func TestABackupWhoseParentIsMissingIsKept(t *testing.T) {
	f := rec(base, false, "", 2)
	orphan := rec(base.AddDate(0, 0, 1), true, "20200101T000000Z-F", 4)
	p, err := Compute(Input{Backups: []repo.BackupRecord{f, orphan}, Policy: policy(1, 1), Now: base.AddDate(1, 0, 0)})
	if err != nil || !set(p.Keep)[orphan.Label] || set(p.Expire)[orphan.Label] {
		t.Fatalf("%+v %v", p, err)
	}
}

func TestPolicyAndRecordsAreChecked(t *testing.T) {
	if _, err := Compute(Input{Policy: policy(0, 14)}); err == nil {
		t.Fatal("a policy that keeps no full backup")
	}
	bad := rec(base, false, "", 2)
	bad.WALSegmentSize = 0
	if _, err := Compute(Input{Backups: []repo.BackupRecord{bad}, Policy: policy(2, 14)}); err == nil {
		t.Fatal("a record without a segment size cannot be planned")
	}
	if p, err := Compute(Input{Policy: policy(2, 14)}); err != nil || len(p.Keep) != 0 || p.WALDeletable("000000010000000000000001") {
		t.Fatalf("nothing is deleted when no backup is kept: %v %v", p, err)
	}
}

func TestVerifyRefusesAPlanThatWouldDeleteNeededWAL(t *testing.T) {
	f := rec(base, false, "", 5)
	p := Plan{WALFrom: map[uint32]uint64{1: 6}, WALBelowTimeline: 1, SegmentSize: seg} // a wrong plan: it starts above the segment that f needs
	if err := p.Verify([]repo.BackupRecord{f}, []string{"000000010000000000000005"}); err == nil {
		t.Fatal("a plan that deletes the first segment of a kept backup was accepted")
	}
	p.WALFrom[1] = 5
	if err := p.Verify([]repo.BackupRecord{f}, []string{"000000010000000000000005"}); err != nil {
		t.Fatal(err)
	}
}

// R11 (TestRetentionKeepsChains): random sequences of full and incremental backups, a random policy and a random protected backup; the invariants hold for every one.
func TestRetentionKeepsChains(t *testing.T) {
	for seed := int64(1); seed <= 600; seed++ {
		rng := rand.New(rand.NewSource(seed))
		var all []repo.BackupRecord
		var last *repo.BackupRecord
		day, segNo := 0, uint64(2)
		for n := 1 + rng.Intn(25); n > 0; n-- {
			day += 1 + rng.Intn(6)
			segNo += uint64(1 + rng.Intn(5))
			var r repo.BackupRecord
			if last == nil || rng.Intn(4) == 0 {
				r = rec(base.AddDate(0, 0, day), false, "", segNo)
			} else {
				r = rec(base.AddDate(0, 0, day), true, last.Label, segNo)
			}
			all = append(all, r)
			last = &all[len(all)-1]
		}
		prot := map[string]bool{}
		if rng.Intn(2) == 0 {
			prot[all[rng.Intn(len(all))].Label] = true
		}
		pol := policy(1+rng.Intn(4), 1+rng.Intn(40))
		now := base.AddDate(0, 0, day+rng.Intn(60))
		p, err := Compute(Input{Backups: all, Policy: pol, Now: now, Protect: prot})
		if err != nil {
			t.Fatalf("seed %d: %v", seed, err)
		}
		keep, exp := set(p.Keep), set(p.Expire)
		by := map[string]repo.BackupRecord{}
		for _, b := range all {
			by[b.Label] = b
			if keep[b.Label] == exp[b.Label] {
				t.Fatalf("seed %d: %s is %s", seed, b.Label, map[bool]string{true: "both kept and expired", false: "neither kept nor expired"}[keep[b.Label]])
			}
		}
		newestFull := ""
		for _, b := range all {
			if b.Kind == repo.KindFull && b.Label > newestFull {
				newestFull = b.Label
			}
		}
		if !keep[newestFull] {
			t.Fatalf("seed %d: the newest full backup was expired", seed)
		}
		var kept []repo.BackupRecord
		for _, b := range all {
			if keep[b.Label] {
				kept = append(kept, b)
				// no kept backup has an expired ancestor
				for a := b.ParentLabel; a != ""; a = by[a].ParentLabel {
					if exp[a] {
						t.Fatalf("seed %d: kept %s has the expired ancestor %s", seed, b.Label, a)
					}
				}
			}
			if prot[b.Label] && !keep[b.Label] {
				t.Fatalf("seed %d: protected %s was expired", seed, b.Label)
			}
		}
		// every segment that a kept backup needs survives
		var names []string
		for n := uint64(0); n < segNo+8; n++ {
			names = append(names, fmt.Sprintf("00000001%08X%08X", uint32(n/256), uint32(n%256)))
		}
		if err := p.Verify(kept, names); err != nil {
			t.Fatalf("seed %d: %v", seed, err)
		}
		// and the plan is the same when it is computed again
		p2, _ := Compute(Input{Backups: all, Policy: pol, Now: now, Protect: prot})
		if fmt.Sprint(p.Keep, p.Expire) != fmt.Sprint(p2.Keep, p2.Expire) {
			t.Fatalf("seed %d: the plan is not deterministic", seed)
		}
	}
}
