// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/clusterhooks"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restoreinst"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restoreplan"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restorestate"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// reconcileOnly is the cluster around a restore that the part after the stop needs: the reconciliation of the restored system database, nothing else.
type reconcileOnly struct {
	ClusterHooks
	owns []*clusterhooks.OwnTask
}

func (h *reconcileOnly) Reconcile(_ context.Context, _ int64, own *clusterhooks.OwnTask) error {
	h.owns = append(h.owns, own)
	return nil
}

// windowFixture is a server whose journal says that its cluster restore stopped every instance and that kingresd was started again after that.
func windowFixture(t *testing.T, mutate func(j *restorestate.Journal)) (*Tasks, *fakeRestore, *reconcileOnly, string) {
	t.Helper()
	plan := restoreplan.Plan{Kind: restoreplan.KindCluster, Groups: []restoreplan.GroupPlan{
		{GroupID: 0, Backups: []string{"b0"}, RestoreLSN: "0/1", Target: restoreplan.GroupTarget{Kind: "name", Value: "p", Timeline: 1}},
		{GroupID: 1, Backups: []string{"b1"}, RestoreLSN: "0/2", Target: restoreplan.GroupTarget{Kind: "name", Value: "p", Timeline: 1}}}}
	in, err := json.Marshal(RestoreClusterInput{RestoreID: 5, RepositoryID: 7, Plan: plan, Role: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	spec, _ := json.Marshal(RepoSpec{ID: 7, Name: "bk", Kind: "directory", Directory: "/x/repo"})
	j := restorestate.Journal{RestoreID: 5, TaskID: 9, Kind: "cluster", Executor: "a", Committed: true, Input: in, Repo: spec, Primaries: map[int]string{0: "a", 1: "b"}}
	j.Mark(stepCommitted, "", timeNow())
	j.Mark(stepStopped, "", timeNow())
	if mutate != nil {
		mutate(&j)
	}
	dir := t.TempDir()
	if err := restorestate.WriteJournal(dir, &j, timeNow()); err != nil {
		t.Fatal(err)
	}
	fr := &fakeRestore{}
	h := &reconcileOnly{}
	return &Tasks{Peers: twoServers{prim: map[int]string{0: "a", 1: "b"}}, Restore: fr, Hooks: h, DataDir: dir, Self: "a"}, fr, h, dir
}

func timeNow() time.Time { return time.Now().UTC() }

// A kingresd that is started again after the instances were stopped goes on from the journal, with no system database: the steps that are done are not asked again, the map
// group is promoted last, the restore's own task is written into the restored system database, and a second start finds nothing to do.
func TestAKingresdStartedAgainAfterTheStopGoesOnFromTheJournal(t *testing.T) {
	tk, fr, h, dir := windowFixture(t, func(j *restorestate.Journal) { j.Mark(restoreinst.StepPrepare, "", timeNow()) })
	ran, err := tk.ContinueWindow(context.Background())
	if err != nil || !ran {
		t.Fatalf("ran %v: %v", ran, err)
	}
	got := strings.Join(fr.steps, ",")
	want := strings.Join([]string{
		restoreinst.StepSwap + "@a", restoreinst.StepSwap + "@b",
		restoreinst.StepStart + "@a", restoreinst.StepStart + "@b",
		restoreinst.StepPromote + "@b", restoreinst.StepPromote + "@a"}, ",")
	if got != want {
		t.Fatalf("the steps were asked as\n%s\nwant\n%s", got, want)
	}
	if len(h.owns) != 1 || h.owns[0].Task.ID != 9 || h.owns[0].Task.Kind != KindRestoreCluster || h.owns[0].Task.State != task.Running || h.owns[0].Task.Mark != MarkCommitted || h.owns[0].Lease.Holder == "" {
		t.Fatalf("the task that was written into the restored system database: %+v", h.owns)
	}
	var running string
	for _, s := range h.owns[0].Task.Steps {
		if s.State == task.StepRunning {
			running = s.Name
		}
	}
	if running != rcStepWindow {
		t.Fatalf("the step that runs is %q, want the window", running)
	}
	j, _, _ := restorestate.ReadJournal(dir)
	if !j.Done(stepReconciled) || !j.Done(stepPromoted) || !j.IsPromoted(0) || !j.IsPromoted(1) {
		t.Fatalf("the journal does not show the end of the part: %+v", j)
	}
	n := len(fr.steps)
	if ran, err := tk.ContinueWindow(context.Background()); err != nil || ran || len(fr.steps) != n {
		t.Fatalf("a part that is over was run again: %v %v %v", ran, err, fr.steps[n:])
	}
}

// Nothing is continued from a journal that does not show a cluster restore that was stopped and is not over, and none of another executor.
func TestAJournalThatShowsNoStoppedClusterRestoreContinuesNothing(t *testing.T) {
	for name, mutate := range map[string]func(j *restorestate.Journal){
		"not stopped yet":    func(j *restorestate.Journal) { j.Steps = j.Steps[:1] },
		"another executor":   func(j *restorestate.Journal) { j.Executor = "b" },
		"an instance":        func(j *restorestate.Journal) { j.Kind = "instance" },
		"no task":            func(j *restorestate.Journal) { j.TaskID = 0 },
		"already reconciled": func(j *restorestate.Journal) { j.Mark(stepReconciled, "", timeNow()) },
	} {
		tk, fr, _, _ := windowFixture(t, mutate)
		if ran, err := tk.ContinueWindow(context.Background()); err != nil || ran || len(fr.steps) != 0 {
			t.Errorf("%s: ran %v, err %v, steps %v", name, ran, err, fr.steps)
		}
	}
	tk := &Tasks{DataDir: t.TempDir(), Self: "a"}
	if ran, err := tk.ContinueWindow(context.Background()); err != nil || ran {
		t.Errorf("no journal: ran %v, err %v", ran, err)
	}
}

// The steps between the stop and the claim are one step of the task engine: the engine records each step in the system database, which is stopped in between.
func TestTheStopTheRestoreAndThePromotionAreOneStepOfTheTask(t *testing.T) {
	def := (&Tasks{}).restoreClusterDefinition()
	at := -1
	for i, s := range def.Steps {
		if s.Name == rcStepWindow {
			at = i
		}
	}
	if at < 1 || !def.Steps[at].Irreversible || def.Steps[at+1].Name != rcStepClaim {
		t.Fatalf("the window is step %d of %d, and the step after it is %q", at, len(def.Steps), def.Steps[at+1].Name)
	}
	for _, s := range def.Steps {
		if strings.HasPrefix(s.Name, "Stop every instance (") || strings.HasPrefix(s.Name, "Swap the directories") || strings.HasPrefix(s.Name, "Replay every group") {
			t.Errorf("the step %q is still a step of its own", s.Name)
		}
	}
}

type unreachableOnce struct {
	fakeRestore
	left int
}

func (u *unreachableOnce) RestoreStep(ctx context.Context, server string, req RestoreStepRequest) (restoreinst.StepReply, error) {
	if u.left > 0 {
		u.left--
		return restoreinst.StepReply{}, errors.New("peerclient: the server cannot be reached: " + server)
	}
	return u.fakeRestore.RestoreStep(ctx, server, req)
}

// A server whose kingresd was just asked to exit is waited for, and any other error is not.
func TestAStepOfAClusterRestoreWaitsForAServerThatIsBeingRestarted(t *testing.T) {
	u := &unreachableOnce{left: 2}
	tk := &Tasks{Restore: u}
	if _, err := tk.restoreStepWait(context.Background(), "a", RestoreStepRequest{Step: restoreinst.StepSettle}); err != nil || len(u.steps) != 1 {
		t.Fatalf("%v %v", err, u.steps)
	}
	old := restoreStepWaitFor
	restoreStepWaitFor = 0
	defer func() { restoreStepWaitFor = old }()
	u.left = 5
	if _, err := tk.restoreStepWait(context.Background(), "a", RestoreStepRequest{Step: restoreinst.StepSettle}); err == nil {
		t.Fatal("a server that never answers was waited for without end")
	}
}

// An instance that may not start before its group has the lease again is waited for as well.
func TestAStepOfAClusterRestoreWaitsForTheLeaseOfTheGroup(t *testing.T) {
	if !waitWorthy(errors.New("internal API answered 409 backup_failed: instance may not start without a lease: the lease of the group was lost")) {
		t.Fatal("a lease that is not held yet is not waited for")
	}
	if waitWorthy(errors.New("settle of group 1: the restore point is not in the archive")) {
		t.Fatal("an error that time does not mend is waited for")
	}
}

// promotedStart refuses the start of group 1, as an instance that left recovery before it was noted does.
type promotedStart struct{ fakeRestore }

func (p *promotedStart) RestoreStep(ctx context.Context, server string, req RestoreStepRequest) (restoreinst.StepReply, error) {
	if req.Step == restoreinst.StepStart && req.Group == 1 {
		return restoreinst.StepReply{}, errors.New("the restored instance left recovery without a pause")
	}
	return p.fakeRestore.RestoreStep(ctx, server, req)
}

// A kingresd that is started again after the replay can have taken the restored instances down with it: they are started again before the promotion. An instance that
// does not start as a paused one stops the run before any promotion mark, and is left to the promotion after it.
func TestAKingresdStartedAgainAfterTheReplayStartsTheInstancesAgain(t *testing.T) {
	replayed := func(j *restorestate.Journal) {
		for _, s := range []string{restoreinst.StepPrepare, restoreinst.StepSwap, stepReplayed} {
			j.Mark(s, "", timeNow())
		}
	}
	tk, fr, _, _ := windowFixture(t, replayed)
	if ran, err := tk.ContinueWindow(context.Background()); err != nil || !ran {
		t.Fatalf("ran %v: %v", ran, err)
	}
	want := strings.Join([]string{restoreinst.StepStart + "@a", restoreinst.StepStart + "@b", restoreinst.StepPromote + "@b", restoreinst.StepPromote + "@a"}, ",")
	if got := strings.Join(fr.steps, ","); got != want {
		t.Fatalf("the steps were asked as\n%s\nwant\n%s", got, want)
	}
	tk, _, _, _ = windowFixture(t, replayed)
	p := &promotedStart{}
	tk.Restore = p
	if _, err := tk.ContinueWindow(context.Background()); err == nil || strings.Contains(strings.Join(p.steps, ","), restoreinst.StepPromote) {
		t.Fatalf("a group that did not start was passed over before any promotion: %v %v", err, p.steps)
	}
	tk, _, _, _ = windowFixture(t, func(j *restorestate.Journal) { replayed(j); j.MarkPromoted(0); j.MarkPromoted(1) })
	p = &promotedStart{}
	tk.Restore = p
	if ran, err := tk.ContinueWindow(context.Background()); err != nil || !ran || !strings.Contains(strings.Join(p.steps, ","), restoreinst.StepPromote+"@a") {
		t.Fatalf("ran %v: %v %v", ran, err, p.steps)
	}
}
