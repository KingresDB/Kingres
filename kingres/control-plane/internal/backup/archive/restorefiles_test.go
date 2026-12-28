// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package archive

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestEveryRestoredInstanceHasItsOwnStateAndForeignWALIsRefused(t *testing.T) {
	r := newRig(t, StateActive)
	ctx := context.Background()
	own, err := strconv.ParseUint(lin.SystemIdentifier, 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	seg := writeSeg(t, t.TempDir(), seg1, walPage(own))
	if code := r.h.Main(ctx, []string{"push", "--instance", "1", seg}); code != 0 {
		t.Fatal(r.stderr.String())
	}
	st, err := ReadState(StatePath(r.dataDir, false, 1))
	if err != nil {
		t.Fatal(err)
	}
	if err := WriteState(RestoreStatePath(r.dataDir, 7, 100), st); err != nil {
		t.Fatal(err)
	}
	other := st
	other.Lineage.GroupID, other.Lineage.SystemIdentifier = st.Lineage.GroupID+1, strconv.FormatUint(own+1, 10)
	if err := WriteState(RestoreStatePath(r.dataDir, 7, 101), other); err != nil {
		t.Fatal(err)
	}
	// a state file of a release up to 0.5.6: no instance, and the lineage of another group
	wrong := st
	wrong.Lineage.SystemIdentifier = other.Lineage.SystemIdentifier
	if err := WriteState(RestoreStatePath(r.dataDir, 7, 0), wrong); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(t.TempDir(), "RECOVERYXLOG")
	fetch := func(args ...string) int {
		_ = os.Remove(dest)
		return r.h.Main(ctx, append(append([]string{"fetch", "--restore", "7"}, args...), seg1, dest))
	}
	if code := fetch("--instance", "100"); code != ExitOK {
		t.Fatalf("its own lineage: %d %s", code, r.stderr.String())
	}
	if code := fetch("--instance", "101"); code == ExitOK {
		t.Fatal("the lineage of the other instance holds no such segment")
	}
	// the legacy file names the lineage of another system, whose archive here is empty: not the segment of instance 100
	if code := fetch(); code == ExitOK {
		t.Fatal("the legacy state file must not read the segment of another lineage")
	}
	// a segment of another system in the lineage is never handed to PostgreSQL
	foreign := st
	foreign.Lineage.SystemIdentifier = strconv.FormatUint(own+2, 10)
	a := r.archive()
	a.Lineage = foreign.Lineage
	if _, err := a.Push(ctx, seg, seg1); err != nil {
		t.Fatal(err)
	}
	if err := WriteState(RestoreStatePath(r.dataDir, 7, 102), foreign); err != nil {
		t.Fatal(err)
	}
	if code := fetch("--instance", "102"); code != ExitFatal || !strings.Contains(r.stderr.String(), "refused: the segment") {
		t.Fatalf("foreign: %d %s", code, r.stderr.String())
	}
	if _, err := os.Stat(dest); err == nil {
		t.Fatal("the foreign segment was left at the destination")
	}
}

func TestTheStateFilesOfRestoresGoWithTheirRestore(t *testing.T) {
	data := t.TempDir()
	st := State{State: StateActive}
	scratch := filepath.Join(data, "restore-scratch", "r-1")
	if err := os.MkdirAll(scratch, 0o700); err != nil {
		t.Fatal(err)
	}
	ids := map[int]bool{}
	for range 3 {
		s := st
		s.ScratchDir = scratch
		id, err := ClaimScratchState(data, s)
		if err != nil || ids[id] || id < scratchFirstID {
			t.Fatal(id, err)
		}
		ids[id] = true
	}
	for _, p := range []string{RestoreStatePath(data, 7, 0), RestoreStatePath(data, 7, 100), RestoreStatePath(data, 7, 101), RestoreStatePath(data, 71, 100)} {
		if err := WriteState(p, st); err != nil {
			t.Fatal(err)
		}
	}
	count := func() int {
		files, _ := filepath.Glob(filepath.Join(data, "backup", "restores", "*.json"))
		return len(files)
	}
	if n, err := SweepRestoreStates(data, true); err != nil || n != 0 {
		t.Fatal("a restore under way and a scratch directory that is there keep their files:", n, err)
	}
	if err := RemoveRestoreStates(data, 7); err != nil || count() != 4 {
		t.Fatal(err, count())
	}
	if n, err := SweepRestoreStates(data, false); err != nil || n != 1 || count() != 3 {
		t.Fatal(n, err, count())
	}
	if err := os.RemoveAll(scratch); err != nil {
		t.Fatal(err)
	}
	if n, err := SweepRestoreStates(data, true); err != nil || n != 3 || count() != 0 {
		t.Fatal(n, err, count())
	}
}
