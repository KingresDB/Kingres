// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package restoreinst_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repo"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restoreinst"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restoreplan"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restorestate"
)

// fakeServer is one server with instances whose directories are real and whose postmasters are not: the steps of the local rollback are the renames and the calls, and
// that is what the test looks at.
type fakeServer struct {
	t       *testing.T
	root    string
	dataDir string
	roles   map[int]string // instance -> role
	groupOf map[int]int
	marks   map[int]int64
	running map[int]bool
	started []int
	stopped []int
	hold    map[int]bool
	staged  []string
	failOn  int // an instance whose start fails once
	// archHeld is the instances whose archive is staged held; failStage is an instance whose next staging fails
	archHeld  map[int]bool
	failStage int
}

// ArchiveHeld implements the optional part of the Host that says whether the archive of an instance is held.
func (f *fakeServer) ArchiveHeld(id int) (bool, error) { return f.archHeld[id], nil }

func newFakeServer(t *testing.T) *fakeServer {
	root := t.TempDir()
	f := &fakeServer{t: t, root: root, dataDir: filepath.Join(root, "kingresd"), roles: map[int]string{}, groupOf: map[int]int{}, marks: map[int]int64{}, running: map[int]bool{}, hold: map[int]bool{}, archHeld: map[int]bool{}}
	if err := os.MkdirAll(f.dataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *fakeServer) pgdata(id int) string {
	return filepath.Join(f.root, fmt.Sprintf("i%d", id), "pgdata")
}

// add makes instance id of a group: its data directory is the restored one (content "new") and, when swapped, the old one is beside it (content "old").
func (f *fakeServer) add(id, group int, role string, swapped bool, restoreID int64) {
	f.roles[id], f.groupOf[id] = role, group
	f.write(filepath.Join(f.pgdata(id), "which"), "old")
	if swapped {
		if err := os.Rename(f.pgdata(id), f.pgdata(id)+fmt.Sprintf(".before-restore-%d", restoreID)); err != nil {
			f.t.Fatal(err)
		}
		f.write(filepath.Join(f.pgdata(id), "which"), "new")
	}
	if restoreID != 0 {
		f.marks[id] = restoreID
	}
}

func (f *fakeServer) write(p, s string) {
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fakeServer) read(p string) string {
	b, err := os.ReadFile(p)
	if err != nil {
		return "<" + err.Error() + ">"
	}
	return string(b)
}

// Host
func (f *fakeServer) DataDir(id int) (string, error) { return f.pgdata(id), nil }
func (f *fakeServer) Stop(_ context.Context, id int) error {
	f.stopped = append(f.stopped, id)
	f.running[id] = false
	return nil
}
func (f *fakeServer) Running(_ context.Context, id int) (bool, error) { return f.running[id], nil }
func (f *fakeServer) Start(_ context.Context, id int, _ []string) error {
	if f.failOn == id {
		f.failOn = 0
		return errors.New("the postmaster did not start")
	}
	f.started = append(f.started, id)
	f.running[id] = true
	return nil
}
func (f *fakeServer) Conn(context.Context, int) (*pgx.Conn, error) {
	return nil, errors.New("no session in this test")
}
func (f *fakeServer) StageArchive(_ context.Context, id int, lin repo.Lineage, state string, _ bool) error {
	if f.failStage == id {
		f.failStage = 0
		return errors.New("the state file could not be written")
	}
	f.archHeld[id] = state == "hold"
	f.staged = append(f.staged, fmt.Sprintf("%d:%d/%s:%s", id, lin.GroupID, lin.SystemIdentifier, state))
	return nil
}

// LocalInstances
func (f *fakeServer) Restoring(id int) (int64, bool) { v, ok := f.marks[id]; return v, ok }
func (f *fakeServer) ClearRestoring(id int, restoreID int64) error {
	if v, ok := f.marks[id]; ok && v != restoreID {
		return errors.New("another restore's mark")
	}
	delete(f.marks, id)
	return nil
}
func (f *fakeServer) Unquiesce(_ context.Context, id int) error { f.hold[id] = false; return nil }

func (f *fakeServer) locate(group int) ([]restoreinst.Located, error) {
	var out []restoreinst.Located
	for id, g := range f.groupOf {
		if g == group {
			out = append(out, restoreinst.Located{ID: id, Role: f.roles[id]})
		}
	}
	return out, nil
}

func (f *fakeServer) restorer() *restoreinst.Restorer { return &restoreinst.Restorer{Host: f} }

// journal writes the journal and the marker of cluster restore id for the groups.
func (f *fakeServer) journal(id int64, kind string, groups ...int) {
	var plan restoreplan.Plan
	plan.Kind = restoreplan.KindCluster
	for _, g := range groups {
		plan.Groups = append(plan.Groups, restoreplan.GroupPlan{GroupID: g, SystemIdentifier: fmt.Sprintf("sys%d", g), Backups: []string{"b1"}})
	}
	in, _ := json.Marshal(map[string]any{"restoreId": id, "plan": plan})
	j := restorestate.Journal{RestoreID: id, Kind: kind, Executor: "s1", Input: in}
	j.Mark("stop", "", time.Now())
	if err := restorestate.WriteJournal(f.dataDir, &j, time.Now()); err != nil {
		f.t.Fatal(err)
	}
	mk := restorestate.Marker{RestoreID: id, Scope: restorestate.ScopeCluster}
	if kind == "instance" {
		mk = restorestate.Marker{RestoreID: id, Scope: restorestate.ScopeGroup, GroupID: groups[0]}
	}
	if err := restorestate.WriteMarker(f.dataDir, mk); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fakeServer) run(req restoreinst.LocalRollbackRequest) (restoreinst.LocalRollbackReport, error) {
	return restoreinst.LocalRollback(context.Background(), f.dataDir, f.restorer(), f, f.locate, req, time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC))
}

func ok9() restoreinst.LocalRollbackRequest {
	return restoreinst.LocalRollbackRequest{RestoreID: 9, Confirm: "9 rollback", Reason: "the replay of group 1 failed", Actor: "kingres"}
}

// a server of the map group (instance 1, group 0) and of group 1 (primary 2, standby 3), swapped, stopped and marked by restore 9
func swappedServer(t *testing.T) *fakeServer {
	f := newFakeServer(t)
	f.add(1, 0, "primary", true, 9)
	f.add(2, 1, "primary", true, 9)
	f.add(3, 1, "standby", false, 9)
	f.journal(9, "cluster", 0, 1)
	return f
}

func TestLocalRollbackPutsTheOldDirectoriesBackAndStartsTheOldInstances(t *testing.T) {
	f := swappedServer(t)
	f.hold[1], f.hold[2] = true, true
	rep, err := f.run(ok9())
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []int{1, 2} {
		if got := f.read(filepath.Join(f.pgdata(id), "which")); got != "old" {
			t.Errorf("instance %d: the data directory holds %q, want the old one", id, got)
		}
		if got := f.read(filepath.Join(f.pgdata(id)+".failed-restore-9", "which")); got != "new" {
			t.Errorf("instance %d: the restored directory was not kept for the inspection: %q", id, got)
		}
		if _, err := os.Stat(f.pgdata(id) + ".before-restore-9"); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("instance %d: the before directory is still there", id)
		}
		if f.hold[id] {
			t.Errorf("instance %d: the hold rules of the clients were not lifted", id)
		}
	}
	if len(f.marks) != 0 {
		t.Fatalf("the restoring marks are still there: %v", f.marks)
	}
	// every instance runs again, the primary of a group before its standby
	if fmt.Sprint(f.started) != "[1 2 3]" {
		t.Fatalf("started %v, want [1 2 3]", f.started)
	}
	if _, ok, _ := restorestate.ReadMarker(f.dataDir); ok {
		t.Fatal("the marker is still there")
	}
	j, ok, err := restorestate.ReadJournal(f.dataDir)
	if err != nil || !ok || !j.Done(restoreinst.LocalRollbackStep) {
		t.Fatalf("the journal does not record the rollback: %+v %v %v", j, ok, err)
	}
	d := j.StepDetail(restoreinst.LocalRollbackStep)
	if !strings.Contains(d, "the replay of group 1 failed") || !strings.Contains(d, `"actor":"kingres"`) {
		t.Fatalf("the record lacks the reason or the actor: %s", d)
	}
	if rep.Executor != "s1" || len(rep.Groups) != 2 || len(rep.Instances) != 3 || len(rep.PutBack) != 2 {
		t.Fatalf("report %+v", rep)
	}
	// the archive of an old primary is what it was before the swap held it
	if len(f.staged) != 2 || !strings.HasSuffix(f.staged[0], ":active") || !strings.Contains(f.staged[1], "1/sys1") {
		t.Fatalf("staged %v", f.staged)
	}
	// a second run changes nothing and says so
	f.started = nil
	rep2, err := f.run(ok9())
	if err != nil || !rep2.AlreadyDone || len(f.started) != 0 {
		t.Fatalf("a run after the end: %+v %v started %v", rep2, err, f.started)
	}
}

func TestLocalRollbackRefusesWithoutTheTypedConfirmationAndAReason(t *testing.T) {
	f := swappedServer(t)
	for name, req := range map[string]restoreinst.LocalRollbackRequest{
		"no confirmation":    {RestoreID: 9, Reason: "x"},
		"wrong word":         {RestoreID: 9, Confirm: "9 abandon", Reason: "x"},
		"the id of another":  {RestoreID: 9, Confirm: "8 rollback", Reason: "x"},
		"no restore id":      {Confirm: "0 rollback", Reason: "x"},
		"no reason":          {RestoreID: 9, Confirm: "9 rollback"},
		"a blank reason":     {RestoreID: 9, Confirm: "9 rollback", Reason: "  "},
		"another restore id": {RestoreID: 8, Confirm: "8 rollback", Reason: "x"},
	} {
		if _, err := f.run(req); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if got := f.read(filepath.Join(f.pgdata(1), "which")); got != "new" || len(f.started) != 0 || len(f.stopped) != 0 {
		t.Fatalf("a refused run changed something: %q started %v stopped %v", got, f.started, f.stopped)
	}
}

func TestLocalRollbackIsRefusedOnceAGroupWasPromoted(t *testing.T) {
	// (a) the journal says it
	f := swappedServer(t)
	j, _, _ := restorestate.ReadJournal(f.dataDir)
	j.MarkPromoted(1)
	if err := restorestate.WriteJournal(f.dataDir, &j, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := f.run(ok9()); !errors.Is(err, restoreinst.ErrLocalPromoted) {
		t.Fatalf("a promoted group in the journal: %v", err)
	}
	// (b) the step of the promotion is done in the journal
	f = swappedServer(t)
	j, _, _ = restorestate.ReadJournal(f.dataDir)
	j.Mark("promote", "0:2", time.Now())
	_ = restorestate.WriteJournal(f.dataDir, &j, time.Now())
	if _, err := f.run(ok9()); !errors.Is(err, restoreinst.ErrLocalPromoted) {
		t.Fatalf("the step promote done: %v", err)
	}
	// (c) this server's journal is old (a mirror) but the state file beside the restored directory of one instance says it: nothing is changed, not even the other group
	f = swappedServer(t)
	f.write(filepath.Join(f.root, "i2", "restore-9.json"), `{"promoted":true,"newTimeline":2}`)
	if _, err := f.run(ok9()); !errors.Is(err, restoreinst.ErrLocalPromoted) {
		t.Fatalf("a promoted state file: %v", err)
	}
	for _, id := range []int{1, 2} {
		if got := f.read(filepath.Join(f.pgdata(id), "which")); got != "new" {
			t.Errorf("instance %d: a refused rollback put its directory back (%q)", id, got)
		}
	}
	if len(f.started) != 0 || len(f.stopped) != 0 || len(f.marks) != 3 {
		t.Fatalf("a refused rollback acted: started %v stopped %v marks %v", f.started, f.stopped, f.marks)
	}
	if _, ok, _ := restorestate.ReadMarker(f.dataDir); !ok {
		t.Fatal("a refused rollback lifted the marker")
	}
}

func TestLocalRollbackNeedsTheJournalAndTheRightRestore(t *testing.T) {
	f := newFakeServer(t)
	if _, err := f.run(ok9()); !errors.Is(err, restoreinst.ErrLocalNoRestore) {
		t.Fatalf("no journal: %v", err)
	}
	// a journal of any other kind of restore is not ended here
	f.add(1, 0, "primary", true, 9)
	f.journal(9, "table", 0)
	if _, err := f.run(ok9()); !errors.Is(err, restoreinst.ErrLocalKind) {
		t.Fatalf("a restore of an instance: %v", err)
	}
	// the marker of another restore
	f = newFakeServer(t)
	f.add(1, 0, "primary", true, 8)
	f.journal(8, "cluster", 0)
	if _, err := f.run(ok9()); !errors.Is(err, restoreinst.ErrLocalOtherRestore) {
		t.Fatalf("another restore: %v", err)
	}
	// a journal without a marker and without the local record: the restore ended in another way
	f = newFakeServer(t)
	f.add(1, 0, "primary", true, 9)
	f.journal(9, "cluster", 0)
	_ = restorestate.RemoveMarker(f.dataDir, 9)
	if _, err := f.run(ok9()); !errors.Is(err, restoreinst.ErrLocalNoRestore) {
		t.Fatalf("no marker: %v", err)
	}
}

func TestLocalRollbackLeavesAnInstanceThatTheRestoreNeverStopped(t *testing.T) {
	// the restore failed before the instances were stopped: nothing was swapped, no mark was put; the instance keeps running and the marker is lifted
	f := newFakeServer(t)
	f.add(1, 0, "primary", false, 0)
	f.running[1] = true
	f.journal(9, "cluster", 0)
	rep, err := f.run(ok9())
	if err != nil {
		t.Fatal(err)
	}
	if len(f.stopped) != 0 || len(f.started) != 0 || !f.running[1] || len(rep.Instances) != 0 {
		t.Fatalf("an instance of the restore's groups that the restore never had was touched: stopped %v started %v", f.stopped, f.started)
	}
	if _, ok, _ := restorestate.ReadMarker(f.dataDir); ok {
		t.Fatal("the marker is still there")
	}
}

func TestLocalRollbackCanBeRunAgainAfterAStartFailed(t *testing.T) {
	f := swappedServer(t)
	f.failOn = 2
	if _, err := f.run(ok9()); err == nil || !strings.Contains(err.Error(), "instance 2") {
		t.Fatalf("a start that fails must fail the run: %v", err)
	}
	// the marker stays (the end is not recorded) so that the run can be repeated; the directories are back
	if _, ok, _ := restorestate.ReadMarker(f.dataDir); !ok {
		t.Fatal("the marker was lifted although an instance did not start")
	}
	if got := f.read(filepath.Join(f.pgdata(2), "which")); got != "old" {
		t.Fatalf("the old directory of instance 2 is not back: %q", got)
	}
	if _, err := f.run(ok9()); err != nil {
		t.Fatal(err)
	}
	if len(f.marks) != 0 || !f.running[1] || !f.running[2] || !f.running[3] {
		t.Fatalf("after the repeat: marks %v running %v", f.marks, f.running)
	}
	if _, ok, _ := restorestate.ReadMarker(f.dataDir); ok {
		t.Fatal("the marker is still there after the repeat")
	}
}

// The restore of one instance is ended the same way, whichever group it is (the map group included: the task that would roll it back lives in the database that the restore
// stopped). The marker has the scope group, the journal one group, and a server that holds no instance of the group only lifts the marker.
func TestLocalRollbackOfTheRestoreOfAnInstance(t *testing.T) {
	for _, group := range []int{0, 2} {
		f := newFakeServer(t)
		f.add(1, 0, "primary", false, 0) // another group on this server: never touched
		f.running[1] = true
		f.add(5, group, "primary", true, 9)
		if group == 0 {
			delete(f.groupOf, 1)
			f.groupOf[1] = 3
		}
		f.add(6, group, "standby", false, 9)
		f.hold[5] = true
		f.journal(9, "instance", group)
		rep, err := f.run(ok9())
		if err != nil {
			t.Fatalf("group %d: %v", group, err)
		}
		if got := f.read(filepath.Join(f.pgdata(5), "which")); got != "old" {
			t.Errorf("group %d: the old directory is not back: %q", group, got)
		}
		if fmt.Sprint(f.started) != "[5 6]" || f.hold[5] || len(f.marks) != 0 || !f.running[1] || len(rep.Groups) != 1 || rep.Groups[0] != group {
			t.Errorf("group %d: started %v hold %v marks %v report %+v", group, f.started, f.hold, f.marks, rep)
		}
		if _, ok, _ := restorestate.ReadMarker(f.dataDir); ok {
			t.Errorf("group %d: the marker is still there", group)
		}
		// after a promotion it is refused, as for a cluster
		g := newFakeServer(t)
		g.add(5, group, "primary", true, 9)
		g.write(filepath.Join(g.root, "i5", "restore-9.json"), `{"promoted":true,"newTimeline":2}`)
		g.journal(9, "instance", group)
		if _, err := g.run(ok9()); !errors.Is(err, restoreinst.ErrLocalPromoted) || len(g.started) != 0 || len(g.stopped) != 0 {
			t.Errorf("group %d: after the promotion: %v", group, err)
		}
	}
	// a server that holds no instance of the group lifts the marker and starts nothing
	f := newFakeServer(t)
	f.add(1, 3, "primary", false, 0)
	f.running[1] = true
	f.journal(9, "instance", 2)
	if _, err := f.run(ok9()); err != nil || len(f.stopped) != 0 || len(f.started) != 0 {
		t.Fatalf("a server with no instance of the group: %v %v %v", err, f.stopped, f.started)
	}
	if _, ok, _ := restorestate.ReadMarker(f.dataDir); ok {
		t.Fatal("the marker is still there")
	}
}

// An instance directory that was made again for the restore has no old data directory: the rollback moves the restored one aside, leaves the instance with no data directory,
// starts nothing there, and a second run changes nothing more.
func TestLocalRollbackOfAnInstanceThatHadNoOldDirectory(t *testing.T) {
	f := newFakeServer(t)
	f.add(5, 2, "primary", false, 9)
	f.write(filepath.Join(f.root, "i5", "restore-9.json"), `{"noOld":true}`)
	f.journal(9, "instance", 2)
	rep, err := f.run(ok9())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(f.pgdata(5)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the restored directory is still the data directory: %v", err)
	}
	if got := f.read(filepath.Join(f.pgdata(5)+".failed-restore-9", "which")); got != "old" {
		t.Fatalf("the restored directory was not kept for the inspection: %q", got)
	}
	if len(f.started) != 0 || len(f.marks) != 0 || len(rep.PutBack) != 1 {
		t.Fatalf("started %v marks %v report %+v", f.started, f.marks, rep)
	}
	if _, ok, _ := restorestate.ReadMarker(f.dataDir); ok {
		t.Fatal("the marker is still there")
	}
}

// M2 of the review: a rollback that was cut short after the old directory was back, before the archive was released, is run again on a data directory that is the old one
// already; the archive that the swap held is released then.
func TestLocalRollbackReleasesTheArchiveThatAnEarlierRunLeftHeld(t *testing.T) {
	f := swappedServer(t)
	f.archHeld[2] = true // the swap staged it held
	f.failStage = 2
	if _, err := f.run(ok9()); err == nil {
		t.Fatal("a staging that fails must fail the run")
	}
	if got := f.read(filepath.Join(f.pgdata(2), "which")); got != "old" || !f.archHeld[2] {
		t.Fatalf("after the cut run: directory %q, archive held %v", got, f.archHeld[2])
	}
	if _, err := f.run(ok9()); err != nil {
		t.Fatal(err)
	}
	if f.archHeld[2] {
		t.Fatal("the archive of instance 2 is still held after the run was repeated")
	}
}

// M3 of the review: a swap that stopped between its two renames (the old directory aside, the restored one not in place) is finished by a repeat, and the state that says there
// was no old directory is written before the restored one is moved in.
func TestSwapFinishesARenameThatWasCutShort(t *testing.T) {
	f := newFakeServer(t)
	f.roles[4], f.groupOf[4] = "primary", 0
	f.write(filepath.Join(f.pgdata(4)+".before-restore-9", "which"), "old")
	f.write(filepath.Join(f.pgdata(4)+".restore-9", "which"), "new")
	f.write(filepath.Join(f.root, "i4", "restore-9.json"), "{}")
	p := restoreinst.Params{InstanceID: 4, RestoreID: 9}
	if err := f.restorer().Swap(context.Background(), p, repo.Lineage{GroupID: 0, SystemIdentifier: "sys0"}); err != nil {
		t.Fatal(err)
	}
	if got := f.read(filepath.Join(f.pgdata(4), "which")); got != "new" {
		t.Fatalf("the restored directory is not in place: %q", got)
	}
	if got := f.read(filepath.Join(f.pgdata(4)+".before-restore-9", "which")); got != "old" {
		t.Fatalf("the old directory is not kept: %q", got)
	}
	if !f.archHeld[4] {
		t.Fatal("the archive was not staged held")
	}
	// all three at once is not repeated by guess
	f.write(filepath.Join(f.pgdata(4)+".restore-9", "which"), "again")
	if err := f.restorer().Swap(context.Background(), p, repo.Lineage{}); err == nil {
		t.Fatal("a swap with three directories was repeated by guess")
	}
}

func TestSwapOfAnInstanceWithoutADataDirectoryRecordsItBeforeTheRename(t *testing.T) {
	f := newFakeServer(t)
	f.roles[6], f.groupOf[6] = "primary", 0
	f.write(filepath.Join(f.pgdata(6)+".restore-9", "which"), "new")
	sp := filepath.Join(f.root, "i6", "restore-9.json")
	f.write(sp, "{}")
	if err := f.restorer().Swap(context.Background(), restoreinst.Params{InstanceID: 6, RestoreID: 9}, repo.Lineage{}); err != nil {
		t.Fatal(err)
	}
	if got := f.read(sp); !strings.Contains(got, "noOld") {
		t.Fatalf("the state does not say that there was no old directory: %s", got)
	}
	if got := f.read(filepath.Join(f.pgdata(6), "which")); got != "new" {
		t.Fatalf("%q", got)
	}
}

// M1 of the review: a restore of a cluster holds the clients out of every restored instance from the moment it is the data directory: the restored directory carries the access
// rules of its backup, and without the hold the clients would be let in between the promotion and the end of the restore.
func TestTheSwapOfAClusterRestoreHoldsTheClientsOutOfTheRestoredInstance(t *testing.T) {
	f := newFakeServer(t)
	f.roles[4], f.groupOf[4] = "primary", 0
	f.write(filepath.Join(f.pgdata(4), "which"), "old")
	f.write(filepath.Join(f.pgdata(4)+".restore-9", "which"), "new")
	f.write(filepath.Join(f.root, "i4", "restore-9.json"), "{}")
	var held []int
	srv := &restoreinst.Server{Restorer: f.restorer(), Name: "a", Locate: f.locate, DataDir: f.dataDir,
		Quiesce: func(_ context.Context, id int) error { held = append(held, id); return nil }}
	req := restoreinst.StepRequest{Step: restoreinst.StepSwap, RestoreID: 9, Group: 0, Hold: true}
	if _, err := srv.Run(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if len(held) != 1 || held[0] != 4 {
		t.Fatalf("the restored instance was not held: %v", held)
	}
	if got := f.read(filepath.Join(f.pgdata(4), "which")); got != "new" {
		t.Fatalf("%q", got)
	}
	// a repeat of the step holds again (the hold is repeatable), and a swap that does not ask for a hold holds nothing
	if _, err := srv.Run(context.Background(), req); err != nil || len(held) != 2 {
		t.Fatalf("the repeat: %v %v", err, held)
	}
	req.Hold = false
	if _, err := srv.Run(context.Background(), req); err != nil || len(held) != 2 {
		t.Fatalf("a swap of an instance restore held the clients: %v %v", err, held)
	}
	// a hold that cannot be put is a failure of the step
	srv.Quiesce = func(context.Context, int) error { return errors.New("no rules file") }
	req.Hold = true
	if _, err := srv.Run(context.Background(), req); err == nil {
		t.Fatal("a swap whose hold failed was reported as done")
	}
}
