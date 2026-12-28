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
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
)

func on(t *testing.T) (enable.Config, repo.Lineage, *fakeInstances) {
	t.Helper()
	cfg, lin := config(t)
	m := newFake()
	if _, err := enable.Enable(context.Background(), m, cfg, nil, nil); err != nil {
		t.Fatal(err)
	}
	return cfg, lin, m
}

func ensure(t *testing.T, m *fakeInstances, dir string, in enable.Instance) enable.Change {
	t.Helper()
	c, err := enable.Ensure(context.Background(), m, dir, in)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func state(t *testing.T, dir string, id int) archive.State {
	t.Helper()
	st, err := archive.ReadState(archive.StatePath(dir, false, id))
	if err != nil {
		t.Fatal(err)
	}
	return st
}

// A standby that is made again has the state file of its earlier life. Its block, if it names another instance (releases up to 0.5.6 copied the block of the server's own
// instance), is corrected; a missing block is written.
func TestEnsureGivesAnInstanceThatIsMadeAgainItsOwnBlock(t *testing.T) {
	cfg, lin, m := on(t)
	in := enable.Instance{ID: 101, Lineage: lin}
	ensure(t, m, cfg.DataDir, in)
	m.blocks[101] = &instance.BackupBlock{Instance: 1, Helper: cfg.Helper, DataDir: cfg.DataDir, Summarize: true}
	c := ensure(t, m, cfg.DataDir, in)
	if !c.Block || c.WasInstance != 1 || m.blocks[101].Instance != 101 || m.blocks[101].Summarize {
		t.Fatalf("%+v %+v", c, m.blocks[101])
	}
	m.blocks[101] = nil
	if c = ensure(t, m, cfg.DataDir, in); !c.Block || m.blocks[101] == nil || m.blocks[101].Instance != 101 {
		t.Fatalf("a missing block: %+v %+v", c, m.blocks[101])
	}
	if c = ensure(t, m, cfg.DataDir, in); c.Any() {
		t.Fatalf("nothing to do: %+v", c)
	}
}

// The state file of an earlier life of the instance number (another database system, another shard group, another repository) is replaced; one in the state hold is not.
func TestEnsureReplacesTheStateOfAnotherLife(t *testing.T) {
	cfg, lin, m := on(t)
	in := enable.Instance{ID: 101, Lineage: lin}
	ensure(t, m, cfg.DataDir, in)
	for name, now := range map[string]repo.Lineage{
		"another database system": {GroupID: lin.GroupID, SystemIdentifier: "9999"},
		"another shard group":     {GroupID: lin.GroupID + 1, SystemIdentifier: "9999"},
	} {
		c := ensure(t, m, cfg.DataDir, enable.Instance{ID: 101, Lineage: now})
		if st := state(t, cfg.DataDir, 101); !c.State || st.Lineage != now {
			t.Fatalf("%s: %+v %+v", name, c, st.Lineage)
		}
	}
	ensure(t, m, cfg.DataDir, in)
	other := cfg
	other.Repository.RepositoryID = 7
	if _, err := enable.Enable(context.Background(), m, other, nil, nil); err != nil {
		t.Fatal(err)
	}
	if c := ensure(t, m, cfg.DataDir, in); !c.State || state(t, cfg.DataDir, 101).Repository.RepositoryID != 7 {
		t.Fatalf("another repository: %+v", c)
	}
	st := state(t, cfg.DataDir, 101)
	st.State, st.Lineage = archive.StateHold, repo.Lineage{GroupID: 9, SystemIdentifier: "1"}
	if err := archive.WriteState(archive.StatePath(cfg.DataDir, false, 101), st); err != nil {
		t.Fatal(err)
	}
	if c := ensure(t, m, cfg.DataDir, in); c.State || state(t, cfg.DataDir, 101).State != archive.StateHold {
		t.Fatalf("a restore holds: %+v", c)
	}
}

// An abandon that the journal records stays; an off state that a switch-off left for an instance that was removed, and that is made again after the next switch-on, would
// drop its WAL for ever and is replaced.
func TestEnsureKeepsAnAbandonAndNotTheLeftoverOfASwitchOff(t *testing.T) {
	cfg, lin, m := on(t)
	in := enable.Instance{ID: 101, Lineage: lin}
	ensure(t, m, cfg.DataDir, in)
	off := func() {
		st := state(t, cfg.DataDir, 101)
		st.State, st.Abandoned = archive.StateOff, true
		if err := archive.WriteState(archive.StatePath(cfg.DataDir, false, 101), st); err != nil {
			t.Fatal(err)
		}
	}
	off()
	if c := ensure(t, m, cfg.DataDir, in); !c.State || state(t, cfg.DataDir, 101).State != archive.StateActive {
		t.Fatalf("the leftover of a switch-off: %+v", c)
	}
	off()
	if err := abandon.Append(cfg.DataDir, abandon.Entry{Instance: 101, Kind: abandon.KindArchive, At: time.Now(), Lineage: lin}); err != nil {
		t.Fatal(err)
	}
	m.blocks[101] = nil
	if c := ensure(t, m, cfg.DataDir, in); c.State || state(t, cfg.DataDir, 101).State != archive.StateOff {
		t.Fatalf("an abandon: %+v", c)
	}
	if b := m.blocks[101]; b == nil || b.Instance != 101 || b.Summarize {
		t.Fatalf("%+v", b)
	}
}

// Without the file of the switch-on nothing is staged, and a block that names another instance never stays one.
func TestEnsureWithTheFeatureOffNeverLeavesAForeignBlock(t *testing.T) {
	cfg, lin := config(t)
	m := newFake()
	in := enable.Instance{ID: 101, Lineage: lin}
	if c := ensure(t, m, cfg.DataDir, in); c.Any() || m.blocks[101] != nil {
		t.Fatalf("%+v", c)
	}
	m.blocks[101] = &instance.BackupBlock{Instance: 1, Off: true}
	c := ensure(t, m, cfg.DataDir, in)
	if st := state(t, cfg.DataDir, 101); !c.Block || m.blocks[101].Instance != 101 || !m.blocks[101].Off || st.State != archive.StateOff || !st.Abandoned {
		t.Fatalf("%+v %+v %+v", c, m.blocks[101], st)
	}
	m.blocks[102] = &instance.BackupBlock{Instance: 1}
	c = ensure(t, m, cfg.DataDir, enable.Instance{ID: 102, Lineage: lin})
	if m.blocks[102].Instance != 102 || c.State {
		t.Fatalf("a live block: %+v %+v", c, m.blocks[102])
	}
}
