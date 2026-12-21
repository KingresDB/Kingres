// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/auth"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/jobs"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restartcard"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/service"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// The three operations that start a task (and the dry run of the expiry, which does not).

// taskFake is the part of the fake service that the operations of this file use; it lives next to fakeBackup in the same value.
type taskFake struct {
	probed, expired                     int64
	dryRun, unreachable, busy, excluded bool
	actor                               string
	archiving                           any
	run                                 service.RunRequest
}

func backupFakeTask(kind, subjType, subjID string) task.Task {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	return task.Task{ID: 41, Kind: kind, State: task.Pending, SubjectType: subjType, SubjectID: subjID, Steps: []task.StepState{{Name: "step", State: task.StepPending}}, CreatedAt: now, UpdatedAt: now, CreatedBy: "tester"}
}

func (f *fakeBackup) StartProbe(_ context.Context, id int64, actor string) (task.Task, error) {
	f.probed, f.actor = id, actor
	if id == 9 {
		return task.Task{}, service.ErrNotFound
	}
	if err := f.off(); err != nil {
		return task.Task{}, err
	}
	return backupFakeTask("backup.repository.probe", "repository-probe", "1"), nil
}

func (f *fakeBackup) ExpireBackups(_ context.Context, id int64, dryRun bool, actor string) (*jobs.ExpirePlan, task.Task, error) {
	f.expired, f.dryRun, f.actor = id, dryRun, actor
	if err := f.off(); err != nil {
		return nil, task.Task{}, err
	}
	if f.excluded {
		return nil, task.Task{}, &task.ExcludedError{Kind: "backup.expire", Other: "backup.run"}
	}
	if dryRun {
		return &jobs.ExpirePlan{Kept: []string{"20261201T121852Z-F"}, Expired: []string{"20261101T121852Z-F"}, Reasons: map[string]string{"20261201T121852Z-F": "newest chain"}, WALDeleted: 12}, task.Task{}, nil
	}
	return nil, backupFakeTask("backup.expire", "repository", "1"), nil
}

func (f *fakeBackup) StartRun(_ context.Context, req service.RunRequest, actor string) (task.Task, error) {
	f.run, f.actor = req, actor
	if err := f.off(); err != nil {
		return task.Task{}, err
	}
	switch {
	case f.waiting != nil:
		return task.Task{}, &service.ArchiveWaitingError{Instances: f.waiting.Steps}
	case f.unreachable:
		return task.Task{}, service.ErrUnreachable
	case f.busy:
		return task.Task{}, task.ErrSubjectBusy
	case req.Kind != "full" && req.Kind != "incremental":
		return task.Task{}, &service.ValidationError{Field: "kind", Message: "the kind of a backup run is full or incremental"}
	}
	return backupFakeTask("backup.run", "cluster", "backup"), nil
}

func TestBackupTaskOperationsMatchTheContract(t *testing.T) {
	fake := &fakeBackup{}
	e := newEnv(t, func(d *Deps) { d.Backup = fake })
	e.initialize()
	chk := newSchemaChecker(t)
	ro, opsTok, adminTok := e.token(auth.RoleReadonly), e.token(auth.RoleOps), e.token(auth.RoleAdmin)

	for _, c := range []struct {
		op, method, path, status string
		code                     int
		body                     any
	}{
		{"probeBackupRepository", "POST", "/api/v1/backup/repositories/1/probe", "202", 202, nil},
		{"expireBackups", "POST", "/api/v1/backup/repositories/1/expire?dryRun=true", "200", 200, nil},
		{"expireBackups", "POST", "/api/v1/backup/repositories/1/expire", "202", 202, nil},
		{"startBackupRun", "POST", "/api/v1/backup/runs", "202", 202, map[string]any{"kind": "incremental", "repositoryId": 1, "groups": []int{0, 2}, "fallbackToFull": true}},
	} {
		tok := opsTok
		if c.op == "expireBackups" {
			tok = adminTok // it deletes backups and WAL for good (L8 of the review)
		}
		w := e.do(req{method: c.method, path: c.path, bearer: tok, body: c.body})
		if w.Code != c.code {
			t.Fatalf("%s %s: %d %s", c.op, c.path, w.Code, w.Body.String())
		}
		schema := func() error { return chk.validateResponse(c.op, c.status, w.Body.Bytes()) }
		if c.code == 202 {
			schema = func() error { return chk.validateSchema("Task", w.Body.Bytes()) }
		}
		if err := schema(); err != nil {
			t.Errorf("%s does not match the contract: %v\n%s", c.op, err, w.Body.String())
		}
		if !forwardsToLeader(operationOf(t, c.op)) {
			t.Errorf("%s is not forwarded to the leader", c.op)
		}
		if c.code == 202 && w.Header().Get("Location") != "/api/v1/tasks/41" {
			t.Errorf("%s: Location %q", c.op, w.Header().Get("Location"))
		}
	}
	if fake.probed != 1 || fake.expired != 1 || fake.dryRun || fake.actor == "" || fake.run.Kind != "incremental" || !fake.run.FallbackToFull || len(fake.run.Groups) != 2 ||
		fake.run.RepositoryID == nil || *fake.run.RepositoryID != 1 {
		t.Fatalf("what the handlers passed on: %+v", fake.taskFake)
	}

	// the dry run is a 200 and never starts a task; the plan names what is kept and what goes
	w := e.do(req{method: "POST", path: "/api/v1/backup/repositories/1/expire?dryRun=true", bearer: adminTok})
	if !fake.dryRun || !strings.Contains(w.Body.String(), `"walFilesDeleted":12`) || strings.Contains(w.Body.String(), `"id":41`) {
		t.Errorf("dry run: %v %s", fake.dryRun, w.Body.String())
	}

	// the audit events carry the operation, the repository and the task, and never more
	var probeEvent bool
	for _, ev := range e.audit.Events() {
		if ev.Action == "probeBackupRepository" {
			probeEvent = true
			if ev.Details["taskId"] == nil || ev.Details["repositoryId"] == nil {
				t.Errorf("probe audit details: %+v", ev.Details)
			}
		}
	}
	if !probeEvent {
		t.Errorf("no audit event of probeBackupRepository: %+v", e.audit.Events())
	}

	t.Run("roles: a readonly role starts nothing", func(t *testing.T) {
		for _, p := range []string{"/api/v1/backup/repositories/1/probe", "/api/v1/backup/repositories/1/expire"} {
			if w := e.do(req{method: "POST", path: p, bearer: ro}); w.Code != 403 {
				t.Errorf("%s: %d", p, w.Code)
			}
		}
		if w := e.do(req{method: "POST", path: "/api/v1/backup/runs", bearer: ro, body: map[string]any{"kind": "full"}}); w.Code != 403 {
			t.Errorf("run: %d", w.Code)
		}
		// the expiry deletes for good: the role that starts a backup does not remove one
		for _, p := range []string{"/api/v1/backup/repositories/1/expire", "/api/v1/backup/repositories/1/expire?dryRun=true"} {
			if w := e.do(req{method: "POST", path: p, bearer: opsTok}); w.Code != 403 {
				t.Errorf("an operator expired backups (%s): %d", p, w.Code)
			}
		}
	})

	t.Run("problems", func(t *testing.T) {
		cases := []struct {
			name, path string
			body       any
			set        func()
			code       int
			problem    string
		}{
			{"no such repository", "/api/v1/backup/repositories/9/probe", nil, nil, 404, "not_found"},
			{"a kind that is not one", "/api/v1/backup/runs", map[string]any{"kind": "weekly"}, nil, 400, "validation_failed"},
			{"a member the contract does not have", "/api/v1/backup/runs", map[string]any{"kind": "full", "bogus": 1}, nil, 400, "validation_failed"},
			{"the repository is not ready", "/api/v1/backup/runs", map[string]any{"kind": "full"}, func() { fake.unreachable = true }, 409, "repository_unreachable"},
			{"a run is already under way", "/api/v1/backup/runs", map[string]any{"kind": "full"}, func() { fake.busy = true }, 409, "operation_in_progress"},
			{"an expiry beside a backup", "/api/v1/backup/repositories/1/expire", nil, func() { fake.excluded = true }, 409, "operation_in_progress"},
			{"the feature is off", "/api/v1/backup/repositories/1/probe", nil, func() { fake.disabled = true }, 409, "backup_disabled"},
		}
		for _, c := range cases {
			fake.unreachable, fake.busy, fake.excluded, fake.disabled = false, false, false, false
			if c.set != nil {
				c.set()
			}
			tok := opsTok
			if strings.HasSuffix(c.path, "/expire") {
				tok = adminTok
			}
			w := e.do(req{method: "POST", path: c.path, bearer: tok, body: c.body})
			var p struct{ Code string }
			_ = json.Unmarshal(w.Body.Bytes(), &p)
			if w.Code != c.code || p.Code != c.problem {
				t.Errorf("%s: %d %s", c.name, w.Code, w.Body.String())
				continue
			}
			if err := chk.validateSchema("Problem", w.Body.Bytes()); err != nil {
				t.Errorf("%s: %v", c.name, err)
			}
		}
		fake.unreachable, fake.busy, fake.excluded, fake.disabled = false, false, false, false
	})
}

// The overview with the archiving part is made of the card that the restart card builds: its JSON is what the contract describes, member for member.
func TestTheOverviewWithTheRestartCardMatchesTheContract(t *testing.T) {
	card := restartcard.Build([]restartcard.Item{
		{ServerID: "s1", Instance: 1, Group: 0, Role: "primary", ArchivePending: true, Pending: []string{"archive_mode", "shared_buffers"}},
		{ServerID: "s1", Instance: 2, Group: 1, Role: "standby", ArchivePending: true, Pending: []string{"archive_mode"}},
	})
	fake := &fakeBackup{}
	fake.archiving = map[string]any{"state": "waitingForRestart", "restart": card}
	e := newEnv(t, func(d *Deps) { d.Backup = fake })
	e.initialize()
	w := e.do(req{method: "GET", path: "/api/v1/backup", bearer: e.token(auth.RoleReadonly)})
	if w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	if err := newSchemaChecker(t).validateResponse("getBackupOverview", "200", w.Body.Bytes()); err != nil {
		t.Fatalf("%v\n%s", err, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), `"downtimeGroups":[0]`) || !strings.Contains(w.Body.String(), `"serverIds":["s1"]`) {
		t.Fatalf("%s", w.Body.String())
	}
	// the card of a cluster where nothing waits has its lists as empty arrays, never null
	fake.archiving = map[string]any{"state": "active", "restart": restartcard.Build(nil)}
	w = e.do(req{method: "GET", path: "/api/v1/backup", bearer: e.token(auth.RoleReadonly)})
	if err := newSchemaChecker(t).validateResponse("getBackupOverview", "200", w.Body.Bytes()); err != nil || strings.Contains(w.Body.String(), "null") {
		t.Fatalf("%v\n%s", err, w.Body.String())
	}
}
