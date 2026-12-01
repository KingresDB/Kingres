// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/engine"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/internalapi"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// fakeInstances knows the primaries of some groups on this server.
type fakeInstances struct{ ids map[int]string }

func (f fakeInstances) PrimaryOf(_ context.Context, g int) (Primary, error) {
	id, ok := f.ids[g]
	if !ok {
		return Primary{}, ErrNoPrimaryHere
	}
	return Primary{Ref: engine.InstanceRef{ID: g + 1, Role: "primary"}, SystemIdentifier: id}, nil
}

// slowEngine is a Fake whose Backup waits for release (or for the end of its context, which is how a cancel reaches a real backup).
type slowEngine struct {
	*engine.Fake
	release chan struct{}
	started chan struct{}
	mu      sync.Mutex
	n       int
}

func (s *slowEngine) Backup(ctx context.Context, inst engine.InstanceRef, lin engine.Lineage, kind engine.BackupKind, o engine.BackupOpts) (engine.BackupRef, error) {
	s.mu.Lock()
	s.n++
	s.mu.Unlock()
	if s.started != nil {
		select {
		case s.started <- struct{}{}:
		default:
		}
	}
	select {
	case <-s.release:
	case <-ctx.Done():
		return engine.BackupRef{}, ctx.Err()
	}
	return s.Fake.Backup(ctx, inst, lin, kind, o)
}

func newWorker(t *testing.T, eng engine.Engine, groups map[int]string) (*Worker, RepoSpec) {
	t.Helper()
	dir := t.TempDir()
	w := &Worker{Self: "a", Engine: eng, Instances: fakeInstances{groups}, DataDir: dir}
	spec := RepoSpec{ID: 1, Name: "main", Kind: "directory", Directory: filepath.Join(dir, "repo"), ClusterID: "c1"}
	if err := eng.RepositoryInit(context.Background(), w.repository(spec), engine.Identity{ClusterID: "c1"}); err != nil {
		t.Fatal(err)
	}
	return w, spec
}

func waitState(t *testing.T, w *Worker, key, want string) RunStatus {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		st := w.Status(StatusRequest{Key: key})
		if st.State == want {
			return st
		}
		if time.Now().After(deadline) {
			t.Fatalf("the job %s is %s, not %s: %+v", key, st.State, want, st)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// A start with a key that is known answers that job: a second start never takes a second backup (the call is repeated by the client after a broken connection).
func TestAStartWithAKnownKeyAnswersTheSameJob(t *testing.T) {
	eng := &slowEngine{Fake: engine.NewFake(), release: make(chan struct{}), started: make(chan struct{}, 1)}
	w, spec := newWorker(t, eng, map[int]string{0: "7714"})
	req := RunRequest{Key: "t1-g0", Repo: spec, Group: 0, Kind: "full"}
	st, err := w.Start(context.Background(), req)
	if err != nil || st.State != JobRunning || st.SystemIdentifier != "7714" {
		t.Fatalf("%+v %v", st, err)
	}
	<-eng.started
	again, err := w.Start(context.Background(), req)
	if err != nil || again.State != JobRunning {
		t.Fatalf("%+v %v", again, err)
	}
	close(eng.release)
	done := waitState(t, w, "t1-g0", JobDone)
	if done.Record == nil || done.Record.Kind != "full" || done.Record.Lineage.SystemIdentifier != "7714" {
		t.Fatalf("%+v", done)
	}
	if again, _ := w.Start(context.Background(), req); again.State != JobDone {
		t.Fatalf("a start after the end: %+v", again)
	}
	eng.mu.Lock()
	n := eng.n
	eng.mu.Unlock()
	if n != 1 {
		t.Fatalf("%d backups were taken for one key", n)
	}
}

func TestAJobThatFailsSaysWhyAndKeepsItsCode(t *testing.T) {
	fake := engine.NewFake()
	w, spec := newWorker(t, fake, map[int]string{0: "7714"})
	fake.FailOn["Backup("] = engine.Errorf(engine.CodeWALMissing, "the end segment never came")
	if _, err := w.Start(context.Background(), RunRequest{Key: "k", Repo: spec, Group: 0, Kind: "full"}); err != nil {
		t.Fatal(err)
	}
	st := waitState(t, w, "k", JobFailed)
	if st.Code != engine.CodeWALMissing || st.Error == "" || st.Record != nil {
		t.Fatalf("%+v", st)
	}
	// a key that failed is not started again under the same key: the leader reads the failure
	if again, _ := w.Start(context.Background(), RunRequest{Key: "k", Repo: spec, Group: 0, Kind: "full"}); again.State != JobFailed {
		t.Fatalf("%+v", again)
	}
}

func TestCancelEndsARunningBackup(t *testing.T) {
	eng := &slowEngine{Fake: engine.NewFake(), release: make(chan struct{}), started: make(chan struct{}, 1)}
	w, spec := newWorker(t, eng, map[int]string{0: "7714"})
	if _, err := w.Start(context.Background(), RunRequest{Key: "k", Repo: spec, Group: 0, Kind: "full"}); err != nil {
		t.Fatal(err)
	}
	<-eng.started
	w.Status(StatusRequest{Key: "k", Cancel: true})
	st := waitState(t, w, "k", JobFailed)
	if st.Error == "" {
		t.Fatalf("%+v", st)
	}
	// a key the server does not know is "unknown", never an error
	if st := w.Status(StatusRequest{Key: "never"}); st.State != JobUnknown {
		t.Fatalf("%+v", st)
	}
}

func TestAServerWithoutThePrimaryRefusesTheStart(t *testing.T) {
	w, spec := newWorker(t, engine.NewFake(), map[int]string{0: "7714"})
	if _, err := w.Start(context.Background(), RunRequest{Key: "k", Repo: spec, Group: 5, Kind: "full"}); !errors.Is(err, ErrNoPrimaryHere) {
		t.Fatalf("%v", err)
	}
	for _, bad := range []RunRequest{{Repo: spec, Group: 0, Kind: "full"}, {Key: "k", Repo: spec, Group: 0, Kind: "weekly"}} {
		if _, err := w.Start(context.Background(), bad); err == nil {
			t.Fatalf("%+v was accepted", bad)
		}
	}
}

// The internal call answers a refusal with the status and the code that internal-api.md names, and a body with an unknown member is refused whole.
func TestTheInternalCallsAnswerWithTheirCodes(t *testing.T) {
	w, spec := newWorker(t, engine.NewFake(), map[int]string{0: "7714"})
	body, _ := json.Marshal(RunRequest{Key: "k", Repo: spec, Group: 3, Kind: "full"})
	_, err := w.HandleCall(context.Background(), CallRun, body)
	var ce *internalapi.CallError
	if !errors.As(err, &ce) || ce.Status != http.StatusConflict || ce.Code != "no_primary_here" {
		t.Fatalf("%v", err)
	}
	_, err = w.HandleCall(context.Background(), CallStatus, []byte(`{"key":"k","bogus":1}`))
	if !errors.As(err, &ce) || ce.Status != http.StatusBadRequest {
		t.Fatalf("%v", err)
	}
	res, err := w.HandleCall(context.Background(), CallStatus, []byte(`{"key":"k"}`))
	if st, ok := res.(RunStatus); err != nil || !ok || st.State != JobUnknown {
		t.Fatalf("%+v %v", res, err)
	}
	pb, _ := json.Marshal(ProbeRequest{Repo: spec})
	res, err = w.HandleCall(context.Background(), CallProbe, pb)
	if pr, ok := res.(engine.ProbeResult); err != nil || !ok || !pr.OK || pr.Server != "a" {
		t.Fatalf("%+v %v", res, err)
	}
	if _, err := w.HandleCall(context.Background(), "POST /backup/nothing", nil); err == nil {
		t.Fatal("an unknown call was answered")
	}
}

// A task claimed by the poll loop pauses itself and the resumer runs it the right way; a run that the starter made goes straight on (design 11.1).
func TestATaskTheSweepClaimedIsPausedAndResumed(t *testing.T) {
	ran := make(chan bool, 4)
	other := task.Definition{Kind: KindProbe, Steps: []task.Step{{Name: "wait", Run: func(context.Context, *task.Env) error { return task.Pause("an operator paused this task") }}}}
	def := task.Definition{Kind: KindExpire, Steps: []task.Step{{Name: "work", Run: func(ctx context.Context, _ *task.Env) error {
		if err := checkHeld(ctx); err != nil {
			return err
		}
		ran <- true
		return nil
	}}}}
	eng, err := task.NewEngine(task.NewMemStore(), []task.Definition{def, other}, task.Options{Holder: "h"})
	if err != nil {
		t.Fatal(err)
	}
	st := &Starter{Engine: func() *task.Engine { return eng }}

	// claimed by the poll loop: it pauses with the reason that the resumer looks for
	tk, err := eng.Submit(context.Background(), KindExpire, task.Subject{Type: SubjectExpire, ID: "1"}, struct{}{}, "t")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eng.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	got, _ := eng.Get(context.Background(), tk.ID)
	if got.State != task.Paused || got.Detail == "" || len(ran) != 0 {
		t.Fatalf("%+v ran %d", got, len(ran))
	}
	r := &Resumer{Starter: st}
	if n, err := r.Once(context.Background()); err != nil || n != 1 {
		t.Fatalf("%d %v", n, err)
	}
	st.Wait()
	got, _ = eng.Get(context.Background(), tk.ID)
	if got.State != task.Done || len(ran) != 1 {
		t.Fatalf("%+v ran %d", got, len(ran))
	}
	// a task that was paused for another reason is not the resumer's to resume
	paused, err := eng.Submit(context.Background(), KindProbe, task.Subject{Type: SubjectProbe, ID: "1"}, struct{}{}, "t")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eng.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got, _ := eng.Get(context.Background(), paused.ID); got.State != task.Paused {
		t.Fatalf("%+v", got)
	}
	// nothing is left to resume, and a server that does not lead resumes nothing
	if n, _ := r.Once(context.Background()); n != 0 {
		t.Fatalf("%d", n)
	}
	r.IsLeader = func(context.Context) bool { return false }
	if n, _ := r.Once(context.Background()); n != 0 {
		t.Fatalf("%d", n)
	}

	// started by the starter: the first step is not paused
	t2, err := st.Start(context.Background(), KindExpire, SubjectExpire, "2", struct{}{}, "t")
	if err != nil {
		t.Fatal(err)
	}
	st.Wait()
	if got, _ := eng.Get(context.Background(), t2.ID); got.State != task.Done || len(ran) != 2 {
		t.Fatalf("%+v ran %d", got, len(ran))
	}
}

// An expiry never runs beside a backup, a verification or a restore, and none of them beside an expiry; a probe is never refused (design 6.3, 11.3).
func TestAnExpiryAndABackupDoNotRunTogether(t *testing.T) {
	block := make(chan struct{})
	defs := []task.Definition{}
	for _, k := range []string{KindRun, KindExpire, KindProbe, KindVerify} {
		defs = append(defs, task.Definition{Kind: k, Steps: []task.Step{{Name: "wait", Run: func(ctx context.Context, _ *task.Env) error { <-block; return nil }}}})
	}
	eng, err := task.NewEngine(task.NewMemStore(), defs, task.Options{Holder: "h"})
	if err != nil {
		t.Fatal(err)
	}
	st := &Starter{Engine: func() *task.Engine { return eng }}
	start := func(kind, id string) error {
		_, err := st.Start(context.Background(), kind, "s", id, struct{}{}, "t")
		return err
	}
	if err := start(KindRun, "backup"); err != nil {
		t.Fatal(err)
	}
	var xe *task.ExcludedError
	if err := start(KindExpire, "1"); !errors.As(err, &xe) || xe.Other != KindRun {
		t.Fatalf("an expiry beside a run: %v", err)
	}
	if err := start(KindProbe, "1"); err != nil {
		t.Fatalf("a probe was refused: %v", err)
	}
	if err := start(KindVerify, "3"); err != nil {
		t.Fatalf("a verification was refused beside a run: %v", err)
	}
	close(block)
	st.Wait()
	if err := start(KindExpire, "1"); err != nil {
		t.Fatalf("an expiry after the run: %v", err)
	}
	st.Wait()
	for _, c := range []struct {
		a, b string
		want bool
	}{{KindExpire, KindRun, true}, {KindExpire, KindVerify, true}, {KindRun, KindExpire, true}, {KindExpire, "backup.restore.table", true}, {KindRun, KindVerify, false},
		{KindProbe, KindExpire, false}, {KindExpire, KindProbe, false}, {KindExpire, KindExpire, false}} {
		if got := Conflict(c.a, c.b); got != c.want {
			t.Errorf("Conflict(%s, %s) = %v", c.a, c.b, got)
		}
	}
}
