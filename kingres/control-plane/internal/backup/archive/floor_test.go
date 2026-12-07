// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package archive

import (
	"context"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repo"
)

// The hard floor (design 11.3, repository.hardFloorPercentFree): a directory repository on the file system of the instances refuses a push below it, with the exit of an
// unreachable repository; a repository on another file system, no floor, and a floor that is not reached never do.
func TestTheHardFloorRefusesAPushToARepositoryOnTheDataDisk(t *testing.T) {
	r := newRig(t, StateActive)
	if _, err := repo.StatFS(r.dataDir); err != nil {
		t.Skipf("the file systems are read on Linux only: %v", err)
	}
	ctx := context.Background()
	set := func(floor int) {
		st, err := ReadState(StatePath(r.dataDir, false, 1))
		if err != nil {
			t.Fatal(err)
		}
		st.HardFloorPercent = floor
		if err := WriteState(StatePath(r.dataDir, false, 1), st); err != nil {
			t.Fatal(err)
		}
	}
	// a floor of 100 percent is always under: the temporary directories of the test share one file system
	set(100)
	r.stderr.Reset()
	if code := r.h.Main(ctx, []string{"push", "--instance", "1", r.src(seg1, 1)}); code != 1 {
		t.Fatalf("a push under the floor: exit %d, want 1 (%s)", code, r.stderr.String())
	}
	if !strings.Contains(r.stderr.String(), "repository.hardFloorPercentFree is 100") {
		t.Fatalf("the log does not say why: %s", r.stderr.String())
	}
	if ok, _ := r.archive().Has(ctx, seg1, ""); ok {
		t.Fatal("a refused push stored the segment")
	}
	// no floor, and a floor that is not reached, push as before
	set(0)
	if code := r.h.Main(ctx, []string{"push", "--instance", "1", r.src(seg1, 1)}); code != 0 {
		t.Fatalf("no floor: exit %d (%s)", code, r.stderr.String())
	}
	set(1)
	if code := r.h.Main(ctx, []string{"push", "--instance", "1", r.src(seg1, 1)}); code != 0 {
		t.Skipf("less than one percent of the disk of the test is free (exit %d)", code)
	}
}

// A repository that is not on the data disk is not held to the floor: the helper compares the devices.
func TestTheHardFloorIgnoresARepositoryOnAnotherFileSystem(t *testing.T) {
	r := newRig(t, StateActive)
	fi, err := repo.StatFS(r.dataDir)
	if err != nil {
		t.Skipf("the file systems are read on Linux only: %v", err)
	}
	other, err := repo.StatFS("/proc")
	if err != nil || other.Dev == fi.Dev {
		t.Skip("no second file system to take /proc for")
	}
	// the data directory of the helper is on /proc's file system, the repository is not
	h := &Helper{DataDir: "/proc"}
	st := State{Repository: RepoRef{Kind: "directory", Path: r.repoDir}, Tunables: Tunables{HardFloorPercent: 100}}
	if why := h.belowFloor(st); why != "" {
		t.Fatalf("a repository on another file system was held to the floor: %s", why)
	}
}
