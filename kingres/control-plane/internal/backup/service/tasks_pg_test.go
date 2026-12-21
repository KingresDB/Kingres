// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package service_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/catalog"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/jobs"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restartcard"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/schedule"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/service"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

type startedTask struct {
	kind, subjType, subjID string
	input                  any
	actor                  string
}

// recorder is the starter of tasks that remembers what it was asked to start.
type recorder struct {
	got []startedTask
	err error
}

func (r *recorder) Start(_ context.Context, kind, subjType, subjID string, input any, actor string) (task.Task, error) {
	if r.err != nil {
		return task.Task{}, r.err
	}
	r.got = append(r.got, startedTask{kind, subjType, subjID, input, actor})
	return task.Task{ID: int64(len(r.got)), Kind: kind, SubjectType: subjType, SubjectID: subjID}, nil
}

type topo map[int]string

func (t topo) Servers(context.Context) ([]string, error)         { return []string{"a", "b"}, nil }
func (t topo) Primaries(context.Context) (map[int]string, error) { return t, nil }

// The operations that start a task check what they can before they start it: the feature, the repository, the kind, the groups, the state of the repository, the
// pause and the setting that this release does not take backups with. What they start has the subject of design 6.4 and an input that names no secret.
func TestTheOperationsThatStartATaskCheckBeforeTheyStart(t *testing.T) {
	s, sys, dataDir := newService(t)
	ctx := context.Background()
	rec := &recorder{}
	s.Tasks, s.Topology = rec, topo{0: "a", 1: "b", 3: "a"}

	// the feature is off
	if _, err := s.StartProbe(ctx, 1, "t"); !errors.Is(err, service.ErrDisabled) {
		t.Fatalf("probe while off: %v", err)
	}
	if _, err := s.StartRun(ctx, service.RunRequest{Kind: "full"}, "t"); !errors.Is(err, service.ErrDisabled) {
		t.Fatalf("run while off: %v", err)
	}
	if err := catalog.SetEnabled(ctx, sys, true); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(dataDir, "repo1")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	r, err := s.CreateRepository(ctx, service.CreateRepositoryRequest{Name: "main", Kind: "directory", Directory: dir, AcknowledgePlainDirectory: true}, "t")
	if err != nil {
		t.Fatal(err)
	}
	id := r["id"].(int64)

	// the probe
	if tk, err := s.StartProbe(ctx, id, "tester"); err != nil || tk.Kind != "backup.repository.probe" {
		t.Fatalf("%+v %v", tk, err)
	}
	want := rec.got[0]
	if want.subjType != "repository-probe" || want.subjID != "1" || want.actor != "tester" || want.input.(jobs.ProbeInput).RepositoryID != id {
		t.Fatalf("%+v", want)
	}
	if _, err := s.StartProbe(ctx, 999, "t"); !errors.Is(err, service.ErrNotFound) {
		t.Fatalf("%v", err)
	}

	// a run: a repository that was never probed is not ready
	if _, err := s.StartRun(ctx, service.RunRequest{Kind: "full"}, "t"); !errors.Is(err, service.ErrUnreachable) {
		t.Fatalf("run into a repository that is new: %v", err)
	}
	if err := catalog.RecordProbe(ctx, sys, id, true, "", map[string]any{"ok": true}); err != nil {
		t.Fatal(err)
	}
	var ve *service.ValidationError
	for name, req := range map[string]service.RunRequest{"kind": {Kind: "weekly"}, "a group with no primary": {Kind: "full", Groups: []int{2}}} {
		if _, err := s.StartRun(ctx, req, "t"); !errors.As(err, &ve) {
			t.Errorf("%s: %v", name, err)
		}
	}
	other := int64(77)
	if _, err := s.StartRun(ctx, service.RunRequest{Kind: "full", RepositoryID: &other}, "t"); !errors.Is(err, service.ErrNotFound) {
		t.Errorf("a repository that does not exist: %v", err)
	}
	rec.got = nil
	if _, err := s.StartRun(ctx, service.RunRequest{Kind: "incremental", FallbackToFull: true}, "tester"); err != nil {
		t.Fatal(err)
	}
	in := rec.got[0].input.(jobs.RunInput)
	if rec.got[0].kind != "backup.run" || rec.got[0].subjType != "cluster" || rec.got[0].subjID != "backup" || in.RepositoryID != id || in.Kind != "incremental" || !in.FallbackToFull ||
		len(in.Groups) != 3 || in.Groups[0] != 0 || in.Groups[1] != 1 || in.Groups[2] != 3 || in.Trigger != "manual" {
		t.Fatalf("every group, by number, in the default repository: %+v %+v", rec.got[0], in)
	}
	if _, err := s.StartRun(ctx, service.RunRequest{Kind: "full", Groups: []int{3, 0, 3}, RepositoryID: &id}, "t"); err != nil {
		t.Fatal(err)
	}
	if in = rec.got[1].input.(jobs.RunInput); len(in.Groups) != 2 || in.Groups[0] != 0 || in.Groups[1] != 3 {
		t.Fatalf("the groups asked for, once each: %+v", in)
	}

	// the room of the repository (repository.fullPercentFree, default 5): a directory repository under it is full and no run starts; exactly at it is not full; a setting that
	// is raised makes it full again; the answer names the figures
	oldFree := catalog.FreePercentOf
	defer func() { catalog.FreePercentOf = oldFree }()
	catalog.FreePercentOf = func(string) (float64, error) { return 3, nil }
	if _, err := s.StartRun(ctx, service.RunRequest{Kind: "full"}, "t"); !errors.Is(err, service.ErrRepositoryFull) {
		t.Fatalf("a repository with 3 percent free and a limit of 5: %v", err)
	}
	catalog.FreePercentOf = func(string) (float64, error) { return 5, nil }
	if _, err := s.StartRun(ctx, service.RunRequest{Kind: "full"}, "t"); err != nil {
		t.Fatalf("a repository exactly at the limit is not full: %v", err)
	}
	if _, err := s.UpdateSettings(ctx, []byte(`{"repository":{"fullPercentFree":10}}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.StartRun(ctx, service.RunRequest{Kind: "full"}, "t"); !errors.Is(err, service.ErrRepositoryFull) {
		t.Fatalf("a repository with 5 percent free and a limit of 10: %v", err)
	}
	// a room that cannot be read is no reason to refuse
	catalog.FreePercentOf = func(string) (float64, error) { return 0, errors.New("no statfs here") }
	if _, err := s.StartRun(ctx, service.RunRequest{Kind: "full"}, "t"); err != nil {
		t.Fatalf("a room that cannot be read: %v", err)
	}
	if _, err := s.UpdateSettings(ctx, []byte(`{"repository":{"fullPercentFree":5}}`)); err != nil {
		t.Fatal(err)
	}
	// backup.maxParallelGroups goes into the run when it is asked for: the next run, not the one that is under way
	if _, err := s.UpdateSettings(ctx, []byte(`{"backup":{"maxParallelGroups":2}}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.StartRun(ctx, service.RunRequest{Kind: "full"}, "t"); err != nil {
		t.Fatal(err)
	}
	if in := rec.got[len(rec.got)-1].input.(jobs.RunInput); in.Parallel != 2 {
		t.Fatalf("the run does not carry backup.maxParallelGroups: %+v", in)
	}
	if _, err := s.UpdateSettings(ctx, []byte(`{"backup":{"maxParallelGroups":1}}`)); err != nil {
		t.Fatal(err)
	}

	// the source of a backup is a setting that the run reads when a group starts, so a start with standbyOnly is accepted (a group with no standby fails there, with its reason)
	if _, err := s.UpdateSettings(ctx, []byte(`{"backup":{"source":"standbyOnly"}}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.StartRun(ctx, service.RunRequest{Kind: "full"}, "t"); err != nil {
		t.Fatalf("standbyOnly: %v", err)
	}
	if _, err := s.UpdateSettings(ctx, []byte(`{"backup":{"source":"standbyPreferred"}}`)); err != nil {
		t.Fatal(err)
	}
	// the pause of a restore is refused
	if err := catalog.SetPaused(ctx, sys, true); err != nil {
		t.Fatal(err)
	}
	if _, err := s.StartRun(ctx, service.RunRequest{Kind: "full"}, "t"); !errors.Is(err, service.ErrPaused) {
		t.Fatalf("paused: %v", err)
	}
	if _, _, err := s.ExpireBackups(ctx, id, false, "t"); !errors.Is(err, service.ErrPaused) {
		t.Fatalf("expire while paused: %v", err)
	}
	if err := catalog.SetPaused(ctx, sys, false); err != nil {
		t.Fatal(err)
	}

	// the expiry: a dry run answers the plan and starts nothing; the real one starts the task with the subject repository/<id>
	n := len(rec.got)
	plan, _, err := s.ExpireBackups(ctx, id, true, "t")
	if err != nil || plan == nil || len(plan.Kept) != 0 || len(plan.Expired) != 0 || len(rec.got) != n {
		t.Fatalf("%+v %v", plan, err)
	}
	if plan, tk, err := s.ExpireBackups(ctx, id, false, "tester"); err != nil || plan != nil || tk.Kind != "backup.expire" || rec.got[n].subjType != "repository" || rec.got[n].subjID != "1" {
		t.Fatalf("%+v %+v %v", plan, tk, err)
	}
	if _, _, err := s.ExpireBackups(ctx, 999, true, "t"); !errors.Is(err, service.ErrNotFound) {
		t.Fatalf("%v", err)
	}

	// the verification
	if _, err := s.StartVerify(ctx, 1, 9, "t"); !errors.As(err, &ve) {
		t.Fatalf("a level that does not exist: %v", err)
	}
	if _, err := s.StartVerify(ctx, 999, 1, "t"); !errors.Is(err, service.ErrNotFound) {
		t.Fatalf("%v", err)
	}

	// what the engine refuses is passed on (a run that is already under way, an exclusion)
	rec.err = task.ErrSubjectBusy
	if _, err := s.StartProbe(ctx, id, "t"); !errors.Is(err, task.ErrSubjectBusy) {
		t.Fatalf("%v", err)
	}

	// a server that cannot start tasks says so
	s.Tasks = nil
	if _, err := s.StartProbe(ctx, id, "t"); !errors.Is(err, service.ErrUnsupported) {
		t.Fatalf("%v", err)
	}
}

// Issue 114: while an instance waits for the archive restart a run is refused with the instances named, a scheduled run is skipped with the reason, and once the
// restart is reported (a fresh reading without the wait) the run starts.
func TestARunIsRefusedWhileArchivingWaitsForARestart(t *testing.T) {
	s, sys, dataDir := newService(t)
	ctx := context.Background()
	rec := &recorder{}
	s.Tasks, s.Topology = rec, topo{0: "a"}
	if err := catalog.SetEnabled(ctx, sys, true); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(dataDir, "repo1")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	r, err := s.CreateRepository(ctx, service.CreateRepositoryRequest{Name: "main", Kind: "directory", Directory: dir, AcknowledgePlainDirectory: true}, "t")
	if err != nil {
		t.Fatal(err)
	}
	id := r["id"].(int64)
	if err := catalog.RecordProbe(ctx, sys, id, true, "", map[string]any{"ok": true}); err != nil {
		t.Fatal(err)
	}
	waiting := restartcard.Item{ServerID: "a", Instance: 1, Group: 0, Role: "primary", ArchivePending: true, Pending: []string{"archive_mode"}}
	if err := catalog.SaveReading(ctx, sys, "a", time.Now(), []restartcard.Item{waiting}); err != nil {
		t.Fatal(err)
	}
	var aw *service.ArchiveWaitingError
	if _, err := s.StartRun(ctx, service.RunRequest{Kind: "full"}, "t"); !errors.As(err, &aw) || len(aw.Instances) != 1 || aw.Instances[0].Instance != 1 {
		t.Fatalf("a run while archive_mode waits: %v", err)
	}
	var sk *schedule.Skip
	if _, err := (service.ScheduleStarter{S: s}).StartRun(ctx, "full", id, 1, false, "schedule"); !errors.As(err, &sk) || !strings.Contains(sk.Reason, "WAL archiving is waiting for a restart") {
		t.Fatalf("a scheduled run is skipped with the reason: %v", err)
	}
	if len(rec.got) != 0 {
		t.Fatalf("no task was started: %+v", rec.got)
	}
	o, err := s.Overview(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if rr, _ := o["runReadiness"].(map[string]any); rr["ready"] != false {
		t.Fatalf("the overview says it before: %v", o["runReadiness"])
	}
	// the restart was taken: the server reports again without the wait
	waiting.ArchivePending, waiting.Pending = false, nil
	if err := catalog.SaveReading(ctx, sys, "a", time.Now(), []restartcard.Item{waiting}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.StartRun(ctx, service.RunRequest{Kind: "full"}, "t"); err != nil {
		t.Fatalf("after the restart: %v", err)
	}
	if o, _ = s.Overview(ctx); o["runReadiness"].(map[string]any)["ready"] != true {
		t.Fatalf("%v", o["runReadiness"])
	}
}
