// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cluster

import (
	"errors"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
)

type fakeTransferOps struct {
	rec       map[int]int64 // the revision of the record of each instance (absent: none)
	writes    int
	reloads   int
	reloadErr error
	writeErr  error
}

func (f *fakeTransferOps) ops(set instance.TransferRules) transferOps {
	return transferOps{
		ids:    []int{1, 2},
		holds:  func(id int) bool { r, ok := f.rec[id]; return ok && r == set.Revision },
		set:    func(id int) error { f.rec[id] = set.Revision; return nil },
		write:  func(id int) error { f.writes++; return f.writeErr },
		reload: func() error { f.reloads++; return f.reloadErr },
	}
}

func TestApplyTransferAccessRepairsAHalfDoneApply(t *testing.T) {
	var st transferState
	f := &fakeTransferOps{rec: map[int]int64{}}
	set := instance.TransferRules{Revision: 5}
	// the record is written, the reload fails
	f.reloadErr = errors.New("reload refused")
	if err := st.apply(set, f.ops(set)); err == nil {
		t.Fatal("a reload that failed must be returned")
	}
	// the retry sees an equal record but must write and reload again
	f.reloadErr = nil
	w, r := f.writes, f.reloads
	if err := st.apply(set, f.ops(set)); err != nil {
		t.Fatal(err)
	}
	if f.writes != w+2 || f.reloads != r+1 {
		t.Errorf("the retry wrote %d and reloaded %d times", f.writes-w, f.reloads-r)
	}
	// a settled set is written again (idempotent) but not reloaded
	r = f.reloads
	if err := st.apply(set, f.ops(set)); err != nil || f.reloads != r {
		t.Errorf("a settled set reloaded: %v %d", err, f.reloads-r)
	}
	// a write that fails is retried the same way
	f.writeErr = errors.New("disk full")
	other := instance.TransferRules{Revision: 6}
	if err := st.apply(other, f.ops(other)); err == nil {
		t.Fatal("a write that failed must be returned")
	}
	f.writeErr = nil
	r = f.reloads
	if err := st.apply(other, f.ops(other)); err != nil || f.reloads != r+1 {
		t.Errorf("after the failed write: %v reloads %d", err, f.reloads-r)
	}
}

func TestApplyTransferAccessRefusesAnOlderRevision(t *testing.T) {
	var st transferState
	f := &fakeTransferOps{rec: map[int]int64{}}
	newer := instance.TransferRules{Revision: 9}
	if err := st.apply(newer, f.ops(newer)); err != nil {
		t.Fatal(err)
	}
	old := instance.TransferRules{Revision: 8}
	w := f.writes
	if err := st.apply(old, f.ops(old)); err == nil {
		t.Fatal("an older revision must be refused")
	}
	if f.writes != w {
		t.Error("an older revision wrote pg_hba.conf")
	}
	if err := st.apply(newer, f.ops(newer)); err != nil {
		t.Errorf("the same revision again is fine: %v", err)
	}
}
