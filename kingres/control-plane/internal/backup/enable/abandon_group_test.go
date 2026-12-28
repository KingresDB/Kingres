// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package enable_test

import (
	"context"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/abandon"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/archive"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/enable"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repo"
)

// An archive abandoned while the group of the instance was not known yet (the journal records group 0) stays abandoned when the group is named.
func TestEnsureKeepsAnAbandonMadeBeforeTheGroupWasKnown(t *testing.T) {
	cfg, lin, m := on(t)
	ensure(t, m, cfg.DataDir, enable.Instance{ID: 101, Lineage: lin, GroupUnknown: true})
	st := state(t, cfg.DataDir, 101)
	st.State, st.Abandoned = archive.StateOff, true
	if err := archive.WriteState(archive.StatePath(cfg.DataDir, false, 101), st); err != nil {
		t.Fatal(err)
	}
	if err := abandon.Append(cfg.DataDir, abandon.Entry{Instance: 101, Kind: abandon.KindArchive, At: time.Now(), Lineage: st.Lineage}); err != nil {
		t.Fatal(err)
	}
	now := repo.Lineage{GroupID: 2, SystemIdentifier: lin.SystemIdentifier}
	ensure(t, m, cfg.DataDir, enable.Instance{ID: 101, Lineage: now})
	if got := state(t, cfg.DataDir, 101); got.State != archive.StateOff || !got.Abandoned {
		t.Fatalf("the abandon was undone: %+v", got)
	}
}

type failingAccess struct {
	*fakeInstances
	fail bool
}

func (f *failingAccess) SetBackupAccess(id int, on bool) error {
	if f.fail {
		return context.DeadlineExceeded
	}
	return f.fakeInstances.SetBackupAccess(id, on)
}

// The change is reported when the access rule cannot be written, so that a running instance is still reloaded, and the rule is written at the next pass.
func TestEnsureReportsTheChangeWhenTheAccessRuleFails(t *testing.T) {
	cfg, lin, m := on(t)
	f := &failingAccess{fakeInstances: m, fail: true}
	in := enable.Instance{ID: 101, Lineage: lin}
	c, err := enable.Ensure(context.Background(), f, cfg.DataDir, in)
	if err == nil || !c.Block {
		t.Fatalf("%+v %v", c, err)
	}
	f.fail = false
	if _, err := enable.Ensure(context.Background(), f, cfg.DataDir, in); err != nil || !m.access[101] {
		t.Fatalf("%v %v", err, m.access)
	}
}
