// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package switcher

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/archive"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/jobs"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/settings"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
)

// fakeServer is a server with three instances: a primary of group 0, a standby of group 0 and a copy that is not finished.
type fakeServer struct {
	locals  []Local
	sysid   map[int]string
	managed map[int]*instance.ManagedSettings
	access  map[int]bool
	reloads map[int]int
	notUp   map[int]bool
}

func newFake() *fakeServer {
	return &fakeServer{
		locals: []Local{{ID: 1, Group: 0, Primary: true}, {ID: 2, Group: 0}, {ID: 3, Group: 1, Unfinished: true}},
		sysid:  map[int]string{1: "7001", 2: "7001", 3: "7002"}, managed: map[int]*instance.ManagedSettings{1: {}, 2: {}, 3: {}}, access: map[int]bool{}, reloads: map[int]int{},
		notUp: map[int]bool{},
	}
}

func (f *fakeServer) UpdateManaged(_ context.Context, id int, fn func(*instance.ManagedSettings) error) error {
	return fn(f.managed[id])
}
func (f *fakeServer) SetBackupAccess(id int, on bool) error { f.access[id] = on; return nil }
func (f *fakeServer) Reload(_ context.Context, id int) error {
	if f.notUp[id] {
		return instance.ErrNotRunning
	}
	f.reloads[id]++
	return nil
}
func (f *fakeServer) Locals() []Local { return f.locals }
func (f *fakeServer) SystemIdentifier(_ context.Context, id int) (string, error) {
	s, ok := f.sysid[id]
	if !ok {
		return "", errors.New("no control file")
	}
	return s, nil
}

func helperFile(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "kingres-backup")
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"), 0o755); err != nil { //nolint:gosec // a test file that must be executable
		t.Fatal(err)
	}
	return p
}

func newSwitcher(t *testing.T, f *fakeServer) *Switcher {
	t.Helper()
	return &Switcher{Host: "s1", Helper: helperFile(t), DataDir: t.TempDir(), S: f,
		Pending: func(_ context.Context, id int) ([]string, error) { return []string{"archive_mode"}, nil }}
}

func enableReq() jobs.EnableRequest {
	return jobs.EnableRequest{Repo: jobs.RepoSpec{ID: 1, Name: "main", Kind: "directory", Directory: "/var/lib/kingres/repo", ClusterID: "c1"}, Settings: settings.Defaults()}
}

// The server checks that it can take part before anything is written (design 24): a helper that is missing or cannot be run, an instance whose group the catalog has not
// said yet, one whose system identifier cannot be read.
func TestTheCheckSaysWhyAServerCannotTakePart(t *testing.T) {
	ctx := context.Background()
	f := newFake()
	s := newSwitcher(t, f)
	c, err := s.Check(ctx)
	if err != nil || !c.HelperOK || len(c.Problems) != 0 || c.Instances != 2 || c.SharedWALDevice || c.Server != "s1" {
		t.Fatalf("%+v %v", c, err)
	}

	s.Helper = filepath.Join(t.TempDir(), "missing")
	if c, _ = s.Check(ctx); c.HelperOK || len(c.Problems) != 1 || !strings.Contains(c.Problems[0], "not there") {
		t.Fatalf("a helper that is not there: %+v", c)
	}
	if runtime.GOOS != "windows" {
		p := filepath.Join(t.TempDir(), "kingres-backup")
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		s.Helper = p
		if c, _ = s.Check(ctx); c.HelperOK || len(c.Problems) != 1 || !strings.Contains(c.Problems[0], "execute") {
			t.Fatalf("a helper that cannot be run: %+v", c)
		}
	}
	s = newSwitcher(t, f)
	f.locals[1].Group = -1
	delete(f.sysid, 1)
	c, _ = s.Check(ctx)
	if len(c.Problems) != 2 || !strings.Contains(strings.Join(c.Problems, ";"), "group of instance 2") || !strings.Contains(strings.Join(c.Problems, ";"), "system identifier of instance 1") {
		t.Fatalf("%+v", c)
	}
	s.SharedWAL = func(id int) bool { return id == 2 }
	f.locals[1].Group = 0
	f.sysid[1] = "7001"
	if c, _ = s.Check(ctx); !c.SharedWALDevice || len(c.Problems) != 0 {
		t.Fatalf("%+v", c)
	}
	f.locals = nil
	if c, _ = s.Check(ctx); len(c.Problems) != 1 || !strings.Contains(c.Problems[0], "no finished instance") {
		t.Fatalf("%+v", c)
	}
}

// The switch-on takes the lineage of every finished instance from its group and its system identifier, runs the summarizer in the primary only, leaves the copy that is not
// finished alone, reports what waits for a restart and never restarts anything.
func TestTheSwitchOnStagesTheFinishedInstancesAndSaysWhatWaits(t *testing.T) {
	ctx := context.Background()
	f := newFake()
	s := newSwitcher(t, f)
	rep, err := s.Enable(ctx, enableReq())
	if err != nil {
		t.Fatal(err)
	}
	if rep.Server != "s1" || len(rep.Instances) != 2 {
		t.Fatalf("%+v", rep)
	}
	p, st := rep.Instances[0], rep.Instances[1]
	if p.ID != 1 || p.Role != "primary" || p.Group != 0 || !p.Reloaded || !p.RestartPending || len(p.Pending) != 1 || st.ID != 2 || st.Role != "standby" {
		t.Fatalf("%+v", rep.Instances)
	}
	if f.managed[1].Backup == nil || !f.managed[1].Backup.Summarize || f.managed[2].Backup == nil || f.managed[2].Backup.Summarize || f.managed[3].Backup != nil {
		t.Fatalf("the managed blocks: %+v %+v %+v", f.managed[1].Backup, f.managed[2].Backup, f.managed[3].Backup)
	}
	if !f.access[1] || !f.access[2] || f.access[3] || f.reloads[3] != 0 {
		t.Fatalf("the access rule %v, reloads %v", f.access, f.reloads)
	}
	state, err := archive.ReadState(archive.StatePath(s.DataDir, false, 2))
	if err != nil || state.Lineage.GroupID != 0 || state.Lineage.SystemIdentifier != "7001" || state.State != archive.StateActive || state.Repository.Path != "/var/lib/kingres/repo" {
		t.Fatalf("%+v %v", state, err)
	}

	// an instance that is down takes the block when it starts: nothing is pending for it
	f.notUp[2] = true
	if rep, err = s.Enable(ctx, enableReq()); err != nil || rep.Instances[1].Reloaded || rep.Instances[1].RestartPending {
		t.Fatalf("%+v %v", rep, err)
	}
	// a helper that is not there is refused before anything is written
	g := newFake()
	s2 := newSwitcher(t, g)
	s2.Helper = filepath.Join(t.TempDir(), "missing")
	if _, err := s2.Enable(ctx, enableReq()); err == nil || g.managed[1].Backup != nil {
		t.Fatalf("%v %+v", err, g.managed[1].Backup)
	}
	// a group that is not known is refused whole
	g.locals[0].Group = -1
	s3 := newSwitcher(t, g)
	if _, err := s3.Enable(ctx, enableReq()); err == nil || !strings.Contains(err.Error(), "not known") || g.managed[2].Backup != nil {
		t.Fatalf("%v", err)
	}
}

// The switch-off touches only the instances that have a state file, and sets each to off with an abandon.
func TestTheSwitchOffTouchesOnlyWhatWasSwitchedOn(t *testing.T) {
	ctx := context.Background()
	f := newFake()
	s := newSwitcher(t, f)
	if rep, err := s.Disable(ctx); err != nil || len(rep.Instances) != 0 || f.access[1] || len(f.reloads) != 0 {
		t.Fatalf("a server that was never switched on: %+v %v", rep, err)
	}
	if _, err := s.Enable(ctx, enableReq()); err != nil {
		t.Fatal(err)
	}
	// one instance that was added after the switch-on has no state file
	f.locals = append(f.locals, Local{ID: 4, Group: 2})
	f.sysid[4], f.managed[4] = "7004", &instance.ManagedSettings{}
	rep, err := s.Disable(ctx)
	if err != nil || len(rep.Instances) != 2 {
		t.Fatalf("%+v %v", rep, err)
	}
	for _, id := range []int{1, 2} {
		st, err := archive.ReadState(archive.StatePath(s.DataDir, false, id))
		if err != nil || st.State != archive.StateOff || !st.Abandoned {
			t.Fatalf("instance %d: %+v %v", id, st, err)
		}
		if f.access[id] || f.managed[id].Backup == nil || !f.managed[id].Backup.Off {
			t.Fatalf("instance %d: access %v block %+v", id, f.access[id], f.managed[id].Backup)
		}
	}
	if f.managed[4].Backup != nil {
		t.Fatalf("an instance that was not switched on got a block")
	}
}
