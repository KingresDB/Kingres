// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package hostcheck

import (
	"os"
	"path/filepath"
	"testing"
)

func put(t *testing.T, root, rel, content string) {
	t.Helper()
	p := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestReadFindsEveryFigure(t *testing.T) {
	root := t.TempDir()
	put(t, root, "proc/meminfo", "MemTotal:       65536000 kB\nMemFree: 1 kB\nHugePages_Total:    1200\nHugePages_Free:      900\nHugePages_Rsvd:       50\nHugePages_Surp:        0\nHugepagesize:       2048 kB\n")
	put(t, root, "sys/kernel/mm/transparent_hugepage/enabled", "always [madvise] never\n")
	put(t, root, "sys/kernel/mm/transparent_hugepage/defrag", "always defer defer+madvise [madvise] never\n")
	put(t, root, "proc/sys/vm/swappiness", "60\n")
	put(t, root, "proc/sys/vm/overcommit_memory", "0\n")
	put(t, root, "proc/sys/vm/overcommit_ratio", "50\n")
	h := Read(root)
	if *h.HugePagesTotal != 1200 || *h.HugePagesFree != 900 || *h.PageSizeKiB != 2048 || *h.MemTotalKiB != 65536000 {
		t.Errorf("meminfo: %+v", h)
	}
	if *h.THPEnabled != "madvise" || *h.THPDefrag != "madvise" || *h.Swappiness != 60 || *h.OvercommitMemory != 0 || *h.OvercommitRatio != 50 {
		t.Errorf("sys: %v %v %v", *h.THPEnabled, *h.Swappiness, *h.OvercommitMemory)
	}
	if n := h.InUse(); n == nil || *n != 1200-900+50 {
		t.Errorf("in use %v", n)
	}
	if got := h.MaxReservableBytes(); got != 65536000*1024*60/100 {
		t.Errorf("60 percent: %d", got)
	}
}

// A figure that cannot be read is nil, never zero (a container where /proc/sys is hidden).
func TestAMissingFileIsNilNotZero(t *testing.T) {
	root := t.TempDir()
	put(t, root, "proc/meminfo", "MemTotal: 1000 kB\n")
	h := Read(root)
	if h.HugePagesTotal != nil || h.Swappiness != nil || h.OvercommitMemory != nil || h.THPEnabled != nil || h.InUse() != nil {
		t.Errorf("a missing figure is not nil: %+v", h)
	}
	if h.PageSizeKiB != nil {
		t.Error("page size invented")
	}
	if r := h.Recommendations(nil); len(r) != 0 {
		t.Errorf("recommendations for an unreadable host: %+v", r)
	}
	if empty := Read(filepath.Join(root, "nowhere")); empty.MemTotalKiB != nil {
		t.Error("a missing root has a memory figure")
	}
}

func TestReservationAndRecommendations(t *testing.T) {
	if got := Reservation([]int64{1000, 500, -1, 0}); got != 1001+501 {
		t.Errorf("reservation %d", got)
	}
	if Reservation(nil) != 0 {
		t.Error("nothing needed, something reserved")
	}
	root := t.TempDir()
	put(t, root, "proc/meminfo", "HugePages_Total: 100\nHugePages_Free: 100\n")
	put(t, root, "proc/sys/vm/overcommit_memory", "2\n")
	rs := Read(root).Recommendations([]int64{1000})
	if len(rs) != 2 || rs[0].Key != "vm.nr_hugepages" || rs[0].Recommended != "1001" || *rs[0].Current != "100" {
		t.Fatalf("recommendations: %+v", rs)
	}
	if rs[1].Key != "vm.overcommit_memory" || rs[1].Recommended != "2" {
		t.Errorf("overcommit: %+v", rs[1])
	}
	put(t, root, "proc/meminfo", "HugePages_Total: 5000\nHugePages_Free: 5000\n")
	if r := Read(root).Recommendations([]int64{1000}); r[0].Text != "The host has reserved enough huge pages for the instances of this server." {
		t.Errorf("enough pages: %q", r[0].Text)
	}
}
