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
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/schedule"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/service"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// verifyBackup and the five operations of the schedules.

type scheduleFake struct {
	verified    int64
	verifyLevel int
	sched       service.ScheduleRequest
	deleted     int64
}

func fakeScheduleJSON(id int64) map[string]any {
	next := time.Date(2026, 12, 2, 2, 0, 0, 0, time.UTC)
	return map[string]any{"id": id, "name": "nightly", "enabled": true, "cron": "0 2 * * *", "timezone": "UTC", "kind": "incremental", "repositoryId": nil, "options": map[string]any{},
		"nextRunAt": next, "lastRunAt": nil, "lastTaskId": nil, "lastSkip": "excluded: a task of kind config.restart is unfinished", "lastSkipAt": next}
}

func (f *fakeBackup) StartVerify(_ context.Context, id int64, level int, actor string) (task.Task, error) {
	f.verified, f.verifyLevel, f.actor = id, level, actor
	if err := f.off(); err != nil {
		return task.Task{}, err
	}
	if id == 9 {
		return task.Task{}, service.ErrNotFound
	}
	if f.busy {
		return task.Task{}, task.ErrSubjectBusy
	}
	return backupFakeTask("backup.verify", "backup", "7"), nil
}

func (f *fakeBackup) Schedules(_ context.Context, limit int, cursor string) (service.Page[map[string]any], error) {
	if err := f.off(); err != nil {
		return service.Page[map[string]any]{}, err
	}
	return service.Page[map[string]any]{Items: []map[string]any{fakeScheduleJSON(1)}}, nil
}

func (f *fakeBackup) Schedule(_ context.Context, id int64) (map[string]any, error) {
	if err := f.off(); err != nil {
		return nil, err
	}
	if id == 9 {
		return nil, service.ErrNotFound
	}
	return fakeScheduleJSON(id), nil
}

func (f *fakeBackup) scheduleCheck(req service.ScheduleRequest) error {
	if f.tooShort {
		return service.ErrIntervalTooShort
	}
	if req.Name == "taken" {
		return service.ErrConflict
	}
	if req.Kind == "verify" {
		return &service.ValidationError{Field: "kind", Message: "the kind is not one"}
	}
	return nil
}

func (f *fakeBackup) CreateSchedule(_ context.Context, req service.ScheduleRequest, actor string) (map[string]any, error) {
	f.sched, f.actor = req, actor
	if err := f.off(); err != nil {
		return nil, err
	}
	if err := f.scheduleCheck(req); err != nil {
		return nil, err
	}
	return fakeScheduleJSON(1), nil
}

func (f *fakeBackup) UpdateSchedule(_ context.Context, id int64, req service.ScheduleRequest, actor string) (map[string]any, error) {
	f.sched, f.actor = req, actor
	if err := f.off(); err != nil {
		return nil, err
	}
	if id == 9 {
		return nil, service.ErrNotFound
	}
	if err := f.scheduleCheck(req); err != nil {
		return nil, err
	}
	return fakeScheduleJSON(id), nil
}

func (f *fakeBackup) DeleteSchedule(_ context.Context, id int64) error {
	f.deleted = id
	if err := f.off(); err != nil {
		return err
	}
	if id == 9 {
		return service.ErrNotFound
	}
	return nil
}

func TestVerifyAndScheduleOperationsMatchTheContract(t *testing.T) {
	fake := &fakeBackup{}
	e := newEnv(t, func(d *Deps) { d.Backup = fake })
	e.initialize()
	chk := newSchemaChecker(t)
	ro, opsTok, admin := e.token(auth.RoleReadonly), e.token(auth.RoleOps), e.token(auth.RoleAdmin)
	body := map[string]any{"name": "nightly", "cron": "0 2 * * *", "kind": "incremental", "options": map[string]any{"fallbackToFull": true}}

	for _, c := range []struct {
		op, method, path, status string
		code                     int
		tok                      string
		body                     any
		forwarded                bool
	}{
		{"verifyBackup", "POST", "/api/v1/backup/backups/7/verify", "202", 202, opsTok, map[string]any{"level": "restore"}, true},
		{"listBackupSchedules", "GET", "/api/v1/backup/schedules", "200", 200, ro, nil, false},
		{"getBackupSchedule", "GET", "/api/v1/backup/schedules/1", "200", 200, ro, nil, false},
		{"createBackupSchedule", "POST", "/api/v1/backup/schedules", "201", 201, admin, body, true},
		{"updateBackupSchedule", "PUT", "/api/v1/backup/schedules/1", "200", 200, admin, body, true},
		{"deleteBackupSchedule", "DELETE", "/api/v1/backup/schedules/1", "204", 204, admin, nil, true},
	} {
		w := e.do(req{method: c.method, path: c.path, bearer: c.tok, body: c.body})
		if w.Code != c.code {
			t.Fatalf("%s: %d %s", c.op, w.Code, w.Body.String())
		}
		switch {
		case c.code == 204:
		case c.code == 202:
			if err := chk.validateSchema("Task", w.Body.Bytes()); err != nil {
				t.Errorf("%s: %v\n%s", c.op, err, w.Body.String())
			}
			if w.Header().Get("Location") != "/api/v1/tasks/41" {
				t.Errorf("%s: Location %q", c.op, w.Header().Get("Location"))
			}
		default:
			if err := chk.validateResponse(c.op, c.status, w.Body.Bytes()); err != nil {
				t.Errorf("%s does not match the contract: %v\n%s", c.op, err, w.Body.String())
			}
		}
		if got := forwardsToLeader(operationOf(t, c.op)); got != c.forwarded {
			t.Errorf("%s: forwarded to the leader is %v, want %v", c.op, got, c.forwarded)
		}
	}
	if fake.verified != 7 || fake.verifyLevel != 2 || fake.deleted != 1 || fake.sched.Kind != "incremental" || fake.sched.Cron != "0 2 * * *" {
		t.Fatalf("what the handlers passed on: %+v", fake.scheduleFake)
	}
	// the levels of the contract are the three of the engine
	for word, level := range map[string]int{"repository": 1, "restore": 2, "full": 3} {
		e.do(req{method: "POST", path: "/api/v1/backup/backups/7/verify", bearer: opsTok, body: map[string]any{"level": word}})
		if fake.verifyLevel != level {
			t.Errorf("level %s reached the service as %d", word, fake.verifyLevel)
		}
	}
	// the audit events carry the backup and the level, or the name and the kind of the schedule
	var verifyEvent, scheduleEvent bool
	for _, ev := range e.audit.Events() {
		switch ev.Action {
		case "verifyBackup":
			verifyEvent = ev.Details["taskId"] != nil && ev.Details["level"] != nil && ev.Details["backupId"] != nil
		case "createBackupSchedule":
			scheduleEvent = ev.Details["name"] == "nightly" && ev.Details["kind"] == "incremental"
		}
	}
	if !verifyEvent || !scheduleEvent {
		t.Errorf("the audit events: verify %v, schedule %v: %+v", verifyEvent, scheduleEvent, e.audit.Events())
	}

	t.Run("roles", func(t *testing.T) {
		for _, c := range []struct{ method, path, tok string }{
			{"POST", "/api/v1/backup/backups/7/verify", ro},
			{"POST", "/api/v1/backup/schedules", opsTok}, // a schedule is the administrator's
			{"PUT", "/api/v1/backup/schedules/1", opsTok},
			{"DELETE", "/api/v1/backup/schedules/1", opsTok},
		} {
			var b any = map[string]any{"level": "full"}
			if strings.Contains(c.path, "schedules") {
				b = body
			}
			if w := e.do(req{method: c.method, path: c.path, bearer: c.tok, body: b}); w.Code != 403 {
				t.Errorf("%s %s: %d", c.method, c.path, w.Code)
			}
		}
	})

	t.Run("problems", func(t *testing.T) {
		cases := []struct {
			name, method, path string
			tok                string
			body               any
			set                func()
			code               int
			problem            string
		}{
			{"a level that is not one", "POST", "/api/v1/backup/backups/7/verify", opsTok, map[string]any{"level": "deep"}, nil, 400, "validation_failed"},
			{"no level", "POST", "/api/v1/backup/backups/7/verify", opsTok, map[string]any{}, nil, 400, "validation_failed"},
			{"a member the contract does not have", "POST", "/api/v1/backup/backups/7/verify", opsTok, map[string]any{"level": "full", "x": 1}, nil, 400, "validation_failed"},
			{"no such backup", "POST", "/api/v1/backup/backups/9/verify", opsTok, map[string]any{"level": "full"}, nil, 404, "not_found"},
			{"an expiry or a restore is running", "POST", "/api/v1/backup/backups/7/verify", opsTok, map[string]any{"level": "full"}, func() { fake.busy = true }, 409, "operation_in_progress"},
			{"off", "POST", "/api/v1/backup/backups/7/verify", opsTok, map[string]any{"level": "full"}, func() { fake.disabled = true }, 409, "backup_disabled"},
			{"a schedule that runs too often", "POST", "/api/v1/backup/schedules", admin, body, func() { fake.tooShort = true }, 422, "schedule_interval_too_short"},
			{"the same on an update", "PUT", "/api/v1/backup/schedules/1", admin, body, func() { fake.tooShort = true }, 422, "schedule_interval_too_short"},
			{"a name that is taken", "POST", "/api/v1/backup/schedules", admin, map[string]any{"name": "taken", "cron": "0 2 * * *", "kind": "full"}, nil, 409, "already_exists"},
			{"a kind that is not one", "POST", "/api/v1/backup/schedules", admin, map[string]any{"name": "v", "cron": "0 2 * * *", "kind": "verify"}, nil, 400, "validation_failed"},
			{"a member the contract does not have", "POST", "/api/v1/backup/schedules", admin, map[string]any{"name": "v", "cron": "0 2 * * *", "kind": "full", "extra": true}, nil, 400, "validation_failed"},
			{"no such schedule", "GET", "/api/v1/backup/schedules/9", ro, nil, nil, 404, "not_found"},
			{"no such schedule to change", "PUT", "/api/v1/backup/schedules/9", admin, body, nil, 404, "not_found"},
			{"no such schedule to remove", "DELETE", "/api/v1/backup/schedules/9", admin, nil, nil, 404, "not_found"},
			{"the list while off", "GET", "/api/v1/backup/schedules", ro, nil, func() { fake.disabled = true }, 409, "backup_disabled"},
		}
		for _, c := range cases {
			fake.busy, fake.disabled, fake.tooShort = false, false, false
			if c.set != nil {
				c.set()
			}
			w := e.do(req{method: c.method, path: c.path, bearer: c.tok, body: c.body})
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
		fake.busy, fake.disabled, fake.tooShort = false, false, false
	})
}

// The interval error of the schedule package is the one the HTTP layer turns into 422.
func TestTheIntervalErrorIsTheOneOfTheSchedulePackage(t *testing.T) {
	if service.ErrIntervalTooShort != schedule.ErrIntervalTooShort {
		t.Fatal("the service has its own interval error: the mapping to 422 would miss the one the validation returns")
	}
}

// The runs, the restore points and the rebuild of the catalogue.

type pointsFake struct {
	point   service.PointRequest
	trigger string
	rebuilt *int64
}

func fakePointJSON(id int64) map[string]any {
	at := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	return map[string]any{"id": id, "name": "kingres-rp-c1-20261201T120000Z-1", "takenAt": at, "trigger": "beforeRun", "scheduleId": nil, "mapVersion": 7,
		"nodes": []map[string]any{{"nodeId": 1, "groupId": 0, "restoreLsn": "0/4000028", "timeline": 1, "walArrived": true}},
		"moves": []map[string]any{{"id": 3, "phase": "copying"}}, "prepared": map[string]any{"1": 0}, "state": "taken", "repositoryId": 1}
}

func (f *fakeBackup) Runs(_ context.Context, limit int, cursor string) (service.Page[map[string]any], error) {
	if err := f.off(); err != nil {
		return service.Page[map[string]any]{}, err
	}
	return service.Page[map[string]any]{Items: []map[string]any{fakeRunJSON(1)}}, nil
}

func fakeRunJSON(id int64) map[string]any {
	at := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	return map[string]any{"id": id, "taskId": 41, "trigger": "schedule", "scheduleId": 2, "kind": "full", "repositoryId": 1, "restorePointId": 5, "state": "complete", "startedAt": at, "finishedAt": at,
		"totals":       map[string]any{"groups": map[string]any{"0": map[string]any{"state": "complete"}}, "restorePointBefore": map[string]any{"state": "taken"}, "swept": []any{}},
		"controlFiles": map[string]any{"s1": map[string]any{"server": "s1"}}}
}

func (f *fakeBackup) Run(_ context.Context, id int64) (map[string]any, error) {
	if err := f.off(); err != nil {
		return nil, err
	}
	if id == 9 {
		return nil, service.ErrNotFound
	}
	return fakeRunJSON(id), nil
}

func (f *fakeBackup) StartRestorePoint(_ context.Context, req service.PointRequest, trigger string, scheduleID int64, actor string) (task.Task, error) {
	f.point, f.trigger, f.actor = req, trigger, actor
	if err := f.off(); err != nil {
		return task.Task{}, err
	}
	if f.unreachable {
		return task.Task{}, service.ErrUnreachable
	}
	if f.busy {
		return task.Task{}, task.ErrSubjectBusy
	}
	return backupFakeTask("backup.restorepoint", "cluster", "backup-restorepoint"), nil
}

func (f *fakeBackup) RestorePoints(_ context.Context, limit int, cursor string) (service.Page[map[string]any], error) {
	if err := f.off(); err != nil {
		return service.Page[map[string]any]{}, err
	}
	return service.Page[map[string]any]{Items: []map[string]any{fakePointJSON(1)}}, nil
}

func (f *fakeBackup) RestorePoint(_ context.Context, id int64) (map[string]any, error) {
	if err := f.off(); err != nil {
		return nil, err
	}
	if id == 9 {
		return nil, service.ErrNotFound
	}
	return fakePointJSON(id), nil
}

func (f *fakeBackup) StartCatalogRebuild(_ context.Context, repositoryID *int64, actor string) (task.Task, error) {
	f.rebuilt, f.actor = repositoryID, actor
	if err := f.off(); err != nil {
		return task.Task{}, err
	}
	if f.unreachable {
		return task.Task{}, service.ErrUnreachable
	}
	return backupFakeTask("backup.catalog.rebuild", "cluster", "backup-catalog"), nil
}

func TestRunsRestorePointsAndTheRebuildMatchTheContract(t *testing.T) {
	fake := &fakeBackup{}
	e := newEnv(t, func(d *Deps) { d.Backup = fake })
	e.initialize()
	chk := newSchemaChecker(t)
	ro, opsTok, admin := e.token(auth.RoleReadonly), e.token(auth.RoleOps), e.token(auth.RoleAdmin)
	for _, c := range []struct {
		op, method, path, status string
		code                     int
		tok                      string
		body                     any
	}{
		{"listBackupRuns", "GET", "/api/v1/backup/runs", "200", 200, ro, nil},
		{"getBackupRun", "GET", "/api/v1/backup/runs/1", "200", 200, ro, nil},
		{"listRestorePoints", "GET", "/api/v1/backup/restore-points", "200", 200, ro, nil},
		{"getRestorePoint", "GET", "/api/v1/backup/restore-points/1", "200", 200, ro, nil},
		{"createRestorePoint", "POST", "/api/v1/backup/restore-points", "202", 202, opsTok, map[string]any{"repositoryId": 1}},
		{"rebuildBackupCatalog", "POST", "/api/v1/backup/catalog/rebuild", "202", 202, admin, map[string]any{}},
	} {
		w := e.do(req{method: c.method, path: c.path, bearer: c.tok, body: c.body})
		if w.Code != c.code {
			t.Fatalf("%s: %d %s", c.op, w.Code, w.Body.String())
		}
		if c.code == 202 {
			if err := chk.validateSchema("Task", w.Body.Bytes()); err != nil {
				t.Errorf("%s: %v", c.op, err)
			}
			if !forwardsToLeader(operationOf(t, c.op)) {
				t.Errorf("%s is not forwarded to the leader", c.op)
			}
			continue
		}
		if err := chk.validateResponse(c.op, c.status, w.Body.Bytes()); err != nil {
			t.Errorf("%s does not match the contract: %v\n%s", c.op, err, w.Body.String())
		}
	}
	if fake.point.RepositoryID == nil || *fake.point.RepositoryID != 1 || fake.trigger != "manual" || fake.rebuilt != nil {
		t.Fatalf("what the handlers passed on: %+v %q %v", fake.point, fake.trigger, fake.rebuilt)
	}
	t.Run("roles and problems", func(t *testing.T) {
		if w := e.do(req{method: "POST", path: "/api/v1/backup/restore-points", bearer: ro, body: map[string]any{}}); w.Code != 403 {
			t.Errorf("a readonly role takes a point: %d", w.Code)
		}
		if w := e.do(req{method: "POST", path: "/api/v1/backup/catalog/rebuild", bearer: opsTok, body: map[string]any{}}); w.Code != 403 {
			t.Errorf("the rebuild is the administrator's: %d", w.Code)
		}
		for _, c := range []struct {
			name, method, path string
			tok                string
			body               any
			set                func()
			code               int
			problem            string
		}{
			{"no such run", "GET", "/api/v1/backup/runs/9", ro, nil, nil, 404, "not_found"},
			{"no such point", "GET", "/api/v1/backup/restore-points/9", ro, nil, nil, 404, "not_found"},
			{"a point while a point is under way", "POST", "/api/v1/backup/restore-points", opsTok, map[string]any{}, func() { fake.busy = true }, 409, "operation_in_progress"},
			{"a repository that is not ready", "POST", "/api/v1/backup/restore-points", opsTok, map[string]any{}, func() { fake.unreachable = true }, 409, "repository_unreachable"},
			{"a member the contract does not have", "POST", "/api/v1/backup/restore-points", opsTok, map[string]any{"label": "x"}, nil, 400, "validation_failed"},
			{"the rebuild into a repository that is not ready", "POST", "/api/v1/backup/catalog/rebuild", admin, map[string]any{}, func() { fake.unreachable = true }, 409, "repository_unreachable"},
			{"the list while off", "GET", "/api/v1/backup/restore-points", ro, nil, func() { fake.disabled = true }, 409, "backup_disabled"},
			{"the runs while off", "GET", "/api/v1/backup/runs", ro, nil, func() { fake.disabled = true }, 409, "backup_disabled"},
		} {
			fake.busy, fake.unreachable, fake.disabled = false, false, false
			if c.set != nil {
				c.set()
			}
			w := e.do(req{method: c.method, path: c.path, bearer: c.tok, body: c.body})
			var p struct{ Code string }
			_ = json.Unmarshal(w.Body.Bytes(), &p)
			if w.Code != c.code || p.Code != c.problem {
				t.Errorf("%s: %d %s", c.name, w.Code, w.Body.String())
			}
		}
		fake.busy, fake.unreachable, fake.disabled = false, false, false
	})
}
