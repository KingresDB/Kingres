// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package repo

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

// R5 (TestRepositoryIdentity): a repository path is bound to one cluster by an identity file and refuses a different one, at the first write.
func TestRepositoryIdentity(t *testing.T) {
	for name, s := range stores(t) {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			id, err := Adopt(ctx, s, "cluster-A", "")
			if err != nil || id.ClusterID != "cluster-A" || id.Format != FormatVersion {
				t.Fatalf("adopting an empty root: %+v %v", id, err)
			}
			if _, err := Adopt(ctx, s, "cluster-A", ""); err != nil {
				t.Fatalf("adopting again with the same identity: %v", err)
			}
			before, _ := s.List(ctx, "")
			if _, err := Adopt(ctx, s, "cluster-B", ""); !errors.Is(err, ErrBelongsToAnotherCluster) {
				t.Fatalf("a second cluster on a used path: %v", err)
			}
			if after, _ := s.List(ctx, ""); len(after) != len(before) {
				t.Fatal("the refused adoption wrote something")
			}
			if _, err := Adopt(ctx, s, "", ""); err == nil {
				t.Fatal("an empty cluster id was accepted")
			}
		})
	}
}

func TestAdoptRefusesAFolderOfOtherFiles(t *testing.T) {
	for name, s := range stores(t) {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			_, _ = s.Put(ctx, "photos/a.jpg", strings.NewReader("x"), PutOptions{})
			if _, err := Adopt(ctx, s, "c", ""); !errors.Is(err, ErrNotEmptyNoIdentity) {
				t.Fatalf("a folder with files and no identity file: %v", err)
			}
			if _, err := s.Stat(ctx, IdentityKey); !errors.Is(err, ErrNotExist) {
				t.Fatal("the identity file was written into a folder that holds other files")
			}
		})
	}
}

func TestAdoptRefusesAnIdentityOfANewerFormatAndDamage(t *testing.T) {
	ctx := context.Background()
	s := NewMemStore()
	_, _ = s.Put(ctx, IdentityKey, strings.NewReader(`{"format":99,"clusterId":"c"}`), PutOptions{})
	if _, err := Adopt(ctx, s, "c", ""); !errors.Is(err, ErrIdentityUnreadable) {
		t.Fatalf("a newer format: %v", err)
	}
	_, _ = s.Put(ctx, IdentityKey, strings.NewReader(`not json`), PutOptions{})
	if _, err := Adopt(ctx, s, "c", ""); !errors.Is(err, ErrIdentityUnreadable) {
		t.Fatalf("a damaged file: %v", err)
	}
}

// Two clusters that adopt the same empty path at the same time cannot both win.
func TestTwoClustersAdoptingTheSamePathAtOnce(t *testing.T) {
	for name, s := range stores(t) {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			var wg sync.WaitGroup
			errs := make([]error, 8)
			for i := range errs {
				wg.Add(1)
				go func() {
					defer wg.Done()
					_, errs[i] = Adopt(ctx, s, fmt.Sprintf("cluster-%d", i), "")
				}()
			}
			wg.Wait()
			wins := 0
			for _, e := range errs {
				switch {
				case e == nil:
					wins++
				case !errors.Is(e, ErrBelongsToAnotherCluster):
					t.Errorf("an adopter failed in another way: %v", e)
				}
			}
			if wins != 1 {
				t.Fatalf("%d clusters adopted the same path", wins)
			}
		})
	}
}

// R10 (TestRepositoryAcceptance): each failing step is seen, and nothing but the identity file is left behind.
func TestRepositoryAcceptance(t *testing.T) {
	ctx := context.Background()
	opts := ProbeOptions{Server: "s1", ClusterID: "c", SkipThroughput: true}

	t.Run("healthy", func(t *testing.T) {
		s := NewMemStore()
		if _, err := Adopt(ctx, s, "c", ""); err != nil {
			t.Fatal(err)
		}
		res := Probe(ctx, s, opts)
		if !res.OK || res.FirstError() != "" || res.Identity == nil || res.Identity.ClusterID != "c" {
			t.Fatalf("%+v", res)
		}
		names := []string{}
		for _, st := range res.Steps {
			names = append(names, st.Name)
		}
		want := []string{StepReach, StepWrite, StepRead, StepList, StepDelete, StepGone, StepIdentity}
		if strings.Join(names, ",") != strings.Join(want, ",") {
			t.Fatalf("steps %v, want %v", names, want)
		}
		objs, _ := s.List(ctx, "")
		if len(objs) != 1 || objs[0].Key != IdentityKey {
			t.Fatalf("the probe left %v behind", objs)
		}
	})

	for _, tc := range []struct{ op, step string }{{"children", StepReach}, {"put", StepWrite}, {"get", StepRead}, {"delete", StepDelete}} {
		t.Run("fails at "+tc.op, func(t *testing.T) {
			s := NewMemStore()
			_, _ = Adopt(ctx, s, "c", "")
			s.Fail = func(op, key string) error {
				if op == tc.op && key != IdentityKey {
					return errors.New("refused by the test")
				}
				return nil
			}
			res := Probe(ctx, s, opts)
			if res.OK || !strings.HasPrefix(res.FirstError(), tc.step) {
				t.Fatalf("a failing %s: %+v", tc.op, res)
			}
		})
	}

	t.Run("a marker that cannot be deleted is tried again at the end", func(t *testing.T) {
		s := NewMemStore()
		_, _ = Adopt(ctx, s, "c", "")
		calls := 0
		s.Fail = func(op, key string) error {
			if op == "delete" {
				calls++
				if calls == 1 {
					return errors.New("first delete refused")
				}
			}
			return nil
		}
		res := Probe(ctx, s, opts)
		if res.OK || !strings.HasPrefix(res.FirstError(), StepDelete) {
			t.Fatalf("%+v", res)
		}
		if objs, _ := s.List(ctx, ProbeDir+"/"); len(objs) != 0 {
			t.Fatalf("the marker was left behind: %v", objs)
		}
	})

	t.Run("the listing does not show the marker", func(t *testing.T) {
		s := &hidingStore{MemStore: NewMemStore()}
		_, _ = Adopt(ctx, s, "c", "")
		res := Probe(ctx, s, opts)
		if res.OK || !strings.HasPrefix(res.FirstError(), StepList) {
			t.Fatalf("%+v", res)
		}
	})

	t.Run("another cluster's identity", func(t *testing.T) {
		s := NewMemStore()
		_, _ = Adopt(ctx, s, "other", "")
		res := Probe(ctx, s, opts)
		if res.OK || !strings.HasPrefix(res.FirstError(), StepIdentity) || !strings.Contains(res.FirstError(), "another cluster") {
			t.Fatalf("%+v", res)
		}
	})

	t.Run("not adopted yet is not a failure", func(t *testing.T) {
		res := Probe(ctx, NewMemStore(), opts)
		if !res.OK {
			t.Fatalf("%+v", res)
		}
	})

	t.Run("throughput", func(t *testing.T) {
		s := NewMemStore()
		res := Probe(ctx, s, ProbeOptions{Server: "s1", ThroughputBytes: 2 << 20})
		if !res.OK || res.WriteBytesPerSec <= 0 || res.ReadBytesPerSec <= 0 {
			t.Fatalf("%+v", res)
		}
		if objs, _ := s.List(ctx, ""); len(objs) != 0 {
			t.Fatalf("the throughput object was left: %v", objs)
		}
	})
}

type hidingStore struct{ *MemStore }

func (h *hidingStore) List(ctx context.Context, prefix string) ([]ObjectInfo, error) {
	if strings.HasPrefix(prefix, ProbeDir) {
		return nil, nil
	}
	return h.MemStore.List(ctx, prefix)
}

type noWriteStore struct{ *MemStore }

func (noWriteStore) CheckOpenForWrite(context.Context, string) error {
	return errors.New("permission denied")
}

func TestSharedMarkers(t *testing.T) {
	ctx := context.Background()
	s := NewMemStore()
	if err := WriteSharedMarker(ctx, s, "s1"); err != nil {
		t.Fatal(err)
	}
	fs := CheckSharedMarkers(ctx, s, []string{"s1", "s2"})
	if fs[0].Err != nil || fs[1].Err == nil || !fs[1].NotShared {
		t.Fatalf("%+v", fs)
	}
	// a server whose user id cannot open what another server created (design 8.3 item 5)
	ns := noWriteStore{s}
	fs = CheckSharedMarkers(ctx, ns, []string{"s1"})
	if !fs[0].OwnerMismatch || fs[0].Err == nil {
		t.Fatalf("%+v", fs)
	}
	// a directory store checks it for real
	d, _ := NewDirStore(t.TempDir(), DirOptions{})
	_ = WriteSharedMarker(ctx, d, "s1")
	if fs := CheckSharedMarkers(ctx, d, []string{"s1"}); fs[0].Err != nil {
		t.Fatalf("%+v", fs)
	}
}

func TestParseWALName(t *testing.T) {
	good := map[string]WALKind{
		"000000010000000000000001":                 WALSegment,
		"000000010000000000000001.partial":         WALPartial,
		"00000002.history":                         WALHistory,
		"000000010000000000000001.00000028.backup": WALBackupLabel,
		"0000000A000000FF000000FE":                 WALSegment,
	}
	for n, k := range good {
		w, err := ParseWALName(n)
		if err != nil || w.Kind != k || w.Name != n {
			t.Errorf("%s: %+v %v", n, w, err)
		}
	}
	for _, n := range []string{"", "../000000010000000000000001", "a/000000010000000000000001", "000000010000000000000001/", "00000001000000000000000g", "000000010000000000000001.PARTIAL",
		"0000000100000000000000010", "00000001.hist", "000000010000000000000001\x00", "000000010000000000000a01", "000000010000000000000001.ready", ".history", "0000000x.history"} {
		if _, err := ParseWALName(n); !errors.Is(err, ErrBadWALName) {
			t.Errorf("%q was accepted: %v", n, err)
		}
	}
	w, _ := ParseWALName("0000000A000000FF000000FE")
	if w.Timeline != 10 || w.LogID != 255 || w.SegID != 254 {
		t.Fatalf("%+v", w)
	}
	l := Lineage{GroupID: 3, SystemIdentifier: "7123456789012345678"}
	if got := ArchiveKey(l, w, ".gz"); got != "archive/3-7123456789012345678/0000000A/0000000A000000FF000000FE.gz" {
		t.Fatalf("%s", got)
	}
	h, _ := ParseWALName("00000002.history")
	if got := ArchiveKey(l, h, ""); got != "archive/3-7123456789012345678/00000002/00000002.history" {
		t.Fatalf("%s", got)
	}
}

func TestLSNAndSegments(t *testing.T) {
	lsn, err := ParseLSN("1/2A000028")
	if err != nil || lsn != 0x12A000028 || FormatLSN(lsn) != "1/2A000028" {
		t.Fatalf("%x %v", lsn, err)
	}
	for _, bad := range []string{"", "12", "x/1", "1/zz", "100000000/1"} {
		if _, err := ParseLSN(bad); err == nil {
			t.Errorf("%q", bad)
		}
	}
	if got := SegmentName(1, 0x12A000028, 16<<20); got != "00000001000000010000002A" {
		t.Fatalf("%s", got)
	}
	// a segment of 64 MiB has 64 segments in a log
	if got := SegmentName(2, 0x100000000+3*(64<<20), 64<<20); got != "000000020000000100000003" {
		t.Fatalf("%s", got)
	}
	r := []WALRange{{Timeline: 1, StartLSN: "0/2000028", EndLSN: "0/4000100"}}
	got, err := RequiredSegments(r, 16<<20)
	if err != nil || strings.Join(got, ",") != "000000010000000000000002,000000010000000000000003,000000010000000000000004" {
		t.Fatalf("%v %v", got, err)
	}
	// an end exactly on a segment boundary does not need the segment that begins there
	r = []WALRange{{Timeline: 1, StartLSN: "0/2000028", EndLSN: "0/4000000"}}
	if got, _ := RequiredSegments(r, 16<<20); len(got) != 2 {
		t.Fatalf("%v", got)
	}
	// two ranges (a backup that crosses a timeline switch)
	r = []WALRange{{Timeline: 1, StartLSN: "0/2000028", EndLSN: "0/3000000"}, {Timeline: 2, StartLSN: "0/3000000", EndLSN: "0/3000100"}}
	if got, _ := RequiredSegments(r, 16<<20); strings.Join(got, ",") != "000000010000000000000002,000000020000000000000003" {
		t.Fatalf("%v", got)
	}
	if _, err := RequiredSegments([]WALRange{{Timeline: 1, StartLSN: "0/5", EndLSN: "0/1"}}, 16<<20); err == nil {
		t.Fatal("a range that ends before it starts")
	}
	if _, err := RequiredSegments(nil, 3); err == nil {
		t.Fatal("a segment size that is not a power of two")
	}
}

func TestLabels(t *testing.T) {
	ts := time.Date(2026, 12, 1, 13, 4, 5, 0, time.UTC)
	if NewLabel(ts, false) != "20261201T130405Z-F" || NewLabel(ts, true) != "20261201T130405Z-I" {
		t.Fatal(NewLabel(ts, false))
	}
	for _, ok := range []string{"20261201T130405Z-F", "20261201T130405Z-I"} {
		if ValidLabel(ok) != nil {
			t.Error(ok)
		}
	}
	for _, bad := range []string{"", "../x", "20261201T130405Z", "20261201T130405Z-X", "20261201T130405Z-F/x"} {
		if ValidLabel(bad) == nil {
			t.Errorf("%q", bad)
		}
	}
	for _, in := range []string{"base/1/1259", "backup_label", "pg_wal/"} {
		if _, err := CleanMemberName(in); err != nil {
			t.Errorf("%q: %v", in, err)
		}
	}
	for _, in := range []string{"", "/etc/passwd", "../x", "a/../../b", "a/./b", "./", "a//b", "x.kmeta"} {
		if _, err := CleanMemberName(in); err == nil {
			t.Errorf("tar member %q was accepted", in)
		}
	}
	if n, _ := CleanMemberName("./base/1/2"); n != "base/1/2" {
		t.Error(n)
	}
}

func TestInspectArchive(t *testing.T) {
	ctx := context.Background()
	s := NewMemStore()
	l := Lineage{GroupID: 0, SystemIdentifier: "1"}
	put := func(name, ext string) {
		w, err := ParseWALName(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.Put(ctx, ArchiveKey(l, w, ext), strings.NewReader("x"), PutOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	put("000000010000000000000001", "")
	put("000000010000000000000002", ".gz")
	put("000000010000000000000004", "") // 3 is missing
	put("000000010000000000000004.partial", "")
	put("00000002.history", "")
	put("000000020000000000000004", "")
	put("000000020000000000000005", "")
	tls, err := InspectArchive(ctx, s, l, 16<<20)
	if err != nil || len(tls) != 2 {
		t.Fatalf("%+v %v", tls, err)
	}
	if t1 := tls[0]; t1.Timeline != 1 || t1.Count != 3 || t1.First != "000000010000000000000001" || t1.Last != "000000010000000000000004" || len(t1.Gaps) != 1 || t1.Gaps[0] != "000000010000000000000003" {
		t.Fatalf("%+v", t1)
	}
	// timeline 2 starts at the segment where it branched: no gap before its first
	if t2 := tls[1]; t2.Timeline != 2 || t2.Count != 2 || len(t2.Gaps) != 0 {
		t.Fatalf("%+v", t2)
	}
	if ok, _ := HasWAL(ctx, s, l, "000000010000000000000002"); !ok {
		t.Fatal("HasWAL does not see a .gz object")
	}
	if ok, _ := HasWAL(ctx, s, l, "000000010000000000000003"); ok {
		t.Fatal("HasWAL sees a missing segment")
	}
	if _, err := HasWAL(ctx, s, l, "../x"); err == nil {
		t.Fatal("HasWAL accepted a bad name")
	}
	ls, err := Lineages(ctx, s)
	if err != nil || len(ls) != 1 || ls[0] != l {
		t.Fatalf("%v %v", ls, err)
	}
}

func TestBackupRecordsAndSweep(t *testing.T) {
	ctx := context.Background()
	s := NewMemStore()
	l := Lineage{GroupID: 1, SystemIdentifier: "42"}
	rec := BackupRecord{Lineage: l, Label: "20261201T000001Z-F", Kind: KindFull, PGMajor: 18, WALRanges: []WALRange{{1, "0/2000028", "0/2000100"}}, Files: 1}
	// files first, the complete marker last: until it is written the backup is not complete
	_, _ = s.Put(ctx, BackupDataKey(l, rec.Label, "backup_label"), strings.NewReader("x"), PutOptions{})
	if _, err := ReadBackup(ctx, s, l, rec.Label); !errors.Is(err, ErrBackupIncomplete) {
		t.Fatalf("a backup without its marker: %v", err)
	}
	if err := WriteBackupComplete(ctx, s, rec); err != nil {
		t.Fatal(err)
	}
	got, err := ReadBackup(ctx, s, l, rec.Label)
	if err != nil || got.Label != rec.Label || got.Format != FormatVersion || len(got.WALRanges) != 1 {
		t.Fatalf("%+v %v", got, err)
	}
	// a second backup that failed halfway
	_, _ = s.Put(ctx, BackupDataKey(l, "20261201T000002Z-F", "base/1/1"), strings.NewReader("x"), PutOptions{})
	complete, incomplete, err := ListBackups(ctx, s, l)
	if err != nil || len(complete) != 1 || len(incomplete) != 1 || incomplete[0] != "20261201T000002Z-F" {
		t.Fatalf("%v %v %v", complete, incomplete, err)
	}
	gone, err := SweepIncomplete(ctx, s, l, map[string]bool{"20261201T000002Z-F": true})
	if err != nil || len(gone) != 0 {
		t.Fatalf("a backup that is running was swept: %v %v", gone, err)
	}
	gone, err = SweepIncomplete(ctx, s, l, nil)
	if err != nil || len(gone) != 1 {
		t.Fatalf("%v %v", gone, err)
	}
	if objs, _ := s.List(ctx, BackupPrefix(l, "20261201T000002Z-F")); len(objs) != 0 {
		t.Fatalf("objects of the failed backup are left: %v", objs)
	}
	if _, err := ReadBackup(ctx, s, l, rec.Label); err != nil {
		t.Fatalf("the sweep removed a complete backup: %v", err)
	}
	// the catalogue object
	if _, err := WriteCatalog(ctx, s, time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), "backup", "x", rec); err != nil {
		t.Fatal(err)
	}
	cs, err := ReadCatalog(ctx, s)
	if err != nil || len(cs) != 1 || cs[0].Kind != "backup" {
		t.Fatalf("%+v %v", cs, err)
	}
}
