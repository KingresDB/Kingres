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
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/enable"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/jobs"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repo"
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
	// failReload is how many reloads of an instance fail before one succeeds.
	failReload map[int]int
}

func newFake() *fakeServer {
	return &fakeServer{
		locals: []Local{{ID: 1, Group: 0, Primary: true}, {ID: 2, Group: 0}, {ID: 3, Group: 1, Unfinished: true}},
		sysid:  map[int]string{1: "7001", 2: "7001", 3: "7002", 4: "7004"}, managed: map[int]*instance.ManagedSettings{1: {}, 2: {}, 3: {}, 4: {}}, access: map[int]bool{}, reloads: map[int]int{},
		notUp: map[int]bool{},
	}
}

func (f *fakeServer) UpdateManaged(_ context.Context, id int, fn func(*instance.ManagedSettings) error) error {
	return fn(f.managed[id])
}
func (f *fakeServer) SetBackupAccess(id int, on bool) error { f.access[id] = on; return nil }
func (f *fakeServer) Reload(_ context.Context, id int) error {
	if f.failReload[id] > 0 {
		f.failReload[id]--
		return errors.New("pg_ctl reload failed")
	}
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
	// the reading of the shared device is carried when the server can give it (design 9.4a, rule 1), only for the instances on the device
	var gotOn []Local
	s.WalSpace = func(_ context.Context, on []Local) (WalSpace, error) {
		gotOn = on
		return WalSpace{Device: "/dev/sdb1 xfs", FreeBytes: 9 << 30, NeedBytes: 5 << 30}, nil
	}
	c, _ = s.Check(ctx)
	if len(gotOn) != 1 || gotOn[0].ID != 2 || c.WalDevice != "/dev/sdb1 xfs" || c.WalFreeBytes != 9<<30 || c.WalNeedBytes != 5<<30 || c.WalInstances != 1 || len(c.Problems) != 0 {
		t.Fatalf("%+v %+v", c, gotOn)
	}
	s.WalSpace = func(context.Context, []Local) (WalSpace, error) { return WalSpace{}, errors.New("no root") }
	if c, _ = s.Check(ctx); len(c.Problems) != 1 || !strings.Contains(c.Problems[0], "shared WAL device cannot be read: no root") || c.WalInstances != 0 {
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

// An instance that is made after the switch-on is staged by the step before its start, with the group and the system identifier of its own role, and the step refuses a
// start that it cannot stage (design 9.3).
func TestProvisionStagesAnInstanceThatIsMadeAfterTheSwitchOn(t *testing.T) {
	f := newFake()
	s := newSwitcher(t, f)
	ctx := context.Background()
	// the switch-off state of the server: nothing is staged
	if err := s.Provision(ctx, 2); err != nil || f.managed[2].Backup != nil {
		t.Fatalf("a server that is off: %v %+v", err, f.managed[2].Backup)
	}
	// the switch-on of a server with one instance; instance 2 is made later (a new standby of group 0)
	f.locals = []Local{{ID: 1, Group: 0, Primary: true}}
	if _, err := s.Enable(ctx, enableReq()); err != nil {
		t.Fatal(err)
	}
	f.locals = []Local{{ID: 1, Group: 0, Primary: true}, {ID: 2, Group: 0}, {ID: 3, Group: 1, Unfinished: true}, {ID: 4, Group: -1}}
	if err := s.Provision(ctx, 2); err != nil {
		t.Fatal(err)
	}
	st, err := archive.ReadState(archive.StatePath(s.DataDir, false, 2))
	if err != nil || st.Lineage.GroupID != 0 || st.Lineage.SystemIdentifier != "7001" || st.State != archive.StateActive {
		t.Fatalf("%+v %v", st, err)
	}
	if b := f.managed[2].Backup; b == nil || b.Summarize || !f.access[2] {
		t.Fatalf("the standby: %+v %v", b, f.access[2])
	}
	// a copy that is not finished is left alone, an instance whose group is not known and one whose identifier cannot be read are refused
	if err := s.Provision(ctx, 3); err != nil || f.managed[3].Backup != nil {
		t.Fatalf("an unfinished copy: %v %+v", err, f.managed[3].Backup)
	}
	// an instance whose group is not known is armed in the state awaitGroup (it keeps its WAL), and completed once the group is named
	if err := s.Provision(ctx, 4); err != nil {
		t.Fatalf("an instance whose group is not known: %v", err)
	}
	st4, err := archive.ReadState(archive.StatePath(s.DataDir, false, 4))
	if err != nil || st4.State != archive.StateAwaitGroup || f.managed[4].Backup == nil || !f.access[4] {
		t.Fatalf("awaiting the group: %+v %v %+v", st4, err, f.managed[4])
	}
	if done, err := s.CompleteGroups(ctx); err != nil || len(done) != 0 {
		t.Fatalf("the group is still unknown: %v %v", done, err)
	}
	f.locals[3].Group = 7
	if done, err := s.CompleteGroups(ctx); err != nil || len(done) != 1 || done[0] != 4 {
		t.Fatalf("the group is named: %v %v", done, err)
	}
	if st4, err = archive.ReadState(archive.StatePath(s.DataDir, false, 4)); err != nil || st4.State != archive.StateActive || st4.Lineage.GroupID != 7 || st4.Lineage.SystemIdentifier == "" {
		t.Fatalf("completed: %+v %v", st4, err)
	}
	if done, err := s.CompleteGroups(ctx); err != nil || len(done) != 0 {
		t.Fatalf("a second pass: %v %v", done, err)
	}
	f.locals = append(f.locals, Local{ID: 5, Group: 2})
	f.managed[5] = &instance.ManagedSettings{}
	if err := s.Provision(ctx, 5); err == nil || f.managed[5].Backup != nil {
		t.Fatalf("an instance whose identifier cannot be read: %v %+v", err, f.managed[5].Backup)
	}
	// an instance that is not on this server is none of its business
	if err := s.Provision(ctx, 99); err != nil {
		t.Fatal(err)
	}
	// after the switch-off the server is off again
	f.locals = []Local{{ID: 1, Group: 0, Primary: true}, {ID: 2, Group: 0}}
	if _, err := s.Disable(ctx); err != nil {
		t.Fatal(err)
	}
	f.managed[2].Backup, f.managed[6] = nil, &instance.ManagedSettings{}
	f.locals = append(f.locals, Local{ID: 6, Group: 0})
	f.sysid[6] = "7001"
	if err := s.Provision(ctx, 6); err != nil || f.managed[6].Backup != nil {
		t.Fatalf("after the switch-off: %v %+v", err, f.managed[6].Backup)
	}
}

// A server that joins after the switch-on is given the file of the archive with its own helper, and then stages the instance it makes at its first start; a server with no
// helper refuses the file (it could not archive).
func TestPutStateWritesTheFileWithTheHelperOfThisServer(t *testing.T) {
	f := newFake()
	s := newSwitcher(t, f)
	var _ jobs.StatePutter = s
	in := enable.ServerConfig{Repository: archive.RepoRef{Kind: "directory", Path: "/r"}, ClusterID: "c1", Compression: "gzip", CompressionLvl: 1, DeadlineSeconds: 30, TimeoutSeconds: 300, KeepDays: 7,
		Helper: "/the/leaders/helper"}
	if err := s.PutState(context.Background(), in); err != nil {
		t.Fatal(err)
	}
	got, err := enable.ReadServerConfig(s.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	if got.Helper != s.Helper || got.ClusterID != "c1" || got.Repository.Path != "/r" || got.TimeoutSeconds != 300 {
		t.Fatalf("%+v", got)
	}
	// the first start of an instance of this server is staged from it
	ok, err := enable.Provision(context.Background(), f, s.DataDir, enable.Instance{ID: 1, Primary: true, Lineage: repo.Lineage{GroupID: 0, SystemIdentifier: "7001"}})
	if err != nil || !ok {
		t.Fatalf("provision: %v %v", ok, err)
	}
	if f.managed[1].Backup == nil || f.managed[1].Backup.Helper != s.Helper {
		t.Fatalf("the managed block: %+v", f.managed[1].Backup)
	}
	s.Stat = func(string) (os.FileInfo, error) { return nil, os.ErrNotExist }
	if err := s.PutState(context.Background(), in); err == nil {
		t.Fatal("a server with no helper took the file")
	}
}

// Releases up to 0.5.6 gave an instance that was made again the archive block of the server's own instance: Heal corrects it and reloads that instance only.
func TestHealCorrectsAForeignBlockAndReloads(t *testing.T) {
	ctx := context.Background()
	f := newFake()
	s := newSwitcher(t, f)
	if _, err := s.Enable(ctx, enableReq()); err != nil {
		t.Fatal(err)
	}
	// the first pass after a start reloads every running instance once, for a reload that the kingresd before did not come to
	f.reloads = map[int]int{}
	if done, err := s.Heal(ctx); err != nil || len(done) != 0 || f.reloads[1] != 1 || f.reloads[2] != 1 || f.reloads[3] != 0 {
		t.Fatalf("the first pass: %v %v %v", done, err, f.reloads)
	}
	f.managed[2].Backup = &instance.BackupBlock{Instance: 1, Helper: s.Helper, DataDir: s.DataDir, Summarize: true}
	f.reloads = map[int]int{}
	// a reload that fails is owed until one succeeds, although nothing is left to write
	f.failReload = map[int]int{2: 1}
	done, err := s.Heal(ctx)
	if err == nil || len(done) != 1 || done[0] != 2 || f.managed[2].Backup.Instance != 2 || f.reloads[1] != 0 {
		t.Fatalf("%v %v %+v %v", done, err, f.managed[2].Backup, f.reloads)
	}
	f.reloads = map[int]int{}
	if done, err = s.Heal(ctx); err != nil || len(done) != 0 || f.reloads[2] != 1 {
		t.Fatalf("%v %v %+v %v", done, err, f.managed[2].Backup, f.reloads)
	}
	if done, err = s.Heal(ctx); err != nil || len(done) != 0 {
		t.Fatalf("a second pass: %v %v", done, err)
	}
	s.Busy = func(int) bool { return true }
	f.managed[2].Backup = &instance.BackupBlock{Instance: 1}
	if done, _ = s.Heal(ctx); len(done) != 0 {
		t.Fatalf("a busy instance: %v", done)
	}
}

// A switch-on removes what an earlier switch-off left for instance numbers that the server does not have now.
func TestEnableRemovesTheStatesOfRemovedInstances(t *testing.T) {
	ctx := context.Background()
	f := newFake()
	s := newSwitcher(t, f)
	orphan := archive.StatePath(s.DataDir, false, 107)
	if err := archive.WriteState(orphan, archive.State{Instance: 107, State: archive.StateOff, Abandoned: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Enable(ctx, enableReq()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(orphan); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the orphan stayed: %v", err)
	}
}
